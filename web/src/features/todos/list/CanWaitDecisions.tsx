import { useId, useRef, useState, type ReactNode } from "react";
import { t } from "../../../i18n";
import { acceptBrief } from "../../../lib/accept-brief";
import { recordedRefusal } from "../../../lib/answer-taken";
import { credentialOwner } from "../../../lib/api";
import { defaultManager } from "../../../lib/manager-choice";
import { getState, refreshTodos } from "../../../lib/store";
import { activeDecisionLater, askOptions, openAsk, type Todo } from "../../../lib/todos";
import { useFolded } from "../../../lib/use-folded";
import { Button, toast } from "../../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../../ui/DisclosureSection";
import { useTodoSearchFold } from "./useTodoSearchFold";

/** Group the hub's low-urgency decisions inside Needs you. Other kinds of waits keep their existing place. */
export function isCanWaitDecision(todo: Todo): boolean {
  const view = todo.view;
  return view?.can_wait === true && view.phase === "needs_you" && view.reason === "can_wait" &&
    (view.section === "needs_you" || view.section === "can_wait") && !activeDecisionLater(todo);
}

interface Recommendation {
  id: string;
  manager: string;
  round: string;
  option: string;
}

function recommendationFor(todo: Todo): Recommendation | undefined {
  const ask = openAsk(todo);
  if (!isCanWaitDecision(todo) || !ask || todo.done_at || todo.cancelled_at || todo.decision_review?.dismissal_id ||
    ask.delivery || ask.response || ask.questions?.length || ask.resume_terminal || ask.terminal_option ||
    ask.follow_up_preview || ask.why_owner === "irreversible" || ask.why_owner === "visible_to_others" ||
    (ask.risk && ask.risk !== "safe")) return;

  // An older or conflicting projection gives us no positive indication that this round can be answered in place.
  const projected = todo.view?.asks?.find((item) => item.home === "todo" && item.kind === "decision" && item.round === ask.asked_at);
  const option = ask.recommend?.trim();
  if (!projected?.can_wait || projected.risk !== "safe" || projected.delivery || !option ||
    projected.recommend !== option || askOptions(ask).filter((entry) => entry.label === option).length !== 1) return;

  return { id: todo.id, manager: todo.manager || defaultManager(), round: ask.asked_at, option };
}

function keyOf(answer: Recommendation): string {
  return JSON.stringify([answer.manager, answer.id, answer.round, answer.option]);
}

interface BatchResult {
  total: number;
  processed: number;
  saved: number;
  skipped: number;
  refused: number;
  failed: Recommendation[];
}

export function CanWaitRecommendations({ todos }: { todos: readonly Todo[] }) {
  const [running, setRunning] = useState<"confirm" | "retry">();
  const [result, setResult] = useState<BatchResult>();
  const [settled, setSettled] = useState(() => new Set<string>());
  const inFlight = useRef(false);
  const retryKeys = new Set(result?.failed.map(keyOf));
  const recommendations = todos.map(recommendationFor);
  const candidates = recommendations.filter((answer): answer is Recommendation => !!answer && !settled.has(keyOf(answer)));
  const fresh = candidates.filter((answer) => !retryKeys.has(keyOf(answer)));
  const retry = candidates.filter((answer) => retryKeys.has(keyOf(answer)));
  const manualReview = recommendations.some((answer) => !answer);

  const run = async (choices: readonly Recommendation[], action: "confirm" | "retry") => {
    if (inFlight.current || !choices.length) return;
    inFlight.current = true;
    const owner = credentialOwner();
    const next: BatchResult = { total: choices.length, processed: 0, saved: 0, skipped: 0, refused: 0, failed: [] };
    const answered = new Set(settled);
    setRunning(action);
    setResult({ ...next });
    try {
      for (const choice of choices) {
        if (owner !== credentialOwner()) return;
        const key = keyOf(choice);
        const latest = getState().todos.find((todo) => todo.id === choice.id && (todo.manager || defaultManager()) === choice.manager);
        const current = latest && recommendationFor(latest);
        if (!current || keyOf(current) !== key || answered.has(key)) {
          next.skipped++;
        } else {
          try {
            const answer = await acceptBrief(choice.id, choice.round, { option: choice.option }, choice.manager);
            answered.add(key);
            if (answer === "handled") next.skipped++;
            else next.saved++;
          } catch (error) {
            if (recordedRefusal(error)) {
              answered.add(key);
              next.refused++;
            } else {
              next.failed.push(choice);
            }
          }
        }
        if (owner !== credentialOwner()) return;
        next.processed++;
        setSettled(new Set(answered));
        setResult({ ...next, failed: [...next.failed] });
      }

      // A list refresh can remove the entire group. Use the shared notice for that final acknowledgement.
      if (next.saved === todos.length && next.saved === next.total) {
        toast(t("todos.can_wait_saved", { count: next.saved, total: next.total }), "ok");
      }
      void refreshTodos();
    } finally {
      inFlight.current = false;
      setRunning(undefined);
    }
  };

  const showConfirm = fresh.length > 0 || running === "confirm";
  const showRetry = retry.length > 0 || running === "retry";
  if (!showConfirm && !showRetry && !manualReview && !result) return null;

  return (
    <div className="flex min-w-0 flex-col gap-1.5 px-2.5 pb-2">
      {(showConfirm || showRetry) && (
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          {showConfirm && (
            <Button tone="primary" testId="can-wait-confirm" disabled={Boolean(running)} busy={running === "confirm"}
              className="min-h-11 max-w-full whitespace-normal! py-1.5" onClick={() => void run(fresh, "confirm")}>
              {t("todos.can_wait_confirm", { count: running === "confirm" ? result?.total ?? 0 : fresh.length })}
            </Button>
          )}
          {showRetry && (
            <Button tone="secondary" testId="can-wait-retry" disabled={Boolean(running)} busy={running === "retry"}
              className="min-h-11 max-w-full whitespace-normal! py-1.5" onClick={() => void run(retry, "retry")}>
              {t("todos.can_wait_retry")}
            </Button>
          )}
        </div>
      )}
      <div role="status" className="space-y-1 text-label text-ink-2 empty:sr-only">
        {result && (running ? (
          <p>{t("todos.can_wait_progress", { done: result.processed, total: result.total })}</p>
        ) : (
          <>
            <p>{t("todos.can_wait_saved", { count: result.saved, total: result.total })}</p>
            {result.failed.length > 0 && <p>{t("todos.can_wait_failed", { count: result.failed.length })}</p>}
            {result.skipped > 0 && <p>{t("todos.can_wait_changed", { count: result.skipped })}</p>}
            {result.refused > 0 && <p>{t("todos.can_wait_refused", { count: result.refused })}</p>}
          </>
        ))}
      </div>
      {manualReview && <p className="text-label text-ink-2">{t("todos.can_wait_review_each")}</p>}
    </div>
  );
}

export function CanWaitGroup({ todos, forceOpen, selectedId, batchActions, children }: {
  todos: readonly Todo[];
  forceOpen?: boolean;
  selectedId?: string;
  batchActions: boolean;
  children: ReactNode;
}) {
  const bodyId = useId();
  const holds = todos.some((todo) => todo.id === selectedId) ? selectedId : undefined;
  const [storedFolded, toggleStored] = useFolded("todos-needs-you:can-wait", true, { holds });
  const [folded, toggle] = useTodoSearchFold(storedFolded, toggleStored, forceOpen);
  return (
    <div data-testid="todos-can-wait" className="mt-1 rounded-control bg-field">
      <DisclosureHeader open={!folded} onToggle={toggle} controls={bodyId}
        className="flex min-h-11 w-full min-w-0 items-center gap-2 rounded-control px-2.5 py-1.5 text-label font-semibold text-ink-2 hover:bg-hover">
        <span className="min-w-0 flex-1">{t("todos.section_can_wait")}</span>
        <span className="tabular-nums">{todos.length}</span>
      </DisclosureHeader>
      <DisclosureBody open={!folded} id={bodyId} className="flex min-w-0 flex-col gap-1 px-1 pb-1">
        {batchActions && <CanWaitRecommendations todos={todos} />}
        {!folded && children}
      </DisclosureBody>
    </div>
  );
}
