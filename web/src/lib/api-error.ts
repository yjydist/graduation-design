import { ApiError } from "@/api/client";
import type { ErrorCode } from "@/api/types";

const messages = {
  ALREADY_REVOKED: "该记录已撤销.",
  AMOUNT_LIMIT_EXCEEDED: "订单金额超过授权限额.",
  AMOUNT_MISMATCH: "订单金额与可信报价不一致.",
  ANCESTOR_INACTIVE: "上游委托已失效.",
  ASSISTANT_TIMEOUT: "助手请求超时, 请重试.",
  ASSISTANT_UPSTREAM_FAILED: "助手服务调用失败, 请重试.",
  ASSISTANT_NOT_CONFIGURED: "助手暂不可用, 请稍后重试.",
  AUDIT_FORBIDDEN: "当前账号无权查看审计记录.",
  AUTHORIZATION_MODE_MISMATCH: "请求与任务的授权模式不一致.",
  BINDING_MISMATCH: "请求与已登记的对象不一致.",
  CHALLENGE_EXPIRED: "请求挑战已过期.",
  CHALLENGE_MISMATCH: "请求挑战与当前请求不匹配.",
  CHALLENGE_REPLAY: "该请求挑战已使用.",
  CHALLENGE_UNKNOWN: "未找到对应的请求挑战.",
  COMMIT_INVALID: "链上交易未获有效确认.",
  CONTEXT_STALE: "可信上下文暂不可用或已过期.",
  CREDENTIAL_STATUS_INVALID: "凭证已失效.",
  CSRF_INVALID: "安全令牌校验未通过, 请刷新页面后重试.",
  DELEGATION_EXPANSION: "子委托超出上游授权范围.",
  DELIVERY_CONFLICT: "提交材料与原交付记录不一致.",
  DID_DOCUMENT_MISMATCH: "身份文档与已登记的信息不一致.",
  DID_KEY_PURPOSE_INVALID: "身份密钥不具备所需用途.",
  DOMAIN_CERTIFICATION_INVALID: "域认证无效.",
  DOMAIN_INACTIVE: "该域当前未激活.",
  DRAFT_VERSION_CONFLICT: "草稿版本已更新, 请重新加载当前草稿核对后再确认.",
  PROPOSAL_EXPIRED: "操作卡已过期. 请在对话中重新准备.",
  PROPOSAL_VERSION_CONFLICT: "操作卡版本已变更. 请核对当前版本.",
  ENDORSEMENT_REJECTED: "链上交易背书被拒绝.",
  GRANT_CHAIN_INVALID: "委托链校验未通过.",
  GRANT_EXPIRED: "委托已过期.",
  GRANT_INACTIVE: "委托当前未生效.",
  GRANT_STATE_CONFLICT: "当前委托状态不允许该变更.",
  HOLDER_MISMATCH: "凭证持有者与请求主体不一致.",
  IDEMPOTENCY_CONFLICT: "检测到重复提交键与输入不一致, 请刷新页面后重试.",
  IDENTITY_INACTIVE: "该身份当前未激活.",
  IDENTITY_MANAGEMENT_FORBIDDEN: "当前账号角色无权执行该操作.",
  IDENTITY_RECOVERY_FORBIDDEN: "当前账号无权恢复该身份.",
  IDENTITY_STATE_CONFLICT: "当前身份状态不允许该变更.",
  ID_ALREADY_USED: "该登记 ID 已被使用.",
  INTERNAL_ERROR: "本域后端服务发生错误, 请稍后重试.",
  INVALID_DISCLOSURE: "凭证披露校验未通过.",
  INVALID_MCP_TOKEN: "MCP 令牌或参数无效.",
  INVALID_SCHEMA: "提交内容不符合接口要求, 请检查后重试.",
  INVALID_STATE: "当前状态不允许该操作.",
  INVALID_STRUCTURE: "提交内容的结构无效.",
  ISSUER_SCOPE_INVALID: "签发方超出获准的签发范围.",
  KEY_VERSION_STALE: "身份密钥版本已更新.",
  LINK_APPROVAL_FORBIDDEN: "当前账号无权审批该关联.",
  LINK_PROOF_INVALID: "身份关联证明校验未通过.",
  LINK_PROPOSAL_MISMATCH: "身份关联提案与已登记记录不一致.",
  LINK_STATE_CONFLICT: "当前身份关联状态不允许该操作.",
  LOGIN_FAILED: "账号或密码无效, 请核对后重新输入.",
  MATERIAL_INVALID: "提交材料校验未通过.",
  MATERIAL_NOT_SYNCED: "所需材料正在同步, 请稍后重试.",
  MCP_BEARER_REQUIRED: "需要有效的 MCP 令牌.",
  MCP_SCOPE_FORBIDDEN: "当前主体不能授予所选工具权限.",
  METHOD_NOT_ALLOWED: "此接口不支持该请求方法.",
  MISSING_DEPENDENCY: "缺少所需的登记记录.",
  NOT_FOUND: "未找到对应记录, 请核对编号及访问权限.",
  OPERATION_UNKNOWN: "未找到该操作记录, 请确认操作 ID 属于本域且有权查看.",
  PATH_INVALID: "委托路径校验未通过.",
  PAYLOAD_TOO_LARGE: "提交内容超过接口大小限制.",
  POLICY_DENIED: "当前请求未通过授权策略.",
  PRICE_UNAVAILABLE: "供应商当前无法提供该商品的价格.",
  QUOTE_EXPIRED: "报价已过期, 请重新询价.",
  QUOTE_SCOPE_MISMATCH: "报价与当前采购请求不匹配.",
  RECOVERY_PROOF_INVALID: "身份恢复证明校验未通过.",
  REGISTRATION_PROOF_INVALID: "登记证明校验未通过.",
  ROOT_AUTHORITY_INVALID: "根委托签发方无效.",
  SESSION_REQUIRED: "当前会话已失效, 请重新登录本域工作台.",
  SIGNATURE_INVALID: "请求签名校验未通过.",
  STATE_CHANGED: "链上状态版本已变更, 请刷新最新状态后重新提交.",
  STATE_STALE: "本域账本状态已过期, 请稍后重试.",
  STATE_UNAVAILABLE: "本域后端或账本状态暂不可用, 请稍后重试.",
  TASK_INACTIVE: "采购任务当前未生效.",
  TASK_SCOPE_MISMATCH: "请求超出采购任务授权范围.",
  TASK_STATE_CONFLICT: "当前采购任务状态不允许该变更.",
  TRUST_MANAGEMENT_FORBIDDEN: "当前账号无权管理信任登记.",
  UNAUTHORIZED: "当前主体未获授权执行该操作.",
  UNSUPPORTED_MEDIA_TYPE: "接口要求使用 JSON 请求内容.",
} satisfies Record<ErrorCode, string>;

const clientMessages = new Map([
  ["NETWORK_ERROR", "无法连接本域后端服务, 请检查网络或容器状态后重试."],
  ["INVALID_RESPONSE", "服务端返回了空响应或非 JSON 数据."],
]);

export interface FormattedApiError {
  message: string;
  code?: string;
  requestId?: string;
  decisionId?: string;
  isUnauthorized: boolean;
  sessionInvalidated: boolean;
  cancelled: boolean;
}

export function formatApiError(error: unknown): FormattedApiError {
  if (error instanceof ApiError) {
    const message = Object.hasOwn(messages, error.code)
      ? messages[error.code as ErrorCode]
      : clientMessages.get(error.code) ?? (error.message || `请求失败 (HTTP ${error.status}).`);
    return {
      message,
      code: error.code,
      requestId: error.requestId ?? undefined,
      decisionId: error.decisionId ?? undefined,
      isUnauthorized: error.status === 401,
      sessionInvalidated: error.sessionInvalidated,
      cancelled: false,
    };
  }
  const cancelled = error instanceof Error && error.name === "AbortError";
  return {
    message: cancelled
      ? "请求已取消."
      : (error instanceof Error && error.message) || "发生未知错误, 请稍后重试.",
    isUnauthorized: false,
    sessionInvalidated: false,
    cancelled,
  };
}

export function formatErrorReferences(error: Pick<FormattedApiError, "code" | "requestId" | "decisionId">) {
  return [
    error.code && `错误码: ${error.code}`,
    error.requestId && `请求 ID: ${error.requestId}`,
    error.decisionId && `决定 ID: ${error.decisionId}`,
  ].filter(Boolean).join(" | ");
}
