// Content below a direction’s disclosure, loaded only when opened.
import { memo, useMemo } from "react";
import { t } from "../i18n";
import {
  filedSessionRoute,
  filedSessionStanding,
  filedSessionTitle,
  orderFiledSessions,
} from "../lib/direction-sessions";
import { directionTaskNode } from "../lib/direction-agent-tree";
import type { Direction, DirectionFiledSession } from "../lib/direction-tree";
import { href, type Route } from "../lib/router";
import { stateName } from "../lib/state-labels";
import { useStore } from "../lib/store";
import type { Session } from "../lib/types";
import { cx } from "../ui/atoms";
import { StatusMark } from "../ui/StatusMark";
import type { GoFn, RegFn } from "./SidebarParts";
import { SidebarFooterLink } from "./SidebarRows";
import { TreeTodoRows } from "./SidebarTree";

interface SidebarDirectionFiledProps {
  directionId: string;
  directionName: string;
  hasTasks: boolean;
  sessions: readonly DirectionFiledSession[];
  agentSessions: readonly Session[];
  reg: RegFn;
  hover: (k: string | null) => void;
  go: GoFn;
}

const NO_CONVERSATIONS: readonly Session[] = [];

const SidebarDirectionFiled = memo(function SidebarDirectionFiled({
  directionId,
  directionName,
  hasTasks,
  sessions,
  agentSessions,
  reg,
  hover,
  go,
}: SidebarDirectionFiledProps) {
  const conversations = useStore((s) => s.assistant?.conversations ?? NO_CONVERSATIONS);
  const liveByKey = useMemo(
    () => new Map(agentSessions.map((s) => [`${s.machine_id}/${s.session_id}`, s])),
    [agentSessions],
  );
  const ordered = useMemo(() => orderFiledSessions(sessions), [sessions]);
  const detailRoute: Route = { name: "todos", direction: directionId };
  const viewAllKey = `d:${directionId}:all`;

  return (
    <>
      {ordered.length > 0 && (
        <div data-direction-filed-list={directionId} className={cx("flex flex-col gap-px", hasTasks && "mt-1 border-t border-line/70 pt-1")}>
          {ordered.map((s) => {
            const key = `${s.machine_id}/${s.session_id}`;
            const rowK = `d:${directionId}:f:${key}`;
            const live = liveByKey.get(key) ?? conversations.find((c) => c.session_id === s.session_id);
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
                className="relative z-10 flex min-h-[var(--sidebar-row)] items-center gap-2 rounded-control px-2 py-1 text-tree-row text-ink transition-colors focus-visible:outline-2 focus-visible:outline-accent"
              >
                <StatusMark state={standing.dot} size="sm" label={false} />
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
      )}
      <SidebarFooterLink
        ref={reg(viewAllKey)}
        href={href(detailRoute)}
        onClick={go(detailRoute)}
        onMouseEnter={() => hover(viewAllKey)}
        data-direction-view-all={directionId}
        aria-label={t("direction-sessions.view_all_named", { name: directionName })}
        label={t("direction-sessions.view_all")}
      />
    </>
  );
});

export default function SidebarDirectionContents({ node, name, agentSessions, showFiled, reg, hover, go, onNavigate }: Pick<SidebarDirectionFiledProps, "agentSessions" | "reg" | "hover" | "go"> & { node: Direction; name: string; showFiled: boolean; onNavigate?: () => void }) {
  const todos = useMemo(() => {
    const sessions = new Map(agentSessions.map((s) => [`${s.machine_id}/${s.session_id}`, s]));
    const placed = new Set<string>();
    return (node.tasks ?? []).map((td) => directionTaskNode(td, sessions, placed, { keyPrefix: "direction:task:", folded: true, standIns: true }));
  }, [agentSessions, node.tasks]);
  return <>
    {todos.map((td) => (
      <TreeTodoRows key={td.key} td={td} keyPrefix={`d:${node.id}:`} reg={reg} hover={hover} activeKey="" go={go} onNavigate={onNavigate} />
    ))}
    {showFiled && <SidebarDirectionFiled directionId={node.id} directionName={name} hasTasks={todos.length > 0} sessions={node.sessions ?? []} agentSessions={agentSessions} reg={reg} hover={hover} go={go} />}
  </>;
}
