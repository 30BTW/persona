// Content below a direction/conversation disclosure, loaded only when opened.
// Default (#45605 + #45707): flattened sub-Agent rows plus clickable queued task rows (reusing ConversationAgentRow).
// Opt-in (`core/navigation.conversation-direction-todo-tree`, hidden by default): lazy-loads SidebarDirectionTodoTree
// for the pre-#45605 to-do tree with filed sessions and the bottom "Direction details" footer link (#45815).
import { lazy, memo, Suspense, useMemo } from "react";
import { archivedNow, useArchivedRev } from "../lib/agent-archive-state";
import { sessionKey, sessionRowKey } from "../lib/child-sessions";
import { t } from "../i18n";
import {
  filedSessionRoute,
  filedSessionStanding,
  filedSessionTitle,
  orderFiledSessions,
} from "../lib/direction-sessions";
import { directionAgentNodes } from "../lib/direction-agent-tree";
import type { Direction, DirectionFiledSession, DirectionTask } from "../lib/direction-tree";
import { href, type Route } from "../lib/router";
import { stateName } from "../lib/state-labels";
import { useStore } from "../lib/store";
import type { TreeAgent } from "../lib/todo-tree";
import type { Session } from "../lib/types";
import { usePublicUIPlacements, type PublicPlacements } from "../lib/ui-placements-client";
import { NARROW, useMedia } from "../lib/viewport";
import { cx } from "../ui/atoms";
import { useRpgRoleIcons } from "../ui/RpgRoleIcon";
import { StatusMark } from "../ui/StatusMark";
import type { GoFn, RegFn } from "./SidebarParts";
import { SidebarFooterLink } from "./shell/navigation/SidebarRows";
import { NAV_CONVERSATION_DIRECTION_TODO_TREE, projectSidebarConversations } from "./sidebar-placements";
import { ConversationAgentRow } from "./SidebarTree";

const SidebarDirectionTodoTree = lazy(() => import("./SidebarDirectionTodoTree"));

const NO_CONVERSATIONS: readonly Session[] = [];

type FlatTaskRow =
  | {
    key: string;
    session: Session;
    needsYou: boolean;
  }
  | {
    key: string;
    session: null;
    task: DirectionTask;
  };

function flattenTreeAgents(nodes: readonly TreeAgent[], needsYou: boolean): { key: string; session: Session; needsYou: boolean }[] {
  const out: { key: string; session: Session; needsYou: boolean }[] = [];
  const walk = (list: readonly TreeAgent[]) => {
    for (const item of list) {
      out.push({ key: item.key, session: item.session, needsYou });
      if (item.children.length > 0) walk(item.children);
    }
  };
  walk(nodes);
  return out;
}

const SidebarDirectionFiled = memo(function SidebarDirectionFiled({
  directionId,
  hasAbove,
  todoTree = false,
  sessions,
  agentSessions,
  reg,
  hover,
  go,
}: {
  directionId: string;
  hasAbove: boolean;
  todoTree?: boolean;
  sessions: readonly DirectionFiledSession[];
  agentSessions: readonly Session[];
  reg: RegFn;
  hover: (k: string | null) => void;
  go: GoFn;
}) {
  const conversations = useStore((s) => s.assistant?.conversations ?? NO_CONVERSATIONS);
  const rpgIcons = useRpgRoleIcons();
  const liveByKey = useMemo(
    () => new Map(agentSessions.map((s) => [sessionRowKey(s.machine_id, s.session_id, ""), s])),
    [agentSessions],
  );
  const ordered = useMemo(() => orderFiledSessions(sessions), [sessions]);
  if (ordered.length === 0) return null;

  return (
    <div data-direction-filed-list={directionId} className={cx("flex flex-col gap-px", hasAbove && "mt-1 border-t border-line/70 pt-1")}>
      {ordered.map((s) => {
        const key = `${s.machine_id}/${s.session_id}`;
        const rowK = `d:${directionId}:f:${key}`;
        const live = liveByKey.get(sessionRowKey(s.machine_id, s.session_id, "")) ?? conversations.find((c) => c.session_id === s.session_id);
        const route = filedSessionRoute(s, live, conversations);
        const title = filedSessionTitle(s, live, t("direction-sessions.agent_fallback"));
        const standing = filedSessionStanding(s, live?.state);
        const word = standing.kind === "state" ? stateName(standing.state) : "";
        const tone = standing.kind === "state"
          ? standing.state === "needs_you"
            ? "text-status-needs-ink"
            : standing.state === "working"
              ? "text-orange"
              : "text-ink-3"
          : "text-ink-3";
        return (
          <a
            key={key}
            ref={reg(rowK)}
            href={href(route)}
            onClick={go(route)}
            onMouseEnter={() => hover(rowK)}
            data-direction-filed={key}
            aria-label={word ? `${title}, ${word}` : title}
            className={cx(
              "relative z-10 flex items-center rounded-control sidebar-direction-end transition-colors hover:bg-hover focus-visible:text-ink focus-visible:outline-2 focus-visible:outline-accent [@media(pointer:coarse)]:min-h-11",
              todoTree
                ? "min-h-[var(--sidebar-row)] gap-2 py-1 pl-6 text-tree-row text-ink"
                : "sidebar-row gap-1.5 pl-2 text-label text-ink-2 hover:text-ink",
            )}
          >
            <span className={cx("relative inline-flex shrink-0 items-center justify-center", todoTree ? "size-5" : "size-4.5")}>
              {rpgIcons ? (
                <>
                  <rpgIcons.RpgRoleIcon role={rpgIcons.sessionRpgRole(live)} size={todoTree ? 20 : 16} />
                  {standing.dot !== "idle" && (
                    <span data-conversation-agent-status={standing.dot} className="absolute -bottom-0.5 -right-0.5 flex rounded-full bg-canvas p-px">
                      <StatusMark state={standing.dot} size="sm" label={false} />
                    </span>
                  )}
                </>
              ) : (
                <StatusMark state={standing.dot} size="sm" label={false} />
              )}
            </span>
            <span className="min-w-0 flex-1 truncate">{title}</span>
            {word && (
              <span className={cx("shrink-0 text-submeta font-medium whitespace-nowrap", tone)}>
                {word}
              </span>
            )}
          </a>
        );
      })}
    </div>
  );
});

export default function SidebarDirectionContents({
  node,
  mode,
  agentSessions,
  showDetailLink,
  showDirectionDetails,
  placements,
  isHiddenFiledSession,
  reg,
  hover,
  go,
  onNavigate,
}: {
  node: Direction;
  mode: "pinned" | "main" | "conversation";
  agentSessions: readonly Session[];
  showDetailLink: boolean;
  showDirectionDetails?: boolean;
  placements?: PublicPlacements;
  isHiddenFiledSession?: (filed: Pick<DirectionFiledSession, "machine_id" | "session_id" | "assistant">) => boolean;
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
  const showTodoTree = convPlacement.showDirectionTodoTree;
  const detailsEnabled = showDirectionDetails ?? convPlacement.showDirectionDetails;
  const archivedRev = useArchivedRev();
  const visibleSessions = useMemo(() => {
    void archivedRev;
    const list = (node.sessions ?? []).filter((s) => !archivedNow(s.machine_id, s.session_id));
    return isHiddenFiledSession ? list.filter((s) => !isHiddenFiledSession(s)) : list;
  }, [archivedRev, node.sessions, isHiddenFiledSession]);

  const { todos, direct, unplacedFiled } = useMemo(() => {
    void archivedRev;
    const sessions = new Map(agentSessions.map((s) => [sessionRowKey(s.machine_id, s.session_id, ""), s]));
    const placed = new Set<string>();
    const rows: FlatTaskRow[] = [];
    for (const td of node.tasks ?? []) {
      const agents = flattenTreeAgents(directionAgentNodes(td.agents, sessions, placed, true), td.state === "needs_you");
      if (agents.length > 0) {
        rows.push(...agents);
      } else {
        // Tasks that have not created a sub-Agent yet (e.g. queued/planned/starting) remain visible as clickable
        // task rows so the disclosure arrow never expands to an empty container and waiting tasks can be inspected.
        rows.push({ key: `pending:${td.id}`, session: null, task: td });
      }
    }
    const orderedFiled = orderFiledSessions(visibleSessions);
    const directNodes = mode === "pinned" ? [] : flattenTreeAgents(directionAgentNodes(orderedFiled, sessions, placed, true), false);
    const filedRemaining = mode === "pinned" && showDetailLink
      ? orderedFiled.filter((s) => !placed.has(sessionKey(s.machine_id, s.session_id)))
      : [];
    return { todos: rows, direct: directNodes, unplacedFiled: filedRemaining };
  }, [agentSessions, archivedRev, mode, node.tasks, showDetailLink, visibleSessions]);

  const alignDirectionEnd = mode === "pinned";
  const row = { keyPrefix: `d:${node.id}:`, reg, hover, go };
  const rows = useMemo<readonly FlatTaskRow[]>(
    () => (showTodoTree
      ? direct
      : [
          ...todos.filter((td): td is Extract<FlatTaskRow, { session: Session }> => td.session !== null),
          ...direct,
          ...todos.filter((td): td is Extract<FlatTaskRow, { session: null }> => td.session === null),
        ]),
    [direct, showTodoTree, todos],
  );
  const filedSessions = showTodoTree ? visibleSessions : unplacedFiled;
  const detailRoute: Route = { name: "todos", direction: node.id };
  const viewAllKey = `d:${node.id}:all`;

  const body = (
    <>
      {convPlacement.showDirectionTodoTree && (
        <Suspense fallback={null}>
          <SidebarDirectionTodoTree
            node={node}
            mode={mode}
            agentSessions={agentSessions}
            placements={placements}
            reg={reg}
            hover={hover}
            go={go}
            onNavigate={onNavigate}
          />
        </Suspense>
      )}
      {rows.map((entry) => (
        <ConversationAgentRow
          key={entry.key}
          session={entry.session}
          needsYou={entry.session ? entry.needsYou : undefined}
          queuedTask={entry.session ? undefined : entry.task}
          alignDirectionEnd={alignDirectionEnd}
          {...row}
        />
      ))}
      {showDetailLink && (
        <SidebarDirectionFiled
          directionId={node.id}
          hasAbove={(node.tasks?.length ?? 0) > 0}
          todoTree={showTodoTree}
          sessions={filedSessions}
          agentSessions={agentSessions}
          reg={reg}
          hover={hover}
          go={go}
        />
      )}
      {convPlacement.showDirectionTodoTree && showDetailLink && detailsEnabled && (
        <SidebarFooterLink
          ref={reg(viewAllKey)}
          href={href(detailRoute)}
          onClick={go(detailRoute)}
          onMouseEnter={() => hover(viewAllKey)}
          data-direction-view-all={node.id}
          data-ui-placement={NAV_CONVERSATION_DIRECTION_TODO_TREE}
          align="branch"
          label={t("external-sources.direction_details")}
        />
      )}
    </>
  );

  return showTodoTree
    ? <div data-direction-todo-tree className="flex flex-col gap-px">{body}</div>
    : body;
}
