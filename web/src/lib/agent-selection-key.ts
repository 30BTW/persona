// Shared lightweight identity and selectability helpers for Agent multi-select.
// Kept dependency-free so first-screen row components can import it at near-zero cost.
import type { Session } from "./types";

/** Stable composite identity combining machine_id and session_id for deduplication across groups/pages. */
export function agentSelectionKey(s: Pick<Session, "machine_id" | "session_id">): string {
  return `${s.machine_id}\u0000${s.session_id}`;
}

/** DOM-safe composite identifier for data attributes and folded-group lookup. */
export function agentSelectionDomKey(s: Pick<Session, "machine_id" | "session_id">): string {
  return `${s.machine_id}/${s.session_id}`;
}

/** Whether a session row is an eligible Agent row for multi-select (excludes assistant chats, archived, deleted). */
export function isSelectableAgentSession(s: Session | undefined | null): s is Session {
  if (!s || !s.machine_id || !s.session_id) return false;
  if (s.assistant || s.archived || s.deleted) return false;
  return true;
}
