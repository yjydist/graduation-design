import { useState, type FormEvent } from "react";
import { Clipboard, KeyRound, Loader2, MoreHorizontal } from "lucide-react";
import type { DomainId, IssuedMcpToken, McpInfo, McpToken, McpTokenKind } from "@/api/types";
import { ConfirmDialog } from "@/components/patterns/ConfirmDialog";
import { DataTable, type DataTableColumn } from "@/components/patterns/DataTable";
import { EmptyState } from "@/components/patterns/EmptyState";
import { ErrorState } from "@/components/patterns/ErrorState";
import { KeyValueList } from "@/components/patterns/KeyValueList";
import { StatusBadge } from "@/components/patterns/StatusBadge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { mcpConfig } from "@/domain/mcp-config";
import { useAuth } from "@/features/auth/useAuth";
import { useActionRequest } from "@/hooks/useActionRequest";
import { useAsyncResource } from "@/hooks/useAsyncResource";
import { formatApiError, type FormattedApiError } from "@/lib/api-error";
import { formatUnixSeconds, truncateMiddle } from "@/lib/format";
import { notify } from "@/lib/notify";

const noTokens: McpToken[] = [];
const lifetimes = [
  { value: "3600", label: "1 小时" },
  { value: "86400", label: "1 天" },
  { value: "604800", label: "7 天" },
];

export function McpCredentials({ manage = false }: { manage?: boolean }) {
  const { backendApi, session } = useAuth();
  const metadata = useAsyncResource("mcp-info", (signal) => backendApi.mcpInfo(signal));
  const tokens = useAsyncResource("mcp-tokens", (signal) => backendApi.listMcpTokens(signal));
  const [issued, setIssued] = useState<IssuedMcpToken | null>(null);
  const [revoking, setRevoking] = useState<McpToken | null>(null);
  const [revokePending, setRevokePending] = useState(false);
  const [revokeError, setRevokeError] = useState<FormattedApiError | null>(null);
  const request = useActionRequest("revoke-mcp");
  const info = metadata.data;
  const metadataError = metadata.error?.sessionInvalidated || metadata.error?.cancelled ? null : metadata.error;
  const tokenError = tokens.error?.sessionInvalidated || tokens.error?.cancelled ? null : tokens.error;

  async function revoke() {
    if (!revoking) return;
    const signal = request.begin();
    if (!signal) return;
    setRevokePending(true);
    setRevokeError(null);
    try {
      await backendApi.revokeMcpToken(revoking.id, signal);
      if (signal.aborted) return;
      setRevoking(null);
      setIssued((current) => current?.id === revoking.id ? null : current);
      tokens.refresh();
      notify.success("令牌已吊销.");
    } catch (cause) {
      if (signal.aborted) return;
      const error = formatApiError(cause);
      if (!error.cancelled && !error.sessionInvalidated) {
        setRevokeError(error);
        setRevoking(null);
      }
    } finally {
      request.finish(signal);
      if (!signal.aborted) setRevokePending(false);
    }
  }

  const metadataColumns: DataTableColumn<McpToken>[] = [
    {
      key: "subject",
      header: "主体",
      stickyFirst: true,
      cell: (token) => (
        <div className="max-w-56 space-y-1 py-2">
          <p className="break-all font-mono text-xs">{token.subjectDid}</p>
          <p className="text-xs text-muted-foreground">{token.kind} / {truncateMiddle(token.id, 8, 4)}</p>
        </div>
      ),
    },
    {
      key: "status", header: "状态",
      cell: (token) => {
        if (token.revokedAt) return <StatusBadge label="已吊销" tone="destructive" />;
        if (Date.parse(token.expiresAt) <= Date.now()) return <StatusBadge label="已过期" tone="neutral" />;
        return <StatusBadge label="有效" tone="success" />;
      },
    },
    {
      key: "expiry", header: "到期时间", sortable: true,
      sortValue: (token) => token.expiresAt,
      cell: (token) => <span className="whitespace-nowrap text-xs tabular-nums">{formatUnixSeconds(Date.parse(token.expiresAt) / 1000)}</span>,
    },
    {
      key: "scopes", header: "授权范围",
      cell: (token) => <p className="min-w-40 max-w-60 break-all font-mono text-xs text-muted-foreground">{token.scopes.join(", ")}</p>,
    },
  ];

  const columns: DataTableColumn<McpToken>[] = manage ? [...metadataColumns, {
      key: "actions", header: "操作", align: "right",
      cell: (token) => !token.revokedAt && (
        <DropdownMenu>
          <DropdownMenuTrigger render={<Button variant="ghost" size="icon" aria-label={`令牌 ${token.id} 的操作`} />}>
            <MoreHorizontal className="size-4" aria-hidden="true" />
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem variant="destructive" onClick={() => { setRevokeError(null); setRevoking(token); }}>吊销令牌</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      ),
    }] : metadataColumns;


  return (
    <div className="space-y-6">
      {metadata.loading && <Skeleton className="h-48 w-full rounded-xl" />}
      {metadataError && <ErrorState {...metadataError} title="无法加载本域 MCP 信息" onRetry={metadata.refresh} retrying={metadata.refreshing} />}
      {info && (manage ? (
        <TokenIssuer info={info} onIssue={(token) => { setIssued(token); tokens.refresh(); }} />
      ) : (
        <Card>
          <CardHeader><CardTitle>本域接入信息</CardTitle></CardHeader>
          <CardContent className="space-y-3">
            <KeyValueList columns={1} items={[
              { label: "MCP 地址", value: new URL(info.endpoint, window.location.origin).href, mono: true,
                copyText: new URL(info.endpoint, window.location.origin).href },
              { label: "当前账号工具", value: info.userScopes?.join(", "), mono: true },
              ...(info.actors ?? []).map((actor) => ({ label: actor.subjectDid, value: actor.scopes.join(", "), mono: true })),
            ]} />
            {session && <p className="text-sm text-muted-foreground">
              本地演示 CA 位于 <code className="break-all">.local/demo/workbench/{session.domainId.toLowerCase()}/browser-root.crt</code>.
              在客户端中信任该证书后连接本域.
            </p>}
          </CardContent>
        </Card>
      ))}
      <section aria-labelledby="mcp-tokens-heading" className="space-y-4">
        <h2 id="mcp-tokens-heading" className="text-lg font-semibold">已签发令牌</h2>
        {revokeError && <ErrorState {...revokeError} title="令牌吊销失败" />}
        <DataTable caption="已签发令牌" columns={columns} rows={tokens.data ?? noTokens} rowKey={(token) => token.id}
          loading={tokens.loading} error={tokenError} onRetry={tokens.refresh} retrying={tokens.refreshing}
          emptyState={<EmptyState icon={<KeyRound className="size-5" aria-hidden="true" />} title="还没有签发令牌" description={manage ? "选择工具权限后可签发令牌." : "在 Agent 助手的令牌管理中签发."} />}
        />
      </section>
      {manage && <ConfirmDialog
        open={revoking !== null} onOpenChange={(open) => { if (!open) setRevoking(null); }}
        variant="destructive" loading={revokePending} title="吊销此 MCP 令牌?"
        description={`令牌 ${revoking?.id ?? ""} 将立即失效. 使用它的客户端需要更换令牌.`}
        confirmLabel="吊销令牌" cancelLabel="保留令牌" onConfirm={revoke}
      />}
      {manage && issued && info && (
        <IssuedConfiguration token={issued} endpoint={info.endpoint} domainId={session?.domainId} close={() => setIssued(null)} />
      )}
    </div>
  );
}

function TokenIssuer({ info, onIssue }: { info: McpInfo; onIssue: (token: IssuedMcpToken) => void }) {
  const { backendApi, session } = useAuth();
  const request = useActionRequest("issue-mcp");
  const [kind, setKind] = useState<McpTokenKind>("USER");
  const [actor, setActor] = useState("");
  const [lifetime, setLifetime] = useState(lifetimes[0]!.value);
  const [picked, setPicked] = useState<string[] | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<FormattedApiError | null>(null);
  const actors = info.actors ?? [];
  const actorDid = kind === "ACTOR" ? actor || actors[0]?.subjectDid : undefined;
  const available = kind === "ACTOR" ? actors.find((entry) => entry.subjectDid === actorDid)?.scopes ?? [] : info.userScopes ?? [];
  const selected = picked ? available.filter((scope) => picked.includes(scope)) : available;
  const kinds = [
    { value: "USER", label: "USER / 当前账号" },
    ...(actors.length ? [{ value: "ACTOR", label: "ACTOR / 本域智能体" }] : []),
  ];
  const endpoint = new URL(info.endpoint, window.location.origin).href;

  async function issue() {
    if (selected.length === 0 || (kind === "ACTOR" && !actorDid)) return;
    const signal = request.begin();
    if (!signal) return;
    setPending(true);
    setError(null);
    try {
      const token = await backendApi.createMcpToken({
        kind, subjectDid: actorDid, scopes: selected, lifetimeSeconds: Number(lifetime),
      }, signal);
      if (!signal.aborted) { setConfirming(false); onIssue(token); }
    } catch (cause) {
      if (signal.aborted) return;
      const formatted = formatApiError(cause);
      if (!formatted.cancelled && !formatted.sessionInvalidated) { setConfirming(false); setError(formatted); }
    } finally {
      request.finish(signal);
      if (!signal.aborted) setPending(false);
    }
  }

  function confirmIssue(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setConfirming(true);
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>本域接入</CardTitle>
        <p className="break-all font-mono text-sm text-muted-foreground">{endpoint}</p>
      </CardHeader>
      <CardContent>
        <form onSubmit={confirmIssue} className="max-w-2xl space-y-5">
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="space-y-1.5">
              <Label htmlFor="token-kind">令牌主体</Label>
              <Select value={kind} items={kinds} disabled={pending} onValueChange={(value) => {
                if (value === "USER" || value === "ACTOR") { setKind(value); setPicked(null); }
              }}>
                <SelectTrigger id="token-kind" className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>{kinds.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}</SelectContent>
              </Select>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="token-life">有效期</Label>
              <Select value={lifetime} items={lifetimes} disabled={pending} onValueChange={(value) => { if (value) setLifetime(value); }}>
                <SelectTrigger id="token-life" className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>{lifetimes.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}</SelectContent>
              </Select>
            </div>
          </div>
          {kind === "ACTOR" ? (
            <div className="space-y-1.5">
              <Label htmlFor="token-actor">智能体 DID</Label>
              <Select value={actorDid ?? ""} disabled={pending} onValueChange={(value) => {
                if (value) { setActor(value); setPicked(null); }
              }}>
                <SelectTrigger id="token-actor" className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>{actors.map((entry) => <SelectItem key={entry.subjectDid} value={entry.subjectDid}>{entry.subjectDid}</SelectItem>)}</SelectContent>
              </Select>
            </div>
          ) : <p className="break-all font-mono text-xs text-muted-foreground">{session?.subjectId}</p>}
          <fieldset className="space-y-2">
            <legend className="text-sm font-medium">可授权工具</legend>
            {available.length > 0 ? (
              <div className="flex flex-wrap gap-2">
                {available.map((scope) => (
                  <Button key={scope} type="button" size="sm" variant={selected.includes(scope) ? "secondary" : "outline"}
                    aria-pressed={selected.includes(scope)} disabled={pending} className="max-w-full break-all font-mono text-xs"
                    onClick={() => setPicked(selected.includes(scope) ? selected.filter((item) => item !== scope) : [...selected, scope])}
                  >{scope}</Button>
                ))}
              </div>
            ) : <p className="text-sm text-muted-foreground">当前主体没有可授权工具.</p>}
          </fieldset>
          {error && <ErrorState {...error} title="令牌签发失败" />}
          <Button type="submit" variant="secondary" disabled={pending || selected.length === 0}>
            {pending ? <Loader2 className="size-4 animate-spin" aria-hidden="true" /> : <KeyRound className="size-4" aria-hidden="true" />}
            {pending ? "正在签发..." : "签发令牌"}
          </Button>
        </form>
      </CardContent>
      <ConfirmDialog open={confirming} onOpenChange={setConfirming} title="签发 MCP 令牌?"
        description={`为 ${actorDid ?? session?.subjectId ?? "当前账号"} 签发 ${kind} 令牌, 授权工具 ${selected.join(", ")}.`}
        confirmLabel="签发令牌" cancelLabel="返回核对" onConfirm={issue} loading={pending} />
    </Card>
  );
}

function IssuedConfiguration({ token, endpoint, domainId, close }: {
  token: IssuedMcpToken;
  endpoint: string;
  domainId?: DomainId;
  close: () => void;
}) {
  const [copyStatus, setCopyStatus] = useState("");
  let configuration: string | undefined;
  try {
    configuration = mcpConfig(window.location.origin, endpoint, token.token);
  } catch {
    // Keep the issued token visible even if the server returned an invalid endpoint.
  }
  const issuedValue = configuration ?? token.token;
  const label = configuration ? "mcp.json" : "令牌";

  async function copy() {
    try {
      await navigator.clipboard.writeText(issuedValue);
      setCopyStatus(`已复制 ${label}.`);
    } catch {
      setCopyStatus("浏览器未允许复制. 可手动选中文本并复制.");
    }
  }

  return (
    <Dialog open onOpenChange={(open) => { if (!open) close(); }}>
      <DialogContent showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>令牌已签发</DialogTitle>
          <DialogDescription>令牌明文关闭后无法再次查看.</DialogDescription>
        </DialogHeader>
        <div className="min-w-0 space-y-2">
          {!configuration && <p className="text-sm text-muted-foreground">MCP 端点无效. 请先保存令牌.</p>}
          <Label htmlFor="issued-mcp-config">{label}</Label>
          <Textarea id="issued-mcp-config" value={issuedValue} readOnly rows={8} className="font-mono text-xs" />
          {configuration && domainId && (
            <p className="text-xs leading-5 text-muted-foreground">
              本地演示请将本域 CA <code className="break-all">.local/demo/workbench/{domainId.toLowerCase()}/browser-root.crt</code> 加入客户端信任库.
              也可将客户端支持的 <code>NODE_EXTRA_CA_CERTS</code> 或 <code>SSL_CERT_FILE</code> 指向该证书.
            </p>
          )}
          <p role="status" className="text-xs text-muted-foreground">{copyStatus}</p>
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" onClick={close}>关闭配置</Button>
          <Button type="button" onClick={() => void copy()}><Clipboard className="size-4" aria-hidden="true" />复制 {label}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
