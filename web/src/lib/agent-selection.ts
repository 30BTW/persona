// Lightweight multi-select state and React context for Web Agents lists.
// Stays minimal on the first screen; batch copy, toasts, and execution live in lazy-loaded chunks.
import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from "react";
import type { Session } from "./types";
import { agentSelectionDomKey, agentSelectionKey, isSelectableAgentSession } from "./agent-selection-key";
import { AgentSelectionContext, useAgentSelection, type AgentSelectionController, type AgentSelectionPruneEvent } from "./agent-selection-context";

export { agentSelectionDomKey, agentSelectionKey, isSelectableAgentSession, AgentSelectionContext, useAgentSelection };
export type { AgentSelectionController, AgentSelectionPruneEvent };

export interface UseAgentSelectionOptions {
  disabled?: boolean;
  visibleSessions?: readonly Session[];
  scopeKey?: string;
}

export function useAgentSelectionState(options: UseAgentSelectionOptions = {}): AgentSelectionController {
  const { disabled = false, visibleSessions, scopeKey } = options;
  const [active, setActive] = useState(false);
  const [busy, setBusyState] = useState(false);
  const [selected, setSelected] = useState<Map<string, Session>>(() => new Map());
  const [reportedVisible, setReportedVisible] = useState<readonly Session[] | null>(null);
  const [prunedEvent, setPrunedEvent] = useState<AgentSelectionPruneEvent | null>(null);
  const [scopeVersion, setScopeVersion] = useState(0);
  const [hiddenVersion, setHiddenVersion] = useState(0);

  const busyRef = useRef(busy);
  busyRef.current = busy;
  const setBusy = useCallback((next: boolean) => {
    busyRef.current = next;
    setBusyState(next);
  }, []);
  const disabledRef = useRef(disabled);
  disabledRef.current = disabled;
  const selectedRef = useRef(selected);
  selectedRef.current = selected;
  const pruneSeqRef = useRef(0);

  const setVisibleSessions = useCallback((sessions: readonly Session[] | null) => {
    setReportedVisible((prev) => {
      if (prev === sessions) return prev;
      if (prev && sessions && prev.length === sessions.length) {
        let same = true;
        for (let i = 0; i < prev.length; i++) {
          if (prev[i] !== sessions[i]) {
            same = false;
            break;
          }
        }
        if (same) return prev;
      }
      return sessions;
    });
  }, []);

  const effectiveVisibleSessions = visibleSessions ?? reportedVisible ?? undefined;

  const visibleMap = useMemo(() => {
    if (!effectiveVisibleSessions) return null;
    const map = new Map<string, Session>();
    for (const s of effectiveVisibleSessions) {
      if (isSelectableAgentSession(s)) map.set(agentSelectionKey(s), s);
    }
    return map;
  }, [effectiveVisibleSessions]);

  const visibleMapRef = useRef(visibleMap);
  visibleMapRef.current = visibleMap;

  useEffect(() => {
    if (!disabled || !active) return;
    setActive(false);
    const empty = new Map<string, Session>();
    selectedRef.current = empty;
    setSelected(empty);
    setPrunedEvent(null);
  }, [disabled, active]);

  useEffect(() => {
    if (!active || busy || !visibleMap) return;
    const prev = selectedRef.current;
    if (prev.size === 0) return;
    let removed = 0;
    let changed = false;
    const next = new Map<string, Session>();
    for (const [key, oldRow] of prev) {
      const fresh = visibleMap.get(key);
      if (!fresh) {
        removed++;
        changed = true;
      } else {
        if (fresh !== oldRow) changed = true;
        next.set(key, fresh);
      }
    }
    if (changed) {
      selectedRef.current = next;
      setSelected(next);
    }
    if (removed > 0) {
      setPrunedEvent({ kind: "hidden", count: removed, seq: ++pruneSeqRef.current });
      setHiddenVersion((v) => v + 1);
    }
  }, [active, busy, visibleMap]);

  const settledScopeRef = useRef(scopeKey);
  useEffect(() => {
    if (settledScopeRef.current === scopeKey) return;
    if (busy) return;
    settledScopeRef.current = scopeKey;
    setScopeVersion((v) => v + 1);
    if (!active || visibleMap) return;
    const prev = selectedRef.current;
    if (prev.size === 0) return;
    const count = prev.size;
    const empty = new Map<string, Session>();
    selectedRef.current = empty;
    setSelected(empty);
    setPrunedEvent({ kind: "scope", count, seq: ++pruneSeqRef.current });
  }, [scopeKey, active, busy, visibleMap]);

  const enter = useCallback((s: Session) => {
    if (disabledRef.current || !isSelectableAgentSession(s)) return;
    const key = agentSelectionKey(s);
    setPrunedEvent(null);
    setActive(true);
    setSelected((prev) => {
      const next = new Map(prev);
      next.set(key, s);
      selectedRef.current = next;
      return next;
    });
  }, []);

  const toggle = useCallback((s: Session) => {
    if (busyRef.current || !isSelectableAgentSession(s)) return;
    const key = agentSelectionKey(s);
    setPrunedEvent(null);
    setSelected((prev) => {
      const next = new Map(prev);
      if (next.has(key)) next.delete(key);
      else next.set(key, s);
      selectedRef.current = next;
      return next;
    });
  }, []);

  const removeKeys = useCallback((keys: readonly string[]) => {
    if (!keys.length) return;
    setSelected((prev) => {
      if (!prev.size) return prev;
      let changed = false;
      const next = new Map(prev);
      for (const k of keys) {
        if (next.delete(k)) changed = true;
      }
      if (!changed) return prev;
      selectedRef.current = next;
      return next;
    });
  }, []);

  const clear = useCallback(() => {
    if (busyRef.current) return;
    setPrunedEvent(null);
    const empty = new Map<string, Session>();
    selectedRef.current = empty;
    setSelected((prev) => (prev.size ? empty : prev));
  }, []);

  const exit = useCallback(() => {
    if (busyRef.current) return;
    setActive(false);
    setPrunedEvent(null);
    const empty = new Map<string, Session>();
    selectedRef.current = empty;
    setSelected((prev) => (prev.size ? empty : prev));
  }, []);

  const clearPrunedEvent = useCallback(() => setPrunedEvent(null), []);

  const isSelected = useCallback(
    (s: Pick<Session, "machine_id" | "session_id">) => selected.has(agentSelectionKey(s)),
    [selected],
  );

  const lookupSession = useCallback((mid: string, sid: string): Session | undefined => {
    return visibleMapRef.current?.get(`${mid}\u0000${sid}`);
  }, []);

  const isVisible = useCallback((s: Pick<Session, "machine_id" | "session_id">): boolean => {
    const map = visibleMapRef.current;
    return !map || map.has(agentSelectionKey(s));
  }, []);

  useEffect(() => {
    if (!active) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented || busyRef.current) return;
      if (document.querySelector('[role="dialog"], [role="alertdialog"], [role="menu"]')) return;
      e.preventDefault();
      e.stopPropagation();
      setActive(false);
      setPrunedEvent(null);
      const empty = new Map<string, Session>();
      selectedRef.current = empty;
      setSelected(empty);
    };
    window.addEventListener("keydown", onKeyDown, true);
    return () => window.removeEventListener("keydown", onKeyDown, true);
  }, [active]);

  const onRowKey = useCallback((e: ReactKeyboardEvent, s: Session) => {
    if (e.key !== " " && e.key !== "Enter") return;
    e.preventDefault();
    e.stopPropagation();
    toggle(s);
  }, [toggle]);

  return useMemo<AgentSelectionController>(
    () => ({
      active: active && !disabled,
      busy,
      selected,
      count: selected.size,
      isSelected,
      enter,
      toggle,
      removeKeys,
      clear,
      exit,
      setBusy,
      lookupSession,
      setVisibleSessions,
      isVisible,
      prunedEvent,
      clearPrunedEvent,
      scopeVersion,
      hiddenVersion,
      onRowKey,
    }),
    [active, disabled, busy, selected, isSelected, enter, toggle, removeKeys, clear, exit, setBusy, lookupSession, setVisibleSessions, isVisible, prunedEvent, clearPrunedEvent, scopeVersion, hiddenVersion, onRowKey],
  );
}
