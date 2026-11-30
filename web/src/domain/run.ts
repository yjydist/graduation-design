import type { Run, RunAction, RunStep } from "@/api/types";

const GRANT_STAGES = {
  suspend: "SuspendGrant",
  resume: "ResumeGrant",
} satisfies Record<RunAction, RunStep["stage"]>;

function isGrantControl(step: RunStep): boolean {
  return step.stage === GRANT_STAGES.suspend || step.stage === GRANT_STAGES.resume;
}

/** A completed run can still have a grant-control operation awaiting commit. */
export function shouldPollRun(run: Pick<Run, "status" | "steps">): boolean {
  if (run.status === "PENDING" || run.status === "OUTCOME_UNKNOWN") return true;

  // Run steps are historical. A later status supersedes earlier entries for that operation.
  const latestControls = new Map<string, RunStep>();
  for (const step of run.steps) {
    if (isGrantControl(step)) {
      latestControls.set(step.operationId ?? step.stage, step);
    }
  }
  return Array.from(latestControls.values()).some((step) => step.status === "PENDING");
}

/** Associates an accepted mutation with its original ledger operation. */
export function pendingGrantOperationId(run: Run, action: RunAction): string | undefined {
  const step = run.steps.slice().reverse().find(({ stage }) => stage === GRANT_STAGES[action]);
  return step?.status === "PENDING" ? step.operationId : undefined;
}

/** Reports grant controls whose idempotency record can now be cleared. */
export function settledGrantOperationIds(run: Run): string[] {
  return run.steps.flatMap((step) =>
    isGrantControl(step) && step.operationId &&
    (step.status === "CONFIRMED" || step.status === "FAILED")
      ? [step.operationId]
      : [],
  );
}
