import { useEffect, useState, type ReactNode } from "react";
import { t } from "../../../i18n";
import { useStore } from "../../../lib/store";
import { Dialog, IconButton, cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { INERT, ViewSections } from "../../../views/extensions/view-sections-lazy";
import type { TodoJourney } from "./journey-client";
import { isMinimalJourney } from "./journey-model";
import { TodoJourneyTimeline } from "./TodoJourneyTimeline";

export type VisualCanvasMode = "facts" | "relationships" | "adaptive";

/** Shared bounded canvas: generated v14, factual timeline and relationships keep one shell and dialog. */
export function VisualCanvas({
  journey,
  personal,
  mode,
  children,
}: {
  journey: TodoJourney;
  personal: boolean;
  mode?: VisualCanvasMode;
  children?: ReactNode;
}) {
  const density = useStore((state) => state.assistant?.visual_answers_density ?? "auto");
  const fallback = journey.adaptive_visual;
  const adaptive = density === "text_only" ? undefined : fallback;
  const defaultMode = mode ?? (adaptive && !adaptive.stale ? "adaptive" : "facts");
  const [collapsed, setCollapsed] = useState(false);
  const [zoomed, setZoomed] = useState(false);
  const [chosenMode, setChosenMode] = useState<VisualCanvasMode>(defaultMode);
  const [model, setModel] = useState<Record<string, unknown>>(fallback?.view.model ?? {});
  useEffect(() => {
    setCollapsed(false);
    setZoomed(false);
    setChosenMode(defaultMode);
    setModel(journey.adaptive_visual?.view.model ?? {});
  }, [journey.todo_id, journey.adaptive_visual?.updated_at, defaultMode]);
  const activeMode = chosenMode === "adaptive" && !adaptive || chosenMode === "relationships" && !children ? "facts" : chosenMode;
  if (isMinimalJourney(journey, personal, Boolean(fallback)) || activeMode !== "facts" && !children && !adaptive) return null;
  const facts = (full = false) => <>{fallback && <p data-testid="todo-adaptive-summary" className="border-b border-line/60 px-3 py-2 text-meta leading-relaxed text-ink-2">{fallback.summary}</p>}<TodoJourneyTimeline events={journey.events} full={full} /></>;
  const generated = adaptive && (
    <div data-testid="todo-adaptive-visual" className="min-w-0">
      <ViewSections
        view={adaptive.view}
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
        <div className="flex min-h-8 flex-wrap items-center gap-1 border-b border-line/60 px-2 py-1">
          <button
            type="button"
            data-testid="todo-visual-canvas-toggle"
            aria-expanded={!collapsed}
            onClick={() => setCollapsed((value) => !value)}
            className="flex min-w-0 flex-1 items-center gap-1.5 text-left text-submeta font-medium text-ink-2 focus-visible:outline-2 focus-visible:outline-accent"
          >
            <Icon name="chevron" size={11} className={cx("shrink-0 text-ink-3 transition-transform", collapsed && "-rotate-90")} />
            <span className="truncate">{t("todo-journey.canvas_title")}</span>
            <span className="shrink-0 font-normal text-ink-3">· {modeLabel}</span>
          </button>
          {(adaptive || children) && (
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
          <IconButton icon="expand" label={t("todo-journey.canvas_expand")} onClick={() => setZoomed(true)} size={24} iconSize={12} />
          <IconButton icon="collapse" label={t("todo-journey.canvas_collapse")} onClick={() => setCollapsed(true)} size={24} iconSize={12} />
        </div>
        {fallback && <div data-testid="todo-adaptive-chrome" className="flex min-h-7 flex-wrap items-center gap-x-2 gap-y-1 border-b border-line/60 px-3 py-1 text-submeta text-ink-3">
          <span className="shrink-0">{t("todo-journey.canvas_ai_generated")}</span>
          <time dateTime={fallback.updated_at}>{new Date(fallback.updated_at).toLocaleString()}</time>
          {fallback.stale && <span data-testid="todo-adaptive-stale" className="rounded-chip bg-field px-1.5 py-0.5 text-orange">{t("todo-journey.canvas_stale")}</span>}
          {activeMode === "adaptive" && <button type="button" data-testid="todo-adaptive-back-facts" onClick={() => setChosenMode("facts")} className="ml-auto text-accent-ink hover:underline">{t("todo-journey.canvas_back_facts")}</button>}
        </div>}
        {!collapsed && <div data-testid="todo-visual-canvas-body" className="max-h-[280px] overflow-y-auto overscroll-contain">{content}<p data-testid="todo-journey-history-note" className="border-t border-line/60 px-3 py-2 text-submeta leading-relaxed text-ink-3">{t("todo-journey.history_note")}</p></div>}
      </section>
      <Dialog open={zoomed} onClose={() => setZoomed(false)} title={t("todo-journey.canvas_title")} width={1100} closeOnBack>
        {activeMode === "facts" ? facts(true) : activeMode === "adaptive" ? generated : children}
      </Dialog>
    </>
  );
}
