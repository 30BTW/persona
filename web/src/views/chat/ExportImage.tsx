// Share as image (#9469, #26108; iOS ChatExportSheet / ChatExportRenderer): renders picked messages into crisp 2×/3×
// PNGs with optional card framing, 390px compact or 640px wide width, follow/light/dark theme, and a restrained Persona
// brand footer (app icon + Persona + github.com/nwverse/persona). Decoupled from Picking/MessagePick via ShareImageSource
// (lib/share-image.ts) and loaded lazily on first user intent with html-to-image through views/chat/share-image.ts
// (FIRST_SCREEN_BUDGET).
import { Fragment, useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../../i18n";
import { errorText, imageURL } from "../../lib/api";
import { BASE } from "../../lib/base";
import type { ForwardChat, ForwardPick } from "../../lib/forward";
import { forwardDraftOf } from "../../lib/forward-draft";
import { managerOf, useRoster } from "../../lib/managers";
import { agentLabel } from "../../lib/mentions";
import { exportMessages, exportSubtitle, pageHeight, pagePlan, type ExportMessage, type Slice } from "../../lib/pick-export";
import type { ShareImageSelectionSource, ShareImageSource } from "../../lib/share-image";
import { getSession } from "../../lib/store";
import { SCHEME_ATTR } from "../../lib/terminal-scheme-attr";
import { SessionMark } from "../../ui/AgentMark";
import { CardConversation, CardExportMode, CardItem } from "../../ui/AssistantCard";
import { Button, cx, Dialog, Spinner, Switch, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import { ReplyPicturesExport } from "../../ui/ReplyImages";
import { useDark } from "../../ui/use-dark";
import { Segmented } from "../assistant/parts";
import { PersonaAvatar, usePersona } from "../assistant/Persona";
import { ViewMarkdownRenderer } from "../extensions/ViewBody";
import { ViewMarkdown } from "../extensions/ViewMarkdown";

export type ShareWidthMode = "narrow" | "wide";
export type ShareThemeMode = "auto" | "light" | "dark";

/** Canvas widths (CSS px): phone-width compact card (390) and wide card (640) for code/tables. */
export const WIDTH_PRESETS: Record<ShareWidthMode, number> = { narrow: 390, wide: 640 };
/** Default phone-width picture, in CSS px. */
export const WIDTH = WIDTH_PRESETS.narrow;

const REPO_URL_TEXT = "github.com/nwverse/persona";
const GAP = 16;
const FOOT_GAP = 18;
const EXIT_UNMOUNT_MS = 400;
/** The chat's user bubble (SegmentView, 12 px corners), shared by a picked message and a selected excerpt. */
const USER_BUBBLE = "max-w-full rounded-[12px] bg-user-bubble px-4 py-2.5 whitespace-pre-wrap text-ink [overflow-wrap:anywhere]";
const EMPTY_PICKS: readonly ForwardPick[] = [];

interface Page {
  url: string;
  blob: Blob;
}

interface SheetLayout {
  canvasWidth: number;
  contentWidth: number;
  outerPad: number;
  cardPadX: number;
  cardPadTop: number;
  cardPadBottom: number;
  verticalChrome: number;
}

function sheetLayout(widthMode: ShareWidthMode, framed: boolean): SheetLayout {
  const canvasWidth = WIDTH_PRESETS[widthMode];
  if (framed) {
    const outerPad = widthMode === "wide" ? 24 : 16;
    const cardPadX = widthMode === "wide" ? 24 : 18;
    const cardPadTop = widthMode === "wide" ? 24 : 18;
    const cardPadBottom = widthMode === "wide" ? 20 : 16;
    return {
      canvasWidth,
      contentWidth: canvasWidth - outerPad * 2 - cardPadX * 2,
      outerPad,
      cardPadX,
      cardPadTop,
      cardPadBottom,
      verticalChrome: outerPad * 2 + cardPadTop + cardPadBottom,
    };
  }
  const padX = widthMode === "wide" ? 28 : 16;
  const padTop = widthMode === "wide" ? 28 : 24;
  const padBottom = widthMode === "wide" ? 20 : 16;
  return {
    canvasWidth,
    contentWidth: canvasWidth - padX * 2,
    outerPad: 0,
    cardPadX: padX,
    cardPadTop: padTop,
    cardPadBottom: padBottom,
    verticalChrome: padTop + padBottom,
  };
}

/** Sharp on every screen: 2× or 3×. */
function scaleNow(): number {
  return Math.min(3, Math.max(2, Math.round(typeof devicePixelRatio === "number" ? devicePixelRatio : 2)));
}

export interface ExportImageProps {
  open?: boolean;
  source: ShareImageSource;
  onClose: () => void;
}

export function ExportImage({ open = true, source, onClose }: ExportImageProps) {
  const [include, setIncludeState] = useState(() => source.initialInclude ?? source.kind === "messages");
  const [expandEdges, setExpandEdges] = useState(false);
  const [heading, setHeading] = useState(true);
  const [footer, setFooter] = useState(true);
  const [framed, setFramed] = useState(true);
  const [widthMode, setWidthMode] = useState<ShareWidthMode>("narrow");
  const [themeMode, setThemeMode] = useState<ShareThemeMode>("auto");

  const pageDark = useDark();
  const resolvedScheme: "light" | "dark" = themeMode === "auto" ? (pageDark ? "dark" : "light") : themeMode;
  const isDark = resolvedScheme === "dark";
  const schemeAttr = themeMode === "auto" ? undefined : resolvedScheme;
  const layout = useMemo(() => sheetLayout(widthMode, framed), [widthMode, framed]);

  const offered = source.kind === "messages" ? source.with.length > source.without.length : Boolean(source.question);
  const canExpandEdges = source.kind === "selection" && Boolean(source.snapshot.hasPartialEdges && source.snapshot.expandedHtml);
  const activeSelectionHtml = source.kind === "selection"
    ? (canExpandEdges && expandEdges && source.snapshot.expandedHtml ? source.snapshot.expandedHtml : source.snapshot.html)
    : null;
  const picks = useMemo<readonly ForwardPick[]>(() => {
    if (source.kind === "messages") return offered && include ? source.with : source.without;
    return include && source.question ? [source.question] : EMPTY_PICKS;
  }, [source, offered, include]);
  const chat = source.chat;

  const [messages, setMessages] = useState<ExportMessage[] | null>(null);
  const [pages, setPages] = useState<Page[] | null>(null);
  const [failed, setFailed] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);
  const [plan, setPlan] = useState<{ slices: Slice[][]; heights: number[] } | null>(null);
  const measure = useRef<HTMLDivElement>(null);
  const pageRefs = useRef<(HTMLDivElement | null)[]>([]);
  const roster = useRoster();
  const persona = usePersona();
  const brand = (roster ? managerOf(roster, roster.default)?.name : "") || persona.name;
  const agent = chat.assistant ? brand : chat.session ? agentLabel(chat.session) : "";
  const scale = useMemo(scaleNow, []);

  const setInclude = (on: boolean) => {
    if (source.kind === "messages" && source.onIncludeChange?.(on) === false) return;
    setIncludeState(on);
  };

  // 1. Read full message bodies (resolving any hub-paged items). Selection-only mode resolves immediately when no question is included.
  useEffect(() => {
    if (!open) return;
    let live = true;
    setPages(null);
    setPlan(null);
    setFailed(null);
    if (picks.length === 0) {
      setMessages([]);
      return;
    }
    setMessages(null);
    exportMessages(picks.map((p) => forwardDraftOf(chat, p))).then(
      (m) => live && setMessages(m),
      (e: unknown) => live && setFailed(errorText(e)),
    );
    return () => {
      live = false;
    };
  }, [open, picks, chat, attempt]);

  // 2. Render offscreen, settle fonts/images/diagrams, measure blocks and plan pages for the active width & chrome.
  useEffect(() => {
    const box = measure.current;
    if (!open || !messages || !box || plan) return;
    let live = true;
    void settle(box).then(() => {
      if (!live) return;
      const blocks = [...box.querySelectorAll<HTMLElement>(":scope > [data-export-block]")];
      const heights = blocks.map((b) => b.offsetHeight);
      const footHeight = footer ? (box.querySelector<HTMLElement>("[data-export-foot]")?.offsetHeight ?? 0) + FOOT_GAP : 0;
      const room = Math.max(120, pageHeight(layout.canvasWidth, scale) - layout.verticalChrome - footHeight);
      const gaps = blocks.map((_, i) => (i === 0 ? 0 : GAP));
      setPlan({ slices: pagePlan(heights, gaps, room), heights });
    });
    return () => {
      live = false;
    };
  }, [open, messages, heading, footer, layout, plan, scale, activeSelectionHtml]);

  // Any visual option change triggers a fresh measurement and render pass.
  useEffect(() => {
    setPlan(null);
    setPages(null);
    setFailed(null);
  }, [heading, footer, framed, widthMode, themeMode, pageDark, expandEdges]);

  // 3. Rasterize each planned page into a PNG via html-to-image, using the page node's own resolved theme background.
  useEffect(() => {
    if (!open || !plan) return;
    let live = true;
    const urls: string[] = [];
    void (async () => {
      try {
        const { toBlob, getFontEmbedCSS } = await import("html-to-image");
        const nodes = pageRefs.current.slice(0, plan.slices.length).filter((n): n is HTMLDivElement => Boolean(n));
        await Promise.all(nodes.map(settle));
        const fontEmbedCSS = nodes[0] ? await getFontEmbedCSS(nodes[0]) : "";
        const out: Page[] = [];
        for (const node of nodes) {
          const background = getComputedStyle(node).backgroundColor || getComputedStyle(document.body).backgroundColor;
          const blob = await toBlob(node, { pixelRatio: scale, backgroundColor: background, fontEmbedCSS, filter: keep });
          if (!blob) throw new Error(t("chat-exportimage.failed"));
          const url = URL.createObjectURL(blob);
          urls.push(url);
          out.push({ url, blob });
          if (!live) return;
        }
        if (live) setPages(out);
      } catch (e) {
        if (live) setFailed(errorText(e));
      }
    })();
    return () => {
      live = false;
      urls.forEach((u) => URL.revokeObjectURL(u));
    };
  }, [open, plan, scale, resolvedScheme, framed, widthMode, footer, heading, activeSelectionHtml]);

  const working = !failed && !pages;
  const copy = async () => {
    const page = pages?.[0];
    if (!page) return;
    try {
      await navigator.clipboard.write([new ClipboardItem({ "image/png": page.blob })]);
      toast(t("chat-exportimage.copied"), "ok");
    } catch {
      toast(t("chat-exportimage.copy_failed"), "error");
    }
  };
  const download = () => {
    pages?.forEach((p, i) => {
      const a = document.createElement("a");
      a.href = p.url;
      a.download = `Persona-${i + 1}.png`;
      document.body.appendChild(a);
      a.click();
      a.remove();
    });
  };

  // Offscreen sheet: scoped with data-terminal-scheme when forcing light or dark so semantic tokens resolve accurately
  // regardless of the host browser's active scheme.
  const subtitleMessages = useMemo(() => {
    if (!messages) return [];
    if (source.kind !== "selection") return messages;
    const tsIso = selectionTimestampIso(source.ts);
    return tsIso ? [...messages, { id: "__selection_ts", role: "persona" as const, author: "", text: "", time: tsIso, images: [] }] : messages;
  }, [messages, source]);
  const blocks = messages
    ? exportBlocks(
      messages,
      chat,
      heading,
      exportSubtitle(subtitleMessages, agent),
      source.kind === "selection" && activeSelectionHtml !== null
        ? { source, html: activeSelectionHtml, fallbackAuthor: agent || brand }
        : undefined,
    )
    : [];
  const foot = (n: number, of: number) => <ExportFoot name={brand} dark={isDark} page={of > 1 ? `${n}/${of}` : undefined} />;
  const pageBg = framed ? "var(--canvas)" : "var(--page)";
  const sheetAttrs = schemeAttr ? { [SCHEME_ATTR]: schemeAttr } : {};
  const sheetClass = themeMode === "dark" ? "dark" : undefined;

  const sheet = open ? (
    <div aria-hidden className="pointer-events-none fixed top-0" style={{ left: -10000 }} data-export-sheet data-export-theme={resolvedScheme}>
      {!plan && messages && (
        <div
          {...sheetAttrs}
          className={sheetClass}
          style={{ width: layout.contentWidth, color: "var(--ink)", "--text-scale": 1 } as React.CSSProperties}
        >
          <div ref={measure} style={{ width: layout.contentWidth, display: "flex", flexDirection: "column", gap: GAP }}>
            {blocks}
            {footer && <div data-export-foot>{foot(1, 1)}</div>}
          </div>
        </div>
      )}
      {plan &&
        plan.slices.map((slices, n) => (
          <div
            key={n}
            ref={(el) => void (pageRefs.current[n] = el)}
            {...sheetAttrs}
            className={sheetClass}
            data-export-page-node={n + 1}
            data-export-theme={resolvedScheme}
            data-export-framed={framed ? "true" : "false"}
            data-export-width={layout.canvasWidth}
            style={{
              width: layout.canvasWidth,
              padding: layout.outerPad,
              background: pageBg,
              color: "var(--ink)",
              "--text-scale": 1,
            } as React.CSSProperties}
          >
            <div
              data-export-card={framed ? "framed" : "plain"}
              style={{
                padding: `${layout.cardPadTop}px ${layout.cardPadX}px ${layout.cardPadBottom}px`,
                display: "flex",
                flexDirection: "column",
                ...(framed
                  ? {
                    background: "var(--surface)",
                    borderRadius: "var(--radius-card)",
                    boxShadow: "var(--shadow-raised)",
                  }
                  : {}),
              }}
            >
              {slices.map((s, i) => (
                <div key={i} style={{ marginTop: i === 0 ? 0 : GAP, height: s.to - s.from, overflow: "hidden" }}>
                  <div style={{ marginTop: -s.from }}>{blocks[s.block]}</div>
                </div>
              ))}
              {footer && <div style={{ marginTop: FOOT_GAP }}>{foot(n + 1, plan.slices.length)}</div>}
            </div>
          </div>
        ))}
    </div>
  ) : null;

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("chat-forwardto.export_image")}
      width={520}
      footer={
        <>
          {pages?.length === 1 && (
            <Button icon="copy" onClick={() => void copy()} testId="export-copy">
              {t("chat-exportimage.copy_image")}
            </Button>
          )}
          <Button tone="primary" icon="download" disabled={!pages} onClick={download} testId="export-download">
            {pages && pages.length > 1 ? t("chat-exportimage.download_n", { count: pages.length }) : t("chat-exportimage.download")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-3" data-export-dialog>
        <div
          className="flex max-h-[36vh] flex-col items-center gap-2 overflow-y-auto rounded-control bg-field p-3"
          style={{ minHeight: 156 }}
          data-export-preview
        >
          {working && <Spinner />}
          {failed && (
            <div className="flex flex-col items-center gap-2 py-6 text-center">
              <span className="text-meta font-medium">{t("chat-exportimage.failed")}</span>
              <span className="text-submeta text-ink-3">{failed}</span>
              <Button onClick={() => setAttempt((a) => a + 1)}>{t("chat-exportimage.retry")}</Button>
            </div>
          )}
          {pages?.map((p, i) => (
            <Fragment key={p.url}>
              {pages.length > 1 && <span className="text-submeta text-ink-3">{t("chat-exportimage.page_of", { n: i + 1, count: pages.length })}</span>}
              <img
                src={p.url}
                alt={t("chat-exportimage.page_alt", { n: i + 1 })}
                className="w-full rounded-control shadow-card"
                style={{ maxWidth: widthMode === "narrow" ? WIDTH_PRESETS.narrow : undefined }}
                data-export-page={i + 1}
              />
            </Fragment>
          ))}
        </div>

        <div className="flex flex-col gap-2" data-export-controls>
          <div className="flex items-center justify-between gap-3">
            <span className="text-meta text-ink-2">{t("chat-exportimage.theme")}</span>
            <Segmented
              compact
              label={t("chat-exportimage.theme")}
              value={themeMode}
              onChange={setThemeMode}
              options={[
                { v: "auto", label: t("chat-exportimage.theme_auto") },
                { v: "light", label: t("chat-exportimage.theme_light") },
                { v: "dark", label: t("chat-exportimage.theme_dark") },
              ]}
            />
          </div>
          <div className="flex items-center justify-between gap-3">
            <span className="text-meta text-ink-2">{t("chat-exportimage.width")}</span>
            <Segmented
              compact
              label={t("chat-exportimage.width")}
              value={widthMode}
              onChange={setWidthMode}
              options={[
                { v: "narrow", label: t("chat-exportimage.width_narrow") },
                { v: "wide", label: t("chat-exportimage.width_wide") },
              ]}
            />
          </div>
          <div className="border-t border-line pt-2 flex flex-col gap-2">
            {canExpandEdges && (
              <label className="flex items-center gap-3">
                <span className="min-w-0 flex-1">
                  <span className="block text-meta">{t("chat-exportimage.expand_edges")}</span>
                  <span className="block text-submeta text-ink-3">{t("chat-exportimage.expand_edges_detail")}</span>
                </span>
                <Switch on={expandEdges} onChange={setExpandEdges} label={t("chat-exportimage.expand_edges")} />
              </label>
            )}
            {offered && (
              <label className="flex items-center gap-3">
                <span className="min-w-0 flex-1">
                  <span className="block text-meta">{t("chat-forwardto.include_questions")}</span>
                  <span className="block text-submeta text-ink-3">{t("chat-exportimage.include_detail")}</span>
                </span>
                <Switch on={include} onChange={setInclude} label={t("chat-forwardto.include_questions")} />
              </label>
            )}
            <label className="flex items-center gap-3">
              <span className="min-w-0 flex-1 text-meta">{t("chat-exportimage.card_frame")}</span>
              <Switch on={framed} onChange={setFramed} label={t("chat-exportimage.card_frame")} />
            </label>
            <label className="flex items-center gap-3">
              <span className="min-w-0 flex-1 text-meta">{t("chat-exportimage.title_and_date")}</span>
              <Switch on={heading} onChange={setHeading} label={t("chat-exportimage.title_and_date")} />
            </label>
            <label className="flex items-center gap-3">
              <span className="min-w-0 flex-1 text-meta">{t("chat-exportimage.brand_footer")}</span>
              <Switch on={footer} onChange={setFooter} label={t("chat-exportimage.brand_footer")} />
            </label>
          </div>
        </div>
      </div>
      {sheet && createPortal(<ViewMarkdownRenderer.Provider value={ViewMarkdown}>{sheet}</ViewMarkdownRenderer.Provider>, document.body)}
    </Dialog>
  );
}

export default ExportImage;

// ── Singleton lazy mount host (used by views/chat/share-image.ts openShareImage) ──

interface MountedHost {
  host: HTMLDivElement;
  root: Root;
  open: (source: ShareImageSource) => void;
}

let mounted: MountedHost | null = null;

function ShareImageHost({
  initial,
  onReady,
  onDispose,
}: {
  initial: ShareImageSource;
  onReady: (open: (source: ShareImageSource) => void) => void;
  onDispose: () => void;
}) {
  const [state, setState] = useState<{ source: ShareImageSource; seq: number; open: boolean }>({ source: initial, seq: 1, open: true });

  useEffect(() => {
    onReady((next) => setState((prev) => ({ source: next, seq: prev.seq + 1, open: true })));
  }, [onReady]);

  useEffect(() => {
    if (state.open) return;
    const timer = window.setTimeout(onDispose, EXIT_UNMOUNT_MS);
    return () => window.clearTimeout(timer);
  }, [state.open, onDispose]);

  return (
    <ExportImage
      key={state.seq}
      open={state.open}
      source={state.source}
      onClose={() => setState((prev) => ({ ...prev, open: false }))}
    />
  );
}

/** Mounts (or reuses) the singleton share-image dialog over the page; tears itself down after exit. */
export function mountShareImage(source: ShareImageSource): void {
  if (mounted) {
    if (mounted.host.isConnected) {
      mounted.open(source);
      return;
    }
    mounted.root.unmount();
    mounted = null;
  }
  const host = document.createElement("div");
  host.dataset.shareImageHost = "";
  document.body.append(host);
  const root = createRoot(host);
  let pending: ShareImageSource | null = null;
  let opener: ((next: ShareImageSource) => void) | null = null;
  const entry: MountedHost = {
    host,
    root,
    open(next) {
      if (opener) opener(next);
      else pending = next;
    },
  };
  mounted = entry;
  const dispose = () => {
    if (mounted === entry) mounted = null;
    root.unmount();
    host.remove();
  };
  root.render(
    <ShareImageHost
      initial={source}
      onReady={(fn) => {
        opener = fn;
        if (pending) {
          const next = pending;
          pending = null;
          fn(next);
        }
      }}
      onDispose={dispose}
    />,
  );
}

/** Unmounts the singleton share-image host immediately (used by tests to avoid leaking portals across cases). */
export function disposeShareImageHost(): void {
  if (!mounted) return;
  const current = mounted;
  mounted = null;
  current.root.unmount();
  current.host.remove();
}

/** What html-to-image draws: strips floating HTML bars, table copy controls, code block Copy/Wrap buttons (keeping
 *  the language label), and Mermaid toolbars; card controls render as elsewhere. */
export function keep(node: HTMLElement): boolean {
  if (node instanceof HTMLElement && node.closest("[data-html-card-actions], [data-table-copy]")) return false;
  return !(node instanceof HTMLButtonElement && node.closest("pre, [data-code-bar], [data-mermaid]"));
}

/** Until what loads later has: fonts, pictures, diagrams (at most 6 s), then two frames. */
async function settle(box: HTMLElement): Promise<void> {
  const until = Date.now() + 6000;
  await document.fonts?.ready;
  for (;;) {
    const images = [...box.querySelectorAll("img")].filter((i) => !i.complete);
    const diagrams = [...box.querySelectorAll("[data-mermaid]")].filter((d) => !d.querySelector("[data-mermaid-diagram], svg"));
    if ((!images.length && !diagrams.length) || Date.now() > until) break;
    await new Promise((r) => setTimeout(r, 100));
  }
  await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
}

function selectionTimestampIso(ts: string | number | undefined): string | undefined {
  if (typeof ts === "number" && Number.isFinite(ts)) return new Date(ts).toISOString();
  if (typeof ts === "string" && ts.trim()) return ts;
  return undefined;
}

/** The heading (with `heading`), then each message (and optional normalized selection block), as blocks the pages are built from. */
function exportBlocks(
  messages: ExportMessage[],
  chat: ForwardChat,
  heading: boolean,
  subtitle: string,
  selection?: { source: ShareImageSelectionSource; html: string; fallbackAuthor: string },
): React.ReactNode[] {
  const out: React.ReactNode[] = [];
  if (heading) {
    out.push(
      <div key="heading" data-export-block className="flex flex-col gap-1 border-b border-line pb-3">
        {chat.title && <span className="text-card-title font-semibold text-ink">{chat.title}</span>}
        <span className="text-label text-ink-3">{subtitle}</span>
      </div>,
    );
  }
  for (const m of messages) out.push(<ExportMessageView key={m.id} message={m} chat={chat} />);
  if (selection) {
    out.push(
      <ExportSelectionView
        key="selection"
        source={selection.source}
        html={selection.html}
        fallbackAuthor={selection.fallbackAuthor}
      />,
    );
  }
  return out;
}

function ExportSelectionView({
  source,
  html,
  fallbackAuthor,
}: {
  source: ShareImageSelectionSource;
  html: string;
  fallbackAuthor: string;
}) {
  if (source.role === "user") {
    return (
      <div data-export-block data-export-selection="user" className="ml-auto flex flex-col items-end gap-1.5" style={{ maxWidth: "82%" }}>
        <div
          className={cx("prose-j share-selection-body", USER_BUBBLE, "text-[length:var(--chat-body)]! leading-[1.6]!")}
          dangerouslySetInnerHTML={{ __html: html }}
        />
      </div>
    );
  }
  const chat = source.chat;
  const session = getSession(chat.mid, chat.sid) ?? chat.session;
  const author = source.speaker?.trim() || fallbackAuthor;
  return (
    <div data-export-block data-export-selection="assistant" className="flex flex-col gap-1">
      <span className="flex items-center gap-1.5 text-label font-semibold text-ink-3">
        {chat.assistant ? <PersonaAvatar size={16} /> : session ? <SessionMark s={session} size={16} /> : <Icon name="chat" size={14} />}
        {author}
      </span>
      <div className="[&_.prose-j]:text-[length:var(--chat-body)]! [&_.prose-j]:leading-[1.6]! [&_.prose-j_pre]:overflow-x-hidden! [&_.prose-j_pre]:whitespace-pre-wrap! [&_.prose-j_pre]:[overflow-wrap:anywhere]!">
        <div className="prose-j share-selection-body" dangerouslySetInnerHTML={{ __html: html }} />
      </div>
    </div>
  );
}

function ExportMessageView({ message: m, chat }: { message: ExportMessage; chat: ForwardChat }) {
  if (m.role === "user") {
    return (
      <div data-export-block className="ml-auto flex flex-col items-end gap-1.5" style={{ maxWidth: "82%" }}>
        {m.images.length > 0 && (
          <div className="flex flex-wrap justify-end gap-1">
            {m.images.map((im) => (
              <img key={im.id} src={imageURL(chat.mid, chat.sid, im.id)} alt="" className="size-24 rounded-control object-cover" />
            ))}
          </div>
        )}
        {m.text && <div className={cx(USER_BUBBLE, "text-[length:var(--chat-body)] leading-[1.6]")}>{m.text}</div>}
      </div>
    );
  }
  const session = getSession(chat.mid, chat.sid) ?? chat.session;
  return (
    <div data-export-block className="flex flex-col gap-1">
      <span className="flex items-center gap-1.5 text-label font-semibold text-ink-3">
        {m.role === "persona" ? <PersonaAvatar size={16} /> : m.role === "agent" && session ? <SessionMark s={session} size={16} /> : <Icon name="chat" size={14} />}
        {m.author}
      </span>
      <CardExportMode.Provider value>
        <CardConversation.Provider value={chat.sid}>
          <CardItem.Provider value={{ id: m.id, text: m.text }}>
            <ReplyPicturesExport.Provider value>
              <div className="[&_.prose-j]:text-[length:var(--chat-body)]! [&_.prose-j]:leading-[1.6]! [&_.prose-j_pre]:overflow-x-hidden! [&_.prose-j_pre]:whitespace-pre-wrap! [&_.prose-j_pre]:[overflow-wrap:anywhere]!">
                <Markdown text={m.text} mid={chat.mid} cwd={session?.cwd} lineBreaks />
              </div>
            </ReplyPicturesExport.Provider>
          </CardItem.Provider>
        </CardConversation.Provider>
      </CardExportMode.Provider>
    </div>
  );
}

/** Restrained brand footer: Persona app icon matching the export theme, Persona name, github.com/nwverse/persona,
 *  and lightweight page indicator (1/N) on multi-page exports. */
function ExportFoot({ name, dark, page }: { name: string; dark: boolean; page?: string }) {
  const iconSrc = `${BASE}/${dark ? "app-icon-dark-128" : "app-icon-128"}.png`;
  const trimmed = name.trim();
  const customName = trimmed && trimmed.toLowerCase() !== "persona" ? trimmed : "";
  return (
    <div className="flex items-center justify-between gap-3 border-t border-line pt-3 text-label text-ink-3" data-export-brand-footer>
      <span className="flex min-w-0 items-center gap-2">
        <img
          src={iconSrc}
          alt=""
          width={20}
          height={20}
          className="size-5 shrink-0 rounded-chip object-cover"
          data-export-brand-icon={dark ? "dark" : "light"}
        />
        <span className="truncate font-semibold text-ink-2">Persona</span>
        {customName && <span className="truncate text-ink-3">· {customName}</span>}
      </span>
      <span className="flex shrink-0 items-center gap-1.5 text-submeta text-ink-3">
        <span>{REPO_URL_TEXT}</span>
        {page && <span className="tabular-nums">· {page}</span>}
      </span>
    </div>
  );
}

export type { ForwardPick };
