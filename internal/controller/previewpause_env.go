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
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
)

// reconcilePaused is the whole of what the environment reconciler does for a
// paused preview (#656): stop everything it runs, keep everything it is made
// of, and say so — on the Environment and on the pull request.
//
// It is answered before the Release is read, deliberately. A paused preview no
// longer protects its Release from retention, so the Release may well be gone,
// and a preview whose Release was pruned while it was paused is exactly as
// paused as one whose Release is still there. Reading it first would turn that
// into ReleaseMissing and a requeue every fifteen seconds for as long as the
// pull request stays open.
//
// Nothing is deleted. The Deployments, the CronJobs, the Service, the
// configuration files and the route all stay where they are, which is what
// makes resuming a scale-up rather than a rebuild: clearing spec.paused sends
// the next reconcile down the ordinary path, which writes every replica count
// and every suspend flag back the way the release asks for them — and leaves
// the web process's count to KEDA where the project lets it idle, exactly as
// it always has.
func (r *EnvironmentReconciler) reconcilePaused(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	project *kitchenv1alpha1.Project,
) (ctrl.Result, error) {
	appNS := appNamespace(project.Name)

	// The autoscaler first. While the HTTPScaledObject stands, KEDA owns the
	// web process's replica count and the next request through the
	// interceptor would bring it straight back — which is the opposite of a
	// pause, and is why a visit must not be able to wake a paused preview.
	if err := r.deleteHTTPScaledObject(ctx, appNS, env.Name); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.stopWorkloads(ctx, env, appNS); err != nil {
		return ctrl.Result{}, err
	}

	protected := false
	pauseAfter := time.Duration(0)
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := r.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err == nil {
		pauseAfter = kitchen.Spec.Previews.EffectivePauseAfter()
		var gate *previewGateBackend
		var refusal *publishRefusal
		protected, gate, refusal = gatingFor(env, project, kitchen)
		// The route stays, but it can no longer name the interceptor: the
		// scaled object it routed by is gone, and the interceptor answers a
		// host it has forgotten with a 404 of its own. Pointed at the
		// environment's own Service it answers what is true — nothing is
		// running behind it — and resuming points it back.
		if refusal == nil {
			host := hostname(project.Name, env, kitchen.Spec.BaseDomain)
			if err := r.route(ctx, env, kitchen, appNS, childLabels(project.Name, env), host, gate, nil,
				project.Spec.Exposure.IsInternal()); err != nil {
				return ctrl.Result{}, err
			}
		}
	}

	sentence := PauseSentence(env, pauseAfter)
	env.Status.Phase = kitchenv1alpha1.EnvironmentPaused
	// Idle is the autoscaler's verdict and the autoscaler is out of the
	// picture. The claim reconciler reads a paused preview through Parked,
	// which asks spec.paused directly.
	env.Status.Idle = false
	recordScaleToZero(env, nil)
	for _, condition := range []metav1.Condition{
		{Type: condPaused, Status: metav1.ConditionTrue, Reason: string(env.Spec.Paused.Reason), Message: sentence},
		{Type: condReady, Status: metav1.ConditionFalse, Reason: ReasonPaused, Message: sentence},
		{Type: condWorkloadAvailable, Status: metav1.ConditionFalse, Reason: ReasonPaused, Message: sentence},
	} {
		condition.ObservedGeneration = env.Generation
		meta.SetStatusCondition(&env.Status.Conditions, condition)
	}

	r.reportPaused(ctx, env, project, protected)

	if err := r.Status().Update(ctx, env); err != nil {
		return ctrl.Result{}, err
	}
	logf.FromContext(ctx).V(1).Info("preview is paused", "environment", env.Name,
		"reason", env.Spec.Paused.Reason)
	// Nothing about a pause changes on its own: a new commit, a resume or the
	// pull request closing each write the spec, and that wakes this.
	return ctrl.Result{}, nil
}

// stopWorkloads takes every long-running workload of the environment to zero
// and suspends its scheduled jobs.
//
// What counts is the environment's own: the web process's Deployment, named
// after the environment, and every Deployment and CronJob carrying a process
// label. Anything else in the namespace that happens to carry the environment
// label — a preview's dedicated backing service, say — belongs to its own
// reconciler, which parks it on Parked rather than being fought here.
func (r *EnvironmentReconciler) stopWorkloads(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	appNS string,
) error {
	deployments := &appsv1.DeploymentList{}
	if err := r.List(ctx, deployments, client.InNamespace(appNS),
		client.MatchingLabels{labelEnvironment: env.Name}); err != nil {
		return err
	}
	for i := range deployments.Items {
		deploy := &deployments.Items[i]
		if deploy.Name != env.Name && deploy.Labels[labelProcess] == "" {
			continue
		}
		if deploy.Spec.Replicas != nil && *deploy.Spec.Replicas == 0 {
			continue
		}
		patch := client.MergeFrom(deploy.DeepCopy())
		deploy.Spec.Replicas = ptr.To(int32(0))
		if err := r.Patch(ctx, deploy, patch); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}

	cronJobs := &batchv1.CronJobList{}
	if err := r.List(ctx, cronJobs, client.InNamespace(appNS),
		client.MatchingLabels{labelEnvironment: env.Name}, client.HasLabels{labelProcess}); err != nil {
		return err
	}
	for i := range cronJobs.Items {
		cron := &cronJobs.Items[i]
		if cron.Spec.Suspend != nil && *cron.Spec.Suspend {
			continue
		}
		patch := client.MergeFrom(cron.DeepCopy())
		cron.Spec.Suspend = ptr.To(true)
		if err := r.Patch(ctx, cron, patch); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// reportPaused tells the pull request the preview is paused: the deployment
// goes inactive with the reason as its description, and the comment says why
// and how to bring it back.
//
// The commit is the one the preview was running. Its Release may have been
// pruned while the preview was paused, so the commit last reported is the
// fallback — a pause on a preview that never reported anything has nothing to
// say it against and says nothing.
func (r *EnvironmentReconciler) reportPaused(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
	project *kitchenv1alpha1.Project,
	protected bool,
) {
	revision, ok := r.pausedRevision(ctx, env)
	if !ok {
		return
	}
	state := deploymentStateFor(env.Status.Phase)
	candidate := &kitchenv1alpha1.GitReport{
		Revision:    revision.SHA,
		State:       string(state),
		URL:         env.Status.URL,
		Description: deploymentDescription(env, state),
	}
	if candidate.Matches(env.Status.GitReport) {
		return
	}
	env.Status.GitReport = r.git().reportEnvironment(
		ctx, project, env, revision, state, protected, env.Status.GitReport)
}

// pausedRevision is the commit a paused preview was running: its Release's,
// or the last one reported when retention has taken the Release.
func (r *EnvironmentReconciler) pausedRevision(
	ctx context.Context,
	env *kitchenv1alpha1.Environment,
) (kitchenv1alpha1.GitRevision, bool) {
	release := &kitchenv1alpha1.Release{}
	key := types.NamespacedName{Namespace: env.Namespace, Name: env.Spec.ReleaseRef.Name}
	if env.Spec.ReleaseRef.Name != "" && r.Get(ctx, key, release) == nil {
		if revision, ok := r.revisionOf(ctx, env, release); ok {
			return revision, true
		}
	}
	if report := env.Status.GitReport; report != nil && report.Revision != "" {
		revision := kitchenv1alpha1.GitRevision{SHA: report.Revision}
		if env.Spec.Preview != nil {
			revision.Branch = env.Spec.Preview.Branch
		}
		return revision, true
	}
	return kitchenv1alpha1.GitRevision{}, false
}

// pausedMessage is the sentence a paused preview's Paused condition carries,
// empty for one that is not paused.
func pausedMessage(env *kitchenv1alpha1.Environment) string {
	if env.Status.Phase != kitchenv1alpha1.EnvironmentPaused {
		return ""
	}
	if condition := meta.FindStatusCondition(env.Status.Conditions, condPaused); condition != nil {
		return condition.Message
	}
	return ""
}

// clearPausedCondition takes the Paused condition off an environment that is
// no longer paused, and makes sure its staleness clock restarted with it.
//
// Every writer that unpauses a preview sets status.resumedAt itself, first
// (MarkResumed). This is the backstop for the one that does not — a pause
// taken off by hand on the object — which would otherwise leave a preview
// with a week-old clock for the next sweep to pause again within minutes.
// A resumedAt already later than the pause is the writer's, and is kept.
func clearPausedCondition(env *kitchenv1alpha1.Environment, now time.Time) {
	paused := meta.FindStatusCondition(env.Status.Conditions, condPaused)
	if paused == nil {
		return
	}
	if paused.Status == metav1.ConditionTrue &&
		(env.Status.ResumedAt == nil || env.Status.ResumedAt.Before(&paused.LastTransitionTime)) {
		env.Status.ResumedAt = &metav1.Time{Time: now}
	}
	meta.RemoveStatusCondition(&env.Status.Conditions, condPaused)
}
