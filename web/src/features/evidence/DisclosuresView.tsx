import { EyeOff, ShieldCheck } from "lucide-react";
import type { DisclosureEvidence } from "@/api/types";
import { EmptyState } from "@/components/patterns/EmptyState";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Badge } from "@/components/ui/badge";
import { statusBadgeProps } from "@/domain/status";
import { EMPTY_PLACEHOLDER } from "@/lib/format";

export function DisclosuresView({ items }: { items: DisclosureEvidence[] }) {
  if (items.length === 0) {
    return (
      <EmptyState
        icon={<EyeOff className="size-5" strokeWidth={2} />}
        title="暂无凭证披露记录"
        description="跨域业务请求携带选择性披露身份凭证并通过校验后, 此处展示实际披露的最小声明集合."
      />
    );
  }

  return (
    <div className="space-y-4">
      <div className="flex items-start gap-2.5 rounded-lg border border-border bg-muted px-3.5 py-2.5 text-xs leading-5 text-muted-foreground">
        <ShieldCheck
          className="mt-0.5 size-4 shrink-0 text-brand"
          strokeWidth={2}
          aria-hidden="true"
        />
        <span>
          最小披露边界: 仅展示网关实际核验并采信的域 (domain)与角色 (role)声明, 未披露属性与密码学盐值严格隔离在签发与持有端.
        </span>
      </div>

      <ol className="space-y-3">
        {items.map((item, idx) => (
          <li
            key={`${item.credentialId}-${item.decisionId}-${idx}`}
            className="space-y-3 rounded-lg border border-border bg-background p-4"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-xs font-medium text-muted-foreground">
                  已披露声明: 
                </span>
                <Badge variant="secondary" className="text-xs">
                  域: {item.disclosed.domain ?? EMPTY_PLACEHOLDER}
                </Badge>
                <Badge variant="secondary" className="text-xs">
                  角色: {item.disclosed.role ?? EMPTY_PLACEHOLDER}
                </Badge>
              </div>
              <StatusBadge {...statusBadgeProps("disclosure", item.status)} />
            </div>

            <KeyValueList
              columns={2}
              items={[
                {
                  label: "凭证 ID",
                  value: item.credentialId,
                  mono: true,
                  copyText: item.credentialId,
                },
                {
                  label: "主体 DID",
                  value: item.subjectDid,
                  mono: true,
                  copyText: item.subjectDid,
                },
                {
                  label: "签发者 DID",
                  value: item.issuerDid,
                  mono: true,
                  copyText: item.issuerDid,
                },
                {
                  label: "密钥版本 (主体 / 签发者)",
                  value: `v${item.subjectKeyVersion} / v${item.issuerKeyVersion}`,
                  mono: true,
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
    </div>
  );
}
