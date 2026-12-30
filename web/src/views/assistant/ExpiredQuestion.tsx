import { useMemo, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { canonicalAskRound } from "../../lib/ask-round";
import { writeQuestionCardDraft } from "../../lib/card-drafts";
import { acceptBrief } from "../../lib/feed";
import { recordedRefusal } from "../../lib/answer-taken";
import { openTask } from "../../lib/handoff";
import { refreshTodos } from "../../lib/store";
import type { Todo, TodoAsk } from "../../lib/todos";
import type { Interaction } from "../../lib/types";
import { Button, toast } from "../../ui/atoms";
import { QuestionCard } from "../chat/Interactions";

/** Reuse the original question form, but return answers through the to-do's late-decision path. */
export function ExpiredQuestion({
  todo, ask, rowKey, laterAction, onBusyChange,
}: {
  todo: Todo; ask: TodoAsk; rowKey?: string;
  /** The caller-owned Later control (its offer gate, busy state and persistence live in the caller). Rendered first in the shared action row; omitted when Later is not offered, leaving only Other. */
  laterAction?: ReactNode;
  /** Bridges the answer write's in-flight state so a caller-owned action stays disabled while the answer is being saved. */
  onBusyChange?: (busy: boolean) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [recordedRound, setRecordedRound] = useState<string | null>(null);
  const [handledRound, setHandledRound] = useState<string | null>(null);
  const setAnswerBusy = (next: boolean) => {
    setBusy(next);
    onBusyChange?.(next);
  };
  const canonicalRound = canonicalAskRound(ask.asked_at);
  const roundScope = `${todo.manager ?? ""}\0${todo.id}\0${canonicalRound}`;
  const recorded = recordedRound === roundScope;
  const handled = handledRound === roundScope;
  const ix: Interaction = useMemo(() => ({
    id: `${todo.id}:${ask.asked_at}`, manager: todo.manager, machine_id: "", session_id: "",
    kind: "question", tool_name: "ask_user", questions: ask.questions,
    created_at: ask.asked_at,
  }), [todo.id, todo.manager, ask.asked_at, ask.questions]);
  const todoAsk = useMemo(() => ({ todoId: todo.id, round: ask.asked_at }), [todo.id, ask.asked_at]);
  const answer = async (answers: Record<string, string>) => {
    setAnswerBusy(true);
    try {
      const result = await acceptBrief(todo.id, ask.asked_at, { answers }, todo.manager);
      void refreshTodos();
      if (result === "handled") {
        setHandledRound(roundScope);
        writeQuestionCardDraft(ix, undefined, todoAsk);
        toast(t("assistant-brief.handled"));
        return false;
      }
      setHandledRound(null);
      setRecordedRound(roundScope);
      return true;
    } catch (error) {
      if (recordedRefusal(error)) toast(t("assistant-brief.recorded_refused")); // kept; answering again sends it (#25289)
      else toast(t("assistant-decisionrow.failed", { error: errorText(error) }), "error");
      return false;
    } finally {
      setAnswerBusy(false);
    }
  };
  return <div data-needs-row={rowKey} data-expired-question className="flex min-w-0 flex-col gap-2">
    {recorded
      ? <p className="text-sm text-ink-2">{t("assistant-decisionrow.answer_recorded")}</p>
      : <QuestionCard ix={ix} canApprove onAnswer={answer} todoAsk={todoAsk} persistDraft={!handled} />}
    <div className="flex items-center gap-2">
      {laterAction}
      <Button className="min-h-11" disabled={busy} onClick={() => openTask(todo.id)}>{t("assistant-decisionrow.another")}</Button>
    </div>
  </div>;
}
