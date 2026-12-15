// SPDX-License-Identifier: AGPL-3.0-or-later

import type { UpgradeOutcome } from "@/lib/system-api";

export type OutcomePhase = "waiting" | "success" | "rolledBack" | "failed";

// The updater keeps working (rollback, cleanup) after a server answers
// again, so only a finished state ends the wait.
export function outcomePhase(outcome: UpgradeOutcome): OutcomePhase {
  switch (outcome.state) {
    case "succeeded":
      return "success";
    case "rolled_back":
      return "rolledBack";
    case "failed":
    case "aborted":
      return "failed";
    default:
      return "waiting";
  }
}

// The same updater lines arrive first over the live stream and again in the
// status read after the restart; each carries a timestamp, so text identifies it.
export function newLogLines(outcome: UpgradeOutcome, shown: ReadonlySet<string>): string[] {
  return (outcome.log ?? []).filter((line) => !shown.has(line));
}

const SAFE_LINK = /^(https?:|mailto:)/i;

// The support URL is operator config rendered as a link; anything but a web
// or mail link (javascript:, data:) is dropped.
export function safeSupportUrl(url: string | undefined): string | undefined {
  return url && SAFE_LINK.test(url) ? url : undefined;
}
