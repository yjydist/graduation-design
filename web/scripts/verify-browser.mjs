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
    mode: "RESOURCE_PREAUTHORIZED",
    maxAmountMinor: 100000,
    expiresAt: 1764140400,
    delegateDid: "did:web:a.example:agent:a1",
    description: "使用 RP 模式采购 1 件 P1",
  },
  steps: [
    {
      stage: "REGISTER_TASK",
      status: "CONFIRMED",
      operationId: "op-1",
      txId: "tx-1",
      validationCode: "VALID",
      at: 1764136801,
    },
    {
      stage: "DELIVER_G0",
      status: "DELIVERED",
      grantId: "grant-g0-001",
      at: 1764136802,
    },
    {
      stage: "DELIVER_G1",
      status: "DELIVERED",
      grantId: "grant-g1-001",
      at: 1764136803,
    },
  ],
  traces: [
    {
      step: 0,
      toolName: "reconcile_order",
      output: {
        actionStatus: "OUTCOME_UNKNOWN",
        actionId: "act-1",
        decisionId: "dec-1",
        grant: { grantId: "grant-g2-001" },
      },
      isError: false,
      durationMs: 120,
    },
    {
      step: 1,
      toolName: "request_quote",
      output: { decision: "ALLOW", quoteId: "quote-p1", totalAmountMinor: 80000 },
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
      mode: "RESOURCE_PREAUTHORIZED",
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
      mode: "RESOURCE_PREAUTHORIZED",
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
      action: "order:create",
      outcome: "DENY",
      code: "AMOUNT_LIMIT_EXCEEDED",
      failedObjectId: "grant-g1-001",
      blockNumber: 12,
      blockHash: "sha256:deadbeef",
      policyDigest: "sha256:pol1",
      contextVersion: 3,
      probeDeadline: 1764137000,
      decisionAt: 1764136840,
    },
    {
      requestId: "req-precheck-001",
      action: "order:precheck",
      outcome: "DENY",
      code: "GRANT_SUSPENDED",
      blockNumber: 0,
      blockHash: "",
      policyDigest: "",
      contextVersion: 0,
      probeDeadline: 0,
      decisionAt: 1764136838,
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

    if (urlPath.startsWith("/api/v1/")) {
      if (urlPath === "/api/v1/health/ready") {
        return sendJson(200, { domainId: "A", ready: true });
      }
      if (urlPath === "/api/v1/session/login" && req.method === "POST") {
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
      if (urlPath === "/api/v1/session") {
        if (!state.authenticated) {
          return sendJson(401, {
            requestId: "req-unauth",
            code: "SESSION_REQUIRED",
            decisionId: null,
            message: "active local session required",
          });
        }
        return sendJson(200, {
          domainId: "A",
          subjectId: "did:web:a.example:user:u",
          role: "BUYER",
          actions: ["managePurchasingAuthority", "procure", "auditDecisions"],
          csrfToken: "a".repeat(43),
        });
      }
      if (urlPath.startsWith("/api/v1/drafts/")) {
        return sendJson(200, RUN_FIXTURE.task);
      }
      if (urlPath === "/api/v1/management/purchasing-authority") {
        return sendJson(200, {
          domainId: "A",
          expectedRevision: 2,
          purchasingAuthority: "did:web:a.example:svc:pa",
          eligibleServiceIds: ["did:web:a.example:svc:pa"],
        });
      }
      if (urlPath.startsWith("/api/v1/operations/")) {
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
      if (urlPath === "/api/v1/runs") {
        if (state.runsError) {
          return sendJson(503, {
            requestId: "req-runs-err",
            code: "STATE_UNAVAILABLE",
            decisionId: null,
            message: "procurement state unavailable",
          });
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
      if (urlPath.startsWith("/api/v1/runs/")) {
        return sendJson(200, RUN_FIXTURE);
      }
      if (urlPath.startsWith("/api/v1/decisions/")) {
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
          action: "order:create",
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
          failedObjectId: "grant-g1-001",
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

async function waitFor(check, message) {
  for (let attempt = 0; attempt < 100; attempt++) {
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
      "/chat",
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
      const text = document.body.innerText;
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

    // Switch inner evidence tab to Decisions timeline and verify precheck blockNumber=0 renders em-dash
    await evalJs(`(() => {
      const tab = Array.from(document.querySelectorAll('[role="tab"]')).find((t) =>
        t.textContent?.includes("决策时间线"),
      );
      tab?.click();
    })()`);
    await wait(200);
    const precheckBlockCheck = await evalJs(`(() => {
      const items = Array.from(document.querySelectorAll("ol li"));
      const precheckItem = items.find((li) => li.textContent?.includes("预检记录"));
      if (!precheckItem) return null;
      const dts = Array.from(precheckItem.querySelectorAll("dt"));
      const blockDt = dts.find((dt) => dt.textContent?.trim() === "采用块高");
      const blockDd = blockDt?.nextElementSibling?.textContent?.trim() ?? null;
      return blockDd;
    })()`);
    assert(
      precheckBlockCheck === "—",
      `Expected precheck decision without block to render '—', got ${JSON.stringify(precheckBlockCheck)}`,
    );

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
      await evalJs(`document.body.innerText.includes("预检记录") &&
        Array.from(document.querySelectorAll('[role="tab"][aria-selected="true"]'))
          .some((tab) => tab.textContent.includes("决策时间线"))`),
      "Evidence refresh failure removed the loaded evidence or reset its selected tab",
    );
    await evalJs(`(${evidenceRefreshAlert})?.querySelector("button")?.click()`);
    await waitFor(
      () => evalJs(`!(${evidenceRefreshAlert}) && document.body.innerText.includes("预检记录")`),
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
      return Boolean(activeTab && activeTab.textContent.includes("工具轨迹") && document.body.innerText.includes("服务调用"));
    })()`);
    assert(tabsKeyboardOk, "Keyboard ArrowRight/Enter failed to switch RunDetail tabs to ToolTraces");

    const openedDialog = await evalJs(`(() => {
      const btn = Array.from(document.querySelectorAll("button")).find((b) => b.textContent.includes("暂停 G1"));
      if (!btn) return false;
      btn.click();
      return true;
    })()`);
    assert(openedDialog, "Suspend G1 trigger button not found");
    await wait(250);
    assert(
      await evalJs(`Boolean(document.querySelector('[data-slot="alert-dialog-content"]'))`),
      "ConfirmDialog did not open",
    );
    await pressKey("Escape", "Escape", 27);
    await wait(600);
    assert(
      !(await evalJs(`Boolean(document.querySelector('[data-slot="alert-dialog-content"]'))`)),
      "ConfirmDialog did not close on Escape",
    );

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
    await evalJs(`document.querySelector('[data-slot="dropdown-menu-trigger"]')?.click()`);
    await wait(250);
    assert(
      await evalJs(`Boolean(document.querySelector('[data-slot="dropdown-menu-content"]') && document.body.innerText.includes("退出登录"))`),
      "Topbar user DropdownMenu failed to render menu label and logout item",
    );
    await pressKey("Escape", "Escape", 27);
    await wait(200);
    assert(
      !(await evalJs(`Boolean(document.querySelector('[data-slot="dropdown-menu-content"]'))`)),
      "Topbar user DropdownMenu did not close on Escape",
    );

    // 3b. Field-level ARIA validation & Base UI Select label checks on Management, Decisions, Chat, and DraftEditor
    await send("Page.navigate", { url: `${baseUrl}/management` });
    await wait(600);
    // Select the clear-PA sentinel option and verify trigger renders Chinese label (not __CLEAR_PA__)
    await evalJs(`document.querySelector('#pa-service-select')?.click()`);
    await wait(250);
    const selectedClear = await evalJs(`(() => {
      const items = Array.from(document.querySelectorAll('[data-slot="select-item"]'));
      const clearItem = items.find((el) => el.textContent?.includes("清除当前采购权威"));
      if (!clearItem) return false;
      clearItem.click();
      return true;
    })()`);
    assert(selectedClear, "ManagementPage clear PA SelectItem not found");
    await wait(200);
    const paTriggerText = await evalJs(
      `document.querySelector('#pa-service-select')?.textContent?.trim() ?? ""`,
    );
    assert(
      paTriggerText.includes("清除当前采购权威") && !paTriggerText.includes("__CLEAR_PA__"),
      `ManagementPage Select trigger exposed raw sentinel: ${paTriggerText}`,
    );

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
          document.body.innerText.includes("已确认");
      })()`),
      "The replacement lookup did not show its result and clear pending feedback",
    );
    assert(
      state.operationReads.filter(({ operationId }) => operationId === "op-slow").length === 1,
      "The pending operation ID triggered another request",
    );

    await send("Page.navigate", { url: `${baseUrl}/chat/${RUN_FIXTURE.draftId}` });
    await wait(700);
    // Verify DraftEditor Select triggers show human-readable labels, and ChatPage empty submit shows role="alert"
    const draftSelectLabels = await evalJs(`({
      productText: document.querySelector("#draft-product")?.textContent?.trim() ?? "",
      modeText: document.querySelector("#draft-mode")?.textContent?.trim() ?? "",
    })`);
    assert(
      draftSelectLabels.productText.includes("P1 标准采购品") &&
        !draftSelectLabels.productText.includes("urn:grad:product:P1") &&
        draftSelectLabels.modeText.includes("RP / 供应商预授权") &&
        !draftSelectLabels.modeText.includes("RESOURCE_PREAUTHORIZED"),
      `DraftEditor Select triggers exposed raw values: ${JSON.stringify(draftSelectLabels)}`,
    );
    // Verify disabled Save button exposes tooltip on keyboard Tab focus
    await evalJs(`document.querySelector("#draft-description")?.focus()`);
    await pressKey("Tab", "Tab", 9);
    await wait(250);
    const saveTooltipText = await evalJs(
      `document.querySelector('[data-slot="tooltip-content"]')?.textContent?.trim() ?? ""`,
    );
    assert(
      saveTooltipText.includes("当前草稿尚无未保存的修改"),
      `Expected disabled Save button tooltip explanation on keyboard Tab, got ${JSON.stringify(saveTooltipText)}`,
    );
    await pressKey("Escape", "Escape", 27);
    await wait(150);
    await evalJs(`(() => {
      const form = document.querySelector("#chat-message")?.closest("form");
      form?.querySelector('button[type="submit"]')?.click();
    })()`);
    await wait(150);
    assert(
      await evalJs(`Boolean(document.querySelector('#chat-message-hint[role="alert"]'))`),
      "ChatPage missing role=alert on invalid message hint",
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
      `Expected disabled ChatPage submit button tooltip when over 4000 code points, got ${JSON.stringify(chatOverLimitTooltip)}`,
    );
    await pressKey("Escape", "Escape", 27);
    await wait(120);

    await evalJs(`(() => {
      const setNative = (el, val) => {
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set;
        setter.call(el, val);
        el.dispatchEvent(new Event("input", { bubbles: true }));
      };
      const qty = document.querySelector("#draft-quantity");
      const did = document.querySelector("#draft-delegate");
      if (qty) setNative(qty, "0");
      if (did) setNative(did, "not-a-did");
    })()`);
    await wait(100);
    // When dirty, disabled Confirm button must expose tooltip on hover explaining to save first
    const confirmRect = await evalJs(`(() => {
      const confirmBtn = Array.from(document.querySelectorAll("button")).find((b) =>
        b.textContent?.includes("确认并派单"),
      );
      const trigger = confirmBtn?.closest('[data-slot="tooltip-trigger"]');
      if (!trigger) return null;
      trigger.scrollIntoView({ block: "center" });
      const rect = trigger.getBoundingClientRect();
      return { x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
    })()`);
    assert(confirmRect, "Disabled Confirm button TooltipTrigger wrapper not found");
    await send("Input.dispatchMouseEvent", {
      type: "mouseMoved",
      x: confirmRect.x,
      y: confirmRect.y,
    });
    await wait(250);
    const confirmTooltipText = await evalJs(
      `document.querySelector('[data-slot="tooltip-content"]')?.textContent?.trim() ?? ""`,
    );
    assert(
      confirmTooltipText.includes("请先保存草稿修改"),
      `Expected disabled Confirm button tooltip explanation on hover, got ${JSON.stringify(confirmTooltipText)}`,
    );
    await send("Input.dispatchMouseEvent", { type: "mouseMoved", x: 0, y: 0 });
    await wait(150);
    await evalJs(`(() => {
      const btn = Array.from(document.querySelectorAll("button")).find((b) => b.textContent.includes("保存草稿修改"));
      btn?.click();
    })()`);
    await wait(150);
    assert(
      await evalJs(`(() => {
        const qty = document.querySelector("#draft-quantity");
        const did = document.querySelector("#draft-delegate");
        return (
          qty?.getAttribute("aria-invalid") === "true" &&
          Boolean(document.querySelector('#draft-quantity-error[role="alert"]')) &&
          did?.getAttribute("aria-invalid") === "true" &&
          Boolean(document.querySelector('#draft-delegate-error[role="alert"]'))
        );
      })()`),
      "DraftEditor missing per-field aria-invalid / alert error feedback",
    );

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
    await send("Page.navigate", { url: `${baseUrl}/runs/${RUN_FIXTURE.runId}` });
    await wait(700);
    await evalJs(`(() => {
      const btn = Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.includes("暂停 G1"));
      btn?.click();
    })()`);
    await wait(250);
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
      postLogin.path === "/runs" && postLogin.toastY === "top" && postLogin.toastX === "center",
      `Expected redirect to /runs with mobile top-center toast, got ${JSON.stringify(postLogin)}`,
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
          (entryUrl.includes("/api/v1/runs") ||
            entryUrl.includes("/api/v1/session"));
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
      "Browser verification passed: strict CSP, offline fonts, Light/Dark persistence, 320/768/1024/1440px zero overflow, opaque sticky cells, single primary button, G1 ceiling comparison, Dialog Esc, and Toast.",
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
