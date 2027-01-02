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
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/access"
	"github.com/Bermos/Kitchen/internal/appconfig"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/clickhouse"
	"github.com/Bermos/Kitchen/internal/controller"
	"github.com/Bermos/Kitchen/internal/platformhost"
	"github.com/Bermos/Kitchen/internal/provider/cache"
	"github.com/Bermos/Kitchen/internal/provider/database"
	"github.com/Bermos/Kitchen/internal/provider/inngest"
)

// get reads one object out of the platform namespace.
//
// It first takes whatever the request's guard already read to work out which
// project the request is about (see resolvedObject): every route that names an
// object resolves its project from that object, so without this a guarded
// handler would read the same thing twice on every request.
func (s *Server) get(ctx context.Context, name string, into client.Object) error {
	if resolvedObject(ctx, name, into) {
		return nil
	}
	return s.Client.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: name}, into)
}

// projectFilter is the `?project=` query every collection understands.
func projectFilter(req *http.Request) string {
	return strings.TrimSpace(req.URL.Query().Get("project"))
}

// roleOn is the calling account's role on one project, and the one way this
// package works out what it is: the rule — including an operator's admin on
// every project — lives in internal/access, which the preview gate asks too.
func (s *Server) roleOn(ctx context.Context, project *kitchenv1alpha1.Project) access.ProjectRole {
	caller, _ := CallerFrom(ctx)
	return access.ProjectRoleFor(caller.access(), kitchenFrom(ctx), project)
}

func (s *Server) listProjects(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	list := &kitchenv1alpha1.ProjectList{}
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
		s.writeError(w, err)
		return
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Name < list.Items[j].Name })

	scope := scopeFrom(ctx)
	linker := s.sourceLinker()
	views := make([]projectView, 0, len(list.Items))
	for i := range list.Items {
		if !scope.allows(list.Items[i].Name) {
			continue
		}
		views = append(views, newProjectView(
			&list.Items[i], s.roleOn(ctx, &list.Items[i]), linker.forProject(ctx, &list.Items[i])))
	}
	writeList(w, views)
}

// projectView is one project as this package answers it: the caller's role on
// it, and where its repository is on the provider's own site.
func (s *Server) projectView(ctx context.Context, project *kitchenv1alpha1.Project) projectView {
	return newProjectView(project, s.roleOn(ctx, project), s.sourceLinker().forProject(ctx, project))
}

func (s *Server) getProject(w http.ResponseWriter, req *http.Request) {
	project := &kitchenv1alpha1.Project{}
	if err := s.get(req.Context(), req.PathValue("name"), project); err != nil {
		s.writeError(w, err)
		return
	}
	ctx := req.Context()
	writeJSON(w, http.StatusOK, s.withFileContent(ctx, project, s.projectView(ctx, project)))
}

// createProjectRequest is everything the create flow asks for: a name, a
// repository, and the two Connections it builds and stores images with. It
// speaks the API's vocabulary — connections are named, never nested specs —
// and everything else on a Project keeps its default until a flow needs it.
//
// RootDirectory and DockerfilePath are the exception, and they are here
// because of what happens immediately afterwards: creating a project starts a
// build of the production branch. A monorepo whose application is in
// apps/shop, or a Dockerfile somewhere other than the root, would have that
// first build fail and then be corrected by a PATCH nobody realises they need
// — so the two fields the preflight (POST /connections/{name}/detect) exists
// to let somebody correct are the two that can be sent with the project.
type createProjectRequest struct {
	Name string `json:"name"`
	// Repo, Connection and Registry are a project built from a repository:
	// where the source is, what reads it, and where the images it produces
	// are pushed. Image is the other kind of project — software this
	// platform did not build — and exactly one of `repo` and `image` is
	// sent (#307).
	Repo       string `json:"repo,omitempty"`
	Connection string `json:"connection,omitempty"`
	Registry   string `json:"registry,omitempty"`
	// Image is the web process's image, published by somebody else: a
	// repository, a tag or a digest of it, and optionally the Connection to
	// pull it with. A project sent this way has no repository, so it needs
	// no registry, no source connection, no production branch and no
	// previews — and is refused all four rather than having them ignored.
	Image            *appconfig.Image `json:"image,omitempty"`
	ProductionBranch string           `json:"productionBranch,omitempty"`
	Previews         *bool            `json:"previews,omitempty"`
	// Exposure is `public` (the default) or `internal`. It is on the create
	// request rather than only on the settings PATCH because a project that
	// exists to be called by other applications should never have been on
	// the internet at all — not even for the minute between creating it and
	// remembering to change it.
	Exposure       string `json:"exposure,omitempty"`
	RootDirectory  string `json:"rootDirectory,omitempty"`
	DockerfilePath string `json:"dockerfilePath,omitempty"`
	// DockerfileTarget is the stage of a multi-stage Dockerfile to ship. It
	// is here for the reason the two paths are: the preflight lists the
	// stages the file declares while the form is still open, and a project
	// created without the one it meant builds a different stage and reports
	// success.
	DockerfileTarget string `json:"dockerfileTarget,omitempty"`
	// DataClass, Criticality, RTO and RPO are the institution's declarations
	// about what this project handles and how much its function matters. They
	// are on the create for a reason of a different kind from the fields
	// above: those are here so a first build works, and these are here so
	// that a project is never classified by the platform's silence.
	//
	// Absent still means what it has always meant — unclassified,
	// undesignated, no tolerance recorded — and nothing here is defaulted to
	// a value, because a class the platform picked would be a class nobody
	// decided. What changes is that the create flow can now *ask*: the
	// dashboard refuses to send a project whose two classifications nobody
	// answered, and the answer, including a deliberate "unclassified", is
	// written at creation rather than discovered in a settings pane weeks
	// later.
	//
	// The vocabulary and the refusals are the settings PATCH's, shared rather
	// than restated, so the two routes cannot come to mean different things
	// by the same word.
	DataClass   *string `json:"dataClass,omitempty"`
	Criticality *string `json:"criticality,omitempty"`
	RTO         *string `json:"rto,omitempty"`
	RPO         *string `json:"rpo,omitempty"`
}

// defaultProductionBranch is the CRD's own default for
// spec.source.productionBranch, applied here as well so the response is
// honest against a client the API server never defaulted for.
const defaultProductionBranch = "main"

// dashboardReservedNames are the names the dashboard addresses something
// other than a project at, under its own `/projects/` prefix.
//
// There is one, and it is the create screen at `/projects/new`. A project of
// that name would be perfectly legal everywhere else and unreachable in the
// one place every project is reached from, which is the same class of
// collision `platformhost.CheckProjectName` refuses a hostname for — a name
// that resolves to two things, settled at the name rather than downstream
// where nothing can tell them apart.
//
// It is the API's rather than appconfig's because the rule is about the
// dashboard's addresses: `appconfig.ValidateProjectName` also names a
// *process*, and a process called `new` collides with nothing.
var dashboardReservedNames = map[string]string{
	"new": "the dashboard's create-a-project screen is at /projects/new",
}

// validateProjectName checks a name before it becomes namespaces, hostnames
// and generated object names, which is why plain DNS-1123 is not enough.
//
// baseDomain is the platform's, and is only there for the message: a name is
// refused for claiming a hostname the platform serves whether or not this
// installation has a domain to spell that hostname out with.
func validateProjectName(name, baseDomain string) error {
	if err := appconfig.ValidateProjectName(name); err != nil {
		return err
	}
	if purpose, reserved := dashboardReservedNames[strings.ToLower(strings.TrimSpace(name))]; reserved {
		return fmt.Errorf(
			"name %q is reserved: %s, so a project of that name could not be opened. Choose another name",
			name, purpose)
	}
	if purpose, reserved := namespaceReservedNames()[strings.ToLower(strings.TrimSpace(name))]; reserved {
		return fmt.Errorf(
			"name %q is reserved: a project's workloads run in %s, which is %s. Choose another name",
			name, controller.AppNamespace(strings.ToLower(strings.TrimSpace(name))), purpose)
	}
	return platformhost.CheckProjectName(name, baseDomain)
}

// namespaceReservedNames are the project names whose application namespace —
// "kitchen-" plus the name — is one the platform already runs in. The
// operator refuses to adopt or delete a namespace that is not labelled as the
// project's, which is what keeps the platform safe; this is the refusal at
// the name, so that the project is never created to sit there failing.
func namespaceReservedNames() map[string]string {
	reserved := map[string]string{}
	for namespace, purpose := range map[string]string{
		controller.PlatformNamespace:      "the platform's own namespace",
		database.DefaultDatabaseNamespace: "where every project's databases run",
		cache.DefaultCacheNamespace:       "where every project's caches run",
		inngest.DefaultServerNamespace:    "where every project's Inngest servers run",
	} {
		if name, ok := strings.CutPrefix(namespace, controller.AppNamespace("")); ok {
			reserved[name] = purpose
		}
	}
	return reserved
}

// platformBaseDomain reads the base domain off the Kitchen singleton, for the
// messages that name a hostname. It is best effort: an installation whose
// singleton cannot be read is not one where creating a project should fail
// with a platform error, so the refusals fall back to naming the label.
func (s *Server) platformBaseDomain(ctx context.Context) string {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := s.Client.Get(ctx, types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
		return ""
	}
	return kitchen.Spec.BaseDomain
}

// requireConnection answers whether the named Connection can back the given
// capability, writing the response when it cannot. A Connection that has not
// reported capabilities yet is accepted, mirroring what the project
// controller tolerates: the Project's own conditions say so if it turns out
// not to fit. A missing Connection is a 400, not a 404 — the endpoint exists,
// the body names something that does not.
func (s *Server) requireConnection(
	ctx context.Context,
	w http.ResponseWriter,
	field, name string,
	capability kitchenv1alpha1.Capability,
) (*kitchenv1alpha1.Connection, bool) {
	if name == "" {
		badRequest(w, "%s is required: the name of a Connection with the %s capability", field, capability)
		return nil, false
	}
	conn := &kitchenv1alpha1.Connection{}
	if err := s.get(ctx, name, conn); err != nil {
		if apierrors.IsNotFound(err) {
			badRequest(w, "%s %q does not exist: create the Connection first", field, name)
		} else {
			s.writeError(w, err)
		}
		return nil, false
	}
	if len(conn.Status.Capabilities) == 0 {
		return conn, true
	}
	for _, c := range conn.Status.Capabilities {
		if c == capability {
			return conn, true
		}
	}
	badRequest(w, "connection %q does not provide the %s capability", name, capability)
	return nil, false
}

// projectSource settles which kind of project is being created, answering the
// request itself when the body describes neither or both.
//
// A project's source is a union with exactly one member set, and this is
// where a person finds that out — the CRD's rule would refuse the same body
// with the same meaning, but only after a round trip and in the vocabulary of
// an admission webhook. Everything a repository needs is refused of an image
// project here rather than ignored: a registry, a source connection, a
// production branch and a build root all read back as settings that took, and
// none of them would do anything.
func (s *Server) projectSource(
	ctx context.Context,
	w http.ResponseWriter,
	body createProjectRequest,
) (kitchenv1alpha1.ProjectSourceSpec, bool) {
	switch {
	case body.Repo == "" && body.Image == nil:
		badRequest(w, "a project is software that becomes a running application, and this names none: "+
			"send `repo` with the connection that reads it, or `image` with a repository somebody else "+
			"publishes and a tag or a digest of it")
		return kitchenv1alpha1.ProjectSourceSpec{}, false
	case body.Repo != "" && body.Image != nil:
		badRequest(w, "a project's source is one thing: `repo` is a repository this platform builds and "+
			"`image` is software somebody else built — send one of them, not both")
		return kitchenv1alpha1.ProjectSourceSpec{}, false
	case body.Image != nil:
		for _, refused := range []struct{ field, value string }{
			{"registry", body.Registry},
			{"connection", body.Connection},
			{"productionBranch", body.ProductionBranch},
		} {
			if refused.value == "" {
				continue
			}
			badRequest(w, "%s is a repository's setting, and this project's source is an image: "+
				"it builds nothing, pushes nothing and has no branch", refused.field)
			return kitchenv1alpha1.ProjectSourceSpec{}, false
		}
		image, err := appconfig.ImageSource("image", *body.Image)
		if err != nil {
			badRequest(w, "%s", err.Error())
			return kitchenv1alpha1.ProjectSourceSpec{}, false
		}
		// The pull credential, where one was named. A public image needs
		// none, which is why an empty connection is not an error here.
		if image.ConnectionRef != nil {
			if _, ok := s.requireConnection(ctx, w, "image.connection", image.ConnectionRef.Name,
				kitchenv1alpha1.CapabilityImageStore); !ok {
				return kitchenv1alpha1.ProjectSourceSpec{}, false
			}
		}
		return kitchenv1alpha1.ProjectSourceSpec{Image: image}, true
	}

	if owner, repo, ok := strings.Cut(body.Repo, "/"); !ok || owner == "" || repo == "" {
		badRequest(w, "repo must be the provider's owner/name form (got %q)", body.Repo)
		return kitchenv1alpha1.ProjectSourceSpec{}, false
	}
	if _, ok := s.requireConnection(ctx, w, "connection", body.Connection,
		kitchenv1alpha1.CapabilityGitSource); !ok {
		return kitchenv1alpha1.ProjectSourceSpec{}, false
	}
	if _, ok := s.requireConnection(ctx, w, "registry", body.Registry,
		kitchenv1alpha1.CapabilityImageStore); !ok {
		return kitchenv1alpha1.ProjectSourceSpec{}, false
	}
	branch := body.ProductionBranch
	if branch == "" {
		branch = defaultProductionBranch
	}
	return kitchenv1alpha1.ProjectSourceSpec{Git: &kitchenv1alpha1.GitSourceSpec{
		ConnectionRef:    kitchenv1alpha1.LocalObjectReference{Name: body.Connection},
		Repo:             body.Repo,
		ProductionBranch: branch,
	}}, true
}

// projectOrigin names where a project's software comes from, for the audit
// record and the log line: the repository, or the image reference.
func projectOrigin(source kitchenv1alpha1.ProjectSourceSpec) string {
	if source.HasRepository() {
		return source.GitSource().Repo
	}
	return source.ImageSource().Reference()
}

// previewsRefusal and previewsRefusalFor are the sentence a project with no
// repository gets when somebody asks it for previews. It is a refusal rather
// than a silent no, because a preview that never appears reads as a fault —
// which is the whole reason this is worded rather than merely enforced.
func previewsRefusal(project *kitchenv1alpha1.Project) string {
	return previewsRefusalFor(project.Name, project.Spec.Source)
}

func previewsRefusalFor(name string, source kitchenv1alpha1.ProjectSourceSpec) string {
	return fmt.Sprintf(
		"previews are environments for pull requests, and %q has no repository to open one against: "+
			"its source is the image %s. Nothing about it changes until that image does, so there is "+
			"nothing for a preview to show.",
		name, source.ImageSource().Reference())
}

// repositorySettingRefusal is the same shape of answer for the other settings
// that belong to a repository: the production branch and the review
// requirement made against it, and the four that say how a commit becomes an
// image.
//
// They are refused rather than ignored, which is the rule the whole of
// [patchProjectRequest] is written to: a build strategy stored on a project
// that builds nothing is a setting that reads back and does nothing, and the
// person who set it goes looking for what it changed. `settings` names the
// ones the request carried, as the sentence says them.
func repositorySettingRefusal(project *kitchenv1alpha1.Project, settings string) string {
	return fmt.Sprintf(
		"%s, and %q has no repository: its source is the image %s",
		settings, project.Name, project.Spec.Source.ImageSource().Reference())
}

// projectCreationDetails is the audit record of a create: where the software
// comes from, what reads and stores it, whether it is on the internet — and
// whatever the request declared about the project.
//
// The declaration half makes the record **privileged**, for the reason the
// settings route's is: a class and a designation decide what a policy may
// demand and how loudly an environment alerts, so the moment they were set has
// to be readable. For a project that declares them at creation, that moment is
// this one, and it would otherwise have no entry at all.
//
// It is written here rather than through `continuityChange.recordInto`, which
// pairs each value with the one it replaced: a create replaces nothing, and
// three `previous…` keys holding the empty string would read as a designation
// that had been taken away. A field the request did not carry is absent, the
// same way it is there.
func projectCreationDetails(
	project *kitchenv1alpha1.Project,
	body createProjectRequest,
	branch string,
	exposure kitchenv1alpha1.ProjectExposure,
) map[string]any {
	details := map[string]any{
		"source":           projectOrigin(project.Spec.Source),
		"repo":             body.Repo,
		"productionBranch": branch,
		"sourceConnection": body.Connection,
		"registry":         body.Registry,
		"exposure":         string(exposure.Normalized()),
	}
	for _, declared := range []struct {
		key   string
		asked *string
		value string
	}{
		{"dataClass", body.DataClass, string(project.Spec.DataClass)},
		{"criticality", body.Criticality, string(project.Spec.Criticality)},
		{"rto", body.RTO, string(project.Spec.RTO)},
		{"rpo", body.RPO, string(project.Spec.RPO)},
	} {
		if declared.asked == nil {
			continue
		}
		details["privileged"] = true
		details[declared.key] = declared.value
	}
	return details
}

func (s *Server) createProject(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	body := createProjectRequest{}
	if err := decodeBody(req, &body); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	body.Repo = strings.TrimSpace(body.Repo)
	body.Connection = strings.TrimSpace(body.Connection)
	body.Registry = strings.TrimSpace(body.Registry)
	body.ProductionBranch = strings.TrimSpace(body.ProductionBranch)
	body.RootDirectory = normalizeRootDirectory(body.RootDirectory)
	body.DockerfilePath = normalizeDockerfilePath(body.DockerfilePath)
	body.DockerfileTarget = normalizeDockerfileTarget(body.DockerfileTarget)

	if err := validateProjectName(body.Name, s.platformBaseDomain(ctx)); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	if err := checkBuildPath("rootDirectory", body.RootDirectory, withinRepository); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	if err := checkBuildPath("dockerfilePath", body.DockerfilePath, withinBuildRoot); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	if err := checkDockerfileTarget(body.DockerfileTarget); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	// Which kind of project this is, settled before anything else is
	// checked: the two ask for different fields, and every message below
	// depends on knowing which was meant.
	source, ok := s.projectSource(ctx, w, body)
	if !ok {
		return
	}
	// Checked before anything is recorded, so a name somebody already took
	// does not leave a record of a project that was never created. The Create
	// below still has to answer the same way, because two people can want
	// `shop` in the same second and only the API server can settle that.
	if !s.projectNameIsFree(ctx, w, body.Name) {
		return
	}

	branch := source.GitSource().ProductionBranch
	// A project with no repository has no pull requests to preview, so
	// previews are off and asking for them is refused rather than ignored.
	previews := source.HasRepository()
	if body.Previews != nil {
		if *body.Previews && !source.HasRepository() {
			badRequest(w, "%s", previewsRefusalFor(body.Name, source))
			return
		}
		previews = *body.Previews
	}
	// Absent leaves the CRD's default alone, which is public; anything else
	// is validated before a project is written, since a project created
	// public and corrected a minute later was on the internet for a minute.
	var exposure kitchenv1alpha1.ProjectExposure
	if strings.TrimSpace(body.Exposure) != "" {
		validated, err := exposureFromRequest(body.Exposure)
		if err != nil {
			badRequest(w, "%s", err.Error())
			return
		}
		exposure = validated
	}
	var registry *kitchenv1alpha1.RegistrySpec
	if source.HasRepository() {
		registry = &kitchenv1alpha1.RegistrySpec{
			ConnectionRef: kitchenv1alpha1.LocalObjectReference{Name: body.Registry},
		}
	}
	// The institution's declarations, validated before anything is written
	// and through the settings route's own helpers — the same words, the same
	// refusals, and the same reading of an empty string as "no designation"
	// rather than as a value.
	var dataClass kitchenv1alpha1.DataClass
	if body.DataClass != nil {
		classified, err := dataClassFromRequest(*body.DataClass)
		if err != nil {
			badRequest(w, "%s", err.Error())
			return
		}
		dataClass = classified
	}
	continuity, err := continuityFromRequest(body.Criticality, body.RTO, body.RPO)
	if err != nil {
		badRequest(w, "%s", err.Error())
		return
	}

	caller, _ := CallerFrom(ctx)
	project := &kitchenv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{
			Name:        body.Name,
			Namespace:   s.Namespace,
			Annotations: map[string]string{requestedByAnnotation: callerName(caller)},
		},
		Spec: kitchenv1alpha1.ProjectSpec{
			Source:   source,
			Registry: registry,
			Previews: kitchenv1alpha1.PreviewsSpec{Enabled: ptr.To(previews)},
			Exposure: exposure,
			Build: kitchenv1alpha1.ProjectBuildSpec{
				RootDirectory:    body.RootDirectory,
				DockerfilePath:   body.DockerfilePath,
				DockerfileTarget: body.DockerfileTarget,
			},
			DataClass: dataClass,
			// Creating a project is self-service, and the account that creates
			// one is its admin (docs/AUTH.md, "Who may do what"). The grant is
			// written here rather than implied, because implying it would mean
			// a second rule about who is an admin living outside spec.access —
			// and because a project whose creator is not written down is one
			// nobody can hand over.
			Access: creatorGrant(caller),
		},
	}
	continuity.apply(&project.Spec.Criticality, &project.Spec.RTO, &project.Spec.RPO)
	if !s.recorded(w, req, audit.Transition{
		Object:    project,
		Kind:      audit.KindProject,
		Operation: clickhouse.AuditCreate,
		To:        project.Name,
		Project:   project.Name,
		Reason:    fmt.Sprintf("project %s created from %s", project.Name, projectOrigin(source)),
		Details:   projectCreationDetails(project, body, branch, exposure),
	}) {
		return
	}
	if err := s.Client.Create(ctx, project); err != nil {
		if apierrors.IsAlreadyExists(err) {
			nameTaken(w, project.Name)
			return
		}
		s.writeError(w, err)
		return
	}
	s.log().Info("project created through the api",
		"project", project.Name, "source", projectOrigin(source), "caller", callerName(caller))
	s.Activity.Record(ctx, clickhouse.Event{
		Type:    clickhouse.EventProjectCreated,
		Project: project.Name,
		Message: fmt.Sprintf("project %s created from %s", project.Name, projectOrigin(source)),
		Actor:   callerName(caller),
	})
	writeJSON(w, http.StatusCreated, s.projectView(ctx, project))
}

// projectNameIsFree reports whether a project of that name can still be
// created, answering the request itself when it cannot.
func (s *Server) projectNameIsFree(ctx context.Context, w http.ResponseWriter, name string) bool {
	existing := &kitchenv1alpha1.Project{}
	switch err := s.Client.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: name}, existing); {
	case apierrors.IsNotFound(err):
		return true
	case err != nil:
		s.writeError(w, err)
		return false
	default:
		nameTaken(w, name)
		return false
	}
}

// nameTaken says the name has gone, and why there is nothing to appeal to.
//
// The raw AlreadyExists underneath it names a Kubernetes resource in a
// Kubernetes namespace, which is exactly the vocabulary the platform exists to
// keep out of a developer's day. What is worth saying instead is the rule:
// project names are one flat namespace under the base domain — every URL the
// platform generates is a subdomain of it — so there is no scope to qualify
// the name with, and the second person to want `shop` needs a different one.
func nameTaken(w http.ResponseWriter, name string) {
	writeJSON(w, http.StatusConflict, errorBody{Error: fmt.Sprintf(
		"the project name %q is taken: names are one flat namespace under the platform's base domain, "+
			"since every URL the platform generates is a subdomain of it, so they are "+
			"first-come-first-served — choose another name", name)})
}

// creatorGrant is the access list a new project starts with: its creator, as
// admin, named by the issuer's `sub`.
//
// The address is carried beside it so the list reads in `kubectl get -o yaml`
// and in a git diff; nothing resolves against it (see AccessSubject). A caller
// with no subject cannot happen — a token that names none is refused — so the
// empty case is a belt-and-braces guard against writing an entry that would
// match nobody.
func creatorGrant(caller Caller) []kitchenv1alpha1.AccessGrant {
	if caller.Subject == "" {
		return nil
	}
	return []kitchenv1alpha1.AccessGrant{{
		AccessSubject: kitchenv1alpha1.AccessSubject{Subject: caller.Subject, Email: caller.Email},
		Role:          kitchenv1alpha1.AccessRoleAdmin,
	}}
}

// patchProjectRequest carries the parts of a project a user can change after
// creating it. Every field is optional; absent ones keep their value. The
// repository and the two connections are deliberately not here: rebinding a
// project to another repository or registry is a different project.
type patchProjectRequest struct {
	ProductionBranch *string `json:"productionBranch,omitempty"`
	// RequirePullRequest refuses to build a production-branch commit the git
	// provider cannot say arrived through a reviewed pull request. It is an
	// admin's setting because it is a decision about how the project is run,
	// not about a deploy.
	RequirePullRequest *bool `json:"requirePullRequest,omitempty"`
	Previews           *bool `json:"previews,omitempty"`
	PreviewsProtected  *bool `json:"previewsProtected,omitempty"`
	// PreviewsMax is this project's own ceiling on live preview
	// environments, overriding the platform's `previewsMaxPerProject`
	// (#294). `0` is no ceiling for this project, and a **negative** number
	// clears the override so the project takes the platform's again — the
	// same shape as an empty string clearing a text setting, since 0 is a
	// setting here and cannot also mean "unset".
	PreviewsMax *int32 `json:"previewsMax,omitempty"`
	// PreviewsForks is what a pull request opened from a fork of this
	// project's repository gets: `none` (the default — no build, no preview,
	// no credential), `build` (the commit is built and nothing is published),
	// or `full` (a fork is treated as the project's own branch). It is an
	// admin's setting because it is a decision about who may run code with
	// this project's secrets (#422), and the platform's
	// `previewsForksMax` is the most it may be set to.
	PreviewsForks *string `json:"previewsForks,omitempty"`
	// Exposure is whether this project is on the internet: `public`, or
	// `internal` for one that exists to be called by other applications.
	// Turning it internal takes every environment's route, hostname and
	// certificate away on the next reconcile, previews included, and turning
	// it back gives them back — the address is generated from the project's
	// name, so nothing about it was lost.
	//
	// It is an admin's setting for the reason the fork policy is: it decides
	// who can reach this project's code, and a developer changing it would
	// be a developer publishing a service somebody deliberately kept off the
	// internet.
	Exposure       *string `json:"exposure,omitempty"`
	BuildStrategy  *string `json:"buildStrategy,omitempty"`
	DockerfilePath *string `json:"dockerfilePath,omitempty"`
	// DockerfileTarget is the stage of a multi-stage Dockerfile to ship; an
	// empty string clears it, which is the file's last stage again.
	DockerfileTarget *string `json:"dockerfileTarget,omitempty"`
	RootDirectory    *string `json:"rootDirectory,omitempty"`
	// SkipUnchanged asks the platform not to build a push whose source under
	// `rootDirectory` is byte-identical to the one the last build used
	// (#500) — the monorepo fan-out, answered by the git tree object rather
	// than by a path filter somebody has to maintain.
	//
	// It is off by default and stays the project's own answer, because a
	// repository whose services share code *outside* their root directories
	// wants the fan-out and the platform cannot tell the two kinds apart.
	SkipUnchanged *bool `json:"skipUnchanged,omitempty"`
	// Env is on this request only so that it can be refused by name. This
	// route is the project's own settings and is the admin's; environment
	// variables are the day job and are the developer's, on
	// PATCH /projects/{name}/env. Decoding refuses a field it has never heard
	// of, so leaving Env off the struct would answer with an unknown-field
	// error — true, and no help at all to a client that used to send it here.
	// Dropping it silently would be worse: a lost write that read as a
	// successful one.
	Env      *[]envVarRequest `json:"env,omitempty"`
	Port     *int32           `json:"port,omitempty"`
	Replicas *int32           `json:"replicas,omitempty"`
	CPU      *string          `json:"cpu,omitempty"`
	Memory   *string          `json:"memory,omitempty"`
	// Health is what the platform asks the application before it sends
	// anyone to it, and how often. Sending it replaces the whole check;
	// sending `{}` restores the default one, which is a TCP connect to the
	// container's port — every environment is probed either way.
	Health *healthRequest `json:"health,omitempty"`
	// Security is the posture every workload of this project runs under —
	// the web process, its workers, its services and its scheduled runs —
	// unless one of them declares its own, which is a workload's `security`
	// in `processes` and is merged over this field by field (#399). Sending
	// it replaces the whole posture; sending `{}` takes it back off,
	// restoring the platform's default, which every workload runs under
	// either way.
	Security *securityRequest `json:"security,omitempty"`
	// Init is what the *web* process prepares inside the volumes it mounts
	// before its own container starts (#348): directories that have to
	// exist, and configuration files seeded in once. A named workload's own
	// is on its entry of `processes`, since a volume claim names the one
	// process that mounts it.
	//
	// It replaces the whole declaration and `[]` clears it, the way the
	// process list and the file list do: the list is short, ordered by
	// nothing, and a merge would leave no way to delete an entry.
	Init *[]volumeInitRequest `json:"init,omitempty"`
	// Command replaces the image's entrypoint and Args its arguments, in
	// exec form: a list of words, never a shell line. PreviewArgs replaces
	// Args in preview environments, the way an environment variable's
	// previewValue replaces its value — same commit, same artifact,
	// different flags.
	//
	// Each replaces its whole list and `[]` clears it — which for
	// PreviewArgs is how an override is taken away, since an empty override
	// is no override just as an empty previewValue is. Leaving a field out
	// keeps whatever it had.
	Command     *[]string `json:"command,omitempty"`
	Args        *[]string `json:"args,omitempty"`
	PreviewArgs *[]string `json:"previewArgs,omitempty"`
	// Singleton declares that two of this workload must never run at once,
	// which deploys it by stopping the old copy before starting the new one.
	// It refuses `replicas` above 1 rather than clamping it: a value quietly
	// lowered reads back as a setting that did not take.
	Singleton *bool `json:"singleton,omitempty"`
	// NotRequestDriven declares that this workload does work nobody asked
	// for, which turns idling off for every one of the project's
	// environments — previews included, which is where it matters, since
	// previews idle by default. The environment says so in its ScaleToZero
	// condition rather than merely not idling.
	NotRequestDriven *bool `json:"notRequestDriven,omitempty"`
	// PromotionStages replaces the project's staged pipeline wholesale, in
	// promotion order; an empty list removes it, restoring the default
	// build-straight-to-production flow. The stages are topology — what each
	// environment demands stays on the Environment, owned by its owners —
	// which is why arranging them is the project admin's.
	PromotionStages *[]promotionStageRequest `json:"promotionStages,omitempty"`
	// DataClass classifies the data this project handles: public, internal,
	// confidential or strictlyConfidential; an empty string removes the
	// classification. The change is always allowed — including one that
	// leaves environments rated below the new class, which the promotion
	// rule and the compliance inventory surface as non-compliance rather
	// than the API refusing the correction — and it is audit-logged with
	// the previous value, as a privileged record.
	DataClass *string `json:"dataClass,omitempty"`
	// Criticality designates how much it matters that this project's function
	// keeps working: nonCritical, important or critical; an empty string
	// removes the designation. RTO and RPO are its disruption tolerances,
	// as Go durations of whole hours and minutes ("4h", "30m"); empty
	// removes them.
	//
	// All three are the institution's inputs, not the platform's judgement —
	// Kitchen refuses nothing on them and gates no deployment behind them.
	// What they change is the mapping (GET /compliance/criticality), what the
	// policy engine can be asked, and how loudly this project's production
	// environments alert. Each change is audit-logged with the previous
	// value, as a privileged record, for the same reason a data class is.
	Criticality *string `json:"criticality,omitempty"`
	RTO         *string `json:"rto,omitempty"`
	RPO         *string `json:"rpo,omitempty"`
	// Processes replaces the project's other workloads wholesale — its
	// workers, its scheduled jobs and the services the rest of the unit talks
	// to; an empty list removes them all. It is here, on the settings route,
	// rather than on a route of its own because what a project ships and how
	// much of it it runs is one decision — the same admin who sets the
	// replica count and the resources of the web process sets the workers'.
	//
	// It is also why a repository that ships four images is one project with
	// four entries here rather than four projects, or a tier above the
	// project: the deployable unit is the project, and a tier above it would
	// double every route in this table (#271).
	//
	// The list is the project's declaration, so it reaches an environment only
	// through the next Release: an existing environment keeps running the
	// workloads its release declared until something builds. That is the same
	// rule the port and the replica count follow, and it is what makes a
	// rollback exact.
	Processes *[]processRequest `json:"processes,omitempty"`
	// Files replaces the project's configuration files wholesale, in the
	// same read-modify-write bargain the variables make: a file whose
	// `content` the request leaves out keeps the content it has, which is
	// what lets a client that was never shown a secret file's content send
	// the rest of the list back.
	//
	// An empty list removes every file. A file marked `secret` carries no
	// content here at all — that is
	// PUT /projects/{name}/files/{file}, which no response reads back — and
	// sending one with content is refused rather than stored in the clear.
	//
	// Like the process list it is the project's declaration, so it reaches an
	// environment only through the next Release. A file is frozen into the
	// snapshot for exactly that reason: a rollback restores the file its
	// release ran with.
	Files *[]fileRequest `json:"files,omitempty"`
	// Offers replaces the project's offerings wholesale, in the same shape
	// as the workload list and for the same reason: an offering is part of
	// what this project *is*, and the admin who decides what it runs decides
	// what it answers to. An empty list withdraws every offering — which
	// leaves the consumers' claims Failed, saying that the offering they
	// name is gone, so it is a decision with somebody else on the other end
	// of it.
	//
	// `visibility` is the field this route exists for. The rest of an
	// offering may be declared in kitchen.json — which workload answers and
	// what it speaks are facts about the code — and a file that declares who
	// may bind is refused, because a grant anybody with push access could
	// widen is not a grant.
	Offers *[]offeringRequest `json:"offers,omitempty"`
	// Image is which version of the web process's image this project runs,
	// on a project whose source is an image somebody else published. It is
	// how a vendored project is upgraded — a security release, a new
	// minor — and the only way a pinned one moves at all.
	//
	// The version is replaced as a pair: `tag` and `digest` are what is
	// sent, and one left out is cleared, because a tag kept beside a new
	// digest would be the strictest form ("this tag, and it must still be
	// this content") asserting something nobody said. `repository` may be
	// left out, keeping the one the project has. The pull credential and the
	// signature expectation are not on this request and keep what they are.
	//
	// The change starts an acquisition at once rather than waiting out the
	// digest poll's interval, and reaches the environments the way every
	// acquisition does: as a new Release, rolled out and rolled back like any
	// other.
	Image *imageVersionRequest `json:"image,omitempty"`
}

// imageVersionRequest is the version half of a vendored image — see
// patchProjectRequest.Image.
type imageVersionRequest struct {
	Repository *string `json:"repository,omitempty"`
	Tag        string  `json:"tag,omitempty"`
	Digest     string  `json:"digest,omitempty"`
}

// applyImageVersion writes a requested version onto a vendored project's web
// image, validated by the same function a project's creation is. It answers
// whether the reference the platform follows moved, which is what decides
// whether the change is worth an acquisition.
func applyImageVersion(project *kitchenv1alpha1.Project, request imageVersionRequest) (bool, error) {
	current := project.Spec.Source.ImageSource()
	asked := appconfig.Image{
		Repository: current.Repository,
		Tag:        request.Tag,
		Digest:     request.Digest,
	}
	if request.Repository != nil {
		asked.Repository = *request.Repository
	}
	validated, err := appconfig.ImageSource("image", asked)
	if err != nil {
		return false, err
	}
	next := project.Spec.Source.Image.DeepCopy()
	next.Repository, next.Tag, next.Digest = validated.Repository, validated.Tag, validated.Digest
	project.Spec.Source.Image = next
	return next.Reference() != current.Reference(), nil
}

// fileRequest and the validation behind it live in internal/appconfig, for
// the reason processRequest does: a repository's kitchen.json is a second way
// to declare the same file, and one shape is the only way two validators
// agree.
type fileRequest = appconfig.File

// filesFromRequest turns the request's files into the spec's. `stored` is
// what the project holds — consulted only for the content of a file whose
// request left it out — and `processes` the workloads a file may name.
func filesFromRequest(
	requests []fileRequest,
	stored []kitchenv1alpha1.ConfigFile,
	processes []kitchenv1alpha1.ProcessSpec,
) ([]kitchenv1alpha1.ConfigFile, error) {
	names := make([]string, 0, len(processes))
	for _, process := range processes {
		names = append(names, process.Name)
	}
	return appconfig.Files(requests, stored, names)
}

// criticalityFromRequest validates one criticality value, empty meaning
// undesignated. The refusal names the vocabulary, in order.
func criticalityFromRequest(value string) (kitchenv1alpha1.Criticality, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	designation := kitchenv1alpha1.Criticality(value)
	if !designation.Designated() {
		names := make([]string, 0, len(kitchenv1alpha1.Criticalities()))
		for _, c := range kitchenv1alpha1.Criticalities() {
			names = append(names, string(c))
		}
		return "", fmt.Errorf(
			"criticality must be one of %s, in ascending order, or empty to remove the designation (got %q)",
			strings.Join(names, ", "), value)
	}
	return designation, nil
}

// toleranceFromRequest validates one rto or rpo, empty meaning undeclared.
// The refusal spells the format out rather than echoing the CRD's pattern,
// because a caller who wrote "4 hours" needs to be told what to write instead.
func toleranceFromRequest(field, value string) (kitchenv1alpha1.Tolerance, error) {
	tolerance := kitchenv1alpha1.Tolerance(strings.TrimSpace(value))
	if !tolerance.Declared() {
		return "", nil
	}
	if !tolerance.Valid() {
		return "", fmt.Errorf(
			"%s must be a duration of whole hours and minutes — \"4h\", \"30m\", \"1h30m\", "+
				"\"0m\" for none at all — or empty to remove it (got %q)", field, value)
	}
	return tolerance, nil
}

// dataClassFromRequest validates one dataClass value, empty meaning
// unclassify. The refusal names the vocabulary, in order.
func dataClassFromRequest(value string) (kitchenv1alpha1.DataClass, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	class := kitchenv1alpha1.DataClass(value)
	if !class.Classified() {
		classes := kitchenv1alpha1.DataClasses()
		names := make([]string, 0, len(classes))
		for _, c := range classes {
			names = append(names, string(c))
		}
		return "", fmt.Errorf("dataClass must be one of %s, in ascending sensitivity, or empty to unclassify (got %q)",
			strings.Join(names, ", "), value)
	}
	return class, nil
}

// exposureFromRequest validates one exposure value. Only the two words are
// accepted: a caller that means "leave it as it is" leaves the field out, and
// an empty string is a value somebody did not mean rather than a third
// setting. The refusal names the vocabulary and what each word does, because
// the difference between the two is the whole of whether this project is on
// the internet.
func exposureFromRequest(value string) (kitchenv1alpha1.ProjectExposure, error) {
	exposure := kitchenv1alpha1.ProjectExposure(strings.TrimSpace(value))
	switch exposure {
	case kitchenv1alpha1.ExposurePublic, kitchenv1alpha1.ExposureInternal:
		return exposure, nil
	default:
		return "", fmt.Errorf(
			"exposure must be public — every environment published at a generated hostname — or internal, "+
				"which publishes none of them and leaves them reachable inside the cluster only (got %q)",
			value)
	}
}

// internalProjectRefusal is what an internal project answers to a request for
// something that only means anything on a public address. Both callers name
// the thing being asked for, so the sentence says what was refused and how to
// stop it being refused.
func internalProjectRefusal(project *kitchenv1alpha1.Project, asked string) string {
	return fmt.Sprintf(
		"%s: project %q is internal (spec.exposure), so none of its environments is published — no route, "+
			"no hostname and no certificate. Set the project's exposure to public first if it should be "+
			"on the internet",
		asked, project.Name)
}

// promotionStageRequest is one rung of the pipeline as a PATCH names it.
type promotionStageRequest struct {
	Name        string `json:"name"`
	Environment string `json:"environment"`
	AutoPromote bool   `json:"autoPromote,omitempty"`
}

// promotionStagesFromRequest validates and converts a replacement pipeline.
// An environment a stage names either does not exist yet — the first build
// for the stage creates it — or must belong to this project: a stage naming a
// stranger's environment would point the project's builds at it.
func (s *Server) promotionStagesFromRequest(
	ctx context.Context, project *kitchenv1alpha1.Project, stages []promotionStageRequest,
) (*kitchenv1alpha1.PromotionPolicySpec, error) {
	if len(stages) == 0 {
		return nil, nil
	}
	spec := &kitchenv1alpha1.PromotionPolicySpec{}
	names, environments := map[string]bool{}, map[string]bool{}
	for _, stage := range stages {
		name := strings.TrimSpace(stage.Name)
		environment := strings.TrimSpace(stage.Environment)
		if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
			return nil, fmt.Errorf("stage name %q is not a DNS label: lower-case letters, digits and dashes", stage.Name)
		}
		if environment == "" {
			return nil, fmt.Errorf("stage %q names no environment", name)
		}
		if names[name] {
			return nil, fmt.Errorf("stage %q appears twice", name)
		}
		if environments[environment] {
			return nil, fmt.Errorf("environment %q appears in two stages", environment)
		}
		names[name], environments[environment] = true, true

		env := &kitchenv1alpha1.Environment{}
		if err := s.get(ctx, environment, env); err == nil {
			if env.Spec.ProjectRef.Name != project.Name {
				return nil, fmt.Errorf("environment %q belongs to project %q, not %q",
					environment, env.Spec.ProjectRef.Name, project.Name)
			}
		} else if !apierrors.IsNotFound(err) {
			return nil, err
		}
		spec.Stages = append(spec.Stages, kitchenv1alpha1.PromotionStage{
			Name:        name,
			Environment: environment,
			AutoPromote: stage.AutoPromote,
		})
	}
	return spec, nil
}

// patchProjectEnvRequest is the whole of the environment-variable write: the
// list, which replaces the project's.
//
// It is a pointer so that a body carrying no `env` at all is refused rather
// than read as "replace the list with nothing". Clearing every variable is a
// thing somebody may well mean, and `{"env": []}` is how they say it — but an
// empty body is a client that forgot the field, and answering that by deleting
// the project's configuration is not a reading of it anybody wants.
type patchProjectEnvRequest struct {
	Env *[]envVarRequest `json:"env"`
}

// envVarRequest is one variable on its way in. It no longer mirrors
// envVarView, because a value only travels one way: a client cannot write back
// a value it was never shown. An absent value therefore keeps the stored one
// and an empty one clears it — the same bargain a connection's credential
// fields make. At most one source may be set.
type envVarRequest struct {
	Name         string      `json:"name"`
	Value        *string     `json:"value,omitempty"`
	PreviewValue *string     `json:"previewValue,omitempty"`
	FromSecret   *keyRefView `json:"fromSecret,omitempty"`
	FromClaim    *keyRefView `json:"fromClaim,omitempty"`
	// Environments is a pointer because a client that has never heard of it
	// leaves it out, and that has to keep what is stored: read as "none", it
	// would put a staging environment back on production's database. An empty
	// list is how somebody says none.
	Environments *[]environmentEnvVarRequest `json:"environments,omitempty"`
}

// environmentEnvVarRequest is a variable's source in one named environment. An
// entry naming no source keeps the one it has, whichever kind that is.
type environmentEnvVarRequest struct {
	Name       string      `json:"name"`
	Value      *string     `json:"value,omitempty"`
	FromSecret *keyRefView `json:"fromSecret,omitempty"`
	FromClaim  *keyRefView `json:"fromClaim,omitempty"`
}

// envVarsFromRequest turns the request's variables into the spec's, refusing
// ambiguity: a variable naming two sources would silently prefer one of them.
//
// The list replaces the project's, but a variable whose value the request left
// out keeps the value the variable of that name already had. That is what
// makes "read the project, edit, write back" survive the API not reading
// values back: the client has nothing to send for the variables it is not
// changing. A variable being repointed at a secret or a claim keeps nothing —
// the reference is what replaces the value.
//
// A `fromSecret` is bounded as well as well-formed: it may name a Secret of
// the project's, and not one of the platform's own in the same namespace. See
// internal/controller/appsecretrefs.go for which those are and why the rule is
// a name rather than a lookup.
//
// `admit` answers whether an environment may be named, and is asked only about
// one a variable did not already name.
func envVarsFromRequest(
	vars []envVarRequest, existing []kitchenv1alpha1.EnvVar, admit func(environment string) error,
) ([]kitchenv1alpha1.EnvVar, error) {
	stored := make(map[string]kitchenv1alpha1.EnvVar, len(existing))
	for _, v := range existing {
		stored[v.Name] = v
	}
	out := make([]kitchenv1alpha1.EnvVar, 0, len(vars))
	seen := map[string]bool{}
	for _, v := range vars {
		name := strings.TrimSpace(v.Name)
		if name == "" {
			return nil, errors.New("every env var needs a name")
		}
		if seen[name] {
			return nil, fmt.Errorf("env var %q appears twice", name)
		}
		seen[name] = true
		value, previewValue := v.Value, v.PreviewValue
		if v.FromSecret == nil && v.FromClaim == nil {
			if prior, ok := stored[name]; ok {
				if value == nil {
					value = &prior.Value
				}
				if previewValue == nil {
					previewValue = &prior.PreviewValue
				}
			}
		}
		spec := kitchenv1alpha1.EnvVar{Name: name}
		var err error
		spec.Value, spec.SecretRef, spec.FromResourceClaim, err = envSourceFromRequest(
			name, value, v.FromSecret, v.FromClaim)
		if err != nil {
			return nil, err
		}
		if previewValue != nil {
			spec.PreviewValue = *previewValue
		}
		spec.Environments, err = environmentValuesFromRequest(name, v.Environments, stored[name].Environments, admit)
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, nil
}

// envSourceFromRequest reads the one source a variable names, for the variable
// itself and for its entry in one environment alike.
func envSourceFromRequest(
	name string, value *string, fromSecret, fromClaim *keyRefView,
) (string, *kitchenv1alpha1.SecretKeySelector, *kitchenv1alpha1.ResourceClaimKeySelector, error) {
	sources := 0
	if value != nil && *value != "" {
		sources++
	}
	if fromSecret != nil {
		sources++
	}
	if fromClaim != nil {
		sources++
	}
	if sources > 1 {
		return "", nil, nil, fmt.Errorf(
			"env var %q names more than one source: use value, fromSecret or fromClaim, not several", name)
	}
	if fromSecret != nil {
		if fromSecret.Name == "" || fromSecret.Key == "" {
			return "", nil, nil, fmt.Errorf("env var %q: fromSecret needs both a name and a key", name)
		}
		// A reference reaches the application namespace, and the platform
		// keeps its own synced credentials there too — the registry's
		// docker config and the git token, both shared by every project
		// on their Connection. Naming one would be this API handing back
		// a credential it is careful never to read (#426).
		if err := controller.CheckEnvSecretRef(name, fromSecret.Name); err != nil {
			return "", nil, nil, err
		}
		return "", &kitchenv1alpha1.SecretKeySelector{Name: fromSecret.Name, Key: fromSecret.Key}, nil, nil
	}
	if fromClaim != nil {
		if fromClaim.Name == "" || fromClaim.Key == "" {
			return "", nil, nil, fmt.Errorf("env var %q: fromClaim needs both a name and a key", name)
		}
		return "", nil, &kitchenv1alpha1.ResourceClaimKeySelector{Name: fromClaim.Name, Key: fromClaim.Key}, nil
	}
	if value == nil {
		return "", nil, nil, nil
	}
	return *value, nil, nil, nil
}

// environmentValuesFromRequest is one variable's per-environment entries after
// a write. No list keeps the stored entries, whatever else about the variable
// changed; a list replaces them, and an entry in it naming no source keeps the
// source that environment already had — a client that was shown `set: true`
// has nothing else to send.
//
// An entry with no source for an environment that had none is refused: it is a
// variable renamed out from under its values, and storing it would hand that
// environment an empty string.
func environmentValuesFromRequest(
	variable string,
	asked *[]environmentEnvVarRequest,
	existing []kitchenv1alpha1.EnvironmentEnvVar,
	admit func(environment string) error,
) ([]kitchenv1alpha1.EnvironmentEnvVar, error) {
	if asked == nil {
		return existing, nil
	}
	stored := make(map[string]kitchenv1alpha1.EnvironmentEnvVar, len(existing))
	for _, own := range existing {
		stored[own.Name] = own
	}
	out := make([]kitchenv1alpha1.EnvironmentEnvVar, 0, len(*asked))
	seen := map[string]bool{}
	for _, own := range *asked {
		environment := strings.TrimSpace(own.Name)
		if environment == "" {
			return nil, fmt.Errorf("env var %q: every entry in environments needs the environment's name", variable)
		}
		if seen[environment] {
			return nil, fmt.Errorf("env var %q names environment %q twice", variable, environment)
		}
		seen[environment] = true

		prior, had := stored[environment]
		if !had {
			if err := admit(environment); err != nil {
				return nil, fmt.Errorf("env var %q: %w", variable, err)
			}
		}
		if own.Value == nil && own.FromSecret == nil && own.FromClaim == nil {
			if !had {
				return nil, fmt.Errorf(
					"env var %q has no value for environment %q: send a value, fromSecret or fromClaim",
					variable, environment)
			}
			out = append(out, prior)
			continue
		}
		entry := kitchenv1alpha1.EnvironmentEnvVar{Name: environment}
		var err error
		entry.Value, entry.SecretRef, entry.FromResourceClaim, err = envSourceFromRequest(
			variable, own.Value, own.FromSecret, own.FromClaim)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, nil
}

// admitEnvironmentValue says whether a variable may be given a value in this
// environment: one of the project's durable environments, or one its pipeline
// names and no build has created yet — the value has to be there before the
// first deploy, which is the one that runs the migrations.
func (s *Server) admitEnvironmentValue(
	ctx context.Context, project *kitchenv1alpha1.Project, name string,
) error {
	env := &kitchenv1alpha1.Environment{}
	err := s.get(ctx, name, env)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err == nil && env.Spec.ProjectRef.Name == project.Name {
		if env.Spec.Type == kitchenv1alpha1.EnvironmentPreview {
			return fmt.Errorf("%q is a preview, which comes and goes with its pull request: use previewValue, "+
				"or the claim's preview mode", name)
		}
		return nil
	}
	if apierrors.IsNotFound(err) && (name == controller.ProductionTargetEnvironmentName(project) ||
		project.Spec.Promotion.StageIndex(name) >= 0) {
		return nil
	}
	// Somebody else's environment is answered as one that is not there.
	return fmt.Errorf("project %q has no environment %q: declare it, or name it in the pipeline, first",
		project.Name, name)
}

// applyResource sets one compute resource as both request and limit —
// applications get the guaranteed class, not a burstable surprise — or clears
// it for an empty value.
func applyResource(resources *corev1.ResourceRequirements, name corev1.ResourceName, value string) error {
	return appconfig.ApplyResource(resources, name, value)
}

// applyProjectBuildAndRuntime sets the build and runtime half of a settings
// PATCH: how the image is built, and what the Deployment asks for once it is.
// It is lifted out of patchProject because that handler is one long sequence
// of "was this field sent", and two features arriving at once pushed the
// sequence past what gocyclo will read. Nothing here touches the cluster or
// the caller — it edits the object in place and hands back the refusal for
// patchProject to write, so the handler keeps every response in one place.
// applyProjectPreviews writes the preview settings — whether pull requests get
// an environment, whether it is gated behind platform login, how many of them
// may be live at once, and what a fork's pull request gets. It answers false
// when it has already written a refusal.
//
// It is a function of its own rather than four blocks in patchProject
// because they belong together and patchProject is already at the
// complexity the linter allows.
//
// `forksCeiling` is the platform's `previews.forksMax`, which is why this
// takes an argument the other appliers do not: asking for more than the estate
// allows is refused here in words rather than clamped in silence, so an admin
// who sets `full` and would have got `build` finds out at the moment they ask.
func applyProjectPreviews(
	w http.ResponseWriter,
	project *kitchenv1alpha1.Project,
	body patchProjectRequest,
	forksCeiling kitchenv1alpha1.ForkPolicy,
) bool {
	if body.Previews != nil {
		if *body.Previews && !project.Spec.Source.HasRepository() {
			badRequest(w, "%s", previewsRefusal(project))
			return false
		}
		project.Spec.Previews.Enabled = body.Previews
	}
	if body.PreviewsProtected != nil {
		project.Spec.Previews.Protected = body.PreviewsProtected
	}
	if body.PreviewsMax != nil {
		// A negative number clears the project's own ceiling, so it takes the
		// platform's again: 0 is a setting here — no ceiling for this project
		// — and cannot also mean "unset".
		if *body.PreviewsMax < 0 {
			project.Spec.Previews.Max = nil
		} else {
			project.Spec.Previews.Max = body.PreviewsMax
		}
	}
	if body.PreviewsForks != nil {
		forks := kitchenv1alpha1.ForkPolicy(strings.TrimSpace(*body.PreviewsForks))
		switch forks {
		case kitchenv1alpha1.ForkPolicyNone, kitchenv1alpha1.ForkPolicyBuild, kitchenv1alpha1.ForkPolicyFull:
			// The ceiling is checked only against a value that moves. A
			// project already above it — set before the operator lowered it,
			// or by kubectl — is clamped at read time and left as written, and
			// re-sending what it already says must not be what stops somebody
			// saving an unrelated setting on the same form.
			if forks != project.Spec.Previews.Forks.Normalized() && forks.AtMost(forksCeiling) != forks {
				badRequest(w, "this platform allows a project to give a fork pull request at most %q "+
					"(spec.previews.forksMax), so %q is refused: ask an operator to raise it",
					forksCeiling, forks)
				return false
			}
			project.Spec.Previews.Forks = forks
		default:
			badRequest(w, "previewsForks must be none, build or full (got %q): "+
				"none gives a fork pull request nothing, build compiles its commit and "+
				"publishes nothing, full treats a fork as the project's own", *body.PreviewsForks)
			return false
		}
	}
	return true
}

// forksCeiling is the platform's ceiling on what a project may give a fork
// pull request. A singleton the API cannot read gives the compiled-in ceiling,
// which forbids nothing: the safe default is on the project (`none`), and a
// ceiling that clamped to `none` on a failed read would refuse a write that
// was always going to be allowed.
func (s *Server) forksCeiling(ctx context.Context) kitchenv1alpha1.ForkPolicy {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := s.Client.Get(ctx, types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
		return kitchenv1alpha1.ForkPolicyFull
	}
	return kitchen.Spec.Previews.EffectiveForksMax()
}

func applyProjectBuildAndRuntime(project *kitchenv1alpha1.Project, body patchProjectRequest) error {
	if body.BuildStrategy != nil {
		strategy := kitchenv1alpha1.BuildStrategy(strings.TrimSpace(*body.BuildStrategy))
		switch strategy {
		case kitchenv1alpha1.BuildStrategyAuto, kitchenv1alpha1.BuildStrategyDockerfile, kitchenv1alpha1.BuildStrategyBuildpacks:
			project.Spec.Build.Strategy = strategy
		default:
			return fmt.Errorf("buildStrategy must be auto, dockerfile or buildpacks (got %q)", *body.BuildStrategy)
		}
	}
	if body.DockerfilePath != nil {
		dockerfile := normalizeDockerfilePath(*body.DockerfilePath)
		if err := checkBuildPath("dockerfilePath", dockerfile, withinBuildRoot); err != nil {
			return err
		}
		project.Spec.Build.DockerfilePath = dockerfile
	}
	if body.DockerfileTarget != nil {
		target := normalizeDockerfileTarget(*body.DockerfileTarget)
		if err := checkDockerfileTarget(target); err != nil {
			return err
		}
		project.Spec.Build.DockerfileTarget = target
	}
	if body.RootDirectory != nil {
		root := normalizeRootDirectory(*body.RootDirectory)
		if err := checkBuildPath("rootDirectory", root, withinRepository); err != nil {
			return err
		}
		project.Spec.Build.RootDirectory = root
	}
	if body.SkipUnchanged != nil {
		project.Spec.Build.SkipUnchanged = *body.SkipUnchanged
	}
	if body.Port != nil {
		// Zero is not "no port": it is the project handing the question back
		// to the platform, which answers it from the framework each build
		// detects. Anything else is a port someone chose.
		if *body.Port < 0 || *body.Port > 65535 {
			return fmt.Errorf("port must be between 1 and 65535, or 0 to derive it from the detected framework (got %d)", *body.Port)
		}
		project.Spec.Runtime.Port = *body.Port
	}
	if body.Replicas != nil {
		if *body.Replicas < 1 {
			return fmt.Errorf("replicas must be at least 1 (got %d) — production never scales to zero", *body.Replicas)
		}
		project.Spec.Runtime.Replicas = body.Replicas
	}
	if body.Singleton != nil {
		project.Spec.Runtime.Singleton = *body.Singleton
	}
	if body.NotRequestDriven != nil {
		project.Spec.Runtime.NotRequestDriven = *body.NotRequestDriven
	}
	// Checked after both, because a PATCH may carry either one alone: the
	// combination is what is refused, and it is refused here so the caller
	// reads a sentence rather than the CRD's admission rule quoting CEL at
	// them. The same rule is on the CRD, since not everything writes here.
	if project.Spec.Runtime.Singleton && project.Spec.Runtime.Replicas != nil && *project.Spec.Runtime.Replicas > 1 {
		return fmt.Errorf(
			"this project declares its workload a singleton, so it cannot run %d replicas: "+
				"set replicas to 1, or turn singleton off",
			*project.Spec.Runtime.Replicas)
	}
	if body.CPU != nil {
		if err := applyResource(&project.Spec.Runtime.Resources, corev1.ResourceCPU, strings.TrimSpace(*body.CPU)); err != nil {
			return err
		}
	}
	if body.Memory != nil {
		if err := applyResource(&project.Spec.Runtime.Resources, corev1.ResourceMemory, strings.TrimSpace(*body.Memory)); err != nil {
			return err
		}
	}
	return applyProjectRuntimeDeclarations(project, body)
}

// applyProjectRuntimeDeclarations is the half of the runtime that is a whole
// declaration rather than a scalar: the health check, the security posture,
// what the web process prepares inside its volumes, and the three exec-form
// lists. Each replaces what it describes outright, and each is validated by
// the same code a kitchen.json goes through.
//
// It is a function of its own because the caller is one long sequence of
// independent field assignments and this is where the sequence stops being
// one: everything here parses something.
func applyProjectRuntimeDeclarations(project *kitchenv1alpha1.Project, body patchProjectRequest) error {
	if body.Health != nil {
		health, err := healthFromRequest(*body.Health, "health", false)
		if err != nil {
			return err
		}
		project.Spec.Runtime.Health = health
	}
	if body.Security != nil {
		security, err := securityFromRequest(*body.Security, "security")
		if err != nil {
			return err
		}
		project.Spec.Runtime.Security = security
	}
	if body.Init != nil {
		init, err := appconfig.VolumeInits(*body.Init, "the web process")
		if err != nil {
			return err
		}
		project.Spec.Runtime.Init = init
	}
	// Exec form throughout, so nothing here is split, quoted or handed to a
	// shell: the words arrive as words and reach the container as words.
	// An empty list is kept as an empty list rather than folded to nil,
	// because "started with no arguments" is a thing to be able to say.
	for _, list := range []struct {
		words *[]string
		into  *[]string
	}{
		{body.Command, &project.Spec.Runtime.Command},
		{body.Args, &project.Spec.Runtime.Args},
		{body.PreviewArgs, &project.Spec.Runtime.PreviewArgs},
	} {
		if list.words != nil {
			*list.into = *list.words
		}
	}
	return nil
}

// refusedWorkloadBuiltFromNoRepository answers the request when a workload
// declares a build and the project has no repository to build it from, and
// reports whether it did.
//
// It is the one cross-field rule a workload's own spec cannot state — `image`
// and `build` exclude each other there, and neither knows what the project's
// source is — so the CRD carries it as a CEL rule and this carries it as a
// sentence, the way the singleton pair does: a caller who asked for the wrong
// one of two answers is told which one is available here rather than handed
// CEL.
func refusedWorkloadBuiltFromNoRepository(
	w http.ResponseWriter, project *kitchenv1alpha1.Project, processes []kitchenv1alpha1.ProcessSpec,
) bool {
	if project.Spec.Source.HasRepository() {
		return false
	}
	for _, workload := range processes {
		if workload.Build == nil {
			continue
		}
		badRequest(w, "workload %q is built from the repository, and %q has no repository: "+
			"its source is the image %s, so every workload of it runs an image somebody else "+
			"built — give %q an `image` instead of a `build`",
			workload.Name, project.Name, project.Spec.Source.ImageSource().Reference(), workload.Name)
		return true
	}
	return false
}

// refusedRepositorySettings answers the request itself when it carries a
// setting only a repository has and the project has none, and reports whether
// it did.
//
// They are refused rather than ignored: a production branch that read back as
// the empty string on a project with no branch, or a build strategy stored on
// a project that builds nothing, is a setting somebody would go looking for
// the effect of.
func refusedRepositorySettings(
	w http.ResponseWriter, project *kitchenv1alpha1.Project, body patchProjectRequest,
) bool {
	if project.Spec.Source.HasRepository() {
		if body.Image != nil {
			badRequest(w, "project %q is built from %s, so it has no image to change: what it runs is "+
				"whatever its commits build. A workload that runs an image somebody else published "+
				"declares it on its entry of `processes`",
				project.Name, project.Spec.Source.GitSource().Repo)
			return true
		}
		return false
	}
	if body.ProductionBranch != nil || body.RequirePullRequest != nil || body.PreviewsForks != nil {
		badRequest(w, "%s", repositorySettingRefusal(project,
			"a production branch, a pull request requirement and what a fork's pull request "+
				"gets are a repository's settings"))
		return true
	}
	// The four that say how a commit becomes an image. A project whose source
	// is an image builds nothing, so there is no commit for a strategy to be
	// chosen for and no directory of anything for a build root to name — the
	// workloads of such a project each name the image they run, which is
	// `processes`.
	if body.BuildStrategy != nil || body.DockerfilePath != nil ||
		body.DockerfileTarget != nil || body.RootDirectory != nil || body.SkipUnchanged != nil {
		badRequest(w, "%s", repositorySettingRefusal(project,
			"a build strategy, a Dockerfile, a Dockerfile stage, a root directory and whether an "+
				"unchanged source tree is skipped are a repository's settings, and this project builds nothing"))
		return true
	}
	return false
}

// applyProjectDeclarations writes the three lists that say what this project
// runs and what it answers to — its workloads, its configuration files and
// its offerings — onto the project, and the one rule none of them can state
// on its own.
//
// **The order is the whole reason they are one function.** Each of the last
// two is checked against the workloads *as this request leaves them*, so a
// single request may add a service workload and the offering that serves it,
// or a worker and the file it reads. A seeded file is checked after both,
// because it reads a file of this project and one request may add the file
// and the workload that seeds it. false means a refusal has already been
// written.
func (s *Server) applyProjectDeclarations(
	ctx context.Context,
	w http.ResponseWriter,
	project *kitchenv1alpha1.Project,
	body patchProjectRequest,
) bool {
	if body.Processes != nil {
		processes, err := processesFromRequest(*body.Processes)
		if err != nil {
			badRequest(w, "%s", err.Error())
			return false
		}
		if refusedWorkloadBuiltFromNoRepository(w, project, processes) {
			return false
		}
		if s.refusedWorkloadNamedLikeABinding(ctx, w, project, processes) {
			return false
		}
		project.Spec.Processes = processes
	}
	if body.Files != nil {
		// Against every workload either list names, not only the project's
		// own: a file placed into a workload the repository declares is a
		// file placed into a workload that runs. See Project.AllProcesses.
		files, err := filesFromRequest(*body.Files, project.Spec.Files, project.AllProcesses())
		if err != nil {
			badRequest(w, "%s", err.Error())
			return false
		}
		project.Spec.Files = files
	}
	if body.Offers != nil {
		offers, err := offeringsFromRequest(*body.Offers, project.AllProcesses())
		if err != nil {
			badRequest(w, "%s", err.Error())
			return false
		}
		project.Spec.Offers = offers
	}
	// Refused here so the sentence names the file, rather than arriving later
	// as an environment that will not deploy.
	if err := appconfig.ValidateSeededFiles(
		project.Spec.Runtime.Init, project.AllProcesses(), project.Spec.Files); err != nil {
		badRequest(w, "%s", err.Error())
		return false
	}
	return true
}

func (s *Server) patchProject(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	project := &kitchenv1alpha1.Project{}
	if err := s.get(ctx, req.PathValue("name"), project); err != nil {
		s.writeError(w, err)
		return
	}

	body := patchProjectRequest{}
	if err := decodeBody(req, &body); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	if body.Env != nil {
		badRequest(w, "environment variables are not changed here any more: send them to "+
			"PATCH /projects/%s/env, which needs developer rather than admin", project.Name)
		return
	}

	patch := client.MergeFrom(project.DeepCopy())
	if refusedRepositorySettings(w, project, body) {
		return
	}
	if body.ProductionBranch != nil {
		branch := strings.TrimSpace(*body.ProductionBranch)
		if branch == "" {
			badRequest(w, "productionBranch cannot be empty: every project has a branch whose builds go to production")
			return
		}
		project.Spec.Source.Git.ProductionBranch = branch
	}
	if body.RequirePullRequest != nil {
		project.Spec.Source.Git.RequirePullRequest = *body.RequirePullRequest
	}
	if !applyProjectPreviews(w, project, body, s.forksCeiling(ctx)) {
		return
	}
	if body.Exposure != nil {
		exposure, err := exposureFromRequest(*body.Exposure)
		if err != nil {
			badRequest(w, "%s", err.Error())
			return
		}
		project.Spec.Exposure = exposure
	}
	if err := applyProjectBuildAndRuntime(project, body); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	previousImage := project.Spec.Source.ImageSource().Reference()
	imageMoved := false
	if body.Image != nil {
		moved, err := applyImageVersion(project, *body.Image)
		if err != nil {
			badRequest(w, "%s", err.Error())
			return
		}
		imageMoved = moved
	}
	if body.PromotionStages != nil {
		stages, err := s.promotionStagesFromRequest(ctx, project, *body.PromotionStages)
		if err != nil {
			badRequest(w, "%s", err.Error())
			return
		}
		project.Spec.Promotion = stages
		if err := s.refuseProductionOnStageData(ctx, project); err != nil {
			writeJSON(w, http.StatusConflict, errorBody{Error: err.Error()})
			return
		}
	}
	if !s.applyProjectDeclarations(ctx, w, project, body) {
		return
	}
	var nextClass *kitchenv1alpha1.DataClass
	if body.DataClass != nil {
		class, err := dataClassFromRequest(*body.DataClass)
		if err != nil {
			badRequest(w, "%s", err.Error())
			return
		}
		nextClass = &class
	}
	continuity, err := continuityFromRequest(body.Criticality, body.RTO, body.RPO)
	if err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	details := projectSettingsDetails(project, body, nextClass, continuity)
	if imageMoved {
		// Where the project's software comes from is the one setting here
		// whose old value is worth more than the fact that it changed.
		details["previousImage"] = previousImage
		details["image"] = project.Spec.Source.ImageSource().Reference()
	}
	if nextClass != nil {
		project.Spec.DataClass = *nextClass
	}
	continuity.apply(&project.Spec.Criticality, &project.Spec.RTO, &project.Spec.RPO)

	// A settings PATCH is ordinary — a branch, a preview policy — except when
	// it moves the data class, which is an input to policy: the record is
	// classified so the two are separable in the log.
	privilege := audit.Privilege("")
	if nextClass != nil {
		privilege = audit.PrivilegeClassification
	}
	if !s.recorded(w, req, audit.Transition{
		Object:     project,
		Kind:       audit.KindProject,
		Operation:  clickhouse.AuditUpdate,
		Privileged: privilege,
		Project:    project.Name,
		Reason:     fmt.Sprintf("project %s settings changed", project.Name),
		Details:    details,
	}) {
		return
	}
	if err := s.Client.Patch(ctx, project, patch); err != nil {
		s.writeError(w, err)
		return
	}

	// The content the platform holds for a secret file the project no longer
	// declares goes with the declaration. It is done after the write rather
	// than before it, so that a settings PATCH that fails leaves the
	// credential where it was.
	if body.Files != nil {
		if err := s.pruneProjectFiles(ctx, project); err != nil {
			s.writeError(w, err)
			return
		}
	}

	// A new version is taken now rather than at the poll's next look, which
	// could be a whole interval away — and for a digest-pinned project would
	// be never, since nothing polls a pin. The settings write has already
	// landed, so an acquisition that cannot be created is logged rather than
	// answered as a failed PATCH: the poll takes a moved tag on its next pass,
	// and POST /acquisitions asks again.
	if imageMoved {
		if build, err := s.startAcquisition(req, project, ""); err != nil {
			s.log().Info("the new image version could not be acquired at once",
				"project", project.Name, "image", project.Spec.Source.ImageSource().Reference(),
				"reason", err.Error())
		} else {
			s.log().Info("acquisition started for a new image version",
				"project", project.Name, "build", build.Name)
		}
	}

	caller, _ := CallerFrom(ctx)
	s.log().Info("project settings changed through the api",
		"project", project.Name, "caller", callerName(caller))
	writeJSON(w, http.StatusOK, s.withFileContent(ctx, project, s.projectView(ctx, project)))
}

// getProjectEnv answers a project's environment variables with the literal
// values the project typed (#598).
//
// **A literal a developer typed is not a credential the platform holds**, and
// keeping the two apart is the whole of this route. `value` and `previewValue`
// are cleartext on the Project object; refusing to answer them cost a
// developer the ability to check what `LOG_LEVEL` is set to and protected
// nothing that `kubectl get project -o yaml` did not already hand over. What
// a variable *points at* is a different thing and stays where it is: a
// `fromSecret` or a `fromClaim` is answered as the reference it names, and
// nothing here reads the Secret or the binding behind it.
//
// It is a route of its own rather than a widening of `GET /projects/{name}`
// because that route is a viewer's, and a viewer keeps names only. See the
// table in internal/api/policy.go for the argument, made against these fields.
//
// The read is recorded before it is answered, the way an audit pack export is:
// this is the one place a stored value leaves the platform, and a `GET` leaves
// no other trace of having happened. On an installation that keeps no audit
// log (`spec.compliance.audit` off) there is nothing to append to and
// `recorded` answers true, so the route works and the read is not evidenced —
// which is that installation's choice rather than this route's, and is said
// out loud in docs/AUTH.md rather than left to be discovered.
func (s *Server) getProjectEnv(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	project := &kitchenv1alpha1.Project{}
	if err := s.get(ctx, req.PathValue("name"), project); err != nil {
		s.writeError(w, err)
		return
	}

	views := envVarValueViews(project.Spec.Env)
	if !s.recorded(w, req, projectEnvReadTransition(project, views)) {
		return
	}

	caller, _ := CallerFrom(ctx)
	s.log().Info("project environment variable values read through the api",
		"project", project.Name, "caller", callerName(caller))
	writeList(w, views)
}

// projectEnvReadTransition is the record a values read leaves: which variables
// were answered, which of them held a literal, and never a literal itself.
//
// It is a function so that the record can be read on its own — what it must
// not carry is the whole point, and a test over the marshalled transition
// catches a field added later that a field-by-field one would not.
func projectEnvReadTransition(
	project *kitchenv1alpha1.Project,
	views []envVarValueView,
) audit.Transition {
	literals := make([]string, 0, len(views))
	for _, view := range views {
		if view.holdsLiteral() {
			literals = append(literals, view.Name)
		}
	}
	return audit.Transition{
		Object:    project,
		Kind:      audit.KindProjectEnvRead,
		Operation: clickhouse.AuditExport,
		Project:   project.Name,
		Reason: fmt.Sprintf("the values of %d of %s's environment variables were read",
			len(literals), project.Name),
		// The names whose literals were answered, and never the literals: a
		// log that copied them would be a second place they live, which is
		// the rule the env write's own record already follows. `variables` is
		// the whole list's length, so a read that answered nothing but
		// references is tellable from one that answered nothing at all.
		Details: map[string]any{"variables": len(views), "values": literals},
	}
}

// patchProjectEnv is the developer's half of a project: its environment
// variables, which docs/AUTH.md puts in the day job next to builds, redeploys
// and rollbacks, while the project's own settings stay the admin's.
//
// It is a second route rather than a role check inside patchProject because a
// whole route is the unit of authorization on this platform. The merge
// semantics are patchProject's own, unchanged — envVarsFromRequest is the one
// implementation of them — so a client that used to send `env` alongside the
// settings sends the same list to a different path.
func (s *Server) patchProjectEnv(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	project := &kitchenv1alpha1.Project{}
	if err := s.get(ctx, req.PathValue("name"), project); err != nil {
		s.writeError(w, err)
		return
	}

	body := patchProjectEnvRequest{}
	if err := decodeBody(req, &body); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	if body.Env == nil {
		badRequest(w, "env is required: it is the whole list, and it replaces the project's. "+
			"Send [] to clear every variable")
		return
	}

	env, err := envVarsFromRequest(*body.Env, project.Spec.Env, func(environment string) error {
		return s.admitEnvironmentValue(ctx, project, environment)
	})
	if err != nil {
		badRequest(w, "%s", err.Error())
		return
	}

	patch := client.MergeFrom(project.DeepCopy())
	project.Spec.Env = env

	// Recorded the way every other project write is, and for the same reason
	// changedProjectFields records no values: the variables are exactly where
	// somebody pastes an API key, and a log that copied them would be a second
	// place secrets live.
	if !s.recorded(w, req, audit.Transition{
		Object:    project,
		Kind:      audit.KindProject,
		Operation: clickhouse.AuditUpdate,
		Project:   project.Name,
		Reason:    fmt.Sprintf("project %s environment variables changed", project.Name),
		Details:   map[string]any{"fields": []string{"env"}},
	}) {
		return
	}
	if err := s.Client.Patch(ctx, project, patch); err != nil {
		s.writeError(w, err)
		return
	}

	caller, _ := CallerFrom(ctx)
	s.log().Info("project environment variables changed through the api",
		"project", project.Name, "caller", callerName(caller))
	writeJSON(w, http.StatusOK, s.projectView(ctx, project))
}

func (s *Server) deleteProject(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	project := &kitchenv1alpha1.Project{}
	if err := s.get(ctx, req.PathValue("name"), project); err != nil {
		s.writeError(w, err)
		return
	}
	// Another project's binding is the one thing in a project's blast radius
	// that is not the project's own (#493), so it is asked about before
	// anything is recorded or removed.
	if s.refusedProjectWithConsumers(ctx, w, req, project) {
		return
	}
	if !s.recorded(w, req, audit.Transition{
		Object:    project,
		Kind:      audit.KindProject,
		Operation: clickhouse.AuditDelete,
		From:      project.Name,
		Project:   project.Name,
		Reason: fmt.Sprintf(
			"project %s deleted, with its environments, builds, releases, domains and claims", project.Name),
		Details: map[string]any{"repo": project.Spec.Source.GitSource().Repo},
	}) {
		return
	}
	if err := s.Client.Delete(ctx, project); err != nil {
		s.writeError(w, err)
		return
	}

	caller, _ := CallerFrom(ctx)
	s.log().Info("project deleted through the api",
		"project", project.Name, "caller", callerName(caller))
	s.Activity.Record(ctx, clickhouse.Event{
		Type:    clickhouse.EventProjectDeleted,
		Project: project.Name,
		Message: fmt.Sprintf("project %s deleted", project.Name),
		Actor:   callerName(caller),
	})
	// 202, not 200: the operator's finalizer still has environments to tear
	// down and a namespace to remove when this response goes out.
	writeJSON(w, http.StatusAccepted, s.projectView(ctx, project))
}

// builds returns a project's builds, or every build when project is empty,
// newest first — a build list is read from the top.
func (s *Server) builds(ctx context.Context, project string) ([]kitchenv1alpha1.Build, error) {
	list := &kitchenv1alpha1.BuildList{}
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
		return nil, err
	}
	out := make([]kitchenv1alpha1.Build, 0, len(list.Items))
	for _, build := range list.Items {
		if project == "" || build.Spec.ProjectRef.Name == project {
			out = append(out, build)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreationTimestamp.Equal(&out[j].CreationTimestamp) {
			return out[i].Name > out[j].Name
		}
		return out[j].CreationTimestamp.Before(&out[i].CreationTimestamp)
	})
	return out, nil
}

func (s *Server) writeBuilds(ctx context.Context, w http.ResponseWriter, builds []kitchenv1alpha1.Build) {
	linker := s.sourceLinker()
	views := make([]buildView, 0, len(builds))
	for i := range builds {
		views = append(views, newBuildView(
			&builds[i], linker.forProjectNamed(ctx, builds[i].Spec.ProjectRef.Name)))
	}
	writeList(w, views)
}

// visibleTo keeps the items belonging to a project this caller can see. It is
// what the table's "filtered to the caller's projects" rows do to their
// answers, and it is deliberately one function: a collection that filtered by
// hand would be the one that forgot to.
//
// A `?project=` naming a project the caller cannot see needs nothing extra —
// it filters everything out, which is the same answer as a project that does
// not exist.
func visibleTo[T any](scope projectScope, items []T, project func(*T) string) []T {
	if scope.all {
		return items
	}
	out := make([]T, 0, len(items))
	for i := range items {
		if scope.allows(project(&items[i])) {
			out = append(out, items[i])
		}
	}
	return out
}

func buildProject(build *kitchenv1alpha1.Build) string { return build.Spec.ProjectRef.Name }

func releaseProject(release *kitchenv1alpha1.Release) string { return release.Spec.ProjectRef.Name }

func environmentProject(env *kitchenv1alpha1.Environment) string { return env.Spec.ProjectRef.Name }

func (s *Server) listBuilds(w http.ResponseWriter, req *http.Request) {
	builds, err := s.builds(req.Context(), projectFilter(req))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeBuilds(req.Context(), w, visibleTo(scopeFrom(req.Context()), builds, buildProject))
}

func (s *Server) listProjectBuilds(w http.ResponseWriter, req *http.Request) {
	project := &kitchenv1alpha1.Project{}
	if err := s.get(req.Context(), req.PathValue("name"), project); err != nil {
		s.writeError(w, err)
		return
	}
	builds, err := s.builds(req.Context(), project.Name)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeBuilds(req.Context(), w, builds)
}

func (s *Server) getBuild(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	build := &kitchenv1alpha1.Build{}
	if err := s.get(ctx, req.PathValue("name"), build); err != nil {
		s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.buildView(ctx, build))
}

// buildView is one build with its source links resolved, which is every place
// a single build is answered with.
func (s *Server) buildView(ctx context.Context, build *kitchenv1alpha1.Build) buildView {
	return newBuildView(build, s.sourceLinker().forProjectNamed(ctx, build.Spec.ProjectRef.Name))
}

// createBuildRequest asks for a build of one commit. An empty body rebuilds
// whatever the project built last, which is what "rebuild" means when nobody
// says otherwise — a rerun after a flaky build or a changed secret.
type createBuildRequest struct {
	SHA     string `json:"sha,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Message string `json:"message,omitempty"`
}

func (s *Server) createBuild(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	project := &kitchenv1alpha1.Project{}
	if err := s.get(ctx, req.PathValue("name"), project); err != nil {
		s.writeError(w, err)
		return
	}

	body := createBuildRequest{}
	if req.ContentLength != 0 {
		if err := decodeBody(req, &body); err != nil {
			badRequest(w, "%s", err.Error())
			return
		}
	}
	body.SHA = strings.TrimSpace(body.SHA)
	body.Branch = strings.TrimSpace(body.Branch)

	revision, err := s.revisionToBuild(ctx, project, body)
	if err != nil {
		badRequest(w, "%s", err.Error())
		return
	}

	caller, _ := CallerFrom(ctx)
	build := &kitchenv1alpha1.Build{
		ObjectMeta: metav1.ObjectMeta{
			// A rebuild of a commit that was already built has to be a new
			// object — Build specs are immutable, and the history of who
			// asked for what is the point. Generated names keep the
			// webhook receiver's deterministic names free for the events
			// it deduplicates.
			GenerateName: buildNamePrefix(project.Name, revision.SHA),
			Namespace:    s.Namespace,
			Labels:       map[string]string{"kitchen.bermos.dev/project": project.Name},
			Annotations:  map[string]string{"kitchen.bermos.dev/requested-by": callerName(caller)},
		},
		Spec: kitchenv1alpha1.BuildSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: project.Name},
			Git:        revision,
		},
	}
	if !s.recorded(w, req, audit.Transition{
		Object:      build,
		Kind:        audit.KindBuild,
		Operation:   clickhouse.AuditCreate,
		Correlation: revision.SHA,
		To:          string(kitchenv1alpha1.BuildQueued),
		Project:     project.Name,
		Reason:      fmt.Sprintf("a build of %s was requested", revision.SHA),
		Details:     map[string]any{"commit": revision.SHA, "branch": revision.Branch},
	}) {
		return
	}
	if err := s.Client.Create(ctx, build); err != nil {
		s.writeError(w, err)
		return
	}
	s.log().Info("build requested through the api",
		"project", project.Name, "build", build.Name, "sha", revision.SHA, "caller", callerName(caller))
	// Starting the build is the resolving action for everything the
	// catalogue is saying about this project's builds, so it acknowledges
	// them: a condition somebody is actively fixing must not go on counting
	// as untended and escalate underneath them. See ackByAction.
	s.ackByAction(ctx, project.Name, "", "building "+revision.SHA)
	writeJSON(w, http.StatusCreated, newBuildView(build, s.sourceLinker().forProject(ctx, project)))
}

// revisionToBuild works out which commit a build request means: the one it
// names, or the one the project built last.
func (s *Server) revisionToBuild(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
	body createBuildRequest,
) (kitchenv1alpha1.GitRevision, error) {
	previous, err := s.builds(ctx, project.Name)
	if err != nil {
		return kitchenv1alpha1.GitRevision{}, err
	}
	// Whatever the caller pasted in — a subject, or a whole `git log` entry —
	// is split the same way a push is.
	subject, commitBody := kitchenv1alpha1.SplitCommitMessage(body.Message)

	if body.SHA == "" {
		if len(previous) == 0 {
			return kitchenv1alpha1.GitRevision{}, fmt.Errorf(
				"project %q has never been built, so there is nothing to rebuild: name a commit with {\"sha\": \"...\", \"branch\": \"...\"}",
				project.Name)
		}
		revision := previous[0].Spec.Git.DeepCopy()
		if body.Branch != "" {
			revision.Branch = body.Branch
		}
		if subject != "" {
			revision.Message, revision.Body = subject, commitBody
		}
		return *revision, nil
	}

	if len(body.SHA) < 7 {
		return kitchenv1alpha1.GitRevision{}, fmt.Errorf("sha %q is too short: give at least the seven-character short form", body.SHA)
	}

	revision := kitchenv1alpha1.GitRevision{SHA: body.SHA, Branch: body.Branch, Message: subject, Body: commitBody}
	// A commit that has been built before carries its own branch and
	// authorship; a caller naming a fresh sha has to say which branch it is
	// on, unless the production branch is a fair assumption.
	for i := range previous {
		if previous[i].Spec.Git.SHA == body.SHA {
			if revision.Branch == "" {
				revision.Branch = previous[i].Spec.Git.Branch
			}
			if revision.Message == "" {
				// The pair, or a subject from one build with a body from
				// another: two commits' messages spliced into one revision.
				revision.Message, revision.Body = previous[i].Spec.Git.Message, previous[i].Spec.Git.Body
			}
			revision.Author = previous[i].Spec.Git.Author
			// The commit was made when it was made, whatever this rebuild
			// costs — a rebuild of an old commit reads as old (#435).
			revision.CommittedAt = previous[i].Spec.Git.CommittedAt
			// From the spec, not Build.PullRequestNumber(): this writes a
			// new immutable spec, and what a rebuild inherits is what the
			// event that created the original established — see the note on
			// requiresPullRequest.
			revision.PullRequest = previous[i].Spec.Git.PullRequest
			break
		}
	}
	if revision.Branch == "" {
		revision.Branch = project.Spec.Source.GitSource().ProductionBranch
	}
	if revision.Branch == "" {
		return kitchenv1alpha1.GitRevision{}, fmt.Errorf(
			"commit %s has not been built before, so its branch is unknown: pass {\"branch\": \"...\"}", body.SHA)
	}
	return revision, nil
}

// buildNamePrefix mirrors the webhook receiver's naming so that a build looks
// the same whoever asked for it, trimmed to leave room for the generated
// suffix inside the 63-character limit on names.
func buildNamePrefix(project, sha string) string {
	short := sha
	if len(short) > 12 {
		short = short[:12]
	}
	prefix := fmt.Sprintf("%s-bld-%s-", project, short)
	// Kubernetes appends five characters to a generated name.
	if len(prefix) > 58 {
		prefix = prefix[:57] + "-"
	}
	return prefix
}

// callerName is how a caller is recorded on the objects they create.
func callerName(caller Caller) string {
	if caller.Email != "" {
		return caller.Email
	}
	if caller.Subject != "" {
		return caller.Subject
	}
	return "unknown"
}

func (s *Server) releases(ctx context.Context, project string) ([]kitchenv1alpha1.Release, error) {
	list := &kitchenv1alpha1.ReleaseList{}
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
		return nil, err
	}
	out := make([]kitchenv1alpha1.Release, 0, len(list.Items))
	for _, release := range list.Items {
		if project == "" || release.Spec.ProjectRef.Name == project {
			out = append(out, release)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreationTimestamp.Equal(&out[j].CreationTimestamp) {
			return out[i].Name > out[j].Name
		}
		return out[j].CreationTimestamp.Before(&out[i].CreationTimestamp)
	})
	return out, nil
}

func (s *Server) writeReleases(w http.ResponseWriter, releases []kitchenv1alpha1.Release) {
	views := make([]releaseView, 0, len(releases))
	for i := range releases {
		views = append(views, newReleaseView(&releases[i]))
	}
	writeList(w, views)
}

func (s *Server) listReleases(w http.ResponseWriter, req *http.Request) {
	releases, err := s.releases(req.Context(), projectFilter(req))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeReleases(w, visibleTo(scopeFrom(req.Context()), releases, releaseProject))
}

func (s *Server) listProjectReleases(w http.ResponseWriter, req *http.Request) {
	project := &kitchenv1alpha1.Project{}
	if err := s.get(req.Context(), req.PathValue("name"), project); err != nil {
		s.writeError(w, err)
		return
	}
	releases, err := s.releases(req.Context(), project.Name)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeReleases(w, releases)
}

func (s *Server) getRelease(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	release := &kitchenv1alpha1.Release{}
	if err := s.get(ctx, req.PathValue("name"), release); err != nil {
		s.writeError(w, err)
		return
	}
	view := newReleaseView(release)
	// The unit's compliance answer, which is per artifact: a release is
	// attested when every image it deploys is, and names the ones that are
	// not otherwise. It is read off the build because the build is what holds
	// the evidence index — a pruned build answers with a caveat rather than
	// with "not attested", which would be a different and untrue statement.
	build := &kitchenv1alpha1.Build{}
	if err := s.get(ctx, release.Spec.BuildRef.Name, build); err != nil {
		if !apierrors.IsNotFound(err) {
			s.writeError(w, err)
			return
		}
		view.Attestation = newUnitAttestationView(nil)
	} else {
		view.Attestation = newUnitAttestationView(build)
		// The commit this release froze, with its links back to the provider
		// (#435). It rides the read the attestation already needed, and is
		// absent for a release of an acquired image, which froze no commit.
		if build.FromRepository() {
			revision := newRevisionView(build, s.sourceLinker().forProjectNamed(ctx, release.Spec.ProjectRef.Name))
			view.Git = &revision
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) environments(ctx context.Context, project string) ([]kitchenv1alpha1.Environment, error) {
	list := &kitchenv1alpha1.EnvironmentList{}
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
		return nil, err
	}
	out := make([]kitchenv1alpha1.Environment, 0, len(list.Items))
	for _, env := range list.Items {
		if project == "" || env.Spec.ProjectRef.Name == project {
			out = append(out, env)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *Server) writeEnvironments(
	ctx context.Context,
	w http.ResponseWriter,
	environments []kitchenv1alpha1.Environment,
) {
	linker := s.sourceLinker()
	exposures := s.projectExposures()
	views := make([]environmentView, 0, len(environments))
	for i := range environments {
		project := environments[i].Spec.ProjectRef.Name
		views = append(views, newEnvironmentView(
			&environments[i], linker.forProjectNamed(ctx, project), exposures.of(ctx, project)))
	}
	writeList(w, views)
}

// projectExposures answers whether a project is published, remembering what
// it read: a listing of environments is a listing of one or a handful of
// projects, and every row of each wants the same answer.
//
// A project that cannot be read answers `public`, which is the reading of an
// absent value everywhere else — an environment is not reported as internal
// because something failed.
type projectExposures struct {
	server *Server
	known  map[string]kitchenv1alpha1.ProjectExposure
}

func (s *Server) projectExposures() *projectExposures {
	return &projectExposures{server: s, known: map[string]kitchenv1alpha1.ProjectExposure{}}
}

func (e *projectExposures) of(ctx context.Context, name string) kitchenv1alpha1.ProjectExposure {
	if cached, ok := e.known[name]; ok {
		return cached
	}
	project := &kitchenv1alpha1.Project{}
	exposure := kitchenv1alpha1.ExposurePublic
	if err := e.server.get(ctx, name, project); err == nil {
		exposure = project.Spec.Exposure.Normalized()
	}
	e.known[name] = exposure
	return exposure
}

// environmentView is one environment with its source links resolved, which is
// every place a single environment is answered with.
func (s *Server) environmentView(ctx context.Context, env *kitchenv1alpha1.Environment) environmentView {
	project := env.Spec.ProjectRef.Name
	return newEnvironmentView(env,
		s.sourceLinker().forProjectNamed(ctx, project), s.projectExposures().of(ctx, project))
}

func (s *Server) listEnvironments(w http.ResponseWriter, req *http.Request) {
	environments, err := s.environments(req.Context(), projectFilter(req))
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeEnvironments(req.Context(), w, visibleTo(scopeFrom(req.Context()), environments, environmentProject))
}

func (s *Server) listProjectEnvironments(w http.ResponseWriter, req *http.Request) {
	project := &kitchenv1alpha1.Project{}
	if err := s.get(req.Context(), req.PathValue("name"), project); err != nil {
		s.writeError(w, err)
		return
	}
	environments, err := s.environments(req.Context(), project.Name)
	if err != nil {
		s.writeError(w, err)
		return
	}
	s.writeEnvironments(req.Context(), w, environments)
}

func (s *Server) getEnvironment(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	env := &kitchenv1alpha1.Environment{}
	if err := s.get(ctx, req.PathValue("name"), env); err != nil {
		s.writeError(w, err)
		return
	}
	linker := s.sourceLinker()
	links := linker.forProjectNamed(ctx, env.Spec.ProjectRef.Name)
	view := newEnvironmentView(env, links, s.projectExposures().of(ctx, env.Spec.ProjectRef.Name))
	// What is actually running here, as a commit rather than as the name of a
	// release. It is the environment's release, and then the build that
	// release froze — two reads, which is why the single environment answers
	// it and the listing does not (#435). Either being gone is a nil, not an
	// error: a pruned build is a well-known state and this is a nicety on an
	// answer that was already complete.
	if build := s.liveBuild(ctx, env); build != nil {
		revision := newRevisionView(build, links)
		view.Git = &revision
	}
	if name := env.Spec.ReleaseRef.Name; name != "" {
		view.ReleaseMissing = apierrors.IsNotFound(s.get(ctx, name, &kitchenv1alpha1.Release{}))
	}
	writeJSON(w, http.StatusOK, view)
}

// liveBuild is the Build behind what an environment is running: its observed
// release where the reconciler has caught up, and the release it was asked to
// run otherwise. Nil for an environment with no release, a release that has
// been pruned, a build that has been pruned, and a build that acquired an
// image rather than building a commit — all of which are ordinary.
func (s *Server) liveBuild(ctx context.Context, env *kitchenv1alpha1.Environment) *kitchenv1alpha1.Build {
	name := env.Status.ObservedRelease
	if name == "" {
		name = env.Spec.ReleaseRef.Name
	}
	if name == "" {
		return nil
	}
	release := &kitchenv1alpha1.Release{}
	if err := s.get(ctx, name, release); err != nil {
		return nil
	}
	build := &kitchenv1alpha1.Build{}
	if err := s.get(ctx, release.Spec.BuildRef.Name, build); err != nil {
		return nil
	}
	if !build.FromRepository() {
		return nil
	}
	return build
}

// patchEnvironmentRequest changes which Release an Environment runs. That one
// field is the whole of promotion and rollback: Releases are immutable
// snapshots of an image and its configuration, so pointing an Environment at
// an older one puts back exactly what was running.
//
// An environment that declares requirements is not moved from here at all:
// the request becomes a Promotion — answered 202 with the promotion, phase
// Pending — and the promotion reconciler evaluates the bar, records the
// decision and applies or refuses it. One door into a gated environment,
// whichever route knocks.
type patchEnvironmentRequest struct {
	Release string `json:"release"`
	// Reason is carried onto the Promotion when the environment's
	// requirements route this move through one. Optional; ignored on the
	// direct path, where the audit record already says who and what.
	Reason string `json:"reason,omitempty"`
}

func (s *Server) patchEnvironment(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	env := &kitchenv1alpha1.Environment{}
	if err := s.get(ctx, req.PathValue("name"), env); err != nil {
		s.writeError(w, err)
		return
	}

	body := patchEnvironmentRequest{}
	if err := decodeBody(req, &body); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	body.Release = strings.TrimSpace(body.Release)
	if body.Release == "" {
		badRequest(w, "release is required: {\"release\": \"<release name>\"}")
		return
	}

	release := &kitchenv1alpha1.Release{}
	if err := s.get(ctx, body.Release, release); err != nil {
		s.writeError(w, err)
		return
	}
	// Rolling one project's environment onto another project's release would
	// deploy a stranger's image under this project's URL.
	if release.Spec.ProjectRef.Name != env.Spec.ProjectRef.Name {
		badRequest(w, "release %q belongs to project %q, but environment %q belongs to project %q",
			release.Name, release.Spec.ProjectRef.Name, env.Name, env.Spec.ProjectRef.Name)
		return
	}

	if env.Spec.ReleaseRef.Name == release.Name {
		writeJSON(w, http.StatusOK, s.environmentView(ctx, env))
		return
	}

	// An environment with requirements takes releases only through a
	// Promotion: the policy engine decides, the decision is stored, and the
	// promotion reconciler makes the move. The 202 says exactly that — the
	// move is accepted for evaluation, not made.
	if env.Spec.Requirements != nil {
		caller, _ := CallerFrom(ctx)
		promotion := s.manualPromotion(caller, env.Spec.ProjectRef.Name, env, release,
			strings.TrimSpace(body.Reason))
		if !s.recorded(w, req, promotionTransition(promotion)) {
			return
		}
		if err := s.Client.Create(ctx, promotion); err != nil {
			s.writeError(w, err)
			return
		}
		s.log().Info("environment move routed through a promotion",
			"environment", env.Name, "release", release.Name,
			"promotion", promotion.Name, "caller", callerName(caller))
		writeJSON(w, http.StatusAccepted, newPromotionView(promotion))
		return
	}

	// The hard check behind issue #137 guards the direct path the same way it
	// guards the build controller's: a classified project's release does not
	// land — by promotion or by rollback — on an environment rated below it.
	// A gated environment took the promotion branch above, where the pinned
	// bundle's dataclass-le-environment rule makes the same comparison.
	project := &kitchenv1alpha1.Project{}
	if err := s.get(ctx, env.Spec.ProjectRef.Name, project); err == nil {
		if refusal := controller.DataClassRefusal(project, env); refusal != "" {
			badRequest(w, "%s", refusal)
			return
		}
	}

	// Moving to an older release is a rollback; anything else superseded the
	// one running. Releases are immutable, so creation time is the order they
	// were cut in. A deleted outgoing release cannot be compared any more and
	// counts as superseded.
	move := releaseMove{
		reason: kitchenv1alpha1.ReleaseMoveSuperseded,
		// The activity feed tells the same story in its own vocabulary: the
		// history's reason describes what happened to the outgoing release,
		// the feed entry describes what was done to the environment.
		verb: "promoted to", event: clickhouse.EventReleasePromoted,
	}
	previous := &kitchenv1alpha1.Release{}
	if err := s.get(ctx, env.Spec.ReleaseRef.Name, previous); err == nil &&
		release.CreationTimestamp.Before(&previous.CreationTimestamp) {
		move = releaseMove{
			reason: kitchenv1alpha1.ReleaseMoveRolledBack,
			verb:   "rolled back to", event: clickhouse.EventReleaseRolledBack,
		}
	}

	if !s.pointEnvironmentAt(w, req, env, release, move) {
		return
	}
	// Rolling back is the resolving action this case exists for, so it
	// acknowledges what the catalogue is saying about the environment being
	// moved. See ackByAction.
	s.ackByAction(ctx, env.Spec.ProjectRef.Name, env.Name, move.verb+" "+release.Name)
	writeJSON(w, http.StatusOK, s.environmentView(ctx, env))
}

// releaseMove is one move of an environment onto a release, in the two
// vocabularies that describe it: `reason` is what became of the release being
// left behind, which is what the environment's history records, and `verb`
// and `event` are what was done to the environment, which is what the
// activity feed reads.
type releaseMove struct {
	reason kitchenv1alpha1.ReleaseMoveReason
	verb   string
	event  string
}

// pointEnvironmentAt makes the move and leaves the three records of it: the
// audit transition, the environment's own history and the activity feed.
//
// It is one function because there are two doors — a caller naming a release,
// and a redeploy making one (#392) — and a move recorded one way through one
// of them and another way through the other is a history that means different
// things depending on which button was pressed. It answers the request itself
// only when something went wrong, and reports whether the caller may write the
// response.
func (s *Server) pointEnvironmentAt(
	w http.ResponseWriter,
	req *http.Request,
	env *kitchenv1alpha1.Environment,
	release *kitchenv1alpha1.Release,
	move releaseMove,
) bool {
	ctx := req.Context()
	outgoing := env.Spec.ReleaseRef.Name

	if !s.recorded(w, req, audit.Transition{
		Object:  env,
		Kind:    audit.KindEnvironment,
		From:    outgoing,
		To:      release.Name,
		Project: env.Spec.ProjectRef.Name,
		Reason:  fmt.Sprintf("environment %s was %s release %s", env.Name, move.verb, release.Name),
		Details: map[string]any{
			"release":         release.Name,
			"previousRelease": outgoing,
			"image":           release.Spec.Image,
			"move":            string(move.reason),
		},
	}) {
		return false
	}

	// Asking for a release to run on a paused preview is asking for it to
	// run (#656): a redeploy, a rollback or a move takes the pause off the
	// way a push does, and is recorded as the resume it is. Otherwise the
	// answer would say the preview is deploying while nothing starts.
	caller, _ := CallerFrom(ctx)
	was := env.Spec.Paused
	resumed := ""
	if env.IsPaused() {
		resumed = fmt.Sprintf("preview %s was resumed: it was %s release %s", env.Name, move.verb, release.Name)
		if !s.recorded(w, req, controller.ResumedTransition(env, was, resumed)) {
			return false
		}
		// The clock before the pause comes off; controller.MarkResumed says
		// why the order matters.
		if err := controller.MarkResumed(ctx, s.Client, env, time.Now()); err != nil {
			s.writeError(w, err)
			return false
		}
	}

	patch := client.MergeFrom(env.DeepCopy())
	env.Spec.ReleaseRef = kitchenv1alpha1.ReleaseReference{Name: release.Name}
	env.Spec.Paused = nil
	if err := s.Client.Patch(ctx, env, patch); err != nil {
		s.writeError(w, err)
		return false
	}

	// Persist what the audit log line above already knows: how the outgoing
	// release stopped being current, and who moved the environment off it.
	base := env.DeepCopy()
	if env.RecordReleaseMove(outgoing, move.reason, callerName(caller)) {
		if err := s.Client.Status().Patch(ctx, env, client.MergeFrom(base)); err != nil {
			// The spec change went through either way; the environment
			// reconciler still records the move, just without the caller.
			s.log().Error(err, "failed to record release history",
				"environment", env.Name, "release", outgoing)
		}
	}

	s.log().Info("environment moved to another release through the api",
		"environment", env.Name, "release", release.Name, "caller", callerName(caller))
	s.Activity.Record(ctx, clickhouse.Event{
		Type:        move.event,
		Project:     env.Spec.ProjectRef.Name,
		Environment: env.Name,
		Release:     release.Name,
		Message:     fmt.Sprintf("%s %s release %s", env.Name, move.verb, release.Name),
		Actor:       callerName(caller),
	})
	if resumed != "" {
		s.Activity.Record(ctx, controller.PreviewResumedEvent(env, callerName(caller), resumed))
	}
	return true
}

// cancelBuild stops a queued or running build: the BuildKit job is deleted and
// the Build itself is kept, phase Cancelled — the history of who asked for
// what is the point of Build objects, so cancellation never removes one.
func (s *Server) cancelBuild(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	build := &kitchenv1alpha1.Build{}
	if err := s.get(ctx, req.PathValue("name"), build); err != nil {
		s.writeError(w, err)
		return
	}
	switch build.Status.Phase {
	case kitchenv1alpha1.BuildSucceeded, kitchenv1alpha1.BuildFailed,
		kitchenv1alpha1.BuildCancelled, kitchenv1alpha1.BuildSkipped:
		writeJSON(w, http.StatusConflict, errorBody{
			Error: fmt.Sprintf("build %s already finished (%s): there is nothing to cancel", build.Name, build.Status.Phase),
		})
		return
	}

	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name:      build.Name,
		Namespace: controller.AppNamespace(build.Spec.ProjectRef.Name),
	}}
	// Background propagation takes the build pod with the job; a cancelled
	// build that keeps building would only be a lie.
	if !s.recorded(w, req, audit.Transition{
		Object:      build,
		Kind:        audit.KindBuild,
		Correlation: build.Spec.Git.SHA,
		From:        string(build.Status.Phase),
		To:          string(kitchenv1alpha1.BuildCancelled),
		Project:     build.Spec.ProjectRef.Name,
		Reason:      fmt.Sprintf("build %s was cancelled", build.Name),
		Details:     map[string]any{"commit": build.Spec.Git.SHA},
	}) {
		return
	}
	if err := s.Client.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil &&
		!apierrors.IsNotFound(err) {
		s.writeError(w, err)
		return
	}

	caller, _ := CallerFrom(ctx)
	build.Status.Phase = kitchenv1alpha1.BuildCancelled
	build.Status.CompletedAt = ptr.To(metav1.Now())
	meta.SetStatusCondition(&build.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             metav1.ConditionFalse,
		Reason:             "BuildCancelled",
		Message:            fmt.Sprintf("cancelled by %s", callerName(caller)),
		ObservedGeneration: build.Generation,
	})
	if err := s.Client.Status().Update(ctx, build); err != nil {
		s.writeError(w, err)
		return
	}

	s.log().Info("build cancelled through the api",
		"project", build.Spec.ProjectRef.Name, "build", build.Name, "caller", callerName(caller))
	writeJSON(w, http.StatusOK, s.buildView(ctx, build))
}

// deleteEnvironment removes a stuck preview. Only previews: a production
// environment and a promotion stage's alike are the project — they go down
// when it does, and a stray DELETE must not be able to take a live site or
// the stage four teams integrate against with it.
// runningRelease is what an environment has running: the release it is
// pointed at, or the one the reconciler last observed where the two disagree.
// Empty means nothing has ever been deployed into it, which is the whole of
// what makes a declared environment deletable.
func runningRelease(env *kitchenv1alpha1.Environment) string {
	if name := env.Spec.ReleaseRef.Name; name != "" {
		return name
	}
	return env.Status.ObservedRelease
}

// declaresABar reports whether this environment carries an owners'
// declaration — a bar, owners to change it, or a rating of its own. Any of
// the three makes deleting it a segregation-of-duties question rather than a
// tidy-up.
//
// The rating is compared against the project's rather than merely being
// present, because every environment *inherits* its project's class at
// creation (#137) and an inherited value is nobody's declaration. A class
// somebody narrowed to is one, and that is the case this protects.
func declaresABar(env *kitchenv1alpha1.Environment, inherited kitchenv1alpha1.DataClass) bool {
	return env.Spec.Requirements != nil || len(env.Spec.Owners) > 0 ||
		(env.Spec.DataClass != "" && env.Spec.DataClass != inherited)
}

func (s *Server) deleteEnvironment(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	env := &kitchenv1alpha1.Environment{}
	if err := s.get(ctx, req.PathValue("name"), env); err != nil {
		s.writeError(w, err)
		return
	}
	// A durable environment is the project, and goes with it — except while
	// nothing has ever been deployed into it. A declared environment (#491)
	// that never received a release holds nothing but its own declarations,
	// so removing it removes a declaration and no running software; one that
	// is running a release is refused exactly as before, naming what it is
	// running so the refusal is about this environment rather than about the
	// rule.
	if env.Spec.Type != kitchenv1alpha1.EnvironmentPreview {
		if running := runningRelease(env); running != "" {
			badRequest(w, "environment %q is a %s environment running release %s: it is torn down with "+
				"its project, not on its own",
				env.Name, env.Spec.Type, running)
			return
		}
		// Deleting an environment that declares a bar is the other way to
		// remove that bar — the next build would recreate it with none — so
		// it asks what changing the bar asks: its owners, or an operator.
		caller, _ := CallerFrom(ctx)
		// The project is read only for the class it lends its environments; a
		// project that cannot be read lends nothing, which makes any rating a
		// declaration and the refusal the safe way round.
		project := &kitchenv1alpha1.Project{}
		if err := s.get(ctx, env.Spec.ProjectRef.Name, project); err != nil {
			project = &kitchenv1alpha1.Project{}
		}
		if declaresABar(env, project.Spec.DataClass) &&
			!platformRoleFrom(ctx).AtLeast(access.PlatformOperator) &&
			!environmentOwner(env, caller) {
			forbidden(w, fmt.Sprintf("environment %s declares what it demands, and deleting it would "+
				"remove that: %s", env.Name, requirementsRefusal(env)))
			return
		}
	}
	if !s.recorded(w, req, audit.Transition{
		Object:    env,
		Kind:      audit.KindEnvironment,
		Operation: clickhouse.AuditDelete,
		From:      env.Spec.ReleaseRef.Name,
		Project:   env.Spec.ProjectRef.Name,
		Reason:    fmt.Sprintf("%s environment %s was removed", env.Spec.Type, env.Name),
		Details:   map[string]any{"type": string(env.Spec.Type)},
	}) {
		return
	}
	if err := s.Client.Delete(ctx, env); err != nil {
		s.writeError(w, err)
		return
	}

	caller, _ := CallerFrom(ctx)
	s.log().Info("environment deleted through the api",
		"project", env.Spec.ProjectRef.Name, "environment", env.Name, "caller", callerName(caller))
	// 202: the environment's finalizer still has its workload to remove.
	writeJSON(w, http.StatusAccepted, s.environmentView(ctx, env))
}

// listConnections is the one connection route that is not the operator's
// alone, and the only one that answers two shapes.
//
// A project needs a `gitSource` and a `registry` connection to exist at all,
// so a member who cannot see that any connection exists cannot create a
// project — self-service would stop at the first form field and hand them back
// to an operator, which is the bottleneck the whole role model is trying to
// remove. So the route is filtered by role rather than refused: an operator
// gets the connections, and everybody else gets the picker's own shape
// (connectionChoiceView) — names, capabilities and readiness, and no way in
// from here to read, create, test, change or delete one. The only other route
// a member reaches is the repository listing next door, which is the same
// form's next field; everything else under /connections/ stays the
// operator's.
func (s *Server) listConnections(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	list := &kitchenv1alpha1.ConnectionList{}
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
		s.writeError(w, err)
		return
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Name < list.Items[j].Name })

	if !platformRoleFrom(ctx).AtLeast(access.PlatformOperator) {
		choices := make([]connectionChoiceView, 0, len(list.Items))
		for i := range list.Items {
			choices = append(choices, newConnectionChoiceView(&list.Items[i]))
		}
		writeList(w, choices)
		return
	}

	views := make([]connectionView, 0, len(list.Items))
	for i := range list.Items {
		views = append(views, newConnectionView(&list.Items[i]))
	}
	writeList(w, views)
}

func (s *Server) getConnection(w http.ResponseWriter, req *http.Request) {
	connection := &kitchenv1alpha1.Connection{}
	if err := s.get(req.Context(), req.PathValue("name"), connection); err != nil {
		s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, newConnectionView(connection))
}

func (s *Server) listDomains(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	list := &kitchenv1alpha1.DomainList{}
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
		s.writeError(w, err)
		return
	}
	// A Domain names an environment, not a project, so answering "whose is
	// this" takes the environments as well — once, rather than per domain.
	scope := scopeFrom(ctx)
	projectOfEnvironment := map[string]string{}
	if !scope.all {
		environments, err := s.environments(ctx, "")
		if err != nil {
			s.writeError(w, err)
			return
		}
		for i := range environments {
			projectOfEnvironment[environments[i].Name] = environments[i].Spec.ProjectRef.Name
		}
	}

	environment := strings.TrimSpace(req.URL.Query().Get("environment"))
	views := make([]domainView, 0, len(list.Items))
	for i := range list.Items {
		if environment != "" && list.Items[i].Spec.EnvironmentRef.Name != environment {
			continue
		}
		if !scope.allows(projectOfEnvironment[list.Items[i].Spec.EnvironmentRef.Name]) {
			continue
		}
		views = append(views, newDomainView(&list.Items[i]))
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Hostname < views[j].Hostname })
	writeList(w, views)
}

func (s *Server) getDomain(w http.ResponseWriter, req *http.Request) {
	domain := &kitchenv1alpha1.Domain{}
	if err := s.get(req.Context(), req.PathValue("name"), domain); err != nil {
		s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, newDomainView(domain))
}

func (s *Server) listClaims(w http.ResponseWriter, req *http.Request) {
	list := &kitchenv1alpha1.ResourceClaimList{}
	if err := s.Client.List(req.Context(), list, client.InNamespace(s.Namespace)); err != nil {
		s.writeError(w, err)
		return
	}

	project := projectFilter(req)
	scope := scopeFrom(req.Context())
	views := make([]claimView, 0, len(list.Items))
	for i := range list.Items {
		if project != "" && list.Items[i].Spec.ProjectRef.Name != project {
			continue
		}
		if !scope.allows(list.Items[i].Spec.ProjectRef.Name) {
			continue
		}
		views = append(views, newClaimView(&list.Items[i]))
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Name < views[j].Name })
	writeList(w, views)
}

func (s *Server) getClaim(w http.ResponseWriter, req *http.Request) {
	claim := &kitchenv1alpha1.ResourceClaim{}
	if err := s.get(req.Context(), req.PathValue("name"), claim); err != nil {
		s.writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, newClaimView(claim))
}

// projectSettingsDetails is the audit detail of a settings PATCH, built apart
// from the recording so a test can hold it up to the light without a store.
// Field names, never values — with one deliberate exception: a dataClass
// change carries the previous class and the next, because the class decides
// what promotions the policy engine will refuse and the trail has to show
// what the bar was before. A classification is a label, not a secret. The
// record itself is classified `classification` at the call site, which is
// where the privilege vocabulary lives.
func projectSettingsDetails(
	project *kitchenv1alpha1.Project,
	body patchProjectRequest,
	nextClass *kitchenv1alpha1.DataClass,
	continuity continuityChange,
) map[string]any {
	details := map[string]any{"fields": changedProjectFields(body, continuity)}
	if nextClass != nil {
		details["previousDataClass"] = string(project.Spec.DataClass)
		details["dataClass"] = string(*nextClass)
	}
	// A criticality change is privileged for the same reason a class change
	// is: it decides how loudly this project's environments alert and what a
	// policy bundle may demand of them, so the trail has to show what it was.
	continuity.recordInto(details, kitchenv1alpha1.Continuity{
		Criticality: project.Spec.Criticality,
		RTO:         project.Spec.RTO,
		RPO:         project.Spec.RPO,
	})
	return details
}

// changedProjectFields names the settings a PATCH actually carried, for the
// audit record's details.
//
// The values are deliberately not recorded. A project's environment variables
// go through this endpoint, and an audit log that copied them would be a
// second place secrets live — which is precisely the sort of thing the log
// exists to make impossible. What changed is the auditable fact; what it
// changed to is on the object.
func changedProjectFields(body patchProjectRequest, continuity continuityChange) []string {
	fields := []string{}
	for _, field := range []struct {
		name    string
		changed bool
	}{
		{"productionBranch", body.ProductionBranch != nil},
		{"previews", body.Previews != nil},
		{"previewsProtected", body.PreviewsProtected != nil},
		{"previewsMax", body.PreviewsMax != nil},
		{"previewsForks", body.PreviewsForks != nil},
		{"exposure", body.Exposure != nil},
		{"buildStrategy", body.BuildStrategy != nil},
		{"dockerfilePath", body.DockerfilePath != nil},
		{"dockerfileTarget", body.DockerfileTarget != nil},
		{"rootDirectory", body.RootDirectory != nil},
		{"skipUnchanged", body.SkipUnchanged != nil},
		{"port", body.Port != nil},
		{"replicas", body.Replicas != nil},
		{"cpu", body.CPU != nil},
		{"memory", body.Memory != nil},
		{"health", body.Health != nil},
		{"init", body.Init != nil},
		{"command", body.Command != nil},
		{"args", body.Args != nil},
		{"previewArgs", body.PreviewArgs != nil},
		{"singleton", body.Singleton != nil},
		{"notRequestDriven", body.NotRequestDriven != nil},
		{"promotionStages", body.PromotionStages != nil},
		{"processes", body.Processes != nil},
		{"files", body.Files != nil},
		{"offers", body.Offers != nil},
		{"dataClass", body.DataClass != nil},
		{"image", body.Image != nil},
	} {
		if field.changed {
			fields = append(fields, field.name)
		}
	}
	return append(fields, continuity.changedFields()...)
}
