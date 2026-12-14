"use strict";

const $ = (id) => document.getElementById(id);
const modeLabel = { RESOURCE_PREAUTH: "资源预授权", DOMAIN_AUTHORITY: "采购方权威授权" };
const timeFormat = new Intl.DateTimeFormat("zh-CN", {
  hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
});
const numberFormat = new Intl.NumberFormat("zh-CN");
const svgNS = "http://www.w3.org/2000/svg";
const openActors = new Set();
const demoForm = $("demo-form");
const operatorToken = new URLSearchParams(location.hash.slice(1)).get("operator");
if (operatorToken) {
  history.replaceState(null, "", location.pathname + location.search);
  sessionStorage.setItem("grad-operator", operatorToken);
}
const receipts = new Map();
let demo;
let viewed = {};
let lastAppliedDecision;
let busy = false;
const activities = new Map();
let snapshot;
const taskDetails = new Map();
// The last entry always identifies the displayed page. The first page has no cursor.
let taskCursors = [""];
let toastTimer;

function element(tag, label, className) {
  const node = document.createElement(tag);
  if (label !== undefined) node.textContent = label;
  if (className) node.className = className;
  return node;
}

function svgElement(tag, attributes) {
  const node = document.createElementNS(svgNS, tag);
  for (const [name, value] of Object.entries(attributes)) node.setAttribute(name, value);
  return node;
}

function badge(label, rejected = false) {
  const node = element("span", label || "未确认", rejected ? "badge reject" : "badge");
  node.dataset.value = label || "";
  return node;
}

function notice(message, error = false) {
  const toast = $("toast");
  toast.textContent = message;
  toast.dataset.error = error;
  toast.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { toast.hidden = true; }, 4500);
}

async function request(path, body) {
  const response = await fetch(path, body === undefined ? {} : {
    method: "POST",
    headers: { "Content-Type": "application/json", Authorization: "Bearer " + (sessionStorage.getItem("grad-operator") || "") },
    body: JSON.stringify(body),
  });
  if (response.ok) {
    const reply = await response.json();
    if (!isObject(reply)) throw new Error("响应格式无效");
    return reply;
  }
  const reply = await response.json().catch(() => null);
  const refusal = reply?.decision || reply || {};
  if (refusal.reason === "CONSOLE_OPERATOR_REQUIRED") {
    throw new Error(`请通过 grad console --name ${snapshot?.instance.name || "demo"} 打开操作会话`, { cause: reply });
  }
  throw new Error([refusal.code || `HTTP ${response.status}`, refusal.reason, refusal.failedObject]
    .filter(Boolean).join(" / "), { cause: reply });
}

function hasID(value) {
  return typeof value === "string" && value.trim().length > 0;
}

async function submitChange(path, body) {
  // Both replacement controls must retry the same operation after a lost response.
  let retryKey;
  if (path.endsWith("/replace")) {
    retryKey = JSON.stringify([snapshot.instance.name, path, body.oldActor, body.target, body.maxCents]);
    const operationId = sessionStorage.getItem(retryKey) || crypto.randomUUID();
    sessionStorage.setItem(retryKey, operationId);
    body = { ...body, operationId };
  }
  const reply = await request(path, body).catch(error => {
    if (retryKey && error.cause?.code === "STATE_CONFLICT") sessionStorage.removeItem(retryKey);
    throw error;
  });
  if (reply?.code !== "ALLOW" || ((path === "/api/tasks" || retryKey) && !hasID(reply.grantId))) {
    throw new Error("操作回执不完整, 请核对最新状态");
  }
  if (retryKey) sessionStorage.removeItem(retryKey);
  return reply;
}

async function mutate(path, body, control, onSuccess) {
  if (busy) return false;
  setBusy(true);
  control.disabled = true;
  try {
    const reply = await submitChange(path, body);
    if (onSuccess) onSuccess(reply);
    else notice(reply.grantId ? `已提交 ${reply.grantId}` : "已提交");
    return true;
  } catch (error) {
    notice(error.message, true);
    return false;
  } finally {
    control.disabled = false;
    setBusy(false);
    scheduleRefresh();
  }
}

function action(label, path, body, confirmation = "") {
  const button = element("button", label, confirmation ? "button danger" : "button");
  button.type = "button";
  button.addEventListener("click", () => {
    if (!confirmation || window.confirm(confirmation)) mutate(path, body, button);
  });
  return button;
}

function renderInstance(instance) {
  $("instance").textContent = `实例 ${instance.name} / 通道 ${instance.channel}`;
  const ports = Object.entries(instance.ports).sort((left, right) =>
    "TABC".indexOf(left[0]) - "TABC".indexOf(right[0]));
  for (const [id, entries] of [["ports", ports], ["endpoints", Object.entries(instance.endpoints)]]) {
    $(id).replaceChildren(...entries.map(([name, address]) => {
      const item = element("span", `${name} `);
      item.append(element("code", address));
      return item;
    }));
  }
  $("config").textContent = instance.mcpConfig;
  $("config").title = instance.mcpConfig;
  $("copy-config").disabled = !instance.mcpConfig;
}

function actorDetails(actor) {
  const details = element("details", undefined, "actor");
  details.open = openActors.has(actor.name);
  const summary = element("summary", actor.name);
  summary.append(element("span", actor.keyVersion ? ` v${actor.keyVersion}` : " v?", "actor-key"));
  const info = element("div", undefined, "actor-info");
  info.append(element("code", actor.did));
  const state = element("span", `${actor.role} `);
  state.append(badge(actor.status));
  info.append(state);
  if (actor.role !== "root" && actor.keyVersion) {
    info.append(...identityActions(actor.name, actor.role === "issuer"));
  }
  details.append(summary, info);
  details.addEventListener("toggle", () => {
    if (details.open) openActors.add(actor.name);
    else openActors.delete(actor.name);
  });
  return details;
}

function identityActions(name, issuer = false) {
  const route = `/api/actors/${encodeURIComponent(name)}`;
  return [action("轮换密钥", route + "/rotate", {}, `轮换 ${name} 密钥并使旧凭证失效?`),
    action(issuer ? "重新认证并重签域内凭证" : "重签凭证", route + "/reissue", {})];
}

function statusAction(route, current) {
  if (current === "ACTIVE") return action("挂起", route, { status: "SUSPENDED" });
  if (current === "SUSPENDED") return action("恢复", route, { status: "ACTIVE" });
  return null;
}

function renderTrust(domains, actors) {
  const root = element("div", undefined, "root-line");
  const groups = element("div", undefined, "domain-grid");
  for (const domain of domains) {
    const members = actors.filter((actor) => actor.domain === domain.id).map(actorDetails);
    if (domain.id === "T") {
      root.append(element("strong", "T 信任根"), badge(domain.status), ...members);
      continue;
    }
    const group = element("div", undefined, "domain");
    const heading = element("div", undefined, "domain-heading");
    const label = element("strong", `${domain.id} 域 `);
    label.append(badge(domain.status));
    heading.title = [domain.did, domain.certificationId].filter(Boolean).join(" / ");
    heading.append(label);
    const route = `/api/domains/${encodeURIComponent(domain.id)}/status`;
    const change = statusAction(route, domain.status);
    if (change) heading.append(change);
    const subjects = element("div", undefined, "actors");
    subjects.append(...members);
    group.append(heading, subjects);
    groups.append(group);
  }
  $("trust-tree").replaceChildren(root, groups);
}

function grantRows(grants) {
  const children = new Map();
  const ids = new Set(grants.map((grant) => grant.id));
  for (const grant of grants) {
    const parent = ids.has(grant.parentId) ? grant.parentId : null;
    if (!children.has(parent)) children.set(parent, []);
    children.get(parent).push(grant);
  }
  const rows = [];
  const visited = new Set();
  function visit(grant, level, parentRow) {
    if (visited.has(grant.id)) return;
    visited.add(grant.id);
    const row = rows.length;
    rows.push({ grant, level, parentRow });
    for (const child of children.get(grant.id) || []) visit(child, level + 1, row);
  }
  for (const grant of children.get(null) || []) visit(grant, 0, null);
  for (const grant of grants) visit(grant, 0, null);
  return rows;
}

function taskExpired(task, now = Date.now()) {
  return task?.exp * 1000 <= now;
}

function limitUnavailable(id) {
  return snapshot?.issues.some(issue => issue.section === "maxCents" && issue.id === id);
}

function renderGrantTree() {
  const task = taskDetails.get($("tree-task").value);
  const rows = grantRows(task?.grants || []);
  const expired = taskExpired(task);
  const deadline = task?.exp ? new Date(task.exp * 1000).toLocaleString("zh-CN", { hour12: false }) : "";
  $("task-validity").textContent = deadline && (expired ? "任务已于 " + deadline + " 过期, 请新建任务" : "任务到期时间 " + deadline);
  $("replace-task").disabled = rows.length === 0 || expired || limitUnavailable(task.id);
  if (!rows.length) {
    $("grant-tree").replaceChildren(element("p", "暂无可用委托", "empty"));
    return;
  }
  const names = new Map(snapshot.actors.map(({ did, name }) => [did, name]));
  const width = 620;
  const rowHeight = 42;
  const inset = 10;
  const left = (level) => inset + Math.min(level, 8) * 20;
  const top = (row) => row * rowHeight + 4;
  const svg = svgElement("svg", {
    viewBox: `0 0 ${width} ${rows.length * rowHeight + 2}`, role: "group", "aria-label": `${task.id} 委托树`,
  });
  rows.forEach(({ level, parentRow }, row) => {
    if (parentRow === null) return;
    const startX = left(rows[parentRow].level) + 7;
    const endX = left(level);
    svg.append(svgElement("path", { d: `M ${startX} ${top(parentRow) + 35} V ${top(row) + 18} H ${endX}` }));
  });
  rows.forEach(({ grant, level }, row) => {
    const x = left(level);
    const card = svgElement("foreignObject", { x, y: top(row), width: width - x - inset, height: 36 });
    const content = element("div", undefined, "grant-row");
    const descriptor = element("div", undefined, "grant-description");
    const route = `/api/grants/${encodeURIComponent(grant.id)}/status`;
    const amount = grant.rights?.constraints?.["business.amount"]?.max;
    const from = names.get(grant.iss) || grant.iss;
    const to = names.get(grant.sub) || grant.sub;
    const name = element("strong", `${from} -> ${to}`, "grant-name");
    name.title = `${grant.id} / rev ${grant.revision}`;
    descriptor.append(name, badge(grant.status), element("span",
      amount == null ? "无金额上限" : `${numberFormat.format(amount)} 分`, "grant-amount mono"));
    const actions = element("div", undefined, "grant-actions");
    const change = statusAction(route, grant.status);
    if (change) {
      actions.append(change, action("吊销", route, { status: "REVOKED" }, `吊销 ${grant.id} 及其下游访问权限?`));
    }
    content.append(descriptor, actions);
    card.append(content);
    svg.append(card);
  });
  $("grant-tree").replaceChildren(svg);
}

function renderTasks(tasks) {
  const picker = $("tree-task");
  const chosen = picker.value;
  picker.replaceChildren(...tasks.map((task) => new Option(task.id, task.id)));
  if (tasks.some((task) => task.id === chosen)) picker.value = chosen;
  picker.disabled = !tasks.length;
  $("new-task").disabled = false;
  const rows = tasks.map((task) => {
    const row = element("li", undefined, "risk-row");
    const name = element("div");
    name.append(element("strong", task.id, "mono"), element("div", modeLabel[task.mode] || task.mode, "actor-key"));
    const selector = element("select", undefined, "risk-select");
    selector.setAttribute("aria-label", `${task.id} 风控级别`);
    if (!task.risk) {
      const unknown = new Option("未确认", "");
      unknown.disabled = true;
      selector.add(unknown);
    }
    for (const [value, label] of [["NORMAL", "正常"], ["ELEVATED", "提高"], ["BLOCKED", "阻断"]]) {
      selector.add(new Option(label, value));
    }
    selector.value = task.risk || "";
    selector.addEventListener("change", async () => {
      if (!await mutate(`/api/tasks/${encodeURIComponent(task.id)}/risk`, { risk: selector.value }, selector)) {
        selector.value = task.risk || "";
      }
    });
    row.append(name, selector);
    return row;
  });
  $("risk-list").replaceChildren(...(rows.length ? rows : [element("li", "暂无任务", "empty")]));
  renderGrantTree();
}

function recordActivity(event) {
  activities.set(event.id, event);
  if (activities.size > 64) activities.delete(Math.min(...activities.keys()));
}

function time(value, milliseconds = false) {
  const date = new Date(milliseconds ? value : value * 1000);
  const node = element("time", timeFormat.format(date));
  node.dateTime = date.toISOString();
  return node;
}

function feedRow(event) {
  const row = element("li", undefined, "feed-row");
  const line = element("div", event.action, "feed-line");
  const fields = Object.values(event.details || {}).filter((value) => value !== "");
  if (fields.length) line.append(element("small", fields.join(" / ")));
  row.append(time(event.time, true), element("span", event.source, "feed-source"), line);
  return row;
}

function renderActivity() {
  const rows = [...activities.values()].sort((a, b) => b.id - a.id).map(feedRow);
  $("activity-feed").replaceChildren(...(rows.length ? rows : [element("li", "等待实例活动", "empty")]));
}

function renderFabric(events) {
  $("event-count").textContent = `(${events.length})`;
  const rows = [...events].reverse().map((event) => feedRow({
    time: event.observedUnixNs / 1e6, source: event.kind, action: event.id,
    details: { status: event.status, block: `#${event.block}`, tx: event.txId },
  }));
  $("fabric-feed").replaceChildren(...(rows.length ? rows : [element("li", "暂无登记事件", "empty")]));
}

function tableRow(...values) {
  const row = element("tr");
  for (const value of values) {
    const cell = element("td");
    if (value instanceof Node) cell.append(value);
    else cell.textContent = value ?? "";
    row.append(cell);
  }
  return row;
}

function emptyRow(label, columns) {
  const row = tableRow(label);
  row.firstChild.colSpan = columns;
  row.firstChild.className = "empty";
  return row;
}

function timing(decision, scale) {
  const stages = [
    { value: decision.stateMillis, css: "state-time", label: "状态读取" },
    { value: decision.cryptoMillis, css: "crypto-time", label: "证据验证" },
    { value: decision.transactionMillis, css: "txn-time", label: "最终事务" },
  ];
  const format = (value) => (value || 0).toFixed(2);
  const label = stages.map((stage) => `${stage.label} ${format(stage.value)} ms`).join(" / ");
  const bar = svgElement("svg", { viewBox: "0 0 160 5", preserveAspectRatio: "none", role: "img",
    "aria-label": label, class: "timing-bar" });
  const title = svgElement("title", {});
  title.textContent = label;
  bar.append(title);
  let x = 0;
  for (const stage of stages) {
    const width = 160 * (stage.value || 0) / scale;
    bar.append(svgElement("rect", { x, y: 0, width, height: 5, class: stage.css }));
    x += width;
  }
  const cell = element("div", undefined, "metric");
  cell.append(bar, element("small", stages.map((stage) => format(stage.value)).join(" / ")));
  return cell;
}

function orderIdentifier(value) {
  const identifier = element("code", value);
  identifier.title = value;
  return identifier;
}

const historyPages = { decisions: { previous: [] }, orders: { previous: [] } };

function renderAudit() {
  const decisions = historyPages.decisions.page?.decisions ?? snapshot.decisions;
  const orders = historyPages.orders.page?.orders ?? snapshot.orders;
  const actors = snapshot.actors;
  const names = new Map(actors.map(({ did, name }) => [did, name]));
  const subject = (record) => {
    const label = element("span", record.taskId);
    const actor = element("small", names.get(record.actor) || record.actor || "身份未验证");
    actor.title = record.actor;
    label.append(actor);
    return label;
  };
  const scale = Math.max(1, ...decisions.map((row) => row.stateMillis + row.cryptoMillis + row.transactionMillis));
  const rows = [];
  for (const decision of decisions) {
    const button = element("button", "查看证据", "button");
    button.addEventListener("click", () => {
      viewed = { taskId: decision.taskId, decision };
      renderTrace();
      scheduleRefresh();
      $("demo-evidence").open = true;
      $("demo-evidence").querySelector("summary").focus();
    });
    const block = element("span", decision.blockNumber ?? "-");
    block.append(element("small", decision.cacheHit ? "缓存命中" : "缓存未命中"));
    rows.push(tableRow(time(decision.createdAt), subject(decision), decision.action,
      badge(decision.code, !decision.allow), block, timing(decision, scale), button));
  }
  $("decisions").replaceChildren(...(rows.length ? rows : [emptyRow("暂无网关决策", 7)]));
  $("orders").replaceChildren(...(orders.length ? orders.map((order) => tableRow(
    time(order.createdAt), orderIdentifier(order.orderId), subject(order),
    orderIdentifier(order.quoteId), numberFormat.format(order.totalCents),
  )) : [emptyRow("暂无成交订单", 5)]));
  for (const [section, history] of Object.entries(historyPages)) {
    $(section + "-newer").disabled = history.loading || !history.previous.length;
    $(section + "-older").disabled = history.loading || !(history.page ? history.page.before : snapshot[section + "Before"]);
  }
}

async function turnHistory(section, older) {
  const history = historyPages[section];
  if (history.loading) return;
  const before = older ? (history.page ? history.page.before : snapshot[section + "Before"]) : history.previous.at(-1);
  history.loading = true;
  renderAudit();
  try {
    const page = before ? await request(`/api/history/${section}?before=${encodeURIComponent(before)}`) : null;
    if (page) {
      page[section] ??= [];
      checkRows(section, page[section]);
    }
    if (older) history.previous.push(history.cursor);
    else history.previous.pop();
    history.page = page;
    history.cursor = before;
  } catch (error) {
    notice(error.message, true);
  } finally {
    history.loading = false;
    renderAudit();
  }
}

for (const section of Object.keys(historyPages)) {
  $(section + "-older").addEventListener("click", () => turnHistory(section, true));
  $(section + "-newer").addEventListener("click", () => turnHistory(section, false));
}

// The controls own the local task and its quote. A newer external decision can
// change the trace on screen without redirecting the operator's next order.
function renderCatalog(items) {
  const select = demoForm.elements.product;
  const chosen = select.value;
  select.replaceChildren(...items.map((item) => new Option(
    `${item.productId} / ${yuan(item.unitPriceCents)}`, item.productId)));
  if (items.some((item) => item.productId === chosen)) select.value = chosen;
  syncQuoteProduct();
}

function yuan(cents) {
  return cents == null ? "未记录" : `${numberFormat.format(cents + "e-2")} 元`;
}

// Shift the decimal point before conversion so adjacent cents stay distinct.
function yuanToCents(value) {
  const [amount, exponent = "0"] = value.split(/e/i);
  const cents = Number(`${amount}e${Number(exponent) + 2}`);
  if (!positiveInteger(cents)) throw new Error("金额上限应为 1 至 9007199254740991 分的整数");
  return cents;
}

function renderCountdown() {
  const quote = demo?.quote;
  let text = "";
  if (quote && !demo.order) {
    const remaining = Math.max(0, quote.expiresAt - Math.floor(Date.now() / 1000));
    text = remaining ? `报价剩余 ${remaining} 秒` : "报价已过期, 可重新询价";
  }
  $("demo-countdown").textContent = text;
}

// Changing the selected product invalidates the quote, even if the user switches back.
function syncQuoteProduct() {
  if (demo?.quote && demo.quote.productId !== demoForm.elements.product.value) demo.quote = null;
  renderDemoControls();
}
demoForm.elements.product.addEventListener("change", syncQuoteProduct);

function renderDemoControls() {
  const ready = !busy && !!demoForm.elements.product.value;
  for (const field of demoForm.querySelectorAll("select, input")) field.disabled = busy;
  $("demo-create").disabled = !ready;
  $("demo-run").disabled = !ready;
  $("demo-quote").disabled = !ready || !demo;
  $("demo-order").disabled = busy || !demo?.quote || !!demo.order;
  $("demo-task").textContent = demo ? `${demo.taskId} / ${demo.actor}` : "尚未创建演练任务";
  renderCountdown();
}

async function createDemo() {
  const fields = demoForm.elements;
  const id = `demo-${crypto.randomUUID().slice(0, 8)}-${Date.now().toString(36)}`;
  const path = { id, mode: fields.mode.value, target: fields.actor.value,
    maxCents: yuanToCents(fields.maxYuan.value), depth: Number(fields.depth.value) };
  viewed = { taskId: id, creating: true };
  renderTrace();
  const reply = await submitChange("/api/tasks", path);
  demo = { taskId: id, actor: path.target, leafId: reply.grantId, mode: path.mode };
  viewed = { taskId: id, leafId: reply.grantId };
  renderTrace();
  scheduleRefresh();
}

function validExecution(step, body, execution, savedQuote) {
  const isQuote = step === "quote";
  const decision = execution?.decision;
  const receipt = execution?.[step];
  const actor = snapshot?.actors.find(item => item.name === body.actor);
  if (!validDecision(decision) || !decision.allow || decision.code !== "ALLOW" ||
      decision.action !== (isQuote ? "quote.read" : "order.create") ||
      decision.taskId !== body.taskId || receipt?.taskId !== body.taskId ||
      !hasID(decision.actor) || receipt.actor !== decision.actor || actor?.did !== decision.actor ||
      execution[isQuote ? "order" : "quote"] !== undefined ||
      !positiveInteger(receipt.totalCents)) return false;

  // An order is bound to the original quote, even after the task is reassigned.
  const quote = isQuote ? receipt : savedQuote;
  const facts = decision.business;
  if (!quote || facts?.total !== receipt.totalCents || facts.amount !== (isQuote ? 0 : quote.totalCents) ||
      facts.product !== quote.productId || facts.quantity !== quote.quantity) return false;
  if (isQuote) {
    return hasID(quote.quoteId) && quote.productId === body.productId && quote.quantity === body.quantity &&
      validTime(quote.expiresAt) && quote.expiresAt > decision.createdAt;
  }
  return hasID(receipt.orderId) && receipt.quoteId === body.quoteId && validTime(receipt.createdAt) &&
    receipt.actor === quote.actor && receipt.totalCents === quote.totalCents;
}

async function executeDemo(step) {
  const isQuote = step === "quote";
  const savedQuote = demo.quote;
  if (!isQuote && savedQuote?.productId !== demoForm.elements.product.value) return;
  const body = isQuote ? { actor: demo.actor, taskId: demo.taskId,
    productId: demoForm.elements.product.value, quantity: 1 } :
    { actor: demo.quoteActor, taskId: demo.taskId, quoteId: savedQuote.quoteId };
  viewed = { taskId: demo.taskId, leafId: isQuote ? demo.leafId : demo.quoteLeafId,
    pending: isQuote ? "询价中" : "下单中" };
  renderTrace();
  try {
    const execution = await request(`/api/demo/${step}`, body);
    if (!validExecution(step, body, execution, savedQuote)) throw new Error("演练回执不完整, 请核对审计记录");
    viewed = { taskId: demo.taskId, leafId: viewed.leafId, decision: execution.decision };
    if (isQuote) {
      demo.order = null;
      demo.quote = execution.quote;
      demo.quoteActor = body.actor;
      demo.quoteLeafId = demo.leafId;
    } else {
      demo.order = execution.order;
    }
    receipts.set(execution.decision.decisionId, execution);
    if (receipts.size > 200) receipts.delete(receipts.keys().next().value);
  } catch (error) {
    const refusal = error.cause?.decision;
    viewed = { taskId: demo.taskId, leafId: viewed.leafId, error: error.message };
    if (validDecision(refusal) && !refusal.allow && refusal.taskId === body.taskId) viewed.decision = refusal;
    throw error;
  }
}

function setBusy(value) {
  busy = value;
  renderDemoControls();
  renderInterventions();
}

async function runDemo(step) {
  if (busy) return;
  if (["create", "run"].includes(step) && !demoForm.reportValidity()) return;
  setBusy(true);
  try {
    if (step === "create" || step === "run") await createDemo();
    if (step === "quote" || step === "run") await executeDemo("quote");
    if (step === "order" || step === "run") await executeDemo("order");
  } catch (error) {
    if (viewed.creating) viewed.error = error.message;
    notice(error.message, true);
  } finally {
    setBusy(false);
    renderTrace();
    scheduleRefresh();
  }
}

for (const step of ["quote", "order", "run"]) {
  $("demo-" + step).addEventListener("click", () => runDemo(step));
}
demoForm.addEventListener("submit", (event) => { event.preventDefault(); runDemo("create"); });

// Expiry emits no ledger event. Only redraw controls whose task crossed its deadline.
let lastTick = Date.now();
setInterval(() => {
  renderCountdown();
  const now = Date.now();
  const changed = task => taskExpired(task, lastTick) !== taskExpired(task, now);
  if (changed(taskDetails.get($("tree-task").value))) renderGrantTree();
  if (changed(taskDetails.get(demo?.taskId))) renderInterventions();
  lastTick = now;
}, 1000);

function pathToLeaf(task, leafId) {
  const grants = new Map(task?.grants?.map((grant) => [grant.id, grant]));
  const path = [];
  let current = grants.get(leafId);
  while (current) {
    path.unshift(current);
    grants.delete(current.id);
    current = grants.get(current.parentId);
  }
  return path;
}

function nameOf(did) {
  return snapshot?.actors.find((actor) => actor.did === did)?.name || did;
}

function renderInterventions() {
  const controls = $("interventions");
  const task = taskDetails.get(demo?.taskId);
  const groups = [];
  function group(label, ...children) {
    const toolbar = element("div", undefined, "toolbar");
    toolbar.append(element("strong", label), ...children);
    groups.push(toolbar);
  }
  if (task) {
    const path = pathToLeaf(task, demo.leafId);
    const parent = path.at(-2);
    if (parent) {
      const route = `/api/grants/${encodeURIComponent(parent.id)}/status`;
      const change = statusAction(route, parent.status);
      if (change) group("父委托", change,
        action("撤销", route, { status: "REVOKED" }, `撤销父委托 ${parent.id}?`));
      else group("父委托", badge(parent.status));
    }
    const risk = element("select");
    risk.setAttribute("aria-label", "当前演练任务风控");
    for (const value of ["NORMAL", "ELEVATED", "BLOCKED"]) risk.add(new Option(value, value));
    risk.value = task.risk;
    risk.addEventListener("change", async () => {
      if (!await mutate(`/api/tasks/${encodeURIComponent(task.id)}/risk`, { risk: risk.value }, risk)) risk.value = task.risk;
    });
    group("任务风控", risk);
    const oldActor = demo.actor;
    const replace = element("button", "改派给 " + replaceTarget(oldActor), "button");
    replace.addEventListener("click", () => replaceBuyer(task.id, oldActor,
      path.at(-1)?.rights.constraints?.["business.amount"]?.max, replace));
    replace.disabled = !path.length || taskExpired(task) || limitUnavailable(task.id);
    group("代理", replace);
  }
  const domain = snapshot?.domains.find((item) => item.id === "B");
  if (domain) {
    const toggle = statusAction("/api/domains/B/status", domain.status);
    if (toggle) group("B 域", toggle);
    group("B1", ...identityActions("B1"));
  }
  controls.replaceChildren(...groups);
  if (busy) for (const control of controls.querySelectorAll("button, select")) control.disabled = true;
}

function setLane(id, state, status, detail) {
  const lane = $("lane-" + id);
  lane.dataset.state = state;
  lane.querySelector(".lane-status").textContent = status;
  lane.querySelector(".lane-detail").textContent = detail;
}

function renderTrace() {
  if (!snapshot) return;
  const d = viewed.decision;
  const task = taskDetails.get(viewed.taskId) || snapshot.tasks.find((item) => item.id === viewed.taskId);
  const local = demo?.taskId === viewed.taskId ? demo : null;
  const path = pathToLeaf(task, d?.grantId || viewed.leafId);
  const receipt = receipts.get(d?.decisionId) || {};
  const order = receipt.order || (d?.allow && d.action === "order.create" && d.requestHash &&
    [snapshot.orders, historyPages.orders.page?.orders ?? []].flat()
      .find((item) => item.actor === d.actor && item.taskId === d.taskId && item.requestHash === d.requestHash));
  const recent = [...activities.values()].sort((a, b) => b.id - a.id);
  const mcpA = recent.find((event) => event.source === "A-MCP");
  const mcpB = recent.find((event) => event.source === "B-MCP");
  const actor = d ? nameOf(d.actor) : local?.actor;
  const block = d?.blockNumber;
  const event = snapshot.events.findLast((item) => (!viewed.taskId && !d) ||
    (item.kind === "task" && item.id === viewed.taskId) ||
    (item.kind === "grant" && (item.id === d?.grantId || task?.grants?.some((grant) => grant.id === item.id))));
  const aDetails = [viewed.taskId, modeLabel[task?.mode || local?.mode], mcpA && `最近 MCP / ${mcpA.action}`];
  if (viewed.creating) {
    setLane("a", viewed.error ? "denied" : "active", viewed.error ? "登记未确认" : "登记中", viewed.error || viewed.taskId);
  } else {
    const status = task || local ? "已登记委托" : mcpA ? "MCP 活动" : "待登记";
    setLane("a", task || local || mcpA ? "done" : "idle", status,
      aDetails.filter(Boolean).join(" / ") || "登记采购任务与委托范围");
  }
  const anchored = block || event || path.length;
  const ledgerStatus = d ? (block ? `决策观测区块 #${block}` : "决策观测区块未记录") : anchored ? "已登记" : "待锚定";
  const ledgerDetail = event ?
    [`最近登记事件区块 #${event.block}`, event.kind, event.id, event.status].filter(Boolean).join(" / ") :
    path.length ? `已读取 ${path.length} 跳委托` : "等待账本状态或登记事件";
  setLane("fabric", anchored ? "done" : "idle", ledgerStatus, ledgerDetail);

  const quoteDetail = receipt.quote && `${receipt.quote.productId} / ${yuan(receipt.quote.totalCents)}`;
  const walletDetail = [quoteDetail || d?.action || "隔离钱包持证访问", mcpB && `最近 MCP / ${mcpB.action}`];
  const walletStatus = d ? (actor ? `${actor} / 已验证` : "身份未验证") : actor || (mcpB ? "MCP 活动" : "待出示");
  setLane("b", viewed.pending ? "active" : d || mcpB ? "done" : "idle", viewed.pending || walletStatus,
    walletDetail.filter(Boolean).join(" / "));
  if (d) {
    const detail = [d.action, d.reason, d.failedObject, order && `成交 ${yuan(order.totalCents)}`];
    setLane("c", d.allow ? "done" : "denied", d.code, detail.filter(Boolean).join(" / "));
  } else {
    const failure = !viewed.creating && viewed.error;
    setLane("c", "idle", failure ? "无决策回执" : "待决策", failure || "核验凭证, 检查风控与金额");
  }
  renderEvidence(task, path, receipt.quote, order);
}

function renderEvidence(task, path, quote, order) {
  const d = viewed.decision;
  const summary = $("evidence-summary");
  summary.textContent = [viewed.taskId, d?.code || viewed.error].filter(Boolean).join(" / ") || "等待演练或外部 MCP 活动";
  const list = element("dl", undefined, "evidence-list");
  function field(label, value) {
    const detail = element("dd");
    if (value instanceof Node) detail.append(value);
    else detail.textContent = value ?? "未记录";
    list.append(element("dt", label), detail);
  }
  if (viewed.taskId) {
    const chain = element("ol", undefined, "scope-list");
    for (const grant of path) {
      const rights = grant.rights;
      chain.append(element("li", `${nameOf(grant.iss)} -> ${nameOf(grant.sub)} / 剩余 ${grant.remainingDepth} 跳 / 上限 ${yuan(rights.constraints?.["business.amount"]?.max)} / ${rights.resources.join(", ")} / ${rights.actions.join(", ")} / 受众 ${rights.audiences.join(", ")}`));
    }
    field("委托范围", path.length ? chain : "等待可关联的委托记录");
    field("当前任务风控", task?.risk);
  }
  if (d) {
    field("决策 ID", d.decisionId);
    const stage = d.requestHash ? "证据验证通过" : d.cryptoMillis > 0 ? "证据验证阶段拦截" :
      d.stateMillis > 0 ? "链上状态核验阶段拦截" : "挑战检查阶段拦截";
    field("验证阶段", stage);
    field("已验证的 SD-JWT 披露字段", d.verifiedDisclosures?.join(", ") ||
      (d.verifiedDisclosures ? "无" : d.requestHash ? "未记录" : "未完成披露验证"));
    field("KB-JWT / requestHash", d.requestHash);
    field("KB-JWT / chainHash", d.chainHash);
    field("VerifyChainState", d.stateMillis > 0 ? `区块 ${d.blockNumber ?? "未记录"} / 缓存${d.cacheHit ? "命中" : "未命中"}` : "未执行");
    field("状态 / 密码学 / 事务 (ms)", timing(d, Math.max(1, d.stateMillis + d.cryptoMillis + d.transactionMillis)));
    field("裁决时风控", d.risk);
    field("网关裁决", [d.code, d.reason, d.failedObject].filter(Boolean).join(" / "));
    if (d.business?.total != null) field("商品 / 金额", `${d.business.product} / ${yuan(d.business.total)}`);
    if (quote || order) field("报价", quote?.quoteId || order.quoteId);
    if (order) field("订单", order.orderId);
  } else if (viewed.error) field("请求失败 (无网关审计回执)", viewed.error);
  $("evidence-body").replaceChildren(list.children.length ? list : element("p", "创建委托或在审计表中选择一条决策.", "empty"));
}

function validTime(seconds) {
  return Number.isSafeInteger(seconds) && Number.isFinite(new Date(seconds * 1000).getTime());
}

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function validMap(value, check) {
  return isObject(value) && Object.values(value).every(check);
}

function validActivity(event) {
  return Number.isSafeInteger(event?.id) && hasID(event.source) && typeof event.action === "string" &&
    hasID(event.time) && Number.isFinite(Date.parse(event.time)) &&
    (event.details === undefined || validMap(event.details, (value) => typeof value === "string"));
}

// Live receipts and audit rows share the same evidence renderer.
function validDecision(d) {
  return hasID(d?.decisionId) && hasID(d.code) && typeof d.allow === "boolean" &&
    validTime(d.createdAt) && [d.stateMillis, d.cryptoMillis, d.transactionMillis].every(Number.isFinite) &&
    (d.verifiedDisclosures == null || (Array.isArray(d.verifiedDisclosures) && d.verifiedDisclosures.every(hasID))) &&
    (d.business?.total == null || Number.isSafeInteger(d.business.total));
}

function positiveInteger(value) {
  return Number.isSafeInteger(value) && value > 0;
}

function validRightsSet(values) {
  return Array.isArray(values) && values.length > 0 &&
    values.every(value => hasID(value) && !value.includes("*")) && new Set(values).size === values.length;
}

function validGrant(grant, taskId) {
  const rights = grant?.rights;
  const amount = rights?.constraints?.["business.amount"];
  return hasID(grant?.id) && grant.taskId === taskId && hasID(grant.iss) && hasID(grant.sub) &&
    grant.iss !== grant.sub && ["ACTIVE", "SUSPENDED", "REVOKED"].includes(grant.status) &&
    positiveInteger(grant.revision) && Number.isInteger(grant.remainingDepth) &&
    grant.remainingDepth >= 0 && grant.remainingDepth < 8 &&
    (rights?.constraints === undefined || isObject(rights.constraints)) &&
    (amount === undefined || positiveInteger(amount?.max)) &&
    [rights?.resources, rights?.actions, rights?.audiences].every(validRightsSet);
}

// Validate whole sections before publishing a snapshot or moving a history cursor.
const validRow = {
  catalog: (item) => hasID(item.productId) && Number.isSafeInteger(item.unitPriceCents),
  domains: (domain) => hasID(domain.id) && hasID(domain.did),
  actors: (actor) => hasID(actor.name) && hasID(actor.domain) && hasID(actor.did),
  tasks: (task) => hasID(task.id) && hasID(task.mode) && task.grants === undefined &&
    (task.maxCents === undefined || positiveInteger(task.maxCents)),
  decisions: validDecision,
  orders: (order) => hasID(order.orderId) && hasID(order.taskId) && hasID(order.quoteId) &&
    validTime(order.createdAt) && Number.isSafeInteger(order.totalCents),
  // The root is a singleton ledger key and has no record ID.
  events: (event) => hasID(event.kind) && (event.kind === "root" ? event.id === "" : hasID(event.id)) &&
    Number.isSafeInteger(event.block) &&
    Number.isFinite(event.observedUnixNs) && Number.isFinite(new Date(event.observedUnixNs / 1e6).getTime()),
  activity: validActivity,
  issues: (issue) => hasID(issue.section) && hasID(issue.code) && (issue.section !== "maxCents" || hasID(issue.id)),
};

function checkRows(section, rows) {
  if (!Array.isArray(rows) || !rows.every((row) => row && validRow[section](row))) {
    throw new Error(`状态分区无效 ${section}`);
  }
}

function keepAvailable(next, previous, problems) {
  const affected = (section, id) => problems.some((issue) => issue.section === section && (!id || issue.id === id));
  if (!previous || previous.instance.name !== next.instance.name) return next;
  for (const section of ["decisions", "orders", "tasks", "events"]) {
    if (affected(section)) {
      next[section] = previous[section];
      next[section + "Before"] = previous[section + "Before"];
    }
  }
  if (affected("tasks")) {
    // Amount warnings belong to the retained page, not the failed request.
    next.issues = problems.filter(issue => issue.section !== "maxCents")
      .concat(previous.issues.filter(issue => issue.section === "maxCents"));
  }
  for (const [section, key] of [["domain", "id"], ["actor", "name"]]) {
    const plural = `${section}s`;
    const byID = new Map(previous[plural].map((item) => [item[key], item]));
    next[plural] = next[plural].map((item) => (affected(section, item[key]) && byID.get(item[key])) || item);
  }
  const priorTasks = new Map(previous.tasks.map((task) => [task.id, task]));
  next.tasks = next.tasks.map((task) => {
    const prior = priorTasks.get(task.id);
    if (!prior) return task;
    const current = affected("task", task.id) ? { ...prior, risk: task.risk } : task;
    return { ...current, risk: affected("risk", task.id) ? prior.risk : task.risk };
  });
  return next;
}

let refreshTimer;
let refreshing = false;
let refreshQueued = false;

function scheduleRefresh() {
  if (refreshTimer !== undefined) return;
  refreshTimer = setTimeout(() => {
    refreshTimer = undefined;
    refresh();
  }, 200);
}

async function refreshTaskDetails() {
  const selected = $("task-workbench").open ? $("tree-task").value : "";
  const ids = new Set([selected, viewed.creating ? "" : viewed.taskId, demo?.taskId].filter(Boolean));
  for (const id of taskDetails.keys()) if (!ids.has(id)) taskDetails.delete(id);
  const failures = await Promise.all([...ids].map(async (id) => {
    if (limitUnavailable(id)) return "";
    try {
      const task = await request(`/api/tasks?taskId=${encodeURIComponent(id)}`);
      if (task?.id !== id || !validTime(task.exp) ||
          (task.grants !== undefined && (!Array.isArray(task.grants) || !task.grants.every((grant) => validGrant(grant, id))))) {
        throw new Error("任务详情不完整");
      }
      taskDetails.set(id, task);
      return "";
    } catch (error) {
      return `${id} ${error.message}`;
    }
  }));
  renderGrantTree();
  renderTrace();
  renderInterventions();
  return failures.filter(Boolean);
}

function validNextCursor(value, before) {
  if (value === undefined) return true;
  if (typeof value !== "string" || !/^[1-9][0-9]{0,18}$/.test(value)) return false;
  // SQLite row IDs can exceed the exact range of a JavaScript Number.
  const next = BigInt(value);
  return next <= 9223372036854775807n && (!before || next < BigInt(before));
}

async function refresh(cursors = taskCursors) {
  if (refreshing) {
    refreshQueued = true;
    return;
  }
  refreshing = true;
  $("tasks-newer").disabled = true;
  $("tasks-older").disabled = true;
  const warning = $("state-warning");
  try {
    const before = cursors.at(-1);
    const next = await request(`/api/state?before=${encodeURIComponent(before)}`);
    if (!hasID(next?.instance?.name) || !validMap(next.instance.ports, Number.isSafeInteger) ||
        !validMap(next.instance.endpoints, hasID)) {
      throw new Error("实例信息不完整");
    }
    if (!validNextCursor(next.tasksBefore, before)) throw new Error("任务分页游标无效");
    for (const section of Object.keys(validRow)) {
      if (next[section] === null && section !== "tasks") next[section] = [];
      checkRows(section, next[section]);
    }
    snapshot = keepAvailable(next, snapshot, next.issues);
    // A degraded response can update other sections while retaining the old task page.
    if (!next.issues.some(issue => issue.section === "tasks")) taskCursors = cursors;
    const latest = snapshot.decisions[0];
    // A refresh during a local operation must leave the newest decision pending.
    if (!busy && latest && latest.decisionId !== lastAppliedDecision) {
      lastAppliedDecision = latest.decisionId;
      viewed = { taskId: latest.taskId, decision: latest };
    }
    renderInstance(snapshot.instance);
    renderTrust(snapshot.domains, snapshot.actors);
    renderTasks(snapshot.tasks);
    for (const event of snapshot.activity) recordActivity(event);
    renderActivity();
    renderFabric(snapshot.events);
    renderAudit();
    renderCatalog(snapshot.catalog);
    renderTrace();
    renderInterventions();
    renderDemoControls();
    const issues = next.issues.map(issue => issue.section === "maxCents" ?
      `${issue.id} 金额上限不可用` : `${issue.id || issue.section} ${issue.code}`);
    issues.push(...await refreshTaskDetails());
    warning.textContent = issues.length ? `部分状态暂不可用, 已保留可用信息. ${issues.join(", ")}` : "";
    warning.hidden = !issues.length;
  } catch (error) {
    warning.textContent = `状态读取失败. ${error.message}`;
    warning.hidden = false;
  } finally {
    refreshing = false;
    $("tasks-newer").disabled = taskCursors.length === 1;
    $("tasks-older").disabled = !snapshot?.tasksBefore;
    if (refreshQueued) {
      refreshQueued = false;
      scheduleRefresh();
    }
  }
}

$("tree-task").addEventListener("change", () => {
  renderGrantTree();
  scheduleRefresh();
});
$("task-workbench").addEventListener("toggle", scheduleRefresh);
$("tasks-older").addEventListener("click", () => {
  if (refreshing || !snapshot?.tasksBefore) return;
  refresh([...taskCursors, snapshot.tasksBefore]);
});
$("tasks-newer").addEventListener("click", () => {
  if (refreshing || taskCursors.length === 1) return;
  refresh(taskCursors.slice(0, -1));
});
$("copy-config").addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText(snapshot.instance.mcpConfig);
    notice("已复制 MCP 配置路径");
  } catch {
    notice("复制失败, 可选中路径手动复制", true);
  }
});

function handleForm(id, apply) {
  const form = $(id);
  form.addEventListener("submit", async (event) => {
    if (event.submitter.value !== "save") return;
    event.preventDefault();
    const body = Object.fromEntries(new FormData(form));
    body.maxCents = Number(body.maxCents);
    if (body.depth !== undefined) body.depth = Number(body.depth);
    if (await apply(body, event.submitter)) form.closest("dialog").close();
  });
}

$("new-task").addEventListener("click", () => {
  $("create-form").reset();
  $("create-dialog").showModal();
});
handleForm("create-form", (body, button) => {
  if (new TextEncoder().encode(body.id).length > 236) {
    notice("任务 ID 最多 236 字节", true);
    return false;
  }
  return mutate("/api/tasks", body, button);
});

const replaceForm = $("replace-form");
function replaceTarget(actor) {
  return actor === "B1" ? "B2" : "B1";
}

// Only future quotes move to the new buyer. A saved quote stays bound to its signer.
function replaceBuyer(taskId, oldActor, maxCents, control) {
  if (limitUnavailable(taskId)) {
    notice("任务金额上限不可用", true);
    return false;
  }
  // A dialog opened while valid may still be on screen when the task expires.
  if (taskExpired(taskDetails.get(taskId))) {
    notice("任务已过期, 请新建任务", true);
    return false;
  }
  const target = replaceTarget(oldActor);
  return mutate("/api/tasks/" + encodeURIComponent(taskId) + "/replace", { oldActor, target, maxCents }, control, ({ grantId }) => {
    if (demo?.taskId === taskId && demo.actor === oldActor) {
      demo.actor = target;
      demo.leafId = grantId;
    }
    notice("已改派给 " + target + ", 已持有的报价仍由原代理提交");
  });
}

function showReplaceTarget() {
  $("replace-target").textContent = replaceTarget(replaceForm.elements.oldActor.value);
}
replaceForm.elements.oldActor.addEventListener("change", showReplaceTarget);
$("replace-task").addEventListener("click", () => {
  const task = snapshot.tasks.find(({ id }) => id === $("tree-task").value);
  if (!task || limitUnavailable(task.id)) return;
  replaceForm.reset();
  replaceForm.elements.maxCents.value = task.maxCents ?? "";
  $("replace-task-id").textContent = task.id;
  if (task.id === demo?.taskId) replaceForm.elements.oldActor.value = demo.actor;
  showReplaceTarget();
  $("replace-dialog").showModal();
});
handleForm("replace-form", (body, button) =>
  replaceBuyer($("replace-task-id").textContent, body.oldActor, body.maxCents, button));

const stream = new EventSource("/api/stream");
const connection = $("connection");
stream.addEventListener("open", () => {
  activities.clear();
  connection.textContent = "活动流已连接";
  connection.dataset.connected = "true";
  scheduleRefresh();
});
stream.addEventListener("activity", (event) => {
  try {
    const activity = JSON.parse(event.data);
    if (!validActivity(activity)) throw new Error("活动记录不完整");
    recordActivity(activity);
    renderActivity();
  } catch (error) {
    notice(error.message, true);
  }
  scheduleRefresh();
});
stream.addEventListener("error", () => {
  connection.textContent = "活动流重连中";
  connection.dataset.connected = "false";
});
refresh();
