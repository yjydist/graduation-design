import type { ApiClient } from "./client";
import type { LoginInput, SetPurchasingAuthorityInput } from "./types";

/** Binds the L3 workbench endpoints to one transport session. */
export function createBackendApi(client: ApiClient) {
  return {
    checkReadiness(signal?: AbortSignal) {
      return client.request("checkReadiness", { signal });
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
    async listRuns(signal?: AbortSignal) {
      const response = await client.request("listRuns", { signal });
      return response.runs ?? [];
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
    getRunEvidence(runId: string, signal?: AbortSignal) {
      return client.request("getRunEvidence", { path: { runId }, signal });
    },
    getDecision(decisionId: string, signal?: AbortSignal) {
      return client.request("getDecision", { path: { decisionId }, signal });
    },
  };
}
