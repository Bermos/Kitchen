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
	"fmt"
	"net/http"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/clickhouse"
	"github.com/Bermos/Kitchen/internal/controller"
)

// Which stages of a project read production's resource, and which have one of
// their own. A stage gets its own unless the claim says it shares, so the two
// writes here are "share production's with this stage" and its opposite, plus
// destroying a resource no stage is reading any more.

// What a stage reads from a claim, as claimStageView.Reads answers it.
const (
	stageReadsProduction = "production"
	stageReadsReadOnly   = "productionReadOnly"
	stageReadsOwn        = "own"
	stageReadsNothing    = "nothing"
)

// claimStageView is one stage's half of a claim.
type claimStageView struct {
	Environment string `json:"environment"`
	// Reads is what the stage reads now: production's resource,
	// production's without being able to change it, its own, or nothing.
	Reads string `json:"reads"`
	// Shared is what the claim asks for. It differs from Reads while a
	// stage's own resource is being created: the stage stays on production's
	// until there is something to move to.
	Shared bool `json:"shared"`
	// HasOwn says the stage has a resource of its own, whether or not it is
	// reading it, and InstanceName what the provider calls it.
	HasOwn       bool   `json:"hasOwn"`
	InstanceName string `json:"instanceName,omitempty"`
	Idle         bool   `json:"idle,omitempty"`
	// Removed says the environment is no longer a stage, and what it had is
	// still here because nobody has deleted it.
	Removed bool `json:"removed,omitempty"`
	// Provenance and Residency are the provider's declarations about the
	// stage's own resource, which are not production's. Absent while the
	// stage has none.
	Provenance string `json:"dataProvenance,omitempty"`
	Residency  string `json:"residency,omitempty"`
	// Reason and Message say why the stage's own resource is not ready, in
	// the provider's words.
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

func claimStageViews(claim *kitchenv1alpha1.ResourceClaim) []claimStageView {
	bound := claim.Status.Volume != nil && claim.Status.Volume.Source == kitchenv1alpha1.VolumeBind
	views := make([]claimStageView, 0, len(claim.Status.Stages))
	for _, stage := range claim.Status.Stages {
		view := claimStageView{
			Environment:  stage.Environment,
			Reads:        stageReadsNothing,
			Shared:       claim.SharesWithStage(stage.Environment),
			HasOwn:       stage.Exists(),
			InstanceName: stage.InstanceName,
			Idle:         stage.Idle,
			Removed:      stage.Removed,
			Provenance:   stage.Provenance,
			Residency:    stage.Residency,
			Reason:       stage.Reason,
			Message:      stage.Message,
		}
		if view.InstanceName == "" {
			view.InstanceName = stage.VolumeClaimName
		}
		switch {
		case stage.Removed:
		case claim.StageReadsProduction(stage.Environment):
			view.Reads = stageReadsProduction
		case stage.Exists():
			view.Reads = stageReadsOwn
		case bound && stage.Reason == "":
			view.Reads = stageReadsReadOnly
		}
		views = append(views, view)
	}
	return views
}

type putClaimStageRequest struct {
	// Shared is a pointer because leaving it out is a client that forgot the
	// field, and reading that as false would move a stage to an empty
	// database.
	Shared *bool `json:"shared"`
}

// putClaimStage says whether one stage shares production's resource.
func (s *Server) putClaimStage(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	claim := &kitchenv1alpha1.ResourceClaim{}
	if err := s.get(ctx, req.PathValue("name"), claim); err != nil {
		s.writeError(w, err)
		return
	}
	body := putClaimStageRequest{}
	if err := decodeBody(req, &body); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	if body.Shared == nil {
		badRequest(w, "shared is required: true has the stage read production's resource, false gives it its own")
		return
	}
	claimType, ok := s.stageOwnedClaim(w, claim)
	if !ok {
		return
	}
	project := &kitchenv1alpha1.Project{}
	if err := s.get(ctx, claim.Spec.ProjectRef.Name, project); err != nil {
		s.writeError(w, err)
		return
	}
	environment := req.PathValue("environment")
	if err := s.requireStage(ctx, project, environment); err != nil {
		badRequest(w, "%s", err.Error())
		return
	}
	if !claim.Status.StagesSettled {
		// The operator is about to write this list itself, and would put a
		// stage taken off it now straight back.
		writeJSON(w, http.StatusConflict, errorBody{Error: fmt.Sprintf(
			"the platform has not worked out what the stages of claim %s read yet: try again in a moment", claim.Name)})
		return
	}
	if claim.SharesWithStage(environment) == *body.Shared {
		writeJSON(w, http.StatusOK, newClaimView(claim))
		return
	}

	outcome := fmt.Sprintf("stage %s gets %s of its own from claim %s, empty", environment,
		withArticle(claimType.Resource), claim.Name)
	if *body.Shared {
		claim.Spec.SharedWithStages = append(claim.Spec.SharedWithStages, environment)
		slices.Sort(claim.Spec.SharedWithStages)
		outcome = fmt.Sprintf("stage %s shares production's %s from claim %s", environment, claimType.Resource, claim.Name)
	} else {
		claim.Spec.SharedWithStages = slices.DeleteFunc(claim.Spec.SharedWithStages,
			func(name string) bool { return name == environment })
		// A deletion still pending belongs to the resource it is about to
		// read again.
		claim.Spec.DiscardStages = slices.DeleteFunc(claim.Spec.DiscardStages,
			func(name string) bool { return name == environment })
	}
	if !s.writeClaimStage(w, req, claim, environment, outcome, map[string]any{
		"stage": environment, "shared": *body.Shared,
	}) {
		return
	}
	// 202: creating a resource, and restarting the stage on it, is the
	// operator's and takes minutes for a database.
	writeJSON(w, http.StatusAccepted, newClaimView(claim))
}

// deleteClaimStage destroys a stage's own resource with its data. The stage
// has to be off it first.
func (s *Server) deleteClaimStage(w http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	claim := &kitchenv1alpha1.ResourceClaim{}
	if err := s.get(ctx, req.PathValue("name"), claim); err != nil {
		s.writeError(w, err)
		return
	}
	claimType, ok := s.stageOwnedClaim(w, claim)
	if !ok {
		return
	}
	environment := req.PathValue("environment")
	stage := claim.Stage(environment)
	if stage == nil || !stage.Exists() {
		writeJSON(w, http.StatusNotFound, errorBody{Error: fmt.Sprintf(
			"claim %s has no %s of its own for %s", claim.Name, claimType.Resource, environment)})
		return
	}
	env := &kitchenv1alpha1.Environment{}
	err := s.get(ctx, environment, env)
	if err != nil && !apierrors.IsNotFound(err) {
		s.writeError(w, err)
		return
	}
	if err == nil && env.Spec.Type == kitchenv1alpha1.EnvironmentStage && !claim.SharesWithStage(environment) {
		writeJSON(w, http.StatusConflict, errorBody{Error: fmt.Sprintf(
			"stage %s reads this %s, so deleting it would take the data from under a running application. "+
				"Have the stage share production's first", environment, claimType.Resource)})
		return
	}
	if slices.Contains(claim.Spec.DiscardStages, environment) {
		writeJSON(w, http.StatusAccepted, newClaimView(claim))
		return
	}
	claim.Spec.DiscardStages = append(claim.Spec.DiscardStages, environment)
	if !s.writeClaimStage(w, req, claim, environment,
		fmt.Sprintf("the %s stage %s had of its own from claim %s is deleted with its data",
			claimType.Resource, environment, claim.Name),
		map[string]any{"stage": environment, "discarded": stage.InstanceName}) {
		return
	}
	writeJSON(w, http.StatusAccepted, newClaimView(claim))
}

// stageOwnedClaim answers the claim's type, having refused one that gives no
// stage a resource of its own.
func (s *Server) stageOwnedClaim(
	w http.ResponseWriter, claim *kitchenv1alpha1.ResourceClaim,
) (kitchenv1alpha1.ClaimType, bool) {
	claimType, known := claim.Type()
	if !known || !claimType.StageOwned {
		badRequest(w, "claim %s is %s claim, and a stage has no resource of its own from one", claim.Name,
			withArticle(claim.Spec.Type))
		return claimType, false
	}
	return claimType, true
}

// requireStage refuses a name that is not one of the project's stages: an
// environment that exists as one, or one the pipeline names before its last.
func (s *Server) requireStage(ctx context.Context, project *kitchenv1alpha1.Project, name string) error {
	if name == controller.ProductionTargetEnvironmentName(project) {
		return fmt.Errorf("%s is the project's production environment, which always reads the claim's own resource", name)
	}
	if project.Spec.Promotion.StageIndex(name) >= 0 {
		return nil
	}
	env := &kitchenv1alpha1.Environment{}
	err := s.get(ctx, name, env)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err != nil || env.Spec.ProjectRef.Name != project.Name || env.Spec.Type != kitchenv1alpha1.EnvironmentStage {
		return fmt.Errorf("%q is not a stage of project %s", name, project.Name)
	}
	return nil
}

func (s *Server) writeClaimStage(
	w http.ResponseWriter, req *http.Request,
	claim *kitchenv1alpha1.ResourceClaim, environment, outcome string, details map[string]any,
) bool {
	ctx := req.Context()
	caller, _ := CallerFrom(ctx)
	if !s.recorded(w, req, audit.Transition{
		Object:    claim,
		Kind:      audit.KindResourceClaim,
		Operation: clickhouse.AuditUpdate,
		Project:   claim.Spec.ProjectRef.Name,
		Reason:    outcome,
		Details:   details,
	}) {
		return false
	}
	if err := s.Client.Update(ctx, claim); err != nil {
		s.writeError(w, err)
		return false
	}
	s.log().Info("what a stage reads from a claim changed through the api",
		"claim", claim.Name, "stage", environment, "caller", callerName(caller))
	return true
}

// sharedStagesFromRequest validates the stages a new claim shares with.
func (s *Server) sharedStagesFromRequest(
	ctx context.Context,
	project *kitchenv1alpha1.Project,
	claimType kitchenv1alpha1.ClaimType,
	stages []string,
) ([]string, error) {
	var out []string
	for _, name := range stages {
		name = strings.TrimSpace(name)
		if !claimType.StageOwned {
			return nil, fmt.Errorf("sharedWithStages does not apply to %s claim: a stage has no resource of its own "+
				"from one", withArticle(claimType.Name))
		}
		if err := s.requireStage(ctx, project, name); err != nil {
			return nil, fmt.Errorf("sharedWithStages: %w", err)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// refuseProductionOnStageData refuses a pipeline that would make production an
// environment holding data of its own as a stage. Production reads the claim's
// own resource, so the change would swap that environment's data for another
// database's with nobody having asked for it.
func (s *Server) refuseProductionOnStageData(ctx context.Context, project *kitchenv1alpha1.Project) error {
	target := controller.ProductionTargetEnvironmentName(project)
	claims := &kitchenv1alpha1.ResourceClaimList{}
	if err := s.Client.List(ctx, claims, client.InNamespace(s.Namespace)); err != nil {
		return err
	}
	var holding []string
	for i := range claims.Items {
		claim := &claims.Items[i]
		if claim.Spec.ProjectRef.Name != project.Name {
			continue
		}
		if stage := claim.Stage(target); stage != nil && stage.Exists() && !stage.Removed && !claim.StageReadsProduction(target) {
			holding = append(holding, claim.Name)
		}
	}
	if len(holding) == 0 {
		return nil
	}
	return fmt.Errorf("this pipeline makes %s the production environment, and as a stage it has data of its own "+
		"from %s. Have it share production's from each of those first, so that what production reads is a "+
		"decision rather than a side effect", target, strings.Join(holding, ", "))
}
