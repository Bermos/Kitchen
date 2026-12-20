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

package clickhouse

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Event types, as written into the `type` column. The vocabulary is the
// activity feed's: what a person scanning "what happened recently" wants to
// read, not the reconcilers' internal state machine.
const (
	EventBuildSucceeded = "build.succeeded"
	EventBuildFailed    = "build.failed"
	// A commit the platform read and had nothing to build for: its source at
	// the project's build root is byte-identical to the one the last build
	// used (#500). It is in the feed for the reason `preview.refused` is —
	// the absence of a deploy is otherwise invisible — and it is its own type
	// rather than a quiet success because it is neither a failure nor a
	// deployment, and the feed's reader must not read it as either.
	EventBuildSkipped      = "build.skipped"
	EventReleasePromoted   = "release.promoted"
	EventReleaseRolledBack = "release.rolledBack"
	EventReleasePruned     = "release.pruned"
	// Images taken out of a project's registry repositories because no
	// release and no unfinished build references them any more. It follows
	// `release.pruned` — the release went first, and its image after — and
	// is in the feed because an image disappearing is otherwise noticed only
	// when something tries to pull it.
	EventRegistryPruned = "registry.pruned"
	// A release cut from the commit an environment was already running, with
	// the project's settings as they stand now (#392). It is its own type
	// beside `release.promoted` and `release.rolledBack` because it is the
	// one deploy nobody's commit caused: the feed's reader is asking "why did
	// this change when nothing was pushed", and the answer is this entry.
	EventReleaseRedeployed = "release.redeployed"
	EventPreviewCreated    = "preview.created"
	EventPreviewRemoved    = "preview.removed"
	// A preview the platform declined to create: the project is at its
	// ceiling (#294), or the pull request comes from a fork the project does
	// not publish (#422). It is in the feed because the absence of a preview
	// is otherwise only visible on the pull request that asked for one — and
	// the fork case doubly so, since nothing else in the platform records a
	// delivery it decided not to act on. The message says which it was.
	EventPreviewRefused = "preview.refused"
	// A preview taken off the air without being torn down, and brought back
	// (#656): by the staleness sweep, by somebody through the API, or — for
	// a resume — by a new commit routed to it. Both are in the feed because a
	// preview whose URL stopped answering with nobody having deployed
	// anything is otherwise unaccountable, and the message says who and why.
	EventPreviewPaused  = "preview.paused"
	EventPreviewResumed = "preview.resumed"
	EventClaimBound     = "claim.bound"
	EventClaimFailed    = "claim.failed"
	EventClaimCreated   = "claim.created"
	EventClaimDeleted   = "claim.deleted"

	// One project asking another for a binding to its offering, and the
	// answer (#495). All three are in the feed because the whole exchange
	// happens between two projects and neither can see the other's
	// reconciler: the request lands in the *provider's* feed, where the
	// people who can answer it are looking, and the decision lands in the
	// *consumer's*, where the people waiting for it are.
	EventBindingRequested = "binding.requested"
	EventBindingApproved  = "binding.approved"
	EventBindingDenied    = "binding.denied"
	EventProjectCreated   = "project.created"
	EventProjectDeleted   = "project.deleted"
	EventDomainAttached   = "domain.attached"
	EventDomainRemoved    = "domain.removed"

	// An environment declared before anything deployed into it (#491). It is
	// in the feed because an environment appearing with no deploy behind it
	// is otherwise unaccountable: every other environment in the list got
	// there by somebody's build.
	EventEnvironmentDeclared = "environment.declared"

	// One run of a scheduled process. Both outcomes are in the feed rather
	// than only the failure, because "it ran at 03:00 and took nine seconds"
	// is the entry that makes the absence of an entry mean something.
	EventRunSucceeded = "run.succeeded"
	EventRunFailed    = "run.failed"
	// A run somebody started by hand, off the schedule. Only the manual ones
	// are announced at their start: a schedule firing is not news until it
	// has an outcome, and a person pressing the button wants to see that the
	// press landed.
	EventRunStarted = "run.started"

	// A rotated credential reaching what is already running. The rotation
	// itself is a write, and lands in the audit log; this is its consequence
	// — the workloads that read the value restarting to pick it up — which
	// nothing else would account for. A pod roll nobody asked for, at a
	// moment nobody deployed anything, is exactly the entry a person watching
	// an application needs to be able to explain.
	EventSecretRotated = "secret.rotated"

	// Break-glass exceptions. Granting one is exactly the kind of thing a
	// person scanning "what happened recently" should trip over.
	EventExceptionGranted  = "exception.granted"
	EventExceptionResolved = "exception.resolved"

	// An environment that stopped being healthy without anybody deploying
	// anything: a failed deploy task, or a workload that was available and
	// stopped being available while running the release it already had.
	//
	// It is edge-triggered — recorded on the transition, not on every
	// reconcile that observes the state — because a feed that repeated it
	// every ten seconds would be a feed with one entry in it.
	EventEnvironmentUnhealthy = "environment.unhealthy"

	// A saved query whose alert crossed its threshold. It is in this feed
	// rather than only in a notification for the same reason everything else
	// is: what somebody was told about, and why, should be answerable from
	// one place.
	EventAlertFiring = "alert.firing"

	// The platform's own upgrades. They name no project, environment or
	// release because they are about the installation itself — which is
	// precisely why they are worth reading in the same feed: an app that
	// changed behaviour at the same moment the platform did is a question the
	// feed can now answer.
	EventPlatformUpdated      = "platform.updated"
	EventPlatformUpdateFailed = "platform.updateFailed"
)

// DefaultEventLimit is how many entries a feed request returns when it does
// not ask for a number, and MaxEventLimit the ceiling on what it may ask for.
const (
	DefaultEventLimit = 50
	MaxEventLimit     = 500
)

// Event is one entry of the platform's activity: a release moving, a build
// finishing, a preview coming or going. The object fields name what the entry
// is about so a feed can link to it; empty ones are simply not involved.
type Event struct {
	Timestamp   time.Time `json:"timestamp"`
	Type        string    `json:"type"`
	Project     string    `json:"project,omitempty"`
	Environment string    `json:"environment,omitempty"`
	Build       string    `json:"build,omitempty"`
	Release     string    `json:"release,omitempty"`
	Claim       string    `json:"claim,omitempty"`
	// Process and Run name one of a project's workers or scheduled jobs and,
	// for a scheduled one, the Job that was the run. They are the join back to
	// that run's output, which the log store keys the same way.
	Process string `json:"process,omitempty"`
	Run     string `json:"run,omitempty"`
	Message string `json:"message"`
	// Actor is who caused it: an authenticated API caller by name, or
	// "operator" for things the reconcilers decided on their own.
	Actor string `json:"actor,omitempty"`
	// Value carries the one number some events have — a finished build's
	// duration in seconds.
	Value float64 `json:"value,omitempty"`
}

// eventRow is the wire shape, both directions: JSONEachRow in and out. The
// timestamp is a string for the same reason logRow's is (see timestampAlias).
type eventRow struct {
	Timestamp   string  `json:"ts"`
	Type        string  `json:"type"`
	Project     string  `json:"project"`
	Environment string  `json:"environment"`
	Build       string  `json:"build"`
	Release     string  `json:"release"`
	Claim       string  `json:"claim"`
	Process     string  `json:"process"`
	Run         string  `json:"run"`
	Message     string  `json:"message"`
	Actor       string  `json:"actor"`
	Value       float64 `json:"value"`
}

// InsertEvent writes one activity entry. A zero timestamp means "now".
func (c *Client) InsertEvent(ctx context.Context, event Event) error {
	timestamp := event.Timestamp
	if timestamp.IsZero() {
		timestamp = time.Now()
	}
	row, err := json.Marshal(map[string]any{
		"timestamp":   timestamp.UTC().Format("2006-01-02 15:04:05.000"),
		"type":        event.Type,
		"project":     event.Project,
		"environment": event.Environment,
		"build":       event.Build,
		"release":     event.Release,
		"claim":       event.Claim,
		"process":     event.Process,
		"run":         event.Run,
		"message":     event.Message,
		"actor":       event.Actor,
		"value":       event.Value,
	})
	if err != nil {
		return err
	}
	statement := fmt.Sprintf("INSERT INTO %s.%s FORMAT JSONEachRow\n%s",
		quoteIdentifier(c.cfg.Database), quoteIdentifier(EventsTable), row)
	return c.Exec(ctx, statement)
}

// EventQuery selects activity entries, newest first. The zero value is valid
// and answers the whole feed: unlike logs, the events table is small enough
// that "everything recent" is a reasonable question.
type EventQuery struct {
	// Project narrows the feed to one project's activity.
	Project string
	// Since bounds the window. Zero is an open start.
	Since time.Time
	// Limit caps the number of entries, defaulting to DefaultEventLimit.
	Limit int
}

// QueryEvents reads the activity feed, newest first.
func (c *Client) QueryEvents(ctx context.Context, query EventQuery) ([]Event, error) {
	limit := query.Limit
	if limit < 1 {
		limit = DefaultEventLimit
	}
	if limit > MaxEventLimit {
		limit = MaxEventLimit
	}

	conditions := []string{"1 = 1"}
	params := map[string]string{"limit": strconv.Itoa(limit)}
	if query.Project != "" {
		conditions = append(conditions, "project = {project:String}")
		params["project"] = query.Project
	}
	if !query.Since.IsZero() {
		conditions = append(conditions, "timestamp >= parseDateTime64BestEffort({since:String}, 3, 'UTC')")
		params["since"] = query.Since.UTC().Format(time.RFC3339Nano)
	}

	statement := fmt.Sprintf(`SELECT
    formatDateTime(timestamp, '%%Y-%%m-%%dT%%H:%%i:%%S.%%fZ', 'UTC') AS %s,
    type, project, environment, build, release, claim, process, run, message, actor, value
FROM %s.%s
WHERE %s
ORDER BY timestamp DESC
LIMIT {limit:UInt32}
FORMAT JSONEachRow`,
		timestampAlias, quoteIdentifier(c.cfg.Database), quoteIdentifier(EventsTable), strings.Join(conditions, " AND "))

	body, err := c.QueryWithParams(ctx, statement, params)
	if err != nil {
		return nil, err
	}

	events := make([]Event, 0, limit)
	for _, raw := range strings.Split(body, "\n") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		row := eventRow{}
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			return nil, fmt.Errorf("unreadable event row: %w", err)
		}
		timestamp, err := time.Parse("2006-01-02T15:04:05.999Z", row.Timestamp)
		if err != nil {
			return nil, fmt.Errorf("unreadable event timestamp %q: %w", row.Timestamp, err)
		}
		events = append(events, Event{
			Timestamp:   timestamp,
			Type:        row.Type,
			Project:     row.Project,
			Environment: row.Environment,
			Build:       row.Build,
			Release:     row.Release,
			Claim:       row.Claim,
			Process:     row.Process,
			Run:         row.Run,
			Message:     row.Message,
			Actor:       row.Actor,
			Value:       row.Value,
		})
	}
	return events, nil
}
