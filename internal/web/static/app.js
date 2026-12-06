"use strict";

const $ = (id) => document.getElementById(id);
const modeLabel = { RESOURCE_PREAUTH: "资源预授权", DOMAIN_AUTHORITY: "采购方权威授权" };
const timeFormat = new Intl.DateTimeFormat("zh-CN", {
  hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
});
const numberFormat = new Intl.NumberFormat("zh-CN");
const svgNS = "http://www.w3.org/2000/svg";
const openActors = new Set();
const openDecisions = new Set();
const activities = new Map();
let snapshot;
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
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  const reply = await response.json().catch(() => ({}));
  if (!response.ok) {
    throw new Error([reply.code || `HTTP ${response.status}`, reply.failedObject].filter(Boolean).join(" / "));
  }
  return reply;
}

async function mutate(path, body, control) {
  control.disabled = true;
  try {
    const reply = await request(path, body);
    notice(reply.grantId ? `已提交 ${reply.grantId}` : "已提交");
    return true;
  } catch (error) {
    notice(error.message, true);
    return false;
  } finally {
    control.disabled = false;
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
    info.append(action("轮换密钥", `/api/actors/${encodeURIComponent(actor.name)}/rotate`, {},
      `轮换 ${actor.name} 的密钥后, 旧凭证会因密钥版本过期而失效. 继续轮换?`));
  }
  details.append(summary, info);
  details.addEventListener("toggle", () => {
    if (details.open) openActors.add(actor.name);
    else openActors.delete(actor.name);
  });
  return details;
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

function renderGrantTree() {
  const tasks = snapshot?.tasks || [];
  const task = tasks.find((item) => item.id === $("tree-task").value);
  const rows = grantRows(task?.grants || []);
  $("replace-task").disabled = rows.length === 0;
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
    const amount = grant.rights?.constraints?.amount?.max;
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

function renderAudit(decisions, orders, actors) {
  const names = new Map(actors.map(({ did, name }) => [did, name]));
  const subject = (record) => {
    const label = element("span", record.taskId);
    const actor = element("small", names.get(record.actor) || record.actor);
    actor.title = record.actor;
    label.append(actor);
    return label;
  };
  const scale = Math.max(1, ...decisions.map((row) => row.stateMillis + row.cryptoMillis + row.transactionMillis));
  const rows = [];
  for (const decision of decisions) {
    const button = element("button", "展开", "button");
    const details = element("dl", undefined, "evidence-list");
    for (const [label, value] of [["决策 ID", decision.decisionId], ["委托", decision.grantId],
      ["失败对象", decision.failedObject], ["请求摘要", decision.requestHash], ["链摘要", decision.chainHash],
      ["风控", decision.risk], ["金额 (分)", decision.amountCents]]) {
      details.append(element("dt", label), element("dd", value ?? "-", "mono"));
    }
    const evidence = tableRow(details);
    evidence.className = "evidence-row";
    evidence.firstChild.colSpan = 7;
    function updateExpanded(expanded) {
      button.textContent = expanded ? "收起" : "展开";
      button.setAttribute("aria-expanded", expanded);
      evidence.hidden = !expanded;
      if (expanded) openDecisions.add(decision.decisionId);
      else openDecisions.delete(decision.decisionId);
    }
    updateExpanded(openDecisions.has(decision.decisionId));
    button.addEventListener("click", () => updateExpanded(evidence.hidden));
    const block = element("span", decision.blockNumber ?? "-");
    block.append(element("small", decision.cacheHit ? "缓存命中" : "缓存未命中"));
    rows.push(tableRow(time(decision.createdAt), subject(decision), decision.action,
      badge(decision.code, !decision.allow), block, timing(decision, scale), button), evidence);
  }
  $("decisions").replaceChildren(...(rows.length ? rows : [emptyRow("暂无网关决策", 7)]));
  $("orders").replaceChildren(...(orders.length ? orders.map((order) => tableRow(
    time(order.createdAt), orderIdentifier(order.orderId), subject(order),
    orderIdentifier(order.quoteId), numberFormat.format(order.totalCents),
  )) : [emptyRow("暂无成交订单", 5)]));
}

function keepAvailable(next, previous, problems) {
  const affected = (section, id) => problems.some((issue) => issue.section === section && (!id || issue.id === id));
  if (!previous || previous.instance.name !== next.instance.name) return next;
  for (const section of ["decisions", "orders", "tasks"]) {
    if (affected(section)) next[section] = previous[section];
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
    const current = affected("task", task.id) ? { ...prior, risk: task.risk, grants: task.grants } : task;
    return { ...current, risk: affected("risk", task.id) ? prior.risk : task.risk,
      grants: affected("grants") ? prior.grants : task.grants };
  });
  return next;
}

let refreshTimer;
let refreshing = false;
let refreshQueued = false;

function scheduleRefresh() {
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(refresh, 150);
}

async function refresh() {
  if (refreshing) {
    refreshQueued = true;
    return;
  }
  refreshing = true;
  const warning = $("state-warning");
  try {
    const next = await request("/api/state");
    for (const section of ["domains", "actors", "tasks", "decisions", "orders", "events", "activity", "issues"]) {
      next[section] ??= [];
    }
    snapshot = keepAvailable(next, snapshot, next.issues);
    const issues = next.issues.map((issue) => `${issue.id || issue.section} ${issue.code}`);
    warning.textContent = issues.length ? `部分状态暂不可用, 已保留可用信息. ${issues.join(", ")}` : "";
    warning.hidden = !issues.length;
    renderInstance(snapshot.instance);
    renderTrust(snapshot.domains, snapshot.actors);
    renderTasks(snapshot.tasks);
    for (const event of snapshot.activity) recordActivity(event);
    renderActivity();
    renderFabric(snapshot.events);
    renderAudit(snapshot.decisions, snapshot.orders, snapshot.actors);
  } catch (error) {
    warning.textContent = `状态读取失败. ${error.message}`;
    warning.hidden = false;
  } finally {
    refreshing = false;
    if (refreshQueued) {
      refreshQueued = false;
      scheduleRefresh();
    }
  }
}

$("tree-task").addEventListener("change", renderGrantTree);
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
handleForm("create-form", (body, button) => mutate("/api/tasks", body, button));

const replaceForm = $("replace-form");
function replaceTarget() {
  return replaceForm.elements.oldActor.value === "B1" ? "B2" : "B1";
}
replaceForm.elements.oldActor.addEventListener("change", () => { $("replace-target").textContent = replaceTarget(); });
$("replace-task").addEventListener("click", () => {
  const task = snapshot.tasks.find(({ id }) => id === $("tree-task").value);
  if (!task) return;
  replaceForm.reset();
  replaceForm.elements.maxCents.value = task.rights?.constraints?.amount?.max ?? 100000;
  $("replace-task-id").textContent = task.id;
  $("replace-target").textContent = replaceTarget();
  $("replace-dialog").showModal();
});
handleForm("replace-form", (body, button) => {
  body.target = replaceTarget();
  return mutate(`/api/tasks/${encodeURIComponent($("replace-task-id").textContent)}/replace`, body, button);
});

const stream = new EventSource("/api/stream");
const connection = $("connection");
stream.addEventListener("open", () => {
  activities.clear();
  connection.textContent = "活动流已连接";
  connection.dataset.connected = "true";
  scheduleRefresh();
});
stream.addEventListener("activity", (event) => {
  recordActivity(JSON.parse(event.data));
  renderActivity();
  scheduleRefresh();
});
stream.addEventListener("error", () => {
  connection.textContent = "活动流重连中";
  connection.dataset.connected = "false";
});
refresh();
