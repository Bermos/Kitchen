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
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// An installation written before `spec.previews.pauseAfter` existed carries no
// value at all, and the CRD default does not reach a field nobody wrote. It
// must pause at the documented seven days rather than read as off (#656).
func TestPauseAfterAbsentIsTheDefaultNotOff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after *metav1.Duration
		want  time.Duration
	}{
		{"absent", nil, DefaultPreviewPauseAfter},
		{"zero is off", &metav1.Duration{}, 0},
		{"negative is off", &metav1.Duration{Duration: -time.Hour}, 0},
		{"below the floor", &metav1.Duration{Duration: time.Minute}, MinimumPreviewPauseAfter},
		{"a setting", &metav1.Duration{Duration: 72 * time.Hour}, 72 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PlatformPreviewsSpec{PauseAfter: tc.after}.EffectivePauseAfter()
			if got != tc.want {
				t.Fatalf("EffectivePauseAfter() = %s, want %s", got, tc.want)
			}
		})
	}
	if DefaultPreviewPauseAfter != 168*time.Hour {
		t.Fatalf("the default is documented as 168h, and is %s", DefaultPreviewPauseAfter)
	}
}

// Only a preview is ever paused, and a reader asks the type as well as the
// field: production carrying a pause written past the CRD's rule is not paused.
func TestOnlyAPreviewIsPaused(t *testing.T) {
	pause := &EnvironmentPause{Reason: PauseRequested}
	for _, tc := range []struct {
		envType EnvironmentType
		pause   *EnvironmentPause
		want    bool
	}{
		{EnvironmentPreview, pause, true},
		{EnvironmentPreview, nil, false},
		{EnvironmentProduction, pause, false},
		{EnvironmentStage, pause, false},
	} {
		env := &Environment{Spec: EnvironmentSpec{Type: tc.envType, Paused: tc.pause}}
		if got := env.IsPaused(); got != tc.want {
			t.Errorf("%s paused=%v: IsPaused() = %v, want %v", tc.envType, tc.pause != nil, got, tc.want)
		}
		if got := env.Parked(); got != tc.want {
			t.Errorf("%s paused=%v: Parked() = %v, want %v", tc.envType, tc.pause != nil, got, tc.want)
		}
	}
	idle := &Environment{Status: EnvironmentStatus{Idle: true}}
	if !idle.Parked() {
		t.Fatal("an environment idling at zero is parked")
	}
}

// The staleness clock starts where the current Release became current: the end
// of the newest history entry, or the environment's creation.
func TestCurrentSince(t *testing.T) {
	created := metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	moved := metav1.NewTime(time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC))
	env := &Environment{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: created}}
	if !env.CurrentSince().Equal(created.Time) {
		t.Fatalf("with no history the clock starts at creation, got %s", env.CurrentSince())
	}
	env.Status.History = []ReleaseHistoryEntry{{Release: "r1", From: created, To: moved}}
	if !env.CurrentSince().Equal(moved.Time) {
		t.Fatalf("the clock starts where the last move ended, got %s", env.CurrentSince())
	}
}
