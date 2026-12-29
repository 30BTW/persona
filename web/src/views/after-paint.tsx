// Parts drawn only in rare states. Each comes from a chunk of its own off the first screen, which app-after-render.ts
// asks for right after the first render (preloadAfterPaint), so the part draws at once when its moment comes. Not
// loaded at idle (lib/lazy-page.ts `idle`): such a chunk counts in neither FIRST_SCREEN_BUDGET nor IDLE_TIER_BUDGET.
// A chunk that cannot be had leaves the page as it was and is asked for again the next time its part is drawn.
import { lazyOverlay } from "./LazyOverlay";

/** Where a session dragged over a single chat can be dropped to split the view (App.tsx SingleChatSplitDropDock).
 *  Says nothing when its chunk cannot be had (`ownNotice`): a drag is no request to open something, and a notice at
 *  every drag would pile up. */
export const SplitDropZones = lazyOverlay(() => import("./SplitDropZones").then((m) => m.SplitDropZones), true);

/** Loads every part above now, once; a failed load is asked again when a part is drawn. */
export function preloadAfterPaint(): Promise<unknown> {
  return Promise.all([SplitDropZones.preload()]);
}
