import { AlertTriangle, Bot, Cpu, Terminal } from "lucide-react";
import type { ToolTrace } from "@/api/types";
import { EmptyState } from "@/components/patterns/EmptyState";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Badge } from "@/components/ui/badge";
import { statusBadgeProps } from "@/domain/status";
import { classifyToolTrace, type ClassifiedToolTrace } from "@/domain/traces";
import { formatInteger, formatMinorAmount } from "@/lib/format";

function traceStatus(outcome: ClassifiedToolTrace["outcome"]): string {
  switch (outcome.kind) {
    case "unknown": return "OUTCOME_UNKNOWN";
    case "decision": return outcome.code;
    case "failed": return "FAILED";
    case "returned": return "RETURNED";
  }
}

export function ToolTracesList({ traces }: { traces: ToolTrace[] | null }) {
  if (!traces?.length) {
    return (
      <EmptyState
        icon={<Terminal className="size-5" strokeWidth={2} />}
        title="尚未记录工具调用"
        description="A1 转委托与 B1 发起询价, 下单或后台自动核账后, 此处会显示已脱敏的调用轨迹."
      />
    );
  }

  return (
    <ol className="space-y-3">
      {traces.map((trace, index) => {
        const { origin, outcome, facts } = classifyToolTrace(trace);
        const service = origin === "service";
        const originLabel = service ? "服务调用 (step 0)" : `工具调用 #${trace.step}`;
        const toolName = trace.toolName === "model_result" ? "模型运行结果" : trace.toolName;
        return (
          <li
            key={`${trace.step}-${trace.toolName}-${index}`}
            className="space-y-3 rounded-lg border border-border bg-background p-4"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant={service ? "secondary" : "outline"} className="gap-1 text-xs">
                  {service ? (
                    <Cpu className="size-3.5" aria-hidden="true" />
                  ) : (
                    <Bot className="size-3.5 text-brand" aria-hidden="true" />
                  )}
                  <span>{originLabel}</span>
                </Badge>
                <span className="font-mono text-sm font-semibold text-foreground">
                  {toolName}
                </span>
              </div>
              <StatusBadge {...statusBadgeProps("trace", traceStatus(outcome))} />
            </div>

            {outcome.kind === "unknown" && (
              <div
                role="status"
                className="flex items-start gap-2 rounded-lg border border-warning bg-muted px-3 py-2 text-xs leading-5 text-warning-text"
              >
                <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
                <span>
                  业务结果未知 (OUTCOME_UNKNOWN / UNKNOWN). 请依据下方原委托 ID, 意图 ID 与决定 ID 核对后台自动核账与 C 网关最终状态.
                </span>
              </div>
            )}

            <KeyValueList
              columns={2}
              omitEmpty
              items={[
                { label: "调用来源", value: service ? "服务调用 (域间 HTTP / 探针 / 自动核账)" : originLabel },
                { label: "耗时", value: `${formatInteger(trace.durationMs)} ms` },
                { label: "原委托 ID (grantId)", value: facts.grantId, mono: true, copyText: facts.grantId },
                { label: "原意图 ID (actionId)", value: facts.actionId, mono: true, copyText: facts.actionId },
                { label: "原决定 ID (decisionId)", value: facts.decisionId, mono: true, copyText: facts.decisionId },
                { label: "操作 ID", value: facts.operationId, mono: true, copyText: facts.operationId },
                { label: "原交易 txId", value: facts.txId, mono: true, copyText: facts.txId },
                { label: "报价 ID", value: facts.quoteId, mono: true, copyText: facts.quoteId },
                { label: "订单 ID", value: facts.orderId, mono: true, copyText: facts.orderId },
                { label: "涉及金额", value: facts.totalAmountMinor === undefined ? undefined : formatMinorAmount(facts.totalAmountMinor) },
                { label: "错误码", value: facts.errorCode, mono: true },
                { label: "结果码", value: facts.code, mono: true },
                { label: "模型协议", value: facts.provider },
                { label: "请求模型", value: facts.requestedModel, mono: true },
                { label: "返回模型", value: facts.responseModel, mono: true },
              ]}
            />
          </li>
        );
      })}
    </ol>
  );
}
