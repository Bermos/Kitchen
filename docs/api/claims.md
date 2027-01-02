# Kitchen — Claims

A claim asks the platform for something the project needs and does not want
to install itself — a database, a cache or a queue, a bucket, a disk, single
sign-on, durable background work — and binds it into the project's
environments. The credentials it produces stay in the cluster: the API hands
out the claim's status, never the secret's contents. A volume produces no
credential at all, only a mount.

Part of the [REST API](../API.md), which carries the authentication, the
authorization model and the full route table these sections belong to. The
credentials a claim provisions through are [Connections](connections.md).

## Creating a claim

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop-db", "project": "shop", "connection": "neon", "type": "postgres"}' \
  https://kitchen.apps.example.com/api/v1/claims
```

A claim asks for something the project needs; the reconciler writes the
credentials into a binding secret that `Project.spec.env`'s `fromClaim`
references, and the API never reads them back. The `type`s are the rows of
[what can be claimed](#what-can-be-claimed), and each is refused every other
type's fields rather than having them ignored:

**`postgres`** asks a Connection with the `database` capability to provision a
database. `deletionPolicy` (`Retain`, the default, or `Delete`) decides what
deleting the claim later does to the provisioned database — `Retain` is the
default because destroying data has to be asked for, never implied, and
`Delete` is [the admin's to ask for](#destroying-the-data-is-the-admins). What
a preview environment gets is the provider's declaration, below, unless the
claim says otherwise with `previewMode`.

`postgres` is the block that says *which* Postgres, because "Postgres" is not
one thing: an application that needs PostGIS, pgvector or a time-series
extension otherwise binds, gets a URL, and dies on a `CREATE EXTENSION` in its
first migration.

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "maps-db", "project": "maps", "connection": "postgres", "type": "postgres",
       "postgres": {"version": "17", "extensions": ["postgis"],
                    "storage": {"size": "40Gi", "storageClass": "fast-ssd"}}}' \
  https://kitchen.apps.example.com/api/v1/claims
```

| Field | Default | What it does |
|---|---|---|
| `postgres.version` | the platform's own | The major version, as a number: `"17"` |
| `postgres.extensions` | none | Created in the database when it is built, as superuser, so the application never needs the right to create them |
| `postgres.storage.size` | the platform's own | A Kubernetes quantity — `"40Gi"` |
| `postgres.storage.storageClass` | the cluster's default | The class the volume is cut from |

This endpoint checks the *shape* — a version that is a version, extension names
that are identifiers, a size that parses. Whether they can be **supplied** is
the provisioner's answer, and it lands on the claim: a claim asking for an
extension no image the connection can run ships is `Failed`, and its `Ready`
condition names what could not be supplied and what is available instead. That
is the whole point of asking here — the refusal is the feature, and it arrives
before there is a database rather than three minutes into a rollout. A
connection to a hosted Postgres cannot be asked for any of it and refuses the
claim saying so, rather than provisioning as though the block had not been
written down.

Everything in the block is applied when the database is **created**. A major
version is not something to change under a live Postgres and a volume is not
something to shrink, so editing it on a bound claim reshapes nothing: asking
for a different database means asking for a different database.

The binding secret carries `url`, `host`, `port`, `user`, `password`,
`database` and — for a database this platform runs — `ca`. `url` is the
single-string form every driver takes; the rest is the same connection taken
apart for a client that wants the pieces.

**Every URL asks for TLS, and the platform is what verifies it.** libpq's
default is `prefer`, which negotiates TLS and falls back to plaintext without
saying so — a downgrade and a normal connection look identical. Nothing public
vouches for a database this platform runs, so the certificate of the authority
that signed it travels in the binding, exactly as `objectStore`'s `caCert`
does: an application pod cannot mount a Secret in the platform's database
namespace, and no image the platform did not build carries that root. The key
is **absent, not empty**, for a hosted database whose certificate the host's
own roots already vouch for.

**That authority is the platform's own CA** (#443). A database this platform
provisions is issued its server certificate from `kitchen-internal-ca` — the
same CA behind the telemetry store, the identity provider's Postgres and the
bundled object store — so an application handed the `ca` key has one root that
vouches for everything Kitchen runs, rather than one root per database that
cannot usefully be added to anything. The claim's `ServerCertificate`
condition says which authority it is:

| condition | reason | what it means |
|---|---|---|
| `True` | `PlatformCA` | the platform's own CA signed this database |
| `False` | `ProviderCA` | CloudNativePG's per-cluster CA did, because the platform has no CA to issue from — no cert-manager, or one that has not issued yet |
| absent | — | the provider does not say, which is every hosted database |

Neither reading is a fault, and the dashboard does not draw one as such: the
connection is `verify-full` against the certificate the binding carries either
way, and what differs is only who vouches for it.

**A database provisioned before this existed moves once.** The first reconcile
after the upgrade names the new certificate on the Cluster, and CloudNativePG
applies that as **one rolling restart of that database** — a single-instance
Cluster, which is the default, is briefly unavailable while it happens. It
happens once per database and never again. Nothing an application reads
changes: the URL, the `ca` key and the path the certificate is mounted at are
the same before and after, and the bytes at that path become the platform's
root.

**There is nothing for an application to do about it** (#456). Both Postgres
drivers read `sslrootcert` as a *file*, so the platform writes the file: every
workload reading the claim — the web process, its workers, its services, its
scheduled runs and its deploy-time tasks — mounts that binding's `ca` at

```
/var/run/kitchen/claims/<claim>/ca.crt
```

read-only, and the URL names it:

```
postgresql://…/shop?sslmode=verify-full&sslrootcert=/var/run/kitchen/claims/shop-db/ca.crt
```

So `DATABASE_URL` alone verifies, under `psql`, libpq, pgx, node-postgres,
Prisma and anything else that takes a connection string. Nothing else is
injected — no `NODE_EXTRA_CA_CERTS`, no second variable — because the URL
already carries the whole answer, and a project that wants the certificate as a
value can still ask for the `ca` key by name.

The path is the platform's and it is constant: it is inside somebody else's
image, so the only safe answer is a directory nothing else uses, and one that
varied per installation would be one no binding could name. It carries the
*claim's* name rather than the resource's, so a preview reading its own branch
finds its certificate exactly where production's binding says it is.

A binding names that path **exactly when the certificate is mounted there**. A
claim through a hosted provider hands over no `ca`, so it mounts nothing and
keeps `sslmode=require` in the URL it always had; nothing about such a claim
changes. The mount is otherwise unconditional — it happens whether or not the
project ever selected the `ca` key — because that is what makes the URL's
promise true.

**Why the two Postgres drivers made this worth doing.** libpq — and pgx, which
keeps its semantics — treats `require` as encrypt-and-verify-nothing.
node-postgres promotes `require` to `verify-full`, so against a per-cluster CA
it failed every connection with `SELF_SIGNED_CERT_IN_CHAIN` unless the
application passed the certificate itself: `new Pool({connectionString, ssl:
{ca: process.env.DATABASE_CA}})`, or a start-up script writing the variable to
a path. That is the plumbing this removes; the driver note is worth keeping
only as background for anyone who reads `verify-full` in a URL and wonders what
changed.

**And the database refuses the alternative** (#431). Everything above is what
the *client* asks for, and a client is a pod that holds the password: until
this, CloudNativePG's generated `pg_hba.conf` ended in `host all all all
scram-sha-256`, so anything that chose to connect without TLS was served. Every
Cluster the platform provisions now carries two rules of its own, written into
the user-defined section that the operator places after its own fixed rules and
before that default:

```
hostssl  all all all scram-sha-256
hostnossl all all all reject
```

First match wins, so an encrypted connection authenticates and an unencrypted
one is refused before the default is ever reached. CloudNativePG's own traffic
is untouched — replication, the pooler and the local `postgres` socket are
matched by the fixed rules above these — and the rules are written onto
databases that already exist as well as new ones, since a database is created
once and found by every reconcile after that. Postgres reloads `pg_hba.conf`,
so no database restarts for it.

**What `deletionPolicy` means for a database with a volume behind it.** For the
self-hosted provider, `Delete` deletes the database and CloudNativePG collects
its volume with it — the data is gone. `Retain` leaves the database running in
the platform's own database namespace, still holding its volume, and a claim of
**the same name in the same project** created later against the same connection
finds it and rebinds to it. That namespace is deliberately not the project's
own: deleting a project deletes that one, and a retained database has to
survive exactly that.

**Rebinding is project-qualified**, and that is the whole of what stops a
retained resource being adopted by whoever asks for it next — see
[Rebinding a retained resource](#rebinding-a-retained-resource) below.

Every type takes an optional `dataClass` — `public`, `internal`,
`confidential` or `strictlyConfidential` — classifying the data the resource
will hold. It may not exceed the [project](projects.md)'s own class
(classification narrows going down, never widens), and a classified claim in
an unclassified project is refused the same way: classify the project first.
Absent means unclassified, shown as such in the
[inventory](audit.md#the-classification-inventory) rather than defaulted.

The answer carries two facts the *provider* supplies once the claim binds,
alongside the class the caller chose. `dataProvenance` is the provider's
declaration of what the provisioned data derives from — `production`,
`masked` or `synthetic`; absent means the provider declared nothing, which
policy treats as the worst case rather than as clean. Neon declares
`production` for both a fresh database and every preview branch, because a
branch of a production database is production-derived. The self-hosted
provider declares `production` for the claim's own database and **`synthetic`
for every preview**: it has no copy-on-write branch, and a preview gets a
fresh, empty database with the same version, extensions and storage rather
than a slow copy of production — which keeps production data out of previews
by construction rather than by policy. `residency` is where
the provider reported the resource actually is — a Neon region id for the
hosted provider, and for a self-hosted database the topology of the node its
primary actually landed on, empty where the nodes say nothing about
themselves. Reported, not declared. Both are visible on the environment screen, where a preview
running on production-derived data is marked rather than implied, and both
are enforced at promotion by the default bundle's `data-provenance-preview`
rule.

**`objectStore`** asks a Connection with the `objectStore` capability for a
bucket: somewhere an application can put a file it did not build into its
image — user uploads, generated exports, anything it writes and expects to
read back — instead of the container filesystem, which loses it on the next
deploy. The one provider is `s3`, and it is the most substitutable contract
the platform has: the bundled MinIO, a MinIO a team already runs, AWS S3 and
Cloudflare R2 all speak the same API, so an application written against the
binding moves between them without changing.

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop-uploads", "project": "shop", "connection": "kitchen-objectstore", "type": "objectStore",
       "objectStore": {"versioning": true, "size": "50Gi"}}' \
  https://kitchen.apps.example.com/api/v1/claims
```

The binding secret carries `endpoint`, `bucket`, `region`, `accessKeyId`,
`secretAccessKey`, `forcePathStyle` and — for the bundled store —
`publicEndpoint`, `caCert` and `caCertFile`.
`forcePathStyle` is not decoration: MinIO addresses a bucket in the path and
AWS in the host name, and an application that guesses wrong fails on every
request — so the Connection says which, once, and every binding carries the
answer.

**There are two addresses and they are not interchangeable (#601).**
`endpoint` is where the application's own reads and writes go, and for the
bundled store it is an in-cluster Service address. That is right for every
request the application makes itself and useless for the one thing a bucket is
often wanted for: handing somebody else a URL they fetch from a browser. An
AWS SigV4 presigned URL signs the *host* it is made for — the report that
opened #601 shows it, `X-Amz-SignedHeaders=…host` — so a URL signed against
`kitchen-objectstore.kitchen-system.svc.cluster.local` is invalid at every
other name and resolves nowhere outside the cluster.

So the platform publishes the bundled store at `objectstore.<baseDomain>`, on its
own wildcard certificate, and the binding carries that address as
`publicEndpoint`. The rule an application follows is one line:

| What you are doing | Which address |
|---|---|
| The application's own reads, writes, listings, deletes | `endpoint` |
| Any URL you presign and hand to somebody else | `publicEndpoint`, falling back to `endpoint` where the binding carries none |

```python
# The application's own traffic never leaves the cluster.
inside = boto3.client("s3", endpoint_url=os.environ["S3_ENDPOINT"], ...)
inside.put_object(Bucket=bucket, Key=key, Body=pdf)

# The link in the email is signed for the address the browser will resolve.
outside = boto3.client("s3", endpoint_url=os.environ["S3_PUBLIC_ENDPOINT"], ...)
url = outside.generate_presigned_url("get_object",
                                     Params={"Bucket": bucket, "Key": key}, ExpiresIn=900)
```

`publicEndpoint` is **absent, not empty**, where there is nothing to publish
against: a store whose `endpoint` is already an address the internet resolves
(AWS S3, R2, a MinIO a team runs) needs no second one, and the bundled store
is not published at all in `tls.mode: none` — there is no publicly trusted
certificate to ride there, and an address published in the clear would carry
every presigned request with it. The platform says which on the Kitchen
singleton, as `status.objectStore.publicEndpoint` and, when there is none,
`status.objectStore.unpublished`.

**Publishing an address is not publishing a bucket.** The store admits nobody
anonymously: a request to the published name without a signature is refused
exactly as one inside the cluster is, `objectStore.publicRead` is still
refused at the bundled store, and the presigned URL — which expires — is the
whole of what is handed out.

**Nor is it publishing the whole server.** MinIO serves its admin API on the
same port as the S3 API, under `/minio/admin/`, and the route in front of the
store has to match `/` because with path-style addressing a bucket is the
first path segment. So a second, more specific route carves `/minio/admin/`
back out: a request for it through the published name is answered by the
Gateway itself and never reaches the admin handler. What it answers is a
`302` to the store's root — a refusal rather than a relocation, and a
redirect rather than a `403` only because the Gateway API's standard channel
has no fixed-response filter and `RequestRedirect.statusCode` admits `301` or
`302` and nothing else. So `mc admin info` pointed at the published address
follows it and ends in `AccessDenied` from the S3 handler, which is the
refusal arriving by a longer road. In-cluster
administration is untouched — the operator provisions every bucket through
`endpoint`, which no route sits in front of. The public address also carries *no* `caCert`:
it rides the platform's publicly trusted wildcard certificate, which the
host's own roots vouch for, and the private CA below belongs to `endpoint`
alone.

**`caCert` is how an application verifies a store the internet has never heard
of.** The bundled store is reached at a `.svc` address over `https://`, with a
certificate the platform's own CA signed (#382), and nothing public vouches for
that authority: an application pod cannot mount the ConfigMap it is published
in, and no image the platform did not build carries it in a trust store. So the
CA certificate itself travels in the binding, and an S3 client configured with
it gets the same `verify-full` the platform's own components do — minio-go's
`Transport` with the certificate in its root pool, or boto3's `verify=`. The
key is **absent, not empty**, for a store whose certificate a public root
already vouches for: present-and-empty would read as an authority that vouches
for nothing.

**`caCertFile` is the same certificate as a path**, because the way most S3
clients are pointed at one is a *file*: `AWS_CA_BUNDLE` names a file, and so
does every SDK's own spelling of it. The platform mounts the `caCert` key at

```
/var/run/kitchen/claims/<claim>/ca.crt
```

read-only, in every workload the claim's variables reach, and `caCertFile`
holds that path — so pointing a client at it is one variable and no start-up
script:

```sh
curl -sS -X PATCH -H "authorization: Bearer $TOKEN" \
  -d '{"env": [{"name": "AWS_CA_BUNDLE", "fromClaim": {"name": "shop-media", "key": "caCertFile"}}]}' \
  https://kitchen.apps.example.com/api/v1/projects/shop
```

It is the same mechanism a `postgres` binding's `ca` rides, and it obeys the
same rule: a binding names that path exactly when the certificate is mounted
there, so a store whose certificate a public root vouches for carries neither
key and needs neither variable (#456).

**Where the store is can change under a binding that is otherwise still
correct** — the bundled store gaining a certificate is exactly that — so
`endpoint`, `publicEndpoint`, `region`, `forcePathStyle`, `caCert` and
`caCertFile` are rewritten over an existing binding each reconcile, and the
bucket and its credential are left alone. An application reading the changed Secret is rolled by the operator on
its own, the way a rotated credential reaches it.

**A bucket per claim, with a credential scoped to it.** Never a prefix in a
shared bucket, because a prefix is not an isolation boundary. At a MinIO —
the bundled store, or one a team runs — the platform mints a user and a
policy per bucket through the admin API, and the application is never handed
the connection's own key pair. At a store without that API (AWS S3, R2) the
connection says so with `scopedCredentials: false`, every claim is handed the
connection's own credential, and the bucket is the isolation.

| Field | Default | What it does |
|---|---|---|
| `objectStore.versioning` | off | Keep every version of an object, so an overwrite or a delete can be undone at the store |
| `objectStore.publicRead` | off | Anyone may read the bucket's objects without a credential. The bundled store refuses it saying so: it admits nobody anonymously, and the address the platform publishes for it is an address, not an open bucket — hand out a URL presigned against `publicEndpoint` instead |
| `objectStore.size` | no limit | A Kubernetes quantity the bucket may not grow past — a hard quota at a MinIO, refused at a store without the admin API to set one |

As with `postgres`, this endpoint checks the shape and the provisioner
answers whether it can be supplied: a claim asking the bundled store for a
publicly readable bucket, or an R2 connection for a size, is `Failed` with
the reason on its `Ready` condition, and nothing was created. Everything in
the block is applied when the bucket is created.

**What `deletionPolicy` means for a bucket.** `Retain`, the default, leaves
the bucket, its objects and — at a MinIO — its user at the store; a claim of
**the same name in the same project** created later against the same
connection finds the bucket by name and re-issues its credential — the name
carries the project, so no other project's claim can be the one that finds
it ([Rebinding a retained resource](#rebinding-a-retained-resource)).
`Delete` removes the credential, every version of every object, and the
bucket. **A preview's bucket goes with the
preview under either policy**, like a database branch: it is the platform's
bookkeeping, not the data the policy exists to protect.

**`oidcClient`** asks the platform's own identity provider for an OAuth
client, so that the application signs its users in with the same accounts as
the dashboard:

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop-auth", "project": "shop", "type": "oidcClient"}' \
  https://kitchen.apps.example.com/api/v1/claims
```

It takes **no `connection`** — the provider is the issuer the platform is
already configured with — and no `deletionPolicy`, because its client is
always deregistered with the claim. Three optional fields shape it, and the
answer carries all three with the platform's defaults filled in, so a claim
never reports "unset" for something it does have an answer to:

| Field | Default | What it does |
|---|---|---|
| `callbackPaths` | `["/auth/callback", "/api/auth/callback/kitchen"]` | Appended to every URL the project's environments are reachable at |
| `redirectURIs` | none | Registered verbatim, for addresses the platform does not own — `http://localhost:3000/auth/callback` |
| `scopes` | `["openid", "profile", "email", "offline_access"]` | What the client may ask the issuer for; `openid` is required |

`redirectURIs` in the *answer* is a different thing from the one in the
request: it is what the client currently accepts, which the operator keeps in
step with the project's environments as previews come and go. It is the one
part of that automation anybody can check.

**`volume`** asks the platform for a persistent volume mounted into **one** of
the project's processes — for the workload that must write to a filesystem:
a legacy application, SQLite, anything that writes where it was told to
write rather than where a cloud-native rewrite would put it. It is the odd
claim: every other one produces credentials, and this one produces a mount.

**Two consequences, stated here because they are not fine if discovered
later.** A volume is `ReadWriteOnce` unless the cluster genuinely has a class
for more, and `ReadWriteOnce` caps the process that mounts it at **one
replica** and deploys it by **recreation — a gap in serving on every
deploy**. A rolling update would create the new pod before the old one stops,
both would want the same volume, and the new one would wait in `Multi-Attach`
for a volume the old one never releases: a deadlock, not a delay. The claim's
answer carries `forcesRecreate: true`, and the environment reconciler sets
`strategy: Recreate` on that process's workload, writes `replicas: 1`, and
caps the autoscaler's ceiling at one where the environment idles. Where the
StorageClass is detected to support `ReadWriteMany`, both are lifted:
`volume.accessMode` in the answer says which, and `volume.accessModeReason`
why. The dashboard says all of this where the claim is made.

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop-data", "project": "shop", "type": "volume",
       "volume": {"process": "web", "size": "10Gi", "mountPath": "/data"}}' \
  https://kitchen.apps.example.com/api/v1/claims
```

It takes **no `connection`** — the provider is the cluster's StorageClass,
which Kitchen requires of every cluster anyway — and a required `volume`
block:

| Field | Default | What it does |
|---|---|---|
| `volume.process` | required | The one process that mounts it: `web` for the web process, or the name of one of the project's processes. A claim naming none, or a process the project does not have, is refused here with the list — and the list is *what the next deploy would run*, so a workload the repository's `kitchen.json` declares counts ([#593](https://github.com/Bermos/Kitchen/issues/593)) |
| `volume.source` | `provision` | Where the volume comes from: `provision` cuts a new one, `bind` mounts one that already exists. It is declared rather than inferred from which fields are set, and each source is refused the other's fields |
| `volume.size` | required on `provision` | A Kubernetes quantity — `"10Gi"`. Set when the volume is created; it is not shrunk. **Refused on `bind`** |
| `volume.mountPath` | required | The absolute path inside that process's container the volume appears at |
| `volume.storageClass` | the cluster's default | The class the volume is cut from; one the cluster does not have fails the claim, naming the ones it has. **Refused on `bind`** |
| `volume.bind` | required on `bind` | Which existing volume, and how this project mounts it — [Binding a volume the platform did not create](#binding-a-volume-the-platform-did-not-create). **Refused on `provision`** |

**Detecting `ReadWriteMany`.** Kubernetes records nothing about access modes
on a StorageClass, so the platform reads the evidence it has and never
assumes: a class whose provisioner is a shared filesystem driver
(`nfs.csi.k8s.io`, `smb.csi.k8s.io`, `efs.csi.aws.com`, `file.csi.azure.com`,
`filestore.csi.storage.gke.io`, CephFS) is `ReadWriteMany`; anything else is
`ReadWriteOnce`. An operator overrides either answer by annotating the class
`kitchen.bermos.dev/read-write-many: "true"` or `"false"` — the way to declare
a block driver that serves NFS-backed volumes from one of its classes.

**A workload the repository declares is one of the project's processes.** The
list this is checked against is `spec.processes` *or* what the last succeeded
production build read out of `kitchen.json`, whichever the next deploy would
run — the file replaces the project's list rather than adding to it, which is
[what a build does with it](processes.md#a-project-with-no-repository-declares-all-of-this-here).
Before #593 only the project's own list was consulted, so a repository could
declare a worker, deploy it, watch it serve and be refused a volume for it as
naming a process the project did not have. The refusal now names the file and
the commit the list came from, because the old one named a process that was
visibly running and read as a typo.

**Which process, and why only one.** Every pod an environment runs carries the
environment label — the web process, its workers, its scheduled runs — and
two of them mounting one `ReadWriteOnce` volume is the same `Multi-Attach`
failure, so the claim names one and only that one gets the mount. A worker
gets it the way the web process does, replica cap and recreate included. A
scheduled process may mount it too; with `ReadWriteOnce` a run that overlaps
the last one on another node waits for it to finish — bounded by the run's
timeout, and avoided by the default `concurrencyPolicy: Forbid`.

**Previews get a fresh, empty volume** of the same size and class, created with
the preview and deleted with it — `synthetic`, like a CloudNativePG preview
database — and `previewMode: shared` is refused: a preview mounting
production's volume would take it from production. `none` is the other
choice.

**`deletionPolicy`** is `Retain` by default, and it means what it means for a
database: deleting the claim keeps the volume. The volume lives in the
project's application namespace, where its pods are, and that namespace goes
with the project — so the moment the production claim binds, the platform
sets its PersistentVolume's reclaim policy to `Retain` and labels the volume
with the project and the claim. The namespace can go; the volume stays, and a
claim of the same name in the same project finds it and binds to it again
(ask for the size it has, or less). `Delete` deletes the volume and its data
with the claim. Preview volumes are always removed with their preview. The
answer's `volume.claimName` is the PersistentVolumeClaim and
`volume.persistentVolume` the volume behind it, once bound.

A volume claim binds to a mount rather than to a secret, so `secret` is empty
in the answer and nothing in `Project.spec.env` refers to it: the environment
reconciler finds the project's volume claims itself, and waits — `Ready=False`
with reason `VolumeNotBound` — while one has no volume for that environment
yet. Deleting the claim answers `202` like every other, and the process that
mounted it is redeployed without the mount.

Two things this does not do. It is not backed up: a volume's data belongs to
whoever backs up the cluster's storage, and [BACKUP.md](../BACKUP.md) says so
beside the databases the platform runs. And a process pinned to one replica
under `Recreate` cannot be restarted for a secret rotation without a brief
outage — the [rotation restart](secrets.md#what-rolls-and-what-does-not) meets
the same gap every deploy does, and says so in the entry it leaves.

### Binding a volume the platform did not create

Everything above is `volume.source: provision` — the platform cuts a disk.
The other half of what a persistent workload is, is the data that was already
there: twelve terabytes on a NAS that existed before the cluster did, an SMB
share, a CSI volume somebody attached by hand. `volume.source: bind` mounts
one of those and **provisions nothing**.

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "media", "project": "plex", "type": "volume",
       "volume": {"source": "bind", "process": "web", "mountPath": "/media",
                  "bind": {"persistentVolume": "nas-media", "accessMode": "ReadOnlyMany"}}}' \
  https://kitchen.apps.example.com/api/v1/claims
```

| Field | Default | What it does |
|---|---|---|
| `volume.bind.persistentVolume` | one of the two | The cluster PersistentVolume to mount — the object an operator writes for an NFS export, an SMB share or a CSI volume, on the platform's own [Volumes screen and routes](volumes.md) |
| `volume.bind.persistentVolumeClaim` | one of the two | An existing PersistentVolumeClaim **in this project's own application namespace**. That namespace and no other: a PersistentVolumeClaim is namespaced and a pod may only mount one of its own, so naming somebody else's would name a volume this project's pods cannot reach. A volume that lives elsewhere is bound by naming the PersistentVolume behind it |
| `volume.bind.accessMode` | required | How **this project** mounts it: `ReadOnlyMany`, `ReadWriteOnce` or `ReadWriteMany`. It is declared rather than read off the volume, because what the volume can do and what this project may do with it are different questions — and only the second decides whether another project may write it. A mode the volume does not offer fails the claim, naming the modes it does |

The claim's answer carries `volume.bind` echoed back, and — once the
reconciler has looked — `volume.bound`: the `persistentVolume` it resolved
to, its `capacity`, the `identity` of the storage behind it, whether this
claim is `writable`, and `sharedWith`, the other claims holding the same
data.

**The replica cap and `Recreate` follow from the access mode, exactly as they
do for a provisioned volume.** `ReadWriteOnce` attaches to one pod at a time,
so the process is capped at one replica and deployed by recreation, with a
gap in serving. `ReadOnlyMany` and `ReadWriteMany` lift both — many pods may
read one filesystem at once, and `volume.accessModeReason` says what the
volume offered.

**Two projects may read one volume; one may write it.** Reading is the easy
half and most of the value: any number of claims may mount one volume
read-only, in any number of projects, and the platform mounts it read-only on
the pod rather than trusting the application to behave. Writing is the
decision, and it is **refused for the second writer**: two projects writing
one filesystem means one project's deploy can break another's, which is the
opposite of Kitchen owning what it deploys. The refusal names the claim that
holds it — `the volume nfs://nas.lan/export/media is already written by the
claim media in project sonarr` — and the reasoning is written where the
claim is validated, in `internal/controller/resourceclaim_volume_bind.go`,
not only here. The oldest writing claim is the one that keeps it, so a claim
that has been writing since yesterday is never displaced by one created a
moment ago.

The comparison is on **what the volumes point at**, not on their names. Two
projects reach one export through two PersistentVolumes — a PersistentVolume
binds to exactly one claim, so there is no other way — and comparing names
would call two objects over one twelve-terabyte filesystem unrelated. The
platform derives an identity from the volume's source (`nfs://server/export`,
`csi://driver/handle`, and so on), which is what `volume.bound.identity`
reports.

**What a preview gets.** The same volume, **mounted read-only** — which is
the default rather than something to opt into, because a preview of an
application whose data is the point of it needs to read what production
reads, and a read-only mount can neither take the volume from production nor
change a byte of it. The `fresh, empty volume` a provisioned claim gives a
preview is exactly wrong here: a preview of a media server with an empty
media directory is a preview of nothing. Where the claim's own access mode is
`ReadWriteOnce` the volume attaches to one pod at a time and production has
it, so previews get **nothing** and the claim says why on
`previewMode`/`previewReason`; asking for `shared` there is refused at the
door.

**`deletionPolicy: Delete` is refused outright.** The volume existed before
the claim, the platform neither provisioned it nor owns it, and destroying
somebody else's data is not something this API offers. The request is refused
with `400` at the door, and a claim written another way is `Failed` with the
same sentence rather than acted on. Deleting a bound claim removes only the
PersistentVolumeClaim the platform created to reach the volume — and not even
that, where the claim named a PersistentVolumeClaim that was already there.
Teardown unmounts; it never deletes.

**A volume that is not there is a refusal, not a wait.** A claim naming a
PersistentVolume the cluster does not have is `Failed` with the name it could
not find, because no amount of waiting conjures an NFS export. A
PersistentVolumeClaim that exists but has not bound to a volume yet is the
one case that really does resolve on its own, and that one waits
(`VolumeNotBound`).

**What is bindable** is answered by [`GET
/claim-volumes`](#what-a-volume-claim-could-bind), so that a name is chosen
rather than typed from memory. Where there is nothing to bind yet, [`POST
/persistent-volumes`](volumes.md) is how an operator points the platform at
the export in the first place.

**`inngest`** asks a Connection with the `backgroundJobs` capability for the
keys and the address an application reaches Inngest at, so that it gets
retries, sleeps, fan-out, concurrency limits and cron without supervising any
of it. Two providers answer it, and which one the connection is decides
almost everything below: **`inngest`** is an Inngest Cloud account, reached
with an API key; **`inngestSelfHosted`** is an Inngest this platform runs, one
server for the claim and one for every preview.

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop-jobs", "project": "shop", "connection": "inngest", "type": "inngest",
       "inngest": {"app": "shop-worker", "environment": "production"}}' \
  https://kitchen.apps.example.com/api/v1/claims
```

| Field | Default | What it does |
|---|---|---|
| `inngest.app` | the claim's name | The app ID the application's Inngest client is created with (`new Inngest({ id })`). The claim reports on it; it cannot set it |
| `inngest.environment` | `production` | The Inngest environment production binds to — `production`, or a custom environment created in the Inngest dashboard. Previews never bind to it. **Refused** through `inngestSelfHosted`, which has no environments: a preview there gets a server of its own instead |
| `inngest.mode` | `connect` | How the worker and Inngest reach each other. `connect` works through either provider; `serve` is refused through `inngest` — Inngest Cloud's call would come from the internet and meet a protected preview's login page — and provisioned through `inngestSelfHosted`, whose server is in this cluster |
| `inngest.servePath` | `/api/inngest` | Serve mode only: where the application mounts its Inngest handler. The platform composes the URL the server calls out of each environment's own address and this path |

The binding is six keys, spelled as the variables the Inngest SDKs read so
that `fromResourceClaim` names the key and the application reads a variable
of the same name: `INNGEST_EVENT_KEY`, `INNGEST_SIGNING_KEY`, `INNGEST_ENV`,
`INNGEST_BASE_URL`, `INNGEST_DEV` and `INNGEST_CONNECT_GATEWAY_URL`. What is
in them depends on the provider:

| Key | Through `inngest` (Cloud) | Through `inngestSelfHosted` |
|---|---|---|
| `INNGEST_EVENT_KEY`, `INNGEST_SIGNING_KEY` | read from the account, per environment; the platform mints neither, because the API cannot | minted by the platform for that server alone, because it is that server that checks them |
| `INNGEST_ENV` | empty for production, the preview's branch environment in a preview | always empty: there are no environments to select, which is why a preview gets a whole server |
| `INNGEST_BASE_URL` | empty **on purpose** — the SDKs use it for the event API and the REST API alike, and Cloud serves those from two hosts (`inn.gs` and `api.inngest.com`), so setting it to either would misroute the other | the server's own in-cluster address, `http://<server>.kitchen-inngest.svc:8288`, which serves both |
| `INNGEST_DEV` | empty; unset is cloud mode already | `0` — cloud mode with the base URL pointed here, which is what [the self-hosting guide](https://www.inngest.com/docs/self-hosting) says to set, and what keeps signature verification on |
| `INNGEST_CONNECT_GATEWAY_URL` | empty; the SDK discovers Cloud's gateway itself | `ws://<server>.kitchen-inngest.svc:8289/v0/connect`. It is the one key here that is **not** an SDK variable: the SDKs take the gateway as `gatewayUrl` in code (`connect({ gatewayUrl })`), and a self-hosted gateway is on a port nothing could otherwise guess |

Bind them through `Project.spec.env`, and today that reaches every process of
the project — there is no per-process environment yet (#271), so the web
process carries the keys as well as the worker that uses them.

`deletionPolicy` is the one field whose availability is the *connection's*
rather than the type's. Through Inngest Cloud it is refused — there is
nothing here a third party is holding for a policy to choose about — and
through `inngestSelfHosted` it is taken, and defaults to `Retain`, because
the server's history and its queue are on stores this platform runs. What
each policy does is [below](#what-deleting-an-inngest-claim-does).

*What the provider does, and what it cannot.* This type is shaped by five
facts about Inngest Cloud, established against its documentation and its
[v2 OpenAPI specification](https://api-docs.inngest.com/api-specs/v2.json)
before it was built:

1. **There is a management REST API**, v2 at `https://api.inngest.com/v2`,
   authenticated with a bearer [API key](https://www.inngest.com/docs/platform/api-keys)
   (`sk-inn-api-…`, created by an organization admin, optionally scoped to
   one environment) — [authentication](https://api-docs.inngest.com/authentication).
   That key is the `inngest` Connection's credential, and the platform
   validates it with `GET /account`.
2. **Apps are not created; they register on connect.** The API has
   `GET /apps` and `GET /apps/{appId}` and no create. A connect worker
   "automatically sync[s] your functions with Inngest when a worker
   connects" ([connect](https://www.inngest.com/docs/setup/connect)), so the
   app exists once the process holding the worker has started with the
   binding. The claim binds before that and reports it on an `AppConnected`
   condition: `NotConnected` until a worker has, `Connected` with the
   function count and SDK afterwards, `SyncFailed` with Inngest's words if
   the last sync failed.
3. **Keys are read, never minted.** `GET /keys/signing` and
   `GET /keys/events` answer the full key values for the environment named
   in the `X-Inngest-Env` header, as often as asked; there is no endpoint
   that creates or revokes either. So the platform reads the environment's
   signing key and its first event key (one named after the app is preferred)
   into the binding on every reconcile — a key rotated in the dashboard
   reaches the binding by itself — and a claim against an environment with no
   event key is `Failed` with `RequirementsUnsatisfiable`, saying to
   [create one in the dashboard](https://www.inngest.com/docs/events/creating-an-event-key);
   it binds on the next reconcile after that.
4. **Branch environments are the preview story.** They are "created
   on-demand", "share Event Keys and Signing Keys", and are selected by
   `INNGEST_ENV` ([environments](https://www.inngest.com/docs/platform/environments),
   [signing keys](https://www.inngest.com/docs/platform/signing-keys#signing-keys-and-branch-environments));
   the API lists them (`GET /envs`), creates them (`POST /envs`, `409` when
   the name exists) and archives or unarchives them (`PATCH /envs/{id}` with
   `isArchived`) — there is no delete, and "archiving a branch environment
   doesn't delete anything; it only prevents the environment's functions
   from triggering". Inngest archives a branch environment itself three days
   after its last deploy; a preview that is still open gets it unarchived on
   the claim's next reconcile. So a preview gets an environment of its own,
   found or created by name, its binding is the shared branch keys plus
   `INNGEST_ENV`, and closing the pull request archives it. The branch
   declares provenance `synthetic`: an empty event stream of the preview's
   own, never a copy of production's.
5. **A connect worker dials out**, first to the Inngest API for connection
   information and then to the WebSocket gateway the answer names
   ([connect](https://www.inngest.com/docs/setup/connect#connection-lifecycle));
   nothing dials in. That is why connect works behind a protected preview's
   gate and why serve mode is refused — in serve mode Inngest calls the
   application over HTTP and meets a login page — and it is why the
   declaration below says what it says about scale to zero.

**What a branch environment does not isolate, and what does.** Branch
environments share the account's event and signing keys — fact 4 above is
Inngest's own documentation saying so — and `INNGEST_ENV` is what selects one.
The platform writes that variable into each preview's binding, but the keys
beside it are the whole account's: an application that overwrites `INNGEST_ENV`
with another branch environment's name addresses that environment, whether or
not it is a preview of the same project. Every preview of every project
claiming through **one** `inngest` Connection therefore sits inside one
tenancy boundary, and the boundary is the Inngest account rather than the
project.

There is no fix in the API. Inngest mints no per-environment credential —
`GET /keys/signing` and `GET /keys/events` read the account's keys and there
is no endpoint that creates or scopes one (fact 3) — so nothing the platform
could call would hand a preview a key that only opens its own environment.
What is left is where the account boundary is drawn, and that is an operator's
decision on the Connections page:

- **A Connection per project, each holding an API key for an Inngest account
  of its own, is the isolation.** Two projects that must not reach each
  other's events are two accounts; a claim names one Connection, so a
  project's previews can only ever read the keys of the account behind it.
  Projects that share an account are as isolated from each other as two
  branches of one repository, which for most installations is the honest
  description of what they are.
- **`inngestSelfHosted` does not have this problem at all**, and is the other
  answer. A preview there gets a whole Inngest server of its own — its own
  event stream, function set, run history and keys — created with the preview
  and destroyed with it, so there is no shared credential to point somewhere
  else and no environment name to point it at. The section below says what
  that costs.

**Scale to zero, and the connection cap.** The worker's WebSocket never
crosses the interceptor, so nothing can tell when the environment is idle;
the provider declares `keepsPodsRunning`, every environment reading the
claim reports `ScaleToZero: False` with reason `ClaimKeepsPodsRunning`
naming the claim, and — because idling is a project-level policy — the
project's settings say the project is not offered scale to zero and why.
Inngest caps concurrent worker connections per **account**, by plan: 3 on
the free plan, 20 on paid plans, at most 10 apps per connection
([connect](https://www.inngest.com/docs/setup/connect), and the
[pricing page](https://www.inngest.com/pricing) lists "Workers: 3 / 20 then
$10 per 10 workers"). Every running pod of the process holding the worker,
in every environment of the project, is one of them — a project with two
replicas and three open pull requests is eight. The API exposes no plan or
cap (`GET /account` answers an id, a name and an email), so the platform
counts rather than checks: the claim's `ConnectWorkers` condition carries
the number of environments reading the binding and the numbers above, and
the account's billing page is where the cap is.

*The self-hosted provider, and the tenancy answer.* `inngestSelfHosted` runs
[the Inngest binary](https://www.inngest.com/docs/self-hosting) — every one of
Inngest's services in one image — in the cluster Kitchen was installed into,
under the operator's own account. It holds no credential for the same reason
`cnpg` and `valkey` hold none.

**A server per environment is the answer to the question #268 left open.**
Two previews registering functions on the same event name into one server
means an event from one can trigger a function in the other: app naming
namespaces the apps, it does not namespace the event stream. Cloud solves
that with branch environments; a self-hosted server has no environments at
all, so the only boundary left is the process. A preview therefore gets an
Inngest of its own — its own event stream, its own function set, its own run
history, its own keys — which dissolves the question rather than documenting
it. The cost is bounded by what v0.30.0 shipped: the server parks with its
preview and comes back on wake, and the project's preview ceiling caps how
many can exist at once. An installation that would rather have one server for
everything asks for `previewMode: shared`, and reads the paragraph above about
what shared means.

**Storage is two shapes, and a preview's is not production's.** Production's
server gets what the Inngest docs ask for — an external Postgres for the
system data and the history, an external Redis for the queue and the run
state — and gets them from the two in-cluster providers the platform already
has: a CloudNativePG `Cluster` and a Valkey, provisioned through the same code
paths a `postgres` and a `redis` claim go through, the Valkey as a `queue`
because what is in it is function runs nobody can recompute. **A preview's
server uses Inngest's own embedded store instead** — SQLite and the in-memory
Redis, on a PersistentVolumeClaim of its own. That is one pod per preview
rather than three, on the single-node clusters this platform is built for, for
an environment that is parked most of the time and holds nothing anybody has
to keep. It is the one respect in which a preview's Inngest is not
production's shape, and it is stated here rather than discovered. It follows
that CloudNativePG has to be installed and the cluster needs a default
StorageClass; a claim that finds neither fails as a claim, naming what is in
the way.

**Serve mode is what a server in this cluster makes possible.** In connect
mode the worker dials the server's gateway and holds the connection, which
never crosses the interceptor — so the claim declares `keepsPodsRunning` and
the whole project keeps its pods, exactly as it does against Cloud. In serve
mode the server calls the application at the environment's own URL: the call
crosses the interceptor, which wakes an idle environment, so a serve binding
declares `keepsPodsRunning: false` and the project keeps its scale to zero.
The platform composes that URL out of each environment's published address
and `inngest.servePath`, tells the server to poll it, and rolls the server
when the address moves — an application cannot write a preview's hostname
down, since it carries a pull request number nothing in the repository has
heard of. The three things serve mode does not do: a **protected** preview
answers the server's call with a login page, so a protected preview wants
connect; an environment that has not been published yet tells the server
nothing until the reconcile after it is; and the URL that is synced is the
environment's own, which reaches the **web process alone** — a project whose
`processes` contain a `service` runs workloads that are addressed in their
own right, and an Inngest handler mounted in one of those is never synced.
The SDK registers a distinct app per serve endpoint, so those functions are
registered nowhere and no run reaches them. Connect mode registers every
workload that starts with the binding, at the cost of a worker connection per
pod and the project's scale to zero; there is no way yet for a claim to name
the workloads that serve.

That third one is the only one of the three the claim can see for itself, and
it does: a serve claim on a project with `service` processes carries
`ServeCoverage=False` with reason `ServeCoversWebOnly`, naming the workloads
that are not registered and the trade against connect mode. The API classifies
it as a caution rather than a fault — the binding is correct and the limit is
the mode's — and the dashboard draws it beside the claim. It says nothing in
connect mode, and nothing on a project that is only its web process.

**What the claim can and cannot report.** A self-hosted server publishes no
app inventory this operator could read, so the `AppConnected` condition is
`Unknown` with reason `NotReported` and says where the answer is: the
server's own dashboard, at the binding's `INNGEST_BASE_URL`. The
`ConnectWorkers` condition counts environments against Inngest's connection
cap through Cloud, and through a self-hosted server in serve mode says there
is no cap to count against. `ServeCoverage` is the third, above: what a serve
binding registers, counted against what the unit runs.

**The image is pinned in code**, next to the port numbers the binding is
built from, the way `internal/controller/addon_keda.go` pins its chart pair —
what the platform runs is what the platform knows how to operate. An
installation overrides it on the connection (`config.image`), and bumping the
default means reading Inngest's release notes for the persistence flags the
provisioner sets; [CRDS.md](../CRDS.md#connection-namespaced-kitchen-system)
says what the connection's config takes.

**What deleting an inngest claim does.** Through an Inngest Cloud connection:
the binding secrets go and the preview branch environments are archived. The
app record stays at Inngest until somebody archives it in the dashboard, the
keys are the account's, and event and run history live at Inngest under the
account's own retention — nothing the platform could destroy, which is why a
claim through that connection refuses a `deletionPolicy`.

Through a self-hosted connection **every one of those objects is one this
platform created for this claim**, so the claim takes a `deletionPolicy` and
it means what it means everywhere else on this page:

| Policy | What happens |
|---|---|
| `Retain` (the default) | The binding secrets go and the server **stops** — its Deployment and its Service are removed, because with no claim there is nothing left to serve. Everything holding state is **kept**: the CloudNativePG `Cluster`, the Valkey instance, a preview server's PersistentVolumeClaim, and the Secret holding the keys and the two storage URIs the stores are read with. A claim of the same name in the same project binds to them again and the server comes back on the work it left ([Rebinding a retained resource](#rebinding-a-retained-resource)) |
| `Delete` | The server, the Postgres and the queue are destroyed, with every event and function run they hold. It needs `admin` ([Destroying the data is the admin's](#destroying-the-data-is-the-admins)) |

`Retain` is the default here for the reason it is the default for a database,
and one more: some of what a self-hosted Inngest holds is **work that was
accepted and has not run yet**. A deletion that silently drops a queue is
invisible until whatever was supposed to happen does not, so it has to be
asked for.

The preview servers go under **either** policy, as every type's preview
resources do: a preview's Inngest is a server of its own on an empty event
stream, made for an environment that is itself being torn down. The policy is
about the claim's own server.

**`redis`** asks a Connection with the `cache` capability for somewhere to
put what an application can afford to recompute, or work it cannot afford to
lose:

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop-jobs", "project": "shop", "connection": "valkey", "type": "redis",
       "redis": {"usage": "queue", "maxMemory": "512Mi"}}' \
  https://kitchen.apps.example.com/api/v1/claims
```

The binding carries `url`, `host`, `port`, `password`, `database` and `tls`.
`url` is the single-string form every client library takes; `tls` says whether
the connection is encrypted, which an application should not have to guess;
`database` is the logical database the binding selects, which is `0` at an
instance of the claim's own and the claim's allocated one at a shared server
(see below). A client handed the host, the port and the password alone
connects to database 0, which is why the number is a key and not only a
component of the URL.

**`usage` is the field this type exists for**, and it is the one that is
expensive to get wrong. A cache and a queue are opposite configurations of
the same server:

| `usage` | eviction | on disk | what running out of memory looks like |
|---|---|---|---|
| `cache` (default) | `allkeys-lru` | nothing | a miss, and nobody notices |
| `queue` | `noeviction` | every write, appended | the enqueue fails, loudly, where the application can retry |

A Sidekiq or BullMQ queue served by an evicting instance drops jobs under
memory pressure and reports nothing: the queue is empty, the work is gone,
and the application is none the wiser. So the usage is applied when the
instance is created, and a provider that cannot honour what the claim asked
**refuses the claim** rather than binding something that will lose work.
`cache` is the default because it is the safe one — a cache that turns out to
be a queue loses work, where a queue that turns out to be a cache only costs
a volume.

| Field | Default | What it does |
|---|---|---|
| `redis.usage` | `cache` | `cache` or `queue`, as above |
| `redis.maxMemory` | the platform's own | A Kubernetes quantity the instance may not grow past — `"512Mi"` |
| `redis.version` | the platform's own | The Valkey major, as a number: `"8"` |

**Two providers, and they differ in what they can promise.**

`valkey` runs **one instance per claim** in this cluster — a StatefulSet, a
Service and a Secret the platform writes with its own account, no operator
and no install job. It is the one that can honour everything above, because
it is the one that configures the server. A logical database number inside a
shared server was considered and rejected: it is not an isolation boundary —
one tenant's `FLUSHALL` empties another's, there is no per-tenant memory
limit, and keyspaces collide — and the requirement that matters here cannot
be shared at all, because `maxmemory-policy` is server-wide. One instance
cannot offer `noeviction` to a queue and `allkeys-lru` to a cache.

`redis` reaches a server somebody else runs — Upstash, ElastiCache, Aiven, or
the Valkey a team already has — over the URL its Connection holds. It
provisions nothing, so it can promise nothing about the server's
configuration, and it says so rather than guessing: an operator states on the
Connection what the server is configured for (`usage` in its config), and a
claim asking for something else is refused. A connection that does not say
refuses any claim that names a usage at all. `maxMemory` and `version` are
the server's own and are refused outright.

**Each claim through it holds a logical database of its own.** It is
allocated when the claim binds and recorded on the Connection
(`status.cache.databases`), so a claim gets the same database on every
reconcile and two claims are never put in one — the number is a record, not a
hash of the claim's name.

**What a database separates, and what it does not.** It keeps one project's
keys out of another project's `KEYS`, `SCAN` and `FLUSHDB`, and that is the
whole of it. It is not a credential boundary: every claim through one
Connection is handed the **same password**, so any of them can `SELECT`
another's database, and a `FLUSHALL` from any of them empties every one. The
separation is logical, not cryptographic, and there is no per-claim memory
limit behind it either. A claim that needs the other kind — work that cannot
be lost, anything under a compliance regime, two projects that must not be
able to reach each other at all — belongs on a `valkey` connection, which
gives every claim an instance, a password and a limit of its own.

**A server has a finite number of databases, and running out is a refusal.**
Redis serves 16 unless it was configured otherwise; a Connection whose server
serves another number says so (`"config": {"databases": 64}`). When every one
is held, the next claim fails with the constraint named on its `Ready`
condition — and the next preview on the claim's preview-branches condition,
the claim itself staying bound — rather than being put in a database somebody
else is using. Deleting a claim under `Delete`, or closing a preview, hands
its database back.

**Database 0 is never allocated, and that is the upgrade rule.** Every
binding this provider made before it allocated databases selected `<url>/0`,
so a claim bound then keeps it — its data is in there, and nothing moves —
and no new claim is ever put in with it. Claims bound after the upgrade each
get a database of their own. An installation that wants the older bindings
separated as well recreates those claims (their keys are still at `<url>/0`
until somebody moves or drops them), or moves the projects to a `valkey`
connection.

A preview gets a fresh, empty instance from `valkey` and a **logical database
of its own at the same server** from `redis`, allocated out of the same pool
as the claims — so two live previews of one claim cannot collide, which the
number they used to be given could. Both declare `synthetic`, and the
difference between them is worth knowing: a database keeps the preview from
reading production's keys and does not keep a `FLUSHALL` on either side from
emptying both. Closing a preview at an external server hands the database
back but does not empty it — the platform does not run that server and will
not flush somebody else's keyspace — so a database that has been used is
handed out again only once every untouched one is gone, and a preview that
must start empty whatever happens belongs on a `valkey` connection.

`deletionPolicy: Retain` (the default) keeps the instance and everything in
it; `Delete` destroys both, and for a queue that is somebody's unfinished
work, which is exactly why Retain is the default. A retained instance is
rebound only by a claim of the same name in the same project
([Rebinding a retained resource](#rebinding-a-retained-resource)). Preview
instances are torn down with their previews under either policy. At an external server the
platform destroys nothing on the way out: the keyspace is the server's, and
emptying somebody else's database is not the platform's to do — under
`Delete` the database goes back into the connection's pool with the keys
still in it.

The CLI reaches all of this through `kitchen api`, as for every claim type;
no command creates a claim.

**`service`** binds something **another project** on this platform offers: an
internal API, a shared cache, a container one team maintains and four teams
query. It is the one claim type whose provider is a project rather than a
Connection or the platform itself, and it provisions nothing at all — the
workload behind the address is the other project's, running under its quota,
its release and its access list.

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "prices", "project": "checkout", "type": "service",
       "service": {"project": "pricing", "offering": "pricing-api"}}' \
  https://kitchen.apps.example.com/api/v1/claims
```

`service.project` and `service.offering` name one of that project's
[`offers`](projects.md#what-this-project-offers-other-projects), and they are
the whole of the request: *where* the offering answers is the providing
project's to decide, so a consumer that could name a host would be a consumer
that had stopped depending on the offering and started depending on where it
happened to be running. It takes no `connection` and no `deletionPolicy` — a
binding provisions nothing, so there is nothing for a policy to keep or
destroy.

**The binding carries an address and no credential.** `host`, `port`, and —
for an offering that speaks `http` — `url`; plus `project`, `offering` and
`environment`, so that a binding can be traced back to what it is of. The
consumer's workloads read them as `KITCHEN_SERVICE_<NAME>`,
`KITCHEN_SERVICE_<NAME>_HOST` and `KITCHEN_SERVICE_<NAME>_PORT`, where
`<NAME>` is the claim's own name upper-cased with dashes as underscores. That
is deliberately the same prefix a **sibling workload's** address arrives under
([processes](processes.md)): from inside the application another team's
service and a sibling process are the same thing, an address it did not have
to work out. The cost of the reuse is that a binding and one of the project's
own workloads cannot share a name, and the API refuses the collision from
either side — creating the claim, and adding the workload — naming the
variable both would arrive in.

Unlike every `fromResourceClaim` variable, these are **not in the release
snapshot**: the address of somebody else's environment is a fact about the
platform now rather than about this commit, so a rollback calls the same
offering at the same address. An offering that speaks `tcp` gets no `url` and
no `KITCHEN_SERVICE_<NAME>` — a URL for a wire protocol would be the platform
inventing a scheme it was never told.

**A binding per class of the consumer's environments.** Which environments of
the provider may be reached is the *provider environment owners'* declaration —
`serves.consumers`, on the
[environment's own endpoint](environments.md#which-consumers-may-bind-here) —
so the claim resolves one address for each class of the consumer's
environments: its production, its stages and its previews. The claim's
`service.bindings` answers the question the feature exists for, one row per
class, whether it reaches anything or not:

```json
"service": {
  "project": "pricing", "offering": "pricing-api",
  "bindings": [
    {"consumer": "production", "environment": "pricing",
     "host": "pricing.kitchen-pricing.svc.cluster.local"},
    {"consumer": "stage", "reason": "no environment of project pricing admits a stage consumer: …"},
    {"consumer": "preview", "environment": "pricing-staging",
     "host": "pricing-staging.kitchen-pricing.svc.cluster.local"}
  ]
}
```

A class that reaches something has a binding Secret of its own, so a preview
and a production environment of one project can call two different environments
of another. `status.secretName` names the Secret of the **first class that
resolved**, in the order above — it is what the finalizer and an operator older
than this read, and anything asking "what does *this* environment reach" goes
through the rows rather than through it.

A class that reaches nothing has the reason, in words that name what would
permit it, and the consumer's environments of that class deploy without the
variables and carry the same sentence on their `ClaimsBound` condition — both
for the `KITCHEN_SERVICE_<NAME>` triple and for a `fromResourceClaim` entry the
project wrote itself, and neither holds the deployment back. An environment
rated above the environment its binding reaches reads none of it either,
through the comparison `dataclass-le-environment` makes.

**Five refusals, and which is `Failed` and which is `Pending` is the whole of
what they mean:**

| The claim names | What happens |
|---|---|
| a project that does not exist, or an offering it does not make | `Failed`, naming it — and naming what the project *does* offer. Nothing appears on a timer that would make the name right |
| an offering that admits consumers by request | `PendingApproval` — not a refusal. The claim *is* the request; see [Asking to bind, and being answered](#asking-to-bind-and-being-answered) below |
| a workload nothing addresses — a worker, a scheduled job | `Failed`. There is no Service in front of one, so there is no address to hand over |
| a workload the offering's environment is not running | `Failed`, naming what it *is* running. The offering is resolved against that environment's release, which is where a workload declared in the repository lives |
| an environment the providing project has not deployed into yet | `Pending`. That one *does* come right on its own: the environment appears when something is deployed there, or when its owners declare it |
| an offering no environment of the provider admits *any* class of this consumer's environments | `Failed`, naming what each of the provider's environments does serve and how its owners would open one. A binding nothing admits is refused rather than quietly sent to production |

The API makes the first check at the door as well, so a claim naming a project
or an offering that is not there is refused with a `400` rather than created
and left failing. The reconciler makes it again, because an offering can be
withdrawn after a claim was written. Whether the offering *admits* this
consumer is deliberately not checked at the door: on a `request` offering the
claim is how the consumer asks.

A preview of the consumer calls whichever environment of the provider admits
previews, which is what `shared` means here and what the claim's preview mode
says: what a preview reads is somebody's running environment rather than a
resource of its own, and it costs the provider nothing because a binding
provisions no data. Which environment that is — production, a stage, or none at
all — is the provider environment owners' declaration above.
`previewMode: none` leaves the variables out of previews entirely.

**There is no NetworkPolicy behind this yet, and that is deliberate.** The
edge a binding declares is what a default-deny between application namespaces
would allow, and the two halves land together: an allow-policy on its own is
not inert — it takes the provider's pods out of their namespace's
default-allow — so the first binding on the platform would cut off every
caller nobody had declared, the Gateway included.

The CLI reaches this through `kitchen api` like every other claim type.

## Asking to bind, and being answered

An offering whose `visibility` is `request` — the default — admits nobody
until the project that makes it says so. **The claim is the request.** A
consumer writes the ordinary service claim it would write anyway; it is
created, it provisions nothing, and it sits in phase `PendingApproval` until
an admin of the *providing* project answers it. There is no request object and
no second approval system beside `Exception`: approval is a transition of the
claim that is waiting for it.

While it waits, nothing exists — no binding Secret for any class, no
`KITCHEN_SERVICE_<NAME>` variable, no address anywhere. The consumer's
environments deploy without it and carry the reason on their `ClaimsBound`
condition, exactly as they do for a class no environment admits.

The answer is on the claim, under `service.grant`:

```json
"service": {
  "project": "pricing", "offering": "pricing-api", "bindings": [],
  "grant": {
    "state": "denied",
    "requestedBy": "ada@example.com", "requestedAt": "2026-09-07T09:00:00Z",
    "decidedBy": "grace@example.com", "decidedAt": "2026-09-07T10:12:00Z",
    "reason": "this offering is being retired — use pricing-api-v2"
  }
}
```

| `state` | What it means |
|---|---|
| `requested` | Waiting. The claim is `PendingApproval` and binds nothing |
| `approved` | Admitted. The claim binds on its next reconcile, through the same path an `open` offering binds by |
| `denied` | Refused, or an approval withdrawn — one state, because they are one fact, and `reason` says which. The claim is `Failed`, and every binding Secret it had is removed |

`open: true` on an approval marks a binding **nobody was asked about**: the
offering was open to every project on the platform when it bound. That record
is what makes closing an offering safe — see below.

**The provider decides, and does so on its own project's routes:**
[`GET /projects/{name}/requests`](projects.md#who-has-asked-to-bind-this-projects-offerings)
lists what has been asked of it, and
[`PATCH /projects/{name}/requests/{claim}`](projects.md#admitting-a-consumer-or-withdrawing-one)
answers one. Both are that project's, because the grant is: reading is its
viewers', deciding is its admins'.

**The consumer may ask again**, without deleting the claim:

```http
POST /api/v1/claims/{name}/request
```

It takes no body, needs `developer` on the claim's own project — the same bar
that wrote the claim — and puts a `denied` binding back in front of the
provider as `requested`. Deleting the claim and writing it afresh would work
too, and would throw away who asked for what and who refused it. It answers
`409` for a binding that is already waiting or already admitted, and for an
offering that is `open`, where there is nothing to ask for.

**Closing an offering freezes new consumers; it does not break the ones it
has.** Moving `visibility` from `open` to `request` leaves every binding that
already resolved binding, because each carries a grant recorded when it bound
(`open: true`) and nobody on the consumer's side did anything. Consumers that
arrive after the change wait for an answer like any other. To withdraw one
that is already through the door, refuse it — that takes the address back and
its environments roll without the variables.

**Opening one erases a standing refusal, and that is what `open` means.**
Moving `visibility` the other way — `request` to `open` — admits every
project on the platform, including one this project refused: the claim binds
on its next reconcile and its grant is rewritten as `approved` with
`open: true`, so the words of the refusal are replaced by the record of the
open door. Closing the offering again therefore leaves that consumer *bound*,
like every other one that came through while it was open, and refusing it is
a decision to make a second time. An offering that is opened for one consumer
is opened for all of them, which is the whole of the difference between the
two visibilities.

## Destroying the data is the admin's

Claiming a resource and taking one away are the developer's: both rows in the
[route table](../API.md#endpoints) ask for `developer`, and that requirement is
a **floor**. One thing above it is the `admin`'s, and it is the only condition
on this API that depends on a request's body rather than on its route:

| What | Requires |
|---|---|
| `POST /claims` with `deletionPolicy: Retain`, or without the field | `developer` |
| `POST /claims` with `deletionPolicy: Delete` | `admin` |
| `DELETE /claims/{name}` on a claim whose policy is `Retain`, or which has none | `developer` |
| `DELETE /claims/{name}` on a claim whose policy is `Delete` | `admin` |

`Delete` is the policy that destroys what was provisioned: the database and
its volumes, every version of every object in the bucket, the cache instance
and the disk under it, a self-hosted Inngest's server with the Postgres and
the queue behind it. There is no undo, and no snapshot the platform took on
the way past — so it sits with the role that may delete the whole project the
data belongs to, and the day job stays the developer's. An operator holds
`admin` on every project and is unaffected.

The refusal names the field and the role, like every other on this API:

```json
{"error": "you have developer on shop; deleting a claim that destroys its database needs admin: deletionPolicy Delete destroys the provisioned resource and the data on it, and there is no undo"}
```

Nothing about it is a route of its own, so nothing about it is generated into
the dashboard's copy of the policy table. The dashboard states the same rule
itself (`ui/src/lib/claims.ts`): a developer is offered the `Delete` option
disabled with that sentence under it, and a `Delete`-policy claim's deletion is
confirmed by typing the claim's name, which is the gate deleting a project has
for the same reason. `kitchen api` carries both requests from a terminal and
prints the `403` as it stands; no command creates or deletes a claim.

A type that provisions no data — `oidcClient` — takes no `deletionPolicy` at
all, and deleting one stays the developer's: what it holds is permission to
sign people in, and that must not outlive the claim.

**Whether a type provisions data can be the *connection's* answer rather than
the type's**, and `inngest` is the one that is. Through an Inngest Cloud
connection the claim is an app record and a pair of keys at somebody else's
account: no `deletionPolicy`, and the field is refused naming the connection
that would take one. Through `inngestSelfHosted` the same claim provisions a
server, a CloudNativePG `Cluster` and a Valkey — the same resources a
`postgres` and a `redis` claim provision, through the same providers — so it
takes the field, defaults to `Retain` like they do, and its `Delete` needs
`admin` exactly as theirs does. The claim catalogue
([`GET /claim-types`](#what-the-platform-can-provision)) answers `holdsData`
per provider for that reason, and the dashboard offers the picker on the
answer.

## Backing up what a claim provisioned

A `postgres` claim through the self-hosted provider is a database this
platform runs, so it is one the platform can point at an object store and hand
a schedule. `backup` on the create request is that policy, and it is the only
block on this API whose sensible default is *say nothing*:

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"name": "shop-db", "project": "shop", "connection": "postgres", "type": "postgres",
       "backup": {"schedule": "0 0 1 * * *", "retentionPolicy": "90d"}}' \
  https://kitchen.apps.example.com/api/v1/claims
```

| Field | Default | What it does |
|---|---|---|
| `backup.enabled` | on wherever a destination resolves | Whether the platform configures archiving for this database at all |
| `backup.schedule` | the connection's, then `0 0 3 * * *` | When a base backup is taken |
| `backup.retentionPolicy` | the connection's, then keep everything | How long the destination keeps this database's backups: `30d`, `4w`, `6m` |
| `backup.destination` | the platform's own, under a prefix of this database's | A bucket of the claim's own: `bucket`, `prefix`, `region`, `endpoint`, `forcePathStyle`, `serverSideEncryption`, `allowInsecureEndpoint`, and a `accessKeyId`/`secretAccessKey` pair |

Every field inherits when it is absent — the claim's answer, then the
[connection](connections.md)'s default, then the platform's own destination —
so an installation that configured a destination once has already said where
its databases go, and a claim writes down only what it wants differently. An
empty block is not the same as no block, which is why the dashboard's switch
has three positions and defaults to the inherited one.

**`endpoint` must be `https://`**, empty being the AWS endpoint, which is
https either way. Anything else is refused — here with a `400` naming the
opt-in, and at admission by a CEL rule on the same `S3Destination` the
platform's own destination uses — because a backup travelling to it travels in
the clear. `allowInsecureEndpoint` is how a claim whose store really is on a
network it trusts says so, and it is a sentence in the request rather than a
silent default. See [docs/BACKUP.md](../BACKUP.md#what-protects-the-archive-at-the-destination).

**`backup.schedule` is CloudNativePG's cron, not Kubernetes'.** Six fields
with a leading seconds field, and a five-field expression is refused here
rather than passed on: `0 3 * * *` is *valid* and means every hour at three
minutes past, so accepting it would back the database up 24 times a day and
never at three in the morning. The refusal carries the spelling that works.

The credential half of a destination of the claim's own is **write-only**, like
every credential this API stores: the keys go into a Secret carrying
`app.kubernetes.io/managed-by: kitchen`, the operator copies what the database
needs into the database's own namespace, both go when the claim goes, and no
response ever echoes a key. Sending only one of the pair is refused — half a
key pair is a destination that cannot authenticate, and finding that out at
03:00 is the failure this whole feature exists to avoid. Leaving both out asks
for the ambient credential chain.

**A destination inside this cluster travels with its authority.** Barman runs
in the database's own namespace, where the ConfigMap the platform publishes its
internal CA in is not — so where the destination's `endpoint` is a `.svc` name
over `https://`, which since #382 is what the bundled object store is, the CA
certificate is copied into that same managed Secret and named as
CloudNativePG's `endpointCA`. It is one copy to keep in step and one thing to
delete with the claim. A destination on the internet is verified against the
host's roots and gets none of this.

A claim of any other type is refused the block, because the platform does not
run what it points at: a bucket, a cache or a queue is backed up by whoever
runs it.

### What a read answers

`backup` on the claim view is what is actually happening, read from the
database on every pass rather than echoed from the policy:

```json
{"backup": {"enabled": true, "schedule": "0 0 3 * * *", "retentionPolicy": "30d",
            "destination": "s3://kitchen-archive/databases",
            "lastBackup": "2026-09-03T03:00:11Z",
            "firstRecoverablePoint": "2026-08-30T03:14:02Z",
            "archiving": "healthy",
            "reason": "backed up to s3://kitchen-archive/databases"}}
```

`firstRecoverablePoint` is the field the feature exists for: the oldest moment
the destination can still put this database back to, and the earliest edge of
the window [recovery](#recovering-the-data-to-a-moment-in-the-past) offers. It
is absent until the first base backup has been taken and read back, and
`reason` says so in those words rather than leaving a green policy over an
empty bucket. `destination` is described and never a credential.

`archiving` — `healthy`, `failing` or `unknown` — is reported apart from the
schedule because the two fail independently: a base backup with no write-ahead
log behind it recovers to the base backup and no further, while reporting a
perfectly green schedule the whole time. `archivingMessage` carries the
database's own account of it.

`providerManaged: true` is the honest third state, between backed up and not.
A claim through a provider that keeps its own history — Neon — takes no policy
at all, configures nothing, and reports that provider's own sentence in
`reason`. A screen showing such a claim as unprotected would be wrong.

Three things this deliberately does not do, each of which is a decision rather
than an omission:

- **Backups outlive the claim, under either deletion policy.** `Delete`
  destroys the database; nothing deletes what is at the destination but the
  retention policy. If deletion took the archives too, the policy meant to
  protect data would be the one that removed the last copy of it.
- **Switching a policy off deletes nothing.** It removes the configuration and
  the schedule; what has already been written stays.
- **A preview's database is never backed up.** It is a fresh, empty database
  declaring `dataProvenance: synthetic`, and archiving one is pure cost. That
  is structural rather than a default: a preview's database is a resource of
  its own, built from the shape of the claim's and never from its
  configuration.

A database this platform *found* rather than provisioned is never written to
either — the claim says so, naming whoever runs it as the one backing it up.

**CLI.** No command carries this. It is set once when a claim is created and
otherwise read on the claim, so `kitchen api POST /claims` and `kitchen api
GET /claims/<name>` carry it from a terminal, which is exactly the fallback
`kitchen api` exists for. [docs/BACKUP.md](../BACKUP.md#the-databases-the-platform-runs-itself)
is the whole of what it configures.

## Recovering the data to a moment in the past

Neither supported provider can rewind a database in place, and neither needs
to. Neon branches at a parent timestamp; CloudNativePG bootstraps a new
Cluster from the claim's own archive at a `recoveryTarget`. Both hand back a
**second** database holding the old data. So the operation this API offers is
*recover to a copy, then decide*, and it is two calls rather than one:

| | What it does | Who |
|---|---|---|
| `POST /claims/{name}/recoveries` | Makes a copy holding the data as it was at a moment, with an address of its own. Nothing the application reads changes | `developer` |
| `POST /claims/{name}/recoveries/{recovery}/promote` | Makes that copy the claim's binding. Every environment reading the claim rolls onto it | `admin` |

That split is not a compromise forced by the providers, it is the better
design: the original is untouched while somebody looks at the copy, which is
the only way to find out whether the timestamp was the right one; cutover is a
deliberate act with its own confirmation rather than a side effect of choosing
a time; and getting it wrong twice costs another copy, not the database.

### The window is read, never declared

```sh
curl -sS -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/claims/shop-db/recoveries
```

```json
{
  "claim": "shop-db",
  "available": true,
  "reason": "neon can reconstruct this database to any moment inside the window",
  "window": {
    "earliest": "2026-08-24T09:12:00Z",
    "latest": "2026-08-31T09:12:00Z",
    "observedAt": "2026-08-31T09:12:00Z"
  },
  "recoveries": []
}
```

The window is the provider's own answer, read on every reconcile and reported
on the claim's status. It is **never** a capability somebody declares on the
Connection: whether a provider can do this is a fact about the
implementation, and a declared capability is one somebody can declare falsely.
Same rule as residency: observed, never declared. What each provider is
answering with differs, and the difference is worth knowing:

| Provider | Earliest | Latest |
|---|---|---|
| `neon` | the project's own history retention — hours on the free plan, up to weeks on a paid one | now: the history is continuous up to the present |
| `cnpg` | the database's `firstRecoverabilityPoint`, which is also the [first recoverable point](#backing-up-what-a-claim-provisioned) the backup policy publishes | where the write-ahead log has been **shipped** to, not the present moment: one `archive_timeout` back while archiving is healthy, and the last base backup while it is not |

A claim that cannot be recovered says so and offers nothing, in the provider's
own words rather than as a greyed-out button:

```json
{"claim": "shop-db", "available": false,
 "reason": "claim cannot be satisfied: recovering a database this cluster runs means bootstrapping a new one from its archive, and kitchen-shop-db has no backup policy to archive to. Give the claim one — spec.backup, or the platform's own backup destination, which every claim inherits — and the window follows its first base backup",
 "recoveries": []}
```

Each such sentence names what would change it: a provider that cannot do it
at all (there is no history to reach back into), a CloudNativePG database with
no backup policy — a preview's database is always this one, since a preview is
built from the shape of its parent and never carries an object store — a
database that was **handed** to this platform rather than created by it, whose
archives are whoever runs it's, and a policy whose first base backup has not
been taken and read back yet. A timestamp
outside the window is refused here, with the window in the refusal, rather
than at the provider:

```json
{"error": "2026-07-30T14:05:00Z is outside what this claim can be recovered to: its provider can reach back to 2026-08-24T09:12:00Z, and no further forward than 2026-08-31T09:12:00Z"}
```

### Recovering

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  -d '{"at": "2026-08-30T14:05:00Z", "name": "before-the-migration"}' \
  https://kitchen.apps.example.com/api/v1/claims/shop-db/recoveries
```

`at` is the whole of the request — RFC 3339, and nothing else, because a
timestamp whose format the API guessed is a recovery to the wrong moment.
`name` is optional and identifies the copy on the claim; absent, it is derived
from the moment. The answer is `202`: the operator makes the copy and writes
its binding after the response has gone out, and the copy appears on the list
as `Pending`, then `Ready` with a `secret` of its own, or `Failed` with the
provider's own words.

**A copy inherits the claim's classification and the provider's provenance.**
A recovery is a new place the same data lives, so it carries the same
`dataClass`, and a point-in-time recovery of a production database is
production data at an earlier moment — `provenance: production`, correct by
construction rather than by policy.

**Discarding one** is `DELETE /claims/{name}/recoveries/{recovery}`, also
`202`: the copy and its data go. Discarding the copy the claim currently binds
is refused with a `409` — that is not a discard, it is taking the
application's database away — and the way out is to promote something else
first.

**What the copy actually is, for a database this cluster runs.** A `cnpg`
recovery is a second CloudNativePG Cluster beside the first, in the platform's
database namespace, bootstrapped from the claim's archive with
`recoveryTarget.targetTime` set to the moment asked for. It is built from the
source's own shape — the same image, the same storage size and class, the same
number of instances — because a copy somebody promotes is production, and it
takes several minutes to fetch a base backup and replay the write-ahead log
over it, which is what `Pending` means here. Two details are decisions rather
than defaults:

- **It archives to the same destination under a prefix of its own**, and
  inherits the source's base backup schedule once it is serving. A recovery
  that carried no policy would become, the moment it was promoted, a
  production database with nothing behind it — and CloudNativePG refuses to
  share one archive prefix between two databases anyway, since the second
  would write over the first.
- **A copy is not a preview.** It is not parked when the project's previews
  park and it does not count against the project's preview ceiling, exactly
  like the database it was recovered from: both are real databases with real
  cost, which is why every copy stays visible on the claim and on this
  endpoint rather than being reaped on a timer.

### Promoting, and what it displaces

```sh
curl -sS -X POST -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/claims/shop-db/recoveries/before-the-migration/promote
```

`202`, and `admin` on the claim's project — the same role `deletionPolicy:
Delete` needs, and the same role that may delete the whole project. It is a
handler condition rather than a row in the route table, exactly like that one,
and the refusal names the role and what it does:

```json
{"error": "you have developer on shop; promoting a recovery needs admin: it replaces the database every environment of this project reads, and the one it displaces is kept but no longer bound"}
```

The dashboard confirms it by typing the claim's name, which is the gate
deleting a project has and for the same reason. It lands in the audit log
before anything is written, so a promote the log cannot record is a promote
that does not happen (`503`).

**The displaced database is kept.** Under the same reasoning that makes
`deletionPolicy: Retain` the default — destroying data is opted into, never
implied — a promote leaves what it replaced where it is, listed under
`retained` with what displaced it and when. Reaping it is a separate
deliberate act, because a promote is exactly the moment somebody might have
chosen the wrong timestamp. Nothing on this surface removes it; deleting the
claim under `Delete` is what eventually does.

**Cutover ordering: the binding is rewritten and the environments roll.** The
platform does not stop them first. Scaling every environment of a project to
zero, cutting over, and scaling back up is the conservative answer and it was
considered; what is chosen is the rolling one, for two reasons. An outage the
platform starts on its own has no bound on how long it lasts if the roll then
fails — which is the worst possible minute to discover that. And the thing a
scale-down would protect against, writes landing in the displaced database
during the cutover, is exactly what **retaining** that database keeps
readable. So the window is one rolling deploy wide, some pods are still
writing to the old database inside it, and both facts are said on the
confirmation rather than left to be discovered.

**A promote moves the binding and not the claim's record of its database.**
`status.instanceId` still names the database the claim was provisioned with,
which is what `retained` is about — so the backup policy on this claim goes on
being applied to that database, and a *further* recovery is taken from that
database's history and not from the promoted copy's. The promoted copy is not
unprotected by it: a `cnpg` copy carries its own archive and inherits the
schedule, and a Neon one is inside the same project's continuous history. It
does mean the honest way to leave a promoted copy as the claim's database for
good is to treat the recovery as the incident it came from and re-claim, and
that is stated here rather than discovered from a window that reaches back
into a database nobody is writing to any more.

### What this does not answer

Three questions the design leaves open, answered here as narrowly as they can
honestly be, so that nothing reads as a promise:

- **Recovering a claim that no longer exists.** It cannot be done through this
  API, and that is deliberate rather than pending. Every route here addresses
  a claim; a deleted claim has no route, and a route that reached objects the
  platform no longer has a record of would be a way to bind one project to
  another project's retained data — which is the thing
  [rebinding](#rebinding-a-retained-resource) exists to prevent. Under
  `Retain` the database is still at the provider under `kitchen-<project>-<claim>`,
  and the way back to it is to claim that name again in that project, which
  rebinds; the recoveries then work from there. Under `Delete` it is gone, and
  nothing recovers it.
- **Whether copies expire.** They do not. A copy is a real database with a
  real cost, and one forgotten after an incident is production-classified data
  nobody is watching — but the platform reaping data on a timer is exactly
  what `Retain` says it does not do. What it does instead is make them
  impossible to lose track of: every copy is on the claim, on this endpoint
  and on the claim's screen, with its class and its provenance next to it. An
  expiry, if it is ever built, is a policy somebody sets and not a default.
- **Recovering to a transaction rather than a moment.** `targetTime` is the
  useful one and the only one offered. A log sequence number or a transaction
  id is a provider's vocabulary, not a claim's, and neither is knowable from
  anywhere the dashboard can see.

The CLI reaches all four routes through `kitchen api`, as it does the rest of
this surface; see [CLI.md](../CLI.md).

## A binding is reconciled, not written once

**What a binding holds is composed on every reconcile and written whenever it
differs from the Secret that is there.** It used to be composed once, when the
resource was provisioned, and never again — so everything a later release put
into a binding reached the claims made after it and no claim made before it, in
silence. `sslmode=require` is the one that made it visible: the installations
carrying the most data were exactly the ones the fix passed over.

A binding that does change **rolls the workloads reading it**, immediately and
with the reason in the activity feed — the same machinery a rotated credential
goes through, because a connection string that has changed and a password that
has changed are the same event to an application. There is deliberately no way
to defer it to the next deploy: a binding the platform is keeping in step and a
pod running on the previous one is the state this exists to end.

Three limits on that, all deliberate:

- **A `postgres` or `redis` claim already bound never loses its binding to a
  recomposition that failed.** A provider restarting, an API that cannot be
  reached, a requirement that stopped being satisfiable: none of them un-make
  the database the application is reading, so the binding stands, the claim
  stays `Bound`, and the reconcile is requeued to try again.
- **An `objectStore` binding is kept in step by its store's half alone** —
  `endpoint`, `publicEndpoint`, `region`, `forcePathStyle`, `caCert` and `caCertFile` — and never recomposed
  whole. A store that mints a credential per bucket mints a *new* one every
  time it is asked, so recomposing would rotate every bucket's key on every
  reconcile and roll every pod reading it, for ever.
- **A claim that has [promoted a recovery](#promoting-and-what-it-displaces)
  binds that copy**, and the promotion keeps writing it. Recomposing the
  claim's own database over it would be two writers taking turns and every
  environment rolling between two databases for as long as both ran.

The claim also **watches its own binding Secrets**: deleting one moves nothing
on the claim, so without the watch it was written again by whatever happened to
reconcile the claim next — minutes, while the pods that had already been rolled
onto it sat in `CreateContainerConfigError`.

A **preview's** binding is composed when its branch is made and not recomposed
after that. A preview lives as long as its pull request, so it is never the
years-old binding this is about.

## Rebinding a retained resource

`deletionPolicy: Retain` is the default for every type that provisions data,
which means deleting a claim usually leaves a database, a bucket, a cache
instance or a stopped Inngest server's stores behind at the provider. What a *later* claim may be bound to is
therefore a question about data, and it is answered by the provider-side
name.

**The name carries the project.** Every object the platform provisions is
named `kitchen-<project>-<claim>`, cut to whatever the provider's own budget
is with a digest of the whole replacing what was cut, and labelled or tagged
`kitchen.bermos.dev/project` — a label on a CloudNativePG `Cluster` or a
Valkey instance, a tag on a bucket, and for Neon the name alone, because its
API has nowhere else to put it. A claim looks up the name and, where the
provider records one, checks the project: an object whose recorded project is
not the claim's is **refused**, with the provider's sentence on the claim's
`Ready` condition and nothing created in its place. So a claim of the same
name in a second project against the same connection is given a resource of
its own; it never binds to the first project's data.

A claim already bound keeps the name it is bound to — `status.instanceName`,
which the answer carries. A resource provisioned before the project was in
the name is addressed by the old name for as long as the claim exists, because
renaming it would leave its data behind and hand the application an empty one.

**An object named before the project was in the name is never adopted
silently.** Nothing records whose data is in it, so a claim that finds one
fails with `InstanceNotAdoptable` on its `Ready` condition, naming the object.
Nothing is created and nothing is destroyed. An operator who knows whose it is
hands it over by naming it on the claim:

```sh
kubectl annotate resourceclaims.kitchen.bermos.dev <claim> -n kitchen-system \
  kitchen.bermos.dev/adopt-instance=<the object's name>
```

The next reconcile binds to it and records the project on it, so it is asked
for once. It is deliberately the one thing here that is not an API call: this
endpoint takes no annotations from a request body, so nobody can ask for
another project's data through it. Deleting the object at the provider is the
other way out, and is the right one for an orphan nobody wants.

## What a preview gets, and what a claim costs the workload

A preview environment gets a copy of production's database from Neon, an
empty one from CloudNativePG, and an empty bucket of its own from an object
store. Both are correct, and the difference between
them is the difference between a preview that can read production data and
one that cannot — so it is not decided inside each provisioner. Every
provider **declares** it, in code next to the implementation, and the
platform records the declaration on the claim, shows it where a dependency
is chosen, and generates the matrix below from it. A declaration that moves
without this page moving with it fails `make test`.

**Preview mode** is what a claim binds to in a preview environment:

| mode | meaning |
|---|---|
| `branch` | a cheap copy of production's data under its own address — production-derived, and declared so |
| `fresh` | a new, empty resource of the same shape, created with the preview and torn down with it — `synthetic` |
| `shared` | the production resource itself: the preview reads and writes what production does |
| `none` | no binding in previews; the claim's status says why |

`shared` is the one that matters. It is what everyone does informally, and
it is how a preview writes to production, so a claim through a provider
that holds data has to ask for it by name: `"previewMode": "shared"`. It is
never a default and never inferred.

**And the two things a claim can do to the workload that reads it**, because
both are otherwise invisible until they bite: whether the environment can
still scale to zero (`keepsPodsRunning`), and whether it forces a recreate
on every deploy, giving up zero-downtime deploys (`forcesRecreate`). The
environment reconciler acts on both — the `ScaleToZero` condition names the
claim, and the Deployment's strategy is set — and the claim's answer carries
them so the screen can say so before the claim is made. The `inngest` type
is the first to declare `keepsPodsRunning`, and since scale to zero is a
project-level policy the cost is the whole project's: the project settings
say so, next to the switch that would otherwise decide it. It is also the
first type where a claim overrides its provider's declaration: the flag is
a property of *connect*, not of Inngest, so a claim in `mode: serve` through
a self-hosted server declares `false` and keeps the project's scale to zero.

**And what an idle preview does to it** (`canIdle`, `idleReason`). A preview
environment that scales to zero takes its dedicated backing services down with
it and brings them back on wake, where the provider can — the CloudNativePG
Cluster behind a preview's database is hibernated (its pods go, its volume
stays) and an in-cluster Valkey's StatefulSet is scaled to zero. That is where
the arithmetic actually costs: an open pull request nobody has looked at for a
week is a preview parked at no pods with a database still running beside it,
once per claim.

The signal is the environment's own, not a second timer: `status.idle` on the
Environment is "allowed to scale to zero, and scaled to zero", so the database
goes down on the same event the web process does and comes back on the same
one. Waking is not waited on — the request that woke the environment may well
arrive before Postgres is accepting connections, which is the ordinary cold
start every scale-to-zero platform has and what an application's connection
retry is for.

A provider that cannot park says so rather than being asked: Neon suspends its
own compute, a bucket and a volume are storage with nothing to park, an OAuth
client runs nothing, and an Inngest branch environment is Inngest's to run. The
sentence is on the claim as `status.idleReason` either way, because "this
preview's database is still running" is otherwise invisible until the node
notices. A claim whose previews bind production's resource (`shared`) or
nothing (`none`) parks nothing whatever its provider can do: there is no
resource of the preview's own, and an idle preview must never be able to take
production's down.

### What a stage gets

A stage of the project's promotion pipeline gets **a resource of its own** from
a claim: a second database, cache, bucket, volume or Inngest environment, made
the way production's is rather than the way a preview's copy is. It starts
empty, with the same version, extensions and size. It follows the claim's
`deletionPolicy`, and its binding is kept up to date like production's.

`sharedWithStages` on the claim names the exceptions: the stages that read
production's resource instead. It can be given when the claim is created, and
changed for one stage at a time afterwards:

```
PUT /claims/shop-db/stages/shop-staging
{"shared": false}
```

`shared` is required. The answer is the claim, `202`; `200` when nothing was to
change. Giving a stage its own keeps it on production's until the new resource
is ready, and then restarts it there. Going back to sharing restarts it on
production's and **keeps** the resource it had, which is what it returns to if
it stops sharing again. Every change is in the audit log. It answers `409`
while the platform has not yet worked out what the stages of a claim read,
which is a moment after an upgrade or a create.

| Type | A stage's own |
|---|---|
| `postgres` on CloudNativePG | its own cluster |
| `postgres` on Neon | its own Neon project, holding none of production's rows |
| `redis` | its own instance, or its own logical database at an external server |
| `objectStore` | its own bucket and credential |
| `volume`, provisioned | its own volume, empty |
| `volume`, bound to existing storage | the same volume read-only, or none where only one pod can attach it |
| `inngest`, self-hosted | its own server |
| `inngest`, Inngest Cloud | the Inngest environment named after the stage, with keys of its own. Inngest has no way to create one for you, so until it exists the stage runs without keys and the claim says so |
| `oidcClient`, `service` | nothing: the sign-in client is shared, and a binding reaches what the provider's owners decided |

**A claim that existed before stages had resources of their own** keeps every
stage it had on production's: the upgrade writes them into `sharedWithStages`,
nothing restarts, and each is moved by the same call when somebody decides to.

A claim answers `stages`, one entry for each stage:

```json
{"environment": "shop-staging", "reads": "production", "shared": false,
 "hasOwn": false, "reason": "Provisioning", "message": "the database is being created"}
```

`reads` is what the stage reads now — `production`, `productionReadOnly`, `own`
or `nothing` — and `shared` is what was asked for, so the two differ while a
stage is being moved. `hasOwn` says it has a resource of its own whether or not
it reads it, `instanceName` what the provider calls it, and `dataProvenance`
and `residency` are the provider's declarations about that resource rather than
production's. The claim's `StagesReady` condition says whether they all are.

A stage's resource is never removed because the stage left the pipeline, was
deleted, or went back to sharing. `DELETE /claims/{name}/stages/{environment}`
is what destroys it, with its data; until then the entry stays, with
`removed: true` once the environment is no longer a stage. It needs `admin` and answers `202`, or
`409` while the stage still reads it.

Production always reads the claim's own resource, so the pipeline cannot
quietly change which data that is:

- A production environment that becomes a stage is added to
  `sharedWithStages`, and keeps reading what it read.
- A pipeline that would make a stage with its own data the production
  environment is refused with `409`, naming the claims. Have the stage share
  production's from each of them first.

The platform does not back up a stage's own database, and recovery to an
earlier moment covers production's alone.

### What a volume claim could bind

`GET /claim-volumes` answers what is actually in the cluster, for the moment
somebody is writing a `volume.source: bind` claim. A bound volume is *named*
— the whole point is that it existed before the cluster did — and a name
typed from memory is the failure this route removes.

```sh
curl -sS -H "authorization: Bearer $TOKEN" \
  https://kitchen.apps.example.com/api/v1/claim-volumes
```

```json
{
  "persistentVolumes": [
    {
      "name": "nas-media",
      "capacity": "12Ti",
      "accessModes": ["ReadOnlyMany", "ReadWriteMany"],
      "phase": "Available",
      "identity": "nfs://nas.lan/export/media",
      "heldBy": ["sonarr/media"],
      "managedByKitchen": true,
      "writable": false,
      "readable": true,
      "note": "another project already writes this storage, and one filesystem has one writer. Mount it read-only, or ask for a volume of its own"
    }
  ],
  "persistentVolumeClaims": [
    { "name": "plex-config", "project": "plex", "capacity": "50Gi",
      "accessModes": ["ReadWriteOnce"], "phase": "Bound",
      "persistentVolume": "pvc-8f2c…", "managedByKitchen": true }
  ]
}
```

`writable` and `readable` are the two questions that decide whether a claim
can be written against a volume at all, answered before the claim is made
rather than as a refusal afterwards; `note` is why a mount is refused where
one is, in the words the claim would answer with. A volume that cannot be
bound is still listed, with the reason — a name somebody was told to use must
not simply fail to appear.

`managedByKitchen` marks a volume the [platform wrote itself](volumes.md),
and those come **first** in `persistentVolumes`. They are the ones it can
vouch for: it knows what they point at, and it knows their reclaim policy
retains the data. Anything else on the cluster is still offered — the list
hides no storage — and simply carries none of that. The ordering is the
API's rather than the form's, so every caller of this route gets it.

**It is a list of storage, not a list of anybody's data**, which is why it is
not the operator's alone: a PersistentVolume is cluster-scoped and holds no
credential, and a developer who cannot see it cannot write the claim that
mounts it. What it does not leak is *whose* it is — a volume held by a
project the caller cannot see is listed as held by `another project`, and the
holding claim is named only where the caller could have read that claim
anyway. The `persistentVolumeClaims` half is narrower still: only the
application namespaces of projects this caller can see, because a project's
own namespace is the only one whose claims it may bind.

The CLI reaches it with `kitchen api GET /claim-volumes`.

### What can be claimed

`GET /claim-types` answers this table for the dashboard, with the same rows.
The CLI reaches it with `kitchen api GET /claim-types`; nothing else in the
CLI needs it, because no command creates a claim — an `objectStore` or
`volume` claim is made the way every other is, `kitchen api POST /claims`
with the body above.

<!-- generated by hack/gen-claim-matrix from internal/provider/declarations; do not edit -->
| Type | Provider | Previews get | Scale to zero | An idle preview's own | Deploys |
|---|---|---|---|---|---|
| `postgres` | `neon` | `branch` — a copy-on-write branch of production's data under its own address — cheap, and production-derived: the branch declares provenance production | unaffected | **stays as it is** — Neon suspends a branch's compute itself once it goes quiet and resumes it on the next connection, so the platform has nothing to ask for and asks for nothing | unaffected |
| `postgres` | `cnpg` | `fresh` — a new, empty database with the same version, extensions and storage, never a copy of production: the branch declares provenance synthetic | unaffected | **parks with it** — a preview's Cluster is hibernated with it — the pods go, the volume and everything on it stay — and is woken by the same signal that wakes the application | unaffected |
| `oidcClient` | `kitchen` | `shared` — every environment signs in through the project's one client; the operator keeps its redirect list in step as previews come and go, and a client holds no data | unaffected | **stays as it is** — an OAuth client is a record at the issuer and runs nothing, so an idle preview parks nothing here — and the client is the project's, shared by every environment | unaffected |
| `objectStore` | `s3` | `fresh` — a new, empty bucket of the preview's own with its own credential, versioned when production's is and torn down with the preview: the branch declares provenance synthetic | unaffected | **stays as it is** — a bucket is storage and no compute, so there is nothing to park: an idle preview's bucket costs what its objects cost and not a byte more | unaffected |
| `volume` | `storageClass` | `fresh` — a new, empty volume of the same size and class, never a copy of production's: the preview declares provenance synthetic | unaffected | **stays as it is** — a PersistentVolumeClaim is storage and no compute, so there is nothing to park: an idle preview's volume costs its capacity and nothing else | **recreate, with downtime** — a ReadWriteOnce volume attaches to one pod at a time, so the process mounting it runs one replica and is deployed by stopping the old pod before starting the new one — a rolling update would leave the new pod waiting in Multi-Attach for a volume the old pod never releases. Every deploy of that process has a gap in serving; a StorageClass detected to support ReadWriteMany lifts both |
| `volume` | `boundVolume` | `shared` — the same volume, mounted read-only: a preview of an application whose data is the point of it reads exactly what production reads and cannot change any of it. A ReadWriteOnce volume gives previews nothing instead — production has it, and it attaches to one pod at a time | unaffected | **stays as it is** — the volume is not the platform's to park: it existed before the claim and outlives it, and an idle preview mounting it read-only costs nothing either way | **recreate, with downtime** — a volume mounted ReadWriteOnce attaches to one pod at a time, so the process mounting it runs one replica and is deployed by stopping the old pod before starting the new one. The claim declares its own access mode, and ReadOnlyMany or ReadWriteMany lifts both |
| `inngest` | `inngest` | `branch` — an Inngest branch environment of the preview's own — its own event stream, function set and run history, empty rather than a copy of production's, selected by INNGEST_ENV on the account's shared branch keys; archived, not deleted, when the preview goes | **blocked** — a connect worker holds an outbound WebSocket to Inngest's gateway that never crosses the interceptor, so nothing can tell when it is idle — and scale to zero is a project-level policy, so every environment of the project keeps its pods, previews included | **stays as it is** — the branch environment is Inngest's to run and this platform has no lever on it; the worker that reads it never idles either, for the reason beside this one | unaffected |
| `inngest` | `inngestSelfHosted` | `fresh` — an Inngest server of the preview's own, run in this cluster — its own event stream, function set and run history, empty rather than a copy of production's, on its own storage; created with the preview and destroyed with it, which is what keeps one pull request's events from triggering another's functions | **blocked** — in connect mode, where the worker holds an outbound WebSocket to the server's gateway that never crosses the interceptor — and scale to zero is a project-level policy, so every environment of the project keeps its pods. A claim in serve mode declares otherwise: the server is in this cluster and calls the environment's own URL, so the call crosses the interceptor and wakes it, and the project keeps its scale to zero | **parks with it** — the preview's server is scaled to no pods with it and back up on wake; the volume its runs and its queue are on survives the park, so a preview that wakes finds the work it left | unaffected |
| `redis` | `valkey` | `fresh` — a new, empty instance of the preview's own, configured like production's and torn down with the preview: the branch declares provenance synthetic | unaffected | **parks with it** — a preview's instance is scaled to no pods with it and back up on wake; a queue's volume survives the park, and a cache holds nothing it cannot recompute | unaffected |
| `redis` | `redis` | `fresh` — a logical database of the preview's own at the same server, allocated to it alone and handed back when the preview closes: the branch declares provenance synthetic — it never holds production's keys, though a server the platform does not run cannot be emptied, so a database is handed out again only once every untouched one is gone | unaffected | **stays as it is** — a logical database at a server this platform does not run: there is no process of the preview's own to park, and the server stays up for every other claim on it | unaffected |
| `service` | `project` | `shared` — a preview calls a running environment of the provider rather than a resource of its own; which environment that is, or whether it reaches one at all, is the provider environment owners' declaration (serves.consumers) | unaffected | **stays as it is** — a binding is an address and runs nothing, so an idle preview parks nothing here; the workload behind the address is the providing project's and idles on its own terms | unaffected |
<!-- end generated -->

### Choosing on the claim

`previewMode` on a claim is one of the provider's own mode, `shared`, or
`none`; empty takes the provider's declaration. A mode the provider cannot
give — `fresh` from Neon, `branch` from CloudNativePG — is refused here with
what the provider does give. The one exception to "empty takes the
declaration" is a provider that declares `shared` for a type that holds
data: previews then get `none`, and the claim's `previewReason` names the
`previewMode: shared` that would accept it.

The answer carries what was resolved: `previewMode` and `previewReason` are
the reconciler's decision and the sentence behind it, `previewChoice` is
what the claim asked for, and `keepsPodsRunning` and `forcesRecreate` are the
provider's declarations about the workload. All of it is on the claim's
status too, which is what a preview's workload, the policy engine and the
screen act on.

A preview of an `inngest` claim through an Inngest Cloud connection binds the
account's shared branch keys with `INNGEST_ENV` naming its own branch
environment, which is what routes its events and functions apart from every
other preview's. Through a self-hosted connection it binds a whole server of
its own — its own address and its own keys — because a self-hosted Inngest has
no environments to route with.

A preview of a claim whose mode is `none` deploys **without the variables
read from it**, and its `ClaimsBound` condition says which claim and why,
rather than the environment failing. A preview of a `shared` claim reads the
production binding. A preview of a `branch` or `fresh` claim waits for its
own binding, exactly as an unbound claim is waited for.

Claims written before providers declared carried `previewBranching: true`
to ask for a resource of the preview's own; it still reads as that, which is
now the provider's default. A claim that carried nothing used to give its
previews production — after upgrading, its previews get the provider's
declared mode instead, and `previewMode: shared` restores what it had.

Deleting a claim answers `202`: the operator's finalizer still has branches,
preview buckets, binding secrets, the registered client, the branch
environments to archive and — under `Delete` — the database or the bucket
itself to remove. Deleting a `Delete`-policy claim asks for `admin` rather
than `developer`, because that last item is the data
([above](#destroying-the-data-is-the-admins)).

