import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/api/client";
import { settleIdempotencyKey, withIdempotencyKey } from "./idempotency";

const intent = { domainId: "A", subjectId: "buyer", action: "suspend", targetId: "run-1" };

beforeEach(() => {
  const store = new Map<string, string>();
  vi.stubGlobal("sessionStorage", {
    getItem: (key: string) => store.get(key) ?? null,
    setItem: (key: string, value: string) => store.set(key, value),
    removeItem: (key: string) => store.delete(key),
  });
});
afterEach(() => vi.unstubAllGlobals());

const uncertain = new ApiError(503, { code: "STATE_UNAVAILABLE" });

describe("workbench mutation keys", () => {
  it("reuses keys across reordered fields and keeps missing and actual revisions distinct", async () => {
    const send = vi.fn<(key: string) => Promise<never>>().mockRejectedValue(uncertain);
    for (const payload of [
      { grantRevision: 1, other: { a: 3, b: 4 } },
      { other: { b: 4, a: 3 }, grantRevision: 1 },
      { other: { b: 4, a: 3 } },
      { other: { b: 4, a: 3 }, grantRevision: 0 },
    ]) {
      await expect(withIdempotencyKey({ ...intent, payload }, send)).rejects.toBe(uncertain);
    }
    const keys = send.mock.calls.map(([key]) => key);
    expect(keys[0]).toBe(keys[1]);
    expect(new Set(keys).size).toBe(3);
  });

  it("retains a key through pending/uncertain responses until terminal observation", async () => {
    const send = vi.fn<(key: string) => Promise<{ operationId: string }>>()
      .mockResolvedValue({ operationId: "operation-1" });
    const request = { ...intent, payload: null };
    const pending = (op: { operationId: string }) => op.operationId;
    await withIdempotencyKey(request, send, pending);
    await withIdempotencyKey(request, send, pending);
    settleIdempotencyKey("operation-1");
    await withIdempotencyKey(request, send);
    await withIdempotencyKey(request, send);
    const keys = send.mock.calls.map(([key]) => key);
    expect(keys[0]).toBe(keys[1]);
    expect(new Set(keys).size).toBe(3);
  });

  it("keeps a retryable conflict key and clears it on definitive 4xx", async () => {
    const busy = new ApiError(409, { code: "STATE_CHANGED" });
    const forbidden = new ApiError(403, { code: "IDENTITY_MANAGEMENT_FORBIDDEN" });
    const send = vi.fn<(key: string) => Promise<null>>()
      .mockRejectedValueOnce(busy).mockRejectedValueOnce(forbidden).mockResolvedValue(null);
    const request = { ...intent, payload: null };
    await expect(withIdempotencyKey(request, send)).rejects.toBe(busy);
    await expect(withIdempotencyKey(request, send)).rejects.toBe(forbidden);
    await withIdempotencyKey(request, send);
    expect(send.mock.calls[0]?.[0]).toBe(send.mock.calls[1]?.[0]);
    expect(send.mock.calls[1]?.[0]).not.toBe(send.mock.calls[2]?.[0]);
  });

  it("retires the key after a stale purchasing authority revision is rejected", async () => {
    const changed = new ApiError(409, { code: "STATE_CHANGED" });
    const send = vi.fn<(key: string) => Promise<null>>()
      .mockRejectedValueOnce(changed).mockResolvedValue(null);
    const request = { ...intent, action: "setPurchasingAuthority", payload: { expectedRevision: 1 } };
    await expect(withIdempotencyKey(request, send)).rejects.toBe(changed);
    await withIdempotencyKey(request, send);
    expect(send.mock.calls[0]?.[0]).not.toBe(send.mock.calls[1]?.[0]);
  });
});
