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
	"fmt"
	"net/http"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/clickhouse"
	"github.com/Bermos/Kitchen/internal/controller"
)

// `POST /environments/{name}/pause` and `POST /environments/{name}/resume` —
// a preview taken off the air without being torn down, and brought back
// (#656).
//
// The platform pauses a preview nobody has pushed to for
// `spec.previews.pauseAfter` on its own; these are the same state reached by
// a person, and the way back from either. Both are a developer's write, the
// bar redeploying sets, because both are the same kind of power over the same
// object: what runs behind a preview's URL.
//
// Resuming has two answers and the response says which it was. While the
// Release the preview was paused on still exists, resuming is a scale-up —
// the pause comes off and the reconciler writes every replica count back. A
// paused preview no longer protects its Release from retention, though, so it
// may be gone; then resuming builds the pull request's head again, and the
// pause comes off when that build's Release is routed to the preview, through
// exactly the path a push takes.

// Resume outcomes, as the response names them.
const (
	// resumeScaleUp: the Release was still there, and the pause is off.
	resumeScaleUp = "scaleUp"
	// resumeRebuild: the Release was pruned, and a build of the pull
	// request's head will resume the preview when its Release is routed.
	resumeRebuild = "rebuild"
)

// pauseView is a paused preview's pause, as the environment views carry it.
type pauseView struct {
	// Reason is `Stale` (the platform's sweep) or `Requested` (a person).
	Reason string    `json:"reason"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at"`
}

func newPauseView(env *kitchenv1alpha1.Environment) *pauseView {
	if !env.IsPaused() {
		return nil
	}
	return &pauseView{
		Reason: string(env.Spec.Paused.Reason),
		By:     env.Spec.Paused.By,
		At:     env.Spec.Paused.At.Time,
	}
}

// pauseAnswer is what both routes answer with: 202, because the scale-down
// and the scale-up are the environment reconciler's, and the environment's own
// screen is where they are watched.
type pauseAnswer struct {
	Environment string `json:"environment"`
	Project     string `json:"project"`
	// Paused is the state the call left the spec in.
	Paused bool `json:"paused"`
	// Outcome is set on a resume: `scaleUp` when the Release was still there
	// and the pause is off, `rebuild` when it was pruned and Build is the
	// build of the pull request's head that will bring the preview back.
	Outcome string `json:"outcome,omitempty"`
	Release string `json:"release,omitempty"`
	Build   string `json:"build,omitempty"`
	Message string `json:"message"`
}

// pausablePreview reads the environment a pause or resume names and refuses
// anything that is not a preview, answering the request itself when it does.
func (s *Server) pausablePreview(w http.ResponseWriter, req *http.Request) (*kitchenv1alpha1.Environment, bool) {
	env := &kitchenv1alpha1.Environment{}
	if err := s.get(req.Context(), req.PathValue("name"), env); err != nil {
		s.writeError(w, err)
		return nil, false
	}
	if env.Spec.Type != kitchenv1alpha1.EnvironmentPreview || env.Spec.Preview == nil {
		badRequest(w, "%s is a %s environment, and only a preview can be paused: production and the stages "+
			"of a pipeline are what a project is for. Roll it back or delete it instead",
			env.Name, env.Spec.Type)
		return nil, false
	}
	if !env.DeletionTimestamp.IsZero() {
		writeJSON(w, http.StatusConflict, errorBody{Error: fmt.Sprintf(
			"%s is being removed with its pull request", env.Name)})
		return nil, false
	}
	return env, true
}

func (s *Server) pauseEnvironment(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	env, ok := s.pausablePreview(w, req)
	if !ok {
		return
	}
	if env.IsPaused() {
		writeJSON(w, http.StatusConflict, errorBody{Error: fmt.Sprintf(
			"%s is already paused (%s): resume it to bring it back", env.Name,
			describePause(env.Spec.Paused))})
		return
	}

	caller, _ := CallerFrom(ctx)
	base := env.DeepCopy()
	env.Spec.Paused = controller.PauseSpec(kitchenv1alpha1.PauseRequested, callerName(caller), time.Now())
	sentence := fmt.Sprintf("preview %s was paused on request", env.Name)
	if !s.recorded(w, req, controller.PausedTransition(env, sentence)) {
		return
	}
	if err := s.Client.Patch(ctx, env, client.MergeFrom(base)); err != nil {
		s.writeError(w, err)
		return
	}
	s.log().Info("preview paused through the api", "environment", env.Name, "caller", callerName(caller))
	s.Activity.Record(ctx, controller.PreviewPausedEvent(env, callerName(caller), sentence))
	writeJSON(w, http.StatusAccepted, pauseAnswer{
		Environment: env.Name,
		Project:     env.Spec.ProjectRef.Name,
		Paused:      true,
		Release:     env.Spec.ReleaseRef.Name,
		Message: fmt.Sprintf("%s is pausing: its workloads go to zero and its release is no longer kept on "+
			"its account. A new commit on the pull request, or resuming it, brings it back", env.Name),
	})
}

func (s *Server) resumeEnvironment(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	env, ok := s.pausablePreview(w, req)
	if !ok {
		return
	}
	release := &kitchenv1alpha1.Release{}
	err := s.get(ctx, env.Spec.ReleaseRef.Name, release)
	missing := apierrors.IsNotFound(err) || env.Spec.ReleaseRef.Name == ""
	if err != nil && !missing {
		s.writeError(w, err)
		return
	}
	switch {
	// A preview whose Release is gone is resumable whether or not it is
	// paused. The one that is not is a resume that raced a prune: the pause
	// came off while retention was deleting the Release it had stopped
	// protecting, and the preview is left running nothing. Rebuilding the
	// pull request's head is the way back from both, so both are offered it.
	case missing:
		s.resumeByRebuilding(w, req, env)
	case !env.IsPaused():
		writeJSON(w, http.StatusConflict, errorBody{Error: fmt.Sprintf(
			"%s is not paused, so there is nothing to resume", env.Name)})
	default:
		s.resumeByScalingUp(w, req, env)
	}
}

// resumeByScalingUp takes the pause off a preview whose Release is still
// there. The reconciler does the rest.
func (s *Server) resumeByScalingUp(w http.ResponseWriter, req *http.Request, env *kitchenv1alpha1.Environment) {
	ctx := req.Context()
	caller, _ := CallerFrom(ctx)
	was := env.Spec.Paused
	sentence := fmt.Sprintf("preview %s was resumed on request", env.Name)
	if !s.recorded(w, req, controller.ResumedTransition(env, was, sentence)) {
		return
	}
	// The clock first, so that no sweep reads the pause gone and the week of
	// quiet still on it (controller.MarkResumed says why).
	if err := controller.MarkResumed(ctx, s.Client, env, time.Now()); err != nil {
		s.writeError(w, err)
		return
	}
	base := env.DeepCopy()
	env.Spec.Paused = nil
	if err := s.Client.Patch(ctx, env, client.MergeFrom(base)); err != nil {
		s.writeError(w, err)
		return
	}
	s.log().Info("preview resumed through the api", "environment", env.Name, "caller", callerName(caller))
	s.Activity.Record(ctx, controller.PreviewResumedEvent(env, callerName(caller), sentence))
	writeJSON(w, http.StatusAccepted, pauseAnswer{
		Environment: env.Name,
		Project:     env.Spec.ProjectRef.Name,
		Outcome:     resumeScaleUp,
		Release:     env.Spec.ReleaseRef.Name,
		Message: fmt.Sprintf("%s is resuming on %s: its release was still there, so this is a scale-up",
			env.Name, env.Spec.ReleaseRef.Name),
	})
}

// resumeByRebuilding builds the pull request's head again for a preview whose
// Release retention took. The pause stays until the build's Release is routed
// to the preview, which is the path a push takes and the one that clears it.
//
// A build of the request that is already queued or running is that build,
// whichever commit it is of: its release is routed to the preview when it
// deploys, so a second would only build the same request twice.
func (s *Server) resumeByRebuilding(w http.ResponseWriter, req *http.Request, env *kitchenv1alpha1.Environment) {
	ctx := req.Context()
	caller, _ := CallerFrom(ctx)
	project := env.Spec.ProjectRef.Name
	pullRequest := env.Spec.Preview.PullRequest

	newest, underway, err := s.pullRequestBuilds(ctx, project, pullRequest)
	if err != nil {
		s.writeError(w, err)
		return
	}
	answer := pauseAnswer{
		Environment: env.Name,
		Project:     project,
		Paused:      env.IsPaused(),
		Outcome:     resumeRebuild,
	}
	if underway != nil {
		answer.Build = underway.Name
		answer.Message = fmt.Sprintf("%s's release was pruned; build %s of pull request "+
			"#%d is already under way and resumes it when it deploys", env.Name, underway.Name, pullRequest)
		writeJSON(w, http.StatusAccepted, answer)
		return
	}

	revision, ok := headRevision(env, newest)
	if !ok {
		writeJSON(w, http.StatusConflict, errorBody{Error: fmt.Sprintf(
			"%s's release was pruned, and the platform no longer knows which commit "+
				"pull request #%d is on: push to the pull request to bring the preview back",
			env.Name, pullRequest)})
		return
	}
	build := &kitchenv1alpha1.Build{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: buildNamePrefix(project, revision.SHA),
			Namespace:    s.Namespace,
			Labels:       map[string]string{"kitchen.bermos.dev/project": project},
			// Carrying the caller is also what makes this build build: a
			// person's rebuild is never answered with "the source did not
			// change" (#500), and the image behind this commit may well be
			// gone with its Release.
			Annotations: map[string]string{audit.RequestedByAnnotation: callerName(caller)},
		},
		Spec: kitchenv1alpha1.BuildSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: project},
			Git:        revision,
		},
	}
	if !s.recorded(w, req, audit.Transition{
		Object:      build,
		Kind:        audit.KindBuild,
		Operation:   clickhouse.AuditCreate,
		Correlation: revision.SHA,
		To:          string(kitchenv1alpha1.BuildQueued),
		Project:     project,
		Reason: fmt.Sprintf("a build of %s was requested to resume preview %s, whose release was pruned",
			revision.SHA, env.Name),
		Details: map[string]any{
			"commit": revision.SHA, "branch": revision.Branch,
			"pullRequest": pullRequest, "environment": env.Name,
		},
	}) {
		return
	}
	if err := s.Client.Create(ctx, build); err != nil {
		s.writeError(w, err)
		return
	}
	s.log().Info("a paused preview's head is being rebuilt to resume it",
		"environment", env.Name, "build", build.Name, "sha", revision.SHA, "caller", callerName(caller))
	s.Activity.Record(ctx, clickhouse.Event{
		Type:        clickhouse.EventPreviewResumed,
		Project:     project,
		Environment: env.Name,
		Build:       build.Name,
		Actor:       callerName(caller),
		Message: fmt.Sprintf("%s is being resumed: its release was pruned, so build %s rebuilds pull request #%d",
			env.Name, build.Name, pullRequest),
	})
	answer.Build = build.Name
	answer.Message = fmt.Sprintf("%s's release was pruned, so build %s rebuilds "+
		"pull request #%d's head (%s) and resumes it when it deploys", env.Name, build.Name, pullRequest,
		shortCommit(revision.SHA))
	writeJSON(w, http.StatusAccepted, answer)
}

// pullRequestBuilds answers, for one pull request of a project, its newest
// Build and the first of its Builds still queued or running. Either is nil
// when there is none.
func (s *Server) pullRequestBuilds(
	ctx context.Context,
	project string,
	pullRequest int32,
) (newest, underway *kitchenv1alpha1.Build, err error) {
	builds, err := s.builds(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	for i := range builds {
		number := builds[i].PullRequestNumber()
		if number == nil || *number != pullRequest {
			continue
		}
		if newest == nil {
			newest = &builds[i]
		}
		if underway == nil && buildUnderway(&builds[i]) {
			underway = &builds[i]
		}
	}
	return newest, underway, nil
}

// headRevision is the commit a resume rebuilds: the newest build of the pull
// request — which is the newest commit the platform heard of on it — or the
// commit last reported on the preview when every build is gone. The request
// number is written onto the spec either way, so that the build routes to this
// preview even when the build it copies learnt its request late.
func headRevision(env *kitchenv1alpha1.Environment, newest *kitchenv1alpha1.Build) (kitchenv1alpha1.GitRevision, bool) {
	pullRequest := env.Spec.Preview.PullRequest
	var revision kitchenv1alpha1.GitRevision
	switch {
	case newest != nil && newest.Spec.Git.SHA != "":
		revision = *newest.Spec.Git.DeepCopy()
	case env.Status.GitReport != nil && env.Status.GitReport.Revision != "":
		revision = kitchenv1alpha1.GitRevision{
			SHA:      env.Status.GitReport.Revision,
			Branch:   env.Spec.Preview.Branch,
			ForkRepo: env.Spec.Preview.ForkRepo,
		}
	default:
		return kitchenv1alpha1.GitRevision{}, false
	}
	revision.PullRequest = &pullRequest
	return revision, true
}

// buildUnderway is a build that has not reached an outcome yet.
func buildUnderway(build *kitchenv1alpha1.Build) bool {
	switch build.Status.Phase {
	case kitchenv1alpha1.BuildSucceeded, kitchenv1alpha1.BuildFailed,
		kitchenv1alpha1.BuildCancelled, kitchenv1alpha1.BuildSkipped:
		return false
	default:
		return true
	}
}

// describePause says who paused a preview and when, for a refusal.
func describePause(pause *kitchenv1alpha1.EnvironmentPause) string {
	when := pause.At.UTC().Format(time.RFC3339)
	if pause.Reason == kitchenv1alpha1.PauseStale {
		return "by the platform, nothing having been deployed to it, at " + when
	}
	if pause.By != "" {
		return "by " + pause.By + " at " + when
	}
	return "on request at " + when
}

// shortCommit is the seven characters a commit is read by.
func shortCommit(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
