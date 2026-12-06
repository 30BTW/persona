import { useEffect, useMemo, useState, type ReactNode } from "react";
import { t } from "../../../i18n";
import type { UIView } from "../../../lib/extension-ui";
import { useStore } from "../../../lib/store";
import { resolvePageBindings } from "../../../lib/view-expr";
import { Dialog, IconButton, cx } from "../../../ui/atoms";
import { DisclosureHeader } from "../../../ui/DisclosureSection";
import { Icon } from "../../../ui/icons";
import { When } from "../../../ui/When";
import { INERT, ViewSections } from "../../../views/extensions/view-sections-lazy";
import type { TodoJourney } from "./journey-client";
import { isMinimalJourney, latestJourneyFreshnessSignal } from "./journey-model";
import { TodoJourneyTimeline } from "./TodoJourneyTimeline";

export type VisualCanvasMode = "facts" | "relationships" | "adaptive";

function freshnessSourceText(source: string): string {
  switch (source) {
    case "pr_status": return t("todo-journey.freshness_source_pr");
    case "external_run": return t("todo-journey.freshness_source_run");
    case "blocker_resolved": return t("todo-journey.freshness_source_blocker");
    case "machine_online": return t("todo-journey.freshness_source_machine");
    default: return t("todo-journey.freshness_source_unknown");
  }
}

/** Shared bounded canvas: generated v14, factual timeline and relationships keep one shell and dialog. */
export function VisualCanvas({
  journey,
  personal,
  mode,
  compactEmpty,
  children,
}: {
  journey: TodoJourney;
  personal: boolean;
  mode?: VisualCanvasMode;
  compactEmpty?: boolean;
  children?: ReactNode;
}) {
  const density = useStore((state) => state.assistant?.visual_answers_density ?? "auto");
  const fallback = journey.adaptive_visual;
  const adaptive = density === "text_only" ? undefined : fallback;
  const defaultMode = mode ?? (adaptive && !adaptive.stale ? "adaptive" : "facts");
  const [chosenCollapsed, setCollapsed] = useState<boolean>();
  const collapsed = chosenCollapsed ?? (compactEmpty === true);
  const [zoomed, setZoomed] = useState(false);
  const [chosenMode, setChosenMode] = useState<VisualCanvasMode>(defaultMode);
  const [model, setModel] = useState<Record<string, unknown>>(fallback?.view.model ?? {});
  useEffect(() => {
    setCollapsed(undefined);
    setZoomed(false);
    setChosenMode(defaultMode);
    setModel(journey.adaptive_visual?.view.model ?? {});
  }, [journey.todo_id, journey.adaptive_visual?.updated_at, defaultMode]);
  const activeMode = chosenMode === "adaptive" && !adaptive || chosenMode === "relationships" && !children ? "facts" : chosenMode;
  const resolvedAdaptive = useMemo(() => adaptive ? resolvePageBindings(
    adaptive.view as unknown as Record<string, unknown>, model,
  ).resolved as unknown as UIView : undefined, [adaptive, model]);
  const signals = journey.freshness_signals;
  const latest = latestJourneyFreshnessSignal(journey);
  const freshness = signals !== undefined && (
    <div
      data-testid="todo-journey-freshness"
      data-source-kind={latest?.source_kind}
      data-material-at={latest?.material_changed_at}
      data-observed-at={latest?.observed_at}
      className="flex flex-wrap items-baseline gap-x-1.5 gap-y-0.5 border-b border-line/60 px-3 py-2 text-submeta leading-relaxed text-ink-3"
    >
      {latest ? <>
        <span className="shrink-0 font-medium">{t("todo-journey.freshness_latest", { source: freshnessSourceText(latest.source_kind) })}</span>
        <When at={latest.material_changed_at} />
        {latest.observed_at !== latest.material_changed_at && <span className="inline-flex items-baseline gap-1">
          <span>{t("todo-journey.freshness_observed")}</span><When at={latest.observed_at} />
        </span>}
        <span className="min-w-0 flex-1 break-words text-ink-2">{latest.summary}</span>
      </> : <span>{t("todo-journey.freshness_empty")}</span>}
    </div>
  );
  if ((compactEmpty === undefined && isMinimalJourney(journey, personal, Boolean(fallback))) || activeMode !== "facts" && !children && !adaptive) return null;
  const facts = (full = false) => <>{fallback && <p data-testid="todo-adaptive-summary" className="border-b border-line/60 px-3 py-2 text-meta leading-relaxed text-ink-2">{fallback.summary}</p>}<TodoJourneyTimeline events={journey.events} full={full} /></>;
  const generated = adaptive && resolvedAdaptive && (
    <div data-testid="todo-adaptive-visual" className="min-w-0">
      <ViewSections
        view={resolvedAdaptive}
        embedded
        compact
        unified
        {...INERT}
        model={model}
        onModelChange={(key, value) => setModel((current) => ({ ...current, [key]: value }))}
      />
    </div>
  );
  const content = activeMode === "facts" ? facts() : activeMode === "adaptive" ? generated : children;
  const modeLabel = activeMode === "facts"
    ? t("todo-journey.canvas_facts")
    : activeMode === "relationships"
      ? t("todo-journey.canvas_relationships")
      : t("todo-journey.canvas_adaptive");
  return (
    <>
      <section data-testid="todo-visual-canvas" data-mode={activeMode} aria-label={t("todo-journey.canvas_title")} className="mt-3 overflow-hidden rounded-control border border-line bg-canvas">
        <div className={compactEmpty
          ? cx("flex flex-wrap items-center", !collapsed && "gap-x-1 border-b border-line pr-2")
          : "flex min-h-8 flex-wrap items-center gap-1 border-b border-line/60 px-2 py-1"}>
          {compactEmpty ? (
            <DisclosureHeader
              open={!collapsed}
              onToggle={() => setCollapsed(!collapsed)}
              testId="todo-visual-canvas-toggle"
              className="flex min-h-9 min-w-0 flex-1 items-center gap-2 rounded-control px-3 py-1.5 text-meta font-medium text-ink-2 hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent pointer-coarse:min-h-11"
            >
              {t("todo-journey.canvas_title")}
            </DisclosureHeader>
          ) : <button
            type="button"
            data-testid="todo-visual-canvas-toggle"
            aria-expanded={!collapsed}
            onClick={() => setCollapsed(!collapsed)}
            className="flex min-w-0 flex-1 items-center gap-1.5 text-left text-submeta font-medium text-ink-2 focus-visible:outline-2 focus-visible:outline-accent"
          >
            <Icon name="chevron" size={11} className={cx("shrink-0 text-ink-3 transition-transform", collapsed && "-rotate-90")} />
            <span className="truncate">{t("todo-journey.canvas_title")}</span>
            <span className="shrink-0 font-normal text-ink-3">· {modeLabel}</span>
          </button>}
          {(!compactEmpty || !collapsed) && (adaptive || children) && (
            <div role="group" aria-label={t("todo-journey.canvas_mode_label")} className="flex shrink-0 gap-0.5">
              {adaptive && <button
                type="button"
                data-testid="todo-visual-canvas-mode-adaptive"
                aria-pressed={activeMode === "adaptive"}
                onClick={() => setChosenMode("adaptive")}
                className={cx("touch-hit h-6 rounded-chip px-2 text-submeta whitespace-nowrap focus-visible:outline-2 focus-visible:outline-accent", activeMode === "adaptive" ? "bg-field text-ink" : "text-ink-3 hover:text-ink")}
              >{t("todo-journey.canvas_adaptive")}</button>}
              <button
                type="button"
                data-testid="todo-visual-canvas-mode-facts"
                aria-pressed={activeMode === "facts"}
                onClick={() => setChosenMode("facts")}
                className={cx("touch-hit h-6 rounded-chip px-2 text-submeta whitespace-nowrap focus-visible:outline-2 focus-visible:outline-accent", activeMode === "facts" ? "bg-field text-ink" : "text-ink-3 hover:text-ink")}
              >{t("todo-journey.canvas_timeline")}</button>
              {children && <button
                type="button"
                data-testid="todo-visual-canvas-mode-relationships"
                aria-pressed={activeMode === "relationships"}
                onClick={() => setChosenMode("relationships")}
                className={cx("touch-hit h-6 rounded-chip px-2 text-submeta whitespace-nowrap focus-visible:outline-2 focus-visible:outline-accent", activeMode === "relationships" ? "bg-field text-ink" : "text-ink-3 hover:text-ink")}
              >{t("todo-journey.canvas_relationships")}</button>}
            </div>
          )}
          {(!compactEmpty || !collapsed) && <IconButton icon="expand" label={t("todo-journey.canvas_expand")} onClick={() => setZoomed(true)} size={24} iconSize={12} />}
          {!compactEmpty && <IconButton icon="collapse" label={t("todo-journey.canvas_collapse")} onClick={() => setCollapsed(true)} size={24} iconSize={12} />}
        </div>
        {fallback && <div data-testid="todo-adaptive-chrome" className="flex min-h-7 flex-wrap items-center gap-x-2 gap-y-1 border-b border-line/60 px-3 py-1 text-submeta text-ink-3">
          <span className="shrink-0">{t("todo-journey.canvas_ai_generated")}</span>
          <When at={fallback.updated_at} />
          {fallback.stale && <span data-testid="todo-adaptive-stale" className="rounded-chip bg-field px-1.5 py-0.5 text-orange">{t("todo-journey.canvas_stale")}</span>}
          {activeMode === "adaptive" && <button type="button" data-testid="todo-adaptive-back-facts" onClick={() => setChosenMode("facts")} className="ml-auto text-accent-ink hover:underline">{t("todo-journey.canvas_back_facts")}</button>}
        </div>}
        {!collapsed && <div data-testid="todo-visual-canvas-body" className="max-h-[280px] overflow-y-auto overscroll-contain">{freshness}{content}<p data-testid="todo-journey-history-note" className="border-t border-line/60 px-3 py-2 text-submeta leading-relaxed text-ink-3">{t("todo-journey.history_note")}</p></div>}
      </section>
      <Dialog open={zoomed} onClose={() => setZoomed(false)} title={t("todo-journey.canvas_title")} width={1100} closeOnBack>
        {freshness}
        {activeMode === "facts" ? facts(true) : activeMode === "adaptive" ? generated : children}
      </Dialog>
    </>
  );
}
