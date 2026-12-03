import { useMemo, useState } from "react";
import { ClipboardList, RefreshCw } from "lucide-react";
import type { Dispatch } from "@/api/types";
import { DataTable, type DataTableColumn } from "@/components/patterns/DataTable";
import { EmptyState } from "@/components/patterns/EmptyState";
import { ErrorState } from "@/components/patterns/ErrorState";
import { FilterBar } from "@/components/patterns/FilterBar";
import { PageHeader } from "@/components/patterns/PageHeader";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { RunStepsList } from "@/features/procurement/RunStepsList";
import { ToolTracesList } from "@/features/procurement/ToolTracesList";
import { useAuth } from "@/features/auth/useAuth";
import { usePollingResource } from "@/hooks/usePollingResource";
import { resolveStageLabel } from "@/lib/domain-labels";
import { formatUnixSeconds, truncateMiddle } from "@/lib/format";

const noDispatches: Dispatch[] = [];
const statuses = {
  QUEUED: { label: "等待智能体认领", tone: "warning" },
  CLAIMED: { label: "已认领", tone: "brand" },
  COMPLETED: { label: "已完成", tone: "success" },
} as const;

function dispatchStatus(status: string) {
  return statuses[status as keyof typeof statuses] ?? { label: status, tone: "neutral" as const };
}

function dispatchKey(row: Dispatch) {
  return JSON.stringify([row.runId, row.grantId, row.phase]);
}

export function DispatchesPage() {
  const { backendApi } = useAuth();
  const queue = usePollingResource("local-dispatches", (signal) => backendApi.listDispatches(signal), {
    intervalMs: 5000, shouldPoll: () => true,
  });
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState("");
  const rows = queue.data ?? noDispatches;
  const visibleError = queue.error?.sessionInvalidated || queue.error?.cancelled ? null : queue.error;
  const filtered = useMemo(() => {
    const term = query.trim().toLowerCase();
    return term
      ? rows.filter((row) => [row.runId, row.taskId, row.actor, row.status].some((value) => value.toLowerCase().includes(term)))
      : rows;
  }, [rows, query]);
  const details = filtered.find((row) => dispatchKey(row) === selected);
  const columns: DataTableColumn<Dispatch>[] = [
    {
      key: "task", header: "任务", stickyFirst: true,
      cell: (row) => (
        <Button type="button" variant="ghost" size="sm" aria-pressed={dispatchKey(row) === selected}
          onClick={() => setSelected(dispatchKey(row))} className="font-mono text-xs" title={row.taskId}>
          {truncateMiddle(row.taskId, 10, 8)}
        </Button>
      ),
    },
    {
      key: "actor", header: "执行主体",
      cell: (row) => <span className="block min-w-36 max-w-56 break-all font-mono text-xs">{row.actor}</span>,
    },
    { key: "phase", header: "阶段", cell: (row) => resolveStageLabel(row.phase) },
    { key: "status", header: "状态", cell: (row) => (
      <div className="flex flex-wrap items-center gap-2">
        <StatusBadge {...dispatchStatus(row.status)} />
        {row.reconcileOnly && <span className="text-xs text-muted-foreground">仅可核账</span>}
      </div>
    ) },
    {
      key: "lease", header: "认领截止", sortable: true, sortValue: (row) => row.leaseUntil ?? 0,
      cell: (row) => <span className="whitespace-nowrap text-xs tabular-nums">{formatUnixSeconds(row.leaseUntil)}</span>,
    },
  ];

  return (
    <div className="space-y-6">
      <PageHeader title="协作派单" description="查看本域智能体认领和执行的跨域任务."
        actions={<Button type="button" variant="outline" disabled={queue.loading || queue.refreshing} onClick={queue.refresh}>
          <RefreshCw className="size-4" aria-hidden="true" />{queue.refreshing ? "正在刷新..." : "刷新队列"}
        </Button>}
      />
      <FilterBar searchValue={query} onSearchChange={(value) => { setQuery(value); setSelected(""); }}
        hasActiveFilters={Boolean(query.trim())} onReset={() => { setQuery(""); setSelected(""); }}
        searchPlaceholder="筛选任务, 运行, 执行主体或状态" searchAriaLabel="筛选协作派单" />
      {visibleError && rows.length > 0 && <ErrorState {...visibleError} title="队列刷新失败" onRetry={queue.refresh} />}
      <DataTable caption="B 域协作派单队列" rows={filtered} rowKey={dispatchKey} columns={columns}
        loading={queue.loading} error={rows.length ? null : visibleError} onRetry={queue.refresh} retrying={queue.refreshing}
        selectedRowKey={selected || null}
        emptyState={<EmptyState icon={<ClipboardList className="size-5" aria-hidden="true" />}
          title={query ? "未找到匹配派单" : "还没有跨域派单"}
          description={query ? "更改筛选条件后重试." : "A 域智能体交付委托后, 任务会出现在这里."}
        />}
      />
      {details && (
        <Card>
          <CardHeader>
            <CardTitle>执行轨迹</CardTitle>
            <p className="break-all font-mono text-xs text-muted-foreground">{details.taskId}</p>
          </CardHeader>
          <CardContent className="space-y-4">
            <RunStepsList steps={details.steps ?? []} />
            <ToolTracesList traces={details.traces ?? null} />
          </CardContent>
        </Card>
      )}
    </div>
  );
}
