import type { TodoBoardProjection, TodoBoardRead } from "../../lib/todo-board-wire";
import { api, credentialOwner, enc } from "../../lib/api";
import { domainDetailGeneration, domainDetailGenerationCurrent, domainDetailOwnerCache } from "../../lib/domain-detail-cache";
import { shownManager, stampedHeaders, sameManager } from "../../lib/manager-choice";
import { applyScopedTodoBoard, getState } from "../../lib/store";
import { currentRoster } from "../../lib/managers";
import { apiTaskTwin, taskOwnerHeaders } from "../../lib/task-twin";
import type { TaskDetailsResponse } from "./types";
import { TODO_LIST_CLOSED_LIMIT, type Todo } from "../../lib/todos";
import {
  domainTaskKey,
  moduleFeatureEnabled,
  TASK_WORKSPACE_MODULE_FEATURE,
  taskDetailToTodoRow,
  taskSummaryToTodo,
} from "../../lib/todo-domain-wire";

type DomainTaskSummary = Parameters<typeof taskSummaryToTodo>[0];

export { applyTodoCountDelta } from "./board-local";

let requested: { manager: string; source: TodoBoardProjection } | undefined;

/**
 * Whether the named manager serves the Task Workspace module. A roster row that publishes the `modules` marker is
 * authoritative for that assistant: an explicit list without the flag means the module is switched off there, and the
 * scoped board must not detour to the legacy `/todos` ledger. A row without module flags (an older hub, or a roster that
 * has not arrived) falls back to the aggregate hello, which is the N-1 compatibility case.
 */
function workspaceModuleState(manager: string, features: readonly string[]): "on" | "off" | "unknown" {
  const entry = currentRoster()?.managers.find((item) => sameManager(item.id, manager));
  if (Array.isArray(entry?.module_features)) {
    return entry.module_features.includes(TASK_WORKSPACE_MODULE_FEATURE) ? "on" : "off";
  }
  return moduleFeatureEnabled(features, TASK_WORKSPACE_MODULE_FEATURE) ? "on" : "unknown";
}

/** The merged list contains all managers' totals. The shown assistant's counts need its own projection. On a hub that
 *  advertises the Task Workspace module for the target manager the strict read fetches `/modules/task-workspace/board`
 *  (the same TodoBoardProjection shape); an older hub without module flags keeps the legacy
 *  `/todos?fields=list` scoped envelope. When the target explicitly switched the module off, keep the previous/local
 *  projection instead of reading the legacy list. A transient or absent route keeps the previous projection. */
export async function refreshScopedTodoBoard(manager: string, source: TodoBoardProjection) {
  if (getState().boardsByManager || getState().todoBoard !== source) return;
  if (requested?.manager === manager && requested.source === source) return;
  const workspaceDomain = workspaceModuleState(manager, getState().features);
  if (workspaceDomain === "off") return;
  const request = requested = { manager, source };
  const owner = credentialOwner();
  try {
    let board: TodoBoardProjection | null | undefined;
    let countRevision: string | null | undefined;
    if (workspaceDomain === "on") {
      board = await api<TodoBoardProjection>("/modules/task-workspace/board", { headers: stampedHeaders(manager) });
    } else {
      const answer = await api<TodoBoardRead>("/todos", {
        query: { closed_limit: TODO_LIST_CLOSED_LIMIT, fields: "list" }, headers: stampedHeaders(manager),
      });
      board = answer.board ?? null;
      countRevision = answer.count_revision;
    }
    if (requested !== request) return;
    if (getState().todoBoard === source && shownManager() === manager && credentialOwner() === owner) {
      applyScopedTodoBoard({ manager, board: board ?? null, countRevision }, source);
      return;
    }
  } catch {
    // Keep the previous projection for this assistant on a transient failure or a hub without the route.
  }
  if (requested === request) requested = undefined;
}


/** Detail reads out at once, matching the cold lookup batch's concurrency. */
const DOMAIN_DETAIL_ENRICH_CONCURRENCY = 4;
/** A detail is reused across backbone refreshes while the summary row is unchanged and this long is fresh. */
const DOMAIN_DETAIL_REMEMBER_MS = 60_000;
/** Total budget for the bounded enrichment batch; rows still pending keep the classification floor this read. */
const DOMAIN_DETAIL_BUDGET_MS = 8_000;

/** Fallback detail enrichment for older hubs that omit inline `cards` on `/tasks` (#39368).
 *  Kept in the lazy board-reads chunk so modern hubs never pay its first-screen bundle cost. */
export async function enrichMissingDomainDetails(
  candidates: readonly DomainTaskSummary[],
  details: Map<string, Todo>,
  owner: string,
): Promise<Map<string, Todo>> {
  const cache = domainDetailOwnerCache(owner);
  const now = Date.now();
  const pending: DomainTaskSummary[] = [];
  for (const summary of candidates) {
    const key = domainTaskKey(summary);
    const kept = cache.get(key) ?? (!summary.manager ? cache.get(summary.id) : undefined);
    // A clock boundary can change the decision group without a task edit.
    if (kept && kept.updatedAt === summary.updated_at && kept.todo.freshness === summary.freshness &&
        kept.todo.freshness_reason === summary.freshness_reason && kept.todo.freshness_checked_at === summary.freshness_checked_at &&
        now - kept.at < DOMAIN_DETAIL_REMEMBER_MS) {
      details.set(key, kept.todo);
    } else {
      cache.delete(key);
      pending.push(summary);
    }
  }
  const startedAt = Date.now();
  const budgetLeft = () => Date.now() - startedAt < DOMAIN_DETAIL_BUDGET_MS;
  let cursor = 0;
  const worker = async () => {
    while (cursor < pending.length && budgetLeft()) {
      const summary = pending[cursor++];
      const id = summary.id;
      const key = domainTaskKey(summary);
      const current = () => owner === credentialOwner();
      // Capture the invalidation generation before the request: a decision write landing while this read is in
      // flight must not let the stale answer repopulate the cache (#38691 P2).
      const generation = domainDetailGeneration(id);
      const encodedId = enc(id);
      const ownerHeaders = taskOwnerHeaders(encodedId, summary.manager);
      try {
        const body = await apiTaskTwin<{ todo?: Todo } | TaskDetailsResponse>(
          `/tasks/${encodedId}`,
          `/todos/${encodedId}`,
          // A slow detail must not hold the whole backbone paint: the classification floor keeps the row visible, and
          // the next read retries. Shorter than the default 45s list timeout.
          { timeout: 8_000, isAuthContextCurrent: current, ...(ownerHeaders ? { headers: ownerHeaders } : {}) },
        );
        if (!current()) return;
        const todo = "task" in body ? taskDetailToTodoRow(body.task) : body.todo;
        if (todo && todo.id === id) {
          const stamped = summary.manager && !todo.manager ? { ...todo, manager: summary.manager } : todo;
          details.set(key, stamped);
          // Only cache when no write/change invalidated this id during the read. The returned map may still paint
          // this read; the next read refetches the post-write detail.
          if (domainDetailGenerationCurrent(id, generation)) {
            cache.set(key, { updatedAt: summary.updated_at, at: Date.now(), todo: stamped });
          }
        }
      } catch {
        // A failed/missing detail is not fatal: enrichDomainTaskRows applies the conservative classification floor.
      }
    }
  };
  const pool = Promise.all(Array.from({ length: Math.min(DOMAIN_DETAIL_ENRICH_CONCURRENCY, pending.length) }, worker));
  // A total budget keeps a slow/overloaded hub from delaying the whole list paint. The pool keeps settling in the
  // background and fills the cache for the next read; rows it has not returned use the classification floor now.
  let budgetTimer: ReturnType<typeof setTimeout> | undefined;
  const budget = new Promise<void>((resolve) => { budgetTimer = setTimeout(resolve, DOMAIN_DETAIL_BUDGET_MS); });
  await Promise.race([pool.finally(() => clearTimeout(budgetTimer)), budget]);
  clearTimeout(budgetTimer);
  return details;
}
