import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createResource } from "./resource";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  return { promise, resolve, reject };
}

describe("keyed resource lifecycle", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("waits a full interval after a slow response and coalesces manual refreshes during a poll", async () => {
    const first = deferred<string>();
    const second = deferred<string>();
    const loader = vi.fn().mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
    const onSettled = vi.fn();
    const resource = createResource<string>("key");
    resource.configure(loader, {
      intervalMs: 2500,
      shouldPoll: (value) => value === "pending",
      onSettled,
    });
    const cleanup = resource.start();

    expect(resource.getSnapshot().loading).toBe(true);
    await vi.advanceTimersByTimeAsync(7500);
    expect(loader).toHaveBeenCalledTimes(1);
    first.resolve("pending");
    await vi.advanceTimersByTimeAsync(2499);
    expect(loader).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(loader).toHaveBeenCalledTimes(2);
    expect(resource.getSnapshot()).toMatchObject({ data: "pending", loading: false, refreshing: true });
    resource.refresh();
    await vi.advanceTimersByTimeAsync(5000);
    expect(loader).toHaveBeenCalledTimes(2);

    second.resolve("confirmed");
    await vi.advanceTimersByTimeAsync(10000);
    expect(resource.getSnapshot()).toMatchObject({ data: "confirmed", refreshing: false });
    expect(onSettled).toHaveBeenCalledExactlyOnceWith("confirmed");
    expect(loader).toHaveBeenCalledTimes(2);
    cleanup();
  });

  it("cancels the previous key and ignores its out-of-order response and terminal callback", async () => {
    const pendingOldResponse = deferred<string>();
    const oldLoader = vi.fn<(signal: AbortSignal) => Promise<string>>()
      .mockResolvedValueOnce("pending")
      .mockReturnValueOnce(pendingOldResponse.promise);
    const onSettled = vi.fn();
    const previous = createResource<string>("previous ID");
    previous.configure(oldLoader, {
      intervalMs: 2500,
      shouldPoll: (value) => value === "pending",
      onSettled,
    });
    const closePrevious = previous.start();
    await vi.advanceTimersByTimeAsync(2500);
    closePrevious();

    const current = createResource<string>("next ID");
    current.configure(async () => "next ID");
    const closeCurrent = current.start();
    await vi.advanceTimersByTimeAsync(0);
    pendingOldResponse.resolve("old terminal result");
    await vi.advanceTimersByTimeAsync(5000);

    expect(oldLoader.mock.calls[1]?.[0].aborted).toBe(true);
    expect(previous.getSnapshot().data).toBe("pending");
    expect(current.getSnapshot().data).toBe("next ID");
    expect(onSettled).not.toHaveBeenCalled();
    closeCurrent();
  });

  it("clears future polls on unmount and ignores late errors from aborted requests", async () => {
    const lateError = deferred<string>();
    const loader = vi.fn<(signal: AbortSignal) => Promise<string>>()
      .mockResolvedValueOnce("pending")
      .mockReturnValueOnce(lateError.promise);
    const resource = createResource<string>("key");
    resource.configure(loader, { intervalMs: 2500, shouldPoll: () => true });

    const cleanup = resource.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(vi.getTimerCount()).toBe(1);
    cleanup();
    expect(vi.getTimerCount()).toBe(0);

    const unmount = resource.start();
    const beforeUnmount = resource.getSnapshot();
    unmount();
    lateError.reject(new Error("late error"));
    await vi.advanceTimersByTimeAsync(5000);
    expect(loader.mock.calls[1]?.[0].aborted).toBe(true);
    expect(loader).toHaveBeenCalledTimes(2);
    expect(resource.getSnapshot()).toBe(beforeUnmount);
  });

  it("retains data alongside a formatted refresh error and adopts a mutation before a stale read settles", async () => {
    const obsolete = deferred<string>();
    const loader = vi.fn<(signal: AbortSignal) => Promise<string>>()
      .mockResolvedValueOnce("saved version")
      .mockRejectedValueOnce(new Error("refresh failed"))
      .mockReturnValueOnce(obsolete.promise);
    const resource = createResource<string>("key");
    resource.configure(loader);
    const cleanup = resource.start();
    await vi.advanceTimersByTimeAsync(0);

    resource.refresh();
    await vi.advanceTimersByTimeAsync(0);
    expect(resource.getSnapshot()).toMatchObject({
      data: "saved version",
      error: { message: "refresh failed" },
      loading: false,
      refreshing: false,
    });

    resource.refresh();
    resource.update((current) => `${current} plus newer write`);
    obsolete.resolve("obsolete version");
    await vi.advanceTimersByTimeAsync(0);
    expect(loader.mock.calls[2]?.[0].aborted).toBe(true);
    expect(resource.getSnapshot()).toMatchObject({ data: "saved version plus newer write", error: null });
    cleanup();
  });
});
