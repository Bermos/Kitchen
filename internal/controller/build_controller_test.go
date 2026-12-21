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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/audit"
	"github.com/Bermos/Kitchen/internal/framework"
	"github.com/Bermos/Kitchen/internal/gitprovider"
	"github.com/Bermos/Kitchen/internal/provider"
)

// fakeCacheProbe is a registry that holds exactly what a test put in it. The
// real one is a round trip, and every build makes one.
type fakeCacheProbe struct {
	holds map[string]bool
	err   error
}

func (f *fakeCacheProbe) Exists(_ context.Context, ref string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.holds[ref], nil
}

var _ = Describe("Build Controller", func() {
	Context("When reconciling a build", func() {
		const (
			projectName = "bldshop"
			buildName   = "bldshop-bld-8f3a2c1d0abc"
			sha         = "8f3a2c1d0abc456789ab"
			namespace   = "default"
			registryURL = "harbor.example.com/kitchen"
			// The monorepo pair: the directory a project is in, and the
			// build file inside it. They are spelled once because what the
			// two settings mean together is what several of these assert.
			monorepoRoot       = "apps/shop"
			monorepoDockerfile = "docker/prod.Dockerfile"
			// The stage the target assertions ask for, spelled once: what
			// several of them are about is that this one string reaches the
			// builder and the Build alike.
			stageWeb = "web"
		)

		ctx := context.Background()

		buildKey := types.NamespacedName{Name: buildName, Namespace: namespace}
		appNS := "kitchen-" + projectName
		jobKey := types.NamespacedName{Name: buildName, Namespace: appNS}
		wantTag := registryURL + "/" + projectName + ":" + sha[:12]
		wantCache := registryURL + "/" + projectName + ":buildcache"

		var (
			reconciler *BuildReconciler
			// source is the repository the project's provider serves. Tests
			// that care what is in it rewrite it before reconciling.
			source *fakeSource
			// registryHolds is what the registry has a cache manifest under.
			// Tests that care about a warm cache put its ref in here; the
			// rest run against a registry holding nothing, which is what an
			// unconfigured project's first build meets.
			registryHolds *fakeCacheProbe
		)

		reconcileOnce := func() {
			_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: buildKey})
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
		}

		completeJob := func() {
			job := &batchv1.Job{}
			ExpectWithOffset(1, k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			now := metav1.Now()
			job.Status.StartTime = &now
			job.Status.CompletionTime = &now
			job.Status.Succeeded = 1
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue},
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			}
			ExpectWithOffset(1, k8sClient.Status().Update(ctx, job)).To(Succeed())
		}

		createBuildPod := func(terminationMessage string) {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      buildName + "-pod",
					Namespace: appNS,
					Labels:    map[string]string{"job-name": buildName},
				},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers:    []corev1.Container{{Name: "buildkit", Image: BuildkitImage}},
				},
			}
			ExpectWithOffset(1, client.IgnoreAlreadyExists(k8sClient.Create(ctx, pod))).To(Succeed())
			pod.Status = corev1.PodStatus{
				Phase: corev1.PodSucceeded,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "buildkit",
					Image: BuildkitImage,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						ExitCode: 0,
						Message:  terminationMessage,
					}},
				}},
			}
			ExpectWithOffset(1, k8sClient.Status().Update(ctx, pod)).To(Succeed())
		}

		// A buildpacks pod as one looks when the build failed: a clone that
		// worked, and the builder behind it that did not. Reading it in order
		// finds the clone, which is the whole reason the reconciler does not.
		// The platform's build ceiling, as an operator would set it. It is
		// written here rather than in the fixture so that the specs which do
		// not care about it keep reading the platform object they always did.
		setBuildCeiling := func(cpu, memory string) {
			GinkgoHelper()
			kitchen := &kitchenv1alpha1.Kitchen{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen)).To(Succeed())
			kitchen.Spec.Builds.Resources = kitchenv1alpha1.BuildResourcesSpec{CPU: cpu, Memory: memory}
			Expect(k8sClient.Update(ctx, kitchen)).To(Succeed())
		}

		// The platform's build deadline, the same way: written onto the
		// singleton the specs share rather than into the fixture, so nothing
		// that does not care about it reads a different platform object.
		setBuildTimeout := func(minutes int32) {
			GinkgoHelper()
			kitchen := &kitchenv1alpha1.Kitchen{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen)).To(Succeed())
			kitchen.Spec.Builds.TimeoutMinutes = ptr.To(minutes)
			Expect(k8sClient.Update(ctx, kitchen)).To(Succeed())
		}

		createFailedBuildPod := func(exitCode int32, reason string) {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      buildName + "-pod",
					Namespace: appNS,
					Labels:    map[string]string{"job-name": buildName},
				},
				Spec: corev1.PodSpec{
					RestartPolicy:  corev1.RestartPolicyNever,
					InitContainers: []corev1.Container{{Name: "clone", Image: GitCloneImage}},
					Containers:     []corev1.Container{{Name: "creator", Image: BuildpacksBuilderImage}},
				},
			}
			ExpectWithOffset(1, client.IgnoreAlreadyExists(k8sClient.Create(ctx, pod))).To(Succeed())
			pod.Status = corev1.PodStatus{
				Phase: corev1.PodFailed,
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "clone",
					Image: GitCloneImage,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						ExitCode: 0, Reason: "Completed",
					}},
				}},
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "creator",
					Image: BuildpacksBuilderImage,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						ExitCode: exitCode, Reason: reason,
					}},
				}},
			}
			ExpectWithOffset(1, k8sClient.Status().Update(ctx, pod)).To(Succeed())
		}

		BeforeEach(func() {
			source = repoWithDockerfile()
			registryHolds = &fakeCacheProbe{}
			reconciler = &BuildReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(),
				// Warning events are found with field selectors, which the
				// cache does not serve. k8sClient talks to the API server
				// directly, so it is the direct reader here.
				APIReader: k8sClient,
				GitProviders: func(*kitchenv1alpha1.Connection, string) (gitprovider.Provider, error) {
					return source, nil
				},
				CacheProbes: func([]byte, provider.RegistryTarget) (CacheProbe, error) {
					return registryHolds, nil
				},
			}

			kitchen := &kitchenv1alpha1.Kitchen{
				ObjectMeta: metav1.ObjectMeta{Name: KitchenSingletonName},
				Spec: kitchenv1alpha1.KitchenSpec{
					BaseDomain: "apps.example.com",
					TLS:        acmeTLS(),
				},
			}
			ensureSingleton(ctx, kitchen)

			creds := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "registry-creds", Namespace: namespace},
				Type:       corev1.SecretTypeDockerConfigJson,
				Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)},
			}
			Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, creds))).To(Succeed())

			registry := &kitchenv1alpha1.Connection{
				ObjectMeta: metav1.ObjectMeta{Name: "registry", Namespace: namespace},
				Spec: kitchenv1alpha1.ConnectionSpec{
					Provider:             "dockerRegistry",
					CredentialsSecretRef: kitchenv1alpha1.CredentialsReference{Name: "registry-creds"},
					Config:               &runtime.RawExtension{Raw: []byte(`{"url":"` + registryURL + `"}`)},
				},
			}
			Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, registry))).To(Succeed())

			gitCreds := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "gh-build-creds", Namespace: namespace},
				Data:       map[string][]byte{gitCredentialsTokenKey: []byte("gh-token")},
			}
			Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, gitCreds))).To(Succeed())

			// Detection reads the repository through the source Connection,
			// so a project that builds needs one that claims gitSource.
			gh := &kitchenv1alpha1.Connection{
				ObjectMeta: metav1.ObjectMeta{Name: "gh", Namespace: namespace},
				Spec: kitchenv1alpha1.ConnectionSpec{
					Provider:             "github",
					CredentialsSecretRef: kitchenv1alpha1.CredentialsReference{Name: "gh-build-creds"},
				},
			}
			Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, gh))).To(Succeed())
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "gh", Namespace: namespace}, gh)).To(Succeed())
			gh.Status.Capabilities = []kitchenv1alpha1.Capability{kitchenv1alpha1.CapabilityGitSource}
			Expect(k8sClient.Status().Update(ctx, gh)).To(Succeed())

			project := &kitchenv1alpha1.Project{
				ObjectMeta: metav1.ObjectMeta{Name: projectName, Namespace: namespace},
				Spec: kitchenv1alpha1.ProjectSpec{
					Source: kitchenv1alpha1.ProjectSourceSpec{Git: &kitchenv1alpha1.GitSourceSpec{
						ConnectionRef:    kitchenv1alpha1.LocalObjectReference{Name: "gh"},
						Repo:             "acme/shop",
						ProductionBranch: "main",
					}},
					Registry: &kitchenv1alpha1.RegistrySpec{
						ConnectionRef: kitchenv1alpha1.LocalObjectReference{Name: "registry"},
					},
					Env: []kitchenv1alpha1.EnvVar{
						{Name: "PUBLIC_API", Value: "https://api.example.com"},
					},
					Runtime: kitchenv1alpha1.RuntimeSpec{Port: 8080, Replicas: ptr.To(int32(2))},
				},
			}
			Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, project))).To(Succeed())

			build := &kitchenv1alpha1.Build{
				ObjectMeta: metav1.ObjectMeta{Name: buildName, Namespace: namespace},
				Spec: kitchenv1alpha1.BuildSpec{
					ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
					Git:        kitchenv1alpha1.GitRevision{SHA: sha, Branch: "main"},
				},
			}
			Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, build))).To(Succeed())
		})

		AfterEach(func() {
			// envtest runs no garbage collector: Jobs must be deleted with
			// background propagation (orphan, the default, leaves a finalizer
			// nobody clears) and Pods with no grace period (no kubelet will
			// ever confirm termination).
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: buildName + "-pod", Namespace: appNS}}
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0)))).To(Succeed())
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: buildName, Namespace: appNS}}
			Expect(client.IgnoreNotFound(
				k8sClient.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)))).To(Succeed())
			for _, obj := range []client.Object{
				&kitchenv1alpha1.Build{ObjectMeta: metav1.ObjectMeta{Name: buildName, Namespace: namespace}},
				&kitchenv1alpha1.Build{ObjectMeta: metav1.ObjectMeta{Name: "other-build", Namespace: namespace}},
				&kitchenv1alpha1.Release{ObjectMeta: metav1.ObjectMeta{Name: releaseName(projectName, sha), Namespace: namespace}},
				&kitchenv1alpha1.Environment{ObjectMeta: metav1.ObjectMeta{Name: projectName + "-production", Namespace: namespace}},
				&kitchenv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: projectName, Namespace: namespace}},
				&kitchenv1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "registry", Namespace: namespace}},
				&kitchenv1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "gh", Namespace: namespace}},
				&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "registry-creds", Namespace: namespace}},
				&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "gh-build-creds", Namespace: namespace}},
				&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kitchen-registry-registry", Namespace: appNS}},
				&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kitchen-git-gh", Namespace: appNS}},
				&kitchenv1alpha1.Kitchen{ObjectMeta: metav1.ObjectMeta{Name: KitchenSingletonName}},
			} {
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
			}
		})

		It("creates a buildkit job and marks the build running", func() {
			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			container := job.Spec.Template.Spec.Containers[0]
			Expect(container.Image).To(Equal(BuildkitImage))
			joined := strings.Join(container.Args, " ")
			// The context is the checkout the clone left on the pod's own
			// volume, not a git URL the builder resolves for itself (#425).
			Expect(joined).To(ContainSubstring("--local context=" + buildContextSourceDir))
			Expect(joined).To(ContainSubstring("vcs:revision=" + sha))
			Expect(joined).To(ContainSubstring("name=" + wantTag + ",push=true"))
			// Plain progress keeps the build log readable once the collector
			// has shipped it into ClickHouse.
			Expect(joined).To(ContainSubstring("--progress plain"))
			Expect(*job.Spec.BackoffLimit).To(Equal(int32(0)))
			// The finished pod has to outlive the last log flush.
			Expect(job.Spec.TTLSecondsAfterFinished).NotTo(BeNil())
			Expect(*job.Spec.TTLSecondsAfterFinished).To(Equal(int32(buildJobTTLSeconds)))
			Expect(job.Labels).To(HaveKeyWithValue(labelBuild, buildName))
			Expect(job.Spec.Template.Labels).To(HaveKeyWithValue(labelProject, projectName))

			synced := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "kitchen-registry-registry", Namespace: appNS}, synced)).To(Succeed())
			Expect(synced.Type).To(Equal(corev1.SecretTypeDockerConfigJson))

			// The project's source connection holds a token, so the build gets
			// it too — synced beside the registry credential and mounted into
			// the one container that fetches the commit.
			gitSynced := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "kitchen-git-gh", Namespace: appNS}, gitSynced)).To(Succeed())
			Expect(gitSynced.Labels).To(HaveKeyWithValue(labelManagedByKey, labelManagedByValue))
			Expect(gitSynced.Data).To(HaveKeyWithValue(gitCredentialsTokenKey, []byte("gh-token")))
			Expect(hasGitCredentialVolume(job.Spec.Template.Spec.Volumes, "kitchen-git-gh")).To(BeTrue())

			// And the builder never holds it: a session secret is addressed
			// by id from inside the build, so a Dockerfile could mount one
			// straight back out (#425).
			Expect(joined).NotTo(ContainSubstring("--secret"))
			Expect(mountsGitCredential(container.VolumeMounts)).To(BeFalse())

			clone := job.Spec.Template.Spec.InitContainers[0]
			Expect(clone.Name).To(Equal("clone"))
			Expect(clone.Image).To(Equal(GitCloneImage))
			Expect(mountsGitCredential(clone.VolumeMounts)).To(BeTrue())
			Expect(clone.Env).To(ContainElement(corev1.EnvVar{Name: "KITCHEN_GIT_SHA", Value: sha}))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
			Expect(build.Status.StartedAt).NotTo(BeNil())
		})

		It("exports the layer cache beside the image, and says the build had none to read", func() {
			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			joined := strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")
			Expect(joined).To(ContainSubstring("--export-cache type=registry,ref=" + wantCache))
			// image-manifest and oci-mediatypes are what a registry that
			// rejects BuildKit's own cache manifest will accept, and
			// ignore-error is what keeps one that rejects it anyway from
			// failing a build whose image is already pushed.
			Expect(joined).To(ContainSubstring("image-manifest=true,oci-mediatypes=true,ignore-error=true"))
			Expect(joined).To(ContainSubstring("mode=max"))
			// Nothing is there yet, and BuildKit says so at length when told
			// to import a cache that does not exist.
			Expect(joined).NotTo(ContainSubstring("--import-cache"))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Cache).NotTo(BeNil())
			Expect(build.Status.Cache.Enabled).To(BeTrue())
			Expect(build.Status.Cache.Warm).To(BeFalse())
			Expect(build.Status.Cache.Ref).To(Equal(wantCache))
			Expect(build.Status.Cache.Mode).To(Equal(kitchenv1alpha1.BuildCacheModeMax))
			Expect(build.Status.Cache.Message).To(ContainSubstring("nothing had been cached"))
		})

		It("imports the cache once the registry is holding one", func() {
			registryHolds.holds = map[string]bool{wantCache: true}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			joined := strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")
			Expect(joined).To(ContainSubstring("--import-cache type=registry,ref=" + wantCache))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Cache.Warm).To(BeTrue())
			Expect(build.Status.Cache.Message).To(BeEmpty())
		})

		It("stops exporting a cache the registry did not keep", func() {
			// The last build exported to this ref and the registry is not
			// holding it, which is what a registry that refuses the cache
			// manifest looks like from the outside — the export is told to
			// warn rather than fail, so nothing else says so.
			refused := &kitchenv1alpha1.Build{
				ObjectMeta: metav1.ObjectMeta{Name: "other-build", Namespace: namespace},
				Spec: kitchenv1alpha1.BuildSpec{
					ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
					Git:        kitchenv1alpha1.GitRevision{SHA: "0123456789abcdef0123", Branch: "main"},
				},
			}
			Expect(k8sClient.Create(ctx, refused)).To(Succeed())
			refused.Status.Phase = kitchenv1alpha1.BuildSucceeded
			refused.Status.Cache = &kitchenv1alpha1.BuildCacheStatus{Enabled: true, Ref: wantCache}
			Expect(k8sClient.Status().Update(ctx, refused)).To(Succeed())

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			joined := strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")
			Expect(joined).NotTo(ContainSubstring("cache"))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Cache.Enabled).To(BeFalse())
			Expect(build.Status.Cache.Message).To(ContainSubstring("did not keep the cache"))
		})

		It("builds from nothing when the platform turns caching off", func() {
			kitchen := &kitchenv1alpha1.Kitchen{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen)).To(Succeed())
			kitchen.Spec.Builds.Cache.Enabled = ptr.To(false)
			Expect(k8sClient.Update(ctx, kitchen)).To(Succeed())

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")).NotTo(ContainSubstring("cache"))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Cache.Enabled).To(BeFalse())
			// Off by choice is not a fault, and every commit does not need
			// telling about it.
			Expect(build.Status.Cache.Message).To(BeEmpty())
		})

		It("points the lifecycle at a cache image of its own", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Build.Strategy = kitchenv1alpha1.BuildStrategyBuildpacks
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			// The lifecycle cannot read BuildKit's cache manifest, so the two
			// formats never share a tag.
			Expect(job.Spec.Template.Spec.Containers[0].Args).To(
				ContainElement("-cache-image=" + registryURL + "/" + projectName + ":buildcache-cnb"))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Cache.Enabled).To(BeTrue())
			// The lifecycle has one cache image and no mode to choose.
			Expect(build.Status.Cache.Mode).To(BeEmpty())
		})

		It("runs the lifecycle for a project that asks for buildpacks", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Build.Strategy = kitchenv1alpha1.BuildStrategyBuildpacks
			project.Spec.Build.RootDirectory = monorepoRoot
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			pod := job.Spec.Template.Spec

			// The clone, then the lifecycle's four leading phases; the fifth
			// is the pod's own container, because it is the one that pushes.
			Expect(pod.InitContainers).To(HaveLen(5))
			clone := pod.InitContainers[0]
			Expect(clone.Image).To(Equal(GitCloneImage))
			// The repository and the commit are values, not script text: a
			// repository name is not constrained to shell-safe characters.
			Expect(clone.Env).To(ContainElement(corev1.EnvVar{
				Name: "KITCHEN_GIT_URL", Value: "https://github.com/acme/shop.git",
			}))
			Expect(clone.Env).To(ContainElement(corev1.EnvVar{Name: "KITCHEN_GIT_SHA", Value: sha}))
			Expect(strings.Join(clone.Command, " ")).NotTo(ContainSubstring("acme/shop"))

			Expect(phaseNames(pod.InitContainers[1:])).To(Equal(
				[]string{"analyzer", "detector", "restorer", "builder"}))

			Expect(pod.Containers).To(HaveLen(1))
			exporter := pod.Containers[0]
			Expect(exporter.Name).To(Equal("exporter"))
			Expect(exporter.Image).To(Equal(BuildpacksBuilderImage))
			Expect(exporter.Command).To(Equal([]string{"/cnb/lifecycle/exporter"}))
			Expect(exporter.Args).To(ContainElement("-app=/workspace/source/apps/shop"))
			Expect(exporter.Args).To(ContainElement("-report=/dev/termination-log"))
			Expect(exporter.Args[len(exporter.Args)-1]).To(Equal(wantTag))
			Expect(exporter.Env).To(ContainElement(corev1.EnvVar{Name: "DOCKER_CONFIG", Value: dockerConfigDir}))
			// The lifecycle has no default platform API, and will not start
			// without being told one — in any of its phases.
			for _, phase := range append(pod.InitContainers[1:], exporter) {
				Expect(phase.Env).To(ContainElement(corev1.EnvVar{
					Name: "CNB_PLATFORM_API", Value: BuildpacksPlatformAPI,
				}), phase.Name)
			}

			// The two phases that run buildpacks read their configuration
			// out of a platform directory, because a variable on the
			// container never reaches a buildpack (#468). It is a ConfigMap
			// beside the Job, owned by it so the build's TTL takes it away.
			for _, phase := range pod.InitContainers[1:] {
				mounted := phase.Name == "detector" || phase.Name == "builder"
				matcher := ContainElement(HaveField("Name", volumePlatformEnv))
				if !mounted {
					Expect(phase.VolumeMounts).NotTo(matcher, phase.Name)
					continue
				}
				Expect(phase.VolumeMounts).To(matcher, phase.Name)
				Expect(phase.Args).To(ContainElement("-platform="+buildpacksPlatformDir), phase.Name)
			}
			Expect(exporter.VolumeMounts).NotTo(ContainElement(HaveField("Name", volumePlatformEnv)))
			files := &corev1.ConfigMap{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Namespace: jobKey.Namespace, Name: buildPlatformEnvName(jobKey.Name),
			}, files)).To(Succeed())
			Expect(files.OwnerReferences).To(HaveLen(1))
			Expect(files.OwnerReferences[0].Name).To(Equal(job.Name))
			Expect(files.OwnerReferences[0].UID).To(Equal(job.UID))

			// The lifecycle needs none of the privileges BuildKit does: it
			// enters as the builder image's own unprivileged user and stays
			// there.
			Expect(pod.SecurityContext).NotTo(BeNil())
			Expect(*pod.SecurityContext.RunAsUser).To(Equal(cnbUID))
			Expect(*pod.SecurityContext.RunAsGroup).To(Equal(cnbGID))
			Expect(job.Spec.Template.Annotations).To(BeEmpty())
			Expect(job.Spec.Template.Labels).To(HaveKeyWithValue(labelBuild, buildName))
		})

		It("falls back to the platform's default strategy when the project is on auto", func() {
			kitchen := &kitchenv1alpha1.Kitchen{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen)).To(Succeed())
			kitchen.Spec.Builds.DefaultStrategy = kitchenv1alpha1.BuildStrategyBuildpacks
			Expect(k8sClient.Update(ctx, kitchen)).To(Succeed())

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal(BuildpacksBuilderImage))
		})

		It("detects the framework and builds it with buildpacks", func() {
			source = &fakeSource{files: map[string]string{
				"package.json": `{"dependencies":{"next":"15.0.0"},"scripts":{"build":"next build"}}`,
			}}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal(BuildpacksBuilderImage))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.DetectedFramework).To(Equal(framework.NextJS))
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
		})

		It("builds a pnpm repository on the builder that has a pnpm buildpack", func() {
			source = &fakeSource{files: map[string]string{
				"package.json":   `{"dependencies":{"nuxt":"3.14.0"},"scripts":{"build":"nuxt build"}}`,
				"pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
			}}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			pod := job.Spec.Template.Spec

			// No Paketo builder carries a pnpm buildpack, so one would run
			// `npm install` against a lockfile npm never wrote (#568).
			for _, phase := range append(pod.InitContainers[1:], pod.Containers...) {
				Expect(phase.Image).To(Equal(HerokuBuilderImage), phase.Name)
			}
			// The pod's user follows the builder: Heroku's enters as
			// 1000:1000 where Paketo's enters as 1001:1000, and a lifecycle
			// that cannot setuid to its own user dies before it starts.
			Expect(*pod.SecurityContext.RunAsUser).To(Equal(herokuUID))
			Expect(*pod.SecurityContext.RunAsGroup).To(Equal(herokuGID))
			// The clone runs as the same user for the reason it always
			// does: the buildpacks write into the directory it checked out.
			Expect(pod.InitContainers[0].Image).To(Equal(GitCloneImage))

			// Heroku's buildpack reads package.json for the package manager,
			// the Node version and the build script, so the only thing in
			// the platform directory is the platform's own heap cap.
			files := &corev1.ConfigMap{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Namespace: jobKey.Namespace, Name: buildPlatformEnvName(jobKey.Name),
			}, files)).To(Succeed())
			Expect(files.Data).To(HaveKey("NODE_OPTIONS"))
			for key := range files.Data {
				Expect(key).NotTo(HavePrefix("BP_"), "Heroku's builder reads no BP_ variable")
			}

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.DetectedFramework).To(Equal(framework.Nuxt))
			// The lockfile was honoured, so nothing is said about it.
			Expect(meta.FindStatusCondition(build.Status.Conditions, condLockfileHonoured)).To(BeNil())
		})

		It("says so when the builder that can serve a front-end cannot read its lockfile", func() {
			source = &fakeSource{files: map[string]string{
				"package.json":   `{"devDependencies":{"vite":"5.4.0"},"scripts":{"build":"vite build"}}`,
				"pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
			}}

			reconcileOnce()

			// A Vite bundle is served by a Paketo web-server buildpack that
			// has no equivalent in the other builder, so it stays where it
			// is — and gets npm's resolution of package.json rather than
			// what its lockfile pins.
			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal(BuildpacksBuilderImage))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning),
				"the build still runs: this is what those repositories have always got")
			cond := meta.FindStatusCondition(build.Status.Conditions, condLockfileHonoured)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(reasonNoLockfileBuildpack))
			Expect(cond.Message).To(ContainSubstring("pnpm"))
		})

		It("keeps letting a Dockerfile win, and says that is what it found", func() {
			source = &fakeSource{files: map[string]string{
				"Dockerfile":   "FROM scratch\n",
				"package.json": `{"dependencies":{"next":"15.0.0"}}`,
			}}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal(BuildkitImage))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.DetectedFramework).To(Equal(framework.Dockerfile))
		})

		It("tells the lifecycle how to serve a single-page application", func() {
			source = &fakeSource{files: map[string]string{
				"package.json": `{"devDependencies":{"vite":"5.4.0"},"scripts":{"build":"vite build"}}`,
				"index.html":   "<!doctype html>",
			}}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(job.Spec.Template.Spec.Containers[0].Image).To(Equal(BuildpacksBuilderImage))

			// Without these the lifecycle builds an image with nothing to
			// start: a Vite project has no server of its own. They are
			// asserted on the platform directory rather than on the phase
			// containers because that is the only place a buildpack reads
			// them from — the same assertion made against the container env
			// passed for months while nothing was delivered (#468).
			files := &corev1.ConfigMap{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Namespace: jobKey.Namespace, Name: buildPlatformEnvName(jobKey.Name),
			}, files)).To(Succeed())
			Expect(files.Data).To(HaveKeyWithValue("BP_WEB_SERVER", "nginx"))
			Expect(files.Data).To(HaveKeyWithValue("BP_WEB_SERVER_ROOT", "dist"))
			Expect(files.Data).To(HaveKeyWithValue("BP_NODE_RUN_SCRIPTS", "build"))
		})

		It("detects from the project's root directory in a monorepo", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Build.RootDirectory = monorepoRoot
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			source = &fakeSource{files: map[string]string{
				// The repository root looks like nothing at all; only the
				// project's own directory says what it is.
				"README.md":              "# monorepo",
				"apps/shop/package.json": `{"dependencies":{"nuxt":"3.14.0"}}`,
			}}

			reconcileOnce()

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.DetectedFramework).To(Equal(framework.Nuxt))
		})

		// A monorepo is the shape that sets a root directory and a Dockerfile
		// path at once, and it is where the two strategies had nothing saying
		// they meant the same thing by the first of them. They do: the root
		// directory is the build root, everything the project declares is
		// relative to it, and the two reach that by different routes.
		It("builds the Dockerfile the root directory contains, not the repository's own", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Build.RootDirectory = monorepoRoot
			project.Spec.Build.DockerfilePath = monorepoDockerfile
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			source = &fakeSource{files: map[string]string{
				// The repository has a Dockerfile of its own at the top. It
				// is not this project's, and nothing about this build may
				// reach it.
				"Dockerfile":                       "FROM scratch\n",
				"apps/shop/docker/prod.Dockerfile": "FROM scratch\n",
			}}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			container := job.Spec.Template.Spec.Containers[0]
			Expect(container.Image).To(Equal(BuildkitImage))
			joined := strings.Join(container.Args, " ")
			// The build root is the directory of the checkout the context
			// names, which is what makes BuildKit's context that directory
			// rather than the repository.
			Expect(joined).To(ContainSubstring(
				"--local context=" + buildContextSourceDir + "/apps/shop "))
			// And the Dockerfile is named relative to it — never joined onto
			// it a second time, which would ask for apps/shop/apps/shop.
			Expect(joined).To(ContainSubstring(
				"--local dockerfile=" + buildContextSourceDir + "/apps/shop/docker "))
			Expect(joined).To(ContainSubstring("--opt filename=prod.Dockerfile"))
			Expect(joined).NotTo(ContainSubstring("apps/shop/apps/shop"))
		})

		It("points the lifecycle at the same directory the container build gets", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Build.Strategy = kitchenv1alpha1.BuildStrategyBuildpacks
			project.Spec.Build.RootDirectory = monorepoRoot
			// Set, and beside the point: this strategy has no build file. It
			// is here because a project that moves between the two keeps both
			// settings, and the root directory has to mean the same thing on
			// either side of that move.
			project.Spec.Build.DockerfilePath = monorepoDockerfile
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			source = &fakeSource{files: map[string]string{
				"Dockerfile":             "FROM scratch\n",
				"apps/shop/package.json": `{"dependencies":{"nuxt":"3.14.0"}}`,
			}}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			pod := job.Spec.Template.Spec
			// The clone fetches the commit, whole — the lifecycle only ever
			// builds a directory that is already on disk — and the build root
			// is which directory that is.
			Expect(pod.InitContainers[0].Env).To(ContainElement(corev1.EnvVar{
				Name: "KITCHEN_SOURCE_DIR", Value: "/workspace/source",
			}))
			creator := pod.Containers[0]
			Expect(creator.Image).To(Equal(BuildpacksBuilderImage))
			Expect(creator.Args).To(ContainElement("-app=/workspace/source/apps/shop"))
			Expect(strings.Join(creator.Args, " ")).NotTo(ContainSubstring("prod.Dockerfile"))
		})

		// The stage of a multi-stage Dockerfile is the one build input whose
		// absence produces a *working* image of the wrong thing, so the two
		// things that can go wrong with it are both tested here: it reaches
		// the builder, and it is refused where it cannot.
		It("ships the stage the project named, not the file's last one", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Build.Strategy = kitchenv1alpha1.BuildStrategyDockerfile
			project.Spec.Build.DockerfileTarget = stageWeb
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			source = &fakeSource{files: map[string]string{
				"Dockerfile": "FROM node AS build\nFROM nginx AS web\nFROM node AS test\n",
			}}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")).
				To(ContainSubstring("target=" + stageWeb))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			// Recorded on the build, because the project's setting moves and
			// what this build produced does not.
			Expect(build.Status.DockerfileTarget).To(Equal(stageWeb))
		})

		It("asks for no target at all when the project named none", func() {
			source = &fakeSource{files: map[string]string{"Dockerfile": "FROM scratch\n"}}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			// `target=` with nothing after it is not the same request as no
			// target, so the option is absent rather than empty.
			Expect(strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")).
				NotTo(ContainSubstring("target="))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.DockerfileTarget).To(BeEmpty())
		})

		It("takes the stage the commit's own file names over the project's", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Build.Strategy = kitchenv1alpha1.BuildStrategyDockerfile
			project.Spec.Build.DockerfileTarget = stageWeb
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			source = &fakeSource{files: map[string]string{
				"Dockerfile":   "FROM node AS web\nFROM node AS worker\n",
				"kitchen.json": `{"build": {"dockerfileTarget": "worker"}}`,
			}}

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(strings.Join(job.Spec.Template.Spec.Containers[0].Args, " ")).
				To(ContainSubstring("target=worker"))

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.DockerfileTarget).To(Equal("worker"))
			Expect(build.Status.Config.Declares()).To(ContainElement("build.dockerfileTarget"))
		})

		// The lifecycle has no stages, so a target it was handed could only be
		// ignored — and an ignored target is the successful build of the wrong
		// artifact the setting exists to stop.
		It("refuses to build a buildpacks commit that named a Dockerfile stage", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Build.Strategy = kitchenv1alpha1.BuildStrategyBuildpacks
			project.Spec.Build.DockerfileTarget = stageWeb
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			source = &fakeSource{files: map[string]string{"package.json": `{"dependencies":{"nuxt":"3.14.0"}}`}}

			reconcileOnce()

			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, jobKey, &batchv1.Job{}))).To(BeTrue())

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
			ready := meta.FindStatusCondition(build.Status.Conditions, condReady)
			Expect(ready).NotTo(BeNil())
			Expect(ready.Reason).To(Equal(reasonTargetNotSupported))
			Expect(ready.Message).To(ContainSubstring("buildpacks"))
			Expect(ready.Message).To(ContainSubstring(stageWeb))
		})

		It("fails with a sentence of its own when there is nothing to detect", func() {
			source = &fakeSource{files: map[string]string{"README.md": "# nothing to build"}}

			reconcileOnce()

			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, jobKey, &batchv1.Job{}))).To(BeTrue())

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
			ready := meta.FindStatusCondition(build.Status.Conditions, condReady)
			Expect(ready).NotTo(BeNil())
			Expect(ready.Reason).To(Equal(reasonFrameworkNotDetected))
			Expect(ready.Message).To(ContainSubstring("no Dockerfile and no framework detected"))
		})

		// A workload's build takes the project's own three strategies, and
		// defaults to the same one (#305). The monorepo this exists for is a
		// service with a Dockerfile beside one without: both build, and
		// neither has to say which builder it is.
		Describe("a workload that names no strategy", func() {
			declareWorkloads := func(workloads ...kitchenv1alpha1.ProcessSpec) {
				GinkgoHelper()
				project := &kitchenv1alpha1.Project{}
				Expect(k8sClient.Get(ctx,
					types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
				project.Spec.Processes = workloads
				Expect(k8sClient.Update(ctx, project)).To(Succeed())
				for _, workload := range workloads {
					name := workloadJobName(buildName, workload.Name)
					DeferCleanup(func() {
						job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: appNS}}
						Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, job,
							client.PropagationPolicy(metav1.DeletePropagationBackground)))).To(Succeed())
					})
				}
			}

			It("builds each one as its own directory turns out to be", func() {
				declareWorkloads(
					kitchenv1alpha1.ProcessSpec{
						Name: "api", Type: kitchenv1alpha1.ProcessService, Port: 8080,
						Build: &kitchenv1alpha1.ProcessBuildSpec{RootDirectory: "services/api"},
					},
					kitchenv1alpha1.ProcessSpec{
						Name: "worker", Type: kitchenv1alpha1.ProcessWorker,
						Build: &kitchenv1alpha1.ProcessBuildSpec{RootDirectory: "services/worker"},
					},
					// An explicit strategy asks detection nothing, which is
					// what keeps a declaration written before any of this
					// building exactly as it did — this directory says
					// nothing about itself and is built all the same.
					kitchenv1alpha1.ProcessSpec{
						Name: "reports", Type: kitchenv1alpha1.ProcessWorker,
						Build: &kitchenv1alpha1.ProcessBuildSpec{
							Strategy:      kitchenv1alpha1.BuildStrategyBuildpacks,
							RootDirectory: "services/reports",
						},
					},
				)
				source = &fakeSource{files: map[string]string{
					"Dockerfile":                       "FROM scratch\n",
					"services/api/Dockerfile":          "FROM scratch\n",
					"services/worker/requirements.txt": "flask\n",
					"services/reports/README.md":       "# nothing detection knows",
				}}

				reconcileOnce()

				api := &batchv1.Job{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: workloadJobName(buildName, "api"), Namespace: appNS}, api)).To(Succeed())
				Expect(api.Spec.Template.Spec.Containers[0].Image).To(Equal(BuildkitImage))

				worker := &batchv1.Job{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: workloadJobName(buildName, "worker"), Namespace: appNS}, worker)).To(Succeed())
				Expect(worker.Spec.Template.Spec.Containers[0].Image).To(Equal(BuildpacksBuilderImage))
				// The lifecycle is pointed at the workload's own directory,
				// which is what detection read.
				Expect(worker.Spec.Template.Spec.Containers[0].Args).
					To(ContainElement("-app=/workspace/source/services/worker"))

				reports := &batchv1.Job{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: workloadJobName(buildName, "reports"), Namespace: appNS}, reports)).To(Succeed())
				Expect(reports.Spec.Template.Spec.Containers[0].Image).To(Equal(BuildpacksBuilderImage))

				// What each workload's `auto` turned out to be is recorded on
				// its own row: a unit is several directories, and the Build's
				// own detectedFramework is the project's image alone.
				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
				Expect(build.Status.DetectedFramework).To(Equal(framework.Dockerfile))
				detected := map[string]string{}
				for _, workload := range build.Status.Workloads {
					detected[workload.Name] = workload.DetectedFramework
				}
				Expect(detected).To(HaveKeyWithValue("api", framework.Dockerfile))
				Expect(detected).To(HaveKeyWithValue("worker", framework.Python))
				// It named its strategy, so nothing was detected for it.
				Expect(detected).To(HaveKeyWithValue("reports", ""))
			})

			It("fails naming the workload when its directory is neither", func() {
				declareWorkloads(kitchenv1alpha1.ProcessSpec{
					Name: "worker", Type: kitchenv1alpha1.ProcessWorker,
					Build: &kitchenv1alpha1.ProcessBuildSpec{RootDirectory: "services/worker"},
				})
				source = &fakeSource{files: map[string]string{
					"Dockerfile":                "FROM scratch\n",
					"services/worker/README.md": "# nothing to build",
				}}

				reconcileOnce()

				// The whole unit is refused before anything is created: a
				// release is all of it or none.
				Expect(apierrors.IsNotFound(k8sClient.Get(ctx, jobKey, &batchv1.Job{}))).To(BeTrue())
				Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{
					Name: workloadJobName(buildName, "worker"), Namespace: appNS}, &batchv1.Job{}))).To(BeTrue())

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
				ready := meta.FindStatusCondition(build.Status.Conditions, condReady)
				Expect(ready).NotTo(BeNil())
				Expect(ready.Reason).To(Equal(reasonFrameworkNotDetected))
				// Which workload, the file it looked for, and the setting
				// that would settle it — a sentence about "the repository"
				// beside four directories is not an answer.
				Expect(ready.Message).To(ContainSubstring(`workload "worker"`))
				Expect(ready.Message).To(ContainSubstring("services/worker/Dockerfile"))
				Expect(ready.Message).To(ContainSubstring("build.strategy"))
			})
		})

		It("fails saying so when the repository itself cannot be read", func() {
			// Not a root directory one level off: the repository is not
			// there, or this connection's credential may not see it. The two
			// are the same 404 one layer apart, and this used to be reported
			// as the other one.
			source = &fakeSource{unreadable: true}

			reconcileOnce()

			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, jobKey, &batchv1.Job{}))).To(BeTrue())

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
			ready := meta.FindStatusCondition(build.Status.Conditions, condReady)
			Expect(ready).NotTo(BeNil())
			Expect(ready.Reason).To(Equal(reasonRepositoryUnreadable))
			Expect(ready.Message).To(ContainSubstring("the credential cannot see it"))
			Expect(ready.Message).NotTo(ContainSubstring("directory"))
		})

		It("keeps the build queued while the repository cannot be read", func() {
			source = &fakeSource{err: errors.New("502 Bad Gateway")}

			result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: buildKey})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))

			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, jobKey, &batchv1.Job{}))).To(BeTrue())

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			// Nothing about the commit caused this, so the commit is not
			// failed for it.
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildQueued))
			ready := meta.FindStatusCondition(build.Status.Conditions, condReady)
			Expect(ready).NotTo(BeNil())
			Expect(ready.Reason).To(Equal(reasonSourceUnreadable))
		})

		It("gives the release the detected framework's port when the project names none", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Runtime.Port = 0
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			source = &fakeSource{files: map[string]string{"go.mod": "module shop\n"}}

			reconcileOnce()
			completeJob()
			createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
			reconcileOnce()

			release := &kitchenv1alpha1.Release{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name: releaseName(projectName, sha), Namespace: namespace,
			}, release)).To(Succeed())
			// A Go service is conventionally on 8080, and PORT is set to
			// whatever the snapshot says.
			Expect(release.Spec.ConfigSnapshot.Runtime.Port).To(Equal(int32(8080)))
		})

		It("records the digest the lifecycle reports", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Build.Strategy = kitchenv1alpha1.BuildStrategyBuildpacks
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			reconcileOnce()
			completeJob()
			// The CNB lifecycle's report is TOML, where BuildKit's metadata
			// is JSON. Both land in the same termination message.
			createBuildPod("[image]\n  tags = [\"" + wantTag + "\"]\n  digest = \"sha256:cafed00d\"\n")
			reconcileOnce()

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildSucceeded))
			Expect(build.Status.Image).To(Equal(wantTag + "@sha256:cafed00d"))
		})

		It("records the digest, creates a release and promotes production on success", func() {
			reconcileOnce()
			completeJob()
			createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
			reconcileOnce()

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildSucceeded))
			Expect(build.Status.Image).To(Equal(wantTag + "@sha256:feedface"))
			Expect(build.Status.CompletedAt).NotTo(BeNil())

			release := &kitchenv1alpha1.Release{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: releaseName(projectName, sha), Namespace: namespace}, release)).To(Succeed())
			Expect(release.Spec.Image).To(Equal(wantTag + "@sha256:feedface"))
			Expect(release.Spec.BuildRef.Name).To(Equal(buildName))
			Expect(release.Spec.ConfigSnapshot.Env).To(HaveLen(1), "snapshot should freeze the project env")
			Expect(release.Spec.ConfigSnapshot.Runtime.Port).To(Equal(int32(8080)))

			env := &kitchenv1alpha1.Environment{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName + "-production", Namespace: namespace}, env)).To(Succeed())
			Expect(env.Spec.Type).To(Equal(kitchenv1alpha1.EnvironmentProduction))
			Expect(env.Spec.ReleaseRef.Name).To(Equal(release.Name))
		})

		It("records how the replaced release stopped being current", func() {
			// Production already runs an older release when this build lands.
			env := &kitchenv1alpha1.Environment{
				ObjectMeta: metav1.ObjectMeta{Name: projectName + "-production", Namespace: namespace},
				Spec: kitchenv1alpha1.EnvironmentSpec{
					ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
					Type:       kitchenv1alpha1.EnvironmentProduction,
					ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: projectName + "-rel-previous"},
				},
			}
			Expect(k8sClient.Create(ctx, env)).To(Succeed())

			reconcileOnce()
			completeJob()
			createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
			reconcileOnce()

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName + "-production", Namespace: namespace}, env)).To(Succeed())
			Expect(env.Spec.ReleaseRef.Name).To(Equal(releaseName(projectName, sha)))
			Expect(env.Status.History).To(HaveLen(1))
			entry := env.Status.History[0]
			Expect(entry.Release).To(Equal(projectName + "-rel-previous"))
			Expect(entry.Reason).To(Equal(kitchenv1alpha1.ReleaseMovePromoted))
			Expect(entry.By).To(Equal(buildName), "the promoting build is the mover")
			Expect(entry.To.Time).NotTo(BeZero())
		})

		// Issue #660. A commit's Release is named after the commit and cannot
		// be edited, so a second build of a commit used to push an image that
		// nothing deployed. These seed the Release an earlier build of the same
		// commit cut, and then let the fixture build finish into an image.
		Describe("a commit that already has a release", func() {
			commitRelease := releaseName(projectName, sha)
			builtImage := wantTag + "@sha256:feedface"
			earlierImage := wantTag + "@sha256:0dd5ea1ed"
			productionKey := types.NamespacedName{Name: projectName + "-production", Namespace: namespace}
			previewKey := types.NamespacedName{Name: projectName + "-pr-7", Namespace: namespace}

			// builtSpec is the Release the fixture build freezes, read once
			// its job exists: the image it is about to report, and the
			// project's settings as they stand. A seeded Release with this
			// content is what an earlier build of the same commit, with the
			// same outcome and the same settings, would have cut.
			builtSpec := func() kitchenv1alpha1.ReleaseSpec {
				GinkgoHelper()
				project := &kitchenv1alpha1.Project{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				snapshot, err := ConfigSnapshotFor(project, build)
				Expect(err).NotTo(HaveOccurred())
				return kitchenv1alpha1.ReleaseSpec{
					ProjectRef:     kitchenv1alpha1.LocalObjectReference{Name: projectName},
					BuildRef:       kitchenv1alpha1.LocalObjectReference{Name: buildName},
					Image:          builtImage,
					Strategy:       build.Status.Strategy,
					ConfigSnapshot: snapshot,
				}
			}

			rebuiltName := func(spec kitchenv1alpha1.ReleaseSpec) string {
				GinkgoHelper()
				name, err := RebuiltReleaseName(projectName, sha, spec)
				Expect(err).NotTo(HaveOccurred())
				return name
			}

			seedRelease := func(name, builtBy string, spec kitchenv1alpha1.ReleaseSpec) {
				GinkgoHelper()
				spec.BuildRef = kitchenv1alpha1.LocalObjectReference{Name: builtBy}
				Expect(k8sClient.Create(ctx, &kitchenv1alpha1.Release{
					ObjectMeta: metav1.ObjectMeta{
						Name: name, Namespace: namespace,
						Labels: map[string]string{labelProject: projectName},
					},
					Spec: spec,
				})).To(Succeed())
			}

			withImage := func(spec kitchenv1alpha1.ReleaseSpec, image string) kitchenv1alpha1.ReleaseSpec {
				spec.Image = image
				return spec
			}

			seedEnvironment := func(key types.NamespacedName, release string, preview bool) {
				GinkgoHelper()
				env := &kitchenv1alpha1.Environment{
					ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: namespace},
					Spec: kitchenv1alpha1.EnvironmentSpec{
						ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
						Type:       kitchenv1alpha1.EnvironmentProduction,
						ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: release},
					},
				}
				if preview {
					env.Spec.Type = kitchenv1alpha1.EnvironmentPreview
					env.Spec.Preview = &kitchenv1alpha1.PreviewInfo{PullRequest: 7, Branch: "feat/checkout"}
				}
				Expect(k8sClient.Create(ctx, env)).To(Succeed())
			}

			releaseOn := func(key types.NamespacedName) string {
				GinkgoHelper()
				env := &kitchenv1alpha1.Environment{}
				Expect(k8sClient.Get(ctx, key, env)).To(Succeed())
				return env.Spec.ReleaseRef.Name
			}

			// projectReleases is every Release of the project, by name: the
			// whole list, so that "no new release" is an assertion about
			// everything there is rather than about one name's absence.
			projectReleases := func() []string {
				GinkgoHelper()
				list := &kitchenv1alpha1.ReleaseList{}
				Expect(k8sClient.List(ctx, list, client.InNamespace(namespace))).To(Succeed())
				names := []string{}
				for i := range list.Items {
					if list.Items[i].Spec.ProjectRef.Name == projectName {
						names = append(names, list.Items[i].Name)
					}
				}
				sort.Strings(names)
				return names
			}

			sorted := func(names ...string) []string {
				sort.Strings(names)
				return names
			}

			// buildStarts runs the build to its job and answers what it will
			// freeze; buildFinishes lets the job report the image.
			buildStarts := func() kitchenv1alpha1.ReleaseSpec {
				GinkgoHelper()
				reconcileOnce()
				return builtSpec()
			}
			buildFinishes := func() {
				GinkgoHelper()
				completeJob()
				createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
				reconcileOnce()
			}

			BeforeEach(func() {
				// Every Release of the project goes, whoever cut it: a
				// rebuilt one left behind is a Release the next spec's build
				// would find and reuse.
				DeferCleanup(func() {
					list := &kitchenv1alpha1.ReleaseList{}
					Expect(k8sClient.List(ctx, list, client.InNamespace(namespace))).To(Succeed())
					for i := range list.Items {
						if list.Items[i].Spec.ProjectRef.Name == projectName {
							Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &list.Items[i]))).To(Succeed())
						}
					}
					Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &kitchenv1alpha1.Environment{
						ObjectMeta: metav1.ObjectMeta{Name: previewKey.Name, Namespace: namespace},
					}))).To(Succeed())
				})
			})

			It("moves the environment to a release of its own when the rebuild pushed a different image", func() {
				spec := buildStarts()
				rebuilt := rebuiltName(spec)
				seedRelease(commitRelease, "bldshop-bld-earlier", withImage(spec, earlierImage))
				seedEnvironment(productionKey, commitRelease, false)

				buildFinishes()

				Expect(projectReleases()).To(Equal(sorted(commitRelease, rebuilt)))
				Expect(releaseOn(productionKey)).To(Equal(rebuilt))

				release := &kitchenv1alpha1.Release{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: rebuilt, Namespace: namespace}, release)).To(Succeed())
				Expect(release.Spec.Image).To(Equal(builtImage))
				Expect(release.Spec.BuildRef.Name).To(Equal(buildName),
					"the evidence a gate reads is the build that pushed this image")

				earlier := &kitchenv1alpha1.Release{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: commitRelease, Namespace: namespace}, earlier)).To(Succeed())
				Expect(earlier.Spec.Image).To(Equal(earlierImage), "the earlier release still says what it deployed")

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Release).To(Equal(rebuilt))
			})

			It("cuts no release when the rebuild froze the same image and the same settings", func() {
				spec := buildStarts()
				seedRelease(commitRelease, "bldshop-bld-earlier", spec)
				seedEnvironment(productionKey, commitRelease, false)

				buildFinishes()

				Expect(projectReleases()).To(Equal([]string{commitRelease}))
				Expect(releaseOn(productionKey)).To(Equal(commitRelease))
				env := &kitchenv1alpha1.Environment{}
				Expect(k8sClient.Get(ctx, productionKey, env)).To(Succeed())
				Expect(env.Status.History).To(BeEmpty(), "nothing moved, so nothing is recorded as having moved")

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Release).To(Equal(commitRelease))
			})

			It("deploys today's settings when the rebuild pushed the same image after a setting changed", func() {
				// The commit's release froze the project as it was; the
				// project has moved on since, and this build freezes it as it
				// is now.
				spec := buildStarts()
				earlier := spec
				earlier.ConfigSnapshot = *spec.ConfigSnapshot.DeepCopy()
				earlier.ConfigSnapshot.Env = []kitchenv1alpha1.EnvVar{{Name: "PUBLIC_API", Value: "https://api-v1.example.com"}}
				rebuilt := rebuiltName(spec)
				Expect(rebuilt).NotTo(Equal(rebuiltName(earlier)), "the settings are part of what a rebuilt release is named after")
				seedRelease(commitRelease, "bldshop-bld-earlier", earlier)
				seedEnvironment(productionKey, commitRelease, false)

				buildFinishes()

				Expect(projectReleases()).To(Equal(sorted(commitRelease, rebuilt)))
				Expect(releaseOn(productionKey)).To(Equal(rebuilt))
				release := &kitchenv1alpha1.Release{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: rebuilt, Namespace: namespace}, release)).To(Succeed())
				Expect(release.Spec.Image).To(Equal(builtImage), "the image is the same; the settings are what moved")
				Expect(release.Spec.ConfigSnapshot.Env).To(ContainElement(
					kitchenv1alpha1.EnvVar{Name: "PUBLIC_API", Value: "https://api.example.com"}))
			})

			It("never sends a redeployed environment back to the commit's older settings", func() {
				// The commit's release froze the settings as they were; a
				// redeploy since cut a -cfg- release of the same image with
				// today's, and the environment runs that. Rebuilding the
				// commit into the same image deploys today's settings again —
				// as a -b- release of the same content as the redeploy's,
				// whose fingerprint is taken differently by design — and does
				// not route the commit's release with the old ones.
				spec := buildStarts()
				earlier := spec
				earlier.ConfigSnapshot = *spec.ConfigSnapshot.DeepCopy()
				earlier.ConfigSnapshot.Env = []kitchenv1alpha1.EnvVar{{Name: "PUBLIC_API", Value: "https://api-v1.example.com"}}
				seedRelease(commitRelease, "bldshop-bld-earlier", earlier)
				redeployed, err := RedeployReleaseName(commitRelease, rebuildContent(spec))
				Expect(err).NotTo(HaveOccurred())
				seedRelease(redeployed, "bldshop-bld-earlier", spec)
				seedEnvironment(productionKey, redeployed, false)
				rebuilt := rebuiltName(spec)

				buildFinishes()

				Expect(releaseOn(productionKey)).To(Equal(rebuilt))
				Expect(projectReleases()).To(Equal(sorted(commitRelease, redeployed, rebuilt)))
				release := &kitchenv1alpha1.Release{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: rebuilt, Namespace: namespace}, release)).To(Succeed())
				Expect(release.Spec.ConfigSnapshot.Env).To(ContainElement(
					kitchenv1alpha1.EnvVar{Name: "PUBLIC_API", Value: "https://api.example.com"}))
			})

			It("reuses a release an earlier rebuild already cut for the same content", func() {
				spec := buildStarts()
				rebuilt := rebuiltName(spec)
				seedRelease(commitRelease, "bldshop-bld-earlier", withImage(spec, earlierImage))
				seedRelease(rebuilt, "bldshop-bld-rebuilt", spec)
				seedEnvironment(productionKey, rebuilt, false)

				buildFinishes()

				Expect(projectReleases()).To(Equal(sorted(commitRelease, rebuilt)))
				Expect(releaseOn(productionKey)).To(Equal(rebuilt))
			})

			It("reuses a rebuilt release once retention has taken the commit's own", func() {
				spec := buildStarts()
				rebuilt := rebuiltName(spec)
				seedRelease(rebuilt, "bldshop-bld-rebuilt", spec)
				seedEnvironment(productionKey, rebuilt, false)

				buildFinishes()

				Expect(projectReleases()).To(Equal([]string{rebuilt}),
					"a commit's name taken afresh would be a second release of the same content")
				Expect(releaseOn(productionKey)).To(Equal(rebuilt))
			})

			It("compares against the commit's release even when the cache has not seen it yet", func() {
				// Two builds of one commit finishing back to back: the first
				// one's Release is in the API server and not yet in the
				// cache. The cache never sees it here, and the direct read
				// misses it once as well — a create racing the other build's
				// — so the create finds the name taken and the decision has to
				// be taken again against what is there.
				reconciler.Client = &hidingClient{Client: k8sClient, release: commitRelease}
				reconciler.APIReader = &hidingReader{Reader: k8sClient, release: commitRelease, misses: 1}

				spec := buildStarts()
				rebuilt := rebuiltName(spec)
				seedRelease(commitRelease, "bldshop-bld-earlier", withImage(spec, earlierImage))
				seedEnvironment(productionKey, commitRelease, false)

				buildFinishes()

				Expect(releaseOn(productionKey)).To(Equal(rebuilt),
					"a release whose content was never compared must not be routed")
				Expect(projectReleases()).To(Equal(sorted(commitRelease, rebuilt)))
				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Release).To(Equal(rebuilt))
			})

			It("moves production off a preview's release of the same commit when it built a different image", func() {
				// The pull request's build cut the commit's release; merging it
				// fast-forward builds the same commit on the production branch.
				spec := buildStarts()
				rebuilt := rebuiltName(spec)
				seedRelease(commitRelease, "bldshop-bld-preview", withImage(spec, earlierImage))
				seedEnvironment(previewKey, commitRelease, true)

				buildFinishes()

				Expect(projectReleases()).To(Equal(sorted(commitRelease, rebuilt)))
				Expect(releaseOn(productionKey)).To(Equal(rebuilt))
				Expect(releaseOn(previewKey)).To(Equal(commitRelease), "a production build does not touch the preview")
			})

			It("asks a gated environment to promote the rebuilt release, and does not move it", func() {
				spec := buildStarts()
				rebuilt := rebuiltName(spec)
				seedRelease(commitRelease, "bldshop-bld-earlier", withImage(spec, earlierImage))
				env := &kitchenv1alpha1.Environment{
					ObjectMeta: metav1.ObjectMeta{Name: productionKey.Name, Namespace: namespace},
					Spec: kitchenv1alpha1.EnvironmentSpec{
						ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
						Type:       kitchenv1alpha1.EnvironmentProduction,
						ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: commitRelease},
						Requirements: &kitchenv1alpha1.EnvironmentRequirements{
							BundleDigest: "sha256:" + strings.Repeat("ab", 32),
						},
					},
				}
				Expect(k8sClient.Create(ctx, env)).To(Succeed())
				wantPromotion := automaticPromotionName(projectName, rebuilt, productionKey.Name)
				DeferCleanup(func() {
					Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &kitchenv1alpha1.Promotion{
						ObjectMeta: metav1.ObjectMeta{Name: wantPromotion, Namespace: namespace},
					}))).To(Succeed())
				})

				buildFinishes()

				Expect(releaseOn(productionKey)).To(Equal(commitRelease),
					"a gated environment is moved by its promotion, never by the build")
				promotion := &kitchenv1alpha1.Promotion{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wantPromotion, Namespace: namespace}, promotion)).To(Succeed())
				Expect(promotion.Spec.ReleaseRef.Name).To(Equal(rebuilt))
			})

			It("deploys a preview's release to production when the production build froze the same content", func() {
				spec := buildStarts()
				seedRelease(commitRelease, "bldshop-bld-preview", spec)
				seedEnvironment(previewKey, commitRelease, true)

				buildFinishes()

				Expect(projectReleases()).To(Equal([]string{commitRelease}))
				Expect(releaseOn(productionKey)).To(Equal(commitRelease))
				Expect(releaseOn(previewKey)).To(Equal(commitRelease))
			})
		})

		It("routes a production build through a promotion when the target declares requirements", func() {
			// Production has set a bar: the build must not move it directly.
			env := &kitchenv1alpha1.Environment{
				ObjectMeta: metav1.ObjectMeta{Name: projectName + "-production", Namespace: namespace},
				Spec: kitchenv1alpha1.EnvironmentSpec{
					ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
					Type:       kitchenv1alpha1.EnvironmentProduction,
					ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: projectName + "-rel-previous"},
					Requirements: &kitchenv1alpha1.EnvironmentRequirements{
						BundleDigest: "sha256:" + strings.Repeat("ab", 32),
					},
				},
			}
			Expect(k8sClient.Create(ctx, env)).To(Succeed())
			wantPromotion := automaticPromotionName(projectName, releaseName(projectName, sha), projectName+"-production")
			DeferCleanup(func() {
				promotion := &kitchenv1alpha1.Promotion{
					ObjectMeta: metav1.ObjectMeta{Name: wantPromotion, Namespace: namespace},
				}
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, promotion))).To(Succeed())
			})

			reconcileOnce()
			completeJob()
			createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
			reconcileOnce()

			// The environment still runs what it ran: the promotion reconciler
			// is the only thing that may move a gated environment.
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName + "-production", Namespace: namespace}, env)).To(Succeed())
			Expect(env.Spec.ReleaseRef.Name).To(Equal(projectName+"-rel-previous"),
				"a gated environment must not be flipped by the build controller")

			promotion := &kitchenv1alpha1.Promotion{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: wantPromotion, Namespace: namespace}, promotion)).To(Succeed())
			Expect(promotion.Spec.Trigger).To(Equal(kitchenv1alpha1.PromotionAutomatic))
			Expect(promotion.Spec.ReleaseRef.Name).To(Equal(releaseName(projectName, sha)))
			Expect(promotion.Spec.RequestedBy).To(Equal("system:controller/build"))
			Expect(promotion.Spec.Reason).To(ContainSubstring(buildName))
		})

		It("targets stage one when the project declares a pipeline", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.Promotion = &kitchenv1alpha1.PromotionPolicySpec{Stages: []kitchenv1alpha1.PromotionStage{
				{Name: "staging", Environment: projectName + "-staging"},
				{Name: "production", Environment: projectName + "-production", AutoPromote: true},
			}}
			Expect(k8sClient.Update(ctx, project)).To(Succeed())
			DeferCleanup(func() {
				staging := &kitchenv1alpha1.Environment{
					ObjectMeta: metav1.ObjectMeta{Name: projectName + "-staging", Namespace: namespace},
				}
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, staging))).To(Succeed())
			})

			reconcileOnce()
			completeJob()
			createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
			reconcileOnce()

			// The release landed on stage one — created on first use, with no
			// requirements yet, so the fast path applies — and production was
			// never touched: the artifact reaches it stage by stage.
			staging := &kitchenv1alpha1.Environment{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName + "-staging", Namespace: namespace}, staging)).To(Succeed())
			Expect(staging.Spec.ReleaseRef.Name).To(Equal(releaseName(projectName, sha)))
			// A rung before the last is a stage, not production (#490): the
			// type is what its hostname follows, and typing it production
			// gave it production's.
			Expect(staging.Spec.Type).To(Equal(kitchenv1alpha1.EnvironmentStage),
				"stage one of a pipeline is a stage environment")
			err := k8sClient.Get(ctx, types.NamespacedName{Name: projectName + "-production", Namespace: namespace}, &kitchenv1alpha1.Environment{})
			Expect(err).To(HaveOccurred(), "a staged build must not touch production directly")
		})

		It("gives an environment it creates the project's data class", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.DataClass = kitchenv1alpha1.DataClassConfidential
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			reconcileOnce()
			completeJob()
			createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
			reconcileOnce()

			env := &kitchenv1alpha1.Environment{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName + "-production", Namespace: namespace}, env)).To(Succeed())
			Expect(env.Spec.DataClass).To(Equal(kitchenv1alpha1.DataClassConfidential),
				"issue #137's inheritance: an auto-created environment takes the project's class at creation")
			Expect(env.Spec.ReleaseRef.Name).To(Equal(releaseName(projectName, sha)),
				"an environment that inherits is never refused by construction")
		})

		It("refuses the fast path when the project's class exceeds the environment's rating", func() {
			project := &kitchenv1alpha1.Project{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
			project.Spec.DataClass = kitchenv1alpha1.DataClassConfidential
			Expect(k8sClient.Update(ctx, project)).To(Succeed())

			// The environment was narrowed below the project's class, and it
			// declares no requirements: only the hard check stands in the way.
			env := &kitchenv1alpha1.Environment{
				ObjectMeta: metav1.ObjectMeta{Name: projectName + "-production", Namespace: namespace},
				Spec: kitchenv1alpha1.EnvironmentSpec{
					ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
					Type:       kitchenv1alpha1.EnvironmentProduction,
					DataClass:  kitchenv1alpha1.DataClassInternal,
					ReleaseRef: kitchenv1alpha1.ReleaseReference{Name: projectName + "-rel-previous"},
				},
			}
			Expect(k8sClient.Create(ctx, env)).To(Succeed())

			reconcileOnce()
			completeJob()
			createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
			reconcileOnce()

			// The environment keeps what it ran; the build still succeeds — the
			// artifact exists and is evidenced — and the Promoted condition says
			// why the release did not land, naming both classes and the fix.
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName + "-production", Namespace: namespace}, env)).To(Succeed())
			Expect(env.Spec.ReleaseRef.Name).To(Equal(projectName+"-rel-previous"),
				"a classified release must not land on an environment rated below it")

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildSucceeded))
			promoted := meta.FindStatusCondition(build.Status.Conditions, condPromoted)
			Expect(promoted).NotTo(BeNil())
			Expect(promoted.Status).To(Equal(metav1.ConditionFalse))
			Expect(promoted.Reason).To(Equal("DataClassExceedsEnvironment"))
			Expect(promoted.Message).To(ContainSubstring("confidential"))
			Expect(promoted.Message).To(ContainSubstring("internal"))
			Expect(promoted.Message).To(ContainSubstring("classify the environment"))
		})

		It("creates a preview environment for pull request builds", func() {
			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(k8sClient.Delete(ctx, build)).To(Succeed())
			build = &kitchenv1alpha1.Build{
				ObjectMeta: metav1.ObjectMeta{Name: buildName, Namespace: namespace},
				Spec: kitchenv1alpha1.BuildSpec{
					ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
					Git: kitchenv1alpha1.GitRevision{
						SHA:         sha,
						Branch:      "feat/checkout",
						PullRequest: ptr.To(int32(42)),
					},
				},
			}
			Expect(k8sClient.Create(ctx, build)).To(Succeed())
			DeferCleanup(func() {
				env := &kitchenv1alpha1.Environment{
					ObjectMeta: metav1.ObjectMeta{Name: projectName + "-pr-42", Namespace: namespace},
				}
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, env))).To(Succeed())
			})

			reconcileOnce()
			completeJob()
			createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
			reconcileOnce()

			env := &kitchenv1alpha1.Environment{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName + "-pr-42", Namespace: namespace}, env)).To(Succeed())
			Expect(env.Spec.Type).To(Equal(kitchenv1alpha1.EnvironmentPreview))
			Expect(env.Spec.Preview).NotTo(BeNil())
			Expect(env.Spec.Preview.PullRequest).To(Equal(int32(42)))
			Expect(env.Spec.Preview.Branch).To(Equal("feat/checkout"))
			Expect(env.Spec.ReleaseRef.Name).To(Equal(releaseName(projectName, sha)))

			err := k8sClient.Get(ctx, types.NamespacedName{Name: projectName + "-production", Namespace: namespace}, &kitchenv1alpha1.Environment{})
			Expect(err).To(HaveOccurred(), "a PR build must not touch production")
		})

		// Issue #201. A branch is normally pushed before its pull request is
		// opened, and every provider delivers the push first — so the Build
		// for the head commit exists, created from a push, before anything
		// knows the commit belongs to a request. The receiver records the
		// request on the Build it found; these are the two moments that can
		// happen at, and the tear-down that must not be undone.
		Describe("a pull request the platform hears about after the push", func() {
			// pushedBranchBuild replaces the fixture with what a push to a
			// feature branch produces: no pull request anywhere in the spec,
			// and a branch that is not the production one, so the release has
			// nowhere to go on its own.
			pushedBranchBuild := func() *kitchenv1alpha1.Build {
				existing := &kitchenv1alpha1.Build{}
				ExpectWithOffset(1, k8sClient.Get(ctx, buildKey, existing)).To(Succeed())
				ExpectWithOffset(1, k8sClient.Delete(ctx, existing)).To(Succeed())
				build := &kitchenv1alpha1.Build{
					ObjectMeta: metav1.ObjectMeta{Name: buildName, Namespace: namespace},
					Spec: kitchenv1alpha1.BuildSpec{
						ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
						Git:        kitchenv1alpha1.GitRevision{SHA: sha, Branch: "feat/checkout"},
					},
				}
				ExpectWithOffset(1, k8sClient.Create(ctx, build)).To(Succeed())
				return build
			}

			// recordPullRequest is what the receiver does to a Build whose
			// name a pull request event finds taken.
			recordPullRequest := func(number int32) {
				build := &kitchenv1alpha1.Build{}
				ExpectWithOffset(1, k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				build.Annotations = map[string]string{
					kitchenv1alpha1.PullRequestAnnotation: strconv.Itoa(int(number)),
				}
				ExpectWithOffset(1, k8sClient.Update(ctx, build)).To(Succeed())
			}

			previewKey := types.NamespacedName{Name: projectName + "-pr-10", Namespace: namespace}

			BeforeEach(func() {
				pushedBranchBuild()
				DeferCleanup(func() {
					env := &kitchenv1alpha1.Environment{ObjectMeta: metav1.ObjectMeta{
						Name: previewKey.Name, Namespace: namespace,
					}}
					Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, env))).To(Succeed())
				})
			})

			It("previews it when the request arrives while the build is running", func() {
				reconcileOnce()
				recordPullRequest(10)
				completeJob()
				createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
				reconcileOnce()

				env := &kitchenv1alpha1.Environment{}
				Expect(k8sClient.Get(ctx, previewKey, env)).To(Succeed())
				Expect(env.Spec.Type).To(Equal(kitchenv1alpha1.EnvironmentPreview))
				Expect(env.Spec.Preview.PullRequest).To(Equal(int32(10)))
				Expect(env.Spec.Preview.Branch).To(Equal("feat/checkout"))
				Expect(env.Spec.ReleaseRef.Name).To(Equal(releaseName(projectName, sha)))

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Preview).To(Equal(previewKey.Name))
			})

			It("previews it when the request arrives after the build finished", func() {
				reconcileOnce()
				completeJob()
				createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
				reconcileOnce()

				// The build is over and its release is attached to nothing:
				// this is exactly the state the issue reported.
				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildSucceeded))
				Expect(build.Status.Preview).To(BeEmpty())
				Expect(k8sClient.Get(ctx, previewKey, &kitchenv1alpha1.Environment{})).NotTo(Succeed())

				recordPullRequest(10)
				reconcileOnce()

				env := &kitchenv1alpha1.Environment{}
				Expect(k8sClient.Get(ctx, previewKey, env)).To(Succeed())
				Expect(env.Spec.Preview.PullRequest).To(Equal(int32(10)))
				Expect(env.Spec.ReleaseRef.Name).To(Equal(releaseName(projectName, sha)))
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Preview).To(Equal(previewKey.Name))
			})

			It("previews the release a rebuild cut, not the commit's, when the request arrives late", func() {
				// An earlier build of this commit cut the commit's release
				// with another image (#660): this build's release is the one
				// it recorded, and the commit's name would preview the old one.
				reconcileOnce()
				commitRelease := releaseName(projectName, sha)
				Expect(k8sClient.Create(ctx, &kitchenv1alpha1.Release{
					ObjectMeta: metav1.ObjectMeta{Name: commitRelease, Namespace: namespace},
					Spec: kitchenv1alpha1.ReleaseSpec{
						ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
						BuildRef:   kitchenv1alpha1.LocalObjectReference{Name: "bldshop-bld-earlier"},
						Image:      wantTag + "@sha256:0dd5ea1ed",
					},
				})).To(Succeed())

				completeJob()
				createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
				reconcileOnce()
				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				rebuilt := build.Status.Release
				Expect(rebuilt).To(HavePrefix(commitRelease + rebuildInfix))
				DeferCleanup(func() {
					Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &kitchenv1alpha1.Release{
						ObjectMeta: metav1.ObjectMeta{Name: rebuilt, Namespace: namespace},
					}))).To(Succeed())
				})

				recordPullRequest(10)
				reconcileOnce()

				env := &kitchenv1alpha1.Environment{}
				Expect(k8sClient.Get(ctx, previewKey, env)).To(Succeed())
				Expect(env.Spec.ReleaseRef.Name).To(Equal(rebuilt))
			})

			It("does not bring the preview back once the request closes", func() {
				reconcileOnce()
				completeJob()
				createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
				reconcileOnce()
				recordPullRequest(10)
				reconcileOnce()
				Expect(k8sClient.Get(ctx, previewKey, &kitchenv1alpha1.Environment{})).To(Succeed())

				// Closing the request deletes the environment. The Build is
				// terminal and will be reconciled again — on a gate, on a
				// resync — and must not read "no preview" as "owed a preview".
				env := &kitchenv1alpha1.Environment{ObjectMeta: metav1.ObjectMeta{
					Name: previewKey.Name, Namespace: namespace,
				}}
				Expect(k8sClient.Delete(ctx, env)).To(Succeed())
				reconcileOnce()
				reconcileOnce()

				err := k8sClient.Get(ctx, previewKey, &kitchenv1alpha1.Environment{})
				Expect(err).To(HaveOccurred(), "a closed request's preview must stay torn down")
			})

			// The one spec here that writes spec.previews to a real API
			// server, which is the only place the field's own bug was
			// visible: enabled was a plain bool with omitempty, so false was
			// dropped from the serialized object and the CRD's default put it
			// straight back. The project read "previews on" whatever it had
			// been told, and this spec could not be written until the field
			// became a pointer.
			It("gives a project with previews turned off none, however late the request arrives", func() {
				projectKey := types.NamespacedName{Name: projectName, Namespace: namespace}
				project := &kitchenv1alpha1.Project{}
				Expect(k8sClient.Get(ctx, projectKey, project)).To(Succeed())
				project.Spec.Previews.Enabled = ptr.To(false)
				Expect(k8sClient.Update(ctx, project)).To(Succeed())
				Expect(k8sClient.Get(ctx, projectKey, project)).To(Succeed())
				Expect(project.Spec.Previews.IsEnabled()).To(BeFalse(),
					"the API server defaulted previews back on, so nothing below is being tested")

				reconcileOnce()
				completeJob()
				createBuildPod(`{"containerimage.digest":"sha256:feedface"}`)
				reconcileOnce()
				recordPullRequest(10)
				reconcileOnce()

				// The build still succeeds and still produces a release —
				// turning previews off decides where a release goes, not
				// whether the commit is built.
				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildSucceeded))
				Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: releaseName(projectName, sha), Namespace: namespace,
				}, &kitchenv1alpha1.Release{})).To(Succeed())

				Expect(build.Status.Preview).To(BeEmpty())
				err := k8sClient.Get(ctx, previewKey, &kitchenv1alpha1.Environment{})
				Expect(err).To(HaveOccurred(), "previews are off: the request gets no environment")
			})
		})

		It("marks the build failed when the job fails", func() {
			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			now := metav1.Now()
			job.Status.StartTime = &now
			job.Status.Failed = 1
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue},
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Message: "buildkit exited with code 1"},
			}
			Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())

			reconcileOnce()

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
			cond := build.Status.Conditions[0]
			Expect(cond.Reason).To(Equal("BuildFailed"))
			Expect(cond.Message).To(ContainSubstring("exited with code 1"))

			err := k8sClient.Get(ctx, types.NamespacedName{Name: releaseName(projectName, sha), Namespace: namespace}, &kitchenv1alpha1.Release{})
			Expect(err).To(HaveOccurred(), "no release should exist for a failed build")
		})

		// #202: a Job whose pods are refused before they exist leaves
		// job.Status entirely empty — no pod counted, no condition written —
		// so the build used to report Running for as long as anybody left it
		// there, with the reason only on a FailedCreate event on the Job.
		Context("when the job never creates a pod", func() {
			// startedAgo backdates the Job's start time, which is what the
			// grace and the deadline are measured from. Nothing else about
			// the Job moves: that is the whole failure mode.
			startedAgo := func(d time.Duration) {
				job := &batchv1.Job{}
				ExpectWithOffset(1, k8sClient.Get(ctx, jobKey, job)).To(Succeed())
				job.Status.StartTime = ptr.To(metav1.NewTime(time.Now().Add(-d)))
				ExpectWithOffset(1, k8sClient.Status().Update(ctx, job)).To(Succeed())
			}

			// refusedAtAdmission is the event the job-controller leaves when
			// the pods it is creating are rejected. It is the only record of
			// the reason anywhere in the cluster.
			refusedAtAdmission := func(name string) {
				job := &batchv1.Job{}
				ExpectWithOffset(1, k8sClient.Get(ctx, jobKey, job)).To(Succeed())
				ExpectWithOffset(1, client.IgnoreAlreadyExists(k8sClient.Create(ctx, &corev1.Event{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: appNS},
					InvolvedObject: corev1.ObjectReference{
						Kind: "Job", Namespace: appNS, Name: job.Name, UID: job.UID, APIVersion: "batch/v1",
					},
					Reason: "FailedCreate",
					Message: `Error creating: pods "` + buildName + `-x" is forbidden: ` +
						`violates PodSecurity "baseline:latest": seccompProfile`,
					Type:          corev1.EventTypeWarning,
					LastTimestamp: metav1.Now(),
				}))).To(Succeed())
			}

			It("looks at the job again rather than waiting on a watch that will not fire", func() {
				reconcileOnce()

				result, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: buildKey})
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(Equal(buildRunningRequeue))
			})

			It("says why, on the build, while it still reports Running", func() {
				reconcileOnce()
				refusedAtAdmission("stall-admission.1")
				startedAgo(buildStallGrace + time.Minute)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning),
					"the job may still be admitted; the stall is not a failure yet")
				stalled := meta.FindStatusCondition(build.Status.Conditions, condStalled)
				Expect(stalled).NotTo(BeNil())
				Expect(stalled.Status).To(Equal(metav1.ConditionTrue))
				Expect(stalled.Reason).To(Equal(reasonJobNoPod))
				Expect(stalled.Message).To(ContainSubstring("violates PodSecurity"))
			})

			It("says nothing for a job that has simply not finished", func() {
				reconcileOnce()
				startedAgo(buildStallGrace - time.Minute)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(meta.FindStatusCondition(build.Status.Conditions, condStalled)).To(BeNil())
			})

			// #442. The Job's counters are the job controller's summary and
			// it writes them a moment behind the pod: `active` counts pods
			// that are pending or running, so a pod that has just *finished*
			// is counted nowhere until `succeeded` catches up. A build whose
			// pod took longer than the grace to run therefore had a pass in
			// which every counter was zero, and was told it had created no
			// pod — which is how a `Stalled` condition came to be on almost
			// every build here, the ones that pushed images included.
			It("does not call a job stalled when its pod is right there", func() {
				reconcileOnce()
				startedAgo(buildStallGrace + time.Minute)

				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      buildName + "-counted-late",
						Namespace: appNS,
						Labels:    map[string]string{labelJobName: jobKey.Name},
					},
					Spec: corev1.PodSpec{
						RestartPolicy: corev1.RestartPolicyNever,
						Containers:    []corev1.Container{{Name: "build", Image: "busybox"}},
					},
				}
				Expect(k8sClient.Create(ctx, pod)).To(Succeed())
				DeferCleanup(func() {
					Expect(client.IgnoreNotFound(
						k8sClient.Delete(ctx, pod, client.GracePeriodSeconds(0)))).To(Succeed())
				})

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(meta.FindStatusCondition(build.Status.Conditions, condStalled)).To(BeNil(),
					"a job with a pod has created a pod, whatever its counters have got round to saying")
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
			})

			// A stall the build recovered from is not something the build
			// carries afterwards. `Stalled=True` on a `Succeeded` build is a
			// fault report on a build that worked, and it was read as one.
			It("does not leave the condition on a build that went on to succeed", func() {
				reconcileOnce()
				refusedAtAdmission("stall-then-succeeded.1")
				startedAgo(buildStallGrace + time.Minute)
				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(meta.IsStatusConditionTrue(build.Status.Conditions, condStalled)).To(BeTrue())

				By("finishing, which is what a build that was only slow does next")
				job := &batchv1.Job{}
				Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
				now := metav1.Now()
				job.Status.Succeeded = 1
				job.Status.CompletionTime = &now
				job.Status.Conditions = []batchv1.JobCondition{
					{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue},
					{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
				}
				Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())

				reconcileOnce()

				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildSucceeded))
				Expect(meta.FindStatusCondition(build.Status.Conditions, condStalled)).To(BeNil(),
					"a build that produced a pod and an image carries no report of not having")
			})

			It("clears the stall once a pod exists", func() {
				reconcileOnce()
				refusedAtAdmission("stall-cleared.1")
				startedAgo(buildStallGrace + time.Minute)
				reconcileOnce()

				job := &batchv1.Job{}
				Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
				job.Status.Active = 1
				Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
				Expect(meta.IsStatusConditionFalse(build.Status.Conditions, condStalled)).To(BeTrue())
			})

			It("ends the build rather than reporting Running forever", func() {
				reconcileOnce()
				refusedAtAdmission("stall-deadline.1")
				startedAgo(buildStallDeadline + time.Minute)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
				Expect(build.Status.CompletedAt).NotTo(BeNil())
				Expect(build.Status.Failure).NotTo(BeNil())
				Expect(build.Status.Failure.Reason).To(Equal(reasonJobNoPod))
				Expect(build.Status.Failure.Message).To(ContainSubstring("violates PodSecurity"))

				cond := meta.FindStatusCondition(build.Status.Conditions, condReady)
				Expect(cond).NotTo(BeNil())
				// Nothing about the commit caused this, so it is not
				// reasonBuildFailed: fail() reports it on the commit as a
				// platform error rather than as a failing build.
				Expect(cond.Reason).To(Equal(reasonBuildStalled))
			})

			// #234: failing the Build is not what stops it building. The Job
			// is still active and the job-controller still retrying, so a
			// Pod Security level or a quota relaxed a minute after the
			// deadline would let it build and push an image for a Build that
			// is already terminal.
			It("takes the job with it, so nothing can push for a build that is over", func() {
				reconcileOnce()
				refusedAtAdmission("stall-deleted.1")
				startedAgo(buildStallDeadline + time.Minute)

				reconcileOnce()

				err := k8sClient.Get(ctx, jobKey, &batchv1.Job{})
				Expect(apierrors.IsNotFound(err)).To(BeTrue(),
					"a stalled build's job must not outlive the build it belongs to")
			})

			// One commit is several images since #295, and any one of their
			// Jobs is equally able to push after the Build has been failed.
			It("takes every workload's job with it, not only the web process's", func() {
				workloadJob := types.NamespacedName{
					Name: workloadJobName(buildName, "api"), Namespace: appNS,
				}
				DeferCleanup(func() {
					job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
						Name: workloadJob.Name, Namespace: workloadJob.Namespace,
					}}
					Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, job,
						client.PropagationPolicy(metav1.DeletePropagationBackground)))).To(Succeed())
				})

				projectKey := types.NamespacedName{Name: projectName, Namespace: namespace}
				project := &kitchenv1alpha1.Project{}
				Expect(k8sClient.Get(ctx, projectKey, project)).To(Succeed())
				project.Spec.Processes = []kitchenv1alpha1.ProcessSpec{{
					Name: "api", Type: kitchenv1alpha1.ProcessService, Port: 8080,
					Build: &kitchenv1alpha1.ProcessBuildSpec{
						Strategy:      kitchenv1alpha1.BuildStrategyDockerfile,
						RootDirectory: "services/api",
					},
				}}
				Expect(k8sClient.Update(ctx, project)).To(Succeed())

				reconcileOnce()
				Expect(k8sClient.Get(ctx, workloadJob, &batchv1.Job{})).To(Succeed(),
					"the workload's own job is what this spec is about")

				refusedAtAdmission("stall-workload.1")
				startedAgo(buildStallDeadline + time.Minute)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
				Expect(apierrors.IsNotFound(k8sClient.Get(ctx, jobKey, &batchv1.Job{}))).To(BeTrue())
				Expect(apierrors.IsNotFound(k8sClient.Get(ctx, workloadJob, &batchv1.Job{}))).To(BeTrue(),
					"a unit's second image can push after the build is over just as its first can")
			})
		})

		// The other half of #234's decision: deletion is free only for a
		// stall, because a stall has no pod. Every other failure ends with a
		// pod that has already run, and that pod is where the build's logs
		// come from — a Job the reconciler deleted would take the account of
		// the failure with it.
		It("keeps the job of a build that failed on the deadline, because the log is in its pod", func() {
			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			now := metav1.Now()
			job.Status.StartTime = &now
			job.Status.Failed = 1
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded"},
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded",
					Message: "Job was active longer than specified deadline"},
			}
			Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())

			reconcileOnce()

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
			Expect(k8sClient.Get(ctx, jobKey, &batchv1.Job{})).To(Succeed(),
				"only a stall may delete a job: this one's pod is the log")
		})

		It("records which container failed the build, and what it printed", func() {
			var askedFor []string
			reconciler.PodLogs = func(_ context.Context, ns, pod, container string, _ int64) (string, error) {
				askedFor = append(askedFor, ns+"/"+pod+"/"+container)
				return "installing dependencies\nERROR: failed to build: exit status 1\n", nil
			}

			reconcileOnce()
			createFailedBuildPod(51, "Error")

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			now := metav1.Now()
			job.Status.StartTime = &now
			job.Status.Failed = 1
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue},
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue,
					Message: "Job has reached the specified backoff limit"},
			}
			Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())

			reconcileOnce()

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
			Expect(build.Status.Failure).NotTo(BeNil())
			Expect(build.Status.Failure.Container).To(Equal("creator"),
				"the clone succeeded; the builder is what failed")
			Expect(build.Status.Failure.ExitCode).To(Equal(ptr.To(int32(51))))
			Expect(build.Status.Failure.Reason).To(Equal("Error"))
			Expect(build.Status.Failure.Log).To(ContainElement("ERROR: failed to build: exit status 1"))
			Expect(askedFor).To(ContainElement(appNS + "/" + buildName + "-pod/creator"))

			// The condition says the failure rather than the Job's sentence,
			// which is the same sentence for every build that ever failed.
			cond := build.Status.Conditions[0]
			Expect(cond.Message).To(ContainSubstring("creator exited 51"))
			Expect(cond.Message).NotTo(ContainSubstring("backoff limit"))
		})

		// A registry that ran out of room mid-push throws the upload away and
		// the builder hears about an upload that does not exist, which reads
		// as a flaky registry. The build says what it most often means; this
		// project pushes to a registry the platform does not run, so it names
		// the host and no screen of the platform's.
		It("explains a push the registry abandoned", func() {
			reconciler.PodLogs = func(context.Context, string, string, string, int64) (string, error) {
				return "Saving " + wantTag + "...\n" +
					"ERROR: failed to export: saving image: failed to write image to the following tags: [" +
					wantTag + ": BLOB_UPLOAD_UNKNOWN: blob upload unknown to registry]\n", nil
			}

			reconcileOnce()
			createFailedBuildPod(1, "Error")

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			now := metav1.Now()
			job.Status.StartTime = &now
			job.Status.Failed = 1
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue},
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue,
					Message: "Job has reached the specified backoff limit"},
			}
			Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())

			reconcileOnce()

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
			Expect(build.Status.Failure).NotTo(BeNil())
			Expect(build.Status.Failure.Message).To(ContainSubstring("discarded an upload it had already accepted"))
			Expect(build.Status.Failure.Message).To(ContainSubstring("storage is full"))
			Expect(build.Status.Failure.Message).To(ContainSubstring("harbor.example.com"))
			Expect(build.Status.Failure.Message).NotTo(ContainSubstring("Storage screen"),
				"only the platform's own registry is grown from the platform's Storage screen")

			cond := meta.FindStatusCondition(build.Status.Conditions, condReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Reason).To(Equal(reasonBuildFailed))
			Expect(cond.Message).To(ContainSubstring("storage is full"))
		})

		// The ceiling is the operator's decision and it reaches the pod, as the
		// request and the limit at once: the limit alone bounds one build and
		// tells the scheduler nothing, which is how two builds come to be
		// placed where only one fits.
		It("holds the build job to the platform's ceiling", func() {
			setBuildCeiling("1", "2Gi")

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			resources := job.Spec.Template.Spec.Containers[0].Resources
			Expect(resources.Limits.Cpu().String()).To(Equal("1"))
			Expect(resources.Limits.Memory().String()).To(Equal("2Gi"))
			Expect(resources.Requests.Cpu().String()).To(Equal("1"))
			Expect(resources.Requests.Memory().String()).To(Equal("2Gi"))
		})

		// The ceiling in time is the operator's too, and it reaches the Job
		// the job controller enforces it from. Sixty minutes is the CRD's
		// default, so the singleton the fixture creates already carries it.
		It("gives the build job the platform's deadline", func() {
			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(job.Spec.ActiveDeadlineSeconds).NotTo(BeNil())
			Expect(*job.Spec.ActiveDeadlineSeconds).To(Equal(int64(DefaultBuildTimeoutMinutes * 60)))
		})

		It("takes the deadline an installation sets for itself", func() {
			setBuildTimeout(180)

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(job.Spec.ActiveDeadlineSeconds).NotTo(BeNil())
			Expect(*job.Spec.ActiveDeadlineSeconds).To(Equal(int64(3 * 60 * 60)))
		})

		// Zero is a setting rather than an absent one: the installation that
		// would rather end a runaway build by hand than lose a long one to a
		// number. The Job then carries no deadline at all.
		It("gives a build no deadline when the platform clears it", func() {
			setBuildTimeout(0)

			reconcileOnce()

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			Expect(job.Spec.ActiveDeadlineSeconds).To(BeNil())
		})

		// The failure this whole ceiling exists to be able to report: not a
		// non-zero exit like any other, but the build reaching the number an
		// operator set and being killed for it.
		It("reports a build killed for its memory as one", func() {
			setBuildCeiling("1", "2Gi")

			reconcileOnce()
			createFailedBuildPod(137, "OOMKilled")

			job := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, jobKey, job)).To(Succeed())
			now := metav1.Now()
			job.Status.StartTime = &now
			job.Status.Failed = 1
			job.Status.Conditions = []batchv1.JobCondition{
				{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue},
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue,
					Message: "Job has reached the specified backoff limit"},
			}
			Expect(k8sClient.Status().Update(ctx, job)).To(Succeed())

			reconcileOnce()

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildFailed))
			Expect(build.Status.Failure).NotTo(BeNil())
			// Kubernetes' own word for the ending is kept; the sentence beside
			// it is what says the ceiling was the platform's.
			Expect(build.Status.Failure.Reason).To(Equal(reasonOOMKilled))
			Expect(build.Status.Failure.Message).To(ContainSubstring("ran out of memory"))
			Expect(build.Status.Failure.Message).To(ContainSubstring("2Gi"))

			cond := meta.FindStatusCondition(build.Status.Conditions, condReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Reason).To(Equal(reasonBuildOutOfMemory))
		})

		It("queues the build while the concurrency limit is reached", func() {
			// The default limit is 2; put two other builds into Running.
			for _, name := range []string{"other-build", "other-build-2"} {
				other := &kitchenv1alpha1.Build{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
					Spec: kitchenv1alpha1.BuildSpec{
						ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
						Git:        kitchenv1alpha1.GitRevision{SHA: "aaaabbbbcccc", Branch: "feat/x"},
					},
				}
				Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, other))).To(Succeed())
				other.Status.Phase = kitchenv1alpha1.BuildRunning
				Expect(k8sClient.Status().Update(ctx, other)).To(Succeed())
				DeferCleanup(func(name string) func() {
					return func() {
						obj := &kitchenv1alpha1.Build{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
						Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
					}
				}(name))
			}

			reconcileOnce()

			build := &kitchenv1alpha1.Build{}
			Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
			Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildQueued))

			err := k8sClient.Get(ctx, jobKey, &batchv1.Job{})
			Expect(err).To(HaveOccurred(), "no job should be created while queued")
		})

		// Skipping a build whose source tree did not change (#500). The
		// fixtures are the same ones every spec above uses; what these add is
		// a previous build that recorded a tree object, and a provider that
		// can name one.
		Context("when the source tree has not changed", func() {
			// The tree object at the project's build root, and a different
			// one. Two constants rather than two literals, because what every
			// spec here turns on is whether two strings are equal.
			const (
				unchangedTree = "6f3c1a9d0b7e4f52a8c1d3e5b7092f4a6c8d1e30"
				changedTree   = "0102030405060708090a0b0c0d0e0f1011121314"
				previousSHA   = "1111222233334444aaaa"
				previousBuild = "other-build"
			)

			// askForTheSkip turns the project's setting on. It is off by
			// default and stays off for every other spec in this file, which
			// is the behaviour a project that never heard of this has.
			askForTheSkip := func() {
				GinkgoHelper()
				project := &kitchenv1alpha1.Project{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: projectName, Namespace: namespace}, project)).To(Succeed())
				project.Spec.Build.SkipUnchanged = true
				Expect(k8sClient.Update(ctx, project)).To(Succeed())
			}

			// recordAPreviousBuild is the succeeded build the push under test
			// is compared against: the branch it was of, and the tree object
			// it built. The branch is a parameter because a Build's spec is
			// immutable — the specs that need one of another branch have to
			// create it that way rather than move it afterwards.
			recordAPreviousBuild := func(branch, tree string) {
				GinkgoHelper()
				previous := &kitchenv1alpha1.Build{
					ObjectMeta: metav1.ObjectMeta{
						Name:      previousBuild,
						Namespace: namespace,
						Labels:    map[string]string{kitchenv1alpha1.ProjectLabel: projectName},
					},
					Spec: kitchenv1alpha1.BuildSpec{
						ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: projectName},
						Git:        kitchenv1alpha1.GitRevision{SHA: previousSHA, Branch: branch},
					},
				}
				Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, previous))).To(Succeed())
				previous.Status.Phase = kitchenv1alpha1.BuildSucceeded
				previous.Status.SourceTree = &kitchenv1alpha1.SourceTreeStatus{Object: tree}
				Expect(k8sClient.Status().Update(ctx, previous)).To(Succeed())
			}

			// The provider's answer for the commit under build.
			serveTree := func(tree string) {
				source.trees = map[string]string{sha + ":": tree}
			}

			It("records the tree object on a build that runs, so the next push has something to compare", func() {
				serveTree(unchangedTree)
				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
				Expect(build.Status.SourceTree).NotTo(BeNil())
				Expect(build.Status.SourceTree.Object).To(Equal(unchangedTree))
				// Recorded even though the project never asked for the skip:
				// turning the setting on later has to have something to
				// compare against, and the object is a fact about the commit
				// either way.
				Expect(build.Status.SourceTree.MatchedBuild).To(BeEmpty())
			})

			It("skips a push whose tree matches, and creates no job, no release and no promotion", func() {
				askForTheSkip()
				recordAPreviousBuild("main", unchangedTree)
				serveTree(unchangedTree)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildSkipped))
				Expect(build.Status.SourceTree.Object).To(Equal(unchangedTree))
				Expect(build.Status.SourceTree.MatchedBuild).To(Equal(previousBuild))
				Expect(build.Status.CompletedAt).NotTo(BeNil())

				ready := meta.FindStatusCondition(build.Status.Conditions, "Ready")
				Expect(ready).NotTo(BeNil())
				Expect(ready.Reason).To(Equal(ReasonSourceUnchanged))

				Expect(apierrors.IsNotFound(k8sClient.Get(ctx, jobKey, &batchv1.Job{}))).To(BeTrue(),
					"a skipped build runs nothing")
				release := &kitchenv1alpha1.Release{}
				Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{
					Name: releaseName(projectName, sha), Namespace: namespace,
				}, release))).To(BeTrue(), "a skipped build produces no artifact to release")
				promotions := &kitchenv1alpha1.PromotionList{}
				Expect(k8sClient.List(ctx, promotions, client.InNamespace(namespace))).To(Succeed())
				for _, promotion := range promotions.Items {
					Expect(promotion.Spec.ReleaseRef.Name).NotTo(Equal(releaseName(projectName, sha)))
				}
			})

			It("is over, so the stall diagnosis is never asked about it", func() {
				askForTheSkip()
				recordAPreviousBuild("main", unchangedTree)
				serveTree(unchangedTree)
				reconcileOnce()

				// A second pass over a skipped build takes the finished path,
				// which looks at no Job at all — the reason `JobHasNoPod`
				// cannot reach a build that never had one.
				reconcileOnce()
				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildSkipped))
				Expect(meta.FindStatusCondition(build.Status.Conditions, condStalled)).To(BeNil())
				Expect(isTerminal(kitchenv1alpha1.BuildSkipped)).To(BeTrue())
			})

			It("builds a push whose tree differs", func() {
				askForTheSkip()
				recordAPreviousBuild("main", changedTree)
				serveTree(unchangedTree)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
				Expect(k8sClient.Get(ctx, jobKey, &batchv1.Job{})).To(Succeed())
			})

			It("builds when there is no previous tree object to compare", func() {
				askForTheSkip()
				serveTree(unchangedTree)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
				Expect(build.Status.SourceTree.Object).To(Equal(unchangedTree))
			})

			It("builds when the provider cannot name the tree at all", func() {
				askForTheSkip()
				recordAPreviousBuild("main", unchangedTree)
				// source.trees is left nil: a provider that resolves no tree,
				// which is what a GitLab project whose build root is the whole
				// repository meets.

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
				Expect(build.Status.SourceTree).To(BeNil())
			})

			It("builds a commit somebody asked for by hand, whatever the tree says", func() {
				askForTheSkip()
				recordAPreviousBuild("main", unchangedTree)
				serveTree(unchangedTree)

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				build.Annotations = map[string]string{audit.RequestedByAnnotation: "ada@example.com"}
				Expect(k8sClient.Update(ctx, build)).To(Succeed())

				reconcileOnce()

				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
				Expect(k8sClient.Get(ctx, jobKey, &batchv1.Job{})).To(Succeed())
			})

			It("does not skip against a build of another branch", func() {
				askForTheSkip()
				// A pull request whose changes are all outside this build root
				// still needs an environment to be reviewed in, and its first
				// build is what creates one.
				recordAPreviousBuild("feat/x", unchangedTree)
				serveTree(unchangedTree)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
			})

			It("does not skip against a build that failed", func() {
				askForTheSkip()
				recordAPreviousBuild("main", unchangedTree)
				previous := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, types.NamespacedName{Name: previousBuild, Namespace: namespace}, previous)).To(Succeed())
				previous.Status.Phase = kitchenv1alpha1.BuildFailed
				Expect(k8sClient.Status().Update(ctx, previous)).To(Succeed())
				serveTree(unchangedTree)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
			})

			It("builds every push for a project that never asked for the skip", func() {
				recordAPreviousBuild("main", unchangedTree)
				serveTree(unchangedTree)

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning))
			})

			It("takes the commit's own kitchen.json over the project's setting", func() {
				askForTheSkip()
				recordAPreviousBuild("main", unchangedTree)
				serveTree(unchangedTree)
				source.files[kitchenv1alpha1.RepoConfigFileName] = `{"build": {"skipUnchanged": false}}`

				reconcileOnce()

				build := &kitchenv1alpha1.Build{}
				Expect(k8sClient.Get(ctx, buildKey, build)).To(Succeed())
				Expect(build.Status.Phase).To(Equal(kitchenv1alpha1.BuildRunning),
					"the commit that moves shared code out of the build root turns the skip off in the same change")
			})
		})
	})
})

// What the builder is asked for, and what a build that asks for nothing still
// looks like. The second half matters as much as the first: turning the
// feature off has to leave the push byte-identical to what it was before any
// of this existed, or every installation's artifacts get renumbered by an
// upgrade.

func buildFixtures() (*kitchenv1alpha1.Project, *kitchenv1alpha1.Build) {
	project := &kitchenv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: PlatformNamespace},
		Spec:       kitchenv1alpha1.ProjectSpec{Source: kitchenv1alpha1.ProjectSourceSpec{Git: &kitchenv1alpha1.GitSourceSpec{Repo: "acme/shop"}}},
	}
	build := &kitchenv1alpha1.Build{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-bld-1", Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.BuildSpec{
			Git: kitchenv1alpha1.GitRevision{SHA: "abc123def456", Branch: "main"},
		},
	}
	return project, build
}

// testWebPlan is the plan the reconciler makes for the project's own image,
// at the tag the assertions below are written against. The pod shapes are a
// function of the plan now that one commit can produce several images, so the
// tests that exercise a builder's arguments hand it one.
func testWebPlan(project *kitchenv1alpha1.Project, build *kitchenv1alpha1.Build) buildPlan {
	return buildPlan{
		Strategy:       kitchenv1alpha1.BuildStrategyDockerfile,
		RootDirectory:  buildRootDir(project),
		DockerfilePath: buildDockerfilePath(project, build),
		Job:            build.Name,
		Repository:     "registry.example.com/shop",
		Tag:            "registry.example.com/shop:abc123",
	}
}

func TestDockerfilePodAsksTheBuilderForProvenanceAndAnSBOM(t *testing.T) {
	project, build := buildFixtures()
	pod := dockerfilePod(project, build, testWebPlan(project, build), nil, "creds", "",
		kitchenv1alpha1.BuildAttestationSpec{Provenance: true, SBOM: true})
	args := strings.Join(pod.Spec.Containers[0].Args, " ")

	// mode=max is what records the base images and the parameters; version=v1
	// is SLSA 1.0, which BuildKit emits but does not default to; builder-id is
	// the field it cannot fill in for itself.
	if !strings.Contains(args, "attest:provenance=mode=max,version=v1,builder-id="+BuilderID) {
		t.Errorf("provenance was not asked for as expected: %s", args)
	}
	if !strings.Contains(args, "attest:sbom=generator="+SBOMGeneratorImage) {
		t.Errorf("the SBOM generator was not pinned: %s", args)
	}
	// Attestations are pushed as extra manifests under an index, which the
	// OCI media types describe and Docker's older ones do not. Asserted on
	// the --output value specifically: the layer cache's export carries media
	// types of its own, and a looser check would pass without the image ever
	// becoming an index.
	if output := outputArg(t, pod); !strings.Contains(output, "oci-mediatypes=true") {
		t.Errorf("the push was not asked for in OCI media types: %s", output)
	}
}

func TestDockerfilePodAsksForNothingWhenNothingIsConfigured(t *testing.T) {
	project, build := buildFixtures()
	pod := dockerfilePod(project, build, testWebPlan(project, build), nil, "creds", "",
		kitchenv1alpha1.BuildAttestationSpec{})
	args := strings.Join(pod.Spec.Containers[0].Args, " ")

	if strings.Contains(args, "attest:") {
		t.Errorf("a build with attestation off still asked for some: %s", args)
	}
	// An index is what changes the digest the build reports. A build that
	// attests nothing must push exactly what it pushed before — asserted on
	// the --output value, for the reason given above.
	if output := outputArg(t, pod); output != "type=image,name=registry.example.com/shop:abc123,push=true" {
		t.Errorf("a build that attests nothing did not push a plain image: %s", output)
	}
}

func TestDockerfilePodTakesTheGeneratorAnInstallationNames(t *testing.T) {
	// The format follows the generator, which is how CycloneDX is asked for:
	// the platform records what came out rather than converting it.
	project, build := buildFixtures()
	pod := dockerfilePod(project, build, testWebPlan(project, build), nil, "creds", "",
		kitchenv1alpha1.BuildAttestationSpec{SBOM: true, SBOMGenerator: "example.com/cyclonedx-scanner:1"})
	args := strings.Join(pod.Spec.Containers[0].Args, " ")

	if !strings.Contains(args, "attest:sbom=generator=example.com/cyclonedx-scanner:1") {
		t.Errorf("the installation's generator was not used: %s", args)
	}
	if strings.Contains(args, "attest:provenance") {
		t.Errorf("provenance was asked for when only an SBOM was: %s", args)
	}
}

// outputArg is the value BuildKit was given for --output, which is the one
// place the shape of the pushed image is decided.
func outputArg(t *testing.T, pod corev1.PodTemplateSpec) string {
	t.Helper()
	args := pod.Spec.Containers[0].Args
	for i, arg := range args {
		if arg == "--output" && i+1 < len(args) {
			return args[i+1]
		}
	}
	t.Fatal("the build was given no --output")
	return ""
}

// What a private repository needs, and what a public one still must not get.
// The second half is the whole of the compatibility question: a project whose
// source connection carries no token has to produce the pod it produced
// before any of this existed.

func TestDockerfilePodGivesTheGitTokenToTheCloneAndNotToTheBuilder(t *testing.T) {
	project, build := buildFixtures()
	pod := dockerfilePod(project, build, testWebPlan(project, build), nil, "creds", "kitchen-git-gh",
		kitchenv1alpha1.BuildAttestationSpec{})
	args := strings.Join(pod.Spec.Containers[0].Args, " ")

	// The whole of #425: a `--secret` is addressed by id from inside the
	// build, so a Dockerfile that names the same id mounts the platform's
	// token — a Connection's, which reads every repository that Connection
	// reads. The builder is handed a directory instead, and holds nothing.
	if strings.Contains(args, "--secret") {
		t.Errorf("the builder was given a session secret a Dockerfile could mount: %s", args)
	}
	if strings.Contains(args, "GIT_AUTH_TOKEN") {
		t.Errorf("the builder was told about the git token at all: %s", args)
	}
	if mountsGitCredential(pod.Spec.Containers[0].VolumeMounts) {
		t.Error("the buildkit container mounts the git credential")
	}

	// The clone is where the token goes, and the only container that holds
	// it. It has exited before the builder — and so before the Dockerfile —
	// runs at all.
	if len(pod.Spec.InitContainers) != 1 {
		t.Fatalf("want one init container, the clone: %+v", pod.Spec.InitContainers)
	}
	clone := pod.Spec.InitContainers[0]
	if clone.Name != "clone" || clone.Image != GitCloneImage {
		t.Errorf("the commit is not fetched by the clone image: %+v", clone)
	}
	if !mountsGitCredential(clone.VolumeMounts) {
		t.Error("the clone does not mount the git credential")
	}
	if envValue(clone.Env, "KITCHEN_GIT_TOKEN_FILE") != gitCredentialFile {
		t.Errorf("the clone was not pointed at the mounted token: %v", clone.Env)
	}
	if envValue(clone.Env, "KITCHEN_ASKPASS") == "" {
		t.Errorf("the clone was given no askpass to write: %v", clone.Env)
	}
	// The clone URL is what a pod spec, a `git remote -v` and a build log all
	// show. A token in it would be in all three.
	if url := envValue(clone.Env, "KITCHEN_GIT_URL"); strings.Contains(url, "@") {
		t.Errorf("a credential reached the clone URL: %s", url)
	}
	if !hasGitCredentialVolume(pod.Spec.Volumes, "kitchen-git-gh") {
		t.Error("the pod does not carry the git credential volume")
	}
}

// What the builder is given instead of the URL: the directory the clone left
// on a volume of the pod's, with the build root and the Dockerfile resolved
// inside it exactly as the git context resolved them.
func TestDockerfilePodBuildsTheCheckoutTheCloneLeft(t *testing.T) {
	project, build := buildFixtures()
	project.Spec.Build.RootDirectory = "services/api"
	project.Spec.Build.DockerfilePath = "build/api.Dockerfile"
	plan := testWebPlan(project, build)
	pod := dockerfilePod(project, build, plan, nil, "creds", "",
		kitchenv1alpha1.BuildAttestationSpec{})
	args := strings.Join(pod.Spec.Containers[0].Args, " ")

	appDir := buildContextSourceDir + "/services/api"
	if !strings.Contains(args, "--local context="+appDir+" ") {
		t.Errorf("the context is not the build root of the checkout: %s", args)
	}
	// `filename` is resolved inside the second local directory, so a
	// Dockerfile in a subdirectory is that directory and a bare name.
	if !strings.Contains(args, "--local dockerfile="+appDir+"/build ") {
		t.Errorf("the Dockerfile's own directory was not sent: %s", args)
	}
	if !strings.Contains(args, "--opt filename=api.Dockerfile") {
		t.Errorf("the Dockerfile was not named: %s", args)
	}
	// Provenance still says what was built: a local context cannot carry the
	// commit the way a git one does.
	if !strings.Contains(args, "--opt vcs:source=https://github.com/acme/shop.git") ||
		!strings.Contains(args, "--opt vcs:revision="+build.Spec.Git.SHA) {
		t.Errorf("the build does not record the commit it was made from: %s", args)
	}

	clone := pod.Spec.InitContainers[0]
	if envValue(clone.Env, "KITCHEN_SOURCE_DIR") != buildContextSourceDir {
		t.Errorf("the clone lands somewhere else: %v", clone.Env)
	}
	// The repository's own `.git` is removed, because BuildKit's git context
	// hands the frontend a checkout without one: a `COPY . .` has to put
	// into the image what it put into the image before.
	if envValue(clone.Env, "KITCHEN_PRUNE_GIT_DIR") == "" {
		t.Errorf("the checkout keeps its .git, which the git context did not: %v", clone.Env)
	}
	// The builder reads that volume and writes nothing to it; the clone
	// writes it as the user the builder reads it as.
	if !mountsBuildContext(pod.Spec.Containers[0].VolumeMounts, true) {
		t.Errorf("the builder does not mount the checkout read-only: %+v", pod.Spec.Containers[0].VolumeMounts)
	}
	if !mountsBuildContext(clone.VolumeMounts, false) {
		t.Errorf("the clone cannot write the checkout: %+v", clone.VolumeMounts)
	}
	if clone.SecurityContext == nil || clone.SecurityContext.RunAsUser == nil ||
		*clone.SecurityContext.RunAsUser != *pod.Spec.Containers[0].SecurityContext.RunAsUser {
		t.Errorf("the clone does not run as the user that reads the checkout: %+v", clone.SecurityContext)
	}
}

func TestDockerfilePodAsksForNoGitSecretWithoutOne(t *testing.T) {
	project, build := buildFixtures()
	pod := dockerfilePod(project, build, testWebPlan(project, build), nil, "creds", "",
		kitchenv1alpha1.BuildAttestationSpec{})

	if args := strings.Join(pod.Spec.Containers[0].Args, " "); strings.Contains(args, "--secret") {
		t.Errorf("a build with no git credential still asked for a secret: %s", args)
	}
	if mountsGitCredential(pod.Spec.Containers[0].VolumeMounts) {
		t.Error("a build with no git credential mounted one anyway")
	}
	if mountsGitCredential(pod.Spec.InitContainers[0].VolumeMounts) {
		t.Error("the clone mounted a git credential the project has none of")
	}
	if hasGitCredentialVolume(pod.Spec.Volumes, "") {
		t.Error("a build with no git credential carries the volume anyway")
	}
	// A public repository is cloned the same way, so the clone still asks
	// nothing of anybody: no askpass, no token file.
	if envValue(pod.Spec.InitContainers[0].Env, "KITCHEN_GIT_TOKEN_FILE") != "" {
		t.Error("the clone was pointed at a token that does not exist")
	}
}

// mountsBuildContext reports whether a container mounts the checkout, and
// whether it may write to it.
func mountsBuildContext(mounts []corev1.VolumeMount, readOnly bool) bool {
	for _, m := range mounts {
		if m.Name == volumeBuildContext && m.MountPath == buildContextDir {
			return m.ReadOnly == readOnly
		}
	}
	return false
}

func TestBuildpacksPodGivesTheCloneTheTokenToAskWith(t *testing.T) {
	project, build := buildFixtures()
	pod := buildpacksPod(project, build, testWebPlan(project, build), framework.Framework{}, nil,
		credentialsWithRead("creds", ""), "kitchen-git-gh")
	clone := pod.Spec.InitContainers[0]

	// The clone reads the token out of the mounted file through an askpass
	// helper. Neither the value nor anything derived from it is in the spec.
	if envValue(clone.Env, "KITCHEN_GIT_TOKEN_FILE") != gitCredentialFile {
		t.Errorf("the clone was not pointed at the mounted token: %v", clone.Env)
	}
	if envValue(clone.Env, "KITCHEN_ASKPASS") == "" {
		t.Errorf("the clone was given no askpass to write: %v", clone.Env)
	}
	if url := envValue(clone.Env, "KITCHEN_GIT_URL"); strings.Contains(url, "@") {
		t.Errorf("a credential reached the clone URL: %s", url)
	}
	if !mountsGitCredential(clone.VolumeMounts) {
		t.Error("the clone container does not mount the git credential")
	}
	if !hasGitCredentialVolume(pod.Spec.Volumes, "kitchen-git-gh") {
		t.Error("the pod does not carry the git credential volume")
	}
	// The lifecycle builds the checkout; it has no business holding the
	// credential that fetched it — in any of its phases.
	for _, phase := range append(pod.Spec.InitContainers[1:], pod.Spec.Containers[0]) {
		if mountsGitCredential(phase.VolumeMounts) {
			t.Errorf("the %s container mounts the git credential", phase.Name)
		}
	}
}

func TestBuildpacksPodClonesAnonymouslyWithoutAToken(t *testing.T) {
	project, build := buildFixtures()
	pod := buildpacksPod(project, build, testWebPlan(project, build), framework.Framework{}, nil,
		credentialsWithRead("creds", ""), "")
	clone := pod.Spec.InitContainers[0]

	if envValue(clone.Env, "KITCHEN_GIT_TOKEN_FILE") != "" {
		t.Errorf("a build with no git credential was pointed at one: %v", clone.Env)
	}
	if mountsGitCredential(clone.VolumeMounts) {
		t.Error("a build with no git credential mounted one anyway")
	}
}

// A failure with no credential behind it says so, naming what to go and look
// at. A failure with one says exactly what the builder said and nothing else:
// the credential was not the problem, and a hint about it would send the
// reader somewhere there is nothing to find.
func TestAFailureNamesTheConnectionOnlyWhenThereWasNoCredential(t *testing.T) {
	const failure = "BackoffLimitExceeded"

	absent := gitCredential{Absent: `source connection "gh" has no "token" in its credentials`}.explain(failure)
	if !strings.Contains(absent, failure) {
		t.Errorf("the builder's own message was lost: %s", absent)
	}
	if !strings.Contains(absent, `source connection "gh"`) {
		t.Errorf("the failure does not name the connection: %s", absent)
	}

	if got := (gitCredential{Secret: "kitchen-git-gh"}).explain(failure); got != failure {
		t.Errorf("a credentialled failure was embellished: %s", got)
	}
}

func envValue(env []corev1.EnvVar, name string) string {
	for _, v := range env {
		if v.Name == name {
			return v.Value
		}
	}
	return ""
}

// mountsGitCredential reports whether a container mounts the token volume.
func mountsGitCredential(mounts []corev1.VolumeMount) bool {
	for _, m := range mounts {
		if m.Name == volumeGitCredential {
			return true
		}
	}
	return false
}

// hasGitCredentialVolume reports whether the pod carries the token volume, and
// when secret is given, that it is backed by that Secret.
func hasGitCredentialVolume(volumes []corev1.Volume, secret string) bool {
	for _, v := range volumes {
		if v.Name != volumeGitCredential {
			continue
		}
		return secret == "" || (v.Secret != nil && v.Secret.SecretName == secret)
	}
	return false
}

// Where BuildKit's metadata goes, and how it gets to the termination log.
//
// The two halves used to be one argument, and the argument was accepted while
// the file was unwritable: /dev is root-owned 0755, `--metadata-file` is
// written atomically, and the builder runs as 1000 — so every Dockerfile
// build died on the last line, over an image it had already pushed. What is
// asserted here is both halves: the pod asks for a path the builder can write
// a neighbouring temporary file in, and the script that carries it the rest of
// the way does what it says. The script is run, not read.

func TestDockerfilePodKeepsBuildKitsMetadataOutOfDev(t *testing.T) {
	project, build := buildFixtures()
	pod := dockerfilePod(project, build, testWebPlan(project, build), nil, "creds", "",
		kitchenv1alpha1.BuildAttestationSpec{})
	container := pod.Spec.Containers[0]

	metadata := ""
	for i, arg := range container.Args {
		if arg == "--metadata-file" && i+1 < len(container.Args) {
			metadata = container.Args[i+1]
		}
	}
	if metadata == "" {
		t.Fatal("the build was given no --metadata-file")
	}
	// The directory is the whole of it: an atomic write creates its temporary
	// file beside the destination, so a destination in /dev is refused however
	// world-writable the destination itself is.
	if dir := path.Dir(metadata); dir == path.Dir(terminationLogPath) {
		t.Errorf("BuildKit was asked to write its metadata into %s: %s", dir, metadata)
	}
	// The digest still has to reach the termination log — nothing else is
	// read for it — and the container has to be the thing that carries it.
	if got := strings.Join(container.Command, " "); !strings.Contains(got, terminationLogPath) {
		t.Errorf("nothing copies the metadata to the termination log: %s", got)
	}
}

func TestBuildkitEntrypointCopiesTheDigestOutOnlyWhenTheBuildWon(t *testing.T) {
	metadata := `{"containerimage.digest":"sha256:` + strings.Repeat("a", 64) + `"}`

	for _, tc := range []struct {
		name string
		code int
		want string
	}{
		// The build the issue is about: buildctl succeeds, and the digest it
		// wrote has to end up in the termination log.
		{name: "a build that pushed", code: 0, want: metadata},
		// A failed build has no digest to report, and the termination message
		// is what its failure is described with — see terminatedMessage.
		{name: "a build that failed", code: 3, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			metadataPath := filepath.Join(dir, "metadata.json")
			terminationPath := filepath.Join(dir, "termination-log")
			// The termination log exists before the container does: kubelet
			// creates it, which is why the copy has to be a write into a file
			// that is already there rather than a rename over it.
			if err := os.WriteFile(terminationPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}

			stubBuilder(t, dir, "buildctl-daemonless.sh", fmt.Sprintf(
				"printf '%%s' '%s' > %s\nexit %d\n", metadata, metadataPath, tc.code))

			code := runEntrypoint(t, dir, metadataPath, terminationPath)
			if code != tc.code {
				t.Errorf("the entrypoint exited %d, not the builder's %d", code, tc.code)
			}
			written, err := os.ReadFile(terminationPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(written) != tc.want {
				t.Errorf("the termination log holds %q, want %q", written, tc.want)
			}
			if digest := digestFromTerminationMessage(string(written)); (digest != "") != (tc.code == 0) {
				t.Errorf("the reconciler read %q out of it", digest)
			}
		})
	}
}

func TestBuildkitEntrypointForwardsArgumentsUntouched(t *testing.T) {
	dir := t.TempDir()
	// Nothing from a Build reaches the script as source, so an argument that
	// reads as shell has to arrive at buildctl as itself. A repository named
	// after a command substitution is the cheapest way to notice if that ever
	// stops being true.
	args := []string{"build", "--opt", "context=https://github.com/a/b.git#$(id -u)", "--opt", "filename=a b"}
	stubBuilder(t, dir, "buildctl-daemonless.sh", `printf '%s\n' "$@" > `+filepath.Join(dir, "argv")+"\n")

	if code := runEntrypoint(t, dir, filepath.Join(dir, "metadata.json"), filepath.Join(dir, "termination-log"), args...); code != 0 {
		t.Fatalf("the entrypoint exited %d", code)
	}
	recorded, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(strings.TrimSuffix(string(recorded), "\n"), "\n"); !reflect.DeepEqual(got, args) {
		t.Errorf("buildctl was given %q, want %q", got, args)
	}
}

// stubBuilder writes an executable shell script into dir, which runEntrypoint puts
// on the PATH the entrypoint runs with.
func stubBuilder(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
}

// runEntrypoint runs the real entrypoint against a stubbed builder and answers
// with its exit code.
func runEntrypoint(t *testing.T, dir, metadataPath, terminationPath string, args ...string) int {
	t.Helper()
	argv := append([]string{"-c", buildkitEntrypoint(metadataPath, terminationPath), "buildctl-daemonless.sh"}, args...)
	cmd := exec.Command("sh", argv...)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	default:
		t.Fatalf("running the entrypoint: %v: %s", err, out)
		return -1
	}
}

// TestDockerfilePodKeepsTheRootlessExemptions pins the two relaxations rootless
// BuildKit needs. They are the reason an application namespace is labelled
// `privileged` (see appNamespaceLabels): Pod Security admits neither below
// that level, and a Job whose pods it refuses never creates one at all — the
// build sits in Running with nothing behind it. Dropping either here would
// break every Dockerfile build with a message from the builder rather than
// from admission, so both are asserted rather than assumed.
func TestDockerfilePodKeepsTheRootlessExemptions(t *testing.T) {
	project, build := buildFixtures()
	pod := dockerfilePod(project, build, testWebPlan(project, build), nil, "creds", "",
		kitchenv1alpha1.BuildAttestationSpec{})

	const apparmor = "container.apparmor.security.beta.kubernetes.io/buildkit"
	if got := pod.ObjectMeta.Annotations[apparmor]; got != "unconfined" {
		t.Errorf("AppArmor annotation is %q, want %q", got, "unconfined")
	}

	container := pod.Spec.Containers[0]
	if container.Name != "buildkit" {
		t.Fatalf("the annotation names the container %q, but the container is %q", "buildkit", container.Name)
	}
	sc := container.SecurityContext
	if sc == nil || sc.SeccompProfile == nil {
		t.Fatalf("the builder has no seccomp profile: %+v", sc)
	}
	if sc.SeccompProfile.Type != corev1.SeccompProfileTypeUnconfined {
		t.Errorf("seccomp profile is %q, want %q", sc.SeccompProfile.Type, corev1.SeccompProfileTypeUnconfined)
	}
}

// hidingClient is a cache that has not seen one Release yet: every read of it
// answers NotFound, while the API server holds it.
type hidingClient struct {
	client.Client
	release string
}

func (c *hidingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*kitchenv1alpha1.Release); ok && key.Name == c.release {
		return apierrors.NewNotFound(kitchenv1alpha1.GroupVersion.WithResource("releases").GroupResource(), key.Name)
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// hidingReader misses one Release for its first `misses` reads, the way a
// direct read does that lands just before another build creates it.
type hidingReader struct {
	client.Reader
	release string
	misses  int
}

func (r *hidingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*kitchenv1alpha1.Release); ok && key.Name == r.release && r.misses > 0 {
		r.misses--
		return apierrors.NewNotFound(kitchenv1alpha1.GroupVersion.WithResource("releases").GroupResource(), key.Name)
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}
