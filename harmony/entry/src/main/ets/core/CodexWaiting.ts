type SessionRecord = Record<string, Object>;

const CODEX_ENGINES: readonly string[] = ['codex', 'codex-app', 'codex_app_server', 'codex_history', 'openai-codex'];
const PRIMARY_ENGINE_KEYS: readonly string[] = ['agent', 'launcher', 'agent_type', 'engine', 'runtime'];
const WAITING_STATUSES: readonly string[] = ['', 'idle', 'waiting', 'awaiting'];

function readText(source: SessionRecord, key: string): string {
  const value = source[key];
  return typeof value === 'string' ? value.trim() : '';
}

function readEngineIdentifier(session: SessionRecord): string {
  for (let i = 0; i < PRIMARY_ENGINE_KEYS.length; i++) {
    const candidate = readText(session, PRIMARY_ENGINE_KEYS[i]);
    if (candidate) return candidate;
  }
  return readText(session, 'source_kind');
}

/** True when a runtime/launcher/source identifier explicitly denotes Codex (not Claude or assistant). */
export function isCodexEngineName(raw: string): boolean {
  const normalized = raw.trim().toLowerCase();
  return normalized !== '' && CODEX_ENGINES.includes(normalized);
}

/**
 * True only when the row/session is genuinely a Codex session waiting for its first message:
 * - non-assistant (`assistant !== true`, so prepared assistant threads keep assistant wording),
 * - engine/launcher/source resolves to Codex (`isCodexEngineName`),
 * - `awaiting_first_message === true`,
 * - not archived and status/state is a calm waiting/idle state (never working, offline, or needs_you/blocked).
 */
export function isCodexWaitingSession(session: SessionRecord | undefined | null, rowState?: string): boolean {
  if (!session || typeof session !== 'object' || Array.isArray(session)) return false;
  if (session['assistant'] === true || session['archived'] === true) return false;
  if (session['awaiting_first_message'] !== true) return false;
  if (!isCodexEngineName(readEngineIdentifier(session))) return false;
  const effectiveState = (typeof rowState === 'string' && rowState.trim()
    ? rowState
    : readText(session, 'status') || readText(session, 'state')).trim().toLowerCase();
  return WAITING_STATUSES.includes(effectiveState);
}

/** Resolves the computer display name shown in Codex waiting copy, with a localized fallback when missing. */
export function codexWaitingComputerName(computerName: string | undefined | null, fallback: string): string {
  const trimmed = typeof computerName === 'string' ? computerName.trim() : '';
  return trimmed || fallback;
}
