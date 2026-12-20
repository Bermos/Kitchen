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
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/audit"
)

// fakeRegistry is a registry that is a map: repository → tag → digest, and
// the manifests it holds by digest.
type fakeRegistry struct {
	tags      map[string]map[string]string
	manifests map[string]*RegistryManifest
	// fail makes reading this repository's tags fail.
	fail map[string]bool
	// calls is every write, in order: "tag repo:tag" and "untag repo:tag".
	calls []string
}

func newFakeRegistry() *fakeRegistry {
	return &fakeRegistry{
		tags:      map[string]map[string]string{},
		manifests: map[string]*RegistryManifest{},
		fail:      map[string]bool{},
	}
}

// image adds a manifest and answers its digest.
func (f *fakeRegistry) image(seed string, children ...string) string {
	sum := sha256.Sum256([]byte(seed))
	digest := "sha256:" + hex.EncodeToString(sum[:])
	f.manifests[digest] = &RegistryManifest{
		Digest: digest, MediaType: "application/vnd.oci.image.manifest.v1+json",
		Raw: []byte(seed), Children: children,
	}
	return digest
}

func (f *fakeRegistry) put(repository, tag, digest string) {
	if f.tags[repository] == nil {
		f.tags[repository] = map[string]string{}
	}
	f.tags[repository][tag] = digest
}

func (f *fakeRegistry) Catalog(context.Context) ([]string, error) {
	out := make([]string, 0, len(f.tags))
	for repository := range f.tags {
		out = append(out, repository)
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeRegistry) Tags(_ context.Context, repository string) ([]string, error) {
	if f.fail[repository] {
		return nil, errors.New("connection reset")
	}
	out := make([]string, 0, len(f.tags[repository]))
	for tag := range f.tags[repository] {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeRegistry) Manifest(_ context.Context, repository, reference string) (*RegistryManifest, error) {
	digest := reference
	if !strings.HasPrefix(reference, "sha256:") {
		var ok bool
		if digest, ok = f.tags[repository][reference]; !ok {
			return nil, ErrRegistryNotFound
		}
	}
	manifest, ok := f.manifests[digest]
	if !ok {
		return nil, ErrRegistryNotFound
	}
	return manifest, nil
}

func (f *fakeRegistry) Tag(_ context.Context, repository, tag string, manifest *RegistryManifest) error {
	f.calls = append(f.calls, "tag "+repository+":"+tag)
	f.put(repository, tag, manifest.Digest)
	return nil
}

func (f *fakeRegistry) Untag(_ context.Context, repository, tag string) error {
	f.calls = append(f.calls, "untag "+repository+":"+tag)
	delete(f.tags[repository], tag)
	return nil
}

func (f *fakeRegistry) tagsOf(repository string) []string {
	out := make([]string, 0, len(f.tags[repository]))
	for tag := range f.tags[repository] {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}

type refusingAudit struct{}

func (refusingAudit) Record(context.Context, audit.Transition) error {
	return errors.New("the audit log could not be reached")
}

func registryPruneScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := kitchenv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func pruneKitchen() *kitchenv1alpha1.Kitchen {
	return &kitchenv1alpha1.Kitchen{
		ObjectMeta: metav1.ObjectMeta{Name: KitchenSingletonName},
		Spec: kitchenv1alpha1.KitchenSpec{
			BaseDomain: "bermos.dev",
			Registry:   kitchenv1alpha1.ImageRegistrySpec{Enabled: true},
			Builds:     kitchenv1alpha1.BuildsSpec{ReleaseRetention: 10},
		},
	}
}

func pruneProject(name string) *kitchenv1alpha1.Project {
	return &kitchenv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.ProjectSpec{Source: kitchenv1alpha1.ProjectSourceSpec{
			Git: &kitchenv1alpha1.GitSourceSpec{Repo: "acme/" + name, ProductionBranch: "main"},
		}},
	}
}

func pruneRelease(name, project, image string, workloads ...kitchenv1alpha1.WorkloadImage) *kitchenv1alpha1.Release {
	return &kitchenv1alpha1.Release{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.ReleaseSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: project},
			Image:      image, Workloads: workloads,
		},
	}
}

func pruneEnvironment(name, project, release string) *kitchenv1alpha1.Environment {
	return &kitchenv1alpha1.Environment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.EnvironmentSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: project},
			ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: release},
		},
	}
}

func pruneBuild(name, project, sha string, phase kitchenv1alpha1.BuildPhase, created, completed time.Time) *kitchenv1alpha1.Build {
	build := &kitchenv1alpha1.Build{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: PlatformNamespace, CreationTimestamp: metav1.NewTime(created),
		},
		Spec: kitchenv1alpha1.BuildSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: project},
			Git:        kitchenv1alpha1.GitRevision{SHA: sha, Branch: "main"},
		},
		Status: kitchenv1alpha1.BuildStatus{Phase: phase},
	}
	if !completed.IsZero() {
		build.Status.CompletedAt = ptr.To(metav1.NewTime(completed))
	}
	return build
}

func ref(repository, tag, digest string) string {
	return testRegistryHost + "/" + repository + ":" + tag + "@" + digest
}

const (
	shaA = "aaaaaaaaaaaa1111"
	shaB = "bbbbbbbbbbbb2222"
	shaC = "cccccccccccc3333"
	shaD = "dddddddddddd4444"
	shaE = "eeeeeeeeeeee5555"
	shaF = "ffffffffffff6666"
	shaO = "000000000000aaaa"
	shaL = "111111111111bbbb"
)

// TestRegistryPruneKeepsWhatReleasesNeed is #655's acceptance test, and the
// rest of the rule beside it: a rolled-back production, a preview older than
// any window and a quiet workload in a busy repository keep their images while
// newer images nothing needs are removed.
func TestRegistryPruneKeepsWhatReleasesNeed(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reg := newFakeRegistry()

	// shop: production rolled back to A, whose tag names an index; a
	// preview on B, months old; a build of D running; F failed hours ago;
	// O was a release that has since been pruned.
	childA := reg.image("shop A amd64")
	indexA := reg.image("shop A index", childA)
	digestB := reg.image("shop B")
	digestD := reg.image("shop D")
	digestF := reg.image("shop F")
	digestO := reg.image("shop O")
	cache := reg.image("shop cache")
	reg.put("shop", shortSHA(shaA), indexA)
	reg.put("shop", shortSHA(shaB), digestB)
	reg.put("shop", shortSHA(shaD), digestD)
	reg.put("shop", shortSHA(shaF), digestF)
	reg.put("shop", shortSHA(shaO), digestO)
	reg.put("shop", "buildcache", cache)
	reg.put("shop", "buildcache-feature-x", cache)
	reg.put("shop", "latest", digestO)
	reg.put("shop", "sha256-"+strings.TrimPrefix(childA, "sha256:")+".att", reg.image("att A"))
	reg.put("shop", "sha256-"+strings.TrimPrefix(digestO, "sha256:")+".att", reg.image("att O"))
	reg.put("shop", "sha256-"+strings.TrimPrefix(digestF, "sha256:")+".att", reg.image("att F"))

	// shop/worker: the quiet workload. Its only image is from the rolled-back
	// release, and five newer images of the web process do not push it out.
	worker := reg.image("worker A")
	reg.put("shop/worker", shortSHA(shaA), worker)
	reg.put("shop/worker", "buildcache", reg.image("worker cache"))

	// quiet: C was built twice, and the tag moved to the second build's
	// digest — the Release still names the first. E is gone altogether.
	firstC := reg.image("quiet C first")
	secondC := reg.image("quiet C second")
	digestE := "sha256:" + strings.Repeat("e", 64)
	reg.put("quiet", shortSHA(shaC), secondC)
	reg.put("quiet", registryKeepTagFor(reg.image("long gone")), reg.manifests[digestO].Digest)

	// shop-worker: the layout from before workloads nested. No project owns
	// it; one of its images is still referenced, one is not.
	legacyKept := reg.image("legacy kept")
	reg.put("shop-worker", shortSHA(shaL), legacyKept)
	reg.put("shop-worker", "222222222222", reg.image("legacy unused"))
	reg.put("shop-worker", "buildcache", reg.image("legacy cache"))

	objects := []client.Object{
		pruneKitchen(), pruneProject("shop"), pruneProject("quiet"),
		pruneRelease("shop-rel-a", "shop", ref("shop", shortSHA(shaA), childA),
			kitchenv1alpha1.WorkloadImage{Name: "worker", Image: ref("shop/worker", shortSHA(shaA), worker)}),
		pruneRelease("shop-rel-b", "shop", ref("shop", shortSHA(shaB), digestB)),
		pruneRelease("quiet-rel-c", "quiet", ref("quiet", shortSHA(shaC), firstC)),
		pruneRelease("quiet-rel-e", "quiet", ref("quiet", shortSHA(shaE), digestE)),
		pruneRelease("shop-rel-l", "shop", ref("shop-worker", shortSHA(shaL), legacyKept)),
		pruneRelease("vendored-rel", "shop", "ghcr.io/vendor/app@sha256:"+strings.Repeat("1", 64)),
		pruneEnvironment("shop-production", "shop", "shop-rel-a"),
		pruneEnvironment("shop-pr-3", "shop", "shop-rel-b"),
		pruneEnvironment("quiet-production", "quiet", "quiet-rel-e"),
		pruneBuild("shop-bld-d", "shop", shaD, kitchenv1alpha1.BuildRunning, now.Add(-10*time.Minute), time.Time{}),
		pruneBuild("shop-bld-f", "shop", shaF, kitchenv1alpha1.BuildFailed, now.Add(-4*time.Hour), now.Add(-3*time.Hour)),
	}
	c := fake.NewClientBuilder().WithScheme(registryPruneScheme(t)).WithObjects(objects...).
		WithStatusSubresource(&kitchenv1alpha1.Kitchen{}).Build()
	pruner := &RegistryPruner{
		Client: c,
		Now:    func() time.Time { return now },
		API:    func(context.Context, RegistryEndpoint) (RegistryAPI, error) { return reg, nil },
	}

	status, err := pruner.PruneOnce(context.Background())
	if err != nil {
		t.Fatalf("PruneOnce: %v", err)
	}

	want := map[string][]string{
		// A's index tag reaches the release's child digest, and A's
		// attestation is about that child. B is the preview's. D is being
		// built. latest is nobody's tag to remove — and since it still
		// holds O, O's attestation stays with it though O's own tag goes.
		// F failed, and its attestation goes with it; buildcache-feature-x
		// is a scope nothing reads. Every digest a Release needs gets a keep
		// tag of its own, commit tag or not: the commit tag can move.
		"shop": {
			shortSHA(shaA), shortSHA(shaB), shortSHA(shaD), "buildcache", "latest",
			"sha256-" + strings.TrimPrefix(childA, "sha256:") + ".att",
			"sha256-" + strings.TrimPrefix(digestO, "sha256:") + ".att",
			registryKeepTagFor(childA), registryKeepTagFor(digestB),
		},
		"shop/worker": {shortSHA(shaA), "buildcache", registryKeepTagFor(worker)},
		// The first C is tagged so the registry keeps it; the stale keep tag
		// and the second C go.
		"quiet": {registryKeepTagFor(firstC)},
		// No project owns it, so it keeps no cache.
		"shop-worker": {shortSHA(shaL), registryKeepTagFor(legacyKept)},
	}
	for repository, tags := range want {
		sort.Strings(tags)
		if got := reg.tagsOf(repository); !slices.Equal(got, tags) {
			t.Errorf("%s keeps %v, want %v", repository, got, tags)
		}
	}

	if status.Protected != 5 {
		t.Errorf("protected = %d, want 5", status.Protected)
	}
	if len(status.Missing) != 1 || status.Missing[0].Release != "quiet-rel-e" ||
		!slices.Equal(status.Missing[0].Environments, []string{"quiet-production"}) {
		t.Errorf("missing = %+v, want quiet-rel-e run by quiet-production", status.Missing)
	}
	if status.Removed != 8 {
		t.Errorf("removed = %d, want 8 (%s)", status.Removed, status.Message)
	}

	// The protection is written before anything is removed.
	firstUntag := slices.IndexFunc(reg.calls, func(call string) bool { return strings.HasPrefix(call, "untag ") })
	lastTag := -1
	for i, call := range reg.calls {
		if strings.HasPrefix(call, "tag ") {
			lastTag = i
		}
	}
	if lastTag < 0 || firstUntag < lastTag {
		t.Errorf("a tag was removed before the needed image was protected: %v", reg.calls)
	}

	published := &kitchenv1alpha1.Kitchen{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: KitchenSingletonName}, published); err != nil {
		t.Fatal(err)
	}
	if published.Status.RegistryPrune == nil || published.Status.RegistryPrune.Removed != 8 {
		t.Errorf("status not published: %+v", published.Status.RegistryPrune)
	}

	// A second pass over what is left removes nothing and protects nothing.
	reg.calls = nil
	status, err = pruner.PruneOnce(context.Background())
	if err != nil {
		t.Fatalf("second PruneOnce: %v", err)
	}
	if status.Removed != 0 || status.Protected != 0 || len(reg.calls) != 0 {
		t.Errorf("second pass was not a no-op: removed %d, protected %d, calls %v",
			status.Removed, status.Protected, reg.calls)
	}
}

// TestRegistryPruneFailsClosed: what the pass cannot see, it does not remove.
func TestRegistryPruneFailsClosed(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	run := func(t *testing.T, reg *fakeRegistry, kitchen *kitchenv1alpha1.Kitchen, objects ...client.Object) *kitchenv1alpha1.RegistryPruneStatus {
		t.Helper()
		objects = append(objects, kitchen)
		c := fake.NewClientBuilder().WithScheme(registryPruneScheme(t)).WithObjects(objects...).
			WithStatusSubresource(&kitchenv1alpha1.Kitchen{}).Build()
		status, err := (&RegistryPruner{
			Client: c, Now: func() time.Time { return now },
			API: func(context.Context, RegistryEndpoint) (RegistryAPI, error) { return reg, nil },
		}).PruneOnce(context.Background())
		if err != nil {
			t.Fatalf("PruneOnce: %v", err)
		}
		return status
	}

	t.Run("no Release on the platform", func(t *testing.T) {
		reg := newFakeRegistry()
		reg.put("shop", shortSHA(shaA), reg.image("a"))
		status := run(t, reg, pruneKitchen(), pruneProject("shop"))
		if got := reg.tagsOf("shop"); len(got) != 1 || status.Removed != 0 {
			t.Errorf("removed images from a platform with no Releases: %v, %+v", got, status)
		}
	})

	t.Run("a repository that cannot be read is skipped whole", func(t *testing.T) {
		reg := newFakeRegistry()
		a := reg.image("a")
		reg.put("shop", shortSHA(shaA), a)
		reg.put("broken", shortSHA(shaO), reg.image("o"))
		reg.put("other", shortSHA(shaO), reg.image("other o"))
		reg.fail["broken"] = true
		status := run(t, reg, pruneKitchen(), pruneProject("shop"),
			pruneRelease("shop-rel-a", "shop", ref("shop", shortSHA(shaA), a)))
		if len(reg.tagsOf("broken")) != 1 {
			t.Errorf("an unreadable repository was pruned")
		}
		if len(reg.tagsOf("other")) != 0 {
			t.Errorf("a readable repository beside it was not pruned")
		}
		if len(status.Skipped) != 1 || status.Skipped[0].Repository != "broken" {
			t.Errorf("skipped = %+v", status.Skipped)
		}
	})

	t.Run("a pass the audit log refuses removes nothing", func(t *testing.T) {
		reg := newFakeRegistry()
		a := reg.image("a")
		reg.put("shop", shortSHA(shaA), a)
		reg.put("shop", shortSHA(shaO), reg.image("o"))
		c := fake.NewClientBuilder().WithScheme(registryPruneScheme(t)).
			WithObjects(pruneKitchen(), pruneProject("shop"),
				pruneRelease("shop-rel-a", "shop", ref("shop", shortSHA(shaA), a))).
			WithStatusSubresource(&kitchenv1alpha1.Kitchen{}).Build()
		status, err := (&RegistryPruner{
			Client: c, Now: func() time.Time { return now },
			Audit: refusingAudit{},
			API:   func(context.Context, RegistryEndpoint) (RegistryAPI, error) { return reg, nil },
		}).PruneOnce(context.Background())
		// Protection is not removal: the needed image is tagged before the
		// audit step, and nothing that was there is gone.
		if err == nil || reg.tags["shop"][shortSHA(shaO)] == "" || reg.tags["shop"][shortSHA(shaA)] == "" ||
			status.Removed != 0 {
			t.Errorf("err = %v, tags = %v, status = %+v; want nothing removed", err, reg.tagsOf("shop"), status)
		}
	})

	t.Run("pruning switched off", func(t *testing.T) {
		reg := newFakeRegistry()
		reg.put("shop", shortSHA(shaO), reg.image("o"))
		kitchen := pruneKitchen()
		kitchen.Spec.Registry.Prune = ptr.To(false)
		status := run(t, reg, kitchen, pruneProject("shop"),
			pruneRelease("shop-rel-a", "shop", ref("shop", shortSHA(shaA), reg.image("a"))))
		if len(reg.tagsOf("shop")) != 1 || !strings.Contains(status.Message, "off") {
			t.Errorf("pruned with pruning off: %+v", status)
		}
	})

	t.Run("a Release whose image cannot be read stops the pass", func(t *testing.T) {
		reg := newFakeRegistry()
		reg.put("shop", shortSHA(shaO), reg.image("o"))
		c := fake.NewClientBuilder().WithScheme(registryPruneScheme(t)).
			WithObjects(pruneKitchen(), pruneProject("shop"),
				pruneRelease("shop-rel-x", "shop", testRegistryHost+"/shop@md5:abc")).
			WithStatusSubresource(&kitchenv1alpha1.Kitchen{}).Build()
		_, err := (&RegistryPruner{
			Client: c, Now: func() time.Time { return now },
			API: func(context.Context, RegistryEndpoint) (RegistryAPI, error) { return reg, nil },
		}).PruneOnce(context.Background())
		if err == nil || len(reg.tagsOf("shop")) != 1 {
			t.Errorf("err = %v, tags = %v; want the pass stopped before removing anything", err, reg.tagsOf("shop"))
		}
	})
}

// TestRegistryPruneProtectsADigestItsCommitTagStillReaches is #657's review
// finding: zot ages an untagged manifest from its push, so a Release's image
// must carry a tag of its own *before* a rebuild of the same commit moves the
// commit tag off it — waiting until a pass sees it untagged is too late if the
// collector runs first.
func TestRegistryPruneProtectsADigestItsCommitTagStillReaches(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reg := newFakeRegistry()
	first := reg.image("shop A first build")
	reg.put("shop", shortSHA(shaA), first)
	c := fake.NewClientBuilder().WithScheme(registryPruneScheme(t)).
		WithObjects(pruneKitchen(), pruneProject("shop"),
			pruneRelease("shop-rel-a", "shop", ref("shop", shortSHA(shaA), first)),
			pruneEnvironment("shop-production", "shop", "shop-rel-a")).
		WithStatusSubresource(&kitchenv1alpha1.Kitchen{}).Build()
	pruner := &RegistryPruner{
		Client: c, Now: func() time.Time { return now },
		API: func(context.Context, RegistryEndpoint) (RegistryAPI, error) { return reg, nil },
	}
	if _, err := pruner.PruneOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reg.tags["shop"][registryKeepTagFor(first)] != first {
		t.Fatalf("the running image is reachable only through a tag a rebuild moves: %v", reg.tagsOf("shop"))
	}

	// The commit is built again; its tag moves. The keep tag already holds
	// the first digest, so there is no moment in which nothing does.
	reg.put("shop", shortSHA(shaA), reg.image("shop A second build"))
	reg.calls = nil
	if _, err := pruner.PruneOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The second build is nobody's, so its commit tag goes; the first stays
	// held by its keep tag and is not written again.
	if reg.tags["shop"][registryKeepTagFor(first)] != first ||
		!slices.Equal(reg.calls, []string{"untag shop:" + shortSHA(shaA)}) {
		t.Errorf("keep tag = %q, calls %v; want it still on the first build and only the moved tag removed",
			reg.tags["shop"][registryKeepTagFor(first)], reg.calls)
	}
}

// TestRegistryPruneFailureKeepsWhatTheLastPassFound: a pass that cannot
// complete must not read as "nothing is missing any more".
func TestRegistryPruneFailureKeepsWhatTheLastPassFound(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reg := newFakeRegistry()
	reg.put("shop", shortSHA(shaO), reg.image("o"))
	gone := "sha256:" + strings.Repeat("e", 64)
	c := fake.NewClientBuilder().WithScheme(registryPruneScheme(t)).
		WithObjects(pruneKitchen(), pruneProject("shop"),
			pruneRelease("shop-rel-e", "shop", ref("shop", shortSHA(shaE), gone)),
			pruneEnvironment("shop-production", "shop", "shop-rel-e")).
		WithStatusSubresource(&kitchenv1alpha1.Kitchen{}).Build()
	failing := false
	pruner := &RegistryPruner{
		Client: c, Reader: c, Now: func() time.Time { return now },
		API: func(context.Context, RegistryEndpoint) (RegistryAPI, error) {
			if failing {
				return nil, errors.New("the registry's token signing key could not be read")
			}
			return reg, nil
		},
	}
	if status, err := pruner.PruneOnce(context.Background()); err != nil || len(status.Missing) != 1 {
		t.Fatalf("first pass: %v, %+v", err, status)
	}

	failing = true
	now = now.Add(15 * time.Minute)
	status, err := pruner.PruneOnce(context.Background())
	if err == nil {
		t.Fatal("a pass that could not reach the registry reported success")
	}
	if len(status.Missing) != 1 || status.Error == "" ||
		status.LastAttempt == nil || !status.LastAttempt.After(status.LastPass.Time) {
		t.Errorf("a failed pass must keep the last findings and say it failed: %+v", status)
	}
}

func TestRegistryBuildInFlight(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		build *kitchenv1alpha1.Build
		want  bool
	}{
		{"running", pruneBuild("b", "p", shaA, kitchenv1alpha1.BuildRunning, now.Add(-time.Hour), time.Time{}), true},
		// The Job exists before the status says so.
		{"queued, just created", pruneBuild("b", "p", shaA, kitchenv1alpha1.BuildQueued, now.Add(-time.Minute), time.Time{}), true},
		{"queued for days", pruneBuild("b", "p", shaA, kitchenv1alpha1.BuildQueued, now.Add(-72*time.Hour), time.Time{}), false},
		{"succeeded a moment ago", pruneBuild("b", "p", shaA, kitchenv1alpha1.BuildSucceeded, now.Add(-time.Hour), now.Add(-time.Minute)), true},
		{"failed hours ago", pruneBuild("b", "p", shaA, kitchenv1alpha1.BuildFailed, now.Add(-5*time.Hour), now.Add(-4*time.Hour)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := registryBuildInFlight(tc.build, now); got != tc.want {
				t.Errorf("in flight = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRegistryBranchScopedCaches(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	project := pruneProject("shop")
	preview := pruneEnvironment("shop-pr-4", "shop", "")
	preview.Spec.Type = kitchenv1alpha1.EnvironmentPreview
	preview.Spec.Preview = &kitchenv1alpha1.PreviewInfo{PullRequest: 4, Branch: "feat/checkout"}
	old := pruneBuild("old", "shop", shaO, kitchenv1alpha1.BuildSucceeded, now.Add(-30*24*time.Hour), now.Add(-30*24*time.Hour))
	old.Spec.Git.Branch = "abandoned"

	needs, err := collectRegistryNeeds(registryPruneInputs{
		Host: testRegistryHost, Now: now,
		Cache:        kitchenv1alpha1.BuildCacheSpec{Scope: kitchenv1alpha1.BuildCacheScopeBranch},
		Projects:     []kitchenv1alpha1.Project{*project},
		Environments: []kitchenv1alpha1.Environment{*preview},
		Builds:       []kitchenv1alpha1.Build{*old},
	})
	if err != nil {
		t.Fatal(err)
	}
	caches := needs.caches["shop"]
	for _, tag := range []string{"buildcache-main", "buildcache-cnb-main", cacheTagOf(cacheRef("r", "feat/checkout", kitchenv1alpha1.BuildCacheScopeBranch, kitchenv1alpha1.BuildStrategyDockerfile))} {
		if !caches[tag] {
			t.Errorf("%s is not kept; kept %v", tag, caches)
		}
	}
	if caches["buildcache-abandoned"] || caches["buildcache"] {
		t.Errorf("a cache nothing will read is kept: %v", caches)
	}

	disabled, err := collectRegistryNeeds(registryPruneInputs{
		Host: testRegistryHost, Now: now, Projects: []kitchenv1alpha1.Project{*project},
		Cache: kitchenv1alpha1.BuildCacheSpec{Enabled: ptr.To(false)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(disabled.caches["shop"]) != 0 {
		t.Errorf("caches kept with the cache off: %v", disabled.caches)
	}
}

func TestParseRegistryRef(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		in      string
		want    registryRef
		ours    bool
		wantErr bool
	}{
		{in: testRegistryHost + "/shop:abc@" + digest, want: registryRef{"shop", "abc", digest}, ours: true},
		{in: testRegistryHost + "/shop/worker@" + digest, want: registryRef{"shop/worker", "", digest}, ours: true},
		{in: testRegistryHost + "/shop:stable", want: registryRef{"shop", "stable", ""}, ours: true},
		{in: "ghcr.io/vendor/app:1.0@" + digest},
		{in: testRegistryHost + ".evil.example/shop:1"},
		{in: testRegistryHost + "/shop@md5:abc", ours: true, wantErr: true},
		{in: testRegistryHost + "/shop", ours: true, wantErr: true},
	} {
		got, ours, err := parseRegistryRef(testRegistryHost, tc.in)
		if (err != nil) != tc.wantErr || ours != tc.ours || got != tc.want {
			t.Errorf("parseRegistryRef(%q) = %+v, %v, %v; want %+v, %v, err %v",
				tc.in, got, ours, err, tc.want, tc.ours, tc.wantErr)
		}
	}
}

func TestClassifyRegistryTag(t *testing.T) {
	hexDigest := strings.Repeat("b", 64)
	for _, tc := range []struct {
		tag   string
		kind  registryTagKind
		about string
	}{
		{"0123456789ab", registryTagCommit, ""},
		{"buildcache", registryTagCache, ""},
		{"buildcache-cnb-feat-x-1a2b3c4d", registryTagCache, ""},
		{"sha256-" + hexDigest + ".att", registryTagReferrer, "sha256:" + hexDigest},
		{"sha256-" + hexDigest + ".sig", registryTagReferrer, "sha256:" + hexDigest},
		{registryKeepTagPrefix + hexDigest, registryTagKeep, "sha256:" + hexDigest},
		{"latest", registryTagUnmanaged, ""},
		{"v1.2.3", registryTagUnmanaged, ""},
		{"buildcachefoo", registryTagUnmanaged, ""},
		{"sha256-" + hexDigest + ".tar", registryTagUnmanaged, ""},
	} {
		kind, about := classifyRegistryTag(tc.tag)
		if kind != tc.kind || about != tc.about {
			t.Errorf("classify(%q) = %v %q, want %v %q", tc.tag, kind, about, tc.kind, tc.about)
		}
	}
}
