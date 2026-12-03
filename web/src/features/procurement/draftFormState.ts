import type { AuthorizationMode, Draft } from "@/api/types";
import type { DraftFieldErrors } from "@/domain/validation";
import { PRODUCT_CATALOG } from "@/domain/catalog";
import type { FormattedApiError } from "@/lib/api-error";
import { toDatetimeLocalValue } from "@/lib/format";

interface DraftFormFields {
  productId: string;
  quantity: string;
  mode: AuthorizationMode;
  maxAmountMinor: string;
  expiresAtLocal: string;
  delegateDid: string;
  description: string;
}

interface DraftFormState {
  initial: DraftFormFields;
  fields: DraftFormFields;
  fieldErrors: DraftFieldErrors;
  formError: FormattedApiError | null;
  confirmOpen: boolean;
  pending: "save" | "confirm" | null;
}

export type DraftFormField = keyof DraftFormFields;

type EditDraftField = {
  [Field in keyof DraftFormFields]: {
    kind: "edit";
    field: Field;
    value: DraftFormFields[Field];
  };
}[keyof DraftFormFields];

type DraftFormAction =
  | EditDraftField
  | { kind: "invalid"; errors: DraftFieldErrors }
  | { kind: "confirmation"; open: boolean }
  | { kind: "pending"; action: DraftFormState["pending"] }
  | { kind: "error"; error: FormattedApiError | null }
  | { kind: "saved"; draft: Draft };

/** Establishes the revision snapshot used to identify unsaved changes. */
export function createDraftForm(draft?: Draft): DraftFormState {
  const initial: DraftFormFields = draft ? {
    productId: draft.productId,
    quantity: String(draft.quantity),
    mode: draft.mode,
    maxAmountMinor: String(draft.maxAmountMinor),
    expiresAtLocal: toDatetimeLocalValue(draft.expiresAt),
    delegateDid: draft.delegateDid,
    description: draft.description,
  } : {
    productId: PRODUCT_CATALOG[0]?.productId ?? "",
    quantity: "1",
    mode: "RESOURCE_PREAUTH",
    maxAmountMinor: "100000",
    expiresAtLocal: toDatetimeLocalValue(Math.floor(Date.now() / 1000) + 3600),
    delegateDid: "",
    description: "",
  };
  return {
    initial,
    fields: initial,
    fieldErrors: {},
    formError: null,
    confirmOpen: false,
    pending: null,
  };
}

/** Applies local edits and server responses without a prop synchronization effect. */
export function reduceDraftForm(state: DraftFormState, action: DraftFormAction): DraftFormState {
  switch (action.kind) {
    case "edit": {
      const fieldErrors = { ...state.fieldErrors };
      delete fieldErrors[action.field === "expiresAtLocal" ? "expiresAt" : action.field];
      return {
        ...state,
        fields: { ...state.fields, [action.field]: action.value },
        fieldErrors,
        formError: null,
      };
    }
    case "invalid":
      return { ...state, fieldErrors: action.errors, formError: null, confirmOpen: false };
    case "confirmation":
      return { ...state, confirmOpen: action.open };
    case "pending":
      return { ...state, pending: action.action, formError: null };
    case "error":
      return { ...state, pending: null, formError: action.error, confirmOpen: false };
    case "saved":
      return createDraftForm(action.draft);
  }
}

export function isDraftDirty({ fields, initial }: DraftFormState): boolean {
  return (Object.keys(fields) as DraftFormField[])
    .some((field) => fields[field] !== initial[field]);
}
