import { Link } from "react-router-dom";
import type { RunProgress } from "@/api/types";
import { ErrorState } from "@/components/patterns/ErrorState";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Skeleton } from "@/components/ui/skeleton";
import { statusBadgeProps } from "@/domain/status";
import { useAuth } from "@/features/auth/useAuth";
import { usePollingResource } from "@/hooks/usePollingResource";
import { formatUnixSeconds } from "@/lib/format";

const phases: Record<RunProgress["phase"], string> = {
  REGISTERING: "登记任务",
  GRANT_DELIVERY: "交付授权",
  QUEUED: "等待认领",
  CLAIMED: "已认领, 尚未完成",
  DELEGATING: "A1 已认领, 转委托待完成",
  REASSIGNING: "A1 正在改派",
  HANDED_OFF: "已交付派单",
  QUOTING: "正在询价",
  QUOTED: "报价已核对",
  ORDERING: "准备原订单",
  RETRY_WAIT: "等待重试",
  NEEDS_ATTENTION: "需要处理",
  AUTHORIZATION_PAUSED: "授权已暂停",
  AUTHORIZATION_INACTIVE: "授权已失效",
  RECONCILING: "核账中",
  FINALIZING: "正在核对定案",
  FINAL: "已定案",
};

const failures: Record<NonNullable<RunProgress["lastFailure"]>, string> = {
  WORKER_RELEASED: "工作进程释放了派单",
  LEASE_EXPIRED: "工作进程租约已到期",
  MODEL_ENDED_EARLY: "模型提前结束, 本次工作尚未完成",
  MODEL_REQUEST_FAILED: "模型请求失败",
  COMPLETION_UNCERTAIN: "结案响应尚未核对",
};

export function RunProgressPanel({ runId, inConversation = false }: { runId: string; inConversation?: boolean }) {
  const { backendApi } = useAuth();
  const resource = usePollingResource(runId, (signal, id) => backendApi.getRunProgress(id, signal), {
    intervalMs: 2500, shouldPoll: (progress) => progress.phase !== "FINAL",
  });
  const progress = resource.data;
  const error = resource.error;
  if (!progress && resource.loading) return <Skeleton className="h-16 w-full" />;
  if (!progress) {
    return error && !error.cancelled && !error.sessionInvalidated
      ? <ErrorState {...error} title="无法读取执行进度" onRetry={resource.refresh} retrying={resource.refreshing} />
      : null;
  }

  const previous = progress.previousReconciliation;

  return (
    <div className="space-y-2 rounded-lg border border-border bg-card p-3 text-sm" aria-label="执行进度">
      <div className="flex flex-wrap items-center gap-2" role="status">
        <StatusBadge label={phases[progress.phase]} tone={progress.phase === "NEEDS_ATTENTION" ? "warning" : "neutral"} />
        {progress.phase === "FINAL" && progress.businessStatus !== "DECIDED" &&
          <StatusBadge {...statusBadgeProps("run", progress.businessStatus)} />}
        {progress.actorRole && <span>{progress.actorRole}</span>}
        {progress.attempt && progress.attemptLimit && <span className="text-xs text-muted-foreground">尝试 {progress.attempt}/{progress.attemptLimit}</span>}
      </div>
      {progress.peerUnavailable && <p className="text-muted-foreground">B 域新进度暂不可用. 当前显示已核对的记录.</p>}
      {progress.lastFailure && progress.phase !== "FINAL" && <p className="text-muted-foreground">{failures[progress.lastFailure]}</p>}
      {progress.nextRetryAt && <p>下次可认领 {formatUnixSeconds(Date.parse(progress.nextRetryAt) / 1000)}</p>}
      {progress.canRetry && <p>{inConversation
        ? "可在对话中请求重试此运行."
        : <Link className="text-brand underline" to="/assistant">在 Agent 中请求重试</Link>}</p>}
      {progress.orderId && <p className="break-all">{progress.phase === "FINAL" ? "已成单" : "订单"} {progress.orderId}</p>}
      {progress.caseId && <p className="break-all">核账案 {progress.caseId}</p>}
      {previous && <p className="break-all">
        原执行人 {previous.actorRole ?? previous.actor} {previous.pending ? "核账中" : "核账记录"}{previous.caseId ? ` ${previous.caseId}` : ""}
      </p>}
      {progress.businessStatus === "OUTCOME_UNKNOWN" && progress.phase !== "RECONCILING" && !previous?.pending &&
        <p className="text-muted-foreground">原订单结果待核对.</p>}
      {progress.code && <p className="break-all font-mono text-xs">{progress.code}</p>}
      {progress.decisionId && <Link className="text-brand underline" to={`/runs/${encodeURIComponent(runId)}?decisionId=${encodeURIComponent(progress.decisionId)}`}>查看原决定证据</Link>}
    </div>
  );
}
