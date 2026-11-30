import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { ApiClient, ApiError } from "@/api/client";
import { createAgentApi } from "@/api/agent";
import { createBackendApi } from "@/api/backend";
import type { ActionName, DomainId, LoginInput, Session } from "@/api/types";
import { formatApiError } from "@/lib/api-error";
import { notify } from "@/lib/notify";
import { AuthContext } from "./useAuth";

const publicClient = new ApiClient();
const publicApi = createBackendApi(publicClient);

export function AuthProvider({ children }: { children: ReactNode }) {
  const [domainId, setDomainId] = useState<DomainId | null>(null);
  const [ready, setReady] = useState<boolean | null>(null);
  const [readinessError, setReadinessError] = useState<string | null>(null);
  const [session, setSession] = useState<Session | null>(null);
  const [initializing, setInitializing] = useState(true);
  const [loggingOut, setLoggingOut] = useState(false);
  const currentSession = useRef<Session | null>(null);
  const readinessRequest = useRef<AbortController | null>(null);
  const logoutRequest = useRef<AbortController | null>(null);

  const commitSession = useCallback((next: Session | null) => {
    currentSession.current = next;
    setSession(next);
    if (next) setDomainId(next.domainId);
  }, []);

  // Every client is bound to the session that created it. A late 401 from a
  // previous login may not clear the current session or send another notice.
  const { backendApi, agentApi } = useMemo(() => {
    const client = session ? new ApiClient({
      csrfToken: session.csrfToken,
      onExpired(error) {
        if (currentSession.current !== session) return;
        commitSession(null);
        notify.sessionExpired(error);
      },
    }) : publicClient;
    return {
      backendApi: createBackendApi(client),
      agentApi: createAgentApi(client),
    };
  }, [session, commitSession]);

  const refreshReadiness = useCallback(async () => {
    readinessRequest.current?.abort();
    const controller = new AbortController();
    readinessRequest.current = controller;
    try {
      const response = await publicApi.checkReadiness(controller.signal);
      setDomainId(response.domainId);
      setReady(response.ready);
      setReadinessError(null);
    } catch (error) {
      if (controller.signal.aborted) return;
      setReady(false);
      setReadinessError(formatApiError(error).message);
    } finally {
      if (readinessRequest.current === controller) readinessRequest.current = null;
    }
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    async function bootstrap() {
      const [, account] = await Promise.allSettled([
        refreshReadiness(),
        publicApi.getSession(controller.signal),
      ]);
      if (controller.signal.aborted) return;
      if (account.status === "fulfilled") {
        commitSession(account.value);
      } else if (!(account.reason instanceof ApiError && account.reason.status === 401)) {
        notify.error("会话状态检查失败", account.reason);
      }
      setInitializing(false);
    }

    void bootstrap();
    return () => {
      controller.abort();
      readinessRequest.current?.abort();
      logoutRequest.current?.abort();
    };
  }, [commitSession, refreshReadiness]);

  const login = useCallback(async (input: LoginInput, signal?: AbortSignal) => {
    const next = await publicApi.login(input, signal);
    readinessRequest.current?.abort();
    commitSession(next);
    setReady(true);
    setReadinessError(null);
    return next;
  }, [commitSession]);

  const logout = useCallback(async () => {
    if (logoutRequest.current) return;
    const controller = new AbortController();
    logoutRequest.current = controller;
    setLoggingOut(true);
    try {
      await backendApi.logout(controller.signal);
      if (currentSession.current === session) {
        commitSession(null);
        notify.success("已退出当前域会话.");
      }
    } catch (error) {
      notify.error("退出登录失败", error);
    } finally {
      logoutRequest.current = null;
      if (!controller.signal.aborted) setLoggingOut(false);
    }
  }, [backendApi, commitSession, session]);

  const hasAction = useCallback(
    (action: ActionName) => Boolean(session?.actions.includes(action)),
    [session],
  );

  return (
    <AuthContext.Provider value={{
      domainId, ready, readinessError, session, initializing, loggingOut,
      backendApi, agentApi, login, logout, hasAction, refreshReadiness,
    }}>
      {children}
    </AuthContext.Provider>
  );
}
