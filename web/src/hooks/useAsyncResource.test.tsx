// @vitest-environment jsdom

import { act, StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { usePollingResource } from "./usePollingResource";

it("releases requests when React commits a new key or unmounts the caller", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.useFakeTimers();
  const host = document.createElement("div");
  const root = createRoot(host);
  const requests: Array<{
    id: string;
    signal: AbortSignal;
    complete: (value: string) => void;
  }> = [];
  const load = (signal: AbortSignal, id: string) => new Promise<string>((complete) => {
    requests.push({ id, signal, complete });
  });
  const onSettled = vi.fn();

  function Probe({ id }: { id: string }) {
    const resource = usePollingResource(id, load, {
      intervalMs: 2500,
      shouldPoll: (value) => value === "pending",
      onSettled,
    });
    return <p>{resource.data ?? "loading"}</p>;
  }

  try {
    await act(async () => root.render(<StrictMode><Probe id="old" /></StrictMode>));
    expect(requests[0]?.signal.aborted).toBe(true);
    expect(requests[1]?.signal.aborted).toBe(false);
    await act(async () => {
      requests[1]?.complete("pending");
      await vi.advanceTimersByTimeAsync(2500);
    });
    expect(host.textContent).toBe("pending");
    expect(requests[2]?.id).toBe("old");

    await act(async () => root.render(<StrictMode><Probe id="new" /></StrictMode>));
    expect(host.textContent).toBe("loading");
    expect(requests[2]?.signal.aborted).toBe(true);
    expect(requests[3]?.id).toBe("new");

    await act(async () => {
      requests[3]?.complete("new view");
      requests[2]?.complete("old terminal response");
    });
    expect(host.textContent).toBe("new view");
    expect(onSettled).not.toHaveBeenCalled();

    await act(async () => root.render(<StrictMode><Probe id="unmounting" /></StrictMode>));
  } finally {
    await act(async () => root.unmount());
    vi.useRealTimers();
    vi.unstubAllGlobals();
  }
  expect(requests[4]?.signal.aborted).toBe(true);
});
