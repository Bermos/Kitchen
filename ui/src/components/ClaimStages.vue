<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { api, type Claim, type ClaimStage } from "../lib/api";
import { claimResource, claimStageSentence, stageIsNotBackedUp } from "../lib/claims";
import { callerFor } from "../lib/me";
import { may } from "../lib/policy";

// What the stages of a project read from one claim, and the two decisions
// about it: whether a stage shares production's resource, and destroying one
// it had of its own.
//
// The same rows are on the claim in the project's settings, for every stage,
// and on a stage's own page, for that stage alone.

const props = defineProps<{
  claim: Claim;
  /** The caller's role on the claim's project. */
  role?: string;
  /** Only this stage, and without repeating its name. */
  environment?: string;
}>();
const emit = defineEmits<{ changed: [] }>();

const toast = useToast();
const caller = computed(() => callerFor(props.role, props.claim.project));
const mayShare = computed(() => may("PUT /api/v1/claims/{name}/stages/{environment}", caller.value));
const mayDelete = computed(() => may("DELETE /api/v1/claims/{name}/stages/{environment}", caller.value));

const stages = computed(() =>
  (props.claim.stages ?? []).filter((stage) => !props.environment || stage.environment === props.environment),
);
const resource = computed(() => claimResource(props.claim));

type Act = "share" | "separate" | "delete";
const asked = ref<{ act: Act; stage: ClaimStage } | null>(null);
const confirmation = ref("");
const working = ref(false);
watch(asked, () => {
  confirmation.value = "";
});

/** A volume over storage that already existed is one volume for everybody:
 * there is no second one to make, so a stage off it reads and cannot write. */
const readOnly = computed(() => !!props.claim.volume?.bound);
const separateLabel = computed(() => (readOnly.value ? "Make it read-only" : "Give it its own"));

const title = computed(() => {
  const stage = asked.value?.stage.environment;
  switch (asked.value?.act) {
    case "share":
      return `Have ${stage} share production's ${resource.value}?`;
    case "separate":
      if (readOnly.value) return `Stop ${stage} writing to production's ${resource.value}?`;
      return `Give ${stage} its own ${resource.value}?`;
    default:
      return `Delete the ${resource.value} ${stage} had of its own?`;
  }
});
const description = computed(() => {
  const stage = asked.value?.stage;
  switch (asked.value?.act) {
    case "share":
      return (
        `${stage?.environment} restarts on production's ${resource.value}, and what it writes lands in production's data.` +
        (stage?.hasOwn ? " The one it has of its own is kept." : "")
      );
    case "separate":
      if (readOnly.value)
        return `${stage?.environment} restarts with the volume mounted read-only, or without it where only one pod can attach it.`;
      return stage?.hasOwn
        ? `${stage.environment} restarts on the ${resource.value} it had before, as it left it.`
        : `It starts empty: nothing is copied from production. ${stage?.environment} keeps reading production's until the new one is ready, then restarts on it.`;
    default:
      return `The ${resource.value} ${stage?.instanceName ?? ""} and its data are destroyed, and there is no undo. Production's is not touched.`;
  }
});
const label = computed(() => {
  switch (asked.value?.act) {
    case "share":
      return "Share production's";
    case "separate":
      return separateLabel.value;
    default:
      return `Delete ${resource.value} and data`;
  }
});
const ready = computed(
  () => asked.value?.act !== "delete" || confirmation.value === asked.value.stage.environment,
);

async function carryOut() {
  if (!asked.value || !ready.value || working.value) return;
  const { act, stage } = asked.value;
  working.value = true;
  try {
    if (act === "delete") await api.deleteClaimStage(props.claim.name, stage.environment);
    else await api.shareClaimWithStage(props.claim.name, stage.environment, act === "share");
    asked.value = null;
    emit("changed");
  } catch (err) {
    toast.add({
      title: "Nothing changed",
      description: err instanceof Error ? err.message : String(err),
      color: "error",
    });
  } finally {
    working.value = false;
  }
}
</script>

<template>
  <div class="space-y-1 text-xs">
    <div v-for="stage in stages" :key="stage.environment" class="flex items-center justify-between gap-4">
      <p class="text-muted">
        <template v-if="environment">This stage</template>
        <span v-else class="font-mono text-toned">{{ stage.environment }}</span>
        {{ " " }}<span>{{ claimStageSentence(claim, stage) }}.</span>
        <span v-if="stage.message" class="text-warning"> {{ stage.message }}</span>
        <span v-if="stage.shared && stage.hasOwn">
          The {{ resource }} it had of its own (<span class="font-mono">{{ stage.instanceName }}</span>) is kept.
        </span>
        <span v-if="stageIsNotBackedUp(claim, stage)"> A stage's own {{ resource }} is not backed up.</span>
      </p>
      <div class="flex gap-3 shrink-0">
        <template v-if="mayShare && !stage.removed">
          <UButton
            v-if="stage.shared"
            color="neutral"
            variant="link"
            size="xs"
            class="px-0"
            @click="asked = { act: 'separate', stage }"
          >
            {{ separateLabel }}
          </UButton>
          <UButton
            v-else
            color="neutral"
            variant="link"
            size="xs"
            class="px-0"
            @click="asked = { act: 'share', stage }"
          >
            Share production's
          </UButton>
        </template>
        <UButton
          v-if="mayDelete && stage.hasOwn && (stage.shared || stage.removed)"
          color="error"
          variant="link"
          size="xs"
          class="px-0"
          @click="asked = { act: 'delete', stage }"
        >
          Delete its own
        </UButton>
      </div>
    </div>

    <UModal
      :open="asked !== null"
      :title="title"
      :description="description"
      @update:open="(open: boolean) => { if (!open) asked = null; }"
    >
      <template v-if="asked?.act === 'delete'" #body>
        <UInput
          v-model="confirmation"
          :placeholder="`Type ${asked.stage.environment} to confirm`"
          class="w-full font-mono"
        />
      </template>
      <template #footer>
        <div class="flex justify-end gap-2 w-full">
          <UButton color="neutral" variant="subtle" @click="asked = null">Cancel</UButton>
          <UButton
            :color="asked?.act === 'delete' ? 'error' : 'primary'"
            :disabled="!ready"
            :loading="working"
            @click="carryOut"
          >
            {{ label }}
          </UButton>
        </div>
      </template>
    </UModal>
  </div>
</template>
