// Unified lazy entry for local share-image export (#26108): multi-select PickBar, single-message menus, and
// (in PR 2) partial-selection toolbars all converge here. Keeping only type imports at top level ensures zero
// first-screen bundle impact (FIRST_SCREEN_BUDGET); the dialog and html-to-image load on first user intent.
import type { ForwardChat, ForwardPick } from "./forward";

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

/** Discriminated union for local share-image sources; PR 2 extends this with `kind: "selection"`. */
export type ShareImageSource = ShareImageMessagesSource;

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
