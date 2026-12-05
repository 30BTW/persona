import { useSyncExternalStore } from "react";
import { ExternalSourcesEntry } from "../../features/external-sources/ExternalSourcesEntry";
import { useTodoCompletion } from "../../features/todos/todo-actions";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { defaultManager } from "../../lib/manager-choice";
import { href } from "../../lib/router";
import { openMergePRs, triage, checksAsOpen } from "../../lib/todo-triage";
import { isOverdue, todoDueText, type Todo } from "../../lib/todos";
import { Button } from "../../ui/atoms";
import { Markdown } from "../../ui/Markdown";
import { TodoRepositoryBindings } from "../../ui/TaskRepositoryBindingsEditor";
import { prLink } from "../TodoStageBar";
import { ReviewChecklist } from "./ReviewChecklist";
import { TaskBriefPanel } from "./TaskBrief";
import { TaskWaitInfo } from "./TaskWaitInfo";
import { useTaskLookup } from "./Tasks";

export default function TaskPanelDetails({ todo, verification = false }: { todo: Todo; verification?: boolean }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const manager = todo.manager ?? defaultManager();
  const lookup = useTaskLookup();
  const placed = triage(todo, lookup, Date.now());
  const open = checksAsOpen(todo, placed.section);
  const toggleDone = useTodoCompletion(owner);
  const due = todoDueText(todo);
  const overdue = open && isOverdue(todo);
  const wait = todo.primary_wait ?? todo.wait;
  const legacyWait = wait == null && placed.section === "parked";
  const legacyPR = prLink(todo.pr_url);
  const notes = todo.notes ?? todo.notes_preview;

  return (
    <div className="min-w-0 space-y-3 p-4" data-testid="task-panel-details">
      {notes && (
        <section>
          <h3 className="text-meta font-semibold text-ink">{t("todos.notes_label")}</h3>
          <div className="mt-1 select-text [overflow-wrap:anywhere]"><Markdown text={notes} small readOnly /></div>
        </section>
      )}
      {due && <p className={overdue ? "text-meta text-red" : "text-meta text-ink-2"}>{t(overdue ? "todos.was_due" : "todos.due", { when: due })}</p>}
      {(wait || legacyWait) && <TaskWaitInfo todo={wait ? { ...todo, wait } : todo} merges={legacyWait ? openMergePRs(todo, Date.now()) : undefined} expanded />}
      <TaskBriefPanel todo={todo} />
      {!verification && <ReviewChecklist todo={todo} lookup={lookup} compact hideWaitInfo />}
      <ExternalSourcesEntry manager={manager} kind="todo" id={todo.id} title={todo.title} hideWhenEmpty>
        <TodoRepositoryBindings manager={manager} owner={owner} todoId={todo.id}
          prStatus={todo.pr_status} otherPRs={todo.other_prs} legacyPRs={legacyPR ? [legacyPR] : []}
          version={todo.updated_at} hideWhenEmpty compactEmpty hideRepoGateBanner />
      </ExternalSourcesEntry>
      <div className="flex flex-wrap gap-2">
        {!verification && (!open || todo.kind !== "concern") && (
          <Button size="sm" className="touch-hit" icon={open ? "check" : "undo"} onClick={() => void toggleDone(todo, open)}>
            {t(open ? "todos.complete" : "todos.reopen")}
          </Button>
        )}
        <Button size="sm" className="touch-hit" tone="quiet" icon="external" href={href({ name: "todos", id: todo.id, manager: todo.manager })}>
          {t("assistant-taskpanel.open_todo")}
        </Button>
      </div>
    </div>
  );
}
