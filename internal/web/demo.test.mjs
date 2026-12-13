import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { setImmediate } from "node:timers/promises";
import { runInNewContext } from "node:vm";

class Control extends EventTarget {
  dataset = {};
  children = [];
  append(...nodes) { this.children.push(...nodes); }
  replaceChildren(...nodes) { this.children = nodes; }
  setAttribute() {}
  add() {}
  querySelectorAll() { return []; }
}

function demoSession(replaceReplies = []) {
  const product = new EventTarget();
  product.value = "P1";
  const form = Object.assign(new EventTarget(), {
    elements: { product },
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
  controls.set("tree-task", Object.assign(new EventTarget(), { value: "t" }));
  const getElementById = id => {
    if (!controls.has(id)) controls.set(id, new Control());
    return controls.get(id);
  };
  const session = new Map();
  let now = 100000;
  const timers = [];
  const context = {
    crypto, clearTimeout,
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
    Option: Control,
    location: { hash: "" }, URLSearchParams, EventSource: EventTarget,
    setInterval(callback) { timers.push(callback); }, setTimeout() {},
    fetch(path, init) {
      if (path.startsWith("/api/state")) return new Promise(() => {});
      calls.push({ path, ...JSON.parse(init.body) });
      if (path.endsWith("/replace")) {
        const reply = replaceReplies.shift();
        if (!reply) throw new Error("lost response");
        return { ok: !!reply.grantId, json: async () => reply };
      }
      return { ok: true, json: async () => ({
        decision: { decisionId: "quote" }, quote: { productId: "P1", quoteId: "q1" },
      }) };
    },
  };
  const source = readFileSync(new URL("./static/app.js", import.meta.url), "utf8");
  const run = code => runInNewContext(code, context);
  run(source + '\nsnapshot = {instance: {name: "test"}, actors: [], domains: []}; renderTrace = notice = () => {};');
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

test("replacing a buyer on another task leaves the demo unchanged", async () => {
  const { run } = demoSession([{ grantId: "unrelated" }]);
  run('demo = {actor:"B1", taskId:"t", leafId:"old"}');
  assert.equal(await run('replaceBuyer("other", "B1", 100000, {})'), true);
  assert.equal(run("demo.actor"), "B1");
  assert.equal(run("demo.leafId"), "old");
});

test("the demo button and tree form share retries and keep the original quote", async () => {
  const { calls, run, demoButton, dialog, replaceForm } = demoSession([
    null, { code: "DELIVERY_PENDING" }, { code: "STATE_CONFLICT" }, { grantId: "new" }, { grantId: "back" },
  ]);
  await run(`
    demo = {actor:"B1", taskId:"t", leafId:"old"};
    snapshot.tasks = [{id:"t", maxCents:90000}];
    const rights = {constraints:{"business.amount":{max:90000}}};
    taskDetails.set("t", {id:"t", exp:200, grants:[{id:"old", status:"ACTIVE", rights}]});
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

  run('taskDetails.get("t").grants.push({id:"new", status:"ACTIVE", rights}); renderInterventions()');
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
