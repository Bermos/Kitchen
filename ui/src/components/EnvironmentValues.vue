<script setup lang="ts">
import { computed, ref } from "vue";
import { api, type ProjectSecret } from "../lib/api";
import { environmentProblem, type EnvironmentDraft, newEnvironmentEdit } from "../lib/envvars";

// What one variable is in the environments that read something else, as rows
// under it. Every row is a name and a source; the source is a literal, one of
// the project's secrets or a claim's binding, and a stored one is replaced
// rather than edited, like the variable's own value.

const props = defineProps<{
  project: string;
  editable: boolean;
  /** The variable was renamed, so a stored literal has been left behind. */
  moved: boolean;
  environments: string[];
  claims: string[];
}>();
const rows = defineModel<EnvironmentDraft[]>({ required: true });

const kinds = [
  { label: "Value", value: "value" },
  { label: "Secret", value: "secret" },
  { label: "Claim", value: "claim" },
];

const free = computed(() => props.environments.filter((name) => !rows.value.some((row) => row.name === name)));
const choices = (row: EnvironmentDraft) => (row.name ? [row.name, ...free.value] : free.value);

// The project's secrets are read when somebody first picks that source: most
// visits to this screen never do.
const secrets = ref<ProjectSecret[]>();
const secretsError = ref("");
async function loadSecrets() {
  if (secrets.value) return;
  secretsError.value = "";
  try {
    secrets.value = await api.projectSecrets(props.project);
  } catch (err) {
    secretsError.value = err instanceof Error ? err.message : String(err);
  }
}
const secretNames = computed(() => (secrets.value ?? []).map((secret) => secret.name));
function pickSecret(row: EnvironmentDraft, name: string) {
  if (row.edit) row.edit.secret = secrets.value?.find((secret) => secret.name === name)?.reference;
}
function pickKind(row: EnvironmentDraft) {
  if (row.edit?.kind === "secret") void loadSecrets();
}

function add() {
  rows.value = [
    ...rows.value,
    { name: free.value.length === 1 ? free.value[0] : "", set: false, stored: false, edit: newEnvironmentEdit() },
  ];
}
function remove(index: number) {
  rows.value = rows.value.filter((_, at) => at !== index);
}

function stored(row: EnvironmentDraft): string {
  if (row.fromSecret) return `secret ${row.fromSecret.name}/${row.fromSecret.key}`;
  if (row.fromClaim) return `claim ${row.fromClaim.name}/${row.fromClaim.key}`;
  if (row.set && props.moved) return "renamed — set again";
  return row.set ? "•••• set" : "empty";
}
</script>

<template>
  <div v-if="rows.length || (editable && free.length)" class="space-y-2 pl-4">
    <div v-for="(row, index) in rows" :key="index" class="flex items-start gap-2 flex-wrap">
      <span class="text-xs text-muted pt-2">in</span>
      <p v-if="row.stored" class="font-mono text-sm text-highlighted min-h-8 pt-1.5 break-all">{{ row.name }}</p>
      <USelect
        v-else
        v-model="row.name"
        :items="choices(row)"
        placeholder="environment"
        aria-label="Environment"
        class="w-52 font-mono"
      />
      <template v-if="row.edit">
        <USelect
          v-model="row.edit.kind"
          :items="kinds"
          aria-label="Where the value comes from"
          class="w-28"
          @update:model-value="pickKind(row)"
        />
        <UInput
          v-if="row.edit.kind === 'value'"
          v-model="row.edit.value"
          placeholder="value"
          autocomplete="off"
          class="flex-1 min-w-40 font-mono"
        />
        <USelect
          v-else-if="row.edit.kind === 'secret'"
          :model-value="secrets?.find((secret) => secret.reference.key === row.edit?.secret?.key)?.name"
          :items="secretNames"
          :placeholder="secrets && !secrets.length ? 'no secrets yet' : 'secret'"
          aria-label="Secret"
          class="flex-1 min-w-40 font-mono"
          @update:model-value="pickSecret(row, $event as string)"
        />
        <template v-else>
          <USelect
            v-model="row.edit.claim"
            :items="claims"
            :placeholder="claims.length ? 'claim' : 'no claims yet'"
            aria-label="Claim"
            class="flex-1 min-w-40 font-mono"
          />
          <UInput v-model="row.edit.key" placeholder="key" aria-label="Key" autocomplete="off" class="w-28 font-mono" />
        </template>
      </template>
      <p
        v-else-if="row.shown !== undefined && !moved"
        class="flex-1 min-w-40 font-mono text-sm text-toned min-h-8 pt-1.5 break-all"
      >
        {{ row.shown }}
      </p>
      <UBadge
        v-else
        :color="moved && row.set ? 'warning' : 'neutral'"
        variant="subtle"
        size="sm"
        class="font-mono mt-1.5"
      >
        {{ stored(row) }}
      </UBadge>
      <template v-if="editable">
        <UButton
          v-if="row.stored"
          color="neutral"
          variant="link"
          size="xs"
          class="px-0 mt-1.5"
          @click="row.edit = row.edit ? undefined : newEnvironmentEdit()"
        >
          {{ row.edit ? "Keep" : "Replace" }}
        </UButton>
        <UButton
          color="neutral"
          variant="ghost"
          size="xs"
          icon="i-lucide-x"
          :aria-label="`Remove the value for ${row.name || 'this environment'}`"
          class="mt-1"
          @click="remove(index)"
        />
      </template>
      <p v-if="environmentProblem(row)" class="w-full text-xs text-muted">{{ environmentProblem(row) }}.</p>
      <p v-if="row.edit?.kind === 'secret' && secretsError" class="w-full text-xs text-error">{{ secretsError }}</p>
    </div>
    <UButton
      v-if="editable && free.length"
      color="neutral"
      variant="link"
      size="xs"
      icon="i-lucide-plus"
      class="px-0"
      @click="add"
    >
      Different in one environment
    </UButton>
  </div>
</template>
