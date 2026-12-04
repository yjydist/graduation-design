import type { ApiClient } from "./client";
import type { WorkbenchOperations } from "./contract.generated";
import type { DraftCreate, DraftEdit, LoginInput, McpTokenCreate, PurchaseProposalEdit, SetPurchasingAuthorityInput } from "./types";

/** Binds the L3 workbench endpoints to one transport session. */
export function createBackendApi(client: ApiClient) {
  return {
    checkReadiness(signal?: AbortSignal) {
      return client.request("checkReadiness", { signal });
    },
    buildIdentity(signal?: AbortSignal) {
      return client.request("buildIdentity", { signal });
    },
    getReconciliationAudit(caseId: string, checkNo?: number, signal?: AbortSignal) {
      return client.request("getReconciliationAudit", { path: { caseId }, query: { checkNo }, signal });
    },
    getSession(signal?: AbortSignal) {
      return client.request("getSession", { signal });
    },
    login(body: LoginInput, signal?: AbortSignal) {
      return client.request("login", { body, signal });
    },
    logout(signal?: AbortSignal) {
      return client.request("logout", { signal });
    },
    getPurchasingAuthority(signal?: AbortSignal) {
      return client.request("getPurchasingAuthority", { signal });
    },
    setPurchasingAuthority(body: SetPurchasingAuthorityInput, idempotencyKey: string, signal?: AbortSignal) {
      return client.request("setPurchasingAuthority", { body, idempotencyKey, signal });
    },
    getOperation(operationId: string, signal?: AbortSignal) {
      return client.request("getOperation", { path: { operationId }, signal });
    },
    getRunProgress(runId: string, signal?: AbortSignal) {
      return client.request("getRunProgress", { path: { runId }, signal });
    },
    confirmProposal(proposalId: string, version: number, signal?: AbortSignal) {
      return client.request("confirmProposal", { path: { proposalId }, body: { version }, signal });
    },
    listPresentedProposals(signal?: AbortSignal) {
      return client.request("listPresentedProposals", { signal });
    },
    editPurchaseProposal(proposalId: string, body: PurchaseProposalEdit, signal?: AbortSignal) {
      return client.request("editPurchaseProposal", { path: { proposalId }, body, signal });
    },
    createDraft(body: DraftCreate, signal?: AbortSignal) {
      return client.request("createDraft", { body, signal });
    },
    getDraft(draftId: string, signal?: AbortSignal) {
      return client.request("getDraft", { path: { draftId }, signal });
    },
    updateDraft(draftId: string, body: DraftEdit, signal?: AbortSignal) {
      return client.request("updateDraft", { path: { draftId }, body, signal });
    },
    confirmDraft(draftId: string, version: number, signal?: AbortSignal) {
      return client.request("confirmDraft", { path: { draftId }, body: { version }, signal });
    },
    async listDispatches(signal?: AbortSignal) {
      const response = await client.request("listDispatches", { signal });
      return response.dispatches ?? [];
    },
    mcpInfo(signal?: AbortSignal) {
      return client.request("mcpInfo", { signal });
    },
    async listMcpTokens(signal?: AbortSignal) {
      const response = await client.request("listMcpTokens", { signal });
      return response.tokens ?? [];
    },
    createMcpToken(body: McpTokenCreate, signal?: AbortSignal) {
      return client.request("createMcpToken", { body, signal });
    },
    revokeMcpToken(id: string, signal?: AbortSignal) {
      return client.request("revokeMcpToken", { path: { id }, signal });
    },
    listRuns(query?: WorkbenchOperations["listRuns"]["input"]["query"], signal?: AbortSignal) {
      return client.request("listRuns", { query, signal });
    },
    getRun(runId: string, signal?: AbortSignal) {
      return client.request("getRun", { path: { runId }, signal });
    },
    suspendRunGrant(runId: string, idempotencyKey: string, signal?: AbortSignal) {
      return client.request("suspendRunGrant", { path: { runId }, idempotencyKey, signal });
    },
    resumeRunGrant(runId: string, idempotencyKey: string, signal?: AbortSignal) {
      return client.request("resumeRunGrant", { path: { runId }, idempotencyKey, signal });
    },
    revokeRunGrant(runId: string, idempotencyKey: string, signal?: AbortSignal) {
      return client.request("revokeRunGrant", { path: { runId }, idempotencyKey, signal });
    },
    reassignRunGrant(runId: string, idempotencyKey: string, signal?: AbortSignal) {
      return client.request("reassignRunGrant", { path: { runId }, idempotencyKey, signal });
    },
    getRunEvidence(runId: string, signal?: AbortSignal) {
      return client.request("getRunEvidence", { path: { runId }, signal });
    },
    getDecision(decisionId: string, signal?: AbortSignal) {
      return client.request("getDecision", { path: { decisionId }, signal });
    },
    auditReconciliation(caseId: string, signal?: AbortSignal) {
      return client.request("auditReconciliation", { body: { caseId }, signal });
    },
  };
}
