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
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/provider/database"
	"github.com/Bermos/Kitchen/internal/provider/naming"
	"github.com/Bermos/Kitchen/internal/provider/volume"
)

// What a promotion stage gets from a claim.
//
// A stage is a permanent environment, so what it gets is a second full
// resource of the same claim and not the throwaway copy a preview gets: it is
// provisioned the way production's is, starts empty, has its binding kept in
// step on every pass, and follows the claim's deletionPolicy. Nothing about
// the pipeline destroys it. A stage that is renamed away, set to share
// production's, or deleted leaves its resource on the claim's status until
// somebody discards it by name (spec.discardStages).
//
// A stage named in spec.sharedWithStages reads production's instead.

const (
	// condStagesReady says whether every stage that should have a resource of
	// its own has one. Separate from Ready because production's binding works
	// either way.
	condStagesReady = "StagesReady"

	// ConditionStagesReady and the two reasons beside it are exported for the
	// API's severity table.
	ConditionStagesReady = condStagesReady
	// ReasonStageProvisioning is a stage's resource still being created.
	ReasonStageProvisioning = "StageProvisioning"
	// ReasonStageUnavailable is a stage running without the claim because
	// somebody has to create its resource at the provider first.
	ReasonStageUnavailable = "StageUnavailable"

	// reasonBranchProvisioning is branchReason's word for a resource the
	// provider is still making.
	reasonBranchProvisioning = "BranchProvisioning"
)

// claimStager is a contract's provisioner as the stage machinery sees it: a
// full resource, created and destroyed the way the claim's own is.
type claimStager struct {
	provision   func(ctx context.Context, env *kitchenv1alpha1.Environment, res naming.Resource) (claimStageResult, error)
	deprovision func(ctx context.Context, instanceID string) error
	// retain is what deleting the claim under Retain does to the resource.
	// Nil leaves it exactly as it is.
	retain func(ctx context.Context, instanceID string) error
	idler  claimIdler
	// reissues says provisioning mints a new credential every time it is
	// asked, so it is asked only while the binding Secret is missing.
	reissues bool
	// byHand says the resource is created by somebody at the provider rather
	// than by the platform, so a stage runs without it instead of waiting.
	byHand bool
}

type claimStageResult struct {
	ID        string
	Name      string
	Residency string
	Data      map[string][]byte
}

// settleStages records, once per claim, which stages were already reading
// production's resource when stages began to get their own. They go into
// spec.sharedWithStages, so an upgrade moves nobody's data and the sharing
// becomes something a person can see and end.
//
// A claim that has never bound has no stage reading it, so there is nothing
// to write down and every stage gets its own.
func (r *ResourceClaimReconciler) settleStages(ctx context.Context, claim *kitchenv1alpha1.ResourceClaim) error {
	claimType, known := claim.Type()
	if !known || !claimType.StageOwned || claim.Status.StagesSettled {
		return nil
	}
	if claim.Status.Phase == kitchenv1alpha1.ClaimBound || claim.Status.InstanceID != "" ||
		claim.Status.SecretName != "" || claim.Status.Volume != nil {
		stages, err := r.stagesOf(ctx, claim)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(stages))
		for i := range stages {
			names = append(names, stages[i].Name)
		}
		if err := r.updateClaimSpec(ctx, claim, func(spec *kitchenv1alpha1.ResourceClaimSpec) {
			spec.SharedWithStages = withNames(spec.SharedWithStages, names...)
		}); err != nil {
			return err
		}
	}
	// The spec goes first and the mark second: a claim marked before its list
	// was written would hand every stage an empty resource.
	claim.Status.StagesSettled = true
	return r.Status().Update(ctx, claim)
}

// withNames is a set of names with others added, in a stable order.
func withNames(names []string, others ...string) []string {
	out := slices.Clone(names)
	for _, name := range others {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// updateClaimSpec writes the claim's spec without losing what this reconcile
// has already worked out about its status.
func (r *ResourceClaimReconciler) updateClaimSpec(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	change func(spec *kitchenv1alpha1.ResourceClaimSpec),
) error {
	written := claim.DeepCopy()
	change(&written.Spec)
	if err := r.Update(ctx, written); err != nil {
		return err
	}
	claim.ObjectMeta = written.ObjectMeta
	claim.Spec = written.Spec
	return nil
}

// stagesOf is every live stage Environment of the claim's project, by name.
func (r *ResourceClaimReconciler) stagesOf(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
) ([]kitchenv1alpha1.Environment, error) {
	environments := &kitchenv1alpha1.EnvironmentList{}
	if err := r.List(ctx, environments, client.InNamespace(claim.Namespace)); err != nil {
		return nil, err
	}
	var stages []kitchenv1alpha1.Environment
	for _, env := range environments.Items {
		if env.Spec.ProjectRef.Name == claim.Spec.ProjectRef.Name &&
			env.Spec.Type == kitchenv1alpha1.EnvironmentStage && env.DeletionTimestamp.IsZero() {
			stages = append(stages, env)
		}
	}
	sort.Slice(stages, func(a, b int) bool { return stages[a].Name < stages[b].Name })
	return stages, nil
}

// reconcileStages gives each stage that does not share production's resource
// one of its own, and keeps its binding in step. A returned error is on the
// StagesReady condition too, and the claim stays bound.
func (r *ResourceClaimReconciler) reconcileStages(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	stager claimStager,
	appNS string,
	provider string,
) error {
	return r.eachStage(ctx, claim, provider,
		func(stage kitchenv1alpha1.ClaimStage) error {
			return r.destroyStage(ctx, appNS, stager, stage)
		},
		func(env *kitchenv1alpha1.Environment, stage *kitchenv1alpha1.ClaimStage) error {
			return r.reconcileStage(ctx, claim, stager, appNS, env, stage)
		})
}

// eachStage walks the project's stages through one contract's way of
// destroying and of reconciling a stage's resource, and records the outcome.
// It is what a claim with binding Secrets and a volume claim have in common.
func (r *ResourceClaimReconciler) eachStage(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	provider string,
	destroy func(stage kitchenv1alpha1.ClaimStage) error,
	reconcile func(env *kitchenv1alpha1.Environment, stage *kitchenv1alpha1.ClaimStage) error,
) error {
	stages, err := r.stagesOf(ctx, claim)
	if err != nil {
		return stagesNotReady(claim, kitchenv1alpha1.ClaimStageFailed, err)
	}
	if err := r.discardStages(ctx, claim, stages, destroy); err != nil {
		return stagesNotReady(claim, "DiscardFailed", err)
	}

	records := map[string]kitchenv1alpha1.ClaimStage{}
	for _, stage := range claim.Status.Stages {
		records[stage.Environment] = stage
	}
	var problems []string
	var first error
	reason := ""
	for i := range stages {
		env := &stages[i]
		stage, existed := records[env.Name]
		stage.Environment, stage.Removed = env.Name, false
		// A record of a resource nobody was reading is not a first one.
		hadOwn := existed && stage.Exists()
		if err := reconcile(env, &stage); err != nil {
			problems = append(problems, env.Name+": "+err.Error())
			if first == nil {
				first = err
			}
			// A failure outranks a resource that is merely on its way.
			if reason == "" || reason == ReasonStageProvisioning {
				reason = stageConditionReason(stage.Reason, err)
			}
		}
		records[env.Name] = stage
		if !hadOwn && stage.Exists() {
			r.recordDataClassDeclaration(ctx, claim, env.Name, stage.Provenance, provider)
		}
	}

	live := map[string]bool{}
	for i := range stages {
		live[stages[i].Name] = true
	}
	claim.Status.Stages = claim.Status.Stages[:0]
	own := 0
	for name, stage := range records {
		// An Environment that is gone keeps its record only while there is a
		// resource to account for.
		if !live[name] {
			if !stage.Exists() {
				continue
			}
			stage.Shared, stage.Removed = false, true
		} else if !stage.Shared {
			own++
		}
		claim.Status.Stages = append(claim.Status.Stages, stage)
	}
	sort.Slice(claim.Status.Stages, func(a, b int) bool {
		return claim.Status.Stages[a].Environment < claim.Status.Stages[b].Environment
	})

	if first != nil {
		setClaimCondition(claim, condStagesReady, metav1.ConditionFalse, reason, strings.Join(problems, "; "))
		return first
	}
	if len(stages) == 0 {
		meta.RemoveStatusCondition(&claim.Status.Conditions, condStagesReady)
		return nil
	}
	setClaimCondition(claim, condStagesReady, metav1.ConditionTrue, "StagesReady",
		fmt.Sprintf("%d of %d stage(s) have a resource of their own; the rest share production's", own, len(stages)))
	return nil
}

func stagesNotReady(claim *kitchenv1alpha1.ResourceClaim, reason string, err error) error {
	setClaimCondition(claim, condStagesReady, metav1.ConditionFalse, reason, err.Error())
	return err
}

// stageConditionReason is the condition's word for one stage's problem. The
// error is asked as well as the record, because a stage whose database is only
// restarting has a binding that stands and so nothing on its record.
func stageConditionReason(reason string, err error) string {
	switch {
	case reason == kitchenv1alpha1.ClaimStageUnavailable:
		return ReasonStageUnavailable
	case branchReason(err) == reasonBranchProvisioning:
		return ReasonStageProvisioning
	}
	return kitchenv1alpha1.ClaimStageFailed
}

// discardStages destroys the stage resources spec.discardStages names and
// takes the names off it again.
//
// A stage that reads its own resource is passed over: the API refuses that
// request, and a discard that raced the stage going back to its own must not
// take the database from under it.
//
// The status is written before the request is cleared, so a crash between the
// two repeats a deletion that finds nothing rather than leaving a record of a
// resource that is gone.
func (r *ResourceClaimReconciler) discardStages(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	stages []kitchenv1alpha1.Environment,
	destroy func(stage kitchenv1alpha1.ClaimStage) error,
) error {
	if len(claim.Spec.DiscardStages) == 0 {
		return nil
	}
	for _, name := range claim.Spec.DiscardStages {
		live := slices.ContainsFunc(stages, func(env kitchenv1alpha1.Environment) bool { return env.Name == name })
		stage := claim.Stage(name)
		if stage == nil || (live && !claim.SharesWithStage(name)) {
			continue
		}
		if err := destroy(*stage); err != nil {
			return fmt.Errorf("destroying the resource of stage %s: %w", name, err)
		}
		claim.Status.Stages = slices.DeleteFunc(claim.Status.Stages, func(s kitchenv1alpha1.ClaimStage) bool {
			return s.Environment == name
		})
	}
	if err := r.Status().Update(ctx, claim); err != nil {
		return err
	}
	return r.updateClaimSpec(ctx, claim, func(spec *kitchenv1alpha1.ResourceClaimSpec) {
		spec.DiscardStages = nil
	})
}

// reconcileStage brings one stage's record up to date: sharing, parked, or
// provisioned with its binding written.
func (r *ResourceClaimReconciler) reconcileStage(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	stager claimStager,
	appNS string,
	env *kitchenv1alpha1.Environment,
	stage *kitchenv1alpha1.ClaimStage,
) error {
	sharing := claim.SharesWithStage(env.Name)
	if sharing {
		stage.Shared = true
		// One the provider had started on is seen through to the end, because
		// until it has an identifier nobody could discard it.
		if stage.Reason != kitchenv1alpha1.ClaimStageProvisioning {
			stage.Reason, stage.Message = "", ""
			if stage.Exists() {
				return parkStage(ctx, stager.idler, stage, true)
			}
			return nil
		}
	}

	bound, err := r.stageBound(ctx, appNS, *stage)
	if err != nil {
		return err
	}
	parked := env.Parked()
	if bound && parked {
		return parkStage(ctx, stager.idler, stage, true)
	}
	if err := parkStage(ctx, stager.idler, stage, false); err != nil {
		return err
	}
	if bound && stager.reissues {
		stage.Shared, stage.Reason, stage.Message = sharing, "", ""
		return nil
	}

	result, err := stager.provision(ctx, env, naming.Resource{
		Project: claim.Spec.ProjectRef.Name,
		Claim:   claim.Name,
		Stage:   env.Name,
		Name:    stage.InstanceName,
	})
	if err != nil {
		if bound && !stage.Shared {
			// The binding the stage is reading still stands, as it does for
			// the claim's own.
			return err
		}
		stage.Message = err.Error()
		switch {
		case stager.byHand:
			stage.Reason = kitchenv1alpha1.ClaimStageUnavailable
		case branchReason(err) == reasonBranchProvisioning:
			stage.Reason = kitchenv1alpha1.ClaimStageProvisioning
		default:
			stage.Reason = kitchenv1alpha1.ClaimStageFailed
		}
		return err
	}
	secretName := claimBranchSecretName(claim.Name, env.Name)
	if err := r.writeBindingSecret(ctx, claim, appNS, secretName, result.Data); err != nil {
		return err
	}
	stage.InstanceID = result.ID
	stage.InstanceName = result.Name
	stage.SecretName = secretName
	stage.Residency = result.Residency
	stage.Provenance = string(database.ProvenanceSynthetic)
	stage.Shared = sharing
	stage.Reason, stage.Message = "", ""
	return nil
}

// stageBound reports whether the stage has a resource and its Secret is there.
func (r *ResourceClaimReconciler) stageBound(
	ctx context.Context,
	appNS string,
	stage kitchenv1alpha1.ClaimStage,
) (bool, error) {
	if stage.InstanceID == "" || stage.SecretName == "" {
		return false, nil
	}
	err := r.Get(ctx, types.NamespacedName{Namespace: appNS, Name: stage.SecretName}, &corev1.Secret{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// parkStage takes a stage's own resource down to no compute while nothing is
// reading it, and brings it back.
func parkStage(ctx context.Context, idler claimIdler, stage *kitchenv1alpha1.ClaimStage, parked bool) error {
	if idler == nil || stage.InstanceID == "" {
		stage.Idle = false
		return nil
	}
	if stage.Idle == parked {
		return nil
	}
	act := idler.wakeBranch
	if parked {
		act = idler.idleBranch
	}
	if err := act(ctx, stage.InstanceID); err != nil {
		return fmt.Errorf("parking or waking the resource of stage %s: %w", stage.Environment, err)
	}
	stage.Idle = parked
	return nil
}

func (r *ResourceClaimReconciler) destroyStage(
	ctx context.Context,
	appNS string,
	stager claimStager,
	stage kitchenv1alpha1.ClaimStage,
) error {
	if stage.InstanceID != "" && stager.deprovision != nil {
		if err := stager.deprovision(ctx, stage.InstanceID); err != nil {
			return err
		}
	}
	return r.deleteStageSecret(ctx, appNS, stage)
}

func (r *ResourceClaimReconciler) deleteStageSecret(
	ctx context.Context,
	appNS string,
	stage kitchenv1alpha1.ClaimStage,
) error {
	if stage.SecretName == "" {
		return nil
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: stage.SecretName, Namespace: appNS}}
	return client.IgnoreNotFound(r.Delete(ctx, secret))
}

// finalizeStages applies the claim's deletionPolicy to every stage's own
// resource, exactly as it applies to production's. A zero stager is a claim
// whose Connection is gone: the Secrets go and the provider is not asked.
func (r *ResourceClaimReconciler) finalizeStages(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	stager claimStager,
	appNS string,
) error {
	for _, stage := range claim.Status.Stages {
		if claim.Spec.DeletionPolicy == kitchenv1alpha1.ClaimDelete {
			if err := r.destroyStage(ctx, appNS, stager, stage); err != nil {
				return err
			}
			continue
		}
		if stage.InstanceID != "" && stager.retain != nil {
			if err := stager.retain(ctx, stage.InstanceID); err != nil {
				return err
			}
		}
		if err := r.deleteStageSecret(ctx, appNS, stage); err != nil {
			return err
		}
	}
	return nil
}

// reconcileStageVolumes is reconcileStages for a volume, whose resource is a
// PersistentVolumeClaim with no Secret in front of it.
func (r *ResourceClaimReconciler) reconcileStageVolumes(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	appNS, className string,
	req volume.Requirements,
	mode corev1.PersistentVolumeAccessMode,
) error {
	return r.eachStage(ctx, claim, volume.ProviderName,
		func(stage kitchenv1alpha1.ClaimStage) error { return r.destroyStageVolume(ctx, appNS, stage) },
		func(env *kitchenv1alpha1.Environment, stage *kitchenv1alpha1.ClaimStage) error {
			stage.Shared = claim.SharesWithStage(env.Name)
			if stage.Shared {
				return nil
			}
			name := previewVolumeClaimName(claim.Name, env.Name)
			boundTo, err := r.ensureVolume(ctx, claim, appNS, name, env.Name, className, req, mode)
			if err != nil {
				stage.Reason, stage.Message = kitchenv1alpha1.ClaimStageFailed, err.Error()
				return err
			}
			stage.VolumeClaimName = name
			stage.PersistentVolume = boundTo
			stage.Provenance = string(database.ProvenanceSynthetic)
			stage.Reason, stage.Message = "", ""
			return nil
		})
}

// boundVolumeWithheld is why a stage mounts nothing from a bound volume only
// one pod can attach.
const boundVolumeWithheld = "the volume attaches to one pod at a time and production has it, " +
	"and the claim does not share it with this stage"

// recordBoundVolumeStages records what each stage gets from a volume somebody
// else made. There is one such volume and no second to cut, so a stage that
// does not share it mounts the same one read-only, or nothing where only one
// pod can attach it.
func (r *ResourceClaimReconciler) recordBoundVolumeStages(
	ctx context.Context,
	claim *kitchenv1alpha1.ResourceClaim,
	mode corev1.PersistentVolumeAccessMode,
) error {
	stages, err := r.stagesOf(ctx, claim)
	if err != nil {
		return err
	}
	claim.Status.Stages = nil
	for i := range stages {
		stage := kitchenv1alpha1.ClaimStage{
			Environment: stages[i].Name,
			Shared:      claim.SharesWithStage(stages[i].Name),
			Provenance:  string(database.ProvenanceProduction),
		}
		if !stage.Shared && volume.AttachesOnce(mode) {
			stage.Provenance = ""
			stage.Reason, stage.Message = kitchenv1alpha1.ClaimStageUnavailable, boundVolumeWithheld
		}
		claim.Status.Stages = append(claim.Status.Stages, stage)
	}
	return nil
}

// destroyStageVolume deletes a stage's volume with what is on it. The
// PersistentVolume was set to outlive its claim when it bound, so that is
// taken back first.
func (r *ResourceClaimReconciler) destroyStageVolume(
	ctx context.Context,
	appNS string,
	stage kitchenv1alpha1.ClaimStage,
) error {
	if stage.PersistentVolume != "" {
		err := r.setReclaimPolicy(ctx, stage.PersistentVolume, corev1.PersistentVolumeReclaimDelete)
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	if stage.VolumeClaimName == "" {
		return nil
	}
	return r.deleteVolumeClaim(ctx, appNS, stage.VolumeClaimName)
}

// keepReadingProduction puts an environment that is about to stop being
// production on every claim's list of sharing stages, so that a change of
// pipeline does not swap its data for an empty resource.
func (r *EnvironmentReconciler) keepReadingProduction(ctx context.Context, env *kitchenv1alpha1.Environment) error {
	claims := &kitchenv1alpha1.ResourceClaimList{}
	if err := r.List(ctx, claims, client.InNamespace(env.Namespace)); err != nil {
		return err
	}
	problems := make([]error, 0, len(claims.Items))
	for i := range claims.Items {
		claim := &claims.Items[i]
		claimType, known := claim.Type()
		if !known || !claimType.StageOwned || claim.Spec.ProjectRef.Name != env.Spec.ProjectRef.Name ||
			!claim.DeletionTimestamp.IsZero() || claim.SharesWithStage(env.Name) {
			continue
		}
		claim.Spec.SharedWithStages = withNames(claim.Spec.SharedWithStages, env.Name)
		problems = append(problems, client.IgnoreNotFound(r.Update(ctx, claim)))
	}
	return errors.Join(problems...)
}
