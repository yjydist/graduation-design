import { useLayoutEffect, useRef } from "react";

/** Owns one user-triggered request at a time for a mounted route or form. */
export function useActionRequest(scopeKey: string | null) {
  const active = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    return () => {
      active.current?.abort();
      active.current = null;
    };
  }, [scopeKey]);

  return {
    begin(): AbortSignal | null {
      if (active.current) return null;
      const controller = new AbortController();
      active.current = controller;
      return controller.signal;
    },
    finish(signal: AbortSignal): void {
      if (active.current?.signal === signal) active.current = null;
    },
    cancel(): void {
      active.current?.abort();
      active.current = null;
    },
  };
}
