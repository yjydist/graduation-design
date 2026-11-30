import { toast } from "sonner";
import { formatApiError, formatErrorReferences } from "./api-error";
import type { ApiError } from "@/api/client";

const SUCCESS_DURATION = 3000;
const ERROR_DURATION = 6000;

export const notify = {
  success(message: string) {
    toast.success(message, { id: `success:${message}`, duration: SUCCESS_DURATION });
  },

  error(title: string, error?: unknown) {
    const info = error === undefined ? null : formatApiError(error);
    if (info?.sessionInvalidated || info?.cancelled) return;
    const description = info
      ? [info.message, formatErrorReferences(info)].filter(Boolean).join(" ")
      : undefined;
    toast.error(title, {
      id: `error:${title}:${info?.code ?? ""}:${info?.decisionId ?? ""}`,
      description,
      duration: ERROR_DURATION,
    });
  },

  sessionExpired(error: ApiError) {
    const info = formatApiError(error);
    toast.error("当前会话已失效, 请重新登录本域工作台.", {
      id: "session-expired",
      description: formatErrorReferences(info),
      duration: ERROR_DURATION,
    });
  },
};
