// Opt-in to-do tree body under an expanded sidebar direction (#45815).
// Lazy-loaded from SidebarDirectionContents only when core/navigation.conversation-direction-todo-tree is enabled.
import { useMemo } from "react";
import { useArchivedRev } from "../lib/agent-archive-state";
import { sessionRowKey } from "../lib/child-sessions";
import { directionTaskNode } from "../lib/direction-agent-tree";
import type { Direction } from "../lib/direction-tree";
import type { Session } from "../lib/types";
import { usePublicUIPlacements, type PublicPlacements } from "../lib/ui-placements-client";
import { NARROW, useMedia } from "../lib/viewport";
import type { GoFn, RegFn } from "./SidebarParts";
import { NAV_CONVERSATION_DIRECTION_TODO_TREE, projectSidebarConversations } from "./sidebar-placements";
import { TreeTodoRows } from "./SidebarTree";

export default function SidebarDirectionTodoTree({
  node,
  mode,
  agentSessions,
  placements,
  reg,
  hover,
  go,
  onNavigate,
}: {
  node: Direction;
  mode: "pinned" | "main" | "conversation";
  agentSessions: readonly Session[];
  placements?: PublicPlacements;
  reg: RegFn;
  hover: (k: string | null) => void;
  go: GoFn;
  onNavigate?: () => void;
}) {
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const convPlacement = useMemo(
    () => projectSidebarConversations(placements ?? publicPlacements, narrow ? "compact" : "regular"),
    [placements, publicPlacements, narrow],
  );
  const archivedRev = useArchivedRev();
  const todos = useMemo(() => {
    void archivedRev;
    const sessions = new Map(agentSessions.map((s) => [sessionRowKey(s.machine_id, s.session_id, ""), s]));
    const placed = new Set<string>();
    return (node.tasks ?? []).map((td) =>
      directionTaskNode(td, sessions, placed, { keyPrefix: "direction:task:", folded: true, standIns: true }),
    );
  }, [agentSessions, archivedRev, node.tasks]);

  const row = { keyPrefix: `d:${node.id}:`, reg, hover, go };
  return (
    <>
      {todos.map((td) => (
        convPlacement.showDirectionTodoTree ? (
          <TreeTodoRows
            key={td.key}
            data-ui-placement={NAV_CONVERSATION_DIRECTION_TODO_TREE}
            td={td}
            alignDirectionEnd={mode === "pinned"}
            standaloneTodo
            activeKey=""
            onNavigate={onNavigate}
            {...row}
          />
        ) : null
      ))}
    </>
  );
}
