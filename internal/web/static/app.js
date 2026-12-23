"use strict";

const $ = (id) => document.getElementById(id);
const timeFormat = new Intl.DateTimeFormat("zh-CN", {
  hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
});
const numberFormat = new Intl.NumberFormat("zh-CN");
const demoForm = $("demo-form");
const fragmentToken = new URLSearchParams(location.hash.slice(1)).get("operator");
if (fragmentToken) {
  history.replaceState(null, "", location.pathname + location.search);
  sessionStorage.removeItem("grad-allocation");
  sessionStorage.setItem("grad-operator", fragmentToken);
}
// Keep this page's authority fixed, even if the same port hosts another demo
// before the next response can identify its allocation.
const operatorToken = sessionStorage.getItem("grad-operator");
const canWrite = !!operatorToken;
let allocation = canWrite && sessionStorage.getItem("grad-allocation");
let snapshot, agent, demo, task;
let busy = false, polling = false, stopped = false;
let agentSequence = 0, agentError = "";

function element(tag, label, className) {
  const node = document.createElement(tag);
  if (label !== undefined) node.textContent = label;
  if (className) node.className = className;
  return node;
}

async function request(path, body) {
  if (stopped) throw new Error("当前会话已结束");
  const response = await fetch(path, body === undefined ? {} : {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: "Bearer " + (operatorToken || "") },
    body: JSON.stringify(body),
  });
  // A recycled port can now serve a different instance, even under the same name.
  // Neither local evidence nor the operator session belongs to the new allocation.
  const id = response.headers?.get("X-Grad-Allocation");
  if (!stopped && id && allocation && allocation !== id) {
    stopUpdates();
    if (sessionStorage.getItem("grad-operator") === operatorToken) {
      sessionStorage.removeItem("grad-operator");
      sessionStorage.removeItem("grad-allocation");
    }
    document.body.hidden = true;
    location.reload();
  }
  if (stopped) throw new Error("当前会话已结束");
  if (id && !allocation) {
    allocation = id;
    if (canWrite) sessionStorage.setItem("grad-allocation", id);
  }
  if (response.ok) {
    const reply = await response.json();
    if (stopped) throw new Error("当前会话已结束");
    if (!isObject(reply)) throw new Error("响应格式无效");
    return reply;
  }
  const reply = await response.json().catch(() => null);
  const hints = {
    CONSOLE_OPERATOR_REQUIRED: "请使用本次演示的操作链接",
    RUN_BUSY: "当前已有采购运行", RUN_CONFLICT: "运行标识已变更, 请刷新",
    BUYER_UNAVAILABLE: "请检查买家钱包与有效委托", AGENT_UNAVAILABLE: "B 域模型采购不可用",
  };
  throw new Error(hints[reply?.reason] || reply?.code || `HTTP ${response.status}`, {cause: reply});
}

function hasID(value) {
  return typeof value === "string" && value.trim().length > 0;
}

async function submitChange(path, body) {
  if (!canWrite) throw new Error("只读会话无法执行操作");
  const reply = await request(path, body);
  if (reply.code !== "ALLOW" || (path === "/api/tasks" && !hasID(reply.grantId))) {
    throw new Error("操作回执不完整, 请核对最新状态");
  }
  return reply;
}

function renderCatalog(items) {
  $("catalog-notice").hidden = items.length > 0;
  $("catalog-notice").textContent = "供应商暂未提供商品, 可稍后刷新.";
  $("catalog-items").replaceChildren(...items.map(item => {
    const row = element("li");
    const icon = $("monitor-icon").content.cloneNode(true);
    const name = element("div");
    name.append(element("strong", item.name), element("small", item.productId + " / " + item.resolution));
    row.price = item.unitPriceCents;
    row.comparison = element("small");
    row.append(icon, name, element("span", yuan(row.price)), row.comparison);
    return row;
  }));
}

// Compare one catalog item with the form, independent of any past gateway decision.
function comparePrices(limit) {
  $("catalog-basis").textContent = limit ? "单笔上限 " + yuan(limit) : "";
  for (const row of $("catalog-items").children) {
    const over = limit && row.price > limit;
    row.comparison.textContent = !limit ? "" : over ? "超出 " + yuan(row.price - limit) : "额度内";
    row.comparison.className = over ? "over-limit" : "";
  }
}

function yuan(cents) {
  return cents == null ? "未记录" : `${numberFormat.format(cents + "e-2")} 元`;
}

// Move the decimal point in the text before converting any significant digits.
function yuanToCents(value) {
  const match = /^(\d+|\d*\.\d+)(?:e([+-]?\d+))?$/i.exec(value);
  if (!match) return null;
  const [whole, fraction = ""] = match[1].split(".");
  const digits = (whole + fraction).replace(/^0+/, "");
  const length = digits.length - fraction.length + Number(match[2] || 0) + 2;
  if (!digits || length < 1 || length > 16 || /[1-9]/.test(digits.slice(length))) return null;
  const cents = Number(digits.slice(0, length).padEnd(length, "0"));
  return positiveInteger(cents) ? cents : null;
}

function purchaseInput() {
  const fields = demoForm.elements;
  const goal = fields.goal.value.trim();
  const length = Array.from(goal).length;
  const limit = yuanToCents(fields.maxYuan.value);
  const goalError = !goal ? "请填写采购目标." : length > 300 ? "采购目标最多 300 个字符, 请缩短后重试." : "";
  return {goal, length, goalError, limit, mode: fields.mode.value};
}

function validTime(seconds) {
  return Number.isSafeInteger(seconds) && Number.isFinite(new Date(seconds * 1000).getTime());
}

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function positiveInteger(value) {
  return Number.isSafeInteger(value) && value > 0;
}

const runLabels = {
  running: "运行中", completed: "已结束", failed: "运行失败", timeout: "已超时", cancelled: "已取消",
};
const stageLabels = {model: "模型服务", tools: "工具调用", tool_limit: "超过工具调用上限"};
const toolLabels = {list_catalog: "查询目录", request_quote: "询价", create_order: "下单"};
const riskLabels = {NORMAL: "正常", ELEVATED: "仅询价", BLOCKED: "阻断"};
const grantLabels = {ACTIVE: "已启用", SUSPENDED: "已暂停", REVOKED: "已撤销"};

// Only the server resolves the purchase. This view selects its evidence
// without changing the signed request or the original tool transcript.
function resultStep(run) {
  const {steps, result} = run;
  if (!result) return;
  const {state, index, reconciled} = result;
  const step = steps[index];
  if (!Number.isInteger(index) || !step || !["pending", "quoted", "approved", "denied"].includes(state)) {
    throw new Error("运行结果不完整");
  }
  const execution = state === "pending" ? undefined : reconciled || step.execution;
  if ((state !== "pending" && execution?.decision?.taskId !== run.taskId) ||
      (state === "approved" && !hasID(execution?.order?.orderId)) ||
      (state === "quoted" && !hasID(execution?.quote?.quoteId))) throw new Error("本轮回执不完整");
  return {...step, index, state, execution, reconciled};
}

function applyAgent(next) {
  const run = next.run;
  if (typeof next.available !== "boolean" || !hasID(next.nextRunId) || (run &&
      (!hasID(run.runId) || !hasID(run.taskId) || !hasID(run.actor) ||
       !Object.hasOwn(runLabels, run.status) || !Array.isArray(run.steps)))) {
    throw new Error("运行状态不完整");
  }
  agent = next;
  agentError = "";
  const selected = demo?.run;
  if (!selected) return;
  const terminal = selected.status && !["unknown", "running"].includes(selected.status);
  if (run?.runId !== selected.runId || run.taskId !== demo.taskId || run.actor !== "B1") {
    if (!terminal) selected.status = "unknown";
    return;
  }
  // A completed run may acquire an audit receipt, but no more tool calls.
  const prior = selected.result;
  if (terminal && (prior?.state !== "pending" || run.status !== selected.status ||
      run.steps.length !== selected.steps.length)) return;
  if (selected.steps.some((s, i) => JSON.stringify(s) !== JSON.stringify(run.steps[i])) ||
      run.steps.some(s => !hasID(s?.tool) || !hasID(s.code) ||
        (s.execution && s.execution.decision?.taskId !== run.taskId))) {
    throw new Error("步骤与已确认记录不匹配");
  }
  const result = resultStep(run);
  const advances = !prior || result?.index > prior.index;
  const resolves = prior?.state === "pending" && result?.index === prior.index &&
    result.reconciled && ["approved", "denied"].includes(result.state);
  if (terminal && !resolves) return;
  const current = advances || resolves ? result : prior;
  const last = run.steps.at(-1);
  if (last?.tool === "create_order" && (last.execution || last.code === "UNCONFIRMED") &&
      (current?.index !== run.steps.length - 1 || current.state === "quoted")) throw new Error("缺少本轮下单结果");
  demo.run = {...run, result: current};
}

async function loadState() {
  const data = await request("/api/state");
  if (!hasID(data.instance?.name) ||
      !Array.isArray(data.actors) || !data.actors.some(a => a.name === "B1" && hasID(a.did)) ||
      !Array.isArray(data.catalog) || !data.catalog.every(item => hasID(item.productId) &&
        hasID(item.name) && hasID(item.resolution) && positiveInteger(item.unitPriceCents))) throw new Error("实例或商品目录不完整");
  snapshot = data;
  $("instance").textContent = data.instance.name + " / " + data.instance.channel;
  renderCatalog(data.catalog);
}

function nameOf(did) {
  return snapshot.actors.find(actor => actor.did === did)?.name || did;
}

function grantPath(grants) {
  const path = [];
  const byID = new Map(grants.map(g => [g.id, g]));
  let current = byID.get(demo.leafId);
  while (current) {
    path.unshift(current);
    byID.delete(current.id);
    current = byID.get(current.parentId);
  }
  const root = demo.mode === "RESOURCE_PREAUTH" ? "C0" : "A0";
  if (path.length !== 3 || path[0].parentId || nameOf(path[0].iss) !== root ||
      nameOf(path[0].sub) !== "A1" || nameOf(path[1].sub) !== "B0" || nameOf(path[2].sub) !== "B1" ||
      path[0].sub !== path[1].iss || path[1].sub !== path[2].iss) throw new Error("委托路径不完整");
  return path;
}

async function loadTask() {
  const id = demo.taskId;
  const data = await request("/api/tasks/" + encodeURIComponent(id));
  if (data.id !== id || data.mode !== demo.mode || !validTime(data.exp) || !Object.hasOwn(riskLabels, data.risk) ||
      !data.grants?.every(g => g.taskId === id && hasID(g.id) && Object.hasOwn(grantLabels, g.status)) ||
      !data.events?.every(e => hasID(e.id) && hasID(e.txId) && positiveInteger(e.block))) {
    throw new Error("任务或证据不完整");
  }
  task = {...data, path: grantPath(data.grants)};
}

function warning(message) {
  $("state-warning").hidden = !message;
  $("state-warning").textContent = message;
  $("connection").dataset.connected = String(!message);
  $("connection").textContent = message ? "读取异常" : "已加载";
}

async function refreshTask() {
  try {
    if (demo?.leafId) await loadTask();
    warning("");
  } catch (error) {
    warning("任务状态可能已过期, 请刷新. " + error.message);
  }
}

function refresh() {
  if (polling) return;
  return operate(async () => {
    try {
      await loadState();
    } catch (error) {
      if (!snapshot) {
        $("instance").textContent = "会话不可用";
        $("catalog-notice").textContent = "未能读取目录, 请刷新.";
      }
      warning("会话信息不可用, 请刷新. " + error.message);
      return;
    }
    await readAgent();
    await refreshTask();
  });
}

async function readAgent() {
  const version = ++agentSequence;
  try {
    const next = await request("/api/demo/agent");
    if (version === agentSequence) applyAgent(next);
  } catch (error) {
    if (version === agentSequence) agentError = "模型状态读取失败, 请刷新. " + error.message;
  }
}

function running() {
  return demo?.run?.status === "running";
}

// A foreground operation invalidates any older poll, including one that may
// still hold the pre-cancellation state.
async function operate(work, feedback = $("demo-feedback")) {
  if (busy || stopped) return;
  busy = true;
  ++agentSequence;
  feedback.textContent = "";
  render();
  try {
    await work();
  } catch (error) {
    if (!stopped) {
      feedback.className = "error";
      feedback.textContent = error.message;
    }
  } finally {
    busy = false;
    render();
  }
}

function runDemo() {
  if ($("demo-run").disabled || !demoForm.reportValidity()) return;
  const {goal, goalError, mode, limit} = purchaseInput();
  if (goalError || !limit) return;
  return operate(async () => {
    const taskId = "demo-" + crypto.randomUUID();
    demo = {taskId, mode, goal, limit};
    task = undefined;
    $("grant-feedback").textContent = "";
    $("demo-evidence").open = false;
    render();
    try {
      const reply = await submitChange("/api/tasks", {id: taskId, mode, maxCents: limit});
      demo.leafId = reply.grantId;
    } catch (error) {
      demo.error = error.message;
      throw error;
    }
    const runId = agent.nextRunId;
    demo.run = {runId, steps: []};
    try {
      applyAgent(await request("/api/demo/runs", {runId, taskId, goal}));
    } catch (error) {
      const {code, reason} = error.cause ?? {};
      const refused = ["RUN_BUSY", "RUN_CONFLICT", "BUYER_UNAVAILABLE"].includes(reason) ||
        code === "INVALID_SCHEMA" || code === "UNAUTHORIZED";
      demo.run.status = refused ? "rejected" : "unknown";
      demo.error = error.message;
      await readAgent();
    }
    await refreshTask();
  });
}

function change(path, body) {
  const feedback = $("grant-feedback");
  return operate(async () => {
    try {
      await submitChange(path, body);
      feedback.className = "";
      feedback.textContent = "操作已提交";
    } finally {
      await refreshTask();
    }
  }, feedback);
}

function renderControls() {
  const locked = busy || running() || !canWrite;
  for (const field of demoForm.querySelectorAll("input, textarea")) field.disabled = locked;
  const other = agent?.run?.status === "running" && !running();
  $("agent-cancel").hidden = !running() || !canWrite;
  $("agent-cancel").disabled = busy;
  $("refresh").disabled = busy || polling;
  $("read-only").hidden = canWrite;
  if (!canWrite) $("read-only").textContent = "当前为只读会话. 请使用本次演示的操作链接.";
  const loading = busy && !agent && !agentError;
  $("model-name").textContent = agent?.model || (loading ? "正在读取" : "不可用");
  $("demo-hint").dataset.error = String(!!agentError || agent?.available === false);
  $("demo-hint").textContent = agentError || (loading ? "正在读取模型配置" :
    !agent ? "请刷新以读取模型配置." :
    !agent.available ? "模型不可用, 请检查 .env 后重启演示." :
    other ? "已有其他采购运行, 请稍后刷新." :
    "B1 可放弃采购. 成交后仅生成模拟订单.");

  const {goal, length, goalError, limit, mode} = purchaseInput();
  $("goal-count").textContent = length + " / 300";
  $("goal-error").textContent = goalError;
  $("limit-error").textContent = limit ? "" : "请输入 0.01 到 90071992547409.91 元之间的金额, 精确到分.";
  demoForm.elements.goal.ariaInvalid = String(!!goalError);
  demoForm.elements.maxYuan.ariaInvalid = String(!limit);
  $("demo-run").disabled = locked || !snapshot || !agent?.available || !!agentError || other || !limit || !!goalError;
  comparePrices(limit);
  const edited = demo && (limit !== demo.limit || mode !== demo.mode || goal !== demo.goal);
  $("result-context").textContent = edited ? "上轮结果" : "C 域";
}

function renderInterventions() {
  $("manage-grants").hidden = !task;
  $("intervention").hidden = !task;
  if (!task) return;
  const root = $("interventions");
  const key = JSON.stringify([task.id, task.risk, task.path, busy]);
  if (root.renderKey === key) return;
  root.renderKey = key;
  const risk = element("select");
  risk.setAttribute("aria-label", "任务风控");
  risk.disabled = !canWrite || busy;
  for (const [code, label] of Object.entries(riskLabels)) risk.add(new Option(label, code));
  risk.value = task.risk;
  risk.addEventListener("change", () => change("/api/tasks/" + task.id + "/risk", {risk: risk.value}));
  const group = element("div", undefined, "toolbar");
  group.append(element("strong", "任务风控"), risk);
  root.replaceChildren(group);
  for (const grant of task.path) {
    const row = element("div", undefined, "toolbar");
    const label = nameOf(grant.iss) + " -> " + nameOf(grant.sub);
    const badge = element("span", grantLabels[grant.status], "grant-status");
    badge.dataset.value = grant.status;
    row.append(element("strong", label), badge);
    function action(text, status) {
      const revoke = status === "REVOKED";
      const button = element("button", text, revoke ? "danger" : "");
      button.disabled = !canWrite || busy;
      button.addEventListener("click", () => {
        if (!revoke || window.confirm("确认撤销 " + label + " 的委托? 此操作无法撤回.")) {
          change("/api/grants/" + encodeURIComponent(grant.id) + "/status", {status});
        }
      });
      row.append(button);
    }
    if (grant.status !== "REVOKED") {
      if (grant.status === "ACTIVE") action("暂停", "SUSPENDED");
      else action("恢复", "ACTIVE");
      action("撤销", "REVOKED");
    }
    root.append(row);
  }
}

function renderVerdict(step) {
  const run = demo?.run;
  const {decision, order, quote} = step?.execution ?? {};
  const status = runLabels[run?.status] || (run?.status === "unknown" ? "终态未知, 请刷新" : "");
  $("agent-progress").textContent = status ? ["B1", status, stageLabels[run.stage]].filter(Boolean).join(" / ") : "";
  function display(state, title, body, code = "", label = "详情") {
    $("verdict").dataset.state = state;
    $("result-heading").textContent = title;
    $("result-detail").textContent = body;
    if ($("result-code").textContent !== code) $("result-info").open = false;
    $("result-info").hidden = !code;
    $("result-label").textContent = label;
    $("result-code").textContent = code;
  }
  if (!demo) return display("idle", "等待采购请求", "报价和订单均须通过 C 的独立核验.");
  if (!run) {
    if (demo.error) return display("pending", "委托未确认", demo.error, demo.taskId, "任务 ID");
    return display("active", "正在登记委托", "等待 Fabric 确认三跳委托.");
  }
  if (step?.state === "approved") {
    const note = step.reconciled ? "已通过审计核对" : "模拟订单已确认";
    return display("approved", yuan(order.totalCents) + " 成交", [decision.business?.product, note].filter(Boolean).join(" / "), order.orderId, "订单 ID");
  }
  if (step?.state === "pending") {
    return display("pending", "订单待核对", "请刷新核对本轮记录, 不会自动重下.", step.quoteId, "报价 ID");
  }
  if (step?.state === "denied") {
    const reasons = {
      AMOUNT_LIMIT_EXCEEDED: yuan(decision.business?.total) + " 超出单笔授权上限 " + yuan(demo.limit) + ".",
      REVOKED: "委托已撤销, 原报价不能授权下单.", SUSPENDED: "委托已暂停.",
      TASK_RISK_ELEVATED: "当前风控仅允许询价.", TASK_RISK_BLOCKED: "任务已阻断.", QUOTE_EXPIRED: "报价已过期.",
    };
    return display("denied", decision.action === "quote.read" ? "询价被拒绝" : "下单被拒绝",
      reasons[decision.reason] || "本次请求未通过网关核验.",
      [decision.code, decision.reason, decision.failedObject].filter(Boolean).join(" / "), "拒绝详情");
  }
  if (run.status === "unknown") return display("pending", "运行状态未知", "请刷新核对, 不会自动重新下单.");
  if (run.status === "rejected") return display("pending", "运行未受理", demo.error);
  if (!running()) {
    return display("stopped", run.status === "completed" ? "模型未下单" : "未提交订单", "本轮没有产生订单回执.");
  }
  if (step?.state === "quoted") return display("active", "报价 " + yuan(quote.totalCents), quote.productId + " / 下单时再次核验.");
  display("active", "B1 正在选品", "等待模型调用采购工具.");
}

function renderPath(decision) {
  const path = task?.path || [];
  const inactive = path.some(g => g.status !== "ACTIVE");
  const status = task?.status === "CANCELLED" ? "已取消" : task?.exp * 1000 <= Date.now() ?
    "已到期" : inactive ? "路径失效" : "已登记";
  $("flow-status").textContent = task ? path.length + " 跳 / " + status : "等待委托";
  const names = path.length ? [path[0].iss, ...path.map(g => g.sub)].map(nameOf) : [];
  $("grant-path").replaceChildren(...names.flatMap((name, i) => {
    const link = path[i - 1];
    const label = link && link.status !== "ACTIVE" ? element("strong", grantLabels[link.status], "inactive-link") : " -> ";
    return [i ? label : "", element("span", name)];
  }));
  if (!path.length) $("grant-path").textContent = "创建委托后显示签发主体与持有者.";
  const event = task?.events.findLast(e => e.kind === "grant" && path.some(g => e.id === g.id));
  $("ledger-status").textContent = [
    task && "到期 " + timeFormat.format(task.exp * 1000),
    decision?.blockNumber && "决策观测区块 #" + decision.blockNumber,
    event && "登记事件 #" + event.block,
  ].filter(Boolean).join(" / ");
  $("node-fabric").dataset.state = decision?.blockNumber || event ? "active" : "idle";
}

function renderEvidence(step) {
  $("view-record").hidden = !demo;
  $("timeline-panel").hidden = !demo;
  if (!demo) return;
  $("demo-task").textContent = demo.taskId;
  $("timeline").replaceChildren(...(demo.run?.steps ?? []).map((item, i) => {
    const row = element("li");
    const text = element("div");
    const current = i === demo.run.result?.index;
    const {decision, quote, order} = (current ? step.execution : item.execution) ?? {};
    const detail = current && step.state === "pending" ? "待核对" :
      current && step.state === "approved" ? "成交 / " + yuan(order.totalCents) :
      current && step.state === "denied" ? "网关拒绝 / " + decision.code :
      quote ? quote.productId + " / " + yuan(quote.totalCents) :
      {ALLOW: "已完成", UNCONFIRMED: "待核对", TOOL_REJECTED: "工具拒绝调用"}[item.code] || item.code;
    text.append(element("strong", toolLabels[item.tool] || "工具调用"), element("small", detail));
    row.append(element("span", String(i + 1).padStart(2, "0")), text);
    return row;
  }));
  const {decision: d, order} = step?.execution ?? {};
  $("evidence-summary").textContent = d ? d.action + " / " + d.code : "尚无本轮网关裁决";
  const list = element("dl", undefined, "evidence-list");
  function field(label, value) {
    if (value) list.append(element("dt", label), element("dd", value));
  }
  field("采购目标", demo.goal);
  field("单笔授权上限", yuan(demo.limit));
  field("模型运行", demo.run?.runId);
  field("末级委托", demo.leafId);
  field("当前任务风控", riskLabels[task?.risk]);
  field("钱包原请求摘要", step?.requestHash);
  field("关联报价", step?.quoteId);
  if (d) {
    field("决策 ID", d.decisionId);
    field("已验证主体", nameOf(d.actor) || "未完成身份验证");
    field("SD-JWT 披露字段", d.verifiedDisclosures?.join(", ") || "未披露");
    field("KB-JWT / requestHash", d.requestHash);
    field("KB-JWT / chainHash", d.chainHash);
    field("裁决时风控", riskLabels[d.risk] || d.risk);
    field("网关裁决", [d.code, d.reason, d.failedObject].filter(Boolean).join(" / "));
    field("订单 ID", order?.orderId);
  }
  $("evidence-body").replaceChildren(list);
}

function render() {
  renderControls();
  renderInterventions();
  const step = demo?.run?.result;
  renderVerdict(step);
  renderPath(step?.execution?.decision);
  renderEvidence(step);
}

const timer = setInterval(async () => {
  if (stopped || polling || busy) return;
  if (!running()) {
    if (task?.exp * 1000 <= Date.now()) $("flow-status").textContent = "任务已到期";
    return;
  }
  polling = true;
  $("refresh").disabled = true;
  try {
    await readAgent();
    if (!busy && !running()) await operate(refreshTask);
  } finally {
    polling = false;
    render();
  }
}, 1000);

function stopUpdates() {
  stopped = true;
  clearInterval(timer);
}

window.addEventListener("pagehide", stopUpdates);
window.addEventListener("pageshow", event => {
  if (event.persisted) location.reload();
});
$("refresh").addEventListener("click", refresh);
demoForm.addEventListener("input", renderControls);
demoForm.addEventListener("submit", event => {
  event.preventDefault();
  runDemo();
});
$("agent-cancel").addEventListener("click", () => {
  if (!running() || !canWrite) return;
  operate(async () => {
    applyAgent(await request("/api/demo/runs/" + encodeURIComponent(demo.run.runId) + "/cancel", {}));
    await refreshTask();
  });
});
refresh();
