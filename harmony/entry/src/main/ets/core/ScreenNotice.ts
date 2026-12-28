/**
 * Pure TypeScript parser and countdown formatter for generic screen permission card notices (#44307).
 * Shared by `InteractionDecision.ets`, `ScreenNoticeBody.ets`, `InteractionDecisionForm.ets`, and `CardDetailsSheet.ets`.
 * Zero ArkUI or platform imports.
 */

export const MIN_MEANINGFUL_DEADLINE_MS: number = Date.UTC(2000, 0, 1);

const ISO_DEADLINE_RE: RegExp =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(Z|[+-](\d{2}):(\d{2}))$/i;

export interface ScreenNotice {
  warning?: string;
  risk?: string;
  deadline?: string;
  deadlineAllows: boolean;
  deadlineAtMs?: number;
}

export interface ScreenCountdownState {
  expired: boolean;
  remainingSeconds: number;
  formattedTime: string;
  key: string;
}

function trimmedString(raw: Object | null | undefined): string {
  if (typeof raw !== 'string') return '';
  return (raw as string).trim();
}

function isValidCalendarDate(year: number, month: number, day: number): boolean {
  if (month < 1 || month > 12) return false;
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const daysInMonth: number[] = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  return day >= 1 && day <= daysInMonth[month - 1];
}

/**
 * Parse a `deadline_at` RFC3339/ISO-8601 timestamp strictly.
 * Rejects empty, whitespace, non-string, unparseable, invalid calendar rollover, NaN,
 * and epoch/placeholder timestamps earlier than 2000-01-01T00:00:00Z so bad timestamps
 * never render an expired countdown clock.
 */
export function parseMeaningfulDeadlineMs(raw: Object | null | undefined): number | undefined {
  const clean = trimmedString(raw);
  if (!clean) return undefined;
  const match = ISO_DEADLINE_RE.exec(clean);
  if (!match) return undefined;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = Number(match[6]);
  if (!isValidCalendarDate(year, month, day)) return undefined;
  if (hour >= 24 || minute >= 60 || second >= 60) return undefined;
  if (match[7].toUpperCase() !== 'Z') {
    const tzHour = Number(match[8]);
    const tzMinute = Number(match[9]);
    if (tzHour >= 24 || tzMinute >= 60) return undefined;
  }
  const parsed = Date.parse(clean);
  if (!Number.isFinite(parsed) || parsed < MIN_MEANINGFUL_DEADLINE_MS) return undefined;
  return parsed;
}

/**
 * Parse a screen dialog's warning/risk/deadline metadata.
 * Returns `null` when neither a non-empty `warning` nor a valid `deadline_at` (>= 2000-01-01) is present,
 * guaranteeing zero extra layout spacing on plain screen cards.
 */
export function parseScreenNotice(dialog: Record<string, Object> | null | undefined): ScreenNotice | null {
  if (!dialog || typeof dialog !== 'object' || Array.isArray(dialog)) return null;
  const warning = trimmedString(dialog['warning']);
  const deadlineAtMs = parseMeaningfulDeadlineMs(dialog['deadline_at']);
  if (!warning && deadlineAtMs === undefined) return null;
  const risk = trimmedString(dialog['risk']);
  const deadline = trimmedString(dialog['deadline']);
  const deadlineAction = trimmedString(dialog['deadline_action']);
  const notice: ScreenNotice = {
    deadlineAllows: deadlineAction === 'allow'
  };
  if (warning) notice.warning = warning;
  if (risk) notice.risk = risk;
  if (deadline) notice.deadline = deadline;
  if (deadlineAtMs !== undefined) notice.deadlineAtMs = deadlineAtMs;
  return notice;
}

/** Resolve the localized plain-language warning string key, or `''` when no warning is present. */
export function screenNoticeRiskLineKey(notice: ScreenNotice | null | undefined): string {
  if (!notice || !notice.warning) return '';
  return notice.risk === 'delete' ? 'screen_warning_delete_files' : 'screen_warning_generic';
}

/** Join original terminal `[warning, deadline]` lines shown under "Show original". */
export function screenNoticeOriginalText(notice: ScreenNotice | null | undefined): string {
  if (!notice) return '';
  const parts: string[] = [];
  if (notice.warning && notice.warning.trim()) parts.push(notice.warning.trim());
  if (notice.deadline && notice.deadline.trim()) parts.push(notice.deadline.trim());
  return parts.join('\n');
}

/** Whether a 1-second live countdown interval should be active at `nowMs`. */
export function shouldTickScreenCountdown(notice: ScreenNotice | null | undefined, nowMs: number): boolean {
  return Boolean(notice && notice.deadlineAtMs !== undefined && Number.isFinite(nowMs) && nowMs < notice.deadlineAtMs);
}

/** Format live countdown (`M:SS`) or expired outcome string key at `nowMs`. */
export function formatScreenCountdown(notice: ScreenNotice | null | undefined, nowMs: number): ScreenCountdownState | null {
  if (!notice || notice.deadlineAtMs === undefined) return null;
  const effectiveNow = Number.isFinite(nowMs) ? nowMs : Date.now();
  const leftSec = Math.ceil((notice.deadlineAtMs - effectiveNow) / 1000);
  if (leftSec <= 0) {
    return {
      expired: true,
      remainingSeconds: 0,
      formattedTime: '0:00',
      key: notice.deadlineAllows ? 'screen_countdown_expired_allow' : 'screen_countdown_expired_deny'
    };
  }
  const minutes = Math.floor(leftSec / 60);
  const seconds = leftSec % 60;
  const formattedTime = String(minutes) + ':' + String(seconds).padStart(2, '0');
  return {
    expired: false,
    remainingSeconds: leftSec,
    formattedTime: formattedTime,
    key: notice.deadlineAllows ? 'screen_countdown_allow' : 'screen_countdown_deny'
  };
}
