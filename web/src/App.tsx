import { useMemo } from "react";
import { CSPProvider } from "@base-ui/react/csp-provider";
import { BrowserRouter, Navigate, Route, Routes } from "react-router-dom";
import { Bot, Building2, ClipboardList, FilePlus2, KeyRound, ListChecks, Scale } from "lucide-react";
import { AppShell } from "@/components/app/AppShell";
import { ErrorBoundary } from "@/components/app/ErrorBoundary";
import type { NavItemConfig } from "@/components/app/Sidebar";
import { Skeleton } from "@/components/ui/skeleton";
import { Toaster } from "@/components/ui/sonner";
import { TooltipProvider } from "@/components/ui/tooltip";
import { AuthProvider } from "@/features/auth/AuthContext";
import { useAuth } from "@/features/auth/useAuth";
import { AssistantPage } from "@/pages/AssistantPage";
import { DispatchesPage } from "@/pages/DispatchesPage";
import { McpAccessPage } from "@/pages/McpAccessPage";
import { ProcurePage } from "@/pages/ProcurePage";
import { DecisionsAuditPage } from "@/pages/DecisionsAuditPage";
import { ForbiddenPage } from "@/pages/ForbiddenPage";
import { LoginPage } from "@/pages/LoginPage";
import { ManagementPage } from "@/pages/ManagementPage";
import { RunDetailPage } from "@/pages/RunDetailPage";
import { RunsListPage } from "@/pages/RunsListPage";

function WorkbenchRouter() {
  const { domainId, session, initializing, hasAction } = useAuth();
  const canViewDispatches = domainId === "B" && session?.role === "ADMIN";

  const navItems = useMemo<NavItemConfig[]>(() => {
    const items: NavItemConfig[] = [];
    if (hasAction("managePurchasingAuthority")) {
      items.push({
        to: "/management",
        label: "本域管理",
        icon: Building2,
        group: "域治理",
      });
    }
    if (hasAction("procure")) {
      items.push(
        {
          to: "/procure",
          label: "发起采购",
          icon: FilePlus2,
          group: "跨域采购",
        },
        {
          to: "/runs",
          label: "采购运行",
          icon: ListChecks,
          group: "跨域采购",
        },
      );
    }
    if (canViewDispatches) {
      items.push({ to: "/dispatches", label: "协作派单", icon: ClipboardList, group: "跨域采购" });
    }
    if (hasAction("auditDecisions")) {
      items.push({
        to: "/decisions",
        label: "决策审计",
        icon: Scale,
        group: "合规审计",
      });
    }
    items.push(
      { to: "/assistant", label: "Agent 助手", icon: Bot, group: "智能体接入" },
      { to: "/mcp-access", label: "MCP 接入", icon: KeyRound, group: "智能体接入" },
    );
    return items;
  }, [canViewDispatches, hasAction]);

  const homePath = useMemo(() => {
    if (hasAction("procure")) return "/runs";
    if (canViewDispatches) return "/dispatches";
    if (hasAction("managePurchasingAuthority")) return "/management";
    if (hasAction("auditDecisions")) return "/decisions";
    return "/assistant";
  }, [canViewDispatches, hasAction]);

  if (initializing) {
    return (
      <div className="flex min-h-dvh flex-col items-center justify-center gap-4 bg-background p-6">
        <Skeleton className="h-8 w-48" />
        <Skeleton className="h-4 w-64" />
      </div>
    );
  }

  if (!session) {
    return (
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="*" element={<Navigate to="/login" replace />} />
      </Routes>
    );
  }

  return (
    <AppShell navItems={navItems} domainId={domainId}>
      <Routes>
        <Route path="/" element={<Navigate to={homePath} replace />} />
        <Route path="/login" element={<Navigate to={homePath} replace />} />

        {hasAction("managePurchasingAuthority") && (
          <>
            <Route path="/management" element={<ManagementPage />} />
            <Route
              path="/management/:operationId"
              element={<ManagementPage />}
            />
          </>
        )}

        {hasAction("procure") && (
          <>
            <Route path="/procure" element={<ProcurePage />} />
            <Route path="/procure/:draftId" element={<ProcurePage />} />
            <Route path="/runs" element={<RunsListPage />} />
            <Route path="/runs/:runId" element={<RunDetailPage />} />
          </>
        )}

        {hasAction("auditDecisions") && (
          <>
            <Route path="/decisions" element={<DecisionsAuditPage />} />
            <Route
              path="/decisions/:decisionId"
              element={<DecisionsAuditPage />}
            />
          </>
        )}

        {canViewDispatches && <Route path="/dispatches" element={<DispatchesPage />} />}
        <Route path="/assistant" element={<AssistantPage />} />
        <Route path="/mcp-access" element={<McpAccessPage />} />
        <Route path="*" element={<ForbiddenPage homePath={homePath} />} />
      </Routes>
    </AppShell>
  );
}

export function App() {
  return (
    <CSPProvider disableStyleElements>
      <ErrorBoundary>
        <BrowserRouter>
          <TooltipProvider>
            <AuthProvider>
              <WorkbenchRouter />
              <Toaster />
            </AuthProvider>
          </TooltipProvider>
        </BrowserRouter>
      </ErrorBoundary>
    </CSPProvider>
  );
}
