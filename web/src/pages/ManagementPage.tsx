import { useState } from "react";
import { useNavigate, useParams } from "react-router-dom";
import { Building2, Hash, RefreshCw, Server, Shield } from "lucide-react";
import { EmptyState } from "@/components/patterns/EmptyState";
import { ErrorState } from "@/components/patterns/ErrorState";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { PageHeader } from "@/components/patterns/PageHeader";
import { StatCard } from "@/components/patterns/StatCard";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { useAuth } from "@/features/auth/useAuth";
import { OperationTracker } from "@/features/management/OperationTracker";
import { useAsyncResource } from "@/hooks/useAsyncResource";
import { DOMAIN_LABELS } from "@/lib/domain-labels";
import { EMPTY_PLACEHOLDER, formatInteger } from "@/lib/format";
import { cn } from "@/lib/utils";

export function ManagementPage() {
  const { operationId: routeOpId } = useParams<{ operationId?: string }>();
  const navigate = useNavigate();
  const { session, ready, backendApi } = useAuth();
  const sessionKey = session ? `${session.domainId}:${session.subjectId}` : null;
  const {
    data: authority,
    loading: authorityLoading,
    refreshing: authorityRefreshing,
    error: authorityError,
    refresh: refreshAuthority,
  } = useAsyncResource(sessionKey, (signal) => backendApi.getPurchasingAuthority(signal));
  const [opRefreshToken, setOpRefreshToken] = useState(0);

  return (
    <div className="space-y-6">
      <PageHeader
        title="本域管理"
        description="查看本域采购权威, 可用服务及链上原操作回执."
        actions={
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={authorityLoading || authorityRefreshing}
            onClick={() => {
              refreshAuthority();
              if (routeOpId) setOpRefreshToken((n) => n + 1);
            }}
            className="h-9 gap-1.5 rounded-lg"
          >
            <RefreshCw
              className={cn("size-4", (authorityLoading || authorityRefreshing) && "animate-spin")}
              strokeWidth={2}
              aria-hidden="true"
            />
            <span>{authorityRefreshing ? "正在刷新..." : "刷新状态"}</span>
          </Button>
        }
      />

      {authorityError && !authorityError.sessionInvalidated && !authorityError.cancelled && (
        <ErrorState
          title="无法读取本域采购权威状态"
          message={authorityError.message}
          code={authorityError.code}
          requestId={authorityError.requestId}
          decisionId={authorityError.decisionId}
          onRetry={refreshAuthority}
          retrying={authorityRefreshing}
        />
      )}

      {authorityLoading ? (
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
          {Array.from({ length: 4 }).map((_, idx) => (
            <div
              key={idx}
              className="space-y-3 rounded-xl border border-border bg-card p-5"
            >
              <Skeleton className="h-3.5 w-24" />
              <Skeleton className="h-7 w-32" />
              <Skeleton className="h-3.5 w-20" />
            </div>
          ))}
        </div>
      ) : authority ? (
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
          <StatCard
            label="当前所属域"
            value={DOMAIN_LABELS[authority.domainId]}
            hint={ready ? "本域后端与账本通道已就绪" : "请检查本域服务就绪状态"}
            hintTone={ready ? "success" : "destructive"}
            icon={<Building2 className="size-4" strokeWidth={2} />}
          />
          <StatCard
            label="当前采购权威 (PA)"
            value={authority.purchasingAuthority ?? EMPTY_PLACEHOLDER}
            hint={
              authority.purchasingAuthority
                ? "已绑定本域合资格服务"
                : "当前尚未指定采购权威"
            }
            hintTone={authority.purchasingAuthority ? "success" : "warning"}
            mono
            icon={<Shield className="size-4" strokeWidth={2} />}
          />
          <StatCard
            label="当前登记版本"
            value={formatInteger(authority.expectedRevision)}
            hint="写操作提交时执行乐观锁校验"
            icon={<Hash className="size-4" strokeWidth={2} />}
          />
          <StatCard
            label="合资格本域服务"
            value={formatInteger(authority.eligibleServiceIds.length)}
            hint="依据当前 Fabric 账本判据筛选"
            icon={<Server className="size-4" strokeWidth={2} />}
          />
        </div>
      ) : null}

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-12">
        <div className="lg:col-span-6">
          <Card>
            <CardHeader>
              <CardTitle className="text-base font-semibold">
                合资格服务
              </CardTitle>
              <CardDescription className="text-sm text-muted-foreground">
                在 Agent 助手中提出本域采购权威变更.
              </CardDescription>
            </CardHeader>
            <CardContent>
              {authorityLoading ? <Skeleton className="h-24 w-full" /> : authority && (
                authority.eligibleServiceIds.length > 0
                  ? <KeyValueList columns={1} items={authority.eligibleServiceIds.map((did, index) => ({
                      label: `服务 ${index + 1}`, value: did, copyText: did, mono: true,
                    }))} />
                  : <EmptyState icon={<Server className="size-5" aria-hidden="true" />}
                      title="当前没有合资格的本域服务" description="完成服务身份登记后可在此核对." />
              )}
            </CardContent>
          </Card>
        </div>

        <div className="space-y-6 lg:col-span-6">
          <OperationTracker
            operationId={routeOpId}
            refreshToken={opRefreshToken}
            onSelectOperation={(id) => navigate(`/management/${encodeURIComponent(id)}`)}
            onConfirmed={refreshAuthority}
          />
        </div>
      </div>

    </div>
  );
}
