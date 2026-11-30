import type { GrantStatus, OperationStatus, RunStatus, RunStep } from "@/api/types";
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
  FAILED: failed,
  MODEL_STOPPED: { label: "模型已停止", tone: "warning" },
  GATEWAY_DENIED: denied,
  OUTCOME_UNKNOWN: unknown,
  DECIDED: { label: "已定案", tone: "success" },
} satisfies Record<RunStatus, StatusBadgeProps>;

const runStatusOrder = [
  "PENDING", "DECIDED", "GATEWAY_DENIED", "OUTCOME_UNKNOWN", "MODEL_STOPPED", "FAILED",
] as const satisfies readonly RunStatus[];

export const RUN_STATUS_OPTIONS = runStatusOrder.map((value) => ({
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
const revoked = { label: "已撤销", tone: "destructive" } as const;
const expired = { label: "已过期", tone: "destructive" } as const;

const grantControlStatuses = {
  ACTIVE: active,
  SUSPENDED: { label: "已暂停", tone: "warning" },
} satisfies Record<GrantStatus, StatusBadgeProps>;

const decisions = {
  ALLOW: { label: "已放行", tone: "success" },
  DENY: denied,
  REJECTED: denied,
  UNKNOWN: unknown,
} satisfies Dictionary;

const statusByDomain = {
  run: runs,
  step: steps,
  operation: operations,
  grant: { ...grantControlStatuses, REVOKED: revoked, EXPIRED: expired },
  identity: { ACTIVE: active, REVOKED: revoked, EXPIRED: expired, SUSPENDED: grantControlStatuses.SUSPENDED },
  disclosure: { ACTIVE: active, VALID: active, REVOKED: revoked, EXPIRED: expired },
  decision: decisions,
  order: { CREATED: { label: "已创建", tone: "success" }, COMPLETED: runs.DECIDED },
  quote: { ALLOW: decisions.ALLOW, DENY: denied, VALID: active, EXPIRED: expired },
  trace: {
    ...decisions,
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
