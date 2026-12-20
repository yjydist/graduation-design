"use strict";

const $ = (id) => document.getElementById(id);
const modeLabel = { RESOURCE_PREAUTH: "资源方预授权", DOMAIN_AUTHORITY: "采购方权威授权" };
const timeFormat = new Intl.DateTimeFormat("zh-CN", {
  hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
});
const dateFormat = new Intl.DateTimeFormat("zh-CN", { year: "numeric", month: "2-digit", day: "2-digit" });
const numberFormat = new Intl.NumberFormat("zh-CN");
const svgNS = "http://www.w3.org/2000/svg";
const openActors = new Set();
const demoForm = $("demo-form");
const fragmentToken = new URLSearchParams(location.hash.slice(1)).get("operator");
if (fragmentToken) {
  history.replaceState(null, "", location.pathname + location.search);
  sessionStorage.setItem("grad-operator", fragmentToken);
}
// Keep this page's authority fixed, even if the same port hosts another demo
// before the next response can identify its allocation.
const operatorToken = sessionStorage.getItem("grad-operator");
const receipts = new Map();
let demo;
let viewed = {};
let auditSelection;
let page = "demo";
const canWrite = !!operatorToken;
const presets = {
  normal: { product: "P1", goal: "采购 1 台标准显示器, 用有效报价提交订单.", steps: ["create", "quote", "order"] },
  over: { product: "P2", goal: "采购 1 台专业显示器, 观察超出单笔上限时的裁决.", steps: ["create", "quote", "order"] },
  revoke: { product: "P1", goal: "询价 1 台标准显示器后撤销父委托, 再用原报价尝试下单.",
    steps: ["create", "quote", "revoke", "observe", "order"] },
};
const scenarios = ["model", ...Object.keys(presets)];
let scenario = "model";
let modelInput;
let agent;
let agentError = "";
let agentSequence = 0;
let agentReading = false;
let agentQueued = false;
let allocation;
// Reconnecting or confirming a write invalidates earlier state reads.
let stateGeneration = 0;
let stopped = false;
let busy = false;
const activities = new Map();
let snapshot;
const taskDetails = new Map();
// The last entry always identifies the displayed page. The first page has no cursor.
let taskCursors = [""];
let toastTimer;

function showPage(name) {
  page = name;
  for (const view of ["demo", "trust", "audit"]) {
    $(view).hidden = view !== page;
    $("nav-" + view).setAttribute("aria-current", view === page ? "page" : "false");
  }
  if (name === "trust" && snapshot?.tasks.some(task => task.id === demo?.taskId)) {
    $("tree-task").value = demo.taskId;
    renderGrantTree();
  }
  renderCountdown();
  scheduleRefresh();
}

const menu = $("menu-toggle");
function closeMenu() {
  if (menu.ariaExpanded === "true") {
    menu.ariaExpanded = "false";
    menu.focus();
  }
}
menu.addEventListener("click", () => {
  menu.ariaExpanded = String(menu.ariaExpanded !== "true");
});
$("masthead").addEventListener("keydown", event => {
  if (event.key === "Escape") closeMenu();
});
for (const view of ["demo", "trust", "audit"]) {
  $("nav-" + view).addEventListener("click", () => {
    showPage(view);
    closeMenu();
  });
}
$("settings").addEventListener("click", () => $("settings-dialog").showModal());

function element(tag, label, className) {
  const node = document.createElement(tag);
  if (label !== undefined) node.textContent = label;
  if (className) node.className = className;
  return node;
}

// Leave controls in place across identical refreshes. After a replacement, recover
// focus by object and action, or keep it at the changed section if that row vanished.
function updateRegion(root, data, ...children) {
  const key = JSON.stringify(data);
  if (root.renderKey === key) return;
  const active = document.activeElement;
  const focus = active?.dataset.focus;
  const restore = focus && root.contains(active);
  root.replaceChildren(...children);
  root.renderKey = key;
  if (restore) {
    const target = [...root.querySelectorAll("[data-focus]")].find(node => node.dataset.focus === focus && !node.disabled);
    if (!target) root.tabIndex = -1;
    (target || root).focus({preventScroll: true});
  }
}

function svgElement(tag, attributes) {
  const node = document.createElementNS(svgNS, tag);
  for (const [name, value] of Object.entries(attributes)) node.setAttribute(name, value);
  return node;
}

function badge(label, rejected = false) {
  const status = {ACTIVE: "已启用", SUSPENDED: "已挂起", REVOKED: "已撤销"};
  const node = element("span", status[label] || label || "未确认", rejected ? "badge reject" : "badge");
  node.dataset.value = label || "";
  if (status[label]) node.title = label;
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
    if (sessionStorage.getItem("grad-operator") === operatorToken) sessionStorage.removeItem("grad-operator");
    document.body.hidden = true;
    location.reload();
  }
  if (stopped) throw new Error("当前会话已结束");
  if (id) allocation = id;
  if (response.ok) {
    const reply = await response.json();
    if (stopped) throw new Error("当前会话已结束");
    if (!isObject(reply)) throw new Error("响应格式无效");
    return reply;
  }
  const reply = await response.json().catch(() => null);
  if (reply?.decision?.allow === true) {
    throw new Error("回执无法确认, 请核对审计记录", { cause: reply });
  }
  const refusal = reply?.decision || reply || {};
  if (refusal.reason === "CONSOLE_OPERATOR_REQUIRED") {
    throw new Error(`请通过 grad console --name ${snapshot?.instance.name || "demo"} 打开操作会话`, { cause: reply });
  }
  const hints = { RUN_BUSY: "本实例已有采购运行", RUN_CONFLICT: "运行标识已变更, 请重查",
    BUYER_UNAVAILABLE: "请检查买家钱包与有效委托", AGENT_UNAVAILABLE: "B 域模型采购不可用" };
  if (hints[refusal.reason] || hints[refusal.code]) {
    throw new Error((hints[refusal.reason] || hints[refusal.code]) + " / " + refusal.code, {cause: reply});
  }
  throw new Error([refusal.code || `HTTP ${response.status}`, refusal.reason, refusal.failedObject]
    .filter(Boolean).join(" / "), { cause: reply });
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

function cannotSubmit() {
  if (busy) notice("正在处理上一项操作, 本次操作未提交.", true);
  return busy || !canWrite || stopped;
}

async function mutate(path, body, control) {
  if (cannotSubmit()) return false;
  setBusy(true);
  control.disabled = true;
  try {
    const reply = await submitChange(path, body);
    const target = reply.grantId || decodeURIComponent(path.split("/")[3]);
    notice(`已提交 ${target} / ${body.status || body.risk || control.textContent}`);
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
  button.dataset.focus = path + "/" + (body.status === "REVOKED" ? "revoke" : "change");
  button.disabled = !canWrite || busy;
  button.addEventListener("click", () => {
    if (cannotSubmit()) return;
    if (!confirmation || window.confirm(confirmation)) mutate(path, body, button);
  });
  return button;
}

function renderInstance(instance) {
  $("instance").textContent = `实例 ${instance.name} / 通道 ${instance.channel}`;
  $("read-only").hidden = canWrite;
  if (!canWrite) $("read-only").textContent = `只读会话. 用 grad console --name ${instance.name} 获取操作入口.`;
  const ports = Object.entries(instance.ports).sort((left, right) =>
    "TABC".indexOf(left[0]) - "TABC".indexOf(right[0]));
  $("ports").replaceChildren(...ports.map(([name, address]) => {
    const item = element("span", name + " ");
    item.append(element("code", address));
    return item;
  }));
}

function actorDetails(actor) {
  const details = element("details", undefined, "actor");
  details.open = openActors.has(actor.name);
  const summary = element("summary", actor.name);
  summary.dataset.focus = actor.name;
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
    if (!details.isConnected) return;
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
  updateRegion($("trust-tree"), [domains, actors], root, groups);
}

function grantList(grants, renderRow) {
  const children = new Map();
  const ids = new Set(grants.map((grant) => grant.id));
  for (const grant of grants) {
    const parent = ids.has(grant.parentId) ? grant.parentId : null;
    if (!children.has(parent)) children.set(parent, []);
    children.get(parent).push(grant);
  }
  const tree = element("ul");
  const visited = new Set();
  function visit(grant, list) {
    if (visited.has(grant.id)) return;
    visited.add(grant.id);
    const item = element("li");
    item.append(renderRow(grant));
    const branch = element("ul");
    for (const child of children.get(grant.id) || []) visit(child, branch);
    if (branch.firstChild) item.append(branch);
    list.append(item);
  }
  for (const grant of children.get(null) || []) visit(grant, tree);
  for (const grant of grants) visit(grant, tree);
  return tree;
}

function taskExpired(task, now = Date.now()) {
  return task?.exp * 1000 <= now;
}

// Cancellation is terminal. A retained grant tree can predate the current task page.
function taskCancelled(id, summary = snapshot?.tasks.find(task => task.id === id)) {
  return summary?.status === "CANCELLED" || taskDetails.get(id)?.status === "CANCELLED" ||
    (id === demo?.taskId && !!demo?.cancelled);
}

function limitUnavailable(id) {
  return snapshot?.issues.some(issue => issue.section === "maxCents" && issue.id === id);
}

function renderGrantTree() {
  const id = $("tree-task").value;
  $("task-selection").textContent = id ? "当前查看 / " + id : "";
  for (const row of $("risk-list").children) {
    row.setAttribute("aria-current", String(row.dataset.taskId === id));
  }
  const task = taskDetails.get(id);
  const expired = taskExpired(task);
  const deadline = task?.exp ? new Date(task.exp * 1000).toLocaleString("zh-CN", { hour12: false }) : "";
  const validity = deadline && (expired ? "任务已于 " + deadline + " 过期, 请新建任务" : "任务到期时间 " + deadline);
  $("task-validity").textContent = [taskCancelled(id) && "任务已取消", validity].filter(Boolean).join(" / ");
  if (!task?.grants?.length) {
    updateRegion($("grant-tree"), null, element("p", "暂无可用委托", "empty"));
    return;
  }
  const names = new Map(snapshot.actors.map(({ did, name }) => [did, name]));
  const tree = grantList(task.grants, grant => {
    const content = element("div", undefined, "grant-row");
    const route = `/api/grants/${encodeURIComponent(grant.id)}/status`;
    const amount = grant.rights?.constraints?.["business.amount"]?.max;
    const from = names.get(grant.iss) || grant.iss;
    const to = names.get(grant.sub) || grant.sub;
    const name = element("strong", `${from} -> ${to}`, "grant-name");
    name.title = `${grant.id} / rev ${grant.revision}`;
    const cap = element("span", amount == null ? "无金额上限" : "上限 " + yuan(amount), "grant-amount");
    if (amount != null) cap.title = numberFormat.format(amount) + " 分";
    content.append(name, badge(grant.status), cap);
    const change = statusAction(route, grant.status);
    if (change) {
      const actions = element("div", undefined, "grant-actions");
      actions.append(change, action("吊销", route, { status: "REVOKED" }, `吊销 ${grant.id} 及其下游访问权限?`));
      content.append(actions);
    }
    return content;
  });
  tree.setAttribute("aria-label", `${task.id} 委托树`);
  updateRegion($("grant-tree"), [id, task.grants, [...names]], tree);
}

function riskSelector(task) {
  const selector = element("select", undefined, "risk-select");
  const path = `/api/tasks/${encodeURIComponent(task.id)}/risk`;
  selector.dataset.focus = path;
  selector.disabled = !canWrite || busy;
  selector.setAttribute("aria-label", `${task.id} 风控级别`);
  const value = task.riskStale ? "" : task.risk || "";
  if (!value) {
    const unknown = new Option(task.risk ? `${task.risk} (上次观测)` : "未确认", "");
    unknown.disabled = true;
    selector.add(unknown);
  }
  for (const [code, label] of [["NORMAL", "正常"], ["ELEVATED", "提高"], ["BLOCKED", "阻断"]]) {
    selector.add(new Option(label, code));
  }
  selector.value = value;
  selector.addEventListener("change", async () => {
    const risk = selector.value;
    if (!await mutate(path, {risk}, selector)) {
      selector.value = value;
      return;
    }
    ++stateGeneration;
    for (const row of [taskDetails.get(task.id), snapshot.tasks.find(item => item.id === task.id)]) {
      if (row) Object.assign(row, {risk, riskStale: false});
    }
    renderTaskViews();
  });
  return selector;
}

function renderTasks(tasks) {
  const picker = $("tree-task");
  const chosen = picker.value;
  function status(task) {
    if (taskCancelled(task.id, task)) return "任务已取消";
    return task.status === "ACTIVE" ? "任务已登记" : "任务状态未确认";
  }
  const options = tasks.map(task => [
    (task.id === demo?.taskId ? "本轮演示 / " : "") + status(task) + " / " + task.id, task.id,
  ]);
  updateRegion(picker, options, ...options.map(([label, value]) => new Option(label, value)));
  if (tasks.some((task) => task.id === chosen)) picker.value = chosen;
  picker.disabled = !tasks.length;
  $("risk-hint").textContent = canWrite && tasks.length ? "更改级别后立即提交" : "";
  const rows = tasks.map((task) => {
    const row = element("li", undefined, "risk-row");
    row.dataset.taskId = task.id;
    const name = element("div");
    const title = element("strong", modeLabel[task.mode] || task.mode);
    title.append(element("span", "当前查看", "selected-task"));
    const info = [task.id === demo?.taskId && "本轮演示", status(task), task.maxCents && yuan(task.maxCents)];
    name.append(title, element("div", info.filter(Boolean).join(" / ")), element("code", task.id, "actor-key"));
    row.append(name, riskSelector(task));
    return row;
  });
  updateRegion($("risk-list"), [tasks, options], ...(rows.length ? rows : [element("li", "暂无任务", "empty")]));
  renderGrantTree();
}

function recordActivity(event) {
  activities.set(event.id, event);
  if (activities.size > 64) activities.delete(Math.min(...activities.keys()));
}

function time(value, milliseconds = false) {
  const date = new Date(milliseconds ? value : value * 1000);
  const stamp = timeFormat.format(date);
  const node = element("time", milliseconds ? stamp : dateFormat.format(date) + "\n" + stamp);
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

// The same column names label each entry when the table stacks on small screens.
const decisionColumns = $("decision-table").querySelectorAll("th");
const orderColumns = $("order-table").querySelectorAll("th");

function tableRow(columns, ...values) {
  const row = element("tr");
  for (const [index, value] of values.entries()) {
    const cell = element("td");
    if (columns[index]) cell.dataset.label = columns[index].textContent;
    if (value instanceof Node) cell.append(value);
    else cell.textContent = value ?? "";
    row.append(cell);
  }
  return row;
}

function emptyRow(label, columns) {
  const row = tableRow([], label);
  row.firstChild.colSpan = columns.length;
  row.firstChild.className = "empty";
  return row;
}

function timing(decision, scale) {
  const stages = [
    { value: decision.stateMillis, css: "state-time", label: "状态读取" },
    { value: decision.cryptoMillis, css: "crypto-time", label: "证据验证" },
    { value: decision.transactionMillis, css: "txn-time", label: "事务至审计写入前" },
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

// Older records have no explicit stage marker. Positive evidence can still
// prove a read, but a zero duration alone says nothing about execution.
function stateRead(d) {
  return d.stateRead ?? (d.requestHash || d.cacheHit || d.blockNumber || d.stateMillis > 0 || d.cryptoMillis > 0 ? true : undefined);
}

function cacheStatus(d) {
  const read = stateRead(d);
  if (read === false) return "未执行";
  if (!read || typeof d.cacheHit !== "boolean") return "未记录";
  return d.cacheHit ? "缓存命中" : "缓存未命中";
}

function renderAudit() {
  const decisions = historyPages.decisions.page?.decisions ?? snapshot.decisions;
  const orders = historyPages.orders.page?.orders ?? snapshot.orders;
  const actors = snapshot.actors;
  const names = new Map(actors.map(({ did, name }) => [did, name]));
  const subject = (record) => {
    const actor = names.get(record.actor) || record.actor || "身份未验证";
    const label = element("span", record.taskId === demo?.taskId ? "本轮演示 / " + actor : actor);
    label.title = record.actor || "";
    label.append(element("small", record.taskId));
    return label;
  };
  const scale = Math.max(1, ...decisions.map((row) => row.stateMillis + row.cryptoMillis + row.transactionMillis));
  const rows = [];
  for (const decision of decisions) {
    const button = element("button", "查看证据", "button");
    button.dataset.focus = decision.decisionId;
    button.addEventListener("click", () => {
      auditSelection = { taskId: decision.taskId, decision };
      renderEvidence(auditSelection, true);
      $("audit-evidence").hidden = false;
      $("audit-evidence").open = true;
      $("audit-evidence").querySelector("summary").focus();
      scheduleRefresh();
    });
    const block = element("span", decision.blockNumber ?? "-");
    block.append(element("small", cacheStatus(decision)));
    const action = {"order.create": "下单", "quote.read": "询价"}[decision.action];
    const operation = element("span", action || decision.action);
    if (action) operation.append(element("small", decision.action));
    const verdict = element("div");
    const result = badge(decision.code, !decision.allow);
    result.textContent = decision.allow ? "放行" : "拒绝";
    verdict.append(result, element("small", decision.code));
    rows.push(tableRow(decisionColumns, time(decision.createdAt), subject(decision), operation,
      verdict, block, timing(decision, scale), button));
  }
  updateRegion($("decisions"), [decisions, [...names], demo?.taskId], ...(rows.length ? rows : [emptyRow("暂无网关决策", decisionColumns)]));
  const purchases = orders.map(order => {
    const amount = element("strong", yuan(order.totalCents));
    amount.title = numberFormat.format(order.totalCents) + " 分";
    return tableRow(orderColumns, time(order.createdAt), orderIdentifier(order.orderId), subject(order),
      orderIdentifier(order.quoteId), amount);
  });
  updateRegion($("orders"), [orders, [...names], demo?.taskId], ...(purchases.length ? purchases : [emptyRow("暂无成交订单", orderColumns)]));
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
    if (demo?.orderStep) renderTrace();
    if (auditSelection) renderEvidence(auditSelection, true);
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

function renderCatalog(items) {
  $("catalog-items").replaceChildren(...items.map(item => {
    const row = element("li");
    const icon = svgElement("svg", {viewBox: "0 0 48 40", "aria-hidden": true, fill: "none",
      stroke: "currentColor", "stroke-width": 1.6, "stroke-linejoin": "round", "stroke-linecap": "round"});
    icon.append(svgElement("rect", {x: 3, y: 3, width: 42, height: 28, rx: 2, fill: "var(--surface)"}),
      svgElement("path", {d: "M3 25l11-11 9 7 9-10 13 12v3H3Z", fill: "var(--line)"}),
      svgElement("circle", {cx: 21, cy: 11, r: 2.5, fill: "#d4c9b8"}),
      svgElement("path", {d: "M21 31l-1 6h8l-1-6M15 37h18M3 26h42"}));
    const name = element("div");
    name.append(element("strong", item.name), element("small", item.productId + " / " + item.resolution));
    row.price = item.unitPriceCents;
    row.comparison = element("small");
    row.append(icon, name, element("span", yuan(row.price)), row.comparison);
    return row;
  }));
  renderDemoControls();
}

// Compare one catalog item with the form, independent of any past gateway decision.
function comparePrices(limit) {
  $("catalog-basis").textContent = limit ? "单价对比上限 " + yuan(limit) : "";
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

function purchaseGoal() {
  const goal = demoForm.elements.goal.value.trim();
  if (!goal) throw new Error("请填写采购目标");
  if (Array.from(goal).length > 300) throw new Error("采购目标最多 300 个字符, 请缩短后重试.");
  return goal;
}

function quoteExpired(quote) {
  return quote && quote.expiresAt * 1000 <= Date.now();
}

function renderCountdown() {
  const quote = demo?.quote;
  let text = "";
  if (quote && !demo.order && quote !== demo.attemptedQuote && (!demo.run || demo.run.status === "running")) {
    const left = quote.expiresAt - Math.floor(Date.now() / 1000);
    text = left > 0 ? "报价 " + yuan(quote.totalCents) + ", 剩余 " + left + " 秒" :
      demo.next ? "报价已过期. 重置步骤后可从头逐步演练." : "报价已过期. 请重新演练或发起新采购.";
  }
  $("demo-countdown").textContent = text;
}

function selectedProduct() {
  const target = presets[scenario]?.product;
  return target && snapshot?.catalog.some(item => item.productId === target) ? target : "";
}

function stopPreset() {
  if (demo?.next) {
    demo.next = undefined;
    demo.quote = undefined;
  }
}

function chooseScenario(name) {
  if (busy || running() || name === scenario) return;
  const fields = demoForm.elements;
  if (scenario === "model") modelInput = {goal: fields.goal.value, limit: fields.maxYuan.value};
  stopPreset();
  scenario = name;
  fields.goal.value = presets[name]?.goal ?? modelInput.goal;
  fields.maxYuan.value = presets[name] ? "1000" : modelInput.limit;
  renderDemoControls();
}

for (const name of scenarios) {
  $("scenario-" + name).addEventListener("click", () => chooseScenario(name));
}
$("try-preset").addEventListener("click", () => {
  chooseScenario("normal");
  $("scenario-normal").focus();
});
$("reset-steps").addEventListener("click", () => {
  stopPreset();
  renderDemoControls();
  $("demo-step").focus();
});
demoForm.addEventListener("input", () => {
  stopPreset();
  renderDemoControls();
});

// B reports instance occupancy. A restored run is for observation only.
function running() {
  return agent?.run?.status === "running";
}

function sameRun(run, selected) {
  return run && selected && run.runId === selected.runId &&
    run.taskId === selected.taskId && run.actor === selected.actor;
}

function cancelTarget() {
  const selected = demo?.run;
  if (running() && selected?.requestedHere && selected.status === "running" && selected.taskId === demo.taskId &&
      sameRun(agent.run, selected)) return selected;
}

// Only a delegation registered on this page has the original mode and limit.
function currentModelAssignment() {
  const fields = demoForm.elements;
  return scenario === "model" && demo?.scenario === "model" && !viewed.registrationFailed &&
    demo.mode === fields.mode.value && demo.limit === yuanToCents(fields.maxYuan.value);
}

function assignmentEnded() {
  if (taskCancelled(demo?.taskId)) return "任务已取消";
  if (taskExpired(taskDetails.get(demo?.taskId))) return "任务已过期";
  return "";
}

function canStartAgent() {
  if (!canWrite || !snapshot || !agent?.available || agentError || running() ||
      !currentModelAssignment() || assignmentEnded() || demo.order || demo.uncertain) return false;
  const run = demo.run;
  if (!run) return true; // Registered, but no start request was sent.
  if (!run.status || run.status === "running") return false;
  if (run.status !== "unknown") return true;
  // B stops after one order attempt. Only a verified refusal rules out a purchase if the final steps were lost.
  return demo.steps.some(step => step.run === run && step.decision?.action === "order.create" && step.decision.allow === false);
}

function renderAssignment(preset, locked) {
  const fields = demoForm.elements;
  const limit = yuanToCents(fields.maxYuan.value);
  comparePrices(limit);
  for (const name of scenarios) {
    const button = $("scenario-" + name);
    button.disabled = locked;
    button.setAttribute("aria-pressed", String(name === scenario));
  }
  for (const field of demoForm.querySelectorAll("select, input, textarea")) field.disabled = locked || !canWrite;
  fields.goal.readOnly = fields.maxYuan.readOnly = !!preset;
  $("model-fields").hidden = !!preset;
  $("preset-fields").hidden = !preset;
  if (preset) {
    const item = snapshot?.catalog.find(item => item.productId === preset.product);
    $("preset-goal").textContent = fields.goal.value;
    $("preset-product").textContent = item ? item.productId + " / " + yuan(item.unitPriceCents) : preset.product;
    $("preset-limit").textContent = yuan(limit);
  }
}

function renderDemoControls() {
  const preset = presets[scenario];
  const locked = busy || running();
  const ready = canWrite && !locked && !!snapshot;
  const continuation = demo?.scenario === scenario && demo.next;
  const expired = continuation && quoteExpired(demo.quote);
  const next = continuation && !expired;
  const unavailable = !preset && (agentError || agent?.available === false);
  const offerPreset = ready && unavailable && !demo && snapshot.catalog.some(item => item.productId === presets.normal.product);
  renderAssignment(preset, locked);
  let mode = preset ? "预设演练" : "自主选品";
  if (unavailable) mode = "模型不可用";
  if (next) mode = "下一步 " + (preset.steps.indexOf(continuation) + 1) + " / " + preset.steps.length;
  $("execution-mode").textContent = mode;
  $("try-preset").hidden = !offerPreset;
  const run = $("demo-run");
  const step = $("demo-step");
  run.className = continuation || offerPreset ? "button" : "button primary run";
  run.textContent = preset ? (demo?.scenario === scenario ? "一键重新演练" : "一键演练") : "授权并采购";
  run.disabled = !ready || (preset ? !selectedProduct() : !agent?.available || !!agentError);
  step.className = next ? "button primary run" : "button";
  step.hidden = !preset || !!expired;
  step.textContent = continuation ? nextLabel() : "逐步执行";
  step.disabled = !preset || run.disabled || !!expired;
  $("reset-steps").hidden = !expired;
  $("reset-steps").disabled = run.disabled;
  const start = $("agent-start");
  start.textContent = demo?.run ? "用当前委托重试" : "用当前委托启动";
  start.hidden = !currentModelAssignment() || running() || !!demo.order;
  start.disabled = !ready || !canStartAgent();
  const target = cancelTarget();
  $("agent-cancel").hidden = !target;
  $("agent-cancel").disabled = !target || !canWrite || busy;
  let hint = preset ? "预设不调用模型. 逐步执行可在询价 " + preset.product + " 后暂停." : agentHint();
  if (preset && snapshot && !selectedProduct()) hint = "目录缺少 " + preset.product + ", 暂时无法演练.";
  else if (busy && continuation) hint = "正在执行 " + nextLabel();
  else if (next) hint = "切换场景或授权会中止本轮. 重新演练将新建任务.";
  if (running() && !target) hint = "本实例有其他采购运行中, 请等待该轮结束.";
  if (scenario === "model" && demo?.scenario === "model" && !demo.run) {
    hint = "委托已登记, 采购尚未启动. " + hint;
  }
  if (currentModelAssignment() && assignmentEnded()) hint = assignmentEnded() + ", 请新建任务.";
  if (viewed.registrationFailed && demo) hint = "新委托未确认. 时间线仅保留上一任务 " + demo.taskId + ", 可选择原步骤查看.";
  $("demo-hint").textContent = hint;
  renderResultContext();
  renderCountdown();
}

// Capture the assignment at submission. Missing fields on a restored run stay unknown.
function assignment({actor, leafId, limit}) {
  return {actor, leafId, limit};
}

function quoteStep(quoteId, run) {
  if (!hasID(quoteId)) return;
  return demo.steps.findLast(step => (!run || step.run === run) &&
    step.execution?.quote?.quoteId === quoteId);
}

// Live and reconciled receipts belong to the original step even after the audit page changes.
function attachExecution(step, execution) {
  step.execution = execution;
  step.decision = execution.decision;
  if (execution.quote) demo.quote = execution.quote;
  if (execution.order) demo.order = execution.order;
  const {grantId, decisionId} = step.decision;
  if (grantId && grantId !== step.leafId) {
    step.leafId = grantId;
    step.limit = undefined;
  }
  receipts.set(decisionId, execution);
  if (receipts.size > 200) receipts.delete(receipts.keys().next().value);
}

// Each step belongs to one local task. Audit selection and background updates never select a step.
function recordStep(entry, select = true) {
  const step = {taskId: demo.taskId, goal: demo.goal, ...assignment(demo), ...entry};
  if (step.execution) attachExecution(step, step.execution);
  (demo.steps ??= []).push(step);
  if (select) viewed = step;
  renderTrace();
  return step;
}

async function createDemo() {
  const fields = demoForm.elements;
  const goal = purchaseGoal();
  const id = "demo-" + crypto.randomUUID();
  const path = {id, mode: fields.mode.value, maxCents: yuanToCents(fields.maxYuan.value)};
  if (!path.maxCents) throw new Error("金额上限应为 1 至 9007199254740991 分的整数");
  viewed = { taskId: id, creating: true };
  renderTrace();
  let reply;
  try {
    reply = await submitChange("/api/tasks", path);
  } catch (error) {
    viewed = {taskId: id, registrationFailed: true, error: error.message};
    throw error;
  }
  demo = { taskId: id, actor: "B1", leafId: reply.grantId, mode: path.mode, scenario,
    limit: path.maxCents, goal, steps: [] };
  recordStep({ label: "创建委托", detail: "B1 / " + yuan(path.maxCents) });
  scheduleRefresh();
}

function validApproval(decision, taskId, action, quote) {
  const facts = decision?.business;
  return validDecision(decision) && decision.allow && decision.code === "ALLOW" && hasID(decision.requestHash) &&
    decision.taskId === taskId && decision.action === action && hasID(decision.actor) &&
    snapshot.actors.some(item => item.name === "B1" && item.did === decision.actor) &&
    quote?.taskId === taskId && quote.actor === decision.actor && positiveInteger(quote.totalCents) &&
    facts?.total === quote.totalCents && facts.amount === (action === "quote.read" ? 0 : quote.totalCents) &&
    facts.product === quote.productId && facts.quantity === quote.quantity;
}

function validOrderReceipt(order, quote, requestHash) {
  return hasID(order?.orderId) && validTime(order.createdAt) && order.requestHash === requestHash &&
    quote && order.taskId === quote.taskId && order.actor === quote.actor &&
    order.quoteId === quote.quoteId && order.totalCents === quote.totalCents;
}

function validExecution(step, body, execution, savedQuote) {
  const {decision, quote, order} = execution ?? {};
  if (step === "quote") {
    return order === undefined && validApproval(decision, body.taskId, "quote.read", quote) &&
      hasID(quote.quoteId) && quote.productId === body.productId && quote.quantity === 1 &&
      validTime(quote.expiresAt) && quote.expiresAt > decision.createdAt;
  }
  return quote === undefined && validApproval(decision, body.taskId, "order.create", savedQuote) &&
    savedQuote.quoteId === body.quoteId && validOrderReceipt(order, savedQuote, decision.requestHash);
}

function validDenial(d, taskId, actor, action) {
  if (!validDecision(d) || d.allow || d.code === "ALLOW" || d.taskId !== taskId || d.action !== action) return false;
  if (d.actor) return hasID(d.requestHash) && snapshot.actors.some(item => item.name === actor && item.did === d.actor);
  // A refusal before holder verification carries no verified identity or request facts.
  return !d.requestHash && !d.grantId && !d.chainHash && !d.verifiedDisclosures?.length &&
    !Object.keys(d.business ?? {}).length;
}

async function executeDemo(step) {
  const isQuote = step === "quote";
  const productId = selectedProduct();
  if (!productId) throw new Error("采购商品不可用, 请核对目录");
  const savedQuote = demo.quote;
  if (!isQuote && (savedQuote?.productId !== productId || quoteExpired(savedQuote))) {
    throw new Error("缺少有效报价, 请重新演练");
  }
  const body = isQuote ? {taskId: demo.taskId, productId} : {taskId: demo.taskId, quoteId: savedQuote.quoteId};
  const requestStep = { ...assignment(demo),
    label: isQuote ? "B1 询价" : "B1 下单", quoteId: body.quoteId };
  viewed = { taskId: demo.taskId, pending: requestStep.label + "中", ...requestStep };
  renderTrace();
  try {
    const execution = await request("/api/demo/" + step, body);
    if (!validExecution(step, body, execution, savedQuote)) throw new Error("演练回执不完整, 请核对审计记录");
    if (isQuote) demo.order = null;
    return recordStep({ ...requestStep, execution,
      detail: (isQuote ? execution.quote.productId + " / " : "成交 / ") + yuan(execution[step].totalCents) });
  } catch (error) {
    const denial = error.cause?.decision;
    const confirmed = validDenial(denial, body.taskId, demo.actor, isQuote ? "quote.read" : "order.create");
    if (!isQuote) {
      demo.attemptedQuote = savedQuote;
      demo.uncertain = !confirmed;
    }
    recordStep({ ...requestStep, error: error.message, decision: confirmed ? denial : null,
      detail: confirmed ? denial.code : isQuote ? "询价未确认" : "订单待核对" });
    throw error;
  }
}

function setBusy(value) {
  busy = value;
  if (busy) $("toast").hidden = true;
  for (const id of ["trust-tree", "grant-tree", "risk-list", "interventions"]) {
    for (const control of $(id).querySelectorAll("button, select")) control.disabled = busy || !canWrite;
  }
  renderDemoControls();
  renderInterventions();
}

function nextLabel() {
  return {quote: "B1 询价", order: "B1 下单", revoke: "撤销父委托", observe: "核对登记事件"}[demo.next];
}

async function revokeParent() {
  const path = pathToLeaf(await loadTask(demo.taskId), demo.leafId);
  const parent = path.at(-2);
  if (path.length !== 3 || path.some(g => g.status !== "ACTIVE") || nameOf(parent.iss) !== "A1" ||
      nameOf(parent.sub) !== "B0" || nameOf(path.at(-1).sub) !== "B1") {
    throw new Error("未确认 B1 的有效三跳委托, 演练已停止");
  }
  demo.change = {parentId: parent.id, prior: new Set(snapshot.events.map(event => event.txId))};
  await submitChange("/api/grants/" + encodeURIComponent(parent.id) + "/status", {status: "REVOKED"});
  recordStep({label: "撤销父委托", detail: "已提交", revokedId: parent.id});
}

// C invalidates its cache before publishing this event. Ignore old and unrelated notices.
function observedChange(change) {
  if (snapshot.issues.some(issue => issue.section === "events")) return;
  return snapshot.events.find(e => e.kind === "grant" && e.id === change.parentId &&
    e.status === "REVOKED" && hasID(e.txId) && !change.prior.has(e.txId));
}

async function observeChange(quote) {
  const deadline = Date.now() + 8000;
  while (Date.now() < deadline && !stopped) {
    if (quoteExpired(quote)) throw new Error("原报价已过期, 请重新演练");
    const event = observedChange(demo.change);
    if (event) {
      recordStep({label: "C 收到登记事件", detail: "区块 #" + event.block, events: [event]});
      return;
    }
    scheduleRefresh();
    await new Promise(resolve => setTimeout(resolve, 350));
  }
  throw new Error("等待 C 观测到匹配的登记事件超时, 请核对后继续");
}

async function advancePreset(once) {
  const plan = presets[scenario].steps;
  const from = once && demo?.scenario === scenario && demo.next ? plan.indexOf(demo.next) : 0;
  for (let i = from; i < plan.length; i++) {
    const step = plan[i];
    if (step !== "create") renderDemoControls();
    if (step !== "create" && step !== "quote" &&
        (demo.quote?.productId !== selectedProduct() || quoteExpired(demo.quote))) {
      demo.next = undefined;
      throw new Error("缺少有效报价, 请重新演练");
    }
    switch (step) {
      case "create": await createDemo(); break;
      case "revoke": await revokeParent(); break;
      case "observe": await observeChange(demo.quote); break;
      case "order": demo.next = undefined; await executeDemo(step); break;
      case "quote": await executeDemo(step); break;
    }
    demo.next = plan[i + 1];
    if (once) break;
  }
}

async function runDemo(step) {
  if (busy || running() || !canWrite || !snapshot || !demoForm.reportValidity()) return;
  const preset = presets[scenario];
  if (preset ? !selectedProduct() : !agent?.available || agentError || step !== "run") return;
  if (step === "run") stopPreset();
  setBusy(true);
  try {
    if (preset) await advancePreset(step === "step");
    else {
      await createDemo();
      await startAgent();
    }
  } catch (error) {
    // The verdict already explains a confirmed refusal. A second, floating
    // error would obscure the timeline and outlive the next demonstration.
    if (!error.cause?.decision || error.cause.decision !== viewed.decision) notice(error.message, true);
  } finally {
    setBusy(false);
    renderTrace();
    scheduleRefresh();
  }
}

// Busy controls lose focus. Keep keyboard users on the next action without
// letting a held Enter key advance into another step.
$("demo-step").addEventListener("keydown", event => {
  if (event.key === "Enter" && event.repeat) event.preventDefault();
});
$("demo-step").addEventListener("click", async event => {
  await runDemo("step");
  if (event.detail === 0 && page === "demo" && document.activeElement === document.body) {
    const step = $("demo-step");
    (demo?.next && !step.disabled ? step : $("result-heading")).focus();
  }
});
demoForm.addEventListener("submit", event => { event.preventDefault(); runDemo("run"); });

// Expiry emits no ledger event. Only redraw controls whose task crossed its deadline.
let lastTick = Date.now();
setInterval(() => {
  renderCountdown();
  const now = Date.now();
  const changed = task => taskExpired(task, lastTick) !== taskExpired(task, now);
  if (changed(taskDetails.get($("tree-task").value))) renderGrantTree();
  const deadline = demo?.next && demo.quote?.expiresAt * 1000;
  if (changed(taskDetails.get(demo?.taskId)) || (lastTick < deadline && deadline <= now)) renderDemoControls();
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
  const task = taskDetails.get(demo?.taskId) || snapshot?.tasks.find(row => row.id === demo?.taskId);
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
    group("任务风控", riskSelector(task));
  }
  const domain = snapshot?.domains.find((item) => item.id === "B");
  if (domain) {
    const toggle = statusAction("/api/domains/B/status", domain.status);
    if (toggle) group("B 域", toggle);
    group("B1", ...identityActions("B1"));
  }
  updateRegion(controls, [task, demo?.leafId, domain], ...groups);
  $("intervention").hidden = !demo;
}

const runLabels = { running: "运行中", completed: "已结束", failed: "运行失败", timeout: "已超时", cancelled: "已取消" };
const stageLabels = { model: "模型服务", tools: "工具调用", tool_limit: "超过工具调用上限" };
const issueLabels = { INVALID_ENDPOINT: "LLM_BASE_URL 格式无效", INVALID_MODEL: "LLM_MODEL 格式无效",
  CONFIG_UNREADABLE: "无法读取 .env" };

function agentHint() {
  if (agentError) return agentError;
  if (!agent) return "正在读取模型配置";
  if (agent.available) return "B1 使用 " + agent.model + " 选品, 无合适商品时可停止采购.";
  const why = agent.missing?.length ? "缺少 " + agent.missing.join(", ") : issueLabels[agent.issue] || "模型不可用";
  return why + ". 配置后重启实例. 预设演练无需模型.";
}

// A damaged tool name cannot rule out submission. Keep the reported name for
// display and use the original quote and wallet hash to resolve the outcome.
function isOrderAttempt({tool, code, quoteId, requestHash, execution}) {
  if (code === "UNCONFIRMED" || execution?.order || execution?.decision?.action === "order.create") return true;
  if (tool === "create_order") {
    return !!(requestHash || execution) || (code !== "TOOL_REJECTED" && code !== "STATE_UNAVAILABLE");
  }
  return tool !== "request_quote" && !execution?.quote && !!(quoteId && requestHash);
}

function validOrderIntent({quoteId, requestHash}, quote) {
  return quote && quote.quoteId === quoteId && typeof requestHash === "string" && /^[0-9a-f]{64}$/.test(requestHash);
}

function validAgentExecution(step, run, quote) {
  const {tool, code, quoteId, productId, requestHash, execution} = step;
  const d = execution?.decision;
  if (!d || d.code !== code || !hasID(requestHash) || (d.actor && d.requestHash !== requestHash)) return false;
  const kind = tool === "request_quote" ? "quote" : tool === "create_order" ? "order" : null;
  if (!kind || (kind === "order" && !validOrderIntent(step, quote))) return false;
  if (!d.allow) {
    return !execution.order && !execution.quote &&
      validDenial(d, run.taskId, run.actor, kind === "quote" ? "quote.read" : "order.create");
  }
  return validExecution(kind, {taskId: run.taskId, productId, quoteId}, execution, quote) &&
    (kind !== "quote" || execution.quote.quoteId === quoteId);
}

function agentDetail({productId, code, execution}) {
  if (execution?.order) return "成交 / " + yuan(execution.order.totalCents);
  if (execution?.quote) return productId + " / " + yuan(execution.quote.totalCents);
  if (code === "TOOL_REJECTED") return "工具范围拒绝";
  return [productId, code].filter(Boolean).join(" / ");
}

function agentStep(step, run) {
  // Keep an earlier run selected while recording new evidence for the active run.
  const select = !run.attempted && viewed.taskId === run.taskId && (!viewed.run || viewed.run === run);
  const { tool, code, quoteId, requestHash, execution } = step;
  const title = {list_catalog: "查询目录", request_quote: "询价", create_order: "下单"}[tool] || "工具调用";
  const attempted = isOrderAttempt(step);
  const quoted = attempted ? quoteStep(quoteId, run) : undefined;
  const entry = { label: run.actor + " " + title, ...assignment(quoted || run), run, tool, code, quoteId, requestHash };
  if (validAgentExecution(step, run, quoted?.execution.quote)) entry.execution = execution;
  else if (execution && !attempted) throw new Error("模型采购回执不匹配");
  if (attempted && !entry.execution) {
    entry.code = "UNCONFIRMED";
    entry.detail = "订单待核对";
    demo.uncertain = true;
  } else {
    entry.detail = agentDetail(step);
  }
  if (attempted) {
    entry.index = run.stepCount;
    run.attempted = true;
    demo.attemptedQuote = quoted?.execution.quote;
  }
  const recorded = recordStep(entry, select);
  if (attempted) demo.orderStep = recorded;
}

// Timeline entries keep this run even when demo.run moves to the next purchase.
function trackRun(runId) {
  demo.orderStep = undefined;
  demo.run = {runId, taskId: demo.taskId, ...assignment(demo), stepCount: 0};
}

// A later snapshot can complete the same tool call without appending a step.
function completeOrderStep(entry, step) {
  if (demo.order || step?.tool !== "create_order" ||
      step.quoteId !== entry.quoteId || step.requestHash !== entry.requestHash ||
      !validAgentExecution(step, entry.run, demo.attemptedQuote)) return;
  if (!step.execution.order && (entry.audit || entry.decision)) return;
  attachExecution(entry, step.execution);
  entry.code = step.code;
  entry.detail = agentDetail(step);
  entry.reconciled = false;
  demo.uncertain = false;
}

function mergeRun(selected, run) {
  if (selected.stepCount > run.steps.length) return false;
  if (selected.status === "unknown") {
    if (run.status === "running") return false;
  } else if (selected.status && selected.status !== "running" && selected.status !== run.status) {
    return false;
  }
  const order = demo.orderStep;
  if (order?.run === selected) completeOrderStep(order, run.steps[order.index]);
  for (const step of run.steps.slice(selected.stepCount)) {
    agentStep(step, selected);
    selected.stepCount++;
  }
  selected.status = run.status;
  selected.stage = run.stage;
  return true;
}

function applyAgent(next, replyTo) {
  const run = next.run;
  if (typeof next.available !== "boolean" || ((next.available || running()) && !hasID(next.nextRunId)) ||
      (run != null && (!hasID(run.taskId) || !hasID(run.runId) || run.actor !== "B1" ||
        !Object.hasOwn(runLabels, run.status) || !Array.isArray(run.steps)))) throw new Error("运行状态不完整");
  if (replyTo && !sameRun(run, replyTo)) throw new Error("运行回执待核对");
  if (run && !demo && snapshot && !busy && scenario === "model") {
    demo = {taskId: run.taskId, actor: run.actor, scenario: "model", steps: []};
    trackRun(run.runId);
    recordStep({label: "模型采购", run: demo.run, detail: run.actor});
  }
  const selected = demo?.run;
  let late = false;
  if (sameRun(run, selected)) {
    // The first status read can discover a run. Later replies can only advance
    // occupancy while B still offers this ID or reports this run.
    const firstRead = !replyTo && !selected.status;
    late = !firstRead && agent.nextRunId !== run.runId && !sameRun(agent.run, run);
    if (late && run.status === "running") {
      selected.status ??= "unknown";
    } else if (!mergeRun(selected, run)) return;
  } else if (selected?.status === "running") {
    // B retains only the latest run. A successful read can prove it is gone, not how it ended.
    selected.status = "unknown";
  }
  if (!late) {
    agent = next;
    agentError = "";
    $("agent-status").textContent = agentHint();
  }
  renderDemoControls();
  renderTrace();
}

async function refreshAgent() {
  if (stopped) return;
  if (agentReading) {
    agentQueued = true;
    return;
  }
  agentReading = true;
  const version = ++agentSequence;
  try {
    const next = await request("/api/demo/agent");
    if (stopped) return;
    if (version === agentSequence) {
      applyAgent(next);
    } else if (sameRun(next?.run, demo?.run) && next.run.status !== "running") {
      // A control reply supersedes the poll for occupancy, but this run can still finish.
      applyAgent(next, demo.run);
    }
  } catch {
    if (version !== agentSequence || stopped) return;
    agentError = "B 域模型状态暂不可用, 请稍后重查.";
    $("agent-status").textContent = agentError;
    renderDemoControls();
  } finally {
    agentReading = false;
    if (agentQueued || version !== agentSequence) {
      agentQueued = false;
      refreshAgent();
    }
  }
}

async function startAgent() {
  if (!canStartAgent()) return;
  const goal = purchaseGoal();
  const body = {runId: agent.nextRunId, taskId: demo.taskId, goal};
  ++agentSequence;
  trackRun(body.runId);
  demo.goal = goal;
  demo.quote = demo.order = null;
  const run = demo.run;
  // Either the start reply or a later matching status read can confirm acceptance.
  run.requestedHere = true;
  recordStep({label: "请求模型采购", run, detail: demo.actor});
  try {
    const reply = await request("/api/demo/runs", body);
    ++agentSequence;
    applyAgent(reply, run);
  } catch (error) {
    if (!run.status) {
      // AGENT_UNAVAILABLE also covers a lost response between B and C.
      const {code, reason} = error.cause ?? {};
      const refused = ["RUN_BUSY", "RUN_CONFLICT", "BUYER_UNAVAILABLE"].includes(reason) ||
        code === "INVALID_SCHEMA" || code === "UNAUTHORIZED";
      if (refused) run.status = "rejected";
      recordStep({label: refused ? "运行未受理" : "启动回执异常", run, error: error.message, detail: error.message});
    }
    throw error;
  }
}

async function controlAgent(cancel) {
  if (busy || !canWrite) return;
  const target = cancelTarget();
  if (cancel ? !target : !canStartAgent()) return;
  setBusy(true);
  try {
    if (cancel) {
      ++agentSequence;
      const next = await request("/api/demo/runs/" + encodeURIComponent(target.runId) + "/cancel", {});
      ++agentSequence;
      applyAgent(next, target);
    } else {
      await startAgent();
    }
  } catch (error) {
    notice(error.message, true);
  } finally {
    setBusy(false);
    scheduleRefresh();
  }
}
$("agent-start").addEventListener("click", () => controlAgent(false));
$("agent-cancel").addEventListener("click", () => controlAgent(true));

function auditRows(section) {
  return [...snapshot[section], ...(historyPages[section].page?.[section] ?? [])];
}

// Decisions and orders page independently. Retain evidence for this one intent
// across page changes, even if a refusal was the first record we saw.
function reconcileOrder(step) {
  const quote = demo.attemptedQuote;
  if (demo.order || !validOrderIntent(step, quote)) return;
  const did = snapshot.actors.find(item => item.name === step.actor)?.did;
  const matches = row => did && row.taskId === step.taskId && row.actor === did && row.requestHash === step.requestHash;
  const decisions = auditRows("decisions").filter(d => matches(d) && d.action === "order.create");
  const orders = auditRows("orders").filter(o => matches(o) && o.quoteId === step.quoteId);
  if (step.audit || orders.length || decisions.some(d => d.allow)) {
    const audit = step.audit ??= {};
    audit.decision ??= decisions.find(d => validApproval(d, step.taskId, "order.create", quote));
    audit.order ??= orders.find(o => validOrderReceipt(o, quote, step.requestHash));
    if (!audit.decision || !audit.order) {
      if (demo.uncertain) return;
      step.execution = step.decision = undefined;
      step.code = "UNCONFIRMED";
      step.detail = "订单待核对";
      demo.uncertain = true;
      renderDemoControls();
      return;
    }
    attachExecution(step, audit);
    step.detail = "审计核对 / 成交 / " + yuan(audit.order.totalCents);
  } else {
    if (!demo.uncertain) return;
    const decision = decisions.find(d => validDenial(d, step.taskId, step.actor, "order.create"));
    if (!decision) return;
    attachExecution(step, {decision});
    step.detail = "审计核对 / 下单被拒绝 / " + decision.code;
  }
  step.reconciled = true;
  demo.uncertain = false;
  renderDemoControls();
}

function renderResultContext() {
  const fields = demoForm.elements;
  const recorded = demo?.scenario && viewed.taskId === demo.taskId;
  const name = demo?.scenario && $("scenario-" + demo.scenario).textContent?.trim();
  let context = "C 域";
  if (recorded && demo.steps?.includes(viewed)) {
    if (viewed !== demo.steps.at(-1)) context = ["回看", name, viewed.label].filter(Boolean).join(" / ");
    else if (!demo.mode) context = "恢复查看 / " + name;
    else if (scenario !== demo.scenario || demo.mode !== fields.mode.value ||
      demo.limit !== yuanToCents(fields.maxYuan.value) || demo.goal !== fields.goal.value.trim()) context = "上轮 / " + name;
    else if (quoteExpired(viewed.execution?.quote)) context = "报价已过期";
    else if (presets[demo.scenario] && viewed.execution?.quote && !demo.next && !busy) context = "上轮报价";
  }
  $("result-context").textContent = context;
  $("timeline-title").textContent = (name || "本轮") + "时间线";
}

function renderVerdict(step, path) {
  const d = step.decision;
  const run = step.run;
  const status = run?.status === "unknown" ? "终态未知, 请核对审计记录" : runLabels[run?.status];
  const progress = status ? [run.actor + " / " + status, stageLabels[run.stage]].filter(Boolean).join(" / ") : "";
  $("agent-progress").textContent = progress;
  function display(state, title, body, code = "", label = "结果码") {
    $("verdict").dataset.state = state;
    const info = $("result-info");
    if ($("result-code").textContent !== code) info.open = false;
    info.hidden = !code;
    $("result-heading").textContent = title;
    $("result-detail").textContent = body;
    $("result-label").textContent = code ? label : "";
    $("result-code").textContent = code;
  }
  if (step.registrationFailed) return display("pending", "委托未确认", step.error, step.taskId, "任务 ID");
  if (step.creating) return display("active", "正在登记委托", step.taskId);
  if (step.pending) return display("active", step.pending, "等待 C 返回决策与回执.");
  if (d && !d.allow) {
    const parent = path.at(-2);
    const revokedParent = d.failedObject && (parent?.id === d.failedObject || demo?.change?.parentId === d.failedObject);
    const reasons = {
      AMOUNT_LIMIT_EXCEEDED: yuan(d.business?.total) + " 超出单笔授权上限" + (step.limit ? " " + yuan(step.limit) : "") + ".",
      REVOKED: (revokedParent ? "父委托" : "委托") + "已撤销, 原报价不能授权下单.",
      TASK_RISK_ELEVATED: "任务风控已提高.",
      QUOTE_EXPIRED: "报价已过期.",
    };
    const reason = reasons[d.reason] || (d.code === "KEY_VERSION_STALE" ? "身份凭证密钥版本已过期." : "本次请求未通过网关核验.");
    return display("denied", d.action === "quote.read" ? "询价被拒绝" : "下单被拒绝",
      step.reconciled ? "已通过审计核对. " + reason : reason,
      [d.code, d.reason, d.failedObject].filter(Boolean).join(" "), "拒绝详情");
  }
  if (d?.allow && step.execution?.order) {
    const order = step.execution.order;
    return display("approved", yuan(order.totalCents) + " 成交",
      [step.actor, d.business.product, step.reconciled ? "已通过审计核对" : "模拟订单已确认"].join(" / "), order.orderId, "订单 ID");
  }
  if (step.code === "UNCONFIRMED" || (step.error && step.quoteId)) {
    return display("pending", "订单待核对", "请按原请求核对审计和订单, 不会自动重下.", step.quoteId, "报价 ID");
  }
  if (step.code === "TOOL_REJECTED") return display("denied", "工具拒绝调用", "调用超出本轮范围, 未交给 C.", step.code);
  if (run?.status === "rejected") return display("denied", "运行未受理", step.error || step.detail);
  if (step.error && run && !run.status) return display("pending", "运行受理未确认", step.error + ". 请核对审计记录.");
  if (run?.status === "running" && !step.tool) return display("active", "运行已受理", run.actor + " 正在执行采购.");
  if ((step.error && !run) || (step.tool && !d && step.code !== "ALLOW")) {
    return display("pending", "没有网关回执", step.error || "采购工具执行失败.", step.code);
  }
  if (run && !run.attempted && runLabels[run.status] && run.status !== "running") {
    return display("idle", run.status === "completed" ? "模型未下单" : "未提交订单", "已完成的步骤可在时间线中核对.");
  }
  if (d?.allow && step.execution?.quote) {
    const quote = step.execution.quote;
    return display("active", "报价 " + yuan(quote.totalCents), step.actor + " / " + quote.productId + ", 下单时再次核验.", quote.quoteId, "报价 ID");
  }
  if (step.taskId) return display("active", step.label || "等待采购", step.detail || "等待下一步操作.");
  display("idle", "等待采购请求", "报价和订单均须通过 C 的独立核验.");
}

function renderTimeline() {
  const steps = demo?.steps || [];
  const list = $("timeline");
  $("timeline-panel").hidden = !steps.length && !viewed.taskId;
  $("demo-task").textContent = steps.length ? "选择步骤查看协议证据" : "";
  if (!steps.length) return list.replaceChildren();
  if (list.firstChild?.step !== steps[0]) list.replaceChildren();
  for (let i = list.children.length; i < steps.length; i++) {
    const step = steps[i];
    const row = element("li");
    row.step = step;
    const button = element("button");
    const text = element("div");
    row.detail = element("small");
    text.append(element("strong", step.label), row.detail);
    button.append(element("span", String(i + 1).padStart(2, "0")), text);
    button.addEventListener("click", () => {
      viewed = step;
      renderDemoControls();
      renderTrace();
      $("demo-evidence").open = true;
    });
    row.append(button);
    list.append(row);
  }
  for (const row of list.children) {
    row.firstChild.setAttribute("aria-pressed", String(row.step === viewed));
    const {decision, detail} = row.step;
    const text = decision && !decision.allow && detail === decision.code ? "网关已拒绝" : detail;
    if (row.detail.textContent !== text) row.detail.textContent = text;
  }
}

function pathStatus(step, path) {
  if (taskCancelled(step.taskId)) return "任务已取消";
  if (path.length) return path.every(g => g.status === "ACTIVE") ? "已登记" : "路径失效";
  if (step.registrationFailed) return "委托未确认";
  if (step.creating) return "登记中";
  return step.taskId ? "等待路径" : "等待委托";
}

function renderTrace() {
  if (!snapshot) return;
  if (demo?.orderStep) reconcileOrder(demo.orderStep);
  const step = viewed;
  const d = step.decision;
  const task = taskDetails.get(step.taskId);
  const path = pathToLeaf(task, d?.grantId || step.leafId);
  for (const domain of snapshot.domains) {
    const node = $("node-" + domain.id);
    if (node) {
      node.dataset.state = domain.status === "ACTIVE" ? "active" : "denied";
      const details = [domain.id, domain.status, domain.certificationId].filter(Boolean).join(" / ");
      node.setAttribute("aria-label", details);
    }
  }
  $("flow-status").textContent = (path.length ? path.length + " 跳 / " : "") + pathStatus(step, path);
  if (path.length) {
    const names = [nameOf(path[0].iss), ...path.map(g => nameOf(g.sub))];
    $("grant-path").replaceChildren(...names.flatMap((name, i) => {
      const status = path[i - 1]?.status;
      const label = { REVOKED: "已撤销", SUSPENDED: "已挂起" }[status];
      const link = label ? element("strong", label, "inactive-link") : i ? " -> " : "";
      return [link, element("span", name)];
    }));
  } else $("grant-path").textContent = "创建委托后显示签发主体与持有者.";
  const event = step.events?.[0] || snapshot.events.findLast(e =>
    e.kind === "grant" && path.some(g => e.id === g.id));
  const alerts = snapshot.domains.filter(domain => domain.status !== "ACTIVE")
    .map(domain => domain.id + " 域 " + (domain.status || "状态未知"));
  const ledger = [...alerts, d && (d.blockNumber ? "决策观测区块 #" + d.blockNumber : "决策观测区块未记录"),
    event && "登记事件 #" + event.block + " / " + event.status].filter(Boolean);
  $("ledger-status").textContent = ledger.join(" / ");
  $("node-fabric").dataset.state = d?.blockNumber || event ? "active" : "idle";
  renderTimeline();
  renderResultContext();
  renderVerdict(step, path);
  renderEvidence(step);
}

function renderEvidence(step, audit = false) {
  const d = step.decision;
  const task = taskDetails.get(step.taskId);
  const path = pathToLeaf(task, d?.grantId || step.leafId);
  const execution = step.execution || receipts.get(d?.decisionId);
  const order = execution?.order || (d?.allow && d.action === "order.create" && d.requestHash &&
    auditRows("orders").find(item => item.actor === d.actor && item.taskId === d.taskId && item.requestHash === d.requestHash));
  const quote = execution?.quote;
  if (!audit) $("evidence-summary").textContent = [step.label, d?.code || step.error || step.detail].filter(Boolean).join(" / ") || "等待演练";
  const list = element("dl", undefined, "evidence-list");
  function field(label, value) {
    const detail = element("dd");
    if (value instanceof Node) detail.append(value);
    else detail.textContent = value ?? "未记录";
    list.append(element("dt", label), detail);
  }
  if (step.taskId) {
    field("任务", step.taskId);
    if (step.goal) field("采购目标", step.goal);
    const limit = step.limit ?? path.at(-1)?.rights.constraints?.["business.amount"]?.max;
    if (limit || step.run) field("单笔授权上限", yuan(limit));
    if (step.run) field("模型运行", step.run.runId);
    if (step.actor) field("请求方", step.actor);
    if (step.tool) field("工具", step.tool + " / " + step.code);
    if (step.requestHash) field("钱包原请求摘要", step.requestHash);
    if (step.quoteId) field("关联报价", step.quoteId);
    if (step.leafId || step.run) field("委托 ID", step.leafId);
    if (step.revokedId) field("撤销的父委托", step.revokedId);
    for (const e of step.events || []) field("登记事件 #" + e.block, [e.id, e.status, e.txId].join(" / "));
    const chain = element("ol", undefined, "scope-list");
    for (const grant of path) {
      const rights = grant.rights;
      chain.append(element("li", `${nameOf(grant.iss)} -> ${nameOf(grant.sub)} / 剩余 ${grant.remainingDepth} 跳 / 上限 ${yuan(rights.constraints?.["business.amount"]?.max)} / ${rights.resources.join(", ")} / ${rights.actions.join(", ")} / 受众 ${rights.audiences.join(", ")}`));
    }
    field("委托范围", path.length ? chain : "等待可关联的委托记录");
    const risk = task || snapshot.tasks.find(item => item.id === step.taskId);
    field(risk?.riskStale ? "上次观测风控" : "当前任务风控", risk?.risk);
  }
  if (d) {
    field("决策 ID", d.decisionId);
    field("已验证主体", nameOf(d.actor) || "未完成身份验证");
    const stage = d.requestHash ? "证据验证通过" : d.cryptoMillis > 0 ? "证据验证阶段拦截" :
      stateRead(d) ? "链上状态核验阶段拦截" : stateRead(d) === false ? "挑战检查阶段拦截" : "未记录";
    field("验证阶段", stage);
    field("已验证的 SD-JWT 披露字段", d.verifiedDisclosures?.join(", ") ||
      (d.verifiedDisclosures ? "无" : d.requestHash ? "未记录" : "未完成披露验证"));
    field("KB-JWT / requestHash", d.requestHash);
    field("KB-JWT / chainHash", d.chainHash);
    field("VerifyChainState", stateRead(d) ? `区块 ${d.blockNumber ?? "未记录"} / ${cacheStatus(d)}` : cacheStatus(d));
    field("状态 / 密码学 / 事务至审计写入前 (ms)", timing(d, Math.max(1, d.stateMillis + d.cryptoMillis + d.transactionMillis)));
    field("裁决时风控", d.risk);
    field("网关裁决", [d.code, d.reason, d.failedObject].filter(Boolean).join(" / "));
    if (d.business?.total != null) field("商品 / 金额", `${d.business.product} / ${yuan(d.business.total)}`);
    if (quote || order) field("报价", quote?.quoteId || order.quoteId);
    if (order) field("订单", order.orderId);
  } else if (step.error) field("请求失败 (无网关审计回执)", step.error);
  $(audit ? "audit-body" : "evidence-body").replaceChildren(list.children.length ? list : element("p", "选择已完成的步骤查看证据.", "empty"));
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
    (d.stateRead === undefined || typeof d.stateRead === "boolean") &&
    validTime(d.createdAt) && [d.stateMillis, d.cryptoMillis, d.transactionMillis].every(ms => Number.isFinite(ms) && ms >= 0) &&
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
  catalog: (item) => hasID(item.productId) && hasID(item.name) && hasID(item.resolution) && positiveInteger(item.unitPriceCents),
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
  if (stopped || refreshTimer !== undefined) return;
  refreshTimer = setTimeout(() => {
    refreshTimer = undefined;
    refresh();
    refreshAgent();
  }, 200);
}

// A slower background read cannot overwrite a newer path fetched for an intervention.
const taskReads = new Map();
async function loadTask(id) {
  const generation = stateGeneration;
  const read = Symbol();
  taskReads.set(id, read);
  const task = await request(`/api/tasks?taskId=${encodeURIComponent(id)}`);
  if (task?.id !== id || !validTime(task.exp) ||
      (task.grants !== undefined && (!Array.isArray(task.grants) || !task.grants.every((grant) => validGrant(grant, id))))) {
    throw new Error("任务详情不完整");
  }
  if (taskReads.get(id) === read && generation === stateGeneration && !stopped) {
    const summary = snapshot.tasks.find(row => row.id === id);
    if (!task.risk) {
      task.risk = summary?.risk ?? taskDetails.get(id)?.risk;
      task.riskStale = summary?.riskStale ?? true;
    } else {
      task.riskStale = false;
      if (summary) Object.assign(summary, {risk: task.risk, riskStale: false});
    }
    if (taskCancelled(id)) task.status = "CANCELLED";
    taskDetails.set(id, task);
  }
  return task;
}

async function refreshTaskDetails() {
  const generation = stateGeneration;
  const selected = page === "trust" ? $("tree-task").value : "";
  const ids = new Set([selected, viewed.creating ? "" : viewed.taskId, demo?.taskId, auditSelection?.taskId].filter(Boolean));
  for (const id of taskDetails.keys()) if (!ids.has(id)) taskDetails.delete(id);
  for (const id of taskReads.keys()) if (!ids.has(id)) taskReads.delete(id);
  const failures = await Promise.all([...ids].map(async (id) => {
    if (limitUnavailable(id)) return "";
    try {
      await loadTask(id);
      return "";
    } catch (error) {
      if (stopped || generation !== stateGeneration) return "";
      const retained = taskDetails.get(id);
      if (retained && !snapshot.tasks.some(row => row.id === id)) retained.riskStale = true;
      return `${id} ${error.message}`;
    }
  }));
  renderTaskViews();
  return failures.filter(Boolean);
}

// Overview, task details and confirmed risk changes feed the same controls.
function renderTaskViews() {
  if (demo && taskCancelled(demo.taskId)) demo.cancelled = true;
  renderTasks(snapshot.tasks);
  renderDemoControls();
  renderTrace();
  if (auditSelection) renderEvidence(auditSelection, true);
  renderInterventions();
}

function validNextCursor(value, before) {
  if (value === undefined) return true;
  if (typeof value !== "string" || !/^[1-9][0-9]{0,18}$/.test(value)) return false;
  // SQLite row IDs can exceed the exact range of a JavaScript Number.
  const next = BigInt(value);
  return next <= 9223372036854775807n && (!before || next < BigInt(before));
}

// Each round starts with the overview. A later successful detail read supersedes
// that risk on both surfaces, even when the task is outside the current page.
function mergeOverviewRisks() {
  for (const summary of snapshot.tasks) {
    const task = taskDetails.get(summary.id);
    summary.riskStale = !summary.risk || snapshot.issues.some(issue =>
      issue.section === "tasks" || (issue.section === "risk" && issue.id === summary.id));
    if (!summary.risk && task) summary.risk = task.risk;
    if (task) {
      task.risk = summary.risk;
      task.riskStale = summary.riskStale;
    }
  }
}

async function refresh(cursors = taskCursors) {
  if (stopped) return;
  if (refreshing) {
    refreshQueued = true;
    return;
  }
  refreshing = true;
  for (const direction of ["newer", "older"]) {
    $("tasks-" + direction).setAttribute("aria-disabled", "true");
  }
  const warning = $("state-warning");
  const generation = stateGeneration;
  try {
    const before = cursors.at(-1);
    const next = await request(`/api/state?before=${encodeURIComponent(before)}`);
    if (stopped || generation !== stateGeneration) return;
    if (!hasID(next?.instance?.name) || !validMap(next.instance.ports, Number.isSafeInteger)) {
      throw new Error("实例信息不完整");
    }
    if (!validNextCursor(next.tasksBefore, before)) throw new Error("任务分页游标无效");
    for (const section of Object.keys(validRow)) {
      if (next[section] === null && section !== "tasks") next[section] = [];
      checkRows(section, next[section]);
    }
    snapshot = keepAvailable(next, snapshot, next.issues);
    mergeOverviewRisks();
    // A degraded response can update other sections while retaining the old task page.
    if (!next.issues.some(issue => issue.section === "tasks")) taskCursors = cursors;
    renderInstance(snapshot.instance);
    renderTrust(snapshot.domains, snapshot.actors);
    for (const event of snapshot.activity) recordActivity(event);
    renderActivity();
    renderFabric(snapshot.events);
    renderAudit();
    renderCatalog(snapshot.catalog);
    renderTaskViews();
    const issues = next.issues.map(issue => issue.section === "maxCents" ?
      `${issue.id} 金额上限不可用` : `${issue.id || issue.section} ${issue.code}`);
    issues.push(...await refreshTaskDetails());
    if (stopped || generation !== stateGeneration) return;
    warning.textContent = issues.length ? `部分状态暂不可用, 已保留可用信息. ${[...new Set(issues)].join(", ")}` : "";
    warning.hidden = !issues.length;
  } catch (error) {
    if (stopped || generation !== stateGeneration) return;
    if (snapshot) {
      for (const row of [...snapshot.tasks, ...taskDetails.values()]) row.riskStale = true;
      renderTaskViews();
    }
    warning.textContent = `状态读取失败. ${error.message}`;
    warning.hidden = false;
  } finally {
    refreshing = false;
    $("tasks-newer").disabled = taskCursors.length === 1;
    $("tasks-older").disabled = !snapshot?.tasksBefore;
    for (const direction of ["newer", "older"]) {
      const button = $("tasks-" + direction);
      button.setAttribute("aria-disabled", String(button.disabled));
    }
    if (refreshQueued) {
      refreshQueued = false;
      scheduleRefresh();
    }
    // A background refresh uses the displayed page. Retry an interrupted
    // navigation with the requested cursor until that page is committed.
    if (generation !== stateGeneration && cursors !== taskCursors) refresh(cursors);
  }
}

$("tree-task").addEventListener("change", () => {
  renderGrantTree();
  scheduleRefresh();
});
$("tasks-older").addEventListener("click", () => {
  if (refreshing || !snapshot?.tasksBefore) return;
  refresh([...taskCursors, snapshot.tasksBefore]);
});
$("tasks-newer").addEventListener("click", () => {
  if (refreshing || taskCursors.length === 1) return;
  refresh(taskCursors.slice(0, -1));
});

const stream = new EventSource("/api/stream");
const connection = $("connection");
stream.addEventListener("open", () => {
  ++stateGeneration;
  activities.clear();
  renderActivity();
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
const agentPoll = setInterval(() => {
  if (!stopped && (running() || agentError)) refreshAgent();
}, 1000);
function stopUpdates() {
  stopped = true;
  clearTimeout(refreshTimer);
  clearInterval(agentPoll);
  stream.close();
}
window.addEventListener("pagehide", stopUpdates);
window.addEventListener("pageshow", event => {
  if (event.persisted) location.reload();
});
refresh().then(refreshAgent);
