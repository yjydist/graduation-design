import { useState } from "react";
import { Link } from "react-router-dom";
import type { OperationProposal, PresentedProposal, ProposalReceipt, ProposalTerms } from "@/api/types";
import { ConfirmDialog } from "@/components/patterns/ConfirmDialog";
import { ErrorState } from "@/components/patterns/ErrorState";
import { KeyValueList, type KeyValueItem } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { resolveProductLabel } from "@/domain/catalog";
import { statusBadgeProps } from "@/domain/status";
import { useAuth } from "@/features/auth/useAuth";
import { DraftEditor } from "@/features/procurement/DraftEditor";
import { RunProgressPanel } from "@/features/procurement/RunProgressPanel";
import { useActionRequest } from "@/hooks/useActionRequest";
import { usePollingResource } from "@/hooks/usePollingResource";
import { formatApiError, type FormattedApiError } from "@/lib/api-error";
import { resolveModeLabel } from "@/lib/domain-labels";
import { formatMinorAmount, formatUnixSeconds } from "@/lib/format";

const labels: Record<ProposalTerms["kind"], string> = {
  PURCHASE: "确认采购",
  SUSPEND: "暂停 G1",
  RESUME: "恢复 G1",
  REVOKE: "撤销 G1",
  REASSIGN: "批准改派",
  RETRY: "重试原运行",
  SET_AUTHORITY: "变更采购权威",
  AUDIT_RECONCILIATION: "复核核账案",
};

function details(terms: ProposalTerms): { items: KeyValueItem[]; effect: string } {
  switch (terms.kind) {
    case "PURCHASE": {
      const d = terms.draft;
      return {
        items: [
          { label: "商品", value: resolveProductLabel(d.productId) },
          { label: "数量", value: d.quantity },
          { label: "授权模式", value: resolveModeLabel(d.mode) },
          { label: "单笔上限", value: formatMinorAmount(d.maxAmountMinor) },
          { label: "截止时间", value: formatUnixSeconds(d.expiresAt) },
          { label: "受托者", value: d.delegateDid, mono: true },
          { label: "任务说明", value: d.description },
          { label: "草稿版本", value: d.version },
        ],
        effect: `按已展示的 v${d.version} 草稿登记任务, 签发委托并派发给 A1.`,
      };
    }
    case "SET_AUTHORITY":
      return {
        items: [
          { label: "域", value: terms.authority.domainId },
          { label: "采购权威", value: terms.authority.purchasingAuthority ?? "移除现有采购权威", mono: true },
          { label: "登记版本", value: terms.authority.expectedRevision },
        ],
        effect: "提交本域采购权威变更. 以链上有效入块结果为准.",
      };
    case "AUDIT_RECONCILIATION":
      return {
        items: [
          { label: "核账案", value: terms.reconciliation.caseId, mono: true },
          { label: "发送版本", value: terms.reconciliation.sendRevision },
        ],
        effect: "核对原订单意图并记录本次审计结论.",
      };
    default: {
      const affects = {
        SUSPEND: "暂停原 G1. 网关采用对应区块后拒绝原路径的新请求.",
        RESUME: "恢复原 G1 的有效状态. 原截止期限继续适用.",
        REVOKE: "撤销原 G1. 操作生效后无法恢复该委托.",
        REASSIGN: "允许 A1 用 B2 的委托替换 B1 的委托.",
        RETRY: "重新核对授权和原订单意图后, 为原派单开启一轮有限重试.",
      };
      return {
        items: [
          { label: "运行", value: terms.run.runId, mono: true },
          { label: "G1 版本", value: terms.run.grantRevision },
          { label: "新受托者", value: terms.run.recipient, mono: true },
          { label: "重试派单", value: terms.run.retry?.actor, mono: true },
          { label: "已用尽的轮次", value: terms.run.retry?.round },
        ],
        effect: affects[terms.kind],
      };
    }
  }
}

export function ProposalCard({ card, readOnly, onUpdated }: { card: PresentedProposal; readOnly: boolean; onUpdated: (card: PresentedProposal) => void }) {
  const { backendApi } = useAuth();
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<FormattedApiError | null>(null);
  const request = useActionRequest(card.proposalId);
  const label = labels[card.terms.kind];
  const { items, effect } = details(card.terms);

  async function confirm() {
    const signal = request.begin();
    if (!signal) return;
    setPending(true);
    setError(null);
    try {
      const receipt = await backendApi.confirmProposal(card.proposalId, card.version, signal);
      if (!signal.aborted) onUpdated({ ...card, receipt });
    } catch (cause) {
      if (signal.aborted) return;
      const formatted = formatApiError(cause);
      if (!formatted.cancelled && !formatted.sessionInvalidated) setError(formatted);
    } finally {
      request.finish(signal);
      if (!signal.aborted) {
        setPending(false);
        setDialogOpen(false);
      }
    }
  }

  return (
    <Card aria-label={label}>
      <CardHeader>
        <CardTitle>{label}</CardTitle>
        <p className="text-xs text-muted-foreground">{card.receipt ? "已提交当前版本" : `卡片 v${card.version} / ${formatUnixSeconds(Date.parse(card.expiresAt) / 1000)} 前可确认`}</p>
      </CardHeader>
      <CardContent className="space-y-4">
        <KeyValueList items={items} omitEmpty />
        {card.receipt ? <ReceiptView receipt={card.receipt} /> : <p className="text-sm text-muted-foreground">{effect}</p>}
        {error && <ErrorState {...error} title="确认未完成" />}
        {!card.receipt && !editing && !readOnly && (
          <div className="flex flex-wrap justify-end gap-2">
            {card.terms.kind === "PURCHASE" && <Button type="button" variant="outline" onClick={() => setEditing(true)}>修改草稿</Button>}
            <Button type="button" variant="secondary" onClick={() => setDialogOpen(true)}>{error ? "重试确认" : label}</Button>
          </div>
        )}
        {editing && !readOnly && card.terms.kind === "PURCHASE" && (
          <DraftEditor draft={card.terms.draft} version={card.version} close={() => setEditing(false)} save={async (fields, signal) => {
            const stored: OperationProposal = await backendApi.editPurchaseProposal(card.proposalId, fields, signal);
            if (!signal.aborted) onUpdated(stored);
          }} />
        )}
      </CardContent>
      <ConfirmDialog open={dialogOpen} onOpenChange={setDialogOpen} title={label + "?"}
        description={effect} confirmLabel={label} cancelLabel="返回核对" loading={pending}
        variant={card.terms.kind === "REVOKE" ? "destructive" : "default"} onConfirm={confirm} />
    </Card>
  );
}

function ReceiptView({ receipt }: { receipt: ProposalReceipt }) {
  const { backendApi, hasAction } = useAuth();
  const operation = usePollingResource(receipt.operationId ?? null, (signal, id) => backendApi.getOperation(id, signal), {
    intervalMs: 2500, shouldPoll: (value) => value.status === "PENDING",
  });
  const status = operation.data?.status ?? receipt.status;
  const badge = statusBadgeProps(receipt.runId && status !== "CONFIRMED" ? "run" : "operation", status);
  const statusLabels: Record<string, string> = {
    ACCEPTED: "已受理", DELIVERED: "已交付", CREATED: "已核对原订单",
    NOT_CREATED: "核对未成单", UNKNOWN: "核账尚无定论",
  };
  return (
    <div className="space-y-3">
      <div role="status"><StatusBadge {...badge} label={statusLabels[status] ?? badge.label} /></div>
      <KeyValueList omitEmpty items={[
        { label: "交易", value: operation.data?.txId ?? receipt.txId, mono: true },
        { label: "入块校验", value: operation.data?.validationCode ?? receipt.validationCode, mono: true },
        { label: "结果码", value: operation.data?.failureCode ?? receipt.code, mono: true },
        { label: "核查编号", value: receipt.checkNo },
      ]} />
      {receipt.runId && hasAction("procure") && (
        <>
          <Link className="text-sm text-brand underline" to={`/runs/${encodeURIComponent(receipt.runId)}`}>查看运行与证据</Link>
          <RunProgressPanel runId={receipt.runId} inConversation />
        </>
      )}
      {receipt.operationId && hasAction("managePurchasingAuthority") &&
        <Link className="text-sm text-brand underline" to={`/management/${encodeURIComponent(receipt.operationId)}`}>查看原管理交易</Link>}
      {receipt.caseId && receipt.checkNo && hasAction("auditDecisions") &&
        <Link className="text-sm text-brand underline" to={`/decisions?caseId=${encodeURIComponent(receipt.caseId)}&checkNo=${receipt.checkNo}`}>查看核账记录</Link>}
      {receipt.decisionId && hasAction("auditDecisions") &&
        <Link className="block text-sm text-brand underline" to={`/decisions/${encodeURIComponent(receipt.decisionId)}`}>查看原网关决定</Link>}
    </div>
  );
}
