# Kitchen — Settings and updates

The settings a chart value would otherwise be the only way to reach, and the
self-update the platform performs on itself.

Part of the [REST API](../API.md), which carries the authentication, the
authorization model and the full route table these sections belong to.

## Settings

`GET /settings` is the `Kitchen` singleton as a view: the base domain, the
derived API and issuer URLs, the gateway's address and conditions, the defaults
the platform builds and retains telemetry with, and **who the platform's
operators are**:

```json
{"baseDomain": "apps.example.com", "buildConcurrency": 2, "buildCPU": "2", "buildMemory": "4Gi",
 "buildTimeoutMinutes": 60, "previewsMaxPerProject": 5, "previewsForksMax": "full",
 "previewsPauseAfter": "168h", "logRetentionDays": 30,
 "operators": [{"subject": "user_01H8X…", "email": "anna@example.com"}]}
```

`operators` is `spec.access.operators`, the list every `operator` requirement
in the table above is resolved against. It is on this route because this route
already carries the base domain, the issuer and the gateway address and is the
operator's for that reason — and because a list that is enforced against and
seeded on upgrade, but served by nothing, is one somebody has to open `kubectl`
to read.

Three states, and they are three: `null` means nobody has ever said who the
operators are and the reconciler will seed the list from the accounts that
exist; `[]` means somebody narrowed it to nobody; a list means what it says.
The field carries no `omitempty` for exactly that reason.

`PATCH /settings` changes the fields that are safe to change at runtime:

```json
{"buildStrategy": "auto", "buildConcurrency": 2, "buildCPU": "2", "buildMemory": "4Gi",
 "buildTimeoutMinutes": 60, "previewsMaxPerProject": 5, "previewsForksMax": "full",
 "logRetentionDays": 30,
 "operators": [{"email": "anna@example.com"}, {"subject": "user_01H8X…"}]}
```

It also carries **the scheduled backup's ordinary settings** —
`backupSchedule`, `backupSuspend`, `backupKeepLast` and `backupKeepDays` — and
serves the whole scheduled backup back under `backup`, the same object
`GET /platform/backup` serves. What it does **not** carry, and never will, is
where the archives go: a destination holds the bucket's key pair, this route
must never carry a credential, and so it has an address of its own at
[`PUT /platform/backup/destination`](./platform.md#the-destination). An empty
`backupSchedule` turns the scheduled backup off; `0` on either retention bound
removes that bound. A schedule with no destination is a `400` here as well as
at admission, and it names the route that fixes it.

Fields left out stay as they are, `operators` included — a settings patch that
does not mention the list cannot disturb it. When it does, the list replaces
the old one wholesale, and each entry names its account the same two ways a
[membership write](./projects.md#who-is-on-a-project) does: an `email` the platform resolves
to the issuer's `sub` before anything is written, or a `subject` taken as
given. Exactly one of the two, an address the identity provider has never heard
of is a `404` about the person, and the same account twice is a `400`.

**The last operator cannot be removed**, for the reason the last admin on a
project cannot:

```json
{"error": "the operator list cannot be emptied: a platform with no operator has nobody left who can appoint one, and the only way back is editing the Kitchen object with kubectl. Name whoever is to stay — remove the others, and keep the last"}
```

That is a `409`. Handing the platform to somebody else in one write is fine —
the rule is about the list being emptied, not about who is on it. Every change
to it is recorded in the [audit log](./audit.md#the-audit-log) as an update to the `Kitchen`,
naming who came on and who came off, the way a membership change names the
member.

**A patch that carries `operators` also carries the caller's
`resourceVersion`**, so two operators editing the list at the same time is a
`409` for the second rather than a lost update. It has to be: the list is
replaced wholesale and the last-operator check was made against the list the
request read, so without the lock two admins removing each other put each
other back — `[A, B, C]`, A removes C and B removes A, and the result is
`[B, C]` with C returned to a list they had been taken off. Re-read and try
again. A patch that does not mention `operators` is not locked: its fields are
independent scalars, and failing "set the build concurrency to 4" because
somebody moved the log retention a moment earlier would be a conflict about
nothing.

**`buildConcurrency`, `buildCPU` and `buildMemory` are one decision.** The two
quantities are `spec.builds.resources`: the ceiling one build runs under,
written onto every container of the build pod as its request and its limit at
once — so the ceiling is reserved before the build starts, and a node with no
room queues the build rather than starting it on top of the applications the
platform is there to serve. The concurrency times the ceiling is therefore the
whole of what the platform's builds can take from the cluster, and either
number read alone bounds nothing.

They are Kubernetes quantities (`2`, `500m`, `4Gi`); anything else is a `400`
naming the field. Zero is refused for the same reason — a ceiling of nothing is
not "no ceiling", it is a build that cannot start. **The empty string is how a
ceiling is cleared**, which leaves that resource unbounded, the way every
installation ran before the field existed; both fields are served without
`omitempty` so that a cleared ceiling and an API too old to have one are
distinguishable. A build that reaches the memory ceiling is killed and reported
as [a build failure naming it](./builds.md#a-build-that-ran-out-of-memory).

The ceiling is the operator's and not a project's, which is why it is here and
not in `kitchen.json`: a project that could raise its own build ceiling would be
a project that could evict its neighbours.

**`buildTimeoutMinutes` is the ceiling in time.** It is
`spec.builds.timeoutMinutes`: how long one build may run before the platform
ends it and the commit reports [a build that ran out of
time](./builds.md#a-build-that-ran-out-of-time). The default is 60 minutes, far
past anything the platform is meant to build, because the point of it is that a
build has an end at all rather than that it has a budget — and it is a setting
because an installation whose builds are legitimately slower has no other way to
say so. `0` is no deadline at all; a negative number is a `400`. A change
reaches builds started after it: the deadline is the Job's own
`activeDeadlineSeconds`, and a Job's is immutable once it exists.

**`previewsMaxPerProject` is the ceiling on previews**, and it is here rather
than anywhere else because it is the build ceiling's sibling: the other
statement about how much of this cluster a project may take by pushing. It is
`spec.previews.maxPerProject` — how many preview environments one project may
have live at once.

A pull request that would exceed it **gets no preview**. It is told so on the
request rather than left to find out: a commit status under its own context
(`kitchen/<project>/preview`, beside the build's rather than over it, because
the build succeeded) and the preview comment, written under the marker a
preview would have used so that the preview this request gets later rewrites it
in place. The project records it too, on `previewCapacity` in
[the project view](./projects.md#the-preview-ceiling).

Production environments and anything promoted are never counted: the ceiling is
on the ephemeral half, because the ephemeral half is what multiplies — a
project with a database claim and a cache claim materializes two backing
deployments per preview. Five is the default, which is a single-node cluster's
number; `0` is no ceiling at all, and a negative number is a `400`.

**Nothing is queued.** A refused pull request gets its preview on its next push,
once another preview has closed and freed a slot. A queue would have the
platform deploy a commit nobody asked it to deploy, minutes or days after the
push. A project may set its own ceiling with
[`previewsMax`](./projects.md#the-preview-ceiling), which overrides this one.

**`previewsForksMax` is the ceiling on what a fork's pull request may be
given**, estate-wide. It is `spec.previews.forksMax`, one of the same three
words a project's own
[`previewsForks`](./projects.md#pull-requests-from-forks) takes, and it is the
most any project may ask for:

- `full` — the default — forbids nothing and leaves the decision to each
  project, whose own default is `none`.
- `build` lets a project have a fork's commit compiled and lets no project
  publish one, so a fork never reaches an environment holding a project's
  secrets.
- `none` refuses fork pull requests across the whole installation, whatever a
  project admin sets.

It is the same three words as the project's field rather than a boolean beside
it, because the two are only ever read together — "the project asks for X, the
platform allows at most Y" — and because a boolean could not say the stricter
thing an operator worried enough to set anything is most likely to want.

An unset ceiling reads as `full` rather than as `none`: the safe default is
the project's own, and a ceiling that read absent as the strictest value would
turn forks off on an installation that had deliberately allowed them. Anything
that is not one of the three words is a `400`.

A `PATCH /projects/{name}` asking for more than this allows is refused with a
`400` naming this field, rather than clamped in silence — but only where the
value moves: a project already above the ceiling can re-send what it already
says, so an operator lowering this does not make every other setting on that
project unsaveable. Lowering it after the fact clamps at read time: a project
already set above it gets what the platform allows, and its own field is left
as written, so raising the ceiling again restores what the project asked for.

**`previewsPauseAfter` is how long a quiet preview keeps running.** It is
`spec.previews.pauseAfter`, a Go duration, and a preview nothing has been
deployed to for that long is [paused](./environments.md#pausing-a-preview): its
workloads stop and its release stops being kept by release retention, so a pull
request nobody is working on no longer pins an old release. `168h` — a week —
is the default, and a singleton written before the field existed reads as that
too rather than as off; `0s` turns auto-pause off. Anything else below `1h` is a
`400`, as are a negative duration and anything that is not one, because a
preview paused within minutes of its deploy would be paused between a push and
anybody opening it. Production and stages are never paused, whatever this
says.

The sweep only ever pauses. Raising the period, or turning it off, leaves the
previews already paused as they are; a push to the pull request or a resume is
what brings one back.

Everything else on the singleton — the base domain, the issuer, the ingress —
shapes URLs and credentials the platform has already handed out, so changing
those stays a deliberate kubectl operation.

## Updating the platform

`GET /updates` answers what the installation is running, what has been
published since, and what it has already attempted:

```json
{
  "enabled": true,
  "currentVersion": "0.2.0",
  "latestVersion": "0.3.0",
  "available": true,
  "upgradableTo": ["0.2.2", "0.2.1"],
  "allowMinor": false,
  "checkedAt": "2026-02-03T10:15:00Z",
  "items": [{"name": "update-0-2-1-h4k9c", "version": "0.2.1", "phase": "Succeeded", "fromVersion": "0.2.0"}]
}
```

`upgradableTo` is what this installation would actually accept, so it is not
simply everything newer: `latestVersion` here is `0.3.0` while the offer stops
at `0.2.2`, because `allowMinor` is false and pre-1.0 the minor is where
breaking changes land. `enabled` is false on an installation whose chart was
not installed with `selfUpdate.enabled=true`, and `reason` then says so — the
running version is still reported, because that is the first thing anyone
asks. An installation that cannot reach the chart registry gets
`discoveryError` and no candidates, and can still be given a version by hand.

The published versions are read from the chart's OCI repository and cached for
an hour, so `checkedAt` says when the list was taken rather than implying it is
current. `?refresh=true` asks the registry again instead — what the settings
page's re-check does, and the answer to a release published minutes ago that
the platform would otherwise not see for an hour. Forced listings are floored
at one every ten seconds: a registry that rate-limits this installation
answers with an error the client caches for five minutes, which is worse than
the staleness being skipped. A value the flag cannot be read as is a `400`
rather than a silent `false`.

`POST /updates` starts one:

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"version": "0.2.1"}' \
  https://kitchen.apps.example.com/api/v1/updates
```

A version is the only field, and an unknown field is a `400` rather than
something ignored. That is not tidiness: the job that runs the upgrade holds
cluster-admin, so an endpoint that forwarded helm arguments would be a way to
apply anything at all with it. The operator builds the whole `helm upgrade`
invocation itself.

The answer is `201` with the created upgrade; watch it with
`GET /updates/{name}` for the phase, and `GET /updates/{name}/logs` for what
helm is actually saying. The version in the sidebar changes when the new
operator comes up, which is the last thing to happen rather than the thing to
watch. `409` means self-update is not enabled on this installation.
Everything else the platform refuses — a downgrade, a version it is already on,
a minor crossing without `selfUpdate.allowMinor`, a second upgrade while one is
in flight — is accepted here and refused by the operator, which records the
reason on the `PlatformUpdate` rather than losing it: the checks are about the
state of the cluster at the moment the job would start, not about the request.

Requests are attributed: the caller's name is annotated onto the object and
reported as `requestedBy`.

See [Letting the platform update itself](../../charts/kitchen/README.md#letting-the-platform-update-itself)
for what enabling it grants.

The chart the upgrade pulls is Kitchen's own, from the OCI registry the
release published it to, at the version the request named — and it is **not**
signature-verified either. Kitchen's publish workflow attests the two images
it builds and does not sign the chart, so there is no `.prov` and no keyring
for `helm --verify` to check one against; what the job has is TLS to the
registry, a version this operator has already refused if it is a downgrade or
an ungranted minor crossing, and a helm image pinned by digest. That last one
carries the most weight here: this job rewrites every object the platform is
made of under an account bound to cluster-admin, so an image that could be
repointed under it is somebody else's code holding the cluster. The same
question for the platform's *dependencies* is answered in
[Addons](addons.md#what-the-install-job-trusts-and-what-it-cannot).

### An upgrade's output

`GET /updates/{name}/logs` is helm's own output for one upgrade, out of the
telemetry store rather than off the pod:

```json
{"items": [{"timestamp": "2026-02-03T10:16:04.118Z", "source": "platform",
            "pod": "kitchen-self-update-update-0-2-1-h4k9c-9v2pd", "container": "helm",
            "stream": "stdout", "message": "Release \"kitchen\" has been upgraded. Happy Helming!"}]}
```

| Parameter | Meaning |
|---|---|
| `limit` | Lines to return, default 200, capped at 5000. The newest are kept |
| `since` / `until` | RFC 3339 bounds on the window |
| `search` | Keep only lines containing this substring, case-insensitively |

The selection itself is composed from the update — the job's pod, in
`kitchen-system`, in the container helm ran in — and is not a parameter.
`q` and `where`, which [the log endpoints](logs.md) take, are not accepted
here: this reads the platform's own namespace, where the API, the operator and
the identity provider also write, so what the caller may say is what narrows.

The job's pod is reclaimed an hour after it finishes and the lines outlive it,
so an upgrade that ran last month answers as readily as the one running now.
An update with no `status.jobName` — one that failed the operator's preflight,
or that has not been reached yet — answers `200` with an empty `items`: it
never had a pod, and what happened to it is on the record itself, in its phase
and its message. An update that does not exist is a `404`, and an installation
without a telemetry store is a `503`.

The endpoint streams when asked to, exactly as the log endpoints do:
`Accept: text/event-stream` answers the current page and then every line that
arrives after it, one `data:` event per line; a plain GET on the same URL still
answers the bounded page.

Be honest about what there is to watch. The upgrade runs
`helm upgrade --atomic --wait`, which says that it has started, and then says
almost nothing until it has either finished or rolled back — there is no
progress to render in between. This is where a *failure* is explained: which
resource never became ready, what the rollback did. For "is it done yet", the
phase on `GET /updates/{name}` is the answer.
