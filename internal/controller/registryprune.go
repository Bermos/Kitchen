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
	"regexp"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/activity"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/clickhouse"
)

// What the bundled registry keeps, decided by the platform rather than by the
// registry.
//
// zot can only judge an image by when it was pushed and how many were pushed
// after it, and neither says whether anything still runs it. That is how a
// registry fills while deleting the wrong things: an environment rolled back,
// a preview left open, a quiet workload in a busy repository all lose their
// images to a count, while a month of superseded build caches and the images
// of failed builds are kept by a window (#650, #655).
//
// The platform knows the answer. An image is needed while a Release
// references it, and a Release is kept while an environment runs it or it is
// among the newest `spec.builds.releaseRetention` of its project — the rule the
// release reconciler already enforces, and already a setting on the dashboard.
// So this pass keeps exactly:
//
//   - every digest a Release references, however old;
//   - every image a Build that has not finished (or has only just finished) is
//     producing, since it is not referenced by a Release yet;
//   - each repository's current build cache, while the repository holds
//     anything else worth keeping;
//   - the attestations of everything kept;
//   - every tag in a shape the platform never writes — somebody pushed it by
//     hand, and it is theirs to remove. A tag shaped like a commit (7–40 hex
//     characters) is the platform's shape whoever pushed it, and is judged
//     like one of its own.
//
// and removes every other tag. zot keeps every tag it is given (the chart
// configures no tag retention at all) and deletes a manifest once nothing tags
// it and it was *pushed* longer ago than `delay` — the age is the push's, not
// the moment it lost its last tag, so a manifest older than `delay` goes on the
// collector's very next run.
//
// That is why protection is a write, and why it is done for every image that is
// needed rather than only for one whose tag has already gone. A commit built
// twice moves its tag to the second build's digest, while the Release cut from
// the first build — still kept, beside the one the second build cut, until
// retention takes it — names the first; if the first was pushed more than
// `delay` ago, the collector takes it
// before a pass could notice it untagged. So every needed digest gets a tag of
// its own, `kitchen-keep-<hex>`, the first time a pass sees it, and keeps it
// until nothing needs the digest. A Release's image is protected within one
// pass interval of the Release existing, well inside `delay`.
//
// Everything about it fails closed. A repository whose tags or manifests could
// not all be read is skipped whole, a Release whose image cannot be parsed
// stops the pass, a platform with no Releases at all removes nothing, and a
// pass the audit log refuses to record removes nothing.

const (
	// registryPruneInterval is how often the pass runs. It only decides how
	// quickly an image nothing needs is untagged; how quickly the space comes
	// back is the registry's collection interval.
	registryPruneInterval = 15 * time.Minute

	// registryPruneBuildGrace is how long after a build finishes its images
	// are kept whether or not a Release references them. A successful build
	// cuts its Release in the same reconcile that finishes it, but attaching
	// evidence and routing a preview follow, and the pass must not untag
	// what is about to be referenced.
	registryPruneBuildGrace = time.Hour

	// registryPruneRunningLimit bounds how long an unfinished build keeps its
	// commit's tags. A build has a deadline, so one unfinished for longer is
	// stuck rather than pushing, and a queue that never drains must not keep
	// a project's images forever.
	registryPruneRunningLimit = 6 * time.Hour

	// registryPruneCacheBranchWindow is how recently a branch must have been
	// built for its branch-scoped cache to be kept.
	registryPruneCacheBranchWindow = 7 * 24 * time.Hour

	// registryKeepTagPrefix names the tags this pass writes to protect a
	// digest a Release needs and no other tag reaches.
	registryKeepTagPrefix = "kitchen-keep-"

	// registryPruneListLimit bounds the skipped and missing lists the status
	// carries, matching the CRD's MaxItems.
	registryPruneSkipLimit    = 20
	registryPruneMissingLimit = 50
)

var (
	// A build's tag is its commit, shortened (shortSHA).
	registryCommitTag = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	// cosign's tag scheme, which the attestation store writes `.att` under.
	registryReferrerTag = regexp.MustCompile(`^sha256-([0-9a-f]{64})\.(att|sig|sbom)$`)
	registryKeepTag     = regexp.MustCompile(`^` + registryKeepTagPrefix + `([0-9a-f]{64})$`)
	registryDigest      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// registryTagKind is what the platform knows a tag to be.
type registryTagKind int

const (
	// registryTagUnmanaged is a tag in no shape the platform writes. It is
	// never removed.
	registryTagUnmanaged registryTagKind = iota
	// registryTagCommit is a build's image.
	registryTagCommit
	// registryTagCache is a build cache.
	registryTagCache
	// registryTagReferrer is an attestation, signature or SBOM attached by
	// tag to the digest its name carries.
	registryTagReferrer
	// registryTagKeep is this pass's own protection of a digest.
	registryTagKeep
)

// classifyRegistryTag says what a tag is, and for a referrer or a keep tag
// the digest it is about.
func classifyRegistryTag(tag string) (registryTagKind, string) {
	switch {
	case registryCommitTag.MatchString(tag):
		return registryTagCommit, ""
	case tag == cacheTagPrefix || strings.HasPrefix(tag, cacheTagPrefix+"-"):
		return registryTagCache, ""
	}
	if match := registryReferrerTag.FindStringSubmatch(tag); match != nil {
		return registryTagReferrer, "sha256:" + match[1]
	}
	if match := registryKeepTag.FindStringSubmatch(tag); match != nil {
		return registryTagKeep, "sha256:" + match[1]
	}
	return registryTagUnmanaged, ""
}

// registryKeepTagFor is the tag that protects a digest.
func registryKeepTagFor(digest string) string {
	return registryKeepTagPrefix + strings.TrimPrefix(digest, "sha256:")
}

// registryRef is one reference into the bundled registry.
type registryRef struct {
	Repository string
	Tag        string
	Digest     string
}

// parseRegistryRef reads `<host>/<repository>[:tag][@sha256:…]`. It answers
// false for a reference into any other registry, and an error for one into
// this registry that it cannot read — which stops the pass, since an image a
// Release needs that the pass cannot name is one it might remove.
func parseRegistryRef(host, ref string) (registryRef, bool, error) {
	rest, ok := strings.CutPrefix(ref, host+"/")
	if !ok || host == "" {
		return registryRef{}, false, nil
	}
	parsed := registryRef{}
	if name, digest, found := strings.Cut(rest, "@"); found {
		if !registryDigest.MatchString(digest) {
			return registryRef{}, true, fmt.Errorf("%q names a digest that is not sha256", ref)
		}
		parsed.Digest = digest
		rest = name
	}
	if slash, colon := strings.LastIndex(rest, "/"), strings.LastIndex(rest, ":"); colon > slash {
		parsed.Tag = rest[colon+1:]
		rest = rest[:colon]
	}
	if rest == "" || (parsed.Tag == "" && parsed.Digest == "") {
		return registryRef{}, true, fmt.Errorf("%q names no image", ref)
	}
	parsed.Repository = rest
	return parsed, true, nil
}

// registryUse is one Release that needs a digest.
type registryUse struct {
	Project      string
	Release      string
	Namespace    string
	Image        string
	Environments []string
}

// registryNeeds is everything the platform needs from the registry, gathered
// from its own objects before the registry is read.
type registryNeeds struct {
	// digests: repository → digest → the Releases needing it. A Build's image
	// is here too, with no Release named.
	digests map[string]map[string][]registryUse
	// tags: repository → tags held by name, for a reference with no digest.
	tags map[string]map[string]bool
	// building: project → the commit tags its unfinished builds push.
	building map[string]map[string]bool
	// caches: project → the cache tags its builds may read next.
	caches map[string]map[string]bool
	// projects is every project, by name.
	projects map[string]bool
	// releases is how many Releases the platform holds.
	releases int
}

func (n *registryNeeds) need(ref registryRef, use registryUse) {
	if ref.Digest == "" {
		if n.tags[ref.Repository] == nil {
			n.tags[ref.Repository] = map[string]bool{}
		}
		n.tags[ref.Repository][ref.Tag] = true
		return
	}
	if n.digests[ref.Repository] == nil {
		n.digests[ref.Repository] = map[string][]registryUse{}
	}
	n.digests[ref.Repository][ref.Digest] = append(n.digests[ref.Repository][ref.Digest], use)
}

// registryPruneInputs is what the platform's own objects say.
type registryPruneInputs struct {
	Host         string
	Now          time.Time
	Cache        kitchenv1alpha1.BuildCacheSpec
	Projects     []kitchenv1alpha1.Project
	Releases     []kitchenv1alpha1.Release
	Builds       []kitchenv1alpha1.Build
	Environments []kitchenv1alpha1.Environment
}

// collectRegistryNeeds turns the platform's objects into what the registry
// must keep.
func collectRegistryNeeds(in registryPruneInputs) (*registryNeeds, error) {
	needs := &registryNeeds{
		digests:  map[string]map[string][]registryUse{},
		tags:     map[string]map[string]bool{},
		building: map[string]map[string]bool{},
		caches:   map[string]map[string]bool{},
		projects: map[string]bool{},
		releases: len(in.Releases),
	}
	for i := range in.Projects {
		needs.projects[in.Projects[i].Name] = true
	}
	if err := needs.addReleases(in); err != nil {
		return nil, err
	}
	if err := needs.addBuilds(in); err != nil {
		return nil, err
	}
	needs.addCaches(in, cacheBranches(in))
	return needs, nil
}

// addReleases needs every image a Release references, recording which
// environments run it so a missing one can say who is about to fail.
func (n *registryNeeds) addReleases(in registryPruneInputs) error {
	serving := map[string][]string{} // namespace/release → environments
	for i := range in.Environments {
		env := &in.Environments[i]
		if env.Spec.ReleaseRef.Name == "" {
			continue
		}
		key := env.Namespace + "/" + env.Spec.ReleaseRef.Name
		serving[key] = append(serving[key], env.Name)
	}
	for i := range in.Releases {
		release := &in.Releases[i]
		environments := serving[release.Namespace+"/"+release.Name]
		sort.Strings(environments)
		images := make([]string, 0, 1+len(release.Spec.Workloads))
		images = append(images, release.Spec.Image)
		for _, workload := range release.Spec.Workloads {
			images = append(images, workload.Image)
		}
		for _, image := range images {
			if image == "" {
				continue
			}
			ref, ours, err := parseRegistryRef(in.Host, image)
			if err != nil {
				return fmt.Errorf("release %s/%s: %w", release.Namespace, release.Name, err)
			}
			if ours {
				n.need(ref, registryUse{
					Project: release.Spec.ProjectRef.Name, Release: release.Name,
					Namespace: release.Namespace, Image: image, Environments: environments,
				})
			}
		}
	}
	return nil
}

// addBuilds needs what a build that has not finished, or has only just, may
// have pushed before any Release references it.
func (n *registryNeeds) addBuilds(in registryPruneInputs) error {
	for i := range in.Builds {
		build := &in.Builds[i]
		project := build.Spec.ProjectRef.Name
		if project == "" || !registryBuildInFlight(build, in.Now) {
			continue
		}
		if sha := build.Spec.Git.SHA; sha != "" {
			if n.building[project] == nil {
				n.building[project] = map[string]bool{}
			}
			n.building[project][shortSHA(sha)] = true
		}
		images := make([]string, 0, 1+len(build.Status.Workloads))
		images = append(images, build.Status.Image)
		for _, workload := range build.Status.Workloads {
			images = append(images, workload.Image)
		}
		for _, image := range images {
			if image == "" {
				continue
			}
			ref, ours, err := parseRegistryRef(in.Host, image)
			if err != nil {
				return fmt.Errorf("build %s/%s: %w", build.Namespace, build.Name, err)
			}
			if ours {
				n.need(ref, registryUse{Project: project})
			}
		}
	}
	return nil
}

// cacheBranches is, per project, the branches whose branch-scoped cache a
// build may read next: production, every open preview's, and anything built
// in the last week.
func cacheBranches(in registryPruneInputs) map[string]map[string]bool {
	branches := map[string]map[string]bool{}
	add := func(project, branch string) {
		if project == "" || branch == "" {
			return
		}
		if branches[project] == nil {
			branches[project] = map[string]bool{}
		}
		branches[project][branch] = true
	}
	for i := range in.Projects {
		add(in.Projects[i].Name, in.Projects[i].Spec.Source.GitSource().ProductionBranch)
	}
	for i := range in.Environments {
		if preview := in.Environments[i].Spec.Preview; preview != nil {
			add(in.Environments[i].Spec.ProjectRef.Name, preview.Branch)
		}
	}
	for i := range in.Builds {
		build := &in.Builds[i]
		if in.Now.Sub(build.CreationTimestamp.Time) < registryPruneCacheBranchWindow {
			add(build.Spec.ProjectRef.Name, build.Spec.Git.Branch)
		}
	}
	return branches
}

// addCaches names, per project, the cache tags a build reads, spelled by the
// same cacheRef the build uses so the two cannot disagree.
func (n *registryNeeds) addCaches(in registryPruneInputs, branches map[string]map[string]bool) {
	if in.Cache.Enabled != nil && !*in.Cache.Enabled {
		return
	}
	strategies := []kitchenv1alpha1.BuildStrategy{
		kitchenv1alpha1.BuildStrategyDockerfile, kitchenv1alpha1.BuildStrategyBuildpacks,
	}
	for project := range n.projects {
		tags := map[string]bool{}
		for _, strategy := range strategies {
			if in.Cache.Scope != kitchenv1alpha1.BuildCacheScopeBranch {
				tags[cacheTagOf(cacheRef("r", "", in.Cache.Scope, strategy))] = true
				continue
			}
			for branch := range branches[project] {
				tags[cacheTagOf(cacheRef("r", branch, in.Cache.Scope, strategy))] = true
			}
		}
		n.caches[project] = tags
	}
}

// cacheTagOf is the tag part of a cache reference.
func cacheTagOf(ref string) string {
	_, tag, _ := strings.Cut(ref, ":")
	return tag
}

// registryBuildInFlight is whether a build may have pushed something no
// Release references yet.
//
// A build that is not finished counts whatever its phase says: the Job is
// created before the status says Running, and a status write that fails
// leaves a pushing build reading Queued.
func registryBuildInFlight(build *kitchenv1alpha1.Build, now time.Time) bool {
	if isTerminal(build.Status.Phase) {
		finished := build.CreationTimestamp.Time
		switch {
		case build.Status.CompletedAt != nil:
			finished = build.Status.CompletedAt.Time
		case build.Status.StartedAt != nil:
			finished = build.Status.StartedAt.Time
		}
		return now.Sub(finished) < registryPruneBuildGrace
	}
	began := build.CreationTimestamp.Time
	if build.Status.StartedAt != nil && build.Status.StartedAt.After(began) {
		began = build.Status.StartedAt.Time
	}
	return now.Sub(began) < registryPruneRunningLimit
}

// registryOwner is the project a repository belongs to: `<project>` and
// `<project>/<workload>` are the platform's layout. A repository whose first
// segment is no project's — a deleted project, or the `<project>-<workload>`
// layout from before workloads nested — has no owner, and keeps only what a
// Release still references.
func (n *registryNeeds) owner(repository string) string {
	first, _, _ := strings.Cut(repository, "/")
	if n.projects[first] {
		return first
	}
	return ""
}

// registrySurvey is what the registry holds in one repository.
type registrySurvey struct {
	Repository string
	// Tags is every tag, mapped to the digest it names. A referrer or keep
	// tag is not read — its name says what it is about — and maps to "".
	Tags map[string]string
	// Children maps every manifest read to the manifests it lists.
	Children map[string][]string
}

// registryPlan is what a pass will do to one repository.
type registryPlan struct {
	Repository string
	Owner      string
	Remove     []string
	Kept       int
	Unmanaged  int
	// Unprotected are digests a Release or a build needs that carry no
	// kitchen-keep tag of their own yet. Each is either tagged or, if the
	// registry no longer has it, reported missing. A commit tag reaching the
	// digest is not enough: the tag moves when the commit is built again,
	// and zot ages an untagged manifest from when it was pushed, not from
	// when it lost its tag — so a digest that loses its last tag after
	// `delay` is collected on the very next run.
	Unprotected []string
}

// plan decides one repository. It is pure: everything it needs was read
// before, so what it would do can be tested against a map.
func (n *registryNeeds) plan(survey registrySurvey) registryPlan {
	plan := registryPlan{Repository: survey.Repository, Owner: n.owner(survey.Repository)}
	needed := n.digests[survey.Repository]
	byName := n.tags[survey.Repository]
	building := n.building[plan.Owner]
	caches := n.caches[plan.Owner]

	descend := func(digest string, into map[string]bool) {
		stack := []string{digest}
		for len(stack) > 0 {
			current := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if current == "" || into[current] {
				continue
			}
			into[current] = true
			stack = append(stack, survey.Children[current]...)
		}
	}
	reachesNeeded := func(digest string) bool {
		reach := map[string]bool{}
		descend(digest, reach)
		for d := range reach {
			if _, ok := needed[d]; ok {
				return true
			}
		}
		return false
	}

	tags := make([]string, 0, len(survey.Tags))
	for tag := range survey.Tags {
		tags = append(tags, tag)
	}
	sort.Strings(tags)

	// First the tags that hold images: what they reach is what the
	// attestations below are judged against.
	covered := map[string]bool{}
	keep := func(tag string) {
		plan.Kept++
		descend(survey.Tags[tag], covered)
	}
	var caching, referrers, keeps []string
	for _, tag := range tags {
		kind, about := classifyRegistryTag(tag)
		switch kind {
		case registryTagUnmanaged:
			plan.Unmanaged++
			keep(tag)
		case registryTagCommit:
			if building[tag] || byName[tag] || reachesNeeded(survey.Tags[tag]) {
				keep(tag)
			} else {
				plan.Remove = append(plan.Remove, tag)
			}
		case registryTagCache:
			caching = append(caching, tag)
		case registryTagReferrer:
			referrers = append(referrers, tag+"\x00"+about)
		case registryTagKeep:
			keeps = append(keeps, tag+"\x00"+about)
		}
	}

	// A cache is worth keeping while its repository is: it holds something a
	// Release needs, or its project is building into it.
	active := len(needed) > 0 || len(byName) > 0 || len(building) > 0
	for _, tag := range caching {
		if active && caches[tag] {
			plan.Kept++
		} else {
			plan.Remove = append(plan.Remove, tag)
		}
	}

	protected := map[string]bool{}
	for _, entry := range keeps {
		tag, digest, _ := strings.Cut(entry, "\x00")
		if _, ok := needed[digest]; ok {
			plan.Kept++
			protected[digest] = true
		} else {
			plan.Remove = append(plan.Remove, tag)
		}
	}

	for digest := range needed {
		if !protected[digest] {
			plan.Unprotected = append(plan.Unprotected, digest)
		}
	}
	sort.Strings(plan.Unprotected)

	// Evidence goes with what it is evidence about, and stays as long as it
	// does — including for a needed digest the registry has lost, whose
	// attestations are what is left to say what it was.
	for digest := range needed {
		covered[digest] = true
	}
	for _, entry := range referrers {
		tag, subject, _ := strings.Cut(entry, "\x00")
		if covered[subject] {
			plan.Kept++
		} else {
			plan.Remove = append(plan.Remove, tag)
		}
	}
	sort.Strings(plan.Remove)
	return plan
}

// registryPruneAudit is the one thing the pass asks of the audit log.
type registryPruneAudit interface {
	Record(ctx context.Context, transition audit.Transition) error
}

// RegistryPruner keeps the bundled registry to what the platform needs.
type RegistryPruner struct {
	// Client writes the Kitchen singleton's status.
	Client client.Client

	// Reader lists the objects the pass judges by. It should read the API
	// server rather than a cache: a pass that sees fewer Releases than exist
	// removes images that are needed. Nil falls back to Client.
	Reader client.Reader

	// Audit records each pass that removes anything, before it does — the
	// deletion evidence for the registry, beside the telemetry retention
	// sweep's. A pass the log refuses removes nothing. A nil
	// *audit.Recorder is an installation without an audit log.
	Audit registryPruneAudit

	// Activity puts what each project lost into its feed. May be nil.
	Activity *activity.Recorder

	// API reaches the registry. Nil is the real one.
	API RegistryAPIFactory

	// Now is the clock. Nil is time.Now.
	Now func() time.Time

	// Interval overrides registryPruneInterval. Tests alone set it.
	Interval time.Duration
}

// NeedLeaderElection makes the pass a singleton: two would race each other
// tagging and untagging the same images.
func (p *RegistryPruner) NeedLeaderElection() bool { return true }

func (p *RegistryPruner) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func (p *RegistryPruner) reader() client.Reader {
	if p.Reader != nil {
		return p.Reader
	}
	return p.Client
}

// The pass reads what the release, build, project and environment
// reconcilers already read, and the registry's Secret, which the Kitchen
// reconciler already reads. What it writes is the singleton's status.

// Start implements manager.Runnable.
func (p *RegistryPruner) Start(ctx context.Context) error {
	interval := p.Interval
	if interval <= 0 {
		interval = registryPruneInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := p.PruneOnce(ctx); err != nil {
			logf.FromContext(ctx).Info("the registry prune pass did not complete", "reason", err.Error())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// PruneOnce runs one pass and publishes what it did.
//
// A pass that fails publishes the last completed pass's findings with the
// failure beside them, rather than a fresh empty status: a missing image the
// last pass found is still missing, and a signal that resolved because the
// pass after it could not look would be the platform saying the opposite of
// what it knows.
func (p *RegistryPruner) PruneOnce(ctx context.Context) (*kitchenv1alpha1.RegistryPruneStatus, error) {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := p.reader().Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	registry := resolveRegistry(kitchen)
	if registry == nil {
		p.publish(ctx, nil)
		return nil, nil
	}
	now := p.now()
	attempt := ptr.To(metav1.NewTime(now))
	if !kitchen.Spec.Registry.PruneEnabled() {
		status := &kitchenv1alpha1.RegistryPruneStatus{
			LastPass: attempt, LastAttempt: attempt,
			Message: "pruning is off (spec.registry.prune is false): the registry keeps every tag it is given",
		}
		p.publish(ctx, status)
		return status, nil
	}

	status := &kitchenv1alpha1.RegistryPruneStatus{LastPass: attempt, LastAttempt: attempt}
	err := p.pass(ctx, kitchen, registry, now, status)
	if err != nil {
		failed := &kitchenv1alpha1.RegistryPruneStatus{}
		if previous := kitchen.Status.RegistryPrune; previous != nil {
			failed = previous.DeepCopy()
		}
		failed.LastAttempt = attempt
		failed.Error = err.Error()
		// What this attempt did before it failed is still true: an image it
		// protected is protected, a tag it removed is gone.
		failed.Protected, failed.Removed = status.Protected, status.Removed
		status = failed
	}
	p.publish(ctx, status)
	return status, err
}

// pass is one pass: read the registry, then the platform, then decide, protect
// and remove, in that order.
//
// The registry is read first on purpose. Everything a build pushes is pushed
// after its Build exists, and a Release is created after its image is pushed,
// so objects listed after the survey account for every tag the survey saw.
// Listed the other way round, a build created between the two reads would
// have its fresh image and attestation judged against a platform that did not
// know about it.
func (p *RegistryPruner) pass(
	ctx context.Context,
	kitchen *kitchenv1alpha1.Kitchen,
	registry *platformRegistry,
	now time.Time,
	status *kitchenv1alpha1.RegistryPruneStatus,
) error {
	if p.API == nil {
		return errors.New("the operator was started without a registry client")
	}
	api, err := p.API(ctx, registry.endpoint())
	if err != nil {
		return err
	}
	surveys, present, err := surveyRegistry(ctx, api, status)
	if err != nil {
		return err
	}
	needs, err := p.platformNeeds(ctx, kitchen, registry.Host, now)
	if err != nil {
		return err
	}

	plans := make([]registryPlan, 0, len(surveys))
	for _, survey := range surveys {
		plan := needs.plan(survey)
		// Nothing is removed on a platform with no Releases at all. A
		// registry full of images and a platform referencing none of them is
		// far more likely a pass that could not see the Releases than a
		// platform that has none.
		if needs.releases == 0 && len(plan.Remove) > 0 {
			addSkip(status, survey.Repository, "no Release exists on the platform, so nothing is removed")
			plan.Kept += len(plan.Remove)
			plan.Remove = nil
		}
		plans = append(plans, plan)
	}

	status.Missing = sortMissing(protectNeeded(ctx, api, needs, plans, present, status))
	return p.remove(ctx, api, kitchen, now, plans, status)
}

// surveyRegistry reads every repository. One that cannot be read in full is
// skipped and left out; the catalog itself failing fails the pass.
func surveyRegistry(
	ctx context.Context, api RegistryAPI, status *kitchenv1alpha1.RegistryPruneStatus,
) ([]registrySurvey, map[string]bool, error) {
	repositories, err := api.Catalog(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("the registry's repositories could not be listed: %w", err)
	}
	sort.Strings(repositories)
	status.Repositories = int32(len(repositories))
	surveys := make([]registrySurvey, 0, len(repositories))
	present := make(map[string]bool, len(repositories))
	for _, repository := range repositories {
		present[repository] = true
		survey, err := surveyRepository(ctx, api, repository)
		if err != nil {
			addSkip(status, repository, err.Error())
			continue
		}
		surveys = append(surveys, survey)
	}
	return surveys, present, nil
}

// platformNeeds lists what the platform holds and turns it into what the
// registry must keep. Any list failing fails the pass.
func (p *RegistryPruner) platformNeeds(
	ctx context.Context, kitchen *kitchenv1alpha1.Kitchen, host string, now time.Time,
) (*registryNeeds, error) {
	projects := &kitchenv1alpha1.ProjectList{}
	releases := &kitchenv1alpha1.ReleaseList{}
	builds := &kitchenv1alpha1.BuildList{}
	environments := &kitchenv1alpha1.EnvironmentList{}
	for _, list := range []client.ObjectList{projects, releases, builds, environments} {
		if err := p.reader().List(ctx, list); err != nil {
			return nil, fmt.Errorf("the platform's objects could not be listed: %w", err)
		}
	}
	return collectRegistryNeeds(registryPruneInputs{
		Host: host, Now: now, Cache: kitchen.Spec.Builds.Cache,
		Projects: projects.Items, Releases: releases.Items, Builds: builds.Items, Environments: environments.Items,
	})
}

// protectNeeded gives every needed digest that has none a kitchen-keep tag,
// before anything is removed, and answers what a Release needs that the
// registry no longer holds. A repository in which a needed image could not be
// protected has nothing removed from it.
func protectNeeded(
	ctx context.Context,
	api RegistryAPI,
	needs *registryNeeds,
	plans []registryPlan,
	present map[string]bool,
	status *kitchenv1alpha1.RegistryPruneStatus,
) []kitchenv1alpha1.RegistryMissingImage {
	// A whole repository that is gone is the same finding for every digest
	// in it.
	var missing []kitchenv1alpha1.RegistryMissingImage
	for repository, digests := range needs.digests {
		if present[repository] {
			continue
		}
		for _, uses := range digests {
			missing = appendMissing(missing, uses)
		}
	}
	for i := range plans {
		plan := &plans[i]
		for _, digest := range plan.Unprotected {
			manifest, err := api.Manifest(ctx, plan.Repository, digest)
			if errors.Is(err, ErrRegistryNotFound) {
				missing = appendMissing(missing, needs.digests[plan.Repository][digest])
				continue
			}
			if err == nil {
				err = api.Tag(ctx, plan.Repository, registryKeepTagFor(digest), manifest)
			}
			if err != nil {
				addSkip(status, plan.Repository,
					"a needed image could not be protected, so nothing was removed: "+err.Error())
				plan.Kept += len(plan.Remove)
				plan.Remove = nil
				continue
			}
			status.Protected++
			plan.Kept++
		}
	}
	return missing
}

// remove records the pass in the audit log and then untags what the plans
// say. A pass the log refuses removes nothing.
func (p *RegistryPruner) remove(
	ctx context.Context,
	api RegistryAPI,
	kitchen *kitchenv1alpha1.Kitchen,
	now time.Time,
	plans []registryPlan,
	status *kitchenv1alpha1.RegistryPruneStatus,
) error {
	removals := map[string][]string{}
	total := 0
	for i := range plans {
		status.Kept += int32(plans[i].Kept)
		status.Unmanaged += int32(plans[i].Unmanaged)
		if len(plans[i].Remove) > 0 {
			removals[plans[i].Repository] = plans[i].Remove
			total += len(plans[i].Remove)
		}
	}
	if total == 0 {
		status.Message = describeRegistryPass(status)
		return nil
	}

	recorder := p.Audit
	if recorder == nil {
		recorder = (*audit.Recorder)(nil)
	}
	if err := recorder.Record(ctx, audit.Transition{
		Object:     kitchen,
		Kind:       audit.KindRetention,
		Operation:  clickhouse.AuditDelete,
		Controller: actorRegistryPrune,
		Reason: fmt.Sprintf("registry pruned: %d tags across %d repositories that no Release or unfinished build needs",
			total, len(removals)),
		Details: map[string]any{
			"change":           audit.ChangeRegistryPrune,
			"prunedAt":         now.Format(time.RFC3339),
			"releaseRetention": kitchen.Spec.Builds.ReleaseRetention,
			"removed":          removals,
		},
	}); err != nil {
		return fmt.Errorf("the audit log did not record the pass, so nothing was removed: %w", err)
	}

	removedBy := map[string][]string{} // owner project → repositories
	for i := range plans {
		plan := &plans[i]
		removed := 0
		for _, tag := range plan.Remove {
			if err := api.Untag(ctx, plan.Repository, tag); err != nil {
				addSkip(status, plan.Repository, "a tag could not be removed, and is kept: "+err.Error())
				status.Kept++
				continue
			}
			removed++
		}
		if removed > 0 {
			status.Removed += int32(removed)
			removedBy[plan.Owner] = append(removedBy[plan.Owner], fmt.Sprintf("%s (%d)", plan.Repository, removed))
		}
	}
	for project, repositories := range removedBy {
		p.Activity.Record(ctx, clickhouse.Event{
			Type:    clickhouse.EventRegistryPruned,
			Project: project,
			Message: "removed from the registry because no release or build needs them any more: " +
				strings.Join(repositories, ", "),
		})
	}
	status.Message = describeRegistryPass(status)
	return nil
}

// surveyRepository reads one repository: every tag, and what every tag that
// holds an image names. A failure to read any of it skips the repository —
// a tag whose digest is unknown might be the only one reaching a needed image.
func surveyRepository(ctx context.Context, api RegistryAPI, repository string) (registrySurvey, error) {
	survey := registrySurvey{Repository: repository, Tags: map[string]string{}, Children: map[string][]string{}}
	tags, err := api.Tags(ctx, repository)
	if err != nil {
		return survey, fmt.Errorf("its tags could not be listed: %w", err)
	}
	read := map[string]bool{}
	var readChildren func(digest string, depth int) error
	readChildren = func(digest string, depth int) error {
		if read[digest] || depth > 4 {
			return nil
		}
		read[digest] = true
		for _, child := range survey.Children[digest] {
			if _, known := survey.Children[child]; known {
				continue
			}
			manifest, err := api.Manifest(ctx, repository, child)
			if errors.Is(err, ErrRegistryNotFound) {
				continue
			}
			if err != nil {
				return fmt.Errorf("manifest %s could not be read: %w", child, err)
			}
			survey.Children[child] = manifest.Children
			if err := readChildren(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, tag := range tags {
		kind, _ := classifyRegistryTag(tag)
		if kind == registryTagReferrer || kind == registryTagKeep || kind == registryTagCache {
			survey.Tags[tag] = ""
			continue
		}
		manifest, err := api.Manifest(ctx, repository, tag)
		if errors.Is(err, ErrRegistryNotFound) {
			continue // removed since it was listed
		}
		if err != nil {
			return survey, fmt.Errorf("tag %s could not be read: %w", tag, err)
		}
		survey.Tags[tag] = manifest.Digest
		survey.Children[manifest.Digest] = manifest.Children
		if err := readChildren(manifest.Digest, 0); err != nil {
			return survey, err
		}
	}
	return survey, nil
}

func addSkip(status *kitchenv1alpha1.RegistryPruneStatus, repository, reason string) {
	for _, skip := range status.Skipped {
		if skip.Repository == repository {
			return
		}
	}
	if len(status.Skipped) < registryPruneSkipLimit {
		status.Skipped = append(status.Skipped, kitchenv1alpha1.RegistryPruneSkip{Repository: repository, Reason: reason})
	}
}

func appendMissing(missing []kitchenv1alpha1.RegistryMissingImage, uses []registryUse) []kitchenv1alpha1.RegistryMissingImage {
	for _, use := range uses {
		if use.Release == "" {
			continue // a build's image: the build reports its own failure
		}
		missing = append(missing, kitchenv1alpha1.RegistryMissingImage{
			Project: use.Project, Release: use.Release, Namespace: use.Namespace,
			Image: use.Image, Environments: use.Environments,
		})
	}
	return missing
}

// sortMissing orders the missing images so that the ones an environment is
// running come first — they are the ones about to fail — and bounds the list.
func sortMissing(missing []kitchenv1alpha1.RegistryMissingImage) []kitchenv1alpha1.RegistryMissingImage {
	sort.SliceStable(missing, func(i, j int) bool {
		a, b := missing[i], missing[j]
		if (len(a.Environments) > 0) != (len(b.Environments) > 0) {
			return len(a.Environments) > 0
		}
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		if a.Release != b.Release {
			return a.Release < b.Release
		}
		return a.Image < b.Image
	})
	if len(missing) > registryPruneMissingLimit {
		missing = missing[:registryPruneMissingLimit]
	}
	return missing
}

// describeRegistryPass is the one line a person reads.
func describeRegistryPass(status *kitchenv1alpha1.RegistryPruneStatus) string {
	sentence := fmt.Sprintf("%d repositories: %d tags kept, %d removed", status.Repositories, status.Kept, status.Removed)
	if status.Protected > 0 {
		sentence += fmt.Sprintf(", %d images tagged so the registry keeps them", status.Protected)
	}
	if len(status.Missing) > 0 {
		sentence += fmt.Sprintf("; %d release images are no longer in the registry", len(status.Missing))
	}
	if len(status.Skipped) > 0 {
		sentence += fmt.Sprintf("; %d repositories skipped", len(status.Skipped))
	}
	return sentence
}

// publish writes the pass onto the singleton. Best effort, like every sweep's
// status: the pass's job is the pass.
func (p *RegistryPruner) publish(ctx context.Context, status *kitchenv1alpha1.RegistryPruneStatus) {
	current := &kitchenv1alpha1.Kitchen{}
	if err := p.Client.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, current); err != nil {
		return
	}
	if status == nil && current.Status.RegistryPrune == nil {
		return
	}
	current.Status.RegistryPrune = status
	if err := p.Client.Status().Update(ctx, current); err != nil {
		logf.FromContext(ctx).V(1).Info("the registry prune status was not published", "reason", err.Error())
	}
}
