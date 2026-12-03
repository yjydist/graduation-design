import { ApiError } from "@/api/client";

type JSONValue = null | string | number | boolean | readonly JSONValue[] | {
  readonly [field: string]: JSONValue | undefined;
};

interface Intent {
  domainId: string;
  subjectId: string;
  action: string;
  targetId: string;
  payload: JSONValue;
}

interface AcceptedIntent {
  cacheKey: string;
  requestKey: string;
}

const namespace = "workbench:mutation:";
const pendingNamespace = "workbench:accepted:";

// Preserve null, numeric revisions and array order. Object field insertion order
// and properties omitted by JSON serialization do not identify distinct inputs.
function canonicalJSON(value: JSONValue): string {
  if (Array.isArray(value)) return `[${value.map(canonicalJSON).join(",")}]`;
  if (value === null || typeof value !== "object") return JSON.stringify(value);
  const fields = Object.entries(value)
    .filter((entry): entry is [string, JSONValue] => entry[1] !== undefined)
    .sort(([left], [right]) => left < right ? -1 : left > right ? 1 : 0);
  return `{${fields.map(([key, field]) => `${JSON.stringify(key)}:${canonicalJSON(field)}`).join(",")}}`;
}

function read(key: string): string | null {
  try {
    return sessionStorage.getItem(key);
  } catch {
    return null;
  }
}

function write(key: string, value: string) {
  try {
    sessionStorage.setItem(key, value);
  } catch {
    // The current request still has a key when browser storage is unavailable.
  }
}

function remove(key: string) {
  try {
    sessionStorage.removeItem(key);
  } catch {
    // Storage permissions can change while a request is in flight.
  }
}

function release({ cacheKey, requestKey }: AcceptedIntent) {
  if (read(cacheKey) === requestKey) remove(cacheKey);
}

function isDefinitiveRejection(error: unknown, action: string): boolean {
  if (!(error instanceof ApiError) || error.status < 400 || error.status >= 500) {
    return false;
  }
  // A busy run explicitly supports a retry with the same key.
  const runBusy = error.code === "STATE_CHANGED" && ["suspend", "resume", "reassign"].includes(action);
  return ![408, 425, 429].includes(error.status) && !runBusy;
}

/**
 * Sends one mutation attempt using the same key for retries of identical input.
 * A known terminal response frees the key. An accepted operation may retain it
 * until the corresponding ledger operation is observed in a terminal state.
 */
export async function withIdempotencyKey<T>(
  { domainId, subjectId, action, targetId, payload }: Intent,
  send: (key: string) => Promise<T>,
  pendingOperationId?: (response: T) => string | undefined,
): Promise<T> {
  const cacheKey = namespace + canonicalJSON([domainId, subjectId, action, targetId, payload]);
  const requestKey = read(cacheKey) ?? crypto.randomUUID();
  const acceptedIntent = { cacheKey, requestKey };
  write(cacheKey, requestKey);

  let response: T;
  try {
    response = await send(requestKey);
  } catch (error) {
    if (isDefinitiveRejection(error, action)) release(acceptedIntent);
    throw error;
  }

  const operationId = pendingOperationId?.(response);
  if (operationId) {
    write(pendingNamespace + operationId, JSON.stringify(acceptedIntent));
  } else {
    release(acceptedIntent);
  }
  return response;
}

/** Retires a key after the originally accepted operation is observed to settle. */
export function settleIdempotencyKey(operationId: string) {
  const pendingKey = pendingNamespace + operationId;
  const raw = read(pendingKey);
  if (!raw) return;
  try {
    const { cacheKey, requestKey } = JSON.parse(raw) as Partial<AcceptedIntent>;
    if (cacheKey?.startsWith(namespace) && typeof requestKey === "string") {
      release({ cacheKey, requestKey });
    }
  } catch {
    // Invalid persisted metadata cannot identify a key to retire.
  }
  remove(pendingKey);
}
