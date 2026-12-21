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

// Command registry-keeper runs beside the bundled registry and keeps its
// volume able to clean itself up (#650): it holds a reserve on the volume and
// releases it when the volume is full, follows zot's log for the outcome of
// every garbage collection, and measures which repositories take the room.
// What it knows it answers on :5001/status, for the operator to read.
//
// It ships in the operator's image and is started by the registry's
// StatefulSet; see internal/registrykeeper.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/Bermos/Kitchen/internal/registrykeeper"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("module", "registry-keeper")
	if err := run(logger); err != nil {
		logger.Error("the registry keeper stopped", "reason", err.Error())
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	var (
		root          = flag.String("root", "/var/lib/registry", "the registry's storage root, where the reserve is kept")
		reserveSize   = flag.String("reserve", "1Gi", "the reserve's size; 0 keeps none")
		floor         = flag.String("floor", "128Mi", "the headroom left free when the reserve is put back (at least 16Mi)")
		ephemeral     = flag.Bool("ephemeral", false, "the storage root is the pod's scratch space; no reserve is kept")
		logPath       = flag.String("log", "", "the file zot writes its log to; empty follows nothing")
		listen        = flag.String("listen", fmt.Sprintf(":%d", registrykeeper.Port), "where the report is answered")
		gcInterval    = flag.Duration("gc-interval", time.Hour, "how often zot collects; 0 when it does not")
		interval      = flag.Duration("interval", 30*time.Second, "how often the volume is measured for the reserve")
		usageInterval = flag.Duration("usage-interval", 10*time.Minute, "how often the repositories are measured")
	)
	flag.Parse()

	size, err := bytesFlag("reserve", *reserveSize)
	if err != nil {
		return err
	}
	floorBytes, err := bytesFlag("floor", *floor)
	if err != nil {
		return err
	}

	if *ephemeral {
		size = 0
	}
	reserve := registrykeeper.NewReserve(*root, size, floorBytes)
	reserve.Ephemeral = *ephemeral
	if *logPath != "" {
		// Beside zot's log and the keeper's offset into it, on the volume the
		// pod keeps when only the keeper's container restarts.
		reserve.StatePath = *logPath + ".reserve.json"
	}

	keeper := &registrykeeper.Keeper{
		Root: *root, LogPath: *logPath, Out: os.Stdout, Logger: logger,
		Interval: *interval, UsageInterval: *usageInterval,
		LogPoll: 500 * time.Millisecond, LogMaxSize: 16 << 20,
		Reserve: reserve,
		GC:      &registrykeeper.GCTracker{Enabled: *gcInterval > 0, Interval: *gcInterval},
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	server := &http.Server{Addr: *listen, Handler: keeper.Handler(), ReadHeaderTimeout: 5 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.ListenAndServe() }()
	logger.Info("keeping the registry's volume", "root", *root, "reserve", registrykeeper.Bytes(size),
		"floor", registrykeeper.Bytes(reserve.Floor), "listen", *listen)

	runErr := make(chan error, 1)
	go func() { runErr <- keeper.Run(ctx) }()

	select {
	case err = <-runErr:
	case err = <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdown)
	return err
}

// bytesFlag reads a size the way the chart writes one: a Kubernetes quantity.
func bytesFlag(name, value string) (int64, error) {
	quantity, err := resource.ParseQuantity(value)
	if err != nil {
		return 0, fmt.Errorf("-%s %q is not a size: %w", name, value, err)
	}
	if quantity.Sign() < 0 {
		return 0, fmt.Errorf("-%s %q is negative", name, value)
	}
	return quantity.Value(), nil
}
