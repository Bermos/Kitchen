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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// What zot says about a collection, in v2.1.22's pkg/storage/gc/gc.go. Each
// repository is collected on its own; a run either logs the success line or
// the failure line (with an `error` attribute) followed by a second
// "unsuccessfully completed" line that carries nothing the first does not.
const (
	gcModule        = "gc"
	gcSuccessPrefix = "gc successfully completed for "
	gcFailurePrefix = "failed to run GC for "
)

// noSpace is the error text of ENOSPC, which is what tells a collection that
// failed for lack of room from one that failed for any other reason.
const noSpace = "no space left on device"

// gcEvent is one repository's collection.
type gcEvent struct {
	Repository string
	At         time.Time
	Failed     bool
	Error      string
}

// NoSpace says whether the collection failed for lack of room.
func (e gcEvent) NoSpace() bool { return e.Failed && strings.Contains(e.Error, noSpace) }

// zotLine is the part of one of zot's JSON log lines the keeper reads.
type zotLine struct {
	Time    string `json:"time"`
	Module  string `json:"module"`
	Message string `json:"message"`
	Error   string `json:"error"`
}

// parseGCLine reads a collection's outcome out of one log line, and answers
// false for every other line — which is nearly all of them, so it looks for
// the module before it decodes anything.
func parseGCLine(line []byte, root string, now time.Time) (gcEvent, bool) {
	if !bytes.Contains(line, []byte(`"module":"gc"`)) {
		return gcEvent{}, false
	}
	var parsed zotLine
	if err := json.Unmarshal(line, &parsed); err != nil || parsed.Module != gcModule {
		return gcEvent{}, false
	}
	event := gcEvent{At: now}
	if at, err := time.Parse(time.RFC3339Nano, parsed.Time); err == nil {
		event.At = at
	}
	var path string
	switch {
	case strings.HasPrefix(parsed.Message, gcSuccessPrefix):
		path = strings.TrimPrefix(parsed.Message, gcSuccessPrefix)
	case strings.HasPrefix(parsed.Message, gcFailurePrefix):
		path = strings.TrimPrefix(parsed.Message, gcFailurePrefix)
		event.Failed = true
		event.Error = parsed.Error
		if event.Error == "" {
			event.Error = "the registry gave no reason"
		}
	default:
		return gcEvent{}, false
	}
	event.Repository = strings.TrimPrefix(strings.TrimPrefix(path, strings.TrimSuffix(root, "/")), "/")
	if event.Repository == "" {
		return gcEvent{}, false
	}
	return event, true
}

// repositoryPause is the longest zot waits between two repositories of one
// collection: it pauses a random 0–30s before each, so a sweep over many
// repositories takes many minutes whatever the interval says.
const repositoryPause = 30 * time.Second

// GCTracker keeps the latest outcome of every repository's collection.
//
// A repository is failing while its latest outcome is a failure. One that is
// never collected again — deleted, say — would otherwise be failing forever,
// so a failure with nothing after it is forgotten once it is older than
// [GCTracker.Expiry]: two collection intervals plus one whole sweep at its
// slowest. A repository that keeps failing is seen failing again within one
// interval and one sweep, so it is never old enough to be.
//
// Not safe for concurrent use; the keeper serialises every call.
type GCTracker struct {
	// Enabled is false where the registry runs no collector.
	Enabled bool
	// Interval is how often zot collects.
	Interval time.Duration
	// Repositories is how many repositories the registry holds, as last
	// measured; it decides how long a sweep can take.
	Repositories int

	latest      map[string]gcEvent
	lastSuccess time.Time
	lastFailure gcEvent
}

// Observe records one collection.
func (t *GCTracker) Observe(event gcEvent) {
	if t.latest == nil {
		t.latest = map[string]gcEvent{}
	}
	if previous, ok := t.latest[event.Repository]; !ok || !event.At.Before(previous.At) {
		t.latest[event.Repository] = event
	}
	if event.Failed {
		if !event.At.Before(t.lastFailure.At) {
			t.lastFailure = event
		}
	} else if event.At.After(t.lastSuccess) {
		t.lastSuccess = event.At
	}
}

// Expiry is how long a failure with nothing after it is kept.
func (t *GCTracker) Expiry() time.Duration {
	if t.Interval <= 0 {
		return 0
	}
	return 2*t.Interval + time.Duration(t.Repositories)*repositoryPause
}

// Report is the collector's half of the keeper's answer.
func (t *GCTracker) Report(now time.Time) GCReport {
	report := GCReport{Enabled: t.Enabled, LastSuccess: timePtr(t.lastSuccess)}
	if !t.lastFailure.At.IsZero() {
		report.LastFailure = timePtr(t.lastFailure.At)
		report.LastError = t.lastFailure.Error
	}
	expiry := t.Expiry()
	for repository, event := range t.latest {
		if !event.Failed {
			continue
		}
		if expiry > 0 && now.Sub(event.At) > expiry {
			delete(t.latest, repository)
			continue
		}
		report.Failing = append(report.Failing, GCFailure{
			Repository: repository, At: event.At.UTC(), NoSpace: event.NoSpace(),
		})
	}
	sort.Slice(report.Failing, func(i, j int) bool {
		return report.Failing[i].Repository < report.Failing[j].Repository
	})
	if len(report.Failing) > FailingRepositories {
		report.Failing = report.Failing[:FailingRepositories]
	}
	return report
}

// follower copies zot's log to the keeper's own output, line by line, and
// hands every line to a callback.
//
// zot can write its log to a file or to stdout, not both, and the collector's
// outcome is only in the log. So zot writes to a file on a volume the two
// containers share, and the keeper is what puts the lines back on a
// container's output, where the platform's log collector and `kubectl logs`
// find them — the pod names the keeper its default container for that reason.
//
// The file is kept short by truncating it once it has been read to the end
// and has grown past maxSize. zot opens it with O_APPEND, so its next write
// lands at the new end rather than leaving a hole; a line zot writes in the
// instant between the last read and the truncation is lost, which is the
// price of not keeping the whole log twice.
//
// The keeper's container can restart while the pod and its shared volume
// stay, and the file then still holds lines the previous run passed through
// and acted on. So how far the file has been read is kept beside it, in
// `<path>.offset`, and on start everything up to that offset is handed to
// onReplay alone — which rebuilds what the keeper knows and acts on nothing —
// while only what comes after is passed through and handed to onLine. A new
// pod has no offset, so nothing in it is a replay; a follower run again after
// an error picks up where it stopped.
type follower struct {
	path     string
	out      io.Writer
	onLine   func(line []byte)
	onReplay func(line []byte)
	poll     time.Duration
	maxSize  int64

	// opened says the file was opened once, so what it held then has been
	// replayed; offset is how far it has been read.
	opened bool
	offset int64
	// replayUntil is where the previous run stopped reading: a line ending at
	// or before it is a replay.
	replayUntil int64
	// saved is the offset last written to the offset file.
	saved int64
}

// offsetPath is where how far the file has been read is kept.
func (f *follower) offsetPath() string { return f.path + ".offset" }

// readOffset is how far a previous run read; nothing, if it left no record.
func (f *follower) readOffset() int64 {
	raw, err := os.ReadFile(f.offsetPath())
	if err != nil {
		return 0
	}
	offset, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || offset < 0 {
		return 0
	}
	return offset
}

// saveOffset records how far the file has been read, when that moved.
func (f *follower) saveOffset() error {
	if f.offset == f.saved {
		return nil
	}
	if err := writeAtomic(f.offsetPath(), []byte(strconv.FormatInt(f.offset, 10))); err != nil {
		return err
	}
	f.saved = f.offset
	return nil
}

// run follows the file until the context ends. A file that does not exist yet
// — zot creates it on its first line — is waited for.
func (f *follower) run(ctx context.Context) error {
	var (
		file    *os.File
		reader  *bufio.Reader
		pending []byte
	)
	defer func() {
		if file != nil {
			_ = file.Close()
		}
	}()
	for {
		if file == nil {
			opened, err := f.open()
			if err != nil {
				return err
			}
			if opened != nil {
				file, reader, pending = opened, bufio.NewReaderSize(opened, 64<<10), nil
			}
		}
		if file != nil {
			if err := f.drain(reader, &pending); err != nil {
				return err
			}
			if err := f.rotate(file, reader, &pending); err != nil {
				return err
			}
			if err := f.saveOffset(); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(f.poll):
		}
	}
}

// open opens the file, or answers nil while it does not exist yet. The first
// time, everything already in it is marked for replay; after that, reading
// resumes where it stopped unless the file is now shorter than that.
func (f *follower) open() (*os.File, error) {
	file, err := os.Open(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !f.opened {
		f.opened, f.offset, f.replayUntil = true, 0, f.readOffset()
		if f.replayUntil > info.Size() {
			// Truncated since the offset was written: nothing in it is old.
			f.replayUntil = 0
		}
		f.saved = f.replayUntil
		return file, nil
	}
	if info.Size() < f.offset {
		f.offset, f.replayUntil = 0, 0
	}
	if _, err := file.Seek(f.offset, io.SeekStart); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// drain reads every complete line available. A line without its newline yet
// is kept until the rest arrives.
func (f *follower) drain(reader *bufio.Reader, pending *[]byte) error {
	for {
		chunk, err := reader.ReadBytes('\n')
		f.offset += int64(len(chunk))
		*pending = append(*pending, chunk...)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		line := *pending
		*pending = nil
		if f.offset <= f.replayUntil {
			if f.onReplay != nil {
				f.onReplay(bytes.TrimRight(line, "\r\n"))
			}
			continue
		}
		if _, err := f.out.Write(line); err != nil {
			return err
		}
		if f.onLine != nil {
			f.onLine(bytes.TrimRight(line, "\r\n"))
		}
	}
}

// rotate notices a file somebody else truncated, and truncates one that has
// been read to the end and grown past maxSize.
func (f *follower) rotate(file *os.File, reader *bufio.Reader, pending *[]byte) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	switch {
	case info.Size() < f.offset:
		// Truncated under us: start again from the top.
	case info.Size() == f.offset && f.maxSize > 0 && f.offset >= f.maxSize && len(*pending) == 0:
		if err := os.Truncate(f.path, 0); err != nil {
			return err
		}
	default:
		return nil
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	reader.Reset(file)
	f.offset, f.replayUntil, *pending = 0, 0, nil
	return nil
}
