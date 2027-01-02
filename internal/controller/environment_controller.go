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
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayv1beta1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/activity"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/clickhouse"
	"github.com/Bermos/Kitchen/internal/gitprovider"
	"github.com/Bermos/Kitchen/internal/platformhost"
	"github.com/Bermos/Kitchen/internal/previewgate"
	"github.com/Bermos/Kitchen/internal/provider/contract"
)

const (
	// PlatformNamespace is where Kitchen CRs and the shared Gateway live.
	PlatformNamespace = "kitchen-system"
	// SharedGatewayName is the Gateway all HTTPRoutes attach to.
	SharedGatewayName = "kitchen"
	// KitchenSingletonName is the name of the cluster-wide Kitchen object.
	KitchenSingletonName = "default"

	// LabelEnvironment marks everything an Environment materializes — the web
	// process, its workers and its scheduled runs — and is what its Deployment
	// selects its pods on. It is exported because the API finds those pods the
	// same way, and a second spelling of a selector is a bug waiting for the
	// first rename.
	//
	// It is deliberately not enough on its own to name the web pods: see
	// LabelComponent, which is what the Service selects on as well.
	LabelEnvironment = "kitchen.bermos.dev/environment"

	// LabelProject names the project everything an Environment materializes
	// belongs to. The usage collector attributes a container's resources with
	// it, which is the join a metrics scrape of the kubelet cannot make.
	LabelProject = "kitchen.bermos.dev/project"

	// LabelComponent names which part of an Environment a pod is, and exists
	// because a Service selector is equality-only. Every pod an Environment
	// materializes carries LabelEnvironment — the web process's, its workers'
	// and its scheduled runs' alike — so "has no process label" is the thing
	// the Service would have to say and the one thing it cannot. The web
	// pods carry something positive to select on instead.
	//
	// Only the web process has a component: a worker and a scheduled run are
	// told apart by LabelProcess, which they carry and it does not. It is
	// exported because the API lists the web process's pods with it, and a
	// second spelling of a selector is a bug waiting for the first rename.
	//
	// Not to be confused with the platform's own two: labelComponentKey and
	// labelComponentKind are `app.kubernetes.io` keys on the workloads the
	// chart and the operator install, and say nothing about an application's.
	LabelComponent = "kitchen.bermos.dev/component"

	// ComponentWeb is the value LabelComponent takes on the pods behind the
	// Environment's Service — the ones that listen on the application port.
	ComponentWeb = "web"

	// AppContainerName is the container an Environment's pod runs the
	// application in. The API reads the workload's image and resources back
	// off it.
	AppContainerName = "app"

	// servicePort is the port an Environment's Service is published on,
	// whatever the container listens on behind it. Everything that addresses
	// the application — the Gateway's backend, the preview gate's upstream,
	// the interceptor's scale target — names this one.
	servicePort = int32(80)

	// defaultContainerPort matches the CRD default, for Releases whose
	// snapshot predates the field.
	defaultContainerPort = int32(3000)

	labelProject        = LabelProject
	labelEnvironment    = LabelEnvironment
	labelEnvironmentNS  = "kitchen.bermos.dev/environment-namespace"
	labelManagedByKey   = "app.kubernetes.io/managed-by"
	labelManagedByValue = "kitchen"

	// The Pod Security Standards labels, as written on every namespace the
	// operator creates for a project.
	labelPodSecurityEnforce = "pod-security.kubernetes.io/enforce"
	labelPodSecurityAudit   = "pod-security.kubernetes.io/audit"
	labelPodSecurityWarn    = "pod-security.kubernetes.io/warn"

	environmentFinalizer = "kitchen.bermos.dev/environment-cleanup"

	condReady = "Ready"
	// condClaimsBound says whether every claim this environment reads has
	// given it a binding. It is False on a preview for which a claim binds
	// nothing — by the claim's own declaration, with its reason — and the
	// environment deploys without the variable rather than failing.
	condClaimsBound = "ClaimsBound"
	// condDeployTasks says whether the work this release declared to run
	// before it takes traffic has finished. It is absent on a release that
	// declares none, which is most of them — a condition every environment
	// carries and that always says the same thing is noise.
	condDeployTasks       = "DeployTasksComplete"
	condWorkloadAvailable = "WorkloadAvailable"
	condRouteProgrammed   = "RouteProgrammed"
	condPreviewProtected  = "PreviewProtected"
	condScaleToZero       = "ScaleToZero"

	// ConditionPreviewProtected and ReasonPreviewPublic are exported because
	// the API classifies them: an ungated preview is what
	// `spec.previews.protected` being off means, not something that went
	// wrong. See internal/api/conditions.go.
	ConditionPreviewProtected = condPreviewProtected
	// ReasonPreviewPublic is a preview nobody asked to gate.
	ReasonPreviewPublic = "Public"

	// ConditionRouteProgrammed and ReasonInternalProject are exported for the
	// same reason: an environment of a project whose `spec.exposure` is
	// `internal` has no route and never will, which is the setting working
	// rather than the platform failing to publish it. It reaches two
	// conditions — RouteProgrammed, which is False because there is no route,
	// and ScaleToZero, which is False because nothing could wake a parked
	// environment nothing routes to — and the API classifies both as
	// information. See internal/api/conditions.go.
	ConditionRouteProgrammed = condRouteProgrammed
	// ReasonInternalProject is a project that asked not to be published.
	ReasonInternalProject = "InternalProject"

	// ConditionClaimsBound and the two reasons below are exported for the
	// same reason, and they are the two halves of one question: a binding to
	// another project's offering that this environment reads none of.
	// ReasonNotAdmittedHere is the providing project's environment owners
	// declining this class of consumer (#494); ReasonAwaitingApproval is a
	// request that project has not answered yet (#495). Neither is a fault
	// of this environment's — it deploys, carrying the claim's own sentence
	// — and the difference between "no" and "not yet" is what the reader
	// needs. The API classifies both as information; without that, an
	// environment whose request is waiting is drawn red for being polite.
	// See internal/api/conditions.go.
	ConditionClaimsBound = condClaimsBound
	// ReasonNothingForStage is a stage running without one of its project's
	// claims: the resource has to be created at the provider by hand, or is a
	// volume only one pod can attach and production has.
	ReasonNothingForStage = "NothingForStage"
	// ReasonNotAdmittedHere is a binding no environment of the providing
	// project admits a consumer of this class to.
	ReasonNotAdmittedHere = "NotAdmittedHere"
	// ReasonAwaitingApproval is a binding waiting for the providing project
	// to answer the request.
	ReasonAwaitingApproval = "AwaitingApproval"

	// ConditionReady and ReasonAwaitingDeployment are exported for the same
	// reason: an Environment declared through the API before anything
	// deployed into it (#491) is not running a release, and that is the
	// declaration working rather than the platform failing to deploy. It
	// materializes nothing, reports Ready=False with this reason, and waits
	// for the first build to promote a release here — which the API
	// classifies as information, and the dashboard draws as "nothing
	// deployed yet". See internal/api/conditions.go.
	ConditionReady = condReady
	// ReasonAwaitingDeployment is an environment nothing has deployed into.
	ReasonAwaitingDeployment = "AwaitingDeployment"

	// reasonReservedHostname is the name of a project that would publish a
	// hostname the platform already serves, or one another project's preview
	// already has (#423). The API refuses such a name outright, so this only
	// ever reaches a Project written straight to the cluster. The Project and
	// its Environments say it in the same word, which is why it lives here
	// rather than beside either of them.
	//
	// It is deliberately not exported: nothing outside the operator has to
	// name it, and the API's severity table treats an unclassified reason as
	// a fault — which this is.
	reasonReservedHostname = "ReservedHostname"
)

// EnvironmentReconciler reconciles an Environment: it materializes the
// referenced Release as a Deployment, Service and HTTPRoute in the project's
// application namespace and reports the resulting URL.
type EnvironmentReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Activity feeds the dashboard's recent-activity feed. May be nil.
	Activity *activity.Recorder
	// GitProviders resolves a Provider for a Connection, for reporting the
	// deployment (and a preview's URL) back to the pull request. Defaults to
	// gitprovider.Default; tests inject fakes.
	GitProviders gitprovider.Factory
	// Audit appends this reconciler's state transitions to the tamper-evident
	// log. Unlike Activity it is waited on: a transition it refuses is a
	// transition this reconciler does not make. May be nil.
	Audit *audit.Recorder
	// OperatorImage is this operator's own image, which the init container
	// that prepares a workload's volumes runs `/volume-init` from (#348). A
	// pod cannot read its own image back, so the chart passes it in — and an
	// environment whose project declares an init is refused with a sentence
	// where it is missing, rather than deployed onto a volume nothing
	// prepared.
	OperatorImage string
}

// git reports deploy status back to the repository the Environment's commit
// came from. Posting is best effort: it never fails a deployment.
func (r *EnvironmentReconciler) git() gitReporting {
	return gitReporting{Client: r.Client, Factory: r.GitProviders}
}

// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=environments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=environments/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=environments/finalizers,verbs=update
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=projects;releases;resourceclaims;domains;builds;connections,verbs=get;list;watch
// +kubebuilder:rbac:groups=kitchen.bermos.dev,resources=kitchens,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// An environment's plain configuration files are a ConfigMap of its own, so
// the environment both writes it and takes it away: when a release stops
// declaring a plain file, and with the environment in the finalizer. `delete`
// is therefore as necessary here as `create` is — without it every pass ends
// on a forbidden delete and no Deployment is ever written.
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=batch,resources=cronjobs,verbs=get;list;watch;create;update;patch;delete
// `deletecollection` is what DeleteAllOf asks for, and it is not implied by
// `delete`: tearing an environment down removes its runs by label rather than
// by name, because a run started by hand is owned by nothing and would
// otherwise be the one thing left in the namespace.
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete;deletecollection
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=httproutes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=referencegrants,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=http.keda.sh,resources=httpscaledobjects,verbs=get;list;watch;create;update;patch;delete

// Reconcile drives an Environment towards its Release.
//
//nolint:gocyclo // This is the controller's orchestration path across all environment surfaces.
func (r *EnvironmentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	env := &kitchenv1alpha1.Environment{}
	if err := r.Get(ctx, req.NamespacedName, env); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !env.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, env)
	}

	// The finalizer is added exactly once, on the first reconcile after the
	// object appears, which makes it the one place an Environment's creation
	// can be recorded no matter who created it — a build, the API, or
	// somebody with kubectl.
	if controllerutil.AddFinalizer(env, environmentFinalizer) {
		if err := r.Audit.Record(ctx, audit.Transition{
			Object:     env,
			Kind:       audit.KindEnvironment,
			Operation:  clickhouse.AuditCreate,
			Controller: actorEnvironmentController,
			To:         env.Spec.ReleaseRef.Name,
			Project:    env.Spec.ProjectRef.Name,
			Reason:     fmt.Sprintf("environment %s appeared", env.Name),
			Details:    map[string]any{"type": string(env.Spec.Type), "release": env.Spec.ReleaseRef.Name},
		}); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Update(ctx, env); err != nil {
			return ctrl.Result{}, err
		}
	}

	project, halt, err := r.projectOf(ctx, env)
	if project == nil {
		return halt, err
	}
	if policyEnv, err := PolicyEnvironmentFor(ctx, r.Client, env.Namespace, env); err != nil {
		return ctrl.Result{}, err
	} else if policyEnv != nil && ApplyPolicyEnvironment(env, policyEnv) {
		if err := r.Update(ctx, env); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// A paused preview is answered before its Release is read, because its
	// Release may be gone: a pause is what lets retention take it (#656).
	if env.IsPaused() {
		return r.reconcilePaused(ctx, env, project)
	}
	// Absent is the ordinary state, like ClaimsBound's: a condition every
	// running environment carried saying "not paused" would be noise. Every
	// path below writes the status, so a resume takes it off on its first pass.
	clearPausedCondition(env, time.Now())

	release, halt, err := r.releaseOf(ctx, env)
	if release == nil {
		return halt, err
	}

	// What the release froze is checked before any of it becomes a pod. The
	// API refuses a `fromSecret` naming one of the platform's own synced
	// credentials, but a Project written with kubectl never went through the
	// API and a reference stored before the rule existed went through a door
	// that had no rule — and the reference is only dangerous here, where it
	// turns into a SecretKeyRef the kubelet resolves in the application
	// namespace (#426).
	if err := CheckEnvSecretRefs(release.Spec.ConfigSnapshot.Env); err != nil {
		return r.notReady(ctx, env, "EnvSecretRefRefused", err)
	}
	if err := checkEnvironmentValues(project, env, release); err != nil {
		return r.notReady(ctx, env, reasonEnvironmentValueMissing, err)
	}

	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := r.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
		return r.notReady(ctx, env, "PlatformConfigMissing", err)
	}

	appNS := appNamespace(project.Name)
	if err := ensureNamespace(ctx, r.Client, appNS, project.Name); err != nil {
		return ctrl.Result{}, err
	}

	labels := childLabels(project.Name, env)
	host := hostname(project.Name, env, kitchen.Spec.BaseDomain)

	// An internal project is published nowhere: no route, no hostname, no
	// certificate, and no gate, because a gate stands in front of a route
	// there is none of. It is read here, once, and every decision below that
	// is about the address rather than about the workload asks it.
	internal := project.Spec.Exposure.IsInternal()
	protected, gate, refusal := gatingFor(env, project, kitchen)

	podEnv, effects, requeue, err := r.resolveEnv(ctx, env, release, appNS)
	if err != nil {
		return ctrl.Result{}, err
	}
	if requeue {
		return r.notReady(ctx, env, "ClaimNotBound",
			fmt.Errorf("a referenced ResourceClaim is not bound yet"))
	}
	// The project's volume claims are not variables and reach the pod
	// another way: each is mounted into the one process it names. An
	// environment whose volume is not there yet waits for it, the way an
	// unbound claim is waited for — deploying without the mount would have
	// the application write into a filesystem that goes with the pod.
	mounts, waitingOn, unmounted, err := r.volumeMountsFor(ctx, env)
	if err != nil {
		return ctrl.Result{}, err
	}
	if waitingOn != "" {
		return r.notReady(ctx, env, "VolumeNotBound",
			fmt.Errorf("volume claim %q has no volume for this environment yet: the claim's status says why",
				waitingOn))
	}
	effects.unmountedInPreview = unmounted
	recordClaimsBound(env, effects)
	// What each workload of this unit does to its volumes before it starts
	// (#348), worked out once for the whole pass and against the volumes each
	// workload actually mounts. A declaration that cannot be honoured — a
	// volume this workload does not mount, one it mounts read-only, a seed
	// from a file this release does not carry — stops the pass here with the
	// reason on the environment, which is where a step that fails has to be
	// visible. It is before the deploy tasks deliberately: a task's own init
	// is validated before the migration is started, not after.
	inits, err := buildVolumeInits(release, mounts, env.Name, r.OperatorImage)
	if err != nil {
		return r.notReady(ctx, env, "VolumeInitInvalid", err)
	}
	// The platform's own variables go first, so that a project setting one of
	// them wins: the kubelet takes the last value of a repeated name, and an
	// application that has been told where to send its spans knows something
	// the platform does not.
	//
	// The address is passed in rather than read off the status, because the
	// status is written at the end of this reconcile: an environment would
	// otherwise spend its first deployment not knowing its own URL and roll
	// again once it did.
	//
	// It is empty exactly when the environment has no public address, which
	// is two things: a preview the platform will not publish, and every
	// environment of an internal project. The second is not unreachable — a
	// consumer inside the cluster reaches it at its Service, and that address
	// is what a binding carries — but it is not somewhere the application can
	// tell anyone to go, so the variable says nothing rather than saying an
	// address that answers only from inside. docs/CRDS.md, `spec.exposure`.
	publicURL := ""
	if refusal == nil && !internal {
		publicURL = fmt.Sprintf("%s://%s", platformScheme(kitchen), host)
	}
	// The addresses of this environment's own service workloads go in with
	// the platform's other variables, and for the same reason: a workload
	// cannot work out where its siblings are. They are the *environment's*
	// — `<environment>-<workload>` — so a preview's web process reaches the
	// preview's own API, which is the whole of what makes a preview of a
	// multi-workload unit a preview of the unit rather than of one quarter
	// of it pointed at production.
	//
	// The addresses of *other projects'* offerings this project binds to are
	// in podEnv already, ahead of the project's own variables and read
	// exactly the same way (#493): from inside the application a sibling
	// process and another team's service are the same thing, an address it
	// did not have to work out.
	podEnv = append(
		append(platformEnv(kitchen, project.Name, env, release, publicURL),
			serviceEnv(env, release, appNS)...),
		podEnv...)

	// The plain configuration files this release declares, placed before
	// anything that mounts them — the deploy tasks below first of all, which
	// are the first pods of a release to run. A file marked secret is not
	// here: its content is the project's, mirrored into this namespace with
	// the project's other secrets, and never in a Release.
	if err := r.applyConfigFiles(ctx, env, release, appNS, labels); err != nil {
		return ctrl.Result{}, err
	}

	// Deploy-time work happens here, and everything below it is what "takes
	// traffic" means (#272). A task that has not succeeded stops the pass
	// where it stands: no Deployment is written, no Service, no CronJob and
	// no route — so the release that was serving carries on serving, because
	// nothing has asked it to stop. It is deliberately after the variables
	// and the volumes are resolved, since the run is the environment's own
	// pod and needs all of it, and deliberately before the first thing that
	// would move a pod.
	tasks, err := r.reconcileDeployTasks(ctx, env, project, release, appNS, labels, podEnv, effects.cas, mounts, inits)
	if err != nil {
		return ctrl.Result{}, err
	}
	if tasks.blocked {
		return r.awaitingDeployTasks(ctx, env, project, release, tasks)
	}
	// Past this line every task of this release has succeeded for it, which
	// the environment says out loud rather than only by the absence of a
	// complaint. It is set here and written by updateStatus at the end of the
	// pass, with everything else the pass decided.
	recordDeployTasks(env, tasks)

	runtimeSpec := release.Spec.ConfigSnapshot.Runtime
	// The web process's volumes, and what they do to it. A volume that
	// attaches to one pod at a time caps the process at one replica — the
	// count written here, and the autoscaler's ceiling where the count is
	// KEDA's to write — and deploys it by recreation. A class detected to
	// support ReadWriteMany lifts both, which is why the cap is read off
	// the claim's status rather than assumed of every volume.
	webMounts := mountsFor(mounts, kitchenv1alpha1.WebProcessName)
	replicas := capReplicas(desiredReplicas(env, runtimeSpec), webMounts)
	ceiling := int32(0)
	if attachesOnce(webMounts) {
		ceiling = 1
	}
	idle, idleCond, err := r.reconcileScaleToZero(ctx, env, project, kitchen, appNS, host, labels,
		servicePort, replicas, ceiling, refusal == nil, effects.keepsPodsRunning)
	if err != nil {
		return ctrl.Result{}, err
	}

	if err := r.applyDeployment(ctx, env, release, project, appNS, labels, podEnv, effects.cas, replicas,
		idle != nil, len(effects.forcesRecreate) > 0 || attachesOnce(webMounts), webMounts,
		inits[kitchenv1alpha1.WebProcessName]); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.applyService(ctx, env, release, appNS, labels); err != nil {
		return ctrl.Result{}, err
	}

	// The processes are materialized before the route, and before the
	// unpublishable branch below, because they have nothing to do with the
	// route: a worker is not addressed and a scheduled job is not either. A
	// preview the platform will not publish still runs whatever its project
	// asked it to run.
	processes, err := r.reconcileProcesses(ctx, env, project, release, appNS, labels, podEnv, effects.cas,
		mounts, inits, tasks)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Assigned after the recording pass inside, which compares against what
	// the status still holds from the previous reconcile.
	env.Status.Processes = processes

	if refusal != nil {
		if err := r.deleteRoute(ctx, appNS, env.Name); err != nil {
			return ctrl.Result{}, err
		}
		return r.unpublished(ctx, env, refusal)
	}

	if err := r.route(ctx, env, kitchen, appNS, labels, host, gate, idle, internal); err != nil {
		return ctrl.Result{}, err
	}

	log.Info("reconciled environment", "namespace", appNS, "host", host,
		"protected", protected, "internal", internal, "idlesToZero", idle != nil)
	return r.updateStatus(ctx, env, project, release, kitchen, appNS, host, protected, internal, idleCond)
}

// route puts this environment on the shared Gateway, or takes it off.
//
// An internal project is published nowhere, so its route is *deleted* rather
// than merely not written: a project made internal after it was published has
// one, and leaving it would keep the hostname the setting exists to take away.
// The custom domains are not consulted at all there — the API refuses one on
// an internal project, and one attached before the project turned internal
// joins a route that no longer exists.
func (r *EnvironmentReconciler) route(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	kitchen *kitchenv1alpha1.Kitchen,
	appNS string,
	labels map[string]string,
	host string,
	gate *previewGateBackend,
	idle *idleBackend,
	internal bool,
) error {
	if internal {
		return r.deleteRoute(ctx, appNS, env.Name)
	}
	// Verified custom domains ride this environment's route; see
	// domainRoutingFor. The Domain reconciler owns everything else about them.
	domains, err := domainRoutingFor(ctx, r.Client, env, kitchen)
	if err != nil {
		return err
	}
	return r.applyHTTPRoute(ctx, env, appNS, labels, host, gate, idle, gatewaySection(kitchen), domains)
}

// finalize deletes the Environment's children and releases the finalizer. The
// children live in another namespace, so owner references cannot garbage
// collect them for us.

// publishRefusal is a reason the platform publishes this environment nowhere:
// no route, no URL on the status, and nothing to cold-start. There are two,
// and they are one type because everything downstream treats them alike — the
// workloads are materialized either way, and it is the address that is
// withheld.
type publishRefusal struct {
	reason  string
	message string
	// previewProtected says the refusal is also the answer to whether this
	// preview is gated, and so belongs on that condition too.
	previewProtected bool
	// requeue is how long to wait before looking again, zero for a refusal
	// nothing but a change to the objects can lift.
	requeue time.Duration
}

// gatingFor decides what stands in front of this environment: whether it is
// gated at all, the gate to route through, and whether the platform will
// publish it at all.
//
// An internal project answers all three at once: nothing is published, so
// there is no route to gate and no publishing decision left to make. It is
// not a refusal — a refusal is the platform withholding an address somebody
// asked for, and this is the project asking for no address.
//
// Only previews are ever gated: a production environment is the application's
// public address. A preview asked to be protected on a platform with no gate
// gets no route at all — publishing it anyway would be the one outcome the
// Project explicitly did not ask for. The other refusal is a project whose
// name claims a hostname the platform already serves (#423): the API refuses
// such a name, and this is the backstop for a Project written another way.
func gatingFor(
	env *kitchenv1alpha1.Environment,
	project *kitchenv1alpha1.Project,
	kitchen *kitchenv1alpha1.Kitchen,
) (protected bool, gate *previewGateBackend, refusal *publishRefusal) {
	if project.Spec.Exposure.IsInternal() {
		return false, nil, nil
	}
	protected = env.Spec.Type == kitchenv1alpha1.EnvironmentPreview && project.Spec.Previews.IsProtected()
	gate = previewGate(kitchen)
	unprotectable := protected && gate == nil
	if !protected {
		gate = nil
	}

	// A reserved name is answered first: it is a fact about the project, and
	// no amount of waiting for a gate changes it.
	if reserved := platformhost.CheckProjectName(project.Name, kitchen.Spec.BaseDomain); reserved != nil {
		return protected, gate, &publishRefusal{
			reason: reasonReservedHostname,
			message: reserved.Error() + ". No route is published: recreate the project under a name " +
				"the platform does not already serve",
		}
	}
	if unprotectable {
		return protected, gate, &publishRefusal{
			reason:           "PreviewGateUnavailable",
			message:          previewGateUnavailableMessage,
			previewProtected: true,
			requeue:          time.Minute,
		}
	}
	return protected, gate, nil
}

func (r *EnvironmentReconciler) finalize(ctx context.Context, env *kitchenv1alpha1.Environment) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(env, environmentFinalizer) {
		return ctrl.Result{}, nil
	}

	appNS := appNamespace(env.Spec.ProjectRef.Name)
	objectMeta := metav1.ObjectMeta{Name: env.Name, Namespace: appNS}
	children := []client.Object{
		&appsv1.Deployment{ObjectMeta: objectMeta},
		&corev1.Service{ObjectMeta: objectMeta},
		&gatewayv1.HTTPRoute{ObjectMeta: objectMeta},
	}
	for _, child := range children {
		if err := r.Delete(ctx, child); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
	}
	// The scaled object goes too, and separately: an environment that never
	// idled has none, and a platform without the HTTP add-on has no API to
	// ask, neither of which is a failure to tear down.
	if err := r.deleteHTTPScaledObject(ctx, appNS, env.Name); err != nil {
		return ctrl.Result{}, err
	}
	// So do the workers and the scheduled jobs, which are named after the
	// environment and the process rather than after the environment alone and
	// so are found by their label instead of being listed above.
	if err := r.deleteProcesses(ctx, env, appNS); err != nil {
		return ctrl.Result{}, err
	}
	// And the environment's own configuration files, which are named after it
	// with a suffix and so are not among the three above.
	if err := r.deleteConfigFiles(ctx, appNS, env.Name); err != nil {
		return ctrl.Result{}, err
	}

	// Tell the pull request before the finalizer goes: once the Environment
	// is gone, so is the record of what was posted about it, and the comment
	// would go on advertising a URL that no longer answers.
	r.git().retireEnvironment(ctx, env, env.Status.GitReport)

	if err := r.Audit.Record(ctx, audit.Transition{
		Object:     env,
		Kind:       audit.KindEnvironment,
		Operation:  clickhouse.AuditDelete,
		Controller: actorEnvironmentController,
		From:       env.Spec.ReleaseRef.Name,
		Project:    env.Spec.ProjectRef.Name,
		Reason:     fmt.Sprintf("environment %s and everything it was running were torn down", env.Name),
		Details:    map[string]any{"type": string(env.Spec.Type), "release": env.Spec.ReleaseRef.Name},
	}); err != nil {
		return ctrl.Result{}, err
	}
	controllerutil.RemoveFinalizer(env, environmentFinalizer)
	if err := r.Update(ctx, env); err != nil {
		return ctrl.Result{}, err
	}
	if env.Spec.Type == kitchenv1alpha1.EnvironmentPreview && env.Spec.Preview != nil {
		r.Activity.Record(ctx, clickhouse.Event{
			Type:        clickhouse.EventPreviewRemoved,
			Project:     env.Spec.ProjectRef.Name,
			Environment: env.Name,
			Message:     fmt.Sprintf("preview for PR #%d removed", env.Spec.Preview.PullRequest),
		})
	}
	return ctrl.Result{}, nil
}

// appNamespacePodSecurity is the Pod Security level application namespaces are
// labelled with, read off the platform singleton.
//
// A cluster with no singleton yet — a project reconciling against a chart
// whose post-install hook has not landed, or a test — gets the CRD's own
// default rather than an error: refusing to make the namespace would leave the
// project with nowhere to build, over a level that is about to be the default
// anyway.
func appNamespacePodSecurity(ctx context.Context, c client.Client) (kitchenv1alpha1.PodSecurityLevel, error) {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := c.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
		if apierrors.IsNotFound(err) {
			return kitchenv1alpha1.PodSecurityPrivileged, nil
		}
		return "", err
	}
	if kitchen.Spec.AppNamespaces.PodSecurity == "" {
		return kitchenv1alpha1.PodSecurityPrivileged, nil
	}
	return kitchen.Spec.AppNamespaces.PodSecurity, nil
}

// appNamespaceLabels is the metadata the operator owns on an application
// namespace: whose project it is, that the platform made it, and the Pod
// Security level its pods are admitted against.
//
// The level is written rather than inherited because the cluster default
// decides whether half the platform works: Talos defaults to baseline, which
// refuses the Dockerfile builder's pods outright, and a Job whose pods are
// refused creates no pod at all — the build sits in Running with nothing
// behind it. The platform namespace has been labelled explicitly for the same
// kind of reason since the log collector arrived; these namespaces are the
// other half of it.
func appNamespaceLabels(projectName string, level kitchenv1alpha1.PodSecurityLevel) map[string]string {
	return map[string]string{
		labelProject:            projectName,
		labelManagedByKey:       labelManagedByValue,
		labelPodSecurityEnforce: string(level),
		labelPodSecurityAudit:   string(level),
		labelPodSecurityWarn:    string(level),
	}
}

// ErrNamespaceNotProjects is what ensureNamespace answers for a namespace of
// the right name that some other project, or the platform, already holds.
var ErrNamespaceNotProjects = errors.New("application namespace belongs to something else")

// namespaceBelongsTo reports whether ns is the application namespace of the
// named project: it carries that project's label, which ensureNamespace
// writes on every namespace it creates.
func namespaceBelongsTo(ns *corev1.Namespace, projectName string) bool {
	return projectName != "" && ns.Labels[labelProject] == projectName
}

func ensureNamespace(ctx context.Context, c client.Client, name, projectName string) error {
	level, err := appNamespacePodSecurity(ctx, c)
	if err != nil {
		return err
	}
	labels := appNamespaceLabels(projectName, level)

	ns := &corev1.Namespace{}
	err = c.Get(ctx, types.NamespacedName{Name: name}, ns)
	if err == nil {
		// A namespace that is already there is this project's only if it
		// says so. The name alone proves nothing: it is "kitchen-" plus
		// whatever the project was called, so a project named "system" or
		// "databases" spells the platform's own namespace or the one every
		// tenant's databases live in, and adopting it would hand the project
		// that namespace — its pods beside the platform's, its secrets in
		// reach, and the namespace deleted with the project. Every namespace
		// this function ever created carries the label, so nothing it made
		// is refused.
		if !namespaceBelongsTo(ns, projectName) {
			return fmt.Errorf("%w: namespace %s exists and is not project %s's (its %s label is %q)",
				ErrNamespaceNotProjects, name, projectName, labelProject, ns.Labels[labelProject])
		}
		// An existing namespace is relabelled rather than left alone. A
		// namespace is created once and every reconcile after that finds it,
		// so a level that were only written at creation would never reach an
		// installation that already has projects — which is every
		// installation upgrading into this.
		patch := client.MergeFrom(ns.DeepCopy())
		changed := false
		for key, value := range labels {
			if ns.Labels[key] == value {
				continue
			}
			if ns.Labels == nil {
				ns.Labels = map[string]string{}
			}
			ns.Labels[key] = value
			changed = true
		}
		if !changed {
			return nil
		}
		return c.Patch(ctx, ns, patch)
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
	if err := c.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

// claimEffects is what the claims an Environment reads do to it, gathered
// while their bindings are resolved: which of them bind nothing in a
// preview and why, and which of them constrain the workload — hold its pods
// up, or force a recreate on every deploy. Each is the provider's own
// declaration, recorded on the claim by its reconciler; this reconciler
// only acts on it and says so.
type claimEffects struct {
	// unboundInPreview names each claim that binds nothing in this preview
	// and the claim's own reason. The variables that read it are left out of
	// the pod, and the environment says why instead of failing.
	unboundInPreview []string
	// keepsPodsRunning names each claim whose binding holds the workload up.
	keepsPodsRunning []string
	// forcesRecreate names each claim whose resource can be attached once.
	forcesRecreate []string
	// unmountedInPreview names each volume claim that mounts nothing in
	// this preview and the claim's own reason — the volume's counterpart
	// to unboundInPreview.
	unmountedInPreview []string
	// unboundInStage names each claim this stage runs without, because its
	// own resource has to be created by hand at the provider first.
	unboundInStage []string
	// unboundHere names each service binding this environment reads none of,
	// whatever class of environment it is, and why: no environment of the
	// providing project admits a consumer of this class (#494), or the one
	// that does is rated below this environment's data class. Unlike the two
	// above it is not a preview's story — a production environment can be
	// refused a binding just as squarely — so it is said about every
	// environment.
	unboundHere []string
	// awaitingHere is how many of those bind nothing because the *providing*
	// project has not answered the request yet (#495), rather than because
	// it refused one. The sentence the environment carries is the claim's
	// either way; what differs is whose turn it is, and that is what the
	// condition's reason says — an environment waiting on a person is not a
	// broken environment.
	awaitingHere int
	// cas is the certificate authority each claim this environment reads
	// hands it, if any, and the binding Secret it is projected from. Every
	// workload the claim's variables reach mounts all of them; see
	// claimca.go for why the platform places the file rather than the
	// application (#456).
	cas []claimCA
}

// claimBinding is the binding Secret this environment reads a claim through.
// An empty name is a binding still to come, which the deploy waits for;
// without says the environment deploys without the claim, and the reason is on
// effects.
func claimBinding(
	claim *kitchenv1alpha1.ResourceClaim, env *kitchenv1alpha1.Environment, effects *claimEffects,
) (name string, without bool) {
	secretName := claim.Status.SecretName
	// A binding to another project's offering is resolved per class
	// of *this* environment rather than read off status.secretName,
	// and never through the preview mode (#494).
	//
	// Both halves of that matter. `shared` here means a preview
	// calls a running environment of the provider rather than a
	// resource of its own — it does not mean production's address,
	// which is exactly what a preview must not be handed on the
	// strength of a grant nobody made. And status.secretName is
	// only the first class that resolved, so reading it would send
	// production to the stage a preview was admitted to.
	if claim.Spec.Type == kitchenv1alpha1.ClaimTypeService {
		name, refusal := bindingForEnvironment(claim, env)
		if refusal != "" {
			note := claim.Name + ": " + refusal
			if !slices.Contains(effects.unboundHere, note) {
				effects.unboundHere = append(effects.unboundHere, note)
				if awaitingApproval(claim) {
					effects.awaitingHere++
				}
			}
			return "", true
		}
		secretName = name
	} else if env.Spec.Type == kitchenv1alpha1.EnvironmentPreview {
		switch mode := contract.PreviewMode(claim.Status.PreviewMode); {
		case mode.Isolated():
			// The preview reads its own branch's binding, and waits
			// for it the same way an unbound claim is waited for.
			secretName = ""
			for _, branch := range claim.Status.Branches {
				if branch.Environment == env.Name {
					secretName = branch.SecretName
				}
			}
			if secretName == "" {
				return "", false
			}
		case mode == contract.PreviewShared:
			// Production's own binding, because the claim asked for
			// exactly that by name.
		case mode == contract.PreviewNone:
			if !slices.Contains(effects.unboundInPreview, claim.Name+": "+claim.Status.PreviewReason) {
				effects.unboundInPreview = append(effects.unboundInPreview,
					claim.Name+": "+claim.Status.PreviewReason)
			}
			return "", true
		default:
			// The claim was bound by an operator that had not yet
			// resolved what previews get. Its reconciler writes the
			// mode on its next pass; nothing is guessed until then.
			return "", false
		}
	}
	if env.Spec.Type == kitchenv1alpha1.EnvironmentStage && !claim.StageReadsProduction(env.Name) {
		name, without := stageBinding(claim, env.Name)
		if without != "" {
			if !slices.Contains(effects.unboundInStage, without) {
				effects.unboundInStage = append(effects.unboundInStage, without)
			}
			return "", true
		}
		if name == "" {
			return "", false
		}
		secretName = name
	}
	return secretName, false
}

// stageBinding is the binding Secret of a stage's own resource: empty while
// there is none to read yet, which is waited for, or with the note saying why
// the stage runs without it.
func stageBinding(claim *kitchenv1alpha1.ResourceClaim, environment string) (secretName, without string) {
	stage := claim.Stage(environment)
	switch {
	case stage == nil:
		return "", ""
	case stage.SecretName == "" && stage.Reason == kitchenv1alpha1.ClaimStageUnavailable:
		return "", claim.Name + ": " + stage.Message
	}
	return stage.SecretName, ""
}

// resolveEnv is the environment a workload of this unit starts with, below
// the platform's own variables: the bindings this project has to other
// projects' offerings (#493), and then the Release's frozen env with every
// claim reference resolved through its binding secret. requeue=true means a
// referenced ResourceClaim has no binding for this environment yet: the
// claim is unbound, or a preview whose branch is still coming up, or a claim
// an older operator bound without saying what previews get.
//
// A preview reads what the claim's preview mode says it reads — its own
// branch, production's binding when the claim asked for shared, or nothing
// when the mode is none. The last is the one that must not look like a
// failure: the claim has said, on its status, why previews get nothing, and
// the environment deploys without the variable and carries that sentence on
// its ClaimsBound condition.
func (r *EnvironmentReconciler) resolveEnv(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	release *kitchenv1alpha1.Release,
	// appNS is where the binding Secrets are, which this needs because it
	// reads them: a binding that carries a certificate authority is mounted
	// as well as read, and which of them do is a fact about the Secret
	// rather than about the variable pointing at it (#456).
	appNS string,
) ([]corev1.EnvVar, claimEffects, bool, error) {
	isPreview := env.Spec.Type == kitchenv1alpha1.EnvironmentPreview
	effects := claimEffects{}
	// The bindings this project has to other projects' offerings come first,
	// so that a variable the project sets itself still wins — the same
	// ordering the platform's own variables take, and for the same reason.
	// They are the claims' rather than the Release's: where somebody else's
	// environment answers is a fact about the platform now rather than about
	// this commit, so a rollback calls the same offering (#493).
	out, unbound, awaiting, err := serviceBindingEnv(ctx, r.Client, env, env.Spec.ProjectRef.Name, appNS)
	if err != nil {
		return nil, effects, false, err
	}
	effects.unboundHere = unbound
	effects.awaitingHere = awaiting
	seen := map[string]bool{}
	// Separate from seen, which is settled before the preview switch below
	// has decided which binding this environment actually reads — and the
	// certificate is the binding's, not the claim's.
	mounted := map[string]bool{}
	for _, v := range release.Spec.ConfigSnapshot.Env {
		if !isPreview {
			v = v.ForEnvironment(env.Name)
		}
		switch {
		case v.FromResourceClaim != nil:
			claim := &kitchenv1alpha1.ResourceClaim{}
			key := types.NamespacedName{Namespace: env.Namespace, Name: v.FromResourceClaim.Name}
			if err := r.Get(ctx, key, claim); err != nil {
				if apierrors.IsNotFound(err) {
					return nil, effects, true, nil
				}
				return nil, effects, false, err
			}
			// A service claim never holds a deploy up. Which environment of
			// the provider this one may reach is another project's owners'
			// declaration (#494), so an unresolved binding is not a state
			// this environment is waiting through — the variable is left
			// out and the reason is said. Every other type is the release's
			// own dependency and is waited for.
			if claim.Status.SecretName == "" && claim.Spec.Type != kitchenv1alpha1.ClaimTypeService {
				return nil, effects, true, nil
			}
			if !seen[claim.Name] {
				seen[claim.Name] = true
				if claim.Status.KeepsPodsRunning {
					effects.keepsPodsRunning = append(effects.keepsPodsRunning, claim.Name)
				}
				if claim.Status.ForcesRecreate {
					effects.forcesRecreate = append(effects.forcesRecreate, claim.Name)
				}
			}
			secretName, without := claimBinding(claim, env, &effects)
			if without {
				continue
			}
			if secretName == "" {
				return nil, effects, true, nil
			}
			// The authority this binding hands over, mounted whether or not
			// anything reads the key: the binding names the path it is
			// mounted at, so a mount that depended on which keys a project
			// happened to select would let a URL name a file that is not
			// there.
			if !mounted[claim.Name] {
				mounted[claim.Name] = true
				ca, err := r.claimCAFor(ctx, appNS, claim.Name, secretName)
				if err != nil {
					return nil, effects, false, err
				}
				if ca != nil {
					effects.cas = append(effects.cas, *ca)
				}
			}
			out = append(out, corev1.EnvVar{
				Name: v.Name,
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
					Key:                  v.FromResourceClaim.Key,
				}},
			})
		case v.SecretRef != nil:
			out = append(out, corev1.EnvVar{
				Name: v.Name,
				ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: v.SecretRef.Name},
					Key:                  v.SecretRef.Key,
				}},
			})
		default:
			value := v.Value
			if isPreview && v.PreviewValue != "" {
				value = v.PreviewValue
			}
			out = append(out, corev1.EnvVar{Name: v.Name, Value: value})
		}
	}
	return out, effects, false, nil
}

// platformEnv is everything the platform tells an application about itself.
//
// PORT comes first because it is the one variable an application is expected
// to have read before it can serve anything at all: a buildpacks-built image
// starts whatever process the buildpack chose, and every buildpack's answer to
// "which port" is $PORT. A Dockerfile build that ignores it is unaffected —
// the value is the port the Service already routes to.
func platformEnv(
	kitchen *kitchenv1alpha1.Kitchen,
	projectName string,
	env *kitchenv1alpha1.Environment,
	release *kitchenv1alpha1.Release,
	publicURL string,
) []corev1.EnvVar {
	port := containerPort(release.Spec.ConfigSnapshot.Runtime)
	vars := []corev1.EnvVar{
		{Name: "PORT", Value: strconv.Itoa(int(port))},
	}
	if publicURL != "" {
		// Where this environment is published, which the application cannot
		// work out for itself: a preview's hostname carries a pull request
		// number nothing in the repository knows. It is what an OIDC client
		// builds its redirect URI from — the address half of what a
		// ResourceClaim of type oidcClient hands over — and what every
		// framework that needs to write an absolute link is asking for when
		// it demands a base URL.
		vars = append(vars, corev1.EnvVar{Name: "KITCHEN_URL", Value: publicURL})
	}
	return append(vars, telemetryEnv(kitchen, projectName, env)...)
}

// serviceEnv is where every service workload of this environment answers.
//
// Three variables per service, and each answers one question: the URL for
// anything speaking HTTP, and the host and the port separately for anything
// that is not — a database driver, a gRPC client, a queue. One variable
// carrying an authority would have made the platform pretend to know a
// protocol it was never told, and one carrying only a URL would have made
// every non-HTTP client parse it back apart.
//
// The list is the *Release's*, like everything else an environment
// materializes, and it excludes what this environment does not run: naming
// the address of a Service that was never created would be worse than
// naming nothing, since the application would resolve nothing and blame the
// network. A service is in a preview unless it said otherwise — see
// [v1alpha1.ProcessSpec.Previews] for why that default turns on the type.
func serviceEnv(
	env *kitchenv1alpha1.Environment,
	release *kitchenv1alpha1.Release,
	appNS string,
) []corev1.EnvVar {
	processes := release.Spec.ConfigSnapshot.Processes
	vars := make([]corev1.EnvVar, 0, len(processes)*3)
	for i := range processes {
		process := processes[i]
		if !process.Addressed() || !process.RunsIn(env.Spec.Type) {
			continue
		}
		prefix := kitchenv1alpha1.ServiceEnvPrefix(process.Name)
		vars = append(vars,
			corev1.EnvVar{Name: prefix, Value: ProcessAddress(env.Name, appNS, process)},
			corev1.EnvVar{Name: prefix + "_HOST", Value: ProcessServiceHost(env.Name, appNS, process.Name)},
			corev1.EnvVar{Name: prefix + "_PORT", Value: strconv.Itoa(int(process.Port))},
		)
	}
	return vars
}

// telemetryEnv is what the platform tells an application about itself: where
// the trace receiver is, and who is calling.
//
// This is the whole of Kitchen's tracing setup as far as an application is
// concerned. Every OpenTelemetry SDK reads these variables, so instrumenting
// an application is adding the SDK — there is no endpoint to look up, no
// collector to deploy, and no resource attributes to remember to set. The
// project and environment go in as attributes because the application has no
// way of knowing them and the trace view needs them to say where a span ran.
//
// Nothing is injected when the platform does not collect traces: an
// application pointed at an endpoint that refuses its exports would spend the
// rest of its life retrying them.
func telemetryEnv(
	kitchen *kitchenv1alpha1.Kitchen,
	projectName string,
	env *kitchenv1alpha1.Environment,
) []corev1.EnvVar {
	traces := kitchen.Spec.Observability.Traces
	endpoint := strings.TrimSpace(traces.Endpoint)
	if !traces.Enabled || endpoint == "" {
		return nil
	}
	// One service per project, not per environment: production and a preview
	// of the same application are the same service seen at two moments, and
	// splitting them would make every preview a new entry in the service list
	// that is never seen again. Which is which is an attribute — the one
	// semantic conventions define for exactly this.
	attributes := []string{
		"service.name=" + projectName,
		"kitchen.project=" + projectName,
		"kitchen.environment=" + env.Name,
		"deployment.environment.name=" + env.Name,
	}
	return []corev1.EnvVar{
		{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: endpoint},
		{Name: "OTEL_EXPORTER_OTLP_PROTOCOL", Value: "http/protobuf"},
		{Name: "OTEL_SERVICE_NAME", Value: projectName},
		{Name: "OTEL_RESOURCE_ATTRIBUTES", Value: strings.Join(attributes, ",")},
	}
}

// desiredReplicas is how many pods an Environment runs when it is not idling.
// Previews always run one; production runs what the Release was built with.
func desiredReplicas(env *kitchenv1alpha1.Environment, runtimeSpec kitchenv1alpha1.RuntimeSpec) int32 {
	if env.Spec.Type == kitchenv1alpha1.EnvironmentPreview || runtimeSpec.Replicas == nil {
		return 1
	}
	return *runtimeSpec.Replicas
}

// containerPort is the port the application listens on inside its pod.
func containerPort(runtimeSpec kitchenv1alpha1.RuntimeSpec) int32 {
	if runtimeSpec.Port == 0 {
		return defaultContainerPort
	}
	return runtimeSpec.Port
}

func (r *EnvironmentReconciler) applyDeployment(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	release *kitchenv1alpha1.Release,
	project *kitchenv1alpha1.Project,
	appNS string,
	labels map[string]string,
	podEnv []corev1.EnvVar,
	// cas are the certificate authorities of the claims this environment
	// reads, mounted into every workload of it (#456).
	cas []claimCA,
	// replicas is how many pods the environment runs when it is not idling
	// — the Release's count, or one where a volume it mounts attaches to
	// one pod at a time.
	replicas int32,
	// idles says KEDA owns the replica count on this Deployment, because the
	// environment is allowed to park at zero.
	idles bool,
	// recreate says a claim this environment reads provisions something that
	// can be attached to one pod at a time, so the old pod has to stop
	// before the new one starts — the claim's status.forcesRecreate, which
	// its provider declared, or a volume the web process mounts.
	recreate bool,
	// mounts are the web process's volume claims, mounted into its
	// container.
	mounts []mountedVolume,
	// init is what the web process prepares inside those volumes before its
	// own container starts: already validated, already rendered, and empty
	// for a project that declares none.
	init podInit,
) error {
	runtimeSpec := release.Spec.ConfigSnapshot.Runtime
	port := containerPort(runtimeSpec)

	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: env.Name, Namespace: appNS}}
	podLabels := webLabels(labels)
	// What the Secrets this workload reads did on this pass. It is filled in
	// by the mutation and read after it, so that a rotation is announced only
	// once the roll it caused has actually been written.
	var rotation secretRotation
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, deploy, func() error {
		deploy.Labels = podLabels
		// While the environment idles the replica count is left exactly as it
		// stands: KEDA is what parks the pods and what brings them back, and
		// writing a number here every reconcile would undo whichever it had
		// just set — including the zero the whole feature exists for. A
		// Deployment created in that state starts at the API server's default
		// of one and is scaled down as soon as it goes quiet.
		if !idles {
			deploy.Spec.Replicas = ptr.To(replicas)
		}
		// A workload that must not run twice does not get a rolling update:
		// the old pod stops before the new one starts. The cost is a gap in
		// serving during a deploy, and the project asked for it — the
		// alternative is a few seconds of its background loop running twice
		// against a shared store, which is not an error at the time. A claim
		// whose provider declares its resource attaches to one pod at a time
		// forces the same thing, for the same reason.
		//
		// Turning the declaration off puts the rolling update back, but only
		// then: writing the type unconditionally would clear the surge and
		// unavailability parameters the API server defaults onto it, so
		// every reconcile would differ from what it had just written and
		// update the Deployment for ever.
		switch {
		case runtimeSpec.Singleton || recreate:
			deploy.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
		case deploy.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType:
			deploy.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType}
		}
		// The selector is the environment label alone and stays that way: a
		// Deployment's selector is immutable, so narrowing it to the component
		// label an existing installation's Deployment was created without
		// would be a recreate rather than a rollout. It still matches these
		// pods; that it also matches a worker's costs nothing, because a
		// worker pod already carries a controller reference to its own
		// ReplicaSet and is never adopted. Anything that lists pods rather
		// than owning them needs the component label, not this one.
		deploy.Spec.Selector = &metav1.LabelSelector{
			MatchLabels: map[string]string{labelEnvironment: env.Name},
		}
		deploy.Spec.Template.Labels = podLabels
		// A registry that wanted a credential to push wants one to pull. The
		// build already put that docker config in this namespace, under a
		// name derived from the same Connection, so the Deployment only has
		// to name it — without which the pods sit in ImagePullBackOff while
		// every other part of the environment reads as healthy.
		//
		// A web process running an image this platform did not build pulls
		// with that image's own Connection instead, or with nothing where the
		// image is public: see pullcredentials.go, which is the one place
		// that question is answered.
		deploy.Spec.Template.Spec.ImagePullSecrets = pullSecretsFor(
			project, release.Spec.ConfigSnapshot.Processes, kitchenv1alpha1.WebProcessName)
		// The volume claims this process mounts, written every time so
		// that a claim taken away takes its mount with it.
		volumes, volumeMounts := podVolumes(mounts)
		deploy.Spec.Template.Spec.Volumes = volumes
		// How the web process starts. The arguments are the release's, and a
		// preview's are the preview override where the release declared one:
		// same commit, same artifact, different flags — which is the whole
		// point, since the artifact is built once and never rebuilt.
		//
		// Whether they replace the image's entrypoint or are handed to it
		// depends on what built the image: a buildpacks image is started by
		// its own launcher, and a command written in place of it runs where
		// no buildpack has put anything on PATH (#440).
		command, args := launchCommand(
			release.StrategyFor(kitchenv1alpha1.WebProcessName),
			runtimeSpec.Command, runtimeSpec.ArgsFor(env.Spec.Type))
		app := corev1.Container{
			Name: AppContainerName,
			// The Release is asked rather than read, so that every workload
			// of a unit resolves its image the same way. The web process
			// never has one of its own, so this is `spec.image` — but a
			// second spelling of "which image does this workload run" is how
			// the two answers come to differ.
			Image:        release.ImageFor(kitchenv1alpha1.WebProcessName),
			Command:      command,
			Args:         args,
			Ports:        []corev1.ContainerPort{{Name: "http", ContainerPort: port}},
			Env:          podEnv,
			Resources:    runtimeSpec.Resources,
			VolumeMounts: volumeMounts,
		}
		// Every environment is probed, whether or not the project declared a
		// health check: absent one it is a TCP connect to the container port,
		// which is a weaker claim than an HTTP 200 and a far better one than
		// the readiness nothing used to establish. Previews inherit the
		// check with the rest of the snapshot.
		applyProbes(&app, runtimeSpec.Health, port)
		// The posture the Release was snapshotted with, written whole every
		// time: a project that has withdrawn a constraint has to lose it
		// here, and a project that declared none still gets the platform's
		// default rather than whatever the image happens to be.
		applySecurityContext(&deploy.Spec.Template.Spec, &app, runtimeSpec.Security)
		deploy.Spec.Template.Spec.Containers = []corev1.Container{app}
		// The configuration files this release hands the web process, and the
		// digest of them. The digest is what makes a rollback restore the file
		// the release ran with rather than leaving it on disk for the next pod
		// to start: two releases differing only in a file's content otherwise
		// produce the same pod template and nothing restarts.
		files := configFilesOf(release, kitchenv1alpha1.WebProcessName)
		configFilesOnPod(&deploy.Spec.Template.Spec, env.Name, files)
		applyConfigFilesRevision(&deploy.Spec.Template.ObjectMeta, configFilesRevision(files))
		// The certificate authority of every claim this environment reads,
		// at the path its binding names. The web process gets them the way
		// every other workload of the unit does — a claim is the unit's, not
		// one workload's.
		claimCAsOnPod(&deploy.Spec.Template.Spec, cas)
		// The init container that prepares this process's volumes, last of
		// the pod's own shape and before the digest below — the plan is part
		// of the template, so a project that changes what it prepares rolls
		// the workload and the new steps run.
		volumeInitOnPod(&deploy.Spec.Template.Spec, init)
		// Last, over the template this mutation has just finished building: a
		// Secret reaches a pod as a variable, as an `envFrom` or as a mounted
		// file, and digesting the finished template covers every one of those
		// without three lists to keep in step with it.
		var err error
		rotation, err = stampSecretsRevision(ctx, r.Client, appNS, &deploy.Spec.Template)
		return err
	})
	if err != nil {
		return err
	}
	r.announceRotation(ctx, env, "", rotation, runtimeSpec.Singleton || recreate)
	return nil
}

func (r *EnvironmentReconciler) applyService(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	release *kitchenv1alpha1.Release,
	appNS string,
	labels map[string]string,
) error {
	port := containerPort(release.Spec.ConfigSnapshot.Runtime)
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: env.Name, Namespace: appNS}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, svc, func() error {
		svc.Labels = labels
		// The component label, not the environment label alone: every worker
		// and every scheduled run carries the latter too, and a worker has no
		// port to answer the application's on — so selecting on it made every
		// worker pod a backend of the URL that refused connections, and every
		// running cron pod one for as long as the run took.
		//
		// An installation upgrading into this narrows its Service before the
		// web pods that applyDeployment has just relabelled are ready, so the
		// endpoint set is briefly empty. That is one rollout, once, against a
		// Service that was serving a share of its traffic to processes that
		// refuse it.
		svc.Spec.Selector = map[string]string{
			labelEnvironment: env.Name,
			LabelComponent:   ComponentWeb,
		}
		svc.Spec.Ports = []corev1.ServicePort{{
			Name:       "http",
			Port:       servicePort,
			TargetPort: intstr.FromInt32(port),
		}}
		return nil
	})
	return err
}

// applyHTTPRoute publishes the Environment on the shared Gateway. Two things
// can stand between the Gateway and the application, and they compose:
//
//   - A gate turns the route into a protected one: traffic goes to the gate
//     instead, carrying the application's address in a header the Gateway sets,
//     so one gate serves every preview on the platform without knowing about
//     any of them in advance.
//   - An idling environment is addressed through the interceptor, which
//     cold-starts it. It replaces the application wherever the route would
//     otherwise name it — as the Gateway's backend on an open environment, and
//     as the gate's upstream on a protected one. Both keep the visitor's Host
//     header, which is how the interceptor knows which application a request
//     that arrived at it belongs to.
func (r *EnvironmentReconciler) applyHTTPRoute(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	appNS string,
	labels map[string]string,
	host string,
	gate *previewGateBackend,
	idle *idleBackend,
	// section is the Gateway listener to attach to. With edge TLS on, port 80
	// carries the redirect for the names HTTPS already answers for and nothing
	// else, so an application route that also bound there would serve the app
	// over cleartext.
	section *gatewayv1.SectionName,
	// domains adds the environment's verified custom hostnames and the extra
	// listeners they bind — each parentRef names its section explicitly, so
	// hostname intersection alone never puts a host on a listener it should
	// not serve from.
	domains domainRouting,
) error {
	// A route and a backend in different namespaces need the backend
	// namespace's permission, which is what a ReferenceGrant is. It is only
	// needed where the route itself names the other namespace: a gated route
	// reaches the interceptor through the gate, which is an ordinary
	// connection Gateway API has no say over.
	switch {
	case gate != nil:
		if err := r.allowBackendService(ctx, appNS, PlatformNamespace, gate.Service,
			referenceGrantName(appNS), PreviewGateName); err != nil {
			return err
		}
	case idle != nil:
		if err := r.allowBackendService(ctx, appNS, idle.Namespace, idle.Service,
			interceptorGrantName(appNS), interceptorComponentName); err != nil {
			return err
		}
	}

	route := &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: env.Name, Namespace: appNS}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, route, func() error {
		route.Labels = labels
		parents := []gatewayv1.ParentReference{{
			Name:        SharedGatewayName,
			Namespace:   ptr.To(gatewayv1.Namespace(PlatformNamespace)),
			SectionName: section,
		}}
		for _, extra := range domains.sections {
			if section != nil && extra == *section {
				continue
			}
			parents = append(parents, gatewayv1.ParentReference{
				Name:        SharedGatewayName,
				Namespace:   ptr.To(gatewayv1.Namespace(PlatformNamespace)),
				SectionName: ptr.To(extra),
			})
		}
		route.Spec.CommonRouteSpec = gatewayv1.CommonRouteSpec{ParentRefs: parents}
		route.Spec.Hostnames = append([]gatewayv1.Hostname{gatewayv1.Hostname(host)}, domains.hostnames...)

		// Where the application is reached: itself, or the interceptor that
		// wakes it. Whoever forwards the request last uses this address.
		application := upstreamAddress(appNS, env.Name, servicePort)
		applicationRef := gatewayv1.BackendObjectReference{
			Name: gatewayv1.ObjectName(env.Name),
			Port: ptr.To(gatewayv1.PortNumber(servicePort)),
		}
		if idle != nil {
			application = idle.Address()
			applicationRef = gatewayv1.BackendObjectReference{
				Name:      gatewayv1.ObjectName(idle.Service),
				Namespace: ptr.To(gatewayv1.Namespace(idle.Namespace)),
				Port:      ptr.To(gatewayv1.PortNumber(idle.Port)),
			}
		}

		rule := gatewayv1.HTTPRouteRule{
			BackendRefs: []gatewayv1.HTTPBackendRef{{
				BackendRef: gatewayv1.BackendRef{BackendObjectReference: applicationRef},
			}},
		}
		if gate != nil {
			rule.Filters = []gatewayv1.HTTPRouteFilter{{
				Type: gatewayv1.HTTPRouteFilterRequestHeaderModifier,
				RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{
					// Set, not Add: whatever the client sent under these
					// names is overwritten before the gate ever sees them.
					//
					// The project is the other half of what the gate needs:
					// the upstream says where to forward, and this says whose
					// preview it is, which is what turns "signed in" into "on
					// this project". The gate does not take it on trust — it
					// checks the route it arrived on really is this project's
					// (see previewgate.routedFor).
					Set: []gatewayv1.HTTPHeader{{
						Name:  previewgate.UpstreamHeader,
						Value: application,
					}, {
						Name:  previewgate.ProjectHeader,
						Value: env.Spec.ProjectRef.Name,
					}},
				},
			}}
			rule.BackendRefs = []gatewayv1.HTTPBackendRef{{
				BackendRef: gatewayv1.BackendRef{
					BackendObjectReference: gatewayv1.BackendObjectReference{
						Name:      gatewayv1.ObjectName(gate.Service),
						Namespace: ptr.To(gatewayv1.Namespace(PlatformNamespace)),
						Port:      ptr.To(gatewayv1.PortNumber(gate.Port)),
					},
				},
			}}
		}
		route.Spec.Rules = []gatewayv1.HTTPRouteRule{rule}
		return nil
	})
	return err
}

// allowBackendService grants one application namespace permission to route to
// one Service in another. It lives in the Service's namespace, because that is
// the side being asked, and it names the single Service — a cross-namespace
// reference is exactly as wide as it has to be. One grant covers every
// Environment of the application namespace that routes there.
//
// It outlives the Environments that needed it, like the application namespace
// itself does: a project whose previews are all closed will want it again on
// the next pull request.
func (r *EnvironmentReconciler) allowBackendService(
	ctx context.Context,
	appNS, backendNS, service, name, component string,
) error {
	grant := &gatewayv1beta1.ReferenceGrant{ObjectMeta: metav1.ObjectMeta{
		Name:      name,
		Namespace: backendNS,
	}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, grant, func() error {
		grant.Labels = map[string]string{
			labelComponentKey: component,
			labelManagedByKey: labelManagedByValue,
		}
		grant.Spec.From = []gatewayv1beta1.ReferenceGrantFrom{{
			Group:     gatewayv1.GroupName,
			Kind:      "HTTPRoute",
			Namespace: gatewayv1beta1.Namespace(appNS),
		}}
		grant.Spec.To = []gatewayv1beta1.ReferenceGrantTo{{
			Group: "",
			Kind:  "Service",
			Name:  ptr.To(gatewayv1beta1.ObjectName(service)),
		}}
		return nil
	})
	return err
}

// referenceGrantName and interceptorGrantName are stable per application
// namespace, so each grant is created once and found again by every
// Environment in it.
func referenceGrantName(appNS string) string {
	return PreviewGateName + "-" + appNS
}

func interceptorGrantName(appNS string) string {
	return interceptorComponentName + "-" + appNS
}

// deleteRoute takes an Environment off the Gateway.
func (r *EnvironmentReconciler) deleteRoute(ctx context.Context, appNS, name string) error {
	route := &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: appNS}}
	if err := r.Delete(ctx, route); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *EnvironmentReconciler) updateStatus(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	project *kitchenv1alpha1.Project,
	release *kitchenv1alpha1.Release,
	kitchen *kitchenv1alpha1.Kitchen,
	appNS string,
	host string,
	protected bool,
	// internal is a project published nowhere. The environment is otherwise
	// an ordinary one — it deploys, it becomes available, it is Ready — and
	// what changes here is the address: there is none, and the route
	// condition says why rather than reporting a route that failed.
	internal bool,
	// idleCond is the ScaleToZero condition to record, or nil on a platform
	// that idles nothing — where the condition would be the same line on every
	// Environment and say nothing.
	idleCond *metav1.Condition,
) (ctrl.Result, error) {
	scheme := platformScheme(kitchen)

	// What the last reconcile left, read before this one overwrites it. It is
	// the whole of how `environment.unhealthy` is edge-triggered: the
	// difference between these two and what is written below is the
	// transition, and a transition is the only thing worth announcing.
	wasPhase, wasRelease := env.Status.Phase, env.Status.ObservedRelease

	deploy := &appsv1.Deployment{}
	available := false
	parked := false
	if err := r.Get(ctx, types.NamespacedName{Namespace: appNS, Name: env.Name}, deploy); err == nil {
		for _, c := range deploy.Status.Conditions {
			if c.Type == appsv1.DeploymentAvailable && c.Status == corev1.ConditionTrue {
				available = true
			}
		}
		// While an environment idles the replica count belongs to the
		// autoscaler, so a zero here is its verdict and not the
		// reconciler's — which is exactly what makes it the signal to read.
		parked = deploy.Spec.Replicas != nil && *deploy.Spec.Replicas == 0
	}
	// Idle is "allowed to park, and parked", which is a different question
	// from the ScaleToZero condition's "allowed to park". It is what the
	// claim reconciler takes a preview's own backing services down on (#294),
	// and the Deployment watch is what refreshes it.
	env.Status.Idle = parked && idleCond != nil && idleCond.Status == metav1.ConditionTrue

	// The release the workload ran until now stops being current here. The
	// spec writers (auto-promotion, the API) record the move themselves with
	// cause and caller; this records the ones nobody did — kubectl on the
	// spec, or a writer whose status update was lost. RecordReleaseMove
	// skips a move whose entry already exists.
	if outgoing := env.Status.ObservedRelease; outgoing != release.Name {
		env.RecordReleaseMove(outgoing, kitchenv1alpha1.ReleaseMoveSuperseded, "")
	}

	// Empty for an internal project, which is published at no address at all
	// — the same emptiness a refused preview's status carries, and read the
	// same way by everything downstream: the git report, the dashboard and
	// `kitchen envs` each say what the blank means rather than showing one.
	env.Status.URL = ""
	if !internal {
		env.Status.URL = fmt.Sprintf("%s://%s", scheme, host)
	}
	env.Status.ObservedRelease = release.Name
	// Live is the Deployment's availability, which is its ready replicas,
	// which is the readiness probe applyDeployment writes. That chain is why
	// the probes are worth having: before them this number said the process
	// had started, and the platform reported a health it had never checked.
	if available {
		env.Status.Phase = kitchenv1alpha1.EnvironmentLive
	} else {
		env.Status.Phase = kitchenv1alpha1.EnvironmentDeploying
	}

	setCond := func(condType string, status metav1.ConditionStatus, reason, message string) {
		meta.SetStatusCondition(&env.Status.Conditions, metav1.Condition{
			Type:               condType,
			Status:             status,
			Reason:             reason,
			Message:            message,
			ObservedGeneration: env.Generation,
		})
	}
	if internal {
		setCond(condRouteProgrammed, metav1.ConditionFalse, ReasonInternalProject,
			"this project's spec.exposure is internal: no route, no hostname and no certificate. "+
				"The environment runs and is reachable inside the cluster at its own Service; "+
				"set the project's exposure to public to publish it")
	} else {
		setCond(condRouteProgrammed, metav1.ConditionTrue, "Applied", "HTTPRoute applied")
	}
	recordScaleToZero(env, idleCond)
	switch {
	// A preview of an internal project is not published, so it is neither
	// gated nor open — the condition would answer a question nobody can ask
	// of it, and "anyone with the URL can reach this preview" would be a
	// sentence about a URL that does not exist.
	case internal:
		meta.RemoveStatusCondition(&env.Status.Conditions, condPreviewProtected)
	case protected:
		setCond(condPreviewProtected, metav1.ConditionTrue, "GatedByPlatformLogin",
			fmt.Sprintf("requests are gated behind platform login at %s", previewGateHost(kitchen)))
	case env.Spec.Type == kitchenv1alpha1.EnvironmentPreview:
		setCond(condPreviewProtected, metav1.ConditionFalse, ReasonPreviewPublic,
			"spec.previews.protected is off for this Project: anyone with the URL can reach this preview")
	default:
		// Production environments are public by definition; the condition
		// would only ever be noise on them.
		meta.RemoveStatusCondition(&env.Status.Conditions, condPreviewProtected)
	}
	// A workload that cannot start says so here, in the kubelet's own words
	// plus the constraints it was started with. Without it the only account
	// of a container the kubelet refused is on a pod nobody looks at, and of
	// one that starts and dies, nothing at all beyond CrashLoopBackOff.
	//
	// It is asked whether or not the web Deployment is available, because a
	// refused *worker* is refused while the URL answers perfectly well — and
	// a release rolling out behind pods still serving the last one is exactly
	// where a refusal would otherwise go unmentioned (#393).
	reason, refusal, refused := r.startFailure(
		ctx, env, appNS, release.Spec.ConfigSnapshot, available)
	env.Status.Refusal = refused
	switch {
	case refused != nil:
		// Degraded, not Deploying: nothing here is going to change on its
		// own, and Degraded is what the git deployment status reports as a
		// failure and what the dashboard paints red. It is the same verdict
		// a failed deploy task gets, for the same reason.
		env.Status.Phase = kitchenv1alpha1.EnvironmentDegraded
		setCond(condWorkloadAvailable, metav1.ConditionFalse, reason, refusal)
		setCond(condReady, metav1.ConditionFalse, reason, refusal)
	case available:
		setCond(condWorkloadAvailable, metav1.ConditionTrue, "DeploymentAvailable", "workload is available")
		setCond(condReady, metav1.ConditionTrue, "Reconciled", "environment is live")
	case refusal != "":
		setCond(condWorkloadAvailable, metav1.ConditionFalse, reason, refusal)
		setCond(condReady, metav1.ConditionFalse, reason, refusal)
	default:
		setCond(condWorkloadAvailable, metav1.ConditionFalse, "DeploymentUnavailable", "workload is not available yet")
		setCond(condReady, metav1.ConditionFalse, "WorkloadPending", "waiting for workload to become available")
	}

	r.reportDeployStatus(ctx, env, project, release, protected)
	r.recordHealthEdge(ctx, env, wasPhase, wasRelease, readyMessage(env))

	if err := r.Status().Update(ctx, env); err != nil {
		return ctrl.Result{}, err
	}
	if !available || refused != nil {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	return ctrl.Result{}, nil
}

// recordHealthEdge announces an environment that has just stopped being
// healthy, and only the transition into it (issue #77).
//
// Two shapes count, and between them they are what "went unhealthy on its own"
// means:
//
//   - it went **Degraded**, which on this platform is a deploy task that
//     failed — the migration that did not run;
//   - it was **Live** and stopped being available *while running the release
//     it was already running*. The release check is what keeps an ordinary
//     deploy quiet: an environment rolling out a new release is unavailable
//     for a moment on purpose, and nobody wants to hear about it.
//
// It is recorded rather than notified: the activity feed is where every
// account of what the platform did goes, and internal/notify reads that feed.
// A subscription is what turns it into somebody's afternoon.
func (r *EnvironmentReconciler) recordHealthEdge(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	wasPhase kitchenv1alpha1.EnvironmentPhase,
	wasRelease string,
	why string,
) {
	now := env.Status.Phase
	if now == wasPhase {
		return
	}
	degraded := now == kitchenv1alpha1.EnvironmentDegraded
	stalled := wasPhase == kitchenv1alpha1.EnvironmentLive &&
		now != kitchenv1alpha1.EnvironmentLive &&
		wasRelease == env.Status.ObservedRelease
	if !degraded && !stalled {
		return
	}
	if why == "" {
		why = "the environment is no longer healthy"
	}
	r.Activity.Record(ctx, clickhouse.Event{
		Type:        clickhouse.EventEnvironmentUnhealthy,
		Project:     env.Spec.ProjectRef.Name,
		Environment: env.Name,
		Release:     env.Status.ObservedRelease,
		Message:     fmt.Sprintf("%s is %s: %s", env.Name, strings.ToLower(string(now)), why),
	})
}

// readyMessage is why an environment is not ready, in the words the Ready
// condition already put there.
func readyMessage(env *kitchenv1alpha1.Environment) string {
	if condition := meta.FindStatusCondition(env.Status.Conditions, condReady); condition != nil {
		return condition.Message
	}
	return ""
}

// reportDeployStatus posts the deployment — and a preview's URL, onto its
// pull request — back to the git provider, and records what it said in
// status.gitReport so the next reconcile stays quiet unless something moved.
// It is called with the status already in its final shape and before it is
// written, so the report and the status it describes land together.
func (r *EnvironmentReconciler) reportDeployStatus(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	project *kitchenv1alpha1.Project,
	release *kitchenv1alpha1.Release,
	protected bool,
) {
	revision, ok := r.revisionOf(ctx, env, release)
	if !ok {
		// Without the commit there is nothing to report against: the
		// Build the Release came from is gone, or was never named.
		return
	}

	state := deploymentStateFor(env.Status.Phase)
	// A report that repeats the last one is not posted. The comparison
	// carries the empty error, so a report that failed last time is retried
	// on the next pass rather than remembered as done — and it carries the
	// description, because since #597 that is what was *said* rather than a
	// restatement of the state. A failure whose reason has changed (the
	// missing Secret is created, and the container is then refused for a
	// second cause) is a new thing to say about the same commit, and
	// suppressing it would leave the pull request on the first cause for ever
	// while the dashboard, which reads the conditions, moved on.
	candidate := &kitchenv1alpha1.GitReport{
		Revision:    revision.SHA,
		State:       string(state),
		URL:         env.Status.URL,
		Description: deploymentDescription(env, state),
	}
	if candidate.Matches(env.Status.GitReport) {
		return
	}

	env.Status.GitReport = r.git().reportEnvironment(
		ctx, project, env, revision, state, protected, env.Status.GitReport)
}

// revisionOf is the commit an Environment is running: the Release names the
// Build, and the Build names the commit.
func (r *EnvironmentReconciler) revisionOf(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	release *kitchenv1alpha1.Release,
) (kitchenv1alpha1.GitRevision, bool) {
	if release.Spec.BuildRef.Name == "" {
		return kitchenv1alpha1.GitRevision{}, false
	}
	build := &kitchenv1alpha1.Build{}
	key := types.NamespacedName{Namespace: env.Namespace, Name: release.Spec.BuildRef.Name}
	if err := r.Get(ctx, key, build); err != nil {
		return kitchenv1alpha1.GitRevision{}, false
	}
	if build.Spec.Git.SHA == "" {
		return kitchenv1alpha1.GitRevision{}, false
	}
	return build.Spec.Git, true
}

// previewGateUnavailableMessage explains a preview that asked to be gated on a
// platform with no gate to route it through. The workload is deployed either
// way — it is the URL that is withheld, and only until the platform can
// protect it.
const previewGateUnavailableMessage = "the Project asks for protected previews, but the platform runs no " +
	"forward-auth gate (spec.auth.enabled and spec.auth.previewGate.enabled on the Kitchen object). " +
	"No route is published: set spec.previews.protected=false on the Project to serve this preview openly."

// unpublished records an environment the platform will not publish, and why.
// The workloads it materialized stay: publishing is the part that is refused,
// so it is the route, the URL and the cold start that are withheld.
func (r *EnvironmentReconciler) unpublished(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	refusal *publishRefusal,
) (ctrl.Result, error) {
	env.Status.Phase = kitchenv1alpha1.EnvironmentPending
	env.Status.URL = ""
	// An environment with no route has nothing that could cold-start it, so it
	// is not idling and does not report on it.
	recordScaleToZero(env, nil)
	conditions := []metav1.Condition{
		{Type: condRouteProgrammed, Status: metav1.ConditionFalse, Reason: refusal.reason, Message: refusal.message},
		{Type: condReady, Status: metav1.ConditionFalse, Reason: refusal.reason, Message: refusal.message},
	}
	if refusal.previewProtected {
		conditions = append(conditions, metav1.Condition{
			Type: condPreviewProtected, Status: metav1.ConditionFalse,
			Reason: refusal.reason, Message: refusal.message,
		})
	}
	for _, condition := range conditions {
		condition.ObservedGeneration = env.Generation
		meta.SetStatusCondition(&env.Status.Conditions, condition)
	}
	if err := r.Status().Update(ctx, env); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: refusal.requeue}, nil
}

// recordClaimsBound puts on the Environment which of its claims bind nothing
// here, and why, in the claims' own words. It is only ever False: an
// environment for which every claim binds carries no condition, because that
// is the ordinary case and not worth a line on every object.
//
// Two different facts share it. What a *preview* gets is the provider's
// declaration and the claim's own choice; what any environment gets from a
// binding to another project's offering is the providing project's
// environment owners' declaration (#494), and that one refuses a production
// environment as readily as a preview. The reason says which is being read.
func recordClaimsBound(env *kitchenv1alpha1.Environment, effects claimEffects) {
	if len(effects.unboundInPreview) == 0 && len(effects.unmountedInPreview) == 0 &&
		len(effects.unboundHere) == 0 && len(effects.unboundInStage) == 0 {
		meta.RemoveStatusCondition(&env.Status.Conditions, condClaimsBound)
		return
	}
	var parts []string
	previews := len(effects.unboundInPreview) > 0 || len(effects.unmountedInPreview) > 0
	if len(effects.unboundInPreview) > 0 {
		parts = append(parts, "deployed without the variables read from "+strings.Join(effects.unboundInPreview, "; "))
	}
	if len(effects.unmountedInPreview) > 0 {
		parts = append(parts, "deployed without the volume of "+strings.Join(effects.unmountedInPreview, "; "))
	}
	if previews && env.Spec.Type == kitchenv1alpha1.EnvironmentPreview {
		parts = append(parts, "The claim binds nothing in a preview environment, by its provider's "+
			"declaration and the claim's own choice")
	}
	// A service binding this environment reads none of. It is a different
	// sentence from the two above because it is a different fact: not what a
	// preview gets, but who the *providing* project's environment owners
	// admit — and it is said about a production environment just as readily.
	if len(effects.unboundHere) > 0 {
		parts = append(parts, "deployed without the address of "+strings.Join(effects.unboundHere, "; "))
	}
	if len(effects.unboundInStage) > 0 {
		parts = append(parts, "deployed without the variables read from "+strings.Join(effects.unboundInStage, "; "))
	}
	reason := "NothingForPreviews"
	switch {
	case previews && env.Spec.Type != kitchenv1alpha1.EnvironmentPreview, len(effects.unboundInStage) > 0:
		reason = ReasonNothingForStage
	case !previews:
		// Refused, or merely not answered yet. The two are one sentence to
		// the reader and two different things to whoever has to act: a
		// request nobody has answered is somebody's turn rather than a
		// refusal, and the screens draw it as such off exactly this reason
		// (#495).
		reason = ReasonNotAdmittedHere
		if effects.awaitingHere > 0 && effects.awaitingHere == len(effects.unboundHere) {
			reason = ReasonAwaitingApproval
		}
	}
	meta.SetStatusCondition(&env.Status.Conditions, metav1.Condition{
		Type:               condClaimsBound,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            strings.Join(parts, ". "),
		ObservedGeneration: env.Generation,
	})
}

// awaitingDeployTasks is the whole of what a blocked deploy does: it says so,
// on the Environment, and comes back later.
//
// Nothing was applied on the way here, which is the point — the previous
// release's Deployment, Service, workers and route are exactly as they were,
// so it keeps serving. What moves is the account of it: the task rows, the
// two conditions, the phase, and the deployment status on the commit.
//
// A failed task is Degraded rather than Deploying, and that is the one place
// this feature is legible without opening anything: Degraded is what the git
// deployment status reports as a failure and what the dashboard paints red.
// A deploy that is merely waiting is Deploying, because it is.
func (r *EnvironmentReconciler) awaitingDeployTasks(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	project *kitchenv1alpha1.Project,
	release *kitchenv1alpha1.Release,
	tasks deployTaskOutcome,
) (ctrl.Result, error) {
	// Recorded before the status is overwritten, because the de-duplication
	// is what the status still holds from the previous pass.
	r.recordRuns(ctx, env, tasks.statuses)
	env.Status.Processes = mergeProcessStatuses(env.Status.Processes, tasks.statuses)

	wasPhase, wasRelease := env.Status.Phase, env.Status.ObservedRelease
	env.Status.Phase = kitchenv1alpha1.EnvironmentDeploying
	if tasks.failed {
		env.Status.Phase = kitchenv1alpha1.EnvironmentDegraded
	}
	for _, condition := range []metav1.Condition{
		{Type: condDeployTasks, Status: metav1.ConditionFalse, Reason: tasks.reason, Message: tasks.message},
		{Type: condReady, Status: metav1.ConditionFalse, Reason: tasks.reason, Message: tasks.message},
	} {
		condition.ObservedGeneration = env.Generation
		meta.SetStatusCondition(&env.Status.Conditions, condition)
	}
	// The pull request hears about it too, and hears "failure" for a failed
	// task: a preview whose migration did not run is exactly the deploy
	// somebody is waiting on a green tick for.
	r.reportDeployStatus(ctx, env, project, release,
		env.Spec.Type == kitchenv1alpha1.EnvironmentPreview && project.Spec.Previews.IsProtected())
	r.recordHealthEdge(ctx, env, wasPhase, wasRelease, tasks.message)

	if err := r.Status().Update(ctx, env); err != nil {
		return ctrl.Result{}, err
	}
	// After the verdict is written down, and only then. A refused run's Job
	// is still holding a pod the kubelet will not start, and nothing else in
	// the platform ends it: the next release would find it there, and with
	// `kubectl delete job` the only way out, which is precisely what #391
	// was. Deleting it first would risk a lost status update leaving a run
	// recorded as running with no Job behind it — which starts the migration
	// again.
	for _, name := range tasks.refusedJobs {
		r.deleteRefusedJob(ctx, appNamespace(env.Spec.ProjectRef.Name), name)
	}
	if tasks.failed {
		// Nothing about a failed run changes on its own. The next move is a
		// build, a rollback or a retry, and each of those wakes this
		// reconciler; the interval is only so that a Job somebody repaired by
		// hand is noticed.
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

// releaseOf is the Release this environment runs, and the two ways there is
// not one. A nil release means the reconcile is over and the returned result
// and error are its answer.
//
// The two are one step because they are one question asked of two different
// states, and only one of them is a fault. An environment declared before
// anything deployed into it (#491) *has* no release and is not waiting for a
// missing object — there is nothing to materialize and nothing is wrong. An
// environment naming a release that is not there is the fault the second
// branch has always reported.
func (r *EnvironmentReconciler) releaseOf(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
) (*kitchenv1alpha1.Release, ctrl.Result, error) {
	if env.Spec.ReleaseRef.Name == "" {
		return nil, ctrl.Result{}, r.awaitingDeployment(ctx, env)
	}
	release := &kitchenv1alpha1.Release{}
	key := types.NamespacedName{Namespace: env.Namespace, Name: env.Spec.ReleaseRef.Name}
	if err := r.Get(ctx, key, release); err != nil {
		result, err := r.notReady(ctx, env, "ReleaseMissing", err)
		return nil, result, err
	}
	return release, ctrl.Result{}, nil
}

// awaitingDeployment is the answer for an environment nothing has deployed
// into: Pending, with a Ready condition saying what it is waiting for.
//
// It is deliberately not notReady. That one is for something that went wrong
// and retries every fifteen seconds; this is a declared environment doing
// exactly what it should, and the thing it waits for — a build promoting a
// release here — writes spec.releaseRef, which wakes this reconciler on its
// own. A requeue would only be a clock ticking against a state that never
// changes by itself.
func (r *EnvironmentReconciler) awaitingDeployment(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
) error {
	env.Status.Phase = kitchenv1alpha1.EnvironmentPending
	meta.SetStatusCondition(&env.Status.Conditions, metav1.Condition{
		Type:   condReady,
		Status: metav1.ConditionFalse,
		Reason: ReasonAwaitingDeployment,
		Message: "nothing has been deployed into this environment yet: " +
			"it holds its declarations until a build promotes a release here",
		ObservedGeneration: env.Generation,
	})
	return r.Status().Update(ctx, env)
}

// notReady records a Ready=False condition with the given reason and retries.
func (r *EnvironmentReconciler) notReady(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	reason string,
	cause error,
) (ctrl.Result, error) {
	env.Status.Phase = kitchenv1alpha1.EnvironmentPending
	meta.SetStatusCondition(&env.Status.Conditions, metav1.Condition{
		Type:               condReady,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            cause.Error(),
		ObservedGeneration: env.Generation,
	})
	if err := r.Status().Update(ctx, env); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
}

// mapClaimToEnvironments enqueues every Environment of a claim's project. A
// claim binding, or its reconciler resolving what previews get, is what
// unblocks an environment waiting on it — and a declaration that holds pods
// up has to reach an environment that is already running.
func (r *EnvironmentReconciler) mapClaimToEnvironments(ctx context.Context, obj client.Object) []ctrl.Request {
	claim, ok := obj.(*kitchenv1alpha1.ResourceClaim)
	if !ok {
		return nil
	}
	environments := &kitchenv1alpha1.EnvironmentList{}
	if err := r.List(ctx, environments, client.InNamespace(claim.Namespace)); err != nil {
		logf.FromContext(ctx).Error(err, "could not list environments after a claim change")
		return nil
	}
	requests := make([]ctrl.Request, 0, len(environments.Items))
	for i := range environments.Items {
		if environments.Items[i].Spec.ProjectRef.Name != claim.Spec.ProjectRef.Name {
			continue
		}
		requests = append(requests, ctrl.Request{NamespacedName: types.NamespacedName{
			Namespace: environments.Items[i].Namespace, Name: environments.Items[i].Name,
		}})
	}
	return requests
}

// AppNamespace is the namespace a project's workloads run in. It is exported
// for the API, which joins per-namespace telemetry back to project names.
func AppNamespace(projectName string) string {
	return appNamespace(projectName)
}

func appNamespace(projectName string) string {
	// Spelled in previewgate, because the preview gate checks a route's
	// project header against the namespace of the address it is told to
	// forward to. A second spelling here would be the two of them agreeing
	// only until one of them was renamed.
	return previewgate.AppNamespace(projectName)
}

// projectOf is the environment's project, with the environment's own type
// brought into step with that project on the way past. A nil project means
// the reconcile is over and the returned result and error are its answer —
// a project that is not there yet is a state the environment reports, not a
// failure.
//
// The two are one step because they are one question. An Environment's type
// is derived from its project's promotion pipeline and from nothing else, so
// the moment the project is in hand is the moment the type can be checked,
// and every path past here reads a type that is already right.
//
// **The correction is here for the upgrade.** Before #490 every non-preview
// environment was created `production` whatever rung of the pipeline it was,
// and the generated hostname follows the type — so an installation already
// running a staged pipeline has two environments claiming production's host.
// Correcting that only when somebody next deploys would leave a pipeline
// nobody deploys to colliding forever. Correcting it moves where an existing
// stage answers, which is the visible break this fix is, and it is recorded
// as a transition for that reason.
//
// A preview's type is never re-derived: it belongs to a pull request rather
// than to a rung, and no pipeline names it.
func (r *EnvironmentReconciler) projectOf(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
) (*kitchenv1alpha1.Project, ctrl.Result, error) {
	project := &kitchenv1alpha1.Project{}
	key := types.NamespacedName{Namespace: env.Namespace, Name: env.Spec.ProjectRef.Name}
	if err := r.Get(ctx, key, project); err != nil {
		result, err := r.notReady(ctx, env, "ProjectMissing", err)
		return nil, result, err
	}
	if err := r.reconcileType(ctx, env, project); err != nil {
		return nil, ctrl.Result{}, err
	}
	return project, ctrl.Result{}, nil
}

// reconcileType writes the type the project's pipeline says this environment
// is: `production` for the one environment production deployments land on,
// `stage` for every other durable environment. It is the same derivation the
// build controller creates an environment with (EnvironmentTypeFor), read
// here in the one place that runs whether or not anybody deploys.
func (r *EnvironmentReconciler) reconcileType(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	project *kitchenv1alpha1.Project,
) error {
	if env.Spec.Type == kitchenv1alpha1.EnvironmentPreview {
		return nil
	}
	want := EnvironmentTypeFor(project, env.Name)
	if want == env.Spec.Type {
		return nil
	}
	from := env.Spec.Type
	// Before the type moves, because the type is what every claim is read by:
	// an environment that stopped being production first would be handed an
	// empty database on the next pass.
	if want == kitchenv1alpha1.EnvironmentStage {
		if err := r.keepReadingProduction(ctx, env); err != nil {
			return err
		}
	}
	if err := r.Audit.Record(ctx, audit.Transition{
		Object:     env,
		Kind:       audit.KindEnvironment,
		Controller: actorEnvironmentController,
		Project:    project.Name,
		Reason: fmt.Sprintf("environment %s is a %s environment of %s, not a %s one: its generated hostname follows",
			env.Name, want, project.Name, from),
		Details: map[string]any{"type": string(want), "previousType": string(from)},
	}); err != nil {
		return err
	}
	env.Spec.Type = want
	return r.Update(ctx, env)
}

// hostname computes the environment's generated host, and each type answers
// somewhere else: production gets the project slug, a promotion stage gets
// its own name under it, and a preview gets <project>-pr-<n>.
//
// The stage case is #490. Every non-preview environment used to take
// projectHost, so a project with a `staging` stage and a `production` stage
// applied two HTTPRoutes into one namespace claiming one hostname — a
// conflict Gateway API resolves by rule age, which is to say silently.
func hostname(projectName string, env *kitchenv1alpha1.Environment, baseDomain string) string {
	switch {
	case env.Spec.Type == kitchenv1alpha1.EnvironmentPreview && env.Spec.Preview != nil:
		return fmt.Sprintf("%s-pr-%d.%s", projectName, env.Spec.Preview.PullRequest, baseDomain)
	case env.Spec.Type == kitchenv1alpha1.EnvironmentStage:
		return fmt.Sprintf("%s.%s", stageHostLabel(projectName, env.Name), baseDomain)
	}
	return projectHost(projectName, baseDomain)
}

// stageHostLabel is the label a stage environment publishes under: its own
// name, prefixed with the project's where it does not already carry it.
//
// The prefix is not cosmetic. Environment names are the project admin's to
// choose and two projects may each call a rung `staging`, so a host built
// from the environment's name alone would collide across projects — which is
// the bug this fixes, moved rather than fixed. The dedupe is: an environment
// named `shop-staging` is published at `shop-staging`, not at
// `shop-shop-staging`, which is the conventional name and the one the
// pipeline's own environments are created with.
// EnvironmentHostLabel is the label an environment of this project publishes
// under, in front of the base domain: the project's own name for production,
// and the stage's name under the project's for a stage.
//
// It is exported for the API, which has to know the address a *declared*
// environment would claim before the environment exists — a name whose
// generated hostname is one the platform already serves, or one shaped like
// another project's preview, is refused at the name the way a project's is
// (#423). A preview is not asked about here: its label is derived from a pull
// request number nothing declares.
func EnvironmentHostLabel(projectName, envName string, envType kitchenv1alpha1.EnvironmentType) string {
	if envType == kitchenv1alpha1.EnvironmentStage {
		return stageHostLabel(projectName, envName)
	}
	return projectName
}

func stageHostLabel(projectName, envName string) string {
	if strings.HasPrefix(envName, projectName+"-") {
		return envName
	}
	return projectName + "-" + envName
}

// projectHost is where a project's production environment is published, and
// it is derived rather than observed: it follows from the project's name and
// the platform's base domain, so it is knowable before the Environment
// exists. That is what lets an oidcClient claim register a working redirect
// URI for production on a project that has never been deployed — which it has
// to, since the deployment is waiting on the claim's binding.
func projectHost(projectName, baseDomain string) string {
	return fmt.Sprintf("%s.%s", projectName, baseDomain)
}

func childLabels(projectName string, env *kitchenv1alpha1.Environment) map[string]string {
	return map[string]string{
		labelProject:       projectName,
		labelEnvironment:   env.Name,
		labelEnvironmentNS: env.Namespace,
		labelManagedByKey:  labelManagedByValue,
	}
}

// webLabels are the environment's child labels plus the one that says these
// pods are the web process — the counterpart to processLabels, which adds the
// process name to the same base. A copy rather than a mutation: the base map
// is what every other child of the environment is labelled with, workers
// included, and a web component label reaching them would put them straight
// back behind the Service.
func webLabels(base map[string]string) map[string]string {
	labels := make(map[string]string, len(base)+1)
	for key, value := range base {
		labels[key] = value
	}
	labels[LabelComponent] = ComponentWeb
	return labels
}

// mapChildToEnvironment enqueues the owning Environment for a labeled child.
func (r *EnvironmentReconciler) mapChildToEnvironment(_ context.Context, obj client.Object) []ctrl.Request {
	labels := obj.GetLabels()
	name, ok := labels[labelEnvironment]
	if !ok {
		return nil
	}
	ns, ok := labels[labelEnvironmentNS]
	if !ok {
		return nil
	}
	return []ctrl.Request{{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}}
}

// mapDomainToEnvironment enqueues the Environment a Domain routes to, so its
// route gains and loses the hostname with the Domain rather than on the next
// unrelated reconcile.
func (r *EnvironmentReconciler) mapDomainToEnvironment(_ context.Context, obj client.Object) []ctrl.Request {
	domain, ok := obj.(*kitchenv1alpha1.Domain)
	if !ok || domain.Spec.EnvironmentRef.Name == "" {
		return nil
	}
	return []ctrl.Request{{NamespacedName: types.NamespacedName{
		Namespace: domain.Namespace, Name: domain.Spec.EnvironmentRef.Name,
	}}}
}

// mapPlatformToEnvironments enqueues every Environment when the platform
// configuration changes.
//
// Routing follows the Kitchen object — the base domain, whether there is a gate
// to protect previews with, whether environments may idle to zero — and a live
// Environment has nothing else that would reconcile it again. Without this, a
// platform switch would only reach the environments that happened to change
// after it was flipped.
func (r *EnvironmentReconciler) mapPlatformToEnvironments(ctx context.Context, _ client.Object) []ctrl.Request {
	environments := &kitchenv1alpha1.EnvironmentList{}
	if err := r.List(ctx, environments); err != nil {
		logf.FromContext(ctx).Error(err, "could not list environments after a platform change")
		return nil
	}
	requests := make([]ctrl.Request, 0, len(environments.Items))
	for _, env := range environments.Items {
		requests = append(requests, ctrl.Request{NamespacedName: types.NamespacedName{
			Namespace: env.Namespace, Name: env.Name,
		}})
	}
	return requests
}

// mapSecretToEnvironments enqueues every environment running in the namespace
// a Secret has just changed in, so a rotated value rolls the workloads that
// read it instead of waiting for the next unrelated reconcile.
//
// It matches on the namespace rather than on the Secret's name or labels
// because a workload reads more than the project's own secrets: a claim's
// binding is a Secret the claim's provider writes, and a variable may name any
// Secret in the application namespace. Which of them this environment actually
// reads is the digest's question, not this one's — a reconcile it did not need
// costs a comparison.
func (r *EnvironmentReconciler) mapSecretToEnvironments(
	ctx context.Context,
	obj client.Object,
) []ctrl.Request {
	namespace := obj.GetNamespace()
	// Nothing an application pod reads lives in the platform namespace: the
	// project's secrets are mirrored out of it, and the platform's own are
	// nobody's environment.
	if namespace == "" || namespace == PlatformNamespace {
		return nil
	}
	environments := &kitchenv1alpha1.EnvironmentList{}
	if err := r.List(ctx, environments); err != nil {
		logf.FromContext(ctx).Error(err, "could not list environments after a secret changed",
			"namespace", namespace)
		return nil
	}
	requests := make([]ctrl.Request, 0, len(environments.Items))
	for i := range environments.Items {
		env := &environments.Items[i]
		if appNamespace(env.Spec.ProjectRef.Name) != namespace {
			continue
		}
		requests = append(requests, ctrl.Request{NamespacedName: types.NamespacedName{
			Namespace: env.Namespace, Name: env.Name,
		}})
	}
	return requests
}

// SetupWithManager sets up the controller with the Manager.
func (r *EnvironmentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&kitchenv1alpha1.Environment{}).
		// The Secrets an application reads — the project's own, a claim's
		// binding, anything a variable names. Nothing about the Environment
		// changes when one is set or rotated, so without this the pods
		// reading it would keep the value they started with until something
		// else caused a reconcile.
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.mapSecretToEnvironments)).
		Watches(&appsv1.Deployment{}, handler.EnqueueRequestsFromMapFunc(r.mapChildToEnvironment)).
		// A run finishing is the event this feature is about, and a Job is
		// where it lands. Both carry the environment label the mapper reads,
		// because the CronJob stamps it on the Jobs it creates.
		Watches(&batchv1.CronJob{}, handler.EnqueueRequestsFromMapFunc(r.mapChildToEnvironment)).
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(r.mapChildToEnvironment)).
		Watches(&kitchenv1alpha1.Kitchen{}, handler.EnqueueRequestsFromMapFunc(r.mapPlatformToEnvironments)).
		Watches(&kitchenv1alpha1.Domain{}, handler.EnqueueRequestsFromMapFunc(r.mapDomainToEnvironment)).
		Watches(&kitchenv1alpha1.ResourceClaim{}, handler.EnqueueRequestsFromMapFunc(r.mapClaimToEnvironments)).
		Named("environment").
		Complete(r)
}
