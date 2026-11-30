import { useLayoutEffect, useMemo, useSyncExternalStore } from "react";
import { createResource, type PollingOptions, type ResourceLoader } from "./resource";

/** Loads a keyed resource. Refresh retains the last data, and a null key disables loading. */
export function useAsyncResource<T>(
  key: string | null,
  load: ResourceLoader<T>,
  polling?: PollingOptions<T>,
) {
  const resource = useMemo(() => createResource<T>(key), [key]);
  const snapshot = useSyncExternalStore(
    resource.subscribe,
    resource.getSnapshot,
    resource.getSnapshot,
  );

  useLayoutEffect(() => {
    resource.configure(load, polling);
  }, [resource, load, polling]);

  useLayoutEffect(() => resource.start(), [resource]);

  return {
    ...snapshot,
    refresh: resource.refresh,
    replace: resource.replace,
    update: resource.update,
  };
}
