// The conversation the page shows, for a side panel opened from it (docs/web/web.md "Side panels"). The conversation's
// own header tells it. A page without a conversation leaves the last one, so a panel beside it keeps what it shows.
import { useSyncExternalStore } from "react";
import type { UIConversationKind } from "./extension-wire";

/** `mid`: an Agent session's computer. `owner`: whose conversation it is ("" or none: the default manager's). */
type Shown = { kind: UIConversationKind; sid: string; mid?: string; owner?: string };
let shown: Shown | null = null;
const listeners = new Set<() => void>();

/** `null`: the conversation shown is not one an extension is told about. */
export function setShownConversation(next: Shown | null) {
  shown = next;
  for (const listener of listeners) listener();
}

const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
};
const read = () => shown;

/** Whoever tells an extension of it checks `owner` first: another manager's conversation is not its to know. */
export const useShownConversation = () => useSyncExternalStore(subscribe, read, read);
