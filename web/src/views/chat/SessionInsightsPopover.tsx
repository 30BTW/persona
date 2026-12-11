// Lazy-loaded Session Insights popover opened from ContextMeter (#12541, #13054).
// Shows context window usage with stacked ContextBreakdown bar (exact/~estimated badge, auto-compact marker,
// top consumer hint), cumulative session token & cache summary, per-model breakdown, performance metrics
// (turn duration, tok/s, TTFT), and one-click /compact.
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type RefObject } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import { COMPACT_FEATURE, compactBody, compactPath } from "../../lib/compaction";
import { contextHint } from "../../lib/context-notes";
import { contextTier, contextTooltip, currentContextTokens, type ContextTier } from "../../lib/context-usage";
import { useFeed } from "../../lib/feed";
import {
  buildSessionInsights,
  compactActionSupport,
  formatHitRate,
  formatLatencyMs,
  type ContextBreakdownKey,
  type SessionContextBreakdown,
} from "../../lib/session-insights";
import { hubHas, useStore } from "../../lib/store";
import { formatRate, type RateHistory } from "../../lib/token-rate";
import { formatTokens, USAGE_COLOR } from "../../lib/tokens";
import type { ContextBreakdown, Item, Session } from "../../lib/types";
import { workDuration } from "../../lib/work-groups";
import { cx, EASE, toast } from "../../ui/atoms";
import { buildContextInspector, type InspectorBucketKey, type InspectorBreakdown } from "../../lib/context-inspector";
import { ContextInspector, INSPECTOR_COLORS, inspectorLabel } from "./ContextInspector";
import { ContextUsageBar } from "../../ui/ContextUsageBar";
import { Icon } from "../../ui/icons";
import { placeMenu, useEscapeClose, useModalFocus } from "../../ui/overlay";

const COMPACT_REQUESTED = "persona:compact-requested";
const POPOVER_WIDTH = 440;
const NARROW_WIDTH = 400;
const POPOVER_MAX_HEIGHT = "min(76vh, 580px)";
const EMPTY_ITEMS: readonly Item[] = [];
const TIER_TEXT: Record<ContextTier, string> = { ok: "text-ink", warn: "text-orange", danger: "text-orange" };

type OverviewKey = InspectorBucketKey | ContextBreakdownKey;
type OverviewBreakdown = InspectorBreakdown | SessionContextBreakdown;
const BREAKDOWN_COLOR = { ...INSPECTOR_COLORS, conversation: USAGE_COLOR.in, tool_outputs: USAGE_COLOR.out };
const overviewLabel = (key: OverviewKey) => key === "conversation" || key === "tool_outputs"
  ? t("chat-sessioninsights.breakdown_" + key) : inspectorLabel(key);
const inspectorKey = (key: OverviewKey): InspectorBucketKey => key === "conversation" || key === "tool_outputs" ? "turns_and_outputs" : key;

const formatShare = (pct: number): string => `${Math.round(Math.min(100, Math.max(0, pct)))}%`;

export interface SessionInsightsPopoverProps {
  anchor: RefObject<HTMLElement | null>;
  session: Session;
  items?: readonly Item[];
  assistant?: boolean;
  onCompact?: () => boolean | void | Promise<boolean | void | unknown>;
  compactBlocked?: boolean;
  onClose: () => void;
  onJumpToItem?: (id: string) => void;
  /** Optional overrides for tests. */
  rateHistory?: RateHistory | null;
  breakdown?: ContextBreakdown | null;
  ttftMs?: number | null;
}

async function requestAssistantCompaction(session: Session): Promise<boolean> {
  try {
    await api(compactPath(session.session_id), { method: "POST", json: compactBody(session.machine_id) });
    window.dispatchEvent(new CustomEvent(COMPACT_REQUESTED, { detail: { mid: session.machine_id, sid: session.session_id } }));
    return true;
  } catch (e) {
    toast(t("assistant-assistantchat.compact_start_failed", { error: errorText(e) }), "error");
    return false;
  }
}

function StackedBreakdownBar({ breakdown, onSelect }: { breakdown: OverviewBreakdown; onSelect: (key: InspectorBucketKey) => void }) {
  const markerShare = breakdown.autoCompactShare !== null ? Math.min(99, Math.max(1, breakdown.autoCompactShare)) : null;
  const markerLabel =
    breakdown.autoCompactThreshold !== null && breakdown.autoCompactShare !== null
      ? t("chat-sessioninsights.breakdown_auto_compact_at", {
          tokens: formatTokens(breakdown.autoCompactThreshold),
          percent: Math.round(breakdown.autoCompactShare),
        })
      : undefined;

  return (
    <div className="relative h-2 w-full" data-insights-stacked-bar>
      <div className="flex h-full w-full overflow-hidden rounded-full bg-hover-2">
        {breakdown.segments.map((seg) => {
          if (seg.tokens <= 0 || seg.windowShare <= 0) return null;
          const label = overviewLabel(seg.key);
          const tokText = breakdown.source === "estimated"
            ? t("chat-sessioninsights.breakdown_estimated_tokens", { tokens: formatTokens(seg.tokens) })
            : formatTokens(seg.tokens);
          return (
            <button
              type="button"
              onClick={() => onSelect(inspectorKey(seg.key))}
              aria-label={label}
              key={seg.key}
              data-breakdown-segment={seg.key}
              title={`${label}: ${tokText} (${formatShare(seg.windowShare)})`}
              className="h-full shrink-0 cursor-pointer first:rounded-l-full last:rounded-r-full border-r-2 border-surface hover:brightness-125 focus-visible:outline focus-visible:outline-2 focus-visible:outline-ink motion-safe:transition-[width] motion-safe:duration-300"
              style={{ width: `${seg.windowShare}%`, backgroundColor: BREAKDOWN_COLOR[seg.key], transitionTimingFunction: EASE }}
            />
          );
        })}
      </div>
      {markerShare !== null && markerLabel && (
        <span
          role="img"
          aria-label={markerLabel}
          title={markerLabel}
          data-breakdown-compact-marker
          className="pointer-events-auto absolute -top-0.5 -bottom-0.5 w-0.5 -translate-x-1/2 rounded-full bg-ink"
          style={{ left: `${markerShare}%` }}
        />
      )}
    </div>
  );
}

function BreakdownCard({ breakdown, onSelect }: { breakdown: OverviewBreakdown; onSelect: (key: InspectorBucketKey) => void }) {
  const estimated = breakdown.source === "estimated";
  const formatCatTokens = (n: number) =>
    estimated ? t("chat-sessioninsights.breakdown_estimated_tokens", { tokens: formatTokens(n) }) : formatTokens(n);

  return (
    <div className="rounded-lg bg-inset px-2.5 py-2" data-insights-breakdown>
      <div className="mb-1.5 flex items-center justify-between gap-2">
        <span className="font-medium text-ink-2">{t("chat-sessioninsights.breakdown_section")}</span>
        <span
          data-breakdown-source={breakdown.source}
          className={cx(
            "shrink-0 rounded-chip px-1.5 py-0.5 text-submeta font-medium",
            estimated ? "bg-hover-2 text-ink-3" : "bg-green-tint text-green",
          )}
        >
          {t(estimated ? "chat-sessioninsights.breakdown_source_estimated" : "chat-sessioninsights.breakdown_source_exact")}
        </span>
      </div>

      <div className="flex flex-col gap-1 tabular-nums">
        {breakdown.segments.map((seg) => {
          const isTop = breakdown.topConsumer?.key === seg.key;
          return (
            <div key={seg.key} className="flex items-center justify-between gap-2" data-breakdown-row={seg.key}>
              <button type="button" onClick={() => onSelect(inspectorKey(seg.key))} className="flex w-full items-center justify-between gap-2 rounded px-1 text-left hover:bg-hover focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent">
                <span className="flex min-w-0 flex-1 items-center gap-1.5 text-ink-3">
                  <span
                    aria-hidden
                    className="size-2 shrink-0 rounded-full"
                    style={{ backgroundColor: BREAKDOWN_COLOR[seg.key] }}
                  />
                  <span className={cx("truncate", isTop && "font-medium text-ink")}>{overviewLabel(seg.key)}</span>
                </span>
                <span className="shrink-0 text-ink">
                  <span className="font-medium">{formatCatTokens(seg.tokens)}</span>
                  {breakdown.totalTokens > 0 && (
                    <span className="ml-1 text-ink-3">{formatShare(seg.windowShare)}</span>
                  )}
                </span>
                <Icon name="chevron" size={12} className="shrink-0 -rotate-90 text-ink-3" />
              </button>
            </div>
          );
        })}

        {breakdown.freeTokens !== null && (
          <div className="flex items-center justify-between gap-2" data-breakdown-row="free">
            <span className="flex min-w-0 flex-1 items-center gap-1.5 text-ink-3">
              <span aria-hidden className="size-2 shrink-0 rounded-full border border-line-strong bg-hover-2" />
              <span className="truncate">{t("chat-sessioninsights.breakdown_free")}</span>
            </span>
            <span className="shrink-0 text-ink-2">
              <span className="font-medium">{formatTokens(breakdown.freeTokens)}</span>
              {breakdown.freeShare !== null && (
                <span className="ml-1 text-ink-3">{formatShare(breakdown.freeShare)}</span>
              )}
            </span>
          </div>
        )}

        {breakdown.autoCompactThreshold !== null && (
          <div className="mt-1 flex items-center justify-between gap-2 border-t border-line pt-1.5 text-submeta" data-breakdown-auto-compact>
            <span className="flex min-w-0 flex-1 items-center gap-1.5 text-ink-3">
              <span aria-hidden className="inline-block h-2.5 w-0.5 shrink-0 rounded-full bg-ink" />
              <span className="truncate">{t("chat-sessioninsights.breakdown_auto_compact")}</span>
            </span>
            <span className="shrink-0 font-medium text-ink-2">
              {formatTokens(breakdown.autoCompactThreshold)}
              {breakdown.autoCompactShare !== null && (
                <span className="ml-1 font-normal text-ink-3">{formatShare(breakdown.autoCompactShare)}</span>
              )}
            </span>
          </div>
        )}
      </div>

      {breakdown.topConsumer && breakdown.totalTokens > 0 && (
        <div
          data-breakdown-top-consumer={breakdown.topConsumer.key}
          className="mt-1.5 flex items-center gap-1.5 border-t border-line pt-1.5 text-submeta text-ink-2"
        >
          <span
            aria-hidden
            className="size-2 shrink-0 rounded-full"
            style={{ backgroundColor: BREAKDOWN_COLOR[breakdown.topConsumer.key] }}
          />
          <span className="min-w-0">
            {t("chat-sessioninsights.breakdown_top_consumer", {
              category: overviewLabel(breakdown.topConsumer.key),
              percent: Math.round(breakdown.topConsumer.usedShare),
            })}
          </span>
        </div>
      )}
    </div>
  );
}

export function SessionInsightsPopover({
  anchor,
  session,
  items = EMPTY_ITEMS,
  assistant,
  onCompact,
  compactBlocked,
  onClose,
  onJumpToItem,
  rateHistory,
  breakdown,
  ttftMs,
}: SessionInsightsPopoverProps) {
  const cardRef = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const [selected, setSelected] = useState<InspectorBucketKey | null>(null);
  const [compactingNow, setCompactingNow] = useState(false);
  const [place, setPlace] = useState<{ left: number; top: number; width: number } | null>(null);

  const hubSupportsAssistantCompact = useStore((s) => hubHas(s.features, COMPACT_FEATURE));
  const routed = useFeed((s) => Boolean(s.routes[session.session_id]));
  const insights = useMemo(
    () => buildSessionInsights(session, items, {
      ...(rateHistory !== undefined ? { rateHistory } : {}),
      ...(breakdown !== undefined ? { breakdown } : {}),
      ...(ttftMs !== undefined ? { ttftMs } : {}),
    }),
    [session, items, rateHistory, breakdown, ttftMs],
  );
  const inspector = useMemo(() => buildContextInspector(items, insights.breakdown, session.context_window), [items, insights.breakdown, session.context_window]);
  const compact = useMemo(
    () => compactActionSupport(session, {
      assistant,
      hubSupportsAssistantCompact,
      hasSendCompact: Boolean(onCompact),
      blocked: compactBlocked,
      routed,
    }),
    [session, assistant, hubSupportsAssistantCompact, onCompact, compactBlocked, routed],
  );

  const previousCategory = useRef(selected);
  useEffect(() => {
    if (previousCategory.current !== selected) cardRef.current?.focus({ preventScroll: true });
    previousCategory.current = selected;
  }, [selected]);

  useEscapeClose(true, onClose);
  useModalFocus(cardRef, true);

  useEffect(() => {
    const down = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (target && !cardRef.current?.contains(target) && !anchor.current?.contains(target)) onClose();
    };
    document.addEventListener("pointerdown", down, true);
    return () => document.removeEventListener("pointerdown", down, true);
  }, [anchor, onClose]);

  useLayoutEffect(() => {
    const el = anchor.current;
    const box = cardRef.current;
    if (!el || !box) return;
    const measure = () => {
      const rect = el.getBoundingClientRect();
      const screenW = document.documentElement.clientWidth || innerWidth;
      const screenH = innerHeight;
      const at = placeMenu(rect, box.offsetHeight || 240, {
        width: POPOVER_WIDTH,
        align: "right",
        side: "top",
        screenW,
        screenH,
        gap: 8,
      });
      setPlace((prev) => (
        prev && prev.left === at.left && prev.top === at.top && prev.width === at.width
          ? prev
          : { left: at.left, top: at.top, width: at.width }
      ));
    };
    measure();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure);
    observer?.observe(box);
    addEventListener("resize", measure);
    addEventListener("scroll", measure, { capture: true, passive: true });
    return () => {
      observer?.disconnect();
      removeEventListener("resize", measure);
      removeEventListener("scroll", measure, { capture: true });
    };
  }, [anchor, insights, selected, compact.supported, place?.width]);

  const triggerCompact = async () => {
    if (!compact.supported || compact.running || compactingNow) return;
    setCompactingNow(true);
    try {
      let ok = false;
      if (onCompact) {
        const res = await onCompact();
        ok = res !== false;
        if (!ok) toast(t("chat-sessioninsights.compact_failed"), "error");
      } else if (compact.mode === "assistant") {
        ok = await requestAssistantCompaction(session);
      }
      if (ok) onClose();
    } catch (e) {
      toast(t("assistant-assistantchat.compact_start_failed", { error: errorText(e) }), "error");
    } finally {
      setCompactingNow(false);
    }
  };

  const { context, tokens, performance } = insights;
  const normalizedBreakdown = insights.breakdown?.source === "exact" ? insights.breakdown
    : insights.breakdown || inspector.breakdown.occupiedTokens > 0 ? inspector.breakdown : null;
  const hitText = tokens ? formatHitRate(tokens.cacheHitRate) : null;
  const compactBusy = compact.running || compactingNow;
  const current = currentContextTokens(session);
  const hasContextSection = Boolean(current || normalizedBreakdown);
  const hasBody = Boolean(hasContextSection || tokens || performance);
  const turnRates = performance?.rateSource === "turn";
  const cardWidth = place?.width ?? POPOVER_WIDTH;
  const narrow = cardWidth < NARROW_WIDTH;
  const style: CSSProperties = place
    ? {
        left: place.left,
        top: place.top,
        width: place.width,
        maxHeight: POPOVER_MAX_HEIGHT,
        animation: `pop-in 160ms ${EASE} both`,
        transformOrigin: "bottom right",
      }
    : { left: 0, top: 0, width: POPOVER_WIDTH, maxHeight: POPOVER_MAX_HEIGHT, visibility: "hidden" };

  const compactLabel = compactBusy ? t("chat-sessioninsights.compacting") : t("chat-sessioninsights.compact_action");
  const compactTitle = compact.mode === "agent" ? `${compactLabel} (/compact)` : compactLabel;
  const compactButton = compact.supported ? (
    <button
      type="button"
      onClick={() => void triggerCompact()}
      disabled={compactBusy}
      title={compactTitle}
      data-insights-compact
      className={cx(
        "items-center whitespace-nowrap rounded-lg border border-line bg-inset text-label font-medium text-ink transition-colors hover:bg-hover disabled:opacity-50",
        narrow
          ? "flex w-full justify-between gap-2 px-3 py-1.5"
          : "inline-flex shrink-0 gap-1.5 px-2.5 py-1",
      )}
    >
      <span className="inline-flex items-center gap-1.5">
        <Icon name="layers" size={13} className="shrink-0 text-ink-2" />
        <span>{compactLabel}</span>
      </span>
      {compact.mode === "agent" && <span className="font-mono text-submeta text-ink-3">/compact</span>}
    </button>
  ) : null;

  const closeButton = (
    <button
      type="button"
      onClick={onClose}
      aria-label={t("chat-sessioninsights.close")}
      title={t("chat-sessioninsights.close")}
      className="inline-flex size-6 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover hover:text-ink"
      data-insights-close
    >
      <Icon name="x" size={13} stroke={2} />
    </button>
  );

  const perfItems: { key: string; label: string; value: string; dataAttr: Record<string, "" | undefined> }[] = [];
  if (performance) {
    if (performance.latestTurnDurationMs !== null) {
      perfItems.push({
        key: "duration",
        label: t("chat-sessioninsights.latest_turn"),
        value: workDuration(performance.latestTurnDurationMs),
        dataAttr: { "data-insights-duration": "" },
      });
    }
    if (performance.ttftMs != null && performance.ttftMs >= 0) {
      perfItems.push({
        key: "ttft",
        label: t("chat-sessioninsights.ttft"),
        value: formatLatencyMs(performance.ttftMs),
        dataAttr: { "data-insights-ttft": "" },
      });
    }
    if (performance.latestTokPerSec !== null) {
      perfItems.push({
        key: "speed-latest",
        label: t(turnRates ? "chat-sessioninsights.latest_turn_rate" : "chat-sessioninsights.latest_speed"),
        value: t("chat-sessioninsights.tok_per_sec", { rate: formatRate(performance.latestTokPerSec) }),
        dataAttr: { "data-insights-speed-latest": "" },
      });
    }
    if (performance.avgTokPerSec !== null) {
      perfItems.push({
        key: "speed-avg",
        label: t(turnRates ? "chat-sessioninsights.average_turn_rate" : "chat-sessioninsights.average_speed"),
        value: t("chat-sessioninsights.tok_per_sec", { rate: formatRate(performance.avgTokPerSec) }),
        dataAttr: { "data-insights-speed-avg": "" },
      });
    }
    if (performance.peakTokPerSec !== null) {
      perfItems.push({
        key: "speed-peak",
        label: t("chat-sessioninsights.peak_speed"),
        value: t("chat-sessioninsights.tok_per_sec", { rate: formatRate(performance.peakTokPerSec) }),
        dataAttr: { "data-insights-speed-peak": "" },
      });
    }
  }

  const tokenFourCol = Boolean(tokens?.hasCache && !narrow);
  const perfCount = perfItems.length;
  const perfFiveSplit = perfCount === 5 && !narrow;
  const perfGridClass = perfFiveSplit
    ? "grid gap-2 tabular-nums"
    : cx(
        "grid gap-2 tabular-nums",
        perfCount === 1
          ? "grid-cols-1"
          : perfCount === 3 && !narrow && !turnRates
            ? "grid-cols-3"
            : "grid-cols-2",
      );

  return createPortal(
    <div
      ref={cardRef}
      role="dialog"
      aria-labelledby={titleId}
      tabIndex={-1}
      data-session-insights
      className="fixed z-50 flex flex-col overflow-hidden rounded-xl border border-line bg-surface text-label text-ink shadow-overlay outline-none"
      style={style}
    >
      <div
        data-insights-header
        className={cx("shrink-0 px-4 py-3", hasBody && "border-b border-line")}
      >
        <div className="flex items-center justify-between gap-2">
          <h2 id={titleId} className="min-w-0 truncate text-meta font-semibold text-ink">
            {t("chat-sessioninsights.title")}
          </h2>
          <div className="flex shrink-0 items-center gap-1.5">
            {!narrow && compactButton}
            {closeButton}
          </div>
        </div>
        {narrow && compactButton && <div className="mt-2">{compactButton}</div>}
      </div>

      {selected ? <ContextInspector data={inspector} assistant={assistant ?? session.assistant} selected={selected} onSelect={setSelected} onBack={() => setSelected(null)}
        onJumpToItem={onJumpToItem ? (id) => { onClose(); onJumpToItem(id); } : undefined} /> : hasBody && (
        <div
          data-insights-body
          className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto overscroll-contain px-4 py-3"
        >
          {hasContextSection && (
            <section className="flex flex-col gap-2" data-insights-context>
              {context ? (
                <div className="flex items-center justify-between gap-2">
                  <span className="font-medium text-ink-2">{t("chat-sessioninsights.context_section")}</span>
                  <span className="tabular-nums text-ink-3">
                    {t("context.tokens", { used: formatTokens(context.tokens), window: formatTokens(context.window) })}
                  </span>
                </div>
              ) : current > 0 && (
                <span className="font-medium tabular-nums text-ink-2">{t("context.current_tokens", { tokens: formatTokens(current) })}</span>
              )}
              {normalizedBreakdown && insights.breakdown && normalizedBreakdown.totalTokens > 0 ? (
                <StackedBreakdownBar breakdown={normalizedBreakdown} onSelect={setSelected} />
              ) : context ? (
                <ContextUsageBar usage={context} className="h-1.5 w-full" />
              ) : null}
              {context && (
                <div className="flex flex-col gap-1">
                  <div className={cx("font-medium tabular-nums", TIER_TEXT[contextTier(context)])}>
                    {contextTooltip(context)}
                  </div>
                  <p className="leading-relaxed text-ink-3">{contextHint(context)}</p>
                </div>
              )}
              {normalizedBreakdown && <BreakdownCard breakdown={normalizedBreakdown} onSelect={setSelected} />}
            </section>
          )}

          {tokens && (
            <section className={cx("flex flex-col gap-2", hasContextSection && "border-t border-line pt-3")} data-insights-tokens>
              <div className="flex items-center justify-between gap-2">
                <span className="font-medium text-ink-2">{t("chat-sessioninsights.tokens_section")}</span>
                <span className="tabular-nums text-ink-3">
                  {t("chat-sessioninsights.total_tokens", { tokens: formatTokens(tokens.total) })}
                </span>
              </div>
              <dl className={cx("grid tabular-nums", tokenFourCol ? "grid-cols-4 gap-1.5" : "grid-cols-2 gap-2")}>
                <div className={cx("min-w-0 rounded-lg bg-inset py-1.5", tokenFourCol ? "px-1.5" : "px-2.5")}>
                  <dt className={cx("truncate text-ink-3", tokenFourCol && "text-submeta")}>{t("chat-sessioninsights.input")}</dt>
                  <dd className="font-medium text-ink" data-insights-input>{formatTokens(tokens.input)}</dd>
                </div>
                <div className={cx("min-w-0 rounded-lg bg-inset py-1.5", tokenFourCol ? "px-1.5" : "px-2.5")}>
                  <dt className={cx("truncate text-ink-3", tokenFourCol && "text-submeta")}>{t("chat-sessioninsights.output")}</dt>
                  <dd className="font-medium text-ink" data-insights-output>{formatTokens(tokens.output)}</dd>
                </div>
                {tokens.hasCache && (
                  <>
                    <div className={cx("min-w-0 rounded-lg bg-inset py-1.5", tokenFourCol ? "px-1.5" : "px-2.5")}>
                      <dt className={cx("truncate text-ink-3", tokenFourCol && "text-submeta")}>{t("chat-sessioninsights.cache_read")}</dt>
                      <dd className="font-medium text-ink" data-insights-cache-read>{formatTokens(tokens.cacheRead)}</dd>
                    </div>
                    <div className={cx("min-w-0 rounded-lg bg-inset py-1.5", tokenFourCol ? "px-1.5" : "px-2.5")}>
                      <dt className={cx("truncate text-ink-3", tokenFourCol && "text-submeta")}>{t("chat-sessioninsights.cache_write")}</dt>
                      <dd className="font-medium text-ink" data-insights-cache-write>{formatTokens(tokens.cacheWrite)}</dd>
                    </div>
                  </>
                )}
              </dl>
              {hitText && (
                <div className="flex items-center justify-between rounded-lg bg-inset px-2.5 py-1.5 tabular-nums" data-insights-cache-hit>
                  <span className="text-ink-3">{t("chat-sessioninsights.cache_hit_rate")}</span>
                  <span className="font-medium text-ink">{hitText}</span>
                </div>
              )}
              {tokens.models.length > 1 ? (
                <div className="flex flex-col gap-1.5" data-insights-models>
                  <div className="text-ink-3">{t("chat-sessioninsights.by_model")}</div>
                  <ul className="flex flex-col gap-1 tabular-nums">
                    {tokens.models.map((m) => {
                      const modelHit = formatHitRate(m.cacheHitRate);
                      const name = m.label || t("chat-sessioninsights.unknown_model");
                      const label = m.fast ? `${name} · ${t("chat-sessiondialogs.speed_fast")}` : name;
                      return (
                        <li key={`${m.model || "__unknown__"}\n${m.fast ? 1 : 0}`} className="flex items-center justify-between gap-2 rounded-lg bg-inset px-2.5 py-1.5">
                          <span className="min-w-0 truncate font-medium text-ink">{label}</span>
                          <span className="shrink-0 text-ink-3">
                            {formatTokens(m.total)}
                            {modelHit ? ` · ${modelHit}` : ""}
                          </span>
                        </li>
                      );
                    })}
                  </ul>
                </div>
              ) : tokens.models.length === 1 && (tokens.models[0].label || tokens.models[0].fast) ? (
                <div className="flex items-center justify-between gap-2 text-ink-3" data-insights-model-single>
                  <span>{t("chat-sessioninsights.model_single")}</span>
                  <span className="truncate font-medium text-ink">
                    {tokens.models[0].fast
                      ? `${tokens.models[0].label || t("chat-sessioninsights.unknown_model")} · ${t("chat-sessiondialogs.speed_fast")}`
                      : tokens.models[0].label}
                  </span>
                </div>
              ) : null}
            </section>
          )}

          {performance && perfCount > 0 && (
            <section className={cx("flex flex-col gap-2", (hasContextSection || tokens) && "border-t border-line pt-3")} data-insights-performance>
              <span className="font-medium text-ink-2">{t("chat-sessioninsights.performance_section")}</span>
              <dl
                className={perfGridClass}
                style={perfFiveSplit ? { gridTemplateColumns: "repeat(6, minmax(0, 1fr))" } : undefined}
              >
                {perfItems.map((item, idx) => {
                  const spanFullInTwoCol =
                    !perfFiveSplit &&
                    perfCount % 2 === 1 &&
                    perfCount > 1 &&
                    !(perfCount === 3 && !narrow && !turnRates) &&
                    (turnRates && perfCount === 3 ? idx === 0 : idx === perfCount - 1);
                  const fiveColStyle: CSSProperties | undefined = perfFiveSplit
                    ? { gridColumn: idx < 2 ? "span 3 / span 3" : "span 2 / span 2" }
                    : undefined;
                  return (
                    <div
                      key={item.key}
                      className={cx("min-w-0 rounded-lg bg-inset px-2.5 py-1.5", spanFullInTwoCol && "col-span-2")}
                      style={fiveColStyle}
                    >
                      <dt className="truncate text-ink-3">{item.label}</dt>
                      <dd className="font-medium text-ink" {...item.dataAttr}>{item.value}</dd>
                    </div>
                  );
                })}
              </dl>
              {turnRates && <p className="text-ink-3">{t("chat-sessioninsights.turn_rate_hint")}</p>}
            </section>
          )}
        </div>
      )}
    </div>,
    document.body,
  );
}
