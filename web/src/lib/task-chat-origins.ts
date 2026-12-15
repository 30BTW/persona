// Scheduled-task fallback for conversation origins on hubs that send no `origin` (#25038, matching iOS
// `AssistantTaskChats` + `AutoConversations.source(of:tasks:)`). Modern hubs stamp `origin` on every row, so
// `needsTaskChatFallback` stays false and this module issues zero requests; when any non-main, non-background
// conversation lacks `origin` while online, it reads `GET /assistant/tasks` and `GET /assistant/runs` once per
// credential owner and manager, refreshes on `assistant_schedule` / non-resumed `hello` / new unmarked chats, and
// shares confirmed reads from the Scheduled Tasks page.
import { useEffect, useMemo, useSyncExternalStore } from "react";
import { api, credentialOwner, getToken, subscribeCredentialOwner } from "./api";
import {
  buildTaskChatFallback,
  isAside,
  needsTaskChatFallback,
  type TaskChatFallback,
  type TaskChatRun,
  type TaskChatTask,
} from "./conversation-origins";
import { chosenManager, stampedHeaders, useShownManager } from "./manager-choice";
import { isResumed } from "./reconnect";
import { onHubEvent, useStore } from "./store";
import type { Session } from "./types";

const STALE_MS = 60_000;
const RETRY_MS = 60_000;

interface CacheEntry {
  tasks: TaskChatTask[];
  runs: TaskChatRun[];
  hasData: boolean;
  askedAt: number;
  failedAt: number;
  asking: boolean;
  again: boolean;
  signature: string;
}

interface ActiveScope {
  owner: string;
  manager: string;
  chosen: string | undefined;
  signature: string;
}

const cache = new Map<string, CacheEntry>();
const activeScopes = new Map<string, { count: number; scope: ActiveScope }>();
const listeners = new Set<() => void>();
let version = 0;
let started = false;

const scopeKey = (owner: string, manager: string) => JSON.stringify([owner, manager]);

function notify() {
  version++;
  listeners.forEach((l) => l());
}

function emptyEntry(): CacheEntry {
  return { tasks: [], runs: [], hasData: false, askedAt: 0, failedAt: 0, asking: false, again: false, signature: "" };
}

function entryFor(key: string): CacheEntry {
  let entry = cache.get(key);
  if (!entry) {
    entry = emptyEntry();
    cache.set(key, entry);
  }
  return entry;
}

function taskSummary(tasks: readonly TaskChatTask[]): TaskChatTask[] {
  return tasks.map(({ id, title, session_id, run_session_id, last_session_id }) => ({
    id,
    ...(title ? { title } : {}),
    ...(session_id ? { session_id } : {}),
    ...(run_session_id ? { run_session_id } : {}),
    ...(last_session_id ? { last_session_id } : {}),
  }));
}

function runSummary(runs: readonly TaskChatRun[]): TaskChatRun[] {
  return runs.map(({ ref_id, session_id }) => ({
    ...(ref_id ? { ref_id } : {}),
    ...(session_id ? { session_id } : {}),
  }));
}

function fallbackSignature(tasks: readonly TaskChatTask[], runs: readonly TaskChatRun[]): string {
  return JSON.stringify([tasks, runs]);
}

function unmarkedSignature(
  conversations: readonly Pick<Session, "origin" | "session_id">[],
  main?: string,
  background?: string,
): string {
  const ids: string[] = [];
  for (const c of conversations) {
    if (!c.session_id || c.session_id === main || (background && c.session_id === background) || isAside(c)) continue;
    if (!c.origin?.trim()) ids.push(c.session_id);
  }
  ids.sort();
  return ids.join("\0");
}

function startHubListeners() {
  if (started) return;
  started = true;
  const refreshActive = () => {
    for (const entry of cache.values()) {
      entry.askedAt = 0;
      entry.failedAt = 0;
    }
    for (const [key, item] of activeScopes) {
      if (item.count > 0 && item.scope.owner === credentialOwner()) {
        void readScope(key, item.scope, true);
      }
    }
  };
  onHubEvent("assistant_schedule", refreshActive);
  onHubEvent("hello", (msg) => {
    if (!isResumed(msg)) refreshActive();
  });
}

async function readScope(key: string, scope: ActiveScope, fresh: boolean) {
  const entry = entryFor(key);
  if (entry.asking) {
    entry.again ||= fresh;
    entry.signature = scope.signature;
    return;
  }
  const now = Date.now();
  if (!fresh) {
    // A fresh read seeded by Routines covers the initial unmarked list until a newer unmarked chat appears.
    if (entry.hasData && entry.signature === "" && entry.askedAt && now - entry.askedAt < STALE_MS) {
      entry.signature = scope.signature;
      return;
    }
    if (entry.failedAt && now - entry.failedAt < RETRY_MS && entry.signature === scope.signature) return;
    if (entry.askedAt && now - entry.askedAt < STALE_MS && entry.signature === scope.signature) return;
  }
  entry.asking = true;
  entry.signature = scope.signature;
  const token = getToken();
  const readOptions = {
    token,
    tokenOwner: scope.owner,
    headers: stampedHeaders(scope.chosen),
    isAuthContextCurrent: () => credentialOwner() === scope.owner,
  };
  try {
    const [tasksResult, runsResult] = await Promise.allSettled([
      api<{ tasks?: TaskChatTask[] }>("/assistant/tasks", readOptions),
      api<{ runs?: TaskChatRun[] }>("/assistant/runs", readOptions),
    ]);
    if (credentialOwner() !== scope.owner) return;
    const tasksOk = tasksResult.status === "fulfilled";
    const runsOk = runsResult.status === "fulfilled";
    if (!tasksOk && !runsOk) {
      entry.failedAt = Date.now();
      return;
    }
    const nextTasks = tasksOk ? taskSummary(Array.isArray(tasksResult.value?.tasks) ? tasksResult.value.tasks : []) : entry.tasks;
    const nextRuns = runsOk ? runSummary(Array.isArray(runsResult.value?.runs) ? runsResult.value.runs : []) : entry.runs;
    const prevSig = entry.hasData ? fallbackSignature(entry.tasks, entry.runs) : "";
    const nextSig = fallbackSignature(nextTasks, nextRuns);
    entry.tasks = nextTasks;
    entry.runs = nextRuns;
    entry.hasData = true;
    entry.askedAt = Date.now();
    entry.failedAt = 0;
    if (prevSig !== nextSig) notify();
  } finally {
    entry.asking = false;
    if (entry.again) {
      entry.again = false;
      const active = activeScopes.get(key);
      if (active && active.count > 0 && credentialOwner() === scope.owner) {
        void readScope(key, active.scope, true);
      }
    }
  }
}

/** Records tasks or runs already fetched by the Scheduled Tasks page for the given owner and manager. */
export function noteTaskChatSchedule(
  owner: string,
  manager: string,
  update: { tasks?: readonly TaskChatTask[]; runs?: readonly TaskChatRun[] },
): void {
  const key = scopeKey(owner, manager);
  const entry = entryFor(key);
  const nextTasks = update.tasks ? taskSummary(update.tasks) : entry.tasks;
  const nextRuns = update.runs ? runSummary(update.runs) : entry.runs;
  const prevSig = entry.hasData ? fallbackSignature(entry.tasks, entry.runs) : "";
  const nextSig = fallbackSignature(nextTasks, nextRuns);
  entry.tasks = nextTasks;
  entry.runs = nextRuns;
  entry.hasData = true;
  entry.askedAt = Date.now();
  entry.failedAt = 0;
  if (prevSig !== nextSig) notify();
}

function subscribe(listener: () => void) {
  startHubListeners();
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Resolves the scheduled-task fallback for conversation origins when connected to a hub that omits `Session.origin`
 *  (#25038). Returns `undefined` when every listed conversation already carries a hub `origin` or when no scheduled
 *  task metadata has been loaded yet. */
export function useTaskChatFallback(
  conversations: readonly Pick<Session, "origin" | "session_id">[],
  main?: string,
  background?: string,
): TaskChatFallback | undefined {
  const needed = needsTaskChatFallback(conversations, main, background);
  const conn = useStore((s) => s.conn);
  const manager = useShownManager();
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  useSyncExternalStore(subscribe, () => version, () => version);
  const key = scopeKey(owner, manager);
  const sig = useMemo(
    () => (needed ? unmarkedSignature(conversations, main, background) : ""),
    [needed, conversations, main, background],
  );

  useEffect(() => {
    if (!needed || conn !== "online") return;
    startHubListeners();
    const scope: ActiveScope = { owner, manager, chosen: chosenManager() ?? undefined, signature: sig };
    const existing = activeScopes.get(key);
    activeScopes.set(key, { count: (existing?.count ?? 0) + 1, scope });
    void readScope(key, scope, false);
    return () => {
      const current = activeScopes.get(key);
      if (!current) return;
      if (current.count <= 1) activeScopes.delete(key);
      else activeScopes.set(key, { ...current, count: current.count - 1 });
    };
  }, [needed, conn, key, owner, manager, sig]);

  const entry = needed ? cache.get(key) : undefined;
  const hasData = entry?.hasData ?? false;
  const tasks = entry?.tasks;
  const runs = entry?.runs;
  return useMemo(() => {
    if (!needed || !hasData || !tasks || !runs) return undefined;
    if (!tasks.length && !runs.length) return undefined;
    return buildTaskChatFallback(tasks, runs, main);
  }, [needed, hasData, tasks, runs, main]);
}

/** Tests: clears cached scheduled-task fallback entries. */
export function forgetTaskChatFallback(): void {
  cache.clear();
  activeScopes.clear();
  version++;
}
