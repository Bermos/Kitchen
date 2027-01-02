# Kitchen — Projects

A project and everything that belongs to it. Its environment variables are a
route of their own rather than a field of its settings, because a whole route
is the unit of authorization here.

Part of the [REST API](../API.md), which carries the authentication, the
authorization model and the full route table these sections belong to.

## Creating a project

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop", "repo": "acme/shop", "connection": "gh", "registry": "harbor"}' \
  https://kitchen.apps.example.com/api/v1/projects
```

A project is a name, a repository in the provider's `owner/name` form, and the
two Connections it builds and stores images with — `connection` needs the
`gitSource` capability, `registry` needs `imageStore`. Optional fields with
their defaults:

```json
{"productionBranch": "main", "previews": true, "exposure": "public"}
```

`exposure` is on the create as well as on the PATCH below because a project
that exists to be called by other applications should never have been on the
internet at all — not even for the minute between creating it and remembering
to change it. See [An internal project](#an-internal-project).

### What the institution declares about it

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop", "repo": "acme/shop", "connection": "gh", "registry": "harbor",
       "dataClass": "confidential", "criticality": "important", "rto": "4h", "rpo": "30m"}' \
  https://kitchen.apps.example.com/api/v1/projects
```

`dataClass`, `criticality`, `rto` and `rpo` are the same four fields the
[settings PATCH](#changing-a-projects-settings) carries, with the same
vocabulary and the same refusals — they are on the create for a reason of a
different kind from `rootDirectory` and `dockerfilePath`. Those are here so
that the first build works; these are here so that a project is never
classified by nobody having been asked.

**Kitchen decides none of them.** No route refuses anything on them, no
deployment is gated behind one, and none of them is defaulted to a value: a
class the platform picked would be a class nobody decided. What they change is
what an attached resource may hold (a claim's class may not exceed the
project's), what a promotion into an environment rated below the class is
allowed to do, what
[`GET /compliance/criticality`](criticality.md) maps onto the function, and how
loudly the project's production environments alert.

**The three states of each field are the point.** A field left out is the
caller saying nothing about it — unclassified, undesignated, no tolerance
recorded, exactly as before this existed. An **empty string** is an answer:
"unclassified" and "undesignated" are decisions, recorded as such. A word is
the designation. That distinction is what the dashboard's create screen is
built on — it will not create a project until both classifications have been
answered, and offers "unclassified" and "undesignated" as answers rather than
as the silence somebody scrolled past.

The create's audit record is marked `privileged` and carries whatever was
declared, the way the settings route's is: a class and a designation decide
what a policy may demand, so the moment they were set has to be readable — and
for a project that declares them at creation, that moment is this one.

`rto` and `rpo` are durations of whole hours and minutes — `"4h"`, `"30m"`,
`"1h30m"` — and mean nothing without a designation, so declaring them beside an
undesignated project records two tolerances against a function nobody has
designated. The dashboard asks for them only once a criticality has been
chosen; the API takes them either way, because refusing an order of declaration
would be Kitchen having an opinion about the institution's process.

### The name `new` is reserved

The dashboard's create screen is at `/projects/new`, so a project of that name
would be legal everywhere and unreachable in the one place every project is
reached from. It is refused at the name for the reason a name matching the
platform's own hostnames is, and the refusal says which address is taken.

### Names that spell a platform namespace are reserved

A project's workloads run in the namespace `kitchen-<name>`, so four names
would spell a namespace the platform already runs in: `system` (the platform's
own), `databases`, `caches` and `inngest` (where every project's Postgres,
Valkey and Inngest servers run). They are refused with a `400` naming the
namespace. The operator repeats the rule as a backstop for a Project written
straight to the cluster: it adopts an existing namespace only when it carries
the project's `kitchen.bermos.dev/project` label, and a project's deletion
removes only a namespace labelled as that project's.

A project reads back with `repositoryUrl` beside `repo`: where that repository
is on the provider's own site, composed by the API from the connection because
the host is the connection's — see
[Builds](builds.md#the-date-and-the-links-back-to-the-source). It is absent for
a project with no repository, and for a connection the platform has no web
routing for.

### A project whose software this platform did not build

A project's source is one of two things, and exactly one of them is sent: a
repository this platform builds, or an image somebody else published.

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "home-assistant", "image": {
        "repository": "ghcr.io/home-assistant/home-assistant",
        "tag": "2026.9.1",
        "signature": {"identity": "releases@home-assistant.io",
                      "publicKeySecret": "home-assistant-cosign"}}}' \
  https://kitchen.apps.example.com/api/v1/projects
```

`image.repository` is where the image lives, registry host included and
without a tag or a digest. One of `image.tag` and `image.digest` is required —
a tag is what a vendor publishes, a digest pins the exact content, and naming
both means "this tag, and it must still be this content". `image.connection`
is a Connection with the `imageStore` capability holding a docker config for
that registry, and it is **left out for a public image**, which is pulled
anonymously.

It is deliberately not the same credential as `registry`. That one is where
this platform *pushes* what it builds; a vendored image is *pulled* from
somewhere the platform never writes, and often from somewhere it holds no
account at all.

Everything a repository needs is refused rather than ignored on such a
project, here and on the settings PATCH: `registry`, `connection`,
`productionBranch`, `requirePullRequest`, `previews`, `previewsForks`, and the four that say
how a commit becomes an image — `buildStrategy`, `dockerfilePath`,
`dockerfileTarget` and `rootDirectory`. A `400` naming the field is the
answer, because each of them would otherwise read back as a setting that took
and do nothing. `skipUnchanged` joins them on the settings PATCH, which is the
only place it can be set.

What such a project *does* declare is everything else: its runtime, its
variables and its workloads, each of which a repository would have put in
`kitchen.json` and this one has nowhere to put — see
[a project with no repository declares all of this here](processes.md#a-project-with-no-repository-declares-all-of-this-here).

**Previews are refused in words.** They are environments for pull requests and
this project has no repository to open one against, so `{"previews": true}` is
a `400` saying so, and the Project's own `Previews` condition says the same
thing to anyone who never asked. A preview that silently never appears reads
as a fault.

That condition is `False` on such a project — and on one where previews are
simply turned off — and neither is a failure of anything. Both carry
`"severity": "info"` ([Conditions](../API.md#conditions)), which is what a
client colours from; reading the status instead is what drew a project with
previews off as a broken one.

`image.signature` says whose signature on the image is acceptable:
`publicKeySecret` names a Secret in the platform namespace holding the
vendor's key under `public.pem`, `identity` the signer the signature must
name, and `issuer` the OIDC issuer that certified it (which narrows an
identity and is refused without one). An empty `signature` object is refused
too — an expectation that says nothing reads as one being enforced. It is optional — the platform
looks either way, because whether a vendor signs at all is worth recording —
and it can also be declared once on the pulling Connection, where it belongs
when a whole registry is one vendor's; what an image declares wins over that,
whole rather than field by field. **A key is what makes a `verified` result
reachable**: a keyless signature's certificate is a claim by whoever issued
it, and this platform holds no root to chain it to, so an identity with no key
beside it reads `unverifiable` and says why. [COMPLIANCE.md
§18.5](../COMPLIANCE.md) is the model.

**A Build still exists.** Creating the project produces one, and it resolves
the digest the image reference names and freezes it onto a Release without
running a builder — so `status.artifact`, the evidence index, the quality
gates, the audit chain, the build screens and the CLI keep working unchanged.
Nothing fakes a commit: the Build names no SHA and no branch.

**It is attested, never assumed.** The Build harvests what the vendor
published about the digest, checks each statement describes *that* digest,
restates it and signs it under the platform's key as `vendor-asserted`;
generates a bill of materials where the vendor published none and signs it as
`platform-observed`; records what became of the vendor's own signature; and
signs an adoption record saying who admitted this digest, from where and when.
What each of those is, and where evidence cannot be attached at all, is
[builds.md](builds.md#an-artifact-the-platform-did-not-build) and
[COMPLIANCE.md §18](../COMPLIANCE.md).

**Two things move it afterwards.** A new digest under the tag it follows: the
platform asks the registry on an interval whether the tag still names the
digest it acquired, and takes a new one where it does not — see
[acquiring a new digest](#acquiring-a-new-digest) below, which is also how to
ask now. And a new version, which is a setting:
[changing the image's version](#changing-the-images-version) is how a project
following a tag that never moves — `2026.4.4` — takes a security release or a
new minor, and the only way a project pinned to a digest moves at all.

**A unit may mix the two.** A project built from a repository can carry a
workload that runs an upstream image, declared on the workload rather than on
the project — see
[a workload that runs a vendored image](processes.md#a-workload-that-runs-a-vendored-image).
They ship in one Release, deploy together, and roll back together: the Release
records the digest every workload of the unit resolved to, vendored ones
included.

`rootDirectory`, `dockerfilePath` and `dockerfileTarget` may be set here too,
which is what `POST /connections/{name}/detect` exists to get right: the
preflight reads the repository the way a build would — down to the stages the
Dockerfile declares — and a build context it showed to be wrong is corrected on
the form rather than after the first build has failed.

**The root directory is the build root**, and `dockerfilePath` is relative to
it — so a project whose application is in `apps/shop` and whose build file is
`apps/shop/docker/prod.Dockerfile` sends `"rootDirectory": "apps/shop"` and
`"dockerfilePath": "docker/prod.Dockerfile"`. The commit's own
[`kitchen.json`](../CONFIG.md) is read there too, and both build strategies
mean the same directory by it: the container build is handed it as its entire
context, and the buildpacks lifecycle is pointed at it. Nothing above it is
part of the build, so a path that leaves it — `../shared/Dockerfile`,
`/Dockerfile` — is a `400` here and on the settings PATCH rather than a build
that fails without being able to say why.

**`dockerfileTarget` is which stage of that Dockerfile to ship** — BuildKit's
`--target`, and absent means the file's last stage, which is what every build
did before the field existed. It is here because the last stage is frequently
not the runtime: a file that also builds a test image or a toolchain ends on
whichever of them was written last, and a build of the wrong one *succeeds*.
The preflight answers `stages` for exactly this reason, so the choice is made
from the names the file declares. A name no stage could have — anything but a
letter followed by letters, digits, dots, dashes and underscores — is a `400`
here and on the settings PATCH; a name the Dockerfile does not declare is not
knowable until the build, and fails it with a message naming the stages the
file has. Naming a target on a project built with `buildpacks` fails the build
too: the lifecycle has no stages, so the only thing it could do with a target
is ignore it, and an ignored target is the same wrong image.

This is the **web process's** stage, and the one every
[workload](processes.md#which-stage-each-workload-ships) that names none of its
own is built to. A workload names its own with `build.dockerfileTarget`, on the
same rule and in the same words.

From a terminal this is [`kitchen projects create`](../CLI.md#creating-a-project),
which runs the preflight, creates the project and links the directory to it in
one command — and takes the repository and the name from the checkout it is run
in.

The name has to work as a DNS label of at most 46 characters, because
everything the platform derives from it — the application namespace, release
names, generated hostnames — has to fit Kubernetes' 63-character limit.
Naming a Connection that does not exist, or one without the needed
capability, is a `400`; a Connection the operator has not assessed yet is
accepted, and the project's own conditions report whether it fits.

**Project names are one flat namespace under the platform's base domain**, and
they are first-come-first-served. Every URL the platform generates is a
subdomain of that domain, so there is no scope a second `shop` could be
qualified with — and the second person to want the name is told so in words
rather than being handed the API server's account of an object in a namespace:

```json
{"error": "the project name \"shop\" is taken: names are one flat namespace under the platform's base domain, since every URL the platform generates is a subdomain of it, so they are first-come-first-served — choose another name"}
```

**Some names in that namespace are the platform's own, and a few more are
another project's previews.** They are refused with a `400` that names the
hostname rather than left to collide on the shared Gateway:

- The labels the platform publishes under the base domain — `kitchen` (this
  API and the dashboard), `auth` (the identity provider), `previews` (the gate
  protected previews are signed in at), `registry` (the bundled container
  registry) and `objectstore` (the bundled object store, where a presigned URL
  points). A project of one of those names would write a second HTTPRoute
  for an address the platform already answers on, on the same Gateway and
  under the same wildcard certificate.
- Anything of the form `<name>-pr-<number>`. That is the shape of a generated
  preview hostname, so a project named `shop-pr-7` would publish
  `shop-pr-7.<baseDomain>` — which is also where project `shop` publishes pull
  request 7.

```json
{"error": "name \"auth\" is reserved: the platform publishes auth.apps.example.com — the identity provider every sign-in goes through. Choose another name"}
```

The list is [`internal/platformhost`](../../internal/platformhost), which is
also where the operator's own hostnames are spelled, so a platform hostname
cannot be added without being reserved. The operator repeats the refusal as a
backstop for a Project written straight to the cluster: the Project carries
`HostnameAvailable=False` and none of its environments is published
(`RouteProgrammed=False`, reason `ReservedHostname`).

The same rule is why a custom domain *under* the base domain is refused
outright — see [domains](domains.md): names there are generated and routed
already.

Answers `201` with the new project. The operator takes it from there:
namespace, webhook, and — once the first build of the production branch
lands — the production environment.

**That first build is created by the platform, not by the next push.** As soon
as the project's source and registry connections are usable, the
`ProjectReconciler` resolves the production branch's current tip and creates
one Build of it, recording the fact in `status.initialBuildRef` so it happens
exactly once. Without it, a project created from a repository nobody was about
to commit to would sit at "no builds yet" until somebody pushed an empty
commit to wake it up. The Build carries the same deterministic name the
webhook receiver would give it — `<project>-bld-<sha[:12]>` — so a push that
arrives at the same moment is the same object rather than a second build of
one commit.

**Creating a project is self-service, and the account that creates one becomes
its `admin`** — written into `spec.access` on the new Project, not implied, so
that `kubectl get project -o yaml` and a git diff both tell the whole truth
about who may do what with it. The grant is part of the create itself, one
request carrying both, so there is never an instant in which a project exists
that nobody administers.

## Changing a project's settings

`PATCH /projects/{name}` edits what a project already is. Every field is
optional and absent ones keep their value:

```json
{"productionBranch": "trunk", "previews": true, "previewsProtected": false, "previewsMax": 3,
 "previewsForks": "none", "exposure": "internal",
 "buildStrategy": "dockerfile", "dockerfilePath": "build/Dockerfile", "dockerfileTarget": "web", "rootDirectory": "apps/shop",
 "skipUnchanged": true,
 "port": 8080, "replicas": 3, "cpu": "250m", "memory": "512Mi"}
```

`cpu` and `memory` are Kubernetes quantities and set request and limit alike;
an empty string clears one. `rootDirectory`, `dockerfilePath` and
`dockerfileTarget` mean here exactly what they mean on the create above — the
build root, a path relative to it, and the stage of that file to ship — and are
refused with a `400` for the same reasons, and on a project that builds
nothing for one more. An empty `dockerfileTarget` clears
the target, which is the file's last stage again. The
repository and the two connections are deliberately not editable: rebinding a
project to another repository is a different project.

### Changing the image's version

On a project whose source is an image, `image` is which version of it the web
process runs:

```json
{"image": {"tag": "2026.11.3"}}
{"image": {"digest": "sha256:1f0c…"}}
{"image": {"tag": "2026.11.3", "digest": "sha256:1f0c…"}}
{"image": {"repository": "ghcr.io/acme/thing", "tag": "2.0"}}
```

**The version is replaced as a pair.** `tag` and `digest` are what is sent and
one left out is cleared: a tag kept beside a new digest would be the strictest
form — this tag, and it must still be this content — asserting something
nobody said. At least one is required, and each is validated exactly as on the
create. `repository` may be left out, which keeps the one the project has. The
pull `connection` and the `signature` expectation are not part of the version,
are not accepted here and keep what they are.

**A change is taken at once.** A version that moves the reference the project
follows starts an [acquisition](#acquiring-a-new-digest) in the same request —
trigger `requested`, by whoever sent the PATCH — rather than waiting out the
digest poll's interval, which for a pinned project would be forever. It reaches
the environments as every acquisition does: a Release, rolled out and rolled
back like any other, so `kitchen rollback` restores the previous version's
digest. Sending the version the project already has acquires nothing. If the
acquisition cannot be created the settings write still stands, and the poll or
`POST /acquisitions` takes it from there. A tag the registry does not have is
an acquisition that fails saying so, and what is running keeps running.

The audit record of the PATCH carries `previousImage` and `image` beside the
changed fields: where a project's software comes from is the one setting whose
old value is worth more than the fact that it changed.

On a project built from a repository `image` is refused with a `400`: what it
runs is what its commits build, and a workload of it that runs a published
image declares that on its entry of `processes`.

### Skipping a push that changed nothing

A push to a monorepo of eight services matches every project on that repository,
and seven of them rebuild and redeploy source that did not change. The
compliance instinct — rebuild everything, so the platform is never out of step
with the repository — does not survive contact with the record it is protecting:
a release history where seven rows in eight are no-ops makes *when did this
service last change* unanswerable by looking.

`skipUnchanged` is the answer, and it is deliberately **not a path filter**. A
path filter has to be maintained by hand and lies the moment a shared library
outside `rootDirectory` changes. Git already holds the fact:

> The tree object at `<commit>:<rootDirectory>` is the identity of the source
> this project builds. If it equals the one the last build used, the source is
> byte-identical, and there is nothing to build.

That is exact, needs no reproducible builds, costs one request to the project's
git connection — never a clone — and cannot drift, because it is derived rather
than declared.

**The skip is recorded, not silent.** A push whose tree object matches produces
a `Build` in the `Skipped` phase naming the commit, the tree object and the
build it matched, and creates no build job, no release and no promotion — see
[a build that was skipped](builds.md#a-build-that-was-skipped). That is a
stronger record than a rebuild produces, because it asserts something about the
*source* — this commit changed nothing here — rather than an artifact that may
or may not be byte-identical for reasons nobody controls.

**It is off by default, and the caveat is why.** A monorepo whose services
genuinely share code *outside* their root directories wants the fan-out: a
change to a library one directory up is a change to what this project builds
and leaves this tree object untouched, so the platform would skip a build that
mattered. Nothing here can tell that repository from a clean one, so it does
not guess — the project says.

Four things build whatever the trees say:

- a project that has not asked for it;
- a build with no previous tree object to compare — the first build of a
  project, the first build of a branch, or a git provider that cannot name the
  tree at that path (GitLab publishes no id for a commit's *root* tree, so a
  GitLab project whose build root is the whole repository never skips);
- a build somebody asked for by hand, through
  [`POST /projects/{name}/builds`](builds.md#triggering-a-build) or the CLI's
  `kitchen deploy`;
- a build whose branch's last build did not succeed — "there is nothing to
  build" is only true when the artifact the last build produced exists.

The comparison is per branch, so a pull request whose changes are all outside
the build root still gets its first build and so its preview environment; a
later push to that branch that changes nothing there is skipped against the
branch's own last build and leaves the preview serving what it already had.

The commit's own [`kitchen.json`](../CONFIG.md#build) may override this
setting, which is the one way to turn it **off** in the same change that moves
shared code out of the build root.

`skipUnchanged` is refused with a `400` on a project that builds nothing, like
the four settings above it: a project whose source is an image has no commits
and no tree objects.

### An internal project

`exposure` is whether this project is on the internet at all. It is one of two
words, and `public` is the default and what every project was before the field
existed: every environment is published at a generated hostname on the shared
Gateway, behind the platform's wildcard certificate.

```json
{"exposure": "internal"}
```

`internal` publishes none of them. The environments still deploy, still become
`Live` and still have their in-cluster Service — which is how something else
in the cluster calls them — but they get no HTTPRoute, no hostname, no
certificate and no preview gate, previews included. It is the project's rather
than each environment's because it is a statement about what the software
*is*, and it is an admin's for the reason `previewsForks` is: a developer
changing it would be a developer publishing a service somebody deliberately
kept off the internet.

Turning it internal takes the route away on the next reconcile — an
environment published before the change loses the address it had — and turning
it back gives it back, because the address is generated from the project's
name and nothing about it was stored.

`GET /projects/{name}` and `GET /environments` both echo it as one of the two
words, never absent: a row with no `url` is either an environment of an
internal project or one that has not been published yet, and only one of those
is a fault.

Three things are refused rather than half-done on an internal project, each
with a `400` that names why:

- An `oidcClient` [claim](claims.md), because it registers redirect URIs built
  from the addresses the project's environments are published at, and it is
  published at none.
- A [`Domain`](domains.md), because a custom hostname rides the environment's
  own route, and it would be the one route `exposure: internal` exists to
  prevent.
- Idling. It is not refused at the API — nothing asks for it per environment —
  but an internal environment never parks: the KEDA interceptor routes on the
  visitor's `Host` header and only a request through the Gateway carries one,
  so a consumer connecting straight to the Service could never wake a parked
  one. The environment keeps its pods and says so on its `ScaleToZero`
  condition, with reason `InternalProject`.

The environment's `url` and the `KITCHEN_URL` variable are empty on an
internal project, for the same reason they are empty on a preview the platform
will not publish: there is no address the application can send anyone to. What
a consumer uses instead is the in-cluster Service address.

### What this project offers other projects

`offers` is what this project makes available to the other projects on the
platform: an internal API, a shared cache, a container one team maintains and
four teams query. The consumer's half is an ordinary
[`ResourceClaim`](claims.md) of type `service`, so an edge between two
projects is a list here and a claim there — and no new kind of object at
either end.

```json
{"offers": [
  {"name": "pricing-api", "process": "api", "protocol": "http", "auth": "none",
   "visibility": "open", "environment": "pricing-production"}
]}
```

The list **replaces** what the project offers, like the workload list and for
the same reason: what a project answers to is part of what it is. `[]`
withdraws every offering, which leaves the consumers' claims `Failed` saying
the offering they name is gone — a decision with somebody else on the other
end of it, which is why the dashboard names them beside each row.

| Field | Means |
|---|---|
| `name` | What a consumer's claim names. A DNS label of at most 40 characters, because it travels into the consumer's environment variables |
| `process` | The workload that answers: `web`, or one of the project's `service` workloads. Empty is `web`. A worker or a scheduled job the project declares is refused here — nothing addresses one, so there is no address to hand a consumer. A name the project does not declare is admitted, because a repository's `kitchen.json` replaces the workload list at every build: what a consumer's claim resolves the offering against is the release the environment is running, and a name no release ever had is reported on the consumer's claim |
| `protocol` | `http`, handed to a consumer as a URL as well as a host and a port, or `tcp`, handed over as the host and the port alone. Empty is `http` |
| `auth` | What a consumer has to do to be admitted by the application itself. `none` is the only rung built, and it is not the weak rung it reads as — what admits a consumer is the grant below, and reachability once policy between application namespaces lands. A forward-auth gate and per-consumer OIDC identities are their own issue |
| `visibility` | `request` (the default) admits only the consumers this project has admitted, one at a time, through the requests below. `open` admits every project on the platform |
| `environment` | Which environment of *this* project serves it. Empty is the project's production environment. It is the offering's default and not the consumer's choice |

**The shape may come from `kitchen.json`; the grant may not.** Which workload
serves an offering and what it speaks are facts about the code, so
[the repository file](../CONFIG.md) may declare them — and a file that
declares `visibility` or `environment` fails the build saying why: this file
is committed to a repository anybody who can open a pull request may write,
and a grant they could widen is not a grant. A file that declares an offering
the project does not make fails the same way, naming where to add it. What the
build does with the rest is check it: a declaration whose workload or protocol
the project contradicts fails rather than binding somebody else's application
to an address that answers with the wrong thing.

`GET /projects/{name}` echoes the list with every default filled in, and
`GET /offerings` is the same rows across every project — the catalogue a
consumer picks from, which is why it answers about projects the caller holds
no role on. That is the offering doing what it says rather than a hole in the
scope rule: an `open` offering admits any project, so its name is already
knowable by anybody who could write the claim. Nothing else about the project
is on that row.

### Who has asked to bind this project's offerings

An offering whose `visibility` is `request` admits nobody until this project
says so, and a consumer asks by writing its
[claim](claims.md#asking-to-bind-and-being-answered), which then waits.

```http
GET /api/v1/projects/{name}/requests
```

answers every binding another project has asked of this one — waiting,
admitted or refused — oldest request first, because a queue is answered from
the top. `?state=requested`, `?state=approved` or `?state=denied` narrows it;
anything else is a `400`.

```json
{"items": [
  {"claim": "prices", "project": "checkout", "offering": "pricing-api",
   "visibility": "request", "state": "requested", "phase": "PendingApproval",
   "requestedBy": "ada@example.com", "requestedAt": "2026-09-07T09:00:00Z"}
]}
```

The row names the project that asked, the claim it asked with, and
`requestedBy` — **the account that asked**, by the name the platform knows
them under. That is somebody else's person answered to this project, and it is
why the queue needs `admin` on **this** project rather than `viewer`: it is
the deciders' inbox, and a decision made without knowing who is asking is not
a decision. Nothing beyond those three crosses — not the consumer's
repository, its members, its environments or its addresses.

The decided ones stay in the list rather than dropping out of it, because this
is also where a grant is withdrawn: one nobody can find again is one nobody
can take back. `open: true` marks a consumer an `open` offering let in without
anybody being asked.

### Admitting a consumer, or withdrawing one

```http
PATCH /api/v1/projects/{name}/requests/{claim}
{"decision": "approved"}
{"decision": "denied", "reason": "this offering is being retired — use pricing-api-v2"}
```

`admin` on **this** project — the providing one. It is the same grant
`visibility` is, made one consumer at a time rather than for every project on
the platform, and that is set by an admin here too.

- **Approving writes the grant and nothing else.** The consumer's claim
  resolves the address on its next reconcile, through the same path an `open`
  offering binds by — one bind path, not two.
- **Refusing and withdrawing are one decision**, `denied`, because they are
  one fact: this project is not admitted. `reason` is **required**, because
  the consumer reads it on its own claim and nowhere else — it holds no role
  here, and a refusal it cannot account for is a support ticket rather than a
  decision. Withdrawing an approval takes the address back: the binding
  Secrets are removed and the consumer's environments roll without the
  variables.
- A decision on an offering that is `open` is a `409` saying so: it admits
  every project by its own terms, so nothing here would change what it does.
  Set its `visibility` to `request` first — the projects already bound stay
  bound, and each is then withdrawn on its own.
- Deciding the same way twice is a `409`; a claim that is not a request of
  this project's offerings is a `404`.

The decision is recorded in **this** project's audit log — its admins
exercising its grant — classified `access`, naming the consumer, the claim,
the offering and the words. The consumer's own activity feed carries the
answer, because that is where the people waiting for it are looking.

### The preview ceiling

`previewsMax` is how many preview environments this project may have **live at
once**, overriding the platform's
[`previewsMaxPerProject`](./settings.md). Leaving it unset takes the
platform's, which is what almost every project should do — the ceiling is a
fact about the cluster, and a project raising its own is a project taking room
from its neighbours. It is here because "almost" is doing real work in that
sentence: the one project a platform exists for, with twelve reviewers and no
claims, is exactly the project whose ceiling should differ from the estate's.

`0` is no ceiling for this project. A **negative** number clears the override,
so the project takes the platform's again — 0 is a setting here and cannot also
mean "unset", the same way an empty string clears a text field that can also be
meaningfully empty.

A pull request that would exceed the ceiling **gets no preview**, and is told
so on the request: a commit status under `kitchen/<project>/preview` and the
preview comment, written under the marker the preview itself would have used.
A preview that already exists is never refused — the ceiling bounds how many
previews a project may have, not how many times each may be deployed to.
Production environments and anything promoted are never counted.

`GET /projects/{name}` answers what the ceiling is doing:

```json
{"previewsMax": 3,
 "previewCapacity": {"live": 3, "max": 3,
                     "refused": [{"pullRequest": 61, "commit": "ab12cd34ef56", "at": "2026-09-03T18:04:00Z"}]}}
```

`previewCapacity` is what the operator last measured. `refused` is the pull
requests that asked for a preview while the project sat at the ceiling, oldest
first and bounded at twenty. **It is a record, not a queue**: each gets its
preview on its next push, once another preview has closed and freed a slot.
The project also carries a `PreviewCapacity` condition, absent where there is
no ceiling.

### Pull requests from forks

`previewsForks` is what a pull request opened from a **fork** gets — a pull
request whose head commit lives in some repository other than this project's
own. It is one of three words, and it defaults to `none`:

| Value | The fork's commit is built | It gets an environment | It sees this project's variables, secrets and claim bindings |
| --- | --- | --- | --- |
| `none` (default) | no | no | no |
| `build` | yes | no | no |
| `full` | yes | yes | yes |

**`none` is the default, and that is a change in behaviour.** Nothing in the
platform used to have a concept of a fork. On a public repository anybody can
open a pull request, and its head commit is reachable in the *base* repository
through `refs/pull/N/head` — so a stranger's commit built with this project's
registry credential and got a preview environment carrying this project's own
secrets, with a claim in preview mode `shared` bound to production's. Marking
previews `previewsProtected` did not help: that gates *viewing* a preview, not
building the commit or starting the pod that holds the secrets.

A fork pull request that gets nothing is **told so where its author is
looking**, in the same two places the [preview ceiling](#the-preview-ceiling)
refuses: a commit status under `kitchen/<project>/preview` — beside the build's
verdict, never over it — and the preview comment, written under the marker a
preview of that request would have used, so a preview that appears after
somebody changes this setting rewrites the refusal in place. Nothing is queued:
unlike the ceiling, pushing again changes nothing until an admin moves the
setting. The refusal is also in the activity feed as `preview.refused`.

`full` is for a repository whose forks are its maintainers' own. It means
exactly what the table says: anybody who can open a pull request against the
repository can run code with this project's credentials.

The platform bounds it. [`previewsForksMax`](./settings.md) on the platform is
the most any project may ask for; asking for *more* is refused with a `400`
naming it, rather than clamped in silence. Re-sending what the project already
says is never refused, so a lowered ceiling does not make the rest of a
project's settings unsaveable. Lowering the platform's ceiling after the fact
clamps at read time — a project whose own setting is now above it gets what the
platform allows, and its own field is left as written, so raising the ceiling
again restores what the project asked for.

**A preview that already exists for a fork pull request is not torn down when
this lands.** The upgrade does not delete anything. What it does is stop the
preview moving: no further deploy reaches it until `previewsForks` is set to
`full`, and it goes when its pull request closes, as it always did. An
installation that wants those previews gone now can delete them, and one that
wants them to keep working sets `previewsForks: full` on the projects
concerned.

`GET /projects/{name}` echoes the setting as one of the three words —
`{"previewsForks": "none"}` — never absent, because a project written before
the field existed reads as `none` and a security default nobody can see is one
nobody checks. A preview environment created for a fork records where its head
came from in `spec.preview.forkRepo` on the Environment, and every Build of a
fork's commit records it in `spec.git.forkRepo`.

Only pull requests are affected. A push event is a push to this project's own
repository by definition — no forge delivers a fork's pushes to the base
repository's webhook — so nothing about branch builds changes.

`notRequestDriven` declares that this workload does work nobody asked for, and
turns idling off for every one of the project's environments — previews
included, which is where it matters, because previews idle by default. Scale to
zero is request-driven by construction, so an idle environment stops doing
*everything*, not only serving: a background loop, a poller or an ingest job
goes quiet with it, and the gap that leaves in whatever it was collecting is
indistinguishable from the upstream having been down. The environment says so
in its `ScaleToZero` condition, with reason `NotRequestDriven`, rather than
leaving it to be inferred from the absence of a scaled object.

It takes effect immediately rather than with the next release, like the
project's `scaleToZero` policy and unlike the rest of the runtime: whether an
environment may be parked is a decision about the environment as it stands
today, and a rollback must not quietly start parking one again.

`singleton` declares that two of this workload must never run at once. It
sets the Deployment's strategy to `Recreate` — the old copy stops before the
new one starts — and it **refuses `replicas` above 1**, rather than clamping
it:

```json
{"error": "this project declares its workload a singleton, so it cannot run 3 replicas: set replicas to 1, or turn singleton off"}
```

The refusal is the point. A clamped value reads back as a setting that did not
take, and a project would go on believing it runs three. The same rule is on
the CRD as a `x-kubernetes-validations` rule, so a write that does not come
through this route is refused too; the API checks it as well so the caller
gets a sentence instead of CEL. Either field may be sent alone — it is the
resulting combination that is checked.

The trade is a gap in serving during a deploy, and it is the correct one for
a workload that cannot overlap: an application with a poller, a scheduler or
an ingest loop in the same binary as the web server runs that loop twice
against a shared store for the few seconds a rolling update overlaps the two.
Duplicate work is the mild version; duplicate rows in a table something reads
as a record of what happened when is not an error at the time and not
obviously wrong afterwards. Leader election stays the application's problem —
not overlapping it during a deploy the platform itself initiated is the
platform's.

This is `spec.runtime`, so it is the *web* process that is declared here. A
worker declares it on its own entry in `processes`, and the arrangement that
moves a poller out of the web binary into one is exactly the arrangement that
needs it — see
[a worker that must never run twice](processes.md#a-worker-that-must-never-run-twice).

`command`, `args` and `previewArgs` are how the application is started, in
exec form — a list of words, never a shell line, so nothing is split, quoted
or handed to a shell:

```json
{"command": ["./server"], "args": ["--config=prod.toml"], "previewArgs": ["--config=fake.toml"]}
```

Absent, the image's own entrypoint runs, which is what an image built for this
project usually wants and never what a buildpacks-built one does. Each field
replaces its whole list and `[]` clears it, where leaving the field out keeps
whatever it had.

`previewArgs` replaces `args` in preview environments and is the sibling of an
environment variable's `previewValue`: a preview runs against a fake or a
seeded data source where production runs against the real one, from the same
commit and the same artifact — the artifact is built once and never rebuilt,
so "build a second image for previews" is not available and an entrypoint
script translating variables into flags is exactly the per-project boilerplate
this deletes. It replaces the list rather than extending it, because removing
a flag is half of what a preview wants — and an empty override is no override,
exactly as an empty `previewValue` is, which is how one is taken away.

All three are snapshotted into the release, so a rollback restores the
arguments it ran with — arguments are configuration, and a rollback that
restored the image but not the flags would have restored the wrong thing.
`GET /releases/{name}/config-diff` reports them alongside the port and the
replica count. The `PORT` contract is unchanged: a buildpacks-built image
still reads it.

`health` is what the platform asks the application before it sends anyone to
a new pod — on every deploy, and on every rollback, which is the one deploy
path that must not add a second outage to the one it is fixing:

```json
{"health": {"path": "/healthz", "port": 9000, "periodSeconds": 10,
            "timeoutSeconds": 2, "failureThreshold": 3, "startupFailureThreshold": 30}}
```

Every field is optional. **A project that declares nothing is still probed**:
absent a `path` the check is a TCP connect to the port the application is
published on, which is a weaker claim than an HTTP 200 and a far better one
than the readiness the platform used to assert without checking. It is
deliberately not `GET /` — plenty of applications answer that before they are
ready, and one that 404s there would never become Ready at all. `port` is only
for a check served somewhere other than the application's own port; the four
numbers are seconds and counts, and `0` on any of them takes the platform's
default (10, 2, 3 and 30). Sending `{}` restores the default check.

`startupFailureThreshold` is separate from `failureThreshold` on purpose:
slow startup is a legitimate state, and a threshold loose enough to tolerate
it is too loose to catch a wedge afterwards. A declared `path` also buys a
liveness probe — a TCP connect cannot tell a wedged application from a working
one, so restarting on it would kill healthy containers for nothing.

Reading a project back reports the check with every timing resolved, because
"what is actually checked, how often" is the question, and an empty field
answers it only for somebody who already knows the defaults. Previews inherit
it with the rest of the runtime, and it is snapshotted into every release.

`security` is the posture every workload of the project runs under — the web
process, its workers, its services and its scheduled runs — unless one of them
declares its own, which is
[`processes[].security`](processes.md#a-workload-whose-image-is-not-the-others)
and is merged over this field by field:

```json
{"security": {"runAsNonRoot": true, "runAsUser": 1001, "runAsGroup": 1001,
              "fsGroup": 1001, "readOnlyRootFilesystem": true,
              "dropCapabilities": ["ALL"]}}
```

Every field is optional and `0` or `false` on any of them is the platform's
default, so sending `{}` takes a declared posture back off. `runAsUser` and
`runAsGroup` at `0` are the image's own ids left alone, which is not the same
as asking to run as root and does not read like it when the project is read
back. Capabilities are the kernel's spelling without the `CAP_` prefix, or the
single entry `ALL`; there is deliberately no list to add one, since the
platform drops none by default and a project that could add one would grant
its own container more than its image asked for.

`fsGroup` is the gid that owns the volumes the workloads mount, and it is the
field that makes a declared user and a volume claim work together: a freshly
provisioned volume comes up owned by `root:root`, so a workload running as
1001 is handed one it cannot write — it starts, reads as healthy, and fails on
its first write. The kubelet chowns the volume to this gid before the
container starts. `0` is the volume's own ownership left alone, on the same
reading as `runAsUser`. `fsGroupChangePolicy` is when that chown happens:
absent is Kubernetes' own default, `Always`, which walks the whole volume on
every start, and `OnRootMismatch` skips the walk when the volume's root
already matches — fast on a large volume, at the price of a subtree left by a
previous uid staying unwritable. The default is not moved, because that trade
is the project's to make. It applies only alongside an `fsGroup` and is
refused without one.

### A volume the process cannot start on

`init` is what the **web process** needs done inside the volumes it mounts,
before its own container starts. A [volume claim](claims.md) hands a workload
an empty filesystem, and a good deal of vendored software will not start on
one — Gitea wants a directory tree that exists before it looks at it, Home
Assistant a `configuration.yaml` it may then rewrite. A named workload's own
declaration is the `init` on its entry of
[`processes`](processes.md#declaring-them), on identical terms: a claim names
the one process that mounts it.

```json
{"init": [{"volume": "config",
           "directories": [{"path": "custom_components"},
                           {"path": "secrets", "mode": "0750"}],
           "seed": [{"file": "configuration", "path": "configuration.yaml"}]}]}
```

It replaces the whole declaration, and `[]` takes it off — the reading
`processes` and `files` already have.

**There is no command here, and there deliberately never will be.** The two
steps are the vocabulary; the platform runs them itself, in an init container
in the workload's own pod, from the operator's own image, under this project's
own `security` posture. Nothing a request carries reaches an argv, which is
the same rule the platform's KEDA install job follows.

**Every step is idempotent by construction**, because this runs on every start
of every pod and not only the first:

| Step | What it does | What it never does |
| --- | --- | --- |
| `directories` | Creates the directory if it is absent, at `mode` if one is given (octal **as a string**, since JSON's numbers are not octal) | Touches one that is already there — mode and owner both stay the application's |
| `seed` | Copies one of the project's [files](files.md) in, where the destination does not exist | Overwrites what the application wrote, ever |

`volume` names a claim **this workload mounts**, and every path is relative to
that claim's mount path: a leading slash and a `..` are not spellable, so no
step can reach out of the volume. Ownership is nobody's field here — the init
container runs as the pod runs, so what it creates comes out owned by the
process that will use it, which is what `security.fsGroup` and
`security.runAsUser` above already decide.

A file used only as a seed is a file with **no `path`**: it is placed in no
container, because a mounted config file is read-only and, mounted where the
seed writes, would shadow the copy the application then owns.

The declaration is snapshotted into the Release with the rest of the runtime,
so a rollback restores the tree and the seeds that release started with. A
seed naming a file the project does not declare is refused here, naming it.
What cannot be checked until the claims are known is refused on the
environment instead: a volume this workload does not mount, or one it mounts
read-only, leaves it `Ready=False` with reason `VolumeInitInvalid` and no
Deployment written — so whatever was serving carries on serving. A step that
fails at run time lands on the same condition with reason `VolumeInitFailed`,
in the step's own words.

**A project that declares nothing still runs under a posture**, and reading a
project back reports it resolved — the runtime's own seccomp profile, and no
privilege escalation, which are the two hardenings a working image does not
notice. The three the issue behind this named — a read-only root filesystem,
dropped capabilities, a non-root user — are **not** defaulted: an image that
writes a cache or a socket into its own filesystem is ordinary and a great
many run as root, so tightening those by default would break a working
application on upgrade with nothing said. `allowPrivilegeEscalation` is the
one that goes the other way — the platform denies it, and setting it puts
back the setuid binary an image needs.

`declared` on the read is the posture in words, one phrase per constraint
beyond the default. It is the same list an environment's condition names when
a workload cannot start under it: a container the kubelet refuses — an image
that would run as root under `runAsNonRoot` — reports
`WorkloadAvailable=False` with reason `ContainerRefused` and the kubelet's own
sentence, and one that starts and exits repeatedly under a declared posture
reports `RestartingUnderPosture`. Neither is left as a `CrashLoopBackOff` with
the cause three layers down.

The posture is snapshotted into every release, so a rollback restores the one
that release ran under, and it can equally be declared in the repository —
see [kitchen.json](../CONFIG.md), where the commit that makes an image able to
run read-only is the commit that says so.

**A workload may declare its own**, merged over this one field by field: a
unit is up to five images with five bases, and a single `runAsUser` across
four workloads is luck rather than design (#399). The web process has no entry
in `processes`, so its posture is this field and always was — that asymmetry
is stated rather than modelled around. `GET /environments/{name}/processes`
reports what each workload actually runs under and which fields came from the
workload.

`processes` is what the project ships *besides* its web process — its queue
workers, its scheduled jobs, and the services the rest of the unit talks to
over the cluster network and the internet does not. It belongs on this route
rather than one of its own because it is the same decision as the port and the
replica count above it: what this project runs, and how much of it. That is
also why there is no tier above the project: a repository that ships four
things is one project with four entries here, deployed and rolled back as a
whole. The write replaces the whole list, and an empty list removes every
workload. See [Workloads](processes.md) for the fields, for how one workload
reaches another, for a workload built from its own directory of the
repository, for which of them a preview runs, and for reading what an
environment is actually running.

`files` is what the project's workloads are configured by when a variable will
not do — software the platform did not build is usually configured by a file
at a fixed path. It is on this route for the same reason `processes` is: what
this project runs, and what it is configured with, is one decision made by one
person at one role. The write replaces the whole list, and a file whose
`content` the request leaves out keeps what the platform holds — which is what
lets a client that was never shown a *secret* file's content send the rest of
the list back. See [Configuration files](files.md) for the fields, for why
secrecy is a flag rather than a second list, for why nothing is templated into
a file, and for the route a secret file's content is written on.

`dataClass` classifies the data the project handles — `public`, `internal`,
`confidential` or `strictlyConfidential`, in ascending order; `""` removes
the classification, and absent means unclassified, shown as such and never
defaulted. It is the top of the classification hierarchy: a
[claim](connections.md)'s class may not exceed it, environments the platform
creates inherit it, and a release flip onto an environment rated below it is
refused — outright on environments without requirements, and as the named
`dataclass-le-environment` rule where a policy bundle is pinned. Reclassifying is always
allowed — environments that now sit below the class read as non-compliant in
the [inventory](audit.md#the-classification-inventory) rather than the
correction being refused — and every change is audit-logged privileged, with
the previous value.

**Environment variables are not on this route.** They are the developer's day
job where the project's own settings are the admin's, and a whole route is the
unit of authorization here — so they have one of their own, below. A body that
carries `env` is a `400` naming it, rather than a field quietly dropped:

```json
{"error": "environment variables are not changed here any more: send them to PATCH /projects/shop/env, which needs developer rather than admin"}
```

Settings land in the next release's snapshot — what is already running keeps
the configuration it was released with until the next deploy.

## Changing a project's environment variables

`PATCH /projects/{name}/env` carries one field, and it replaces the whole
list:

```json
{"env": [
   {"name": "PUBLIC_URL", "value": "https://shop.example.com", "previewValue": "https://preview.invalid"},
   {"name": "API_KEY", "fromSecret": {"name": "shop-api-key", "key": "key"}},
   {"name": "DATABASE_URL", "fromClaim": {"name": "shop-db", "key": "url"}}]}
```

A variable is a literal `value` (with an optional `previewValue` used in
previews), a `fromSecret` reference, or a `fromClaim` reference; naming more
than one source is a `400`. `{"env": []}` clears every variable, which somebody
may well mean; a body with no `env` at all is a `400` rather than the same
thing, because that is a client that forgot the field and not one asking for an
empty list.

Reading a project reports whether a variable has a value, not what it is — that
is `viewer`'s read, and the values are a route of their own below:

```json
{"env": [
   {"name": "PUBLIC_URL", "set": true, "previewSet": true},
   {"name": "API_KEY", "set": false, "previewSet": false,
    "fromSecret": {"name": "shop-api-key", "key": "key"}}]}
```

Replacing the whole list does not mean sending the values back: a variable
whose `value` the request leaves out keeps the one it already has, and an empty
`value` clears it — the bargain the credential fields make too. Repointing a
variable at a `fromSecret` or a `fromClaim` drops the value it used to carry,
since the reference is what replaces it. That mechanism is what makes a
one-variable change possible from a client holding only the names list, and it
is unaffected by the read below: a value somebody has looked at is still not a
value they send back.

The answer is the project, so a client that changed a variable renders the new
list without a second read. Variables land in the next release's snapshot, like
every other project setting.

A `fromSecret` names one of [the project's own secrets](secrets.md) — the
credentials Kitchen did not mint, written through a route of their own and
never read back. That is what a credential should be rather than a literal
`value`: the project's configuration then holds a reference, and rotating the
credential is one write that touches no configuration at all.

### A different value in one environment

`environments` is what the variable is in the environments it names, in place
of whatever everybody else reads:

```json
{"env": [
   {"name": "DATABASE_URL", "fromClaim": {"name": "shop-db", "key": "url"},
    "environments": [
      {"name": "shop-staging", "fromClaim": {"name": "shop-staging-db", "key": "url"}}]}]}
```

An entry takes one source — `value`, `fromSecret` or `fromClaim` — and it need
not be the kind the variable itself uses. An empty `value` is an empty string
there, on purpose.

- **Leaving `environments` out keeps what is stored**, even where the same
  write changes the variable's own source. A client that has never heard of the
  field cannot put staging back on production's database by saving something
  else. `[]` clears the entries, and a list replaces them.
- **An entry that is a name alone keeps what that environment reads**, be it a
  literal or a reference. Where there is nothing to keep it is a `400`, which
  is what a renamed variable meets.
- **Removing the variable removes its entries.** The list is still the whole
  list.
- **The environment has to be one of the project's**, or one its
  [pipeline](promotions.md) names that nothing has deployed into yet: the value
  has to be there before the first deploy, which is the one that runs the
  migrations. Anything else is a `400`. So is a preview, which takes
  `previewValue` or its claim's preview mode instead.
- **It belongs to the environment's name, not to the stage**, so it stays when
  the environment leaves the pipeline.

A variable that exists for one environment only is an empty string in the
others.

A project's read answers each entry as it does the variable — `set`, or the
reference — and the values route below adds the literals. A value set here
wins over `kitchen.json`, which can declare what every environment reads and
not what one does.

Like every variable it lands with the next release. What is already running
keeps its own until then, but **an environment refuses to move onto a release
made before its value was set** — a rollback, mostly — because that release
carries only what the others read. It stays on what it runs, `Ready=False` with
reason `EnvironmentValueMissing`, and
[redeploying it](environments.md#redeploying-what-is-already-there) makes a
release of the same commit that has the value.

### What a `fromSecret` may name

A reference is resolved in the project's application namespace, and that
namespace is not only the project's. Every build syncs the platform's own
credentials into it, because the build pod and the kubelet both need them
there: the registry's docker config as `kitchen-registry-<connection>` and the
git token as `kitchen-git-<connection>`, each shared by every project on that
Connection. A variable naming one would be this API handing back a credential
it is careful never to read back.

**So the `kitchen-` prefix is the platform's**, and a `fromSecret` naming one
is a `400` that says which rule it broke:

```json
{"error": "env var \"GIT_TOKEN\": fromSecret may not name \"kitchen-git-github\" — a Secret called \"kitchen-\"… in an application namespace is the platform's own…"}
```

Two names are outside the reservation, because they hold the project's own
content rather than the platform's: `kitchen-project-secrets`, the secrets
above, and `kitchen-project-files`, the content of [the project's secret
files](files.md). Everything else in the namespace stays referenceable — a
[claim's binding](claims.md), a Secret an external operator syncs in, a Secret
somebody created for this project.

The rule is the *name* rather than a lookup of what the namespace holds. A
variable is written before the Secret it reads at least as often as after —
the project's secrets object does not exist until its first secret is set, a
claim's binding arrives when its provider binds it — and a rule that consulted
the cluster would refuse those references for being early.

The same check runs in the operator, over the release an environment is about
to materialize. A Project written with `kubectl` never came through this API,
and a reference stored before this rule existed came through a door that had
none; either way the environment refuses to deploy it, and says so with
`Ready=False` and reason `EnvSecretRefRefused` rather than starting a pod that
reads the credential.

## Reading what a variable's own value is

`GET /projects/{name}/env` answers the same list with the literals on it. It
wants `developer`, where reading the project wants `viewer`.

```json
{"items": [
   {"name": "PUBLIC_URL", "set": true, "previewSet": true,
    "value": "https://shop.example.com", "previewValue": "https://preview.invalid"},
   {"name": "API_KEY", "set": false, "previewSet": false,
    "fromSecret": {"name": "shop-api-key", "key": "key"}},
   {"name": "DATABASE_URL", "set": false, "previewSet": false,
    "fromClaim": {"name": "shop-db", "key": "url"}}]}
```

**A literal is readable; everything a variable *points at* is not** (#598).
`value` and `previewValue` are cleartext the project typed, sitting on the
Project object where `kubectl get project -o yaml` has always shown them — so
declining to answer them cost a developer the ability to check what
`LOG_LEVEL` is set to and protected nothing. A `fromSecret` or a `fromClaim` is
the other kind: it comes back as the reference it names, and nothing on this
path reads the Secret or the binding behind it. A variable naming a reference
therefore carries no `value`, no `previewValue`, and `set: false` — including
in the case this API refuses to write and `kubectl` does not, where a literal
was left sitting beside a reference.

**Three things put it at `developer` rather than at `viewer`.** The role that
may already overwrite a literal is the one that may read it, so the read grants
no authority the write did not. A literal can be a URL with a token in it,
which is why the argument has to be made against the payload rather than
against the name of the route. And leaving the viewer's reads alone is what
keeps [the secrets list](secrets.md#reading-them) a `viewer`'s for the reason
it always was — it is names only.

**On an installation that keeps an audit log, the read is recorded**, as an
audit-pack export is: a `GET` leaves no other trace, and this is the one route
that hands a stored value back. Where `spec.compliance.audit` is off there is
no log to record it in — the same installation [the audit
routes](audit.md#when-there-is-nothing-to-read) answer `503` for — so the read
happens and nothing says it did.

```sh
curl -sS -H "authorization: Bearer $TOKEN" \
  "https://kitchen.apps.example.com/api/v1/audit?kind=ProjectEnvRead&project=shop"
```

The record names the variables whose literals were answered, how many the
project has, and never a value.

From a terminal it is `kitchen env list --values`, which is a flag rather than
the default for the same reason this is a separate route: a value on a terminal
is a value in scrollback and in a CI job's log.

## Acquiring a new digest

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/projects/home-assistant/acquisitions
```

The vendored equivalent of a rebuild, for a project with no commit to name. An
empty body means "ask the registry what the tag this project follows names
now, and take it". Naming a digest takes exactly that one:

```json
{"digest": "sha256:1f0c…"}
```

Answers `202` with the Build that will carry it — an *acquisition*: a Build
that resolves the digest, freezes it onto a Release and runs no builder. What
it resolved, from which reference, when, and what it replaced is on that
Build's `status.acquisition`, which is what
[the builds page](builds.md#a-build-that-acquired-an-image) is about.

**`admin`, where a rebuild is a `developer`'s.** A rebuild runs the commit the
project already has through the same builder. An acquisition takes a new
artifact from a third party's registry onto this platform, and the body may
name the digest outright — which is a decision about where the software comes
from rather than about running the build of it again.

Two refusals, both `400` and both saying which:

- A project **built from a repository** acquires nothing; what moves it is a
  commit, so the answer names `POST /projects/{name}/builds`.
- A `digest` that is not `sha256:` and sixty-four hex digits. The registry
  vocabulary has one spelling of a manifest digest, and guessing which
  algorithm a bare hex string meant is not the API's to do.

**Nothing here is needed for the ordinary case.** The platform polls: one
registry manifest HEAD per watched reference per
`Kitchen.spec.builds.imagePollInterval` (ten minutes by default), and an
acquisition where a tag has moved. This route is for the impatient and for a
vendor's own pipeline, which knows the digest it has just published and would
rather say so than be discovered.

**A project pinned to a digest is never polled**, and this route still works
on it: pinning means the platform will not move the project on its own, not
that it refuses to be moved.

## Who is on a project

Membership is a project `admin`'s to *change*, which is the point of it: adding
somebody to `shop` does not go through whoever installed the platform. An
operator holds `admin` on every project, so they can do it too — they need no
rule of their own here, and neither does anybody else.

**Reading the list is a `viewer`'s**, because knowing who else is on a project
is part of knowing what the project is: a viewer who opened the Members pane of
a project's Settings and was refused on load would be reading a screen about a
project they can otherwise see in full. Only the three writes want `admin`. The same split
applies to [the CI keys](#keys-for-ci), which are the same list with its
non-human half shown.

All four methods answer on one path, `/projects/{name}/members`, and it is the
readable form of `spec.access` on the Project:

```sh
curl -sS -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/projects/shop/members
{"items": [
   {"subject": "user_01H8X…", "email": "grace@example.com", "role": "admin"},
   {"subject": "user_01J2Q…", "email": "anna@example.com", "role": "developer"}]}
```

`subject` is the issuer's `sub` and is the canonical identifier; `email` is
informational, so a list of opaque strings still reads. (The two swap round for
an entry hand-written against an address — see
[AUTH.md](../AUTH.md#where-membership-lives) — where `subject` carries the address
and `email` is usually empty.)

**Adding somebody names them by address, and the platform resolves it.**

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"email": "anna@example.com", "role": "developer"}' \
  https://kitchen.apps.example.com/api/v1/projects/shop/members
{"subject": "user_01J2Q…", "email": "anna@example.com", "role": "developer"}
```

The address is turned into the account's `sub` at the identity provider before
anything is written, because the address is what a person can type and the
`sub` is what a token will actually carry. An address the identity provider
does not know is a `404` — *they have to sign in to Kitchen once before they
can be given a role on a project* — rather than a grant that would sit on the
project matching nobody. Somebody who is already a member is a `409`; change
their role rather than adding a second entry.

`subject` is the other way in, and takes an identifier as given:

```json
{"subject": "svc_ci", "role": "developer"}
```

That is for an identity with no address to resolve, and for an installation
federated to an issuer that serves no account directory, where resolving an
address answers `503` saying exactly this. Exactly one of `email` and
`subject` is required, and a `subject` that looks like an address is refused:
pass it as `email`, so it is resolved rather than stored as the weaker
verified-address grant. A CI key is a machine account and so is one of these
grants, but it is not written this way — [`POST
/projects/{name}/keys`](#keys-for-ci) creates the account, the credential and
the grant together, which is the only way to end up with all three.

**A member is addressed by `subject` in the body, not in the path**, on both of
the writes that change one:

```sh
curl -sS -X PATCH -H "authorization: Bearer $TOKEN" \
  -d '{"subject": "user_01J2Q…", "role": "admin"}' \
  https://kitchen.apps.example.com/api/v1/projects/shop/members

curl -sS -X DELETE -H "authorization: Bearer $TOKEN" \
  -d '{"subject": "user_01J2Q…"}' \
  https://kitchen.apps.example.com/api/v1/projects/shop/members
```

A `sub` is opaque and may contain `/`, `%` or `#`; every path segment this API
addresses an object by is a Kubernetes name, and adding a percent-encoding rule
that only bites on the accounts with awkward identifiers is worse than a
`DELETE` that carries a body. `PATCH` answers `200` with the grant, `DELETE`
answers `204`, and a subject the project has no grant for is a `404`.

**The last `admin` cannot be removed or demoted.** Both writes refuse with a
`409` that says what would fix it:

```json
{"error": "anna@example.com is the only admin on shop, and a project with no admin has nobody left who can add one: make somebody else an admin first, then remove this one"}
```

An operator is not counted as a substitute. They could indeed repair such a
project, but a project whose only listed admin is gone is exactly the abandoned
project the rule exists to prevent: everyone working on it would have to go and
find an operator to get anything changed, which is the bottleneck self-service
membership was built to remove.

Every membership write is recorded in the [audit log](./audit.md#the-audit-log) as an update
to the `Project`, with the member, the role and whether they were added,
changed or removed. A grant is the most consequential thing an admin can do to
a project short of deleting it, and — like a deletion — removing one leaves no
trace anywhere else once the entry is gone. The writes also carry the caller's
`resourceVersion`, so two admins editing the list at the same time get a `409`
rather than one of them silently overwriting the other's decision.

## Keys for CI

A key is a member of the project, so its routes sit next to the membership
ones and want the same roles: **`admin` to issue or revoke one**, because that
is adding and removing a member, and **`viewer` to list them**, because the
listing is the membership list with its non-human half shown and carries no key
value — only the prefix the issuer keeps of one, which is useless as a
credential.

**A key is owned by a machine account created for it.** That is the part worth
knowing, because the obvious reading is wrong: the identity provider's api-key
plugin runs with `enableSessionForAPIKeys`, and the session it mints for a key
is a session for *the account the key belongs to*. So the `sub` in the token a
key is exchanged for is its owner's, and granting "the key's subject" a role
would grant it to whoever created the key, on their own account. Every key
therefore gets an owner of its own — an account that is not a person, holds
that one key, and exists only to have a `sub` the project can grant a role to.

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "nightly"}' \
  https://kitchen.apps.example.com/api/v1/projects/shop/keys
{"name": "nightly", "subject": "user_01K4M…",
 "email": "shop.nightly@machines.kitchen.local", "role": "developer",
 "prefix": "9f3a1c", "created": "2026-08-19T09:12:44Z",
 "key": "9f3a1c…"}
```

**`key` is in that response and in no other.** It is stored hashed, exactly as
every other key at the issuer is, so a lost key is deleted and reissued rather
than looked up. Every read answers the `prefix` alone, which is enough to tell
two keys apart and useless as a credential.

**Creating writes both halves, or neither.** The key at the issuer and the
grant in `spec.access` are the whole of the feature: a key nothing has granted
anything to authenticates and can do nothing, which reads as a broken platform.
So if the grant cannot be written the key is taken back before the request
answers, and in the one case where it cannot be taken back either, the error
says so and names the key rather than leaving a credential nobody knows about.

`role` is optional and defaults to `developer`. `viewer` is the other value, for
a key that only reads; `admin` is refused, because admin is the role that issues
keys and a credential in a build pipeline that can mint its own successors is one
nobody can account for. A narrower role than `developer` — a `deployer` that can
build and promote and nothing else — is
[deliberately open](../AUTH.md#machine-accounts) and would arrive as another value
here.

**What that refusal is not**, and it was read as this for as long as it was the
only answer: it is not a rule that nothing may automate an admin's work. A
project key cannot hold `admin` because it lives in a build pipeline several
people can edit, and because it would then be able to issue more of itself.
Somebody who *is* an admin automating their own work is a different question,
and it has its own credential — a [personal key](accounts.md#personal-keys),
issued from a browser sign-in, carrying every role its holder has and expiring
within ninety days. The rule survives intact: a personal key cannot issue
another personal key either, because no credential can.

That reasoning has one other consequence, and it is why `POST /projects`
refuses a key: **a machine account may not create a project.** Refusing to
issue an `admin` key means nothing if a key can create a project it is already
the admin of and issue keys there instead. It is also the only route that asks
what kind of account is calling rather than what role it holds — everything
else about a key is an ordinary grant on an ordinary project. See
[AUTH.md](../AUTH.md#machine-accounts) for how the distinction is drawn, and
why it never grants anything.

**A key name is a DNS label**, lowercase letters, digits and dashes, at most 32
characters — it addresses the key in the path, and it is half of the machine
account's own address at the issuer. One name per project: the same name twice
is a `409`, because two credentials behind one grant would make "revoke that
key" ambiguous. The clash is decided against the issuer's own list *before*
anything is recorded, so the audit log never carries "the key `nightly` was
issued for `shop`" for a request that issued nothing.

```sh
curl -sS -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/projects/shop/keys
{"items": [
   {"name": "nightly", "subject": "user_01K4M…",
    "email": "shop.nightly@machines.kitchen.local", "role": "developer",
    "prefix": "9f3a1c", "created": "2026-08-19T09:12:44Z",
    "lastUsed": "2026-08-19T09:40:02Z"}]}

curl -sS -X DELETE -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/projects/shop/keys/nightly
```

`role` on a listed key is read from `spec.access`, not from anything stored on
the key. A key listed with no role is one whose grant has been removed — it can
authenticate and do nothing, and the listing says so rather than hiding it.

**`DELETE` revokes and un-grants, in that order**, and answers `204`. The
credential goes first because that is the half that matters: a grant naming an
account that no longer exists is a line to tidy up, and a key that still works
is not. Both writes are recorded in the [audit log](./audit.md#the-audit-log) as updates
to the `Project`, the same way a membership change is.

**Keys and people are one list.** A key's grant appears in
`GET /projects/{name}/members` like anybody else's, carrying `"kind": "key"`
and the key's name so it reads as what it is rather than as a stranger with an
odd address:

```json
{"subject": "user_01K4M…", "email": "shop.nightly@machines.kitchen.local",
 "role": "developer", "kind": "key", "name": "nightly"}
```

`kind` is derived from the address and is a display rule only — no access
decision anywhere reads it, and a role is resolved from the subject alone.

An installation federated to an issuer of its own serves no key endpoints: all
three answer `503` saying so, because keys are that issuer's to hand out.

## Deleting a project

```sh
curl -sS -X DELETE -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/projects/shop
```

Answers `202`: the operator's finalizer deregisters the git webhook (unless
another project builds from the same repository through the same connection, in
which case the hook stays for that one), tears down the project's environments
(production included), garbage-collects its builds, releases, domains and
claims, and removes the application namespace. There is no undo, which is why
the dashboard makes you type the project's name first.

**A project other projects bind to is refused**, with a `409` naming them:

```json
{"error": "project pricing offers services that 2 other project(s) bind to — checkout, storefront — and deleting it takes the offerings with it, so every one of those bindings stops resolving. Have them drop the bindings first, or repeat the request with ?breakBindings=true to delete it anyway and leave their claims failing"}
```

Deleting a project takes its `offers` with it, and that is the one part of a
project's blast radius that belongs to somebody else — the finalizer is the
garbage collector for everything *this* project owns, and another team's
binding is not one of those things. `?breakBindings=true` says it anyway:

```sh
curl -sS -X DELETE -H "authorization: Bearer $TOKEN" \
  "https://kitchen.apps.example.com/api/v1/projects/pricing?breakBindings=true"
```

Nothing of the consumers' is touched — their claims are not deleted. They go
`Failed` on their next reconcile saying the project they bind to is gone,
which is the true state and the one they can act on.
