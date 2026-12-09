import { t } from "../../../i18n";
import { foldedState } from "../../../lib/child-sessions";
import { ago } from "../../../lib/format";
import { plainMarkdown } from "../../../lib/plain-markdown";
import { parkedLine, progressLine } from "../../../lib/supervision";
import type { EffectiveDirection } from "../../../lib/todo-effective-direction";
import { serverWaitReason } from "../../../lib/state-labels";
import { lastActivity, type OwnerNeed, type SupersededTarget, type TriageSection } from "../../../lib/todo-triage";
import { waitOf, type WaitReason } from "../../../lib/todo-wait-reason";
import {
  isSupersededFailedStart,
  mostUrgentAgent,
  orphanedLine,
  shownStatus,
  taskNow,
  todoStatus,
  todoSupervisorLabel,
  type SessionLookup,
  type Todo,
  type TodoStatus,
} from "../../../lib/todos";
import type { Interaction, StatusMarkState } from "../../../lib/types";
import { todoUltracode } from "../../../lib/ultracode";
import { usageLimitLabel } from "../../../lib/usage-limit";

import { askText, ownerCard } from "../ask-text";
import { boardRowStatus } from "../../tasks/board-row-status";

/** What a todo's row draws from its agents and their cards: plain values, so a push that leaves them alone leaves an
 *  equal view and the row skips its render. */
export type TodoRowView = {
  status: TodoStatus;
  dotState: StatusMarkState;
  /** How long since it changed ("3 minutes ago"): here so a push that moves the text still redraws it, as before. */
  age: string;
  /** Its agents not released. */
  activeCount: number;
  /** Whether the most urgent agent's line shows (open, with a session, something to say). */
  urgentLine: boolean;
  /** That line's red lead ("<agent> Needs you<kicker>"), empty unless the agent waits on you. */
  urgentLead: string;
  /** What the agent asks (its card) or does / last said. */
  urgentText: string;
  /** The line says nobody is working on it (#3618): its lead is in the caution color, the reason after it. */
  orphaned: boolean;
  /** One of its agents runs with ultracode on (#12): the Agent list row's mark after its title. */
  ultracode: boolean;
  /** Its status section (sectionOf), in every grouping: its checkbox reads open or done by it (checksAsOpen). */
  section?: TriageSection;
  /** What it waits on while its status is Waiting (#11090, lib/todo-wait-reason.ts waitOf): its label says so. */
  wait?: WaitReason;
  supervisorLabel?: string;
  /** Why the sidebar's To-dos badge counts it (#11838, lib/todo-owner-needs.ts), unset when it does not: its mark. */
  owner?: OwnerNeed;
  /** Under todos_v2 (#14642), the resolved project name when assigned; undefined when unset or todos_v2 is off. */
  projectLabel?: string;
  /** Under todos_v2 (#14830), the resolved direction name when assigned; undefined when unset or todos_v2 is off. */
  directionLabel?: string;
  /** Whether a failed start is superseded by an active or finished to-do (#21809), kept flat for steadyViews. */
  superseded?: boolean;
  supersededById?: string;
  supersededByTitle?: string;
};

const DOT_STATE: Record<TodoStatus, StatusMarkState> = {
  needs_you: "needs_you",
  interrupted: "needs_you",
  usage_limit: "idle",
  unread: "unread",
  working: "working",
  waiting: "working",
  follow_up: "idle",
  done: "offline",
  not_started: "offline",
  queued: "idle",
  failed: "error",
};

/** The view of one todo's row (TodoRowView). Every open row says its latest progress: what its agent asks or does,
 *  else what its agent last reported to its supervisor (#3156). */
export function todoRowView(todo: Todo, lookup: SessionLookup, interactions: Interaction[], projectedStatus?: TodoStatus): TodoRowView {
  const view = agentRowView(todo, lookup, interactions, projectedStatus);
  if ((projectedStatus && todo.primary_wait) || todo.wait != null) return view;
  // Nobody is working on it (#3618): the hub's finding goes ahead of what a stopped agent last said (Interrupted,
  // Follow up; docs/assistant/todos.md). A card that waits for the user still says its question.
  const orphan = view.status !== "needs_you" ? orphanedLine(todo) : undefined;
  if (orphan) {
    view.urgentLine = true;
    view.orphaned = true;
    view.urgentLead = orphan.lead;
    view.urgentText = orphan.reason ? ` · ${orphan.reason}` : "";
    return view;
  }
  if (!view.urgentLine && !todo.done_at) {
    const said = parkedLine(todo) ?? progressLine(todo.supervision);
    if (said) {
      view.urgentLine = true;
      view.urgentText = said;
    }
  }
  return view;
}

/** How long since it or any of its agents last moved (#3156): the time the status sections go by. */
function lastMoved(todo: Todo, lookup: SessionLookup): string {
  const last = lastActivity(todo, lookup);
  return last ? ago(new Date(last).toISOString()) : ago(todo.updated_at || todo.created_at);
}

function agentRowView(todo: Todo, lookup: SessionLookup, interactions: Interaction[], projectedStatus?: TodoStatus): TodoRowView {
  const status = projectedStatus ?? todoStatus(todo, lookup);
  const wait = projectedStatus && todo.primary_wait ? serverWaitReason(todo.primary_wait) : waitOf(todo, status, lookup);
  const urgent = mostUrgentAgent(todo, lookup);
  const activeCount = (todo.agents ?? []).filter((a) => !a.released_at).length;
  const view: TodoRowView = { status, dotState: DOT_STATE[projectedStatus ?? shownStatus(todo, status)], age: lastMoved(todo, lookup), activeCount, urgentLine: false, urgentLead: "", urgentText: "", orphaned: false, ultracode: todoUltracode(todo, lookup), wait, supervisorLabel: todoSupervisorLabel(todo, status, lookup) };
  if ((projectedStatus && todo.primary_wait) || todo.wait != null || todo.done_at || !urgent?.session) return view;
  const limit = status === "usage_limit" ? usageLimitLabel(urgent.session) : undefined;
  if (limit) {
    view.urgentLine = true;
    view.urgentText = limit;
    return view;
  }
  const urgentNow = taskNow(urgent.session, foldedState(urgent.session) === "working");
  // its own card, else one of its child sessions' (#5120: their cards wait on its page)
  const urgentIx = urgent.status === "needs_you" ? ownerCard(interactions, urgent.agent, lookup) : undefined;
  // what it waits on, from its card (#4111): the question, the command; not its last words
  const urgentAsk = urgent.status === "needs_you" ? askText(urgentIx) : "";
  if (!urgentAsk && !urgentNow) return view;
  const kicker = urgentIx?.kind === "plan" ? t("todos.kicker_plan") : urgentIx?.kind === "permission" ? t("todos.kicker_permission") : urgentIx?.kind === "screen" ? t("todos.kicker_screen") : urgentIx?.kind === "elicitation" ? t("todos.kicker_elicitation") : t("todos.kicker_question");
  view.urgentLine = true;
  if (urgent.status === "needs_you") view.urgentLead = t("todos.urgent_line", { name: urgent.agent.title || urgent.session.title || "Agent", kicker });
  view.urgentText = urgentAsk || (urgentNow ? (urgentNow.kind === "words" ? plainMarkdown(urgentNow.text) : urgentNow.text) : "");
  return view;
}

/** Every todo's row view by id, with its status section and why the sidebar's badge counts it (`needs`, its own set). */
export function todoRowViews(
  todos: Todo[],
  lookup: SessionLookup,
  interactions: Interaction[],
  sections: ReadonlyMap<string, TriageSection>,
  needs: ReadonlyMap<string, OwnerNeed>,
  projectLabel?: (slug: string) => string,
  resolveDirection?: (todo: Todo) => EffectiveDirection | undefined,
  projected = false,
  supersededTargets?: ReadonlyMap<string, SupersededTarget>,
): ReadonlyMap<string, TodoRowView> {
  return new Map(
    todos.map((td) => {
      const target = supersededTargets?.get(td.id);
      const superseded = isSupersededFailedStart(td) || Boolean(target);
      const projectedStatus = projected
        ? boardRowStatus(td, sections.get(td.id))
        : superseded
          ? "done"
          : undefined;
      return [
        td.id,
        {
          ...todoRowView(td, lookup, interactions, projectedStatus),
          section: sections.get(td.id),
          owner: needs.get(td.id),
          projectLabel: projectLabel && td.project ? projectLabel(td.project) : undefined,
          directionLabel: resolveDirection ? resolveDirection(td)?.label : undefined,
          superseded: superseded || undefined,
          supersededById: target?.id,
          supersededByTitle: target?.title,
        },
      ];
    }),
  );
}
