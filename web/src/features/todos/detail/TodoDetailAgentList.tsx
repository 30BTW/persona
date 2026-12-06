import { useId, useState, type ReactElement } from "react";
import { t } from "../../../i18n";
import { backgroundWaiting, shortDuration } from "../../../lib/format";
import { openFromPage } from "../../../lib/handoff";
import { plainMarkdown } from "../../../lib/plain-markdown";
import { stateName } from "../../../lib/state-labels";
import { timeMs } from "../../../lib/times";
import { taskNow, todoAgentState, type SessionLookup, type TodoAgent } from "../../../lib/todos";
import type { AgentState, Interaction, Session } from "../../../lib/types";
import { Button, IconButton } from "../../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../../ui/DisclosureSection";
import { Icon } from "../../../ui/icons";
import { StatusMark } from "../../../ui/StatusMark";
import { useWhenNow, When } from "../../../ui/When";
import { askText, ownerCard } from "../ask-text";

function Elapsed({ since }: { since: string }) {
  const now = useWhenNow();
  const start = timeMs(since);
  if (start <= 0) return null;
  return <span className="tabular-nums" data-testid="todo-agent-elapsed">{shortDuration(now - start)}</span>;
}

function TodoDetailAgentRow({ agent, session, state, title, progress, onOpen, onRemove }: {
  agent: TodoAgent;
  session?: Session;
  state: AgentState;
  title: string;
  progress?: string | null;
  onOpen: () => void;
  onRemove: () => void;
}) {
  const waiting = session && backgroundWaiting(session);
  const mark = agent.start_error || !session ? "offline" : state;
  const label = agent.start_error ? stateName("failed") : waiting ? stateName("bg_waiting") : stateName(mark);
  const canOpen = !agent.start_error && Boolean(agent.machine_id && agent.session_id);
  const body = (
    <>
      <StatusMark state={mark} label={false} waiting={waiting} />
      <span className="min-w-0 flex-1">
        <span data-testid="todo-agent-title" className="block truncate font-semibold text-ink" title={title}>{title}</span>
        <span className="line-clamp-2 text-label text-ink-2" title={progress || undefined}>
          {label}{progress && <> · {progress}</>}
        </span>
      </span>
      <span className="shrink-0 whitespace-nowrap text-label text-ink-3">
        {state === "working" && session
          ? <Elapsed since={session.state_since || agent.linked_at} />
          : <When at={session?.updated_at || agent.linked_at} />}
      </span>
      {canOpen && <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />}
    </>
  );
  const rowClass = "flex min-h-11 min-w-0 flex-1 items-center gap-2 rounded-control px-2 py-1.5 text-left text-meta";
  return (
    <div data-testid="todo-agent-card" className="flex min-w-0 items-center gap-1">
      {canOpen ? (
        <button type="button" data-testid="todo-agent-open" onClick={onOpen} className={`${rowClass} hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent`}>{body}</button>
      ) : <div className={rowClass}>{body}</div>}
      {agent.start_error ? (
        <Button tone="quiet" size="sm" onClick={onRemove} className="touch-hit shrink-0 whitespace-nowrap">{t("todos.remove")}</Button>
      ) : (
        <IconButton icon="x" label={t("todos.unlink_agent", { name: title })} onClick={onRemove} />
      )}
    </div>
  );
}

export function TodoDetailAgentList({ agents, lookup, interactions, onUnlink }: {
  agents: TodoAgent[];
  lookup: SessionLookup;
  interactions: Interaction[];
  onUnlink: (agent: TodoAgent) => void;
}) {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const heading = t("todos.agents_section", { count: agents.length });
  const attention: ReactElement[] = [];
  const others: ReactElement[] = [];
  for (const agent of agents) {
    const session = lookup(agent.machine_id, agent.session_id);
    const state = todoAgentState(agent, session, lookup);
    const latest = taskNow(session, state === "working");
    const question = state === "needs_you" ? askText(ownerCard(interactions, agent, lookup)) : undefined;
    const progress = question || (latest && (latest.kind === "words" ? plainMarkdown(latest.text) : latest.text));
    const rows = state === "needs_you" ? attention : others;
    rows.push(
      <TodoDetailAgentRow
        key={`${agent.machine_id}/${agent.session_id}`}
        agent={agent}
        session={session}
        state={state}
        title={session?.title || agent.title || t("lib-format.untitled_session")}
        progress={agent.start_error || progress}
        onOpen={() => openFromPage({ name: "session", mid: agent.machine_id, sid: agent.session_id })}
        onRemove={() => onUnlink(agent)}
      />,
    );
  }
  return (
    <section aria-label={heading} className="mt-3 rounded-control border border-line bg-canvas" data-testid="todo-current-agents">
      {others.length > 0 ? (
        <DisclosureHeader
          open={open}
          onToggle={() => setOpen((value) => !value)}
          controls={panelId}
          testId="todo-agent-list-toggle"
          className="flex min-h-9 w-full items-center gap-2 rounded-control px-3 py-1.5 text-meta font-semibold text-ink hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent pointer-coarse:min-h-11"
        >
          {heading}
        </DisclosureHeader>
      ) : <h3 className="px-3 py-2 text-meta font-semibold text-ink">{heading}</h3>}
      {attention.length > 0 && <div className="divide-y divide-line border-t border-line px-2">{attention}</div>}
      {others.length > 0 && (
        <DisclosureBody open={open} id={panelId} lazy className="divide-y divide-line border-t border-line px-2">
          {others}
        </DisclosureBody>
      )}
    </section>
  );
}
