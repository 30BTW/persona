// Shared coordination for "Locate current conversation in sidebar" across both classic Sidebar and SidebarDerived.
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../i18n";
import { clearSidebarLocate, getPendingSidebarLocate, onSidebarLocate, botRowKey, type SidebarLocateRequest } from "./sidebar-api";
import { toast } from "../ui/atoms";

export type LocateAvailability = "pending" | "present" | "hidden-by-filter" | "missing";

export interface AgentsLocateMissInput {
  /** Known target metadata from the store or displayed list, if any. */
  target?: { hidden_by_directory?: boolean; session_hidden?: boolean; hidden_in_agents?: boolean; archived?: boolean };
  /** Opt-in: hidden sessions are currently revealed in the Agents sidebar. */
  includeHidden?: boolean;
  /** Target is a BotMux session excluded by the active BotMux-hide preference. */
  botmuxExcluded: boolean;
  /** Target's machine is excluded by an active machine dimension filter (and is not an in-flight launch). */
  machineExcluded: boolean;
  /** Any list filter is active (BotMux hide, dimension filter, quick filter, machine tab, local-only). */
  anyFilter: boolean;
  /** Target appears in the currently held session roster (`all` or `every`), meaning a filter or grouping hid it. */
  inRoster: boolean;
  /** Fresh list data has arrived (`useFullAgentSessions().loaded`). */
  loaded: boolean;
  /** Currently displaying a kept display snapshot rather than the fresh list. */
  fromSnapshot: boolean;
  /** Fresh list or required grouping module failed to load (`hubUnreachable`, `listError`, `agentRepos.error`). */
  listFailed: boolean;
  /** List is still showing a non-error loading note (e.g. pending to-dos, repo module, chat-list chunk). */
  listPending: boolean;
}

/** Resolves what an Agents list should report for an explicit locate target that is not currently visible (#41657).
 *  Returns `null` while waiting for fresh data or grouping inputs, `"hidden-by-filter"` when an active filter or
 *  list rule excludes it, or `"missing"` when the fresh list has no row or failed to load. */
export function resolveAgentsLocateMiss(input: AgentsLocateMissInput): "hidden-by-filter" | "missing" | null {
  if (input.botmuxExcluded || input.machineExcluded) return "hidden-by-filter";
  if (input.target && ((!input.includeHidden && (input.target.hidden_by_directory || input.target.session_hidden)) || input.target.hidden_in_agents || input.target.archived)) {
    return input.anyFilter ? "hidden-by-filter" : "missing";
  }
  if (input.listFailed) return input.inRoster ? "hidden-by-filter" : "missing";
  if (!input.loaded || input.fromSnapshot || input.listPending) return null;
  return input.anyFilter || input.inRoster ? "hidden-by-filter" : "missing";
}

export interface SidebarLocateContextValue {
  /** Active explicit locate request being tracked by this sidebar instance (null when idle). */
  request: SidebarLocateRequest | null;
  /** Reports whether `requestId` is present in the active list, still loading, absent, or excluded by active sidebar filters. */
  report: (requestId: number, status: LocateAvailability) => void;
  /** Registers a fallback section (Bots) that can reveal a row for `key` when the chat's own row is absent from Agents (#41581). */
  registerFallback?: (hasRow: (key: string) => boolean) => () => void;
}

const NOOP_LOCATE: SidebarLocateContextValue = {
  request: null,
  report: () => {},
};

export const SidebarLocateContext = createContext<SidebarLocateContextValue>(NOOP_LOCATE);

export function useSidebarLocateContext(): SidebarLocateContextValue {
  return useContext(SidebarLocateContext);
}

/** Whether `el` currently sits inside a collapsed / 0px clipped container between itself and `scroller`. */
function isClippedCollapsed(el: HTMLElement, scroller: HTMLElement): boolean {
  for (let p = el.parentElement; p && p !== scroller; p = p.parentElement) {
    if (p.hasAttribute("inert")) return true;
    const style = getComputedStyle(p);
    if (style.overflowY === "hidden" || style.overflowY === "clip") {
      if (p.getBoundingClientRect().height < 1) return true;
    }
  }
  return false;
}

/** Whether a header sticks over scrolled rows (e.g. `position: sticky`), rather than scrolling away (`position: static` under liquid-glass). */
function isStickyHeading(el: HTMLElement): boolean {
  const position = getComputedStyle(el).position;
  return position === "sticky" || position === "fixed";
}

/** Brings `el` into view inside its nearest scrolling ancestor when it is not fully visible, avoiding sticky
 *  headers (`[data-sidebar-sticky]` and `[data-sidebar-group-heading]`).
 *  Returns `"visible"` when no scroll was needed, `"scrolled"` when scrolled, `"clipped"` when still inside a
 *  0px opening Collapse (caller should retry after layout/transition), or `"none"` when no scrolling ancestor exists. */
export function revealSidebarRow(el: HTMLElement): "visible" | "scrolled" | "clipped" | "none" {
  for (let p = el.parentElement; p; p = p.parentElement) {
    const o = getComputedStyle(p).overflowY;
    if (o !== "auto" && o !== "scroll") continue;
    if (isClippedCollapsed(el, p)) return "clipped";
    const r = el.getBoundingClientRect();
    const b = p.getBoundingClientRect();
    if (b.height <= 0) return "none";
    // A row under the pinned Persona row (#5581) or a sticky group heading is obscured, not fully visible.
    // Headings that do not stick (e.g. `position: static` under liquid-glass) scroll with their rows and reserve no space (#41581).
    const pinned = p.querySelector<HTMLElement>(":scope > [data-sidebar-sticky]");
    const start = pinned && !pinned.contains(el) && isStickyHeading(pinned) ? pinned.getBoundingClientRect().bottom : b.top;
    let covered = start, headings = 0;
    for (let group = el.closest("[data-sidebar-group]"); group; group = group.parentElement?.closest("[data-sidebar-group]") ?? null) {
      const heading = group.querySelector<HTMLElement>(":scope > [data-sidebar-group-heading]");
      if (!heading || heading.contains(el) || !isStickyHeading(heading)) continue;
      const h = heading.getBoundingClientRect();
      covered = Math.max(covered, h.bottom);
      headings += h.height;
    }
    if (r.top >= covered && r.bottom <= b.bottom) return "visible";
    // The row goes to the middle of the space below its headings. That space starts where they stick, each below the one
    // around it, not where they are now: a heading past the list's lower edge left none, and its first row went to that
    // edge, just out of view (#41518). Keep top bounded inside the scroller so degenerate geometry never inverts the band.
    const top = Math.min(start + headings, b.bottom);
    let delta = r.top + r.height / 2 - (top + b.bottom) / 2;
    // If centering would tuck the top edge under a sticky heading (e.g. very short viewport), align its top below `top`.
    if (r.top - delta < top) delta = r.top - top;
    p.scrollTop += delta;
    return "scrolled";
  }
  return "none";
}

/** Coordinates explicit "Locate current conversation in sidebar" requests for one mounted sidebar surface.
 *  - Only consumes requests while `active` is true (so hidden drawers / inactive peeks never steal a request).
 *  - Cancels pending locate work immediately if the user switches to a different conversation (`activeKey` changes).
 *  - Deduplicates rapid repeat clicks for the same request id and avoids duplicate filter-hidden toasts. */
export function useSidebarLocate({
  active,
  activeKey,
  routeIdentity,
  resolveTarget,
  onStart,
  onCancel,
}: {
  active: boolean;
  activeKey: string;
  /** Optional route identifier (e.g. `href(route)`) so switching between two drill-down chats also cancels pending scroll. */
  routeIdentity?: string;
  /** Optionally redirects a locate request before Agents runs (e.g. omitted `bot.home` directly to `botRowKey`). */
  resolveTarget?: (req: SidebarLocateRequest) => SidebarLocateRequest;
  onStart?: (req: SidebarLocateRequest) => void;
  onCancel?: () => void;
}) {
  const [request, setRequest] = useState<SidebarLocateRequest | null>(null);
  const [locateGen, setLocateGen] = useState(0);
  const activeRequestId = useRef<number | null>(null);
  const activeRequestKey = useRef<string | null>(null);
  const lastHandledId = useRef<number>(0);
  const toastedId = useRef<number>(0);
  const fallbackTriedId = useRef<number>(0);
  const fallbacks = useRef(new Set<(key: string) => boolean>());
  const prevActiveKey = useRef(activeKey);
  const prevRouteId = useRef(routeIdentity);
  const resolveTargetRef = useRef(resolveTarget);
  resolveTargetRef.current = resolveTarget;
  const onStartRef = useRef(onStart);
  onStartRef.current = onStart;
  const onCancelRef = useRef(onCancel);
  onCancelRef.current = onCancel;

  const cancel = useCallback((id?: number) => {
    const cur = activeRequestId.current;
    if (id !== undefined && cur !== id) return;
    if (cur !== null) clearSidebarLocate(cur);
    activeRequestId.current = null;
    activeRequestKey.current = null;
    setRequest(null);
    onCancelRef.current?.();
  }, []);

  const accept = useCallback((req: SidebarLocateRequest) => {
    if (!active) return;
    // Rapid re-click collapsing onto the same in-flight request: keep single active locate without restarting.
    if (activeRequestId.current === req.id) return;
    if (lastHandledId.current === req.id) return;
    lastHandledId.current = req.id;
    const resolved = resolveTargetRef.current ? resolveTargetRef.current(req) : req;
    activeRequestId.current = req.id;
    activeRequestKey.current = req.key;
    setRequest(resolved);
    setLocateGen((n) => n + 1);
    onStartRef.current?.(resolved);
  }, [active]);

  // Pick up any request triggered while the sidebar was collapsed to the rail or closed in a drawer.
  useEffect(() => {
    if (!active) return;
    const pending = getPendingSidebarLocate();
    if (pending) accept(pending);
    return onSidebarLocate(accept);
  }, [active, accept]);

  // If the user switches from conversation A to B while A's locate is unfolding, cancel A immediately.
  useEffect(() => {
    const keyChanged = prevActiveKey.current !== activeKey;
    const routeChanged = routeIdentity !== undefined && prevRouteId.current !== routeIdentity;
    prevActiveKey.current = activeKey;
    prevRouteId.current = routeIdentity;
    if (!keyChanged && !routeChanged) return;
    if (activeRequestId.current !== null && (routeChanged || activeRequestKey.current !== activeKey)) {
      cancel();
    }
  }, [activeKey, routeIdentity, cancel]);

  // Clear pending state on unmount so a torn-down instance never leaves a stale request stuck.
  useEffect(() => () => {
    if (activeRequestId.current !== null) {
      activeRequestId.current = null;
      activeRequestKey.current = null;
    }
  }, []);

  const registerFallback = useCallback((hasRow: (key: string) => boolean) => {
    fallbacks.current.add(hasRow);
    return () => {
      fallbacks.current.delete(hasRow);
    };
  }, []);

  const hasFallback = useCallback((key: string) => {
    for (const hasRow of fallbacks.current) {
      if (hasRow(key)) return true;
    }
    return false;
  }, []);

  const report = useCallback((requestId: number, status: LocateAvailability) => {
    if (activeRequestId.current !== requestId) return;
    if (fallbackTriedId.current === requestId) return;
    if (status === "hidden-by-filter" || status === "missing") {
      const key = activeRequestKey.current;
      if (key && hasFallback(key)) {
        fallbackTriedId.current = requestId;
        // Drop `session` so Agents blocks stop searching while Bots opens (if folded) and reveals its row (#41581).
        setRequest({ id: requestId, key: botRowKey(key) });
        setLocateGen((n) => n + 1);
        return;
      }
      if (status === "hidden-by-filter") {
        if (toastedId.current !== requestId) {
          toastedId.current = requestId;
          toast(t("sidebar.locate_hidden_by_filter"), "info");
        }
      }
      cancel(requestId);
    }
  }, [cancel, hasFallback]);

  const markRevealed = useCallback((requestId: number) => {
    if (activeRequestId.current !== requestId) return;
    clearSidebarLocate(requestId);
    activeRequestId.current = null;
    activeRequestKey.current = null;
    setRequest(null);
  }, []);

  const contextValue = useMemo<SidebarLocateContextValue>(
    () => ({ request, report, registerFallback }),
    [request, report, registerFallback],
  );

  return {
    request,
    locateGen,
    contextValue,
    markRevealed,
    cancel,
  };
}
