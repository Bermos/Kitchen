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
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	mib = int64(1) << 20
	gib = int64(1) << 30
)

// fakeVolume is a volume that is a number: the reserve takes its size out of
// the free space while it exists.
type fakeVolume struct {
	free, capacity int64
	files          map[string]int64
	written        time.Time
	allocateErr    error
	removeErr      error
}

func (v *fakeVolume) Usage(string) (int64, int64, error) { return v.free, v.capacity, nil }

func (v *fakeVolume) Allocate(path string, size int64) error {
	if v.allocateErr != nil {
		return v.allocateErr
	}
	if v.files == nil {
		v.files = map[string]int64{}
	}
	v.files[path] = size
	v.free -= size
	return nil
}

func (v *fakeVolume) Exists(path string) (bool, int64, time.Time, error) {
	size, ok := v.files[path]
	return ok, size, v.written, nil
}

func (v *fakeVolume) Remove(path string) error {
	if v.removeErr != nil {
		return v.removeErr
	}
	if size, ok := v.files[path]; ok {
		v.free += size
		delete(v.files, path)
	}
	return nil
}

func newTestReserve(v *fakeVolume, size, floor int64) *Reserve {
	clock := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	return &Reserve{Dir: "/var/lib/registry", Size: size, Floor: floor, fs: v,
		now: func() time.Time { clock = clock.Add(time.Second); return clock }}
}

func TestTheReserveIsCreatedOnlyOnceTheFloorAndTheReserveBothFit(t *testing.T) {
	volume := &fakeVolume{free: gib, capacity: 20 * gib}
	reserve := newTestReserve(volume, gib, 128*mib)
	reserve.Start()
	reserve.Check()
	report := reserve.Report()
	if report.State != ReserveWaiting {
		t.Fatalf("1 GiB free cannot hold a 1 GiB reserve above a 128 MiB floor, yet the reserve is %s", report.State)
	}
	if !strings.Contains(report.Reason, "1.1 GiB") {
		t.Errorf("a waiting reserve should say how much room it waits for, got %q", report.Reason)
	}

	volume.free = gib + 128*mib
	reserve.Check()
	if got := reserve.Report(); got.State != ReserveHeld || got.FreeBytes != 128*mib || got.CreatedAt == nil {
		t.Fatalf("with exactly the floor plus the reserve free it should be held and leave the floor, got %+v", got)
	}
}

// TestAVolumeFillingBelowTheFloorKeepsTheReserve is #650's review finding 1:
// releasing the reserve on free space alone hands it to the pushes filling
// the volume, and the collector then finds nothing when it runs. Only the
// collector failing for lack of space releases it.
func TestAVolumeFillingBelowTheFloorKeepsTheReserve(t *testing.T) {
	volume := &fakeVolume{free: 5 * gib, capacity: 20 * gib}
	reserve := newTestReserve(volume, gib, 128*mib)
	reserve.Start()
	reserve.Check()
	if reserve.Report().State != ReserveHeld {
		t.Fatalf("the reserve should be held on a volume with room, got %+v", reserve.Report())
	}

	for _, free := range []int64{100 * mib, 0} { // pushes filled the volume
		volume.free = free
		reserve.Check()
		if got := reserve.Report(); got.State != ReserveHeld || volume.files["/var/lib/registry/"+ReserveFile] != gib {
			t.Fatalf("with %d bytes free the reserve should still be held for the collector, got %+v", free, got)
		}
	}
}

func TestOnlyTheCollectorFailingForLackOfSpaceReleasesTheReserve(t *testing.T) {
	volume := &fakeVolume{free: 5 * gib, capacity: 20 * gib}
	reserve := newTestReserve(volume, gib, 128*mib)
	reserve.Start()
	reserve.Check()
	volume.free = 0

	if !reserve.ReleaseFor("the registry's garbage collector failed for lack of space") {
		t.Fatal("a collection that failed for lack of space should release a held reserve")
	}
	if reserve.ReleaseFor("again") {
		t.Fatal("a reserve already released has nothing more to give")
	}
	report := reserve.Report()
	if report.State != ReserveReleased || !strings.Contains(report.Reason, "garbage collector") ||
		report.FreeBytes != gib || report.ReleasedAt == nil {
		t.Fatalf("the report should say the collector released it and give its space back, got %+v", report)
	}

	// Back above the floor, but not above floor plus reserve: putting it back
	// now would leave the volume with less than the floor.
	volume.free = gib
	reserve.Check()
	if reserve.Report().State != ReserveReleased {
		t.Fatalf("1 GiB free is not room for the reserve above the floor, got %s", reserve.Report().State)
	}

	volume.free = 2 * gib
	reserve.Check()
	if got := reserve.Report(); got.State != ReserveHeld || got.Reason != "" || volume.free != gib {
		t.Fatalf("2 GiB free should put the reserve back, got %+v", got)
	}
}

func TestAFloorOfNothingStillLeavesHeadroom(t *testing.T) {
	volume := &fakeVolume{free: gib, capacity: 20 * gib}
	reserve := NewReserve("/var/lib/registry", gib, 0)
	reserve.fs = volume
	if reserve.Floor != MinimumFloor {
		t.Fatalf("a floor of 0 should be raised to %d, got %d", MinimumFloor, reserve.Floor)
	}
	reserve.Start()
	reserve.Check()
	if got := reserve.Report(); got.State != ReserveWaiting || volume.free != gib {
		t.Fatalf("exactly the reserve's size free should not put it back and leave 0 bytes, got %+v", got)
	}
}

func TestAReserveWithNoHistoryIsDatedByItsFileButNeverInTheFuture(t *testing.T) {
	written := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	volume := &fakeVolume{free: 5 * gib, capacity: 20 * gib, written: written,
		files: map[string]int64{"/var/lib/registry/" + ReserveFile: gib}}
	reserve := newTestReserve(volume, gib, 128*mib)
	reserve.Start()
	if got := reserve.Report(); got.State != ReserveHeld || got.CreatedAt == nil || !got.CreatedAt.Equal(written) {
		t.Fatalf("a reserve found on start should date itself by its file, got %+v", got)
	}

	// #650's review finding N2: the file's time is the storage server's
	// clock, and one running ahead must not date the reserve in the future.
	volume.written = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	reserve = newTestReserve(volume, gib, 128*mib)
	reserve.Start()
	if got := reserve.Report(); got.CreatedAt == nil || !got.CreatedAt.Equal(time.Date(2026, 12, 21, 10, 0, 1, 0, time.UTC)) {
		t.Fatalf("a file dated ahead of the keeper's clock should date the reserve now, got %+v", got.CreatedAt)
	}
}

// TestARestartedKeeperRemembersItReleasedTheReserve is #650's review finding
// N1: a keeper restarted after releasing found no file and no history, read
// the reserve as never created, and the failure it had answered as a volume
// that never had room.
func TestARestartedKeeperRemembersItReleasedTheReserve(t *testing.T) {
	state := filepath.Join(t.TempDir(), "zot.log.reserve.json")
	volume := &fakeVolume{free: 5 * gib, capacity: 20 * gib}
	reserve := newTestReserve(volume, gib, 128*mib)
	reserve.StatePath = state
	reserve.Start()
	reserve.Check()
	volume.free = 0
	if !reserve.ReleaseFor("the registry's garbage collector failed for lack of space") {
		t.Fatal("the reserve should be released")
	}
	released := reserve.Report()

	restarted := newTestReserve(volume, gib, 128*mib)
	restarted.StatePath = state
	restarted.Start()
	restarted.Check()
	got := restarted.Report()
	if got.State != ReserveReleased || got.ReleasedAt == nil || !got.ReleasedAt.Equal(*released.ReleasedAt) ||
		got.Reason != released.Reason {
		t.Fatalf("a restarted keeper should still report the release, got %+v, want %+v", got, released)
	}
	if _, err := os.Stat(state + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("the history should be replaced whole, leaving nothing half-written: %v", err)
	}

	// Held when it stopped, gone when it started: somebody else deleted it.
	volume.free = 5 * gib
	restarted.Check()
	if restarted.Report().State != ReserveHeld {
		t.Fatal("the reserve should be back once there is room")
	}
	delete(volume.files, "/var/lib/registry/"+ReserveFile)
	again := newTestReserve(volume, gib, 128*mib)
	again.StatePath = state
	again.Start()
	if got := again.Report(); got.State != ReserveReleased || !strings.Contains(got.Reason, "something other than the keeper") {
		t.Fatalf("a reserve held before the restart and gone after should read as deleted, got %+v", got)
	}
}

func TestAReserveOfZeroKeepsNoneAndRemovesOneLeftBehind(t *testing.T) {
	volume := &fakeVolume{free: gib, capacity: 20 * gib,
		files: map[string]int64{"/var/lib/registry/" + ReserveFile: gib}}
	reserve := newTestReserve(volume, 0, 128*mib)
	reserve.Start()
	reserve.Check()
	if _, ok := volume.files["/var/lib/registry/"+ReserveFile]; ok {
		t.Fatal("turning the reserve off should give its space back")
	}
	if got := reserve.Report(); got.State != ReserveOff || volume.free != 2*gib || got.Reason != "its size is 0" {
		t.Fatalf("an installation with no reserve should say so, got %+v with %d free", got, volume.free)
	}
	reserve.Ephemeral = true
	if got := reserve.Report(); !strings.Contains(got.Reason, "not a persistent volume") {
		t.Fatalf("a registry with no volume of its own should say that is why, got %q", got.Reason)
	}
}

func TestAReserveOfTheWrongSizeIsReplaced(t *testing.T) {
	path := "/var/lib/registry/" + ReserveFile
	volume := &fakeVolume{free: 10 * gib, capacity: 20 * gib, files: map[string]int64{path: 2 * gib}}
	reserve := newTestReserve(volume, gib, 128*mib)
	reserve.Start()
	reserve.Check()
	if got := volume.files[path]; got != gib {
		t.Fatalf("a reserve resized in the chart should be recreated at the new size, got %d bytes", got)
	}
}

func TestAReserveSomebodyDeletedIsNotReportedHeld(t *testing.T) {
	path := "/var/lib/registry/" + ReserveFile
	volume := &fakeVolume{free: 500 * mib, capacity: 20 * gib, files: map[string]int64{path: gib}}
	reserve := newTestReserve(volume, gib, 128*mib)
	reserve.Start()
	delete(volume.files, path)
	reserve.Check()
	if got := reserve.Report(); got.State != ReserveReleased || !strings.Contains(got.Reason, "something other than the keeper") {
		t.Fatalf("a reserve deleted by hand should read as released, got %+v", got)
	}
}

func TestAReserveThatCannotBeCreatedSaysWhy(t *testing.T) {
	volume := &fakeVolume{free: 10 * gib, capacity: 20 * gib, allocateErr: errors.New("permission denied")}
	reserve := newTestReserve(volume, gib, 128*mib)
	reserve.Start()
	reserve.Check()
	if got := reserve.Report(); got.State != ReserveWaiting || !strings.Contains(got.Error, "permission denied") {
		t.Fatalf("a failed allocation should leave the reserve waiting and name the error, got %+v", got)
	}
}

// TestTheRealVolumeAllocatesTheWholeReserve is the one test against a real
// filesystem: the reserve has to be blocks the filesystem set aside, not a
// sparse file, or releasing it frees nothing.
func TestTheRealVolumeAllocatesTheWholeReserve(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the keeper runs on Linux")
	}
	dir := t.TempDir()
	reserve := NewReserve(dir, 4*mib, 0)
	before, _, err := usage(dir)
	if err != nil {
		t.Fatal(err)
	}
	reserve.Start()
	reserve.Check()
	if got := reserve.Report(); got.State != ReserveHeld {
		t.Fatalf("a reserve should be held in an empty directory, got %+v", got)
	}
	info, err := os.Stat(filepath.Join(dir, ReserveFile))
	if err != nil || info.Size() != 4*mib {
		t.Fatalf("the reserve file should be 4 MiB, got %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ReserveFile+allocatingSuffix)); !os.IsNotExist(err) {
		t.Fatalf("nothing half-allocated should be left behind, got %v", err)
	}
	after, _, err := usage(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Other writers share the test's filesystem, so allow some slack — but a
	// sparse file would have moved it by nothing at all.
	if moved := before - after; moved < 2*mib {
		t.Fatalf("allocating 4 MiB moved the free space by %d bytes: the reserve holds nothing back", moved)
	}
}
