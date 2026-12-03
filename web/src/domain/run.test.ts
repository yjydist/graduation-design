import { expect, it } from "vitest";
import type { Run } from "@/api/types";
import { shouldPollRun } from "./run";

it("polls only unresolved runs and in-flight grant operations", () => {
  const run: Pick<Run, "status" | "steps"> = {
    status: "DECIDED",
    steps: [
      { stage: "REGISTER_TASK", status: "PENDING", at: 1700000000 },
      { stage: "REGISTER_TASK", status: "CONFIRMED", at: 1700000001 },
    ],
  };

  expect(shouldPollRun(run)).toBe(false);
  expect(shouldPollRun({ ...run, status: "PENDING" })).toBe(true);
  expect(shouldPollRun({ ...run, status: "OUTCOME_UNKNOWN" })).toBe(true);
  expect(shouldPollRun({ ...run, status: "WAITING_AGENT" })).toBe(true);
  expect(shouldPollRun({ ...run, status: "PAUSED" })).toBe(true);
  expect(shouldPollRun({ ...run, status: "EXPIRED" })).toBe(false);
  expect(shouldPollRun({ ...run, status: "GATEWAY_DENIED" })).toBe(false);
  const pending = {
    ...run,
    steps: [
      ...run.steps,
      { stage: "SuspendGrant", status: "PENDING", operationId: "op-1", at: 1700000010 },
    ],
  } satisfies Pick<Run, "status" | "steps">;
  expect(shouldPollRun(pending)).toBe(true);
  expect(shouldPollRun({
    ...pending,
    steps: [
      ...pending.steps,
      { stage: "SuspendGrant", status: "CONFIRMED", operationId: "op-1", at: 1700000020 },
    ],
  })).toBe(false);
});
