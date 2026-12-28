import { mergePinnedAwareViews } from './PinnedProgressModel.ts';
import { compareFeedTimes, observeConversationClear, parseFeedTimeMs, publishFeedFloor, validFeedTime } from './ConversationClear.ts';
import { ConversationCausality, compareTimelineCardTimes, timelineFeedCard } from './ConversationTimeline.ts';
import type { TimelineCard } from './ConversationTimeline.ts';
import type { PagedFeedSnapshot } from './FeedTailProtocol.ts';

type FeedRow = Record<string, Object>;
type ResetListener = (fromTranscript: boolean, rewritten: boolean) => void;

interface IndexedCard {
  readonly row: FeedRow;
  readonly card: TimelineCard;
}

function coordinate(row: FeedRow, field: string): number {
  const value = row[field];
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0 ? value : 0;
}

function superseded(row: FeedRow, previous: FeedRow): boolean {
  const epoch = coordinate(row, 'causal_epoch');
  const before = coordinate(previous, 'causal_epoch');
  if (epoch !== before) return epoch < before;
  const sequence = coordinate(row, 'causal_seq'), prior = coordinate(previous, 'causal_seq');
  if (sequence !== prior) return sequence < prior;
  if (row['kind'] !== 'message' || previous['kind'] !== 'message' || row['ref'] !== previous['ref']) return false;
  // Sent is final. Dismissal and its undo share one microsecond clock.
  // Filing is projected at read time and can legitimately disappear.
  const body = row['body'] as FeedRow | undefined;
  const old = previous['body'] as FeedRow | undefined;
  if (old?.['sent_at'] || body?.['sent_at']) return !!old?.['sent_at'] && !body?.['sent_at'];
  return !!old?.['dismissal_updated_at'] &&
    compareFeedTimes(body?.['dismissal_updated_at'], old['dismissal_updated_at']) < 0;
}

/** Parse each timestamp once per merge. Repeated identities can update bodies at the same coordinate. */
export function mergeFeedRows(
  current: readonly FeedRow[], incoming: readonly FeedRow[], timeline?: ConversationCausality
): FeedRow[] {
  const byId = new Map<string, IndexedCard>();
  const add = (row: FeedRow): void => {
    const id = row['id'];
    if (typeof id !== 'string' || !id) return;
    const previous = byId.get(id);
    if (previous && superseded(row, previous.row)) return;
    const card = timelineFeedCard(row);
    if (!timeline?.isRetired(card)) byId.set(id, { row, card });
  };
  current.forEach(add);
  incoming.forEach(add);
  const sorted = Array.from(byId.values());
  sorted.sort((a: IndexedCard, b: IndexedCard): number =>
    compareTimelineCardTimes(a.card, b.card));
  if (timeline) timeline.syncCards(sorted.map((entry: IndexedCard): TimelineCard => entry.card));
  return sorted.map((entry: IndexedCard): FeedRow => entry.row);
}

interface RecoverableMessage {
  readonly identity: string;
  readonly text: string;
}

function editIdentity(row: FeedRow): string {
  return JSON.stringify([row['kind'], row['ref'], row['causal_epoch'], row['causal_seq'], row['at']]);
}

/** A mounted reader owns the ordering of its GET responses and local edits.
 * A historical rewrite can archive a card with no transcript reference.
 * Never transfer a draft based on the public ID alone. */
const MAX_STASHED_DRAFTS = 256;

export class FeedPageOrder {
  private pushes = new Map<string, number>();
  private overflow = 0;
  private drafts = new Map<string, RecoverableMessage>();

  pushed(id: string, read: number): void {
    if (!read || !id) return;
    this.pushes.set(id, read);
    if (this.pushes.size > 2000) {
      this.overflow = read;
      this.pushes.clear();
    }
  }

  /** A later delivery is not necessarily a newer event. Prefer explicit causal
   * coordinates, final send receipts and the server dismissal clock. Filing
   * is a reversible read projection. A tie needs a fresh head, never a delta
   * starting beyond the response that we withheld. */
  select(rows: FeedRow[], read: number, current: (id: string) => FeedRow | undefined,
    window: ConversationFeedWindow): FeedRow[] {
    let ambiguous = false;
    const accepted = rows.filter((row: FeedRow): boolean => {
      const id = row['id'];
      if (typeof id !== 'string' || (read > this.overflow && read > (this.pushes.get(id) || 0))) return true;
      const prior = current(id);
      if (!prior) return true;
      if (superseded(prior, row)) return true;
      if (!superseded(row, prior)) ambiguous = true;
      return false;
    });
    if (ambiguous) window.requestHead();
    return accepted;
  }

  stash(rows: readonly FeedRow[], edits: FeedRow): void {
    let hasRows = false;
    for (const row of rows) {
      const id = row['id'];
      if (row['kind'] !== 'message' || typeof id !== 'string' || typeof edits[id] !== 'string') continue;
      if (!hasRows) {
        this.drafts.clear();
        hasRows = true;
      }
      this.drafts.delete(id);
      this.drafts.set(id, { identity: editIdentity(row), text: edits[id] as string });
      if (this.drafts.size > MAX_STASHED_DRAFTS) {
        this.drafts.delete(this.drafts.keys().next().value as string);
      }
    }
  }

  recover(rows: readonly FeedRow[], edits: FeedRow, retireMissing: boolean = false): FeedRow {
    if (!this.drafts.size) return edits;
    let recovered: FeedRow | undefined;
    for (const row of rows) {
      const id = row['id'];
      if (typeof id !== 'string') continue;
      const saved = this.drafts.get(id);
      if (!saved) continue;
      this.drafts.delete(id);
      const body = row['body'] as FeedRow | undefined;
      if (saved.identity !== editIdentity(row) || typeof edits[id] === 'string' ||
        body?.['sent_at'] || body?.['dismissed_at'] || body?.['filed_at']) continue;
      if (!recovered) {
        recovered = {};
        for (const key of Object.keys(edits)) recovered[key] = edits[key];
      }
      recovered[id] = saved.text;
    }
    if (retireMissing) this.drafts.clear();
    return recovered || edits;
  }
}

/** Relative feed coordinates only. A committed clear and a rewind both advance the Hub epoch.
 * Keep a bounded record of first deliveries, never the payload or an inferred server cutoff.
 * Unseen generations, stale IDs and intervening rewrites require an authoritative feed read. */
class FeedClearLineage {
  private epoch = 0;
  private loaded = false;
  private sequence = 0;
  private clearedThrough = 0;
  private rewrites = 0;
  private live = new Map<string, TimelineCard>();
  private provisional = new Map<string, TimelineCard>();

  private syncRewrites(revision: number): void {
    if (this.rewrites === revision) return;
    if (this.epoch) this.epoch += revision - this.rewrites;
    this.rewrites = revision;
    this.live.clear();
    this.loaded = false;
  }

  conflicts(row: FeedRow): boolean {
    const id = row['id'];
    const pending = typeof id === 'string' ? this.provisional.get(id) : undefined;
    return !!pending && (coordinate(row, 'causal_epoch') < (pending.causalEpoch || 0) ||
      coordinate(row, 'causal_seq') < (pending.causalSeq || 0));
  }

  confirm(row: FeedRow, revision: number): void {
    this.syncRewrites(revision);
    const card = timelineFeedCard(row);
    if (!card.id || !card.causalEpoch || !card.causalSeq) return;
    this.provisional.delete(card.id);
    this.live.delete(card.id);
    if (card.causalEpoch >= this.epoch) {
      this.epoch = card.causalEpoch;
      this.loaded = true;
    }
    this.sequence = Math.max(this.sequence, card.causalSeq);
  }

  push(card: TimelineCard, first: boolean, revision: number): void {
    this.syncRewrites(revision);
    if (!card.id || !card.causalSeq || !card.causalEpoch) return;
    if (card.causalEpoch <= this.epoch) this.sequence = Math.max(this.sequence, card.causalSeq);
    // An in-place edit cannot change the epoch or anchors of the first delivery.
    if (!first || this.live.has(card.id)) return;
    this.live.set(card.id, card);
    if (this.live.size > 2000) this.live.delete(this.live.keys().next().value as string);
  }

  rewind(revision: number): void {
    this.syncRewrites(revision);
    this.provisional.clear();
  }

  advance(timeline: ConversationCausality, exclusive?: number): void {
    this.syncRewrites(timeline.rewriteRevision);
    this.provisional.clear();
    for (const card of this.live.values()) {
      if ((card.causalEpoch || 0) <= this.epoch) this.sequence = Math.max(this.sequence, card.causalSeq || 0);
    }
    this.clearedThrough = this.sequence;
    if (this.loaded && this.live.size) {
      const removed = timeline.clearedAnchors(exclusive);
      for (const card of this.live.values()) {
        if (card.causalEpoch !== this.epoch + 1 || !card.causalSeq || card.causalSeq <= this.clearedThrough ||
          removed.has(card.afterItemId || '') || removed.has(card.turnId || '') || timeline.isRetired(card)) continue;
        this.provisional.set(card.id, card);
        this.sequence = Math.max(this.sequence, card.causalSeq);
      }
    }
    if (this.epoch) this.epoch++;
    this.loaded = false;
    this.live.clear();
  }

  needsConfirmation(card: TimelineCard): boolean {
    return this.provisional.has(card.id) || (!!card.causalSeq && card.causalSeq <= this.clearedThrough);
  }

  /** A live-only notice is passive. Never carry an embedded view, ref, draft, plan or decision
   * through a clear. Until HTTP confirms the identity, no push can promote it to an action. */
  notices(rows: readonly FeedRow[]): FeedRow[] {
    const kept: FeedRow[] = [];
    if (!this.provisional.size) return kept;
    for (const row of rows) {
      if (row['kind'] !== 'notice' || typeof row['id'] !== 'string') continue;
      const marker = this.provisional.get(row['id'] as string);
      if (!marker || marker.causalEpoch !== row['causal_epoch'] || marker.causalSeq !== row['causal_seq']) continue;
      if (marker.afterItemId !== (row['after_item_id'] || '') || marker.turnId !== (row['turn_id'] || '')) continue;
      const source = row['body'] as FeedRow | undefined;
      const body: FeedRow = {};
      if (typeof source?.['text'] === 'string') body['text'] = source['text'];
      const notice: FeedRow = { id: marker.id, kind: 'notice', body: body,
        causal_epoch: marker.causalEpoch, causal_seq: marker.causalSeq };
      for (const key of ['conversation', 'manager', 'at', 'after_item_id', 'turn_id']) {
        if (typeof row[key] === 'string') notice[key] = row[key];
      }
      kept.push(notice);
    }
    return kept;
  }
}

/**
 * A window holds only convergence metadata across reconnects. The server owns the
 * feed clear fence. Its private clear_epoch/clear_before_seq are not on the wire.
 * Never compare transcript and feed counters or discard an authoritative
 * historical row because it survived a later branch rewind.
 */
export class ConversationFeedWindow {
  readonly timeline: ConversationCausality = new ConversationCausality(512,
    (priorEpoch: number): void => this.rewritten(priorEpoch));
  private rewrittenThrough: number = -1;
  private floorSeq?: number;
  private floorAt: string = '';
  private awaiting: 'seq' | 'at' | '' = '';
  private confirmedEpoch: number = 0;
  private readonly lineage = new FeedClearLineage();
  private readonly resets: Set<ResetListener> = new Set();
  private readIntent: number = 0;
  private readSatisfied: number = 0;
  private rewriteIntent: number = 0;

  get needsHead(): boolean { return this.readSatisfied !== this.readIntent; }
  get intent(): number { return this.readIntent; }
  get rewriteEpoch(): number { return this.timeline.rewriteRevision; }
  requestHead(): void { this.readIntent++; }

  bind(repository: Object, target: string, reset: ResetListener): () => void {
    this.resets.add(reset);
    const unsubscribe = observeConversationClear(repository, target, (floor: number): void => {
      this.observe(floor, '', true);
    });
    return (): void => {
      unsubscribe();
      this.resets.delete(reset);
    };
  }

  /** Pair the two halves of a clear in either order, including a valid wire floor of zero. */
  private observe(seq: number | undefined, at: string, fromTranscript: boolean): boolean {
    if (seq === undefined && !at) return this.floorSeq === undefined && !this.floorAt;
    const timeOrder = at ? compareFeedTimes(at, this.floorAt) : 0;
    if (timeOrder < 0 || (seq !== undefined && this.floorSeq !== undefined && seq < this.floorSeq)) return false;
    // Symmetric half-fence guards for single-field HTTP responses:
    // - A time-only HTTP response cannot confirm a nonzero seq floor awaiting its
    //   timestamp, nor satisfy an established timestamp without advancing.
    // - A seq-only HTTP response cannot confirm a clear timestamp awaiting its
    //   seq, nor satisfy an established seq+timestamp pair without advancing seq.
    if (!fromTranscript && seq === undefined && this.floorSeq !== undefined &&
      ((this.floorSeq > 0 && this.awaiting === 'at') || (this.floorAt !== '' && timeOrder <= 0))) return false;
    if (!fromTranscript && !at && this.floorAt !== '' &&
      (this.awaiting === 'seq' || (this.floorSeq !== undefined && seq !== undefined && seq <= this.floorSeq))) return false;
    const atAdvanced = timeOrder > 0;
    const seqAdvanced = seq !== undefined && (this.floorSeq === undefined || seq > this.floorSeq);
    if (!atAdvanced && !seqAdvanced) return true;
    const companion = (this.awaiting === 'seq' && seqAdvanced && !atAdvanced) ||
      (this.awaiting === 'at' && atAdvanced && !seqAdvanced);
    if (seqAdvanced) this.floorSeq = seq;
    if (atAdvanced) this.floorAt = at;
    this.awaiting = companion || (seq !== undefined && at) ? '' : at ? 'seq' : 'at';
    if (!companion) this.lineage.advance(this.timeline, seq);
    this.timeline.observeClear(seq, at ? parseFeedTimeMs(at) : undefined, companion);
    if (!companion) {
      this.confirmedEpoch = 0;
      this.rewrittenThrough = -1;
      this.resets.forEach((reset: ResetListener): void => reset(fromTranscript, false));
    }
    return true;
  }

  private rewritten(priorEpoch: number): void {
    this.rewrittenThrough = Math.max(this.rewrittenThrough, priorEpoch, this.confirmedEpoch);
    this.confirmedEpoch = 0;
    this.lineage.rewind(this.timeline.rewriteRevision);
    this.readIntent++;
    this.rewriteIntent = this.readIntent;
    this.resets.forEach((reset: ResetListener): void => reset(true, true));
  }

  acceptPage(snapshot: PagedFeedSnapshot, repository: Object, target: string,
    scoped: readonly FeedRow[], headIntent?: number, rewriteEpoch?: number): boolean {
    if ((rewriteEpoch !== undefined && rewriteEpoch !== this.timeline.rewriteRevision) ||
      (headIntent !== undefined && headIntent < this.rewriteIntent)) {
      this.readIntent++;
      return false;
    }
    if (!this.observe(snapshot.clearFloorSeq, snapshot.clearFloorAt, false)) {
      this.readIntent++;
      return false;
    }
    publishFeedFloor(repository, target, snapshot.clearFloorSeq);
    // Rows, projections and cursors belong to one response. A stale confirmation
    // cannot publish actions, move our cursor or establish the active generation.
    if (scoped.some((row: FeedRow): boolean => this.lineage.conflicts(row))) {
      this.readIntent++;
      return false;
    }
    if (headIntent !== undefined) this.readSatisfied = Math.max(this.readSatisfied, headIntent);
    return true;
  }

  /** Validate the raw route before the shared presentation helper normalizes labels and pins. */
  mergeViews(current: FeedRow, incoming: FeedRow, conversation: string, owner: string): FeedRow {
    const scoped: FeedRow = {};
    for (const key of Object.keys(incoming)) {
      const row = incoming[key] as FeedRow | undefined;
      if (!row || row['id'] !== key) continue;
      const origin = row['conversation'];
      const manager = row['manager'];
      if ((origin && origin !== conversation) || (manager && manager !== owner)) continue;
      scoped[key] = row;
    }
    return mergePinnedAwareViews(current, scoped, conversation);
  }

  retainedNotices(rows: readonly FeedRow[]): FeedRow[] {
    return this.lineage.notices(rows);
  }

  /** Only an authoritative, owner-filtered page can confirm the loaded feed generation. */
  confirm(rows: readonly FeedRow[]): void {
    for (const row of rows) {
      if (this.lineage.conflicts(row)) continue;
      this.lineage.confirm(row, this.timeline.rewriteRevision);
      const epoch = coordinate(row, 'causal_epoch');
      if (epoch > this.confirmedEpoch) this.confirmedEpoch = epoch;
    }
  }

  /**
   * Standalone view and inline-block frames carry no generation. Once clear
   * has occurred, confirm new identities from the feed before enabling replies.
   * Existing in-window cards can still advance by version or action revision.
   */
  acceptsProjection(known: boolean): boolean {
    if (known || (this.floorSeq === undefined && !this.floorAt && this.rewrittenThrough < 0)) return true;
    this.readIntent++;
    return false;
  }

  acceptsPush(row: FeedRow, prior?: FeedRow): boolean {
    if (prior && superseded(row, prior)) return false;
    const card = timelineFeedCard(row);
    if (this.timeline.isRetired(card)) return false;
    if (!prior && this.rewrittenThrough >= 0 &&
      (!this.rewrittenThrough || !card.causalEpoch || card.causalEpoch <= this.rewrittenThrough)) {
      this.readIntent++;
      return false;
    }
    if (this.floorSeq === undefined && !this.floorAt) {
      this.lineage.push(card, !prior, this.timeline.rewriteRevision);
      return true;
    }
    if (this.lineage.needsConfirmation(card)) {
      this.readIntent++;
      return false;
    }
    const epoch = coordinate(row, 'causal_epoch');
    const seq = coordinate(row, 'causal_seq');
    if (!epoch && !seq) {
      const at = validFeedTime(row['at']);
      if (at && this.floorAt && this.awaiting !== 'at') return compareFeedTimes(at, this.floorAt) > 0;
      this.readIntent++;
      return false;
    }
    // A skewed pre-clear replay and a surviving card from an older branch
    // generation look alike. Confirm ambiguous identities by reading the head.
    if (this.confirmedEpoch && epoch >= this.confirmedEpoch && seq) {
      this.lineage.push(card, !prior, this.timeline.rewriteRevision);
      return true;
    }
    if (prior && epoch && !superseded(prior, row)) return true;
    this.readIntent++;
    return false;
  }
}

const owners = new WeakMap<Object, Map<string, ConversationFeedWindow>>();

/** A small recent-conversation LRU per client. Re-pairing or a different target uses a distinct key. */
export function conversationFeedWindow(owner: Object, key: string): ConversationFeedWindow {
  let windows = owners.get(owner);
  if (!windows) {
    windows = new Map<string, ConversationFeedWindow>();
    owners.set(owner, windows);
  }
  const window = windows.get(key) || new ConversationFeedWindow();
  windows.delete(key);
  windows.set(key, window);
  if (windows.size > 8) windows.delete(windows.keys().next().value as string);
  return window;
}

export function forgetConversationFeed(owner: Object, key: string): void {
  owners.get(owner)?.delete(key);
}
