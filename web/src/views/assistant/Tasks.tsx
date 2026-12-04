// The unified entry in the assistant's conversation (docs/assistant/unified-entry.md; iOS Views/Assistant/Tasks): the plan card,
// task cards that follow their agents, the hub's lines (answered, routed; receipts, reviews and reports are not drawn,
// #8237), the "Today" card, message cards about
// a task, quick results, the action bar above the composer and the route chip. The trays' rows, a row's actions, the
// dock and the tasks' questions are in TaskRows.tsx, which only lazy parts load: the chat reaches this file from the
// first screen, so nothing here may import it.
import { lazy, memo, Suspense, useCallback, useEffect, useId, useMemo, useRef, useState, Component, type ErrorInfo, type ReactNode } from "react";
import { assistantEntries } from "../../lib/assistant-entries";
import {  type TaskCardMetadata } from "../../lib/task-cards";
import { directUserInteraction, directUserWaiting, projectDirectWaiting, takeDirectWaitingRequest } from "../../lib/direct-waiting";
import { useRestoredTodos } from "../../lib/todo-restore";
import { useClearedFinished } from "../../lib/finished-cleared";
import {
  answeredItems,
  cardFiled,
  cardSent,
  dayLabel,
  field,
  feedNotice,
  getFeedState,
  itemPlan,
  relayedAnswer,
  relayedAnswerSummary,
  sentByPersona,
  routeTodoId,
  startFailure,
  setRoute,
  useFeed,
  type FeedItem,
  type QuickResult,
  type TaskPlan,
  type TodayBody,
} from "../../lib/feed";
import {} from "../../lib/plan-start-wire";
import { mostUrgentAgent, taskNow, todoStatus, todoSupervisorLabel, type SessionLookup, type Todo, type TodoStatus, activeSubtaskStatus } from "../../lib/todos";
import { hasActiveAgentWork } from "../../lib/todo-triage";
import { openTask } from "../../lib/handoff";
import {} from "../../lib/router";
import { plainMarkdown } from "../../lib/plain-markdown";
import { LiveCard } from "../../ui/AssistantCard";
import type { AssistantView } from "../../lib/extension-wire";
import { getState, taskSessionLookup, useStore, type State } from "../../lib/store";
import type { AgentState, Interaction, Item, Machine, Session } from "../../lib/types";
import { Button, Collapse, cx, Loading } from "../../ui/atoms";
import { StatusMark } from "../../ui/StatusMark";
import { ErrorNotice } from "../../ui/ErrorNotice";
import { Icon } from "../../ui/icons";

// A morning/evening briefing card (views/assistant/Brief.tsx) loads with the first `brief` item, not with the first
// screen; a task's open acceptance ask loads its AcceptRow through NeedsYouPart (TaskDecision.tsx already imports it).
const BriefCard = lazyPage(() => import("./Brief").then((m) => m.BriefCard));
// A plan task's brief (#3822) comes with the first plan card that has one, as the decision row does.

// A decision's row comes with the tray's first decision, not with the first screen (startup-preload's budget); the
// same chunk has a suggested rule's line (#5802), which comes with the first card that carries one, and a task whose
// Agent did not start (#10365), which comes with the first such row.
export const NeedsYouPart = lazy(() => import("./TaskDecision"));
/** The suggested rule's line of a card, drawn right after it; nothing for a card without the field, unless Always
 *  was answered on it here (the line then says what was made, though the hub sent the card again without the field). */
const ruleLine = (of: RuleCard) => (of.suggestion || underCard.made?.has(of.id!)) && <Suspense fallback={null}><NeedsYouPart rule={of} /></Suspense>;
underCard.line = ruleLine;
import { SentLine } from "./Sent";
import { feedWake, HandoffCard, HandoffCards, InboxForwardFeedLine, isInboxAutoForward, TASK_LINE_SLACK_MS, taskHandoffs } from "./Handoff";
import {  useShownManager } from "../../lib/manager-choice";
import { underCard } from "../chat/under-card";
import type { RuleCard } from "../../lib/rule-suggestion";
import { stateOf } from "../../lib/format";
import { formatDate, t } from "../../i18n";
import {} from "../../lib/compatibility";
import { reportBoundary } from "../../lib/error-reports";
import { reloadCardChunk } from "../../lib/card-chunk-reload";
import { isChunkError } from "../PageBoundary";
import { interactionAsk } from "../../lib/inbox";
import { answeredLookup, answeredSessions } from "./answered-lookup";
import { lazyPage } from "../../lib/lazy-page";
const AssistantPlanCard = lazyPage(() => import("./AssistantPlanCard").then((m) => m.PlanCardView));
const PlanHandoffs = lazyPage(() => import("./HandoffGroup").then((m) => m.PlanHandoffs));
const LoadedTodayCard = lazyPage(() => import("./TodayCard").then((m) => m.TodayCardView));
// "All" opens it: its code and its lib/task-board load then, not with the first screen (#4656)
const TaskBoard = lazyPage(() => import("./TaskBoard").then((m) => m.TaskBoard));
import type { TaskWorkspace } from "../../lib/feed";
import {} from "../chat/Ultracode";
export const ParkedTasks = lazyPage(() => import("./ParkedTaskRow").then((m) => m.ParkedTaskRows));
export const FinishedTasks = lazyPage(() => import("./ParkedTaskRow").then((m) => m.FinishedTaskRows));
import {} from "../../lib/times";
import { useStoreRows } from "../../lib/store-rows";
import { decisionKey, type DecisionCard } from "../../lib/decision-pager";
import type { DecisionScroll } from "./decision-scroll";
import { requestHome, requestHomeMachine } from "../../lib/child-sessions";
import type { WaitReason } from "../../lib/state-labels";
import { waitOf } from "../../lib/todo-wait-reason";
import { EDITABLE } from "../../lib/shortcuts";

/** A card chunk that cannot load gets its own Retry instead of reaching the route's PageBoundary. The stateful card
 *  wrappers stay outside this boundary, so retrying keeps their local choices. */
export class AssistantCardBoundary extends Component<{ kind: "plan" | "today"; id?: string; children: ReactNode }, { error: unknown }> {
  state = { error: null as unknown };
  failures = 0;
  static getDerivedStateFromError(error: unknown) { return { error }; }
  componentDidCatch(error: unknown, info: ErrorInfo) {
    const chunk = isChunkError(error);
    reportBoundary(error, `assistant_${this.props.kind}_card`, chunk, info.componentStack);
    if (chunk && this.failures++) reloadCardChunk(`assistant-card-chunk-reload:${this.props.kind}:${this.props.id ?? "default"}`);
  }
  render() {
    if (this.state.error) {
      return <ErrorNotice role="alert" message={t("chat-fulltext.failed")}
        actions={<Button size="sm" onClick={() => this.setState({ error: null })}>{t("app.retry")}</Button>} />;
    }
    return this.props.children;
  }
}

// ── what a task is now ──

export function useTaskLookup() {
  const sessions = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const taskRows = useStore((s) => s.taskRows);
  const interactions = useStore((s) => s.interactions);
  const answered = useStore((s) => s.answered);
  return useMemo(() => answeredLookup(taskSessionLookup({ sessions, sessionSummaries, taskRows }), interactions, answered),
    [sessions, sessionSummaries, taskRows, interactions, answered]);
}

// The cards in the conversation do not take the whole session list, the pending cards or the machines: their store
// selectors work out what each one draws (its status, lead agent, question, place), so a push about another agent
// gives back the same strings and objects (the sessions delta keeps an unchanged session's object) and useStore's
// shallow compare skips the render. A push about its own agent, card or machine still draws it again.

/** What a task is now, from the store: its status and its lead agent. */
function taskNowIn(s: State, todo: Todo, plans: Record<string, TaskPlan>): TaskNow {
  const lookup = answeredLookup(taskSessionLookup(s), s.interactions, s.answered);
  let status = statusOf(todo, lookup, plans);
  if (status === "not_started" && !todo.done_at) {
    const rolled = activeSubtaskStatus(todo.id, s.todos, lookup);
    if (rolled) status = rolled;
  }
  return { status, lead: mostUrgentAgent(todo, lookup)?.session, wait: waitOf(todo, status, lookup), active: hasActiveAgentWork(todo, lookup), supervisorLabel: todoSupervisorLabel(todo, status, lookup) };
}

/** A task's status, lead agent and, while it waits, what it waits on (#11090, lib/todo-wait-reason.ts waitOf). */
export type TaskNow = { status: TodoStatus; lead?: Session; wait?: WaitReason; active: boolean; supervisorLabel?: string };

/** A task's status and lead agent (undefined without the task). */
export function useTaskNow(todo: Todo | undefined): TaskNow | undefined {
  const plans = useFeed((s) => s.plans);
  return useStore((s) => (todo ? taskNowIn(s, todo, plans) : undefined));
}

export function useTodo(id: string | undefined): Todo | undefined {
  return useStore((s) => (id ? s.todos.find((t) => t.id === id) : undefined));
}

/** A task's status, failed too when a hub from before #1077 left it open and only its plan says the start failed. */
export function statusOf(todo: Todo, lookup: SessionLookup, plans: Record<string, TaskPlan>): TodoStatus {
  const st = todoStatus(todo, lookup);
  return st === "not_started" && startFailure(todo, plans) ? "failed" : st;
}

/** The task's state as an agent state, for its dot and tone. `starting`: a not-started task's Agent is being started
 *  (startInFlight); one nobody dispatched is still, as on the To-dos page (#7552). */
function dotState(st: TodoStatus, starting = true): AgentState {
  return st === "needs_you" || st === "interrupted" ? "needs_you" : st === "usage_limit" ? "idle" : st === "working" || st === "waiting" || (st === "not_started" && starting) ? "working" : st === "unread" ? "unread" : st === "follow_up" ? "idle" : "offline"; // done, failed, not started
}

function TaskMark({ status, size = 9, starting }: { status: TodoStatus; size?: number; starting?: boolean }) {
  if (status === "usage_limit") return <Icon name="clock" size={size + 4} stroke={2.4} className="text-orange" />;
  if (status === "waiting") return <Icon name="clock" size={size + 4} stroke={2.4} className="text-ink-2" />;
  if (status === "failed" || status === "interrupted") return <Icon name="info" size={size + 4} stroke={2.4} className="text-red" />;
  if (status === "done" || status === "unread")
    return <Icon name="check" size={size + 4} stroke={2.4} className={status === "done" ? "text-ink-3" : "text-green"} />;
  return <StatusMark state={dotState(status, starting)} />;
}

/** Where a task runs: machine · folder · agent. `machines` and `plans` default to the stores' own; a selector passes
 *  them in, so what it reads is what it depends on. */
function place(todo: Todo, lead?: Session, machines: Machine[] = getState().machines, plans: Record<string, TaskPlan> = getFeedState().plans): string {
  const a = (todo.agents ?? []).find((x) => !x.released_at) ?? todo.agents?.[0];
  const parts: string[] = [];
  const machineName = (id: string) => machines.find((m) => m.id === id)?.name ?? id;
  if (a) {
    parts.push(machineName(a.machine_id));
    if (a.cwd) parts.push(a.cwd.split("/").filter(Boolean).at(-1) ?? a.cwd);
  } else {
    // No agent (yet, or ever): where the plan meant it to run.
    const planned = todo.plan_id ? plans[todo.plan_id]?.tasks.find((t) => t.todo_id === todo.id) : undefined;
    if (planned) {
      parts.push(machineName(planned.machine));
      parts.push(planned.cwd.split("/").filter(Boolean).at(-1) ?? planned.cwd);
    }
  }
  if (lead?.agent) parts.push(lead.agent);
  return parts.join(" · ");
}

function since(iso?: string): string | undefined {
  if (!iso) return undefined;
  const m = Math.max(0, Math.floor((Date.now() - Date.parse(iso)) / 60000));
  if (m < 1) return t("assistant-tasks.just_started");
  if (m < 60) return t("assistant-tasks.minutes", { count: m });
  return m % 60 ? t("assistant-tasks.hours_minutes", { hours: Math.floor(m / 60), minutes: m % 60 }) : t("assistant-tasks.hours", { count: m / 60 });
}

/** What a task's lead agent says or does now, in a line (lib/todos taskNow): its words, or the step it is on. */
export function progressOf(lead: Session | undefined) {
  const now = taskNow(lead, !!lead && stateOf(lead) === "working");
  return now && { text: now.kind === "words" ? plainMarkdown(now.text) : now.text, for: now.kind === "step" ? since(now.since) : undefined };
}

/** The user card a task's agents wait on: its lead agent's first, else any of its other active agents'. */
export function taskInteraction(todo: Todo, interactions: Interaction[], lead?: Session): Interaction | undefined {
  // A card of a folded child belongs to its parent too (#5120).
  const direct = (ix: Interaction, mid: string, sid: string) => ix.machine_id === mid && ix.session_id === sid;
  const folded = (ix: Interaction, mid: string, sid: string) => requestHomeMachine(ix) === mid && requestHome(ix) === sid;
  const owned = interactions.filter((ix) => !ix.delegating && !ix.mirror_of);
  return (lead && (owned.find((ix) => direct(ix, lead.machine_id, lead.session_id))
    ?? owned.find((ix) => folded(ix, lead.machine_id, lead.session_id)))) ??
    owned.find((ix) => todo.agents?.some((a) => !a.released_at && (direct(ix, a.machine_id, a.session_id) || folded(ix, a.machine_id, a.session_id))));
}

/** What a waiting task needs, in a line (#3301): "Has a question: which framework?", "Waiting for your approval: swift test", "Plan awaiting approval", the words
 *  the to-dos page's agent rows use; undefined without a card. */
export function taskAsk(ix: Interaction | undefined): string | undefined {
  if (!ix) return undefined;
  const kicker =
    ix.kind === "plan" ? t("todos.kicker_plan") : ix.kind === "permission" ? t("todos.kicker_permission") : ix.kind === "screen" ? t("todos.kicker_screen") : ix.kind === "elicitation" ? t("todos.kicker_elicitation") : t("todos.kicker_question");
  const ask = plainMarkdown(interactionAsk(ix).trim()).replace(/\s+/g, " ").trim();
  return ask ? `${t("todos.kicker_line", { kicker })}${ask}` : kicker;
}

// ── the plan card ──

// Keep the existing arbitrary font sizes in this baseline-covered file as the implementations move to new chunks.
const PLAN_NUMBER_CLASS = "text-[11px]";
const PLAN_REMEMBER_CLASS = "text-[12.5px]";
const TODAY_ROW_TITLE_CLASS = "text-[13.5px] font-medium";

export function PlanCard({ plan }: { plan: TaskPlan }) {
  const [remember, setRemember] = useState(false);
  const [scheduleGrant, setScheduleGrant] = useState(false);
  const [editing, setEditing] = useState(false);
  const [ultraChoice, setUltraChoice] = useState<Record<number, boolean>>({});
  const [workspaceChoice, setWorkspaceChoice] = useState<Record<number, TaskWorkspace>>({});
  return <AssistantCardBoundary kind="plan" id={plan.id}><Suspense fallback={null}>
    <AssistantPlanCard
      plan={plan}
      remember={remember}
      scheduleGrant={scheduleGrant}
      editing={editing}
      ultraChoice={ultraChoice}
      workspaceChoice={workspaceChoice}
      setRemember={setRemember}
      setScheduleGrant={setScheduleGrant}
      setEditing={setEditing}
      setUltraChoice={setUltraChoice}
      setWorkspaceChoice={setWorkspaceChoice}
      numberClass={PLAN_NUMBER_CLASS}
      rememberClass={PLAN_REMEMBER_CLASS}
      rule={ruleLine(plan)}
    />
  </Suspense></AssistantCardBoundary>;
}

// ── the hub's lines ──

// Memoized: the chat re-renders on every streamed item and session push, while an item keeps its identity until its body
// changes (mergeInto); the plan, todo and "Later" it shows come through its own selectors.
export const FeedLineView = memo(function FeedLineView({ item, simplified = false }: { item: FeedItem; simplified?: boolean }) {
  const plan = useFeed((s) => (item.kind === "plan" && item.ref ? s.plans[item.ref] : undefined));
  const isLater = useFeed((s) => !!s.later[item.id]);
  const title = useStore((s) => s.todos.find((todo) => todo.id === item.ref)?.title) ?? t("assistant-tasks.task_fallback");
  const known = useStore((s) => s.todos.some((t) => t.id === item.ref));
  const planned = useFeed((s) => item.kind === "task" && Object.values(s.plans).some((p) => p.conversation === item.conversation && p.tasks.some((task) => task.todo_id === item.ref)));
  // the computer of the Agent a message started for its task (#4754): from the hub's line, else (a hub before it said) the to-do's
  const newAgent = item.kind === "routed" ? field(item, "new_agent") : undefined;
  const newAgentMachine = useStore((s) => (newAgent ? s.todos.find((x) => x.id === item.ref)?.agents?.find((a) => a.session_id === newAgent)?.machine_id : undefined));
  // how a task goes on (its receipts, its Agent's reports, its reviews) is its row in Needs you / In progress, never a
  // card in the chat (#8237; displayLines leaves them out too)
  if (item.kind === "receipt" || item.kind === "review" || item.kind === "report") return null;
  if (simplified) {
    // the Agents a dispatch handed work to, a card each that opens its page (#5096, cindy's hand-off card); never the
    // whole In progress tray (#3700)
    // a plan not started yet is its card where it was made, Start / Edit / Dismiss included, as on iOS (FeedLine,
    // #8193); it is in the Needs you tray as well. The item's own body draws it when the store has none (a missed event).
    if (item.kind === "plan") {
      const shown = plan ?? itemPlan(item);
      if (!shown) return null;
      return shown.state === "started" ? <Suspense fallback={null}><PlanHandoffs plan={shown} since={item.at} groupKey={item.id} /></Suspense> : <PlanCard plan={shown} />;
    }
    if (item.kind === "task") return planned ? null : <TaskHandoffs item={item} />;
    if (item.kind === "message" && !cardSent(item) && !cardFiled(item)) return null;
  }
  switch (item.kind) {
    case "answered":
      return <AnsweredLine item={item} title={title} onOpenTask={known && item.ref ? () => openTask(item.ref!) : undefined} />;
    case "routed":
      // Persona's own message to the task's agent is folded, never the user's bubble (#1542)
      if (sentByPersona(item)) {
        const open = known && item.ref ? () => openTask(item.ref!) : undefined;
        if (isInboxAutoForward(item)) return <InboxForwardFeedLine item={item} title={title} onOpenTask={open} />;
        return <SentLine item={item} title={title} onOpenTask={open} />;
      }
      // Hub-relayed answers to decision/conclusion/acceptance cards render as a compact expandable capsule (#19825)
      if (relayedAnswer(item)) return <AnsweredLine item={item} title={title} onOpenTask={known && item.ref ? () => openTask(item.ref!) : undefined} />;
      // what the user said straight to the task (its card's Message); interrupted: from a hub before #1542
      return (
        <div className="flex flex-col gap-2">
          <div className="flex flex-col items-end gap-1 pl-10">
            <span className="inline-flex items-center gap-1 text-label font-medium text-accent">
              <Icon name={item.body?.interrupted === true ? "stop" : "send"} size={11} />
              {item.body?.interrupted === true ? t("assistant-tasks.said_to_interrupting", { title }) : t("assistant-tasks.say_to", { title })}
            </span>
            <div className="rounded-[18px] bg-field px-3.5 py-2 text-card-title">{field(item, "text")}</div>
          </div>
          {/* every Agent of the task had stopped, so the message started a new one for it (#4754): its hand-off card */}
          {newAgent && <NewAgentHandoff sid={newAgent} mid={field(item, "new_agent_machine") || newAgentMachine} title={title} todo={known ? item.ref : undefined} />}
        </div>
      );
    case "today":
      return <TodayCard body={item.body as unknown as TodayBody} conversation={item.conversation} />;
    case "brief":
      return <Suspense fallback={null}><BriefCard item={item} /></Suspense>;
    case "message":
      return item.ref && !isLater ? <MessageCard item={item} /> : null;
    case "inbox_suggestion":
      return item.ref ? <Suspense fallback={null}><LazyHandoffCard item={item} /></Suspense> : null;
    case "machine_handoff":
      return <Suspense fallback={null}><LazyMachineHandoffLine item={item} /></Suspense>;
    case "urgent_call":
      // an urgent call (docs/assistant/urgent-call.md): its row, loaded with the first one
      return <Suspense fallback={null}><LazyUrgentCallLine item={item} /></Suspense>;
    case "notice": {
      // a line the hub wrote (#4305): small and centered, as the chat's own notices
      const text = feedNotice(item);
      return text ? (
        <p data-testid="feed-notice" className="px-6 text-center text-label text-ink-2 [overflow-wrap:anywhere]">
          {text}
        </p>
      ) : null;
    }
    case "view":
      // a live card: drawn where it was first shown, again at each version (ui/AssistantCard.tsx)
      return item.ref ? <LiveCard conversation={item.conversation} id={item.ref} first={(item.body as { view?: AssistantView } | undefined)?.view} /> : null;
    default:
      return null;
  }
});

/** Under a message to a task whose Agents had all stopped: the hand-off card of the new Agent it started (#4754, #5096).
 *  Without its computer (an older hub, a to-do not refreshed yet) the card opens the task, which leads to the same Agent. */
function NewAgentHandoff({ sid, mid, title, todo }: { sid: string; mid?: string; title: string; todo?: string }) {
  return <HandoffCard handoff={{ key: sid, title, wake: "created", mid, sid: mid ? sid : undefined, todo }} />;
}

/** A card of a task's agent the user dealt with (`answered`), or a hub-relayed decision/conclusion/acceptance answer
 *  (`routed` with `relay: "answer"`, #19825), kept as a line "✓ task · answer". Click it for the full details (every
 *  question with its answer for `answered`, or the full relayed prompt text for `routed`), selectable, and again to
 *  fold it; the task's name opens the task. */
export function AnsweredLine({ item, title, onOpenTask }: { item: FeedItem; title: string; onOpenTask?: () => void }) {
  const [open, setOpen] = useState(false);
  const relay = relayedAnswer(item);
  const relayedText = relay ? field(item, "text")?.trim() ?? "" : "";
  const items = relay ? (relayedText ? [{ question: "", answer: relayedText }] : []) : answeredItems(item);
  const summary = relay ? (relayedAnswerSummary(item) ?? t("assistant-tasks.answered")) : (field(item, "answer") ?? t("assistant-tasks.answered"));
  const expandable = items.length > 0;
  return (
    <div
      data-testid={relay ? "relayed-answer-line" : undefined}
      className={cx("flex max-w-full flex-col self-start bg-field text-label text-ink-2", open ? "w-full rounded-card" : "rounded-full")}
    >
      <div className="flex min-w-0 items-center gap-1.5 px-3 py-1.5">
        <Icon name="check" size={12} className="shrink-0" />
        {onOpenTask ? (
          <button type="button" onClick={onOpenTask} className="max-w-[45%] shrink-0 truncate text-left hover:text-ink hover:underline">
            {title}
          </button>
        ) : (
          <span className="max-w-[45%] shrink-0 truncate">{title}</span>
        )}
        <button
          type="button"
          aria-expanded={expandable ? open : undefined}
          disabled={!expandable}
          onClick={() => setOpen(!open)}
          className="flex min-w-0 flex-1 items-center gap-1.5 text-left enabled:cursor-pointer"
        >
          <span className="min-w-0 flex-1 truncate">· {summary}</span>
          {expandable && (
            <Icon name="chevronRight" size={12} stroke={2.2} className="shrink-0 text-ink-3 transition-transform duration-200" style={{ transform: open ? "rotate(90deg)" : "none" }} />
          )}
        </button>
      </div>
      <Collapse open={open} lazy>
        <div className="flex flex-col gap-2.5 px-3 pt-0.5 pb-2.5 select-text" data-testid="answered-detail">
          {items.map((x, i) => (
            <div key={i} className="flex flex-col gap-0.5 whitespace-pre-wrap [overflow-wrap:anywhere]">
              {x.question && <div className="font-medium text-ink-3">{x.question}</div>}
              {x.answer && <div className="text-meta leading-[1.55] text-ink">{x.answer}</div>}
            </div>
          ))}
        </div>
      </Collapse>
    </div>
  );
}

export function QuickResultCard({ result }: { result: QuickResult }) {
  const when = result.when ? formatDate(result.when, { weekday: "short", hour: "2-digit", minute: "2-digit" }) : undefined;
  return (
    <div className="flex items-center gap-3 rounded-card bg-field px-3.5 py-3">
      <span className={cx("flex size-8 shrink-0 items-center justify-center rounded-control", result.kind === "reminder" ? "bg-orange-tint text-orange" : "bg-accent-tint text-accent")}>
        <Icon name={result.kind === "reminder" ? "bell" : "clock"} size={16} />
      </span>
      <div className="min-w-0 flex-1">
        <div className="text-[13.5px] font-semibold">{result.kind === "reminder" ? t("assistant-tasks.reminder_added") : t("assistant-tasks.calendar_added")}</div>
        <div className="truncate text-label text-ink-2">{[when, result.title, result.place].filter(Boolean).join(" · ")}</div>
      </div>
      <span className="shrink-0 text-[11.5px] text-ink-3">{t("assistant-tasks.on_iphone")}</span>
    </div>
  );
}

// ── Today ──

/** The "Today" card's "Needs you" row's lines under its title (#4478), one per task, each truncated on its own: what its task
 *  waits on ("Has a question: …"), or for several, up to three "<title>: <what it waits on>" (the title alone when the store
 *  has no card) and "N more" past them. A card just answered here is not one it waits on (answeredLookup). */
const TODAY_WAITING_MAX = 3;
function todayWaitingLines(s: State, waiting: { id: string; title: string }[]): string[] {
  const lookup = answeredLookup(taskSessionLookup(s), s.interactions, s.answered);
  const askOf = (id: string) => {
    const todo = s.todos.find((x) => x.id === id);
    return todo ? taskAsk(taskInteraction(todo, s.interactions, mostUrgentAgent(todo, lookup)?.session)) : undefined;
  };
  if (waiting.length === 1) {
    const ask = askOf(waiting[0].id);
    return ask ? [ask] : [];
  }
  const out = waiting.slice(0, TODAY_WAITING_MAX).map((w) => {
    const ask = askOf(w.id);
    return ask ? t("assistant-tasks.dock_task_asks", { title: w.title, ask }) : w.title;
  });
  if (waiting.length > TODAY_WAITING_MAX) out.push(t("assistant-tasks.more_asks", { count: waiting.length - TODAY_WAITING_MAX }));
  return out;
}

function TodayCard({ body, conversation }: { body: TodayBody; conversation: string }) {
  const [board, setBoard] = useState(false);
  // one string, so useStore's compare keeps the card still while nothing it shows changes
  const waitingText = useStore((s) => (body.waiting?.length ? todayWaitingLines(s, body.waiting).join("\n") : ""));
  return <AssistantCardBoundary kind="today" id={`${conversation}:${body.date}`}><Suspense fallback={null}>
    <LoadedTodayCard
      body={body}
      conversation={conversation}
      waitingText={waitingText}
      rowTitleClass={TODAY_ROW_TITLE_CLASS}
      board={board}
      setBoard={setBoard}
      taskBoard={board ? <Suspense fallback={null}><TaskBoard open conversation={conversation} onClose={() => setBoard(false)} /></Suspense> : null}
    />
  </Suspense></AssistantCardBoundary>;
}

// ── message cards ──

const LazyMessageDraft = lazy(() => import("./MessageDraft"));
// a hand-off conversation's write-back (#5932): loaded with the first such card
const LazyHandoffCard = lazy(() => import("./HandoffCard").then((m) => ({ default: m.HandoffCard })));
const LazyMachineHandoffLine = lazy(() => import("./MachineHandoffLine"));
const LazyUrgentCallLine = lazy(() => import("./UrgentCallLine").then((m) => ({ default: m.UrgentCallLine })));
export const draftTasks = { useTodo, useTaskNow, progressOf, TaskMark, openTask };

export function MessageCard({ item }: { item: FeedItem }) {
  return <Suspense fallback={null}><LazyMessageDraft item={item} tasks={draftTasks} /></Suspense>;
}

// ── above the composer ──
// The chat re-renders on every streamed item and hands these only the conversation: they are memo and read the rest
// from the store and the feed themselves, so an item that changes nothing they show renders none of them.

/** The dock's capsule: "All", the task pills and the Assistant's Pending / Progress / Agents entries share one height,
 *  radius, padding and type size, like iOS DockPillLabel (#2999). */
export const DOCK_CAPSULE = "inline-flex h-8 shrink-0 items-center whitespace-nowrap rounded-full px-3 text-[12.5px]";

export type AssistantTray = "needs" | "verify" | "running" | "parked" | "review" | "finished";
/** Each entry's mark: Needs you waits on the user, In progress is work under way; To verify (`user_check`) is calm
 *  orange apart from red Needs you; Persona reviewing is neutral, since nothing in it is the user's (#8678); Finished
 *  is the green of a finished row's check (#10922). */
const TRAY_DOT: Record<AssistantTray, string> = { needs: "bg-status-needs", verify: "bg-orange", running: "bg-accent", parked: "bg-ink-3", review: "bg-ink-3", finished: "bg-green" };
const EMPTY_FEED: FeedItem[] = [];
const EMPTY_CARDS: TaskCardMetadata[] = [];

/** A task the conversation dispatched on its own (agent_start), or one made of an Agent already running
 *  (`body.wake` "active": agent_supervise, agent_send with a task): its Agents' hand-off cards. */
function TaskHandoffs({ item }: { item: FeedItem }) {
  const plans = useFeed((s) => s.plans);
  const wake = feedWake(field(item, "wake"));
  const handoffs = useStoreRows((s) => (item.ref ? taskHandoffs(s.todos.find((x) => x.id === item.ref), { key: item.id, title: "", todoId: item.ref }, wake, plans, s.todosLoaded, item.at, TASK_LINE_SLACK_MS) : []));
  return <HandoffCards handoffs={handoffs} groupKey={item.id} />;
}

/** The conversation's upward trays (#3387): Needs you, everything waiting on the user, and In progress, everything
 *  running that does not; each thing in one of them only (lib/assistant-entries). What finished in the last 24 hours is
 *  under Finished (#10922), everything finished on the board (All). */
const NO_ASKS: Interaction[] = [];
const NO_DECISIONS: readonly DecisionCard[] = [];
const LazyDecisionDock = lazyPage(() => import("./DecisionPager").then((module) => module.DecisionDock));
const LazyAssistantTray = lazyPage(() => import("./AssistantTrayContents").then((module) => module.AssistantTrayContents));

export const AssistantActionBar = memo(function AssistantActionBar({ conversation, ownAsks = NO_ASKS, turnAsks = NO_ASKS,
  taskDecisions = NO_DECISIONS, turnItems, focusDecision, inCall = false, openDecisionSource = () => {}, sourceOpen = false, decisionScroll, jump }: {
  conversation: string; ownAsks?: Interaction[]; turnAsks?: readonly Interaction[]; taskDecisions?: readonly DecisionCard[]; focusDecision?: string; inCall?: boolean;
  turnItems?: readonly Item[]; openDecisionSource?: (card: DecisionCard, target?: string) => void; sourceOpen?: boolean;
  decisionScroll?: React.RefObject<DecisionScroll | null>; jump?: ReactNode;
}) {
  const [tray, setTrayNow] = useState<AssistantTray | null>(null);
  // the open tray filling the chat column (#4656), for going through many cards; closing or switching trays undoes it
  const [expanded, setExpanded] = useState(false);
  // the Needs you rows opened in place (#5569), by key; every row is folded again when the tray changes
  const [openRows, setOpenRows] = useState<ReadonlySet<string>>(new Set());
  const bar = useRef<HTMLDivElement>(null);
  const lastOwn = useRef<string | null>(null);
  const clearTray = useCallback(() => {
    setTrayNow(null);
    setExpanded(false);
    setOpenRows(new Set());
  }, []);
  const setTray = (next: AssistantTray | null) => {
    if (!next) { clearTray(); return; }
    setTrayNow(next);
    setExpanded(false);
    setOpenRows(new Set());
    entryButtons.current[next]?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
  };
  const toggleRow = (key: string) => setOpenRows((rows) => {
    const next = new Set(rows);
    if (!next.delete(key)) next.add(key);
    return next;
  });
  const [board, setBoard] = useState(false);
  const [showShelved, setShowShelved] = useState(false);
  const [entrySlot, setEntrySlot] = useState<HTMLSpanElement | null>(null);
  const [pagerShown, setPagerShown] = useState(false);
  const trayId = useId();
  const decisionId = useId();
  const hasDecisions = turnAsks.length > 0 || taskDecisions.length > 0;
  const revealDecision = useRef<((id: string) => boolean) | null>(null);
  const manager = useShownManager();
  const plans = useFeed((s) => s.plans);
  const feed = useFeed((s) => s.feeds[conversation] ?? EMPTY_FEED);
  const metadata = useFeed((s) => s.taskCards[conversation] ?? EMPTY_CARDS);
  const deferred = useFeed((s) => s.later);
  const todos = useStore((s) => s.todos);
  const criterionReview = useStore((s) => s.features.includes("todo_criterion_review"));
  const sessionRows = useStoreRows<Session>((s) => s.features.includes("sessions_list") ? s.sessionSummaries : Object.values(s.sessions).flat());
  const interactions = useStore((s) => s.interactions);
  const answered = useStore((s) => s.answered);
  const main = useStore((s) => s.assistant?.main);
  const backgroundSupervisor = useStore((s) => s.assistant?.background_supervisor);
  const lookup = useTaskLookup();
  const [restored] = useRestoredTodos();
  const clearedFinished = useClearedFinished();
  // a minute's tick moves tasks across the 48 h shelving line while nothing else changes, as on the To-dos page
  const [tick, setTick] = useState(0);
  useEffect(() => {
    const id = window.setInterval(() => setTick((n) => n + 1), 60_000);
    return () => window.clearInterval(id);
  }, []);
  const entries = useMemo(
    () => assistantEntries({ conversation, main, backgroundSupervisor, manager, todos, sessions: answeredSessions(sessionRows, interactions, answered), interactions, plans, feed, cards: metadata, deferred, lookup, restored, clearedFinished, now: Date.now() }),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- tick: re-read the clock once a minute
    [conversation, main, backgroundSupervisor, manager, todos, sessionRows, interactions, answered, plans, feed, metadata, deferred, lookup, restored, clearedFinished, tick],
  );
  const directWaiting = main === conversation;
  const waiting = useMemo(() => directWaiting ? directUserWaiting(entries.needsYou, deferred) : entries.needsYou, [directWaiting, entries.needsYou, deferred]);
  const direct = useMemo(() => directWaiting ? projectDirectWaiting(waiting, ownAsks) : undefined, [directWaiting, waiting, ownAsks]);
  const countedOwnAsks = useMemo(() => directWaiting ? ownAsks.filter(directUserInteraction) : ownAsks, [directWaiting, ownAsks]);
  const stackedAsks = useMemo(() => {
    const paged = new Set([...turnAsks.map(decisionKey), ...taskDecisions.map(({ interaction }) => decisionKey(interaction))]);
    return countedOwnAsks.filter((ix) => !paged.has(decisionKey(ix)));
  }, [turnAsks, taskDecisions, countedOwnAsks]);
  // The badge and the rows it opens share directUserWaiting: current direct questions, owner-only decisions,
  // explicit acceptance, and escalated or hub-projected task cards. Unstarted/failed work, unescalated Agent
  // permissions/terminal dialogs, delegating cards and generic retries stay out.
  // Other trays keep the existing To-dos open-work rule (#3331).
  const badgeOf = (items: { kind: string; countsOpen?: boolean }[]) =>
    items.reduce((n, item) => n + (item.kind === "task" ? (item.countsOpen ? 1 : 0) : 1), 0);
  // Finished counts its rows (#10922): finished work, never open work, so no To-dos count to agree with
  const counts: Record<AssistantTray, number> = { needs: direct?.count ?? (countedOwnAsks.length + badgeOf(waiting)), verify: entries.verify.length, running: entries.runningCount, parked: badgeOf(entries.parked), review: badgeOf(entries.review), finished: entries.finished.length };
  const openOwn = (id: string, keepBar = false) => {
    setTray(null);
    if (revealDecision.current?.(id)) return;
    const from = bar.current;
    if (from) void import("../chat/Interactions").then(({ revealPendingCard }) => revealPendingCard(from, id, keepBar), () => {});
  };
  const openNextOwn = () => {
    if (!stackedAsks.length) return;
    const previous = stackedAsks.findIndex((ix) => ix.id === lastOwn.current);
    const next = stackedAsks[(previous + 1) % stackedAsks.length];
    lastOwn.current = next.id;
    openOwn(next.id, true);
  };
  useEffect(() => {
    const openRequested = () => { if (takeDirectWaitingRequest(conversation)) setTray("needs"); };
    openRequested();
    const needs = (event: Event) => {
      if ((event as CustomEvent).detail !== conversation) return;
      takeDirectWaitingRequest(conversation);
      setTray("needs");
    };
    const followUp = (event: Event) => {
      if ((event as CustomEvent).detail === conversation) setTray(null);
    };
    window.addEventListener("persona:verification-follow-up", followUp);
    window.addEventListener("persona:task-pending", needs);
    window.addEventListener("persona:task-start", needs);
    return () => {
      window.removeEventListener("persona:verification-follow-up", followUp);
      window.removeEventListener("persona:task-pending", needs);
      window.removeEventListener("persona:task-start", needs);
    };
  }, [conversation]);
  const labels: Record<AssistantTray, string> = { needs: t("assistant-tasks.tray_needs_you"), verify: t("assistant-tasks.tray_verify"), running: t("assistant-tasks.tray_running"), parked: t("todos.section_parked"), review: t("assistant-tasks.tray_review"), finished: t("assistant-tasks.tray_finished") };
  // Parked is a peer, not folded inside In progress; keep an emptied tray reachable until it closes. To verify
  // (`user_check`) sits beside In progress as a calm non-attention entry while present. Finished comes last, as what
  // just finished comes after the unfinished work on the To-dos page (#10922).
  const entryKeys: AssistantTray[] = ["needs", "running", ...(entries.verify.length > 0 || tray === "verify" ? ["verify" as const] : []), ...(entries.parked.length > 0 || tray === "parked" ? ["parked" as const] : []), ...(entries.review.length > 0 || tray === "review" ? ["review" as const] : []), ...(entries.finished.length > 0 || tray === "finished" ? ["finished" as const] : [])];
  const entryButtons = useRef<Partial<Record<AssistantTray, HTMLButtonElement | null>>>({});
  // Esc closes the open tray from its entry, its header and its rows, and hands the focus back to the entry; it stops
  // there, never on to the window, where the chat's Esc would stop a working turn. Not while a menu or dialog is open
  // over it (theirs), and not from a field being typed in or a waiting card in the tray: a card's Esc goes back to the
  // composer (lib/card-keys.ts) and closing the tray under it would throw away an answer being written.
  const onTrayKey = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== "Escape" || !tray || e.defaultPrevented || e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229 || !e.currentTarget.contains(e.target as Node)) return;
    if ([...document.querySelectorAll("[role=dialog],[role=menu],[role=alertdialog]")].some((el) => !el.closest("[data-closing],[inert]"))) return;
    const target = e.target instanceof HTMLElement ? e.target : null;
    if (target && (target.isContentEditable || target.closest(`${EDITABLE}, [data-card-keys]`))) return;
    e.preventDefault();
    e.stopPropagation();
    const entry = entryButtons.current[tray];
    setTray(null);
    entry?.focus();
  };
  const trayPanel = tray && (
    <Suspense fallback={<Loading />}>
      <LazyAssistantTray tray={tray} id={trayId} label={tray === "verify" && criterionReview ? labels.needs : labels[tray]} expanded={expanded}
        toggleExpanded={() => setExpanded((value) => !value)} openBoard={() => setBoard(true)} close={() => setTray(null)}
        conversation={conversation} entries={entries} waiting={waiting} directWaiting={directWaiting}
        needsCount={counts.needs} ownAsks={direct?.ownAsks ?? countedOwnAsks} openRows={openRows} toggleRow={toggleRow}
        openOwn={openOwn} showShelved={showShelved} toggleShelved={() => setShowShelved((value) => !value)} />
    </Suspense>
  );
  const capsules = (
    <>
      {stackedAsks.length > 0 && (
        <button type="button" data-next-own-ask onClick={openNextOwn} className={cx(DOCK_CAPSULE, "gap-2 bg-field font-medium text-ink hover:bg-hover")}>
          <span className="whitespace-nowrap">{t("assistant-tasks.next_unanswered")}</span>
          <span className="tabular-nums text-ink-2">{stackedAsks.length}</span>
        </button>
      )}
      {entryKeys.map((key) => {
        const open = tray === key;
        // An empty entry is drawn quiet (grey), Needs you and In progress alike, and still opens its "nothing here" line.
        const quiet = !counts[key];
        return (
          <button
            key={key}
            ref={(el) => void (entryButtons.current[key] = el)}
            type="button"
            data-tray-entry={key}
            aria-expanded={open}
            aria-controls={open ? trayId : undefined}
            onClick={() => setTray(open ? null : key)}
            // what waits on you stands out while anything does: the neutral raised surface, never a status tint
            className={cx(DOCK_CAPSULE, "gap-2 font-medium", open ? "bg-ink text-surface" : quiet ? "bg-field text-ink-3 hover:bg-hover" : key === "needs" ? "bg-surface text-ink shadow-hairline hover:bg-hover" : key === "verify" || key === "review" || key === "parked" || key === "finished" ? "bg-field text-ink-2 hover:bg-hover" : "bg-field text-ink hover:bg-hover")}
          >
            {/* In progress is the sidebar's Working mark (shape and color), so the same state reads the same in both */}
            {key === "running" && !quiet && !open ? <StatusMark state="working" size="sm" label={false} /> : <span aria-hidden className={cx("size-2 shrink-0 rounded-full", quiet ? "bg-ink-3" : TRAY_DOT[key])} />}
            <span>{labels[key]}</span>
            {counts[key] > 0 && <span className={cx("tabular-nums", !open && "text-ink-2")}>{counts[key]}</span>}
          </button>
        );
      })}
    </>
  );
  const boardNode = board && <Suspense fallback={null}><TaskBoard open conversation={conversation} onClose={() => setBoard(false)} /></Suspense>;
  if (inCall) {
    if (!hasDecisions) return null;
    return (
      <Suspense fallback={<div className="flex h-11 shrink-0 items-center justify-center"><Loading /></div>}>
        <LazyDecisionDock turnAsks={turnAsks} taskDecisions={taskDecisions} focusDecision={focusDecision} clearTray={clearTray} decisionId={decisionId}
          turnItems={turnItems} conversation={conversation} openDecisionSource={openDecisionSource} inCall
          sourceOpen={sourceOpen} trayOpen={Boolean(tray)} capsule={DOCK_CAPSULE} revealRef={revealDecision} />
      </Suspense>
    );
  }
  return (
    // shrinks with the dock (ChatView's DOCK_MAX): an open tray or decision pager gives up its height and scrolls
    // inside, instead of standing taller than the dock and leaving its bottom (a card's answer row) and the entries
    // under the composer; closed it is the capsules alone, which never give way to the cards over them (#10347, #11794)
    <div ref={bar} className={cx("flex min-h-0 flex-col gap-2", !tray && !(hasDecisions && pagerShown) ? "shrink-0" : "shrink")} data-assistant-actionbar onKeyDownCapture={onTrayKey}>
      {hasDecisions && (
        <Suspense fallback={null}>
          <LazyDecisionDock turnAsks={turnAsks} taskDecisions={taskDecisions} focusDecision={focusDecision} clearTray={clearTray} decisionId={decisionId}
            turnItems={turnItems} conversation={conversation} openDecisionSource={openDecisionSource} inCall={false}
            sourceOpen={sourceOpen} trayOpen={Boolean(tray)} capsule={DOCK_CAPSULE} revealRef={revealDecision}
            entrySlot={entrySlot} onShownChange={setPagerShown} decisionScroll={decisionScroll} />
        </Suspense>
      )}
      {trayPanel}
      {/* The entries are the dock's old "All" / task capsules (DOCK_CAPSULE), content-wide at the leading edge; the
          open tray is the selected capsule. The scroller pads by the focus ring's width and takes it back, as the
          dock's did, so a large font scrolls sideways instead of clipping the ring. */}
      <div className="flex shrink-0 items-center gap-2">
        <div className="scrollbar-none -my-1 flex min-w-0 flex-1 items-center gap-2 overflow-x-auto py-1">
          <span ref={setEntrySlot} className="contents" />
          {capsules}
        </div>
        {jump}
      </div>
      {boardNode}
    </div>
  );
});

/** "Talking to "xx"" while the next message goes straight to a task; × gives it back to Persona. */
export const RouteChip = memo(function RouteChip({ conversation }: { conversation: string }) {
  const route = useFeed((s) => s.routes[conversation]);
  const todoId = routeTodoId(route);
  const todo = useTodo(todoId);
  if (!todo) return null;
  return (
    <div className="flex flex-col items-start gap-1">
      <span title={typeof route === "object" ? t("todos.ask_chat_hint") : undefined} className="inline-flex h-7 max-w-full items-center gap-1.5 rounded-full bg-accent-tint pl-3 pr-1 text-[12.5px] font-semibold text-accent">
        <Icon name="send" size={12} />
        <span className="min-w-0 truncate">{t(typeof route === "object" ? "todos.ask_chat_route" : "assistant-tasks.say_to", { title: todo.title })}</span>
        <button type="button" aria-label={t("assistant-tasks.give_back")} onClick={() => setRoute(conversation, null)} className="flex size-5 items-center justify-center rounded-full hover:bg-hover">
          <Icon name="x" size={11} />
        </button>
      </span>
      {typeof route === "object" && <span className="text-xs text-ink-2">{t("todos.ask_chat_hint")}</span>}
    </div>
  );
});

export function DayLine({ date }: { date: Date }) {
  return <div className="py-1 text-center text-label text-ink-3">{dayLabel(date)}</div>;
}

export { TaskMark, place };
