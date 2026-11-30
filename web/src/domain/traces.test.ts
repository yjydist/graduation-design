import { expect, it } from "vitest";
import { classifyToolTrace } from "./traces";

it("keeps original IDs for an unresolved service call and classifies model decisions", () => {
  const service = classifyToolTrace({
    step: 0,
    toolName: "reconcile_order",
    output: {
      actionStatus: "OUTCOME_UNKNOWN",
      actionId: "act-99",
      decisionId: "dec-77",
      grant: { grantId: "grant-g2" },
    },
    isError: false,
    durationMs: 145,
  });

  expect(service).toMatchObject({
    origin: "service",
    outcome: { kind: "unknown" },
    facts: { grantId: "grant-g2", actionId: "act-99", decisionId: "dec-77" },
  });

  const model = classifyToolTrace({
    step: 2,
    toolName: "submit_order",
    output: { decision: "DENY", decisionId: "dec-88", orderId: "", totalAmountMinor: 0 },
    isError: true,
    durationMs: 310,
  });

  expect(model).toMatchObject({
    origin: "model",
    outcome: { kind: "decision", code: "DENY" },
    facts: { decisionId: "dec-88", orderId: undefined, totalAmountMinor: 0 },
  });
});
