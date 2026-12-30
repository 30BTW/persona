// Parts drawn only in rare states. Each comes from a chunk of its own off the first screen, which app-after-render.ts
// asks for right after the first render (preloadAfterPaint), so the part draws at once when its moment comes. Not
// loaded at idle (lib/lazy-page.ts `idle`): such a chunk counts in neither FIRST_SCREEN_BUDGET nor IDLE_TIER_BUDGET.
// Where a service worker runs, it keeps these chunks with the shell it keeps (vite.config.ts names them in the page,
// lib/sw-routes.ts afterPaintIn), so a page it opens offline has them too.
import { Component, Suspense, type ComponentProps, type ErrorInfo, type ReactNode } from "react";
import { reloadForStaleChunk, staleBuild } from "../lib/chunk-recovery";
import { reportBoundary } from "../lib/error-hook";
import { lazyPage } from "../lib/lazy-page";
import { lazyOverlay } from "./LazyOverlay";
import { isChunkError } from "./PageBoundary";
import type * as Notice from "./chat/ItemsLoadErrorNotice";
import type * as NavHistory from "./NavHistoryMenu";

/** Where a session dragged over a single chat can be dropped to split the view (App.tsx SingleChatSplitDropDock).
 *  Says nothing when its chunk cannot be had (`ownNotice`): a drag is no request to open something, and a notice at
 *  every drag would pile up. A chunk that cannot be had leaves the page as it was; the next drag asks again. */
export const SplitDropZones = lazyOverlay(() => import("./SplitDropZones").then((m) => m.SplitDropZones), true);

// The items-load error notice and its hint say the newest messages could not be read, which is when the network or the
// Persona server is likely gone. If their chunk could not be had either (a connection already bad at start), each draws
// nothing in its place rather than take the shell down to PageBoundary, and asks again once the browser is back online
// or RETRY_MS later. When that try fails too, it asks the server whether the file is still there (lib/chunk-recovery.ts
// staleBuild): only a 404 or 410, the page's build gone after a redeploy, reloads the page once for the new one
// (reloadForStaleChunk); a server out of reach leaves it waiting as before. Any other error goes on to PageBoundary.
export const RETRY_MS = 15_000;
// One report a page: a long spell offline fails every part, and every retry, in the same way.
let reported = false;

class AfterPaintBoundary extends Component<{ children: ReactNode }, { error: unknown }> {
  state: { error: unknown } = { error: null };
  private stop: (() => void) | null = null;
  private failures = 0;
  private gone = false;

  static getDerivedStateFromError(error: unknown) {
    return { error };
  }

  componentDidCatch(error: unknown, info: ErrorInfo) {
    if (!isChunkError(error)) return;
    if (!reported) reportBoundary(error, "after_paint_boundary", true, info.componentStack);
    reported = true;
    // the try after the wait failed as well: a build that is gone will not come back, so ask the server once
    if (++this.failures === 2) {
      void staleBuild(error).then((stale) => {
        if (stale && !this.gone) reloadForStaleChunk(error);
      });
    }
    const retry = () => {
      this.stop?.();
      this.setState({ error: null });
    };
    const timer = setTimeout(retry, RETRY_MS);
    window.addEventListener("online", retry);
    this.stop = () => {
      clearTimeout(timer);
      window.removeEventListener("online", retry);
      this.stop = null;
    };
  }

  componentWillUnmount() {
    this.gone = true;
    this.stop?.();
  }

  render() {
    const { error } = this.state;
    if (error === null) return <Suspense fallback={null}>{this.props.children}</Suspense>;
    if (isChunkError(error)) return null;
    throw error;
  }
}

type NoticeProps = ComponentProps<typeof Notice.ItemsLoadErrorNotice>;
type HintProps = ComponentProps<typeof Notice.ItemsLoadErrorHint>;
const loadNotice = () => import("./chat/ItemsLoadErrorNotice");
const LazyNotice = lazyPage<NoticeProps>(() => loadNotice().then((m) => m.ItemsLoadErrorNotice));
const LazyHint = lazyPage<HintProps>(() => loadNotice().then((m) => m.ItemsLoadErrorHint));
const loadNavHistory = () => import("./NavHistoryMenu");
export const NavHistoryMenu = lazyOverlay<NavHistory.NavHistoryMenuProps>(() => loadNavHistory().then((m) => m.NavHistoryPopover));
const LazyNavHistoryTooltip = lazyPage<NavHistory.NavHistoryTooltipProps>(() => loadNavHistory().then((m) => m.NavHistoryTooltip));

/** Hover/focus destination tooltip for NavHistoryArrows, from the same after-paint chunk as its menu. */
export function NavHistoryTooltip(props: NavHistory.NavHistoryTooltipProps) {
  return (
    <AfterPaintBoundary>
      <LazyNavHistoryTooltip {...props} />
    </AfterPaintBoundary>
  );
}

/** Preloads both the history dropdown menu and destination tooltip chunk. */
export const preloadNavHistoryOverlays = () => Promise.all([NavHistoryMenu.preload(), LazyNavHistoryTooltip.preload()]);

/** Pinned above the chat scroller when the newest page of messages fails or is slow (chat/ItemsLoadErrorNotice.tsx). */
export function ItemsLoadErrorNotice(props: NoticeProps) {
  // drawn in its place, as the notice itself does (#35788): ChatView's own lazy part, outside this chunk and its boundary
  if (props.updating) return props.updating;
  return (
    <AfterPaintBoundary>
      <LazyNotice {...props} />
    </AfterPaintBoundary>
  );
}

/** The middle of a chat whose first page failed (chat/ItemsLoadErrorNotice.tsx). */
export function ItemsLoadErrorHint(props: HintProps) {
  if (props.updating) return props.updating;
  return (
    <AfterPaintBoundary>
      <LazyHint {...props} />
    </AfterPaintBoundary>
  );
}

/** Whether the notice and its hint are in, so that drawing one needs no fetch. */
export const loadErrorReady = () => LazyNotice.ready() && LazyHint.ready();

/** Loads every part above now, once; a failed load is asked again once the browser is back online, or when a part is
 *  drawn. `only: "notice"`: just the load-error notice, its hint and the dropped-socket pill, which app-after-render.ts
 *  asks for with Data Saver on too: they are drawn when the network or the server is failing, when their own fetch
 *  would likely fail as well. */
export function preloadAfterPaint(only?: "notice"): Promise<unknown> {
  const parts = only === "notice" ? [LazyNotice, LazyHint] : [SplitDropZones, LazyNotice, LazyHint, NavHistoryMenu, LazyNavHistoryTooltip];
  const all = Promise.all(parts.map((part) => part.preload()));
  all.catch(() => window.addEventListener("online", () => void preloadAfterPaint(only).catch(() => {}), { once: true }));
  return all;
}
