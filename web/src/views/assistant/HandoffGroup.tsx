// Collapsible summary card and consecutive-run batching for multi-task hand-offs (#17766).
// Loaded with task feed entries, keeping the grouping and its copy off the cold first screen.
import { Fragment, memo, useContext, useId, useMemo, useState } from "react";
import { field, itemPlan, useFeed, type FeedItem, type TaskPlan } from "../../lib/feed";
import { interruption, isSupersededFailedStart, todoStatus } from "../../lib/todos";
import { supersededFailedStarts, supersededFailedStartTargets, type SupersededTarget } from "../../lib/todo-triage";
import { stateOf } from "../../lib/format";
import { stateCount } from "../../lib/state-labels";
import { taskPlacementWait } from "../../lib/start-retry";
import { taskSessionLookup, useStore, type State } from "../../lib/store";
import { useStoreRows } from "../../lib/store-rows";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import {
  feedWake,
  HANDOFF_COLLAPSE_MIN,
  HandoffCard,
  HandoffGroupStateContext,
  isMainHandover,
  planTaskTodo,
  sessionIn,
  TASK_LINE_SLACK_MS,
  taskHandoffs,
  type Handoff,
} from "./Handoff";

/** Maximum urgent attention cards surfaced directly beneath a collapsed summary bar. */
export const HANDOFF_MAX_SURFACED = 2;

/** Live summary bucket of a single hand-off card, mirroring HandoffCard's own precedence. */
export type HandoffBucket = "failed" | "interrupted" | "needs_you" | "starting" | "working" | "done" | "covered";

export function handoffLiveBucket(h: Handoff, s: State, superseded?: ReadonlySet<string>): HandoffBucket {
  if (h.mid && h.sid) {
    const session = sessionIn(s, h.mid, h.sid);
    const closed = Boolean(h.todo && s.todos.find((x) => x.id === h.todo)?.done_at);
    if (!closed && interruption(session)) return "interrupted";
    if (!session) return closed ? "done" : "starting";
    const phase = stateOf(session);
    if (phase === "needs_you") return "needs_you";
    if (phase === "error") return "failed";
    if (phase === "working") return "working";
    return "done";
  }
  if (h.covered) return "covered";
  const todoItem = h.todo ? s.todos.find((x) => x.id === h.todo) : undefined;
  if (todoItem && isSupersededFailedStart(todoItem)) return "covered";
  if (h.failure) {
    if (h.todo && (superseded ?? supersededFailedStarts(s.todos, Date.now())).has(h.todo)) return "covered";
    return "failed";
  }
  if (h.ended) return "done";
  if (todoItem?.done_at) return "done";
  return "starting";
}

export interface HandoffSummarySegment {
  bucket: HandoffBucket;
  count: number;
  label: string;
  tone: "danger" | "attention" | "muted";
}

const BUCKET_ORDER: readonly HandoffBucket[] = ["failed", "interrupted", "needs_you", "starting", "working", "done", "covered"];

function summarySegment(bucket: HandoffBucket, count: number): HandoffSummarySegment {
  switch (bucket) {
    case "failed":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_failed", { count }), tone: "danger" };
    case "interrupted":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_interrupted", { count }), tone: "danger" };
    case "needs_you":
      return { bucket, count, label: stateCount("needs_you", count), tone: "attention" };
    case "starting":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_starting", { count }), tone: "muted" };
    case "working":
      return { bucket, count, label: stateCount("working", count), tone: "muted" };
    case "done":
      return { bucket, count, label: stateCount("done", count), tone: "muted" };
    case "covered":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_covered", { count }), tone: "muted" };
  }
}

/** Ordered non-zero live status breakdown segments for a collapsed hand-off group, urgent states first. */
export function handoffStatusSummary(buckets: readonly HandoffBucket[]): HandoffSummarySegment[] {
  const counts: Record<HandoffBucket, number> = { failed: 0, interrupted: 0, needs_you: 0, starting: 0, working: 0, done: 0, covered: 0 };
  for (const b of buckets) counts[b]++;
  const out: HandoffSummarySegment[] = [];
  for (const bucket of BUCKET_ORDER) {
    if (counts[bucket] > 0) out.push(summarySegment(bucket, counts[bucket]));
  }
  return out;
}

/** Up to HANDOFF_MAX_SURFACED urgent cards (failed / interrupted / needs_you) to keep visible while collapsed, with
 *  failures and interruptions prioritized ahead of needs_you and relative order preserved within each tier. */
export function surfacedAttentionHandoffs(handoffs: readonly Handoff[], buckets: readonly HandoffBucket[], max = HANDOFF_MAX_SURFACED): Handoff[] {
  const critical: Handoff[] = [];
  const waiting: Handoff[] = [];
  for (let i = 0; i < handoffs.length; i++) {
    const b = buckets[i];
    if (b === "failed" || b === "interrupted") critical.push(handoffs[i]!);
    else if (b === "needs_you") waiting.push(handoffs[i]!);
  }
  return [...critical, ...waiting].slice(0, max);
}

function HandoffGroup({ handoffs, groupKey, carriedOver }: { handoffs: Handoff[]; groupKey: string; carriedOver?: boolean }) {
  const groupState = useContext(HandoffGroupStateContext);
  const [expanded, setExpanded] = useState(() => groupState?.get(groupKey) ?? false);
  const listId = useId();
  // Primitive string selector so unrelated store pushes never re-render the summary group.
  const bucketKey = useStore((s) => {
    if (carriedOver) return "";
    const needSup = handoffs.some((h) => !h.covered && Boolean(h.failure) && Boolean(h.todo));
    const sup = needSup ? supersededFailedStarts(s.todos, Date.now()) : undefined;
    return handoffs.map((h) => handoffLiveBucket(h, s, sup)).join(",");
  });
  const buckets = bucketKey ? (bucketKey.split(",") as HandoffBucket[]) : [];
  const segments = handoffStatusSummary(buckets);
  const dispatchedCount = handoffs.filter((h) => !h.planSkipped).length;
  const showSummary = !carriedOver && (dispatchedCount > 0 || segments.length > 1 || segments[0]?.bucket !== "covered");
  const surfaced = expanded ? [] : surfacedAttentionHandoffs(handoffs, buckets);
  const toggle = () => {
    setExpanded((prev) => {
      const next = !prev;
      groupState?.set(groupKey, next);
      return next;
    });
  };
  return (
    // one card: the summary as its head, the hand-offs as its rows (no card inside a card, the owner 2026-12-04)
    <div data-handoff-cards={handoffs.length} data-handoff-group={expanded ? "expanded" : "collapsed"} className="w-full min-w-0 overflow-hidden rounded-card bg-surface shadow-card">
      <button
        type="button"
        data-handoff-group-toggle
        aria-expanded={expanded}
        aria-controls={expanded ? listId : undefined}
        onClick={toggle}
        className="group flex w-full min-w-0 items-center gap-3 px-3.5 py-3 text-left transition-colors hover:bg-hover focus-visible:outline-none focus-visible:bg-hover"
      >
        {!carriedOver && (
          <span className="flex size-7 shrink-0 items-center justify-center rounded-control bg-field text-ink-2">
            <Icon name="layers" size={15} stroke={2} />
          </span>
        )}
        <span className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span className="min-w-0 truncate text-sm leading-5 font-semibold text-ink tabular-nums">
            {carriedOver
              ? t("assistant-tasks.carried_over_tasks", { count: handoffs.length })
              : dispatchedCount > 0
                ? t("assistant-tasks.multi_handoff_title", { count: dispatchedCount })
                : t("assistant-tasks.multi_handoff_covered", { count: handoffs.length })}
          </span>
          {/* tabular figures: a proportional 1 is half a 2's width, so "1 个" read as unspaced beside "2 个" */}
          {showSummary && (
            <span data-handoff-group-summary className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs leading-4 tabular-nums">
              {segments.map((seg, i) => (
                <Fragment key={seg.bucket}>
                  {i > 0 && <span aria-hidden className="text-ink-3">·</span>}
                  <span
                    data-handoff-summary-state={seg.bucket}
                    className={cx(
                      "whitespace-nowrap",
                      seg.tone === "danger" ? "font-medium text-red" : seg.tone === "attention" ? "font-medium text-status-needs-ink" : "text-ink-2",
                    )}
                  >
                    {seg.label}
                  </span>
                </Fragment>
              ))}
            </span>
          )}
        </span>
        {/* Show all / Collapse: said to assistive technology, drawn as the chevron alone */}
        <span className="sr-only">{expanded ? t("chat-interactions.collapse") : t("assistant-tasks.multi_handoff_expand")}</span>
        <Icon name="chevron" size={14} stroke={2.2} className={cx("shrink-0 text-ink-3 transition-transform duration-200 group-hover:text-ink", expanded && "rotate-180")} />
      </button>
      {expanded ? (
        <div id={listId} data-handoff-group-list className="divide-y divide-line border-t border-line">
          {handoffs.map((h) => <HandoffCard key={h.key} handoff={h} carriedOver={carriedOver} row />)}
        </div>
      ) : surfaced.length > 0 ? (
        <div data-handoff-surfaced className="divide-y divide-line border-t border-line">
          {surfaced.map((h) => <HandoffCard key={h.key} handoff={h} row />)}
        </div>
      ) : null}
    </div>
  );
}

function planHandoffs(plan: TaskPlan, plans: Record<string, TaskPlan>, state: State, since?: string, supersededTargets?: ReadonlyMap<string, SupersededTarget>): Handoff[] {
  const targets = supersededTargets ?? supersededFailedStartTargets(state.todos, Date.now());
  return plan.tasks.flatMap((task, i) => {
    if (task.covered_by) {
      const targetId = String(task.covered_by.todo_id ?? "").trim() || undefined;
      const targetTitle = task.covered_by.todo_title?.trim()
        || (targetId ? state.todos.find((todo) => todo.id === targetId)?.title?.trim() : undefined)
        || undefined;
      return [{
        key: `${plan.id}/${i}`,
        title: task.title,
        wake: task.continues ? "continuation" : "created",
        covered: true,
        planSkipped: true,
        coveredTodoId: targetId,
        coveredTodoTitle: targetTitle,
      }];
    }
    if (task.skipped) {
      return [{
        key: `${plan.id}/${i}`,
        title: task.title,
        wake: task.continues ? "continuation" : "created",
        covered: true,
        skipped: true,
        planSkipped: true,
      }];
    }
    const id = planTaskTodo(plan, i, state.todos);
    const todo = id ? state.todos.find((x) => x.id === id) : undefined;
    const superseded = Boolean(id && !task.todo_id && Object.values(plans).some((p) => p.id !== plan.id && p.tasks.some((x) => x.todo_id === id)));
    const coveredBy = todo ? targets.get(todo.id) : undefined;
    return taskHandoffs(todo, {
      key: `${plan.id}/${i}`, title: task.title, error: task.error, todoId: id, superseded,
      coveredBy,
      placementWait: taskPlacementWait(task), quotaNote: task.dispatch?.quota_note,
    }, task.continues ? "continuation" : "started", plans, state.todosLoaded, since);
  });
}

export function PlanHandoffs({ plan, since, groupKey }: { plan: TaskPlan; since?: string; groupKey: string }) {
  const plans = useFeed((s) => s.plans);
  const handoffs = useStoreRows((state) => planHandoffs(plan, plans, state, since));
  return <HandoffCards handoffs={handoffs} groupKey={groupKey} />;
}

function HandoffCards({ handoffs, groupKey, carriedOver }: { handoffs: Handoff[]; groupKey: string; carriedOver?: boolean }) {
  if (handoffs.length === 0) return null;
  if (carriedOver || handoffs.length >= HANDOFF_COLLAPSE_MIN) {
    return <HandoffGroup handoffs={handoffs} groupKey={groupKey} carriedOver={carriedOver} />;
  }
  return (
    <div data-handoff-cards={handoffs.length} className="flex w-full min-w-0 flex-col gap-2">
      {handoffs.map((h) => <HandoffCard key={h.key} handoff={h} />)}
    </div>
  );
}

function FeedHandoffsBatch({ groupKey, items, plans }: { groupKey: string; items: readonly FeedItem[]; plans: Record<string, TaskPlan> }) {
  const carriedOver = Boolean(items[0] && isMainHandover(items[0]));
  const handoffs = useStoreRows((s) => {
    const seen = new Set<string>();
    const out: Handoff[] = [];
    const lookup = carriedOver ? taskSessionLookup(s) : undefined;
    const supersededTargets = carriedOver ? undefined : supersededFailedStartTargets(s.todos, Date.now());
    for (const item of items) {
      if (carriedOver) {
        const id = item.ref;
        if (!id || seen.has(id)) continue;
        seen.add(id);
        const todo = s.todos.find((x) => x.id === id);
        out.push({
          key: id, todo: todo?.id, title: todo?.title ?? "", wake: "active",
          taskStatus: todo && todoStatus(todo, lookup), ended: !todo && s.todosLoaded,
        });
        continue;
      }
      if (item.kind === "plan") {
        const plan = (item.ref ? plans[item.ref] : undefined) ?? itemPlan(item);
        if (!plan || plan.state !== "started") continue;
        for (const h of planHandoffs(plan, plans, s, item.at, supersededTargets)) {
          const key = seen.has(h.key) ? `${item.id}:${h.key}` : h.key;
          seen.add(key);
          out.push(key === h.key ? h : { ...h, key });
        }
      } else if (item.kind === "task" && item.ref) {
        const planned = Object.values(plans).some((p) => p.conversation === item.conversation && p.tasks.some((task) => task.todo_id === item.ref));
        if (planned) continue;
        const wake = feedWake(field(item, "wake"));
        const todo = s.todos.find((x) => x.id === item.ref);
        for (const h of taskHandoffs(todo, { key: item.id, title: "", todoId: item.ref, coveredBy: todo ? supersededTargets?.get(todo.id) : undefined }, wake, plans, s.todosLoaded, item.at, TASK_LINE_SLACK_MS)) {
          const key = seen.has(h.key) ? `${item.id}:${h.key}` : h.key;
          seen.add(key);
          out.push(key === h.key ? h : { ...h, key });
        }
      }
    }
    return out;
  });
  const first = items[0];
  const key = carriedOver && first ? `handover:${first.conversation}:${first.at}` : groupKey;
  return <HandoffCards handoffs={handoffs} groupKey={key} carriedOver={carriedOver} />;
}

/** Renders a contiguous run of `plan` / `task` feed items, splitting around any non-started plan (open or dismissed)
 *  while combining adjacent started-plan and standalone task hand-offs into one collapsible HandoffCards group. */
export const HandoffFeedRun = memo(function HandoffFeedRun({
  items,
  renderOther,
}: {
  items: readonly FeedItem[];
  renderOther?: (item: FeedItem) => React.ReactNode;
}) {
  const plans = useFeed((s) => s.plans);
  const segments = useMemo(() => {
    const out: ({ kind: "other"; item: FeedItem } | { kind: "handoffs"; key: string; items: FeedItem[] })[] = [];
    let batch: FeedItem[] = [];
    const flush = () => {
      if (batch.length > 0) {
        out.push({ kind: "handoffs", key: batch[0]!.id, items: batch });
        batch = [];
      }
    };
    for (const item of items) {
      if (batch.length && isMainHandover(batch[0]!) !== isMainHandover(item)) flush();
      if (item.kind === "plan") {
        const shown = (item.ref ? plans[item.ref] : undefined) ?? itemPlan(item);
        if (!shown) continue;
        if (shown.state !== "started") {
          flush();
          out.push({ kind: "other", item });
        } else {
          batch.push(item);
        }
      } else if (item.kind === "task") {
        batch.push(item);
      }
    }
    flush();
    return out;
  }, [items, plans]);

  return (
    <>
      {segments.map((seg) =>
        seg.kind === "other"
          ? <Fragment key={seg.item.id}>{renderOther?.(seg.item)}</Fragment>
          : <FeedHandoffsBatch key={seg.key} groupKey={seg.key} items={seg.items} plans={plans} />,
      )}
    </>
  );
});
