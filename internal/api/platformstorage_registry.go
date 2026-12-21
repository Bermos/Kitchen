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

package api

import (
	"context"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/controller"
)

// registryPruneView is what the registry prune pass last did, on the Storage
// screen beside the registry's volume — which is the number it exists to keep
// down, and the screen somebody opens when that number is high.
//
// It is read off the singleton rather than computed: the pass is the only
// thing that reads the registry, and the API never talks to it.
type registryPruneView struct {
	// Enabled is `spec.registry.prune`. Off, the registry keeps every tag it
	// is given and the rest of this block is absent.
	Enabled bool `json:"enabled"`
	// ReleaseRetention is the lever: the registry keeps exactly the images
	// Releases reference, and this is how many Releases a project keeps.
	// Zero keeps all of them.
	ReleaseRetention int32 `json:"releaseRetention"`

	// LastPass is the last pass that completed, and every count below is
	// its. LastAttempt is later exactly when the latest attempt failed, and
	// Error says why: a pass that keeps failing removes nothing, so the
	// registry grows by every build meanwhile.
	LastPass     *time.Time `json:"lastPass,omitempty"`
	LastAttempt  *time.Time `json:"lastAttempt,omitempty"`
	Error        string     `json:"error,omitempty"`
	Repositories int32      `json:"repositories"`
	Kept         int32      `json:"kept"`
	Removed      int32      `json:"removed"`
	Protected    int32      `json:"protected"`
	Unmanaged    int32      `json:"unmanaged"`
	// Skipped are repositories the pass could not finish, and why.
	Skipped []kitchenv1alpha1.RegistryPruneSkip `json:"skipped,omitempty"`
	// Missing are images a Release references that the registry no longer
	// holds; one an environment runs is `release.image-missing`.
	Missing []kitchenv1alpha1.RegistryMissingImage `json:"missing,omitempty"`
	Message string                                 `json:"message,omitempty"`

	// Volume is what the keeper beside the registry last reported about its
	// volume: the reserve, the garbage collector, the largest repositories.
	// Absent until the operator has read it once.
	Volume *registryVolumeView `json:"volume,omitempty"`
}

// registryVolumeView is `status.registryVolume`, for the screen. Pruning
// decides what the registry keeps; this is whether the registry is managing
// to throw the rest away, and who is taking the room.
type registryVolumeView struct {
	// ObservedAt is when the keeper last answered; Error why it did not, the
	// last time it was asked. Everything below is its last answer.
	ObservedAt *time.Time `json:"observedAt,omitempty"`
	Error      string     `json:"error,omitempty"`

	Reserve *registryReserveView `json:"reserve,omitempty"`
	GC      *registryGCView      `json:"gc,omitempty"`

	// Largest are the repositories taking the most room, largest first.
	Largest           []kitchenv1alpha1.RegistryRepositoryUsage `json:"largest,omitempty"`
	LargestMeasuredAt *time.Time                                `json:"largestMeasuredAt,omitempty"`
}

// registryReserveView is the reserve: Held, Released, Waiting or Off.
type registryReserveView struct {
	State      kitchenv1alpha1.RegistryReserveState `json:"state"`
	Size       int64                                `json:"size"`
	Floor      int64                                `json:"floor"`
	Reason     string                               `json:"reason,omitempty"`
	ReleasedAt *time.Time                           `json:"releasedAt,omitempty"`
	CreatedAt  *time.Time                           `json:"createdAt,omitempty"`
	Error      string                               `json:"error,omitempty"`
}

// registryGCView is the garbage collector. Failing are the repositories whose
// latest collection failed; `registry.gc-failing` raises on the ones that are
// not answered.
type registryGCView struct {
	Enabled     bool                    `json:"enabled"`
	LastSuccess *time.Time              `json:"lastSuccess,omitempty"`
	LastFailure *time.Time              `json:"lastFailure,omitempty"`
	LastError   string                  `json:"lastError,omitempty"`
	Failing     []registryGCFailureView `json:"failing,omitempty"`
}

// registryGCFailureView is one failing repository. Answered is a failure for
// lack of space the keeper already released the reserve for (or that a
// collection after it made room for): it waits for the collector's next run,
// and `registry.gc-failing` does not raise on it.
type registryGCFailureView struct {
	Repository string    `json:"repository"`
	At         time.Time `json:"at"`
	NoSpace    bool      `json:"noSpace,omitempty"`
	Answered   bool      `json:"answered,omitempty"`
}

// registryPrune reads the pass off the singleton. Nil where the platform runs
// no registry of its own, which is the only case the screen draws nothing.
func (s *Server) registryPrune(ctx context.Context) *registryPruneView {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := s.Client.Get(ctx, types.NamespacedName{Name: controller.KitchenSingletonName}, kitchen); err != nil {
		return nil
	}
	if _, _, ok := controller.PlatformRegistry(kitchen); !ok {
		return nil
	}
	view := &registryPruneView{
		Enabled:          kitchen.Spec.Registry.PruneEnabled(),
		ReleaseRetention: kitchen.Spec.Builds.ReleaseRetention,
	}
	if status := kitchen.Status.RegistryPrune; status != nil {
		if status.LastPass != nil {
			last := status.LastPass.UTC()
			view.LastPass = &last
		}
		if status.LastAttempt != nil {
			attempt := status.LastAttempt.UTC()
			view.LastAttempt = &attempt
		}
		view.Error = status.Error
		view.Repositories, view.Kept, view.Removed = status.Repositories, status.Kept, status.Removed
		view.Protected, view.Unmanaged = status.Protected, status.Unmanaged
		view.Skipped, view.Missing, view.Message = status.Skipped, status.Missing, status.Message
	}
	view.Volume = registryVolume(kitchen.Status.RegistryVolume)
	return view
}

func registryVolume(status *kitchenv1alpha1.RegistryVolumeStatus) *registryVolumeView {
	if status == nil {
		return nil
	}
	view := &registryVolumeView{
		ObservedAt: utcTime(status.ObservedAt), Error: status.Error,
		Largest: status.Largest, LargestMeasuredAt: utcTime(status.LargestMeasuredAt),
	}
	if reserve := status.Reserve; reserve != nil {
		view.Reserve = &registryReserveView{
			State: reserve.State, Size: reserve.Size, Floor: reserve.Floor, Reason: reserve.Reason,
			ReleasedAt: utcTime(reserve.ReleasedAt), CreatedAt: utcTime(reserve.CreatedAt), Error: reserve.Error,
		}
	}
	if gc := status.GC; gc != nil {
		view.GC = &registryGCView{
			Enabled: gc.Enabled, LastSuccess: utcTime(gc.LastSuccess), LastFailure: utcTime(gc.LastFailure),
			LastError: gc.LastError,
		}
		for _, failure := range gc.Failing {
			view.GC.Failing = append(view.GC.Failing, registryGCFailureView{
				Repository: failure.Repository, At: failure.At.UTC(), NoSpace: failure.NoSpace,
				Answered: status.Answered(failure),
			})
		}
	}
	return view
}

// utcTime is a status timestamp as the API serves one: UTC, and absent when
// it is.
func utcTime(t *metav1.Time) *time.Time {
	if t == nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}
