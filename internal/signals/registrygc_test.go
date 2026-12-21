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

package signals

import (
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
)

// zotNoSpace is the error zot v2.1.22 logs for a collection on a full volume.
const zotNoSpace = "storage backend returned a permanent error: local: write " +
	"/var/lib/registry/shop/.uploads/0e562aba-953b-4416-b8c1-c7beed9da63a: no space left on device: write " +
	"/var/lib/registry/shop/.uploads/0e562aba-953b-4416-b8c1-c7beed9da63a: no space left on device"

// registryGCSnapshot is a registry whose collection failed five minutes ago
// for the named repositories, with its reserve released two hours ago — so
// before the failures, which the reserve has therefore not answered.
func registryGCSnapshot(state kitchenv1alpha1.RegistryReserveState, lastError string, failing ...string) *Snapshot {
	snapshot := newSnapshot()
	at := metav1.NewTime(snapshot.Now.Add(-5 * time.Minute))
	released := metav1.NewTime(snapshot.Now.Add(-2 * time.Hour))
	failures := make([]kitchenv1alpha1.RegistryGCFailure, 0, len(failing))
	for _, repository := range failing {
		failures = append(failures, kitchenv1alpha1.RegistryGCFailure{
			Repository: repository, At: at, NoSpace: strings.Contains(lastError, registryNoSpace),
		})
	}
	snapshot.Platform.Volumes = []kitchenv1alpha1.PlatformVolumeStatus{registryVolume()}
	snapshot.Platform.RegistryVolume = &kitchenv1alpha1.RegistryVolumeStatus{
		ObservedAt: &at,
		Reserve:    &kitchenv1alpha1.RegistryReserveStatus{State: state, Size: 1 << 30, ReleasedAt: &released},
		GC: &kitchenv1alpha1.RegistryGCStatus{
			Enabled: true, LastFailure: &at, LastError: lastError, Failing: failures,
		},
	}
	return snapshot
}

// expectWhole is a detail that kept every clause: bounded, and not cut.
func expectWhole(t *testing.T, finding Finding) {
	t.Helper()
	if len(finding.Detail) > MaxDetailLength || strings.HasSuffix(finding.Detail, "…") {
		t.Fatalf("the detail should be built to fit rather than cut (%d bytes): %s", len(finding.Detail), finding.Detail)
	}
}

// The incident: every repository's collection failing for lack of room after
// the reserve was spent, and nothing on the platform saying so.
func TestRegistryGCFailingSaysTheReserveIsSpentAndToGrowTheVolume(t *testing.T) {
	snapshot := registryGCSnapshot(kitchenv1alpha1.RegistryReserveReleased, zotNoSpace, "blog", "docs", "shop", "shop/worker")

	finding := expectOne(t, evaluate(t, SignalRegistryGCFailing, snapshot))
	if finding.Severity != SeverityCritical {
		t.Fatalf("severity = %q, want critical", finding.Severity)
	}
	if finding.Fingerprint != "registry.gc-failing/registry" {
		t.Fatalf("fingerprint = %q", finding.Fingerprint)
	}
	expectDetail(t, finding, "failed for 4 repositories (blog, docs, shop, shop/worker) 5m ago: no space left on device")
	expectDetail(t, finding, "it failed again after the reserve was released 2h ago, so the reserve is spent")
	expectDetail(t, finding, "POST /platform/storage/claims/"+testRegistryClaim+"/resize")
	expectDetail(t, finding, "then keep fewer releases")
	expectWhole(t, finding)
	if strings.Contains(finding.Detail, ".uploads") {
		t.Fatalf("the detail should carry the cause, not zot's whole error: %s", finding.Detail)
	}
	if finding.Evidence != EvidencePlatformStorage {
		t.Fatalf("evidence = %q", finding.Evidence)
	}
}

// TestRegistryGCFailingIsQuietOnceTheKeeperHasAnswered is #650's review
// finding 3, in the order it happens: fill/a fails for lack of space, the
// keeper releases the reserve for it, fill/b later in the same sweep is
// collected, and that frees enough to put the reserve back. fill/a's failure
// is answered — it waits for the next sweep — so nothing is raised, and in
// particular nothing claims the reserve is about to be released.
func TestRegistryGCFailingIsQuietOnceTheKeeperHasAnswered(t *testing.T) {
	snapshot := newSnapshot()
	failed := metav1.NewTime(snapshot.Now.Add(-10 * time.Minute))
	released := metav1.NewTime(failed.Add(time.Second))
	collected := metav1.NewTime(failed.Add(30 * time.Second))
	retaken := metav1.NewTime(failed.Add(40 * time.Second))
	snapshot.Platform.Volumes = []kitchenv1alpha1.PlatformVolumeStatus{registryVolume()}
	volume := &kitchenv1alpha1.RegistryVolumeStatus{
		ObservedAt: &collected,
		Reserve: &kitchenv1alpha1.RegistryReserveStatus{
			State: kitchenv1alpha1.RegistryReserveReleased, Size: 1 << 30, ReleasedAt: &released,
			Reason: "the registry's garbage collector failed for lack of space",
		},
		GC: &kitchenv1alpha1.RegistryGCStatus{
			Enabled: true, LastFailure: &failed, LastError: zotNoSpace, LastSuccess: &collected,
			Failing: []kitchenv1alpha1.RegistryGCFailure{{Repository: "fill/a", At: failed, NoSpace: true}},
		},
	}
	snapshot.Platform.RegistryVolume = volume

	// Released for it, fill/b not yet collected.
	expectNone(t, evaluate(t, SignalRegistryGCFailing, snapshot))

	// fill/b collected, the reserve back.
	volume.Reserve.State, volume.Reserve.CreatedAt, volume.ObservedAt = kitchenv1alpha1.RegistryReserveHeld, &retaken, &retaken
	expectNone(t, evaluate(t, SignalRegistryGCFailing, snapshot))

	// The next sweep fails fill/a again with the reserve still held: that is
	// a new failure the keeper has not read yet.
	again := metav1.NewTime(retaken.Add(time.Hour))
	snapshot.Now = again.Add(time.Minute)
	volume.GC.Failing[0].At = again
	finding := expectOne(t, evaluate(t, SignalRegistryGCFailing, snapshot))
	expectDetail(t, finding, "is released as soon as the keeper reads this")

	// The keeper read it and released the reserve; it is answered again.
	releasedAgain := metav1.NewTime(again.Add(time.Second))
	volume.Reserve.State, volume.Reserve.ReleasedAt = kitchenv1alpha1.RegistryReserveReleased, &releasedAgain
	expectNone(t, evaluate(t, SignalRegistryGCFailing, snapshot))

	// And the sweep after fails it once more: now the reserve is spent.
	spent := metav1.NewTime(releasedAgain.Add(time.Hour))
	snapshot.Now = spent.Add(time.Minute)
	volume.GC.Failing[0].At = spent
	finding = expectOne(t, evaluate(t, SignalRegistryGCFailing, snapshot))
	expectDetail(t, finding, "the reserve is spent")
}

func TestRegistryGCFailingWithTheReserveHeldSaysItIsAboutToBeReleased(t *testing.T) {
	finding := expectOne(t, evaluate(t, SignalRegistryGCFailing,
		registryGCSnapshot(kitchenv1alpha1.RegistryReserveHeld, zotNoSpace, "shop")))
	expectDetail(t, finding, "is released as soon as the keeper reads this")
	if strings.Contains(finding.Detail, "resize") {
		t.Fatalf("a reserve still to be released is the lever, not a resize: %s", finding.Detail)
	}
}

func TestRegistryGCFailingForAnotherReasonSaysItIsNotSpace(t *testing.T) {
	finding := expectOne(t, evaluate(t, SignalRegistryGCFailing,
		registryGCSnapshot(kitchenv1alpha1.RegistryReserveHeld, "permission denied", "shop")))
	expectDetail(t, finding, "1 repository (shop)")
	expectDetail(t, finding, ": permission denied")
	expectDetail(t, finding, "this is not a lack of space")
	expectDetail(t, finding, "the registry's log has the rest of the error")
}

func TestRegistryGCFailingWithNoReserveSaysSo(t *testing.T) {
	finding := expectOne(t, evaluate(t, SignalRegistryGCFailing,
		registryGCSnapshot(kitchenv1alpha1.RegistryReserveOff, zotNoSpace, "shop")))
	expectDetail(t, finding, "registry.reserve.size is 0")
	expectDetail(t, finding, "resize")

	// A registry with no volume of its own keeps no reserve for that reason,
	// and has no volume to grow.
	snapshot := registryGCSnapshot(kitchenv1alpha1.RegistryReserveOff, zotNoSpace, "shop")
	snapshot.Platform.Volumes = nil
	finding = expectOne(t, evaluate(t, SignalRegistryGCFailing, snapshot))
	expectDetail(t, finding, "its volume is the pod's own, not a persistent one")
	expectDetail(t, finding, "registry.persistence.enabled")
	if strings.Contains(finding.Detail, "size is 0") || strings.Contains(finding.Detail, "grow it on") {
		t.Fatalf("an ephemeral volume is neither sized at 0 nor growable: %s", finding.Detail)
	}
}

// TestRegistryGCFailingNeverCutsItsLever is #650's review finding 4: long
// names, many of them, zot's whole error and a stale keeper together used to
// run past the bound and lose the lever and the staleness.
func TestRegistryGCFailingNeverCutsItsLever(t *testing.T) {
	names := []string{"customer-portal", "customer-portal/worker", "marketing-site", "marketing-site/worker",
		"internal-tools/billing-reconciler", "internal-tools/billing-reconciler/cron"}
	for _, lastError := range []string{zotNoSpace, "storage backend returned a permanent error: " + strings.Repeat("x", 300)} {
		snapshot := registryGCSnapshot(kitchenv1alpha1.RegistryReserveReleased, lastError, names...)
		snapshot.Platform.RegistryVolume.Error = "Get \"http://kitchen-registry.kitchen-system.svc:5001/status\": " +
			"dial tcp 10.96.12.34:5001: connect: connection refused"
		finding := expectOne(t, evaluate(t, SignalRegistryGCFailing, snapshot))
		expectWhole(t, finding)
		expectDetail(t, finding, "the keeper has not answered for 5m")
		expectDetail(t, finding, "customer-portal")
		expectDetail(t, finding, " more)")
		if strings.Contains(lastError, registryNoSpace) {
			expectDetail(t, finding, "then keep fewer releases")
		} else {
			expectDetail(t, finding, "the registry's log has the rest of the error")
		}
	}
}

// platform.volume-filling for the registry names whose builds fill it.
func TestPlatformVolumeFillingNamesTheLargestRepositories(t *testing.T) {
	snapshot := platformVolumeSnapshot(0.93, registryVolume())
	snapshot.Platform.RegistryVolume = &kitchenv1alpha1.RegistryVolumeStatus{
		Largest: []kitchenv1alpha1.RegistryRepositoryUsage{
			{Repository: "shop", Bytes: 9 << 30}, {Repository: "blog/worker", Bytes: 3 << 29},
			{Repository: "docs", Bytes: 500 << 20}, {Repository: "tiny", Bytes: 1 << 20},
		},
	}
	finding := expectOne(t, evaluate(t, SignalPlatformVolumeFilling, snapshot))
	expectDetail(t, finding, "largest repositories: shop (9.0Gi), blog/worker (1.5Gi), docs (500Mi), tiny (1.0Mi)")
	expectDetail(t, finding, "keep fewer releases per project")
	expectWhole(t, finding)

	// Ten realistic names, more than fit: as many as do, the rest counted,
	// and the lever intact.
	snapshot.Platform.RegistryVolume.Largest = nil
	for i := range 10 {
		snapshot.Platform.RegistryVolume.Largest = append(snapshot.Platform.RegistryVolume.Largest,
			kitchenv1alpha1.RegistryRepositoryUsage{
				Repository: fmt.Sprintf("customer-portal-%d/background-worker", i), Bytes: int64(10-i) << 30,
			})
	}
	finding = expectOne(t, evaluate(t, SignalPlatformVolumeFilling, snapshot))
	expectDetail(t, finding, "largest repositories: customer-portal-0/background-worker (10Gi), "+
		"customer-portal-1/background-worker (9.0Gi)")
	expectDetail(t, finding, " more")
	expectDetail(t, finding, "keep fewer releases per project")
	expectWhole(t, finding)

	// The database's volume is nobody's repositories.
	database := registryVolume()
	database.Component, database.StatefulSet, database.Claims = "postgres", "kitchen-postgres", []string{"data-kitchen-postgres-0"}
	snapshot = platformVolumeSnapshot(0.93, database)
	snapshot.Platform.RegistryVolume = &kitchenv1alpha1.RegistryVolumeStatus{
		Largest: []kitchenv1alpha1.RegistryRepositoryUsage{{Repository: "shop", Bytes: 9 << 30}},
	}
	if finding := expectOne(t, evaluate(t, SignalPlatformVolumeFilling, snapshot)); strings.Contains(finding.Detail, "shop") {
		t.Fatalf("the database's volume should not name registry repositories: %s", finding.Detail)
	}
}

func TestRegistryGCFailingClearsOnceNothingIsFailing(t *testing.T) {
	snapshot := registryGCSnapshot(kitchenv1alpha1.RegistryReserveHeld, zotNoSpace)
	succeeded := metav1.NewTime(snapshot.Now)
	snapshot.Platform.RegistryVolume.GC.LastSuccess = &succeeded
	expectNone(t, evaluate(t, SignalRegistryGCFailing, snapshot))

	off := registryGCSnapshot(kitchenv1alpha1.RegistryReserveHeld, zotNoSpace, "shop")
	off.Platform.RegistryVolume.GC.Enabled = false
	expectNone(t, evaluate(t, SignalRegistryGCFailing, off))

	expectNone(t, evaluate(t, SignalRegistryGCFailing, newSnapshot()))
}

func TestRegistryGCFailingOwnsUpToAStaleReport(t *testing.T) {
	snapshot := registryGCSnapshot(kitchenv1alpha1.RegistryReserveHeld, "permission denied", "shop")
	snapshot.Platform.RegistryVolume.Error = "the registry's volume keeper did not answer"
	finding := expectOne(t, evaluate(t, SignalRegistryGCFailing, snapshot))
	expectDetail(t, finding, "the keeper has not answered for 5m")
}

// TestRegistryGCFailingIsNotSilencedByAReserveDatedInTheFuture is #650's
// review finding N2, as rendered: the reserve released two hours ago, a
// creation time two hours ahead — a storage server's clock running fast —
// and a failure five minutes ago. The reserve is spent, and saying nothing
// would leave a stuck registry silent.
func TestRegistryGCFailingIsNotSilencedByAReserveDatedInTheFuture(t *testing.T) {
	snapshot := registryGCSnapshot(kitchenv1alpha1.RegistryReserveReleased, zotNoSpace, "shop")
	ahead := metav1.NewTime(snapshot.Now.Add(2 * time.Hour))
	snapshot.Platform.RegistryVolume.Reserve.CreatedAt = &ahead
	finding := expectOne(t, evaluate(t, SignalRegistryGCFailing, snapshot))
	expectDetail(t, finding, "the reserve is spent")

	// Held, its creation is what answered the failure.
	held := registryGCSnapshot(kitchenv1alpha1.RegistryReserveHeld, zotNoSpace, "shop")
	created := metav1.NewTime(held.Now.Add(-time.Minute))
	held.Platform.RegistryVolume.Reserve.CreatedAt = &created
	expectNone(t, evaluate(t, SignalRegistryGCFailing, held))
}
