// Calendar projection for Personal To-dos (GET /api/v1/modules/personal-todos/calendar).
// Supports Month and Day views with civil-date grouping, armed reminder indicators, and schedule-only task links.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { formatDate, t } from "../../i18n";
import { errorText } from "../../lib/api";
import { useShownManager } from "../../lib/manager-choice";
import {
  addDays,
  calendarDays,
  calendarHeading,
  dayKey,
  parseDayKey,
  sameDay,
  startOfDay,
  stepAnchor,
  weekdayNames,
  weekendDays,
  weekStartDay,
} from "../../lib/todo-calendar";
import { href, onLinkClick } from "../../lib/router";
import { PHONE, useMedia } from "../../lib/viewport";
import { Button, Loading, Pill, cx, useNow } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Empty, Segmented } from "../../views/assistant/parts";
import {
  delegatedTaskRoute,
  fetchPersonalCalendar,
  type PersonalCalendarEntry,
} from "./api";

type PersonalCalendarMode = "month" | "day";

const MONTH_MAX_LINES = 3;

function formatTime(iso: string | null | undefined): string {
  if (!iso) return "";
  const ms = Date.parse(iso);
  if (Number.isNaN(ms)) return "";
  return formatDate(ms, { hour: "numeric", minute: "2-digit" });
}

function formatDayHeading(ms: number): string {
  return formatDate(ms, { weekday: "long", month: "long", day: "numeric" });
}

export function PersonalCalendarView({
  manager,
  refreshSeq,
  onSelectEntry,
  onToggleEntryDone,
  onAddForDay,
}: {
  manager?: string;
  refreshSeq: number;
  onSelectEntry: (entry: PersonalCalendarEntry) => void;
  onToggleEntryDone: (entry: PersonalCalendarEntry) => void;
  onAddForDay: (day: string) => void;
}) {
  const shown = useShownManager();
  const activeManager = manager ?? shown;
  const phone = useMedia(PHONE);
  const now = useNow(60_000);
  const first = useMemo(() => weekStartDay(), []);
  const weekend = useMemo(() => weekendDays(), []);
  const [mode, setMode] = useState<PersonalCalendarMode>("month");
  const [anchor, setAnchor] = useState<number>(() => startOfDay(Date.now()));
  const [showDone, setShowDone] = useState(false);
  const [entries, setEntries] = useState<PersonalCalendarEntry[]>([]);
  const [timeZone, setTimeZone] = useState("");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const loadSeq = useRef(0);
  const loadAbort = useRef<AbortController | null>(null);

  const days = useMemo(() => calendarDays(mode, anchor, first), [mode, anchor, first]);
  const fromDay = dayKey(days[0]!);
  const toDay = dayKey(addDays(days[days.length - 1]!, 1));

  const load = useCallback(async () => {
    loadAbort.current?.abort();
    const controller = new AbortController();
    loadAbort.current = controller;
    const seq = ++loadSeq.current;
    setLoading(true);
    setError("");
    try {
      const res = await fetchPersonalCalendar(fromDay, toDay, showDone, controller.signal, activeManager);
      if (seq !== loadSeq.current || controller.signal.aborted) return;
      setEntries(res.entries);
      setTimeZone(res.time_zone);
    } catch (e) {
      if (seq !== loadSeq.current || controller.signal.aborted) return;
      setError(errorText(e));
    } finally {
      if (seq === loadSeq.current && !controller.signal.aborted) setLoading(false);
    }
  }, [activeManager, fromDay, toDay, showDone]);

  useEffect(() => {
    setEntries([]);
    setTimeZone("");
    setError("");
  }, [activeManager]);

  useEffect(() => {
    void load();
    return () => {
      loadSeq.current++;
      loadAbort.current?.abort();
      loadAbort.current = null;
    };
  }, [load, refreshSeq, activeManager]);

  const byDay = useMemo(() => {
    const map = new Map<string, PersonalCalendarEntry[]>();
    for (const entry of entries) {
      const list = map.get(entry.day);
      if (list) list.push(entry);
      else map.set(entry.day, [entry]);
    }
    return map;
  }, [entries]);

  const heading = calendarHeading(mode, anchor);
  const anchorKey = dayKey(anchor);
  const dayEntries = byDay.get(anchorKey) ?? [];
  const allDayEntries = dayEntries.filter((e) => e.all_day);
  const timedEntries = dayEntries.filter((e) => !e.all_day);
  const weekdayLabels = useMemo(() => weekdayNames(first, phone), [first, phone]);
  const isWeekend = (d: number) => weekend.includes(new Date(d).getDay());

  const step = (delta: number) => setAnchor((cur) => stepAnchor(cur, mode, delta));

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3" data-testid="personal-calendar">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 items-baseline gap-2">
          <h2 data-testid="personal-calendar-title" className="truncate text-lg text-ink">
            {mode === "day" ? (
              <span className="font-semibold">{formatDayHeading(anchor)}</span>
            ) : (
              <>
                {heading.month && <span className="font-semibold">{heading.month}</span>}
                {heading.month && " "}
                <span className="text-ink-3">{heading.year}</span>
              </>
            )}
          </h2>
          {timeZone && (
            <span className="hidden text-submeta text-ink-3 sm:inline">
              {t("personal-todos.calendar_timezone", { tz: timeZone })}
            </span>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Segmented<PersonalCalendarMode>
            compact
            label={t("personal-todos.calendar_mode")}
            value={mode}
            options={[
              { v: "month", label: t("personal-todos.calendar_month") },
              { v: "day", label: t("personal-todos.calendar_day") },
            ]}
            onChange={setMode}
          />
          <div className="flex h-8 shrink-0 items-center rounded-control bg-surface shadow-btn">
            <button
              type="button"
              onClick={() => step(-1)}
              aria-label={t("personal-todos.calendar_prev")}
              title={t("personal-todos.calendar_prev")}
              className="touch-hit flex h-full items-center px-2 text-ink-2 hover:text-ink"
            >
              <Icon name="chevronLeft" size={14} />
            </button>
            <button
              type="button"
              data-testid="personal-calendar-today"
              onClick={() => setAnchor(startOfDay(Date.now()))}
              className="h-full whitespace-nowrap px-2 text-meta font-medium text-ink hover:bg-hover"
            >
              {t("personal-todos.calendar_today")}
            </button>
            <button
              type="button"
              onClick={() => step(1)}
              aria-label={t("personal-todos.calendar_next")}
              title={t("personal-todos.calendar_next")}
              className="touch-hit flex h-full items-center px-2 text-ink-2 hover:text-ink"
            >
              <Icon name="chevronRight" size={14} />
            </button>
          </div>
          <Button
            tone="secondary"
            size="sm"
            aria-pressed={showDone}
            testId="personal-calendar-show-done"
            onClick={() => setShowDone((v) => !v)}
            className={cx(showDone && "bg-hover-2 text-ink")}
          >
            {t("personal-todos.calendar_show_done")}
          </Button>
        </div>
      </div>

      {error && (
        <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-card bg-surface px-4 py-3 text-meta text-red shadow-card">
          <span>{t("personal-todos.calendar_load_failed", { error })}</span>
          <Button size="sm" tone="secondary" icon="retry" onClick={() => void load()}>
            {t("personal-todos.retry")}
          </Button>
        </div>
      )}

      {loading && entries.length === 0 ? (
        <div className="flex flex-1 items-center justify-center rounded-card bg-surface py-12 shadow-card">
          <Loading />
        </div>
      ) : mode === "month" ? (
        <div className="flex min-h-[26rem] flex-1 flex-col overflow-hidden rounded-card bg-surface shadow-card" data-testid="personal-calendar-month">
          <div className="grid shrink-0 grid-cols-7 border-b border-line">
            {weekdayLabels.map((label, i) => (
              <span
                key={i}
                className={cx(
                  "px-2 py-2 text-right text-label",
                  isWeekend(days[i]!) ? "text-ink-3" : "text-ink-2",
                )}
              >
                {label}
              </span>
            ))}
          </div>
          <div
            className="grid min-h-0 flex-1 grid-cols-7"
            style={{ gridTemplateRows: `repeat(${Math.max(1, days.length / 7)}, minmax(5.5rem, 1fr))` }}
          >
            {days.map((d, i) => {
              const key = dayKey(d);
              const inMonth = new Date(d).getMonth() === new Date(anchor).getMonth();
              const isToday = sameDay(d, now);
              const dayList = byDay.get(key) ?? [];
              const visible = dayList.slice(0, MONTH_MAX_LINES);
              const extra = dayList.length - visible.length;
              return (
                <div
                  key={key}
                  data-testid="personal-calendar-day-cell"
                  data-day={key}
                  onClick={() => {
                    setAnchor(d);
                    setMode("day");
                  }}
                  role="button"
                  tabIndex={0}
                  onKeyDown={(ev) => {
                    if (ev.target !== ev.currentTarget || (ev.key !== "Enter" && ev.key !== " ")) return;
                    ev.preventDefault();
                    setAnchor(d);
                    setMode("day");
                  }}
                  className={cx(
                    "flex min-h-0 min-w-0 cursor-pointer flex-col gap-1 overflow-hidden p-1.5 transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent",
                    i >= 7 && "border-t border-line",
                    i % 7 > 0 && "border-l border-line",
                    isWeekend(d) && "bg-inset",
                  )}
                >
                  <div className="flex items-center justify-end">
                    <span
                      className={cx(
                        "inline-flex h-6 min-w-6 items-center justify-center rounded-full px-1 text-label tabular-nums",
                        isToday ? "bg-danger-fill font-semibold text-white" : isWeekend(d) ? "text-ink-3" : "text-ink",
                        !inMonth && "opacity-45",
                      )}
                      data-today={isToday || undefined}
                    >
                      {new Date(d).getDate()}
                    </span>
                  </div>
                  <div className="flex min-w-0 flex-col gap-0.5">
                    {visible.map((entry) => (
                      <button
                        key={entry.id}
                        type="button"
                        data-testid="personal-calendar-entry"
                        data-entry-id={entry.id}
                        onClick={(ev) => {
                          ev.stopPropagation();
                          onSelectEntry(entry);
                        }}
                        className={cx(
                          "flex min-w-0 items-center gap-1 rounded-chip px-1.5 py-0.5 text-left text-submeta transition-colors hover:bg-hover-2",
                          entry.done ? "text-ink-3 line-through opacity-60" : "bg-field text-ink",
                        )}
                      >
                        <span className="min-w-0 flex-1 truncate">{entry.title}</span>
                        {entry.reminding && <Icon name="bell" size={10} className="shrink-0 text-accent-ink" />}
                        {!phone && !entry.all_day && entry.due_at && (
                          <span className="shrink-0 text-ink-3 tabular-nums">{formatTime(entry.due_at)}</span>
                        )}
                      </button>
                    ))}
                    {extra > 0 && (
                      <span className="px-1.5 text-submeta text-ink-3">
                        {t("personal-todos.calendar_more", { count: extra })}
                      </span>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      ) : (
        <div className="flex flex-1 flex-col gap-3 rounded-card bg-surface p-4 shadow-card" data-testid="personal-calendar-day">
          <div className="flex items-center justify-between gap-2 border-b border-line pb-3">
            <span className="text-sm font-medium text-ink-2">{anchorKey}</span>
            <Button
              tone="secondary"
              size="sm"
              icon="plus"
              testId="personal-calendar-add-day"
              onClick={() => onAddForDay(anchorKey)}
            >
              {t("personal-todos.calendar_add_for_day")}
            </Button>
          </div>

          {dayEntries.length === 0 ? (
            <Empty
              icon="calendar"
              title={t("personal-todos.calendar_empty_day")}
              action={
                <Button tone="primary" icon="plus" onClick={() => onAddForDay(anchorKey)}>
                  {t("personal-todos.calendar_add_for_day")}
                </Button>
              }
            >
              {t("personal-todos.calendar_empty_day_body")}
            </Empty>
          ) : (
            <div className="flex flex-col gap-4">
              {allDayEntries.length > 0 && (
                <section className="flex flex-col gap-1.5">
                  <h3 className="text-label font-medium text-ink-3">{t("personal-todos.calendar_all_day")}</h3>
                  <div className="divide-y divide-line overflow-hidden rounded-control bg-inset shadow-hairline">
                    {allDayEntries.map((entry) => (
                      <CalendarAgendaRow
                        key={entry.id}
                        entry={entry}
                        manager={activeManager}
                        onSelect={onSelectEntry}
                        onToggleDone={onToggleEntryDone}
                      />
                    ))}
                  </div>
                </section>
              )}

              {timedEntries.length > 0 && (
                <section className="flex flex-col gap-1.5">
                  <h3 className="text-label font-medium text-ink-3">{t("personal-todos.calendar_timed")}</h3>
                  <div className="divide-y divide-line overflow-hidden rounded-control bg-inset shadow-hairline">
                    {timedEntries.map((entry) => (
                      <CalendarAgendaRow
                        key={entry.id}
                        entry={entry}
                        manager={activeManager}
                        onSelect={onSelectEntry}
                        onToggleDone={onToggleEntryDone}
                      />
                    ))}
                  </div>
                </section>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function CalendarAgendaRow({
  entry,
  manager,
  onSelect,
  onToggleDone,
}: {
  entry: PersonalCalendarEntry;
  manager?: string;
  onSelect: (entry: PersonalCalendarEntry) => void;
  onToggleDone: (entry: PersonalCalendarEntry) => void;
}) {
  const overdue =
    !entry.done &&
    ((entry.due_at && Date.parse(entry.due_at) < Date.now()) ||
      (entry.all_day && (() => {
        const ms = parseDayKey(entry.day);
        return ms !== undefined && ms + 86_400_000 - 1 < Date.now();
      })()));
  const taskRoute = entry.schedule_only ? delegatedTaskRoute(entry.id, manager) : null;

  return (
    <div
      data-testid="personal-calendar-agenda-row"
      data-entry-id={entry.id}
      className="flex items-center gap-2.5 px-3 py-2.5 transition-colors hover:bg-hover"
    >
      <button
        type="button"
        role="checkbox"
        aria-checked={entry.done}
        aria-label={entry.done ? t("personal-todos.reopen_label", { title: entry.title }) : t("personal-todos.complete_label", { title: entry.title })}
        disabled={entry.schedule_only}
        onClick={() => onToggleDone(entry)}
        className={cx(
          "touch-hit flex size-5 shrink-0 items-center justify-center rounded-full border-[1.5px] transition-colors disabled:opacity-40",
          entry.done ? "border-ink-3 bg-ink-3 text-surface" : overdue ? "border-red" : "border-line-strong hover:border-accent-ink",
        )}
      >
        {entry.done && <Icon name="check" size={11} stroke={3} />}
      </button>

      <button
        type="button"
        onClick={() => onSelect(entry)}
        className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5 text-left"
      >
        <span className={cx("min-w-0 truncate text-sm font-medium", entry.done ? "text-ink-3 line-through" : "text-ink")}>
          {entry.title}
        </span>
        {!entry.all_day && entry.due_at && (
          <span className={cx("text-submeta tabular-nums", overdue ? "text-red" : "text-ink-3")}>
            {formatTime(entry.due_at)}
          </span>
        )}
        {entry.reminding && (
          <span className="inline-flex items-center gap-1 text-submeta text-accent-ink">
            <Icon name="bell" size={11} />
          </span>
        )}
        {entry.schedule_only && <Pill>{t("personal-todos.schedule_only_badge")}</Pill>}
      </button>

      {taskRoute && (
        <a
          href={href(taskRoute)}
          onClick={(e) => onLinkClick(e, taskRoute)}
          className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-control px-2 py-1 text-xs font-medium text-accent-ink hover:bg-hover-2"
        >
          {t("personal-todos.open_task")}
          <Icon name="arrowUpRight" size={12} />
        </a>
      )}
    </div>
  );
}
