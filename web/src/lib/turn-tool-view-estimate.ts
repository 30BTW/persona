// Height estimate for a turn's out-of-band cards before the lazy ToolViews chunk mounts. It must stay in the
// first-screen graph, so it validates raw tool_views with a cheap structural gate instead of extension-ui's readView.
// The lazy renderer remains authoritative for field-level validation and dedup; every card the renderer draws passes
// this gate, so the estimate can only be high for semantically invalid payloads (e.g. a map missing geometry), never low.
import { KNOWN_ITEMS } from "./extension-ui-known-items";
import { isObject } from "./is-object";
import { notifyUserCards } from "./notify-user";
import {
  hasAcceptedToolViewKey,
  MAX_TURN_TOOL_VIEWS,
  rememberToolViewKeys,
  toolViewCandidates,
} from "./tool-view-candidates";
import type { Step } from "./turns";

export { MAX_TURN_TOOL_VIEWS };

/** Whether a raw view would survive extension-ui's section/items filter and have drawable content after readView:
 *  an object with a sections array holding at least one section with a known item, a non-empty footer or a valid
 *  `more.action`. Mirrors the shape of `hasDrawableContent` in turn-tool-views.ts without loading the renderer. */
export function hasEstimableToolView(raw: unknown): boolean {
  if (!isObject(raw) || !Array.isArray(raw.sections)) return false;
  return raw.sections.some((section) => {
    if (!isObject(section)) return false;
    const items = Array.isArray(section.items) ? section.items : [];
    if (items.some((item) => isObject(item) && typeof item.type === "string" && KNOWN_ITEMS.includes(item.type))) {
      return true;
    }
    // readView keeps a non-empty footer string; empty strings are dropped before hasDrawableContent.
    if (typeof section.footer === "string" && section.footer.length > 0) return true;
    // readAction requires an object action with a non-empty id; the other action fields are optional here.
    const more = section.more;
    return isObject(more) && isObject(more.action) && typeof more.action.id === "string" && more.action.id.length > 0;
  });
}

export interface TurnToolViewEstimate {
  /** Declarative extension-ui cards that pass the structural gate after dedup and the per-turn cap. */
  views: number;
  /** Compact notify_user cards that carry a title or body (the renderer's notifyUserCards output). */
  notifications: number;
}

/** Counts what the lazy card region will draw, in the same order and with the same identity dedup as turnToolViews. */
export function estimateTurnToolViews(steps: readonly Step[]): TurnToolViewEstimate {
  const seen = new Set<string>();
  let views = 0;
  for (const candidate of toolViewCandidates(steps)) {
    if (views >= MAX_TURN_TOOL_VIEWS) break;
    if (hasAcceptedToolViewKey(candidate.keys, seen)) continue;
    if (!hasEstimableToolView(candidate.raw)) continue;
    rememberToolViewKeys(candidate.keys, seen);
    views += 1;
  }
  return { views, notifications: notifyUserCards(steps).length };
}
