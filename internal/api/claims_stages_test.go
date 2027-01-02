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
	"net/http"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
)

const (
	stagedClaim     = "shop-orders"
	stagedStage     = "shop-staging"
	stagedClaimPath = "/api/v1/claims/" + stagedClaim + "/stages/" + stagedStage
)

// stagedClaimOn is a database of `shop`'s whose staging reads production's or
// its own, as `shared` says, with one of staging's own already made.
func stagedClaimOn(shared, settled bool) *kitchenv1alpha1.ResourceClaim {
	claim := &kitchenv1alpha1.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{Name: stagedClaim, Namespace: testNamespace},
		Spec: kitchenv1alpha1.ResourceClaimSpec{
			ProjectRef:    kitchenv1alpha1.LocalObjectReference{Name: feedProject},
			ConnectionRef: &kitchenv1alpha1.LocalObjectReference{Name: "neon"},
			Type:          kitchenv1alpha1.ClaimTypePostgres,
		},
		Status: kitchenv1alpha1.ResourceClaimStatus{
			StagesSettled: settled,
			Stages: []kitchenv1alpha1.ClaimStage{{
				Environment: stagedStage, Shared: shared, InstanceID: "own-1", InstanceName: "staging-own",
				SecretName: "staging-binding",
			}},
		},
	}
	if shared {
		claim.Spec.SharedWithStages = []string{stagedStage}
	}
	return claim
}

func stagedEnvironment() *kitchenv1alpha1.Environment {
	return &kitchenv1alpha1.Environment{
		ObjectMeta: metav1.ObjectMeta{Name: stagedStage, Namespace: testNamespace},
		Spec: kitchenv1alpha1.EnvironmentSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: feedProject},
			Type:       kitchenv1alpha1.EnvironmentStage,
		},
	}
}

func storedStagedClaim(t *testing.T, h *harness) *kitchenv1alpha1.ResourceClaim {
	t.Helper()
	claim := &kitchenv1alpha1.ResourceClaim{}
	if err := h.server.get(t.Context(), stagedClaim, claim); err != nil {
		t.Fatal(err)
	}
	return claim
}

func TestADeveloperDecidesWhetherAStageShares(t *testing.T) {
	for _, shared := range []bool{true, false} {
		h := asMember(t, kitchenv1alpha1.AccessRoleDeveloper, stagedEnvironment(), stagedClaimOn(!shared, true))
		body := `{"shared": false}`
		if shared {
			body = `{"shared": true}`
		}
		recorder := h.do(t, http.MethodPut, stagedClaimPath, body)
		if recorder.Code != http.StatusAccepted {
			t.Fatalf("shared %v: want 202, got %d: %s", shared, recorder.Code, recorder.Body.String())
		}
		if got := storedStagedClaim(t, h).SharesWithStage(stagedStage); got != shared {
			t.Errorf("the claim stored shared %v, want %v", got, shared)
		}
		if again := h.do(t, http.MethodPut, stagedClaimPath, body); again.Code != http.StatusOK {
			t.Errorf("asking for what is already so changes nothing: %d %s", again.Code, again.Body.String())
		}
	}
}

func TestAViewerDoesNotDecideWhatAStageReads(t *testing.T) {
	h := asMember(t, kitchenv1alpha1.AccessRoleViewer, stagedEnvironment(), stagedClaimOn(true, true))
	if recorder := h.do(t, http.MethodPut, stagedClaimPath, `{"shared": false}`); recorder.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestAStageSharingChangeIsRefused(t *testing.T) {
	for name, asked := range map[string]struct {
		claim       *kitchenv1alpha1.ResourceClaim
		environment string
		body        string
		code        int
		says        string
	}{
		"shared left out":      {stagedClaimOn(true, true), stagedStage, `{}`, http.StatusBadRequest, "shared is required"},
		"not a stage":          {stagedClaimOn(true, true), "shop-nowhere", `{"shared": true}`, http.StatusBadRequest, "not a stage"},
		"before it is settled": {stagedClaimOn(true, false), stagedStage, `{"shared": false}`, http.StatusConflict, "try again"},
	} {
		t.Run(name, func(t *testing.T) {
			h := asMember(t, kitchenv1alpha1.AccessRoleDeveloper, stagedEnvironment(), asked.claim)
			recorder := h.do(t, http.MethodPut, "/api/v1/claims/"+stagedClaim+"/stages/"+asked.environment, asked.body)
			if recorder.Code != asked.code || !strings.Contains(recorder.Body.String(), asked.says) {
				t.Fatalf("want %d saying %q, got %d: %s", asked.code, asked.says, recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestDeletingWhatAStageHadOfItsOwn(t *testing.T) {
	for name, asked := range map[string]struct {
		role   kitchenv1alpha1.AccessRole
		shared bool
		code   int
	}{
		"an admin, once the stage is off it": {kitchenv1alpha1.AccessRoleAdmin, true, http.StatusAccepted},
		"refused while the stage reads it":   {kitchenv1alpha1.AccessRoleAdmin, false, http.StatusConflict},
		"refused to a developer":             {kitchenv1alpha1.AccessRoleDeveloper, true, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			h := asMember(t, asked.role, stagedEnvironment(), stagedClaimOn(asked.shared, true))
			recorder := h.do(t, http.MethodDelete, stagedClaimPath, "")
			if recorder.Code != asked.code {
				t.Fatalf("want %d, got %d: %s", asked.code, recorder.Code, recorder.Body.String())
			}
			discarding := slices.Contains(storedStagedClaim(t, h).Spec.DiscardStages, stagedStage)
			if discarding != (asked.code == http.StatusAccepted) {
				t.Errorf("answered %d and the deletion is asked for: %v", recorder.Code, discarding)
			}
		})
	}
}

func TestAClaimSaysWhatEachStageReads(t *testing.T) {
	for name, asked := range map[string]struct {
		claim *kitchenv1alpha1.ResourceClaim
		reads string
	}{
		"shared": {stagedClaimOn(true, true), stageReadsProduction},
		"own":    {stagedClaimOn(false, true), stageReadsOwn},
	} {
		t.Run(name, func(t *testing.T) {
			h := asMember(t, kitchenv1alpha1.AccessRoleViewer, asked.claim)
			view := decode[claimView](t, h.do(t, http.MethodGet, "/api/v1/claims/"+stagedClaim, ""))
			if len(view.Stages) != 1 || view.Stages[0].Reads != asked.reads || !view.Stages[0].HasOwn {
				t.Errorf("want one stage reading %q, got %+v", asked.reads, view.Stages)
			}
		})
	}
}

// Production reads the claim's own resource, so a pipeline that puts a stage
// with data of its own last would swap that data for another database's.
func TestAPipelineMayNotMakeProductionOfAStageWithItsOwnData(t *testing.T) {
	body := `{"promotionStages": [{"name": "first", "environment": "shop-production"},
		{"name": "last", "environment": "` + stagedStage + `"}]}`
	for name, asked := range map[string]struct {
		shared bool
		code   int
	}{
		"its own":              {false, http.StatusConflict},
		"sharing production's": {true, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			h := asMember(t, kitchenv1alpha1.AccessRoleAdmin, stagedEnvironment(), stagedClaimOn(asked.shared, true))
			recorder := h.do(t, http.MethodPatch, "/api/v1/projects/"+feedProject, body)
			if recorder.Code != asked.code {
				t.Fatalf("want %d, got %d: %s", asked.code, recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestANewClaimNamesTheStagesItSharesWith(t *testing.T) {
	h := asMember(t, kitchenv1alpha1.AccessRoleDeveloper, neonConnection(), stagedEnvironment())
	ask := func(stage string) int {
		return h.do(t, http.MethodPost, "/api/v1/claims", `{"name": "`+stagedClaim+`", "project": "`+feedProject+
			`", "connection": "neon", "type": "postgres", "sharedWithStages": ["`+stage+`"]}`).Code
	}
	if code := ask("shop-nowhere"); code != http.StatusBadRequest {
		t.Errorf("a stage the project does not have: want 400, got %d", code)
	}
	if code := ask(stagedStage); code != http.StatusCreated {
		t.Fatalf("want 201, got %d", code)
	}
	if !storedStagedClaim(t, h).SharesWithStage(stagedStage) {
		t.Error("the claim does not carry the stage it was asked to share with")
	}
}
