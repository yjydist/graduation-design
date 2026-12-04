/**
 * Zero-dependency headless Chrome regression test for the built workbench UI (`dist/`).
 * Verifies strict CSP (matching web/Caddyfile), offline fonts, Light/Dark theme persistence
 * via /theme-init.js, 320/768/1024/1440px zero overflow, opaque DataTable sticky cells,
 * single-primary-button discipline, G1/task quote ceiling comparison, and keyboard Dialog/Toast flows.
 */
import fs from "node:fs";
import http from "node:http";
import net from "node:net";
import path from "node:path";
import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const WEB_ROOT = path.resolve(__dirname, "..");
const DIST_DIR = path.join(WEB_ROOT, "dist");

const STRICT_CSP =
  "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'";

const MIME_TYPES = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".woff2": "font/woff2",
  ".svg": "image/svg+xml",
  ".json": "application/json; charset=utf-8",
};

function findChromeBinary() {
  const candidates = [
    process.env.CHROME_BIN,
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/Applications/Chromium.app/Contents/MacOS/Chromium",
    "/usr/bin/google-chrome",
    "/usr/bin/chromium",
    "/usr/bin/chromium-browser",
  ].filter(Boolean);
  for (const bin of candidates) {
    if (fs.existsSync(bin)) return bin;
  }
  throw new Error(
    "Headless Chrome/Chromium binary not found. Set CHROME_BIN to run browser checks.",
  );
}

function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.listen(0, "127.0.0.1", () => {
      const addr = srv.address();
      srv.close(() => resolve(addr.port));
    });
    srv.on("error", reject);
  });
}

function assert(cond, message) {
  if (!cond) {
    throw new Error(`Browser verification failed: ${message}`);
  }
}

const state = {
  authenticated: true,
  emptyRuns: false,
  runsError: false,
  failNextEvidenceRead: false,
  operationReads: [],
  loginDelayMs: 0,
  loginCalls: 0,
  assistantConfigured: true,
  assistantCalls: 0,
  assistantFails: false,
  sessionDomain: "A",
  sessionRole: "BUYER",
  manualRun: null,
  cards: [],
  proposalAttempts: [],
  observationWrites: [],
  progressReads: [],
  progressPhase: "DELEGATING",
  tokens: [],
};

const RUN_FIXTURE = {
  runId: "run-e2e-0001-abcdef123456",
  taskId:
    "sha256:1111222233334444555566667777888899990000aaaabbbbccccdddd",
  draftId: "draft-e2e-001",
  stage: "EXECUTE",
  status: "OUTCOME_UNKNOWN",
  confirmedAt: 1764136800,
  task: {
    draftId: "draft-e2e-001",
    version: 2,
    productId: "urn:grad:product:P1",
    quantity: 1,
    mode: "RESOURCE_PREAUTH",
    maxAmountMinor: 100000,
    expiresAt: 1764140400,
    delegateDid: "did:web:a.example:agent:a1",
    description: "使用 RP 模式采购 1 件 P1",
  },
  steps: [
    { stage: "CONFIRMED", status: "CONFIRMED", at: 1764136800 },
    { stage: "REGISTER_TASK", status: "CONFIRMED", txId: "tx-1", at: 1764136801 },
  ],
  traces: [
    {
      step: 1,
      toolName: "reconcile_order",
      output: { code: "OK" },
      isError: false,
      durationMs: 120,
    },
    {
      step: 2,
      toolName: "request_quote",
      output: { code: "OK" },
      isError: false,
      durationMs: 85,
    },
  ],
  grantRevision: 1,
  grantStatus: "ACTIVE",
  allowedActions: ["suspend"],
};

// Intentionally supply a looser G0 (500000) + tighter G1 (100000) without G2 to
// verify the UI evaluates the 120000 P2 quote against G1 (100000), not G0.
const EVIDENCE_FIXTURE = {
  identity: [
    {
      did: "did:web:b.example:agent:b1",
      domainId: "B",
      issuerDid: "did:web:b.example:org",
      kind: "AGENT",
      status: "ACTIVE",
      keyVersion: 1,
      certificationId: "cert-b-1",
      certificationDigest: "sha256:abcd",
      decisionId: "dec-1",
    },
  ],
  disclosures: [
    {
      subjectDid: "did:web:b.example:agent:b1",
      issuerDid: "did:web:b.example:org",
      credentialId: "cred-1",
      subjectKeyVersion: 1,
      issuerKeyVersion: 1,
      disclosed: { domain: "B", role: "AGENT" },
      status: "ACTIVE",
      decisionId: "dec-1",
    },
  ],
  delegations: [
    {
      grantId: "grant-g0-001",
      rootId: "grant-g0-001",
      mode: "RESOURCE_PREAUTH",
      issuerDid: "did:web:c.example:org",
      granteeDid: "did:web:a.example:user:u",
      status: "ACTIVE",
      revision: 1,
      maxAmountMinor: 500000,
      remainingDepth: 2,
      nbf: 1764136800,
      exp: 1764140400,
    },
    {
      grantId: "grant-g1-001",
      parentId: "grant-g0-001",
      rootId: "grant-g0-001",
      mode: "RESOURCE_PREAUTH",
      issuerDid: "did:web:a.example:user:u",
      granteeDid: "did:web:a.example:agent:a1",
      status: "ACTIVE",
      revision: 1,
      maxAmountMinor: 100000,
      remainingDepth: 1,
      nbf: 1764136800,
      exp: 1764140400,
    },
  ],
  purchase: {
    taskId: RUN_FIXTURE.taskId,
    productId: "urn:grad:product:P1",
    quantity: 1,
    quotes: [
      {
        quoteId: "quote-p1-001",
        taskId: RUN_FIXTURE.taskId,
        actor: "did:web:b.example:agent:b1",
        supplierId: "did:web:c.example:org",
        productId: "urn:grad:product:P1",
        quantity: 1,
        currency: "CNY",
        unitPriceMinor: 80000,
        totalAmountMinor: 80000,
        issuedAt: 1764136810,
        validUntil: 1764140400,
      },
      {
        quoteId: "quote-p2-002",
        taskId: RUN_FIXTURE.taskId,
        actor: "did:web:b.example:agent:b1",
        supplierId: "did:web:c.example:org",
        productId: "urn:grad:product:P2",
        quantity: 1,
        currency: "CNY",
        unitPriceMinor: 120000,
        totalAmountMinor: 120000,
        issuedAt: 1764136820,
        validUntil: 1764140400,
      },
    ],
    orders: [
      {
        orderId: "order-p1-001",
        quoteId: "quote-p1-001",
        taskId: RUN_FIXTURE.taskId,
        actor: "did:web:b.example:agent:b1",
        supplierId: "did:web:c.example:org",
        productId: "urn:grad:product:P1",
        quantity: 1,
        currency: "CNY",
        totalAmountMinor: 80000,
        idempotencyKey: "idem-1",
        status: "CREATED",
        createdAt: 1764136830,
      },
    ],
  },
  decisions: [
    {
      decisionId: "dec-1",
      requestId: "req-1",
      probeTxId: "tx-probe",
      action: "order.create",
      outcome: "DENY",
      code: "AMOUNT_LIMIT_EXCEEDED",
      blockNumber: 12,
      blockHash: "sha256:deadbeef",
      policyDigest: "sha256:pol1",
      contextVersion: 3,
      probeDeadline: 1764137000,
      decisionAt: 1764136840,
    },
  ],
};

function createTestServer() {
  return http.createServer((req, res) => {
    const urlPath = (req.url || "/").split("?")[0];
    res.setHeader("Content-Security-Policy", STRICT_CSP);
    res.setHeader("Referrer-Policy", "no-referrer");
    res.setHeader("X-Content-Type-Options", "nosniff");

    const sendJson = (status, data) => {
      const body = JSON.stringify(data);
      res.writeHead(status, { "Content-Type": "application/json" });
      res.end(body);
    };

    if (urlPath.startsWith("/api/")) {
      if (urlPath === "/api/health/ready") {
        return sendJson(200, { domainId: state.sessionDomain, ready: true });
      }
      if (urlPath === "/api/session/login" && req.method === "POST") {
        state.loginCalls += 1;
        let raw = "";
        req.on("data", (chunk) => {
          raw += chunk;
        });
        req.on("end", () => {
          const respond = () => {
            try {
              const body = JSON.parse(raw || "{}");
              if (body.username && body.password) {
                state.authenticated = true;
                return sendJson(200, {
                  domainId: "A",
                  subjectId: "did:web:a.example:user:u",
                  role: "BUYER",
                  actions: [
                    "managePurchasingAuthority",
                    "procure",
                    "auditDecisions",
                  ],
                  csrfToken: "a".repeat(43),
                });
              }
            } catch {
              // Fall through to 401.
            }
            return sendJson(401, {
              requestId: "req-login-fail",
              code: "LOGIN_FAILED",
              decisionId: null,
              message: "invalid credentials",
            });
          };
          if (state.loginDelayMs > 0) {
            setTimeout(respond, state.loginDelayMs);
          } else {
            respond();
          }
        });
        return;
      }
      if (urlPath === "/api/session") {
        if (!state.authenticated) {
          return sendJson(401, {
            requestId: "req-unauth",
            code: "SESSION_REQUIRED",
            decisionId: null,
            message: "active local session required",
          });
        }
        return sendJson(200, {
          domainId: state.sessionDomain,
          subjectId: `did:web:${state.sessionDomain.toLowerCase()}.example:user:account`,
          role: state.sessionRole,
          actions: state.sessionRole === "ADMIN" ? ["managePurchasingAuthority"] :
            state.sessionRole === "AUDITOR" ? ["auditDecisions"] : ["managePurchasingAuthority", "procure", "auditDecisions"],
          csrfToken: "a".repeat(43),
        });
      }
      const readInput = (apply) => {
        let raw = "";
        req.on("data", (part) => { raw += part; });
        req.on("end", () => {
          if (req.headers["x-csrf-token"] !== "a".repeat(43)) {
            sendJson(403, { code: "CSRF_INVALID", requestId: "req-csrf", decisionId: null, message: "invalid CSRF" });
            return;
          }
          apply(JSON.parse(raw || "{}"));
        });
      };
      if (req.method !== "GET" && (
        urlPath.startsWith("/api/drafts") || urlPath.startsWith("/api/runs") ||
        urlPath === "/api/audit/reconciliations" || urlPath === "/api/management/purchasing-authority"
      )) {
        state.observationWrites.push(urlPath);
        return sendJson(405, { code: "METHOD_NOT_ALLOWED", message: "Use the assistant card" });
      }
      const proposalSession = `${state.sessionDomain}/${state.sessionRole}`;
      if (urlPath === "/api/assistant/proposals") {
        return sendJson(200, state.cards.filter((entry) => entry.session === proposalSession).map(({ card }) => card));
      }
      const cardRoute = urlPath.match(/^\/api\/assistant\/proposals\/([^/]+)\/(confirm|draft)$/);
      if (cardRoute) {
        return readInput((body) => {
          const entry = state.cards.find(({ session, card }) => session === proposalSession && card.proposalId === cardRoute[1]);
          if (!entry) return sendJson(404, { code: "NOT_FOUND" });
          const { card } = entry;
          if (body.version !== card.version) return sendJson(409, { code: "PROPOSAL_VERSION_CONFLICT" });
          if (cardRoute[2] === "draft") {
            const { version, ...fields } = body;
            card.terms.draft = { ...card.terms.draft, ...fields, version: card.terms.draft.version + 1 };
            card.version = version + 1;
            return sendJson(200, card);
          }
          assert(JSON.stringify(Object.keys(body)) === '["version"]', "Confirmation sent mutable terms");
          state.proposalAttempts.push({ id: card.proposalId, version: body.version });
          if (card.receipt) return sendJson(200, card.receipt);
          switch (card.terms.kind) {
            case "PURCHASE":
              state.manualRun = { ...RUN_FIXTURE, runId: "run-manual", status: "WAITING_AGENT", task: card.terms.draft };
              card.receipt = { status: "PENDING", runId: "run-manual" };
              return sendJson(503, { code: "STATE_UNAVAILABLE", requestId: "lost-confirmation", message: "Response lost" });
            case "SUSPEND":
              card.receipt = { status: "CONFIRMED", runId: "run-manual", txId: "tx-suspend", validationCode: "VALID" };
              break;
            case "SET_AUTHORITY":
              card.receipt = { status: "PENDING", operationId: "op-authority" };
              break;
            case "AUDIT_RECONCILIATION":
              card.receipt = { status: "CREATED", caseId: "case-1", checkNo: 1, orderId: "original-order", decisionId: "dec-1" };
              break;
          }
          return sendJson(200, card.receipt);
        });
      }
      if (urlPath === "/api/assistant/chat") {
        return readInput((body) => {
          state.assistantCalls += 1;
          state.lastAssistantRequest = body;
          if (state.assistantFails) {
            sendJson(503, { code: "ASSISTANT_NOT_CONFIGURED", message: "assistant is unavailable", requestId: "assistant-outage" });
            return;
          }
          const deadline = Math.floor(Date.now()/1000) + 3600;
          const termsByMessage = {
            "采购 1 件 P1": { kind: "PURCHASE", draft: { ...RUN_FIXTURE.task, version: 1, expiresAt: deadline } },
            "暂停原授权": { kind: "SUSPEND", run: { runId: "run-manual", grantRevision: 1 } },
            "变更本域采购权威": { kind: "SET_AUTHORITY", authority: { domainId: state.sessionDomain, expectedRevision: 2, purchasingAuthority: "did:web:b.example:svc:pa" } },
            "复核原核账案": { kind: "AUDIT_RECONCILIATION", reconciliation: { caseId: "case-1", sendRevision: 2 } },
          };
          const terms = termsByMessage[body.message];
          const proposals = [];
          if (terms) {
            const card = { proposalId: `card-${state.cards.length+1}`, version: 1, expiresAt: new Date(Date.now()+900000).toISOString(), terms };
            state.cards.push({ session: proposalSession, card });
            proposals.push(card);
          }
          const reply = body.message === "触发超长回复" ? "长".repeat(4100) : `已接收 ${body.message}`;
          sendJson(200, { reply, proposals });
        });
      }
      if (urlPath === "/api/mcp") {
        const actorScopes = ["claim_task", "finish_task", "inspect_wallet"];
        const userScopes = state.sessionRole === "BUYER"
          ? ["list_tasks", "list_evidence", "get_decision"]
          : state.sessionRole === "AUDITOR"
            ? ["get_decision"]
            : state.sessionDomain === "B" ? ["get_domain_authority", "list_tasks"] : ["get_domain_authority"];
        const actors = [];
        if (state.sessionRole === "ADMIN" && state.sessionDomain === "A") {
          actors.push({ subjectDid: "did:web:a.example:agent:a1", scopes: [...actorScopes, "delegate_grant", "replace_grant"] });
        }
        if (state.sessionRole === "ADMIN" && state.sessionDomain === "B") {
          for (const role of ["b1", "b2"]) {
            actors.push({ subjectDid: `did:web:b.example:agent:${role}`, scopes: [...actorScopes, "request_quote", "create_order", "reconcile_order"] });
          }
        }
        return sendJson(200, { endpoint: "/mcp", assistantConfigured: state.assistantConfigured, userScopes, actors });
      }
      if (urlPath === "/api/mcp/tokens" && req.method === "POST") {
        return readInput((body) => {
          const token = {
            id: "token-browser-1", kind: body.kind, scopes: body.scopes,
            subjectDid: body.subjectDid ?? "did:web:a.example:user:u",
            createdAt: new Date().toISOString(), expiresAt: new Date(Date.now() + body.lifetimeSeconds * 1000).toISOString(),
          };
          state.tokens.push(token);
          sendJson(201, { ...token, token: "mcp_browser_fixture_bearer" });
        });
      }
      if (urlPath === "/api/mcp/tokens") return sendJson(200, { tokens: state.tokens });
      if (urlPath === "/api/mcp/tokens/token-browser-1" && req.method === "DELETE") {
        return readInput(() => {
          state.tokens[0].revokedAt = new Date().toISOString();
          res.writeHead(204).end();
        });
      }
      if (urlPath === "/api/dispatches") {
        return sendJson(200, { dispatches: [{
          runId: RUN_FIXTURE.runId, taskId: RUN_FIXTURE.taskId, grantId: "dispatch-grant", actor: "did:web:b.example:agent:b1",
          phase: "EXECUTE", status: "CLAIMED", steps: RUN_FIXTURE.steps, traces: RUN_FIXTURE.traces,
        }, {
          runId: "run-queued", taskId: "task-queued", grantId: "queued-grant", actor: "did:web:b.example:agent:b1",
          phase: "EXECUTE", status: "QUEUED", steps: [],
        }] });
      }
      if (urlPath === "/api/management/purchasing-authority") {
        return sendJson(200, {
          domainId: "A",
          expectedRevision: 2,
          purchasingAuthority: "did:web:a.example:svc:pa",
          eligibleServiceIds: ["did:web:a.example:svc:pa"],
        });
      }
      if (urlPath.startsWith("/api/operations/")) {
        const operationId = urlPath.split("/").at(-1);
        const read = { operationId, cancelled: false };
        state.operationReads.push(read);
        if (operationId === "op-slow") {
          res.on("close", () => { read.cancelled = !res.writableEnded; });
          return;
        }
        return sendJson(200, {
          operationId,
          operationKey: operationId,
          method: "SetPurchasingAuthority",
          status: "CONFIRMED",
          stage: "COMMIT",
          txId: null,
          validationCode: null,
          failureCode: null,
          blockNumber: null,
          transactionIndex: null,
          observedPeer: null,
          delivered: false,
        });
      }
      if (urlPath === "/api/runs") {
        if (state.runsError) {
          return sendJson(503, {
            requestId: "req-runs-err",
            code: "STATE_UNAVAILABLE",
            decisionId: null,
            message: "procurement state unavailable",
          });
        }
        if (state.pagedRuns) {
          const query = new URL(req.url, "http://localhost").searchParams;
          const older = { ...RUN_FIXTURE, runId: "run-older-page", taskId: "older-task" };
          if (query.get("before") === "1764136838/run-first-page") {
            return sendJson(200, { runs: [older] });
          }
          return sendJson(200, { runs: [RUN_FIXTURE], next: "1764136838/run-first-page" });
        }
        return sendJson(200, { runs: state.emptyRuns ? [] : [RUN_FIXTURE] });
      }
      if (urlPath.endsWith("/evidence")) {
        if (state.failNextEvidenceRead) {
          state.failNextEvidenceRead = false;
          return sendJson(503, {
            code: "STATE_UNAVAILABLE",
            requestId: "req-evidence-refresh",
            decisionId: null,
            message: "evidence temporarily unavailable",
          });
        }
        return sendJson(200, EVIDENCE_FIXTURE);
      }
      if (urlPath.endsWith("/progress")) {
        const runId = urlPath.split("/").at(-2);
        const read = { runId, held: state.holdProgress === true, cancelled: false };
        state.progressReads.push(read);
        if (state.holdProgress) {
          res.on("close", () => { read.cancelled = !res.writableEnded; });
          return;
        }
        const phase = runId === "run-manual" ? state.progressPhase : "RECONCILING";
        const previousReconciliation = runId === "run-manual" ? state.previousReconciliation : undefined;
        return sendJson(200, { runId, phase, businessStatus: phase === "FINAL" ? "DECIDED" : "WAITING_AGENT",
          canRetry: phase === "NEEDS_ATTENTION", actorRole: previousReconciliation ? "B2" : "A1",
          previousReconciliation, peerUnavailable: Boolean(previousReconciliation),
          nextRetryAt: phase === "RETRY_WAIT" ? new Date(Date.now()+5000).toISOString() : undefined,
          lastFailure: phase === "RETRY_WAIT" || phase === "NEEDS_ATTENTION" ? "MODEL_ENDED_EARLY" : undefined,
          orderId: phase === "FINAL" ? "original-order" : undefined, decisionId: phase === "FINAL" ? "dec-1" : undefined,
        });
      }
      if (urlPath === "/api/runs/run-manual") return sendJson(200, state.manualRun);
      if (urlPath.startsWith("/api/runs/")) {
        return sendJson(200, RUN_FIXTURE);
      }
      if (urlPath === "/api/audit/reconciliations/case-1") {
        assert(state.sessionDomain === "C" && state.sessionRole === "AUDITOR", "Audit evidence mounted for the wrong role");
        return sendJson(200, {
          caseId: "case-1", checkNo: 1, outcome: "CREATED", resultId: "original-order",
          creationDecisionId: "dec-1", historicalStatus: "MATCHED", decisionBlock: 12,
          revocationBlock: 14, auditAt: 1796112000,
        });
      }
      if (urlPath.startsWith("/api/decisions/")) {
        return sendJson(200, {
          stateSource: "APPLIED",
          revision: 5,
          stateReadAt: "2026-11-26T06:00:00Z",
          stateRechecks: 1,
          deploymentId: "dep-1",
          decisionId: "dec-1",
          requestId: "req-1",
          challengeId: "ch-1",
          actor: "did:web:b.example:agent:b1",
          taskId: RUN_FIXTURE.taskId,
          action: "order.create",
          idempotencyKey: "idem-1",
          outcome: "DENY",
          code: "AMOUNT_LIMIT_EXCEEDED",
          reason: "quote exceeds limit",
          blockNumber: 12,
          blockHash: "sha256:deadbeef",
          revocationEpoch: 1,
          probeTxId: "tx-probe",
          probeBlock: 12,
          probeSentAt: 1764136835,
          probeDeadline: 1764137000,
          probeSentMonoNs: 100,
          probeDeadlineMonoNs: 200,
          decisionAt: 1764136840,
          rootDid: "did:web:t.example:root",
          rootKeyVersion: 1,
          domainId: "A",
          certificationId: "cert-a",
          certificationDigest: "sha256:certa",
          domainRevision: 2,
          identityIssuer: "did:web:b.example:org",
          policyDigest: "sha256:pol1",
          contextVersion: 3,
          contextRiskLevel: "LOW",
          contextObservedAt: 1764136800,
          contextAccessDeadline: 1764140400,
          effectiveDeadline: 1764140400,
          grantPath: ["grant-g0-001", "grant-g1-001"],
            });
      }
      return sendJson(404, {
        requestId: "req-404",
        code: "NOT_FOUND",
        decisionId: null,
        message: "not found",
      });
    }

    const safeRel = path.normalize(urlPath).replace(/^(\.\.(\/|\\|$))+/, "");
    let filePath = path.join(DIST_DIR, safeRel === "/" ? "index.html" : safeRel);
    if (!fs.existsSync(filePath) || fs.statSync(filePath).isDirectory()) {
      filePath = path.join(DIST_DIR, "index.html");
    }
    const ext = path.extname(filePath);
    res.writeHead(200, {
      "Content-Type": MIME_TYPES[ext] || "application/octet-stream",
    });
    fs.createReadStream(filePath).pipe(res);
  });
}

async function wait(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

async function waitFor(check, message, timeoutMs = 5000) {
  for (let attempt = 0; attempt < timeoutMs / 50; attempt++) {
    if (await check()) return;
    await wait(50);
  }
  assert(false, message);
}

async function connectCdp(cdpPort) {
  let wsUrl = null;
  for (let i = 0; i < 40; i++) {
    try {
      const resp = await fetch(`http://127.0.0.1:${cdpPort}/json`);
      const targets = await resp.json();
      const page = targets.find((t) => t.type === "page");
      if (page) {
        wsUrl = page.webSocketDebuggerUrl;
        break;
      }
    } catch {
      // Wait for Chrome CDP socket.
    }
    await wait(150);
  }
  assert(wsUrl, "Chrome CDP endpoint did not become ready");

  const ws = new WebSocket(wsUrl);
  await new Promise((resolve, reject) => {
    ws.onopen = resolve;
    ws.onerror = reject;
  });

  let seq = 0;
  const pending = new Map();
  const events = [];
  ws.onmessage = (ev) => {
    const msg = JSON.parse(ev.data);
    if (msg.id && pending.has(msg.id)) {
      const { resolve, reject } = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) reject(new Error(JSON.stringify(msg.error)));
      else resolve(msg.result);
    } else {
      events.push(msg);
    }
  };

  const send = (method, params = {}) =>
    new Promise((resolve, reject) => {
      const id = ++seq;
      pending.set(id, { resolve, reject });
      ws.send(JSON.stringify({ id, method, params }));
    });

  const evalJs = async (expression) => {
    const res = await send("Runtime.evaluate", {
      expression,
      returnByValue: true,
      awaitPromise: true,
    });
    if (res.exceptionDetails) {
      throw new Error(
        `Runtime evaluation error: ${JSON.stringify(res.exceptionDetails)}`,
      );
    }
    return res.result?.value;
  };

  return { ws, send, evalJs, events };
}

async function main() {
  assert(
    fs.existsSync(path.join(DIST_DIR, "index.html")),
    "web/dist/index.html missing; run `npm run build` first",
  );
  const chromeBin = findChromeBinary();
  const httpPort = await getFreePort();
  const cdpPort = await getFreePort();
  const baseUrl = `http://127.0.0.1:${httpPort}`;

  const server = createTestServer();
  await new Promise((resolve) => server.listen(httpPort, "127.0.0.1", resolve));

  const chrome = spawn(
    chromeBin,
    [
      "--headless=new",
      "--no-sandbox",
      "--disable-gpu",
      `--remote-debugging-port=${cdpPort}`,
      "about:blank",
    ],
    { stdio: "ignore" },
  );

  try {
    const { ws, send, evalJs, events } = await connectCdp(cdpPort);
    await send("Page.enable");
    await send("Runtime.enable");
    await send("Log.enable");

    const widths = [320, 768, 1024, 1440];

    // 1. Authenticated routes: theme toggle + persistence + offline fonts + Select labels & aria-sort
    await send("Emulation.setDeviceMetricsOverride", {
      width: 1440,
      height: 900,
      deviceScaleFactor: 1,
      mobile: false,
    });
    state.pagedRuns = true;
    await send("Page.navigate", { url: `${baseUrl}/runs` });
    await wait(900);

    // Verify Select triggers display mapped Chinese labels (never raw __ALL__ sentinel)
    // and sortable DataTable column exposes aria-sort state transitions.
    const runsSelectAndSort = await evalJs(`(() => {
      const statusTrigger = document.querySelector('button[aria-label="按状态筛选"]');
      const modeTrigger = document.querySelector('button[aria-label="按授权模式筛选"]');
      const firstTh = document.querySelector('th[aria-sort]');
      const initialSort = firstTh?.getAttribute("aria-sort");
      firstTh?.querySelector("button")?.click();
      return {
        statusText: statusTrigger?.textContent?.trim() ?? "",
        modeText: modeTrigger?.textContent?.trim() ?? "",
        initialSort,
      };
    })()`);
    assert(
      runsSelectAndSort.statusText.includes("全部状态") &&
        !runsSelectAndSort.statusText.includes("__ALL__") &&
        runsSelectAndSort.modeText.includes("全部授权模式") &&
        !runsSelectAndSort.modeText.includes("__ALL__"),
      `RunsListPage Select triggers exposed raw values: ${JSON.stringify(runsSelectAndSort)}`,
    );
    assert(
      runsSelectAndSort.initialSort === "none",
      `Expected initial aria-sort="none" on sortable column, got ${runsSelectAndSort.initialSort}`,
    );
    await wait(120);
    const afterFirstSort = await evalJs(
      `document.querySelector('th[aria-sort]')?.getAttribute("aria-sort")`,
    );
    assert(
      afterFirstSort === "descending",
      `Expected aria-sort="descending" after clicking sortable header, got ${afterFirstSort}`,
    );

    const olderRunLink = 'a[href="/runs/run-older-page"]';
    await evalJs(`Array.from(document.querySelectorAll('nav[aria-label="采购运行分页"] button'))
      .find((button) => button.textContent.trim() === "下一页")?.click()`);
    await wait(250);
    assert(
      await evalJs(`Boolean(document.querySelector(${JSON.stringify(olderRunLink)}))`),
      "Runs list did not load the older page using the returned cursor",
    );
    await evalJs(`Array.from(document.querySelectorAll('nav[aria-label="采购运行分页"] button'))
      .find((button) => button.textContent.trim() === "上一页")?.click()`);
    await wait(250);
    assert(
      await evalJs(`Boolean(document.querySelector('a[href="/runs/${RUN_FIXTURE.runId}"]'))`),
      "Runs list did not return to the first page",
    );
    state.pagedRuns = false;

    // Click ThemeToggle to enter dark mode and reload
    const toggledDark = await evalJs(`(() => {
      const btn = document.querySelector('button[aria-label="切换至暗色模式"]');
      if (!btn) return false;
      btn.click();
      return document.documentElement.classList.contains("dark") && localStorage.getItem("theme") === "dark";
    })()`);
    assert(toggledDark, "ThemeToggle button failed to switch to dark mode");

    await send("Page.reload");
    await wait(800);
    const darkState = await evalJs(`(() => {
      const td = document.querySelector("tbody td.sticky");
      return {
        hasDark: document.documentElement.classList.contains("dark"),
        colorScheme: document.documentElement.style.colorScheme,
        bodyBg: getComputedStyle(document.body).backgroundColor,
        stickyBg: td ? getComputedStyle(td).backgroundColor : null,
        loadedFonts: Array.from(document.fonts).filter((f) => f.status === "loaded").map((f) => f.family),
      };
    })()`);
    assert(darkState.hasDark, "dark class was not persisted by /theme-init.js");
    assert(darkState.colorScheme === "dark", "colorScheme was not set to dark");
    assert(
      darkState.stickyBg && darkState.stickyBg !== "rgba(0, 0, 0, 0)",
      `DataTable sticky cell background must be opaque in dark mode, got: ${darkState.stickyBg}`,
    );
    assert(
      darkState.loadedFonts.some((f) => f.includes("Geist")),
      `Local Geist font not loaded: ${JSON.stringify(darkState.loadedFonts)}`,
    );

    // Switch back to light mode and verify sticky cell opacity in light mode
    const toggledLight = await evalJs(`(() => {
      const btn = document.querySelector('button[aria-label="切换至浅色模式"]');
      if (!btn) return false;
      btn.click();
      return !document.documentElement.classList.contains("dark") && localStorage.getItem("theme") === "light";
    })()`);
    assert(toggledLight, "ThemeToggle button failed to switch back to light mode");
    await wait(150);
    const lightStickyBg = await evalJs(`(() => {
      const td = document.querySelector("tbody td.sticky");
      return td ? getComputedStyle(td).backgroundColor : null;
    })()`);
    assert(
      lightStickyBg && lightStickyBg !== "rgba(0, 0, 0, 0)",
      `DataTable sticky cell background must be opaque in light mode, got: ${lightStickyBg}`,
    );

    // 2. Responsive zero-overflow check across all authenticated routes & 4 viewports
    const routes = [
      "/management",
      "/procure",
      "/assistant",
      "/mcp-access",
      "/runs",
      `/runs/${RUN_FIXTURE.runId}`,
      "/decisions/dec-1",
    ];
    for (const route of routes) {
      await send("Page.navigate", { url: `${baseUrl}${route}` });
      await wait(700);
      for (const width of widths) {
        await send("Emulation.setDeviceMetricsOverride", {
          width,
          height: 900,
          deviceScaleFactor: 1,
          mobile: width < 768,
        });
        await wait(120);
        const check = await evalJs(`(() => {
          const main = document.querySelector("main");
          return {
            docOverflow: document.documentElement.scrollWidth > window.innerWidth,
            bodyOverflow: document.body.scrollWidth > window.innerWidth,
            mainOverflow: main ? main.scrollWidth > main.clientWidth + 1 : false,
            docScrollW: document.documentElement.scrollWidth,
            mainScrollW: main ? main.scrollWidth : 0,
            mainClientW: main ? main.clientWidth : 0,
            h1Count: document.querySelectorAll("h1").length,
          };
        })()`);
        assert(
          !check.docOverflow && !check.bodyOverflow && !check.mainOverflow,
          `Horizontal overflow on ${route} at ${width}px: ${JSON.stringify(check)}`,
        );
        assert(
          check.h1Count === 1,
          `Expected exactly 1 <h1> on ${route} at ${width}px, got ${check.h1Count}`,
        );
      }
    }

    // 3. RunDetailPage: verify G1 ceiling comparison (1200 P2 quote flagged over limit)
    //    + Tabs keyboard arrow navigation + ConfirmDialog open & Escape close + Sonner Toast position
    await send("Emulation.setDeviceMetricsOverride", {
      width: 1280,
      height: 900,
      deviceScaleFactor: 1,
      mobile: false,
    });
    await send("Page.navigate", { url: `${baseUrl}/runs/${RUN_FIXTURE.runId}` });
    await wait(800);

    const quoteBadgeCheck = await evalJs(`(() => {
      const text = document.body?.innerText;
      const breadcrumb = document.querySelector('nav[aria-label="面包屑导航"]');
      return {
        quotesOk: text.includes("在上限内") && text.includes("超出单笔上限"),
        hasBreadcrumb: Boolean(breadcrumb),
      };
    })()`);
    assert(
      quoteBadgeCheck.quotesOk,
      "PurchaseView failed to evaluate ¥800 (in limit) and ¥1,200 (exceeds limit) against G1 ceiling",
    );
    assert(
      quoteBadgeCheck.hasBreadcrumb,
      "RunDetailPage missing localized Breadcrumb aria-label='面包屑导航'",
    );

    // Switch inner evidence tab to Decisions timeline and verify the committed decision block
    await evalJs(`(() => {
      const tab = Array.from(document.querySelectorAll('[role="tab"]')).find((t) =>
        t.textContent?.includes("决策时间线"),
      );
      tab?.click();
    })()`);
    await wait(200);
    const decisionBlock = await evalJs(`(() => {
      const item = Array.from(document.querySelectorAll("ol li")).find((li) => li.textContent?.includes("dec-1"));
      const field = Array.from(item?.querySelectorAll("dt") ?? []).find((dt) => dt.textContent?.trim() === "采用块高");
      return field?.nextElementSibling?.textContent?.trim();
    })()`);
    assert(decisionBlock === "12", `Expected decision block 12, got ${JSON.stringify(decisionBlock)}`);

    // A partial refresh error leaves the current evidence tab and its contents visible.
    state.failNextEvidenceRead = true;
    await evalJs(`Array.from(document.querySelectorAll("button"))
      .find((button) => button.textContent.trim() === "立即刷新")?.click()`);
    const evidenceRefreshAlert = `Array.from(document.querySelectorAll('[role="alert"]'))
      .find((alert) => alert.textContent.includes("req-evidence-refresh"))`;
    await waitFor(
      () => evalJs(`Boolean(${evidenceRefreshAlert})`),
      "Evidence refresh failure did not show the request ID",
    );
    assert(
      await evalJs(`document.body?.innerText.includes("dec-1") &&
        Array.from(document.querySelectorAll('[role="tab"][aria-selected="true"]'))
          .some((tab) => tab.textContent.includes("决策时间线"))`),
      "Evidence refresh failure removed the loaded evidence or reset its selected tab",
    );
    await evalJs(`(${evidenceRefreshAlert})?.querySelector("button")?.click()`);
    await waitFor(
      () => evalJs(`!(${evidenceRefreshAlert}) && document.body?.innerText.includes("dec-1")`),
      "Retry did not clear the evidence refresh error and keep the selected evidence visible",
    );

    const pressKey = async (key, code, windowsVirtualKeyCode, text) => {
      await send("Input.dispatchKeyEvent", {
        type: text ? "keyDown" : "rawKeyDown",
        key,
        code,
        windowsVirtualKeyCode,
        nativeVirtualKeyCode: windowsVirtualKeyCode,
        ...(text ? { text, unmodifiedText: text } : {}),
      });
      await send("Input.dispatchKeyEvent", {
        type: "keyUp",
        key,
        code,
        windowsVirtualKeyCode,
        nativeVirtualKeyCode: windowsVirtualKeyCode,
      });
    };

    // Keyboard arrow navigation across RunDetail tabs
    await evalJs(`(() => {
      const firstTab = document.querySelector('[role="tab"][aria-selected="true"]');
      if (firstTab) firstTab.focus();
    })()`);
    await pressKey("ArrowRight", "ArrowRight", 39);
    await wait(150);
    await pressKey("Enter", "Enter", 13, "\r");
    await wait(250);
    const tabsKeyboardOk = await evalJs(`(() => {
      const activeTab = document.querySelector('[role="tab"][aria-selected="true"]');
      return Boolean(activeTab && activeTab.textContent.includes("工具轨迹") && document.body?.innerText.includes("服务调用"));
    })()`);
    assert(tabsKeyboardOk, "Keyboard ArrowRight/Enter failed to switch RunDetail tabs to ToolTraces");

    await evalJs(`(() => {
      const copyBtn = document.querySelector('button[aria-label^="复制"]');
      if (copyBtn) copyBtn.click();
    })()`);
    await wait(350);
    const desktopToastPos = await evalJs(`(() => {
      const toast = document.querySelector("[data-sonner-toast]");
      const list = document.querySelector("[data-sonner-toaster]");
      return {
        rendered: Boolean(toast),
        y: list?.getAttribute("data-y-position"),
        x: list?.getAttribute("data-x-position"),
      };
    })()`);
    assert(
      desktopToastPos.rendered && desktopToastPos.y === "bottom" && desktopToastPos.x === "right",
      `Expected desktop bottom-right Sonner toast, got ${JSON.stringify(desktopToastPos)}`,
    );

    // Verify Topbar user DropdownMenu opens cleanly (including DropdownMenuGroup/Label) and closes on Escape
    await evalJs(`document.querySelector('[data-slot="dropdown-menu-trigger"]')?.focus()`);
    await pressKey("ArrowDown", "ArrowDown", 40);
    await waitFor(
      () => evalJs(`Boolean(document.querySelector('[data-slot="dropdown-menu-content"]') && document.body?.innerText.includes("退出登录"))`),
      "Topbar user DropdownMenu failed to render menu label and logout item",
    );
    await pressKey("Escape", "Escape", 27);
    await waitFor(
      () => evalJs(`!document.querySelector('[data-slot="dropdown-menu-content"]')`),
      "Topbar user DropdownMenu did not close on Escape",
    );

    // 3b. Field-level ARIA validation & Base UI Select label checks on Management, Decisions, Chat, and DraftEditor
    await send("Page.navigate", { url: `${baseUrl}/management` });
    await wait(600);
    assert(await evalJs('!document.querySelector("#pa-service-select") && document.body?.innerText.includes("合资格服务")'),
      "Observe-only management did not show registered services");
    const opValidationOk = await evalJs(`(() => {
      const form = document.querySelector('#operation-id-input')?.closest('form');
      const submitBtn = form?.querySelector('button[type="submit"]');
      if (!submitBtn) return false;
      submitBtn.click();
      return true;
    })()`);
    assert(opValidationOk, "Operation lookup submit button not found");
    await wait(150);
    assert(
      await evalJs(`(() => {
        const input = document.querySelector('#operation-id-input');
        const err = document.querySelector('#operation-id-error[role="alert"]');
        return input?.getAttribute("aria-invalid") === "true" && input?.getAttribute("aria-describedby") === "operation-id-error" && Boolean(err);
      })()`),
      "OperationTracker missing field-level aria-invalid / aria-describedby validation",
    );

    await send("Page.navigate", { url: `${baseUrl}/decisions` });
    await wait(600);
    await evalJs(`(() => {
      const form = document.querySelector('#decision-id-input')?.closest('form');
      form?.querySelector('button[type="submit"]')?.click();
    })()`);
    await wait(150);
    assert(
      await evalJs(`(() => {
        const input = document.querySelector('#decision-id-input');
        const err = document.querySelector('#decision-id-error[role="alert"]');
        return input?.getAttribute("aria-invalid") === "true" && input?.getAttribute("aria-describedby") === "decision-id-error" && Boolean(err);
      })()`),
      "DecisionsAuditPage missing field-level aria-invalid / aria-describedby validation",
    );
    assert(await evalJs('!document.querySelector("#reconciliation-case-input")'), "Buyer unexpectedly received the reconciliation form");

    // While the submitted ID is pending, a different ID can replace and cancel it.
    await send("Page.navigate", { url: `${baseUrl}/management/op-slow` });
    await waitFor(
      () => state.operationReads.some(({ operationId }) => operationId === "op-slow"),
      "Operation lookup did not start",
    );
    assert(
      await evalJs(`(() => {
        const form = document.querySelector("#operation-id-input").form;
        const submit = form.querySelector('button[type="submit"]');
        form.requestSubmit();
        return submit.disabled && submit.textContent.includes("正在查询");
      })()`),
      "The in-flight operation ID can be submitted again or lacks pending feedback",
    );
    await evalJs(`(() => {
      const input = document.querySelector("#operation-id-input");
      const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set;
      setValue.call(input, "op-next");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    })()`);
    const opLookupButton = `document.querySelector("#operation-id-input").form.querySelector('button[type="submit"]')`;
    await waitFor(
      () => evalJs(`!(${opLookupButton}).disabled`),
      "The pending lookup blocked submission of a different ID",
    );
    await evalJs(`(${opLookupButton}).click()`);
    await waitFor(
      () => state.operationReads.some(({ operationId, cancelled }) => operationId === "op-slow" && cancelled),
      "Replacing the operation ID did not cancel its in-flight read",
    );
    await waitFor(
      () => evalJs(`(() => {
        const input = document.querySelector("#operation-id-input");
        return input?.value === "op-next" &&
          !input.form.querySelector('button[type="submit"]').disabled &&
          document.body?.innerText.includes("已确认");
      })()`),
      "The replacement lookup did not show its result and clear pending feedback",
    );
    assert(
      state.operationReads.filter(({ operationId }) => operationId === "op-slow").length === 1,
      "The pending operation ID triggered another request",
    );

    await send("Page.navigate", { url: `${baseUrl}/procure/${RUN_FIXTURE.draftId}` });
    await waitFor(() => evalJs('location.pathname === "/assistant" && Boolean(document.querySelector("#chat-message"))'), "Old procurement URL did not redirect to Agent");

    await send("Page.navigate", { url: `${baseUrl}/assistant` });
    await waitFor(() => evalJs('Boolean(document.querySelector("#chat-message"))'), "Assistant message form did not load");
    await evalJs(`(() => {
      const form = document.querySelector("#chat-message")?.closest("form");
      form?.querySelector('button[type="submit"]')?.click();
    })()`);
    await wait(150);
    assert(
      await evalJs(`Boolean(document.querySelector('#chat-message-hint[role="alert"]'))`),
      "AssistantPage missing role=alert on invalid message hint",
    );

    // Over-limit chat input (>4000 code points) disables submit button and exposes DisabledReasonTooltip
    await evalJs(`(() => {
      const textarea = document.querySelector("#chat-message");
      if (!textarea) return;
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(textarea, "购".repeat(4001));
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    })()`);
    await wait(120);
    await evalJs(`document.querySelector("#chat-message")?.focus()`);
    await pressKey("Tab", "Tab", 9);
    await wait(250);
    const chatOverLimitTooltip = await evalJs(
      `document.querySelector('[data-slot="tooltip-content"]')?.textContent?.trim() ?? ""`,
    );
    assert(
      chatOverLimitTooltip.includes("4,000 个字符上限"),
      `Expected disabled AssistantPage submit button tooltip when over 4000 code points, got ${JSON.stringify(chatOverLimitTooltip)}`,
    );
    await pressKey("Escape", "Escape", 27);
    await wait(120);

    state.assistantFails = true;
    await evalJs(`(() => {
      const textarea = document.querySelector("#chat-message");
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(textarea, "重试同一条消息");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    })()`);
    await evalJs('document.querySelector("#chat-message")?.closest("form")?.requestSubmit()');
    await waitFor(() => evalJs('document.body?.innerText.includes("消息发送失败")'), "Temporary assistant outage did not show a retryable error");
    assert(await evalJs('document.querySelector("#chat-message")?.value === "重试同一条消息"'), "Assistant did not preserve the original input");
    state.assistantFails = false;
    await evalJs('document.querySelector("#chat-message")?.closest("form")?.requestSubmit()');
    await waitFor(() => evalJs('document.body?.innerText.includes("已接收 重试同一条消息")'), "Assistant could not resend after recovery");
    assert(state.assistantCalls === 2, "Assistant did not send exactly one retry");

    await evalJs(`(() => {
      const textarea = document.querySelector("#chat-message");
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(textarea, "继续说明");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    })()`);
    await evalJs('document.querySelector("#chat-message")?.closest("form")?.requestSubmit()');
    await waitFor(() => evalJs('document.body?.innerText.includes("已接收 继续说明")'), "Assistant did not answer the follow-up");
    assert(JSON.stringify(state.lastAssistantRequest) === JSON.stringify({
      message: "继续说明",
      history: [
        { role: "user", content: "重试同一条消息" },
        { role: "assistant", content: "已接收 重试同一条消息" },
      ],
    }), "Assistant did not send the prior exchange with the follow-up");

    for (const [text, marker] of [
      ["触发超长回复", "长".repeat(12)],
      ["第4轮问题", "已接收 第4轮问题"],
      ["第5轮问题", "已接收 第5轮问题"],
      ["第6轮问题", "已接收 第6轮问题"],
    ]) {
      await evalJs(`(() => {
        const textarea = document.querySelector("#chat-message");
        const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
        setter.call(textarea, ${JSON.stringify(text)});
        textarea.dispatchEvent(new Event("input", { bubbles: true }));
      })()`);
      await evalJs('document.querySelector("#chat-message")?.closest("form")?.requestSubmit()');
      await waitFor(() => evalJs(`document.body?.innerText.includes(${JSON.stringify(marker)})`), `Assistant did not answer ${text}`);
    }
    assert(state.lastAssistantRequest.message === "第6轮问题", "Assistant did not record the 6th turn message");
    assert(state.lastAssistantRequest.history.length === 8, `Expected 8 history messages (4 turns), got ${state.lastAssistantRequest.history.length}`);
    assert(state.lastAssistantRequest.history[0].content === "继续说明", `Expected oldest retained turn to be 2nd turn, got ${state.lastAssistantRequest.history[0].content}`);
    assert(Array.from(state.lastAssistantRequest.history[3].content).length === 4000, `Expected long history reply trimmed to 4000 code points, got ${Array.from(state.lastAssistantRequest.history[3].content).length}`);

    state.assistantConfigured = false;
    await send("Page.reload");
    await waitFor(() => evalJs('document.body?.innerText.includes("助手暂不可用")'), "Unconfigured assistant did not show MCP fallback");
    state.assistantConfigured = true;
    await evalJs(`Array.from(document.querySelectorAll("button")).find((button) => button.textContent === "重新检查")?.click()`);
    await waitFor(() => evalJs('Boolean(document.querySelector("#chat-message"))'), "Assistant recheck did not restore the composer");


    state.assistantConfigured = true;
    await send("Page.navigate", { url: `${baseUrl}/` });
    await waitFor(() => evalJs('location.pathname === "/assistant" && Boolean(document.querySelector("#chat-message"))'), "Default route did not open Agent");

    const clickLabel = async (text, selector = "main") => evalJs(`(() => {
      const button = Array.from(document.querySelectorAll(${JSON.stringify(selector)} + " :is(button,a)"))
        .find((entry) => entry.textContent?.trim() === ${JSON.stringify(text)});
      if (!button || button.disabled) return false;
      button.click();
      return true;
    })()`);
    const chatText = async (text) => {
      await evalJs(`(() => {
        const input = document.querySelector("#chat-message");
        Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(input, ${JSON.stringify(text)});
        input.dispatchEvent(new Event("input", { bubbles: true }));
        input.form.requestSubmit();
      })()`);
    };
    const confirmCard = async (cardLabel, buttonLabel = cardLabel, keyboard = false) => {
      await waitFor(() => clickLabel(buttonLabel, `main [aria-label="${cardLabel}"]`), "Operation card confirmation unavailable");
      await waitFor(() => evalJs('Boolean(document.querySelector("[role=alertdialog]"))'), "Confirmation dialog not opened");
      if (keyboard) {
        await evalJs(`Array.from(document.querySelectorAll("[role=alertdialog] button")).find((button) => button.textContent.trim() === ${JSON.stringify(cardLabel)}).focus()`);
        await pressKey("Enter", "Enter", 13, "\r");
      } else {
        assert(await clickLabel(cardLabel, "[role=alertdialog]"), "Cannot confirm operation card");
      }
    };
    await chatText("采购 1 件 P1");
    await waitFor(() => clickLabel("修改草稿"), "Purchase draft card did not appear");
    await evalJs(`(() => {
      const input = Array.from(document.querySelectorAll('form[aria-label="修改采购草稿"] input')).find((field) => field.id.endsWith("-quantity"));
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(input, "2");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    })()`);
    assert(await clickLabel("保存草稿"), "Draft edit was not actionable");
    await waitFor(() => evalJs('document.body?.innerText.includes("卡片 v2")'), "Edited draft was not verified as a new card version");
    await confirmCard("确认采购", "确认采购", true);
    await waitFor(() => evalJs('document.body?.innerText.includes("确认未完成")'), "Lost confirmation did not offer retry");
    await confirmCard("确认采购", "重试确认");
    await waitFor(() => evalJs(`Boolean(document.querySelector('main a[href="/runs/run-manual"]'))`), "Confirmed purchase did not link the original run");
    assert(state.proposalAttempts[0].id === state.proposalAttempts[1].id && state.proposalAttempts[1].version === 2,
      "Resubmission did not preserve the confirmed card and revision");
    assert(state.manualRun.task.quantity === 2, "Purchase confirmation lost the displayed draft edit");
    await waitFor(() => evalJs('document.body?.innerText.includes("转委托待完成")'), "Agent did not show the claimed phase");
    for (const [phase, label] of [["RETRY_WAIT", "等待重试"], ["NEEDS_ATTENTION", "需要处理"], ["AUTHORIZATION_INACTIVE", "授权已失效"], ["RECONCILING", "核账中"]]) {
      state.progressPhase = phase;
      await waitFor(() => evalJs(`Array.from(document.querySelectorAll('[aria-label="执行进度"]')).some((panel) => panel.textContent.includes(${JSON.stringify(label)}))`),
        `Agent progress never reached ${label}`, 6000);
    }
    state.progressPhase = "QUOTING";
    state.previousReconciliation = { actor: "did:web:b.local:b1", actorRole: "B1", caseId: "prior-case", pending: true };
    await waitFor(() => evalJs(`Array.from(document.querySelectorAll('[aria-label="执行进度"]')).some((panel) =>
      ["正在询价", "B2", "原执行人 B1 核账中 prior-case", "B 域新进度暂不可用"].every((text) => panel.textContent.includes(text)))`),
    "Previous reconciliation obscured the current assignment or was lost during peer outage", 6000);
    state.previousReconciliation = undefined;
    state.progressPhase = "FINAL";
    await waitFor(() => evalJs(`Array.from(document.querySelectorAll('[aria-label="执行进度"]')).some((panel) =>
      panel.textContent.includes("已定案") && panel.textContent.includes("original-order"))`), "Agent progress never reached final", 6000);
    assert(await evalJs('document.body?.innerText.includes("original-order")'), "Final progress omitted the original order");
    state.progressPhase = "DELEGATING";
    await chatText("暂停原授权");
    await confirmCard("暂停 G1");
    await waitFor(() => evalJs('document.body?.innerText.includes("tx-suspend")'), "G1 control did not show the original transaction");
    await send("Page.navigate", { url: `${baseUrl}/runs/run-manual` });
    await waitFor(() => evalJs('document.body?.innerText.includes("转委托待完成")'), "Run detail lacked the shared progress");
    assert(await evalJs('!Array.from(document.querySelectorAll("main button")).some((button) => ["暂停 G1", "恢复 G1", "撤销 G1", "改派到 B2"].includes(button.textContent.trim()))'),
      "Run observation page retained a business write control");

    state.holdProgress = true;
    await waitFor(() => state.progressReads.some((read) => read.runId === "run-manual" && read.held),
      "Progress polling did not begin the next read", 6000);

    // A one-time bearer is issued only from the trusted Agent control.
    await evalJs(`document.querySelector('nav a[href="/mcp-access"]').click()`);
    await waitFor(() => state.progressReads.some((read) => read.held && read.cancelled), "Leaving the page did not cancel progress polling");
    state.holdProgress = false;
    await waitFor(() => evalJs('document.body?.innerText.includes("list_evidence")'), "MCP tool metadata did not load");
    assert(await evalJs('!Array.from(document.querySelectorAll("main button")).some((button) => button.textContent.includes("签发令牌"))'),
      "MCP observe page retained token issuance");
    await send("Page.navigate", { url: `${baseUrl}/assistant` });
    await waitFor(() => clickLabel("管理 MCP 令牌"), "Trusted token management UI not found");
    await waitFor(() => clickLabel("签发令牌"), "Token issuance control not found");
    await waitFor(() => clickLabel("签发令牌", "[role=alertdialog]"), "Token issuance was not explicitly confirmed");
    await waitFor(() => evalJs('Boolean(document.querySelector("#issued-mcp-config"))'), "Token receipt modal did not open");
    const certificateHelp = await evalJs('document.querySelector("[role=dialog]").innerText');
    assert(certificateHelp.includes(".local/demo/workbench/a/browser-root.crt") &&
      certificateHelp.includes("NODE_EXTRA_CA_CERTS") && certificateHelp.includes("SSL_CERT_FILE"),
    "Token receipt does not explain how to trust the demo domain CA");
    const configuration = JSON.parse(await evalJs('document.querySelector("#issued-mcp-config").value'));
    assert(configuration.mcpServers.procurement.url === `${baseUrl}/mcp`, "MCP configuration has the wrong endpoint");
    assert(configuration.mcpServers.procurement.headers.Authorization === "Bearer mcp_browser_fixture_bearer", "MCP configuration has the wrong token");
    await evalJs(`(() => {
      Object.defineProperty(navigator, "clipboard", { value: { writeText: async (text) => { window.copiedMcp = text; } } });
      Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.includes("复制 mcp.json"))?.click();
    })()`);
    await waitFor(() => evalJs('Boolean(window.copiedMcp?.includes("mcp_browser_fixture_bearer"))'), "The copy action did not produce the MCP configuration");
    await evalJs(`Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.includes("关闭配置"))?.click()`);
    await waitFor(() => evalJs('!document.querySelector("#issued-mcp-config")'), "Token plaintext remained in the page after closing");
    await waitFor(() => evalJs(`Boolean(document.querySelector('button[aria-label="令牌 token-browser-1 的操作"]'))`), "Issued token metadata did not refresh");
    await evalJs(`document.querySelector('button[aria-label="令牌 token-browser-1 的操作"]').click()`);
    await waitFor(() => evalJs('Boolean(document.querySelector("[role=menuitem]"))'), "Token revocation menu did not open");
    await evalJs(`Array.from(document.querySelectorAll("[role=menuitem]")).find((entry) => entry.textContent?.includes("吊销令牌"))?.click()`);
    await waitFor(() => evalJs('Boolean(document.querySelector("[data-slot=alert-dialog-content]"))'), "Token revocation confirmation missing");
    await evalJs(`Array.from(document.querySelectorAll("[role=alertdialog] button")).find((entry) => entry.textContent?.includes("吊销令牌"))?.click()`);
    await waitFor(() => evalJs('document.body?.innerText.includes("已吊销")'), "Token did not become revoked");

    state.sessionDomain = "B";
    state.sessionRole = "ADMIN";
    await send("Page.navigate", { url: `${baseUrl}/dispatches` });
    await waitFor(() => evalJs('document.body?.innerText.includes("已认领")'), "B administrator did not get the dispatch queue");
    assert(await evalJs('document.body?.innerText.includes("等待智能体认领")'), "B dispatch queue did not describe its waiting state");
    await evalJs(`document.querySelector("tbody button[aria-pressed]")?.click()`);
    await waitFor(() => evalJs('document.body?.innerText.includes("执行轨迹")'), "B dispatch detail did not expose the execution trail");
    assert(await evalJs(`Boolean(document.querySelector('nav a[href="/assistant"]') && document.querySelector('nav a[href="/mcp-access"]'))`), "B administrator lacked MCP or assistant nav entry");
    for (const width of widths) {
      await send("Emulation.setDeviceMetricsOverride", { width, height: 900, deviceScaleFactor: 1, mobile: width < 768 });
      await wait(80);
      assert(await evalJs('document.documentElement.scrollWidth <= window.innerWidth && document.querySelector("main").scrollWidth <= document.querySelector("main").clientWidth + 1'), `B dispatch layout overflows at ${width}px`);
    }

    await send("Page.navigate", { url: `${baseUrl}/` });
    await waitFor(() => evalJs('location.pathname === "/assistant" && Boolean(document.querySelector("#chat-message"))'), "Administrator did not default to Agent");
    await chatText("变更本域采购权威");
    await confirmCard("变更采购权威");
    await waitFor(() => evalJs(`Boolean(document.querySelector('main a[href="/management/op-authority"]'))`), "Authority card lacked original operation link");

    state.sessionDomain = "C";
    state.sessionRole = "AUDITOR";
    await send("Page.navigate", { url: `${baseUrl}/` });
    await waitFor(() => evalJs('location.pathname === "/assistant" && Boolean(document.querySelector("#chat-message"))'), "Auditor did not default to Agent");
    assert(await evalJs(`Boolean(document.querySelector('nav a[href="/mcp-access"]')) && !document.querySelector('nav a[href="/dispatches"]')`), "C auditor has incorrect navigation");
    await chatText("复核原核账案");
    await confirmCard("复核核账案");
    await waitFor(() => clickLabel("查看核账记录", "main"), "Audit card did not link the recorded check");
    await waitFor(() => evalJs(`document.body?.innerText.includes("MATCHED") && document.body?.innerText.includes("original-order") &&
      Boolean(document.querySelector('main a[href="/decisions/dec-1"]'))`), "Audit lookup did not show the original check");
    assert(state.observationWrites.length === 0, "An observation page submitted a business write");
    state.sessionDomain = "A";
    state.sessionRole = "BUYER";

    // Verify fallback ForbiddenPage renders a unique semantic <h1>
    await send("Page.navigate", { url: `${baseUrl}/non-existent-route` });
    await wait(500);
    const forbiddenH1 = await evalJs(`({
      count: document.querySelectorAll("h1").length,
      text: document.querySelector("h1")?.textContent?.trim() ?? "",
    })`);
    assert(
      forbiddenH1.count === 1 && forbiddenH1.text.includes("当前账号无权访问此页面"),
      `ForbiddenPage missing unique semantic <h1>: ${JSON.stringify(forbiddenH1)}`,
    );

    // 3c. Mobile (<768px) Sheet drawer open/Esc close + mobile top-center Toast position
    await send("Emulation.setDeviceMetricsOverride", {
      width: 320,
      height: 900,
      deviceScaleFactor: 1,
      mobile: true,
    });
    await send("Page.navigate", { url: `${baseUrl}/runs` });
    await wait(600);
    await evalJs(`document.querySelector('button[aria-label="打开导航菜单"]')?.click()`);
    await wait(250);
    assert(
      await evalJs(`Boolean(document.querySelector('[data-slot="sheet-content"]'))`),
      "Mobile Sheet drawer did not open at 320px",
    );
    await pressKey("Escape", "Escape", 27);
    await wait(600);
    assert(
      !(await evalJs(`Boolean(document.querySelector('[data-slot="sheet-content"]'))`)),
      "Mobile Sheet drawer did not close on Escape",
    );

    // Verify ConfirmDialog at 320px viewport keeps >= 12px horizontal margin on both sides
    await send("Page.navigate", { url: `${baseUrl}/assistant` });
    await waitFor(() => evalJs('Boolean(document.querySelector("#chat-message"))'), "Mobile Agent composer not loaded");
    await chatText("暂停原授权");
    await waitFor(() => clickLabel("暂停 G1", 'main [aria-label="暂停 G1"]'), "Mobile operation card not loaded");
    await waitFor(() => evalJs('Boolean(document.querySelector("[role=alertdialog]"))'), "Mobile confirmation not opened");
    const mobileDialogRect = await evalJs(`(() => {
      const el = document.querySelector('[data-slot="alert-dialog-content"]');
      if (!el) return null;
      const r = el.getBoundingClientRect();
      return { left: r.left, right: r.right, width: r.width, vw: window.innerWidth };
    })()`);
    assert(
      mobileDialogRect &&
        mobileDialogRect.left >= 12 &&
        mobileDialogRect.vw - mobileDialogRect.right >= 12,
      `ConfirmDialog at 320px should keep horizontal inset, got ${JSON.stringify(mobileDialogRect)}`,
    );
    await pressKey("Escape", "Escape", 27);
    await wait(600);

    // 4. Empty /runs single-primary-button check & ErrorState retry check
    await send("Emulation.setDeviceMetricsOverride", {
      width: 1280,
      height: 900,
      deviceScaleFactor: 1,
      mobile: false,
    });
    state.emptyRuns = true;
    await send("Page.navigate", { url: `${baseUrl}/runs` });
    await wait(600);
    const emptyPrimaryButtons = await evalJs(`(() => {
      const buttons = Array.from(document.querySelectorAll('main button[data-slot="button"]'));
      return buttons.filter((b) => b.className.includes("bg-primary")).length;
    })()`);
    assert(
      emptyPrimaryButtons === 1,
      `Expected exactly 1 primary button on empty /runs page, got ${emptyPrimaryButtons}`,
    );

    state.emptyRuns = false;
    state.runsError = true;
    await send("Page.navigate", { url: `${baseUrl}/runs` });
    await wait(600);
    const errorStateOk = await evalJs(`(() => {
      const alert = document.querySelector('main [role="alert"]');
      return Boolean(alert && alert.textContent.includes("STATE_UNAVAILABLE") && alert.textContent.includes("重新加载"));
    })()`);
    assert(errorStateOk, "ErrorState alert with error code and retry button missing on /runs error");
    state.runsError = false;

    // 5. Unauthenticated /login at 320px: keyboard Tab + Enter login, pending anti-duplicate-submit, mobile Toast
    state.authenticated = false;
    state.loginDelayMs = 400;
    state.loginCalls = 0;
    await send("Emulation.setDeviceMetricsOverride", {
      width: 320,
      height: 900,
      deviceScaleFactor: 1,
      mobile: true,
    });
    await send("Page.navigate", { url: `${baseUrl}/login` });
    await wait(600);
    const loginCheck = await evalJs(`({
      path: location.pathname,
      docOverflow: document.documentElement.scrollWidth > window.innerWidth,
      h1Count: document.querySelectorAll("h1").length,
    })`);
    assert(
      loginCheck.path === "/login" && !loginCheck.docOverflow && loginCheck.h1Count === 1,
      `Login page check failed: ${JSON.stringify(loginCheck)}`,
    );

    // Keyboard Tab navigation moves focus onto an interactive control on /login
    await pressKey("Tab", "Tab", 9);
    await wait(100);
    const activeTag = await evalJs(`document.activeElement?.tagName ?? ""`);
    assert(
      ["A", "BUTTON", "INPUT"].includes(activeTag),
      `Expected keyboard Tab focus on an interactive element, got ${activeTag}`,
    );

    // Fill username -> Tab to password -> Enter twice to verify pending disabled & single POST
    await evalJs(`document.querySelector("#login-username")?.focus()`);
    await send("Input.insertText", { text: "u" });
    await pressKey("Tab", "Tab", 9);
    await wait(50);
    assert(
      await evalJs(`document.activeElement?.id === "login-password"`),
      "Tab from #login-username did not focus #login-password",
    );
    await send("Input.insertText", { text: "demo-secret" });
    await pressKey("Enter", "Enter", 13, "\r");
    await wait(80);
    // Attempt a duplicate Enter & click while request is in-flight
    await pressKey("Enter", "Enter", 13, "\r");
    const pendingState = await evalJs(`(() => {
      const btn = document.querySelector('button[type="submit"]');
      if (btn) btn.click();
      return {
        disabled: Boolean(btn?.disabled),
        text: btn?.textContent ?? "",
      };
    })()`);
    assert(
      pendingState.disabled && pendingState.text.includes("正在验证身份"),
      `Expected pending disabled login button while submitting, got ${JSON.stringify(pendingState)}`,
    );

    await wait(700);
    assert(
      state.loginCalls === 1,
      `Expected exactly 1 /session/login call (anti-duplicate submit), got ${state.loginCalls}`,
    );
    const postLogin = await evalJs(`(() => {
      const list = document.querySelector("[data-sonner-toaster]");
      return {
        path: location.pathname,
        toastY: list?.getAttribute("data-y-position"),
        toastX: list?.getAttribute("data-x-position"),
      };
    })()`);
    assert(
      postLogin.path === "/assistant" && postLogin.toastY === "top" && postLogin.toastX === "center",
      `Expected redirect to /assistant with mobile top-center toast, got ${JSON.stringify(postLogin)}`,
    );

    // Verify zero CSP violations, console errors, or uncaught exceptions
    const errors = [];
    for (const ev of events) {
      if (
        ev.method === "Log.entryAdded" &&
        (ev.params.entry.level === "error" ||
          (ev.params.entry.text || "").includes("Content Security Policy"))
      ) {
        const entryUrl = ev.params.entry.url || "";
        const isExpectedSimulatedApiStatus =
          ev.params.entry.source === "network" &&
          (entryUrl.includes("/api/runs") ||
            entryUrl.includes("/api/session") ||
            ((entryUrl.endsWith("/api/assistant/chat") || entryUrl.endsWith("/confirm")) && ev.params.entry.text.includes("503 (Service Unavailable)")));
        if (!isExpectedSimulatedApiStatus) {
          errors.push(ev.params.entry);
        }
      }
      if (ev.method === "Runtime.exceptionThrown") {
        errors.push(ev.params.exceptionDetails);
      }
      if (ev.method === "Runtime.consoleAPICalled" && ev.params.type === "error") {
        errors.push(ev.params.args.map((a) => a.value || a.description).join(" "));
      }
    }
    assert(
      errors.length === 0,
      `Unexpected CSP/console/runtime errors: ${JSON.stringify(errors)}`,
    );

    console.log(
      "Browser verification passed: strict CSP, offline fonts, themes, responsive navigation, Agent operation cards, dispatch trail, C reconciliation, assistant fallback, and MCP token issue, copy, and revoke.",
    );
    ws.close();
  } finally {
    chrome.kill("SIGTERM");
    server.close();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
