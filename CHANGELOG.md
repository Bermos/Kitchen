# Changelog

## [0.49.0](https://github.com/Bermos/Kitchen/compare/v0.48.0...v0.49.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* **previews:** auto-pause is on by default. Within ten minutes of the upgrade the operator's first sweep pauses every existing preview with no deploy for a week: its workloads go to zero, and its Release stops being kept by retention, so it is pruned on the project's next retention pass if it is past the count, together with whatever the platform reclaims for a pruned Release. Resuming such a preview then rebuilds its pull request's head. Set `kitchen.previews.pauseAfter: 0s` for the upgrade to postpone it; see "Upgrading to previews that pause themselves" in the chart README.
* **registry:** registry.retention.keepTags and keepPushedWithin are removed and an override of either is ignored; delay and gcInterval drop from 24h to 1h. The first pass after the upgrade removes every tag in the bundled registry that no Release or unfinished build needs — images of pruned Releases and failed builds, caches nothing reads, their attestations, and any tag shaped like a commit (7-40 hex characters) whoever pushed it. How much the registry keeps now follows kitchen.builds.releaseRetention. The chart README's "Upgrading to a registry the platform prunes" says what to check first.
* **auth:** a personal key issued by 0.41.0 holds nothing until it is reissued. That release wrote the credential at the identity provider and nothing on the platform, because there was nothing yet to narrow; a key now holds what its entry on the Kitchen singleton says, and a key with no entry is refused rather than read as unrestricted — which is what makes removing an entry a revocation. Such a key reads as unrecognised in `kitchen keys list` and on the Account screen.
* **environments:** an Environment serves no consumer until its owners say so, so every existing `service` claim stops resolving on upgrade — the claim goes Failed with the sentence that fixes it, and the consumers' workloads deploy without the binding's variables rather than failing. After upgrading, declare who may bind on each environment an offering is served from: `kitchen api PATCH /environments/<name>/requirements --data '{"serves":["production"]}'`, adding "preview" and "stage" for the classes of consumer that environment is meant to answer. `status.secretName` on a service claim now names the first class that resolved rather than "the binding", and the claim's audit detail `environment` (a string) is now `environments` (a class-to-environment map).
* **environments:** a promotion stage's environment moves from `<project>.<baseDomain>` to `<project>-<stage>.<baseDomain>` on the operator's first pass after upgrade. Installations running a staged pipeline had two environments claiming production's hostname and one of them silently won; after this, each answers at its own. Production's address is unchanged, as are custom Domains, which point where they are pointed. Anything that hard-codes a stage's generated URL — an OIDC redirect URI registered by hand, a webhook receiver, a bookmark — needs the new address; the operator re-registers the redirect URIs an oidcClient claim manages once the stage republishes.
* **security:** archives are encrypted by default, so an installation that already has a backup destination and no encryption key stops uploading until it supplies one — `PUT /platform/backup/destination` with `encryption.key`, or the Backup screen — or says `encryption.mode: none` to keep writing them in the clear on purpose. The Kitchen's BackupReady condition names which of the two it is waiting for. A destination whose endpoint is not https is refused on its next write and reported on the condition until it is fixed or admitted with `allowInsecureEndpoint`.
* **platform:** `Project.spec.source` is a union. A repository now lives under `source.git` rather than directly on `source`, and `spec.registry` is optional and refused on a project whose source is an image. A Project stored in the old shape reads as having no source at all, so an existing installation's Projects have to be rewritten into `source.git` once.
* **platform:** `ProcessSpec.Previews` is now `*bool`, so that an absent value can mean "the default for this type" — off for a worker and a scheduled job, on for a service — and `false` can mean false. The wire shape is unchanged and stored objects read identically; Go code reading the field directly should call `PreviewsEnabled()` instead.
* **operator:** spec.scaleToZero.install, spec.databases.install and spec.databases.operatorNamespace are removed from the Kitchen object, along with status.scaleToZero and status.databases. The chart values scaleToZero.install.enabled and databases.install.enabled keep their names and their meaning — they grant the install account — and the operator seeds an Addon asking for the install, so an installation that had both set keeps installing. An installation that granted the account without setting the singleton field will now install; set spec.install false on the seeded Addon to keep it from doing so. The two roll-up conditions, ScaleToZeroReady and DatabasesReady, stay on the singleton.
* **claims:** a claim that never said what its previews get used to give them production's binding; its previews now get what the provider declares — a branch from Neon, a fresh database from CloudNativePG. previewMode: shared on the claim restores what it had. previewBranching: true still reads as the provider's own mode.
* **api:** the REST API now enforces the developer/operator split from docs/AUTH.md. A token that could call every route can now call what its account's roles allow. Installations upgrading into this have their operator list seeded from the accounts that exist, so nothing locks itself out — that list should be reviewed and narrowed.
* **api:** `value` and `previewValue` are gone from every environment variable in a response; `set` and `previewSet` report presence instead. Anything reading values out of GET /projects/{name} breaks, and it should have been reading them out of the Secret it wrote them to.
* the collector's ClusterRole now needs nodes/proxy and nodes/pods. Naming the claim behind a filling volume requires the kubelet's /pods endpoint, and a 403 there fails the whole kubelet scrape — CPU and memory collection stop along with the volume metrics. Installs that set collector.rbac.create=false and supply the role themselves must add both grants before upgrading.
* **chart:** the `logs.*` values are replaced by `collector.*`. The chart README carries the old-to-new mapping. Installs that never overrode them need no change.

### Features

* **access:** record who may do what on the objects the access is about ([513403c](https://github.com/Bermos/Kitchen/commit/513403c639211cf46a42ffa29523d77177274fb9)), closes [#103](https://github.com/Bermos/Kitchen/issues/103)
* **addons:** record every addon upgrade as a durable, timestamped object ([#483](https://github.com/Bermos/Kitchen/issues/483)) ([f6a6861](https://github.com/Bermos/Kitchen/commit/f6a6861e40e4b0e77fbaae0ffe9c7a4fae40ac89))
* **api:** a project with no repository declares its workloads here ([#366](https://github.com/Bermos/Kitchen/issues/366)) ([802d0ac](https://github.com/Bermos/Kitchen/commit/802d0acbb459f202e7cdb5506a1d6a9dcfe49a96))
* **api:** answer what is deployed and no longer compliant ([b21bdba](https://github.com/Bermos/Kitchen/commit/b21bdba4f32bdda5dd41e89e6793826e1c657301))
* **api:** answer what supports a critical function, and what breaks without it ([a966752](https://github.com/Bermos/Kitchen/commit/a966752fcde1878d755f0e9c0872ff7e42d7a4cf))
* **api:** answer why a build failed, and tail it off the pod while there is one ([5be044a](https://github.com/Bermos/Kitchen/commit/5be044acb0ff50244ea412764225523971abfb09))
* **api:** classify privileged transitions in the audit log ([73befde](https://github.com/Bermos/Kitchen/commit/73befde20d34d829248030f1cc5fe1c2c79b82c7)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **api:** configure the registry the platform runs for itself ([732cee1](https://github.com/Bermos/Kitchen/commit/732cee10304ff77444512393b7d9d9bf80e1e1b6)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **api:** deploy the commit an environment is on again with today's settings ([#403](https://github.com/Bermos/Kitchen/issues/403)) ([9d826f2](https://github.com/Bermos/Kitchen/commit/9d826f2aec8b8e3536504380f8abb25535a03215)), closes [#392](https://github.com/Bermos/Kitchen/issues/392)
* **api:** detect a repository's layout before the project exists ([878bf47](https://github.com/Bermos/Kitchen/commit/878bf4732d6d8f6565e89498e9f4dd6ceca94ca5))
* **api:** enforce the role model, and tell the dashboard what it may do ([8241e11](https://github.com/Bermos/Kitchen/commit/8241e112c2fe321c0a6799effc8fbd3a79d30f62))
* **api:** export a project's audit pack ([a9a6cca](https://github.com/Bermos/Kitchen/commit/a9a6cca113140fc1fe8938c041ec085479b27fac))
* **api:** ingest OpenVEX documents as signed evidence on the artifact ([2b8a5c7](https://github.com/Bermos/Kitchen/commit/2b8a5c7d8f3d6e982961bcae0e61b1b0d034f2c6)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **api:** let a project hold a credential the platform did not mint ([00d4d2c](https://github.com/Bermos/Kitchen/commit/00d4d2c2940b57ff20917eaccf1df8bb8ff228d3)), closes [#235](https://github.com/Bermos/Kitchen/issues/235)
* **api:** let a vendored project change its image version ([#651](https://github.com/Bermos/Kitchen/issues/651)) ([2451549](https://github.com/Bermos/Kitchen/commit/2451549575290e264a737dc9bed9e8c7aab14b27))
* **api:** link a build, a release and a preview back to the source ([#460](https://github.com/Bermos/Kitchen/issues/460)) ([82be150](https://github.com/Bermos/Kitchen/commit/82be150268b77609159e9db809287ae2157f7ec7))
* **api:** list a git connection's repositories for the project form ([#164](https://github.com/Bermos/Kitchen/issues/164)) ([c1371fe](https://github.com/Bermos/Kitchen/commit/c1371fe9bed458677fbd3375e63dd6bdb476b5dc))
* **api:** make a CI key a member of one project and nothing else ([4c5b3fa](https://github.com/Bermos/Kitchen/commit/4c5b3fa46c7ff3d6261a839ae4571f00a1be7857)), closes [#111](https://github.com/Bermos/Kitchen/issues/111)
* **api:** make projects self-service, and let their admins manage membership ([d0d62a6](https://github.com/Bermos/Kitchen/commit/d0d62a629dfbeac83c6998299a9ce74ef1e8a8de)), closes [#106](https://github.com/Bermos/Kitchen/issues/106)
* **api:** re-check the published versions on demand ([b3e810f](https://github.com/Bermos/Kitchen/commit/b3e810fc25b9956998b00757e8a837991d27916c))
* **api:** read a commit as a subject and a body, and let the dashboard open it ([#260](https://github.com/Bermos/Kitchen/issues/260)) ([3bbf4c8](https://github.com/Bermos/Kitchen/commit/3bbf4c8b625cfbf65eec9d12e9427be4e20998aa))
* **api:** read a variable's own value back, never what it points at ([#606](https://github.com/Bermos/Kitchen/issues/606)) ([68a8318](https://github.com/Bermos/Kitchen/commit/68a83186a85a9ae8f84caf01992a559e8c1aaf77)), closes [#610](https://github.com/Bermos/Kitchen/issues/610)
* **api:** read and change the platform's retention model ([b55b671](https://github.com/Bermos/Kitchen/commit/b55b6711b9e0bdd94e761c5d70f521dea8cf89a8))
* **api:** report the kitchen.json a build read ([9471a05](https://github.com/Bermos/Kitchen/commit/9471a05ff0827d53c8c6304b84fe9827ecaa095f))
* **api:** say what a move between two releases would change ([36ac481](https://github.com/Bermos/Kitchen/commit/36ac4813ee18fcccd975821fd6155a398809afd9)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* **api:** serve a platform update's helm output ([441a3f3](https://github.com/Bermos/Kitchen/commit/441a3f38656df0ace5c92c53fa7386c16dc9e1af))
* **api:** serve the architecture as a graph, declared and observed ([64243d0](https://github.com/Bermos/Kitchen/commit/64243d05b999960fe0cbc6c61eaae0d52670258f))
* **api:** split instance-wide policy environments from project runtime environments ([#618](https://github.com/Bermos/Kitchen/issues/618)) ([ec8ce5b](https://github.com/Bermos/Kitchen/commit/ec8ce5bc3f721ccf4b929ba447fbd6c2b196718b))
* **api:** stop reading environment variable values back ([97797fb](https://github.com/Bermos/Kitchen/commit/97797fb2eb31c4f6bf2741f76fab9143b6c82fc8))
* **api:** the access recertification and identity routes, and kitchen access ([d29e9a0](https://github.com/Bermos/Kitchen/commit/d29e9a091fcf2abebc94ae4b10dfed70aa183751)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **api:** the platform's own health checks are not a project's traffic ([062f860](https://github.com/Bermos/Kitchen/commit/062f86086ba67e974ee58e805f17284753d52d12))
* **api:** write the volume a bound claim needs, so nothing needs kubectl ([#412](https://github.com/Bermos/Kitchen/issues/412)) ([c360586](https://github.com/Bermos/Kitchen/commit/c3605861576a3b2cb855f7dd1cf14f31e9936e47))
* **auth:** a platform credential that holds scopes rather than the operator role ([#542](https://github.com/Bermos/Kitchen/issues/542)) ([10f812c](https://github.com/Bermos/Kitchen/commit/10f812c13b0cb7393ce5461ae3a9b4fe9694eda4))
* **auth:** narrow a personal key to named projects and a role inside them ([#596](https://github.com/Bermos/Kitchen/issues/596)) ([f5f53d5](https://github.com/Bermos/Kitchen/commit/f5f53d51f8ce8e28d1e9413b9fa57e874a9bd43d))
* **auth:** sign in with a passkey, or a password and a code ([#631](https://github.com/Bermos/Kitchen/issues/631)) ([a8263ad](https://github.com/Bermos/Kitchen/commit/a8263ad2bfe7bfc5094642ac68c11d970d86a37e))
* **backup:** a schedule, an off-cluster destination, and a signal when they stop ([#364](https://github.com/Bermos/Kitchen/issues/364)) ([97809af](https://github.com/Bermos/Kitchen/commit/97809afed72271f5df6af799e240fcf01a03cfee))
* **backup:** back the platform up, and restore it ([669a07f](https://github.com/Bermos/Kitchen/commit/669a07f201800e30db3c81be256ef84c127fa9a8)), closes [#74](https://github.com/Bermos/Kitchen/issues/74)
* **build:** a project says which stage of its Dockerfile to ship ([#296](https://github.com/Bermos/Kitchen/issues/296)) ([d9255c5](https://github.com/Bermos/Kitchen/commit/d9255c5ef9292e6a8f86cca723bc348eba51a93d))
* **build:** give a workload's build the auto strategy, and default to it ([#339](https://github.com/Bermos/Kitchen/issues/339)) ([d2c0611](https://github.com/Bermos/Kitchen/commit/d2c0611a3595d13416f14f378512e5f6180816a5)), closes [#305](https://github.com/Bermos/Kitchen/issues/305)
* **build:** skip a build whose source tree has not changed, and record the skip ([#510](https://github.com/Bermos/Kitchen/issues/510)) ([77186f9](https://github.com/Bermos/Kitchen/commit/77186f9cefdb5bba717dae1ebf134e2977213da7)), closes [#500](https://github.com/Bermos/Kitchen/issues/500)
* **chart:** run one OpenTelemetry collector instead of Vector ([9bfe228](https://github.com/Bermos/Kitchen/commit/9bfe22865a71579756aa1bc0aa8438bf858aa8ec))
* **chart:** run zot as the platform's image registry ([69e1f6f](https://github.com/Bermos/Kitchen/commit/69e1f6f37003dc013519dfb42a6771753f887044)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **claims:** a binding to another project's offering is requested, and approved ([#524](https://github.com/Bermos/Kitchen/issues/524)) ([42f583a](https://github.com/Bermos/Kitchen/commit/42f583aa00a9123022390e7da4b9cf92402114e5))
* **claims:** a postgres claim's database is signed by the platform's CA ([#511](https://github.com/Bermos/Kitchen/issues/511)) ([3a51b32](https://github.com/Bermos/Kitchen/commit/3a51b324face691a43419852a4f2bb8cc25e5d13))
* **claims:** a project offers a service, and another project claims it ([#512](https://github.com/Bermos/Kitchen/issues/512)) ([e85eb89](https://github.com/Bermos/Kitchen/commit/e85eb89215acf3bf98694e8f82a71686dd75f37c))
* **claims:** a self-hosted Inngest, one server per environment ([#400](https://github.com/Bermos/Kitchen/issues/400)) ([03ab22e](https://github.com/Bermos/Kitchen/commit/03ab22edcb4f4e9a11aab75bfd1f21b5e65bdb8d))
* **claims:** a workload can claim a volume and say which process mounts it ([#282](https://github.com/Bermos/Kitchen/issues/282)) ([ece6242](https://github.com/Bermos/Kitchen/commit/ece6242e7edc9af0b34bf4afbb0db04378098ce9)), closes [#267](https://github.com/Bermos/Kitchen/issues/267)
* **claims:** an application can ask the platform for a cache or a queue ([#284](https://github.com/Bermos/Kitchen/issues/284)) ([fc9677e](https://github.com/Bermos/Kitchen/commit/fc9677ee0d1d545b10f3f18a39fcbf6a8cb47b82)), closes [#265](https://github.com/Bermos/Kitchen/issues/265)
* **claims:** an application can claim a bucket to put files in ([#281](https://github.com/Bermos/Kitchen/issues/281)) ([89990be](https://github.com/Bermos/Kitchen/commit/89990be5ddc3afd04daad57131dc8885b10f1928)), closes [#266](https://github.com/Bermos/Kitchen/issues/266)
* **claims:** back up the databases this platform runs, and say how far back ([#411](https://github.com/Bermos/Kitchen/issues/411)) ([01953de](https://github.com/Bermos/Kitchen/commit/01953dec184934e00c57daed521f019c3cb6f6c8))
* **claims:** bind a volume the platform did not create, and say who may write it ([#397](https://github.com/Bermos/Kitchen/issues/397)) ([d3d1482](https://github.com/Bermos/Kitchen/commit/d3d1482f2e4457161e910088ebed582fdd610bb8)), closes [#346](https://github.com/Bermos/Kitchen/issues/346)
* **claims:** bound preview environments, and idle their infrastructure with them ([#386](https://github.com/Bermos/Kitchen/issues/386)) ([938f01a](https://github.com/Bermos/Kitchen/commit/938f01abeace6ead48f48aabce3c66ca01cfeee8)), closes [#294](https://github.com/Bermos/Kitchen/issues/294)
* **claims:** declare what a provider does about previews, idling and deploys ([#280](https://github.com/Bermos/Kitchen/issues/280)) ([3e9f404](https://github.com/Bermos/Kitchen/commit/3e9f404f154282e1cfdfc271d42b2891ad0fb81d))
* **claims:** durable background work has a home the platform can provide ([#283](https://github.com/Bermos/Kitchen/issues/283)) ([a18cbff](https://github.com/Bermos/Kitchen/commit/a18cbfffb2d1d57f27edb99b8685e2e330fe48ab)), closes [#268](https://github.com/Bermos/Kitchen/issues/268)
* **claims:** mount a binding's CA, so verify-full is the platform's plumbing ([#461](https://github.com/Bermos/Kitchen/issues/461)) ([7cf8a0e](https://github.com/Bermos/Kitchen/commit/7cf8a0e6a63feb03f3f3643711020a537c2d5f33)), closes [#456](https://github.com/Bermos/Kitchen/issues/456)
* **claims:** recover a claim's data to a moment, where the provider can ([#385](https://github.com/Bermos/Kitchen/issues/385)) ([b3caaba](https://github.com/Bermos/Kitchen/commit/b3caaba610b1ecf9dcfa2c776227eb9d52d2c85b))
* **claims:** recover a database this cluster runs to a moment in the past ([#415](https://github.com/Bermos/Kitchen/issues/415)) ([7abc7e1](https://github.com/Bermos/Kitchen/commit/7abc7e19961f2c00b5225a66f7935f8bce40a8da))
* **cli:** add kitchen topology ([9ee5f70](https://github.com/Bermos/Kitchen/commit/9ee5f700a07ca0cdb2f9aea389abeb406116b168))
* **cli:** create a project from the command line ([d255777](https://github.com/Bermos/Kitchen/commit/d255777d9554c36167b85f5fbbe6c6ccd69df627))
* **cli:** kitchen backup ([629b819](https://github.com/Bermos/Kitchen/commit/629b819441ea90f7de7ad6e943dc3c6a16193416))
* **cli:** kitchen config, for the file before it is pushed ([8437807](https://github.com/Bermos/Kitchen/commit/843780700dbb4bf41e8d7c8700d2738d5667b11e))
* **cli:** kitchen link, deploy, logs, env and rollback, built to be driven ([8b51813](https://github.com/Bermos/Kitchen/commit/8b518134b2cbf5fc1c839b5423e9b6145ba44794)), closes [#76](https://github.com/Bermos/Kitchen/issues/76)
* **cli:** kitchen secret, for the credentials the platform did not mint ([a5a44e6](https://github.com/Bermos/Kitchen/commit/a5a44e62141b976e2587efad06771b65af0b65f0)), closes [#235](https://github.com/Bermos/Kitchen/issues/235)
* **cli:** read and submit exploitability assertions from a terminal ([65bc799](https://github.com/Bermos/Kitchen/commit/65bc799997a8fc121cceb0715d105ac7d8598cc6)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **cli:** read the criticality map and the reverse query from a terminal ([055fb99](https://github.com/Bermos/Kitchen/commit/055fb99554123e391f7204aa21b8d069af724883))
* **cli:** read the platform's retention model from a terminal ([69700cd](https://github.com/Bermos/Kitchen/commit/69700cd2f58b5a0d2c084ee2e94b4453bffe5c0d))
* **cli:** report the release a "go install" built ([e820ce6](https://github.com/Bermos/Kitchen/commit/e820ce6ec7c4f836d1deb0fb99f15605045d23e7))
* **cli:** say why a build failed ([45f3614](https://github.com/Bermos/Kitchen/commit/45f3614bd3314a66e89df4aff8253f92a860b38d))
* **cli:** show what a rollback changes before asking ([039e0af](https://github.com/Bermos/Kitchen/commit/039e0affe2ac11043b2879a074dc164e4a82f5b9)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* **cli:** take a project's audit pack from a terminal ([7f589df](https://github.com/Bermos/Kitchen/commit/7f589df88acdeca5bfca326254d550618ee71dcb))
* **cli:** warn when the CLI is older than the installation ([#535](https://github.com/Bermos/Kitchen/issues/535)) ([12d39ea](https://github.com/Bermos/Kitchen/commit/12d39eab42274d15817308cf8b21b63bdb4b212c))
* **compliance:** a unit's evidence describes every image it ships ([#353](https://github.com/Bermos/Kitchen/issues/353)) ([5f1a3a4](https://github.com/Bermos/Kitchen/commit/5f1a3a49441aeaa0bccf90224d66df90e637bd4c)), closes [#300](https://github.com/Bermos/Kitchen/issues/300)
* **compliance:** answer how a commit arrived on GitLab and Gitea ([#351](https://github.com/Bermos/Kitchen/issues/351)) ([f52e152](https://github.com/Bermos/Kitchen/commit/f52e152cfc2de029e1a9271452b8067e44953def))
* **compliance:** evidence for artifacts the platform did not build ([#375](https://github.com/Bermos/Kitchen/issues/375)) ([15d4f45](https://github.com/Bermos/Kitchen/commit/15d4f45193626e05b54c7fee948995993a45d318))
* **environments:** an environment can be declared before anything deploys into it ([#509](https://github.com/Bermos/Kitchen/issues/509)) ([25b0a89](https://github.com/Bermos/Kitchen/commit/25b0a89faa4d50c1569e9388b67a8155b9461d67)), closes [#491](https://github.com/Bermos/Kitchen/issues/491)
* **environments:** an environment declares who may bind, and service bindings stop until it does ([#517](https://github.com/Bermos/Kitchen/issues/517)) ([b2c78c9](https://github.com/Bermos/Kitchen/commit/b2c78c9bb5bec8ff31a38a84f27314d46770977b)), closes [#494](https://github.com/Bermos/Kitchen/issues/494)
* **gate:** admit a protected preview by project membership, not by being signed in ([5f71367](https://github.com/Bermos/Kitchen/commit/5f71367cfb4963e15eb1073e65ac263f59123dd6)), closes [#110](https://github.com/Bermos/Kitchen/issues/110)
* **git:** implement gitlab and gitea as gitSource providers ([1ef1189](https://github.com/Bermos/Kitchen/commit/1ef11890afd490a8600cba2fd5ebb1b6419a9f0e))
* **git:** report build status back to gitlab and gitea ([cd50259](https://github.com/Bermos/Kitchen/commit/cd50259eafb1ec623e211214791a551f35995770))
* implement the developer/operator split ([c90d526](https://github.com/Bermos/Kitchen/commit/c90d526a1e1ef1dfc6d28bc18f9277f1cbb32e23))
* **notifications:** tell somebody when a deploy lands or breaks ([#395](https://github.com/Bermos/Kitchen/issues/395)) ([4418b2e](https://github.com/Bermos/Kitchen/commit/4418b2e1cc55f47dbe0019b741337daa8e5c5010)), closes [#77](https://github.com/Bermos/Kitchen/issues/77)
* observe every request the edge serves, and tell the operator what is wrong ([#98](https://github.com/Bermos/Kitchen/issues/98)) ([bc2eb73](https://github.com/Bermos/Kitchen/commit/bc2eb738689a5562cce9d98a307f4947509d53fd))
* **operator:** a moved tag is what a push is, for an image this platform did not build ([#368](https://github.com/Bermos/Kitchen/issues/368)) ([9c6f5be](https://github.com/Bermos/Kitchen/commit/9c6f5be18db94305ffd45f56e2d3f1f2bca519f3))
* **operator:** a posture a workload declares for itself, over the project's ([#410](https://github.com/Bermos/Kitchen/issues/410)) ([891f867](https://github.com/Bermos/Kitchen/commit/891f867646f10eae20b23a29d5256f8b6adf7ac8)), closes [#399](https://github.com/Bermos/Kitchen/issues/399)
* **operator:** access recertification cycles, orphan survey and out-of-band detection ([534abdc](https://github.com/Bermos/Kitchen/commit/534abdc4eb3b93c77d0fed2260c01165802ff65e)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **operator:** an application can ask for the security posture its workloads run under ([#291](https://github.com/Bermos/Kitchen/issues/291)) ([694b569](https://github.com/Bermos/Kitchen/commit/694b569a5483ec60ad0c3cfd191560fcc65a1bba)), closes [#276](https://github.com/Bermos/Kitchen/issues/276)
* **operator:** an installation whose builds are legitimately slow can say so ([#343](https://github.com/Bermos/Kitchen/issues/343)) ([e020aea](https://github.com/Bermos/Kitchen/commit/e020aea47f3ad91a9af09c320ce87cb99c6e6d11)), closes [#223](https://github.com/Bermos/Kitchen/issues/223)
* **operator:** an operator sets the ceiling one build may take ([#290](https://github.com/Bermos/Kitchen/issues/290)) ([4c9bc95](https://github.com/Bermos/Kitchen/commit/4c9bc958701cb614896ef55dd53e89c517504ab1)), closes [#278](https://github.com/Bermos/Kitchen/issues/278)
* **operator:** answer where a release is live, and bound how many a project keeps ([#125](https://github.com/Bermos/Kitchen/issues/125)) ([507d38a](https://github.com/Bermos/Kitchen/commit/507d38a34adb6bf0b0bd2ef8ad8de6e7635ce2f0)), closes [#68](https://github.com/Bermos/Kitchen/issues/68)
* **operator:** app sign-on with a ResourceClaim of type oidcClient ([#161](https://github.com/Bermos/Kitchen/issues/161)) ([facf601](https://github.com/Bermos/Kitchen/commit/facf6013fa0d9c73d826588e17234b2e1dfc3468))
* **operator:** ask the builder for provenance and a bill of materials ([acd15d3](https://github.com/Bermos/Kitchen/commit/acd15d39d3e528257f706f6efca21c5b8178f89a)), closes [#128](https://github.com/Bermos/Kitchen/issues/128)
* **operator:** build a commit the way its own kitchen.json asks ([0b07532](https://github.com/Bermos/Kitchen/commit/0b07532e4b672ea4e0026f052b82dd52912ec23e))
* **operator:** build the production branch when a project is created ([c1e811a](https://github.com/Bermos/Kitchen/commit/c1e811a2158935eab766a32138bdcf164acdc8e3))
* **operator:** build with Cloud Native Buildpacks ([462b02c](https://github.com/Bermos/Kitchen/commit/462b02c91f8d10fe780740627e9883406d2a56d0)), closes [#69](https://github.com/Bermos/Kitchen/issues/69)
* **operator:** carry criticality and disruption tolerance on projects and environments ([8ae1010](https://github.com/Bermos/Kitchen/commit/8ae1010696f6ed743bf510f807b377428f7f17dd))
* **operator:** cron jobs and background workers per project ([#189](https://github.com/Bermos/Kitchen/issues/189)) ([b4fc869](https://github.com/Bermos/Kitchen/commit/b4fc869d90fecf497aee35c7e1cc74686347d561)), closes [#78](https://github.com/Bermos/Kitchen/issues/78)
* **operator:** data classification and residency as first-class fields ([#137](https://github.com/Bermos/Kitchen/issues/137)) ([8d9b9f3](https://github.com/Bermos/Kitchen/commit/8d9b9f3f909c99fdaef4f759350455c2cfcab9a5))
* **operator:** detect the framework a repository is built with ([c6092ba](https://github.com/Bermos/Kitchen/commit/c6092ba57fddec926f7c8ee2afdab8015e9183f5)), closes [#69](https://github.com/Bermos/Kitchen/issues/69)
* **operator:** embedded OPA policy engine with reproducible stored decisions ([#132](https://github.com/Bermos/Kitchen/issues/132)) ([69363df](https://github.com/Bermos/Kitchen/commit/69363df3e11d98a22cf0f104d8c3d772d40e9dab))
* **operator:** enforce retention per class in the telemetry store ([b2a79d8](https://github.com/Bermos/Kitchen/commit/b2a79d85e7fbb1e51a3312b9ec5f1975c47e32e6))
* **operator:** environment ownership and eligibility requirements ([#131](https://github.com/Bermos/Kitchen/issues/131)) ([644c02c](https://github.com/Bermos/Kitchen/commit/644c02c98441699e476185d08595a15936c7e366))
* **operator:** establish how a commit was reviewed, and refuse one that was not ([a320cdb](https://github.com/Bermos/Kitchen/commit/a320cdbc81d4b1bb47eeacedb6999008630f2cde)), closes [#129](https://github.com/Bermos/Kitchen/issues/129)
* **operator:** exception and break-glass object with expiry and escalation ([#136](https://github.com/Bermos/Kitchen/issues/136)) ([d8d21f2](https://github.com/Bermos/Kitchen/commit/d8d21f29d0ae813d17020c115dbb5accda136bae))
* **operator:** fill a request's trace id from the edge ([#99](https://github.com/Bermos/Kitchen/issues/99)) ([8023ba5](https://github.com/Bermos/Kitchen/commit/8023ba5ad54cb39bd26f086f177d4517041e2c6c))
* **operator:** fsGroup, so a non-root workload can write the volume it was given ([#355](https://github.com/Bermos/Kitchen/issues/355)) ([3bd3ede](https://github.com/Bermos/Kitchen/commit/3bd3edeb0e6c92d1749a66b2ad81dddc878039b6)), closes [#347](https://github.com/Bermos/Kitchen/issues/347)
* **operator:** give the telemetry store OpenTelemetry's shape ([d24a85d](https://github.com/Bermos/Kitchen/commit/d24a85d3b91e72767daa46598097b46e7db1ebd0))
* **operator:** grow the platform's own volumes on a running install ([#552](https://github.com/Bermos/Kitchen/issues/552)) ([bd6aa1e](https://github.com/Bermos/Kitchen/commit/bd6aa1e5d0ca146c4b4dcdbb6e88fded2727a404)), closes [#533](https://github.com/Bermos/Kitchen/issues/533)
* **operator:** install KEDA and its HTTP add-on for the platform ([29d5b48](https://github.com/Bermos/Kitchen/commit/29d5b48aa73dc098d5ec09d4a5d7164753392b73))
* **operator:** let a project declare its workload a singleton ([7edbf29](https://github.com/Bermos/Kitchen/commit/7edbf2970be2d03aeef51ab0857fbf899cf0263b)), closes [#239](https://github.com/Bermos/Kitchen/issues/239)
* **operator:** let a project say its workload is not request-driven ([839987d](https://github.com/Bermos/Kitchen/commit/839987de1ce84c9c07ce8cefa2a4fc7bfcba90a4)), closes [#240](https://github.com/Bermos/Kitchen/issues/240)
* **operator:** let a worker say two of it must never run at once ([#258](https://github.com/Bermos/Kitchen/issues/258)) ([9e388a0](https://github.com/Bermos/Kitchen/commit/9e388a0e4e6835d83fa2e596fae800a9051d5984)), closes [#250](https://github.com/Bermos/Kitchen/issues/250)
* **operator:** make a declared recovery objective the threshold it fires against ([1197be7](https://github.com/Bermos/Kitchen/commit/1197be7e97e3fbe22c5cbdda2d946373f7ac1104))
* **operator:** measure node clock drift and report it as a component ([10214ff](https://github.com/Bermos/Kitchen/commit/10214ff074669e0dd024a3491380f8f94e4f4537))
* **operator:** name the first operator, and grandfather the installs that upgrade into enforcement ([ea841c5](https://github.com/Bermos/Kitchen/commit/ea841c51dc2013f57873c254255d7667895485f3)), closes [#104](https://github.com/Bermos/Kitchen/issues/104)
* **operator:** one engine installs the platform's dependencies, one Addon each ([#285](https://github.com/Bermos/Kitchen/issues/285)) ([c563995](https://github.com/Bermos/Kitchen/commit/c563995b693fbfdc04440c669cbb62d3eb0c9863))
* **operator:** one retention model for every class the platform keeps ([d021500](https://github.com/Bermos/Kitchen/commit/d02150014b8815f775a2b7dc0e782b9b06bd1e43))
* **operator:** provision Postgres into the cluster with CloudNativePG ([17204bb](https://github.com/Bermos/Kitchen/commit/17204bb69a8cbef3d0e8b518cb737bf27e8cb62f))
* **operator:** publish the bundled object store for presigned URLs ([#611](https://github.com/Bermos/Kitchen/issues/611)) ([f3f16a0](https://github.com/Bermos/Kitchen/commit/f3f16a0283164af8aa7239abe02e880d26df4138))
* **operator:** publish the bundled registry and seed its connection ([525abe9](https://github.com/Bermos/Kitchen/commit/525abe97557566f33eef2905bc4c87923255ae33)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **operator:** re-evaluate every deployed release on a schedule ([0594ece](https://github.com/Bermos/Kitchen/commit/0594ecea344bd6d14ccde7a490bbd050f6e26720))
* **operator:** record what retention expiry removed, once a day ([dece991](https://github.com/Bermos/Kitchen/commit/dece99199f37b8ccb37f7bfa9dcb3724d418c5d9))
* **operator:** record what the platform did, and sign what it built ([d8f874e](https://github.com/Bermos/Kitchen/commit/d8f874eebbfa424f2f2a7289ca07a3abab0ff561))
* **operator:** report what a self-update is actually doing ([20a4a8c](https://github.com/Bermos/Kitchen/commit/20a4a8c3c8838f6620336a7da6687cdc7798996f))
* **operator:** resource claim provider contract with data-class attestation ([#138](https://github.com/Bermos/Kitchen/issues/138)) ([4db593d](https://github.com/Bermos/Kitchen/commit/4db593d566aec8cd713c635152e1baef3b5b395b))
* **operator:** reuse build layers through a cache in the connected registry ([5cf01f6](https://github.com/Bermos/Kitchen/commit/5cf01f60e9ac45a42ae8f39a0a7f436dfd139b6e)), closes [#70](https://github.com/Bermos/Kitchen/issues/70)
* **operator:** run quality gates over every artifact and sign what they find ([f7f3906](https://github.com/Bermos/Kitchen/commit/f7f390647e8dff15605b2cb35177cd04502ec094)), closes [#130](https://github.com/Bermos/Kitchen/issues/130)
* **operator:** say which container failed a build, and what it printed ([9e552b5](https://github.com/Bermos/Kitchen/commit/9e552b5e261623a85ec7ed061241347deb4161f0))
* **operator:** staged promotion pipeline with policy-gated stages ([#133](https://github.com/Bermos/Kitchen/issues/133)) ([2a7babb](https://github.com/Bermos/Kitchen/commit/2a7babb5812194e6eba58f362067b548ba50f7d3))
* **operator:** start the application container with a command and arguments ([1243478](https://github.com/Bermos/Kitchen/commit/1243478b35d87428565e2ceca02a35a51dcb9270)), closes [#237](https://github.com/Bermos/Kitchen/issues/237)
* **operator:** work that runs once per deploy, before the release takes traffic ([#297](https://github.com/Bermos/Kitchen/issues/297)) ([2eac151](https://github.com/Bermos/Kitchen/commit/2eac151e04ec72e6e12b269d63d87e55a12b7bb5))
* **platform:** a project can ship several workloads that deploy and roll back as one ([#295](https://github.com/Bermos/Kitchen/issues/295)) ([dbd45c5](https://github.com/Bermos/Kitchen/commit/dbd45c5b2a9f62ae456cb71676b046804c8572a4)), closes [#271](https://github.com/Bermos/Kitchen/issues/271)
* **platform:** a workload can run an image this platform did not build ([#362](https://github.com/Bermos/Kitchen/issues/362)) ([c63554f](https://github.com/Bermos/Kitchen/commit/c63554ff53a8ea59177af6c537a48baf95aa3d0f))
* **platform:** configure vendored software with a file, not only variables ([#373](https://github.com/Bermos/Kitchen/issues/373)) ([cd22f07](https://github.com/Bermos/Kitchen/commit/cd22f07c8ed9bc2bc5716e55c7129b7a80ce69c3))
* **platform:** prepare a volume before the process that cannot start on it ([#409](https://github.com/Bermos/Kitchen/issues/409)) ([2ccd384](https://github.com/Bermos/Kitchen/commit/2ccd384d0643b879c4c27f2bfdef2e81fc384014)), closes [#348](https://github.com/Bermos/Kitchen/issues/348)
* **policy:** consult ingested OpenVEX statements when judging findings ([a1b0ceb](https://github.com/Bermos/Kitchen/commit/a1b0ceba7dad80e7c25401eb3d12c8a49ecf3af9)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **policy:** materialize the criticality the input has been reserving ([961e6e3](https://github.com/Bermos/Kitchen/commit/961e6e3fbf233b81a51e0d5868d6506d132ea751))
* **previews:** pause a preview nobody is pushing to, and stop it pinning its release ([9fcb3de](https://github.com/Bermos/Kitchen/commit/9fcb3de7b95f645741abdaab4428893ac194c5bc))
* **projects:** an internal project — no route, no public hostname ([#504](https://github.com/Bermos/Kitchen/issues/504)) ([49d067f](https://github.com/Bermos/Kitchen/commit/49d067f81d7473fa3eb12786e61d20093a45009e)), closes [#492](https://github.com/Bermos/Kitchen/issues/492)
* read a claim's process list from the repository, and issue personal keys ([#594](https://github.com/Bermos/Kitchen/issues/594)) ([3207994](https://github.com/Bermos/Kitchen/commit/3207994d179ee2bbdf944721df6cc21a5559d5aa))
* **registry:** give every project registry accounts of its own ([#637](https://github.com/Bermos/Kitchen/issues/637)) ([6d3320f](https://github.com/Bermos/Kitchen/commit/6d3320f893d8db90274cd2512ff4c935ea246614))
* **registry:** keep a reserve on the registry's volume so a full one can still collect garbage ([#665](https://github.com/Bermos/Kitchen/issues/665)) ([42e1297](https://github.com/Bermos/Kitchen/commit/42e129703bef94f81ba81d44bdac4b03366ea530)), closes [#650](https://github.com/Bermos/Kitchen/issues/650)
* **registry:** keep exactly what releases and builds need, and prune the rest ([ad0d1bb](https://github.com/Bermos/Kitchen/commit/ad0d1bb89ac94dcd745c530ffcd1b4c4f6f69e5b)), closes [#655](https://github.com/Bermos/Kitchen/issues/655) [#650](https://github.com/Bermos/Kitchen/issues/650)
* **signals:** an alert's tier belongs to the pair (condition, audience) ([#507](https://github.com/Bermos/Kitchen/issues/507)) ([d9e116f](https://github.com/Bermos/Kitchen/commit/d9e116f537770708e854527b9854d0a54785ce9a))
* **signals:** compare published names against the platform's public address ([#228](https://github.com/Bermos/Kitchen/issues/228)) ([cb7d02f](https://github.com/Bermos/Kitchen/commit/cb7d02f3218f39d914c3d7e7e2944c415b519798))
* **signals:** correlation is a confidence ladder, and the thresholds are the operator's ([#520](https://github.com/Bermos/Kitchen/issues/520)) ([92f5a3c](https://github.com/Bermos/Kitchen/commit/92f5a3c37685c60fdabe40b6fd72ba40f23ec7db))
* **signals:** evaluate the catalogue in the background and record transitions ([#484](https://github.com/Bermos/Kitchen/issues/484)) ([4523690](https://github.com/Bermos/Kitchen/commit/4523690565bae18884d7bf11967ae73dbdc8dba4))
* **signals:** warn before the platform's own volumes fill up ([#634](https://github.com/Bermos/Kitchen/issues/634)) ([90407cd](https://github.com/Bermos/Kitchen/commit/90407cdc833ceb418c9e095d960ce0f4d227ad53))
* **store:** read the signed records back, filtered and whole ([71ee584](https://github.com/Bermos/Kitchen/commit/71ee584f0cac9838f1133f8ed4a0d00f8fe444c7))
* **ui:** a project switcher, and a shell that remembers which project you were in ([#536](https://github.com/Bermos/Kitchen/issues/536)) ([47e5213](https://github.com/Bermos/Kitchen/commit/47e52137f7f05f485ead9c267dceb034e91c3b09))
* **ui:** a project's own secrets, beside its variables ([cfc2144](https://github.com/Bermos/Kitchen/commit/cfc2144c06ae773f44d13fcecdb861e167df5302)), closes [#235](https://github.com/Bermos/Kitchen/issues/235)
* **ui:** a project's people and keys, its variables, and the platform's operators ([258e734](https://github.com/Bermos/Kitchen/commit/258e734be59a21000c466a7d9e0d174dfd765f5b))
* **ui:** an auditor presses a button ([5bba46a](https://github.com/Bermos/Kitchen/commit/5bba46a888436a5a177ef2d842335c4b3ee9d179))
* **ui:** ask for the Postgres a project actually needs ([5698915](https://github.com/Bermos/Kitchen/commit/56989153c1d983e886403fe26e5b76ccdc14a36c))
* **ui:** carry the criticality map, the reverse query and the boundary on the screen ([9e6e36e](https://github.com/Bermos/Kitchen/commit/9e6e36e50a339bff7ea86adec5337db8ea7baa05))
* **ui:** check for platform updates without waiting out the cache ([af03337](https://github.com/Bermos/Kitchen/commit/af03337962db8205d818485fcdc872736d40fffc))
* **ui:** draw the architecture with live traffic flowing along it ([388e7c4](https://github.com/Bermos/Kitchen/commit/388e7c491d9a0045174dff28d085e28fd82de102))
* **ui:** file an exploitability assertion from the build screen ([3580fd9](https://github.com/Bermos/Kitchen/commit/3580fd961ad5677aa14f86a1417c3f0b15c3cdec))
* **ui:** follow a platform upgrade while it happens ([ee0461c](https://github.com/Bermos/Kitchen/commit/ee0461c1a37e4816adec030a8a56874720d5ad63))
* **ui:** give an account a screen to manage itself ([509e120](https://github.com/Bermos/Kitchen/commit/509e120efa0d98fd8dc3f952f65c8358c26b8543))
* **ui:** give the dashboard four scopes and decide screens by what they are ([#482](https://github.com/Bermos/Kitchen/issues/482)) ([e3d47fb](https://github.com/Bermos/Kitchen/commit/e3d47fb0801e6715ca7706b5580e3becaf81f9a9))
* **ui:** make a failed build say why, and give the tables room ([cd2707d](https://github.com/Bermos/Kitchen/commit/cd2707daff7fc9e589b7dbfe2a23b6f89a03ac27))
* **ui:** make creating a project a screen, and ask for its compliance declarations ([#528](https://github.com/Bermos/Kitchen/issues/528)) ([e8280c7](https://github.com/Bermos/Kitchen/commit/e8280c7fbc77ddab21dae9678825f563573719e2))
* **ui:** make rollback pick, review the diff, then verify ([1a5a7ae](https://github.com/Bermos/Kitchen/commit/1a5a7ae35168b18f179e51fd4be3a08d5139805b)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* **ui:** make the dashboard follow the role, and default the mode from it ([0e33de1](https://github.com/Bermos/Kitchen/commit/0e33de10405afb62eb78ad9cb24c5d628bbea6cf))
* **ui:** make the dashboard usable on small screens ([4758135](https://github.com/Bermos/Kitchen/commit/47581351273cbf6054f97f57052dff04529e38c1))
* **ui:** move the settings screen under the Platform section ([#191](https://github.com/Bermos/Kitchen/issues/191)) ([872b829](https://github.com/Bermos/Kitchen/commit/872b829b8c05a1895a8290de1275c12f0d4fdf86))
* **ui:** nest settings panes in the sidebar and widen list panes ([#641](https://github.com/Bermos/Kitchen/issues/641)) ([4d07af8](https://github.com/Bermos/Kitchen/commit/4d07af8bfccb6fa9b987153b39bb86a86439d190))
* **ui:** preselect a connection when there is only one to pick ([adab9fa](https://github.com/Bermos/Kitchen/commit/adab9faf1fd72c58fcd646229424e6232a1dcf82)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **ui:** put a failing project where the eye lands, with the way out beside it ([#381](https://github.com/Bermos/Kitchen/issues/381)) ([ef27188](https://github.com/Bermos/Kitchen/commit/ef27188e5144a494560e49df88ce65e25d203990)), closes [#180](https://github.com/Bermos/Kitchen/issues/180)
* **ui:** say how old every screen is, and let a reader pause it ([#380](https://github.com/Bermos/Kitchen/issues/380)) ([d8dac44](https://github.com/Bermos/Kitchen/commit/d8dac4405ef3f3b4e2d96f4c61c00d569433dc7d)), closes [#182](https://github.com/Bermos/Kitchen/issues/182)
* **ui:** say which settings the repository has taken over ([9e31d56](https://github.com/Bermos/Kitchen/commit/9e31d56a38a5c90f0485ed65a04e65c3faa6836b))
* **ui:** say why the last build failed, on the overview ([b97c1a5](https://github.com/Bermos/Kitchen/commit/b97c1a506d7a5704e5c85cc5ad7a5af3e93b6d49))
* **ui:** show every finding beside the assertion that covers it ([0979a9b](https://github.com/Bermos/Kitchen/commit/0979a9bf19687920702d81f3a4019b1b73812a6c)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **ui:** show the detected layout while creating a project ([ca9c37f](https://github.com/Bermos/Kitchen/commit/ca9c37fee87a717d22b0fbef196813bbc3ff4b96))
* **ui:** show what each class is kept for and how far back it goes ([48a4613](https://github.com/Bermos/Kitchen/commit/48a4613ca99bd64178591517fe02a104d564d903))
* **ui:** split the project page into six screens ([#486](https://github.com/Bermos/Kitchen/issues/486)) ([651408f](https://github.com/Bermos/Kitchen/commit/651408f1b236bf6a47bb193567efd3a585e9f3ca))
* **ui:** the access recertification panel and a privileged-only audit filter ([70949de](https://github.com/Bermos/Kitchen/commit/70949de40f291abf90938a86f97a6274c0258795)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)


### Bug fixes

* **api:** a database this platform runs is not a third party ([01470d4](https://github.com/Bermos/Kitchen/commit/01470d46c0431fef52a354a527fdc7c48f2ab122))
* **api:** an open alert carries the current round's reading, and says when it was taken ([#546](https://github.com/Bermos/Kitchen/issues/546)) ([7c28722](https://github.com/Bermos/Kitchen/commit/7c28722e50c4be7ab002346848f77f6d05194753)), closes [#532](https://github.com/Bermos/Kitchen/issues/532)
* **api:** answer one row per finding rather than one per rescan ([c78d384](https://github.com/Bermos/Kitchen/commit/c78d384314a7ef2b03bdc6baa6d4e183458fb7c3))
* **api:** bound the repository preflight to what the connection lists ([#389](https://github.com/Bermos/Kitchen/issues/389)) ([2824ed1](https://github.com/Bermos/Kitchen/commit/2824ed1d99b6e4c636eb0525daabe354283a53cb)), closes [#331](https://github.com/Bermos/Kitchen/issues/331)
* **api:** destroying a claim's data is the admin's, not the developer's ([#359](https://github.com/Bermos/Kitchen/issues/359)) ([da616ce](https://github.com/Bermos/Kitchen/commit/da616cee8a46348c70f4799c6f1181209649926a)), closes [#320](https://github.com/Bermos/Kitchen/issues/320)
* **api:** give a manual run a TTL so something collects it ([#329](https://github.com/Bermos/Kitchen/issues/329)) ([7adafec](https://github.com/Bermos/Kitchen/commit/7adafec9f10800f50d0585b1a59493efe7ecb128)), closes [#251](https://github.com/Bermos/Kitchen/issues/251)
* **api:** give every condition a severity, so a setting is not a failure ([#453](https://github.com/Bermos/Kitchen/issues/453)) ([720316a](https://github.com/Bermos/Kitchen/commit/720316a01a0e271e971d35a0f8d76fc1d75c489e))
* **api:** keep a VEX document's submitter, and attest it under its own context ([59d5f04](https://github.com/Bermos/Kitchen/commit/59d5f0428b77c90fbd927e49be8a32f4033b25cc))
* **api:** make a drift row say what it is actually reporting ([83489c3](https://github.com/Bermos/Kitchen/commit/83489c3b13f8fdefe993f14a81230b5e9520d839))
* **api:** make the log query's filter a compiled language, not raw SQL ([#434](https://github.com/Bermos/Kitchen/issues/434)) ([cebf823](https://github.com/Bermos/Kitchen/commit/cebf823e517f705cf93d8239c7a92396384b670b)), closes [#421](https://github.com/Bermos/Kitchen/issues/421)
* **api:** make the repository picker and its preflight ask for a person ([#332](https://github.com/Bermos/Kitchen/issues/332)) ([e3e5665](https://github.com/Bermos/Kitchen/commit/e3e5665bfb41bee2a7e4de15a132c1b5635cc86b)), closes [#222](https://github.com/Bermos/Kitchen/issues/222)
* **api:** move three surfaces to the role the model gives them ([0fff41b](https://github.com/Bermos/Kitchen/commit/0fff41b499e92a3e8379df13610841bf5a527ed9))
* **api:** put the change log and the signed records in the list they belong to ([a10cdc5](https://github.com/Bermos/Kitchen/commit/a10cdc50a89cbf1c0d385718eb160274730bd79a))
* **api:** read a body's project the way the handler reads it ([252c96e](https://github.com/Bermos/Kitchen/commit/252c96eb4ef8f7086351fdfbfd38ad7506edeae0))
* **api:** read every workload's pod in the live build-log fallback ([#330](https://github.com/Bermos/Kitchen/issues/330)) ([3fa2690](https://github.com/Bermos/Kitchen/commit/3fa269015440034788091447df4b21e894a7f3de)), closes [#304](https://github.com/Bermos/Kitchen/issues/304)
* **api:** refuse project creation to a CI key ([#215](https://github.com/Bermos/Kitchen/issues/215)) ([baa4259](https://github.com/Bermos/Kitchen/commit/baa42593ffc1ad045a6ce14ecb952e96a2dda685)), closes [#203](https://github.com/Bermos/Kitchen/issues/203)
* **api:** report the container that failed, not the first one that spoke ([61b1106](https://github.com/Bermos/Kitchen/commit/61b1106d4c301afee2f2421ea658727153357982))
* **api:** resolve a repository's default branch when detect is given no ref ([#219](https://github.com/Bermos/Kitchen/issues/219)) ([e77c4e3](https://github.com/Bermos/Kitchen/commit/e77c4e320813a93fa619aa7c36c0787ead9d9bbb))
* **api:** retry the snapshot write a reconcile can race, and pin the detection end to end ([94ac02a](https://github.com/Bermos/Kitchen/commit/94ac02a08b4699a212382e233f07cb6ecfed1bc4)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **api:** stop counting edge-answered requests as an environment's own traffic ([#578](https://github.com/Bermos/Kitchen/issues/578)) ([af2090e](https://github.com/Bermos/Kitchen/commit/af2090e10bc4fbb3018288170ac5ec52f41d3b2e)), closes [#574](https://github.com/Bermos/Kitchen/issues/574)
* **api:** stop reporting a repository it cannot read as a missing root directory ([#221](https://github.com/Bermos/Kitchen/issues/221)) ([e49f120](https://github.com/Bermos/Kitchen/commit/e49f12058d3f74e5e12dd07fcc08cd0ae8ded5d8)), closes [#205](https://github.com/Bermos/Kitchen/issues/205)
* **api:** stop the enforcement pass leaking across projects, and read a claim the way the gate does ([f171657](https://github.com/Bermos/Kitchen/commit/f17165710ac4db6ef07fff3bd41947d47af97272))
* **api:** tell a caller why the audit log cannot be read ([#447](https://github.com/Bermos/Kitchen/issues/447)) ([744c1ef](https://github.com/Bermos/Kitchen/commit/744c1ef0ddd854fe2ed7b9fb66cb8f08222dc720)), closes [#441](https://github.com/Bermos/Kitchen/issues/441)
* **auth:** keep a CI key to the token exchange it exists for ([#356](https://github.com/Bermos/Kitchen/issues/356)) ([c66fdd8](https://github.com/Bermos/Kitchen/commit/c66fdd8343facb8be1580cd6358e967cd3abb4d6)), closes [#318](https://github.com/Bermos/Kitchen/issues/318)
* **auth:** keep the API's audience to the platform's own OAuth clients ([#337](https://github.com/Bermos/Kitchen/issues/337)) ([02b6df5](https://github.com/Bermos/Kitchen/commit/02b6df5dc4b6ecd66ef70055eebf9d3bbaf6ac3b))
* **auth:** refuse the api-key plugin's endpoints to everyone but the platform ([#388](https://github.com/Bermos/Kitchen/issues/388)) ([06ed1df](https://github.com/Bermos/Kitchen/commit/06ed1dff976ae6f539f438fe0e833dffa7822495)), closes [#357](https://github.com/Bermos/Kitchen/issues/357)
* **auth:** reserve upstream identity provider management to the platform ([bcf2f10](https://github.com/Bermos/Kitchen/commit/bcf2f1077a0982dd84b71cd8afda7d78b35a2793))
* **auth:** serve the operator's /kitchen prefix on a private listener ([#360](https://github.com/Bermos/Kitchen/issues/360)) ([20527f2](https://github.com/Bermos/Kitchen/commit/20527f276b66d3acb186304205710ee2d715f08d))
* **auth:** trust the dashboard's origin, and drop the session freshness window ([f430766](https://github.com/Bermos/Kitchen/commit/f430766083fbf16c9317c5084d0ce003ae17ac2c))
* **build:** give the buildpacks analyze phase the credential that can push ([#537](https://github.com/Bermos/Kitchen/issues/537)) ([038bbcd](https://github.com/Bermos/Kitchen/commit/038bbcd5a59b25e0e42581115a938cbb38306901)), closes [#534](https://github.com/Bermos/Kitchen/issues/534)
* **build:** make a stock Nuxt application deploy on the default path ([#485](https://github.com/Bermos/Kitchen/issues/485)) ([2dd2679](https://github.com/Bermos/Kitchen/commit/2dd2679ca6d004d10dafc9cc7e5c61a7a1486d1f))
* **build:** one meaning for a project's root directory, and it is the build root ([#292](https://github.com/Bermos/Kitchen/issues/292)) ([19b2eb2](https://github.com/Bermos/Kitchen/commit/19b2eb23e722656282392cc51bd6414b4a1a6934)), closes [#274](https://github.com/Bermos/Kitchen/issues/274)
* **build:** put Node in the image a stock Nuxt app is started from ([#508](https://github.com/Bermos/Kitchen/issues/508)) ([8ef61ad](https://github.com/Bermos/Kitchen/commit/8ef61ad2ae05f794820ba6e28d135e2cafb1d2cd)), closes [#468](https://github.com/Bermos/Kitchen/issues/468)
* **builds:** deploy a rebuilt commit as built now, with today's settings ([#663](https://github.com/Bermos/Kitchen/issues/663)) ([db377b5](https://github.com/Bermos/Kitchen/commit/db377b5702bd9ff5fca723326d71ef04982f61b2)), closes [#660](https://github.com/Bermos/Kitchen/issues/660)
* **chart,operator:** bound ClickHouse's own system.* log tables and collect what they orphan ([#549](https://github.com/Bermos/Kitchen/issues/549)) ([277d783](https://github.com/Bermos/Kitchen/commit/277d783761561475008d5657fbe5b83bbbe117cc)), closes [#530](https://github.com/Bermos/Kitchen/issues/530)
* **chart:** admit the shared Gateway to cert-manager's HTTP-01 solvers so custom domains issue ([#591](https://github.com/Bermos/Kitchen/issues/591)) ([ab2973e](https://github.com/Bermos/Kitchen/commit/ab2973e7d91e87560278512b331c40017d8afc5b))
* **chart:** deny ingress to the platform namespace, and require TLS on database bindings ([#379](https://github.com/Bermos/Kitchen/issues/379)) ([26a8f6c](https://github.com/Bermos/Kitchen/commit/26a8f6ce59400ea33d9fa9e9d7c51bc19de60594))
* **chart:** generate CRDs without descriptions to fit Helm's release record ([#646](https://github.com/Bermos/Kitchen/issues/646)) ([655f95c](https://github.com/Bermos/Kitchen/commit/655f95cdb58ddaccec01c7cbbd3a41229bbb00b5))
* **chart:** give the collector a startup probe ([#196](https://github.com/Bermos/Kitchen/issues/196)) ([7e003bb](https://github.com/Bermos/Kitchen/commit/7e003bb449c6a169a462954188fd95dd0a9e03c2))
* **chart:** give zot a tag pattern it will actually start on ([e6961ea](https://github.com/Bermos/Kitchen/commit/e6961eacc798ca39b1358ed453104a992e5d3ffc)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **chart:** guard missing upgrade values ([f84c074](https://github.com/Bermos/Kitchen/commit/f84c074230455b598c1fc8273d3c31bbd0a24462))
* **chart:** hash the registry password the Secret publishes ([166a580](https://github.com/Bermos/Kitchen/commit/166a580da4f7cf0696e4c94173af8b56ca9a5153))
* **chart:** keep a restore's archive off the image's own binaries ([edbeac7](https://github.com/Bermos/Kitchen/commit/edbeac7f324ccd08a3148dbec17da757d8c05f9a))
* **chart:** label the collector's pods as part of kitchen ([fe1311f](https://github.com/Bermos/Kitchen/commit/fe1311f71bd435ed4834c6be05c20f6d01961dea))
* **chart:** let an installation name its operators, and stop an upgrade re-granting the platform ([392a719](https://github.com/Bermos/Kitchen/commit/392a719b1a56c75e4060097ba2bbd95cbaef2f43))
* **chart:** let the bundled registry accept the manifests builds push ([#210](https://github.com/Bermos/Kitchen/issues/210)) ([9b642f4](https://github.com/Bermos/Kitchen/commit/9b642f42f0f98981fcddaec126f45366658df4c8))
* **chart:** mount clickhouse.extraConfig by subPath, never over config.d ([#539](https://github.com/Bermos/Kitchen/issues/539)) ([5e90870](https://github.com/Bermos/Kitchen/commit/5e90870e56cc5c54688057afb49b0b3e0fd7b8ce)), closes [#529](https://github.com/Bermos/Kitchen/issues/529)
* **chart:** run the bundled object store from a MinIO image that still pulls ([b980b32](https://github.com/Bermos/Kitchen/commit/b980b327aa1b81d5386132d924aad3a178280c23))
* **chart:** run zot 2.1.22, which keeps one project's layers from another ([#638](https://github.com/Bermos/Kitchen/issues/638)) ([669a826](https://github.com/Bermos/Kitchen/commit/669a8266fd6391aa2b65b3b566c02b681267733b))
* **chart:** use safe values merge for documented upgrades ([93304d0](https://github.com/Bermos/Kitchen/commit/93304d0a36f1dd009f6def3ea382c63b30969fe7))
* **ci:** publish the GitHub release only once the artifacts exist ([d8749da](https://github.com/Bermos/Kitchen/commit/d8749da61956048ee486ff925bb7d9f15bdae5c8))
* **claims:** give a self-hosted inngest claim a deletionPolicy ([#454](https://github.com/Bermos/Kitchen/issues/454)) ([ab039fb](https://github.com/Bermos/Kitchen/commit/ab039fb8db3705e519747f2ab945087eb8b697d5)), closes [#407](https://github.com/Bermos/Kitchen/issues/407)
* **claims:** give every claim through a redis connection a database of its own ([#344](https://github.com/Bermos/Kitchen/issues/344)) ([be8815c](https://github.com/Bermos/Kitchen/commit/be8815cb4dae8ad0480e7027a584f632ea84ca31))
* **claims:** name a provider-side resource after its project, not the claim alone ([#340](https://github.com/Bermos/Kitchen/issues/340)) ([70a7d69](https://github.com/Bermos/Kitchen/commit/70a7d693927cd856a80c5575de6d601985307b90))
* **claims:** reconcile a binding, and hand a CloudNativePG one its CA ([#458](https://github.com/Bermos/Kitchen/issues/458)) ([24eca0d](https://github.com/Bermos/Kitchen/commit/24eca0d6396df3d4f327b44bdf9ae1bc8226383d)), closes [#398](https://github.com/Bermos/Kitchen/issues/398)
* **claims:** say when a serve-mode inngest claim covers the web process alone ([#462](https://github.com/Bermos/Kitchen/issues/462)) ([b1439fb](https://github.com/Bermos/Kitchen/commit/b1439fbb2847d7c1156a801ac6480499f600199c)), closes [#405](https://github.com/Bermos/Kitchen/issues/405)
* **claims:** take a database's backup schedule with the database ([#417](https://github.com/Bermos/Kitchen/issues/417)) ([874b25d](https://github.com/Bermos/Kitchen/commit/874b25db69846394a8c9b78de3372090115b02a5)), closes [#416](https://github.com/Bermos/Kitchen/issues/416)
* **cli:** ask before projects create replaces this directory's link ([#335](https://github.com/Bermos/Kitchen/issues/335)) ([9b5c484](https://github.com/Bermos/Kitchen/commit/9b5c484a96f313d3d29f624c71ebf1086dc8a478))
* **clickhouse:** cast resource aggregates before coercing non-finite ones ([#452](https://github.com/Bermos/Kitchen/issues/452)) ([a757a7b](https://github.com/Bermos/Kitchen/commit/a757a7bb6dea3ff44d075158f19f26f97ffe0553))
* **clickhouse:** coerce non-finite resource aggregates ([a785e5d](https://github.com/Bermos/Kitchen/commit/a785e5df7873a81aca0c0d3a7d01f44ecadf0e18))
* **cli:** exit non-zero when a followed deploy settles Degraded ([#328](https://github.com/Bermos/Kitchen/issues/328)) ([1b872a0](https://github.com/Bermos/Kitchen/commit/1b872a0c8e7be9c99492c1a2af93afa14c69e25f)), closes [#302](https://github.com/Bermos/Kitchen/issues/302)
* **cli:** let the link file choose an installation, never introduce one ([#387](https://github.com/Bermos/Kitchen/issues/387)) ([51b09f0](https://github.com/Bermos/Kitchen/commit/51b09f0e3dc602dd6f6b07313572375ae680c6f6)), closes [#317](https://github.com/Bermos/Kitchen/issues/317)
* **cli:** print the flag forms the CLI actually accepts ([5c01fc5](https://github.com/Bermos/Kitchen/commit/5c01fc5f5c1aeaf73ca3613cab2ee9eb1ffdb84e))
* **cli:** put one JSON document on stdout when "kitchen api" is refused ([#233](https://github.com/Bermos/Kitchen/issues/233)) ([63bbf6b](https://github.com/Bermos/Kitchen/commit/63bbf6bef59a7f29c3e81c74327b58a4f6e66551))
* **cli:** the platform commands say they are the dashboard's, and why ([#352](https://github.com/Bermos/Kitchen/issues/352)) ([316d853](https://github.com/Bermos/Kitchen/commit/316d8532fa1f3b9f9e96ada82d009256e83cb0ae))
* **deps:** bump grpc to v1.83.1 for GO-2026-6348 ([d8a2ce1](https://github.com/Bermos/Kitchen/commit/d8a2ce1bbacd96be18938d28ae329415c32b26c5)), closes [#613](https://github.com/Bermos/Kitchen/issues/613)
* **deps:** bump OpenTelemetry, x/text and Cilium for reachable advisories ([#635](https://github.com/Bermos/Kitchen/issues/635)) ([8e8f78d](https://github.com/Bermos/Kitchen/commit/8e8f78d5bdca664c3d3bf9ba30f3ef1783c1e23c))
* **deps:** clear nine reachable advisories in cilium and prometheus ([#376](https://github.com/Bermos/Kitchen/issues/376)) ([481bedf](https://github.com/Bermos/Kitchen/commit/481bedf6a6abb00c09aef7270f8e8faf770a6645))
* **deps:** move OpenTelemetry to 1.47.0 for GO-2026-6974 ([#642](https://github.com/Bermos/Kitchen/issues/642)) ([4719edd](https://github.com/Bermos/Kitchen/commit/4719eddd782901a0702629fcfe9332fecf8b1456))
* **deps:** move the whole Kubernetes stack to 1.35 ([#584](https://github.com/Bermos/Kitchen/issues/584)) ([7aef2e4](https://github.com/Bermos/Kitchen/commit/7aef2e4992f51c3c3d3313f5f32e4bbacb559314)), closes [#377](https://github.com/Bermos/Kitchen/issues/377)
* **deps:** move to Go 1.26.12, x/net 0.64.0 and go-jose 4.1.6 for govulncheck ([#662](https://github.com/Bermos/Kitchen/issues/662)) ([d1ad808](https://github.com/Bermos/Kitchen/commit/d1ad808423a27f234b2005a395fbdc54b5f2c76c)), closes [#659](https://github.com/Bermos/Kitchen/issues/659)
* **environments:** give a promotion stage its own type and its own hostname ([#505](https://github.com/Bermos/Kitchen/issues/505)) ([8f8ed68](https://github.com/Bermos/Kitchen/commit/8f8ed68fbc439801dd6364eff6cc7f90d1adbf5c)), closes [#490](https://github.com/Bermos/Kitchen/issues/490)
* **gitprovider:** let gitlab and gitea read a repository ([49615f5](https://github.com/Bermos/Kitchen/commit/49615f591245473f68b6ee66d272b6b4cb54b9e6))
* **network:** serve the accounts database over TLS, and refuse anything else ([#420](https://github.com/Bermos/Kitchen/issues/420)) ([eb2c2ab](https://github.com/Bermos/Kitchen/commit/eb2c2ab2387aca85949832828854ef9a55d4965c))
* **network:** serve the object store over TLS, and hand every binding the CA ([#433](https://github.com/Bermos/Kitchen/issues/433)) ([29ec9cd](https://github.com/Bermos/Kitchen/commit/29ec9cdc37a954858a09f23bbc19afe786dbb575)), closes [#382](https://github.com/Bermos/Kitchen/issues/382)
* **network:** serve the telemetry store over TLS, verified against a CA the platform mints ([#414](https://github.com/Bermos/Kitchen/issues/414)) ([9bb4752](https://github.com/Bermos/Kitchen/commit/9bb4752f1fd57612f0d9f121df263e9183c1d27f))
* **operator:** a preview database that is coming up has not failed ([a8868a9](https://github.com/Bermos/Kitchen/commit/a8868a9214fbadd611f5ebb63767ffbedd0a0950))
* **operator:** ask again when a project's repository could not be read ([#249](https://github.com/Bermos/Kitchen/issues/249)) ([b0c447e](https://github.com/Bermos/Kitchen/commit/b0c447ea4a23be210349aca90f4bf6662ae63e33)), closes [#248](https://github.com/Bermos/Kitchen/issues/248)
* **operator:** build a pnpm repository on a builder that has a pnpm buildpack ([#569](https://github.com/Bermos/Kitchen/issues/569)) ([07f8bf0](https://github.com/Bermos/Kitchen/commit/07f8bf0ef0efc164fa4d4daa0db3205bef101a2d)), closes [#568](https://github.com/Bermos/Kitchen/issues/568)
* **operator:** clone private repositories with the source connection's token ([8a64253](https://github.com/Bermos/Kitchen/commit/8a64253afd8d6fcb148acdf2963a2f89b1831bb2))
* **operator:** close the seams between the compliance issues ([#144](https://github.com/Bermos/Kitchen/issues/144)) ([543c6bc](https://github.com/Bermos/Kitchen/commit/543c6bc879b470137ef6ed741e62ba211c444d1c))
* **operator:** delete a stalled build's jobs when the build is failed ([#334](https://github.com/Bermos/Kitchen/issues/334)) ([3503c77](https://github.com/Bermos/Kitchen/commit/3503c77bbe0353ee49cebc3d16cc8f8279310c56)), closes [#234](https://github.com/Bermos/Kitchen/issues/234)
* **operator:** end a build whose job can never create a pod, and say why ([#213](https://github.com/Bermos/Kitchen/issues/213)) ([ce0ee74](https://github.com/Bermos/Kitchen/commit/ce0ee744dc7cfd90146d72ee58a5ab424834dbe6)), closes [#202](https://github.com/Bermos/Kitchen/issues/202)
* **operator:** end a deploy task whose pod can never be created, and say so on the environment ([#401](https://github.com/Bermos/Kitchen/issues/401)) ([2de120e](https://github.com/Bermos/Kitchen/commit/2de120e9f3987d53681ec8c9bd435a639b412bd3)), closes [#391](https://github.com/Bermos/Kitchen/issues/391) [#393](https://github.com/Bermos/Kitchen/issues/393)
* **operator:** explain a build push the registry abandoned mid-upload ([#633](https://github.com/Bermos/Kitchen/issues/633)) ([6feb623](https://github.com/Bermos/Kitchen/commit/6feb6236291bf03648011cc85780d449b4461b6c))
* **operator:** give a pull request opened after its push the preview it is owed ([#216](https://github.com/Bermos/Kitchen/issues/216)) ([d77d309](https://github.com/Bermos/Kitchen/commit/d77d30969d6e40cb7481aac65d0d6d3f66ea3f0a)), closes [#201](https://github.com/Bermos/Kitchen/issues/201)
* **operator:** give the gate's probes a moment to lose the start-up race ([02035a5](https://github.com/Bermos/Kitchen/commit/02035a5d9d1aa2afa2d7e93641a7b36e313563ee))
* **operator:** keep workers and cron pods out of the environment's Service ([#257](https://github.com/Bermos/Kitchen/issues/257)) ([eb12e88](https://github.com/Bermos/Kitchen/commit/eb12e88f9b0a7abb04ccb12b7aebdbec79323d00)), closes [#256](https://github.com/Bermos/Kitchen/issues/256)
* **operator:** label application namespaces with a Pod Security level ([#212](https://github.com/Bermos/Kitchen/issues/212)) ([c93b1bb](https://github.com/Bermos/Kitchen/commit/c93b1bb57224aea3679f36656fa11dba880ce6aa)), closes [#199](https://github.com/Bermos/Kitchen/issues/199)
* **operator:** let a project turn previews off ([#218](https://github.com/Bermos/Kitchen/issues/218)) ([b1ab3d3](https://github.com/Bermos/Kitchen/commit/b1ab3d3a0e0b3bdcd421a70390fd6eea7fe55de6))
* **operator:** name the pod a sample is about, not the one that sent it ([8ee5b61](https://github.com/Bermos/Kitchen/commit/8ee5b61e2a65329a3eca7d0fe3f2017ef44fee6f))
* **operator:** name the sysctl when a build is refused a user namespace ([#327](https://github.com/Bermos/Kitchen/issues/327)) ([f6a34bc](https://github.com/Bermos/Kitchen/commit/f6a34bc0b1e6de5b5cbe8c4b9ae39bdc4e5853e9))
* **operator:** never hand a project a namespace that is not its own ([0a2e83d](https://github.com/Bermos/Kitchen/commit/0a2e83dba6627cdf455be0551aef414f3f3f88a4))
* **operator:** probe application containers before serving traffic from them ([b84f69b](https://github.com/Bermos/Kitchen/commit/b84f69bab7bfcb4feb64753e29dbfb9e78c8206a)), closes [#236](https://github.com/Bermos/Kitchen/issues/236)
* **operator:** publish a verified domain on port 80 while its certificate issues ([#589](https://github.com/Bermos/Kitchen/issues/589)) ([a474221](https://github.com/Bermos/Kitchen/commit/a474221c1a76f10f35fc8d268c902bb2f9f13231)), closes [#573](https://github.com/Bermos/Kitchen/issues/573)
* **operator:** pull application images with the registry credential ([#117](https://github.com/Bermos/Kitchen/issues/117)) ([c90a863](https://github.com/Bermos/Kitchen/commit/c90a863a0172211a9f019d5dd293e622fba84f4f))
* **operator:** read who installed a dependency from the job, not a lost record ([#259](https://github.com/Bermos/Kitchen/issues/259)) ([c0f090d](https://github.com/Bermos/Kitchen/commit/c0f090d2a4f87acd5b56daa956f3049e0c376794)), closes [#244](https://github.com/Bermos/Kitchen/issues/244)
* **operator:** reconcile a project when its builds and environments change ([#214](https://github.com/Bermos/Kitchen/issues/214)) ([4bd1935](https://github.com/Bermos/Kitchen/commit/4bd1935830945f09c6811debf39723d14b30af2e)), closes [#204](https://github.com/Bermos/Kitchen/issues/204)
* **operator:** record the system-log reclaim the moment it happens ([#563](https://github.com/Bermos/Kitchen/issues/563)) ([461a0ee](https://github.com/Bermos/Kitchen/commit/461a0ee51c0c5c9bdcb23504046b9b09036e4ab9)), closes [#562](https://github.com/Bermos/Kitchen/issues/562) [#530](https://github.com/Bermos/Kitchen/issues/530)
* **operator:** refuse an auto-rollback for a release the grant never let out ([c6f4cb2](https://github.com/Bermos/Kitchen/commit/c6f4cb26adf24abff0c8751075cc13062e7920de))
* **operator:** roll the workloads that read a rotated secret, and say why ([#288](https://github.com/Bermos/Kitchen/issues/288)) ([cc0a989](https://github.com/Bermos/Kitchen/commit/cc0a98914a660e3558cc0c2709e18a63e398c369)), closes [#277](https://github.com/Bermos/Kitchen/issues/277)
* **operator:** say why a deploy failed on the deployment status and in the pull request ([#605](https://github.com/Bermos/Kitchen/issues/605)) ([b1dbc2e](https://github.com/Bermos/Kitchen/commit/b1dbc2e549934a04dc5239eaa1071312ef570ad6))
* **operator:** say why a run failed when its container never printed anything ([#451](https://github.com/Bermos/Kitchen/issues/451)) ([0c5ba24](https://github.com/Bermos/Kitchen/commit/0c5ba243ea24298462aad7b08ee88af56bff348b)), closes [#442](https://github.com/Bermos/Kitchen/issues/442)
* **operator:** send a command through the CNB launcher on a buildpacks image ([#444](https://github.com/Bermos/Kitchen/issues/444)) ([2047624](https://github.com/Bermos/Kitchen/commit/204762495480cc2cb6917a84234ff171b5a193a1)), closes [#440](https://github.com/Bermos/Kitchen/issues/440)
* **operator:** stop a stuck pair and a finished job stalling the rescan sweep ([3c0b633](https://github.com/Bermos/Kitchen/commit/3c0b63385db6953403267ea7d90f3af225ffc69f))
* **operator:** stop Dockerfile builds dying over an image they pushed ([#211](https://github.com/Bermos/Kitchen/issues/211)) ([95b8f4d](https://github.com/Bermos/Kitchen/commit/95b8f4d14789fa4cf832edde9423704a3096aee6)), closes [#200](https://github.com/Bermos/Kitchen/issues/200)
* **operator:** stop reporting the platform's own URL as unrouted traffic ([1a5d269](https://github.com/Bermos/Kitchen/commit/1a5d269234058bfe3b88fb9075a29f5e457550cf))
* **operator:** two long claim names must not land on one database ([12da526](https://github.com/Bermos/Kitchen/commit/12da526808253158893ed6bd55645fd62a6c646f))
* **policy:** judge an artifact on its newest vulnerability scan alone ([6fde6b7](https://github.com/Bermos/Kitchen/commit/6fde6b7f1235abf2485e445842eb0a710595e11a))
* **policy:** match vexTrustedAuthors case-insensitively, as the platform's list does ([c13419f](https://github.com/Bermos/Kitchen/commit/c13419fcb023b3568dcd13178b17ca9dd4313a17))
* **receiver:** answer the ping, and follow each provider's own vocabulary ([84c8228](https://github.com/Bermos/Kitchen/commit/84c8228e3605cf884f7791cff0f9a68574de5223))
* restore the platform credential ([#542](https://github.com/Bermos/Kitchen/issues/542)) that the checkpoint commit undid ([#550](https://github.com/Bermos/Kitchen/issues/550)) ([64b48ce](https://github.com/Bermos/Kitchen/commit/64b48ce337a66eca4002d641d30336f416169661))
* **security:** clone the commit so a Dockerfile cannot read the git token ([#459](https://github.com/Bermos/Kitchen/issues/459)) ([7c1ccf6](https://github.com/Bermos/Kitchen/commit/7c1ccf69ced423010fa89f5861e2fc9d03d5e182))
* **security:** close the low-severity findings of the 2026-09-03 review ([#432](https://github.com/Bermos/Kitchen/issues/432)) ([cf7ffce](https://github.com/Bermos/Kitchen/commit/cf7ffceb12ac06679292b19eb0924bff764663b6)), closes [#325](https://github.com/Bermos/Kitchen/issues/325)
* **security:** encrypt a scheduled backup archive and refuse a plaintext destination ([#479](https://github.com/Bermos/Kitchen/issues/479)) ([eb1d78a](https://github.com/Bermos/Kitchen/commit/eb1d78a39c508852822f3025f90f98e6952556ec)), closes [#430](https://github.com/Bermos/Kitchen/issues/430)
* **security:** give a pull request from a fork nothing by default ([#437](https://github.com/Bermos/Kitchen/issues/437)) ([11feb39](https://github.com/Bermos/Kitchen/commit/11feb39999c49d4ddfe689a8a90c202b21a1999a)), closes [#422](https://github.com/Bermos/Kitchen/issues/422)
* **security:** keep the registry push credential out of third-party build code ([#448](https://github.com/Bermos/Kitchen/issues/448)) ([cdd9853](https://github.com/Bermos/Kitchen/commit/cdd9853a602c8b960fff58cef72e99212cee5a41))
* **security:** make the audit chain's anchor survive its own removal ([#478](https://github.com/Bermos/Kitchen/issues/478)) ([a9bc697](https://github.com/Bermos/Kitchen/commit/a9bc6975cdf386725b6e7907d894f5b2a9f286eb)), closes [#428](https://github.com/Bermos/Kitchen/issues/428)
* **security:** pin every image the operator runs by digest ([#463](https://github.com/Bermos/Kitchen/issues/463)) ([ce341cf](https://github.com/Bermos/Kitchen/commit/ce341cf018518f8f2dc0e99ad978b60d925bfe30)), closes [#427](https://github.com/Bermos/Kitchen/issues/427)
* **security:** refuse a fromSecret naming the platform's own credentials ([#450](https://github.com/Bermos/Kitchen/issues/450)) ([92b4fdf](https://github.com/Bermos/Kitchen/commit/92b4fdffbdd242067e33575901b0ed139748cb2b)), closes [#426](https://github.com/Bermos/Kitchen/issues/426)
* **security:** reserve the hostnames the platform serves from project names ([#464](https://github.com/Bermos/Kitchen/issues/464)) ([9598f27](https://github.com/Bermos/Kitchen/commit/9598f2760efad95557adf9dbaf1a46ca3319b13b)), closes [#423](https://github.com/Bermos/Kitchen/issues/423)
* **security:** the six low-severity findings from the follow-up review ([#506](https://github.com/Bermos/Kitchen/issues/506)) ([9a1c483](https://github.com/Bermos/Kitchen/commit/9a1c48361c44e8e9e0a3c2b926fcc94b3ac6204e))
* **security:** verify a replayed decision against the digests that name it ([#466](https://github.com/Bermos/Kitchen/issues/466)) ([6617b5c](https://github.com/Bermos/Kitchen/commit/6617b5c0e7d842a73c583f675802d5911b4b20ca)), closes [#429](https://github.com/Bermos/Kitchen/issues/429)
* **signals:** judge the store's disk by its volume, not by the database on it ([#538](https://github.com/Bermos/Kitchen/issues/538)) ([1cb910b](https://github.com/Bermos/Kitchen/commit/1cb910b3dd3f7ac86394e3a270105188e708a562)), closes [#531](https://github.com/Bermos/Kitchen/issues/531)
* **signals:** survey Jobs, so a refused Job is not invisible ([#336](https://github.com/Bermos/Kitchen/issues/336)) ([7ad2ca7](https://github.com/Bermos/Kitchen/commit/7ad2ca708b774a800d5c2caf3e6b20c8aa6ebbad))
* **ui:** a valkey or redis connection can be created from the dashboard ([#286](https://github.com/Bermos/Kitchen/issues/286)) ([59c445b](https://github.com/Bermos/Kitchen/commit/59c445b7dee92c32aa237e60a10f45f5f8c9af75))
* **ui:** focus the shell's main landmark so a new screen can be scrolled by keyboard ([25bccf2](https://github.com/Bermos/Kitchen/commit/25bccf21b5f9026f291cef6861d063abadc95a99)), closes [#600](https://github.com/Bermos/Kitchen/issues/600)
* **ui:** give a restarting pod grace before the upgrade calls it a fault ([#560](https://github.com/Bermos/Kitchen/issues/560)) ([b045851](https://github.com/Bermos/Kitchen/commit/b0458518982576e1302f014fc27d13213819cdf4))
* **ui:** hold a section's actions at their own width ([#615](https://github.com/Bermos/Kitchen/issues/615)) ([5753ae0](https://github.com/Bermos/Kitchen/commit/5753ae0d3959230c3e576aa36b86d19dd169c978))
* **ui:** let a viewer read a project's variables, and regenerate the CRDs ([0dbf692](https://github.com/Bermos/Kitchen/commit/0dbf69214c3cc6811ddd1b30776f16878ff1d8d8))
* **ui:** let the settings page use the width it has ([c473189](https://github.com/Bermos/Kitchen/commit/c47318913279d226d6597ec49e14c7f66fb8af8d))
* **ui:** make the shell a fixed-height frame so the sidebar stays put ([9cd43e8](https://github.com/Bermos/Kitchen/commit/9cd43e822aae9e72576ba2b8e7b2927960c0c092)), closes [#600](https://github.com/Bermos/Kitchen/issues/600)
* **ui:** offer only connections of the right capability in pickers ([#630](https://github.com/Bermos/Kitchen/issues/630)) ([1c4346c](https://github.com/Bermos/Kitchen/commit/1c4346c23214e0e9cdbaada8eb1ec6fd1e07346c))
* **ui:** one design guide, and the screens that were not following it ([#230](https://github.com/Bermos/Kitchen/issues/230)) ([a2a310c](https://github.com/Bermos/Kitchen/commit/a2a310ceeca95d1c5c53b4b62cc896865aa67bda))
* **ui:** raise the overlay layer above the shell's chrome ([#561](https://github.com/Bermos/Kitchen/issues/561)) ([5829e37](https://github.com/Bermos/Kitchen/commit/5829e3726217efc4cba49637c0a25920e755a11b))
* **ui:** say node CPU and memory in units a person reads ([#194](https://github.com/Bermos/Kitchen/issues/194)) ([3870065](https://github.com/Bermos/Kitchen/commit/38700657ef8d7881e8641b28de37eec85a3810d5))
* **ui:** say what a gitlab or gitea token actually needs ([fcf9202](https://github.com/Bermos/Kitchen/commit/fcf9202a78ae7cd8ab223bc5c7e24f29c4e1dd76))
* **ui:** serve the dashboard with a content security policy ([#371](https://github.com/Bermos/Kitchen/issues/371)) ([8d5e25b](https://github.com/Bermos/Kitchen/commit/8d5e25b5be63a599ac6bd2b3fead7460b7f4d195)), closes [#321](https://github.com/Bermos/Kitchen/issues/321)


### Refactoring

* **api:** give the shapes a project's settings arrive in one home ([f7e76b4](https://github.com/Bermos/Kitchen/commit/f7e76b43a4c200cbcc826ecae61f5ff08fee8c10))
* **api:** lift the build and runtime half of a project patch out of the handler ([827448a](https://github.com/Bermos/Kitchen/commit/827448ad044046edbfd70a32f611dc1f5762db59))
* **claims:** register claim types instead of branching on them ([#279](https://github.com/Bermos/Kitchen/issues/279)) ([52171b5](https://github.com/Bermos/Kitchen/commit/52171b514ed845e796db7a9d7a13b08c3ca87d44))
* **gitprovider:** resolve the api url in one place ([7598f34](https://github.com/Bermos/Kitchen/commit/7598f34924646e33524fa7ae5b3c0affb6e755f4))
* **gitprovider:** split the deployment record out of StatusReporter ([36cc8e6](https://github.com/Bermos/Kitchen/commit/36cc8e60a8a412923235bb8db5ea74bf69450f4e))
* **operator:** drop the RBAC the kubelet sampling needed ([1cc1998](https://github.com/Bermos/Kitchen/commit/1cc1998774156347cbabb26bad1db6e04c7318d4))
* **operator:** drop the scan report fields nothing reads ([923beb0](https://github.com/Bermos/Kitchen/commit/923beb0652962fa2f5b370e69f889f293dd6e110))
* **operator:** let one package name each metric ([48b36c4](https://github.com/Bermos/Kitchen/commit/48b36c4d5c4f6ff04bc8e7cf4a3ae60e05c6527f))
* **operator:** lift the promotion bar check into one shared evaluator ([218e017](https://github.com/Bermos/Kitchen/commit/218e017f5ecfbc9ca3109badcd461ec014e14334))
* **operator:** narrow the lease informer to the node-lease namespace ([84f8945](https://github.com/Bermos/Kitchen/commit/84f8945dd879a4367a5abf73f430824602781f70))
* **operator:** put the retention sweep's actor with the other actors ([06c079b](https://github.com/Bermos/Kitchen/commit/06c079b531f9ec4bd44e193aa5ce268034e5ea31))
* **operator:** read the retention model where the old knob was read ([b4bccd5](https://github.com/Bermos/Kitchen/commit/b4bccd5c0007ff53b5143a1af261cab8a95f161f))
* **ui:** stop the pack's time window shadowing the browser's ([c348595](https://github.com/Bermos/Kitchen/commit/c348595c8daf030ded914a1b76584ca7a53c32be))


### Documentation

* **agents:** stop dispatching at 75% usage and checkpoint instead ([#515](https://github.com/Bermos/Kitchen/issues/515)) ([d36857a](https://github.com/Bermos/Kitchen/commit/d36857aadb20a354b95f42ffac32deab66b11b6d))
* **agents:** tell the orchestrator to close the fossil every cut leaves ([#587](https://github.com/Bermos/Kitchen/issues/587)) ([ac6b70a](https://github.com/Bermos/Kitchen/commit/ac6b70a91c4fc37925302d4eefcf3ea9c55bce21))
* **api:** describe the arrangement that now exists ([5dcdcd9](https://github.com/Bermos/Kitchen/commit/5dcdcd91a3941d69c045fb4b17bbe1953fbc2575))
* **api:** the audit pack, field by field and mapped to the requirement each satisfies ([7fc7204](https://github.com/Bermos/Kitchen/commit/7fc72043b6228b3fce5382e846afcb3343aa5af7))
* **auth:** bring the surface table in line with what shipped ([ceab0db](https://github.com/Bermos/Kitchen/commit/ceab0db71ddb125b7fdadee3501d412c8deec294))
* **auth:** say what account management is, and what it is not ([0089452](https://github.com/Bermos/Kitchen/commit/008945213750ac627f295014f2fa119f8d932790))
* **backup:** say what is not automated, and where the design lives ([fe427e3](https://github.com/Bermos/Kitchen/commit/fe427e37a1e22d4e94c4541885ded447d9234ffe))
* **cli:** document creating a project from the command line ([8b0c71b](https://github.com/Bermos/Kitchen/commit/8b0c71ba709760bb5bb185f76d63389af24a4663))
* **cli:** say how to install the CLI, and that no binary is published ([e505962](https://github.com/Bermos/Kitchen/commit/e5059620b0be97b19c16013053467edb3b302cc1))
* **cli:** say what kitchen drift does ([8bc8d9c](https://github.com/Bermos/Kitchen/commit/8bc8d9ce91beb1ec89f459c7094aad6d35800b37))
* **cli:** say what kitchen vex does and who may run it ([24963c3](https://github.com/Bermos/Kitchen/commit/24963c352c7ba7f3b60349f84b820eeb99b12f05)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **compliance:** access, privilege, and the cluster-admin residual risk ([5e5f3dd](https://github.com/Bermos/Kitchen/commit/5e5f3dd2516e96c6080de296140961241df03c0e)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **compliance:** point the retention comments at the section that exists ([300180e](https://github.com/Bermos/Kitchen/commit/300180ec8f85da305b39ff031d34071dfbe8eaa6))
* **compliance:** the requirement mapping, phase six of [#144](https://github.com/Bermos/Kitchen/issues/144) ([#185](https://github.com/Bermos/Kitchen/issues/185)) ([3e75a95](https://github.com/Bermos/Kitchen/commit/3e75a95508e9f27a4fd03b94bdf6d547a366ea91))
* **compliance:** write down retention, immutability and the clock ([119344b](https://github.com/Bermos/Kitchen/commit/119344bf0f7ee98c62474cd95402e678917a6cac))
* **compliance:** write down the audit pack, and close phase 5 ([e63bbb5](https://github.com/Bermos/Kitchen/commit/e63bbb57af25231a76b23a5b6c79d87ebcec5836))
* **compliance:** write down the continuous re-evaluation pass ([ff3e65f](https://github.com/Bermos/Kitchen/commit/ff3e65f626f2023bf16e05ff3753e464d3e43d18))
* **compliance:** write down what a vulnerability finding means here ([28583b7](https://github.com/Bermos/Kitchen/commit/28583b7ec802df0908b48f4bb141031dea24cb86)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **compliance:** write down what Kitchen may and may not say about criticality ([f7c4cfc](https://github.com/Bermos/Kitchen/commit/f7c4cfc8a5fdf3ff13d0430fc7103b316fb4e69d))
* correct three things a review found saying the wrong thing ([950e26d](https://github.com/Bermos/Kitchen/commit/950e26d5f7b9e5b7e93a824330dab695b9581e9e))
* **crds:** show the retention block and the clock-sync measurement ([563b89c](https://github.com/Bermos/Kitchen/commit/563b89ccdfcda29434a55ceafc780c4ee838ee0e))
* **git:** record gitlab and gitea as landed sources ([cbb3cea](https://github.com/Bermos/Kitchen/commit/cbb3cea428092541eaeb2da09593d7873059405d))
* **git:** say that gitlab and gitea now report back ([a790256](https://github.com/Bermos/Kitchen/commit/a79025692f3628671e9723e09063c9c2d90956aa))
* list kitchen.json once, in the section for the people who write it ([011c730](https://github.com/Bermos/Kitchen/commit/011c73027d237cc24f64c285e2c75cec8cad181c))
* **observability:** say how retention became a model, and how the clock is checked ([3d350c6](https://github.com/Bermos/Kitchen/commit/3d350c6f6062e099a846483728f60ea25f4b0a7b))
* one collector, and what stays behind it ([c8ee09a](https://github.com/Bermos/Kitchen/commit/c8ee09ac68a7d486ccdc86805749f54b1916a970))
* **operator:** say what ErrNotReady and Region mean on the provider contract ([4739e4e](https://github.com/Bermos/Kitchen/commit/4739e4edb2c745e724d6387439a6acbb1ce8cf31))
* **operator:** say why stream is a column and not a probe ([5c368c8](https://github.com/Bermos/Kitchen/commit/5c368c82c26307743d84b9f5b4bf493c83479ce3))
* **operator:** say why the scan is attached before it is judged ([bebecca](https://github.com/Bermos/Kitchen/commit/bebecca958c58c753c81d6761413d15a737356e1))
* **operator:** state that idling is the web process's alone ([#338](https://github.com/Bermos/Kitchen/issues/338)) ([06327ae](https://github.com/Bermos/Kitchen/commit/06327aec45feb9fd2a5df655495b5737045a1df3))
* **policy:** name where ingested VEX statements will attach ([b52e67f](https://github.com/Bermos/Kitchen/commit/b52e67fe42233a0b2019dd62af883f93c3f9db77))
* **policy:** say what an operator upgrade does to a pinned built-in bundle ([24b1344](https://github.com/Bermos/Kitchen/commit/24b1344393b21748afff679d19d88faf9d9a5ecd)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* publish the machine-readable surface as something a machine can find ([a26e02a](https://github.com/Bermos/Kitchen/commit/a26e02a0ccb402ceb3594b35c216e9c9e83c4e93))
* **registries:** a page for GHCR, Harbor and the bundled registry ([#333](https://github.com/Bermos/Kitchen/issues/333)) ([e43b243](https://github.com/Bermos/Kitchen/commit/e43b243ef08d0c2b22c6d1e37b5034ddf752708e)), closes [#120](https://github.com/Bermos/Kitchen/issues/120)
* say each claim type once, and stop calling a closed gap open ([#582](https://github.com/Bermos/Kitchen/issues/582)) ([1d63483](https://github.com/Bermos/Kitchen/commit/1d6348378fcf156540f892bfe3fa44e2d646d942)), closes [#413](https://github.com/Bermos/Kitchen/issues/413)
* say that the role model is enforced, and correct what it says about keys ([c4499d8](https://github.com/Bermos/Kitchen/commit/c4499d8cd78cfa377aa290317df9cdd55dcb3374))
* **scope:** park a platform-wide point-in-time restore and docs that ship with the code ([6516964](https://github.com/Bermos/Kitchen/commit/6516964c376a1ea83ad5199194e12431627dd245))
* spike on services consumed across projects, and what it needs ([#488](https://github.com/Bermos/Kitchen/issues/488)) ([2fb709d](https://github.com/Bermos/Kitchen/commit/2fb709db62ba626d07f0e8f4cf732d8063f3efeb))
* **spikes:** add a questionnaire for teams on their asynchronous work ([8aac046](https://github.com/Bermos/Kitchen/commit/8aac0467172937c2f31265c2936a3307adebf4bd))
* **spikes:** make the event SDK an HTTP contract the platform delivers against and observes ([52e7baf](https://github.com/Bermos/Kitchen/commit/52e7baff7af4b1e3d95f6d52efb631541d05375d))
* **spikes:** read the four teams' answers, and revise what the spike concluded ([0f9fdf1](https://github.com/Bermos/Kitchen/commit/0f9fdf17f0ab6087faa028e5230cafdefd8b7d99))
* **spikes:** render five real charts and report what Kitchen cannot express ([#342](https://github.com/Bermos/Kitchen/issues/342)) ([d62bfd4](https://github.com/Bermos/Kitchen/commit/d62bfd4255310ab4365d8df1fa4d87e844429c3b))
* **spikes:** say what the event library is, not only what it is not ([1d264fb](https://github.com/Bermos/Kitchen/commit/1d264fb7893321d201ee7e8d939da77e8d6d9c78))
* **spikes:** scope the findings to one persona and map the general-audience capabilities ([1ddaa27](https://github.com/Bermos/Kitchen/commit/1ddaa27ff0c8ae25dc7537c87eb7068cd42d49a7))
* **spikes:** survey the field for event-driven applications and lay out the options ([b8047de](https://github.com/Bermos/Kitchen/commit/b8047dedaf3dc9c3f773deb2abb09414ebc92cda))
* split the README's index by which audience each page is for ([9d85c5b](https://github.com/Bermos/Kitchen/commit/9d85c5ba197cefd13ecd39f78126a69fba201084))
* the rollback diff, on the API and the CLI pages ([04744b3](https://github.com/Bermos/Kitchen/commit/04744b386d26ba019662101027e5bfa70b4cfcdd)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* translate a Helm chart into a project, since the platform will not install one ([#404](https://github.com/Bermos/Kitchen/issues/404)) ([f2b9be8](https://github.com/Bermos/Kitchen/commit/f2b9be8702674e659bb75a029b444af058f2d682))
* **ui:** add the UX review mockups the dashboard issues reference ([327e6fe](https://github.com/Bermos/Kitchen/commit/327e6fe5c25bcf49869958d55cc24b98377c1280))
* **ux:** mockups for the UI restructure and alerting model ([83afc1a](https://github.com/Bermos/Kitchen/commit/83afc1aa821c0986459c3298b84d5ac0f5040a22))
* walk the diff once before a pull request opens ([5cacded](https://github.com/Bermos/Kitchen/commit/5cacdedb876c9506a85940d370a92407c07d3c69))
* warn where an operator looks that an upgrade moves the built-in bundle's digest ([cb2911e](https://github.com/Bermos/Kitchen/commit/cb2911e8c5ba7ed52d4f72f166ef688b12a11823))
* write down how a build's framework is detected ([47894f8](https://github.com/Bermos/Kitchen/commit/47894f8200a5de9232aae5d750b599d09d795199))
* write down kitchen.json, and what a repository may not decide ([241d46a](https://github.com/Bermos/Kitchen/commit/241d46ab3b8c6dd50056160361b0b129d7d5e036))
* write down the bundled registry and why it faces outward ([b783ad8](https://github.com/Bermos/Kitchen/commit/b783ad8d26cd9e744510aa26b3d2caab1894d934)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* write down the developer/operator split, and give the personas a home ([#112](https://github.com/Bermos/Kitchen/issues/112)) ([65aa6af](https://github.com/Bermos/Kitchen/commit/65aa6af116af2b37a1f2cb57fad8447633d40967))
* write down the self-hosted database and what it can be asked for ([ed7eee0](https://github.com/Bermos/Kitchen/commit/ed7eee05a00a87276101dd5930f78169e1aaeed4))
* write the guide for the person deploying an application ([b5a2bd3](https://github.com/Bermos/Kitchen/commit/b5a2bd33dc54a8f15350cb4e1a99a685ba64467e))


### Build and dependencies

* **auth:** cross-build the arm64 image instead of emulating it ([b81c17a](https://github.com/Bermos/Kitchen/commit/b81c17a0c74fd345091bd371de516e0fa535eb69))
* run the linter under the toolchain go.mod names ([#227](https://github.com/Bermos/Kitchen/issues/227)) ([4a392d8](https://github.com/Bermos/Kitchen/commit/4a392d869533bc9fce7887c433d4a3139bb04901)), closes [#225](https://github.com/Bermos/Kitchen/issues/225)
* **ui:** generate the dashboard's copy of the role table from the API's ([c3d328f](https://github.com/Bermos/Kitchen/commit/c3d328face16db054646a1b1f17e3d06c47157d4)), closes [#108](https://github.com/Bermos/Kitchen/issues/108)

## [0.48.0](https://github.com/Bermos/Kitchen/compare/v0.47.0...v0.48.0) (2026-12-21)


### Features

* **registry:** keep a reserve on the registry's volume so a full one can still collect garbage ([#665](https://github.com/Bermos/Kitchen/issues/665)) ([42e1297](https://github.com/Bermos/Kitchen/commit/42e129703bef94f81ba81d44bdac4b03366ea530)), closes [#650](https://github.com/Bermos/Kitchen/issues/650)


### Bug fixes

* **builds:** deploy a rebuilt commit as built now, with today's settings ([#663](https://github.com/Bermos/Kitchen/issues/663)) ([db377b5](https://github.com/Bermos/Kitchen/commit/db377b5702bd9ff5fca723326d71ef04982f61b2)), closes [#660](https://github.com/Bermos/Kitchen/issues/660)
* **deps:** move to Go 1.26.12, x/net 0.64.0 and go-jose 4.1.6 for govulncheck ([#662](https://github.com/Bermos/Kitchen/issues/662)) ([d1ad808](https://github.com/Bermos/Kitchen/commit/d1ad808423a27f234b2005a395fbdc54b5f2c76c)), closes [#659](https://github.com/Bermos/Kitchen/issues/659)

## [0.47.0](https://github.com/Bermos/Kitchen/compare/v0.46.0...v0.47.0) (2026-12-20)


### ⚠ BREAKING CHANGES

* **previews:** auto-pause is on by default. Within ten minutes of the upgrade the operator's first sweep pauses every existing preview with no deploy for a week: its workloads go to zero, and its Release stops being kept by retention, so it is pruned on the project's next retention pass if it is past the count, together with whatever the platform reclaims for a pruned Release. Resuming such a preview then rebuilds its pull request's head. Set `kitchen.previews.pauseAfter: 0s` for the upgrade to postpone it; see "Upgrading to previews that pause themselves" in the chart README.
* **registry:** registry.retention.keepTags and keepPushedWithin are removed and an override of either is ignored; delay and gcInterval drop from 24h to 1h. The first pass after the upgrade removes every tag in the bundled registry that no Release or unfinished build needs — images of pruned Releases and failed builds, caches nothing reads, their attestations, and any tag shaped like a commit (7-40 hex characters) whoever pushed it. How much the registry keeps now follows kitchen.builds.releaseRetention. The chart README's "Upgrading to a registry the platform prunes" says what to check first.

### Features

* **previews:** pause a preview nobody is pushing to, and stop it pinning its release ([9fcb3de](https://github.com/Bermos/Kitchen/commit/9fcb3de7b95f645741abdaab4428893ac194c5bc))
* **registry:** keep exactly what releases and builds need, and prune the rest ([ad0d1bb](https://github.com/Bermos/Kitchen/commit/ad0d1bb89ac94dcd745c530ffcd1b4c4f6f69e5b)), closes [#655](https://github.com/Bermos/Kitchen/issues/655) [#650](https://github.com/Bermos/Kitchen/issues/650)

## [0.46.0](https://github.com/Bermos/Kitchen/compare/v0.45.0...v0.46.0) (2026-12-02)


### Features

* **api:** let a vendored project change its image version ([#651](https://github.com/Bermos/Kitchen/issues/651)) ([2451549](https://github.com/Bermos/Kitchen/commit/2451549575290e264a737dc9bed9e8c7aab14b27))

## [0.45.0](https://github.com/Bermos/Kitchen/compare/v0.44.0...v0.45.0) (2026-11-28)


### Features

* **api:** split instance-wide policy environments from project runtime environments ([#618](https://github.com/Bermos/Kitchen/issues/618)) ([ec8ce5b](https://github.com/Bermos/Kitchen/commit/ec8ce5bc3f721ccf4b929ba447fbd6c2b196718b))
* **operator:** publish the bundled object store for presigned URLs ([#611](https://github.com/Bermos/Kitchen/issues/611)) ([f3f16a0](https://github.com/Bermos/Kitchen/commit/f3f16a0283164af8aa7239abe02e880d26df4138))
* **ui:** nest settings panes in the sidebar and widen list panes ([#641](https://github.com/Bermos/Kitchen/issues/641)) ([4d07af8](https://github.com/Bermos/Kitchen/commit/4d07af8bfccb6fa9b987153b39bb86a86439d190))


### Bug fixes

* **chart:** generate CRDs without descriptions to fit Helm's release record ([#646](https://github.com/Bermos/Kitchen/issues/646)) ([655f95c](https://github.com/Bermos/Kitchen/commit/655f95cdb58ddaccec01c7cbbd3a41229bbb00b5))
* **deps:** move OpenTelemetry to 1.47.0 for GO-2026-6974 ([#642](https://github.com/Bermos/Kitchen/issues/642)) ([4719edd](https://github.com/Bermos/Kitchen/commit/4719eddd782901a0702629fcfe9332fecf8b1456))
* **ui:** hold a section's actions at their own width ([#615](https://github.com/Bermos/Kitchen/issues/615)) ([5753ae0](https://github.com/Bermos/Kitchen/commit/5753ae0d3959230c3e576aa36b86d19dd169c978))


### Documentation

* **spikes:** add a questionnaire for teams on their asynchronous work ([8aac046](https://github.com/Bermos/Kitchen/commit/8aac0467172937c2f31265c2936a3307adebf4bd))
* **spikes:** make the event SDK an HTTP contract the platform delivers against and observes ([52e7baf](https://github.com/Bermos/Kitchen/commit/52e7baff7af4b1e3d95f6d52efb631541d05375d))
* **spikes:** read the four teams' answers, and revise what the spike concluded ([0f9fdf1](https://github.com/Bermos/Kitchen/commit/0f9fdf17f0ab6087faa028e5230cafdefd8b7d99))
* **spikes:** say what the event library is, not only what it is not ([1d264fb](https://github.com/Bermos/Kitchen/commit/1d264fb7893321d201ee7e8d939da77e8d6d9c78))
* **spikes:** scope the findings to one persona and map the general-audience capabilities ([1ddaa27](https://github.com/Bermos/Kitchen/commit/1ddaa27ff0c8ae25dc7537c87eb7068cd42d49a7))
* **spikes:** survey the field for event-driven applications and lay out the options ([b8047de](https://github.com/Bermos/Kitchen/commit/b8047dedaf3dc9c3f773deb2abb09414ebc92cda))

## [0.44.0](https://github.com/Bermos/Kitchen/compare/v0.43.0...v0.44.0) (2026-10-16)


### Features

* **registry:** give every project registry accounts of its own ([#637](https://github.com/Bermos/Kitchen/issues/637)) ([6d3320f](https://github.com/Bermos/Kitchen/commit/6d3320f893d8db90274cd2512ff4c935ea246614))
* **signals:** warn before the platform's own volumes fill up ([#634](https://github.com/Bermos/Kitchen/issues/634)) ([90407cd](https://github.com/Bermos/Kitchen/commit/90407cdc833ceb418c9e095d960ce0f4d227ad53))


### Bug fixes

* **api:** read a body's project the way the handler reads it ([252c96e](https://github.com/Bermos/Kitchen/commit/252c96eb4ef8f7086351fdfbfd38ad7506edeae0))
* **auth:** reserve upstream identity provider management to the platform ([bcf2f10](https://github.com/Bermos/Kitchen/commit/bcf2f1077a0982dd84b71cd8afda7d78b35a2793))
* **chart:** run zot 2.1.22, which keeps one project's layers from another ([#638](https://github.com/Bermos/Kitchen/issues/638)) ([669a826](https://github.com/Bermos/Kitchen/commit/669a8266fd6391aa2b65b3b566c02b681267733b))
* **deps:** bump OpenTelemetry, x/text and Cilium for reachable advisories ([#635](https://github.com/Bermos/Kitchen/issues/635)) ([8e8f78d](https://github.com/Bermos/Kitchen/commit/8e8f78d5bdca664c3d3bf9ba30f3ef1783c1e23c))
* **operator:** explain a build push the registry abandoned mid-upload ([#633](https://github.com/Bermos/Kitchen/issues/633)) ([6feb623](https://github.com/Bermos/Kitchen/commit/6feb6236291bf03648011cc85780d449b4461b6c))
* **operator:** never hand a project a namespace that is not its own ([0a2e83d](https://github.com/Bermos/Kitchen/commit/0a2e83dba6627cdf455be0551aef414f3f3f88a4))

## [0.43.0](https://github.com/Bermos/Kitchen/compare/v0.42.0...v0.43.0) (2026-09-28)


### Features

* **api:** serve the architecture as a graph, declared and observed ([64243d0](https://github.com/Bermos/Kitchen/commit/64243d05b999960fe0cbc6c61eaae0d52670258f))
* **auth:** sign in with a passkey, or a password and a code ([#631](https://github.com/Bermos/Kitchen/issues/631)) ([a8263ad](https://github.com/Bermos/Kitchen/commit/a8263ad2bfe7bfc5094642ac68c11d970d86a37e))
* **cli:** add kitchen topology ([9ee5f70](https://github.com/Bermos/Kitchen/commit/9ee5f700a07ca0cdb2f9aea389abeb406116b168))
* **ui:** draw the architecture with live traffic flowing along it ([388e7c4](https://github.com/Bermos/Kitchen/commit/388e7c491d9a0045174dff28d085e28fd82de102))


### Bug fixes

* **chart:** run the bundled object store from a MinIO image that still pulls ([b980b32](https://github.com/Bermos/Kitchen/commit/b980b327aa1b81d5386132d924aad3a178280c23))
* **deps:** bump grpc to v1.83.1 for GO-2026-6348 ([d8a2ce1](https://github.com/Bermos/Kitchen/commit/d8a2ce1bbacd96be18938d28ae329415c32b26c5)), closes [#613](https://github.com/Bermos/Kitchen/issues/613)
* **ui:** offer only connections of the right capability in pickers ([#630](https://github.com/Bermos/Kitchen/issues/630)) ([1c4346c](https://github.com/Bermos/Kitchen/commit/1c4346c23214e0e9cdbaada8eb1ec6fd1e07346c))

## [0.42.0](https://github.com/Bermos/Kitchen/compare/v0.41.0...v0.42.0) (2026-09-15)


### ⚠ BREAKING CHANGES

* **auth:** a personal key issued by 0.41.0 holds nothing until it is reissued. That release wrote the credential at the identity provider and nothing on the platform, because there was nothing yet to narrow; a key now holds what its entry on the Kitchen singleton says, and a key with no entry is refused rather than read as unrestricted — which is what makes removing an entry a revocation. Such a key reads as unrecognised in `kitchen keys list` and on the Account screen.

### Features

* **api:** read a variable's own value back, never what it points at ([#606](https://github.com/Bermos/Kitchen/issues/606)) ([68a8318](https://github.com/Bermos/Kitchen/commit/68a83186a85a9ae8f84caf01992a559e8c1aaf77)), closes [#610](https://github.com/Bermos/Kitchen/issues/610)
* **auth:** narrow a personal key to named projects and a role inside them ([#596](https://github.com/Bermos/Kitchen/issues/596)) ([f5f53d5](https://github.com/Bermos/Kitchen/commit/f5f53d51f8ce8e28d1e9413b9fa57e874a9bd43d))


### Bug fixes

* **operator:** say why a deploy failed on the deployment status and in the pull request ([#605](https://github.com/Bermos/Kitchen/issues/605)) ([b1dbc2e](https://github.com/Bermos/Kitchen/commit/b1dbc2e549934a04dc5239eaa1071312ef570ad6))
* **ui:** focus the shell's main landmark so a new screen can be scrolled by keyboard ([25bccf2](https://github.com/Bermos/Kitchen/commit/25bccf21b5f9026f291cef6861d063abadc95a99)), closes [#600](https://github.com/Bermos/Kitchen/issues/600)
* **ui:** make the shell a fixed-height frame so the sidebar stays put ([9cd43e8](https://github.com/Bermos/Kitchen/commit/9cd43e822aae9e72576ba2b8e7b2927960c0c092)), closes [#600](https://github.com/Bermos/Kitchen/issues/600)

## [0.41.0](https://github.com/Bermos/Kitchen/compare/v0.40.5...v0.41.0) (2026-09-14)


### Features

* read a claim's process list from the repository, and issue personal keys ([#594](https://github.com/Bermos/Kitchen/issues/594)) ([3207994](https://github.com/Bermos/Kitchen/commit/3207994d179ee2bbdf944721df6cc21a5559d5aa))

## [0.40.5](https://github.com/Bermos/Kitchen/compare/v0.40.4...v0.40.5) (2026-09-09)


### Bug fixes

* **chart:** admit the shared Gateway to cert-manager's HTTP-01 solvers so custom domains issue ([#591](https://github.com/Bermos/Kitchen/issues/591)) ([ab2973e](https://github.com/Bermos/Kitchen/commit/ab2973e7d91e87560278512b331c40017d8afc5b))

## [0.40.4](https://github.com/Bermos/Kitchen/compare/v0.40.3...v0.40.4) (2026-09-09)


### Bug fixes

* **operator:** publish a verified domain on port 80 while its certificate issues ([#589](https://github.com/Bermos/Kitchen/issues/589)) ([a474221](https://github.com/Bermos/Kitchen/commit/a474221c1a76f10f35fc8d268c902bb2f9f13231)), closes [#573](https://github.com/Bermos/Kitchen/issues/573)


### Documentation

* **agents:** tell the orchestrator to close the fossil every cut leaves ([#587](https://github.com/Bermos/Kitchen/issues/587)) ([ac6b70a](https://github.com/Bermos/Kitchen/commit/ac6b70a91c4fc37925302d4eefcf3ea9c55bce21))

## [0.40.3](https://github.com/Bermos/Kitchen/compare/v0.40.2...v0.40.3) (2026-09-09)


### Bug fixes

* **deps:** move the whole Kubernetes stack to 1.35 ([#584](https://github.com/Bermos/Kitchen/issues/584)) ([7aef2e4](https://github.com/Bermos/Kitchen/commit/7aef2e4992f51c3c3d3313f5f32e4bbacb559314)), closes [#377](https://github.com/Bermos/Kitchen/issues/377)


### Documentation

* say each claim type once, and stop calling a closed gap open ([#582](https://github.com/Bermos/Kitchen/issues/582)) ([1d63483](https://github.com/Bermos/Kitchen/commit/1d6348378fcf156540f892bfe3fa44e2d646d942)), closes [#413](https://github.com/Bermos/Kitchen/issues/413)

## [0.40.2](https://github.com/Bermos/Kitchen/compare/v0.40.1...v0.40.2) (2026-09-09)


### Bug fixes

* **api:** stop counting edge-answered requests as an environment's own traffic ([#578](https://github.com/Bermos/Kitchen/issues/578)) ([af2090e](https://github.com/Bermos/Kitchen/commit/af2090e10bc4fbb3018288170ac5ec52f41d3b2e)), closes [#574](https://github.com/Bermos/Kitchen/issues/574)

## [0.40.1](https://github.com/Bermos/Kitchen/compare/v0.40.0...v0.40.1) (2026-09-08)


### Bug fixes

* **operator:** build a pnpm repository on a builder that has a pnpm buildpack ([#569](https://github.com/Bermos/Kitchen/issues/569)) ([07f8bf0](https://github.com/Bermos/Kitchen/commit/07f8bf0ef0efc164fa4d4daa0db3205bef101a2d)), closes [#568](https://github.com/Bermos/Kitchen/issues/568)

## [0.40.0](https://github.com/Bermos/Kitchen/compare/v0.39.0...v0.40.0) (2026-09-08)


### Features

* **auth:** a platform credential that holds scopes rather than the operator role ([#542](https://github.com/Bermos/Kitchen/issues/542)) ([10f812c](https://github.com/Bermos/Kitchen/commit/10f812c13b0cb7393ce5461ae3a9b4fe9694eda4))
* **operator:** grow the platform's own volumes on a running install ([#552](https://github.com/Bermos/Kitchen/issues/552)) ([bd6aa1e](https://github.com/Bermos/Kitchen/commit/bd6aa1e5d0ca146c4b4dcdbb6e88fded2727a404)), closes [#533](https://github.com/Bermos/Kitchen/issues/533)


### Bug fixes

* **api:** an open alert carries the current round's reading, and says when it was taken ([#546](https://github.com/Bermos/Kitchen/issues/546)) ([7c28722](https://github.com/Bermos/Kitchen/commit/7c28722e50c4be7ab002346848f77f6d05194753)), closes [#532](https://github.com/Bermos/Kitchen/issues/532)
* **chart,operator:** bound ClickHouse's own system.* log tables and collect what they orphan ([#549](https://github.com/Bermos/Kitchen/issues/549)) ([277d783](https://github.com/Bermos/Kitchen/commit/277d783761561475008d5657fbe5b83bbbe117cc)), closes [#530](https://github.com/Bermos/Kitchen/issues/530)
* **chart:** mount clickhouse.extraConfig by subPath, never over config.d ([#539](https://github.com/Bermos/Kitchen/issues/539)) ([5e90870](https://github.com/Bermos/Kitchen/commit/5e90870e56cc5c54688057afb49b0b3e0fd7b8ce)), closes [#529](https://github.com/Bermos/Kitchen/issues/529)
* **operator:** record the system-log reclaim the moment it happens ([#563](https://github.com/Bermos/Kitchen/issues/563)) ([461a0ee](https://github.com/Bermos/Kitchen/commit/461a0ee51c0c5c9bdcb23504046b9b09036e4ab9)), closes [#562](https://github.com/Bermos/Kitchen/issues/562) [#530](https://github.com/Bermos/Kitchen/issues/530)
* restore the platform credential ([#542](https://github.com/Bermos/Kitchen/issues/542)) that the checkpoint commit undid ([#550](https://github.com/Bermos/Kitchen/issues/550)) ([64b48ce](https://github.com/Bermos/Kitchen/commit/64b48ce337a66eca4002d641d30336f416169661))
* **signals:** judge the store's disk by its volume, not by the database on it ([#538](https://github.com/Bermos/Kitchen/issues/538)) ([1cb910b](https://github.com/Bermos/Kitchen/commit/1cb910b3dd3f7ac86394e3a270105188e708a562)), closes [#531](https://github.com/Bermos/Kitchen/issues/531)
* **ui:** give a restarting pod grace before the upgrade calls it a fault ([#560](https://github.com/Bermos/Kitchen/issues/560)) ([b045851](https://github.com/Bermos/Kitchen/commit/b0458518982576e1302f014fc27d13213819cdf4))
* **ui:** raise the overlay layer above the shell's chrome ([#561](https://github.com/Bermos/Kitchen/issues/561)) ([5829e37](https://github.com/Bermos/Kitchen/commit/5829e3726217efc4cba49637c0a25920e755a11b))

## [0.39.0](https://github.com/Bermos/Kitchen/compare/v0.38.0...v0.39.0) (2026-09-07)


### Features

* **claims:** a binding to another project's offering is requested, and approved ([#524](https://github.com/Bermos/Kitchen/issues/524)) ([42f583a](https://github.com/Bermos/Kitchen/commit/42f583aa00a9123022390e7da4b9cf92402114e5))
* **cli:** warn when the CLI is older than the installation ([#535](https://github.com/Bermos/Kitchen/issues/535)) ([12d39ea](https://github.com/Bermos/Kitchen/commit/12d39eab42274d15817308cf8b21b63bdb4b212c))
* **ui:** a project switcher, and a shell that remembers which project you were in ([#536](https://github.com/Bermos/Kitchen/issues/536)) ([47e5213](https://github.com/Bermos/Kitchen/commit/47e52137f7f05f485ead9c267dceb034e91c3b09))
* **ui:** make creating a project a screen, and ask for its compliance declarations ([#528](https://github.com/Bermos/Kitchen/issues/528)) ([e8280c7](https://github.com/Bermos/Kitchen/commit/e8280c7fbc77ddab21dae9678825f563573719e2))


### Bug fixes

* **build:** give the buildpacks analyze phase the credential that can push ([#537](https://github.com/Bermos/Kitchen/issues/537)) ([038bbcd](https://github.com/Bermos/Kitchen/commit/038bbcd5a59b25e0e42581115a938cbb38306901)), closes [#534](https://github.com/Bermos/Kitchen/issues/534)

## [0.38.0](https://github.com/Bermos/Kitchen/compare/v0.37.0...v0.38.0) (2026-09-07)


### ⚠ BREAKING CHANGES

* **environments:** an Environment serves no consumer until its owners say so, so every existing `service` claim stops resolving on upgrade — the claim goes Failed with the sentence that fixes it, and the consumers' workloads deploy without the binding's variables rather than failing. After upgrading, declare who may bind on each environment an offering is served from: `kitchen api PATCH /environments/<name>/requirements --data '{"serves":["production"]}'`, adding "preview" and "stage" for the classes of consumer that environment is meant to answer. `status.secretName` on a service claim now names the first class that resolved rather than "the binding", and the claim's audit detail `environment` (a string) is now `environments` (a class-to-environment map).

### Features

* **environments:** an environment declares who may bind, and service bindings stop until it does ([#517](https://github.com/Bermos/Kitchen/issues/517)) ([b2c78c9](https://github.com/Bermos/Kitchen/commit/b2c78c9bb5bec8ff31a38a84f27314d46770977b)), closes [#494](https://github.com/Bermos/Kitchen/issues/494)
* **signals:** correlation is a confidence ladder, and the thresholds are the operator's ([#520](https://github.com/Bermos/Kitchen/issues/520)) ([92f5a3c](https://github.com/Bermos/Kitchen/commit/92f5a3c37685c60fdabe40b6fd72ba40f23ec7db))


### Documentation

* **agents:** stop dispatching at 75% usage and checkpoint instead ([#515](https://github.com/Bermos/Kitchen/issues/515)) ([d36857a](https://github.com/Bermos/Kitchen/commit/d36857aadb20a354b95f42ffac32deab66b11b6d))

## [0.37.0](https://github.com/Bermos/Kitchen/compare/v0.36.0...v0.37.0) (2026-09-07)


### Features

* **build:** skip a build whose source tree has not changed, and record the skip ([#510](https://github.com/Bermos/Kitchen/issues/510)) ([77186f9](https://github.com/Bermos/Kitchen/commit/77186f9cefdb5bba717dae1ebf134e2977213da7)), closes [#500](https://github.com/Bermos/Kitchen/issues/500)
* **claims:** a postgres claim's database is signed by the platform's CA ([#511](https://github.com/Bermos/Kitchen/issues/511)) ([3a51b32](https://github.com/Bermos/Kitchen/commit/3a51b324face691a43419852a4f2bb8cc25e5d13))
* **claims:** a project offers a service, and another project claims it ([#512](https://github.com/Bermos/Kitchen/issues/512)) ([e85eb89](https://github.com/Bermos/Kitchen/commit/e85eb89215acf3bf98694e8f82a71686dd75f37c))

## [0.36.0](https://github.com/Bermos/Kitchen/compare/v0.35.0...v0.36.0) (2026-09-07)


### ⚠ BREAKING CHANGES

* **environments:** a promotion stage's environment moves from `<project>.<baseDomain>` to `<project>-<stage>.<baseDomain>` on the operator's first pass after upgrade. Installations running a staged pipeline had two environments claiming production's hostname and one of them silently won; after this, each answers at its own. Production's address is unchanged, as are custom Domains, which point where they are pointed. Anything that hard-codes a stage's generated URL — an OIDC redirect URI registered by hand, a webhook receiver, a bookmark — needs the new address; the operator re-registers the redirect URIs an oidcClient claim manages once the stage republishes.

### Features

* **addons:** record every addon upgrade as a durable, timestamped object ([#483](https://github.com/Bermos/Kitchen/issues/483)) ([f6a6861](https://github.com/Bermos/Kitchen/commit/f6a6861e40e4b0e77fbaae0ffe9c7a4fae40ac89))
* **environments:** an environment can be declared before anything deploys into it ([#509](https://github.com/Bermos/Kitchen/issues/509)) ([25b0a89](https://github.com/Bermos/Kitchen/commit/25b0a89faa4d50c1569e9388b67a8155b9461d67)), closes [#491](https://github.com/Bermos/Kitchen/issues/491)
* **projects:** an internal project — no route, no public hostname ([#504](https://github.com/Bermos/Kitchen/issues/504)) ([49d067f](https://github.com/Bermos/Kitchen/commit/49d067f81d7473fa3eb12786e61d20093a45009e)), closes [#492](https://github.com/Bermos/Kitchen/issues/492)
* **signals:** an alert's tier belongs to the pair (condition, audience) ([#507](https://github.com/Bermos/Kitchen/issues/507)) ([d9e116f](https://github.com/Bermos/Kitchen/commit/d9e116f537770708e854527b9854d0a54785ce9a))
* **signals:** evaluate the catalogue in the background and record transitions ([#484](https://github.com/Bermos/Kitchen/issues/484)) ([4523690](https://github.com/Bermos/Kitchen/commit/4523690565bae18884d7bf11967ae73dbdc8dba4))
* **ui:** split the project page into six screens ([#486](https://github.com/Bermos/Kitchen/issues/486)) ([651408f](https://github.com/Bermos/Kitchen/commit/651408f1b236bf6a47bb193567efd3a585e9f3ca))


### Bug fixes

* **build:** make a stock Nuxt application deploy on the default path ([#485](https://github.com/Bermos/Kitchen/issues/485)) ([2dd2679](https://github.com/Bermos/Kitchen/commit/2dd2679ca6d004d10dafc9cc7e5c61a7a1486d1f))
* **build:** put Node in the image a stock Nuxt app is started from ([#508](https://github.com/Bermos/Kitchen/issues/508)) ([8ef61ad](https://github.com/Bermos/Kitchen/commit/8ef61ad2ae05f794820ba6e28d135e2cafb1d2cd)), closes [#468](https://github.com/Bermos/Kitchen/issues/468)
* **environments:** give a promotion stage its own type and its own hostname ([#505](https://github.com/Bermos/Kitchen/issues/505)) ([8f8ed68](https://github.com/Bermos/Kitchen/commit/8f8ed68fbc439801dd6364eff6cc7f90d1adbf5c)), closes [#490](https://github.com/Bermos/Kitchen/issues/490)
* **security:** the six low-severity findings from the follow-up review ([#506](https://github.com/Bermos/Kitchen/issues/506)) ([9a1c483](https://github.com/Bermos/Kitchen/commit/9a1c48361c44e8e9e0a3c2b926fcc94b3ac6204e))


### Documentation

* spike on services consumed across projects, and what it needs ([#488](https://github.com/Bermos/Kitchen/issues/488)) ([2fb709d](https://github.com/Bermos/Kitchen/commit/2fb709db62ba626d07f0e8f4cf732d8063f3efeb))

## [0.35.0](https://github.com/Bermos/Kitchen/compare/v0.34.1...v0.35.0) (2026-09-06)


### ⚠ BREAKING CHANGES

* **security:** archives are encrypted by default, so an installation that already has a backup destination and no encryption key stops uploading until it supplies one — `PUT /platform/backup/destination` with `encryption.key`, or the Backup screen — or says `encryption.mode: none` to keep writing them in the clear on purpose. The Kitchen's BackupReady condition names which of the two it is waiting for. A destination whose endpoint is not https is refused on its next write and reported on the condition until it is fixed or admitted with `allowInsecureEndpoint`.

### Features

* **ui:** give the dashboard four scopes and decide screens by what they are ([#482](https://github.com/Bermos/Kitchen/issues/482)) ([e3d47fb](https://github.com/Bermos/Kitchen/commit/e3d47fb0801e6715ca7706b5580e3becaf81f9a9))


### Bug fixes

* **security:** encrypt a scheduled backup archive and refuse a plaintext destination ([#479](https://github.com/Bermos/Kitchen/issues/479)) ([eb1d78a](https://github.com/Bermos/Kitchen/commit/eb1d78a39c508852822f3025f90f98e6952556ec)), closes [#430](https://github.com/Bermos/Kitchen/issues/430)
* **security:** make the audit chain's anchor survive its own removal ([#478](https://github.com/Bermos/Kitchen/issues/478)) ([a9bc697](https://github.com/Bermos/Kitchen/commit/a9bc6975cdf386725b6e7907d894f5b2a9f286eb)), closes [#428](https://github.com/Bermos/Kitchen/issues/428)

## [0.34.1](https://github.com/Bermos/Kitchen/compare/v0.34.0...v0.34.1) (2026-09-06)


### Bug fixes

* **claims:** say when a serve-mode inngest claim covers the web process alone ([#462](https://github.com/Bermos/Kitchen/issues/462)) ([b1439fb](https://github.com/Bermos/Kitchen/commit/b1439fbb2847d7c1156a801ac6480499f600199c)), closes [#405](https://github.com/Bermos/Kitchen/issues/405)
* **security:** pin every image the operator runs by digest ([#463](https://github.com/Bermos/Kitchen/issues/463)) ([ce341cf](https://github.com/Bermos/Kitchen/commit/ce341cf018518f8f2dc0e99ad978b60d925bfe30)), closes [#427](https://github.com/Bermos/Kitchen/issues/427)
* **security:** reserve the hostnames the platform serves from project names ([#464](https://github.com/Bermos/Kitchen/issues/464)) ([9598f27](https://github.com/Bermos/Kitchen/commit/9598f2760efad95557adf9dbaf1a46ca3319b13b)), closes [#423](https://github.com/Bermos/Kitchen/issues/423)
* **security:** verify a replayed decision against the digests that name it ([#466](https://github.com/Bermos/Kitchen/issues/466)) ([6617b5c](https://github.com/Bermos/Kitchen/commit/6617b5c0e7d842a73c583f675802d5911b4b20ca)), closes [#429](https://github.com/Bermos/Kitchen/issues/429)


### Documentation

* **ux:** mockups for the UI restructure and alerting model ([83afc1a](https://github.com/Bermos/Kitchen/commit/83afc1aa821c0986459c3298b84d5ac0f5040a22))

## [0.34.0](https://github.com/Bermos/Kitchen/compare/v0.33.4...v0.34.0) (2026-09-06)


### Features

* **api:** link a build, a release and a preview back to the source ([#460](https://github.com/Bermos/Kitchen/issues/460)) ([82be150](https://github.com/Bermos/Kitchen/commit/82be150268b77609159e9db809287ae2157f7ec7))
* **claims:** mount a binding's CA, so verify-full is the platform's plumbing ([#461](https://github.com/Bermos/Kitchen/issues/461)) ([7cf8a0e](https://github.com/Bermos/Kitchen/commit/7cf8a0e6a63feb03f3f3643711020a537c2d5f33)), closes [#456](https://github.com/Bermos/Kitchen/issues/456)


### Bug fixes

* **claims:** reconcile a binding, and hand a CloudNativePG one its CA ([#458](https://github.com/Bermos/Kitchen/issues/458)) ([24eca0d](https://github.com/Bermos/Kitchen/commit/24eca0d6396df3d4f327b44bdf9ae1bc8226383d)), closes [#398](https://github.com/Bermos/Kitchen/issues/398)
* **security:** clone the commit so a Dockerfile cannot read the git token ([#459](https://github.com/Bermos/Kitchen/issues/459)) ([7c1ccf6](https://github.com/Bermos/Kitchen/commit/7c1ccf69ced423010fa89f5861e2fc9d03d5e182))

## [0.33.4](https://github.com/Bermos/Kitchen/compare/v0.33.3...v0.33.4) (2026-09-06)


### Bug fixes

* **api:** give every condition a severity, so a setting is not a failure ([#453](https://github.com/Bermos/Kitchen/issues/453)) ([720316a](https://github.com/Bermos/Kitchen/commit/720316a01a0e271e971d35a0f8d76fc1d75c489e))
* **claims:** give a self-hosted inngest claim a deletionPolicy ([#454](https://github.com/Bermos/Kitchen/issues/454)) ([ab039fb](https://github.com/Bermos/Kitchen/commit/ab039fb8db3705e519747f2ab945087eb8b697d5)), closes [#407](https://github.com/Bermos/Kitchen/issues/407)
* **clickhouse:** cast resource aggregates before coercing non-finite ones ([#452](https://github.com/Bermos/Kitchen/issues/452)) ([a757a7b](https://github.com/Bermos/Kitchen/commit/a757a7bb6dea3ff44d075158f19f26f97ffe0553))

## [0.33.3](https://github.com/Bermos/Kitchen/compare/v0.33.2...v0.33.3) (2026-09-06)


### Bug fixes

* **api:** tell a caller why the audit log cannot be read ([#447](https://github.com/Bermos/Kitchen/issues/447)) ([744c1ef](https://github.com/Bermos/Kitchen/commit/744c1ef0ddd854fe2ed7b9fb66cb8f08222dc720)), closes [#441](https://github.com/Bermos/Kitchen/issues/441)
* **operator:** say why a run failed when its container never printed anything ([#451](https://github.com/Bermos/Kitchen/issues/451)) ([0c5ba24](https://github.com/Bermos/Kitchen/commit/0c5ba243ea24298462aad7b08ee88af56bff348b)), closes [#442](https://github.com/Bermos/Kitchen/issues/442)
* **operator:** send a command through the CNB launcher on a buildpacks image ([#444](https://github.com/Bermos/Kitchen/issues/444)) ([2047624](https://github.com/Bermos/Kitchen/commit/204762495480cc2cb6917a84234ff171b5a193a1)), closes [#440](https://github.com/Bermos/Kitchen/issues/440)
* **security:** keep the registry push credential out of third-party build code ([#448](https://github.com/Bermos/Kitchen/issues/448)) ([cdd9853](https://github.com/Bermos/Kitchen/commit/cdd9853a602c8b960fff58cef72e99212cee5a41))
* **security:** refuse a fromSecret naming the platform's own credentials ([#450](https://github.com/Bermos/Kitchen/issues/450)) ([92b4fdf](https://github.com/Bermos/Kitchen/commit/92b4fdffbdd242067e33575901b0ed139748cb2b)), closes [#426](https://github.com/Bermos/Kitchen/issues/426)

## [0.33.2](https://github.com/Bermos/Kitchen/compare/v0.33.1...v0.33.2) (2026-09-05)


### Bug fixes

* **clickhouse:** coerce non-finite resource aggregates ([a785e5d](https://github.com/Bermos/Kitchen/commit/a785e5df7873a81aca0c0d3a7d01f44ecadf0e18))

## [0.33.1](https://github.com/Bermos/Kitchen/compare/v0.33.0...v0.33.1) (2026-09-05)


### Bug fixes

* **api:** make the log query's filter a compiled language, not raw SQL ([#434](https://github.com/Bermos/Kitchen/issues/434)) ([cebf823](https://github.com/Bermos/Kitchen/commit/cebf823e517f705cf93d8239c7a92396384b670b)), closes [#421](https://github.com/Bermos/Kitchen/issues/421)
* **network:** serve the accounts database over TLS, and refuse anything else ([#420](https://github.com/Bermos/Kitchen/issues/420)) ([eb2c2ab](https://github.com/Bermos/Kitchen/commit/eb2c2ab2387aca85949832828854ef9a55d4965c))
* **network:** serve the object store over TLS, and hand every binding the CA ([#433](https://github.com/Bermos/Kitchen/issues/433)) ([29ec9cd](https://github.com/Bermos/Kitchen/commit/29ec9cdc37a954858a09f23bbc19afe786dbb575)), closes [#382](https://github.com/Bermos/Kitchen/issues/382)
* **network:** serve the telemetry store over TLS, verified against a CA the platform mints ([#414](https://github.com/Bermos/Kitchen/issues/414)) ([9bb4752](https://github.com/Bermos/Kitchen/commit/9bb4752f1fd57612f0d9f121df263e9183c1d27f))
* **security:** close the low-severity findings of the 2026-09-03 review ([#432](https://github.com/Bermos/Kitchen/issues/432)) ([cf7ffce](https://github.com/Bermos/Kitchen/commit/cf7ffceb12ac06679292b19eb0924bff764663b6)), closes [#325](https://github.com/Bermos/Kitchen/issues/325)
* **security:** give a pull request from a fork nothing by default ([#437](https://github.com/Bermos/Kitchen/issues/437)) ([11feb39](https://github.com/Bermos/Kitchen/commit/11feb39999c49d4ddfe689a8a90c202b21a1999a)), closes [#422](https://github.com/Bermos/Kitchen/issues/422)

## [0.33.0](https://github.com/Bermos/Kitchen/compare/v0.32.0...v0.33.0) (2026-09-05)


### Features

* **api:** write the volume a bound claim needs, so nothing needs kubectl ([#412](https://github.com/Bermos/Kitchen/issues/412)) ([c360586](https://github.com/Bermos/Kitchen/commit/c3605861576a3b2cb855f7dd1cf14f31e9936e47))
* **claims:** back up the databases this platform runs, and say how far back ([#411](https://github.com/Bermos/Kitchen/issues/411)) ([01953de](https://github.com/Bermos/Kitchen/commit/01953dec184934e00c57daed521f019c3cb6f6c8))
* **claims:** recover a database this cluster runs to a moment in the past ([#415](https://github.com/Bermos/Kitchen/issues/415)) ([7abc7e1](https://github.com/Bermos/Kitchen/commit/7abc7e19961f2c00b5225a66f7935f8bce40a8da))
* **operator:** a posture a workload declares for itself, over the project's ([#410](https://github.com/Bermos/Kitchen/issues/410)) ([891f867](https://github.com/Bermos/Kitchen/commit/891f867646f10eae20b23a29d5256f8b6adf7ac8)), closes [#399](https://github.com/Bermos/Kitchen/issues/399)
* **platform:** prepare a volume before the process that cannot start on it ([#409](https://github.com/Bermos/Kitchen/issues/409)) ([2ccd384](https://github.com/Bermos/Kitchen/commit/2ccd384d0643b879c4c27f2bfdef2e81fc384014)), closes [#348](https://github.com/Bermos/Kitchen/issues/348)


### Bug fixes

* **claims:** take a database's backup schedule with the database ([#417](https://github.com/Bermos/Kitchen/issues/417)) ([874b25d](https://github.com/Bermos/Kitchen/commit/874b25db69846394a8c9b78de3372090115b02a5)), closes [#416](https://github.com/Bermos/Kitchen/issues/416)

## [0.32.0](https://github.com/Bermos/Kitchen/compare/v0.31.0...v0.32.0) (2026-09-04)


### Features

* **api:** deploy the commit an environment is on again with today's settings ([#403](https://github.com/Bermos/Kitchen/issues/403)) ([9d826f2](https://github.com/Bermos/Kitchen/commit/9d826f2aec8b8e3536504380f8abb25535a03215)), closes [#392](https://github.com/Bermos/Kitchen/issues/392)
* **claims:** a self-hosted Inngest, one server per environment ([#400](https://github.com/Bermos/Kitchen/issues/400)) ([03ab22e](https://github.com/Bermos/Kitchen/commit/03ab22edcb4f4e9a11aab75bfd1f21b5e65bdb8d))


### Bug fixes

* **operator:** end a deploy task whose pod can never be created, and say so on the environment ([#401](https://github.com/Bermos/Kitchen/issues/401)) ([2de120e](https://github.com/Bermos/Kitchen/commit/2de120e9f3987d53681ec8c9bd435a639b412bd3)), closes [#391](https://github.com/Bermos/Kitchen/issues/391) [#393](https://github.com/Bermos/Kitchen/issues/393)


### Documentation

* translate a Helm chart into a project, since the platform will not install one ([#404](https://github.com/Bermos/Kitchen/issues/404)) ([f2b9be8](https://github.com/Bermos/Kitchen/commit/f2b9be8702674e659bb75a029b444af058f2d682))

## [0.31.0](https://github.com/Bermos/Kitchen/compare/v0.30.0...v0.31.0) (2026-09-04)


### Features

* **claims:** bind a volume the platform did not create, and say who may write it ([#397](https://github.com/Bermos/Kitchen/issues/397)) ([d3d1482](https://github.com/Bermos/Kitchen/commit/d3d1482f2e4457161e910088ebed582fdd610bb8)), closes [#346](https://github.com/Bermos/Kitchen/issues/346)
* **notifications:** tell somebody when a deploy lands or breaks ([#395](https://github.com/Bermos/Kitchen/issues/395)) ([4418b2e](https://github.com/Bermos/Kitchen/commit/4418b2e1cc55f47dbe0019b741337daa8e5c5010)), closes [#77](https://github.com/Bermos/Kitchen/issues/77)

## [0.30.0](https://github.com/Bermos/Kitchen/compare/v0.29.0...v0.30.0) (2026-09-04)


### Features

* **claims:** bound preview environments, and idle their infrastructure with them ([#386](https://github.com/Bermos/Kitchen/issues/386)) ([938f01a](https://github.com/Bermos/Kitchen/commit/938f01abeace6ead48f48aabce3c66ca01cfeee8)), closes [#294](https://github.com/Bermos/Kitchen/issues/294)
* **claims:** recover a claim's data to a moment, where the provider can ([#385](https://github.com/Bermos/Kitchen/issues/385)) ([b3caaba](https://github.com/Bermos/Kitchen/commit/b3caaba610b1ecf9dcfa2c776227eb9d52d2c85b))


### Bug fixes

* **api:** bound the repository preflight to what the connection lists ([#389](https://github.com/Bermos/Kitchen/issues/389)) ([2824ed1](https://github.com/Bermos/Kitchen/commit/2824ed1d99b6e4c636eb0525daabe354283a53cb)), closes [#331](https://github.com/Bermos/Kitchen/issues/331)
* **auth:** refuse the api-key plugin's endpoints to everyone but the platform ([#388](https://github.com/Bermos/Kitchen/issues/388)) ([06ed1df](https://github.com/Bermos/Kitchen/commit/06ed1dff976ae6f539f438fe0e833dffa7822495)), closes [#357](https://github.com/Bermos/Kitchen/issues/357)
* **cli:** let the link file choose an installation, never introduce one ([#387](https://github.com/Bermos/Kitchen/issues/387)) ([51b09f0](https://github.com/Bermos/Kitchen/commit/51b09f0e3dc602dd6f6b07313572375ae680c6f6)), closes [#317](https://github.com/Bermos/Kitchen/issues/317)

## [0.29.0](https://github.com/Bermos/Kitchen/compare/v0.28.0...v0.29.0) (2026-09-04)


### Features

* **ui:** put a failing project where the eye lands, with the way out beside it ([#381](https://github.com/Bermos/Kitchen/issues/381)) ([ef27188](https://github.com/Bermos/Kitchen/commit/ef27188e5144a494560e49df88ce65e25d203990)), closes [#180](https://github.com/Bermos/Kitchen/issues/180)
* **ui:** say how old every screen is, and let a reader pause it ([#380](https://github.com/Bermos/Kitchen/issues/380)) ([d8dac44](https://github.com/Bermos/Kitchen/commit/d8dac4405ef3f3b4e2d96f4c61c00d569433dc7d)), closes [#182](https://github.com/Bermos/Kitchen/issues/182)


### Bug fixes

* **chart:** deny ingress to the platform namespace, and require TLS on database bindings ([#379](https://github.com/Bermos/Kitchen/issues/379)) ([26a8f6c](https://github.com/Bermos/Kitchen/commit/26a8f6ce59400ea33d9fa9e9d7c51bc19de60594))
* **deps:** clear nine reachable advisories in cilium and prometheus ([#376](https://github.com/Bermos/Kitchen/issues/376)) ([481bedf](https://github.com/Bermos/Kitchen/commit/481bedf6a6abb00c09aef7270f8e8faf770a6645))

## [0.28.0](https://github.com/Bermos/Kitchen/compare/v0.27.0...v0.28.0) (2026-09-04)


### Features

* **compliance:** evidence for artifacts the platform did not build ([#375](https://github.com/Bermos/Kitchen/issues/375)) ([15d4f45](https://github.com/Bermos/Kitchen/commit/15d4f45193626e05b54c7fee948995993a45d318))
* **platform:** configure vendored software with a file, not only variables ([#373](https://github.com/Bermos/Kitchen/issues/373)) ([cd22f07](https://github.com/Bermos/Kitchen/commit/cd22f07c8ed9bc2bc5716e55c7129b7a80ce69c3))

## [0.27.0](https://github.com/Bermos/Kitchen/compare/v0.26.0...v0.27.0) (2026-09-04)


### Features

* **api:** a project with no repository declares its workloads here ([#366](https://github.com/Bermos/Kitchen/issues/366)) ([802d0ac](https://github.com/Bermos/Kitchen/commit/802d0acbb459f202e7cdb5506a1d6a9dcfe49a96))
* **operator:** a moved tag is what a push is, for an image this platform did not build ([#368](https://github.com/Bermos/Kitchen/issues/368)) ([9c6f5be](https://github.com/Bermos/Kitchen/commit/9c6f5be18db94305ffd45f56e2d3f1f2bca519f3))


### Bug fixes

* **ui:** serve the dashboard with a content security policy ([#371](https://github.com/Bermos/Kitchen/issues/371)) ([8d5e25b](https://github.com/Bermos/Kitchen/commit/8d5e25b5be63a599ac6bd2b3fead7460b7f4d195)), closes [#321](https://github.com/Bermos/Kitchen/issues/321)

## [0.26.0](https://github.com/Bermos/Kitchen/compare/v0.25.0...v0.26.0) (2026-09-04)


### ⚠ BREAKING CHANGES

* **platform:** `Project.spec.source` is a union. A repository now lives under `source.git` rather than directly on `source`, and `spec.registry` is optional and refused on a project whose source is an image. A Project stored in the old shape reads as having no source at all, so an existing installation's Projects have to be rewritten into `source.git` once.

### Features

* **backup:** a schedule, an off-cluster destination, and a signal when they stop ([#364](https://github.com/Bermos/Kitchen/issues/364)) ([97809af](https://github.com/Bermos/Kitchen/commit/97809afed72271f5df6af799e240fcf01a03cfee))
* **operator:** fsGroup, so a non-root workload can write the volume it was given ([#355](https://github.com/Bermos/Kitchen/issues/355)) ([3bd3ede](https://github.com/Bermos/Kitchen/commit/3bd3edeb0e6c92d1749a66b2ad81dddc878039b6)), closes [#347](https://github.com/Bermos/Kitchen/issues/347)
* **platform:** a workload can run an image this platform did not build ([#362](https://github.com/Bermos/Kitchen/issues/362)) ([c63554f](https://github.com/Bermos/Kitchen/commit/c63554ff53a8ea59177af6c537a48baf95aa3d0f))


### Bug fixes

* **api:** destroying a claim's data is the admin's, not the developer's ([#359](https://github.com/Bermos/Kitchen/issues/359)) ([da616ce](https://github.com/Bermos/Kitchen/commit/da616cee8a46348c70f4799c6f1181209649926a)), closes [#320](https://github.com/Bermos/Kitchen/issues/320)
* **auth:** keep a CI key to the token exchange it exists for ([#356](https://github.com/Bermos/Kitchen/issues/356)) ([c66fdd8](https://github.com/Bermos/Kitchen/commit/c66fdd8343facb8be1580cd6358e967cd3abb4d6)), closes [#318](https://github.com/Bermos/Kitchen/issues/318)
* **auth:** serve the operator's /kitchen prefix on a private listener ([#360](https://github.com/Bermos/Kitchen/issues/360)) ([20527f2](https://github.com/Bermos/Kitchen/commit/20527f276b66d3acb186304205710ee2d715f08d))

## [0.25.0](https://github.com/Bermos/Kitchen/compare/v0.24.0...v0.25.0) (2026-09-04)


### Features

* **compliance:** a unit's evidence describes every image it ships ([#353](https://github.com/Bermos/Kitchen/issues/353)) ([5f1a3a4](https://github.com/Bermos/Kitchen/commit/5f1a3a49441aeaa0bccf90224d66df90e637bd4c)), closes [#300](https://github.com/Bermos/Kitchen/issues/300)
* **compliance:** answer how a commit arrived on GitLab and Gitea ([#351](https://github.com/Bermos/Kitchen/issues/351)) ([f52e152](https://github.com/Bermos/Kitchen/commit/f52e152cfc2de029e1a9271452b8067e44953def))
* **operator:** an installation whose builds are legitimately slow can say so ([#343](https://github.com/Bermos/Kitchen/issues/343)) ([e020aea](https://github.com/Bermos/Kitchen/commit/e020aea47f3ad91a9af09c320ce87cb99c6e6d11)), closes [#223](https://github.com/Bermos/Kitchen/issues/223)


### Bug fixes

* **claims:** give every claim through a redis connection a database of its own ([#344](https://github.com/Bermos/Kitchen/issues/344)) ([be8815c](https://github.com/Bermos/Kitchen/commit/be8815cb4dae8ad0480e7027a584f632ea84ca31))
* **cli:** the platform commands say they are the dashboard's, and why ([#352](https://github.com/Bermos/Kitchen/issues/352)) ([316d853](https://github.com/Bermos/Kitchen/commit/316d8532fa1f3b9f9e96ada82d009256e83cb0ae))


### Documentation

* **spikes:** render five real charts and report what Kitchen cannot express ([#342](https://github.com/Bermos/Kitchen/issues/342)) ([d62bfd4](https://github.com/Bermos/Kitchen/commit/d62bfd4255310ab4365d8df1fa4d87e844429c3b))

## [0.24.0](https://github.com/Bermos/Kitchen/compare/v0.23.1...v0.24.0) (2026-09-03)


### ⚠ BREAKING CHANGES

* **platform:** `ProcessSpec.Previews` is now `*bool`, so that an absent value can mean "the default for this type" — off for a worker and a scheduled job, on for a service — and `false` can mean false. The wire shape is unchanged and stored objects read identically; Go code reading the field directly should call `PreviewsEnabled()` instead.
* **operator:** spec.scaleToZero.install, spec.databases.install and spec.databases.operatorNamespace are removed from the Kitchen object, along with status.scaleToZero and status.databases. The chart values scaleToZero.install.enabled and databases.install.enabled keep their names and their meaning — they grant the install account — and the operator seeds an Addon asking for the install, so an installation that had both set keeps installing. An installation that granted the account without setting the singleton field will now install; set spec.install false on the seeded Addon to keep it from doing so. The two roll-up conditions, ScaleToZeroReady and DatabasesReady, stay on the singleton.
* **claims:** a claim that never said what its previews get used to give them production's binding; its previews now get what the provider declares — a branch from Neon, a fresh database from CloudNativePG. previewMode: shared on the claim restores what it had. previewBranching: true still reads as the provider's own mode.
* **api:** the REST API now enforces the developer/operator split from docs/AUTH.md. A token that could call every route can now call what its account's roles allow. Installations upgrading into this have their operator list seeded from the accounts that exist, so nothing locks itself out — that list should be reviewed and narrowed.
* **api:** `value` and `previewValue` are gone from every environment variable in a response; `set` and `previewSet` report presence instead. Anything reading values out of GET /projects/{name} breaks, and it should have been reading them out of the Secret it wrote them to.
* the collector's ClusterRole now needs nodes/proxy and nodes/pods. Naming the claim behind a filling volume requires the kubelet's /pods endpoint, and a 403 there fails the whole kubelet scrape — CPU and memory collection stop along with the volume metrics. Installs that set collector.rbac.create=false and supply the role themselves must add both grants before upgrading.
* **chart:** the `logs.*` values are replaced by `collector.*`. The chart README carries the old-to-new mapping. Installs that never overrode them need no change.

### Features

* **access:** record who may do what on the objects the access is about ([513403c](https://github.com/Bermos/Kitchen/commit/513403c639211cf46a42ffa29523d77177274fb9)), closes [#103](https://github.com/Bermos/Kitchen/issues/103)
* **api:** answer what is actually running, not only what was asked for ([2eb3999](https://github.com/Bermos/Kitchen/commit/2eb39996f03a4271af3d419dd823f97ca191e7bf))
* **api:** answer what is deployed and no longer compliant ([b21bdba](https://github.com/Bermos/Kitchen/commit/b21bdba4f32bdda5dd41e89e6793826e1c657301))
* **api:** answer what supports a critical function, and what breaks without it ([a966752](https://github.com/Bermos/Kitchen/commit/a966752fcde1878d755f0e9c0872ff7e42d7a4cf))
* **api:** answer why a build failed, and tail it off the pod while there is one ([5be044a](https://github.com/Bermos/Kitchen/commit/5be044acb0ff50244ea412764225523971abfb09))
* **api:** ask the logs a question instead of writing SQL ([6e3bddc](https://github.com/Bermos/Kitchen/commit/6e3bddc8a494b589269df0f892374154027fef0c))
* **api:** attach and detach custom domains ([ab00c6e](https://github.com/Bermos/Kitchen/commit/ab00c6ea29912958eb5b38941e53bf9436ef4c0c))
* **api:** classify privileged transitions in the audit log ([73befde](https://github.com/Bermos/Kitchen/commit/73befde20d34d829248030f1cc5fe1c2c79b82c7)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **api:** close the write gaps for projects, connections, builds and previews ([641e5a7](https://github.com/Bermos/Kitchen/commit/641e5a729f46018cb60b8a9efab9b4fb6d2938d7))
* **api:** configure the registry the platform runs for itself ([732cee1](https://github.com/Bermos/Kitchen/commit/732cee10304ff77444512393b7d9d9bf80e1e1b6)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **api:** create and delete resource claims ([98b1791](https://github.com/Bermos/Kitchen/commit/98b17914edd9727187b61743ca2fd72116525d94))
* **api:** detect a repository's layout before the project exists ([878bf47](https://github.com/Bermos/Kitchen/commit/878bf4732d6d8f6565e89498e9f4dd6ceca94ca5))
* **api:** enforce the role model, and tell the dashboard what it may do ([8241e11](https://github.com/Bermos/Kitchen/commit/8241e112c2fe321c0a6799effc8fbd3a79d30f62))
* **api:** export a project's audit pack ([a9a6cca](https://github.com/Bermos/Kitchen/commit/a9a6cca113140fc1fe8938c041ec085479b27fac))
* **api:** expose the platform's own upgrades ([d78bb79](https://github.com/Bermos/Kitchen/commit/d78bb79c139a19869af5e785aa02368134ccae90))
* **api:** ingest OpenVEX documents as signed evidence on the artifact ([2b8a5c7](https://github.com/Bermos/Kitchen/commit/2b8a5c7d8f3d6e982961bcae0e61b1b0d034f2c6)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **api:** let a project hold a credential the platform did not mint ([00d4d2c](https://github.com/Bermos/Kitchen/commit/00d4d2c2940b57ff20917eaccf1df8bb8ff228d3)), closes [#235](https://github.com/Bermos/Kitchen/issues/235)
* **api:** list a git connection's repositories for the project form ([#164](https://github.com/Bermos/Kitchen/issues/164)) ([c1371fe](https://github.com/Bermos/Kitchen/commit/c1371fe9bed458677fbd3375e63dd6bdb476b5dc))
* **api:** make a CI key a member of one project and nothing else ([4c5b3fa](https://github.com/Bermos/Kitchen/commit/4c5b3fa46c7ff3d6261a839ae4571f00a1be7857)), closes [#111](https://github.com/Bermos/Kitchen/issues/111)
* **api:** make projects self-service, and let their admins manage membership ([d0d62a6](https://github.com/Bermos/Kitchen/commit/d0d62a629dfbeac83c6998299a9ce74ef1e8a8de)), closes [#106](https://github.com/Bermos/Kitchen/issues/106)
* **api:** name a query worth keeping ([734f3a8](https://github.com/Bermos/Kitchen/commit/734f3a828151c4ec1d48c2633b4322dc3609a1c2))
* **api:** re-check the published versions on demand ([b3e810f](https://github.com/Bermos/Kitchen/commit/b3e810fc25b9956998b00757e8a837991d27916c))
* **api:** read a commit as a subject and a body, and let the dashboard open it ([#260](https://github.com/Bermos/Kitchen/issues/260)) ([3bbf4c8](https://github.com/Bermos/Kitchen/commit/3bbf4c8b625cfbf65eec9d12e9427be4e20998aa))
* **api:** read and change the platform's retention model ([b55b671](https://github.com/Bermos/Kitchen/commit/b55b6711b9e0bdd94e761c5d70f521dea8cf89a8))
* **api:** refuse a Kitchen in acme mode that cannot get a certificate ([b4d6a08](https://github.com/Bermos/Kitchen/commit/b4d6a08c6994fe19a5f26396a02dea3b506e1821)), closes [#31](https://github.com/Bermos/Kitchen/issues/31)
* **api:** report the kitchen.json a build read ([9471a05](https://github.com/Bermos/Kitchen/commit/9471a05ff0827d53c8c6304b84fe9827ecaa095f))
* **api:** say what a move between two releases would change ([36ac481](https://github.com/Bermos/Kitchen/commit/36ac4813ee18fcccd975821fd6155a398809afd9)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* **api:** serve a platform update's helm output ([441a3f3](https://github.com/Bermos/Kitchen/commit/441a3f38656df0ace5c92c53fa7386c16dc9e1af))
* **api:** serve resource history and traces ([7036059](https://github.com/Bermos/Kitchen/commit/70360598763030a8a6b6ae2651cf66a329f5b0b2))
* **api:** stop reading environment variable values back ([97797fb](https://github.com/Bermos/Kitchen/commit/97797fb2eb31c4f6bf2741f76fab9143b6c82fc8))
* **api:** test a connection's credential without storing it ([e54b983](https://github.com/Bermos/Kitchen/commit/e54b983147d19deae9607a2e9988f9100c538491))
* **api:** the access recertification and identity routes, and kitchen access ([d29e9a0](https://github.com/Bermos/Kitchen/commit/d29e9a091fcf2abebc94ae4b10dfed70aa183751)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **api:** the platform's own health checks are not a project's traffic ([062f860](https://github.com/Bermos/Kitchen/commit/062f86086ba67e974ee58e805f17284753d52d12))
* **api:** warn when a connection's token cannot report deploys ([18afc14](https://github.com/Bermos/Kitchen/commit/18afc1491da2b6207352b1c674cdfe5cc78951bb))
* **backup:** back the platform up, and restore it ([669a07f](https://github.com/Bermos/Kitchen/commit/669a07f201800e30db3c81be256ef84c127fa9a8)), closes [#74](https://github.com/Bermos/Kitchen/issues/74)
* **build:** a project says which stage of its Dockerfile to ship ([#296](https://github.com/Bermos/Kitchen/issues/296)) ([d9255c5](https://github.com/Bermos/Kitchen/commit/d9255c5ef9292e6a8f86cca723bc348eba51a93d))
* **build:** give a workload's build the auto strategy, and default to it ([#339](https://github.com/Bermos/Kitchen/issues/339)) ([d2c0611](https://github.com/Bermos/Kitchen/commit/d2c0611a3595d13416f14f378512e5f6180816a5)), closes [#305](https://github.com/Bermos/Kitchen/issues/305)
* **chart:** keep a JSON log line's own fields ([2337894](https://github.com/Bermos/Kitchen/commit/233789467adda5da08a0e50bf30a38f926e3dedf))
* **chart:** run one OpenTelemetry collector instead of Vector ([9bfe228](https://github.com/Bermos/Kitchen/commit/9bfe22865a71579756aa1bc0aa8438bf858aa8ec))
* **chart:** run the trace receiver and lift trace ids out of log lines ([2fd9408](https://github.com/Bermos/Kitchen/commit/2fd9408397f3c7ed510d389c29ef065cde2f2b1e))
* **chart:** run zot as the platform's image registry ([69e1f6f](https://github.com/Bermos/Kitchen/commit/69e1f6f37003dc013519dfb42a6771753f887044)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **chart:** switch cert-manager's Gateway API support on ([8f5d5d6](https://github.com/Bermos/Kitchen/commit/8f5d5d6d9b7ef6f9a3e94298225e528324d8b54f))
* **claims:** a workload can claim a volume and say which process mounts it ([#282](https://github.com/Bermos/Kitchen/issues/282)) ([ece6242](https://github.com/Bermos/Kitchen/commit/ece6242e7edc9af0b34bf4afbb0db04378098ce9)), closes [#267](https://github.com/Bermos/Kitchen/issues/267)
* **claims:** an application can ask the platform for a cache or a queue ([#284](https://github.com/Bermos/Kitchen/issues/284)) ([fc9677e](https://github.com/Bermos/Kitchen/commit/fc9677ee0d1d545b10f3f18a39fcbf6a8cb47b82)), closes [#265](https://github.com/Bermos/Kitchen/issues/265)
* **claims:** an application can claim a bucket to put files in ([#281](https://github.com/Bermos/Kitchen/issues/281)) ([89990be](https://github.com/Bermos/Kitchen/commit/89990be5ddc3afd04daad57131dc8885b10f1928)), closes [#266](https://github.com/Bermos/Kitchen/issues/266)
* **claims:** declare what a provider does about previews, idling and deploys ([#280](https://github.com/Bermos/Kitchen/issues/280)) ([3e9f404](https://github.com/Bermos/Kitchen/commit/3e9f404f154282e1cfdfc271d42b2891ad0fb81d))
* **claims:** durable background work has a home the platform can provide ([#283](https://github.com/Bermos/Kitchen/issues/283)) ([a18cbff](https://github.com/Bermos/Kitchen/commit/a18cbfffb2d1d57f27edb99b8685e2e330fe48ab)), closes [#268](https://github.com/Bermos/Kitchen/issues/268)
* **cli:** create a project from the command line ([d255777](https://github.com/Bermos/Kitchen/commit/d255777d9554c36167b85f5fbbe6c6ccd69df627))
* **cli:** kitchen backup ([629b819](https://github.com/Bermos/Kitchen/commit/629b819441ea90f7de7ad6e943dc3c6a16193416))
* **cli:** kitchen config, for the file before it is pushed ([8437807](https://github.com/Bermos/Kitchen/commit/843780700dbb4bf41e8d7c8700d2738d5667b11e))
* **cli:** kitchen link, deploy, logs, env and rollback, built to be driven ([8b51813](https://github.com/Bermos/Kitchen/commit/8b518134b2cbf5fc1c839b5423e9b6145ba44794)), closes [#76](https://github.com/Bermos/Kitchen/issues/76)
* **cli:** kitchen secret, for the credentials the platform did not mint ([a5a44e6](https://github.com/Bermos/Kitchen/commit/a5a44e62141b976e2587efad06771b65af0b65f0)), closes [#235](https://github.com/Bermos/Kitchen/issues/235)
* **cli:** read and submit exploitability assertions from a terminal ([65bc799](https://github.com/Bermos/Kitchen/commit/65bc799997a8fc121cceb0715d105ac7d8598cc6)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **cli:** read the criticality map and the reverse query from a terminal ([055fb99](https://github.com/Bermos/Kitchen/commit/055fb99554123e391f7204aa21b8d069af724883))
* **cli:** read the platform's retention model from a terminal ([69700cd](https://github.com/Bermos/Kitchen/commit/69700cd2f58b5a0d2c084ee2e94b4453bffe5c0d))
* **cli:** report the release a "go install" built ([e820ce6](https://github.com/Bermos/Kitchen/commit/e820ce6ec7c4f836d1deb0fb99f15605045d23e7))
* **cli:** say why a build failed ([45f3614](https://github.com/Bermos/Kitchen/commit/45f3614bd3314a66e89df4aff8253f92a860b38d))
* **cli:** show what a rollback changes before asking ([039e0af](https://github.com/Bermos/Kitchen/commit/039e0affe2ac11043b2879a074dc164e4a82f5b9)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* **cli:** take a project's audit pack from a terminal ([7f589df](https://github.com/Bermos/Kitchen/commit/7f589df88acdeca5bfca326254d550618ee71dcb))
* **gate:** admit a protected preview by project membership, not by being signed in ([5f71367](https://github.com/Bermos/Kitchen/commit/5f71367cfb4963e15eb1073e65ac263f59123dd6)), closes [#110](https://github.com/Bermos/Kitchen/issues/110)
* **git:** implement gitlab and gitea as gitSource providers ([1ef1189](https://github.com/Bermos/Kitchen/commit/1ef11890afd490a8600cba2fd5ebb1b6419a9f0e))
* **git:** report build status back to gitlab and gitea ([cd50259](https://github.com/Bermos/Kitchen/commit/cd50259eafb1ec623e211214791a551f35995770))
* idle environments down to zero pods with KEDA ([#83](https://github.com/Bermos/Kitchen/issues/83)) ([c44218d](https://github.com/Bermos/Kitchen/commit/c44218deee5dc907ac3b4e0a61d908795cf03a90))
* implement the developer/operator split ([c90d526](https://github.com/Bermos/Kitchen/commit/c90d526a1e1ef1dfc6d28bc18f9277f1cbb32e23))
* observe every request the edge serves, and tell the operator what is wrong ([#98](https://github.com/Bermos/Kitchen/issues/98)) ([bc2eb73](https://github.com/Bermos/Kitchen/commit/bc2eb738689a5562cce9d98a307f4947509d53fd))
* **operator:** access recertification cycles, orphan survey and out-of-band detection ([534abdc](https://github.com/Bermos/Kitchen/commit/534abdc4eb3b93c77d0fed2260c01165802ff65e)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **operator:** add a generic database provisioner with a neon implementation ([c53ec36](https://github.com/Bermos/Kitchen/commit/c53ec36a5f86e28ceeb7d1ebde117fc769b7d990))
* **operator:** an application can ask for the security posture its workloads run under ([#291](https://github.com/Bermos/Kitchen/issues/291)) ([694b569](https://github.com/Bermos/Kitchen/commit/694b569a5483ec60ad0c3cfd191560fcc65a1bba)), closes [#276](https://github.com/Bermos/Kitchen/issues/276)
* **operator:** an operator sets the ceiling one build may take ([#290](https://github.com/Bermos/Kitchen/issues/290)) ([4c9bc95](https://github.com/Bermos/Kitchen/commit/4c9bc958701cb614896ef55dd53e89c517504ab1)), closes [#278](https://github.com/Bermos/Kitchen/issues/278)
* **operator:** answer where a release is live, and bound how many a project keeps ([#125](https://github.com/Bermos/Kitchen/issues/125)) ([507d38a](https://github.com/Bermos/Kitchen/commit/507d38a34adb6bf0b0bd2ef8ad8de6e7635ce2f0)), closes [#68](https://github.com/Bermos/Kitchen/issues/68)
* **operator:** app sign-on with a ResourceClaim of type oidcClient ([#161](https://github.com/Bermos/Kitchen/issues/161)) ([facf601](https://github.com/Bermos/Kitchen/commit/facf6013fa0d9c73d826588e17234b2e1dfc3468))
* **operator:** ask the builder for provenance and a bill of materials ([acd15d3](https://github.com/Bermos/Kitchen/commit/acd15d39d3e528257f706f6efca21c5b8178f89a)), closes [#128](https://github.com/Bermos/Kitchen/issues/128)
* **operator:** bind resource claims and branch databases per preview ([bb195e0](https://github.com/Bermos/Kitchen/commit/bb195e0f14e8c07a05a63925aec4b9d892bd6b01))
* **operator:** build a commit the way its own kitchen.json asks ([0b07532](https://github.com/Bermos/Kitchen/commit/0b07532e4b672ea4e0026f052b82dd52912ec23e))
* **operator:** build the production branch when a project is created ([c1e811a](https://github.com/Bermos/Kitchen/commit/c1e811a2158935eab766a32138bdcf164acdc8e3))
* **operator:** build with Cloud Native Buildpacks ([462b02c](https://github.com/Bermos/Kitchen/commit/462b02c91f8d10fe780740627e9883406d2a56d0)), closes [#69](https://github.com/Bermos/Kitchen/issues/69)
* **operator:** carry criticality and disruption tolerance on projects and environments ([8ae1010](https://github.com/Bermos/Kitchen/commit/8ae1010696f6ed743bf510f807b377428f7f17dd))
* **operator:** collect resource usage and traces into the store ([e13251e](https://github.com/Bermos/Kitchen/commit/e13251e018a9cc66bc45c106006916bf5560cf10))
* **operator:** cron jobs and background workers per project ([#189](https://github.com/Bermos/Kitchen/issues/189)) ([b4fc869](https://github.com/Bermos/Kitchen/commit/b4fc869d90fecf497aee35c7e1cc74686347d561)), closes [#78](https://github.com/Bermos/Kitchen/issues/78)
* **operator:** data classification and residency as first-class fields ([#137](https://github.com/Bermos/Kitchen/issues/137)) ([8d9b9f3](https://github.com/Bermos/Kitchen/commit/8d9b9f3f909c99fdaef4f759350455c2cfcab9a5))
* **operator:** detect the framework a repository is built with ([c6092ba](https://github.com/Bermos/Kitchen/commit/c6092ba57fddec926f7c8ee2afdab8015e9183f5)), closes [#69](https://github.com/Bermos/Kitchen/issues/69)
* **operator:** embedded OPA policy engine with reproducible stored decisions ([#132](https://github.com/Bermos/Kitchen/issues/132)) ([69363df](https://github.com/Bermos/Kitchen/commit/69363df3e11d98a22cf0f104d8c3d772d40e9dab))
* **operator:** enforce retention per class in the telemetry store ([b2a79d8](https://github.com/Bermos/Kitchen/commit/b2a79d85e7fbb1e51a3312b9ec5f1975c47e32e6))
* **operator:** environment ownership and eligibility requirements ([#131](https://github.com/Bermos/Kitchen/issues/131)) ([644c02c](https://github.com/Bermos/Kitchen/commit/644c02c98441699e476185d08595a15936c7e366))
* **operator:** establish how a commit was reviewed, and refuse one that was not ([a320cdb](https://github.com/Bermos/Kitchen/commit/a320cdbc81d4b1bb47eeacedb6999008630f2cde)), closes [#129](https://github.com/Bermos/Kitchen/issues/129)
* **operator:** exception and break-glass object with expiry and escalation ([#136](https://github.com/Bermos/Kitchen/issues/136)) ([d8d21f2](https://github.com/Bermos/Kitchen/commit/d8d21f29d0ae813d17020c115dbb5accda136bae))
* **operator:** fill a request's trace id from the edge ([#99](https://github.com/Bermos/Kitchen/issues/99)) ([8023ba5](https://github.com/Bermos/Kitchen/commit/8023ba5ad54cb39bd26f086f177d4517041e2c6c))
* **operator:** give the telemetry store OpenTelemetry's shape ([d24a85d](https://github.com/Bermos/Kitchen/commit/d24a85d3b91e72767daa46598097b46e7db1ebd0))
* **operator:** install KEDA and its HTTP add-on for the platform ([29d5b48](https://github.com/Bermos/Kitchen/commit/29d5b48aa73dc098d5ec09d4a5d7164753392b73))
* **operator:** let a project declare its workload a singleton ([7edbf29](https://github.com/Bermos/Kitchen/commit/7edbf2970be2d03aeef51ab0857fbf899cf0263b)), closes [#239](https://github.com/Bermos/Kitchen/issues/239)
* **operator:** let a project say its workload is not request-driven ([839987d](https://github.com/Bermos/Kitchen/commit/839987de1ce84c9c07ce8cefa2a4fc7bfcba90a4)), closes [#240](https://github.com/Bermos/Kitchen/issues/240)
* **operator:** let a worker say two of it must never run at once ([#258](https://github.com/Bermos/Kitchen/issues/258)) ([9e388a0](https://github.com/Bermos/Kitchen/commit/9e388a0e4e6835d83fa2e596fae800a9051d5984)), closes [#250](https://github.com/Bermos/Kitchen/issues/250)
* **operator:** let the platform upgrade its own helm release ([fbcf440](https://github.com/Bermos/Kitchen/commit/fbcf440c447b4a0ec8bd8d02d101f8d3bf07feca))
* **operator:** make a declared recovery objective the threshold it fires against ([1197be7](https://github.com/Bermos/Kitchen/commit/1197be7e97e3fbe22c5cbdda2d946373f7ac1104))
* **operator:** measure node clock drift and report it as a component ([10214ff](https://github.com/Bermos/Kitchen/commit/10214ff074669e0dd024a3491380f8f94e4f4537))
* **operator:** name the first operator, and grandfather the installs that upgrade into enforcement ([ea841c5](https://github.com/Bermos/Kitchen/commit/ea841c51dc2013f57873c254255d7667895485f3)), closes [#104](https://github.com/Bermos/Kitchen/issues/104)
* **operator:** one engine installs the platform's dependencies, one Addon each ([#285](https://github.com/Bermos/Kitchen/issues/285)) ([c563995](https://github.com/Bermos/Kitchen/commit/c563995b693fbfdc04440c669cbb62d3eb0c9863))
* **operator:** one retention model for every class the platform keeps ([d021500](https://github.com/Bermos/Kitchen/commit/d02150014b8815f775a2b7dc0e782b9b06bd1e43))
* **operator:** provision Postgres into the cluster with CloudNativePG ([17204bb](https://github.com/Bermos/Kitchen/commit/17204bb69a8cbef3d0e8b518cb737bf27e8cb62f))
* **operator:** publish the bundled registry and seed its connection ([525abe9](https://github.com/Bermos/Kitchen/commit/525abe97557566f33eef2905bc4c87923255ae33)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **operator:** re-evaluate every deployed release on a schedule ([0594ece](https://github.com/Bermos/Kitchen/commit/0594ecea344bd6d14ccde7a490bbd050f6e26720))
* **operator:** record what retention expiry removed, once a day ([dece991](https://github.com/Bermos/Kitchen/commit/dece99199f37b8ccb37f7bfa9dcb3724d418c5d9))
* **operator:** record what the platform did, and sign what it built ([d8f874e](https://github.com/Bermos/Kitchen/commit/d8f874eebbfa424f2f2a7289ca07a3abab0ff561))
* **operator:** report deploy status back on the commit ([0f9983c](https://github.com/Bermos/Kitchen/commit/0f9983cf10e1e337d9dfdebbd5b31b68c23083fc))
* **operator:** report what a self-update is actually doing ([20a4a8c](https://github.com/Bermos/Kitchen/commit/20a4a8c3c8838f6620336a7da6687cdc7798996f))
* **operator:** resource claim provider contract with data-class attestation ([#138](https://github.com/Bermos/Kitchen/issues/138)) ([4db593d](https://github.com/Bermos/Kitchen/commit/4db593d566aec8cd713c635152e1baef3b5b395b))
* **operator:** reuse build layers through a cache in the connected registry ([5cf01f6](https://github.com/Bermos/Kitchen/commit/5cf01f60e9ac45a42ae8f39a0a7f436dfd139b6e)), closes [#70](https://github.com/Bermos/Kitchen/issues/70)
* **operator:** run quality gates over every artifact and sign what they find ([f7f3906](https://github.com/Bermos/Kitchen/commit/f7f390647e8dff15605b2cb35177cd04502ec094)), closes [#130](https://github.com/Bermos/Kitchen/issues/130)
* **operator:** say which container failed a build, and what it printed ([9e552b5](https://github.com/Bermos/Kitchen/commit/9e552b5e261623a85ec7ed061241347deb4161f0))
* **operator:** staged promotion pipeline with policy-gated stages ([#133](https://github.com/Bermos/Kitchen/issues/133)) ([2a7babb](https://github.com/Bermos/Kitchen/commit/2a7babb5812194e6eba58f362067b548ba50f7d3))
* **operator:** start the application container with a command and arguments ([1243478](https://github.com/Bermos/Kitchen/commit/1243478b35d87428565e2ceca02a35a51dcb9270)), closes [#237](https://github.com/Bermos/Kitchen/issues/237)
* **operator:** tear down everything a deleted project owns ([12673e8](https://github.com/Bermos/Kitchen/commit/12673e883cae2056902b52b4ba68205172f80929))
* **operator:** validate connection credentials against their providers ([d1abb82](https://github.com/Bermos/Kitchen/commit/d1abb82afc6f0cdb2ef37d19e2a577b958f83628))
* **operator:** verify, certify and route custom domains ([c816be5](https://github.com/Bermos/Kitchen/commit/c816be5053a0c4ed2de5e7983df6d31cfbf2e473))
* **operator:** work that runs once per deploy, before the release takes traffic ([#297](https://github.com/Bermos/Kitchen/issues/297)) ([2eac151](https://github.com/Bermos/Kitchen/commit/2eac151e04ec72e6e12b269d63d87e55a12b7bb5))
* **platform:** a project can ship several workloads that deploy and roll back as one ([#295](https://github.com/Bermos/Kitchen/issues/295)) ([dbd45c5](https://github.com/Bermos/Kitchen/commit/dbd45c5b2a9f62ae456cb71676b046804c8572a4)), closes [#271](https://github.com/Bermos/Kitchen/issues/271)
* **policy:** consult ingested OpenVEX statements when judging findings ([a1b0ceb](https://github.com/Bermos/Kitchen/commit/a1b0ceba7dad80e7c25401eb3d12c8a49ecf3af9)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **policy:** materialize the criticality the input has been reserving ([961e6e3](https://github.com/Bermos/Kitchen/commit/961e6e3fbf233b81a51e0d5868d6506d132ea751))
* **signals:** compare published names against the platform's public address ([#228](https://github.com/Bermos/Kitchen/issues/228)) ([cb7d02f](https://github.com/Bermos/Kitchen/commit/cb7d02f3218f39d914c3d7e7e2944c415b519798))
* **store:** read the signed records back, filtered and whole ([71ee584](https://github.com/Bermos/Kitchen/commit/71ee584f0cac9838f1133f8ed4a0d00f8fe444c7))
* **ui:** a project's own secrets, beside its variables ([cfc2144](https://github.com/Bermos/Kitchen/commit/cfc2144c06ae773f44d13fcecdb861e167df5302)), closes [#235](https://github.com/Bermos/Kitchen/issues/235)
* **ui:** a project's people and keys, its variables, and the platform's operators ([258e734](https://github.com/Bermos/Kitchen/commit/258e734be59a21000c466a7d9e0d174dfd765f5b))
* **ui:** an auditor presses a button ([5bba46a](https://github.com/Bermos/Kitchen/commit/5bba46a888436a5a177ef2d842335c4b3ee9d179))
* **ui:** ask for the Postgres a project actually needs ([5698915](https://github.com/Bermos/Kitchen/commit/56989153c1d983e886403fe26e5b76ccdc14a36c))
* **ui:** attach custom domains from the environment screen ([f9517dc](https://github.com/Bermos/Kitchen/commit/f9517dc29f0277ec17773cf65f6ad0e2a5916fdd))
* **ui:** carry the criticality map, the reverse query and the boundary on the screen ([9e6e36e](https://github.com/Bermos/Kitchen/commit/9e6e36e50a339bff7ea86adec5337db8ea7baa05))
* **ui:** check for platform updates without waiting out the cache ([af03337](https://github.com/Bermos/Kitchen/commit/af03337962db8205d818485fcdc872736d40fffc))
* **ui:** drive every platform write from the dashboard ([6be1789](https://github.com/Bermos/Kitchen/commit/6be1789c30b643784ba417e111e62da78e6a55c5))
* **ui:** file an exploitability assertion from the build screen ([3580fd9](https://github.com/Bermos/Kitchen/commit/3580fd961ad5677aa14f86a1417c3f0b15c3cdec))
* **ui:** follow a platform upgrade while it happens ([ee0461c](https://github.com/Bermos/Kitchen/commit/ee0461c1a37e4816adec030a8a56874720d5ad63))
* **ui:** give an account a screen to manage itself ([509e120](https://github.com/Bermos/Kitchen/commit/509e120efa0d98fd8dc3f952f65c8358c26b8543))
* **ui:** keep a question, and find it again ([0f74d5a](https://github.com/Bermos/Kitchen/commit/0f74d5a9bc3be334044ada4b5c0e632a19df9c00))
* **ui:** log analytics in the observability view ([3dca7c8](https://github.com/Bermos/Kitchen/commit/3dca7c856f47f577835de5952b2562a1fd9130f5))
* **ui:** make a broken connection legible on the connections page ([13dff26](https://github.com/Bermos/Kitchen/commit/13dff26526d1494822b0df048a64446a59d6a3ed))
* **ui:** make a failed build say why, and give the tables room ([cd2707d](https://github.com/Bermos/Kitchen/commit/cd2707daff7fc9e589b7dbfe2a23b6f89a03ac27))
* **ui:** make rollback pick, review the diff, then verify ([1a5a7ae](https://github.com/Bermos/Kitchen/commit/1a5a7ae35168b18f179e51fd4be3a08d5139805b)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* **ui:** make the dashboard follow the role, and default the mode from it ([0e33de1](https://github.com/Bermos/Kitchen/commit/0e33de10405afb62eb78ad9cb24c5d628bbea6cf))
* **ui:** make the dashboard usable on small screens ([4758135](https://github.com/Bermos/Kitchen/commit/47581351273cbf6054f97f57052dff04529e38c1))
* **ui:** manage resource claims from the project screen ([4af3527](https://github.com/Bermos/Kitchen/commit/4af3527ec4bcf61c4e23f15d24d4a83a0b0f81fe))
* **ui:** move the settings screen under the Platform section ([#191](https://github.com/Bermos/Kitchen/issues/191)) ([872b829](https://github.com/Bermos/Kitchen/commit/872b829b8c05a1895a8290de1275c12f0d4fdf86))
* **ui:** offer the platform's own upgrade from the settings page ([5920f3d](https://github.com/Bermos/Kitchen/commit/5920f3dc717e68abd8751a686a6a5d667845fc98))
* **ui:** preselect a connection when there is only one to pick ([adab9fa](https://github.com/Bermos/Kitchen/commit/adab9faf1fd72c58fcd646229424e6232a1dcf82)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **ui:** renew the dashboard session instead of bouncing through the login ([4dbaeba](https://github.com/Bermos/Kitchen/commit/4dbaeba4590f9ea6dc803908599e3ae46532661b)), closes [#25](https://github.com/Bermos/Kitchen/issues/25)
* **ui:** say what a connection's token needs, and test it ([610abba](https://github.com/Bermos/Kitchen/commit/610abba25875d8603d8703e5d057c7aca020d13d))
* **ui:** say which settings the repository has taken over ([9e31d56](https://github.com/Bermos/Kitchen/commit/9e31d56a38a5c90f0485ed65a04e65c3faa6836b))
* **ui:** say why the last build failed, on the overview ([b97c1a5](https://github.com/Bermos/Kitchen/commit/b97c1a506d7a5704e5c85cc5ad7a5af3e93b6d49))
* **ui:** show an environment's history and the requests behind it ([e1ef0af](https://github.com/Bermos/Kitchen/commit/e1ef0af57a42413fa1d8e35044755365987ed523))
* **ui:** show every finding beside the assertion that covers it ([0979a9b](https://github.com/Bermos/Kitchen/commit/0979a9bf19687920702d81f3a4019b1b73812a6c)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **ui:** show the detected layout while creating a project ([ca9c37f](https://github.com/Bermos/Kitchen/commit/ca9c37fee87a717d22b0fbef196813bbc3ff4b96))
* **ui:** show the release the operator was built from ([c7644aa](https://github.com/Bermos/Kitchen/commit/c7644aa816c8f536da24b468235135eb383c814d))
* **ui:** show the workload, the objects behind it and the platform's status ([9863bc2](https://github.com/Bermos/Kitchen/commit/9863bc276e5198b646b352b1246616066d69689b))
* **ui:** show what each class is kept for and how far back it goes ([48a4613](https://github.com/Bermos/Kitchen/commit/48a4613ca99bd64178591517fe02a104d564d903))
* **ui:** the access recertification panel and a privileged-only audit filter ([70949de](https://github.com/Bermos/Kitchen/commit/70949de40f291abf90938a86f97a6274c0258795)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)


### Bug fixes

* **api:** a database this platform runs is not a third party ([01470d4](https://github.com/Bermos/Kitchen/commit/01470d46c0431fef52a354a527fdc7c48f2ab122))
* **api:** answer one row per finding rather than one per rescan ([c78d384](https://github.com/Bermos/Kitchen/commit/c78d384314a7ef2b03bdc6baa6d4e183458fb7c3))
* **api:** give a manual run a TTL so something collects it ([#329](https://github.com/Bermos/Kitchen/issues/329)) ([7adafec](https://github.com/Bermos/Kitchen/commit/7adafec9f10800f50d0585b1a59493efe7ecb128)), closes [#251](https://github.com/Bermos/Kitchen/issues/251)
* **api:** keep a VEX document's submitter, and attest it under its own context ([59d5f04](https://github.com/Bermos/Kitchen/commit/59d5f0428b77c90fbd927e49be8a32f4033b25cc))
* **api:** make a drift row say what it is actually reporting ([83489c3](https://github.com/Bermos/Kitchen/commit/83489c3b13f8fdefe993f14a81230b5e9520d839))
* **api:** make the repository picker and its preflight ask for a person ([#332](https://github.com/Bermos/Kitchen/issues/332)) ([e3e5665](https://github.com/Bermos/Kitchen/commit/e3e5665bfb41bee2a7e4de15a132c1b5635cc86b)), closes [#222](https://github.com/Bermos/Kitchen/issues/222)
* **api:** move three surfaces to the role the model gives them ([0fff41b](https://github.com/Bermos/Kitchen/commit/0fff41b499e92a3e8379df13610841bf5a527ed9))
* **api:** put the change log and the signed records in the list they belong to ([a10cdc5](https://github.com/Bermos/Kitchen/commit/a10cdc50a89cbf1c0d385718eb160274730bd79a))
* **api:** read every workload's pod in the live build-log fallback ([#330](https://github.com/Bermos/Kitchen/issues/330)) ([3fa2690](https://github.com/Bermos/Kitchen/commit/3fa269015440034788091447df4b21e894a7f3de)), closes [#304](https://github.com/Bermos/Kitchen/issues/304)
* **api:** refuse project creation to a CI key ([#215](https://github.com/Bermos/Kitchen/issues/215)) ([baa4259](https://github.com/Bermos/Kitchen/commit/baa42593ffc1ad045a6ce14ecb952e96a2dda685)), closes [#203](https://github.com/Bermos/Kitchen/issues/203)
* **api:** report the container that failed, not the first one that spoke ([61b1106](https://github.com/Bermos/Kitchen/commit/61b1106d4c301afee2f2421ea658727153357982))
* **api:** resolve a repository's default branch when detect is given no ref ([#219](https://github.com/Bermos/Kitchen/issues/219)) ([e77c4e3](https://github.com/Bermos/Kitchen/commit/e77c4e320813a93fa619aa7c36c0787ead9d9bbb))
* **api:** retry the snapshot write a reconcile can race, and pin the detection end to end ([94ac02a](https://github.com/Bermos/Kitchen/commit/94ac02a08b4699a212382e233f07cb6ecfed1bc4)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **api:** serialise an empty log facet as a list, not null ([d6f65c5](https://github.com/Bermos/Kitchen/commit/d6f65c59d92bd873add255a3907d2299baf4f444))
* **api:** stop reporting a repository it cannot read as a missing root directory ([#221](https://github.com/Bermos/Kitchen/issues/221)) ([e49f120](https://github.com/Bermos/Kitchen/commit/e49f12058d3f74e5e12dd07fcc08cd0ae8ded5d8)), closes [#205](https://github.com/Bermos/Kitchen/issues/205)
* **api:** stop the enforcement pass leaking across projects, and read a claim the way the gate does ([f171657](https://github.com/Bermos/Kitchen/commit/f17165710ac4db6ef07fff3bd41947d47af97272))
* **api:** stop the traffic query shadowing the column it filters on ([bafc5e3](https://github.com/Bermos/Kitchen/commit/bafc5e34c687d917f6335411022c76c3df466030)), closes [#57](https://github.com/Bermos/Kitchen/issues/57)
* **auth:** keep the API's audience to the platform's own OAuth clients ([#337](https://github.com/Bermos/Kitchen/issues/337)) ([02b6df5](https://github.com/Bermos/Kitchen/commit/02b6df5dc4b6ecd66ef70055eebf9d3bbaf6ac3b))
* **auth:** trust the dashboard's origin, and drop the session freshness window ([f430766](https://github.com/Bermos/Kitchen/commit/f430766083fbf16c9317c5084d0ce003ae17ac2c))
* **build:** one meaning for a project's root directory, and it is the build root ([#292](https://github.com/Bermos/Kitchen/issues/292)) ([19b2eb2](https://github.com/Bermos/Kitchen/commit/19b2eb23e722656282392cc51bd6414b4a1a6934)), closes [#274](https://github.com/Bermos/Kitchen/issues/274)
* **chart:** classify collected logs by namespace, not by missing labels ([a0e124e](https://github.com/Bermos/Kitchen/commit/a0e124eddf37e9848ca308d53d70347358dff34c))
* **chart:** give the collector a startup probe ([#196](https://github.com/Bermos/Kitchen/issues/196)) ([7e003bb](https://github.com/Bermos/Kitchen/commit/7e003bb449c6a169a462954188fd95dd0a9e03c2))
* **chart:** give zot a tag pattern it will actually start on ([e6961ea](https://github.com/Bermos/Kitchen/commit/e6961eacc798ca39b1358ed453104a992e5d3ffc)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **chart:** guard missing upgrade values ([f84c074](https://github.com/Bermos/Kitchen/commit/f84c074230455b598c1fc8273d3c31bbd0a24462))
* **chart:** hash the registry password the Secret publishes ([166a580](https://github.com/Bermos/Kitchen/commit/166a580da4f7cf0696e4c94173af8b56ca9a5153))
* **chart:** keep a restore's archive off the image's own binaries ([edbeac7](https://github.com/Bermos/Kitchen/commit/edbeac7f324ccd08a3148dbec17da757d8c05f9a))
* **chart:** label the collector's pods as part of kitchen ([fe1311f](https://github.com/Bermos/Kitchen/commit/fe1311f71bd435ed4834c6be05c20f6d01961dea))
* **chart:** let an installation name its operators, and stop an upgrade re-granting the platform ([392a719](https://github.com/Bermos/Kitchen/commit/392a719b1a56c75e4060097ba2bbd95cbaef2f43))
* **chart:** let the bundled registry accept the manifests builds push ([#210](https://github.com/Bermos/Kitchen/issues/210)) ([9b642f4](https://github.com/Bermos/Kitchen/commit/9b642f42f0f98981fcddaec126f45366658df4c8))
* **chart:** use safe values merge for documented upgrades ([93304d0](https://github.com/Bermos/Kitchen/commit/93304d0a36f1dd009f6def3ea382c63b30969fe7))
* **ci:** baseline release-please on v0.1.4, the newest tag that exists ([0d1a1a6](https://github.com/Bermos/Kitchen/commit/0d1a1a6977f5098f97afb5b88df67a711915942c))
* **ci:** name the updater for Chart.yaml so its comments survive a release ([067a40a](https://github.com/Bermos/Kitchen/commit/067a40abee17fe22b605b912932c6145a8adeb81))
* **ci:** publish the GitHub release only once the artifacts exist ([d8749da](https://github.com/Bermos/Kitchen/commit/d8749da61956048ee486ff925bb7d9f15bdae5c8))
* **claims:** name a provider-side resource after its project, not the claim alone ([#340](https://github.com/Bermos/Kitchen/issues/340)) ([70a7d69](https://github.com/Bermos/Kitchen/commit/70a7d693927cd856a80c5575de6d601985307b90))
* **cli:** ask before projects create replaces this directory's link ([#335](https://github.com/Bermos/Kitchen/issues/335)) ([9b5c484](https://github.com/Bermos/Kitchen/commit/9b5c484a96f313d3d29f624c71ebf1086dc8a478))
* **cli:** exit non-zero when a followed deploy settles Degraded ([#328](https://github.com/Bermos/Kitchen/issues/328)) ([1b872a0](https://github.com/Bermos/Kitchen/commit/1b872a0c8e7be9c99492c1a2af93afa14c69e25f)), closes [#302](https://github.com/Bermos/Kitchen/issues/302)
* **cli:** print the flag forms the CLI actually accepts ([5c01fc5](https://github.com/Bermos/Kitchen/commit/5c01fc5f5c1aeaf73ca3613cab2ee9eb1ffdb84e))
* **cli:** put one JSON document on stdout when "kitchen api" is refused ([#233](https://github.com/Bermos/Kitchen/issues/233)) ([63bbf6b](https://github.com/Bermos/Kitchen/commit/63bbf6bef59a7f29c3e81c74327b58a4f6e66551))
* **gitprovider:** let gitlab and gitea read a repository ([49615f5](https://github.com/Bermos/Kitchen/commit/49615f591245473f68b6ee66d272b6b4cb54b9e6))
* **operator:** a preview database that is coming up has not failed ([a8868a9](https://github.com/Bermos/Kitchen/commit/a8868a9214fbadd611f5ebb63767ffbedd0a0950))
* **operator:** ask again when a project's repository could not be read ([#249](https://github.com/Bermos/Kitchen/issues/249)) ([b0c447e](https://github.com/Bermos/Kitchen/commit/b0c447ea4a23be210349aca90f4bf6662ae63e33)), closes [#248](https://github.com/Bermos/Kitchen/issues/248)
* **operator:** ask the pods why a component is short, not only the workload ([fdc9e6c](https://github.com/Bermos/Kitchen/commit/fdc9e6cf5e9e8d92c5c826bd717e9278efbd407e)), closes [#55](https://github.com/Bermos/Kitchen/issues/55)
* **operator:** clone private repositories with the source connection's token ([8a64253](https://github.com/Bermos/Kitchen/commit/8a64253afd8d6fcb148acdf2963a2f89b1831bb2))
* **operator:** close the seams between the compliance issues ([#144](https://github.com/Bermos/Kitchen/issues/144)) ([543c6bc](https://github.com/Bermos/Kitchen/commit/543c6bc879b470137ef6ed741e62ba211c444d1c))
* **operator:** delete a stalled build's jobs when the build is failed ([#334](https://github.com/Bermos/Kitchen/issues/334)) ([3503c77](https://github.com/Bermos/Kitchen/commit/3503c77bbe0353ee49cebc3d16cc8f8279310c56)), closes [#234](https://github.com/Bermos/Kitchen/issues/234)
* **operator:** end a build whose job can never create a pod, and say why ([#213](https://github.com/Bermos/Kitchen/issues/213)) ([ce0ee74](https://github.com/Bermos/Kitchen/commit/ce0ee744dc7cfd90146d72ee58a5ab424834dbe6)), closes [#202](https://github.com/Bermos/Kitchen/issues/202)
* **operator:** give a pull request opened after its push the preview it is owed ([#216](https://github.com/Bermos/Kitchen/issues/216)) ([d77d309](https://github.com/Bermos/Kitchen/commit/d77d30969d6e40cb7481aac65d0d6d3f66ea3f0a)), closes [#201](https://github.com/Bermos/Kitchen/issues/201)
* **operator:** give the gate's probes a moment to lose the start-up race ([02035a5](https://github.com/Bermos/Kitchen/commit/02035a5d9d1aa2afa2d7e93641a7b36e313563ee))
* **operator:** keep sampling and traces on through an upgrade ([b8f7ff2](https://github.com/Bermos/Kitchen/commit/b8f7ff288b4ff9127179217810033b797b1cece8))
* **operator:** keep workers and cron pods out of the environment's Service ([#257](https://github.com/Bermos/Kitchen/issues/257)) ([eb12e88](https://github.com/Bermos/Kitchen/commit/eb12e88f9b0a7abb04ccb12b7aebdbec79323d00)), closes [#256](https://github.com/Bermos/Kitchen/issues/256)
* **operator:** label application namespaces with a Pod Security level ([#212](https://github.com/Bermos/Kitchen/issues/212)) ([c93b1bb](https://github.com/Bermos/Kitchen/commit/c93b1bb57224aea3679f36656fa11dba880ce6aa)), closes [#199](https://github.com/Bermos/Kitchen/issues/199)
* **operator:** let a project turn previews off ([#218](https://github.com/Bermos/Kitchen/issues/218)) ([b1ab3d3](https://github.com/Bermos/Kitchen/commit/b1ab3d3a0e0b3bdcd421a70390fd6eea7fe55de6))
* **operator:** let the operator create the database it was pointed at ([9dc4981](https://github.com/Bermos/Kitchen/commit/9dc49817a60acdae56f86ea347f0eaa05c279847))
* **operator:** name the pod a sample is about, not the one that sent it ([8ee5b61](https://github.com/Bermos/Kitchen/commit/8ee5b61e2a65329a3eca7d0fe3f2017ef44fee6f))
* **operator:** name the sysctl when a build is refused a user namespace ([#327](https://github.com/Bermos/Kitchen/issues/327)) ([f6a34bc](https://github.com/Bermos/Kitchen/commit/f6a34bc0b1e6de5b5cbe8c4b9ae39bdc4e5853e9))
* **operator:** probe application containers before serving traffic from them ([b84f69b](https://github.com/Bermos/Kitchen/commit/b84f69bab7bfcb4feb64753e29dbfb9e78c8206a)), closes [#236](https://github.com/Bermos/Kitchen/issues/236)
* **operator:** pull application images with the registry credential ([#117](https://github.com/Bermos/Kitchen/issues/117)) ([c90a863](https://github.com/Bermos/Kitchen/commit/c90a863a0172211a9f019d5dd293e622fba84f4f))
* **operator:** read who installed a dependency from the job, not a lost record ([#259](https://github.com/Bermos/Kitchen/issues/259)) ([c0f090d](https://github.com/Bermos/Kitchen/commit/c0f090d2a4f87acd5b56daa956f3049e0c376794)), closes [#244](https://github.com/Bermos/Kitchen/issues/244)
* **operator:** reconcile a project when its builds and environments change ([#214](https://github.com/Bermos/Kitchen/issues/214)) ([4bd1935](https://github.com/Bermos/Kitchen/commit/4bd1935830945f09c6811debf39723d14b30af2e)), closes [#204](https://github.com/Bermos/Kitchen/issues/204)
* **operator:** refuse an auto-rollback for a release the grant never let out ([c6f4cb2](https://github.com/Bermos/Kitchen/commit/c6f4cb26adf24abff0c8751075cc13062e7920de))
* **operator:** roll the workloads that read a rotated secret, and say why ([#288](https://github.com/Bermos/Kitchen/issues/288)) ([cc0a989](https://github.com/Bermos/Kitchen/commit/cc0a98914a660e3558cc0c2709e18a63e398c369)), closes [#277](https://github.com/Bermos/Kitchen/issues/277)
* **operator:** stop a stuck pair and a finished job stalling the rescan sweep ([3c0b633](https://github.com/Bermos/Kitchen/commit/3c0b63385db6953403267ea7d90f3af225ffc69f))
* **operator:** stop Dockerfile builds dying over an image they pushed ([#211](https://github.com/Bermos/Kitchen/issues/211)) ([95b8f4d](https://github.com/Bermos/Kitchen/commit/95b8f4d14789fa4cf832edde9423704a3096aee6)), closes [#200](https://github.com/Bermos/Kitchen/issues/200)
* **operator:** stop reporting the platform's own URL as unrouted traffic ([1a5d269](https://github.com/Bermos/Kitchen/commit/1a5d269234058bfe3b88fb9075a29f5e457550cf))
* **operator:** two long claim names must not land on one database ([12da526](https://github.com/Bermos/Kitchen/commit/12da526808253158893ed6bd55645fd62a6c646f))
* **policy:** judge an artifact on its newest vulnerability scan alone ([6fde6b7](https://github.com/Bermos/Kitchen/commit/6fde6b7f1235abf2485e445842eb0a710595e11a))
* **policy:** match vexTrustedAuthors case-insensitively, as the platform's list does ([c13419f](https://github.com/Bermos/Kitchen/commit/c13419fcb023b3568dcd13178b17ca9dd4313a17))
* **receiver:** answer the ping, and follow each provider's own vocabulary ([84c8228](https://github.com/Bermos/Kitchen/commit/84c8228e3605cf884f7791cff0f9a68574de5223))
* **signals:** survey Jobs, so a refused Job is not invisible ([#336](https://github.com/Bermos/Kitchen/issues/336)) ([7ad2ca7](https://github.com/Bermos/Kitchen/commit/7ad2ca708b774a800d5c2caf3e6b20c8aa6ebbad))
* **ui:** a valkey or redis connection can be created from the dashboard ([#286](https://github.com/Bermos/Kitchen/issues/286)) ([59c445b](https://github.com/Bermos/Kitchen/commit/59c445b7dee92c32aa237e60a10f45f5f8c9af75))
* **ui:** let a viewer read a project's variables, and regenerate the CRDs ([0dbf692](https://github.com/Bermos/Kitchen/commit/0dbf69214c3cc6811ddd1b30776f16878ff1d8d8))
* **ui:** let the settings page use the width it has ([c473189](https://github.com/Bermos/Kitchen/commit/c47318913279d226d6597ec49e14c7f66fb8af8d))
* **ui:** one design guide, and the screens that were not following it ([#230](https://github.com/Bermos/Kitchen/issues/230)) ([a2a310c](https://github.com/Bermos/Kitchen/commit/a2a310ceeca95d1c5c53b4b62cc896865aa67bda))
* **ui:** say node CPU and memory in units a person reads ([#194](https://github.com/Bermos/Kitchen/issues/194)) ([3870065](https://github.com/Bermos/Kitchen/commit/38700657ef8d7881e8641b28de37eec85a3810d5))
* **ui:** say what a gitlab or gitea token actually needs ([fcf9202](https://github.com/Bermos/Kitchen/commit/fcf9202a78ae7cd8ab223bc5c7e24f29c4e1dd76))


### Refactoring

* **api:** give the shapes a project's settings arrive in one home ([f7e76b4](https://github.com/Bermos/Kitchen/commit/f7e76b43a4c200cbcc826ecae61f5ff08fee8c10))
* **api:** lift the build and runtime half of a project patch out of the handler ([827448a](https://github.com/Bermos/Kitchen/commit/827448ad044046edbfd70a32f611dc1f5762db59))
* **claims:** register claim types instead of branching on them ([#279](https://github.com/Bermos/Kitchen/issues/279)) ([52171b5](https://github.com/Bermos/Kitchen/commit/52171b514ed845e796db7a9d7a13b08c3ca87d44))
* **gitprovider:** resolve the api url in one place ([7598f34](https://github.com/Bermos/Kitchen/commit/7598f34924646e33524fa7ae5b3c0affb6e755f4))
* **gitprovider:** split the deployment record out of StatusReporter ([36cc8e6](https://github.com/Bermos/Kitchen/commit/36cc8e60a8a412923235bb8db5ea74bf69450f4e))
* **operator:** drop the RBAC the kubelet sampling needed ([1cc1998](https://github.com/Bermos/Kitchen/commit/1cc1998774156347cbabb26bad1db6e04c7318d4))
* **operator:** drop the scan report fields nothing reads ([923beb0](https://github.com/Bermos/Kitchen/commit/923beb0652962fa2f5b370e69f889f293dd6e110))
* **operator:** hand telemetry ingest to the collector ([081144e](https://github.com/Bermos/Kitchen/commit/081144e964b2ad65076b8c8af04370985bda051f))
* **operator:** let one package name each metric ([48b36c4](https://github.com/Bermos/Kitchen/commit/48b36c4d5c4f6ff04bc8e7cf4a3ae60e05c6527f))
* **operator:** lift the promotion bar check into one shared evaluator ([218e017](https://github.com/Bermos/Kitchen/commit/218e017f5ecfbc9ca3109badcd461ec014e14334))
* **operator:** narrow the lease informer to the node-lease namespace ([84f8945](https://github.com/Bermos/Kitchen/commit/84f8945dd879a4367a5abf73f430824602781f70))
* **operator:** put the retention sweep's actor with the other actors ([06c079b](https://github.com/Bermos/Kitchen/commit/06c079b531f9ec4bd44e193aa5ce268034e5ea31))
* **operator:** read the retention model where the old knob was read ([b4bccd5](https://github.com/Bermos/Kitchen/commit/b4bccd5c0007ff53b5143a1af261cab8a95f161f))
* **ui:** stop the pack's time window shadowing the browser's ([c348595](https://github.com/Bermos/Kitchen/commit/c348595c8daf030ded914a1b76584ca7a53c32be))


### Documentation

* **api:** describe the arrangement that now exists ([5dcdcd9](https://github.com/Bermos/Kitchen/commit/5dcdcd91a3941d69c045fb4b17bbe1953fbc2575))
* **api:** the audit pack, field by field and mapped to the requirement each satisfies ([7fc7204](https://github.com/Bermos/Kitchen/commit/7fc72043b6228b3fce5382e846afcb3343aa5af7))
* **auth:** bring the surface table in line with what shipped ([ceab0db](https://github.com/Bermos/Kitchen/commit/ceab0db71ddb125b7fdadee3501d412c8deec294))
* **auth:** say what account management is, and what it is not ([0089452](https://github.com/Bermos/Kitchen/commit/008945213750ac627f295014f2fa119f8d932790))
* **backup:** say what is not automated, and where the design lives ([fe427e3](https://github.com/Bermos/Kitchen/commit/fe427e37a1e22d4e94c4541885ded447d9234ffe))
* **cli:** document creating a project from the command line ([8b0c71b](https://github.com/Bermos/Kitchen/commit/8b0c71ba709760bb5bb185f76d63389af24a4663))
* **cli:** say how to install the CLI, and that no binary is published ([e505962](https://github.com/Bermos/Kitchen/commit/e5059620b0be97b19c16013053467edb3b302cc1))
* **cli:** say what kitchen drift does ([8bc8d9c](https://github.com/Bermos/Kitchen/commit/8bc8d9ce91beb1ec89f459c7094aad6d35800b37))
* **cli:** say what kitchen vex does and who may run it ([24963c3](https://github.com/Bermos/Kitchen/commit/24963c352c7ba7f3b60349f84b820eeb99b12f05)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **compliance:** access, privilege, and the cluster-admin residual risk ([5e5f3dd](https://github.com/Bermos/Kitchen/commit/5e5f3dd2516e96c6080de296140961241df03c0e)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **compliance:** point the retention comments at the section that exists ([300180e](https://github.com/Bermos/Kitchen/commit/300180ec8f85da305b39ff031d34071dfbe8eaa6))
* **compliance:** the requirement mapping, phase six of [#144](https://github.com/Bermos/Kitchen/issues/144) ([#185](https://github.com/Bermos/Kitchen/issues/185)) ([3e75a95](https://github.com/Bermos/Kitchen/commit/3e75a95508e9f27a4fd03b94bdf6d547a366ea91))
* **compliance:** write down retention, immutability and the clock ([119344b](https://github.com/Bermos/Kitchen/commit/119344bf0f7ee98c62474cd95402e678917a6cac))
* **compliance:** write down the audit pack, and close phase 5 ([e63bbb5](https://github.com/Bermos/Kitchen/commit/e63bbb57af25231a76b23a5b6c79d87ebcec5836))
* **compliance:** write down the continuous re-evaluation pass ([ff3e65f](https://github.com/Bermos/Kitchen/commit/ff3e65f626f2023bf16e05ff3753e464d3e43d18))
* **compliance:** write down what a vulnerability finding means here ([28583b7](https://github.com/Bermos/Kitchen/commit/28583b7ec802df0908b48f4bb141031dea24cb86)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **compliance:** write down what Kitchen may and may not say about criticality ([f7c4cfc](https://github.com/Bermos/Kitchen/commit/f7c4cfc8a5fdf3ff13d0430fc7103b316fb4e69d))
* correct three things a review found saying the wrong thing ([950e26d](https://github.com/Bermos/Kitchen/commit/950e26d5f7b9e5b7e93a824330dab695b9581e9e))
* count the connection reconciler among the ones that exist ([99c6e93](https://github.com/Bermos/Kitchen/commit/99c6e935b6b3192631ba6a217325861b4eb2d702))
* **crds:** show the retention block and the clock-sync measurement ([563b89c](https://github.com/Bermos/Kitchen/commit/563b89ccdfcda29434a55ceafc780c4ee838ee0e))
* **git:** record gitlab and gitea as landed sources ([cbb3cea](https://github.com/Bermos/Kitchen/commit/cbb3cea428092541eaeb2da09593d7873059405d))
* **git:** say that gitlab and gitea now report back ([a790256](https://github.com/Bermos/Kitchen/commit/a79025692f3628671e9723e09063c9c2d90956aa))
* list kitchen.json once, in the section for the people who write it ([011c730](https://github.com/Bermos/Kitchen/commit/011c73027d237cc24f64c285e2c75cec8cad181c))
* **observability:** say how retention became a model, and how the clock is checked ([3d350c6](https://github.com/Bermos/Kitchen/commit/3d350c6f6062e099a846483728f60ea25f4b0a7b))
* one collector, and what stays behind it ([c8ee09a](https://github.com/Bermos/Kitchen/commit/c8ee09ac68a7d486ccdc86805749f54b1916a970))
* **operator:** say what ErrNotReady and Region mean on the provider contract ([4739e4e](https://github.com/Bermos/Kitchen/commit/4739e4edb2c745e724d6387439a6acbb1ce8cf31))
* **operator:** say why stream is a column and not a probe ([5c368c8](https://github.com/Bermos/Kitchen/commit/5c368c82c26307743d84b9f5b4bf493c83479ce3))
* **operator:** say why the scan is attached before it is judged ([bebecca](https://github.com/Bermos/Kitchen/commit/bebecca958c58c753c81d6761413d15a737356e1))
* **operator:** state that idling is the web process's alone ([#338](https://github.com/Bermos/Kitchen/issues/338)) ([06327ae](https://github.com/Bermos/Kitchen/commit/06327aec45feb9fd2a5df655495b5737045a1df3))
* point the happy path away from kubectl ([b47ffe3](https://github.com/Bermos/Kitchen/commit/b47ffe371b62b4b860b3b3a041aa66da7f795e76))
* **policy:** name where ingested VEX statements will attach ([b52e67f](https://github.com/Bermos/Kitchen/commit/b52e67fe42233a0b2019dd62af883f93c3f9db77))
* **policy:** say what an operator upgrade does to a pinned built-in bundle ([24b1344](https://github.com/Bermos/Kitchen/commit/24b1344393b21748afff679d19d88faf9d9a5ecd)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* publish the machine-readable surface as something a machine can find ([a26e02a](https://github.com/Bermos/Kitchen/commit/a26e02a0ccb402ceb3594b35c216e9c9e83c4e93))
* **registries:** a page for GHCR, Harbor and the bundled registry ([#333](https://github.com/Bermos/Kitchen/issues/333)) ([e43b243](https://github.com/Bermos/Kitchen/commit/e43b243ef08d0c2b22c6d1e37b5034ddf752708e)), closes [#120](https://github.com/Bermos/Kitchen/issues/120)
* say that the role model is enforced, and correct what it says about keys ([c4499d8](https://github.com/Bermos/Kitchen/commit/c4499d8cd78cfa377aa290317df9cdd55dcb3374))
* **scope:** park a platform-wide point-in-time restore and docs that ship with the code ([6516964](https://github.com/Bermos/Kitchen/commit/6516964c376a1ea83ad5199194e12431627dd245))
* split the README's index by which audience each page is for ([9d85c5b](https://github.com/Bermos/Kitchen/commit/9d85c5ba197cefd13ecd39f78126a69fba201084))
* stop calling the reconcilers stubs ([53dda81](https://github.com/Bermos/Kitchen/commit/53dda8102a94b4c75dbac5725d7eb3f48100c5cc))
* the rollback diff, on the API and the CLI pages ([04744b3](https://github.com/Bermos/Kitchen/commit/04744b386d26ba019662101027e5bfa70b4cfcdd)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* **ui:** add the UX review mockups the dashboard issues reference ([327e6fe](https://github.com/Bermos/Kitchen/commit/327e6fe5c25bcf49869958d55cc24b98377c1280))
* walk the diff once before a pull request opens ([5cacded](https://github.com/Bermos/Kitchen/commit/5cacdedb876c9506a85940d370a92407c07d3c69))
* warn where an operator looks that an upgrade moves the built-in bundle's digest ([cb2911e](https://github.com/Bermos/Kitchen/commit/cb2911e8c5ba7ed52d4f72f166ef688b12a11823))
* write down how a build's framework is detected ([47894f8](https://github.com/Bermos/Kitchen/commit/47894f8200a5de9232aae5d750b599d09d795199))
* write down kitchen.json, and what a repository may not decide ([241d46a](https://github.com/Bermos/Kitchen/commit/241d46ab3b8c6dd50056160361b0b129d7d5e036))
* write down the bundled registry and why it faces outward ([b783ad8](https://github.com/Bermos/Kitchen/commit/b783ad8d26cd9e744510aa26b3d2caab1894d934)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* write down the commit conventions and the release path ([85813a3](https://github.com/Bermos/Kitchen/commit/85813a3a6d945b5f192d52d3a96af7efb588d0de))
* write down the developer/operator split, and give the personas a home ([#112](https://github.com/Bermos/Kitchen/issues/112)) ([65aa6af](https://github.com/Bermos/Kitchen/commit/65aa6af116af2b37a1f2cb57fad8447633d40967))
* write down the self-hosted database and what it can be asked for ([ed7eee0](https://github.com/Bermos/Kitchen/commit/ed7eee05a00a87276101dd5930f78169e1aaeed4))
* write down the telemetry the store actually holds now ([1277e63](https://github.com/Bermos/Kitchen/commit/1277e6317a432d17d84ec7f31a5192deccdc588d))
* write the guide for the person deploying an application ([b5a2bd3](https://github.com/Bermos/Kitchen/commit/b5a2bd33dc54a8f15350cb4e1a99a685ba64467e))


### Build and dependencies

* **auth:** cross-build the arm64 image instead of emulating it ([b81c17a](https://github.com/Bermos/Kitchen/commit/b81c17a0c74fd345091bd371de516e0fa535eb69))
* run the linter under the toolchain go.mod names ([#227](https://github.com/Bermos/Kitchen/issues/227)) ([4a392d8](https://github.com/Bermos/Kitchen/commit/4a392d869533bc9fce7887c433d4a3139bb04901)), closes [#225](https://github.com/Bermos/Kitchen/issues/225)
* **ui:** generate the dashboard's copy of the role table from the API's ([c3d328f](https://github.com/Bermos/Kitchen/commit/c3d328face16db054646a1b1f17e3d06c47157d4)), closes [#108](https://github.com/Bermos/Kitchen/issues/108)

## [0.23.1](https://github.com/Bermos/Kitchen/compare/v0.23.0...v0.23.1) (2026-09-03)


### Bug fixes

* **api:** give a manual run a TTL so something collects it ([#329](https://github.com/Bermos/Kitchen/issues/329)) ([7adafec](https://github.com/Bermos/Kitchen/commit/7adafec9f10800f50d0585b1a59493efe7ecb128)), closes [#251](https://github.com/Bermos/Kitchen/issues/251)
* **api:** make the repository picker and its preflight ask for a person ([#332](https://github.com/Bermos/Kitchen/issues/332)) ([e3e5665](https://github.com/Bermos/Kitchen/commit/e3e5665bfb41bee2a7e4de15a132c1b5635cc86b)), closes [#222](https://github.com/Bermos/Kitchen/issues/222)
* **api:** read every workload's pod in the live build-log fallback ([#330](https://github.com/Bermos/Kitchen/issues/330)) ([3fa2690](https://github.com/Bermos/Kitchen/commit/3fa269015440034788091447df4b21e894a7f3de)), closes [#304](https://github.com/Bermos/Kitchen/issues/304)
* **auth:** keep the API's audience to the platform's own OAuth clients ([#337](https://github.com/Bermos/Kitchen/issues/337)) ([02b6df5](https://github.com/Bermos/Kitchen/commit/02b6df5dc4b6ecd66ef70055eebf9d3bbaf6ac3b))
* **cli:** ask before projects create replaces this directory's link ([#335](https://github.com/Bermos/Kitchen/issues/335)) ([9b5c484](https://github.com/Bermos/Kitchen/commit/9b5c484a96f313d3d29f624c71ebf1086dc8a478))
* **cli:** exit non-zero when a followed deploy settles Degraded ([#328](https://github.com/Bermos/Kitchen/issues/328)) ([1b872a0](https://github.com/Bermos/Kitchen/commit/1b872a0c8e7be9c99492c1a2af93afa14c69e25f)), closes [#302](https://github.com/Bermos/Kitchen/issues/302)
* **operator:** delete a stalled build's jobs when the build is failed ([#334](https://github.com/Bermos/Kitchen/issues/334)) ([3503c77](https://github.com/Bermos/Kitchen/commit/3503c77bbe0353ee49cebc3d16cc8f8279310c56)), closes [#234](https://github.com/Bermos/Kitchen/issues/234)
* **operator:** name the sysctl when a build is refused a user namespace ([#327](https://github.com/Bermos/Kitchen/issues/327)) ([f6a34bc](https://github.com/Bermos/Kitchen/commit/f6a34bc0b1e6de5b5cbe8c4b9ae39bdc4e5853e9))
* **signals:** survey Jobs, so a refused Job is not invisible ([#336](https://github.com/Bermos/Kitchen/issues/336)) ([7ad2ca7](https://github.com/Bermos/Kitchen/commit/7ad2ca708b774a800d5c2caf3e6b20c8aa6ebbad))


### Documentation

* **backup:** say what is not automated, and where the design lives ([fe427e3](https://github.com/Bermos/Kitchen/commit/fe427e37a1e22d4e94c4541885ded447d9234ffe))
* **registries:** a page for GHCR, Harbor and the bundled registry ([#333](https://github.com/Bermos/Kitchen/issues/333)) ([e43b243](https://github.com/Bermos/Kitchen/commit/e43b243ef08d0c2b22c6d1e37b5034ddf752708e)), closes [#120](https://github.com/Bermos/Kitchen/issues/120)
* **scope:** park a platform-wide point-in-time restore and docs that ship with the code ([6516964](https://github.com/Bermos/Kitchen/commit/6516964c376a1ea83ad5199194e12431627dd245))
* **ui:** add the UX review mockups the dashboard issues reference ([327e6fe](https://github.com/Bermos/Kitchen/commit/327e6fe5c25bcf49869958d55cc24b98377c1280))

## [0.23.0](https://github.com/Bermos/Kitchen/compare/v0.22.0...v0.23.0) (2026-09-03)


### ⚠ BREAKING CHANGES

* **platform:** `ProcessSpec.Previews` is now `*bool`, so that an absent value can mean "the default for this type" — off for a worker and a scheduled job, on for a service — and `false` can mean false. The wire shape is unchanged and stored objects read identically; Go code reading the field directly should call `PreviewsEnabled()` instead.

### Features

* **api:** the platform's own health checks are not a project's traffic ([062f860](https://github.com/Bermos/Kitchen/commit/062f86086ba67e974ee58e805f17284753d52d12))
* **build:** a project says which stage of its Dockerfile to ship ([#296](https://github.com/Bermos/Kitchen/issues/296)) ([d9255c5](https://github.com/Bermos/Kitchen/commit/d9255c5ef9292e6a8f86cca723bc348eba51a93d))
* **operator:** an application can ask for the security posture its workloads run under ([#291](https://github.com/Bermos/Kitchen/issues/291)) ([694b569](https://github.com/Bermos/Kitchen/commit/694b569a5483ec60ad0c3cfd191560fcc65a1bba)), closes [#276](https://github.com/Bermos/Kitchen/issues/276)
* **operator:** an operator sets the ceiling one build may take ([#290](https://github.com/Bermos/Kitchen/issues/290)) ([4c9bc95](https://github.com/Bermos/Kitchen/commit/4c9bc958701cb614896ef55dd53e89c517504ab1)), closes [#278](https://github.com/Bermos/Kitchen/issues/278)
* **operator:** work that runs once per deploy, before the release takes traffic ([#297](https://github.com/Bermos/Kitchen/issues/297)) ([2eac151](https://github.com/Bermos/Kitchen/commit/2eac151e04ec72e6e12b269d63d87e55a12b7bb5))
* **platform:** a project can ship several workloads that deploy and roll back as one ([#295](https://github.com/Bermos/Kitchen/issues/295)) ([dbd45c5](https://github.com/Bermos/Kitchen/commit/dbd45c5b2a9f62ae456cb71676b046804c8572a4)), closes [#271](https://github.com/Bermos/Kitchen/issues/271)


### Bug fixes

* **build:** one meaning for a project's root directory, and it is the build root ([#292](https://github.com/Bermos/Kitchen/issues/292)) ([19b2eb2](https://github.com/Bermos/Kitchen/commit/19b2eb23e722656282392cc51bd6414b4a1a6934)), closes [#274](https://github.com/Bermos/Kitchen/issues/274)
* **operator:** roll the workloads that read a rotated secret, and say why ([#288](https://github.com/Bermos/Kitchen/issues/288)) ([cc0a989](https://github.com/Bermos/Kitchen/commit/cc0a98914a660e3558cc0c2709e18a63e398c369)), closes [#277](https://github.com/Bermos/Kitchen/issues/277)

## [0.22.0](https://github.com/Bermos/Kitchen/compare/v0.21.0...v0.22.0) (2026-09-02)


### ⚠ BREAKING CHANGES

* **operator:** spec.scaleToZero.install, spec.databases.install and spec.databases.operatorNamespace are removed from the Kitchen object, along with status.scaleToZero and status.databases. The chart values scaleToZero.install.enabled and databases.install.enabled keep their names and their meaning — they grant the install account — and the operator seeds an Addon asking for the install, so an installation that had both set keeps installing. An installation that granted the account without setting the singleton field will now install; set spec.install false on the seeded Addon to keep it from doing so. The two roll-up conditions, ScaleToZeroReady and DatabasesReady, stay on the singleton.
* **claims:** a claim that never said what its previews get used to give them production's binding; its previews now get what the provider declares — a branch from Neon, a fresh database from CloudNativePG. previewMode: shared on the claim restores what it had. previewBranching: true still reads as the provider's own mode.

### Features

* **claims:** a workload can claim a volume and say which process mounts it ([#282](https://github.com/Bermos/Kitchen/issues/282)) ([ece6242](https://github.com/Bermos/Kitchen/commit/ece6242e7edc9af0b34bf4afbb0db04378098ce9)), closes [#267](https://github.com/Bermos/Kitchen/issues/267)
* **claims:** an application can ask the platform for a cache or a queue ([#284](https://github.com/Bermos/Kitchen/issues/284)) ([fc9677e](https://github.com/Bermos/Kitchen/commit/fc9677ee0d1d545b10f3f18a39fcbf6a8cb47b82)), closes [#265](https://github.com/Bermos/Kitchen/issues/265)
* **claims:** an application can claim a bucket to put files in ([#281](https://github.com/Bermos/Kitchen/issues/281)) ([89990be](https://github.com/Bermos/Kitchen/commit/89990be5ddc3afd04daad57131dc8885b10f1928)), closes [#266](https://github.com/Bermos/Kitchen/issues/266)
* **claims:** declare what a provider does about previews, idling and deploys ([#280](https://github.com/Bermos/Kitchen/issues/280)) ([3e9f404](https://github.com/Bermos/Kitchen/commit/3e9f404f154282e1cfdfc271d42b2891ad0fb81d))
* **claims:** durable background work has a home the platform can provide ([#283](https://github.com/Bermos/Kitchen/issues/283)) ([a18cbff](https://github.com/Bermos/Kitchen/commit/a18cbfffb2d1d57f27edb99b8685e2e330fe48ab)), closes [#268](https://github.com/Bermos/Kitchen/issues/268)
* **operator:** one engine installs the platform's dependencies, one Addon each ([#285](https://github.com/Bermos/Kitchen/issues/285)) ([c563995](https://github.com/Bermos/Kitchen/commit/c563995b693fbfdc04440c669cbb62d3eb0c9863))


### Bug fixes

* **ui:** a valkey or redis connection can be created from the dashboard ([#286](https://github.com/Bermos/Kitchen/issues/286)) ([59c445b](https://github.com/Bermos/Kitchen/commit/59c445b7dee92c32aa237e60a10f45f5f8c9af75))


### Refactoring

* **claims:** register claim types instead of branching on them ([#279](https://github.com/Bermos/Kitchen/issues/279)) ([52171b5](https://github.com/Bermos/Kitchen/commit/52171b514ed845e796db7a9d7a13b08c3ca87d44))

## [0.21.0](https://github.com/Bermos/Kitchen/compare/v0.20.0...v0.21.0) (2026-08-31)


### Features

* **api:** read a commit as a subject and a body, and let the dashboard open it ([#260](https://github.com/Bermos/Kitchen/issues/260)) ([3bbf4c8](https://github.com/Bermos/Kitchen/commit/3bbf4c8b625cfbf65eec9d12e9427be4e20998aa))
* **operator:** let a worker say two of it must never run at once ([#258](https://github.com/Bermos/Kitchen/issues/258)) ([9e388a0](https://github.com/Bermos/Kitchen/commit/9e388a0e4e6835d83fa2e596fae800a9051d5984)), closes [#250](https://github.com/Bermos/Kitchen/issues/250)


### Bug fixes

* **operator:** keep workers and cron pods out of the environment's Service ([#257](https://github.com/Bermos/Kitchen/issues/257)) ([eb12e88](https://github.com/Bermos/Kitchen/commit/eb12e88f9b0a7abb04ccb12b7aebdbec79323d00)), closes [#256](https://github.com/Bermos/Kitchen/issues/256)
* **operator:** read who installed a dependency from the job, not a lost record ([#259](https://github.com/Bermos/Kitchen/issues/259)) ([c0f090d](https://github.com/Bermos/Kitchen/commit/c0f090d2a4f87acd5b56daa956f3049e0c376794)), closes [#244](https://github.com/Bermos/Kitchen/issues/244)

## [0.20.0](https://github.com/Bermos/Kitchen/compare/v0.19.0...v0.20.0) (2026-08-30)


### Features

* **api:** report the kitchen.json a build read ([9471a05](https://github.com/Bermos/Kitchen/commit/9471a05ff0827d53c8c6304b84fe9827ecaa095f))
* **cli:** kitchen config, for the file before it is pushed ([8437807](https://github.com/Bermos/Kitchen/commit/843780700dbb4bf41e8d7c8700d2738d5667b11e))
* **operator:** build a commit the way its own kitchen.json asks ([0b07532](https://github.com/Bermos/Kitchen/commit/0b07532e4b672ea4e0026f052b82dd52912ec23e))
* **ui:** say which settings the repository has taken over ([9e31d56](https://github.com/Bermos/Kitchen/commit/9e31d56a38a5c90f0485ed65a04e65c3faa6836b))


### Bug fixes

* **cli:** print the flag forms the CLI actually accepts ([5c01fc5](https://github.com/Bermos/Kitchen/commit/5c01fc5f5c1aeaf73ca3613cab2ee9eb1ffdb84e))
* **operator:** ask again when a project's repository could not be read ([#249](https://github.com/Bermos/Kitchen/issues/249)) ([b0c447e](https://github.com/Bermos/Kitchen/commit/b0c447ea4a23be210349aca90f4bf6662ae63e33)), closes [#248](https://github.com/Bermos/Kitchen/issues/248)


### Refactoring

* **api:** give the shapes a project's settings arrive in one home ([f7e76b4](https://github.com/Bermos/Kitchen/commit/f7e76b43a4c200cbcc826ecae61f5ff08fee8c10))


### Documentation

* list kitchen.json once, in the section for the people who write it ([011c730](https://github.com/Bermos/Kitchen/commit/011c73027d237cc24f64c285e2c75cec8cad181c))
* publish the machine-readable surface as something a machine can find ([a26e02a](https://github.com/Bermos/Kitchen/commit/a26e02a0ccb402ceb3594b35c216e9c9e83c4e93))
* split the README's index by which audience each page is for ([9d85c5b](https://github.com/Bermos/Kitchen/commit/9d85c5ba197cefd13ecd39f78126a69fba201084))
* write down kitchen.json, and what a repository may not decide ([241d46a](https://github.com/Bermos/Kitchen/commit/241d46ab3b8c6dd50056160361b0b129d7d5e036))
* write the guide for the person deploying an application ([b5a2bd3](https://github.com/Bermos/Kitchen/commit/b5a2bd33dc54a8f15350cb4e1a99a685ba64467e))

## [0.19.0](https://github.com/Bermos/Kitchen/compare/v0.18.0...v0.19.0) (2026-08-30)


### Features

* **api:** let a project hold a credential the platform did not mint ([00d4d2c](https://github.com/Bermos/Kitchen/commit/00d4d2c2940b57ff20917eaccf1df8bb8ff228d3)), closes [#235](https://github.com/Bermos/Kitchen/issues/235)
* **cli:** kitchen secret, for the credentials the platform did not mint ([a5a44e6](https://github.com/Bermos/Kitchen/commit/a5a44e62141b976e2587efad06771b65af0b65f0)), closes [#235](https://github.com/Bermos/Kitchen/issues/235)
* **operator:** let a project declare its workload a singleton ([7edbf29](https://github.com/Bermos/Kitchen/commit/7edbf2970be2d03aeef51ab0857fbf899cf0263b)), closes [#239](https://github.com/Bermos/Kitchen/issues/239)
* **operator:** let a project say its workload is not request-driven ([839987d](https://github.com/Bermos/Kitchen/commit/839987de1ce84c9c07ce8cefa2a4fc7bfcba90a4)), closes [#240](https://github.com/Bermos/Kitchen/issues/240)
* **operator:** provision Postgres into the cluster with CloudNativePG ([17204bb](https://github.com/Bermos/Kitchen/commit/17204bb69a8cbef3d0e8b518cb737bf27e8cb62f))
* **operator:** start the application container with a command and arguments ([1243478](https://github.com/Bermos/Kitchen/commit/1243478b35d87428565e2ceca02a35a51dcb9270)), closes [#237](https://github.com/Bermos/Kitchen/issues/237)
* **ui:** a project's own secrets, beside its variables ([cfc2144](https://github.com/Bermos/Kitchen/commit/cfc2144c06ae773f44d13fcecdb861e167df5302)), closes [#235](https://github.com/Bermos/Kitchen/issues/235)
* **ui:** ask for the Postgres a project actually needs ([5698915](https://github.com/Bermos/Kitchen/commit/56989153c1d983e886403fe26e5b76ccdc14a36c))


### Bug fixes

* **api:** a database this platform runs is not a third party ([01470d4](https://github.com/Bermos/Kitchen/commit/01470d46c0431fef52a354a527fdc7c48f2ab122))
* **cli:** put one JSON document on stdout when "kitchen api" is refused ([#233](https://github.com/Bermos/Kitchen/issues/233)) ([63bbf6b](https://github.com/Bermos/Kitchen/commit/63bbf6bef59a7f29c3e81c74327b58a4f6e66551))
* **operator:** a preview database that is coming up has not failed ([a8868a9](https://github.com/Bermos/Kitchen/commit/a8868a9214fbadd611f5ebb63767ffbedd0a0950))
* **operator:** probe application containers before serving traffic from them ([b84f69b](https://github.com/Bermos/Kitchen/commit/b84f69bab7bfcb4feb64753e29dbfb9e78c8206a)), closes [#236](https://github.com/Bermos/Kitchen/issues/236)
* **operator:** two long claim names must not land on one database ([12da526](https://github.com/Bermos/Kitchen/commit/12da526808253158893ed6bd55645fd62a6c646f))


### Documentation

* **operator:** say what ErrNotReady and Region mean on the provider contract ([4739e4e](https://github.com/Bermos/Kitchen/commit/4739e4edb2c745e724d6387439a6acbb1ce8cf31))
* write down the self-hosted database and what it can be asked for ([ed7eee0](https://github.com/Bermos/Kitchen/commit/ed7eee05a00a87276101dd5930f78169e1aaeed4))

## [0.18.0](https://github.com/Bermos/Kitchen/compare/v0.17.0...v0.18.0) (2026-08-26)


### Features

* **signals:** compare published names against the platform's public address ([#228](https://github.com/Bermos/Kitchen/issues/228)) ([cb7d02f](https://github.com/Bermos/Kitchen/commit/cb7d02f3218f39d914c3d7e7e2944c415b519798))


### Bug fixes

* **ui:** one design guide, and the screens that were not following it ([#230](https://github.com/Bermos/Kitchen/issues/230)) ([a2a310c](https://github.com/Bermos/Kitchen/commit/a2a310ceeca95d1c5c53b4b62cc896865aa67bda))

## [0.17.0](https://github.com/Bermos/Kitchen/compare/v0.16.1...v0.17.0) (2026-08-26)


### Features

* **ui:** give an account a screen to manage itself ([509e120](https://github.com/Bermos/Kitchen/commit/509e120efa0d98fd8dc3f952f65c8358c26b8543))


### Bug fixes

* **api:** resolve a repository's default branch when detect is given no ref ([#219](https://github.com/Bermos/Kitchen/issues/219)) ([e77c4e3](https://github.com/Bermos/Kitchen/commit/e77c4e320813a93fa619aa7c36c0787ead9d9bbb))
* **api:** stop reporting a repository it cannot read as a missing root directory ([#221](https://github.com/Bermos/Kitchen/issues/221)) ([e49f120](https://github.com/Bermos/Kitchen/commit/e49f12058d3f74e5e12dd07fcc08cd0ae8ded5d8)), closes [#205](https://github.com/Bermos/Kitchen/issues/205)
* **auth:** trust the dashboard's origin, and drop the session freshness window ([f430766](https://github.com/Bermos/Kitchen/commit/f430766083fbf16c9317c5084d0ce003ae17ac2c))
* **operator:** let a project turn previews off ([#218](https://github.com/Bermos/Kitchen/issues/218)) ([b1ab3d3](https://github.com/Bermos/Kitchen/commit/b1ab3d3a0e0b3bdcd421a70390fd6eea7fe55de6))
* **ui:** let the settings page use the width it has ([c473189](https://github.com/Bermos/Kitchen/commit/c47318913279d226d6597ec49e14c7f66fb8af8d))


### Documentation

* **auth:** say what account management is, and what it is not ([0089452](https://github.com/Bermos/Kitchen/commit/008945213750ac627f295014f2fa119f8d932790))


### Build and dependencies

* run the linter under the toolchain go.mod names ([#227](https://github.com/Bermos/Kitchen/issues/227)) ([4a392d8](https://github.com/Bermos/Kitchen/commit/4a392d869533bc9fce7887c433d4a3139bb04901)), closes [#225](https://github.com/Bermos/Kitchen/issues/225)

## [0.16.1](https://github.com/Bermos/Kitchen/compare/v0.16.0...v0.16.1) (2026-08-26)


### Bug fixes

* **api:** refuse project creation to a CI key ([#215](https://github.com/Bermos/Kitchen/issues/215)) ([baa4259](https://github.com/Bermos/Kitchen/commit/baa42593ffc1ad045a6ce14ecb952e96a2dda685)), closes [#203](https://github.com/Bermos/Kitchen/issues/203)
* **chart:** give the collector a startup probe ([#196](https://github.com/Bermos/Kitchen/issues/196)) ([7e003bb](https://github.com/Bermos/Kitchen/commit/7e003bb449c6a169a462954188fd95dd0a9e03c2))
* **chart:** let the bundled registry accept the manifests builds push ([#210](https://github.com/Bermos/Kitchen/issues/210)) ([9b642f4](https://github.com/Bermos/Kitchen/commit/9b642f42f0f98981fcddaec126f45366658df4c8))
* **operator:** end a build whose job can never create a pod, and say why ([#213](https://github.com/Bermos/Kitchen/issues/213)) ([ce0ee74](https://github.com/Bermos/Kitchen/commit/ce0ee744dc7cfd90146d72ee58a5ab424834dbe6)), closes [#202](https://github.com/Bermos/Kitchen/issues/202)
* **operator:** give a pull request opened after its push the preview it is owed ([#216](https://github.com/Bermos/Kitchen/issues/216)) ([d77d309](https://github.com/Bermos/Kitchen/commit/d77d30969d6e40cb7481aac65d0d6d3f66ea3f0a)), closes [#201](https://github.com/Bermos/Kitchen/issues/201)
* **operator:** label application namespaces with a Pod Security level ([#212](https://github.com/Bermos/Kitchen/issues/212)) ([c93b1bb](https://github.com/Bermos/Kitchen/commit/c93b1bb57224aea3679f36656fa11dba880ce6aa)), closes [#199](https://github.com/Bermos/Kitchen/issues/199)
* **operator:** reconcile a project when its builds and environments change ([#214](https://github.com/Bermos/Kitchen/issues/214)) ([4bd1935](https://github.com/Bermos/Kitchen/commit/4bd1935830945f09c6811debf39723d14b30af2e)), closes [#204](https://github.com/Bermos/Kitchen/issues/204)
* **operator:** stop Dockerfile builds dying over an image they pushed ([#211](https://github.com/Bermos/Kitchen/issues/211)) ([95b8f4d](https://github.com/Bermos/Kitchen/commit/95b8f4d14789fa4cf832edde9423704a3096aee6)), closes [#200](https://github.com/Bermos/Kitchen/issues/200)

## [0.16.0](https://github.com/Bermos/Kitchen/compare/v0.15.0...v0.16.0) (2026-08-25)


### Features

* **api:** answer why a build failed, and tail it off the pod while there is one ([5be044a](https://github.com/Bermos/Kitchen/commit/5be044acb0ff50244ea412764225523971abfb09))
* **cli:** report the release a "go install" built ([e820ce6](https://github.com/Bermos/Kitchen/commit/e820ce6ec7c4f836d1deb0fb99f15605045d23e7))
* **cli:** say why a build failed ([45f3614](https://github.com/Bermos/Kitchen/commit/45f3614bd3314a66e89df4aff8253f92a860b38d))
* **operator:** say which container failed a build, and what it printed ([9e552b5](https://github.com/Bermos/Kitchen/commit/9e552b5e261623a85ec7ed061241347deb4161f0))
* **ui:** make a failed build say why, and give the tables room ([cd2707d](https://github.com/Bermos/Kitchen/commit/cd2707daff7fc9e589b7dbfe2a23b6f89a03ac27))
* **ui:** move the settings screen under the Platform section ([#191](https://github.com/Bermos/Kitchen/issues/191)) ([872b829](https://github.com/Bermos/Kitchen/commit/872b829b8c05a1895a8290de1275c12f0d4fdf86))
* **ui:** say why the last build failed, on the overview ([b97c1a5](https://github.com/Bermos/Kitchen/commit/b97c1a506d7a5704e5c85cc5ad7a5af3e93b6d49))


### Bug fixes

* **api:** report the container that failed, not the first one that spoke ([61b1106](https://github.com/Bermos/Kitchen/commit/61b1106d4c301afee2f2421ea658727153357982))
* **ui:** say node CPU and memory in units a person reads ([#194](https://github.com/Bermos/Kitchen/issues/194)) ([3870065](https://github.com/Bermos/Kitchen/commit/38700657ef8d7881e8641b28de37eec85a3810d5))


### Documentation

* **cli:** say how to install the CLI, and that no binary is published ([e505962](https://github.com/Bermos/Kitchen/commit/e5059620b0be97b19c16013053467edb3b302cc1))

## [0.15.0](https://github.com/Bermos/Kitchen/compare/v0.14.0...v0.15.0) (2026-08-25)


### Features

* **api:** say what a move between two releases would change ([36ac481](https://github.com/Bermos/Kitchen/commit/36ac4813ee18fcccd975821fd6155a398809afd9)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* **cli:** show what a rollback changes before asking ([039e0af](https://github.com/Bermos/Kitchen/commit/039e0affe2ac11043b2879a074dc164e4a82f5b9)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)
* **operator:** cron jobs and background workers per project ([#189](https://github.com/Bermos/Kitchen/issues/189)) ([b4fc869](https://github.com/Bermos/Kitchen/commit/b4fc869d90fecf497aee35c7e1cc74686347d561)), closes [#78](https://github.com/Bermos/Kitchen/issues/78)
* **ui:** make rollback pick, review the diff, then verify ([1a5a7ae](https://github.com/Bermos/Kitchen/commit/1a5a7ae35168b18f179e51fd4be3a08d5139805b)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)


### Documentation

* the rollback diff, on the API and the CLI pages ([04744b3](https://github.com/Bermos/Kitchen/commit/04744b386d26ba019662101027e5bfa70b4cfcdd)), closes [#181](https://github.com/Bermos/Kitchen/issues/181)

## [0.14.0](https://github.com/Bermos/Kitchen/compare/v0.13.0...v0.14.0) (2026-08-24)


### Features

* **api:** answer what is deployed and no longer compliant ([b21bdba](https://github.com/Bermos/Kitchen/commit/b21bdba4f32bdda5dd41e89e6793826e1c657301))
* **api:** answer what supports a critical function, and what breaks without it ([a966752](https://github.com/Bermos/Kitchen/commit/a966752fcde1878d755f0e9c0872ff7e42d7a4cf))
* **api:** classify privileged transitions in the audit log ([73befde](https://github.com/Bermos/Kitchen/commit/73befde20d34d829248030f1cc5fe1c2c79b82c7)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **api:** export a project's audit pack ([a9a6cca](https://github.com/Bermos/Kitchen/commit/a9a6cca113140fc1fe8938c041ec085479b27fac))
* **api:** ingest OpenVEX documents as signed evidence on the artifact ([2b8a5c7](https://github.com/Bermos/Kitchen/commit/2b8a5c7d8f3d6e982961bcae0e61b1b0d034f2c6)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **api:** read and change the platform's retention model ([b55b671](https://github.com/Bermos/Kitchen/commit/b55b6711b9e0bdd94e761c5d70f521dea8cf89a8))
* **api:** serve a platform update's helm output ([441a3f3](https://github.com/Bermos/Kitchen/commit/441a3f38656df0ace5c92c53fa7386c16dc9e1af))
* **api:** the access recertification and identity routes, and kitchen access ([d29e9a0](https://github.com/Bermos/Kitchen/commit/d29e9a091fcf2abebc94ae4b10dfed70aa183751)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **cli:** read and submit exploitability assertions from a terminal ([65bc799](https://github.com/Bermos/Kitchen/commit/65bc799997a8fc121cceb0715d105ac7d8598cc6)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **cli:** read the criticality map and the reverse query from a terminal ([055fb99](https://github.com/Bermos/Kitchen/commit/055fb99554123e391f7204aa21b8d069af724883))
* **cli:** read the platform's retention model from a terminal ([69700cd](https://github.com/Bermos/Kitchen/commit/69700cd2f58b5a0d2c084ee2e94b4453bffe5c0d))
* **cli:** take a project's audit pack from a terminal ([7f589df](https://github.com/Bermos/Kitchen/commit/7f589df88acdeca5bfca326254d550618ee71dcb))
* **operator:** access recertification cycles, orphan survey and out-of-band detection ([534abdc](https://github.com/Bermos/Kitchen/commit/534abdc4eb3b93c77d0fed2260c01165802ff65e)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **operator:** carry criticality and disruption tolerance on projects and environments ([8ae1010](https://github.com/Bermos/Kitchen/commit/8ae1010696f6ed743bf510f807b377428f7f17dd))
* **operator:** enforce retention per class in the telemetry store ([b2a79d8](https://github.com/Bermos/Kitchen/commit/b2a79d85e7fbb1e51a3312b9ec5f1975c47e32e6))
* **operator:** make a declared recovery objective the threshold it fires against ([1197be7](https://github.com/Bermos/Kitchen/commit/1197be7e97e3fbe22c5cbdda2d946373f7ac1104))
* **operator:** measure node clock drift and report it as a component ([10214ff](https://github.com/Bermos/Kitchen/commit/10214ff074669e0dd024a3491380f8f94e4f4537))
* **operator:** one retention model for every class the platform keeps ([d021500](https://github.com/Bermos/Kitchen/commit/d02150014b8815f775a2b7dc0e782b9b06bd1e43))
* **operator:** re-evaluate every deployed release on a schedule ([0594ece](https://github.com/Bermos/Kitchen/commit/0594ecea344bd6d14ccde7a490bbd050f6e26720))
* **operator:** record what retention expiry removed, once a day ([dece991](https://github.com/Bermos/Kitchen/commit/dece99199f37b8ccb37f7bfa9dcb3724d418c5d9))
* **operator:** report what a self-update is actually doing ([20a4a8c](https://github.com/Bermos/Kitchen/commit/20a4a8c3c8838f6620336a7da6687cdc7798996f))
* **policy:** consult ingested OpenVEX statements when judging findings ([a1b0ceb](https://github.com/Bermos/Kitchen/commit/a1b0ceba7dad80e7c25401eb3d12c8a49ecf3af9)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **policy:** materialize the criticality the input has been reserving ([961e6e3](https://github.com/Bermos/Kitchen/commit/961e6e3fbf233b81a51e0d5868d6506d132ea751))
* **store:** read the signed records back, filtered and whole ([71ee584](https://github.com/Bermos/Kitchen/commit/71ee584f0cac9838f1133f8ed4a0d00f8fe444c7))
* **ui:** an auditor presses a button ([5bba46a](https://github.com/Bermos/Kitchen/commit/5bba46a888436a5a177ef2d842335c4b3ee9d179))
* **ui:** carry the criticality map, the reverse query and the boundary on the screen ([9e6e36e](https://github.com/Bermos/Kitchen/commit/9e6e36e50a339bff7ea86adec5337db8ea7baa05))
* **ui:** file an exploitability assertion from the build screen ([3580fd9](https://github.com/Bermos/Kitchen/commit/3580fd961ad5677aa14f86a1417c3f0b15c3cdec))
* **ui:** follow a platform upgrade while it happens ([ee0461c](https://github.com/Bermos/Kitchen/commit/ee0461c1a37e4816adec030a8a56874720d5ad63))
* **ui:** show every finding beside the assertion that covers it ([0979a9b](https://github.com/Bermos/Kitchen/commit/0979a9bf19687920702d81f3a4019b1b73812a6c)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **ui:** show what each class is kept for and how far back it goes ([48a4613](https://github.com/Bermos/Kitchen/commit/48a4613ca99bd64178591517fe02a104d564d903))
* **ui:** the access recertification panel and a privileged-only audit filter ([70949de](https://github.com/Bermos/Kitchen/commit/70949de40f291abf90938a86f97a6274c0258795)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)


### Bug fixes

* **api:** answer one row per finding rather than one per rescan ([c78d384](https://github.com/Bermos/Kitchen/commit/c78d384314a7ef2b03bdc6baa6d4e183458fb7c3))
* **api:** keep a VEX document's submitter, and attest it under its own context ([59d5f04](https://github.com/Bermos/Kitchen/commit/59d5f0428b77c90fbd927e49be8a32f4033b25cc))
* **api:** make a drift row say what it is actually reporting ([83489c3](https://github.com/Bermos/Kitchen/commit/83489c3b13f8fdefe993f14a81230b5e9520d839))
* **api:** put the change log and the signed records in the list they belong to ([a10cdc5](https://github.com/Bermos/Kitchen/commit/a10cdc50a89cbf1c0d385718eb160274730bd79a))
* **api:** retry the snapshot write a reconcile can race, and pin the detection end to end ([94ac02a](https://github.com/Bermos/Kitchen/commit/94ac02a08b4699a212382e233f07cb6ecfed1bc4)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **operator:** refuse an auto-rollback for a release the grant never let out ([c6f4cb2](https://github.com/Bermos/Kitchen/commit/c6f4cb26adf24abff0c8751075cc13062e7920de))
* **operator:** stop a stuck pair and a finished job stalling the rescan sweep ([3c0b633](https://github.com/Bermos/Kitchen/commit/3c0b63385db6953403267ea7d90f3af225ffc69f))
* **policy:** judge an artifact on its newest vulnerability scan alone ([6fde6b7](https://github.com/Bermos/Kitchen/commit/6fde6b7f1235abf2485e445842eb0a710595e11a))
* **policy:** match vexTrustedAuthors case-insensitively, as the platform's list does ([c13419f](https://github.com/Bermos/Kitchen/commit/c13419fcb023b3568dcd13178b17ca9dd4313a17))


### Refactoring

* **api:** lift the build and runtime half of a project patch out of the handler ([827448a](https://github.com/Bermos/Kitchen/commit/827448ad044046edbfd70a32f611dc1f5762db59))
* **operator:** drop the scan report fields nothing reads ([923beb0](https://github.com/Bermos/Kitchen/commit/923beb0652962fa2f5b370e69f889f293dd6e110))
* **operator:** lift the promotion bar check into one shared evaluator ([218e017](https://github.com/Bermos/Kitchen/commit/218e017f5ecfbc9ca3109badcd461ec014e14334))
* **operator:** narrow the lease informer to the node-lease namespace ([84f8945](https://github.com/Bermos/Kitchen/commit/84f8945dd879a4367a5abf73f430824602781f70))
* **operator:** put the retention sweep's actor with the other actors ([06c079b](https://github.com/Bermos/Kitchen/commit/06c079b531f9ec4bd44e193aa5ce268034e5ea31))
* **operator:** read the retention model where the old knob was read ([b4bccd5](https://github.com/Bermos/Kitchen/commit/b4bccd5c0007ff53b5143a1af261cab8a95f161f))
* **ui:** stop the pack's time window shadowing the browser's ([c348595](https://github.com/Bermos/Kitchen/commit/c348595c8daf030ded914a1b76584ca7a53c32be))


### Documentation

* **api:** the audit pack, field by field and mapped to the requirement each satisfies ([7fc7204](https://github.com/Bermos/Kitchen/commit/7fc72043b6228b3fce5382e846afcb3343aa5af7))
* **cli:** say what kitchen drift does ([8bc8d9c](https://github.com/Bermos/Kitchen/commit/8bc8d9ce91beb1ec89f459c7094aad6d35800b37))
* **cli:** say what kitchen vex does and who may run it ([24963c3](https://github.com/Bermos/Kitchen/commit/24963c352c7ba7f3b60349f84b820eeb99b12f05)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **compliance:** access, privilege, and the cluster-admin residual risk ([5e5f3dd](https://github.com/Bermos/Kitchen/commit/5e5f3dd2516e96c6080de296140961241df03c0e)), closes [#139](https://github.com/Bermos/Kitchen/issues/139)
* **compliance:** point the retention comments at the section that exists ([300180e](https://github.com/Bermos/Kitchen/commit/300180ec8f85da305b39ff031d34071dfbe8eaa6))
* **compliance:** the requirement mapping, phase six of [#144](https://github.com/Bermos/Kitchen/issues/144) ([#185](https://github.com/Bermos/Kitchen/issues/185)) ([3e75a95](https://github.com/Bermos/Kitchen/commit/3e75a95508e9f27a4fd03b94bdf6d547a366ea91))
* **compliance:** write down retention, immutability and the clock ([119344b](https://github.com/Bermos/Kitchen/commit/119344bf0f7ee98c62474cd95402e678917a6cac))
* **compliance:** write down the audit pack, and close phase 5 ([e63bbb5](https://github.com/Bermos/Kitchen/commit/e63bbb57af25231a76b23a5b6c79d87ebcec5836))
* **compliance:** write down the continuous re-evaluation pass ([ff3e65f](https://github.com/Bermos/Kitchen/commit/ff3e65f626f2023bf16e05ff3753e464d3e43d18))
* **compliance:** write down what a vulnerability finding means here ([28583b7](https://github.com/Bermos/Kitchen/commit/28583b7ec802df0908b48f4bb141031dea24cb86)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* **compliance:** write down what Kitchen may and may not say about criticality ([f7c4cfc](https://github.com/Bermos/Kitchen/commit/f7c4cfc8a5fdf3ff13d0430fc7103b316fb4e69d))
* **crds:** show the retention block and the clock-sync measurement ([563b89c](https://github.com/Bermos/Kitchen/commit/563b89ccdfcda29434a55ceafc780c4ee838ee0e))
* **observability:** say how retention became a model, and how the clock is checked ([3d350c6](https://github.com/Bermos/Kitchen/commit/3d350c6f6062e099a846483728f60ea25f4b0a7b))
* **operator:** say why the scan is attached before it is judged ([bebecca](https://github.com/Bermos/Kitchen/commit/bebecca958c58c753c81d6761413d15a737356e1))
* **policy:** name where ingested VEX statements will attach ([b52e67f](https://github.com/Bermos/Kitchen/commit/b52e67fe42233a0b2019dd62af883f93c3f9db77))
* **policy:** say what an operator upgrade does to a pinned built-in bundle ([24b1344](https://github.com/Bermos/Kitchen/commit/24b1344393b21748afff679d19d88faf9d9a5ecd)), closes [#135](https://github.com/Bermos/Kitchen/issues/135)
* warn where an operator looks that an upgrade moves the built-in bundle's digest ([cb2911e](https://github.com/Bermos/Kitchen/commit/cb2911e8c5ba7ed52d4f72f166ef688b12a11823))

## [0.13.0](https://github.com/Bermos/Kitchen/compare/v0.12.0...v0.13.0) (2026-08-24)


### Features

* **git:** implement gitlab and gitea as gitSource providers ([1ef1189](https://github.com/Bermos/Kitchen/commit/1ef11890afd490a8600cba2fd5ebb1b6419a9f0e))
* **git:** report build status back to gitlab and gitea ([cd50259](https://github.com/Bermos/Kitchen/commit/cd50259eafb1ec623e211214791a551f35995770))


### Bug fixes

* **chart:** guard missing upgrade values ([f84c074](https://github.com/Bermos/Kitchen/commit/f84c074230455b598c1fc8273d3c31bbd0a24462))
* **chart:** use safe values merge for documented upgrades ([93304d0](https://github.com/Bermos/Kitchen/commit/93304d0a36f1dd009f6def3ea382c63b30969fe7))
* **gitprovider:** let gitlab and gitea read a repository ([49615f5](https://github.com/Bermos/Kitchen/commit/49615f591245473f68b6ee66d272b6b4cb54b9e6))
* **receiver:** answer the ping, and follow each provider's own vocabulary ([84c8228](https://github.com/Bermos/Kitchen/commit/84c8228e3605cf884f7791cff0f9a68574de5223))
* **ui:** say what a gitlab or gitea token actually needs ([fcf9202](https://github.com/Bermos/Kitchen/commit/fcf9202a78ae7cd8ab223bc5c7e24f29c4e1dd76))


### Refactoring

* **gitprovider:** resolve the api url in one place ([7598f34](https://github.com/Bermos/Kitchen/commit/7598f34924646e33524fa7ae5b3c0affb6e755f4))
* **gitprovider:** split the deployment record out of StatusReporter ([36cc8e6](https://github.com/Bermos/Kitchen/commit/36cc8e60a8a412923235bb8db5ea74bf69450f4e))


### Documentation

* **git:** record gitlab and gitea as landed sources ([cbb3cea](https://github.com/Bermos/Kitchen/commit/cbb3cea428092541eaeb2da09593d7873059405d))
* **git:** say that gitlab and gitea now report back ([a790256](https://github.com/Bermos/Kitchen/commit/a79025692f3628671e9723e09063c9c2d90956aa))

## [0.12.0](https://github.com/Bermos/Kitchen/compare/v0.11.0...v0.12.0) (2026-08-22)


### Features

* **operator:** data classification and residency as first-class fields ([#137](https://github.com/Bermos/Kitchen/issues/137)) ([8d9b9f3](https://github.com/Bermos/Kitchen/commit/8d9b9f3f909c99fdaef4f759350455c2cfcab9a5))
* **operator:** embedded OPA policy engine with reproducible stored decisions ([#132](https://github.com/Bermos/Kitchen/issues/132)) ([69363df](https://github.com/Bermos/Kitchen/commit/69363df3e11d98a22cf0f104d8c3d772d40e9dab))
* **operator:** environment ownership and eligibility requirements ([#131](https://github.com/Bermos/Kitchen/issues/131)) ([644c02c](https://github.com/Bermos/Kitchen/commit/644c02c98441699e476185d08595a15936c7e366))
* **operator:** exception and break-glass object with expiry and escalation ([#136](https://github.com/Bermos/Kitchen/issues/136)) ([d8d21f2](https://github.com/Bermos/Kitchen/commit/d8d21f29d0ae813d17020c115dbb5accda136bae))
* **operator:** resource claim provider contract with data-class attestation ([#138](https://github.com/Bermos/Kitchen/issues/138)) ([4db593d](https://github.com/Bermos/Kitchen/commit/4db593d566aec8cd713c635152e1baef3b5b395b))
* **operator:** staged promotion pipeline with policy-gated stages ([#133](https://github.com/Bermos/Kitchen/issues/133)) ([2a7babb](https://github.com/Bermos/Kitchen/commit/2a7babb5812194e6eba58f362067b548ba50f7d3))


### Bug fixes

* **operator:** clone private repositories with the source connection's token ([8a64253](https://github.com/Bermos/Kitchen/commit/8a64253afd8d6fcb148acdf2963a2f89b1831bb2))
* **operator:** close the seams between the compliance issues ([#144](https://github.com/Bermos/Kitchen/issues/144)) ([543c6bc](https://github.com/Bermos/Kitchen/commit/543c6bc879b470137ef6ed741e62ba211c444d1c))


### Documentation

* walk the diff once before a pull request opens ([5cacded](https://github.com/Bermos/Kitchen/commit/5cacdedb876c9506a85940d370a92407c07d3c69))

## [0.11.0](https://github.com/Bermos/Kitchen/compare/v0.10.0...v0.11.0) (2026-08-21)


### Features

* **api:** detect a repository's layout before the project exists ([878bf47](https://github.com/Bermos/Kitchen/commit/878bf4732d6d8f6565e89498e9f4dd6ceca94ca5))
* **cli:** create a project from the command line ([d255777](https://github.com/Bermos/Kitchen/commit/d255777d9554c36167b85f5fbbe6c6ccd69df627))
* **operator:** build the production branch when a project is created ([c1e811a](https://github.com/Bermos/Kitchen/commit/c1e811a2158935eab766a32138bdcf164acdc8e3))
* **ui:** show the detected layout while creating a project ([ca9c37f](https://github.com/Bermos/Kitchen/commit/ca9c37fee87a717d22b0fbef196813bbc3ff4b96))


### Documentation

* **cli:** document creating a project from the command line ([8b0c71b](https://github.com/Bermos/Kitchen/commit/8b0c71ba709760bb5bb185f76d63389af24a4663))

## [0.10.0](https://github.com/Bermos/Kitchen/compare/v0.9.0...v0.10.0) (2026-08-21)


### Features

* **api:** list a git connection's repositories for the project form ([#164](https://github.com/Bermos/Kitchen/issues/164)) ([c1371fe](https://github.com/Bermos/Kitchen/commit/c1371fe9bed458677fbd3375e63dd6bdb476b5dc))

## [0.9.0](https://github.com/Bermos/Kitchen/compare/v0.8.0...v0.9.0) (2026-08-20)


### ⚠ BREAKING CHANGES

* **api:** the REST API now enforces the developer/operator split from docs/AUTH.md. A token that could call every route can now call what its account's roles allow. Installations upgrading into this have their operator list seeded from the accounts that exist, so nothing locks itself out — that list should be reviewed and narrowed.

### Features

* **api:** enforce the role model, and tell the dashboard what it may do ([8241e11](https://github.com/Bermos/Kitchen/commit/8241e112c2fe321c0a6799effc8fbd3a79d30f62))
* **api:** make a CI key a member of one project and nothing else ([4c5b3fa](https://github.com/Bermos/Kitchen/commit/4c5b3fa46c7ff3d6261a839ae4571f00a1be7857)), closes [#111](https://github.com/Bermos/Kitchen/issues/111)
* **api:** make projects self-service, and let their admins manage membership ([d0d62a6](https://github.com/Bermos/Kitchen/commit/d0d62a629dfbeac83c6998299a9ce74ef1e8a8de)), closes [#106](https://github.com/Bermos/Kitchen/issues/106)
* **backup:** back the platform up, and restore it ([669a07f](https://github.com/Bermos/Kitchen/commit/669a07f201800e30db3c81be256ef84c127fa9a8)), closes [#74](https://github.com/Bermos/Kitchen/issues/74)
* **cli:** kitchen backup ([629b819](https://github.com/Bermos/Kitchen/commit/629b819441ea90f7de7ad6e943dc3c6a16193416))
* **cli:** kitchen link, deploy, logs, env and rollback, built to be driven ([8b51813](https://github.com/Bermos/Kitchen/commit/8b518134b2cbf5fc1c839b5423e9b6145ba44794)), closes [#76](https://github.com/Bermos/Kitchen/issues/76)
* **gate:** admit a protected preview by project membership, not by being signed in ([5f71367](https://github.com/Bermos/Kitchen/commit/5f71367cfb4963e15eb1073e65ac263f59123dd6)), closes [#110](https://github.com/Bermos/Kitchen/issues/110)
* implement the developer/operator split ([c90d526](https://github.com/Bermos/Kitchen/commit/c90d526a1e1ef1dfc6d28bc18f9277f1cbb32e23))
* **operator:** app sign-on with a ResourceClaim of type oidcClient ([#161](https://github.com/Bermos/Kitchen/issues/161)) ([facf601](https://github.com/Bermos/Kitchen/commit/facf6013fa0d9c73d826588e17234b2e1dfc3468))
* **operator:** ask the builder for provenance and a bill of materials ([acd15d3](https://github.com/Bermos/Kitchen/commit/acd15d39d3e528257f706f6efca21c5b8178f89a)), closes [#128](https://github.com/Bermos/Kitchen/issues/128)
* **operator:** establish how a commit was reviewed, and refuse one that was not ([a320cdb](https://github.com/Bermos/Kitchen/commit/a320cdbc81d4b1bb47eeacedb6999008630f2cde)), closes [#129](https://github.com/Bermos/Kitchen/issues/129)
* **operator:** install KEDA and its HTTP add-on for the platform ([29d5b48](https://github.com/Bermos/Kitchen/commit/29d5b48aa73dc098d5ec09d4a5d7164753392b73))
* **operator:** name the first operator, and grandfather the installs that upgrade into enforcement ([ea841c5](https://github.com/Bermos/Kitchen/commit/ea841c51dc2013f57873c254255d7667895485f3)), closes [#104](https://github.com/Bermos/Kitchen/issues/104)
* **operator:** reuse build layers through a cache in the connected registry ([5cf01f6](https://github.com/Bermos/Kitchen/commit/5cf01f60e9ac45a42ae8f39a0a7f436dfd139b6e)), closes [#70](https://github.com/Bermos/Kitchen/issues/70)
* **operator:** run quality gates over every artifact and sign what they find ([f7f3906](https://github.com/Bermos/Kitchen/commit/f7f390647e8dff15605b2cb35177cd04502ec094)), closes [#130](https://github.com/Bermos/Kitchen/issues/130)
* **ui:** a project's people and keys, its variables, and the platform's operators ([258e734](https://github.com/Bermos/Kitchen/commit/258e734be59a21000c466a7d9e0d174dfd765f5b))
* **ui:** make the dashboard follow the role, and default the mode from it ([0e33de1](https://github.com/Bermos/Kitchen/commit/0e33de10405afb62eb78ad9cb24c5d628bbea6cf))


### Bug fixes

* **api:** move three surfaces to the role the model gives them ([0fff41b](https://github.com/Bermos/Kitchen/commit/0fff41b499e92a3e8379df13610841bf5a527ed9))
* **api:** stop the enforcement pass leaking across projects, and read a claim the way the gate does ([f171657](https://github.com/Bermos/Kitchen/commit/f17165710ac4db6ef07fff3bd41947d47af97272))
* **chart:** hash the registry password the Secret publishes ([166a580](https://github.com/Bermos/Kitchen/commit/166a580da4f7cf0696e4c94173af8b56ca9a5153))
* **chart:** keep a restore's archive off the image's own binaries ([edbeac7](https://github.com/Bermos/Kitchen/commit/edbeac7f324ccd08a3148dbec17da757d8c05f9a))
* **chart:** let an installation name its operators, and stop an upgrade re-granting the platform ([392a719](https://github.com/Bermos/Kitchen/commit/392a719b1a56c75e4060097ba2bbd95cbaef2f43))
* **ci:** publish the GitHub release only once the artifacts exist ([d8749da](https://github.com/Bermos/Kitchen/commit/d8749da61956048ee486ff925bb7d9f15bdae5c8))
* **ui:** let a viewer read a project's variables, and regenerate the CRDs ([0dbf692](https://github.com/Bermos/Kitchen/commit/0dbf69214c3cc6811ddd1b30776f16878ff1d8d8))


### Documentation

* **auth:** bring the surface table in line with what shipped ([ceab0db](https://github.com/Bermos/Kitchen/commit/ceab0db71ddb125b7fdadee3501d412c8deec294))
* correct three things a review found saying the wrong thing ([950e26d](https://github.com/Bermos/Kitchen/commit/950e26d5f7b9e5b7e93a824330dab695b9581e9e))
* say that the role model is enforced, and correct what it says about keys ([c4499d8](https://github.com/Bermos/Kitchen/commit/c4499d8cd78cfa377aa290317df9cdd55dcb3374))


### Build and dependencies

* **ui:** generate the dashboard's copy of the role table from the API's ([c3d328f](https://github.com/Bermos/Kitchen/commit/c3d328face16db054646a1b1f17e3d06c47157d4)), closes [#108](https://github.com/Bermos/Kitchen/issues/108)

## [0.8.0](https://github.com/Bermos/Kitchen/compare/v0.7.0...v0.8.0) (2026-08-19)


### Features

* **api:** re-check the published versions on demand ([b3e810f](https://github.com/Bermos/Kitchen/commit/b3e810fc25b9956998b00757e8a837991d27916c))
* **ui:** check for platform updates without waiting out the cache ([af03337](https://github.com/Bermos/Kitchen/commit/af03337962db8205d818485fcdc872736d40fffc))

## [0.7.0](https://github.com/Bermos/Kitchen/compare/v0.6.0...v0.7.0) (2026-08-19)


### Features

* **operator:** record what the platform did, and sign what it built ([d8f874e](https://github.com/Bermos/Kitchen/commit/d8f874eebbfa424f2f2a7289ca07a3abab0ff561))
* **ui:** make the dashboard usable on small screens ([4758135](https://github.com/Bermos/Kitchen/commit/47581351273cbf6054f97f57052dff04529e38c1))


### Build and dependencies

* **auth:** cross-build the arm64 image instead of emulating it ([b81c17a](https://github.com/Bermos/Kitchen/commit/b81c17a0c74fd345091bd371de516e0fa535eb69))

## [0.6.0](https://github.com/Bermos/Kitchen/compare/v0.5.1...v0.6.0) (2026-08-19)


### Features

* **api:** configure the registry the platform runs for itself ([732cee1](https://github.com/Bermos/Kitchen/commit/732cee10304ff77444512393b7d9d9bf80e1e1b6)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **chart:** run zot as the platform's image registry ([69e1f6f](https://github.com/Bermos/Kitchen/commit/69e1f6f37003dc013519dfb42a6771753f887044)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **operator:** answer where a release is live, and bound how many a project keeps ([#125](https://github.com/Bermos/Kitchen/issues/125)) ([507d38a](https://github.com/Bermos/Kitchen/commit/507d38a34adb6bf0b0bd2ef8ad8de6e7635ce2f0)), closes [#68](https://github.com/Bermos/Kitchen/issues/68)
* **operator:** build with Cloud Native Buildpacks ([462b02c](https://github.com/Bermos/Kitchen/commit/462b02c91f8d10fe780740627e9883406d2a56d0)), closes [#69](https://github.com/Bermos/Kitchen/issues/69)
* **operator:** detect the framework a repository is built with ([c6092ba](https://github.com/Bermos/Kitchen/commit/c6092ba57fddec926f7c8ee2afdab8015e9183f5)), closes [#69](https://github.com/Bermos/Kitchen/issues/69)
* **operator:** publish the bundled registry and seed its connection ([525abe9](https://github.com/Bermos/Kitchen/commit/525abe97557566f33eef2905bc4c87923255ae33)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **ui:** preselect a connection when there is only one to pick ([adab9fa](https://github.com/Bermos/Kitchen/commit/adab9faf1fd72c58fcd646229424e6232a1dcf82)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)


### Bug fixes

* **chart:** give zot a tag pattern it will actually start on ([e6961ea](https://github.com/Bermos/Kitchen/commit/e6961eacc798ca39b1358ed453104a992e5d3ffc)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)
* **operator:** pull application images with the registry credential ([#117](https://github.com/Bermos/Kitchen/issues/117)) ([c90a863](https://github.com/Bermos/Kitchen/commit/c90a863a0172211a9f019d5dd293e622fba84f4f))
* **operator:** stop reporting the platform's own URL as unrouted traffic ([1a5d269](https://github.com/Bermos/Kitchen/commit/1a5d269234058bfe3b88fb9075a29f5e457550cf))


### Documentation

* write down how a build's framework is detected ([47894f8](https://github.com/Bermos/Kitchen/commit/47894f8200a5de9232aae5d750b599d09d795199))
* write down the bundled registry and why it faces outward ([b783ad8](https://github.com/Bermos/Kitchen/commit/b783ad8d26cd9e744510aa26b3d2caab1894d934)), closes [#122](https://github.com/Bermos/Kitchen/issues/122)

## [0.5.1](https://github.com/Bermos/Kitchen/compare/v0.5.0...v0.5.1) (2026-08-18)


### Bug fixes

* **chart:** label the collector's pods as part of kitchen ([fe1311f](https://github.com/Bermos/Kitchen/commit/fe1311f71bd435ed4834c6be05c20f6d01961dea))
* **operator:** give the gate's probes a moment to lose the start-up race ([02035a5](https://github.com/Bermos/Kitchen/commit/02035a5d9d1aa2afa2d7e93641a7b36e313563ee))


### Documentation

* write down the developer/operator split, and give the personas a home ([#112](https://github.com/Bermos/Kitchen/issues/112)) ([65aa6af](https://github.com/Bermos/Kitchen/commit/65aa6af116af2b37a1f2cb57fad8447633d40967))

## [0.5.0](https://github.com/Bermos/Kitchen/compare/v0.4.0...v0.5.0) (2026-08-17)


### ⚠ BREAKING CHANGES

* the collector's ClusterRole now needs nodes/proxy and nodes/pods. Naming the claim behind a filling volume requires the kubelet's /pods endpoint, and a 403 there fails the whole kubelet scrape — CPU and memory collection stop along with the volume metrics. Installs that set collector.rbac.create=false and supply the role themselves must add both grants before upgrading.
* **chart:** the `logs.*` values are replaced by `collector.*`. The chart README carries the old-to-new mapping. Installs that never overrode them need no change.

### Features

* **chart:** run one OpenTelemetry collector instead of Vector ([9bfe228](https://github.com/Bermos/Kitchen/commit/9bfe22865a71579756aa1bc0aa8438bf858aa8ec))
* observe every request the edge serves, and tell the operator what is wrong ([#98](https://github.com/Bermos/Kitchen/issues/98)) ([bc2eb73](https://github.com/Bermos/Kitchen/commit/bc2eb738689a5562cce9d98a307f4947509d53fd))
* **operator:** fill a request's trace id from the edge ([#99](https://github.com/Bermos/Kitchen/issues/99)) ([8023ba5](https://github.com/Bermos/Kitchen/commit/8023ba5ad54cb39bd26f086f177d4517041e2c6c))
* **operator:** give the telemetry store OpenTelemetry's shape ([d24a85d](https://github.com/Bermos/Kitchen/commit/d24a85d3b91e72767daa46598097b46e7db1ebd0))
* **operator:** report deploy status back on the commit ([0f9983c](https://github.com/Bermos/Kitchen/commit/0f9983cf10e1e337d9dfdebbd5b31b68c23083fc))


### Bug fixes

* **operator:** name the pod a sample is about, not the one that sent it ([8ee5b61](https://github.com/Bermos/Kitchen/commit/8ee5b61e2a65329a3eca7d0fe3f2017ef44fee6f))


### Refactoring

* **operator:** drop the RBAC the kubelet sampling needed ([1cc1998](https://github.com/Bermos/Kitchen/commit/1cc1998774156347cbabb26bad1db6e04c7318d4))
* **operator:** hand telemetry ingest to the collector ([081144e](https://github.com/Bermos/Kitchen/commit/081144e964b2ad65076b8c8af04370985bda051f))
* **operator:** let one package name each metric ([48b36c4](https://github.com/Bermos/Kitchen/commit/48b36c4d5c4f6ff04bc8e7cf4a3ae60e05c6527f))


### Documentation

* **api:** describe the arrangement that now exists ([5dcdcd9](https://github.com/Bermos/Kitchen/commit/5dcdcd91a3941d69c045fb4b17bbe1953fbc2575))
* one collector, and what stays behind it ([c8ee09a](https://github.com/Bermos/Kitchen/commit/c8ee09ac68a7d486ccdc86805749f54b1916a970))
* **operator:** say why stream is a column and not a probe ([5c368c8](https://github.com/Bermos/Kitchen/commit/5c368c82c26307743d84b9f5b4bf493c83479ce3))

## [0.4.0](https://github.com/Bermos/Kitchen/compare/v0.3.0...v0.4.0) (2026-08-16)


### Features

* **api:** attach and detach custom domains ([ab00c6e](https://github.com/Bermos/Kitchen/commit/ab00c6ea29912958eb5b38941e53bf9436ef4c0c))
* **api:** create and delete resource claims ([98b1791](https://github.com/Bermos/Kitchen/commit/98b17914edd9727187b61743ca2fd72116525d94))
* **api:** name a query worth keeping ([734f3a8](https://github.com/Bermos/Kitchen/commit/734f3a828151c4ec1d48c2633b4322dc3609a1c2))
* **api:** serve resource history and traces ([7036059](https://github.com/Bermos/Kitchen/commit/70360598763030a8a6b6ae2651cf66a329f5b0b2))
* **api:** test a connection's credential without storing it ([e54b983](https://github.com/Bermos/Kitchen/commit/e54b983147d19deae9607a2e9988f9100c538491))
* **api:** warn when a connection's token cannot report deploys ([18afc14](https://github.com/Bermos/Kitchen/commit/18afc1491da2b6207352b1c674cdfe5cc78951bb))
* **chart:** run the trace receiver and lift trace ids out of log lines ([2fd9408](https://github.com/Bermos/Kitchen/commit/2fd9408397f3c7ed510d389c29ef065cde2f2b1e))
* **chart:** switch cert-manager's Gateway API support on ([8f5d5d6](https://github.com/Bermos/Kitchen/commit/8f5d5d6d9b7ef6f9a3e94298225e528324d8b54f))
* **operator:** add a generic database provisioner with a neon implementation ([c53ec36](https://github.com/Bermos/Kitchen/commit/c53ec36a5f86e28ceeb7d1ebde117fc769b7d990))
* **operator:** bind resource claims and branch databases per preview ([bb195e0](https://github.com/Bermos/Kitchen/commit/bb195e0f14e8c07a05a63925aec4b9d892bd6b01))
* **operator:** collect resource usage and traces into the store ([e13251e](https://github.com/Bermos/Kitchen/commit/e13251e018a9cc66bc45c106006916bf5560cf10))
* **operator:** validate connection credentials against their providers ([d1abb82](https://github.com/Bermos/Kitchen/commit/d1abb82afc6f0cdb2ef37d19e2a577b958f83628))
* **operator:** verify, certify and route custom domains ([c816be5](https://github.com/Bermos/Kitchen/commit/c816be5053a0c4ed2de5e7983df6d31cfbf2e473))
* **ui:** attach custom domains from the environment screen ([f9517dc](https://github.com/Bermos/Kitchen/commit/f9517dc29f0277ec17773cf65f6ad0e2a5916fdd))
* **ui:** keep a question, and find it again ([0f74d5a](https://github.com/Bermos/Kitchen/commit/0f74d5a9bc3be334044ada4b5c0e632a19df9c00))
* **ui:** make a broken connection legible on the connections page ([13dff26](https://github.com/Bermos/Kitchen/commit/13dff26526d1494822b0df048a64446a59d6a3ed))
* **ui:** manage resource claims from the project screen ([4af3527](https://github.com/Bermos/Kitchen/commit/4af3527ec4bcf61c4e23f15d24d4a83a0b0f81fe))
* **ui:** say what a connection's token needs, and test it ([610abba](https://github.com/Bermos/Kitchen/commit/610abba25875d8603d8703e5d057c7aca020d13d))
* **ui:** show an environment's history and the requests behind it ([e1ef0af](https://github.com/Bermos/Kitchen/commit/e1ef0af57a42413fa1d8e35044755365987ed523))


### Bug fixes

* **api:** serialise an empty log facet as a list, not null ([d6f65c5](https://github.com/Bermos/Kitchen/commit/d6f65c59d92bd873add255a3907d2299baf4f444))
* **operator:** keep sampling and traces on through an upgrade ([b8f7ff2](https://github.com/Bermos/Kitchen/commit/b8f7ff288b4ff9127179217810033b797b1cece8))
* **operator:** let the operator create the database it was pointed at ([9dc4981](https://github.com/Bermos/Kitchen/commit/9dc49817a60acdae56f86ea347f0eaa05c279847))


### Documentation

* count the connection reconciler among the ones that exist ([99c6e93](https://github.com/Bermos/Kitchen/commit/99c6e935b6b3192631ba6a217325861b4eb2d702))
* stop calling the reconcilers stubs ([53dda81](https://github.com/Bermos/Kitchen/commit/53dda8102a94b4c75dbac5725d7eb3f48100c5cc))
* write down the telemetry the store actually holds now ([1277e63](https://github.com/Bermos/Kitchen/commit/1277e6317a432d17d84ec7f31a5192deccdc588d))

## [0.3.0](https://github.com/Bermos/Kitchen/compare/v0.2.0...v0.3.0) (2026-08-16)


### Features

* **api:** answer what is actually running, not only what was asked for ([2eb3999](https://github.com/Bermos/Kitchen/commit/2eb39996f03a4271af3d419dd823f97ca191e7bf))
* **api:** ask the logs a question instead of writing SQL ([6e3bddc](https://github.com/Bermos/Kitchen/commit/6e3bddc8a494b589269df0f892374154027fef0c))
* **api:** close the write gaps for projects, connections, builds and previews ([641e5a7](https://github.com/Bermos/Kitchen/commit/641e5a729f46018cb60b8a9efab9b4fb6d2938d7))
* **api:** expose the platform's own upgrades ([d78bb79](https://github.com/Bermos/Kitchen/commit/d78bb79c139a19869af5e785aa02368134ccae90))
* **api:** refuse a Kitchen in acme mode that cannot get a certificate ([b4d6a08](https://github.com/Bermos/Kitchen/commit/b4d6a08c6994fe19a5f26396a02dea3b506e1821)), closes [#31](https://github.com/Bermos/Kitchen/issues/31)
* **chart:** keep a JSON log line's own fields ([2337894](https://github.com/Bermos/Kitchen/commit/233789467adda5da08a0e50bf30a38f926e3dedf))
* idle environments down to zero pods with KEDA ([#83](https://github.com/Bermos/Kitchen/issues/83)) ([c44218d](https://github.com/Bermos/Kitchen/commit/c44218deee5dc907ac3b4e0a61d908795cf03a90))
* **operator:** let the platform upgrade its own helm release ([fbcf440](https://github.com/Bermos/Kitchen/commit/fbcf440c447b4a0ec8bd8d02d101f8d3bf07feca))
* **operator:** tear down everything a deleted project owns ([12673e8](https://github.com/Bermos/Kitchen/commit/12673e883cae2056902b52b4ba68205172f80929))
* **ui:** drive every platform write from the dashboard ([6be1789](https://github.com/Bermos/Kitchen/commit/6be1789c30b643784ba417e111e62da78e6a55c5))
* **ui:** log analytics in the observability view ([3dca7c8](https://github.com/Bermos/Kitchen/commit/3dca7c856f47f577835de5952b2562a1fd9130f5))
* **ui:** offer the platform's own upgrade from the settings page ([5920f3d](https://github.com/Bermos/Kitchen/commit/5920f3dc717e68abd8751a686a6a5d667845fc98))
* **ui:** renew the dashboard session instead of bouncing through the login ([4dbaeba](https://github.com/Bermos/Kitchen/commit/4dbaeba4590f9ea6dc803908599e3ae46532661b)), closes [#25](https://github.com/Bermos/Kitchen/issues/25)
* **ui:** show the workload, the objects behind it and the platform's status ([9863bc2](https://github.com/Bermos/Kitchen/commit/9863bc276e5198b646b352b1246616066d69689b))


### Bug fixes

* **api:** stop the traffic query shadowing the column it filters on ([bafc5e3](https://github.com/Bermos/Kitchen/commit/bafc5e34c687d917f6335411022c76c3df466030)), closes [#57](https://github.com/Bermos/Kitchen/issues/57)
* **chart:** classify collected logs by namespace, not by missing labels ([a0e124e](https://github.com/Bermos/Kitchen/commit/a0e124eddf37e9848ca308d53d70347358dff34c))
* **operator:** ask the pods why a component is short, not only the workload ([fdc9e6c](https://github.com/Bermos/Kitchen/commit/fdc9e6cf5e9e8d92c5c826bd717e9278efbd407e)), closes [#55](https://github.com/Bermos/Kitchen/issues/55)


### Documentation

* point the happy path away from kubectl ([b47ffe3](https://github.com/Bermos/Kitchen/commit/b47ffe371b62b4b860b3b3a041aa66da7f795e76))

## [0.2.0](https://github.com/Bermos/Kitchen/compare/v0.1.4...v0.2.0) (2026-08-15)


### Features

* **ui:** the dashboard's telemetry: events, metrics, flows and live logs ([ae8ac29](https://github.com/Bermos/Kitchen/commit/ae8ac29501430c96d12e81dcf45d13f420f9710e))
* **ui:** show the release the operator was built from ([c7644aa](https://github.com/Bermos/Kitchen/commit/c7644aa816c8f536da24b468235135eb383c814d))
* record how a release stopped being current ([526976d](https://github.com/Bermos/Kitchen/commit/526976dc650300668c0bb0170e7f823495f951d8))


### Bug fixes

* **ci:** baseline release-please on v0.1.4, the newest tag that exists ([0d1a1a6](https://github.com/Bermos/Kitchen/commit/0d1a1a6977f5098f97afb5b88df67a711915942c))
* **ci:** name the updater for Chart.yaml so its comments survive a release ([067a40a](https://github.com/Bermos/Kitchen/commit/067a40abee17fe22b605b912932c6145a8adeb81))
* size the log collector for catching up, not for idling ([ea18664](https://github.com/Bermos/Kitchen/commit/ea1866451a7ffdafef030d4ca6e714d8a0f76953))


### Build and dependencies

* move to Go 1.26, the current release ([821bf5f](https://github.com/Bermos/Kitchen/commit/821bf5f4a7cb6ac24723fdd32c29c3d397d114b0))


### Documentation

* write down the commit conventions and the release path ([85813a3](https://github.com/Bermos/Kitchen/commit/85813a3a6d945b5f192d52d3a96af7efb588d0de))
