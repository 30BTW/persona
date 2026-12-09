// Lazy-loaded side-by-side reading panel for pinned or referenced conversation messages (#25420).
// Renders full Markdown in an independent scroll container, lets the reader switch among pinned
// anchors, jump back to the original message in the transcript, toggle pin state, and select any
// passage to quote directly into the left conversation's composer.
import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { focusComposer } from "../../lib/card-keys";
import { commentKey } from "../../lib/comment-target";
import { addQuote } from "../../lib/drafts";
import { feedCacheScope, readMemoryPage } from "../../lib/feed-cache";
import { clock } from "../../lib/format";
import type { ForwardChat } from "../../lib/forward";
import { activeComposer } from "../../lib/links";
import {
  jumpToConversationMessage,
  makePinExcerpt,
  toggleMessagePin,
  useHasPinJumper,
  useMessagePins,
  type MessagePin,
  type MessagePinRole,
} from "../../lib/message-pins";
import { openPanel, type Panel } from "../../lib/panel";
import { exactTime } from "../../lib/relative-time";
import { getSession, getState } from "../../lib/store";
import { mediaMatches, NARROW } from "../../lib/viewport";
import { copyText, cx, Menu, toast, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { BlockShareContext, type BlockShareHandler } from "../../ui/block-share";
import { Markdown } from "../../ui/Markdown";
import { PanelHeader } from "../../ui/PanelHeader";

export type MessagePanel = Extract<Panel, { kind: "message" }>;

export interface PinnedMessagePanelProps {
  panel: MessagePanel;
  onClose: () => void;
}

interface SelectionPopover {
  text: string;
  range: Range;
  left: number;
  top: number;
  above: boolean;
}

const SELECTION_EDGE_PAD = 12;
const SELECTION_GAP = 8;
const SELECTION_ESTIMATED_HALF_W = 104;
const SELECTION_BAR_HEIGHT = 36;

function focusMainComposer(): void {
  const apply = () => {
    if (!focusComposer()) activeComposer()?.focus();
    const el = document.activeElement;
    if (el instanceof HTMLTextAreaElement) {
      el.setSelectionRange(el.value.length, el.value.length);
    } else if (el instanceof HTMLElement && el.isContentEditable) {
      const sel = document.getSelection();
      sel?.selectAllChildren(el);
      sel?.collapseToEnd();
    }
  };
  apply();
  if (typeof requestAnimationFrame === "function") {
    requestAnimationFrame(() => {
      const active = document.activeElement;
      if (!active || active === document.body) apply();
    });
  }
}

function measureSelectionPopover(range: Range, container: HTMLElement): Omit<SelectionPopover, "text" | "range"> | null {
  const bounds = container.getBoundingClientRect();
  // Synthetic test environments (e.g. jsdom without layout) report zero-sized rects.
  if (bounds.width === 0 && bounds.height === 0) {
    return { left: SELECTION_EDGE_PAD, top: SELECTION_EDGE_PAD, above: false };
  }
  const rects = typeof range.getClientRects === "function" ? range.getClientRects() : [];
  const fallbackRect = typeof range.getBoundingClientRect === "function" ? range.getBoundingClientRect() : null;
  const first = rects.length > 0 ? rects[0] : fallbackRect;
  const last = rects.length > 0 ? rects[rects.length - 1] : fallbackRect;
  if (!first || !last || (first.width === 0 && first.height === 0 && last.width === 0 && last.height === 0)) {
    return null;
  }
  // Hide when selection has scrolled completely out of the panel body viewport.
  if (last.bottom < bounds.top + 4 || first.top > bounds.bottom - 4) return null;

  const anchorMidX = (first.left + first.right + last.left + last.right) / 4;
  const minX = bounds.left + SELECTION_EDGE_PAD + SELECTION_ESTIMATED_HALF_W;
  const maxX = Math.max(minX, bounds.right - SELECTION_EDGE_PAD - SELECTION_ESTIMATED_HALF_W);
  const left = Math.min(Math.max(anchorMidX, minX), maxX);

  const spaceAbove = first.top - bounds.top;
  const above = spaceAbove >= SELECTION_BAR_HEIGHT + SELECTION_GAP + 4;
  const top = above
    ? Math.max(bounds.top + SELECTION_GAP, first.top - SELECTION_GAP)
    : Math.min(bounds.bottom - SELECTION_BAR_HEIGHT - SELECTION_GAP, last.bottom + SELECTION_GAP);

  return { left, top, above };
}

function switchToPin(panel: MessagePanel, pin: MessagePin): void {
  openPanel(
    {
      kind: "message",
      mid: panel.mid,
      sid: panel.sid,
      id: pin.id,
      lineId: pin.lineId,
      role: pin.role,
      text: pin.text,
      excerpt: pin.excerpt,
      ts: pin.ts,
      speaker: pin.role === "assistant" ? panel.speaker : undefined,
    },
    { replace: true },
  );
}

export default function PinnedMessagePanel({ panel, onClose }: PinnedMessagePanelProps) {
  const { mid, sid, id } = panel;
  const pins = useMessagePins(mid, sid);
  const canLocate = useHasPinJumper(mid, sid);
  const livePin = useMemo(() => pins.find((p) => p.id === id), [pins, id]);

  // Preserve the last shown snapshot for this message id so unpinning in place does not blank the reading view.
  const cachedRef = useRef<{
    id: string;
    role: MessagePinRole;
    text: string;
    excerpt: string;
    ts?: string;
    lineId?: string;
  } | null>(null);

  if (livePin) {
    cachedRef.current = {
      id: livePin.id,
      role: livePin.role,
      text: livePin.text,
      excerpt: livePin.excerpt,
      ts: livePin.ts,
      lineId: livePin.lineId,
    };
  } else if (cachedRef.current && cachedRef.current.id !== id) {
    cachedRef.current = null;
  }

  const cached = cachedRef.current?.id === id ? cachedRef.current : null;
  const role: MessagePinRole = livePin?.role ?? panel.role ?? cached?.role ?? "assistant";
  const text = livePin?.text ?? panel.text ?? cached?.text ?? "";
  const ts = livePin?.ts ?? panel.ts ?? cached?.ts;
  const lineId = livePin?.lineId ?? panel.lineId ?? cached?.lineId;
  const isPinned = Boolean(livePin);

  const activePinIndex = useMemo(() => pins.findIndex((p) => p.id === id), [pins, id]);
  const cwd = getSession(mid, sid)?.cwd;
  const draftKey = commentKey(mid, sid);

  const bodyRef = useRef<HTMLDivElement>(null);
  const draggingRef = useRef(false);
  const [switcherAnchor, setSwitcherAnchor] = useState<HTMLElement | null>(null);
  const [selection, setSelection] = useState<SelectionPopover | null>(null);
  const selectionRef = useRef<SelectionPopover | null>(null);
  selectionRef.current = selection;

  // Reset scroll position and transient overlays when switching to another message in the same conversation.
  useEffect(() => {
    setSwitcherAnchor(null);
    setSelection(null);
    if (bodyRef.current) bodyRef.current.scrollTop = 0;
  }, [id, mid, sid]);

  const readSelection = useCallback(() => {
    const body = bodyRef.current;
    if (!body || draggingRef.current) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const doc = body.ownerDocument;
    const sel = doc.getSelection();
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const range = sel.getRangeAt(0);
    if (!body.contains(range.commonAncestorContainer)) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const selectedText = sel.toString().trim();
    if (!selectedText) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const pos = measureSelectionPopover(range, body);
    if (!pos) {
      setSelection((prev) => (prev ? null : prev));
      return;
    }
    const cloned = range.cloneRange();
    setSelection((prev) =>
      prev &&
      prev.text === selectedText &&
      prev.left === pos.left &&
      prev.top === pos.top &&
      prev.above === pos.above &&
      prev.range.startContainer === cloned.startContainer &&
      prev.range.startOffset === cloned.startOffset &&
      prev.range.endContainer === cloned.endContainer &&
      prev.range.endOffset === cloned.endOffset
        ? prev
        : { text: selectedText, range: cloned, ...pos },
    );
  }, []);

  useEffect(() => {
    const body = bodyRef.current;
    if (!body) return;
    const doc = body.ownerDocument;
    let raf = 0;
    const schedule = () => {
      cancelAnimationFrame(raf);
      raf = requestAnimationFrame(readSelection);
    };
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Element | null;
      if (target?.closest?.("[data-pinned-selection-bar]")) return;
      if (target && body.contains(target)) {
        draggingRef.current = true;
        setSelection(null);
      } else {
        setSelection(null);
      }
    };
    const onPointerUp = () => {
      if (!draggingRef.current) return;
      draggingRef.current = false;
      schedule();
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && selectionRef.current) {
        doc.getSelection()?.removeAllRanges();
        selectionRef.current = null;
        setSelection(null);
        e.preventDefault();
        e.stopPropagation();
      }
    };
    doc.addEventListener("selectionchange", schedule);
    doc.addEventListener("pointerdown", onPointerDown, true);
    doc.addEventListener("pointerup", onPointerUp, true);
    doc.addEventListener("pointercancel", onPointerUp, true);
    doc.addEventListener("keydown", onKeyDown, true);
    body.addEventListener("scroll", schedule, { passive: true });
    window.addEventListener("resize", schedule);
    return () => {
      cancelAnimationFrame(raf);
      doc.removeEventListener("selectionchange", schedule);
      doc.removeEventListener("pointerdown", onPointerDown, true);
      doc.removeEventListener("pointerup", onPointerUp, true);
      doc.removeEventListener("pointercancel", onPointerUp, true);
      doc.removeEventListener("keydown", onKeyDown, true);
      body.removeEventListener("scroll", schedule);
      window.removeEventListener("resize", schedule);
    };
  }, [readSelection]);

  const speakerLabel = role === "user"
    ? t("chat-messageactions.me")
    : (panel.speaker?.trim() || t("chat-messagepins.role_assistant"));
  const timeShort = clock(ts);
  const subtitle = [speakerLabel, timeShort].filter(Boolean).join(" · ");

  const quoteFrom = role === "user" ? t("chat-messageactions.me") : panel.speaker?.trim() || undefined;

  const handleQuoteSelection = useCallback(() => {
    if (!selection || !draftKey) return;
    addQuote(draftKey, { text: selection.text, from: quoteFrom, ts }, false);
    document.getSelection()?.removeAllRanges();
    setSelection(null);
    if (mediaMatches(NARROW)) onClose();
    focusMainComposer();
  }, [selection, draftKey, quoteFrom, ts, onClose]);

  const handleCopySelection = useCallback(() => {
    if (!selection) return;
    const value = selection.text;
    document.getSelection()?.removeAllRanges();
    setSelection(null);
    void copyText(value).then((ok) => {
      if (ok) toast(t("ui-atoms.copied"), "ok");
    });
  }, [selection]);

  const shareRangeAsImage = useCallback(
    (activeRange: Range) => {
      const body = bodyRef.current;
      if (!body) return;
      const speaker = role === "assistant" ? panel.speaker?.trim() || undefined : undefined;
      void Promise.all([
        import("../../lib/selection-snapshot"),
        import("./share-image"),
      ]).then(([{ captureSelectionSnapshot }, { openShareSelection }]) => {
        if (!activeRange.startContainer.isConnected || !activeRange.endContainer.isConnected) return;
        const snapshot = captureSelectionSnapshot(activeRange, { boundary: body });
        if (!snapshot) return;
        const session = getSession(mid, sid);
        const state = getState();
        const assistant = Boolean(
          state.assistant?.main === sid ||
          state.assistant?.conversations.some((c) => c.machine_id === mid && c.session_id === sid),
        );
        const cached = readMemoryPage(feedCacheScope(), mid, sid);
        const chat: ForwardChat = {
          mid,
          sid,
          assistant,
          title: session?.title ?? "",
          items: cached?.items ?? [],
          session,
        };
        return openShareSelection(chat, { role, itemId: id, speaker, ts, snapshot });
      });
    },
    [mid, sid, id, role, ts, panel.speaker],
  );

  const handleShareSelectionImage = useCallback(() => {
    const body = bodyRef.current;
    if (!selection || !body) return;
    const doc = body.ownerDocument;
    const liveSel = doc.getSelection();
    const activeRange =
      liveSel && !liveSel.isCollapsed && liveSel.rangeCount > 0 && body.contains(liveSel.getRangeAt(0).commonAncestorContainer)
        ? liveSel.getRangeAt(0).cloneRange()
        : selection.range.cloneRange();
    doc.getSelection()?.removeAllRanges();
    setSelection(null);
    shareRangeAsImage(activeRange);
  }, [selection, shareRangeAsImage]);

  const handleShareBlock = useCallback<BlockShareHandler>(
    (element) => {
      if (!element.isConnected) return;
      const doc = element.ownerDocument;
      doc.getSelection()?.removeAllRanges();
      setSelection(null);
      const range = doc.createRange();
      range.selectNode(element);
      shareRangeAsImage(range);
    },
    [shareRangeAsImage],
  );

  const handleLocate = useCallback(() => {
    jumpToConversationMessage(mid, sid, { id, lineId });
    if (mediaMatches(NARROW)) onClose();
  }, [mid, sid, id, lineId, onClose]);

  const handleTogglePin = useCallback(() => {
    if (!text.trim()) return;
    const result = toggleMessagePin({ mid, sid, id, lineId, role, ts }, text);
    if (result.action === "limit") {
      toast(t("chat-messagepins.limit_reached", { max: result.max }), "info");
    }
  }, [mid, sid, id, lineId, role, ts, text]);

  const switcherItems = useMemo<MenuItem[]>(() => {
    if (pins.length === 0) return [];
    return pins.map((pin, idx) => ({
      key: pin.id,
      label: `${idx + 1}. ${pin.excerpt}`,
      icon: pin.id === id ? "check" : "pin",
      onSelect: () => {
        setSwitcherAnchor(null);
        switchToPin(panel, pin);
      },
    }));
  }, [pins, id, panel]);

  const showSwitcher = pins.length > 1 || (pins.length > 0 && !isPinned);
  const switcherCount = activePinIndex >= 0 ? `${activePinIndex + 1}/${pins.length}` : `${pins.length}`;
  const switcherLabel = activePinIndex >= 0
    ? t("chat-messagepins.switch_pin", { current: activePinIndex + 1, total: pins.length })
    : t("chat-messagepins.pinned_list", { count: pins.length });

  const pinLabel = t(isPinned ? "chat-messagepins.unpin" : "chat-messagepins.pin");
  const locateLabel = t("chat-messagepins.locate_original");

  const selectionStyle: CSSProperties | undefined = selection
    ? {
        position: "fixed",
        left: `${selection.left}px`,
        top: `${selection.top}px`,
        transform: selection.above ? "translate(-50%, -100%)" : "translate(-50%, 0)",
        zIndex: 45,
      }
    : undefined;

  return (
    <div className="flex h-full min-h-0 flex-col bg-page" data-pinned-message-panel={id}>
      <PanelHeader
        icon="pin"
        title={t("chat-messagepins.panel_title")}
        subtitle={subtitle ? <span title={exactTime(ts) || undefined}>{subtitle}</span> : undefined}
        onClose={onClose}
        actions={
          <div className="flex shrink-0 items-center gap-1">
            {showSwitcher && (
              <button
                type="button"
                data-pinned-panel-switcher
                aria-haspopup="menu"
                aria-expanded={Boolean(switcherAnchor)}
                aria-label={switcherLabel}
                title={switcherLabel}
                onClick={(e) => setSwitcherAnchor(switcherAnchor ? null : e.currentTarget)}
                className={cx(
                  "touch-hit inline-flex h-7 shrink-0 items-center gap-0.5 rounded-control px-2 text-xs font-medium whitespace-nowrap text-ink-2 tabular-nums transition-colors hover:bg-hover hover:text-ink motion-reduce:transition-none",
                  switcherAnchor && "bg-hover text-ink",
                )}
              >
                <span>{switcherCount}</span>
                <Icon name="chevron" size={11} stroke={2.1} className="text-ink-3" />
              </button>
            )}
            {canLocate && (
              <button
                type="button"
                data-pinned-panel-locate=""
                aria-label={locateLabel}
                title={locateLabel}
                onClick={handleLocate}
                className="touch-hit flex size-7 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink motion-reduce:transition-none"
              >
                <Icon name="target" size={14} />
              </button>
            )}
            {text.trim() && (
              <button
                type="button"
                data-pinned-panel-pin
                aria-pressed={isPinned}
                aria-label={pinLabel}
                title={pinLabel}
                onClick={handleTogglePin}
                className={cx(
                  "touch-hit flex size-7 shrink-0 items-center justify-center rounded-control transition-colors motion-reduce:transition-none",
                  isPinned
                    ? "bg-accent-tint/70 text-accent-ink hover:bg-accent-tint"
                    : "text-ink-3 hover:bg-hover hover:text-ink",
                )}
              >
                <Icon name="pin" size={14} className={isPinned ? "fill-current" : undefined} />
              </button>
            )}
          </div>
        }
      />

      <div
        ref={bodyRef}
        data-pinned-message-body
        className="relative min-h-0 flex-1 overflow-y-auto px-5 py-5 select-text"
      >
        {text.trim() ? (
          <div className="min-w-0 text-ink [overflow-wrap:anywhere]">
            <BlockShareContext.Provider value={handleShareBlock}>
              <Markdown text={text} mid={mid} cwd={cwd} lineBreaks skipFade />
            </BlockShareContext.Provider>
          </div>
        ) : (
          <p data-pinned-message-empty className="text-sm text-ink-3">
            {panel.excerpt || makePinExcerpt(text) || t("chat-messagepins.panel_empty")}
          </p>
        )}
      </div>

      {switcherAnchor && switcherItems.length > 0 && (
        <Menu anchor={switcherAnchor} onClose={() => setSwitcherAnchor(null)} items={switcherItems} width={280} />
      )}

      {selection && typeof document !== "undefined" &&
        createPortal(
          <div
            role="toolbar"
            aria-label={t("chat-messagepins.selection_actions")}
            data-pinned-selection-bar=""
            data-side-panel=""
            style={selectionStyle}
            onMouseDown={(e) => e.preventDefault()}
            onPointerDown={(e) => e.preventDefault()}
            className="flex items-center gap-1 rounded-control border border-line bg-surface p-1 shadow-overlay"
          >
            {draftKey && (
              <button
                type="button"
                data-pinned-quote-ask=""
                onClick={handleQuoteSelection}
                className="inline-flex h-7 items-center gap-1.5 rounded-chip px-2.5 text-xs font-medium whitespace-nowrap text-ink transition-colors hover:bg-hover hover:text-accent-ink motion-reduce:transition-none"
              >
                <Icon name="quote" size={13} className="shrink-0 text-accent-ink" />
                <span>{t("chat-messagepins.quote_to_ask")}</span>
              </button>
            )}
            <button
              type="button"
              data-pinned-selection-copy=""
              aria-label={t("chat-messageactions.copy")}
              title={t("chat-messageactions.copy")}
              onClick={handleCopySelection}
              className="flex size-7 items-center justify-center rounded-chip text-ink-2 transition-colors hover:bg-hover hover:text-ink motion-reduce:transition-none"
            >
              <Icon name="copy" size={13} />
            </button>
            <button
              type="button"
              data-pinned-selection-share-image=""
              aria-label={t("chat-messagepins.share_image")}
              title={t("chat-messagepins.share_image")}
              onClick={handleShareSelectionImage}
              className="flex size-7 items-center justify-center rounded-chip text-ink-2 transition-colors hover:bg-hover hover:text-ink motion-reduce:transition-none"
            >
              <Icon name="share" size={13} />
            </button>
          </div>,
          document.body,
        )}
    </div>
  );
}
