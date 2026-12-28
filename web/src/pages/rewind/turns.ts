// The turns of a Persona conversation, for the rewind list.
import { api, sessionPath } from "../../lib/api";
import { injectedOf } from "../../lib/injected";
import { sourceOf } from "../../lib/message-source";
import type { RewindEditItemInput } from "../../lib/rewind-edit";
import { isUserInput, parseUserText } from "../../lib/turns";
import type { Item, ItemsPage } from "../../lib/types";

export type RewindTurnSource = "you" | "supervision" | "conversation" | "scheduled" | "background" | "other";

export interface RewindTurn {
  /** The first item of the turn: what the rewind names. */
  id: string;
  seq: number;
  ts?: string;
  source: RewindTurnSource;
  /** One line; "" for a picture or a file alone. */
  preview: string;
  /** The owner's words as the composer takes them; "" for a turn they did not start. */
  text: string;
  item: RewindEditItemInput;
  /** The last reply before the turn: where "Branch to new chat from here" branches. */
  replyBefore?: string;
}

const entryOf = (it: Item) => it.id.split("#")[0];
const oneLine = (s: string) => s.replace(/\s+/g, " ").trim();

const SOURCES: Record<string, RewindTurnSource> = {
  supervision: "supervision", conversation: "conversation", side_conversation: "conversation",
  patrol: "scheduled", followup: "scheduled", scheduled_task: "scheduled",
};

/** The turns of the loaded items, oldest first, whoever started them: a message or a picture that went in as input, or a
 *  background task's notice that woke Persona. A message taken in midway or taken back starts none. */
export function rewindTurns(items: readonly Item[]): RewindTurn[] {
  const at = new Map<string, RewindTurn>();
  let reply: string | undefined;
  for (const it of items) {
    if (it.role === "assistant" && it.kind === "text" && it.id.includes("#") && !it.id.startsWith("line")) reply = it.id;
    const input = isUserInput(it);
    if (!(input || it.wake) || it.queued || it.withdrawn) continue;
    const injected = injectedOf(it);
    const source = sourceOf(it, injected);
    const parsed = input && it.kind === "text" ? parseUserText(it.text ?? "") : undefined;
    const words = parsed?.text ?? "";
    const seen = at.get(entryOf(it));
    const kind: RewindTurnSource = it.wake ? "background" : it.from ? "conversation" : source ? SOURCES[source.kind] ?? "other" : injected ? "other" : "you";
    const preview = oneLine(kind === "you" || kind === "conversation" ? words : injected?.title || injected?.line || source?.title || words || it.text || "").slice(0, 200);
    if (seen) {
      // the blocks of one message: a picture before its words, a snapshot before the request
      if (!seen.preview && preview) Object.assign(seen, { preview, id: input && it.kind === "text" ? it.id : seen.id });
      const hasImages = Boolean(seen.item.has_images || it.kind === "image");
      const hasText = Boolean(it.kind === "text" && (words || it.text?.trim()));
      const imageOnly = Boolean(seen.item.image_only) && !hasText;
      const beforeCompact = Boolean(seen.item.before_compact || it.before_compact) || undefined;
      const retiredSegment = Boolean(seen.item.retired_segment || it.retired_segment) || undefined;
      if (seen.source === "you" && kind !== "you") {
        Object.assign(seen, {
          source: kind,
          text: "",
          item: {
            ...inputOf(it, Boolean(injected), source?.kind),
            id: seen.id,
            has_images: hasImages,
            image_only: imageOnly,
            before_compact: beforeCompact,
            retired_segment: retiredSegment,
          },
        });
      } else if (seen.source === "you" && words) {
        const nextText = seen.text ? `${seen.text}\n${words}` : words;
        Object.assign(seen, {
          text: nextText,
          item: {
            ...seen.item,
            id: seen.id,
            kind: "text",
            text: nextText,
            has_images: hasImages,
            image_only: false,
            before_compact: beforeCompact,
            retired_segment: retiredSegment,
          },
        });
      } else {
        Object.assign(seen, {
          item: {
            ...seen.item,
            id: seen.id,
            has_images: hasImages,
            image_only: imageOnly,
            before_compact: beforeCompact,
            retired_segment: retiredSegment,
          },
        });
      }
      continue;
    }
    const turn: RewindTurn = {
      id: it.id, seq: it.seq, ts: it.ts, source: kind, preview, text: kind === "you" ? words : "",
      item: inputOf(it, Boolean(injected), source?.kind), replyBefore: reply,
    };
    at.set(entryOf(it), turn);
  }
  return [...at.values()];
}

function inputOf(it: Item, injected: boolean, sourceKind?: string): RewindEditItemInput {
  return {
    id: it.id, role: it.role, kind: it.kind, text: it.text, has_images: it.kind === "image", image_only: it.kind === "image", wake: it.wake, from: it.from, injected,
    source_kind: sourceKind, before_compact: it.before_compact, retired_segment: it.retired_segment,
  };
}

const PAGE = "turns=20&fold_work=1&lazy_images=1";

/** One page of the conversation, newest first when `before` is not given. No background folding: the turns it folds are listed. */
export function readRewindTurns(mid: string, sid: string, before: number | undefined, signal: AbortSignal): Promise<ItemsPage> {
  return api<ItemsPage>(`${sessionPath(mid, sid)}/items?${PAGE}${before === undefined ? "" : `&before_seq=${before}`}`, { signal });
}
