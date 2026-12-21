# Kitchen — Observability Design

> Status: **implemented**, stages 0–4, plus stage 5's detection half —
> background evaluation and `signal_transitions` (#473). This document is kept
> as the design it was, in the present tense it was written in, because the
> reasoning is the part worth keeping — what was rejected and why is not
> recoverable from the code. The inbox, acknowledgement and delivery are still
> designed-for and not built; §7's model is what made the loop additive, as it
> said it would.
>
> Two things the implementation learned that this text could not, both about
> metrics the collector was assumed to emit and does not — see the verification
> record, which now records them.
>
> Stage 0 has since run against a real Cilium in CI and proved the one fact
> this design rests on, along with four of §9's five open questions. The
> readings are in the verification record.

Kitchen's observability serves two people. The developer who deployed an
application wants to click their project, click Logs or Metrics, and have the
answer be there — without having instrumented anything, configured anything,
or learned anything about the cluster underneath. The operator running the
platform wants to know that pods are failing, that pods are silently *not
being admitted*, that a node is filling its disk, that a certificate renewal
is stuck, that latency is rising across three projects at once — ideally
before anyone else notices, and with the evidence attached.

Both are served from **one collection layer and one store**. There is no
developer pipeline and operator pipeline; there is one set of tables in
ClickHouse and two sets of screens over them.

The scope boundaries set for this design: traces have no UI yet (the design
notes where it would attach and forecloses nothing); the Hubble flow *diagram*
is not a priority (Hubble as a data source very much is); background
evaluation and alert delivery are out of scope but designed for, so that
adding them later is an engine and an inbox, not a rework.

---

## 1. What the platform can and cannot know

Everything below follows from this line, so it comes first. Without the
application's cooperation, the platform can observe an application only from
the outside: what it prints, what the kernel accounts to it, what the API
server decided about it, and what its traffic looks like at points the
platform controls.

**Obtainable with zero application effort:**

- **Everything the application writes to stdout/stderr**, including structured
  fields of JSON lines. Already collected.
- **Every HTTP request that enters through the platform's edge** — method,
  path, status, duration — because the shared Gateway's Envoy proxies all of
  them. This is the load-bearing fact of the design; §3 is about it.
- **Container CPU and memory usage**, from the kubelet. Already collected.
- **Node saturation** — CPU, load, memory, disk fill, network. Already
  collected.
- **Everything the API server knows**: restarts, OOM kills, limits, replica
  counts (already sampled), plus pod phases, admission rejections, scheduling
  failures, node conditions, PVC states, certificate states, and the Warning
  events that carry the reasons (watched today only for the component survey;
  this design stores them).
- **Network flows** between workloads at L3/L4, and drops, from Hubble.
  Already collected.
- **Persistent volume usage**, from the kubelet's volume stats — obtainable
  and currently *not* collected; this design turns it on.

**Not obtainable without instrumentation, and never promised:**

- **Why a request was slow** — which database query, which downstream call,
  which lock. The edge sees one duration; the breakdown inside it belongs to
  traces, which need the application's SDK.
- **Exceptions and stack traces** the application did not log.
- **Requests that never reach the edge** — DNS failures, TLS handshake
  failures at a fronting CDN, connections that die before Envoy accepts them.
  The platform can observe *its* edge, not the internet.
- **Which release served a given request.** The edge routes to a Service, not
  to a pod; during a rollout both revisions answer under one route. Request
  rows therefore carry project and environment, never build or release.
- **East-west HTTP detail.** Service-to-service calls inside the cluster do
  not cross the Gateway, so they appear as L4 flows (bytes, connections,
  drops), not as requests. Honest today; §3.5 names the one credible way to
  close it later.
- **gRPC failure semantics.** A gRPC error is HTTP 200 with a `grpc-status`
  trailer; the edge vantage records it as a success. Flagged on the screen
  rather than silently wrong (§3.4).

Where optional instrumentation slots in when someone wants the other side of
the line: the OTLP endpoint every environment is already handed
(`OTEL_EXPORTER_OTLP_ENDPOINT`, spans land in `otel_traces` today). A request
row carries a `trace_id`, read off the flow's trace context where the request
arrived with one, so an instrumented application's requests link straight to
their traces. The column was reserved before anything could fill it, which is
why filling it cost no migration. Nothing else in this design depends on instrumentation.

---

## 2. Data sources, and what each one is uniquely able to answer

| Source | Mechanism | Uniquely answers | Status |
|---|---|---|---|
| Container log files | node collector, `file_log` | what the application said; crash forensics; build output | shipped |
| **Gateway Envoy, via Hubble L7 flows** | operator follows Hubble Relay | per-request method, path, status, latency for *all* inbound HTTP, uninstrumented | **new use of an existing pipe** |
| Hubble L3/L4 flows | same follower | who talks to whom; drops; liveness of non-HTTP traffic | shipped |
| kubelet (`kubelet_stats`) | node collector | container CPU/memory usage; **volume usage (to enable)** | shipped / new group |
| node (`host_metrics`) | node collector | node saturation: CPU, load, memory, disk, filesystems, network | shipped |
| API server (operator watches) | operator samples + watches | intent vs. reality: restarts, OOM, limits, replicas, admission refusals, scheduling failures, node conditions, PVC/certificate/route status, Warning events | partly shipped; events storage and node/PVC signals are new |
| Application OTLP (optional) | node collector, `otlp` | in-app truth: spans, custom metrics | shipped, opt-in by nature |
| ClickHouse `system.*` | operator queries | the store's own disk, parts, ingest rate | partly used |
| Collector presence (derived) | store vs. API server | "node X has reported nothing for 10 minutes" — the silent-loss detector | new |

Two sources were evaluated and deliberately not used, with reasons in §3 and
§4: the KEDA interceptor (partial coverage by construction) and eBPF
auto-instrumentation (pre-1.0; the right *later* answer for east-west, the
wrong foundation today).

---

## 3. Where request-level data comes from

This is the decision the rest hangs off. The four golden signals demand
latency, traffic and errors per request path with nothing asked of the user —
and an uninstrumented application emits none of that. Something in the path
has to observe it.

### 3.1 The candidates

**(a) The shared Gateway's Envoy, read through Hubble — chosen.** Every
request to every Kitchen application crosses the shared Gateway, which is
Cilium's embedded Envoy. Cilium's proxy streams its access records to the
agent over a Unix socket, and the agent publishes them as Hubble **L7 flow
events**: for each HTTP transaction, a `RESPONSE` flow carrying
`l7.http.method`, `l7.http.url`, `l7.http.code`, `l7.http.protocol` and
`l7.latency_ns`, with source and destination endpoints attached. Hubble Relay
already aggregates these cluster-wide, and the operator already follows Relay
today — the existing `internal/flows` collector ingests exactly these
response flows for the traffic view, keeping status and latency and
discarding method and URL on the floor.

So the chosen design is almost embarrassingly small: **the vantage point is
already plumbed**. The follower stops discarding the two fields the golden
signals need, normalises the path, attributes the request to an environment,
and writes a request row. No new component, no new dependency, no data-path
change, zero added latency — the proxy hop already exists because it *is* the
ingress.

Coverage: every inbound HTTP request, for every environment, including
protected previews (the gate is behind the same Gateway) and scale-to-zero
environments (the interceptor is too — with the welcome property that a cold
start is *visible* as the tail latency of the first request, because Envoy
times the whole wait). cloudflared changes nothing: the tunnel points at the
Gateway, so the vantage is identical.

What it cannot see: east-west traffic (stays L4), anything non-HTTP, and
requests that die before Envoy. Accepted; §1 draws the line and §3.5 names
the successors.

**(b) Envoy access logs — rejected as the foundation, but the fallback is
cheaper than this section first claimed.** The original reasoning was that
Cilium exposes no supported way to configure access logs for Gateway
listeners, so reaching them meant injecting a `CiliumEnvoyConfig` over
objects Cilium's controller owns — patching around a controller, breaking on
every upgrade, and the same thing the project already rejected once for
`ext_authz` (SCOPE.md, preview protection).

That premise is false at the version Kitchen pins. Cilium 1.20 ships
`CiliumGatewayClassConfig`, whose `spec.telemetry.accessLogs` configures
access logging for every Gateway using that class through a
`GatewayClass`'s `parametersRef` — supported, declarative, no CEC and
nothing patched. Envoy writes them **to stdout**, which is the pipeline
Kitchen's node collector already reads, so the fallback costs a
`CiliumGatewayClassConfig` and a parser rather than a component.

It is still not the foundation, for a reason unaffected by any of that:
the Hubble path is *already ingested*. The follower holds the Relay stream,
the leader election and the host map today, and the fields the golden
signals need are ones it currently discards — so choosing it is deleting a
`continue`, while choosing access logs is a new format to parse, a new
failure mode when a log line is dropped, and traffic numbers that depend
on log retention. Access logs also arrive with no endpoint identity
attached, which is what §3.2's attribution would otherwise key on.

What this changes is §9's risk: if stage 0 finds the L7 flows are not
there, the fallback is a day's work on a supported API, not a fight with
another controller.

**(c) Hubble L7 visibility for pod-to-pod traffic — rejected as the
foundation.** Cilium emits L7 flows for pod traffic only when a
CiliumNetworkPolicy with L7 rules routes it through the proxy. That would add
a proxy hop to traffic that has none today, couple *observability* to
*policy* (an L7 rule also restricts), and still see nothing a sidecar-less
edge doesn't already see for north-south. Not zero-cost, not zero-risk, and
redundant for goal 1.

**(d) The KEDA HTTP interceptor — rejected.** It only sits in front of
environments that idle; production environments that never scale to zero
bypass it entirely. A vantage point that sees a *subset* of traffic cannot be
the source of truth for traffic numbers. (Its queue metrics remain
interesting for a cold-start signal later.)

**(e) eBPF auto-instrumentation (OpenTelemetry eBPF Instrumentation, née
Grafana Beyla) — rejected for now, on maturity.** OBI produces RED metrics
and basic spans per process with no code changes, including east-west and
gRPC — genuinely the strongest future answer for what the edge cannot see.
As of mid-2026 it is beta (v0.8.x), pre-1.0. Kitchen should revisit it when
it GAs; the schema's `source` column (`gateway` today) is where a second
vantage point lands without redesign.

**(f) Injected sidecars / language agents — rejected.** Operationally heavy,
per-language, and against the grain of "the best part is a part we do not
build."

### 3.2 Consequence: what the follower writes

The `internal/flows` follower (leader-elected, already connected to Relay)
gains a second output. For each L7 HTTP `RESPONSE` flow it derives:

- **host** — the authority from `l7.http.url`. This, not the destination
  endpoint, is what attribution keys on, because for a protected preview the
  destination is the gate and for an idling environment it is the interceptor;
  the Host header is the one thing every hop preserves (it is what the
  interceptor routes on).
- **project, environment** — from the operator's own routing knowledge: it
  published every hostname (generated URLs and verified custom domains), so it
  maintains the host → environment map the way it already maintains routes. A
  host it cannot attribute lands in an *unrouted* bucket — which is itself an
  operator signal (§7), catching stale DNS entries and scanners. The bucket is
  wider than that signal: the platform's own surfaces (the dashboard, the API,
  the identity provider) are published by routes that carry no project, since
  their traffic belongs to none, so they land there too. The signal subtracts
  the hostnames the routes publish before it calls anything unrouted; the
  bucket keeps them, because a count that quietly dropped them would disagree
  with what the edge served.
- **method** — canonicalised against the known verb set; anything else
  becomes `OTHER` (a cardinality guard against garbage requests).
- **path and route** — the URL's path with the query string stripped and never
  stored (privacy and cardinality in one move; recommending Hubble's own
  `redact.http.urlQuery` in the prerequisites is defence in depth), and the
  normalised route template beside it (§3.3).
- **status, duration_ms, protocol** — as today, plus the flow's HTTP protocol.

It also gains what it should always have had: **server-side filtering**.
Today the follower asks Relay for *every flow in the cluster* and discards
~90% client-side. `GetFlowsRequest` accepts whitelist filters (event types,
verdicts, TCP flags); requesting only L7 flows, drops and SYNs cuts the
stream to what is kept. And it starts counting its own gaps: Relay reports
`LostEvent` notices in-stream when Hubble's per-node ring buffer overflows or
the consumer lags — the follower records them, so the ingest-health signal
can say "request counts under-report; N events lost in the last hour" instead
of silently showing fewer requests than happened.

Raw rows are kept, not just aggregates, because goal 1 says *hand them
everything it knows*: "show me the failing requests" is a row listing, and
the crash-window view (§6.1) joins request rows to log lines by time. Rollups
answer the charts (§5). Measured cost makes raw rows cheap: ~10 bytes per
request compressed (verification record) — a sustained 100 req/s costs under
1 GB per week of raw retention.

### 3.3 Path cardinality

`/users/12345` is not a path; per-path metrics without templating are ruinous
(the rollup's ordering key would grow a row per user id) and useless (no two
requests group). Normalisation happens **in the follower, at ingest**, not in
SQL: it needs per-environment state (the cap below), and the store should
never see the unbounded set.

Two layers:

1. **Segment classification**, stateless, mirroring the log-pattern
   normaliser that already exists (`loganalytics.go`): a path segment that is
   purely numeric → `:id`; a UUID → `:uuid`; hex of ≥ 8 characters, ULID- and
   KSUID-shaped tokens, and long high-entropy tokens → `:hash`; a filename
   whose stem contains a content-hash infix (`app.8f3ab2c1.js`) → `*.js`.
   Depth is capped (12 segments, the rest folded into `/…`), segment length
   is capped, and the raw `path` column is truncated at 512 bytes.
2. **A per-environment route budget**, stateful: the follower keeps an LRU
   set of distinct templates per environment, capped at 300. A template past
   the cap is recorded as the overflow route `/…` rather than minting a new
   series. 300 templated routes is beyond any hand-written API; hitting the
   cap almost always means the classifier missed an identifier scheme, which
   the overflow row makes visible instead of letting it quietly poison the
   rollup.

The raw path is kept on the raw row (7-day TTL), so a mis-templated route is
still diagnosable; the template is what the rollups and screens group by.

### 3.4 Workloads the golden signals do not fit

An environment with no HTTPRoute — or one whose route has served nothing —
must not show four empty charts. The requests surface renders only when edge
traffic exists for the environment; otherwise the screen says plainly *"No
HTTP traffic reaches this environment through the platform's edge"* and leads
with what is real for every workload: log volume and error-line rate (a
liveness proxy for workers), CPU/memory against limits, restarts, and its
L4 flow edges (a queue worker's connection to its broker is visible traffic,
just not HTTP). When cron jobs and background workers become first-class
project shapes (SCOPE "nice-to-haves"), their native signals are
runs/completions/failures — facts the operator already watches Jobs for; the
signals model (§7) accommodates them without touching the collection layer.

gRPC via the Gateway is HTTP/2 underneath: requests appear with their
`POST /pkg.Service/Method` paths (templating leaves them alone — they are
already templates), but status is transport-level. The error column footnotes
that gRPC application errors are not counted — honest, until header capture is
verified (§9).

*Correction:* an earlier draft of this section had the route table **label**
protocol `h2`/gRPC. It cannot: `protocol` is a column of the raw row and of
nothing else — the rollups in §5 aggregate by host, route, method and status,
and adding protocol to their ordering key would multiply every environment's
series to buy one adjective. So the label was dropped and the footnote kept,
which is the half that carries the warning. It is driven from the request
rows, which do have the protocol, and it says something about the
*environment* — whether these numbers can be counted on for it at all —
rather than about whichever rows are on screen. Where this paragraph and §5
disagree, §5 wins: it is the schema, and API.md says the same from the API's
side.

### 3.5 The line this draws, restated

Chosen: the platform's ingress is the platform's tracer. It observes 100% of
what enters, costs nothing extra in the data path, requires nothing of the
user, and was already half-ingested. Not chosen: making every pod's traffic
L7-visible (policy coupling), a second proxy layer (cost without coverage),
or eBPF agents (maturity). The `source` column and the honest east-west gap
are where the next vantage point lands when one earns its place.

---

## 4. Collection architecture

What runs where, after this design — **bold** marks what changes:

- **Per node: the OpenTelemetry Collector DaemonSet** (contrib, pinned tag) —
  unchanged pipelines for logs, kubelet/host metrics and OTLP, with one
  addition: **the `volume` metric group on `kubelet_stats`**, which is where
  per-PVC usage comes from. Off-the-shelf, configured not built. It remains
  the only door into the store for logs/metrics/traces.
- **In the operator (leader-elected singletons, all existing runnables):**
  - **the Hubble follower**, extended per §3.2 — request rows, server-side
    filters, loss accounting. This is the one place the design builds
    something, and the case is: no off-the-shelf Hubble → ClickHouse request
    pipeline exists (the collector has no Hubble receiver; Isovalent's
    `hubble-otel` experiment is unmaintained), and attribution needs the
    host → environment map only the operator has. ~Hundreds of lines beside
    code that already speaks both ends.
  - the usage sampler — unchanged (restarts, OOM kills, limits, replicas over
    OTLP; the restart-differencing argument in SCOPE.md stands).
  - **a Warning-event recorder** — a watch on `corev1.Event` (Warning only),
    deduplicated by count, attributed to project/environment via the involved
    object's namespace and labels, written to a new `k8s_events` table. The
    operator already reads these events one at a time for the component
    survey; this makes them a queryable history ("what happened at 03:00")
    instead of an hour-lived mystery. Built rather than deployed because the
    alternative — a second, Deployment-mode collector running `k8s_objects` —
    is a new workload whose output would still need reshaping, while the
    operator is an existing watcher with the attribution knowledge. The
    activity feed (`events` table) is untouched; that is the platform's
    story, this is the cluster's.
  - **the signals evaluator** (§7) — pure functions over the operator's
    informer caches plus a few store queries; no background loop yet.
- **ClickHouse** — single node, operator-owned schema, as today, plus the new
  tables in §5. **Reached over TLS and nothing else** (#382): the operator
  mints a CA through the bundled cert-manager and issues the store a
  certificate for its Service names, and every client above — the agent's
  exporter on the native port, the operator's and the API's queries on the
  HTTP interface — verifies it `verify-full` against that CA, which they can
  because the CA bundle is a ConfigMap the operator publishes into their pods.
  The plaintext listeners are removed from the server rather than left unused,
  so the finding this closes cannot come back as a client quietly reconnecting
  to 8123. It does not depend on `tls.mode`; see the chart README's *How the
  store is reached*.
- **Explicitly not run:** Prometheus or any second metrics stack;
  kube-state-metrics (the operator watches the API server itself); a
  `k8s_cluster`-receiver collector (same reason); per-pod L7 proxying.

On "treat the current implementation as neither foundation nor constraint":
it was evaluated piece by piece against these goals, and most of it survives
on merit — the collector DaemonSet, the label→column enrichment, the
operator-owned DDL, log analytics, the OTLP hand-off to apps. What did not
survive: the follower's discard of method/URL, the flows-only notion of
"traffic" (its numbers misattribute protected previews to the gate and
idling environments to the interceptor — the request pipeline's host
attribution fixes both, and `/metrics/overview` switches source accordingly),
the unfiltered Relay subscription, and the absence of any ingest
self-observation. Nothing is deleted wholesale because nothing deserved it.

---

## 5. Store schema

Existing tables are untouched: `otel_logs`, `otel_traces` (+ id lookup),
the five `otel_metrics_*`, `metrics_5m`, `flows`, `events`. The stock
exporter keeps writing the OTel-shaped tables with `create_schema: false`;
the operator keeps every table's DDL and TTL. New tables follow the house
ordering-key rule — every product query is project-scoped, so keys lead
`(project, environment, …)`.

**`http_requests`** — one row per edge-observed request. Verified DDL
(ClickHouse 25.8; see verification record):

```sql
CREATE TABLE http_requests
(
    Timestamp     DateTime64(9) CODEC(Delta(8), ZSTD(1)),
    project       LowCardinality(String),
    environment   LowCardinality(String),
    host          LowCardinality(String),
    method        LowCardinality(String),
    path          String CODEC(ZSTD(1)),
    route         LowCardinality(String),
    status        UInt16,
    duration_ms   Float64 CODEC(ZSTD(1)),
    protocol      LowCardinality(String),
    source        LowCardinality(String),   -- 'gateway'; future vantage points get their own value
    trace_id      String CODEC(ZSTD(1))     -- the id the request carried, where it carried one (§1)
)
ENGINE = MergeTree
PARTITION BY toDate(Timestamp)
ORDER BY (project, environment, Timestamp)
TTL toDateTime(Timestamp) + toIntervalDay(7)
SETTINGS index_granularity = 8192, ttl_only_drop_parts = 1
```

The operator writes it the way it writes `flows` (JSONEachRow inserts,
batched; batch sizing raised to request volumes). `LowCardinality(route)`
is safe *because* §3.3 bounds the set.

**`http_requests_1m`** and **`http_requests_1h`** — the golden-signal query
targets, `AggregatingMergeTree` fed by two materialized views over the raw
inserts (deliberately both from the raw table; chaining MVs off aggregate
states is where the alias-shadowing class of bug lives):

```sql
CREATE TABLE http_requests_1m
(
    bucket        DateTime,
    project       LowCardinality(String),
    environment   LowCardinality(String),
    host          LowCardinality(String),
    route         LowCardinality(String),
    method        LowCardinality(String),
    status        UInt16,
    requests      AggregateFunction(count),
    duration      AggregateFunction(quantilesTDigest(0.5, 0.95, 0.99), Float64)
)
ENGINE = AggregatingMergeTree
PARTITION BY toDate(bucket)
ORDER BY (project, environment, bucket, host, route, method, status)
TTL bucket + toIntervalDay(30)          -- retentionDays
```

`http_requests_1h` is the same shape, `toStartOfHour`, partitioned by month,
retained 12 × retentionDays for year-scale views. The reading side is
`countMerge` / `countMergeIf(status >= 500)` / `quantilesTDigestMerge` —
all verified against a live server, including per-route p95 and error-rate
in one query over synthetic load.

The **ratios** deliberately stay derived rather than configurable: raw
requests at `min(7, days)`, the 1m rollup at `days`, the 1h rollup at
`12 × days`, where `days` is the requests class's retention. A second knob for
each is a second thing to explain, and these ratios are not the kind of thing
two installations need to disagree about.

What did move is the number they scale. Retention was one knob for every
telemetry table (`observability.clickhouse.retentionDays`) until #140 made it
one *model* of ten classes — see §5.1 below, and docs/COMPLIANCE.md §12 for
the reasoning. That old field is still there and still means what it meant: it
is the default every telemetry class inherits.

**`k8s_events`** — the cluster's Warning events, written by the operator:

```sql
CREATE TABLE k8s_events
(
    timestamp   DateTime64(3, 'UTC'),
    project     LowCardinality(String),   -- '' for platform/cluster objects
    environment LowCardinality(String),
    namespace   LowCardinality(String),
    kind        LowCardinality(String),
    name        String,
    reason      LowCardinality(String),
    message     String,
    count       UInt32,
    node        LowCardinality(String)
)
ENGINE = MergeTree
PARTITION BY toDate(timestamp)
ORDER BY (project, environment, timestamp)
TTL toDateTime(timestamp) + toIntervalDay(30)
```

**`signal_transitions`** — the history of §7's findings, written by the
background evaluation loop (§7, "Detection"):

```sql
CREATE TABLE signal_transitions
(
    timestamp   DateTime64(3, 'UTC'),
    state       LowCardinality(String),   -- 'open' | 'resolved'
    signal      LowCardinality(String),
    version     UInt32,                   -- the rule's own, at the moment of the row
    fingerprint String,
    audience    LowCardinality(String),   -- 'operator' | 'developer' — the delivery
    severity    LowCardinality(String),
    scope       LowCardinality(String),
    project     LowCardinality(String),
    environment LowCardinality(String),
    namespace   LowCardinality(String),
    node        LowCardinality(String),
    name        String,
    title       String,
    detail      String,
    evidence    String,
    since       DateTime64(3, 'UTC'),     -- what the round could prove about its age
    opened_at   DateTime64(3, 'UTC')      -- when this platform first saw it
)
ENGINE = MergeTree
PARTITION BY toDate(timestamp)
ORDER BY (project, environment, fingerprint, audience, timestamp)
TTL toDateTime(timestamp) + toIntervalDay(days) DELETE WHERE state = 'resolved'
```

**A row is keyed on `(fingerprint, audience)`, never on the fingerprint
alone.** The fingerprint is stable for the same condition across evaluations
by design; the audience is *who it was delivered to*, and a developer-audience
finding is delivered twice — to the project and to the operator, since a
developer signal is additive. Those are two deliveries in two vocabularies,
acknowledged and silenced separately, and a key that could not tell them apart
would let a member acking their project's row acknowledge the operator's row
about the same condition.

Nothing is written for the rounds in between: a condition that goes on being
true is not a row per interval. "What is open now" is therefore an argMax per
key — the newest row per `(fingerprint, audience)`, kept when it is an
opening — which is what the API reads and what a restarted operator seeds
itself from.

**An opening row is never rewritten, and that is why `GET /alerts` overlays
the current reading.** `title` and `detail` on an `open` row are what the
condition looked like the instant it fired, which for every rule whose content
is a moving number — `pvc.filling`, `store.disk`, `node.saturated` — is the
least alarming value it ever had. The loop's tracker refreshes each open
episode every round in memory, so the alerts read asks it for the words and
leaves the row alone, dating what it serves (`reading`, `readingAt` — see
[the alerts API](api/alerts.md)). The alternative, a write per round per open
finding, would turn the argMax above into an argMax over a table that grows
with time rather than with change; and the resolving row already carries what
the condition last said, which is the same refresh reaching the history at the
one moment the history is being added to.

Migration honesty: the schema mechanism is `CREATE TABLE IF NOT EXISTS` plus
TTL reconciliation — it never reshapes an existing table. Every table above
is new, so this design needs no migration machinery; the reserved `trace_id`
column exists precisely to avoid needing one later. (Known, pre-existing
debt worth recording: `events`' ordering key `(timestamp)` does not serve
its own per-project read pattern; not worth a migration alone, worth folding
into any future one.)

### 5.1 Retention is per class, not per table

`spec.retention` on the Kitchen singleton says how long each *class* of what
the platform keeps is kept — container logs, build logs, flows, metrics,
traces, requests, cluster events, the signal history, the activity feed and
the audit log — and
`internal/retention` resolves it into the one model everything else reads.
Every field is optional and an absent one inherits: the telemetry classes from
`observability.clickhouse.retentionDays`, the audit class from
`compliance.audit.retentionDays`. An installation that predates the block reads
exactly as it did.

Class and table are not the same thing, and the two places they come apart are
worth knowing:

- **Container logs and build logs share `otel_logs`**, told apart by the
  materialized `source` column. Configure them the same and the table carries
  one TTL and keeps `ttl_only_drop_parts = 1`, so expiry is a metadata drop of
  a whole day-partition. Configure them apart and it carries two conditional
  TTLs and the setting comes off — a part holding both classes is never wholly
  expired, so only-drop-parts would silently expire the shorter class at the
  longer date. Two retentions in one table cost merge time; one costs nothing.
  docs/COMPLIANCE.md §12.2 has the whole of it.
- **A class can span several tables.** The metrics class applies to five point
  types and the rollup; the traces class to the spans and the id lookup; the
  requests class to the raw table and both rollups, scaled by the ratios below.
  The TTL is applied to all of them.
- **The signal history's window applies to half its rows.** A *resolved*
  transition is history and ages out with its class; an *open* one is the
  platform's current knowledge of a condition nobody has fixed, and a
  condition open for longer than the retention window is exactly the row worth
  keeping. So its TTL carries a condition (`DELETE WHERE state = 'resolved'`),
  which costs the table `ttl_only_drop_parts` for the same reason two log
  classes in one table costs it — a part holding one open condition is never
  wholly expired — and the sweep may not delete for it at all, because its one
  exact deletion is dropping a partition whole. The rule the three
  non-sweepable classes share: *the sweep never deletes rows it cannot
  attribute to exactly one class, nor to exactly one fate.* One consequence is
  worth stating rather than discovering: the *opening* row of an episode that
  later resolved outlives the window, because no TTL expression can see the
  row that closed it. It is one row per episode, and it is the price of never
  expiring a condition that is still true.

A daily leader-elected sweep then measures each class against the horizon its
own configuration puts there and records the result in the audit log — how far
back the class actually goes, not merely how far back it is configured to go.
`GET /api/v1/platform/retention` and `kitchen retention` answer from it, and
docs/COMPLIANCE.md §12.4 says why it is a claim about what is *left* rather
than an observation of what was deleted.

**None of it governs ClickHouse's own logs**, and that is deliberate. The
store writes about itself into `system.*_log` tables that Kitchen never reads
and no class here names — and most of them arrive with no TTL at all (three of
the twelve do: `query_log` and `processors_profile_log` at 30 days,
`asynchronous_insert_log` at 3), so on one 24-day-old install they were 88% of
the telemetry volume against 1.68 GiB of everything above. The chart bounds them from `config.d` with fixed
intervals of its own (1 to 14 days, tightening the three it finds and loosening
none; charts/kitchen/README.md, "ClickHouse's own logs"), because how long the platform keeps *your* telemetry and how long the
store keeps its own stack traces are separate questions: tying the second to
the first would mean an installation asking for a year of logs also kept a year
of ClickHouse's. Applying those TTLs makes the server rename each table it
already had, and the operator drops the superseded copies on its next reconcile
of the schema — `status.systemLogs` on the Kitchen singleton says what came
back.

### 5.2 Whether the timestamps mean anything

`spec.observability.clockSync` measures how far each node's clock is from the
operator's own, by comparing the kubelet's node lease `renewTime` — stamped
from the node's clock — with the operator's. Drift beyond
`maxDriftSeconds` (default 5) appears in the component survey as an unhealthy
`clock-sync` entry of kind `Node`, with a message naming the worst node and
what to check.

It is in this document as well as in the compliance one because it is a
property of the telemetry: every query here joins rows stamped on different
machines, and a cluster whose clocks disagree makes the *order* of those rows
wrong without making any single row wrong. The method's limits are real and
stated — it measures disagreement within the cluster rather than agreement with
UTC, and it forgives a renewal period in the past direction — see
docs/COMPLIANCE.md §12.6.

---

## 6. API and dashboard surfaces

The dashboard scopes by project and by audience: four scopes, each with its
own root, and the scope is in the address (docs/UI.md). The surfaces below are
designed to that boundary — project-scoped screens read project-scoped
endpoints, platform-scoped screens read platform-scoped ones — so admission is
one table asked twice rather than a redesign.

### 6.1 For the application developer (project-scoped)

**Environment page additions** (it stays one page; these are new sections and
a new header):

- **Golden-signal header**: four tiles with sparklines — requests/s, error
  rate, p95, and saturation (peak CPU and memory as % of limit) over the
  selected window. Rendered from one call, `GET
  /api/v1/environments/{name}/requests/summary` + the existing metrics
  endpoint.
- **Requests section** — the centrepiece:
  - Charts: traffic, error rate, latency p50/p95/p99 over time
    (`…/requests/series`), with deploy marks from the activity feed.
  - **Route table** (`…/requests/routes`): one row per route template —
    requests, error %, p50/p95/p99, sortable, window-scoped. Clicking a route
    filters the charts and the request list to it. This is the per-path
    breakdown the goals ask for, and it works because §3.3 made routes finite.
  - **Health checks are not traffic**: every read in this section drops the
    rows whose route is the health check the project declared
    (`spec.runtime.health.path`), and says so beside the numbers — a probe
    every ten seconds is thousands of requests a day the application never had,
    and on the route table it is usually the busiest row an idle environment
    has. It is a predicate on the read rather than a filter at ingest, so
    `?health=include` puts them back and a listing filtered to the health route
    still answers.
  - **A hostname the platform is not publishing yet is not this environment's
    traffic either**: a custom domain joins the environment's route when it is
    verified and is answered on only once the gateway accepts that route, and
    requests arriving in between are answered by the edge itself — which is
    most of what an ACME HTTP-01 retry loop sends while the certificate is
    outstanding. The same shape as the health checks: a predicate on the read
    keyed on the Domain's `RouteProgrammed` condition — for the hostnames the
    environment's route carries, since those are the only ones whose traffic
    was ever filed under it — the hostnames named in every answer, and
    `?pending=include` to put them back. Nothing stored says which side
    answered a request, so the exclusion is by hostname and never by a
    judgement about a row (#574).
  - **Request list** (`…/requests`, filterable by route/status class/method,
    SSE live tail exactly like logs): recent requests with time, method,
    path (raw), status, duration. A failing request expands to the
    correlated view: log lines from the same environment in a ±30s window
    (one click pre-fills the existing log query), and — when the app is
    instrumented — its trace link via `trace_id`.
- **Diagnostics strip**, at the top of the page when any environment-scoped
  signal (§7) is firing: *"2 problems: crash-looping (12 restarts in 30m),
  memory at 96% of limit"* — each linking to its evidence. Backed by
  `GET /api/v1/environments/{name}/signals`.
- **Crash report** (`GET /api/v1/environments/{name}/diagnostics`): when a
  container has terminated abnormally, one assembled view — exit code and
  reason (OOMKilled vs. crash), restart trajectory, **the last log lines
  before the termination instant**, the memory series leading up to it, the
  related Warning events, and edge requests in the failure window. This is
  "troubleshooting is reading rather than hunting" made concrete: everything
  the platform knows about the crash, on one screen, assembled by the API
  rather than by the person.
- Non-HTTP environments: §3.4's honest degrade.

**Project page**: per-environment mini-cards (sparkline, error %, p95,
health), so a project owner sees all previews and production at a glance.
`/metrics/overview`'s per-project traffic numbers switch source to
`http_requests_1m` (correcting the gate/interceptor misattribution).

The log analytics screen stays the log surface — search bar, histogram,
facets, patterns, saved queries — and gains nothing but a route from request
rows into it (the correlated-logs click above). It is a project's screen at
`/projects/:name/observability` since #469, with traffic and traces as two
more tabs of it.

Since #470 all four tabs are narrowed by a **process filter** — the project's
own processes, with `web` for the published one — which the store answers
directly: `process` is a column of the log table, and it is *empty* for the web
process's lines, so narrowing to `web` is `-process:*` rather than a name. The
Logs tab carries a Process column for the same reason: a unit of five workloads
was otherwise one interleaved stream.

A process nothing addresses gets §3.4's answer rather than four empty charts:
the Traffic and Traces tabs say `no route: addressed only from web` — or the
equivalent sentence for a worker, a scheduled job or a deploy task — and point
at the logs, which are what that workload actually has.

### 6.2 For the operator (the Platform scope)

The **Platform** scope, `/platform/…`, which the switcher offers to an account
the policy table admits and which is where an operator lands on sign-in:

- **Overview** — the platform's front page: a health strip (nodes N/N,
  components M/M, ingest, store, edge, certificates, builds — each green or
  naming its problem) and the **problems list**: every currently-firing
  signal from §7, ordered by severity, each with its evidence link. This
  screen *is* the future inbox, minus acknowledgement:
  `GET /api/v1/platform/signals` reads `signal_transitions` where the
  background loop is running and evaluates on view where it is not. Same
  screen, same data shape, either way.
- **Nodes** — per node: conditions (Ready, pressure), CPU/load/memory/disk
  series, filesystem fill with a "full in ~N days" projection, pod count,
  and **telemetry freshness** — when the store last received anything from
  this node's collector. A node whose collector is dead or was never
  admitted looks *clean* everywhere else; this column is where it looks
  broken.
- **Workloads** — every pod on the platform (applications and platform
  components alike): restarts, OOM kills, phase, pending-with-reason,
  admission refusals surfaced from Warning events. The component survey's
  trick — "no pods at all is the worst symptom" — applied cluster-wide.
- **Edge** — cross-project traffic: platform requests/s and error rate, top
  routes and hosts by traffic and by error rate, latency leaders, the
  unrouted-host bucket, Gateway/listener status, cloudflared health, and the
  certificate table (wildcard + per-domain: issuer state, renewal state,
  days to expiry, last ACME error verbatim).
- **Storage** — PVCs with usage (from the new volume stats) and their
  workloads; the store's own health: disk used vs. PVC size, parts, ingest
  rows/s, per-table bytes (already computed today), TTL horizon; flow-stream
  loss counters (§3.2).
- **Events** — the `k8s_events` explorer: window, facets on
  reason/kind/namespace/node, full-text over messages, deep links from every
  other screen ("show me this pod's events").
- **Builds** — the existing builds list plus queue state: waiting builds and
  wait times against the concurrency limit.

`GET /api/v1/status` grows into `GET /api/v1/platform/*` endpoints backing
these (nodes, workloads, edge, storage, events, signals, ingest), all
reading informer caches and the store — no new watch on the request path.

---

## 7. The operator's signal catalogue

The model first, because it is what makes "screens now, alerting later" a
promise instead of a hope:

- A **signal** is a named, versioned rule in Go: `Evaluate(snapshot) →
  []Finding`, where the snapshot is the operator's informer caches plus
  store queries. Pure — no side effects, no state.
- A **finding** is `{signal id, severity, scope (platform | project/env |
  node | domain | …), fingerprint, title, detail, since, evidence link}`.
  The **fingerprint** is stable for the same underlying condition across
  evaluations (e.g. `workload.crashloop/shop/pr-41/web`), which is what
  makes findings diffable.
- Evaluated on request when a screen asks — and, where the background loop is
  running, read back from what it recorded. Both answers are the same shape.

### Detection

The loop landed with **zero change to the model above**, which was the claim
this design made and is worth recording as kept: `Evaluate(snapshot) →
[]Finding` is unchanged and still pure, the fingerprint is unchanged, and the
new code is the caller.

- **The loop** (`internal/detection`) runs in the operator's process as a
  leader-elected Runnable, beside the retention sweep and the event recorder.
  Every `spec.observability.signals.intervalSeconds` (60 by default) it
  gathers one snapshot, evaluates the catalogue, diffs the round against the
  previous one and writes what changed. Two replicas each recording that the
  same condition opened would read as two conditions, which is why it is
  leader-elected like every other sweep here.
- **The diff** (`signals.Tracker`) is as pure as the rules: previous round in,
  next round in, transitions out. Three rules decide it — a key that is new
  opened, a key that has gone resolved, and a key whose *rule could not be
  evaluated this round did neither*. That last one is the whole of why a store
  outage does not resolve thirty conditions at once: an unevaluable rule
  answers with an `unknown` finding, which is not a condition, and its
  conditions are carried forward.
- **The seed.** A loop that has just started — a restart, or a replica that
  has won the lease — reads back what the table says is open before its first
  round, so it announces what changed while it was not looking rather than
  re-announcing everything. A seed that cannot be read is a round that does
  not happen.
- **The read back.** `GET /platform/signals` and
  `GET /environments/{name}/signals` answer from the recorded round where
  there is one that is current — `status.signals.lastEvaluated` within three
  intervals, and a store that answers — and evaluate on request otherwise.
  The answers carry `source` so a reader can tell which they got. The fallback
  is not transitional: it is what makes the loop safe to switch off and safe
  to be behind, since an empty problems list is the strongest claim this
  platform makes.
- What is *not* built here is delivery. The inbox, acknowledgement, silences
  and routing to Slack/email are #471 and #472, and they read this table
  rather than adding to it — the loop is its only writer.

The catalogue, v1 — each row names what it is computed from. Audience "dev"
means it also surfaces on the environment's diagnostics strip.

**Workloads** (dev + operator)

| Signal | Fires when | Computed from |
|---|---|---|
| `workload.crashloop` | container in CrashLoopBackOff, or restart delta over threshold in window | pod status (API) + `metrics_5m.restarted` |
| `workload.oomkilled` | OOM kills in window | `metrics_5m.oomKills` |
| `workload.near-memory-limit` | working set ≥ 90% of limit sustained | `metrics_5m` vs. limit gauge — *the OOM kill, before it happens* |
| `workload.at-cpu-limit` | usage pinned at limit sustained (throttling proxy) | `metrics_5m` vs. limit gauge |
| `workload.imagepull` | ImagePullBackOff / ErrImagePull | pod status (API) |
| `workload.unschedulable` | pod Pending with PodScheduled=False, with the scheduler's reason | pod conditions (API) |
| `workload.admission-refused` | a Deployment, StatefulSet, DaemonSet or platform-created Job wants pods, has none, FailedCreate Warning names why | workloads + Jobs + `k8s_events` — the survey's PodSecurity lesson, applied to app namespaces; a build's Job is `build.stalled`'s |
| `workload.notready` | available < desired beyond grace period | workload status (API) |
| `env.error-rate` | 5xx ratio over threshold vs. trailing baseline | `http_requests_1m` |
| `env.latency-regressed` | p95 sustained above trailing baseline | `http_requests_1m` |
| `env.traffic-vanished` | requests/s ≈ 0 where the trailing window had traffic | `http_requests_1m` |
| `env.no-backend` | edge serving 502/503 for an environment with zero ready pods | `http_requests_1m` + workload status |

**Nodes and capacity** (operator)

| Signal | Fires when | Computed from |
|---|---|---|
| `node.notready` | NodeReady false | node conditions (API) |
| `node.pressure` | Memory/Disk/PID pressure condition | node conditions (API) |
| `node.saturated` | CPU or memory ≥ 90% sustained | `host_metrics` |
| `node.disk-filling` | filesystem projected full within N days (linear fit) | `host_metrics` filesystem series |
| `node.silent` | node exists in the API but no telemetry rows for 10m | store freshness vs. node list — catches dead collectors *and* the namespace-PodSecurity failure, which is otherwise invisible |
| `cluster.overcommitted` | scheduled requests exceed allocatable minus one node | node allocatable + pod requests (API) — "the next node loss cannot be rescheduled" |

**Storage** (operator)

| Signal | Fires when | Computed from |
|---|---|---|
| `pvc.pending` | PVC unbound — message names the default-StorageClass suspect, the classic first-install hang | PVC status (API) |
| `pvc.filling` | volume ≥ 85% used | `kubelet_stats` volume group (new) |
| `volume.attach-failed` | FailedAttachVolume / FailedMount warnings | `k8s_events` — the CSI-misbehaving detector |
| `store.disk` | the store's data volume past threshold, as the kubelet measures it (`system.parts` is the share of it that is telemetry, not the fill) | volume stats + `system.parts` |
| `platform.volume-filling` | one of the platform's own volumes other than the store's — the registry's, the accounts database's, the object store's — ≥ 76.5% used (warning) or ≥ 85% (critical), naming what stops when it is full and how to grow it. It warns earlier than `pvc.filling` because these volumes are written in bursts: the bundled registry refused pushes with ENOSPC at a reading of 85%. For the registry it also names the largest repositories on the volume, so whoever reads it knows whose builds to look at | volume stats + `status.storage.volumes` on the Kitchen singleton; the largest repositories from `status.registryVolume.largest` |
| `registry.gc-failing` | the bundled registry's garbage collector failed on its latest run for one or more repositories (critical), naming them and the registry's error, and saying what the reserve on the registry's volume has already done: still held (and about to be released, when the failure is a full disk), released and failed again since (so the reserve is spent: grow the volume, then keep fewer releases), or not kept at all. A failure for lack of space no later than the reserve's last release (or, while it is held, its last creation) is one the keeper already answered — the collector's next run has the room — and raises nothing. Clears once every failing repository's next collection succeeds | `status.registryVolume.gc` on the Kitchen singleton, which the operator copies from the registry keeper — the sidecar that reads the collector's outcome out of zot's log |
| `store.ingest-stalled` | newest row in `otel_logs` older than N minutes while pods run | store |
| `ingest.flows-lost` | Relay reported lost events / follower reconnects with gaps | follower's own accounting (§3.2) |

**Edge and certificates** (operator)

| Signal | Fires when | Computed from |
|---|---|---|
| `gateway.unprogrammed` | Gateway Programmed=False (AddressNotAssigned et al.) | Gateway status (API; today a condition, now with evidence) |
| `route.rejected` | any HTTPRoute unaccepted / refs unresolved | route status (API) |
| `dns.mismatch` | a sampled `*.baseDomain` name resolves to none of the addresses the platform is reached at, or resolves to nothing at all | active resolution by the operator — cheap, and catches the "everything green, nothing reachable" install. The addresses are `spec.ingress.publicAddresses` where it is set, and otherwise the Gateway's own address *if the internet could reach it*: a Gateway programmed with an RFC1918 address is a router forwarding to it, and a public record naming `10.0.10.240` would be the fault rather than the fix. With no routable address to compare against, a name that resolves nowhere is still reported and a name that resolves somewhere is not judged |
| `cert.expiring` | certificate inside 21 days with renewal not progressing; ACME order error attached verbatim | cert-manager objects (unstructured, as the operator already addresses them) |
| `tunnel.down` | cloudflared unavailable or flapping | Deployment status + restarts |
| `edge.unrouted-hosts` | sustained requests for hosts no HTTPRoute publishes | `http_requests` unrouted bucket, minus every hostname the routes publish — the platform's own surfaces are unattributed, not unpublished |

**Builds** (dev + operator)

| Signal | Fires when | Computed from |
|---|---|---|
| `build.queue-backed-up` | builds queued longer than N × median build time | Build CRs + activity feed |
| `build.pod-pending` | build job pod unschedulable | job/pod status (API) |
| `build.stalled` | a running build's job has never created a pod — admission, quota, anything the job controller retries forever | the `Stalled` condition the build reconciler writes, whose message carries the Job's newest warning event |
| `build.failing-repeatedly` | N consecutive failures in one project | Build CRs |
| `release.image-missing` | an environment runs a release whose image the registry prune pass did not find in the bundled registry — nothing has failed yet, and the next pod that has to pull it will. Deploying a newer commit, or rolling back to a release whose image is still there, recovers it. So does rebuilding the commit, for the environment that build deploys to — its pull request's preview, or the project's first target, directly or through a promotion where that sets requirements; a later stage takes the rebuilt release by promotion. Left out of `platform.correlated`: its findings share one cause, the registry, and one date, the pass | `status.registryPrune.missing` on the Kitchen singleton, which the pass writes from the registry it just read |

**Cross-project — the platform-cause detectors** (operator)

| Signal | Fires when | Computed from |
|---|---|---|
| `platform.latency-correlated` | p95 rising in as many projects at once as the policy calls a correlation | `http_requests_1m` across projects — several projects degrading together is a platform problem wearing project costumes |
| `platform.error-correlated` | 5xx rising in as many projects at once | same |
| `platform.correlated` | *any other* rule in this catalogue firing across that many projects whose starts are known and inside the correlation window | the round itself plus `signal_transitions`, evaluated in a second pass — see below |
| `platform.component-unhealthy` | the existing component survey, folded into the same feed | Kitchen status |

#### The confidence ladder

The operator's question is not "which projects are unhealthy", it is **"is this
one problem"**. All three cross-project detectors answer it at the highest
confidence the snapshot allows, and the finding says which rung that was:

1. **Coincidence** — time only. Enough projects began failing inside the
   correlation window, and the finding states what it does *not* know: no
   shared node, no shared dependency, no change of ours.
2. **Shared dependency** — the affected set intersected against node
   placement, the StorageClass underneath, the Gateway in front, and the
   resource they all attach. It names the intersection, never a culprit, and
   only where the intersection is exactly one thing across the *whole* set: a
   dependency two of three projects share explains two of three failures,
   which is a weaker sentence than this rung makes.
3. **Shared change** — the same, joined against the platform's own timeline,
   which is `PlatformUpdate`, `AddonUpgrade`, the cluster's node and Gateway
   events, and the privileged half of the audit log. The only rung that can
   offer an action on the cause rather than on the symptom. A change *after*
   the failures began is not on it: a ladder that ignored the direction of
   time would raise every correlation during a rollout to its top rung.

**A correlation is never withheld for being unexplained.** *Everything blipped
at 04:05 for two minutes and nothing explains it* is among the most valuable
lines an operator can be handed, precisely because nobody was awake for it.

Three things bound what it may claim, and each is a way the row would otherwise
be louder or surer than the evidence:

- **It is never louder than what it folds.** The correlation's severity is the
  worst of the conditions underneath it and its tier follows — critical pages,
  anything milder is a ticket. Three volumes past 85% is a warning about three
  volumes; raising it would page about a condition no part of which was worth
  paging about, and the project rows fold into it, so the screen would lose
  three warnings to gain one page. A rule may lower its declared tier for one
  finding this way and never raise it.
- **A condition with no known start is not coincident with anything.** Most
  rules leave `since` to the registry, which stamps the round's own instant, so
  a round's findings share one timestamp; reading that as evidence would make
  three volumes that began filling in March, June and September "firing at
  once". The start comes from the recorded history — when the platform first
  saw the condition, which is what #473 built — and where there is none, the
  finding is left out. The background loop answers it from the tracker it
  already holds rather than from the store, so the clock costs a round
  nothing; a screen evaluating on request reads it back instead.
- **Rung 2 says nothing about a cluster of one.** On a single-node cluster
  every project shares the only node, and on a single-StorageClass cluster
  every claim is on the only class — the ordinary shape, and the homelab
  preset's own. Naming either describes the installation rather than the
  incident, so each is reported only where the cluster has more than one, which
  is the rule the Gateway leg already followed.

And rung 1's sentence is a claim about what was *checked*, in two ways. Where
the reads behind the rungs failed — the history included, which is the one rung
1's own count depends on — it names them rather than saying nothing explains
it, the same ethic as a rule that could not be evaluated. An input that does
not arise is not a blind spot: an installation that keeps no audit log has none
to correlate against and is not asked. And it names the span it *searched* for
a change, which is the narrower of the correlation window and the hour the
timeline is gathered over — quoting either alone would claim a stretch it never
looked at.

The tier a condition is recorded at is the rule's, never the installation's:
what a policy does with a page is applied when the row is *read*, so turning
paging back on re-reads every condition already open rather than only the ones
that break next. There are two readers and the policy is applied at both — the
alerts feed the screens render, and the outbound `signal.firing` subscription,
where it decides the tier a `minTier` floor is compared against as well as the
one the payload publishes. A policy that reached only the screens would be an
installation that had switched paging off and still paged.

`platform.correlated` is rung 1 widened past HTTP. It reads the round rather
than the estate — the one rule in the catalogue whose subject is the
catalogue's own output — so every rule is correlatable without any of them
knowing it exists, and it leaves the two dimensions the traffic detectors
already cover alone rather than putting two rows on one screen for one
incident. It groups by the *condition*, never by the project set: which
projects are caught up changes minute to minute as traffic and pods move, and
a fingerprint that listed them would resolve and reopen every evaluation.

**Continuity — the one rule whose number is not ours** (dev + operator)

| Signal | Fires when | Computed from |
|---|---|---|
| `env.rto-at-risk` | an environment is serving nothing and has spent half its declared RTO; critical once it is past | workload status (API) + the designation on the Project and the Environment |

Thresholds are constants with taste rather than user configuration, with two
exceptions, and both are exceptions for the same reason: the number is not the
platform's to have an opinion about.

**The clock is policy, and it is the operator's** (issue #472). Six numbers —
how many projects make a correlation, the window they must fall inside, how
long a failure may run unacknowledged before it escalates, how many of those
windows before it becomes a posture line, the longest silence a member may
set, and whether this installation pages at all — are configurable through
`GET`/`PATCH /platform/policy`, with three presets whose `balanced` values are
the constants exactly. §9 recorded this trade-off as *"code, until the alerting
era forces the question with real requirements"*, and the homelab installation
supplied the requirement: a threshold of three correlated projects is a
threshold a three-project estate never reaches, so the detector reads there as
health and nowhere else as noise. The set is deliberately bounded and named —
which signals exist, what they compute and their base tier stay code — and
**every finding records the thresholds it was evaluated against**, so
`v1 @ correlatedProjects=2` and `v1 @ correlatedProjects=3` stay
distinguishable after the fact. That provenance is what makes a compliance
posture able to say what this installation's numbers were at the time.

The policy is installation-wide and applies to every project. #472 also asks
that a project be able to *tighten* its own thresholds and never loosen them —
which would make these values a floor rather than the whole answer — and that
half is not built; it is #519.

**`env.rto-at-risk` is the other exception, and it is a different kind of
number entirely.** A recovery time objective is not a
threshold anybody on this side of the API should have an opinion about: the
institution sets it, on the Project or the Environment (issue #141), and the
platform's job is to hold the estate to it. Change the RTO and you have
changed when the pager goes off — two environments with the same outage and
different objectives get different answers, which is the difference between a
tolerance that drives alerting and one that decorates a screen. Half is where
it warns, because half of a tolerance is the last moment at which acting still
leaves as long as has already been lost; waiting for the breach would be a
notification that arrives when the only remaining decision is what to tell the
regulator.

It deliberately does not suppress `workload.notready`, which reads the same
condition. They are two different statements — "the pods are gone" and "you
have spent 80% of the time you have" — and an operator holding a
fifteen-minute objective wants the second one at minute eight rather than the
first one at minute ten. An environment idled to zero by scale-to-zero wants
no pods and is not an outage; the rule reads *desired*, so it never fires on a
parked environment.

**Criticality is the other half, applied once over the whole round.** A
warning about an environment designated `critical` is raised to a critical
finding, in `Registry.Evaluate` rather than in thirty-odd rules — a
designation honoured by some rules and forgotten by the rest would be worse
than one honoured by none. It moves no rule's version (no rule's meaning
changed) and no fingerprint, so a condition that opened as a warning and
escalated when somebody designated the environment stays the same condition.
`important` escalates nothing, on purpose: if the middle rung escalated too
there would be nothing left at warning, and a list where everything is
critical is a list nobody reads.

### Tiers, and what each audience is meant to do

The audience says *who sees a finding* and nothing about what either of them is
meant to do with it, which is not enough: a node going NotReady is the
operator's to act on now and not even a word a developer has, and a failed
dependency install is the developer's to fix and a data point about queue load
for the operator. So every rule declares a **tier per audience** (#471), and
`Signal.Validate` refuses one that leaves out an audience it is delivered to or
describes one it never reaches.

- **page** — act now: urgent, actionable *by this reader*, and user-visible.
- **ticket** — act in hours: a fix is owed and nobody needs waking.
- **log** — a data point. It appears on the list it belongs to and notifies
  nobody, which is what makes it a tier rather than an absence: the operator
  still wants to be able to read that a tenant's build failed, without hearing
  about it.

The dashboard does not use the word *page*. There is a delivery mechanism and
nothing in it wakes anybody, so the screens order themselves by the three tiers
— which is where their value is — and the top one is named **Act now** until
something behind it actually pages.

The tier is a **classification, not a workflow state**. It stays true whether
the ticket that comes out of it lives in Kitchen, in GitLab or nowhere, which
is the constraint that keeps a later hand-off to an external ticket system
additive rather than a rewrite.

| Signal | Developer | Operator |
|---|---|---|
| `build.failing-repeatedly` | ticket | log |
| `build.pod-pending` | ticket | ticket |
| `build.queue-backed-up` | ticket | page |
| `build.stalled` | ticket | ticket |
| `cert.expiring` | — | ticket |
| `cluster.overcommitted` | — | ticket |
| `dns.mismatch` | — | ticket |
| `edge.unrouted-hosts` | — | log |
| `env.error-rate` | page | ticket |
| `env.latency-regressed` | ticket | log |
| `env.no-backend` | page | ticket |
| `env.rto-at-risk` | page | ticket |
| `env.traffic-vanished` | ticket | log |
| `gateway.unprogrammed` | — | page |
| `ingest.flows-lost` | — | log |
| `node.disk-filling` | — | ticket |
| `node.notready` | — | page |
| `node.pressure` | — | ticket |
| `node.saturated` | — | ticket |
| `node.silent` | — | ticket |
| `platform.component-unhealthy` | — | page |
| `platform.error-correlated` | — | page |
| `platform.latency-correlated` | — | page |
| `platform.volume-filling` | — | ticket |
| `pvc.filling` | ticket | ticket |
| `pvc.pending` | — | ticket |
| `registry.gc-failing` | — | ticket |
| `release.image-missing` | ticket | ticket |
| `route.rejected` | page | ticket |
| `store.disk` | — | ticket |
| `store.ingest-stalled` | — | ticket |
| `tunnel.down` | — | page |
| `volume.attach-failed` | — | ticket |
| `workload.admission-refused` | page | ticket |
| `workload.at-cpu-limit` | ticket | log |
| `workload.crashloop` | page | ticket |
| `workload.imagepull` | page | ticket |
| `workload.near-memory-limit` | ticket | log |
| `workload.notready` | page | ticket |
| `workload.oomkilled` | ticket | log |
| `workload.unschedulable` | page | ticket |

A dash is an audience the rule does not reach, which is not a decision anybody
declined to make: `AudienceDeveloper` is additive, so an operator-audience rule
has no developer delivery for a tier to describe.

**What moves a row off its declared tier is what people do and what the clock
does**, computed rather than stored: mitigation lowers it (a condition somebody
is acting on is a ticket for its owner and a log for everybody else), a silence
lowers the delivery it names to a log and never the other audience's, and
escalation raises the *operator* — an unacknowledged owner-tier condition past
an hour repeats and adds the operator as a ticket, and past four of them
becomes an untended-incident line on the compliance posture. Nothing is more
broken at hour four than at hour one, so escalation changes the audience rather
than the colour. The base tier is code, versioned with the catalogue; the clock
is what #472 makes policy. [docs/api/alerts.md](api/alerts.md) is the whole of
the surface.

### What an RPO would take

Nothing fires on a declared RPO, and nothing is going to be made to. Measuring
a recovery *point* needs a recovery point to measure against — the age of the
newest restorable copy of the data — and the platform observes none: no
provider it ships declares one, and a `ResourceClaim`'s status has no field
that could carry one honestly. A rule that "checked" the RPO today would be a
rule that always passes, which is worse than no rule, because it would read as
evidence.

What would close it is small and is on the provider side of the resource
contract (docs/CRDS.md): a provisioner declaring a recovery point on the
claim's status, the way it already declares provenance and residency. With
that, `claim.rpo-at-risk` is the same shape as the rule above — the declared
objective against an observed number — and would land without any of this
moving. Until then the RPO is carried, mapped in `GET /compliance/criticality`
and reachable by a policy bundle, and the documentation says plainly that it
alerts on nothing.

---

## 8. Staged delivery

Each stage ships something usable alone; later stages never rework earlier
ones. (This staging exists to decompose implementation into independent
work packages, not as a multi-quarter roadmap.)

- **Stage 0 — prove the vantage point.** A CI job that installs Cilium (the
  pinned `CILIUM_VERSION`, `gatewayAPI.enabled=true`, Hubble + Relay) in
  kind, routes a request through a Gateway, and asserts an L7 `RESPONSE`
  flow with method, URL, status and non-zero `latency_ns` arrives at Relay
  with no CiliumNetworkPolicy present. This closes the one unverified fact
  (verification record) — and gives Kitchen what it currently lacks anyway:
  CI that exercises the flow pipeline at all. Also: measure and document
  `hubble.eventBufferCapacity` guidance for the prerequisites.
- **Stage 1 — the request pipeline.** `http_requests` (+ rollups) DDL in the
  schema package; follower extension (filters, templating, host attribution,
  loss accounting); `/metrics/overview` switched to it. Ships: correct
  platform traffic numbers, queryable raw requests.
- **Stage 2 — the developer surface.** The requests endpoints and the
  environment page: golden header, charts, route table, request list with
  live tail, correlated-logs click-through. Ships: goal 1's core screen.
- **Stage 3 — reading instead of hunting.** `k8s_events` table + recorder;
  volume metric group; diagnostics + crash report endpoints and UI;
  environment signals strip. Ships: the crash-forensics experience.
- **Stage 4 — the operator estate.** Signals package + catalogue v1;
  platform endpoints; Overview, Nodes, Workloads, Edge, Storage, Events
  screens. Ships: goal 2's screens-and-derived-signals scope, complete.
- **Stage 5 — detection and delivery.** *Detection is built* (#473): the
  background evaluation loop, the diff, and `signal_transitions`, with the two
  signals endpoints reading it where it is current. *Delivery is built* (#471):
  a tier per audience on every rule, `signal_mitigations` beside the history,
  the acknowledgement/silence/claim routes and the two alerts screens, the
  escalation clock and the untended-incident line, and `signal.firing` on the
  outbound subscription with a tier filter. Both are readers and writers of
  that table and of the key it is written under; the model above did not move
  for either. What remains is #472 — the thresholds and windows as policy —
  and correlation.

Stages 1–4 decompose further along package seams (schema / follower / API /
UI per stage), which is how the work parallelises across implementers.

---

## 9. Open questions, and trade-offs deliberately taken

Settled by choosing a side, with the reason:

- **Raw request rows vs. aggregates only** — raw, 7 days. The failing
  request itself is the product ("hand them everything"); measured at ~10
  B/row it is the cheapest table in the store.
- **Normalise paths in Go vs. in SQL** — Go. The route budget is stateful
  per environment; the store must never see the unbounded set.
- **Extend the follower vs. a new component** — extend. It already holds the
  Relay connection, the leader election, and sits beside the host map.
- **`http_requests` vs. widening `flows`** — a new table. Flows model edges
  for the service map; requests model the product surface. Their keys,
  attributions and retentions differ; forcing one shape onto both is how
  the gate-misattribution bug happened.
- **One retention knob with derived ratios vs. per-kind knobs** — one knob,
  per the schema package's own precedent. *(Revisited by #140: the ratios are
  still derived, and the one knob became one model of ten classes, because
  "how long do you keep container logs" is a question asked per class and not
  per table. §5.1.)*
- **Kubernetes events via the operator vs. a second collector** — operator
  (§4). The activity feed stays separate and untouched.
- **Signals as versioned code vs. user-configurable rules** — code, until
  the alerting era forces the question with real requirements. *(Answered by
  #472: the homelab installation is that requirement. The catalogue is still
  code — which signals exist, what they compute, their base tier — and a
  bounded, named set of six numbers became the operator's, on
  `/platform/policy`. What keeps `Signal.Version` meaning something is that a
  finding now records the values it was evaluated against; see §7.)*

Flagged rather than guessed. **Stage 0's job has since run, and answered all
five** — the readings are in the verification record; each is summarised here
beside the question it settles, because the question is why the answer matters:

- **Does the Gateway's Envoy emit L7 flows with populated latency on a
  stock cluster?** The design's one load-bearing unverified fact.
  **Answered: yes**, with method, URL, status and non-zero latency, against a
  cluster carrying no CiliumNetworkPolicy at all. `CiliumGatewayClassConfig`'s
  access logs stay the named fallback (§3.1b) and are not needed.
- **gRPC status and header capture** — whether Hubble's header list can
  carry `grpc-status` without unacceptable cardinality/privacy cost.
  **Half answered**: `Grpc-Status` is obtainable, so the remaining question is
  the cost of keeping headers, which is a decision rather than an unknown.
  gRPC error honesty stays a screen footnote (§3.4) until it is taken.
- **Trace context at the edge** — whether Cilium populates `trace_context`
  from an incoming `traceparent`. **Answered: yes**, the id the request
  carried arrives on the flow, so `trace_id` is filled at the edge rather
  than only by joining spans. The reserved column needed no migration, which
  is what reserving it was for.
- **Requests Envoy answers itself** (upstream timeout → 504, no backend →
  503). **Answered**: they are recorded like any other response — a dead
  backend produced a real 503 flow — so `env.no-backend` reads off request
  rows rather than needing the upstream-facing half.
- **Hubble loss under sustained high rate.** **Measured**: the 4095-event
  default buffer held about ten minutes of history at 6.6 flows/s, and the
  window shrinks in proportion to traffic. The accounting (§3.2) makes loss
  visible when it happens; raising `hubble.eventBufferCapacity` before
  driving real load is the cheaper move, and the chart README says so.

---

## Appendix — verification record

Established empirically during this design, against ClickHouse **25.8.30.16**
in Docker:

- The full §5 DDL applies cleanly: `http_requests`, both rollup tables, both
  materialized views, TTLs included.
- The read side works as designed: `countMerge`, `countMergeIf(status ≥
  500)`, and `quantilesTDigestMerge` over the 1m rollup return per-route
  traffic, error-rate and p95 in one query.
- Cost measurements over 500 000 synthetic request rows: raw table 4.63 MiB
  compressed (≈ 9.7 bytes/row, 3.8× compression), 1m rollup 484 rows /
  714 KiB, 1h rollup 12 rows. The basis for §3.2's cost claim.

Established during **implementation**, and worth recording because both
corrected an assumption this document made. Each was found by running the
pinned collector image against a real ClickHouse and reading the tables,
rather than by reading its documentation:

- **The utilisation metrics do not exist by default.**
  `system.cpu.utilization`, `system.memory.utilization` and
  `system.filesystem.utilization` are all disabled in the pinned contrib
  build. A reader that asks for them finds nothing — and `node.saturated`
  would have reported healthy nodes forever. Utilisation is derived instead:
  CPU from the idle fraction of `system.cpu.time` across the bucket, memory
  from `used` over the sum of the states, fill from `used/(used+free)`.
- **`system.filesystem.usage` has a third state, `reserved`**, and it is
  large: on the measurement host, 16.4 GB used, 23.3 GB free and 230 GB
  reserved. Counting it as capacity renders a disk that is 41% full as 7%
  full — the one direction of error `node.disk-filling` cannot afford. It is
  excluded, so capacity means what a writer can actually use.
- Two smaller ones: there is no `k8s.volume.used` metric at all (naming it
  makes the collector refuse to start, so used is `capacity − available`),
  and a claim is told apart from the projected-token mounts every pod carries
  by its *claim name* attribute — the volume-type attribute comes back empty
  for both.

Also established in implementation, against ClickHouse **26.3**: the rollup
reads answer only windows snapped to the rollup's own resolution (an
unsnapped hourly read of a window starting at 12:34 matches no bucket and
reports real traffic as zero), and `quantilesTDigestMerge` over an empty
window returns `nan`, which parses and then makes `json.Marshal` refuse the
response.

Established from documentation, source and proto definitions (not
re-verified live): the Hubble flow proto's `Layer7{type, latency_ns,
HTTP{code, method, url, protocol, headers}}` shape and `LostEvent`
reporting (cilium/cilium `api/v1/flow`, the version the operator already
vendors — the existing follower ingests these fields' subset today);
Cilium's agent↔Envoy access-log socket and L7-visibility mechanism (Cilium
Envoy/observability docs); Hubble's default event buffer (4095) and
`redact.http.urlQuery` option; OBI/Beyla's pre-1.0 status.

**Settled by stage 0's CI job**, on kind with the pinned Cilium, Hubble and
Hubble Relay, and asserted against a cluster the job checks is carrying no
CiliumNetworkPolicy, no clusterwide policy and no NetworkPolicy:

- L7 `RESPONSE` flows arrive for Gateway traffic with method, URL, status and
  non-zero latency. This is the fact the whole design rests on.
- `trace_context.parent.trace_id` is the id the request carried
  (`4bf92f35…4736` sent, the same read back), so `trace_id` is filled at the
  edge.
- Envoy's self-generated answers are ordinary responses: a route with a dead
  backend produced a `503` at 112µs.
- Headers are populated and include `Grpc-Status`, so capturing it is a cost
  decision rather than an open capability question.
- The 4095-event ring buffer held 868 flows at 6.6 flows/s — about ten
  minutes of history, shrinking in proportion to traffic. No lost-event
  notices in the window.

What follows is why that job did not exist when this was written, and stands
as the record of the gap it closed. Not verifiable in the design-time sandbox:
that Gateway API traffic emits L7 HTTP flows *without any CiliumNetworkPolicy*. Kitchen's CI
never installs Cilium (the kind job's Gateway is deliberately never
programmed), so there was no existing harness; a from-scratch kind + Cilium
cluster could not run in the design-time sandbox (its kernel exposes only
cgroup v1 to containers, which current kind node images and Cilium's
kube-proxy replacement both refuse). The experiment script exists and is the
seed of stage 0's CI job. Circumstantial support meanwhile: Cilium documents
L7 flow records for all proxied traffic and assigns Gateway traffic the
`ingress` identity through that same proxy, and the existing traffic view's
HTTP edges — status and latency from these exact flows — are the feature
SCOPE.md records as shipped and working.
