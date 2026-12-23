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
}

const source = readFileSync(new URL("./static/app.js", import.meta.url), "utf8");

function backend() {
  const actors = ["A0","A1","B0","B1","C0","IB"].map(name => ({name, did: "did:web:" + name}));
  const state = {instance:{name:"demo",channel:"grad",ports:{B:1234}}, actors,
    catalog:[{productId:"P1",name:"标准显示器",resolution:"1920x1080",unitPriceCents:80000},
      {productId:"P2",name:"专业显示器",resolution:"3840x2160",unitPriceCents:120000}]};
  const agent = {available:true, nextRunId:"first", model:"sample"};
  let task;
  function reply(path, body) {
    if (path === "/api/state") return state;
    if (path === "/api/demo/agent") return agent;
    if (path === "/api/tasks") {
      const names = [body.mode === "DOMAIN_AUTHORITY" ? "A0" : "C0","A1","B0","B1"];
      const grants = names.slice(1).map((name,i) => ({id:"G"+i, taskId:body.id, status:"ACTIVE",
        iss:"did:web:"+names[i], sub:"did:web:"+name, parentId:i ? "G"+(i-1) : undefined}));
      task = {...body, grants, exp:9999, status:"ACTIVE", risk:"NORMAL", events:[]};
      return {code:"ALLOW",grantId:"G2"};
    }
    if (path === "/api/tasks/" + task?.id) return task;
    if (path === "/api/demo/runs") {
      agent.nextRunId = "next";
      agent.run = {taskId:body.taskId,runId:body.runId,actor:"B1",status:"running",steps:[]};
      return agent;
    }
    if (path.endsWith("/cancel")) {
      agent.run.status = "cancelled";
      return agent;
    }
    if (path.endsWith("/status")) {
      const id = path.split("/")[3];
      const grant = task.grants.find(g => g.id === id);
      grant.status = body.status;
      task.events.push({kind:"grant",id,status:body.status,txId:"tx" + task.events.length,block:11});
    } else if (path.endsWith("/risk")) task.risk = body.risk;
    else throw new Error("unexpected route " + path);
    return {code:"ALLOW"};
  }
  return {reply, state, agent, get task() {return task;}};
}

async function session(writable = true, storage = new Map()) {
  if (writable) storage.set("grad-operator","test");
  const api = backend(), calls = [], controls = new Map();
  const byId = id => {
    if (!controls.has(id)) controls.set(id, new Control());
    return controls.get(id);
  };
  byId("monitor-icon").content = {cloneNode: () => new Control()};
  const form = byId("demo-form");
  form.elements = {goal:{value:"采购显示器"}, mode:{value:"RESOURCE_PREAUTH"}, maxYuan:{value:"1000"}};
  form.reportValidity = () => true;
  form.querySelectorAll = () => Object.values(form.elements);
  let now = 100000, timer;
  const context = {
    crypto, clearTimeout, clearInterval, window:new EventTarget(), Node:Control, URLSearchParams,
    Date:class extends Date {static now() {return now;}},
    document:{getElementById:byId,body:new Control(),createElement:() => new Control()},
    location:{hash:"",reload() {api.reloaded = true;}},
    sessionStorage:{
      getItem:key => storage.get(key) ?? null,
      setItem:(key,value) => storage.set(key,value),
      removeItem:key => {storage.delete(key);api.removed = true;},
    },
    Option:class {}, setTimeout() {}, setInterval(fn) {timer = fn;},
    async fetch(path, init) {
      const body = init.body ? JSON.parse(init.body) : undefined;
      calls.push({path,body,headers:init.headers});
      const data = structuredClone(api.reply(path,body));
      await api.interceptor?.(path,data);
      return {ok:data?.decision?.allow !== false,headers:{get:()=>api.allocation || "first"},json:async()=>data};
    },
  };
  const run = code => runInNewContext(code, context);
  run(source);
  await setImmediate();
  return {api, calls, run, byId, tick:async(seconds=1) => {now+=seconds*1000;await timer();}};
}

test("opening the console loads state only, and a read-only page cannot submit", async () => {
  const {calls, run, byId} = await session(false);
  await run("runDemo()");
  assert.deepEqual(calls.map(c=>c.path), ["/api/state","/api/demo/agent"]);
  assert.equal(byId("demo-run").disabled, true);
  assert.equal(byId("read-only").hidden, false);
});

for (const mode of ["RESOURCE_PREAUTH", "DOMAIN_AUTHORITY"]) {
  test(mode + " starts exactly one model run for the authorized task", async () => {
    const {calls, run, byId} = await session();
    await run('demoForm.elements.mode.value="' + mode + '"; runDemo()');
    await run("runDemo()");
    const writes = calls.filter(c => c.body);
    assert.deepEqual(writes.map(c => c.path), ["/api/tasks","/api/demo/runs"]);
    assert.equal(writes[0].body.mode, mode);
    assert.equal(writes[0].body.maxCents, 100000);
    assert.equal(writes[1].body.taskId, writes[0].body.id);
    assert.equal(writes[1].body.goal, "采购显示器");
    assert.equal(writes[1].body.runId, "first");
    assert.ok(writes.every(c => c.headers.Authorization === "Bearer test"));
    assert.equal(run("nameOf(task.path[0].iss)"), mode === "DOMAIN_AUTHORITY" ? "A0" : "C0");
    assert.equal(byId("agent-cancel").hidden, false);
  });
}

test("unavailable model or lost registration never starts a run", async () => {
  const {api, run, byId, calls} = await session();
  api.agent.available = false;
  await run("refresh()");
  await run("runDemo()");
  assert.equal(calls.filter(c => c.body).length, 0);
  api.agent.available = true;
  await run("refresh()");
  api.interceptor = path => {
    if (path === "/api/tasks") throw new Error("lost");
  };
  await run("runDemo()");
  await run("refresh()");
  assert.equal(byId("result-heading").textContent, "委托未确认");
  assert.deepEqual(calls.filter(c => c.body).map(c => c.path), ["/api/tasks"]);
});

test("unconfirmed start cannot select or cancel another run", async () => {
  const {api, run, byId, calls} = await session();
  api.interceptor = path => {
    if (path === "/api/demo/runs") {
      api.agent.run.runId = "another";
      throw new Error("lost");
    }
  };
  await run("runDemo()");
  await run("refresh()");
  byId("agent-cancel").dispatchEvent(new Event("click"));
  assert.equal(byId("result-heading").textContent, "运行状态未知");
  assert.equal(byId("demo-run").disabled, true);
  assert.deepEqual(calls.filter(c => c.body).map(c => c.path), ["/api/tasks", "/api/demo/runs"]);
});

test("risk and grant changes preserve the recorded trade and distinguish the event block", async () => {
  const {run, api, tick, byId} = await session();
  await run("runDemo()");
  for (const status of ["SUSPENDED", "ACTIVE"]) {
    await run('change("/api/grants/G1/status",{status:"' + status + '"})');
    assert.equal(run("task.path[1].status"), status);
  }
  await run('change("/api/tasks/"+task.id+"/risk",{risk:"ELEVATED"})');
  assert.equal(run("task.risk"), "ELEVATED");
  await run('change("/api/tasks/"+task.id+"/risk",{risk:"NORMAL"})');
  report(api);
  await tick();
  await run('change("/api/grants/G1/status",{status:"REVOKED"})');
  assert.equal(byId("grant-feedback").textContent, "操作已提交");
  assert.match(byId("ledger-status").textContent, /#10.+#11/);
  assert.match(byId("flow-status").textContent, /失效/);
  assert.match(byId("result-heading").textContent, /成交/);
});

// Browser fixtures are presentation data. The Go service chooses the index
// and supplies a separate execution when the original order reply was lost.
function report(api, state = "approved", status = "completed") {
  const run = api.agent.run;
  const taskId = run.taskId;
  const decision = {taskId, decisionId:"d", actor:"did:web:B1", code:"ALLOW", blockNumber:10};
  const quotes = ["P1", "P2"].map((productId, i) => ({
    tool:"request_quote", code:"ALLOW", quoteId:"q-" + productId, productId,
    execution:{
      decision:{...decision, action:"quote.read"},
      quote:{taskId, productId, quoteId:"q-" + productId, totalCents:[80000,120000][i]},
    },
  }));
  const purchase = {tool:"create_order", code:"UNCONFIRMED", quoteId:"q-P1", requestHash:"wallet-hash"};
  const execution = {
    decision:{...decision, action:"order.create", business:{product:"P1"}, requestHash:"wallet-hash"},
    order:{taskId, orderId:"o1", quoteId:"q-P1", totalCents:80000},
  };
  if (state === "approved") Object.assign(purchase, {code:"ALLOW", execution});
  const steps = state === "quoted" ? quotes : [...quotes, purchase];
  Object.assign(run, {steps, result:{state, index:steps.length-1}, status});
  return execution;
}

test("B1 can choose an earlier quote, cancel after submission still shows the order",async()=>{
  const {run,api,byId} = await session();
  await run("runDemo()");
  report(api, "approved", "running");
  byId("agent-cancel").dispatchEvent(new Event("click"));
  await setImmediate();
  assert.equal(run("demo.run.steps.at(-1).execution.order.quoteId"),"q-P1", byId("demo-feedback").textContent);
  assert.equal(run("demo.run.status"),"cancelled");
  assert.match(byId("agent-progress").textContent,/已取消/);
  assert.match(byId("result-heading").textContent,/成交/);
});

test("refresh does not overlap a pending model poll", async () => {
  const {run, api, calls, tick, byId} = await session();
  await run("runDemo()");
  let release;
  const pending = new Promise(resolve => {release = resolve;});
  api.interceptor = path => path === "/api/demo/agent" ? pending : undefined;
  const poll = tick();
  const count = calls.length;
  assert.equal(byId("refresh").disabled, true);
  await run("refresh()");
  assert.equal(calls.length, count);
  release();
  await poll;
  assert.equal(byId("refresh").disabled, false);
});

test("late polling cannot undo a cancellation or append another task",async()=>{
  const {run,api,tick,byId} = await session();
  await run("runDemo()");
  let release;
  api.interceptor = path => path === "/api/demo/agent" ? new Promise(r=>{release=r;}) : undefined;
  const pending = tick();
  byId("agent-cancel").dispatchEvent(new Event("click"));
  await setImmediate();
  release();
  await pending;
  assert.equal(run("demo.run.status"),"cancelled");
  assert.equal(byId("agent-cancel").hidden,true);
});

test("a missing or stale verdict cannot turn a lost order into a voluntary stop", async () => {
  const {api, run, tick, byId} = await session();
  await run("runDemo()");
  report(api, "pending", "failed");
  for (const result of [undefined, {state:"quoted", index:1}]) {
    api.agent.run.result = result;
    await tick();
    assert.match(byId("demo-hint").textContent, /读取失败/);
    assert.doesNotMatch(byId("result-heading").textContent, /未提交订单/);
  }
  api.agent.run.result = {state:"pending", index:2};
  await tick();
  assert.equal(byId("result-heading").textContent, "订单待核对");
});

for (const state of ["approved", "denied"]) {
  test("only a server update can resolve a terminal pending order as " + state, async () => {
    const {run, api, tick, byId, calls} = await session();
    await run("runDemo()");
    const execution = report(api, "pending", "failed");
    api.task.evidence = [execution];
    await tick();
    assert.equal(byId("result-heading").textContent, "订单待核对");
    const selected = api.agent.run;
    if (state === "denied") {
      delete execution.order;
      Object.assign(execution.decision, {code:"POLICY_DENIED", reason:"TASK_RISK_ELEVATED"});
    }
    selected.result = {index:2, state, reconciled:execution};
    api.agent.run = {...selected, runId:"other"};
    await run("refresh()");
    assert.equal(byId("result-heading").textContent, "订单待核对");
    api.agent.run = selected;
    await run("refresh()");
    const title = byId("result-heading").textContent;
    assert.match(title, state === "approved" ? /成交/ : /下单被拒绝/);
    assert.match(byId("agent-progress").textContent, /运行失败/);
    assert.match(byId("evidence-summary").textContent, new RegExp(execution.decision.code));
    assert.equal(run("demo.run.steps.at(-1).code"), "UNCONFIRMED");
    assert.equal(run("demo.run.steps.at(-1).execution"), undefined);
    selected.result = {index:2, state:"pending"};
    await run("refresh()");
    assert.equal(byId("result-heading").textContent, title);
    assert.deepEqual(calls.filter(c => c.body).map(c => c.path), ["/api/tasks", "/api/demo/runs"]);
  });
}

test("direct denial is independent of the model status", async () => {
  const {run, api, tick, byId} = await session();
  await run("runDemo()");
  const execution = report(api, "denied", "cancelled");
  delete execution.order;
  Object.assign(execution.decision, {code:"POLICY_DENIED", reason:"TASK_RISK_ELEVATED"});
  Object.assign(api.agent.run.steps[2], {code:"POLICY_DENIED", execution});
  await tick();
  assert.equal(byId("result-heading").textContent, "下单被拒绝");
  assert.match(byId("agent-progress").textContent, /已取消/);
  report(api);
  await run("refresh()");
  assert.equal(byId("result-heading").textContent, "下单被拒绝");
});

test("a late model failure cannot withdraw an already displayed receipt", async () => {
  const {run, api, tick, byId} = await session();
  await run("runDemo()");
  report(api, "approved", "running");
  await tick();
  assert.equal(byId("result-code").textContent, "o1");
  api.agent.run.status = "failed";
  delete api.agent.run.result;
  await tick();
  assert.match(byId("agent-progress").textContent, /运行失败/);
  assert.match(byId("result-heading").textContent, /成交/);
  assert.equal(byId("result-code").textContent, "o1");
});

test("foreign actor, task or run cannot contribute a result or be cancelled", async () => {
  for (const field of ["actor", "taskId", "runId"]) {
    const {run, api, tick, byId, calls} = await session();
    await run("runDemo()");
    report(api, "approved", "running");
    api.agent.run[field] = "other";
    await tick();
    assert.equal(byId("result-heading").textContent, "运行状态未知");
    assert.equal(byId("agent-cancel").hidden, true);
    byId("agent-cancel").dispatchEvent(new Event("click"));
    assert.equal(calls.filter(c => c.path.endsWith("/cancel")).length, 0);
  }
});

test("a voluntary stop, failed run or missing terminal response is never a C refusal", async () => {
  for (const status of ["completed","failed","unknown"]) {
    const {run,api,tick,byId} = await session();
    await run("runDemo()");
    if (status === "unknown") api.agent.run.taskId = "other";
    else api.agent.run.status = status;
    await tick();
    assert.equal(run("demo.run.status"),status);
    assert.ok(!run("demo.run.result"));
    assert.match(byId("result-heading").textContent,/未下单|未提交订单|运行状态未知/);
  }
});

test("a reload on a recycled port drops the previous operator and allocation", async () => {
  const storage = new Map();
  await session(true, storage);
  assert.equal(storage.get("grad-allocation"),"first");
  storage.set("grad-allocation","retired");
  const {api,calls} = await session(true, storage);
  assert.ok(api.reloaded);
  assert.equal(storage.size,0);
  assert.ok(!calls.some(call => call.body));
});

test("failed refresh keeps known facts, a new allocation clears the session", async () => {
  const {run,api,byId} = await session();
  await run("runDemo()");
  report(api);
  await run("refresh()");
  api.task.id = "wrong";
  await run("refresh()");
  assert.equal(run("demo.run.steps.at(-1).execution.order.totalCents"),80000);
  assert.equal(byId("state-warning").hidden,false);
  api.allocation = "new";
  await run("refresh()");
  assert.ok(api.reloaded && api.removed);
});

test("limits stay exact to a cent", async () => {
  const {run} = await session();
  assert.equal(run('yuanToCents("90071992547409.91")'),Number.MAX_SAFE_INTEGER);
  for (const text of ["0","1.234","90071992547409.92","-2"]) assert.equal(run('yuanToCents("'+text+'")'),null);
});

test("inline feedback counts trimmed code points and blocks invalid purchases", async () => {
  const {run, byId, calls} = await session();
  const form = byId("demo-form");
  const edit = (field, value) => {
    form.elements[field].value = value;
    form.dispatchEvent(new Event("input"));
  };
  for (const goal of ["  ", "😀".repeat(301)]) {
    edit("goal", goal);
    assert.ok(byId("goal-error").textContent);
    assert.equal(byId("demo-run").disabled, true);
    await run("runDemo()");
  }
  edit("goal", " " + "😀".repeat(300) + " ");
  assert.equal(byId("goal-count").textContent, "300 / 300");
  assert.equal(byId("goal-error").textContent, "");
  edit("maxYuan", "1.234");
  assert.ok(byId("limit-error").textContent);
  assert.equal(byId("demo-run").disabled, true);
  await run("runDemo()");
  assert.equal(calls.filter(c => c.body).length, 0);
  edit("maxYuan", "1199.99");
  assert.equal(byId("limit-error").textContent, "");
  assert.equal(byId("catalog-items").children[1].comparison.textContent, "超出 0.01 元");
  assert.equal(byId("demo-run").disabled, false);
  await run("runDemo()");
  assert.equal(calls.find(c => c.path === "/api/demo/runs").body.goal, "😀".repeat(300));
});

test("run shortcuts appear only when their record or grant controls are available", async () => {
  const {run, byId, api} = await session();
  assert.equal(byId("view-record").hidden, true);
  assert.equal(byId("manage-grants").hidden, true);
  api.interceptor = path => {
    if (path === "/api/tasks") throw new Error("lost");
  };
  await run("runDemo()");
  assert.equal(byId("view-record").hidden, false);
  assert.equal(byId("manage-grants").hidden, true);
  assert.equal(byId("demo-feedback").textContent, "lost");
  api.interceptor = undefined;
  await run("runDemo()");
  assert.equal(byId("manage-grants").hidden, false);
  assert.equal(byId("demo-feedback").textContent, "");
});

test("invalid indexes, foreign evidence and changed steps cannot replace the original quote", async () => {
  const {api, run, tick, byId} = await session();
  await run("runDemo()");
  report(api, "quoted", "running");
  api.agent.run.result.index = 0;
  await tick();
  assert.match(byId("result-heading").textContent, /报价 800/);
  for (const damage of [
    r => r.result.index = 10,
    r => r.steps[2].execution.decision.taskId = "another",
    r => r.steps.reverse(),
  ]) {
    report(api);
    damage(api.agent.run);
    await tick();
    assert.match(byId("demo-hint").textContent, /读取失败/);
    assert.match(byId("result-heading").textContent, /报价 800/);
    assert.equal(byId("timeline").children.length, 2);
  }
  report(api);
  await tick();
  assert.equal(byId("timeline").children.length, 3);
  assert.equal(byId("result-code").textContent, "o1");
});

test("a new authorization cannot inherit an earlier receipt or its disclosure panel", async () => {
  const {api, run, tick, byId} = await session();
  await run("runDemo()");
  const previous = api.task.id;
  report(api);
  await tick();
  byId("demo-evidence").open = true;
  await run("runDemo()");
  assert.notEqual(api.task.id, previous);
  assert.equal(byId("demo-evidence").open, false);
  assert.equal(byId("timeline").children.length, 0);
  assert.equal(byId("result-code").textContent, "");
  assert.match(byId("agent-progress").textContent, /运行中/);
});
