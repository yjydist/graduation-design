import type { ToolTrace } from "@/api/types";

export interface ClassifiedToolTrace {
  origin: "service" | "model";
  outcome:
    | { kind: "unknown" }
    | { kind: "decision"; code: string }
    | { kind: "failed" }
    | { kind: "returned" };
  facts: {
    grantId?: string;
    actionId?: string;
    decisionId?: string;
    operationId?: string;
    txId?: string;
    quoteId?: string;
    orderId?: string;
    errorCode?: string;
    code?: string;
    totalAmountMinor?: number;
    provider?: string;
    requestedModel?: string;
    responseModel?: string;
  };
}

function readString(
  source: Record<string, unknown> | undefined,
  key: string,
): string | undefined {
  const value = source?.[key];
  return typeof value === "string" && value.length > 0 ? value : undefined;
}

function classifyOutcome(trace: ToolTrace): ClassifiedToolTrace["outcome"] {
  const { output, isError } = trace;
  if (output?.actionStatus === "OUTCOME_UNKNOWN" || output?.outcome === "UNKNOWN") {
    return { kind: "unknown" };
  }
  const decision = readString(output, "decision");
  if (decision) return { kind: "decision", code: decision };
  return { kind: isError ? "failed" : "returned" };
}

/** Separates standalone service events from numbered tool calls and extracts reconciliation IDs. */
export function classifyToolTrace(trace: ToolTrace): ClassifiedToolTrace {
  const { output } = trace;
  const grant = output?.grant;
  const nestedGrant =
    grant && typeof grant === "object" ? (grant as Record<string, unknown>) : undefined;
  const amount = output?.totalAmountMinor;

  return {
    origin: trace.step === 0 ? "service" : "model",
    outcome: classifyOutcome(trace),
    facts: {
      grantId: readString(output, "grantId") ?? readString(nestedGrant, "grantId"),
      actionId: readString(output, "actionId"),
      decisionId: readString(output, "decisionId"),
      operationId: readString(output, "operationId"),
      txId: readString(output, "txId"),
      quoteId: readString(output, "quoteId"),
      orderId: readString(output, "orderId"),
      errorCode: readString(output, "errorCode"),
      code: readString(output, "code"),
      totalAmountMinor:
        typeof amount === "number" && Number.isFinite(amount) ? amount : undefined,
      provider: readString(output, "provider"),
      requestedModel: readString(output, "requestedModel"),
      responseModel: readString(output, "responseModel"),
    },
  };
}
