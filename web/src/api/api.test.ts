import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createBackendApi } from "./backend";
import { createAgentApi } from "./agent";
import { ApiClient, ApiError } from "./client";
import { formatApiError } from "@/lib/api-error";

describe("HTTP client, CSRF propagation, and ErrorEnvelope decoding", () => {
  const fetchMock = vi.fn<typeof fetch>();
  const onUnauthorized = vi.fn();
  const client = new ApiClient({
    csrfToken: "csrf_token_example_43_chars_0123456789abcde",
    onExpired: onUnauthorized,
  });
  const backendApi = createBackendApi(client);
  const agentApi = createAgentApi(client);

  beforeEach(() => {
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    fetchMock.mockReset();
    onUnauthorized.mockReset();
  });

  it("injects X-CSRF-Token and Idempotency-Key on mutating L3 management calls", async () => {
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          operationId: "op-1",
          operationKey: "key-1",
          method: "SetPurchasingAuthority",
          status: "PENDING",
          stage: "SUBMITTED",
          txId: null,
          validationCode: null,
          failureCode: null,
          blockNumber: null,
          transactionIndex: null,
          observedPeer: null,
          delivered: false,
        }),
        { status: 202, headers: { "Content-Type": "application/json" } },
      ),
    );

    const op = await backendApi.setPurchasingAuthority(
      {
        expectedRevision: 3,
        purchasingAuthority: "did:web:a.example:svc:pa",
      },
      "idem-key-123",
    );

    expect(op.operationId).toBe("op-1");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0]!;
    expect(url).toBe("/api/management/purchasing-authority");
    expect(init?.method).toBe("POST");
    const headers = init?.headers as Record<string, string>;
    expect(headers["X-CSRF-Token"]).toBe(
      "csrf_token_example_43_chars_0123456789abcde",
    );
    expect(headers["Idempotency-Key"]).toBe("idem-key-123");
    expect(headers["Content-Type"]).toBe("application/json");
  });

  it("does NOT send X-CSRF-Token on GET requests or /session/login", async () => {
    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ domainId: "A", ready: true }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await backendApi.checkReadiness();
    const getHeaders = fetchMock.mock.calls[0]![1]?.headers as Record<
      string,
      string
    >;
    expect(getHeaders["X-CSRF-Token"]).toBeUndefined();

    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          domainId: "A",
          subjectId: "did:web:a.example:user:u",
          role: "BUYER",
          actions: ["procure"],
          csrfToken: "new-csrf",
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );
    await backendApi.login({ username: "u", password: "secret" });
    const loginHeaders = fetchMock.mock.calls[1]![1]?.headers as Record<
      string,
      string
    >;
    expect(loginHeaders["X-CSRF-Token"]).toBeUndefined();
  });

  it("sends direct draft creation and assistant requests to separate CSRF-protected endpoints", async () => {
    const fields = {
      productId: "urn:grad:product:P1",
      quantity: 1,
      mode: "RESOURCE_PREAUTH",
      maxAmountMinor: 100000,
      expiresAt: 1790000000,
      description: "采购一件 P1",
    } as const;
    const draft = { ...fields, draftId: "draft-1", version: 1, delegateDid: "did:web:a.example:agent:a1" };
    fetchMock
      .mockResolvedValueOnce(new Response(JSON.stringify(draft), { status: 201 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ reply: "请核对采购任务.", proposals: [
        { proposalId: "proposal-1", version: 1, terms: { kind: "PURCHASE", draft }, expiresAt: "2026-12-03T12:00:00Z" },
      ] }), { status: 200 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ status: "PENDING", runId: "run-1" }), { status: 200 }))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));

    expect((await backendApi.createDraft(fields)).draftId).toBe("draft-1");
    const chat = await agentApi.sendChat({ message: "采购一件 P1" });
    expect(chat.proposals[0]?.terms).toEqual({ kind: "PURCHASE", draft });
    expect((await backendApi.confirmProposal("proposal-1", 1)).runId).toBe("run-1");
    expect(await backendApi.revokeMcpToken("id with space")).toBeNull();
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      "/api/drafts", "/api/assistant/chat", "/api/assistant/proposals/proposal-1/confirm", "/api/mcp/tokens/id%20with%20space",
    ]);

    for (const [, init] of fetchMock.mock.calls) {
      const headers = init?.headers as Record<string, string>;
      expect(headers["X-CSRF-Token"]).toBe("csrf_token_example_43_chars_0123456789abcde");
    }
  });

  it("decodes ErrorEnvelope with X-Request-Id fallback and invokes unauthorized handler on 401", async () => {
    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          requestId: "req-err-99",
          code: "DRAFT_VERSION_CONFLICT",
          decisionId: "dec-42",
          message: "stale version",
        }),
        {
          status: 409,
          headers: {
            "Content-Type": "application/json",
            "X-Request-Id": "hdr-fallback",
          },
        },
      ),
    );

    await expect(backendApi.confirmDraft("draft-1", 1)).rejects.toMatchObject({
      name: "ApiError",
      status: 409,
      code: "DRAFT_VERSION_CONFLICT",
      requestId: "req-err-99",
      decisionId: "dec-42",
    });

    fetchMock.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          code: "SESSION_REQUIRED",
          message: "active session required",
        }),
        {
          status: 401,
          headers: {
            "Content-Type": "application/json",
            "X-Request-Id": "req-401-hdr",
          },
        },
      ),
    );

    try {
      await backendApi.listRuns();
      expect.unreachable("should throw 401 ApiError");
    } catch (err) {
      expect(err).toBeInstanceOf(ApiError);
      const formatted = formatApiError(err);
      expect(formatted.isUnauthorized).toBe(true);
      expect(formatted.requestId).toBe("req-401-hdr");
      expect(formatted.code).toBe("SESSION_REQUIRED");
      expect(onUnauthorized).toHaveBeenCalledTimes(1);
    }
  });

  it("handles HTTP 204 No Content cleanly on logout", async () => {
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    const res = await backendApi.logout();
    expect(res).toBeNull();
  });

});
