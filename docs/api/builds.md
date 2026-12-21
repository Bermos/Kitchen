# Kitchen — Builds

Starting a build, stopping one, and reading back what the platform recorded
about it: the layers it reused, the attestations it signed, and the quality
gates that ran over the artifact.

Part of the [REST API](../API.md), which carries the authentication, the
authorization model and the full route table these sections belong to.

## Triggering a build

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/projects/shop/builds
```

An empty body rebuilds the commit the project built last — a rerun after a
flaky build or a changed secret. To build a particular commit:

```json
{"sha": "abc123def456789", "branch": "main"}
```

The branch may be left out for a commit that has been built before; for one
that has not, it falls back to the project's production branch. Builds are
immutable, so a rebuild is always a new `Build` with a generated name
(`shop-bld-abc123def456-xk2p9`) rather than a mutation of the old one.

**A rebuild deploys the commit as built now, with today's settings.** A
commit's release is named after it (`shop-rel-abc123def456`) and cannot be
edited, so a rebuild that freezes anything else — a different image (a changed
build secret, a base image that moved, an image the registry no longer holds)
or a project setting changed since — cuts a release of its own beside it, named
after the commit plus a fingerprint of what it freezes
(`shop-rel-abc123def456-b-5c0ffee1`). It is routed exactly as a first build's
release would be: to the preview of its pull request, or to the project's
first target — directly, or through a promotion where that environment sets
requirements. Later stages take it by promotion, as they take any release. A
rebuild that freezes the same images and the same settings resolves to the
release already there and moves nothing. The build's `status.release` names
whichever it was.

Answers `201` with the new build.

`message` may be given alongside, and is split the way a message arriving on a
push is: the first line becomes the commit's **subject** and the rest its
**body**. Whatever a caller sends — a whole `git log` entry, trailers included
— reaches the `Build` as that pair.

**A build asked for here is never skipped.** A project with
[`skipUnchanged`](projects.md#skipping-a-push-that-changed-nothing) does not
build a push whose source did not change; a rebuild is what somebody reaches
for when that derivation is wrong, so it is not answered by the derivation. The
platform records who asked on the `Build` and builds it whatever the tree
objects say.

## A build that was skipped

A project that asked for
[`skipUnchanged`](projects.md#skipping-a-push-that-changed-nothing) answers a
push whose source did not change with a build in the `Skipped` phase:

```json
{
  "name": "shop-bld-abc123def456",
  "phase": "Skipped",
  "sourceTree": {
    "object": "6f3c1a9d0b7e4f52a8c1d3e5b7092f4a6c8d1e30",
    "path": "services/api",
    "matchedBuild": "shop-bld-99887766aabb"
  },
  "conditions": [
    {
      "type": "Ready",
      "status": "False",
      "reason": "SourceUnchanged",
      "severity": "info",
      "message": "nothing was built: this commit's source at services/api is byte-identical to the source shop-bld-99887766aabb built, so there is no new artifact to make"
    }
  ]
}
```

`sourceTree.object` is the git tree object at `<commit>:<path>` — the identity
of the source this project builds. It is recorded on **every** build of a
repository, not only a skipped one, because it is what the next push is
compared against; it is absent where the provider could not name it, and such a
build always runs.

`matchedBuild` is present exactly on a skipped build, and it is the whole of
what the skip asserts: *this commit changed nothing here since that build*.
Nothing else happened — no build job, no artifact, no release and no promotion
— and it is neither a failure nor a deployment. The `Ready` condition carries
`"severity": "info"` ([Conditions](../API.md#conditions)) so that a client
colours it from the API's own judgement rather than from a `False` it would
read as broken.

**It is over.** `POST /builds/{name}/cancel` answers `409` the way it does for
any finished build.

### What a skipped build means for evidence

A skipped build produces no artifact, so it invalidates none. **The evidence on
the artifact the last build produced stays exactly as current as it was**, and
the continuous re-evaluation sweep is not disturbed by one: the sweep walks the
release each environment is running, and a skipped build cuts no release and
moves no environment, so the pair's rescan clock keeps running from its own last
scan rather than restarting. That is the point rather than a side effect — the
artifact that is deployed is the artifact that was scanned, and rebuilding
byte-identical source would have produced a *different* digest with no evidence
on it at all. [COMPLIANCE.md §9.10](../COMPLIANCE.md) is the reasoning.

## A build that acquired an image

Not every build built something. A project whose software this platform did
not build is deployed by an **acquisition**: a `Build` that resolves what an
image reference names, freezes the digest onto a `Release`, and runs no
builder at all. It is still a `Build` because everything that reads a build
reads one — `status.artifact`, the evidence index, the quality gates, the
audit chain, the build screens and this API — and a `Release` with no build
behind it would orphan all of them at once.

Such a build carries no commit and an `acquisition` instead:

```json
{
  "name": "home-assistant-acq-9f2c1a4b7e08",
  "phase": "Succeeded",
  "git": {},
  "image": "ghcr.io/home-assistant/home-assistant@sha256:cd34…",
  "acquisition": {
    "reference": "ghcr.io/home-assistant/home-assistant:stable",
    "image": "ghcr.io/home-assistant/home-assistant@sha256:cd34…",
    "previous": "ghcr.io/home-assistant/home-assistant@sha256:ab12…",
    "trigger": "poll",
    "pinned": false,
    "resolvedAt": "2026-09-04T11:20:03Z"
  }
}
```

The five fields are one answer to one question — *why did this environment
change* — asked months later, when nobody remembers. `reference` is what was
followed, `image` what arrived, `previous` what it replaced, `resolvedAt` when
the registry was asked, and `trigger` what asked:

| `trigger` | |
|---|---|
| `seed` | The project was created, so what it named was acquired. There is no push to wait for |
| `poll` | The tag this project follows stopped naming the digest that was acquired |
| `request` | Somebody asked, through [`POST /projects/{name}/acquisitions`](projects.md#acquiring-a-new-digest) |

`pinned` is whether the project named a digest rather than a tag, which is how
a project says it does not want to be moved: a pinned reference is never
polled, so an acquisition of one is always something somebody asked for.

A build that **failed** carries the half of this it has: `reference` and
`trigger` are written before the registry is asked, so an acquisition that
could not reach one still says what it was following and what asked it to.
`image` and `resolvedAt` are absent, because nothing was resolved.

A unit's other vendored workloads are rows in `workloads` as they are for a
build, each carrying the `reference` it was acquired from beside the `image`
it resolved to. A workload this platform built has an `image` and no
`reference` — it was acquired from nothing.

### The poll, and what it costs

What corresponds to a push, for software with no commit, is a new digest under
a watched tag. The platform asks: **one registry manifest HEAD per watched
reference per `Kitchen.spec.builds.imagePollInterval`** — ten minutes by
default, `0` to turn it off — never a pull, and never at all for a reference
pinned to a digest. The estate is walked in batches so that a hundred vendored
projects do not arrive at their registries in the same second.

A registry that cannot be read is a build that **failed for a stated reason**,
which is the point: an image nobody can resolve should read like a build that
could not run, not like a platform that quietly stopped looking. It is exactly
one such build per outage — the project's `status.imagePoll.message` is the
record that it has already been said — and what is already running is not
touched. An environment serving the digest it acquired last month goes on
serving it, and rolling a vendored update back is the ordinary rollback,
because the `Release` froze the digest rather than the tag.

**This is deliberately not a registry webhook.** A webhook would answer the
same question with no polling, and would require every vendor's registry to be
able to reach this cluster — which the home lab this exists for cannot arrange
and a private installation should not have to. It stays available as a later
optimisation ([#306](https://github.com/Bermos/Kitchen/issues/306)); nothing
in the model above would change if it landed, because a webhook delivery would
create the same acquisition the poll creates.

## What a build says about its commit

```json
{
  "git": {
    "sha": "abc123def456789",
    "branch": "main",
    "message": "feat(api): answer a commit as a subject and a body",
    "body": "A build list is a table of subjects, so a message with a body\nunder it was being rendered into a row fourteen lines tall.",
    "author": "bermos",
    "pullRequest": 261,
    "committedAt": "2026-07-11T09:30:00Z",
    "commitUrl": "https://github.com/acme/shop/commit/abc123def456789",
    "branchUrl": "https://github.com/acme/shop/tree/main",
    "pullRequestUrl": "https://github.com/acme/shop/pull/261"
  }
}
```

`message` is **the subject alone** — the commit's first line — because every
surface that shows a commit shows it in a row: a build list, a release list,
the command palette, an audit pack. `body` is everything under it, absent for
the majority of commits that have none, and it keeps the shape it was written
in; a body longer than 4 KiB is cut, the repository keeping the whole of it.

A build recorded before the platform stored the two separately has the whole
message in its spec, which is immutable, and is answered here split the same
way — so no client has to know which it is reading.

### The date, and the links back to the source

`committedAt` is when the commit was made, as the provider reported it — **not
when the build was created**, which is the only date anything used to carry.
The two are the same for a push and can be months apart for everything else: a
project's first build is of a branch that was last touched whenever it was last
touched, and a rebuild or a redeploy is of a commit as old as it ever was. It
is absent where the provider did not say — a pull request event carries the
head SHA and no date on GitHub and Gitea — and absent is *unknown*, never now.

`commitUrl`, `branchUrl` and `pullRequestUrl` are where that commit, its branch
and its pull request are on the provider's own site. **The API composes them
and no client does**, because the host is a fact about the project's
[Connection](connections.md) rather than a constant: a GitLab or Gitea
connection can name a forge anybody self-hosted, and `github.com` is right for
one provider out of three. They are derived in `internal/gitprovider` beside
the API URL, from the connection's `apiUrl`, so the three clients get one
answer rather than three derivations of it.

Each is absent where there is nothing to link:

| Absent because | |
|---|---|
| The build has no commit | An acquisition, which links nothing |
| The project's connection is gone, or names a provider with no web routing | The repository is still named; only the link is missing |
| The commit is on no pull request | `pullRequestUrl` alone |

A pull request from a fork addresses **the fork** for its commit and its
branch, since that is the only repository the head commit is in, and the
project's own repository for the request itself.

## What one commit produced

A project is one deployable unit, and a unit can ship more than one image — a
repository with an API, a front end and a worker, each built from its own
directory. Those are [workloads of one project](processes.md), and one Build
produces all of them.

```json
{
  "image": "registry.example.com/kitchen/shop@sha256:1f0c…",
  "workloads": [
    {
      "name": "api",
      "phase": "Succeeded",
      "repository": "registry.example.com/kitchen/shop-api",
      "image": "registry.example.com/kitchen/shop-api@sha256:9f2c…",
      "dockerfileTarget": "api",
      "detectedFramework": "dockerfile",
      "job": "shop-bld-abc123def456-api"
    }
  ]
}
```

`image` is the project's own — the web process's — and `workloads` is one row
per workload that declared a build of its own. A project that ships one image
has none, and answers exactly as it always did.

`detectedFramework` on a row is what that workload's `strategy: auto` made of
its own directory — `dockerfile` where it found one, the framework it
recognised otherwise — and is absent for a workload that named its strategy.
The build's own `detectedFramework` is the project's image: a unit is several
directories, so it can have several answers.

Three things hold "one commit, one coordinated release" up:

- **They are created together.** Every workload's Job is created in one pass,
  so nothing can half-start a unit.
- **The Build is over when all of them are.** It succeeds only once every
  workload pushed, and the first one to fail fails the Build naming itself —
  three of four workloads a commit ahead of the fourth is worse than a deploy
  that did not happen.
- **The digests are frozen together.** The Release this Build writes records
  the image each workload was built to, so restoring that release restores
  that exact set rather than today's.

Each workload's image is pushed to a repository beside the project's own —
`<registry>/<project>-<workload>` — so everything a project pushes sorts
together and is covered by one credential, one retention rule and one quota.
Each caches separately too, since they share no layers.

**Every image carries its own evidence.** The attestation the platform
attaches — its build record, the builder's provenance and bill of materials,
and the quality gates that run — is made once per image, about that image's
own digest. Each row of `workloads` carries its own `artifact` and its own
`gates` beside the build's, and the release is attested only when every one of
them is. [An artifact's evidence](#an-artifacts-evidence) is where that is
spelled out.

## What the commit configured for itself

A repository can carry its own settings, in a `kitchen.json` at the project's
root directory. The build reads it at the commit under build, and reports what
it found:

```sh
curl -sS -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/builds/shop-bld-abc123def456
```

```json
{
  "name": "shop-bld-abc123def456",
  "project": "shop",
  "phase": "Succeeded",
  "config": {
    "path": "kitchen.json",
    "declares": ["build.strategy", "env.NODE_ENV", "processes", "runtime.port"]
  }
}
```

`config` is absent on a build whose commit carried no file, which is the
ordinary case and not a fault. When it is there, `declares` names every
setting the file took over from the project, in the dotted form the dashboard
and `kitchen config check` use. **It answers what was declared rather than
what it was declared as**: the values are already in the release this build
produced and on the environment running it, so a second copy here would be a
second thing to disagree with the first.

The settings a file may carry, and the ones it may not, are
[the configuration file's own page](../CONFIG.md). Two consequences show up
here rather than there:

- **A build fails when its file is wrong**, with `reason: ConfigInvalid` on
  the Ready condition and the sentence to fix in `message`. Bad JSON, a key
  nothing recognises and a declaration the file is not allowed to make are all
  final: the same commit will not parse differently on the next attempt, so
  the build fails rather than waiting. A repository that cannot be *read* is
  the other case and behaves as it does for framework detection — the build
  stays `Queued` with `SourceUnreadable`.
- **A conflict with the project fails the build after the image was pushed.**
  The file is read before the build and the release is written after it, and
  the one refusal that needs both is a variable the file gives a literal value
  to that the project binds to a secret or a resource claim. That is refused
  rather than resolved either way, with the same `ConfigInvalid`.

`kitchen config check` runs the same parser locally, with no credential and no
network, which is the cheaper place to find all of this out — see
[the CLI](../CLI.md).

## Which stage of the Dockerfile it shipped

```json
{"name": "shop-bld-abc123def456", "phase": "Succeeded", "dockerfileTarget": "web"}
```

`dockerfileTarget` is the stage the build was told to produce, absent for the
file's last stage — which is what a build ships when nothing says otherwise.
It is **what this build was given**, recorded when its job was created, not
what the project says today: the setting moves, the image does not, and a
screen that recomputed it would describe an artifact nobody built.

**Every image the commit produces has one.** The `dockerfileTarget` above is
the project's own — the web process's — and each row of `workloads` carries the
stage that workload's build was told to produce. One multi-stage file yielding
an API, a worker and a migration runner is exactly the case the setting exists
for, so which stage each image got is part of what this commit produced. There
is one chain behind every one of them: the workload's own
`build.dockerfileTarget`, else the commit's `kitchen.json` (`config.declares`
says when it declared one), else the project's setting — see
[processes](processes.md#which-stage-each-workload-ships).

Two failures belong to it, and both exist because the alternative is a
successful build of the wrong thing:

- **`reason: DockerfileTargetNotFound`** — the Dockerfile declares no stage by
  that name. Nothing reads the file before the build, so BuildKit is what
  discovers it; the message names the workload, its file, the stage asked for
  and where the name was declared. It is the repository's own failure, and
  reports on the commit as a failure rather than as a platform error.
- **`reason: DockerfileTargetNotSupported`** — the image is built with
  buildpacks, which has no stages at all. Nothing is built: a lifecycle handed
  a target could only ignore it, and an ignored target is the wrong image
  again. The message names the workload it is about. Clear the target, or build
  that workload with the `dockerfile` strategy.

`POST /connections/{name}/detect` answers the stages a Dockerfile declares, so
the choice can be made from what the file has rather than typed — see
[connections](connections.md).

## Cancelling a build

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/builds/shop-bld-abc123def456-xk2p9/cancel
```

The build job is deleted, pod and all; the `Build` itself stays, phase
`Cancelled`, with who cancelled it in its condition — Builds are the history of
who asked for what, so cancellation never removes one. A build that already
finished answers `409`, and so does one that was
[skipped](#a-build-that-was-skipped), which never started.

## Which pull request a build belongs to

`git.pullRequest` is the request the commit is part of, absent when it is part
of none the platform has heard of. It is what decides that a build's release
goes to a preview environment rather than nowhere.

It is not simply "which event created this build". A branch is usually pushed
before a request is opened for it, and every provider delivers the push first,
so the `Build` for the head commit is normally created by the push — with no
request anywhere in it. The request event that follows finds the build already
there and records itself on it, and this field answers from either source. The
build's `spec.git.pullRequest` in the cluster stays as the push created it,
because a Build's spec is immutable; the API reports what the platform knows,
not which webhook won the race.

Two consequences worth knowing:

- **A rebuild inherits it.** `POST /projects/{name}/builds` for a commit that
  has been built before copies the request across, so a rerun of a preview
  build is still a preview build.
- **The preview arrives whenever the request does.** A request opened days
  after the branch was pushed does not rebuild the commit: the release that
  build already produced is routed to the preview environment then.

## What a build reused

Every build carries `cache`, which is the platform's answer to "why did that
take four minutes":

```json
{
  "enabled": true,
  "warm": false,
  "ref": "harbor.example.com/kitchen/my-shop:buildcache",
  "mode": "max",
  "message": "nothing had been cached under harbor.example.com/kitchen/my-shop:buildcache yet, so this build had nothing to reuse"
}
```

`warm` is whether the cache existed when the build started, which is the honest
half: neither BuildKit nor the buildpacks lifecycle reports how many layers it
went on to reuse, so nothing here claims a hit rate. A cold build is not a
fault — it is the first of its scope, or the first after the cache was removed —
and `message` says which. `enabled: false` with a message is the platform having
turned the cache off for this build because the registry did not keep the last
one; without a message it is an installation that asked for no caching.

`mode` is empty on a buildpacks build: the lifecycle has one cache image and no
`max`/`min` to choose between.

## When the lockfile was not the one the build installed from

A JavaScript repository commits a lockfile so that the versions it was tested
against are the versions it ships. The platform has two buildpacks builders and
between them they read npm's lockfile, yarn's and pnpm's — a repository locked
by pnpm is built by Heroku's builder for exactly that reason
([which builder](../CRDS.md#which-builder-runs)). Two cases are left over, and a
build in either says so:

```json
{
  "type": "LockfileHonoured",
  "status": "False",
  "reason": "NoLockfileBuildpack",
  "message": "the build root is locked by pnpm, and no buildpacks builder that can build a vite project has a pnpm buildpack — its dependencies were resolved from package.json instead, so the versions built are not the versions the lockfile pins. Commit a package-lock.json or a yarn.lock to pin them, or add a Dockerfile and set the project's build strategy to one that suits it"
}
```

- **A front-end locked by pnpm.** A Vite, create-react-app or adapterless Astro
  build is served by NGINX, and the buildpack that configures it exists only in
  Paketo's builder — so the build cannot move to the one that reads pnpm's
  lockfile without producing an image with nothing to start.
- **Anything locked by bun**, which neither builder can install.

The condition is absent on every other build, and it is a **warning rather than
a refusal**: the build runs and usually succeeds. What it produces is an image
whose dependencies were resolved from `package.json` afresh, which is what those
repositories have been getting all along — and the two ways that goes wrong, a
version drifting under an application nobody changed and a stack trace from
inside npm on a repository that does not use npm, are both a long way from the
cause.

## What a build pod holds, and what the repository can read

A build runs the repository's own code — its Dockerfile, or the buildpacks that
read it — so which credentials are in the pod is part of what the API is
answering when it says a build ran. Nothing here is readable through the API:
the platform never reads a credential back. It is written down because the
answer decides what a commit can reach.

**The commit is fetched by a container of its own, in both strategies.** A
build pod starts with a `clone` init container: it holds the git Connection's
token, mounted from a Secret as a file, and reads it through an askpass helper
so the token reaches no argument, no URL and no pod spec. It has exited before
anything out of the repository runs, and it is the only container in the pod
that ever holds that token.

**So a Dockerfile can read no git credential at all.** BuildKit can fetch a git
context itself, and did until #425 — but the only way to give it a credential
for a private repository is `--secret id=GIT_AUTH_TOKEN`, and a build secret is
addressed by id *from inside the build*: any `RUN --mount=type=secret,id=GIT_AUTH_TOKEN`
in the repository's own Dockerfile would have read it back out. That token is
the **Connection's**, shared by every project pointed at it, so it reads every
repository the Connection reads. The builder is handed the checkout as a local
directory instead and is given no build secret of any kind. A Dockerfile that
needs a private dependency needs a credential of its own, in the environment's
variables or a project secret — not the platform's.

What a Dockerfile can still read is the checkout it is being built from: the
build root of the commit under build, and nothing above it. The registry
credential the builder pushes with is in the builder's filesystem rather than
the build's, which is a boundary BuildKit draws for itself — a `RUN` step is a
container of its own and cannot see the daemon's mounts.

**A buildpacks build splits the registry credential the same way** (#424): the
`detector` and `builder` phases run the buildpacks, which run the repository's
own build, and mount no registry credential at all. `restorer` only reads, so
it mounts one that cannot push where the registry issues one. `exporter` and
`analyzer` hold the credential that can — `exporter` because it pushes, and
`analyzer` because the lifecycle hands it the output tag and has it verify
write access to that tag before the build starts (#534). See
[connections](connections.md) for how a registry says whether it can issue the
read-only one.

## Why a build failed

A build in phase `Failed` carries `failure`:

```json
{
  "container": "builder",
  "exitCode": 51,
  "reason": "Error",
  "message": "builder exited 51",
  "log": [
    "Paketo Buildpack for Web Servers 0.24.0",
    "ERROR: failed to build: exit status 1"
  ]
}
```

The Kubernetes Job behind a build reports `Job has reached the specified
backoff limit`, which is true of every failed build there has ever been. This
is the answer to the question that sentence leaves.

`container` is the one that ended the build, and it is the useful half:
Kitchen's build pods clone in an init container and build in another, so
`clone` and `builder` are two different diagnoses. On a buildpacks build the
lifecycle is five containers of its own — `analyzer`, `detector`, `restorer`,
`builder`, `exporter` — so the container names the phase: a `builder` that
exited is the repository's own build, an `exporter` that did is the push. `exitCode` is absent when
nothing exited — a pod evicted before it ran, or an image that would not pull —
and `reason` is then the kubelet's or the scheduler's own word for it
(`Evicted`, `DeadlineExceeded`, `ImagePullBackOff`, `Unschedulable`), kept
unchanged so that searching for it finds this build.

`log` is a copy of the last lines that container printed, taken when the
failure was observed. It is not the log: the whole of it is at
`GET /builds/{name}/logs`, which is what to read while a build is running and
afterwards. What the copy is for is the case the log store cannot serve — a log
collector that never started, or a build that failed before its first line was
shipped — where those lines are the difference between a diagnosis and a
shrug.

Not every failed build has one. A build refused before it ever had a pod — an
unsupported strategy, a commit refused for want of review — has no container to
name, and its `Ready` condition carries the reason instead.

The field is on the build, which means it is readable by anyone who may read
the project. Reading the pod it was taken from is the operator's, and a build
that failed is not the operator's problem.

### A build that ran out of memory

One failure says something the exit code alone cannot, and it is the reason the
platform bounds a build at all:

```json
{
  "container": "buildkit",
  "exitCode": 137,
  "reason": "OOMKilled",
  "message": "buildkit ran out of memory: it reached the platform's 4Gi build ceiling and was killed. Either the build holds less at once, or an operator raises builds.resources.memory on the Kitchen object — that ceiling times the build concurrency is what the platform's builds may take from the cluster"
}
```

The `Ready` condition's reason is `BuildOutOfMemory` rather than `BuildFailed`,
and the commit's check is a failure rather than an error — the build ran, and
what it asked for was more than a build may have. Both shapes of the ending are
read the same way: the kubelet says `OOMKilled` when the builder itself was
killed, and gives the generic `Error` with exit `137` when a child of it was,
which is the common case for a front-end build that runs out of memory inside a
subprocess.

The ceiling is `spec.builds.resources` on the `Kitchen` object — `buildCPU` and
`buildMemory` on [`PATCH /settings`](./settings.md#settings) — and it is the
operator's, not a project's. A project that could raise its own would be a
project that could evict its neighbours.

### A build that ran out of time

`DeadlineExceeded` is the other ending nothing about the commit caused. It is
the Kubernetes job controller's word for a Job that was still active when its
`activeDeadlineSeconds` passed, and what decides that number is
`spec.builds.timeoutMinutes` on the `Kitchen` object — `buildTimeoutMinutes` on
[`PATCH /settings`](./settings.md#settings), 60 minutes by default.

An hour is far past anything the platform is meant to build, which is the point
of it: the deadline exists so that a build has an end at all — a builder waiting
on a registry that never answers would otherwise hold a build slot forever — and
not as a time budget. Where an installation's builds legitimately take longer,
a cold-cache monorepo or a Rust workspace on a small node, raising the setting
is the answer; `0` clears the deadline entirely, which leaves ending a runaway
build to whoever notices it.

A change reaches builds started after it. The deadline belongs to the Job, and a
Job's is immutable once it exists, so the build in flight keeps the number it
was created with.

### A build whose push the registry abandoned

A registry that runs out of room partway through a push throws away the upload
it had accepted, and the builder then hears one of two things in the registry's
protocol vocabulary: that the upload it is still writing does not exist
(`blob upload unknown to registry`), or that the blob it finished does not match
its digest (`provided digest did not match uploaded content`). Neither says
anything about space, and on their own both read as a flaky registry. A build
whose log ends in either has its message restated:

```json
{
  "container": "buildkit",
  "exitCode": 1,
  "reason": "Error",
  "message": "buildkit could not push the image: the registry at registry.example.com discarded an upload it had already accepted (\"blob upload unknown to registry\"). A registry does that most often when its storage is full, and the same push fails the same way until there is room. This build pushes to the platform's own registry: the platform's Storage screen shows how full the registry's storage is, and can grow it",
  "log": [
    "error: failed to solve: failed to push registry.example.com/shop:59a47e2ac570: unknown: blob upload unknown to registry"
  ]
}
```

Both are the OCI distribution spec's own messages, so they are recognised the
same way whichever builder relayed them — BuildKit's `unknown: …` and the
buildpacks exporter's `BLOB_UPLOAD_UNKNOWN: …` alike. A builder that filled its
*own* disk says `no space left on device` about a path inside the build, which
is the repository's failure and is left as it is.

The last sentence is there only when the project pushes to the platform's own
registry, through the Connection the platform seeded for it. That registry's
volume is one of the platform's own: [`GET /platform/storage`](./platform.md#storage)
shows how full it is, and `POST /platform/storage/claims/{name}/resize` grows
it. For any other registry the message names the host and stops: where that
registry keeps its images is not something the platform knows. The `Ready` condition's reason stays
`BuildFailed`; the build ran, and the image it made had nowhere to go. The log
copy keeps the builder's own line, so the registry's exact words are still
there to search for.

## A build that says Running and is not moving

A build whose Job has never created a pod carries a `Stalled` condition:

```json
{
  "type": "Stalled",
  "status": "True",
  "reason": "JobHasNoPod",
  "message": "the build job has created no pod: Error creating: pods \"shop-bld-a0bb…-x\" is forbidden: violates PodSecurity \"baseline:latest\"",
  "lastTransitionTime": "2026-08-26T09:14:11Z"
}
```

This is the one failure a build's own status used to be silent about. Pods
refused before they exist are counted nowhere — `status.failed` on the Job
stays 0 and no `JobFailed` condition is ever written, because the job
controller is still retrying — so the build reported `Running` for as long as
anybody left it there, and the only record of the reason was a `FailedCreate`
event on the Job. The reconciler now reads that event and puts it here.

It is a condition rather than a phase because the build may still recover: a
quota someone is raising, a namespace label someone is fixing. `status`
returns to `False` the moment a pod exists, and the condition is **removed
entirely** once the build ends: a `Stalled` condition on a build that
succeeded and pushed an image is a fault report on a build that worked, and it
was read as one (#442). What does not happen is waiting forever — a build with
no pod for ten minutes is failed, with this message, and `failure.reason` is
`JobHasNoPod`.

**"No pod" is settled against the pods, not against the Job's counters.** The
counters are the job controller's summary and it writes them a moment behind
the pod: `active` counts only pods that are pending or running, so a pod that
has just *finished* is counted nowhere at all until `succeeded` catches up.
Believing the counters alone put this condition on almost every build the
platform ran, the successful ones included. A Job the counters have nothing to
say about is now settled by listing its pods, which cannot be behind.

`lastTransitionTime` is when the stall started; the message deliberately
carries no elapsed time, so that a stuck build is not rewriting its own status
every half minute.

Failing a stalled build also deletes its Jobs, every image of the commit's
rather than only the project's own. Nothing else the platform fails does that,
and the reason is particular to this one: a stalled Job is still active, so
whatever was refusing its pods can stop refusing them a minute after the build
was failed, and the Job would then build and push an image that no build,
release or environment refers to. There is nothing to lose by deleting it — a
Job with no pod has no log — where an ordinary failed build's Job is exactly
where its log comes from. Once a build is failed for a stall, raising the quota
does not revive it; rebuilding the commit is what builds it.

## An artifact's evidence

`GET /builds/{name}/attestations` answers everything attached to what the
build produced:

```json
{
  "subject": "registry.apps.example.com/shop@sha256:9d3f…",
  "verified": true,
  "attestations": [
    {
      "predicateType": "https://kitchen.bermos.dev/attestation/build-record/v1",
      "statement": {"_type": "https://in-toto.io/Statement/v1", "subject": [...], "predicate": {...}},
      "envelope": {"payloadType": "application/vnd.in-toto+json", "payload": "…", "signatures": [...]},
      "verified": true,
      "keyIDs": ["9f2c…"],
      "digest": "sha256:41a0…"
    }
  ]
}
```

`verified` on the set says whether signatures were checked at all, and on each
attestation whether one was accepted — a listing and a verification are
different things and a client that could not tell them apart would eventually
treat one as the other.

A build that produced no artifact digest answers `409`: it is a build nothing
can be said about, which is not the same as one with no evidence. A registry
that cannot be asked answers `502`.

**It answers about one image, and `?workload=` says which.** A commit that
builds several images produces one artifact per workload, each attested about
its own digest, so there is no single answer to "what is attached to this
build". Without the parameter you get the project's own image — which is what
this endpoint has always answered and the only image a single-workload project
has; `?workload=api` gets the API's. Naming a workload the build never
produced answers `400`, saying what it did produce; naming one that pushed no
image answers `409`.

```sh
curl -sS -H "authorization: Bearer $TOKEN" \
  "https://kitchen.apps.example.com/api/v1/builds/shop-bld-abc123def456/attestations?workload=api"
```

`kitchen attestations shop-bld-abc123def456 --workload api` is the same read.

The endpoint is a convenience. Everything it returns lives in the registry
against the artifact's digest, as DSSE envelopes attached through OCI 1.1
referrers, and is readable by anything that speaks them.

What is attached to a successful build is Kitchen's own build record and, from
the builder, SLSA provenance and a bill of materials — the last two harvested
from what BuildKit pushed and countersigned by the platform, because BuildKit
leaves them unsigned. The build itself carries an index of them without a
registry round trip, on `artifact.evidence`:

```json
"artifact": {
  "repository": "registry.apps.example.com/shop",
  "digest": "sha256:9d3f…",
  "attested": true,
  "keyID": "9f2c…",
  "evidence": [
    {"predicateType": "https://kitchen.bermos.dev/attestation/build-record/v1",
     "kind": "buildRecord", "source": "platform", "manifest": "sha256:41a0…"},
    {"predicateType": "https://slsa.dev/provenance/v1",
     "kind": "provenance", "source": "builder", "manifest": "sha256:41a0…"},
    {"predicateType": "https://spdx.dev/Document",
     "kind": "sbom", "source": "builder", "manifest": "sha256:41a0…"}
  ]
}
```

`kind` is a label derived from the predicate type so that a client does not
have to carry the vocabulary; the URI travels with it because the URI is the
authority. `source` says who made the claim — the platform signs both, so the
signature cannot tell them apart, and a claim about what a build did is worth
more when the thing that did the building made it.

`sourceType` says where the artifact's evidence came from: `built` for an
image this platform produced, `vendored` for one it only pulled. It is
published rather than implied because a reader has to be able to tell them
apart without knowing which release of Kitchen wrote the field.

`user` is the image's own `USER`, read from its config with the credential the
image was pushed or pulled with — `node`, `nonroot:nonroot`, `1001`, or empty
for an image that declares none and so runs as root. Empty also means "not
read": an installation whose registry could not be reached records nothing
rather than a guess, and nothing downstream reads the absence as root.

It is recorded because `runAsNonRoot` cannot be honoured without it. That
setting makes the kubelet *verify* the image does not run as uid 0, and it can
only do that against a uid — a name is resolved inside the image, where the
kubelet cannot look — so a project that declares the platform's own
recommended posture with `USER node` has every pod refused with "cannot verify
user is non-root". A build whose project asks for `runAsNonRoot`, names no
`runAsUser`, and produces or acquires an image whose user is a name is
**failed** with `reason: ImageUserUnverifiable`, naming the workload, the
image, the user found in it and `runAsUser` as the fix — before a Release
exists and long before a pod is refused where nobody can see it (#393). An
image whose `USER` is a number needs no help and is never refused, which is
why this is decided here rather than at the API.

The question is asked **per workload**, against the posture that workload
actually runs under: the project's `runtime.security` with its own
`security` merged over it (#399). A workload whose own `runAsUser` is the
right number for its image is left alone even where the project names none,
and one whose inherited `runAsNonRoot` has no uid behind it is failed naming
that workload alone — the evidence is already per artifact, and this reads it
against the declaration that applies to it.

A second refusal is made at the same moment and for the same reason. A Cloud
Native Buildpacks image starts the process type its buildpacks declared, and
an application whose buildpacks declared none cannot start at all: the
launcher exits with *"when there is no default process a command is
required"*, and the pod repeats that for as long as the environment exists. A
build whose image was made with buildpacks, whose
`io.buildpacks.build.metadata` label carries no process type, and whose
workload supplies no `command` is **failed** with `reason:
NoDefaultProcessType`, naming the workload, the image and the field that
settles it (#440). It is asked per workload; a Dockerfile image is never
asked, and a label the platform could not read refuses nothing.

Supplying that `command` works on a buildpacks image because it is handed *to*
the launcher rather than written in place of it — see
[CONFIG.md](../CONFIG.md#what-command-means-under-each-strategy).

### An artifact the platform did not build

A vendored artifact — a project whose source is an image, or one workload of a
unit that names its own (see [projects.md](projects.md)) — has no build record
and no builder to ask for provenance. What it carries instead is three other
things, and the source on each says which:

| `source` | What it is |
|---|---|
| `vendor-asserted` | Something the publisher attached to the digest — SLSA provenance, an SBOM — checked to describe *this* digest, restated about it and countersigned by the platform. The platform's signature means "this is what the vendor said, unaltered", never "this is true" |
| `platform-observed` | Something the platform worked out about an image it only pulled: the adoption record below, and a bill of materials where the vendor published none |

The generated bill of materials carries SPDX's or CycloneDX's predicate type
like any other — it has to, or the rescan pass and `require-sbom` would not
read it — so the two are told apart by the signed adoption record and by
`source`, rather than by a naming convention.

`artifact.upstream` is the adoption itself: where the image came from, who
admitted it onto this installation, and what became of the vendor's own
signature.

```json
"artifact": {
  "repository": "ghcr.io/home-assistant/home-assistant",
  "digest": "sha256:1c9a…",
  "sourceType": "vendored",
  "attested": true,
  "upstream": {
    "reference": "ghcr.io/home-assistant/home-assistant:2026.9.1",
    "admittedBy": "ana@example.com",
    "admittedAt": "2026-09-04T09:12:00Z",
    "signature": "verified",
    "signatureIdentity": "releases@home-assistant.io",
    "vendorAttestations": 2
  },
  "observedSBOM": {"phase": "Completed",
                   "generator": "anchore/syft:v1.18.1@sha256:b8c170b8e51bfc4779ec3ef4399942c57290f5ce76a9c3af564c9d00d4946a6b",
                   "predicateType": "https://spdx.dev/Document"},
  "evidence": [
    {"predicateType": "https://slsa.dev/provenance/v1",
     "kind": "provenance", "source": "vendor-asserted", "manifest": "sha256:d1e2…"},
    {"predicateType": "https://kitchen.bermos.dev/attestation/artifact-adoption/v1",
     "kind": "other", "source": "platform-observed", "manifest": "sha256:d1e2…"}
  ]
}
```

**`signature` has three values and only two of them are about a check.**
`verified` means a signature over this digest checked out under the key the
project or its pulling Connection named. `unverifiable` means a signature is
attached and the platform could not establish that it is the one this project
asked for — most often because no key is configured, which the message says.
`none` means **the vendor publishes no signature**, which is the ordinary
state of most published images and is recorded as a fact rather than as a
failure. A status that could only say yes or no would report those two last
cases in one word.

An identity alone never produces `verified`: a keyless signature's certificate
is a claim by whoever issued it, and Kitchen holds no Fulcio root to chain it
to. Configure `signature.publicKeyRef` on the image source to make a
`verified` result reachable — [projects.md](projects.md) has the field, and
[COMPLIANCE.md §18](../COMPLIANCE.md) has the whole model.

**Where the evidence goes, and when it cannot.** Evidence is attached to the
artifact's own digest in the artifact's own repository, with the credential the
image is pulled with — the same rule a built artifact follows. A vendor's
public registry does not accept writes from its readers, so an image pulled
from one carries no attached evidence and `artifact.message` says so. The
adoption facts on `artifact.upstream` are recorded either way, because they
cost no registry write: the two questions a vendored digest can actually
answer — who brought it in, and did the signature check out — are answerable
about a public image nobody can attach anything to.

### One evidence record per image

A unit's other images carry the same object, on their own row:

```json
"workloads": [
  {
    "name": "api",
    "phase": "Succeeded",
    "image": "registry.apps.example.com/shop-api@sha256:be21…",
    "artifact": {
      "repository": "registry.apps.example.com/shop-api",
      "digest": "sha256:be21…",
      "sourceType": "built",
      "attested": true,
      "keyID": "9f2c…",
      "evidence": [{"predicateType": "https://slsa.dev/provenance/v1",
                    "kind": "provenance", "source": "builder", "manifest": "sha256:7c04…"}]
    },
    "gates": [{"name": "trivy", "phase": "Completed", "source": "platform", "attested": true}]
  }
]
```

The build record signed for a workload's image carries a `workload` key and
that workload's own strategy and detected framework; the project's own image's
carries neither, and is character for character the record it has always been.
That is deliberate: this is not a re-attestation of everything already
shipped.

**The release-level answer is per artifact**, and it is on the release rather
than here — see [environments and releases](environments.md#is-this-release-attested).

## How a change was reviewed

A build carries what the git provider said about how its commit arrived, on
`source`:

```json
"source": {
  "provider": "github",
  "pullRequest": 42,
  "title": "Add checkout flow",
  "author": "alice",
  "mergedBy": "bob",
  "approvers": ["bob"],
  "selfApproved": false,
  "independent": true,
  "required": true,
  "checkedAt": "2026-08-19T10:02:11Z"
}
```

Every field is the provider's claim rather than the platform's observation,
which is why `provider` travels with them. `required` says whether the project
demanded review for this commit, so a build carrying none reads as "not asked
for" rather than "asked for and missing"; `selfApproved` and `independent` are
separate because a change its author approved has been approved, and whether
that is acceptable is a policy question.

`message` explains a check that could not be made — a provider outage, a
connection with no such capability. That is not a finding about the commit and
does not refuse anything.

A project sets `requirePullRequest` through `PATCH /projects/{name}`, which
needs `admin`. Where it is set, a production-branch commit the provider cannot
associate with an independently approved pull request is refused **before the
build job is scheduled**: the Build exists with reason `SourceUnreviewed` and
never runs. Accounts on the platform's `compliance.machineIdentities` allowlist
are exempt, and every use of the exemption is an audit record.

## Quality gates

A build carries what each gate did on `gates`, beside its artifact:

```json
"gates": [
  {"name": "trivy", "phase": "Completed", "source": "platform",
   "predicateType": "https://kitchen.bermos.dev/attestation/quality-gate/v1",
   "attested": true, "finishedAt": "2026-08-19T22:41:07Z"},
  {"name": "sast", "phase": "Failed", "source": "platform", "attested": false,
   "message": "the gate did not run: the scanner exited 137"}
]
```

`Completed` means the gate **ran**, whatever it found — a scanner reporting a
hundred critical vulnerabilities has completed, because it did its job.
`Failed` means it did not run and nothing is known either way. Nothing here
says whether the findings were acceptable: gates record facts, and whether a
fact is disqualifying is a property of the environment being deployed to.

**A gate is a claim about an image, so each one runs once per image the commit
produced.** `gates` above is the project's own image's; each row of
`workloads` carries its own `gates` for its own artifact, under a Job of its
own. A run that failed names the image it failed on — `workload api: the gate
did not run: the scanner exited 137` — because "the gate did not run" beside
four workloads that did is not an answer. The project's own image's messages
are unchanged, which is what a single-workload project reads.

`POST /builds/{name}/gates` ingests a result that was produced somewhere else —
typically a scanner the application's own CI already ran:

```json
{
  "gate": "trivy",
  "workload": "api",
  "version": "0.58.0",
  "format": "trivy-json",
  "findings": { "Results": [ ... ] }
}
```

`workload` names which image of the unit the gate ran over, and is absent for
the project's own — the only image a single-workload project has. A result
about one image says nothing about the others, so it is recorded against the
one it names and nothing else: the row lands in that workload's `gates` and
the attestation on that workload's digest.

The findings are carried unmodified into a signed attestation attached to the
artifact's digest, and the answer says where it went. It is the one endpoint
whose body is not a handful of fields, so it takes up to 16 MiB rather than the
API's usual megabyte: a container scan of an ordinary application runs to
several.

The result is recorded as **reported by** the authenticated caller, and the
Build's `source` for it is `external`. The platform's signature means these
bytes were submitted by that identity at that moment and have not changed
since — not that the findings are true. A submission does not overwrite a gate
of the same name that the platform ran itself.

A build with no artifact digest answers `409`; a registry that cannot be
written answers `502`; an installation holding no signing key answers `409`,
because storing an unsigned result would leave something in the registry that
looks like evidence and is not. A `workload` the build never produced answers
`400`, saying what it did produce.

## Exploitability assertions (VEX)

A gate or a rescan says what was **found**. A VEX statement says whether the
finding **applies here**: the component is not present, the vulnerable code is
not in the execute path, a mitigation is already in place. Without it, a daily
rescan of a real dependency tree produces enough noise that people stop
reading it.

`POST /builds/{name}/vex` attaches an [OpenVEX](https://openvex.dev) document
to the build's artifact:

```json
{
  "document": {
    "@context": "https://openvex.dev/ns/v0.2.0",
    "@id": "https://shop.example/vex/2026-08-24",
    "author": "security@shop.example",
    "timestamp": "2026-08-24T09:00:00Z",
    "statements": [
      {
        "vulnerability": {"name": "CVE-2026-1"},
        "products": [{"@id": "pkg:oci/shop@sha256:…"}],
        "status": "not_affected",
        "justification": "vulnerable_code_not_in_execute_path",
        "impact_statement": "the parser is never reached from our entry points",
        "expires": "2026-11-24T00:00:00Z"
      }
    ]
  }
}
```

The document is carried **verbatim** into a signed attestation under OpenVEX's
own predicate type — not a Kitchen one, so `cosign download attestation` reads
it back with the platform out of the loop. The predicate type is the submitted
document's own `@context`, which is how OpenVEX versions itself: a v0.1.0
document is attested as v0.1.0 rather than relabelled, because the URI is what
says which vocabulary to read a document with and rewriting it would be the
platform editing somebody else's assertion. `predicateType` on the `201` says
which one was used, and every reader here matches by prefix. Statuses are
`not_affected`, `affected`, `fixed` and `under_investigation`.

**`not_affected` requires a justification from OpenVEX's enumeration**:
`component_not_present`, `vulnerable_code_not_present`,
`vulnerable_code_not_in_execute_path`,
`vulnerable_code_cannot_be_controlled_by_adversary` or
`inline_mitigations_already_exist`. Free text in `impact_statement` or
`status_notes` is carried beside a justification and never instead of one — a
suppression whose reason cannot be counted cannot be reviewed in aggregate — and
a document that gives only free text answers `400` naming the enumeration.

`expires` is **Kitchen's term and not OpenVEX's**, read off a statement or off
the document as a default for all of its statements. It is inside the signed
bytes rather than beside them: an expiry supplied out of band would be an
unattributable edit to somebody else's assertion. An expired statement stops
suppressing at the next evaluation — a promotion, or the rescan pass — and is
still shown, marked, so that a finding coming back has a visible cause.

The submission is **audit-recorded before it is attached**, naming the
authenticated caller, the document's author and every vulnerability it touches,
and the Build records both: `author` is the document's claim about itself,
`submittedBy` is the platform's own observation. The index row is keyed on the
document's `@id`, so a corrected document restating the same assertions
replaces its row rather than adding one; `@id` is optional in OpenVEX, and a
document without one is keyed on its **envelope's digest** — the one name for
it that a reader of the evidence set also holds, and stable, unlike the
attachment manifest, which moves whenever anything else is attached. Who may submit at all is
`compliance.vex` on the platform singleton; whose statements an environment then
takes the word of is that environment's bundle parameters.

**A statement suppresses a finding on an image**, and a unit ships several: a
`workload` beside `document` says which image the assertion is about, absent
for the project's own. "This CVE does not apply" said about the API is not a
claim about the worker, which may not even carry the package — so the same
document filed about two images is two assertions with two index rows, and the
attestation lands on the digest of the image named.

Refusals: a build with no artifact digest answers `409`; a platform with VEX
turned off answers `409`; an author the platform does not admit answers `403`;
a platform holding no signing key answers `409`, because an unsigned document in
the registry would look like evidence and not be; a registry that cannot be
written answers `502`; a `workload` the build never produced answers `400`.

`GET /builds/{name}/vex` is the other half, and takes the same `?workload=`
the evidence read does — the statements and the findings it joins them to are
one image's:

```json
{
  "subject": "registry.example.com/shop@sha256:…",
  "verification": "verified",
  "statements": [
    {"vulnerability": "CVE-2026-1", "status": "not_affected",
     "justification": "vulnerable_code_not_in_execute_path", "justified": true,
     "author": "security@shop.example", "submittedBy": "grace@example.com",
     "expiresAt": "2026-11-24T00:00:00Z", "expired": false, "verified": true}
  ],
  "findings": [
    {"vulnerability": "CVE-2026-1", "severity": "critical", "package": "libfoo",
     "vex": {"status": "not_affected", "author": "security@shop.example", …}},
    {"vulnerability": "CVE-2026-3", "severity": "low", "package": "libbaz"}
  ]
}
```

Every finding from the artifact's newest vulnerability scan is listed, whether
or not something suppresses it, with the statement covering it. **The newest
scan alone**: the re-evaluation pass attaches one per interval and the registry
keeps them all, so reading every scan would answer a persistent CVE once per
day the release has been up. It is the same scan the policy engine judges —
one implementation of "the newest" — so this view explains the decision that
was actually made. `justified`,
`expired` and `verified` are facts about the statement and not a verdict:
whether it suppresses anything is the target environment's policy's question,
and the same statement can be honoured in staging and refused in production.
`verification` is `listed` rather than `verified` when the platform holds no key
to check signatures with.
