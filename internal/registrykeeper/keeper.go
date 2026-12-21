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
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Keeper is the sidecar: the reserve, the collector's outcomes and the
// volume's measurement, behind one lock, and the loop that keeps them.
type Keeper struct {
	// Root is the registry's storage root.
	Root string
	// LogPath is the file zot writes its log to; empty follows nothing.
	LogPath string
	// Out is where zot's log is passed through to — the keeper's stdout.
	Out io.Writer
	// Logger is the keeper's own voice.
	Logger *slog.Logger

	// Interval is how often the volume is measured for the reserve.
	Interval time.Duration
	// UsageInterval is how often the repositories are measured.
	UsageInterval time.Duration
	// LogPoll is how often the log is read; LogMaxSize is when it is
	// truncated.
	LogPoll    time.Duration
	LogMaxSize int64

	Reserve *Reserve
	GC      *GCTracker

	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu    sync.Mutex
	usage *UsageReport
	// wake asks the loop to check the reserve now rather than at its next
	// tick: a collection just succeeded, and there may be room to put the
	// reserve back.
	wake chan struct{}
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func (k *Keeper) logger() *slog.Logger {
	if k.Logger != nil {
		return k.Logger
	}
	return slog.New(slog.DiscardHandler)
}

// Run keeps the reserve and follows the log until the context ends.
func (k *Keeper) Run(ctx context.Context) error {
	k.wake = make(chan struct{}, 1)
	k.mu.Lock()
	k.Reserve.Start()
	k.checkLocked()
	k.mu.Unlock()

	if k.LogPath != "" {
		go k.follow(ctx)
	}

	k.measure()
	ticker := time.NewTicker(k.Interval)
	defer ticker.Stop()
	lastMeasured := k.now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-k.wake:
		}
		k.mu.Lock()
		k.checkLocked()
		k.mu.Unlock()
		if k.now().Sub(lastMeasured) >= k.UsageInterval {
			k.measure()
			lastMeasured = k.now()
		}
	}
}

// follow follows zot's log until the context ends. A failure to read it is
// retried rather than fatal: the keeper exiting would restart its container,
// and a container of the registry's pod that is not running takes the
// registry out of its Service.
func (k *Keeper) follow(ctx context.Context) {
	follow := &follower{
		path: k.LogPath, out: k.Out, onLine: k.observe, onReplay: k.replay,
		poll: k.LogPoll, maxSize: k.LogMaxSize,
	}
	for {
		err := follow.run(ctx)
		if ctx.Err() != nil {
			return
		}
		k.logger().Warn("zot's log could not be followed, retrying", "reason", fmt.Sprint(err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

// checkLocked runs one reserve check and says so when it put the reserve back.
func (k *Keeper) checkLocked() {
	before := k.Reserve.Report().State
	k.Reserve.Check()
	if after := k.Reserve.Report(); before != ReserveHeld && after.State == ReserveHeld {
		k.logger().Info("created the reserve", "size", Bytes(after.Size), "free", Bytes(after.FreeBytes))
	}
}

// replay is called with every line a previous run of the keeper already read:
// it rebuilds what the keeper knows about the collector, and acts on nothing.
func (k *Keeper) replay(line []byte) {
	event, ok := parseGCLine(line, k.Root, k.now())
	if !ok {
		return
	}
	k.mu.Lock()
	k.GC.Observe(event)
	k.mu.Unlock()
}

// observe is called with every line of zot's log.
func (k *Keeper) observe(line []byte) {
	event, ok := parseGCLine(line, k.Root, k.now())
	if !ok {
		return
	}
	k.mu.Lock()
	k.GC.Observe(event)
	if event.NoSpace() && k.Reserve.ReleaseFor("the registry's garbage collector failed for lack of space: "+event.Error) {
		k.logger().Warn("released the reserve", "reason", "the collector failed for lack of space",
			"repository", event.Repository)
	}
	k.mu.Unlock()
	if !event.Failed && k.wake != nil {
		select {
		case k.wake <- struct{}{}:
		default:
		}
	}
}

// measure walks the volume. It holds no lock while it walks.
func (k *Keeper) measure() {
	started := k.now()
	repositories, count, err := measure(k.Root, LargestRepositories)
	if err != nil {
		k.logger().Warn("the registry's repositories could not be measured", "reason", err.Error())
		return
	}
	k.mu.Lock()
	k.usage = &UsageReport{MeasuredAt: started.UTC(), Repositories: repositories}
	k.GC.Repositories = count
	k.mu.Unlock()
}

// Report is everything the keeper knows.
func (k *Keeper) Report() Report {
	k.mu.Lock()
	defer k.mu.Unlock()
	report := Report{Reserve: k.Reserve.Report(), GC: k.GC.Report(k.now())}
	if k.usage != nil {
		usage := *k.usage
		usage.Repositories = append([]RepositoryUsage(nil), k.usage.Repositories...)
		report.Usage = &usage
	}
	return report
}

// Handler answers the report and a health check.
func (k *Keeper) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+StatusPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(k.Report())
	})
	mux.HandleFunc("GET "+HealthPath, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	return mux
}
