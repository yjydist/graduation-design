import { describe, expect, it } from "vitest";
import type { DelegationEvidence } from "@/api/types";
import { analyzeDelegations } from "./evidence";

function grant(
  grantId: string,
  overrides: Partial<DelegationEvidence> = {},
): DelegationEvidence {
  return {
    grantId,
    rootId: "g0",
    mode: "RESOURCE_PREAUTH",
    issuerDid: "did:web:c.example:org",
    granteeDid: "did:web:a.example:user:u",
    status: "ACTIVE",
    revision: 1,
    remainingDepth: 2,
    nbf: 1700000000,
    exp: 1700003600,
    ...overrides,
  };
}

const root = grant("g0", { maxAmountMinor: 500000 });
const delegate = grant("g1", {
  parentId: "g0",
  maxAmountMinor: 100000,
  remainingDepth: 1,
});
const leaf = grant("g2", {
  parentId: "g1",
  maxAmountMinor: 85000,
  remainingDepth: 0,
});

describe("procurement delegation evidence", () => {
  it("orders projected grants by hop and compares quotes against the tightest signed or task cap", () => {
    const { hops, effectiveCeilingMinor } = analyzeDelegations([leaf, root, delegate], [], 100000);
    expect(hops.map(({ level }) => level)).toEqual(["G0", "G1", "G2"]);
    expect(effectiveCeilingMinor).toBe(85000);
    expect(analyzeDelegations([root, delegate], [], 100000).effectiveCeilingMinor).toBe(100000);
    expect(analyzeDelegations([root], [], 100000).effectiveCeilingMinor).toBe(100000);
    expect(analyzeDelegations([root], [], 600000).effectiveCeilingMinor).toBe(500000);
    expect(analyzeDelegations([root], []).effectiveCeilingMinor).toBe(500000);
    expect(analyzeDelegations([], []).effectiveCeilingMinor).toBeUndefined();
  });

  it("checks validity interval, strict depth reduction, and amount independently", () => {
    const expanded = {
      ...leaf,
      maxAmountMinor: 150000,
      remainingDepth: 1,
      nbf: delegate.nbf! - 1,
    };
    const { hops, effectiveCeilingMinor } = analyzeDelegations([root, delegate, expanded], []);
    expect(hops[1]?.narrowing).toMatchObject({
      amountNarrowed: true,
      validityNarrowed: true,
      depthNarrowed: true,
    });
    expect(hops[2]?.narrowing).toMatchObject({
      amountNarrowed: false,
      validityNarrowed: false,
      depthNarrowed: false,
    });
    expect(effectiveCeilingMinor).toBe(100000);
  });

  it("retains hop order and reports unknown comparisons when historical fields are missing", () => {
    const partial = { ...delegate, rootId: undefined, remainingDepth: undefined, nbf: undefined };
    const { hops } = analyzeDelegations([partial, root], []);
    expect(hops[1]?.level).toBe("G1");
    expect(hops[1]?.narrowing).toMatchObject({ depthNarrowed: undefined, validityNarrowed: undefined });
  });

  it("reports the nearest inactive or decision-rejected ancestor", () => {
    const suspended = { ...root, status: "SUSPENDED" } satisfies DelegationEvidence;
    const { hops } = analyzeDelegations([suspended, delegate, leaf], [{ failedObjectId: "g1" }]);
    expect(hops[0]?.inactive).toBe(true);
    expect(hops[1]?.reportedFailure).toBe(true);
    expect(hops[1]?.invalidAncestor?.grant).toBe(suspended);
    expect(hops[2]?.invalidAncestor?.grant).toBe(delegate);
  });

  it("detects multi-hop and self cycles without accepting their caps", () => {
    const self = grant("self", { parentId: "self", maxAmountMinor: 1 });
    const cycle = { ...delegate, parentId: "g2" };
    const { hops, effectiveCeilingMinor } = analyzeDelegations([root, cycle, leaf, self], []);
    expect(hops.map(({ cyclic }) => cyclic)).toEqual([false, true, true, true]);
    expect(hops[1]?.narrowing).toBeUndefined();
    expect(effectiveCeilingMinor).toBe(500000);
  });

  it("leaves missing ancestor and missing amount comparisons unknown", () => {
    const missingAmount = grant("g1", { parentId: "g0", remainingDepth: 1 });
    expect(analyzeDelegations([leaf], []).hops[0]).toMatchObject({
      cyclic: false,
      invalidAncestor: undefined,
      narrowing: undefined,
    });
    expect(analyzeDelegations([missingAmount, leaf], []).hops[1]?.narrowing?.amountNarrowed)
      .toBeUndefined();
  });
});
