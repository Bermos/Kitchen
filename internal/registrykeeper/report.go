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

// Package registrykeeper keeps the bundled registry's volume able to clean
// itself up (#650).
//
// zot's garbage collector needs free space to do its job: removing a
// manifest rewrites the repository's index.json, by writing a temporary file
// under `<repository>/.uploads/` and renaming it into place. On a volume with
// no bytes free that write fails, the collection of every repository fails
// with it, and a registry that is full because nothing was collected cannot
// collect anything — it stays full until somebody grows the volume or deletes
// files by hand. The scratch space cannot move to another volume, because a
// rename only works within one filesystem.
//
// So the keeper, a sidecar in the registry's pod, does three things:
//
//   - it holds a **reserve**: a file of a fixed size on the registry's own
//     volume, released when the collector fails for lack of space — and for
//     nothing else, so that it is the collector that gets the room — and put
//     back once a floor of headroom and the reserve both fit again;
//   - it follows **zot's log**, passes every line through to its own output
//     so nothing is lost from the pod's logs, and keeps the outcome of each
//     repository's collection — which is the only place zot says why a
//     collection failed;
//   - it **measures** how much room each repository takes, so that a volume
//     filling can name the projects filling it.
//
// It answers what it knows as JSON on [StatusPath], which the operator reads
// and records on the Kitchen singleton. It holds no Kubernetes credential and
// writes nothing but the reserve and the log it truncates: the registry's pod
// is published on the internet, and a sidecar with a token in it would be the
// one thing in that pod worth breaking into.
package registrykeeper

import "time"

const (
	// Port is where the keeper answers. It is compiled in on both sides — the
	// chart's container port and Service port, and the operator that reads
	// it — and is not the registry's own port, which is published.
	Port = 5001

	// StatusPath answers a [Report].
	StatusPath = "/status"

	// HealthPath answers 200 while the keeper is serving.
	HealthPath = "/healthz"

	// ReserveFile is the reserve's name, at the root of the registry's
	// storage. zot never treats it as anything: its repository walk and its
	// collector only consider directories, and this is a file.
	ReserveFile = ".kitchen-reserve"

	// LargestRepositories bounds how many repositories a report names.
	LargestRepositories = 10

	// FailingRepositories bounds how many failing repositories a report
	// names.
	FailingRepositories = 20
)

// Report is everything the keeper knows, as it answers on [StatusPath].
type Report struct {
	Reserve ReserveReport `json:"reserve"`
	GC      GCReport      `json:"gc"`
	// Usage is absent until the first measurement completes.
	Usage *UsageReport `json:"usage,omitempty"`
}

// ReserveState is where the reserve stands. The values are the Kitchen
// status's.
type ReserveState string

const (
	ReserveHeld     ReserveState = "Held"
	ReserveReleased ReserveState = "Released"
	ReserveWaiting  ReserveState = "Waiting"
	ReserveOff      ReserveState = "Off"
)

// ReserveReport is the reserve and the volume it is on.
type ReserveReport struct {
	State ReserveState `json:"state"`
	// Size and Floor are the configured sizes, in bytes.
	Size  int64 `json:"size"`
	Floor int64 `json:"floor"`
	// Reason says why the reserve is in its state.
	Reason     string     `json:"reason,omitempty"`
	ReleasedAt *time.Time `json:"releasedAt,omitempty"`
	CreatedAt  *time.Time `json:"createdAt,omitempty"`
	// Error is the last failure to create, delete or measure.
	Error string `json:"error,omitempty"`
	// FreeBytes and CapacityBytes are the volume's, at CheckedAt.
	FreeBytes     int64      `json:"freeBytes"`
	CapacityBytes int64      `json:"capacityBytes"`
	CheckedAt     *time.Time `json:"checkedAt,omitempty"`
}

// GCReport is the registry's collector, as its log reports it.
type GCReport struct {
	Enabled     bool       `json:"enabled"`
	LastSuccess *time.Time `json:"lastSuccess,omitempty"`
	LastFailure *time.Time `json:"lastFailure,omitempty"`
	LastError   string     `json:"lastError,omitempty"`
	// Failing are the repositories whose latest collection failed.
	Failing []GCFailure `json:"failing,omitempty"`
}

// GCFailure is one repository whose latest collection failed.
type GCFailure struct {
	Repository string    `json:"repository"`
	At         time.Time `json:"at"`
	// NoSpace says it failed for lack of space, which is what the reserve is
	// released for.
	NoSpace bool `json:"noSpace,omitempty"`
}

// UsageReport is the last measurement of the volume, by repository.
type UsageReport struct {
	MeasuredAt time.Time `json:"measuredAt"`
	// Repositories are the largest, largest first.
	Repositories []RepositoryUsage `json:"repositories"`
}

// RepositoryUsage is the room one repository takes.
type RepositoryUsage struct {
	Repository string `json:"repository"`
	Bytes      int64  `json:"bytes"`
}
