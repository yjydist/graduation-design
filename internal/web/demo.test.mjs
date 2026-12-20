import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { setImmediate } from "node:timers/promises";
import { runInNewContext } from "node:vm";

class Control extends EventTarget {
  dataset = {};
  children = [];
  parts = new Map();
  get firstChild() { return this.children[0]; }
  append(...nodes) { this.children.push(...nodes); }
  replaceChildren(...nodes) { this.children = nodes; }
  setAttribute() {}
  focus() { if (this.ownerDocument) this.ownerDocument.activeElement = this; }
  add() {}
  querySelector(selector) {
    if (!this.parts.has(selector)) this.parts.set(selector, new Control());
    return this.parts.get(selector);
  }
  contains(node) { return this === node || this.children.some(child => child.contains?.(node)); }
  querySelectorAll(selector) {
    return this.children.flatMap(child => {
      if (!(child instanceof Control)) return [];
      const match = selector === "[data-focus]" ? child.dataset.focus : selector.split(", ").includes(child.tag);
      return [...(match ? [child] : []), ...child.querySelectorAll(selector)];
    });
  }
}

function decisionFor(taskId, fields) {
  return { taskId, decisionId: "d", allow: true, code: "ALLOW", createdAt: 100,
    stateMillis: 1, cryptoMillis: 2, transactionMillis: 0, verifiedDisclosures: ["domain", "role"], ...fields };
}

function grantFor(id, taskId, max = 90000) {
  return { id, taskId, iss: "A", sub: "B", status: "ACTIVE", revision: 1, remainingDepth: 0,
    rights: { actions: ["quote.read"], resources: ["product"], audiences: ["C"],
      constraints: { "business.amount": { max } } } };
}

function statePage(fields) {
  return { instance: { name: "test", channel: "authchannel", ports: {} },
    actors: [{ name: "B1", domain: "B", did: "did:web:buyer:subjects:B1" }],
    catalog: [{productId:"P1",name:"标准显示器",resolution:"1920x1080",unitPriceCents:80000},
      {productId:"P2",name:"专业显示器",resolution:"3840x2160",unitPriceCents:120000}],
    domains: [], tasks: [], decisions: [], orders: [], events: [], activity: [], issues: [], ...fields };
}

function demoSession(editExecution = () => {}, writable = true, initialAgent) {
  const form = Object.assign(new EventTarget(), {
    elements: {goal: {value: "购买一台显示器"}, mode: {value: "RESOURCE_PREAUTH"}, maxYuan: {value: "1000"}},
    reportValidity: () => true,
    querySelectorAll: () => Object.values(form.elements),
  });
  const controls = new Map([["demo-form", form]]);
  const calls = [];
  controls.set("tree-task", Object.assign(new Control(), { value: "t" }));
  const getElementById = id => {
    if (!controls.has(id)) controls.set(id, new Control());
    return controls.get(id);
  };
  const session = new Map(writable ? [["grad-operator", "test"]] : []);
  let now = 100000;
  const timers = [];
  const context = {
    crypto, clearTimeout, clearInterval, decisionFor, grantFor, statePage, window: new EventTarget(),
    Date: class extends Date { static now() { return now; } },
    sessionStorage: {
      getItem: key => session.get(key),
      setItem: (key, value) => session.set(key, value),
      removeItem: key => session.delete(key),
    },
    document: { getElementById, body: new Control(),
      createElement(tag) { return Object.assign(new Control(), {tag, ownerDocument:this}); },
      createElementNS: () => new Control() },
    Option: class { constructor(text, value) { this.text = text; this.value = value; } }, Node: Control,
    location: { hash: "" }, URLSearchParams, Event, EventSource: class extends EventTarget { close() { this.closed = true; } },
    setInterval(callback) { timers.push(callback); }, setTimeout() {},
    fetch(path, init) {
      if (initialAgent && !init.body) {
        calls.push({path});
        return {ok: true, json: async () => path.startsWith("/api/state") ? statePage() : initialAgent};
      }
      if (path.startsWith("/api/state")) return new Promise(() => {});
      const body = JSON.parse(init.body);
      calls.push({ path, ...body });
      if (path === "/api/tasks") {
        return { ok: true, json: async () => ({ code: "ALLOW", grantId: body.id + "-G2" }) };
      }
      if (path === "/api/demo/runs") {
        const run = {runId: body.runId, taskId: body.taskId, actor: "B1", status: "running", steps: []};
        return {ok: true, json: async () => ({available: true, model: "sample", nextRunId: "next-" + run.runId, run})};
      }
      const isQuote = path === "/api/demo/quote";
      const actor = "did:web:buyer:subjects:B1";
      const business = { product: "P1", quantity: 1, total: 80000, amount: isQuote ? 0 : 80000 };
      const decision = decisionFor(body.taskId, { decisionId: path, actor, business, requestHash: "a".repeat(64),
        action: isQuote ? "quote.read" : "order.create" });
      const receipt = { actor, taskId: body.taskId, totalCents: business.total };
      const reply = isQuote ?
        { decision, quote: { ...receipt, productId: "P1", quantity: 1, quoteId: "q1", expiresAt: 130 } } :
        { decision, order: { ...receipt, orderId: "o1", quoteId: body.quoteId, requestHash: decision.requestHash, createdAt: 100 } };
      editExecution(reply);
      return { ok: true, json: async () => reply };
    },
  };
  context.document.getElementById = id => Object.assign(getElementById(id), {ownerDocument:context.document});
  const source = readFileSync(new URL("./static/app.js", import.meta.url), "utf8");
  const run = code => runInNewContext(code, context);
  run(source);
  if (!initialAgent) run('snapshot = statePage(); renderCatalog(snapshot.catalog);');
  return {calls, run, tick(seconds) {
    now += seconds * 1000;
    for (const callback of timers) callback();
  } };
}

test("opening an empty demo only reads state and agent availability until a preset is started", async () => {
  for (const available of [true, false]) {
    const {run, calls} = demoSession(undefined, true, {available, nextRunId:"next", missing:available ? [] : ["LLM_MODEL"]});
    await setImmediate();
    assert.deepEqual(calls.map(c => c.path), ["/api/state?before=", "/api/demo/agent"]);
    assert.equal(run('snapshot.tasks.length === 0 && !demo && $("tree-task").disabled'), true);
    assert.equal(run('$("risk-list").firstChild.textContent'), "暂无任务");
    assert.equal(run('$("demo-run").disabled'), !available);
    run('chooseScenario("normal")');
    assert.equal(run('$("demo-run").disabled'), false);
    assert.equal(calls.length, 2);
    await run('runDemo("run")');
    const [create, quote, order] = calls.slice(2);
    assert.deepEqual(calls.slice(2).map(c => c.path), ["/api/tasks", "/api/demo/quote", "/api/demo/order"]);
    assert.equal(quote.taskId, create.id);
    assert.equal(order.taskId, create.id);
    assert.equal(run('demo.order.totalCents'), 80000);
  }
});

test("a stale page cannot take a replacement allocation's operator session before the next refresh", async () => {
  const {run} = demoSession();
  await run(`
    allocation = "old";
    sessionStorage.setItem("grad-operator", "new-session");
    let sent, reloaded = false;
    location.reload = () => reloaded = true;
    fetch = (path, init) => {
      sent = init.headers.Authorization;
      return {ok:false, headers:{get:()=>"new"}, json:async()=>({code:"UNAUTHORIZED"})};
    };
    chooseScenario("normal");
    runDemo("run");
  `);
  assert.equal(run("sent"), "Bearer test");
  assert.equal(run('stopped && reloaded && stream.closed && document.body.hidden'), true);
  assert.equal(run('sessionStorage.getItem("grad-operator")'), "new-session");
});

test("switching scenario or root retires a paused quote, but keeps the step evidence", async () => {
  for (const action of [
    'chooseScenario("over"); chooseScenario("normal")',
    'chooseScenario("model"); chooseScenario("normal")',
    'demoForm.elements.mode.value="DOMAIN_AUTHORITY"; demoForm.dispatchEvent(new Event("input"))',
  ]) {
    const {calls, run} = demoSession();
    await run('chooseScenario("normal"); runDemo("step")');
    await run('runDemo("step")');
    assert.equal(run("demo.next"), "order");
    run(action);
    assert.equal(run("demo.next || demo.quote"), undefined);
    assert.equal(run("viewed.execution.quote.quoteId"), "q1");
    assert.equal(run('$("demo-countdown").textContent'), "");
    await run('runDemo("step")');
    assert.deepEqual(calls.map(c => c.path), ["/api/tasks", "/api/demo/quote", "/api/tasks"]);
  }
});

test("an interrupted restart leaves the paused quote available only for review", async () => {
  const {calls, run} = demoSession();
  await run('chooseScenario("normal"); runDemo("step")');
  await run('runDemo("step")');
  assert.equal(run("demo.next"), "order");
  run(`
    const send = fetch;
    fetch = (path, init) => {
      const response = send(path, init);
      response.json = async () => { throw new Error("truncated"); };
      return response;
    };
    const restarting = runDemo("run").finally(() => fetch = send);
  `);
  assert.equal(run("demo.next || demo.quote"), undefined);
  assert.equal(run('$("demo-countdown").textContent'), "");
  await run("restarting");
  assert.equal(run('$("result-heading").textContent'), "委托未确认");
  assert.equal(run('demo.steps.at(-1).execution.quote.quoteId'), "q1");
  assert.equal(run('$("demo-step").textContent'), "逐步执行");
  await run('runDemo("step")');
  assert.deepEqual(calls.map(c => c.path), ["/api/tasks", "/api/demo/quote", "/api/tasks", "/api/tasks"]);
  assert.equal(new Set(calls.filter(c => c.path === "/api/tasks").map(c => c.id)).size, 3);
});

test("a later revocation has its own block, separate from the decision observation", () => {
  const { run } = demoSession();
  run(`
    viewed = {taskId:"t", decision:decisionFor("t", {grantId:"g", blockNumber:10})};
    taskDetails.set("t", {id:"t", grants:[grantFor("g","t")]});
    snapshot.events = [{kind:"grant", id:"g", block:11, status:"REVOKED"}];
    renderTrace();
  `);
  const ledger = run('$("ledger-status")');
  assert.match(ledger.textContent, /决策观测.*#10/);
  assert.match(ledger.textContent, /登记事件.*#11.*REVOKED/);
  run('delete viewed.decision.blockNumber; renderTrace()');
  assert.match(ledger.textContent, /决策观测区块未记录/);
});

test("an interrupted 2xx body cannot confirm a mutation or overwrite the last snapshot", async () => {
  const { run } = demoSession();
  run(`
    const previous = snapshot;
    refreshing = false;
    fetch = () => ({ok:true, json:async () => { throw new Error("truncated"); }});
  `);
  assert.equal(await run('mutate("/api/actors/B1/rotate", {}, {})'), false);
  assert.match(run('$("toast").textContent'), /truncated/);
  await run("refresh()");
  assert.equal(run("snapshot === previous"), true);
  assert.match(run('$("state-warning").textContent'), /truncated/);
});

test("a partial snapshot and a mismatched task leave the last usable data in place", async () => {
  const { run } = demoSession();
  run(`
    const previous = snapshot;
    refreshing = false;
    fetch = () => ({ok:true, json:async () => ({instance:{name:"test", ports:{}}, id:"other", exp:200})});
  `);
  await run("refresh()");
  assert.equal(run("snapshot === previous"), true);
  assert.equal(run('$("state-warning").hidden'), false);
  run('viewed = {taskId:"t"}; taskDetails.set("t", {id:"t", exp:150})');
  assert.equal((await run("refreshTaskDetails()")).length, 1);
  assert.equal(run('taskDetails.get("t").exp'), 150);
});

test("a root read outage preserves both trust rows until a fresh root arrives", async () => {
  const {run} = demoSession();
  await run(`
    refreshing = false;
    let keyVersion = 1;
    fetch = () => ({ok:true, json:async () => {
      const root = {did:"did:web:root",status:keyVersion ? "ACTIVE" : ""};
      return statePage({
        domains:[{...root,id:"T"}],
        actors:[{...root,name:"T",domain:"T",role:"root",keyVersion}],
        issues:keyVersion ? [] : ["domain","actor"].map(section => ({section,id:"T",code:"STATE_UNAVAILABLE"})),
      });
    }});
    refresh();
  `);
  await run("keyVersion = 0; refresh()");
  assert.deepEqual(run('$("state-warning").textContent').match(/T STATE_UNAVAILABLE/g), ["T STATE_UNAVAILABLE"]);
  assert.equal(run('snapshot.domains[0].status'), "ACTIVE");
  assert.equal(run('snapshot.actors[0].status'), "ACTIVE");
  assert.equal(run('snapshot.actors[0].keyVersion'), 1);
  await run("keyVersion = 2; refresh()");
  assert.equal(run('$("state-warning").hidden'), true);
  assert.equal(run('snapshot.actors[0].keyVersion'), 2);
});

test("a malformed activity cannot poison the snapshot, stream or next refresh", async () => {
  const { run } = demoSession();
  run(`
    refreshing = false;
    const previous = snapshot;
    const activity = {id:9, source:"CONSOLE", action:"task.create"};
    const incoming = statePage({activity:[activity]});
    fetch = () => ({ok:true, json:async () => incoming});
  `);
  await run("refresh()");
  assert.equal(run("snapshot === previous"), true);
  assert.equal(run('$("state-warning").hidden'), false);
  run('stream.dispatchEvent(Object.assign(new Event("activity"), {data:JSON.stringify(activity)}))');
  assert.equal(run("activities.has(9)"), false);
  run('activity.time = "2026-01-01T12:00:00Z"; incoming.events = [{id:"g", kind:"grant", block:7, observedUnixNs:"broken"}]');
  await run("refresh()");
  assert.equal(run("snapshot === previous && !activities.has(9)"), true);
  run('incoming.events = [{kind:"root", id:"", status:"ACTIVE", block:5, observedUnixNs:1797151618344508000}]');
  await run("refresh()");
  assert.equal(run('$("state-warning").hidden'), true, run('$("state-warning").textContent'));
  assert.equal(run("snapshot === incoming && activities.has(9)"), true);
  run('snapshot.ordersBefore = "10"; fetch = () => ({ok:true, json:async () => ({orders:[null]})})');
  await run('turnHistory("orders", true)');
  assert.equal(run("historyPages.orders.previous.length"), 0);
  assert.equal(run("historyPages.orders.page"), undefined);
});

test("task summaries reject nested grants or invalid limits before publishing the snapshot", async () => {
  const { run } = demoSession();
  run(`
    refreshing = false;
    const previous = snapshot;
    const task = {id:"t", mode:"RESOURCE_PREAUTH", maxCents:80000};
    viewed = {taskId:"t", leafId:"g"};
    const incoming = statePage({tasks:[task]});
    fetch = path => ({ok:true, json:async () => path.startsWith("/api/state") ? incoming : {id:"t", exp:200}});
  `);
  for (const extra of ['{grants:[null]}', '{grants:[grantFor("g","t")]}', '{maxCents:"oops"}',
    '{maxCents:Number.MAX_SAFE_INTEGER + 1}']) {
    await run(`incoming.tasks = [{...task, ...${extra}}]; refresh()`);
    assert.equal(run("snapshot === previous"), true);
    assert.equal(run('$("state-warning").hidden'), false);
  }
  await run("incoming.tasks = [task]; refresh()");
  assert.equal(run("snapshot === incoming"), true);
  assert.equal(run('$("state-warning").hidden'), true);
});

test("demo amounts remain exact to the cent at the browser limit", async () => {
  const { calls, run } = demoSession();
  for (const [value, cents, label] of [
    ["90071992547409.90", 9007199254740990, "90,071,992,547,409.9 元"],
    ["90071992547409.91", 9007199254740991, "90,071,992,547,409.91 元"],
    ["1e-2", 1, "0.01 元"],
  ]) {
    await run(`demoForm.elements.maxYuan.value = "${value}"; createDemo()`);
    assert.equal(calls.at(-1).maxCents, cents);
    assert.equal(run(`yuan(${cents})`), label);
  }
  await assert.rejects(run('demoForm.elements.maxYuan.value = "90071992547409.92"; createDemo()'), /金额上限/);
  assert.equal(calls.length, 3);
});

test("an unavailable amount is identified without freezing other tasks", async () => {
  const { run } = demoSession();
  await run(`
    refreshing = false;
    page = "trust";
    const old = {id:"t", mode:"RESOURCE_PREAUTH"};
    const issue = {section:"maxCents", id:"t", code:"INVALID_SCHEMA"};
    const prior = {id:"t", exp:200, grants:[grantFor("g", "t")]};
    taskDetails.set("t", prior);
    let tasks = [old, {...old, id:"edge", maxCents:Number.MAX_SAFE_INTEGER}];
    fetch = path => path.startsWith("/api/state") ?
      {ok:true, json:async () => statePage({tasks, issues:[issue]})} :
      {ok:false, json:async () => ({code:"INVALID_SCHEMA"})};
    refresh();
  `);
  assert.match(run('$("state-warning").textContent'), /t 金额上限不可用/);
  assert.equal(run("snapshot.tasks[1].maxCents"), Number.MAX_SAFE_INTEGER);
  assert.equal(run('taskDetails.get("t") === prior'), true);
  await run('tasks = [{...old, id:"new", maxCents:100000}, ...tasks]; refresh()');
  assert.equal(run('snapshot.tasks[0].id'), "new");
  await run(`
    fetch = () => ({ok:true, json:async () => statePage({issues:[{section:"tasks", code:"STATE_UNAVAILABLE"}]})});
    refresh();
  `);
  assert.match(run('$("state-warning").textContent'), /t 金额上限不可用/);
  assert.equal(run('snapshot.tasks[0].id'), "new");
});

test("task details keep the last grant tree until every grant is usable", async () => {
  const { run } = demoSession();
  run(`
    viewed = {taskId:"t"};
    const grant = grantFor("g", "t");
    const prior = {id:"t", exp:150, grants:[grant]};
    taskDetails.set("t", prior);
    const reply = {id:"t", exp:200, grants:[null]};
    fetch = () => ({ok:true, json:async () => reply});
  `);
  for (const item of ["null", "{...grant, taskId:'other'}", "{...grant, rights:{}}",
    "{...grant, remainingDepth:-1}", "{...grant, remainingDepth:8}", "{...grant, remainingDepth:0.5}",
    "{...grant, revision:-1}", "{...grant, revision:0}", "{...grant, revision:Number.MAX_SAFE_INTEGER+1}",
    "{...grant, status:'UNKNOWN'}", "{...grant, sub:grant.iss}",
    "{...grant, rights:{...grant.rights, actions:['*']}}",
    "{...grant, rights:{...grant.rights, actions:['quote.read','quote.read']}}",
    "{...grant, rights:{...grant.rights, resources:['product.*']}}",
    "{...grant, rights:{...grant.rights, audiences:['C','C']}}",
    'grantFor("g","t","oops")', 'grantFor("g","t",null)', 'grantFor("g","t",0.5)',
    'grantFor("g","t",0)', 'grantFor("g","t",Number.MAX_SAFE_INTEGER + 1)']) {
    run(`reply.grants = [grantFor("parent","t"), ${item}]`);
    assert.equal((await run("refreshTaskDetails()")).length, 1, item);
    assert.equal(run('taskDetails.get("t") === prior'), true);
  }
  run("reply.grants = [{...grant, remainingDepth:7, revision:2}]");
  assert.equal((await run("refreshTaskDetails()")).length, 0);
  assert.equal(run('taskDetails.get("t") === reply'), true);
});

test("failed task navigation keeps the displayed page and retries without duplicate history", async () => {
  const { run } = demoSession();
  await run(`
    refreshing = false;
    let failure, requested;
    fetch = path => ({ok:true, json:async () => {
      requested = path.split("before=")[1];
      if (failure === "truncated") throw new Error("truncated");
      if (failure === "missing") return statePage({tasks:null});
      if (failure === "invalid") return statePage({tasks:[null]});
      if (failure === "cursor") return statePage({tasksBefore:42});
      if (failure === "unavailable") return statePage({issues:[{section:"tasks", code:"STATE_UNAVAILABLE"}]});
      return statePage({tasks:[{id:requested || "latest", mode:"RESOURCE_PREAUTH"}],
        tasksBefore:requested ? undefined : "20"});
    }});
    refresh();
  `);
  async function turn(direction, error = "") {
    run(`failure = "${error}"; $("tasks-${direction}").dispatchEvent(new Event("click"))`);
    await setImmediate();
    assert.equal(run('$("state-warning").hidden'), !error);
  }
  function checkPage(id) {
    assert.equal(run("snapshot.tasks[0].id"), id);
    assert.equal(run('$("tasks-newer").disabled'), id === "latest");
    assert.equal(run('$("tasks-older").disabled'), id === "20");
  }
  for (const failure of ["truncated", "missing", "invalid", "cursor", "unavailable"]) {
    await turn("older", failure);
    checkPage("latest");
    await run('failure = ""; refresh()');
    assert.equal(run("requested"), "");
    await turn("older");
    checkPage("20");
    await turn("newer", failure);
    checkPage("20");
    await run('failure = ""; refresh()');
    assert.equal(run("requested"), "20");
    await turn("newer");
    checkPage("latest");
  }
});

test("three-page navigation rejects invalid or non-decreasing int64 cursors in either direction", async () => {
  for (const [second, third] of [["23", "3"], ["9223372036854775807", "9223372036854775806"]]) {
    const { run } = demoSession();
    await run(`
      refreshing = false;
      const second = "${second}", third = "${third}";
      let invalid;
      fetch = path => ({ok:true, json:async () => {
        const before = path.split("before=")[1];
        return statePage({tasks:[{id:before || "latest", mode:"RESOURCE_PREAUTH"}],
          tasksBefore:invalid ?? (before === "" ? second : before === second ? third : undefined)});
      }});
      refresh();
    `);
    async function turn(direction, history, cursor) {
      run(`invalid = ${JSON.stringify(cursor)}; $("tasks-${direction}").dispatchEvent(new Event("click"))`);
      await setImmediate();
      assert.equal(run('$("state-warning").hidden'), cursor === undefined, cursor);
      assert.deepEqual([...run("taskCursors")], history);
      assert.equal(run("snapshot.tasks[0].id"), history.at(-1) || "latest");
    }
    for (const bad of [second, String(BigInt(second) + 1n), "0", "-1", "1.5", "3x", "9223372036854775808"]) {
      await turn("older", [""], bad);
    }
    await turn("older", ["", second]);
    await turn("newer", [""]);
    await turn("older", ["", second]);
    await turn("older", ["", second, third]);
    await turn("newer", ["", second, third], second);
    await turn("newer", ["", second]);
    await turn("older", ["", second, third]);
  }
});

test("incomplete success receipts never update demo state or authorize the next step", async () => {
  const { run } = demoSession();
  run(`
    chooseScenario("normal");
    demo = {taskId:"previous", actor:"B1", leafId:"old"};
    let response = {};
    fetch = () => ({ok:true, json:async () => response});
  `);
  assert.equal(await run('mutate("/api/tasks/t/risk", {risk:"NORMAL"}, {})'), false);
  run('response = {code:"ALLOW"}');
  await run('runDemo("run")');
  assert.equal(run("demo.taskId"), "previous");
  assert.equal(run("demo.leafId"), "old");
  assert.equal(run("!viewed.creating && viewed.registrationFailed"), true);
  assert.equal(run('$("flow-status").textContent'), "委托未确认");
  run('response = {quote:{quoteId:"q1", productId:"P1"}}');
  await assert.rejects(run('executeDemo("quote")'));
  assert.ok(!run("demo.quote"));
  assert.equal(run("receipts.size"), 0);
});

test("a malformed quote decision stops a one-click run before ordering and permits retry", async () => {
  const { calls, run } = demoSession();
  run(`
    chooseScenario("normal");
    const respond = fetch;
    let invalid = {verifiedDisclosures:"role"};
    fetch = async (path, init) => {
      if (path.startsWith("/api/state")) return {ok:true, json:async () => statePage()};
      if (path.startsWith("/api/tasks?")) return {ok:true, json:async () => ({id:demo.taskId, exp:200})};
      const response = await respond(path, init);
      if (path !== "/api/demo/quote") return response;
      const reply = await response.json();
      Object.assign(reply.decision, invalid);
      return {ok:true, json:async () => reply};
    };
  `);
  await run('runDemo("run")');
  assert.deepEqual(calls.map(c => c.path), ["/api/tasks", "/api/demo/quote"]);
  assert.equal(run("demo.next"), "quote");
  assert.equal(run("demo.quote"), undefined);
  assert.equal(run("receipts.size"), 0);
  assert.match(run('$("toast").textContent'), /回执不完整/);
  await run("refreshing = false; refresh()");
  assert.equal(run('$("state-warning").hidden'), true);
  for (const invalid of [
    '{verifiedDisclosures:[null]}', '{cryptoMillis:"2"}', '{createdAt:null}',
    '{stateMillis:-1}', '{cryptoMillis:-0.1}', '{transactionMillis:-1}',
  ]) {
    await run(`invalid = ${invalid}; runDemo("step")`);
    assert.equal(run("demo.next"), "quote");
    assert.equal(run("receipts.size"), 0);
  }
  await run('invalid = {}; runDemo("step")');
  assert.equal(run("demo.next"), "order");
  assert.equal(run("demo.quote.quoteId"), "q1");
  assert.equal(run("receipts.size"), 1);
  await run('runDemo("step")');
  assert.equal(run("demo.order.orderId"), "o1");
});

test("inconsistent quotes stop one-click ordering and cannot overwrite a valid quote", async () => {
  for (const corrupt of [
    r => delete r.decision.requestHash,
    r => delete r.decision.action,
    r => r.decision.action = "order.create",
    r => delete r.quote.quantity,
    r => r.quote.quantity = r.decision.business.quantity = 2,
    r => delete r.quote.actor,
    r => r.decision.actor = r.quote.actor = "did:web:other",
    r => r.order = {orderId:"unexpected"},
    r => r.quote.totalCents = -1,
    r => r.quote.totalCents = r.decision.business.total = 0,
    r => r.decision.business.total++,
    r => r.decision.business.product = "P2",
    r => r.decision.business.amount = 80000,
    r => r.quote.expiresAt = r.decision.createdAt,
  ]) {
    let invalid = true;
    const { run, calls } = demoSession(reply => { if (invalid && reply.quote) corrupt(reply); });
    await run('chooseScenario("normal"); runDemo("run")');
    assert.deepEqual(calls.map(c => c.path), ["/api/tasks", "/api/demo/quote"], String(corrupt));
    assert.equal(run("demo.next"), "quote");
    assert.equal(run("!demo.quote && receipts.size === 0"), true);
    invalid = false;
    await run('executeDemo("quote")');
    run('const saved = demo.quote');
    invalid = true;
    await assert.rejects(run('executeDemo("quote")'), /回执不完整/);
    assert.equal(run('demo.quote === saved && receipts.get("/api/demo/quote").quote === saved'), true);
  }
});

test("an inconsistent order receipt is ignored, while an audited refusal remains visible", async () => {
  let corrupt;
  const { run } = demoSession(reply => { if (reply.order) corrupt(reply); });
  await run('chooseScenario("normal"); demo = {taskId:"t", actor:"B1", leafId:"leaf"}; executeDemo("quote")');
  for (corrupt of [
    r => r.order.quoteId = "other",
    r => r.order.requestHash = "b".repeat(64),
    r => delete r.order.requestHash,
    r => delete r.decision.requestHash,
    r => r.order.requestHash = r.decision.requestHash = "",
    r => r.decision.action = "quote.read",
    r => r.decision.business.amount = r.decision.business.total = r.order.totalCents = 90000,
    r => r.decision.actor = r.order.actor = "did:web:other",
    r => r.quote = {quoteId:"unexpected"},
    r => r.decision.business.quantity++,
    r => delete r.order.createdAt,
  ]) {
    await assert.rejects(run('executeDemo("order")'), /回执不完整/, String(corrupt));
    assert.equal(run("demo.order"), null);
    assert.equal(run("receipts.size"), 1);
  }
  run(`fetch = () => ({ok:false, json:async () => ({
    decision:decisionFor("t", {decisionId:"deny", action:"order.create", allow:false, code:"ANCESTOR_INACTIVE", verifiedDisclosures:null})
  })})`);
  await assert.rejects(run('executeDemo("order")'), /ANCESTOR_INACTIVE/);
  assert.equal(run("viewed.decision.decisionId"), "deny");
});

test("a preset receiving HTTP 503 with an ALLOW decision but no order asks for audit", async () => {
  const {run, calls} = demoSession(reply => { delete reply.order; });
  await run(`
    const send = fetch;
    fetch = (path, init) => {
      const reply = send(path, init);
      return path === "/api/demo/order" ? {...reply, ok:false, status:503} : reply;
    };
    chooseScenario("normal");
    runDemo("run");
  `);
  assert.deepEqual(calls.map(c => c.path), ["/api/tasks", "/api/demo/quote", "/api/demo/order"]);
  assert.equal(run("demo.uncertain && !demo.order && !demo.next"), true);
  assert.equal(run("demo.quote.quoteId"), calls.at(-1).quoteId);
  assert.equal(run('$("result-heading").textContent'), "订单待核对");
  assert.match(run('$("toast").textContent'), /核对|审计/);
});

test("conflicting order hashes stay pending and advancing starts a new task", async () => {
  const {run,calls,tick} = demoSession(reply => {
    if (reply.order) reply.order.requestHash = "b".repeat(64);
  });
  await run('chooseScenario("normal"); runDemo("run")');
  assert.equal(run('$("result-heading").textContent'), "订单待核对");
  assert.equal(run("demo.uncertain && !demo.order && !viewed.decision && !demo.next"), true);
  assert.equal(run('receipts.has("/api/demo/order")'), false);
  tick(1);
  await run('runDemo("step")');
  assert.equal(calls.filter(op => op.path === "/api/demo/order").length, 1);
  assert.equal(calls.at(-1).path, "/api/tasks");
  assert.notEqual(calls[0].id, calls.at(-1).id);
});

for (const source of ["summary", "detail"]) {
  test(`a cancelled task in the ${source} stays visible alongside active grants and the original deadline`, async () => {
    const {run} = demoSession();
    await run(`
      refreshing = false;
      page = "trust";
      viewed = {taskId:"t", leafId:"g"};
      const summary = {id:"t", mode:"RESOURCE_PREAUTH", status:"ACTIVE", risk:"NORMAL"};
      const detail = {...summary, exp:200, grants:[grantFor("g","t")]};
      fetch = path => ({ok:true, json:async () => path.startsWith("/api/state")
        ? statePage({tasks:[{...summary}]}) : {...detail}});
      refresh();
    `);
    assert.equal(run('$("flow-status").textContent'), "1 跳 / 已登记");
    const deadline = run('$("task-validity").textContent');
    assert.match(deadline, /任务到期时间/);
    await run(`${source}.status = "CANCELLED"; refresh()`);
    assert.equal(run('$("tree-task").value'), "t");
    assert.match(run('$("tree-task").firstChild.text'), /任务已取消/);
    assert.match(run('$("risk-list").firstChild.firstChild.children[1].textContent'), /任务已取消/);
    assert.match(run('$("task-validity").textContent'), /任务已取消/);
    assert.ok(run('$("task-validity").textContent').includes(deadline));
    assert.equal(run('$("flow-status").textContent'), "1 跳 / 任务已取消");
    assert.equal(run('taskDetails.get("t").grants[0].status'), "ACTIVE");
  });
}

test("an active registration still shows its expired task window", () => {
  const { run } = demoSession();
  run('taskDetails.set("t", {status:"ACTIVE", exp:1}); renderGrantTree()');
  assert.match(run('$("task-validity").textContent'), /过期, 请新建任务/);
  run('taskDetails.clear(); renderGrantTree()');
  assert.equal(run('$("task-validity").textContent'), "");
});

test("an idle grant tree follows the selected task deadline", () => {
  const { run, tick, calls } = demoSession();
  run(`
    for (const [id, exp] of [["t",101], ["later",105]]) {
      taskDetails.set(id, {id, exp, grants:[{id:"leaf", status:"ACTIVE"}]});
    }
    renderGrantTree();
  `);
  const hint = run('$("task-validity")');
  assert.match(hint.textContent, /任务到期时间/);
  tick(1);
  assert.match(hint.textContent, /过期/);
  const picker = run('$("tree-task")');
  picker.value = "later";
  picker.dispatchEvent(new Event("change"));
  tick(3);
  assert.match(hint.textContent, /任务到期时间/);
  tick(1);
  assert.match(hint.textContent, /过期/);
  assert.deepEqual(calls, []);
});

test("local quote, selected evidence and countdown survive external activity, navigation and reconnect", async () => {
  const {run, tick} = demoSession();
  await run(`
    chooseScenario("normal");
    runDemo("step").then(() => runDemo("step"));
  `);
  run(`
    const selected = viewed, taskId = demo.taskId;
    const updates = [];
    setTimeout = (cb, ms) => updates.push([cb, ms]);
    refreshing = false;
    const external = decisionFor("another", {decisionId:"external",action:"order.create"});
    fetch = path => ({ok:true,json:async () => {
      if (path.startsWith("/api/state")) return statePage({decisions:[external]});
      if (path.startsWith("/api/tasks?")) return {id:decodeURIComponent(path.split("=")[1]),exp:200};
      return {available:false,missing:["LLM_MODEL"]};
    }});
    const activity = {id:2,source:"B-AGENT",action:"create_order",time:"2026-01-01T01:00:00Z"};
    for(let i=0;i<3;i++) stream.dispatchEvent(Object.assign(new Event("activity"), {data:JSON.stringify(activity)}));
    stream.dispatchEvent(new Event("error"));
  `);
  assert.equal(run('$("connection").dataset.connected'), "false");
  assert.equal(run('updates.length'), 1);
  assert.equal(run('updates[0][1]'), 200);
  run("updates.shift()[0]()");
  await setImmediate();
  assert.equal(run("snapshot.decisions[0].decisionId"), "external");
  assert.equal(run("viewed === selected && demo.taskId === taskId"), true);
  run(`
    showPage("trust"); showPage("audit");
    $("decisions").firstChild.children.at(-1).firstChild.dispatchEvent(new Event("click"));
    stream.dispatchEvent(new Event("open"));
  `);
  assert.equal(run("auditSelection.decision.decisionId"), "external");
  assert.equal(run("viewed === selected"), true);
  assert.equal(run('$("connection").dataset.connected'), "true");
  tick(7);
  run('showPage("demo")');
  assert.match(run('$("demo-countdown").textContent'), /23 秒/);
  assert.equal(run('$("audit").hidden && $("trust").hidden && !$("demo").hidden'), true);
  assert.equal(run('updates.length'), 1);
  run('updates.shift()[0]()');
  await setImmediate();
  assert.equal(run("agent.missing[0]"), "LLM_MODEL");
  run('window.dispatchEvent(new Event("pagehide")); scheduleRefresh()');
  assert.equal(run('stream.closed && stopped && updates.length === 0'), true);
});

async function startLocalRun(run, taskId = "current") {
  await run(`
    demo = {taskId:${JSON.stringify(taskId)},actor:"B1",scenario:"model",mode:"RESOURCE_PREAUTH",limit:100000,steps:[]};
    const active = {runId:"r1",taskId:demo.taskId,actor:"B1",status:"running",steps:[]};
    const response = run => ({available:true,model:"sample",nextRunId:"r2",run});
    applyAgent({available:true,nextRunId:active.runId});
    const originalFetch = fetch;
    fetch = path => {
      if (path !== "/api/demo/runs") throw new Error(path);
      return {ok:true,json:async()=>response(active)};
    };
    startAgent().finally(() => fetch = originalFetch);
  `);
  assert.equal(run('$("agent-cancel").disabled'), false);
}

test("older task and model replies cannot move the selected task or resurrect a cancelled run", async () => {
  const {run, tick} = demoSession();
  run(`
    const reply = body => ({ok:true,json:async()=>body});
    let finishTask, finishPoll;
    fetch = () => new Promise(done=>finishTask=done);
    const older = loadTask("current");
    fetch = () => reply({id:"current",exp:300});
  `);
  await run('loadTask("current")');
  await run('finishTask(reply({id:"current",exp:200})); older');
  assert.equal(run('taskDetails.get("current").exp'), 300);
  await startLocalRun(run);
  run(`
    const selected = viewed;
    let requests = 0;
    fetch = path => { requests++; return new Promise(done=>finishPoll=done); };
    const stale = refreshAgent();
  `);
  tick(1);
  assert.equal(run("requests"), 1);
  await run(`
    fetch = path => {
      if (path !== "/api/demo/runs/r1/cancel") throw new Error(path);
      return reply(response({...active,status:"cancelled"}));
    };
    controlAgent(true);
  `);
  await run('finishPoll(reply(response(active))); stale');
  assert.equal(run("demo.run.status"), "cancelled");
  assert.match(run('$("agent-progress").textContent'), /已取消/);
  run('applyAgent(response({...active,runId:"other",taskId:"other",status:"completed"}))');
  assert.equal(run('viewed === selected && demo.taskId === "current"'), true);
});

for (const [first, status] of [["cancel", "running"], ["poll", "running"], ["poll", "completed"]]) {
  test(`a cancelled purchase keeps its order when ${first} arrives first and the next run is ${status}`, async () => {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    run(`
      applyAgent(response({...active,steps:[quoted]}));
      const newer = {available:true,model:"sample",nextRunId:"r3",
        run:{...active,runId:"r2",taskId:"other",status:"${status}"}};
      const reply = body => ({ok:true,json:async()=>body});
      let finish;
      fetch = (path, init) => {
        if (path === "/api/demo/agent") return reply(newer);
        if (path === "/api/demo/runs/r1/cancel") return new Promise(done=>finish=done);
        return originalFetch(path,init);
      };
      const cancelling = controlAgent(true);
    `);
    if (first === "poll") {
      await run("refreshAgent()");
      assert.equal(run("demo.run.status"), "unknown");
    }
    await run('finish(reply(response({...active,status:"cancelled",steps:[quoted,ordered]}))); cancelling');
    if (first === "cancel") await run("refreshAgent()");
    assert.equal(run("demo.run.status"), "cancelled");
    assert.match(run('$("agent-progress").textContent'), /已取消/);
    assert.match(run('$("result-heading").textContent'), /800 元 成交/);
    assert.equal(run("demo.order.orderId"), "o");
    assert.equal(run('demo.steps.filter(s => s.tool === "create_order").length'), 1);
    run(`
      fetch = originalFetch;
      applyAgent(response({...active,status:"cancelled",steps:[quoted,ordered]}));
      applyAgent(response({...active,steps:[quoted,ordered]}));
    `);
    assert.equal(run("demo.run.status"), "cancelled");
    assert.equal(run('demo.steps.filter(s => s.tool === "create_order").length'), 1);
    assert.deepEqual([...run("[agent.run.runId, agent.run.status, agent.nextRunId]")], ["r2", status, "r3"]);
    assert.equal(run('$("demo-run").disabled'), status === "running");
    assert.equal(run('$("agent-cancel").hidden && $("agent-start").disabled'), true);
    await run("controlAgent(true)");
    await run("controlAgent(false)");
    assert.deepEqual(calls, []);
  });
}

for (const receipt of ["ordered", "deniedOrder"]) {
  test(`a late cancellation fills the original pending step with ${receipt} after another run takes over`, async () => {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    run(`
      const pending = {tool:"create_order",quoteId:"q",requestHash:ordered.requestHash};
      applyAgent(response({...active,steps:[quoted,pending]}));
      const original = viewed;
      applyAgent({available:true,nextRunId:"r3",run:{...active,runId:"r2",taskId:"other",status:"completed"}});
      const late = response({...active,status:"cancelled",steps:[quoted,${receipt}]});
      applyAgent(late, original.run);
      applyAgent(late, original.run);
    `);
    const retry = receipt === "deniedOrder";
    assert.equal(run('$("result-heading").textContent'), retry ? "下单被拒绝" : "800 元 成交");
    assert.doesNotMatch(run('$("result-detail").textContent'), /审计核对/);
    assert.equal(run("viewed === original && viewed.run.status === 'cancelled'"), true);
    assert.equal(run('demo.steps.filter(s => s.tool === "create_order").length'), 1);
    assert.deepEqual([...run("[agent.run.runId, agent.nextRunId]")], ["r2", "r3"]);
    assert.equal(run('$("agent-start").disabled'), !retry);
    await run("controlAgent(false)");
    assert.deepEqual(calls.map(c => [c.taskId,c.runId]), retry ? [["t","r3"]] : []);
  });
}

test("only the original intent can fill a pending step without moving the selected quote", async () => {
  const {run, calls} = modelSession();
  await startLocalRun(run, "t");
  run(`
    const pending = {tool:"create_order",quoteId:"q",requestHash:ordered.requestHash};
    applyAgent(response({...active,steps:[quoted,second,pending]}));
    const target = viewed;
    $("timeline").children[1].firstChild.dispatchEvent(new Event("click"));
    const selected = viewed;
    const finish = step => applyAgent(response({...active,status:"completed",steps:[quoted,second,step]}));
    finish({...deniedOrder,quoteId:"q2"});
    finish({...deniedOrder,requestHash:"c".repeat(64),execution:{decision:{
      ...deniedOrder.execution.decision,requestHash:"c".repeat(64)}}});
    finish({...ordered,execution:{decision:approved,order:{...order,totalCents:1}}});
  `);
  assert.equal(run("demo.uncertain && !target.execution"), true);
  await run("controlAgent(false)");
  assert.deepEqual(calls, []);
  run("finish(ordered); finish(pending); finish(deniedOrder)");
  assert.equal(run("viewed === selected && viewed.execution.quote === quote"), true);
  assert.equal(run("target.execution?.order === order && demo.order === order && !demo.uncertain"), true);
  assert.match(run('$("timeline").children[3].detail.textContent'), /成交/);
  assert.equal(run('$("agent-start").disabled'), true);
});

test("a terminal purchase overrides a preliminary refusal for the same request", async () => {
  const {run, calls} = modelSession();
  await startLocalRun(run, "t");
  run(`
    applyAgent(response({...active,steps:[quoted,deniedOrder]}));
    applyAgent(response({...active,status:"cancelled",steps:[quoted,ordered]}));
  `);
  assert.equal(run('$("result-heading").textContent'), "800 元 成交");
  assert.equal(run("demo.order === order && viewed.decision === approved"), true);
  await run("controlAgent(false)");
  assert.deepEqual(calls, []);
});

test("operator restrictions and missing model configuration leave the alternative controls explicit", () => {
  const {run} = demoSession(undefined, false);
  run(`
    renderInstance(snapshot.instance);
    applyAgent({available:false,missing:["LLM_API_KEY"]});
    chooseScenario("model");
  `);
  assert.match(run('$("read-only").textContent'), /只读/);
  assert.match(run('$("demo-hint").textContent'), /LLM_API_KEY/);
  assert.equal(run('$("demo-run").disabled'), true);
  run('chooseScenario("normal")');
  assert.equal(run('$("demo-run").disabled'), true);
  const writable = demoSession().run;
  writable('applyAgent({available:false,issue:"INVALID_ENDPOINT"}); chooseScenario("model")');
  assert.match(writable('$("demo-hint").textContent'), /LLM_BASE_URL/);
  assert.equal(writable('$("demo-run").disabled'), true);
  writable('chooseScenario("normal")');
  assert.equal(writable('$("demo-run").disabled'), false);
});

function modelSession() {
  const session = demoSession();
  session.run(`
    const actor = snapshot.actors[0].did;
    const quote = {taskId:"t",quoteId:"q",actor,productId:"P1",totalCents:80000,quantity:1,expiresAt:130};
    const order = {taskId:"t",orderId:"o",actor,totalCents:80000,quoteId:"q",requestHash:"b".repeat(64),createdAt:101};
    const facts = {total:80000,quantity:1,product:"P1",amount:0};
    const quoted = {tool:"request_quote",productId:"P1",code:"ALLOW",quoteId:"q",requestHash:"quote-hash",
      execution: {quote, decision:decisionFor("t",{actor,action:"quote.read",decisionId:"quote",requestHash:"quote-hash",business:facts})}};
    const second = {...quoted, productId:"P2", quoteId:"q2", requestHash:"hash2", execution:{
      quote:{...quote, quoteId:"q2", productId:"P2", totalCents:120000},
      decision:{...quoted.execution.decision, decisionId:"quote2", requestHash:"hash2",
        business:{...facts, product:"P2", total:120000}}
    }};
    const approved = decisionFor("t",{actor,action:"order.create",decisionId:"order",requestHash:order.requestHash,
      business:{...facts,amount:80000}});
    const ordered = {tool:"create_order",productId:"P1",code:"ALLOW",quoteId:"q",requestHash:order.requestHash,
      execution: {order,decision:approved}};
    const deniedOrder = {...ordered,code:"POLICY_DENIED",execution:{decision:{
      ...approved,decisionId:"denied",allow:false,code:"POLICY_DENIED",reason:"TASK_RISK_ELEVATED"}}};
    const present = (steps,status="completed",stage="")=>applyAgent({available:true,model:"sample",nextRunId:"r2",
      run:{taskId:"t",runId:"r",actor:"B1",steps,status,stage}});
  `);
  return session;
}

test("another tab's running purchase cannot become the local cancel target", async () => {
  const {run, calls} = demoSession();
  await run('chooseScenario("normal"); runDemo("step")');
  run(`
    const selected = viewed;
    const other = {runId:"other-run",taskId:"other-task",actor:"B1",status:"running",steps:[]};
    applyAgent({available:true,nextRunId:"next",run:other});
    $("agent-cancel").dispatchEvent(new Event("click"));
  `);
  await setImmediate();
  assert.deepEqual(calls.map(c => c.path), ["/api/tasks"]);
  assert.equal(run('viewed === selected && demo.taskId === selected.taskId'), true);
  assert.equal(run('$("agent-cancel").hidden && $("agent-cancel").disabled'), true);
  assert.match(run('$("demo-hint").textContent'), /其他.*运行中/);
  assert.equal(run('$("demo-run").disabled'), true);
  run('applyAgent({available:true,nextRunId:"next",run:{...other,status:"completed"}})');
  assert.equal(run('$("demo-run").disabled'), false);
  run('chooseScenario("model")');
  assert.equal(run('$("agent-start").disabled'), true);
  await run("startAgent()");
  assert.deepEqual(calls.map(c => c.path), ["/api/tasks"]);
});

test("restored runs stay read-only for both operator and observer pages", async () => {
  for (const writable of [true, false]) {
    const {run, calls} = demoSession(undefined, writable);
    run(`applyAgent({available:true,nextRunId:"next",
      run:{taskId:"t",runId:"prior",actor:"B1",steps:[],status:"completed"}})`);
    assert.equal(run('$("agent-start").disabled'), true);
    await run("controlAgent(false)");
    await run("startAgent()");
    assert.deepEqual(calls, []);
  }
});

test("a new operator page can follow an existing run but cannot cancel it", async () => {
  const {run, calls} = modelSession();
  run('present([quoted],"running")');
  assert.equal(run('demo.quote === quote && running()'), true);
  assert.equal(run('$("agent-cancel").hidden && $("agent-cancel").disabled'), true);
  await run("controlAgent(true)");
  assert.deepEqual(calls, []);
  run('present([quoted,ordered])');
  assert.equal(run('demo.order === order'), true);
});

test("cancellation requires the active task, run and buyer to match the selected purchase", async () => {
  for (const changed of ['{taskId:"other"}', '{runId:"other"}']) {
    const {run, calls} = demoSession();
    await startLocalRun(run);
    await run(`
      applyAgent({...agent,run:{...agent.run,...${changed}}});
      controlAgent(true);
    `);
    assert.deepEqual(calls, [], changed);
    assert.equal(run('$("agent-cancel").hidden'), true);
  }
});

test("only a successful status read can retire a missing run, without inventing a terminal result", async () => {
  for (const replacement of ['undefined', '{runId:"new",taskId:"t",actor:"B1",steps:[],status:"completed"}']) {
    const {run, calls} = modelSession();
    await run(`
      present([quoted],"running");
      const selected = viewed;
      fetch = async () => { throw new Error("offline"); };
      refreshAgent();
    `);
    assert.equal(run('running() && $("scenario-normal").disabled'), true);
    await run('fetch = () => ({ok:true,json:async()=>({available:true})}); refreshAgent()');
    assert.equal(run('running() && $("scenario-normal").disabled'), true);
    await run(`
      fetch = () => ({ok:true,json:async()=>({available:true,nextRunId:"fresh",run:${replacement}})});
      refreshAgent();
    `);
    assert.equal(run('running() || $("scenario-normal").disabled'), false);
    assert.equal(run('$("agent-cancel").hidden'), true);
    assert.match(run('$("agent-progress").textContent'), /终态未知.*审计/);
    assert.equal(run('viewed === selected && demo.quote === quote'), true);
    assert.match(run('$("result-heading").textContent'), /报价/);
    run('present([quoted],"running"); chooseScenario("normal")');
    assert.equal(run('scenario'), "normal");
    assert.deepEqual(calls, []);
  }
});

test("a delayed model status cannot switch a selected preset or create an order", async () => {
  const {run, calls} = modelSession();
  run('chooseScenario("normal"); present([quoted])');
  assert.equal(run('scenario'), "normal");
  assert.equal(run('demo'), undefined);
  assert.deepEqual(calls, []);
  await run('runDemo("step")');
  assert.equal(run('demo.scenario'), "normal");
  assert.deepEqual(calls.map(c=>c.path), ["/api/tasks"]);
});

test("the model starts only after explicit authorization and never chooses its own identity", async () => {
  const {run, calls} = demoSession();
  run(`
    applyAgent({available:true,model:"sample",nextRunId:"first"});
    demoForm.elements.maxYuan.value = "1300";
    demoForm.elements.mode.value = "DOMAIN_AUTHORITY";
    chooseScenario("over");
  `);
  assert.equal(run('demoForm.elements.maxYuan.value'), "1000");
  assert.equal(run('demoForm.elements.maxYuan.readOnly'), true);
  assert.match(run('demoForm.elements.goal.value'), /专业显示器/);
  run('chooseScenario("model")');
  assert.equal(run('demoForm.elements.maxYuan.value'), "1300");
  assert.equal(run('demoForm.elements.goal.readOnly'), false);
  assert.equal(run('$("demo-step").hidden'), true);
  assert.equal(run('demo'), undefined);
  assert.deepEqual(calls, []);
  run(`
    const previous = fetch;
    let posted;
    fetch = (path,init) => {
      if (path !== "/api/demo/runs") return previous(path,init);
      posted = JSON.parse(init.body);
      return {ok:true,json:async()=>({available:true,model:"sample",nextRunId:"second",
        run:{runId:posted.runId,actor:"B1",taskId:posted.taskId,status:"running",steps:[]}})};
    };
    demoForm.dispatchEvent(new Event("submit"));
  `);
  await setImmediate();
  assert.deepEqual(calls, [{path:"/api/tasks",id:run("demo.taskId"),mode:"DOMAIN_AUTHORITY",maxCents:130000}]);
  assert.deepEqual(JSON.parse(run("JSON.stringify(posted)")), {
    taskId:run("demo.taskId"), goal:"购买一台显示器", runId:"first",
  });
  assert.equal(run('running() && !$("agent-cancel").hidden'), true);
  assert.equal(run('demo.run.actor'), "B1");
  assert.throws(() => run('applyAgent({...agent,run:{...agent.run,actor:"B2"}})'), /运行状态不完整/);
});

test("a model task registered while another run starts waits for a manual start on the original terms", async () => {
  const {run, calls} = demoSession();
  await run(`
    applyAgent({available:true,model:"sample",nextRunId:"r1"});
    const send = fetch;
    let registered;
    fetch = (path,init) => {
      const reply = send(path,init);
      return path === "/api/tasks" ? new Promise(done=>registered=()=>done(reply)) : reply;
    };
    const creating = runDemo("run");
    const other = {runId:"r1",taskId:"other",actor:"B1",steps:[],status:"running"};
    applyAgent({available:true,model:"sample",nextRunId:"r2",run:other});
    registered();
    creating;
  `);
  assert.equal(run('$("agent-start").disabled && $("agent-cancel").hidden'), true);
  await run("controlAgent(false)");
  run('applyAgent({...agent,run:{...other,status:"completed"}})');
  assert.equal(run('$("agent-start").hidden || $("agent-start").disabled'), false);
  assert.match(run('["demo-hint","result-heading","result-detail"].map(id => $(id).textContent).join(" ")'), /未启动|待启动/);
  for (const [mode,limit] of [["DOMAIN_AUTHORITY","1000"],["RESOURCE_PREAUTH","1300"]]) {
    run(`demoForm.elements.mode.value="${mode}"; demoForm.elements.maxYuan.value="${limit}";
      demoForm.dispatchEvent(new Event("input"))`);
    assert.equal(run('$("agent-start").disabled'), true);
    await run("startAgent()");
  }
  run('demoForm.elements.maxYuan.value="1000"; demoForm.dispatchEvent(new Event("input"))');
  assert.deepEqual(calls.map(c => c.path), ["/api/tasks"]);
  await run("controlAgent(false)");
  assert.deepEqual(calls.map(c => c.path), ["/api/tasks", "/api/demo/runs"]);
  assert.equal(calls[1].taskId, calls[0].id);
  assert.equal(calls[1].runId, "r2");
  assert.equal(run('running() && !$("agent-cancel").disabled'), true);
});

for (const first of ["start", "poll"]) {
  for (const bought of [true, false]) {
    test(`a purchase ending ${bought ? "with" : "without"} an order survives when ${first} replies first`, async () => {
      const {run, calls} = modelSession();
      run(`
        demo = {taskId:"t",actor:"B1",scenario:"model",mode:"RESOURCE_PREAUTH",limit:100000,steps:[]};
        applyAgent({available:true,nextRunId:"r1"});
        const active = {runId:"r1",taskId:"t",actor:"B1",status:"running",steps:[]};
        const finished = {...active,status:"completed",steps:${bought ? "[quoted,ordered]" : "[quoted]"}};
        const reply = run => ({ok:true,json:async()=>({available:true,model:"sample",nextRunId:"r2",run})});
        const send = fetch;
        let finishStart, finishPoll;
        fetch = path => new Promise(done => {
          if (path === "/api/demo/runs") finishStart = () => done(reply(active));
          if (path === "/api/demo/agent") finishPoll = () => done(reply(finished));
        });
        const start = controlAgent(false);
        const poll = refreshAgent();
      `);
      if (first === "start") await run("finishStart(); start");
      await run("finishPoll(); poll");
      if (first === "poll") await run("finishStart(); start");
      assert.equal(run("demo.run.status"), "completed");
      assert.equal(run('running() || !$("agent-cancel").hidden'), false);
      assert.equal(run('$("result-heading").textContent'), bought ? "800 元 成交" : "模型未下单");
      run(`
        fetch = send;
        const other = {...active,runId:"r2",taskId:"other"};
        applyAgent({available:true,nextRunId:"r3",run:other});
      `);
      assert.equal(run('$("agent-cancel").hidden && $("agent-start").disabled'), true);
      run('applyAgent({...agent,run:{...other,status:"completed"}})');
      assert.equal(run("demo.run.status"), "completed");
      assert.equal(run('demo.steps.filter(s => s.tool === "create_order").length'), bought ? 1 : 0);
      assert.equal(run('$("agent-start").disabled'), bought);
      await run("controlAgent(false)");
      assert.deepEqual(calls.map(c => [c.path,c.taskId,c.runId]), bought ? [] : [["/api/demo/runs","t","r3"]]);
    });
  }
}

test("a stale poll for a different task or run cannot finish a new purchase", async () => {
  for (const other of ['taskId:"other"', 'runId:"other"']) {
    const {run} = modelSession();
    run(`
      let finish;
      fetch = () => new Promise(done => finish = done);
      const poll = refreshAgent();
    `);
    await startLocalRun(run, "t");
    await run(`
      finish({ok:true,json:async()=>({available:true,nextRunId:"r1",
        run:{...active,${other},status:"completed",steps:[quoted,ordered]}})});
      poll;
    `);
    assert.deepEqual([...run("[demo.run.status, demo.run.stepCount, agent.nextRunId]")], ["running", 0, "r2"]);
    assert.equal(run('$("agent-cancel").disabled'), false);
  }
});

test("a delayed start reply can only take the run ID B still offers or has accepted", async () => {
  for (const advanced of [false, true]) {
    const {run, calls} = demoSession();
    run(`
      applyAgent({available:true,nextRunId:"r1"});
      const send = fetch;
      let release;
      fetch = (path,init) => {
        const response = send(path,init);
        return path === "/api/demo/runs" ? new Promise(done=>release=()=>done(response)) : response;
      };
      const starting = runDemo("run");
    `);
    await setImmediate();
    await run(`
      const other = {runId:"${advanced ? "next-r1" : "previous"}",taskId:"other",actor:"B1",
        status:"${advanced ? "running" : "completed"}",steps:[]};
      applyAgent({available:true,nextRunId:"${advanced ? "r3" : "r1"}",run:other});
      release();
      starting;
    `);
    assert.deepEqual([...run("[agent.run.runId,agent.nextRunId]")], advanced ? ["next-r1","r3"] : ["r1","next-r1"]);
    assert.equal(run("demo.run.status"), advanced ? "unknown" : "running");
    assert.equal(run('$("agent-cancel").hidden'), advanced);
    assert.equal(run('$("agent-start").disabled'), true);
    if (advanced) {
      assert.match(run('$("agent-progress").textContent'), /终态未知/);
      await run("controlAgent(true)");
    }
    assert.deepEqual(calls.map(c=>c.path), ["/api/tasks","/api/demo/runs"]);
  }
});

test("running the model without configuration or a goal does not create a delegation", async () => {
  const {run, calls} = demoSession();
  await run('runDemo("run")');
  await run('applyAgent({available:true,model:"example",nextRunId:"id"}); demoForm.elements.goal.value = " "; runDemo("run")');
  assert.deepEqual(calls, []);
});

test("losing the local run before its order step blocks reuse but leaves audit and new tasks available", async () => {
  for (const replacement of ['undefined', '{...active,runId:"other",taskId:"other",status:"completed"}']) {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    run(`
      applyAgent(response({...active,steps:[quoted,second]}));
      snapshot.decisions = [approved];
      snapshot.orders = [order];
      applyAgent(response(${replacement}));
    `);
    assert.match(run('$("agent-progress").textContent'), /终态未知.*审计/);
    assert.equal(run("demo.quote === second.execution.quote && !demo.order"), true);
    assert.equal(run('$("agent-start").disabled'), true, replacement);
    await run("controlAgent(false)");
    await run("startAgent()");
    assert.deepEqual(calls, [], replacement);
    run('showPage("audit")');
    assert.equal(run('$("audit").hidden'), false);
    run('showPage("demo")');
    assert.equal(run('$("demo-run").disabled'), false);
    await run('runDemo("run")');
    assert.deepEqual(calls.map(c => c.path), ["/api/tasks", "/api/demo/runs"]);
    assert.notEqual(calls[0].id, "t");
    assert.equal(calls[1].taskId, calls[0].id);
  }
});

test("only a definite admission refusal or a recovered no-order result permits retry", async () => {
  const interrupted = '{ok:true,json:async()=>{throw new Error("interrupted")}}';
  const unavailable = '{ok:false,json:async()=>({code:"STATE_UNAVAILABLE",reason:"AGENT_UNAVAILABLE"})}';
  const busy = '{ok:false,json:async()=>({code:"STATE_CONFLICT",reason:"RUN_BUSY"})}';
  for (const [reply, next, retry] of [
    [interrupted, "undefined", false],
    [interrupted, "other", false],
    [interrupted, '{...active,taskId:"other"}', false],
    [unavailable, '{...active,runId:"other"}', false],
    [unavailable, "other", false],
    [unavailable, "completed", true],
    [busy, "other", true],
  ]) {
    const {run, calls} = demoSession();
    await run(`
      applyAgent({available:true,nextRunId:"r1"});
      const original = fetch;
      const response = ${reply};
      fetch = (path,init) => path === "/api/demo/runs" ? response : original(path,init);
      runDemo("run").finally(() => fetch = original);
    `);
    if (reply !== busy) {
      assert.equal(run('$("agent-start").disabled'), true);
      assert.match(run('$("result-detail").textContent'), /审计/);
    } else {
      assert.equal(run('$("result-heading").textContent'), "运行未受理");
    }
    run(`
      const completed = {runId:"r1",taskId:demo.taskId,actor:"B1",status:"completed",steps:[]};
      const active = {...completed,status:"running"};
      const other = {...completed,runId:"r2",taskId:"other"};
      applyAgent({available:true,nextRunId:"r3",run:${next}});
    `);
    assert.equal(run('$("agent-start").disabled'), !retry, next);
    assert.equal(run('$("agent-cancel").hidden'), true, next);
    await run("controlAgent(true)");
    await run("controlAgent(false)");
    assert.deepEqual(calls.map(c => c.path), retry ? ["/api/tasks", "/api/demo/runs"] : ["/api/tasks"]);
  }
});

test("a matching status read confirms a lost start reply and restores local cancellation", async () => {
  const {run} = demoSession();
  await run(`
    applyAgent({available:true,nextRunId:"r1"});
    const original = fetch;
    const paths = [];
    fetch = (path,init) => {
      if (path === "/api/tasks") return original(path,init);
      paths.push(path);
      if (path === "/api/demo/runs") return {ok:true,json:async()=>{throw new Error("interrupted")}};
      const status = path.endsWith("/cancel") ? "cancelled" : "running";
      return {ok:true,json:async()=>({available:true,nextRunId:"r2",
        run:{taskId:demo.taskId,runId:"r1",actor:"B1",steps:[],status}})};
    };
    runDemo("run");
  `);
  assert.equal(run('$("agent-cancel").hidden'), true);
  assert.equal(run('$("result-heading").textContent'), "运行受理未确认");
  await run("controlAgent(true)");
  await run("refreshAgent()");
  assert.equal(run('$("agent-cancel").hidden || $("agent-cancel").disabled'), false);
  assert.doesNotMatch(run('$("demo-hint").textContent'), /其他采购/);
  assert.equal(run('$("result-heading").textContent'), "运行已受理");
  await run("controlAgent(true)");
  assert.equal(run("demo.run.status"), "cancelled");
  assert.deepEqual([...run("paths")], ["/api/demo/runs", "/api/demo/agent", "/api/demo/runs/r1/cancel"]);
});

test("the local assignment can be retried after no order or a verified refusal", async () => {
  for (const tool of [null, "create_order", ""]) {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    if (tool !== null) {
      run(`
        applyAgent(response({...active,steps:[quoted,{...ordered,tool:"${tool}",code:"UNCONFIRMED",execution:null}]}));
        applyAgent(response(undefined));
      `);
      assert.equal(run('$("agent-start").disabled'), true);
      run('snapshot.decisions = [{...approved,allow:false,code:"POLICY_DENIED"}]; renderTrace()');
      assert.equal(run('$("result-heading").textContent'), "下单被拒绝");
    } else {
      run('applyAgent(response({...active,steps:[quoted],status:"completed"}))');
    }
    assert.equal(run('$("agent-start").disabled'), false);
    await run("controlAgent(false)");
    assert.deepEqual(calls.map(c => [c.path, c.taskId, c.runId]), [["/api/demo/runs", "t", "r2"]]);
  }
});

test("a model retry cannot silently use a different ceiling or root mode", () => {
  const {run} = modelSession();
  run(`
    present([quoted]);
    Object.assign(demo, {limit:100000,mode:"RESOURCE_PREAUTH"});
    renderDemoControls();
  `);
  assert.equal(run('$("agent-start").disabled'), false);
  run('demoForm.elements.maxYuan.value="1300"; demoForm.dispatchEvent(new Event("input"))');
  assert.equal(run('$("agent-start").hidden'), true);
  run('demoForm.elements.maxYuan.value="1000"; demoForm.elements.mode.value="DOMAIN_AUTHORITY"; demoForm.dispatchEvent(new Event("input"))');
  assert.equal(run('$("agent-start").hidden'), true);
  run('present([quoted,ordered]); demoForm.elements.mode.value="RESOURCE_PREAUTH"; demoForm.dispatchEvent(new Event("input"))');
  assert.equal(run('$("agent-start").hidden'), true);
});

test("inspecting an earlier run leaves live updates and cancellation bound to the current run", async () => {
  const {run} = modelSession();
  await run(`
    present([quoted]);
    Object.assign(demo, {limit:100000,mode:"RESOURCE_PREAUTH"});
    renderDemoControls();
    const current = {taskId:"t",runId:"r2",actor:"B1",steps:[],status:"running"};
    const response = run => ({available:true,nextRunId:"r3",run});
    const posted = [];
    fetch = path => {
      posted.push(path);
      return {ok:true,json:async()=>response(path.endsWith("/cancel") ? {...current,status:"cancelled"} : current)};
    };
    controlAgent(false);
  `);
  run(`
    $("timeline").children[1].firstChild.dispatchEvent(new Event("click"));
    current.steps.push({tool:"list_catalog",code:"ALLOW"});
    applyAgent(response(current));
  `);
  assert.equal(run('viewed.decision?.decisionId'), "quote");
  assert.equal(run('$("agent-progress").textContent'), "B1 / 已结束");
  assert.equal(run('$("agent-cancel").hidden'), false);
  await run('controlAgent(true)');
  assert.equal(run("posted.at(-1)"), "/api/demo/runs/r2/cancel");
  assert.equal(run('$("result-heading").textContent'), "模型未下单");
  run('$("timeline").children.at(-1).firstChild.dispatchEvent(new Event("click"))');
  assert.equal(run('$("agent-progress").textContent'), "B1 / 已取消");
});

test("a restored run uses only its own quote and never borrows an unrelated grant", () => {
  for (const grantId of ["old", ""]) {
    const {run} = modelSession();
    run(`
      quoted.execution.decision.grantId = "${grantId}";
      present([quoted],"running");
      Object.assign(demo,{leafId:"new",limit:90000});
      taskDetails.set("t",{grants:[grantFor("new","t")]});
      present([quoted,{...ordered,code:"UNCONFIRMED",execution:null}]);
    `);
    assert.equal(run("viewed.leafId || ''"), grantId);
    assert.equal(run("viewed.limit"), undefined);
    assert.equal(run('$("flow-status").textContent'), "等待路径");
  }
});

test("model stopping, tool rejection and early denial preserve the distinction between caller and verified actor", () => {
  const {run} = modelSession();
  run('present([quoted])');
  assert.equal(run('$("result-heading").textContent'), "模型未下单");
  assert.equal(run('demo.order'), undefined);
  assert.equal(run('viewed.decision.decisionId'), "quote");
  const rejected = modelSession().run;
  rejected('present([{tool:"create_order",code:"TOOL_REJECTED"}])');
  assert.equal(rejected('$("result-heading").textContent'), "工具拒绝调用");
  assert.equal(rejected('viewed.decision'), undefined);
  const early = modelSession().run;
  early(`
    const decision = decisionFor("t",{decisionId:"early",action:"order.create",allow:false,code:"ANCESTOR_INACTIVE",
      reason:"REVOKED",failedObject:"parent",actor:"",verifiedDisclosures:null,cryptoMillis:0});
    present([quoted,{...ordered,code:decision.code,execution:{decision}}]);
  `);
  assert.equal(early('$("result-heading").textContent'), "下单被拒绝");
  assert.match(early('$("result-code").textContent'), /ANCESTOR_INACTIVE.*REVOKED.*parent/);
  assert.equal(early("viewed.actor"), "B1");
  assert.equal(early("viewed.decision.actor"), "");
  assert.equal(early('$("evidence-body").firstChild.children.some(n=>n.textContent==="未完成身份验证")'), true);
});

test("only a bound buyer refusal or an early gateway refusal permits a model retry", async () => {
  for (const [change, retry] of [
    ["", true],
    ["delete d.requestHash", false],
    ['d.requestHash = ""', false],
    ['d.requestHash = "c".repeat(64)', false],
    ["delete deniedOrder.requestHash", false],
    ["delete deniedOrder.requestHash; delete d.requestHash", false],
    ['d.actor = ""; delete d.requestHash', false],
    [`deniedOrder.code = d.code = "ANCESTOR_INACTIVE";
      d.actor = ""; delete d.requestHash; delete d.business; d.verifiedDisclosures = null; d.reason = "REVOKED"`, true],
  ]) {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    run(`
      const d = deniedOrder.execution.decision;
      ${change};
      applyAgent(response({...active,status:"completed",steps:[quoted,deniedOrder]}));
    `);
    assert.equal(run('$("result-heading").textContent'), retry ? "下单被拒绝" : "订单待核对", change);
    assert.equal(run('$("agent-start").disabled'), !retry, change);
    await run("controlAgent(false)");
    assert.deepEqual(calls.map(c => [c.taskId,c.runId]), retry ? [["t","r2"]] : [], change);
  }
});

test("neither a direct nor an audit refusal can release an order without a known quote and wallet digest", async () => {
  for (const change of [
    "delete deniedOrder.quoteId", 'deniedOrder.quoteId = "unknown"',
    'deniedOrder.requestHash = deniedOrder.execution.decision.requestHash = "abc"',
  ]) {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    run(`
      ${change};
      applyAgent(response({...active,status:"completed",steps:[quoted,deniedOrder]}));
      snapshot.decisions = [deniedOrder.execution.decision];
      renderTrace();
    `);
    assert.equal(run('$("result-heading").textContent'), "订单待核对", change);
    assert.equal(run('$("agent-start").disabled'), true, change);
    await run("controlAgent(false)");
    assert.deepEqual(calls, [], change);
  }
});

test("a confirmed order survives model failure, duplicates and later requests outside the tool scope", () => {
  const {run} = modelSession();
  run(`
    present([quoted],"running");
    present([quoted,ordered],"running");
    present([quoted,ordered,{tool:"create_order",code:"TOOL_REJECTED"}],"failed","model");
  `);
  assert.match(run('$("result-heading").textContent'), /800 元 成交/);
  assert.match(run('$("agent-progress").textContent'), /运行失败.*模型服务/);
  assert.equal(run('demo.steps.filter(s => s.execution?.order).length'), 1);
  assert.equal(run("receipts.size"), 2);
  run('$("timeline").children[1].firstChild.dispatchEvent(new Event("click"))');
  assert.equal(run('viewed.decision.decisionId'), "quote");
  assert.equal(run('$("demo-evidence").open'), true);
  assert.equal(run("demo.order.orderId"), "o");
});

test("tools after an order remain inspectable without replacing the order outcome", () => {
  for (const confirmed of [true, false]) {
    const {run} = modelSession();
    run(`
      const purchase = ${confirmed} ? ordered : {...ordered,code:"UNCONFIRMED",execution:null};
      present([quoted,purchase,{tool:"request_quote",code:"TOOL_REJECTED"},{tool:"list_catalog",code:"ALLOW"}]);
    `);
    assert.equal(run('viewed.tool'), "create_order");
    assert.equal(run('$("result-heading").textContent'), confirmed ? "800 元 成交" : "订单待核对");
    run('$("timeline").children[3].firstChild.dispatchEvent(new Event("click"))');
    assert.equal(run('$("result-heading").textContent'), "工具拒绝调用");
    assert.equal(run('demo.steps.at(-1).tool'), "list_catalog");
  }
});

test("an incomplete model order stays pending and the task cannot be retried", async () => {
  for (const change of [
    'delete order.requestHash', 'delete approved.requestHash', 'order.requestHash = "other"',
    'ordered.requestHash = "other"', 'delete ordered.execution',
  ]) {
    const {run, calls} = modelSession();
    run(`
      present([quoted],"running");
      Object.assign(demo, {limit:100000,mode:"RESOURCE_PREAUTH"});
      ${change};
      present([quoted,ordered]);
    `);
    assert.equal(run('$("result-heading").textContent'), "订单待核对", change);
    assert.equal(run("demo.quote === quote && !demo.order && demo.uncertain && !running()"), true);
    assert.equal(run('$("agent-start").disabled'), true);
    await run("controlAgent(false)");
    assert.deepEqual(calls, []);
  }
});

test("only a local failure without submission evidence permits retry without audit", async () => {
  for (const code of ["TOOL_REJECTED", "STATE_UNAVAILABLE"]) {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    run(`
      const local = {tool:"create_order",code:"${code}"};
      applyAgent(response({...active,steps:[quoted,local],status:"failed",stage:"tools"}));
    `);
    assert.equal(run('$("agent-start").disabled'), false);
    await run("controlAgent(false)");
    assert.deepEqual(calls.map(c => c.runId), ["r2"]);
  }
});

test("a submitted order without a reliable result code blocks retry until audit confirms refusal", async () => {
  for (const change of ['delete ordered.code', 'ordered.code = ""', 'ordered.code = "STATE_UNAVAILABLE"']) {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    run(`
      delete ordered.execution;
      ordered.requestHash = "a".repeat(64);
      ${change};
      applyAgent(response({...active,steps:[quoted,second,ordered],status:"failed",stage:"tools"}));
    `);
    assert.equal(run('$("result-heading").textContent'), "订单待核对", change);
    assert.equal(run("demo.attemptedQuote === quote && viewed.requestHash === ordered.requestHash"), true);
    assert.equal(run('$("agent-start").disabled'), true);
    await run("controlAgent(false)");
    await run("startAgent()");
    assert.deepEqual(calls, []);
    run(`
      snapshot.decisions = [{...approved,allow:false,code:"POLICY_DENIED",requestHash:ordered.requestHash}];
      renderTrace();
    `);
    assert.equal(run('$("result-heading").textContent'), "下单被拒绝");
    await run("controlAgent(false)");
    assert.deepEqual(calls.map(c => [c.path, c.taskId, c.runId]), [["/api/demo/runs", "t", "r2"]]);
  }
});

test("a missing tool name cannot turn a pending order into a retryable purchase", async () => {
  for (const [tool, code] of [
    [undefined, "UNCONFIRMED"], ["", "UNCONFIRMED"], [undefined, undefined], ["unknown", "STATE_UNAVAILABLE"],
  ]) {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    const pending = JSON.stringify({tool, code, quoteId:"q", requestHash:"a".repeat(64)});
    run(`
      const pending = ${pending};
      approved.requestHash = order.requestHash = pending.requestHash;
      applyAgent(response({...active,steps:[quoted,second,pending],status:"failed",stage:"tools"}));
    `);
    assert.equal(run('$("result-heading").textContent'), "订单待核对", pending);
    assert.equal(run('$("agent-start").disabled'), true, pending);
    assert.equal(run("demo.attemptedQuote === quote && viewed.requestHash === pending.requestHash"), true);
    await run("controlAgent(false)");
    await run("startAgent()");
    assert.deepEqual(calls, []);
    run("snapshot.decisions = [approved]; snapshot.orders = [order]; renderTrace()");
    assert.equal(run('$("result-heading").textContent'), "800 元 成交");
    await run("startAgent()");
    assert.deepEqual(calls, []);
  }
});

test("audit settles the submitted quote even when a later quote was available", async () => {
  for (const allowed of [true, false]) {
    const {run, calls} = modelSession();
    run(`
      present([quoted,second],"running");
      Object.assign(demo, {limit:100000,mode:"RESOURCE_PREAUTH"});
      present([quoted,second,{...ordered,code:"UNCONFIRMED",execution:null}],"failed","tools");
    `);
    assert.equal(run('$("agent-start").disabled'), true);
    run(`
      snapshot.decisions = [${allowed} ? approved : {...approved,allow:false,code:"POLICY_DENIED"}];
      snapshot.orders = ${allowed} ? [order] : [];
      renderTrace();
    `);
    assert.equal(run('$("result-heading").textContent'), allowed ? "800 元 成交" : "下单被拒绝");
    assert.equal(run("demo.uncertain"), false);
    if (allowed) {
      await run("controlAgent(false)");
      assert.deepEqual(calls, []);
      assert.equal(run("demo.order.quoteId"), "q");
      assert.equal(run('$("agent-start").hidden'), true);
    } else {
      assert.equal(run('$("agent-start").disabled'), false);
    }
  }
});

test("audit gives a matching purchase priority over a refusal in either order", async () => {
  for (const decisions of ["[denied,approved]", "[approved,denied]"]) {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    run(`
      const denied = {...approved,decisionId:"denied",allow:false,code:"POLICY_DENIED"};
      applyAgent(response({...active,status:"completed",steps:[quoted,{...ordered,code:"UNCONFIRMED",execution:null}]}));
      snapshot.decisions = ${decisions};
      snapshot.orders = [order];
      renderTrace();
    `);
    assert.equal(run('$("result-heading").textContent'), "800 元 成交");
    assert.equal(run('viewed.decision === approved && demo.order === order'), true);
    assert.equal(run('$("agent-start").disabled'), true);
    await run("controlAgent(false)");
    assert.deepEqual(calls, []);
  }
});

test("partial purchase evidence blocks a conflicting refusal until the other audit page arrives", async () => {
  for (const first of ["decisions", "orders"]) {
    const {run, calls} = modelSession();
    await startLocalRun(run, "t");
    run(`
      const denied = {...approved,decisionId:"denied",allow:false,code:"POLICY_DENIED"};
      const pending = {...ordered,code:"UNCONFIRMED",execution:null};
      applyAgent(response({...active,status:"completed",steps:[quoted,pending]}));
      snapshot.decisions = [denied];
      snapshot.decisionsBefore = snapshot.ordersBefore = "41";
      renderTrace();
      const pages = {decisions:[approved],orders:[order]};
      fetch = (path,init) => path.startsWith("/api/history/")
        ? {ok:true,json:async()=>({[section]:pages[section]})} : originalFetch(path,init);
      let section = "${first}";
    `);
    assert.equal(run('$("agent-start").disabled'), false);
    await run("turnHistory(section,true)");
    assert.equal(run('$("result-heading").textContent'), "订单待核对");
    await run("turnHistory(section,false)");
    assert.equal(run('$("agent-start").disabled'), true);
    await run("startAgent()");
    assert.deepEqual(calls, []);
    await run('section = section === "orders" ? "decisions" : "orders"; turnHistory(section,true)');
    assert.equal(run('$("result-heading").textContent'), "800 元 成交");
    assert.equal(run("demo.order === order && viewed.code === 'UNCONFIRMED'"), true);
    await run("controlAgent(false)");
    assert.deepEqual(calls, []);
  }
});

test("unknown purchase result requires matching order, buyer and signed request in C audit", () => {
  const {run, calls} = modelSession();
  run(`
    present([quoted,{...ordered,code:"UNCONFIRMED",execution:null}]);
    snapshot.decisions=[approved];
    snapshot.orders=[{...order,quoteId:"different"},{...order,requestHash:"unrelated"},{...order,actor:"B2"}];
    renderTrace();
  `);
  assert.equal(run('$("result-heading").textContent'), "订单待核对");
  assert.equal(run('$("agent-start").disabled'), true);
  assert.equal(run("demo.order"), undefined);
  run('snapshot.orders.push(order); renderTrace()');
  assert.match(run('$("result-heading").textContent'), /成交/);
  assert.match(run('$("result-detail").textContent'), /审计核对/);
  assert.equal(run('viewed.code'), "UNCONFIRMED");
  run(`
    snapshot.decisions = Array.from({length:40},(_,i)=>decisionFor("other-"+i,{decisionId:"new-"+i}));
    snapshot.orders = [];
    renderTrace();
  `);
  assert.equal(run('$("result-heading").textContent'), "800 元 成交");
  assert.equal(run('$("result-code").textContent'), "o");
  assert.equal(run('$("evidence-body").firstChild.children.some(n=>n.textContent==="o")'), true);
  assert.match(run('$("timeline").children[2].firstChild.children[1].children[1].textContent'), /成交/);
  assert.deepEqual(calls, []);
});

test("audit paging reconciles an unselected order without moving the selection or retrying", async () => {
  for (const allowed of [true, false]) {
    const {run} = modelSession();
    await run(`
      present([quoted,{...ordered,code:"UNCONFIRMED",execution:null}]);
      const timeline = $("timeline").children;
      timeline[1].firstChild.dispatchEvent(new Event("click"));
      const selected = viewed;
      const decision = ${allowed} ? approved : {...approved,allow:false,code:"POLICY_DENIED",reason:"TASK_RISK_ELEVATED"};
      snapshot.decisionsBefore = snapshot.ordersBefore = "41";
      const requests = [];
      fetch = (path, init) => {
        requests.push(init.method || "GET");
        return {ok:true,json:async()=>path.startsWith("/api/history/decisions") ? {decisions:[decision]} : {orders:[order]}};
      };
      turnHistory("decisions",true);
    `);
    if (allowed) {
      assert.match(run("demo.steps[2].detail"), /待核对/);
      await run('turnHistory("orders",true)');
      await run('turnHistory("orders",false)');
    }
    await run('turnHistory("decisions",false)');
    assert.equal(run("viewed === selected && viewed.decision.decisionId === 'quote'"), true);
    assert.match(run('timeline[2].firstChild.children[1].children[1].textContent'), allowed ? /成交/ : /拒绝/);
    run('timeline[2].firstChild.dispatchEvent(new Event("click"))');
    assert.equal(run('$("result-heading").textContent'), allowed ? "800 元 成交" : "下单被拒绝");
    assert.match(run('$("result-code").textContent'), allowed ? /^o$/ : /POLICY_DENIED.*TASK_RISK_ELEVATED/);
    assert.equal(run("viewed.code"), "UNCONFIRMED");
    assert.equal(run("requests.every(method=>method==='GET')"), true);
  }
});

test("audit confirmation must agree with the original quote even when both audit totals match", () => {
  const {run} = modelSession();
  run(`
    present([quoted,{...ordered,code:"UNCONFIRMED",execution:null}]);
    snapshot.decisions=[{...approved,business:{...approved.business,total:90000,amount:90000}}];
    snapshot.orders=[{...order,totalCents:90000}];
    renderTrace();
  `);
  assert.equal(run('$("result-heading").textContent'), "订单待核对");
  assert.equal(run('$("agent-start").disabled'), true);
});

function presetSession() {
  const session = demoSession();
  session.run(`
    const operations = [];
    const quotes = new Map();
    const reply = (body, ok=true) => ({ok,json:async()=>body});
    const did = name => "did:web:buyer:subjects:" + name;
    for (const name of ["A1","A0","B0","C0"]) snapshot.actors.push({name,did:did(name)});
    let task, sendEvent = true, refuseOld = true;
    fetch = (path, init) => {
      if (path.startsWith("/api/tasks?")) return reply(task);
      const body = JSON.parse(init.body);
      operations.push({path,...body});
      if (path === "/api/tasks") {
        const first = body.mode === "RESOURCE_PREAUTH" ? "C0" : "A0";
        const labels = [first,"A1","B0","B1"];
        task = {id:body.id, exp:1000, mode:body.mode, risk:"NORMAL",
          grants:labels.slice(1).map((name,i) => ({
            ...grantFor(body.id+"-"+i,body.id,body.maxCents),iss:did(labels[i]),sub:did(name),
            parentId:i ? body.id+"-"+(i-1) : undefined
          }))};
        taskDetails.set(body.id,task);
        return reply({code:"ALLOW", grantId:task.grants.at(-1).id});
      }
      const parent = task.grants[1];
      if (path.endsWith("/status")) {
        parent.status = "REVOKED";
        if (sendEvent) snapshot.events.push({kind:"grant",status:"REVOKED",id:parent.id,txId:"tx-"+task.id,block:7});
        return reply({code:"ALLOW"});
      }
      const isQuote = path === "/api/demo/quote";
      const actor = did("B1");
      const id = "q"+operations.length;
      const requestHash = "h"+operations.length;
      const product = isQuote ? body.productId : quotes.get(body.quoteId).productId;
      const total = product === "P1" ? 80000 : 120000;
      const business = {product,quantity:1,total,amount:isQuote ? 0 : total};
      const decision = decisionFor(task.id,{actor,action:isQuote?"quote.read":"order.create",
        decisionId:"d"+operations.length,requestHash,business});
      const common = {taskId:task.id,actor,totalCents:total};
      if (isQuote) {
        const quote = {...common,quoteId:id,productId:product,quantity:1,expiresAt:Math.floor(Date.now()/1000)+30};
        quotes.set(id,quote);
        return reply({decision,quote});
      }
      if (parent.status === "REVOKED") {
        if (!refuseOld) return reply({code:"STATE_UNAVAILABLE"},false);
        return reply({decision:{...decision,actor:"",requestHash:"",business:null,verifiedDisclosures:null,cryptoMillis:0,
          allow:false,code:"ANCESTOR_INACTIVE",failedObject:parent.id,reason:"REVOKED"}},false);
      }
      if (total > task.grants[0].rights.constraints["business.amount"].max)
        return reply({decision:{...decision,allow:false,code:"POLICY_DENIED",reason:"AMOUNT_LIMIT_EXCEEDED"}},false);
      return reply({decision,order:{...common,orderId:"o"+operations.length,quoteId:body.quoteId,requestHash,createdAt:100}});
    };
  `);
  return session;
}

test("a preset selected before the catalog arrives orders only its advertised product", async () => {
  for (const name of ["over", "normal"]) {
    const {run} = presetSession();
    run('snapshot = undefined; renderCatalog([]); chooseScenario("' + name + '")');
    assert.equal(run("selectedProduct()"), "");
    assert.equal(run('$("demo-run").disabled'), true);
    run('snapshot = statePage(); if (scenario === "normal") snapshot.catalog.reverse(); renderCatalog(snapshot.catalog)');
    const target = name === "over" ? "P2" : "P1";
    assert.match(run('$("demo-hint").textContent'), new RegExp(target));
    assert.equal(run("selectedProduct()"), target);
    await run('runDemo("run")');
    assert.equal(run("operations[1].productId"), target);
    assert.equal(run("viewed.decision.code"), name === "over" ? "POLICY_DENIED" : "ALLOW");
  }
});

test("a missing preset product blocks both actions until it reappears", async () => {
  const {run} = presetSession();
  run('chooseScenario("over"); snapshot.catalog.pop(); renderCatalog(snapshot.catalog)');
  assert.equal(run("selectedProduct()"), "");
  assert.match(run('$("demo-hint").textContent'), /缺少 P2/);
  assert.equal(run('$("demo-run").disabled && $("demo-step").disabled'), true);
  await run('runDemo("run")');
  await run('runDemo("step")');
  assert.equal(run("operations.length"), 0);
  run('snapshot = statePage(); renderCatalog(snapshot.catalog)');
  assert.equal(run("selectedProduct()"), "P2");
  assert.equal(run('$("demo-run").disabled'), false);

});

test("normal and over-budget presets have independent history, fixed amounts and actual root paths", async () => {
  const {run} = presetSession();
  await run('chooseScenario("normal"); runDemo("run")');
  assert.equal(run("demo.order.totalCents"), 80000);
  assert.equal(run('$("grant-path").children[1].textContent'), "C0");
  run('const firstQuote = demo.quote.quoteId, firstOrder = demo.order.orderId');
  await run('chooseScenario("over"); demoForm.elements.mode.value="DOMAIN_AUTHORITY"; runDemo("step")');
  assert.equal(run("demo.next"), "quote");
  assert.equal(run('$("grant-path").children[1].textContent'), "A0");
  await run('runDemo("step")');
  assert.equal(run("demo.quote.totalCents"), 120000);
  await run('runDemo("step")');
  assert.equal(run("demo.order"), null);
  assert.equal(run("viewed.decision.reason"), "AMOUNT_LIMIT_EXCEEDED");
  assert.match(run('$("result-code").textContent'), /POLICY_DENIED/);
  assert.equal(run('operations[0].id !== operations[3].id && firstQuote !== demo.quote.quoteId'), true);
  for (const index of [0, 3]) {
    assert.equal(run("operations[" + index + "].maxCents"), 100000);
    assert.deepEqual([...run("Object.keys(operations[" + index + "])")].sort(), ["id","maxCents","mode","path"]);
    assert.deepEqual([...run("Object.keys(operations[" + (index + 1) + "])")].sort(), ["path","productId","taskId"]);
    assert.deepEqual([...run("Object.keys(operations[" + (index + 2) + "])")].sort(), ["path","quoteId","taskId"]);
  }
  await run('chooseScenario("normal"); runDemo("run")');
  assert.equal(run("new Set([operations[0].id,operations[3].id,demo.taskId]).size"), 3);
  assert.equal(run('receipts.get("d3").order.orderId === firstOrder'), true);
});

test("revocation requires C to observe the parent change before B1 submits its original quote", async () => {
  const {run} = presetSession();
  await run('chooseScenario("revoke"); runDemo("run")');
  assert.equal(run("operations[3].quoteId"), "q2");
  assert.equal(run("operations[2].path"), "/api/grants/" + run("task.grants[1].id") + "/status");
  assert.equal(run("demo.steps[3].events[0].id"), run("task.grants[1].id"));
  assert.equal(run("demo.steps[4].decision.code"), "ANCESTOR_INACTIVE");
  assert.equal(run("demo.steps[4].decision.reason"), "REVOKED");
  assert.equal(run("operations.length"), 4);
  assert.equal(run("demo.order"), null);
});

test("irrelevant, stale or unavailable registry events and missing denials cannot manufacture revocation", async () => {
  const {run} = presetSession();
  run(`
    const event = {kind:"grant",status:"REVOKED",id:"parent",txId:"tx",block:8};
    const change = {parentId:"parent",prior:new Set(["old"])};
    snapshot.events=[{...event,id:"unrelated"},{...event,status:"SUSPENDED"},{...event,txId:"old"},{...event,txId:""}];
  `);
  assert.equal(run("observedChange(change)"), undefined);
  assert.equal(run('snapshot.events=[event]; snapshot.issues=[{section:"events"}]; observedChange(change)'), undefined);
  assert.equal(run('snapshot.issues=[]; observedChange(change) === event'), true);
  const lost = presetSession().run;
  await lost('chooseScenario("revoke"); refuseOld=false; runDemo("run")');
  assert.equal(lost("operations.length"), 4);
  assert.equal(lost("demo.uncertain"), true);
  assert.match(lost('$("result-heading").textContent'), /待核对/);
});

test("timeout and the 30-second quote deadline never cause a stale order or manufactured denial", async () => {
  const {run,tick} = presetSession();
  run(`
    chooseScenario("revoke");
    sendEvent = false;
    let now = Date.now();
    Date.now = () => now;
    setTimeout = (cb,ms) => {if (ms===350) { now+=ms; cb(); }};
  `);
  await run('runDemo("run")');
  assert.match(run('$("toast").textContent'), /超时/);
  assert.equal(run("operations.length"), 3);
  assert.equal(run("demo.next"), "observe");
  assert.equal(run("viewed.decision"), undefined);
  run("now=130000");
  tick(30);
  await run('runDemo("step")');
  assert.equal(run("operations.length"), 3);
  assert.match(run('$("demo-countdown").textContent'), /已过期/);
  await run('chooseScenario("normal"); runDemo("run")');
  assert.notEqual(run("operations[0].id"), run("operations[3].id"));
  assert.equal(run("demo.order.totalCents"), 80000);
});

test("trust and audit views keep risk, key rotation, reissue and active task controls independent", async () => {
  const {run} = demoSession();
  await run('chooseScenario("normal"); runDemo("step")');
  await run('runDemo("step")');
  run(`
    const localQuote = demo.quote;
    snapshot.tasks = [{id:demo.taskId,mode:demo.mode,risk:"NORMAL"}];
    const writes = [];
    fetch = (path,init) => {
      writes.push({path,body:JSON.parse(init.body)});
      return {ok:true,json:async()=>({code:"ALLOW"})};
    };
    window.confirm=()=>true;
    $("nav-trust").dispatchEvent(new Event("click"));
    renderTasks(snapshot.tasks);
    const risk=$("risk-list").firstChild.children[1];
    risk.value="ELEVATED";
    risk.dispatchEvent(new Event("change"));
  `);
  await setImmediate();
  assert.equal(run('writes[0].path'), run('"/api/tasks/"+demo.taskId+"/risk"'));
  assert.equal(run('writes[0].body.risk'), "ELEVATED");
  run('identityActions("B1")[0].dispatchEvent(new Event("click"))');
  await setImmediate();
  run('identityActions("B1")[1].dispatchEvent(new Event("click"))');
  await setImmediate();
  run('identityActions("IB",true)[1].dispatchEvent(new Event("click"))');
  await setImmediate();
  assert.deepEqual([...run('writes.slice(1).map(w=>w.path)')], [
    "/api/actors/B1/rotate", "/api/actors/B1/reissue", "/api/actors/IB/reissue",
  ]);
  run('$("nav-audit").dispatchEvent(new Event("click")); $("nav-demo").dispatchEvent(new Event("click"))');
  assert.equal(run('page === "demo" && demo.quote === localQuote && viewed.taskId === demo.taskId'), true);
});

test("one product catalog drives the form and the visible specification and price comparison", () => {
  const {run} = demoSession();
  run(`
    const catalog = snapshot.catalog;
    checkRows("catalog", catalog);
    renderCatalog(catalog);
  `);
  assert.equal(run('$("catalog-items").children[1].children[1].firstChild.textContent'), "专业显示器");
  assert.match(run('$("catalog-items").children[1].children[1].children[1].textContent'), /P2.*3840x2160/);
  assert.equal(run('$("catalog-items").children[0].children[2].textContent'), "800 元");
  assert.throws(() => run('checkRows("catalog",[{...catalog[0],resolution:""}])'), /状态分区无效/);
});

test("the browser accepts the Go handler's state, historical rows, receipts and run replies", async () => {
  const {run} = demoSession();
  const examples = readFileSync(new URL("./testdata/console.json", import.meta.url), "utf8");
  await run(`
    const wire = ${examples};
    refreshing = false;
    let next = wire.state;
    fetch = () => ({ok:true,json:async()=>next});
    refresh();
  `);
  assert.equal(run('snapshot.tasks[0].id'), "T1");
  assert.equal(run('$("state-warning").hidden'), true);
  assert.equal(run('validExecution("quote",{taskId:"T1",productId:"P1"},wire.quote)'), true);
  assert.equal(run('validExecution("order",{taskId:"T1",quoteId:"Q1"},wire.order,wire.quote.quote)'), true);
  await run('next = wire.history; turnHistory("decisions", true)');
  assert.equal(run('historyPages.decisions.page.decisions[0].decisionId'), "older");
  await run('next = wire.degraded; refresh()');
  assert.equal(run('snapshot.tasks.length'), 0);
  assert.match(run('$("state-warning").textContent'), /STATE_UNAVAILABLE/);
  run(`
    applyAgent(wire.agent);
    demo = {taskId:"test",actor:"B1",scenario:"model",steps:[]};
    trackRun(agent.nextRunId);
    applyAgent(wire.start,demo.run);
  `);
  assert.equal(run("running()"), true);
  run('applyAgent(wire.cancel,demo.run)');
  assert.equal(run("demo.run.status"), "cancelled");
});

test("a superseded occupancy poll is repeated once even after local cancellation", async () => {
  const {run,tick} = demoSession();
  await startLocalRun(run);
  await run(`
    const reply = body => ({ok:true,json:async()=>body});
    let reads=0, finishCancel, finishRead;
    const replacement = {available:true,nextRunId:"r3",run:{...active,runId:"r2",taskId:"other"}};
    fetch = path => {
      if (path.endsWith("/cancel")) return new Promise(done=>finishCancel=done);
      if (++reads === 1) return new Promise(done=>finishRead=done);
      if (reads === 2) throw new Error("offline");
      return reply(replacement);
    };
    const cancel = controlAgent(true);
    const poll = refreshAgent();
    finishCancel(reply(response({...active,status:"cancelled"})));
    cancel;
  `);
  await run('refreshAgent(); refreshAgent(); finishRead(reply(replacement)); poll');
  await setImmediate();
  assert.equal(run('reads'), 2);
  assert.equal(run('!!agentError && $("demo-run").disabled'), true);
  tick(1);
  await setImmediate();
  assert.deepEqual([...run('[demo.run.status,agent.run.runId,agent.nextRunId]')], ["cancelled","r2","r3"]);
  assert.equal(run('$("demo-run").disabled && $("agent-start").disabled'), true);
  run('window.dispatchEvent(new Event("pagehide"))');
  tick(2);
  assert.equal(run('reads'), 3);
});

test("audit evidence tracks independently paged order receipts and dates include the local day", async () => {
  const {run} = demoSession();
  run(`
    const d = decisionFor("task",{actor:"B1",action:"order.create",requestHash:"hash",createdAt:1797249600});
    const order = {taskId:"task",actor:"B1",requestHash:"hash",quoteId:"Q",orderId:"matched",totalCents:80000,createdAt:d.createdAt+86400};
    snapshot.decisions = [d]; snapshot.ordersBefore = "2";
    renderAudit();
    $("decisions").firstChild.children.at(-1).firstChild.dispatchEvent(new Event("click"));
    const visibleReceipt = () => $("audit-body").firstChild.children.some(node => node.textContent === "matched");
    let result = {...order,taskId:"unrelated"};
    fetch = () => ({ok:true,json:async()=>({orders:[result],before:"1"})});
  `);
  await run('turnHistory("orders",true)');
  assert.equal(run('visibleReceipt()'), false);
  await run('result=order; turnHistory("orders",true)');
  assert.equal(run('visibleReceipt()'), true);
  const [decision,order] = run('["decisions","orders"].map(id=>$(id).firstChild.firstChild.firstChild)');
  assert.notEqual(decision.textContent, order.textContent);
  assert.match(order.textContent, /2026/);
  assert.equal(order.dateTime, "2026-12-15T12:00:00.000Z");
  await run('result=null; turnHistory("orders",false)');
  assert.equal(run('visibleReceipt()'), true);
  await run('result={...order,requestHash:"other"}; turnHistory("orders",false)');
  assert.equal(run('visibleReceipt()'), false);
});

test("identical updates preserve controls and changed rows restore focus or move to the affected region", () => {
  const {run} = demoSession();
  run(`
    snapshot.domains=[{id:"B",status:"ACTIVE"}];
    snapshot.tasks=[{id:"t",mode:"RESOURCE_PREAUTH",risk:"NORMAL"}];
    snapshot.decisions=[decisionFor("t")];
    taskDetails.set("t",{id:"t",grants:[grantFor("g","t")]});
    const draw=()=>{renderTrust(snapshot.domains,snapshot.actors);renderTasks(snapshot.tasks);renderAudit();};
    draw();
    const nodes=()=>["trust-tree","grant-tree","risk-list","decisions"].flatMap(id=>$(id).querySelectorAll("[data-focus]"));
    const prior=nodes();
    draw();
  `);
  assert.equal(run("prior.length >= 5 && prior.every((node,i)=>nodes()[i]===node)"), true);
  run('prior.at(-1).focus(); snapshot.decisions.unshift(decisionFor("other",{decisionId:"other"})); draw()');
  assert.equal(run('document.activeElement.dataset.focus'), "d");
  run('snapshot.decisions.pop(); draw()');
  assert.equal(run('document.activeElement === $("decisions")'), true);
});

test("precision beyond cents and oversized Unicode goals never start purchases", async () => {
  const {run,calls} = demoSession();
  for (const value of ["799.99999999999999", ".00999999999999999999", "1e-3", "9e999999", "90071992547409.911"]) {
    assert.equal(run(`yuanToCents("${value}")`), null);
  }
  for (const value of ["800.0000", ".8e3", "80e1", "80000e-2"]) assert.equal(run(`yuanToCents("${value}")`), 80000);
  await run('applyAgent({available:true,nextRunId:"r1"}); demoForm.elements.maxYuan.value="799.99999999999999"; runDemo("run")');
  assert.equal(calls.length,0);
  await run('demoForm.elements.maxYuan.value="1000"; demoForm.elements.goal.value="💻".repeat(300)+"台"; runDemo("run")');
  assert.match(run('$("toast").textContent'),/300/);
  assert.equal(calls.length,0);
  for (const length of [299,300]) {
    run(`demoForm.elements.goal.value="💻".repeat(${length-1})+"台"`);
    assert.equal(Array.from(run("purchaseGoal()")).length,length);
  }
  await run('runDemo("run")');
  assert.equal(calls[1].goal,"💻".repeat(299)+"台");
});

test("the latest successful risk is shared by overview, selected evidence and interventions", async () => {
  const {run} = demoSession();
  await run(`
    refreshing = false;
    demo={taskId:"t",actor:"B1",steps:[]};
    viewed={taskId:"t"};
    let overview="NORMAL", detail="NORMAL", onPage=true;
    const selectedRisk=()=>$("interventions").firstChild.children[1].value;
    const trustRisk=()=>$("risk-list").firstChild.children[1].value;
    const evidence=()=>$("evidence-body").firstChild.children.map(item=>item.textContent).join(" ");
    fetch = path=>({ok:true,json:async()=>{
      if (path.startsWith("/api/state")) return statePage({
        tasks:onPage?[{id:"t",mode:"RESOURCE_PREAUTH",risk:overview}]:[],
        issues:overview?[]:[{id:"t",section:"risk",code:"STATE_UNAVAILABLE"}],
      });
      if (!detail) throw new Error("task unavailable");
      return {id:"t",exp:200,risk:detail};
    }});
    refresh();
  `);
  assert.equal(run("selectedRisk()"),"NORMAL");
  await run('overview="BLOCKED"; detail=""; refresh()');
  assert.equal(run('trustRisk()===selectedRisk() && selectedRisk()==="BLOCKED"'),true);
  assert.match(run('evidence()'),/当前任务风控 BLOCKED/);
  await run('overview=""; detail="ELEVATED"; refresh()');
  assert.equal(run('trustRisk()===selectedRisk() && selectedRisk()==="ELEVATED"'),true);
  await run('detail=""; refresh()');
  assert.equal(run('trustRisk()==="" && selectedRisk()===""'),true);
  assert.match(run('evidence()'),/上次观测风控 ELEVATED/);
  await run('onPage=false; refresh()');
  assert.match(run('evidence()'),/上次观测风控 ELEVATED/);
  await run('detail="NORMAL"; refresh()');
  assert.match(run('evidence()'),/当前任务风控 NORMAL/);
});

test("delayed task and overview reads cannot undo a confirmed risk change", async () => {
  const {run} = demoSession();
  run(`
    refreshing=false;
    const original={id:"t",mode:"RESOURCE_PREAUTH",risk:"NORMAL"};
    snapshot=statePage({tasks:[{...original}]});
    demo={taskId:"t",actor:"B1",steps:[]};
    viewed={taskId:"t"};
    taskDetails.set("t",{...original,exp:200});
    renderTaskViews();
    let finishDetail,finishOverview;
    const ok=body=>({ok:true,json:async()=>body});
    fetch=(path,options)=>options.method==="POST" ? ok({code:"ALLOW"}) : new Promise(done=>{
      if(path.startsWith("/api/state")) finishOverview=done;
      else finishDetail=done;
    });
    const detail=loadTask("t"), overview=refresh();
    const select=$("risk-list").firstChild.children[1];
    select.value="BLOCKED";
    select.dispatchEvent(new Event("change"));
    const confirmed=()=>[taskDetails.get("t"),snapshot.tasks[0]].every(t=>t.risk==="BLOCKED" && !t.riskStale);
  `);
  await setImmediate();
  assert.equal(run("confirmed()"),true);
  await run('finishDetail(ok({...original,exp:200})); detail');
  assert.equal(run("confirmed()"),true);
  await run('fetch=()=>{throw new Error("offline")}; finishOverview(ok(statePage({tasks:[original]}))); overview');
  assert.equal(run("confirmed()"),true);
});

test("audit shows execution, legacy uncertainty and measured transaction cutoff consistently", () => {
  const {run} = demoSession();
  for (const [fields,status] of [
    [{stateRead:false,cacheHit:false},"未执行"], [{cacheHit:false},"未记录"],
    [{stateRead:true,cacheHit:false},"缓存未命中"], [{cacheHit:true},"缓存命中"],
  ]) {
    run(`
      snapshot.decisions=[decisionFor("t",{stateMillis:0,cryptoMillis:0,allow:false,code:"UNAUTHORIZED",...${JSON.stringify(fields)}})];
      renderAudit();
      renderEvidence({taskId:"t",decision:snapshot.decisions[0]},true);
    `);
    assert.equal(run('$("decisions").firstChild.children[4].firstChild.firstChild.textContent'),status);
    const detail = run('$("audit-body").firstChild.children.map(n=>n.textContent).join(" ")');
    assert.ok(detail.includes(status));
    assert.ok(detail.includes("事务至审计写入前"));
  }
});

test("cancelled or expired tasks cannot start another run, including after paging away", async () => {
  for (const cancelled of [true,false]) {
    const {run,tick,calls} = demoSession();
    await startLocalRun(run);
    await run(`
      applyAgent(response({...active,status:"completed"}));
      refreshing=false;
      let rows=[{id:"current",mode:"RESOURCE_PREAUTH",status:"${cancelled?"CANCELLED":"ACTIVE"}"}];
      fetch = path=>({ok:true,json:async()=>path.startsWith("/api/state")?statePage({tasks:rows}):{id:"current",exp:101}});
      refresh();
    `);
    assert.equal(run('$("agent-start").disabled'),cancelled);
    tick(1);
    assert.equal(run('$("agent-start").disabled'),true);
    assert.match(run('$("demo-hint").textContent'),/请新建任务/);
    await run('rows=[]; refresh()');
    await run('fetch=originalFetch; controlAgent(false)');
    assert.equal(calls.length,0);
  }
});

test("reconnection drops delayed high activity IDs while only a new allocation retires history", async () => {
  const {run} = demoSession();
  run(`
    refreshing=false;
    let finish, reloads=0;
    location.reload=()=>reloads++;
    const responseFor=(id,events=[])=>({ok:true,headers:{get:()=>id},json:async()=>statePage({activity:events})});
    const eventFor=id=>({id,source:"C",action:"activity",time:"2026-01-01T01:00:00Z"});
    allocation="old";
    historyPages.orders.page={orders:[]}; historyPages.decisions.page={decisions:[]};
    const original=historyPages.orders.page;
    fetch=()=>new Promise(done=>finish=done);
    const delayed=refresh();
    stream.dispatchEvent(new Event("open"));
    stream.dispatchEvent(Object.assign(new Event("activity"),{data:JSON.stringify(eventFor(1))}));
  `);
  await run('finish(responseFor("old",Array.from({length:64},(_,i)=>eventFor(i+301)))); delayed');
  assert.deepEqual([...run('[...activities.keys()]')],[1]);
  await run('fetch=()=>responseFor("old",[eventFor(2)]);refresh()');
  assert.equal(run("historyPages.orders.page===original && !stopped"),true);
  await run('fetch=()=>responseFor("new"); refresh()');
  assert.equal(run('reloads===1 && stopped && stream.closed && document.body.hidden && !sessionStorage.getItem("grad-operator")'),true);
});

test("reconnection retries the requested task page without applying the previous stream's snapshot", async () => {
  const {run} = demoSession();
  run(`
    refreshing=false;
    snapshot.tasksBefore="20";
    const paths=[];
    let finish;
    const pageOf=id=>({ok:true,json:async()=>statePage({tasks:[{id,mode:"RESOURCE_PREAUTH"}]})});
    fetch=path=>{
      paths.push(path);
      return paths.length===1 ? new Promise(done=>finish=done) : pageOf("new");
    };
    $("tasks-older").dispatchEvent(new Event("click"));
    stream.dispatchEvent(new Event("open"));
    finish(pageOf("old"));
  `);
  await setImmediate();
  assert.deepEqual([...run("paths")],["/api/state?before=20","/api/state?before=20"]);
  assert.equal(run('snapshot.tasks[0].id==="new" && taskCursors.at(-1)==="20"'),true);
});

test("failed registration stops the pending state and retry requires reselecting the earlier task", async () => {
  const {run,calls} = demoSession();
  await startLocalRun(run);
  await run(`
    applyAgent(response({...active,status:"completed"}));
    fetch=()=>({ok:false,status:503,json:async()=>({code:"STATE_UNAVAILABLE"})});
    runDemo("run");
  `);
  assert.equal(run('$("flow-status").textContent'),"委托未确认");
  assert.equal(run('$("agent-start").disabled && $("agent-start").hidden'),true);
  await run('fetch=originalFetch; controlAgent(false)');
  assert.equal(calls.length,0);
  await run('$("timeline").firstChild.firstChild.dispatchEvent(new Event("click")); controlAgent(false)');
  assert.equal(calls.at(-1).taskId,"current");
});

test("a late model step after a lost start reply cannot select the old task following registration failure", async () => {
  const {run} = demoSession();
  await run(`
    demo={taskId:"old",actor:"B1",scenario:"model",mode:"RESOURCE_PREAUTH",limit:100000,steps:[]};
    applyAgent({available:true,nextRunId:"r1"});
    fetch=()=>{throw new Error("offline")};
    controlAgent(false);
  `);
  await run('runDemo("run")');
  assert.equal(run("viewed.registrationFailed"),true);
  run(`
    applyAgent({available:true,nextRunId:"r2",run:{
      runId:"r1",taskId:"old",actor:"B1",status:"completed",steps:[{tool:"list_catalog",code:"ALLOW"}]
    }});
  `);
  assert.equal(run("demo.steps.at(-1).tool"),"list_catalog");
  assert.equal(run('viewed.registrationFailed && $("agent-start").hidden'),true);
});

test("trust writes lock existing and refreshed controls before confirmation", async () => {
  const {run} = demoSession();
  run(`
    let finish, writes=0, confirmations=0;
    window.confirm=()=>{ confirmations++; return true; };
    fetch=()=>{writes++; return new Promise(done=>finish=done);};
    snapshot.tasks=[{id:"t",mode:"RESOURCE_PREAUTH",risk:"NORMAL"}];
    taskDetails.set("t",{id:"t",grants:[grantFor("g","t")]});
    renderTasks(snapshot.tasks);
    const buttons=$("grant-tree").querySelectorAll("button, select");
    buttons[0].dispatchEvent(new Event("click"));
    buttons[1].dispatchEvent(new Event("click"));
  `);
  assert.equal(run('buttons[1].disabled && !confirmations && writes===1'),true);
  assert.match(run('$("toast").textContent'),/未提交/);
  run('snapshot.tasks[0].risk="BLOCKED"; renderTasks(snapshot.tasks)');
  assert.equal(run('$("risk-list").firstChild.children[1].disabled'),true);
  run('finish({ok:false,status:503,json:async()=>({code:"STATE_UNAVAILABLE"})})');
  await setImmediate();
  assert.equal(run('buttons[1].disabled || $("risk-list").firstChild.children[1].disabled'),false);
});
