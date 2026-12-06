// A comment on picked words or on lines of code (#2437, #11585): a single compact chip above the composer
// (`CommentsChip`, opening a popover list to jump to any pin or remove one), and in a sent bubble the same kind of chip
// (`SentCommentsChip`) whose card shows each comment in full (`CommentBlock`).
// The number is the one the spot carries in the transcript (`CommentMarks.tsx`) and the one the agent reads.
import { lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import { jumpToComment, readElementBounds, sameBounds } from "../../lib/comment-marks";
import { codePreview, diffLabel, openSpot, rangeLabel, type CodeSpot, type ElementSpot } from "../../lib/comments";
import { openPanel, type Panel } from "../../lib/panel";
import { getSession } from "../../lib/store";
import { uuid } from "../../lib/format";
import { addressOf } from "../../lib/preview";
import { cancelNote, setCommentImages, setNote, type CommentImage, type CommentImagePicker, type DraftQuote } from "../../lib/drafts";
import { cx, EASE, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import type { CommentBarAnchor, CommentBarBounds } from "./CommentBar";
import { CommentBarOverlay, preloadCommentBar } from "./CommentBarOverlay";
import { lazyOverlay } from "../LazyOverlay";
import { t } from "../../i18n";

/** `staged`, `unstaged`, `commit 1a2b3c4d`, worded for the reader. */
export function diffName(d: NonNullable<CodeSpot["diff"]>): string {
  if (d.kind === "review") {
    if (d.scope === "uncommitted") return t("chat-comments.review_uncommitted");
    return t(d.scope === "branch" ? "chat-comments.review_branch" : d.scope === "turn" ? "chat-comments.review_turn" : "chat-comments.review_since", { sha: d.base });
  }
  return d.kind === "commit" ? t("chat-comments.commit", { sha: diffLabel(d).slice(7) }) : t(d.kind === "staged" ? "chat-comments.staged" : "chat-comments.unstaged");
}

/** `src/app.ts:12-14 · staged`, worded for the reader. */
export function spotWhere(s: CodeSpot): string {
  return [`${s.file}:${rangeLabel(s.from, s.to)}`, s.old ? t("chat-comments.side_old") : "", s.diff ? diffName(s.diff) : ""].filter(Boolean).join(" · ");
}

/** `button.save · /settings`: an element comment's element and the page it is on. */
export function elementWhere(e: ElementSpot): string {
  return [e.selector, e.port ? addressOf(e.url, e.port) : e.url].join(" · ");
}

/** Where a comment points in a reply, a file, or a preview. */
export function whereOf(c: NonNullable<DraftQuote["comment"]>): string {
  if (c.image) return t("chat-comments.image_target", { src: c.image.src });
  if (c.file) return c.file.location;
  return c.element ? elementWhere(c.element) : c.spot ? spotWhere(c.spot) : "";
}

/** Lines of code (or of an element's HTML) a comment carries beyond the ones sent. */
function omittedOf(c: NonNullable<DraftQuote["comment"]>): number {
  return c.element?.omitted ?? c.spot?.omitted ?? 0;
}

/** The round number a comment carries, in the popover and next to its words in the transcript. */
export function NumberDot({ n, className }: { n: number; className?: string }) {
  return (
    <span aria-hidden className={cx("flex size-4 shrink-0 items-center justify-center rounded-full bg-accent text-[10px] leading-none font-semibold text-white tabular-nums", className)}>
      {n}
    </span>
  );
}

/** The words or the lines a comment is about: code in mono, one line of it each. */
function Excerpt({ q, lines }: { q: DraftQuote; lines: number }) {
  const spot = q.comment?.spot ?? q.comment?.element;
  const text = q.text.trim();
  if (!text) return null;
  if (spot) {
    return (
      <span className="flex min-w-0 flex-col font-mono text-[12px] leading-[1.5] text-ink-2" data-comment-excerpt>
        {codePreview(text, lines).map((l, i) => (
          <span key={i} className="truncate whitespace-pre">
            {l || " "}
          </span>
        ))}
      </span>
    );
  }
  return (
    <span className={cx(lines === 3 ? "line-clamp-3" : "line-clamp-2", "text-[12.5px] leading-[1.5] text-ink-2 [overflow-wrap:anywhere]")} data-comment-excerpt>
      {text}
    </span>
  );
}

/** Recover the viewer target from a sent comment in its Agent session. Drafts already carry the original target. */
export function fileCommentPanel(file: NonNullable<DraftQuote["comment"]>["file"], mid?: string, sid?: string): Extract<Panel, { kind: "file" }> | undefined {
  if (!file) return;
  if (file.panel) return file.markdown ? { ...file.panel, markdown: file.markdown } : file.panel;
  if (!mid || !sid) return;
  const cwd = getSession(mid, sid)?.cwd;
  if (file.markdown) {
    if (file.markdown.mid !== mid) return;
    return { kind: "file", mid, sid, cwd, path: file.markdown.path, markdown: file.markdown };
  }
  const range = /^(.+):([1-9]\d*)(?:-([1-9]\d*))?$/.exec(file.location);
  if (range) {
    const line = Number(range[2]);
    const to = Number(range[3] ?? range[2]);
    if (Number.isSafeInteger(line) && Number.isSafeInteger(to) && to >= line) {
      return { kind: "file", mid, sid, cwd, path: range[1], line, to };
    }
  }
  return { kind: "file", mid, sid, cwd, path: file.location };
}

export interface CommentPreviewTarget {
  mid: string;
  sid: string;
  cwd: string;
  port: number;
  path: string;
  element: ElementSpot;
}

export interface CommentNavigationHandlers {
  /** Machine and session context for resolving sent file comments when no panel target is stored. */
  mid?: string;
  sid?: string;
  /** Opens a file viewer panel for a file comment instead of the default side-panel singleton. */
  openFile?: (target: Extract<Panel, { kind: "file" }>) => boolean | void;
  /** Opens a preview panel for an element comment instead of the default side-panel singleton. */
  openPreview?: (target: CommentPreviewTarget) => boolean | void;
  /** Opens a code or diff spot instead of the default `openSpot` singleton. */
  openSpot?: (spot: CodeSpot) => boolean;
  /** Scrolls to a text comment in the transcript instead of the default `jumpToComment` singleton. */
  jumpToText?: (id: string) => boolean;
  /** Reports a jump-unavailable notice instead of the default `toast` singleton. */
  onNotice?: (message: string) => void;
}

/** Goes back to where the comment was made: the words in the transcript, or the file / diff at its lines. */
export function goToComment(q: DraftQuote, handlers?: CommentNavigationHandlers): boolean {
  const c = q.comment;
  if (!c) return false;
  const notice = handlers?.onNotice ?? toast;
  if (c.image) {
    const { item, src } = c.image;
    const key = `${handlers?.mid}/${handlers?.sid}`;
    const chat = [...document.querySelectorAll<HTMLElement>("[data-chat-draft-key]")].find((el) => el.dataset.chatDraftKey === key);
    const reply = [...chat?.querySelectorAll<HTMLElement>("[data-items]") ?? []].find((el) => el.dataset.items?.split(/\s+/).includes(item));
    if (!reply) {
      notice(t("chat-comments.jump_image_gone"));
      return false;
    }
    // A gallery only draws its first six tiles. The reply remains the entry point for the rest.
    const tile = [...reply.querySelectorAll<HTMLButtonElement>("button[data-reply-picture-src]")].find((el) => el.dataset.replyPictureSrc === src);
    (tile ?? reply).scrollIntoView({ block: "center" });
    tile?.focus({ preventScroll: true });
    return true;
  }
  const file = fileCommentPanel(c.file, handlers?.mid, handlers?.sid);
  if (file) {
    // Jump again even if the same file is open and the viewer has switched modes or scrolled away.
    const target = { ...file, navigationId: uuid() };
    if (handlers?.openFile) {
      const ok = handlers.openFile(target) !== false;
      if (!ok) notice(t("chat-comments.jump_code_gone"));
      return ok;
    }
    openPanel(target);
    return true;
  }
  if (c.element) {
    const e = c.element;
    // the preview of that session, at the page the element was on
    if (!e.mid || !e.sid || !e.cwd || !e.port) {
      notice(t("chat-comments.jump_code_gone"));
      return false;
    }
    const rawPath = addressOf(e.url, e.port);
    const path = rawPath.startsWith("/") ? rawPath : "/";
    if (handlers?.openPreview) {
      const ok = handlers.openPreview({ mid: e.mid, sid: e.sid, cwd: e.cwd, port: e.port, path, element: e }) !== false;
      if (!ok) notice(t("chat-comments.jump_code_gone"));
      return ok;
    }
    openPanel({ kind: "preview", mid: e.mid, sid: e.sid, cwd: e.cwd, port: e.port, path });
    return true;
  }
  if (c.spot) {
    const ok = handlers?.openSpot ? handlers.openSpot(c.spot) : openSpot(c.spot);
    if (!ok) notice(t("chat-comments.jump_code_gone"));
    return ok;
  }
  if (q.id && (handlers?.jumpToText ?? jumpToComment)(q.id)) return true;
  notice(t("chat-chatview.search_not_found"));
  return false;
}

const CommentsPopover = lazyOverlay(() => import("./CommentsPopover").then((m) => m.CommentsPopover));
export const preloadCommentsPopover = CommentsPopover.preload;

function readChipPaneBounds(chip: HTMLElement | null): CommentBarBounds | null {
  if (!chip) return null;
  const pane = chip.closest("[data-chat-pane]");
  const scroller = pane?.querySelector("[data-chat-scroll]");
  const scrollBounds = readElementBounds(scroller);
  if (scrollBounds) return scrollBounds;
  const paneBounds = readElementBounds(pane);
  if (paneBounds) return paneBounds;
  const dock = chip.closest("[data-chat-dock]");
  const dockBounds = readElementBounds(dock);
  if (dockBounds) {
    const chipRect = chip.getBoundingClientRect();
    const bottom = chipRect.top > 0 ? chipRect.top : dockBounds.bottom;
    return { left: dockBounds.left, top: 0, right: dockBounds.right, bottom };
  }
  return null;
}

/** Single compact `"N comments"` chip above the composer; clicking opens a popover list to jump to a pin, edit a note, or remove one. */
export function CommentsChip({ draftKey, comments, onRemove, onAddImages }: {
  draftKey?: string; comments: readonly DraftQuote[]; onRemove: (id: string) => void; onAddImages?: CommentImagePicker;
}) {
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<{
    id: string; n: number; context: string; originalBody: string; originalImages?: readonly CommentImage[]; anchor: CommentBarAnchor | null;
  } | null>(null);
  const [paneBounds, setPaneBounds] = useState<CommentBarBounds | null>(null);
  const editedQuote = editing && comments.find((q) => q.id === editing.id);
  const chipRef = useRef<HTMLButtonElement>(null);
  const popRef = useRef<HTMLDivElement>(null);

  const syncPaneBounds = useCallback(() => {
    const next = readChipPaneBounds(chipRef.current);
    setPaneBounds((prev) => (sameBounds(prev, next) ? prev : next));
  }, []);

  useEffect(() => {
    if (editing && !editedQuote) setEditing(null);
  }, [editing, editedQuote]);

  useEffect(() => {
    if (!editing) return;
    syncPaneBounds();
    const chip = chipRef.current;
    const container = chip?.closest("[data-chat-pane]") ?? chip?.closest("[data-chat-dock]") ?? null;
    const scroller = container?.querySelector("[data-chat-scroll]") ?? null;
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(syncPaneBounds) : null;
    if (ro && container) ro.observe(container);
    if (ro && scroller) ro.observe(scroller);
    window.addEventListener("resize", syncPaneBounds);
    return () => {
      ro?.disconnect();
      window.removeEventListener("resize", syncPaneBounds);
    };
  }, [editing, syncPaneBounds]);

  const dismissCleanup = useRef<(() => void) | null>(null);
  const close = () => {
    dismissCleanup.current?.();
    dismissCleanup.current = null;
    setOpen(false);
  };
  const armDismissal = () => {
    dismissCleanup.current?.();
    const onDown = (e: PointerEvent) => {
      if (!(e.target instanceof Node)) return;
      if (chipRef.current?.contains(e.target) || popRef.current?.contains(e.target)) return;
      close();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      close();
      chipRef.current?.focus({ preventScroll: true });
    };
    document.addEventListener("pointerdown", onDown, true);
    window.addEventListener("keydown", onKey, true);
    dismissCleanup.current = () => {
      document.removeEventListener("pointerdown", onDown, true);
      window.removeEventListener("keydown", onKey, true);
    };
  };
  useEffect(() => () => dismissCleanup.current?.(), []);

  if (!comments.length) return null;

  const label = t("chat-comments.count", { count: comments.length });
  const popover = open ? (
    <CommentsPopover
      draftKey={draftKey}
      comments={comments}
      chipRef={chipRef}
      popRef={popRef}
      onClose={close}
      onRemove={onRemove}
      onEdit={(q, n, context) => {
        const r = chipRef.current?.getBoundingClientRect();
        const c = q.comment!;
        close();
        syncPaneBounds();
        setEditing({
          id: q.id!,
          n,
          context,
          originalBody: c.body,
          originalImages: q.images,
          anchor: r && (r.width > 0 || r.height > 0) ? { x: (r.left + r.right) / 2, top: r.top, bottom: r.bottom } : null,
        });
      }}
    />
  ) : null;

  return (
    <div className="flex items-center" data-comment-chip-row>
      <button
        ref={chipRef}
        type="button"
        data-comment-chip
        aria-expanded={open}
        aria-haspopup="dialog"
        onClick={() => {
          if (open) close();
          else {
            if (draftKey) void preloadCommentBar().catch(() => {});
            armDismissal();
            setOpen(true);
          }
          // Edits are live-persisted to the quote store via onDraftChange, so closing the editor keeps any typed note.
          setEditing(null);
        }}
        className="inline-flex h-7 max-w-full items-center gap-1.5 rounded-full bg-accent-tint px-2.5 text-[12px] font-medium whitespace-nowrap text-accent-ink transition-[filter,transform] duration-150 hover:brightness-95 active:scale-[0.98] dark:hover:brightness-110"
        style={{ animation: `pop-in 160ms ${EASE} both` }}
      >
        <Icon name="chat" size={12} className="shrink-0" />
        <span className="tabular-nums">{label}</span>
        <Icon name="chevron" size={11} className={cx("shrink-0 transition-transform duration-150", open && "rotate-180")} />
      </button>
      {popover}
      {editing && editedQuote && draftKey && (
        <CommentBarOverlay
          key={editing.id}
          anchor={editing.anchor}
          bounds={paneBounds}
          number={editing.n}
          context={editing.context}
          showContextOnDesktop
          initialValue={editing.originalBody}
          images={editedQuote.images}
          onAddImages={onAddImages && !editedQuote.comment?.spot && !editedQuote.comment?.element
            ? (files, signal) => onAddImages(editing.id, files, signal) : undefined}
          onRemoveImage={(id) => setCommentImages(draftKey, editing.id, (images) => images.filter((image) => image.id !== id))}
          autoFocus
          captureEscape
          onJumpToSource={
            editedQuote.comment?.anchor || editedQuote.comment?.image || editedQuote.comment?.file || editedQuote.comment?.spot || editedQuote.comment?.element
              ? () => {
                  const [mid, ...sid] = draftKey.split("/");
                  const jumped = goToComment(editedQuote, { mid, sid: sid.join("/") });
                  if (jumped && editedQuote.comment?.image) setEditing(null);
                }
              : undefined
          }
          onDraftChange={(next) => {
            setNote(draftKey, editing.id, next, true);
          }}
          onSave={(body) => {
            setNote(draftKey, editing.id, body, true);
            setEditing(null);
          }}
          onCancel={() => {
            cancelNote(draftKey, editing.id, editing.originalBody, editing.originalImages);
            setEditing(null);
          }}
          onDismiss={() => setEditing(null)}
          onYield={() => setEditing(null)}
          onDelete={() => {
            onRemove(editing.id);
            setEditing(null);
          }}
          ariaLabel={t("chat-comments.note_label", { n: editing.n })}
        />
      )}
    </div>
  );
}

/** One comment of a sent bubble: its quote, its number, and how to open its source again (Quote.tsx QuoteStack). */
export interface SentComment {
  quote: DraftQuote;
  n: number;
  open?: () => void;
}

// The chip's hover and pin (ui/useHoverPopover.ts) come with its card's module: a bubble with comments draws this face at
// once, and the live chip, the same face, replaces it as soon as that small module is in.
const SentCommentsChipLive = lazy(() => import("./SentCommentsPopover").then((m) => ({ default: m.SentCommentsChipLive })));

/** A sent bubble's comments, folded as the composer folds them (the owner, 2026-12-02): one "N comments" chip in the
 *  composer chip's look. A pointer resting on it shows every comment in full (SentCommentsPopover), each with its jump
 *  back; a click (Enter, a tap) pins that card open (ui/useHoverPopover.ts). */
export function SentCommentsChip({ comments }: { comments: readonly SentComment[] }) {
  if (!comments.length) return null;
  return (
    <Suspense fallback={<SentCommentsChipFace count={comments.length} />}>
      <SentCommentsChipLive comments={comments} />
    </Suspense>
  );
}

/** The chip as drawn: its count, and the chevron turned while its card is open. */
export function SentCommentsChipFace({ count, open, ...button }: { count: number; open?: boolean } & React.ComponentProps<"button">) {
  return (
    <button
      type="button"
      data-sent-comments-chip
      aria-expanded={Boolean(open)}
      aria-haspopup="dialog"
      {...button}
      className="inline-flex h-7 max-w-full items-center gap-1.5 self-start rounded-full bg-accent-tint px-2.5 text-[12px] font-medium whitespace-nowrap text-accent-ink transition-[filter,transform] duration-150 hover:brightness-95 active:scale-[0.98] dark:hover:brightness-110"
    >
      <Icon name="chat" size={12} className="shrink-0" />
      <span className="tabular-nums">{t("chat-comments.count", { count })}</span>
      <Icon name="chevron" size={11} className={cx("shrink-0 transition-transform duration-150", open && "rotate-180")} />
    </button>
  );
}

export interface CommentBlockProps {
  quote: DraftQuote;
  n: number;
  /** Explicit click handler for jumping back to the commented spot. */
  open?: () => void;
  /** Controlled navigation handlers used when `open` is omitted. */
  navigation?: CommentNavigationHandlers;
}

/** A comment in a sent bubble: its number and where, the words or the code, the note. The code one opens its file or
 *  diff when the session's folder is known (`cwd`). */
export function CommentBlock({ quote, n, open, navigation }: CommentBlockProps) {
  const c = quote.comment!;
  const where = whereOf(c);
  const onOpen = open ?? (navigation ? () => { goToComment(quote, navigation); } : undefined);
  const head = (
    <>
      <NumberDot n={n} />
      <span className="shrink-0">{t("chat-comments.comment_n", { n })}</span>
    </>
  );
  const headClass = "flex max-w-full min-w-0 items-center gap-1.5 text-[12px] font-medium whitespace-nowrap text-ink-3";
  return (
    <div className="flex min-w-0 gap-2 rounded-[8px] bg-ink/[0.05] py-1.5 pr-2.5 pl-2 whitespace-normal" data-quote data-comment-block={n}>
      <span aria-hidden className="w-[3px] shrink-0 self-stretch rounded-full bg-accent/60" />
      <div className="flex min-w-0 flex-1 flex-col items-start gap-1">
        {onOpen ? (
          <button type="button" onClick={onOpen} title={t("chat-comments.jump")} className={cx(headClass, "rounded-[6px] transition-colors hover:bg-hover-2")}>
            {head}
          </button>
        ) : (
          <span className={headClass}>{head}</span>
        )}
        {where && <span className={cx("max-w-full font-mono text-[11px] text-ink-3", c.image ? "[overflow-wrap:anywhere]" : "truncate")}>{where}</span>}
        {!c.image && <Excerpt q={quote} lines={3} />}
        {omittedOf(c) > 0 && <span className="text-[11px] text-ink-3">{t("chat-comments.omitted", { count: omittedOf(c) })}</span>}
        {c.body && <span className="text-[13px] leading-[1.55] whitespace-pre-wrap text-ink [overflow-wrap:anywhere]">{c.body}</span>}
      </div>
    </div>
  );
}
