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

package signals

import (
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
)

// The builds table of §7. Builds are where a developer notices the platform
// most, because a build that will not start is indistinguishable from a
// platform that is ignoring them.

const (
	SignalBuildQueueBackedUp   ID = "build.queue-backed-up"
	SignalBuildPodPending      ID = "build.pod-pending"
	SignalBuildStalled         ID = "build.stalled"
	SignalBuildFailingRepeated ID = "build.failing-repeatedly"
	SignalReleaseImageMissing  ID = "release.image-missing"
)

// buildStalledCondition is what the build reconciler calls a Job that has
// never had a pod. It is a condition rather than anything read off the pods
// here for the reason the condition exists: there are no pods, so a signal
// that started from them would be looking in the one place with nothing in it.
const buildStalledCondition = "Stalled"

func buildSignals() []Signal {
	return []Signal{{
		ID:       SignalBuildQueueBackedUp,
		Version:  2,
		Audience: AudienceDeveloper,
		Tiers:    Tiers{Developer: TierTicket, Operator: TierPage},
		Summary:  "builds are waiting far longer than a build normally takes",
		Requires: []Input{InputBuilds},
		Evaluate: evaluateBuildQueue,
	}, {
		ID:       SignalBuildPodPending,
		Version:  2,
		Audience: AudienceDeveloper,
		Tiers:    Tiers{Developer: TierTicket, Operator: TierTicket},
		Summary:  "a running build's pod cannot be scheduled",
		Requires: []Input{InputBuilds, InputPods},
		Evaluate: evaluateBuildPodPending,
	}, {
		ID:       SignalBuildStalled,
		Version:  2,
		Audience: AudienceDeveloper,
		Tiers:    Tiers{Developer: TierTicket, Operator: TierTicket},
		Summary:  "a running build's job has never created a pod",
		Requires: []Input{InputBuilds},
		Evaluate: evaluateBuildStalled,
	}, {
		ID:       SignalBuildFailingRepeated,
		Version:  2,
		Audience: AudienceDeveloper,
		Tiers:    Tiers{Developer: TierTicket, Operator: TierLog},
		Summary:  "a project's builds have failed several times in a row",
		Requires: []Input{InputBuilds},
		Evaluate: evaluateBuildFailing,
	}, {
		ID:      SignalReleaseImageMissing,
		Version: 1,
		// Developer, because the image is the project's and so is the lever:
		// deploying a newer commit, rolling back to a release whose image is
		// still there, or rebuilding the commit (#660). A rebuild is routed
		// the way any build of it is — to its pull request's preview, or to
		// the project's first target, through a promotion where that sets
		// requirements — so it recovers that environment, and a later stage
		// takes the rebuilt release by promotion.
		Audience: AudienceDeveloper,
		Tiers:    Tiers{Developer: TierTicket, Operator: TierTicket},
		Summary:  "an environment runs a release whose image is no longer in the platform's registry",
		// The registry prune pass is what reads the registry; it records on
		// the singleton every image a Release needs that it did not find.
		Requires: []Input{InputKitchen},
		Evaluate: evaluateReleaseImageMissing,
	}}
}

// evaluateReleaseImageMissing turns what the registry prune pass found
// missing into one finding per environment running it.
//
// Nothing is failing yet when this fires, and that is the point of it: the
// pods that are up already hold the image, and the first one that has to pull
// it again — a restart, a node drained, a scale-up — sits in an image pull
// failure with nothing anywhere saying why the image went (#655). A release no
// environment runs is not judged: it costs nothing until somebody rolls back
// to it, and the rollback reports its own failure.
func evaluateReleaseImageMissing(snapshot *Snapshot) []Finding {
	since := snapshot.Now
	if snapshot.Platform.RegistryPrunedAt != nil {
		since = *snapshot.Platform.RegistryPrunedAt
	}
	type key struct{ project, environment string }
	images := map[key][]string{}
	releases := map[key]string{}
	for _, missing := range snapshot.Platform.MissingImages {
		for _, environment := range missing.Environments {
			k := key{missing.Project, environment}
			images[k] = append(images[k], missing.Image)
			releases[k] = missing.Release
		}
	}
	keys := make([]key, 0, len(images))
	for k := range images {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].project != keys[j].project {
			return keys[i].project < keys[j].project
		}
		return keys[i].environment < keys[j].environment
	})
	findings := make([]Finding, 0, len(keys))
	for _, k := range keys {
		scope := Scope{Kind: ScopeEnvironment, Project: k.project, Environment: k.environment}
		what := "its image is"
		if len(images[k]) > 1 {
			what = fmt.Sprintf("%d of its images are", len(images[k]))
		}
		findings = append(findings, fire(SignalReleaseImageMissing, SeverityWarning, scope, since,
			fmt.Sprintf("%s runs a release whose image is gone from the registry", k.environment),
			sentence(
				fmt.Sprintf("%s runs release %s, and %s no longer in the platform's registry", k.environment, releases[k], what),
				"what is running now keeps running, but the next instance that has to start — a restart, a scale-up, a node replaced — cannot pull it",
				"deploying a newer commit, or rolling back to a release whose image is still there, recovers it; "+
					"so does rebuilding the commit, for the environment that build deploys to — "+
					"a later stage takes the rebuilt release by promotion",
			),
			environmentEvidence(k.environment, "")))
	}
	return findings
}

// evaluateBuildQueue measures the wait against what a build of this platform
// normally takes, rather than against a fixed number of minutes.
//
// A Rust build that queues for eight minutes on a platform where builds take
// six is fine; a static site that queues for eight minutes on a platform where
// builds take forty seconds is a concurrency limit doing its job badly. The
// floor is what stops a fresh platform, whose median is zero, from reporting
// every queued build as stuck.
func evaluateBuildQueue(snapshot *Snapshot) []Finding {
	median := medianBuildDuration(snapshot)
	threshold := time.Duration(float64(median) * BuildQueueFactor)
	if threshold < BuildQueueFloor {
		threshold = BuildQueueFloor
	}

	waiting := make([]*kitchenv1alpha1.Build, 0, 4)
	oldestWait := time.Duration(0)
	for i := range snapshot.Builds {
		build := &snapshot.Builds[i]
		if build.Status.Phase != kitchenv1alpha1.BuildQueued {
			continue
		}
		wait := snapshot.Now.Sub(build.CreationTimestamp.Time)
		if wait < threshold {
			continue
		}
		waiting = append(waiting, build)
		if wait > oldestWait {
			oldestWait = wait
		}
	}
	if len(waiting) == 0 {
		return nil
	}

	scope := Scope{Kind: ScopePlatform, Name: "builds"}
	return []Finding{fire(SignalBuildQueueBackedUp, SeverityWarning, scope,
		snapshot.Now.Add(-oldestWait),
		fmt.Sprintf("%s waiting to start", plural(len(waiting), "build", "builds")),
		sentence(
			fmt.Sprintf("the oldest has waited %s", duration(oldestWait)),
			medianClause(median, threshold),
			"builds run against a concurrency limit; until one finishes, the queue does not move",
		),
		EvidenceBuilds)}
}

func medianClause(median, threshold time.Duration) string {
	if median <= 0 {
		return fmt.Sprintf("no completed build to compare against, so the floor of %s applies",
			duration(threshold))
	}
	return fmt.Sprintf("a build here normally takes %s", duration(median))
}

// medianBuildDuration is the median of the builds that succeeded in the
// lookback. Successful ones only: a build that failed after four seconds
// because the Dockerfile was missing says nothing about how long building
// takes.
func medianBuildDuration(snapshot *Snapshot) time.Duration {
	durations := make([]time.Duration, 0, len(snapshot.Builds))
	for i := range snapshot.Builds {
		build := &snapshot.Builds[i]
		if build.Status.Phase != kitchenv1alpha1.BuildSucceeded ||
			build.Status.StartedAt == nil || build.Status.CompletedAt == nil {
			continue
		}
		if snapshot.Now.Sub(build.Status.CompletedAt.Time) > BuildLookback {
			continue
		}
		if span := build.Status.CompletedAt.Sub(build.Status.StartedAt.Time); span > 0 {
			durations = append(durations, span)
		}
	}
	if len(durations) == 0 {
		return 0
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	return durations[len(durations)/2]
}

// evaluateBuildPodPending reports a build whose pod the scheduler will not
// place.
//
// It is separate from workload.unschedulable because a build pod belongs to no
// environment and no Deployment: it is a Job's pod, it lives in the platform
// namespace, and it would otherwise be reported as an anonymous platform
// workload with a name nobody recognises.
func evaluateBuildPodPending(snapshot *Snapshot) []Finding {
	findings := make([]Finding, 0, 1)
	for i := range snapshot.Builds {
		build := &snapshot.Builds[i]
		if build.Status.Phase != kitchenv1alpha1.BuildRunning {
			continue
		}
		pod := buildPod(snapshot, build.Name)
		if pod == nil || pod.Status.Phase != corev1.PodPending {
			continue
		}
		condition := podCondition(pod, corev1.PodScheduled)
		if condition == nil || condition.Status != corev1.ConditionFalse {
			continue
		}
		if snapshot.Now.Sub(condition.LastTransitionTime.Time) < PendingGrace {
			continue
		}
		scope := Scope{
			Kind:    ScopeBuild,
			Project: build.Spec.ProjectRef.Name,
			Name:    build.Name,
		}
		findings = append(findings, fire(SignalBuildPodPending, SeverityWarning, scope,
			condition.LastTransitionTime.Time,
			"the build cannot be scheduled",
			sentence(
				fmt.Sprintf("pending for %s",
					duration(snapshot.Now.Sub(condition.LastTransitionTime.Time))),
				withReason(condition.Reason, condition.Message),
				"the build reports Running because its Job exists; nothing is executing",
			),
			buildEvidence(build.Name)))
	}
	return findings
}

// evaluateBuildStalled reports a build whose Job has not got as far as a pod.
//
// It is the companion of build.pod-pending and not the same signal: that one
// is a pod nothing will schedule, this one is a pod that was never created at
// all — refused at admission, refused by a quota, refused for a service
// account that is not there. The distinction matters to whoever is reading,
// because in this case `kubectl get pods` is empty and there is nothing to
// describe.
//
// The reconciler has already done the work of deciding, and of finding the
// warning event that says why; this reads the condition it left.
func evaluateBuildStalled(snapshot *Snapshot) []Finding {
	findings := make([]Finding, 0, 1)
	for i := range snapshot.Builds {
		build := &snapshot.Builds[i]
		if build.Status.Phase != kitchenv1alpha1.BuildRunning {
			continue
		}
		condition := meta.FindStatusCondition(build.Status.Conditions, buildStalledCondition)
		if condition == nil || condition.Status != metav1.ConditionTrue {
			continue
		}
		scope := Scope{
			Kind:    ScopeBuild,
			Project: build.Spec.ProjectRef.Name,
			Name:    build.Name,
		}
		findings = append(findings, fire(SignalBuildStalled, SeverityWarning, scope,
			condition.LastTransitionTime.Time,
			"the build job has no pod",
			sentence(
				fmt.Sprintf("stalled for %s",
					duration(snapshot.Now.Sub(condition.LastTransitionTime.Time))),
				condition.Message,
				"the build reports Running because its Job exists; nothing is executing",
			),
			buildEvidence(build.Name)))
	}
	return findings
}

// buildPod finds the pod a Build's Job created. The join is the Job
// controller's own `job-name` label rather than anything Kitchen writes: the
// pod is created by the Job controller, so the only labels on it beyond the
// template's are that controller's.
func buildPod(snapshot *Snapshot, build string) *corev1.Pod {
	for i := range snapshot.Pods {
		pod := &snapshot.Pods[i]
		if pod.Labels[labelJobName] == build {
			return pod
		}
	}
	return nil
}

// labelJobName is the Job controller's own label, which is how a build's pod
// is found. It is batch/v1's, not Kitchen's.
const labelJobName = "job-name"

// failureStreak counts the consecutive failures at the newest end of a
// project's builds, and dates the streak from its oldest member.
//
// A build that has not finished neither breaks the streak nor extends it: a
// queued build after three failures is a fourth attempt, not a recovery. The
// first success ends it, which is what makes the count mean "right now".
func failureStreak(builds []*kitchenv1alpha1.Build) (int, time.Time) {
	streak := 0
	var since time.Time
	for _, build := range builds {
		switch build.Status.Phase {
		case kitchenv1alpha1.BuildFailed:
			streak++
			since = build.CreationTimestamp.Time
		case kitchenv1alpha1.BuildSucceeded:
			return streak, since
		default:
			// Queued, Running, Cancelled: not an outcome either way.
		}
	}
	return streak, since
}

// evaluateBuildFailing reports a project whose builds keep failing, which is
// the difference between one bad commit and something wrong with the project's
// configuration — a missing secret, a base image that moved, a registry that
// stopped accepting the credentials.
func evaluateBuildFailing(snapshot *Snapshot) []Finding {
	byProject := map[string][]*kitchenv1alpha1.Build{}
	for i := range snapshot.Builds {
		build := &snapshot.Builds[i]
		if snapshot.Now.Sub(build.CreationTimestamp.Time) > BuildLookback {
			continue
		}
		project := build.Spec.ProjectRef.Name
		byProject[project] = append(byProject[project], build)
	}

	projects := make([]string, 0, len(byProject))
	for project := range byProject {
		projects = append(projects, project)
	}
	sort.Strings(projects)

	findings := make([]Finding, 0, 1)
	for _, project := range projects {
		builds := byProject[project]
		// Newest first, so that "consecutive" is counted from the present: a
		// project whose last three builds failed is broken now, one whose
		// first three did and has since recovered is not.
		sort.Slice(builds, func(i, j int) bool {
			return builds[j].CreationTimestamp.Before(&builds[i].CreationTimestamp)
		})
		streak, since := failureStreak(builds)
		if streak < BuildFailureStreak {
			continue
		}
		scope := Scope{Kind: ScopeProject, Project: project}
		findings = append(findings, fire(SignalBuildFailingRepeated, SeverityWarning, scope, since,
			fmt.Sprintf("%s in a row failed", plural(streak, "build", "builds")),
			sentence(
				fmt.Sprintf("%d consecutive failures in %s", streak, duration(BuildLookback)),
				"a run this long is usually the project's configuration rather than its commits — "+
					"a missing secret, a base image that moved, a registry that stopped accepting "+
					"the credentials",
			),
			projectEvidence(project)))
	}
	return findings
}
