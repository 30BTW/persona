import { useEffect, useId, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { refresh, refreshTodos } from "../../../lib/store";
import { dayKey, parseDayKey } from "../../../lib/todo-calendar";
import type { Todo, TodoDecision, TodoPatch } from "../../../lib/todos";
import { addTodoDecision, reportConcern } from "../../tasks/todo-history";
import { Button, cx, Dialog, toast } from "../../../ui/atoms";
import { dueOn, duePatch } from "../../../views/todo-row-menu";

import { submitOnModEnter } from "./submit-on-mod-enter";

export function ReportConcernDialog({ todo, onClose }: { todo: Todo; onClose: () => void }) {
  const [report, setReport] = useState("");
  const [busy, setBusy] = useState(false);
  const fieldId = useId();
  const hintId = useId();
  const canSubmit = report.trim().length > 0 && !busy;
  const close = () => { if (!busy) onClose(); };

  const submit = async (e: React.FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!canSubmit) return;
    setBusy(true);
    try {
      await reportConcern(todo.id, report);
      await refreshTodos();
      await refresh();
      onClose();
      toast(t("todos.report_concern_success"), "ok");
    } catch (err) {
      toast(t("todos.action_failed", { error: errorText(err) }), "error");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open onClose={close} title={t("todos.report_concern_title")}>
      <form onSubmit={submit} onKeyDown={submitOnModEnter} className="flex flex-col gap-3.5">
        <p id={hintId} className="wrap-break-word text-meta text-ink-3">{t("todos.report_concern_hint", { title: todo.title })}</p>
        <div>
          <label htmlFor={fieldId} className="mb-1 block text-label font-medium text-ink-2">{t("todos.report_concern_label")}</label>
          <textarea
            id={fieldId}
            aria-describedby={hintId}
            rows={3}
            required
            autoFocus
            readOnly={busy}
            value={report}
            onChange={(e) => setReport(e.target.value)}
            placeholder={t("todos.report_concern_placeholder")}
            className="w-full resize-y rounded-control border border-line bg-canvas px-3 py-1.5 text-meta text-ink outline-none focus:border-accent"
          />
        </div>
        <div className="mt-2 flex flex-wrap justify-end gap-2">
          <Button tone="secondary" disabled={busy} onClick={close}>{t("common.cancel")}</Button>
          <Button tone="accent" type="submit" disabled={!canSubmit} busy={busy}>{t("todos.report_concern_submit")}</Button>
        </div>
      </form>
    </Dialog>
  );
}

export function DecisionDialog({
  open,
  todoId,
  supersedes,
  onClose,
  onSaved,
}: {
  open: boolean;
  todoId: string;
  supersedes?: TodoDecision;
  onClose: () => void;
  onSaved: () => Promise<void>;
}) {
  const [question, setQuestion] = useState("");
  const [choice, setChoice] = useState("");
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (open) {
      setQuestion(supersedes?.question ?? "");
      setChoice("");
      setReason("");
    }
  }, [open, supersedes]);

  const submit = async (e?: React.FormEvent) => {
    e?.preventDefault();
    if (!question.trim() || !choice.trim() || busy) return;
    setBusy(true);
    try {
      await addTodoDecision(todoId, { question, choice, reason, supersedes_id: supersedes?.id });
      await onSaved();
      toast(supersedes ? t("todos.superseded_toast") : t("todos.recorded"), "ok");
      onClose();
    } catch (err) {
      toast(t("todos.save_failed", { error: errorText(err) }), "error");
    } finally {
      setBusy(false);
    }
  };

  const field = "w-full rounded-control border border-line bg-canvas px-3 py-1.5 text-[13.5px] text-ink outline-none focus:border-accent";
  return (
    <Dialog open={open} onClose={onClose} title={supersedes ? t("todos.supersede") : t("todos.decision_title")}>
      <form onSubmit={submit} onKeyDown={submitOnModEnter} className="flex flex-col gap-3.5">
        {supersedes && (
          <p className="text-[12.5px] leading-[1.6] text-ink-3">
            {t("todos.supersede_hint", { choice: supersedes.choice })}
          </p>
        )}
        <div>
          <label htmlFor="decision-question" className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.question")}</label>
          <input id="decision-question" type="text" required autoFocus={!supersedes} value={question}
            onChange={(e) => setQuestion(e.target.value)} placeholder={t("todos.question_placeholder")} className={field} />
        </div>
        <div>
          <label htmlFor="decision-choice" className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.choice")}</label>
          <input id="decision-choice" type="text" required autoFocus={Boolean(supersedes)} value={choice}
            onChange={(e) => setChoice(e.target.value)} placeholder={t("todos.choice_placeholder")} className={field} />
        </div>
        <div>
          <label htmlFor="decision-reason" className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.reason_optional")}</label>
          <textarea id="decision-reason" rows={2} value={reason} onChange={(e) => setReason(e.target.value)}
            placeholder={t("todos.reason_placeholder")} className={cx(field, "resize-y text-[13px]")} />
        </div>
        <div className="mt-2 flex justify-end gap-2">
          <Button tone="secondary" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button tone="accent" type="submit" disabled={!question.trim() || !choice.trim() || busy} busy={busy}>
            {supersedes ? t("todos.supersede") : t("todos.record")}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

/** A row menu's Due date › Pick a date… (#4429): any day, starting from the one it is due on (else today). A to-do due
 *  at a time keeps the time (`duePatch`). It stays open, with the toast, when the save fails. */
export function TodoDueDialog({ todo, onClose, onSave }: { todo: Todo; onClose: () => void; onSave: (patch: TodoPatch) => Promise<boolean> }) {
  const [day, setDay] = useState(() => dayKey(dueOn(todo) ?? Date.now()));
  const [busy, setBusy] = useState(false);
  const picked = parseDayKey(day);
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (picked === undefined || busy) return;
    setBusy(true);
    if (await onSave(duePatch(todo, picked))) onClose();
    else setBusy(false);
  };
  return (
    <Dialog open onClose={onClose} title={t("todos-menu.due")}>
      <form onSubmit={submit} className="flex flex-col gap-3.5">
        <div>
          <label htmlFor="todo-due-pick" className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.due_label")}</label>
          <input
            id="todo-due-pick"
            type="date"
            required
            autoFocus
            data-testid="todo-due-pick"
            value={day}
            onChange={(e) => setDay(e.target.value)}
            className="rounded-control border border-line bg-canvas px-2.5 py-1.5 text-[13px] text-ink outline-none focus:border-accent"
          />
        </div>
        <div className="mt-2 flex justify-end gap-2">
          <Button tone="secondary" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button tone="accent" type="submit" disabled={picked === undefined || busy} busy={busy}>
            {t("common.save")}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
