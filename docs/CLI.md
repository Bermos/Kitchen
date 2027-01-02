# Kitchen — the `kitchen` CLI

The command line client for a Kitchen installation: link a working directory to
a project, deploy the current commit, follow what the platform does with it,
read the logs, change the environment variables, roll back.

It is a **client of the [REST API](API.md)** and nothing else. It holds no
kubeconfig, talks to no cluster, and knows nothing about the platform that the
API did not just tell it — everything it can do, the dashboard can do, because
both are clients of the same routes. It ships from this repository so that it
is versioned with the platform it drives, the way the chart and both images
already are.

```sh
kitchen link --project shop
kitchen deploy
kitchen logs --follow
kitchen rollback
```

## Built to be driven

The CLI is meant to be run by a person **and** by something that is not a
person, and the second is the harder requirement, so it comes first. Five
things follow from it, and they are the contract:

- **`kitchen schema` is the whole surface, as one JSON document.** Every
  command, every flag with its type and default, which API endpoints each one
  calls, what shape it answers with, the exit codes, the environment variables
  and the files it keeps. A caller that has never run `kitchen` can read that
  and drive all of it, without scraping `--help` and without guessing.
- **`--json` on every command**, with a shape that does not depend on whether a
  terminal was attached. stdout carries the answer and nothing else; progress
  and warnings go to stderr.
- **Nothing ever blocks on a prompt.** Every question has a flag that answers
  it, and `--no-input` — implied whenever stdin is not a terminal — turns a
  question into a failure that names that flag. The Bubble Tea views are only
  ever drawn when stdout is a terminal *and* `--json` is off, so they cannot
  appear in a pipe.
- **Exit codes are a contract**: one per kind of failure, published in the
  schema, never reused. A script can branch on `$?` without parsing anything.
- **Text the platform relayed is stripped of control sequences before a person
  is shown it.** A log line is whatever an application printed and a build's
  output is whatever a repository's Dockerfile printed, so `kitchen logs` on
  somebody's pull request is a terminal an untrusted party writes to — and
  `ESC [ 2 J` clears it, `ESC ] 0 ;` retitles it and `ESC [ 32 m` paints the
  rest of the tail whatever colour makes a failure look like a success. So
  the printers for a person drop every non-printable rune except newline and
  tab. `--json` is **not** touched: it is the platform's bytes, a caller that
  asked for JSON asked for exactly them, and `jq` acts on none of it. Nor is a
  `kitchen api` body written to a pipe, so redirecting the command to a file
  gives the same file whichever way it ran.
- **`kitchen api` reaches whatever has no command yet**, so a route added to the
  API is usable from the command line the day it lands.

```sh
kitchen schema | jq -r '.commands[] | "\(.path)\t\(.summary)"'
kitchen schema deploy | jq '.commands[0].flags'
kitchen schema | jq '.exitCodes'
```

The schema is **derived, not written**: the commands are walked, the flags are
read off the parser, and the output shapes are read off the Go structs the CLI
decodes into. A test walks the tree and fails if a command carries no
description, no examples or no output mode — and another checks every endpoint
a command claims to call against the API's own enforcement table
(`internal/api/policy.go`). The published surface cannot fall behind the real
one.

## Installing

**There is no binary release to download.** The chart and both images are
published under every tag; the CLI is not built or uploaded by any workflow —
it is a [fourth artifact job nobody has written yet](#open) — so `go install`,
which builds it from the tag you name, is the whole of it. That needs a Go
toolchain of at least the version in [`go.mod`](../go.mod), and nothing else:

```sh
go install github.com/Bermos/Kitchen/cmd/kitchen@latest    # the newest release
go install github.com/Bermos/Kitchen/cmd/kitchen@v0.15.0   # a particular one
```

That writes `kitchen` into `go env GOBIN`, or `$(go env GOPATH)/bin` when GOBIN
is unset — which has to be on your `PATH`:

```sh
export PATH="$PATH:$(go env GOPATH)/bin"
```

**Pin the tag to the installation you talk to.** `@latest` is the newest tag in
this repository, which is not necessarily the release your cluster is running:
one tag versions the chart, both images and this, so `kitchen version` and the
version in the dashboard's sidebar should read the same. The CLI is a REST
client and the API is versioned, so a mismatch is usually harmless — but a
command for a route your installation does not serve yet fails at the route,
which is a confusing way to learn it.

From a checkout, the Makefile builds the same binary:

```sh
make cli            # builds bin/kitchen
make cli-install    # installs it into GOBIN
```

Either way, `kitchen version` says what you got:

```sh
kitchen version                          # kitchen 0.15.0 (go1.26.6, linux/amd64)
kitchen version --json | jq -r .version  # 0.15.0
```

The Makefile stamps that number with the linker, from the same `LDFLAGS` the
images use; `go install` passes no linker flags, so the binary reports the
module version the toolchain recorded in it instead. A `go build ./cmd/kitchen`
in a working directory has neither, and says `dev`.

### Keeping the CLI in step

**The CLI says when it is older than the installation it is talking to.** One
tag versions the chart, both images and this binary, so the two numbers are
directly comparable, and being behind has a shape: routes, flags and output
fields the platform has grown that this release has never heard of. From a
terminal that looks like a command failing for no reason, which is a long way
to walk back from.

So it does not wait to be asked. Every API response carries the platform's own
release in `X-Kitchen-Version` ([API.md](API.md#the-platforms-release-on-every-response)),
the CLI reads it off whatever call the command was already making, and if this
binary is the older of the two it says so on stderr when the command is done:

```
! kitchen 0.15.0 is older than the installation it is talking to, which is on
  0.17.2. Commands may be missing routes, flags and fields this release has
  never seen — update with `go install github.com/Bermos/Kitchen/cmd/kitchen@v0.17.2`
  (or set KITCHEN_NO_VERSION_CHECK to stop being told).
```

Four things it does not do, and each is deliberate:

- **It costs no request.** The number arrives on the back of a call that was
  happening anyway. Nothing is polled, nothing is fetched at startup, and a
  command that talks to no platform compares nothing.
- **It is never the answer.** It goes to stderr — a `warning` event under
  `--json`, on the stream warnings already use — so stdout still carries the
  answer and nothing else. A script piping this into `jq` never sees it.
- **It never changes an exit status,** and it is said after a failed command as
  well as a successful one, because a failure is the likelier moment for it to
  be the explanation.
- **It stays quiet about anything it cannot answer:** a `dev` build, a platform
  from before the header existed, or a binary that is *ahead* of the
  installation — a real skew, but one nobody holding the CLI can fix.

`KITCHEN_NO_VERSION_CHECK=1` turns it off for somebody who has decided to stay
where they are.

## Signing in

**The CLI authenticates with an API key**, exchanged at the platform's identity
provider for the short-lived token the API actually sees — the flow
[API.md](API.md#getting-a-token) documents for CI, used here for a laptop as
well. Issue one from the Keys pane of a project's Settings screen in the
dashboard (`/projects/<name>/settings?section=keys`), or with `POST
/projects/{name}/keys`.

```sh
kitchen login --api https://kitchen.example.com --api-key-stdin < key
kitchen whoami
```

The key never reaches the operator: it is exchanged at the issuer, and only the
JWT travels to the API. So a leaked key is revoked in one place — delete it at
the issuer, and the operator has nothing to invalidate.

**There are three kinds of key, and they differ in whose access they carry.** A
*project key* is a machine account with a role on one project. A *platform
credential* ([below](#the-platform-commands-need-a-platform-credential)) holds
scopes on the platform and no role. A **personal key** — Account → Personal
keys in the dashboard, or `POST /me/keys` — is *you*, or a slice of you: either
every project role you hold and the operator role if you wear one, or a key
issued for named projects at most a named role inside them. All three are stored the same way and exchanged at the
same endpoint; `kitchen whoami` says which one is in hand and what it holds.

```sh
kitchen keys list            # the personal keys this account holds, and what each may do
kitchen keys revoke laptop   # a key may revoke itself
kitchen whoami               # which key is in hand, and what it was narrowed to
```

The listing's `MAY` column is each key's reach — `everything you can`, or
`developer on shop` — and `nothing — unrecognised` for a key this platform has
no record of, which authenticates and can do nothing. That last one is the
answer somebody is looking for when a pipeline starts failing against a token
the platform agrees belongs to an admin.

There is no `kitchen keys create`, and that is the rule rather than a gap:
issuing a personal key needs a token issued to the dashboard's own OAuth
client, so that no credential can mint its own successor — and a credential is
exactly what this CLI holds. Make one in a browser, choosing the projects and
the role it gets, paste it in here, and everything else works as it always did.
A personal key expires within ninety days; `kitchen keys list` says when.

A narrowed key is refused two things whoever holds it: `kitchen projects
create`, because a project's creator becomes its admin, and anything needing
the operator role, which a narrowed key never carries. Both refusals name the
key and what it reaches.

What a *project* key may do is a project role on a machine account, which is the
narrowest credential the platform can issue: a key made for `shop` can deploy
`shop`, cannot see that any other project exists, and cannot create one —
`kitchen projects create` is refused for a key, because a project's creator
becomes its admin and an admin issues keys. The preflight that command runs
first (`POST /connections/{name}/detect`) is refused for a key as well, along
with the repository listing beside it: both read through the *platform's* git
credential, and both exist to fill in a form a key may not submit. The
preflight is advice, so what a key sees is a warning about it and then the
refusal of the create itself. That is the right shape for a CLI, which is
exactly where a too-broad token ends up on a laptop.

In CI, skip `login` entirely — and name the installation, because a machine
that has never run `kitchen login` knows none and the committed link file is
not allowed to introduce one ([Linking a directory](#linking-a-directory)):

| Variable | What it is |
|---|---|
| `KITCHEN_API` | The installation to talk to. Set it explicitly in CI |
| `KITCHEN_API_KEY` | A key to exchange for a token, per command |
| `KITCHEN_TOKEN` | A token somebody already exchanged, used as it is |

The key is exchanged at the issuer this installation's `/config.json` names,
and that document needs no credential to serve — so an issuer on another site
is taken from it only after `kitchen login` has recorded one for this
installation, and the request carrying the key follows no redirect.

### Why there is no browser sign-in

A CLI signing a *person* in wants either the OAuth device authorization grant
or a loopback redirect with PKCE. Neither is available today, and both are
decisions for `auth/` rather than things the CLI can assume:

- **The device grant does not exist at the issuer.** Kitchen's identity provider
  is better-auth with `@better-auth/oauth-provider`, and that plugin implements
  no device authorization endpoint at all — there is nothing for the CLI to
  poll, and nothing to advertise in the discovery document.
- **A loopback redirect needs a client seeded for it.** The provider refuses a
  client whose redirect URIs are on more than one host, and a port is part of a
  host — so `http://127.0.0.1:<port>/callback` could only be registered for one
  fixed port, which may be in use. A public `kitchen-cli` client would have to
  be seeded the way `kitchen-ui` is (`auth/src/seed.ts`), with that decision
  made deliberately — and it would have to join the platform's client list on
  both sides, because a token naming a client the API does not know as the
  platform's is refused (AUTH.md, "The operator API").

So a key is the whole of it. If the issuer grows a device endpoint,
`kitchen login` gains a browser flow and the key path stays for CI.

**A personal key is the nearest thing to a browser sign-in, and it is
deliberately not one.** It carries what a person's token carries, so it closes
the gap the paragraph above leaves — automating something only an admin may do
no longer means copying the dashboard's access token out of the browser, which
is what people did. What it does not do is remove the browser: issuing one
needs a signed-in session, once, which is the same
[cluster-bootstrap-shaped exception](../CLAUDE.md) the platform credential
already lives in. See [AUTH.md, "Personal keys"](AUTH.md#personal-keys).

**A second credential does not change that answer, and it is worth saying
why.** A platform credential ([below](#the-platform-commands-need-a-platform-credential))
is what makes the platform commands runnable, and it is a *machine* credential
like a project key: an account of its own at the issuer, holding scopes an
operator chose, expiring on a date. It is not a person signing in, so it does
not want a browser and does not answer the question this section is about. What
it does change is who has to open one: the platform commands used to need a
browser every time, and now they need one once, to issue a credential that a
job then holds.

### The platform commands need a platform credential

Four command families call nothing but the platform's own surface, which the
API answers to the operator role — or to a **platform credential** holding the
right scope:

| Command | What it calls | Scope |
|---|---|---|
| `kitchen backup` (and `list`, `run`) | `POST /platform/backup`, `GET`/`POST /platform/backup/runs` | `backup.run` |
| `kitchen retention` | `GET /platform/retention` | `platform.read` |
| `kitchen access identities/reviews/show` | `GET /access/identities`, `GET /access/reviews`, `GET /access/reviews/{name}` | `compliance.read` |
| `kitchen audit-pack` | `GET /projects/{name}/audit-pack` | `compliance.read` |

These used to be **the dashboard's for now**
([#208](https://github.com/Bermos/Kitchen/issues/208)): a project API key holds
a role on one project, those routes needed the operator role, and no credential
`kitchen login` could store ran any of them. `kitchen api` was no way round it
either — it carries the same token, so the escape hatch that works for *routes*
does nothing for a *role*.

[#349](https://github.com/Bermos/Kitchen/issues/349) built the credential
instead of widening the role. A platform credential is a machine credential
holding **scopes** on the platform — named operations rather than a hat — and
`kitchen login` stores it exactly as it stores a project key:

```sh
# Platform → Credentials in the dashboard issues one. Then:
printf %s "$CREDENTIAL" | kitchen login --api https://kitchen.example.com --api-key-stdin
kitchen retention --json
```

`kitchen whoami` says which kind of credential is stored and what it holds:

```console
$ kitchen whoami
nightly@platform.kitchen.local
subject       user_01H8X…
platform role member
kind          credential
scopes        compliance.read, platform.read
```

The scopes are the *live* answer, so a credential that has expired reports
holding none — which is the question somebody runs `whoami` to ask when a job
starts getting 403s.

**A refusal names the scope.** The API's 403 says what was wanted and what the
credential holds, the way an operator-only refusal names the role:

```console
$ kitchen backup --file ./backup.tar.gz
Error: exporting the platform's state needs the operator role, or a platform
credential scoped backup.run; this credential holds platform.read
```

#### Issuing a platform credential is the dashboard's

`POST /platform/credentials` is operator-only and names **no scope**, on
purpose: a credential that could issue credentials could mint its own
successors, outlive its own expiry by issuing a fresh one, and grant itself
scopes nobody chose. So there is no `kitchen credentials issue`, and there will
not be one until somebody argues a person should be able to hold a CLI
credential that reaches it. Issue one at **Platform → Credentials**; an
operator holding a token by other means can reach the route through
`kitchen api`:

```sh
kitchen api POST /platform/credentials --data '{"name": "nightly", "scopes": ["platform.read"], "expiresInDays": 30}'
```

The mechanism that declares a command the dashboard's is still there
(`internal/cli/dashboard_only.go`), and the test that decides when one owes a
declaration reads the API's own table: a command all of whose routes are the
operator's *and* name no scope has to say so rather than shipping published and
silently unrunnable. Nothing declares it today.

**Everything else works with a project key**, including four that look like
they belong in the table above and do not. `kitchen drift`,
`kitchen decisions`, `kitchen criticality` and `kitchen exceptions` are
cross-project reads rather than platform ones: they answer for the projects the
caller can see, which for a key is the one project it holds a role on. An
operator gets the whole installation from the same call.

**The bootstrap loop is not gone, it is narrower.** A credential still comes
from a screen, so a fresh installation is still reached through a browser once
— which is the [cluster-bootstrap exception](../CLAUDE.md) the install, the DNS
and the bootstrap link already live in, rather than a new one. What has changed
is that the browser is needed once for the platform rather than once per
project, and that what it hands out is bounded and expires.

## Linking a directory

```sh
kitchen link --project shop
```

writes `.kitchen/project.json` at the root of the working copy:

```json
{"project": "shop", "api": "https://kitchen.example.com"}
```

It holds no credential — the project's name and which installation it is on —
so committing it is a reasonable thing to want: everybody working on the
repository deploys the same project. Every command finds it by walking up from
the current directory, so they work from a subdirectory too.

Which project a command is about is resolved in this order, and every failure
that cannot resolve one says all three:

1. `--project`
2. `KITCHEN_PROJECT`
3. the link file

Which installation, likewise: `--api`, `KITCHEN_API`, the link file, and then
the machine's current installation from `kitchen login`.

**The link file may choose an installation; it may never introduce one.** It is
committed, which is the point of it — and that makes it the one input to this
CLI that anybody who can push to the repository writes, a fork's pull request
included. A file free to name any host would be a file that decides where a
credential goes: the API key is handed to whatever issuer the named host's
`/config.json` claims, and `KITCHEN_TOKEN` travels to it as a bearer. So the
`api` in it is used only when `kitchen login` has already stored that
installation on this machine, and anything else is refused — exit `2`, naming
the host:

```
$ kitchen deploy
/home/anna/shop/.kitchen/project.json names an installation this machine has
not signed in to: https://kitchen.elsewhere.example

the link file is committed, so it may choose between installations
`kitchen login` has stored but not introduce one while KITCHEN_API_KEY is set —
a commit could otherwise send that credential to a host of its own choosing.
Say which installation this is with --api https://kitchen.elsewhere.example or
KITCHEN_API (CI should always set it), or run
`kitchen login --api https://kitchen.elsewhere.example` on a machine that
trusts it
```

With no credential in the environment there is nothing to lose by asking, so a
person at a terminal is asked — the question shows the host — and a run with no
terminal names the flag rather than waiting for an answer nobody can give.
Saying which installation this is with `--api` or `KITCHEN_API` overrides the
file outright and is never checked against it: a caller who names a platform
has named it.

**In CI, set `KITCHEN_API`.** A pipeline holding `KITCHEN_API_KEY` or
`KITCHEN_TOKEN` should say which platform it deploys to, rather than read it
out of the working copy it is building:

```sh
export KITCHEN_API=https://kitchen.example.com
export KITCHEN_API_KEY=…   # from the project's Settings, Keys
kitchen deploy
```

Run without `--project` on a terminal, `kitchen link` offers the projects this
account can see and lets you pick one. Without a terminal it names the flag and
lists the choices in the failure, rather than waiting for an answer nobody can
give.

## The commands

| Command | Does | Calls |
|---|---|---|
| `kitchen login` | Store a credential for an installation and check it works | `GET /config.json`, the issuer's `/token`, `GET /me` |
| `kitchen logout` | Forget a stored credential. Does not revoke it | — |
| `kitchen whoami` | Who the credential is, which kind it is, its platform role and — for a platform credential — the scopes it holds | `GET /me` |
| `kitchen keys list/revoke` | The personal keys this account holds, and taking one back. Issuing one is the dashboard's: a credential may not issue a credential | `GET /me/keys`, `DELETE /me/keys/{key}` |
| `kitchen link` | Associate this directory with a project | `GET /projects`, `GET /projects/{name}` |
| `kitchen projects create` | Create a project from this repository, checking its layout first | `GET /connections`, `POST /connections/{name}/detect`, `POST /projects` |
| `kitchen status` | The project: environments, phases, URLs, recent builds | three reads, joined |
| `kitchen deploy` | Build this commit and follow the deploy | `POST /projects/{name}/builds` and the follow |
| `kitchen cancel` | Stop a build that is still running | `POST /builds/{name}/cancel` |
| `kitchen logs` | An environment's or a build's logs, `--follow` to tail | `GET /environments/{name}/logs`, `GET /builds/{name}/logs` |
| `kitchen processes` | The workloads an environment runs besides its web process; (`runs`, `run`) one workload's run history and running it now — a scheduled job off its schedule, or a deploy task again; (`set`, `rm`) declaring one workload of the project and taking one off | `GET /environments/{name}/processes`, `GET`/`POST /environments/{name}/processes/{process}/runs`, `GET`/`PATCH /projects/{name}` |
| `kitchen env list/set/rm` | The project's environment variables; `list --values` reads each literal back, which is a `developer`'s read and never a secret's | `GET`/`PATCH /projects/{name}/env`, `GET /projects/{name}` |
| `kitchen secret list/set/rm` | The project's own secrets — credentials the platform did not mint | `GET /projects/{name}/secrets`, `PUT`/`DELETE /projects/{name}/secrets/{secret}` |
| `kitchen files list/set/rm` | The configuration files the project places into its workloads — what software the platform did not build is configured by | `GET /projects/{name}`, `PATCH /projects/{name}`, `PUT /projects/{name}/files/{file}` |
| `kitchen claims` | What is attached to the project and what each stage reads from it; (`share`, `unshare`) having a stage read production's resource or one of its own, (`delete-stage`) destroying one it had | `GET /claims`, `PUT`/`DELETE /claims/{name}/stages/{environment}` |
| `kitchen rollback` | Put an environment back on an earlier release, saying what that changes first | `GET /releases/{name}/config-diff`, `PATCH /environments/{name}` |
| `kitchen redeploy` | Deploy the commit an environment is already on again, with the project's settings as they stand | `POST /environments/{name}/redeploy` |
| `kitchen pause` | Pause a preview: its workloads stop and its release is no longer kept by retention | `GET /environments/{name}`, `POST /environments/{name}/pause` |
| `kitchen resume` | Bring a paused preview back — a scale-up, or a build of the pull request's head when its release was pruned | `POST /environments/{name}/resume` |
| `kitchen promote` | Ask for a release to land on an environment; the policy decides | `POST /projects/{name}/promotions` |
| `kitchen promotions` | What promotions were asked for and what became of them | `GET /projects/{name}/promotions`, `GET /promotions/{name}` |
| `kitchen projects` | The projects this account can see, with its role on each | `GET /projects` |
| `kitchen builds` | The project's builds, newest first, why the failed ones failed, why a running one is not moving and what a skipped one matched | `GET /projects/{name}/builds` |
| `kitchen attestations` | The signed evidence attached to one image a build produced (`--workload`) | `GET /builds/{name}/attestations` |
| `kitchen gates list/submit` | What ran over an artifact, and submitting a result from elsewhere | `GET /builds/{name}`, `POST /builds/{name}/gates` |
| `kitchen vex list/submit` | What has been asserted about an artifact's findings applying here, and asserting it | `GET /builds/{name}/vex`, `POST /builds/{name}/vex` |
| `kitchen decisions list/show/replay` | The stored policy decisions, and re-running one from its stored inputs | `GET /decisions`, `GET /decisions/{id}`, `POST /decisions/{id}/replay` |
| `kitchen drift` | What is deployed right now that no longer meets its environment's bar | `GET /compliance/drift` |
| `kitchen criticality` | What supports each designated function, and (`dependents`) what breaks without one third party | `GET /compliance/criticality`, `GET /compliance/dependents` |
| `kitchen topology` | What the projects are made of and depend on, and (`--traffic`) the calls observed along it | `GET /topology`, `GET /topology/traffic` |
| `kitchen access identities` † | Who holds what on the platform, and which grants look like they belong to nobody | `GET /access/identities` |
| `kitchen access reviews/show` † | The recertification cycles and what each one decided | `GET /access/reviews`, `GET /access/reviews/{name}` |
| `kitchen retention` † | How long the platform keeps each class, and how far back each one goes | `GET /platform/retention` |
| `kitchen audit-pack` † | Export one project's whole compliance answer for a window, signed, as files on disk | `GET /projects/{name}/audit-pack` |
| `kitchen releases` | The project's releases — what there is to roll back to | `GET /projects/{name}/releases` |
| `kitchen environments` | The project's environments and where they answer | `GET /projects/{name}/environments` |
| `kitchen environments create` | Declare one before anything deploys into it | `POST /projects/{name}/environments` |
| `kitchen api` | Any endpoint of the API, authenticated | anything |
| `kitchen schema` | The whole CLI as JSON | — |
| `kitchen version` | Which release of the CLI this is | — |
| `kitchen backup` † | Take a backup of the platform and write it to a file | `POST /platform/backup` |
| `kitchen backup list` † | What the platform's backup destination holds right now | `GET /platform/backup/runs` |
| `kitchen backup run` † | Take one to the destination now, rather than to this machine | `POST /platform/backup/runs` |

† Needs a platform credential holding the right scope, or an operator — see
[The platform commands need a platform credential](#the-platform-commands-need-a-platform-credential).

### Creating a project

```sh
kitchen projects create
```

is the whole of it in a checkout: the repository comes from `origin`, the name
from the repository, and the two connections from the platform when it offers
only one that can do each job. It ends by writing the same
`.kitchen/project.json` `kitchen link` writes, so the directory is linked to the
project it just made. It replaces an existing link on the same terms `kitchen
link` does: a directory already deploying another project is asked about first
(`--yes` answers that question too, and with no terminal it is a failure naming
the flag rather than a silent rewrite), the answer's `replaced` says which
project was taken over, and `--link=false` writes no link at all.

Before the project is written, the repository is read through the same
preflight the dashboard's new-project screen runs — `POST
/connections/{name}/detect` — and what it found is printed and carried in the
answer:

```json
{"project": {"name": "shop", "repo": "acme/shop", "productionBranch": "main", "role": "admin"},
 "detection": {"detected": true, "framework": "next", "strategy": "buildpacks", "port": 3000},
 "path": "/home/anna/shop/.kitchen/project.json"}
```

A preflight that cannot run is a warning and not a refusal — it is advice
about the repository, and the platform being unable to give any is no reason to
withhold a project. A repository the connection does not list is one such case:
the preflight answers `403` there, because reading a repository's contents
through the platform's credential is bounded by what the connection offers, and
the create carries on to `POST /projects`, which names its own repository.

That is the point of the command rather than a `kitchen api POST /projects`.
**Creating a project starts a build of its production branch immediately**, so
`--root-directory`, `--dockerfile` and `--dockerfile-target` are sent with the
project rather than patched onto it: a monorepo whose application is in
`apps/shop` would otherwise fail one build before anybody realised what to
correct — and a multi-stage Dockerfile whose last stage is not the runtime would
not fail at all, it would ship the wrong image and report success.

A repository the platform recognised nothing in — and that has no Dockerfile
either — is a question rather than a refusal, since the detector reads one
commit and the person is looking at the whole repository. A repository it could
not read at all comes back as `"unreadable": true` and is the same question in
different words: it is not there, or the connection's credential cannot see it,
and the sentence the preflight gives names which connection was asked rather
than describing a directory nothing ever got as far as. Like every other
question here it has a flag that answers it, so `--yes` creates the project and
nothing ever waits:

```sh
kitchen projects create shop --repo acme/mono --root-directory apps/shop \
  --connection github --registry kitchen --yes --json
```

The preflight also settles which branch production deploys from: with no
`--production-branch`, the repository is read at its own default branch and the
project is created on that one — which is why the command works the same on a
repository whose trunk is called `master` or `trunk` as on one called `main`.

#### What the institution declares

`--data-class`, `--criticality`, `--rto` and `--rpo` are sent with the project
too, and for a different reason from the build flags above: those are here so
the first build works, and these are here so that a project is never classified
by nobody having been asked.

```sh
kitchen projects create shop --connection github --registry kitchen \
  --data-class confidential --criticality important --rto 4h --rpo 30m --yes --json
```

Kitchen decides none of them, defaults none of them and refuses nothing on
them. What they change is what an attached resource may hold, what a promotion
into a lower-rated environment is allowed to do, what the criticality map has
to say about the function, and how loudly its production environments alert.

**A flag nobody typed sends nothing, and `--data-class=""` sends an answer.**
The API reads three states here — an absent field is the caller saying nothing,
an empty string is *unclassified* or *undesignated*, and a word is the
designation — so declining to classify is recordable as a decision somebody
made. That is the whole difference the dashboard's create screen is built on:
it will not create a project until both classifications have been answered, and
"unclassified" is one of the answers it offers. The command does not refuse a
create that declares nothing, because nothing here blocks and a pipeline
creating a preview project has no board to ask; what it does is make the
declaration one flag away.

`--dockerfile-target` is which stage of a multi-stage Dockerfile to ship;
leaving it off ships the file's last stage. The preflight answers the stages the
file declares, so naming one it has none of is the third question the command
asks — `--yes` answers that one too, because the person may be naming a stage
the change they are about to push adds.

`--internal` creates a project nothing outside the cluster reaches: no
environment of it is published — no hostname, no certificate and no preview
gate, previews included — and each one is reachable inside the cluster at its
own Service. It is a flag on the create rather than a change made afterwards
because a project that exists to be called by other applications should never
have been on the internet at all, not even for the minute in between. It can
be changed later with `kitchen api PATCH /projects/{name} -d
'{"exposure":"public"}'`, which is where every other project setting is
changed too.

The preflight is advice, so a platform that cannot reach the provider to give
any is reported on stderr and the project is still created. The flags are
`--repo`, `--connection`, `--registry`, `--production-branch`, `--previews`,
`--internal`, `--root-directory`, `--dockerfile`, `--dockerfile-target`,
`--link` (on by default) and `--yes`; leaving `--previews` off leaves the
platform's default alone rather than turning previews off.

There is no repository picker. The command takes `owner/name` from the checkout
or from `--repo`, which is why `GET /connections/{name}/repositories` has no
command of its own.

### Deploying

```sh
kitchen deploy
```

builds the commit the working copy is on. The platform's build clones from the
git provider, so the commit has to have been pushed; a dirty tree and an
unpushed commit are both warnings on stderr rather than refusals, because the
platform's answer is the authoritative one.

`--sha` and `--branch` say it explicitly, which is how this runs somewhere that
is not a checkout at all — a CI job with only the metadata, or an agent working
from a description of the change. `--rebuild` builds whatever the project built
last, for a rerun after a flake or a changed secret.

Following is a renderer for something the API already does: build logs stream
over Server-Sent Events, phases are a poll of the build, and the release and the
environment are two more objects that appear when they appear. On a terminal it
is drawn under a spinner with the build's output scrolling above it; in a pipe
it is NDJSON:

```sh
kitchen deploy --json --timeout 30m
{"type":"build","build":{"name":"shop-bld-abc123def456-xk2p9","phase":"Queued",…}}
{"type":"log","line":{"timestamp":"…","message":"#4 [1/6] FROM docker.io/library/node…"}}
{"type":"build","build":{"…":"…","phase":"Succeeded"}}
{"type":"release","release":{"name":"shop-rel-42",…}}
{"type":"environment","environment":{"name":"shop-production","phase":"Live",…}}
{"type":"result","ok":true,"url":"https://shop.example.com","build":{…},"environment":{…}}
```

**The exit status is the deploy's**: `0` when it worked, `9` when the build
failed or was cancelled, and `12` when the build succeeded and the environment
settled `Degraded` — the release was refused, and what was serving before it
still is. A failed deploy task is the case that makes the difference: the
platform is working exactly as designed when it stops the deploy where it
stands, and a pipeline that read `0` there was being told a half-applied
migration had shipped.

```sh
kitchen deploy --json
{"type":"environment","environment":{"name":"shop-production","phase":"Degraded",…}}
{"type":"result","ok":false,"build":{…},"environment":{…}}
{"error":{"code":"deployFailed","message":"shop-production ended degraded: migrate failed before this release could take traffic … Run shop-production-migrate-1: exit status 1","hint":"…"}}
```

The reason is the environment's own condition, so it names the task, its run and
what the run said; on a terminal it is the same sentence on stderr. `ok` on the
result event is the whole deploy's verdict — the same fact the exit status
carries — rather than the build's alone.

**`Degraded` on its own is not the verdict.** An environment carries the phase
its last reconcile left on it, so a retry of a failed deploy reads `Degraded`
for the moment between the release being promoted onto it and the platform
looking at the new one; and a `Degraded` whose conditions say a deploy task is
still running has not finished. Both are waited on. It is a settled `Degraded` —
one that holds, with nothing on the environment saying work is in flight — that
exits `12`.

A deploy task whose pod the kubelet **refused** is finished, not in flight: its
reason is `TaskRefused` rather than `TaskRunning`, so a followed deploy stops
on it instead of waiting out `--environment-timeout`, and the failure it
reports is the kubelet's own sentence — which names the field and the image
that could not be started (#391).

Everything else about the environment stays a fact in the result rather than in
the status. A build of a branch nothing promotes produces a release no
environment picks up, and an environment that has not gone live inside
`--environment-timeout` has not gone live yet; both exit `0`, and the result
carries the environment's phase and URL either way.

### Environment variables

Three things about the API shape this command, and all three are deliberate
(see [the API reference](api/projects.md#changing-a-projects-environment-variables)):

- **A literal is readable; what a variable points at is not.** `kitchen env
  list` prints names and whether each has a value; `--values` reads the
  literals back, from a route that wants `developer` where the plain list wants
  `viewer`. A variable reading a secret or a resource claim answers with the
  reference it names, and nothing resolves it — so there is still no way here
  to read a secret.
- **Asking for the values is a separate act**, which is why it is a flag and
  not the default. The platform records the read where the installation keeps
  an audit log, and a value on a terminal is a value in scrollback and in a CI
  job's log. There is no `env pull` either: a
  copy of a project's whole configuration on disk is not what asking after one
  variable is.
- **The write replaces the whole list**, and a variable whose `value` the
  request leaves out keeps the one it already has. That is what makes a
  one-variable change possible without reading any values: the CLI sends every
  variable back by name and a value only for the ones it is changing. Reading
  the values does not change that — `env set` still asks the plain list, and a
  value somebody looked at is not one the CLI sends back.

```sh
kitchen env list                       # names, and whether each has a value
kitchen env list --values              # and what each literal is
kitchen env set LOG_LEVEL=debug DATABASE_POOL=10
kitchen env set API_URL=https://api.example.com --preview API_URL=https://api.invalid
kitchen env set --from-secret API_KEY=kitchen-project-secrets:shop-api-key
kitchen env set --from-claim DATABASE_URL=shop-db:url
kitchen env set --from-file .env
kitchen env set --environment shop-staging --from-claim DATABASE_URL=shop-staging-db:url
kitchen env rm LOG_LEVEL --yes
kitchen env rm DATABASE_URL --environment shop-staging --yes
```

`--environment` is [what one environment reads
instead](api/projects.md#a-different-value-in-one-environment). Setting it
leaves the variable itself and every other environment alone, and removing it
puts that environment back on what the others read.

`--from-secret` names a Secret of the project's — its own secrets above, a
claim's binding, or one an operator put in its namespace. The platform's own
credentials in that namespace (`kitchen-registry-…`, `kitchen-git-…`) are
refused by the API, and the CLI prints the refusal:
[the boundary](api/projects.md#what-a-fromsecret-may-name).

Variables land in the next release's snapshot: what is already running keeps the
configuration it was released with until the next deploy.

### The project's own secrets

A credential the platform did not mint — a database the project runs itself, an
API key, an SMTP password — goes in a secret rather than in a variable's value.
The variable then holds a reference, so the credential is never part of the
project's configuration (see
[the API reference](api/secrets.md)).

```sh
kitchen secret list
kitchen secret set SMTP_PASSWORD                        # prompts, without echoing
kitchen secret set SMTP_PASSWORD --value-file ./smtp    # or from a file
pass show smtp | kitchen secret set SMTP_PASSWORD --value-stdin
kitchen secret rm SMTP_PASSWORD --yes
```

`set` both sets a new secret and rotates an existing one: it is the same write,
and the only way to find out which it would be first is to read a value, which
nothing can. The value comes from `--value-file`, `--value-stdin`, `--value`, or
a prompt that does not echo — and with no terminal to prompt at, the failure
names those flags rather than waiting.

Nothing here reads a value back, so `kitchen secret list` prints the whole list
and reveals nothing. What it does print beside each name is the reference, so
the line that follows never has to be typed from memory:

```sh
kitchen env set --from-secret SMTP_PASSWORD=kitchen-project-secrets:SMTP_PASSWORD
```

Unlike a variable, a rotated secret reaches what is already running: the
platform restarts whatever reads it.

### What each stage reads

A stage gets a database, cache, bucket or volume of its own unless the claim
says it shares production's.

```sh
kitchen claims
kitchen claims unshare shop-db --environment shop-staging --yes
kitchen claims share   shop-db --environment shop-staging --yes
kitchen claims delete-stage shop-db --environment shop-staging --yes
```

```
NAME     TYPE      PHASE  STAGES
shop-db  postgres  Bound  shop-staging: production's until its own is ready
```

`unshare` gives the stage an empty resource and restarts it there once it is
ready. `share` puts it back on production's and keeps the one it had;
`delete-stage` destroys that one, with its data, and is refused while the stage
reads it. All three ask first. What a claim *is* — its type, its provider, its
size — is still `kitchen api`'s to create:
[What a stage gets](api/claims.md#what-a-stage-gets).

### Configuration files

Software written for this platform is configured by variables. Software
somebody else wrote is often configured by a file at a fixed path — Home
Assistant's `configuration.yaml`, Gitea's `app.ini` — and that is what these
place (see [the API reference](api/files.md)).

```sh
kitchen files list
kitchen files set configuration --path /config/configuration.yaml \
  --content-file ./configuration.yaml
kitchen files set configuration --content-file ./configuration.yaml   # just the content
kitchen files set configuration --workloads web,worker                # just who reads it
kitchen files set app-ini --path /data/conf/app.ini --secret \
  --content-file ./app.ini
kitchen files set configuration --no-path \
  --content-file ./configuration.yaml            # seeded into a volume, mounted nowhere
kitchen files rm configuration --yes
```

`set` both adds a file and changes one, because it is the same write, and any
part left out keeps what it had. The content comes from `--content-file`,
`--content-stdin` or `--content`, and is stored **exactly as written** — the
trailing newline included, unlike a secret's value, because a file has one and
a credential does not. Nothing is substituted into it from the environment;
[the API page](api/files.md#why-they-are-not-templated-from-the-environment)
says why that is a decision.

`--workloads` names the workloads that read it — `web` for the web process, and
a workload's own name for anything the project runs. Left out, everything gets
it.

`--no-path` places the file in no container at all. That is the file a workload
[seeds into a volume](api/projects.md#a-volume-the-process-cannot-start-on):
mounted, a config file is read-only, so one mounted where the seed writes would
shadow the copy the application then owns — which for Home Assistant's
`configuration.yaml` is the difference between an application that can be
configured and one that cannot.

`--secret` says the content is a credential. It then travels on a route of its
own and nothing answers it again: `kitchen files list` prints the whole list
and, for a secret file, a digest and a byte count rather than the file. A file
the platform holds no content for is printed as `secret, not set`, which is
worth seeing — the workloads that read it will not start until it has some.

A plain file lands in the next release, like a variable. A secret file's
content reaches what is already running: the platform restarts whatever reads
it.

### Logs

```sh
kitchen logs                                  # the production environment's last 200 lines
kitchen logs --follow                         # and everything after them
kitchen logs --since 1h --search error --json
kitchen logs --build shop-bld-abc123def456-xk2p9
kitchen logs --environment shop-pr-42 --follow --timeout 10m
kitchen logs --process worker --since 15m       # one of the project's workers
kitchen logs --run shop-production-nightly-report-29387520
```

`--since` and `--until` take an RFC 3339 timestamp or a duration (`15m`, `2h`)
read as "that long ago". A bounded page and a followed tail answer the same
shape — one line per log line — so `--follow` changes how long the command runs
and nothing else.

`--process` narrows to one of the project's workers or scheduled jobs, and
`--run` to one firing of a schedule. A run's output outlives the run itself:
the platform keeps a handful of finished Jobs and collects the rest, but the
lines stay for the whole container-log retention, so last month's failed report
is still readable by name.

A build of a commit that produces several images is several Jobs, and their
output is one tail: each line names the workload that wrote it, and `--json`
carries the Job it came from as `run` — which `--run` also narrows to, when
one workload's build is the only one worth reading.

### Workloads

A project deploys a web process, and it may also declare other workloads:
**workers**, which run continuously and are never addressed; **services**,
which run continuously and are reachable from the rest of the unit and from
nowhere outside the cluster; **scheduled jobs**, which run on a cron expression
in UTC; and **tasks**, which run once per deploy and have to finish before any
of that release takes traffic.

```sh
kitchen processes                             # what production runs besides the web process
kitchen processes --environment shop-pr-42    # a preview's, including what it will not run
kitchen processes runs nightly-report         # that job's recent runs, newest first
kitchen processes run nightly-report          # run it now, off the schedule
kitchen processes runs migrate                # what the migration did on the last few deploys
kitchen processes run migrate                 # try it again, which resumes the deploy
```

What is listed is the *release's* workload list, so an environment that has
been rolled back lists the workloads that release declared — and, for one built
from its own directory, the image that release built. A preview lists the
project's whole list, with the ones it does not run marked suspended: a worker
and a scheduled job run in previews only if they were opted in, because a
preview that emails customers nightly is a bad afternoon, and a service runs
unless it was opted out, because a preview missing one of its own services is a
broken preview.

A task's row says what it is doing to the deploy rather than how a workload is
— `--json` carries it as `deploy`: `pending`, `running`, `complete` or
`failed`. `failed` is a release that never landed, and what was serving before
it still is; the run's own message is on the row. Running it again is how a
deploy stopped by a failed migration is picked back up once the cause is gone,
and the platform carries on by itself if it succeeds.

**A failed run says why in one word before it says it in a sentence.**
`kitchen processes runs` has a `REASON` column and `--json` carries it as
`reason`: `Error` with the `exitCode` beside it for a program that ran and
exited, `OOMKilled`, `StartError` for a command the image cannot run,
`ImagePullBackOff`, `CreateContainerConfigError`, `DeadlineExceeded` for one
that hit its timeout. Every task and scheduled job runs with a backoff limit of
zero, so the job's own summary of a failure is the same sentence whatever
caused it — which is why the reason is read off the run's pod instead (#442).

A run carrying `"refused": true` **never started**, so it has no output at all
and `kitchen logs --run` correctly answers with nothing. The row says so in
those words; the reason and its sentence are the whole account there is, and
they name the command, the image or the setting that has to change:

```sh
kitchen processes runs migrate --json | jq '.items[] | select(.refused) | {name, reason, message}'
```

A service's address is on its row and in `--json` as `address`, which is what
somebody wiring two workloads together is after — it is the same value the
environment's other workloads read as `KITCHEN_SERVICE_<NAME>`, with `_HOST`
and `_PORT` beside it:

```sh
kitchen processes --json | jq '.items[] | select(.address) | {name, address}'
```

Declaring the list takes two forms, and which to reach for is a question about
how many workloads are being written at once.

**One at a time**, `kitchen processes set` names the workload and changes it:
the project is read, that entry is added or edited, and the whole list goes
back with every other workload exactly as it came.

```sh
kitchen processes set worker --type worker --command node --command worker.js --replicas 2
kitchen processes set api --type service --port 8080 --build-root services/api
kitchen processes set nightly --type cron --schedule "0 3 * * *" --timeout 30m
kitchen processes set worker --replicas 0          # declared and parked
kitchen processes rm nightly --yes
```

`--command` and `--arg` are exec form — one word per occurrence, never a shell
line, so an argument with a space in it is one `--arg`. `--previews` takes
`yes`, `no` or `default`, which is how a declaration is taken back off.

A workload's **security posture** has no flag here, and is written with
`kitchen api` — the entry below says why. What `processes set` does is send
every other workload's posture back exactly as it came, so changing one
workload's replica count cannot lose another's declaration. `kitchen processes
--json` reads what each workload actually runs under:

```sh
kitchen processes --json | jq '.items[] | {name, runsUnder: .effectiveSecurity.declared, own: .effectiveSecurity.overrides}'
```

**One field it reads and never writes** is `init`, what a workload prepares
inside the volumes it mounts before it starts
([#348](https://github.com/Bermos/Kitchen/issues/348)). It is a nested list of
typed steps, so it takes the answer `security` already took: `kitchen api`
writes the whole of it, and `kitchen processes list --json` shows it. What
`processes set` does do is carry it back untouched — a command that dropped it
would silently un-declare a workload's volume preparation every time somebody
changed its replica count.

**All of them at once**, the JSON body is still the honest form: a list of
records with commands, schedules, ports, builds and resources in it has no
flag-shaped spelling worth having, and `kitchen api` sends one.

```sh
kitchen api PATCH /projects/shop --data '{"processes":[
  {"name":"migrate","type":"task","command":["npm","run","migrate"],"timeout":"10m"},
  {"name":"worker","type":"worker","command":["node","worker.js"],"replicas":2},
  {"name":"api","type":"service","port":8080,"build":{"rootDirectory":"services/api"}},
  {"name":"nightly-report","type":"cron","schedule":"0 3 * * *","command":["node","report.js"]}
]}'
```

Both write the same route and both replace the whole list. On a project **with
a repository** `kitchen.json` still wins: it is read at every build and its
`processes` replace the project's, so a change made from here holds until the
next build — [the settings the repository keeps](#the-settings-the-repository-keeps)
is the whole of that rule. On a project **with no repository** there is no file,
and these are the only route there is.

A `task` is where a schema migration goes: it runs once per deploy however many
copies of the other workloads there are, several of them run in the order they
are declared, and a run that fails stops the deploy where it stands. `timeout`
is how long the deploy waits for it. Reversing a schema change is deliberately
out of scope — forward-only, idempotent work is the contract, and a rollback
runs the task the release it goes back to declared.

A workload with a `build` is built from its own directory of the repository, so
one commit produces several images that ship as one release and roll back
together — which is what makes a monorepo one project rather than four. Without
one it runs the project's image with another command. `kitchen builds` and
`kitchen api GET /builds/<name>` list what a commit produced under `workloads`.

A workload with an `image` runs one this platform did not build, which is the
third answer to the question `build` asks and excludes it:

```sh
kitchen api PATCH /projects/shop --data '{"processes":[
  {"name":"cache","type":"service","port":6379,
   "image":{"repository":"docker.io/library/redis","tag":"7.4"}}
]}'
```

`image.connection` names the Connection it is *pulled* with and is left out for
a public image — it is never the connection the project pushes its own builds
to. A unit may mix the two freely, and they ship in one release that records
the digest each workload resolved to, so `kitchen rollback` restores the
vendored digests exactly as it restores the built ones.

A **project** whose web process is such an image is created the same way, with
`image` where a repository project sends `repo`:

```sh
kitchen api POST /projects --data '{"name":"home-assistant",
  "image":{"repository":"ghcr.io/home-assistant/home-assistant","tag":"2026.9.1"}}'
```

It needs no registry, no git connection and no production branch, and asking it
for previews is refused in words: there are no pull requests to open against a
project with no repository. `kitchen projects create` does not carry this —
see the decisions table.

Such a project moves on its own: the platform asks its registry on an interval
whether the tag it follows still names the digest it acquired, and takes a new
one where it does not. To ask now, or to take one exactly:

```sh
kitchen api POST /projects/home-assistant/acquisitions
kitchen api POST /projects/home-assistant/acquisitions --data '{"digest":"sha256:1f0c…"}'
```

Both answer `202` with the Build that carries it, whose `acquisition` says
what was followed, what arrived and what it replaced — so `kitchen builds`
lists a vendored update the way it lists a commit. Rolling one back is
`kitchen rollback`, unchanged.

A tag that never moves — `2026.9.1` rather than `stable` — is upgraded by
changing the version, which is a project setting and so goes through
`kitchen api` like the rest of them. It acquires the new version in the same
request, and rolling it back is `kitchen rollback` again:

```sh
kitchen api PATCH /projects/home-assistant --data '{"image":{"tag":"2026.11.3"}}'
```

`build.dockerfileTarget` on such a workload is which stage of its Dockerfile to
ship — the per-workload counterpart of `--dockerfile-target` on `kitchen
projects create`, and it goes through `kitchen api` for the same reason the
rest of the record does. A workload that names none is built to the project's
stage rather than to the file's last one, and each row under `workloads` says
which stage that image was built to.

It replaces the whole list, and — like the environment variables and the port —
it reaches an environment through the next release. What is running keeps its
own workloads until something builds.

A worker's `health` goes on the same record. It has to name the port it is
checked on, because a worker publishes none of its own:

```sh
kitchen api PATCH /projects/shop --data '{"processes":[
  {"name":"worker","type":"worker","command":["node","worker.js"],
   "health":{"path":"/healthz","port":9000}}
]}'
```

So does `singleton`, which is the declaration a poller moved out of the web
process needs: two of this workload must never run at once, so a deploy stops
the old copy before starting the new one instead of overlapping the two. It
refuses more than one replica rather than clamping the count, and a scheduled
job is refused it — whether two of *its* runs may overlap is
`concurrencyPolicy`. `kitchen processes` prints it on the workload's row.

```sh
kitchen api PATCH /projects/shop --data '{"processes":[
  {"name":"poller","type":"worker","command":["node","poll.js"],"singleton":true}
]}'
```

### The rest of a project's settings

The same reasoning covers everything else `PATCH /projects/{name}` takes, and
it is a decision rather than a gap: the port, the replica count, the compute
request, the classification and the four runtime declarations below are all
one JSON body written occasionally by an admin, and a flag-shaped spelling of
them would be a second surface to keep in step with the first.

```sh
kitchen api PATCH /projects/shop --data '{
  "health": {"path": "/healthz"},
  "command": ["./server"], "args": ["--config=prod.toml"],
  "previewArgs": ["--config=fake.toml"],
  "singleton": true,
  "notRequestDriven": true,
  "init": [{"volume": "config",
            "directories": [{"path": "custom_components"}],
            "seed": [{"file": "configuration", "path": "configuration.yaml"}]}]}'
```

`health` is what the platform asks before it sends anyone to a new replica;
`command`, `args` and `previewArgs` are how the image is started, with the
preview override the sibling of an environment variable's preview value;
`singleton` says two of the *web* process must never run at once, and refuses
more than one replica rather than clamping it — a worker says the same thing on
its own entry, above; `notRequestDriven` says the workload does work nobody
asked for, so none of its environments idle down to no pods; `init` is what the
web process prepares inside the volumes it mounts before it starts, which for
software that cannot start on an empty filesystem is the difference between a
deploy and a workload that never becomes ready.
[Projects](api/projects.md#changing-a-projects-settings) is the whole of what
the body takes.

### Offering a service, and binding to one

What one project offers another (#493) is a list on the project and a claim on
the consumer, and both go through `kitchen api` — no command carries either,
which is a decision and not an omission: the commands for this are
`kitchen services`, `kitchen bind` and `kitchen topology`, and they are
designed together with the catalogue and the observed graph
([#501](https://github.com/Bermos/Kitchen/issues/501)) rather than one at a
time. The same holds for asking to bind and answering a request — `kitchen
bind` is the front of that whole exchange, not of the claim alone.

```sh
# The provider: what this project answers to, and who may bind
kitchen api PATCH /projects/pricing --data '{"offers":[
  {"name":"pricing-api","process":"api","protocol":"http","visibility":"open"}]}'

# The catalogue: what the platform offers, and from which environment
kitchen api GET /offerings --json | jq '.items[] | select(.visibility=="open")'

# The consumer: a binding, by name
kitchen api POST /claims --data '{"name":"prices","project":"checkout","type":"service",
  "service":{"project":"pricing","offering":"pricing-api"}}'
```

An offering whose `visibility` is `request` — the default — admits nobody
until the providing project says so, and the claim above *is* the request: it
is written, it provisions nothing, and it waits in phase `PendingApproval`.
The three routes that carry the exchange are `kitchen api`'s too, for the same
reason and with the same decision recorded against them:

```sh
# The provider: what has been asked of this project's offerings
kitchen api GET /projects/pricing/requests?state=requested

# Admitting one consumer, or withdrawing one — the providing project's admins'
kitchen api PATCH /projects/pricing/requests/prices --data '{"decision":"approved"}'
kitchen api PATCH /projects/pricing/requests/prices \
  --data '{"decision":"denied","reason":"this offering is being retired"}'

# The consumer: asking again after a refusal, on the same claim
kitchen api POST /claims/prices/request
```

The application then reads `KITCHEN_SERVICE_PRICES`, with `_HOST` and `_PORT`
beside it — the same three variables a sibling workload's address arrives in.
`kitchen env list` does not show them: they are the platform's, like `PORT`
and `KITCHEN_URL`, and are not part of the project's variable list.
[Claims](api/claims.md) is the whole of what a `service` claim is.

### The settings the repository keeps

A project can carry its build and runtime settings in a `kitchen.json` beside
its code, read at every commit the platform builds. `kitchen config` is the
half of that which lives in a terminal:

```sh
kitchen config check                          # the file in this directory
kitchen config check apps/web/kitchen.json    # one in a monorepo
kitchen config schema                         # the URL for the file's own $schema
```

`check` refuses the file the way a build would and lists what it declares, in
the dotted form the API and the dashboard name settings in:

```console
$ kitchen config check
kitchen.json is valid, and takes over 4 settings from the project:
  build.strategy
  env.NODE_ENV
  processes
  runtime.port
```

```console
$ kitchen config check --json
{"path":"kitchen.json","declares":["build.strategy","env.NODE_ENV","processes","runtime.port"]}
```

**It is the one command here that reaches nothing at all** — no platform, no
credential, no network — which is what makes it usable in a pre-commit hook or
a pull request's own checks. It runs the operator's parser, compiled into the
same release, so a file it accepts is a file the build accepts and a file it
refuses would have failed a build several minutes in. It exits `0` for a valid
file, `1` for an invalid one, and `5` when there is no file at all: a project
configured entirely in the dashboard is the ordinary case, and a hook running
this over every repository should be able to tell "nothing to check" from
"what is here is wrong".

What it cannot tell you is whether the file conflicts with the project it will
be built for — a variable the project takes from a provisioned database cannot
be given a literal value in the file, and that is settled against the project,
not against the file. The build says so; this does not.

[docs/CONFIG.md](CONFIG.md) is what the file may and may not say.

**A project with no repository has no file**, so none of this applies to it and
nothing about it is unsayable: everything `kitchen.json` can declare has a
route, and the three that carry it are `kitchen processes set` for the
workloads, `kitchen env set` for the variables, and
`kitchen api PATCH /projects/{name}` for the runtime —
[a project with no repository declares all of this here](api/processes.md#a-project-with-no-repository-declares-all-of-this-here)
maps the file field by field onto them.

### The preview ceiling

A project may have only so many preview environments live at once, because a
pull request is a running environment and a project with claims materializes a
backing service per claim per preview. The number is the platform's
(`previewsMaxPerProject`), and a project may set its own; a pull request past
it gets a commit status and a comment naming the setting instead of an
environment, and its preview on its next push once a slot is free.

**Neither number has a command, and that is a decision rather than a gap.**
The platform's is the operator's and is on the platform settings screen, where
the build ceiling it resembles already is — and `PATCH /settings` names no
scope, so no platform credential reaches it either (see
[The platform commands need a platform credential](#the-platform-commands-need-a-platform-credential)).
A project's own is a rare, deliberate write of the same kind as its
criticality. Both go through `kitchen api`:

```sh
kitchen api GET /projects/shop                       # previewsMax, and previewCapacity
kitchen api PATCH /projects/shop --data '{"previewsMax":3}'
kitchen api PATCH /projects/shop --data '{"previewsMax":-1}'   # back to the platform's
kitchen api PATCH /settings --data '{"previewsMaxPerProject":5}'
```

`previewCapacity` on the project is what the platform last measured: `live`,
`max`, and the pull requests `refused` a preview while the project sat at the
ceiling, oldest first. Nothing is queued — each gets its preview on its next
push.

### Pull requests from forks

A pull request whose head lives in a fork gets nothing by default: no build, no
preview, no credential of the project's. It is `previews.forks` on the project,
one of `none` (the default), `build` or `full`, bounded by the platform's
`previewsForksMax`. See
[Pull requests from forks](api/projects.md#pull-requests-from-forks) for what
each one means.

**It has no command, and that is the same decision the preview ceiling's is.**
It is a rare, deliberate write about who may run code with this project's
secrets, made once when a repository starts taking outside contributions — not
a thing anybody does from a terminal in the course of a day, which is what a
command is for. `kitchen api` carries it, and the platform's ceiling is the
operator's and is on the platform settings screen:

```sh
kitchen api GET /projects/shop                        # previewsForks
kitchen api PATCH /projects/shop --data '{"previewsForks":"build"}'
kitchen api PATCH /settings --data '{"previewsForksMax":"build"}'
```

### Declaring an environment

An environment is otherwise created by the first build for it, which means the
bar its owners set could only ever be raised *after* a release had already
landed there. Declaring one first is the other order.

```sh
kitchen environments                       # what there is
kitchen environments create shop-staging   # one more, with nothing in it yet
```

The name becomes the address the environment answers at, so it is a DNS label
and unique across the platform; a name the platform already serves, or one
shaped like a pull request's preview, is refused saying which. Which rung it is
— `production`, or a `stage` on the way to it — follows the project's promotion
pipeline and is not asked for: the operator derives it and re-derives it on
every pass, so a type sent by a client would be a correction waiting to happen.

Nothing is deployed by it. `kitchen environments` shows the new row with no
release, and the environment says it is waiting for its first one until a build
for it lands.

**What it demands is a separate act, and a platform operator's.** The owners,
the policy bundle, the classification and the tolerances are the environment
owners' declaration — and an environment that does not exist yet names no
owners, so at creation there is nobody but an operator. They are set on the
environment once it exists, through the endpoint that changes them afterwards
anyway:

```sh
kitchen api PATCH /environments/shop-staging/requirements \
  --data '{"owners": ["risk@example.com"], "bundleDigest": "sha256:4f6c..."}'
```

That is the whole reason to declare one: the first release into it is judged
against a bar that was already there.

The same endpoint says **who this environment will answer** — which classes of
another project's environments may bind to an offering served from here. There
is no command for it and there deliberately is not one: it is a field of a
write `kitchen api` already carries, made by the environment's owners rather
than by anybody working in a linked directory, and a command of its own would
be a second spelling of one PATCH.

```sh
kitchen api PATCH /environments/shop-staging/requirements \
  --data '{"serves": ["preview"]}'   # other teams' previews may bind here; nothing else may
```

An environment that has declared nothing serves nobody, so a consumer's preview
binds to this one only once somebody says so.

### Rolling back

Rollback is not a special operation: a `Release` is an immutable snapshot of an
image digest and the configuration it runs with, so pointing an environment at
an older one puts back exactly what was running.

```sh
kitchen releases              # what there is to move to
kitchen rollback              # back one, from the environment's own history
kitchen rollback shop-rel-41  # or to a named release — a promotion is the same call
```

**It says what the move changes before it asks.** A confirmation that repeats
the release name back is not a safety mechanism — the release name is the one
thing whoever typed it already knew — so above the prompt goes the comparison
of the two configuration snapshots: which environment variables change, go away
or appear, and what moves in the runtime and the process list.

```
shop-rel-42 → shop-rel-41
  ~ NEXT_PUBLIC_CDN                  the value differs
  − FEATURE_BULK_IMPORT              a value → unset
  ~ replicas                         3 → 2
  migrate runs again before this release serves anything, and nothing runs a down step
Move shop-production from shop-rel-42 to shop-rel-41? [y/N]
```

The last line is the one entry that is an action rather than a difference: a
rollback runs the deploy tasks the release it goes back to declared, whether or
not anything about them changed, and the environment takes no traffic until
they succeed.

No value appears there, because none is fetched: the API compares the two
snapshots itself and answers with the verdict alone — see
[`config-diff`](api/environments.md#what-a-move-would-change). `--yes` and
`--json` both mean nobody is being asked, so neither pays for the comparison;
and a comparison that cannot be read is said out loud but never stops the move,
since a safety feature that lengthens an outage is not one.

Against an environment that declares requirements the move is not made on the
spot: the platform answers with the promotion it became, phase `Pending`, and
the policy engine decides whether the release lands. That is still a rollback
without a rebuild — a `Release` is immutable, so re-promoting an old one puts
back exactly what ran.

### Redeploying, when the fix is a setting

A release freezes the configuration it was cut with — that is what makes the
rollback above exact — so a corrected project setting reaches nothing that is
already running, and it waits for the next release, and a release cannot be
edited. When there is no next commit to make, a rebuild of the one there is
would carry the setting, at the cost of building the image again; a redeploy
carries it without one.

```sh
kitchen redeploy                                 # production
kitchen redeploy --environment shop-pr-42 --yes  # a preview, without asking
```

It asks the platform to cut a **new** release from the commit the environment
is already on — the same build, the same image digests — carrying the project's
settings as they stand, and to deploy that. The release that was running is
untouched, so rolling back to it still puts back what was there.

```
Redeploy shop-production — the same commit as shop-rel-88145878c4cc, with the project's settings as they stand now? [y/N]
Redeploying shop-production → shop-rel-88145878c4cc-cfg-3f7a91be (the same commit as shop-rel-88145878c4cc)
```

It refuses, and says which it is, when the environment is running nothing yet
and when the project declares exactly what the running release already froze —
an identical release is not a recovery. Against an environment that declares
requirements the release is made but not landed, and the answer carries the
promotion it became.

It also supersedes a deploy that is still in flight, the same way a newer
commit's release does, which is what unsticks an environment waiting on a
release that is never going to finish.

### Pausing a preview

The platform pauses a preview nothing has been deployed to for a week — its
workloads go to zero and its release stops being kept by retention — and a new
commit on the pull request brings it back. The same two things by hand:

```sh
kitchen pause  --environment shop-pr-42 --yes
kitchen resume --environment shop-pr-42
```

```
Pausing shop-pr-42 (`kitchen resume --environment shop-pr-42` brings it back)
Resuming shop-pr-42 on shop-rel-fedcba987654
Resuming shop-pr-42: its release was pruned, so build shop-bld-fedcba987654-x7k2q rebuilds the pull request and resumes it when it deploys (`kitchen logs --build shop-bld-fedcba987654-x7k2q` follows it)
```

Both need `--environment`: a project has a preview per open pull request, so
there is no default that would be right. `pause` asks first, because it takes
an address somebody may be looking at off the air; `resume` does not. A resume
answers with `outcome` — `scaleUp` while the preview's release exists,
`rebuild` once retention has pruned it, with the build named — and `resume`
also rebuilds a preview that is running but whose release is gone. Pausing
anything but a preview is a usage error, and pausing a paused preview or
resuming a running one whose release exists is a conflict (exit code 6). A
`kitchen redeploy` or `kitchen rollback` of a paused preview resumes it too —
through its promotion, when the preview has requirements. See
[Pausing a preview](api/environments.md#pausing-a-preview).

### Promoting

```sh
kitchen promote shop-rel-41 --environment shop-staging
kitchen promotions --phase Blocked      # what is stuck, and which rules block it
kitchen promotions shop-promo-4kd92     # one promotion whole
```

A promotion is a request: the platform evaluates the target environment's
requirements against the artifact's stored evidence, records the decision, and
applies the move only if the policy allows. A blocked one names the unmet
rules by id, and its `decisionID` leads to `kitchen decisions show` for the
full fired list and the replayable input. `--reason` puts your own words into
the audit record — an emergency move should have one.

### Evidence

```sh
kitchen attestations shop-bld-7
kitchen attestations shop-bld-7 --workload api
kitchen attestations shop-bld-7 --json | jq '.attestations[].predicateType'
```

**A commit that builds more than one image has one artifact per workload**,
each attested about its own digest, so this reads one of them. Without
`--workload` you get the project's own image — the only one a single-workload
project has, and what this command has always printed. `kitchen api GET
/releases/shop-rel-42` answers the release-level question instead: whether
*every* image the release deploys is attested, and which are not.

Everything it prints is read out of the registry, keyed to the artifact's
content digest through OCI referrers rather than out of a Kitchen table — so
`cosign download attestation` and `cosign verify-attestation` answer the same
thing with the platform out of the loop, which is what makes the evidence
survive an installation that stops using Kitchen.

The **CLAIM** column says whose claim each attestation carries, because the
platform's signature is on all of them and so cannot tell them apart: `from
the builder` for what the build process itself asserted and the platform
countersigned, `the vendor's own` for what a publisher attached to a digest
this platform did not build, and `observed here` for what the platform worked
out about an image it only pulled. An unlabelled row is the reconciler's own
account of a build it orchestrated.

An artifact the platform did not build is headed by where it came from, who
admitted it onto this installation, and what became of the vendor's own
signature:

```
Upstream: ghcr.io/home-assistant/home-assistant:2026.9.1
Admitted by ana@example.com on 2026-09-04T09:12:00Z
Upstream signature: verified against releases@home-assistant.io
```

`--json` carries the same three facts under `upstream`, plus `sourceType`
(`built` or `vendored`) and a `sources` map from predicate type to claimant.
The signature has three values and only two of them are about a check:
`none` means **the vendor publishes no signature**, which is the ordinary
state of most published images and is a fact rather than a failure —
[COMPLIANCE.md §18](COMPLIANCE.md) is the whole model.

Each attestation says who made the claim. Kitchen's build record is the
reconciler's account of a build it orchestrated; SLSA provenance and the bill of
materials come from the builder and are countersigned by the platform. The
signature on all of them is the platform's, so the signature cannot tell them
apart — `source` on the build's own `artifact.evidence` can.

`verified` means a signature was accepted by a key the platform holds. A set
read where it holds none reports itself as a listing rather than a verification,
and the two print differently on purpose.

### Quality gates

```sh
kitchen gates list shop-bld-7
trivy image --format json shop:latest | kitchen gates submit shop-bld-7 --gate trivy --findings -
trivy image --format json shop-api:latest |
  kitchen gates submit shop-bld-7 --gate trivy --workload api --findings -
```

`Completed` means the gate ran, whatever it found; `Failed` means it did not run
and nothing is known either way. Neither says whether the findings were
acceptable — that is decided at promotion, against the environment being
deployed to.

A gate is a claim about an **image**, so `list` prints one row per gate per
image the commit produced, with `IMAGE` naming which — `web` for the project's
own. `submit --workload` says which image a result from elsewhere ran over; a
result about one image is recorded against that image and nothing else.

### Exploitability

```sh
kitchen vex list shop-bld-7
kitchen vex list shop-bld-7 --workload worker
kitchen vex submit shop-bld-7 --workload worker --document @not-affected.openvex.json
```

A scanner says what was found; an OpenVEX statement says whether it applies
here — the component is not present, the vulnerable code is not in the execute
path, a mitigation already covers it. Without it, a daily rescan of a real
dependency tree reports enough that people stop reading it.

A statement is about an **image**, so `--workload` names which one. "This CVE
does not apply" said about the API is not a claim about the worker, which may
not carry the package at all; without the flag both commands mean the
project's own image.

`list` prints every finding beside the statement covering it, its
justification, its author, who submitted it, and one word for what the platform
can establish: `current`, `expired`, `unverified` or `unjustified`. It is never
the word "suppressed" — whether a statement suppresses anything is the target
environment's policy's question, and the same statement can be honoured in
staging and refused in production. A suppressed finding is still listed, which
is the point of the view.

`submit` sends the document as the exact bytes its author wrote; the platform
signs those bytes and records, separately, the identity that sent them. A
`not_affected` statement must give one of OpenVEX's five justifications —
`component_not_present`, `vulnerable_code_not_present`,
`vulnerable_code_not_in_execute_path`,
`vulnerable_code_cannot_be_controlled_by_adversary`,
`inline_mitigations_already_exist` — and free text alone is refused, because a
suppression whose reason cannot be counted cannot be reviewed. Submitting needs
`admin` on the project: an assertion that stops a finding counting is nearer to
approving a break-glass exception than to reporting a scan, so a project's CI
key cannot file one.

### Policy decisions

```sh
kitchen decisions list --verdict blocked
kitchen decisions show 0d9a1f7e-…
kitchen decisions replay 0d9a1f7e-…
```

Every verdict the platform reaches is a stored decision citing the policy
bundle and the input it was computed from, both by digest. `replay` re-runs a
historical decision from those stored bytes and reports whether the verdict
reproduces — the command succeeds either way; `match` in the answer is the
finding. Replaying writes a decision of kind `replay`, so it needs developer
on the decision's project.

`submit` is for a scanner the pipeline already ran. The findings are sent as the
exact bytes the tool wrote, and the result is recorded as reported by the
credential that sent it: the platform signs it but did not witness it, and a
policy that trusts only what the platform ran itself can tell the difference.
Do not pass the scanner a flag that makes it exit non-zero on findings — the
pipeline would fail on a fact rather than on a decision.

### Compliance drift

```sh
kitchen drift
kitchen drift --project shop --all --json
```

What is deployed right now that would not be allowed to deploy today. Every
deployed release is re-evaluated on a schedule against a current vulnerability
database, through the same policy path a promotion uses — no rebuild and no
redeploy — and this reads the result.

The `status` column is the whole point of the view, because a blocked verdict
looks the same whichever of these it is:

- `newly-failing` — a rule that did not fire when this release was promoted
  fires now. The artifact did not change; a vulnerability database did.
- `waived-at-promotion` — a rule that fired at promotion too and was waived by
  a break-glass grant that has since run out. Nothing new was found.
- `waived` — still clearing the bar, but only because a grant is waiving what
  fires. Compliant by grace, and dated.
- `not-evaluated` — no current re-evaluation stands for this pair, either
  because nothing has ever re-checked it or because the last scan did not run.
  It is a finding about the platform rather than about the release, and it is
  never counted as compliant.

Compliant pairs are left out unless `--all` asks for them, and the answer leads
with whether the pass is running at all: an empty table under a pass that is off
means *nobody is looking*, which is not the same answer as nothing being wrong.

The exit code stays zero on a non-empty answer. Drift is a finding, not a
failure of the command — a command that failed on a finding gets turned off the
first week it finds something — so a nightly `kitchen drift --json` that opens a
ticket on a non-empty `items` is the shape this is for.

### The architecture

```sh
kitchen topology --json
kitchen topology -p shop --traffic 15m
```

The declared graph the dashboard's Architecture screen draws: every
environment, resource, offering, domain and connection of the projects the
account can see, and an edge list between them, each edge pointing from what
would break to what it would break on. `--traffic` reads the observed half over
that window beside it — each talking pair attributed onto the same nodes, with
`status` saying whether a declared edge explains it. An `undeclared` pair is
one project calling another with no binding, which is the one worth a `jq`:

```sh
kitchen topology --traffic 1h --json | jq '.traffic.edges[] | select(.status == "undeclared")'
```

Nothing here writes. The graph is read off the objects it is made of, so it
changes when they do.

### Criticality, and what depends on what

```sh
kitchen criticality --criticality critical --json
kitchen criticality dependents --provider neon --json
```

The first is the function-to-resource mapping: every designated function with
the environments, releases, resource claims, connections, domains and third
parties standing behind it. It is the operational-resilience register an
institution would otherwise assemble by hand across four systems, and it is a
nightly job away from being kept current — the answer is derived from the
reconciled graph on every request, so there is nothing to keep in step.

The second walks it backwards, which is the question asked during an incident
by somebody who has a terminal and not a browser: every environment that
depends on one Connection or on one third party, worst designation first, with
the tightest recovery objective among them. Exactly one of `--connection` or
`--provider`. Nothing depending on it is an empty answer and exit 0.

**Kitchen does not decide what is critical and does not set the tolerances.**
Designating a project or an environment is a rare, deliberate write made by
somebody who is not in a terminal at the time, so it has no command of its own
and goes through `kitchen api`:

```sh
kitchen api PATCH /projects/shop --data '{"criticality":"critical","rto":"1h","rpo":"5m"}'
kitchen api PATCH /environments/shop-production/requirements --data '{"criticality":"critical","rto":"15m"}'
```

### Access, and who reviewed it

```sh
kitchen access identities --json
kitchen access identities --orphaned --json
kitchen access reviews --historical --json
kitchen access show access-review-8x2kd --json
```

One row per grant, not per account: an account holding admin on three projects
is three rows, because those are three decisions for a reviewer. `--orphaned`
narrows to the grants that are **both** dormant and unknown to the identity
provider — either alone has an innocent reading, the pair does not — which is
the list worth acting on, and the reason this is a command rather than a
`kitchen api` line. A monthly job that opens a ticket on a non-empty answer is
the shape it is for; the exit code stays zero, because a command that failed on
a finding gets turned off the first week it finds one.

Two words to read carefully in the answer. `inactive` is the audit log's, and
the audit log records writes, so an account that only ever reads looks dormant
and is not. `directoryConsulted: false` means nothing at all is claimed about
whether a grant belongs to anybody — a federated issuer serves no account
directory, and "we could not ask" is not "nobody is behind it".

Opening a cycle and deciding a grant are writes with a person's name on them,
so they are spelled out rather than made muscle-memory:

```sh
kitchen api POST /access/reviews --data '{"scope": "all", "reason": "the annual audit"}'
kitchen api PATCH /access/reviews/access-review-8x2kd --data '{"decisions":
  [{"subject": "user_7", "grant": "shop", "decision": "revoke", "note": "left in June"}],
  "close": true}'
```

Closing is what carries out the revocations and mints the retained artefact.

All of these are the operator's: the answer is the whole installation's access
in one document. They run with a platform credential scoped
`compliance.read` — see
[The platform commands need a platform credential](#the-platform-commands-need-a-platform-credential)
— and **Platform → Audit**, under Access recertification, is the same answer on
a screen. Opening and deciding a cycle stay a person's: they are writes that
name somebody, and no scope reaches them. See
[docs/api/access.md](api/access.md).

### Retention

```sh
kitchen retention
kitchen retention --json
```

One row per class of what the platform keeps: container logs, build logs,
flows, metrics, traces, requests, cluster events, the activity feed and the
audit log. Each row is the rule in force, whether somebody set it or it is
inherited, and — the column that matters — the oldest row the last retention
sweep found. That last one is the claim retention actually makes: nothing of
this class is older than this.

It is worth having in a pipeline for the same reason `kitchen drift` is. "How
long do you keep container logs, and can you show me that nothing older than
that is there" arrives with a deadline attached, and this answers it in one
call.

An installation keeping audit records for less than the platform's 90-day floor
prints the override that says who decided so and why. An override nobody can
see is not an override, it is a setting.

**Changing it is left to `kitchen api`, deliberately.** A retention change is a
records decision rather than an operational one, and putting the audit floor's
override behind a flag would make typing it easier than thinking about it:

```sh
kitchen api PATCH /platform/retention --data '{"buildLogs": 180}'
kitchen api PATCH /platform/retention --data '{"audit": 60,
  "auditFloorOverride": {"reason": "…", "approvedBy": "cto@example.com"}}'
```

See [docs/api/platform.md](api/platform.md) for the bodies and what the floor
refuses.

Reading it is the operator's, or a platform credential scoped
`platform.read` — which is what makes this the command a scheduled job can run.
*Changing* it reaches no scope and stays a person's: the same table is on
**Platform → Settings**, under Retention, and that is where the form is.

### The signal policy

**There is no command, and that is the decision rather than an omission.**

What an installation counts as worth hearing — how many projects failing
together is one problem, how long a failure may run with nobody acting, the
longest silence a member may set, whether it pages at all — is settled once by
an operator reading three presets and their consequences, not set by a
pipeline. A flag for it would make typing a threshold easier than thinking
about one, which is the same reasoning the retention override is left to
`kitchen api` for. The screen is **Platform → Policy**.

`kitchen api` reaches it authenticated, like any route:

```sh
kitchen api GET /platform/policy
kitchen api PATCH /platform/policy --data '{"preset": "homelab"}'
kitchen api PATCH /platform/policy --data '{"correlatedProjects": 2}'
```

What comes back is worth reading even from a script: `provenance` is the exact
string every finding evaluated under this policy carries, so a pipeline
checking that an estate is still on the floor it was signed off against can
compare one field.

See [docs/api/platform.md](api/platform.md) for the numbers and what each one
means.

### The audit pack

```sh
kitchen audit-pack --project shop --from 2026-01-01 --to 2026-04-01
kitchen audit-pack --project shop --from 2026-01-01 --to 2026-04-01 --format html
```

One project's whole compliance answer for one window, as files on disk: the
inventory, the change log with the author and the approvers of every release,
the promotions and the decisions behind them with the full inputs they can be
replayed from, the evidence attached to each artifact, the break-glass
exceptions, the recertification cycles that reviewed this project's access,
what is running that no longer meets its bar, the project's slice of the audit
log, and every signed statement the platform holds that has no registry to
live in.

**Two files by default**, and that is the whole reason this is a command
rather than a `kitchen api` invocation: the pack and the DSSE envelope that
signs it are one deliverable and useless apart, and somebody assembling them
out of two `curl`s eventually ships the pack without the envelope. The pack's
own verification block carries the four commands that check them with this
platform switched off.

**Both ends of the window are required.** A pack that ended "now" could not be
reproduced, and reproducibility is the point: two exports of the same window
are the same bytes unless the evidence changed. A bare date is read as midnight
UTC, since that is what a quarter's boundaries actually are.

The dashboard has the button, and the button is the point of the feature — an
auditor should not need a terminal. This is for the other half of the same
problem: evidence produced quarterly is produced on a schedule, and a pack that
only happens when somebody remembers to click is one somebody will eventually
not remember to click.

```sh
# fail the job when the window is not fully covered
kitchen audit-pack --project shop --from 2026-01-01 --to 2026-04-01 --json |
  jq -e '.truncated | not'
```

`truncated` is true when the pack answers for less than it was asked for —
retention has removed part of the window, or a section hit its cap — and
`coverage` carries the platform's own words for it. `digest` is computed from
the bytes that were written rather than taken from the platform's header, so a
mismatch with `servedDigest` is visible rather than assumed away.

It is the operator's, for the reason the route is: a pack folds three
operator-only reads into a project's evidence. A platform credential scoped
`compliance.read` runs it, which is what the scheduled-export case above needs
— and such a credential can be **narrowed to named projects**, so the job that
exports `shop`'s pack every quarter cannot export anybody else's. The button on
**Platform → Audit** takes one by hand. See
[docs/api/audit-pack.md](api/audit-pack.md).

### Anything else

```sh
kitchen api GET /domains
kitchen api POST /domains --data '{"host":"shop.example.com","environment":"shop-production"}'
kitchen api GET /builds/shop-bld-abc-xk2p9/logs --stream
```

The path may be written with or without the `/api/v1` prefix; the body is JSON,
literally, from `@file`, or from `-` for stdin. The refusal a route gives is
printed as the platform wrote it, and the exit status is this CLI's usual one —
so a script branches on the outcome without parsing the body.

### Backing the platform up

One archive: every Kitchen object, every secret in the platform namespace, and
the identity provider's database. Telemetry is not in it — ClickHouse is not
backed up and is not expected to survive — and the archive's own manifest says
so, which is what this prints.

```sh
kitchen backup                                   # into the current directory
kitchen backup /backups/kitchen.tar.gz --force   # somewhere else, overwriting
```

The reason this exists next to the dashboard's button is scheduling: a backup
that only happens when somebody remembers to click is not a backup. `--json`
answers one object naming the file and what went into it, read back off the
file rather than remembered — which is enough for a cron job to check that the
archive it just took carries the accounts as well as the objects:

```json
{"file": "/backups/kitchen-backup-prod-2026-08-19T090000Z.tar.gz", "bytes": 41203,
 "platformVersion": "0.9.0", "objects": 37, "secrets": 9, "accountRows": 214}
```

The archive is a credential. It holds every secret the platform has, in the
clear; keep it where you would keep the cluster's root credentials, and off the
cluster it came from. Taking one is recorded in the platform's audit log as an
`export`.

#### The scheduled half

The platform takes its own backups once a schedule and a destination are set —
see [docs/BACKUP.md](BACKUP.md). Two commands read and drive that:

```sh
kitchen backup list    # what is at the destination, read from the destination
kitchen backup run     # take one to the destination now
```

`kitchen backup list` reads the bucket rather than the platform's status: the
status says what the last run believed it did, and this says what a recovery
would actually find. **The age of the newest archive here is the check worth
alerting on**, rather than the exit code of the last run — a run that exits 0
having uploaded nothing looks healthy, and only the bucket disproves it. Every
object is marked with whether it is one this platform wrote, so a bucket that
holds other things does not leave anybody guessing what retention would touch.

`kitchen backup run` answers as soon as the run has been *started*, with the
name of the Job doing the work. It is what makes a destination testable: press
it on the day you configure one, rather than finding out at 02:00 six weeks
later.

Configuring the destination stays `kitchen api PUT
/platform/backup/destination` — a one-time operator setup with a credential in
it, which is exactly the fallback that escape hatch exists for — and the
schedule and retention are `kitchen api PATCH /settings` with
`backupSchedule`, `backupSuspend`, `backupKeepLast` and `backupKeepDays`.

There is no `kitchen restore`, and there cannot be: a restore happens into a
cluster whose accounts database is gone, so the credential this CLI signs in
with is inside the archive and there is nobody left to run it. The chart renders
a Job for that instead — [docs/BACKUP.md](BACKUP.md) is the procedure, and CI
runs it on every change.

Reading what an archive *would* carry, without taking one, is
`kitchen api GET /platform/backup` — which takes the same `backup.run` scope as
the export itself, because it enumerates which secrets an archive would hold.
That scope is deliberately not `platform.read`: a job that watches retention
must not thereby be able to exfiltrate the installation. **Platform → Backup**
has the button; the scheduling this command exists for is what a credential
scoped `backup.run` is for.

## Output, exactly

There are two modes and they never mix.

**`--json`.** stdout carries JSON and nothing else. A command that answers with
one thing writes one document; a command that follows something writes one JSON
object per line, each with a `type`, ending in a `result`. Progress and
warnings go to stderr as `{"type":"note"}` and `{"type":"warning"}` objects.

**Text.** Whatever reads best for a person: styled when stdout is a terminal,
the same words unstyled when it is not, so `kitchen logs | grep` is not full of
escape sequences.

**The links back to the source are the API's.** A build, a release, an
environment and a project carry `git.commitUrl`, `git.branchUrl`,
`git.pullRequestUrl` and `repositoryUrl` in `--json` exactly as the platform
composed them: the host is a fact about the project's connection — a GitLab or
Gitea connection can name a forge anybody self-hosted — so nothing here derives
a URL. `git.committedAt` beside them is when the commit was *made*, which is
not when the build was created. The text tables print the short SHA they always
did: a URL is not a column, and `--json` is where anything that wants one
reads it.

A failure is one shape in both modes — on stdout under `--json`, on stderr
otherwise:

```json
{"error": {"code": "forbidden", "message": "you have viewer on shop; redeploying needs developer",
           "status": 403, "doing": "moving shop-production to shop-rel-41"}}
```

`message` is the API's own sentence where the API refused, because it is written
to be read by whoever sent the request. `hint` says what would fix it.

### Exit codes

| Code | Name | When |
|---|---|---|
| 0 | `ok` | It did what it was asked |
| 1 | `failed` | A failure with no code of its own |
| 2 | `usage` | The command line is wrong: an unknown flag, a missing argument, a value that does not parse |
| 3 | `unauthenticated` | No usable credential, or the platform refused the one there was |
| 4 | `forbidden` | This account may not do this; the message names the role it wanted |
| 5 | `notFound` | No such object — or one this account may not know exists, which the API answers identically on purpose |
| 6 | `conflict` | Something changed it first, it already exists, it already finished, or something still uses it |
| 7 | `unavailable` | A capability the endpoint needs is not installed |
| 8 | `unreachable` | The API could not be reached at all |
| 9 | `buildFailed` | A followed build ended Failed or Cancelled. The command worked; the build did not |
| 10 | `notLinked` | No project could be resolved |
| 11 | `timedOut` | A wait ran out. Nothing was undone |
| 12 | `deployFailed` | A followed deploy ended Degraded: the build succeeded and the release did not take traffic. What was serving before it still is |
| 130 | `interrupted` | SIGINT. Whatever was already started on the platform keeps running |

`kitchen schema | jq '.exitCodes'` is the same table, from the CLI itself.

## Environment and files

| Variable | Meaning |
|---|---|
| `KITCHEN_API` | The installation to talk to. What CI sets, since the link file may only choose an installation this machine has signed in to |
| `KITCHEN_PROJECT` | The project to act on |
| `KITCHEN_TOKEN` | A platform token, used as it is |
| `KITCHEN_API_KEY` | A key to exchange for one |
| `KITCHEN_JSON` | `1` turns `--json` on for a whole session |
| `KITCHEN_NO_INPUT` | `1` turns `--no-input` on |
| `KITCHEN_CONFIG_HOME` | Where the credential file lives |
| `KITCHEN_NO_VERSION_CHECK` | `1` stops the CLI saying it is older than the installation |

| File | Holds |
|---|---|
| `<config dir>/kitchen/auth.json` | One entry per installation: the issuer, the API key, and the last exchanged token with its expiry. Mode `0600` |
| `<working copy>/.kitchen/project.json` | The project this directory deploys to, and the installation — which it may only choose from `auth.json`, never introduce. No credential |

The exchanged token is cached until it expires, so a script running twenty
commands exchanges once. Losing that cache costs one request; a machine that
cannot write it carries on and exchanges every time.

## Decisions

| Decision | Choice | Why |
|---|---|---|
| Where it lives | This repository, released with the platform | One tag versions the chart, both images and the CLI; a client and the API it depends on move together, and the schema test can check the CLI's claims against the API's own route table |
| Sign-in | An API key exchanged at the issuer | The device grant does not exist in the issuer's OAuth provider, and a loopback client would have to be seeded for one fixed port. A key is also the narrowest credential the platform issues — a role on one project |
| Telling somebody their CLI is out of date | A sentence on stderr at the end of the command, off a header every API response already carries | The alternative shapes are all worse: a version endpoint polled before the real call costs a request on every command, a check against a release feed talks to something that is not the installation, and refusing to run would turn a skew that is usually harmless into an outage. Warning on stderr changes no answer and no exit status, so the cost of being wrong is one ignorable line — which is what lets it stay quiet in the three cases it cannot judge (`dev`, a silent platform, a CLI that is ahead) instead of guessing |
| Machine-first output | `--json` everywhere, NDJSON for anything followed, an error envelope, fixed exit codes | A CLI that can only be read by a person is a CLI that has to be screen-scraped, and a scraped surface is one nobody can change |
| The schema | Derived from the commands, and tested against the API's route table | A published surface that is written by hand falls behind the real one; this one cannot, and an endpoint that moves fails a test rather than a user |
| The escape hatch | `kitchen api`, reaching any endpoint | The API is larger than this CLI and always will be. Nothing the platform can do should be unreachable from a terminal because nobody has written a subcommand yet |
| Bubble Tea | Only when stdout is a terminal and `--json` is off | The follower prints log lines *above* the status block, so they land in the terminal's scrollback rather than in a frame that gets redrawn — and none of it can reach a pipe |
| Prompts | Every question has a flag; `--no-input` is implied off a terminal | A command that hangs waiting for an answer in CI is worse than one that refuses and says which flag it wanted |
| Following a deploy | Poll the build, stream its logs, then watch for the release and the environment | All four are things the API already answers; the CLI renders them and drives nothing |
| The exit status of a deploy | The build's, plus `12` for an environment that settled `Degraded` | "Did my build pass", "was my release refused" and "is it live yet" are three questions. The first two are answers a pipeline has to be able to branch on, so they are codes; the third is a fact about the environment, and stays in the result where a caller reads the phase and the URL |
| When `Degraded` counts as refused | Only once it has settled: it holds, and no condition says work is in flight | A phase is what the last reconcile left behind, so a retry reads `Degraded` for a moment before the platform looks at the new release. Stopping at the first `Degraded` would report that as a failure — and stopping at none of them is the hole this closes |
| What the link file may decide | The project outright; the installation only from among those `auth.json` already holds | It is committed, so a commit — or a fork's pull request — writes it, and an unconstrained `api` in it chooses where the environment's key or token is sent. Refusing a host this machine has not signed in to costs a linked checkout nothing (`kitchen login` stored the host it linked on) and costs CI one variable it should be setting anyway ([#317](https://github.com/Bermos/Kitchen/issues/317)) |
| Credentials on the command line | `--api-key-file` and `--api-key-stdin` preferred, `--api-key` documented as visible in the process list | The convenient spelling should not be the one that leaks |
| A project whose software this platform did not build | No command; `kitchen api POST /projects` with an `image` instead of a `repo` | `kitchen projects create` is a command about *this checkout*: it links a directory to a project, takes the repository and the name from it, and preflights the layout. A project with no repository is not created from a checkout at all — there is nothing to link and nothing to detect — so it is a different flow with none of the command's reasons behind it. The whole body is three keys, and the dashboard's new-project screen carries it |
| Acquiring a new digest | No command; `kitchen api POST /projects/{name}/acquisitions` | The ordinary case needs no caller at all — the platform polls, and a moved tag produces the acquisition on its own. What is left is "check now", which is a button on a screen, and "take exactly this digest", which is a vendor's own pipeline calling one endpoint with one key at the end of its publish. Neither is about *this checkout*, which is what every command here is: `kitchen deploy` deploys the commit in the working directory, and a project with no repository has no working directory to be in. A `--image-digest` flag on `deploy` would be a second meaning for a command whose whole shape — link a directory, read its HEAD, follow the build — assumes the first |
| A workload's vendored image | `kitchen processes set <name> --image <ref>`, and `kitchen api` for a whole list | It is one more key on a record; `--image` and `--image-connection` set it on the one workload named, and a list of six workloads is still a JSON body |
| Declaring workloads at all | `kitchen processes set` and `kitchen processes rm`, one workload at a time | [#299](https://github.com/Bermos/Kitchen/issues/299) filed no command for this because `kitchen.json` was the real surface and `kitchen api` carried the rest. That reasoning holds exactly as long as there is a file: a project whose source is an image has no repository and no file, so the API, the dashboard and this command are not a fallback for it — they are the only route, and "reachable through `kitchen api`" is a lower bar than the platform sets for anything done routinely ([#310](https://github.com/Bermos/Kitchen/issues/310)). The objection is answered rather than ignored: nothing here composes a *list* of records on a command line |
| A workload's own security posture | No flag; `kitchen api PATCH /projects/{name}`, and `kitchen processes --json` to read the resolved one | It is the project's posture one level down, and the project's has no flags either — it is `kitchen.json`, the dashboard, or `kitchen api`. Eight flags on `processes set` for a workload's half of a declaration whose other half cannot be written from a terminal at all would be the asymmetry, not the saving ([#399](https://github.com/Bermos/Kitchen/issues/399)). What `processes set` must do, and does, is carry the declaration through untouched: the route replaces the whole list, so a posture this command is not changing goes back exactly as it was read — the same reason a parked workload's `replicas: 0` had to read back before this command could exist. The read is the interesting half anyway: the posture is *merged*, so which of the two declarations won is the one thing a person cannot work out for themselves, and `effectiveSecurity.overrides` is the answer |
| A project's configuration files | `kitchen files list/set/rm`, one file at a time | The content of a config file is a *file*, which is the one kind of value a terminal is better at than a form: it is already on disk, it is too long to type, and `--content-file` is the whole interaction. Leaving it to `kitchen api` would mean hand-assembling a JSON document with a file's bytes escaped into it, which nobody does twice. One file at a time, read-modify-write, the way `env set` works and for the same reason: the API keeps the content of a file whose `content` a request leaves out, so the whole list can be sent back by a client that was never shown a secret file's |
| A workload's volume preparation | No command; `kitchen api PATCH /projects/{name}`, and `processes set` carries it back untouched | It is a nested list of typed steps — a volume, its directories, its seeded files, each with an optional mode — which is the same shape `security` has and takes the same answer [#291](https://github.com/Bermos/Kitchen/issues/291) gave it. A flag spelling of a two-level list would be worse to read than the JSON it stands for. What is *not* left to chance is the round trip: `kitchen processes set` reads the field and sends it back, with a test that says so, because a command that quietly dropped it would take a workload's volume preparation away as a side effect of changing its replica count |
| A project's settings | No command; `kitchen api PATCH /projects/{name}` | One JSON body written occasionally by an admin — a port, a replica count, a health check, a security posture, arguments, the Dockerfile stage to ship (which `projects create` does carry, since the first build starts with the project) and the classification and continuity designation (which it carries too, since a project classified by silence is the thing that must not happen). A flag per field would be a second surface to keep in step with the first, and a list of records with commands and schedules in it has no flag-shaped spelling worth having |
| The platform commands | Run with a platform credential holding the scope the route names; issuing one stays the dashboard's | [#208](https://github.com/Bermos/Kitchen/issues/208) found them published and silently unrunnable: a project key is a role on one project and those routes needed the operator role, and `kitchen api` was no way round a *role*. [#349](https://github.com/Bermos/Kitchen/issues/349) built the credential rather than widening the role — scopes, not a fourth hat — designed with [#318](https://github.com/Bermos/Kitchen/issues/318) because both decide what a key is. Issuing one names no scope, so no credential can mint its own successor |
| Notification subscriptions | No command; `kitchen api` for all of it, including the dead letters | A subscription is written once and then read when something is wrong, which is a screen's shape rather than a command's — and the one write carries a signing key, which is precisely the value not to have in a shell history when the same key is already being pasted into the receiver. What *is* worth reaching from a terminal is the dead-letter list on the morning a relay was down, and that is one `kitchen api GET /notifications/deliveries?phase=DeadLettered` away, with `POST /notifications/deliveries/{name}/retry` beside it |
| Offering a service, and binding to one | No command; `kitchen api` for the offering, the catalogue, the claim, and the request and its answer | The commands this wants — a catalogue to browse, a binding to ask for, a topology to pipe — are one design and not three ([#501](https://github.com/Bermos/Kitchen/issues/501)): `kitchen topology --json` is an edge list, which is the one of them worth designing rather than deriving, and `kitchen bind` is the front of the whole exchange rather than of the claim alone. Shipping one of them now would fix the shape of the other two before the questions they answer are built. What is reachable meanwhile is everything: the offering is a field of `PATCH /projects/{name}`, the catalogue is `GET /offerings`, the binding is one `POST /claims` — which on a `request` offering *is* the request — and the answer is `GET`/`PATCH /projects/{name}/requests`, with `POST /claims/{name}/request` to ask again |
| Account management | No command, and none possible | Changing a password, or ending a session, is done at the identity provider against its session cookie — and this CLI holds a key, never a session. It is not an endpoint `kitchen api` reaches either, because that reaches the operator API and these are not on it ([AUTH.md](AUTH.md), "Managing an account") |

## Open

- **Browser sign-in**, once `auth/` decides between the device grant and a
  seeded loopback client — see [Signing in](#why-there-is-no-browser-sign-in).
- **Issuing a platform credential from the CLI.** The credential itself
  landed ([#349](https://github.com/Bermos/Kitchen/issues/349)) and
  `kitchen backup`, `kitchen retention`, `kitchen access` and
  `kitchen audit-pack` run with one; *issuing* one is deliberately still the
  dashboard's, because `POST /platform/credentials` names no scope and a
  credential that could reach it would mint its own successors. A person
  holding a CLI credential that reaches it needs browser sign-in first, which
  is the item above.
- **Released binaries.** The CLI builds from source and installs with `go
  install`; attaching cross-compiled binaries to the GitHub release is a fourth
  artifact job in `publish.yml`, and the release only goes live once every
  artifact exists ([CONTRIBUTING.md](../CONTRIBUTING.md)).
- **Shell completions.** Cobra can generate them; the schema is the machine
  surface, and completions are the human one that has not been asked for yet.
- **`kitchen domains` and `kitchen claims`.** Both are reachable through
  `kitchen api` today. They earn commands of their own when the domain
  reconciler lands ([API.md](API.md), write surface) and when somebody types
  them often enough. The `oidcClient` claim type did not change that: it added
  no route and renamed none — `POST /claims` gained three optional fields —
  so `kitchen api POST /claims` reaches it, and a `kitchen claims` command
  would still be one command family for two kinds of claim rather than the
  other way round. The self-hosted Postgres provider did not change it either,
  for the same reason: `POST /claims` gained one optional nested object and
  `POST /connections` made `credential` optional, and neither is a route.
  The `volume` claim type is the same decision a third time: one required
  nested object on `POST /claims`, no new route, and `kitchen api POST
  /claims` carries it. So are `objectStore`, `inngest` and `redis`, which
  between them added five claim types to that route and not one route — which
  is the point of a claim type being a row in a table rather than a surface of
  its own. The self-hosted Inngest provider is the same decision once more and
  the clearest case of it: it added a Connection provider and a second
  provisioner behind an existing claim type, so `POST /claims` gained one
  optional field (`inngest.servePath`) and one more accepted value for another
  (`inngest.mode: serve`), `POST /connections` gained a provider whose
  `credential` is omitted, and no route was added or renamed. `kitchen api`
  reaches both. Giving that provider's claim a `deletionPolicy` at all — the
  field is refused through Inngest Cloud and taken through
  `inngestSelfHosted`, defaulting to `Retain` — is the same decision yet
  again: one existing optional field on `POST /claims` accepted where it was
  refused, and no route added or renamed. `kitchen api POST /claims --data
  '{"deletionPolicy":"Delete", ...}'` asks for it, and the `403` naming the
  role is printed as it stands. Requiring `admin` for `deletionPolicy: Delete` is the same decision
  once more, and the cheapest kind of it: it added no route, renamed none, and
  left both rows' own requirements where they were — so `kitchen api POST
  /claims` and `kitchen api DELETE /claims/{name}` reach both ends of it, and
  the API's `403` naming the field and the role it wants is printed as it
  stands, through the one error shape every command already answers with. A
  flag would only be a way to spell a role the caller either holds or does not.

  Publishing the bundled object store (#601) is the same decision yet again,
  and adds nothing at all to type: it added no route and renamed none — the
  operator writes an HTTPRoute, which is a cluster object and not a surface —
  and what a developer needs from it comes back on routes that already exist.
  `kitchen api GET /claims/<name> | jq .objectStore` prints both of a
  bucket's addresses, which is the one thing a second binding key makes
  somebody ask, and an operator reads where the platform publishes its own
  store — or why it publishes it nowhere — off the `ObjectStoreReady`
  condition on `kitchen api GET /settings`.

  **Point-in-time recovery is the first of these that added routes**, four of
  them, and the decision is still `kitchen api` — which is why it is written
  down here rather than assumed. Recovering is one line with the moment in it,
  and what would make a command worth writing is not there: nothing long
  running to follow (the copy appears on `GET /claims/{name}/recoveries` as
  `Pending` and then `Ready`), no credential to keep out of a terminal (a
  copy's binding is a secret *name*, like every other on this API), and no
  answer a table would read better than the JSON does. Promoting is the
  opposite case: its dashboard gate is typing the claim's name, which exists
  precisely to slow a person down at the moment they are least likely to be
  careful, and a flag that spells that gate is a gate that has been removed.
  So the `403` and the `409` this surface answers with are printed as they
  stand, through the one error shape every command already has:

  ```sh
  kitchen api GET /claims/shop-db/recoveries | jq '{available, reason, window}'
  kitchen api POST /claims/shop-db/recoveries \
    --data '{"at":"2026-08-30T14:05:00Z","name":"before-the-migration"}'
  kitchen api POST /claims/shop-db/recoveries/before-the-migration/promote
  kitchen api DELETE /claims/shop-db/recoveries/before-the-migration
  ```

  `kitchen env set --from-claim` already reads any of their bindings
  by name, and it did not have to learn what a bucket or a queue is to do it.
  Asking for a database with an extension is one line as it is:

  ```sh
  kitchen api POST /claims --data '{"name":"maps-db","project":"maps",
    "connection":"postgres","type":"postgres",
    "postgres":{"version":"17","extensions":["postgis"],"storage":{"size":"40Gi"}}}'
  kitchen api GET /claims?project=maps | jq '.[] | {name, phase, postgres}'
  ```

  A claim refused for an extension nothing can supply answers `Failed` with
  the reason in its `Ready` condition, which is on that same JSON — so the
  refusal reaches a terminal without a command being written for it.

  **A claim's backup policy is the same decision once more**, and worth the
  sentence because it looks like it should have a command: it added no route
  and renamed none — `POST /claims` gained one optional nested object, and
  `GET /claims/{name}` answers a `backup` block beside it — so the whole of it
  is two `kitchen api` lines, and the one number worth reading is on the
  second:

  ```sh
  kitchen api POST /claims --data '{"name":"shop-db","project":"shop",
    "connection":"postgres","type":"postgres",
    "backup":{"schedule":"0 0 3 * * *","retentionPolicy":"30d"}}'
  kitchen api GET /claims/shop-db | jq '.backup | {enabled, firstRecoverablePoint, archiving}'
  ```

  The policy itself is the operator's and set once on the Connection, which is
  `kitchen api PATCH /connections/{name}` — already the only way to edit a
  connection's config from a terminal. A destination of a claim's own carries a
  key pair, which is exactly the one-time operator act with a credential in it
  that `kitchen api` exists to carry.
- **`kitchen addons`.** The one surface here that *did* add routes — five of
  them, `GET`, `POST`, `PATCH` and `DELETE` under `/addons` — and still gets
  no command, which is a decision rather than an omission by default. What an
  addon is, is a dependency the platform installs into its own cluster: that
  sits beside installing the chart and following the bootstrap link, in the
  cluster-bootstrap exception, and it is the operator's rather than something
  anybody does in the normal running of a project. Turning one on is one
  line, and reading what the cluster has is another:

  ```sh
  kitchen api GET /addons | jq '.items[] | {id, permitted, serving, managed}'
  kitchen api PATCH /addons/cloudnative-pg --data '{"install":true}'
  ```

  The refusal an unpermitted entry answers with names the chart value that
  would permit it, and setting that value is a `helm upgrade` — which is not
  something a CLI command could have finished either.
- **`kitchen update`.** The platform's own upgrade — `GET /updates`,
  `POST /updates`, `GET /updates/{name}` and now
  `GET /updates/{name}/logs` — has no command family here, deliberately.
  Upgrading the platform is the operator's, it is done once per release from
  the settings page, and a CLI that could do it would be a fourth place to
  keep the version arithmetic (what is published, what this installation would
  accept, whether a minor crossing is allowed) in step. `kitchen api GET
  /updates/update-0-2-1-h4k9c/logs --stream` follows helm's output the same way
  `--stream` follows a build's, which is the whole of what a command would have
  added.
