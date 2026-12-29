// Segment height estimates shared by the chat's virtualizer (off-screen rows before they are measured) and
// SegmentView's first-draw --seg-est (used while the exchange is still outside the measured height cache).
import type { UserMessage } from "../../../lib/turns";
import type { WorkNode } from "../../../lib/work-groups";

/** A message longer than this many lines folds to ten of them (FOLDED), with "Expand" under it (the reference client's UserMessage). */
export const BUBBLE_MAX_LINES = 14;
/** Before it is measured: about this many characters to a line of the 488 px bubble. */
const CHARS_PER_LINE = 30;
/** Characters to a line of a bubble narrower than any drawn (a phone's holds about 17 wide ones): a message within
 *  BUBBLE_MAX_LINES even there is short in any bubble, and is not measured. */
export const NARROWEST_CHARS = 10;

/** How many lines a message takes in its bubble, by its text (the bubble measures itself once drawn). */
export function bubbleLines(text: string, perLine = CHARS_PER_LINE): number {
  return text.split("\n").reduce((n, l) => n + Math.max(1, Math.ceil([...l].length / perLine)), 0);
}

/** ModelChangeDivider's height as drawn (Chrome, 2026-11-12): its 8 px above and below, the chip's 4 px padding, 1 px
 *  border and 16.5 px line (11 px text, the inherited 1.5). The exchange's 14 px gap comes on top. */
export const MODEL_DIVIDER_HEIGHT = 42.5;
/** EngineSwitchDivider's height folded: the model change divider's row (the same 8 px above and below, and a chip of the
 *  same padding, border and 16.5 px line; its 12 px icons are shorter than the line). The handoff opened adds its own
 *  once drawn. */
export const ENGINE_DIVIDER_HEIGHT = MODEL_DIVIDER_HEIGHT;
/** Compact tool view card height estimate before a deferred turn mounts. */
export const TOOL_VIEW_HEIGHT = 244;
/** A promoted source's collapsed row before it mounts: card padding and the inline disclosure. */
export const PROMOTED_RELAY_SOURCE_HEIGHT = 40;
/** A supervision role-activity card folded to its header (`ROLE_ACTIVITY_ROW`: two text lines and 8 px row
 *  padding). Measured in Chrome at 800 px, 2026-12-29; the chip/meta line is always present. */
export const ROLE_ACTIVITY_SOURCE_HEIGHT = 54;
/** A compact notify_user card: 10 px vertical padding, a title line and (for the common one-line body) a 13 px
 *  compact line. Measured in Chrome at 800 px, 2026-12-29: title only 41 px, title + one body line 65 px. */
export const NOTIFY_USER_CARD_HEIGHT = 66;
/** A non-promoted automated source card's collapsed shape: p-3 card, a header, at most three clamped body lines
 *  (14 px * 1.6) and the "Show full text" row. Chrome measured 152 px for a long supervision prompt. */
const SOURCE_CARD_PADDING = 24; // p-3
const SOURCE_HEADER_HEIGHT = 21; // 14 px secondary label on the inherited line-height
const SOURCE_BODY_LINE = 22.4; // var(--chat-secondary) 14 px * 1.6
const SOURCE_TOGGLE_HEIGHT = 28; // Button size sm: min-h-7
const SOURCE_ROW_GAP = 6; // gap-1.5
const SOURCE_MAX_LINES = 3;

/** The folded height of an automated source that is not promoted into a one-line strip (supervision, patrol,
 *  follow-up): its body is clamped to three lines with a disclosure under it. */
function automatedSourceHeight(user: UserMessage): number {
  const text = user.text ?? "";
  const lines = bubbleLines(text);
  const long = text.length > 180 || text.split("\n").length > 3 || lines > SOURCE_MAX_LINES;
  const bodyLines = Math.min(SOURCE_MAX_LINES, Math.max(1, lines));
  let h = SOURCE_CARD_PADDING + SOURCE_HEADER_HEIGHT + bodyLines * SOURCE_BODY_LINE;
  h += SOURCE_ROW_GAP * (long ? 2 : 1); // header/body and, when long, the disclosure
  if (long) h += SOURCE_TOGGLE_HEIGHT;
  return Math.round(h);
}

/** The user block's folded height. Supervision in a collaboration-role chat draws the role-activity card, while
 *  promoted relays and compact automated strips draw one inline row; other automated sources clamp their text. */
function userSourceHeight(user: UserMessage, collaborationRoles: boolean): number {
  if (user.promotedRelay) return PROMOTED_RELAY_SOURCE_HEIGHT;
  const kind = user.source?.kind;
  if (kind === "supervision" && collaborationRoles && !user.compactAutomated) {
    return ROLE_ACTIVITY_SOURCE_HEIGHT;
  }
  if (kind === "supervision" || kind === "patrol" || kind === "followup") {
    return automatedSourceHeight(user);
  }
  const lines = bubbleLines(user.text);
  return (lines > BUBBLE_MAX_LINES ? 10 : lines) * 24 + 20 + (user.images.length ? 102 : 0);
}

export interface SegmentHeightOptions {
  /** Compact notify_user cards (NotificationCards), counted separately from declarative tool views. */
  notifyViews?: number;
  /** Collaboration-role session: supervision inputs draw the role-activity card rather than a text bubble. */
  collaborationRoles?: boolean;
}

/** A finished exchange's height in px before it is first drawn, by its text the way bubbleLines counts it: its bubble
 *  (folded past BUBBLE_MAX_LINES), its words at 2.5 times the bubble's characters to a line (the column is wider, and
 *  Markdown's short and blank lines take less than a line), a row for each other block, and the model change divider
 *  when it has one (`modelChange`), the engine switch divider folded likewise (`engineSwitch`). Once drawn it keeps
 *  its own measured height in the virtualizer's height cache. */
export function segmentHeight(
  user: UserMessage | undefined,
  nodes: WorkNode[],
  modelChange = false,
  engineSwitch = false,
  toolViews = 0,
  options: SegmentHeightOptions = {},
): number {
  const notifyViews = options.notifyViews ?? 0;
  const collaborationRoles = options.collaborationRoles ?? false;
  // gap: the exchange's blocks stand 14 px apart (`gap-3.5`, cindy's msg-stream-items)
  const line = 24, gap = 14, row = 28;
  let h = user ? userSourceHeight(user, collaborationRoles) : 0;
  for (const n of nodes) h += n.kind === "step" && n.step.kind === "text" ? bubbleLines(n.step.item.text ?? "", CHARS_PER_LINE * 2.5) * line : row;
  if (modelChange) h += MODEL_DIVIDER_HEIGHT;
  if (engineSwitch) h += ENGINE_DIVIDER_HEIGHT;
  if (toolViews > 0) h += toolViews * TOOL_VIEW_HEIGHT + Math.max(0, toolViews - 1) * 8;
  if (notifyViews > 0) h += notifyViews * NOTIFY_USER_CARD_HEIGHT + Math.max(0, notifyViews - 1) * 8;
  const blocks =
    nodes.length +
    (user ? 1 : 0) +
    (modelChange ? 1 : 0) +
    (engineSwitch ? 1 : 0) +
    (toolViews > 0 ? 1 : 0) +
    (notifyViews > 0 ? 1 : 0);
  return Math.round(h + gap * Math.max(0, blocks - 1));
}
