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

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/registrykeeper"
)

// The registry's volume keeper, read from the operator's side (#650).
//
// The keeper is a sidecar in the registry's pod (internal/registrykeeper): it
// holds the reserve that lets a full volume collect its garbage, follows zot's
// log for how each collection went, and measures which repositories take the
// room. It answers on a port of its own, on the registry's Service, and it
// holds no Kubernetes credential — the registry's pod is published on the
// internet, so the operator asks it rather than giving it a token to write
// with. What it answers lands on `status.registryVolume`, where the Storage
// screen and the `registry.gc-failing` signal read it.

const (
	// registryKeeperInterval is how often the keeper is asked. The collector
	// runs hourly by default and the reserve is checked every thirty
	// seconds, so a minute loses nothing worth knowing.
	registryKeeperInterval = time.Minute

	// registryKeeperRefresh is how stale `observedAt` may grow while nothing
	// else changes. The status is written when what the keeper says changes,
	// and this often otherwise, so the singleton is not rewritten every minute
	// to move one timestamp.
	registryKeeperRefresh = 10 * time.Minute
)

// RegistryKeeperWatcher records what the registry's volume keeper reports.
type RegistryKeeperWatcher struct {
	// Client reads and writes the Kitchen singleton.
	Client client.Client

	// HTTP reaches the keeper. Nil is a client with a short timeout.
	HTTP *http.Client

	// URL overrides the keeper's address. Tests alone set it.
	URL string

	// Now is the clock. Nil is time.Now.
	Now func() time.Time

	// Interval overrides registryKeeperInterval. Tests alone set it.
	Interval time.Duration
}

// NeedLeaderElection keeps one writer of the field.
func (w *RegistryKeeperWatcher) NeedLeaderElection() bool { return true }

func (w *RegistryKeeperWatcher) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

// Start implements manager.Runnable.
func (w *RegistryKeeperWatcher) Start(ctx context.Context) error {
	interval := w.Interval
	if interval <= 0 {
		interval = registryKeeperInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := w.ObserveOnce(ctx); err != nil {
			logf.FromContext(ctx).V(1).Info("the registry keeper's report was not recorded", "reason", err.Error())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// registryKeeperURL is the keeper's report, on the registry's Service.
func registryKeeperURL(registry *platformRegistry) string {
	return fmt.Sprintf("http://%s.%s.svc:%d%s",
		registry.Service, PlatformNamespace, registrykeeper.Port, registrykeeper.StatusPath)
}

// ObserveOnce asks the keeper once and records the answer.
//
// A keeper that cannot be reached leaves its last answer in place with the
// error beside it, for the reason a failed prune pass does: a collector that
// was failing has not recovered because nobody could ask it.
func (w *RegistryKeeperWatcher) ObserveOnce(ctx context.Context) error {
	kitchen := &kitchenv1alpha1.Kitchen{}
	if err := w.Client.Get(ctx, types.NamespacedName{Name: KitchenSingletonName}, kitchen); err != nil {
		return client.IgnoreNotFound(err)
	}
	registry := resolveRegistry(kitchen)
	if registry == nil {
		return w.publish(ctx, kitchen, nil)
	}
	url := w.URL
	if url == "" {
		url = registryKeeperURL(registry)
	}
	report, err := w.fetch(ctx, url)
	if err != nil {
		failed := &kitchenv1alpha1.RegistryVolumeStatus{}
		if previous := kitchen.Status.RegistryVolume; previous != nil {
			failed = previous.DeepCopy()
		}
		failed.Error = err.Error()
		return w.publish(ctx, kitchen, failed)
	}
	return w.publish(ctx, kitchen, registryVolumeStatus(report, w.now()))
}

func (w *RegistryKeeperWatcher) fetch(ctx context.Context, url string) (*registrykeeper.Report, error) {
	httpClient := w.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	response, err := httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("the registry's volume keeper did not answer: %w", err)
	}
	defer response.Body.Close() //nolint:errcheck
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the registry's volume keeper answered %s", response.Status)
	}
	report := &registrykeeper.Report{}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(report); err != nil {
		return nil, fmt.Errorf("the registry's volume keeper's report could not be read: %w", err)
	}
	return report, nil
}

// registryVolumeStatus is the keeper's report in the singleton's terms. The
// free space it measured is left out on purpose: it moves on every push, and
// the kubelet's volume stats already report it on the same screen.
func registryVolumeStatus(report *registrykeeper.Report, now time.Time) *kitchenv1alpha1.RegistryVolumeStatus {
	status := &kitchenv1alpha1.RegistryVolumeStatus{
		ObservedAt: ptrTime(now),
		Reserve: &kitchenv1alpha1.RegistryReserveStatus{
			State:      kitchenv1alpha1.RegistryReserveState(report.Reserve.State),
			Size:       report.Reserve.Size,
			Floor:      report.Reserve.Floor,
			Reason:     report.Reserve.Reason,
			ReleasedAt: metaTime(report.Reserve.ReleasedAt),
			CreatedAt:  metaTime(report.Reserve.CreatedAt),
			Error:      report.Reserve.Error,
		},
		GC: &kitchenv1alpha1.RegistryGCStatus{
			Enabled:     report.GC.Enabled,
			LastSuccess: metaTime(report.GC.LastSuccess),
			LastFailure: metaTime(report.GC.LastFailure),
			LastError:   report.GC.LastError,
		},
	}
	for i, failure := range report.GC.Failing {
		if i == registrykeeper.FailingRepositories {
			break
		}
		status.GC.Failing = append(status.GC.Failing, kitchenv1alpha1.RegistryGCFailure{
			Repository: failure.Repository, At: *ptrTime(failure.At), NoSpace: failure.NoSpace,
		})
	}
	if usage := report.Usage; usage != nil {
		status.LargestMeasuredAt = ptrTime(usage.MeasuredAt)
		for i, repository := range usage.Repositories {
			if i == registrykeeper.LargestRepositories {
				break
			}
			status.Largest = append(status.Largest, kitchenv1alpha1.RegistryRepositoryUsage{
				Repository: repository.Repository, Bytes: repository.Bytes,
			})
		}
	}
	return status
}

// publish writes the field when it says something new, or when observedAt has
// grown stale. A merge patch of the one field, so the Kitchen reconciler's
// writes to the rest of the status are neither undone nor in the way.
func (w *RegistryKeeperWatcher) publish(
	ctx context.Context, kitchen *kitchenv1alpha1.Kitchen, status *kitchenv1alpha1.RegistryVolumeStatus,
) error {
	if !registryVolumeChanged(kitchen.Status.RegistryVolume, status, w.now()) {
		return nil
	}
	before := kitchen.DeepCopy()
	kitchen.Status.RegistryVolume = status
	return w.Client.Status().Patch(ctx, kitchen, client.MergeFrom(before))
}

func registryVolumeChanged(current, next *kitchenv1alpha1.RegistryVolumeStatus, now time.Time) bool {
	if current == nil || next == nil {
		return current != next
	}
	a, b := current.DeepCopy(), next.DeepCopy()
	a.ObservedAt, b.ObservedAt = nil, nil
	// Semantic, because a time read back from the API server is in the
	// local zone and one just built is in UTC.
	if !equality.Semantic.DeepEqual(a, b) {
		return true
	}
	// Nothing new: worth a write only to move a stale observedAt forward. A
	// keeper that is not answering carries the old one, and moves nothing.
	switch {
	case next.ObservedAt == nil:
		return false
	case current.ObservedAt == nil:
		return true
	default:
		return next.ObservedAt.Sub(current.ObservedAt.Time) >= registryKeeperRefresh &&
			now.Sub(current.ObservedAt.Time) >= registryKeeperRefresh
	}
}

func metaTime(t *time.Time) *metav1.Time {
	if t == nil {
		return nil
	}
	return ptrTime(*t)
}

func ptrTime(t time.Time) *metav1.Time {
	converted := metav1.NewTime(t.UTC().Truncate(time.Second))
	return &converted
}
