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
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/gitprovider"
)

// gitReporting posts what the platform did with a commit back to the
// repository it came from: a status check per build, a deployment per
// environment, and one pull request comment per preview.
//
// Everything here is best effort by construction. A revoked token is the
// Connection reconciler's business — it probes the credential and turns the
// connection red — and a build that produced an image did produce an image
// whether or not the provider would hear about it. So no method returns an
// error to a reconciler: they log, and the Environment records its last
// attempt in status.gitReport.
type gitReporting struct {
	client.Client
	// Factory resolves the git provider for a Connection. Defaults to
	// gitprovider.Default; tests inject fakes.
	Factory gitprovider.Factory
}

// reporterFor resolves the status-reporting half of the Project's source
// provider. The second return is false whenever the platform should stay
// quiet: no Connection, a Connection that does not claim statusChecks, a
// provider with no implementation, a missing credential, or a provider that
// can be a source but cannot post anything back yet.
func (g gitReporting) reporterFor(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
) (gitprovider.StatusReporter, bool) {
	provider, ok := g.reportingProviderFor(ctx, project)
	if !ok {
		return nil, false
	}
	return gitprovider.Reporter(provider)
}

// publisherFor resolves the deployment-publishing half, which not every forge
// has: Gitea keeps no deployment record at all. Its absence is not a failure
// and must not stop the commit status or the pull request comment.
func (g gitReporting) publisherFor(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
) (gitprovider.DeploymentPublisher, bool) {
	provider, ok := g.reportingProviderFor(ctx, project)
	if !ok {
		return nil, false
	}
	return gitprovider.Deployments(provider)
}

// reportingProviderFor builds the Project's source provider, once the
// Connection behind it exists, claims statusChecks and holds a credential.
func (g gitReporting) reportingProviderFor(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
) (gitprovider.Provider, bool) {
	// A project with no repository has no commit to report a verdict onto
	// and no provider to report it to (#307).
	if !project.Spec.Source.HasRepository() {
		return nil, false
	}
	conn := &kitchenv1alpha1.Connection{}
	key := types.NamespacedName{Namespace: project.Namespace, Name: project.Spec.Source.GitSource().ConnectionRef.Name}
	if err := g.Get(ctx, key, conn); err != nil {
		return nil, false
	}
	if !connectionProvides(conn, kitchenv1alpha1.CapabilityStatusChecks) {
		return nil, false
	}

	creds := &corev1.Secret{}
	credsKey := types.NamespacedName{Namespace: conn.Namespace, Name: conn.Spec.CredentialsSecretRef.Name}
	if err := g.Get(ctx, credsKey, creds); err != nil {
		return nil, false
	}
	token := string(creds.Data[gitCredentialsTokenKey])
	if token == "" {
		return nil, false
	}

	factory := g.Factory
	if factory == nil {
		factory = gitprovider.Default
	}
	provider, err := factory(conn, token)
	if err != nil {
		return nil, false
	}
	return provider, true
}

// connectionProvides reports whether a Connection offers a capability. A
// Connection whose status has not been written yet claims nothing, which is
// the honest answer while its reconciler has not looked at it.
func connectionProvides(conn *kitchenv1alpha1.Connection, capability kitchenv1alpha1.Capability) bool {
	for _, c := range conn.Status.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}

// reportBuild posts the build's state as a status check on its commit.
func (g gitReporting) reportBuild(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
	build *kitchenv1alpha1.Build,
	state gitprovider.CommitState,
	description string,
) {
	reporter, ok := g.reporterFor(ctx, project)
	if !ok {
		return
	}

	status := gitprovider.CommitStatus{
		SHA:         build.Spec.Git.SHA,
		State:       state,
		Context:     commitStatusContext(project.Name),
		Description: description,
	}
	if kitchen := g.platform(ctx); kitchen != nil {
		status.TargetURL = dashboardURL(kitchen, "builds", build.Name)
	}

	log := logf.FromContext(ctx)
	if err := reporter.SetCommitStatus(ctx, project.Spec.Source.GitSource().Repo, status); err != nil {
		// The build itself is unaffected: this is the platform failing to
		// narrate it, and the Connection's own probe says why.
		log.Error(err, "failed to post the commit status", "project", project.Name,
			"repo", project.Spec.Source.GitSource().Repo, "sha", build.Spec.Git.SHA)
		return
	}
	log.V(1).Info("posted commit status", "project", project.Name, "sha", build.Spec.Git.SHA, "state", state)
}

// reportPreviewRefused tells the pull request that it is not getting a
// preview environment, and why (#294).
//
// It says it twice on purpose, because the two readers are different people.
// The commit status is what a reviewer sees in the checks list without opening
// anything, under a context of its own so that it cannot overwrite the build's
// verdict — the build succeeded, and a refused preview must not read as a
// failed build. The comment is what somebody who wants to know what to do
// about it reads, and it is the same comment a preview would have had: written
// under the same marker, so a preview that appears on the next push rewrites
// this in place rather than leaving the refusal underneath it.
//
// It is best effort like everything else here: nothing about the refusal
// depends on the provider hearing it, and the Project's own status carries it
// either way.
func (g gitReporting) reportPreviewRefused(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
	build *kitchenv1alpha1.Build,
	pullRequest int32,
	envName string,
	reason string,
) {
	g.reportPreviewBlocked(ctx, project, previewBlock{
		Revision:    build.Spec.Git,
		PullRequest: pullRequest,
		Environment: envName,
		Headline:    "no preview: the project is at its preview ceiling",
		Reason:      reason,
		FollowUp: "Nothing is queued: push again once a slot is free and this pull request " +
			"gets its preview then.",
	})
}

// previewBlock is one "you were expecting a preview and there is not going to
// be one": what the platform declined, said in the two voices a pull request
// is spoken to in.
type previewBlock struct {
	// Revision the pull request's head is at — the commit the status lands on.
	Revision kitchenv1alpha1.GitRevision
	// PullRequest the comment belongs to.
	PullRequest int32
	// Environment names the preview that was not created, which is what the
	// comment's marker is keyed on: a preview that appears later rewrites this
	// comment in place rather than leaving the refusal underneath it.
	Environment string
	// Headline is the commit status description. Every provider truncates it,
	// so it carries the fact and Reason carries the sentence.
	Headline string
	// Reason is the sentence: what was refused and which setting moves it.
	Reason string
	// FollowUp is the line under it — what, if anything, the reader can do
	// that changes the answer. The ceiling's resolves itself on a later push;
	// a fork's needs somebody with admin on the project first.
	FollowUp string
}

// reportPreviewBlocked is the shape of every refused preview the platform has:
// the ceiling above (#294), and a pull request from a fork (#422).
//
// It takes a revision rather than a Build because the fork refusal happens in
// the receiver, before any Build exists — which is the point of refusing a
// fork there rather than deep in the build.
func (g gitReporting) reportPreviewBlocked(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
	block previewBlock,
) {
	reporter, ok := g.reporterFor(ctx, project)
	if !ok {
		return
	}
	log := logf.FromContext(ctx)
	repo := project.Spec.Source.GitSource().Repo

	status := gitprovider.CommitStatus{
		SHA:         block.Revision.SHA,
		State:       gitprovider.CommitFailure,
		Context:     previewStatusContext(project.Name),
		Description: block.Headline,
	}
	if kitchen := g.platform(ctx); kitchen != nil {
		status.TargetURL = dashboardURL(kitchen, "projects", project.Name)
	}
	if err := reporter.SetCommitStatus(ctx, repo, status); err != nil {
		log.Error(err, "failed to post the refused-preview status", "project", project.Name,
			"sha", block.Revision.SHA)
	}

	comment := previewComment{
		Environment: block.Environment,
		Project:     project.Name,
		Refused:     block.Reason,
		RefusedNext: block.FollowUp,
		Revision:    block.Revision,
	}
	if _, err := reporter.UpsertComment(ctx, repo, gitprovider.Comment{
		PullRequest: block.PullRequest,
		Marker:      comment.marker(),
		Body:        comment.body(),
	}); err != nil {
		log.Error(err, "failed to write the refused-preview comment", "project", project.Name,
			"pullRequest", block.PullRequest)
	}
}

// reportEnvironment publishes the environment's deployment, and for a preview
// also the pull request comment carrying its URL. It returns the report to
// record in status — including the failure, when the provider refused it.
func (g gitReporting) reportEnvironment(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
	env *kitchenv1alpha1.Environment,
	revision kitchenv1alpha1.GitRevision,
	state gitprovider.DeploymentState,
	protected bool,
	previous *kitchenv1alpha1.GitReport,
) *kitchenv1alpha1.GitReport {
	reporter, ok := g.reporterFor(ctx, project)
	if !ok {
		// Nothing to report to. Whatever was recorded before was reported to
		// a provider the platform can no longer reach, so it stays as it is.
		return previous
	}

	now := metav1.Now()
	report := &kitchenv1alpha1.GitReport{
		Revision:    revision.SHA,
		State:       string(state),
		URL:         env.Status.URL,
		Description: deploymentDescription(env, state),
		At:          &now,
	}
	if previous != nil {
		report.CommentID = previous.CommentID
	}

	log := logf.FromContext(ctx)
	repo := project.Spec.Source.GitSource().Repo

	// A forge with no deployment record still gets everything else. Only a
	// provider that has the half and refused it is a failure worth recording.
	if publisher, ok := g.publisherFor(ctx, project); ok {
		err := publisher.PublishDeployment(ctx, repo, gitprovider.Deployment{
			SHA:         revision.SHA,
			Ref:         revision.Branch,
			Environment: env.Name,
			State:       state,
			Description: report.Description,
			URL:         env.Status.URL,
			// A promotion stage is neither: it is not torn down with a pull
			// request, and it is not production. Before #490 every rung was
			// typed production and the forge was told so of all of them.
			Transient:  env.Spec.Type == kitchenv1alpha1.EnvironmentPreview,
			Production: env.Spec.Type == kitchenv1alpha1.EnvironmentProduction,
		})
		if err != nil {
			log.Error(err, "failed to publish the deployment", "environment", env.Name, "repo", repo)
			report.Error = err.Error()
			return report
		}
	}

	// Only a preview belongs to a pull request, and the comment is the half
	// of this feature a reviewer actually reads.
	if env.Spec.Type != kitchenv1alpha1.EnvironmentPreview || env.Spec.Preview == nil {
		return report
	}

	comment := previewComment{
		Environment:  env.Name,
		Project:      project.Name,
		URL:          env.Status.URL,
		Phase:        env.Status.Phase,
		Release:      env.Spec.ReleaseRef.Name,
		Revision:     revision,
		Protected:    protected,
		Internal:     project.Spec.Exposure.IsInternal(),
		DashboardURL: g.environmentPage(ctx, env),
		Failure:      previewFailureSentence(env, state),
		Paused:       pausedMessage(env),
	}
	id, err := reporter.UpsertComment(ctx, repo, gitprovider.Comment{
		PullRequest: env.Spec.Preview.PullRequest,
		ID:          report.CommentID,
		Marker:      comment.marker(),
		Body:        comment.body(),
	})
	if err != nil {
		log.Error(err, "failed to write the pull request comment", "environment", env.Name,
			"pullRequest", env.Spec.Preview.PullRequest)
		report.Error = err.Error()
		return report
	}
	report.CommentID = id
	log.V(1).Info("reported deploy status", "environment", env.Name, "state", state,
		"pullRequest", env.Spec.Preview.PullRequest)
	return report
}

// retireEnvironment tells the provider a preview is gone: the deployment goes
// inactive, and the comment stops advertising a URL that no longer answers.
// It runs while the Environment is being deleted, so it reports rather than
// records — there is no status left to write it to.
func (g gitReporting) retireEnvironment(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	report *kitchenv1alpha1.GitReport,
) {
	if report == nil || report.Revision == "" || env.Spec.Preview == nil {
		return
	}

	project := &kitchenv1alpha1.Project{}
	key := types.NamespacedName{Namespace: env.Namespace, Name: env.Spec.ProjectRef.Name}
	if err := g.Get(ctx, key, project); err != nil {
		return
	}
	reporter, ok := g.reporterFor(ctx, project)
	if !ok {
		return
	}

	log := logf.FromContext(ctx)
	repo := project.Spec.Source.GitSource().Repo
	if publisher, ok := g.publisherFor(ctx, project); ok {
		err := publisher.PublishDeployment(ctx, repo, gitprovider.Deployment{
			SHA:         report.Revision,
			Environment: env.Name,
			State:       gitprovider.DeploymentInactive,
			Description: "the preview environment was removed",
			Transient:   true,
		})
		if err != nil {
			log.Error(err, "failed to retire the deployment", "environment", env.Name, "repo", repo)
		}
	}

	comment := previewComment{
		Environment: env.Name,
		Project:     project.Name,
		Removed:     true,
		Revision:    kitchenv1alpha1.GitRevision{SHA: report.Revision},
	}
	if _, err := reporter.UpsertComment(ctx, repo, gitprovider.Comment{
		PullRequest: env.Spec.Preview.PullRequest,
		ID:          report.CommentID,
		Marker:      comment.marker(),
		Body:        comment.body(),
	}); err != nil {
		log.Error(err, "failed to close out the pull request comment", "environment", env.Name)
	}
}

// platform loads the Kitchen singleton for the URLs a report links to. A
// platform that cannot be read is not a reason to skip the report: a status
// check without a target URL still says whether the build passed.
func (g gitReporting) platform(ctx context.Context) *kitchenv1alpha1.Kitchen {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := g.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
		return nil
	}
	return kitchen
}

// environmentPage is the environment's page in the dashboard, empty when the
// platform does not know its own address.
func (g gitReporting) environmentPage(ctx context.Context, env *kitchenv1alpha1.Environment) string {
	kitchen := g.platform(ctx)
	if kitchen == nil {
		return ""
	}
	return dashboardURL(kitchen, "environments", env.Name)
}

// commitStatusContext names the check on a commit. It carries the project,
// because a provider keys statuses by context and one repository can feed
// several Kitchen projects — sharing a context would have them overwrite each
// other's verdicts.
func commitStatusContext(projectName string) string {
	return "kitchen/" + projectName
}

// previewStatusContext names the preview's own check, beside the build's
// rather than over it. A build that produced an image did produce an image
// whether or not the platform had room to preview it, and one context
// carrying both verdicts would have a refused preview read as a failed build.
func previewStatusContext(projectName string) string {
	return "kitchen/" + projectName + "/preview"
}

// dashboardURL points at a page of the dashboard, which is served from the
// same origin as the API.
func dashboardURL(kitchen *kitchenv1alpha1.Kitchen, section, name string) string {
	return fmt.Sprintf("%s/%s/%s", strings.TrimSuffix(apiExternalURL(kitchen), "/"), section, name)
}

// deploymentDescription is the one line a provider shows next to a deployment.
//
// A failed one says why (#597). It used to be a switch over the state and
// nothing else, so every failed deploy of every environment read
// "<env> could not be deployed" — the one thing the reader already knew — while
// the sentence saying what actually happened sat on the Environment two fields
// away. A pull request comment that is wrong four times in ten and never says
// how teaches a reviewer to stop reading it.
//
// The fact leads and the reason follows, because every provider truncates
// this: GitHub cuts it at a hundred and forty characters, so a reader who
// only gets the first clause still learns which environment and that it did
// not deploy, and the pull request comment carries the sentence whole.
func deploymentDescription(env *kitchenv1alpha1.Environment, state gitprovider.DeploymentState) string {
	switch state {
	case gitprovider.DeploymentSuccess:
		return fmt.Sprintf("%s is live", env.Name)
	case gitprovider.DeploymentFailure:
		if reason := deployFailureReason(env); reason != "" {
			return fmt.Sprintf("%s could not be deployed: %s", env.Name, reason)
		}
		return fmt.Sprintf("%s could not be deployed", env.Name)
	case gitprovider.DeploymentInactive:
		// The one inactive deployment that is still there (#656): a paused
		// preview says why it stopped and how to bring it back, in the
		// words its Paused condition carries.
		if paused := pausedMessage(env); paused != "" {
			return fmt.Sprintf("%s is %s", env.Name, paused)
		}
		return fmt.Sprintf("%s was removed", env.Name)
	default:
		return fmt.Sprintf("%s is deploying", env.Name)
	}
}

// deployFailureReason is why an environment's deploy did not finish, in the
// words the platform already put on it.
//
// Both paths that make an Environment Degraded write their sentence twice:
// once on the condition the fault is specifically about — the deploy tasks, or
// the workload whose container the kubelet would not start — and once on
// Ready, which is where every reader of "is this environment all right" takes
// its answer from. So Ready is read first not as a fallback but because it is
// the one condition guaranteed to be carrying the sentence, and because it is
// the sentence the dashboard draws: the pull request comment and the screen
// then say the same thing in the same words, which is the half of this a
// reviewer cross-checks.
//
// The two specific conditions are read after it for an Environment written by
// an older operator, or by anything that set one of them without setting
// Ready.
func deployFailureReason(env *kitchenv1alpha1.Environment) string {
	for _, condType := range []string{condReady, condDeployTasks, condWorkloadAvailable} {
		condition := meta.FindStatusCondition(env.Status.Conditions, condType)
		if condition == nil || condition.Status != metav1.ConditionFalse {
			continue
		}
		if message := strings.TrimSpace(condition.Message); message != "" {
			return message
		}
	}
	return ""
}

// previewFailureSentence is what the pull request comment says about a deploy
// that did not finish.
//
// An environment that recorded nothing still gets a sentence, because
// "Failed" in a table with no account beside it is exactly what a reviewer
// cannot act on — and "nobody wrote down why" is at least an honest answer,
// and one that is itself worth reporting.
func previewFailureSentence(env *kitchenv1alpha1.Environment, state gitprovider.DeploymentState) string {
	if state != gitprovider.DeploymentFailure {
		return ""
	}
	if reason := deployFailureReason(env); reason != "" {
		return reason
	}
	return "the platform recorded no reason for it"
}

// fullStop ends a sentence exactly once, whatever the sentence it was handed
// already did. The messages this renders are conditions written by half a
// dozen places in the operator and they do not agree about the last
// character.
func fullStop(sentence string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(sentence), ".")
	if trimmed == "" {
		return ""
	}
	return trimmed + "."
}

// deploymentStateFor translates an Environment's phase into the deployment
// state a provider understands.
func deploymentStateFor(phase kitchenv1alpha1.EnvironmentPhase) gitprovider.DeploymentState {
	switch phase {
	case kitchenv1alpha1.EnvironmentLive:
		return gitprovider.DeploymentSuccess
	case kitchenv1alpha1.EnvironmentDegraded:
		return gitprovider.DeploymentFailure
	// A paused preview is not deploying and has not failed: nothing runs
	// behind its URL, which is what a provider means by inactive (#656).
	case kitchenv1alpha1.EnvironmentPaused:
		return gitprovider.DeploymentInactive
	default:
		return gitprovider.DeploymentInProgress
	}
}

// previewComment is the pull request comment the platform keeps for a preview
// environment: written once when the preview first appears, rewritten in
// place on every deploy after that.
type previewComment struct {
	Environment  string
	Project      string
	URL          string
	Phase        kitchenv1alpha1.EnvironmentPhase
	Release      string
	Revision     kitchenv1alpha1.GitRevision
	DashboardURL string
	// Protected says the preview is gated behind platform login, which the
	// comment has to explain: a reviewer who is not a platform user meets a
	// sign-in page and would otherwise read it as a broken link.
	Protected bool
	// Internal says the project is published nowhere, which the comment has
	// to explain for the same reason: the row that carries the address is
	// missing, and a comment that only left it out would read as a preview
	// whose URL failed to appear.
	Internal bool
	// Removed turns the comment into the record of a preview that is gone.
	Removed bool
	// Refused turns it into the record of a preview the platform declined to
	// create, carrying the sentence that says why and where to change it
	// (#294). It is the same comment under the same marker, so the preview
	// this pull request gets on a later push rewrites it in place.
	Refused string
	// RefusedNext is the line under the refusal: what the reader can do that
	// changes the answer. It is separate from Refused because the two
	// refusals differ in exactly this — a ceiling frees itself and a fork
	// needs somebody with admin on the project.
	RefusedNext string
	// Failure is why this deploy did not finish, set exactly when the status
	// row above reads Failed (#597).
	//
	// It is a different thing from Refused, which is a preview that was never
	// created. This one was created, it was deployed into, and something
	// stopped it — a deploy task that failed, a container the kubelet would
	// not start, a volume step that did not run — and the sentence is the
	// platform's own account of which.
	//
	// The comment is where it has to be legible, because the comment is the
	// only surface an outside reviewer has: the deployment status's
	// description is cut short by the provider and the dashboard is behind
	// the platform's login.
	Failure string
	// Paused is why this preview is paused and how to bring it back, set
	// exactly when the status row reads Paused (#656). The comment is where
	// an outside reviewer meets a preview URL that stopped answering, so it
	// is where the sentence has to be.
	Paused string
}

// marker identifies the platform's own comment. It is per environment rather
// than per repository, since one pull request can carry previews of several
// Kitchen projects watching the same repository.
func (c previewComment) marker() string {
	return fmt.Sprintf("<!-- kitchen-preview: %s -->", c.Environment)
}

// body renders the whole comment, marker included.
func (c previewComment) body() string {
	var b strings.Builder
	b.WriteString(c.marker())
	b.WriteString("\n### Kitchen preview\n\n")

	if c.Removed {
		fmt.Fprintf(&b, "The preview environment `%s` has been removed.\n", c.Environment)
		return b.String()
	}

	if c.Refused != "" {
		fmt.Fprintf(&b, "**No preview environment for this pull request.** %s.\n", c.Refused)
		if c.RefusedNext != "" {
			fmt.Fprintf(&b, "\n%s\n", c.RefusedNext)
		}
		return b.String()
	}

	b.WriteString("| | |\n| --- | --- |\n")
	// A paused preview's address answers nothing until it is resumed, so the
	// comment stops advertising it, the way a removed one's does.
	if c.URL != "" && c.Paused == "" {
		fmt.Fprintf(&b, "| **Preview** | %s |\n", c.URL)
	}
	fmt.Fprintf(&b, "| **Status** | %s |\n", previewStatusWord(c.Phase))
	if c.Revision.SHA != "" {
		fmt.Fprintf(&b, "| **Commit** | `%s` |\n", shortSHA(c.Revision.SHA))
	}
	if c.Release != "" {
		fmt.Fprintf(&b, "| **Release** | `%s` |\n", c.Release)
	}
	if c.DashboardURL != "" {
		fmt.Fprintf(&b, "| **Dashboard** | [%s](%s) |\n", c.Environment, c.DashboardURL)
	}

	// Directly under the table, ahead of the notes about the gate and the
	// exposure: those explain a preview that is working and this one is the
	// answer to the question the Failed row has just raised.
	// The lead-in ends in a dash rather than a full stop so that the sentence
	// can follow it unaltered: every condition message in the operator starts
	// lower case, and capitalising one here would make the comment and the
	// screen differ in the one place they are meant to agree.
	if c.Failure != "" {
		fmt.Fprintf(&b, "\n**This deploy did not finish** — %s\n", fullStop(c.Failure))
	}
	if c.Paused != "" {
		fmt.Fprintf(&b, "\n**This preview is paused** — %s\n", fullStop(c.Paused))
	}

	if c.Internal {
		b.WriteString("\nThis project is internal, so the preview has no address on the internet — " +
			"it runs and is reachable inside the cluster, like every environment of the project. " +
			"That is `exposure: internal` working, not a preview that failed to publish.\n")
	}
	if c.Protected {
		b.WriteString("\nThis preview is gated behind Kitchen's login: an anonymous visitor is sent " +
			"to sign in first. That is the gate working, not a broken link.\n")
	}
	return b.String()
}

// previewStatusWord is the phase in the words a pull request reader expects,
// rather than the Environment's own vocabulary.
func previewStatusWord(phase kitchenv1alpha1.EnvironmentPhase) string {
	switch phase {
	case kitchenv1alpha1.EnvironmentLive:
		return "Ready"
	case kitchenv1alpha1.EnvironmentDegraded:
		return "Failed"
	case kitchenv1alpha1.EnvironmentTerminating:
		return "Removing"
	case kitchenv1alpha1.EnvironmentPaused:
		return "Paused"
	default:
		return "Building"
	}
}
