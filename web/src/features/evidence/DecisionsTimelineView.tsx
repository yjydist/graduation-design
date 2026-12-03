import { Clock, ExternalLink } from "lucide-react";
import { Link } from "react-router-dom";
import type { DecisionSummary } from "@/api/types";
import { EmptyState } from "@/components/patterns/EmptyState";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Badge } from "@/components/ui/badge";
import { statusBadgeProps } from "@/domain/status";
import { EMPTY_PLACEHOLDER, formatInteger, formatUnixSeconds } from "@/lib/format";

export function DecisionsTimelineView({
  items,
  canAuditDecisions,
}: {
  items: DecisionSummary[];
  canAuditDecisions: boolean;
}) {
  if (items.length === 0) {
    return (
      <EmptyState
        icon={<Clock className="size-5" strokeWidth={2} />}
        title="暂无网关决策时间线"
        description="当 B1 代理向 C 网关发起询价或下单请求后, 所有放行与拒绝记录将按时间顺序呈现在此处."
      />
    );
  }

  return (
    <ol className="space-y-3">
      {items.map((item, idx) => {
        const isPrecheck = Boolean(item.requestId && !item.decisionId);
        return (
          <li
            key={`${item.decisionId ?? item.requestId ?? "dec"}-${idx}`}
            className="space-y-3 rounded-lg border border-border bg-background p-4"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-mono text-sm font-semibold text-foreground">
                  {item.action}
                </span>
                {isPrecheck && (
                  <Badge variant="outline" className="text-xs">
                    预检记录
                  </Badge>
                )}
                <span className="text-xs tabular-nums text-muted-foreground">
                  {formatUnixSeconds(item.decisionAt)}
                </span>
              </div>
              <StatusBadge {...statusBadgeProps("decision", item.outcome)} />
            </div>

            <KeyValueList
              columns={2}
              omitEmpty
              items={[
                {
                  label: "决定 ID",
                  value: item.decisionId ?? EMPTY_PLACEHOLDER,
                  mono: Boolean(item.decisionId),
                  copyText: item.decisionId,
                },
                {
                  label: "决定原因码",
                  value: item.code,
                  mono: true,
                },
                {
                  label: "失效对象 ID (failedObjectId)",
                  value: item.failedObjectId,
                  mono: true,
                  copyText: item.failedObjectId,
                },
                {
                  label: "采用块高",
                  value:
                    item.blockNumber !== null || item.blockHash
                      ? formatInteger(item.blockNumber)
                      : EMPTY_PLACEHOLDER,
                },
                {
                  label: "采用区块哈希",
                  value: item.blockHash || EMPTY_PLACEHOLDER,
                  mono: Boolean(item.blockHash),
                  copyText: item.blockHash || undefined,
                },
                {
                  label: "策略摘要 (policyDigest)",
                  value: item.policyDigest || EMPTY_PLACEHOLDER,
                  mono: Boolean(item.policyDigest),
                  copyText: item.policyDigest || undefined,
                },
                {
                  label: "环境版本 (contextVersion)",
                  value:
                    item.contextVersion > 0
                      ? formatInteger(item.contextVersion)
                      : EMPTY_PLACEHOLDER,
                },
                {
                  label: "原探针期限 (probeDeadline)",
                  value: formatUnixSeconds(item.probeDeadline),
                },
                {
                  label: "原探针交易 txId",
                  value: item.probeTxId,
                  mono: true,
                  copyText: item.probeTxId ?? undefined,
                },
                {
                  label: "关联报价 ID",
                  value: item.quoteId,
                  mono: true,
                  copyText: item.quoteId,
                },
                {
                  label: "关联订单 ID",
                  value: item.orderId,
                  mono: true,
                  copyText: item.orderId,
                },
              ]}
            />

            {canAuditDecisions && item.decisionId && (
              <div className="pt-1">
                <Link
                  to={`/decisions/${encodeURIComponent(item.decisionId)}`}
                  className="inline-flex items-center gap-1.5 rounded-sm text-xs font-medium text-brand underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background"
                >
                  <span>打开完整决策审计记录</span>
                  <ExternalLink className="size-3.5" aria-hidden="true" />
                </Link>
              </div>
            )}
          </li>
        );
      })}
    </ol>
  );
}
