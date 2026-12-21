<script setup lang="ts">
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api, type PlatformVolume } from "../lib/api";
import { compactCount, formatBytes, formatDurationSeconds, timeAgo } from "../lib/format";
import { useFreshness } from "../lib/freshness";
import { FLOWS_LOST_FIRING, flowsUnderReporting, formatFraction, VOLUME_FULL_FRACTION } from "../lib/platform";
import { useAsync, usePoll } from "../lib/useAsync";
import FillBar from "../components/FillBar.vue";
import GrowVolumeModal from "../components/GrowVolumeModal.vue";
import PageHeader from "../components/PageHeader.vue";
import StatusDot from "../components/StatusDot.vue";
import WrittenVolumesPanel from "../components/WrittenVolumesPanel.vue";

// Every volume the platform holds, what mounts it, and the health of the one
// database Kitchen runs itself.
//
// They are called volumes and not claims throughout, because `/claims` already
// means something else in this API — a ResourceClaim, the platform's own kind
// for a provisioned database — and two things called claims in one dashboard is
// one too many.
//
// Since #469 it also holds what used to be the Volumes screen — the storage
// somebody pointed the platform at so that a project could mount something
// older than the cluster. Two inventories of one subject, one of which was
// sitting in the developer's navigation; and this address was already the
// operator's and already emitted as evidence, so the merge is into an
// occupied address rather than a move into a free one.
//
// The store's fill comes from the same reading the `store.disk` rule fires on —
// the kubelet's stats for the store's own claim — so the bar on this screen and
// the finding on the problems list cannot disagree about how full it is. It is
// the whole disk rather than the store's own tables, and the two are shown
// separately: the volume filled with something else is exactly the case where
// the database's size said everything was fine (#531).
//
// And `flows` is here as well as on the ingest reading because losing rows
// before they are written and running out of disk to write them to are the same
// problem seen from two ends.

const route = useRoute();
/** Where `pvc.pending` and `pvc.filling` evidence lands. */
const namespace = computed(() => (route.query.namespace as string) || "");
const claim = computed(() => (route.query.claim as string) || "");

const { data, error, loading, refresh } = useAsync(() => api.platformStorage());
// How old this screen is, and the reader's hold on it: every fetch above
// reports into it and the header renders it.
const freshness = useFreshness();
usePoll(() => void refresh(), 60_000, () => true);

const volumes = computed(() => data.value?.items ?? []);
const usageMessage = computed(() => data.value?.usageMessage ?? "");
const store = computed(() => data.value?.store);
const flows = computed(() => data.value?.flows);
// What the registry prune pass last did. The registry's volume is a row in the
// table above; this is why it is the size it is, and the lever that moves it.
const registry = computed(() => data.value?.registry);
const registryTrouble = computed(
  () =>
    !!registry.value &&
    (!!registry.value.error ||
      (registry.value.missing?.length ?? 0) > 0 ||
      (registry.value.skipped?.length ?? 0) > 0),
);
// What the keeper beside the registry last said about its volume: whether
// the garbage collector is managing to throw away what the pass removed, and
// the reserve that lets it do so on a full volume.
const registryVolume = computed(() => registry.value?.volume);
// A failure the keeper already answered — it released the reserve for it —
// is recovering rather than failing: the collector's next run has the room.
const collectorFailing = computed(() => (registryVolume.value?.gc?.failing ?? []).filter((f) => !f.answered));
const collectorRecovering = computed(() => (registryVolume.value?.gc?.failing ?? []).filter((f) => f.answered));
const reserveTone = computed(() => {
  switch (registryVolume.value?.reserve?.state) {
    case "Held":
      return "success" as const;
    case "Released":
      return "warning" as const;
    default:
      return "neutral" as const;
  }
});

/** What the store's bar says in place of a fill it has not got. An external
 * store is a disk the platform does not own and has no business judging; a
 * volume of the platform's own that nothing measured is a gap, and the API says
 * which by sending a message with it. A store that could not answer for itself
 * has its own line above this one, so the bar says only what it adds. */
const storeUnmeasured = computed(() => {
  const health = store.value;
  if (!health) return "—";
  if (health.usageMessage) return health.usageMessage;
  if (!health.claim && !health.message) {
    return `${formatBytes(health.bytesOnDisk)} on a volume the platform does not own`;
  }
  if (health.message) return "and how full its disk is was not read either";
  return "how full this volume is was not read";
});

/** The ledger's verdict, decided where `ingest.flows-lost` decides it. A
 * handful of dropped events is a momentary buffer overrun that no total will
 * ever show; the counts below say what was lost either way, which is the point
 * of the panel — but only the rule's own threshold paints it amber. */
const underReporting = computed(() => flowsUnderReporting(flows.value));
const ledger = computed(() => {
  const loss = flows.value;
  if (!loss) return "";
  if (underReporting.value) return "Hubble reported dropping events — request counts under-report by an unknown amount.";
  if (loss.lossless) return "Nothing was reported lost in the follower's trailing window.";
  return `Something was lost, below the ${FLOWS_LOST_FIRING} events in a window the platform calls under-reporting: what survived is correct, and there are simply that many fewer rows than there were requests.`;
});

/** Whether the size this volume was asked to be is larger than the size it is,
 * which is the platform's half of the work. */
function growing(volume: PlatformVolume): boolean {
  const desired = volume.resize?.desired;
  if (!desired || volume.resize?.phase !== "Growing") return false;
  return desired !== (volume.capacity || volume.requested);
}

/** Whether the storage driver is still catching up: the claim asks for more
 * than it has been given. The row draws both numbers for exactly this case —
 * one of them is what an operator was promised and the other is what is
 * actually there, and a row showing one of them cannot say which. */
function resizing(volume: PlatformVolume): boolean {
  if (volume.resize?.phase !== "Resizing") return false;
  return Boolean(volume.requested && volume.capacity && volume.requested !== volume.capacity);
}

/** What the platform is doing about this volume's size, in one line, or nothing
 * where there is nothing to say. A volume at the size it was asked to be says
 * nothing at all: a row that reports agreement on every line is a row nobody
 * reads the exceptions out of. */
function resizeNote(volume: PlatformVolume): string {
  const resize = volume.resize;
  if (!resize) return "";
  if (resize.message) return resize.message;
  return resize.desired && (resize.phase === "Growing" || resize.phase === "Resizing")
    ? `growing to ${resize.desired}`
    : "";
}

function highlighted(volume: { namespace: string; name: string }): boolean {
  if (!claim.value) return false;
  return volume.name === claim.value && (!namespace.value || volume.namespace === namespace.value);
}
</script>

<template>
  <div class="space-y-6">
    <PageHeader :freshness="freshness" title="Storage" :breadcrumb="[{ label: 'Platform', to: '/platform' }, { label: 'Storage' }]">
      <template #description>
        Every volume on the platform and what mounts it, the storage somebody wrote for projects to mount, and the
        telemetry store's own disk.
      </template>
      <template #actions>
        <UButton
          icon="i-lucide-refresh-cw"
          color="neutral"
          variant="ghost"
          size="sm"
          :loading="loading"
          aria-label="Refresh"
          @click="refresh"
        />
      </template>
    </PageHeader>

    <UAlert v-if="error" color="error" variant="soft" icon="i-lucide-triangle-alert" :title="error" />

    <template v-else>
      <div class="grid grid-cols-2 sm:grid-cols-3 gap-3">
        <div class="rounded-md border border-default px-4 py-3">
          <p class="text-xs text-muted">Volumes</p>
          <p class="text-lg font-semibold text-highlighted tabular-nums mt-1">{{ data?.volumes ?? "—" }}</p>
        </div>
        <div class="rounded-md border px-4 py-3" :class="data?.unbound ? 'border-error/40 bg-error/5' : 'border-default'">
          <p class="text-xs text-muted">Unbound</p>
          <p class="text-lg font-semibold tabular-nums mt-1" :class="data?.unbound ? 'text-error' : 'text-highlighted'">
            {{ data?.unbound ?? "—" }}
          </p>
          <p class="text-[11px] text-dimmed mt-0.5">nothing that needs one can start</p>
        </div>
        <div
          class="rounded-md border px-4 py-3"
          :class="usageMessage ? 'border-default' : data?.filling ? 'border-warning/40 bg-warning/5' : 'border-default'"
        >
          <p class="text-xs text-muted">Filling</p>
          <p
            class="text-lg font-semibold tabular-nums mt-1"
            :class="usageMessage ? 'text-dimmed' : data?.filling ? 'text-warning' : 'text-highlighted'"
          >
            {{ usageMessage ? "unknown" : (data?.filling ?? "—") }}
          </p>
          <p class="text-[11px] text-dimmed mt-0.5">
            {{ usageMessage ? "how full each volume is was not read" : "past 85% used" }}
          </p>
        </div>
      </div>

      <!-- Nothing read the fill: a measured zero and an unmeasured one are
           different answers, and the tile above says which this is. -->
      <UAlert
        v-if="usageMessage"
        color="neutral"
        variant="soft"
        icon="i-lucide-eye-off"
        title="Volume fill is unknown"
        :description="usageMessage"
      />

      <div>
        <h2 class="text-sm font-medium text-highlighted mb-2">Volumes projects claimed</h2>
        <div class="rounded-md border border-default overflow-x-auto">
          <table class="w-full min-w-[48rem] text-sm">
            <thead>
              <tr class="text-left text-xs text-muted border-b border-default bg-muted">
                <th class="px-3 py-2 font-medium">Volume</th>
                <th class="px-3 py-2 font-medium">For</th>
                <th class="px-3 py-2 font-medium">Phase</th>
                <th class="px-3 py-2 font-medium">Class</th>
                <th class="px-3 py-2 font-medium text-right">Size</th>
                <th class="px-3 py-2 font-medium">Used</th>
                <th class="px-3 py-2 font-medium">Mounted by</th>
                <th class="px-3 py-2 font-medium"><span class="sr-only">Grow</span></th>
              </tr>
            </thead>
            <tbody>
              <tr v-if="!volumes.length">
                <td colspan="8" class="px-3 py-8 text-center text-muted">
                  {{ loading ? "Loading…" : "This platform holds no volumes." }}
                </td>
              </tr>
              <template v-for="volume in volumes" :key="`${volume.namespace}/${volume.name}`">
                <tr
                  class="border-b border-muted last:border-0"
                  :class="[
                    volume.bound ? 'hover:bg-elevated/40' : 'bg-error/5',
                    highlighted(volume) ? 'ring-1 ring-inset ring-primary/40' : '',
                  ]"
                >
                  <td class="px-3 py-2">
                    <span class="inline-flex items-center gap-2">
                      <StatusDot :tone="volume.bound ? 'success' : 'error'" />
                      <span class="font-mono text-xs text-highlighted break-all">{{ volume.name }}</span>
                    </span>
                    <p class="text-[11px] text-dimmed pl-3.5">{{ volume.namespace }}</p>
                  </td>
                  <td class="px-3 py-2 text-xs">
                    <RouterLink
                      v-if="volume.project"
                      :to="{ name: 'project', params: { name: volume.project } }"
                      class="text-primary hover:underline"
                      >{{ volume.project }}</RouterLink
                    >
                    <span v-else class="text-dimmed">the platform</span>
                  </td>
                  <td class="px-3 py-2 text-xs" :class="volume.bound ? 'text-toned' : 'text-error'">
                    {{ volume.phase }}
                  </td>
                  <td class="px-3 py-2 font-mono text-xs text-dimmed">{{ volume.storageClass || "—" }}</td>
                  <td class="px-3 py-2 text-right font-mono text-xs tabular-nums text-toned">
                    {{ volume.capacity || volume.requested || "—" }}
                    <!-- The size it was asked to be, drawn only while it differs from the size it is. -->
                    <!-- A volume being grown is the platform working, not a
                         caution: docs/UI.md gives a working state neither
                         colour, and the API classifies the finding as
                         information for the same reason. -->
                    <p v-if="resizing(volume)" class="text-[11px] text-muted">
                      {{ volume.requested }} asked of the driver
                    </p>
                    <p v-else-if="growing(volume)" class="text-[11px] text-muted">&rarr; {{ volume.resize?.desired }}</p>
                    <p v-else-if="volume.expandable === false" class="text-[11px] text-dimmed">fixed size</p>
                  </td>
                  <td class="px-3 py-2">
                    <FillBar
                      :fraction="volume.usage?.usedFraction ?? null"
                      :caption="volume.usage ? formatBytes(volume.usage.usedBytes) : undefined"
                      :unmeasured="usageMessage || '—'"
                    />
                  </td>
                  <td class="px-3 py-2 font-mono text-[11px] text-dimmed break-all">
                    {{ (volume.pods ?? []).join(", ") || "nothing" }}
                  </td>
                  <td class="px-3 py-2 text-right">
                    <!-- Only the platform's own volumes: a project's claim is not one this platform grows,
                         and a button whose Save is always a refusal is a screen that lies. -->
                    <GrowVolumeModal v-if="volume.resize" :volume="volume" @grown="refresh" />
                  </td>
                </tr>
                <tr v-if="volume.message" :key="`${volume.namespace}/${volume.name}-message`" class="border-b border-muted last:border-0">
                  <td colspan="8" class="px-3 pb-2.5 text-xs" :class="volume.bound ? 'text-muted' : 'text-error'">
                    {{ volume.message }}
                  </td>
                </tr>
                <tr
                  v-if="resizeNote(volume)"
                  :key="`${volume.namespace}/${volume.name}-resize`"
                  class="border-b border-muted last:border-0"
                >
                  <td
                    colspan="8"
                    class="px-3 pb-2.5 text-xs"
                    :class="volume.resize?.phase === 'Blocked' ? 'text-warning' : 'text-muted'"
                  >
                    {{ resizeNote(volume) }}
                  </td>
                </tr>
              </template>
            </tbody>
          </table>
        </div>
      </div>

      <!-- What was the Volumes screen: storage that existed before the
           cluster did, written so a project can bind it. -->
      <WrittenVolumesPanel />

      <div class="grid gap-4 lg:grid-cols-2">
        <div>
          <h2 class="text-sm font-medium text-highlighted mb-2">The telemetry store</h2>
          <div class="rounded-md border border-default px-4 py-3 space-y-2">
            <!-- The store's own reading and its disk's fail apart: the fill
                 comes from the kubelet, so a store that cannot answer for
                 itself has not stopped anyone measuring its volume, and a full
                 disk is the thing worth saying while it is unreachable. -->
            <p v-if="store?.message" class="text-xs text-warning">{{ store.message }}</p>
            <template v-if="store">
              <!-- Two numbers, and they answer two questions. The bar is how
                   full the disk is, which is everything written to it; the
                   telemetry's own size below is how much of that is ours, and
                   the one retention governs. -->
              <FillBar
                :fraction="store.usage?.usedFraction ?? null"
                :caption="
                  store.usage
                    ? `${formatBytes(store.usage.usedBytes)} of ${formatBytes(store.usage.capacityBytes)} used`
                    : undefined
                "
                :unmeasured="storeUnmeasured"
                width="w-40"
              />
              <div class="grid grid-cols-2 gap-3 text-xs pt-1">
                <!-- Both of these are the store's own account of itself, and
                     are left out rather than shown as zero when it could not
                     give one. -->
                <div v-if="!store.message">
                  <p class="text-[11px] text-muted">Telemetry on it</p>
                  <p class="font-mono text-toned">{{ formatBytes(store.bytesOnDisk) }}</p>
                </div>
                <div v-if="!store.message">
                  <p class="text-[11px] text-muted">Ingest</p>
                  <p class="font-mono" :class="store.rowsPerSecond > 0 ? 'text-toned' : 'text-warning'">
                    {{ store.rowsPerSecond.toFixed(store.rowsPerSecond < 10 ? 1 : 0) }} rows/s
                  </p>
                </div>
                <div>
                  <p class="text-[11px] text-muted">Longest retention</p>
                  <p class="font-mono text-toned">
                    {{ store.retentionDays ? `${store.retentionDays} days` : "—" }}
                  </p>
                </div>
                <div>
                  <p class="text-[11px] text-muted">Volume</p>
                  <p class="font-mono text-toned break-all">{{ store.claim || "external" }}</p>
                </div>
              </div>
              <p v-if="!store.message" class="text-[11px] text-dimmed">
                The bar is the whole disk, as the kubelet measures it; the telemetry is what the store's own tables
                occupy, and it is the part retention governs — the horizon past which the store deliberately holds
                nothing. The rest of the disk belongs to whatever else writes there.
              </p>
            </template>
            <p v-else class="text-xs text-muted">{{ loading ? "Loading…" : "No telemetry store on this installation." }}</p>
          </div>
        </div>

        <div>
          <h2 class="text-sm font-medium text-highlighted mb-2">What the flow stream lost</h2>
          <div class="rounded-md border px-4 py-3" :class="underReporting ? 'border-warning/40 bg-warning/5' : 'border-default'">
            <template v-if="flows">
              <p class="text-xs flex items-center gap-2" :class="underReporting ? 'text-warning' : 'text-muted'">
                <StatusDot :tone="underReporting ? 'warning' : 'success'" />
                <span>{{ ledger }}</span>
              </p>
              <div class="grid grid-cols-2 sm:grid-cols-3 gap-3 text-xs mt-2">
                <div>
                  <p class="text-[11px] text-muted">Events lost</p>
                  <!-- Amber at the rule's own number, not at the first event:
                       the count is worth reading at any size, and worth acting
                       on only where the problems list agrees. -->
                  <p class="font-mono" :class="flows.events >= FLOWS_LOST_FIRING ? 'text-warning' : 'text-toned'">
                    {{ compactCount(flows.events) }}
                  </p>
                </div>
                <div>
                  <p class="text-[11px] text-muted">Notices</p>
                  <p class="font-mono text-toned">{{ compactCount(flows.notices) }}</p>
                </div>
                <div>
                  <p class="text-[11px] text-muted">Reconnects</p>
                  <p class="font-mono" :class="flows.reconnects ? 'text-warning' : 'text-toned'">
                    {{ compactCount(flows.reconnects) }}
                  </p>
                </div>
              </div>
              <p class="text-[11px] text-dimmed mt-2">
                Counted over the last {{ formatDurationSeconds(flows.windowSeconds) }}<template v-if="flows.latest"
                  >, most recently {{ timeAgo(flows.latest) }}</template
                >. The follower runs on the leader alone, so a replica that never followed reports no loss because it
                did no following.
              </p>
            </template>
            <p v-else class="text-xs text-muted">
              No flow follower is running on the replica that answered, so there is no loss ledger to show.
            </p>
          </div>
        </div>
      </div>

      <div v-if="registry">
        <h2 class="text-sm font-medium text-highlighted mb-2">What the registry keeps</h2>
        <div
          class="rounded-md border px-4 py-3 space-y-2"
          :class="registryTrouble ? 'border-warning/40 bg-warning/5' : 'border-default'"
        >
          <p v-if="!registry.enabled" class="text-xs text-warning flex items-center gap-2">
            <StatusDot tone="warning" />
            <span>Pruning is off, so the registry keeps every image it is ever given and grows by one per build.</span>
          </p>
          <p v-if="registry.enabled && registry.error" class="text-xs text-warning flex items-start gap-2">
            <StatusDot tone="warning" class="mt-1" />
            <span>
              The latest pass<template v-if="registry.lastAttempt"> ({{ timeAgo(registry.lastAttempt) }})</template> did
              not complete, so nothing was removed and the registry grows by every build until one does:
              {{ registry.error }}
            </span>
          </p>
          <template v-if="registry.enabled && registry.lastPass">
            <p class="text-xs flex items-center gap-2" :class="registryTrouble ? 'text-warning' : 'text-muted'">
              <StatusDot :tone="registryTrouble ? 'warning' : 'success'" />
              <span>{{ registry.message }}</span>
            </p>
            <div class="grid grid-cols-2 sm:grid-cols-4 gap-3 text-xs">
              <div>
                <p class="text-[11px] text-muted">Repositories</p>
                <p class="font-mono text-toned">{{ compactCount(registry.repositories) }}</p>
              </div>
              <div>
                <p class="text-[11px] text-muted">Tags kept</p>
                <p class="font-mono text-toned">{{ compactCount(registry.kept) }}</p>
              </div>
              <div>
                <p class="text-[11px] text-muted">Removed last pass</p>
                <p class="font-mono text-toned">{{ compactCount(registry.removed) }}</p>
              </div>
              <div>
                <p class="text-[11px] text-muted">Releases kept per project</p>
                <p class="font-mono text-toned">{{ registry.releaseRetention || "all" }}</p>
              </div>
            </div>
            <div v-if="registry.missing?.length" class="text-xs space-y-1 pt-1">
              <p class="text-warning">Images a release references that the registry no longer holds:</p>
              <ul class="space-y-1">
                <li v-for="image in registry.missing" :key="`${image.release}/${image.image}`" class="pl-3.5">
                  <RouterLink
                    :to="{ name: 'project', params: { name: image.project } }"
                    class="text-primary hover:underline"
                    >{{ image.project }}</RouterLink
                  >
                  <span class="text-muted"> · {{ image.release }}</span>
                  <span v-if="image.environments?.length" class="text-warning">
                    · running in {{ image.environments.join(", ") }}</span
                  >
                  <p class="font-mono text-[11px] text-dimmed break-all">{{ image.image }}</p>
                </li>
              </ul>
            </div>
            <div v-if="registry.skipped?.length" class="text-xs space-y-1 pt-1">
              <p class="text-warning">Repositories the pass could not finish:</p>
              <ul class="space-y-1">
                <li v-for="skip in registry.skipped" :key="skip.repository" class="pl-3.5">
                  <span class="font-mono">{{ skip.repository }}</span>
                  <span class="text-muted"> — {{ skip.reason }}</span>
                </li>
              </ul>
            </div>
            <p class="text-[11px] text-dimmed">
              Last completed pass {{ timeAgo(registry.lastPass) }}. The registry keeps every image a release references, every
              image a build in progress is pushing, each project's current build cache and the attestations of all of
              them; every other tag is removed and its space reclaimed within the hour. A release is kept while an
              environment runs it or while it is among the newest of its project, so the number of releases kept is how
              much the registry holds — it is
              <RouterLink :to="{ name: 'platform-settings' }" class="text-primary hover:underline"
                >a build setting</RouterLink
              >.
            </p>
          </template>
          <p v-else-if="registry.enabled && !registry.error" class="text-xs text-muted">
            The registry has not been pruned since the platform started.
          </p>
        </div>
      </div>

      <div v-if="registryVolume">
        <h2 class="text-sm font-medium text-highlighted mb-2">Whether the registry can clean up</h2>
        <div
          class="rounded-md border px-4 py-3 space-y-2"
          :class="collectorFailing.length ? 'border-error/40 bg-error/5' : 'border-default'"
        >
          <p v-if="registryVolume.error" class="text-xs text-warning flex items-start gap-2">
            <StatusDot tone="warning" class="mt-1" />
            <span>
              The keeper beside the registry did not answer, so this is what it said
              <template v-if="registryVolume.observedAt">{{ timeAgo(registryVolume.observedAt) }}</template>
              <template v-else>before</template>: {{ registryVolume.error }}
            </span>
          </p>
          <template v-if="registryVolume.gc">
            <p v-if="!registryVolume.gc.enabled" class="text-xs text-warning flex items-center gap-2">
              <StatusDot tone="warning" />
              <span>The garbage collector is off, so nothing the pass removes is ever reclaimed.</span>
            </p>
            <template v-else-if="collectorFailing.length || collectorRecovering.length">
              <p v-if="collectorFailing.length" class="text-xs text-error flex items-start gap-2">
                <StatusDot tone="error" class="mt-1" />
                <span>
                  The garbage collector failed for
                  <span class="font-mono">{{ collectorFailing.map((f) => f.repository).join(", ") }}</span>, so what
                  was removed from them still takes room: {{ registryVolume.gc.lastError }}
                </span>
              </p>
              <p v-if="collectorRecovering.length" class="text-xs text-warning flex items-start gap-2">
                <StatusDot tone="warning" class="mt-1" />
                <span>
                  Recovering: the garbage collector ran out of room for
                  <span class="font-mono">{{ collectorRecovering.map((f) => f.repository).join(", ") }}</span>
                  {{ timeAgo(collectorRecovering[0].at) }}, and the reserve was released for it, so its next run has
                  the space.
                </span>
              </p>
            </template>
            <p v-else-if="registryVolume.gc.lastSuccess" class="text-xs text-muted flex items-center gap-2">
              <StatusDot tone="success" />
              <span>The garbage collector last completed {{ timeAgo(registryVolume.gc.lastSuccess) }}.</span>
            </p>
            <p v-else class="text-xs text-muted flex items-center gap-2">
              <StatusDot tone="neutral" />
              <span>The garbage collector has not finished a run since the registry started.</span>
            </p>
          </template>
          <p v-if="registryVolume.reserve" class="text-xs flex items-start gap-2"
            :class="reserveTone === 'warning' ? 'text-warning' : 'text-muted'">
            <StatusDot :tone="reserveTone" class="mt-1" />
            <span v-if="registryVolume.reserve.state === 'Held'">
              A reserve of <span class="font-mono">{{ formatBytes(registryVolume.reserve.size) }}</span> is held on the
              volume, and released the moment the garbage collector runs out of room — not before, so that it is the
              collector that gets the space and not the next push.
            </span>
            <span v-else-if="registryVolume.reserve.state === 'Released'">
              The reserve was released<template v-if="registryVolume.reserve.releasedAt">
                {{ timeAgo(registryVolume.reserve.releasedAt) }}</template
              >: {{ registryVolume.reserve.reason }}. It is put back once
              <span class="font-mono">{{
                formatBytes(registryVolume.reserve.size + registryVolume.reserve.floor)
              }}</span>
              are free.
            </span>
            <span v-else-if="registryVolume.reserve.state === 'Waiting'">
              No reserve yet: {{ registryVolume.reserve.reason }}.
            </span>
            <span v-else>
              No reserve is kept on the registry's volume — {{ registryVolume.reserve.reason }} — so a volume that
              fills completely cannot collect its garbage by itself.
            </span>
          </p>
          <p v-if="registryVolume.reserve?.error" class="text-xs text-warning pl-3.5">
            {{ registryVolume.reserve.error }}
          </p>
          <div v-if="registryVolume.largest?.length" class="text-xs space-y-1 pt-1">
            <p class="text-muted">
              Largest repositories<template v-if="registryVolume.largestMeasuredAt">
                — measured {{ timeAgo(registryVolume.largestMeasuredAt) }}</template
              >:
            </p>
            <ul class="space-y-0.5">
              <li v-for="repository in registryVolume.largest" :key="repository.repository" class="pl-3.5 flex gap-3">
                <span class="font-mono text-toned w-20 shrink-0 text-right">{{ formatBytes(repository.bytes) }}</span>
                <span class="font-mono">{{ repository.repository }}</span>
              </li>
            </ul>
          </div>
          <p class="text-[11px] text-dimmed">
            Removing a tag frees nothing by itself: the registry's garbage collector reclaims the space, and it needs a
            little free space to do so. The reserve is what it gets when there is none. A repository's size counts what
            is tagged, what waits to be collected and what never finished uploading, and a layer several repositories
            share is counted in each of them, so the sizes can add up to more than the volume holds; a large layer that
            changes on every build is the usual reason one is big.
          </p>
        </div>
      </div>

      <p class="text-[11px] text-dimmed leading-relaxed">
        An unbound volume names its own suspect: a claim Pending with no storage class is waiting for the cluster's
        default, and a cluster without one is the first-install hang the prerequisites warn about. A volume counts as
        full at {{ formatFraction(VOLUME_FULL_FRACTION) }}, where its bar turns red — the threshold the
        <span class="font-mono">pvc.filling</span> and <span class="font-mono">store.disk</span> rules fire on. The
        platform's own volumes are warned about from where the bar turns amber, by
        <span class="font-mono">platform.volume-filling</span>, because they fill in bursts the size of what is being
        written — an image push stages every layer at once — so a bar that has just changed colour and a finding on the
        problems list are the same number. Growing one of the platform's own volumes expands it and rewrites the
        declaration behind it, which is why the platform does it rather than the chart; a volume whose storage allows no
        expansion is fixed at the size it was made, and says so.
      </p>
    </template>
  </div>
</template>
