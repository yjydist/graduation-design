import { useState, type FormEvent } from "react";
import { Link } from "react-router-dom";
import { Bot, Loader2, Send, User } from "lucide-react";
import type { PresentedProposal } from "@/api/types";
import { EmptyState } from "@/components/patterns/EmptyState";
import { ErrorState } from "@/components/patterns/ErrorState";
import { DisabledReasonTooltip } from "@/components/patterns/DisabledReasonTooltip";
import { PageHeader } from "@/components/patterns/PageHeader";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { countCodePoints, MAX_CHAT_MESSAGE_CODEPOINTS, validateChatMessage } from "@/domain/validation";
import { useAuth } from "@/features/auth/useAuth";
import { ProposalCard } from "@/features/assistant/ProposalCard";
import { McpCredentials } from "@/features/mcp/McpCredentials";
import { useActionRequest } from "@/hooks/useActionRequest";
import { useAsyncResource } from "@/hooks/useAsyncResource";
import { formatApiError, type FormattedApiError } from "@/lib/api-error";

interface ChatTurn {
  id: string;
  author: "user" | "assistant";
  text: string;
  proposals?: string[];
}

const MAX_CHAT_HISTORY_MESSAGES = 8;
const limits = `${MAX_CHAT_MESSAGE_CODEPOINTS.toLocaleString("zh-CN")} 个字符上限`;

export function AssistantPage() {
  const { agentApi, backendApi } = useAuth();
  const request = useActionRequest("assistant");
  const metadata = useAsyncResource("assistant-status", (signal) => backendApi.mcpInfo(signal));
  const recent = useAsyncResource("assistant-proposals", (signal) => backendApi.listPresentedProposals(signal));
  const [turns, setTurns] = useState<ChatTurn[]>([]);
  const [changes, setChanges] = useState<Record<string, PresentedProposal>>({});
  const [input, setInput] = useState("");
  const [inputError, setInputError] = useState("");
  const [error, setError] = useState<FormattedApiError | null>(null);
  const [sending, setSending] = useState(false);
  const [managingTokens, setManagingTokens] = useState(false);
  const count = countCodePoints(input);
  const overLimit = count > MAX_CHAT_MESSAGE_CODEPOINTS;
  const unconfigured = metadata.data?.assistantConfigured === false;
  const cards = new Map((recent.data ?? []).map((card) => [card.proposalId, card]));
  for (const card of Object.values(changes)) cards.set(card.proposalId, card);
  const turnCardIds = new Set(turns.flatMap((turn) => turn.proposals ?? []));
  function updateCard(card: PresentedProposal) {
    setChanges((prior) => ({ ...prior, [card.proposalId]: card }));
  }
  function renderCard(card: PresentedProposal) {
    return <ProposalCard key={card.proposalId} card={card} readOnly={unconfigured} onUpdated={updateCard} />;
  }

  async function send(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const check = validateChatMessage(input);
    if (!check.ok) {
      setInputError(check.error);
      return;
    }
    if (unconfigured) return;
    const signal = request.begin();
    if (!signal) return;
    setSending(true);
    setError(null);
    setInputError("");
    try {
      const history = turns.slice(-MAX_CHAT_HISTORY_MESSAGES).map(({ author, text }) => ({
        role: author,
        content: Array.from(text.trim()).slice(0, MAX_CHAT_MESSAGE_CODEPOINTS).join("").trim(),
      }));
      const response = await agentApi.sendChat({ message: check.value, history }, signal);
      if (signal.aborted) return;
      const proposals = response.proposals ?? [];
      setChanges((prior) => ({ ...prior, ...Object.fromEntries(proposals.map((card) => [card.proposalId, card])) }));
      setTurns((prior) => [
        ...prior.slice(-38),
        { id: crypto.randomUUID(), author: "user", text: check.value },
        { id: crypto.randomUUID(), author: "assistant", text: response.reply, proposals: proposals.map((card) => card.proposalId) },
      ]);
      setInput("");
    } catch (cause) {
      if (signal.aborted) return;
      const formatted = formatApiError(cause);
      if (!formatted.cancelled && !formatted.sessionInvalidated) {
        setError(formatted);
      }
    } finally {
      request.finish(signal);
      if (!signal.aborted) setSending(false);
    }
  }

  return (
    <div className="max-w-3xl space-y-6">
      <PageHeader title="Agent 助手" description="在对话中提出业务需求, 核对并确认服务端生成的操作卡." />
      {metadata.loading && <Skeleton className="h-32 w-full rounded-xl" />}
      {metadata.error && !metadata.error.sessionInvalidated && !metadata.error.cancelled && (
        <ErrorState {...metadata.error} title="助手状态查询失败" onRetry={metadata.refresh} retrying={metadata.refreshing} />
      )}
      {recent.error && !recent.error.cancelled && !recent.error.sessionInvalidated && (
        <ErrorState {...recent.error} title="无法读取会话操作卡" onRetry={recent.refresh} retrying={recent.refreshing} />
      )}
      <section aria-label="对话记录" className="space-y-3">
        {[...cards.values()].filter((card) => !turnCardIds.has(card.proposalId)).map(renderCard)}
        {turns.map((turn) => (
          <div key={turn.id} className="space-y-2">
            <div className="flex items-start gap-3 rounded-xl border border-border bg-card p-4">
              {turn.author === "assistant"
                ? <Bot className="mt-0.5 size-5 shrink-0 text-brand" aria-hidden="true" />
                : <User className="mt-0.5 size-5 shrink-0 text-muted-foreground" aria-hidden="true" />}
              <div className="min-w-0 space-y-1" aria-live="polite">
                <p className="text-xs font-medium text-muted-foreground">{turn.author === "assistant" ? "助手" : "你"}</p>
                <p className="whitespace-pre-wrap break-words text-sm leading-6">{turn.text}</p>
              </div>
            </div>
            {(turn.proposals ?? []).map((id) => cards.get(id)).filter((card) => card !== undefined).map(renderCard)}
          </div>
        ))}
      </section>
      {unconfigured ? (
        <Card>
          <CardContent>
            <EmptyState
              icon={<Bot className="size-5" aria-hidden="true" />}
              title="助手暂不可用"
              description="当前可查看历史运行与证据. 助手恢复后可继续办理业务."
              action={
                <div className="flex flex-wrap justify-center gap-2">
                  <Button onClick={metadata.refresh} disabled={metadata.refreshing}>
                    {metadata.refreshing ? "正在检查..." : "重新检查"}
                  </Button>
                  <Button variant="outline" render={<Link to="/mcp-access" />}>查看 MCP 接入</Button>
                </div>
              }
            />
          </CardContent>
        </Card>
      ) : !metadata.loading && (
        <>
          {error && <ErrorState {...error} title="消息发送失败" />}
          <Card>
            <CardContent>
              <form onSubmit={(event) => void send(event)} noValidate className="space-y-3">
                <Label htmlFor="chat-message">发给助手</Label>
                <Textarea
                  id="chat-message"
                  rows={4}
                  value={input}
                  disabled={sending}
                  aria-invalid={overLimit || Boolean(inputError)}
                  aria-describedby="chat-message-hint"
                  onChange={(event) => { setInput(event.target.value); setInputError(""); }}
                />
                <p id="chat-message-hint" role={overLimit || inputError ? "alert" : undefined} className={overLimit || inputError ? "text-xs text-destructive" : "text-xs text-muted-foreground"}>
                  {inputError || (overLimit ? `消息已超出 ${limits}.` : `${count} / ${MAX_CHAT_MESSAGE_CODEPOINTS} 字符`)}
                </p>
                <div className="flex justify-end">
                  <DisabledReasonTooltip reason={overLimit ? `消息超过 ${limits}.` : null}>
                    <Button type="submit" disabled={sending || overLimit}>
                      {sending ? <Loader2 className="size-4 animate-spin" aria-hidden="true" /> : <Send className="size-4" aria-hidden="true" />}
                      {sending ? "正在发送..." : "发送消息"}
                    </Button>
                  </DisabledReasonTooltip>
                </div>
              </form>
            </CardContent>
          </Card>
        </>
      )}
      {!unconfigured && metadata.data && (
        <section className="space-y-4" aria-label="MCP 令牌管理">
          <Button variant="outline" aria-expanded={managingTokens} onClick={() => setManagingTokens((value) => !value)}>
            {managingTokens ? "关闭令牌管理" : "管理 MCP 令牌"}
          </Button>
          {managingTokens && <McpCredentials manage />}
        </section>
      )}
    </div>
  );
}
