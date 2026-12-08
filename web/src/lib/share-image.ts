// Unified lazy entry for local share-image export (#26108): multi-select PickBar, single-message menus, and
// partial-selection toolbars (transcript & side reading panel) all converge here. Keeping only type imports at top
// level ensures zero first-screen bundle impact (FIRST_SCREEN_BUDGET); the dialog and html-to-image load on demand.
import type { ForwardChat, ForwardPick } from "./forward";
import type { SelectionSnapshot } from "./selection-snapshot";

/** Messages-based share source: single-message quick share or multi-select Picking. */
export interface ShareImageMessagesSource {
  kind: "messages";
  chat: ForwardChat;
  without: ForwardPick[];
  with: ForwardPick[];
  /** Initial state for "Include questions" (defaults to true when omitted). */
  initialInclude?: boolean;
  /** Optional sync hook (used by Picking to mirror toggle changes back to MessagePick). Return false to cancel. */
  onIncludeChange?: (on: boolean) => boolean | void;
}

/** Selection-based share source: normalized rich-DOM excerpt from a chat message or side reading panel. */
export interface ShareImageSelectionSource {
  kind: "selection";
  chat: ForwardChat;
  role: "user" | "assistant";
  speaker?: string;
  /** Message timestamp (ISO string or epoch ms) shown in the optional heading. */
  ts?: string | number;
  snapshot: SelectionSnapshot;
  /** Optional preceding user question for assistant selections (enables "Include questions"). */
  question?: ForwardPick;
  /** Initial state for "Include questions" (defaults to false for partial excerpts). */
  initialInclude?: boolean;
}

/** Discriminated union for all local share-image sources. */
export type ShareImageSource = ShareImageMessagesSource | ShareImageSelectionSource;

export interface ShareSelectionInput {
  role: "user" | "assistant";
  itemId?: string;
  speaker?: string;
  ts?: string | number;
  snapshot: SelectionSnapshot;
  question?: ForwardPick;
  initialInclude?: boolean;
}

/** Lazily loads `ExportImage` and opens the singleton share-image preview dialog. */
export async function openShareImage(source: ShareImageSource): Promise<void> {
  const { mountShareImage } = await import("../views/chat/ExportImage");
  mountShareImage(source);
}

/** Computes a single message's `without` / `with` picks via `pickQuestions` and opens the share-image dialog. */
export async function openShareMessage(chat: ForwardChat, pick: ForwardPick): Promise<void> {
  const { singleMessagePicks } = await import("./pick-export");
  const { without, with: withQuestions } = singleMessagePicks(chat, pick);
  await openShareImage({ kind: "messages", chat, without, with: withQuestions });
}

/** Resolves optional message metadata (timestamp and preceding user question) and opens the selection share dialog. */
export async function openShareSelection(chat: ForwardChat, input: ShareSelectionInput): Promise<void> {
  let question = input.question;
  let ts = input.ts;
  if (input.itemId && chat.items.length > 0) {
    if (ts === undefined) {
      ts = chat.items.find((it) => it.id === input.itemId)?.ts;
    }
    if (input.role === "assistant" && !question) {
      const { pickQuestions } = await import("./pick-export");
      question = pickQuestions([...chat.items]).get(input.itemId)?.at(-1);
    }
  }
  await openShareImage({
    kind: "selection",
    chat,
    role: input.role,
    speaker: input.speaker,
    ts,
    snapshot: input.snapshot,
    question,
    initialInclude: input.initialInclude,
  });
}
