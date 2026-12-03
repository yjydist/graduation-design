import { AlertTriangle, ArrowRight, GitBranch } from "lucide-react";
import { EmptyState } from "@/components/patterns/EmptyState";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Badge } from "@/components/ui/badge";
import type { DelegationHop } from "@/domain/evidence";
import { statusBadgeProps } from "@/domain/status";
import { resolveModeLabel } from "@/lib/domain-labels";
import { EMPTY_PLACEHOLDER, formatInteger, formatMinorAmount, formatUnixSeconds, truncateMiddle } from "@/lib/format";
import { cn } from "@/lib/utils";

export function DelegationsView({
  hops,
}: {
  hops: DelegationHop[];
}) {
  if (hops.length === 0) {
    return (
      <EmptyState
        icon={<GitBranch className="size-5" strokeWidth={2} />}
        title="暂无委托树记录"
        description="完成 G0 根委托与 G1 / G2 子委托签发后, 此处将按层级展示逐跳收缩约束与祖先有效性."
      />
    );
  }

  return (
    <ol className="space-y-3">
      {hops.map(({
        grant: hop,
        level,
        narrowing,
        cyclic,
        inactive,
        invalidAncestor,
        reportedFailure,
      }) => {
        const indentClass =
          level === "G0" ? "" : level === "G1" ? "sm:ml-4" : "sm:ml-8";

        return (
          <li
            key={hop.grantId}
            className={cn(
              "space-y-3 rounded-lg border bg-background p-4",
              cyclic || reportedFailure || inactive
                ? "border-destructive"
                : invalidAncestor
                  ? "border-warning"
                  : "border-border",
              indentClass,
            )}
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <Badge
                  variant={level === "G0" ? "default" : "secondary"}
                  className="font-mono text-xs"
                >
                  {level}
                </Badge>
                <span className="text-xs font-medium text-muted-foreground">
                  {resolveModeLabel(hop.mode)}
                </span>
                <span className="font-mono text-xs text-muted-foreground">
                  版本 {hop.revision ?? EMPTY_PLACEHOLDER} / 剩余深度 {formatInteger(hop.remainingDepth)}
                </span>
              </div>
              <StatusBadge {...statusBadgeProps("grant", hop.status)} />
            </div>

            {cyclic && (
              <div
                role="alert"
                className="rounded-lg border border-destructive bg-muted px-3 py-2 text-xs leading-5 text-destructive"
              >
                此委托的父节点路径成环, 无法核对逐跳收缩与单笔上限.
              </div>
            )}

            {invalidAncestor && (
              <div
                role="status"
                className="flex items-start gap-2 rounded-lg border border-warning bg-muted px-3 py-2 text-xs leading-5 text-warning-text"
              >
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0"
                  aria-hidden="true"
                />
                <span>
                  上游委托 {invalidAncestor.level} (
                  <span className="font-mono">
                    {truncateMiddle(invalidAncestor.grant.grantId, 10, 6)}
                  </span>
                  ) 有失效记录, 当前登记状态为 {invalidAncestor.grant.status}.
                </span>
              </div>
            )}

            {reportedFailure && (
              <div
                role="alert"
                className="flex items-start gap-2 rounded-lg border border-destructive bg-muted px-3 py-2 text-xs leading-5 text-destructive"
              >
                <AlertTriangle
                  className="mt-0.5 size-4 shrink-0"
                  aria-hidden="true"
                />
                <span>网关决策记录指向本委托为校验失败对象 (failedObjectId).</span>
              </div>
            )}

            {narrowing && (
              <div className="flex flex-wrap items-center gap-2 rounded-md bg-muted px-3 py-1.5 text-xs text-muted-foreground">
                <span>逐跳收缩核对 (相对 {narrowing.level})</span>
                <span className="tabular-nums text-foreground">
                  上限 {formatMinorAmount(narrowing.grant.maxAmountMinor)}{" "}
                  <ArrowRight className="inline size-3" aria-hidden="true" />{" "}
                  {formatMinorAmount(hop.maxAmountMinor)}
                  {narrowing.amountNarrowed === true && " (满足单调不增)"}
                  {narrowing.amountNarrowed === false && " (超出父上限)"}
                </span>
                <span className="tabular-nums text-foreground">
                  深度 {formatInteger(narrowing.grant.remainingDepth)}{" "}
                  <ArrowRight className="inline size-3" aria-hidden="true" />{" "}
                  {formatInteger(hop.remainingDepth)}
                  {narrowing.depthNarrowed === false && " (剩余深度有误)"}
                </span>
                <span className="text-foreground">
                  {narrowing.validityNarrowed === undefined
                    ? "未提供有效期核对字段"
                    : narrowing.validityNarrowed ? "有效期已收敛" : "有效期超出父委托"}
                </span>
              </div>
            )}

            <KeyValueList
              columns={2}
              items={[
                {
                  label: "委托 ID (grantId)",
                  value: hop.grantId,
                  mono: true,
                  copyText: hop.grantId,
                },
                {
                  label: "父委托 ID",
                  value: hop.parentId ?? "根委托 (无父节点)",
                  mono: Boolean(hop.parentId),
                  copyText: hop.parentId,
                },
                {
                  label: "签发者 DID",
                  value: hop.issuerDid,
                  mono: true,
                  copyText: hop.issuerDid,
                },
                {
                  label: "受托者 DID",
                  value: hop.granteeDid,
                  mono: true,
                  copyText: hop.granteeDid,
                },
                {
                  label: "单笔上限",
                  value: formatMinorAmount(hop.maxAmountMinor),
                },
                {
                  label: "原委托有效期 (nbf -> exp)",
                  value: `${formatUnixSeconds(hop.nbf, { includeSeconds: false })} -> ${formatUnixSeconds(hop.exp, { includeSeconds: false })}`,
                },
              ]}
            />
          </li>
        );
      })}
    </ol>
  );
}
