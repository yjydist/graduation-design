import { useMemo, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import {
  FilePlus2,
  MoreHorizontal,
  RefreshCw,
  ShoppingBag,
} from "lucide-react";
import type { Run } from "@/api/types";
import {
  DataTable,
  type DataTableColumn,
} from "@/components/patterns/DataTable";
import { EmptyState } from "@/components/patterns/EmptyState";
import { ErrorState } from "@/components/patterns/ErrorState";
import { FilterBar } from "@/components/patterns/FilterBar";
import { PageHeader } from "@/components/patterns/PageHeader";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { RUN_STATUS_OPTIONS, statusBadgeProps } from "@/domain/status";
import { useAuth } from "@/features/auth/useAuth";
import { useAsyncResource } from "@/hooks/useAsyncResource";
import {
  MODE_LABELS,
  resolveModeLabel,
  resolveStageLabel,
} from "@/lib/domain-labels";
import {
  formatMinorAmount,
  formatUnixSeconds,
  truncateMiddle,
} from "@/lib/format";
import { cn } from "@/lib/utils";

const ALL_FILTER = "__ALL__";

const STATUS_FILTER_OPTIONS = [
  { value: ALL_FILTER, label: "全部状态" },
  ...RUN_STATUS_OPTIONS,
] as const;

const MODE_FILTER_OPTIONS = [
  { value: ALL_FILTER, label: "全部授权模式" },
  {
    value: "RESOURCE_PREAUTH",
    label: MODE_LABELS.RESOURCE_PREAUTH,
  },
  {
    value: "DOMAIN_AUTHORITY",
    label: MODE_LABELS.DOMAIN_AUTHORITY,
  },
] as const;

export function RunsListPage() {
  const navigate = useNavigate();

  const { backendApi } = useAuth();
  const [search, setSearch] = useState("");
  const [statusFilter, setStatusFilter] = useState<string>(ALL_FILTER);
  const [modeFilter, setModeFilter] = useState<string>(ALL_FILTER);
  const [cursors, setCursors] = useState<string[]>([]);
  const query = {
    search: search.trim(),
    status: statusFilter === ALL_FILTER ? undefined : statusFilter,
    mode: modeFilter === ALL_FILTER ? undefined : modeFilter,
    before: cursors.at(-1),
  };
  const { data, loading, refreshing, error, refresh } = useAsyncResource(
    JSON.stringify(query),
    (signal) => backendApi.listRuns(query, signal),
  );
  const runs = data?.runs ?? [];
  const visibleError = error && !error.sessionInvalidated && !error.cancelled ? error : null;
  const hasActiveFilters = Boolean(query.search || query.status || query.mode);
  const isTrueEmpty = !loading && !error && runs.length === 0 && !hasActiveFilters && cursors.length === 0;

  const resetFilters = () => {
    setSearch("");
    setStatusFilter(ALL_FILTER);
    setModeFilter(ALL_FILTER);
    setCursors([]);
  };

  const columns = useMemo<DataTableColumn<Run>[]>(
    () => [
      {
        key: "product",
        header: "商品 / 运行 ID",
        stickyFirst: true,
        sortable: true,
        sortValue: (run) => run.task?.productId || run.runId,
        cell: (run) => (
          <div className="min-w-44 py-1">
            <Link
              to={`/runs/${encodeURIComponent(run.runId)}`}
              className="rounded-sm font-medium text-foreground underline-offset-4 hover:text-brand hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background"
            >
              {run.task?.productId || run.runId}
            </Link>
            <p
              className="font-mono text-xs text-muted-foreground"
              title={run.runId}
            >
              {truncateMiddle(run.runId, 10, 8)}
            </p>
          </div>
        ),
      },
      {
        key: "mode",
        header: "授权模式",
        cell: (run) => (
          <span className="whitespace-nowrap text-xs text-foreground">
            {resolveModeLabel(run.task?.mode)}
          </span>
        ),
      },
      {
        key: "amount",
        header: "单笔上限",
        align: "right",
        sortable: true,
        sortValue: (run) => run.task?.maxAmountMinor ?? 0,
        cell: (run) => (
          <span className="whitespace-nowrap font-medium tabular-nums">
            {formatMinorAmount(run.task?.maxAmountMinor)}
          </span>
        ),
      },
      {
        key: "stage",
        header: "当前阶段",
        cell: (run) => (
          <span className="whitespace-nowrap text-xs text-muted-foreground">
            {resolveStageLabel(run.stage)}
          </span>
        ),
      },
      {
        key: "status",
        header: "运行状态",
        cell: (run) => <StatusBadge {...statusBadgeProps("run", run.status)} />,
      },
      {
        key: "confirmedAt",
        header: "确认时间",
        sortable: true,
        sortValue: (run) => run.confirmedAt,
        cell: (run) => (
          <span className="whitespace-nowrap text-xs tabular-nums text-muted-foreground">
            {formatUnixSeconds(run.confirmedAt, { includeSeconds: false })}
          </span>
        ),
      },
      {
        key: "actions",
        header: "操作",
        align: "right",
        cell: (run) => (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  aria-label={`打开运行 ${run.runId} 的操作菜单`}
                  className="size-9 rounded-lg"
                />
              }
            >
              <MoreHorizontal
                className="size-4"
                strokeWidth={2}
                aria-hidden="true"
              />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="rounded-xl">
              <DropdownMenuItem
                onClick={() =>
                  navigate(`/runs/${encodeURIComponent(run.runId)}`)
                }
              >
                查看运行详情与业务证据
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        ),
      },
    ],
    [navigate],
  );

  return (
    <div className="space-y-4">
      <PageHeader
        title="采购运行"
        description="查看当前采购员已确认的跨域采购任务, 委托执行阶段与实时结果."
        actions={
          <>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={loading || refreshing}
              onClick={refresh}
              className="h-9 gap-1.5 rounded-lg"
            >
              <RefreshCw
                className={cn("size-4", (loading || refreshing) && "animate-spin")}
                strokeWidth={2}
                aria-hidden="true"
              />
              <span>{refreshing ? "正在刷新..." : "刷新列表"}</span>
            </Button>
            {!isTrueEmpty && (
              <Button
                type="button"
                size="sm"
                onClick={() => navigate("/assistant")}
                className="h-9 gap-1.5 rounded-lg"
              >
                <FilePlus2
                  className="size-4"
                  strokeWidth={2}
                  aria-hidden="true"
                />
                <span>打开 Agent</span>
              </Button>
            )}
          </>
        }
      />

      <FilterBar
        searchValue={search}
        onSearchChange={(value) => {
          setSearch(value);
          setCursors([]);
        }}
        searchPlaceholder="按运行 ID, 任务 ID, 商品或说明筛选"
        searchAriaLabel="筛选采购运行"
        hasActiveFilters={hasActiveFilters}
        onReset={resetFilters}
      >
        <Select
          items={STATUS_FILTER_OPTIONS}
          value={statusFilter}
          onValueChange={(val) => {
            setStatusFilter(val ?? ALL_FILTER);
            setCursors([]);
          }}
        >
          <SelectTrigger
            aria-label="按状态筛选"
            className="h-9 w-40 rounded-lg"
          >
            <SelectValue placeholder="全部状态" />
          </SelectTrigger>
          <SelectContent>
            {STATUS_FILTER_OPTIONS.map((option) => (
              <SelectItem key={option.value} value={option.value}>
                {option.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>

        <Select
          items={MODE_FILTER_OPTIONS}
          value={modeFilter}
          onValueChange={(val) => {
            setModeFilter(val ?? ALL_FILTER);
            setCursors([]);
          }}
        >
          <SelectTrigger
            aria-label="按授权模式筛选"
            className="h-9 w-48 rounded-lg"
          >
            <SelectValue placeholder="全部授权模式" />
          </SelectTrigger>
          <SelectContent>
            {MODE_FILTER_OPTIONS.map((option) => (
              <SelectItem key={option.value} value={option.value}>
                {option.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </FilterBar>

      {data !== null && visibleError && (
        <ErrorState
          title="采购运行刷新失败"
          message={visibleError.message}
          code={visibleError.code}
          requestId={visibleError.requestId}
          decisionId={visibleError.decisionId}
          onRetry={refresh}
          retrying={refreshing}
        />
      )}

      <DataTable
        caption="已确认的采购运行列表"
        columns={columns}
        rows={runs}
        pageSize={100}
        rowKey={(run) => run.runId}
        loading={loading}
        error={data === null ? visibleError : null}
        onRetry={refresh}
        retrying={refreshing}
        emptyState={
          hasActiveFilters ? (
            <EmptyState
              icon={<ShoppingBag className="size-5" strokeWidth={2} />}
              title="没有符合筛选条件的运行记录"
              description="调整关键词或清除筛选条件以查看全部采购运行."
              action={
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={resetFilters}
                  className="rounded-lg"
                >
                  清除筛选条件
                </Button>
              }
            />
          ) : (
            <EmptyState
              icon={<ShoppingBag className="size-5" strokeWidth={2} />}
              title="还没有已确认的采购运行"
              description="填写并确认采购表单后, 可在此查看运行进度."
              action={
                <Button
                  type="button"
                  size="sm"
                  onClick={() => navigate("/assistant")}
                  className="gap-1.5 rounded-lg"
                >
                  <FilePlus2
                    className="size-4"
                    strokeWidth={2}
                    aria-hidden="true"
                  />
                  <span>打开 Agent</span>
                </Button>
              }
            />
          )
        }
      />
      {(cursors.length > 0 || data?.next) && (
        <nav aria-label="采购运行分页" className="flex items-center justify-end gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={cursors.length === 0}
            onClick={() => setCursors(cursors.slice(0, -1))}
          >
            上一页
          </Button>
          <span className="text-xs text-muted-foreground">第 {cursors.length + 1} 页</span>
          <Button
            variant="outline"
            size="sm"
            disabled={!data?.next || refreshing}
            onClick={() => {
              if (data?.next) setCursors([...cursors, data.next]);
            }}
          >
            下一页
          </Button>
        </nav>
      )}
    </div>
  );
}
