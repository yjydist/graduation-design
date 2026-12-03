import type { ApiClient } from "./client";
import type { ChatInput } from "./types";

/** Binds the optional assistant endpoint to one transport session. */
export function createAgentApi(client: ApiClient) {
  return {
    sendChat(body: ChatInput, signal?: AbortSignal) {
      return client.request("chat", { body, signal });
    },
  };
}
