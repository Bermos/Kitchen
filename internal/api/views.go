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

package api

import (
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/access"
	"github.com/Bermos/Kitchen/internal/attestation"
)

// The API answers in its own shapes rather than in raw custom resources.
// Clients get a stable contract that says nothing about Kubernetes, and the
// operator gets the freedom to change how a resource is stored without
// breaking the UI. Names are the platform's own vocabulary: a Release is
// referenced by name, never by "spec.releaseRef.name".

type conditionView struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	// Severity is how much attention this condition's current state
	// deserves — `error`, `warning`, `info` or `none` — which is not
	// something `status` says. It is always present, and
	// internal/api/conditions.go is where it is decided.
	Severity           string    `json:"severity"`
	Reason             string    `json:"reason,omitempty"`
	Message            string    `json:"message,omitempty"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

// previewCapacityView is the preview ceiling (#294) as a project reports it:
// what is live, what the ceiling is, and which pull requests are waiting on a
// slot. `max` is 0 for a project with no ceiling at all.
type previewCapacityView struct {
	Live int32 `json:"live"`
	Max  int32 `json:"max"`
	// Refused are the pull requests that asked for a preview at the ceiling,
	// oldest first. Nothing is queued: each gets its preview on its next
	// push once a slot is free, which is what the dashboard says next to
	// this list.
	Refused []refusedPreviewView `json:"refused,omitempty"`
}

// refusedPreviewView is one such pull request.
type refusedPreviewView struct {
	PullRequest int32     `json:"pullRequest"`
	Commit      string    `json:"commit,omitempty"`
	At          time.Time `json:"at"`
}

func newPreviewCapacityView(status *kitchenv1alpha1.PreviewCapacityStatus) *previewCapacityView {
	if status == nil {
		return nil
	}
	view := &previewCapacityView{Live: status.Live, Max: status.Max}
	for _, refused := range status.Refused {
		view.Refused = append(view.Refused, refusedPreviewView{
			PullRequest: refused.PullRequest,
			Commit:      refused.Commit,
			At:          refused.At.Time,
		})
	}
	return view
}

func conditionViews(conditions []metav1.Condition) []conditionView {
	if len(conditions) == 0 {
		return nil
	}
	out := make([]conditionView, 0, len(conditions))
	for _, condition := range conditions {
		out = append(out, conditionView{
			Type:               condition.Type,
			Status:             string(condition.Status),
			Severity:           string(conditionSeverityOf(condition)),
			Reason:             condition.Reason,
			Message:            condition.Message,
			LastTransitionTime: condition.LastTransitionTime.Time,
		})
	}
	return out
}

// envVarView is one of a project's environment variables, minus its value.
// It is what every route carrying a project answers with, and those are a
// viewer's: a viewer is told that a variable exists and what it reads, never
// what it holds. The literal itself is a separate route at the role that may
// write one (envVarValueView, below).
//
// A secret- or claim-backed variable carries the reference it was written as,
// which was never a credential to begin with.
type envVarView struct {
	Name string `json:"name"`
	// Set and PreviewSet are the whole of what a screen needs from a value
	// here: whether there is one, so a configured variable reads differently
	// from an empty one. Both are false for a reference-backed variable,
	// which holds no literal value of its own.
	Set        bool        `json:"set"`
	PreviewSet bool        `json:"previewSet"`
	FromSecret *keyRefView `json:"fromSecret,omitempty"`
	FromClaim  *keyRefView `json:"fromClaim,omitempty"`
	// Environments are the named environments that read something else.
	Environments []environmentEnvVarView `json:"environments,omitempty"`
}

// environmentEnvVarView is a variable in one named environment, on the same
// terms as the variable: presence and references, never a literal.
type environmentEnvVarView struct {
	Name       string      `json:"name"`
	Set        bool        `json:"set"`
	FromSecret *keyRefView `json:"fromSecret,omitempty"`
	FromClaim  *keyRefView `json:"fromClaim,omitempty"`
}

// environmentEnvVarValueView is the same with its literal, for the values
// route alone.
type environmentEnvVarValueView struct {
	environmentEnvVarView
	Value string `json:"value,omitempty"`
}

// envVarValueView is the same variable with the literal the project typed
// (#598). It is answered by `GET /projects/{name}/env` alone, which is a
// developer's, and by nothing a viewer can call.
//
// It embeds envVarView rather than restating it so that the two cannot drift:
// a field added to the viewer's list appears here too, and one client type
// decodes both routes.
//
// **The reference half and the literal half are exclusive here, and that is
// enforced rather than assumed.** envVarsFromRequest refuses a variable that
// names two sources, but a Project written with kubectl is under no such rule
// — so a variable that names a Secret or a claim is answered with the
// reference and nothing else, and its stored literal is dropped on the way
// out. Nothing on this path ever reads the Secret or the binding: what a
// reference points at stays where it is.
type envVarValueView struct {
	envVarView
	// Value and PreviewValue are the literals, verbatim. Absent for a
	// reference-backed variable and for one with nothing in it — `set` and
	// `previewSet` above are what tell those two apart.
	Value        string `json:"value,omitempty"`
	PreviewValue string `json:"previewValue,omitempty"`
	// Environments shadows the embedded list, which carries no literals.
	Environments []environmentEnvVarValueView `json:"environments,omitempty"`
}

// holdsLiteral reports whether any literal is being answered for this
// variable, its own or one environment's.
func (v envVarValueView) holdsLiteral() bool {
	return v.Value != "" || v.PreviewValue != "" ||
		slices.ContainsFunc(v.Environments, func(own environmentEnvVarValueView) bool { return own.Value != "" })
}

// keyRefView names one key of a Secret or a ResourceClaim binding.
type keyRefView struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

func envVarViewOf(v kitchenv1alpha1.EnvVar) envVarView {
	view := envVarView{Name: v.Name, Set: v.Value != "", PreviewSet: v.PreviewValue != ""}
	view.FromSecret, view.FromClaim = refViews(v.SecretRef, v.FromResourceClaim)
	for _, own := range v.Environments {
		view.Environments = append(view.Environments, environmentEnvVarViewOf(own))
	}
	return view
}

func environmentEnvVarViewOf(own kitchenv1alpha1.EnvironmentEnvVar) environmentEnvVarView {
	view := environmentEnvVarView{Name: own.Name}
	view.FromSecret, view.FromClaim = refViews(own.SecretRef, own.FromResourceClaim)
	view.Set = own.Value != "" && view.FromSecret == nil && view.FromClaim == nil
	return view
}

// refViews is the two references a variable may name, as the API answers them.
func refViews(
	secret *kitchenv1alpha1.SecretKeySelector, claim *kitchenv1alpha1.ResourceClaimKeySelector,
) (fromSecret, fromClaim *keyRefView) {
	if secret != nil {
		fromSecret = &keyRefView{Name: secret.Name, Key: secret.Key}
	}
	if claim != nil {
		fromClaim = &keyRefView{Name: claim.Name, Key: claim.Key}
	}
	return fromSecret, fromClaim
}

func envVarViews(env []kitchenv1alpha1.EnvVar) []envVarView {
	if len(env) == 0 {
		return nil
	}
	out := make([]envVarView, 0, len(env))
	for _, v := range env {
		out = append(out, envVarViewOf(v))
	}
	return out
}

// envVarValueViews is the variable list with its literals, for the one route
// that answers them.
func envVarValueViews(env []kitchenv1alpha1.EnvVar) []envVarValueView {
	out := make([]envVarValueView, 0, len(env))
	for _, v := range env {
		view := envVarValueView{envVarView: envVarViewOf(v)}
		if view.FromSecret != nil || view.FromClaim != nil {
			// A pointer, not a literal: the answer is the reference it names.
			// The literal half goes with it, so that `set: true` cannot
			// suggest a value this route is withholding.
			view.Set, view.PreviewSet = false, false
		} else {
			view.Value, view.PreviewValue = v.Value, v.PreviewValue
		}
		for _, own := range v.Environments {
			ownView := environmentEnvVarValueView{environmentEnvVarView: environmentEnvVarViewOf(own)}
			if ownView.Set {
				ownView.Value = own.Value
			}
			view.Environments = append(view.Environments, ownView)
		}
		out = append(out, view)
	}
	return out
}

type projectView struct {
	Name string `json:"name"`
	// Role is the calling account's role on this project — admin, developer
	// or viewer. It travels with every project rather than as a list to join
	// against, because the overview renders a list of them; and it is the
	// role itself rather than a set of capability booleans, so that what the
	// dashboard may offer is derived from the same table the API enforces
	// (internal/api/policy.go) instead of from a second opinion about it.
	//
	// An operator reads `admin` on every project, including one they are not
	// listed on, which is access.ProjectRoleFor's rule and not this view's.
	Role string `json:"role"`
	// Repo, Connection, Registry, ProductionBranch and RequirePullRequest
	// are a project built from a repository. Image is the other kind — the
	// web process running an image this platform did not build — and the two
	// groups never both carry anything: a project's source is one or the
	// other (#307).
	Repo string `json:"repo"`
	// RepositoryURL is where that repository is on the provider's own site,
	// composed from the Connection because the host is the connection's
	// (#435). Absent for a project with no repository, and for a connection
	// the platform has no web routing for.
	RepositoryURL      string           `json:"repositoryUrl,omitempty"`
	Connection         string           `json:"connection"`
	Registry           string           `json:"registry"`
	Image              *imageSourceView `json:"image,omitempty"`
	ProductionBranch   string           `json:"productionBranch"`
	RequirePullRequest bool             `json:"requirePullRequest"`
	Previews           bool             `json:"previews"`
	PreviewsProtected  bool             `json:"previewsProtected"`
	// PreviewsMax is this project's own ceiling on live preview
	// environments, absent when it takes the platform's
	// (`previewsMaxPerProject` on GET /settings). `0` is no ceiling for
	// this project — which is why it is a pointer, and why absent has to
	// stay tellable from zero.
	PreviewsMax *int32 `json:"previewsMax,omitempty"`
	// PreviewsForks is what a pull request from a fork of this project's
	// repository gets: `none`, `build` or `full` (#422). It is always one of
	// the three words rather than absent — a project written before the field
	// existed reads as `none`, which is what the platform actually does with
	// it, and a security default nobody can see is one nobody checks.
	PreviewsForks string `json:"previewsForks"`
	// Exposure is whether this project is on the internet: `public`, every
	// environment published at a generated hostname, or `internal`, none of
	// them published at all. It is always one of the two words rather than
	// absent — a project written before the field existed is public, which
	// is what the platform does with it, and a screen showing no URL has to
	// be able to tell "internal" from "not deployed yet".
	Exposure string `json:"exposure"`
	// PreviewCapacity is the ceiling as the operator last measured it: how
	// many previews are live, the ceiling in force, and the pull requests
	// refused one while the project sat at it. Absent until a reconcile has
	// looked.
	PreviewCapacity *previewCapacityView `json:"previewCapacity,omitempty"`
	BuildStrategy   string               `json:"buildStrategy,omitempty"`
	DockerfilePath  string               `json:"dockerfilePath,omitempty"`
	// DockerfileTarget is the stage of a multi-stage Dockerfile this project
	// ships. Absent is the file's last stage.
	DockerfileTarget string `json:"dockerfileTarget,omitempty"`
	RootDirectory    string `json:"rootDirectory,omitempty"`
	// SkipUnchanged is whether a push whose source under `rootDirectory` is
	// byte-identical to the last build's is skipped rather than rebuilt
	// (#500). Always present, because `false` is the default and a client
	// that could not tell it from "not set" would draw the switch wrong.
	SkipUnchanged bool         `json:"skipUnchanged"`
	Env           []envVarView `json:"env,omitempty"`
	Port          int32        `json:"port,omitempty"`
	Replicas      *int32       `json:"replicas,omitempty"`
	CPU           string       `json:"cpu,omitempty"`
	Memory        string       `json:"memory,omitempty"`
	// Health is what the platform checks the application with, timings
	// resolved. It is always present, because every environment is probed:
	// a project that declared nothing is reported with the default check
	// rather than with nothing, which would read as "not checked".
	Health *healthView `json:"health,omitempty"`
	// Security is the posture the project's workloads run under, resolved,
	// and always present for the same reason the health check is: every
	// workload runs under one, so a project that declared nothing is
	// reported with the platform's rather than with nothing.
	Security *securityView `json:"security,omitempty"`
	// Init is what the web process prepares inside the volumes it mounts
	// before its own container starts (#348). Absent means it prepares
	// nothing, which is every project that mounts no volume and most that
	// do. A named workload's own is on its row of `processes`.
	Init []volumeInitView `json:"init,omitempty"`
	// Command and Args are what the application is started with, in exec
	// form; absent means the image's own entrypoint. PreviewArgs is what a
	// preview runs instead of Args — the sibling of an environment
	// variable's preview value, and absent means a preview runs
	// production's, which is the reading an empty list gets too.
	Command     []string `json:"command,omitempty"`
	Args        []string `json:"args,omitempty"`
	PreviewArgs []string `json:"previewArgs,omitempty"`
	// Singleton is a workload two of which must never run at once. It is
	// deployed by stopping the old copy before starting the new one, and it
	// cannot be given more than one replica.
	Singleton bool `json:"singleton"`
	// NotRequestDriven is a workload that does work nobody asked for, so no
	// environment of this project idles down to no pods — not even a
	// preview, which would otherwise idle by default.
	NotRequestDriven      bool            `json:"notRequestDriven"`
	ProductionEnvironment string          `json:"productionEnvironment,omitempty"`
	LatestBuild           string          `json:"latestBuild,omitempty"`
	CreatedAt             time.Time       `json:"createdAt"`
	Conditions            []conditionView `json:"conditions,omitempty"`
	// PromotionStages is the project's staged pipeline, in promotion order.
	// Absent for the default build-straight-to-production flow.
	PromotionStages []promotionStageView `json:"promotionStages,omitempty"`
	// Processes are the project's workloads besides its web process as it declares
	// them *now* — what an environment is actually running is its release's
	// list, on GET /environments/{name}/processes, and the two differ for as
	// long as it takes something to build.
	Processes []processView `json:"processes,omitempty"`
	// DeclaredProcesses is the workload list the *repository* declares, when
	// it declares one (#593): what the last production build read out of
	// kitchen.json, and which build and commit it read it from.
	//
	// It is a second field rather than more rows in `processes` because the
	// two are written in different places and only one of them is editable
	// here. `processes` is the project's own list, which PATCH
	// /projects/{name} replaces; this is somebody's committed file, which a
	// write here would not change and the next build would put back. Folding
	// them together would have the workloads editor read a file's workloads
	// and send them back as the project's — which is how a declaration moves
	// out of the repository by accident.
	//
	// A project with one runs *this* list: the file replaces the project's
	// rather than adding to it. That is what makes it worth answering —
	// until #593 the only place it appeared was on the Build that read it,
	// so a claim naming a workload the platform was visibly running was
	// refused as naming a workload the project did not have.
	DeclaredProcesses *declaredProcessesView `json:"declaredProcesses,omitempty"`
	// Files are the configuration files this project places into its
	// workloads (#311). A plain file carries its content; a secret one
	// carries a digest of what the platform holds and never the content —
	// and carries the digest only where this response was built for one
	// project, since the list would otherwise read a Secret per project to
	// answer a field a list does not show.
	Files []configFileView `json:"files,omitempty"`
	// Offers are the services this project makes available to other
	// projects (#493): which workload answers, what it speaks, which
	// environment serves it, and who may bind. Absent when the project
	// offers nothing, which is almost all of them.
	Offers []offeringView `json:"offers,omitempty"`
	// DataClass is the sensitivity classification of the data this project
	// handles. Absent means unclassified — a state the screens show as such,
	// never a default.
	DataClass string `json:"dataClass,omitempty"`
	// Criticality is how much it matters that this project's function keeps
	// working, and RTO/RPO the tolerances that come with it. Absent means
	// undesignated — the institution has not said, and Kitchen does not
	// decide.
	Criticality string `json:"criticality,omitempty"`
	RTO         string `json:"rto,omitempty"`
	RPO         string `json:"rpo,omitempty"`
}

// imageSourceView is an image this platform did not build, as a client reads
// it back: where it lives, which version of it to run, and what it is pulled
// with. The credential itself is never here — it is a Connection's name, like
// every other credential the API names and never reads back.
type imageSourceView struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Connection string `json:"connection,omitempty"`
	// Reference is the two of them as one string — `repository@digest` where
	// a digest is pinned, `repository:tag` otherwise — because that is what
	// every surface showing an image shows, and deriving it in three clients
	// is three chances to derive it differently.
	Reference string `json:"reference"`
}

func newImageSourceView(image *kitchenv1alpha1.ImageSourceSpec) *imageSourceView {
	if image == nil {
		return nil
	}
	return &imageSourceView{
		Repository: image.Repository,
		Tag:        image.Tag,
		Digest:     image.Digest,
		Connection: image.PullConnection(),
		Reference:  image.Reference(),
	}
}

func newProjectView(project *kitchenv1alpha1.Project, role access.ProjectRole, links sourceLinks) projectView {
	view := projectView{
		Name:               project.Name,
		Role:               role.String(),
		Repo:               project.Spec.Source.GitSource().Repo,
		RepositoryURL:      links.repositoryURL(),
		Connection:         project.Spec.Source.GitSource().ConnectionRef.Name,
		Registry:           project.Spec.RegistryConnection(),
		Image:              newImageSourceView(project.Spec.Source.Image),
		ProductionBranch:   project.Spec.Source.GitSource().ProductionBranch,
		RequirePullRequest: project.Spec.Source.GitSource().RequirePullRequest,
		Previews:           project.Spec.Previews.IsEnabled(),
		Exposure:           string(project.Spec.Exposure.Normalized()),
		PreviewsProtected:  project.Spec.Previews.IsProtected(),
		PreviewsMax:        project.Spec.Previews.Max,
		PreviewsForks:      string(project.Spec.Previews.Forks.Normalized()),
		PreviewCapacity:    newPreviewCapacityView(project.Status.Previews),
		BuildStrategy:      string(project.Spec.Build.Strategy),
		DockerfilePath:     project.Spec.Build.DockerfilePath,
		DockerfileTarget:   project.Spec.Build.DockerfileTarget,
		RootDirectory:      project.Spec.Build.RootDirectory,
		SkipUnchanged:      project.Spec.Build.SkipUnchanged,
		Env:                envVarViews(project.Spec.Env),
		Port:               project.Spec.Runtime.Port,
		Replicas:           project.Spec.Runtime.Replicas,
		CreatedAt:          project.CreationTimestamp.Time,
		Conditions:         conditionViews(project.Status.Conditions),
		Health:             newHealthView(project.Spec.Runtime.Health),
		Security:           newSecurityView(project.Spec.Runtime.Security),
		Init:               newVolumeInitViews(project.Spec.Runtime.Init),
		Command:            project.Spec.Runtime.Command,
		Args:               project.Spec.Runtime.Args,
		PreviewArgs:        project.Spec.Runtime.PreviewArgs,
		Singleton:          project.Spec.Runtime.Singleton,
		NotRequestDriven:   project.Spec.Runtime.NotRequestDriven,
	}
	if quantity, ok := project.Spec.Runtime.Resources.Limits[corev1.ResourceCPU]; ok {
		view.CPU = quantity.String()
	}
	if quantity, ok := project.Spec.Runtime.Resources.Limits[corev1.ResourceMemory]; ok {
		view.Memory = quantity.String()
	}
	if ref := project.Status.ProductionEnvironmentRef; ref != nil {
		view.ProductionEnvironment = ref.Name
	}
	if ref := project.Status.LatestBuildRef; ref != nil {
		view.LatestBuild = ref.Name
	}
	if promotion := project.Spec.Promotion; promotion != nil {
		for _, stage := range promotion.Stages {
			view.PromotionStages = append(view.PromotionStages, promotionStageView{
				Name:        stage.Name,
				Environment: stage.Environment,
				AutoPromote: stage.AutoPromote,
			})
		}
	}
	for _, process := range project.Spec.Processes {
		// The project's own runtime posture is the unit half here: this is
		// what the project declares *now*, so what each workload would run
		// under is today's runtime with today's override, not a release's.
		view.Processes = append(view.Processes,
			newProcessView(process, nil, "", project.Spec.Runtime.Security))
	}
	view.DeclaredProcesses = newDeclaredProcessesView(project)
	// Without what the platform holds, so a secret file reads as declared
	// and its digest is filled in by the routes that answer one project —
	// see withFileContent.
	view.Files = configFileViews(project.Spec.Files, nil)
	view.Offers = offeringViews(project)
	view.DataClass = string(project.Spec.DataClass)
	view.Criticality = string(project.Spec.Criticality)
	view.RTO = string(project.Spec.RTO)
	view.RPO = string(project.Spec.RPO)
	return view
}

// declaredProcessesView is what a repository declares about its own
// workloads, as the platform last read it: which workloads there are, and the
// build and commit the list came from.
//
// The provenance is not decoration. "This project has a process called bridge"
// is only actionable beside "declared in kitchen.json at 4f2c9ab" — it is what
// tells a workload that is declared now from one somebody has since taken out
// of the file, and it is the sentence a screen needs in order to say why a
// workload is here but not editable.
//
// **A name and a type, not a workload.** What a declared workload *is* — its
// build, its command, its posture — is answered where it was already written:
// on the build that read the file (`GET /builds/{name}`) and on what the
// environment is running (`GET /environments/{name}/processes`). This answers
// the one question those two cannot: which workloads the platform will accept
// a claim, an offering or a configuration file for.
type declaredProcessesView struct {
	// Build is the build that read the file, Commit the commit it read, and
	// Path where in the repository it was found.
	Build  string `json:"build,omitempty"`
	Commit string `json:"commit,omitempty"`
	Path   string `json:"path,omitempty"`
	// Processes is the list itself.
	Processes []declaredProcessView `json:"processes"`
}

// declaredProcessView is one declared workload: what it is called, and whether
// it is the kind of thing anything can address.
type declaredProcessView struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

// newDeclaredProcessesView answers what the repository declares, and nil for
// a project whose workloads are all its own.
func newDeclaredProcessesView(project *kitchenv1alpha1.Project) *declaredProcessesView {
	declared := project.Status.DeclaredProcesses
	if declared == nil || len(declared.Processes) == 0 {
		return nil
	}
	view := &declaredProcessesView{
		Build:     declared.Build,
		Commit:    declared.Commit,
		Path:      declared.Path,
		Processes: make([]declaredProcessView, 0, len(declared.Processes)),
	}
	for _, process := range declared.Processes {
		view.Processes = append(view.Processes, declaredProcessView{
			Name: process.Name,
			Type: string(process.Type),
		})
	}
	return view
}

// promotionStageView is one rung of a project's promotion ladder.
type promotionStageView struct {
	Name        string `json:"name"`
	Environment string `json:"environment"`
	AutoPromote bool   `json:"autoPromote"`
}

// promotionView is one Promotion: what was asked — which release, into which
// environment, by whom — and what became of it. A blocked one names the
// unmet rules by their stable ids; the decision id leads to the stored
// decision with the fired rules' messages and the replayable input.
type promotionView struct {
	Name        string `json:"name"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Release     string `json:"release"`
	RequestedBy string `json:"requestedBy"`
	Trigger     string `json:"trigger"`
	Reason      string `json:"reason,omitempty"`

	Phase       string     `json:"phase"`
	Verdict     string     `json:"verdict,omitempty"`
	DecisionID  string     `json:"decisionID,omitempty"`
	UnmetRules  []string   `json:"unmetRules,omitempty"`
	Message     string     `json:"message,omitempty"`
	EvaluatedAt *time.Time `json:"evaluatedAt,omitempty"`
	AppliedAt   *time.Time `json:"appliedAt,omitempty"`

	CreatedAt  time.Time       `json:"createdAt"`
	Conditions []conditionView `json:"conditions,omitempty"`
}

func newPromotionView(promotion *kitchenv1alpha1.Promotion) promotionView {
	view := promotionView{
		Name:        promotion.Name,
		Project:     promotion.Spec.ProjectRef.Name,
		Environment: promotion.Spec.EnvironmentRef.Name,
		Release:     promotion.Spec.ReleaseRef.Name,
		RequestedBy: promotion.Spec.RequestedBy,
		Trigger:     string(promotion.Spec.Trigger),
		Reason:      promotion.Spec.Reason,
		Phase:       string(promotion.Status.Phase),
		Verdict:     promotion.Status.Verdict,
		DecisionID:  promotion.Status.DecisionID,
		UnmetRules:  promotion.Status.UnmetRules,
		Message:     promotion.Status.Message,
		CreatedAt:   promotion.CreationTimestamp.Time,
		Conditions:  conditionViews(promotion.Status.Conditions),
	}
	if view.Phase == "" {
		// Created and not yet picked up: the phase the reconciler will stamp,
		// answered now so a 201 does not read as an empty state.
		view.Phase = string(kitchenv1alpha1.PromotionPending)
	}
	if at := promotion.Status.EvaluatedAt; at != nil {
		view.EvaluatedAt = &at.Time
	}
	if at := promotion.Status.AppliedAt; at != nil {
		view.AppliedAt = &at.Time
	}
	return view
}

// exceptionView is one break-glass exception as the register serves it: the
// grant whole — who asked, who approved, what it waives, until when — plus
// what became of it. Phase is the effective phase, judged against the clock
// rather than read off status, so a grant past its expiry never reads Active
// however recently it was reconciled.
type exceptionView struct {
	Name        string   `json:"name"`
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Release     string   `json:"release,omitempty"`
	RuleIDs     []string `json:"ruleIDs"`
	Reason      string   `json:"reason"`
	RequestedBy string   `json:"requestedBy"`
	ApprovedBy  string   `json:"approvedBy"`
	IncidentRef string   `json:"incidentRef,omitempty"`

	ExpiresAt    time.Time `json:"expiresAt"`
	AutoRollback bool      `json:"autoRollback"`

	Phase      string     `json:"phase"`
	UsedBy     []string   `json:"usedBy,omitempty"`
	ResolvedBy string     `json:"resolvedBy,omitempty"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`

	CreatedAt  time.Time       `json:"createdAt"`
	Conditions []conditionView `json:"conditions,omitempty"`
}

func newExceptionView(exception *kitchenv1alpha1.Exception) exceptionView {
	view := exceptionView{
		Name:         exception.Name,
		Project:      exception.Spec.ProjectRef.Name,
		Environment:  exception.Spec.EnvironmentRef.Name,
		RuleIDs:      exception.Spec.RuleIDs,
		Reason:       exception.Spec.Reason,
		RequestedBy:  exception.Spec.RequestedBy,
		ApprovedBy:   exception.Spec.ApprovedBy,
		IncidentRef:  exception.Spec.IncidentRef,
		ExpiresAt:    exception.Spec.ExpiresAt.Time,
		AutoRollback: exception.Spec.AutoRollback,
		Phase:        string(exception.EffectivePhase(time.Now())),
		UsedBy:       exception.Status.UsedBy,
		ResolvedBy:   exception.Status.ResolvedBy,
		CreatedAt:    exception.CreationTimestamp.Time,
		Conditions:   conditionViews(exception.Status.Conditions),
	}
	if exception.Spec.ReleaseRef != nil {
		view.Release = exception.Spec.ReleaseRef.Name
	}
	if at := exception.Status.ResolvedAt; at != nil {
		view.ResolvedAt = &at.Time
	}
	return view
}

type revisionView struct {
	SHA     string `json:"sha"`
	Branch  string `json:"branch"`
	Message string `json:"message,omitempty"`
	// Body is what the commit said under its subject, for a client that
	// offers to show it. Absent for a commit that has none.
	Body        string `json:"body,omitempty"`
	Author      string `json:"author,omitempty"`
	PullRequest *int32 `json:"pullRequest,omitempty"`
	// CommittedAt is when the commit was made, which is not when the build
	// was: a first build, a rebuild and a redeploy are all of a commit older
	// than themselves, and a truncated SHA says nothing about its own age
	// (#435). Absent where the provider did not say.
	CommittedAt *time.Time `json:"committedAt,omitempty"`
	// CommitURL, BranchURL and PullRequestURL are where this commit, its
	// branch and its pull request are on the provider's own site. They are
	// composed here, from the project's Connection, because the host is the
	// connection's and not a constant — the same reason the API URL is.
	//
	// Each is absent where there is nothing to link: a build with no commit,
	// a project whose connection is gone, a provider the platform has no web
	// routing for. A commit pushed from a fork addresses the fork, which is
	// the only repository it is in.
	CommitURL      string `json:"commitUrl,omitempty"`
	BranchURL      string `json:"branchUrl,omitempty"`
	PullRequestURL string `json:"pullRequestUrl,omitempty"`
}

// newRevisionView answers the subject and the body separately whatever the
// Build holds. One recorded before the platform split them has the whole
// message under `message` and its spec is immutable, so the split happens
// here rather than in each of the three clients.
func newRevisionView(build *kitchenv1alpha1.Build, links sourceLinks) revisionView {
	git := build.Spec.Git
	body := git.Body
	if body == "" {
		body = kitchenv1alpha1.CommitBody(git.Message)
	}
	view := revisionView{
		SHA:            git.SHA,
		Branch:         git.Branch,
		Message:        kitchenv1alpha1.CommitSubject(git.Message),
		Body:           body,
		Author:         git.Author,
		PullRequest:    build.PullRequestNumber(),
		CommitURL:      links.commitURL(git),
		BranchURL:      links.branchURL(git),
		PullRequestURL: links.pullRequestURL(build.PullRequestNumber()),
	}
	if at := git.CommittedAt; at != nil {
		view.CommittedAt = &at.Time
	}
	return view
}

type buildView struct {
	Name              string       `json:"name"`
	Project           string       `json:"project"`
	Phase             string       `json:"phase,omitempty"`
	Git               revisionView `json:"git"`
	DetectedFramework string       `json:"detectedFramework,omitempty"`
	// DockerfileTarget is the stage of the Dockerfile this build was told to
	// produce, absent for the file's last stage. It is what the build was
	// given rather than what the project says today, so an old build reads
	// as the artifact it actually shipped.
	DockerfileTarget string `json:"dockerfileTarget,omitempty"`
	// Config is the kitchen.json the commit carried, when it carried one:
	// where it was read from, and every setting it took over from the
	// project. Absent means the commit had no file, which is the ordinary
	// case and not a fault.
	Config      *repoConfigView `json:"config,omitempty"`
	Image       string          `json:"image,omitempty"`
	StartedAt   *time.Time      `json:"startedAt,omitempty"`
	CompletedAt *time.Time      `json:"completedAt,omitempty"`
	CreatedAt   time.Time       `json:"createdAt"`
	Conditions  []conditionView `json:"conditions,omitempty"`
	// Artifact is what the build produced, by content, and whether the
	// platform managed to attest it. Absent on a build that never got as far
	// as pushing anything.
	Artifact *artifactView `json:"artifact,omitempty"`
	// Cache is what the layer cache did for this build. Absent on a build
	// that was never run.
	Cache *buildCacheView `json:"cache,omitempty"`
	// Gates is what each quality gate did — not what it found, which is in
	// its attestation.
	Gates []gateView `json:"gates,omitempty"`

	// Source is how the commit reached the branch: through review, or not.
	Source *sourceView `json:"source,omitempty"`

	// SourceTree is the identity of the source this build was made from —
	// the git tree object at `<commit>:<path>` — and, on a build in the
	// `Skipped` phase, the build it matched (#500). Absent on an acquisition
	// and on any build whose provider could not name the tree.
	SourceTree *sourceTreeView `json:"sourceTree,omitempty"`

	// Failure is why this build failed, when it did: the container that
	// stopped it, how it exited, and the last of what it printed. Absent on
	// every build that did not fail.
	Failure *buildFailureView `json:"failure,omitempty"`

	// Workloads is the other images this one commit produced, for a project
	// whose unit is more than one workload. Empty for the great majority of
	// projects, which ship one image and whose image is `image` above.
	//
	// The build is over when all of them are, so a row still Running is what
	// the build as a whole is waiting on, and a row that Failed is why the
	// build did.
	Workloads []buildWorkloadView `json:"workloads,omitempty"`

	// Acquisition is what this build resolved, from which reference, when,
	// and what it replaced — for a Build that acquired an image somebody
	// else built rather than building one. Absent on a build of a commit,
	// whose answer to all four is the commit.
	Acquisition *acquisitionView `json:"acquisition,omitempty"`
}

// acquisitionView is a Build with no commit, explaining itself.
//
// It exists to answer "why did this environment change" for software this
// platform did not build. A commit answers that question by being a commit;
// an acquisition has to say what it followed, what it found, when it looked,
// what it replaced, and what made it look.
type acquisitionView struct {
	// Reference is what was followed, as the project declared it.
	Reference string `json:"reference,omitempty"`
	// Image is what it resolved to, always by digest.
	Image string `json:"image,omitempty"`
	// Previous is the image this one replaced, absent for a project's first.
	Previous string `json:"previous,omitempty"`
	// Trigger is what asked: `seed`, `poll` or `request`.
	Trigger string `json:"trigger,omitempty"`
	// Pinned is whether the project named a digest rather than a tag, which
	// is how a project says it does not want to be moved.
	Pinned bool `json:"pinned,omitempty"`
	// ResolvedAt is when the registry was asked.
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
}

func newAcquisitionView(status *kitchenv1alpha1.AcquisitionStatus) *acquisitionView {
	if status == nil {
		return nil
	}
	view := &acquisitionView{
		Reference: status.Reference,
		Image:     status.Image,
		Previous:  status.Previous,
		Trigger:   string(status.Trigger),
		Pinned:    status.Pinned,
	}
	if at := status.ResolvedAt; at != nil {
		view.ResolvedAt = &at.Time
	}
	return view
}

// buildWorkloadView is one workload's own build within one commit's.
type buildWorkloadView struct {
	Name       string `json:"name"`
	Phase      string `json:"phase,omitempty"`
	Image      string `json:"image,omitempty"`
	Repository string `json:"repository,omitempty"`
	// Reference is what this workload's image was acquired from, as the
	// project declared it. Absent for a workload this platform built.
	Reference string `json:"reference,omitempty"`
	Job       string `json:"job,omitempty"`
	// DockerfileTarget is the stage this workload's build was told to
	// produce, absent for its file's last stage. It is the row's counterpart
	// of the build's own `dockerfileTarget`, and it is here for the same
	// reason: recorded when the Job was created, so an old build reads as
	// the artifacts it actually shipped.
	DockerfileTarget string `json:"dockerfileTarget,omitempty"`
	// DetectedFramework is what this workload's `strategy: auto` made of its
	// own root directory, absent for a workload that named its strategy and
	// so asked detection nothing. The build's own `detectedFramework` above
	// is the project's image; a unit is several directories and can have
	// several answers.
	DetectedFramework string `json:"detectedFramework,omitempty"`
	// Artifact is what this workload's build produced, by content, and
	// whether the platform managed to attest it — the same shape and the
	// same meaning as the build's own `artifact`, about this image. Absent
	// on a workload that never pushed one.
	Artifact *artifactView `json:"artifact,omitempty"`
	// Gates is what each quality gate did over *this workload's* artifact. A
	// gate is a claim about an image, so a unit runs each gate once per image
	// and each run is recorded against the image it ran over.
	Gates   []gateView `json:"gates,omitempty"`
	Message string     `json:"message,omitempty"`
}

func buildWorkloadViews(workloads []kitchenv1alpha1.WorkloadBuildStatus) []buildWorkloadView {
	views := make([]buildWorkloadView, 0, len(workloads))
	for _, workload := range workloads {
		views = append(views, buildWorkloadView{
			Name:              workload.Name,
			Phase:             string(workload.Phase),
			Image:             workload.Image,
			Repository:        workload.Repository,
			Reference:         workload.Reference,
			Job:               workload.Job,
			DockerfileTarget:  workload.DockerfileTarget,
			DetectedFramework: workload.DetectedFramework,
			Artifact:          newArtifactView(workload.Artifact),
			Gates:             gateViews(workload.Gates),
			Message:           workload.Message,
		})
	}
	return views
}

// buildFailureView is a failed build's own account of itself.
//
// The Kubernetes Job behind a build says only "Job has reached the specified
// backoff limit", which is true of every failed build there has ever been.
// This is the answer to the question that sentence leaves: which container,
// what exit, and what it said on the way out.
//
// It is on the build rather than only on the pod because the pod is deleted
// with the job's TTL, and because a pod is the operator's to read while a
// build that failed is the developer's to fix.
type buildFailureView struct {
	// Container that ended the build — the clone as readily as the builder.
	Container string `json:"container,omitempty"`
	// ExitCode it exited with, absent when nothing exited: a pod evicted
	// before it ran, or a container whose image would not pull.
	ExitCode *int32 `json:"exitCode,omitempty"`
	// Reason is Kubernetes' own word for the ending, kept unchanged.
	Reason string `json:"reason,omitempty"`
	// Message is the failure in one line.
	Message string `json:"message,omitempty"`
	// Log is the tail of that container's output, oldest line first. It is a
	// copy taken when the failure was observed, for the case the log store
	// cannot serve — the whole log is at /api/v1/builds/{name}/logs.
	Log []string `json:"log,omitempty"`
}

func newBuildFailureView(failure *kitchenv1alpha1.BuildFailureStatus) *buildFailureView {
	if failure == nil {
		return nil
	}
	return &buildFailureView{
		Container: failure.Container,
		ExitCode:  failure.ExitCode,
		Reason:    failure.Reason,
		Message:   failure.Message,
		Log:       failure.Log,
	}
}

// sourceView is what the git provider said about how the commit arrived.
//
// Every field is a third party's claim, which is why `provider` travels with
// them: the platform did not witness the review, it asked and was answered.
type sourceView struct {
	Provider        string     `json:"provider,omitempty"`
	PullRequest     int32      `json:"pullRequest,omitempty"`
	Title           string     `json:"title,omitempty"`
	Author          string     `json:"author,omitempty"`
	MergedBy        string     `json:"mergedBy,omitempty"`
	Approvers       []string   `json:"approvers,omitempty"`
	SelfApproved    bool       `json:"selfApproved"`
	Independent     bool       `json:"independent"`
	MachineIdentity string     `json:"machineIdentity,omitempty"`
	Exception       string     `json:"exception,omitempty"`
	Required        bool       `json:"required"`
	CheckedAt       *time.Time `json:"checkedAt,omitempty"`
	Message         string     `json:"message,omitempty"`
}

// repoConfigView is the commit's own kitchen.json, as a build reports it.
//
// It answers what it declared rather than what it said: the values are
// already in the release's snapshot and on the environment, and repeating
// them here would be a second copy to disagree with the first. What is not
// answerable anywhere else is which settings stopped being the project's,
// which is what a reader of the settings screen needs to know before editing
// one that will be overwritten on the next build.
type repoConfigView struct {
	// Path the file was read from, relative to the repository root.
	Path string `json:"path"`
	// Declares is every setting the file took over, in dotted form —
	// "build.strategy", "runtime.port", "env.NODE_ENV", "processes".
	Declares []string `json:"declares"`
}

func newRepoConfigView(config *kitchenv1alpha1.RepoConfig) *repoConfigView {
	if config == nil {
		return nil
	}
	declares := config.Declares()
	if declares == nil {
		declares = []string{}
	}
	return &repoConfigView{Path: config.Path, Declares: declares}
}

func newSourceView(source *kitchenv1alpha1.SourceProvenanceStatus) *sourceView {
	if source == nil {
		return nil
	}
	view := &sourceView{
		Provider:        source.Provider,
		PullRequest:     source.PullRequest,
		Title:           source.Title,
		Author:          source.Author,
		MergedBy:        source.MergedBy,
		Approvers:       source.Approvers,
		SelfApproved:    source.SelfApproved,
		Independent:     source.Independent,
		MachineIdentity: source.MachineIdentity,
		Exception:       source.Exception,
		Required:        source.Required,
		Message:         source.Message,
	}
	if at := source.CheckedAt; at != nil {
		stamp := at.Time
		view.CheckedAt = &stamp
	}
	return view
}

// buildCacheView is why a build took as long as it did, as far as the layer
// cache is concerned: a cold build had nothing to reuse, and saying so is what
// keeps it from reading as a regression.
type buildCacheView struct {
	Enabled bool   `json:"enabled"`
	Warm    bool   `json:"warm"`
	Ref     string `json:"ref,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Message string `json:"message,omitempty"`
}

func newBuildCacheView(cache *kitchenv1alpha1.BuildCacheStatus) *buildCacheView {
	if cache == nil {
		return nil
	}
	return &buildCacheView{
		Enabled: cache.Enabled,
		Warm:    cache.Warm,
		Ref:     cache.Ref,
		Mode:    string(cache.Mode),
		Message: cache.Message,
	}
}

// gateView is one quality gate's run over a build's artifact.
//
// It carries no verdict, because nothing at this level has one: what a gate
// found is in the attestation, and whether that is disqualifying is a policy
// question about the environment being deployed to. `Completed` means the gate
// ran, whatever it found; `Failed` means it did not run at all.
type gateView struct {
	Name          string     `json:"name"`
	Phase         string     `json:"phase,omitempty"`
	Source        string     `json:"source,omitempty"`
	ReportedBy    string     `json:"reportedBy,omitempty"`
	PredicateType string     `json:"predicateType,omitempty"`
	Attested      bool       `json:"attested"`
	FinishedAt    *time.Time `json:"finishedAt,omitempty"`
	Message       string     `json:"message,omitempty"`
}

func gateViews(gates []kitchenv1alpha1.QualityGateStatus) []gateView {
	if len(gates) == 0 {
		return nil
	}
	views := make([]gateView, 0, len(gates))
	for _, gate := range gates {
		view := gateView{
			Name:          gate.Name,
			Phase:         string(gate.Phase),
			Source:        gate.Source,
			ReportedBy:    gate.ReportedBy,
			PredicateType: gate.PredicateType,
			Attested:      gate.Attested != nil,
			Message:       gate.Message,
		}
		if at := gate.FinishedAt; at != nil {
			stamp := at.Time
			view.FinishedAt = &stamp
		}
		views = append(views, view)
	}
	return views
}

// artifactView is the artifact half of a build. It carries whether evidence
// was attached and under which key, but not the evidence itself: that lives in
// the registry against the digest, and the attestations endpoint is where it
// is read from.
type artifactView struct {
	// Workload is which image of the unit this is — `web` for the project's
	// own. It is set where an artifact is listed among the unit's others and
	// absent where the surrounding object already says which image it is:
	// the build's own `artifact`, and each row of `workloads`.
	Workload   string `json:"workload,omitempty"`
	Repository string `json:"repository,omitempty"`
	Digest     string `json:"digest,omitempty"`
	// SourceType is where this artifact's evidence came from. It reads
	// `built` on everything the platform holds evidence about today, and it
	// is published rather than implied so that a reader can tell a built
	// artifact from one of another kind without knowing which release of
	// Kitchen wrote it.
	SourceType string     `json:"sourceType,omitempty"`
	Attested   bool       `json:"attested"`
	AttestedAt *time.Time `json:"attestedAt,omitempty"`
	KeyID      string     `json:"keyID,omitempty"`
	// Upstream is where an artifact the platform did not build came from,
	// who admitted it onto this installation, and what became of the
	// vendor's own signature (#309). Absent for a built artifact, which has
	// no upstream: the build is the origin.
	Upstream *upstreamArtifactView `json:"upstream,omitempty"`
	// ObservedSBOM is what became of the platform's own attempt to describe
	// a vendored image's contents, where it had to make one.
	ObservedSBOM *observedSBOMView `json:"observedSBOM,omitempty"`
	// Evidence is what is attached, by predicate type — enough for a screen
	// to say "provenance and an SBOM are attached" without asking the
	// registry, and not enough to be mistaken for the evidence itself.
	Evidence []evidenceView `json:"evidence,omitempty"`
	Message  string         `json:"message,omitempty"`
}

// upstreamArtifactView is the adoption of an artifact somebody else built, as
// a screen shows it.
//
// The signature is a word rather than a boolean, and the third word is the
// reason: "the vendor publishes no signature" is the ordinary state of most
// published images, and showing it as a failed check would send somebody
// looking for a problem that is not there.
type upstreamArtifactView struct {
	Reference  string     `json:"reference,omitempty"`
	Repository string     `json:"repository,omitempty"`
	AdmittedBy string     `json:"admittedBy,omitempty"`
	AdmittedAt *time.Time `json:"admittedAt,omitempty"`
	// Signature is `verified`, `unverifiable` or `none`.
	Signature          string `json:"signature,omitempty"`
	SignatureIdentity  string `json:"signatureIdentity,omitempty"`
	SignatureMessage   string `json:"signatureMessage,omitempty"`
	Signatures         int32  `json:"signatures,omitempty"`
	VendorAttestations int32  `json:"vendorAttestations,omitempty"`
}

// newUpstreamArtifactView renders the adoption record, or nothing for a built
// artifact.
func newUpstreamArtifactView(upstream *kitchenv1alpha1.UpstreamArtifactStatus) *upstreamArtifactView {
	if upstream == nil {
		return nil
	}
	view := &upstreamArtifactView{
		Reference:          upstream.Reference,
		Repository:         upstream.Repository,
		AdmittedBy:         upstream.AdmittedBy,
		Signature:          string(upstream.Signature.Result),
		SignatureIdentity:  upstream.Signature.Identity,
		SignatureMessage:   upstream.Signature.Message,
		Signatures:         upstream.Signature.Signatures,
		VendorAttestations: upstream.VendorAttestations,
	}
	if at := upstream.AdmittedAt; at != nil {
		stamp := at.Time
		view.AdmittedAt = &stamp
	}
	return view
}

// evidenceView names one attestation attached to an artifact.
//
// Kind is derived here rather than in the dashboard, and it is a label rather
// than a verdict. The predicate type travels with it because the URI is the
// authority: a reader that only recognises the label would silently treat a
// predicate type nobody has taught it about as "other" and move on, where one
// holding the URI can look it up.
type evidenceView struct {
	PredicateType string `json:"predicateType"`
	Kind          string `json:"kind"`
	Source        string `json:"source,omitempty"`
	Manifest      string `json:"manifest,omitempty"`
}

// evidenceKind labels a predicate type for display.
func evidenceKind(predicateType string) string {
	switch {
	case attestation.Provenance(predicateType):
		return "provenance"
	case attestation.SBOM(predicateType):
		return "sbom"
	case predicateType == attestation.PredicateBuildRecord:
		return "buildRecord"
	case predicateType == attestation.PredicateDeployment:
		return "deployment"
	default:
		return "other"
	}
}

func newArtifactView(artifact *kitchenv1alpha1.ArtifactStatus) *artifactView {
	if artifact == nil {
		return nil
	}
	view := &artifactView{
		Repository: artifact.Repository,
		Digest:     artifact.Digest,
		SourceType: string(artifact.SourceType),
		Attested:   artifact.AttestedAt != nil,
		KeyID:      artifact.KeyID,
		Message:    artifact.Message,
		Upstream:   newUpstreamArtifactView(artifact.Upstream),
	}
	if observed := artifact.ObservedSBOM; observed != nil {
		view.ObservedSBOM = &observedSBOMView{
			Phase:         string(observed.Phase),
			Generator:     observed.Generator,
			PredicateType: observed.PredicateType,
			Message:       observed.Message,
		}
	}
	if at := artifact.AttestedAt; at != nil {
		stamp := at.Time
		view.AttestedAt = &stamp
	}
	for _, evidence := range artifact.Evidence {
		view.Evidence = append(view.Evidence, evidenceView{
			PredicateType: evidence.PredicateType,
			Kind:          evidenceKind(evidence.PredicateType),
			Source:        evidence.Source,
			Manifest:      evidence.Manifest,
		})
	}
	return view
}

// sourceTreeView is what a build's source was, and what it matched.
type sourceTreeView struct {
	// Object is the git tree object at the commit and the build root below.
	Object string `json:"object"`
	// Path is the build root it was resolved at, absent for the repository
	// itself.
	Path string `json:"path,omitempty"`
	// MatchedBuild names the build this one's source is byte-identical to.
	// It is present exactly on a build in the `Skipped` phase, which is what
	// makes the skip readable as a statement about the source rather than as
	// a build that did nothing.
	MatchedBuild string `json:"matchedBuild,omitempty"`
}

func newSourceTreeView(tree *kitchenv1alpha1.SourceTreeStatus) *sourceTreeView {
	if tree == nil {
		return nil
	}
	return &sourceTreeView{Object: tree.Object, Path: tree.Path, MatchedBuild: tree.MatchedBuild}
}

func newBuildView(build *kitchenv1alpha1.Build, links sourceLinks) buildView {
	view := buildView{
		Name:              build.Name,
		Project:           build.Spec.ProjectRef.Name,
		Phase:             string(build.Status.Phase),
		Git:               newRevisionView(build, links),
		DetectedFramework: build.Status.DetectedFramework,
		DockerfileTarget:  build.Status.DockerfileTarget,
		Config:            newRepoConfigView(build.Status.Config),
		Image:             build.Status.Image,
		Artifact:          newArtifactView(build.Status.Artifact),
		Cache:             newBuildCacheView(build.Status.Cache),
		Gates:             gateViews(build.Status.Gates),
		Source:            newSourceView(build.Status.Source),
		SourceTree:        newSourceTreeView(build.Status.SourceTree),
		Failure:           newBuildFailureView(build.Status.Failure),
		Workloads:         buildWorkloadViews(build.Status.Workloads),
		Acquisition:       newAcquisitionView(build.Status.Acquisition),
		CreatedAt:         build.CreationTimestamp.Time,
		Conditions:        conditionViews(build.Status.Conditions),
	}
	if at := build.Status.StartedAt; at != nil {
		view.StartedAt = &at.Time
	}
	if at := build.Status.CompletedAt; at != nil {
		view.CompletedAt = &at.Time
	}
	return view
}

type releaseView struct {
	Name    string `json:"name"`
	Project string `json:"project"`
	Build   string `json:"build"`
	Image   string `json:"image"`
	// Workloads is the image each of the unit's other workloads was built
	// to. It is what makes rolling this release back exact for a project
	// that is more than one workload: restoring it restores this set, never
	// the set the project declares today.
	Workloads    []workloadImageView `json:"workloads,omitempty"`
	Environments []string            `json:"environments,omitempty"`
	CreatedAt    time.Time           `json:"createdAt"`
	// Attestation is the unit's own compliance answer: whether every image
	// this release deploys carries signed evidence, and which images do not
	// when some do. It is on the single release read and not on a listing,
	// because answering it means reading the build that produced the release.
	Attestation *unitAttestationView `json:"attestation,omitempty"`
	// Git is the commit this release froze, with its links back to the
	// provider (#435). It is on the single release read for the same reason
	// the attestation is — the commit is the build's, and the build has to be
	// read to answer it — and absent where that build has been pruned, or
	// where it acquired an image rather than building a commit.
	Git *revisionView `json:"git,omitempty"`
}

// unitAttestationView is the Release-level answer to "is this attested",
// which is per artifact and never a single flag standing in for several.
//
// A release deploys one image per workload of the unit, and a unit of five
// workloads used to ship with provenance and an SBOM for the web process and
// nothing at all for the other four — with nothing saying so, which is a
// compliance surface reporting success over what it never looked at. So
// `attested` is true only when *every* artifact is, and `missing` names the
// ones that are not.
type unitAttestationView struct {
	// Attested is whether every image this release deploys carries the
	// platform's signed build record.
	Attested bool `json:"attested"`
	// Artifacts is one entry per image, the web process's first, each with
	// its own digest, its own evidence index and its own source type.
	Artifacts []artifactView `json:"artifacts"`
	// Missing names every image with no signed evidence, by workload —
	// `web` for the project's own. Empty exactly when `attested` is true.
	Missing []string `json:"missing,omitempty"`
	// Caveat says why the answer is weaker than it looks: the build that
	// produced this release has been pruned, so there is no evidence index
	// left to read. It is not the same as an unattested release, and saying
	// which of the two it is matters.
	Caveat string `json:"caveat,omitempty"`
}

// newUnitAttestationView is the release-level answer, read off the build that
// produced the release. A nil build is a build that has been pruned.
func newUnitAttestationView(build *kitchenv1alpha1.Build) *unitAttestationView {
	if build == nil {
		return &unitAttestationView{
			Caveat: "the build that produced this release is gone, " +
				"so the evidence index it carried cannot be read — the evidence itself " +
				"is still in the registry, attached to the digests above",
		}
	}
	view := &unitAttestationView{
		Attested:  build.FullyAttested(),
		Artifacts: []artifactView{},
		Missing:   build.ArtifactsWithoutEvidence(),
	}
	for _, artifact := range build.Artifacts() {
		entry := newArtifactView(artifact.Artifact)
		entry.Workload = artifact.Name()
		view.Artifacts = append(view.Artifacts, *entry)
	}
	return view
}

// workloadImageView is one workload's frozen image within a release.
type workloadImageView struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

func newReleaseView(release *kitchenv1alpha1.Release) releaseView {
	workloads := make([]workloadImageView, 0, len(release.Spec.Workloads))
	for _, workload := range release.Spec.Workloads {
		workloads = append(workloads, workloadImageView{Name: workload.Name, Image: workload.Image})
	}
	return releaseView{
		Name:         release.Name,
		Project:      release.Spec.ProjectRef.Name,
		Build:        release.Spec.BuildRef.Name,
		Image:        release.Spec.Image,
		Workloads:    workloads,
		Environments: release.Status.Environments,
		CreatedAt:    release.CreationTimestamp.Time,
	}
}

// previewView is the pull request a preview environment exists for. The URL
// is the sharpest of the source links (#435): a preview exists *because* of a
// pull request, the platform is the only thing that knows the number, and
// getting to the discussion it belongs to used to mean copying that number
// into a URL bar.
type previewView struct {
	PullRequest int32  `json:"pullRequest"`
	Branch      string `json:"branch"`
	// PullRequestURL is where that request is, absent where the project's
	// connection cannot be addressed.
	PullRequestURL string `json:"pullRequestUrl,omitempty"`
	// BranchURL is the branch the request is from, on the same terms.
	BranchURL string `json:"branchUrl,omitempty"`
}

// releaseHistoryView is one completed stint of a release being current on an
// environment: when it held the environment, and how and by whom it stopped.
type releaseHistoryView struct {
	Release string    `json:"release"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Reason  string    `json:"reason"`
	By      string    `json:"by,omitempty"`
}

// requirementsView is the bar an environment declares: the policy bundle it
// pins, and the parameters its owners tuned it with. Neither is a secret —
// the whole point of a declared requirement is that the team deploying into
// the environment can read what it will be judged against.
type requirementsView struct {
	BundleDigest string            `json:"bundleDigest"`
	Parameters   map[string]string `json:"parameters,omitempty"`
}

func newRequirementsView(requirements *kitchenv1alpha1.EnvironmentRequirements) *requirementsView {
	if requirements == nil {
		return nil
	}
	return &requirementsView{
		BundleDigest: requirements.BundleDigest,
		Parameters:   requirements.Parameters,
	}
}

// eligibilityEvidenceView is one attestation as an eligibility answer counts
// it: what kind of claim, who attached it, and whether its signature checked
// out against the platform's key. The evidence itself stays in the registry.
type eligibilityEvidenceView struct {
	PredicateType string `json:"predicateType"`
	// Source is `platform` or `builder` for evidence the platform indexed,
	// and empty for evidence found in the registry that nothing here
	// attached — present, but nobody's claim about who made it.
	Source   string `json:"source,omitempty"`
	Verified bool   `json:"verified"`
	// Workload is which image of the unit this evidence is attached to,
	// `web` for the project's own. A release deploys one image per workload
	// and each is attested in its own right, so a list that did not say
	// which would read as one artifact carrying five SBOMs.
	Workload string `json:"workload,omitempty"`
}

type environmentView struct {
	Name            string `json:"name"`
	Project         string `json:"project"`
	Type            string `json:"type"`
	Release         string `json:"release"`
	ObservedRelease string `json:"observedRelease,omitempty"`
	Phase           string `json:"phase,omitempty"`
	URL             string `json:"url,omitempty"`
	// Exposure is the project's, mirrored onto every environment of it
	// because that is where it is read: a row with no `url` is either an
	// environment of an internal project or one that has not been published
	// yet, and the difference is not a fault on one side and is on the
	// other. It is always one of the two words, for the reason the project's
	// is.
	Exposure          string            `json:"exposure"`
	Preview           *previewView      `json:"preview,omitempty"`
	PolicyEnvironment string            `json:"policyEnvironment,omitempty"`
	PolicySource      string            `json:"policySource,omitempty"`
	Owners            []string          `json:"owners,omitempty"`
	Requirements      *requirementsView `json:"requirements,omitempty"`
	// Serves is the classes of consumer environment that may bind to an
	// offering this environment serves, declared by its owners on the same
	// endpoint as the bar. It is always present and an empty list is the
	// answer to the question rather than a missing field: an environment
	// that has declared nothing serves nobody, which is the safe default
	// and not a gap for a reader to guess at.
	Serves []string `json:"serves"`
	// DataClass is the highest sensitivity class this environment is rated
	// to hold, declared by its owners; absent means unrated. Residency is
	// where its data is declared to be — declared, not observed.
	DataClass string `json:"dataClass,omitempty"`
	Residency string `json:"residency,omitempty"`
	// Criticality, RTO and RPO are what this environment itself declares —
	// absent means it declares nothing, which is not the same as nothing
	// applying. What applies is the effective designation, which a production
	// environment inherits from its project; GET /compliance/criticality
	// answers with that, resolved, and says which fields were inherited.
	Criticality string               `json:"criticality,omitempty"`
	RTO         string               `json:"rto,omitempty"`
	RPO         string               `json:"rpo,omitempty"`
	History     []releaseHistoryView `json:"history,omitempty"`
	CreatedAt   time.Time            `json:"createdAt"`
	Conditions  []conditionView      `json:"conditions,omitempty"`
	// Refusal is a container of this environment the kubelet will not create.
	// The conditions carry the sentence a developer reads; this carries the
	// pod behind it, which is the operator's half and is why it is a field
	// rather than more words in the message (#393).
	Refusal *refusalView `json:"refusal,omitempty"`
	// Git is the commit this environment is currently running, with its links
	// back to the provider (#435) — the answer to "what is actually deployed
	// here", which was a release name and a build name and no commit at all.
	// It is on the single environment read alone, because answering it means
	// reading the release and then the build behind it.
	Git *revisionView `json:"git,omitempty"`
	// Paused is a preview taken off the air without being torn down (#656):
	// why, by whom and when. Absent on a running preview and on every
	// environment that is not a preview.
	Paused *pauseView `json:"paused,omitempty"`
	// ReleaseMissing is an environment naming a Release that no longer
	// exists. Retention may take a paused preview's Release (#656), and a
	// resume that raced the prune leaves a running preview naming nothing;
	// either way the rebuilding resume is the way back, and this is what tells
	// a client to offer it. Answered on the single environment read only.
	ReleaseMissing bool `json:"releaseMissing,omitempty"`
}

// servedConsumerNames is who may bind to an offering this environment
// serves, in the platform's own order and never nil — an empty list is the
// answer, not the absence of one.
func servedConsumerNames(env *kitchenv1alpha1.Environment) []string {
	names := []string{}
	for _, class := range env.ServedConsumers() {
		names = append(names, string(class))
	}
	return names
}

// refusalView is the kubelet's refusal of one of this environment's
// workloads, as the operator's half of it: which workload, which pod, which
// container, and what was said.
type refusalView struct {
	Workload  string `json:"workload,omitempty"`
	Pod       string `json:"pod,omitempty"`
	Container string `json:"container,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Message   string `json:"message,omitempty"`
}

func newEnvironmentView(
	env *kitchenv1alpha1.Environment,
	links sourceLinks,
	exposure kitchenv1alpha1.ProjectExposure,
) environmentView {
	view := environmentView{
		Name:            env.Name,
		Project:         env.Spec.ProjectRef.Name,
		Type:            string(env.Spec.Type),
		Release:         env.Spec.ReleaseRef.Name,
		ObservedRelease: env.Status.ObservedRelease,
		Phase:           string(env.Status.Phase),
		URL:             env.Status.URL,
		Exposure:        string(exposure.Normalized()),
		PolicySource:    "environment",
		Owners:          env.Spec.Owners,
		Requirements:    newRequirementsView(env.Spec.Requirements),
		Serves:          servedConsumerNames(env),
		DataClass:       string(env.Spec.DataClass),
		Residency:       env.Spec.Residency,
		Criticality:     string(env.Spec.Criticality),
		RTO:             string(env.Spec.RTO),
		RPO:             string(env.Spec.RPO),
		CreatedAt:       env.CreationTimestamp.Time,
		Conditions:      conditionViews(env.Status.Conditions),
		Paused:          newPauseView(env),
	}
	if ref := env.Spec.PolicyEnvironmentRef; ref != nil && ref.Name != "" {
		view.PolicyEnvironment = ref.Name
		view.PolicySource = "platformEnvironment"
	}
	if preview := env.Spec.Preview; preview != nil {
		view.Preview = &previewView{
			PullRequest:    preview.PullRequest,
			Branch:         preview.Branch,
			PullRequestURL: links.pullRequestURL(&preview.PullRequest),
			BranchURL:      links.branchURL(kitchenv1alpha1.GitRevision{Branch: preview.Branch}),
		}
	}
	if refusal := env.Status.Refusal; refusal != nil {
		view.Refusal = &refusalView{
			Workload:  refusal.Workload,
			Pod:       refusal.Pod,
			Container: refusal.Container,
			Reason:    refusal.Reason,
			Message:   refusal.Message,
		}
	}
	for _, entry := range env.Status.History {
		view.History = append(view.History, releaseHistoryView{
			Release: entry.Release,
			From:    entry.From.Time,
			To:      entry.To.Time,
			Reason:  string(entry.Reason),
			By:      entry.By,
		})
	}
	return view
}

// The introspection views answer a different question from the ones above:
// not what the platform was asked for, but what is running because of it. A
// Deployment's replica counts, its pods' restarts and the objects the
// reconciler materialized are Kubernetes' own vocabulary, and the views keep
// it — an operator reading them is looking for exactly the words `kubectl`
// would have shown, and inventing synonyms would only make them translate.

// replicaCountsView is the "3 of 3" the environment view reads at a glance,
// with the two counts that tell a rollout from a steady state underneath it.
type replicaCountsView struct {
	Desired   int32 `json:"desired"`
	Ready     int32 `json:"ready"`
	Available int32 `json:"available"`
	Updated   int32 `json:"updated"`
}

// resourcesView is what the workload asked the scheduler for, as written —
// the quantities come straight off the container, so `250m` stays `250m`.
type resourcesView struct {
	CPURequest    string `json:"cpuRequest,omitempty"`
	CPULimit      string `json:"cpuLimit,omitempty"`
	MemoryRequest string `json:"memoryRequest,omitempty"`
	MemoryLimit   string `json:"memoryLimit,omitempty"`
}

type podView struct {
	Name      string     `json:"name"`
	Phase     string     `json:"phase"`
	Ready     bool       `json:"ready"`
	Restarts  int32      `json:"restarts"`
	Node      string     `json:"node,omitempty"`
	StartedAt *time.Time `json:"startedAt,omitempty"`
	// Message is why the pod is not running: the container's waiting reason
	// (ImagePullBackOff, CrashLoopBackOff) or the pod's own status message.
	// It is the line an operator would otherwise go to `kubectl describe` for.
	Message string `json:"message,omitempty"`
}

// workloadView is the Deployment behind an Environment as it is running now.
type workloadView struct {
	Environment string            `json:"environment"`
	Namespace   string            `json:"namespace"`
	Deployment  string            `json:"deployment,omitempty"`
	Image       string            `json:"image,omitempty"`
	Replicas    replicaCountsView `json:"replicas"`
	// Restarts is every restart across the environment's pods, which is the
	// number that says a workload is crash-looping rather than merely slow.
	Restarts int32 `json:"restarts"`
	// StartedAt is when the oldest running pod started, so uptime is measured
	// against the workload rather than against the Environment object, which
	// outlives any number of rollouts.
	StartedAt *time.Time     `json:"startedAt,omitempty"`
	Resources *resourcesView `json:"resources,omitempty"`
	Pods      []podView      `json:"pods,omitempty"`
	// Message explains an environment with no workload at all, which is a
	// normal state — a preview whose route is withheld, an environment the
	// reconciler has not reached yet — and not an error to report as one.
	Message string `json:"message,omitempty"`
}

// materializedObjectView is one Kubernetes object the operator created for an
// Environment, carrying the object itself.
type materializedObjectView struct {
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion"`
	Name       string `json:"name"`
	Namespace  string `json:"namespace"`
	// Present is false for an object the reconciler has not created yet. It
	// is reported rather than omitted, because "the HTTPRoute is missing" is
	// the answer to most of the questions this endpoint gets asked.
	Present bool `json:"present"`
	// Manifest is the object as the API server holds it, minus the
	// bookkeeping (managedFields, the last-applied annotation) that no reader
	// of a manifest wants. Status is kept: for an HTTPRoute it is where the
	// Gateway says whether it accepted the route.
	Manifest map[string]any `json:"manifest,omitempty"`
	Message  string         `json:"message,omitempty"`
}

type objectsView struct {
	Environment string                   `json:"environment"`
	Namespace   string                   `json:"namespace"`
	Objects     []materializedObjectView `json:"objects"`
}

// clusterStatusView is the cluster the platform owns, as the status bar shows
// it: "chef · 8 nodes".
//
// The name is everybody's — it is what this installation is called. The counts
// are the operator's, and they are pointers so that a member's answer has no
// counts at all rather than two zeroes, which would read as a platform with
// nothing running on it.
type clusterStatusView struct {
	Name       string `json:"name,omitempty"`
	Nodes      *int   `json:"nodes,omitempty"`
	ReadyNodes *int   `json:"readyNodes,omitempty"`
	// Message carries why the nodes could not be counted, which on an
	// installation upgraded from before this endpoint means the operator's
	// ClusterRole has not been rolled forward yet.
	Message string `json:"message,omitempty"`
}

type tunnelStatusView struct {
	Enabled   bool   `json:"enabled"`
	Connected bool   `json:"connected"`
	Message   string `json:"message,omitempty"`
}

// buildQueueView is the "1 of 2" in the status bar: builds running against the
// platform's concurrency limit, and how many are waiting for a slot.
type buildQueueView struct {
	Running  int32 `json:"running"`
	Capacity int32 `json:"capacity"`
	Queued   int32 `json:"queued"`
	// OldestWaitSeconds is how long the build that has been queued longest has
	// been waiting. The count alone does not say whether a queue is moving:
	// three builds waiting twenty seconds is a busy platform, and one waiting
	// forty minutes is a stuck one.
	OldestWaitSeconds int64 `json:"oldestWaitSeconds,omitempty"`
	// Waiting is the queued builds themselves, longest wait first, so the
	// screen can name what is stuck rather than only counting it.
	Waiting []queuedBuildView `json:"waiting,omitempty"`
}

// queuedBuildView is one build that has been admitted but not started.
type queuedBuildView struct {
	Name        string `json:"name"`
	Project     string `json:"project"`
	QueuedAt    string `json:"queuedAt"`
	WaitSeconds int64  `json:"waitSeconds"`
}

type gatewayStatusView struct {
	Address    string `json:"address,omitempty"`
	Programmed bool   `json:"programmed"`
	Message    string `json:"message,omitempty"`
}

// componentStatusView is one platform workload out of the Kitchen singleton's
// component survey — the operator's own answer to "is what the chart installed
// actually running".
type componentStatusView struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Healthy   bool   `json:"healthy"`
	Available int32  `json:"available"`
	Desired   int32  `json:"desired"`
	Message   string `json:"message,omitempty"`
}

// statusView is everything the dashboard's status bar shows, in one request.
// It overlaps /settings on the gateway deliberately: settings is the platform
// as configured, this is the platform as it is running.
//
// It is the one payload that varies by role, and docs/AUTH.md says why: it is
// the home page for both of the platform's people, so it keeps the build queue
// for everyone — "why is my build waiting" is a developer's question — and
// drops the platform's own health for a member. A second endpoint would have
// doubled the surface for one payload.
//
// The operator's three halves are pointers and a slice for one reason: a
// withheld field is absent, never zeroed. The dashboard has to be able to tell
// "no tunnel is configured" from "you are not allowed to know", and an empty
// component survey reads as a healthy platform running nothing.
type statusView struct {
	Cluster clusterStatusView `json:"cluster"`
	Builds  buildQueueView    `json:"builds"`

	Tunnel     *tunnelStatusView     `json:"tunnel,omitempty"`
	Gateway    *gatewayStatusView    `json:"gateway,omitempty"`
	Components []componentStatusView `json:"components,omitempty"`
}

type connectionView struct {
	Name         string          `json:"name"`
	Provider     string          `json:"provider"`
	Capabilities []string        `json:"capabilities,omitempty"`
	CreatedAt    time.Time       `json:"createdAt"`
	Conditions   []conditionView `json:"conditions,omitempty"`

	// Registry is what a registry connection can do about credentials
	// narrower than its own, absent for a connection that is not one.
	Registry *connectionRegistryView `json:"registry,omitempty"`
}

// connectionRegistryView is what a pod that only reads an artifact from this
// registry is given (#424): the connection's own credential, or one that
// cannot push. It is a fact rather than a fault — a registry that issues no
// scoped credential is not a broken connection — so it is a field of its own
// and not a condition, which would turn the connection's dot red.
type connectionRegistryView struct {
	ScopedCredentials bool   `json:"scopedCredentials"`
	Message           string `json:"message,omitempty"`
}

// newConnectionView deliberately says nothing about the Connection's
// credentials: the secret it names is the operator's business, not an API
// client's.
func newConnectionView(connection *kitchenv1alpha1.Connection) connectionView {
	capabilities := make([]string, 0, len(connection.Status.Capabilities))
	for _, capability := range connection.Status.Capabilities {
		capabilities = append(capabilities, string(capability))
	}
	view := connectionView{
		Name:         connection.Name,
		Provider:     connection.Spec.Provider,
		Capabilities: capabilities,
		CreatedAt:    connection.CreationTimestamp.Time,
		Conditions:   conditionViews(connection.Status.Conditions),
	}
	if registry := connection.Status.Registry; registry != nil {
		// The Secret holding the read-only credential is named in the
		// Connection's status and not here, for the reason above: which
		// Secret a credential lives in is the operator's business.
		view.Registry = &connectionRegistryView{
			ScopedCredentials: registry.ScopedCredentials,
			Message:           registry.Message,
		}
	}
	return view
}

// connectionChoiceView is a connection as somebody *choosing* one sees it,
// which is the whole of what a project's members are told: what it is called,
// what it can back, and whether the platform has it working.
//
// It is a type of its own rather than connectionView with fields left empty,
// and that is the point of it. A blanked-out view is one forgetful `if` away
// from publishing the operator's; worse, a field added to connectionView later
// would be published to everybody by a struct they happen to share, without
// anybody deciding to. Widening what a member sees has to be an edit to this
// struct.
//
// What is deliberately not here: the provider, the config, the conditions and
// their messages. A condition's message is the provider's own words — a
// hostname, an API endpoint, an authentication failure — and it is the
// operator's business. Ready plus Capabilities is enough to fill a dropdown
// and to say why an entry cannot be chosen; the rest of the answer lives on
// the operator's Connections screen, which is where fixing it lives too.
type connectionChoiceView struct {
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Ready        bool     `json:"ready"`
}

// credentialsValidCondition is the condition the ConnectionReconciler writes
// its verdict on the stored credential into. It is spelled here as well
// because that reconciler keeps it unexported; the constant it has to agree
// with is `condCredentialsValid` in internal/controller.
const credentialsValidCondition = "CredentialsValid"

// newConnectionChoiceView reads readiness off the one condition that answers
// "would this work if a project named it": the platform has reached the
// provider and the provider accepted the credential. A connection nothing has
// assessed yet is not ready — which is the honest answer, and reads in a
// dropdown as an entry to wait for rather than one to blame a failed build on.
func newConnectionChoiceView(connection *kitchenv1alpha1.Connection) connectionChoiceView {
	capabilities := make([]string, 0, len(connection.Status.Capabilities))
	for _, capability := range connection.Status.Capabilities {
		capabilities = append(capabilities, string(capability))
	}
	return connectionChoiceView{
		Name:         connection.Name,
		Capabilities: capabilities,
		Ready:        meta.IsStatusConditionTrue(connection.Status.Conditions, credentialsValidCondition),
	}
}

// domainVerificationView is the DNS change that proves ownership, exactly as
// the user has to type it into their zone. Either record satisfies the check.
type domainVerificationView struct {
	TXTRecord string `json:"txtRecord"`
	TXTValue  string `json:"txtValue"`
	// CNAMETarget both verifies and routes: the record the hostname needs
	// anyway to reach the platform.
	CNAMETarget string `json:"cnameTarget,omitempty"`
}

type domainView struct {
	Name        string `json:"name"`
	Hostname    string `json:"hostname"`
	Environment string `json:"environment"`
	// TLS is the spec's own mode; empty means it inherits the platform's.
	// EffectiveTLS is the mode actually in effect, as the reconciler observed.
	TLS          string                  `json:"tls,omitempty"`
	EffectiveTLS string                  `json:"effectiveTLS,omitempty"`
	Verified     bool                    `json:"verified"`
	Verification *domainVerificationView `json:"verification,omitempty"`
	CreatedAt    time.Time               `json:"createdAt"`
	Conditions   []conditionView         `json:"conditions,omitempty"`
}

func newDomainView(domain *kitchenv1alpha1.Domain) domainView {
	view := domainView{
		Name:         domain.Name,
		Hostname:     domain.Spec.Hostname,
		Environment:  domain.Spec.EnvironmentRef.Name,
		TLS:          string(domain.Spec.TLS),
		EffectiveTLS: string(domain.Status.TLSMode),
		Verified:     domain.Status.Verified,
		CreatedAt:    domain.CreationTimestamp.Time,
		Conditions:   conditionViews(domain.Status.Conditions),
	}
	if v := domain.Status.Verification; v != nil {
		view.Verification = &domainVerificationView{
			TXTRecord:   v.TXTRecord,
			TXTValue:    v.TXTValue,
			CNAMETarget: v.CNAMETarget,
		}
	}
	return view
}

type claimView struct {
	Name           string `json:"name"`
	Project        string `json:"project"`
	Connection     string `json:"connection"`
	Type           string `json:"type"`
	Phase          string `json:"phase,omitempty"`
	Secret         string `json:"secret,omitempty"`
	DeletionPolicy string `json:"deletionPolicy,omitempty"`
	// PreviewMode is what a preview environment of the project binds to, as
	// the reconciler resolved it from the provider's declaration and the
	// claim's own choice: branch, fresh, shared or none. PreviewReason is
	// the sentence behind it — the provider's own words, or why previews
	// get nothing. Both are empty until the claim has been reconciled.
	// PreviewChoice is what the claim itself asked for, empty for the
	// provider's default.
	PreviewMode   string `json:"previewMode,omitempty"`
	PreviewReason string `json:"previewReason,omitempty"`
	PreviewChoice string `json:"previewChoice,omitempty"`
	// Stages is what each stage of the project reads from this claim:
	// production's resource or one of its own. Absent when the project has
	// no stages, or the type gives them nothing of their own.
	Stages []claimStageView `json:"stages,omitempty"`
	// KeepsPodsRunning and ForcesRecreate are the provider's declarations
	// of what the binding does to the workload that reads it: no
	// environment reading the claim idles to zero, and the workload is
	// deployed by recreation with a gap in serving. Absent means neither.
	KeepsPodsRunning bool `json:"keepsPodsRunning,omitempty"`
	ForcesRecreate   bool `json:"forcesRecreate,omitempty"`
	// CanIdle and IdleReason are what an idle preview does to this claim
	// (#294): whether the preview's own resource parks with the preview and
	// comes back on wake, and the provider's own sentence about it. The
	// reason is answered either way — a provider that parks nothing has to
	// say why an open pull request keeps paying for it.
	CanIdle    bool   `json:"canIdle,omitempty"`
	IdleReason string `json:"idleReason,omitempty"`
	// Redis is what a redis claim asked its instance to be — the usage, the
	// memory limit, the version. Absent when it asked for nothing in
	// particular.
	Redis *claimRedisView `json:"redis,omitempty"`

	// DataClass is the claim's declared sensitivity class — never above its
	// project's, which the create refuses. Absent means unclassified.
	DataClass string `json:"dataClass,omitempty"`
	// DataProvenance is the provider's declaration of what the provisioned
	// data derives from: production, masked or synthetic. Absent means the
	// provider declared nothing — shown as undeclared, treated by policy as
	// the worst case. Residency is where the provider reported the resource
	// actually is; absent means it reported nothing.
	DataProvenance string `json:"dataProvenance,omitempty"`
	Residency      string `json:"residency,omitempty"`
	// InstanceName is what the provider calls the resource this claim is
	// bound to — kitchen-<project>-<claim>, or the unqualified name a claim
	// bound before provider-side names carried the project keeps. It is
	// answered because it is what an operator needs to know to hand a
	// resource over (docs/api/claims.md, "Rebinding a retained resource");
	// it is a name, never a credential. Absent until the claim binds.
	InstanceName string          `json:"instanceName,omitempty"`
	CreatedAt    time.Time       `json:"createdAt"`
	Conditions   []conditionView `json:"conditions,omitempty"`

	// Postgres is what the claim asked the database itself to be — the major
	// version, the extensions, the volume. Absent when the claim asked for
	// nothing in particular, which is most of them. Whether it was *granted*
	// is the claim's phase and its conditions: a claim asking for an
	// extension no image can supply is Failed, with the refusal as the
	// condition's message.
	Postgres *claimPostgresView `json:"postgres,omitempty"`

	// Backup is what is happening to the data this claim provisions: the
	// policy in force, when a backup last succeeded, and the oldest moment
	// the destination can still put it back to. Absent on a claim of a type
	// nothing backs up, and on one no operator has reconciled yet.
	Backup *claimBackupView `json:"backup,omitempty"`

	// ObjectStore is what the claim asked its bucket to be — versioned,
	// publicly readable, held to a size. Absent when it asked for nothing.
	ObjectStore *claimObjectStoreView `json:"objectStore,omitempty"`
	// Volume is what a volume claim asked for — the process, the size, the
	// class, the mount path — and, once the reconciler has looked, the
	// access mode the class was detected to support and the PVC behind it.
	Volume *claimVolumeView `json:"volume,omitempty"`

	// RedirectURIs is what an oidcClient claim's client currently accepts as
	// a callback — the list the operator keeps in step with the project's
	// environments. It is the one part of that automation anybody can check,
	// which is why it is answered rather than left on the custom resource.
	RedirectURIs []string `json:"redirectURIs,omitempty"`

	// CallbackPaths and Scopes are what the claim asked to be registered
	// with, with the platform's defaults filled in, so that a claim never
	// answers "unset" to a question it does have an answer to.
	CallbackPaths []string `json:"callbackPaths,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`

	// Inngest is what an inngest claim binds — the app the worker connects
	// as, the Inngest environment production reads, the mode — with the
	// defaults filled in. Whether a worker has connected yet is the
	// AppConnected condition.
	Inngest *claimInngestView `json:"inngest,omitempty"`

	// Service is the offering a service claim binds: the project that makes
	// it and its name. Where it resolved to — which environment, at what
	// address — is on the claim's Provisioned condition, because it is what
	// the reconciler worked out rather than what the claim asked for.
	Service *claimServiceView `json:"service,omitempty"`
}

// newClaimView is the claim as the API answers it. The fields every type
// has are filled here; the type's own — the postgres block, the OAuth
// client's registration — are filled by its shaper, so that a type nobody
// registered answers nothing rather than something another type's.
func newClaimView(claim *kitchenv1alpha1.ResourceClaim) claimView {
	view := claimView{
		Name:             claim.Name,
		Project:          claim.Spec.ProjectRef.Name,
		Connection:       claim.Connection(),
		Type:             claim.Spec.Type,
		Phase:            string(claim.Status.Phase),
		Secret:           claim.Status.SecretName,
		DeletionPolicy:   string(claim.Spec.DeletionPolicy),
		PreviewMode:      claim.Status.PreviewMode,
		PreviewReason:    claim.Status.PreviewReason,
		PreviewChoice:    claim.PreviewChoice(),
		Stages:           claimStageViews(claim),
		KeepsPodsRunning: claim.Status.KeepsPodsRunning,
		CanIdle:          claim.Status.CanIdle,
		IdleReason:       claim.Status.IdleReason,
		ForcesRecreate:   claim.Status.ForcesRecreate,
		DataClass:        string(claim.Spec.DataClass),
		DataProvenance:   claim.Status.DataProvenance,
		Residency:        claim.Status.Residency,
		InstanceName:     claim.Status.InstanceName,
		CreatedAt:        claim.CreationTimestamp.Time,
		Conditions:       conditionViews(claim.Status.Conditions),
		RedirectURIs:     claim.Status.RedirectURIs,
	}
	if _, shaper, ok := claimShaperFor(claim.Spec.Type); ok {
		shaper.view(claim, &view)
	}
	return view
}
