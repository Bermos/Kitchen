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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/registrykeeper"
)

func TestTheKeeperIsAddressedOnTheRegistrysService(t *testing.T) {
	registry := resolveRegistry(pruneKitchen())
	if got, want := registryKeeperURL(registry), "http://kitchen-registry.kitchen-system.svc:5001/status"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestTheKeepersReportLandsOnTheSingleton(t *testing.T) {
	failedAt := time.Date(2026, 12, 21, 10, 0, 1, 0, time.UTC)
	report := registrykeeper.Report{
		Reserve: registrykeeper.ReserveReport{
			State: registrykeeper.ReserveReleased, Size: 1 << 30, Floor: 128 << 20,
			Reason: "the registry's garbage collector failed for lack of space", ReleasedAt: &failedAt,
			FreeBytes: 123,
		},
		GC: registrykeeper.GCReport{
			Enabled: true, LastFailure: &failedAt, LastError: "no space left on device", Failing: []registrykeeper.GCFailure{
				{Repository: "storefront", At: failedAt, NoSpace: true},
			},
		},
		Usage: &registrykeeper.UsageReport{MeasuredAt: failedAt, Repositories: []registrykeeper.RepositoryUsage{
			{Repository: "storefront", Bytes: 9 << 30}, {Repository: "blog", Bytes: 1 << 30},
		}},
	}
	var down atomic.Bool
	keeper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() || r.URL.Path != registrykeeper.StatusPath {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(report)
	}))
	defer keeper.Close()

	var patches atomic.Int32
	c := fake.NewClientBuilder().WithScheme(registryPruneScheme(t)).WithObjects(pruneKitchen()).
		WithStatusSubresource(&kitchenv1alpha1.Kitchen{}).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object,
				patch client.Patch, opts ...client.SubResourcePatchOption) error {
				patches.Add(1)
				return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			},
		}).Build()
	now := time.Date(2026, 12, 21, 10, 5, 0, 0, time.UTC)
	watcher := &RegistryKeeperWatcher{Client: c, URL: keeper.URL + registrykeeper.StatusPath,
		Now: func() time.Time { return now }}
	read := func() *kitchenv1alpha1.RegistryVolumeStatus {
		t.Helper()
		kitchen := &kitchenv1alpha1.Kitchen{}
		if err := c.Get(context.Background(), types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
			t.Fatal(err)
		}
		return kitchen.Status.RegistryVolume
	}

	if err := watcher.ObserveOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	expectRecordedReport(t, read(), failedAt)

	// The same answer a minute later writes nothing.
	now = now.Add(time.Minute)
	if err := watcher.ObserveOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := patches.Load(); got != 1 {
		t.Fatalf("an unchanged report should not rewrite the singleton, got %d writes", got)
	}

	// A keeper that stops answering keeps the last answer, with the reason.
	down.Store(true)
	now = now.Add(time.Hour)
	if err := watcher.ObserveOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := read()
	if !strings.Contains(status.Error, "503") || status.GC == nil || len(status.GC.Failing) != 1 {
		t.Fatalf("a keeper that did not answer should leave the failure standing beside the error, got %+v", status)
	}
	if !status.ObservedAt.Time.Equal(time.Date(2026, 12, 21, 10, 5, 0, 0, time.UTC)) {
		t.Fatalf("observedAt is when the keeper last answered, got %v", status.ObservedAt)
	}
	writes := patches.Load()
	now = now.Add(time.Hour)
	if err := watcher.ObserveOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if patches.Load() != writes {
		t.Fatal("a keeper that stays down should not rewrite the singleton every pass")
	}

	// Recovered: the collector succeeded, the reserve is back.
	down.Store(false)
	report.GC.Failing = nil
	report.Reserve.State, report.Reserve.Reason = registrykeeper.ReserveHeld, ""
	if err := watcher.ObserveOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	status = read()
	if status.Error != "" || len(status.GC.Failing) != 0 || status.Reserve.State != kitchenv1alpha1.RegistryReserveHeld {
		t.Fatalf("a recovered keeper should clear the error and the failure, got %+v", status)
	}
}

func TestAPlatformWithoutARegistryHasNoVolumeStatus(t *testing.T) {
	kitchen := pruneKitchen()
	kitchen.Spec.Registry.Enabled = false
	kitchen.Status.RegistryVolume = &kitchenv1alpha1.RegistryVolumeStatus{Error: "left over"}
	c := fake.NewClientBuilder().WithScheme(registryPruneScheme(t)).WithObjects(kitchen).
		WithStatusSubresource(&kitchenv1alpha1.Kitchen{}).Build()
	watcher := &RegistryKeeperWatcher{Client: c, URL: "http://127.0.0.1:1/never"}
	if err := watcher.ObserveOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := &kitchenv1alpha1.Kitchen{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: KitchenSingletonName}, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.RegistryVolume != nil {
		t.Fatalf("a platform that turned its registry off should drop the field, got %+v", got.Status.RegistryVolume)
	}
}

// expectRecordedReport is the report above, as the singleton records it.
func expectRecordedReport(t *testing.T, status *kitchenv1alpha1.RegistryVolumeStatus, failedAt time.Time) {
	t.Helper()
	if status == nil || status.Reserve.State != kitchenv1alpha1.RegistryReserveReleased ||
		status.Reserve.ReleasedAt == nil || !strings.Contains(status.Reserve.Reason, "garbage collector") {
		t.Fatalf("the reserve's state should be on the singleton, got %+v", status)
	}
	if status.GC == nil || len(status.GC.Failing) != 1 || status.GC.LastError != "no space left on device" ||
		!status.GC.Failing[0].NoSpace || !status.GC.Failing[0].At.Time.Equal(failedAt) ||
		!status.Answered(status.GC.Failing[0]) {
		t.Fatalf("the collector's failure should be on the singleton, got %+v", status.GC)
	}
	if len(status.Largest) != 2 || status.Largest[0].Repository != "storefront" || status.LargestMeasuredAt == nil {
		t.Fatalf("the largest repositories should be on the singleton, got %+v", status.Largest)
	}
}
