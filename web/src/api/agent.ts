import type { ApiClient } from "./client";
import type { ChatInput, DraftEdit } from "./types";

/** Binds the L4 chat and draft endpoints to one transport session. */
export function createAgentApi(client: ApiClient) {
  return {
    sendChat(body: ChatInput, signal?: AbortSignal) {
      return client.request("chat", { body, signal });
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
  };
}
