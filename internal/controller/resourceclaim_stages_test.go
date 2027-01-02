/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/policy"
	"github.com/Bermos/Kitchen/internal/provider/database"
	"github.com/Bermos/Kitchen/internal/provider/inngest"
	"github.com/Bermos/Kitchen/internal/provider/naming"
)

const (
	stagedProject = "staged"
	stagedClaim   = "staged-db"
	stagedStaging = "staged-staging"
	stagedQA      = "staged-qa"
	stagedProd    = "staged-production"
)

// memoryDatabases is a provider that keeps its databases in a map, by name.
type memoryDatabases struct {
	live map[string]bool
	// coming is a name still being created.
	coming func(name string) bool
}

func (m *memoryDatabases) Provision(ctx context.Context, res naming.Resource) (database.Instance, error) {
	name, err := naming.Resolve(ctx, res, naming.Provider{Kind: "database"})
	if err != nil {
		return database.Instance{}, err
	}
	m.live[name] = true
	if m.coming != nil && m.coming(name) {
		return database.Instance{}, fmt.Errorf("%w: %s is starting", database.ErrNotReady, name)
	}
	return database.Instance{
		ID: name, Name: name, Provenance: database.ProvenanceProduction, Binding: database.Binding{Host: name},
	}, nil
}
func (m *memoryDatabases) Deprovision(_ context.Context, id string) error {
	delete(m.live, id)
	return nil
}
func (m *memoryDatabases) CreateBranch(context.Context, string, string) (database.Branch, error) {
	return database.Branch{}, fmt.Errorf("a stage must never get a preview's branch")
}
func (m *memoryDatabases) DeleteBranch(context.Context, string, string) error { return nil }

type stagesHarness struct {
	t         *testing.T
	client    client.Client
	claims    *ResourceClaimReconciler
	databases *memoryDatabases
}

func stagedEnvironment(name string, kind kitchenv1alpha1.EnvironmentType) *kitchenv1alpha1.Environment {
	return &kitchenv1alpha1.Environment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.EnvironmentSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: stagedProject}, Type: kind},
	}
}

func stagedClaimOf(kind string) *kitchenv1alpha1.ResourceClaim {
	claim := &kitchenv1alpha1.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{Name: stagedClaim, Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.ResourceClaimSpec{
			ProjectRef:     kitchenv1alpha1.LocalObjectReference{Name: stagedProject},
			Type:           kind,
			DeletionPolicy: kitchenv1alpha1.ClaimRetain,
		},
	}
	if kind != kitchenv1alpha1.ClaimTypeVolume {
		claim.Spec.ConnectionRef = &kitchenv1alpha1.LocalObjectReference{Name: "provider"}
	}
	return claim
}

func newStagesHarness(t *testing.T, objects ...client.Object) *stagesHarness {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := kitchenv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	objects = append(objects,
		&kitchenv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: stagedProject, Namespace: PlatformNamespace}},
		&kitchenv1alpha1.Connection{
			ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: PlatformNamespace},
			Spec:       kitchenv1alpha1.ConnectionSpec{Provider: database.ProviderCNPG},
			Status: kitchenv1alpha1.ConnectionStatus{Capabilities: []kitchenv1alpha1.Capability{
				kitchenv1alpha1.CapabilityDatabase, kitchenv1alpha1.CapabilityBackgroundJobs}},
		},
		stagedEnvironment(stagedProd, kitchenv1alpha1.EnvironmentProduction))
	h := &stagesHarness{t: t, databases: &memoryDatabases{live: map[string]bool{}}}
	h.client = fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&kitchenv1alpha1.ResourceClaim{}, &kitchenv1alpha1.Environment{}).Build()
	h.claims = &ResourceClaimReconciler{Client: h.client, Scheme: scheme,
		Databases: func(database.Options) (database.Provisioner, error) { return h.databases, nil }}
	return h
}

func (h *stagesHarness) reconcile() *kitchenv1alpha1.ResourceClaim {
	h.t.Helper()
	key := types.NamespacedName{Namespace: PlatformNamespace, Name: stagedClaim}
	if _, err := h.claims.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		h.t.Fatal(err)
	}
	claim := &kitchenv1alpha1.ResourceClaim{}
	if err := h.client.Get(context.Background(), key, claim); client.IgnoreNotFound(err) != nil {
		h.t.Fatal(err)
	}
	return claim
}

func (h *stagesHarness) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *stagesHarness) share(claim *kitchenv1alpha1.ResourceClaim, stages ...string) {
	h.t.Helper()
	claim.Spec.SharedWithStages = stages
	h.must(h.client.Update(context.Background(), claim))
}

// host is the database an environment would be started on, "" while it waits.
func (h *stagesHarness) host(env string, kind kitchenv1alpha1.EnvironmentType) string {
	h.t.Helper()
	release := &kitchenv1alpha1.Release{Spec: kitchenv1alpha1.ReleaseSpec{ConfigSnapshot: kitchenv1alpha1.ConfigSnapshot{
		Env: []kitchenv1alpha1.EnvVar{{Name: "DATABASE_HOST",
			FromResourceClaim: &kitchenv1alpha1.ResourceClaimKeySelector{Name: stagedClaim, Key: "host"}}}}}}
	environments := &EnvironmentReconciler{Client: h.client}
	vars, _, wait, err := environments.resolveEnv(context.Background(), stagedEnvironment(env, kind), release,
		appNamespace(stagedProject))
	h.must(err)
	if wait {
		return ""
	}
	secret := &corev1.Secret{}
	h.must(h.client.Get(context.Background(), types.NamespacedName{
		Namespace: appNamespace(stagedProject), Name: vars[0].ValueFrom.SecretKeyRef.Name}, secret))
	return string(secret.Data["host"])
}

func TestANewStageGetsAnEmptyDatabaseOfItsOwn(t *testing.T) {
	h := newStagesHarness(t, stagedClaimOf(kitchenv1alpha1.ClaimTypePostgres),
		stagedEnvironment(stagedStaging, kitchenv1alpha1.EnvironmentStage))
	claim := h.reconcile()

	production := h.host(stagedProd, kitchenv1alpha1.EnvironmentProduction)
	staging := h.host(stagedStaging, kitchenv1alpha1.EnvironmentStage)
	if production == "" || staging == "" || production == staging {
		t.Fatalf("production reads %q and staging %q", production, staging)
	}
	if len(claim.Spec.SharedWithStages) != 0 {
		t.Errorf("a new claim shares with %v", claim.Spec.SharedWithStages)
	}
	facts := policy.ClaimFacts(stagedEnvironment(stagedStaging, kitchenv1alpha1.EnvironmentStage),
		[]kitchenv1alpha1.ResourceClaim{*claim})
	if facts[0].Provenance != "synthetic" {
		t.Errorf("the policy is told staging reads %q data", facts[0].Provenance)
	}
}

// The upgrade: nothing anybody has running may come up on an empty database.
func TestAStageThatAlreadySharesKeepsSharing(t *testing.T) {
	old := stagedClaimOf(kitchenv1alpha1.ClaimTypePostgres)
	old.Status = kitchenv1alpha1.ResourceClaimStatus{Phase: kitchenv1alpha1.ClaimBound,
		InstanceID: "kitchen-staged-staged-db", InstanceName: "kitchen-staged-staged-db", SecretName: stagedClaim + "-binding"}
	h := newStagesHarness(t, old, stagedEnvironment(stagedStaging, kitchenv1alpha1.EnvironmentStage))

	if !old.StageReadsProduction(stagedStaging) {
		t.Fatal("before the first reconcile the stage must still read production's")
	}
	claim := h.reconcile()
	if !slices.Equal(claim.Spec.SharedWithStages, []string{stagedStaging}) || !claim.Status.StagesSettled {
		t.Fatalf("shares with %v, settled %v", claim.Spec.SharedWithStages, claim.Status.StagesSettled)
	}
	if got := h.host(stagedStaging, kitchenv1alpha1.EnvironmentStage); got != "kitchen-staged-staged-db" {
		t.Fatalf("staging moved to %q", got)
	}

	// A stage added after the upgrade is a new one.
	h.must(h.client.Create(context.Background(), stagedEnvironment(stagedQA, kitchenv1alpha1.EnvironmentStage)))
	claim = h.reconcile()
	if claim.SharesWithStage(stagedQA) || h.host(stagedQA, kitchenv1alpha1.EnvironmentStage) == "kitchen-staged-staged-db" {
		t.Fatal("a stage added later shares production's")
	}
}

func TestMovingAStageOffProductionAndBack(t *testing.T) {
	h := newStagesHarness(t, stagedClaimOf(kitchenv1alpha1.ClaimTypePostgres),
		stagedEnvironment(stagedStaging, kitchenv1alpha1.EnvironmentStage))
	h.share(h.fresh(), stagedStaging)
	claim := h.reconcile()
	production := h.host(stagedProd, kitchenv1alpha1.EnvironmentProduction)
	if h.host(stagedStaging, kitchenv1alpha1.EnvironmentStage) != production || len(h.databases.live) != 1 {
		t.Fatalf("a sharing stage was given something: %v", h.databases.live)
	}

	// Its own takes a while, and the stage stays where it is until then.
	h.databases.coming = func(name string) bool { return strings.Contains(name, stagedStaging) }
	h.share(claim)
	claim = h.reconcile()
	if got := h.host(stagedStaging, kitchenv1alpha1.EnvironmentStage); got != production {
		t.Fatalf("staging left production's database for %q before its own was ready", got)
	}
	if claim.Stage(stagedStaging).Reason != kitchenv1alpha1.ClaimStageProvisioning {
		t.Errorf("the record says %+v", claim.Stage(stagedStaging))
	}

	h.databases.coming = nil
	claim = h.reconcile()
	own := h.host(stagedStaging, kitchenv1alpha1.EnvironmentStage)
	if own == production {
		t.Fatal("staging never moved")
	}

	// Back again: its own database stays until somebody deletes it, and a
	// request to delete one in use is not carried out.
	claim.Spec.DiscardStages = []string{stagedStaging}
	h.must(h.client.Update(context.Background(), claim))
	claim = h.reconcile()
	if !h.databases.live[own] || len(claim.Spec.DiscardStages) != 0 {
		t.Fatalf("a database in use was deleted, or the request kept: %v", claim.Spec.DiscardStages)
	}
	h.share(claim, stagedStaging)
	claim = h.reconcile()
	if h.host(stagedStaging, kitchenv1alpha1.EnvironmentStage) != production || !h.databases.live[own] {
		t.Fatal("going back to production's must keep the stage's own database")
	}
	claim.Spec.DiscardStages = []string{stagedStaging}
	h.must(h.client.Update(context.Background(), claim))
	claim = h.reconcile()
	if h.databases.live[own] || !h.databases.live[production] || claim.Stage(stagedStaging).Exists() {
		t.Fatalf("left behind: %v, %+v", h.databases.live, claim.Stage(stagedStaging))
	}
}

// fresh is the stored claim before its first reconcile.
func (h *stagesHarness) fresh() *kitchenv1alpha1.ResourceClaim {
	h.t.Helper()
	claim := &kitchenv1alpha1.ResourceClaim{}
	h.must(h.client.Get(context.Background(),
		types.NamespacedName{Namespace: PlatformNamespace, Name: stagedClaim}, claim))
	return claim
}

func TestDeletingAClaimFollowsItsPolicyForStages(t *testing.T) {
	for deletion, left := range map[kitchenv1alpha1.ClaimDeletionPolicy]int{
		kitchenv1alpha1.ClaimRetain: 2, kitchenv1alpha1.ClaimDelete: 0,
	} {
		t.Run(string(deletion), func(t *testing.T) {
			claim := stagedClaimOf(kitchenv1alpha1.ClaimTypePostgres)
			claim.Spec.DeletionPolicy = deletion
			h := newStagesHarness(t, claim, stagedEnvironment(stagedStaging, kitchenv1alpha1.EnvironmentStage))
			h.must(h.client.Delete(context.Background(), h.reconcile()))
			h.reconcile()
			if len(h.databases.live) != left {
				t.Errorf("%d databases left, want %d: %v", len(h.databases.live), left, h.databases.live)
			}
			secrets := &corev1.SecretList{}
			h.must(h.client.List(context.Background(), secrets, client.InNamespace(appNamespace(stagedProject))))
			if len(secrets.Items) != 0 {
				t.Errorf("%d binding secrets left", len(secrets.Items))
			}
		})
	}
}

// A stage whose Environment is gone is not a reason to destroy its data.
func TestARemovedStageLeavesItsDatabase(t *testing.T) {
	staging := stagedEnvironment(stagedStaging, kitchenv1alpha1.EnvironmentStage)
	h := newStagesHarness(t, stagedClaimOf(kitchenv1alpha1.ClaimTypePostgres), staging)
	own := h.reconcile().Stage(stagedStaging).InstanceID
	h.must(h.client.Delete(context.Background(), staging))
	claim := h.reconcile()
	if !h.databases.live[own] || claim.Stage(stagedStaging) == nil {
		t.Fatalf("the database or its record went with the stage: %v", h.databases.live)
	}
	if !claim.Stage(stagedStaging).Removed {
		t.Error("the record does not say its environment is gone")
	}
	claim.Spec.DiscardStages = []string{stagedStaging}
	h.must(h.client.Update(context.Background(), claim))
	if claim = h.reconcile(); h.databases.live[own] || claim.Stage(stagedStaging) != nil {
		t.Fatal("the database could not be deleted afterwards")
	}
}

func TestProductionThatBecomesAStageKeepsItsData(t *testing.T) {
	h := newStagesHarness(t, stagedClaimOf(kitchenv1alpha1.ClaimTypePostgres))
	h.reconcile()
	before := h.host(stagedProd, kitchenv1alpha1.EnvironmentProduction)

	project := &kitchenv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: stagedProject, Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.ProjectSpec{Promotion: &kitchenv1alpha1.PromotionPolicySpec{
			Stages: []kitchenv1alpha1.PromotionStage{{Name: "live", Environment: "staged-live"}}}}}
	env := &kitchenv1alpha1.Environment{}
	h.must(h.client.Get(context.Background(), types.NamespacedName{Namespace: PlatformNamespace, Name: stagedProd}, env))
	h.must((&EnvironmentReconciler{Client: h.client}).reconcileType(context.Background(), env, project))

	if env.Spec.Type != kitchenv1alpha1.EnvironmentStage {
		t.Fatalf("the environment is %s", env.Spec.Type)
	}
	// Both before the claim is reconciled and after.
	first := h.host(stagedProd, kitchenv1alpha1.EnvironmentStage)
	h.reconcile()
	if second := h.host(stagedProd, kitchenv1alpha1.EnvironmentStage); first != before || second != before {
		t.Fatalf("the old production went from %q to %q, then %q", before, first, second)
	}
}

// Two claims of one project must not land on one database because their names
// and their stages' spell the same thing.
func TestAStagesNameIsNobodyElses(t *testing.T) {
	for _, limit := range []int{0, 40, 24} {
		stage := naming.Resource{Project: "shop", Claim: "db", Stage: "blue"}.Qualified(limit)
		claim := naming.Resource{Project: "shop", Claim: "db-blue"}.Qualified(limit)
		other := naming.Resource{Project: "shop", Claim: "db", Stage: "green"}.Qualified(limit)
		if stage == claim || stage == other || (limit > 0 && len(stage) > limit) {
			t.Errorf("limit %d: %q, %q, %q", limit, stage, claim, other)
		}
	}
}

// memoryInngest is an account whose environments somebody makes by hand.
type memoryInngest struct {
	inngest.Provisioner
	environments map[string]bool
}

func (m *memoryInngest) Provision(
	_ context.Context, _ naming.Resource, req inngest.Requirements,
) (inngest.Instance, error) {
	name := req.Environment
	if name == "" {
		name = "production"
	}
	if !m.environments[name] {
		return inngest.Instance{}, fmt.Errorf("%w: no event key in %s", inngest.ErrUnsatisfiable, name)
	}
	return inngest.Instance{ID: req.App, Name: name, Environment: name, Binding: inngest.Binding{EventKey: name}}, nil
}

func TestAStageRunsWithoutInngestUntilItsEnvironmentExists(t *testing.T) {
	h := newStagesHarness(t, stagedClaimOf(kitchenv1alpha1.ClaimTypeInngest),
		stagedEnvironment(stagedStaging, kitchenv1alpha1.EnvironmentStage))
	account := &memoryInngest{environments: map[string]bool{"production": true}}
	h.claims.Inngest = func(inngest.Options) (inngest.Provisioner, error) { return account, nil }
	claim := h.reconcile()
	stage := claim.Stage(stagedStaging)
	if stage.Reason != kitchenv1alpha1.ClaimStageUnavailable || !strings.Contains(stage.Message, stagedStaging) {
		t.Fatalf("the record does not say what to create: %+v", stage)
	}

	release := &kitchenv1alpha1.Release{Spec: kitchenv1alpha1.ReleaseSpec{ConfigSnapshot: kitchenv1alpha1.ConfigSnapshot{
		Env: []kitchenv1alpha1.EnvVar{{Name: "INNGEST_EVENT_KEY",
			FromResourceClaim: &kitchenv1alpha1.ResourceClaimKeySelector{Name: stagedClaim, Key: "INNGEST_EVENT_KEY"}}}}}}
	env := stagedEnvironment(stagedStaging, kitchenv1alpha1.EnvironmentStage)
	resolve := func() ([]corev1.EnvVar, claimEffects) {
		vars, effects, wait, err := (&EnvironmentReconciler{Client: h.client}).
			resolveEnv(context.Background(), env, release, appNamespace(stagedProject))
		h.must(err)
		if wait {
			t.Fatal("the stage waits for somebody to visit Inngest")
		}
		return vars, effects
	}
	vars, effects := resolve()
	if len(vars) != 0 || len(effects.unboundInStage) != 1 {
		t.Fatalf("the stage got %v, and says %v", vars, effects.unboundInStage)
	}

	account.environments[stagedStaging] = true
	h.reconcile()
	if vars, _ = resolve(); len(vars) != 1 {
		t.Fatal("the stage did not pick its keys up")
	}
}

func TestAStageMountsAVolumeOfItsOwn(t *testing.T) {
	claim := stagedClaimOf(kitchenv1alpha1.ClaimTypeVolume)
	claim.Spec.Config = &runtime.RawExtension{Raw: []byte(
		`{"volume": {"process": "web", "mountPath": "/data", "size": "1Gi"}}`)}
	h := newStagesHarness(t, claim, stagedEnvironment(stagedStaging, kitchenv1alpha1.EnvironmentStage),
		stagedEnvironment(stagedQA, kitchenv1alpha1.EnvironmentStage),
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "standard", Annotations: map[string]string{
			"storageclass.kubernetes.io/is-default-class": "true"}}})
	h.share(h.fresh(), stagedQA)
	h.reconcile()

	mounted := func(name string, kind kitchenv1alpha1.EnvironmentType) string {
		mounts, waiting, _, err := (&EnvironmentReconciler{Client: h.client}).
			volumeMountsFor(context.Background(), stagedEnvironment(name, kind))
		h.must(err)
		if waiting != "" || len(mounts) != 1 {
			t.Fatalf("%s: waiting on %q with %d mounts", name, waiting, len(mounts))
		}
		return mounts[0].claimName
	}
	production := mounted(stagedProd, kitchenv1alpha1.EnvironmentProduction)
	if got := mounted(stagedQA, kitchenv1alpha1.EnvironmentStage); got != production {
		t.Errorf("the sharing stage mounts %q", got)
	}
	if got := mounted(stagedStaging, kitchenv1alpha1.EnvironmentStage); got == production {
		t.Error("the stage mounts production's volume")
	}

	// A volume a stage left behind is not production's to come back to.
	left := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "left",
		Labels: volumeLabels(claim, stagedStaging)}, Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeReleased}}
	h.must(h.client.Create(context.Background(), left))
	if found, err := h.claims.retainedVolume(context.Background(), claim, ""); err != nil || found != nil {
		t.Errorf("production would take a stage's volume: %v, %v", found, err)
	}
	if found, _ := h.claims.retainedVolume(context.Background(), claim, stagedStaging); found == nil {
		t.Error("the stage would not find its own again")
	}
}
