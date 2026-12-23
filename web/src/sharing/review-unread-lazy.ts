// Lazy entry for external-review unread count so review-unread.ts and review-list.ts stay off
// the cold first screen while the opt-in external-review module is disabled (FIRST_SCREEN_BUDGET).
import { useEffect, useSyncExternalStore } from "react";

type ReviewUnreadModule = typeof import("./review-unread");

let loaded: ReviewUnreadModule | null = null;
let loading: Promise<ReviewUnreadModule> | null = null;
const subscribers = new Set<() => void>();
let activeCount = 0;
let releaseUpstream: (() => void) | null = null;

function emit() {
  for (const fn of subscribers) fn();
}

function attachModule(mod: ReviewUnreadModule) {
  if (activeCount <= 0 || releaseUpstream) return;
  releaseUpstream = mod.subscribeReviewsUnread(emit);
  emit();
}

function retain() {
  activeCount++;
  if (activeCount !== 1) return;
  if (loaded) {
    attachModule(loaded);
    return;
  }
  if (!loading) {
    loading = import("./review-unread").then(
      (mod) => {
        loaded = mod;
        loading = null;
        attachModule(mod);
        return mod;
      },
      (err) => {
        loading = null;
        throw err;
      },
    );
  }
  void loading.catch(() => {
    // Non-fatal: keep count at 0 if chunk fails to load; next enable/mount retries.
  });
}

function release() {
  activeCount = Math.max(0, activeCount - 1);
  if (activeCount > 0) return;
  releaseUpstream?.();
  releaseUpstream = null;
}

/** Subscribes to unread review comments only when `enabled`, dynamically loading review-unread on first enable. */
export function useLazyReviewsUnread(enabled = true): number {
  const count = useSyncExternalStore(
    (cb) => {
      subscribers.add(cb);
      return () => {
        subscribers.delete(cb);
      };
    },
    () => (enabled && loaded ? loaded.getReviewsUnread() : 0),
    () => 0,
  );
  useEffect(() => {
    if (!enabled) return;
    retain();
    return release;
  }, [enabled]);
  return enabled ? count : 0;
}

export function resetLazyReviewsUnreadForTest() {
  releaseUpstream?.();
  releaseUpstream = null;
  activeCount = 0;
  loaded = null;
  loading = null;
  emit();
}
