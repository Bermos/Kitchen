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

package v1alpha1

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EnvironmentType says what an Environment is for, and where it is
// published: the project's production environment, a rung of its promotion
// pipeline on the way there, or an ephemeral preview of one pull request.
// +kubebuilder:validation:Enum=production;stage;preview
type EnvironmentType string

// The middle value is #490, and it is not decoration. It was
// `production | preview` alone, so every rung of a staged pipeline was typed
// `production` whatever the stage was called — and since the generated
// hostname follows the type, a project with a `staging` stage and a
// `production` stage applied two HTTPRoutes into one namespace claiming one
// hostname, a conflict Gateway API resolves by rule age. A stage answers at a
// hostname of its own; the derivation is the environment reconciler's
// hostname(), and which rung is which is EnvironmentTypeFor.
const (
	// EnvironmentProduction is where a project's production deployments end
	// up: the last stage of its pipeline, or its only environment when it
	// declares none. It is published at <project>.<baseDomain>.
	EnvironmentProduction EnvironmentType = "production"
	// EnvironmentStage is every other durable environment of a project: a
	// rung of the pipeline before the last one, and anything the pipeline
	// no longer names. An artifact passes through it on the way to
	// production, and it is published under its own name at
	// <project>-<stage>.<baseDomain> rather than under the project's.
	EnvironmentStage EnvironmentType = "stage"
	// EnvironmentPreview is one pull request's environment, created and
	// deleted by the platform with the request, published at
	// <project>-pr-<n>.<baseDomain>.
	EnvironmentPreview EnvironmentType = "preview"
)

// EnvironmentTypes is every class of environment, in the order the platform
// reads them: what a consumer environment can be, and so what an
// environment's owners choose from when they say who may bind here.
func EnvironmentTypes() []EnvironmentType {
	return []EnvironmentType{EnvironmentProduction, EnvironmentStage, EnvironmentPreview}
}

// EnvironmentServes is what this environment offers *outward*: which classes
// of consumer environment may bind to an offering it serves (#494).
//
// It is the environment owners' declaration, like Requirements, DataClass and
// Criticality beside it, and for the same reason — what an environment is
// worth, and who it will answer, is not the deploying team's to say. The
// deploying team chooses beneath the ceiling its owners set and cannot raise
// it.
//
// The struct exists rather than a bare list on the spec because `serves` is
// the question and `consumers` is the first of its answers; an offering that
// later wants to say *what* it serves as well as *whom* has somewhere to say
// it.
type EnvironmentServes struct {
	// Consumers are the classes of consumer environment admitted here: a
	// production environment of another project, a stage of one, a preview
	// of one.
	//
	// **Absent or empty serves nothing.** An environment nobody has rated
	// must not be one that whoever deploys into it can point previews at —
	// the same safe default Owners already takes, and the reason a claim
	// that resolves to an unrated environment is refused with the sentence
	// that would permit it rather than quietly binding to production.
	// +optional
	// +kubebuilder:validation:MaxItems=3
	Consumers []EnvironmentType `json:"consumers,omitempty"`
}

// Admits reports whether an environment of class `consumer` may bind to an
// offering this environment serves. An environment that declares no `serves`
// admits nobody, which is the whole of the default.
func (e *Environment) Admits(consumer EnvironmentType) bool {
	if e == nil || e.Spec.Serves == nil {
		return false
	}
	for _, admitted := range e.Spec.Serves.Consumers {
		if admitted == consumer {
			return true
		}
	}
	return false
}

// ServedConsumers is the classes this environment admits, in the platform's
// own order rather than the order they were written — so that two
// environments declaring the same thing read the same everywhere, and an
// audit record of a change is a change.
func (e *Environment) ServedConsumers() []EnvironmentType {
	if e == nil || e.Spec.Serves == nil {
		return nil
	}
	var out []EnvironmentType
	for _, class := range EnvironmentTypes() {
		if e.Admits(class) {
			out = append(out, class)
		}
	}
	return out
}

// PreviewInfo links a preview Environment to its pull request.
type PreviewInfo struct {
	// +kubebuilder:validation:Minimum=1
	PullRequest int32 `json:"pullRequest"`

	// +kubebuilder:validation:MinLength=1
	Branch string `json:"branch"`

	// ForkRepo names the repository the pull request's head lives in, set
	// only when that is not the project's own — so a preview carrying it is a
	// preview of somebody else's code, and says so on the object rather than
	// leaving it to be inferred from a branch name (#422). A preview like
	// this exists at all only because the project set `previews.forks: full`.
	// +optional
	ForkRepo string `json:"forkRepo,omitempty"`
}

// EnvironmentRequirements is the bar this environment sets: a policy bundle,
// pinned by digest, that an artifact's attested evidence is judged against
// before a release may land here.
//
// The digest is the point. A bundle named by digest cannot drift under a
// decision that cited it, which is what makes every verdict reproducible:
// the same bundle, the same evidence, the same answer, however much later
// the question is asked again. Evaluation reads the attestations attached
// to the artifact — never a live check at promotion time.
type EnvironmentRequirements struct {
	// BundleDigest names the policy bundle by its sha256, in the
	// `sha256:<64 hex>` form every artifact digest already uses. Anything
	// else is refused at admission.
	// +kubebuilder:validation:Pattern=`^sha256:[a-f0-9]{64}$`
	BundleDigest string `json:"bundleDigest"`

	// Parameters reach the policy as input.parameters: the owner's tuning of
	// the bundle's rules — which gate to require, a severity ceiling —
	// without a bundle of their own for every environment.
	// +optional
	Parameters map[string]string `json:"parameters,omitempty"`
}

// ReleaseReference names the Release an Environment runs.
//
// It is LocalObjectReference's shape with one deliberate difference: the name
// may be empty. An Environment declared through the API before anything
// deployed into it has no release to name, and a reference type whose name is
// required cannot say so — every write of it would be refused at admission
// for a field the object legitimately does not have yet.
//
// Every reader asks it the same question it always did, `spec.releaseRef.name`,
// and the places that can meet an environment running nothing already compare
// that name against the empty string.
type ReleaseReference struct {
	// Name is the Release, empty on an environment nothing has deployed into.
	// +optional
	Name string `json:"name,omitempty"`
}

// PauseReason says why a preview is paused: the platform found it stale, or
// somebody asked.
// +kubebuilder:validation:Enum=Stale;Requested
type PauseReason string

const (
	// PauseStale is a preview the platform paused because nothing was
	// deployed to it for `spec.previews.pauseAfter` on the Kitchen object
	// (#656).
	PauseStale PauseReason = "Stale"
	// PauseRequested is a preview somebody paused through the API.
	PauseRequested PauseReason = "Requested"
)

// EnvironmentPause is a preview taken off the air without being torn down
// (#656): its workloads at zero, its scheduled jobs suspended, its dedicated
// backing services parked — and, the half that matters to everybody else on
// the platform, its Release no longer protected from release retention.
//
// It is a declaration on the spec rather than an observation on the status
// because two different writers make it, the platform's sweep and a person,
// and both say the same thing: stop running this. The environment reconciler
// is what carries it out, and the build that next routes a release to the
// preview is what takes it away.
type EnvironmentPause struct {
	// Reason is why: `Stale` when the platform's sweep found nothing deployed
	// for the configured period, `Requested` when somebody asked.
	Reason PauseReason `json:"reason"`

	// By names who paused it: the API caller, or the sweep.
	// +optional
	By string `json:"by,omitempty"`

	// At is when it was paused.
	At metav1.Time `json:"at"`
}

// EnvironmentSpec defines a running instance of a Release with a URL.
// Rollback is changing ReleaseRef to an older Release.
//
// Only a preview can be paused: production and the stages of a pipeline are
// what a project is for, and taking one off the air is a rollback or a
// deletion, never a quiet pause.
// +kubebuilder:validation:XValidation:rule="!has(self.paused) || (has(self.type) && self.type == 'preview')",message="only a preview environment can be paused"
type EnvironmentSpec struct {
	ProjectRef LocalObjectReference `json:"projectRef"`

	// PolicyEnvironmentRef binds this runtime environment to an instance-wide
	// policy environment. When unset, this environment's own governance fields
	// remain authoritative for backward compatibility.
	// +optional
	PolicyEnvironmentRef *LocalObjectReference `json:"policyEnvironmentRef,omitempty"`

	// +kubebuilder:default=production
	Type EnvironmentType `json:"type,omitempty"`

	// ReleaseRef names the Release this environment runs, and it is the one
	// reference on the platform that may be empty: an Environment can now be
	// declared before anything has deployed into it (#491), and a declared
	// one has no release until its first build promotes one here. That is
	// why it is a ReleaseReference rather than the LocalObjectReference
	// every other reference is — a name that must be there is exactly what
	// LocalObjectReference means, and this one need not be.
	//
	// Empty is therefore a state and not a fault: the environment reports
	// AwaitingDeployment and materializes nothing, which is the read the
	// dashboard's "nothing deployed yet" comes from.
	// +optional
	ReleaseRef ReleaseReference `json:"releaseRef,omitempty"`

	// Required when Type is preview.
	// +optional
	Preview *PreviewInfo `json:"preview,omitempty"`

	// Paused takes a preview off the air without tearing it down (#656):
	// every workload at zero, scheduled jobs suspended, dedicated backing
	// services parked, and its Release no longer kept by release retention
	// on its account. The objects stay, so resuming while the Release still
	// exists is a scale-up rather than a rebuild.
	//
	// The platform sets it on a preview nothing has been deployed to for
	// `spec.previews.pauseAfter` on the Kitchen object; a person sets it
	// through the API. A new commit routed to the preview clears it, and so
	// does resuming through the API. Absent is an ordinary running preview.
	// +optional
	Paused *EnvironmentPause `json:"paused,omitempty"`

	// Owners name who may change this environment's Requirements. Entries
	// use the AccessSubject vocabulary: the issuer's `sub`, or an email
	// address — a value containing `@` is read as one, matched
	// case-insensitively and honoured only for a token whose address is
	// verified. Platform operators always may.
	//
	// This list is segregation of duties written as a schema: the team that
	// deploys into an environment holds project roles, the people who decide
	// what it demands are named here, and neither grants the other. An empty
	// or absent list leaves the requirements to the platform's operators
	// alone — the safe default, since an environment nobody owns must not be
	// one whoever deploys into it can lower the bar of.
	// +optional
	Owners []string `json:"owners,omitempty"`

	// Serves is who may bind to an offering this environment serves: the
	// classes of consumer environment admitted here (#494). Absent serves
	// nothing, which is the safe default and not a gap — see
	// [EnvironmentServes]. It is the owners' declaration and travels on the
	// same owner-gated endpoint as the requirements below.
	// +optional
	Serves *EnvironmentServes `json:"serves,omitempty"`

	// Requirements is what an artifact must bring in order to land here,
	// declared by the environment's owners rather than by the project that
	// deploys into it. Absent means this environment declares no bar, which
	// is every environment's starting state and exactly today's behaviour.
	// +optional
	Requirements *EnvironmentRequirements `json:"requirements,omitempty"`

	// DataClass is the highest sensitivity class of data this environment is
	// rated to hold — its ceiling, not a label on its contents. At promotion
	// the policy engine refuses a project whose class exceeds it (rule
	// dataclass-le-environment), which includes a classified project landing
	// on an environment nobody has rated. Absent means unclassified,
	// surfaced as such and never defaulted. Like requirements, it is the
	// owners' declaration rather than the deploying team's, and it is
	// written through the same owner-gated endpoint.
	// +optional
	DataClass DataClass `json:"dataClass,omitempty"`

	// Residency declares where this environment's data is located — a
	// region or jurisdiction in the operator's own vocabulary ("CH",
	// "eu-central-1"). It is declared, not observed: the platform runs in
	// the one cluster it is installed into and cannot see past it, so this
	// records the answer the institution is accountable for. Absent falls
	// back to the platform default on the Kitchen object, and reads as
	// "unknown" in the inventory when neither is set. Provisioned resources
	// record their *actual* placement separately, on the claim's status.
	// +optional
	Residency string `json:"residency,omitempty"`

	// Criticality is how much it matters that *this environment* keeps
	// working, which is a different question from how much the project
	// matters. A critical project's preview environments are not critical
	// functions, and a nonCritical project may own the staging environment
	// four teams integrate against. Absent means undesignated: a production
	// environment then reads its project's designation and a preview reads
	// nothing, derived rather than written — see [EffectiveContinuity].
	//
	// It is declared here by the environment's owners, through the same
	// owner-gated endpoint as the bar and the data class, and for the same
	// reason: what an environment is worth is not the deploying team's to
	// say.
	// +optional
	Criticality Criticality `json:"criticality,omitempty"`

	// RTO is how long this environment may be unavailable before the
	// institution's tolerance is breached — a Go duration of whole hours and
	// minutes. It is the threshold the environment.rto-at-risk signal fires
	// against, so setting it changes what wakes somebody up.
	// +optional
	RTO Tolerance `json:"rto,omitempty"`

	// RPO is how much of this environment's data may be lost. Carried,
	// mapped and reachable by policy; nothing alerts on it yet, because the
	// platform observes no recovery points.
	// +optional
	RPO Tolerance `json:"rpo,omitempty"`
}

// EnvironmentPhase is the coarse lifecycle summary of an Environment.
// +kubebuilder:validation:Enum=Pending;Deploying;Live;Degraded;Terminating;Paused
type EnvironmentPhase string

const (
	EnvironmentPending     EnvironmentPhase = "Pending"
	EnvironmentDeploying   EnvironmentPhase = "Deploying"
	EnvironmentLive        EnvironmentPhase = "Live"
	EnvironmentDegraded    EnvironmentPhase = "Degraded"
	EnvironmentTerminating EnvironmentPhase = "Terminating"
	// EnvironmentPaused is a preview carrying spec.paused that the reconciler
	// has taken off the air (#656). It is neither healthy nor failing: it is
	// what somebody, or the platform's staleness sweep, asked for.
	EnvironmentPaused EnvironmentPhase = "Paused"
)

// ReleaseMoveReason is how an Environment moved off a Release.
// +kubebuilder:validation:Enum=promoted;rolledBack;superseded
type ReleaseMoveReason string

const (
	// ReleaseMovePromoted: a fresh build's Release was auto-promoted over it.
	ReleaseMovePromoted ReleaseMoveReason = "promoted"
	// ReleaseMoveRolledBack: the Environment retreated to an older Release.
	ReleaseMoveRolledBack ReleaseMoveReason = "rolledBack"
	// ReleaseMoveSuperseded: another Release replaced it outside those two
	// flows — a manual move forward through the API, or a direct spec edit.
	ReleaseMoveSuperseded ReleaseMoveReason = "superseded"
)

// ReleaseHistoryEntry is one completed stint of a Release being current on
// this Environment: which Release, when it held the spec, and how and by whom
// it stopped being current.
type ReleaseHistoryEntry struct {
	// +kubebuilder:validation:MinLength=1
	Release string `json:"release"`

	// From is when the Release became current.
	From metav1.Time `json:"from"`

	// To is when it stopped being current.
	To metav1.Time `json:"to"`

	Reason ReleaseMoveReason `json:"reason"`

	// By names who caused the move: the API caller, or the Build whose
	// Release was promoted. Empty for moves made directly on the spec.
	// +optional
	By string `json:"by,omitempty"`
}

// MaxReleaseHistory bounds status.history; the timeline needs recency,
// not an archive.
const MaxReleaseHistory = 10

// GitReport is what the platform last told the git provider about this
// Environment: the deploy status on the commit's deployment, and the pull
// request comment carrying the preview URL.
//
// It is bookkeeping, in the same spirit as a Project's webhook ID: an
// Environment reconciles far more often than it changes, and without a record
// of what was already said, every pass would post the same deployment status
// again. Repeating a report is only ever noise — never a second deploy — so
// nothing here is load-bearing beyond keeping the platform quiet.
type GitReport struct {
	// Revision is the commit the report was about.
	// +optional
	Revision string `json:"revision,omitempty"`

	// State reported for the deployment, in the provider-neutral vocabulary
	// (in_progress, success, failure, inactive).
	// +optional
	State string `json:"state,omitempty"`

	// URL published with the report.
	// +optional
	URL string `json:"url,omitempty"`

	// Description is the line published beside the deployment: the sentence
	// the reader actually reads, rather than the state's name.
	//
	// It is recorded because it is the only part of a report that is not a
	// function of the three fields above. A failed deploy carries the reason
	// the platform had at the time (#597), and a reason that changes — the
	// missing Secret is created and the container is then refused for a
	// second cause — is a different thing said about the same commit in the
	// same state at the same URL. Without this the first sentence would stand
	// on the pull request for ever while the dashboard, which reads the
	// conditions directly, moved on to the second.
	// +optional
	Description string `json:"description,omitempty"`

	// CommentID is the provider-side ID of the pull request comment the
	// platform keeps up to date, so the next report rewrites that comment
	// instead of hunting for it — or appending a second one.
	// +optional
	CommentID string `json:"commentID,omitempty"`

	// Error is why the last attempt did not land, empty when it did. A
	// provider that refuses the report is recorded here and nowhere else:
	// posting is commentary on a deployment, never a condition of it.
	// +optional
	Error string `json:"error,omitempty"`

	// At is when the last attempt ran.
	// +optional
	At *metav1.Time `json:"at,omitempty"`
}

// Matches reports whether a report says the same thing about the same commit
// as the one already posted. The comment ID and timestamp are deliberately
// not compared: they are how the report was delivered, not what it said.
//
// The description is compared, because since #597 it is what was said rather
// than a restatement of the state: two failures of one commit under two
// different causes are two reports, and suppressing the second would leave the
// pull request on the first cause permanently.
func (g *GitReport) Matches(other *GitReport) bool {
	if g == nil || other == nil {
		return false
	}
	return g.Revision == other.Revision &&
		g.State == other.State &&
		g.URL == other.URL &&
		g.Description == other.Description &&
		g.Error == other.Error
}

// RescanPhase is where one environment stands in the continuous
// re-evaluation pass.
// +kubebuilder:validation:Enum=Scanning;Evaluated;Failed
type RescanPhase string

const (
	// RescanScanning: a scanner pod is in flight over the deployed artifact.
	RescanScanning RescanPhase = "Scanning"
	// RescanEvaluated: the scan finished, its findings were signed onto the
	// artifact, and the environment's bar was re-run over them. Verdict says
	// what came out — including "blocked", which is a completed pass and not
	// a failed one.
	RescanEvaluated RescanPhase = "Evaluated"
	// RescanFailed: the pass could not be made. The scanner did not run, the
	// artifact carries no bill of materials to match against, the findings
	// could not be read back. Nothing is known either way, which is a
	// different thing from knowing the release is fine — the same distinction
	// a quality gate keeps between Completed and Failed.
	RescanFailed RescanPhase = "Failed"
)

// EnvironmentRescanStatus is what the last re-evaluation of this environment's
// deployed release found.
//
// Every field is about one (environment, release, moment) triple. A release
// that moves resets it: the answer was about the artifact that was running,
// and carrying it forward onto a new one would be reporting a scan that never
// happened.
type EnvironmentRescanStatus struct {
	// Phase is where the pass stands.
	// +optional
	Phase RescanPhase `json:"phase,omitempty"`

	// Release is the release that was scanned, and Artifact the
	// repository@digest it deploys. Both are recorded because a release can
	// be deleted and the digest is what the evidence is attached to.
	// +optional
	Release string `json:"release,omitempty"`
	// +optional
	Artifact string `json:"artifact,omitempty"`

	// JobName is the scanner Job in the application's namespace while one is
	// in flight. It is the sweep's own bookkeeping and is left behind after a
	// pass so that a person can look at what happened before the Job's TTL
	// collects it.
	// +optional
	JobName string `json:"jobName,omitempty"`

	// StartedAt and FinishedAt time-stamp the scan itself. FinishedAt is what
	// the sweep counts the interval from, so a scan that never finishes
	// delays the next one rather than doubling it.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

	// DataSnapshot identifies the vulnerability database the findings were
	// produced against. It is the field that makes a scan reproducible: the
	// same artifact matched against the same snapshot yields the same
	// findings, and a decision that cannot name its snapshot can only be
	// repeated, never reproduced.
	// +optional
	DataSnapshot string `json:"dataSnapshot,omitempty"`

	// Findings is how many the scanner reported, after the platform's
	// normalization. Zero with an Evaluated phase means a clean scan; zero
	// with a Failed one means nothing was scanned.
	// +optional
	Findings int32 `json:"findings,omitempty"`

	// Verdict, UnmetRules and DecisionID are the re-evaluation's outcome and
	// the way back to the stored decision that holds its whole input.
	// +optional
	Verdict string `json:"verdict,omitempty"`
	// +optional
	// +listType=atomic
	UnmetRules []string `json:"unmetRules,omitempty"`
	// +optional
	DecisionID string `json:"decisionID,omitempty"`

	// Message is the one line a person reads.
	// +optional
	Message string `json:"message,omitempty"`
}

// EnvironmentStatus defines the observed state of an Environment.
type EnvironmentStatus struct {
	// +optional
	Phase EnvironmentPhase `json:"phase,omitempty"`

	// Primary URL the Environment is reachable at.
	// +optional
	URL string `json:"url,omitempty"`

	// Release the running workload was last reconciled to.
	// +optional
	ObservedRelease string `json:"observedRelease,omitempty"`

	// History of Releases that stopped being current, newest first.
	// +optional
	// +kubebuilder:validation:MaxItems=10
	History []ReleaseHistoryEntry `json:"history,omitempty"`

	// GitReport is what was last posted back to the git provider about this
	// Environment. Absent on a platform that reports nothing — a source
	// connection without the statusChecks capability.
	// +optional
	GitReport *GitReport `json:"gitReport,omitempty"`

	// Rescan is where the continuous re-evaluation pass (#134) keeps its
	// place: what it last scanned, against which vulnerability database, and
	// what the environment's own bar said about the result. It is the
	// sweep's working state as much as its answer — the sweep is stateless
	// between passes and reads its next move off this.
	// +optional
	Rescan *EnvironmentRescanStatus `json:"rescan,omitempty"`

	// Processes is what the reconciler last saw of this environment's workers
	// and scheduled jobs: how many replicas are ready, when each schedule
	// last fired, and — the field the feature lives or dies on — the most
	// recent run that failed. A CronJob whose pods fail silently is the
	// classic way this disappoints, so the failure is carried on the object
	// the project page and the API already read.
	// +optional
	// +listType=map
	// +listMapKey=name
	Processes []ProcessStatus `json:"processes,omitempty"`

	// Idle says this Environment is parked: it is allowed to scale to zero,
	// and the autoscaler has taken its web Deployment to no pods at all.
	//
	// It is observed, not decided. The ScaleToZero condition says the
	// environment *may* idle; this says it *is* idling, which is a different
	// question and the one the claim reconciler acts on — a preview nobody
	// has visited takes its dedicated backing services down with it (#294),
	// and this field is the signal it does that on. The Deployment watch is
	// what refreshes it, so the transition costs no polling.
	// +optional
	Idle bool `json:"idle,omitempty"`

	// ResumedAt is when a pause last came off this preview (#656), whoever
	// took it off: a resume, a push, a redeploy or a move through the API, or
	// a promotion applying.
	//
	// It is one of the instants the staleness clock runs from, beside the last
	// deploy and the newest build of the pull request. Without it a preview
	// resumed on its old release would still read as a week stale, and the
	// next sweep would pause it again within minutes. Every writer that
	// clears spec.paused sets it first, so the sweep never sees a preview
	// whose pause is off and whose clock has not restarted.
	// +optional
	ResumedAt *metav1.Time `json:"resumedAt,omitempty"`

	// Refusal is the workload of this environment whose container the kubelet
	// will not create, and what it said about it (#391, #393).
	//
	// It is the operator's half of a fault the developer reads as a
	// condition: which pod carries the refusal, and which container of it.
	// The condition says what happened in the words of whoever deployed the
	// thing; this says where to go and look, and is what the dashboard shows
	// behind operator mode.
	//
	// Absent is the normal state and means what it says: no pod of this
	// environment's long-running workloads is waiting under a reason it can
	// never leave. A run's pod is never here — a deploy task's refusal is on
	// its own row and gates the deploy, and a scheduled run's is on its row
	// and in the activity feed.
	// +optional
	Refusal *WorkloadRefusalStatus `json:"refusal,omitempty"`

	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// WorkloadRefusalStatus is one container of an environment that the kubelet
// refused to create, as the platform observed it.
//
// Every field is somebody else's word, kept verbatim. The message in
// particular is the kubelet's own — "container has runAsNonRoot and image has
// non-numeric user (node), cannot verify user is non-root" — because it names
// the field and the image, which is the whole diagnosis and more than anything
// above it knows.
type WorkloadRefusalStatus struct {
	// Workload is which of the unit's workloads was refused, in the name the
	// project wrote: `web` for the web process, the process's own name
	// otherwise.
	// +optional
	Workload string `json:"workload,omitempty"`

	// Pod is the pod carrying the refusal. One of them is the whole
	// diagnosis: the refusal is of the pod *spec*, so every replica of that
	// workload is refused for the same reason and with the same fix.
	// +optional
	Pod string `json:"pod,omitempty"`

	// Container is the container the kubelet would not create, which is the
	// application's own except where an init container was refused first.
	// +optional
	Container string `json:"container,omitempty"`

	// Reason is the kubelet's waiting reason: `CreateContainerConfigError`,
	// `InvalidImageName`, `ImagePullBackOff` once it has persisted, and the
	// rest of the list in the operator's pod_refusal.go.
	// +optional
	Reason string `json:"reason,omitempty"`

	// Message is what the kubelet said, with its reason in front.
	// +optional
	Message string `json:"message,omitempty"`
}

// FindProcessStatus returns this Environment's status for the named process,
// or nil.
func (e *Environment) FindProcessStatus(name string) *ProcessStatus {
	for i := range e.Status.Processes {
		if e.Status.Processes[i].Name == name {
			return &e.Status.Processes[i]
		}
	}
	return nil
}

// IsPaused reports whether this environment is a preview somebody, or the
// platform, has paused (#656). The type is asked as well as the field: the CRD
// refuses a pause on anything but a preview, and a reader must not be the one
// place that honours one written before that rule existed.
func (e *Environment) IsPaused() bool {
	return e != nil && e.Spec.Paused != nil && e.Spec.Type == EnvironmentPreview
}

// Parked reports whether this environment's own backing services may go down
// with it: it is idling at zero under the autoscaler, or it is paused. The
// claim reconciler parks a preview's dedicated resources on this (#294) — a
// paused preview is parked for longer and for a different reason, and what it
// does to the database behind it is the same.
func (e *Environment) Parked() bool {
	return e != nil && (e.Status.Idle || e.IsPaused())
}

// CurrentSince is when the Release this environment runs became current: where
// the newest history entry's stint ended, or the environment's creation when
// it has never moved. It is the clock a preview's staleness runs from (#656),
// together with the newest build of its pull request.
func (e *Environment) CurrentSince() time.Time {
	if len(e.Status.History) > 0 {
		return e.Status.History[0].To.Time
	}
	return e.CreationTimestamp.Time
}

// QuietSince is when this preview last showed a sign of somebody working on
// it that the environment itself records: the later of CurrentSince and the
// last time a pause came off it. The newest build of its pull request is the
// third instant, and it is the sweep's to add, since it lives on another
// object.
func (e *Environment) QuietSince() time.Time {
	since := e.CurrentSince()
	if e.Status.ResumedAt != nil && e.Status.ResumedAt.After(since) {
		since = e.Status.ResumedAt.Time
	}
	return since
}

// RecordReleaseMove prepends a history entry for the Release the Environment
// is moving off. The stint began where the previous one ended — or at the
// Environment's creation for the first. It reports whether it recorded
// anything: the newest entry already naming the outgoing Release means
// another writer got there first (the spec writer and the environment
// reconciler both call this for the same move), and an empty outgoing name
// means there is no stint to close.
func (e *Environment) RecordReleaseMove(outgoing string, reason ReleaseMoveReason, by string) bool {
	if outgoing == "" {
		return false
	}
	history := e.Status.History
	if len(history) > 0 && history[0].Release == outgoing {
		return false
	}
	from := e.CreationTimestamp
	if len(history) > 0 {
		from = history[0].To
	}
	history = append([]ReleaseHistoryEntry{{
		Release: outgoing,
		From:    from,
		To:      metav1.Now(),
		Reason:  reason,
		By:      by,
	}}, history...)
	if len(history) > MaxReleaseHistory {
		history = history[:MaxReleaseHistory]
	}
	e.Status.History = history
	return true
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Project",type=string,JSONPath=`.spec.projectRef.name`
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.url`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Environment is the Schema for the environments API.
type Environment struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   EnvironmentSpec   `json:"spec,omitempty"`
	Status EnvironmentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// EnvironmentList contains a list of Environment.
type EnvironmentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Environment `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Environment{}, &EnvironmentList{})
}
