import { useNavigate, useParams } from "react-router-dom";
import { PageHeader } from "@/components/patterns/PageHeader";
import { ErrorState } from "@/components/patterns/ErrorState";
import { Skeleton } from "@/components/ui/skeleton";
import { useAuth } from "@/features/auth/useAuth";
import { DraftEditor } from "@/features/procurement/DraftEditor";
import { useAsyncResource } from "@/hooks/useAsyncResource";

export function ProcurePage() {
  const { draftId } = useParams<{ draftId?: string }>();
  const navigate = useNavigate();
  const { backendApi } = useAuth();
  const draft = useAsyncResource(draftId ?? null, (signal) => {
    if (!draftId) throw new Error("Draft ID required");
    return backendApi.getDraft(draftId, signal);
  });
  const visibleError = draft.error?.sessionInvalidated || draft.error?.cancelled ? null : draft.error;

  return (
    <div className="max-w-2xl space-y-6">
      <PageHeader
        title="发起采购"
        description="选择商品, 授权模式和单笔上限, 核对草稿后启动跨域派单."
        breadcrumbs={[{ label: "采购运行", to: "/runs" }, { label: "发起采购" }]}
      />
      {draftId && draft.loading && <Skeleton className="h-64 w-full rounded-xl" />}
      {visibleError && <ErrorState {...visibleError} title="无法加载采购草稿" onRetry={draft.refresh} retrying={draft.refreshing} />}
      {(!draftId || draft.data) && (
        <DraftEditor
          draft={draft.data ?? undefined}
          onUpdated={(updated) => {
            if (draftId === updated.draftId) {
              draft.replace(updated);
            } else {
              navigate(`/procure/${encodeURIComponent(updated.draftId)}`, { replace: true });
            }
          }}
          onConfirmed={(run) => navigate(`/runs/${encodeURIComponent(run.runId)}`)}
        />
      )}
    </div>
  );
}
