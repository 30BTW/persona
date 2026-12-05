// A 常驻 row's disclosure in the sidebar (#4352): each leader row under Persona chats (#4610: its conversation's row with
// "Doing N · Needs you N") gets a chevron that folds open to the tasks the hub's direction tree lists under it (the one
// tree, lib/direction-tree.ts, the counts come from too), each task in its state word and opening its to-do, each task
// folding open to its agents, each agent to its own. Folded (the default, kept per leader on this device) the row is
// #4610's own. A leader the tree does not list (an older hub, a leader made a moment ago) keeps the plain row.
import { lazy, memo, Suspense, useMemo, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { availableConversation } from "../lib/conversation-deleted";
import { isAside } from "../lib/conversation-origins";
import { useDirectionSessionsOn } from "../lib/direction-sessions-gate";
import { useDirectionTree, type Direction, type DirectionTree, type ExternalDirection } from "../lib/direction-tree";
import { directionTaskNode } from "../lib/direction-agent-tree";
import { sidebarMainTasks, subscribeSidebarMainTasks } from "../lib/labs";
import { sameManager } from "../lib/manager-choice";
import { useAgentSessions } from "../lib/sessions";
import type { Session } from "../lib/types";
import { useFolded } from "../lib/use-folded";
import { Collapse, cx, sidebarFoldMotion } from "../ui/atoms";
import { Icon } from "../ui/icons";
import type { GoFn, RegFn } from "./SidebarParts";
import { SubHeading } from "./SidebarRows";
import { TreeTodoRows } from "./SidebarTree";

// Loaded lazily when a direction row expands while `direction_sessions` is active, keeping the cold first screen lean.
const SidebarDirectionFiled = lazy(() => import("./SidebarDirectionFiled").then((m) => ({ default: m.SidebarDirectionFiled })));

export type SidebarDirectionEntry = {
  id: string;
  conversation?: Session;
  external?: ExternalDirection;
};

/**
 * Unarchived Persona conversations visible to the sidebar: combines the assistant snapshot with live
 * assistant rows on the same machine and manager while preserving object references from `listed` so
 * memoized sidebar rows do not re-render on unrelated pushes.
 */
export function sidebarConversations(
  listed: readonly Session[],
  live: readonly Session[],
  manager?: string,
): Session[] {
  const liveById = new Map<string, Session>();
  for (const s of live) {
    if (!s.assistant || s.space || !sameManager(s.manager, manager)) continue;
    liveById.set(s.session_id, s);
  }
  const out: Session[] = [];
  const seen = new Set<string>();
  for (const c of listed) {
    seen.add(c.session_id);
    // a side chat is only in its parent's Side sessions panel (lib/side-chat.ts)
    if (!availableConversation(c) || isAside(c)) continue;
    const pushed = liveById.get(c.session_id);
    if (pushed) {
      if (!availableConversation(pushed) || pushed.archived === true) continue;
      out.push(c.archived ? { ...c, ...pushed, archived: false } : c);
    } else if (!c.archived) {
      out.push(c);
    }
  }
  for (const s of liveById.values()) {
    if (seen.has(s.session_id) || !availableConversation(s) || s.archived === true || isAside(s)) continue;
    out.push(s);
  }
  return out;
}

/**
 * Resolves every unarchived pinned direction in hub leader order without truncation: excludes the main
 * chat and built-in background supervisor, prefers a real unarchived conversation, and falls back only
 * to explicitly external directions (never fabricating rows for archived or removed leaders).
 */
export function resolveSidebarDirections({
  leaders,
  main,
  backgroundSupervisor,
  conversations,
  externalOf,
}: {
  leaders: readonly string[];
  main?: string;
  backgroundSupervisor?: string;
  conversations: readonly Session[];
  externalOf: (id: string) => ExternalDirection | undefined;
}): SidebarDirectionEntry[] {
  const byId = new Map<string, Session>();
  for (const c of conversations) {
    if (!c.archived && availableConversation(c) && !byId.has(c.session_id)) byId.set(c.session_id, c);
  }
  const seen = new Set<string>();
  const out: SidebarDirectionEntry[] = [];
  for (const id of leaders) {
    if (!id || seen.has(id) || id === main || (backgroundSupervisor && id === backgroundSupervisor)) continue;
    seen.add(id);
    const conversation = byId.get(id);
    if (conversation) {
      out.push({ id, conversation });
      continue;
    }
    const external = externalOf(id);
    if (external) out.push({ id, external });
  }
  return out;
}

type Props = {
  /** The direction's opaque id (its leader conversation's when it has one, never the external Agent's session id). */
  id: string;
  /** Its name as the row shows it, for the disclosure's label. */
  name: string;
  /** The row #4610 draws for it, or a render function receiving the disclosure control to embed inside its highlight container. */
  row: React.ReactNode | ((leading: React.ReactNode) => React.ReactNode);
  reg: RegFn;
  hover: (k: string | null) => void;
  go: GoFn;
  onNavigate?: () => void;
  /** Optional controlled direction tree for shell hosts; when omitted, reads the shared tree store. */
  directionTree?: DirectionTree | null;
  /** Optional controlled agent sessions for shell hosts; when omitted, reads the shared sessions store. */
  agentSessions?: readonly Session[];
  /** Optional controlled feature list for shell hosts/tests; when omitted, reads the hub store. */
  features?: readonly string[];
};

/** A 常驻 row and, with the tree, its disclosure and its tasks. */
export function SidebarDirectionRow({ directionTree, ...p }: Props) {
  if (directionTree !== undefined) return <SidebarDirectionRowInner directionTree={directionTree} {...p} />;
  return <StoreSidebarDirectionRow {...p} />;
}

function StoreSidebarDirectionRow(p: Omit<Props, "directionTree">) {
  const directionTree = useDirectionTree();
  return <SidebarDirectionRowInner directionTree={directionTree ?? null} {...p} />;
}

function SidebarDirectionRowInner({ id, row, directionTree, agentSessions, ...p }: Omit<Props, "directionTree"> & { directionTree: DirectionTree | null }) {
  const node = useMemo(() => directionTree?.directions.find((d) => d.id === id && !d.secretary), [directionTree, id]);
  if (!node) return <>{typeof row === "function" ? row(null) : row}</>;
  return <DirectionTasks key={id} id={id} row={row} node={node} agentSessions={agentSessions} {...p} />;
}

type MainChatTasksProps = Pick<Props, "row" | "reg" | "hover" | "go" | "onNavigate">;

/** The wide sidebar's main chat can fold open its secretary tasks in Labs (#22401). */
export function SidebarMainChatTasks({ id, ...p }: MainChatTasksProps & { id?: string }) {
  const enabled = useSyncExternalStore(subscribeSidebarMainTasks, sidebarMainTasks, sidebarMainTasks);
  if (!enabled || !id) return <>{typeof p.row === "function" ? p.row(null) : p.row}</>;
  return <MainChatDirectionTasks id={id} {...p} />;
}

function MainChatDirectionTasks({ id, ...p }: MainChatTasksProps & { id: string }) {
  const tree = useDirectionTree();
  const node = tree?.directions.find((d) => d.secretary && d.id === id);
  if (!node?.tasks?.length) return <>{typeof p.row === "function" ? p.row(null) : p.row}</>;
  return <DirectionTasks key={node.id} id={node.id} name={t("sidebar.main_chat")} node={node} {...p} />;
}

export type SidebarDirectionsSectionProps = {
  directions: readonly SidebarDirectionEntry[];
  label?: string;
  nameOf: (entry: SidebarDirectionEntry) => string;
  renderRow: (entry: SidebarDirectionEntry) => React.ReactNode | ((leading: React.ReactNode) => React.ReactNode);
  reg: RegFn;
  hover: (k: string | null) => void;
  go: GoFn;
  onNavigate?: () => void;
  /** Optional controlled direction tree for reusable shell hosts. */
  directionTree?: DirectionTree | null;
  /** Optional controlled agent sessions for reusable shell hosts. */
  agentSessions?: readonly Session[];
  /** Optional controlled feature list for reusable shell hosts. */
  features?: readonly string[];
};

/** Controlled pinned-directions section reusable across default sidebar and web_shells hosts. */
export function SidebarDirectionsSection({
  directions,
  label = t("sidebar.directions"),
  nameOf,
  renderRow,
  reg,
  hover,
  go,
  onNavigate,
  directionTree,
  agentSessions,
  features,
}: SidebarDirectionsSectionProps) {
  if (directions.length === 0) return null;
  return (
    <>
      <SubHeading label={label} />
      <div className="sidebar-indent">
        {directions.map((d) => (
          <SidebarDirectionRow
            key={d.id}
            id={d.id}
            name={nameOf(d)}
            row={renderRow(d)}
            reg={reg}
            hover={hover}
            go={go}
            onNavigate={onNavigate}
            directionTree={directionTree}
            agentSessions={agentSessions}
            features={features}
          />
        ))}
      </div>
    </>
  );
}

type DirectionTasksProps = Omit<Props, "directionTree" | "agentSessions"> & { node: Direction };

const DirectionTasks = memo(function DirectionTasks({ agentSessions, ...p }: DirectionTasksProps & { agentSessions?: readonly Session[] }) {
  if (agentSessions !== undefined) return <DirectionTasksView agentSessions={agentSessions} {...p} />;
  return <StoreDirectionTasks {...p} />;
});

function StoreDirectionTasks(p: DirectionTasksProps) {
  const agentSessions = useAgentSessions();
  return <DirectionTasksView agentSessions={agentSessions} {...p} />;
}

const DirectionTasksView = memo(function DirectionTasksView({ id, name, row, node, reg, hover, go, onNavigate, agentSessions, features }: DirectionTasksProps & { agentSessions: readonly Session[] }) {
  // only the saved fold (or folded): an open agent under it does not unfold it. Its rows are copies of the Agents list's,
  // which owns the open row (highlight, scroll to it): these register under their own keys and are never the open one
  const [folded, toggle] = useFolded(`direction:${id}`, true);
  const sessionsEnabled = useDirectionSessionsOn(features);
  const canFile = !node.secretary && sessionsEnabled;
  const todos = useMemo(() => {
    const sessions = new Map(agentSessions.map((s) => [`${s.machine_id}/${s.session_id}`, s]));
    const placed = new Set<string>();
    return (node.tasks ?? []).map((td) => directionTaskNode(td, sessions, placed, { keyPrefix: "direction:task:", folded: true, standIns: true }));
  }, [agentSessions, node]);
  const tasks = todos.length;
  const hasDisclosure = tasks > 0 || canFile;
  // leading inside the row's highlight container, matching TreeBranch's chevron grammar (size 9, stroke 2.4) with a
  // 20×20 rounded-chip inner hit target and a 44px touch-hit box on coarse pointers. The label says the
  // action in words (#6214): a bare glyph alone read as a dead "fork" icon.
  const chevron = "group/chevron touch-hit relative z-20 flex size-5 shrink-0 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink group-has-[[aria-current=page]]/row:hover:bg-hover [@media(pointer:coarse)]:w-7";
  const foldLabel = folded ? t("sidebar.direction_tasks_expand", { name }) : t("sidebar.direction_tasks_collapse", { name });
  const disclosure = hasDisclosure ? (
    <button type="button" aria-expanded={!folded} aria-label={foldLabel} title={foldLabel} onClick={toggle} className={chevron}>
      <Icon name="chevron" size={9} stroke={2.4} className="opacity-60 transition-transform group-hover/chevron:opacity-100" style={{ ...sidebarFoldMotion(!folded), transform: folded ? "rotate(-90deg)" : "none" }} />
    </button>
  ) : (
    // nothing to open: the name stays in the column of the others
    <span aria-hidden className={cx(chevron, "invisible")} />
  );
  return (
    <div data-direction={id}>
      {typeof row === "function" ? row(disclosure) : (
        <div className="flex items-center">
          {disclosure}
          <div className="min-w-0 flex-1">{row}</div>
        </div>
      )}
      {hasDisclosure && (
        <Collapse open={!folded} sidebarFold>
          <div className="flex flex-col gap-px sidebar-indent" inert={folded || undefined}>
            {todos.map((td) => (
              <TreeTodoRows key={td.key} td={td} keyPrefix={`d:${id}:`} reg={reg} hover={hover} activeKey="" go={go} onNavigate={onNavigate} />
            ))}
            {canFile && !folded && (
              <Suspense fallback={null}>
                <SidebarDirectionFiled
                  directionId={id}
                  directionName={name}
                  hasTasks={tasks > 0}
                  sessions={node.sessions ?? []}
                  agentSessions={agentSessions}
                  reg={reg}
                  hover={hover}
                  go={go}
                />
              </Suspense>
            )}
          </div>
        </Collapse>
      )}
    </div>
  );
});
