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

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The shapes the API answers with, as this CLI reads them.
//
// They are a deliberate subset: the fields the commands render and the fields
// `--json` is worth publishing, in the API's own names so that a reader who
// has docs/API.md open is reading about the same thing. They are *not* a
// second contract — `kitchen schema` derives its `shapes` section from these
// structs by reflection, so what the CLI says it answers and what it actually
// answers cannot drift apart, and an unknown field on the wire is ignored
// rather than being an error, which is what lets a newer platform answer an
// older CLI.

// list is how every collection on this API answers: an object with `items`,
// rather than a bare array, so a cursor can be added later without breaking
// anything that reads one.
type list[T any] struct {
	Items []T `json:"items"`
}

// account is `GET /me`: the caller described to themselves.
type account struct {
	Subject      string `json:"subject"`
	Email        string `json:"email,omitempty"`
	Name         string `json:"name,omitempty"`
	PlatformRole string `json:"platformRole"`
	// Kind is what sort of caller this is — `person`, `key` for a project's CI
	// key, or `credential` for one of the platform's own (#349) — and Scopes
	// what a credential holds, which is the whole of what a credential can be
	// asked about itself. Both are absent from an older API's answer, which
	// reads as a person with no scopes: the conservative direction, and the
	// same one every other optional field here takes.
	Kind     string   `json:"kind,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
	Projects []string `json:"projects,omitempty"`
	// Key is the personal key this credential is, when it is one (#595):
	// what it is called and what it was narrowed to. Absent for somebody
	// signed in and for every other kind of credential — and the answer to
	// "why can this token not do what I can", which nothing else on this
	// payload can give, because the token says it is the person.
	Key *accountKey `json:"key,omitempty"`
}

// accountKey is the personal key a credential is, as `/me` describes it.
type accountKey struct {
	Name string `json:"name"`
	// Unrestricted is a key that is its owner entire; Unknown is one the
	// platform has no record of, which holds nothing at all.
	Unrestricted bool `json:"unrestricted,omitempty"`
	Unknown      bool `json:"unknown,omitempty"`
	// Projects and Role are the narrowing: where this key may act, and the
	// most it may hold there.
	Projects []string `json:"projects,omitempty"`
	Role     string   `json:"role,omitempty"`
}

// personalKey is one of the caller's own keys (#593): what it is called, when
// it was made, when it was last used and when it stops working. Never a value
// — the key exists in the one response that created it, which this CLI cannot
// make (see cmd_keys.go).
type personalKey struct {
	Name   string `json:"name"`
	Prefix string `json:"prefix,omitempty"`
	// Scope is what this key may do, absent for one that is its owner
	// entire; Unknown is a key the platform has no grant for, which
	// authenticates and can do nothing.
	Scope   *personalKeyScope `json:"scope,omitempty"`
	Unknown bool              `json:"unknown,omitempty"`
	// Created and Expires are the two ends of its life, and Expired the
	// platform's own answer about which side of the second we are on: a list
	// that made every reader compare a date against today would be answering
	// a different question from the one being asked.
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	Expired bool      `json:"expired,omitempty"`
	// LastUsed is when it was last exchanged for a token, absent for a key
	// nothing has used — a different answer from a date long ago.
	LastUsed *time.Time `json:"lastUsed,omitempty"`
}

// personalKeyScope is a narrowed key's reach: the projects it may act on, the
// most it may hold there, and any platform operations it was widened to.
type personalKeyScope struct {
	Projects []string `json:"projects,omitempty"`
	Role     string   `json:"role"`
	Scopes   []string `json:"scopes,omitempty"`
}

// condition is one of the platform's conditions, in Kubernetes' own shape
// plus the severity the API attaches to it.
type condition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	// Severity is how much attention this condition deserves — `error`,
	// `warning`, `info` or `none` — which its status does not say: previews
	// turned off is a `False` that is a setting. No command reads it today;
	// it is carried so that `--json` is the API's answer rather than a
	// lossy copy of it. docs/API.md, "Conditions".
	Severity           string    `json:"severity,omitempty"`
	Reason             string    `json:"reason,omitempty"`
	Message            string    `json:"message,omitempty"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

// keyRef names one key of a Secret or of a claim's binding.
type keyRef struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// envVar is one of a project's environment variables.
//
// It decodes both routes that answer variables, because one is the other with
// two more fields. `GET /projects/{name}` is a viewer's and reports whether a
// variable has a value, not what it is; `GET /projects/{name}/env` is a
// developer's and answers the literal as well (#598).
type envVar struct {
	Name       string  `json:"name"`
	Set        bool    `json:"set"`
	PreviewSet bool    `json:"previewSet"`
	FromSecret *keyRef `json:"fromSecret,omitempty"`
	FromClaim  *keyRef `json:"fromClaim,omitempty"`
	// Value and PreviewValue are the literals the project typed, answered by
	// the values route alone — so they are empty unless `env list --values`
	// asked. They are empty for a reference-backed variable however it was
	// asked: a `fromSecret` or a `fromClaim` comes back as the reference it
	// names and is never resolved, here or on the platform.
	Value        string `json:"value,omitempty"`
	PreviewValue string `json:"previewValue,omitempty"`
	// Environments are the named environments that read something else, on
	// the same terms: a literal only where the values route was asked.
	Environments []environmentEnvVar `json:"environments,omitempty"`
}

// environmentEnvVar is what a variable is in one named environment.
type environmentEnvVar struct {
	Name       string  `json:"name"`
	Set        bool    `json:"set"`
	FromSecret *keyRef `json:"fromSecret,omitempty"`
	FromClaim  *keyRef `json:"fromClaim,omitempty"`
	Value      string  `json:"value,omitempty"`
}

// projectSecret is one of a project's own secrets — the credentials Kitchen
// did not mint. Never its value: the API answers a name and the reference an
// environment variable reads it by, and nothing else exists to answer.
type projectSecret struct {
	Name string `json:"name"`
	// Reference is the `fromSecret` that reads this secret, answered by the
	// platform so that nobody has to know the name of the object it keeps
	// them in.
	Reference keyRef `json:"reference"`
}

// configFile is one of a project's configuration files (#311) — what
// software the platform did not build is configured by.
//
// Content is a pointer for the reason it is one on the API: a plain file's
// content is answered in full, and a secret file's is absent rather than
// empty, so "there is nothing to show you" and "the file is empty" are
// different answers. ContentHash and Size are what the platform will say
// about a secret file's content, and are empty until one has been written.
type configFile struct {
	Name        string   `json:"name"`
	Path        string   `json:"path"`
	Workloads   []string `json:"workloads,omitempty"`
	Secret      bool     `json:"secret,omitempty"`
	Content     *string  `json:"content,omitempty"`
	ContentHash string   `json:"contentHash,omitempty"`
	Size        int      `json:"size,omitempty"`
}

// fileWrite is one file on its way in. It carries no content for the files it
// is not changing, which the API reads as "keep what you hold" — the same
// bargain envVarWrite makes, and what lets the CLI edit a list holding a
// secret file it has never been shown.
type fileWrite struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	Content   *string  `json:"content,omitempty"`
	Secret    bool     `json:"secret,omitempty"`
	Workloads []string `json:"workloads,omitempty"`
}

// project is `GET /projects/{name}`.
type project struct {
	Name string `json:"name"`
	Role string `json:"role"`
	Repo string `json:"repo"`
	// RepositoryURL is where that repository is on the provider's own site,
	// composed by the API from the connection (#435).
	RepositoryURL      string `json:"repositoryUrl,omitempty"`
	Connection         string `json:"connection"`
	Registry           string `json:"registry"`
	ProductionBranch   string `json:"productionBranch"`
	RequirePullRequest bool   `json:"requirePullRequest"`
	Previews           bool   `json:"previews"`
	// Exposure is whether this project is on the internet: `public`, every
	// environment published at a generated hostname, or `internal`, none of
	// them published at all.
	Exposure              string      `json:"exposure,omitempty"`
	PreviewsProtected     bool        `json:"previewsProtected"`
	BuildStrategy         string      `json:"buildStrategy,omitempty"`
	Env                   []envVar    `json:"env,omitempty"`
	Port                  int32       `json:"port,omitempty"`
	Replicas              *int32      `json:"replicas,omitempty"`
	CPU                   string      `json:"cpu,omitempty"`
	Memory                string      `json:"memory,omitempty"`
	ProductionEnvironment string      `json:"productionEnvironment,omitempty"`
	LatestBuild           string      `json:"latestBuild,omitempty"`
	CreatedAt             time.Time   `json:"createdAt"`
	Conditions            []condition `json:"conditions,omitempty"`
	// Processes is what the project declares it runs besides its web process,
	// as it declares it now. What an environment is actually running is its
	// release's list, on GET /environments/{name}/processes — this is the
	// declaration `processes set` reads to rewrite one entry of.
	Processes []process `json:"processes,omitempty"`
	// Files is the configuration files the project places into its workloads.
	// A plain file carries its content; a secret one carries a digest of what
	// the platform holds and never the content.
	Files []configFile `json:"files,omitempty"`
}

// connection is one of the platform's Connections as somebody choosing one
// sees it. `GET /connections` answers two shapes — the operator's, with a
// provider and conditions, and the picker's, with readiness — and this reads
// either: the fields the other shape does not carry simply arrive empty, which
// is what lets one command serve both roles.
type connection struct {
	Name         string   `json:"name"`
	Provider     string   `json:"provider,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	Ready        bool     `json:"ready"`
}

// can reports whether a connection offers a capability. A connection that has
// reported none yet is not refused here, for the same reason the API does not
// refuse it: nothing has assessed it, which is not the same as it being wrong.
func (c connection) can(capability string) bool {
	if len(c.Capabilities) == 0 {
		return true
	}
	for _, offered := range c.Capabilities {
		if offered == capability {
			return true
		}
	}
	return false
}

// The two capabilities a project names, spelled as the API spells them.
const (
	capabilityGitSource  = "gitSource"
	capabilityImageStore = "imageStore"
)

// detection is what the platform makes of a repository before a project exists
// — `POST /connections/{name}/detect`, the same preflight the dashboard's
// new-project screen runs.
//
// It is advice, not admission: `detected` false is a repository the platform
// has no framework for, which is a fine thing to create a project from if it
// has a Dockerfile or if the person knows something the detector does not.
type detection struct {
	Detected      bool   `json:"detected"`
	Framework     string `json:"framework,omitempty"`
	Strategy      string `json:"strategy,omitempty"`
	Port          int32  `json:"port,omitempty"`
	Ref           string `json:"ref,omitempty"`
	RootDirectory string `json:"rootDirectory,omitempty"`
	Dockerfile    bool   `json:"dockerfile"`
	// Stages are the named stages that Dockerfile declares, which is what
	// --dockerfile-target may be one of. Empty for a single-stage file, and
	// for a repository the platform has no Dockerfile to read.
	Stages []string `json:"stages,omitempty"`
	Files  []string `json:"files,omitempty"`
	// Unreadable is the repository itself not having been read: it is not
	// there, or the connection's credential cannot see it. It is the one
	// verdict that is not about the build context, and the one a corrected
	// --root-directory will not change.
	Unreadable bool   `json:"unreadable,omitempty"`
	Message    string `json:"message,omitempty"`
}

// revision is the commit a build was of.
//
// The three URLs are the API's own answer, composed from the project's
// connection because the host is the connection's — a GitLab or Gitea
// connection can name a forge anybody self-hosted — so nothing here derives
// one and `--json` carries what the platform said (#435). CommittedAt is when
// the commit was made, which is not when the build was: a rebuild, a first
// build and a redeploy are all of a commit older than themselves.
type revision struct {
	SHA            string     `json:"sha"`
	Branch         string     `json:"branch"`
	Message        string     `json:"message,omitempty"`
	Author         string     `json:"author,omitempty"`
	PullRequest    *int32     `json:"pullRequest,omitempty"`
	CommittedAt    *time.Time `json:"committedAt,omitempty"`
	CommitURL      string     `json:"commitUrl,omitempty"`
	BranchURL      string     `json:"branchUrl,omitempty"`
	PullRequestURL string     `json:"pullRequestUrl,omitempty"`
}

// artifact is what a build produced, by content.
type artifact struct {
	// Workload is which image of the unit this is — `web` for the project's
	// own — set where an artifact is listed among the unit's others.
	Workload   string             `json:"workload,omitempty"`
	Repository string             `json:"repository,omitempty"`
	Digest     string             `json:"digest,omitempty"`
	SourceType string             `json:"sourceType,omitempty"`
	Attested   bool               `json:"attested"`
	AttestedAt *time.Time         `json:"attestedAt,omitempty"`
	KeyID      string             `json:"keyID,omitempty"`
	Evidence   []artifactEvidence `json:"evidence,omitempty"`
	Message    string             `json:"message,omitempty"`
}

// artifactEvidence is one attestation attached to an artifact, as the build
// reports it: enough to say what is there without asking the registry.
type artifactEvidence struct {
	PredicateType string `json:"predicateType"`
	Kind          string `json:"kind"`
	Source        string `json:"source,omitempty"`
	Manifest      string `json:"manifest,omitempty"`
}

// evidenceSet is `GET /builds/{name}/attestations`: the materialized evidence
// attached to a build's artifact, read out of the registry.
//
// Verified says whether signatures were checked at all. A set gathered with no
// keys is a listing, not a verification, and printing the two the same way
// would eventually have somebody treat one as the other.
type evidenceSet struct {
	Subject      string     `json:"subject"`
	Verified     bool       `json:"verified"`
	Attestations []evidence `json:"attestations"`
	// SourceType is `built` for an artifact this platform produced and
	// `vendored` for one it only pulled. Sources says who made each claim,
	// by predicate type: `builder` or `platform` for a built artifact,
	// `vendor-asserted` or `platform-observed` for a vendored one.
	SourceType string            `json:"sourceType,omitempty"`
	Sources    map[string]string `json:"sources,omitempty"`
	// Upstream is where a vendored artifact came from and what became of the
	// vendor's own signature on it. Absent for a built artifact.
	Upstream *upstreamEvidence `json:"upstream,omitempty"`
}

// upstreamEvidence is the adoption record of an artifact somebody else built.
type upstreamEvidence struct {
	Reference  string `json:"reference,omitempty"`
	AdmittedBy string `json:"admittedBy,omitempty"`
	AdmittedAt string `json:"admittedAt,omitempty"`
	// Signature is `verified`, `unverifiable` or `none`. The third is an
	// unsigned image, which is what most of what a vendor publishes is, and
	// it is a fact rather than a failure.
	Signature         string `json:"signature,omitempty"`
	SignatureIdentity string `json:"signatureIdentity,omitempty"`
	SignatureMessage  string `json:"signatureMessage,omitempty"`
}

type evidence struct {
	PredicateType string   `json:"predicateType"`
	Verified      bool     `json:"verified"`
	KeyIDs        []string `json:"keyIDs,omitempty"`
	Digest        string   `json:"digest"`
}

// buildCache is what the layer cache did for a build: a cold build had nothing
// to reuse, which is the difference between one that was slow and one that
// regressed.
type buildCache struct {
	Enabled bool   `json:"enabled"`
	Warm    bool   `json:"warm"`
	Ref     string `json:"ref,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Message string `json:"message,omitempty"`
}

// build is `GET /builds/{name}`. Phase is one of Queued, Running, Succeeded,
// Failed or Cancelled.
type build struct {
	Name              string   `json:"name"`
	Project           string   `json:"project"`
	Phase             string   `json:"phase,omitempty"`
	Git               revision `json:"git"`
	DetectedFramework string   `json:"detectedFramework,omitempty"`
	// DockerfileTarget is the stage of the Dockerfile this build was told to
	// produce, empty for the file's last stage.
	DockerfileTarget string `json:"dockerfileTarget,omitempty"`
	// Config is the kitchen.json this commit carried, when it carried one.
	Config      *repoConfig `json:"config,omitempty"`
	Image       string      `json:"image,omitempty"`
	StartedAt   *time.Time  `json:"startedAt,omitempty"`
	CompletedAt *time.Time  `json:"completedAt,omitempty"`
	CreatedAt   time.Time   `json:"createdAt"`
	Conditions  []condition `json:"conditions,omitempty"`
	Artifact    *artifact   `json:"artifact,omitempty"`
	Cache       *buildCache `json:"cache,omitempty"`
	Gates       []gate      `json:"gates,omitempty"`
	Source      *source     `json:"source,omitempty"`
	// SourceTree is what this build's source was — the git tree object at
	// the commit and the project's build root — and, on a build in the
	// Skipped phase, the build it matched.
	SourceTree *sourceTree `json:"sourceTree,omitempty"`
	// Failure is why a failed build failed: which container stopped it, how
	// it exited, and the last of what it printed. Absent on every build that
	// did not fail.
	Failure *buildFailure `json:"failure,omitempty"`
	// Workloads is the other images this one commit produced, for a project
	// whose unit is more than one workload. Empty for the great majority,
	// which ship one image — the `image` above.
	Workloads []buildWorkload `json:"workloads,omitempty"`
}

// buildWorkload is one workload's own build within one commit's: what it
// pushed, what the platform attested about it, and what ran over it.
//
// Every image the unit ships carries its own evidence against its own digest,
// so `artifact` and `gates` here are this image's and never the project's.
type buildWorkload struct {
	Name             string    `json:"name"`
	Phase            string    `json:"phase,omitempty"`
	Image            string    `json:"image,omitempty"`
	Repository       string    `json:"repository,omitempty"`
	Job              string    `json:"job,omitempty"`
	DockerfileTarget string    `json:"dockerfileTarget,omitempty"`
	Artifact         *artifact `json:"artifact,omitempty"`
	Gates            []gate    `json:"gates,omitempty"`
	Message          string    `json:"message,omitempty"`
}

// gateRun is one gate's run over one image of a unit: the run, with the image
// it ran over. A gate is a claim about an image, and a listing that did not
// say which image would be a claim about whichever one the reader assumed.
type gateRun struct {
	// Workload is `web` for the project's own image, the workload's name
	// otherwise.
	Workload string `json:"workload"`
	gate     `json:",inline"`
}

// repoConfig is the commit's own kitchen.json: where it was read from, and
// every setting it took over from the project. It answers what was declared
// rather than what it was declared as — the values are already in the
// release's snapshot, and a second copy here is a second thing to disagree.
type repoConfig struct {
	Path     string   `json:"path"`
	Declares []string `json:"declares"`
}

// buildFailure is a failed build's own account of itself.
//
// The Job behind a build reports "Job has reached the specified backoff
// limit", which is the same sentence for every build that ever failed. This is
// what the platform read off the pod before it was collected, and it is the
// difference between a list of failures and a list of one failure repeated.
type buildFailure struct {
	Container string   `json:"container,omitempty"`
	ExitCode  *int32   `json:"exitCode,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Message   string   `json:"message,omitempty"`
	Log       []string `json:"log,omitempty"`
}

// sourceTree is the identity of one build's source: the git tree object at
// the commit and the project's build root. Comparing it is the whole of "was
// there anything to build".
type sourceTree struct {
	Object string `json:"object"`
	Path   string `json:"path,omitempty"`
	// MatchedBuild is the build this one's source is byte-identical to,
	// present exactly on a skipped build.
	MatchedBuild string `json:"matchedBuild,omitempty"`
}

// why is a failed build in one line, bounded so that a table stays a table.
//
// A build that failed before it ever had a pod — an unsupported strategy, a
// commit refused for want of review — has no container to name, and the Ready
// condition the reconciler left is the answer instead. A skipped build is the
// one line here that is about no failure at all.
func (b build) why() string {
	if b.Phase == "Skipped" {
		// Not a failure and not a deploy: this commit changed nothing under
		// the project's build root, so nothing was built. The WHY column is
		// where a reader of a list finds that out without opening the build.
		where := "the repository"
		if b.SourceTree != nil && b.SourceTree.Path != "" {
			where = b.SourceTree.Path
		}
		matched := "the last build"
		if b.SourceTree != nil && b.SourceTree.MatchedBuild != "" {
			matched = b.SourceTree.MatchedBuild
		}
		return firstLine(fmt.Sprintf("%s is unchanged since %s", where, matched), buildWhyWidth)
	}
	if b.Phase == "Running" {
		// The one case where this column is not about a failure. A build
		// whose Job has never created a pod reports Running for as long as
		// anybody leaves it there, and the reason is nowhere a developer can
		// reach — so the reconciler puts it on a Stalled condition and this
		// is where it is read.
		return firstLine(b.stalledReason(), buildWhyWidth)
	}
	if b.Phase != "Failed" {
		return ""
	}
	line := ""
	switch {
	case b.Failure != nil && b.Failure.Message != "":
		line = b.Failure.Message
	case b.Failure != nil && b.Failure.Container != "" && b.Failure.ExitCode != nil:
		line = fmt.Sprintf("%s exited %d", b.Failure.Container, *b.Failure.ExitCode)
	case b.Failure != nil && b.Failure.Container != "":
		line = b.Failure.Container + " did not run"
	default:
		for _, c := range b.Conditions {
			if c.Type == "Ready" && c.Status == "False" {
				line = c.Message
				break
			}
		}
	}
	return firstLine(line, buildWhyWidth)
}

// stalledReason is what a running build says when it is not moving, and
// nothing when it is.
func (b build) stalledReason() string {
	for _, c := range b.Conditions {
		if c.Type == "Stalled" && c.Status == "True" {
			return c.Message
		}
	}
	return ""
}

// buildWhyWidth is how much of a failure a table column may take. The whole of
// it is on `kitchen builds --json`, and on the build's own page; this is the
// column that has to sit next to four others.
const buildWhyWidth = 56

// firstLine is one line of somebody else's text, bounded.
func firstLine(s string, width int) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if len(s) > width {
		return s[:width-1] + "…"
	}
	return s
}

// source is how the commit reached the branch: through review, or not.
//
// Every field is the git provider's claim rather than the platform's
// observation, which is why Provider travels with them. Required says whether
// the project demanded review for this commit, so a build carrying none reads
// as "not asked for" rather than "asked for and missing".
type source struct {
	Provider        string     `json:"provider,omitempty"`
	PullRequest     int32      `json:"pullRequest,omitempty"`
	Title           string     `json:"title,omitempty"`
	Author          string     `json:"author,omitempty"`
	MergedBy        string     `json:"mergedBy,omitempty"`
	Approvers       []string   `json:"approvers,omitempty"`
	SelfApproved    bool       `json:"selfApproved"`
	Independent     bool       `json:"independent"`
	MachineIdentity string     `json:"machineIdentity,omitempty"`
	Required        bool       `json:"required"`
	CheckedAt       *time.Time `json:"checkedAt,omitempty"`
	Message         string     `json:"message,omitempty"`
}

// gateSubmission is a gate result produced somewhere else — usually the
// application's own CI, which ran the scanner minutes before Kitchen saw the
// commit.
type gateSubmission struct {
	Gate string `json:"gate"`
	// Workload is which image of the unit the gate ran over, empty for the
	// project's own. A result about one image says nothing about the others.
	Workload   string          `json:"workload,omitempty"`
	Version    string          `json:"version,omitempty"`
	Format     string          `json:"format,omitempty"`
	FinishedAt *time.Time      `json:"finishedAt,omitempty"`
	Findings   json.RawMessage `json:"findings"`
}

// gateAccepted is what the API answers a submission with: where the evidence
// went and whose word it is recorded as.
type gateAccepted struct {
	Gate          string `json:"gate"`
	Workload      string `json:"workload,omitempty"`
	PredicateType string `json:"predicateType"`
	Manifest      string `json:"manifest"`
	ReportedBy    string `json:"reportedBy"`
	Subject       string `json:"subject"`
}

// gate is one quality gate's run over a build's artifact.
//
// Phase is Pending, Running, Completed, Failed or Skipped. `Completed` means
// the gate ran, whatever it found — a scanner reporting a hundred critical
// vulnerabilities has completed. `Failed` means it did not run, and there is no
// evidence either way. Nothing here says whether the findings were acceptable:
// that is a policy question about the environment being deployed to.
type gate struct {
	Name          string     `json:"name"`
	Phase         string     `json:"phase,omitempty"`
	Source        string     `json:"source,omitempty"`
	ReportedBy    string     `json:"reportedBy,omitempty"`
	PredicateType string     `json:"predicateType,omitempty"`
	Attested      bool       `json:"attested"`
	FinishedAt    *time.Time `json:"finishedAt,omitempty"`
	Message       string     `json:"message,omitempty"`
}

// vexStatement is one OpenVEX statement about the artifact, as the API joins
// it: what was asserted, who asserted it, who submitted it, and what the
// platform can establish about it. `justified`, `expired` and `verified` are
// facts rather than a verdict — whether a statement actually suppresses
// anything is the target environment's bundle's question.
type vexStatement struct {
	Vulnerability   string   `json:"vulnerability"`
	Status          string   `json:"status"`
	Justification   string   `json:"justification,omitempty"`
	Products        []string `json:"products,omitempty"`
	Justified       bool     `json:"justified"`
	Author          string   `json:"author,omitempty"`
	SubmittedBy     string   `json:"submittedBy,omitempty"`
	DocumentID      string   `json:"documentID,omitempty"`
	Timestamp       string   `json:"timestamp,omitempty"`
	ExpiresAt       string   `json:"expiresAt,omitempty"`
	Expired         bool     `json:"expired"`
	Verified        bool     `json:"verified"`
	StatusNotes     string   `json:"statusNotes,omitempty"`
	ImpactStatement string   `json:"impactStatement,omitempty"`
	ActionStatement string   `json:"actionStatement,omitempty"`
}

// vexFinding is one finding from the artifact's newest vulnerability scan,
// beside the statement covering it. A suppressed finding is still a finding
// and still listed: never silently applied.
type vexFinding struct {
	Vulnerability string        `json:"vulnerability"`
	Severity      string        `json:"severity,omitempty"`
	Package       string        `json:"package,omitempty"`
	Version       string        `json:"version,omitempty"`
	FixedIn       string        `json:"fixedIn,omitempty"`
	VEX           *vexStatement `json:"vex,omitempty"`
}

// vexAnswer is what GET /builds/{name}/vex returns.
type vexAnswer struct {
	Subject      string         `json:"subject"`
	Verification string         `json:"verification"`
	Statements   []vexStatement `json:"statements"`
	Findings     []vexFinding   `json:"findings"`
	Caveat       string         `json:"caveat,omitempty"`
}

// vexSubmission carries the OpenVEX document itself, as the exact bytes its
// author wrote: the platform signs those bytes, and re-encoding somebody's
// assertion into a shape of this CLI's choosing would be the CLI editing it.
type vexSubmission struct {
	Document json.RawMessage `json:"document"`
	// Workload is which image of the unit the assertion is about, empty for
	// the project's own. A suppression applies to an image, not to a commit.
	Workload string `json:"workload,omitempty"`
}

// vexAccepted is what the API answers a submission with.
type vexAccepted struct {
	DocumentID      string   `json:"documentID,omitempty"`
	Workload        string   `json:"workload,omitempty"`
	PredicateType   string   `json:"predicateType"`
	Manifest        string   `json:"manifest"`
	Subject         string   `json:"subject"`
	Author          string   `json:"author"`
	SubmittedBy     string   `json:"submittedBy"`
	Statements      int      `json:"statements"`
	Vulnerabilities []string `json:"vulnerabilities"`
}

// firedRule is one policy rule that fired on a decision. A waived rule fired
// all the same — the exception changed the verdict, not the facts.
type firedRule struct {
	Rule      string `json:"rule"`
	Message   string `json:"message,omitempty"`
	Waived    bool   `json:"waived,omitempty"`
	Exception string `json:"exception,omitempty"`
}

// decision is one stored policy decision: `GET /decisions` summarizes it, and
// `GET /decisions/{id}` adds the full input it can be replayed from.
type decision struct {
	ID           string         `json:"id"`
	Timestamp    time.Time      `json:"timestamp"`
	Kind         string         `json:"kind"`
	Project      string         `json:"project,omitempty"`
	Environment  string         `json:"environment,omitempty"`
	Release      string         `json:"release,omitempty"`
	Artifact     string         `json:"artifact,omitempty"`
	BundleDigest string         `json:"bundleDigest"`
	InputDigest  string         `json:"inputDigest"`
	DataSnapshot string         `json:"dataSnapshot,omitempty"`
	Verdict      string         `json:"verdict"`
	RulesFired   []firedRule    `json:"rulesFired,omitempty"`
	Input        map[string]any `json:"input,omitempty"`
	DecidedBy    string         `json:"decidedBy,omitempty"`
}

// driftRule is one rule standing in the way of a deployed release, and
// whether it was already standing there when the release was promoted.
type driftRule struct {
	Rule    string `json:"rule"`
	Message string `json:"message,omitempty"`
	// Since is "rescan" for a rule that started failing after promotion, and
	// "promotion" for one that fired then too and was waived by an exception
	// which has since run out.
	Since string `json:"since"`
	// Exception is the grant waiving this rule in the evaluation the row
	// reports; WaivedAtPromotion is the grant that waived it when the release
	// was promoted. They are two questions, and a rule firing unwaived now
	// answers only the second.
	Exception         string `json:"exception,omitempty"`
	WaivedAtPromotion string `json:"waivedAtPromotion,omitempty"`
}

// driftItem is one deployed (environment, release) pair as the drift view
// answers it.
type driftItem struct {
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Release     string `json:"release"`
	Artifact    string `json:"artifact,omitempty"`
	// Status is compliant, waived, newly-failing, waived-at-promotion or
	// not-evaluated.
	Status       string     `json:"status"`
	Verdict      string     `json:"verdict,omitempty"`
	ScannedAt    *time.Time `json:"scannedAt,omitempty"`
	DataSnapshot string     `json:"dataSnapshot,omitempty"`
	Findings     int32      `json:"findings,omitempty"`
	DecisionID   string     `json:"decisionID,omitempty"`
	// ScanFailed is why the most recent scan attempt did not run, where it did
	// not. A row carrying it is answering with something older than the
	// failure, whatever its verdict says.
	ScanFailed      string      `json:"scanFailed,omitempty"`
	PromotedVerdict string      `json:"promotedVerdict,omitempty"`
	PromotedAt      *time.Time  `json:"promotedAt,omitempty"`
	Rules           []driftRule `json:"rules,omitempty"`
	Message         string      `json:"message,omitempty"`
}

// drift is `GET /compliance/drift`: what is running right now that no longer
// meets its environment's bar.
type drift struct {
	GeneratedAt time.Time `json:"generatedAt"`
	// Rescanning says whether the continuous re-evaluation pass is running at
	// all. An empty answer means two different things depending on it.
	Rescanning bool           `json:"rescanning"`
	Message    string         `json:"message,omitempty"`
	Drifting   int            `json:"drifting"`
	Items      []driftItem    `json:"items"`
	Counts     map[string]int `json:"counts,omitempty"`
}

// criticalityEnvironment is one environment under a designated function, with
// the designation that actually applies to it — its own, or its project's
// where production declares none, which `inherited` names.
type criticalityEnvironment struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Criticality string   `json:"criticality"`
	RTO         string   `json:"rto,omitempty"`
	RPO         string   `json:"rpo,omitempty"`
	Inherited   []string `json:"inherited,omitempty"`
	URL         string   `json:"url,omitempty"`
	Release     string   `json:"release,omitempty"`
	Image       string   `json:"image,omitempty"`
	Domains     []string `json:"domains,omitempty"`
}

// criticalityClaim is one provisioned resource, with the third party behind it.
type criticalityClaim struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Connection string `json:"connection,omitempty"`
	Provider   string `json:"provider,omitempty"`
	Phase      string `json:"phase,omitempty"`
	DataClass  string `json:"dataClass"`
	Residency  string `json:"residency"`
}

// criticalityConnection is one third-party relationship, and what for.
type criticalityConnection struct {
	Name     string   `json:"name"`
	Provider string   `json:"provider"`
	UsedFor  []string `json:"usedFor"`
}

// criticalityFunction is one designated function and everything supporting it.
type criticalityFunction struct {
	Project      string                   `json:"project"`
	Criticality  string                   `json:"criticality"`
	RTO          string                   `json:"rto,omitempty"`
	RPO          string                   `json:"rpo,omitempty"`
	Environments []criticalityEnvironment `json:"environments"`
	Claims       []criticalityClaim       `json:"claims"`
	Connections  []criticalityConnection  `json:"connections"`
	ThirdParties []string                 `json:"thirdParties"`
}

// criticalityMap is `GET /compliance/criticality`.
type criticalityMap struct {
	GeneratedAt time.Time             `json:"generatedAt"`
	Minimum     string                `json:"minimum,omitempty"`
	Functions   []criticalityFunction `json:"functions"`
	// Undesignated is how many visible projects nobody has designated — the
	// number that says whether a short map is a small estate or an unfinished
	// designation exercise.
	Undesignated int    `json:"undesignated"`
	Depth        string `json:"depth"`
}

// criticalityDependent is one environment that would be affected.
type criticalityDependent struct {
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Type        string   `json:"type"`
	Criticality string   `json:"criticality"`
	RTO         string   `json:"rto,omitempty"`
	RPO         string   `json:"rpo,omitempty"`
	Inherited   []string `json:"inherited,omitempty"`
	Through     []string `json:"through"`
}

// criticalitySubject names what a reverse query was asked about.
type criticalitySubject struct {
	Kind        string   `json:"kind"`
	Name        string   `json:"name"`
	Provider    string   `json:"provider,omitempty"`
	Connections []string `json:"connections,omitempty"`
}

// dependents is `GET /compliance/dependents`: what breaks without one third
// party.
type dependents struct {
	GeneratedAt time.Time              `json:"generatedAt"`
	Subject     criticalitySubject     `json:"subject"`
	Affected    []criticalityDependent `json:"affected"`
	Counts      map[string]int         `json:"counts"`
	TightestRTO string                 `json:"tightestRTO,omitempty"`
	Depth       string                 `json:"depth"`
}

// exception is one break-glass grant as the register serves it: who asked,
// who approved, what it waives, until when, and what became of it. Phase is
// judged against the clock server-side, so Expired here means expired now.
type exception struct {
	Name        string   `json:"name"`
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Release     string   `json:"release,omitempty"`
	RuleIDs     []string `json:"ruleIDs"`
	Reason      string   `json:"reason"`
	RequestedBy string   `json:"requestedBy"`
	ApprovedBy  string   `json:"approvedBy"`
	IncidentRef string   `json:"incidentRef,omitempty"`

	ExpiresAt    time.Time `json:"expiresAt"`
	AutoRollback bool      `json:"autoRollback"`

	Phase      string     `json:"phase"`
	UsedBy     []string   `json:"usedBy,omitempty"`
	ResolvedBy string     `json:"resolvedBy,omitempty"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
}

// replayVerdict is the original decision's half of a replay answer.
type replayVerdict struct {
	Verdict string `json:"verdict"`
}

// replayOutcome is the re-evaluation's half: what the same bundle said about
// the same input this time, and what fired.
type replayOutcome struct {
	Verdict string      `json:"verdict"`
	Fired   []firedRule `json:"fired,omitempty"`
}

// decisionReplay is `POST /decisions/{id}/replay`: both verdicts side by
// side, and the one bit the endpoint exists for.
type decisionReplay struct {
	Original replayVerdict `json:"original"`
	Replay   replayOutcome `json:"replay"`
	Match    bool          `json:"match"`
	Decision string        `json:"decision"`
}

// terminal reports whether a build has stopped moving, whichever way it went
// — a skipped build included: nothing was built, and nothing is going to be.
func (b build) terminal() bool {
	switch b.Phase {
	case phaseSucceeded, phaseFailed, phaseCancelled, phaseSkipped:
		return true
	default:
		return false
	}
}

// promotion is one request to move a release into an environment, with what
// became of it. Phase is Pending, Evaluating, Allowed, AllowedWithException,
// Blocked, Applied or Failed; a Blocked one names the unmet rules by their
// stable ids, and decisionID leads to the stored decision behind the verdict.
type promotion struct {
	Name        string     `json:"name"`
	Project     string     `json:"project"`
	Environment string     `json:"environment"`
	Release     string     `json:"release"`
	RequestedBy string     `json:"requestedBy"`
	Trigger     string     `json:"trigger"`
	Reason      string     `json:"reason,omitempty"`
	Phase       string     `json:"phase"`
	Verdict     string     `json:"verdict,omitempty"`
	DecisionID  string     `json:"decisionID,omitempty"`
	UnmetRules  []string   `json:"unmetRules,omitempty"`
	Message     string     `json:"message,omitempty"`
	EvaluatedAt *time.Time `json:"evaluatedAt,omitempty"`
	AppliedAt   *time.Time `json:"appliedAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
}

// release is `GET /releases/{name}`: an immutable snapshot of an image and the
// configuration it runs with, which is what makes a rollback a pointer move.
type release struct {
	Name         string    `json:"name"`
	Project      string    `json:"project"`
	Build        string    `json:"build"`
	Image        string    `json:"image"`
	Environments []string  `json:"environments,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
	// Git is the commit this release froze, on the single release read alone
	// — answering it means reading the build behind the release (#435).
	Git *revision `json:"git,omitempty"`
}

// configDiff is what a move between two releases would change: the answer to
// GET /releases/{name}/config-diff?against=. `Release` is where the
// environment is going, `Against` where it is now.
//
// **There are no values in it, and there cannot be.** The API never reads an
// environment variable's value back, so the comparison is made on the server
// and only its verdict travels — `changed`, never what it changed to. That is
// what lets `kitchen rollback` say what a move would do without the platform
// first handing a terminal every literal the project ever set.
type configDiff struct {
	Release   string           `json:"release"`
	Against   string           `json:"against"`
	Project   string           `json:"project"`
	Variables []variableChange `json:"variables"`
	Runtime   []fieldChange    `json:"runtime"`
	Processes []processChange  `json:"processes"`
}

// variableChange is one environment variable across the two snapshots.
// `Change` is one of added, removed, changed, unchanged; `Source` and
// `AgainstSource` say where the value comes from on each side — value, secret
// or claim — which is the change no comparison of values would explain.
type variableChange struct {
	Name          string  `json:"name"`
	Change        string  `json:"change"`
	Source        string  `json:"source,omitempty"`
	AgainstSource string  `json:"againstSource,omitempty"`
	Ref           *keyRef `json:"ref,omitempty"`
	AgainstRef    *keyRef `json:"againstRef,omitempty"`
	// PreviewOnly marks a change confined to the preview override: the two
	// releases agree about what every environment but a preview runs with.
	PreviewOnly bool `json:"previewOnly,omitempty"`
	// OnlyIn names the environments the change is confined to, where the two
	// releases agree about every other one.
	OnlyIn []string `json:"onlyIn,omitempty"`
}

// fieldChange is one runtime field, with both values: a port, a replica count
// and a compute request are project settings a viewer already reads, so unlike
// a variable they are reported as themselves.
type fieldChange struct {
	Field   string `json:"field"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Changed bool   `json:"changed"`
}

// processChange is one worker or scheduled job across the two snapshots.
type processChange struct {
	Name     string `json:"name"`
	Change   string `json:"change"`
	Type     string `json:"type,omitempty"`
	Schedule string `json:"schedule,omitempty"`
}

// preview is the pull request a preview environment belongs to.
type preview struct {
	PullRequest int32  `json:"pullRequest"`
	Branch      string `json:"branch"`
	// PullRequestURL and BranchURL are where that request and its branch are
	// on the provider's own site (#435).
	PullRequestURL string `json:"pullRequestUrl,omitempty"`
	BranchURL      string `json:"branchUrl,omitempty"`
}

// releaseHistory is one stint of a release being current on an environment:
// what it was, when it held it, how it stopped and who moved it. It is what
// `kitchen rollback` reads to know what "the previous release" means.
type releaseHistory struct {
	Release string    `json:"release"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Reason  string    `json:"reason"`
	By      string    `json:"by,omitempty"`
}

// environment is `GET /environments/{name}`. Phase is one of Pending,
// Deploying, Live, Degraded, Terminating or Paused.
type environment struct {
	Name            string `json:"name"`
	Project         string `json:"project"`
	Type            string `json:"type"`
	Release         string `json:"release"`
	ObservedRelease string `json:"observedRelease,omitempty"`
	Phase           string `json:"phase,omitempty"`
	URL             string `json:"url,omitempty"`
	// Exposure is the project's, mirrored onto every environment of it: an
	// environment with no URL is either one of an internal project or one
	// waiting on a route, and only the second is worth looking into.
	Exposure string   `json:"exposure,omitempty"`
	Preview  *preview `json:"preview,omitempty"`
	// Git is the commit this environment is currently running, on the single
	// environment read alone (#435).
	Git        *revision        `json:"git,omitempty"`
	History    []releaseHistory `json:"history,omitempty"`
	CreatedAt  time.Time        `json:"createdAt"`
	Conditions []condition      `json:"conditions,omitempty"`
	// Paused is a preview taken off the air without being torn down (#656):
	// why (`Stale`, the platform's sweep, or `Requested`), by whom and when.
	Paused *pause `json:"paused,omitempty"`
}

// pause is a paused preview's pause.
type pause struct {
	Reason string    `json:"reason"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at"`
}

// The two conditions a followed deploy reads an environment's phase through,
// and the reasons that mean the platform has not finished with it. Both are
// the operator's own words — a CLI that spelled them differently would be a
// second vocabulary for the same states.
const (
	condDeployTasks = "DeployTasksComplete"
	condReady       = "Ready"

	// reasonTaskRunning and reasonPreviousRunActive are the two reasons that
	// say a deploy task is still going. Neither is Degraded today — the
	// reconciler calls that Deploying — which is exactly why they are read
	// rather than assumed: a Degraded that says it is still working is
	// waited on, not reported.
	reasonTaskRunning       = "TaskRunning"
	reasonPreviousRunActive = "PreviousRunActive"
)

// deployInFlight reports whether anything on this environment says the
// platform is still working on the release it holds.
func (e *environment) deployInFlight() bool {
	for _, c := range e.Conditions {
		if c.Reason == reasonTaskRunning || c.Reason == reasonPreviousRunActive {
			return true
		}
	}
	return false
}

// degradedReason is why the environment is not ready, in the platform's own
// sentence — the deploy-task condition first, since for the case that stops a
// deploy dead it names the task, its run and what the run said.
func (e *environment) degradedReason() string {
	for _, wanted := range []string{condDeployTasks, condReady} {
		for _, c := range e.Conditions {
			if c.Type == wanted && c.Status == "False" && c.Message != "" {
				return c.Message
			}
		}
	}
	return ""
}

// process is one of a project's workers or scheduled jobs, as one environment
// is running it.
// processBuild is one workload's own build: which directory of the repository
// it is, and how the image comes out of it.
type processBuild struct {
	Strategy       string `json:"strategy"`
	DockerfilePath string `json:"dockerfilePath,omitempty"`
	// DockerfileTarget is the stage of that Dockerfile this workload ships,
	// absent where it names none and the project's own stage stands in.
	DockerfileTarget string `json:"dockerfileTarget,omitempty"`
	RootDirectory    string `json:"rootDirectory,omitempty"`
}

// imageSource is an image this platform did not build, as a workload or a
// project declares it. The credential is a Connection's name and never the
// credential itself — no read on this API answers one.
type imageSource struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Connection string `json:"connection,omitempty"`
	// Reference is the two of them as one string, derived by the platform so
	// that this CLI and the dashboard cannot spell it differently.
	Reference string `json:"reference,omitempty"`
}

// processHealth is a workload's health check with its timings resolved. It is
// read to be shown and to be sent back unchanged: `processes set` rewrites one
// workload of a list and returns the rest as they came.
type processHealth struct {
	Path                    string `json:"path,omitempty"`
	Port                    int32  `json:"port,omitempty"`
	PeriodSeconds           int32  `json:"periodSeconds,omitempty"`
	TimeoutSeconds          int32  `json:"timeoutSeconds,omitempty"`
	FailureThreshold        int32  `json:"failureThreshold,omitempty"`
	StartupFailureThreshold int32  `json:"startupFailureThreshold,omitempty"`
}

// securityWrite is a security posture as a settings PATCH takes it: the eight
// fields somebody declares, and none of the three the platform derives.
type securityWrite struct {
	RunAsNonRoot             bool     `json:"runAsNonRoot,omitempty"`
	RunAsUser                int64    `json:"runAsUser,omitempty"`
	RunAsGroup               int64    `json:"runAsGroup,omitempty"`
	FSGroup                  int64    `json:"fsGroup,omitempty"`
	FSGroupChangePolicy      string   `json:"fsGroupChangePolicy,omitempty"`
	ReadOnlyRootFilesystem   bool     `json:"readOnlyRootFilesystem,omitempty"`
	AllowPrivilegeEscalation bool     `json:"allowPrivilegeEscalation,omitempty"`
	DropCapabilities         []string `json:"dropCapabilities,omitempty"`
}

// securityPosture is one read back: the eight declared fields plus what the
// platform fills in — the seccomp profile it applies to everything, the
// posture in words, and, on a workload's *effective* posture, which of the
// fields the workload declared itself rather than inheriting (#399).
type securityPosture struct {
	securityWrite
	SeccompProfile string   `json:"seccompProfile,omitempty"`
	Declared       []string `json:"declared,omitempty"`
	Overrides      []string `json:"overrides,omitempty"`
}

type process struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Command  []string `json:"command,omitempty"`
	Args     []string `json:"args,omitempty"`
	Schedule string   `json:"schedule,omitempty"`
	// ConcurrencyPolicy and Timeout are a scheduled job's; Replicas and
	// ReadyReplicas are a worker's declared and actual counts.
	//
	// Replicas is a pointer because zero is a count somebody chose — a
	// workload declared and parked — and `processes set` sends the list back
	// as it read it.
	ConcurrencyPolicy string `json:"concurrencyPolicy,omitempty"`
	Timeout           string `json:"timeout,omitempty"`
	Replicas          *int32 `json:"replicas,omitempty"`
	ReadyReplicas     int32  `json:"readyReplicas,omitempty"`
	// Singleton is a worker two of which must never run at once: its deploys
	// stop the old pod before starting the new one instead of overlapping the
	// two.
	Singleton bool   `json:"singleton,omitempty"`
	CPU       string `json:"cpu,omitempty"`
	Memory    string `json:"memory,omitempty"`
	Workload  string `json:"workload,omitempty"`
	// Port is a service's listening port and Address is where it answers
	// inside the cluster — `http://<host>:<port>`, the same value its
	// siblings read as KITCHEN_SERVICE_<NAME>. Both are absent on a worker
	// and a scheduled job, which nothing addresses. Neither is a public URL:
	// a service is never published.
	Port    int32  `json:"port,omitempty"`
	Address string `json:"address,omitempty"`
	// Image is what this workload runs when that is not the release's own
	// image, and Build is the build it has of its own. Both are absent for a
	// workload that runs the project's image with another command.
	Image string        `json:"image,omitempty"`
	Build *processBuild `json:"build,omitempty"`
	// ImageSource is what the workload declares when its image is one the
	// platform did not build. `Image` above is what the release resolved that
	// to; the two differ exactly when the tag has moved since.
	ImageSource *imageSource `json:"imageSource,omitempty"`
	// Health is the workload's own health check, absent for one that declared
	// none — a worker is probed only where it asked to be.
	Health *processHealth `json:"health,omitempty"`
	// Security is what this workload *declared* about its security posture,
	// absent where it declared nothing and inherits the project's whole.
	// EffectiveSecurity is what it actually runs under — the project's with
	// this merged over it field by field — and its `overrides` name which
	// fields came from the workload.
	//
	// The declaration is what `processes set` sends back: writing the
	// effective posture would copy the project's onto every workload, and
	// four copies of one declaration stop moving when the project's does.
	Security          *securityPosture `json:"security,omitempty"`
	EffectiveSecurity *securityPosture `json:"effectiveSecurity,omitempty"`
	// Previews is what the workload *declared* about preview environments,
	// absent where it declared nothing and takes its type's default: off for a
	// worker and a scheduled job, on for a service and a task. What this
	// environment does with it is Suspended below.
	Previews *bool `json:"previews,omitempty"`
	// Init is what this workload prepares inside the volumes it mounts before
	// it starts: directories that have to exist, and configuration files
	// seeded in once (#348). No flag of `processes set` writes it — it is a
	// nested list of typed steps, and `kitchen api` is where the whole
	// declaration is written, the way `runtime.security` is. It is read and
	// carried here so that editing another field of a workload does not take
	// it away, which is the same bargain Replicas being a pointer makes.
	Init []volumeInit `json:"init,omitempty"`
	// Suspended is a process this environment declares and does not run: a
	// preview whose process was not opted in. Reason says so in a sentence.
	Suspended bool   `json:"suspended,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Active    int32  `json:"active,omitempty"`
	// LastRun and LastFailure are a scheduled job's or a deploy task's. The
	// failure is kept until a later failure replaces it, never until a
	// success does.
	LastRun     *processRun `json:"lastRun,omitempty"`
	LastFailure *processRun `json:"lastFailure,omitempty"`
	// Deploy is what a deploy task is doing to the deploy it belongs to:
	// pending, running, complete or failed. Absent on every other type of
	// workload. `failed` is a release that did not land — what was serving
	// before it still is.
	Deploy string `json:"deploy,omitempty"`
	// Healthy is the platform's own verdict — a worker with no ready replica,
	// a schedule whose last run failed, a deploy task that failed — so that
	// this CLI and the dashboard cannot disagree about what red means.
	Healthy bool `json:"healthy"`
}

// processWrite is one workload as the settings PATCH takes it, which is not
// quite how one reads back: the view carries what the platform resolved and
// what the environment is doing, and the route refuses a field it has never
// heard of. So the two are separate types and [declaredProcessWrites] is the
// one conversion between them.
type processWrite struct {
	Name              string         `json:"name"`
	Type              string         `json:"type"`
	Command           []string       `json:"command,omitempty"`
	Args              []string       `json:"args,omitempty"`
	Port              int32          `json:"port,omitempty"`
	Build             *processBuild  `json:"build,omitempty"`
	Image             *imageWrite    `json:"image,omitempty"`
	Replicas          *int32         `json:"replicas,omitempty"`
	Singleton         bool           `json:"singleton,omitempty"`
	CPU               string         `json:"cpu,omitempty"`
	Memory            string         `json:"memory,omitempty"`
	Schedule          string         `json:"schedule,omitempty"`
	ConcurrencyPolicy string         `json:"concurrencyPolicy,omitempty"`
	Timeout           string         `json:"timeout,omitempty"`
	Previews          *bool          `json:"previews,omitempty"`
	Health            *processHealth `json:"health,omitempty"`
	// Security is this workload's own posture, merged over the project's
	// field by field. It travels on every write for the reason a parked
	// workload's `replicas: 0` does: the route replaces the whole list, so a
	// declaration this command is not changing has to go back as it came.
	Security *securityWrite `json:"security,omitempty"`
	Init     []volumeInit   `json:"init,omitempty"`
}

// volumeInit is what one workload prepares inside one of the volumes it
// mounts, before its own container starts. It reads and writes with the same
// shape, because nothing about it is resolved by the platform: the steps are
// the project's declaration, verbatim.
type volumeInit struct {
	Volume      string                `json:"volume"`
	Directories []volumeInitDirectory `json:"directories,omitempty"`
	Seed        []volumeInitSeed      `json:"seed,omitempty"`
}

// volumeInitDirectory is one directory created if it is absent.
type volumeInitDirectory struct {
	Path string `json:"path"`
	// Mode is octal as a string — "0750" — because the number is octal and
	// JSON's is not.
	Mode string `json:"mode,omitempty"`
}

// volumeInitSeed is one configuration file copied in, and only where the
// destination does not exist.
type volumeInitSeed struct {
	File string `json:"file"`
	Path string `json:"path"`
	Mode string `json:"mode,omitempty"`
}

// imageWrite is a vendored image as the route takes it. It is imageSource
// without the derived `reference`, which the platform composes and would
// refuse to be told.
type imageWrite struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Connection string `json:"connection,omitempty"`
}

// declaredProcessWrites is the project's declared list as the route takes it
// back. It is what makes a one-workload change possible against a route that
// replaces the whole list: everything this command is not touching goes back
// exactly as it was read.
func declaredProcessWrites(declared []process) []processWrite {
	writes := make([]processWrite, 0, len(declared))
	for _, workload := range declared {
		write := processWrite{
			Name:              workload.Name,
			Type:              workload.Type,
			Command:           workload.Command,
			Args:              workload.Args,
			Port:              workload.Port,
			Build:             workload.Build,
			Replicas:          workload.Replicas,
			Singleton:         workload.Singleton,
			CPU:               workload.CPU,
			Memory:            workload.Memory,
			Schedule:          workload.Schedule,
			ConcurrencyPolicy: workload.ConcurrencyPolicy,
			Timeout:           workload.Timeout,
			Previews:          workload.Previews,
			Health:            workload.Health,
			// Carried back untouched. No flag writes it, and a command that
			// dropped it would silently un-declare a workload's volume
			// preparation every time somebody changed its replica count.
			Init: workload.Init,
		}
		if declared := workload.Security; declared != nil {
			// The declaration, never the effective posture: the eight fields
			// this workload asked for, sent back exactly as they were read.
			posture := declared.securityWrite
			write.Security = &posture
		}
		if source := workload.ImageSource; source != nil {
			write.Image = &imageWrite{
				Repository: source.Repository,
				Tag:        source.Tag,
				Digest:     source.Digest,
				Connection: source.Connection,
			}
		}
		writes = append(writes, write)
	}
	return writes
}

// processRun is one firing of a scheduled job, or a deploy task's one run per
// deploy.
type processRun struct {
	Name            string     `json:"name"`
	Phase           string     `json:"phase"`
	StartedAt       *time.Time `json:"startedAt,omitempty"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
	DurationSeconds *float64   `json:"durationSeconds,omitempty"`
	Message         string     `json:"message,omitempty"`
	// Reason is what ended the run in one word — `StartError`,
	// `ImagePullBackOff`, `OOMKilled`, `Error`, `DeadlineExceeded`,
	// `BackoffLimitExceeded`. It is what separates four failures that read
	// identically without it, and it is a column of its own for that reason.
	Reason string `json:"reason,omitempty"`
	// ExitCode is what the container exited with, where that could be read.
	ExitCode *int32 `json:"exitCode,omitempty"`
	// Refused is a run that never started at all, which is the one fact a
	// reader has to have before `kitchen logs --run` returns nothing: there
	// is no output, because nothing printed any.
	Refused bool `json:"refused,omitempty"`
}

// failure is what a run has to say for itself, as one line: its reason and
// the sentence behind it, or the exit status where there was no sentence.
func (r processRun) failure() string {
	if r.Message != "" {
		return r.Message
	}
	if r.Reason == "" {
		return ""
	}
	if r.ExitCode == nil {
		return r.Reason
	}
	return r.Reason + " (exit code " + strconv.FormatInt(int64(*r.ExitCode), 10) + ")"
}

// logLine is one line out of the telemetry store, from a build or from
// something running.
type logLine struct {
	Timestamp   time.Time `json:"timestamp"`
	Source      string    `json:"source"`
	Project     string    `json:"project,omitempty"`
	Environment string    `json:"environment,omitempty"`
	Build       string    `json:"build,omitempty"`
	// Run is the Job the line's pod belongs to: one firing of a scheduled
	// job, or — on a build line — the Job of one workload of a commit that
	// built several images. It is what tells those apart, so it travels
	// through `--json` rather than being dropped on the way.
	Run       string            `json:"run,omitempty"`
	Pod       string            `json:"pod,omitempty"`
	Container string            `json:"container,omitempty"`
	Stream    string            `json:"stream,omitempty"`
	Level     string            `json:"level,omitempty"`
	Message   string            `json:"message"`
	TraceID   string            `json:"traceId,omitempty"`
	SpanID    string            `json:"spanId,omitempty"`
	Fields    map[string]string `json:"fields,omitempty"`
}

// The phase words, spelled once. They are the platform's, from
// api/v1alpha1 — a CLI that invented its own would be a second vocabulary for
// the same states.
const (
	phaseSucceeded = "Succeeded"
	phaseFailed    = "Failed"
	phaseCancelled = "Cancelled"
	// phaseSkipped is a commit the platform read and had nothing to build
	// for: its source under the project's root directory was byte-identical
	// to the last build's (#500).
	phaseSkipped  = "Skipped"
	phaseLive     = "Live"
	phaseDegraded = "Degraded"
)

// detectTarget is the preflight's request: POST /connections/{name}/detect. It
// asks the question a project carries the answers to, at the one moment a wrong
// root directory is still free to correct.
type detectTarget struct {
	Repo           string `json:"repo"`
	Ref            string `json:"ref,omitempty"`
	RootDirectory  string `json:"rootDirectory,omitempty"`
	DockerfilePath string `json:"dockerfilePath,omitempty"`
}

// exposureInternal is a project published nowhere: the one value of the
// project's `exposure` the CLI has anything to say about, since the other is
// every project that ever existed.
const exposureInternal = "internal"

// newProject is POST /projects. Previews is a pointer so that not passing
// --previews leaves the platform's default alone rather than turning them off.
type newProject struct {
	Name             string `json:"name"`
	Repo             string `json:"repo"`
	Connection       string `json:"connection"`
	Registry         string `json:"registry"`
	ProductionBranch string `json:"productionBranch,omitempty"`
	Previews         *bool  `json:"previews,omitempty"`
	// Exposure is "internal" for a project nothing outside the cluster
	// reaches, and empty for the platform's default, which is public.
	Exposure       string `json:"exposure,omitempty"`
	RootDirectory  string `json:"rootDirectory,omitempty"`
	DockerfilePath string `json:"dockerfilePath,omitempty"`
	// DockerfileTarget is the stage of a multi-stage Dockerfile to ship, sent
	// with the project for the reason the two paths are: creating one starts
	// a build, and a build that shipped the wrong stage reports success.
	DockerfileTarget string `json:"dockerfileTarget,omitempty"`
	// What the institution declares about the project: the class of data it
	// handles, how much its function matters, and the tolerances that go with
	// a designation.
	//
	// They are pointers because the API reads the three states a plain string
	// cannot carry: absent is the caller saying nothing, the empty string is
	// "unclassified" and "undesignated" — an answer somebody gave, recorded as
	// one — and a word is the designation. Kitchen decides none of them and
	// defaults none of them, which is why the flags have no defaults either.
	DataClass   *string `json:"dataClass,omitempty"`
	Criticality *string `json:"criticality,omitempty"`
	RTO         *string `json:"rto,omitempty"`
	RPO         *string `json:"rpo,omitempty"`
}

// envVarWrite is one variable on the way *in*, which is the only direction a
// value ever travels.
//
// Value and PreviewValue are pointers because the API distinguishes three
// things a request can say about a value and a plain string can only say two:
// a field left out keeps the value the variable already has (so the CLI can
// send the whole list back without ever having read one), an empty string
// clears it, and a string sets it.
type envVarWrite struct {
	Name         string  `json:"name"`
	Value        *string `json:"value,omitempty"`
	PreviewValue *string `json:"previewValue,omitempty"`
	FromSecret   *keyRef `json:"fromSecret,omitempty"`
	FromClaim    *keyRef `json:"fromClaim,omitempty"`
	// Environments left out keeps every entry the variable has; a list
	// replaces them, and an entry in it that is a name alone is kept as it is.
	Environments *[]environmentEnvVarWrite `json:"environments,omitempty"`
}

// environmentEnvVarWrite is one environment's entry on the way in.
type environmentEnvVarWrite struct {
	Name       string  `json:"name"`
	Value      *string `json:"value,omitempty"`
	FromSecret *keyRef `json:"fromSecret,omitempty"`
	FromClaim  *keyRef `json:"fromClaim,omitempty"`
}

// decodeJSON reads one of the platform's payloads, failing in the CLI's own
// shape rather than in encoding/json's.
func decodeJSON(payload []byte, into any) error {
	if err := json.Unmarshal(payload, into); err != nil {
		return failf(codeFailed, "the platform sent something that is not the expected JSON: %v", err)
	}
	return nil
}

// The calls. One method per endpoint the CLI uses, so that the list of what
// this client touches is a list of methods rather than a search for string
// literals — and so `kitchen schema`'s `calls` for each command can be checked
// against something.

func (c *client) me(ctx context.Context) (*account, error) {
	answer := &account{}
	return answer, c.do(ctx, "reading who you are", http.MethodGet, "/me", nil, nil, answer)
}

// personalKeys lists the calling account's own keys (#593). There is no read
// that answers a value, here or anywhere else on this API — and no write:
// issuing one needs a browser sign-in, which is a token this CLI cannot hold
// (cmd_keys.go says why that is the rule rather than a gap).
func (c *client) personalKeys(ctx context.Context) ([]personalKey, error) {
	answer := &list[personalKey]{}
	err := c.do(ctx, "listing your personal keys", http.MethodGet, "/me/keys", nil, nil, answer)
	return answer.Items, err
}

// revokePersonalKey takes one back. A key may revoke itself, which is what
// should happen the moment one leaks.
func (c *client) revokePersonalKey(ctx context.Context, name string) error {
	return c.do(ctx, "revoking the personal key "+name, http.MethodDelete,
		"/me/keys/"+url.PathEscape(name), nil, nil, nil)
}

func (c *client) projects(ctx context.Context) ([]project, error) {
	answer := &list[project]{}
	err := c.do(ctx, "listing projects", http.MethodGet, "/projects", nil, nil, answer)
	return answer.Items, err
}

func (c *client) project(ctx context.Context, name string) (*project, error) {
	answer := &project{}
	return answer, c.do(ctx, "reading the project "+name, http.MethodGet, "/projects/"+name, nil, nil, answer)
}

func (c *client) connections(ctx context.Context) ([]connection, error) {
	answer := &list[connection]{}
	err := c.do(ctx, "listing connections", http.MethodGet, "/connections", nil, nil, answer)
	return answer.Items, err
}

// detect asks what the platform makes of a repository, before there is a
// project to ask about. It is the create flow's preflight, and the answer is
// advice: a repository the platform has no framework for is still one a
// project can be created from.
func (c *client) detect(ctx context.Context, conn string, target detectTarget) (*detection, error) {
	answer := &detection{}
	err := c.do(ctx, "reading what "+target.Repo+" looks like",
		http.MethodPost, "/connections/"+conn+"/detect", nil, target, answer)
	return answer, err
}

// createProject is the create. The build context travels with it rather than
// after it, because creating a project starts a build straight away — a root
// directory corrected by a later PATCH is corrected one failed build too late.
func (c *client) createProject(ctx context.Context, body newProject) (*project, error) {
	answer := &project{}
	return answer, c.do(ctx, "creating the project "+body.Name,
		http.MethodPost, "/projects", nil, body, answer)
}

// setEnv replaces a project's whole variable list. The API keeps the value of
// any variable this body leaves a `value` off, which is what lets the CLI send
// the list back without ever having read a value.
// setProcesses replaces the project's declared workload list. The route
// replaces it wholesale, which is why the caller sends every workload back and
// not only the one it changed.
func (c *client) setProcesses(ctx context.Context, name string, processes []processWrite) (*project, error) {
	answer := &project{}
	body := map[string]any{"processes": processes}
	return answer, c.do(ctx, "changing "+name+"'s workloads",
		http.MethodPatch, "/projects/"+name, nil, body, answer)
}

// projectEnv reads a project's variables *with* their literal values — the one
// route on this API that answers a stored value, and a developer's rather than
// a viewer's for that reason. A `fromSecret` or a `fromClaim` still comes back
// as the reference it names: what a variable points at is not read.
func (c *client) projectEnv(ctx context.Context, name string) ([]envVar, error) {
	answer := &list[envVar]{}
	err := c.do(ctx, "reading "+name+"'s environment variable values", http.MethodGet,
		"/projects/"+name+"/env", nil, nil, answer)
	return answer.Items, err
}

func (c *client) setEnv(ctx context.Context, name string, env []envVarWrite) (*project, error) {
	answer := &project{}
	body := map[string]any{"env": env}
	return answer, c.do(ctx, "changing "+name+"'s environment variables",
		http.MethodPatch, "/projects/"+name+"/env", nil, body, answer)
}

// setFiles replaces a project's whole configuration file list. The API keeps
// the content of any file this body leaves a `content` off, which is what lets
// the CLI send the list back without ever having read a secret file's.
func (c *client) setFiles(ctx context.Context, name string, files []fileWrite) (*project, error) {
	answer := &project{}
	body := map[string]any{"files": files}
	return answer, c.do(ctx, "changing "+name+"'s configuration files",
		http.MethodPatch, "/projects/"+name, nil, body, answer)
}

// setProjectFile writes the content of a secret configuration file. The
// content travels one way: the answer is the declaration and a digest.
func (c *client) setProjectFile(ctx context.Context, project, name, content string) (*configFile, error) {
	answer := &configFile{}
	return answer, c.do(ctx, "setting the content of the file "+name+" on "+project, http.MethodPut,
		"/projects/"+project+"/files/"+url.PathEscape(name), nil,
		map[string]string{"content": content}, answer)
}

// projectSecrets lists a project's own secrets by name. There is no read that
// answers a value, here or anywhere else on this API.
func (c *client) projectSecrets(ctx context.Context, project string) ([]projectSecret, error) {
	answer := &list[projectSecret]{}
	err := c.do(ctx, "listing "+project+"'s secrets", http.MethodGet,
		"/projects/"+project+"/secrets", nil, nil, answer)
	return answer.Items, err
}

// setProjectSecret sets a secret, or replaces the value of one already there.
// The value travels one way: the answer is the name and the reference.
func (c *client) setProjectSecret(ctx context.Context, project, name, value string) (*projectSecret, error) {
	answer := &projectSecret{}
	return answer, c.do(ctx, "setting the secret "+name+" on "+project, http.MethodPut,
		"/projects/"+project+"/secrets/"+url.PathEscape(name), nil,
		map[string]string{"value": value}, answer)
}

func (c *client) deleteProjectSecret(ctx context.Context, project, name string) error {
	return c.do(ctx, "deleting the secret "+name+" from "+project, http.MethodDelete,
		"/projects/"+project+"/secrets/"+url.PathEscape(name), nil, nil, nil)
}

func (c *client) projectBuilds(ctx context.Context, name string) ([]build, error) {
	answer := &list[build]{}
	err := c.do(ctx, "listing "+name+"'s builds", http.MethodGet, "/projects/"+name+"/builds", nil, nil, answer)
	return answer.Items, err
}

// buildAttestations reads what is attached to one image of a unit. An empty
// workload is the project's own image, which is the only image a
// single-workload project has and what this read has always answered.
func (c *client) buildAttestations(
	ctx context.Context, name, workload string,
) (*evidenceSet, error) {
	answer := &evidenceSet{}
	err := c.do(ctx, "reading "+name+"'s evidence",
		http.MethodGet, "/builds/"+name+"/attestations", workloadQuery(workload), nil, answer)
	return answer, err
}

// workloadQuery is the `?workload=` the evidence reads take, or nothing at
// all for the project's own image — so a single-workload project's request is
// character for character the one it always sent.
func workloadQuery(workload string) url.Values {
	if workload == "" {
		return nil
	}
	return url.Values{"workload": []string{workload}}
}

func (c *client) projectReleases(ctx context.Context, name string) ([]release, error) {
	answer := &list[release]{}
	err := c.do(ctx, "listing "+name+"'s releases", http.MethodGet, "/projects/"+name+"/releases", nil, nil, answer)
	return answer.Items, err
}

func (c *client) projectEnvironments(ctx context.Context, name string) ([]environment, error) {
	answer := &list[environment]{}
	err := c.do(ctx, "listing "+name+"'s environments",
		http.MethodGet, "/projects/"+name+"/environments", nil, nil, answer)
	return answer.Items, err
}

// declareEnvironment creates an environment of a project before anything has
// deployed into it. Only the name is sent: the type is derived from the
// project's promotion pipeline — and refused rather than corrected where a
// client disagrees with it — and what the environment demands is its owners'
// declaration, which an environment that does not exist yet has nobody for.
func (c *client) declareEnvironment(
	ctx context.Context, project, name, policyEnvironment string,
) (*environment, error) {
	body := map[string]string{"name": name}
	if policyEnvironment != "" {
		body["policyEnvironment"] = policyEnvironment
	}
	answer := &environment{}
	err := c.do(ctx, "declaring environment "+name,
		http.MethodPost, "/projects/"+project+"/environments", nil,
		body, answer)
	return answer, err
}

func (c *client) environmentProcesses(ctx context.Context, name string) ([]process, error) {
	answer := &list[process]{}
	err := c.do(ctx, "listing "+name+"'s processes",
		http.MethodGet, "/environments/"+name+"/processes", nil, nil, answer)
	if answer.Items == nil {
		answer.Items = []process{}
	}
	return answer.Items, err
}

func (c *client) processRuns(ctx context.Context, environment, name string) ([]processRun, error) {
	answer := &list[processRun]{}
	err := c.do(ctx, "listing "+name+"'s runs",
		http.MethodGet, "/environments/"+environment+"/processes/"+name+"/runs", nil, nil, answer)
	if answer.Items == nil {
		answer.Items = []processRun{}
	}
	return answer.Items, err
}

// startProcessRun runs a scheduled job now. The body is empty on purpose:
// nothing about the run is the caller's to choose — it is a copy of what the
// schedule would have run.
func (c *client) startProcessRun(ctx context.Context, environment, name string) (*processRun, error) {
	answer := &processRun{}
	err := c.do(ctx, "running "+name,
		http.MethodPost, "/environments/"+environment+"/processes/"+name+"/runs", nil, nil, answer)
	return answer, err
}

// startBuild is the deploy. An empty sha rebuilds whatever the project built
// last, which is the rerun-after-a-flake case.
func (c *client) startBuild(ctx context.Context, name, sha, branch string) (*build, error) {
	body := map[string]string{}
	if sha != "" {
		body["sha"] = sha
	}
	if branch != "" {
		body["branch"] = branch
	}
	answer := &build{}
	return answer, c.do(ctx, "starting a build of "+name,
		http.MethodPost, "/projects/"+name+"/builds", nil, body, answer)
}

// submitGate ingests a gate result something else produced. The findings are
// sent as the exact bytes the tool wrote: re-encoding somebody's evidence into
// a shape of this CLI's choosing would be the CLI editing evidence.
func (c *client) submitGate(ctx context.Context, name string, body gateSubmission) (*gateAccepted, error) {
	answer := &gateAccepted{}
	err := c.do(ctx, "submitting a gate result for "+name,
		http.MethodPost, "/builds/"+name+"/gates", nil, body, answer)
	return answer, err
}

// vex reads the artifact's exploitability assertions joined to the findings
// they modify.
func (c *client) vex(ctx context.Context, name, workload string) (*vexAnswer, error) {
	answer := &vexAnswer{}
	return answer, c.do(ctx, "reading the VEX statements on "+name,
		http.MethodGet, "/builds/"+name+"/vex", workloadQuery(workload), nil, answer)
}

// submitVEX attaches an OpenVEX document to the build's artifact.
func (c *client) submitVEX(ctx context.Context, name string, body vexSubmission) (*vexAccepted, error) {
	answer := &vexAccepted{}
	err := c.do(ctx, "submitting a VEX document for "+name,
		http.MethodPost, "/builds/"+name+"/vex", nil, body, answer)
	return answer, err
}

func (c *client) decisions(ctx context.Context, query url.Values) ([]decision, error) {
	answer := &list[decision]{}
	err := c.do(ctx, "listing decisions", http.MethodGet, "/decisions", query, nil, answer)
	return answer.Items, err
}

func (c *client) decision(ctx context.Context, id string) (*decision, error) {
	answer := &decision{}
	return answer, c.do(ctx, "reading the decision "+id, http.MethodGet, "/decisions/"+id, nil, nil, answer)
}

// replayDecision re-evaluates a stored decision from its stored inputs, which
// stores a decision of kind replay in its own right.
func (c *client) replayDecision(ctx context.Context, id string) (*decisionReplay, error) {
	answer := &decisionReplay{}
	return answer, c.do(ctx, "replaying the decision "+id,
		http.MethodPost, "/decisions/"+id+"/replay", nil, nil, answer)
}

// complianceDrift asks what is deployed and no longer compliant.
func (c *client) complianceDrift(ctx context.Context, query url.Values) (*drift, error) {
	answer := &drift{}
	return answer, c.do(ctx, "reading compliance drift",
		http.MethodGet, "/compliance/drift", query, nil, answer)
}

// criticalityMap asks what supports each designated function.
func (c *client) criticalityMap(ctx context.Context, query url.Values) (*criticalityMap, error) {
	answer := &criticalityMap{}
	return answer, c.do(ctx, "reading the criticality map",
		http.MethodGet, "/compliance/criticality", query, nil, answer)
}

// dependents asks what breaks without one connection or one third party.
func (c *client) dependents(ctx context.Context, query url.Values) (*dependents, error) {
	answer := &dependents{}
	return answer, c.do(ctx, "reading what depends on it",
		http.MethodGet, "/compliance/dependents", query, nil, answer)
}

// identity is one account's one role in one place, as the access survey
// reports it: what is held where, when that identity was last recorded doing
// something, and whether anything is still behind it.
type identity struct {
	Subject string `json:"subject"`
	Email   string `json:"email,omitempty"`
	Grant   string `json:"grant"`
	Role    string `json:"role"`

	LastActive *time.Time `json:"lastActive,omitempty"`
	Inactive   bool       `json:"inactive,omitempty"`
	Unknown    bool       `json:"unknown,omitempty"`
	Orphaned   bool       `json:"orphaned,omitempty"`
}

// name is the account as a person reads it: the address where there is one,
// the opaque subject otherwise.
func (i identity) name() string {
	if i.Email != "" {
		return i.Email
	}
	return i.Subject
}

// identitySurvey is who holds what on the platform, whole. DirectoryConsulted
// is load-bearing: false means nothing is claimed about whether a grant
// belongs to anybody, because the identity provider could not be asked.
type identitySurvey struct {
	GeneratedAt        time.Time  `json:"generatedAt"`
	InactivityDays     int32      `json:"inactivityDays"`
	DirectoryConsulted bool       `json:"directoryConsulted"`
	Identities         []identity `json:"identities"`
	Orphans            int        `json:"orphans"`
	Message            string     `json:"message,omitempty"`
}

// accessReviewEntry is one grant inside a recertification cycle, with what
// was decided about it and what became of that decision.
type accessReviewEntry struct {
	Subject string `json:"subject"`
	Email   string `json:"email,omitempty"`
	Grant   string `json:"grant"`
	Role    string `json:"role"`

	Orphaned bool `json:"orphaned,omitempty"`

	Decision   string `json:"decision,omitempty"`
	DecidedBy  string `json:"decidedBy,omitempty"`
	Note       string `json:"note,omitempty"`
	SelfReview bool   `json:"selfReview,omitempty"`

	Applied      bool   `json:"applied,omitempty"`
	ApplyMessage string `json:"applyMessage,omitempty"`
}

// accessReviewArtifact points at the signed record a closed cycle left in the
// store. Message is what to read when a cycle closed without one.
type accessReviewArtifact struct {
	RecordID string     `json:"recordID,omitempty"`
	Subject  string     `json:"subject,omitempty"`
	SignedAt *time.Time `json:"signedAt,omitempty"`
	Message  string     `json:"message,omitempty"`
}

// accessReview is one recertification cycle as the register serves it. Phase
// is judged against the clock server-side, so Overdue here means overdue now.
type accessReview struct {
	Name      string   `json:"name"`
	Scope     string   `json:"scope"`
	Project   string   `json:"project,omitempty"`
	Reviewers []string `json:"reviewers"`
	OpenedBy  string   `json:"openedBy"`
	Reason    string   `json:"reason,omitempty"`

	DueBy    time.Time  `json:"dueBy"`
	ClosedBy string     `json:"closedBy,omitempty"`
	ClosedAt *time.Time `json:"closedAt,omitempty"`

	Phase        string `json:"phase"`
	Pending      int32  `json:"pending"`
	Confirmed    int32  `json:"confirmed"`
	Revoked      int32  `json:"revoked"`
	SelfReviewed int32  `json:"selfReviewed"`
	Orphaned     int32  `json:"orphaned"`

	Entries  []accessReviewEntry   `json:"entries"`
	Artifact *accessReviewArtifact `json:"artifact,omitempty"`
}

func (c *client) identities(ctx context.Context) (*identitySurvey, error) {
	answer := &identitySurvey{}
	return answer, c.do(ctx, "reading who holds what",
		http.MethodGet, "/access/identities", nil, nil, answer)
}

func (c *client) accessReviews(ctx context.Context, query url.Values) ([]accessReview, error) {
	answer := &list[accessReview]{}
	err := c.do(ctx, "listing access recertifications", http.MethodGet, "/access/reviews", query, nil, answer)
	return answer.Items, err
}

func (c *client) accessReview(ctx context.Context, name string) (*accessReview, error) {
	answer := &accessReview{}
	return answer, c.do(ctx, "reading the access recertification "+name,
		http.MethodGet, "/access/reviews/"+name, nil, nil, answer)
}

// retentionClass is one class of what the platform keeps, as the retention
// route answers it: the rule in force, and how far back the class actually
// goes.
type retentionClass struct {
	Class       string     `json:"class"`
	Label       string     `json:"label"`
	Description string     `json:"description"`
	Days        int32      `json:"days"`
	Source      string     `json:"source"`
	Enforced    bool       `json:"enforced"`
	Rows        int64      `json:"rows,omitempty"`
	Oldest      *time.Time `json:"oldest,omitempty"`
	Expired     int64      `json:"expired,omitempty"`
	Removed     int64      `json:"removed,omitempty"`
	Message     string     `json:"message,omitempty"`
}

// retentionOverride is the written decision behind an audit retention under
// the documented floor.
type retentionOverride struct {
	Reason     string `json:"reason"`
	ApprovedBy string `json:"approvedBy"`
}

// retention is the whole model.
type retention struct {
	Classes              []retentionClass   `json:"classes"`
	AuditFloorDays       int32              `json:"auditFloorDays"`
	AuditFloorOverridden bool               `json:"auditFloorOverridden"`
	AuditFloorOverride   *retentionOverride `json:"auditFloorOverride,omitempty"`
	LastSweep            *time.Time         `json:"lastSweep,omitempty"`
	Message              string             `json:"message,omitempty"`
}

// platformRetention asks how long the platform keeps each class.
func (c *client) platformRetention(ctx context.Context) (*retention, error) {
	answer := &retention{}
	return answer, c.do(ctx, "reading the platform's retention",
		http.MethodGet, "/platform/retention", nil, nil, answer)
}

func (c *client) exceptions(ctx context.Context, query url.Values) ([]exception, error) {
	answer := &list[exception]{}
	err := c.do(ctx, "listing exceptions", http.MethodGet, "/exceptions", query, nil, answer)
	return answer.Items, err
}

func (c *client) exception(ctx context.Context, name string) (*exception, error) {
	answer := &exception{}
	return answer, c.do(ctx, "reading the exception "+name, http.MethodGet, "/exceptions/"+name, nil, nil, answer)
}

func (c *client) build(ctx context.Context, name string) (*build, error) {
	answer := &build{}
	return answer, c.do(ctx, "reading the build "+name, http.MethodGet, "/builds/"+name, nil, nil, answer)
}

func (c *client) cancelBuild(ctx context.Context, name string) (*build, error) {
	answer := &build{}
	return answer, c.do(ctx, "cancelling the build "+name,
		http.MethodPost, "/builds/"+name+"/cancel", nil, nil, answer)
}

func (c *client) environment(ctx context.Context, name string) (*environment, error) {
	answer := &environment{}
	return answer, c.do(ctx, "reading the environment "+name,
		http.MethodGet, "/environments/"+name, nil, nil, answer)
}

// releaseConfigDiff asks what a move to `release` would change about the
// configuration `against` is running with.
func (c *client) releaseConfigDiff(ctx context.Context, release, against string) (*configDiff, error) {
	answer := &configDiff{}
	return answer, c.do(ctx, "comparing "+release+" with "+against,
		http.MethodGet, "/releases/"+release+"/config-diff", url.Values{"against": {against}}, nil, answer)
}

// moveOutcome is what moving an environment came to: the environment when the
// move was made outright, or the promotion the move became when the
// environment declares requirements — the platform answers 202 with the
// promotion, and the policy engine decides from there. Exactly one is set.
type moveOutcome struct {
	Environment *environment
	Promotion   *promotion
}

// moveEnvironment points an environment at another release. Promotion and
// rollback are the same call; which one it is depends only on which way the
// release is — and whether it happens now or through a Promotion depends on
// whether the environment sets a bar.
func (c *client) moveEnvironment(ctx context.Context, name, to string) (*moveOutcome, error) {
	raw := json.RawMessage{}
	if err := c.do(ctx, "moving "+name+" to "+to,
		http.MethodPatch, "/environments/"+name, nil, map[string]string{"release": to}, &raw); err != nil {
		return nil, err
	}
	// The two answers are told apart by a field only one of them has:
	// a promotion carries its trigger, an environment never does.
	probe := struct {
		Trigger string `json:"trigger"`
	}{}
	_ = json.Unmarshal(raw, &probe)
	out := &moveOutcome{}
	if probe.Trigger != "" {
		out.Promotion = &promotion{}
		return out, decodeJSON(raw, out.Promotion)
	}
	out.Environment = &environment{}
	return out, decodeJSON(raw, out.Environment)
}

// redeployed is what a redeploy came to: the release that was cut from the
// commit the environment was already on, and where it is going. `promotion` is
// set instead of a move when the environment declares requirements.
type redeployed struct {
	Environment     string `json:"environment"`
	Project         string `json:"project"`
	Release         string `json:"release"`
	PreviousRelease string `json:"previousRelease"`
	Image           string `json:"image"`
	Promotion       string `json:"promotion,omitempty"`
	Message         string `json:"message"`
}

// redeployEnvironment asks the platform to cut a release from the commit an
// environment is already running, with the project's settings as they stand.
func (c *client) redeployEnvironment(ctx context.Context, name string) (*redeployed, error) {
	answer := &redeployed{}
	return answer, c.do(ctx, "redeploying "+name,
		http.MethodPost, "/environments/"+name+"/redeploy", nil, nil, answer)
}

// paused is what a pause or a resume came to (#656). `outcome` is set on a
// resume: `scaleUp` when the preview's release was still there, `rebuild` when
// retention had taken it and `build` is the build of the pull request's head
// that will bring the preview back.
type paused struct {
	Environment string `json:"environment"`
	Project     string `json:"project"`
	Paused      bool   `json:"paused"`
	Outcome     string `json:"outcome,omitempty"`
	Release     string `json:"release,omitempty"`
	Build       string `json:"build,omitempty"`
	Message     string `json:"message"`
}

// Resume outcomes, as the platform names them.
const (
	resumeScaleUp = "scaleUp"
	resumeRebuild = "rebuild"
)

// claim is what this client reads of a resource attached to a project.
type claim struct {
	Name           string       `json:"name"`
	Project        string       `json:"project"`
	Type           string       `json:"type"`
	Phase          string       `json:"phase,omitempty"`
	DeletionPolicy string       `json:"deletionPolicy,omitempty"`
	Stages         []claimStage `json:"stages,omitempty"`
}

// claimStage is what one stage reads from a claim: `reads` is production,
// productionReadOnly, own or nothing, and `shared` is what was asked for.
type claimStage struct {
	Environment  string `json:"environment"`
	Reads        string `json:"reads"`
	Shared       bool   `json:"shared"`
	HasOwn       bool   `json:"hasOwn"`
	InstanceName string `json:"instanceName,omitempty"`
	Idle         bool   `json:"idle,omitempty"`
	Removed      bool   `json:"removed,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Message      string `json:"message,omitempty"`
}

func (c *client) projectClaims(ctx context.Context, project string) ([]claim, error) {
	answer := &list[claim]{}
	err := c.do(ctx, "listing what is attached to "+project,
		http.MethodGet, "/claims", url.Values{"project": {project}}, nil, answer)
	return answer.Items, err
}

// setClaimStage says whether a stage shares production's resource.
func (c *client) setClaimStage(ctx context.Context, name, environment string, shared bool) (*claim, error) {
	answer := &claim{}
	return answer, c.do(ctx, "changing what "+environment+" reads from "+name,
		http.MethodPut, "/claims/"+name+"/stages/"+environment, nil, map[string]bool{"shared": shared}, answer)
}

// deleteClaimStage destroys a stage's own resource.
func (c *client) deleteClaimStage(ctx context.Context, name, environment string) (*claim, error) {
	answer := &claim{}
	return answer, c.do(ctx, "deleting what "+environment+" had of its own from "+name,
		http.MethodDelete, "/claims/"+name+"/stages/"+environment, nil, nil, answer)
}

// pauseEnvironment asks the platform to take a preview off the air.
func (c *client) pauseEnvironment(ctx context.Context, name string) (*paused, error) {
	answer := &paused{}
	return answer, c.do(ctx, "pausing "+name,
		http.MethodPost, "/environments/"+name+"/pause", nil, nil, answer)
}

// resumeEnvironment asks the platform to bring a paused preview back.
func (c *client) resumeEnvironment(ctx context.Context, name string) (*paused, error) {
	answer := &paused{}
	return answer, c.do(ctx, "resuming "+name,
		http.MethodPost, "/environments/"+name+"/resume", nil, nil, answer)
}

// promote asks for a release to land on an environment: the platform creates
// a Promotion, phase Pending, and the policy engine takes it from there.
func (c *client) promote(ctx context.Context, project, environment, release, reason string) (*promotion, error) {
	body := map[string]string{"environment": environment, "release": release}
	if reason != "" {
		body["reason"] = reason
	}
	answer := &promotion{}
	return answer, c.do(ctx, "promoting "+release+" to "+environment,
		http.MethodPost, "/projects/"+project+"/promotions", nil, body, answer)
}

func (c *client) projectPromotions(ctx context.Context, project string, query url.Values) ([]promotion, error) {
	answer := &list[promotion]{}
	err := c.do(ctx, "listing "+project+"'s promotions",
		http.MethodGet, "/projects/"+project+"/promotions", query, nil, answer)
	return answer.Items, err
}

func (c *client) promotion(ctx context.Context, name string) (*promotion, error) {
	answer := &promotion{}
	return answer, c.do(ctx, "reading the promotion "+name,
		http.MethodGet, "/promotions/"+name, nil, nil, answer)
}

// logsPage reads a bounded page of logs, oldest first.
func (c *client) logsPage(ctx context.Context, path string, query url.Values) ([]logLine, error) {
	answer := &list[logLine]{}
	err := c.do(ctx, "reading logs", http.MethodGet, path, query, nil, answer)
	return answer.Items, err
}

// followLogs tails the same selection over Server-Sent Events: the current
// page first, then every line as it arrives.
func (c *client) followLogs(ctx context.Context, path string, query url.Values, onLine func(logLine) error) error {
	return c.stream(ctx, "following logs", path, query, func(payload []byte) error {
		line := logLine{}
		if err := decodeJSON(payload, &line); err != nil {
			return err
		}
		return onLine(line)
	})
}

// topologyNode is one box of `GET /topology`.
type topologyNode struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	Name      string            `json:"name"`
	Project   string            `json:"project,omitempty"`
	Foreign   bool              `json:"foreign,omitempty"`
	Type      string            `json:"type,omitempty"`
	Phase     string            `json:"phase,omitempty"`
	URL       string            `json:"url,omitempty"`
	Idle      bool              `json:"idle,omitempty"`
	Processes []topologyProcess `json:"processes,omitempty"`
	Detail    string            `json:"detail,omitempty"`
}

// topologyProcess is one process an environment runs.
type topologyProcess struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

// topologyEdge is one declared dependency.
type topologyEdge struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	From   string `json:"from"`
	To     string `json:"to"`
	State  string `json:"state,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// topologyObserved is one talking pair of `GET /topology/traffic`.
type topologyObserved struct {
	From     string   `json:"from"`
	To       string   `json:"to"`
	Protocol string   `json:"protocol"`
	Flows    uint64   `json:"flows"`
	RPS      float64  `json:"rps"`
	Errors   uint64   `json:"errors"`
	Drops    uint64   `json:"drops"`
	P95Ms    float64  `json:"p95Ms"`
	Status   string   `json:"status"`
	Along    []string `json:"along,omitempty"`
}

// topologyTraffic is `GET /topology/traffic`.
type topologyTraffic struct {
	Nodes []topologyNode     `json:"nodes"`
	Edges []topologyObserved `json:"edges"`
	Since time.Time          `json:"since"`
	Until time.Time          `json:"until"`
}

// topology is `GET /topology`, and what `kitchen topology` answers: the
// declared graph, with the observed half beside it when it was asked for.
type topology struct {
	Nodes   []topologyNode   `json:"nodes"`
	Edges   []topologyEdge   `json:"edges"`
	Traffic *topologyTraffic `json:"traffic,omitempty"`
}

// topology asks for the declared graph.
func (c *client) topology(ctx context.Context, query url.Values) (*topology, error) {
	answer := &topology{}
	return answer, c.do(ctx, "reading the architecture", http.MethodGet, "/topology", query, nil, answer)
}

// topologyTraffic asks for the observed half over a window.
func (c *client) topologyTraffic(ctx context.Context, query url.Values) (*topologyTraffic, error) {
	answer := &topologyTraffic{}
	return answer, c.do(ctx, "reading the observed traffic",
		http.MethodGet, "/topology/traffic", query, nil, answer)
}
