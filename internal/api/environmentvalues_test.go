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
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/controller"
)

const (
	stagingEnv     = "shop-staging"
	stagingLiteral = "postgres://staging-only"
)

// stagedHarness is the fixture project with a staging stage no build has
// created yet, and DATABASE_URL holding an entry for it.
func stagedHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, nil, fixtures()...)
	project := storedShop(t, h)
	project.Spec.Promotion = &kitchenv1alpha1.PromotionPolicySpec{Stages: []kitchenv1alpha1.PromotionStage{
		{Name: "staging", Environment: stagingEnv}, {Name: "production", Environment: "shop-production"},
	}}
	if err := h.server.Client.Update(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	writeEnv(t, h, http.StatusOK, `{"env": [{"name": "DATABASE_URL",
		"fromClaim": {"name": "shop-db", "key": "url"},
		"environments": [{"name": "`+stagingEnv+`", "value": "`+stagingLiteral+`"}]}]}`)
	return h
}

func storedShop(t *testing.T, h *harness) *kitchenv1alpha1.Project {
	t.Helper()
	project := &kitchenv1alpha1.Project{}
	if err := h.server.get(context.Background(), "shop", project); err != nil {
		t.Fatal(err)
	}
	return project
}

func writeEnv(t *testing.T, h *harness, want int, body string) string {
	t.Helper()
	recorder := h.do(t, http.MethodPatch, envPath, body)
	if recorder.Code != want {
		t.Fatalf("want %d, got %d: %s", want, recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

// A client that has never heard of `environments` sends the list back without
// it. Losing the entry there would put staging on production's database.
func TestAnEnvWriteThatLeavesEnvironmentsOutKeepsThem(t *testing.T) {
	for name, body := range map[string]string{
		"the variable untouched": `{"env": [{"name": "DATABASE_URL", "fromClaim": {"name": "shop-db", "key": "url"}}]}`,
		"its source changed":     `{"env": [{"name": "DATABASE_URL", "value": "postgres://elsewhere"}]}`,
		"its entry by name alone": `{"env": [{"name": "DATABASE_URL", "fromClaim": {"name": "shop-db", "key": "url"},
			"environments": [{"name": "` + stagingEnv + `"}]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			h := stagedHarness(t)
			writeEnv(t, h, http.StatusOK, body)
			entries := storedShop(t, h).Spec.Env[0].Environments
			if len(entries) != 1 || entries[0].Name != stagingEnv || entries[0].Value != stagingLiteral {
				t.Fatalf("the staging value was lost: %+v", entries)
			}
		})
	}

	h := stagedHarness(t)
	writeEnv(t, h, http.StatusOK, `{"env": [{"name": "DATABASE_URL", "environments": []}]}`)
	if entries := storedShop(t, h).Spec.Env[0].Environments; len(entries) != 0 {
		t.Fatalf("an empty list did not clear the entries: %+v", entries)
	}
}

func TestAnEnvironmentsValueMayBeASecretOrAClaim(t *testing.T) {
	h := stagedHarness(t)
	writeEnv(t, h, http.StatusOK, `{"env": [
		{"name": "DATABASE_URL", "value": "postgres://plain",
		 "environments": [{"name": "`+stagingEnv+`", "fromClaim": {"name": "shop-staging-db", "key": "url"}}]},
		{"name": "API_KEY",
		 "environments": [{"name": "`+stagingEnv+`", "fromSecret": {"name": "`+controller.ProjectSecretsName+`", "key": "staging-key"}}]}]}`)

	project := storedShop(t, h)
	if claim := project.Spec.Env[0].Environments[0].FromResourceClaim; claim == nil || claim.Name != "shop-staging-db" {
		t.Fatalf("the claim did not stick: %+v", project.Spec.Env[0])
	}
	// A secret only staging reads is still read, so it may not be deleted.
	if readers := projectSecretReaders(project, "staging-key"); !slices.Equal(readers, []string{"API_KEY"}) {
		t.Fatalf("the secret's reader was missed: %v", readers)
	}
}

func TestAnEnvironmentsValueIsRefused(t *testing.T) {
	h := stagedHarness(t)
	for _, object := range []*kitchenv1alpha1.Environment{
		{ObjectMeta: metav1.ObjectMeta{Name: "shop-pr-9", Namespace: testNamespace},
			Spec: kitchenv1alpha1.EnvironmentSpec{
				ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: "shop"}, Type: kitchenv1alpha1.EnvironmentPreview}},
		{ObjectMeta: metav1.ObjectMeta{Name: "billing-staging", Namespace: testNamespace},
			Spec: kitchenv1alpha1.EnvironmentSpec{
				ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: "billing"}, Type: kitchenv1alpha1.EnvironmentStage}},
	} {
		if err := h.server.Client.Create(context.Background(), object); err != nil {
			t.Fatal(err)
		}
	}
	for name, test := range map[string]struct{ entry, says string }{
		"a typo":                       {`{"name": "shop-stagign", "value": "x"}`, "no environment"},
		"another project's":            {`{"name": "billing-staging", "value": "x"}`, "no environment"},
		"a preview":                    {`{"name": "shop-pr-9", "value": "x"}`, "previewValue"},
		"no name":                      {`{"value": "x"}`, "environment's name"},
		"nothing to keep":              {`{"name": "shop-production"}`, "has no value for environment"},
		"two sources":                  {`{"name": "` + stagingEnv + `", "value": "x", "fromClaim": {"name": "a", "key": "b"}}`, "more than one source"},
		"one of the platform's secret": {`{"name": "` + stagingEnv + `", "fromSecret": {"name": "kitchen-git-gh", "key": "token"}}`, "platform's own"},
		"twice":                        {`{"name": "` + stagingEnv + `"}, {"name": "` + stagingEnv + `"}`, "twice"},
	} {
		t.Run(name, func(t *testing.T) {
			body := writeEnv(t, h, http.StatusBadRequest,
				`{"env": [{"name": "DATABASE_URL", "environments": [`+test.entry+`]}]}`)
			if !strings.Contains(errorOf(t, body), test.says) {
				t.Fatalf("want the refusal to say %q, got %s", test.says, body)
			}
		})
	}
	if entries := storedShop(t, h).Spec.Env[0].Environments; len(entries) != 1 {
		t.Fatalf("a refused write changed the variable: %+v", entries)
	}
}

// One environment's literal is a literal: the viewer's route says it is there,
// and the developer's says what it is.
func TestAnEnvironmentsLiteralIsAnsweredOnTheValuesRouteAlone(t *testing.T) {
	h := stagedHarness(t)
	project := h.do(t, http.MethodGet, "/api/v1/projects/shop", "")
	if strings.Contains(project.Body.String(), stagingLiteral) {
		t.Fatalf("the project answered a literal: %s", project.Body.String())
	}
	if own := decode[projectView](t, project).Env[0].Environments; len(own) != 1 || !own[0].Set {
		t.Fatalf("want the entry reported as set: %+v", own)
	}
	if values := h.do(t, http.MethodGet, envPath, ""); !strings.Contains(values.Body.String(), stagingLiteral) {
		t.Fatalf("the values route left the literal out: %s", values.Body.String())
	}
	record := projectEnvReadTransition(storedShop(t, h), envVarValueViews(storedShop(t, h).Spec.Env))
	if !slices.Equal(record.Details["values"].([]string), []string{"DATABASE_URL"}) {
		t.Fatalf("the record misses a variable whose literal was read: %+v", record.Details)
	}
}

func TestAConfigDiffNamesTheEnvironmentAChangeIsConfinedTo(t *testing.T) {
	own := func(value string) []kitchenv1alpha1.EnvironmentEnvVar {
		return []kitchenv1alpha1.EnvironmentEnvVar{{Name: stagingEnv, Value: value}}
	}
	diff := diffEnv(
		[]kitchenv1alpha1.EnvVar{{Name: "A", Value: "x", Environments: own("new")}, {Name: "B", Value: "new", Environments: own("s")}},
		[]kitchenv1alpha1.EnvVar{{Name: "A", Value: "x", Environments: own("old")}, {Name: "B", Value: "old"}})
	if !slices.Equal(diff[0].OnlyIn, []string{stagingEnv}) || diff[0].PreviewOnly {
		t.Fatalf("want the change confined to staging: %+v", diff[0])
	}
	if diff[1].OnlyIn != nil {
		t.Fatalf("a change everybody sees was reported as staging's: %+v", diff[1])
	}
}
