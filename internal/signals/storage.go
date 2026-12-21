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

package signals

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/controller"
)

// The storage table of §7: the volumes underneath, and the store the whole
// design depends on being able to write to.

const (
	SignalPVCPending    ID = "pvc.pending"
	SignalPVCFilling    ID = "pvc.filling"
	SignalAttachFailed  ID = "volume.attach-failed"
	SignalStoreDisk     ID = "store.disk"
	SignalIngestStalled ID = "store.ingest-stalled"
	SignalFlowsLost     ID = "ingest.flows-lost"
)

// SignalPlatformVolumeFilling is store.disk asked of the platform's other
// volumes: the registry's, the accounts database's, the object store's.
const SignalPlatformVolumeFilling ID = "platform.volume-filling"

// SignalRegistryGCFailing is the registry's garbage collector failing, as the
// keeper beside it read zot's log (#650).
const SignalRegistryGCFailing ID = "registry.gc-failing"

// The event reasons the CSI path raises when a volume will not come up.
var attachFailureReasons = []string{"FailedAttachVolume", "FailedMount"}

func storageSignals() []Signal {
	return []Signal{{
		ID:       SignalPVCPending,
		Version:  2,
		Audience: AudienceOperator,
		Tiers:    Tiers{Operator: TierTicket},
		Summary:  "a PersistentVolumeClaim is unbound — the classic first-install hang",
		Requires: []Input{InputClaims},
		Evaluate: evaluatePVCPending,
	}, {
		ID:      SignalPVCFilling,
		Version: 2,
		// Deliberately developer, where §7 lists it under an operator table.
		// A volume past 85% is scoped to the claim's project, and it is the
		// owning developer who fills it and who can delete something or ask
		// for more — unlike the two operator-audience rules beside it, which
		// are a missing default StorageClass and a misbehaving CSI driver.
		// Audience now drives ForEnvironment, so this line puts it on that
		// project's diagnostics strip rather than merely labelling it.
		Audience: AudienceDeveloper,
		Tiers:    Tiers{Developer: TierTicket, Operator: TierTicket},
		Summary:  "a volume is past 85% used",
		Requires: []Input{InputVolumeStats},
		Evaluate: evaluatePVCFilling,
	}, {
		ID:       SignalAttachFailed,
		Version:  2,
		Audience: AudienceOperator,
		Tiers:    Tiers{Operator: TierTicket},
		Summary:  "the CSI driver could not attach or mount a volume",
		Requires: []Input{InputClusterEvents},
		Evaluate: evaluateAttachFailed,
	}, {
		ID: SignalStoreDisk,
		// Version 3: the fill it judges is the volume's, from the kubelet's
		// stats for the store's claim, rather than the `kitchen` database's
		// own parts over that claim's nominal capacity (#531).
		Version:  3,
		Audience: AudienceOperator,
		Tiers:    Tiers{Operator: TierTicket},
		Summary:  "the volume the telemetry store writes to is filling",
		// The volume reading alone. The store's own size is a clause of the
		// detail, not a term of the judgement, so a `system.parts` read that
		// failed must not turn a disk this rule can see perfectly well into an
		// unknown.
		Requires: []Input{InputStoreVolume},
		Evaluate: evaluateStoreDisk,
	}, {
		ID:       SignalPlatformVolumeFilling,
		Version:  1,
		Audience: AudienceOperator,
		Tiers:    Tiers{Operator: TierTicket},
		Summary:  "one of the platform's own volumes — the registry's, the accounts database's — is nearly full",
		// The singleton says which volumes are the platform's, and the
		// kubelet's stats say how full they are. A volume the stats carry no
		// row for is simply not judged: an absent reading is not a full disk.
		Requires: []Input{InputKitchen, InputVolumeStats},
		Evaluate: evaluatePlatformVolumeFilling,
	}, {
		ID:       SignalRegistryGCFailing,
		Version:  1,
		Audience: AudienceOperator,
		// A ticket at critical, like platform.volume-filling at full: what
		// it says is that the registry has stopped cleaning up, which turns
		// into every build failing to push over hours, not minutes — and the
		// volume filling up says the same thing again when it gets there.
		Tiers:   Tiers{Operator: TierTicket},
		Summary: "the registry's garbage collector is failing, so nothing it was meant to reclaim comes back",
		// The keeper's report, as the operator recorded it on the singleton.
		Requires: []Input{InputKitchen},
		Evaluate: evaluateRegistryGCFailing,
	}, {
		ID:       SignalIngestStalled,
		Version:  2,
		Audience: AudienceOperator,
		Tiers:    Tiers{Operator: TierTicket},
		Summary:  "nothing has been written to the store while pods are running",
		Requires: []Input{InputFreshness, InputPods},
		Evaluate: evaluateIngestStalled,
	}, {
		ID:       SignalFlowsLost,
		Version:  2,
		Audience: AudienceOperator,
		Tiers:    Tiers{Operator: TierLog},
		Summary:  "Hubble reported dropping events, so the request numbers under-report",
		Requires: []Input{InputIngest},
		Evaluate: evaluateFlowsLost,
	}}
}

// evaluatePVCPending names the suspect, because the reader's first install is
// exactly when they have least reason to guess it.
//
// A default StorageClass is one of the two things Kitchen keeps as a
// prerequisite rather than bundling — it has to exist before the cluster can
// run anything — and a cluster without one binds no claim at all. Every
// component that wants storage sits Pending, the pods sit Pending behind them,
// and nothing anywhere says the words "storage class".
func evaluatePVCPending(snapshot *Snapshot) []Finding {
	findings := make([]Finding, 0, 1)
	for i := range snapshot.Claims {
		claim := &snapshot.Claims[i]
		if claim.Status.Phase == corev1.ClaimBound || claim.DeletionTimestamp != nil {
			continue
		}
		scope := claimScope(claim.Namespace, claim.Name, snapshot)
		findings = append(findings, fire(SignalPVCPending, SeverityCritical, scope,
			claim.CreationTimestamp.Time,
			"storage is not bound",
			sentence(
				fmt.Sprintf("claim %s in namespace %s has been %s for %s",
					claim.Name, claim.Namespace, claimPhase(claim),
					duration(snapshot.Now.Sub(claim.CreationTimestamp.Time))),
				storageClassClause(claim),
				"a cluster with no default StorageClass binds nothing, and every pod waiting on the "+
					"claim stays Pending without ever saying so",
			),
			claimEvidence(claim.Namespace, claim.Name)))
	}
	return findings
}

func claimPhase(claim *corev1.PersistentVolumeClaim) string {
	if claim.Status.Phase == "" {
		return "unbound"
	}
	return strings.ToLower(string(claim.Status.Phase))
}

// storageClassClause says which class the claim asked for, since "none named,
// so the default" is the case that fails.
func storageClassClause(claim *corev1.PersistentVolumeClaim) string {
	if claim.Spec.StorageClassName == nil || *claim.Spec.StorageClassName == "" {
		return "it names no StorageClass, so it needs the cluster's default one"
	}
	return fmt.Sprintf("it asks for StorageClass %q", *claim.Spec.StorageClassName)
}

func evaluatePVCFilling(snapshot *Snapshot) []Finding {
	findings := make([]Finding, 0, 1)
	volumes := append([]VolumeUsage(nil), snapshot.VolumeUsage...)
	sort.Slice(volumes, func(i, j int) bool {
		if volumes[i].Namespace != volumes[j].Namespace {
			return volumes[i].Namespace < volumes[j].Namespace
		}
		return volumes[i].Claim < volumes[j].Claim
	})

	for _, volume := range volumes {
		if volume.UsedFraction < VolumeFullFraction {
			continue
		}
		scope := Scope{Kind: ScopeVolume, Project: volume.Project, Name: volume.Claim}
		if volume.Project == "" {
			scope.Namespace = volume.Namespace
		}
		findings = append(findings, fire(SignalPVCFilling, SeverityWarning, scope, snapshot.Now,
			fmt.Sprintf("volume %s full", percent(volume.UsedFraction)),
			sentence(
				fmt.Sprintf("%s of %s used on claim %s",
					bytes(float64(volume.UsedBytes)), bytes(float64(volume.CapacityBytes)),
					volume.Claim),
				"nothing in the API server knows how full a volume is — this comes from the "+
					"kubelet's volume stats, and it is the only warning there will be",
				growableClause(volume.Namespace),
			),
			claimEvidence(volume.Namespace, volume.Claim)))
	}
	return findings
}

// growableClause names the lever, for the volumes that have one.
//
// Only the platform's own volumes do: growing one means rewriting the claim
// template of the StatefulSet that made it, and a project's claim was made by
// nothing here — `POST /platform/storage/claims/{name}/resize` does not find
// it. A finding that told a project's owner to go and grow their volume would
// be pointing at a button that is not there, which is the failure #533's
// screen exists to stop making.
func growableClause(namespace string) string {
	if namespace != controller.PlatformNamespace {
		return ""
	}
	return "whether this volume can be grown is on Platform → Storage, where this evidence lands"
}

func evaluateAttachFailed(snapshot *Snapshot) []Finding {
	// One finding per claim rather than per event: a volume that will not
	// mount raises the same warning every two minutes for as long as the pod
	// keeps being retried, and thirty rows say no more than one.
	byClaim := map[string][]int{}
	for i, event := range snapshot.ClusterEvents {
		if !matchesAny(event.Reason, attachFailureReasons) {
			continue
		}
		claim := claimFromMessage(event.Message)
		if claim == "" {
			claim = event.Name
		}
		key := event.Namespace + "/" + claim
		byClaim[key] = append(byClaim[key], i)
	}

	keys := make([]string, 0, len(byClaim))
	for key := range byClaim {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	findings := make([]Finding, 0, len(keys))
	for _, key := range keys {
		namespace, claim, _ := strings.Cut(key, "/")
		newest := snapshot.ClusterEvents[byClaim[key][0]]
		since := newest.Timestamp
		var occurrences uint32
		for _, index := range byClaim[key] {
			event := snapshot.ClusterEvents[index]
			occurrences += maxUint32(event.Count, 1)
			if event.Timestamp.After(newest.Timestamp) {
				newest = event
			}
			if event.Timestamp.Before(since) {
				since = event.Timestamp
			}
		}
		scope := claimScope(namespace, claim, snapshot)
		findings = append(findings, fire(SignalAttachFailed, SeverityCritical, scope, since,
			"volume will not mount",
			sentence(
				fmt.Sprintf("%s in %s", plural(int(occurrences), "failure", "failures"),
					duration(snapshot.Now.Sub(since))),
				withReason(newest.Reason, newest.Message),
				"the pod cannot start until the CSI driver attaches it, and the pod's own status "+
					"shows only that it is waiting",
			),
			eventsEvidence(namespace, "", claim)))
	}
	return findings
}

// claimFromMessage digs the claim's name out of a kubelet mount failure, whose
// message names the volume by its pod-spec name and the claim beside it. It
// returns empty when the message is not shaped that way, and the caller falls
// back to the involved object.
func claimFromMessage(message string) string {
	const marker = "volume with name "
	index := strings.Index(message, marker)
	if index < 0 {
		return ""
	}
	rest := message[index+len(marker):]
	name, _, _ := strings.Cut(rest, " ")
	return strings.Trim(name, `"`)
}

// evaluateStoreDisk judges the *volume*, not the database.
//
// The store's own size — the `kitchen` database's active parts — is what
// retention governs, and it is the wrong numerator for a fill level: anything
// else sharing the disk is in neither it nor the claim's nominal capacity, so
// the ratio of the two read 8.4% on a volume that was 89% full and the rule
// this platform has for exactly that outcome never fired (#531). The fill comes
// from the kubelet's stats for the store's claim, which is the same reading the
// storage table draws and which matches `df` inside the pod.
//
// The store's own size stays in the detail, because it is what says whether
// retention is the lever: a disk that is full of telemetry is a retention
// decision, and a disk that is full of something else is not. It is a clause
// and not a term of the judgement, which is why the rule requires the volume
// reading alone — a store that could not answer for itself does not stop this
// rule seeing a full disk.
func evaluateStoreDisk(snapshot *Snapshot) []Finding {
	store := snapshot.Store
	volume := store.Volume
	if volume == nil || volume.CapacityBytes == 0 {
		// Nothing measured the disk. The gatherer has marked
		// [InputStoreVolume] and the rule reports that it could not be
		// evaluated rather than reporting health it never read; this is the
		// belt to that pair of braces.
		return nil
	}
	if volume.UsedFraction < StoreDiskFraction {
		return nil
	}
	scope := Scope{Kind: ScopePlatform, Name: "store"}
	return []Finding{fire(SignalStoreDisk, SeverityCritical, scope, snapshot.Now,
		fmt.Sprintf("telemetry store's volume %s full", percent(volume.UsedFraction)),
		sentence(
			// "the store's volume" rather than "claim", because pvc.filling
			// says the latter about the same claim and two findings on one
			// screen should not open with the same words.
			fmt.Sprintf("%s of %s used on the store's volume %s", bytes(float64(volume.UsedBytes)),
				bytes(float64(volume.CapacityBytes)), volume.Claim),
			storeShareClause(store),
			retentionClause(snapshot),
			"a full store stops accepting writes, which takes logs, metrics and requests down "+
				"together and leaves every screen looking merely empty",
			// The other lever, and the one this finding used to name nowhere
			// (#533). Worded as where to look rather than as a promise: only
			// a volume on a storage class that admits expansion can be grown
			// at all, and that is a fact about the cluster this rule has no
			// reading of. The screen it points at does, and says so.
			"whether the volume itself can be grown is on Platform → Storage, where this evidence lands",
		),
		EvidencePlatformStorage)}
}

// storeShareClause says how much of the full disk the telemetry itself is,
// which is the difference between a retention problem and a lodger.
func storeShareClause(store StoreHealth) string {
	if store.BytesOnDisk == 0 {
		return ""
	}
	return fmt.Sprintf("the telemetry itself is %s of that", bytes(float64(store.BytesOnDisk)))
}

// retentionClause names the lever, since retention is the one thing that
// changes the store's size.
//
// It reports the *longest* telemetry class rather than a class each: a
// finding is one line, and the number worth putting in it is the one bounding
// the disk. The whole model is on `GET /platform/retention`.
func retentionClause(snapshot *Snapshot) string {
	if snapshot.Platform.RetentionDays <= 0 {
		return ""
	}
	return fmt.Sprintf("the longest telemetry retention is %d days", snapshot.Platform.RetentionDays)
}

// platformVolumeRole is what one of the platform's own volumes is for, in the
// words a finding about it needs: what is filling, what stops when it is full,
// and the lever other than growing it, where there is one.
type platformVolumeRole struct {
	name        string
	consequence string
	lever       string
}

// platformVolumeRoles are keyed by `app.kubernetes.io/component`, which is how
// status.storage.volumes names them. A volume of a component missing here is
// still judged — it is the platform's, and full is full — and says less about
// itself.
var platformVolumeRoles = map[string]platformVolumeRole{
	"registry": {
		name:        "image registry",
		consequence: "once full, builds cannot push and nothing new deploys",
		// The registry keeps exactly the images releases reference, which
		// is what makes the release retention its lever. Said briefly: the
		// detail also names the largest repositories, and is bounded.
		lever: "or keep fewer releases per project (build settings)",
	},
	"postgres": {
		name:        "accounts database",
		consequence: "once it is full, Postgres stops accepting writes, and signing in fails with it",
	},
	"objectstore": {
		name:        "object store",
		consequence: "once it is full, every project's bucket refuses uploads",
	},
}

// storeComponent is the telemetry store's component, whose volume is
// store.disk's to judge — with the retention lever and the store's own share
// of the disk, which this rule knows nothing about. Judging it here as well
// would put two platform findings on one disk.
const storeComponent = "clickhouse"

// evaluatePlatformVolumeFilling is store.disk for every other volume the
// platform keeps for itself.
//
// pvc.filling already fires on these at 85%, as a warning about a claim. That
// is the wrong shape for them twice over. It comes too late: the bundled
// registry refused pushes with ENOSPC at a reading of 85% on a 20Gi volume,
// because a push needs room for every layer at once and the kubelet samples
// between pushes — so this warns from [PlatformVolumeWarnFraction]. And it says
// too little: a full registry is every project's builds failing to push, not
// one project's disk, so from [VolumeFullFraction] this one is critical and
// says what stops.
func evaluatePlatformVolumeFilling(snapshot *Snapshot) []Finding {
	usage := make(map[string]VolumeUsage, len(snapshot.VolumeUsage))
	for _, volume := range snapshot.VolumeUsage {
		if volume.Namespace == controller.PlatformNamespace {
			usage[volume.Claim] = volume
		}
	}

	findings := make([]Finding, 0, 1)
	for i := range snapshot.Platform.Volumes {
		platformVolume := &snapshot.Platform.Volumes[i]
		if platformVolume.Component == storeComponent {
			continue
		}
		claims := append([]string(nil), platformVolume.Claims...)
		sort.Strings(claims)
		for _, claim := range claims {
			if claim == snapshot.Store.Claim && claim != "" {
				continue
			}
			volume, measured := usage[claim]
			if !measured || volume.CapacityBytes == 0 || volume.UsedFraction < PlatformVolumeWarnFraction {
				continue
			}
			findings = append(findings, platformVolumeFinding(snapshot, platformVolume, volume))
		}
	}
	return findings
}

func platformVolumeFinding(
	snapshot *Snapshot,
	platformVolume *kitchenv1alpha1.PlatformVolumeStatus,
	volume VolumeUsage,
) Finding {
	role, known := platformVolumeRoles[platformVolume.Component]
	if !known {
		role = platformVolumeRole{
			name:        platformVolume.StatefulSet,
			consequence: "once it is full, whatever writes to it fails",
		}
	}
	severity := SeverityWarning
	if volume.UsedFraction >= VolumeFullFraction {
		severity = SeverityCritical
	}
	scope := Scope{Kind: ScopeVolume, Namespace: controller.PlatformNamespace, Name: volume.Claim}
	detail := sentence(
		// "the registry's volume" rather than "claim", because
		// pvc.filling says the latter about the same claim from 85%.
		fmt.Sprintf("%s of %s used on the %s's volume %s", bytes(float64(volume.UsedBytes)),
			bytes(float64(volume.CapacityBytes)), role.name, volume.Claim),
		role.consequence,
		growClause(platformVolume, volume.Claim),
		role.lever,
	)
	return fire(SignalPlatformVolumeFilling, severity, scope, snapshot.Now,
		fmt.Sprintf("%s volume %s full", role.name, percent(volume.UsedFraction)),
		sentence(detail, largestClause(snapshot, platformVolume, MaxDetailLength-len(detail)-len("; "))),
		claimEvidence(controller.PlatformNamespace, volume.Claim))
}

// registryComponent is the registry's `app.kubernetes.io/component`.
const registryComponent = "registry"

// largestClause names the repositories filling the registry's volume, as the
// keeper last measured them, so that whoever reads the finding knows whose
// builds to look at — the cure is very often in that project's own image, a
// large layer that changes on every build, rather than in the registry. It
// names as many as fit in room bytes and counts the rest, so the lever before
// it is never the part a bounded detail cuts off.
func largestClause(snapshot *Snapshot, platformVolume *kitchenv1alpha1.PlatformVolumeStatus, room int) string {
	volume := snapshot.Platform.RegistryVolume
	if platformVolume.Component != registryComponent || volume == nil || len(volume.Largest) == 0 {
		return ""
	}
	const prefix = "largest repositories: "
	names := make([]string, 0, len(volume.Largest))
	for _, repository := range volume.Largest {
		names = append(names, fmt.Sprintf("%s (%s)", repository.Repository, bytes(float64(repository.Bytes))))
	}
	listed := namesWithin(names, room-len(prefix))
	if listed == "" {
		return ""
	}
	return prefix + listed
}

// namesWithin lists as many of names as fit in room bytes, in order, and
// counts the rest: "a, b and 3 more". It answers "" when not even one fits.
func namesWithin(names []string, room int) string {
	for shown := len(names); shown > 0; shown-- {
		listed := strings.Join(names[:shown], ", ")
		if rest := len(names) - shown; rest > 0 {
			listed += fmt.Sprintf(" and %d more", rest)
		}
		if len(listed) <= room {
			return listed
		}
	}
	return ""
}

// evaluateRegistryGCFailing turns the collector's failures into one finding.
//
// zot collects each repository on its own and logs the outcome and nothing
// else, so before the keeper read that log a registry whose collection failed
// for every repository read as healthy everywhere the platform looked, while
// it filled. The finding says which repositories, the registry's own error,
// and what the reserve on the volume can still do about it — which decides
// whether the registry recovers by itself or needs somebody.
//
// A failure for lack of space the keeper already answered — it released the
// reserve for it, or a collection since made the room — raises nothing. The
// platform has done what the finding would ask for, and what is left is the
// collector's next run, which nobody can hurry; a finding nobody can act on is
// noise, and a critical one is worse. If the room was not enough, the next
// failure is newer than the release and raises this at once, saying the
// reserve is spent. The screen still shows the answered failure as recovering.
//
// The detail is bounded, so it is built from the end: the reserve, the lever
// and a stale keeper are never cut; the registry's error is shortened to fit,
// and as many repositories are named as there is room for.
func evaluateRegistryGCFailing(snapshot *Snapshot) []Finding {
	volume := snapshot.Platform.RegistryVolume
	if volume == nil || volume.GC == nil || !volume.GC.Enabled {
		return nil
	}
	failing := volume.Unanswered()
	if len(failing) == 0 {
		return nil
	}
	noSpace := false
	newest := failing[0].At.Time
	names := make([]string, 0, len(failing))
	for _, failure := range failing {
		noSpace = noSpace || failure.NoSpace
		if failure.At.After(newest) {
			newest = failure.At.Time
		}
		names = append(names, failure.Repository)
	}
	claim := registryClaim(snapshot)

	tail := sentence(
		reserveClause(volume.Reserve, noSpace, claim, snapshot.Now),
		registryGCLever(snapshot, volume.Reserve, noSpace, claim),
		keeperStaleClause(volume, snapshot.Now),
	)
	headline := fmt.Sprintf("the latest collection failed for %s", plural(len(failing), "repository", "repositories"))
	ago := " " + duration(snapshot.Now.Sub(newest)) + " ago"
	cause := registryNoSpace
	if !noSpace {
		cause = volume.GC.LastError
		if cause == "" || strings.Contains(cause, registryNoSpace) {
			cause = "the registry gave no reason"
		}
	}
	// What is left once the tail, the headline's fixed words and a short
	// list of names are placed goes to the registry's own error.
	room := MaxDetailLength - len(tail) - len("; ") - len(headline) - len(ago) - len(": ")
	const minimumList = 40
	if limit := room - minimumList - len(" ()"); len(cause) > limit {
		cause = truncateTo(cause, max(limit, 24))
	}
	if listed := namesWithin(names, room-len(cause)-len(" ()")); listed != "" {
		headline += " (" + listed + ")"
	}
	headline += ago + ": " + cause

	scope := Scope{Kind: ScopePlatform, Name: registryComponent}
	return []Finding{fire(SignalRegistryGCFailing, SeverityCritical, scope, snapshot.Now,
		"the registry's garbage collector is failing",
		sentence(headline, tail),
		EvidencePlatformStorage)}
}

// truncateTo shortens text to at most limit bytes, ellipsis included, without
// cutting a rune in half.
func truncateTo(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit - len("…")
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

// registryClaim is the registry's volume claim, or "" where it has none —
// `registry.persistence.enabled=false`, a volume that is the pod's own.
func registryClaim(snapshot *Snapshot) string {
	for i := range snapshot.Platform.Volumes {
		platformVolume := &snapshot.Platform.Volumes[i]
		if platformVolume.Component == registryComponent && len(platformVolume.Claims) > 0 {
			return platformVolume.Claims[0]
		}
	}
	return ""
}

// registryNoSpace is ENOSPC's text, which is how a collection that failed for
// lack of room is told from one that failed for anything else.
const registryNoSpace = "no space left on device"

// reserveClause says what the reserve has already done. It is only asked
// about failures the keeper has not answered, so a released reserve here is
// one the collection failed again after.
func reserveClause(reserve *kitchenv1alpha1.RegistryReserveStatus, noSpace bool, claim string, now time.Time) string {
	if reserve == nil {
		return ""
	}
	if !noSpace {
		return "this is not a lack of space"
	}
	switch reserve.State {
	case kitchenv1alpha1.RegistryReserveReleased:
		clause := "it failed again after the reserve was released"
		if reserve.ReleasedAt != nil {
			clause += " " + duration(now.Sub(reserve.ReleasedAt.Time)) + " ago"
		}
		return clause + ", so the reserve is spent"
	case kitchenv1alpha1.RegistryReserveHeld:
		if reserve.Error != "" {
			return "its reserve is held and could not be released: " + truncateTo(reserve.Error, 80)
		}
		return "its reserve is still held, and is released as soon as the keeper reads this"
	case kitchenv1alpha1.RegistryReserveWaiting:
		return "its volume has never had room for the reserve"
	case kitchenv1alpha1.RegistryReserveOff:
		if claim == "" {
			return "it keeps no reserve: its volume is the pod's own, not a persistent one"
		}
		return "it keeps no reserve (registry.reserve.size is 0)"
	}
	return ""
}

// registryGCLever is what to do. Out of space with the reserve spent, the
// lever that works now is room: keeping fewer releases untags more, but
// untagging frees nothing until the collector can run.
func registryGCLever(
	snapshot *Snapshot, reserve *kitchenv1alpha1.RegistryReserveStatus, noSpace bool, claim string,
) string {
	if !noSpace {
		return "the registry's log has the rest of the error"
	}
	if reserve != nil && reserve.State == kitchenv1alpha1.RegistryReserveHeld && reserve.Error == "" {
		return ""
	}
	if claim == "" {
		return "a volume that is not persistent cannot be grown: registry.persistence.enabled gives it one"
	}
	lever := "grow its volume on Platform → Storage"
	for i := range snapshot.Platform.Volumes {
		if platformVolume := &snapshot.Platform.Volumes[i]; platformVolume.Component == registryComponent {
			lever = growClause(platformVolume, claim)
			break
		}
	}
	return lever + ", then keep fewer releases"
}

// keeperStaleClause owns up to reading an old report. Why the keeper did not
// answer is on the screen; the finding only has room to say that it did not.
func keeperStaleClause(volume *kitchenv1alpha1.RegistryVolumeStatus, now time.Time) string {
	if volume.Error == "" {
		return ""
	}
	if volume.ObservedAt == nil {
		return "the keeper has not answered yet"
	}
	return fmt.Sprintf("the keeper has not answered for %s, so this may be out of date",
		duration(now.Sub(volume.ObservedAt.Time)))
}

// growClause names the lever every platform volume has, unless its storage
// class has said it does not: a volume on a class that admits no expansion
// can only be replaced, and a finding pointing at a resize that will be
// refused is pointing at a button that is greyed out.
func growClause(platformVolume *kitchenv1alpha1.PlatformVolumeStatus, claim string) string {
	if platformVolume.Expandable != nil && !*platformVolume.Expandable {
		class := "its storage class"
		if platformVolume.StorageClass != "" {
			class = fmt.Sprintf("its storage class %s", platformVolume.StorageClass)
		}
		return class + " does not allow expansion, so it cannot be grown in place"
	}
	return fmt.Sprintf("grow it on Platform → Storage (POST /platform/storage/claims/%s/resize)", claim)
}

// evaluateIngestStalled is node.silent asked of everybody at once.
//
// The "while pods run" half is what keeps it quiet on an idle cluster: a
// platform with nothing scheduled genuinely has nothing to say, and reporting
// its silence would be reporting that it is switched off.
func evaluateIngestStalled(snapshot *Snapshot) []Finding {
	if len(snapshot.Pods) == 0 {
		return nil
	}
	newest := snapshot.Store.NewestRow
	for _, lastSeen := range snapshot.Freshness {
		if lastSeen.After(newest) {
			newest = lastSeen
		}
	}
	silence := snapshot.Now.Sub(newest)
	if !newest.IsZero() && silence < IngestStalledAfter {
		return nil
	}

	scope := Scope{Kind: ScopePlatform, Name: "ingest"}
	return []Finding{fire(SignalIngestStalled, SeverityCritical, scope,
		ingestStalledSince(snapshot, newest),
		"nothing is reaching the store",
		sentence(
			ingestSilenceClause(silence, newest),
			fmt.Sprintf("%s are running and producing output", plural(len(snapshot.Pods), "pod", "pods")),
			"logs, metrics and requests all arrive through the same collector, so every screen goes "+
				"quiet together rather than one of them breaking",
		),
		EvidencePlatformStorage)}
}

func ingestSilenceClause(silence time.Duration, newest time.Time) string {
	if newest.IsZero() {
		return fmt.Sprintf("no row within the last %s", duration(FreshnessLookback))
	}
	return "newest row is " + duration(silence) + " old"
}

func ingestStalledSince(snapshot *Snapshot, newest time.Time) time.Time {
	if newest.IsZero() {
		return snapshot.Now.Add(-FreshnessLookback)
	}
	return newest
}

// evaluateFlowsLost is the one rule whose whole purpose is to contradict a
// number the platform is showing.
//
// Hubble drops events when a node's ring buffer overflows or the consumer
// lags, and Relay reports the drops in-stream. Nothing else notices: the
// request counts are simply lower than the traffic was, the charts are
// smooth, and every rate computed from them is wrong in the same direction.
func evaluateFlowsLost(snapshot *Snapshot) []Finding {
	ingest := snapshot.Ingest
	if ingest.FlowsLost < FlowsLostFiring && ingest.Reconnects == 0 {
		return nil
	}
	scope := Scope{Kind: ScopePlatform, Name: "flows"}
	return []Finding{fire(SignalFlowsLost, SeverityWarning, scope,
		flowsLostSince(snapshot, ingest),
		"request counts are under-reporting",
		sentence(
			flowsLostHeadline(ingest),
			"Hubble drops events when a node's buffer overflows or the follower lags; the rows that "+
				"survive are correct, there are simply fewer of them than there were requests",
			"raise hubble.eventBufferCapacity if this persists",
		),
		EvidencePlatformStorage)}
}

func flowsLostHeadline(ingest IngestHealth) string {
	clauses := make([]string, 0, 2)
	if ingest.FlowsLost > 0 {
		clauses = append(clauses, fmt.Sprintf("%d flow events lost in %s",
			ingest.FlowsLost, duration(ingest.Window)))
	}
	if ingest.Reconnects > 0 {
		clauses = append(clauses, fmt.Sprintf("%s, each leaving a gap of unknown size",
			plural(ingest.Reconnects, "stream reconnect", "stream reconnects")))
	}
	return strings.Join(clauses, " and ")
}

func flowsLostSince(snapshot *Snapshot, ingest IngestHealth) time.Time {
	if !ingest.LastLoss.IsZero() {
		return ingest.LastLoss
	}
	return snapshot.Now.Add(-ingest.Window)
}

// claimScope attributes a claim to the project whose namespace holds it, and
// to the platform namespace otherwise.
func claimScope(namespace, claim string, snapshot *Snapshot) Scope {
	if project := projectOfNamespace(snapshot, namespace); project != "" {
		return Scope{Kind: ScopeVolume, Project: project, Name: claim}
	}
	return Scope{Kind: ScopeVolume, Namespace: namespace, Name: claim}
}

// projectOfNamespace maps an application namespace back to its project, which
// only the operator's own naming convention can do.
func projectOfNamespace(snapshot *Snapshot, namespace string) string {
	for i := range snapshot.Environments {
		project := snapshot.Environments[i].Spec.ProjectRef.Name
		if controller.AppNamespace(project) == namespace {
			return project
		}
	}
	return ""
}

func matchesAny(value string, candidates []string) bool {
	for _, candidate := range candidates {
		if strings.EqualFold(value, candidate) {
			return true
		}
	}
	return false
}

func maxUint32(value, floor uint32) uint32 {
	if value < floor {
		return floor
	}
	return value
}
