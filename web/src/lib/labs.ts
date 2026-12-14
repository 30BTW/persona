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
  return storePreference(TERMINAL_RENDERER_KEY, raw, listeners) ? { ok: true } : { ok: false, reason: "storage" };
}

function storePreference(key: string, raw: string | null, subscribers: ReadonlySet<() => void>): boolean {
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
  return subscribePreference(TERMINAL_RENDERER_KEY, listeners, listener);
}

function subscribePreference(key: string, subscribers: Set<() => void>, listener: (event?: StorageEvent) => void): () => void {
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
  return storePreference(TERMINAL_LOCAL_OUTPUT_KEY, enabled ? "1" : null, terminalLocalOutputListeners);
}

export function subscribeTerminalLocalOutput(listener: (enabled: boolean) => void): () => void {
  return subscribePreference(TERMINAL_LOCAL_OUTPUT_KEY, terminalLocalOutputListeners, (event) => {
    // Storage events carry the historical change even if the tab sees both an off and an on after the fact.
    listener(event ? event.newValue === "1" : terminalLocalOutputEnabled());
  });
}

export const SIDEBAR_KEEP_PLACE_KEY = "persona.labs.sidebar_keep_place";
export const DEFAULT_SIDEBAR_KEEP_PLACE = false;

const sidebarKeepPlaceListeners = new Set<() => void>();

/** The saved choice, or null when this browser has no readable override. */
export function readSidebarKeepPlace(): boolean | null {
  try {
    const raw = localStorage.getItem(SIDEBAR_KEEP_PLACE_KEY);
    return raw === "1" ? true : raw === "0" ? false : null;
  } catch {
    return null;
  }
}

export function sidebarKeepPlace(): boolean {
  return readSidebarKeepPlace() ?? DEFAULT_SIDEBAR_KEEP_PLACE;
}

export function writeSidebarKeepPlace(on: boolean | null): boolean {
  return storePreference(SIDEBAR_KEEP_PLACE_KEY, on === null ? null : on ? "1" : "0", sidebarKeepPlaceListeners);
}

export function subscribeSidebarKeepPlace(listener: () => void): () => void {
  return subscribePreference(SIDEBAR_KEEP_PLACE_KEY, sidebarKeepPlaceListeners, () => listener());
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
  return storePreference(REVIEW_REPORT_KEY, on ? "1" : null, reviewReportListeners);
}

export function subscribeReviewReportLab(listener: () => void): () => void {
  return subscribePreference(REVIEW_REPORT_KEY, reviewReportListeners, () => listener());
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
  return storePreference(TODO_DETAIL_LAYOUT_KEY, on ? "1" : null, todoDetailLayoutListeners);
}

export function subscribeTodoDetailLayout(listener: () => void): () => void {
  return subscribePreference(TODO_DETAIL_LAYOUT_KEY, todoDetailLayoutListeners, () => listener());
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
  return storePreference(SIDEBAR_DERIVED_NAV_KEY, on ? "1" : null, sidebarDerivedNavListeners);
}

export function subscribeSidebarDerivedNav(listener: () => void): () => void {
  return subscribePreference(SIDEBAR_DERIVED_NAV_KEY, sidebarDerivedNavListeners, () => listener());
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
  return storePreference(GRAPH_NARROW_KEY, on ? "1" : null, graphNarrowListeners);
}

export function subscribeGraphNarrowLab(listener: () => void): () => void {
  return subscribePreference(GRAPH_NARROW_KEY, graphNarrowListeners, () => listener());
}

/** The lab's value for drawing, subscribing so a toggle redraws open graphs: `useGraphNarrowLab`. */
export function useGraphNarrowLab(): boolean {
  return useSyncExternalStore(subscribeGraphNarrowLab, graphNarrowLab, () => false);
}

// Settings › Labs › "Right-hand workspace" (#30419, docs/web/web.md "Side panels"), as the chat header reads it while it
// draws (the switch is changed on the Labs page, away from any chat). The side panel's tabs (lib/workspace.ts) and the
// Labs page that writes it (lib/labs-workspace.ts) spell the same key in their lazy parts; a test holds the three equal.
export const WORKSPACE_LAB_KEY = "persona.labs.side_workspace";

export function workspaceLab(): boolean {
  try {
    return localStorage.getItem(WORKSPACE_LAB_KEY) === "1";
  } catch {
    return false;
  }
}
