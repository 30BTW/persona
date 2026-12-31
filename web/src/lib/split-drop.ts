// Only the drop targets need to decode DataTransfer. They load after the first paint or with Split Stage.
// Read it synchronously during the drop, even when the capture listener has already cleared the active drag.
import { getActiveSplitDrag, SPLIT_SESSION_DRAG_MIME, SPLIT_TEXT_DRAG_PREFIX, type SplitDragPayload } from "./split-drag";

export function hasSplitDragData(dt?: DataTransfer | null): boolean {
  if (getActiveSplitDrag() !== null) return true;
  if (!dt) return false;
  try {
    const types = Array.from(dt.types ?? []);
    return types.includes(SPLIT_SESSION_DRAG_MIME);
  } catch {
    return false;
  }
}

export function parseSplitDragPayload(raw: string | null | undefined): SplitDragPayload | null {
  if (!raw) return null;
  const trimmed = raw.startsWith(SPLIT_TEXT_DRAG_PREFIX) ? raw.slice(SPLIT_TEXT_DRAG_PREFIX.length) : raw;
  try {
    const parsed = JSON.parse(trimmed) as unknown;
    if (!parsed || typeof parsed !== "object") return null;
    const o = parsed as Record<string, unknown>;
    if (o.kind === "pane" && typeof o.paneId === "string" && o.paneId) {
      let target: { mid: string; sid: string } | null = null;
      if (o.target && typeof o.target === "object") {
        const t = o.target as Record<string, unknown>;
        if (typeof t.mid === "string" && t.mid && typeof t.sid === "string" && t.sid) {
          target = { mid: t.mid, sid: t.sid };
        }
      }
      return {
        kind: "pane",
        paneId: o.paneId,
        target,
        title: typeof o.title === "string" ? o.title : undefined,
      };
    }
    if (typeof o.mid === "string" && o.mid && typeof o.sid === "string" && o.sid) {
      return {
        kind: "session",
        mid: o.mid,
        sid: o.sid,
        ...(o.assistant === true ? { assistant: true as const } : {}),
        title: typeof o.title === "string" ? o.title : undefined,
      };
    }
  } catch {
    return null;
  }
  return null;
}

export function readSplitDragPayload(dt?: DataTransfer | null): SplitDragPayload | null {
  if (dt) {
    try {
      const fromMime = parseSplitDragPayload(dt.getData(SPLIT_SESSION_DRAG_MIME));
      if (fromMime) return fromMime;
      const plain = dt.getData("text/plain");
      if (plain.startsWith(SPLIT_TEXT_DRAG_PREFIX)) {
        const fromText = parseSplitDragPayload(plain);
        if (fromText) return fromText;
      }
    } catch {
      // Fall through to activeDrag.
    }
  }
  return getActiveSplitDrag();
}
