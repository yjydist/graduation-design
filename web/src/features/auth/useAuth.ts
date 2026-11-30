import { createContext, useContext } from "react";
import type { createAgentApi } from "@/api/agent";
import type { createBackendApi } from "@/api/backend";
import type { ActionName, DomainId, LoginInput, Session } from "@/api/types";

interface AuthContextValue {
  domainId: DomainId | null;
  ready: boolean | null;
  readinessError: string | null;
  session: Session | null;
  initializing: boolean;
  loggingOut: boolean;
  backendApi: ReturnType<typeof createBackendApi>;
  agentApi: ReturnType<typeof createAgentApi>;
  login: (input: LoginInput, signal?: AbortSignal) => Promise<Session>;
  logout: () => Promise<void>;
  hasAction: (action: ActionName) => boolean;
  refreshReadiness: () => Promise<void>;
}

export const AuthContext = createContext<AuthContextValue | null>(null);

export function useAuth(): AuthContextValue {
  const value = useContext(AuthContext);
  if (!value) throw new Error("useAuth must be used within AuthProvider");
  return value;
}
