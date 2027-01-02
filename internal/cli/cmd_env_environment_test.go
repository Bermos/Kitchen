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
	"testing"
)

func envProject() *project {
	return &project{Name: testProject, Env: []envVar{
		{Name: "DATABASE_URL", FromClaim: &keyRef{Name: "shop-db", Key: "url"}, Environments: []environmentEnvVar{
			{Name: "shop-staging", Set: true}, {Name: "shop-demo", Set: true}}},
		{Name: "API_KEY", FromSecret: &keyRef{Name: "shop-api-key", Key: "key"}},
	}}
}

func sentEnv(t *testing.T, h *harness) map[string]envVarWrite {
	t.Helper()
	patches := h.platform.sent("PATCH", "/env")
	if len(patches) != 1 {
		t.Fatalf("wanted one write, got %d", len(patches))
	}
	sent := struct {
		Env []envVarWrite `json:"env"`
	}{}
	if err := json.Unmarshal([]byte(patches[0].Body), &sent); err != nil {
		t.Fatal(err)
	}
	byName := map[string]envVarWrite{}
	for _, variable := range sent.Env {
		byName[variable.Name] = variable
	}
	return byName
}

func TestEnvSetForOneEnvironmentLeavesTheRestAlone(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = envProject()

	if code := h.run("env", "set", "--environment", "shop-staging",
		"--from-claim", "DATABASE_URL=shop-staging-db:url", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	sent := sentEnv(t, h)
	database := sent["DATABASE_URL"]
	if database.FromClaim == nil || database.FromClaim.Name != "shop-db" {
		t.Fatalf("what every other environment reads was changed: %+v", database)
	}
	entries := map[string]environmentEnvVarWrite{}
	for _, own := range *database.Environments {
		entries[own.Name] = own
	}
	if claim := entries["shop-staging"].FromClaim; claim == nil || claim.Name != "shop-staging-db" {
		t.Fatalf("staging was not pointed at its claim: %+v", entries)
	}
	if demo, kept := entries["shop-demo"]; !kept || demo.Value != nil {
		t.Fatalf("another environment's value was not kept by name: %+v", entries)
	}
	if sent["API_KEY"].FromSecret == nil || sent["API_KEY"].Environments != nil {
		t.Fatalf("an untouched variable was changed: %+v", sent["API_KEY"])
	}

	if code := h.run("env", "set", "--environment", "shop-staging", "--preview", "A=b", "--json"); code != exitUsage {
		t.Fatalf("--preview with --environment answered %d, want a usage error", code)
	}
}

func TestEnvRmForOneEnvironmentKeepsTheVariable(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = envProject()

	if code := h.run("env", "rm", "DATABASE_URL", "--environment", "shop-staging", "--yes", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	database, kept := sentEnv(t, h)["DATABASE_URL"]
	if !kept || database.FromClaim == nil || len(*database.Environments) != 1 {
		t.Fatalf("more than staging's value went: %+v", database)
	}
	if code := h.run("env", "rm", "API_KEY", "--environment", "shop-staging", "--yes", "--json"); code != exitNotFound {
		t.Fatalf("removing a value that is not there answered %d", code)
	}
}
