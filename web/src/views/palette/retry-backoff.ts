// A failed search asked again by itself, with no Retry button (#39365, the main session's choice of 2026-12-23): after
// 5, 10 and 20 seconds, then every 30; never while the tab is in the background; another query starts again at none, and
// unmounting (closing the picker) stops it.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";

/** The waits before asking a failed search again, the last one repeating. */
export const RETRY_BACKOFF_MS = [5_000, 10_000, 20_000, 30_000] as const;

const onVisibility = (listener: () => void) => {
  document.addEventListener("visibilitychange", listener);
  return () => document.removeEventListener("visibilitychange", listener);
};
const pageShown = () => document.visibilityState !== "hidden";

/** Whether the tab is in front (not in the background). */
export function usePageShown(): boolean {
  return useSyncExternalStore(onVisibility, pageShown, () => true);
}

/** Calls `retry` while `failing`, each wait longer than the last for the same `key` (the query); the tries so far. */
export function useRetryBackoff(key: string, failing: boolean, retry: () => void): number {
  const shown = usePageShown();
  const [tries, setTries] = useState({ key, count: 0 });
  const count = tries.key === key ? tries.count : 0;
  const again = useRef(retry);
  again.current = retry;
  useEffect(() => {
    if (!failing || !shown) return;
    const id = setTimeout(() => {
      setTries({ key, count: count + 1 });
      again.current();
    }, RETRY_BACKOFF_MS[Math.min(count, RETRY_BACKOFF_MS.length - 1)]);
    return () => clearTimeout(id);
  }, [failing, shown, key, count]);
  return count;
}
