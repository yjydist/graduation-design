import { Receipt } from "lucide-react";
import type { Order, PurchaseEvidence, Quote } from "@/api/types";
import { DataTable, type DataTableColumn } from "@/components/patterns/DataTable";
import { EmptyState } from "@/components/patterns/EmptyState";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { PRODUCT_CATALOG, resolveProductLabel } from "@/domain/catalog";
import { statusBadgeProps } from "@/domain/status";
import {
  EMPTY_PLACEHOLDER,
  formatInteger,
  formatMinorAmount,
  formatUnixSeconds,
  truncateMiddle,
} from "@/lib/format";

const orderColumns: DataTableColumn<Order>[] = [
  {
    key: "orderId",
    header: "订单 ID",
    cellClassName: "font-mono text-xs",
    cell: ({ orderId }) => <span title={orderId}>{truncateMiddle(orderId, 10, 6)}</span>,
  },
  {
    key: "quoteId",
    header: "关联报价 ID",
    cellClassName: "font-mono text-xs text-muted-foreground",
    cell: ({ quoteId }) => <span title={quoteId}>{truncateMiddle(quoteId, 10, 6)}</span>,
  },
  {
    key: "totalAmountMinor",
    header: "订单总额",
    align: "right",
    cellClassName: "font-semibold",
    cell: ({ totalAmountMinor, currency }) => formatMinorAmount(totalAmountMinor, currency),
  },
  {
    key: "status",
    header: "状态",
    cell: ({ status }) => <StatusBadge {...statusBadgeProps("order", status)} />,
  },
  {
    key: "createdAt",
    header: "创建时间",
    cellClassName: "text-xs tabular-nums text-muted-foreground",
    cell: ({ createdAt }) => formatUnixSeconds(createdAt, { includeSeconds: false }),
  },
];

export function PurchaseView({
  purchase,
  ceilingMinor,
}: {
  purchase: PurchaseEvidence;
  ceilingMinor?: number;
}) {
  const quoteColumns: DataTableColumn<Quote>[] = [
    {
      key: "quoteId",
      header: "报价 ID",
      cellClassName: "font-mono text-xs",
      cell: ({ quoteId }) => <span title={quoteId}>{truncateMiddle(quoteId, 10, 6)}</span>,
    },
    {
      key: "productId",
      header: "商品 / 数量",
      cellClassName: "text-xs",
      cell: ({ productId, quantity }) => (
        <>
          <span className="font-mono">{productId}</span> x{" "}
          <span className="tabular-nums">{formatInteger(quantity)}</span>
        </>
      ),
    },
    {
      key: "unitPriceMinor",
      header: "单价",
      align: "right",
      cell: ({ unitPriceMinor, currency }) => formatMinorAmount(unitPriceMinor, currency),
    },
    {
      key: "totalAmountMinor",
      header: "总金额",
      align: "right",
      cellClassName: "font-semibold",
      cell: ({ totalAmountMinor, currency }) => formatMinorAmount(totalAmountMinor, currency),
    },
    {
      key: "ceiling",
      header: "上限对照",
      cell: ({ totalAmountMinor }) => {
        if (ceilingMinor === undefined) {
          return <span className="text-xs text-muted-foreground">{EMPTY_PLACEHOLDER}</span>;
        }
        return totalAmountMinor > ceilingMinor
          ? <StatusBadge label="超出单笔上限" tone="destructive" />
          : <StatusBadge label="在上限内" tone="success" />;
      },
    },
    {
      key: "validUntil",
      header: "有效期至",
      cellClassName: "text-xs tabular-nums text-muted-foreground",
      cell: ({ validUntil }) => formatUnixSeconds(validUntil, { includeSeconds: false }),
    },
  ];

  return (
    <div className="space-y-5">
      <div className="rounded-lg border border-border bg-muted p-4">
        <KeyValueList
          columns={3}
          items={[
            {
              label: "任务 ID",
              value: purchase.taskId,
              mono: true,
              copyText: purchase.taskId,
            },
            { label: "目标商品", value: purchase.productId, mono: true },
            {
              label: "采购数量 / 单笔上限",
              value: ceilingMinor === undefined
                ? `${formatInteger(purchase.quantity)} 件`
                : `${formatInteger(purchase.quantity)} 件 / 上限 ${formatMinorAmount(ceilingMinor)}`,
            },
          ]}
        />
      </div>

      <div className="space-y-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="text-sm font-semibold text-foreground">
            供应商报价记录 ({purchase.quotes.length})
          </h3>
          <span className="text-xs text-muted-foreground">
            对照 {PRODUCT_CATALOG.map(({ productId }) =>
              resolveProductLabel(productId),
            ).join(" / ")} 报价及授权单笔上限
          </span>
        </div>
        <DataTable
          caption="供应商报价明细"
          columns={quoteColumns}
          rows={purchase.quotes}
          rowKey={(quote) => quote.quoteId}
          emptyState={
            <EmptyState
              icon={<Receipt className="size-5" strokeWidth={2} />}
              title="等待供应商报价"
              description="B1 代理向 C 网关发起询价后, 此处展示报价金额与有效期."
            />
          }
        />
      </div>

      <div className="space-y-2.5">
        <h3 className="text-sm font-semibold text-foreground">
          C 主库成交订单 ({purchase.orders.length})
        </h3>
        <DataTable
          caption="成交订单明细"
          columns={orderColumns}
          rows={purchase.orders}
          rowKey={(order) => order.orderId}
          emptyState={
            <div className="bg-background px-4 py-5 text-sm text-muted-foreground">
              当前任务尚未生成成交订单. 可查看决策时间线, 核对是否因超限或委托暂停被 C 网关拒绝.
            </div>
          }
        />
      </div>
    </div>
  );
}
