// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { notify } from "@/lib/notify";
import { AuthProvider } from "./AuthContext";
import { useAuth } from "./useAuth";

vi.mock("@/lib/notify", () => ({
  notify: { error: vi.fn(), sessionExpired: vi.fn(), success: vi.fn() },
}));

const session = {
  domainId: "A", role: "BUYER", subjectId: "buyer", actions: ["procure"], csrfToken: "csrf",
};

function json(status: number, payload: unknown) {
  return new Response(JSON.stringify(payload), { status });
}

function SessionStatus() {
  const { session, initializing, backendApi } = useAuth();
  return (
    <div>
      {initializing ? "loading" : session?.subjectId ?? "signed out"}
      <button onClick={() => {
        void Promise.allSettled([backendApi.getRun("run-1"), backendApi.listRuns()]);
      }}>Load</button>
    </div>
  );
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.clearAllMocks();
});

describe("session-scoped workbench clients", () => {
  it("reports concurrent session-expired responses once and clears the session", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.endsWith("/health/ready")) return json(200, { domainId: "A", ready: true });
      if (url.endsWith("/session")) return json(200, session);
      return json(401, { code: "SESSION_REQUIRED", requestId: "req-401", message: "expired" });
    }));

    await act(async () => root.render(<AuthProvider><SessionStatus /></AuthProvider>));
    expect(host.textContent).toContain("buyer");
    await act(async () => host.querySelector("button")?.click());
    expect(host.textContent).toContain("signed out");
    expect(notify.sessionExpired).toHaveBeenCalledTimes(1);
    expect(notify.sessionExpired).toHaveBeenCalledWith(expect.objectContaining({
      requestId: "req-401", sessionInvalidated: true,
    }));
    expect(notify.error).not.toHaveBeenCalled();
  });

  it("keeps anonymous session checks out of expiry notices", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.endsWith("/health/ready")) return json(200, { domainId: "A", ready: true });
      return json(401, { code: "SESSION_REQUIRED", message: "no active session" });
    }));
    await act(async () => root.render(<AuthProvider><SessionStatus /></AuthProvider>));
    expect(host.textContent).toContain("signed out");
    expect(notify.sessionExpired).not.toHaveBeenCalled();
    expect(notify.error).not.toHaveBeenCalled();
  });
});
