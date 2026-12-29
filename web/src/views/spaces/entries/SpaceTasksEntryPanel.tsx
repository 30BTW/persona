// Space scheduled tasks entry (#13529) on a domain space home: the space's routines from GET /assistant/tasks filtered
// by `space`, a compact create form that sends `space` + `topic_policy`, and pause/enable/delete. The full editor and
// Routines page remain the advanced surface; this panel owns the space-scoped core flow.
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { errorText } from "../../../lib/api";
import { formatDate, t } from "../../../i18n";
import type { Task } from "../../../lib/routines";
import {
  createSpaceTask,
  deleteAssistantTask,
  listAssistantTasks,
  setSpaceTaskEnabled,
  tasksForSpace,
  type SpaceTaskSchedule,
  type SpaceTopicPolicy,
} from "../../../lib/space-entries";
import { Button, toast } from "../../../ui/atoms";
import { Field, IconTile, Segmented, Switch, Tag, inputClass, textareaClass } from "../../assistant/parts";
import { Empty } from "../../assistant/empty";
import { TASK_INTERVAL_OPTIONS } from "./labels";
import { PanelError, PanelLoading } from "./EntryBits";

function scheduleSummary(task: Task): string {
  if (task.repeat === "interval" && task.every_minutes) {
    const preset = TASK_INTERVAL_OPTIONS.find((o) => o.minutes === task.every_minutes);
    if (preset) return t(preset.key);
    return t("space-entries.interval_minutes", { minutes: String(task.every_minutes) });
  }
  if (task.repeat === "daily") {
    const days = task.weekdays ?? [];
    const when = task.time || "";
    if (days.length === 5 && [1, 2, 3, 4, 5].every((d) => days.includes(d))) {
      return `${t("space-entries.schedule_weekdays")} ${when}`.trim();
    }
    return `${t("space-entries.schedule_daily")} ${when}`.trim();
  }
  if (task.repeat === "cron") return task.cron_text || task.cron || t("space-entries.schedule_daily");
  return t("space-entries.schedule_daily");
}

export function SpaceTasksEntryPanel({ slug, spaceTitle, readOnly, onMutated }: {
  slug: string;
  spaceTitle: string;
  readOnly?: boolean;
  onMutated?: () => void;
}) {
  const [renderedSlug, setRenderedSlug] = useState(slug);
  const [tasks, setTasks] = useState<Task[] | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [name, setName] = useState("");
  const [prompt, setPrompt] = useState("");
  const [schedule, setSchedule] = useState<SpaceTaskSchedule>("daily");
  const [time, setTime] = useState("09:00");
  const [intervalMinutes, setIntervalMinutes] = useState(60);
  const [topic, setTopic] = useState<SpaceTopicPolicy>("continue");
  const [formError, setFormError] = useState("");
  const [creating, setCreating] = useState(false);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);

  if (renderedSlug !== slug) {
    setRenderedSlug(slug);
    setTasks(null);
    setLoadError(false);
    setFormError("");
    setCreating(false);
    setBusyId(null);
    setConfirmDeleteId(null);
  }

  const mountedRef = useRef(true);
  const epochRef = useRef(0);
  const loadSeqRef = useRef(0);
  const creatingRef = useRef(false);
  const busyIdRef = useRef<string | null>(null);
  const prevSlugRef = useRef(slug);
  const onMutatedRef = useRef(onMutated);

  useLayoutEffect(() => {
    onMutatedRef.current = onMutated;
  });

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      epochRef.current += 1;
      loadSeqRef.current += 1;
      creatingRef.current = false;
      busyIdRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevSlugRef.current !== slug) {
      prevSlugRef.current = slug;
      epochRef.current += 1;
      loadSeqRef.current += 1;
      creatingRef.current = false;
      busyIdRef.current = null;
    }
  }, [slug]);

  const load = useCallback(async () => {
    const epoch = epochRef.current;
    const seq = ++loadSeqRef.current;
    setLoadError(false);
    try {
      const next = tasksForSpace(await listAssistantTasks(), slug);
      if (!mountedRef.current || epochRef.current !== epoch || loadSeqRef.current !== seq) return;
      setTasks(next);
    } catch {
      if (!mountedRef.current || epochRef.current !== epoch || loadSeqRef.current !== seq) return;
      setLoadError(true);
    }
  }, [slug]);

  useEffect(() => {
    void load();
  }, [slug, load]);

  const create = async () => {
    if (creatingRef.current || !mountedRef.current) return;
    setFormError("");
    if (!name.trim()) {
      setFormError(t("space-entries.task_name_required"));
      return;
    }
    if (!prompt.trim()) {
      setFormError(t("space-entries.task_prompt_required"));
      return;
    }
    const epoch = epochRef.current;
    creatingRef.current = true;
    setCreating(true);
    try {
      const created = await createSpaceTask({
        space: slug,
        title: name,
        prompt,
        schedule,
        time,
        everyMinutes: intervalMinutes,
        topicPolicy: topic,
      });
      if (!mountedRef.current || epochRef.current !== epoch) return;
      if ((created.space ?? "") === slug) {
        setTasks((list) => {
          if (!list) return list;
          return list.some((x) => x.id === created.id)
            ? list.map((x) => (x.id === created.id ? created : x))
            : [...list, created];
        });
      }
      toast(t("space-entries.task_created", { space: spaceTitle || slug }), "ok");
      setName("");
      setPrompt("");
      await load();
      if (!mountedRef.current || epochRef.current !== epoch) return;
      onMutatedRef.current?.();
    } catch (e) {
      if (mountedRef.current && epochRef.current === epoch) toast(errorText(e), "error");
    } finally {
      if (epochRef.current === epoch) {
        creatingRef.current = false;
        if (mountedRef.current) setCreating(false);
      }
    }
  };

  const toggle = async (task: Task, enabled: boolean) => {
    if (busyIdRef.current || !mountedRef.current) return;
    const epoch = epochRef.current;
    loadSeqRef.current += 1;
    busyIdRef.current = task.id;
    setBusyId(task.id);
    setTasks((list) => list?.map((x) => (x.id === task.id ? { ...x, enabled } : x)) ?? list);
    try {
      const saved = await setSpaceTaskEnabled(task, enabled);
      if (!mountedRef.current || epochRef.current !== epoch) return;
      setTasks((list) => list?.map((x) => (x.id === task.id ? saved : x)) ?? list);
      await load();
      if (!mountedRef.current || epochRef.current !== epoch) return;
      onMutatedRef.current?.();
    } catch {
      if (!mountedRef.current || epochRef.current !== epoch) return;
      toast(t("space-entries.task_toggle_failed"), "error");
      await load();
    } finally {
      if (epochRef.current === epoch) {
        busyIdRef.current = null;
        if (mountedRef.current) setBusyId(null);
      }
    }
  };

  const remove = async (id: string) => {
    if (busyIdRef.current || !mountedRef.current) return;
    const epoch = epochRef.current;
    busyIdRef.current = id;
    setBusyId(id);
    try {
      await deleteAssistantTask(id);
      if (!mountedRef.current || epochRef.current !== epoch) return;
      setConfirmDeleteId(null);
      await load();
      if (!mountedRef.current || epochRef.current !== epoch) return;
      onMutatedRef.current?.();
      toast(t("space-entries.task_deleted"), "ok");
    } catch {
      if (mountedRef.current && epochRef.current === epoch) toast(t("space-entries.task_delete_failed"), "error");
    } finally {
      if (epochRef.current === epoch) {
        busyIdRef.current = null;
        if (mountedRef.current) setBusyId(null);
      }
    }
  };

  return (
    <div data-testid="space-entry-panel-tasks" className="flex flex-col gap-4">
      <p className="text-meta leading-relaxed text-ink-2">{t("space-entries.tasks_intro", { space: spaceTitle || slug })}</p>

      {!readOnly && (
        <div className="flex flex-col gap-2.5 rounded-card bg-inset p-3" data-testid="space-task-form">
          <Field label={t("space-entries.task_name_label")}>
            <input
              data-testid="space-task-name"
              className={inputClass}
              value={name}
              maxLength={120}
              placeholder={t("space-entries.task_name_placeholder")}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field label={t("space-entries.task_prompt_label")}>
            <textarea
              data-testid="space-task-prompt"
              className={textareaClass}
              rows={3}
              value={prompt}
              placeholder={t("space-entries.task_prompt_placeholder")}
              onChange={(e) => setPrompt(e.target.value)}
            />
          </Field>

          <Field label={t("space-entries.schedule_label")}>
            <Segmented<SpaceTaskSchedule>
              label={t("space-entries.schedule_label")}
              value={schedule}
              onChange={setSchedule}
              testId="space-task-schedule"
              options={[
                { v: "daily", label: t("space-entries.schedule_daily"), testId: "space-task-schedule-daily" },
                { v: "weekdays", label: t("space-entries.schedule_weekdays"), testId: "space-task-schedule-weekdays" },
                { v: "interval", label: t("space-entries.schedule_interval"), testId: "space-task-schedule-interval" },
              ]}
            />
          </Field>

          {schedule !== "interval" ? (
            <Field label={t("space-entries.time_label")}>
              <input
                data-testid="space-task-time"
                className={`${inputClass} max-w-[160px]`}
                type="time"
                value={time}
                onChange={(e) => setTime(e.target.value)}
              />
            </Field>
          ) : (
            <Field label={t("space-entries.interval_label")}>
              <div className="flex flex-wrap gap-1.5" data-testid="space-task-interval">
                {TASK_INTERVAL_OPTIONS.map((o) => (
                  <button
                    key={o.minutes}
                    type="button"
                    aria-pressed={intervalMinutes === o.minutes}
                    data-testid={o.testId}
                    onClick={() => setIntervalMinutes(o.minutes)}
                    className={
                      intervalMinutes === o.minutes
                        ? "h-8 rounded-control bg-ink px-3 text-tree-row font-medium text-surface"
                        : "h-8 rounded-control bg-surface px-3 text-tree-row text-ink-2 shadow-btn hover:bg-hover"
                    }
                  >
                    {t(o.key)}
                  </button>
                ))}
              </div>
            </Field>
          )}

          <Field label={t("space-entries.topic_label")}>
            <Segmented<SpaceTopicPolicy>
              label={t("space-entries.topic_label")}
              value={topic}
              onChange={setTopic}
              testId="space-task-topic"
              options={[
                { v: "continue", label: t("space-entries.topic_continue"), testId: "space-task-topic-continue" },
                { v: "new", label: t("space-entries.topic_new"), testId: "space-task-topic-new" },
              ]}
            />
            <span className="mt-1 block text-submeta leading-relaxed text-ink-3">
              {topic === "continue" ? t("space-entries.topic_continue_desc") : t("space-entries.topic_new_desc")}
            </span>
          </Field>

          {formError && <p role="alert" data-testid="space-task-form-error" className="text-label text-red">{formError}</p>}
          <Button tone="primary" icon="plus" busy={creating} disabled={creating} testId="space-task-create" onClick={() => void create()}>
            {creating ? t("space-entries.creating") : t("space-entries.create_task")}
          </Button>
        </div>
      )}

      <section>
        <h3 className="mb-1.5 px-1 text-label font-medium text-ink-3">{t("space-entries.tasks_title")}</h3>
        {tasks === null && !loadError && <PanelLoading />}
        {loadError && <PanelError onRetry={() => void load()} />}
        {tasks && tasks.length === 0 && <Empty icon="calendar" title={t("space-entries.task_empty")} />}
        {tasks && tasks.length > 0 && (
          <ul data-testid="space-task-list" className="flex flex-col gap-2">
            {tasks.map((task) => (
              <li key={task.id} data-testid="space-task-row" className="flex items-start gap-3 rounded-card bg-surface p-3 shadow-card">
                <IconTile icon="calendar" tone={task.enabled ? "accent" : "muted"} />
                <div className="min-w-0 flex-1">
                  <p className={task.enabled ? "truncate text-meta font-medium text-ink" : "truncate text-meta font-medium text-ink-3"}>{task.title}</p>
                  <p className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-submeta text-ink-3">
                    <span>{scheduleSummary(task)}</span>
                    <Tag tone={task.enabled ? "green" : "neutral"}>
                      {task.enabled ? t("space-entries.task_on") : t("space-entries.task_off")}
                    </Tag>
                    <Tag tone={task.fresh_each_run ? "accent" : "neutral"}>
                      {task.fresh_each_run ? t("space-entries.topic_new") : t("space-entries.topic_continue")}
                    </Tag>
                    {task.next_run && (
                      <span data-testid="space-task-next">
                        {t("space-entries.task_next_run", { time: formatDate(task.next_run, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) })}
                      </span>
                    )}
                  </p>
                </div>
                {!readOnly && (
                  <div className="flex shrink-0 items-center gap-1">
                    <Switch
                      checked={task.enabled}
                      onChange={(on) => void toggle(task, on)}
                      label={task.enabled ? t("space-entries.task_pause") : t("space-entries.task_enable")}
                      disabled={busyId === task.id}
                    />
                    {confirmDeleteId === task.id ? (
                      <Button size="sm" tone="danger" busy={busyId === task.id} testId="space-task-delete-confirm" onClick={() => void remove(task.id)}>
                        {t("space-entries.task_delete_confirm")}
                      </Button>
                    ) : (
                      <Button
                        tone="quiet"
                        size="sm"
                        icon="trash"
                        testId="space-task-delete"
                        aria-label={t("space-entries.task_delete")}
                        onClick={() => setConfirmDeleteId(task.id)}
                      >
                        {null}
                      </Button>
                    )}
                  </div>
                )}
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}
