// API helpers, predicates, and in-memory sidebar toggle for per-session coding-agent visibility (hiding without archiving).
import { useSyncExternalStore } from "react";
import { api, onCredentialChange } from "./api";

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

// Device-local, in-memory-only toggle for revealing hidden coding-agent sessions inline in the Agents sidebar.
// Never persisted to localStorage/sessionStorage; always starts false on page load and resets on sign-out / account switch.
let showHiddenAgents = false;
const showHiddenListeners = new Set<() => void>();
const emitShowHidden = () => { showHiddenListeners.forEach((fn) => fn()); };

/** Whether the Agents sidebar temporarily includes hidden sessions in this tab (in-memory only; defaults to false). */
export function getShowHiddenAgents(): boolean {
  return showHiddenAgents;
}

/** Turns inline display of hidden coding-agent sessions on or off in memory for this tab. */
export function setShowHiddenAgents(next: boolean): void {
  const value = Boolean(next);
  if (showHiddenAgents === value) return;
  showHiddenAgents = value;
  emitShowHidden();
}

/** Toggles inline display of hidden coding-agent sessions in memory for this tab. */
export function toggleShowHiddenAgents(): void {
  setShowHiddenAgents(!showHiddenAgents);
}

/** Subscribes to the in-memory show-hidden toggle for the Agents sidebar. */
export function subscribeShowHiddenAgents(listener: () => void): () => void {
  showHiddenListeners.add(listener);
  return () => { showHiddenListeners.delete(listener); };
}

/** Reactive reader for the in-memory show-hidden toggle (always false during SSR and on a fresh load). */
export function useShowHiddenAgents(): boolean {
  return useSyncExternalStore(subscribeShowHiddenAgents, getShowHiddenAgents, () => false);
}

/** Test seam: resets the in-memory show-hidden toggle to false. */
export function resetShowHiddenAgents(): void {
  setShowHiddenAgents(false);
}

if (typeof onCredentialChange === "function") {
  onCredentialChange(() => {
    setShowHiddenAgents(false);
  });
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
