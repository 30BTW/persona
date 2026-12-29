import { useCallback, useLayoutEffect, useMemo, useReducer, useRef } from "react";
import type { NavRailTick } from "../../lib/nav-rail";
import type { UserInputIndex, UserInputPosition } from "../../lib/user-input-index";
import { MAX_INPUT_PREVIEWS, readInputPreviews } from "./input-navigation";

const NEIGHBORS = 4;

type PreviewSource = "rail" | "drawer";
interface PreviewRequest {
  controller: AbortController;
  ids: Set<string>;
  source: PreviewSource;
}

/** A rail owns one cache per history. Only missing positions near an explicitly previewed tick, or the few rows a merged
 *  stretch's card shows, are requested. */
export function useInputPreviews(mid: string, sid: string, scope: string, index: UserInputIndex | null,
  ticks: NavRailTick[], historyChanged: () => void, highlights = false) {
  const history = index?.history;
  const cache = useMemo(() => ({
    resolved: new Map<string, UserInputPosition | undefined>(),
    pending: new Set<string>(),
    failed: new Set<string>(),
    requests: new Set<PreviewRequest>(),
    unavailable: false,
    disposed: false,
  }), [mid, sid, scope, history]);
  const [, changed] = useReducer((n: number) => n + 1, 0);
  const latest = useRef({ mid, sid, index, ticks, historyChanged, highlights });
  latest.current = { mid, sid, index, ticks, historyChanged, highlights };
  useLayoutEffect(() => {
    cache.disposed = false;
    return () => {
      cache.disposed = true;
      for (const entry of cache.requests) entry.controller.abort();
      cache.requests.clear();
      cache.pending.clear();
      cache.failed.clear();
    };
  }, [cache]);

  const startRead = useCallback((positions: UserInputPosition[], source: PreviewSource): Promise<void> | undefined => {
    const { mid: reqMid, sid: reqSid, index: reqIndex, historyChanged: reqHistoryChanged, highlights: reqHighlights } = latest.current;
    if (!reqIndex || !positions.length || cache.disposed || cache.unavailable) return;
    const entry: PreviewRequest = {
      controller: new AbortController(),
      ids: new Set(positions.map(({ id }) => id)),
      source,
    };
    cache.requests.add(entry);
    for (const id of entry.ids) {
      cache.pending.add(id);
      cache.failed.delete(id);
    }
    changed();
    return (async () => {
      try {
        for (let offset = 0; offset < positions.length; offset += MAX_INPUT_PREVIEWS) {
          if (entry.controller.signal.aborted || cache.disposed || cache.unavailable) break;
          const batch = positions.slice(offset, offset + MAX_INPUT_PREVIEWS);
          try {
            const results = await readInputPreviews(reqMid, reqSid, batch, reqIndex.history, entry.controller.signal, reqHighlights);
            if (entry.controller.signal.aborted || cache.disposed || cache.unavailable) break;
            if (results === "unsupported" || results === "stale") {
              cache.unavailable = true;
              if (results === "stale") reqHistoryChanged();
              break;
            }
            // Omitted positions also settle, so moving over them again costs no read.
            for (const { id } of batch) cache.resolved.set(id, undefined);
            for (const input of results) cache.resolved.set(input.id, input);
          } catch {
            if (!entry.controller.signal.aborted && !cache.disposed) {
              for (const { id } of batch) cache.failed.add(id);
            }
          } finally {
            if (!entry.controller.signal.aborted && !cache.disposed) {
              for (const { id } of batch) {
                entry.ids.delete(id);
                cache.pending.delete(id);
              }
              changed();
            }
          }
        }
      } finally {
        cache.requests.delete(entry);
        if (!entry.controller.signal.aborted && !cache.disposed && entry.ids.size > 0) {
          for (const id of entry.ids) cache.pending.delete(id);
          entry.ids.clear();
          changed();
        }
      }
    })();
  }, [cache]);

  const collectPositions = useCallback((ats: readonly number[], retry: boolean): UserInputPosition[] => {
    if (cache.unavailable) return [];
    const { index: curIndex, ticks: curTicks } = latest.current;
    if (!curIndex) return [];
    const seen = new Set<string>();
    const positions: UserInputPosition[] = [];
    for (const at of ats) {
      const input = curIndex.inputs[at];
      if (!input || !curTicks[at]?.loadPreview || seen.has(input.id) || cache.resolved.has(input.id) || cache.pending.has(input.id)) continue;
      if (!retry && cache.failed.has(input.id)) continue;
      seen.add(input.id);
      positions.push(input);
    }
    return positions;
  }, [cache]);

  /** Explicit hover/focus on the rail recovers transient single-turn failures while still deduplicating pending reads. */
  const loadPreview = useCallback(async (at: number, retry = true) => {
    const { index: curIndex, ticks: curTicks } = latest.current;
    const target = curIndex?.inputs[at];
    if (!curIndex || !target || !curTicks[at]?.loadPreview || cache.unavailable || cache.resolved.has(target.id) || cache.pending.has(target.id) || (!retry && cache.failed.has(target.id))) return;
    const start = Math.max(0, at - NEIGHBORS);
    const positions = cache.failed.has(target.id)
      ? [target]
      : curIndex.inputs.slice(start, at + NEIGHBORS + 1).filter(({ id }, i) =>
          curTicks[start + i]?.loadPreview && !cache.resolved.has(id) && !cache.pending.has(id) && !cache.failed.has(id));
    await startRead(positions, "rail");
  }, [cache, startRead]);

  /** Exactly these positions in one read, no neighbours: a merged stretch's few rows. A failed one is asked again unless retry is false. */
  const loadPreviews = useCallback(async (ats: readonly number[], retry = true) => {
    await startRead(collectPositions(ats, retry), "rail");
  }, [collectPositions, startRead]);

  /** Drawer-owned preview read: stops automatically re-reading failed items unless retry is true, and returns false when no read started. */
  const loadDrawerPreviews = useCallback((ats: readonly number[], retry = false): boolean | Promise<void> => {
    return startRead(collectPositions(ats, retry), "drawer") ?? false;
  }, [collectPositions, startRead]);

  /** Abort in-flight drawer reads (leaving rail reads intact) and clear failed markers when the drawer closes or resets. */
  const resetDrawerPreviews = useCallback(() => {
    let dirty = false;
    for (const entry of [...cache.requests]) {
      if (entry.source !== "drawer") continue;
      cache.requests.delete(entry);
      for (const id of entry.ids) cache.pending.delete(id);
      entry.controller.abort();
      dirty = true;
    }
    if (cache.failed.size > 0) {
      cache.failed.clear();
      dirty = true;
    }
    if (dirty) changed();
  }, [cache]);

  return {
    loadPreview,
    loadPreviews,
    loadDrawerPreviews,
    resetDrawerPreviews,
    previewAt: (at: number) => {
      const id = index?.inputs[at]?.id;
      if (!id || !ticks[at]?.loadPreview) return;
      return {
        excerpt: cache.resolved.get(id),
        loading: !cache.unavailable && !cache.resolved.has(id) && !cache.failed.has(id),
        failed: cache.failed.has(id),
        settled: cache.resolved.has(id),
      };
    },
  };
}
