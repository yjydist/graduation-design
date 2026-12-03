import { useEffect } from "react";
import { Blocks, FileSearch } from "lucide-react";
import type { Operation } from "@/api/types";
import { EmptyState } from "@/components/patterns/EmptyState";
import { ErrorState } from "@/components/patterns/ErrorState";
import { IdLookupForm } from "@/components/patterns/IdLookupForm";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { settleIdempotencyKey } from "@/domain/idempotency";
import { statusBadgeProps } from "@/domain/status";
import { useAuth } from "@/features/auth/useAuth";
import { usePollingResource } from "@/hooks/usePollingResource";
import { EMPTY_PLACEHOLDER, formatInteger } from "@/lib/format";
import { notify } from "@/lib/notify";

export interface OperationTrackerProps {
  operationId?: string;
  refreshToken?: number;
  onSelectOperation: (operationId: string) => void;
  onConfirmed?: () => void;
}

/**
 * Self-contained Fabric ledger operation lookup and auto-polling panel.
 * Polls only while the tracked operation remains PENDING and notifies the parent
 * when a PENDING transaction transitions to CONFIRMED.
 */
export function OperationTracker({
  operationId,
  refreshToken = 0,
  onSelectOperation,
  onConfirmed,
}: OperationTrackerProps) {
  const { backendApi } = useAuth();
  const {
    data: operation,
    loading,
    refreshing,
    error,
    refresh,
  } = usePollingResource<Operation>(
    operationId ?? null,
    (signal, id) => backendApi.getOperation(id, signal),
    {
      intervalMs: 2500,
      shouldPoll: (current) => current.status === "PENDING",
      onSettled(current) {
        if (current.status === "CONFIRMED") {
          notify.success("链上交易已确认, 本域采购权威登记已更新.");
          onConfirmed?.();
        } else if (current.status === "FAILED") {
          notify.error(
            "链上交易确认失败",
            new Error(current.failureCode || current.validationCode || "请检查失败码与登记版本."),
          );
        }
      },
    },
  );

  useEffect(() => {
    if (refreshToken > 0) refresh();
  }, [refresh, refreshToken]);

  useEffect(() => {
    if (operation && operation.status !== "PENDING") {
      settleIdempotencyKey(operation.operationId);
    }
  }, [operation]);

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base font-semibold">
          原交易与入块状态核对
        </CardTitle>
        <CardDescription className="text-sm text-muted-foreground">
          输入操作 ID 查询提交阶段, Fabric 交易 txId, 入块校验码与区块哈希.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-5">
        <IdLookupForm
          key={operationId}
          id="operation-id"
          name="operationId"
          label="操作 ID"
          initialId={operationId}
          pendingId={loading || refreshing ? operationId : undefined}
          placeholder="输入原操作 ID (operationId)"
          submitLabel="查询原交易"
          requiredMessage="请输入有效的操作 ID 后查询."
          variant="secondary"
          onLookup={(id) => id === operationId ? refresh() : onSelectOperation(id)}
        />

        {error && !error.sessionInvalidated && !error.cancelled && (
          <ErrorState
            title="操作记录查询失败"
            message={error.message}
            code={error.code}
            requestId={error.requestId}
            decisionId={error.decisionId}
            onRetry={refresh}
            retrying={refreshing}
          />
        )}

        {loading ? (
          <div className="space-y-3 rounded-lg border border-border p-4">
            <Skeleton className="h-5 w-28" />
            <Skeleton className="h-4 w-full" />
            <Skeleton className="h-4 w-5/6" />
            <Skeleton className="h-4 w-2/3" />
          </div>
        ) : operation ? (
          <div className="space-y-4 rounded-xl border border-border bg-muted p-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <Blocks
                  className="size-4 text-muted-foreground"
                  strokeWidth={2}
                  aria-hidden="true"
                />
                <span className="text-sm font-semibold text-foreground">
                  {operation.method || "链上登记操作"}
                </span>
              </div>
              <StatusBadge {...statusBadgeProps("operation", operation.status)} />
            </div>

            {(refreshing || (operation.status === "PENDING" && !error)) && (
              <p className="text-xs text-muted-foreground">
                {refreshing ? "正在读取 Fabric 入块状态..." : "正在跟踪 Fabric 入块确认结果."}
              </p>
            )}

            <KeyValueList
              columns={2}
              items={[
                {
                  label: "操作 ID",
                  value: operation.operationId,
                  mono: true,
                  copyText: operation.operationId,
                },
                {
                  label: "原交易 txId",
                  value: operation.txId ?? "等待账本分配",
                  mono: Boolean(operation.txId),
                  copyText: operation.txId ?? undefined,
                },
                {
                  label: "交易阶段",
                  value: operation.stage,
                },
                {
                  label: "入块校验码",
                  value: operation.validationCode ?? EMPTY_PLACEHOLDER,
                  mono: Boolean(operation.validationCode),
                },
                {
                  label: "确认块高",
                  value:
                    operation.blockNumber !== null
                      ? formatInteger(operation.blockNumber)
                      : EMPTY_PLACEHOLDER,
                },
                {
                  label: "交易序号",
                  value:
                    operation.transactionIndex !== null
                      ? formatInteger(operation.transactionIndex)
                      : EMPTY_PLACEHOLDER,
                },
                {
                  label: "区块哈希",
                  value: operation.blockHash ?? EMPTY_PLACEHOLDER,
                  mono: Boolean(operation.blockHash),
                  copyText: operation.blockHash,
                },
                {
                  label: "观测节点",
                  value: operation.observedPeer ?? EMPTY_PLACEHOLDER,
                  mono: Boolean(operation.observedPeer),
                },
                {
                  label: "已交付状态",
                  value: operation.delivered ? "是" : "否",
                },
                {
                  label: "提交失败码",
                  value: operation.failureCode ?? EMPTY_PLACEHOLDER,
                  mono: Boolean(operation.failureCode),
                },
              ]}
            />
          </div>
        ) : !error ? (
          <EmptyState
            icon={<FileSearch className="size-5" strokeWidth={2} />}
            title="尚未查询操作记录"
            description="在左侧提交 PA 资格变更后将自动追踪, 或在上方输入已有操作 ID 核对链上交易."
          />
        ) : null}
      </CardContent>
    </Card>
  );
}
