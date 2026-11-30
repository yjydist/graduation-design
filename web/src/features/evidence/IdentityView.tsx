import { KeyRound } from "lucide-react";
import type { IdentityEvidence } from "@/api/types";
import { EmptyState } from "@/components/patterns/EmptyState";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Badge } from "@/components/ui/badge";
import { statusBadgeProps } from "@/domain/status";
import { DOMAIN_LABELS } from "@/lib/domain-labels";
import { EMPTY_PLACEHOLDER } from "@/lib/format";

export function IdentityView({ items }: { items: IdentityEvidence[] }) {
  if (items.length === 0) {
    return (
      <EmptyState
        icon={<KeyRound className="size-5" strokeWidth={2} />}
        title="暂无身份与信任链证据"
        description="当网关完成跨域主体 DID, 密钥版本与域认证校验后, 完整信任链记录将呈现在此处."
      />
    );
  }

  return (
    <ol className="space-y-3">
      {items.map((item, idx) => (
        <li
          key={`${item.did}-${item.decisionId}-${idx}`}
          className="space-y-3 rounded-lg border border-border bg-background p-4"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant="secondary" className="text-xs">
                {item.kind}
              </Badge>
              {item.domainId && (
                <Badge variant="outline" className="text-xs">
                  {DOMAIN_LABELS[item.domainId]}
                </Badge>
              )}
              <span className="font-mono text-xs text-muted-foreground">
                密钥版本 v{item.keyVersion}
              </span>
            </div>
            <StatusBadge {...statusBadgeProps("identity", item.status)} />
          </div>

          <KeyValueList
            columns={2}
            items={[
              {
                label: "主体 DID",
                value: item.did,
                mono: true,
                copyText: item.did,
              },
              {
                label: "签发者 DID",
                value: item.issuerDid ?? EMPTY_PLACEHOLDER,
                mono: Boolean(item.issuerDid),
                copyText: item.issuerDid,
              },
              {
                label: "域认证 ID",
                value: item.certificationId ?? EMPTY_PLACEHOLDER,
                mono: Boolean(item.certificationId),
                copyText: item.certificationId,
              },
              {
                label: "域认证摘要",
                value: item.certificationDigest ?? EMPTY_PLACEHOLDER,
                mono: Boolean(item.certificationDigest),
                copyText: item.certificationDigest,
              },
              {
                label: "关联决定 ID",
                value: item.decisionId,
                mono: true,
                copyText: item.decisionId,
              },
            ]}
          />
        </li>
      ))}
    </ol>
  );
}
