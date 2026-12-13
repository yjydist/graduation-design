import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { runInNewContext } from "node:vm";

test("selecting a different product invalidates the saved quote", async () => {
  const product = new EventTarget();
  product.value = "P1";
  const form = Object.assign(new EventTarget(), {
    elements: { product, oldActor: new EventTarget() },
    querySelectorAll: () => [product],
  });
  const order = new EventTarget();
  const controls = new Map([["demo-form", form], ["replace-form", form], ["demo-order", order]]);
  const calls = [];
  const context = {
    document: { getElementById: id => controls.get(id) ?? new EventTarget() },
    location: { hash: "" }, URLSearchParams, EventSource: EventTarget,
    setInterval() {}, setTimeout() {}, sessionStorage: { getItem() {} },
    fetch(path) {
      if (path.startsWith("/api/state")) return new Promise(() => {});
      calls.push(path);
      return { ok: true, json: async () => ({
        decision: { decisionId: "quote" }, quote: { productId: "P1", quoteId: "q1" },
      }) };
    },
  };
  const source = readFileSync(new URL("./static/app.js", import.meta.url), "utf8");
  await runInNewContext(source + `\ndemo = {actor: "B1", taskId: "task"};
    executeDemo("quote").then(renderDemoControls);`, context);
  assert.equal(order.disabled, false);
  for (const id of ["P2", "P1"]) {
    product.value = id;
    product.dispatchEvent(new Event("change"));
    assert.equal(order.disabled, true);
    await runInNewContext('executeDemo("order")', context);
  }
  assert.deepEqual(calls, ["/api/demo/quote"]);
});
