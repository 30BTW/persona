// Selecting several to-dos in the list and acting on them at once (2026-12-01): which rows are picked, which of them
// failed their last call and why, and how far a batch is. Kept outside React state so a row re-renders only when its
// own mark changes (each row reads one short string), not every row on every click.
import { createContext, useContext, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import type { MenuAt } from "../../../ui/menu-model";

/** What a batch did, so Retry can do it again for the ones that failed. `day`: a local midnight, or null to clear. */
export type BulkAction = { kind: "complete" } | { kind: "due"; day: number | null } | { kind: "delete" };

export type BulkFailure = { title: string; reason: string; retryable: boolean };

export type BulkState = {
  on: boolean;
  selected: ReadonlySet<string>;
  /** Why each to-do's last call failed; a failed one stays selected until it is retried or deselected. */
  failed: ReadonlyMap<string, BulkFailure>;
  /** The last row clicked without Shift: where a Shift+click's range starts. */
  anchor?: string;
  /** A batch under way: how many of how many are through. */
  progress: { done: number; total: number } | null;
  /** What the last batch did (Retry repeats it). */
  last?: BulkAction;
  /** A batch of completes just went through: the bar says so with Undo for a few seconds (no toast over the bar). */
  undo: readonly { count: number; run: () => void }[];
};

const OFF: BulkState = { on: false, selected: new Set(), failed: new Map(), progress: null, undo: [] };

export class TodoBulkStore {
  private state: BulkState = OFF;
  private readonly listeners = new Set<() => void>();
  /** The ids of the rows on screen, top to bottom (the list's DOM order): Shift ranges and Select all read it. */
  orderedIds: () => string[] = () => [];
  /** Opens, at a right click on a row while selecting, what the bar does for all that is picked (TodoBulkBar sets it). */
  openMenu: ((at: MenuAt) => void) | null = null;

  get = (): BulkState => this.state;

  subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  set(patch: Partial<BulkState>) {
    this.state = { ...this.state, ...patch };
    this.listeners.forEach((l) => l());
  }

  enter(ids: readonly string[] = []) {
    this.set({ on: true, selected: new Set(ids), failed: new Map(), anchor: ids[0], progress: null, last: undefined });
  }

  exit() {
    if (this.state.on) this.set(OFF);
  }

  /** A row's click: picks or unpicks it; with Shift, picks every row between the last one clicked and this one. */
  toggle(id: string, range = false) {
    const s = this.state;
    if (!s.on || s.progress) return;
    const selected = new Set(s.selected);
    const failed = new Map(s.failed);
    const order = range && s.anchor ? this.orderedIds() : [];
    const from = order.indexOf(s.anchor ?? ""), to = order.indexOf(id);
    if (from >= 0 && to >= 0) {
      for (const x of order.slice(Math.min(from, to), Math.max(from, to) + 1)) selected.add(x);
      this.set({ selected });
      return;
    }
    if (selected.delete(id)) failed.delete(id);
    else selected.add(id);
    this.set({ selected, failed, anchor: id });
  }

  /** A section's header: picks all of `ids`, or unpicks them when they all are already. */
  toggleMany(ids: readonly string[]) {
    const s = this.state;
    if (!s.on || s.progress || ids.length === 0) return;
    const selected = new Set(s.selected);
    const failed = new Map(s.failed);
    const all = ids.every((id) => selected.has(id));
    for (const id of ids) {
      if (all) {
        selected.delete(id);
        failed.delete(id);
      } else selected.add(id);
    }
    this.set({ selected, failed });
  }

  /** Cmd/Ctrl+A: every row on screen. */
  selectAll() {
    const s = this.state;
    if (!s.on || s.progress) return;
    this.set({ selected: new Set([...s.selected, ...this.orderedIds()]) });
  }

  /** Drops the ids of to-dos the list no longer has (deleted here or elsewhere). */
  prune(present: ReadonlySet<string>) {
    const s = this.state;
    if (!s.on || s.progress) return;
    const gone = [...s.selected].filter((id) => !present.has(id));
    if (gone.length === 0) return;
    const selected = new Set(s.selected);
    const failed = new Map(s.failed);
    for (const id of gone) {
      selected.delete(id);
      failed.delete(id);
    }
    this.set({ selected, failed });
  }
}

export const TodoBulkContext = createContext<TodoBulkStore | null>(null);

const never = () => () => {};
const offSnapshot = () => undefined;

/** A row's mark, as one string so an unchanged row skips its render: undefined while not selecting, "0" not picked,
 *  "1" picked, "!" + why for a picked one whose last call failed. */
function rowSnapshot(s: BulkState, id: string): string | undefined {
  if (!s.on) return undefined;
  const error = s.failed.get(id)?.reason;
  if (error !== undefined) return `!${error}`;
  return s.selected.has(id) ? "1" : "0";
}

export type BulkRowMark = { selected: boolean; error?: string };

/** This row's mark while the list is selecting; undefined otherwise (and outside the list). */
export function useBulkRow(id: string): BulkRowMark | undefined {
  const store = useContext(TodoBulkContext);
  const snap = useSyncExternalStore(
    store ? store.subscribe : never,
    store ? () => rowSnapshot(store.get(), id) : offSnapshot,
    store ? () => rowSnapshot(store.get(), id) : offSnapshot,
  );
  if (snap === undefined) return undefined;
  if (snap.startsWith("!")) return { selected: true, error: snap.slice(1) };
  return { selected: snap === "1" };
}

/** The mounted rows in a list or section, in display order and without duplicate IDs. */
export function orderedRowIds(box: HTMLElement | null): string[] {
  return box ? [...new Set(Array.from(box.querySelectorAll<HTMLElement>("[data-todo]"), (row) => row.dataset.todo!))] : [];
}

/** Section selection and keyboard selection both use the mounted rows, not children hidden by a fold. */
export function useBulkSection<T extends HTMLElement = HTMLDivElement>(folded: boolean) {
  const store = useContext(TodoBulkContext);
  const on = useBulkOn(store) && !folded;
  const ref = useRef<T>(null);
  const [ids, setIds] = useState<string[]>([]);
  useLayoutEffect(() => {
    const box = ref.current;
    if (!on || !box) return;
    const readRows = () => {
      const next = orderedRowIds(box);
      setIds((prev) => prev.length === next.length && prev.every((id, i) => id === next[i]) ? prev : next);
    };
    readRows();
    const observer = new MutationObserver(readRows);
    observer.observe(box, { childList: true, subtree: true, attributes: true, attributeFilter: ["data-todo"] });
    return () => observer.disconnect();
  }, [on]);
  const read = (): "none" | "some" | "all" | undefined => {
    const s = store?.get();
    if (!on || !s || ids.length === 0) return undefined;
    const n = ids.reduce((k, id) => k + (s.selected.has(id) ? 1 : 0), 0);
    return n === 0 ? "none" : n === ids.length ? "all" : "some";
  };
  const state = useSyncExternalStore(store ? store.subscribe : never, read, read);
  return { ref, ids, state };
}

/** Whether the list is selecting (for the parts that change with the mode, not with each pick). */
export function useBulkOn(store: TodoBulkStore | null): boolean {
  const read = () => Boolean(store?.get().on);
  return useSyncExternalStore(store ? store.subscribe : never, read, read);
}

/** The whole state, for the bar. */
export function useBulkState(store: TodoBulkStore): BulkState {
  return useSyncExternalStore(store.subscribe, store.get, store.get);
}
