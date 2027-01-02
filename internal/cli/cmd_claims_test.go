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

const (
	testClaim = "shop-db"
	testStage = "shop-staging"
)

func claimFixtures(h *harness) {
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.claims = []claim{{Name: testClaim, Project: testProject, Type: "postgres", Phase: "Bound",
		Stages: []claimStage{
			{Environment: testStage, Reads: "production"},
			{Environment: "shop-qa", Reads: "own", HasOwn: true},
		}}}
}

func TestClaimsSayWhatEachStageReads(t *testing.T) {
	h := newHarness(t)
	claimFixtures(h)

	if code := h.run("claims"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	for _, want := range []string{testStage + ": production's until its own is ready", "shop-qa: its own"} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Errorf("the list does not say %q:\n%s", want, h.stdout.String())
		}
	}
}

func TestSharingAndUnsharingSayWhichWay(t *testing.T) {
	for verb, shared := range map[string]bool{"share": true, "unshare": false} {
		h := newHarness(t)
		claimFixtures(h)
		if code := h.run("claims", verb, testClaim, "-e", testStage, "--yes", "--json"); code != exitOK {
			t.Fatalf("%s: exit %d, stderr: %s", verb, code, h.stderr.String())
		}
		asked := h.platform.sent("PUT", "/claims/"+testClaim+"/stages/"+testStage)
		if len(asked) != 1 {
			t.Fatalf("%s: unexpected calls: %+v", verb, h.platform.requests)
		}
		body := map[string]bool{}
		if err := json.Unmarshal([]byte(asked[0].Body), &body); err != nil || body["shared"] != shared {
			t.Errorf("%s sent %q", verb, asked[0].Body)
		}
	}
}

func TestDeletingAStagesResource(t *testing.T) {
	h := newHarness(t)
	claimFixtures(h)
	if code := h.run("claims", "delete-stage", testClaim, "-e", testStage, "--yes", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	if asked := h.platform.sent("DELETE", "/claims/"+testClaim+"/stages/"+testStage); len(asked) != 1 {
		t.Fatalf("unexpected calls: %+v", h.platform.requests)
	}
}

// Each of the three changes what a running stage reads or destroys data, so
// each asks, and with nobody to ask names the flag and writes nothing.
func TestClaimWritesAskFirstAndNeedAStage(t *testing.T) {
	for _, verb := range []string{"share", "unshare", "delete-stage"} {
		for flag, args := range map[string][]string{
			"--yes":         {"claims", verb, testClaim, "-e", testStage},
			"--environment": {"claims", verb, testClaim, "--yes"},
		} {
			h := newHarness(t)
			claimFixtures(h)
			if code := h.run(args...); code != exitUsage {
				t.Fatalf("%v: exit %d, stderr: %s", args, code, h.stderr.String())
			}
			if !strings.Contains(h.stderr.String(), flag) {
				t.Errorf("%v: the failure does not name %s: %q", args, flag, h.stderr.String())
			}
			if len(h.platform.requests) != 0 {
				t.Errorf("%v: it called the platform: %+v", args, h.platform.requests)
			}
		}
	}
}
