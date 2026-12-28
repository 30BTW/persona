// A domain space's conversations (#13500), read as the health page reads its own (modules/health/Health.tsx): the
// default manager's list for the space, with the live sessions of the space's computer merged in for their titles and
// last lines, read again on every hello.
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { noteConversation } from "../../lib/manager-choice";
import { onHubEvent, useStore } from "../../lib/store";
import { listSpaceConversations, spaceConversationsBackoffError, spaceConversationsBackoffMs } from "../../lib/tracks";
import type { Session } from "../../lib/types";
import { newestFirst } from "../assistant/conversations";

interface SpaceConversationsState {
  scope: string;
  list: Session[] | null;
  mid: string | undefined;
  error: string;
}

const emptyState = (scope: string): SpaceConversationsState => ({
  scope,
  list: null,
  mid: undefined,
  error: "",
});

/** The space's open conversations, newest first (null until read), the computer they run on, and why the list could
 *  not be read. */
export function useSpaceConversations(slug: string) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([owner, slug]);
  const [state, setState] = useState<SpaceConversationsState>(() => emptyState(scopeKey));
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const seq = useRef(0);
  const loadedRef = useRef(false);
  const abortRef = useRef<AbortController | null>(null);
  const retryTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const load = useCallback(async (force = false) => {
    const epoch = scopeEpochRef.current;
    const isScopeLive = () =>
      mountedRef.current && epoch === scopeEpochRef.current && credentialOwner() === owner;
    if (!isScopeLive()) return;

    if (!force) {
      const wait = spaceConversationsBackoffMs(slug);
      if (wait > 0) {
        if (!loadedRef.current) {
          const msg = spaceConversationsBackoffError(slug);
          if (msg && isScopeLive()) {
            setState((prev) => (prev.scope === scopeKey ? { ...prev, error: msg } : { ...emptyState(scopeKey), error: msg }));
          }
        }
        if (retryTimer.current === undefined) {
          retryTimer.current = setTimeout(() => {
            retryTimer.current = undefined;
            if (isScopeLive()) void load(false);
          }, wait);
        }
        return;
      }
    }
    if (retryTimer.current !== undefined) {
      clearTimeout(retryTimer.current);
      retryTimer.current = undefined;
    }
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    const n = ++seq.current;
    try {
      const a = await listSpaceConversations(slug, { signal: ac.signal, force });
      if (!isScopeLive() || ac.signal.aborted || n !== seq.current) return;
      loadedRef.current = true;
      for (const c of a.conversations ?? []) noteConversation(c.session_id, undefined);
      setState({
        scope: scopeKey,
        list: a.conversations ?? [],
        mid: a.machine_id || undefined,
        error: "",
      });
    } catch (e) {
      if (!isScopeLive() || ac.signal.aborted || n !== seq.current || isAbort(e)) return;
      const msg = errorText(e);
      setState((prev) => (prev.scope === scopeKey ? { ...prev, error: msg } : { ...emptyState(scopeKey), error: msg }));
    }
  }, [owner, scopeKey, slug]);

  useEffect(() => {
    scopeEpochRef.current += 1;
    const epoch = scopeEpochRef.current;
    loadedRef.current = false;
    setState((prev) => (prev.scope === scopeKey && prev.list === null && prev.mid === undefined && prev.error === "" ? prev : emptyState(scopeKey)));
    void load(false);
    const stop = onHubEvent("hello", () => {
      if (mountedRef.current && epoch === scopeEpochRef.current && credentialOwner() === owner) {
        void load(false);
      }
    });
    return () => {
      scopeEpochRef.current += 1;
      seq.current += 1;
      stop();
      abortRef.current?.abort();
      abortRef.current = null;
      if (retryTimer.current !== undefined) {
        clearTimeout(retryTimer.current);
        retryTimer.current = undefined;
      }
    };
  }, [load, owner, scopeKey]);

  const inScope = state.scope === scopeKey;
  const list = inScope ? state.list : null;
  const mid = inScope ? state.mid : undefined;
  const error = inScope ? state.error : "";
  const live = useStore((s) => (mid ? s.sessions[mid] : undefined));
  const merged = useMemo(() => mergeSpace(list, live, slug), [list, live, slug]);
  const reload = useCallback(() => load(true), [load]);
  return { list: merged, mid, error, reload };
}

/** `list` with the live sessions of the space (`space` equal to its slug) laid over it, archived ones left out. */
export function mergeSpace(list: readonly Session[] | null, live: readonly Session[] | undefined, slug: string): Session[] | null {
  if (!list) return null;
  const by = new Map(list.map((s) => [s.session_id, s]));
  for (const s of live ?? []) if (s.space === slug) by.set(s.session_id, { ...by.get(s.session_id), ...s });
  return newestFirst([...by.values()].filter((s) => !s.archived));
}
