// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { ErrorBoundary } from "./ErrorBoundary";

it("renders a fallback after a render error and remounts its children on retry", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const host = document.body.appendChild(document.createElement("div"));
  const onCaughtError = vi.fn();
  const root = createRoot(host, { onCaughtError });
  let fail = true;

  function View() {
    if (fail) throw new Error("broken response");
    return <p>工作台内容</p>;
  }

  try {
    await act(async () => root.render(<ErrorBoundary><View /></ErrorBoundary>));
    expect(onCaughtError).toHaveBeenCalled();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("页面发生异常");
    fail = false;
    await act(async () => host.querySelector("button")?.click());
    expect(host.textContent).toContain("工作台内容");
    expect(host.querySelector('[role="alert"]')).toBeNull();
  } finally {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  }
});
