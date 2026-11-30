import type { RunStep } from "@/api/types";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { statusBadgeProps } from "@/domain/status";
import { resolveStageLabel } from "@/lib/domain-labels";
import { formatUnixSeconds } from "@/lib/format";

export function RunStepsList({ steps }: { steps: RunStep[] }) {
  if (!steps.length) {
    return (
      <p className="py-4 text-sm text-muted-foreground">
        尚未产生链上登记或交付步骤, 请稍候自动刷新.
      </p>
    );
  }

  return (
    <ol className="space-y-3">
      {steps.map((step, index) => (
        <li
          key={`${step.stage}-${step.at}-${index}`}
          className="space-y-3 rounded-lg border border-border bg-background p-4"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <span className="text-sm font-semibold text-foreground">
                {resolveStageLabel(step.stage)}
              </span>
              <span className="text-xs tabular-nums text-muted-foreground">
                {formatUnixSeconds(step.at)}
              </span>
            </div>
            <StatusBadge {...statusBadgeProps("step", step.status)} />
          </div>

          <KeyValueList
            columns={2}
            omitEmpty
            items={[
              { label: "操作 ID", value: step.operationId, mono: true, copyText: step.operationId },
              { label: "原交易 txId", value: step.txId, mono: true, copyText: step.txId },
              { label: "委托 ID", value: step.grantId, mono: true, copyText: step.grantId },
              { label: "入块校验码", value: step.validationCode, mono: true },
              { label: "结果码", value: step.code, mono: true },
            ]}
          />
        </li>
      ))}
    </ol>
  );
}
