import type { AnchorPoint, TimelineCard } from './TimelineCoordinates';

export interface TimelineRewrite {
  readonly toTurn: number;
  readonly removedItemIds: readonly string[];
  readonly removedTurnIds: readonly string[];
  readonly replacementCardIds?: readonly string[];
  readonly epoch?: number;
  readonly truncated?: boolean;
}

type Verdict = 'retire' | 'defer' | 'keep';

function sameIDs(a: Set<string>, b: Set<string>): boolean {
  if (a.size !== b.size) return false;
  for (const id of a) if (!b.has(id)) return false;
  return true;
}

function capped(ids: Set<string>, limit: number): Set<string> {
  return ids.size <= limit ? ids : new Set(Array.from(ids).sort().slice(-limit));
}

/**
 * Per-conversation branch evidence. Never infer retraction from an independent Hub feed sequence.
 * Classify the whole rewrite before evicting evidence. A later stale delivery with evicted turn
 * evidence requires affirmative, current-branch proof, even across a second rewind.
 */
export class TimelineRewind {
  window: Set<string> = new Set<string>();
  private removed = new Set<string>();
  private removedTurns = new Set<string>();
  private retired = new Set<string>();
  private proof = new Set<string>();
  private preRewrite = new Map<string, number>();
  private replacements = new Set<string>();
  private truncated = false;
  private limit: number;
  private toTurn: number;
  private epoch: number;
  private pending: boolean;

  constructor(limit: number, previous: TimelineRewind | undefined, edit: TimelineRewrite,
    before: readonly AnchorPoint[], pending: boolean, observedEpoch: number) {
    this.limit = limit;
    this.toTurn = edit.toTurn;
    this.epoch = edit.epoch || observedEpoch;
    this.pending = pending;
    if (previous) {
      this.removed = previous.removed;
      this.removedTurns = previous.removedTurns;
      this.retired = previous.retired;
      this.truncated = previous.truncated;
    }
    for (const item of before) this.preRewrite.set(item.id, item.seq);
    for (const id of edit.removedItemIds) {
      this.removed.add(id);
      this.removedTurns.add(id);
    }
    for (const id of edit.removedTurnIds) this.removedTurns.add(id);
    for (const id of edit.replacementCardIds || []) {
      this.retired.delete(id);
      this.replacements.add(id);
    }
    this.truncated = this.truncated || !!edit.truncated || this.removed.size > limit || this.removedTurns.size > limit;
  }

  replacement(id: string): boolean { return this.replacements.has(id); }

  classify(card: TimelineCard, visible?: ReadonlySet<string>): Verdict {
    if (this.replacements.has(card.id)) return 'keep';
    const anchor = card.afterItemId, turn = card.turnId;
    if ((anchor && this.removed.has(anchor)) ||
        (turn && (this.removedTurns.has(turn) || this.removed.has(turn)))) return 'retire';
    // A manager may reuse an ID after rewriting its branch. New epochs never
    // override explicit retraction evidence about the referenced item or turn.
    if (this.epoch > 0 && (card.causalEpoch || 0) > this.epoch) return 'keep';
    if (this.retired.has(card.id)) return 'retire';
    if (anchor) {
      if (visible?.has(anchor) || this.window.has(anchor) || this.proof.has(anchor)) return 'keep';
      const known = this.preRewrite.get(anchor);
      if (known !== undefined) return known > this.toTurn ? 'retire' : 'keep';
      if (this.truncated && !this.pending && visible !== undefined) return 'retire';
      return 'defer';
    }
    if (turn && this.truncated && !visible?.has(turn) && !this.window.has(turn) && !this.proof.has(turn)) {
      return this.pending || visible === undefined ? 'defer' : 'retire';
    }
    return 'keep';
  }

  private prove(id: string): void {
    if (id && !this.removed.has(id) && !this.removedTurns.has(id)) this.proof.add(id);
  }

  /** A live deferred anchor has priority over the newest tail. Keep old IDs only in spare space. */
  reconcile(snapshot: ReadonlyMap<string, AnchorPoint>, pending: boolean,
    deferred: ReadonlyMap<string, TimelineCard>, cards: readonly TimelineCard[]): void {
    this.pending = pending;
    const chosen = new Set<string>();
    const live = Array.from(snapshot.keys());
    for (const card of deferred.values()) {
      if (chosen.size >= this.limit) break;
      const anchor = card.afterItemId;
      if (anchor && snapshot.has(anchor)) chosen.add(anchor);
    }
    for (let i = live.length - 1; i >= 0 && chosen.size < this.limit; i--) chosen.add(live[i]);
    const old = Array.from(this.window).filter(id => !snapshot.has(id));
    const window = new Set<string>(old.slice(Math.max(0, old.length - this.limit + chosen.size)));
    for (const item of snapshot.values()) {
      if (chosen.has(item.id)) window.add(item.id);
      this.prove(item.id);
      this.prove(item.turnId);
    }
    if (!sameIDs(this.window, window)) this.window = window;
    if (this.proof.size > this.limit) {
      const priority = new Set<string>();
      for (const card of cards) {
        if (card.afterItemId && this.proof.has(card.afterItemId)) priority.add(card.afterItemId);
        if (card.turnId && this.proof.has(card.turnId)) priority.add(card.turnId);
      }
      const kept = new Set(Array.from(priority).sort().slice(0, this.limit));
      const rest = Array.from(this.proof).filter(id => !kept.has(id)).sort();
      for (let i = rest.length - 1; i >= 0 && kept.size < this.limit; i--) kept.add(rest[i]);
      this.proof = kept;
    }
  }

  finish(retirements: readonly string[]): void {
    for (const id of retirements) this.retired.add(id);
    if (this.retired.size > this.limit) this.truncated = true;
    this.removed = capped(this.removed, this.limit);
    this.removedTurns = capped(this.removedTurns, this.limit);
    this.retired = capped(this.retired, this.limit);
    this.replacements = capped(this.replacements, this.limit);
    if (this.preRewrite.size > this.limit) {
      const kept = new Map<string, number>();
      for (const id of this.window) {
        const seq = this.preRewrite.get(id);
        if (seq !== undefined) kept.set(id, seq);
      }
      const order = Array.from(this.preRewrite);
      for (let i = order.length - 1; i >= 0 && kept.size < this.limit; i--) kept.set(order[i][0], order[i][1]);
      this.preRewrite = kept;
    }
  }
}

/** Invoked only for a changed authoritative history. A rewind to the beginning can leave
 * zero rows. A truncated page or an interior gap does not prove removal of a trailing run. */
export function remoteTailRewrite(before: readonly AnchorPoint[], current: ReadonlyMap<string, AnchorPoint>,
  pending: boolean = false): TimelineRewrite | undefined {
  if (!before.length || (pending && !current.size)) return undefined;
  let kept = before.length - 1;
  while (kept >= 0 && !current.has(before[kept].id)) kept--;
  if (kept === before.length - 1) return undefined;
  for (let i = 0; i < kept; i++) if (!current.has(before[i].id)) return undefined;
  const turns = new Set<string>();
  let overlap = kept >= 0 || !current.size;
  const first = before[0], firstNodeSeq = first.nodeSeq || 0;
  let minSeq = Infinity, minNodeSeq = Infinity, maxBeforeSeq = 0;
  for (const item of current.values()) {
    if (item.turnId) turns.add(item.turnId);
    if (item.seq > 0 && item.seq < minSeq) minSeq = item.seq;
    if (item.seq > 0 && item.seq < first.seq && item.seq > maxBeforeSeq) maxBeforeSeq = item.seq;
    if (item.nodeSeq && item.nodeSeq < minNodeSeq) minNodeSeq = item.nodeSeq;
    if (item.nodeSeq && item.nodeSeq === before[kept + 1].nodeSeq) overlap = true;
  }
  // A complete authoritative history that is empty or starts strictly before our
  // retained tail window without overlapping it proves a rewind past the window boundary.
  const rewoundToEmpty = !pending && current.size === 0;
  const rewoundBeforeWindow = rewoundToEmpty || (!pending && kept < 0 && current.size > 0 && (
    (firstNodeSeq > 0 && minNodeSeq < firstNodeSeq) ||
    (first.seq > 0 && minSeq < first.seq)
  ));
  if (!overlap && !rewoundBeforeWindow) return undefined;
  const removed: string[] = [], removedTurns: string[] = [];
  for (let i = kept + 1; i < before.length; i++) {
    const old = before[i];
    removed.push(old.id);
    if (old.turnId && !turns.has(old.turnId)) removedTurns.push(old.turnId);
  }
  return {
    toTurn: kept >= 0 ? before[kept].seq : (rewoundBeforeWindow ? maxBeforeSeq : 0),
    removedItemIds: removed,
    removedTurnIds: removedTurns,
    truncated: rewoundBeforeWindow
  };
}
