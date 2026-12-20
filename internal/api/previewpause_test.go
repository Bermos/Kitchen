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
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/controller"
)

// Pausing a preview and bringing it back (#656). What is held up here is the
// contract the issue states: only a preview can be paused; a pause is the
// caller's and says so; and a resume answers which of its two outcomes
// happened — a scale-up while the release exists, a build of the pull
// request's head once retention has taken it.

const (
	testPreview         = "shop-pr-7"
	testPreviewCommit   = "fedcba9876543210"
	testPreviewBuild    = "shop-bld-fedcba987654"
	testPreviewRelease  = "shop-rel-pr-7"
	testPreviewPRNumber = int32(7)
)

func pausePath(name string) string { return "/api/v1/environments/" + name + "/pause" }

// resumePath is the one route under test that is only ever asked of the
// preview, since nothing else can be paused to begin with.
const resumePath = "/api/v1/environments/" + testPreview + "/resume"

// withPreview is the fixtures plus a running preview of pull request #7, its
// release, and the build that made it.
func withPreview(paused bool, releaseExists bool) []runtime.Object {
	pullRequest := testPreviewPRNumber
	objects := append(fixtures(),
		&kitchenv1alpha1.Build{
			ObjectMeta: metav1.ObjectMeta{
				Name: testPreviewBuild, Namespace: testNamespace,
				CreationTimestamp: metav1.NewTime(time.Now().Add(-10 * 24 * time.Hour)),
			},
			Spec: kitchenv1alpha1.BuildSpec{
				ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: "shop"},
				Git: kitchenv1alpha1.GitRevision{
					SHA: testPreviewCommit, Branch: "feat/pause", PullRequest: &pullRequest,
				},
			},
			Status: kitchenv1alpha1.BuildStatus{Phase: kitchenv1alpha1.BuildSucceeded},
		},
	)
	if releaseExists {
		objects = append(objects, &kitchenv1alpha1.Release{
			ObjectMeta: metav1.ObjectMeta{Name: testPreviewRelease, Namespace: testNamespace},
			Spec: kitchenv1alpha1.ReleaseSpec{
				ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: "shop"},
				BuildRef:   kitchenv1alpha1.LocalObjectReference{Name: testPreviewBuild},
				Image:      "registry.example.com/shop@sha256:7777",
			},
		})
	}
	env := &kitchenv1alpha1.Environment{
		ObjectMeta: metav1.ObjectMeta{Name: testPreview, Namespace: testNamespace},
		Spec: kitchenv1alpha1.EnvironmentSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: "shop"},
			Type:       kitchenv1alpha1.EnvironmentPreview,
			Preview:    &kitchenv1alpha1.PreviewInfo{PullRequest: testPreviewPRNumber, Branch: "feat/pause"},
			ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: testPreviewRelease},
		},
		Status: kitchenv1alpha1.EnvironmentStatus{Phase: kitchenv1alpha1.EnvironmentLive},
	}
	if paused {
		env.Spec.Paused = controller.PauseSpec(kitchenv1alpha1.PauseStale, "previewpause", time.Now())
		env.Status.Phase = kitchenv1alpha1.EnvironmentPaused
	}
	return append(objects, env)
}

func readPreview(t *testing.T, h *harness) *kitchenv1alpha1.Environment {
	t.Helper()
	env := &kitchenv1alpha1.Environment{}
	if err := h.server.get(context.Background(), testPreview, env); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestPausingAPreviewIsTheCallersRequest(t *testing.T) {
	h := newHarness(t, nil, withPreview(false, true)...)

	recorder := h.do(t, http.MethodPost, pausePath(testPreview), "")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("want 202, got %d: %s", recorder.Code, recorder.Body.String())
	}
	if answer := decode[pauseAnswer](t, recorder); !answer.Paused || answer.Environment != testPreview {
		t.Fatalf("the answer does not say the preview is pausing: %+v", answer)
	}
	pause := readPreview(t, h).Spec.Paused
	if pause == nil || pause.Reason != kitchenv1alpha1.PauseRequested || pause.By != testCaller {
		t.Fatalf("the pause does not name the caller: %+v", pause)
	}

	// The environment read carries it, so the dashboard and the CLI can say
	// who paused it and why.
	view := decode[environmentView](t, h.do(t, http.MethodGet, "/api/v1/environments/"+testPreview, ""))
	if view.Paused == nil || view.Paused.Reason != "Requested" || view.Paused.By != testCaller {
		t.Fatalf("the environment view does not carry the pause: %+v", view.Paused)
	}

	// A second pause is a conflict, not a second record of the same thing.
	if again := h.do(t, http.MethodPost, pausePath(testPreview), ""); again.Code != http.StatusConflict {
		t.Fatalf("want 409 for a paused preview, got %d: %s", again.Code, again.Body.String())
	}
}

// Production and the stages of a pipeline are never paused, by a person any
// more than by the sweep.
func TestOnlyAPreviewCanBePaused(t *testing.T) {
	h := newHarness(t, nil, withPreview(false, true)...)

	recorder := h.do(t, http.MethodPost, pausePath(testEnvironment), "")
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d: %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "only a preview can be paused") {
		t.Fatalf("the refusal does not say why: %s", recorder.Body.String())
	}
	env := &kitchenv1alpha1.Environment{}
	if err := h.server.get(context.Background(), testEnvironment, env); err != nil {
		t.Fatal(err)
	}
	if env.Spec.Paused != nil {
		t.Fatal("production was paused")
	}
}

func TestResumingWhileTheReleaseExistsIsAScaleUp(t *testing.T) {
	h := newHarness(t, nil, withPreview(true, true)...)

	recorder := h.do(t, http.MethodPost, resumePath, "")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("want 202, got %d: %s", recorder.Code, recorder.Body.String())
	}
	answer := decode[pauseAnswer](t, recorder)
	if answer.Outcome != resumeScaleUp || answer.Paused || answer.Build != "" {
		t.Fatalf("the answer does not say it scaled up: %+v", answer)
	}
	if readPreview(t, h).Spec.Paused != nil {
		t.Fatal("the pause is still on")
	}
	if again := h.do(t, http.MethodPost, resumePath, ""); again.Code != http.StatusConflict {
		t.Fatalf("want 409 for a running preview, got %d: %s", again.Code, again.Body.String())
	}
}

// Retention took the paused preview's release, so resuming builds the pull
// request's head. The pause stays on: it comes off when the build's release
// is routed to the preview, through the path a push takes.
func TestResumingAfterTheReleaseWasPrunedRebuildsThePullRequest(t *testing.T) {
	h := newHarness(t, nil, withPreview(true, false)...)

	recorder := h.do(t, http.MethodPost, resumePath, "")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("want 202, got %d: %s", recorder.Code, recorder.Body.String())
	}
	answer := decode[pauseAnswer](t, recorder)
	if answer.Outcome != resumeRebuild || answer.Build == "" || !answer.Paused {
		t.Fatalf("the answer does not say it rebuilt: %+v", answer)
	}
	if !strings.Contains(answer.Message, "pruned") {
		t.Fatalf("the answer does not say why it rebuilt: %q", answer.Message)
	}

	build := &kitchenv1alpha1.Build{}
	if err := h.server.Client.Get(context.Background(),
		types.NamespacedName{Namespace: testNamespace, Name: answer.Build}, build); err != nil {
		t.Fatalf("the build the answer names does not exist: %v", err)
	}
	if build.Spec.Git.SHA != testPreviewCommit {
		t.Fatalf("it built %s, not the pull request's head %s", build.Spec.Git.SHA, testPreviewCommit)
	}
	if number := build.PullRequestNumber(); number == nil || *number != testPreviewPRNumber {
		t.Fatalf("the build does not route to the preview: pull request %v", number)
	}
	if build.Annotations["kitchen.bermos.dev/requested-by"] != testCaller {
		t.Fatalf("a person's rebuild must carry the person, or it may be skipped as unchanged: %v",
			build.Annotations)
	}
	if readPreview(t, h).Spec.Paused == nil {
		t.Fatal("the pause came off before the build's release was routed")
	}

	// Asked again while that build is still under way, the answer is the same
	// build rather than a second one.
	again := decode[pauseAnswer](t, h.do(t, http.MethodPost, resumePath, ""))
	if again.Build != answer.Build {
		t.Fatalf("a second resume started another build: %s after %s", again.Build, answer.Build)
	}
	builds := &kitchenv1alpha1.BuildList{}
	if err := h.server.Client.List(context.Background(), builds, client.InNamespace(testNamespace)); err != nil {
		t.Fatal(err)
	}
	made := 0
	for i := range builds.Items {
		if builds.Items[i].Spec.Git.SHA == testPreviewCommit {
			made++
		}
	}
	if made != 2 {
		t.Fatalf("want the original build and one rebuild, found %d", made)
	}
}

// pauseAfter is read and written as a duration, absent reads as the
// documented seven days, and `0s` is a setting.
func TestThePreviewPausePeriodIsReadAndWritten(t *testing.T) {
	h := newHarness(t, nil)

	if body := decode[settingsView](t, h.do(t, http.MethodGet, settingsPath, "")); body.PreviewsPauseAfter != "168h" {
		t.Fatalf("an absent period should read as the default, got %q", body.PreviewsPauseAfter)
	}
	recorder := h.do(t, http.MethodPatch, settingsPath, `{"previewsPauseAfter": "96h"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	if body := decode[settingsView](t, recorder); body.PreviewsPauseAfter != "96h" {
		t.Fatalf("the answer does not carry the period: %+v", body)
	}
	if recorder := h.do(t, http.MethodPatch, settingsPath, `{"previewsPauseAfter": "0s"}`); recorder.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := h.server.Client.Get(context.Background(),
		types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
		t.Fatal(err)
	}
	if kitchen.Spec.Previews.PauseAfter == nil || kitchen.Spec.Previews.EffectivePauseAfter() != 0 {
		t.Fatalf("0s was not written as off: %+v", kitchen.Spec.Previews.PauseAfter)
	}

	for name, body := range map[string]string{
		"not a duration":    `{"previewsPauseAfter": "a week"}`,
		"negative":          `{"previewsPauseAfter": "-1h"}`,
		"below the minimum": `{"previewsPauseAfter": "5m"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if recorder := h.do(t, http.MethodPatch, settingsPath, body); recorder.Code != http.StatusBadRequest {
				t.Fatalf("want 400, got %d: %s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

// The review's blocker, end to end over the API's own client: a preview the
// sweep paused and somebody resumed is not paused again by the sweep after.
// Its release became current long ago and its pull request's only build is
// ten days old, so the clock that restarts it is the resume's.
func TestAResumeThroughTheAPIIsNotUndoneByTheNextSweep(t *testing.T) {
	h := newHarness(t, nil, withPreview(true, true)...)
	if recorder := h.do(t, http.MethodPost, resumePath, ""); recorder.Code != http.StatusAccepted {
		t.Fatalf("want 202, got %d: %s", recorder.Code, recorder.Body.String())
	}
	env := readPreview(t, h)
	if env.Status.ResumedAt == nil {
		t.Fatal("a resume did not restart the preview's clock")
	}

	sweeper := &controller.PreviewPauseSweeper{
		Client: h.server.Client,
		Now:    func() time.Time { return time.Now().Add(10 * time.Minute) },
	}
	report, err := sweeper.SweepOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Paused) != 0 || readPreview(t, h).Spec.Paused != nil {
		t.Fatalf("the next sweep paused the resumed preview again: %v", report.Paused)
	}
}

// Asking for a release to run on a paused preview is asking for it to run:
// a redeploy and a move both take the pause off, restart the clock, and say
// so, rather than answering "deploying" over a preview that stays at zero.
func TestARedeployOrAMoveResumesAPausedPreview(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
		code   int
	}{
		{"redeploy", http.MethodPost, "/api/v1/environments/" + testPreview + "/redeploy", "", http.StatusAccepted},
		{"move", http.MethodPatch, "/api/v1/environments/" + testPreview, `{"release": "` + testRelease + `"}`,
			http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil, withPreview(true, true)...)
			withCorrectedSetting(t, h)

			recorder := h.do(t, tc.method, tc.path, tc.body)
			if recorder.Code != tc.code {
				t.Fatalf("want %d, got %d: %s", tc.code, recorder.Code, recorder.Body.String())
			}
			env := readPreview(t, h)
			if env.Spec.Paused != nil {
				t.Fatalf("the %s left the preview paused: %+v", tc.name, env.Spec.Paused)
			}
			if env.Status.ResumedAt == nil {
				t.Fatalf("the %s did not restart the preview's clock", tc.name)
			}
			if env.Spec.ReleaseRef.Name == testPreviewRelease {
				t.Fatalf("the %s did not move the preview", tc.name)
			}
			if tc.name == "redeploy" {
				if message := decode[redeployView](t, recorder).Message; !strings.Contains(message, "resumes it") {
					t.Fatalf("the answer does not say the preview was resumed: %q", message)
				}
			}
		})
	}
}

// A resume that raced a prune leaves a running preview naming a release that
// is gone. It is resumable all the same — by the rebuild — and the single
// read says so, which is what the dashboard offers Resume on.
func TestAPreviewWhoseReleaseIsGoneIsResumableUnpaused(t *testing.T) {
	h := newHarness(t, nil, withPreview(false, false)...)

	view := decode[environmentView](t, h.do(t, http.MethodGet, "/api/v1/environments/"+testPreview, ""))
	if !view.ReleaseMissing {
		t.Fatal("the read does not say the preview's release is gone")
	}
	recorder := h.do(t, http.MethodPost, resumePath, "")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("want 202, got %d: %s", recorder.Code, recorder.Body.String())
	}
	answer := decode[pauseAnswer](t, recorder)
	if answer.Outcome != resumeRebuild || answer.Build == "" || answer.Paused {
		t.Fatalf("the answer is not an unpaused rebuild: %+v", answer)
	}

	// And a running preview whose release exists is still not resumable.
	running := newHarness(t, nil, withPreview(false, true)...)
	if again := running.do(t, http.MethodPost, resumePath, ""); again.Code != http.StatusConflict {
		t.Fatalf("want 409 for a running preview, got %d: %s", again.Code, again.Body.String())
	}
	if view := decode[environmentView](t, running.do(t, http.MethodGet, "/api/v1/environments/"+testPreview,
		"")); view.ReleaseMissing {
		t.Fatal("a preview whose release exists reads as missing it")
	}
}

// A paused preview with requirements — inherited from the platform's preview
// policy environment — takes a redeploy as a Promotion. The pause stays until
// that Promotion applies (the promotion controller's spec covers that half),
// and the answer says so rather than claiming a deploy.
func TestARedeployOfAGatedPausedPreviewSaysThePromotionResumesIt(t *testing.T) {
	objects := withPreview(true, true)
	for _, object := range objects {
		if env, ok := object.(*kitchenv1alpha1.Environment); ok && env.Name == testPreview {
			env.Spec.Requirements = &kitchenv1alpha1.EnvironmentRequirements{BundleDigest: "sha256:abc"}
		}
	}
	h := newHarness(t, nil, objects...)
	withCorrectedSetting(t, h)

	recorder := h.do(t, http.MethodPost, "/api/v1/environments/"+testPreview+"/redeploy", "")
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("want 202, got %d: %s", recorder.Code, recorder.Body.String())
	}
	view := decode[redeployView](t, recorder)
	if view.Promotion == "" || !strings.Contains(view.Message, "resumes it when it applies") {
		t.Fatalf("the answer does not say the promotion resumes the preview: %+v", view)
	}
	if readPreview(t, h).Spec.Paused == nil {
		t.Fatal("the pause came off before the promotion applied")
	}
}
