import { formatApiError, type FormattedApiError } from "@/lib/api-error";

/** Loads a keyed snapshot, with access to that key's last successful value for partial refreshes. */
export type ResourceLoader<T> = (signal: AbortSignal, key: string, previous: T | null) => Promise<T>;

export interface ResourceSnapshot<T> {
  data: T | null;
  error: FormattedApiError | null;
  loading: boolean;
  refreshing: boolean;
}

export interface PollingOptions<T> {
  intervalMs: number;
  shouldPoll: (data: T) => boolean;
  onSettled?: (data: T) => void;
}

/** Owns the request, timer, and snapshot for one committed resource key. */
export function createResource<T>(key: string | null) {
  let snapshot: ResourceSnapshot<T> = {
    data: null,
    error: null,
    loading: key !== null,
    refreshing: false,
  };
  let load: ResourceLoader<T> | undefined;
  let polling: PollingOptions<T> | undefined;
  let active = false;
  let inFlight: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let wasPolling = false;
  const listeners = new Set<() => void>();

  function publish(next: ResourceSnapshot<T>) {
    snapshot = next;
    listeners.forEach((listener) => listener());
  }

  function clearTimer() {
    clearTimeout(timer);
    timer = undefined;
  }

  function cancelRequest() {
    const request = inFlight;
    inFlight = undefined;
    request?.abort();
  }

  function accept(data: T, fromRequest: boolean) {
    const keepPolling = polling?.shouldPoll(data) ?? false;
    const settled = fromRequest && wasPolling && !keepPolling;
    wasPolling = keepPolling;
    publish({ data, error: null, loading: false, refreshing: false });

    if (active && inFlight === undefined && polling && keepPolling) {
      timer = setTimeout(refresh, polling.intervalMs);
    }
    if (active && settled) {
      polling?.onSettled?.(data);
    }
  }

  async function request(loader: ResourceLoader<T>, controller: AbortController, requestKey: string) {
    let data: T;
    try {
      data = await loader(controller.signal, requestKey, snapshot.data);
    } catch (error) {
      if (inFlight !== controller) return;
      inFlight = undefined;
      publish({
        data: snapshot.data,
        error: formatApiError(error),
        loading: false,
        refreshing: false,
      });
      return;
    }
    if (inFlight !== controller) return;
    inFlight = undefined;
    accept(data, true);
  }

  function refresh() {
    if (!active || key === null || !load || inFlight) return;
    clearTimer();
    const controller = new AbortController();
    inFlight = controller;
    publish({
      data: snapshot.data,
      error: snapshot.error,
      loading: snapshot.data === null && snapshot.error === null,
      refreshing: snapshot.data !== null || snapshot.error !== null,
    });
    void request(load, controller, key);
  }

  function update(updater: (current: T | null) => T) {
    if (!active) return;
    const data = updater(snapshot.data);
    clearTimer();
    cancelRequest();
    accept(data, false);
  }

  return {
    getSnapshot: () => snapshot,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    configure(loader: ResourceLoader<T>, options?: PollingOptions<T>) {
      load = loader;
      polling = options;
    },
    start() {
      active = key !== null;
      refresh();
      return () => {
        active = false;
        clearTimer();
        cancelRequest();
      };
    },
    refresh,
    update,
    replace(data: T) {
      update(() => data);
    },
  };
}
