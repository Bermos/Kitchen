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
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/activity"
	"github.com/Bermos/Kitchen/internal/clickhouse"
	"github.com/Bermos/Kitchen/internal/gitprovider"
)

// The staleness sweep (#656). The clock is the later of when a preview's
// current release became current and the newest build of its pull request;
// only previews are paused; `0s` is off; and the sweep only ever pauses.

var sweepNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

const (
	sweepProject = "sweepshop"
	// sweepPreview is the preview most cases are about.
	sweepPreview = "sweepshop-pr-1"
)

func sweepScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := kitchenv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func sweepKitchen(pauseAfter *metav1.Duration) *kitchenv1alpha1.Kitchen {
	return &kitchenv1alpha1.Kitchen{
		ObjectMeta: metav1.ObjectMeta{Name: KitchenSingletonName},
		Spec: kitchenv1alpha1.KitchenSpec{
			Previews: kitchenv1alpha1.PlatformPreviewsSpec{PauseAfter: pauseAfter},
		},
	}
}

// sweepEnv is an environment created `age` before the sweep runs, never moved.
func sweepEnv(name string, envType kitchenv1alpha1.EnvironmentType, pullRequest int32,
	age time.Duration) *kitchenv1alpha1.Environment {
	env := &kitchenv1alpha1.Environment{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: PlatformNamespace,
			CreationTimestamp: metav1.NewTime(sweepNow.Add(-age)),
		},
		Spec: kitchenv1alpha1.EnvironmentSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: sweepProject},
			Type:       envType,
			ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: name + "-rel"},
		},
	}
	if envType == kitchenv1alpha1.EnvironmentPreview {
		env.Spec.Preview = &kitchenv1alpha1.PreviewInfo{PullRequest: pullRequest, Branch: "feature"}
	}
	return env
}

func sweepBuild(name string, pullRequest int32, age time.Duration) *kitchenv1alpha1.Build {
	return &kitchenv1alpha1.Build{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: PlatformNamespace,
			CreationTimestamp: metav1.NewTime(sweepNow.Add(-age)),
		},
		Spec: kitchenv1alpha1.BuildSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: sweepProject},
			Git:        kitchenv1alpha1.GitRevision{SHA: "abc1234", Branch: "feature", PullRequest: &pullRequest},
		},
	}
}

func runSweep(t *testing.T, objects ...client.Object) (PreviewPauseReport, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().WithScheme(sweepScheme(t)).WithObjects(objects...).Build()
	sweeper := &PreviewPauseSweeper{Client: c, Now: func() time.Time { return sweepNow }}
	report, err := sweeper.SweepOnce(context.Background())
	if err != nil {
		t.Fatalf("SweepOnce: %v", err)
	}
	return report, c
}

func pauseOf(t *testing.T, c client.Client, name string) *kitchenv1alpha1.EnvironmentPause {
	t.Helper()
	env := &kitchenv1alpha1.Environment{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: PlatformNamespace}, env); err != nil {
		t.Fatal(err)
	}
	return env.Spec.Paused
}

const day = 24 * time.Hour

func TestTheSweepPausesAStalePreviewAndNothingElse(t *testing.T) {
	report, c := runSweep(t,
		// An absent setting is the documented seven days, not off: the
		// singleton on a long-lived installation was written before the
		// field existed.
		sweepKitchen(nil),
		sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 8*day),
		sweepEnv("sweepshop-pr-2", kitchenv1alpha1.EnvironmentPreview, 2, 2*day),
		sweepEnv("sweepshop-production", kitchenv1alpha1.EnvironmentProduction, 0, 300*day),
		sweepEnv("sweepshop-staging", kitchenv1alpha1.EnvironmentStage, 0, 300*day),
	)
	if !report.Running {
		t.Fatal("an absent pauseAfter must read as the default, not as off")
	}
	if strings.Join(report.Paused, ",") != sweepPreview {
		t.Fatalf("paused %v, want only the stale preview", report.Paused)
	}
	pause := pauseOf(t, c, sweepPreview)
	if pause == nil || pause.Reason != kitchenv1alpha1.PauseStale || pause.By != actorPreviewPauseSweep {
		t.Fatalf("the stale preview carries %+v", pause)
	}
	for _, name := range []string{"sweepshop-pr-2", "sweepshop-production", "sweepshop-staging"} {
		if pauseOf(t, c, name) != nil {
			t.Errorf("%s was paused", name)
		}
	}
}

// The newest build of the pull request resets the clock, even before it has
// deployed: a preview whose next commit is building is not stale.
func TestANewBuildOfThePullRequestResetsTheClock(t *testing.T) {
	report, _ := runSweep(t,
		sweepKitchen(nil),
		sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 30*day),
		sweepBuild("sweepshop-bld-new", 1, time.Hour),
		// Another pull request's build says nothing about this one.
		sweepBuild("sweepshop-bld-other", 2, time.Minute),
		sweepEnv("sweepshop-pr-3", kitchenv1alpha1.EnvironmentPreview, 3, 30*day),
	)
	if strings.Join(report.Paused, ",") != "sweepshop-pr-3" {
		t.Fatalf("paused %v, want only the preview with no recent build", report.Paused)
	}
}

// The clock runs from when the current release became current, not from the
// environment's creation.
func TestTheClockRunsFromTheLastDeploy(t *testing.T) {
	env := sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 60*day)
	env.Status.History = []kitchenv1alpha1.ReleaseHistoryEntry{{
		Release: "older", From: metav1.NewTime(sweepNow.Add(-60 * day)), To: metav1.NewTime(sweepNow.Add(-day)),
		Reason: kitchenv1alpha1.ReleaseMovePromoted,
	}}
	report, _ := runSweep(t, sweepKitchen(nil), env)
	if len(report.Paused) != 0 {
		t.Fatalf("a preview deployed to yesterday was paused: %v", report.Paused)
	}
}

func TestZeroTurnsAutoPauseOff(t *testing.T) {
	report, c := runSweep(t,
		sweepKitchen(&metav1.Duration{}),
		sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 300*day),
	)
	if report.Running || len(report.Paused) != 0 || pauseOf(t, c, sweepPreview) != nil {
		t.Fatalf("pauseAfter: 0s paused something: %+v", report)
	}
}

// A shorter period is honoured, and a preview already paused by somebody is
// not the sweep's to touch: it neither re-pauses it nor takes the pause off.
func TestTheSweepLeavesAPausedPreviewAlone(t *testing.T) {
	requested := sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 300*day)
	requested.Spec.Paused = PauseSpec(kitchenv1alpha1.PauseRequested, "anna@example.com", sweepNow.Add(-day))
	report, c := runSweep(t,
		sweepKitchen(&metav1.Duration{Duration: 2 * day}),
		requested,
		sweepEnv("sweepshop-pr-2", kitchenv1alpha1.EnvironmentPreview, 2, 3*day),
	)
	if strings.Join(report.Paused, ",") != "sweepshop-pr-2" {
		t.Fatalf("paused %v", report.Paused)
	}
	if pause := pauseOf(t, c, sweepPreview); pause == nil || pause.Reason != kitchenv1alpha1.PauseRequested {
		t.Fatalf("the requested pause was rewritten: %+v", pause)
	}
}

// The deployment status and the comment say the preview is paused, why, and
// how to bring it back — and the comment stops advertising a URL that answers
// nothing.
func TestAPausedPreviewSaysSoOnThePullRequest(t *testing.T) {
	env := sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 8*day)
	env.Spec.Paused = PauseSpec(kitchenv1alpha1.PauseStale, actorPreviewPauseSweep, sweepNow)
	env.Status.Phase = kitchenv1alpha1.EnvironmentPaused
	sentence := PauseSentence(env, 7*day)
	env.Status.Conditions = []metav1.Condition{{
		Type: condPaused, Status: metav1.ConditionTrue, Reason: ReasonPausedStale, Message: sentence,
	}}

	if state := deploymentStateFor(env.Status.Phase); state != gitprovider.DeploymentInactive {
		t.Fatalf("a paused preview reports %s, want inactive", state)
	}
	description := deploymentDescription(env, gitprovider.DeploymentInactive)
	if !strings.HasPrefix(description, "sweepshop-pr-1 is paused by the platform") ||
		!strings.Contains(description, "7 days") {
		t.Fatalf("the description does not say why: %q", description)
	}

	body := previewComment{
		Environment: env.Name,
		URL:         "https://sweepshop-pr-1.apps.example.com",
		Phase:       env.Status.Phase,
		Paused:      pausedMessage(env),
	}.body()
	for _, want := range []string{"| **Status** | Paused |", "**This preview is paused**",
		"A new commit on the pull request brings it back", "a developer of the project resuming it"} {
		if !strings.Contains(body, want) {
			t.Errorf("the comment does not say %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "https://sweepshop-pr-1.apps.example.com") {
		t.Errorf("the comment still advertises the URL of a paused preview:\n%s", body)
	}
}

func TestHumanDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		7 * day:          "7 days",
		day:              "1 day",
		36 * time.Hour:   "36 hours",
		time.Hour:        "1 hour",
		90 * time.Minute: "1h30m0s",
	} {
		if got := HumanDuration(d); got != want {
			t.Errorf("HumanDuration(%s) = %q, want %q", d, got, want)
		}
	}
}

// A new commit routed to a paused preview resumes it through the ordinary
// promotion path, and so does a rebuild of the very commit it was paused on —
// which resolves to the Release name it already holds when it froze the same
// content, and is what resuming a preview whose Release was pruned asks for.
func TestRoutingABuildResumesAPausedPreview(t *testing.T) {
	project := &kitchenv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: sweepProject, Namespace: PlatformNamespace},
	}
	for _, tc := range []struct {
		name    string
		release string
	}{
		{"a new commit", "sweepshop-pr-1-rel-new"},
		{"the same commit rebuilt", "sweepshop-pr-1-rel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 30*day)
			env.Spec.Paused = PauseSpec(kitchenv1alpha1.PauseStale, actorPreviewPauseSweep, sweepNow)
			c := fake.NewClientBuilder().WithScheme(sweepScheme(t)).
				WithObjects(env).WithStatusSubresource(env).Build()
			r := &BuildReconciler{Client: c}
			build := sweepBuild("sweepshop-bld-1", 1, time.Minute)

			if err := r.ensureEnvironment(context.Background(), PlatformNamespace, project, env.Name,
				kitchenv1alpha1.EnvironmentPreview, env.Spec.Preview, tc.release, build); err != nil {
				t.Fatal(err)
			}
			got := &kitchenv1alpha1.Environment{}
			if err := c.Get(context.Background(), client.ObjectKeyFromObject(env), got); err != nil {
				t.Fatal(err)
			}
			if got.Spec.Paused != nil {
				t.Fatalf("routing a build left the preview paused: %+v", got.Spec.Paused)
			}
			if got.Spec.ReleaseRef.Name != tc.release {
				t.Fatalf("the preview runs %s, want %s", got.Spec.ReleaseRef.Name, tc.release)
			}
		})
	}
}

// A paused preview moved to a Release of the commit it was already running —
// a rebuild into another image or today's settings (#660) — says so in the
// feed, rather than calling it a new commit.
func TestAResumeByRebuildSaysItWasARebuild(t *testing.T) {
	project := &kitchenv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: sweepProject, Namespace: PlatformNamespace},
	}
	for _, tc := range []struct {
		name, runningSHA, want string
	}{
		{"the same commit rebuilt", "abc1234", "rebuilt the commit it was running"},
		{"a new commit", "0ld0ld0", "deployed a new commit to it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 30*day)
			env.Spec.Paused = PauseSpec(kitchenv1alpha1.PauseStale, actorPreviewPauseSweep, sweepNow)
			running := sweepBuild("sweepshop-bld-0", 1, time.Hour)
			running.Spec.Git.SHA = tc.runningSHA
			release := &kitchenv1alpha1.Release{
				ObjectMeta: metav1.ObjectMeta{Name: env.Spec.ReleaseRef.Name, Namespace: PlatformNamespace},
				Spec: kitchenv1alpha1.ReleaseSpec{
					ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: sweepProject},
					BuildRef:   kitchenv1alpha1.LocalObjectReference{Name: running.Name},
				},
			}
			c := fake.NewClientBuilder().WithScheme(sweepScheme(t)).
				WithObjects(env, running, release).WithStatusSubresource(env).Build()
			announced := &recordedEvents{}
			r := &BuildReconciler{Client: c,
				Activity: &activity.Recorder{Client: c, Namespace: PlatformNamespace, Sink: announced}}
			build := sweepBuild("sweepshop-bld-1", 1, time.Minute)

			if err := r.ensureEnvironment(context.Background(), PlatformNamespace, project, env.Name,
				kitchenv1alpha1.EnvironmentPreview, env.Spec.Preview, env.Name+"-rel-b-12345678", build); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for len(announced.ofType(clickhouse.EventPreviewResumed)) == 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			events := announced.ofType(clickhouse.EventPreviewResumed)
			if len(events) != 1 || !strings.Contains(events[0].Message, tc.want) {
				t.Fatalf("want one preview.resumed entry saying %q, got %+v", tc.want, events)
			}
		})
	}
}

// The platform's own pause is in the project's feed like a person's — under
// `operator`, the feed's name for what a reconciler decided on its own — so a
// preview that went quiet is never a mystery.
func TestTheSweepsPauseIsInTheActivityFeed(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(sweepScheme(t)).WithObjects(
		sweepKitchen(nil),
		sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 8*day),
	).Build()
	announced := &recordedEvents{}
	sweeper := &PreviewPauseSweeper{
		Client:   c,
		Now:      func() time.Time { return sweepNow },
		Activity: &activity.Recorder{Client: c, Namespace: PlatformNamespace, Sink: announced},
	}
	if _, err := sweeper.SweepOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(announced.ofType(clickhouse.EventPreviewPaused)) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	events := announced.ofType(clickhouse.EventPreviewPaused)
	if len(events) != 1 {
		t.Fatalf("want one preview.paused entry, got %d", len(events))
	}
	if events[0].Environment != sweepPreview || events[0].Actor != activity.DefaultActor ||
		!strings.Contains(events[0].Message, "7 days") {
		t.Fatalf("the entry does not say what was paused, by whom and why: %+v", events[0])
	}
}

// resumeLikeTheAPI takes the pause off the way every writer does: the clock
// first, then the spec.
func resumeLikeTheAPI(t *testing.T, c client.Client, name string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	env := &kitchenv1alpha1.Environment{}
	if err := c.Get(ctx, types.NamespacedName{Name: name, Namespace: PlatformNamespace}, env); err != nil {
		t.Fatal(err)
	}
	if err := MarkResumed(ctx, c, env, at); err != nil {
		t.Fatal(err)
	}
	base := env.DeepCopy()
	env.Spec.Paused = nil
	if err := c.Patch(ctx, env, client.MergeFrom(base)); err != nil {
		t.Fatal(err)
	}
}

// A resumed preview is not paused again by the next sweep (#656 review). Its
// old release became current more than a week ago and no build has run since,
// so before status.resumedAt existed the very next pass paused it as stale.
// The same holds for a preview somebody paused by hand and resumed.
func TestAResumedPreviewSurvivesTheNextSweep(t *testing.T) {
	manual := sweepEnv("sweepshop-pr-2", kitchenv1alpha1.EnvironmentPreview, 2, 30*day)
	manual.Spec.Paused = PauseSpec(kitchenv1alpha1.PauseRequested, "anna@example.com", sweepNow.Add(-20*day))
	c := fake.NewClientBuilder().WithScheme(sweepScheme(t)).
		WithObjects(sweepKitchen(nil), sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 30*day),
			manual).
		WithStatusSubresource(&kitchenv1alpha1.Environment{}).Build()
	at := sweepNow
	sweeper := &PreviewPauseSweeper{Client: c, Now: func() time.Time { return at }}
	ctx := context.Background()

	report, err := sweeper.SweepOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(report.Paused, ",") != sweepPreview {
		t.Fatalf("the first sweep paused %v, want the stale preview", report.Paused)
	}

	resumeLikeTheAPI(t, c, sweepPreview, sweepNow.Add(time.Minute))
	resumeLikeTheAPI(t, c, "sweepshop-pr-2", sweepNow.Add(time.Minute))

	at = sweepNow.Add(10 * time.Minute)
	report, err = sweeper.SweepOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Paused) != 0 {
		t.Fatalf("the sweep after a resume paused %v again", report.Paused)
	}
	for _, name := range []string{sweepPreview, "sweepshop-pr-2"} {
		if pauseOf(t, c, name) != nil {
			t.Errorf("%s was paused again", name)
		}
	}

	// And it is a whole period, not a reprieve: a week after the resume, with
	// still nothing deployed, the sweep pauses it again.
	at = sweepNow.Add(time.Minute + 7*day)
	if report, err = sweeper.SweepOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(report.Paused, ",") != "sweepshop-pr-1,sweepshop-pr-2" {
		t.Fatalf("a week after the resume the sweep paused %v", report.Paused)
	}
}

// A pause taken off by a writer that did not restart the clock — by hand, on
// the object — is caught by the reconciler, which stamps resumedAt as it takes
// the Paused condition away. One the writer already stamped is kept.
func TestClearingThePausedConditionRestartsTheClock(t *testing.T) {
	pausedAt := metav1.NewTime(sweepNow.Add(-day))
	env := sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 30*day)
	env.Status.Conditions = []metav1.Condition{{
		Type: condPaused, Status: metav1.ConditionTrue, Reason: ReasonPausedStale, LastTransitionTime: pausedAt,
	}}
	clearPausedCondition(env, sweepNow)
	if env.Status.ResumedAt == nil || !env.Status.ResumedAt.Equal(&metav1.Time{Time: sweepNow}) {
		t.Fatalf("a hand-cleared pause did not restart the clock: %v", env.Status.ResumedAt)
	}
	if len(env.Status.Conditions) != 0 {
		t.Fatalf("the Paused condition is still there: %+v", env.Status.Conditions)
	}

	stamped := metav1.NewTime(sweepNow.Add(-time.Hour))
	env.Status.ResumedAt = &stamped
	env.Status.Conditions = []metav1.Condition{{
		Type: condPaused, Status: metav1.ConditionTrue, Reason: ReasonPausedStale, LastTransitionTime: pausedAt,
	}}
	clearPausedCondition(env, sweepNow)
	if !env.Status.ResumedAt.Equal(&stamped) {
		t.Fatalf("the writer's own resumedAt was overwritten: %v", env.Status.ResumedAt)
	}
}

// The prune re-reads past the cache before deleting a Release only paused
// previews named (#656 review): a resume that landed since the cached list
// keeps it, and a preview still paused there does not.
func TestThePruneKeepsAReleaseAPreviewWasJustResumedOn(t *testing.T) {
	const keep = 2
	releases := func() []client.Object {
		objects := []client.Object{&kitchenv1alpha1.Kitchen{
			ObjectMeta: metav1.ObjectMeta{Name: KitchenSingletonName},
			Spec:       kitchenv1alpha1.KitchenSpec{Builds: kitchenv1alpha1.BuildsSpec{ReleaseRetention: keep}},
		}}
		for n := 1; n <= 4; n++ {
			objects = append(objects, &kitchenv1alpha1.Release{
				ObjectMeta: metav1.ObjectMeta{
					Name: fmt.Sprintf("sweepshop-rel-%d", n), Namespace: PlatformNamespace,
					CreationTimestamp: metav1.NewTime(sweepNow.Add(time.Duration(n) * time.Hour)),
				},
				Spec: kitchenv1alpha1.ReleaseSpec{ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: sweepProject}},
			})
		}
		return objects
	}
	preview := func(paused bool) *kitchenv1alpha1.Environment {
		env := sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, day)
		env.Spec.ReleaseRef.Name = "sweepshop-rel-1"
		if paused {
			env.Spec.Paused = PauseSpec(kitchenv1alpha1.PauseStale, actorPreviewPauseSweep, sweepNow)
		}
		return env
	}

	for _, tc := range []struct {
		name          string
		pausedForReal bool
		kept          bool
	}{
		{"resumed since the cached list", false, true},
		{"still paused", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cached := fake.NewClientBuilder().WithScheme(sweepScheme(t)).
				WithObjects(append(releases(), preview(true))...).
				WithStatusSubresource(&kitchenv1alpha1.Release{}).Build()
			live := fake.NewClientBuilder().WithScheme(sweepScheme(t)).
				WithObjects(preview(tc.pausedForReal)).Build()
			r := &ReleaseReconciler{Client: cached, APIReader: live}
			if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{
				Name: "sweepshop-rel-4", Namespace: PlatformNamespace,
			}}); err != nil {
				t.Fatal(err)
			}
			err := cached.Get(context.Background(),
				types.NamespacedName{Name: "sweepshop-rel-1", Namespace: PlatformNamespace}, &kitchenv1alpha1.Release{})
			if kept := err == nil; kept != tc.kept {
				t.Fatalf("release kept = %v, want %v (%v)", kept, tc.kept, err)
			}
		})
	}
}

// The sweep decides from a list and writes afterwards, and a deploy can land
// in between: here a rollback through the API, between the sweep's list and
// its patch. The patch is locked to what the sweep read, so the preview it
// would have paused on a stale copy is left alone, and the next pass reads it
// again — where its clock has restarted (#656 review).
func TestTheSweepDoesNotPauseAPreviewThatChangedUnderIt(t *testing.T) {
	ctx := context.Background()
	rolledBack := false
	c := fake.NewClientBuilder().WithScheme(sweepScheme(t)).
		WithObjects(sweepKitchen(nil), sweepEnv(sweepPreview, kitchenv1alpha1.EnvironmentPreview, 1, 30*day)).
		WithStatusSubresource(&kitchenv1alpha1.Environment{}).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if err := c.List(ctx, list, opts...); err != nil {
					return err
				}
				if _, ok := list.(*kitchenv1alpha1.EnvironmentList); !ok || rolledBack {
					return nil
				}
				// The rollback lands after the sweep has its copy.
				rolledBack = true
				env := &kitchenv1alpha1.Environment{}
				if err := c.Get(ctx, types.NamespacedName{Name: sweepPreview, Namespace: PlatformNamespace},
					env); err != nil {
					return err
				}
				env.Spec.ReleaseRef.Name = "sweepshop-rel-older"
				return c.Update(ctx, env)
			},
		}).Build()
	sweeper := &PreviewPauseSweeper{Client: c, Now: func() time.Time { return sweepNow }}

	report, err := sweeper.SweepOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rolledBack {
		t.Fatal("the rollback never landed between the list and the patch")
	}
	if len(report.Paused) != 0 || pauseOf(t, c, sweepPreview) != nil {
		t.Fatalf("the sweep paused a preview that changed under it: %v", report.Paused)
	}
}
