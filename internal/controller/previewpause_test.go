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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	gatewayv1beta1 "sigs.k8s.io/gateway-api/apis/v1beta1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
)

// A paused preview (#656), against a real API server: everything it runs goes
// to zero, nothing it is made of goes away, and taking the pause off gives
// every replica count back to whichever owner had it — the reconciler's own
// for a worker, KEDA's for a web process the project lets idle.
var _ = Describe("Paused preview", func() {
	const (
		projectName = "pauseshop"
		envName     = "pauseshop-pr-9"
		releaseName = "pauseshop-rel-000001"
		namespace   = "default"
		image       = "registry.example.com/kitchen/pauseshop@sha256:0123456789abcdef"

		interceptorService = "keda-add-ons-http-interceptor-proxy"
		workerName         = "pauseshop-pr-9-queue"
		cronName           = "pauseshop-pr-9-nightly"
	)

	ctx := context.Background()

	envKey := types.NamespacedName{Name: envName, Namespace: namespace}
	kitchenKey := types.NamespacedName{Name: KitchenSingletonName}
	appNS := "kitchen-" + projectName
	childKey := types.NamespacedName{Name: envName, Namespace: appNS}

	var reconciler *EnvironmentReconciler

	reconcileOnce := func() {
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: envKey})
		ExpectWithOffset(1, err).NotTo(HaveOccurred())
	}

	getEnv := func() *kitchenv1alpha1.Environment {
		env := &kitchenv1alpha1.Environment{}
		ExpectWithOffset(1, k8sClient.Get(ctx, envKey, env)).To(Succeed())
		return env
	}

	replicas := func(name string) int32 {
		deploy := &appsv1.Deployment{}
		ExpectWithOffset(1, k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: appNS}, deploy)).
			To(Succeed())
		ExpectWithOffset(1, deploy.Spec.Replicas).NotTo(BeNil())
		return *deploy.Spec.Replicas
	}

	suspended := func() bool {
		cron := &batchv1.CronJob{}
		ExpectWithOffset(1, k8sClient.Get(ctx, types.NamespacedName{Name: cronName, Namespace: appNS}, cron)).
			To(Succeed())
		return cron.Spec.Suspend != nil && *cron.Spec.Suspend
	}

	scaledObject := func() *unstructured.Unstructured {
		scaled := &unstructured.Unstructured{}
		scaled.SetGroupVersionKind(HTTPScaledObjectGVK())
		err := k8sClient.Get(ctx, childKey, scaled)
		if errors.IsNotFound(err) {
			return nil
		}
		ExpectWithOffset(1, err).NotTo(HaveOccurred())
		return scaled
	}

	backend := func() string {
		route := &gatewayv1.HTTPRoute{}
		ExpectWithOffset(1, k8sClient.Get(ctx, childKey, route)).To(Succeed())
		return string(route.Spec.Rules[0].BackendRefs[0].Name)
	}

	setPaused := func(pause *kitchenv1alpha1.EnvironmentPause) {
		env := getEnv()
		env.Spec.Paused = pause
		ExpectWithOffset(1, k8sClient.Update(ctx, env)).To(Succeed())
	}

	setIdling := func(enabled bool) {
		kitchen := &kitchenv1alpha1.Kitchen{}
		ExpectWithOffset(1, k8sClient.Get(ctx, kitchenKey, kitchen)).To(Succeed())
		kitchen.Spec.ScaleToZero.Enabled = enabled
		ExpectWithOffset(1, k8sClient.Update(ctx, kitchen)).To(Succeed())
	}

	BeforeEach(func() {
		reconciler = &EnvironmentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}

		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: PlatformNamespace},
		}))).To(Succeed())

		ensureSingleton(ctx, &kitchenv1alpha1.Kitchen{
			ObjectMeta: metav1.ObjectMeta{Name: KitchenSingletonName},
			Spec: kitchenv1alpha1.KitchenSpec{
				BaseDomain: "apps.example.com",
				TLS:        acmeTLS(),
				ScaleToZero: kitchenv1alpha1.ScaleToZeroSpec{
					Enabled: true,
					Interceptor: kitchenv1alpha1.InterceptorSpec{
						Service:   interceptorService,
						Namespace: PlatformNamespace,
						Port:      8080,
					},
				},
			},
		})

		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &kitchenv1alpha1.Project{
			ObjectMeta: metav1.ObjectMeta{Name: projectName, Namespace: namespace},
			Spec: kitchenv1alpha1.ProjectSpec{
				Source: kitchenv1alpha1.ProjectSourceSpec{Git: &kitchenv1alpha1.GitSourceSpec{
					ConnectionRef: kitchenv1alpha1.LocalObjectReference{Name: "gh"},
					Repo:          "acme/pauseshop",
				}},
				Registry: &kitchenv1alpha1.RegistrySpec{
					ConnectionRef: kitchenv1alpha1.LocalObjectReference{Name: "registry"},
				},
				Previews: kitchenv1alpha1.PreviewsSpec{Protected: ptr.To(false)},
			},
		}))).To(Succeed())

		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &kitchenv1alpha1.Release{
			ObjectMeta: metav1.ObjectMeta{Name: releaseName, Namespace: namespace},
			Spec: kitchenv1alpha1.ReleaseSpec{
				ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
				BuildRef:   kitchenv1alpha1.LocalObjectReference{Name: "pauseshop-bld-1"},
				Image:      image,
				ConfigSnapshot: kitchenv1alpha1.ConfigSnapshot{
					Runtime: kitchenv1alpha1.RuntimeSpec{Port: 8080},
					Processes: []kitchenv1alpha1.ProcessSpec{
						{Name: "queue", Type: kitchenv1alpha1.ProcessWorker, Replicas: ptr.To(int32(2)),
							Previews: ptr.To(true)},
						{Name: "nightly", Type: kitchenv1alpha1.ProcessCron, Schedule: "0 3 * * *",
							Previews: ptr.To(true)},
					},
				},
			},
		}))).To(Succeed())

		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, &kitchenv1alpha1.Environment{
			ObjectMeta: metav1.ObjectMeta{Name: envName, Namespace: namespace},
			Spec: kitchenv1alpha1.EnvironmentSpec{
				ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
				Type:       kitchenv1alpha1.EnvironmentPreview,
				Preview:    &kitchenv1alpha1.PreviewInfo{PullRequest: 9, Branch: "feat/pause"},
				ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: releaseName},
			},
		}))).To(Succeed())
	})

	AfterEach(func() {
		env := &kitchenv1alpha1.Environment{}
		if err := k8sClient.Get(ctx, envKey, env); err == nil {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, env))).To(Succeed())
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: envKey})
			Expect(err).NotTo(HaveOccurred())
		}
		for _, obj := range []client.Object{
			&kitchenv1alpha1.Release{ObjectMeta: metav1.ObjectMeta{Name: releaseName, Namespace: namespace}},
			&kitchenv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: projectName, Namespace: namespace}},
			&kitchenv1alpha1.Kitchen{ObjectMeta: metav1.ObjectMeta{Name: KitchenSingletonName}},
			&gatewayv1beta1.ReferenceGrant{ObjectMeta: metav1.ObjectMeta{
				Name: interceptorGrantName(appNS), Namespace: PlatformNamespace,
			}},
		} {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
		}
	})

	It("stops everything it runs, keeps everything it is made of, and gives the counts back", func() {
		reconcileOnce()
		reconcileOnce()
		Expect(scaledObject()).NotTo(BeNil(), "the preview idles under KEDA before it is paused")
		Expect(backend()).To(Equal(interceptorService))
		Expect(replicas(workerName)).To(Equal(int32(2)))
		Expect(suspended()).To(BeFalse())

		setPaused(PauseSpec(kitchenv1alpha1.PauseStale, actorPreviewPauseSweep, time.Now()))
		reconcileOnce()

		By("taking KEDA out, so a visit cannot wake it")
		Expect(scaledObject()).To(BeNil())
		Expect(backend()).To(Equal(envName), "the route names the preview's own Service, not the interceptor")

		By("scaling every long-running workload to zero and suspending the schedules")
		Expect(replicas(envName)).To(Equal(int32(0)))
		Expect(replicas(workerName)).To(Equal(int32(0)))
		Expect(suspended()).To(BeTrue())

		By("saying so on the Environment, as information")
		env := getEnv()
		Expect(env.Status.Phase).To(Equal(kitchenv1alpha1.EnvironmentPaused))
		paused := meta.FindStatusCondition(env.Status.Conditions, condPaused)
		Expect(paused).NotTo(BeNil())
		Expect(paused.Status).To(Equal(metav1.ConditionTrue))
		Expect(paused.Reason).To(Equal(ReasonPausedStale))
		Expect(paused.Message).To(ContainSubstring("7 days"))
		Expect(paused.Message).To(ContainSubstring("a developer of the project resuming it"))
		Expect(paused.Message).NotTo(ContainSubstring("Resume on"), "a viewer is never told to press a button")
		ready := meta.FindStatusCondition(env.Status.Conditions, condReady)
		Expect(ready.Status).To(Equal(metav1.ConditionFalse))
		Expect(ready.Reason).To(Equal(ReasonPaused))
		Expect(env.Parked()).To(BeTrue(), "the claim reconciler parks its backing services on this")

		By("reconciling a paused preview again changes nothing")
		reconcileOnce()
		Expect(replicas(workerName)).To(Equal(int32(0)))

		By("resuming")
		setPaused(nil)
		reconcileOnce()
		Expect(scaledObject()).NotTo(BeNil(), "KEDA owns the web process's count again")
		Expect(backend()).To(Equal(interceptorService))
		Expect(replicas(workerName)).To(Equal(int32(2)), "the worker's count is the reconciler's, and comes back")
		Expect(suspended()).To(BeFalse())
		Expect(replicas(envName)).To(Equal(int32(0)),
			"the web process's count is KEDA's while it may idle: the next request wakes it, not the reconciler")
		env = getEnv()
		Expect(env.Status.Phase).NotTo(Equal(kitchenv1alpha1.EnvironmentPaused))
		Expect(meta.FindStatusCondition(env.Status.Conditions, condPaused)).To(BeNil())
		Expect(env.Status.ResumedAt).NotTo(BeNil(),
			"a pause taken off on the object restarts the clock, or the next sweep pauses it again")
	})

	It("gives the web process its own count back where nothing idles it", func() {
		setIdling(false)
		reconcileOnce()
		Expect(replicas(envName)).To(Equal(int32(1)))

		setPaused(PauseSpec(kitchenv1alpha1.PauseRequested, "anna@example.com", time.Now()))
		reconcileOnce()
		Expect(replicas(envName)).To(Equal(int32(0)))
		paused := meta.FindStatusCondition(getEnv().Status.Conditions, condPaused)
		Expect(paused.Reason).To(Equal(ReasonPausedRequested))
		Expect(paused.Message).To(ContainSubstring("anna@example.com"))

		setPaused(nil)
		reconcileOnce()
		Expect(replicas(envName)).To(Equal(int32(1)))
	})

	// A paused preview no longer protects its Release, so retention may take
	// it. The preview stays paused rather than turning into a fault that
	// retries every fifteen seconds for as long as the pull request is open.
	It("stays paused when its release has been pruned", func() {
		reconcileOnce()
		setPaused(PauseSpec(kitchenv1alpha1.PauseStale, actorPreviewPauseSweep, time.Now()))
		Expect(k8sClient.Delete(ctx, &kitchenv1alpha1.Release{
			ObjectMeta: metav1.ObjectMeta{Name: releaseName, Namespace: namespace},
		})).To(Succeed())

		result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: envKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RequeueAfter).To(BeZero())
		env := getEnv()
		Expect(env.Status.Phase).To(Equal(kitchenv1alpha1.EnvironmentPaused))
		Expect(meta.FindStatusCondition(env.Status.Conditions, condReady).Reason).To(Equal(ReasonPaused))
	})
})
