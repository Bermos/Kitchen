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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// volume is what the reserve asks of the filesystem. It is an interface so
// that the decisions can be tested against a volume that is a number.
type volume interface {
	// Usage is the free space available to an unprivileged writer, and the
	// filesystem's capacity, in bytes.
	Usage(dir string) (free, capacity int64, err error)
	// Allocate creates path holding size bytes the filesystem has really
	// set aside, not a sparse file that promises them.
	Allocate(path string, size int64) error
	// Exists says whether path is there, its size and when it was written.
	Exists(path string) (bool, int64, time.Time, error)
	// Remove deletes path; one already gone is not an error.
	Remove(path string) error
}

// Reserve is the space the keeper holds back on the registry's volume.
//
// It is released for one thing only: the collector reporting that it failed
// for lack of space. That lands in the middle of a collection, so the
// collection itself gets the room — the next repository in the same sweep,
// and the failed one at the next. Releasing it on anything earlier, such as
// free space falling low, would hand it to the pushes filling the volume
// instead, and leave a collector with nothing at all when it next runs; a
// volume nearly full with the reserve still held is what the reserve is for.
//
// It is put back once Floor plus Size are free. The floor is the headroom the
// volume keeps after the reserve is back, so that putting it back never
// leaves zot with nothing to write a push or an index with; it is never less
// than [MinimumFloor].
//
// Not safe for concurrent use; the keeper serialises every call.
type Reserve struct {
	// Dir is the registry's storage root, which is where the reserve lives
	// and whose filesystem is measured.
	Dir   string
	Size  int64
	Floor int64
	// Ephemeral says the registry's volume is the pod's own scratch space,
	// which is why no reserve is kept on it.
	Ephemeral bool
	// StatePath, when set, is where the reserve's history is kept — when it
	// was last released and why, when it was last put back — so that a
	// restarted keeper still knows. The file is beside zot's log, on the
	// volume the pod keeps across a container's restart; without it a
	// released reserve read as one never created, and a failure it had
	// already answered as a volume that never had room.
	StatePath string

	fs  volume
	now func() time.Time

	held                  bool
	everHeld              bool
	reason                string
	releasedAt, createdAt time.Time
	lastErr               string
	free, capacity        int64
	checkedAt             time.Time
}

// MinimumFloor is the least headroom the reserve is put back above. A floor
// of nothing would put the reserve back the moment it fitted exactly, leaving
// a volume with no bytes free and a collector that fails again at once.
const MinimumFloor = 16 << 20

// NewReserve is a reserve on the real filesystem.
func NewReserve(dir string, size, floor int64) *Reserve {
	return &Reserve{Dir: dir, Size: size, Floor: max(floor, MinimumFloor), fs: osVolume{}, now: time.Now}
}

func (r *Reserve) path() string { return filepath.Join(r.Dir, ReserveFile) }

// Start reconciles what is on the volume with what is configured, once, before
// the first check: an allocation a previous run left half-done is removed, a
// reserve of the wrong size is removed so the next check puts back the right
// one, and a reserve on an installation that no longer keeps one is removed
// outright — turning the reserve off is how somebody gets the space back.
func (r *Reserve) Start() {
	r.restore()
	if err := r.fs.Remove(r.path() + allocatingSuffix); err != nil {
		r.lastErr = err.Error()
	}
	present, size, written, err := r.fs.Exists(r.path())
	if err != nil {
		r.lastErr = err.Error()
		return
	}
	wasHeld := r.everHeld && !r.createdAt.Before(r.releasedAt)
	if present && (r.Size == 0 || size != r.Size) {
		if err := r.fs.Remove(r.path()); err != nil {
			r.lastErr = err.Error()
			r.held, r.everHeld = true, true
			return
		}
		present = false
		if r.Size > 0 {
			r.markReleased("the reserve was resized, and is put back at its new size")
		}
	}
	r.held = present
	switch {
	case present:
		r.everHeld = true
		if r.createdAt.IsZero() {
			// A reserve with no history is dated by its file — but never
			// later than now: the file's time is the storage server's
			// clock, and a reserve dated in the future would make every
			// failure until then look already answered.
			r.createdAt = written
			if now := r.now(); r.createdAt.After(now) {
				r.createdAt = now
			}
		}
	case wasHeld && r.Size > 0:
		// Held when the last run stopped, gone now: not the keeper's doing.
		r.markReleased("the reserve file was deleted by something other than the keeper")
	}
	r.persist()
}

// reserveHistory is what [Reserve.StatePath] keeps.
type reserveHistory struct {
	EverHeld   bool      `json:"everHeld"`
	Reason     string    `json:"reason,omitempty"`
	ReleasedAt time.Time `json:"releasedAt,omitzero"`
	CreatedAt  time.Time `json:"createdAt,omitzero"`
}

// restore reads what a previous run kept. A missing or unreadable record is
// a reserve with no history, which is what a new pod has.
func (r *Reserve) restore() {
	if r.StatePath == "" {
		return
	}
	raw, err := os.ReadFile(r.StatePath)
	if err != nil {
		return
	}
	var history reserveHistory
	if json.Unmarshal(raw, &history) != nil {
		return
	}
	r.everHeld, r.reason, r.releasedAt, r.createdAt =
		history.EverHeld, history.Reason, history.ReleasedAt, history.CreatedAt
}

// persist keeps the history, replacing the file whole.
func (r *Reserve) persist() {
	if r.StatePath == "" {
		return
	}
	raw, err := json.Marshal(reserveHistory{
		EverHeld: r.everHeld, Reason: r.reason, ReleasedAt: r.releasedAt, CreatedAt: r.createdAt,
	})
	if err == nil {
		err = writeAtomic(r.StatePath, raw)
	}
	if err != nil {
		r.lastErr = "the reserve's history could not be kept: " + err.Error()
	}
}

func (r *Reserve) markReleased(reason string) {
	r.held = false
	r.reason = reason
	r.releasedAt = r.now()
}

// Check measures the volume and puts the reserve back when there is room. It
// never releases it: see [Reserve].
func (r *Reserve) Check() {
	free, capacity, err := r.fs.Usage(r.Dir)
	if err != nil {
		r.lastErr = "the volume could not be measured: " + err.Error()
		return
	}
	r.free, r.capacity, r.checkedAt = free, capacity, r.now()
	if r.Size == 0 {
		return
	}
	if r.held {
		// Something other than the keeper removed it — a person freeing space
		// by hand is the likely one. It is not held, whatever we did last.
		if present, _, _, err := r.fs.Exists(r.path()); err == nil && !present {
			r.markReleased("the reserve file was deleted by something other than the keeper")
			r.persist()
		}
	}
	if !r.held && free >= r.Floor+r.Size {
		r.create()
	}
}

// ReleaseFor releases the reserve because of something the keeper saw rather
// than measured: the collector failing for lack of space. It answers false
// when there was nothing to release.
func (r *Reserve) ReleaseFor(reason string) bool {
	if !r.held || r.Size == 0 {
		return false
	}
	r.release(reason)
	return true
}

func (r *Reserve) release(reason string) {
	if err := r.fs.Remove(r.path()); err != nil {
		r.lastErr = "the reserve could not be deleted: " + err.Error()
		return
	}
	r.markReleased(reason)
	r.lastErr = ""
	r.persist()
	r.remeasure()
}

func (r *Reserve) create() {
	if err := r.fs.Allocate(r.path(), r.Size); err != nil {
		r.lastErr = "the reserve could not be created: " + err.Error()
		return
	}
	r.held, r.everHeld = true, true
	r.createdAt = r.now()
	r.lastErr = ""
	r.persist()
	r.remeasure()
}

// remeasure follows a release or a creation: the free space just moved by the
// reserve's size, and a report straight after should not say otherwise.
func (r *Reserve) remeasure() {
	if free, capacity, err := r.fs.Usage(r.Dir); err == nil {
		r.free, r.capacity = free, capacity
	}
}

// Report is the reserve's half of the keeper's answer.
func (r *Reserve) Report() ReserveReport {
	report := ReserveReport{
		Size: r.Size, Floor: r.Floor, Error: r.lastErr,
		FreeBytes: r.free, CapacityBytes: r.capacity,
		ReleasedAt: timePtr(r.releasedAt), CreatedAt: timePtr(r.createdAt), CheckedAt: timePtr(r.checkedAt),
	}
	switch {
	case r.Size == 0 && r.Ephemeral:
		report.State = ReserveOff
		report.Reason = "the registry's volume is the pod's own scratch space, not a persistent volume"
	case r.Size == 0:
		report.State = ReserveOff
		report.Reason = "its size is 0"
	case r.held:
		report.State = ReserveHeld
	case r.everHeld || !r.releasedAt.IsZero():
		report.State = ReserveReleased
		report.Reason = r.reason
	default:
		report.State = ReserveWaiting
		report.Reason = fmt.Sprintf("it is created once %s are free: the floor of %s and the reserve's %s",
			Bytes(r.Floor+r.Size), Bytes(r.Floor), Bytes(r.Size))
	}
	if report.State == ReserveReleased && report.Reason == "" {
		report.Reason = "released by an earlier run of the keeper"
	}
	return report
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	utc := t.UTC()
	return &utc
}

// allocatingSuffix marks a reserve being written. It is renamed into place
// only once it is whole, so a reserve that ran out of room half-way is never
// mistaken for one that is held.
const allocatingSuffix = ".allocating"

// osVolume is the real filesystem. Usage and allocation are per operating
// system; see volume_linux.go.
type osVolume struct{}

func (osVolume) Exists(path string) (bool, int64, time.Time, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, 0, time.Time{}, nil
	}
	if err != nil {
		return false, 0, time.Time{}, err
	}
	return true, info.Size(), info.ModTime(), nil
}

func (osVolume) Remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (osVolume) Allocate(path string, size int64) error {
	tmp := path + allocatingSuffix
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = allocate(file, size)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func (osVolume) Usage(dir string) (int64, int64, error) {
	return usage(dir)
}

// Bytes renders a byte count the way a person reads one.
func Bytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value, exponent := float64(n)/unit, 0
	for value >= unit && exponent < 4 {
		value /= unit
		exponent++
	}
	return fmt.Sprintf("%.1f %ciB", value, "KMGTP"[exponent])
}

// writeAtomic replaces path with data whole: written beside it, synced, and
// renamed over it, so a keeper killed mid-write leaves the old record or the
// new one and never half of either.
func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
