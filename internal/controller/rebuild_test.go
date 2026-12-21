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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/clickhouse"
)

func TestSameContentIgnoresOnlyTheBuild(t *testing.T) {
	base := kitchenv1alpha1.ReleaseSpec{
		ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: "shop"},
		BuildRef:   kitchenv1alpha1.LocalObjectReference{Name: "shop-bld-1"},
		Image:      "r/shop@sha256:1",
		Workloads:  []kitchenv1alpha1.WorkloadImage{{Name: "worker", Image: "r/shop/worker@sha256:1"}},
		ConfigSnapshot: kitchenv1alpha1.ConfigSnapshot{
			Env: []kitchenv1alpha1.EnvVar{{Name: "A", Value: "1"}},
		},
	}
	otherBuild := base
	otherBuild.BuildRef = kitchenv1alpha1.LocalObjectReference{Name: "shop-bld-2"}
	otherImage := base
	otherImage.Image = "r/shop@sha256:2"
	otherWorkload := base
	otherWorkload.Workloads = []kitchenv1alpha1.WorkloadImage{{Name: "worker", Image: "r/shop/worker@sha256:2"}}
	otherSetting := base
	otherSetting.ConfigSnapshot = kitchenv1alpha1.ConfigSnapshot{Env: []kitchenv1alpha1.EnvVar{{Name: "A", Value: "2"}}}

	cases := []struct {
		name  string
		other kitchenv1alpha1.ReleaseSpec
		want  bool
	}{
		{"another build of the same content", otherBuild, true},
		{"the web image moved", otherImage, false},
		{"a workload's image moved", otherWorkload, false},
		{"a setting changed", otherSetting, false},
	}
	for _, c := range cases {
		same, err := sameContent(base, c.other)
		if err != nil {
			t.Fatal(err)
		}
		if same != c.want {
			t.Errorf("%s: sameContent = %v, want %v", c.name, same, c.want)
		}
	}
}

func TestRebuiltReleaseNameIsOfTheContentAndTheCommit(t *testing.T) {
	const sha = "8f3a2c1d0abc456789ab"
	commit := releaseName("shop", sha)
	spec := kitchenv1alpha1.ReleaseSpec{Image: "r/shop@sha256:1",
		BuildRef:  kitchenv1alpha1.LocalObjectReference{Name: "shop-bld-1"},
		Workloads: []kitchenv1alpha1.WorkloadImage{{Name: "worker", Image: "r/shop/worker@sha256:1"}}}
	name := mustRebuiltName(t, "shop", sha, spec)
	if !strings.HasPrefix(name, commit+rebuildInfix) || len(name) != len(commit)+len(rebuildInfix)+2*redeployFingerprintLength {
		t.Errorf("name = %q, want %q plus a fingerprint", name, commit+rebuildInfix)
	}

	again := spec
	again.BuildRef = kitchenv1alpha1.LocalObjectReference{Name: "shop-bld-2"}
	if got := mustRebuiltName(t, "shop", sha, again); got != name {
		t.Errorf("the same content built twice named %q and %q", name, got)
	}
	setting := spec
	setting.ConfigSnapshot = kitchenv1alpha1.ConfigSnapshot{Env: []kitchenv1alpha1.EnvVar{{Name: "A", Value: "b"}}}
	if got := mustRebuiltName(t, "shop", sha, setting); got == name {
		t.Errorf("a changed setting kept the name %q", got)
	}
	if got := mustRebuiltName(t, "shop", "0000000000004567890a", spec); strings.TrimPrefix(got, "shop-rel-000000000000") == strings.TrimPrefix(name, commit) {
		t.Errorf("another commit's same content carried the same fingerprint: %q and %q", name, got)
	}
}

// At a project name long enough that the commit cannot be spelled whole, the
// commit is shortened before it is dropped, and it is in the fingerprint
// either way: two commits of one project never share a rebuilt name.
func TestRebuiltReleaseNameKeepsTheCommitAtEveryLength(t *testing.T) {
	spec := kitchenv1alpha1.ReleaseSpec{Image: "r/p@sha256:1"}
	for length := 1; length <= 63; length++ {
		project := strings.Repeat("p", length)
		first := mustRebuiltName(t, project, "8f3a2c1d0abc456789ab", spec)
		second := mustRebuiltName(t, project, "8f3a2c1d0abd456789ab", spec)
		if len(first) > maxReleaseNameLength {
			t.Fatalf("project of %d: name is %d characters, past %d: %q", length, len(first), maxReleaseNameLength, first)
		}
		if first == second {
			t.Fatalf("project of %d: two commits share the name %q", length, first)
		}
		if !strings.Contains(first, "-rel-8f3a2c1") {
			t.Errorf("project of %d: name %q lost the commit", length, first)
		}
		if strings.Contains(first, "--") {
			t.Errorf("project of %d: name %q has a doubled separator", length, first)
		}
	}
}

func TestRedeployNamesAreUnchangedByTheSharedFingerprint(t *testing.T) {
	// The redeploy's names were fingerprinted before the rebuild shared the
	// code, and a name once given has to keep meaning the same content.
	spec := kitchenv1alpha1.ReleaseSpec{Image: "r/shop@sha256:1"}
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(encoded)
	want := "shop-rel-8f3a2c1d0abc" + redeployInfix + hex.EncodeToString(sum[:redeployFingerprintLength])
	got, err := RedeployReleaseName("shop-rel-8f3a2c1d0abc", spec)
	if err != nil || got != want {
		t.Errorf("RedeployReleaseName = %q, %v; want %q", got, err, want)
	}
}

func mustRebuiltName(t *testing.T, project, sha string, spec kitchenv1alpha1.ReleaseSpec) string {
	t.Helper()
	name, err := RebuiltReleaseName(project, sha, spec)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

// A build that loses the race to create its commit's Release — another build
// of the same commit created it between the read and the write — leaves the
// audit log saying so: the creation it recorded beforehand is followed by a
// record that it was not performed, and the creation it then made is of its
// own Release.
func TestALostCreateRaceIsCorrectedInTheAuditLog(t *testing.T) {
	const (
		project = "shop"
		sha     = "8f3a2c1d0abc456789ab"
	)
	ctx := context.Background()
	commitName := releaseName(project, sha)
	theirs := &kitchenv1alpha1.Release{
		ObjectMeta: metav1.ObjectMeta{Name: commitName, Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.ReleaseSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: project},
			BuildRef:   kitchenv1alpha1.LocalObjectReference{Name: "shop-bld-theirs"},
			Image:      "r/shop@sha256:theirs",
		},
	}
	c := fake.NewClientBuilder().WithScheme(sweepScheme(t)).WithObjects(theirs).Build()
	r := &BuildReconciler{
		Client: c,
		// The direct read lands just before the other build's create.
		APIReader: &hidingReader{Reader: c, release: commitName, misses: 1},
	}
	ours := &kitchenv1alpha1.Release{
		ObjectMeta: metav1.ObjectMeta{Name: commitName, Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.ReleaseSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: project},
			BuildRef:   kitchenv1alpha1.LocalObjectReference{Name: "shop-bld-ours"},
			Image:      "r/shop@sha256:ours",
		},
	}
	type entry struct {
		name, operation, to, outcome, commitRelease string
	}
	var log []entry
	record := func(transition audit.Transition) error {
		outcome, _ := transition.Details["outcome"].(string)
		commitRelease, _ := transition.Details["commitRelease"].(string)
		log = append(log, entry{transition.Object.GetName(), transition.Operation, transition.To, outcome, commitRelease})
		return nil
	}
	created := audit.Transition{
		Kind: audit.KindRelease, Operation: clickhouse.AuditCreate, To: ours.Spec.Image,
		Details: map[string]any{"build": "shop-bld-ours"},
	}

	name, err := r.cutRelease(ctx, ours, project, sha, created, record)
	if err != nil {
		t.Fatal(err)
	}
	rebuilt := mustRebuiltName(t, project, sha, ours.Spec)
	if name != rebuilt {
		t.Fatalf("cut %q, want the rebuilt %q: the commit's release holds another build's image", name, rebuilt)
	}
	want := []entry{
		{commitName, clickhouse.AuditCreate, ours.Spec.Image, "", ""},
		{commitName, "", "", outcomeAlreadyExisted, ""},
		{rebuilt, clickhouse.AuditCreate, ours.Spec.Image, "", commitName},
	}
	if !reflect.DeepEqual(log, want) {
		t.Fatalf("audit records = %+v\nwant %+v", log, want)
	}
	if created.Details["commitRelease"] != nil || created.Details["outcome"] != nil {
		t.Errorf("the caller's record was written to: %+v", created.Details)
	}
}
