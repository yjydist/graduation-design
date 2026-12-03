import type { AuthorizationMode, DraftEdit } from "@/api/types";
import { resolveCatalogProduct } from "@/domain/catalog";
import { formatInteger } from "@/lib/format";

export const MAX_CHAT_MESSAGE_CODEPOINTS = 4000;
export const MAX_DRAFT_DESCRIPTION_CODEPOINTS = 512;

/** Matches the code point counting used by the workbench API. */
export function countCodePoints(input: string): number {
  return Array.from(input).length;
}

type TextValidation =
  | { ok: true; value: string; count: number }
  | { ok: false; error: string; count: number };

export function validateChatMessage(raw: string): TextValidation {
  const value = raw.trim();
  const count = countCodePoints(value);
  if (count === 0) {
    return { ok: false, count, error: "请输入消息后再发送." };
  }
  if (count > MAX_CHAT_MESSAGE_CODEPOINTS) {
    return {
      ok: false,
      count,
      error: `消息超出上限 (当前 ${formatInteger(count)} / ${formatInteger(MAX_CHAT_MESSAGE_CODEPOINTS)} 个字符).`,
    };
  }
  return { ok: true, value, count };
}

export function validateDraftDescription(raw: string): TextValidation {
  const value = raw.trim();
  const count = countCodePoints(value);
  if (count === 0) {
    return { ok: false, count, error: "任务说明不能为空." };
  }
  if (count > MAX_DRAFT_DESCRIPTION_CODEPOINTS) {
    return {
      ok: false,
      count,
      error: `任务说明须为 1 至 ${MAX_DRAFT_DESCRIPTION_CODEPOINTS} 个字符 (当前 ${count} 个).`,
    };
  }
  return { ok: true, value, count };
}

export interface DraftInput {
  productId: string;
  quantity: string;
  maxAmountMinor: string;
  expiresAt: number | null;
  delegateDid: string;
  description: string;
  mode: AuthorizationMode;
}

export type DraftFieldErrors = Partial<Record<keyof DraftInput, string>>;

type DraftValidation =
  | { ok: true; fields: Omit<DraftEdit, "draftId" | "version"> }
  | { ok: false; errors: DraftFieldErrors };

const DID_WEB = /^did:web:(?:[A-Za-z0-9._-]|%[0-9A-Fa-f]{2})+(?::(?:[A-Za-z0-9._-]|%[0-9A-Fa-f]{2})+)*$/u;
const CLOCK_ERROR_SECONDS = 1;
const MAX_DRAFT_LIFETIME_SECONDS = 24 * 60 * 60;

/** Validates editable wire fields before saving or confirming a draft. */
export function validateDraft(
  input: DraftInput,
  now = Math.floor(Date.now() / 1000),
  allowDefaultDelegate = false,
): DraftValidation {
  const errors: DraftFieldErrors = {};
  const description = validateDraftDescription(input.description);
  const product = resolveCatalogProduct(input.productId);
  const quantity = Number(input.quantity);
  const maxAmountMinor = Number(input.maxAmountMinor);
  const { delegateDid, expiresAt, mode } = input;
  const validExpiry =
    expiresAt !== null &&
    Number.isSafeInteger(expiresAt) &&
    expiresAt > now + CLOCK_ERROR_SECONDS &&
    expiresAt <= now + MAX_DRAFT_LIFETIME_SECONDS;

  if (!description.ok) errors.description = description.error;
  if (!product) errors.productId = "请选择目录中的采购商品.";
  if (!Number.isSafeInteger(quantity) || quantity < 1) {
    errors.quantity = "采购数量须为大于等于 1 的安全整数.";
  }
  if (!Number.isSafeInteger(maxAmountMinor) || maxAmountMinor < 1) {
    errors.maxAmountMinor = "单笔上限 (分) 须为大于等于 1 的安全整数.";
  }
  if (!validExpiry) errors.expiresAt = "委托截止时间须距当前时间超过 1 秒且不超过 24 小时.";
  if (
    !(allowDefaultDelegate && delegateDid === "") &&
    (!DID_WEB.test(delegateDid) ||
      /\s/u.test(delegateDid) ||
      delegateDid.split(":").some((segment) => segment === "." || segment === ".."))
  ) {
    errors.delegateDid = "受托者 DID 须为有效且不含空格的 did:web: 标识.";
  }

  if (!description.ok || !product || !validExpiry || Object.keys(errors).length > 0) {
    return { ok: false, errors };
  }

  return {
    ok: true,
    fields: {
      productId: product.productId,
      quantity,
      maxAmountMinor,
      expiresAt,
      delegateDid,
      description: description.value,
      mode,
    },
  };
}
