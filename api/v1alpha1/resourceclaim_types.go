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

package v1alpha1

import (
	"encoding/json"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ClaimDeletionPolicy says what happens to the provisioned resource when its
// claim is deleted.
// +kubebuilder:validation:Enum=Retain;Delete
type ClaimDeletionPolicy string

const (
	// ClaimRetain keeps the provisioned resource at the provider. Only the
	// platform's own bookkeeping — binding Secrets and preview branches — is
	// removed with the claim.
	ClaimRetain ClaimDeletionPolicy = "Retain"
	// ClaimDelete deprovisions the resource, destroying its data.
	ClaimDelete ClaimDeletionPolicy = "Delete"
)

// Claim types, which are what decides who provisions the resource.
const (
	// ClaimTypePostgres is a database from a database-capable Connection.
	ClaimTypePostgres = "postgres"

	// ClaimTypeOIDCClient is an OAuth client at the platform's own identity
	// provider, so that a deployed application signs its users in with the
	// same accounts the dashboard uses. It is a claim type with no
	// Connection: the provider is the issuer the platform is already
	// configured with, and the operator registers the client with the
	// service credential it holds for it.
	ClaimTypeOIDCClient = "oidcClient"

	// ClaimTypeObjectStore is a bucket from an objectStore-capable
	// Connection: somewhere an application can put a file it did not build
	// into its image — user uploads, generated exports, anything it writes
	// and expects to read back. The bundled MinIO, or any S3-compatible
	// store somebody else runs.
	ClaimTypeObjectStore = "objectStore"
	// ClaimTypeVolume is a persistent volume mounted into one of the
	// project's processes, for the workload that writes where it was told
	// to write rather than where a cloud-native rewrite would put it. It is
	// the odd contract: every other one produces credentials, this one
	// produces a mount. It takes no Connection — the provider is the
	// cluster's StorageClass, which Kitchen requires of every cluster
	// anyway — and it shares the claim lifecycle (deletionPolicy, preview
	// teardown, dataClass) and none of the binding-Secret machinery.
	ClaimTypeVolume = "volume"
	// ClaimTypeInngest is an Inngest app: durable background work — retries,
	// sleeps, fan-out, concurrency limits and cron — run by Inngest, with
	// the application's worker holding an outbound connection to it. The
	// claim binds the keys a worker reaches Inngest with, read from the
	// Inngest Cloud account behind a backgroundJobs-capable Connection — or
	// minted for a server of the claim's own, run in this cluster, when the
	// Connection is the self-hosted provider.
	ClaimTypeInngest = "inngest"

	// ClaimTypeService is a binding to another project's offering: an
	// address, in this cluster, for something a second team runs and this
	// project calls. It is the one claim type whose provider is another
	// Project — the platform provisions nothing at all, it resolves an
	// offering, checks the grant and writes the address down — which is why
	// it takes no Connection.
	ClaimTypeService = "service"

	// ClaimTypeRedis is a Redis-speaking cache or queue from a
	// cache-capable Connection: the Valkey this cluster runs one of per
	// claim, or a server somebody else runs. What it is *for* — a cache
	// that may evict, or a queue that must not — is the claim's own
	// requirement and the one that decides how it is configured.
	ClaimTypeRedis = "redis"
)

// ClaimType is what the platform knows about one kind of claim before any
// provisioner is involved: what a Connection has to be able to do for it,
// what to call the thing it provisions, and whether deleting it can destroy
// data.
//
// It is a table rather than a set of switch statements because the same
// three facts are needed in four places — the CRD's admission rules, the
// claim reconciler, the REST API and the dashboard — and a type that is
// registered once cannot be half-added. The CRD's `type` enum and its two
// CEL rules are markers, which cannot read a Go value, so a test holds them
// to this table instead (see resourceclaim_types_test.go).
type ClaimType struct {
	// Name is the value of spec.type.
	Name string

	// Capability is what a Connection must be able to do to provision this
	// type, and the reconciler matches Connections on it — never on a
	// provider name. Empty for a type the platform provisions itself, which
	// is exactly the set of types that take no connectionRef.
	Capability Capability

	// Resource is the noun for what the claim provisions — "database",
	// "OAuth client" — in every sentence the platform writes about it.
	Resource string

	// HoldsData says whether the provisioned resource holds data that
	// spec.deletionPolicy exists to protect. A type that does not — an OAuth
	// client holds permission to sign people in, not data — is always
	// deprovisioned with its claim, and refuses a deletionPolicy.
	HoldsData bool

	// HoldsDataProviders is the set of providers through which the type
	// holds data even though the type itself does not. It exists because
	// one type can be two different things: an `inngest` claim through
	// Inngest Cloud is an app record and a pair of keys at somebody else's
	// account, and the same claim through inngestSelfHosted is a server, a
	// CloudNativePG Cluster, a Valkey and the queued work on them. The
	// policy is a field of the claim rather than of the connection, so the
	// question is asked of the pair — see HoldsDataVia.
	//
	// Empty for every type whose answer is the same through every provider,
	// which is every other row.
	HoldsDataProviders []string

	// StageOwned says a promotion stage gets a resource of its own from a
	// claim of this type rather than production's. It is false for the two
	// types with nothing to separate: an OAuth client holds no data, and a
	// service binding is already resolved per class of environment.
	StageOwned bool
}

// TakesConnection reports whether a claim of this type names a Connection.
func (t ClaimType) TakesConnection() bool { return t.Capability != "" }

// HoldsDataVia is whether a claim of this type, through this provider, holds
// data that spec.deletionPolicy exists to protect — and so whether it takes
// the field at all. The provider is the Connection's; it is empty for a type
// the platform provisions itself, whose answer is the type's own.
func (t ClaimType) HoldsDataVia(provider string) bool {
	if t.HoldsData {
		return true
	}
	for _, name := range t.HoldsDataProviders {
		if name == provider {
			return true
		}
	}
	return false
}

// ClaimTypes is every kind of claim the platform admits. A new type is a row
// here, a contract package beside internal/provider/database, and a
// registration in the reconciler and the API; the tests on each of those
// refuse a row without its registration and a registration without its row.
var ClaimTypes = []ClaimType{
	{Name: ClaimTypePostgres, Capability: CapabilityDatabase, Resource: "database", HoldsData: true, StageOwned: true},
	{Name: ClaimTypeOIDCClient, Resource: "OAuth client"},
	{Name: ClaimTypeObjectStore, Capability: CapabilityObjectStore, Resource: "bucket", HoldsData: true, StageOwned: true},
	{Name: ClaimTypeVolume, Resource: "volume", HoldsData: true, StageOwned: true},
	// An Inngest app holds nothing at a provider the platform is merely
	// borrowing: at Inngest Cloud the event history and the function runs
	// live under the account's own retention, the keys are the account's,
	// and a preview's branch environment is archived rather than deleted.
	// Deleting the claim there takes back exactly what the platform put into
	// the world, which is nothing, so deletionPolicy has nothing to choose
	// between and is refused.
	//
	// Self-hosted it is the opposite claim under one name: the server is a
	// workload this platform created, and behind it are a CloudNativePG
	// Cluster, a Valkey and every function run and queued event on them —
	// the same resources a postgres and a redis claim provision, through the
	// same providers. So the policy applies there for the same reason it
	// applies to those, and defaults to Retain like them: destroying data
	// has to be asked for, never implied. What each policy does is said
	// where the claim is deleted, and in docs/api/claims.md.
	{
		Name: ClaimTypeInngest, Capability: CapabilityBackgroundJobs, Resource: "Inngest app",
		HoldsDataProviders: []string{ProviderInngestSelfHosted},
		StageOwned:         true,
	},
	{Name: ClaimTypeRedis, Capability: CapabilityCache, Resource: "cache", HoldsData: true, StageOwned: true},
	// A service binding holds no data of its own: what it provisions is an
	// address, and the data behind it is the *provider's*, kept by the
	// provider's own claims under the provider's own policies. So deleting
	// the binding takes back exactly what the platform put into the world —
	// a Secret and, once #497 lands, a policy edge — and deletionPolicy has
	// nothing to choose between and is refused.
	{Name: ClaimTypeService, Resource: "service binding"},
}

// LookupClaimType finds a claim type by the value of spec.type.
func LookupClaimType(name string) (ClaimType, bool) {
	for _, t := range ClaimTypes {
		if t.Name == name {
			return t, true
		}
	}
	return ClaimType{}, false
}

// ClaimTypeNames is every admitted spec.type, in table order — what the
// CRD's enum has to be, and what a refusal lists.
func ClaimTypeNames() []string {
	names := make([]string, 0, len(ClaimTypes))
	for _, t := range ClaimTypes {
		names = append(names, t.Name)
	}
	return names
}

// ClaimTypesWithoutConnection is the set of types the platform provisions
// itself — the set the CRD's connectionRef rules are written against.
func ClaimTypesWithoutConnection() []string {
	names := make([]string, 0, len(ClaimTypes))
	for _, t := range ClaimTypes {
		if !t.TakesConnection() {
			names = append(names, t.Name)
		}
	}
	return names
}

// Type is the claim's ClaimType, and false for a type the table does not
// know — which the CRD's enum refuses at admission, so it is reachable only
// by an object written before the type was removed.
func (c *ResourceClaim) Type() (ClaimType, bool) {
	return LookupClaimType(c.Spec.Type)
}

// ResourceClaimSpec is a Project's request for a provisioned resource — a
// Postgres database from a capable Connection, or an OAuth client from the
// platform's own identity provider.
//
// The two rules below are written against the set of types that take no
// Connection — ClaimTypesWithoutConnection — rather than against a named
// exception, and the refusal names the type it refused. The set in the
// markers is held to the table by a test, since a marker cannot read one.
// +kubebuilder:validation:XValidation:rule="self.type in ['oidcClient', 'volume', 'service'] || has(self.connectionRef)",message="connectionRef is required: it names the Connection that provisions the resource. Only a claim the platform provisions itself goes without one.",messageExpression="'connectionRef is required: it names the Connection that provisions a ' + self.type + ' claim. Only a claim of a type the platform provisions itself (oidcClient, volume, service) goes without one.'"
// +kubebuilder:validation:XValidation:rule="!(self.type in ['oidcClient', 'volume', 'service']) || !has(self.connectionRef)",message="this claim type takes no connectionRef: the platform provisions it itself, and a Connection here would name a provider nothing would ask.",messageExpression="'a ' + self.type + ' claim takes no connectionRef: the platform provisions it itself, and a Connection here would name a provider nothing would ask.'"
// +kubebuilder:validation:XValidation:rule="!has(self.backup) || self.type == 'postgres'",message="spec.backup belongs to a claim whose resource this platform runs and can configure backups for, which is postgres alone. A resource somebody else runs is backed up by whoever runs it.",messageExpression="'spec.backup belongs to a postgres claim: a ' + self.type + ' claim names a resource this platform does not run its own backups of, so a policy here would be a promise nothing keeps.'"
type ResourceClaimSpec struct {
	ProjectRef LocalObjectReference `json:"projectRef"`

	// Connection with a capability matching Type (e.g. database). Required
	// for every type that takes one, and refused on the types the platform
	// provisions itself — see ClaimTypes.
	// +optional
	ConnectionRef *LocalObjectReference `json:"connectionRef,omitempty"`

	// Kind of resource requested. It is immutable: the type decides who
	// provisions the resource and what the binding Secret holds, so changing
	// it on a bound claim would leave a database behind while the
	// application's environment quietly started reading OAuth credentials
	// out of the same keys. Ask for the other one and delete this.
	// +kubebuilder:validation:Enum=postgres;oidcClient;objectStore;volume;inngest;redis;service
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="type is immutable: delete the claim and ask for the other kind"
	Type string `json:"type"`

	// DeletionPolicy is what deleting the claim does to the provisioned
	// resource. Retain is the default because a claim can own a production
	// database: destroying data has to be opted into, never implied by
	// removing the platform object in front of it. Preview branches and the
	// binding Secrets are cleaned up under either policy.
	//
	// It says nothing about an oidcClient claim, whose client is always
	// deregistered: the policy exists to protect data from a deletion nobody
	// meant, and an OAuth client holds none — what it holds is permission to
	// sign people in, which is the thing that must not outlive the claim.
	// Nor about an inngest claim through Inngest Cloud, where the app record
	// and the keys are the account's and the platform destroys nothing. It
	// does say something about the same claim through inngestSelfHosted,
	// where the server this platform runs keeps its state on a
	// CloudNativePG Cluster and a Valkey of its own: Retain stops the server
	// and keeps both, Delete destroys them and every run and queued event on
	// them. See ClaimType.HoldsDataVia.
	// +kubebuilder:default=Retain
	// +optional
	DeletionPolicy ClaimDeletionPolicy `json:"deletionPolicy,omitempty"`

	// Provider-specific configuration, validated by the plugin.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Config *runtime.RawExtension `json:"config,omitempty"`

	// DataClass is the sensitivity classification of the data this claim's
	// resource holds. It may not exceed the project's own class — children
	// narrow a classification, never widen it — which the API enforces when
	// the claim is created. Absent means unclassified, surfaced as such and
	// never defaulted.
	// +optional
	DataClass DataClass `json:"dataClass,omitempty"`

	// Recoveries are the point-in-time recoveries asked for on this claim:
	// each one a *sibling* database holding the claim's data as it was at a
	// moment, created by the reconciler and listed on the status.
	//
	// Nothing is rewound and nothing is replaced by asking — which is the
	// whole design. Neither provider can rewind a database in place, and none
	// needs to: recovering to a sibling leaves the original untouched while
	// somebody looks at the copy, which is the only way to find out whether
	// the timestamp was the right one. Making the copy the claim's binding is
	// PromotedRecovery, a second and deliberate act.
	//
	// Removing an entry discards that recovery and its data at the provider.
	// +optional
	Recoveries []ClaimRecoveryRequest `json:"recoveries,omitempty"`

	// Backup is the claim's backup policy: whether its resource is backed up
	// to an object store, on what schedule, kept for how long, and where.
	// Absent inherits the whole of it from the claim's Connection and,
	// failing that, from the platform's own backup destination.
	//
	// It belongs to the types whose resource this platform runs itself and
	// can therefore configure — postgres, today, through CloudNativePG. A
	// claim of another type is refused it rather than carrying a policy
	// nothing would act on.
	// +optional
	Backup *ClaimBackupSpec `json:"backup,omitempty"`

	// PromotedRecovery names the recovery, out of Recoveries, whose database
	// the claim binds to. Empty — the normal state — binds the instance's own
	// database.
	//
	// It is durable desired state rather than a one-shot command: the claim
	// binds to what this names for as long as it names it, so a reconcile
	// that runs again does not undo the cutover. The database it displaces is
	// **retained**, never destroyed, under the same reasoning that makes
	// deletionPolicy Retain the default — you do not want to discover the
	// recovery was wrong after the original is gone.
	// +optional
	PromotedRecovery string `json:"promotedRecovery,omitempty"`

	// SharedWithStages names the stage Environments that read production's
	// resource. A stage that is not named gets one of its own, empty, which
	// is the default because a stage is where a migration or a test run is
	// tried before production sees it.
	//
	// The operator adds to this list in two cases, both so that an
	// environment keeps the data it already reads: a stage that existed
	// before stages had resources of their own, and a production environment
	// a change of pipeline has just made a stage.
	// +optional
	// +listType=set
	SharedWithStages []string `json:"sharedWithStages,omitempty"`

	// DiscardStages names the stages whose own resource is to be destroyed.
	// It is a request the operator carries out and then removes from the
	// list, and it is ignored for a stage that is reading the resource: that
	// stage is set to share production's first.
	// +optional
	// +listType=set
	DiscardStages []string `json:"discardStages,omitempty"`
}

// ClaimRecoveryRequest asks for one point-in-time recovery of the claim's
// resource: a sibling database holding its data as of At, under a name the
// claim's status and the binding Secret are keyed by.
type ClaimRecoveryRequest struct {
	// Name identifies the recovery within the claim, and names its binding
	// Secret. It is a DNS label because it ends up in object names on both
	// sides of the platform.
	// +kubebuilder:validation:MaxLength=40
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Name string `json:"name"`

	// At is the moment to recover to. It has to be inside the window the
	// provider reports on the status; a moment outside it is refused by the
	// API, and by the provider if it ever got that far.
	At metav1.Time `json:"at"`
}

// claimConfig is the contract-agnostic slice of spec.config the platform
// itself reads. Everything else in there belongs to one contract, which
// reads its own slice through DecodeConfig — this struct names no contract,
// so that adding one is a new package rather than a new field here.
type claimConfig struct {
	// PreviewMode is the claim's own choice of what its previews bind to,
	// against what the provider declares it can give them: the provider's
	// declared mode, "shared" — the production resource itself, which is
	// why it has to be asked for by name — or "none". Empty takes the
	// provider's declaration, unless that is shared and the type holds
	// data, in which case previews get nothing and the status says why.
	PreviewMode string `json:"previewMode,omitempty"`

	// PreviewBranching is what the choice used to be called, before a
	// provider declared what a branch even was: true asked for a resource
	// of the preview's own, and absent quietly gave previews production.
	// It is still read, as the provider's own mode, so a claim written
	// under the old name keeps its branches.
	PreviewBranching bool `json:"previewBranching,omitempty"`
}

// DecodeConfig reads spec.config into v, and reports whether there was a
// readable config to decode. A claim with no config, or one the platform
// cannot read, leaves v as it was and answers false: the API validates a
// config before it is written, and a claim that reached the cluster another
// way is better provisioned plainly than not at all.
//
// It is the one door to spec.config. A contract reads its own slice through
// it — the postgres block, the oidcClient block — and the platform reads
// claimConfig, and neither has to know what else is in there.
func (c *ResourceClaim) DecodeConfig(v any) bool {
	if c.Spec.Config == nil || len(c.Spec.Config.Raw) == 0 {
		return false
	}
	return json.Unmarshal(c.Spec.Config.Raw, v) == nil
}

// PostgresConfig is the `postgres` slice of a postgres claim's spec.config:
// what the application needs of the database beyond its existence.
//
// It exists because "Postgres" is not one thing. An application that needs
// PostGIS, pgvector or a time-series extension has otherwise no way to ask
// for one: the claim binds, the URL arrives, and the application dies on a
// CREATE EXTENSION in its first migration — which is the wrong end of the
// process to find out at. Naming it here means the provisioner resolves it to
// an image before it creates anything, and a claim it cannot satisfy fails as
// a claim, with a message saying what could not be supplied.
//
// Everything in here is applied when the database is *created*. A major
// version is not something to change under a live Postgres and a volume is
// not something to shrink, so editing this on a bound claim does not re-image
// or re-cut anything: asking for a different database means asking for a
// different database.
type PostgresConfig struct {
	// Version is the Postgres major, as a number: "17". Empty takes the
	// platform's default, which is what most claims want.
	// +optional
	Version string `json:"version,omitempty"`

	// Extensions the application needs — "postgis", "vector", "pg_trgm".
	// They are created in the database when it is bootstrapped, as superuser,
	// so the application never needs the right to CREATE EXTENSION itself;
	// and an extension no image the platform can run supplies is a refusal
	// rather than a database that does not have it.
	// +optional
	Extensions []string `json:"extensions,omitempty"`

	// Storage is the volume behind the database.
	// +optional
	Storage PostgresStorage `json:"storage,omitempty"`
}

// PostgresStorage is the volume a self-hosted database is cut from. It means
// nothing to a provider that has no volumes — Neon bills by usage and is not
// asked.
type PostgresStorage struct {
	// Size is a Kubernetes quantity: "10Gi". Empty takes the platform's
	// default.
	// +optional
	Size string `json:"size,omitempty"`

	// StorageClass the volume comes from. Empty takes the cluster's default
	// StorageClass, which Kitchen requires of every cluster anyway.
	// +optional
	StorageClass string `json:"storageClass,omitempty"`
}

// ObjectStoreConfig is the `objectStore` slice of an objectStore claim's
// spec.config: what the application needs of its bucket beyond its
// existence.
//
// Every field is applied when the bucket is *created*, and a provider that
// cannot honour one refuses the claim before it creates anything — the
// refusal names what could not be supplied, which is the whole point of
// asking here rather than finding out from an application that assumed its
// uploads were versioned.
type ObjectStoreConfig struct {
	// Versioning keeps every version of an object rather than the latest
	// alone, so an overwrite or a delete can be undone at the store.
	// +optional
	Versioning bool `json:"versioning,omitempty"`

	// PublicRead lets anyone read the bucket's objects without a credential
	// — a bucket that serves images straight to browsers. Only a store that
	// is actually on the internet can honour it; the bundled one is reached
	// inside the cluster alone and refuses it, saying so.
	// +optional
	PublicRead bool `json:"publicRead,omitempty"`

	// Size is how much the bucket may hold, as a Kubernetes quantity:
	// "50Gi". It is a hint the provider turns into a quota where it can set
	// one, and refuses where it cannot; empty asks for no limit.
	// +optional
	Size string `json:"size,omitempty"`
}

// RedisConfig is the `redis` slice of a redis claim's spec.config: what the
// instance has to be, beyond its existence.
//
// `usage` is the field this contract exists for. A cache and a queue are
// opposite configurations of the same server — one evicts the least recently
// used key when it fills up, the other refuses the write — and a queue
// served by an evicting instance drops jobs under memory pressure and
// reports nothing. Naming it here means the provisioner applies it when the
// instance is created, and a provider that cannot honour it refuses the
// claim rather than binding something that will lose work.
//
// Everything here is applied when the instance is *created*. Changing the
// usage of a live instance would mean reconfiguring a server somebody's
// application is already reading, so asking for a different instance means
// asking for a different instance.
type RedisConfig struct {
	// Usage is what the application intends to do with it: `cache` for what
	// it can recompute, `queue` for work it cannot. Empty takes the
	// provisioner's default, which is `cache` — the safe one, because a
	// cache that turns out to be a queue loses work where a queue that
	// turns out to be a cache only costs a volume.
	// +kubebuilder:validation:Enum=cache;queue
	// +optional
	Usage string `json:"usage,omitempty"`

	// MaxMemory is a Kubernetes quantity ("512Mi") the instance may not
	// grow past. Empty takes the platform's default.
	// +optional
	MaxMemory string `json:"maxMemory,omitempty"`

	// Version is the Valkey major, as a number: "8". Empty takes the
	// platform's default. A version no image the platform can run supplies
	// is a refusal rather than an instance that is not it.
	// +optional
	Version string `json:"version,omitempty"`
}

// OIDCClientConfig is the oidcClient slice of spec.config: what the operator
// registers the client with, and what it keeps its redirect list made of.
type OIDCClientConfig struct {
	// CallbackPaths are appended to every URL the project's Environments are
	// reachable at to build the client's redirect list. They are paths and
	// not URLs because that is the whole point of the type: the operator owns
	// the URLs, and a preview that does not exist yet cannot be written down.
	// +optional
	CallbackPaths []string `json:"callbackPaths,omitempty"`

	// RedirectURIs are registered verbatim alongside the generated ones, for
	// the addresses the platform does not own — a developer's
	// http://localhost:3000/auth/callback being the whole of why this exists.
	// +optional
	RedirectURIs []string `json:"redirectURIs,omitempty"`

	// Scopes the client may ask for.
	// +optional
	Scopes []string `json:"scopes,omitempty"`
}

// DefaultOIDCCallbackPaths is where an application is assumed to receive the
// authorization code when the claim does not say.
//
// Two of them, because there is no one answer and the cost of a redirect URI
// nothing serves is nothing: every generated URI is on the application's own
// origin, so the worst an unused one can do is land a code the application
// never asked for on a page it does not have. The first is the plain
// convention; the second is what Auth.js builds for a provider called
// kitchen, which is the framework most likely to be on the other end.
// Naming callbackPaths replaces both.
var DefaultOIDCCallbackPaths = []string{"/auth/callback", "/api/auth/callback/kitchen"}

// DefaultOIDCScopes is what a client is registered for when the claim does
// not say. offline_access is included because an application that cannot
// refresh a token signs its users out every hour.
var DefaultOIDCScopes = []string{"openid", "profile", "email", "offline_access"}

// VolumeConfig is the `volume` slice of a volume claim's spec.config: which
// process mounts the volume, where, and what the volume has to be.
//
// The process is the one thing a volume claim cannot go without. Every pod an
// Environment materializes — the web process, its workers, its scheduled runs
// — carries the environment label, and a ReadWriteOnce volume can be attached
// to one of them at a time; two mounting it is a Multi-Attach failure that
// looks like a rollout that never finishes. So the claim names one process,
// and only that process gets the mount. The web process is named "web" —
// the one name ProcessSpec refuses, for exactly this reason.
//
// Everything in here is applied when the volume is *created*, like a
// database's storage: a volume is not something to shrink, and a mount path
// that moves under a running process is a process that has lost its data.
type VolumeConfig struct {
	// Process is the project's process that mounts the volume: "web" for
	// the web process (Project.spec.runtime), or the name of one of
	// Project.spec.processes. Required; a claim naming none, or naming a
	// process the project does not have, is refused.
	Process string `json:"process"`

	// Source is where the volume comes from: "provision", which cuts a new
	// PersistentVolumeClaim from a StorageClass, or "bind", which mounts a
	// volume that already exists and provisions nothing. Empty is
	// provision, which is what every claim written before binding existed
	// meant.
	//
	// It is declared rather than inferred from which fields are set,
	// because the difference between the two is whether the platform is
	// about to cut a disk or reach for data that was there before the
	// cluster was, and that is not a thing to work out from the shape of a
	// request. Each source is refused the other's fields.
	// +kubebuilder:validation:Enum=provision;bind
	// +optional
	Source VolumeSource `json:"source,omitempty"`

	// Size is a Kubernetes quantity: "10Gi". Required on a provisioned
	// volume — one has no sensible default size, and one that was defaulted
	// is the one that fills up first — and refused on a bound one, which
	// has the capacity it was made with.
	// +optional
	Size string `json:"size,omitempty"`

	// StorageClass the volume is cut from. Empty takes the cluster's
	// default StorageClass, which Kitchen requires of every cluster anyway.
	// Refused on a bound volume: a class is what a volume is cut from, and
	// a bound one was cut before the claim existed.
	// +optional
	StorageClass string `json:"storageClass,omitempty"`

	// MountPath is the absolute path inside the process's container the
	// volume appears at: "/data".
	MountPath string `json:"mountPath"`

	// Bind is the volume a bound claim mounts. Required when Source is
	// bind, refused otherwise.
	// +optional
	Bind *VolumeBinding `json:"bind,omitempty"`
}

// VolumeSource is where a volume claim's volume comes from. The values are
// the ones internal/provider/volume declares; a test holds the two together,
// since a kubebuilder marker cannot read a Go constant.
// +kubebuilder:validation:Enum=provision;bind
type VolumeSource string

const (
	// VolumeProvision cuts a new volume from a StorageClass.
	VolumeProvision VolumeSource = "provision"
	// VolumeBind mounts a volume that already exists.
	VolumeBind VolumeSource = "bind"
)

// VolumeBinding is which volume a bound claim mounts, and how.
//
// **The platform never takes the volume over.** It creates a
// PersistentVolumeClaim of its own in the application namespace and binds
// the named volume to it; deleting the claim deletes that
// PersistentVolumeClaim and nothing else. A deletionPolicy of Delete is
// refused outright on a bound claim — see ClaimDeletionPolicy — because the
// data was there before the platform was and destroying it is not the
// platform's to offer.
//
// **Two projects, one volume.** Any number of claims may mount one volume
// read-only; exactly one may write it. That is not a storage limit — two
// PersistentVolumes can point at one export, and Kubernetes would let both
// be written — it is the platform's own answer to what "Kitchen owns what
// it deploys" means when two owners share a mount: one project's deploy
// must not be able to break another's, and two writers on one filesystem is
// exactly that. The reconciler compares what the volumes point at rather
// than their names, and refuses the second writer by naming the first
// claim and its project.
type VolumeBinding struct {
	// PersistentVolume names a cluster PersistentVolume to bind — the
	// object an operator writes for an NFS export, an SMB share or a CSI
	// volume that existed before the cluster did. Exactly one of this and
	// PersistentVolumeClaim is set.
	// +optional
	PersistentVolume string `json:"persistentVolume,omitempty"`

	// PersistentVolumeClaim names an existing PersistentVolumeClaim in the
	// project's own application namespace.
	//
	// That namespace and no other: a PersistentVolumeClaim is namespaced
	// and a pod may only mount one of its own, so a claim naming somebody
	// else's would name a volume this project's pods cannot reach. A volume
	// that lives elsewhere is bound by naming the PersistentVolume behind
	// it, which is cluster-scoped and is what an export is anyway.
	// +optional
	PersistentVolumeClaim string `json:"persistentVolumeClaim,omitempty"`

	// AccessMode is how this project mounts the volume: ReadOnlyMany to
	// read it, ReadWriteOnce to write it as the only pod that has it, or
	// ReadWriteMany to write it alongside others.
	//
	// It is declared rather than read off the volume because what the
	// volume can do and what this project may do with it are different
	// questions, and only the second decides whether another project may
	// write the same volume. A mode the volume itself does not offer is
	// refused, naming the modes it does.
	// +kubebuilder:validation:Enum=ReadOnlyMany;ReadWriteOnce;ReadWriteMany
	AccessMode string `json:"accessMode"`
}

// Bound reports whether the claim mounts a volume that already exists.
func (c VolumeConfig) Bound() bool { return c.Source == VolumeBind }

// WebProcessName is what a volume claim calls the web process — the one
// process a Project has that is not in spec.processes, and the one name
// ProcessSpec refuses, so that the two can never collide.
const WebProcessName = "web"

// Volume is what the claim asks of its volume, empty for a claim of another
// type or one that reached the cluster without a readable config — the API
// validates a config before it is written, and the reconciler refuses an
// empty one rather than guessing at a mount path.
func (c *ResourceClaim) Volume() VolumeConfig {
	if c.Spec.Type != ClaimTypeVolume {
		return VolumeConfig{}
	}
	var cfg struct {
		Volume *VolumeConfig `json:"volume,omitempty"`
	}
	if !c.DecodeConfig(&cfg) || cfg.Volume == nil {
		return VolumeConfig{}
	}
	return *cfg.Volume
}

// OIDCClient is the claim's OAuth client configuration with the defaults
// filled in. Config the platform cannot read gets the defaults whole — a
// malformed config is refused by the API before it is written, and a claim
// that reached the cluster another way is better registered conventionally
// than not at all.
func (c *ResourceClaim) OIDCClient() OIDCClientConfig {
	cfg := OIDCClientConfig{}
	if !c.DecodeConfig(&cfg) {
		cfg = OIDCClientConfig{}
	}
	if len(cfg.CallbackPaths) == 0 {
		cfg.CallbackPaths = DefaultOIDCCallbackPaths
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = DefaultOIDCScopes
	}
	return cfg
}

// InngestConfig is the `inngest` slice of an inngest claim's spec.config:
// which app the worker connects as, which Inngest environment production
// binds to, and how the worker reaches Inngest.
//
// Everything Inngest needs to know about the functions themselves is in the
// application: a connect worker syncs its functions when it connects, and
// the app comes into existence at Inngest the first time one does. So this
// block names things rather than creating them, and the platform's part is
// the keys — read from the account the Connection holds, for the named
// environment and, per preview, for a branch environment of the preview's
// own.
//
// What a branch environment does not isolate. Against Inngest Cloud the
// signing key and the event key are the whole account's — Inngest mints no
// per-environment credential and there is no endpoint that would scope one —
// and INNGEST_ENV is what selects an environment. So an application that
// overwrites INNGEST_ENV addresses whatever branch environment it names,
// including one belonging to another project claiming through the same
// Connection. The tenancy boundary is the Inngest account, not the project.
// Two isolations follow, and both are the operator's: a Connection per
// project, each holding an API key for an account of its own; or the
// inngestSelfHosted provider, where each preview gets an Inngest server of
// its own, with keys of its own, and there is no shared credential to point
// anywhere. docs/api/claims.md says it at length.
type InngestConfig struct {
	// App is the Inngest app ID the application's client is created with
	// (`new Inngest({ id })`). It is what the claim's status reports on —
	// whether that app has connected yet — and it is not something the
	// platform can set on the application's behalf. Empty takes the claim's
	// own name.
	// +optional
	App string `json:"app,omitempty"`

	// Environment is the Inngest environment production binds to: an
	// account's `production`, or a custom environment created in the
	// Inngest dashboard. Preview environments never bind to it — they get
	// a branch environment each. Empty means production.
	//
	// Against Inngest Cloud a branch environment is not a tenancy boundary.
	// The keys beside INNGEST_ENV are the account's — Inngest mints none
	// scoped to one environment — so an application that overwrites the
	// variable addresses any branch environment of the same account,
	// including another project's. Isolate with a Connection per project,
	// each holding a key for an account of its own, or claim through the
	// inngestSelfHosted provider, where every preview gets a server and keys
	// of its own.
	// +optional
	Environment string `json:"environment,omitempty"`

	// Mode is how the worker reaches Inngest. `connect` has the worker hold
	// an outbound WebSocket to Inngest's gateway, which is what makes a
	// protected preview work and what stops the project idling — every pod
	// holding one never crosses the interceptor, so nothing can tell when it
	// is idle. `serve`, where Inngest calls the application over HTTP, is
	// refused against Inngest Cloud: the call comes from the internet, meets
	// the preview gate and gets a login page. It is allowed against a
	// self-hosted server, which is in this cluster and calls the
	// environment's own URL — the call crosses the interceptor, which is the
	// interceptor doing exactly what it exists for, so a serve binding holds
	// no pods up and the project keeps its scale to zero. Empty means
	// connect.
	// +optional
	Mode string `json:"mode,omitempty"`

	// ServePath is where the application's Inngest handler is mounted, for
	// a claim in serve mode: `/api/inngest` unless the application put it
	// somewhere else. The platform composes the URL the server calls out of
	// the environment's own URL and this path — the environment half is not
	// something anybody can write down, since a preview's hostname carries a
	// pull request number nothing in the repository has heard of. It is
	// ignored in connect mode, where nothing calls in.
	// +optional
	ServePath string `json:"servePath,omitempty"`
}

// InngestDefaultServePath is where every SDK mounts its serve handler unless
// the application says otherwise.
const InngestDefaultServePath = "/api/inngest"

// InngestModeConnect is the mode every provider serves: the worker dials out
// and holds the connection.
const InngestModeConnect = "connect"

// InngestModeServe is the mode only a self-hosted server serves: Inngest
// calls the application over HTTP. It is refused against Inngest Cloud,
// whose call would come from the internet and meet the preview gate.
const InngestModeServe = "serve"

// InngestModes is every mode a claim may name, in the order a refusal lists
// them.
var InngestModes = []string{InngestModeConnect, InngestModeServe}

// InngestDefaultEnvironment is the Inngest environment production binds to
// when the claim names none.
const InngestDefaultEnvironment = "production"

// Inngest is the claim's Inngest configuration with the defaults filled in:
// the claim's own name for the app, production for the environment, connect
// for the mode. Config the platform cannot read gets the defaults whole,
// for the same reason OIDCClient does.
func (c *ResourceClaim) Inngest() InngestConfig {
	var cfg struct {
		Inngest *InngestConfig `json:"inngest,omitempty"`
	}
	out := InngestConfig{}
	if c.DecodeConfig(&cfg) && cfg.Inngest != nil {
		out = *cfg.Inngest
	}
	if out.App == "" {
		out.App = c.Name
	}
	if out.Environment == "" {
		out.Environment = InngestDefaultEnvironment
	}
	if out.Mode == "" {
		out.Mode = InngestModeConnect
	}
	if out.ServePath == "" {
		out.ServePath = InngestDefaultServePath
	}
	return out
}

// Connection is the Connection the claim provisions through, empty for a
// claim type that has none.
func (c *ResourceClaim) Connection() string {
	if c.Spec.ConnectionRef == nil {
		return ""
	}
	return c.Spec.ConnectionRef.Name
}

// PreviewChoice is what the claim asked its previews to bind to: a preview
// mode by name, or empty for the provider's own declaration. Config the
// platform cannot read counts as asking for nothing in particular — the
// API validates a config before it is written.
//
// The old previewBranching flag reads as no choice at all, deliberately: it
// asked for the preview's own resource, and that is what the provider's
// declaration now gives by default.
func (c *ResourceClaim) PreviewChoice() string {
	var cfg claimConfig
	if !c.DecodeConfig(&cfg) {
		return ""
	}
	return cfg.PreviewMode
}

// Postgres is what the claim asks of its database, empty for a claim of
// another type or one that asked for nothing in particular. Config the
// platform cannot read counts as asking for nothing — the API validates it
// before it is written, and a claim that reached the cluster another way is
// better provisioned plainly than not at all.
func (c *ResourceClaim) Postgres() PostgresConfig {
	if c.Spec.Type != ClaimTypePostgres {
		return PostgresConfig{}
	}
	var cfg struct {
		Postgres *PostgresConfig `json:"postgres,omitempty"`
	}
	if !c.DecodeConfig(&cfg) || cfg.Postgres == nil {
		return PostgresConfig{}
	}
	return *cfg.Postgres
}

// ObjectStore is what the claim asks of its bucket, empty for a claim of
// another type or one that asked for nothing in particular — read through
// the same door as the postgres slice, for the same reasons.
func (c *ResourceClaim) ObjectStore() ObjectStoreConfig {
	if c.Spec.Type != ClaimTypeObjectStore {
		return ObjectStoreConfig{}
	}
	var cfg struct {
		ObjectStore *ObjectStoreConfig `json:"objectStore,omitempty"`
	}
	if !c.DecodeConfig(&cfg) || cfg.ObjectStore == nil {
		return ObjectStoreConfig{}
	}
	return *cfg.ObjectStore
}

// Redis is what the claim asks of its instance, empty for a claim of
// another type or one that asked for nothing in particular. Config the
// platform cannot read counts as asking for nothing — the API validates it
// before it is written.
func (c *ResourceClaim) Redis() RedisConfig {
	if c.Spec.Type != ClaimTypeRedis {
		return RedisConfig{}
	}
	var cfg struct {
		Redis *RedisConfig `json:"redis,omitempty"`
	}
	if !c.DecodeConfig(&cfg) || cfg.Redis == nil {
		return RedisConfig{}
	}
	return *cfg.Redis
}

// ServiceConfig is the `service` slice of a service claim's spec.config: the
// offering this project binds to, named by the project that offers it.
//
// Two strings and no address. What the offering resolves to is the
// *provider's* to decide — which of its workloads answers, and which of its
// environments — so a consumer that could name a host would be a consumer
// that had stopped depending on the offering and started depending on where
// it happened to be running.
type ServiceConfig struct {
	// Project is the project that makes the offering.
	// +kubebuilder:validation:MinLength=1
	Project string `json:"project"`

	// Offering is the name of one of that project's `spec.offers`.
	// +kubebuilder:validation:MinLength=1
	Offering string `json:"offering"`
}

// Service is the offering this claim binds to, empty for a claim of another
// type or one that reached the cluster without a readable config — the API
// validates a config before it is written, and the reconciler refuses an
// empty one rather than guessing at which project was meant.
func (c *ResourceClaim) Service() ServiceConfig {
	if c.Spec.Type != ClaimTypeService {
		return ServiceConfig{}
	}
	var cfg struct {
		Service *ServiceConfig `json:"service,omitempty"`
	}
	if !c.DecodeConfig(&cfg) || cfg.Service == nil {
		return ServiceConfig{}
	}
	return *cfg.Service
}

// ClaimServiceBinding is what one class of the consumer's environments
// reaches through this binding (#494): a preview of the consumer, a stage of
// it, or its production.
//
// One entry per class, always all three, whether the class resolved or not —
// which is what makes the status the answer to "what does my preview reach",
// rather than a list somebody has to notice the absence of a row in. A class
// that resolved carries the environment and the Secret; a class that did not
// carries the reason and nothing else.
type ClaimServiceBinding struct {
	// Consumer is the class of the consumer's environment this row is
	// about.
	// +kubebuilder:validation:Enum=production;stage;preview
	Consumer EnvironmentType `json:"consumer"`

	// Environment is which environment of the *providing* project this
	// class reaches, empty when the class reaches nothing.
	// +optional
	Environment string `json:"environment,omitempty"`

	// SecretName is the binding Secret this class's workloads read their
	// address out of, in the consumer's own application namespace. Empty
	// when the class reaches nothing.
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// Host is the address behind that Secret, repeated here because a
	// status that says only "there is a Secret" cannot answer what a
	// preview reaches without reading one.
	// +optional
	Host string `json:"host,omitempty"`

	// DataClass is the provider environment's rating as it stood when this
	// resolved. It is recorded rather than looked up again because it is
	// what the *consumer's* environment is compared against before it reads
	// the binding: an environment rated above what it is calling does not
	// read it, through the same comparison every other data-class refusal
	// makes.
	// +optional
	DataClass DataClass `json:"dataClass,omitempty"`

	// Reason is why this class reaches nothing, in the words that name what
	// would permit it. Empty on a class that resolved.
	// +optional
	Reason string `json:"reason,omitempty"`
}

// ClaimServiceStatus is what a service claim resolved, per class of consumer
// environment. Absent on every other type, and on a service claim an
// operator older than #494 bound — which reads as "every class reaches
// status.secretName", the behaviour that claim was bound under.
type ClaimServiceStatus struct {
	// Bindings is one row per class of consumer environment, in the
	// platform's own order.
	// +optional
	Bindings []ClaimServiceBinding `json:"bindings,omitempty"`

	// Grant is the providing project's answer to this claim: whether it may
	// bind at all (#495).
	//
	// Absent on a claim nobody has had to answer for and that bound nothing
	// on the strength of an open door either: a project binding its own
	// `request` offering, which asks nobody, and a claim written before this
	// operator. A claim on an **open** offering does carry one — recorded
	// with Open set the moment it binds, including a project's own — because
	// that record is what keeps it binding if the offering is closed later.
	// +optional
	Grant *ClaimServiceGrant `json:"grant,omitempty"`
}

// ServiceGrantState is where the providing project's answer to one claim has
// got to.
//
// It is three words rather than a bool because "not yet" and "no" are
// different things to the consumer, to the screen and to the reconciler: a
// requested binding is waiting for a person and provisions nothing, while a
// denied one is a decision somebody made and carries their words.
// +kubebuilder:validation:Enum=requested;approved;denied
type ServiceGrantState string

const (
	// ServiceGrantRequested is a request nobody has answered.
	ServiceGrantRequested ServiceGrantState = "requested"
	// ServiceGrantApproved is a request the providing project's admins
	// approved — or, with Open set, a binding that needed no approval
	// because the offering was open to every project when it bound.
	ServiceGrantApproved ServiceGrantState = "approved"
	// ServiceGrantDenied is a request refused, or an approval withdrawn.
	// The two are one state because they are one fact — this consumer is
	// not admitted — and Reason carries which of them it was in the
	// provider's own words.
	ServiceGrantDenied ServiceGrantState = "denied"
)

// ClaimServiceGrant is the providing project's answer to this claim: who
// asked, who decided, when, and why (#495).
//
// It lives on the *consumer's* claim rather than on the provider's project
// because the grant is per binding and not per project — approving checkout
// for `pricing-api` says nothing about approving it for anything else — and
// because approval is a transition of the claim, which is the object that is
// waiting for it. A claim deleted and written again is a new request, which
// is the correct reading of somebody asking twice.
type ClaimServiceGrant struct {
	// State is requested, approved or denied.
	State ServiceGrantState `json:"state"`

	// RequestedBy is the account whose claim asked, as the API knew them,
	// and RequestedAt is when they last asked — a denied request asked
	// again moves both.
	// +optional
	RequestedBy string `json:"requestedBy,omitempty"`
	// +optional
	RequestedAt metav1.Time `json:"requestedAt,omitempty"`

	// DecidedBy is the admin of the *providing* project who approved or
	// denied it, and DecidedAt is when. Both are empty on a request nobody
	// has answered, and on an approval Open explains instead.
	// +optional
	DecidedBy string `json:"decidedBy,omitempty"`
	// +optional
	DecidedAt *metav1.Time `json:"decidedAt,omitempty"`

	// Reason is the decision's own words, required of a denial because a
	// refusal the consumer cannot account for is a support ticket. Empty on
	// a request nobody has answered.
	// +optional
	Reason string `json:"reason,omitempty"`

	// Open records an approval nobody made: the offering was open to every
	// project on the platform when this claim bound, so no request was ever
	// put to anybody.
	//
	// It is written down rather than inferred because of what happens next.
	// An offering moved from `open` to `request` must not break the
	// bindings it already has — the projects reading it did nothing — so
	// this is the record that says the binding was admitted before the door
	// closed. Closing it freezes *new* consumers; the ones already through
	// are withdrawn one at a time, deliberately, by denying them.
	// +optional
	Open bool `json:"open,omitempty"`
}

// ServiceGrant is the providing project's answer to this claim, or nil where
// it has never needed one.
func (c *ResourceClaim) ServiceGrant() *ClaimServiceGrant {
	if c.Status.Service == nil {
		return nil
	}
	return c.Status.Service.Grant
}

// Admitted reports whether this grant lets the claim bind. A nil grant does
// not: a claim that has never been answered is not one that was approved.
func (g *ClaimServiceGrant) Admitted() bool {
	return g != nil && g.State == ServiceGrantApproved
}

// ServiceBinding is what an environment of class `consumer` reaches through
// this claim, and false when the claim has resolved nothing for that class.
func (c *ResourceClaim) ServiceBinding(consumer EnvironmentType) (ClaimServiceBinding, bool) {
	if c.Status.Service == nil {
		return ClaimServiceBinding{}, false
	}
	for _, binding := range c.Status.Service.Bindings {
		if binding.Consumer == consumer {
			return binding, binding.SecretName != ""
		}
	}
	return ClaimServiceBinding{}, false
}

// ClaimPhase is the coarse lifecycle summary of a ResourceClaim.
// +kubebuilder:validation:Enum=Pending;PendingApproval;Bound;Failed
type ClaimPhase string

const (
	ClaimPending ClaimPhase = "Pending"
	// ClaimPendingApproval is a binding waiting for the *providing*
	// project to approve it (#495). It is its own phase rather than a
	// reason on Pending because the two wait for different things: an
	// ordinary Pending resolves on a timer — an environment appears, a
	// provider finishes — while this one resolves only when a person acts,
	// and the screen that lists what is waiting for a person filters on
	// exactly this.
	ClaimPendingApproval ClaimPhase = "PendingApproval"
	ClaimBound           ClaimPhase = "Bound"
	ClaimFailed          ClaimPhase = "Failed"
)

// ClaimBranch records one provider-side resource the claim created for a
// preview Environment — a database branch, a preview's own bucket — and the
// Secret its binding was written into.
// ClaimBranch records one provider-side branch the claim created for a
// preview Environment — a database branch, an Inngest branch environment —
// and the Secret its binding was written into.
type ClaimBranch struct {
	// Environment is the preview Environment the branch belongs to.
	Environment string `json:"environment"`

	// ID is the provider-side branch identifier.
	ID string `json:"id"`

	// SecretName is the per-environment binding Secret in the project
	// namespace.
	SecretName string `json:"secretName"`

	// Provenance is the provider's declaration of what this branch's data
	// derives from — production for a branch of a production database,
	// however cheap the copy. Empty means the provider declared nothing.
	// It is per-branch because it is the branch, not the primary, that a
	// preview's workload reads, and the policy engine judges the preview on
	// exactly this value.
	// +kubebuilder:validation:Enum=production;masked;synthetic
	// +optional
	Provenance string `json:"provenance,omitempty"`

	// Idle says this branch is parked because the preview reading it is:
	// the provider has been asked to take it down to no compute, and will
	// be asked to bring it back when the preview wakes (#294).
	//
	// The data is untouched either way — idling a branch is not deleting
	// it, and a preview that wakes finds what it left. A provider whose
	// declaration says it cannot idle never sets this.
	// +optional
	Idle bool `json:"idle,omitempty"`
}

// Why a stage's own resource is not ready yet.
const (
	// ClaimStageProvisioning is a resource the provider is still creating.
	ClaimStageProvisioning = "Provisioning"
	// ClaimStageFailed is one the provider refused or could not create.
	ClaimStageFailed = "ProvisionFailed"
	// ClaimStageUnavailable is one that somebody has to create at the
	// provider first, so the stage runs without it until they have.
	ClaimStageUnavailable = "Unavailable"
)

// ClaimStage is what one stage Environment gets from the claim: the record of
// its own resource, and whether that is what it reads.
//
// The record outlives the reading. A stage set to share production's again,
// one that left the pipeline, and one whose Environment is gone all keep their
// resource here until somebody discards it by name.
type ClaimStage struct {
	// Environment is the stage Environment.
	Environment string `json:"environment"`

	// Shared says the stage reads production's resource at the moment:
	// because the claim names it in spec.sharedWithStages, or because its own
	// is still being created and it has not been moved over yet.
	// +optional
	Shared bool `json:"shared,omitempty"`

	// InstanceID and InstanceName are the provider's identifier and name for
	// the stage's own resource, as on the claim itself. Empty until there is
	// one.
	// +optional
	InstanceID string `json:"instanceID,omitempty"`
	// +optional
	InstanceName string `json:"instanceName,omitempty"`

	// SecretName is the stage's binding Secret in the project namespace.
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// VolumeClaimName is the stage's PersistentVolumeClaim, and
	// PersistentVolume the volume behind it once it is bound. Set on a
	// volume claim, which has no binding Secret.
	// +optional
	VolumeClaimName string `json:"volumeClaimName,omitempty"`
	// +optional
	PersistentVolume string `json:"persistentVolume,omitempty"`

	// Provenance is what the stage's own data derives from. It starts empty
	// and is never copied from production, so it is synthetic.
	// +kubebuilder:validation:Enum=production;masked;synthetic
	// +optional
	Provenance string `json:"provenance,omitempty"`

	// Residency is where the provider reported the stage's resource to be.
	// +optional
	Residency string `json:"residency,omitempty"`

	// Idle says the stage's own resource is parked: the stage is idle, or it
	// is not reading the resource.
	// +optional
	Idle bool `json:"idle,omitempty"`

	// Removed says the environment is no longer a stage of the project — it
	// was deleted, or became production — and its resource is still here
	// because nobody has discarded it.
	// +optional
	Removed bool `json:"removed,omitempty"`

	// Reason and Message say why the stage's own resource is not ready, in
	// the provider's words. Empty once it is.
	// +kubebuilder:validation:Enum=Provisioning;ProvisionFailed;Unavailable
	// +optional
	Reason string `json:"reason,omitempty"`
	// +optional
	Message string `json:"message,omitempty"`
}

// Exists reports whether the stage has a resource of its own, whether or not
// it is reading it.
func (s ClaimStage) Exists() bool {
	return s.InstanceID != "" || s.VolumeClaimName != ""
}

// SharesWithStage reports whether the claim asks for this stage to read
// production's resource.
func (c *ResourceClaim) SharesWithStage(environment string) bool {
	return slices.Contains(c.Spec.SharedWithStages, environment)
}

// Stage is the record of one stage's own resource, and nil when the claim has
// none for it.
func (c *ResourceClaim) Stage(environment string) *ClaimStage {
	for i := range c.Status.Stages {
		if c.Status.Stages[i].Environment == environment {
			return &c.Status.Stages[i]
		}
	}
	return nil
}

// StageReadsProduction reports whether this stage reads production's resource
// now. It is the one answer the workload, the policy engine and the API act
// on.
//
// A claim no reconcile has settled yet was bound by an operator that gave
// every stage production's, and answers what that operator did.
func (c *ResourceClaim) StageReadsProduction(environment string) bool {
	claimType, known := c.Type()
	if !known || !claimType.StageOwned || !c.Status.StagesSettled || c.SharesWithStage(environment) {
		return true
	}
	stage := c.Stage(environment)
	return stage != nil && stage.Shared
}

// ClaimObjectStoreStatus is where an objectStore claim's bucket is reached,
// as the two addresses the binding Secret carries.
//
// Both are in the binding already; they are repeated here because the binding
// is a Secret nothing reads back, and "which address do I presign against"
// is the question this claim type now makes somebody answer. Neither is a
// credential: an address published on the internet is not a secret, and
// having it grants nothing — the store admits nobody anonymously.
type ClaimObjectStoreStatus struct {
	// Endpoint is the store inside the cluster, which is what the
	// application's own reads and writes go to.
	// +optional
	Endpoint string `json:"endpoint,omitempty"`

	// PublicEndpoint is the store from outside the cluster, which is what a
	// URL handed to somebody else has to be presigned against. Empty for a
	// store the platform publishes nowhere, and for every store whose
	// Endpoint is already an address the internet resolves.
	// +optional
	PublicEndpoint string `json:"publicEndpoint,omitempty"`

	// InCluster is whether Endpoint is an address only this cluster
	// resolves, which is what tells those two emptinesses apart. An empty
	// PublicEndpoint on an in-cluster store means the platform is
	// publishing it nowhere and no URL presigned here can be opened from a
	// browser; on a store of somebody else's it means Endpoint was already
	// public and needs no second address. Saying "no publicEndpoint" alone
	// gives one of them the other's advice, which is the bug #601 was
	// filed from.
	// +optional
	InCluster bool `json:"inCluster,omitempty"`
}

// ClaimVolumeStatus is what a volume claim materialized: the
// PersistentVolumeClaim in the application namespace the named process
// mounts, and one more per preview Environment under preview mode fresh.
//
// It is a list of its own rather than a reuse of Branches, because a branch
// is a provider-side identifier with a binding Secret — required, and read
// by the environment reconciler as the preview's credentials — and a volume
// has neither: what a preview gets is a PersistentVolumeClaim with a name,
// mounted by the pod spec rather than read out of a Secret.
type ClaimVolumeStatus struct {
	// Process is the project's process that mounts the volume ("web" for
	// the web process), and MountPath where it appears in its container.
	// Both echo the claim's config, so a reader of the status does not have
	// to decode spec.config to know what the environment reconciler does.
	Process   string `json:"process"`
	MountPath string `json:"mountPath"`

	// Source is where the volume came from — provision or bind — echoed
	// from the claim so that every reader of the status knows which of the
	// two shapes below it is looking at without decoding spec.config.
	// +kubebuilder:validation:Enum=provision;bind
	// +optional
	Source VolumeSource `json:"source,omitempty"`

	// StorageClass is the class the volume was actually cut from: the one
	// the claim named, or the cluster's default at the time. A bound volume
	// reports the class it carries, where it carries one, and nothing where
	// it does not — a statically written PersistentVolume usually has none.
	// +optional
	StorageClass string `json:"storageClass,omitempty"`

	// AccessMode is how the volume is mounted: for a provisioned volume
	// what the StorageClass was detected to support, and for a bound one
	// what the claim declared. ReadWriteOnce caps the process at one
	// replica and forces a recreate on every deploy; ReadOnlyMany and
	// ReadWriteMany lift both. For a provisioned volume it is detected from
	// the class's provisioner and its annotations, never assumed;
	// AccessModeReason says what decided it either way.
	// +kubebuilder:validation:Enum=ReadOnlyMany;ReadWriteOnce;ReadWriteMany
	AccessMode string `json:"accessMode"`
	// +optional
	AccessModeReason string `json:"accessModeReason,omitempty"`

	// Bound is the volume a bound claim mounts, once the reconciler has
	// found it. Empty for a provisioned volume, and for a bound claim that
	// has not resolved yet — a claim naming a volume the cluster does not
	// have is Failed with the name it could not find.
	// +optional
	Bound *ClaimBoundVolume `json:"bound,omitempty"`

	// ClaimName is the production PersistentVolumeClaim, in the project's
	// application namespace.
	ClaimName string `json:"claimName"`

	// PersistentVolume is the PersistentVolume the production claim is
	// bound to, once it is. Under deletionPolicy Retain the reconciler
	// patches that volume's reclaim policy to Retain and labels it with the
	// claim, which is what lets it outlive the application namespace — and
	// what a later claim of the same name re-binds to.
	// +optional
	PersistentVolume string `json:"persistentVolume,omitempty"`

	// Previews are the per-preview PersistentVolumeClaims, one per live
	// preview Environment, each fresh and empty, torn down with the
	// preview.
	// +optional
	Previews []ClaimPreviewVolume `json:"previews,omitempty"`
}

// ClaimBoundVolume is the volume a bound claim mounts: what the claim
// named, the PersistentVolume it resolved to, and what that volume is —
// which is the thing two claims are compared on when one of them wants to
// write it.
type ClaimBoundVolume struct {
	// PersistentVolume is the volume itself, and Capacity what it holds —
	// reported rather than asked for, since the platform did not make it.
	PersistentVolume string `json:"persistentVolume"`
	// +optional
	Capacity string `json:"capacity,omitempty"`

	// Named is what the claim named to get here: the PersistentVolume's own
	// name, or the PersistentVolumeClaim whose volume it is.
	// +optional
	Named string `json:"named,omitempty"`

	// Identity is what the volume points at — "nfs://nas.lan/export/media",
	// "csi://driver/handle" — which is what tells two PersistentVolumes
	// serving one export apart from two serving different ones. Two claims
	// that would write the same identity are the refusal this exists for.
	// +optional
	Identity string `json:"identity,omitempty"`

	// Writable says this claim's process may change what is on the volume,
	// which follows from the declared access mode. At most one claim in the
	// cluster is writable for a given Identity.
	// +optional
	Writable bool `json:"writable,omitempty"`

	// SharedWith are the other claims mounting the same volume, as
	// "project/claim", every one of them a reader. It is on the status
	// because sharing a filesystem between projects is the kind of fact
	// that must not have to be discovered: whoever is looking at this claim
	// can see who else is holding the same data.
	// +optional
	SharedWith []string `json:"sharedWith,omitempty"`
}

// ClaimPreviewVolume is one preview Environment's own volume.
type ClaimPreviewVolume struct {
	// Environment is the preview Environment the volume belongs to.
	Environment string `json:"environment"`

	// ClaimName is the PersistentVolumeClaim in the application namespace.
	ClaimName string `json:"claimName"`

	// Provenance is what the volume's data derives from: synthetic, always,
	// because a preview's volume is created empty and never copied from
	// production.
	// +kubebuilder:validation:Enum=production;masked;synthetic
	// +optional
	Provenance string `json:"provenance,omitempty"`
}

// ClaimRecoveryStatus is what the claim can be recovered to, and what has
// been. The window is **observed**, never declared: it is read off the
// provider on every reconcile, because a retention somebody wrote down and a
// retention the provider honours are two different facts, and a date picker
// over the second one is the only one worth having.
type ClaimRecoveryStatus struct {
	// Available says whether this claim can be recovered at all: its
	// provider implements point-in-time recovery *and* reports a window with
	// something in it. False is a complete answer — Reason says which of the
	// two it is.
	Available bool `json:"available"`

	// Reason is why recovery is unavailable, or the sentence behind an
	// available one. It is the provider's own account rather than the
	// platform's guess: "cnpg cannot recover to a point in time until its
	// backup policy exists" reads differently from "this provider keeps no
	// history", and both are true of different claims.
	// +optional
	Reason string `json:"reason,omitempty"`

	// Window is how far back the provider can actually reach. Absent where
	// the provider cannot say — which is not the same as a window of zero
	// length, and is surfaced as the absence it is.
	// +optional
	Window *ClaimRecoveryWindow `json:"window,omitempty"`

	// Recoveries are the siblings this claim has recovered, newest request
	// last, each with the moment it holds and the Secret its binding was
	// written into.
	// +optional
	Recoveries []ClaimRecovery `json:"recoveries,omitempty"`

	// Retained are the databases a promote displaced and did not destroy.
	// Reaping one is a separate deliberate act — the platform never does it
	// on its own, because a promote is exactly the moment somebody might
	// have chosen the wrong timestamp.
	// +optional
	Retained []ClaimRetainedDatabase `json:"retained,omitempty"`
}

// ClaimRecoveryWindow is the span the provider can reconstruct data across,
// as it last answered.
type ClaimRecoveryWindow struct {
	// Earliest is the oldest moment the provider can still reach.
	Earliest metav1.Time `json:"earliest"`
	// Latest is the newest — now, for a provider whose history is continuous
	// up to the present.
	Latest metav1.Time `json:"latest"`
	// ObservedAt is when the window was read. A window is a moving pair of
	// timestamps, and one read ten minutes ago has already slid.
	ObservedAt metav1.Time `json:"observedAt"`
}

// The phases one recovery moves through. They are the claim's own vocabulary
// rather than the claim phases, because a recovery being made says nothing
// about whether the claim is bound: the application is reading its own
// database throughout.
const (
	// ClaimRecoveryPending: asked for, and the provider has not answered yet.
	ClaimRecoveryPending = "Pending"
	// ClaimRecoveryReady: the sibling exists and its binding is written.
	ClaimRecoveryReady = "Ready"
	// ClaimRecoveryFailed: the provider refused, with its words in Message.
	ClaimRecoveryFailed = "Failed"
)

// ClaimRecovery is one recovered sibling database: what it holds, where its
// binding was written, and what the provider declared about it.
type ClaimRecovery struct {
	// Name is the claim-scoped name the recovery was asked for under.
	Name string `json:"name"`

	// At is the moment this database holds the claim's data as of.
	At metav1.Time `json:"at"`

	// ID is the provider-side identifier of the recovered database, opaque
	// like every other the platform records.
	// +optional
	ID string `json:"id,omitempty"`

	// SecretName is the recovery's own binding Secret in the application
	// namespace — a second address for the same application's data, which is
	// what makes looking at the copy possible before anything is promoted.
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// Provenance is the provider's declaration of what the recovered data
	// derives from. A point-in-time recovery of a production database is
	// production data at an earlier moment, so it is production — correct by
	// construction rather than by policy.
	// +kubebuilder:validation:Enum=production;masked;synthetic
	// +optional
	Provenance string `json:"provenance,omitempty"`

	// DataClass is the class the recovery inherits from the claim. A
	// recovery creates a new place the same data lives, so it carries the
	// same classification; it is recorded here rather than read off the
	// claim so that a claim reclassified later does not rewrite what a
	// recovery was made under.
	// +optional
	DataClass DataClass `json:"dataClass,omitempty"`

	// Phase is Pending while the provider is making it, Ready once its
	// binding is written, Failed when the provider refused. Message carries
	// the provider's own words.
	// +kubebuilder:validation:Enum=Pending;Ready;Failed
	// +optional
	Phase string `json:"phase,omitempty"`
	// +optional
	Message string `json:"message,omitempty"`

	// CreatedAt is when the platform first recorded this recovery, which is
	// not the moment it holds: At is.
	// +optional
	CreatedAt metav1.Time `json:"createdAt,omitempty"`

	// PromotedAt is when this recovery became the claim's binding. Absent on
	// every recovery nobody promoted, which is most of them.
	// +optional
	PromotedAt *metav1.Time `json:"promotedAt,omitempty"`
}

// ClaimRetainedDatabase is a database a promote displaced and left behind.
type ClaimRetainedDatabase struct {
	// Recovery is the recovery whose database was displaced, empty when what
	// was displaced was the instance's own database — the one the claim was
	// bound to before anything was ever promoted, which is still there under
	// the instance's name.
	// +optional
	Recovery string `json:"recovery,omitempty"`

	// ID is the provider-side identifier of the retained database, where the
	// platform has one to record.
	// +optional
	ID string `json:"id,omitempty"`

	// DisplacedBy is the recovery that took its place.
	DisplacedBy string `json:"displacedBy"`

	// At is when the promote happened.
	At metav1.Time `json:"at"`
}

// ResourceClaimStatus defines the observed state of a ResourceClaim.
type ResourceClaimStatus struct {
	// +optional
	Phase ClaimPhase `json:"phase,omitempty"`

	// Secret in the project namespace holding the binding keys
	// (url, host, password, ...), per environment where applicable.
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// InstanceID is the provider-side identifier of the provisioned resource,
	// opaque to the platform. It is what deprovisioning and branch operations
	// address.
	// +optional
	InstanceID string `json:"instanceID,omitempty"`

	// InstanceName is what the provider calls the provisioned resource: the
	// database, bucket or cache instance's own name at the provider, which
	// is what a later reconcile finds it again by.
	//
	// It is recorded because the name is not a constant. A resource
	// provisioned before names carried the project (kitchen-<claim>) keeps
	// that name for as long as the claim is bound to it — renaming it would
	// leave its data behind and hand the application an empty one — while
	// anything provisioned since is kitchen-<project>-<claim>, which is what
	// stops one project's claim adopting another project's retained data.
	// Empty on a claim that has never bound, and on one bound by an operator
	// old enough not to have written it, which reads as the unqualified
	// name.
	// +optional
	InstanceName string `json:"instanceName,omitempty"`

	// Branches are the provider-side branches created for preview
	// Environments, torn down with them.
	// +optional
	Branches []ClaimBranch `json:"branches,omitempty"`

	// Stages are the project's stage Environments as this claim serves them:
	// which read production's resource, and which have one of their own.
	// +optional
	// +listType=map
	// +listMapKey=environment
	Stages []ClaimStage `json:"stages,omitempty"`

	// StagesSettled says the stages that existed before stages had resources
	// of their own have been written into spec.sharedWithStages. Until it is
	// set every stage reads production's, as it did before.
	// +optional
	StagesSettled bool `json:"stagesSettled,omitempty"`

	// DataProvenance is the provider's declaration of what the provisioned
	// data derives from: production, masked or synthetic. Empty means the
	// provider declared nothing (undeclared) — surfaced as such, and treated
	// by policy as the worst case rather than as clean. It is a declaration
	// the platform records and attests (a signed
	// kitchen.bermos.dev DataClass/v1 statement), never something it
	// inspects the data to establish.
	// +kubebuilder:validation:Enum=production;masked;synthetic
	// +optional
	DataProvenance string `json:"dataProvenance,omitempty"`

	// Residency is where the provisioned resource actually is, as the
	// provider reported it — a Neon region id, for the provider that ships.
	// It is recorded from the provider's answer rather than from anything
	// declared, which is what makes it the placement of record: an
	// environment's residency says where data is meant to be, this says
	// where this resource's data is. Empty when the provider reports no
	// placement, and read as "unknown" by the inventory rather than
	// defaulted.
	// +optional
	Residency string `json:"residency,omitempty"`

	// PreviewMode is what a preview Environment of the claim's project binds
	// to, as the reconciler resolved it from the provider's declaration and
	// the claim's own choice: branch, fresh, shared or none. It is written
	// here rather than read off the provider each time because it is the
	// fact a preview's workload, the policy engine and the screen all act
	// on, and they should act on one answer. Empty until the claim has been
	// reconciled by an operator that declares.
	// +kubebuilder:validation:Enum=branch;fresh;shared;none
	// +optional
	PreviewMode string `json:"previewMode,omitempty"`

	// PreviewReason is why previews bind nothing, when PreviewMode is none,
	// and the sentence behind the mode otherwise — the provider's own words
	// about what a preview gets.
	// +optional
	PreviewReason string `json:"previewReason,omitempty"`

	// KeepsPodsRunning is the provider's declaration that this claim's
	// binding holds the workload up — a worker holding an outbound
	// connection, say — so no environment reading it idles to zero. The
	// environment reconciler reads it and says so on the environment.
	// +optional
	KeepsPodsRunning bool `json:"keepsPodsRunning,omitempty"`

	// CanIdle is the provider's declaration that a preview's own resource
	// parks when the preview does: the platform asks it for no compute while
	// the environment is idle and asks for it back on wake, so an open pull
	// request nobody is looking at costs storage rather than a running
	// database (#294).
	//
	// False is the honest answer for a provider with nothing to park — a
	// bucket, an OAuth client — and for one that parks itself. The reason
	// beside it says which.
	// +optional
	CanIdle bool `json:"canIdle,omitempty"`

	// IdleReason is the provider's own sentence about the field above: what
	// it does when a preview idles, or why it does nothing. It is what the
	// claim's screen and `kitchen` show, so that "this preview's database is
	// still running" is a statement somebody can read rather than infer.
	// +optional
	IdleReason string `json:"idleReason,omitempty"`

	// ForcesRecreate is the provider's declaration that what it provisions
	// can be attached to one pod at a time, so the workload reading it is
	// deployed by recreation — stopped, then started — with a gap in serving
	// on every deploy. The environment reconciler reads it and sets the
	// strategy.
	// +optional
	ForcesRecreate bool `json:"forcesRecreate,omitempty"`

	// Service is what a service claim resolved for each class of consumer
	// environment (#494): which environment of the provider a preview, a
	// stage and production each reach, or why they reach nothing. Absent on
	// every other type.
	// +optional
	Service *ClaimServiceStatus `json:"service,omitempty"`

	// Volume is what a volume claim materialized, and empty for every other
	// type: a volume claim binds to a mount rather than to a Secret, so
	// SecretName stays empty on it and this is where the environment
	// reconciler reads what to mount.
	// +optional
	Volume *ClaimVolumeStatus `json:"volume,omitempty"`

	// ObjectStore is where an objectStore claim's bucket is addressed, and
	// empty for every other type. It is the store's half of the binding
	// repeated as a fact anybody may read: no credential and no bucket
	// policy, only the two addresses — because the whole difficulty of the
	// binding is knowing which of them to use for what (#601).
	// +optional
	ObjectStore *ClaimObjectStoreStatus `json:"objectStore,omitempty"`

	// Recovery is what the claim can be recovered to and what has been
	// recovered: the window the provider reports, the siblings, and anything
	// a promote displaced. Absent on a claim of a type nothing recovers.
	// +optional
	Recovery *ClaimRecoveryStatus `json:"recovery,omitempty"`

	// Backup is what is actually happening to this claim's backups: the
	// policy in force, when one last succeeded, the first moment the
	// destination can still reconstruct, and whether continuous archiving is
	// healthy. Absent on a claim of a type nothing backs up.
	// +optional
	Backup *ClaimBackupStatus `json:"backup,omitempty"`

	// RedirectURIs is the redirect list an oidcClient claim's client is
	// registered with, as the operator last wrote it. It is what a reconcile
	// compares the project's environment URLs against, so that a preview
	// appearing costs one call to the issuer and a reconcile that changes
	// nothing costs none.
	// +optional
	RedirectURIs []string `json:"redirectURIs,omitempty"`

	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Project",type=string,JSONPath=`.spec.projectRef.name`
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ResourceClaim is the Schema for the resourceclaims API.
type ResourceClaim struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ResourceClaimSpec   `json:"spec,omitempty"`
	Status ResourceClaimStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ResourceClaimList contains a list of ResourceClaim.
type ResourceClaimList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ResourceClaim `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ResourceClaim{}, &ResourceClaimList{})
}
