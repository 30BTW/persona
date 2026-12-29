// The shared visual grammar for the full-width strips between a conversation header and its messages: the automatic
// section notice, the way-back strip (Inbox or hand-off) and the pinned outline's slim bar. They sit on the header's
// horizontal grid (same inline padding), each is one compact hairline row on the page surface, and their text is the
// same 12px secondary size. Imported only by those lazy strips, so it adds nothing to the first-screen bundle.
export const SUBBAR_ROW = "flex min-h-8 shrink-0 items-center border-b border-line bg-page px-3 text-xs text-ink-2 sm:px-4";

/** A compact text or icon control inside a strip: the glyph starts on the row's padding edge, hover pads it inward. */
export const SUBBAR_LEAD = "touch-hit -ml-1.5 flex min-w-0 items-center gap-1.5 rounded-control px-1.5 py-1 text-left text-xs text-ink-2 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent";

/** The trailing icon button's edge alignment on the same grid as the header's trailing controls. */
export const SUBBAR_TRAIL = "-mr-1.5 shrink-0";
