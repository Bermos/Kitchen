import type { EnvironmentEnvVarWrite, EnvVar, EnvVarWrite, KeyRef } from "./api";

// The settings form's side of an environment variable.
//
// The project read reports whether a variable has a value, never what it is,
// so the form does not prefill one: a stored value reads as "•••• set" and
// replacing it means typing the new one, the same shape rotating a
// connection's credential takes. Revealing a value is a second, deliberate
// read of a route of its own (#598) — `shown` is what it fills in, and it is
// not a draft, because nothing the form sends is derived from it.

/** What one environment is being given instead, while it is being typed. A
 * claim is picked and its key typed; a secret is picked whole, by the
 * reference the platform answers for it. */
export interface EnvironmentEdit {
  kind: "value" | "secret" | "claim";
  value: string;
  secret?: KeyRef;
  claim: string;
  key: string;
}

/** A variable's own entry for one environment. `edit` is the replacement being
 * typed, and its absence is "leave the stored one alone". */
export interface EnvironmentDraft {
  name: string;
  set: boolean;
  fromSecret?: KeyRef;
  fromClaim?: KeyRef;
  /** Whether the platform holds this entry, or the form has just added it. */
  stored: boolean;
  edit?: EnvironmentEdit;
  shown?: string;
}

/** One variable as the form holds it. `value` and `previewValue` are the
 * replacements being typed — `undefined` is "leave the stored one alone",
 * which is what the PATCH says by leaving the field out. */
export interface EnvVarDraft {
  name: string;
  set: boolean;
  previewSet: boolean;
  fromSecret?: KeyRef;
  fromClaim?: KeyRef;
  value?: string;
  previewValue?: string;
  /** The name the stored value is filed under, for a variable read back from
   * the API. Absent on one the form has just added. */
  storedAs?: string;
  /** What the platform holds, once somebody has asked to see it. It is drawn
   * and never sent: a value the form was shown is still not a value it edits,
   * so replacing one means typing the new one, exactly as before. */
  shown?: { value?: string; previewValue?: string };
  environments: EnvironmentDraft[];
  /** How many entries the platform holds, which is how a removed one is
   * noticed. */
  storedEnvironments: number;
}

/** The project's variables as drafts: presence carried over, nothing typed. */
export function envVarDrafts(env: EnvVar[] | undefined): EnvVarDraft[] {
  return (env ?? []).map((v) => ({
    name: v.name,
    set: Boolean(v.set),
    previewSet: Boolean(v.previewSet),
    fromSecret: v.fromSecret,
    fromClaim: v.fromClaim,
    value: undefined,
    previewValue: undefined,
    storedAs: v.name,
    environments: (v.environments ?? []).map((own) => ({
      name: own.name,
      set: Boolean(own.set),
      fromSecret: own.fromSecret,
      fromClaim: own.fromClaim,
      stored: true,
    })),
    storedEnvironments: v.environments?.length ?? 0,
  }));
}

/** Put the values route's answer onto the drafts already on screen, by name.
 *
 * It is an overlay rather than a reload: somebody may be mid-edit, and a
 * revealed value must not type over what they were writing. A variable the
 * answer does not mention keeps what it had — a reference-backed one is
 * answered with no literal, which is the platform declining to resolve it and
 * not a value of empty. */
export function withShownValues(drafts: EnvVarDraft[], env: EnvVar[]): EnvVarDraft[] {
  const answered = new Map(env.map((v) => [v.name, v]));
  return drafts.map((draft) => {
    const found = draft.storedAs === undefined ? undefined : answered.get(draft.storedAs);
    if (!found) return draft;
    const literals = new Map((found.environments ?? []).map((own) => [own.name, own.value]));
    const environments = draft.environments.map((own) =>
      own.stored && own.set ? { ...own, shown: literals.get(own.name) } : own,
    );
    if (found.fromSecret || found.fromClaim) return { ...draft, environments };
    return { ...draft, environments, shown: { value: found.value, previewValue: found.previewValue } };
  });
}

/** Take every revealed value back off the screen. */
export function withoutShownValues(drafts: EnvVarDraft[]): EnvVarDraft[] {
  return drafts.map(({ shown: _shown, ...draft }) => ({
    ...draft,
    environments: draft.environments.map(({ shown: _own, ...own }) => own),
  }));
}

/** Whether a variable has been renamed away from the name its value is stored
 * under. Values are kept by name, so a rename does not carry one along — and
 * since the form cannot copy a value it was never shown, the only honest thing
 * it can do is say so and ask for it again. */
export function renamed(draft: EnvVarDraft): boolean {
  return draft.storedAs !== undefined && draft.name.trim() !== draft.storedAs;
}

/** A variable the "Add variable" button just made: it replaces nothing, so its
 * value field is open from the start. */
export function newEnvVarDraft(): EnvVarDraft {
  return { name: "", set: false, previewSet: false, value: "", previewValue: undefined, environments: [], storedEnvironments: 0 };
}

/** An entry for one environment, open and empty. */
export function newEnvironmentEdit(): EnvironmentEdit {
  return { kind: "value", value: "", claim: "", key: "url" };
}

/** What stands between an entry and being saved, or nothing. An empty literal
 * is not one: it is a value somebody may mean. */
export function environmentProblem(draft: EnvironmentDraft): string {
  if (!draft.name) return "Choose an environment";
  if (draft.edit?.kind === "secret" && !draft.edit.secret) return "Choose a secret";
  if (draft.edit?.kind === "claim" && (!draft.edit.claim || !draft.edit.key.trim())) return "Choose a claim and a key";
  return "";
}

function environmentWrite(draft: EnvironmentDraft, moved: boolean): EnvironmentEnvVarWrite {
  const { name, edit } = draft;
  if (edit?.kind === "secret") return { name, fromSecret: edit.secret };
  if (edit?.kind === "claim") return { name, fromClaim: { name: edit.claim, key: edit.key.trim() } };
  if (edit) return { name, value: edit.value };
  // Under a new variable name nothing is stored to keep, so a reference is
  // restated. A literal cannot be, and the platform refuses the write rather
  // than let that environment fall back to what the others read.
  if (moved && draft.fromSecret) return { name, fromSecret: draft.fromSecret };
  if (moved && draft.fromClaim) return { name, fromClaim: draft.fromClaim };
  return { name };
}

/** The per-environment half of a write, sent only where the form changed it:
 * left out, the platform keeps what it holds, including an entry somebody else
 * added since this page was loaded. */
function environmentWrites(draft: EnvVarDraft): Pick<EnvVarWrite, "environments"> {
  const moved = renamed(draft);
  const kept = draft.environments.filter((own) => own.stored).length;
  const changed = moved || kept !== draft.storedEnvironments || draft.environments.some((own) => own.edit);
  return changed && (draft.environments.length || draft.storedEnvironments)
    ? { environments: draft.environments.map((own) => environmentWrite(own, moved)) }
    : {};
}

/** What the PATCH carries: every variable by name, its reference if it has
 * one, and only the values someone actually typed. A value left out keeps the
 * stored one; an empty one clears it. */
export function envVarWrites(drafts: EnvVarDraft[]): EnvVarWrite[] {
  return drafts
    .filter((draft) => draft.name.trim() !== "")
    .map((draft) => {
      const write: EnvVarWrite = { name: draft.name.trim(), ...environmentWrites(draft) };
      if (draft.fromSecret) {
        write.fromSecret = draft.fromSecret;
        return write;
      }
      if (draft.fromClaim) {
        write.fromClaim = draft.fromClaim;
        return write;
      }
      if (draft.value !== undefined) write.value = draft.value;
      if (draft.previewValue !== undefined) write.previewValue = draft.previewValue;
      return write;
    });
}
