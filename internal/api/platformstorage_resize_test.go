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
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"k8s.io/apimachinery/pkg/runtime"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/controller"
)

// Growing one of the platform's own volumes, against what #533 asks of it: the
// operation exists in the API rather than as four kubectl invocations, it is
// refused where it cannot work rather than accepted and quietly abandoned, and
// the screen can tell one from the other before anybody presses anything.

const (
	storeClaimName   = "data-kitchen-clickhouse-0"
	storeSetName     = "kitchen-clickhouse"
	expandingClass   = "fast-expands"
	fixedClass       = "fast-fixed"
	resizeRoute      = "/api/v1/platform/storage/claims/" + storeClaimName + "/resize"
	twentyGigabytes  = "20Gi"
	requestForEighty = `{"size": "80Gi"}`
)

// storageFixtures is one platform StatefulSet, the claim its template made,
// and two storage classes: one that expands and one that does not.
func storageFixtures(className string) []runtime.Object {
	return storageFixturesInPhase(className, corev1.ClaimBound)
}

// storageFixturesInPhase is the same, with the claim in a phase of the
// caller's choosing — an unbound claim cannot be expanded at all.
func storageFixturesInPhase(className string, phase corev1.PersistentVolumeClaimPhase) []runtime.Object {
	return []runtime.Object{
		&storagev1.StorageClass{
			ObjectMeta:           metav1.ObjectMeta{Name: expandingClass},
			Provisioner:          "kitchen.test/none",
			AllowVolumeExpansion: ptr.To(true),
		},
		&storagev1.StorageClass{
			ObjectMeta:           metav1.ObjectMeta{Name: fixedClass},
			Provisioner:          "kitchen.test/none",
			AllowVolumeExpansion: ptr.To(false),
		},
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   controller.PlatformNamespace,
				Name:        storeSetName,
				Annotations: map[string]string{controller.StorageSizeAnnotation: twentyGigabytes},
			},
			Spec: appsv1.StatefulSetSpec{
				VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{
					ObjectMeta: metav1.ObjectMeta{Name: "data"},
				}},
			},
		},
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: controller.PlatformNamespace,
				Name:      storeClaimName,
			},
			Spec: corev1.PersistentVolumeClaimSpec{
				StorageClassName: ptr.To(className),
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(twentyGigabytes)},
				},
			},
			Status: corev1.PersistentVolumeClaimStatus{
				Phase:    phase,
				Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(twentyGigabytes)},
			},
		},
	}
}

func TestResizingAPlatformVolumeRecordsTheSizeAndAnswersAccepted(t *testing.T) {
	h := newHarness(t, nil, append(fixtures(), storageFixtures(expandingClass)...)...)

	res := h.do(t, http.MethodPost, resizeRoute, requestForEighty)
	if res.Code != http.StatusAccepted {
		t.Fatalf("POST resize = %d: %s", res.Code, res.Body.String())
	}
	accepted := decode[resizeAcceptedView](t, res)
	if accepted.StatefulSet != storeSetName || accepted.Desired != "80Gi" || accepted.Current != twentyGigabytes {
		t.Fatalf("the answer says what was accepted against what is running: %+v", accepted)
	}

	// The route writes a size and nothing else — everything that has to happen
	// in order is the operator's, which is why this answers 202.
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := h.server.Client.Get(context.Background(),
		types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
		t.Fatal(err)
	}
	asked, ok := kitchen.Spec.Storage.Volumes[storeSetName]
	if !ok || asked.Cmp(resource.MustParse("80Gi")) != 0 {
		t.Fatalf("the singleton carries the size the operator acts on: %+v", kitchen.Spec.Storage)
	}

	claim := &corev1.PersistentVolumeClaim{}
	if err := h.server.Client.Get(context.Background(),
		types.NamespacedName{Namespace: controller.PlatformNamespace, Name: storeClaimName}, claim); err != nil {
		t.Fatal(err)
	}
	if got := claim.Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != twentyGigabytes {
		t.Errorf("the API expands nothing itself; the reconciler does: %s", got.String())
	}
}

func TestResizingAPlatformVolumeRefusesWhatCannotWork(t *testing.T) {
	for _, refusal := range []struct {
		name      string
		className string
		route     string
		body      string
		unbound   bool
		says      string
	}{
		{
			name:      "a size at or below what it already asks for",
			className: expandingClass,
			route:     resizeRoute,
			body:      `{"size": "10Gi"}`,
			says:      "only ever grown",
		},
		{
			name:      "a size that is not a size",
			className: expandingClass,
			route:     resizeRoute,
			body:      `{"size": "lots"}`,
			says:      "positive Kubernetes quantity",
		},
		{
			name:      "a storage class that does not expand",
			className: fixedClass,
			route:     resizeRoute,
			body:      requestForEighty,
			says:      fixedClass + " does not allow volume expansion",
		},
		{
			name:      "a volume no platform workload created",
			className: expandingClass,
			route:     "/api/v1/platform/storage/claims/somebody-elses/resize",
			body:      requestForEighty,
			says:      "not one of the platform's own volumes",
		},
		{
			// Growing cannot be undone, so a step big enough to be a typed
			// unit rather than a decision is refused with the ceiling.
			name:      "a size more than eight times the current one",
			className: expandingClass,
			route:     resizeRoute,
			body:      `{"size": "500Gi"}`,
			says:      "times that",
		},
		{
			name:      "a claim that is not bound",
			className: expandingClass,
			route:     resizeRoute,
			body:      requestForEighty,
			unbound:   true,
			says:      "can only be grown once it is bound",
		},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			phase := corev1.ClaimBound
			if refusal.unbound {
				phase = corev1.ClaimPending
			}
			objects := append(fixtures(), storageFixturesInPhase(refusal.className, phase)...)
			if strings.Contains(refusal.route, "somebody-elses") {
				objects = append(objects, &corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: controller.PlatformNamespace, Name: "somebody-elses",
					},
					Spec: corev1.PersistentVolumeClaimSpec{
						StorageClassName: ptr.To(expandingClass),
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse(twentyGigabytes),
							},
						},
					},
					Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
				})
			}
			h := newHarness(t, nil, objects...)

			res := h.do(t, http.MethodPost, refusal.route, refusal.body)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("POST resize = %d, want 400: %s", res.Code, res.Body.String())
			}
			if !strings.Contains(res.Body.String(), refusal.says) {
				t.Errorf("the refusal has to say why: %s", res.Body.String())
			}

			// Nothing was written on the way to a refusal.
			kitchen := &kitchenv1alpha1.Kitchen{}
			if err := h.server.Client.Get(context.Background(),
				types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
				t.Fatal(err)
			}
			if len(kitchen.Spec.Storage.Volumes) != 0 {
				t.Errorf("a refused resize records nothing: %+v", kitchen.Spec.Storage)
			}
		})
	}
}

// A project's claim is not in the platform's namespace, so the route does not
// find it at all — 404, like everything else in this API a caller may not act
// on, rather than a 400 explaining what it would have refused.
func TestResizingAVolumeOutsideThePlatformsNamespaceIsNotFound(t *testing.T) {
	project := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kitchen-shop", Name: "shop-data"},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: ptr.To(expandingClass),
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(twentyGigabytes)},
			},
		},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
	h := newHarness(t, nil, append(append(fixtures(), storageFixtures(expandingClass)...), project)...)

	res := h.do(t, http.MethodPost, "/api/v1/platform/storage/claims/shop-data/resize", requestForEighty)
	if res.Code != http.StatusNotFound {
		t.Fatalf("POST resize on a project's claim = %d, want 404: %s", res.Code, res.Body.String())
	}
}

func TestPlatformStorageSaysWhetherAVolumeCanBeGrownAndWhatIsHappeningToIt(t *testing.T) {
	h := newHarness(t, nil, append(fixtures(), storageFixtures(fixedClass)...)...)

	kitchen := &kitchenv1alpha1.Kitchen{}
	ctx := context.Background()
	if err := h.server.Client.Get(ctx,
		types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
		t.Fatal(err)
	}
	kitchen.Status.Storage = &kitchenv1alpha1.PlatformStorageStatus{
		Volumes: []kitchenv1alpha1.PlatformVolumeStatus{{
			StatefulSet: storeSetName,
			Claims:      []string{storeClaimName},
			Current:     twentyGigabytes,
			Desired:     "80Gi",
			Phase:       "Blocked",
			Message:     "growing this volume from 20Gi to 80Gi needs a storage class that allows volume expansion",
		}},
	}
	if err := h.server.Client.Update(ctx, kitchen); err != nil {
		t.Fatal(err)
	}

	res := h.do(t, http.MethodGet, "/api/v1/platform/storage", "")
	if res.Code != http.StatusOK {
		t.Fatalf("GET /platform/storage = %d: %s", res.Code, res.Body.String())
	}
	body := decode[platformStorageBody](t, res)

	var store volumeView
	for _, item := range body.Items {
		if item.Name == storeClaimName {
			store = item
		}
	}
	if store.Expandable == nil || *store.Expandable {
		t.Fatalf("a class that does not expand is answered as a no, not as a silence: %+v", store.Expandable)
	}
	if store.Resize == nil || store.Resize.Phase != "Blocked" || store.Resize.Desired != "80Gi" {
		t.Fatalf("the row carries what the platform is doing about its size: %+v", store.Resize)
	}
	if !strings.Contains(store.Resize.Message, "allows volume expansion") {
		t.Errorf("and why it is not doing it: %+v", store.Resize)
	}
}

// The registry's volume is the number the prune pass exists to keep down, so
// what the pass did is on the screen that draws it.
func TestPlatformStorageSaysWhatTheRegistryPruneDid(t *testing.T) {
	h := newHarness(t, nil, fixtures()...)
	ctx := context.Background()

	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := h.server.Client.Get(ctx, types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
		t.Fatal(err)
	}
	kitchen.Spec.Registry.Enabled = true
	if err := h.server.Client.Update(ctx, kitchen); err != nil {
		t.Fatal(err)
	}

	res := h.do(t, http.MethodGet, "/api/v1/platform/storage", "")
	if res.Code != http.StatusOK {
		t.Fatalf("GET /platform/storage = %d: %s", res.Code, res.Body.String())
	}
	if body := decode[platformStorageBody](t, res); body.Registry == nil || !body.Registry.Enabled ||
		body.Registry.LastPass != nil {
		t.Fatalf("a registry no pass has run against yet is on, and says nothing more: %+v", body.Registry)
	}

	if err := h.server.Client.Get(ctx, types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
		t.Fatal(err)
	}
	pass := metav1.NewTime(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
	kitchen.Status.RegistryPrune = &kitchenv1alpha1.RegistryPruneStatus{
		LastPass: &pass, Repositories: 3, Kept: 12, Removed: 40, Protected: 1,
		Missing: []kitchenv1alpha1.RegistryMissingImage{{
			Project: "shop", Release: "shop-rel-a", Image: "registry.apps.example.com/shop:a@sha256:1",
			Environments: []string{"shop-production"},
		}},
		Message: "3 repositories: 12 tags kept, 40 removed",
		// The latest attempt failed after that pass completed.
		LastAttempt: ptr.To(metav1.NewTime(pass.Add(15 * time.Minute))),
		Error:       "the registry's repositories could not be listed: connection refused",
	}
	kitchen.Spec.Builds.ReleaseRetention = 5
	if err := h.server.Client.Update(ctx, kitchen); err != nil {
		t.Fatal(err)
	}

	body := decode[platformStorageBody](t, h.do(t, http.MethodGet, "/api/v1/platform/storage", ""))
	registry := body.Registry
	if registry == nil || registry.Removed != 40 || registry.ReleaseRetention != 5 ||
		registry.LastPass == nil || !registry.LastPass.Equal(pass.Time) {
		t.Fatalf("the pass is not on the screen: %+v", registry)
	}
	if registry.Error == "" || registry.LastAttempt == nil || !registry.LastAttempt.After(*registry.LastPass) {
		t.Errorf("a failing pass is on the screen, beside the last one that completed: %+v", registry)
	}
	if len(registry.Missing) != 1 || registry.Missing[0].Environments[0] != "shop-production" {
		t.Errorf("a missing image names the environment that runs it: %+v", registry.Missing)
	}

	kitchen.Spec.Registry.Enabled = false
	if err := h.server.Client.Update(ctx, kitchen); err != nil {
		t.Fatal(err)
	}
	if body := decode[platformStorageBody](t, h.do(t, http.MethodGet, "/api/v1/platform/storage", "")); body.Registry != nil {
		t.Errorf("a platform with no registry of its own draws no registry block: %+v", body.Registry)
	}
}

// Beside what the pass removed, whether the registry is managing to reclaim
// it: the keeper's reserve, the collector's failures, and who takes the room.
func TestPlatformStorageSaysWhetherTheRegistryCanCleanUp(t *testing.T) {
	h := newHarness(t, nil, fixtures()...)
	ctx := context.Background()

	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := h.server.Client.Get(ctx, types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
		t.Fatal(err)
	}
	kitchen.Spec.Registry.Enabled = true
	if err := h.server.Client.Update(ctx, kitchen); err != nil {
		t.Fatal(err)
	}
	if body := decode[platformStorageBody](t, h.do(t, http.MethodGet, "/api/v1/platform/storage", "")); body.Registry == nil ||
		body.Registry.Volume != nil {
		t.Fatalf("a keeper the operator has not read yet draws no volume block: %+v", body.Registry)
	}

	failed := metav1.NewTime(time.Date(2026, 12, 20, 12, 5, 0, 0, time.UTC))
	kitchen.Status.RegistryVolume = &kitchenv1alpha1.RegistryVolumeStatus{
		ObservedAt: &failed,
		Reserve: &kitchenv1alpha1.RegistryReserveStatus{
			State: kitchenv1alpha1.RegistryReserveReleased, Size: 1 << 30, Floor: 128 << 20, ReleasedAt: &failed,
			Reason: "the registry's garbage collector failed for lack of space",
		},
		GC: &kitchenv1alpha1.RegistryGCStatus{
			Enabled: true, LastFailure: &failed, LastError: "no space left on device", Failing: []kitchenv1alpha1.RegistryGCFailure{
				{Repository: "blog", At: failed, NoSpace: true},
			},
		},
		Largest: []kitchenv1alpha1.RegistryRepositoryUsage{{Repository: "blog", Bytes: 9 << 30}},
	}
	if err := h.server.Client.Update(ctx, kitchen); err != nil {
		t.Fatal(err)
	}

	res := h.do(t, http.MethodGet, "/api/v1/platform/storage", "")
	volume := decode[platformStorageBody](t, res).Registry.Volume
	if volume == nil || volume.Reserve == nil || volume.Reserve.State != kitchenv1alpha1.RegistryReserveReleased ||
		volume.Reserve.ReleasedAt == nil || !volume.Reserve.ReleasedAt.Equal(failed.Time) {
		t.Fatalf("the reserve is on the screen: %+v", volume)
	}
	if volume.GC == nil || !volume.GC.Enabled || len(volume.GC.Failing) != 1 || volume.GC.LastError == "" {
		t.Fatalf("the collector's failure is on the screen: %+v", volume.GC)
	}
	// Released for it at the moment it failed: answered, so the screen draws
	// it recovering and registry.gc-failing stays quiet.
	if failure := volume.GC.Failing[0]; failure.Repository != "blog" || !failure.NoSpace || !failure.Answered ||
		!failure.At.Equal(failed.Time) {
		t.Errorf("the failure carries its time, its cause and whether the keeper answered it: %+v", failure)
	}
	if len(volume.Largest) != 1 || volume.Largest[0].Bytes != 9<<30 {
		t.Errorf("the largest repositories are on the screen: %+v", volume.Largest)
	}
	raw := h.do(t, http.MethodGet, "/api/v1/platform/storage", "").Body.String()
	if !strings.Contains(raw, `"volume":{"observedAt":"2026-12-20T12:05:00Z"`) || strings.Contains(raw, `"createdAt"`) {
		t.Errorf("times are UTC and an absent one is absent, not zero: %s", raw)
	}
}
