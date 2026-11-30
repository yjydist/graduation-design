import type { PollingOptions, ResourceLoader } from "./resource";
import { useAsyncResource } from "./useAsyncResource";

/** Starts the next poll after the previous response. Reports a polling-to-terminal transition once. */
export function usePollingResource<T>(
  key: string | null,
  load: ResourceLoader<T>,
  options: PollingOptions<T>,
) {
  return useAsyncResource(key, load, options);
}
