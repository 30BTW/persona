/**
 * Pure TypeScript conversation subtask click route resolver aligned with Web
 * `web/src/lib/handoff.ts` (`taskRoute` / `openTask`).
 *
 * Rule:
 * - When a task is awaiting personal owner verification (`user_check`), open the task detail page.
 * - Otherwise, if the task has an active launchable Agent (`!released_at && !dismissed_at &&
 *   !start_error && machine_id && session_id`), prefer the most urgent Agent session
 *   (`needs_you` / `waiting` > `unread` / `interrupted` / `usage_limit` > `working` > newest `updated_at`),
 *   constructing a fallback session target from the agent record if the session list does not yet list it.
 * - Otherwise (starting, failed start, no active Agent), fall back to the task detail page.
 *
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

export interface ConversationSubtaskSessionLike {
  readonly id?: string;
  readonly kind?: string;
  readonly title?: string;
  readonly state?: string;
  readonly manager?: string;
  readonly group?: string;
  readonly machine?: string;
  readonly session?: string;
  readonly path?: string;
  readonly raw?: string;
  readData?: () => Record<string, Object>;
  data?: () => Record<string, Object>;
}

export interface ConversationSubtaskAgentFallback {
  readonly machineId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly cwd: string;
  readonly manager: string;
  readonly group: string;
  readonly agent: Record<string, Object>;
}

export interface ConversationSubtaskRoute<TSession extends ConversationSubtaskSessionLike = ConversationSubtaskSessionLike> {
  readonly kind: 'session' | 'todo';
  readonly session?: TSession;
  readonly fallback?: ConversationSubtaskAgentFallback;
}

export interface ConversationSubtaskRouteOptions<TSession extends ConversationSubtaskSessionLike = ConversationSubtaskSessionLike> {
  readonly todo: Record<string, Object> | undefined | null;
  readonly sessions?: readonly TSession[];
  readonly owner?: string;
  readonly group?: string;
  readonly nowMs?: number;
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function text(rec: Record<string, Object>, key: string): string {
  const value = rec[key];
  return typeof value === 'string' ? value.trim() : '';
}

function bool(rec: Record<string, Object>, key: string): boolean {
  return rec[key] === true;
}

function rows(rec: Record<string, Object>, key: string): Record<string, Object>[] {
  const value = rec[key];
  if (!Array.isArray(value)) return [];
  const out: Record<string, Object>[] = [];
  for (const item of value as Object[]) {
    out.push(asRecord(item));
  }
  return out;
}

function parseIsoMs(raw: string): number {
  if (!raw) return 0;
  const parsed = Date.parse(raw);
  return Number.isFinite(parsed) ? parsed : 0;
}

function sessionData(session: ConversationSubtaskSessionLike | undefined): Record<string, Object> {
  if (!session) return {};
  if (typeof session.readData === 'function') {
    try {
      return asRecord(session.readData());
    } catch (_) {
      return {};
    }
  }
  if (typeof session.data === 'function') {
    try {
      return asRecord(session.data());
    } catch (_) {
      return {};
    }
  }
  if (typeof session.raw === 'string' && session.raw.trim()) {
    try {
      return asRecord(JSON.parse(session.raw) as Object);
    } catch (_) {
      return {};
    }
  }
  return {};
}

/**
 * Matches Web `reviewState(todo) === "user_check"` (`web/src/lib/supervision.ts`):
 * a closed (`done_at` / `done`) task with `supervision.state === 'user_check'` has been accepted,
 * so only an open task whose effective review state is `'user_check'` stays on the task detail page.
 */
export function todoReviewStateIsUserCheck(todo: Record<string, Object> | undefined | null): boolean {
  const rec = asRecord(todo);
  if (!Object.keys(rec).length) return false;
  if (text(rec, 'done_at') || bool(rec, 'done')) return false;
  const supervision = asRecord(rec['supervision']);
  const state = text(supervision, 'state') || text(supervision, 'review_state') || text(rec, 'review_state');
  return state === 'user_check';
}

/** Active linked Agents eligible to open directly from a conversation subtask tap. */
export function launchableTaskAgents(todo: Record<string, Object> | undefined | null): Record<string, Object>[] {
  const rec = asRecord(todo);
  return rows(rec, 'agents').filter((agent: Record<string, Object>): boolean =>
    !text(agent, 'released_at') &&
    !text(agent, 'dismissed_at') &&
    !text(agent, 'start_error') &&
    !!text(agent, 'machine_id') &&
    !!text(agent, 'session_id')
  );
}

function sessionMatchesAgent(
  candidate: ConversationSubtaskSessionLike,
  machineId: string,
  sessionId: string,
  owner: string,
  group: string
): boolean {
  if (candidate.kind && candidate.kind !== 'session') return false;
  if ((candidate.machine || '').trim() !== machineId) return false;
  const candidateSessionId = (candidate.session || candidate.id || '').trim();
  if (candidateSessionId !== sessionId) return false;
  const candidateManager = (candidate.manager || '').trim();
  if (owner && candidateManager && candidateManager !== owner) return false;
  const candidateGroup = (candidate.group || '').trim();
  if (group && candidateGroup && candidateGroup !== group) return false;
  return true;
}

function sessionUrgencyScore(
  session: ConversationSubtaskSessionLike | undefined,
  data: Record<string, Object>,
  nowMs: number
): number {
  if (!session) return -1;
  const state = (session.state || text(data, 'state') || text(data, 'status')).trim().toLowerCase();
  if (state === 'needs_you' || state === 'blocked') return 6;
  if (state === 'waiting') return 5;
  const turnError = text(data, 'turn_error');
  const turnErrorKind = text(data, 'turn_error_kind');
  const idleOrUnread = state === 'idle' || state === 'unread';
  if (turnError && idleOrUnread) {
    if (turnErrorKind === 'usage_limit') {
      const work = asRecord(data['work']);
      const resetAt = parseIsoMs(text(data, 'turn_error_resets_at') || text(work, 'resets_at'));
      if (resetAt === 0 || nowMs <= resetAt + 10 * 60 * 1000) return 4;
    }
    return 4.5;
  }
  if (state === 'unread') return 3.5;
  if (state === 'working' || state === 'running' || state === 'starting' || state === 'not_started') return 3;
  if (state === 'idle') return 2;
  if (state === 'unknown') return 1;
  return 0;
}

function candidateUpdatedMs(agent: Record<string, Object>, data: Record<string, Object>): number {
  const fromSession = Math.max(
    parseIsoMs(text(data, 'updated_at')),
    parseIsoMs(text(data, 'state_since')),
    parseIsoMs(text(data, 'last_activity_at'))
  );
  if (fromSession > 0) return fromSession;
  return Math.max(
    parseIsoMs(text(agent, 'updated_at')),
    parseIsoMs(text(agent, 'linked_at'))
  );
}

/**
 * Resolves where tapping a task/subtask inside a conversation should navigate:
 * - `{ kind: 'todo' }` when `user_check` or no active launchable Agent exists;
 * - `{ kind: 'session', session }` when matched in `sessions`;
 * - `{ kind: 'session', fallback }` when an active launchable Agent is on the todo but not yet in `sessions`.
 */
export function resolveConversationSubtaskRoute<TSession extends ConversationSubtaskSessionLike>(
  options: ConversationSubtaskRouteOptions<TSession>
): ConversationSubtaskRoute<TSession> {
  const todo = asRecord(options.todo);
  if (!Object.keys(todo).length || todoReviewStateIsUserCheck(todo)) {
    return { kind: 'todo' };
  }
  const agents = launchableTaskAgents(todo);
  if (agents.length === 0) {
    return { kind: 'todo' };
  }
  const sessions = options.sessions || [];
  const owner = (options.owner || text(todo, 'manager')).trim();
  const group = (options.group || '').trim();
  const nowMs = typeof options.nowMs === 'number' && Number.isFinite(options.nowMs) ? options.nowMs : Date.now();

  let bestAgent: Record<string, Object> | undefined = undefined;
  let bestSession: TSession | undefined = undefined;
  let bestScore = -Infinity;
  let bestUpdated = -Infinity;

  for (const agent of agents) {
    const machineId = text(agent, 'machine_id');
    const sessionId = text(agent, 'session_id');
    let matched: TSession | undefined = undefined;
    for (const candidate of sessions) {
      if (sessionMatchesAgent(candidate, machineId, sessionId, owner, group)) {
        matched = candidate;
        break;
      }
    }
    const data = sessionData(matched);
    const score = sessionUrgencyScore(matched, data, nowMs);
    const updated = candidateUpdatedMs(agent, data);
    if (!bestAgent || score > bestScore || (score === bestScore && updated > bestUpdated)) {
      bestAgent = agent;
      bestSession = matched;
      bestScore = score;
      bestUpdated = updated;
    }
  }

  if (!bestAgent) {
    return { kind: 'todo' };
  }
  if (bestSession) {
    return { kind: 'session', session: bestSession };
  }
  const machineId = text(bestAgent, 'machine_id');
  const sessionId = text(bestAgent, 'session_id');
  return {
    kind: 'session',
    fallback: {
      machineId,
      sessionId,
      title: text(bestAgent, 'title') || text(bestAgent, 'agent') || sessionId,
      cwd: text(bestAgent, 'cwd'),
      manager: owner,
      group,
      agent: bestAgent
    }
  };
}
