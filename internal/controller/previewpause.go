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
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/activity"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/clickhouse"
)

// Pausing a preview nobody is pushing to (#656).
//
// A preview lived until its pull request's `closed` webhook arrived, and
// nothing else ended it. A request left open for months, or a `closed` event
// that was never delivered, kept a preview running for ever: its pods, its
// workers, its scheduled jobs and its dedicated backing services — and its
// Release, which release retention kept because something named it, and with
// it the images that Release points at. On a platform whose registry and
// cluster every project shares, an abandoned preview is a cost every other
// project pays.
//
// So a preview that has seen no new deploy for `spec.previews.pauseAfter` is
// paused. Paused is not deleted: the objects stay and the workloads go to
// zero, so bringing it back is a scale-up while its Release exists and a
// rebuild of the pull request's head when retention has taken it. What paused
// does change for everybody else is retention: a paused preview no longer
// protects its Release, so it stops pinning images in the registry.
//
// Three writers touch `spec.paused`, and this file holds what they share: the
// sweep below sets it, the API sets and clears it, and the build that next
// routes a release to the preview clears it (ensureEnvironment). The
// environment reconciler is the only thing that acts on it.

const (
	condPaused = "Paused"

	// ConditionPaused and its reasons are exported because the API classifies
	// them: a paused preview is a statement worth reading — somebody, or the
	// platform, asked for it — and not a fault. The reasons are the
	// PauseReason values, spelled the same so that the condition and the spec
	// cannot disagree about why. See internal/api/conditions.go.
	ConditionPaused = condPaused
	// ReasonPausedStale is a preview the staleness sweep paused.
	ReasonPausedStale = "Stale"
	// ReasonPausedRequested is a preview somebody paused through the API.
	ReasonPausedRequested = "Requested"

	// ConditionWorkloadAvailable and ReasonPaused are what a paused preview's
	// Ready and WorkloadAvailable conditions say: False, because nothing is
	// running, with a reason the API classifies as information rather than as
	// a workload that failed to come up.
	ConditionWorkloadAvailable = condWorkloadAvailable
	// ReasonPaused is a preview whose workloads are at zero on purpose.
	ReasonPaused = "Paused"
)

const (
	// previewPauseStepInterval is how often the sweep looks for stale
	// previews. The clock it compares against is measured in days, so ten
	// minutes is far finer than anybody can notice and one cached list per
	// step costs nothing.
	previewPauseStepInterval = 10 * time.Minute
)

// PauseSpec is the pause a writer puts on a preview: why, who, and when. It is
// one function so that the sweep and the API write exactly the same shape.
func PauseSpec(reason kitchenv1alpha1.PauseReason, by string, at time.Time) *kitchenv1alpha1.EnvironmentPause {
	return &kitchenv1alpha1.EnvironmentPause{Reason: reason, By: by, At: metav1.NewTime(at)}
}

// HumanDuration says a staleness period the way a person would: "7 days"
// rather than "168h0m0s".
func HumanDuration(d time.Duration) string {
	switch {
	case d >= 24*time.Hour && d%(24*time.Hour) == 0:
		if days := int(d / (24 * time.Hour)); days != 1 {
			return fmt.Sprintf("%d days", days)
		}
		return "1 day"
	case d >= time.Hour && d%time.Hour == 0:
		if hours := int(d / time.Hour); hours != 1 {
			return fmt.Sprintf("%d hours", hours)
		}
		return "1 hour"
	default:
		return d.String()
	}
}

// PauseSentence is why a preview is paused, in the words the conditions, the
// pull request comment and the dashboard all use. It leads with the fact and
// ends with what brings the preview back, because a reader who meets a
// preview that stopped answering needs both and has nowhere else to look.
//
// pauseAfter is the platform's current setting, named in a stale pause's
// sentence when it is on.
func PauseSentence(env *kitchenv1alpha1.Environment, pauseAfter time.Duration) string {
	pause := env.Spec.Paused
	if pause == nil {
		return ""
	}
	var why string
	switch pause.Reason {
	case kitchenv1alpha1.PauseStale:
		why = "paused by the platform: nothing new was deployed to it"
		if pauseAfter > 0 {
			why += " for " + HumanDuration(pauseAfter)
		}
	default:
		why = "paused on request"
		if pause.By != "" {
			why += " by " + pause.By
		}
	}
	// A statement of fact rather than an instruction: the condition, the pull
	// request comment and the dashboard are read by viewers too, and a viewer
	// is never handed a button they cannot press (docs/UI.md).
	return why + ". Its workloads are stopped and its release is no longer kept on its account. " +
		"A new commit on the pull request brings it back, and so does a developer of the project resuming it"
}

// MarkResumed restarts a preview's staleness clock: status.resumedAt, written
// before the caller takes spec.paused off.
//
// Every path that unpauses a preview calls it — a resume, a build routed to
// it, a redeploy, a move or an applied promotion — and calls it first. A pause taken off with the
// clock still showing a week of quiet would be paused again by the very next
// sweep, and the order means there is no moment at which the sweep can read
// the one without the other. The write is a status merge patch with no
// precondition, so it cannot lose to the reconciler's own status update; it
// refreshes env, so the caller's spec write that follows carries the current
// resourceVersion.
func MarkResumed(ctx context.Context, c client.Client, env *kitchenv1alpha1.Environment, at time.Time) error {
	base := env.DeepCopy()
	env.Status.ResumedAt = &metav1.Time{Time: at}
	return c.Status().Patch(ctx, env, client.MergeFrom(base))
}

// pausedTransition is the audit record of a pause, the same for every writer
// but the caller.
func pausedTransition(env *kitchenv1alpha1.Environment, reason, sentence string) audit.Transition {
	return audit.Transition{
		Object:  env,
		Kind:    audit.KindEnvironment,
		From:    "running",
		To:      "paused",
		Project: env.Spec.ProjectRef.Name,
		Reason:  sentence,
		Details: map[string]any{
			"release": env.Spec.ReleaseRef.Name,
			"pause":   reason,
		},
	}
}

// PausedTransition is the audit record the API writes when somebody pauses a
// preview. The caller is resolved by the API's own recorder.
func PausedTransition(env *kitchenv1alpha1.Environment, sentence string) audit.Transition {
	return pausedTransition(env, ReasonPausedRequested, sentence)
}

// ResumedTransition is the audit record of a preview coming back: by whom or
// what, and why.
func ResumedTransition(env *kitchenv1alpha1.Environment, was *kitchenv1alpha1.EnvironmentPause,
	sentence string) audit.Transition {
	details := map[string]any{"release": env.Spec.ReleaseRef.Name}
	if was != nil {
		details["pause"] = string(was.Reason)
		details["pausedBy"] = was.By
	}
	return audit.Transition{
		Object:  env,
		Kind:    audit.KindEnvironment,
		From:    "paused",
		To:      "running",
		Project: env.Spec.ProjectRef.Name,
		Reason:  sentence,
		Details: details,
	}
}

// PreviewPausedEvent and PreviewResumedEvent are the feed's entries.
func PreviewPausedEvent(env *kitchenv1alpha1.Environment, actor, message string) clickhouse.Event {
	return clickhouse.Event{
		Type:        clickhouse.EventPreviewPaused,
		Project:     env.Spec.ProjectRef.Name,
		Environment: env.Name,
		Release:     env.Spec.ReleaseRef.Name,
		Message:     message,
		Actor:       actor,
	}
}

// PreviewResumedEvent is the feed's entry for a preview coming back.
func PreviewResumedEvent(env *kitchenv1alpha1.Environment, actor, message string) clickhouse.Event {
	return clickhouse.Event{
		Type:        clickhouse.EventPreviewResumed,
		Project:     env.Spec.ProjectRef.Name,
		Environment: env.Name,
		Release:     env.Spec.ReleaseRef.Name,
		Message:     message,
		Actor:       actor,
	}
}

// PreviewPauseSweeper pauses the previews nothing has been deployed to for the
// platform's `spec.previews.pauseAfter`.
//
// It is a Runnable rather than a requeue on every Environment for the reasons
// the image poll is one: it must happen once across the platform rather than
// once per replica, and the clock it reads — the newest build of each pull
// request — is a question about every Build at once, which no single
// Environment's reconcile has the vantage point to ask cheaply.
//
// It only ever pauses. Bringing a preview back is a new commit or a person,
// never the sweep: an operator who raises the period, or turns it off, leaves
// the previews already paused as they are rather than waking every one of
// them at once — and a preview somebody paused by hand is not the sweep's to
// touch at all.
type PreviewPauseSweeper struct {
	Client client.Client

	// Audit is waited on and fail-closed: a pause the log refuses to record
	// is one this pass does not make. May be nil.
	Audit *audit.Recorder

	// Activity records each pause into the platform's feed. May be nil.
	Activity *activity.Recorder

	// Now is the clock. Nil is time.Now; tests move it to make a preview
	// stale without waiting a week.
	Now func() time.Time

	// StepInterval overrides previewPauseStepInterval. Tests alone set it.
	StepInterval time.Duration
}

// NeedLeaderElection makes the sweep a singleton. Two replicas would race to
// pause the same preview and record it twice.
func (s *PreviewPauseSweeper) NeedLeaderElection() bool { return true }

func (s *PreviewPauseSweeper) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// The Environments this pass writes and the Builds it reads are covered by
// the environment reconciler's own grants.

// Start implements manager.Runnable.
func (s *PreviewPauseSweeper) Start(ctx context.Context) error {
	step := s.StepInterval
	if step <= 0 {
		step = previewPauseStepInterval
	}
	// The setting is re-read on every step rather than watched, like the
	// image poll: an operator who has just changed the period should not have
	// to restart the operator for it to take.
	ticker := time.NewTicker(step)
	defer ticker.Stop()
	for {
		if _, err := s.SweepOnce(ctx); err != nil {
			logf.FromContext(ctx).V(1).Info("the preview pause sweep could not complete", "reason", err.Error())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// PreviewPauseReport is what one pass did, which is what a test asserts on.
type PreviewPauseReport struct {
	// Running is whether auto-pause is on at all.
	Running bool
	// Previews is how many running previews the pass looked at, Paused how
	// many of them it paused.
	Previews int
	Paused   []string
}

// buildClock is the newest build of each pull request, keyed by namespace,
// project and request number.
type buildClock map[string]time.Time

func buildClockKey(namespace, project string, pullRequest int32) string {
	return fmt.Sprintf("%s/%s/%d", namespace, project, pullRequest)
}

func newBuildClock(builds []kitchenv1alpha1.Build) buildClock {
	clock := buildClock{}
	for i := range builds {
		build := &builds[i]
		pullRequest := build.PullRequestNumber()
		if pullRequest == nil {
			continue
		}
		key := buildClockKey(build.Namespace, build.Spec.ProjectRef.Name, *pullRequest)
		if created := build.CreationTimestamp.Time; created.After(clock[key]) {
			clock[key] = created
		}
	}
	return clock
}

// LastActiveAt is the moment a preview's staleness runs from: the latest of
// when its current Release became current, when a pause last came off it, and
// the newest build of its pull request. A build counts even before it
// finishes, so that a preview whose next commit is building right now is not
// paused underneath it; a resume counts so that a preview somebody brought
// back on its old release gets a whole period before the next pause.
func LastActiveAt(env *kitchenv1alpha1.Environment, newestBuild time.Time) time.Time {
	since := env.QuietSince()
	if newestBuild.After(since) {
		return newestBuild
	}
	return since
}

// SweepOnce pauses every running preview that is stale.
//
// It is exported because it is the unit of the pass — a test drives it
// directly rather than waiting on a ticker.
func (s *PreviewPauseSweeper) SweepOnce(ctx context.Context) (PreviewPauseReport, error) {
	report := PreviewPauseReport{}
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := s.Client.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
		// A platform the operator cannot read its configuration for pauses
		// nothing: stopping somebody's preview on a guess is the wrong
		// direction to fail in.
		return report, client.IgnoreNotFound(err)
	}
	pauseAfter := kitchen.Spec.Previews.EffectivePauseAfter()
	if pauseAfter <= 0 {
		return report, nil
	}
	report.Running = true

	environments := &kitchenv1alpha1.EnvironmentList{}
	if err := s.Client.List(ctx, environments); err != nil {
		return report, err
	}
	builds := &kitchenv1alpha1.BuildList{}
	if err := s.Client.List(ctx, builds); err != nil {
		return report, err
	}
	clock := newBuildClock(builds.Items)
	now := s.now()

	for i := range environments.Items {
		env := &environments.Items[i]
		if env.Spec.Type != kitchenv1alpha1.EnvironmentPreview || env.Spec.Preview == nil ||
			env.IsPaused() || !env.DeletionTimestamp.IsZero() || env.Spec.ReleaseRef.Name == "" {
			continue
		}
		report.Previews++
		newest := clock[buildClockKey(env.Namespace, env.Spec.ProjectRef.Name, env.Spec.Preview.PullRequest)]
		last := LastActiveAt(env, newest)
		if now.Sub(last) < pauseAfter {
			continue
		}
		paused, err := s.pause(ctx, env, pauseAfter, last, now)
		if err != nil {
			return report, err
		}
		if paused {
			report.Paused = append(report.Paused, env.Name)
		}
	}
	return report, nil
}

// pause writes the pause onto one preview, recording it first. It reports
// whether the preview is now paused: false, with no error, when it was
// deleted or changed underneath the sweep.
func (s *PreviewPauseSweeper) pause(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	pauseAfter time.Duration,
	last, now time.Time,
) (bool, error) {
	base := env.DeepCopy()
	env.Spec.Paused = PauseSpec(kitchenv1alpha1.PauseStale, actorPreviewPauseSweep, now)
	sentence := fmt.Sprintf("preview %s was paused: nothing new was deployed to it for %s "+
		"(the last deploy, build or resume was %s)",
		env.Name, HumanDuration(pauseAfter), last.UTC().Format(time.RFC3339))

	transition := pausedTransition(env, ReasonPausedStale, sentence)
	transition.Controller = actorPreviewPauseSweep
	transition.Details["pauseAfter"] = pauseAfter.String()
	transition.Details["lastActive"] = last.UTC().Format(time.RFC3339)
	if err := s.Audit.Record(ctx, transition); err != nil {
		return false, err
	}
	// Optimistically locked: the list above is the cache's, and a preview
	// somebody resumed or pushed to since is one whose resourceVersion has
	// moved. Pausing it on the stale copy would undo that within the same
	// second, so a conflict is the sweep's cue to leave it for the next pass,
	// which reads the clock again. The record above then names a pause that
	// did not happen, which is the fail-closed direction: a log entry for an
	// act that was abandoned, never an act with no entry.
	if err := s.Client.Patch(ctx, env,
		client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsConflict(err) {
			logf.FromContext(ctx).Info("a stale preview changed under the sweep; it is read again next pass",
				"environment", env.Name)
			return false, nil
		}
		return false, client.IgnoreNotFound(err)
	}
	logf.FromContext(ctx).Info("paused a stale preview",
		"environment", env.Name, "project", env.Spec.ProjectRef.Name,
		"lastDeploy", last, "pauseAfter", pauseAfter)
	s.Activity.Record(ctx, PreviewPausedEvent(env, "", sentence))
	return true, nil
}
