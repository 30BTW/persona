import { useEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { Button, Spinner } from "../../../ui/atoms";
import { TodoTraceFlowSection } from "../traceflow";
import { fetchTodoJourney, type TodoJourney } from "./journey-client";
import { TodoJourneySummary } from "./TodoJourneySummary";
import { VisualCanvas } from "./VisualCanvas";

type State = { data: TodoJourney | null; loading: boolean; error: string; unsupported: boolean };

/** One lazy fetch feeds the authority-area strip, factual timeline and relationship graph. */
export function TodoJourneyView({ todoId, manager, updatedAt, personal, compact = false, hasAgentList = false }: {
  todoId: string;
  manager?: string;
  updatedAt?: string;
  personal: boolean;
  compact?: boolean;
  hasAgentList?: boolean;
}) {
  const [state, setState] = useState<State>({ data: null, loading: true, error: "", unsupported: false });
  const [retry, setRetry] = useState(0);
  const sequence = useRef(0);
  const selection = `${todoId}\u0000${manager ?? ""}`;
  const previous = useRef(selection);
  useEffect(() => {
    const own = ++sequence.current;
    if (previous.current !== selection) {
      previous.current = selection;
      setState({ data: null, loading: true, error: "", unsupported: false });
    } else {
      setState((current) => ({ ...current, loading: true, error: "" }));
    }
    const controller = new AbortController();
    void fetchTodoJourney(todoId, controller.signal, manager).then((data) => {
      if (sequence.current !== own || controller.signal.aborted) return;
      if (data === null) setState({ data: null, loading: false, error: "", unsupported: true });
      else setState({ data, loading: false, error: "", unsupported: false });
    }, (error: unknown) => {
      if (sequence.current !== own || controller.signal.aborted) return;
      setState((current) => ({ ...current, loading: false, error: errorText(error) }));
    });
    return () => {
      controller.abort();
      if (sequence.current === own) sequence.current++;
    };
  }, [todoId, manager, updatedAt, retry, selection]);
  if (state.unsupported) return null;
  if (!state.data) {
    if (state.loading) return <div data-testid="todo-journey-loading" role="status" className="mt-3 flex items-center gap-2 px-1 text-submeta text-ink-3"><Spinner size={11} />{t("todo-journey.loading")}</div>;
    return (
      <div data-testid="todo-journey-error" className="mt-3 flex items-center justify-between gap-2 rounded-control border border-line/60 px-2.5 py-1.5 text-submeta text-ink-3">
        <span role="alert" className="min-w-0 truncate">{t("todo-journey.load_failed", { error: state.error })}</span>
        <Button tone="quiet" size="sm" testId="todo-journey-retry" onClick={() => setRetry((value) => value + 1)} className="h-6 shrink-0 px-2 text-submeta">{t("todo-journey.retry")}</Button>
      </div>
    );
  }
  const journey = state.data;
  // Creation, reading the to-do and starting its own Agent are already shown in the detail.
  const compactEmpty = compact && !journey.adaptive_visual && !journey.freshness_signals?.length &&
    !journey.graph.nodes.some((node) => node.kind === "pr") &&
    !journey.events.some((event) => event.url || !["created", "seen", "run_started"].includes(event.code));
  const action = journey.next_action;
  const needsAction = action.target && action.target !== "plan" && action.action !== "closed";
  const listShowsAction = hasAgentList && action.action === "monitor_running";
  return (
    <>
      {!listShowsAction && (!compactEmpty || needsAction) && <TodoJourneySummary journey={journey} />}
      <VisualCanvas journey={journey} personal={personal} compactEmpty={compact ? compactEmpty : undefined}>
        <TodoTraceFlowSection graph={state.data.graph} todoId={journey.todo_id} manager={manager} />
      </VisualCanvas>
      {state.error && <p role="status" className="mt-1 text-submeta text-ink-3">{t("todo-journey.refresh_failed", { error: state.error })}</p>}
    </>
  );
}
