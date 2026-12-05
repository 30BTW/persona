// Token usage by project (#16530, docs/web/web.md "Token usage"): on the Token usage page, today's, the last 3 and
// the last 7 days' tokens by project across computers, development (git repositories) and non-development (folders,
// the home folder, temporary folders, the assistant) apart, largest first; a project opens its breakdown in the same
// dialog (by day or hour, computer, Agent, model, launcher, and its worktrees and folders). What a project is, its
// share and its computers are the hub's (lib/usage-projects.ts); this draws them. In the calendar's chunk with the
// page; its strings are the calendar's namespace. Colors: development the accent, non-development --project-other.
// By model (#23284) is the same card's second view: the hub's models in the same rows, five colors kept for the week
// (MODEL_COLORS) and Other grey, columns stacked by model over them, a row's kinds on hover.
import { useEffect, useMemo, useRef, useState } from "react";
import { formatDate, formatNumber, t } from "../../i18n";
import { agentName } from "../../lib/agent-kind";
import { formatTokens, hitRate, USAGE_COLOR, type UsageKind } from "../../lib/tokens";
import {
  fetchUsageProjectDetail,
  hasModels,
  MODEL_OTHER,
  modelColor,
  PROJECT_RANGES,
  projectGroups,
  projectName,
  projectTotal,
  sharePercent,
  type ProjectTokens,
  type UsageModel,
  type UsagePart,
  type UsageProject,
  type UsageProjectDetail,
  type UsageProjectRange,
  type UsageProjects,
} from "../../lib/usage-projects";
import { loadLaunchers } from "../../lib/launcher-list";
import { modelLabel } from "../../lib/session-models";
import { useMedia } from "../../lib/viewport";
import { AgentMark } from "../../ui/AgentMark";
import { Loading } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { SHEET_QUERY } from "../../ui/overlay";
import { Segmented } from "./parts";
import "./TokenProjects.css";

const KINDS: UsageKind[] = ["cache_read", "cache_write", "out", "in"];
/** How many of a group's projects show before "Show N more". */
const FIRST = 6;
/** A row of the list on a wide screen: mark, name, bar, tokens, share, chevron; fixed number columns, so every row's
 *  edges line up. */
const COLUMNS = "16px minmax(0, 1.25fr) minmax(48px, 1fr) 56px 40px 14px";

const KIND_ICON: Record<UsageProject["kind"], IconName> = {
  repo: "git",
  local: "commit",
  folder: "folder",
  home: "home",
  temp: "clock",
  assistant: "sparkles",
  unknown: "folder",
};

/** A group's color: development the accent, non-development its own, what nothing resolved (and not split) grey. */
function groupColor(group: UsageProject["group"] | "not_split"): string {
  if (group === "development") return "var(--accent)";
  if (group === "other") return "var(--project-other)";
  return "color-mix(in srgb, var(--ink-3) 40%, transparent)";
}

/** The range picker: Today, 3 Days, 7 Days. */
export function RangePicker({ value, onChange }: { value: number; onChange: (i: number) => void }) {
  const names = [t("tokencalendar.today"), t("tokencalendar.days_3"), t("tokencalendar.days_7")];
  return (
    <Segmented
      compact
      label={t("tokencalendar.project_range")}
      value={String(value)}
      options={PROJECT_RANGES.map((_, i) => ({ v: String(i), label: names[i] }))}
      onChange={(v) => onChange(Number(v))}
    />
  );
}

function Bar({ share, color }: { share: number; color: string }) {
  return (
    <div className="h-1 rounded-full bg-inset">
      <div className="h-1 rounded-full" style={{ width: `${Math.max(0, Math.min(1, share)) * 100}%`, background: color }} />
    </div>
  );
}

/** A project's name with what tells it apart: its host when it is not GitHub's, a computer count when it ran on
 *  several, a mark when its repository has no remote. */
function ProjectLabel({ p }: { p: UsageProject }) {
  return (
    <span className="flex min-w-0 items-center gap-1.5">
      <span className="truncate text-ink">{projectName(p)}</span>
      {p.host && p.host !== "github.com" && <span className="shrink-0 text-submeta text-ink-3">{p.host}</span>}
      {p.machines > 1 && (
        <span className="flex shrink-0 items-center gap-0.5 text-submeta text-ink-3 tabular-nums" title={t("tokencalendar.project_computers", { count: p.machines })}>
          <Icon name="machine" size={12} />
          {p.machines}
        </span>
      )}
    </span>
  );
}

/** What a row of By project or By model shows: a mark (its color its own), its name, its tokens against the largest's,
 *  its share, and what ends it (a project's chevron; nothing on a model's). */
interface RowParts {
  mark: React.ReactNode;
  name: React.ReactNode;
  bar: { share: number; color: string };
  tokens: number;
  share: number;
  end?: React.ReactNode;
}

/** The two row layouts: fixed number columns on a wide screen, two lines at phone width (the name and the numbers,
 *  then the bar), so every row's edges line up whatever the names' widths. */
const ROW_WIDE = "grid w-full items-center gap-x-3 py-1.5 text-left";
const ROW_PHONE = "block w-full py-1.5 text-left";

/** A row's insides, for a button of ROW_WIDE (with COLUMNS) or ROW_PHONE. */
function RowCells({ parts, phone }: { parts: RowParts; phone: boolean }) {
  const { mark, name, bar, tokens, share, end } = parts;
  if (phone) {
    return (
      <>
        <span className="flex items-center gap-2 text-meta">
          <span className="flex shrink-0">{mark}</span>
          <span className="min-w-0 flex-1">{name}</span>
          <span className="shrink-0 text-label text-ink-2 tabular-nums">{formatTokens(tokens)}</span>
          <span className="shrink-0 text-right text-label text-ink-3 tabular-nums" style={{ minWidth: 34 }}>{sharePercent(share)}</span>
          <span className="flex shrink-0 text-ink-3" style={{ width: 13 }}>{end}</span>
        </span>
        <span className="mt-1 block" style={{ marginLeft: 22 }}><Bar share={bar.share} color={bar.color} /></span>
      </>
    );
  }
  return (
    <>
      <span className="flex justify-center">{mark}</span>
      <span className="min-w-0 text-meta">{name}</span>
      <Bar share={bar.share} color={bar.color} />
      <span className="text-right text-label text-ink-2 tabular-nums">{formatTokens(tokens)}</span>
      <span className="text-right text-label text-ink-3 tabular-nums">{sharePercent(share)}</span>
      <span className="flex text-ink-3">{end}</span>
    </>
  );
}

/** A row that is no project or model of its own, greyed and last: what is not split, a model nobody named. note: what
 *  it is, on hover. */
function QuietRow({ name, tokens, share, top, phone, note }: { name: string; tokens: number; share: number; top: number; phone: boolean; note?: string }) {
  const color = groupColor("not_split");
  if (phone) {
    return (
      <div className="py-1.5" title={note}>
        <span className="flex items-center gap-2 text-meta text-ink-3">
          <span className="min-w-0 flex-1 truncate">{name}</span>
          <span className="shrink-0 text-label tabular-nums">{formatTokens(tokens)}</span>
          <span className="shrink-0 text-right text-label tabular-nums" style={{ minWidth: 34 }}>{sharePercent(share)}</span>
          <span style={{ width: 13 }} />
        </span>
        <span className="mt-1 block"><Bar share={tokens / top} color={color} /></span>
      </div>
    );
  }
  return (
    <div className="grid items-center gap-x-3 py-1.5 text-ink-3" style={{ gridTemplateColumns: COLUMNS }} title={note}>
      <span />
      <span className="truncate text-meta">{name}</span>
      <Bar share={tokens / top} color={color} />
      <span className="text-right text-label tabular-nums">{formatTokens(tokens)}</span>
      <span className="text-right text-label tabular-nums">{sharePercent(share)}</span>
      <span />
    </div>
  );
}

/** A range with nothing in it. */
function NoUsage({ days, icon }: { days: number; icon: IconName }) {
  return (
    <div className="flex flex-col items-center gap-2 py-4 text-ink-3">
      <Icon name={icon} size={28} />
      <span className="text-meta text-ink">{t(days === 1 ? "tokencalendar.projects_none_today" : "tokencalendar.projects_none")}</span>
    </div>
  );
}

/** The list of one range: the development / non-development split, then each group's projects, then what is not
 *  split (usage stored before the hub kept folders). */
function ProjectList({ range, onOpen, phone }: { range: UsageProjectRange; onOpen: (p: UsageProject) => void; phone: boolean }) {
  const groups = useMemo(() => projectGroups(range), [range]);
  const [open, setOpen] = useState<Record<string, boolean>>({});
  const all = Math.max(1, projectTotal(range.total));
  const top = Math.max(1, ...range.projects.map((p) => projectTotal(p.tokens)), projectTotal(range.not_split));
  const notSplit = projectTotal(range.not_split);
  if (!range.projects.length && !notSplit) return <NoUsage days={range.days} icon="folder" />;
  const row = (p: UsageProject) => {
    const total = projectTotal(p.tokens);
    const color = groupColor(p.group);
    const label = `${projectName(p)}, ${formatTokens(total)}, ${sharePercent(p.share)}`;
    const parts: RowParts = {
      mark: <span className="flex" style={{ color }}><Icon name={KIND_ICON[p.kind]} size={phone ? 14 : 15} /></span>,
      name: <ProjectLabel p={p} />,
      bar: { share: total / top, color },
      tokens: total,
      share: p.share,
      end: <Icon name="chevronRight" size={phone ? 13 : 14} />,
    };
    return (
      <button key={p.key} type="button" onClick={() => onOpen(p)} aria-label={label} className={phone ? ROW_PHONE : ROW_WIDE} style={phone ? undefined : { gridTemplateColumns: COLUMNS }}>
        <RowCells parts={parts} phone={phone} />
      </button>
    );
  };
  const groupHead = (key: "development" | "other", sum: number) => {
    const name = t(key === "development" ? "tokencalendar.group_development" : "tokencalendar.group_other");
    const dot = <span aria-hidden className="inline-block h-2 w-2 shrink-0 rounded-full" style={{ background: groupColor(key) }} />;
    if (phone) {
      return (
        <div key={`h-${key}`} className="flex items-center gap-2 pt-3 pb-1 text-label font-medium text-ink-3">
          {dot}
          <span className="flex-1">{name}</span>
          <span className="tabular-nums">{formatTokens(sum)} · {sharePercent(sum / all)}</span>
        </div>
      );
    }
    return (
      <div key={`h-${key}`} className="grid items-center gap-x-3 pt-3 pb-1 text-label font-medium text-ink-3" style={{ gridTemplateColumns: COLUMNS }}>
        <span className="flex justify-center">{dot}</span>
        <span>{name}</span>
        <span />
        <span className="text-right tabular-nums">{formatTokens(sum)}</span>
        <span className="text-right tabular-nums">{sharePercent(sum / all)}</span>
        <span />
      </div>
    );
  };
  const group = (key: "development" | "other") => {
    const list = groups[key];
    if (!list.length) return null;
    const shown = open[key] ? list : list.slice(0, FIRST);
    const more = list.length - shown.length;
    return [
      groupHead(key, groups.sums[key]),
      ...shown.map(row),
      more > 0 && (
        <button
          key={`more-${key}`}
          type="button"
          onClick={() => setOpen((o) => ({ ...o, [key]: true }))}
          className="block py-1 text-left text-label text-accent-ink"
          style={{ paddingLeft: phone ? 22 : 28 }}
        >
          {t("tokencalendar.projects_more", { count: more })}
        </button>
      ),
    ];
  };
  return (
    <div>
      <div aria-hidden className="mb-1 flex h-1.5 overflow-hidden rounded-full bg-inset" style={{ gap: 2 }}>
        {(["development", "other"] as const).map((g) => groups.sums[g] > 0 && <span key={g} style={{ flex: groups.sums[g] / all, background: groupColor(g) }} />)}
        {groups.sums.unknown + notSplit > 0 && <span style={{ flex: (groups.sums.unknown + notSplit) / all, background: groupColor("not_split") }} />}
      </div>
      {group("development")}
      {group("other")}
      {groups.unknown.map(row)}
      {notSplit > 0 && <QuietRow name={t("tokencalendar.not_split")} tokens={notSplit} share={notSplit / all} top={top} phone={phone} />}
    </div>
  );
}

/** A model's color square: its slot's color, Other's grey. */
function ModelMark({ color }: { color: string }) {
  return (
    <span className="flex justify-center" style={{ width: 14 }}>
      <span aria-hidden className="inline-block shrink-0" style={{ width: 9, height: 9, borderRadius: 3, background: color }} />
    </span>
  );
}

/** A model's hover card: its four kinds, its requests and its cache hit rate, so its tokens say what they are made
 *  of (cache reads, most of the time). */
function ModelTip({ model, phone, id }: { model: UsageModel; phone: boolean; id: string }) {
  const all = Math.max(1, projectTotal(model.tokens));
  const value = (k: UsageKind) => (model.tokens as Record<string, number | undefined>)[k] ?? 0;
  const hit = hitRate(model.tokens);
  return (
    <div
      id={id}
      role="tooltip"
      className="absolute z-[75] w-max rounded-[10px] border border-tooltip-border bg-tooltip-bg px-3 py-2 text-label leading-[1.5] text-tooltip-fg shadow-overlay"
      style={{ left: phone ? 22 : 28, top: "100%", minWidth: 200 }}
    >
      <div className="font-medium">
        {modelLabel(model.key)} <span className="font-mono text-tooltip-muted">{model.key}</span>
      </div>
      <div className="mt-1 grid items-center gap-x-3" style={{ gridTemplateColumns: "1fr auto auto" }}>
        {KINDS.map((k) => (
          <div key={k} className="contents tabular-nums">
            <span className="flex items-center gap-2">
              <span aria-hidden className="inline-block h-2 w-2 shrink-0 rounded-full" style={{ background: USAGE_COLOR[k] }} />
              {t(`machines-usage.kind_${k}`)}
            </span>
            <span className="text-right">{formatTokens(value(k))}</span>
            <span className="text-right text-tooltip-muted">{formatNumber(value(k) / all, { style: "percent", maximumSignificantDigits: 3 })}</span>
          </div>
        ))}
        <span className="text-tooltip-muted">{t("tokencalendar.project_requests")}</span>
        <span className="text-right tabular-nums">{formatNumber(model.tokens.req ?? 0)}</span>
        <span />
        <span className="text-tooltip-muted">{t("tokencalendar.project_cache_hit")}</span>
        <span className="text-right tabular-nums">{hit === undefined ? "—" : formatNumber(hit, { style: "percent", maximumFractionDigits: 1 })}</span>
        <span />
      </div>
    </div>
  );
}

/** By model: the range's columns stacked by model (by day, by the hour for today), then its models, largest first.
 *  The hub gives the week's five largest a slot (a color kept in every range); the rest fold under one grey row that
 *  opens in place, and usage that named no model is last. A row's hover (or a tap) shows what its tokens are. */
function ModelList({ data, range, phone }: { data: UsageProjects; range: UsageProjectRange; phone: boolean }) {
  const [open, setOpen] = useState(false);
  const [tip, setTip] = useState<{ key: string; pinned: boolean } | null>(null);
  const root = useRef<HTMLDivElement>(null);
  const pinned = Boolean(tip?.pinned);
  useEffect(() => {
    if (!pinned) return;
    const onDown = (e: PointerEvent) => {
      if (!(e.target instanceof Node && root.current?.contains(e.target))) setTip(null);
    };
    document.addEventListener("pointerdown", onDown, true);
    return () => document.removeEventListener("pointerdown", onDown, true);
  }, [pinned]);
  const models = range.models ?? [];
  if (!models.length) return <NoUsage days={range.days} icon="layers" />;
  const named = models.filter((m) => m.slot > 0);
  const others = models.filter((m) => m.slot === 0 && m.key !== "");
  const unknown = models.find((m) => m.key === "");
  const otherTokens = others.reduce((s, m) => s + projectTotal(m.tokens), 0);
  const otherShare = others.reduce((s, m) => s + m.share, 0);
  const top = Math.max(1, ...named.map((m) => projectTotal(m.tokens)), otherTokens, unknown ? projectTotal(unknown.tokens) : 0);
  const rowClass = phone ? ROW_PHONE : ROW_WIDE;
  const rowStyle = phone ? undefined : { gridTemplateColumns: COLUMNS };
  const row = (m: UsageModel, indent: boolean) => {
    const total = projectTotal(m.tokens);
    const color = modelColor(m.slot);
    const id = `token-model-tip-${m.key}`;
    const shown = tip?.key === m.key;
    const hover = (on: boolean) => {
      if (pinned) return;
      setTip(on ? { key: m.key, pinned: false } : null);
    };
    const parts: RowParts = {
      mark: <ModelMark color={color} />,
      name: (
        <span className="block truncate text-ink" title={m.key} style={indent ? { paddingLeft: 14 } : undefined}>
          {modelLabel(m.key)}
        </span>
      ),
      bar: { share: total / top, color },
      tokens: total,
      share: m.share,
    };
    return (
      <div key={m.key} className="relative">
        <button
          type="button"
          aria-label={`${modelLabel(m.key)}, ${formatTokens(total)}, ${sharePercent(m.share)}`}
          aria-describedby={shown ? id : undefined}
          onClick={() => setTip(shown && tip?.pinned ? null : { key: m.key, pinned: true })}
          onMouseEnter={() => hover(true)}
          onMouseLeave={() => hover(false)}
          onFocus={() => hover(true)}
          onBlur={() => hover(false)}
          onKeyDown={(e) => e.key === "Escape" && shown && setTip(null)}
          className={rowClass}
          style={rowStyle}
        >
          <RowCells parts={parts} phone={phone} />
        </button>
        {shown && <ModelTip model={m} phone={phone} id={id} />}
      </div>
    );
  };
  const chevron = <Icon name="chevronRight" size={phone ? 13 : 14} style={{ transform: open ? "rotate(-90deg)" : "rotate(90deg)" }} />;
  return (
    <div ref={root}>
      <ModelColumns data={data} days={range.days} />
      {named.map((m) => row(m, false))}
      {others.length > 0 && (
        <button type="button" aria-expanded={open} onClick={() => setOpen((o) => !o)} className={rowClass} style={rowStyle}>
          <RowCells
            phone={phone}
            parts={{
              mark: <ModelMark color={MODEL_OTHER} />,
              name: <span className="block truncate text-ink-3">{t("tokencalendar.other_models", { count: others.length })}</span>,
              bar: { share: otherTokens / top, color: MODEL_OTHER },
              tokens: otherTokens,
              share: otherShare,
              end: chevron,
            }}
          />
        </button>
      )}
      {open && others.map((m) => row(m, true))}
      {unknown && (
        <QuietRow
          name={t("tokencalendar.project_unknown_model")}
          note={t("tokencalendar.unknown_model_note")}
          tokens={projectTotal(unknown.tokens)}
          share={unknown.share}
          top={top}
          phone={phone}
        />
      )}
    </div>
  );
}

/** By project's two views: projects or models (#23284), as the Overview's "By computer | By model" switches. */
type ShareView = "projects" | "models";

function ViewTabs({ value, onChange }: { value: ShareView; onChange: (v: ShareView) => void }) {
  return (
    <h2 className="flex gap-3 text-label font-medium">
      {(["projects", "models"] as const).map((v) => (
        <button key={v} type="button" aria-pressed={value === v} onClick={() => onChange(v)} className={value === v ? "text-ink" : "text-ink-3 hover:text-ink-2"}>
          {t(v === "projects" ? "tokencalendar.by_project" : "tokencalendar.by_model")}
        </button>
      ))}
    </h2>
  );
}

/** The page's By project section: By project | By model (an older hub's answer has no models: By project alone), the
 *  range picker both share, and the list; null from an older hub. */
export function ProjectsSection({ data, range, onRange, onOpen }: { data: UsageProjects; range: number; onRange: (i: number) => void; onOpen: (p: UsageProject) => void }) {
  const phone = useMedia(SHEET_QUERY);
  const [view, setView] = useState<ShareView>("projects");
  const models = hasModels(data);
  const shown = models ? view : "projects";
  const r = data.ranges[range] ?? data.ranges[data.ranges.length - 1];
  return (
    <section className="mt-5" data-token-projects>
      <div className="mb-1.5 flex items-center justify-between gap-3 px-1">
        {models ? <ViewTabs value={shown} onChange={setView} /> : <h2 className="text-label font-medium text-ink-3">{t("tokencalendar.by_project")}</h2>}
        {!phone && <RangePicker value={range} onChange={onRange} />}
      </div>
      <div className="rounded-card bg-surface px-4 py-3 shadow-card" data-token-share-view={shown}>
        {phone && (
          <div className="mb-2">
            <RangePicker value={range} onChange={onRange} />
          </div>
        )}
        {shown === "models" ? <ModelList data={data} range={r} phone={phone} /> : <ProjectList range={r} onOpen={onOpen} phone={phone} />}
      </div>
    </section>
  );
}

// ---- one project ----

function Card({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section className="mt-5 min-w-0">
      <h2 className="mb-1.5 px-1 text-label font-medium text-ink-3">{title}</h2>
      <div className="rounded-card bg-surface px-4 py-3 shadow-card">{children}</div>
    </section>
  );
}

/** Rows of a name, a bar against the largest and the number, the three edges lined up. */
function Parts({ rows }: { rows: { key: string; name: React.ReactNode; tokens: ProjectTokens }[] }) {
  const top = Math.max(1, ...rows.map((r) => projectTotal(r.tokens)));
  return (
    <div className="grid items-center gap-x-3 gap-y-2" style={{ gridTemplateColumns: "auto minmax(48px, 1fr) auto" }}>
      {rows.map((r) => (
        <div key={r.key} className="contents">
          <span className="flex min-w-0 items-center gap-2 text-meta text-ink">{r.name}</span>
          <Bar share={projectTotal(r.tokens) / top} color="var(--accent)" />
          <span className="text-right text-label text-ink-3 tabular-nums">{formatTokens(projectTotal(r.tokens))}</span>
        </div>
      ))}
    </div>
  );
}

const utc = (date: string) => new Date(`${date}T00:00:00Z`);
const hourName = (h: number) => formatDate(Date.UTC(2024, 0, 1, h), { hour: "numeric", timeZone: "UTC" });

/** One column of a chart by day or hour: its day (and hour), its axis label, its tokens and, stacked (By model), its
 *  parts bottom first. */
interface Column {
  key: string;
  day: string;
  hour: string;
  axis: string;
  value: number;
  parts?: { value: number; color: string }[];
}

/** A day's column, its day named as the page names days (today as "Today"). */
function dayColumn(date: string, today: boolean, value: number): Column {
  const day = today ? t("tokencalendar.today") : formatDate(utc(date), { month: "short", day: "numeric", weekday: "short", timeZone: "UTC" });
  const axis = today ? t("tokencalendar.today") : formatDate(utc(date), { month: "numeric", day: "numeric", timeZone: "UTC" });
  return { key: date, day, hour: "", axis, value };
}

/** An hour of today's column. */
function hourColumn(at: number, hour: number, value: number): Column {
  return { key: String(at), day: t("tokencalendar.today"), hour: hourName(hour), axis: hour % 6 === 0 ? hourName(hour) : "", value };
}

/** Columns against the largest, and a line over them with one's day (or hour) and tokens: the largest's at first, then
 *  the one hovered or tapped (kept until another is). dense: an hour a column (today). A stacked column dims as a
 *  whole when it is not the one the line names. */
function ColumnChart({ cols, dense }: { cols: Column[]; dense: boolean }) {
  const [picked, setPicked] = useState<string | null>(null);
  const [hovered, setHovered] = useState<string | null>(null);
  const top = Math.max(1, ...cols.map((c) => c.value));
  const largest = cols.reduce<Column | undefined>((a, c) => (!a || c.value > a.value ? c : a), undefined);
  const shown = cols.find((c) => c.key === hovered) ?? cols.find((c) => c.key === picked) ?? largest;
  const line = (c: Column) =>
    c.hour ? t("tokencalendar.hour_line", { day: c.day, hour: c.hour, tokens: formatTokens(c.value) }) : t("tokencalendar.day_line", { day: c.day, tokens: formatTokens(c.value) });
  const gap = dense ? 3 : 10;
  return (
    <div>
      <div className="mb-2 text-meta text-ink-2 tabular-nums" aria-live="polite" style={{ minHeight: "1.25em" }} data-token-project-line>
        {shown && shown.value > 0 && line(shown)}
      </div>
      <div className="flex items-end" style={{ height: 110, gap }} onMouseLeave={() => setHovered(null)}>
        {cols.map((c) => {
          const on = shown?.key === c.key;
          const height = `${Math.max(c.value > 0 ? 2 : 0, (100 * c.value) / top)}%`;
          return (
            <button
              key={c.key}
              type="button"
              aria-label={line(c)}
              aria-pressed={on}
              onClick={() => setPicked(c.key)}
              onMouseEnter={() => setHovered(c.key)}
              onFocus={() => setHovered(c.key)}
              onBlur={() => setHovered(null)}
              className="flex h-full min-w-0 flex-1 flex-col justify-end"
            >
              {c.parts ? (
                <span
                  className="flex w-full overflow-hidden"
                  style={{ height, flexDirection: "column-reverse", gap: 1, borderRadius: "4px 4px 2px 2px", opacity: on ? 1 : 0.6 }}
                >
                  {c.parts.map((p, i) => p.value > 0 && <span key={i} style={{ flex: p.value / Math.max(1, c.value), background: p.color }} />)}
                </span>
              ) : (
                <span
                  className="block w-full"
                  style={{
                    height,
                    borderRadius: "4px 4px 2px 2px",
                    background: on ? "var(--accent)" : "color-mix(in srgb, var(--accent) 55%, transparent)",
                  }}
                />
              )}
            </button>
          );
        })}
      </div>
      <div aria-hidden className="mt-1 flex text-submeta text-ink-3" style={{ gap }}>
        {cols.map((c) => (
          <span key={c.key} className="min-w-0 flex-1 truncate text-center" style={{ overflow: "visible" }}>
            {c.axis}
          </span>
        ))}
      </div>
    </div>
  );
}

/** A project's by day (by the hour for today). */
function Columns({ detail, days }: { detail: UsageProjectDetail; days: number }) {
  const cols =
    days === 1
      ? detail.hours.map((h) => hourColumn(h.t, h.hour, projectTotal(h.tokens)))
      : detail.days.slice(-days).map((d, i, all) => dayColumn(d.date, i === all.length - 1, projectTotal(d.tokens)));
  return <ColumnChart cols={cols} dense={days === 1} />;
}

/** By model's columns (#23284): the range's days (today's hours), each stacked by slot, the five slots' models from
 *  the bottom and Other on top. Nothing from an answer without them. */
function ModelColumns({ data, days }: { data: UsageProjects; days: number }) {
  const parts = (slots: number[]) => [...slots.slice(1).map((v, i) => ({ value: v, color: modelColor(i + 1) })), { value: slots[0] ?? 0, color: MODEL_OTHER }];
  const sum = (slots: number[]) => slots.reduce((s, v) => s + v, 0);
  const cols: Column[] =
    days === 1
      ? (data.model_hours ?? []).map((h) => ({ ...hourColumn(h.t, h.hour, sum(h.slots)), parts: parts(h.slots) }))
      : (data.model_days ?? []).slice(-days).map((d, i, all) => ({ ...dayColumn(d.date, i === all.length - 1, sum(d.slots)), parts: parts(d.slots) }));
  if (!cols.length) return null;
  return (
    <div className="mb-2">
      <ColumnChart cols={cols} dense={days === 1} />
    </div>
  );
}

function Stat({ label, value, good }: { label: string; value: string; good?: boolean }) {
  return (
    <div className="min-w-0">
      <div className="truncate text-label text-ink-3">{label}</div>
      <div className={good ? "text-card-title font-semibold text-green tabular-nums" : "text-card-title font-semibold text-ink tabular-nums"}>{value}</div>
    </div>
  );
}

/** One project's breakdown: what it is, its totals for the range, by day, by computer, Agent, model and launcher,
 *  and its worktrees and folders. */
/** The launchers' display names (Settings › Models, GET /launchers), read once a page: a launcher without one, or
 *  before the list comes (or from a hub that will not give it), shows its name. */
function useLauncherNames(): Record<string, string> {
  const [names, setNames] = useState<Record<string, string>>({});
  useEffect(() => {
    let live = true;
    loadLaunchers<{ name: string; display_name?: string }>().then(
      (r) => live && setNames(Object.fromEntries(r.launchers.filter((l) => l.display_name?.trim()).map((l) => [l.name, l.display_name!.trim()]))),
      () => {},
    );
    return () => {
      live = false;
    };
  }, []);
  return names;
}

export function ProjectDetail({ project, range, onRange }: { project: UsageProject; range: number; onRange: (i: number) => void }) {
  const [detail, setDetail] = useState<UsageProjectDetail | null>(null);
  const [failed, setFailed] = useState(false);
  const phone = useMedia(SHEET_QUERY);
  const launcherNames = useLauncherNames();
  useEffect(() => {
    let live = true;
    const read = () =>
      fetchUsageProjectDetail(project.key).then(
        (d) => {
          if (!live) return;
          setDetail(d);
          setFailed(false);
        },
        () => live && setFailed(true),
      );
    read();
    const onVisible = () => document.visibilityState === "visible" && read();
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      live = false;
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [project.key]);
  if (!detail) return failed ? <p className="py-10 text-center text-meta text-ink-3">{t("tokencalendar.failed")}</p> : <Loading />;
  const b = detail.ranges[range] ?? detail.ranges[detail.ranges.length - 1];
  const p = detail.project;
  const all = Math.max(1, projectTotal(b.total));
  const value = (k: UsageKind) => (b.total as Record<string, number | undefined>)[k] ?? 0;
  const breakdown = [
    b.machines.length > 0 && (
      <Card key="m" title={t("tokencalendar.by_computer_plain")}>
        <Parts rows={b.machines.map((m) => ({ key: m.key, name: <span className="truncate">{m.name || t("tokencalendar.removed_computer")}</span>, tokens: m.tokens }))} />
      </Card>
    ),
    b.agents.length > 0 && (
      <Card key="a" title={t("tokencalendar.by_agent_plain")}>
        <Parts
          rows={b.agents.map((a: UsagePart) => ({
            key: a.key || "-",
            name: a.key ? (
              <>
                <AgentMark agent={a.key} size={14} decorative />
                <span className="truncate">{agentName(a.key)}</span>
              </>
            ) : (
              <span className="truncate text-ink-3">{t("tokencalendar.not_split")}</span>
            ),
            tokens: a.tokens,
          }))}
        />
      </Card>
    ),
    b.models.length > 0 && (
      <Card key="mo" title={t("tokencalendar.by_model")}>
        <Parts rows={b.models.map((m) => ({ key: m.key, name: <span className="truncate" title={m.key}>{m.key ? modelLabel(m.key) : t("tokencalendar.project_unknown_model")}</span>, tokens: m.tokens }))} />
      </Card>
    ),
    b.launchers.length > 0 && (
      <Card key="l" title={t("tokencalendar.by_launcher")}>
        <Parts
          rows={b.launchers.map((l) => ({
            key: l.key || "-",
            name: (
              <span className="truncate" title={l.key && launcherNames[l.key] ? l.key : undefined}>
                {l.key ? launcherNames[l.key] ?? l.key : t("tokencalendar.launcher_terminal")}
              </span>
            ),
            tokens: l.tokens,
          }))}
        />
      </Card>
    ),
  ].filter(Boolean);
  const placeTop = Math.max(1, ...b.places.map((pl) => projectTotal(pl.tokens)));
  return (
    <div data-token-project={p.key}>
      <div className="rounded-card bg-surface px-4 py-3 shadow-card">
        <div className="flex items-center gap-2">
          <span className="shrink-0" style={{ color: groupColor(p.group) }}>
            <Icon name={KIND_ICON[p.kind]} size={17} />
          </span>
          {p.host && <span className="text-label text-ink-3">{p.host}</span>}
          {p.machines > 1 && (
            <span className="flex items-center gap-0.5 text-label text-ink-3 tabular-nums">
              <Icon name="machine" size={12} />
              {t("tokencalendar.project_computers", { count: p.machines })}
            </span>
          )}
          <span className="flex-1" />
          {!phone && <RangePicker value={range} onChange={onRange} />}
        </div>
        {phone && (
          <div className="mt-2">
            <RangePicker value={range} onChange={onRange} />
          </div>
        )}
        <div className="mt-2 flex flex-wrap items-end gap-y-2" style={{ columnGap: 28 }}>
          <div className="text-2xl font-semibold text-ink tabular-nums">
            {formatTokens(projectTotal(b.total))}
          </div>
          <Stat label={t("tokencalendar.project_share")} value={sharePercent(b.share)} />
          <Stat label={t("tokencalendar.project_requests")} value={formatNumber(b.total.req ?? 0)} />
          <Stat label={t("tokencalendar.project_cache_hit")} value={formatNumber(b.cache_hit, { style: "percent", maximumFractionDigits: 0 })} good={b.cache_hit >= 0.8} />
        </div>
        <div className="mt-3 flex h-1.5 overflow-hidden rounded-full bg-inset">
          {KINDS.map((k) => (
            <span key={k} style={{ width: `${(100 * value(k)) / all}%`, background: USAGE_COLOR[k] }} />
          ))}
        </div>
        <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-label text-ink-2">
          {KINDS.map((k) => (
            <span key={k} className="flex items-center gap-1.5">
              <span aria-hidden className="inline-block h-2 w-2 shrink-0 rounded-full" style={{ background: USAGE_COLOR[k] }} />
              {t(`machines-usage.kind_${k}`)} {formatNumber(value(k) / all, { style: "percent", maximumSignificantDigits: 2 })}
            </span>
          ))}
        </div>
      </div>
      <Card title={t(range === 0 ? "tokencalendar.by_hour_plain" : "tokencalendar.each_day")}>
        <Columns detail={detail} days={PROJECT_RANGES[range] ?? 7} />
      </Card>
      {b.places.length > 0 && phone && (
        <Card title={t("tokencalendar.project_places")}>
          {b.places.map((pl) => (
            <div key={`${pl.machine}\u0000${pl.place}`} className="py-1.5">
              <span className="flex items-center gap-2 text-meta">
                <span className="flex shrink-0" style={{ color: "var(--accent)" }} title={pl.worktree ? t("tokencalendar.project_worktree") : undefined}>
                  <Icon name={pl.worktree ? "branch" : "folder"} size={14} />
                </span>
                <span className="min-w-0 flex-1 break-all text-ink">{pl.place}</span>
                <span className="shrink-0 text-label text-ink-3 tabular-nums">{formatTokens(projectTotal(pl.tokens))}</span>
              </span>
              <span className="block text-submeta text-ink-3" style={{ marginLeft: 22 }}>{pl.machine_name || t("tokencalendar.removed_computer")}</span>
              <span className="mt-1 block" style={{ marginLeft: 22 }}><Bar share={projectTotal(pl.tokens) / placeTop} color="var(--accent)" /></span>
            </div>
          ))}
        </Card>
      )}
      {b.places.length > 0 && !phone && (
        <Card title={t("tokencalendar.project_places")}>
          <div className="grid items-center gap-x-3 gap-y-2" style={{ gridTemplateColumns: "auto minmax(0, 1.6fr) minmax(48px, 1fr) auto" }}>
            {b.places.map((pl) => (
              <div key={`${pl.machine}\u0000${pl.place}`} className="contents">
                <span className="flex" style={{ color: "var(--accent)" }} title={pl.worktree ? t("tokencalendar.project_worktree") : undefined}>
                  <Icon name={pl.worktree ? "branch" : "folder"} size={14} />
                </span>
                <span className="flex min-w-0 items-center gap-1.5 text-meta">
                  <span className="truncate text-ink">{pl.place}</span>
                  <span className="shrink-0 text-submeta text-ink-3">{pl.machine_name || t("tokencalendar.removed_computer")}</span>
                </span>
                <Bar share={projectTotal(pl.tokens) / placeTop} color="var(--accent)" />
                <span className="text-right text-label text-ink-3 tabular-nums">{formatTokens(projectTotal(pl.tokens))}</span>
              </div>
            ))}
          </div>
        </Card>
      )}
      <div className={phone ? "" : "grid grid-cols-2 gap-x-3"}>{breakdown}</div>
    </div>
  );
}

/** The dialog's title while a project is open: back to the list, and the project's name. */
export function ProjectTitle({ project, onBack }: { project: UsageProject; onBack: () => void }) {
  return (
    <span className="flex min-w-0 items-center gap-1.5">
      <button type="button" onClick={onBack} aria-label={t("tokencalendar.project_back")} title={t("tokencalendar.project_back")} className="flex shrink-0 text-ink-3">
        <Icon name="chevronLeft" size={16} />
      </button>
      <span className="truncate">{projectName(project)}</span>
    </span>
  );
}
