import { describe, expect, it } from "vitest";

import { daysAsPauseAfter, durationSeconds, pauseAfterDays, pauseAfterLine } from "./previews";

describe("the preview pause period", () => {
  it("reads the API's Go durations", () => {
    expect(durationSeconds("168h")).toBe(7 * 86400);
    expect(durationSeconds("1h30m0s")).toBe(5400);
    expect(durationSeconds("0s")).toBe(0);
    expect(durationSeconds("a week")).toBeNaN();
    expect(durationSeconds("7d")).toBeNaN();
  });

  it("shows days, and reads absent as the default rather than off", () => {
    expect(pauseAfterDays("168h")).toBe(7);
    expect(pauseAfterDays("36h")).toBe(1.5);
    expect(pauseAfterDays("0s")).toBe(0);
    expect(pauseAfterDays(undefined)).toBe(7);
  });

  it("writes days back as hours, and zero as never", () => {
    expect(daysAsPauseAfter(7)).toBe("168h");
    expect(daysAsPauseAfter(1.5)).toBe("36h");
    expect(daysAsPauseAfter(0)).toBe("0s");
    // Below the platform's one-hour floor is raised to it, not refused.
    expect(daysAsPauseAfter(0.01)).toBe("1h");
    expect(daysAsPauseAfter(pauseAfterDays("72h"))).toBe("72h");
  });

  it("says what the setting does", () => {
    expect(pauseAfterLine(0)).toContain("never paused");
    expect(pauseAfterLine(7)).toContain("for 7 days");
    expect(pauseAfterLine(1)).toContain("for a day");
  });
});
