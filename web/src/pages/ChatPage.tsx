import { useState, type FormEvent } from "react";
import { useLocation, useNavigate, useParams } from "react-router-dom";
import {
  Bot,
  FileText,
  Loader2,
  MessageSquarePlus,
  RefreshCw,
  Send,
  User,
} from "lucide-react";
import type { Run } from "@/api/types";
import { DisabledReasonTooltip } from "@/components/patterns/DisabledReasonTooltip";
import { EmptyState } from "@/components/patterns/EmptyState";
import { ErrorState } from "@/components/patterns/ErrorState";
import { PageHeader } from "@/components/patterns/PageHeader";
import { Button } from "@/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import {
  MAX_CHAT_MESSAGE_CODEPOINTS,
  countCodePoints,
  validateChatMessage,
} from "@/domain/validation";
import { useAuth } from "@/features/auth/useAuth";
import { DraftEditor } from "@/features/procurement/DraftEditor";
import { useActionRequest } from "@/hooks/useActionRequest";
import { useAsyncResource } from "@/hooks/useAsyncResource";
import { formatApiError, type FormattedApiError } from "@/lib/api-error";
import { formatInteger } from "@/lib/format";
import { notify } from "@/lib/notify";
import { cn } from "@/lib/utils";

interface ChatTurn {
  id: string;
  author: "BUYER" | "A1";
  text: string;
}

const EXAMPLE_PROMPTS = [
  "使用 RP 供应商预授权模式采购 1 件 P1, 单笔上限 1000 元, 委托 A1 在 1 小时内执行.",
  "使用 BM 采购权威授权模式采购 1 件 P2, 单笔上限 1000 元, 委托 A1 在 1 小时内执行.",
];

export function ChatPage() {
  const { draftId } = useParams<{ draftId?: string }>();
  const location = useLocation();
  const navigate = useNavigate();
  const { agentApi } = useAuth();
  const request = useActionRequest(location.key);
  const draftResource = useAsyncResource(
    draftId ? `${draftId}:${location.key}` : null,
    (signal) => {
      if (!draftId) throw new Error("Missing draft ID");
      return agentApi.getDraft(draftId, signal);
    },
  );
  const { data: draft, error } = draftResource;
  const draftError = error?.sessionInvalidated || error?.cancelled ? null : error;

  const [conversation, setConversation] = useState<{
    draftId: string;
    turns: ChatTurn[];
  } | null>(null);
  const messages = conversation && conversation.draftId === draftId ? conversation.turns : [];
  const [inputText, setInputText] = useState("");
  const [pendingSend, setPendingSend] = useState<{
    locationKey: string;
    signal: AbortSignal;
  } | null>(null);
  const sending = pendingSend?.locationKey === location.key && !pendingSend.signal.aborted;
  const [inputError, setInputError] = useState<string | null>(null);
  const [sendError, setSendError] = useState<{
    locationKey: string;
    error: FormattedApiError;
  } | null>(null);
  const visibleSendError = sendError?.locationKey === location.key ? sendError.error : null;

  const codePointCount = countCodePoints(inputText);
  const overLimit = codePointCount > MAX_CHAT_MESSAGE_CODEPOINTS;

  const handleSend = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const check = validateChatMessage(inputText);
    if (!check.ok) {
      setInputError(check.error);
      setSendError(null);
      return;
    }

    const signal = request.begin();
    if (!signal) return;
    setPendingSend({ locationKey: location.key, signal });
    setInputError(null);
    setSendError(null);
    try {
      const reply = await agentApi.sendChat({ message: check.value, draftId }, signal);
      if (signal.aborted) return;
      setConversation({
        draftId: reply.draft.draftId,
        turns: [
          ...messages,
          { id: crypto.randomUUID(), author: "BUYER", text: check.value },
          { id: crypto.randomUUID(), author: "A1", text: reply.reply },
        ],
      });
      setInputText("");
      if (reply.draft.draftId === draftId) {
        draftResource.replace(reply.draft);
      } else {
        navigate(`/chat/${encodeURIComponent(reply.draft.draftId)}`);
      }
      notify.success(`A1 已更新草稿 v${reply.draft.version}.`);
    } catch (error) {
      if (signal.aborted) return;
      const formatted = formatApiError(error);
      if (!formatted.sessionInvalidated && !formatted.cancelled) {
        setSendError({ locationKey: location.key, error: formatted });
      }
    } finally {
      request.finish(signal);
      if (!signal.aborted) setPendingSend(null);
    }
  };

  const handleNewChat = () => {
    request.cancel();
    setPendingSend(null);
    setConversation(null);
    setInputText("");
    setInputError(null);
    setSendError(null);
    navigate("/chat");
  };

  const handleConfirmed = (run: Run) => {
    request.cancel();
    setConversation(null);
    navigate(`/runs/${encodeURIComponent(run.runId)}`);
  };

  return (
    <div className="space-y-6">
      <PageHeader
        title="采购对话"
        description="向 A1 采购智能体描述商品、数量、预算上限与授权模式，核对结构化草稿版本后启动正式派单。"
        actions={
          <>
            {draft && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={draftResource.refreshing || sending}
                onClick={draftResource.refresh}
                className="h-9 gap-1.5 rounded-lg"
              >
                <RefreshCw
                  className={cn("size-4", draftResource.refreshing && "animate-spin")}
                  aria-hidden="true"
                />
                <span>{draftResource.refreshing ? "正在刷新草稿..." : "刷新草稿"}</span>
              </Button>
            )}
            {(draftId || messages.length > 0) && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={handleNewChat}
                className="h-9 gap-1.5 rounded-lg"
              >
                <MessageSquarePlus
                  className="size-4"
                  strokeWidth={2}
                  aria-hidden="true"
                />
                <span>新建对话</span>
              </Button>
            )}
          </>
        }
      />

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-12">
        <div className="lg:col-span-6">
          <Card className="flex h-full flex-col">
            <CardHeader>
              <CardTitle className="text-base font-semibold">
                与 A1 交互
              </CardTitle>
              <CardDescription className="text-sm text-muted-foreground">
                对话仅用于整理结构化草稿，未点击右侧「确认并派单」前不会提交链上任务或发起跨域请求。
              </CardDescription>
            </CardHeader>

            <CardContent className="flex flex-1 flex-col gap-5">
              <div
                aria-label="当前对话记录"
                className="min-h-56 max-h-96 space-y-3 overflow-y-auto rounded-lg border border-border bg-background p-4"
              >
                {messages.length === 0 ? (
                  <div className="space-y-4 py-4">
                    <p className="text-sm text-muted-foreground">
                      还没有对话内容。输入自然语言采购要求，或点选下方演示模板快速填入：
                    </p>
                    <div className="flex flex-col gap-2">
                      {EXAMPLE_PROMPTS.map((sample) => (
                        <button
                          key={sample}
                          type="button"
                          onClick={() => {
                            setInputText(sample);
                            setInputError(null);
                            setSendError(null);
                          }}
                          className="rounded-lg border border-border bg-card px-3 py-2 text-left text-xs leading-5 text-foreground transition-colors duration-150 hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background"
                        >
                          {sample}
                        </button>
                      ))}
                    </div>
                  </div>
                ) : (
                  <ol className="space-y-3">
                    {messages.map((turn) => (
                      <li
                        key={turn.id}
                        className={cn(
                          "rounded-lg border px-3.5 py-2.5 text-sm leading-6",
                          turn.author === "BUYER"
                            ? "border-border bg-muted text-foreground"
                            : "border-border bg-card text-card-foreground",
                        )}
                      >
                        <div className="mb-1 flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
                          {turn.author === "BUYER" ? (
                            <User className="size-3.5" aria-hidden="true" />
                          ) : (
                            <Bot
                              className="size-3.5 text-brand"
                              aria-hidden="true"
                            />
                          )}
                          <span>
                            {turn.author === "BUYER" ? "采购员" : "A1 采购智能体"}
                          </span>
                        </div>
                        <p className="whitespace-pre-wrap break-words">
                          {turn.text}
                        </p>
                      </li>
                    ))}
                  </ol>
                )}
              </div>

              <form
                onSubmit={(e) => void handleSend(e)}
                className="space-y-3"
                noValidate
              >
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <Label htmlFor="chat-message" className="text-sm font-medium">
                      采购需求{" "}
                      <span className="text-destructive" aria-hidden="true">
                        *
                      </span>
                    </Label>
                    <span
                      className={cn(
                        "text-xs tabular-nums",
                        overLimit ? "text-destructive" : "text-muted-foreground",
                      )}
                    >
                      {formatInteger(codePointCount)} /{" "}
                      {formatInteger(MAX_CHAT_MESSAGE_CODEPOINTS)} 字符
                    </span>
                  </div>
                  <Textarea
                    id="chat-message"
                    name="message"
                    rows={4}
                    required
                    aria-required="true"
                    aria-invalid={Boolean(inputError) || overLimit}
                    aria-describedby="chat-message-hint"
                    value={inputText}
                    onChange={(e) => {
                      setInputText(e.target.value);
                      setInputError(null);
                      setSendError(null);
                    }}
                    disabled={sending}
                    placeholder="请说明商品（P1 或 P2）、数量、授权模式（RP 或 BM）、单笔预算上限与执行期限"
                    className={cn(
                      "rounded-lg text-sm leading-6",
                      (inputError || overLimit) && "border-destructive",
                    )}
                  />
                  <p
                    id="chat-message-hint"
                    role={inputError || overLimit ? "alert" : undefined}
                    className={cn(
                      "text-xs",
                      inputError || overLimit
                        ? "text-destructive"
                        : "text-muted-foreground",
                    )}
                  >
                    {inputError ??
                      (overLimit
                        ? `已超出 ${formatInteger(MAX_CHAT_MESSAGE_CODEPOINTS)} 个 Unicode 码点上限，请精简后再发送。`
                        : "按 Unicode 码点计数，最多 4,000 个字符。")}
                  </p>
                </div>

                {visibleSendError && (
                  <ErrorState
                    title="发送采购需求失败"
                    message={visibleSendError.message}
                    code={visibleSendError.code}
                    requestId={visibleSendError.requestId}
                    decisionId={visibleSendError.decisionId}
                  />
                )}

                <DisabledReasonTooltip
                  reason={
                    !sending && overLimit
                      ? `采购需求超出 ${formatInteger(MAX_CHAT_MESSAGE_CODEPOINTS)} 个字符上限，请精简后再发送。`
                      : null
                  }
                >
                  <Button
                    type="submit"
                    variant={draft ? "secondary" : "default"}
                    disabled={sending || overLimit}
                    className="h-9 gap-1.5 rounded-lg"
                  >
                    {sending ? (
                      <Loader2 className="size-4 animate-spin" aria-hidden="true" />
                    ) : (
                      <Send className="size-4" strokeWidth={2} aria-hidden="true" />
                    )}
                    <span>{sending ? "正在发送给 A1…" : "发送给 A1"}</span>
                  </Button>
                </DisabledReasonTooltip>
              </form>
            </CardContent>
          </Card>
        </div>

        <div className="lg:col-span-6">
          {draftResource.loading ? (
            <Card>
              <CardHeader>
                <Skeleton className="h-5 w-36" />
                <Skeleton className="h-4 w-64" />
              </CardHeader>
              <CardContent className="space-y-4">
                <Skeleton className="h-9 w-full" />
                <div className="grid grid-cols-2 gap-4">
                  <Skeleton className="h-9 w-full" />
                  <Skeleton className="h-9 w-full" />
                </div>
                <Skeleton className="h-24 w-full" />
              </CardContent>
            </Card>
          ) : (
            <div className="space-y-4">
              {draftError && (
                <ErrorState
                  title="无法加载采购草稿"
                  message={draftError.message}
                  code={draftError.code}
                  requestId={draftError.requestId}
                  decisionId={draftError.decisionId}
                  onRetry={draftResource.refresh}
                />
              )}
              {draft && (
                <DraftEditor
                  draft={draft}
                  onUpdated={draftResource.replace}
                  onConfirmed={handleConfirmed}
                />
              )}
              {!draft && !draftError && (
                <Card>
                  <CardContent className="p-0">
                    <EmptyState
                      icon={<FileText className="size-5" strokeWidth={2} />}
                      title="还没有采购草稿"
                      description="在左侧输入采购需求并发送给 A1, 系统将在此生成可编辑与版本确认的结构化草稿."
                    />
                  </CardContent>
                </Card>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
