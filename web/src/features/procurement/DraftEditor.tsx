import { useReducer, type ComponentProps, type FormEvent, type ReactNode } from "react";
import { CheckCircle2, Loader2, Save } from "lucide-react";
import type { Draft, Run } from "@/api/types";
import { ConfirmDialog } from "@/components/patterns/ConfirmDialog";
import { DisabledReasonTooltip } from "@/components/patterns/DisabledReasonTooltip";
import { ErrorState } from "@/components/patterns/ErrorState";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { PRODUCT_CATALOG, resolveCatalogProduct, resolveProductLabel } from "@/domain/catalog";
import {
  MAX_DRAFT_DESCRIPTION_CODEPOINTS,
  countCodePoints,
  validateDraft,
} from "@/domain/validation";
import { useAuth } from "@/features/auth/useAuth";
import { useActionRequest } from "@/hooks/useActionRequest";
import { formatApiError } from "@/lib/api-error";
import { MODE_LABELS } from "@/lib/domain-labels";
import {
  EMPTY_PLACEHOLDER,
  formatMinorAmount,
  formatUnixSeconds,
  fromDatetimeLocalValue,
} from "@/lib/format";
import { notify } from "@/lib/notify";
import { cn } from "@/lib/utils";
import { createDraftForm, isDraftDirty, reduceDraftForm, type DraftFormField } from "./draftFormState";

export interface DraftEditorProps {
  draft?: Draft;
  onUpdated: (draft: Draft) => void;
  onConfirmed: (run: Run) => void;
}

const MODE_OPTIONS = [
  {
    value: "RESOURCE_PREAUTH",
    label: MODE_LABELS.RESOURCE_PREAUTH,
  },
  {
    value: "DOMAIN_AUTHORITY",
    label: MODE_LABELS.DOMAIN_AUTHORITY,
  },
] as const;

const PRODUCT_OPTIONS: Array<{ value: string; label: string }> =
  PRODUCT_CATALOG.map(({ productId }) => ({
    value: productId,
    label: resolveProductLabel(productId),
  }));

/** Keeps edits on the draft revision they were made against. */
export function DraftEditor(props: DraftEditorProps) {
  return (
    <DraftEditorForm key={JSON.stringify([props.draft?.draftId, props.draft?.version])} {...props} />
  );
}

function DraftEditorForm({ draft, onUpdated, onConfirmed }: DraftEditorProps) {
  const { backendApi } = useAuth();
  const request = useActionRequest(draft?.draftId ?? "new-draft");
  const [form, dispatch] = useReducer(reduceDraftForm, draft, createDraftForm);
  const { fields, fieldErrors, formError, confirmOpen } = form;
  const { productId, quantity, mode, maxAmountMinor, expiresAtLocal, delegateDid, description } = fields;
  const saving = form.pending === "save";
  const confirming = form.pending === "confirm";
  const dirty = isDraftDirty(form);
  const editField = (field: DraftFormField, value: string) => {
    if (field === "mode") {
      if (value === "RESOURCE_PREAUTH" || value === "DOMAIN_AUTHORITY") {
        dispatch({ kind: "edit", field, value });
      }
      return;
    }
    dispatch({ kind: "edit", field, value });
  };

  const productOptions = resolveCatalogProduct(productId)
    ? PRODUCT_OPTIONS
    : [...PRODUCT_OPTIONS, { value: productId, label: productId }];

  const descCount = countCodePoints(description);
  const descOverLimit = descCount > MAX_DRAFT_DESCRIPTION_CODEPOINTS;
  const descInvalid = descOverLimit || Boolean(fieldErrors.description);
  const parsedAmount = Number(maxAmountMinor);

  const saveDisabledReason =
    saving || confirming
      ? null
      : descOverLimit
        ? `任务说明超出 ${MAX_DRAFT_DESCRIPTION_CODEPOINTS} 个字符上限, 请精简后再保存.`
        : draft && !dirty
          ? "当前草稿尚无未保存的修改."
          : null;

  const confirmDisabledReason =
    saving || confirming
      ? null
      : dirty
        ? "请先保存草稿修改, 再确认并启动派单."
        : null;

  const validateForm = () => {
    const check = validateDraft({
      productId,
      quantity,
      mode,
      maxAmountMinor,
      expiresAt: fromDatetimeLocalValue(expiresAtLocal),
      delegateDid,
      description,
    }, undefined, !draft);
    if (!check.ok) dispatch({ kind: "invalid", errors: check.errors });
    return check;
  };

  const handleRequestError = (error: unknown, signal: AbortSignal) => {
    if (signal.aborted) return;
    const formatted = formatApiError(error);
    dispatch({
      kind: "error",
      error: formatted.sessionInvalidated || formatted.cancelled ? null : formatted,
    });
  };

  const handleSave = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (draft && !dirty) return;
    const check = validateForm();
    if (!check.ok) return;

    const signal = request.begin();
    if (!signal) return;
    dispatch({ kind: "pending", action: "save" });
    try {
      const { delegateDid, ...fields } = check.fields;
      const updated = draft
        ? await backendApi.updateDraft(draft.draftId, { ...check.fields, version: draft.version }, signal)
        : await backendApi.createDraft({ ...fields, ...(delegateDid ? { delegateDid } : {}) }, signal);
      if (signal.aborted) return;
      dispatch({ kind: "saved", draft: updated });
      onUpdated(updated);
      notify.success(draft ? "已保存草稿修改." : "采购草稿已建立, 请核对后确认.");
    } catch (error) {
      handleRequestError(error, signal);
    } finally {
      request.finish(signal);
    }
  };

  const openConfirmation = () => {
    if (!dirty && validateForm().ok) dispatch({ kind: "confirmation", open: true });
  };

  const handleConfirm = async () => {
    if (!draft || dirty || !validateForm().ok) return;
    const signal = request.begin();
    if (!signal) return;
    dispatch({ kind: "pending", action: "confirm" });
    try {
      const run = await backendApi.confirmDraft(draft.draftId, draft.version, signal);
      if (signal.aborted) return;
      dispatch({ kind: "pending", action: null });
      dispatch({ kind: "confirmation", open: false });
      notify.success(`已确认草稿 v${draft.version}, 正式采购流程已启动.`);
      onConfirmed(run);
    } catch (error) {
      handleRequestError(error, signal);
    } finally {
      request.finish(signal);
    }
  };

  return (
    <Card>
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-2">
        <div className="space-y-1">
          <CardTitle className="text-base font-semibold">
            结构化采购草稿
          </CardTitle>
          <CardDescription className="text-sm text-muted-foreground">
            {draft ? "核对任务参数, 保存修改后确认并派单." : "填写任务参数并保存草稿."}
          </CardDescription>
        </div>
        <div className="flex items-center gap-2">
          {draft && (
            <Badge variant="secondary" className="font-mono text-xs tabular-nums">
              v{draft.version}
            </Badge>
          )}
          {draft && dirty && (
            <Badge
              variant="outline"
              className="border-warning text-warning-text text-xs"
            >
              有未保存修改
            </Badge>
          )}
        </div>
      </CardHeader>

      <CardContent>
        <form onSubmit={(e) => void handleSave(e)} className="space-y-4" noValidate>
          {draft && (
            <div className="rounded-lg border border-border bg-muted px-3 py-2 text-xs text-muted-foreground">
              草稿 ID
              <span className="ml-2 break-all font-mono text-foreground">{draft.draftId}</span>
            </div>
          )}

          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div className="space-y-1.5">
              <Label htmlFor="draft-product" className="text-sm font-medium">
                商品编号 <span className="text-destructive" aria-hidden="true">*</span>
              </Label>
              <Select
                items={productOptions}
                value={productId}
                onValueChange={(value) => {
                  if (value) editField("productId", value);
                }}
                disabled={saving || confirming}
              >
                <SelectTrigger
                  id="draft-product"
                  aria-invalid={Boolean(fieldErrors.productId)}
                  aria-describedby={fieldErrors.productId ? "draft-product-error" : undefined}
                  className="h-9 w-full rounded-lg"
                >
                  <SelectValue placeholder="选择商品" />
                </SelectTrigger>
                <SelectContent>
                  {productOptions.map((option) => (
                    <SelectItem key={option.value} value={option.value}>
                      {option.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              {fieldErrors.productId && (
                <p id="draft-product-error" role="alert" className="text-xs text-destructive">
                  {fieldErrors.productId}
                </p>
              )}
            </div>

            <DraftInputField
              id="draft-quantity"
              label="数量"
              type="number"
              inputMode="numeric"
              min={1}
              step={1}
              value={quantity}
              onChange={(event) => editField("quantity", event.target.value)}
              disabled={saving || confirming}
              className="tabular-nums"
              issue={fieldErrors.quantity}
            />

            <div className="space-y-1.5">
              <Label htmlFor="draft-mode" className="text-sm font-medium">
                授权模式 <span className="text-destructive" aria-hidden="true">*</span>
              </Label>
              <Select
                items={MODE_OPTIONS}
                value={mode}
                onValueChange={(value) => {
                  if (value) editField("mode", value);
                }}
                disabled={saving || confirming}
              >
                <SelectTrigger id="draft-mode" className="h-9 w-full rounded-lg">
                  <SelectValue placeholder="选择授权模式" />
                </SelectTrigger>
                <SelectContent>
                  {MODE_OPTIONS.map((option) => (
                    <SelectItem key={option.value} value={option.value}>
                      {option.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <DraftInputField
              id="draft-amount"
              label="单笔上限 (分)"
              type="number"
              inputMode="numeric"
              min={1}
              step={1}
              value={maxAmountMinor}
              onChange={(event) => editField("maxAmountMinor", event.target.value)}
              disabled={saving || confirming}
              className="tabular-nums"
              issue={fieldErrors.maxAmountMinor}
              hint={
                <>折合金额: {Number.isFinite(parsedAmount) && parsedAmount > 0
                  ? formatMinorAmount(parsedAmount)
                  : EMPTY_PLACEHOLDER}</>
              }
            />
          </div>

          <DraftInputField
            id="draft-expires"
            label="委托截止时间 (本地时间)"
            type="datetime-local"
            step={1}
            value={expiresAtLocal}
            onChange={(event) => editField("expiresAtLocal", event.target.value)}
            disabled={saving || confirming}
            className="tabular-nums"
            issue={fieldErrors.expiresAt}
          />

          <DraftInputField
            id="draft-delegate"
            label="受托者 DID"
            type="text"
            required={Boolean(draft)}
            placeholder={draft ? undefined : "本域默认受托者"}
            hint={draft ? undefined : "留空时使用本域配置的受托者."}
            autoComplete="off"
            spellCheck={false}
            autoCapitalize="none"
            value={delegateDid}
            onChange={(event) => editField("delegateDid", event.target.value)}
            disabled={saving || confirming}
            className="font-mono text-xs"
            issue={fieldErrors.delegateDid}
          />

          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <Label htmlFor="draft-description" className="text-sm font-medium">
                任务说明{" "}
                <span className="text-destructive" aria-hidden="true">*</span>
              </Label>
              <span
                className={cn(
                  "text-xs tabular-nums",
                  descInvalid ? "text-destructive" : "text-muted-foreground",
                )}
              >
                {descCount} / {MAX_DRAFT_DESCRIPTION_CODEPOINTS} 字符
              </span>
            </div>
            <Textarea
              id="draft-description"
              rows={3}
              required
              aria-required="true"
              aria-invalid={descInvalid}
              aria-describedby="draft-description-hint"
              value={description}
              onChange={(event) => editField("description", event.target.value)}
              disabled={saving || confirming}
              className={cn(
                "rounded-lg text-sm leading-6",
                descInvalid && "border-destructive",
              )}
            />
            <p
              id="draft-description-hint"
              role={descInvalid ? "alert" : undefined}
              className={cn(
                "text-xs",
                descInvalid ? "text-destructive" : "text-muted-foreground",
              )}
            >
              {fieldErrors.description ??
                (descOverLimit
                  ? `已超出 ${MAX_DRAFT_DESCRIPTION_CODEPOINTS} 个 Unicode 码点上限, 请精简后再保存.`
                  : "长度按 Unicode 码点计数, 须为 1 至 512 个字符.")}
            </p>
          </div>

          {formError && (
            <ErrorState
              title="无法提交采购草稿"
              message={formError.message}
              code={formError.code}
              requestId={formError.requestId}
              decisionId={formError.decisionId}
            />
          )}

          <div className="flex flex-wrap items-center justify-end gap-2 pt-2">
            <DisabledReasonTooltip reason={saveDisabledReason}>
              <Button
                type="submit"
                variant={draft ? "secondary" : "default"}
                disabled={(Boolean(draft) && !dirty) || saving || confirming || descOverLimit}
                className="h-9 gap-1.5 rounded-lg"
              >
                {saving ? (
                  <Loader2 className="size-4 animate-spin" aria-hidden="true" />
                ) : (
                  <Save className="size-4" strokeWidth={2} aria-hidden="true" />
                )}
                <span>{saving ? "正在保存..." : draft ? "保存草稿修改" : "创建草稿"}</span>
              </Button>
            </DisabledReasonTooltip>

            {draft && (
            <DisabledReasonTooltip reason={confirmDisabledReason}>
              <Button
                type="button"
                disabled={dirty || saving || confirming}
                onClick={openConfirmation}
                className="h-9 gap-1.5 rounded-lg"
              >
                <CheckCircle2
                  className="size-4"
                  strokeWidth={2}
                  aria-hidden="true"
                />
                <span>确认并派单</span>
              </Button>
            </DisabledReasonTooltip>
            )}
          </div>
        </form>
      </CardContent>

      {draft && (
      <ConfirmDialog
        open={confirmOpen}
        onOpenChange={(open) => dispatch({ kind: "confirmation", open })}
        title={`确认草稿 v${draft.version} 并启动采购?`}
        description={`将以"${MODE_LABELS[draft.mode]}"模式采购 ${draft.quantity} 件 ${resolveProductLabel(draft.productId)}, 单笔上限 ${formatMinorAmount(draft.maxAmountMinor)}, 截止时间 ${formatUnixSeconds(draft.expiresAt)}.确认后将登记链上任务并签发委托.`}
        confirmLabel="启动采购派单"
        cancelLabel="返回核对"
        loading={confirming}
        onConfirm={handleConfirm}
      />
      )}
    </Card>
  );
}

type DraftInputFieldProps = ComponentProps<typeof Input> & {
  id: string;
  label: string;
  issue?: string;
  hint?: ReactNode;
};

function DraftInputField({
  id,
  label,
  issue,
  hint,
  className,
  required = true,
  ...inputProps
}: DraftInputFieldProps) {
  const description = issue ?? hint;
  const descriptionId = description ? `${id}-${issue ? "error" : "hint"}` : undefined;

  return (
    <div className="space-y-1.5">
      <Label htmlFor={id} className="text-sm font-medium">
        {label} {required && <span className="text-destructive" aria-hidden="true">*</span>}
      </Label>
      <Input
        {...inputProps}
        id={id}
        required={required}
        aria-required={required}
        aria-invalid={Boolean(issue)}
        aria-describedby={descriptionId}
        className={cn("h-9 rounded-lg", className, issue && "border-destructive")}
      />
      {description && (
        <p
          id={descriptionId}
          role={issue ? "alert" : undefined}
          className={cn("text-xs tabular-nums", issue ? "text-destructive" : "text-muted-foreground")}
        >
          {description}
        </p>
      )}
    </div>
  );
}
