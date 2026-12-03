import { EMPTY_PLACEHOLDER } from "@/lib/format";
import type { AuthorizationMode, DomainId, Role, RunStep } from "@/api/types";

export const DOMAIN_LABELS: Record<DomainId, string> = {
  A: "A 域 (买方)",
  B: "B 域 (代理)",
  C: "C 域 (卖方/网关)",
};

export const ROLE_LABELS: Record<Role, string> = {
  ADMIN: "域管理员",
  BUYER: "采购员",
  AUDITOR: "审计员",
};

export const MODE_LABELS: Record<AuthorizationMode, string> = {
  RESOURCE_PREAUTH: "RP / 供应商预授权",
  DOMAIN_AUTHORITY: "BM / 采购权威授权",
};

export const STAGE_LABELS: Record<RunStep["stage"], string> = {
  CONFIRMED: "已确认采购表单",
  REGISTER_TASK: "登记采购任务",
  DELIVER_G0: "签发及交付 G0",
  DELIVER_G1: "签发及交付 G1",
  EXECUTE: "A1 转委托与 B1 执行",
  SuspendGrant: "暂停 G1 委托",
  ResumeGrant: "恢复 G1 委托",
  RevokeGrant: "撤销 G1 委托",
};

export function resolveModeLabel(mode: string | null | undefined): string {
  if (!mode) return EMPTY_PLACEHOLDER;
  return MODE_LABELS[mode as AuthorizationMode] ?? mode;
}

export function resolveStageLabel(stage: string | null | undefined): string {
  if (!stage) return EMPTY_PLACEHOLDER;
  return Object.hasOwn(STAGE_LABELS, stage) ? STAGE_LABELS[stage as RunStep["stage"]] : stage;
}

export function resolveRoleLabel(role: string | null | undefined): string {
  if (!role) return EMPTY_PLACEHOLDER;
  return ROLE_LABELS[role as Role] ?? role;
}
