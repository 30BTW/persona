import { useEffect, useMemo, useState } from "react";
import { t } from "../../../i18n";
import { cx, IconButton } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { OverviewChart } from "../charts/OverviewChart";
import { Quiet, Rule } from "../MorningParts";
import { fetchAttentionPanel } from "./api";
import {
  closuresChart,
  combineAttentionMetrics,
  decisionAgeChart,
  hasPartialPrimarySource,
  interruptionsChart,
  percent,
  primarySourcesUnavailable,
  responseDuration,
} from "./attention-model";
import type { AttentionMetrics } from "./attention-types";

const REFRESH_MS = 10 * 60_000;

type Days = 7 | 30;

export function AttentionMetricsCard() {
  const [days, setDays] = useState<Days>(7);
  const [metrics, setMetrics] = useState<AttentionMetrics | null>(null);
  const [failed, setFailed] = useState(false);
  const [retry, setRetry] = useState(0);

  useEffect(() => {
    let alive = true;
    const ctrl = new AbortController();
    const read = () => {
      void fetchAttentionPanel(ctrl.signal).then(
        (panel) => { if (alive) { setMetrics(combineAttentionMetrics(panel.metrics, panel.pushes)); setFailed(false); } },
        () => { if (alive) setFailed(true); },
      );
    };
    read();
    const every = setInterval(read, REFRESH_MS);
    return () => {
      alive = false;
      ctrl.abort();
      clearInterval(every);
    };
  }, [retry]);

  const window = days === 7 ? metrics?.window_7d : metrics?.window_30d;
  const charts = useMemo(() => window ? [interruptionsChart(window), closuresChart(window), decisionAgeChart(window)] : [], [window]);
  if (!window) {
    if (!failed) return null;
    return (
      <section data-attention-metrics className="mt-10">
        <Rule title={t("overview-attention.title")} />
        <div className="flex items-center gap-3">
          <Quiet>{t("overview-attention.load_failed")}</Quiet>
          <IconButton icon="retry" label={t("overview-attention.retry")} onClick={() => setRetry((n) => n + 1)} />
        </div>
      </section>
    );
  }

  const auto = window.guardrails.auto_close;
  const reconcile = window.guardrails.reconcile;
  const automaticClosures = window.todos.auto_closed + window.todos.review_closed;
  const unavailable = primarySourcesUnavailable(window);
  return (
    <section data-attention-metrics data-window={days} className="mt-10" aria-labelledby="attention-metrics-title">
      <Rule title={t("overview-attention.title")} count={window.interruptions.total} />
      <div className="mb-4 flex flex-wrap items-center gap-3">
        <h2 id="attention-metrics-title" className="sr-only">{t("overview-attention.title")}</h2>
        <p className="min-w-0 flex-1 text-meta text-ink-3">{t("overview-attention.subtitle")}</p>
        <div className="flex rounded-control bg-field p-0.5" role="group" aria-label={t("overview-attention.window")}>
          {([7, 30] as const).map((n) => (
            <button
              key={n}
              type="button"
              aria-pressed={days === n}
              onClick={() => setDays(n)}
              className={cx("rounded-control px-2.5 py-1 text-label font-medium", days === n ? "bg-surface text-ink shadow-card" : "text-ink-3 hover:text-ink-2")}
            >
              {t(n === 7 ? "overview-attention.window_7" : "overview-attention.window_30")}
            </button>
          ))}
        </div>
      </div>

      {unavailable ? (
        <Quiet>{t("overview-attention.metrics_unavailable")}</Quiet>
      ) : (
        <>
          <dl className="grid grid-cols-2 gap-2 lg:grid-cols-4">
            <Stat value={window.sources.interruptions === "unavailable" ? "—" : String(window.interruptions.total)} label={t("overview-attention.interruptions")}
              detail={t("overview-attention.interruptions_detail", { held: window.interruptions.held, silenced: window.interruptions.silenced })} />
            <Stat value={String(window.confirmations.auto_authorized)} label={t("overview-attention.auto_decisions")}
              detail={t("overview-attention.decisions_detail", { owner: window.confirmations.user_notified })} />
            <Stat value={String(automaticClosures)} label={t("overview-attention.auto_closures")}
              detail={t("overview-attention.closures_detail", { owner: window.todos.owner_closed })} />
            <Stat value={responseDuration(window.queue.median_response_seconds, window.queue.response_samples)} label={t("overview-attention.median_response")}
              detail={t("overview-attention.response_detail", { samples: window.queue.response_samples })} />
          </dl>

          <div className="mt-3 grid gap-2 sm:grid-cols-2" data-attention-guardrails>
            <Guardrail
              label={t("overview-attention.reopen_rate")}
              value={auto.available ? percent(auto.reopen_rate) : "—"}
              detail={auto.available ? t("overview-attention.reopen_detail", { reopened: auto.reopened, closed: auto.closed }) : t("overview-attention.unavailable")}
            />
            <Guardrail
              label={t("overview-attention.dismissal_rate")}
              value={reconcile.available ? percent(reconcile.dismissal_rate) : "—"}
              detail={reconcile.available ? t("overview-attention.dismissal_detail", { dismissed: reconcile.dismissed, resolved: reconcile.confirmed + reconcile.dismissed }) : t("overview-attention.reconcile_unavailable")}
            />
          </div>

          <div className="mt-4 grid gap-x-4 gap-y-2 lg:grid-cols-3">
            {charts.map((item, i) => item && <div key={i} className="min-w-0"><OverviewChart item={item} compact /></div>)}
          </div>
          {charts.every((item) => !item) && <Quiet>{t("overview-attention.no_activity")}</Quiet>}

          <div className="mt-2 flex flex-col gap-1 text-label text-ink-3" aria-live="polite">
            {failed && <span>{t("overview-attention.refresh_failed")}</span>}
            {window.sources.interruptions === "partial" && <span>{t("overview-attention.push_partial")}</span>}
            {hasPartialPrimarySource(window) && <span>{t("overview-attention.source_limited")}</span>}
          </div>
        </>
      )}
    </section>
  );
}

function Stat({ value, label, detail }: { value: string; label: string; detail: string }) {
  return (
    <div className="min-w-0 rounded-card border border-line bg-surface/60 p-3">
      <dd className="text-2xl font-semibold tracking-tight text-ink">{value}</dd>
      <dt className="mt-0.5 text-meta font-medium text-ink-2">{label}</dt>
      <p className="mt-1 text-label text-ink-3">{detail}</p>
    </div>
  );
}

function Guardrail({ label, value, detail }: { label: string; value: string; detail: string }) {
  return (
    <div className="flex items-center gap-3 rounded-card bg-field px-3 py-2.5">
      <Icon name="shield" size={15} className="shrink-0 text-ink-3" />
      <div className="min-w-0 flex-1">
        <div className="text-meta font-medium text-ink-2">{label}</div>
        <div className="text-label text-ink-3">{detail}</div>
      </div>
      <span className="shrink-0 text-lg font-semibold tabular-nums text-ink">{value}</span>
    </div>
  );
}
