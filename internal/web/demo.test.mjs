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
  add() {}
  querySelector(selector) {
    if (!this.parts.has(selector)) this.parts.set(selector, new Control());
    return this.parts.get(selector);
  }
  querySelectorAll() { return []; }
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
  return { instance: { name: "test", channel: "authchannel", ports: {}, endpoints: {} },
    actors: ["B1", "B2"].map(name => ({ name, domain: "B", did: "did:web:buyer:subjects:" + name })),
    catalog: [], domains: [], tasks: [], decisions: [], orders: [], events: [], activity: [], issues: [], ...fields };
}

function demoSession(replaceReplies = [], editExecution = () => {}) {
  const product = new Control();
  product.value = "P1";
  const form = Object.assign(new EventTarget(), {
    elements: { product, mode: { value: "RESOURCE_PREAUTH" }, actor: { value: "B1" },
      maxYuan: { value: "1000" }, depth: { value: "3" } },
    reportValidity: () => true,
    querySelectorAll: () => [product],
  });
  const dialog = {
    showModal() { this.open = true; },
    close() { this.open = false; },
  };
  const replaceForm = Object.assign(new Control(), {
    elements: { oldActor: new Control(), maxCents: new Control() },
    reset() { this.elements.oldActor.value = "B1"; this.elements.maxCents.value = ""; },
    closest: () => dialog,
  });
  const order = new EventTarget();
  const controls = new Map([["demo-form", form], ["demo-order", order],
    ["replace-form", replaceForm], ["replace-dialog", dialog]]);
  const calls = [];
  controls.set("tree-task", Object.assign(new Control(), { value: "t" }));
  const getElementById = id => {
    if (!controls.has(id)) controls.set(id, new Control());
    return controls.get(id);
  };
  const session = new Map();
  let now = 100000;
  const timers = [];
  const context = {
    crypto, clearTimeout, decisionFor, grantFor, statePage,
    Date: class extends Date { static now() { return now; } },
    sessionStorage: {
      getItem: key => session.get(key),
      setItem: (key, value) => session.set(key, value),
      removeItem: key => session.delete(key),
    },
    document: { getElementById, createElement: () => new Control(), createElementNS: () => new Control() },
    FormData: class extends Map {
      constructor(form) {
        super(Object.entries(form.elements).map(([name, field]) => [name, String(field.value)]));
      }
    },
    Option: Control, Node: Control,
    location: { hash: "" }, URLSearchParams, Event, EventSource: EventTarget,
    setInterval(callback) { timers.push(callback); }, setTimeout() {},
    fetch(path, init) {
      if (path.startsWith("/api/state")) return new Promise(() => {});
      const body = JSON.parse(init.body);
      calls.push({ path, ...body });
      if (path === "/api/tasks") {
        return { ok: true, json: async () => ({ code: "ALLOW", grantId: body.id + "-G2" }) };
      }
      if (path.endsWith("/replace")) {
        const reply = replaceReplies.shift();
        if (!reply) throw new Error("lost response");
        return { ok: reply.code === "ALLOW", json: async () => reply };
      }
      const isQuote = path === "/api/demo/quote";
      const actor = "did:web:buyer:subjects:" + body.actor;
      const business = { product: "P1", quantity: 1, total: 80000, amount: isQuote ? 0 : 80000 };
      const decision = decisionFor(body.taskId, { decisionId: path, actor, business,
        action: isQuote ? "quote.read" : "order.create" });
      const receipt = { actor, taskId: body.taskId, totalCents: business.total };
      const reply = isQuote ?
        { decision, quote: { ...receipt, productId: "P1", quantity: 1, quoteId: "q1", expiresAt: 130 } } :
        { decision, order: { ...receipt, orderId: "o1", quoteId: body.quoteId, createdAt: 100 } };
      editExecution(reply);
      return { ok: true, json: async () => reply };
    },
  };
  const source = readFileSync(new URL("./static/app.js", import.meta.url), "utf8");
  const run = code => runInNewContext(code, context);
  run(source + '\nsnapshot = statePage();');
  const demoButton = target => getElementById("interventions").children
    .flatMap(group => group.children).find(button => button.textContent === "改派给 " + target);
  return { product, order, calls, run, demoButton, dialog, replaceForm, tick(seconds) {
    now += seconds * 1000;
    for (const callback of timers) callback();
  } };
}

test("selecting a different product invalidates the saved quote", async () => {
  const { product, order, calls, run } = demoSession();
  await run(`\ndemo = {actor: "B1", taskId: "task"};
    executeDemo("quote").then(renderDemoControls);`);
  assert.equal(order.disabled, false);
  for (const id of ["P2", "P1"]) {
    product.value = id;
    product.dispatchEvent(new Event("change"));
    assert.equal(order.disabled, true);
    await run('executeDemo("order")');
  }
  assert.deepEqual(calls.map(c => c.path), ["/api/demo/quote"]);
});

test("a later revocation has its own block, separate from the decision observation", () => {
  const { run } = demoSession();
  run(`
    viewed = {taskId:"t", decision:decisionFor("t", {grantId:"g", blockNumber:10})};
    taskDetails.set("t", {id:"t", grants:[grantFor("g","t")]});
    snapshot.events = [{kind:"grant", id:"g", block:11, status:"REVOKED"}];
    renderTrace();
  `);
  const lane = run('$("lane-fabric")');
  assert.match(lane.querySelector(".lane-status").textContent, /决策观测.*#10/);
  assert.match(lane.querySelector(".lane-detail").textContent, /登记事件.*#11.*REVOKED/);
  run('delete viewed.decision.blockNumber; renderTrace()');
  assert.doesNotMatch(lane.querySelector(".lane-status").textContent, /#11/);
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
    fetch = () => ({ok:true, json:async () => ({instance:{name:"test", ports:{}, endpoints:{}}, id:"other", exp:200})});
  `);
  await run("refresh()");
  assert.equal(run("snapshot === previous"), true);
  assert.equal(run('$("state-warning").hidden'), false);
  run('viewed = {taskId:"t"}; taskDetails.set("t", {id:"t", exp:150})');
  assert.equal((await run("refreshTaskDetails()")).length, 1);
  assert.equal(run('taskDetails.get("t").exp'), 150);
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
    await run(`demoForm.elements.maxYuan.value = "${value}"; runDemo("create")`);
    assert.equal(calls.at(-1).maxCents, cents);
    assert.equal(run(`yuan(${cents})`), label);
  }
  await run('demoForm.elements.maxYuan.value = "90071992547409.92"; runDemo("create")');
  assert.equal(calls.length, 3);
});

test("an unavailable amount is identified without freezing other tasks or defaulting a replacement", async () => {
  const { run, dialog } = demoSession();
  await run(`
    refreshing = false;
    $("task-workbench").open = true;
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
  assert.equal(run('$("replace-task").disabled'), true);
  run('$("replace-task").dispatchEvent(new Event("click"))');
  assert.equal(dialog.open, undefined);
  await run('tasks = [{...old, id:"new", maxCents:100000}, ...tasks]; refresh()');
  assert.equal(run('snapshot.tasks[0].id'), "new");
  await run(`
    fetch = () => ({ok:true, json:async () => statePage({issues:[{section:"tasks", code:"STATE_UNAVAILABLE"}]})});
    refresh();
  `);
  assert.match(run('$("state-warning").textContent'), /t 金额上限不可用/);
  assert.equal(run('$("replace-task").disabled'), true);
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
    demo = {taskId:"previous", actor:"B1", leafId:"old"};
    let response = {};
    fetch = () => ({ok:true, json:async () => response});
  `);
  assert.equal(await run('mutate("/api/tasks/t/risk", {risk:"NORMAL"}, {})'), false);
  run('response = {code:"ALLOW"}');
  await run('runDemo("run")');
  assert.equal(run("demo.taskId"), "previous");
  assert.equal(run("demo.leafId"), "old");
  assert.equal(run("viewed.creating"), true);
  run('response = {quote:{quoteId:"q1", productId:"P1"}}');
  await assert.rejects(run('executeDemo("quote")'));
  assert.ok(!run("demo.quote"));
  assert.equal(run("receipts.size"), 0);
});

test("a malformed quote decision stops a one-click run before ordering and permits retry", async () => {
  const { calls, order, run } = demoSession();
  run(`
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
  assert.equal(order.disabled, true);
  assert.equal(run("demo.quote"), undefined);
  assert.equal(run("receipts.size"), 0);
  assert.match(run('$("toast").textContent'), /回执不完整/);
  await run("refreshing = false; refresh()");
  assert.equal(run('$("state-warning").hidden'), true);
  for (const invalid of ['{verifiedDisclosures:[null]}', '{cryptoMillis:"2"}', '{createdAt:null}']) {
    await run(`invalid = ${invalid}; runDemo("quote")`);
    assert.equal(order.disabled, true);
    assert.equal(run("receipts.size"), 0);
  }
  await run('invalid = {}; runDemo("quote")');
  assert.equal(order.disabled, false);
  assert.equal(run("demo.quote.quoteId"), "q1");
  assert.equal(run("receipts.size"), 1);
  await run('runDemo("order")');
  assert.equal(run("demo.order.orderId"), "o1");
});

test("inconsistent quotes stop one-click ordering and cannot overwrite a valid quote", async () => {
  for (const corrupt of [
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
    const { run, calls, order } = demoSession([], reply => { if (invalid && reply.quote) corrupt(reply); });
    await run('runDemo("run")');
    assert.deepEqual(calls.map(c => c.path), ["/api/tasks", "/api/demo/quote"], String(corrupt));
    assert.equal(order.disabled, true);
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
  const { run } = demoSession([], reply => { if (reply.order) corrupt(reply); });
  await run('demo = {taskId:"t", actor:"B1", leafId:"leaf"}; executeDemo("quote")');
  for (corrupt of [
    r => r.order.quoteId = "other",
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
    decision:decisionFor("t", {decisionId:"deny", allow:false, code:"ANCESTOR_INACTIVE", verifiedDisclosures:null})
  })})`);
  await assert.rejects(run('executeDemo("order")'), /ANCESTOR_INACTIVE/);
  assert.equal(run("viewed.decision.decisionId"), "deny");
});

test("an unknown commit or missing replacement grant keeps the operation ID until confirmed", async () => {
  const { run, calls } = demoSession([
    { code: "STATE_UNAVAILABLE" }, { code: "ALLOW" }, { code: "ALLOW", grantId: "new" },
  ]);
  assert.equal(await run('replaceBuyer("t", "B1", 100000, {})'), false);
  assert.equal(await run('replaceBuyer("t", "B1", 100000, {})'), false);
  assert.equal(await run('replaceBuyer("t", "B1", 100000, {})'), true);
  assert.ok(calls[0].operationId);
  assert.deepEqual(calls[1], calls[0]);
  assert.deepEqual(calls[2], calls[0]);
});

test("replacing a buyer on another task leaves the demo unchanged", async () => {
  const { run } = demoSession([{ code: "ALLOW", grantId: "unrelated" }]);
  run('demo = {actor:"B1", taskId:"t", leafId:"old"}');
  assert.equal(await run('replaceBuyer("other", "B1", 100000, {})'), true);
  assert.equal(run("demo.actor"), "B1");
  assert.equal(run("demo.leafId"), "old");
});

test("the demo button and tree form share retries and keep the original quote", async () => {
  const { calls, run, demoButton, dialog, replaceForm } = demoSession([
    null, { code: "DELIVERY_PENDING" }, { code: "STATE_CONFLICT" },
    { code: "ALLOW", grantId: "new" }, { code: "ALLOW", grantId: "back" },
  ]);
  await run(`
    demo = {actor:"B1", taskId:"t", leafId:"old"};
    snapshot.tasks = [{id:"t", maxCents:90000}];
    taskDetails.set("t", {id:"t", exp:200, grants:[grantFor("old", "t")]});
    renderGrantTree();
    renderInterventions();
    executeDemo("quote");
  `);
  async function clickDemo(target) {
    const button = demoButton(target);
    assert.equal(button.disabled, false);
    button.dispatchEvent(new Event("click"));
    await setImmediate();
  }
  async function submitTree() {
    const tree = run('$("replace-task")');
    assert.equal(tree.disabled, false);
    tree.dispatchEvent(new Event("click"));
    assert.equal(dialog.open, true);
    const submitter = { value: "save" };
    replaceForm.dispatchEvent(Object.assign(new Event("submit", { cancelable: true }), { submitter }));
    await setImmediate();
  }

  await clickDemo("B2"); // Lost response.
  await submitTree(); // Delivery pending.
  assert.equal(dialog.open, true);
  dialog.close();
  await clickDemo("B2"); // Terminal conflict.
  const [, lost, pending, conflict] = calls;
  assert.ok(lost.operationId);
  assert.deepEqual(pending, lost);
  assert.deepEqual(conflict, lost);
  assert.equal(run("demo.actor"), "B1");
  assert.equal(run("demo.leafId"), "old");

  await submitTree();
  assert.equal(dialog.open, false);
  const fresh = calls.at(-1);
  assert.ok(fresh.operationId);
  assert.notEqual(fresh.operationId, lost.operationId);
  assert.deepEqual(fresh, { ...lost, operationId: fresh.operationId });
  assert.equal(fresh.maxCents, 90000);
  assert.equal(run("demo.leafId"), "new");
  await run('executeDemo("order")');
  assert.deepEqual(calls.at(-1), { path: "/api/demo/order", actor: "B1", taskId: "t", quoteId: "q1" });
  assert.equal(run("viewed.leafId"), "old");
  await run('executeDemo("quote")');
  assert.equal(calls.at(-1).actor, "B2");
  assert.equal(run("viewed.leafId"), "new");

  run('taskDetails.get("t").grants.push(grantFor("new", "t")); renderInterventions()');
  await clickDemo("B1");
  assert.equal(calls.at(-1).oldActor, "B2");
  assert.equal(calls.at(-1).target, "B1");
  assert.equal(run("demo.actor"), "B1");
  assert.equal(run("demo.leafId"), "back");
});

test("an active registration still shows its expired task window", () => {
  const { run } = demoSession();
  run('taskDetails.set("t", {status:"ACTIVE", exp:1}); renderGrantTree()');
  assert.match(run('$("task-validity").textContent'), /过期, 请新建任务/);
  run('taskDetails.clear(); renderGrantTree()');
  assert.equal(run('$("task-validity").textContent'), "");
});

test("idle tree and demo expire independently, including after a task switch", () => {
  const { run, tick, calls, demoButton } = demoSession();
  run(`
    demo = {taskId:"live", actor:"B1", leafId:"leaf"};
    for (const [id, exp] of [["t",101], ["live",103], ["later",105]]) {
      taskDetails.set(id, {id, exp, grants:[{id:"leaf", status:"ACTIVE"}]});
    }
    renderGrantTree();
    renderInterventions();
  `);
  const tree = run('$("replace-task")');
  const hint = run('$("task-validity")');
  assert.equal(tree.disabled, false);
  assert.equal(demoButton("B2").disabled, false);
  tick(1);
  assert.match(hint.textContent, /过期/);
  assert.equal(tree.disabled, true);
  assert.equal(demoButton("B2").disabled, false);
  const picker = run('$("tree-task")');
  picker.value = "later";
  picker.dispatchEvent(new Event("change"));
  tick(3);
  assert.match(hint.textContent, /任务到期时间/);
  assert.equal(tree.disabled, false);
  assert.equal(demoButton("B2").disabled, true);
  tick(1);
  assert.match(hint.textContent, /过期/);
  assert.equal(tree.disabled, true);
  assert.equal(run('replaceBuyer("later", "B1", 100000, {})'), false);
  assert.deepEqual(calls, []);
});
