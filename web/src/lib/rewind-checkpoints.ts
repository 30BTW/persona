// Turn checkpoints for "Rewind to here" (Labs: workspace_checkpoint_rewind). Read only while that Labs switch is on and
// something asks for them: a message menu that can rewind, or the optional fork shortcut (#36533). Opening a chat reads
// nothing, so a default install makes no request and adds no bytes to the first screen.
import { api, ApiError, credentialOwner, onCredentialChange, sessionPath, subscribeCredentialOwner } from "./api";
import { promptsOf, type CheckpointPreview, type CheckpointTurn } from "./rewind";
import type { Item } from "./types";

export async function loadCheckpoints(mid: string, sid: string, signal?: AbortSignal): Promise<CheckpointTurn[]> {
  const res = await api<{ checkpoints: CheckpointTurn[] }>(`${sessionPath(mid, sid)}/checkpoints`, { signal });
  return res.checkpoints ?? [];
}

/**
 * Fetches a bounded, read-only preview of which workspace files will be restored or removed when rewinding to `turn`.
 * Returns `null` when talking to an older hub or node that does not implement checkpoint preview yet.
 */
export async function loadCheckpointPreview(
  mid: string,
  sid: string,
  turn: number,
  signal?: AbortSignal,
): Promise<CheckpointPreview | null> {
  try {
    const res = await api<CheckpointPreview>(`${sessionPath(mid, sid)}/checkpoints/preview?turn=${encodeURIComponent(String(turn))}`, { signal });
    return {
      ...res,
      restore_files: res.restore_files ?? [],
      remove_files: res.remove_files ?? [],
    };
  } catch (e: unknown) {
    if (
      e instanceof ApiError
      && (e.status === 404 || e.status === 405 || e.status === 501 || e.code === "checkpoint_preview_unsupported")
    ) {
      return null;
    }
    throw e;
  }
}

/**
 * The checkpoint that restores the state before a prompt. The node captures a turn when it ends, so the state before
 * the Nth prompt (0-based N ≥ 1) is turn N. The first prompt has no earlier turn.
 */
export function checkpointForPrompt(items: readonly Item[], messageId: string, points: readonly CheckpointTurn[]): CheckpointTurn | null {
  const idx = promptsOf(items as Item[]).findIndex((p) => p.id === messageId);
  if (idx < 1) return null;
  return points.find((p) => p.turn === idx) ?? null;
}

/** Reads one chat's checkpoints from its computer. */
export type CheckpointLoader = (signal: AbortSignal) => Promise<CheckpointTurn[]>;

interface CheckpointSession {
  items: readonly Item[];
  points: readonly CheckpointTurn[];
  /** Reads the checkpoints on request; absent when they are already known. */
  load?: CheckpointLoader;
  /** How many prompts the last read covered, failed or not; a later prompt makes the next request read again. */
  readFor?: number;
  reading?: AbortController;
  /** Prompt count captured when `reading` started, so requests for newer prompts queue a follow-up read. */
  readingFor?: number;
  reread?: boolean;
  /** The last read failed because Git could not read the checkpoints (409 checkpoints_unreadable, #36558). */
  unreadable?: boolean;
}

// What the lazy rewind controller knows and the lazy reply menus read: the session's items and its checkpoints, per
// chat, and the turn a chosen menu row picked for the next runRewindTo. Both live in this lazy chunk, so none of it
// reaches the first screen.
const sessions = new Map<string, CheckpointSession>();
let pending: { key: string; turn: number } | null = null;
let version = 0;
let generation = 0;
const listeners = new Set<() => void>();

const readOwner = () => (typeof credentialOwner === "function" ? credentialOwner() : "");

function changed(): void {
  version += 1;
  for (const listener of listeners) listener();
}

function stopReading(at: CheckpointSession | undefined): void {
  at?.reading?.abort();
}

function clearAllSessions(): void {
  const had = sessions.size > 0 || pending !== null;
  for (const at of sessions.values()) stopReading(at);
  sessions.clear();
  pending = null;
  generation += 1;
  if (had) changed();
}

readOwner();
if (typeof window !== "undefined" && typeof subscribeCredentialOwner === "function") {
  subscribeCredentialOwner(clearAllSessions);
} else if (typeof onCredentialChange === "function") {
  onCredentialChange(clearAllSessions);
}

/** Calls listener whenever a chat's known checkpoints change, for useSyncExternalStore with checkpointsVersion. */
export function subscribeCheckpoints(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function checkpointsVersion(): number {
  return version;
}

/** A chat whose checkpoints are already known. */
export function registerCheckpointSession(key: string, items: readonly Item[], points: readonly CheckpointTurn[]): void {
  readOwner();
  stopReading(sessions.get(key));
  sessions.set(key, { items, points, readFor: promptsOf(items as Item[]).length });
  changed();
}

/** A chat whose checkpoints are read by load the first time requestCheckpoints asks, and again after a new prompt. */
export function watchCheckpointSession(key: string, items: readonly Item[], load: CheckpointLoader): void {
  readOwner();
  stopReading(sessions.get(key));
  sessions.set(key, { items, points: [], load });
  changed();
}

/** The chat's current items, which map a message to its prompt. Known checkpoints are kept. */
export function setCheckpointItems(key: string, items: readonly Item[]): void {
  const at = sessions.get(key);
  if (at) at.items = items;
}

/**
 * Reads the chat's checkpoints unless a read is running or the last one, failed or not, already covered every prompt.
 * Listeners hear the result. A chat registered without a loader, or not registered (the Labs switch off), reads nothing.
 */
export function requestCheckpoints(key: string): void {
  const owner = readOwner();
  const at = sessions.get(key);
  if (!at?.load) return;
  const prompts = promptsOf(at.items as Item[]).length;
  if (at.reading) {
    if (at.readingFor !== prompts) at.reread = true;
    return;
  }
  if (at.readFor === prompts) return;
  const gen = generation;
  const reading = new AbortController();
  at.reading = reading;
  at.readingFor = prompts;
  at.reread = false;
  const current = () => gen === generation && sessions.get(key) === at && !reading.signal.aborted && readOwner() === owner;
  void at.load(reading.signal)
    .then((points) => {
      if (!current()) return;
      at.points = points;
      at.unreadable = false;
    })
    .catch((e: unknown) => {
      if (!current()) return;
      at.points = [];
      at.unreadable = e instanceof ApiError && e.code === "checkpoints_unreadable";
    })
    .finally(() => {
      if (!current()) return;
      const shouldReread = at.reread === true;
      at.reading = undefined;
      at.readingFor = undefined;
      at.reread = false;
      at.readFor = prompts;
      changed();
      if (shouldReread) requestCheckpoints(key);
    });
}

export function clearCheckpointSession(key: string): void {
  const at = sessions.get(key);
  stopReading(at);
  sessions.delete(key);
  if (pending?.key === key) pending = null;
  if (at) changed();
}

/** The checkpoint that restores the state before a message in this chat, for the message menu. */
export function checkpointInSession(key: string, messageId: string): { turn: number; changed: number } | null {
  const at = sessions.get(key);
  if (!at) return null;
  const cp = checkpointForPrompt(at.items, messageId, at.points);
  return cp ? { turn: cp.turn, changed: cp.changed } : null;
}

/** Whether the chat's last read failed because Git could not read its checkpoints, so the menu can say so. */
export function checkpointsUnreadable(key: string): boolean {
  return sessions.get(key)?.unreadable === true;
}

/** The turn a menu row chose, read once by the rewind it starts (the menu and the rewind share this lazy chunk). */
export function chooseCheckpointTurn(key: string, turn: number): void {
  readOwner();
  pending = { key, turn };
}

export function takeCheckpointTurn(key: string): number | undefined {
  if (pending?.key !== key) return undefined;
  const turn = pending.turn;
  pending = null;
  return turn;
}

export function clearCheckpointTurn(key: string): void {
  if (pending?.key === key) pending = null;
}
