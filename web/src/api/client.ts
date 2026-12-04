import {
  API_BASE,
  WORKBENCH_OPERATIONS,
  type ErrorEnvelope,
  type WorkbenchOperations,
} from "./contract.generated";

export class ApiError extends Error {
  readonly code: string;
  readonly requestId: string | null;
  readonly decisionId: string | null;

  constructor(
    readonly status: number,
    options: {
      code: string;
      message?: string;
      requestId?: string | null;
      decisionId?: string | null;
    },
    readonly sessionInvalidated = false,
  ) {
    super(options.message ?? "");
    this.name = "ApiError";
    this.code = options.code;
    this.requestId = options.requestId ?? null;
    this.decisionId = options.decisionId ?? null;
  }
}

interface RequestOptions {
  path?: Record<string, string>;
  query?: Record<string, string | number | undefined>;
  body?: unknown;
  idempotencyKey?: string;
  signal?: AbortSignal;
}

interface SessionOptions {
  csrfToken: string;
  onExpired: (error: ApiError) => void;
}

function readErrorEnvelope(payload: unknown): Partial<ErrorEnvelope> | null {
  return typeof payload === "object" && payload !== null
    ? payload as Partial<ErrorEnvelope>
    : null;
}

/** Sends same-origin requests according to the browser contract, bound to one session. */
export class ApiClient {
  constructor(private readonly session?: SessionOptions) {}

  async request<K extends keyof WorkbenchOperations>(
    operationId: K,
    { path, query, body, idempotencyKey, signal }: RequestOptions & WorkbenchOperations[K]["input"],
  ): Promise<WorkbenchOperations[K]["output"]> {
    const operation = WORKBENCH_OPERATIONS[operationId];
    const url = API_BASE + operation.path.replace(/\{(\w+)\}/g, (_, name: string) => {
      const value = path?.[name];
      if (value === undefined) throw new Error(`Missing path parameter: ${name}`);
      return encodeURIComponent(value);
    });
    const search = new URLSearchParams();
    for (const [key, value] of Object.entries(query ?? {})) {
      if (value !== undefined && value !== "") search.set(key, String(value));
    }
    const headers: Record<string, string> = { Accept: "application/json" };
    const serialized = body === undefined ? undefined : JSON.stringify(body);
    if (serialized !== undefined) headers["Content-Type"] = "application/json";
    if (operation.csrf && this.session) headers["X-CSRF-Token"] = this.session.csrfToken;
    if (idempotencyKey) headers["Idempotency-Key"] = idempotencyKey;

    let response: Response;
    try {
      response = await fetch(search.size ? `${url}?${search}` : url, {
        method: operation.method,
        headers,
        body: serialized,
        credentials: "same-origin",
        cache: "no-store",
        redirect: "error",
        signal,
      });
    } catch (error) {
      signal?.throwIfAborted();
      if (error instanceof Error && error.name === "AbortError") throw error;
      throw new ApiError(0, { code: "NETWORK_ERROR" });
    }
    signal?.throwIfAborted();

    if (response.status === 204) return null as WorkbenchOperations[K]["output"];

    const requestId = response.headers.get("X-Request-Id");
    let payload: unknown;
    try {
      payload = await response.json();
    } catch {
      payload = null;
    }
    signal?.throwIfAborted();

    if (!response.ok) {
      const envelope = readErrorEnvelope(payload);
      const code = typeof envelope?.code === "string" && envelope.code
        ? envelope.code
        : `HTTP_${response.status}`;
      const sessionInvalidated = Boolean(
        this.session && operation.authenticated && response.status === 401 &&
        (code === "SESSION_REQUIRED" || code === "HTTP_401"),
      );
      const error = new ApiError(response.status, {
        code,
        message: typeof envelope?.message === "string" ? envelope.message : undefined,
        requestId: typeof envelope?.requestId === "string" && envelope.requestId
          ? envelope.requestId
          : requestId,
        decisionId: typeof envelope?.decisionId === "string" ? envelope.decisionId : null,
      }, sessionInvalidated);
      if (sessionInvalidated) this.session?.onExpired(error);
      throw error;
    }

    if (payload === null) {
      throw new ApiError(response.status, { code: "INVALID_RESPONSE", requestId });
    }

    return payload as WorkbenchOperations[K]["output"];
  }
}
