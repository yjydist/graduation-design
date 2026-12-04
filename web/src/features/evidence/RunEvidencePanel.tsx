import { Scale } from "lucide-react";
import type { RunEvidence } from "@/api/types";
import { EmptyState } from "@/components/patterns/EmptyState";
import { ErrorState } from "@/components/patterns/ErrorState";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { analyzeDelegations } from "@/domain/evidence";
import type { FormattedApiError } from "@/lib/api-error";
import { DecisionsTimelineView } from "./DecisionsTimelineView";
import { DelegationsView } from "./DelegationsView";
import { DisclosuresView } from "./DisclosuresView";
import { IdentityView } from "./IdentityView";
import { PurchaseView } from "./PurchaseView";

export interface RunEvidencePanelProps {
  evidence: RunEvidence | null;
  loading: boolean;
  error: FormattedApiError | null;
  onRetry: () => void;
  retrying?: boolean;
  canAuditDecisions: boolean;
  taskMaxAmountMinor?: number;
  showDecisions?: boolean;
}

/** Keeps the loaded evidence tabs mounted when a refresh reports an error. */
export function RunEvidencePanel({
  evidence,
  loading,
  error,
  onRetry,
  retrying,
  canAuditDecisions,
  taskMaxAmountMinor,
  showDecisions,
}: RunEvidencePanelProps) {
  if (loading && !evidence) {
    return (
      <Card>
        <CardHeader>
          <Skeleton className="h-5 w-40" />
          <Skeleton className="h-4 w-72" />
        </CardHeader>
        <CardContent className="space-y-3">
          <Skeleton className="h-9 w-full" />
          <Skeleton className="h-32 w-full" />
        </CardContent>
      </Card>
    );
  }

  const refreshError = error && (
    <ErrorState
      title={evidence ? "业务证据刷新失败" : "业务证据暂不可用"}
      message={error.message}
      code={error.code}
      requestId={error.requestId}
      decisionId={error.decisionId}
      onRetry={onRetry}
      retrying={retrying}
    />
  );

  if (!evidence) {
    return refreshError ?? (
      <Card>
        <CardContent className="p-0">
          <EmptyState
            icon={<Scale className="size-5" strokeWidth={2} />}
            title="等待业务证据投影"
            description="任务完成链上登记并进入跨域执行阶段后, 将自动汇聚五类业务证据."
          />
        </CardContent>
      </Card>
    );
  }

  const { hops, effectiveCeilingMinor } = analyzeDelegations(
    evidence.delegations,
    evidence.decisions,
    taskMaxAmountMinor,
  );

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-base font-semibold">
          五类角色可见业务证据
        </CardTitle>
        <CardDescription className="text-sm text-muted-foreground">
          依据链上真实登记, 委托交付与 C 网关结果实时投影, 与服务端权限边界严格一致.
        </CardDescription>
      </CardHeader>

      <CardContent className="space-y-4">
        {refreshError}
        <Tabs defaultValue={showDecisions ? "decisions" : "purchase"} className="space-y-4">
          <TabsList className="flex h-auto w-full flex-wrap justify-start gap-1">
            <TabsTrigger value="purchase">
              报价与订单 ({evidence.purchase.quotes.length}/
              {evidence.purchase.orders.length})
            </TabsTrigger>
            <TabsTrigger value="delegations">
              委托树 ({evidence.delegations.length})
            </TabsTrigger>
            <TabsTrigger value="decisions">
              决策时间线 ({evidence.decisions.length})
            </TabsTrigger>
            <TabsTrigger value="identity">
              身份与信任 ({evidence.identity.length})
            </TabsTrigger>
            <TabsTrigger value="disclosures">
              凭证披露 ({evidence.disclosures.length})
            </TabsTrigger>
          </TabsList>

          <TabsContent value="purchase">
            <PurchaseView
              purchase={evidence.purchase}
              ceilingMinor={effectiveCeilingMinor}
            />
          </TabsContent>

          <TabsContent value="delegations">
            <DelegationsView hops={hops} />
          </TabsContent>

          <TabsContent value="decisions">
            <DecisionsTimelineView
              items={evidence.decisions}
              canAuditDecisions={canAuditDecisions}
            />
          </TabsContent>

          <TabsContent value="identity">
            <IdentityView items={evidence.identity} />
          </TabsContent>

          <TabsContent value="disclosures">
            <DisclosuresView items={evidence.disclosures} />
          </TabsContent>
        </Tabs>
      </CardContent>
    </Card>
  );
}
