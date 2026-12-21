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
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/activity"
	"github.com/Bermos/Kitchen/internal/attestation"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/clickhouse"
	"github.com/Bermos/Kitchen/internal/detect"
	"github.com/Bermos/Kitchen/internal/framework"
	"github.com/Bermos/Kitchen/internal/gitprovider"
	"github.com/Bermos/Kitchen/internal/provider"
	"github.com/Bermos/Kitchen/internal/repoconfig"
)

const (
	labelBuild   = "kitchen.bermos.dev/build"
	labelBuildNS = "kitchen.bermos.dev/build-namespace"

	// BuilderID identifies the build platform in the provenance it produces.
	//
	// SLSA's point in asking for it is that a verifier decides how much a
	// provenance statement is worth by who produced it, so the identifier has
	// to name the platform rather than the run. It carries no version: the
	// platform's version is in Kitchen's own build record, attached to the
	// same artifact, and a builder id that moved every release would make
	// every policy that pinned it fail on upgrade.
	BuilderID = "https://kitchen.bermos.dev/builder/buildkit"

	// buildJobTTLSeconds is how long a finished build Job (and its pod)
	// sticks around. It is a collection window, not a retention policy:
	// the collector tails the pod's log file, so the pod has to outlive
	// the last flush. An hour is far past the seconds it actually takes
	// and still keeps finished jobs from piling up in the namespace.
	buildJobTTLSeconds = 3600

	// DefaultBuildTimeoutMinutes is the longest a build Job may be active
	// before the job-controller ends it, when the Kitchen object names no
	// ceiling of its own. It is generous — an hour is far past any build this
	// platform is meant to run — because the point of it is that a build has
	// an end at all, not that it is a time budget.
	//
	// It is the CRD's default spelled a second time, for the reason
	// DefaultBuildConcurrency is: it is what a build gets when the platform
	// object cannot be read at all, and a build with no deadline is the bug
	// the deadline exists for.
	DefaultBuildTimeoutMinutes = 60

	// DefaultBuildConcurrency is how many builds run at once when the Kitchen
	// object names no limit. It is exported because the API reports the queue
	// against it, and a status bar reading "1 of 0" would be its own bug.
	DefaultBuildConcurrency = 2

	// dockerConfigDir is where a build pod finds the registry credentials
	// it pushes with, and the value of DOCKER_CONFIG in every builder.
	dockerConfigDir = "/kitchen/.docker"

	// gitCredentialDir is where a build pod's clone container finds the token
	// it clones the repository with, and gitCredentialFile the one file in
	// it. Neither is ever the token itself: the value stays in a mounted
	// Secret, so it reaches no pod spec, no argv and no clone URL — and no
	// container of the build but the clone (#425).
	gitCredentialDir  = "/kitchen/.git-credentials"
	gitCredentialFile = gitCredentialDir + "/token"

	// volumeGitCredential is that mount's volume, named in both pod shapes.
	volumeGitCredential = "git-credential"

	// buildContextDir is the volume a Dockerfile build's clone lands on and
	// buildContextSourceDir the checkout itself; what is beside it is the
	// clone's own scratch — git's home, and the askpass helper it writes.
	// BuildKit is handed that directory as its context, so the whole of what
	// a Dockerfile can read is a checkout of the commit under build.
	buildContextDir       = "/kitchen/context"
	buildContextSourceDir = buildContextDir + "/source"

	// volumeBuildContext is that volume, an emptyDir the pod owns: the clone
	// writes it and the builder reads it, and nothing survives the build.
	volumeBuildContext = "build-context"

	// volumeDockerConfig is the credential that may push, and
	// volumeDockerConfigRead the one that may not. A pod carries both and
	// each container mounts one of them: which credential a container holds
	// is the whole of #424, and a volume it does not mount is a file it
	// cannot read.
	volumeDockerConfig     = "docker-config"
	volumeDockerConfigRead = "docker-config-read"

	// terminationLogPath is where a builder leaves what the reconciler needs
	// back from it — the digest of the image it pushed. Kubernetes surfaces
	// the file as the container's termination message, so nothing has to be
	// read out of the pod's log.
	terminationLogPath = "/dev/termination-log"

	// buildkitMetadataPath is where BuildKit writes that digest first, before
	// anything copies it to the termination log.
	//
	// It cannot write it there directly. `--metadata-file` is written
	// atomically — a temporary file beside the destination, then a rename —
	// and the destination's directory is /dev: a runtime-created tmpfs owned
	// by root and mode 0755 in every cluster. The file itself is
	// world-writable, which is why the CNB lifecycle's in-place `-report`
	// write works, but a builder running as UID 1000 cannot create a
	// neighbour for it. The result was a build that pushed its image, its
	// manifest and its cache and then died on the last line, exactly as
	// buildkitCacheArgs describes for the cache export one step earlier.
	//
	// /tmp is the builder's own: buildctl-daemonless.sh already mkdirs its
	// daemon state there. It has to be a path kubelet has not pre-created,
	// which rules out pointing terminationMessagePath at it — kubelet makes
	// that file root-owned, and the rename into sticky /tmp is refused.
	buildkitMetadataPath = "/tmp/kitchen-build-metadata.json"

	// reasonFrameworkNotDetected is a repository the platform read and did
	// not recognise, with no Dockerfile to fall back to. It is the failure
	// "auto" exists to be able to report: the alternative is a builder's own
	// error about a file the repository never had.
	reasonFrameworkNotDetected = "FrameworkNotDetected"

	// reasonRepositoryUnreadable is the repository itself not being readable:
	// it is not there, or the connection's credential cannot see it. It is
	// its own reason because it is not a repository the platform read and did
	// not recognise — nothing was read — and the two are otherwise the same
	// 404 one layer apart, which is how it came to be reported as a root
	// directory that is not there.
	reasonRepositoryUnreadable = "RepositoryUnreadable"

	// reasonSourceUnreadable is the platform not being able to look at the
	// repository at all. It keeps the Build queued rather than failing it —
	// nothing about the commit caused it.
	reasonSourceUnreadable = "SourceUnreadable"

	// reasonConfigInvalid is the commit's own kitchen.json being wrong: bad
	// JSON, a key nothing recognises, or a declaration the file is not
	// allowed to make. It fails the build rather than being built around,
	// because the file exists so that committing a change to it changes the
	// deploy — a setting quietly ignored would make that untrue in exactly
	// the case where somebody is watching for it.
	reasonConfigInvalid = "ConfigInvalid"

	// reasonSecurityCeiling is the commit's own kitchen.json asking for a
	// `runtime.security` the project's posture does not allow a repository
	// to change. It is the one thing in that file that is ignored rather
	// than refused, which is why it needs a reason of its own to be said
	// under: the project's settings are the ceiling (#431), and a preview
	// that would not build over a line somebody wrote before the ceiling
	// existed would be a worse answer than a build that says what it did.
	reasonSecurityCeiling = "SecurityCeiling"

	// reasonNoLockfileBuildpack is a build root locked by a package manager
	// no builder that can build this framework has a buildpack for, so the
	// dependencies were resolved from the manifest instead of taken from the
	// lockfile. Like the ceiling above, it is a fact recorded rather than a
	// refusal: the build runs, and usually succeeds — with versions nobody
	// tested (#568).
	reasonNoLockfileBuildpack = "NoLockfileBuildpack"

	// reasonBuildFailed marks the one failure that is the repository's own:
	// the build ran and the image did not come out. Every other reason is
	// the platform failing to run it at all, which reports differently on
	// the commit.
	reasonBuildFailed = "BuildFailed"

	// reasonBuildOutOfMemory is the build that reached the platform's memory
	// ceiling and was killed for it. It is the commit's own failure like
	// reasonBuildFailed — the build ran and no image came out — and it is
	// separate from it because the fix is a different one: the ceiling is the
	// operator's setting, and an exit code alone says nothing about which of
	// the two moved too far.
	reasonBuildOutOfMemory = "BuildOutOfMemory"

	// reasonTargetNotSupported is a build that named a Dockerfile stage and
	// is not being built from a Dockerfile. The buildpacks lifecycle has no
	// stages — it turns one application directory into one image — so the
	// target it was handed could only be ignored, and an ignored target is
	// the successful build of the wrong artifact this whole setting exists
	// to stop. Nothing is built, and the message says which of the two
	// settings to change.
	reasonTargetNotSupported = "DockerfileTargetNotSupported"

	// reasonTargetNotFound is a build whose Dockerfile has no stage by the
	// name it was given. BuildKit is what discovers it — the file is not read
	// before the build — and this is where its own sentence about a target it
	// could not find is turned into one naming the stage, the file and where
	// the name was declared.
	reasonTargetNotFound = "DockerfileTargetNotFound"

	// reasonSourceUnreviewed is a build refused because the commit cannot be
	// shown to have arrived through a reviewed pull request. It is a distinct
	// reason from a build that failed, because nothing was built: the change
	// was not run, and somebody has to be able to tell that from a broken
	// compile without reading the message.
	reasonSourceUnreviewed = "SourceUnreviewed"
)

// BuildReconciler reconciles a Build: it runs a BuildKit Job for the commit,
// records the pushed image digest, creates the resulting Release, and
// auto-promotes it to the production Environment when the branch matches.
type BuildReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Activity feeds the dashboard's recent-activity feed. May be nil.
	Activity *activity.Recorder
	// Audit appends this reconciler's state transitions to the tamper-evident
	// log. Unlike Activity it is waited on: a transition it refuses is a
	// transition this reconciler does not make. May be nil.
	Audit *audit.Recorder
	// GitProviders resolves a Provider for a Connection, for reporting the
	// build's outcome back onto its commit. Defaults to gitprovider.Default;
	// tests inject fakes.
	GitProviders gitprovider.Factory
	// QualityGateImage is the image the gate publisher runs. It is the
	// operator's own image — the publisher is another binary in it — and the
	// chart passes it in, because a pod cannot read its own image back.
	// Without it, gates are configured and never run.
	QualityGateImage string

	// Attesters resolves how signed evidence reaches the registry a build
	// pushed to. Nil talks to the real registry with the build's own
	// credential; tests point it at an in-process one.
	Attesters AttesterFactory
	// CacheProbes resolves how the reconciler asks a registry whether a
	// layer cache is there. Nil asks the real one; tests answer without a
	// registry at all.
	CacheProbes CacheProbeFactory
	// Resolvers resolves how the reconciler asks a registry which digest a
	// vendored image reference names (#307). Nil asks the real one with the
	// credential the pods will pull with; tests answer without a registry.
	Resolvers ImageResolverFactory

	// PodLogs reads the tail of a failing build container's output, which is
	// what turns "the job failed" into a diagnosis. SetupWithManager fills it
	// in from the manager's own configuration; tests answer without a
	// kubelet. Nil records the failure without its log rather than failing.
	PodLogs PodLogReader

	// APIReader reads straight from the API server, bypassing the cache.
	// Events are what it is for: the field selectors that find the warnings
	// on a build Job are not served by the cache, and a Job whose pods were
	// refused before they existed says nothing anywhere else.
	// SetupWithManager fills it in; nil reports the stall without its reason
	// rather than failing.
	APIReader client.Reader
}

// buildTarget is where a build pushed and how: the registry, the credential
// it authenticated with, and the strategy it was built under. It travels
// together because everything downstream of a finished build — the digest, the
// evidence attached to it, the pull secret the deployment needs — is a
// question about the same registry.
type buildTarget struct {
	// Connection is the dockerRegistry Connection the project pushes
	// through, in the platform namespace.
	Connection *kitchenv1alpha1.Connection
	// Registry is that connection resolved: prefix, server and base URL.
	Registry provider.RegistryTarget
	// Strategy the build was actually run under, after detection.
	Strategy kitchenv1alpha1.BuildStrategy
	// Tag is the reference the builder was told to push, before the digest
	// is known.
	Tag string
	// Namespace is the application namespace the Job ran in.
	Namespace string
}

// correlationFor ties every record a commit produces together: the build's own
// transitions, the Release it leaves behind, and the Environment that takes
// it. The commit is the cause, so the commit is the correlation.
func correlationFor(build *kitchenv1alpha1.Build) string {
	return build.Spec.Git.SHA
}

// git reports the build's progress back to the repository the commit came
// from. Posting is best effort: it never fails a build.
func (r *BuildReconciler) git() gitReporting {
	return gitReporting{Client: r.Client, Factory: r.GitProviders}
}

// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=builds,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=builds/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=builds/finalizers,verbs=update
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=projects;connections;kitchens,verbs=get;list;watch
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=releases;environments,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=promotions,verbs=get;list;watch;create
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=exceptions,verbs=get;list;watch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods/log,verbs=get
// +kubebuilder:rbac:groups="",resources=events,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch

// projectFor is the project this Build belongs to, and which of the two kinds
// of Build it is (#307).
//
// The two questions are one call because the second is only ever asked of the
// answer to the first, and both end the reconcile in the same three ways: the
// project is not there yet, the Build and the project disagree about whether
// there is a commit, or there is no commit at all and the whole of this Build
// is an acquisition — resolving the digest an image reference names and
// freezing it onto a Release without running a builder. A stop is a result
// Reconcile returns as its own; a nil one is a build of a repository, which
// is the rest of Reconcile.
func (r *BuildReconciler) projectFor(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
) (*kitchenv1alpha1.Project, *ctrl.Result, error) {
	project := &kitchenv1alpha1.Project{}
	key := types.NamespacedName{Namespace: build.Namespace, Name: build.Spec.ProjectRef.Name}
	if err := r.Get(ctx, key, project); err != nil {
		result, err := r.pending(ctx, build, "ProjectMissing", err)
		return nil, &result, err
	}
	switch {
	case !project.Spec.Source.HasRepository() && build.FromRepository():
		result, err := r.fail(ctx, build, project, reasonSourceMismatch, fmt.Sprintf(
			"this build names commit %s, and project %s has no repository: its source is the image %s",
			shortSHA(build.Spec.Git.SHA), project.Name, project.Spec.Source.ImageSource().Reference()))
		return project, &result, err
	case !project.Spec.Source.HasRepository():
		result, err := r.acquire(ctx, build, project)
		return project, &result, err
	case !build.FromRepository():
		result, err := r.fail(ctx, build, project, reasonSourceMismatch, fmt.Sprintf(
			"this build names no commit, and project %s is built from %s: every build of it is of a commit",
			project.Name, project.Spec.Source.GitSource().Repo))
		return project, &result, err
	}
	return project, nil, nil
}

// Reconcile drives a Build from Queued through a BuildKit Job to a Release.
// reconcileFinished is everything that still happens to a build that is over:
// a preview owed to a pull request the platform heard about late, the quality
// gates, and the bill of materials generated for a vendored artifact whose
// publisher supplied none (#309).
//
// The two that produce evidence are asked for their own next visit, and the
// sooner of the two is the one taken — a gate polled every ten seconds must
// not have its requeue pushed out by a scanner that is happy to be looked at
// in a minute.
func (r *BuildReconciler) reconcileFinished(
	ctx context.Context, build *kitchenv1alpha1.Build,
) (ctrl.Result, error) {
	if err := r.adoptLatePreview(ctx, build); err != nil {
		return ctrl.Result{}, err
	}
	observed, err := r.reconcileObservedSBOMs(ctx, build)
	if err != nil {
		return ctrl.Result{}, err
	}
	gated, err := r.reconcileGates(ctx, build)
	if err != nil {
		return ctrl.Result{}, err
	}
	return soonestOf(observed, gated), nil
}

func (r *BuildReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	build := &kitchenv1alpha1.Build{}
	if err := r.Get(ctx, req.NamespacedName, build); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !build.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if isTerminal(build.Status.Phase) {
		// The build is over and nothing below can change it. Two things still
		// happen to a finished build. One is a pull request the platform was
		// told about after this build ended, which is a preview environment
		// owed to a release that already exists. The other is the evidence
		// that accretes onto the artifact afterwards: the quality gates, and
		// the bill of materials the platform generates for a vendored
		// artifact whose publisher supplied none (#309). Both run over
		// something that already exists and hold nothing up by taking their
		// time.
		return r.reconcileFinished(ctx, build)
	}

	project, stop, err := r.projectFor(ctx, build)
	if stop != nil {
		return *stop, err
	}

	builds := r.platformBuilds(ctx)
	strategy := resolveStrategy(project, build, builds.DefaultStrategy)
	switch strategy {
	case kitchenv1alpha1.BuildStrategyDockerfile, kitchenv1alpha1.BuildStrategyBuildpacks,
		kitchenv1alpha1.BuildStrategyAuto:
	default:
		return r.fail(ctx, build, project, "StrategyUnsupported",
			fmt.Sprintf("build strategy %q is not supported yet", strategy))
	}

	registryConn := &kitchenv1alpha1.Connection{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: build.Namespace, Name: project.Spec.RegistryConnection()}, registryConn); err != nil {
		return r.pending(ctx, build, "RegistryConnectionMissing", err)
	}
	registry, err := provider.Registry(registryConn)
	if err != nil {
		return r.pending(ctx, build, "RegistryConfigInvalid", err)
	}

	appNS := appNamespace(project.Name)
	if err := ensureNamespace(ctx, r.Client, appNS, project.Name); err != nil {
		return ctrl.Result{}, err
	}
	// The credential that pushes, and beside it the one that cannot where
	// the registry issues one. The second is what the phases of a build that
	// run the repository's own code are given, and what a gate or a scan
	// over the artifact reads with later (#424). A registry that issues none
	// is not a failed build: the Connection's status is where that is
	// reported, and the build carries the credential it always did. On the
	// bundled registry both are the project's own accounts, which reach this
	// project's repositories and no other's.
	credsSecret, readSecret, err := writeRegistryCredentials(ctx, r.Client, registryConn, project, appNS)
	if err != nil {
		return r.pending(ctx, build, "RegistryCredentialsMissing", err)
	}
	credentials := credentialsWithRead(credsSecret, readSecret)
	// A repository nobody can read anonymously needs the source Connection's
	// token to clone, and one anybody can read needs nothing. Which of the
	// two this is cannot be known from here — GitHub answers a private
	// repository and a repository that does not exist identically — so a
	// credential that cannot be resolved parks nothing: the build runs
	// anonymously and says, if it fails, what it did not have.
	gitCreds := r.resolveGitCredential(ctx, project, build.Namespace, appNS)

	web := webPlan(project, build, registry, strategy)
	target := buildTarget{
		Connection: registryConn,
		Registry:   registry,
		Strategy:   strategy,
		Tag:        web.Tag,
		Namespace:  appNS,
	}

	job := &batchv1.Job{}
	err = r.Get(ctx, types.NamespacedName{Namespace: appNS, Name: web.Job}, job)
	switch {
	case apierrors.IsNotFound(err):
		// How the commit reached the branch is established here, before the
		// Job exists — that is what "refuse before the build is scheduled"
		// means, and it is where the compute is. The Build stays and says why
		// it was refused: refusing without a record would be the platform
		// quietly dropping changes. It stays first, ahead of everything the
		// commit itself gets to say, because a commit nobody reviewed does
		// not get to be read for its configuration either.
		if build.Status.Source == nil {
			source, refusal := r.resolveSourceProvenance(ctx, build, project)
			build.Status.Source = source
			if refusal != nil {
				return r.fail(ctx, build, project, reasonSourceUnreviewed, refusal.Error())
			}
			if err := r.Status().Update(ctx, build); err != nil {
				return ctrl.Result{}, err
			}
		}
		// What the commit itself says, and whether it is built at all —
		// both settled before anything is created, and both before the
		// concurrency gate.
		if stop, err := r.prepareBuild(ctx, build, project); stop != nil {
			return *stop, err
		}
		if waiting, res := r.gateConcurrency(ctx, build, builds.Concurrency); waiting {
			return res, nil
		}
		strategy = resolveStrategy(project, build, builds.DefaultStrategy)
		target.Strategy = strategy
		detected, stop, err := r.decide(ctx, build, project, strategy)
		if stop != nil {
			return *stop, err
		}
		if detected.Strategy != "" {
			strategy = detected.Strategy
			target.Strategy = strategy
		}
		// The same question for every workload that left its own strategy
		// open, over its own root directory. It is asked here rather than
		// inside the planning below because a repository that cannot be read
		// parks the Build, and a workload nothing recognises fails it naming
		// itself — neither of which a plan can express.
		workloadFrameworks, stop, err := r.detectWorkloads(ctx, build, project)
		if stop != nil {
			return *stop, err
		}
		// Every image this commit produces, the project's own first. A
		// project whose workloads declare no build of their own plans one,
		// which is the build that was always here.
		web = webPlan(project, build, registry, strategy)
		plans := buildPlansFor(project, build, registry, web, workloadFrameworks)
		// Checked once every plan is settled and before anything is created:
		// a stage means nothing to a lifecycle that has none, and an image
		// built ignoring one would be pushed and reported as a success.
		if stop, err := r.refuseUnbuildableTarget(ctx, build, project, plans); stop != nil {
			return *stop, err
		}
		// Planned before the Job exists, because the plan is part of the pod
		// spec and a Job's template cannot be edited afterwards. The web
		// process's cache is the one recorded on the Build: it is the one
		// every project has, and a per-workload cache report would be four
		// numbers where the screen shows one.
		cache := r.planCache(ctx, build, project, builds.Cache, target, web)
		workloads := make([]kitchenv1alpha1.WorkloadBuildStatus, 0, len(plans)-1)
		for _, plan := range plans {
			planCacheStatus := cache
			if !plan.isWeb() {
				planCacheStatus = r.planCache(ctx, build, project, builds.Cache, target, plan)
				workloads = append(workloads, kitchenv1alpha1.WorkloadBuildStatus{
					Name:              plan.Workload,
					Job:               plan.Job,
					Repository:        plan.Repository,
					Strategy:          plan.Strategy,
					DockerfileTarget:  plan.DockerfileTarget,
					DetectedFramework: plan.DetectedFramework,
					Phase:             kitchenv1alpha1.BuildRunning,
				})
			}
			// The framework each image was built against: the web process's
			// own, and for a workload the one detection made of its
			// directory — which is empty where the workload named its
			// strategy and asked detection nothing.
			planDetected := detected
			if !plan.isWeb() {
				planDetected = workloadFrameworks[plan.Workload]
			}
			if err := r.createJob(ctx, build, project, plan, planDetected, planCacheStatus,
				builds, appNS, credentials, gitCreds.Secret); err != nil {
				return ctrl.Result{}, err
			}
			log.Info("build job created",
				"namespace", appNS, "job", plan.Job, "image", plan.Tag, "workload", plan.Workload,
				"strategy", plan.Strategy, "framework", planDetected.Name,
				"target", plan.DockerfileTarget,
				"cache", planCacheStatus.Ref, "cacheWarm", planCacheStatus.Warm)
		}
		if err := r.Audit.Record(ctx, audit.Transition{
			Object:      build,
			Kind:        audit.KindBuild,
			Controller:  actorBuildController,
			Correlation: correlationFor(build),
			From:        string(build.Status.Phase),
			To:          string(kitchenv1alpha1.BuildRunning),
			Project:     project.Name,
			Reason:      "the build job was created",
			Details: map[string]any{
				"commit":    build.Spec.Git.SHA,
				"branch":    build.Spec.Git.Branch,
				"strategy":  string(strategy),
				"framework": detected.Name,
				"image":     web.Tag,
				"cacheWarm": cache.Warm,
				"workloads": workloadNames(plans),
			},
		}); err != nil {
			return ctrl.Result{}, err
		}
		build.Status.Phase = kitchenv1alpha1.BuildRunning
		build.Status.DetectedFramework = detected.Name
		// Whether the lockfile the repository committed is the one this
		// build installed from. It is recorded here, beside the framework
		// that decided it, because it is a fact about the project's own
		// image — the one `status.detectedFramework` is about. A workload's
		// own build root still picks its own builder, since that is decided
		// per plan; what it does not get is a second condition, because the
		// Build has one set of them and four rows saying the same thing
		// would bury the one somebody has to read.
		noteLockfile(ctx, build, detected)
		// What this build was told to produce, recorded at the moment it was
		// told: the project's setting moves, and this build does not. This is
		// the unit's own stage — the web process's, and the one every
		// workload that named none was built to; each workload's is recorded
		// on its own row below.
		build.Status.DockerfileTarget = web.DockerfileTarget
		// What actually built the image, after `auto` has had detection's
		// answer written over it. It is recorded beside the stage and for the
		// same reason, and it is read again at deploy time: a buildpacks
		// image is started through its own launcher, and nothing downstream
		// can work that out from the image alone (#440).
		build.Status.Strategy = web.Strategy
		build.Status.Cache = cache
		build.Status.Workloads = workloads
		build.Status.StartedAt = ptr.To(metav1.Now())
		meta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{
			Type: condReady, Status: metav1.ConditionFalse, Reason: "BuildRunning",
			Message: "build job is running", ObservedGeneration: build.Generation,
		})
		// The commit gets its pending check here and its verdict when the
		// job finishes: both phases are entered once, since a terminal
		// Build returns above and a running one never comes back here.
		r.git().reportBuild(ctx, project, build, gitprovider.CommitPending, "the build is running")
		return ctrl.Result{}, r.Status().Update(ctx, build)
	case err != nil:
		return ctrl.Result{}, err
	}

	// Every image this commit produces, observed together. A unit is over
	// when all of it is over: the first workload to fail fails the Build
	// naming itself, and nothing succeeds until every one of them pushed —
	// three of four workloads a commit ahead of the fourth is worse than a
	// deploy that did not happen.
	outcomes, err := r.observePlans(ctx, build, project, registry, web, appNS)
	if err != nil {
		return ctrl.Result{}, err
	}
	if failure := firstFailure(outcomes); failure != nil {
		// The Job's own message names no container and no exit code, so the
		// pod is asked before it is collected: what failed, how, and the last
		// thing it printed. It is written onto the Build because the pod is
		// deleted with the job and the Build is not.
		build.Status.Failure = r.diagnoseJobFailure(ctx, failure.Job, failure.Message)
		build.Status.Workloads = workloadStatuses(outcomes, nil)
		reason, message := restateFailure(project, build, *failure, builds.Resources.Memory,
			r.pushTargetOf(ctx, registryConn, registry.Server))
		return r.fail(ctx, build, project, reason, gitCreds.explain(message))
	}
	if !allComplete(outcomes) {
		// Whichever of them is still going is what the Build is waiting on,
		// and the stall diagnosis is made against the first that has not
		// finished — a unit whose second workload cannot be scheduled says
		// so rather than reporting the first one's healthy progress.
		return r.observeRunning(ctx, build, project, pendingJob(outcomes, job), outcomes)
	}
	return r.succeed(ctx, build, project, job, target, outcomes)
}

// restateFailure is what a failed Job becomes on the Build: the reason the
// platform files it under, and the sentence a person reads.
//
// Four failures are restated rather than reported as the exit status they
// are, because in none of them is the exit status the answer:
//
//   - A build killed for its memory hit the platform's own ceiling, and the
//     sentence that says so is the difference between a fix and "the build
//     died and I do not know why".
//   - A build that asked for a stage its Dockerfile does not have fails in the
//     builder's own words about an option nobody typed. It is the repository's
//     own failure like any other broken build, and it is restated because the
//     fix is a name in one of three places.
//   - A build the node refused a user namespace to dies in rootlesskit's words
//     about disk space, which is about neither disk nor space. It keeps the
//     reason of a build that failed — it ran, and no image came out — and
//     gains a message naming the sysctl, because that is the fix and nothing
//     the builder printed mentions it.
//   - A build whose push the registry abandoned halfway — the upload it had
//     accepted is gone, or what arrived does not match its digest — says so
//     in the registry's protocol vocabulary, which reads as a flaky registry.
//     It most often means the registry's storage is full, and the message
//     says that, and where the platform's own registry's room is shown. It
//     keeps the reason of a build that failed for the same reason the
//     user-namespace case does: it ran, and no image came out.
//
// The diagnosis is already on build.Status.Failure, written from the pod by
// the caller; this refines its message and names which image of the commit
// died, which is the first thing a unit's owner needs and the one thing the
// diagnosis cannot say.
func restateFailure(
	project *kitchenv1alpha1.Project,
	build *kitchenv1alpha1.Build,
	failure planOutcome,
	memoryCeiling string,
	target pushTarget,
) (string, string) {
	reason := reasonBuildFailed
	switch {
	case outOfMemory(build.Status.Failure):
		reason = reasonBuildOutOfMemory
		build.Status.Failure.Message = outOfMemoryMessage(build.Status.Failure, memoryCeiling)
	case targetNotFound(failure.Plan, build.Status.Failure):
		reason = reasonTargetNotFound
		build.Status.Failure.Message = targetNotFoundMessage(project, build, failure.Plan)
	case userNamespacesDenied(build.Status.Failure):
		build.Status.Failure.Message = userNamespacesDeniedMessage(build.Status.Failure)
	case registryRejectedUpload(build.Status.Failure):
		build.Status.Failure.Message = registryRejectedUploadMessage(build.Status.Failure, target)
	}
	message := failureMessage(build.Status.Failure, failure.Message)
	if !failure.Plan.isWeb() {
		message = failure.Plan.describe() + ": " + message
	}
	return reason, message
}

// observePlans reads back the Job behind every image this Build produces.
//
// What it observes is what the Build recorded starting — see plansUnderway,
// and the stall that reading the project again would produce. A Job that is
// missing is a plan whose creation pass has not reached it, which the caller
// waits for rather than treating as an absence.
func (r *BuildReconciler) observePlans(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	registry provider.RegistryTarget,
	web buildPlan,
	appNS string,
) ([]planOutcome, error) {
	plans := plansUnderway(project, build, registry, web)
	outcomes := make([]planOutcome, 0, len(plans))
	for _, plan := range plans {
		outcome := planOutcome{Plan: plan}
		job := &batchv1.Job{}
		switch err := r.Get(ctx, types.NamespacedName{Namespace: appNS, Name: plan.Job}, job); {
		case apierrors.IsNotFound(err):
			// Not created yet, or created and collected. Either way there is
			// nothing to conclude from it.
		case err != nil:
			return nil, err
		default:
			outcome.Job = job
			outcome.Complete, outcome.Failed, outcome.Message = jobOutcome(job)
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, nil
}

// firstFailure is the plan that failed, in plan order, or nil.
func firstFailure(outcomes []planOutcome) *planOutcome {
	for i := range outcomes {
		if outcomes[i].Failed {
			return &outcomes[i]
		}
	}
	return nil
}

// allComplete reports whether every image this Build produces has been
// pushed.
func allComplete(outcomes []planOutcome) bool {
	for i := range outcomes {
		if !outcomes[i].Complete {
			return false
		}
	}
	return len(outcomes) > 0
}

// pendingJob is the Job the Build is waiting on: the first that has not
// finished, falling back to the web process's when every Job is missing.
func pendingJob(outcomes []planOutcome, fallback *batchv1.Job) *batchv1.Job {
	for i := range outcomes {
		if !outcomes[i].Complete && outcomes[i].Job != nil {
			return outcomes[i].Job
		}
	}
	return fallback
}

// workloadNames is what the audit record says a build produced besides the
// project's own image.
func workloadNames(plans []buildPlan) []string {
	names := make([]string, 0, len(plans))
	for _, plan := range plans {
		if !plan.isWeb() {
			names = append(names, plan.Workload)
		}
	}
	return names
}

// workloadStatuses is the row per workload the Build carries, with the
// resolved image where one is known.
func workloadStatuses(outcomes []planOutcome, images map[string]string) []kitchenv1alpha1.WorkloadBuildStatus {
	statuses := make([]kitchenv1alpha1.WorkloadBuildStatus, 0, len(outcomes))
	for _, outcome := range outcomes {
		if outcome.Plan.isWeb() {
			continue
		}
		statuses = append(statuses, workloadStatusFor(outcome, images[outcome.Plan.Workload]))
	}
	return statuses
}

// platformBuilds is the Kitchen singleton's build configuration, or its zero
// value when the singleton cannot be read. Every field has a defined meaning
// when unset — an unset ceiling is the unbounded build every installation ran
// before there was one — so a build never waits on the platform object to
// answer.
func (r *BuildReconciler) platformBuilds(ctx context.Context) kitchenv1alpha1.BuildsSpec {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := r.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
		return kitchenv1alpha1.BuildsSpec{}
	}
	return kitchen.Spec.Builds
}

// buildDeadline is what the job controller is told a build may take, from the
// platform's own setting: nil for the installation that has said its builds
// have no deadline, and the minutes as seconds for every other one.
//
// A deadline nobody has set is the compiled default rather than none, which is
// the reading that matters for a platform object that could not be read at
// all: a build with no end is the bug the deadline exists for, and an unset
// field is exactly what an installation older than the field has.
//
// A negative number cannot reach here through admission or the API, and is
// read as no deadline rather than as a Job the API server would refuse.
func buildDeadline(minutes *int32) *int64 {
	timeout := int32(DefaultBuildTimeoutMinutes)
	if minutes != nil {
		timeout = *minutes
	}
	if timeout <= 0 {
		return nil
	}
	return ptr.To(int64(timeout) * 60)
}

// platformAttestation is what the builder is asked to attest, resolved against
// the platform singleton.
//
// A singleton that cannot be read answers "nothing", rather than the defaults
// the CRD would have applied. That is deliberate and it is the conservative
// direction: asking for attestations the installation may have turned off
// costs every build a scanner pull and changes the shape of what is pushed,
// where not asking costs a build nothing it can not get back by reconciling
// again once the object is readable.
func (r *BuildReconciler) platformAttestation(ctx context.Context) kitchenv1alpha1.BuildAttestationSpec {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := r.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
		return kitchenv1alpha1.BuildAttestationSpec{}
	}
	if !kitchen.Spec.Compliance.Attestation.Enabled {
		// Nothing will be signed, so nothing is worth the build time: an
		// unsigned statement sitting in the registry is not evidence, it is
		// a claim anything with push access could have written.
		return kitchenv1alpha1.BuildAttestationSpec{}
	}
	return kitchen.Spec.Compliance.Attestation.Build
}

// sbomGenerator is the scanner image to run, defaulting to the pinned one.
func sbomGenerator(attest kitchenv1alpha1.BuildAttestationSpec) string {
	if attest.SBOMGenerator != "" {
		return attest.SBOMGenerator
	}
	return SBOMGeneratorImage
}

// resolveStrategy is how a build gets made, as far as configuration decides
// it. The commit's own kitchen.json is asked first, then the Project; one
// left on "auto" takes the platform's default, which is where an operator
// says what an unconfigured project should do.
//
// The file comes first because it is the only one of the three that travels
// with the code: a commit that added a Dockerfile said so in the same change.
//
// "auto" all the way down stays "auto", and is answered by reading the
// repository — see decide. An operator who wants one strategy for everything
// says so in Kitchen.spec.builds.defaultStrategy, and detection never runs.
func resolveStrategy(
	project *kitchenv1alpha1.Project,
	build *kitchenv1alpha1.Build,
	platformDefault kitchenv1alpha1.BuildStrategy,
) kitchenv1alpha1.BuildStrategy {
	strategy := repoconfig.Strategy(build.Status.Config, project.Spec.Build.Strategy)
	if strategy == "" || strategy == kitchenv1alpha1.BuildStrategyAuto {
		strategy = platformDefault
	}
	if strategy == "" {
		return kitchenv1alpha1.BuildStrategyAuto
	}
	return strategy
}

// decide turns the configured strategy into a framework, by reading the
// repository where configuration left the question open.
//
// The two strategies ask for different things from detection. On "auto" it is
// the decision itself, and a repository that cannot be read or cannot be
// recognised has to stop the build — reporting that is the whole point of the
// feature. On an explicit "buildpacks" the project has already decided, and
// detection only adds what the lifecycle is told about a static site: it is
// best effort there, and a failure to detect is logged and built through.
//
// A non-nil second return is the Build having been parked or failed: the
// caller returns that result and error rather than building anything.
func (r *BuildReconciler) decide(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	strategy kitchenv1alpha1.BuildStrategy,
) (framework.Framework, *ctrl.Result, error) {
	if strategy == kitchenv1alpha1.BuildStrategyDockerfile {
		// Nothing to learn: the repository's Dockerfile is the instructions.
		return framework.Framework{}, nil, nil
	}

	detected, err := r.detectFramework(ctx, project, build, strategy)
	if err == nil {
		return detected, nil, nil
	}

	if strategy == kitchenv1alpha1.BuildStrategyBuildpacks {
		logf.FromContext(ctx).Info("building with buildpacks without a detected framework",
			"project", project.Name, "build", build.Name, "cause", err.Error())
		return framework.Framework{}, nil, nil
	}

	if errors.Is(err, errSourceUnreadable) {
		// The platform cannot look right now. The Build waits rather than
		// failing a commit for the provider being unreachable.
		res, updateErr := r.pending(ctx, build, reasonSourceUnreadable, err)
		return framework.Framework{}, &res, updateErr
	}

	if errors.Is(err, errRepositoryUnreadable) {
		// The repository is not there, or this connection may not see it.
		// That is the project's configuration rather than the provider
		// having a bad minute, so the Build fails saying so instead of
		// queueing for a repository that is not going to appear — and it
		// fails saying that, rather than describing a root directory.
		res, updateErr := r.fail(ctx, build, project, reasonRepositoryUnreadable, err.Error())
		return framework.Framework{}, &res, updateErr
	}
	res, updateErr := r.fail(ctx, build, project, reasonFrameworkNotDetected, err.Error())
	return framework.Framework{}, &res, updateErr
}

// gateConcurrency keeps the Build queued while the platform-wide concurrency
// limit is reached.
func (r *BuildReconciler) gateConcurrency(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	concurrency int32,
) (bool, ctrl.Result) {
	limit := int32(DefaultBuildConcurrency)
	if concurrency > 0 {
		limit = concurrency
	}

	builds := &kitchenv1alpha1.BuildList{}
	if err := r.List(ctx, builds, client.InNamespace(build.Namespace)); err != nil {
		return false, ctrl.Result{}
	}
	running := int32(0)
	for _, b := range builds.Items {
		if b.Name != build.Name && b.Status.Phase == kitchenv1alpha1.BuildRunning {
			running++
		}
	}
	if running < limit {
		return false, ctrl.Result{}
	}

	if build.Status.Phase != kitchenv1alpha1.BuildQueued {
		build.Status.Phase = kitchenv1alpha1.BuildQueued
		meta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{
			Type: condReady, Status: metav1.ConditionFalse, Reason: "Queued",
			Message: "waiting for a free build slot", ObservedGeneration: build.Generation,
		})
		if err := r.Status().Update(ctx, build); err != nil {
			return true, ctrl.Result{}
		}
	}
	return true, ctrl.Result{RequeueAfter: 15 * time.Second}
}

func (r *BuildReconciler) createJob(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	plan buildPlan,
	detected framework.Framework,
	cache *kitchenv1alpha1.BuildCacheStatus,
	builds kitchenv1alpha1.BuildsSpec,
	appNS string,
	credentials registryCredentialsForPod,
	gitSecret string,
) error {
	// The ceiling twice, for the two things it decides: what the pod may
	// take, and — for a Node build, which sizes its heap from the machine and
	// not from the cgroup — how much of that the heap may be. The second is
	// not on the pod at all: it is a buildpack's input, and goes where the
	// rest of them go.
	heapMiB := buildHeapMiB(ctx, builds.Resources)
	template := dockerfilePod(project, build, plan, cache, credentials.Push, gitSecret, r.platformAttestation(ctx))
	if plan.Strategy == kitchenv1alpha1.BuildStrategyBuildpacks {
		template = buildpacksPod(project, build, plan, detected, cache, credentials, gitSecret)
	}
	// What a build may take, from the platform object rather than from
	// anything the commit or the project can say. It is applied here rather
	// than in either pod shape because it is the same decision for both.
	applyBuildResources(ctx, &template.Spec, builds.Resources)

	labels := map[string]string{
		labelProject:      project.Name,
		labelBuild:        build.Name,
		labelBuildNS:      build.Namespace,
		labelManagedByKey: labelManagedByValue,
	}
	// Which workload of the unit this is, on the Jobs that are not the web
	// process's. The log collector reads the build label to file a unit's
	// whole output under its build; this is what tells the four apart
	// afterwards, and what finds a unit's extra builds without finding the
	// one build every project has.
	if !plan.isWeb() {
		labels[labelWorkload] = plan.Workload
	}
	// The pod carries the same labels as the Job: they are what the log
	// collector reads to file the build's output under its build.
	template.Labels = labels

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: plan.Job, Namespace: appNS, Labels: labels},
		Spec: batchv1.JobSpec{
			// A rebuild is a new Build object, never a pod retry.
			BackoffLimit: ptr.To(int32(0)),
			// Keep the finished pod around long enough for the log
			// collector to catch up with its output — the build log only
			// exists on disk while the pod does — then let the cluster
			// reclaim it. The logs themselves live on in ClickHouse.
			TTLSecondsAfterFinished: ptr.To(int32(buildJobTTLSeconds)),
			// A build still going long past what this installation says a
			// build takes is not going to finish, and BackoffLimit 0 gives a
			// Job no other end: nothing retries, so nothing ever reaches a
			// limit. The deadline is the job-controller's own, which means a
			// build that hangs where the reconciler cannot see it — a pod the
			// scheduler never places, a builder waiting on a registry that
			// never answers — still ends in a Failed condition the Build can
			// read. Nil is the installation that has cleared it.
			ActiveDeadlineSeconds: buildDeadline(builds.TimeoutMinutes),
			Template:              template,
		},
	}
	if err := r.Create(ctx, job); err != nil {
		// A build now writes two objects rather than one, and the second
		// cannot be written until the first has a UID to be owned by. So a
		// Job that is already there is read back rather than refused: the
		// pass that failed between the two is retried and converges, instead
		// of failing on the Job for as long as the Job exists.
		if !apierrors.IsAlreadyExists(err) {
			return err
		}
		if err := r.Get(ctx, client.ObjectKeyFromObject(job), job); err != nil {
			return err
		}
	}
	if plan.Strategy != kitchenv1alpha1.BuildStrategyBuildpacks {
		return nil
	}
	return r.applyBuildPlatformEnv(ctx, job, detected, heapMiB, labels)
}

// applyBuildPlatformEnv writes the platform directory the build's buildpacks
// are configured out of: one ConfigMap key per variable, mounted at
// `<platform>/env` in the two phases that run buildpacks.
//
// It has to be a directory of files. The lifecycle rebuilds the environment
// it runs a buildpack in from a fixed include list and drops everything else
// it inherited, so a BP_* variable set on the phase container is read by the
// lifecycle binary and by nothing that the lifecycle runs — see
// buildpacksPlatformDir. This is the same thing `pack build --env` writes.
//
// It is written after the Job so that the Job can own it: the pod cannot
// start before the object it mounts exists, and this is the same pass that
// created the Job, so what that costs is a mount retry rather than a build.
// What it buys is that the build's TTL takes the ConfigMap with it.
func (r *BuildReconciler) applyBuildPlatformEnv(
	ctx context.Context,
	job *batchv1.Job,
	detected framework.Framework,
	heapMiB int64,
	labels map[string]string,
) error {
	files := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name:      buildPlatformEnvName(job.Name),
		Namespace: job.Namespace,
	}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, files, func() error {
		files.Labels = labels
		// Written whole: the object is the directory, and a variable that is
		// no longer set is a file that is no longer there.
		files.Data = buildPlatformEnv(detected, heapMiB)
		return controllerutil.SetControllerReference(job, files, r.Scheme)
	})
	return err
}

// dockerfilePod is a build that runs the repository's own Dockerfile through
// BuildKit: a checkout of the commit is the build's only input, and the image
// comes out the far end pushed.
//
// The commit is fetched by a clone init container and handed to BuildKit as a
// local directory, rather than by BuildKit itself from the git URL (#425).
// BuildKit needs a credential to fetch a private repository, and the only way
// to give it one is `--secret id=GIT_AUTH_TOKEN`, which is a *session* secret:
// addressed by id from inside the build, so any Dockerfile could read it back
// out with `RUN --mount=type=secret,id=GIT_AUTH_TOKEN`. That token is the
// Connection's, shared by every project pointed at it, and a Dockerfile is
// repository content nobody vouched for. Cloning first is the same shape the
// buildpacks strategy has always had: the token lives in a container that has
// exited before anything out of the repository runs, and the build sees a
// directory.
func dockerfilePod(
	project *kitchenv1alpha1.Project,
	build *kitchenv1alpha1.Build,
	plan buildPlan,
	cache *kitchenv1alpha1.BuildCacheStatus,
	credsSecret, gitSecret string,
	attest kitchenv1alpha1.BuildAttestationSpec,
) corev1.PodTemplateSpec {
	// The build root is the directory of the checkout BuildKit is given as
	// its context, which is what makes it the build's root directory rather
	// than a directory the build happens to pass through: the frontend sees
	// that subdirectory and nothing above it, so `filename` below is
	// resolved relative to it — the same relation the lifecycle gets from
	// `-app`, and the one detection checks against the provider's listing.
	//
	// A Dockerfile above the build root is therefore not addressable from
	// here, deliberately. Nothing above it is part of the build, which is
	// why a path that leaves it is refused where it is written rather than
	// resolved into a context that does not contain it.
	//
	// Which build root that is comes from the plan rather than from the
	// project: one commit can produce several images, each built from its own
	// directory with its own Dockerfile relative to that directory, and the
	// project's own root directory is one of them. Both are spelled by
	// internal/detect before they get here, so a workload's paths mean what a
	// project's paths mean.
	appDir := path.Join(buildContextSourceDir, plan.RootDirectory)
	dockerfile := path.Join(appDir, plan.DockerfilePath)

	output := "type=image,name=" + plan.Tag + ",push=true"
	attestations := []string{}
	if attest.Provenance {
		// mode=max records the base images it resolved and the parameters it
		// ran with, not just that it ran; version=v1 is SLSA 1.0, which
		// BuildKit can emit but does not default to. builder-id is the one
		// field BuildKit cannot fill in for itself — left unset it writes an
		// empty string, and provenance that does not say who produced it
		// answers the first question a verifier asks with nothing.
		attestations = append(attestations,
			"attest:provenance=mode=max,version=v1,builder-id="+BuilderID)
	}
	if attest.SBOM {
		attestations = append(attestations, "attest:sbom=generator="+sbomGenerator(attest))
	}

	args := []string{
		"build",
		"--frontend", "dockerfile.v0",
		// The two directories the client sends the daemon over its own
		// session: the context, and the one `filename` is resolved inside.
		// They are separate so that a Dockerfile in a subdirectory of the
		// build root is a directory of its own rather than a path with
		// slashes in it — the split `docker build -f` makes, and the reason
		// a `.dockerignore` beside the file is still found.
		"--local", "context=" + appDir,
		"--local", "dockerfile=" + path.Dir(dockerfile),
		"--opt", "filename=" + path.Base(dockerfile),
		// What the context is a checkout of. BuildKit reads this out of the
		// git source when it fetches one itself; a local context has no way
		// to know, and provenance that cannot name the commit answers the
		// first question a verifier asks with nothing.
		"--opt", "vcs:source=" + repoCloneURL(project),
		"--opt", "vcs:revision=" + build.Spec.Git.SHA,
	}
	// The stage of that file to ship, and the whole of what stops a
	// multi-stage build shipping whichever stage happens to be written last.
	// Empty is the last stage, which is what every build did before this
	// could be said, so the option is added only when there is one — a
	// `target=` with nothing after it is not the same request. It comes off
	// the plan for the reason the Dockerfile does: one commit builds several
	// files, and a stage is a fact about the file it is a stage of.
	if plan.DockerfileTarget != "" {
		args = append(args, "--opt", "target="+plan.DockerfileTarget)
	}
	for _, attestation := range attestations {
		args = append(args, "--opt", attestation)
	}
	if len(attestations) > 0 {
		// Attestations are pushed as extra manifests beside the image, under
		// an index — which the OCI media types describe and Docker's older
		// ones do not. It is set only when something is being attested, so a
		// build with the feature off pushes exactly what it pushed before.
		output += ",oci-mediatypes=true"
	}
	args = append(args,
		"--output", output,
		// BuildKit writes its result metadata (including the image digest)
		// to a scratch path it owns; buildkitEntrypoint copies it to the
		// termination log, which is where the reconciler reads it from the
		// pod status. See buildkitMetadataPath for why it cannot be written
		// there in the first place.
		"--metadata-file", buildkitMetadataPath,
		// One log line per step, no cursor tricks: the collector ships
		// these lines into ClickHouse, and the interactive renderer would
		// arrive there as a wall of escape codes.
		"--progress", "plain",
	)
	args = append(args, buildkitCacheArgs(cache)...)

	// The build is given no `--secret` of any kind, deliberately: a session
	// secret is exactly what a Dockerfile can mount by id, so a build pod
	// that holds one holds it on the repository's behalf.
	checkout := corev1.VolumeMount{Name: volumeBuildContext, MountPath: buildContextDir}
	clone := gitClone{
		SourceDir:  buildContextSourceDir,
		ScratchDir: buildContextDir,
		Mount:      checkout,
		Secret:     gitSecret,
		// BuildKit's own git context hands the frontend a checkout with no
		// `.git` in it unless BUILDKIT_CONTEXT_KEEP_GIT_DIR asks for one, so
		// neither does this: a `COPY . .` puts into the image what it put
		// into the image before.
		KeepGitDir: false,
		// The uid buildkitd runs as below. The client reads the context off
		// this volume as that user, and a checkout it cannot read is a build
		// with no context.
		User: ptr.To(int64(1000)),
	}.container(project, build)

	// The builder mounts the checkout read-only: it reads the context and
	// writes nothing back to it.
	checkoutRead := checkout
	checkoutRead.ReadOnly = true
	mounts := []corev1.VolumeMount{dockerConfigMount(), checkoutRead}
	volumes := []corev1.Volume{
		dockerConfigVolume(credsSecret),
		{Name: volumeBuildContext, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}
	if gitSecret != "" {
		volumes = append(volumes, gitCredentialVolume(gitSecret))
	}

	// The two relaxations below are what rootless BuildKit costs, and they
	// are not optional: buildkitd runs unprivileged here (see
	// --oci-worker-no-process-sandbox above), which means it has to create a
	// nested user namespace and mount its own overlayfs inside it. The
	// runtime's default seccomp profile blocks the first and the default
	// AppArmor profile blocks the second, so a builder admitted under either
	// fails at startup rather than building anything.
	//
	// Pod Security admits both at the privileged level alone, which is why
	// the namespace this lands in is labelled explicitly — see
	// appNamespaceLabels. On a baseline application namespace the Job is
	// created, no pod ever is, and the build never starts.
	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				"container.apparmor.security.beta.kubernetes.io/buildkit": "unconfined",
			},
		},
		Spec: corev1.PodSpec{
			RestartPolicy:  corev1.RestartPolicyNever,
			InitContainers: []corev1.Container{clone},
			Containers: []corev1.Container{{
				Name:  "buildkit",
				Image: BuildkitImage,
				// $0 names the shell's own argv[0] for any diagnostic it
				// prints; the build's arguments follow it as "$@".
				Command: []string{
					"sh", "-c",
					buildkitEntrypoint(buildkitMetadataPath, terminationLogPath),
					"buildctl-daemonless.sh",
				},
				Args: args,
				Env: []corev1.EnvVar{
					{Name: "BUILDKITD_FLAGS", Value: "--oci-worker-no-process-sandbox"},
					{Name: "DOCKER_CONFIG", Value: dockerConfigDir},
				},
				VolumeMounts: mounts,
				SecurityContext: &corev1.SecurityContext{
					RunAsUser:      ptr.To(int64(1000)),
					SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
				},
			}},
			Volumes: volumes,
		},
	}
}

// buildkitEntrypoint is the program the build container runs: the build
// itself, and then the copy of its metadata into the termination log — which
// needs no rename, because that file is already there and world-writable.
//
// It is a shell line rather than a second container because a pod has no
// "after" container: an init container runs before the build, a sidecar
// alongside it. Nothing from the request reaches the script — buildctl's
// arguments arrive as positional parameters and are forwarded as "$@", so no
// value is ever interpolated into shell source. That is the property
// keda.go gets by refusing a shell outright, which it has to because that job
// is bound to cluster-admin; a build pod is not.
//
// The copy is conditional on the build having succeeded. A failed build has
// no digest to report, and its termination message is what the failure is
// described with — see terminatedMessage.
func buildkitEntrypoint(metadataPath, terminationPath string) string {
	return `buildctl-daemonless.sh "$@"
code=$?
if [ "$code" -eq 0 ]; then
	cat ` + metadataPath + ` > ` + terminationPath + `
fi
exit "$code"
`
}

// repoCloneURL is where a build fetches the project's repository from.
//
// It carries no credential, deliberately: what a private repository needs is
// mounted into the pod instead — see resolveGitCredential — so the URL is the
// same one anybody would type, in the pod spec and in `git remote -v` alike.
//
// TODO: derive the host from the project's git Connection once git providers
// beyond GitHub are wired up.
func repoCloneURL(project *kitchenv1alpha1.Project) string {
	return fmt.Sprintf("https://github.com/%s.git", project.Spec.Source.GitSource().Repo)
}

// buildRootDir is the build root: the directory within the repository the
// build builds, empty when that is the repository itself. Every path the
// project declares is relative to it, and nothing above it is part of the
// build — see internal/detect, which is where that meaning is written down
// once for the two strategies, detection and the API's preflight alike.
func buildRootDir(project *kitchenv1alpha1.Project) string {
	return detect.NormalizeRoot(project.Spec.Build.RootDirectory)
}

// dockerConfigVolume is the credential a pod reads through DOCKER_CONFIG:
// the registry credentials a build pushes with, and the credential a scan or
// a gate pulls with. Both build strategies read them the same way — BuildKit
// and the CNB lifecycle alike take a docker config directory from that
// variable.
//
// An empty name is not a fault: a public image is pulled anonymously, which is
// what a vendored workload with no Connection wants (#307). It mounts an empty
// directory rather than naming a Secret that does not exist, because the two
// are the same thing to whatever reads the config and only one of them lets
// the pod start.
func dockerConfigVolume(credsSecret string) corev1.Volume {
	return namedDockerConfigVolume(volumeDockerConfig, credsSecret)
}

func dockerConfigMount() corev1.VolumeMount {
	return corev1.VolumeMount{Name: volumeDockerConfig, MountPath: dockerConfigDir, ReadOnly: true}
}

// readDockerConfigVolume and readDockerConfigMount are the same thing for the
// containers that only read: a second volume, so that a container running
// code the platform did not write mounts the credential that cannot push and
// never sees the one that can (#424). It lands on the same path, so
// DOCKER_CONFIG is the one value everywhere and no builder is configured
// differently for it.
func readDockerConfigVolume(credsSecret string) corev1.Volume {
	return namedDockerConfigVolume(volumeDockerConfigRead, credsSecret)
}

func readDockerConfigMount() corev1.VolumeMount {
	return corev1.VolumeMount{Name: volumeDockerConfigRead, MountPath: dockerConfigDir, ReadOnly: true}
}

func namedDockerConfigVolume(name, credsSecret string) corev1.Volume {
	if credsSecret == "" {
		return corev1.Volume{
			Name:         name,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		}
	}
	return corev1.Volume{
		Name: name,
		VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: credsSecret,
			Items: []corev1.KeyToPath{{
				Key:  corev1.DockerConfigJsonKey,
				Path: "config.json",
			}},
		}},
	}
}

// gitCredentialVolume mounts the token a build clones a private repository
// with. One key, projected to one file, because that is all the one container
// that reads it needs: the clone's askpass helper, in either strategy's pod.
func gitCredentialVolume(gitSecret string) corev1.Volume {
	return corev1.Volume{
		Name: volumeGitCredential,
		VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: gitSecret,
			Items:      []corev1.KeyToPath{{Key: gitCredentialsTokenKey, Path: "token"}},
		}},
	}
}

func gitCredentialMount() corev1.VolumeMount {
	return corev1.VolumeMount{Name: volumeGitCredential, MountPath: gitCredentialDir, ReadOnly: true}
}

// succeed records the digest, creates the Release, and promotes it when the
// build is for the production branch.
func (r *BuildReconciler) succeed(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	job *batchv1.Job,
	target buildTarget,
	// outcomes is every image this commit produced, the project's own
	// first. A unit only reaches here once all of them pushed.
	outcomes []planOutcome,
) (ctrl.Result, error) {
	image, digestFound := r.imageWithDigest(ctx, target.Namespace, build.Name, target.Tag)

	// The Job's times are stamped before anything is attested or recorded, so
	// that the evidence carries the build's own start and finish rather than
	// "roughly now".
	if job.Status.CompletionTime != nil {
		build.Status.CompletedAt = job.Status.CompletionTime
	} else {
		build.Status.CompletedAt = ptr.To(metav1.Now())
	}

	// What each workload of the unit was built to, read out of its own Job's
	// pod. It is resolved here, before anything is attested, because the two
	// steps below correct it: the digest an image *is* is only settled by
	// harvesting its evidence.
	workloadImages := r.workloadImages(ctx, target.Namespace, outcomes)
	build.Status.Workloads = workloadStatuses(outcomes, imagesByName(workloadImages))

	// A unit may mix the two freely: an upstream image as one workload and a
	// sidecar built from this repository as another (#307). Nothing built
	// them, so they have no Job and no outcome — they are resolved here and
	// frozen onto the same Release, which is what makes the unit deploy,
	// preview and roll back as one.
	vendored, vendoredRows, err := r.vendoredWorkloads(ctx, build, project, target.Namespace)
	if err != nil {
		return r.fail(ctx, build, project, reasonImageUnresolved, err.Error())
	}

	// Attesting comes before the Release exists, because it is what decides
	// which digest each artifact *is*. A builder asked for provenance or an
	// SBOM pushes an index and reports that; the evidence inside it is about
	// the image manifest, so the image manifest is the artifact, and a
	// Release created from the reported digest would deploy something no
	// evidence describes.
	//
	// It runs once per image the commit produced — the project's own, then
	// every workload that declared a build of its own. A Release deploys all
	// of them, so evidence about one of them alone would be a compliance
	// surface reporting success over images nothing looked at (#300).
	build.Status.Artifact = r.attestBuild(ctx, build, project, target,
		artifactSubject{Strategy: target.Strategy, Image: image})
	if artifact := build.Status.Artifact; artifact != nil && artifact.Repository != "" && artifact.Digest != "" {
		image = attestation.ArtifactRef(artifact.Repository, artifact.Digest)
	}
	workloadImages = r.attestWorkloads(ctx, build, project, target, outcomes, workloadImages)
	// Appended after attestation rather than through it: nothing here built
	// these, so the platform has no build record to make about them. Their
	// evidence is a different set of claims — what the vendor published, what
	// the platform observed, and the adoption itself — and it was assembled
	// by `vendoredWorkloads` above, in vendored_attest.go (#309).
	workloadImages = append(workloadImages, vendored...)
	build.Status.Workloads = append(build.Status.Workloads, vendoredRows...)

	if err := r.Audit.Record(ctx, audit.Transition{
		Object:      build,
		Kind:        audit.KindBuild,
		Controller:  actorBuildController,
		Correlation: correlationFor(build),
		From:        string(build.Status.Phase),
		To:          string(kitchenv1alpha1.BuildSucceeded),
		Project:     project.Name,
		Reason:      "the build job completed and pushed an image",
		Details: map[string]any{
			"commit":      build.Spec.Git.SHA,
			"image":       image,
			"digestKnown": digestFound,
		},
	}); err != nil {
		return ctrl.Result{}, err
	}

	// The project's settings, with the commit's own kitchen.json applied over
	// them. It is refused rather than merged where the two cannot both be
	// true — a file that names a variable the project binds to a credential —
	// and that refusal fails the build here, after the image was pushed,
	// because the conflict is between a file read before the build and a
	// project that could have been edited during it.
	snapshot, err := ConfigSnapshotFor(project, build)
	if err != nil {
		return r.fail(ctx, build, project, reasonConfigInvalid, err.Error())
	}

	// A posture that cannot be honoured against the images this unit actually
	// runs is refused here, at the one moment the platform holds both halves:
	// the images, resolved to digests and with their own `USER` read off
	// their configs, and the settings the Release is about to freeze (#393).
	// The question is asked per workload, against the posture that workload
	// runs under — the unit's with its own merged over it (#399) — because
	// the four images of one unit no longer share one.
	//
	// It is refused *now* rather than at the pod, because the pod's refusal is
	// invisible — a container status the kubelet writes and nothing else
	// carries — and because a Release nothing can deploy is not a release. It
	// is not refused at the API, either: `runAsNonRoot` without `runAsUser` is
	// exactly right for an image whose USER is a uid, and a 400 for that
	// project would refuse a request that would have worked.
	if unverifiable := unverifiableImages(snapshot, build.Artifacts()); len(unverifiable) > 0 {
		return r.fail(ctx, build, project, reasonImageUserUnverifiable,
			unverifiableImagesMessage(unverifiable))
	}

	// And an image that would start nothing, refused at the same seam for the
	// same reason (#440): a buildpacks image whose lifecycle declared no
	// process type, deployed by a workload that supplies no command, is a
	// container that exits saying "when there is no default process a command
	// is required" and goes on doing it. The Build says so once instead.
	if startless := r.startlessWorkloads(ctx, build, target, snapshot); len(startless) > 0 {
		return r.fail(ctx, build, project, reasonNoDefaultProcessType,
			startlessWorkloadsMessage(startless))
	}

	// The workload images resolved and attested above are frozen onto the
	// Release beside the snapshot, because the two answer different halves of
	// one question: the snapshot says what each workload *is*, and they say
	// what it *was built to* — and a rollback is only a rollback if it
	// restores both.
	release := &kitchenv1alpha1.Release{
		ObjectMeta: metav1.ObjectMeta{
			Name:      releaseName(project.Name, build.Spec.Git.SHA),
			Namespace: build.Namespace,
			Labels:    map[string]string{labelProject: project.Name, labelManagedByKey: labelManagedByValue},
		},
		Spec: kitchenv1alpha1.ReleaseSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: project.Name},
			BuildRef:   kitchenv1alpha1.LocalObjectReference{Name: build.Name},
			Image:      image,
			// What built that image, read off the Build that recorded it when
			// it created the Job. It is frozen here because it is how the
			// workloads running this image are *started* — a buildpacks image
			// through its own launcher, a Dockerfile image by replacing its
			// entrypoint — and a rollback has to restore that too (#440).
			Strategy:       build.Status.Strategy,
			Workloads:      workloadImages,
			ConfigSnapshot: snapshot,
		},
	}
	// A commit built before already has a Release, and it is immutable. This
	// build reuses it when it freezes this very content — the same images and
	// the same settings — and cuts one of its own beside it otherwise, so a
	// rebuild always deploys the commit as built now, with today's settings
	// (#660).
	created := audit.Transition{
		Kind:        audit.KindRelease,
		Operation:   clickhouse.AuditCreate,
		Controller:  actorBuildController,
		Correlation: correlationFor(build),
		To:          image,
		Project:     project.Name,
		Reason:      fmt.Sprintf("build %s produced a release", build.Name),
		Details: map[string]any{
			"build":  build.Name,
			"commit": build.Spec.Git.SHA,
			"image":  image,
		},
	}
	if _, err := r.cutRelease(ctx, release, project.Name, build.Spec.Git.SHA, created,
		func(transition audit.Transition) error { return r.Audit.Record(ctx, transition) }); err != nil {
		return ctrl.Result{}, err
	}
	build.Status.Release = release.Name

	switch pullRequest := build.PullRequestNumber(); {
	case pullRequest != nil:
		// Previews are never routed through a Promotion: the preview *is* the
		// review vehicle — it exists so the change can be looked at before
		// anything judges it — and gating its deployment on evidence would
		// gate producing the evidence.
		if err := r.routePreview(ctx, build, project, *pullRequest, release.Name); err != nil {
			return ctrl.Result{}, err
		}
	case build.Spec.Git.Branch == project.Spec.Source.GitSource().ProductionBranch:
		// The build's target is stage one of the project's pipeline when it
		// has one, and the production target when it does not (with no stages
		// the entry point and the production target are the same environment)
		// — and the release reaches it directly or through a Promotion,
		// depending on whether the target sets a bar.
		envName := ProductionTargetEnvironmentName(project)
		if stages := project.Spec.Promotion; stages != nil && len(stages.Stages) > 0 {
			envName = stages.Stages[0].Environment
		}
		if err := r.promoteOrFlip(ctx, build.Namespace, project, envName, release.Name, build); err != nil {
			return ctrl.Result{}, err
		}
	default:
		// A commit on neither the production branch nor any request the
		// platform has heard of. The release is real and can be deployed by
		// hand; nothing is going to deploy it on its own, and saying so is the
		// difference between that and a preview that failed to appear.
		logf.FromContext(ctx).Info("release is attached to no environment",
			"build", build.Name, "release", release.Name, "branch", build.Spec.Git.Branch)
	}

	build.Status.Phase = kitchenv1alpha1.BuildSucceeded
	build.Status.Image = image
	// Whatever this build looked like on the way here, it produced a pod and
	// an image. A Stalled condition left behind on it is a fault report on a
	// build that worked (#442).
	clearStall(build)
	reason, msg := "BuildSucceeded", fmt.Sprintf("image %s pushed", image)
	if !digestFound {
		reason, msg = "ImageDigestUnavailable", "build succeeded but the image digest could not be read; recorded the tag reference"
	}
	meta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{
		Type: condReady, Status: metav1.ConditionTrue, Reason: reason,
		Message: msg, ObservedGeneration: build.Generation,
	})
	r.Activity.Record(ctx, clickhouse.Event{
		Type:    clickhouse.EventBuildSucceeded,
		Project: project.Name,
		Build:   build.Name,
		Release: release.Name,
		Message: fmt.Sprintf("build %s succeeded", build.Name),
		Value:   buildDurationSeconds(build),
	})
	r.git().reportBuild(ctx, project, build, gitprovider.CommitSuccess, succeededDescription(build))
	return ctrl.Result{}, r.Status().Update(ctx, build)
}

// workloadImages is the digest reference each workload of the unit was built
// to, in plan order and with the web process left out — its image is the
// Release's own.
//
// A workload whose digest could not be read records the tag it was pushed
// under, which is the same degradation the project's own image already takes:
// an image that exists and cannot be named by content is still an image, and
// recording nothing would leave the workload running the Release's image
// instead of its own — which is the one outcome that would be silently wrong.
func (r *BuildReconciler) workloadImages(
	ctx context.Context,
	appNS string,
	outcomes []planOutcome,
) []kitchenv1alpha1.WorkloadImage {
	images := make([]kitchenv1alpha1.WorkloadImage, 0, len(outcomes))
	for _, outcome := range outcomes {
		if outcome.Plan.isWeb() {
			continue
		}
		image, _ := r.imageWithDigest(ctx, appNS, outcome.Plan.Job, outcome.Plan.Tag)
		images = append(images, kitchenv1alpha1.WorkloadImage{
			Name:  outcome.Plan.Workload,
			Image: image,
			// What built it, frozen beside it: the two are facts about one
			// artifact, and a workload started as though its image were
			// built the other way does not start at all (#440).
			Strategy: outcome.Plan.Strategy,
		})
	}
	return images
}

// attestWorkloads attaches evidence to every image of the unit besides the
// project's own, and answers the image set with each digest as the evidence
// calls it.
//
// It is the same act as attesting the web process's image, performed once per
// workload, and the correction it makes is the same one: a builder asked for
// provenance or an SBOM pushes an index and reports that, so the digest the
// artifact *is* is only known once the evidence has been harvested. Doing it
// here rather than in `workloadImages` is what keeps the Release's frozen set
// and the evidence describing the same images — a Release built from the
// reported digests would deploy images no attestation is about.
//
// Nothing here can fail the build. An artifact that could not be attested is
// recorded as one, on its own row, and the consequence lands where it belongs:
// on a policy that requires evidence, over a Release the platform will now say
// is not fully attested.
func (r *BuildReconciler) attestWorkloads(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	target buildTarget,
	outcomes []planOutcome,
	images []kitchenv1alpha1.WorkloadImage,
) []kitchenv1alpha1.WorkloadImage {
	strategies := make(map[string]kitchenv1alpha1.BuildStrategy, len(outcomes))
	for _, outcome := range outcomes {
		if !outcome.Plan.isWeb() {
			strategies[outcome.Plan.Workload] = outcome.Plan.Strategy
		}
	}
	corrected := make(map[string]string, len(images))
	for index := range build.Status.Workloads {
		workload := &build.Status.Workloads[index]
		if workload.Image == "" {
			// Nothing pushed: a workload still running, one that failed, or
			// one whose digest could not be read. There is no artifact for
			// evidence to be attached to, and the Build's own rows say which
			// of the three it is.
			continue
		}
		workload.Artifact = r.attestBuild(ctx, build, project, target, artifactSubject{
			Workload: workload.Name,
			Strategy: strategies[workload.Name],
			Image:    workload.Image,
		})
		if artifact := workload.Artifact; artifact.Repository != "" && artifact.Digest != "" {
			workload.Image = attestation.ArtifactRef(artifact.Repository, artifact.Digest)
			corrected[workload.Name] = workload.Image
		}
	}
	for index := range images {
		if image, ok := corrected[images[index].Name]; ok {
			images[index].Image = image
		}
	}
	return images
}

// imagesByName indexes what workloadImages resolved, for the status rows.
func imagesByName(images []kitchenv1alpha1.WorkloadImage) map[string]string {
	byName := make(map[string]string, len(images))
	for _, image := range images {
		byName[image.Name] = image.Image
	}
	return byName
}

// runtimeFor is the runtime the Release freezes: the project's own, with the
// two things a project may leave to the platform filled in.
//
// A project that names no port takes the detected framework's, because that
// is the number the framework's own tooling uses and the one an application
// that ignores $PORT will be listening on. A project that names no command
// takes the detected framework's for the same reason and with the same
// precedence: it is how that framework's own documentation starts what it
// built, and on the buildpacks path it is often the only thing that can start
// it at all — the lifecycle exports `processes: []` for every framework whose
// server does not exist until after the build (#440, #468).
//
// Both are resolved here, once, into the snapshot — so a release keeps what
// it was built with even if the same project detects differently later, and
// so what the platform decided is visible rather than implied. Anything the
// project or the commit's own kitchen.json declares wins: this fills blanks
// and overrules nothing.
func runtimeFor(project *kitchenv1alpha1.Project, build *kitchenv1alpha1.Build) kitchenv1alpha1.RuntimeSpec {
	runtimeSpec := project.Spec.Runtime
	detected, ok := framework.ByName(build.Status.DetectedFramework)
	if !ok {
		return runtimeSpec
	}
	if runtimeSpec.Port == 0 {
		runtimeSpec.Port = detected.Port
	}
	if len(runtimeSpec.Command) == 0 {
		// Cloned rather than shared: the catalogue hands out one slice per
		// framework, and a Release that took it would be holding the
		// platform's own table.
		runtimeSpec.Command = slices.Clone(detected.Command)
	}
	return runtimeSpec
}

// routePreview puts a build's release on its pull request's preview
// environment, and records on the build that it did.
//
// The record is the whole reason this is one function rather than four lines
// in succeed(): a request opened after its branch was pushed is heard about
// late, so the routing has to be attemptable again afterwards, and something
// has to be able to answer "has this build's release already been routed?"
// without asking the world. Asking the world gets it wrong — a preview torn
// down when its request closed is indistinguishable from one that was never
// made, and re-creating that is a closed request's preview coming back to
// life hours later.
//
// The caller persists the status: succeed() writes it with the rest of the
// build's outcome, and adoptLatePreview writes it on its own.
func (r *BuildReconciler) routePreview(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	pullRequest int32,
	releaseName string,
) error {
	if !previewsEnabled(project) {
		return nil
	}
	// A pull request from a fork is published only where the project has said
	// forks may be (#422). It is asked before the ceiling and before the
	// environment is looked up, so that a preview which already exists for a
	// fork — one created before this gate did — gets no further deploys either:
	// the upgrade does not tear it down, and it stops moving.
	if !r.forkPreviewAllowed(ctx, build, project, pullRequest) {
		return nil
	}
	envName := PreviewEnvironmentName(project.Name, pullRequest)
	allowed, err := r.previewAllowed(ctx, build, project, envName, pullRequest)
	if err != nil || !allowed {
		return err
	}
	preview := &kitchenv1alpha1.PreviewInfo{
		PullRequest: pullRequest,
		Branch:      build.Spec.Git.Branch,
		ForkRepo:    build.Spec.Git.ForkRepo,
	}
	if err := r.ensureEnvironment(ctx, build.Namespace, project, envName,
		kitchenv1alpha1.EnvironmentPreview, preview, releaseName, build); err != nil {
		return err
	}
	build.Status.Preview = envName
	// The request had been refused and now has its preview: take it off the
	// project's refusal list, so the list is what is still waiting rather
	// than what ever waited.
	return r.clearPreviewRefusal(ctx, project, pullRequest)
}

// previewAllowed is the preview ceiling applied to one pull request (#294):
// false means the platform is deliberately not creating this preview and has
// said so on the request.
//
// A preview that already exists is never refused. The ceiling bounds how many
// previews a project may have, not how many times each may be deployed to —
// refusing a push to a preview that is already running would leave a stale
// environment serving a commit nobody can update, which is worse than the
// resource it is holding.
func (r *BuildReconciler) previewAllowed(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	envName string,
	pullRequest int32,
) (bool, error) {
	existing := &kitchenv1alpha1.Environment{}
	err := r.Get(ctx, types.NamespacedName{Namespace: build.Namespace, Name: envName}, existing)
	if err == nil {
		return true, nil
	}
	if !apierrors.IsNotFound(err) {
		return false, err
	}

	capacity, err := previewCapacityOf(ctx, r.Client, project, platformPreviewMax(ctx, r.Client))
	if err != nil {
		return false, err
	}
	if !capacity.Reached() {
		return true, nil
	}

	refusal := previewRefusalMessage(project, capacity)
	logf.FromContext(ctx).Info("refused a preview environment at the project's ceiling",
		"project", project.Name, "pullRequest", pullRequest,
		"live", capacity.Live, "max", capacity.Max)
	r.git().reportPreviewRefused(ctx, project, build, pullRequest, envName, refusal)
	r.Activity.Record(ctx, clickhouse.Event{
		Type:    clickhouse.EventPreviewRefused,
		Project: project.Name,
		Build:   build.Name,
		Message: refusal,
	})
	return false, r.recordPreviewRefusal(ctx, project, capacity, pullRequest, build.Spec.Git.SHA)
}

// adoptLatePreview gives a finished build the preview environment it would
// have got had the platform known about the pull request in time.
//
// A branch is normally pushed before a request is opened for it — sometimes
// days before — and every provider delivers the push first. The push creates
// the Build, and the request event that follows finds the name taken. Before
// this existed it was discarded as a redelivery, and since a Build's spec is
// immutable and a terminal Build never re-enters succeed(), the request was
// never heard of again: the branch built, produced a release, and no preview
// ever appeared. The receiver now annotates the existing Build instead, and
// this is the other half — the case where the build had already finished by
// the time the annotation arrived.
//
// It insists the association came from the annotation, which is what keeps it
// to exactly the builds this repairs. A build whose *spec* names a request was
// routed by succeed() with everything it needed to know; re-routing it here
// would recreate previews for every request an installation has ever closed
// the first time it upgrades.
func (r *BuildReconciler) adoptLatePreview(ctx context.Context, build *kitchenv1alpha1.Build) error {
	if build.Status.Phase != kitchenv1alpha1.BuildSucceeded || build.Status.Preview != "" {
		return nil
	}
	if build.Spec.Git.PullRequest != nil {
		return nil
	}
	pullRequest := build.PullRequestNumber()
	if pullRequest == nil {
		return nil
	}

	project := &kitchenv1alpha1.Project{}
	if err := r.Get(ctx, types.NamespacedName{
		Namespace: build.Namespace, Name: build.Spec.ProjectRef.Name,
	}, project); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !previewsEnabled(project) {
		return nil
	}
	// The release is the one succeed() routed this build's images as, which
	// it recorded — a rebuild of a commit is not always its commit's Release
	// (#660). A build that succeeded before that was recorded had the
	// commit's. A build whose release somebody deleted has nothing left to
	// deploy and is left alone.
	release := &kitchenv1alpha1.Release{}
	name := build.Status.Release
	if name == "" {
		name = releaseName(project.Name, build.Spec.Git.SHA)
	}
	if err := r.Get(ctx, types.NamespacedName{Namespace: build.Namespace, Name: name}, release); err != nil {
		return client.IgnoreNotFound(err)
	}
	if err := r.routePreview(ctx, build, project, *pullRequest, release.Name); err != nil {
		return err
	}
	logf.FromContext(ctx).Info("routed a finished build to the preview of a pull request it was told about late",
		"build", build.Name, "release", release.Name,
		"pullRequest", *pullRequest, "environment", build.Status.Preview)
	return r.Status().Update(ctx, build)
}

// promoteOrFlip routes a production-branch build's release to its target
// environment through the right door.
//
// An environment that declares no requirements takes the release exactly the
// way it always has: ensureEnvironment flips spec.releaseRef directly — zero
// behaviour change for every installation that never set a bar. An
// environment that *does* declare requirements is never written to from here:
// a Promotion is created instead, and the promotion reconciler applies it if
// and only if the policy allows. A target that does not exist yet is created
// by ensureEnvironment — an environment must exist to be promoted into, and a
// fresh one declares no requirements, so the fast path is also the right one.
// It is created as whatever the pipeline says it is: a rung before the last
// one is a `stage`, which publishes under its own name rather than under the
// project's (#490).
func (r *BuildReconciler) promoteOrFlip(
	ctx context.Context,
	namespace string,
	project *kitchenv1alpha1.Project,
	envName, releaseName string,
	build *kitchenv1alpha1.Build,
) error {
	env := &kitchenv1alpha1.Environment{}
	err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: envName}, env)
	if apierrors.IsNotFound(err) {
		return r.ensureEnvironment(ctx, namespace, project, envName,
			EnvironmentTypeFor(project, envName), nil, releaseName, build)
	}
	if err != nil {
		return err
	}
	// A stage naming another project's environment is a misconfiguration the
	// admission layer cannot catch (cross-object CEL does not exist); refuse
	// it here rather than deploying into a stranger's environment.
	if env.Spec.ProjectRef.Name != project.Name {
		return fmt.Errorf("environment %s belongs to project %s, not %s: fix spec.promotion.stages",
			envName, env.Spec.ProjectRef.Name, project.Name)
	}
	if env.Spec.Requirements == nil {
		// The hard check behind issue #137: the fast path refuses to land a
		// classified project's release on an environment rated below it.
		// Auto-created environments inherit the project's class and never
		// trip this; only one somebody narrowed does — which is the point.
		if refusal := DataClassRefusal(project, env); refusal != "" {
			return r.refuseFlipOnDataClass(ctx, build, project, env, releaseName, refusal)
		}
		return r.ensureEnvironment(ctx, namespace, project, envName,
			EnvironmentTypeFor(project, envName), nil, releaseName, build)
	}
	return createAutomaticPromotion(ctx, r.Client, r.Audit, actorBuildController,
		correlationFor(build), namespace, project, envName, releaseName,
		audit.ControllerActor(actorBuildController),
		fmt.Sprintf("build %s succeeded", build.Name))
}

// condPromoted is the Build condition that says what happened to a
// successful build's release after the build itself: absent for a build
// nothing promotes (a preview, a side branch), and False with the refusal
// when the fast path would not land the release. The build itself still
// succeeds — the artifact exists and is evidenced — so the refusal cannot
// live on the Ready condition.
const condPromoted = "Promoted"

// refuseFlipOnDataClass is the fast path saying no, loudly and terminally:
// the audit record first (fail-closed — a refusal the log cannot record is a
// requeue), then the refusal on the Build's Promoted condition, naming both
// classes and the fix. It returns nil error on the recorded refusal because
// the mismatch is a configuration to correct, not a fault to requeue against;
// the next production build meets the corrected classes.
func (r *BuildReconciler) refuseFlipOnDataClass(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	env *kitchenv1alpha1.Environment,
	releaseName, refusal string,
) error {
	if err := r.Audit.Record(ctx, dataClassFlipRefusalTransition(build, project, env, releaseName, refusal)); err != nil {
		return err
	}
	meta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{
		Type: condPromoted, Status: metav1.ConditionFalse, Reason: "DataClassExceedsEnvironment",
		Message: refusal, ObservedGeneration: build.Generation,
	})
	logf.FromContext(ctx).Info("a release was refused its environment over data classification",
		"build", build.Name, "environment", env.Name, "release", releaseName,
		"projectDataClass", string(project.Spec.DataClass), "environmentDataClass", string(env.Spec.DataClass))
	return nil
}

// dataClassFlipRefusalTransition is the refusal's audit record, built apart
// from the recording so a test can hold it up to the light without a store.
func dataClassFlipRefusalTransition(
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	env *kitchenv1alpha1.Environment,
	releaseName, refusal string,
) audit.Transition {
	return audit.Transition{
		Object:      env,
		Kind:        audit.KindEnvironment,
		Controller:  actorBuildController,
		Correlation: correlationFor(build),
		Project:     project.Name,
		Reason:      fmt.Sprintf("release %s was not promoted to %s: %s", releaseName, env.Name, refusal),
		Details: map[string]any{
			"release":              releaseName,
			"build":                build.Name,
			"projectDataClass":     string(project.Spec.DataClass),
			"environmentDataClass": string(env.Spec.DataClass),
		},
	}
}

// ensureEnvironment points the named Environment at the Release, creating it
// on the first build for its target (the first production build, or a
// pull request's first preview build).
func (r *BuildReconciler) ensureEnvironment(
	ctx context.Context,
	namespace string,
	project *kitchenv1alpha1.Project,
	envName string,
	envType kitchenv1alpha1.EnvironmentType,
	preview *kitchenv1alpha1.PreviewInfo,
	releaseName string,
	build *kitchenv1alpha1.Build,
) error {
	buildName := build.Name
	env := &kitchenv1alpha1.Environment{}
	err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: envName}, env)
	if apierrors.IsNotFound(err) {
		env = &kitchenv1alpha1.Environment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      envName,
				Namespace: namespace,
				Labels:    map[string]string{labelProject: project.Name, labelManagedByKey: labelManagedByValue},
			},
			Spec: kitchenv1alpha1.EnvironmentSpec{
				ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: project.Name},
				PolicyEnvironmentRef: &kitchenv1alpha1.LocalObjectReference{
					Name: DefaultPlatformEnvironmentName(envType),
				},
				Type: envType,
				// Issue #137's inheritance: an environment the platform
				// creates takes the project's class at creation, so a
				// classified project's own environments can hold its data by
				// construction. Owners may narrow it later; existing
				// environments are never touched.
				DataClass:  project.Spec.DataClass,
				Preview:    preview,
				ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: releaseName},
			},
		}
		if policyEnv, err := PolicyEnvironmentFor(ctx, r.Client, namespace, env); err != nil {
			return err
		} else if policyEnv != nil {
			ApplyPolicyEnvironment(env, policyEnv)
		}
		details := map[string]any{"type": string(envType), "release": releaseName, "build": buildName}
		if project.Spec.DataClass.Classified() {
			details["dataClass"] = string(project.Spec.DataClass)
		}
		if err := r.Audit.Record(ctx, audit.Transition{
			Object:      env,
			Kind:        audit.KindEnvironment,
			Operation:   clickhouse.AuditCreate,
			Controller:  actorBuildController,
			Correlation: correlationFor(build),
			To:          releaseName,
			Project:     project.Name,
			Reason:      fmt.Sprintf("build %s created environment %s", buildName, envName),
			Details:     details,
		}); err != nil {
			return err
		}
		if err := r.Create(ctx, env); err != nil {
			return err
		}
		if envType == kitchenv1alpha1.EnvironmentPreview && preview != nil {
			r.Activity.Record(ctx, clickhouse.Event{
				Type:        clickhouse.EventPreviewCreated,
				Project:     project.Name,
				Environment: envName,
				Release:     releaseName,
				Message:     fmt.Sprintf("preview for PR #%d created", preview.PullRequest),
			})
		} else {
			r.Activity.Record(ctx, clickhouse.Event{
				Type:        clickhouse.EventReleasePromoted,
				Project:     project.Name,
				Environment: envName,
				Release:     releaseName,
				Message:     fmt.Sprintf("release %s went live on %s", releaseName, envName),
			})
		}
		return nil
	}
	if err != nil {
		return err
	}
	// A new commit routed to a paused preview resumes it (#656): somebody is
	// pushing to the pull request again, which is exactly the thing whose
	// absence paused it. The same holds for a rebuild of the very commit it
	// was paused on — what resuming a preview whose Release retention took
	// asks for — which resolves to the Release name it already holds when it
	// froze the same images and settings, and to a Release of its own beside
	// it when it did not (#660).
	paused := env.Spec.Paused
	if env.Spec.ReleaseRef.Name == releaseName {
		if paused == nil {
			return nil
		}
		return r.resumeRoutedPreview(ctx, env, project, build)
	}
	outgoing := env.Spec.ReleaseRef.Name
	if paused != nil {
		if err := r.Audit.Record(ctx, previewResumedByBuild(env, paused, build)); err != nil {
			return err
		}
		if err := MarkResumed(ctx, r.Client, env, time.Now()); err != nil {
			return err
		}
	}
	if err := r.Audit.Record(ctx, audit.Transition{
		Object:      env,
		Kind:        audit.KindEnvironment,
		Controller:  actorBuildController,
		Correlation: correlationFor(build),
		From:        outgoing,
		To:          releaseName,
		Project:     project.Name,
		Reason:      fmt.Sprintf("build %s promoted release %s to %s", buildName, releaseName, envName),
		Details:     map[string]any{"release": releaseName, "previousRelease": outgoing, "build": buildName},
	}); err != nil {
		return err
	}
	env.Spec.ReleaseRef = kitchenv1alpha1.ReleaseReference{Name: releaseName}
	env.Spec.Paused = nil
	if err := r.Update(ctx, env); err != nil {
		return err
	}
	if paused != nil {
		what := "deployed a new commit to it"
		if r.releaseOfCommit(ctx, namespace, outgoing, build.Spec.Git.SHA) {
			what = "rebuilt the commit it was running"
		}
		r.Activity.Record(ctx, PreviewResumedEvent(env, "",
			fmt.Sprintf("%s resumed: build %s %s", envName, buildName, what)))
	}
	r.Activity.Record(ctx, clickhouse.Event{
		Type:        clickhouse.EventReleasePromoted,
		Project:     project.Name,
		Environment: envName,
		Release:     releaseName,
		Message:     fmt.Sprintf("release %s promoted to %s", releaseName, envName),
	})
	if env.RecordReleaseMove(outgoing, kitchenv1alpha1.ReleaseMovePromoted, buildName) {
		return r.Status().Update(ctx, env)
	}
	return nil
}

// releaseOfCommit is whether a Release was cut from a build of this commit,
// read off the build it names. It only chooses the words of an activity
// event, so anything it cannot read answers false.
func (r *BuildReconciler) releaseOfCommit(ctx context.Context, namespace, name, sha string) bool {
	release := &kitchenv1alpha1.Release{}
	if name == "" || r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, release) != nil {
		return false
	}
	built := &kitchenv1alpha1.Build{}
	if r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: release.Spec.BuildRef.Name}, built) != nil {
		return false
	}
	return built.Spec.Git.SHA != "" && built.Spec.Git.SHA == sha
}

// resumeRoutedPreview takes the pause off a preview whose build produced the
// Release it already names: a rebuild of the commit it was paused on, which is
// what resuming one whose Release was pruned asks for (#656).
func (r *BuildReconciler) resumeRoutedPreview(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	project *kitchenv1alpha1.Project,
	build *kitchenv1alpha1.Build,
) error {
	paused := env.Spec.Paused
	if err := r.Audit.Record(ctx, previewResumedByBuild(env, paused, build)); err != nil {
		return err
	}
	if err := MarkResumed(ctx, r.Client, env, time.Now()); err != nil {
		return err
	}
	env.Spec.Paused = nil
	if err := r.Update(ctx, env); err != nil {
		return err
	}
	logf.FromContext(ctx).Info("a build resumed a paused preview",
		"environment", env.Name, "project", project.Name, "build", build.Name)
	r.Activity.Record(ctx, PreviewResumedEvent(env, "",
		fmt.Sprintf("%s resumed: build %s deployed its commit again", env.Name, build.Name)))
	return nil
}

// previewResumedByBuild is the audit record of a build bringing a paused
// preview back.
func previewResumedByBuild(
	env *kitchenv1alpha1.Environment,
	paused *kitchenv1alpha1.EnvironmentPause,
	build *kitchenv1alpha1.Build,
) audit.Transition {
	transition := ResumedTransition(env, paused,
		fmt.Sprintf("preview %s was resumed: build %s routed a release to it", env.Name, build.Name))
	transition.Controller = actorBuildController
	transition.Correlation = correlationFor(build)
	transition.Details["build"] = build.Name
	return transition
}

// previewsEnabled reports whether the project wants preview environments.
// The API server defaults spec.previews.enabled to true, and an unset field
// reads the same way.
func previewsEnabled(project *kitchenv1alpha1.Project) bool {
	// A project with no repository has no pull requests, so it has nothing to
	// preview whatever the setting says (#307). The Project's own `Previews`
	// condition is where that is said in words; this is where it is true.
	return project.Spec.Source.HasRepository() && project.Spec.Previews.IsEnabled()
}

// imageWithDigest reads the builder's own account of what it pushed from the
// build pod's termination message, and returns the digest-qualified image
// reference. It falls back to the tag reference when the digest cannot be
// found.
func (r *BuildReconciler) imageWithDigest(ctx context.Context, appNS, jobName, tagRef string) (string, bool) {
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.InNamespace(appNS), client.MatchingLabels{"job-name": jobName}); err != nil {
		return tagRef, false
	}
	for _, pod := range pods.Items {
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.State.Terminated == nil {
				continue
			}
			if digest := digestFromTerminationMessage(cs.State.Terminated.Message); digest != "" {
				return tagRef + "@" + digest, true
			}
		}
	}
	return tagRef, false
}

// reportDigest matches the digest line of the CNB lifecycle's report, which is
// TOML: `digest = "sha256:..."` under [image].
var reportDigest = regexp.MustCompile(`digest\s*=\s*"(sha256:[a-fA-F0-9]+)"`)

// digestFromTerminationMessage reads the pushed image's digest out of whatever
// the builder left behind. The two builders write different files to the same
// place: BuildKit its JSON metadata, the CNB lifecycle its TOML report. Both
// say the same thing, and a build is only ever one of them, so trying each in
// turn keeps the caller from having to know which ran.
func digestFromTerminationMessage(message string) string {
	if message == "" {
		return ""
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(message), &metadata); err == nil {
		digest, _ := metadata["containerimage.digest"].(string)
		return digest
	}
	if match := reportDigest.FindStringSubmatch(message); match != nil {
		return match[1]
	}
	return ""
}

// registrySecretName is the docker config a project's application namespace
// holds for one registry Connection. The environment reconciler pulls images
// with the same secret, so the name is shared rather than spelled twice.
func registrySecretName(connectionName string) string {
	return "kitchen-registry-" + connectionName
}

// gitCredential is what a build has to clone a private repository with, or
// why it has nothing. Both halves matter: the second is the only thing that
// can turn a builder's "could not read Username" into a sentence naming the
// Connection somebody has to go and look at.
type gitCredential struct {
	// Secret is the name of the Secret in the application namespace holding
	// the token, empty when the build clones anonymously.
	Secret string
	// Absent is why there is no token, empty when there is one.
	Absent string
}

// explain appends what the build did not have to a failure message, when it
// did not have a credential. A public repository builds without one and this
// says nothing; a private one fails inside git with an error about a terminal
// that does not exist, and this is what names the cause.
func (g gitCredential) explain(message string) string {
	if g.Absent == "" {
		return message
	}
	return message + " (the build cloned anonymously: " + g.Absent +
		" — a private repository cannot be cloned without one)"
}

// gitSecretName is the token a project's application namespace holds for one
// git source Connection.
func gitSecretName(connectionName string) string {
	return "kitchen-git-" + connectionName
}

// resolveGitCredential syncs the project's git source token into the
// application namespace, so the build pod can mount it.
//
// Nothing here fails a build. A repository the platform can clone anonymously
// is the common case and needs none of this, and there is no way to tell one
// from a private repository without trying — so every reason a token cannot
// be resolved is recorded rather than raised, and reaches the operator only
// if the build then goes on to fail.
func (r *BuildReconciler) resolveGitCredential(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
	srcNS, appNS string,
) gitCredential {
	connName := project.Spec.Source.GitSource().ConnectionRef.Name
	if connName == "" {
		return gitCredential{Absent: "the project names no source connection"}
	}

	conn := &kitchenv1alpha1.Connection{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: srcNS, Name: connName}, conn); err != nil {
		return gitCredential{Absent: fmt.Sprintf("source connection %q could not be read: %v", connName, err)}
	}
	src := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: srcNS, Name: conn.Spec.CredentialsSecretRef.Name}, src); err != nil {
		return gitCredential{Absent: fmt.Sprintf("the credentials of source connection %q could not be read: %v", connName, err)}
	}
	if len(src.Data[gitCredentialsTokenKey]) == 0 {
		return gitCredential{Absent: fmt.Sprintf(
			"source connection %q has no %q in its credentials", connName, gitCredentialsTokenKey)}
	}

	name := gitSecretName(conn.Name)
	dst := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: appNS}}
	if _, err := controllerutil.CreateOrUpdate(ctx, r.Client, dst, func() error {
		dst.Labels = map[string]string{labelManagedByKey: labelManagedByValue}
		dst.Data = map[string][]byte{gitCredentialsTokenKey: src.Data[gitCredentialsTokenKey]}
		return nil
	}); err != nil {
		return gitCredential{Absent: fmt.Sprintf("the credentials of source connection %q could not be synced: %v", connName, err)}
	}
	return gitCredential{Secret: name}
}

func (r *BuildReconciler) pending(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	reason string,
	cause error,
) (ctrl.Result, error) {
	if build.Status.Phase == "" {
		build.Status.Phase = kitchenv1alpha1.BuildQueued
	}
	meta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{
		Type: condReady, Status: metav1.ConditionFalse, Reason: reason,
		Message: cause.Error(), ObservedGeneration: build.Generation,
	})
	if err := r.Status().Update(ctx, build); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
}

func (r *BuildReconciler) fail(
	ctx context.Context,
	build *kitchenv1alpha1.Build,
	project *kitchenv1alpha1.Project,
	reason, message string,
) (ctrl.Result, error) {
	if err := r.Audit.Record(ctx, audit.Transition{
		Object:      build,
		Kind:        audit.KindBuild,
		Controller:  actorBuildController,
		Correlation: correlationFor(build),
		From:        string(build.Status.Phase),
		To:          string(kitchenv1alpha1.BuildFailed),
		Project:     build.Spec.ProjectRef.Name,
		Reason:      message,
		Details:     map[string]any{"commit": build.Spec.Git.SHA, "reason": reason},
	}); err != nil {
		return ctrl.Result{}, err
	}
	build.Status.Phase = kitchenv1alpha1.BuildFailed
	build.Status.CompletedAt = ptr.To(metav1.Now())
	// The build is over, so "is it moving" has no answer worth carrying. Why
	// it ended is on Ready and, for a build that never got a pod, on
	// status.failure — which is where a stall is read from once it is one.
	clearStall(build)
	meta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{
		Type: condReady, Status: metav1.ConditionFalse, Reason: reason,
		Message: message, ObservedGeneration: build.Generation,
	})
	// A build the platform could not run at all is an error rather than a
	// failure: the distinction is the provider's, and it separates "your
	// Dockerfile is broken" from "the platform is". A build that ran out of
	// memory is on the first side of that line — it ran, and what it asked
	// for was more than a build may take. So is a build that named a stage
	// its own Dockerfile does not declare: the builder ran and the repository
	// is what has to change.
	state := gitprovider.CommitFailure
	switch reason {
	case reasonBuildFailed, reasonBuildOutOfMemory, reasonTargetNotFound:
	default:
		state = gitprovider.CommitError
	}
	r.git().reportBuild(ctx, project, build, state, message)
	r.Activity.Record(ctx, clickhouse.Event{
		Type:    clickhouse.EventBuildFailed,
		Project: build.Spec.ProjectRef.Name,
		Build:   build.Name,
		Message: fmt.Sprintf("build %s failed: %s", build.Name, message),
		Value:   buildDurationSeconds(build),
	})
	return ctrl.Result{}, r.Status().Update(ctx, build)
}

// succeededDescription is the line a status check carries on a green build.
// How long it took is the one thing a reader of a commit wants from it that
// the commit does not already say — and next to it, whether there was a cache,
// because a build that was slow for having nothing to reuse should say so
// rather than read as a regression.
func succeededDescription(build *kitchenv1alpha1.Build) string {
	seconds := buildDurationSeconds(build)
	if seconds <= 0 {
		return "the image was built and pushed" + cacheSuffix(build)
	}
	return fmt.Sprintf("image built and pushed in %s%s",
		(time.Duration(seconds) * time.Second).String(), cacheSuffix(build))
}

// cacheSuffix is how a status line says what the layer cache did, and nothing
// when there was none to speak of: an installation that turned caching off
// does not want every commit told about it.
func cacheSuffix(build *kitchenv1alpha1.Build) string {
	cache := build.Status.Cache
	if cache == nil || !cache.Enabled {
		return ""
	}
	if cache.Warm {
		return ", cache warm"
	}
	return ", cache cold"
}

// buildDurationSeconds is how long a finished build ran, 0 when unknown.
func buildDurationSeconds(build *kitchenv1alpha1.Build) float64 {
	if build.Status.StartedAt == nil || build.Status.CompletedAt == nil {
		return 0
	}
	duration := build.Status.CompletedAt.Sub(build.Status.StartedAt.Time).Seconds()
	if duration < 0 {
		return 0
	}
	return duration
}

func isTerminal(phase kitchenv1alpha1.BuildPhase) bool {
	switch phase {
	case kitchenv1alpha1.BuildSucceeded, kitchenv1alpha1.BuildFailed,
		kitchenv1alpha1.BuildCancelled, kitchenv1alpha1.BuildSkipped:
		return true
	default:
		return false
	}
}

func jobOutcome(job *batchv1.Job) (complete, failed bool, message string) {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			complete = true
		case batchv1.JobFailed:
			failed = true
			message = c.Message
			if message == "" {
				message = "build job failed"
			}
		}
	}
	return complete, failed, message
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func releaseName(projectName, sha string) string {
	return fmt.Sprintf("%s-rel-%s", projectName, shortSHA(sha))
}

// mapJobToBuild enqueues the owning Build for a labeled build Job.
func (r *BuildReconciler) mapJobToBuild(_ context.Context, obj client.Object) []ctrl.Request {
	labels := obj.GetLabels()
	name, ok := labels[labelBuild]
	if !ok {
		return nil
	}
	ns, ok := labels[labelBuildNS]
	if !ok {
		return nil
	}
	return []ctrl.Request{{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}}
}

// SetupWithManager sets up the controller with the Manager.
func (r *BuildReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Container logs are a subresource the kubelet serves, which the
	// manager's cached client does not speak. The typed client is built here
	// rather than passed in so that every caller gets one without knowing it
	// needs one — a test that has set its own is left alone.
	if r.PodLogs == nil {
		clientset, err := kubernetes.NewForConfig(mgr.GetConfig())
		if err != nil {
			return err
		}
		r.PodLogs = clientsetPodLogs(clientset)
	}
	// Warning events are read through this rather than the cache; see
	// APIReader.
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&kitchenv1alpha1.Build{}).
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(r.mapJobToBuild)).
		Named("build").
		Complete(r)
}
