import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import type { DecisionSummary, Quote } from "@/api/types";
import { DecisionsTimelineView } from "./DecisionsTimelineView";
import { PurchaseView } from "./PurchaseView";
import { RunEvidencePanel } from "./RunEvidencePanel";

const decision: DecisionSummary = {
  decisionId: "decision-1",
  action: "quote.create",
  outcome: "ALLOW",
  code: "OK",
  blockNumber: 1,
  blockHash: "ledger-hash",
  policyDigest: "policy",
  contextVersion: 1,
  probeDeadline: 1700003600,
  decisionAt: 1700000000,
};

const quote: Quote = {
  quoteId: "quote-1",
  taskId: "task-1",
  actor: "did:web:b.example:agent",
  supplierId: "did:web:c.example:supplier",
  productId: "urn:grad:product:P1",
  quantity: 1,
  currency: "CNY",
  unitPriceMinor: 80000,
  totalAmountMinor: 80000,
  issuedAt: 1700000000,
  validUntil: 1700003600,
};

describe("run evidence views", () => {
  it("uses both evidence tables and flags quotes on either side of the ceiling", () => {
    const html = renderToStaticMarkup(
      <PurchaseView
        purchase={{
          taskId: quote.taskId,
          productId: quote.productId,
          quantity: quote.quantity,
          quotes: [quote, { ...quote, quoteId: "quote-2", totalAmountMinor: 120000 }],
          orders: [],
        }}
        ceilingMinor={100000}
      />,
    );
    expect(html).toContain('aria-label="供应商报价明细"');
    expect(html).toContain('aria-label="成交订单明细"');
    expect(html).toContain("在上限内");
    expect(html).toContain("超出单笔上限");
  });

  it("renders the audit link only with the supplied audit permission", () => {
    const render = (canAuditDecisions: boolean) =>
      renderToStaticMarkup(
        <MemoryRouter>
          <DecisionsTimelineView items={[decision]} canAuditDecisions={canAuditDecisions} />
        </MemoryRouter>,
      );
    expect(render(true)).toContain('href="/decisions/decision-1"');
    expect(render(false)).not.toContain('href="/decisions/decision-1"');
  });

  it("shows the available decision, request and error identifiers for a failed load", () => {
    const html = renderToStaticMarkup(
      <RunEvidencePanel
        evidence={null}
        loading={false}
        error={{
          message: "Evidence unavailable.",
          code: "STATE_UNAVAILABLE",
          requestId: "request-1",
          decisionId: "decision-1",
          isUnauthorized: false,
          sessionInvalidated: false,
          cancelled: false,
        }}
        onRetry={() => {}}
        canAuditDecisions={false}
      />,
    );
    expect(html).toContain("STATE_UNAVAILABLE");
    expect(html).toContain("request-1");
    expect(html).toContain("decision-1");
  });
});
