import type { DecisionSummary, DelegationEvidence } from "@/api/types";

type HopLevel = "G0" | "G1" | "G2";

interface DelegationParent {
  grant: DelegationEvidence;
  level: HopLevel;
}

export interface DelegationHop extends DelegationParent {
  inactive: boolean;
  reportedFailure: boolean;
  cyclic: boolean;
  invalidAncestor: DelegationParent | undefined;
  narrowing:
    | (DelegationParent & {
        amountNarrowed: boolean | undefined;
        validityNarrowed: boolean | undefined;
        depthNarrowed: boolean | undefined;
      })
    | undefined;
}

const hopRank: Record<HopLevel, number> = { G0: 0, G1: 1, G2: 2 };
const inactiveStatuses = new Set([
  "SUSPENDED",
  "PAUSED",
  "REVOKED",
  "EXPIRED",
  "FAILED",
]);

function resolveHopLevel(grant: DelegationEvidence, byId: ReadonlyMap<string, DelegationEvidence>): HopLevel {
  if (!grant.parentId) return "G0";
  const parent = byId.get(grant.parentId);
  return grant.parentId === grant.rootId || (parent && !parent.parentId) ? "G1" : "G2";
}

function isInactive(grant: DelegationEvidence): boolean {
  return inactiveStatuses.has(grant.status.trim().toUpperCase());
}

function isKnownCeiling(amount: number | undefined): amount is number {
  return amount !== undefined && Number.isSafeInteger(amount) && amount > 0;
}

function resolveEffectiveCeilingMinor(
  hops: readonly DelegationHop[],
  taskMaxAmountMinor: number | undefined,
): number | undefined {
  // The comparison uses the signed amount limits even when a later decision records
  // a suspension. Current authorization is displayed separately.
  let ceiling = isKnownCeiling(taskMaxAmountMinor) ? taskMaxAmountMinor : undefined;
  for (const { grant, cyclic } of hops) {
    const amount = grant.maxAmountMinor;
    if (!cyclic && isKnownCeiling(amount)) {
      ceiling = ceiling === undefined ? amount : Math.min(ceiling, amount);
    }
  }
  return ceiling;
}

/**
 * Analyzes the projected G0/G1/G2 evidence for a single procurement run.
 * Missing ancestors leave comparisons unknown. Cycles are reported for each
 * affected hop and cannot supply a quote ceiling.
 */
export function analyzeDelegations(
  grants: readonly DelegationEvidence[],
  decisions: readonly Pick<DecisionSummary, "failedObjectId">[],
  taskMaxAmountMinor?: number,
): { hops: DelegationHop[]; effectiveCeilingMinor: number | undefined } {
  const byId = new Map(grants.map((grant) => [grant.grantId, grant]));
  const failedObjects = new Set(decisions.map(({ failedObjectId }) => failedObjectId));

  const hops = grants.map((grant): DelegationHop => {
    const parent = grant.parentId ? byId.get(grant.parentId) : undefined;
    const visited = new Set([grant.grantId]);
    let ancestor = parent;
    let invalidAncestor: DelegationParent | undefined;
    while (ancestor && !visited.has(ancestor.grantId)) {
      visited.add(ancestor.grantId);
      if (
        !invalidAncestor &&
        (isInactive(ancestor) || failedObjects.has(ancestor.grantId))
      ) {
        invalidAncestor = { grant: ancestor, level: resolveHopLevel(ancestor, byId) };
      }
      ancestor = ancestor.parentId ? byId.get(ancestor.parentId) : undefined;
    }

    const cyclic = ancestor !== undefined;
    const amount = grant.maxAmountMinor;
    const parentAmount = parent?.maxAmountMinor;
    return {
      grant,
      level: resolveHopLevel(grant, byId),
      cyclic,
      inactive: isInactive(grant),
      reportedFailure: failedObjects.has(grant.grantId),
      invalidAncestor,
      narrowing: parent && !cyclic
        ? {
            grant: parent,
            level: resolveHopLevel(parent, byId),
            amountNarrowed:
              isKnownCeiling(amount) && isKnownCeiling(parentAmount)
                ? amount <= parentAmount
                : undefined,
            validityNarrowed:
              parent.nbf !== undefined && grant.nbf !== undefined && grant.exp !== undefined && parent.exp !== undefined
                ? parent.nbf <= grant.nbf && grant.nbf < grant.exp && grant.exp <= parent.exp
                : undefined,
            depthNarrowed:
              grant.remainingDepth !== undefined && parent.remainingDepth !== undefined
                ? grant.remainingDepth >= 0 && grant.remainingDepth < parent.remainingDepth
                : undefined,
          }
        : undefined,
    };
  });
  hops.sort((left, right) => hopRank[left.level] - hopRank[right.level]);
  return {
    hops,
    effectiveCeilingMinor: resolveEffectiveCeilingMinor(hops, taskMaxAmountMinor),
  };
}
