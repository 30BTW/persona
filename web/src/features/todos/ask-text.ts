import { sessionCard } from "../../lib/folded-rows";
import { interactionAskLine } from "../../lib/inbox";
import { type SessionLookup, type TodoAgent } from "../../lib/todos";
import type { Interaction } from "../../lib/types";

/** What a waiting agent's card asks, as one line of plain text; empty for a plan (its kicker says it) or no card. */
export function askText(ix: Interaction | undefined): string {
  if (!ix || ix.kind === "plan") return "";
  return interactionAskLine(ix);
}

export function ownerCard(interactions: Interaction[], agent: TodoAgent, lookup: SessionLookup): Interaction | undefined {
  const { machine_id: mid, session_id: sid } = agent;
  const pending = lookup.pendingCards ? lookup.pendingCards(mid, sid) ?? [] : interactions;
  return sessionCard(pending.filter((ix) => !ix.delegating && !ix.mirror_of), mid, sid);
}
