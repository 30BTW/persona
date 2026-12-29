// Accessible bottom drawer listing important turns with category filter chips (mobile + keyboard alternative, #18867).
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { withInputPreview, type NavRailTick } from "../../lib/nav-rail";
import {
  countHighlightCategories,
  HIGHLIGHT_TIER_STYLE,
  tickMatchesFilter,
  type HighlightFilter,
  type HighlightMark,
} from "../../lib/nav-rail-highlights";
import type { UserInputPosition } from "../../lib/user-input-index";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { HighlightMarkPills, HighlightShapeGlyph, highlightOriginLabel } from "./TimelineHighlightsShape";
import type { TurnStarControl } from "./timeline-star";
import "./nav-rail.css";
import { useSidewaysRow } from "../../ui/use-sideways-row";

const AUTO_PREVIEW_LIMIT = 12;

type PreviewRead = { excerpt?: UserInputPosition; loading: boolean; failed?: boolean; settled?: boolean };

const DRAWER_FILTERS: { id: HighlightFilter; labelKey: string; mark?: HighlightMark }[] = [
  { id: "important", labelKey: "filter_important" },
  { id: "needs_you", labelKey: "filter_needs_you", mark: "needs_you" },
  { id: "starred", labelKey: "filter_starred", mark: "starred" },
  { id: "decision", labelKey: "filter_decision", mark: "decision" },
  { id: "conclusion", labelKey: "filter_conclusion", mark: "conclusion" },
];

export function TimelineHighlightsDrawer({
  open,
  onClose,
  ticks,
  onJump,
  onPreview,
  onPreviews,
  previewAt,
  onResetPreviews,
  reset,
  pending = false,
  turnStar,
}: {
  open: boolean;
  onClose: () => void;
  ticks: readonly NavRailTick[];
  onJump: (id: string) => void | Promise<void>;
  onPreview?: (index: number, retry?: boolean) => boolean | void | Promise<void>;
  onPreviews?: (indexes: readonly number[], retry?: boolean) => boolean | void | Promise<void>;
  previewAt?: (index: number) => PreviewRead | undefined;
  onResetPreviews?: () => void;
  reset?: string;
  pending?: boolean;
  turnStar?: (tick: NavRailTick, nextTickSeq?: number) => TurnStarControl | undefined;
}) {
  const [filter, setFilter] = useState<HighlightFilter>("important");
  const [localFailed, setLocalFailed] = useState<ReadonlySet<string>>(() => new Set());
  const chipsRow = useSidewaysRow({ chosen: filter });
  const panelRef = useRef<HTMLDivElement>(null);
  const attemptedRef = useRef<Set<string>>(new Set());
  const inFlightRef = useRef<Map<string, { token: number; sawLoading: boolean }>>(new Map());
  const requestSeqRef = useRef(0);
  const generationRef = useRef(0);
  const onPreviewRef = useRef(onPreview);
  onPreviewRef.current = onPreview;
  const onPreviewsRef = useRef(onPreviews);
  onPreviewsRef.current = onPreviews;
  const previewAtRef = useRef(previewAt);
  previewAtRef.current = previewAt;
  const onResetPreviewsRef = useRef(onResetPreviews);
  onResetPreviewsRef.current = onResetPreviews;

  useEffect(() => {
    setFilter("important");
  }, [reset]);

  useEffect(() => {
    if (!open) return;
    onResetPreviewsRef.current?.();
    return () => {
      generationRef.current += 1;
      attemptedRef.current.clear();
      inFlightRef.current.clear();
      setLocalFailed((prev) => (prev.size ? new Set() : prev));
      onResetPreviewsRef.current?.();
    };
  }, [open, reset]);

  const counts = useMemo(() => countHighlightCategories(ticks), [ticks]);
  const rows = useMemo(() => {
    const out: { tick: NavRailTick; index: number }[] = [];
    for (let i = 0; i < ticks.length; i++) {
      if (tickMatchesFilter(ticks[i], filter)) out.push({ tick: ticks[i], index: i });
    }
    return out;
  }, [ticks, filter]);

  const readyAutoPreview = useMemo(() => {
    if (!open) return "";
    if (!previewAt) return "standalone";
    return rows
      .slice(0, AUTO_PREVIEW_LIMIT)
      .filter((row) => row.tick.loadPreview && previewAt(row.index) !== undefined)
      .map((row) => `${row.index}:${row.tick.id}`)
      .join(",");
  }, [open, rows, previewAt]);

  const requestRows = useCallback((targets: readonly { tick: NavRailTick; index: number }[], retry: boolean) => {
    const active = targets.filter((row) => {
      const entry = inFlightRef.current.get(row.tick.id);
      if (!entry) return true;
      const read = previewAtRef.current?.(row.index);
      if (read?.loading) {
        entry.sawLoading = true;
        return false;
      }
      // When backed by previewAt, an earlier chunk of a bulk read can settle or fail while later chunks are still running.
      if (entry.sawLoading && read && !read.loading) {
        inFlightRef.current.delete(row.tick.id);
        return true;
      }
      return false;
    });
    if (!active.length) return;
    const run = generationRef.current;
    const clearLocalFailed = (clearIds: readonly string[]) => {
      setLocalFailed((prev) => {
        if (!clearIds.some((id) => prev.has(id))) return prev;
        const next = new Set(prev);
        for (const id of clearIds) next.delete(id);
        return next;
      });
    };
    const markFailed = (failedIds: readonly string[]) => {
      if (generationRef.current !== run) return;
      setLocalFailed((prev) => {
        const next = new Set(prev);
        for (const id of failedIds) next.add(id);
        return next;
      });
    };
    const track = (trackedRows: readonly { tick: NavRailTick; index: number }[], pendingRead: boolean | void | Promise<void>) => {
      if (pendingRead === false) return;
      const token = ++requestSeqRef.current;
      const trackedIds = trackedRows.map((row) => row.tick.id);
      for (const row of trackedRows) {
        attemptedRef.current.add(row.tick.id);
        inFlightRef.current.set(row.tick.id, {
          token,
          sawLoading: Boolean(previewAtRef.current?.(row.index)?.loading),
        });
      }
      if (retry) clearLocalFailed(trackedIds);
      void Promise.resolve(pendingRead).catch(() => markFailed(trackedIds)).finally(() => {
        if (generationRef.current !== run) return;
        for (const id of trackedIds) {
          if (inFlightRef.current.get(id)?.token === token) inFlightRef.current.delete(id);
        }
      });
    };
    const batch = onPreviewsRef.current;
    if (batch) {
      track(active, batch(active.map((row) => row.index), retry));
      return;
    }
    const single = onPreviewRef.current;
    if (!single) return;
    for (const row of active) {
      track([row], single(row.index, retry));
    }
  }, []);

  const retry = useCallback((targets: readonly { tick: NavRailTick; index: number }[]) => {
    requestRows(targets, true);
  }, [requestRows]);

  // Request excerpts once for unloaded important turns at the top of the drawer once a readable index exists; stop automatically re-reading on failure.
  useEffect(() => {
    if (!open || (!onPreviewsRef.current && !onPreviewRef.current)) return;
    const needed: { tick: NavRailTick; index: number }[] = [];
    for (const row of rows.slice(0, AUTO_PREVIEW_LIMIT)) {
      if (!row.tick.loadPreview) continue;
      if (attemptedRef.current.has(row.tick.id)) continue;
      const read = previewAtRef.current?.(row.index);
      if (previewAtRef.current && !read) continue;
      if (read && (read.excerpt || read.settled || read.failed)) {
        attemptedRef.current.add(row.tick.id);
        continue;
      }
      needed.push(row);
    }
    if (needed.length) requestRows(needed, false);
  }, [open, rows, reset, readyAutoPreview, requestRows]);

  useEffect(() => {
    if (!open) return;
    panelRef.current?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  if (!open) return null;

  const renderedRows = rows.map(({ tick: base, index }, rowPos) => {
    const read = previewAt?.(index);
    const tick = withInputPreview(base, read?.excerpt);
    const hasPreviewContent = Boolean(tick.preview || tick.comments?.length || tick.attachmentsOnly);
    const previewFailed = Boolean(base.loadPreview && !hasPreviewContent && !read?.settled && (read?.failed || localFailed.has(base.id)));
    const previewLoading = Boolean(
      base.loadPreview && !hasPreviewContent && !previewFailed && !read?.settled
      && read?.loading && (rowPos < AUTO_PREVIEW_LIMIT || attemptedRef.current.has(base.id)),
    );
    return { base, tick, index, previewFailed, previewLoading };
  });
  const failedRows = renderedRows
    .filter((row) => row.previewFailed)
    .map(({ base, index }) => ({ tick: base, index }));

  return (
    <div
      data-timeline-highlights-drawer
      className="nav-hl-drawer-backdrop"
      onClick={(e) => { if (e.target === e.currentTarget) onClose(); }}
    >
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-label={t("chat-navrail.important_turns")}
        tabIndex={-1}
        className="nav-hl-drawer"
      >
        <div className="nav-hl-drawer-head">
          <h2 className="nav-hl-drawer-title">{t("chat-navrail.important_turns")}</h2>
          <button
            type="button"
            aria-label={t("common.close")}
            className="nav-hl-drawer-close"
            onClick={onClose}
          >
            <Icon name="x" size={15} />
          </button>
        </div>

        <div ref={chipsRow} className="nav-hl-drawer-chips" role="group" aria-label={t("chat-navrail.filter_button")}>
          {DRAWER_FILTERS.map((item) => {
            const count = counts[item.id];
            if (item.id !== "important" && count === 0) return null;
            return (
              <button
                key={item.id}
                type="button"
                data-drawer-filter={item.id}
                aria-pressed={filter === item.id}
                className="nav-hl-drawer-chip"
                onClick={() => setFilter(item.id)}
              >
                {item.mark && <HighlightShapeGlyph shape={HIGHLIGHT_TIER_STYLE[item.mark].shape} size={8} />}
                <span>{t(`chat-navrail.${item.labelKey}`)}</span>
                <span className="nav-hl-filter-count">{count}</span>
              </button>
            );
          })}
        </div>

        {pending && (
          <p data-drawer-pending role="status" className="nav-hl-drawer-pending">
            {t("chat-navrail.important_turns_pending")}
          </p>
        )}

        {failedRows.length > 1 && (
          <div data-drawer-preview-failed-banner role="status" className="nav-hl-drawer-pending flex items-center justify-between gap-2">
            <span className="min-w-0 truncate">{t("chat-navrail.bucket_failed")}</span>
            <button
              type="button"
              data-drawer-retry-failed
              className="touch-hit nav-hl-bucket-expand shrink-0 whitespace-nowrap"
              onClick={() => retry(failedRows)}
            >
              {t("chat-navrail.bucket_retry")}
            </button>
          </div>
        )}

        <div className="nav-hl-drawer-list">
          {rows.length === 0 ? (
            <div className="nav-hl-drawer-empty">
              <p>{counts.important === 0 ? t("chat-navrail.important_turns_empty") : t("chat-navrail.important_turns_filter_empty")}</p>
              {counts.important > 0 && filter !== "important" && (
                <button type="button" className="nav-hl-bucket-expand" onClick={() => setFilter("important")}>
                  {t("chat-navrail.important_turns_show_all")}
                </button>
              )}
            </div>
          ) : renderedRows.map(({ base, tick, index, previewFailed, previewLoading }) => {
            const nextSeq = index + 1 < ticks.length ? ticks[index + 1].seq : undefined;
            const starControl = turnStar?.(tick, nextSeq);
            const originLabel = highlightOriginLabel(tick.origin);
            const fallbackTitle = t("chat-navrail.important_turns_turn", { index: tick.ordinal ?? index + 1 });
            const title = tick.preview
              || (tick.comments?.length ? tick.comments.join(" · ") : "")
              || (tick.attachmentsOnly ? t("chat-navrail.attachments", { count: tick.attachmentsOnly }) : "")
              || fallbackTitle;
            return (
              <div key={tick.id} className="nav-hl-drawer-row-wrap">
                <button
                  type="button"
                  data-drawer-turn={tick.id}
                  className="nav-hl-drawer-row"
                  onClick={() => {
                    onClose();
                    void onJump(tick.id);
                  }}
                >
                  <div className="nav-hl-drawer-row-head">
                    <span className="nav-hl-drawer-ord">#{tick.ordinal ?? index + 1}</span>
                    {originLabel && <span className="nav-hl-origin" style={{ marginBottom: 0 }}>{originLabel}</span>}
                    <HighlightMarkPills marks={tick.marks} max={3} />
                  </div>
                  <p className="nav-hl-drawer-q">{title}</p>
                  {tick.answerExcerpt && <p className="nav-hl-drawer-a">{tick.answerExcerpt}</p>}
                  {previewFailed && (
                    <p data-drawer-turn-failed={tick.id} role="status" className="nav-hl-drawer-a text-ink-3">
                      {t("chat-navrail.bucket_failed")}
                    </p>
                  )}
                  {previewLoading && (
                    <p data-drawer-turn-loading={tick.id} role="status" className="nav-hl-drawer-a text-ink-3">
                      {t("chat-navrail.loading_preview")}
                    </p>
                  )}
                </button>
                {previewFailed && (
                  <button
                    type="button"
                    data-drawer-preview-retry={tick.id}
                    aria-label={`${t("chat-navrail.bucket_retry")} (${fallbackTitle})`}
                    className={cx("touch-hit nav-hl-bucket-expand shrink-0 whitespace-nowrap self-center", !starControl && "mr-2")}
                    onClick={() => retry([{ tick: base, index }])}
                  >
                    {t("chat-navrail.bucket_retry")}
                  </button>
                )}
                {starControl && (
                  <button
                    type="button"
                    data-drawer-star={tick.id}
                    aria-pressed={starControl.starred}
                    aria-busy={starControl.pending || undefined}
                    aria-label={t(starControl.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                    title={t(starControl.starred ? "chat-navrail.unstar_turn" : "chat-navrail.star_turn")}
                    disabled={starControl.pending || starControl.disabled}
                    className="nav-hl-star-btn nav-hl-drawer-star"
                    onClick={() => starControl.toggle()}
                  >
                    <Icon name="star" size={14} className={starControl.starred ? "fill-current" : undefined} />
                  </button>
                )}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
