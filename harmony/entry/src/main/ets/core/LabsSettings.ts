/**
 * Assistant-scoped `todos_v2` Labs setting, SLA attention preferences,
 * optimistic-lock conflict detection, explicit `X-Persona-Manager` headers,
 * and `labs_seen` state helpers aligned with:
 * - `server/internal/assistant/profile.go`
 * - `server/internal/assistant/profile_write.go`
 * - `web/src/lib/labs-todos-v2.ts`
 * - `web/src/lib/labs-seen.ts`
 *
 * Pure TypeScript with zero ArkUI imports so host tests can import directly.
 */

export type TodosV2AutoSeen = 'off' | 'subtasks' | 'all_autonomous';
export type VisualAnswersDensity = 'auto' | 'compact' | 'text_only';

export const LAB_ID_TODOS_V2: string = 'todos_v2';
export const LAB_ID_TIMELINE_HIGHLIGHTS: string = 'timeline_highlights';
export const LAB_ID_TASKS_KERNEL: string = 'tasks_kernel';
export const LAB_ID_INTELLIGENT_UI_V1: string = 'intelligent_ui_v1';
export const LAB_ID_SETTINGS_V2: string = 'settings_v2';
export const LAB_ID_OWNER_WORDS_TRIAGE: string = 'owner_words_triage_enabled';
export const LAB_ID_VERIFY_DRAWER: string = 'verify_drawer';
export const VERIFY_DRAWER_STORAGE_KEY: string = 'persona.labs.verify_drawer';
export const TODOS_V2_MANAGER_HEADER: string = 'X-Persona-Manager';

export const TODOS_V2_AUTO_SEEN_OPTIONS: readonly TodosV2AutoSeen[] = ['off', 'subtasks', 'all_autonomous'];
export const VISUAL_ANSWERS_DENSITY_OPTIONS: readonly VisualAnswersDensity[] = ['auto', 'compact', 'text_only'];
export const TODOS_V2_PENDING_REVIEW_SLA_OPTIONS: readonly number[] = [0, 12, 24, 48];
export const TODOS_V2_CAN_WAIT_SLA_OPTIONS: readonly number[] = [0, 24, 48, 72];
export const TODOS_V2_DIGEST_WINDOW_OPTIONS: readonly number[] = [0, 30, 60, 120];

export interface TodosV2QuietHoursRange {
  readonly start: string;
  readonly end: string;
}

export interface ResolvedTodosV2AttentionPrefs {
  readonly todos_v2_auto_seen: TodosV2AutoSeen;
  readonly todos_v2_pending_review_sla_hours: number;
  readonly todos_v2_can_wait_sla_hours: number;
  readonly todos_v2_fold_children: boolean;
  readonly todos_v2_quiet_hours: string;
  readonly todos_v2_digest_window_minutes: number;
}

export interface TodosV2AttentionPrefsPatch {
  readonly todos_v2_auto_seen?: TodosV2AutoSeen;
  readonly todos_v2_pending_review_sla_hours?: number;
  readonly todos_v2_can_wait_sla_hours?: number;
  readonly todos_v2_fold_children?: boolean;
  readonly todos_v2_quiet_hours?: string;
  readonly todos_v2_digest_window_minutes?: number;
}

const QUIET_HOURS_RE: RegExp = /^([01]\d|2[0-3]):([0-5]\d)-([01]\d|2[0-3]):([0-5]\d)$/;

export function defaultTodosV2AttentionPrefs(): ResolvedTodosV2AttentionPrefs {
  return {
    todos_v2_auto_seen: 'all_autonomous',
    todos_v2_pending_review_sla_hours: 24,
    todos_v2_can_wait_sla_hours: 48,
    todos_v2_fold_children: true,
    todos_v2_quiet_hours: '',
    todos_v2_digest_window_minutes: 0
  };
}

export function isValidTodosV2QuietHours(raw: string): boolean {
  if (raw === '') return true;
  const match = QUIET_HOURS_RE.exec(raw);
  if (!match) return false;
  return `${match[1]}:${match[2]}` !== `${match[3]}:${match[4]}`;
}

export function parseTodosV2QuietHours(raw: string): TodosV2QuietHoursRange | null {
  const trimmed = (raw || '').trim();
  if (!trimmed || !isValidTodosV2QuietHours(trimmed)) return null;
  const match = QUIET_HOURS_RE.exec(trimmed);
  if (!match) return null;
  return { start: `${match[1]}:${match[2]}`, end: `${match[3]}:${match[4]}` };
}

export function isTodosV2Supported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['todos_v2'] === 'boolean';
}

/**
 * When the hub omits `todos_v2` (older hub or unset preference), Persona defaults
 * to the unified hub/todos_v2 workflow (`true`). An explicit `false` opts out.
 */
export function resolveTodosV2Enabled(raw: Record<string, Object> | undefined, fallback: boolean = true): boolean {
  if (!raw) return fallback;
  const flag = raw['todos_v2'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

export function resolveTodosV2AttentionPrefs(
  raw: Record<string, Object> | undefined,
  previous?: ResolvedTodosV2AttentionPrefs
): ResolvedTodosV2AttentionPrefs {
  const base = previous || defaultTodosV2AttentionPrefs();
  if (!raw) return base;

  const autoRaw = raw['todos_v2_auto_seen'];
  const autoSeen: TodosV2AutoSeen = typeof autoRaw === 'string' &&
    (TODOS_V2_AUTO_SEEN_OPTIONS as readonly string[]).includes(autoRaw)
    ? (autoRaw as TodosV2AutoSeen)
    : base.todos_v2_auto_seen;

  const pendingRaw = raw['todos_v2_pending_review_sla_hours'];
  const pendingReview = typeof pendingRaw === 'number' && Number.isInteger(pendingRaw) &&
    TODOS_V2_PENDING_REVIEW_SLA_OPTIONS.includes(pendingRaw)
    ? pendingRaw
    : base.todos_v2_pending_review_sla_hours;

  const canWaitRaw = raw['todos_v2_can_wait_sla_hours'];
  const canWait = typeof canWaitRaw === 'number' && Number.isInteger(canWaitRaw) &&
    TODOS_V2_CAN_WAIT_SLA_OPTIONS.includes(canWaitRaw)
    ? canWaitRaw
    : base.todos_v2_can_wait_sla_hours;

  const foldRaw = raw['todos_v2_fold_children'];
  const foldChildren = typeof foldRaw === 'boolean' ? foldRaw : base.todos_v2_fold_children;

  const quietRaw = raw['todos_v2_quiet_hours'];
  const quietHours = typeof quietRaw === 'string' && isValidTodosV2QuietHours(quietRaw.trim())
    ? quietRaw.trim()
    : base.todos_v2_quiet_hours;

  const digestRaw = raw['todos_v2_digest_window_minutes'];
  const digestWindow = typeof digestRaw === 'number' && Number.isInteger(digestRaw) &&
    TODOS_V2_DIGEST_WINDOW_OPTIONS.includes(digestRaw)
    ? digestRaw
    : base.todos_v2_digest_window_minutes;

  return {
    todos_v2_auto_seen: autoSeen,
    todos_v2_pending_review_sla_hours: pendingReview,
    todos_v2_can_wait_sla_hours: canWait,
    todos_v2_fold_children: foldChildren,
    todos_v2_quiet_hours: quietHours,
    todos_v2_digest_window_minutes: digestWindow
  };
}

export function buildTodosV2TogglePayload(value: boolean, expected: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['todos_v2'] = value;
  payload['expected_todos_v2'] = expected;
  return payload;
}

export function isTimelineHighlightsSupported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['timeline_highlights'] === 'boolean';
}

/**
 * Assistant Labs `timeline_highlights` defaults to `false` when omitted by older hubs.
 */
export function resolveTimelineHighlightsEnabled(raw: Record<string, Object> | undefined, fallback: boolean = false): boolean {
  if (!raw) return fallback;
  const flag = raw['timeline_highlights'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

export function buildTimelineHighlightsTogglePayload(value: boolean, expected: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['timeline_highlights'] = value;
  payload['expected_timeline_highlights'] = expected;
  return payload;
}

export function isTasksKernelSupported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['tasks_kernel'] === 'boolean';
}

/**
 * Core Tasks Kernel (`tasks_kernel`, #19908) is strictly opt-in (`false` by default).
 * Older hubs omitting `tasks_kernel` remain on the standard `/todos` workflow.
 */
export function resolveTasksKernelEnabled(raw: Record<string, Object> | undefined, fallback: boolean = false): boolean {
  if (!raw) return fallback;
  const flag = raw['tasks_kernel'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

export function buildTasksKernelTogglePayload(value: boolean, expected: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['tasks_kernel'] = value;
  payload['expected_tasks_kernel'] = expected;
  return payload;
}

export function isIntelligentUIV1Supported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['intelligent_ui_v1'] === 'boolean';
}

/**
 * Assistant Labs `intelligent_ui_v1` defaults to `false` when omitted by older hubs,
 * keeping existing visual containers unchanged until opted in.
 */
export function resolveIntelligentUIV1Enabled(raw: Record<string, Object> | undefined, fallback: boolean = false): boolean {
  if (!raw) return fallback;
  const flag = raw['intelligent_ui_v1'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

export function buildIntelligentUIV1TogglePayload(value: boolean, expected: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['intelligent_ui_v1'] = value;
  payload['expected_intelligent_ui_v1'] = expected;
  return payload;
}

export function isVisualAnswersDensitySupported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  const val = raw['visual_answers_density'];
  return typeof val === 'string' && (VISUAL_ANSWERS_DENSITY_OPTIONS as readonly string[]).includes(val);
}

/**
 * Assistant `visual_answers_density` defaults to `'auto'` when omitted or unknown.
 */
export function resolveVisualAnswersDensity(
  raw: Record<string, Object> | undefined,
  fallback: VisualAnswersDensity = 'auto'
): VisualAnswersDensity {
  if (!raw) return fallback;
  const val = raw['visual_answers_density'];
  if (typeof val === 'string' && (VISUAL_ANSWERS_DENSITY_OPTIONS as readonly string[]).includes(val)) {
    return val as VisualAnswersDensity;
  }
  return fallback;
}

export function buildVisualAnswersDensityPayload(
  value: VisualAnswersDensity,
  expected: VisualAnswersDensity
): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['visual_answers_density'] = value;
  payload['expected_visual_answers_density'] = expected;
  return payload;
}

export function buildTodosV2AttentionPatchPayload(patch: TodosV2AttentionPrefsPatch): Record<string, Object> {
  const payload: Record<string, Object> = {};
  if (patch.todos_v2_auto_seen !== undefined &&
    (TODOS_V2_AUTO_SEEN_OPTIONS as readonly string[]).includes(patch.todos_v2_auto_seen)) {
    payload['todos_v2_auto_seen'] = patch.todos_v2_auto_seen;
  }
  if (patch.todos_v2_pending_review_sla_hours !== undefined &&
    TODOS_V2_PENDING_REVIEW_SLA_OPTIONS.includes(patch.todos_v2_pending_review_sla_hours)) {
    payload['todos_v2_pending_review_sla_hours'] = patch.todos_v2_pending_review_sla_hours;
  }
  if (patch.todos_v2_can_wait_sla_hours !== undefined &&
    TODOS_V2_CAN_WAIT_SLA_OPTIONS.includes(patch.todos_v2_can_wait_sla_hours)) {
    payload['todos_v2_can_wait_sla_hours'] = patch.todos_v2_can_wait_sla_hours;
  }
  if (patch.todos_v2_fold_children !== undefined) {
    payload['todos_v2_fold_children'] = patch.todos_v2_fold_children;
  }
  if (patch.todos_v2_quiet_hours !== undefined) {
    const trimmed = patch.todos_v2_quiet_hours.trim();
    if (isValidTodosV2QuietHours(trimmed)) {
      payload['todos_v2_quiet_hours'] = trimmed;
    }
  }
  if (patch.todos_v2_digest_window_minutes !== undefined &&
    TODOS_V2_DIGEST_WINDOW_OPTIONS.includes(patch.todos_v2_digest_window_minutes)) {
    payload['todos_v2_digest_window_minutes'] = patch.todos_v2_digest_window_minutes;
  }
  return payload;
}

export function managerHeader(managerId: string): Record<string, string> {
  const clean = (managerId || '').trim();
  const headers: Record<string, string> = {};
  if (clean) headers[TODOS_V2_MANAGER_HEADER] = clean;
  return headers;
}

export function isConfigurationConflict(status: number, code: string = ''): boolean {
  return status === 409 || code.trim() === 'configuration_conflict';
}

export function parseLabsSeen(raw: Record<string, Object> | undefined): string[] | null {
  if (!raw) return null;
  const list = raw['labs_seen'];
  if (!Array.isArray(list)) return null;
  const out: string[] = [];
  for (const entry of list as Object[]) {
    if (typeof entry === 'string') {
      const id = entry.trim();
      if (id && !out.includes(id)) out.push(id);
    }
  }
  return out;
}

export function mergeLabsSeenIds(existing: readonly string[], additions: readonly string[]): string[] {
  const merged: string[] = [];
  for (const id of existing) {
    const clean = (id || '').trim();
    if (clean && !merged.includes(clean)) merged.push(clean);
  }
  for (const id of additions) {
    const clean = (id || '').trim();
    if (clean && !merged.includes(clean)) merged.push(clean);
  }
  return merged;
}

export function missingLabsSeenIds(seen: readonly string[] | null, visible: readonly string[]): string[] {
  const known = seen || [];
  const missing: string[] = [];
  for (const id of visible) {
    const clean = (id || '').trim();
    if (clean && !known.includes(clean) && !missing.includes(clean)) missing.push(clean);
  }
  return missing;
}

export function buildLabsSeenPayload(ids: readonly string[]): Record<string, Object> {
  const clean: string[] = [];
  for (const id of ids) {
    const trimmed = (id || '').trim();
    if (trimmed && !clean.includes(trimmed)) clean.push(trimmed);
  }
  const payload: Record<string, Object> = {};
  payload['labs_seen'] = clean;
  return payload;
}

export function assistantProfilePathForManager(managerId: string): string {
  const clean = (managerId || '').trim();
  return '/api/v1/assistant' + (clean ? '?manager=' + encodeURIComponent(clean) : '');
}

export function isSettingsV2Supported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['settings_v2'] === 'boolean';
}

/** `settings_v2` is strictly opt-in (`false` by default) on Web/Desktop/Settings Copy admission. */
export function resolveSettingsV2Enabled(raw: Record<string, Object> | undefined, fallback: boolean = false): boolean {
  if (!raw) return fallback;
  const flag = raw['settings_v2'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

export function buildSettingsV2TogglePayload(value: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['settings_v2'] = value;
  return payload;
}

export function isOwnerWordsTriageSupported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['owner_words_triage_enabled'] === 'boolean';
}

/** Module-owned `owner_words_triage_enabled` defaults to `false` when omitted or disabled. */
export function resolveOwnerWordsTriageEnabled(raw: Record<string, Object> | undefined, fallback: boolean = false): boolean {
  if (!raw) return fallback;
  const flag = raw['owner_words_triage_enabled'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

export function buildOwnerWordsTriageTogglePayload(value: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['owner_words_triage_enabled'] = value;
  return payload;
}

const verifyDrawerListeners: Set<(enabled: boolean) => void> = new Set();

export function subscribeVerifyDrawerChange(listener: (enabled: boolean) => void): () => void {
  verifyDrawerListeners.add(listener);
  return (): void => {
    verifyDrawerListeners.delete(listener);
  };
}

export function notifyVerifyDrawerChange(enabled: boolean): void {
  verifyDrawerListeners.forEach((listener: (enabled: boolean) => void) => {
    try {
      listener(enabled);
    } catch (_) {}
  });
}

export function parseVerifyDrawerEnabled(raw: string): boolean {
  const clean = (raw || '').trim().toLowerCase();
  return clean === '1' || clean === 'true';
}

export function serializeVerifyDrawerEnabled(enabled: boolean): string {
  return enabled ? '1' : '0';
}

export function visualAnswersDensityLabelKey(density: VisualAnswersDensity): string {
  return 'labs_visual_answers_density_' + density;
}
