// The cards of other Persona conversations that Main chat carries for the user (docs/assistant/unified-entry.md, "Needs
// you and In progress"): the hidden background supervisor's, and those a conversation or an Agent folded under it asked
// and its reviewer passed up with `ask_escalate`. A passed-up card keeps the session that asked it, so by that alone it
// would show only in that conversation, which the user may never open, while Main chat was told "The user is asked now".
// spec/fixtures/passed-up-cards pins the rule for the web and Android.
import { directUserInteraction, hasEscalationContext } from "./assistant-entries";
import { asBackgroundSupervisorCard, asOtherConversationCard, isBackgroundSupervisorInteraction } from "./background-supervisor";
import { requestHome } from "./child-sessions";
import { sameManager } from "./manager-choice";
import type { AssistantInfo, Interaction } from "./types";

type Conversations = (Pick<AssistantInfo, "main"> & Partial<Pick<AssistantInfo, "background_supervisor" | "leaders" | "conversations">>) | null | undefined;

/** Whether `ix` was explicitly passed up to the user from a Persona conversation other than Main chat. A card its
 *  reviewer still holds, one asked straight of the user there (no `delegate` context) and a display copy are not. */
export function isPassedUpCard(assistant: Conversations, ix: Interaction, manager?: string): boolean {
  if (!assistant?.main || ix.delegating || ix.mirror_of || !hasEscalationContext(ix)) return false;
  if (manager && !sameManager(ix.manager, manager)) return false;
  const id = requestHome(ix);
  if (!id || id === assistant.main) return false;
  return Boolean(assistant.leaders?.includes(id) || assistant.conversations?.some((c) => c.session_id === id));
}

/** The passed-up cards that wait on the user, which Main chat adds to its own and the background supervisor's. */
export function passedUpCards(assistant: Conversations, cards: readonly Interaction[], manager?: string): Interaction[] {
  return cards.filter((ix) => isPassedUpCard(assistant, ix, manager) && directUserInteraction(ix) &&
    !isBackgroundSupervisorInteraction(assistant, ix, manager));
}

/** `cards` as Main chat docks them: another conversation's under its name, and a passed-up approval that already has a
 *  display copy here (`approval_mirror_main`) once, as that copy. */
export function mainChatCards(assistant: Conversations, cards: readonly Interaction[], mainSid: string, mainMid?: string, manager?: string): Interaction[] {
  const copied = new Set(cards.flatMap((ix) => ix.mirror_of ?? []));
  return cards.flatMap((ix) => {
    if (isBackgroundSupervisorInteraction(assistant, ix, manager)) return asBackgroundSupervisorCard(ix, mainSid, mainMid);
    if (!isPassedUpCard(assistant, ix, manager)) return ix;
    if (copied.has(ix.id)) return [];
    const title = assistant?.conversations?.find((c) => c.session_id === ix.session_id)?.title?.trim();
    return asOtherConversationCard(ix, title || ix.session_title || "", mainSid, mainMid, { from_conversation: true });
  });
}
