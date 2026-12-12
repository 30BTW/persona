import { useSyncExternalStore } from "react";
import { useStore } from "./store";

// Settings › Labs' terminal renderer as this browser keeps it (#9877, docs/web/web.md "Labs"). The Labs page shows it
// through the generic configuration form (lib/labs-terminal.ts turns it into a Document). Both terminal views read it
// when they open.
//
// Scope: this browser only (localStorage). GPU support differs per browser and machine, so the choice never reaches the
// hub, another browser, another device or another user, and it grants nothing: it picks between two renderers the page
// already has.
//
// Storage: WebGL keeps the old "1" value. Standard uses "0", which an older build also renders as Standard. With no
// override the current default applies. Unknown values stay in place until a choice replaces them.

export type TerminalRenderer = "standard" | "webgl";
export const DEFAULT_TERMINAL_RENDERER: TerminalRenderer = "webgl";
export const TERMINAL_RENDERER_KEY = "persona.terminal.webgl";

/** Where the value read came from. "invalid": something this build does not recognize was saved (left in place);
 *  "unreadable": this browser does not let the page read its storage. Both read as the default. */
export type LabSource = "default" | "saved" | "invalid" | "unreadable";

export interface LabState<V> {
  value: V;
  source: LabSource;
  /** What is stored, for telling one saved state from another (null: nothing, or unreadable). */
  raw: string | null;
}

export type LabWrite = { ok: true } | { ok: false; reason: "invalid" | "storage" };

/** The renderer chosen, and where that came from. Read it once where a terminal opens. */
export function readTerminalRenderer(): LabState<TerminalRenderer> {
  let raw: string | null;
  try {
    raw = localStorage.getItem(TERMINAL_RENDERER_KEY);
  } catch {
    return { value: DEFAULT_TERMINAL_RENDERER, source: "unreadable", raw: null };
  }
  if (raw === "1") return { value: "webgl", source: "saved", raw };
  if (raw === "0") return { value: "standard", source: "saved", raw };
  return { value: DEFAULT_TERMINAL_RENDERER, source: raw === null ? "default" : "invalid", raw };
}

const listeners = new Set<() => void>();

/** Keeps a renderer as an explicit choice. A value the source does not offer is refused. */
export function writeTerminalRenderer(value: TerminalRenderer): LabWrite {
  if (value === "webgl") return storeTerminalRenderer("1");
  if (value === "standard") return storeTerminalRenderer("0");
  return { ok: false, reason: "invalid" };
}

export function resetTerminalRenderer(): LabWrite {
  return storeTerminalRenderer(null);
}

function storeTerminalRenderer(raw: "0" | "1" | null): LabWrite {
  return storeTerminalPreference(TERMINAL_RENDERER_KEY, raw, listeners) ? { ok: true } : { ok: false, reason: "storage" };
}

function storeTerminalPreference(key: string, raw: string | null, subscribers: ReadonlySet<() => void>): boolean {
  try {
    if (raw === null) localStorage.removeItem(key);
    else localStorage.setItem(key, raw);
    if (localStorage.getItem(key) !== raw) return false;
  } catch {
    return false;
  }
  subscribers.forEach((listener) => listener());
  return true;
}

/** Called when the choice may have changed: a write here, or another tab of this browser. */
export function subscribeTerminalRenderer(listener: () => void): () => void {
  return subscribeTerminalPreference(TERMINAL_RENDERER_KEY, listeners, listener);
}

function subscribeTerminalPreference(key: string, subscribers: Set<() => void>, listener: (event?: StorageEvent) => void): () => void {
  subscribers.add(listener);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === key) listener(e);
  };
  if (typeof window !== "undefined") window.addEventListener("storage", storage);
  return () => {
    subscribers.delete(listener);
    if (typeof window !== "undefined") window.removeEventListener("storage", storage);
  };
}

export const TERMINAL_LOCAL_OUTPUT_KEY = "persona.labs.terminal_local_output";
const terminalLocalOutputListeners = new Set<() => void>();

/** Local terminal output is opt-in on this installation. Unreadable or unknown values leave it off. */
export function terminalLocalOutputEnabled(): boolean {
  try {
    return localStorage.getItem(TERMINAL_LOCAL_OUTPUT_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeTerminalLocalOutput(enabled: boolean): boolean {
  return storeTerminalPreference(TERMINAL_LOCAL_OUTPUT_KEY, enabled ? "1" : null, terminalLocalOutputListeners);
}

export function subscribeTerminalLocalOutput(listener: (enabled: boolean) => void): () => void {
  return subscribeTerminalPreference(TERMINAL_LOCAL_OUTPUT_KEY, terminalLocalOutputListeners, (event) => {
    // Storage events carry the historical change even if the tab sees both an off and an on after the fact.
    listener(event ? event.newValue === "1" : terminalLocalOutputEnabled());
  });
}

export const SIDEBAR_KEEP_PLACE_KEY = "persona.labs.sidebar_keep_place";

const sidebarKeepPlaceListeners = new Set<() => void>();

/** Whether the lab is on in this browser; an unreadable store reads as off. */
export function sidebarKeepPlace(): boolean {
  try {
    return localStorage.getItem(SIDEBAR_KEEP_PLACE_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeSidebarKeepPlace(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(SIDEBAR_KEEP_PLACE_KEY);
    else localStorage.setItem(SIDEBAR_KEEP_PLACE_KEY, raw);
    if (localStorage.getItem(SIDEBAR_KEEP_PLACE_KEY) !== raw) return false;
  } catch {
    return false;
  }
  sidebarKeepPlaceListeners.forEach((l) => l());
  return true;
}

export function subscribeSidebarKeepPlace(l: () => void): () => void {
  sidebarKeepPlaceListeners.add(l);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === SIDEBAR_KEEP_PLACE_KEY) l();
  };
  window.addEventListener("storage", storage);
  return () => {
    sidebarKeepPlaceListeners.delete(l);
    window.removeEventListener("storage", storage);
  };
}

export const VERIFY_DRAWER_KEY = "persona.labs.verify_drawer";
const verifyDrawerListeners = new Set<() => void>();

export function verifyDrawerEnabled(): boolean {
  try {
    return localStorage.getItem(VERIFY_DRAWER_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeVerifyDrawer(enabled: boolean): boolean {
  const raw = enabled ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(VERIFY_DRAWER_KEY);
    else localStorage.setItem(VERIFY_DRAWER_KEY, raw);
    if (localStorage.getItem(VERIFY_DRAWER_KEY) !== raw) return false;
  } catch {
    return false;
  }
  verifyDrawerListeners.forEach((listener) => listener());
  return true;
}

export function subscribeVerifyDrawer(listener: () => void): () => void {
  verifyDrawerListeners.add(listener);
  const storage = (event: StorageEvent) => {
    if (event.key === null || event.key === VERIFY_DRAWER_KEY) listener();
  };
  window.addEventListener("storage", storage);
  return () => {
    verifyDrawerListeners.delete(listener);
    window.removeEventListener("storage", storage);
  };
}

export const REVIEW_REPORT_KEY = "persona.labs.review_report";

const reviewReportListeners = new Set<() => void>();

export function reviewReportLab(): boolean {
  try {
    return localStorage.getItem(REVIEW_REPORT_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeReviewReportLab(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(REVIEW_REPORT_KEY);
    else localStorage.setItem(REVIEW_REPORT_KEY, raw);
    if (localStorage.getItem(REVIEW_REPORT_KEY) !== raw) return false;
  } catch {
    return false;
  }
  reviewReportListeners.forEach((l) => l());
  return true;
}

export function subscribeReviewReportLab(l: () => void): () => void {
  reviewReportListeners.add(l);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === REVIEW_REPORT_KEY) l();
  };
  window.addEventListener("storage", storage);
  return () => {
    reviewReportListeners.delete(l);
    window.removeEventListener("storage", storage);
  };
}

export const TODO_DETAIL_LAYOUT_KEY = "persona.labs.todo_detail_layout";

const todoDetailLayoutListeners = new Set<() => void>();

export function todoDetailLayout(): boolean {
  try {
    return localStorage.getItem(TODO_DETAIL_LAYOUT_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeTodoDetailLayout(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(TODO_DETAIL_LAYOUT_KEY);
    else localStorage.setItem(TODO_DETAIL_LAYOUT_KEY, raw);
    if (localStorage.getItem(TODO_DETAIL_LAYOUT_KEY) !== raw) return false;
  } catch {
    return false;
  }
  todoDetailLayoutListeners.forEach((listener) => listener());
  return true;
}

export function subscribeTodoDetailLayout(listener: () => void): () => void {
  todoDetailLayoutListeners.add(listener);
  const storage = (event: StorageEvent) => {
    if (event.key === null || event.key === TODO_DETAIL_LAYOUT_KEY) listener();
  };
  window.addEventListener("storage", storage);
  return () => {
    todoDetailLayoutListeners.delete(listener);
    window.removeEventListener("storage", storage);
  };
}

export const SIDEBAR_DERIVED_NAV_KEY = "persona.labs.sidebar_derived_nav";

const sidebarDerivedNavListeners = new Set<() => void>();

/** Whether the 3-tab Assistant sidebar & derived work navigation lab is enabled in this browser (#25221). */
export function sidebarDerivedNav(): boolean {
  try {
    return localStorage.getItem(SIDEBAR_DERIVED_NAV_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeSidebarDerivedNav(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(SIDEBAR_DERIVED_NAV_KEY);
    else localStorage.setItem(SIDEBAR_DERIVED_NAV_KEY, raw);
    if (localStorage.getItem(SIDEBAR_DERIVED_NAV_KEY) !== raw) return false;
  } catch {
    return false;
  }
  sidebarDerivedNavListeners.forEach((l) => l());
  return true;
}

export function subscribeSidebarDerivedNav(l: () => void): () => void {
  sidebarDerivedNavListeners.add(l);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === SIDEBAR_DERIVED_NAV_KEY) l();
  };
  if (typeof window !== "undefined") window.addEventListener("storage", storage);
  return () => {
    sidebarDerivedNavListeners.delete(l);
    if (typeof window !== "undefined") window.removeEventListener("storage", storage);
  };
}

/** Whether the 3-tab Assistant sidebar & derived work navigation lab is enabled (#25221): follows the assistant when supported, or this browser otherwise. */
export function useSidebarDerivedNav(): boolean {
  const server = useStore((s) => s.assistant?.sidebar_derived_nav);
  const local = useSyncExternalStore(subscribeSidebarDerivedNav, sidebarDerivedNav, () => false);
  return typeof server === "boolean" ? server : local;
}

// Settings › Labs: graph cards that stay readable at phone width. Local to this browser (localStorage), off by
// default. Off, a graph is drawn exactly as before: the view's own `direction` (right when it sets none), one line per
// node title, no arrowheads, and a card in the chat that is the full canvas. On, in a narrow card a graph with no
// `direction` is laid out top to bottom, opens fitted, lets the chat's own scroll through, draws a small arrowhead at
// the end of each edge, and wraps a node's title to two lines. Nothing is written to the hub: the look depends on the
// browser's width, which the hub cannot see.
export const GRAPH_NARROW_KEY = "persona.labs.graph_narrow";

const graphNarrowListeners = new Set<() => void>();

/** Whether the graph-card lab is on in this browser; an unreadable store reads as off. */
export function graphNarrowLab(): boolean {
  try {
    return localStorage.getItem(GRAPH_NARROW_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeGraphNarrowLab(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(GRAPH_NARROW_KEY);
    else localStorage.setItem(GRAPH_NARROW_KEY, raw);
    if (localStorage.getItem(GRAPH_NARROW_KEY) !== raw) return false;
  } catch {
    return false;
  }
  graphNarrowListeners.forEach((l) => l());
  return true;
}

export function subscribeGraphNarrowLab(l: () => void): () => void {
  graphNarrowListeners.add(l);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === GRAPH_NARROW_KEY) l();
  };
  if (typeof window !== "undefined") window.addEventListener("storage", storage);
  return () => {
    graphNarrowListeners.delete(l);
    if (typeof window !== "undefined") window.removeEventListener("storage", storage);
  };
}

/** The lab's value for drawing, subscribing so a toggle redraws open graphs: `useGraphNarrowLab`. */
export function useGraphNarrowLab(): boolean {
  return useSyncExternalStore(subscribeGraphNarrowLab, graphNarrowLab, () => false);
}
