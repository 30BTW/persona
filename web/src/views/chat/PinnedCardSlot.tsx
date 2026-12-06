// First-screen slot for a live card pinned to the top of its conversation (#23000, AssistantView.pin "top"): it reads
// the card store and loads the card (PinnedCard.tsx) only when the conversation has a pinned card. The progress
// summary ("While you were away", docs/assistant/owner-utterances.md "Progress") is the one the hub pins today. Where no
// pinned card is drawn (an embedded chat, an app without it) the card stays in the transcript, where it was shown.
import { lazy, memo, Suspense, useEffect, useSyncExternalStore } from "react";
import { conversationCards, useCards } from "../../lib/assistant-views";
import type { AssistantView } from "../../lib/extension-wire";

const PinnedCard = lazy(() => import("./PinnedCard"));

/** The conversation's pinned card: the newest card the hub marks pinned to the top (it keeps at most one). */
export function pinnedCard(views: Record<string, AssistantView>): AssistantView | undefined {
  let out: AssistantView | undefined;
  for (const v of Object.values(views)) {
    if (v.pin !== "top") continue;
    if (!out || v.created_at > out.created_at || (v.created_at === out.created_at && v.id > out.id)) out = v;
  }
  return out;
}

// The conversations whose pinned card is drawn at the top: the transcript leaves that card out there.
const drawn = new Map<string, number>();
const listeners = new Set<() => void>();
function setDrawn(conversation: string, by: number) {
  drawn.set(conversation, (drawn.get(conversation) ?? 0) + by);
  if (!drawn.get(conversation)) drawn.delete(conversation);
  listeners.forEach((l) => l());
}

/** Whether conversation's pinned card is drawn at its top, so the transcript leaves it out. */
export function usePinnedCardShown(conversation: string): boolean {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => drawn.has(conversation),
    () => false,
  );
}

/** Conversation's pinned card, folded at first; nothing while it has none. A newer card (another id) starts folded. */
export const PinnedCardSlot = memo(function PinnedCardSlot({ conversation }: { conversation: string }) {
  const card = useCards((s) => pinnedCard(conversationCards(conversation, s).views));
  useEffect(() => {
    if (!card) return;
    setDrawn(conversation, 1);
    return () => setDrawn(conversation, -1);
  }, [conversation, card]);
  return card ? (
    <Suspense fallback={null}>
      <PinnedCard key={card.id} conversation={conversation} card={card} />
    </Suspense>
  ) : null;
});
