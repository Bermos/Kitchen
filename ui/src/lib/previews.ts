// The preview pause period (#656), between the API's Go duration and the
// settings screen's days.
//
// The API carries `previewsPauseAfter` as a Go duration — `168h`, `0s`, and
// whatever else an operator wrote through the API — while the screen asks in
// days, the unit the setting is thought about in. Both directions live here
// so the screen holds no arithmetic and the round trip is tested.

const units: Record<string, number> = { h: 3600, m: 60, s: 1, ms: 0.001 };

/** Seconds in a Go duration string (`168h`, `1h30m0s`, `0s`); NaN when it is
 *  not one. */
export function durationSeconds(value: string): number {
  const text = value.trim();
  if (text === "0") return 0;
  const parts = [...text.matchAll(/(\d+(?:\.\d+)?)(ms|h|m|s)/g)];
  if (!parts.length || parts.map((part) => part[0]).join("") !== text) return NaN;
  return parts.reduce((total, part) => total + Number(part[1]) * (units[part[2]] ?? NaN), 0);
}

/** The period in days, as the settings field shows it. Absent is the
 *  platform's default of seven, never off. */
export function pauseAfterDays(value: string | undefined): number {
  if (!value) return 7;
  const seconds = durationSeconds(value);
  if (Number.isNaN(seconds)) return 7;
  return Math.round((seconds / 86400) * 100) / 100;
}

/** Days back to what the API takes: whole hours, `0s` for never. */
export function daysAsPauseAfter(days: number): string {
  if (!days || days <= 0) return "0s";
  return `${Math.max(1, Math.round(days * 24))}h`;
}

/** The sentence under the field, in the voice of the other ceilings. */
export function pauseAfterLine(days: number): string {
  if (!days || days <= 0) {
    return "Previews are never paused: each one runs, and keeps its release, until its pull request closes.";
  }
  const period = days === 1 ? "a day" : `${days} days`;
  return `A preview nothing has been deployed to for ${period} is paused: its workloads stop and its release is no longer kept on its account. A new commit on the pull request brings it back.`;
}
