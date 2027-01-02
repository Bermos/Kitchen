# Kitchen — Operator REST API

The surface the Kitchen UI, the CLI and CI talk to, served by the operator
alongside the git webhook receiver and published on the shared Gateway at
`https://kitchen.<baseDomain>/api/v1/`.

It is a view onto the same custom resources the controllers reconcile — there
is no second copy of the platform's state. Listing projects reads `Project`
objects; rolling an environment back writes one field of an `Environment`.

## Authentication

Every endpoint is behind the platform's identity provider ([AUTH.md](AUTH.md)).
There is no unauthenticated mode, no local-admin escape hatch, and no
read-only exception: a request without a valid bearer token gets `401` with a
`WWW-Authenticate: Bearer` challenge. An installation running with
`auth.enabled=false` has no issuer, so every endpoint answers 401 — the API
does not fall open when the thing that guards it is missing.

Validation is stateless. The operator fetches the issuer's JWKS once, verifies
the signature, the issuer, the expiry and the audience, and keeps no session.
Key rotation needs no restart: an unknown key id refetches the JWKS.

Both the issuer and the accepted audiences come from the `Kitchen` singleton,
so nothing has to be configured twice:

| | |
|---|---|
| Issuer | `spec.auth.host`, defaulting to `auth.<baseDomain>` |
| Accepted audiences | the issuer, and `spec.api.externalURL` (defaulting to `https://kitchen.<baseDomain>`) |

`--api-audiences` adds more, for installations that mint tokens under another
name.

### Getting a token

**A person, through the UI.** The UI is an OAuth client (Authorization Code +
PKCE, client id `kitchen-ui`), registered by the chart on the first start of
the auth service. It asks the token endpoint for a token for the API by name:

```
POST https://auth.<baseDomain>/oauth2/token
grant_type=authorization_code&client_id=kitchen-ui&code=…&code_verifier=…
&resource=https://kitchen.<baseDomain>
```

The `resource` parameter is what makes the access token a JWT with the API as
its audience. Without it the provider issues an opaque token, which the
operator cannot validate and will refuse.

**Only the platform's own clients may ask for it.** The issuer registers a
client for every application that asks for one (`oidcClient` claims), and those
clients belong to whoever deployed the application. A `resource` from any
client but the dashboard's is refused at the token endpoint (`invalid_target`),
and a token whose `azp` names any other client is refused here — so an
application cannot call this API as the person who signed in to it, however
willingly they pressed "Allow". A token with no `azp` is one minted from a
session, which is the API-key path above and is unaffected. See
[AUTH.md](AUTH.md), "The operator API".

**CI, with an API key.** API keys are the identity provider's (better-auth's
api-key plugin) — see the decision below. The key is exchanged for a
short-lived JWT at the issuer, and the API sees only the JWT:

```sh
TOKEN=$(curl -sS -H "x-api-key: $KITCHEN_API_KEY" \
  https://auth.apps.example.com/token | jq -r .token)

curl -sS -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/projects
```

That token's audience is the issuer, which the API accepts. The key itself
never reaches the operator, so a leaked API key is revoked in one place and
the operator has nothing to invalidate.

**What that token may do is a project role, and nothing else.** A key belongs
to a machine account created for it, and the project it was made for holds a
grant for that account in `spec.access` — `developer` by default, which is the
day job: builds, promotions, rollbacks, environment variables, logs. So a key
is a member of exactly one project and has no platform surface at all: it can
trigger a build on `shop` and it cannot change the base domain, read another
project, or see that another project exists. **Nor can it create one** — the
requirement there is `any person` rather than a role, because a project's
creator becomes its `admin`, and an `admin` issues keys. The two routes the
create-a-project form is filled in from ask the same thing for the consequence
rather than for the reason: they answer from the platform's own git
credential, so a listing is every repository the *installation* reaches, and a
caller who may not create a project has no form to fill in. Nothing about the
role is stored on the key, and there is no fourth role for machines — it is an
ordinary grant on an ordinary project, which is why a key can never outrank
the project it was made for. See [Keys for CI](api/projects.md#keys-for-ci)
for issuing one, and [AUTH.md](AUTH.md#machine-accounts) for why it is built
this way.

**A person's own automation, with a personal key.** A project key is a member
of one project, which is the right credential for a pipeline and the wrong one
for "run the thing I would have run". A **personal key** is the other answer:
it belongs to the account somebody signs in with, so the token it is exchanged
for carries their subject and every role they hold — `admin` on the projects
they administer, the operator hat if they wear one. It is exchanged exactly as
a project key is, at the same endpoint, and nothing downstream can tell the two
apart.

It is a copy of a person's access, said plainly, and it exists because the
thing it replaces is worse: without one, the way to script something only an
admin may do was to copy the dashboard's access token out of the browser — the
same access, with no name, in no list, and revocable by nothing. Four things
bound it, and [accounts.md](api/accounts.md#personal-keys) has them: only a
browser sign-in may issue one (so no credential mints its own successor), it
expires within ninety days, it is listed and revocable by name, and both ends
of its life are in the audit log.

**A key can also be narrower than the person.** Issued with a `role`, it is
fine-grained: it reaches the projects it names and holds at most that role
inside them — the *lesser* of the role and what its owner holds there, resolved
on every request — wears no operator hat, and cannot create a project. The
narrowing is recorded on the Kitchen singleton beside the platform credentials,
so a key with no entry there holds nothing at all rather than falling back to
being its owner.

**Revocation is at the issuer**, for all three kinds. Deleting a key stops it
working immediately, and the operator has nothing to invalidate because it
never held anything; `DELETE /projects/{name}/keys/{key}` deletes it there and
takes the grant off the project in the same request, and `DELETE
/me/keys/{key}` does the same for a personal key — which a key may do to
itself, and should, the moment one leaks.

## Authorization

A token says **who** the caller is. What they may do is Kitchen's own answer,
resolved from the access recorded on its objects. The model — two platform
roles, three project roles, `operator` containing `developer` — is
[AUTH.md, "Who may do what"](AUTH.md#who-may-do-what); it is not restated
here, only applied.

Two axes, because one list cannot answer both "may Anna change the base
domain?" and "may Anna deploy `billing`?":

- the **platform role**, exactly one per account, from `spec.access.operators`
  on the `Kitchen` singleton;
- the **project role**, per account per project, from `spec.access` on each
  `Project`. An operator holds `admin` on every project, present and future.

Beside them, and not a third axis, are **platform scopes**: what a *platform
credential* holds instead of a role, from `spec.access.credentials` on the
singleton. A `Requires` of `operator or platform.read` means either satisfies
the route. A person never holds a scope and a credential never holds a role, so
the two never have to be compared — see
[AUTH.md, "Platform credentials"](AUTH.md#platform-credentials) and
[docs/api/platform.md](api/platform.md) for the routes that issue one.

The `Requires` column on every endpoint below says which of the two it wants.
An unqualified `viewer`, `developer` or `admin` is a **project** role, on the
project the request is about — the path's for `/projects/{name}/…`, and
otherwise the object's own (`spec.projectRef` on a build, a release, an
environment or a claim; the environment's project for a domain). Five values
are not roles:

| Value | Means |
|---|---|
| `any account` | a valid token, and nothing more |
| `any person` | a valid token that is not a CI key's. Not a role — a machine account already holds the role it needs; what this refuses is *widening* it. Three routes, and they are the create-a-project form: `POST /projects`, and the two fields it is filled in from (`GET /connections/{name}/repositories`, `POST /connections/{name}/detect`), which answer from the platform's own git credential |
| `any signed-in person` | a valid token that was *issued to one of the platform's own OAuth clients* — which is to say, one somebody signed in for. It refuses every credential, a personal key included, because a personal key's token is otherwise indistinguishable from its owner's: same subject, same address, same roles, and only the absence of an `azp` claim to tell them apart. One route: `POST /me/keys`, where what it keeps is that no credential mints its own successor |
| `any account — filtered` | a valid token; the answer is narrowed to the projects the caller can see |
| `any account — body varies` | a valid token; the shape of the body depends on the caller's platform role, and any list inside it is narrowed to the projects they can see. Two routes: `GET /status` and `GET /connections` |
| `operator or <scope>` | the operator role, **or** a platform credential holding that scope. A route that names no scope is the operator's and cannot be reached by any credential, which is why almost every operator row here says only `operator` |

The whole table lives in one place in the operator — `internal/api/policy.go`,
which every route is registered from — so a route cannot exist without a
requirement, and the dashboard's copy of it is generated rather than written
twice.

**A route that names no scope can never be reached by a credential**, and that
is the default rather than something to remember. Adding a scope to a route is
an edit to `internal/api/policy.go` in the line that says what the route does;
four categories will never carry one, and a test holds it: issuing a credential
of either kind, `PATCH /settings` (it carries the operator list), `/updates`,
and every connection write.

**A requirement is a floor.** A route is the unit of authorization, so a
condition that depends on the *body* of one request rather than on the route
cannot be a row: it is checked in the handler, above the row's role, and
refused with a `403` naming the field and the role it wants. There are two.

**†** — `deletionPolicy: Delete` on a claim destroys the provisioned resource
and the data on it, which makes asking for it, and deleting a claim that
already carries it, `admin`'s rather than `developer`'s. The rows stay
`developer` because that is what claiming and unclaiming otherwise need.

**‡** — promoting a recovery over a claim's own database replaces what every
environment of the project reads, so it takes the same role for the same
reason. Its row is `developer` like the rest of the recovery surface, and the
handler is where the `admin` is; the displaced database is kept either way,
which is what makes recovering itself the day job it is marked as.

### Being refused

**`403` names the role it wanted**, and what would have satisfied it:

```json
{"error": "you have viewer on shop; redeploying needs developer"}
```

```json
{"error": "changing the platform's settings needs the operator role; you are a member"}
```

**And a scoped route names the scope**, the same way:

```json
{"error": "exporting the platform's state needs the operator role, or a platform credential scoped backup.run; this credential holds platform.read"}
```

A credential narrowed to named projects, asking about one it was narrowed away
from, is told which it was narrowed to — the narrowing is not a secret from the
credential it was applied to:

```json
{"error": "exporting a project's audit pack is scoped compliance.read on this credential, which was narrowed to billing, shop"}
```

**`404` is what an object you hold no role on looks like.** Not `403`: on a
platform where developers are not meant to see each other's projects, "you may
not know whether `billing` exists" is the right answer, and a refusal that
differed from a missing object would be the answer to the question it was
withholding. So a build of somebody else's project, a `?project=` naming one,
and a saved query that mentions one are all answered exactly as if they were
not there. A `403` therefore always means *you can see this, and you may not do
that* — which is what makes it worth naming a role in.

## Endpoints

All paths are relative to `/api/v1`. Collections answer `{"items": [...]}`;
errors answer `{"error": "..."}` with a message meant to be read by whoever
sent the request — a few routes add a machine-readable `reason` beside it
where one status covers findings a client should tell apart, such as a
[replay](api/decisions.md#what-replay-checks-before-it-re-runs-anything)
refused because the decision store contradicted itself. The `Requires` column
is explained under [Authorization](#authorization) above.

**Every route here is also reachable from a terminal.** The `kitchen` CLI
([CLI.md](CLI.md)) wraps the common ones as commands and reaches the rest with
`kitchen api METHOD PATH`, so a route added below is usable from the command
line the day it lands. A route added, renamed, or given a different requirement
is therefore a decision about the CLI as well — add a command or leave it to
`kitchen api`, but decide. The CLI's own tests check every endpoint its commands
name against `internal/api/policy.go`, so a route that moves fails them too.

| Method | Path | Does | Requires |
|---|---|---|---|
| GET | `/projects` | List projects | any account — filtered |
| POST | `/projects` | Create a project — from a repository, or from an image somebody else built — with what the institution declares about it: `dataClass`, `criticality`, `rto`, `rpo`. None of the four is defaulted; an empty string is the answer "unclassified" or "undesignated", and an absent field says nothing | any person |
| GET | `/projects/{name}` | One project — its env vars by name and whether each has a value, never the value itself (that is the route below, at `developer`); its configuration files, and a secret one's digest rather than its content | `viewer` |
| PATCH | `/projects/{name}` | Change its settings — branch, previews, build, runtime, workloads, configuration files, what it offers other projects, and the version of the image a project with no repository runs (which starts an acquisition). Not its env vars | `admin` |
| PATCH | `/projects/{name}/env` | Change its environment variables — the whole list | `developer` |
| GET | `/projects/{name}/env` | The same variables with the literal values the project typed — the one route that answers a stored value. A variable reading a secret or a claim answers the reference it names, never what is behind it, and the read is recorded where the installation keeps an audit log | `developer` |
| GET | `/projects/{name}/secrets` | Its own secrets by name, and the reference each is read by. Never a value | `viewer` |
| PUT | `/projects/{name}/secrets/{secret}` | Set one, or replace the value of one already there. The value goes in and never comes back out | `developer` |
| DELETE | `/projects/{name}/secrets/{secret}` | Remove one, unless a variable still reads it | `developer` |
| PUT | `/projects/{name}/files/{file}` | Set the content of one of its secret configuration files, or replace it. The content goes in and never comes back out | `admin` |
| DELETE | `/projects/{name}` | Delete it, and everything derived from it. Refused with `409` while another project binds to one of its offerings, naming them; `?breakBindings=true` deletes it anyway and leaves those claims failing | `admin` |
| GET | `/projects/{name}/builds` | That project's builds, newest first | `viewer` |
| POST | `/projects/{name}/builds` | Build a commit — a rebuild | `developer` |
| POST | `/projects/{name}/acquisitions` | Take a new digest of the image a project runs — "check now", or `{"digest": "sha256:…"}` for one exactly. `202`, and the Build that carries it. Refused on a project built from a repository, which is moved by a commit | `admin` |
| GET | `/projects/{name}/releases` | That project's releases, newest first | `viewer` |
| GET | `/projects/{name}/environments` | That project's environments | `viewer` |
| POST | `/projects/{name}/environments` | Declare one before anything deploys into it, with its bar already set. The type is derived from the project's promotion pipeline; the owners, requirements, `dataClass`, `residency`, `serves`, `criticality`, `rto` and `rpo` in the body are the owners' declaration and an environment that does not exist yet has none, so those are the operator's | `developer` to reach; the handler admits the declaration fields from operators alone |
| GET | `/projects/{name}/audit-pack` | One project's whole compliance answer for one half-open window, signed and byte-reproducible: inventory, change log with author and approver, promotions and their decisions with reproduction inputs, the evidence index per artifact, exceptions, recertification cycles, drift, the audit log's slice and every signed statement carried whole. `?from=` and `?to=` are required; `?format=` is `json`, `dsse` or `html` | `operator` or `compliance.read`, which a credential may be narrowed to named projects for |
| GET | `/projects/{name}/requests` | What other projects have asked to bind of this one's offerings, oldest first — waiting, admitted or refused, each naming the project, the claim and the account that asked | `admin` |
| PATCH | `/projects/{name}/requests/{claim}` | Admit one consumer to an offering, or withdraw one: `{"decision": "approved"}`, or `denied` with the `reason` the consumer reads on its claim | `admin` |
| GET | `/projects/{name}/members` | Who holds a role on it — the readable form of `spec.access` | `viewer` |
| POST | `/projects/{name}/members` | Give somebody a role. The address is resolved to a `sub` before it is written | `admin` |
| PATCH | `/projects/{name}/members` | Move a member to another role | `admin` |
| DELETE | `/projects/{name}/members` | Take a member off the project | `admin` |
| GET | `/projects/{name}/keys` | That project's CI keys — never their values | `viewer` |
| POST | `/projects/{name}/keys` | Issue one. The key is answered once, and the grant is written with it | `admin` |
| DELETE | `/projects/{name}/keys/{key}` | Revoke one, and take its grant off the project | `admin` |
| GET | `/builds` | Every build. `?project=` filters | any account — filtered |
| GET | `/builds/{name}` | One build | `viewer` |
| POST | `/builds/{name}/cancel` | Stop it — the Build stays, phase `Cancelled` | `developer` |
| GET | `/builds/{name}/logs` | That build's output | `viewer` |
| GET | `/builds/{name}/attestations` | The signed evidence attached to one image the build produced. `?workload=` names which; without it, the project's own | `viewer` |
| POST | `/builds/{name}/gates` | Submit a quality gate result produced elsewhere. `workload` in the body names which image it ran over | `developer` |
| GET | `/builds/{name}/vex` | One image's OpenVEX statements, joined to the findings they modify. `?workload=` names which | `viewer` |
| POST | `/builds/{name}/vex` | Attach an OpenVEX document to one image of that build's unit | `admin` |
| GET | `/releases` | Every release. `?project=` filters | any account — filtered |
| GET | `/releases/{name}` | One release, with the unit's per-artifact attestation answer | `viewer` |
| GET | `/releases/{name}/config-diff` | What moving to this release would change about the configuration another one is running with. `?against=` names that other release, and is required | `viewer` |
| GET | `/projects/{name}/promotions` | That project's promotions, newest first. `?environment=`, `?release=`, `?phase=` | `viewer` |
| POST | `/projects/{name}/promotions` | Ask for a release to land on an environment; the policy decides | `developer` |
| GET | `/promotions/{name}` | One promotion: the phase, the verdict, and the unmet rules by id | `viewer` |
| POST | `/projects/{name}/exceptions` | Request a break-glass exception; the escalation ladder decides who must approve | `developer` |
| GET | `/exceptions` | The exception register, soonest to expire first. `?project=`, `?environment=`, `?historical=true` | any account — filtered |
| GET | `/exceptions/{name}` | One exception whole: the grant, and every promotion that relied on it | `viewer` |
| PATCH | `/exceptions/{name}` | Resolve it, with a reason on the record | `admin` |
| GET | `/environments` | Every environment. `?project=` filters | any account — filtered |
| GET | `/environments/{name}` | One environment | `viewer` |
| PATCH | `/environments/{name}` | Move it to another release — promotion and rollback. An environment with requirements answers `202` with the Promotion the move became | `developer` |
| DELETE | `/environments/{name}` | Tear down a stuck preview, or a declared environment nothing has ever deployed into. An environment running a release is torn down with its project, never on its own | `developer`; the handler asks the environment's owners or an operator where it declares a bar |
| POST | `/environments/{name}/redeploy` | Deploy the commit it is already on again, with the project's settings as they stand now. Answers `202` with the Release it made — or with the Promotion it became, where the environment declares requirements | `developer` |
| POST | `/environments/{name}/pause` | Pause a preview: its workloads stop and its release is no longer kept by retention. `400` for anything but a preview, `409` if it is already paused. Answers `202` | `developer` |
| POST | `/environments/{name}/resume` | Bring a paused preview back — or a preview whose release is gone, paused or not. Answers `202` with `outcome: scaleUp`, or `outcome: rebuild` and the build of the pull request's head when its release was pruned while it was paused | `developer` |
| GET | `/environments/{name}/logs` | That environment's runtime logs | `viewer` |
| GET | `/environments/{name}/workload` | What it is running: replicas, restarts, uptime, resources, pods | `viewer` |
| GET | `/environments/{name}/processes` | Its workers, services, scheduled jobs and deploy tasks, and how each is getting on | `viewer` |
| GET | `/environments/{name}/processes/{process}/runs` | One scheduled job's or deploy task's recent runs, newest first | `viewer` |
| POST | `/environments/{name}/processes/{process}/runs` | Run a scheduled job now, off its schedule — or run a deploy task again, which resumes a deploy its failure stopped | `developer` |
| GET | `/environments/{name}/metrics` | What it *has been* running: CPU, memory, replicas and restarts over a window | `viewer` |
| GET | `/environments/{name}/requests/summary` | The golden-signal header: traffic, error rate and latency over a window | `viewer` |
| GET | `/environments/{name}/requests/series` | The same signals over time — the charts | `viewer` |
| GET | `/environments/{name}/requests/routes` | One row per route template, sortable — the per-path breakdown | `viewer` |
| GET | `/environments/{name}/requests` | The requests themselves, newest first. Filterable, and live-tails like logs | `viewer` |
| GET | `/environments/{name}/diagnostics` | The crash report: everything about the last abnormal termination, assembled | `viewer` |
| GET | `/environments/{name}/signals` | What is wrong with it right now — the diagnostics strip | `viewer` |
| PATCH | `/environments/{name}/requirements` | Change the bar it sets — the policy bundle, its parameters, its owners, and who it serves (`serves`: which classes of another project's environments may bind to an offering served from here) | `viewer` to reach; the handler admits only `spec.owners` and operators |
| GET | `/environments/{name}/eligibility` | How a release measures up against that bar, from stored evidence alone | `viewer` |
| GET | `/environments/{name}/objects` | The Kubernetes objects the operator materialized for it | `operator` |
| GET | `/logs` | The whole logs table, filtered by a query. `?q=` | any account — filtered |
| GET | `/logs/histogram` | The same selection counted over time — the shape of the window | any account — filtered |
| GET | `/logs/facets` | The same selection's distinct values per field, with counts | any account — filtered |
| GET | `/logs/patterns` | The same selection's messages collapsed into templates | any account — filtered |
| GET | `/logs/saved` | Saved queries — selections someone kept under a name | any account — filtered |
| POST | `/logs/saved` | Keep the current selection under a name, with the caller's project scope recorded on it | any account — filtered |
| PATCH | `/logs/saved/{name}` | Set, change or remove the standing alert on one — a threshold over a window, asked on a schedule. `alert: null` removes it. The selection itself is not editable | any account — filtered |
| DELETE | `/logs/saved/{name}` | Forget one | any account — filtered |
| GET | `/events` | The platform's recent activity, newest first. `?project=` and `?limit=` filter | any account — filtered |
| GET | `/notifications/subscriptions` | Where the platform sends an account of itself. `?project=` filters; a platform subscription is the operator's alone | any account — filtered |
| POST | `/notifications/subscriptions` | Subscribe an address to a project's events. Carries the signing key; echoes none of it. Naming no project asks for every project's events and needs `operator` | `admin` |
| GET | `/notifications/subscriptions/{name}` | One subscription, its counters and its last outcome | `viewer` |
| PATCH | `/notifications/subscriptions/{name}` | Change the address, the events, the bounds or the suspension — or rotate the signing key. The scope cannot be changed | `admin` |
| DELETE | `/notifications/subscriptions/{name}` | Delete it, its signing key and its delivery history | `admin` |
| GET | `/notifications/deliveries` | Every delivery, newest first, dead letters included. `?subscription=`, `?phase=` | any account — filtered |
| POST | `/notifications/deliveries/{name}/retry` | Put a dead letter back on the queue. `202` | `admin` |
| GET | `/access/identities` | Who holds what on the platform right now, one row per grant, with last activity and whether anything is still behind it | `operator` or `compliance.read` |
| GET | `/access/reviews` | The recertification register, newest first. `?historical=true` adds the closed cycles | `operator` or `compliance.read` |
| POST | `/access/reviews` | Open a recertification cycle out of cadence; the snapshot is frozen on the spot | `operator` |
| GET | `/access/reviews/{name}` | One cycle whole: the snapshot, every decision, and the artefact it produced | `operator` or `compliance.read` |
| PATCH | `/access/reviews/{name}` | Record decisions, close the cycle, or both. Closing applies the revocations and mints the artefact | `operator` |
| GET | `/audit` | The tamper-evident log of state transitions. `?kind=`, `?name=`, `?project=`, `?actor=`, `?privileged=true`, `?privilegeClass=`, `?since=`, `?until=`, `?limit=` | any account — filtered |
| GET | `/audit/verify` | Re-derive the chain's hashes over a run and report every break. `?from=`, `?limit=` | `operator` or `compliance.read` |
| GET | `/compliance` | What the platform is producing: whether the audit log is recording, decisions are stored, the key artifacts are signed under, and the conditions nobody has tended to | `operator` or `compliance.read` |
| GET | `/compliance/inventory` | Every environment and claim with its data class, provenance and residency — the classification inventory, exportable in one request | any account — filtered |
| GET | `/compliance/drift` | Deployed releases measured against their environment's bar today: what is running that no longer meets it, and whether each rule started failing after promotion or was waived there. `?project=`, `?environment=`, `?all=true` | any account — filtered |
| GET | `/compliance/criticality` | The function-to-resource mapping: every designated function with the environments, releases, claims, connections, domains and third parties behind it. `?criticality=` narrows to a designation and worse, `?project=` to one | any account — filtered |
| GET | `/compliance/dependents` | The reverse query: which environments break if one connection, or one third party, is unavailable — with their designations and the tightest RTO among them. `?connection=` or `?provider=`, exactly one | any account — filtered |
| GET | `/decisions` | Stored policy decisions, newest first. `?project=`, `?environment=`, `?release=`, `?verdict=`, `?kind=`, `?since=`, `?until=`, `?limit=` | any account — filtered |
| GET | `/decisions/{id}` | One decision whole, with the full input it can be replayed from | any account — filtered |
| POST | `/decisions/{id}/replay` | Re-evaluate it from its stored inputs and compare the verdicts | `developer` on the decision's project, enforced by the handler |
| GET | `/policy/bundles` | The policy bundles available to require: digest, source, rule ids | `operator` |
| GET | `/metrics/overview` | The dashboard's numbers, pre-aggregated. `?project=` narrows | any account — filtered |
| GET | `/traffic` | The service map: aggregated flow edges. `?project=`, `?since=`, `?until=` | any account — filtered |
| GET | `/topology` | The architecture: environments, resources, offerings, domains and connections, and the declared edges between them. `?project=` narrows to one project and its neighbours | any account — filtered |
| GET | `/topology/traffic` | The observed traffic laid onto the same graph, each pair declared, undeclared, platform or external. `?project=`, `?since=`, `?until=` | any account — filtered |
| GET | `/traces` | Traces in a window. `?project=`, `?environment=`, `?service=`, `?errors=1`, `?minDuration=` | any account — filtered |
| GET | `/traces/{traceId}` | One trace's spans, oldest first — the waterfall | any account — filtered |
| GET | `/me` | Who the caller is: subject, address, name and platform role | any account |
| GET | `/me/keys` | The caller's own personal keys: name, prefix, when each was made, last used and when it lapses. Never a value | any account |
| POST | `/me/keys` | Issue one, unrestricted or scoped to named projects at a named role. The key is in this response and in no other; only a browser sign-in may ask | any signed-in person |
| DELETE | `/me/keys/{key}` | Revoke one of the caller's own keys. `204`. A key may revoke itself | any account |
| GET | `/status` | The platform as it is running: cluster, tunnel, build queue, components | any account — body varies |
| GET | `/alerts` | Every open delivery this caller may read, at the tier they read it at, with what is mitigating it. `?project=` narrows | any account — filtered |
| POST | `/alerts/ack` | Record that somebody has seen a condition, which is what stops the escalation clock | member of the delivery's project for the `developer` row, `operator` for the operator's, enforced by the handler |
| POST | `/alerts/silence` | Quieten one delivery, with a reason and an expiry. Never reaches the other audience's row | as above |
| POST | `/alerts/unsilence` | Lift a silence before it expires — a record, not a deletion | as above |
| POST | `/alerts/claim` | Take the escalated ticket. Any operator; there is no rota | `operator` |
| GET | `/platform/signals` | Every finding firing anywhere on the platform, worst first — the problems list | `operator` or `platform.read` |
| GET | `/platform/nodes` | Per node: conditions, pods, and when its collector last shipped anything | `operator` or `platform.read` |
| GET | `/platform/workloads` | Every workload and pod on the platform — and the workloads with no pods at all | `operator` or `platform.read` |
| GET | `/platform/edge` | Cross-project traffic, the Gateway, the tunnel and the certificates | `operator` or `platform.read` |
| GET | `/platform/storage` | Volumes and what mounts them, plus the telemetry store's own health and the registry's: what the prune pass removed, its reserve and garbage collector, and its largest repositories | `operator` or `platform.read` |
| POST | `/platform/storage/claims/{name}/resize` | Grow one of the platform's own volumes. `202`; the operator expands the claim and rewrites the StatefulSet behind it | `operator` |
| GET | `/platform/events` | The cluster's Warning history, faceted. `?reason=`, `?kind=`, `?node=`, `?search=` | `operator` or `platform.read` |
| GET | `/platform/ingest` | Collector presence and freshness, and what the flow follower lost | `operator` or `platform.read` |
| GET | `/platform/retention` | How long each class of what the platform keeps is kept, and how far back each one actually goes | `operator` or `platform.read` |
| PATCH | `/platform/retention` | Change any class's retention. Refuses an audit retention under the documented floor without an explicit override | `operator` |
| GET | `/platform/policy` | What this installation counts as worth hearing: the correlation threshold and window, the escalation clock, the longest silence, and the three presets | `operator` |
| PATCH | `/platform/policy` | Change any of those numbers, or rebase on a preset. Every finding records the values it was evaluated against | `operator` |
| GET | `/platform/backup` | What an export would carry, what it would not, and whether this cluster can snapshot volumes | `operator` or `backup.run` |
| POST | `/platform/backup` | Export the platform's state as one gzipped tar | `operator` or `backup.run` |
| PUT | `/platform/backup/destination` | Set where scheduled archives are written, and what encrypts them there. Carries the bucket's credential and the archive's key; echoes neither | `operator` |
| DELETE | `/platform/backup/destination` | Remove the destination and the credential this API wrote for it | `operator` |
| GET | `/platform/backup/runs` | What the destination actually holds: key, size, time | `operator` or `backup.run` |
| POST | `/platform/backup/runs` | Take a backup to the destination now. `202` with the Job's name | `operator` or `backup.run` |
| GET | `/platform/credentials` | Every platform credential this installation has issued: its scopes, what it was narrowed to, when it expires, when it was last used. Never a value | `operator` |
| POST | `/platform/credentials` | Issue one. The credential is in this response and in no other. Names no scope on purpose — no credential may mint another | `operator` |
| DELETE | `/platform/credentials/{name}` | Revoke one and take its grant off the platform. `204` | `operator` |
| GET | `/settings` | The platform's settings — the `Kitchen` singleton, operator list included | `operator` |
| PATCH | `/settings` | Change the build and telemetry defaults, or who the operators are | `operator` |
| GET | `/updates` | The platform's own version, what it can upgrade to, and every upgrade it has attempted. `?refresh=true` asks the registry again | `operator` |
| POST | `/updates` | Upgrade the platform | `operator` |
| GET | `/updates/{name}` | One upgrade | `operator` |
| GET | `/updates/{name}/logs` | One upgrade's helm output. Streams with `Accept: text/event-stream` | `operator` |
| GET | `/addons` | The catalogue of platform dependencies this operator can install, each with what the cluster has | `operator` |
| POST | `/addons` | Ask for a catalogue entry the platform has no addon for | `operator` |
| GET | `/addons/{name}` | One entry | `operator` |
| GET | `/addons/{name}/upgrades` | What the platform has upgraded it from and to, when, and how it went | `operator` |
| PATCH | `/addons/{name}` | Turn its install on or off, or say where it goes | `operator` |
| DELETE | `/addons/{name}` | Remove it. `202` — the operator finishes it, and refuses while anything provisions through it | `operator` |
| GET | `/connections` | An operator: every connection (never their credentials). Anybody else: the picker — name, capabilities, readiness | any account — body varies |
| GET | `/connections/{name}/repositories` | What this connection's credential can see, for the repository field of the create-a-project form | any person |
| POST | `/connections/{name}/detect` | What the platform makes of a repository, read the way a build would, before the project exists. Only for repositories the connection lists; `403` otherwise | any person |
| POST | `/connections` | Create one — the credential goes in, and never comes back out | `operator` |
| POST | `/connections/test` | Try a credential against its provider, storing nothing | `operator` |
| GET | `/connections/{name}` | One connection | `operator` |
| PATCH | `/connections/{name}` | Rotate the credential, change the config, or both | `operator` |
| DELETE | `/connections/{name}` | Delete it, unless something still uses it | `operator` |
| GET | `/persistent-volumes` | The volumes the platform wrote for storage that existed before the cluster did, and what each points at. Only the ones it wrote | `operator` |
| POST | `/persistent-volumes` | Write one, `nfs` or `csi`, so that a claim can bind it. Nothing is created on the server; `hostPath` is refused in words, and the reclaim policy is always `Retain` | `operator` |
| DELETE | `/persistent-volumes/{name}` | Remove the platform's record of it — never the data. Refused while a claim mounts it, naming the claim | `operator` |
| GET | `/domains` | Every custom domain. `?environment=` filters | any account — filtered |
| POST | `/domains` | Attach one — the response carries the DNS record to create | `developer` |
| GET | `/domains/{name}` | One domain, verification instructions included | `viewer` |
| DELETE | `/domains/{name}` | Detach it; the operator removes its certificate | `developer` |
| GET | `/offerings` | The offering catalogue: what every project on this platform offers the others, and which environment serves each. An `open` offering is listed to any account, because any project may bind to it; `mine` marks the ones a project this account is on makes | any account |
| GET | `/claim-types` | What can be claimed: every claim type, and what each provider that fulfils it declares about previews, idling and deploys | any account |
| GET | `/claim-volumes` | What a volume claim could bind: the cluster's existing volumes, what each offers, who already holds it, and whether a new claim could write it | any account — filtered |
| GET | `/claims` | Every resource claim. `?project=` filters | any account — filtered |
| POST | `/claims` | Ask for a provisioned resource: a database, a bucket or a cache from a connection — optionally naming what it has to be, and what previews get — an OAuth client from the platform's identity provider, a persistent volume mounted into one of the project's processes — cut fresh, or an existing one the platform did not create — the keys a worker connects to Inngest with, or a binding to something another project offers. On an offering that admits consumers by request, the claim *is* the request and waits in `PendingApproval` | `developer` † |
| GET | `/claims/{name}` | One claim | `viewer` |
| DELETE | `/claims/{name}` | Delete it — what happens to the data is its `deletionPolicy`'s call; an OAuth client is always deregistered, and an Inngest app's preview environments are archived | `developer` † |
| PUT | `/claims/{name}/stages/{environment}` | Whether one stage shares production's resource, `{"shared": true}`, or has its own: `202`. A new one starts empty, and the stage moves once it is ready | `developer` |
| DELETE | `/claims/{name}/stages/{environment}` | Destroy the resource a stage had of its own, and its data: `202`. Refused with `409` while the stage reads it | `admin` |
| POST | `/claims/{name}/request` | Ask again for a binding the providing project refused, on the same claim. No body | `developer` |
| GET | `/claims/{name}/recoveries` | How far back this claim's provider can reconstruct its data, and the copies already recovered | `viewer` |
| POST | `/claims/{name}/recoveries` | Recover the data to a moment inside that window: `202`, and a *copy* with an address of its own — the claim keeps reading what it was reading | `developer` |
| POST | `/claims/{name}/recoveries/{recovery}/promote` | Make that copy the claim's binding: `202`, and the database it displaces is kept | `admin` ‡ |
| DELETE | `/claims/{name}/recoveries/{recovery}` | Discard a copy nobody promoted, and its data with it: `202` | `developer` |

## Conditions

Every object that has them carries `conditions`, and they are Kubernetes'
shape with one field added:

```json
{"type": "Previews", "status": "False", "reason": "Disabled", "severity": "info",
 "message": "previews are turned off for this project: a pull request against it gets no environment of its own",
 "lastTransitionTime": "2026-09-01T08:00:00Z"}
```

**`severity` is how much attention this condition deserves, and `status` is
not.** A condition's status says whether the statement in its *type* holds:
`Previews=False` means this project gets no preview environments, which is
either a setting somebody chose or a repository it does not have — and neither
is a fault. Reading `False` as broken is what drew two healthy projects as
failures on the dashboard's attention band (#436).

| `severity` | What it means |
|---|---|
| `error` | Something is wrong and stays wrong until somebody acts |
| `warning` | Something may be wrong: unassessed, or on its way somewhere |
| `info` | A statement worth reading that is not a fault — a setting, or a fact about what cannot be known |
| `none` | Nothing to say: the statement in the type holds |

It is always present. The API computes it from the condition's type and
reason in one place — `internal/api/conditions.go` — against the operator's
own exported reason constants, so a client never keeps a list of benign
reasons of its own: such a list would drift from the operator the first time
somebody added one. `BackupReady=False` with reason `NotScheduled` is `error`
on purpose: "not every `False` is a fault" is not "no `False` is".

## Endpoint reference

What to send each route, what comes back, and why it answers the way it
does — one file per resource.

They are separate files because a single page was the most conflicted file
in this repository: every change that added an endpoint appended a section
to the same 2000-line document, so two unrelated features could not be
written at the same time without colliding. One file per resource makes two
such changes two changes to two different files.

- [Accounts](api/accounts.md) — who the caller is, what they may do, and the personal keys they sign their own automation with
- [Access and recertification](api/access.md) — who holds what, the cycles that review it, and the writes the platform did not make
- [Projects](api/projects.md) — settings, environment variables, membership, CI keys, and deletion
- [A project's own secrets](api/secrets.md) — the credentials Kitchen did not mint, written once and never read back
- [Configuration files](api/files.md) — what software the platform did not build is configured by: content, a path, and the workloads that read it
- [Builds](api/builds.md) — starting and cancelling one, what it reused, and the evidence it left
- [Environments and releases](api/environments.md) — rolling back, what is running, what is wrong with it, and the bar an environment sets
- [Workloads](api/processes.md) — the workloads a project ships besides its web one, how they reach each other, the work that runs before a release takes traffic, their runs, and running one now
- [Addons](api/addons.md) — the dependencies the platform installs into the cluster it owns
- [Connections](api/connections.md) — the credentials the platform holds
- [Volumes the platform did not create](api/volumes.md) — pointing the platform at an export or a share that already holds data, so a claim can mount it
- [Claims](api/claims.md) — asking for a resource, and what every provider declares about previews, idling and deploys
- [Custom domains](api/domains.md) — putting an environment on an address of its own
- [Logs and queries](api/logs.md) — reading them, following them live, querying them, and saving a query
- [Metrics, traffic and traces](api/telemetry.md) — the golden signals, the request rows behind them, and the spans
- [The architecture](api/topology.md) — what the projects are made of and depend on, declared and observed
- [Alerts](api/alerts.md) — what the catalogue found, at the tier each audience reads it at, and the acknowledgements, silences and claims about it
- [The activity feed and the audit log](api/audit.md) — what the platform did, best-effort and tamper-evident
- [Notifications](api/notifications.md) — subscribing an address to what the platform does, the signed payload it is sent, and the dead letters when it was not taken
- [Policy decisions](api/decisions.md) — every verdict the policy engine reached, the bundles it evaluates, replaying a decision, and the drift view over them
- [Promotions](api/promotions.md) — the staged pipeline: asking for a release to land, and what the policy decided
- [Exceptions](api/exceptions.md) — break-glass: bounded, two-person, per-rule waivers, and the register of every one
- [Criticality and disruption tolerance](api/criticality.md) — designating a function, the map of everything supporting it, and what breaks when a third party is unavailable
- [The audit pack](api/audit-pack.md) — one project's whole compliance answer for one window, signed, reproducible, and readable by somebody who is not an engineer
- [Platform status and the operator's screens](api/platform.md) — whether the platform is healthy, and everything behind /platform
- [Settings and updates](api/settings.md) — the installation's own configuration, and moving it to a new version

## Status codes

| Code | When |
|---|---|
| `200` / `201` | Fine |
| `202` | Accepted — the operator's finalizers finish the work after the response |
| `204` | Deleted, nothing left to describe |
| `400` | The request cannot be carried out as written |
| `401` | No valid token — including when the platform has no identity provider |
| `403` | Your account may not do this — the message names the role it wanted. Also the operator's own service account being refused by the cluster |
| `404` | No such object, or no such endpoint |
| `409` | Someone else changed the object first, it already exists, it already finished, or something still uses it |
| `503` | A capability this endpoint needs is not installed, or a store it reads did not answer |

## The platform's release, on every response

**Every response under `/api/` carries `X-Kitchen-Version`**, the release the
operator is running — a bare SemVer with no leading `v`, the same number the
dashboard's sidebar shows and `/config.json` reports in its body. It goes out
on answers, on refusals and on 404s alike, since a client too old to
authenticate is one that most wants telling.

It exists so a client can find out it is behind the installation without asking:
one tag versions the chart, both images and the CLI, so the two numbers are
directly comparable, and the header arrives on the back of a call the client was
making anyway. That is the whole of `kitchen`'s "this binary is older than the
installation" warning — see [CLI.md](CLI.md#keeping-the-cli-in-step).

A client that does not recognise the header ignores it, and a platform from
before it existed sends none; neither is an error, and nothing on either side
may require it.

## Decisions

| Decision | Choice | Why |
|---|---|---|
| Token validation | Stateless, against the issuer's JWKS | No session state in the operator; the identity provider stays swappable |
| Token audience | The API's own URL (`resource=`), or the issuer | A resource server should be able to tell a token meant for it from a token meant for everything |
| CI tokens | better-auth's api-key plugin, exchanged for a JWT at the issuer | The plugin already holds the operator's own credential; keeping key lookup at the issuer keeps the operator's request path stateless |
| What a CI key may do | A project role on a machine account created for the key, in the same `spec.access` as everybody else's | A key that carried permissions of its own would be a second permission system; a grant on the project means a key cannot outrank the project it was made for, and revocation stays at the issuer |
| Response shapes | The API's own vocabulary, not raw custom resources | A stable contract for the UI, and freedom to change how state is stored |
| Condition severity | Computed here from the condition's type and reason, keyed on the operator's own constants | A condition's `status` says whether its statement holds, not whether anything is wrong; a list of benign reasons kept in a client would drift from the operator the first time somebody added one |
| Write surface | The full project, connection and claim lifecycle, rebuild and cancel, promote/rollback, preview teardown, the settings' runtime defaults, and the platform's operator list | Nothing a user does in the platform's normal running should need `kubectl`; domain writes wait for their reconciler, because a write over objects nothing reconciles only looks like it works |
| Environment variables | A route of their own, `PATCH /projects/{name}/env`, rather than a field the settings route lets a developer through for | A whole route is the unit of authorization; a handler that decided by which key the body carried would apply the response-body exception to a write, and a dropped `env` would be a lost write that read as a successful one |
| The operator list | On `GET`/`PATCH /settings`, which are already operator-only, rather than a surface of its own | It is the platform's own access list, like the base domain and the issuer beside it; a list that is enforced against and seeded on upgrade but served by nothing is one somebody opens `kubectl` to read |
| Credentials | Write-only: the operator stores them in Secrets and never echoes them | "Credentials never leave the operator" survives the API growing a write surface |
| A configuration file's secrecy | A flag on the one file object, with the *content* on a route of its own rather than a second list of files | A file is one thing whether or not its content is a credential — a name, a path, the workloads that read it — and a file that becomes secret keeps all of it; splitting the declaration would mean moving it house to change one property, while splitting the write is what the credential rule actually requires |
| A project's own secrets | A resource of their own under the project, write-only like a connection's credential, mirrored into the application namespace by the operator | An application needs credentials the platform did not mint, and the two ways of giving it one were `kubectl create secret` and a variable's value in cleartext; the API cannot write into the application namespace, so it writes the source the reconciler mirrors |
| Introspection shapes | Kubernetes' own vocabulary — replicas, restarts, manifests | The exception that proves the rule above: these endpoints exist to explain the platform's machinery, and a reader comparing them against `kubectl` should not have to translate |
| Empty request surfaces | `edge.routed` beside the numbers, on every request answer | "Nothing reaches this environment through the edge" and "nothing was asked of it in this window" are both zeroes and different sentences; four empty charts would describe the platform rather than the application |
| The crash report | One endpoint that joins five sources, all-or-nothing | Troubleshooting should be reading rather than hunting, and a section that failed silently would be read as evidence that nothing happened |
| Operator screens | Their own `/platform/` prefix, never a parameter on a project-scoped endpoint | An operator-only surface separable by path is one row of the enforcement table rather than an audit of every handler |
| Authorization | One table every route is registered from, in `internal/api/policy.go` | A route cannot be added without a requirement, and the dashboard's copy of the rules is generated from it rather than written twice |
| Roles on the wire | The role itself on each project payload, not capability booleans | What a client may offer is derived from the same table the API enforces; a second vocabulary would be a second opinion, and they would drift |
| Signals | Evaluated when a screen asks, and answered with what could *not* be read | Findings are ephemeral until a background loop records them, and an empty problems list is the strongest claim the platform makes — it may only be made about inputs that were actually read |
| Pods and nodes | Read uncached, straight from the API server | Serving them from the manager's cache would mean an informer over every pod in the cluster, kept warm for a question only an open dashboard asks |
| The dashboard | Served by the same process, outside `/api/` | The SPA is public, stateless files plus `/config.json` (issuer, client id, audience — the same values every login redirect shows); everything with state stays behind the token check |
| OTLP ingest | The node collector's own unauthenticated in-cluster port, never on the Gateway | Spans come from workloads already inside the cluster; an OTLP endpoint on the public Gateway would be an unauthenticated write surface on the telemetry store |
| Saved queries | A `SavedQuery` object with no reconciler | The rule that a write waits for its reconciler is about objects that do nothing until something acts on them; a saved query has its whole effect by existing |
| Webhook receiver | Stays signature-authenticated, not OIDC | A provider proving a payload is genuine is a different question from a caller proving who they are |
| Telling a client it is out of date | A header on every response, never a route | The comparison is worth making on every request and worth no request of its own; a `GET /version` would be one more call before the real one, and a client that skipped it would learn nothing. The header rides on the answer that was already coming, including the refusal — and a client that ignores it loses nothing |
| The CLI | A client of this API in the same repository, with no surface of its own | Everything `kitchen` does is a route the dashboard uses too; it ships here so one tag versions it with the chart and both images, and so its tests can check the endpoints it names against the enforcement table |

## Open

- **Teams.** Access is per account, on the object it is about: a role for every
  member of a team is that many entries. Per-organisation roles would land with
  the identity provider's organizations plugin — and would widen the contract
  this API rests on, so they wait until somebody asks. Nothing about the token
  changes either way: it says who the caller is, and Kitchen says what they may
  do (see [Authorization](#authorization)).
- **Paging.** Collections answer in full. `{"items": …}` is an object rather
  than a bare array so a cursor can be added without breaking clients.
