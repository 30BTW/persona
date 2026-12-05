import { useEffect, useRef, useState } from "react";
import { api, ApiError } from "./api";
import { extRoot } from "./extension-api";
import { EXTENSIONS_CHANGED, type QuickPrompt } from "./extension-prompts";
import { afterFirstMessages } from "./first-screen-gate";
import { latestRequest, visiblePoll } from "./visible-poll";
import { onHubEvent, useStore } from "./store";

const EMPTY: never[] = [];

// Declarative lists refresh on reconnect, visibility and local extension changes, never while the page is hidden.
export function useDeclaredResult<T>(
  path: string, key: string, refreshMs = 0, options?: { need?: boolean; skip?: boolean },
): { items: T[]; loaded: boolean } {
  const skip = options?.skip ?? false;
  const enabled = useStore((s) => s.features.includes("extensions") || s.features.includes("plugins")) && !skip;
  const known = useStore((s) => s.conn === "online");
  const [items, setItems] = useState<T[]>([]);
  const [loaded, setLoaded] = useState(false);
  const ready = useRef(false);
  const pending = useRef<(() => void) | null>(null);
  const need = options?.need;
  const defer = need !== undefined;
  useEffect(() => {
    if (!enabled) { setItems([]); setLoaded(false); return; }
    let stop: (() => void) | undefined;
    const start = () => {
      pending.current = null;
      ready.current = true;
      const request = latestRequest<Record<string, T[]>>(
        (r) => { setItems(Array.isArray(r[key]) ? r[key] : []); setLoaded(true); },
        (e) => { if (e instanceof ApiError && e.status === 404) { setItems([]); setLoaded(true); } },
      );
      const load = () => { if (document.visibilityState !== "hidden") void request.run(() => api<Record<string, T[]>>(`${extRoot()}/-/${path}`)); };
      const stopPoll = visiblePoll(load, refreshMs, {
        visible: () => document.visibilityState !== "hidden",
        subscribe: (fn) => { document.addEventListener("visibilitychange", fn); return () => document.removeEventListener("visibilitychange", fn); },
      });
      const off = onHubEvent("hello", load);
      window.addEventListener(EXTENSIONS_CHANGED, load);
      stop = () => { request.dispose(); off(); stopPoll(); window.removeEventListener(EXTENSIONS_CHANGED, load); };
    };
    if (!defer || ready.current) start();
    else {
      // The first read covers refresh hints received while the transcript is loading.
      pending.current = start;
      void afterFirstMessages().then(() => { if (pending.current === start) start(); });
    }
    return () => { pending.current = null; stop?.(); };
  }, [enabled, path, key, refreshMs, defer]);
  useEffect(() => { if (need) pending.current?.(); }, [enabled, need]);
  // A skipped catalog has no answer even when the hub is online.
  return { items: enabled ? items : EMPTY, loaded: !skip && (enabled ? loaded : known) };
}

export function useDeclaredList<T>(path: string, key: string): T[] { return useDeclaredResult<T>(path, key).items; }
export function useQuickPrompts(need: boolean): QuickPrompt[] {
  return useDeclaredResult<QuickPrompt>("prompts", "prompts", 0, { need }).items;
}
