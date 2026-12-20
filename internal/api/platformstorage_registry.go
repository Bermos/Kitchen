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
	return view
}
