import type {
  Decision,
  DecisionSummary,
  DelegationEvidence,
  DisclosureEvidence,
  GrantStatus,
  IdentityEvidence,
  OperationStatus,
  Order,
  RunStatus,
  RunStep,
} from "@/api/types";
import type { StatusTone } from "@/lib/status-tone";

type StatusBadgeProps = { label: string; tone: StatusTone };
type Dictionary = Readonly<Record<string, StatusBadgeProps>>;

const pending = { label: "待确认", tone: "warning" } as const;
const confirmed = { label: "已确认", tone: "success" } as const;
const failed = { label: "失败", tone: "destructive" } as const;
const denied = { label: "网关拒绝", tone: "destructive" } as const;
const unknown = { label: "业务结果未知", tone: "warning" } as const;

const runs = {
  PENDING: pending,
  WAITING_AGENT: { label: "等待智能体认领", tone: "warning" },
  PAUSED: { label: "委托已暂停", tone: "warning" },
  DECIDED: { label: "已定案", tone: "success" },
  GATEWAY_DENIED: denied,
  OUTCOME_UNKNOWN: unknown,
  MODEL_STOPPED: { label: "模型已停止", tone: "warning" },
  FAILED: failed,
  EXPIRED: { label: "已到期", tone: "neutral" },
} satisfies Record<RunStatus, StatusBadgeProps>;

export const RUN_STATUS_OPTIONS = (Object.keys(runs) as RunStatus[]).map((value) => ({
  value,
  label: runs[value].label,
}));

const steps = {
  ...runs,
  CONFIRMED: confirmed,
  DELIVERED: { label: "已交付", tone: "success" },
} satisfies Record<RunStep["status"], StatusBadgeProps>;

const operations = {
  PENDING: pending,
  CONFIRMED: confirmed,
  FAILED: failed,
} satisfies Record<OperationStatus, StatusBadgeProps>;

const active = { label: "有效", tone: "success" } as const;
const suspended = { label: "已暂停", tone: "warning" } as const;
const revoked = { label: "已撤销", tone: "destructive" } as const;

const grants = {
  ACTIVE: active,
  SUSPENDED: suspended,
  REVOKED: revoked,
} satisfies Record<GrantStatus | DelegationEvidence["status"], StatusBadgeProps>;

const identities = {
  ACTIVE: active,
  SUSPENDED: suspended,
  REVOKED: revoked,
} satisfies Record<NonNullable<IdentityEvidence["status"]>, StatusBadgeProps>;

const disclosures = {
  ACTIVE: active,
  REVOKED: revoked,
} satisfies Record<NonNullable<DisclosureEvidence["status"]>, StatusBadgeProps>;

const decisions = {
  ALLOW: { label: "已放行", tone: "success" },
  DENY: denied,
  REJECTED: denied,
} satisfies Record<Decision["outcome"] | DecisionSummary["outcome"], StatusBadgeProps>;

const orders = {
  CREATED: { label: "已创建", tone: "success" },
} satisfies Record<Order["status"], StatusBadgeProps>;

const statusByDomain = {
  run: runs,
  step: steps,
  operation: operations,
  grant: grants,
  identity: identities,
  disclosure: disclosures,
  decision: decisions,
  order: orders,
  trace: {
    ...decisions,
    UNKNOWN: unknown,
    OUTCOME_UNKNOWN: unknown,
    FAILED: failed,
    RETURNED: { label: "已返回", tone: "success" },
  },
} satisfies Record<string, Dictionary>;

export function statusBadgeProps(domain: keyof typeof statusByDomain, value?: string | null): StatusBadgeProps {
  const dictionary: Dictionary = statusByDomain[domain];
  const key = value?.trim().toUpperCase();
  return key && Object.hasOwn(dictionary, key)
    ? dictionary[key]!
    : { label: value?.trim() || "\u2014", tone: "neutral" };
}
