# Kitchen — Environments and releases

An environment is a release, running. Moving one to another release is the
whole of promotion and rollback; everything else here is a way of asking what
that environment is doing and why.

Part of the [REST API](../API.md), which carries the authentication, the
authorization model and the full route table these sections belong to.

Every environment carries its project's `exposure` — `public` or `internal`,
never absent — beside its `url`, because that is the pair a reader has to
interpret together: an environment with no `url` is one of an
[internal project](projects.md#an-internal-project), which is published
nowhere on purpose; one that
[nothing has deployed into yet](#declaring-one-before-anything-deploys-into-it),
which has nothing to publish; or one still waiting on a route, which is the
only one of the three that is a fault.

## What an environment is, and where it answers

Every environment view carries a `type`, and it is one of three:

| `type` | What it is | Published at |
|---|---|---|
| `production` | The project's production environment: the last rung of its promotion pipeline, or its only environment when it declares none | `<project>.<baseDomain>` |
| `stage` | Every other durable environment of the project: a rung of `promotion.stages` before the last one, and anything the pipeline no longer names | `<project>-<environment>.<baseDomain>` |
| `preview` | One open pull request's environment, created and deleted with the request | `<project>-pr-<n>.<baseDomain>` |

A stage's label is its own environment name, prefixed with the project's
where it does not already carry it — so the conventional `shop-staging`
answers at `shop-staging.<baseDomain>` rather than at `shop-shop-staging`.
The type is derived from the project's pipeline rather than sent by a client;
nothing in this API writes it. There is exactly one `production` environment
per project by construction — the one production deployments land on — so no
two environments of a project ever answer at the same generated address. A
custom [domain](domains.md) points wherever it is pointed and is unaffected by
any of this.

The third column is where an environment of a `public` project answers. **An
internal project publishes none of its environments**, whatever their type: an
`internal` stage is still a stage, still deploys and still has its in-cluster
Service, and its `url` is empty for the reason above. The type says what an
environment *is*; `exposure` says whether anyone outside the cluster can reach
it.

**A stage used to read as `production` and answer at production's address.**
`type` had two values, so every non-preview environment of a staged project
was a production one — two environments claiming one hostname, which Gateway
API resolves by rule age. A staged pipeline installed before that was fixed
finds its stage environments re-typed on the operator's next pass and moved to
their own hostnames; production's address is unchanged. On an internal project
the re-typing happens just the same and changes no address, because there was
none.

## Declaring one before anything deploys into it

An environment used to be created by exactly one thing: the first build for
its target. That made the bar its owners set a thing that could only ever be
raised *after* a release had already landed there — the one moment a
requirement matters most was the one moment it could not be expressed.

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop-staging",
       "owners": ["risk-officer@example.com"],
       "requirements": {"bundleDigest": "sha256:4f6c…"},
       "dataClass": "confidential", "criticality": "critical", "rto": "15m"}' \
  https://kitchen.apps.example.com/api/v1/projects/shop/environments
```

`201` with the environment, which runs nothing: `release` is empty, the phase
is `Pending`, and its `Ready` condition is `False` with reason
`AwaitingDeployment` — information rather than a fault, and what the dashboard
draws as *nothing deployed yet*. **Nothing about the lazy path changes.** An
environment nobody declared is still created by the first build for its
target; a declared one is simply already there when that build arrives, with
its bar already in force.

**Only `name` is required, and the type is derived rather than taken.** Which
environment is `production` is the last rung of the project's
`promotion.stages` — every other durable environment of the project is a
`stage` — and the operator re-derives that on every pass, so a `type` in the
body is *checked* against the pipeline and refused when it disagrees, naming
what the pipeline makes of the name. `preview` is refused outright: a preview
is created from a pull request and deleted with it. The name must work as a
DNS label and is refused where the address it would publish at is one the
platform already serves, or has the shape of another project's preview — the
same two collisions a project's own name is refused for.

**The body is two halves, and they are guarded differently:**

- `name` and `type` say which environment this is, and are the deploying
  team's: `developer`, the same role that deletes one.
- `owners`, `requirements`, `dataClass`, `residency`, `serves`
  ([who may bind here](#which-consumers-may-bind-here)), `criticality`, `rto`
  and `rpo` are the environment owners' declaration, and are admitted from
  **platform operators alone**. This is the requirements endpoint's rule met
  one step earlier: an environment that does not exist yet names no owners, so
  there is nobody else it could be. A developer sending any of them is
  answered `403` naming the way forward — create it with a name, and have an
  operator declare the rest (or name them an owner, after which
  [the requirements endpoint](#the-bar-an-environment-sets) is theirs).

A declared environment **inherits its project's data class** the way one the
platform creates does, unless the caller rates it otherwise, so a classified
project's own environments can hold its data by construction. A name already
taken — by any project, since environments share one namespace — is a `409`.

**What the first build then does is the promotion path, unchanged.** An
environment declaring no requirements takes the release the way it always has:
the build controller points `spec.releaseRef` at it and keeps every
declaration on the object. An environment that declares requirements is never
written to by a build at all — a `Promotion` is created and the promotion
reconciler applies it if and only if the policy allows. That is the whole
value of declaring one: the first release into it is judged, where before this
the first release could only ever arrive unjudged.

## Rolling back

Rollback is not a special operation. A `Release` is an immutable snapshot of an
image digest and the configuration it runs with, so pointing an `Environment`
at an older one puts back exactly what was running:

```sh
curl -sS -X PATCH -H "authorization: Bearer $TOKEN" \
  -d '{"release": "shop-rel-41"}' \
  https://kitchen.apps.example.com/api/v1/environments/shop-production
```

The release has to belong to the same project as the environment; anything else
is a `400`. Promotion is the same call with a newer release.

Against an environment that declares [requirements](#the-bar-an-environment-sets)
the move is not made on the spot: the call answers `202` with the
[Promotion](promotions.md) it became, phase `Pending`, and the policy engine
decides whether the release lands. The optional `reason` in the body travels
onto that promotion and into the audit record.

Each move is remembered. The environment's `history` lists the releases that
stopped being current, newest first: which release, when it was current
(`from`/`to`), how it stopped (`reason`) and who moved the environment off it
(`by` — the authenticated caller for API moves, the promoting build for
automatic ones):

```json
{"history": [{"release": "shop-rel-42", "from": "2026-08-13T09:12:00Z",
  "to": "2026-08-14T10:30:00Z", "reason": "rolledBack", "by": "ada@example.com"}]}
```

`reason` is `promoted` when a fresh build's release was auto-promoted over it,
`rolledBack` when the environment was moved back to an older release, and
`superseded` when another release replaced it any other way.

## Redeploying what is already there

A `Release` freezes the project's configuration at the moment it was cut, which
is what makes a rollback exact — and it means a setting corrected afterwards
reaches nothing that is already running. Until there is a next release there is
no next snapshot: a `Release` cannot be edited, there may be no commit to make,
and a rebuild of the commit — which does carry today's settings — builds the
image again to do it.

So there is a route that makes one:

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/environments/shop-production/redeploy
```

It cuts a **new** `Release` from the commit the environment is already on — the
same build, the same image digests, the same attested artifacts — with a fresh
snapshot of what the project declares *now*, and points the environment at it.
The release that was running is untouched and still describes exactly what it
deployed, so rolling back to it is still rolling back to what was there.

The answer is `202`, because making the release is all that happened
synchronously; the deploy itself is the operator's:

```json
{"environment": "shop-production", "project": "shop",
 "release": "shop-rel-88145878c4cc-cfg-3f7a91be",
 "previousRelease": "shop-rel-88145878c4cc",
 "image": "registry.apps.example.com/shop@sha256:9d3f…",
 "message": "shop-production is deploying shop-rel-88145878c4cc-cfg-3f7a91be: the same commit as shop-rel-88145878c4cc, with shop's current settings"}
```

The new release is named after the commit it is still of, plus a fingerprint of
everything it froze. A name goes on identifying exactly one snapshot, which is
the property the immutability rule exists for; redeploying the same commit with
the same settings twice converges on one release rather than piling up copies,
and redeploying a redeploy replaces the fingerprint rather than stacking a
second one.

Two requests are refused rather than answered with a release, and both say so
in words:

- **The environment is running nothing yet** — there is no commit to redeploy,
  only one to build. `400`.
- **The project already declares exactly what the running release froze.** `409`:
  an identical release is not a recovery, and a history read under pressure
  should not have two names for one snapshot in it.

A `409` also answers the one case the route cannot serve: the build that
produced the running release has been pruned. The commit's own `kitchen.json`
lives on that build, and a snapshot taken without it would silently drop
everything the repository declares — so the refusal names the build and says to
build the commit again instead.

Where the environment declares [requirements](#the-bar-an-environment-sets) the
release is made but not landed: the answer carries `promotion` as well, and the
policy engine decides, exactly as it does for the PATCH above. One door into a
gated environment, whichever route knocks.

The move is recorded like any other — the environment's `history` gains an
entry with `reason: superseded` — and the activity feed carries a
`release.redeployed` entry, which is its own type so that a deploy nobody
pushed a commit for is legible as one. `kitchen redeploy` is the same call from
a terminal.

**A redeploy supersedes an in-flight deploy**, exactly the way a newer commit's
release does: it is the same one-field move, so an environment stuck waiting on
a release that will never finish is unstuck by pointing it at a newer one.

## Pausing a preview

A preview runs for as long as its pull request is open, and a pull request can
stay open for months after anybody last looked at it. So the platform **pauses
a preview nothing has been deployed to for a week**: its web process and its
workers go to zero, its scheduled runs are suspended, and — the part that
matters to everything else — its `Release` stops being kept by release
retention. A paused preview names a release and keeps nothing, so a quiet pull
request no longer pins an old release, and the image behind it, forever.

The clock is the later of the moment the preview's current release became
current (`status.history[0].to`, or the preview's creation when it has never
moved), the last time a pause came off it (`status.resumedAt`), and the
creation of the newest Build of its pull request. A resumed preview therefore
gets a whole period before it can be paused again, even on its old release. A
visit does not reset it — the question is whether anybody is still *working* on the pull
request, not whether a crawler found the URL. The period is the platform's
`previewsPauseAfter` [setting](./settings.md#settings),
`168h` unless an operator changed it; `0s` turns it off. Production and stages
are never paused, by the platform or by anybody.

A paused preview reads `phase: Paused` and carries the reason, who and when:

```json
{"name": "shop-pr-7", "type": "preview", "phase": "Paused",
 "paused": {"reason": "Stale", "by": "previewpause", "at": "2026-12-20T12:00:00Z"},
 "conditions": [{"type": "Paused", "status": "True", "reason": "Stale",
   "message": "paused by the platform: nothing new was deployed to it for 7 days. Its workloads are stopped and its release is no longer kept on its account. A new commit on the pull request brings it back, and so does a developer of the project resuming it"}]}
```

`reason` is `Stale` for the platform's own pause and `Requested` for a
person's, whose `by` is the caller. The condition is information, not a fault,
and the pull request says the same thing: the preview comment says the preview
is paused rather than advertising an address that answers nothing, and on
GitHub its deployment status goes `inactive` with the sentence as its
description. GitLab has no deployment status that means it, so nothing is
written to the deployment there and the comment is the whole of it.

**A new commit on the pull request brings it back** through exactly the path
any push takes — the build's release is routed to the preview, which is what
takes the pause off. **So does any other request to deploy to it**: a
[redeploy](#redeploying-what-is-already-there) or a move to another release
through `PATCH /environments/{name}` — a rollback included — takes the pause off
and is recorded as a resume, so the `202` that says it is deploying is true.
A preview with requirements — previews inherit the platform's preview policy
environment's — takes a redeploy or a move as a Promotion instead, and the
pause comes off when that Promotion applies, in the same write that moves the
release; the redeploy's answer says so. Every one of them restarts the clock. The sweep only ever pauses, so raising or
turning off `previewsPauseAfter` leaves previews that are already paused as
they are.

### Pausing and resuming by hand

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/environments/shop-pr-7/pause

curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/environments/shop-pr-7/resume
```

Both are `developer` on the preview's project and both answer `202`, since
stopping or starting the workloads is the operator's:

```json
{"environment": "shop-pr-7", "project": "shop", "paused": false, "outcome": "scaleUp",
 "release": "shop-rel-fedcba987654",
 "message": "shop-pr-7 is resuming on shop-rel-fedcba987654: its release was still there, so this is a scale-up"}
```

A resume has two outcomes, and `outcome` says which:

- **`scaleUp`** — the preview's release still exists, so the pause comes off and
  the preview starts again on it.
- **`rebuild`** — retention pruned the release while the preview was paused, so
  there is nothing to start. The platform builds the pull request's head again
  and names the build; the pause comes off when that build's release is routed
  to the preview, the way a push's would, and `paused` is still `true` in the
  answer. A build of the pull request already under way is that build, rather
  than a second. When the platform no longer knows which commit the pull
  request is on — every build of it pruned, nothing reported — the answer is a
  `409` saying to push.

**A preview whose release is gone is resumable whether or not it is paused.**
The case is a resume that lands while retention is deleting the release the
pause had stopped protecting: the prune re-reads the preview past the cache
just before it deletes, which closes most of that window but not all of it, and
the preview left behind is running and names nothing. `POST …/resume` answers
it with the `rebuild` outcome all the same, and the single environment read
says `"releaseMissing": true` so that a client knows to offer it — the
dashboard shows Resume on such a preview rather than Pause.

Refused, each with its reason in words: pausing anything but a preview (`400`
— the same rule the `Environment` CRD enforces at admission), pausing a paused
preview or resuming a running one whose release exists (`409`), and either on
a preview that is being deleted (`409`).

Both are recorded in the audit log, and both appear in the project's activity
feed as `preview.paused` and `preview.resumed` — including the platform's own
pause and the resume a push caused, whose feed actor is `operator` like every
decision a reconciler makes on its own. The audit record names which: the
sweep as `previewpause`, the build by name. A resume by redeploy or by a move
is a `preview.resumed` entry beside the move's own. `kitchen pause` and
`kitchen resume` are the same calls from a terminal.

## Is this release attested?

`GET /releases/{name}` carries the unit's own compliance answer on
`attestation`, and it is **per artifact**:

```json
{
  "name": "shop-rel-42",
  "image": "registry.apps.example.com/shop@sha256:9d3f…",
  "workloads": [{"name": "api", "image": "registry.apps.example.com/shop-api@sha256:be21…"}],
  "attestation": {
    "attested": false,
    "missing": ["api"],
    "artifacts": [
      {"workload": "web", "repository": "registry.apps.example.com/shop",
       "digest": "sha256:9d3f…", "sourceType": "built", "attested": true,
       "evidence": [{"predicateType": "https://slsa.dev/provenance/v1", "kind": "provenance",
                     "source": "builder"}]},
      {"workload": "api", "repository": "registry.apps.example.com/shop-api",
       "digest": "sha256:be21…", "sourceType": "built", "attested": false,
       "message": "the builder's attestations could not be read: …"}
    ]
  }
}
```

A release deploys one image per workload of its unit, so **`attested` is true
only when every one of them is** — and `missing` names the ones that are not,
by workload, `web` for the project's own image. A single flag standing in for
five images is precisely a compliance surface reporting success over what it
never looked at: a unit of five workloads used to ship with provenance and an
SBOM for the web process and nothing at all for the other four, with nothing
saying so.

`sourceType` says where each artifact's evidence came from. It reads `built`
on everything the platform holds evidence about today and is published rather
than implied, so that a reader can tell a built artifact from one of another
kind without knowing which release of Kitchen wrote the field.

`caveat` replaces the answer when the build that produced the release has been
pruned: there is no evidence index left to read, which is a different fact
from "not attested" and says so. The evidence itself is still in the registry,
against the digests above.

The answer is on the single release read and not on a listing, because
producing it means reading the build the release came from. `kitchen api GET
/releases/shop-rel-42` reaches it from a terminal.

## What a move would change

Rollback is the one destructive write this API offers, and it is usually made
under pressure by whoever is on call rather than by whoever wrote the code. The
PATCH above is exact and reversible, but "exact" is a claim about the mechanism
rather than about the consequences: a `Release` snapshots the configuration as
well as the image, so putting an older one back also puts back its environment
variables, its replica count and its process list.

`config-diff` says what that would be, before it is written:

```sh
curl -sS -H "authorization: Bearer $TOKEN" \
  "https://kitchen.apps.example.com/api/v1/releases/shop-rel-41/config-diff?against=shop-rel-42"
```

The release in the path is where the environment would be *going*; `against` is
where it is now, and is required. Every change is therefore described in the
direction of the write — a variable the live release sets and the target does
not reads `removed`, because that is what would happen.

```json
{
  "release": "shop-rel-41", "against": "shop-rel-42", "project": "shop",
  "variables": [
    {"name": "NEXT_PUBLIC_CDN", "change": "changed", "source": "value", "againstSource": "value"},
    {"name": "SESSION_SECRET", "change": "changed", "source": "claim", "againstSource": "secret"},
    {"name": "FEATURE_BULK_IMPORT", "change": "removed", "againstSource": "value"},
    {"name": "NODE_ENV", "change": "unchanged", "source": "value", "againstSource": "value"}
  ],
  "runtime": [{"field": "replicas", "from": "3", "to": "2", "changed": true}],
  "processes": [
    {"name": "nightly", "change": "changed", "type": "cron", "schedule": "0 2 * * *"},
    {"name": "sidecar", "change": "changed", "type": "worker",
     "security": "it must not run as root; it runs as uid 1000",
     "againstSecurity": "it must not run as root; it runs as uid 65532"}
  ]
}
```

`change` is `added`, `removed`, `changed` or `unchanged`. Every list is
complete — unchanged entries included — because the count of what did not move
is part of the answer; a caller that wants only the differences filters on
`change`. The variables are ordered by how much a reader needs them: changed,
then removed, then added, then unchanged.

**There is no value in it, and that is the reason the route exists.** This is a
`viewer`'s read, and a viewer is never answered a literal — the values a
developer can ask for are [one project's variables as they stand
now](projects.md#reading-what-a-variables-own-value-is), not two releases'
frozen snapshots, which nothing answers. So two snapshots cannot be compared by
a client without the platform first handing over every literal the project ever
set. The comparison is made here instead and only the verdict crosses the wire:
`changed`, never what it changed to. What *does* travel is
where each side's value comes from (`source` and `againstSource`: `value`,
`secret` or `claim`) and, for a reference-backed variable, the key it reads
(`ref`, `againstRef`) — neither is a secret, and both explain a change no
comparison of values could have.

A change confined to the preview override — the two releases agree about what
every environment but a preview runs with — carries `previewOnly: true`.
Without it a preview-only edit would read, on a production environment, as a
change to production.
One confined to [named
environments](projects.md#a-different-value-in-one-environment) carries their
names as `onlyIn`, for the same reason.

The runtime and the process list are reported as themselves, with both values:
a port, a replica count and a cron expression are configuration a viewer
already reads off the project. Every runtime field is listed with a `changed`
flag rather than only the differing ones, so that "the port is the same" is an
answer instead of an absence. `command`, `args` and `previewArgs` are in that
list too, rendered as their words joined by a space — arguments are
configuration, and a rollback that restored the image but not the flags would
have restored the wrong thing, which is exactly what this route exists to say
first.

A workload's `security` is the posture it would run under after the move, and
`againstSecurity` the one it runs under now — **resolved**, which is the only
form of the answer worth showing: the posture is the project's declaration with
the workload's own merged over it (#399), so neither half alone says what
changes. The runtime's own `security` row is the web process's, and a rollback
that took one worker off its own uid is invisible on a diff that reported only
a unit posture that never moved.

A `task` in that list is the one entry that is an *action* rather than a
difference: the release being moved to runs the work it declared before the
environment takes traffic again, whether or not anything about that work
changed — so a rollback re-runs the older release's migration, and only a task
reading `removed` (one the current release declares and the target does not)
will not run. Nothing runs a "down" step; see [the workloads
page](processes.md#work-that-runs-before-a-release-takes-traffic).

Both releases must belong to the same project, and a release cannot be compared
against itself; either is a `400`.

The dashboard's rollback panel is this endpoint rendered — pick a release,
review the diff, then watch the swap land — and it says above the diff which
deploy tasks the move will run again. `kitchen rollback` prints the same
comparison above its confirmation.

## The bar an environment sets

An environment may declare *requirements*: a policy bundle, pinned by digest,
that an artifact's attested evidence will be judged against before a release
lands here. Who may change that bar is written on the environment itself —
`owners`, a list of accounts in the same vocabulary as every access entry (an
issuer `sub`, or an email address, honoured only for a verified one) — and it
is deliberately not a project role. The team that deploys into an environment
and the people who decide what it demands are two lists, and neither grants
the other: that separation *is* segregation of duties, expressed as a schema
instead of a policy document.

```sh
curl -sS -X PATCH -H "authorization: Bearer $TOKEN" \
  -d '{"bundleDigest": "sha256:4f6c…", "parameters": {"maxSeverity": "high"},
       "owners": ["risk-officer@example.com"]}' \
  https://kitchen.apps.example.com/api/v1/environments/shop-production/requirements
```

Every field is optional and absent means untouched, so one call can change the
bundle, the parameters or the owners without restating the rest. `parameters`
and `owners`, when present, each replace their whole list. An empty
`bundleDigest` removes the requirements — the environment goes back to
declaring no bar. The digest must be `sha256:` plus 64 hex characters; the CRD
refuses anything else at admission, because a bundle named loosely is a
decision that cannot be replayed.

Only the environment's owners or a platform operator may call this; anyone
else with a role on the project is answered `403` with who may. **An
environment naming no owners is locked, not open**: only operators may set its
requirements, which makes "nobody has owned this yet" the safe state rather
than the writable one.

The same endpoint carries the environment's two data declarations, because
they are the same kind of statement as the bundle — the owners' bar, guarded
and recorded the same way:

- `dataClass` rates the environment: the highest sensitivity class it may
  hold, one of `public`, `internal`, `confidential`, `strictlyConfidential`
  in ascending order, or `""` to remove the rating. An environment the
  platform creates — the first production build's, a preview's — **inherits
  the project's class at creation** and may be narrowed here afterwards;
  existing environments are never reclassified behind their owners' backs. A
  release flip that would land a project classified above the environment's
  rating — an unrated environment included — is **refused everywhere**: the
  build controller's fast path refuses it (audit-recorded, with the refusal
  on the build's `Promoted` condition), a direct move or rollback on this
  API answers `400` with the same words, and an environment that pins a
  policy bundle is judged by the engine instead, where
  `dataclass-le-environment` reports the same comparison as a named rule.
  Absent means unrated, shown as `unclassified` everywhere and never
  defaulted.
- `residency` declares where this environment's data is located, in the
  operator's own vocabulary (`"CH"`, `"eu-central-1"`). Declared, not
  observed: the platform records the answer the institution is accountable
  for. Absent inherits the platform's declared residency in the
  [inventory](audit.md#the-classification-inventory).
- `serves` replaces the list of consumer classes admitted here — see
  [the next section](#which-consumers-may-bind-here). An empty list is a
  lock, exactly as an empty `owners` is.

Every change is recorded in the audit log before it is made, marked
privileged, with the previous bundle digest and the *names* of the parameters
that moved — and, for the data declarations, the previous value itself (a
classification is a label, not a secret) — so the log alone says what the bar
was at any moment, and a change can be walked back on paper.

## Which consumers may bind here

An environment also declares **who it will answer**: which classes of *another
project's* environments may bind to an
[offering](projects.md#what-this-project-offers-other-projects) served from it,
through a [`service` claim](claims.md#creating-a-claim).

```sh
curl -sS -X PATCH -H "authorization: Bearer $TOKEN" \
  -d '{"serves": ["production", "preview"]}' \
  https://kitchen.apps.example.com/api/v1/environments/pricing-staging/requirements
```

It rides the requirements endpoint, with the same authorization, because it is
the same kind of statement by the same people: what an environment is worth,
and who it will answer, is not the deploying team's to say. The list replaces
the whole of what was there; the classes are `production`, `stage` and
`preview`, and anything else is refused with the vocabulary named. A **preview**
environment cannot declare one at all — it is torn down with its pull request,
so an offering served from it is an address that disappears when somebody
merges.

**An environment that declares nothing serves nobody.** That is the same safe
default `owners` takes, and it is the whole point: an environment nobody has
opened must not be one that whoever deploys into it can point another team's
previews at. It is also a change of behaviour for bindings that already exist —
before this, every consumer of an offering reached the environment the offering
named, whatever kind of environment was asking.

What a consumer gets follows from it, one class at a time:

- The claim resolves **one binding per class** of the consumer's own
  environments. The environment the offering names is the default and is tried
  first; where it does not admit the class asking, the claim takes a durable
  environment that does — **a stage before production**, since an environment
  its owners set aside for consumers is the conservative destination. A preview
  environment of the *provider* is never chosen: it disappears with its pull
  request.
- **A class nothing admits reaches nothing.** The claim records the refusal
  against that class, naming what would permit it, and the consumer's
  environments of that class deploy without the binding's variables and say so
  on their `ClaimsBound` condition. That holds however the application reads
  the address — the platform's own `KITCHEN_SERVICE_<NAME>` variables and a
  `fromResourceClaim` entry the project wrote itself both resolve per class,
  and **neither holds a deployment back**: a grant another team's owners have
  not made is not a state to wait through, so the environment deploys without
  the variable rather than sitting unready. That covers the binding that is
  merely *not resolved yet* as well — an environment of the provider that
  nothing has deployed into leaves the claim `Pending`, and the consumer's
  first deploy goes out without the variable and rolls again when the claim
  resolves, because resolving it wakes the consumer's environments. A claim
  no class of consumer resolved at all is `Failed` — never quietly bound to
  production.
- **A consumer's production environment binds to a stage when only the stage
  admits it.** That is the provider's own grant being honoured rather than
  second-guessed; the binding names the environment it reached, on the claim
  and in the binding Secret, so nobody has to infer it.
- **The data class composes.** An environment rated above the environment its
  binding reaches does not read it — the same comparison
  `dataclass-le-environment` makes, since data does not flow somewhere rated
  below it. An unrated provider environment receives no classified consumer,
  for the reason an unrated environment receives no classified project.

## Whether a release clears it

`GET /environments/{name}/eligibility` answers how a release measures up
against the environment's requirements — by default the release the
environment currently runs, or any of the project's releases with
`?release=<name>`. The answer is a pure function of stored evidence: the
attestations attached to the release's artifact, read as they were recorded,
never a live check. Nothing is stored and nothing is decided — the promotion
pipeline is what will act on the comparison.

```json
{"environment": "shop-production", "project": "shop", "release": "shop-rel-42",
 "requirements": {"bundleDigest": "sha256:4f6c…", "parameters": {"maxSeverity": "high"}},
 "evidence": [
   {"predicateType": "https://slsa.dev/provenance/v1", "source": "builder", "verified": true},
   {"predicateType": "https://spdx.dev/Document", "source": "builder", "verified": true}],
 "eligible": true, "evaluated": true, "unmetRules": [],
 "message": "the release clears bundle sha256:4f6c…"}
```

The evaluation is the policy engine's — the same code path a promotion
decision comes from (see [decisions](decisions.md)): the environment's pinned
bundle over the materialized evidence, with `unmetRules` naming the specific
rules that fired as stable rule ids. A release is never refused with a
generic failure.

`eligible` is three-valued on purpose. An environment that declares no
requirements answers `true` — a bar of height zero, and the message says so.
An environment whose pinned `bundleDigest` cannot be resolved — the ConfigMap
is gone, the digest was mistyped — answers `null` with `evaluated: false`:
"not judged" and "passed" are different claims, and this endpoint will not
blur them.

The `evidence` list is the screen's half meanwhile: what the artifact carries
(by predicate type), whose claim each piece is (`platform`, `builder`, or
nothing for evidence something else attached), and whether it verified against
the platform's signing key. A registry that cannot be asked degrades to the
build's own evidence index, listed unverified, with the message saying so.

## Deleting an environment

`DELETE /environments/{name}` tears an environment down — its Deployment,
Service and route go with it — and answers `202` while the finalizer works.
Two environments may be deleted on their own, for the same reason:

- **A preview.** A new build for the pull request recreates it, which is what
  makes deleting a stuck one a repair rather than a loss.
- **A declared environment nothing has ever deployed into** (#491). It holds
  its own declarations and no running software, so removing it removes a
  declaration; the next build for that target recreates it lazily, with no bar.

Anything else is refused `400`, naming the release it is running: a
`production` environment and a `stage` alike are the project, torn down with
it and never on their own.

**Deleting an environment that declares a bar asks what changing that bar
asks.** Removing the environment is the other way to remove its requirements —
the next build would recreate it declaring none — so where it names owners, or
pins a bundle, or is rated above the class it inherited from its project, the
caller must be one of those owners or a platform operator. The refusal names
who may, in the same words the requirements endpoint refuses in.

## When a workload will not start

Some containers never start, and the kubelet is the only thing that knows why.
`CreateContainerConfigError`, `InvalidImageName`, `ErrImageNeverPull`, and an
image pull that has been failing for ten minutes are all refusals of the pod
*spec*: nothing about waiting changes them, no Deployment condition carries
them, and before #393 the only account of one was a container status on a pod
nobody without cluster access could read.

`GET /environments/{name}` now carries it. `Ready` and `WorkloadAvailable` go
`False` with reason `ContainerRefused` and the kubelet's own sentence — which
names the field and the image, and is the whole diagnosis — and the phase is
`Degraded`, because nothing here is going to change on its own:

```json
{"name": "shop-production", "phase": "Degraded",
 "refusal": {"workload": "worker", "pod": "shop-production-worker-7d9f-x2k",
   "container": "app", "reason": "CreateContainerConfigError",
   "message": "the container of worker could not be started: CreateContainerConfigError: container has runAsNonRoot and image has non-numeric user (node), cannot verify user is non-root"},
 "conditions": [{"type": "Ready", "status": "False", "reason": "ContainerRefused",
   "severity": "error", "message": "the container of worker could not be started: …"}]}
```

`message` is what a developer reads and is on the condition too; `pod` and
`container` are where an operator goes and look, which is why they are their
own fields rather than more words in the sentence — the dashboard shows them
behind operator mode. One refused pod is the whole answer: the refusal is of
the pod spec, so every replica of that workload carries the same one, with the
same fix.

It covers **every** workload the environment keeps running — the web process,
the workers, the services — and is reported whether or not the URL is
answering: a refused worker is refused while production serves perfectly well.
A *run's* pod is not here. A deploy task's refusal fails the task itself, with
`DeployTasksComplete=False` and reason `TaskRefused` (see
[Workloads](processes.md)); a scheduled run's is on its own row and in the
activity feed.

## Which commit is running here

`GET /environments/{name}` carries `git`: the commit this environment is
actually running, with its links back to the provider.

```json
{
  "name": "shop-production",
  "release": "shop-rel-42",
  "observedRelease": "shop-rel-42",
  "git": {
    "sha": "abc123def456789",
    "branch": "main",
    "message": "feat(api): answer a commit as a subject and a body",
    "committedAt": "2026-07-11T09:30:00Z",
    "commitUrl": "https://github.com/acme/shop/commit/abc123def456789",
    "branchUrl": "https://github.com/acme/shop/tree/main"
  }
}
```

It is the environment's observed release — the one it is serving, not the one
it has been asked to serve, where those differ — and then the build that
release froze. Answering it is therefore two reads, which is why it is on the
**single environment read alone** and not on a listing, exactly as
`attestation` is on the single release read. It is absent for an environment
with no release yet, one whose release or build has been pruned, and one
running an image the platform acquired rather than built, which froze no
commit.

A **preview** environment carries the same links for its pull request:

```json
{
  "name": "shop-pr-42",
  "type": "preview",
  "preview": {
    "pullRequest": 42,
    "branch": "feature/checkout",
    "pullRequestUrl": "https://github.com/acme/shop/pull/42",
    "branchUrl": "https://github.com/acme/shop/tree/feature/checkout"
  }
}
```

A preview exists *because* of a pull request and the platform is the only
thing that knows which one, so this is the link that had no substitute at all.
Both are on the listing as well as the single read: they need nothing but the
project's repository and the number the environment already carries.

Every URL here is composed by the API from the project's
[Connection](connections.md), never by a client — see
[Builds](builds.md#the-date-and-the-links-back-to-the-source) for why, and for
when each is absent.

## Which commit a release froze

`GET /releases/{name}` carries the same `git` object for the commit the release
froze, on the single release read for the same reason the attestation is: the
commit is the build's, and the build has to be read to answer it. It is absent
for a release of an acquired image.

## What an environment is running

An `Environment`'s phase says whether it is live. `GET
/environments/{name}/workload` says what "live" is made of, read out of the
cluster at request time:

```json
{"environment": "shop-production", "namespace": "kitchen-shop",
 "deployment": "shop-production", "image": "registry.example.com/shop@sha256:…",
 "replicas": {"desired": 3, "ready": 3, "available": 3, "updated": 3},
 "restarts": 2, "startedAt": "2026-08-14T09:12:00Z",
 "resources": {"cpuRequest": "100m", "memoryRequest": "128Mi", "memoryLimit": "256Mi"},
 "pods": [{"name": "shop-production-7d9f…", "phase": "Running", "ready": true,
   "restarts": 2, "node": "node-1", "startedAt": "2026-08-14T09:12:00Z"}]}
```

`replicas` is the "3 of 3" the dashboard shows; `restarts` sums every restart
across the environment's pods, which is the number that tells a crash loop
from a slow start. `startedAt` is the oldest *running* pod, so uptime is the
workload's rather than the `Environment` object's, and a pod replaced a minute
ago does not reset it. A pod that is not serving carries the reason in
`message` — the waiting reason (`CrashLoopBackOff`, `ImagePullBackOff`) or the
exit that ended its last run, which is the line `kubectl describe` is usually
opened for.

An environment with nothing materialized — a preview whose route is withheld,
one the reconciler has not reached — answers `200` with no `deployment` and a
`message` saying so. That is a state, not an error; the environment's own
conditions carry why.

This route is the **web process** alone: the Deployment behind the URL. The
workers, services and scheduled jobs an environment also runs are
`GET /environments/{name}/processes` — see [Workloads](processes.md), which
also covers where one workload reaches another, a scheduled job's runs, and
running one now.

## What an environment has been running

`GET /environments/{name}/workload` answers the instant. `GET
/environments/{name}/metrics` answers the history, out of the telemetry store,
which is a different question and needs a different source: the API server
keeps no record of what a pod used ten minutes ago, so "was it always using
this much memory" and "did it get OOMKilled overnight" are unanswerable from
the cluster's current state.

```json
{"start": "2026-08-16T09:00:00Z", "end": "2026-08-16T10:00:00Z",
 "bucketSeconds": 60, "rollup": false,
 "cpuLimitCores": 0.5, "memoryLimitBytes": 536870912,
 "restarts": 1, "oomKills": 1,
 "points": [{"start": "2026-08-16T09:00:00Z", "cpuCores": 0.24, "cpuPeakCores": 0.41,
             "memoryBytes": 201326592, "memoryPeakBytes": 233123840,
             "replicas": 3, "restarts": 0, "oomKills": 0}]}
```

`?since=`/`?until=` bound the window (an hour ending now by default) and
`?points=` asks for a resolution, which is rounded up to a rung of a fixed
ladder so that panning does not restripe the chart. Every bucket in the window
is present, including the empty ones: a gap is a scaled-to-zero environment or
a collector that was not running, and both are worth seeing.

CPU and memory are summed across the environment's containers, which is what
"what is this environment using" means; the peaks are the sum of each
container's peak inside the bucket, a ceiling rather than a coincident total.
`replicas` is how many distinct pods reported in the bucket — the same number
an autoscaler works on, and the only way to see an environment idle to zero
and come back. `restarts` and `oomKills` are events in that bucket rather than
lifetime counters, because a counter bucketed in a store loses every
transition that lands on a boundary.

`rollup` says the five-minute rollup answered rather than the raw samples,
which is why a wide window comes back coarser than the resolution asked for.

The endpoint answers `503` where the installation has no telemetry store.
Switching `Kitchen.spec.observability.metrics` off stops the operator's half
alone: CPU, memory and the replica count keep arriving, because they are read
off the pods the node collector scraped, while restarts, OOM kills and the
limits the usage is drawn against go uncollected. What was never collected
draws nothing, deliberately, rather than a flat line at zero, which would
claim the environment used nothing.

## What the internet asked of an environment

`…/workload` and `…/metrics` answer what the platform ran. These four answer
what was asked of it, and they cost the application nothing: every request to
every Kitchen application crosses the shared Gateway's proxy, so an application
nobody instrumented still has traffic, error and latency numbers. They are the
four golden signals, minus saturation, which `…/metrics` already answers.

All four take the same scope:

| Parameter | Meaning |
|---|---|
| `since` / `until` | RFC 3339 bounds on the window. An hour ending now by default |
| `route` | One route template, spelled as the route table spells it — what clicking a row filters the rest by |
| `health` | `exclude` (the default) or `include` — whether the platform's own health checks count as traffic |
| `pending` | `exclude` (the default) or `include` — whether traffic to a hostname attached to this environment that the platform is not publishing yet counts |

### The platform's own health checks are not traffic

A probe every ten seconds is 8,640 requests a day the application never had,
and a project answering nothing else reads as one with steady traffic — on the
route table the health path is usually the busiest row an idle environment has.
So all four reads drop the rows whose route is the health check *this project
declared*, and every answer says what it did:

```json
{"healthChecks": {"route": "/api/health", "excluded": true}}
```

`route` is the check the platform makes, templated the way the stored rows are,
and is present whether or not the read excluded it — it is what `?health=` is
about. `excluded` is whether these particular numbers left it out. A project
that declared no HTTP health check has neither: `{"excluded": false}`, and
there is nothing to exclude.

Both halves of that are load-bearing, and the first is what keeps the sentence
on the screen true. A request is filed under an environment by the hostnames
its route publishes, so a name the route does not carry — a domain nobody has
verified yet, or one attached to an environment of an `internal`-exposure
project, which is never published at all — has no traffic here to leave out.
Such a domain is not named and nothing is marked excluded for it: it would
otherwise be a permanent sentence about traffic that cannot exist, on the
screen of the person still waiting for the domain to come up. A wildcard
hostname is left out for a different reason — the exclusion matches stored
hostnames exactly, so it can never drop a row a wildcard published, and
claiming otherwise would be worse than counting them.

Three things this deliberately is not:

- **It is not a list of paths that look like health checks.** An application is
  entitled to serve anything at `/health`, and a platform quietly deciding which
  of somebody's routes were not real would be wrong in a way nobody could see.
  What it may discount is the check it was told to make —
  `spec.runtime.health.path` on the project, which is also what the probes ask
  for.
- **It is not a filter at ingest.** The rows are stored and stay readable:
  `?health=include` puts them back into every number here, and `?route=` naming
  the health route counts it — asking for a route by name and being answered
  zero would be the screen arguing with itself, so a named route wins and
  `excluded` comes back `false`.
- **It does not see backwards.** The exclusion is what the project declares
  *now*, so a health path changed inside the window leaves the old one counted.

A worker's own health check (`spec.processes[].health`) never appears: nothing
publishes a worker on the shared Gateway, so its probes are not request rows in
the first place.

### A hostname the platform is not publishing yet is not this environment's traffic

A request is attributed by the hostname it asked for, and the hostnames an
environment answers to are its generated one plus every custom domain attached
to it. A domain joins the environment's route as soon as it is verified, and
the platform starts *answering* on it only once the gateway has accepted that
route — which, for a domain waiting on a certificate, can be a long while.
Requests that arrive in between are addressed to the environment and answered
by the platform's edge, which has no route for the name yet — whatever it
answers with, the application never saw the request.

That window is not quiet, either. Issuing the certificate is what sends traffic
at the name: Let's Encrypt retries `/.well-known/acme-challenge/<token>` for as
long as validation is outstanding, and left in the numbers that is a route the
application never served, a request count it never had, and errors belonging to
the edge — on the screen of exactly the person trying to work out why the
domain will not come up.

So all four reads drop what arrived on a hostname that the environment's route
carries and whose [`RouteProgrammed`](domains.md) condition is not `True`, and
every answer says which hostnames those were:

```json
{"pendingDomains": {"hostnames": ["app.example.com"], "excluded": true}}
```

`hostnames` are the names that are attached and not published, and are present
whether or not the read excluded them — they are what `?pending=` is about.
`excluded` is whether these particular numbers left them out. An environment
whose every hostname is being served has neither: `{"excluded": false}`.

Both halves of that are load-bearing, and the first is what keeps the sentence
on the screen true. A request is filed under an environment by the hostnames
its route publishes, so a name the route does not carry — a domain nobody has
verified yet, or one attached to an environment of an `internal`-exposure
project, which is never published at all — has no traffic here to leave out.
Such a domain is not named and nothing is marked excluded for it: it would
otherwise be a permanent sentence about traffic that cannot exist, on the
screen of the person still waiting for the domain to come up. A wildcard
hostname is left out for a different reason — the exclusion matches stored
hostnames exactly, so it can never drop a row a wildcard published, and
claiming otherwise would be worse than counting them.

Three things this deliberately is not:

- **It is not a judgement about a row.** Nothing stored says which side
  answered a request: a row carries the host, the path, the status and the
  latency, and no upstream, backend or response flag, so a `404` the edge
  produced is indistinguishable from one the application served. What *is*
  known is which hostnames the platform is routing, so the exclusion is by
  hostname and never by guessing at a request.
- **It is not a filter at ingest.** The rows are stored and stay readable:
  `?pending=include` puts them back into every number here. That is deliberate
  rather than tidy — while a domain is coming up, those requests are the
  evidence that the world is reaching the platform for that name at all.
- **It does not see backwards.** The hostnames are the ones the platform is not
  publishing *now*, so a domain that came up inside the window leaves the
  traffic it took before it did counted, and one that has only just gone
  pending takes its earlier traffic out. The hostnames are named for that
  reason: a number that silently dropped rows is a number nobody can reconcile.

Unlike the health checks, a `?route=` filter does not cancel it. A route
template is served on every hostname an environment answers to, so naming one
says nothing about which name was asked, and the row for
`/.well-known/acme-challenge/:token` is the one this exists for.

`GET /environments/{name}/requests/summary` is the header:

```json
{"environment": "shop-production", "edge": {"routed": true},
 "healthChecks": {"route": "/api/health", "excluded": true},
 "pendingDomains": {"excluded": false},
 "since": "2026-08-16T09:00:00Z", "until": "2026-08-16T10:00:00Z", "rollup": "1m",
 "requests": 3600, "requestsPerSecond": 1, "errors": 36, "errorRate": 0.01,
 "p50Ms": 12, "p95Ms": 240, "p99Ms": 900}
```

`since` and `until` are the window that was *answered*, not the one that was
asked for: these numbers are read off pre-aggregated buckets, a bucket is
indivisible, and a window that starts inside one takes the whole bucket. The
start therefore comes back snapped to `rollup`'s resolution — `1m` or `1h` —
and `requestsPerSecond` is per the window reported here. `errors` is answers of
500 and above; a 4xx is the caller's fault and belongs in the route table's
breakdown rather than in the number that says the service is broken.

`GET /environments/{name}/requests/series` is the same signals over time, for
the charts. `?buckets=` asks for a resolution (60 by default, capped at 480),
rounded up to a rung of a fixed ladder so that panning does not restripe the
chart:

```json
{"environment": "shop-production", "edge": {"routed": true},
 "start": "2026-08-16T09:00:00Z", "end": "2026-08-16T10:00:00Z",
 "bucketSeconds": 60, "rollup": "1m",
 "points": [{"start": "2026-08-16T09:00:00Z", "requests": 60, "requestsPerSecond": 1,
             "errors": 1, "errorRate": 0.0166, "p50Ms": 11, "p95Ms": 230, "p99Ms": 880}]}
```

Every bucket in the window is present, including the empty ones: a gap is an
environment that served nothing, which on a traffic chart is the most
interesting shape there is.

`GET /environments/{name}/requests/routes` breaks the window down per route
template — the per-path view, which works because the set of templates is
bounded at ingest:

```json
{"environment": "shop-production", "edge": {"routed": true},
 "items": [{"route": "/checkout/:id", "requests": 400, "requestsPerSecond": 0.11,
            "errors": 4, "errorRate": 0.01, "p50Ms": 30, "p95Ms": 310, "p99Ms": 900}]}
```

`?sort=` is one of `requests` (the default), `errors`, `errorRate` or `p95`,
and `?limit=` how many rows come back (100 by default, capped at 500). The sort
is a query rather than a presentation detail, because it decides which rows
survive the limit: the ten busiest routes and the ten slowest are not the same
ten. A sort nobody offers is a `400` naming the ones that exist.

A path is templated where it is collected, not here: `/users/12345` is
`/users/:id`, a UUID is `:uuid`, a content-hashed asset is `*.js`. Each
environment gets 300 templates, and everything past that is recorded as the
overflow route `/…` — a row that says the classifier missed an identifier
scheme, rather than a rollup quietly growing a series per user id.

`GET /environments/{name}/requests` is the requests themselves, newest first:

```json
{"environment": "shop-production", "edge": {"routed": true},
 "items": [{"timestamp": "2026-08-16T09:59:58.412Z", "host": "shop.apps.example.com",
            "method": "POST", "path": "/checkout/9182", "route": "/checkout/:id",
            "status": 503, "durationMs": 12.5, "protocol": "HTTP/1.1", "source": "gateway"}]}
```

| Parameter | Meaning |
|---|---|
| `method` | One verb. Case-insensitive; the follower stores them canonicalised |
| `status` | A *class* of answer — `5xx`, or plainly `5`. One exact code is not offered |
| `errors` | `1` keeps what the signals count as an error (500 and above). Composes with `status` |
| `limit` | Rows to return, default 200, capped at 5000. The newest are kept |

`path` is the raw path with its query string already gone, and `route` is what
it was templated to; both are kept, because the template is what groups and the
raw path is what makes a mis-templated route diagnosable. The list streams when
asked to, exactly as the log endpoints do — `Accept: text/event-stream` answers
the current page and then every request that arrives after it, one `data:`
event per row. A plain GET on the same URL still answers the bounded page.

Raw rows are kept for at most seven days, while the aggregates the other three
endpoints read are kept for the platform's whole retention and the hourly ones
for far longer — so a listing reaches back less far than a summary of the same
window does, and a wide window is cheap for the three and expensive for this
one.

### What a request row cannot tell you

The vantage point is the platform's ingress, which sees everything that enters
and nothing that stays inside. Four consequences, none of which these endpoints
paper over:

- **No build and no release.** The edge routes to a Service, not to a pod, and
  during a rollout both revisions answer under one route. Rows carry project
  and environment, never a build or a release — correlate with the activity
  feed's deploy entries by time instead.
- **No query strings.** They are stripped before the row is written and never
  stored: privacy and path cardinality settled in one move.
- **No upstream.** A row says what was asked for and what came back, never
  which side answered it — so a `404` the edge produced for a hostname it has
  no route for is indistinguishable from one the application served. Which
  hostnames the platform is publishing is known, though, which is what
  `pendingDomains` above is derived from.
- **gRPC errors are not counted.** A failed gRPC call is an HTTP 200 with a
  `grpc-status` trailer the edge does not read, so `errors` and `errorRate` are
  transport-level for a gRPC service — a screen showing them for one has to say
  so. The `protocol` on a request row (`HTTP/2`) is the only place the platform
  can tell you it is looking at one; the aggregates carry no protocol at all.
- **Nothing east-west.** Service-to-service calls inside the cluster never
  cross the Gateway; `/traffic` sees them as L4 edges, and no request row
  exists for them.

### Environments the golden signals do not fit

A worker, a cron job, an environment whose route is withheld: not everything
the platform runs is on the edge, and four charts of zeroes would describe the
platform rather than the application. Every one of the four answers carries
`edge`, which is what tells that case from a quiet hour:

```json
{"edge": {"routed": false, "message": "no HTTP traffic reaches this environment through the platform's edge: …"}}
```

`routed: false` says nothing publishes this environment on the shared Gateway,
so there is nothing there to observe — the screen says so and leads with what
is real for such a workload: its logs, its resource usage against the release's
limits, and its restarts. `routed: true` with `requests: 0` is the other
answer: it is on the edge, and nothing was asked of it in this window.
`routed` is false only where the platform is *sure*; a route that could not be
read (Gateway API CRDs a version behind, a ClusterRole that may not read them)
leaves it true with a `message` saying the check did not happen, because
declaring an application off the edge on the strength of a failed read is the
loud way to be wrong.

## The crash report

`GET /environments/{name}/diagnostics` answers everything the platform knows
about a container that died, assembled — which is the whole point of it. The
parts exist separately already: the termination is on `…/workload`, the lines
are in the log store, the memory series on `…/metrics`, the cluster's warnings
and the edge's requests in their own tables. What nobody has is the join, and
finding those five things in five places, each with its own window, is the work
this endpoint deletes.

```json
{"environment": "shop-production", "namespace": "kitchen-shop",
 "crashed": true, "restarts": 12,
 "report": {
   "crash": {"pod": "shop-production-7d9f4", "container": "app",
             "reason": "OOMKilled", "oomKilled": true, "exitCode": 137,
             "startedAt": "2026-08-16T09:57:11Z", "finishedAt": "2026-08-16T09:58:02Z",
             "restarts": 12, "previous": true,
             "waiting": "CrashLoopBackOff: back-off 5m0s restarting failed container"},
   "since": "2026-08-16T09:28:02Z", "until": "2026-08-16T10:03:02Z",
   "logs": [{"timestamp": "2026-08-16T09:58:01.902Z", "message": "heap limit reached", "…": "…"}],
   "resources": {"memoryLimitBytes": 536870912, "oomKills": 1, "points": [{"…": "…"}]},
   "events": [{"timestamp": "2026-08-16T09:58:02Z", "reason": "OOMKilling",
               "message": "Memory cgroup out of memory", "…": "…"}],
   "requests": [{"timestamp": "2026-08-16T09:58:02.113Z", "method": "POST",
                 "path": "/import", "status": 502, "durationMs": 30012, "…": "…"}]}}
```

`oomKilled` has its own field beside `reason` because "the kernel killed it for
using too much memory" and "it crashed" are different problems with different
fixes and the same exit code. `previous` says the termination ended the run
*before* the current one, which is the ordinary shape of a crash loop — by the
time anyone looks, the container is either serving again or waiting out its
backoff, and `waiting` is that backoff. Init containers are read too: a
workload that never starts because its init container dies is invisible in the
app container's status.

`since` and `until` bound the assembly, and the sections do not all use the
whole span. The lines and the resource series stop at the termination instant,
because they are what *led up to it* — the lines are the dead container's own,
not the environment's, so that two healthy replicas do not bury the fifty that
matter. The events run past it, because a crash loop keeps announcing itself
and the `BackOff` is the cluster naming the loop. The requests are the ±30
seconds around it, the same width the correlated-logs view uses: a 502 there is
the edge noticing the pod go, and a slow 200 just before it is the load that
preceded it. Those rows include the platform's own health checks, which the
traffic numbers above leave out: the probe that started failing at the moment a
container died is evidence, not traffic. `resources` carries the memory series read against the limit the
release set, and per bucket the restart trajectory — where in the window the
restarts happened, rather than how many there have ever been.

`?logs=` and `?requests=` size the two listings (50 each by default). This is
one assembled screen rather than a search; `/logs` and `…/requests` are where
someone goes when fifty is not enough.

Nothing having crashed is an answer, not an empty report:

```json
{"environment": "shop-production", "namespace": "kitchen-shop", "crashed": false,
 "restarts": 0, "message": "no container in this environment has terminated abnormally, …"}
```

An environment with no pods at all says that instead, and points at the
`Environment`'s own conditions, which are where "nothing was ever materialized"
is explained. A container that exited zero is not a crash — a completed job's
pod, a sidecar told to stop — and calling it one would make the report cry wolf
on every rollout.

The report is all-or-nothing: one half failing fails the request and names the
read that failed, because a section that silently came back empty would be read
as "nothing was logged" or "no warning was raised". Assembling it needs the
telemetry store, so an installation without one answers `503` — but only when
there is something to assemble; whether anything crashed is read off the API
server, and that answer costs the store nothing.

## What is wrong with an environment

`GET /environments/{name}/signals` is the diagnostics strip at the top of the
environment page: *"2 problems: crash-looping (12 restarts in 30m), memory at
96% of limit"*, each linking to the screen that shows the numbers behind it.

```json
{"project": "shop", "environment": "shop-production",
 "evaluatedAt": "2026-08-16T10:00:00Z", "source": "evaluated",
 "counts": {"critical": 1, "warning": 1, "info": 0},
 "items": [
   {"signal": "workload.crashloop", "severity": "critical",
    "scope": {"kind": "environment", "project": "shop", "environment": "shop-production", "name": "app"},
    "fingerprint": "workload.crashloop/shop/shop-production/app",
    "title": "crash-looping", "detail": "12 restarts in 30m; CrashLoopBackOff: back-off 5m0s …",
    "since": "2026-08-16T09:31:00Z",
    "evidence": "/environments/shop-production?section=workload"}],
 "unreadable": [{"input": "http_requests_1m", "reason": "the request series query failed: …"}]}
```

The rules are a versioned catalogue in the operator, and `evaluatedAt` is how
fresh the answer is. `source` says how it was arrived at: `recorded` is the
round the operator's background evaluation loop last wrote to
`signal_transitions`, and `evaluated` is a round taken to serve this request —
which is what comes back when the loop is off, has no store to record into, or
has not run recently enough to be about now. Both are the same shape, and the
strip renders either without knowing which it got. `fingerprint` is stable for
the same underlying condition across evaluations, which is what lets the loop
diff rounds and record transitions instead of re-announcing the same problem
every interval. `detail`'s first clause is the headline number, so a strip can
render `title (first clause)` without knowing anything about the rule that
produced it.

A recorded round is narrowed to this environment the same way an evaluated one
is, and to the *developer's* delivery of each condition: a condition that
reaches both audiences is recorded twice, and the row on this strip is the
project's rather than the operator's.

Findings here are the environment's own and its project's; a saturated node or
an unprogrammed Gateway belongs to the platform and is on the operator's list
instead. `unreadable` is the one field worth reading when `items` is empty: it
names each input the evaluation could not read, once, with the reason. An empty
`items` with an empty `unreadable` means nothing is wrong; an empty `items`
beside an unreadable `http_requests_1m` means nobody looked. The API never
conflates them, and neither should a screen.

An installation with no telemetry store is a third answer again: the rules that
read it do not arise, so they are silently absent from both lists rather than
reported as broken forever.

## The objects the operator materialized

`GET /environments/{name}/objects` answers with the Kubernetes objects behind
an environment — the `Deployment`, the `Service` and the `HTTPRoute` — as the
API server holds them. It is the dashboard's operator mode surfacing what the
reconciler did, so the objects are deliberately *not* translated into the API's
own vocabulary: whoever opens this wants the manifest, and a summary would send
them to a terminal anyway.

**It is `operator`-only, and a developer needing it is a bug.** The premise of
the platform is that a developer never needs a Deployment; and the manifest is
the materialized one, so a project's literal environment variables are in it.
If somebody has to open this to answer a question, the missing thing is a
product surface — file it, rather than widening the role.

```json
{"environment": "shop-production", "namespace": "kitchen-shop", "objects": [
  {"kind": "Deployment", "apiVersion": "apps/v1", "name": "shop-production",
   "namespace": "kitchen-shop", "present": true, "manifest": {"kind": "Deployment", "…": "…"}},
  {"kind": "HTTPRoute", "apiVersion": "gateway.networking.k8s.io/v1", "name": "shop-production",
   "namespace": "kitchen-shop", "present": false, "message": "not materialized"}]}
```

Every expected object is listed whether or not it exists: `present: false` is
the answer to most of the questions this endpoint gets asked — a preview with
no route, an environment stuck before its Service. `manifest` keeps `status`,
which is where the Gateway says whether it accepted the route, and drops the
bookkeeping (`managedFields`, the last-applied annotation) no reader of a
manifest wants.
