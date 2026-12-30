// The app's bounded page-history stack: what the Back / Forward arrows, their history menu, the platform shortcuts
// and the mouse side buttons walk. Each logical page visit is one record { idx, path, title, kind }; the cursor in
// `history.state` (under personaNav) and a copy in sessionStorage keep the stack aligned with the browser's own
// history across Back / Forward and reloads. Pure state apart from the small browser reads and writes it guards, so
// it is tested without React.
import { stripBase } from "./base";

/** How many page visits the stack keeps; older ones fall off the back and are never reached by the arrows. */
export const NAV_STACK_LIMIT = 80;
/** The history.state field that carries the cursor (and the browser position used to step between pages). */
export const NAV_STATE_KEY = "personaNav";
/** Where the stack lives for this tab, so a reload on a visited page keeps its Back / Forward entries. */
export const NAV_STORAGE_KEY = "persona.nav.history";

export type NavEntryKind = "chat" | "agent" | "terminal" | "settings" | "extension" | "page";

/** One page visit in the stack. `idx` is its stable id and cursor value, `path` the app-relative address. */
export interface NavEntry {
  idx: number;
  path: string;
  title: string;
  kind: NavEntryKind;
}

export interface NavHistorySnapshot {
  entries: readonly NavEntry[];
  /** The idx of the entry on screen; 0 when the stack is empty. */
  current: number;
  canGoBack: boolean;
  canGoForward: boolean;
  /** The entry the Back arrow goes to, when there is one. */
  back: NavEntry | null;
  /** The entry the Forward arrow goes to, when there is one. */
  forward: NavEntry | null;
}

interface StoredNavHistory {
  entries: NavEntry[];
  cursor: number;
  nextIdx: number;
  positions: [number, number][];
}

interface NavMeta {
  idx: number;
  pos: number;
}

const KINDS: ReadonlySet<string> = new Set<NavEntryKind>(["chat", "agent", "terminal", "settings", "extension", "page"]);

/** The page family a path belongs to, kept with each record so the history menu can group or label entries. */
export function navKindForPath(path: string): NavEntryKind {
  const pathname = path.split("?")[0] ?? "";
  if (pathname === "/settings" || pathname.startsWith("/settings/")) return "settings";
  if (pathname === "/" || pathname === "/persona" || pathname.startsWith("/persona/") || pathname.startsWith("/s/") || pathname.startsWith("/t/") || pathname.startsWith("/tracks/")) return "chat";
  if (pathname === "/a" || pathname.startsWith("/a/") || pathname === "/agents" || pathname.startsWith("/agents/") || pathname.startsWith("/compare/") || pathname === "/split") return "agent";
  if (pathname === "/terminal" || pathname.startsWith("/terminal/") || pathname === "/shell" || pathname.startsWith("/shell/")) return "terminal";
  if (pathname.startsWith("/extension/") || pathname.startsWith("/plugin/")) return "extension";
  return "page";
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function parseMeta(state: unknown): NavMeta | null {
  if (!isRecord(state)) return null;
  const meta = state[NAV_STATE_KEY];
  if (!isRecord(meta)) return null;
  const { idx, pos } = meta;
  if (typeof idx !== "number" || !Number.isFinite(idx) || idx <= 0) return null;
  if (typeof pos !== "number" || !Number.isFinite(pos) || pos < 0) return null;
  return { idx, pos };
}

function validEntry(value: unknown): value is NavEntry {
  if (!isRecord(value)) return false;
  return typeof value.idx === "number" && Number.isFinite(value.idx) && value.idx > 0
    && typeof value.path === "string" && value.path.startsWith("/")
    && typeof value.title === "string"
    && typeof value.kind === "string" && KINDS.has(value.kind);
}

let entries: NavEntry[] = [];
let cursor = 0;
let nextIdx = 1;
let positions = new Map<number, number>();
let initialized = false;
let snapshot: NavHistorySnapshot = buildSnapshot();
const listeners = new Set<() => void>();

function buildSnapshot(): NavHistorySnapshot {
  const at = entries.findIndex((entry) => entry.idx === cursor);
  const back = at > 0 ? entries[at - 1]! : null;
  const forward = at >= 0 && at < entries.length - 1 ? entries[at + 1]! : null;
  return { entries: entries.map((entry) => ({ ...entry })), current: cursor, canGoBack: Boolean(back), canGoForward: Boolean(forward), back, forward };
}

function notify() {
  snapshot = buildSnapshot();
  for (const listener of [...listeners]) listener();
}

function currentEntry(): NavEntry | undefined {
  return entries.find((entry) => entry.idx === cursor);
}

function hasEntry(idx: number): boolean {
  return entries.some((entry) => entry.idx === idx);
}

function currentPath(): string {
  if (typeof location === "undefined") return "/";
  const pathname = stripBase(location.pathname || "/");
  const search = location.search || "";
  return `${pathname || "/"}${search}`;
}

/** An app-relative path for a URL (path + query; the hash stays out of the stack). */
export function navPathOf(url: string): string {
  try {
    const parsed = new URL(url, typeof location !== "undefined" ? location.href : "http://localhost");
    return `${stripBase(parsed.pathname)}${parsed.search}`;
  } catch {
    const [beforeHash] = url.split("#");
    return beforeHash || "/";
  }
}

function storage(): Storage | undefined {
  try {
    return typeof sessionStorage === "undefined" ? undefined : sessionStorage;
  } catch {
    return undefined;
  }
}

function persist() {
  const store = storage();
  if (!store) return;
  try {
    const data: StoredNavHistory = { entries, cursor, nextIdx, positions: [...positions.entries()] };
    store.setItem(NAV_STORAGE_KEY, JSON.stringify(data));
  } catch {
    // Private mode or a full store: the stack still works for this page.
  }
}

function load(): boolean {
  const store = storage();
  if (!store) return false;
  try {
    const raw = store.getItem(NAV_STORAGE_KEY);
    if (!raw) return false;
    const data = JSON.parse(raw) as Partial<StoredNavHistory>;
    if (!Array.isArray(data.entries)) return false;
    const kept = data.entries.filter(validEntry).map((entry) => ({ idx: entry.idx, path: entry.path, title: entry.title, kind: entry.kind }));
    if (!kept.length) return false;
    kept.sort((a, b) => a.idx - b.idx);
    const bounded = kept.slice(-NAV_STACK_LIMIT);
    const maxIdx = Math.max(...bounded.map((entry) => entry.idx));
    const next = typeof data.nextIdx === "number" && Number.isFinite(data.nextIdx) && data.nextIdx > maxIdx ? data.nextIdx : maxIdx + 1;
    const at = typeof data.cursor === "number" && bounded.some((entry) => entry.idx === data.cursor) ? data.cursor : bounded[bounded.length - 1]!.idx;
    const loadedPositions = new Map<number, number>();
    if (Array.isArray(data.positions)) {
      for (const pair of data.positions) {
        if (Array.isArray(pair) && pair.length === 2 && typeof pair[0] === "number" && typeof pair[1] === "number") loadedPositions.set(pair[0], pair[1]);
      }
    }
    entries = bounded;
    cursor = at;
    nextIdx = next;
    positions = new Map([...loadedPositions].filter(([idx]) => bounded.some((entry) => entry.idx === idx)));
    return true;
  } catch {
    return false;
  }
}

function seedAt(path: string) {
  const idx = nextIdx++;
  entries = [{ idx, path, title: "", kind: navKindForPath(path) }];
  cursor = idx;
  positions = new Map([[idx, 0]]);
}

function ensureInit() {
  if (initialized) return;
  initialized = true;
  load();
  const here = currentPath();
  const meta = typeof history !== "undefined" ? parseMeta(history.state) : null;
  if (meta && hasEntry(meta.idx)) {
    cursor = meta.idx;
    positions.set(meta.idx, meta.pos);
    const entry = currentEntry();
    if (entry && entry.path !== here) {
      entry.path = here;
      entry.kind = navKindForPath(here);
    }
    snapshot = buildSnapshot();
    return;
  }
  const entry = currentEntry();
  if (entry && entry.path === here) {
    snapshot = buildSnapshot();
    return;
  }
  const matched = entries.find((candidate) => candidate.path === here);
  if (matched) {
    cursor = matched.idx;
    snapshot = buildSnapshot();
    return;
  }
  seedAt(here);
  snapshot = buildSnapshot();
}

/** Picks up a cursor written into the current history entry since the last navigation (popstate, replaced URLs). */
function syncBeforeNavigate() {
  ensureInit();
  const here = currentPath();
  const meta = typeof history !== "undefined" ? parseMeta(history.state) : null;
  if (meta && hasEntry(meta.idx)) {
    cursor = meta.idx;
    positions.set(meta.idx, meta.pos);
    const entry = currentEntry();
    if (entry && entry.path !== here) {
      entry.path = here;
      entry.kind = navKindForPath(here);
    }
    snapshot = buildSnapshot();
    return;
  }
  const entry = currentEntry();
  if (entry && entry.path === here) {
    snapshot = buildSnapshot();
    return;
  }
  const matched = entries.find((candidate) => candidate.path === here);
  if (matched) {
    cursor = matched.idx;
    snapshot = buildSnapshot();
    return;
  }
  seedAt(here);
  snapshot = buildSnapshot();
}

function withMeta(base: Record<string, unknown> | null, meta: NavMeta): Record<string, unknown> {
  return { ...(base ?? {}), [NAV_STATE_KEY]: meta };
}

function mergeMetaInto(state: Record<string, unknown> | null): Record<string, unknown> | null {
  if (!state || !isRecord(state[NAV_STATE_KEY])) return state;
  const meta = parseMeta(state);
  return meta ? withMeta(state, meta) : state;
}

/** The state for a pushed page entry, carrying the new entry's cursor and browser position. */
export function prepareNavPush(to: string, state: Record<string, unknown> | null): Record<string, unknown> {
  syncBeforeNavigate();
  const path = navPathOf(to);
  entries = entries.filter((entry) => entry.idx <= cursor);
  for (const idx of [...positions.keys()]) if (idx > cursor) positions.delete(idx);
  const idx = nextIdx++;
  const pos = (positions.get(cursor) ?? 0) + 1;
  entries.push({ idx, path, title: "", kind: navKindForPath(path) });
  if (entries.length > NAV_STACK_LIMIT) {
    const dropped = entries.splice(0, entries.length - NAV_STACK_LIMIT);
    for (const entry of dropped) positions.delete(entry.idx);
  }
  cursor = idx;
  positions.set(idx, pos);
  persist();
  notify();
  return withMeta(state, { idx, pos });
}

/** The state for a replace: the current entry's path (and kind) change in place; its cursor and position stay. */
export function prepareNavReplace(to: string, state: Record<string, unknown> | null): Record<string, unknown> | null {
  syncBeforeNavigate();
  const path = navPathOf(to);
  const entry = currentEntry();
  let changed = false;
  if (entry) {
    if (entry.path !== path) {
      entry.path = path;
      entry.kind = navKindForPath(path);
      changed = true;
    }
  } else {
    seedAt(path);
    changed = true;
  }
  if (changed) {
    persist();
    notify();
  }
  const existing = typeof history !== "undefined" && isRecord(history.state) ? history.state : null;
  const base = state ?? existing;
  // Keep entries that never carried a cursor exactly as they were; ones that do carry it forward in place.
  if (!isRecord(base) || !isRecord(base[NAV_STATE_KEY])) return base;
  return withMeta(base, { idx: cursor, pos: positions.get(cursor) ?? 0 });
}

/** Merges the cursor into state for a replaced entry that already carries one (replaceReturnedEntry). */
export function navStateWithExistingMeta(state: unknown): unknown {
  const existing = typeof history !== "undefined" ? parseMeta(history.state) : null;
  if (!existing) return state;
  if (state == null) return { [NAV_STATE_KEY]: existing };
  if (!isRecord(state)) return state;
  if (isRecord(state[NAV_STATE_KEY])) return state;
  return withMeta(state, existing);
}

/** Updates the current entry's path in place (a replaced URL, ?at= consumed, a filter rewritten with replaceState). */
export function navUpdateCurrentPath(url: string) {
  ensureInit();
  const path = navPathOf(url);
  const entry = currentEntry();
  if (!entry || entry.path === path) return;
  entry.path = path;
  entry.kind = navKindForPath(path);
  persist();
  notify();
}

/** Keeps a direct history.pushState / replaceState in-page entry aligned with the current cursor. */
export function navStateForInPage(state: unknown, url: string, push: boolean): Record<string, unknown> | null {
  syncBeforeNavigate();
  const path = navPathOf(url);
  const entry = currentEntry();
  if (entry && entry.path !== path) {
    entry.path = path;
    entry.kind = navKindForPath(path);
  }
  if (push) {
    const pos = (positions.get(cursor) ?? 0) + 1;
    positions.set(cursor, pos);
    persist();
    notify();
    return withMeta(isRecord(state) ? state : null, { idx: cursor, pos });
  }
  persist();
  notify();
  const base = state ?? (typeof history !== "undefined" && isRecord(history.state) ? history.state : null);
  return isRecord(base) ? mergeMetaInto(base) : null;
}

/** Reads the browser's current entry after Back / Forward and moves the cursor to the matching page. */
export function navOnPopstate() {
  ensureInit();
  const here = currentPath();
  const meta = typeof history !== "undefined" ? parseMeta(history.state) : null;
  if (meta && hasEntry(meta.idx)) {
    cursor = meta.idx;
    positions.set(meta.idx, meta.pos);
    const entry = currentEntry();
    if (entry && entry.path !== here) {
      entry.path = here;
      entry.kind = navKindForPath(here);
    }
    persist();
    notify();
    return;
  }
  const entry = currentEntry();
  if (entry && entry.path === here) {
    persist();
    notify();
    return;
  }
  const pathname = here.split("?")[0];
  if (entry && entry.path.split("?")[0] === pathname) {
    // A query-only change (a filter, a settings tab) belongs to the page already on screen.
    entry.path = here;
    entry.kind = navKindForPath(here);
    persist();
    notify();
    return;
  }
  const matched = entries.find((candidate) => candidate.path === here);
  if (matched) {
    cursor = matched.idx;
    persist();
    notify();
    return;
  }
  entries = entries.filter((candidate) => candidate.idx <= cursor);
  for (const idx of [...positions.keys()]) if (idx > cursor) positions.delete(idx);
  const idx = nextIdx++;
  const pos = (positions.get(cursor) ?? 0) + 1;
  entries.push({ idx, path: here, title: "", kind: navKindForPath(here) });
  if (entries.length > NAV_STACK_LIMIT) {
    const dropped = entries.splice(0, entries.length - NAV_STACK_LIMIT);
    for (const item of dropped) positions.delete(item.idx);
  }
  cursor = idx;
  positions.set(idx, pos);
  persist();
  notify();
}

/** Updates the title of the page on screen (and so the tooltip of the entry that returns to it). */
export function setCurrentNavTitle(title: string) {
  ensureInit();
  const clean = title.trim();
  if (!clean) return;
  const entry = currentEntry();
  if (!entry || entry.title === clean) return;
  entry.title = clean;
  persist();
  notify();
}

function overlayDepthNow(): number {
  if (typeof history === "undefined") return 0;
  const state = history.state;
  if (!isRecord(state) || typeof state.personaOverlay !== "string") return 0;
  const depth = state.personaOverlayDepth;
  return typeof depth === "number" && Number.isSafeInteger(depth) && depth > 0 ? depth : 1;
}

function travelTo(target: NavEntry): boolean {
  if (typeof history === "undefined" || typeof history.go !== "function") return false;
  const currentAt = entries.findIndex((entry) => entry.idx === cursor);
  const targetAt = entries.findIndex((entry) => entry.idx === target.idx);
  if (currentAt < 0 || targetAt < 0 || targetAt === currentAt) return false;
  const currentPos = positions.get(cursor);
  const targetPos = positions.get(target.idx);
  const delta = currentPos !== undefined && targetPos !== undefined
    ? targetPos - (currentPos + overlayDepthNow())
    : targetAt - currentAt - overlayDepthNow();
  if (!delta) return false;
  history.go(delta);
  return true;
}

export function navHistorySnapshot(): NavHistorySnapshot {
  ensureInit();
  return snapshot;
}

export function subscribeNavHistory(listener: () => void): () => void {
  listeners.add(listener);
  return () => void listeners.delete(listener);
}

/** Back to the previous page in the stack; false at the first page (never steps out of the app). */
export function goBack(): boolean {
  ensureInit();
  const back = snapshot.back;
  return back ? travelTo(back) : false;
}

/** Forward to the next page in the stack; false at the newest page. */
export function goForward(): boolean {
  ensureInit();
  const forward = snapshot.forward;
  return forward ? travelTo(forward) : false;
}

/** Jumps to any entry in the stack (the history menu); the current entry is not a move. */
export function jumpToNavEntry(idx: number): boolean {
  ensureInit();
  if (idx === cursor) return false;
  const target = entries.find((entry) => entry.idx === idx);
  return target ? travelTo(target) : false;
}

/** Clears the in-memory stack and its saved copy (tests, signing out). */
export function resetNavHistory() {
  entries = [];
  cursor = 0;
  nextIdx = 1;
  positions = new Map();
  initialized = false;
  const store = storage();
  try {
    store?.removeItem(NAV_STORAGE_KEY);
  } catch {
    // ignore
  }
  notify();
}

/** Reloads the stack from sessionStorage as a fresh page load would (tests, bfcache restores). */
export function reloadNavHistoryFromStorage() {
  entries = [];
  cursor = 0;
  nextIdx = 1;
  positions = new Map();
  initialized = false;
  ensureInit();
  notify();
}
