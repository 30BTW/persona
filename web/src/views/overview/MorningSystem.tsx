// The morning glance's right column (views/Home.tsx): the computers, the tokens, the knowledge base and Persona's own
// running, each one of Overview's sections Arrange moves and hides (lib/overview-cards.ts). Read from what the hub already
// serves: /metrics and each computer's day of samples, /usage/days and the usage windows, the knowledge lists, the
// routines, the extensions and the hub's update status. Nothing here changes anything.
import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { formatDate, t } from "../../i18n";
import { api, ApiError, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { listExtensions, isProblem, type HubExtension } from "../../lib/extensions";
import { hubUpdate, type HubUpdateStatus } from "../../lib/hub-update";
import { LIST_KINDS, type KBEntry, type KBKind, type KBList } from "../../lib/kb";
import { formatRpm, formatTps, isMachineLive, useLiveRate } from "../../lib/live-rate";
import { useMachineMetrics } from "../../lib/machine-metrics";
import { useShownManager } from "../../lib/manager-choice";
import { machineWithHub } from "../../lib/mesh";
import { href, onLinkClick, type Route } from "../../lib/router";
import { lastRunText, nextText, type Task } from "../../lib/routines";
import { formatTokens } from "../../lib/tokens";
import { ago } from "../../lib/format";
import { useStore } from "../../lib/store";
import { dayTotal, fetchUsageDays, type UsageDay } from "../../lib/usage-history";
import { displayUsageAccounts, remainingTone, tightestRemaining, useUsageWindows } from "../../lib/usage-windows";
import type { Machine } from "../../lib/types";
import { cx } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { lazyDialog } from "../LazyOverlay";
import { clock, loadTone, Quiet, Rule } from "./MorningParts";
import { KBStatsSummary } from "./KBStatsSummary";
import { kbCountsPending, kbPendingRetryDelay, type KBStats } from "./kb-stats";
import { FleetCpuChart } from "./charts/FleetCpuChart";
import { PushGradingChart } from "./charts/PushGradingChart";
import { TodoStatusChart } from "./charts/TodoStatusChart";
import { TokenWeekChart } from "./charts/TokenWeekChart";
import { tokenWeekBuckets } from "./charts/token-week";
import { useFleetCpu } from "./charts/use-fleet-cpu";

const pct = (used?: number, total?: number) => (used !== undefined && total ? Math.round((used / total) * 100) : undefined);
const HubErrorSummary = lazyDialog(() => import("./HubErrorSummaryDialog").then((m) => m.HubErrorSummaryDialog));

/** A day of a computer's CPU as a filled line, `w` wide; nothing until its samples are in. */
function DayLine({ points, alarm }: { points: number[]; alarm: boolean }) {
  if (points.length < 2) return <span className="min-w-0 flex-1" />;
  const w = 150, h = 28;
  const xy = points.map((p, i) => `${((i * w) / (points.length - 1)).toFixed(1)},${(h - (Math.min(100, Math.max(0, p)) * h) / 100).toFixed(1)}`).join(" ");
  const color = alarm ? "var(--red)" : "var(--accent)";
  return (
    <svg aria-hidden viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" className="h-7 min-w-0 flex-1">
      <polygon points={`0,${h} ${xy} ${w},${h}`} fill={color} opacity={0.12} />
      <polyline points={xy} fill="none" stroke={color} strokeWidth={1.5} strokeLinejoin="round" vectorEffect="non-scaling-stroke" />
    </svg>
  );
}

export function Computers({ machines, offlineText }: { machines: Machine[]; offlineText: (m: Machine) => string }) {
  const { metrics } = useMachineMetrics();
  const live = useLiveRate();
  const latest = useMemo(() => new Map((metrics ?? []).map((m) => [m.machine_id, m.latest])), [metrics]);
  const liveByMachine = useMemo(
    () => new Map((live.report?.machines ?? []).map((m) => [m.machine, m])),
    [live.report],
  );
  const online = machines.filter((m) => m.online);
  // one 24 h read per online computer, shared by the fleet line chart and each row's DayLine
  const day = useFleetCpu(online.map((m) => m.id));
  const basisNote = t("machines-usage.live_basis_note");
  return (
    <section>
      <Rule title={t("overview-morning.computers")} count={`${online.length}/${machines.length}`} link={{ to: { name: "machines" }, label: t("overview-morning.monitor") }} />
      <FleetCpuChart machines={machines} cpuByMachine={day} />
      {machines.map((m) => {
        const to: Route = { name: "machine", mid: m.id };
        const l = latest.get(m.id);
        const lr = liveByMachine.get(m.id);
        const values = [
          [t("overview-morning.cpu"), l?.cpu !== undefined ? Math.round(l.cpu) : undefined],
          [t("overview-morning.memory"), pct(l?.mem_used, l?.mem_total)],
          [t("overview-morning.disk"), pct(l?.disk_used, l?.disk_total)],
        ] as const;
        return (
          <a key={m.id} href={href(to)} onClick={(e) => onLinkClick(e, to)} data-computer-row={m.id} className="block border-t border-line py-2.5 hover:bg-hover">
            <div className={cx("flex gap-3", m.online ? "items-center" : "items-start")}>
              <span aria-hidden className={cx("size-2 shrink-0 rounded-full", m.online ? "bg-green" : "mt-1 bg-line-strong")} />
              {m.online ? (
                <>
                  <span className="min-w-0 w-24 shrink-0" title={machineWithHub(m.id, machines)}>
                    <span className="block truncate text-card-title font-medium text-ink">{machineWithHub(m.id, machines)}</span>
                    <span className="block truncate text-submeta text-ink-3">{t("overview-morning.cpu_day")}</span>
                  </span>
                  <DayLine points={(day[m.id] ?? []).map((p) => p.cpu)} alarm={(l?.cpu ?? 0) >= 90} />
                  <span className="flex w-20 shrink-0 flex-col">
                    {values.map(([label, v]) => (
                      <span key={label} className="flex justify-between gap-2 text-submeta">
                        <span className="text-ink-3">{label}</span>
                        <span className={cx("font-mono font-semibold tabular-nums", v === undefined ? "text-ink-3" : loadTone(v))}>{v === undefined ? "–" : `${v}%`}</span>
                      </span>
                    ))}
                  </span>
                </>
              ) : (
                <div className="min-w-0 flex-1">
                  <span data-computer-name className="block break-words text-card-title font-medium text-ink-3">{machineWithHub(m.id, machines)}</span>
                  <span data-computer-offline className="mt-0.5 block min-w-0 whitespace-normal break-words text-tree-row text-ink-3">{offlineText(m)}</span>
                </div>
              )}
            </div>
            {m.online && isMachineLive(lr) && lr && (
              <div
                className="mt-1 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 pl-5 text-submeta text-ink-2 tabular-nums"
                data-computer-live-rate={m.id}
                title={basisNote}
              >
                <span aria-hidden className="size-1.5 shrink-0 rounded-full bg-green" />
                <span className="font-mono font-medium text-ink">{t("overview-morning.live_tps", { n: formatTps(lr.latest_tps) })}</span>
                <span aria-hidden className="text-ink-3">·</span>
                <span className="font-mono">{t("overview-morning.live_rpm", { n: formatRpm(lr.latest_rpm) })}</span>
                {lr.active_sessions > 0 && (
                  <>
                    <span aria-hidden className="text-ink-3">·</span>
                    <span className="truncate text-ink-3">{t("overview-morning.live_sessions", { count: lr.active_sessions })}</span>
                  </>
                )}
              </div>
            )}
          </a>
        );
      })}
    </section>
  );
}

type TokenCounts = Omit<UsageDay, "date">;
type UsagePart = { key: string; name?: string; tokens: TokenCounts };
type UsageDayAnswer = { usage: { date: string; total: TokenCounts; machines?: UsagePart[] | null; models?: UsagePart[] | null } };
const partTotal = (t: TokenCounts) => dayTotal({ date: "", ...t });

/** Yesterday's tokens by computer or by model (GET /usage/day, the hub's `usage_day`): the three largest, each a bar of
 *  its share. Nothing from a hub without it. */
function YesterdayParts() {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const manager = useShownManager();
  const scope = JSON.stringify([owner, manager]);
  const has = useStore((st) => st.features.includes("usage_day"));
  const [state, setState] = useState<{ scope: string; day: UsageDayAnswer["usage"] | null }>({ scope, day: null });
  const [by, setBy] = useState<"machines" | "models">("machines");
  const generation = useRef(0);
  const scopeRef = useRef(scope);
  scopeRef.current = scope;
  useEffect(() => {
    if (!has) {
      setState((s) => (s.day ? { scope, day: null } : s));
      return;
    }
    let cancelled = false;
    const controller = new AbortController();
    const reqOwner = owner;
    const reqScope = scope;
    const req = ++generation.current;
    setState((s) => (s.scope === reqScope ? s : { scope: reqScope, day: null }));
    void api<UsageDayAnswer>("/usage/day", { signal: controller.signal }).then(
      (r) => {
        if (
          cancelled ||
          controller.signal.aborted ||
          req !== generation.current ||
          scopeRef.current !== reqScope ||
          credentialOwner() !== reqOwner
        ) return;
        setState({ scope: reqScope, day: r.usage });
      },
      () => {},
    );
    return () => {
      cancelled = true;
      generation.current += 1;
      controller.abort();
    };
  }, [has, owner, manager, scope]);
  const day = has && state.scope === scope ? state.day : null;
  const parts = day?.[by] ?? [];
  const total = day ? partTotal(day.total) : 0;
  if (!has || !day || total === 0 || parts.length === 0) return null;
  return (
    <div className="mt-3">
      <div className="mb-1.5 flex gap-3 text-label">
        {(["machines", "models"] as const).map((k) => (
          <button key={k} type="button" aria-pressed={by === k} onClick={() => setBy(k)} className={cx("font-medium", by === k ? "text-ink" : "text-ink-3 hover:text-ink-2")}>
            {t(k === "machines" ? "overview-morning.by_computer" : "overview-morning.by_model")}
          </button>
        ))}
      </div>
      {parts.slice(0, 3).map((p) => {
        const n = partTotal(p.tokens);
        return (
          <div key={p.key} className="flex items-center gap-2.5 py-1 text-tree-row">
            <span className="w-24 shrink-0 truncate text-ink-2">{p.name || p.key}</span>
            <span className="h-1 min-w-0 flex-1 overflow-hidden rounded-full bg-field"><i className="block h-full rounded-full bg-accent" style={{ width: `${Math.max(2, Math.round((n / total) * 100))}%` }} /></span>
            <span className="w-14 shrink-0 text-right font-mono text-ink-2 tabular-nums">{formatTokens(n)}</span>
          </div>
        );
      })}
    </div>
  );
}

/** Yesterday's tokens, against the six days before it, as the seven-day stacked chart; then each account's room left and when it resets. */
export function Tokens() {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const manager = useShownManager();
  const scope = JSON.stringify([owner, manager]);
  const [state, setState] = useState<{ scope: string; days: UsageDay[] | null }>({ scope, days: null });
  const live = useLiveRate();
  const generation = useRef(0);
  const scopeRef = useRef(scope);
  scopeRef.current = scope;
  useEffect(() => {
    let cancelled = false;
    let activeController: AbortController | null = null;
    const reqOwner = owner;
    const reqScope = scope;
    setState((s) => (s.scope === reqScope ? s : { scope: reqScope, days: null }));
    const read = () => {
      activeController?.abort();
      const controller = new AbortController();
      activeController = controller;
      const req = ++generation.current;
      void fetchUsageDays(8, controller.signal).then(
        (r) => {
          if (
            cancelled ||
            controller.signal.aborted ||
            req !== generation.current ||
            scopeRef.current !== reqScope ||
            credentialOwner() !== reqOwner
          ) return;
          setState({ scope: reqScope, days: r.days ?? [] });
        },
        () => {},
      );
    };
    read();
    const every = setInterval(read, 10 * 60_000);
    return () => {
      cancelled = true;
      generation.current += 1;
      activeController?.abort();
      clearInterval(every);
    };
  }, [owner, manager, scope]);
  const days = state.scope === scope ? state.days : null;
  const accounts = displayUsageAccounts(useUsageWindows()).filter((a) => a.windows.length);
  // the same seven buckets feed the headline comparison and the stacked chart (charts/token-week.ts)
  const buckets = useMemo(() => tokenWeekBuckets(days), [days]);
  const last = buckets[6]?.total ?? 0;
  const before = buckets.slice(0, 6).map((d) => d.total);
  const average = before.reduce((a, b) => a + b, 0) / Math.max(1, before.length);
  const change = average > 0 ? Math.round(((last - average) / average) * 100) : 0;
  const showLive = Boolean(live.report && live.supported && live.report.state === "live");
  return (
    <section>
      <Rule title={t("overview-morning.tokens")} link={{ to: { name: "machines" }, label: t("overview-morning.usage") }} />
      {showLive && live.report && (
        <a
          href={href({ name: "machines" })}
          onClick={(e) => onLinkClick(e, { name: "machines" })}
          data-overview-live-rate
          title={t("machines-usage.live_basis_note")}
          className="mb-2.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 rounded-control bg-inset px-2.5 py-1.5 text-tree-row text-ink-2 tabular-nums hover:bg-hover"
        >
          <span aria-hidden className="size-1.5 shrink-0 rounded-full bg-green" />
          <span className="font-medium text-green">{t("overview-morning.live_now")}</span>
          <span className="font-mono font-semibold text-ink">{t("overview-morning.live_tps", { n: formatTps(live.report.latest_tps) })}</span>
          <span aria-hidden className="text-ink-3">·</span>
          <span className="font-mono">{t("overview-morning.live_rpm", { n: formatRpm(live.report.latest_rpm) })}</span>
          {live.report.active_sessions > 0 && (
            <>
              <span aria-hidden className="text-ink-3">·</span>
              <span className="text-label text-ink-3">{t("overview-morning.live_sessions", { count: live.report.active_sessions })}</span>
            </>
          )}
        </a>
      )}
      {days && (
        <>
          <div className="mb-2.5 flex flex-wrap items-baseline gap-x-2.5">
            <span className="text-xl font-semibold tracking-tight text-ink tabular-nums">{t("overview-morning.tokens_yesterday", { amount: formatTokens(last) })}</span>
            {Math.abs(change) >= 5 && <span className={cx("text-tree-row", change > 0 ? "text-orange" : "text-ink-3")}>{t(change > 0 ? "overview-morning.vs_week_up" : "overview-morning.vs_week_down", { pct: Math.abs(change) })}</span>}
          </div>
          <TokenWeekChart buckets={buckets} />
          <YesterdayParts />
        </>
      )}
      {accounts.slice(0, 3).map((a) => {
        const tight = tightestRemaining(a);
        const left = Math.round(tight.remaining);
        const tone = remainingTone(tight.remaining, tight.reserve);
        const resets = a.windows.map((w) => w.resets_at).filter((x): x is string => Boolean(x)).sort()[0];
        const color = tone === "red" ? "text-red" : tone === "orange" ? "text-orange" : "text-ink-2";
        return (
          <div key={a.id} className="mt-2.5 flex items-center gap-2.5 text-tree-row">
            <span className="w-16 shrink-0 truncate text-ink-2">{a.name}</span>
            <span className="h-1 min-w-0 flex-1 overflow-hidden rounded-full bg-field">
              <i className={cx("block h-full rounded-full", tone === "red" ? "bg-red" : tone === "orange" ? "bg-orange" : "bg-ink-3")} style={{ width: `${100 - left}%` }} />
            </span>
            <span className={cx("shrink-0 font-mono font-semibold tabular-nums", color)}>{t("overview-morning.left", { pct: left })}</span>
            {resets && <span className="hidden shrink-0 text-label text-ink-3 sm:inline">{t("overview-morning.resets", { time: formatDate(resets, { weekday: "short", hour: "2-digit", minute: "2-digit" }) })}</span>}
          </div>
        );
      })}
    </section>
  );
}

const KB_ICON: Record<KBKind, IconName> = { projects: "layers", topics: "light", chats: "chat", people: "person", docs: "read", meetings: "video", events: "calendar", recordings: "mic" };

/** The knowledge base's last day: how many entries changed and the newest three. Read once when Overview opens. */
interface KBRecentResponse {
  count: number;
  items: Pick<KBEntry, "kind" | "id" | "name" | "updated">[];
}

export function Knowledge() {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const manager = useShownManager();
  const scope = JSON.stringify([owner, manager]);
  const [recentState, setRecentState] = useState<{ scope: string; recent: KBRecentResponse | null }>({ scope, recent: null });
  const hasStats = useStore((st) => st.features.includes("kb_stats"));
  const [statsState, setStatsState] = useState<{ scope: string; stats: KBStats | null }>({ scope, stats: null });
  const scopeRef = useRef(scope);
  scopeRef.current = scope;
  const statsSeqRef = useRef(0);
  const recentSeqRef = useRef(0);
  useEffect(() => {
    if (!hasStats) {
      setStatsState((s) => (s.stats ? { scope, stats: null } : s));
      return;
    }
    let alive = true;
    let pendingAttempt = 0;
    let retry: ReturnType<typeof setTimeout> | undefined;
    let activeCtrl: AbortController | null = null;
    const reqOwner = owner;
    const reqScope = scope;
    setStatsState((s) => (s.scope === reqScope ? s : { scope: reqScope, stats: null }));
    const load = () => {
      activeCtrl?.abort();
      const ctrl = new AbortController();
      activeCtrl = ctrl;
      const seq = ++statsSeqRef.current;
      void api<KBStats>("/kb/stats", { signal: ctrl.signal }).then((r) => {
        if (
          !alive ||
          ctrl.signal.aborted ||
          statsSeqRef.current !== seq ||
          scopeRef.current !== reqScope ||
          credentialOwner() !== reqOwner
        ) return;
        setStatsState({ scope: reqScope, stats: r });
        // A cold hub counts in the background; poll this small summary until the first real counts arrive, with
        // exponential backoff while the response remains explicitly not ready.
        if (kbCountsPending(r)) {
          retry = setTimeout(load, kbPendingRetryDelay(pendingAttempt));
          pendingAttempt++;
        } else {
          pendingAttempt = 0;
        }
      }, () => {});
    };
    load();
    return () => {
      alive = false;
      statsSeqRef.current += 1;
      activeCtrl?.abort();
      if (retry) clearTimeout(retry);
    };
  }, [hasStats, owner, manager, scope]);
  useEffect(() => {
    let alive = true;
    const ctrl = new AbortController();
    const reqOwner = owner;
    const reqScope = scope;
    const seq = ++recentSeqRef.current;
    const since = Date.now() - 86_400_000;
    const isCurrent = () =>
      alive &&
      !ctrl.signal.aborted &&
      recentSeqRef.current === seq &&
      scopeRef.current === reqScope &&
      credentialOwner() === reqOwner;
    setRecentState((s) => (s.scope === reqScope ? s : { scope: reqScope, recent: null }));
    const params = new URLSearchParams({
      since: new Date(since).toISOString(),
      limit: "3",
      kinds: LIST_KINDS.join(","),
    });
    const fallback = () =>
      Promise.all(
        LIST_KINDS.map((k) =>
          api<KBList>(`/kb/${k}`, { signal: ctrl.signal }).then(
            (r) => (r.items ?? []).map((e) => ({ ...e, kind: e.kind || k })),
            () => [] as KBEntry[],
          ),
        ),
      ).then((lists) => {
        if (!isCurrent()) return;
        const matched = lists
          .flat()
          .filter((e) => e.updated && Date.parse(e.updated) >= since)
          .sort((a, b) => (b.updated ?? "").localeCompare(a.updated ?? ""));
        setRecentState({ scope: reqScope, recent: { count: matched.length, items: matched.slice(0, 3) } });
      });
    void api<KBRecentResponse>(`/kb/recent?${params}`, { signal: ctrl.signal }).then(
      (r) => {
        if (!isCurrent()) return;
        const items = r.items ?? [];
        setRecentState({ scope: reqScope, recent: { count: r.count ?? items.length, items } });
      },
      (err) => {
        if (!isCurrent()) return;
        if (err instanceof ApiError && err.status === 404) {
          void fallback();
          return;
        }
        setRecentState({ scope: reqScope, recent: { count: 0, items: [] } });
      },
    );
    return () => {
      alive = false;
      recentSeqRef.current += 1;
      ctrl.abort();
    };
  }, [owner, manager, scope]);
  const recent = recentState.scope === scope ? recentState.recent : null;
  const stats = hasStats && statsState.scope === scope ? statsState.stats : null;
  return (
    <section>
      <Rule title={t("overview-morning.knowledge")} link={{ to: { name: "kb" }, label: t("overview-morning.open") }} />
      {recent && (recent.count === 0 ? <Quiet>{t("overview-morning.kb_quiet")}</Quiet> : (
        <>
          <p className="mb-1 text-meta text-ink-2">{t("overview-morning.kb_changed", { count: recent.count })}</p>
          {recent.items.slice(0, 3).map((e) => {
            const to: Route = { name: "kb", kind: e.kind, id: e.id };
            return (
              <a key={`${e.kind}/${e.id}`} href={href(to)} onClick={(ev) => onLinkClick(ev, to)} className="flex items-center gap-2.5 py-1.5 hover:underline">
                <Icon name={KB_ICON[e.kind as KBKind] ?? "book"} size={14} className="shrink-0 text-ink-3" />
                <span className="min-w-0 flex-1 truncate text-meta text-ink">{e.name}</span>
                <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{clock(e.updated)}</span>
              </a>
            );
          })}
        </>
      ))}
      {stats && <KBStatsSummary stats={stats} />}
    </section>
  );
}

/** Persona's own running: each routine's last run (a cross for one that failed) or its next, then the extensions that
 *  need a look and a hub update waiting. */
export function PersonaRunning({ routines, now }: { routines: Task[] | null; now: Date }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const manager = useShownManager();
  const extScope = JSON.stringify([owner, manager]);
  const [extensionsState, setExtensionsState] = useState<{ scope: string; items: HubExtension[] | null }>({
    scope: extScope,
    items: null,
  });
  const [updateState, setUpdateState] = useState<{ owner: string; status: HubUpdateStatus | null }>({
    owner,
    status: null,
  });
  const [errorSummaryState, setErrorSummaryState] = useState<{ owner: string; open: boolean }>({
    owner,
    open: false,
  });
  const ownerRef = useRef(owner);
  ownerRef.current = owner;
  const extScopeRef = useRef(extScope);
  extScopeRef.current = extScope;
  const extSeqRef = useRef(0);
  const updateSeqRef = useRef(0);
  useEffect(() => {
    let alive = true;
    const reqOwner = owner;
    const reqScope = extScope;
    const seq = ++extSeqRef.current;
    setExtensionsState((s) => (s.scope === reqScope ? s : { scope: reqScope, items: null }));
    void listExtensions().then((l) => {
      if (
        !alive ||
        extSeqRef.current !== seq ||
        extScopeRef.current !== reqScope ||
        credentialOwner() !== reqOwner
      ) return;
      setExtensionsState({ scope: reqScope, items: l });
    }, () => {});
    return () => {
      alive = false;
      extSeqRef.current += 1;
    };
  }, [owner, manager, extScope]);
  useEffect(() => {
    let alive = true;
    const controller = new AbortController();
    const reqOwner = owner;
    const seq = ++updateSeqRef.current;
    setUpdateState((s) => (s.owner === reqOwner ? s : { owner: reqOwner, status: null }));
    setErrorSummaryState((s) => (s.owner === reqOwner ? s : { owner: reqOwner, open: false }));
    void hubUpdate({ signal: controller.signal }).then((s) => {
      if (
        !alive ||
        controller.signal.aborted ||
        updateSeqRef.current !== seq ||
        ownerRef.current !== reqOwner ||
        credentialOwner() !== reqOwner
      ) return;
      setUpdateState({ owner: reqOwner, status: s });
    }, () => {});
    return () => {
      alive = false;
      updateSeqRef.current += 1;
      controller.abort();
    };
  }, [owner]);
  const extensions = extensionsState.scope === extScope ? extensionsState.items : null;
  const update = updateState.owner === owner ? updateState.status : null;
  const showErrorSummary = errorSummaryState.owner === owner && errorSummaryState.open;
  const shown = (routines ?? []).filter((r) => r.enabled || r.facts).sort((a, b) => Number(Boolean(b.facts)) - Number(Boolean(a.facts)) || (b.last_run ?? "").localeCompare(a.last_run ?? "")).slice(0, 5);
  const problems = (extensions ?? []).filter((e) => e.enabled !== false && isProblem(e));
  const fine = (extensions ?? []).filter((e) => e.enabled !== false && !isProblem(e)).length;
  const process = update?.process;
  const errors = process?.errors ?? 0;
  const hours = process?.errors_hours ?? 24;
  const errorText = errors > 0 ? t("overview-morning.hub_errors", { count: errors, hours }) : "";
  return (
    <section>
      <Rule title={t("overview-morning.persona")} link={{ to: { name: "routines" }, label: t("overview-morning.routines") }} />
      {routines && shown.length === 0 && <Quiet>{t("overview-morning.routines_empty")}</Quiet>}
      {shown.map((r) => {
        const last = lastRunText(r, now);
        const failed = last?.failed ?? false;
        return (
          <a key={r.id} href={href({ name: "routines" })} onClick={(e) => onLinkClick(e, { name: "routines" })} className="flex items-center gap-2.5 py-1.5 hover:underline">
            <span aria-hidden className="flex w-3.5 shrink-0 justify-center">
              {!r.enabled ? <span className="size-2 rounded-full border border-line-strong" /> : <Icon name={failed ? "x" : r.last_phase === "succeeded" ? "check" : "clock"} size={13} stroke={2.6} className={failed ? "text-red" : r.last_phase === "succeeded" ? "text-green" : "text-ink-3"} />}
            </span>
            <span className={cx("min-w-0 flex-1 truncate text-meta", r.enabled ? "text-ink" : "text-ink-3")}>{r.title}</span>
            <span className={cx("shrink-0 truncate text-label", failed ? "text-red" : "text-ink-3")}>{last?.text ?? nextText(r, now)}</span>
          </a>
        );
      })}
      <PushGradingChart />
      <TodoStatusChart />
      {(extensions || update) && (
        <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1.5 border-t border-line pt-2.5 text-tree-row text-ink-2">
          {fine > 0 && <span className="inline-flex items-center gap-1.5"><span aria-hidden className="size-1.5 rounded-full bg-green" />{t("overview-morning.extensions_ok", { count: fine })}</span>}
          {problems.map((e) => (
            <a key={e.id} href={href({ name: "settings" })} onClick={(ev) => onLinkClick(ev, { name: "settings" })} className="inline-flex items-center gap-1.5 text-red hover:underline">
              <span aria-hidden className="size-1.5 rounded-full bg-red" />{t("overview-morning.extension_problem", { name: e.name })}
            </a>
          ))}
          {(process?.started_at || errorText) && (
            <span className={cx("inline-flex items-center gap-1.5", errorText && "text-orange")}>
              <span aria-hidden className={cx("size-1.5 rounded-full", errorText ? "bg-orange" : "bg-green")} />
              {process?.started_at && t("overview-morning.hub_started", { ago: ago(process.started_at) })}
              {process?.started_at && errorText && <span aria-hidden>·</span>}
              {errorText && (
                <button
                  type="button"
                  className={cx("touch-hit font-medium underline hover:text-ink", showErrorSummary && "text-ink")}
                  aria-label={t("overview-morning.hub_error_action", { summary: errorText })}
                  aria-haspopup="dialog"
                  aria-expanded={showErrorSummary}
                  onClick={() => setErrorSummaryState({ owner, open: true })}
                >
                  {errorText}
                </button>
              )}
            </span>
          )}
          {update?.latest?.newer && (
            <a href={href({ name: "settings" })} onClick={(ev) => onLinkClick(ev, { name: "settings" })} className="inline-flex items-center gap-1.5 hover:underline">
              <span aria-hidden className="size-1.5 rounded-full bg-accent" />{t("overview-morning.hub_update")}
            </a>
          )}
        </div>
      )}
      <HubErrorSummary open={showErrorSummary} onClose={() => setErrorSummaryState({ owner, open: false })} errors={errors} hours={hours} />
    </section>
  );
}
