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

package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

// `kitchen pause` and `kitchen resume` (#656). Thin on purpose: the platform
// decides what pausing and resuming do, so what is pinned here is the route,
// the preview it names, the refusal of anything that is not a preview, and
// that a resume's two outcomes arrive as the platform said them.

const testPreview = "shop-pr-42"

func pauseFixtures(h *harness) {
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.environments = []environment{
		{Name: testPreview, Project: testProject, Type: "preview", Release: "shop-rel-42", Phase: "Live"},
		{Name: "shop-production", Project: testProject, Type: "production", Release: "shop-rel-41", Phase: "Live"},
	}
	h.platform.paused = &paused{Environment: testPreview, Project: testProject, Paused: true,
		Release: "shop-rel-42", Message: "shop-pr-42 is pausing"}
}

func TestPauseAsksThePlatformToPauseThePreview(t *testing.T) {
	h := newHarness(t)
	pauseFixtures(h)

	if code := h.run("pause", "--environment", testPreview, "--yes", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	if asked := h.platform.sent("POST", "/environments/"+testPreview+"/pause"); len(asked) != 1 {
		t.Fatalf("unexpected calls: %+v", h.platform.requests)
	}
	answer := paused{}
	if err := json.Unmarshal(h.stdout.Bytes(), &answer); err != nil || !answer.Paused {
		t.Fatalf("--json did not put the platform's answer on stdout: %q", h.stdout.String())
	}
}

// Only a preview can be paused, and the CLI says so before it writes rather
// than sending a request the API will refuse.
func TestPauseRefusesAnythingButAPreview(t *testing.T) {
	h := newHarness(t)
	pauseFixtures(h)

	if code := h.run("pause", "--environment", "shop-production", "--yes", "--json"); code != exitUsage {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	if asked := h.platform.sent("POST", "/environments/shop-production/pause"); len(asked) != 0 {
		t.Fatalf("it wrote anyway: %+v", asked)
	}
}

// There is no default preview: naming none is a usage error that says which
// flag answers it, and nothing is written.
func TestPauseAndResumeNeedAPreviewNamed(t *testing.T) {
	for _, verb := range []string{"pause", "resume"} {
		h := newHarness(t)
		pauseFixtures(h)
		if code := h.run(verb); code != exitUsage {
			t.Fatalf("%s: exit %d, stderr: %s", verb, code, h.stderr.String())
		}
		if !strings.Contains(h.stderr.String(), "--environment") {
			t.Fatalf("%s: the failure does not name the flag: %q", verb, h.stderr.String())
		}
		if len(h.platform.requests) != 0 {
			t.Fatalf("%s: it called the platform with no preview named: %+v", verb, h.platform.requests)
		}
	}
}

// Nothing blocks on a prompt: pausing with nobody to ask names --yes.
func TestPauseWithNobodyToAskNamesTheFlag(t *testing.T) {
	h := newHarness(t)
	pauseFixtures(h)

	if code := h.run("pause", "--environment", testPreview); code != exitUsage {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "--yes") {
		t.Fatalf("the failure does not name the flag: %q", h.stderr.String())
	}
}

// A resume says which of its two outcomes happened, and a rebuild names the
// build that brings the preview back.
func TestResumeSaysWhetherItRebuilt(t *testing.T) {
	h := newHarness(t)
	pauseFixtures(h)
	h.platform.paused = &paused{Environment: testPreview, Project: testProject, Paused: true,
		Outcome: resumeRebuild, Build: "shop-bld-abc123-x1y2z", Message: "rebuilding"}

	if code := h.run("resume", "--environment", testPreview); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	if asked := h.platform.sent("POST", "/environments/"+testPreview+"/resume"); len(asked) != 1 {
		t.Fatalf("unexpected calls: %+v", h.platform.requests)
	}
	if !strings.Contains(h.stdout.String(), "shop-bld-abc123-x1y2z") {
		t.Fatalf("the answer does not name the build: %q", h.stdout.String())
	}
}

// A preview that is not paused is a 409, and a 409 is the conflict exit code.
func TestResumeOfARunningPreviewExitsConflict(t *testing.T) {
	h := newHarness(t)
	pauseFixtures(h)
	h.platform.paused = nil

	if code := h.run("resume", "--environment", testPreview, "--json"); code != exitConflict {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
}
