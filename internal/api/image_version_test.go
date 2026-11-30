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

	"sigs.k8s.io/controller-runtime/pkg/client"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
)

// Changing which version of a vendored image a project runs.
//
// The digest poll follows a tag, and a tag like `2026.4.4` never moves — so a
// project created on one version stayed on it for good, security releases
// included, because the settings route refused `image` outright. These pin
// the route that upgrades one.

const (
	vendoredProjectPath = "/api/v1/projects/" + otherProject
	// vendoredTag is the tag vendoredBody creates the project following.
	vendoredTag = "stable"
)

func vendoredProjectNow(t *testing.T, h *harness) *kitchenv1alpha1.Project {
	t.Helper()
	project := &kitchenv1alpha1.Project{}
	if err := h.server.Client.Get(context.Background(),
		client.ObjectKey{Namespace: h.server.Namespace, Name: otherProject}, project); err != nil {
		t.Fatal(err)
	}
	return project
}

// acquisitionsFor counts the acquisitions a project has, which is how a test
// tells "the change was taken at once" from "nothing was asked for".
func acquisitionsFor(t *testing.T, h *harness) []kitchenv1alpha1.Build {
	t.Helper()
	list := &kitchenv1alpha1.BuildList{}
	if err := h.server.Client.List(context.Background(), list); err != nil {
		t.Fatal(err)
	}
	var found []kitchenv1alpha1.Build
	for _, build := range list.Items {
		if build.Spec.ProjectRef.Name == otherProject && !build.FromRepository() {
			found = append(found, build)
		}
	}
	return found
}

func TestChangingAVendoredImageTagUpgradesIt(t *testing.T) {
	h := vendoredHarness(t)

	recorder := h.do(t, http.MethodPatch, vendoredProjectPath, `{"image":{"tag":"2026.11.3"}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	view := decode[projectView](t, recorder)
	if view.Image == nil || view.Image.Reference != "ghcr.io/acme/thing:2026.11.3" {
		t.Fatalf("the answer does not show the new version: %+v", view.Image)
	}

	image := vendoredProjectNow(t, h).Spec.Source.ImageSource()
	if image.Repository != "ghcr.io/acme/thing" || image.Tag != "2026.11.3" || image.Digest != "" {
		t.Fatalf("want the repository kept and the tag replaced, got %+v", image)
	}

	// Taken now, not at the poll's next look.
	builds := acquisitionsFor(t, h)
	if len(builds) != 1 {
		t.Fatalf("want one acquisition started by the change, got %d", len(builds))
	}
	acquire := builds[0].Spec.Acquire
	if acquire.Reference != "ghcr.io/acme/thing:2026.11.3" || acquire.Digest != "" {
		t.Fatalf("the acquisition does not follow the new tag: %+v", acquire)
	}
	if acquire.Trigger != kitchenv1alpha1.AcquisitionRequested {
		t.Fatalf("want the trigger to say somebody asked, got %q", acquire.Trigger)
	}
}

func TestPinningAVendoredImageToADigest(t *testing.T) {
	h := vendoredHarness(t)
	const digest = "sha256:" +
		"2222222222222222222222222222222222222222222222222222222222222222"

	recorder := h.do(t, http.MethodPatch, vendoredProjectPath, `{"image":{"digest":"`+digest+`"}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	image := vendoredProjectNow(t, h).Spec.Source.ImageSource()
	if image.Tag != "" || image.Digest != digest {
		t.Fatalf("the version is replaced as a pair, so the tag goes with it: %+v", image)
	}
	builds := acquisitionsFor(t, h)
	if len(builds) != 1 || builds[0].Spec.Acquire.Reference != "ghcr.io/acme/thing@"+digest {
		t.Fatalf("want one acquisition of the pinned digest, got %+v", builds)
	}
}

func TestTheSameVersionAcquiresNothing(t *testing.T) {
	h := vendoredHarness(t)

	// The dashboard sends the version back with every save of the pane, so
	// sending what the project already runs must not be read as an upgrade.
	recorder := h.do(t, http.MethodPatch, vendoredProjectPath, `{"image":{"tag":"`+vendoredTag+`"}}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	if builds := acquisitionsFor(t, h); len(builds) != 0 {
		t.Fatalf("nothing moved, so nothing should be acquired, got %d", len(builds))
	}
}

func TestAVendoredImageVersionIsValidated(t *testing.T) {
	for name, body := range map[string]string{
		"no version":    `{"image":{}}`,
		"a bad tag":     `{"image":{"tag":"not a tag"}}`,
		"a bad digest":  `{"image":{"digest":"sha256:abc"}}`,
		"tag in repo":   `{"image":{"repository":"ghcr.io/acme/thing:1.0","tag":"1.0"}}`,
		"empty repo":    `{"image":{"repository":"","tag":"1.0"}}`,
		"unknown field": `{"image":{"tag":"1.0","connection":"elsewhere"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			h := vendoredHarness(t)
			recorder := h.do(t, http.MethodPatch, vendoredProjectPath, body)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("want 400, got %d: %s", recorder.Code, recorder.Body.String())
			}
			if image := vendoredProjectNow(t, h).Spec.Source.ImageSource(); image.Tag != vendoredTag {
				t.Fatalf("a refused change must leave the image alone, got %+v", image)
			}
			if builds := acquisitionsFor(t, h); len(builds) != 0 {
				t.Fatalf("a refused change must acquire nothing, got %d", len(builds))
			}
		})
	}
}

func TestARepositoryProjectHasNoImageToChange(t *testing.T) {
	h := newHarness(t, nil, fixtures()...)

	recorder := h.do(t, http.MethodPatch, "/api/v1/projects/shop", `{"image":{"tag":"1.0"}}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d: %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "processes") {
		t.Fatalf("the refusal should say where a workload's own image goes: %s", recorder.Body.String())
	}
}
