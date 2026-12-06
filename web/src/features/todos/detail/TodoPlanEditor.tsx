import { useEffect, useRef, useState, type FocusEvent, type InputHTMLAttributes, type KeyboardEvent, type ReactNode } from "react";
import { formatDate, t } from "../../../i18n";
import { credentialOwner, errorText } from "../../../lib/api";
import { clock } from "../../../lib/format";
import { sameManager } from "../../../lib/manager-choice";
import { getState, putTodo, refreshTodos } from "../../../lib/store";
import { timeMs } from "../../../lib/times";
import { dayKey } from "../../../lib/todo-calendar";
import { projectChoices, useTodoProjects } from "../../../lib/todo-projects";
import { isOverdue, todoDueBy, todoDueDay, todoDueText, updateTodo, type Todo, type TodoPatch } from "../../../lib/todos";
import { cx, Dialog, toast } from "../../../ui/atoms";
import { Icon, type IconName } from "../../../ui/icons";
import { dueChoices, duePatch, MORNING_HOUR, remindChoices } from "../../../views/todo-row-menu";

import { localParts, safeISO, validDay } from "../date-fields";

const PLAN_FIELD = "rounded-control border border-line bg-canvas px-2 py-1 text-[12.5px] text-ink outline-none focus:border-accent";

/**
 * A date or time field of the detail's plan (audit item 2): it saves when the editing is done, not on each typed
 * digit. A day typed segment by segment is a valid date after its first digit, so saving then stored a day the user
 * was still typing and, with the field disabled while it saved, took the focus away before the next digit. Typed
 * changes save when the field is left or on Enter; a change made without typing (a pick in the browser's picker) saves
 * at once. What was typed shows until the save is through.
 */

function PlanField({ value, onCommit, ...field }: { value: string; onCommit: (value: string) => Promise<void> } & Omit<InputHTMLAttributes<HTMLInputElement>, "value" | "onChange">) {
  const [draft, setDraft] = useState<string>();
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);
  // the change comes from the keyboard: it waits to be committed
  const typed = useRef(false);
  // the value on its way to the hub: Enter, then the field left before the save is through, sends it once
  const saving = useRef<string | undefined>(undefined);
  // a part left half-typed (badInput: the browser says "" for it) goes back to what is saved, it does not clear it
  const commit = async (el: HTMLInputElement, next = draft) => {
    typed.current = false;
    if (next !== undefined && next === saving.current) return;
    if (next === undefined || next === value || el.validity.badInput) return setDraft(undefined);
    setDraft(next);
    saving.current = next;
    try {
      await onCommit(next);
    } finally {
      if (saving.current === next) saving.current = undefined;
      if (mountedRef.current) setDraft((d) => (d === next ? undefined : d));
    }
  };
  return (
    <input
      {...field}
      value={draft ?? value}
      onPointerDown={() => (typed.current = false)}
      onKeyDown={(e) => {
        if (e.key === "Enter") void commit(e.currentTarget);
        else if (e.key !== "Tab") typed.current = true;
      }}
      onChange={(e) => (typed.current ? setDraft(e.target.value) : void commit(e.target, e.target.value))}
      onBlur={(e) => void commit(e.currentTarget)}
      className={PLAN_FIELD}
    />
  );
}

type PlanPatch = Pick<TodoPatch, "due_at" | "due_date" | "remind_at" | "priority" | "project">;
const planWrites = new Map<string, Promise<void>>();

/** A pick saves immediately. A date or time saves when entered (PlanField), keeping focus while it saves. */
export function TodoPlanEditor({ todo: confirmed, todosV2, owner, propertyStrip }: {
  todo: Todo;
  todosV2?: boolean;
  owner: string;
  propertyStrip?: { projectOpen: boolean; closeProject: () => void };
}) {
  const [editing, setEditing] = useState<"due" | "remind" | "priority">();
  const [pending, setPending] = useState<{ revision: number; fields: PlanPatch }[]>([]);
  const revision = useRef(0);
  const todo: Todo = Object.assign({}, confirmed, ...pending.map(({ fields }) => fields));
  const projects = projectChoices(useTodoProjects(), todo.project);
  const save = (patch: PlanPatch) => {
    const generation = ++revision.current;
    const fields = "due_at" in patch ? { ...patch, due_date: null }
      : "due_date" in patch ? { ...patch, due_at: null } : patch;
    setPending((less) => [...less, { revision: generation, fields }]);
    const key = JSON.stringify([owner, confirmed.manager, confirmed.id]);
    // The endpoint accepts sparse writes. Send them in edit order, including across a remount of this detail.
    const write = (planWrites.get(key) ?? Promise.resolve()).then(async () => {
      let saved: Todo | undefined;
      try {
        if (owner === credentialOwner()) saved = await updateTodo(todo.id, patch, todo.manager);
      } catch (error) {
        if (owner === credentialOwner()) toast(t("todos.save_plan_failed", { error: errorText(error) }), "error");
      }
      if (saved && owner === credentialOwner()) {
        const current = getState().todos.find((td) => td.id === todo.id && sameManager(td.manager, todo.manager));
        if (current) {
          const applied = Object.fromEntries((Object.keys(fields) as (keyof PlanPatch)[]).map((field) => [field, saved[field]]));
          putTodo({ ...current, ...applied, updated_at: timeMs(current.updated_at) > timeMs(saved.updated_at) ? current.updated_at : saved.updated_at });
        }
        void refreshTodos().catch(() => {});
      }
      setPending((remaining) => remaining.filter(({ revision }) => revision !== generation));
    });
    planWrites.set(key, write);
    return write.finally(() => {
      if (planWrites.get(key) === write) planWrites.delete(key);
    });
  };
  const at = todo.due_at ? Date.parse(todo.due_at) : NaN;
  const due = !Number.isFinite(at) ? { day: todoDueDay(todo) === undefined ? "" : (todo.due_date ?? ""), time: "" } : localParts(at);
  const remindAt = todo.remind_at ? Date.parse(todo.remind_at) : NaN;
  const remindParts = Number.isFinite(remindAt) ? localParts(remindAt) : undefined;
  const remind = remindParts?.day ? `${remindParts.day}T${remindParts.time}` : "";
  const moment = (day: string, time: string) => safeISO(`${day}T${time}`);
  // What a field's value saves as: the checks every layout of the plan shares.
  const commitDue = async (day: string) => {
    if (!day) return save({ due_at: null });
    if (!validDay(day)) return;
    if (!due.time) return save({ due_date: day });
    const iso = moment(day, due.time);
    if (!iso) return;
    return save({ due_at: iso });
  };
  const commitDueTime = async (time: string) => {
    if (!time) return save({ due_date: due.day });
    const iso = moment(due.day, time);
    if (!iso) return;
    return save({ due_at: iso });
  };
  const commitRemind = async (v: string) => {
    if (!v) return save({ remind_at: null });
    const iso = safeISO(v);
    if (!iso) return;
    return save({ remind_at: iso });
  };
  if (!todosV2 && !propertyStrip) {
    return (
      <PlanRows
        todo={todo}
        due={due}
        remind={remind}
        remindAt={remindAt}
        busy={pending.length > 0}
        projects={projects}
        commitDue={commitDue}
        commitDueTime={commitDueTime}
        commitRemind={commitRemind}
        save={save}
      />
    );
  }
  const now = Date.now();
  const duePreset = dueChoices(now);
  const remindPreset = remindChoices(now);
  const remindNextWeekMs = (() => {
    const d = new Date(duePreset.nextWeek);
    d.setHours(MORNING_HOUR, 0, 0, 0);
    return d.getTime();
  })();
  const presetBtnClass = (active: boolean) =>
    cx(
      "touch-hit inline-flex h-6 items-center rounded-chip px-1.5 text-submeta whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-accent",
      active
        ? "bg-field font-medium text-ink shadow-hairline"
        : "text-ink-3 hover:bg-hover hover:text-ink-2",
    );
  const dueEditor = (
    <span className={cx("inline-flex flex-wrap items-center gap-1.5", !due.day && "text-ink-3")}>
      <Icon name="calendar" size={13} stroke={2} />
      <span className="whitespace-nowrap">{t("todos.due_label")}</span>
      <PlanField
        type="date"
        aria-label={t("todos.due_label")}
        value={due.day}
        onCommit={commitDue}
        data-testid="todo-plan-due"
      />
      {due.day && (
        <PlanField
          type="time"
          aria-label={t("todos.due_time")}
          value={due.time}
          onCommit={commitDueTime}
          data-testid="todo-plan-due-time"
        />
      )}
      <span className="inline-flex items-center gap-0.5" data-testid="todo-plan-due-presets">
        <button
          type="button"
          data-testid="todo-plan-due-today"
          onClick={() => void save(duePatch(todo, duePreset.today))}
          className={presetBtnClass(due.day === dayKey(duePreset.today))}
        >
          {t("todos-menu.due_today")}
        </button>
        <button
          type="button"
          data-testid="todo-plan-due-tomorrow"
          onClick={() => void save(duePatch(todo, duePreset.tomorrow))}
          className={presetBtnClass(due.day === dayKey(duePreset.tomorrow))}
        >
          {t("todos-menu.due_tomorrow")}
        </button>
        <button
          type="button"
          data-testid="todo-plan-due-next-week"
          onClick={() => void save(duePatch(todo, duePreset.nextWeek))}
          className={presetBtnClass(due.day === dayKey(duePreset.nextWeek))}
        >
          {t("todos-menu.due_next_week")}
        </button>
        {due.day && (
          <button
            type="button"
            data-testid="todo-plan-due-clear"
            aria-label={t("todos.due_clear")}
            title={t("todos.due_clear")}
            onClick={() => void save({ due_at: null })}
            className="touch-hit inline-flex h-6 w-6 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
          >
            <Icon name="x" size={11} stroke={2} />
          </button>
        )}
      </span>
    </span>
  );
  const remindEditor = (
    <span className={cx("inline-flex flex-wrap items-center gap-1.5", !remind && "text-ink-3")}>
      <Icon name="bell" size={13} stroke={2} />
      <span className="whitespace-nowrap">{t("todos.remind_label")}</span>
      <PlanField
        type="datetime-local"
        aria-label={t("todos.remind_label")}
        value={remind}
        onCommit={commitRemind}
        data-testid="todo-plan-remind"
      />
      <span className="inline-flex items-center gap-0.5" data-testid="todo-plan-remind-presets">
        <button
          type="button"
          data-testid="todo-plan-remind-today"
          onClick={() => void save({ remind_at: new Date(remindPreset.inHour).toISOString() })}
          className={presetBtnClass(Boolean(remindParts?.day && remindParts.day === dayKey(duePreset.today)))}
        >
          {t("todos-menu.due_today")}
        </button>
        <button
          type="button"
          data-testid="todo-plan-remind-tomorrow"
          onClick={() => void save({ remind_at: new Date(remindPreset.tomorrow).toISOString() })}
          className={presetBtnClass(Boolean(remindParts?.day && remindParts.day === dayKey(duePreset.tomorrow)))}
        >
          {t("todos-menu.due_tomorrow")}
        </button>
        <button
          type="button"
          data-testid="todo-plan-remind-next-week"
          onClick={() => void save({ remind_at: new Date(remindNextWeekMs).toISOString() })}
          className={presetBtnClass(Boolean(remindParts?.day && remindParts.day === dayKey(duePreset.nextWeek)))}
        >
          {t("todos-menu.due_next_week")}
        </button>
        {remind && (
          <button
            type="button"
            data-testid="todo-plan-remind-clear"
            aria-label={t("todos.remind_clear")}
            title={t("todos.remind_clear")}
            onClick={() => void save({ remind_at: null })}
            className="touch-hit inline-flex h-6 w-6 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
          >
            <Icon name="x" size={11} stroke={2} />
          </button>
        )}
      </span>
    </span>
  );
  const priorityEditor = (
    <span className="inline-flex items-center gap-1.5 text-ink-3">
      <Icon name="flag" size={13} stroke={2} />
      <span className="whitespace-nowrap">{t("todos.priority_label")}</span>
      <select
        aria-label={t("todos.priority_label")}
        value={todo.priority ?? ""}
        onChange={(e) => void save({ priority: e.target.value })}
        className={cx(PLAN_FIELD, "text-ink-3")}
        data-testid="todo-plan-priority"
      >
        <option value="high">{t("todos.priority_option_high")}</option>
        <option value="">{t("todos.priority_normal")}</option>
        <option value="low">{t("todos.priority_low")}</option>
      </select>
    </span>
  );
  const projectEditor = (
    <span className={cx("inline-flex min-w-0 max-w-full items-center gap-1.5", !todo.project && "text-ink-3")}>
      <Icon name="folder" size={13} stroke={2} className="shrink-0" />
      <span className="whitespace-nowrap">{t("todos.project_label")}</span>
      <select
        aria-label={t("todos.project_label")}
        value={todo.project ?? ""}
        onChange={(e) => void save({ project: e.target.value })}
        className={cx(PLAN_FIELD, "min-w-0 truncate", propertyStrip ? "max-w-full" : "max-w-md", !todo.project && "text-ink-3")}
        data-testid="todo-plan-project"
      >
        <option value="">{t("todos.project_none")}</option>
        {projects.map((p, index) => (
          <option key={p.slug || `project-${index}`} value={p.slug ?? ""}>
            {p.name}
          </option>
        ))}
      </select>
    </span>
  );
  if (propertyStrip) {
    const priorityLabel = todo.priority === "high" ? t("todos.priority_option_high")
      : todo.priority === "low" ? t("todos.priority_low") : t("todos.priority_normal");
    const projectLabel = projects.find((project) => project.slug === todo.project)?.name ?? todo.project;
    const controls = {
      due: { icon: "calendar", label: t("todos.due_label"), value: todoDueText(todo), editor: dueEditor },
      remind: { icon: "bell", label: t("todos.remind_label"), value: remind ? planMoment(remindAt) : undefined, editor: remindEditor },
      priority: { icon: "flag", label: t("todos.priority_label"), value: priorityLabel, editor: priorityEditor },
    } as const;
    const selected = editing ? controls[editing] : undefined;
    return (
      <div className="mt-2 flex min-w-0 flex-wrap items-center gap-1.5 text-meta text-ink-2" data-testid="todo-plan" aria-busy={pending.length > 0}>
        {(Object.keys(controls) as (keyof typeof controls)[]).map((field) => {
          const { icon, label, value } = controls[field];
          return (
            <button
              key={field}
              type="button"
              data-testid={`todo-property-${field}`}
              aria-label={value ? `${label}: ${value}` : label}
              title={value}
              aria-haspopup="dialog"
              onClick={() => setEditing(field)}
              className={cx(
                "inline-flex min-h-8 min-w-0 max-w-full items-center gap-1.5 rounded-control border border-line bg-canvas px-2.5 text-left hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent pointer-coarse:min-h-11",
                field === "due" && isOverdue(todo) && "text-red",
              )}
            >
              <Icon name={icon} size={14} className="shrink-0" />
              <span className="truncate">{value ?? label}</span>
              <Icon name="chevron" size={12} className="shrink-0 text-ink-3" />
            </button>
          );
        })}
        {todo.project && (
          <span data-testid="todo-property-project" title={projectLabel} className="inline-flex min-h-8 min-w-0 max-w-full items-center gap-1.5 rounded-control bg-field px-2.5">
            <Icon name="folder" size={14} className="shrink-0" />
            <span className="truncate">{projectLabel}</span>
          </span>
        )}
        <span data-testid="todo-property-created" className="inline-flex items-center gap-1.5 px-1.5 py-1 text-ink-3">
          <Icon name="clock" size={14} className="shrink-0" />
          {t("todos.created_at", { time: clock(todo.created_at) })}
        </span>
        <Dialog open={Boolean(selected)} onClose={() => setEditing(undefined)} title={selected?.label}>
          {selected?.editor}
        </Dialog>
        <Dialog open={propertyStrip.projectOpen} onClose={propertyStrip.closeProject} title={t("todos.project_label")}>
          {projectEditor}
        </Dialog>
      </div>
    );
  }
  return (
    <div
      className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-2 text-meta text-ink-2"
      data-testid="todo-plan"
      aria-busy={pending.length > 0}
    >
      {dueEditor}
      {remindEditor}
      {priorityEditor}
      {projectEditor}
    </div>
  );
}

// A row's value: text that edits in place when clicked (the button, or a select drawn as text).
const ROW_VALUE =
  "touch-hit -mx-1.5 max-w-full truncate rounded-chip px-1.5 py-1 text-left transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent";

/** A moment of the plan as the page says it ("Tue, Dec 1, 18:00"; the year only when it is not this one), as
 *  todoDueText says a due date. */
function planMoment(ms: number, now = Date.now()): string {
  const sameYear = new Date(ms).getFullYear() === new Date(now).getFullYear();
  return formatDate(ms, { weekday: "short", month: "short", day: "numeric", year: sameYear ? undefined : "numeric", hour: "2-digit", minute: "2-digit" });
}

/** How long an overdue to-do has been due, in calendar days ("16 days overdue"); just "overdue" on its own day. */
function overdueWords(todo: Todo, now = Date.now()): string {
  const by = todoDueBy(todo);
  const midnight = (ms: number) => new Date(ms).setHours(0, 0, 0, 0);
  const days = by === undefined ? 0 : Math.round((midnight(now) - midnight(by)) / 86_400_000);
  return days > 0 ? t("todos.detail_overdue_days", { count: days }) : t("todos.detail_overdue");
}

function PlanRow({ icon, label, labelId, children }: { icon: IconName; label: string; labelId?: string; children: ReactNode }) {
  return (
    <div className="flex min-h-10 items-center gap-2.5 border-b border-line">
      <Icon name={icon} size={14} stroke={2} className="shrink-0 text-ink-3" />
      <span id={labelId} className="w-20 shrink-0 truncate text-ink-2">{label}</span>
      <div className="flex min-w-0 flex-1 items-center">{children}</div>
    </div>
  );
}

/**
 * The plan as the classic to-do page lists it, after Reminders' info panel: one row per field whose value reads as text
 * ("None" when there is none, red when overdue). A click edits it in place: a date or reminder with the same browser
 * fields as before, saved the same way (PlanField), the row going back to text once the focus leaves it or on Enter;
 * a priority or project is its select, drawn as text.
 */
function PlanRows({ todo, due, remind, remindAt, busy, projects, commitDue, commitDueTime, commitRemind, save }: {
  todo: Todo;
  due: { day: string; time: string };
  remind: string;
  remindAt: number;
  busy: boolean;
  projects: ReturnType<typeof projectChoices>;
  commitDue: (day: string) => Promise<void>;
  commitDueTime: (time: string) => Promise<void>;
  commitRemind: (value: string) => Promise<void>;
  save: (patch: PlanPatch) => Promise<void>;
}) {
  const [editing, setEditing] = useState<"due" | "remind">();
  // ids from the to-do (one page at a time), so its markup is the same however often it is drawn
  const id = `todo-plan-${todo.id.replace(/[^\w-]/g, "_")}`;
  const editor = useRef<HTMLDivElement>(null);
  // Enter ends the editing: the value it went back to keeps the keyboard's place
  const refocus = useRef<"due" | "remind" | undefined>(undefined);
  useEffect(() => {
    if (!editing) {
      if (refocus.current) document.getElementById(`${id}-${refocus.current}-value`)?.focus();
      refocus.current = undefined;
      return;
    }
    const field = editor.current?.querySelector("input");
    if (!field) return;
    field.focus();
    // the browser's own picker, as a click on the field would open it; a browser may refuse, the field then waits for typing
    try {
      field.showPicker();
    } catch {
      /* typing still works */
    }
  }, [editing, id]);
  const editorProps = (row: "due" | "remind") => ({
    ref: editor,
    onBlur: (e: FocusEvent<HTMLDivElement>) => {
      if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setEditing(undefined);
    },
    onKeyDown: (e: KeyboardEvent<HTMLDivElement>) => {
      // the field saved it on its own Enter (PlanField); leaving it sends nothing twice
      if (e.key !== "Enter") return;
      refocus.current = row;
      (e.target as HTMLElement).blur();
    },
    className: "flex flex-wrap items-center gap-1.5 py-1",
  });
  const valueProps = (row: "due" | "remind") => ({
    type: "button" as const,
    id: `${id}-${row}-value`,
    "aria-labelledby": `${id}-${row} ${id}-${row}-value`,
    "data-testid": `todo-plan-${row}-value`,
    onClick: () => setEditing(row),
  });
  const dueText = todoDueText(todo);
  const overdue = isOverdue(todo);
  return (
    <div className="mt-4 text-meta" data-testid="todo-plan" aria-busy={busy}>
      <PlanRow icon="calendar" label={t("todos.due_label")} labelId={`${id}-due`}>
        {editing === "due" ? (
          <div {...editorProps("due")}>
            <PlanField type="date" aria-label={t("todos.due_label")} value={due.day} onCommit={commitDue} data-testid="todo-plan-due" />
            {due.day && <PlanField type="time" aria-label={t("todos.due_time")} value={due.time} onCommit={commitDueTime} data-testid="todo-plan-due-time" />}
          </div>
        ) : (
          <button {...valueProps("due")} className={cx(ROW_VALUE, overdue ? "text-red" : dueText ? "text-ink" : "text-ink-3")}>
            {dueText ?? t("todos.detail_info_none")}
            {overdue && <span className="text-label"> · {overdueWords(todo)}</span>}
          </button>
        )}
      </PlanRow>
      <PlanRow icon="bell" label={t("todos.remind_label")} labelId={`${id}-remind`}>
        {editing === "remind" ? (
          <div {...editorProps("remind")}>
            <PlanField type="datetime-local" aria-label={t("todos.remind_label")} value={remind} onCommit={commitRemind} data-testid="todo-plan-remind" />
          </div>
        ) : (
          <button {...valueProps("remind")} className={cx(ROW_VALUE, remind ? "text-ink" : "text-ink-3")}>
            {remind ? planMoment(remindAt) : t("todos.detail_info_none")}
          </button>
        )}
      </PlanRow>
      <PlanRow icon="flag" label={t("todos.priority_label")}>
        <select
          aria-label={t("todos.priority_label")}
          value={todo.priority ?? ""}
          onChange={(e) => void save({ priority: e.target.value })}
          className={cx(ROW_VALUE, "cursor-pointer appearance-none bg-transparent text-ink outline-none")}
          data-testid="todo-plan-priority"
        >
          <option value="high">{t("todos.priority_option_high")}</option>
          <option value="">{t("todos.priority_normal")}</option>
          <option value="low">{t("todos.priority_low")}</option>
        </select>
      </PlanRow>
      <PlanRow icon="folder" label={t("todos.project_label")}>
        <select
          aria-label={t("todos.project_label")}
          value={todo.project ?? ""}
          onChange={(e) => void save({ project: e.target.value })}
          className={cx(ROW_VALUE, "cursor-pointer appearance-none bg-transparent outline-none", todo.project ? "text-ink" : "text-ink-3")}
          data-testid="todo-plan-project"
        >
          <option value="">{t("todos.project_none")}</option>
          {projects.map((p, index) => (
            <option key={p.slug || `project-${index}`} value={p.slug ?? ""}>
              {p.name}
            </option>
          ))}
        </select>
      </PlanRow>
    </div>
  );
}
