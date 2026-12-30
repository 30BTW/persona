import type { TimelineEntryClass, TimelineEntryMeta } from "./assistant-timeline-wire";
import type { AssistantInfo, Item, Session } from "./types";

/**
 * Whether a chat folds its background rounds (#4314, #6595, #36137): the main conversation and the leader
 * conversations (`AssistantInfo.leaders`, docs/assistant/unified-entry.md "Leader conversations") while folding is on.
 * When `placementFolded` is supplied from `core/message.background-activity`, it wins; when absent (older Hub),
 * `main_background_folded` is used (omitted means on). Other side conversations keep showing every round.
 */
export function foldsBackgroundRounds(
  sessionId: string,
  assistant: Pick<AssistantInfo, "main" | "leaders" | "main_background_folded"> | null | undefined,
  placementFolded?: boolean,
): boolean {
  if (!assistant) return false;
  const folded = placementFolded ?? (assistant.main_background_folded !== false);
  if (!folded) return false;
  if (assistant.main && sessionId === assistant.main) return true;
  return assistant.leaders?.includes(sessionId) ?? false;
}

/** The rounds the hub keeps out of every background group: each round's first seq, with the last seq it was judged on. */
export type RoundLocks = ReadonlyMap<number, number>;

const ROUND_ENTRY = "transcript:round:";

/** `have` with a page's own verdicts over it. A `pending` lock is left to the chat's live cards and running state: it
 *  ends without a new item. `have` itself comes back when nothing changed. */
export function mergeRoundLocks(have: RoundLocks, entries: readonly TimelineEntryMeta[] | undefined): RoundLocks {
  let next: Map<number, number> | undefined;
  for (const { id, eligibility, lock_reason, anchor } of entries ?? []) {
    if (!id.startsWith(ROUND_ENTRY) || anchor.seq === undefined) continue;
    const through = eligibility === "locked_outside" && lock_reason !== "pending" ? anchor.through_seq : undefined;
    if (have.get(anchor.seq) === through) continue;
    next ??= new Map(have);
    if (through === undefined) next.delete(anchor.seq);
    else next.set(anchor.seq, through);
  }
  return next ?? have;
}

/** Whether the hub locked this round as it is now; a round that went on past the verdict needs a new one. */
export function roundLocked(round: readonly Item[], locks: RoundLocks | undefined): boolean {
  const through = round.length ? locks?.get(round[0].seq) : undefined;
  return through !== undefined && round[round.length - 1].seq <= through;
}

/** The hub's authoritative movable timeline class for a round: first seq -> { throughSeq, classId }. */
export interface RoundClassVerdict {
  throughSeq: number;
  classId: TimelineEntryClass;
}
export type RoundClasses = ReadonlyMap<number, RoundClassVerdict>;

/** Merges authoritative movable round classes from `timeline_entries`. Keeps identity when unchanged; unknown or
 *  locked entries clear any prior movable verdict for that round. */
export function mergeRoundClasses(have: RoundClasses, entries: readonly TimelineEntryMeta[] | undefined): RoundClasses {
  let next: Map<number, RoundClassVerdict> | undefined;
  for (const { id, class_id, eligibility, anchor } of entries ?? []) {
    if (!id.startsWith(ROUND_ENTRY) || anchor.seq === undefined) continue;
    const throughSeq = anchor.through_seq;
    const verdict: RoundClassVerdict | undefined =
      eligibility === "movable" && throughSeq !== undefined && typeof class_id === "string" &&
      Boolean(class_id) && class_id !== "protected" && class_id !== "unknown"
        ? { throughSeq, classId: class_id }
        : undefined;
    const prev = have.get(anchor.seq);
    if (prev?.throughSeq === verdict?.throughSeq && prev?.classId === verdict?.classId) continue;
    next ??= new Map(have);
    if (verdict === undefined) next.delete(anchor.seq);
    else next.set(anchor.seq, verdict);
  }
  return next ?? have;
}

/** Authoritative hub timeline class for this round when the verdict still covers its latest seq. */
export function roundClass(round: readonly Item[], classes: RoundClasses | undefined): TimelineEntryClass | undefined {
  if (!round.length || !classes?.size) return undefined;
  const verdict = classes.get(round[0].seq);
  return verdict && round[round.length - 1].seq <= verdict.throughSeq ? verdict.classId : undefined;
}

/** A user question, failed turn, or blocked session still needs a visible final reply when routine relays are quiet. */
export function relayNeedsAttention(session?: Session): boolean {
  return !!session && Boolean(session.awaits_reply || session.turn_error_kind || session.status === "blocked" ||
    session.status === "interrupted" || session.work?.phase === "blocked");
}
