import { useParams, useSearchParams } from "react-router-dom";
import { AlertTriangle, RefreshCw } from "lucide-react";
import type { Run, RunEvidence } from "@/api/types";
import { ErrorState } from "@/components/patterns/ErrorState";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { PageHeader } from "@/components/patterns/PageHeader";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { resolveProductLabel } from "@/domain/catalog";
import { shouldPollRun } from "@/domain/run";
import { statusBadgeProps } from "@/domain/status";
import { useAuth } from "@/features/auth/useAuth";
import { RunEvidencePanel } from "@/features/evidence/RunEvidencePanel";
import { RunProgressPanel } from "@/features/procurement/RunProgressPanel";
import { RunStepsList } from "@/features/procurement/RunStepsList";
import { ToolTracesList } from "@/features/procurement/ToolTracesList";
import { usePollingResource } from "@/hooks/usePollingResource";
import { formatApiError, type FormattedApiError } from "@/lib/api-error";
import { resolveModeLabel, resolveStageLabel } from "@/lib/domain-labels";
import {
  EMPTY_PLACEHOLDER,
  formatInteger,
  formatMinorAmount,
  formatUnixSeconds,
  truncateMiddle,
} from "@/lib/format";
import { cn } from "@/lib/utils";

interface RunDetailData {
  run: Run;
  evidence: RunEvidence | null;
  evidenceError: FormattedApiError | null;
}

const POLL_INTERVAL_MS = 2500;

function visibleError(error: FormattedApiError | null): FormattedApiError | null {
  return error?.sessionInvalidated || error?.cancelled ? null : error;
}

export function RunDetailPage() {
  const { runId } = useParams<{ runId: string }>();
  return runId ? (
    <RunDetail key={runId} runId={runId} />
  ) : (
    <ErrorState message="未找到对应采购运行记录." />
  );
}

function RunDetail({ runId }: { runId: string }) {
  const { backendApi, hasAction } = useAuth();
  const [params] = useSearchParams();
  const decisionId = params.get("decisionId");
  const runResource = usePollingResource<RunDetailData>(
    runId,
    async (signal, id, previous) => {
      const [run, evidence] = await Promise.allSettled([
        backendApi.getRun(id, signal),
        backendApi.getRunEvidence(id, signal),
      ]);
      if (run.status === "rejected") throw run.reason;
      return {
        run: run.value,
        evidence: evidence.status === "fulfilled" ? evidence.value : previous?.evidence ?? null,
        evidenceError: evidence.status === "rejected"
          ? visibleError(formatApiError(evidence.reason))
          : null,
      };
    },
    { intervalMs: POLL_INTERVAL_MS, shouldPoll: ({ run }) => shouldPollRun(run) },
  );
  const run = runResource.data?.run;
  const runError = visibleError(runResource.error);

  return (
    <div className="space-y-6">
      <PageHeader
        title="采购运行详情"
        description={
          run
            ? `任务 ${truncateMiddle(run.taskId, 12, 8)} / ${resolveProductLabel(run.task.productId)} x ${run.task.quantity}`
            : "核对运行状态, 链上步骤, 已脱敏工具轨迹与五类业务证据."
        }
        breadcrumbs={[
          { label: "采购运行", to: "/runs" },
          { label: runId ? truncateMiddle(runId, 10, 8) : "运行详情" },
        ]}
        actions={
          <>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={runResource.loading || runResource.refreshing}
              onClick={runResource.refresh}
              className="h-9 gap-1.5 rounded-lg"
            >
              <RefreshCw
                className={cn("size-4", runResource.refreshing && "animate-spin")}
                strokeWidth={2}
                aria-hidden="true"
              />
              <span>{runResource.refreshing ? "正在刷新..." : "立即刷新"}</span>
            </Button>
          </>
        }
      />

      {runResource.loading && (
        <div className="grid grid-cols-1 gap-6 lg:grid-cols-12">
          <div className="space-y-4 lg:col-span-8">
            <Skeleton className="h-10 w-64" />
            <Skeleton className="h-64 w-full rounded-xl" />
          </div>
          <div className="space-y-4 lg:col-span-4">
            <Skeleton className="h-56 w-full rounded-xl" />
            <Skeleton className="h-56 w-full rounded-xl" />
          </div>
        </div>
      )}
      {runError && (
        <ErrorState
          title="无法加载采购运行详情"
          message={runError.message}
          code={runError.code}
          requestId={runError.requestId}
          decisionId={runError.decisionId}
          onRetry={runResource.refresh}
          retrying={runResource.refreshing}
        />
      )}
      {run && (
        <>
          {run.status === "WAITING_AGENT" && (!run.grantStatus || run.grantStatus === "ACTIVE") && (
            <div role="status" className="rounded-xl border border-warning bg-card p-4 text-sm">
              等待外部 MCP 智能体认领. 请从 MCP 接入页连接本域客户端.
            </div>
          )}
          {run.status === "OUTCOME_UNKNOWN" && (
            <div
              role="alert"
              className="flex items-start gap-3 rounded-xl border border-warning bg-card p-4 text-sm"
            >
              <AlertTriangle
                className="mt-0.5 size-5 shrink-0 text-warning-text"
                strokeWidth={2}
                aria-hidden="true"
              />
              <div className="space-y-1">
                <p className="font-semibold text-foreground">
                  当前业务结果未知 (OUTCOME_UNKNOWN)
                </p>
                <p className="text-xs leading-5 text-muted-foreground">
                  跨域请求在超时窗口内未取得终态响应.请结合下方工具轨迹中的原业务 ID (grantId, actionId, decisionId)与五类业务证据核对 C 网关实际定案.
                </p>
              </div>
            </div>
          )}

          <div className="grid grid-cols-1 gap-6 lg:grid-cols-12">
            {/* Primary 2/3 area */}
            <div className="space-y-6 lg:col-span-8">
              <Tabs defaultValue="evidence" className="space-y-4">
                <TabsList className="flex h-auto w-full flex-wrap justify-start gap-1 sm:w-fit">
                  <TabsTrigger value="evidence">五类业务证据</TabsTrigger>
                  <TabsTrigger value="traces">
                    工具轨迹 ({run.traces?.length ?? 0})
                  </TabsTrigger>
                  <TabsTrigger value="steps">
                    链上步骤 ({run.steps.length})
                  </TabsTrigger>
                </TabsList>

                <TabsContent value="evidence">
                  <RunEvidencePanel
                    key={decisionId ?? "evidence"}
                    showDecisions={Boolean(decisionId)}
                    evidence={runResource.data?.evidence ?? null}
                    loading={false}
                    error={runResource.data?.evidenceError ?? null}
                    onRetry={runResource.refresh}
                    retrying={runResource.refreshing}
                    taskMaxAmountMinor={run.task.maxAmountMinor}
                    canAuditDecisions={hasAction("auditDecisions")}
                  />
                </TabsContent>

                <TabsContent value="traces">
                  <Card>
                    <CardHeader>
                      <CardTitle className="text-base font-semibold">
                        已脱敏工具与服务调用轨迹
                      </CardTitle>
                      <CardDescription className="text-sm text-muted-foreground">
                        按记录顺序查看 MCP 工具调用及其结果.
                      </CardDescription>
                    </CardHeader>
                    <CardContent>
                      <ToolTracesList traces={run.traces ?? null} />
                    </CardContent>
                  </Card>
                </TabsContent>

                <TabsContent value="steps">
                  <Card>
                    <CardHeader>
                      <CardTitle className="text-base font-semibold">
                        链上登记与委托交付步骤
                      </CardTitle>
                      <CardDescription className="text-sm text-muted-foreground">
                        追踪任务登记, G0 / G1 签发交付及暂停/恢复委托的 Fabric 交易确认记录.
                      </CardDescription>
                    </CardHeader>
                    <CardContent>
                      <RunStepsList steps={run.steps} />
                    </CardContent>
                  </Card>
                </TabsContent>
              </Tabs>
            </div>

            {/* Secondary 1/3 metadata rail */}
            <aside className="space-y-6 lg:col-span-4">
              <RunProgressPanel runId={run.runId} />
              <Card>
                <CardHeader className="flex flex-row items-center justify-between gap-2">
                  <CardTitle className="text-base font-semibold">
                    运行状态
                  </CardTitle>
                  <StatusBadge {...statusBadgeProps("run", run.status)} />
                </CardHeader>
                <CardContent>
                  <KeyValueList
                    columns={1}
                    items={[
                      {
                        label: "运行 ID",
                        value: run.runId,
                        mono: true,
                        copyText: run.runId,
                      },
                      {
                        label: "任务 ID",
                        value: run.taskId,
                        mono: true,
                        copyText: run.taskId,
                      },
                      {
                        label: "当前阶段",
                        value: resolveStageLabel(run.stage),
                      },
                      {
                        label: "G1 委托状态",
                        value: run.grantStatus ? (
                          <StatusBadge {...statusBadgeProps("grant", run.grantStatus)} />
                        ) : (
                          EMPTY_PLACEHOLDER
                        ),
                      },
                      {
                        label: "G1 登记版本",
                        value:
                          run.grantRevision !== undefined
                            ? formatInteger(run.grantRevision)
                            : EMPTY_PLACEHOLDER,
                      },
                      {
                        label: "确认时间",
                        value: formatUnixSeconds(run.confirmedAt),
                      },
                    ]}
                  />
                </CardContent>
              </Card>

              <Card>
                <CardHeader>
                  <CardTitle className="text-base font-semibold">
                    已确认任务参数
                  </CardTitle>
                </CardHeader>
                <CardContent>
                  <KeyValueList
                    columns={1}
                    items={[
                      {
                        label: "商品编号",
                        value: run.task.productId,
                        mono: true,
                      },
                      {
                        label: "数量",
                        value: formatInteger(run.task.quantity),
                      },
                      {
                        label: "授权模式",
                        value: resolveModeLabel(run.task.mode),
                      },
                      {
                        label: "单笔上限",
                        value: formatMinorAmount(run.task.maxAmountMinor),
                      },
                      {
                        label: "截止时间",
                        value: formatUnixSeconds(run.task.expiresAt),
                      },
                      {
                        label: "受托者 DID",
                        value: run.task.delegateDid,
                        mono: true,
                        copyText: run.task.delegateDid,
                      },
                      {
                        label: "任务说明",
                        value: run.task.description,
                      },
                    ]}
                  />
                </CardContent>
              </Card>
            </aside>
          </div>
        </>
      )}

    </div>
  );
}
