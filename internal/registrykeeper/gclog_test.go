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
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Lines in the shape zot v2.1.22 writes them: slog's JSON handler with
// "message" for "msg", the error attribute before the module, and the
// caller and goroutine its handlers add.
const (
	zotGCFailure      = `{"time":"2026-12-21T10:00:01.123456789Z","level":"error","message":"failed to run GC for /var/lib/registry/shop","error":"write /var/lib/registry/shop/.uploads/0b1c: no space left on device","module":"gc","caller":"zotregistry.dev/zot/v2/pkg/storage/gc/gc.go:123","goroutine":71}`
	zotGCUnsuccessful = `{"time":"2026-12-21T10:00:01.123556789Z","level":"info","message":"gc unsuccessfully completed for /var/lib/registry/shop","module":"gc","goroutine":71}`
	zotGCSuccess      = `{"time":"2026-12-21T11:00:02Z","level":"info","message":"gc successfully completed for /var/lib/registry/shop/worker","module":"gc","goroutine":71}`
	zotRequest        = `{"time":"2026-12-21T10:00:00Z","level":"info","message":"HTTP API","module":"http","method":"GET","path":"/v2/"}`
)

// testRepository is the repository the lines above are about.
const testRepository = "shop"

func TestTheCollectorsOutcomeIsReadFromZotsOwnLines(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	failure, ok := parseGCLine([]byte(zotGCFailure), "/var/lib/registry", now)
	if !ok || !failure.Failed || failure.Repository != testRepository || !failure.NoSpace() {
		t.Fatalf("the failure line should be shop failing for lack of space, got %+v (%v)", failure, ok)
	}
	if want := time.Date(2026, 12, 21, 10, 0, 1, 123456789, time.UTC); !failure.At.Equal(want) {
		t.Errorf("the event should carry zot's own time, got %v", failure.At)
	}
	success, ok := parseGCLine([]byte(zotGCSuccess), "/var/lib/registry/", now)
	if !ok || success.Failed || success.Repository != "shop/worker" {
		t.Fatalf("the success line should be shop/worker collected, got %+v (%v)", success, ok)
	}
	for _, line := range []string{zotGCUnsuccessful, zotRequest, "not json", `{"module":"gc","message":"executing gc of orphaned blobs for /var/lib/registry/shop"}`} {
		if event, ok := parseGCLine([]byte(line), "/var/lib/registry", now); ok {
			t.Errorf("%s is not an outcome, yet it read as %+v", line, event)
		}
	}
}

func TestARepositoryIsFailingUntilItsNextCollectionSucceeds(t *testing.T) {
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	tracker := &GCTracker{Enabled: true, Interval: time.Hour}
	tracker.Observe(gcEvent{Repository: testRepository, At: start, Failed: true, Error: "write: " + noSpace})
	tracker.Observe(gcEvent{Repository: "blog", At: start.Add(time.Minute)})

	report := tracker.Report(start.Add(2 * time.Minute))
	if len(report.Failing) != 1 || report.Failing[0] != (GCFailure{Repository: testRepository, At: start, NoSpace: true}) ||
		!strings.Contains(report.LastError, noSpace) {
		t.Fatalf("shop should be failing with the collector's error, got %+v", report)
	}
	if report.LastSuccess == nil || !report.LastSuccess.Equal(start.Add(time.Minute)) {
		t.Errorf("blog's collection should be the last success, got %v", report.LastSuccess)
	}

	// An older line read late does not undo a newer outcome.
	tracker.Observe(gcEvent{Repository: testRepository, At: start.Add(time.Hour)})
	tracker.Observe(gcEvent{Repository: testRepository, At: start.Add(-time.Hour), Failed: true, Error: "stale"})
	report = tracker.Report(start.Add(time.Hour + time.Minute))
	if len(report.Failing) != 0 {
		t.Fatalf("shop's next collection succeeded, so nothing is failing, got %v", report.Failing)
	}
	if report.LastFailure == nil || !report.LastFailure.Equal(start) {
		t.Errorf("the last failure is still the newest failure seen, got %v", report.LastFailure)
	}
}

func TestAFailureNobodyCollectsAgainIsForgotten(t *testing.T) {
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	tracker := &GCTracker{Enabled: true, Interval: time.Hour}
	tracker.Observe(gcEvent{Repository: "gone", At: start, Failed: true, Error: "boom"})
	if got := tracker.Report(start.Add(2 * time.Hour)).Failing; len(got) != 1 {
		t.Fatalf("within the expiry the failure stands, got %v", got)
	}
	if got := tracker.Report(start.Add(2*time.Hour + time.Minute)).Failing; len(got) != 0 {
		t.Fatalf("a repository unheard of for two intervals and a sweep should drop out, got %v", got)
	}
}

// TestAFailureOutlastsASlowSweep is #650's review finding 7: zot pauses up
// to thirty seconds before each repository, so on a registry of many
// repositories one sweep outlasts the interval, and a repository that fails
// on every sweep must not drop out between two of them.
func TestAFailureOutlastsASlowSweep(t *testing.T) {
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	tracker := &GCTracker{Enabled: true, Interval: 5 * time.Minute, Repositories: 400}
	tracker.Observe(gcEvent{Repository: testRepository, At: start, Failed: true, Error: "boom"})
	// 400 repositories at up to 30s each is a sweep of up to 200 minutes; the
	// same repository is next collected one interval after that.
	next := start.Add(5*time.Minute + 200*time.Minute)
	if got := tracker.Report(next.Add(-time.Second)).Failing; len(got) != 1 {
		t.Fatalf("a failure should stand until the repository's next collection is due, got %v", got)
	}
	if (&GCTracker{Interval: 0}).Expiry() != 0 {
		t.Fatal("a registry with no collector keeps nothing to expire")
	}
}

// TestARestartedKeeperReplaysTheLogWithoutActingOnIt is #650's review
// finding 6: the shared volume outlives the keeper's container, so what the
// run before read is in the file when the keeper starts, and was passed
// through and acted on already. It rebuilds what is known, and nothing else.
func TestARestartedKeeperReplaysTheLogWithoutActingOnIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zot.log")
	before := zotRequest + "\n" + zotGCFailure + "\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	// The previous run read all of it, and said so.
	if err := os.WriteFile(path+".offset", []byte(strconv.Itoa(len(before))), 0o600); err != nil {
		t.Fatal(err)
	}
	var (
		mu              sync.Mutex
		out             bytes.Buffer
		lines, replayed []string
	)
	follow := &follower{
		path: path, out: lockedWriter{&mu, &out}, poll: 5 * time.Millisecond,
		onLine:   func(line []byte) { mu.Lock(); lines = append(lines, string(line)); mu.Unlock() },
		onReplay: func(line []byte) { mu.Lock(); replayed = append(replayed, string(line)); mu.Unlock() },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- follow.run(ctx) }()
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(replayed) == 2 })

	zot, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer zot.Close() //nolint:errcheck
	if _, err := zot.WriteString(zotGCSuccess + "\n"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(lines) == 1 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// Run again, as the keeper does after an error: it resumes, and replays
	// nothing twice.
	ctx, cancel = context.WithCancel(context.Background())
	go func() { done <- follow.run(ctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if replayed[1] != zotGCFailure || len(replayed) != 2 {
		t.Fatalf("what the file held at start should be replayed once, got %q", replayed)
	}
	if len(lines) != 1 || lines[0] != zotGCSuccess || out.String() != zotGCSuccess+"\n" {
		t.Fatalf("only lines written since start should be passed through and acted on, got %q and %q", lines, out.String())
	}
}

func TestTheFollowerPassesEveryLineThroughAndTruncatesWhatItHasRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zot.log")
	zot, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600) // as zot opens it
	if err != nil {
		t.Fatal(err)
	}
	defer zot.Close() //nolint:errcheck

	var (
		mu    sync.Mutex
		out   bytes.Buffer
		lines []string
	)
	follow := &follower{
		path: path, out: lockedWriter{&mu, &out}, poll: 5 * time.Millisecond, maxSize: 300,
		onLine: func(line []byte) { mu.Lock(); lines = append(lines, string(line)); mu.Unlock() },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- follow.run(ctx) }()

	write := func(s string) {
		if _, err := zot.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	write(zotRequest + "\n" + zotGCFailure[:40]) // a line cut in half
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(lines) == 1 })
	write(zotGCFailure[40:] + "\n")
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(lines) == 2 })
	// Read to the end and past 300 bytes: the follower truncates, and zot's
	// next append lands at the start of the file rather than after a hole.
	waitFor(t, func() bool { info, _ := os.Stat(path); return info != nil && info.Size() == 0 })
	write(zotGCSuccess + "\n")
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(lines) == 3 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if lines[1] != zotGCFailure || lines[2] != zotGCSuccess {
		t.Fatalf("lines should arrive whole and in order, got %q", lines)
	}
	if want := zotRequest + "\n" + zotGCFailure + "\n" + zotGCSuccess + "\n"; out.String() != want {
		t.Fatalf("every line should be passed through exactly once, got %q", out.String())
	}
	if info, _ := os.Stat(path); info.Size() != int64(len(zotGCSuccess)+1) {
		t.Fatalf("after truncation the file should hold only what came since, got %d bytes", info.Size())
	}
}

type lockedWriter struct {
	mu  *sync.Mutex
	out *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.Write(p)
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
