// What the chat's message parts need from the chat around them: where quotes, edits and edited images go (the
// composer's draft key), whether it takes them now, and the conversation's images for the viewer to page through.
import { createContext, useContext, type ReactNode } from "react";
import type { ForwardPick } from "../../lib/forward";
import type { ShareSelectionInput } from "../../lib/share-image";
import type { MessagePick } from "../../lib/message-pick";
import type { RewindRestore } from "../../lib/rewind";
import type { UserMessage } from "../../lib/turns";
import type { Item } from "../../lib/types";
import type { DraftQuote } from "../../lib/drafts";

export interface ChatActions {
  draftKey: string;
  /** The conversation title for message context cards, separate from the reply's speaker. */
  title: string;
  /** Source owner of the current transcript, included in a starred message deep link. */
  sourceManager?: string;
  /** The composer can send here: "Quote" / "Use as context" / "Edit" / "Edit image" are offered only then. */
  canCompose: boolean;
  source?: { mid: string; sid: string };
  sideQuestion?: (quote: DraftQuote) => void;
  promoteSideQuestion?: () => void;
  /** Who the replies are from, for "Quote"'s "Quote Persona · 16:45" (the assistant's name, or the agent). */
  speaker: string;
  /** Every image of the loaded conversation, oldest first. A function: read when the viewer opens, not on every push. */
  images: () => Item[];
  /** "Forward" (#3899): opens Forward to for a message of this chat, including when this chat is read-only. */
  forward?: (pick: ForwardPick, now?: boolean) => void;
  /** "Share as image" (#26108): opens the unified share-image dialog for a single message (including read-only chats). */
  shareImage?: (pick: ForwardPick) => void;
  /** "Share selection as image" (#26108): opens the unified share-image dialog for a normalized DOM selection snapshot. */
  shareSelection?: (input: ShareSelectionInput) => void;
  /** Picking messages to forward at once (#3838), set with `forward`: while it is on, each message with a Forward is a
   *  checkbox instead of its actions. */
  pick?: MessagePick;
  /** "Start a new session" from a reply (its item id): set only when the session can be forked. */
  fork?: (itemId: string) => void;
  /** A Persona conversation, for everyday words (docs/protocol/i18n.md "Glossary"): "Start a new chat", not "session". */
  assistant?: boolean;
  /** "Rewind to here" (#2436, #18238) on a message of yours: set for any rewind-capable Agent or Assistant chat.
   *  `block` holds a block reason code (or localized string) and is read only while a menu opens or on click, so state
   *  changes never re-render every message's actions. */
  rewind?: { block: LiveValue<string>; code?: boolean; editInPlace?: boolean; assistant?: boolean; run: RewindRun };
  /** In-place bubble editor controller (#18238): set on rewind-capable chats on the active branch. */
  inPlaceEdit?: {
    targetId?: string;
    node?: ReactNode;
    start: (msg: UserMessage, editText?: string) => void;
  };
  /** Viewing a read-only archived branch version: hides Edit and Rewind while keeping Copy / Quote / Context. */
  viewingHistory?: boolean;
  /** Rendered branch switcher pills keyed by user message item id (#18238). */
  branchSwitchers?: Readonly<Record<string, ReactNode>>;
  /** Lazy localized "Retry send" label for failed post-rewind outbox bubbles (#18238). */
  retrySendLabel?: string;
  /** A Persona conversation's side chat (lib/side-chat.ts isAside): the conversation it was asked from, whose composer
   *  "Send to main chat" puts a reply in as context. `main`: that conversation is the main chat; `title` its title. */
  parent?: { draftKey: string; main: boolean; title: string };
  /** Opens the external static snapshot review publisher for a Markdown reply. */
  publishReview?: (opts: { markdown: string; itemId?: string }) => void;
}

export type RewindRun = (messageId: string, text: string, restore: RewindRestore) => Promise<void>;

/** A value that changes while the rest of the chat's actions stay the same: read where it shows (useSyncExternalStore). */
export interface LiveValue<T> {
  get: () => T;
  subscribe: (listener: () => void) => () => void;
}

export function liveValue<T>(value: T): LiveValue<T> & { set: (next: T) => void } {
  const listeners = new Set<() => void>();
  return {
    get: () => value,
    subscribe: (l) => {
      listeners.add(l);
      return () => void listeners.delete(l);
    },
    set: (next) => {
      if (Object.is(next, value)) return;
      value = next;
      listeners.forEach((l) => l());
    },
  };
}

export const ChatActionsContext = createContext<ChatActions | null>(null);

export function useChatActions(): ChatActions | null {
  return useContext(ChatActionsContext);
}
