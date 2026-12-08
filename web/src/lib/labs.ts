import { useSyncExternalStore } from "react";

// Settings › Labs' terminal renderer as this browser keeps it (#9877, docs/web/web.md "Labs"). The Labs page shows it
// through the generic configuration form (lib/labs-terminal.ts turns it into a Document); Single pane terminals read it
// here, once, when they open (views/session/terminal/feed.ts).
//
// Scope: this browser only (localStorage). GPU support differs per browser and machine, so the choice never reaches the
// hub, another browser, another device or another user, and it grants nothing: it picks between two renderers the page
// already has.
//
// Storage: the key and its "1" are the Terminal settings switch's from before Labs, so a saved choice keeps working and
// an older build reads the same value back. Standard (the default) writes nothing. A value this build does not recognize
// reads as the default and is left in place until a choice replaces it.

export type TerminalRenderer = "standard" | "webgl";
export const TERMINAL_RENDERERS: readonly TerminalRenderer[] = ["standard", "webgl"];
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
    return { value: "standard", source: "unreadable", raw: null };
  }
  if (raw === null) return { value: "standard", source: "default", raw };
  return raw === "1" ? { value: "webgl", source: "saved", raw } : { value: "standard", source: "invalid", raw };
}

const listeners = new Set<() => void>();

/** Keeps a renderer: WebGL as "1", Standard as no key. A value that isn't one is refused, and a browser that does not
 *  keep it (storage off, full, or the write not read back) is reported, never taken as saved. */
export function writeTerminalRenderer(value: TerminalRenderer): LabWrite {
  if (!TERMINAL_RENDERERS.includes(value)) return { ok: false, reason: "invalid" };
  const raw = value === "webgl" ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(TERMINAL_RENDERER_KEY);
    else localStorage.setItem(TERMINAL_RENDERER_KEY, raw);
    if (localStorage.getItem(TERMINAL_RENDERER_KEY) !== raw) return { ok: false, reason: "storage" };
  } catch {
    return { ok: false, reason: "storage" };
  }
  listeners.forEach((l) => l());
  return { ok: true };
}

/** Called when the choice may have changed: a write here, or another tab of this browser. */
export function subscribeTerminalRenderer(l: () => void): () => void {
  listeners.add(l);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === TERMINAL_RENDERER_KEY) l();
  };
  if (typeof window !== "undefined") window.addEventListener("storage", storage);
  return () => {
    listeners.delete(l);
    if (typeof window !== "undefined") window.removeEventListener("storage", storage);
  };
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

export const SIDEBAR_MAIN_TASKS_KEY = "persona.labs.sidebar_main_tasks";

const sidebarMainTasksListeners = new Set<() => void>();

/** Whether the main chat can expand to its tasks in this browser (#22401). */
export function sidebarMainTasks(): boolean {
  try {
    return localStorage.getItem(SIDEBAR_MAIN_TASKS_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeSidebarMainTasks(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(SIDEBAR_MAIN_TASKS_KEY);
    else localStorage.setItem(SIDEBAR_MAIN_TASKS_KEY, raw);
    if (localStorage.getItem(SIDEBAR_MAIN_TASKS_KEY) !== raw) return false;
  } catch {
    return false;
  }
  sidebarMainTasksListeners.forEach((l) => l());
  return true;
}

export function subscribeSidebarMainTasks(l: () => void): () => void {
  sidebarMainTasksListeners.add(l);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === SIDEBAR_MAIN_TASKS_KEY) l();
  };
  window.addEventListener("storage", storage);
  return () => {
    sidebarMainTasksListeners.delete(l);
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

export function useSidebarDerivedNav(): boolean {
  return useSyncExternalStore(subscribeSidebarDerivedNav, sidebarDerivedNav, () => false);
}
