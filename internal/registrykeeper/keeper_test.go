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
package registrykeeper

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
)

// TestACollectionFailingForLackOfSpaceReleasesTheReserve is the case the
// reserve exists for: pushes fill the volume to nothing while the reserve is
// held, the collector fails on its next run, and the keeper gives it the room
// in the middle of that run.
func TestACollectionFailingForLackOfSpaceReleasesTheReserve(t *testing.T) {
	volume := &fakeVolume{free: 5 * gib, capacity: 20 * gib}
	keeper := &Keeper{
		Root:    "/var/lib/registry",
		Reserve: newTestReserve(volume, gib, 128*mib),
		GC:      &GCTracker{Enabled: true, Interval: time.Hour},
		Now:     func() time.Time { return time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC) },
		wake:    make(chan struct{}, 1),
	}
	keeper.Reserve.Start()
	keeper.Reserve.Check()
	volume.free = 0

	keeper.observe([]byte(zotRequest))
	if keeper.Report().Reserve.State != ReserveHeld {
		t.Fatal("a line that is not the collector's should change nothing")
	}
	keeper.observe([]byte(zotGCFailure))
	report := keeper.Report()
	if report.Reserve.State != ReserveReleased || report.Reserve.FreeBytes != gib {
		t.Fatalf("the collector failing for lack of space should release the reserve, got %+v", report.Reserve)
	}
	if len(report.GC.Failing) != 1 || report.GC.Failing[0].Repository != testRepository || !report.GC.Failing[0].NoSpace {
		t.Fatalf("shop should be failing, got %+v", report.GC)
	}

	// A replayed failure — the run before already answered it — releases
	// nothing, though it is known.
	keeper.Reserve.Check()
	volume.free = 5 * gib
	keeper.Reserve.Check()
	if keeper.Reserve.Report().State != ReserveHeld {
		t.Fatal("the reserve should be back once there is room")
	}
	keeper.replay([]byte(zotGCFailure))
	if keeper.Report().Reserve.State != ReserveHeld {
		t.Fatal("a line from a previous run of the keeper should not release the reserve again")
	}

	keeper.observe([]byte(zotGCSuccess))
	select {
	case <-keeper.wake:
	default:
		t.Fatal("a collection that succeeded should wake the reserve check, since there may be room again")
	}
}

func TestTheReportIsServedAsJSON(t *testing.T) {
	keeper := &Keeper{
		Reserve: newTestReserve(&fakeVolume{free: 5 * gib, capacity: 20 * gib}, 0, 0),
		GC:      &GCTracker{},
		usage:   &UsageReport{Repositories: []RepositoryUsage{{Repository: testRepository, Bytes: 42}}},
	}
	keeper.Reserve.Check()
	recorder := httptest.NewRecorder()
	keeper.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, StatusPath, nil))
	var report Report
	if err := json.Unmarshal(recorder.Body.Bytes(), &report); err != nil || recorder.Code != http.StatusOK {
		t.Fatalf("got %d %s: %v", recorder.Code, recorder.Body, err)
	}
	if report.Reserve.State != ReserveOff || report.GC.Enabled || report.Usage.Repositories[0].Bytes != 42 {
		t.Fatalf("the report should carry the keeper's state, got %+v", report)
	}
}

// TestAKeeperRestartedAfterARelease is #650's review finding N1 end to end:
// the collector fails for lack of space, the keeper releases the reserve, its
// container restarts — the reserve file gone, the log replayed — and the
// report it then gives still says the reserve was released for that failure,
// which the platform therefore reads as answered rather than as a volume that
// never had room.
func TestAKeeperRestartedAfterARelease(t *testing.T) {
	logs := t.TempDir()
	clock := time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)
	keeperFor := func(volume *fakeVolume) *Keeper {
		reserve := newTestReserve(volume, gib, 128*mib)
		reserve.StatePath = filepath.Join(logs, "zot.log.reserve.json")
		return &Keeper{
			Root: "/var/lib/registry", Reserve: reserve,
			GC:  &GCTracker{Enabled: true, Interval: time.Hour},
			Now: func() time.Time { return clock }, wake: make(chan struct{}, 1),
		}
	}
	volume := &fakeVolume{free: 5 * gib, capacity: 20 * gib}
	first := keeperFor(volume)
	first.Reserve.Start()
	first.Reserve.Check()
	volume.free = 0
	first.observe([]byte(zotGCFailure))
	before := first.Report()
	if before.Reserve.State != ReserveReleased {
		t.Fatalf("the failure should release the reserve, got %+v", before.Reserve)
	}

	restarted := keeperFor(volume)
	restarted.Reserve.Start()
	restarted.Reserve.Check()
	restarted.replay([]byte(zotGCFailure))
	after := restarted.Report()
	if after.Reserve.State != ReserveReleased || after.Reserve.ReleasedAt == nil ||
		!after.Reserve.ReleasedAt.Equal(*before.Reserve.ReleasedAt) || after.Reserve.Reason != before.Reserve.Reason {
		t.Fatalf("a restarted keeper should still say the reserve was released, got %+v, want %+v",
			after.Reserve, before.Reserve)
	}

	// As the operator records it and the signal reads it.
	releasedAt := metav1.NewTime(*after.Reserve.ReleasedAt)
	status := &kitchenv1alpha1.RegistryVolumeStatus{
		Reserve: &kitchenv1alpha1.RegistryReserveStatus{
			State: kitchenv1alpha1.RegistryReserveState(after.Reserve.State), ReleasedAt: &releasedAt,
		},
	}
	failure := after.GC.Failing[0]
	if !status.Answered(kitchenv1alpha1.RegistryGCFailure{
		Repository: failure.Repository, At: metav1.NewTime(failure.At), NoSpace: failure.NoSpace,
	}) {
		t.Fatalf("the replayed failure should still be the one the reserve was released for: %+v", failure)
	}
}
