// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { newLogLines, outcomePhase, safeSupportUrl } from "./upgrade-outcome";

describe("outcomePhase", () => {
  it("waits while the updater still runs", () => {
    expect(outcomePhase({ state: "running" })).toBe("waiting");
    expect(outcomePhase({ state: "idle" })).toBe("waiting");
  });

  it("maps finished states", () => {
    expect(outcomePhase({ state: "succeeded" })).toBe("success");
    expect(outcomePhase({ state: "rolled_back" })).toBe("rolledBack");
    expect(outcomePhase({ state: "failed" })).toBe("failed");
    expect(outcomePhase({ state: "aborted" })).toBe("failed");
  });
});

describe("newLogLines", () => {
  it("skips lines the live stream already showed", () => {
    const shown = new Set(["10:00:00 Checking", "10:00:01 Stopping"]);
    const log = ["10:00:00 Checking", "10:00:01 Stopping", "10:00:05 Rolled back"];
    expect(newLogLines({ state: "rolled_back", log }, shown)).toEqual(["10:00:05 Rolled back"]);
    expect(newLogLines({ state: "running" }, shown)).toEqual([]);
  });
});

describe("safeSupportUrl", () => {
  it("allows web and mail links only", () => {
    expect(safeSupportUrl("https://example.com/support")).toBe("https://example.com/support");
    expect(safeSupportUrl("mailto:ops@example.com")).toBe("mailto:ops@example.com");
    expect(safeSupportUrl("javascript:alert(1)")).toBeUndefined();
    expect(safeSupportUrl("")).toBeUndefined();
    expect(safeSupportUrl(undefined)).toBeUndefined();
  });
});
