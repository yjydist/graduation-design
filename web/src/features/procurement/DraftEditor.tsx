import { useId, useReducer, type FormEvent } from "react";
import { Loader2 } from "lucide-react";
import type { Draft, PurchaseProposalEdit } from "@/api/types";
import { ErrorState } from "@/components/patterns/ErrorState";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { PRODUCT_CATALOG, resolveProductLabel } from "@/domain/catalog";
import { MAX_DRAFT_DESCRIPTION_CODEPOINTS, validateDraft } from "@/domain/validation";
import { useActionRequest } from "@/hooks/useActionRequest";
import { formatApiError } from "@/lib/api-error";
import { MODE_LABELS } from "@/lib/domain-labels";
import { fromDatetimeLocalValue } from "@/lib/format";
import { createDraftForm, isDraftDirty, reduceDraftForm, type DraftFormField } from "./draftFormState";

const products = PRODUCT_CATALOG.map(({ productId }) => ({ value: productId, label: resolveProductLabel(productId) }));
const modes = (["RESOURCE_PREAUTH", "DOMAIN_AUTHORITY"] as const).map((value) => ({ value, label: MODE_LABELS[value] }));

export function DraftEditor({ draft, version, save, close }: {
  draft: Draft;
  version: number;
  save: (fields: PurchaseProposalEdit, signal: AbortSignal) => Promise<void>;
  close: () => void;
}) {
  const id = useId();
  const request = useActionRequest(draft.draftId);
  const [form, dispatch] = useReducer(reduceDraftForm, draft, createDraftForm);
  const { fields, fieldErrors, formError, pending } = form;
  const edit = (field: DraftFormField, value: string) => {
    if (field === "mode" && value !== "RESOURCE_PREAUTH" && value !== "DOMAIN_AUTHORITY") return;
    dispatch({ kind: "edit", field, value } as Parameters<typeof dispatch>[0]);
  };

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (!isDraftDirty(form)) return;
    const check = validateDraft({ ...fields, expiresAt: fromDatetimeLocalValue(fields.expiresAtLocal) });
    if (!check.ok) {
      dispatch({ kind: "invalid", errors: check.errors });
      return;
    }
    const signal = request.begin();
    if (!signal) return;
    dispatch({ kind: "pending" });
    try {
      const { productId, quantity, mode, maxAmountMinor, expiresAt, description } = check.fields;
      await save({ version, productId, quantity, mode, maxAmountMinor, expiresAt, description }, signal);
      if (!signal.aborted) close();
    } catch (cause) {
      if (signal.aborted) return;
      const error = formatApiError(cause);
      dispatch({ kind: "error", error: error.cancelled || error.sessionInvalidated ? null : error });
    } finally {
      request.finish(signal);
    }
  }

  const numbers = [
    { field: "quantity", label: "数量", type: "number", issue: fieldErrors.quantity },
    { field: "maxAmountMinor", label: "单笔上限 (分)", type: "number", issue: fieldErrors.maxAmountMinor },
    { field: "expiresAtLocal", label: "委托截止时间", type: "datetime-local", issue: fieldErrors.expiresAt },
  ] as const;

  return (
    <form aria-label="修改采购草稿" onSubmit={(event) => void submit(event)} noValidate className="space-y-4 rounded-lg border border-border p-4">
      <div className="grid gap-4 sm:grid-cols-2">
        <div className="space-y-1.5">
          <Label htmlFor={id + "-product"}>商品</Label>
          <Select value={fields.productId} items={products} disabled={pending}
            onValueChange={(value) => { if (value) edit("productId", value); }}>
            <SelectTrigger id={id + "-product"} className="w-full" aria-required="true"><SelectValue /></SelectTrigger>
            <SelectContent>{products.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}</SelectContent>
          </Select>
        </div>
        <div className="space-y-1.5">
          <Label htmlFor={id + "-mode"}>授权模式</Label>
          <Select value={fields.mode} items={modes} disabled={pending}
            onValueChange={(value) => { if (value) edit("mode", value); }}>
            <SelectTrigger id={id + "-mode"} className="w-full" aria-required="true"><SelectValue /></SelectTrigger>
            <SelectContent>{modes.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}</SelectContent>
          </Select>
        </div>
        {numbers.map(({ field, label, type, issue }) => {
          const fieldId = id + "-" + field;
          return (
            <div key={field} className="min-w-0 space-y-1.5">
              <Label htmlFor={fieldId}>{label}</Label>
              <Input id={fieldId} type={type} value={fields[field]} onChange={(event) => edit(field, event.target.value)}
                disabled={pending} required step={1} min={type === "number" ? 1 : undefined}
                aria-invalid={Boolean(issue)} aria-describedby={issue ? fieldId + "-error" : undefined} />
              {issue && <p id={fieldId + "-error"} role="alert" className="text-xs text-destructive">{issue}</p>}
            </div>
          );
        })}
      </div>
      <div className="space-y-1.5">
        <Label htmlFor={id + "-description"}>任务说明</Label>
        <Textarea id={id + "-description"} value={fields.description} onChange={(event) => edit("description", event.target.value)}
          disabled={pending} required aria-invalid={Boolean(fieldErrors.description)} aria-describedby={id + "-description-hint"} />
        <p id={id + "-description-hint"} role={fieldErrors.description ? "alert" : undefined} className="text-xs text-muted-foreground">
          {fieldErrors.description ?? `最多 ${MAX_DRAFT_DESCRIPTION_CODEPOINTS} 个字符.`}
        </p>
      </div>
      {formError && <ErrorState {...formError} title="草稿保存失败" />}
      <div className="flex flex-wrap justify-end gap-2">
        <Button type="button" variant="ghost" onClick={close} disabled={pending}>放弃修改</Button>
        <Button type="submit" variant="secondary" disabled={pending || !isDraftDirty(form)}>
          {pending && <Loader2 className="size-4 animate-spin" aria-hidden="true" />}
          {pending ? "正在保存..." : "保存草稿"}
        </Button>
      </div>
    </form>
  );
}
