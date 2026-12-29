// API helpers and predicates for per-session coding-agent visibility (hiding without archiving).
import { api } from "./api";

/** Hub feature name advertised when per-session hiding without archiving is available. */
export const AGENT_SESSION_VISIBILITY_FEATURE = "agent_session_visibility";

/** True when a session is excluded from default lists either by directory policy or per-session hiding. */
export function isSessionHidden(s: { hidden_by_directory?: boolean; session_hidden?: boolean } | undefined | null): boolean {
  return Boolean(s?.hidden_by_directory || s?.session_hidden);
}

/** True when the connected hub advertises per-session visibility controls. */
export function supportsAgentSessionVisibility(features: readonly string[]): boolean {
  return features.includes(AGENT_SESSION_VISIBILITY_FEATURE);
}

export interface SessionVisibilityResult {
  ok: boolean;
  machine_id: string;
  session_id: string;
  hidden: boolean;
  hidden_at?: string;
  reason?: string;
  source?: string;
}

export interface HiddenSessionEntry {
  machine_id: string;
  session_id: string;
  hidden_at: string;
  reason?: string;
  source?: string;
}

/** Lists individually hidden coding-agent sessions recorded by the manager. */
export async function listHiddenAgentSessions(): Promise<HiddenSessionEntry[]> {
  const res = await api<{ sessions?: HiddenSessionEntry[] }>("/sessions/hidden");
  return Array.isArray(res.sessions) ? res.sessions : [];
}

/** Hides a coding-agent session from default lists without archiving or closing it. */
export async function hideAgentSession(machineId: string, sessionId: string, reason?: string): Promise<SessionVisibilityResult> {
  const path = `/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/hide`;
  return api<SessionVisibilityResult>(path, {
    method: "POST",
    body: JSON.stringify(reason ? { reason } : {}),
  });
}

/** Restores an individually hidden coding-agent session to default lists. */
export async function unhideAgentSession(machineId: string, sessionId: string): Promise<SessionVisibilityResult> {
  const path = `/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/unhide`;
  return api<SessionVisibilityResult>(path, {
    method: "POST",
    body: "{}",
  });
}
