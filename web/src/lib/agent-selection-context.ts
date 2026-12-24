// Minimal context shell for Agent multi-select so first-screen rows pay near-zero bundle cost.
import { createContext, useContext, type KeyboardEvent, type ReactNode } from "react";
import type { Session } from "./types";

export interface AgentSelectionPruneEvent {
  kind: "hidden" | "scope";
  count: number;
  seq: number;
}

export interface AgentSelectionController {
  active: boolean;
  busy: boolean;
  selected: ReadonlyMap<string, Session>;
  count: number;
  isSelected: (s: Pick<Session, "machine_id" | "session_id">) => boolean;
  enter: (s: Session) => void;
  toggle: (s: Session) => void;
  removeKeys: (keys: readonly string[]) => void;
  clear: () => void;
  exit: () => void;
  setBusy: (busy: boolean) => void;
  lookupSession: (mid: string, sid: string) => Session | undefined;
  /** Report the current logically visible sessions from a child list (e.g. HighlightsList / PagedSessionList) when active. */
  setVisibleSessions?: (sessions: readonly Session[] | null) => void;
  /** Synchronously checks whether a session is in the latest known visible set (true when no visible set is scoped). */
  isVisible?: (s: Pick<Session, "machine_id" | "session_id">) => boolean;
  prunedEvent: AgentSelectionPruneEvent | null;
  clearPrunedEvent: () => void;
  /** Increments only on real scope changes (filter, grouping, search, or workspace scope). */
  scopeVersion: number;
  /** Increments only when selected rows are pruned because they became hidden/collapsed within the same scope. */
  hiddenVersion: number;
  /** Optional checkbox indicator and key handler supplied by the lazy runtime to keep first-screen rows tiny. */
  checkBox?: (selected: boolean, topOffset?: boolean) => ReactNode;
  onRowKey?: (e: KeyboardEvent, s: Session) => void;
}

export const AgentSelectionContext = createContext<AgentSelectionController | null>(null);

export function useAgentSelection(): AgentSelectionController | null {
  return useContext(AgentSelectionContext);
}
