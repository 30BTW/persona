import { decisionSourceItem } from './InteractionHistory';
import type { LiveToolCall } from '../core/Domain';
import type { TranscriptItem, TranscriptBatch, TranscriptAction, TranscriptSnapshot } from '../core/Domain';
import { TranscriptReducer, TranscriptSync, currentTurnStartedAt, transcriptExchanges } from '../core/Domain';
import { ConversationPlanReplay, samePlanSummary } from '../core/ConversationPlan';
import type { ConversationPlan } from '../core/ConversationPlan';
import type { TailBranchSummary } from '../core/RewindEdit';
import { parseTailBranches } from '../core/RewindEdit';
import { HubRepository, segment } from './HubRepository';
import { ResourceRow, Wire } from './Wire';
import { LocalStore } from '../platform/LocalStore';
import { boundedTranscriptCache } from '../core/TranscriptCache';
import { DELTA_PACER_WINDOW_MS, DeltaPacer } from '../core/DeltaPacer';
import type { ItemsLoadFailure } from '../core/ItemsLoadRecovery';
import {
  classifyItemsError,
  FALLBACK_ITEMS_FAILURE,
  ITEMS_AUTO_RETRY_DELAYS_MS,
  itemsAutoRetryDelayMs
} from '../core/ItemsLoadRecovery';

export interface TranscriptLoadState {
  readonly anchored: boolean;
  readonly partial: boolean;
  readonly pageError: ItemsLoadFailure | null;
  readonly retrying: boolean;
  readonly autoRetryPending: boolean;
}

export interface TranscriptModelOptions {
  readonly onLoadState?: (state: TranscriptLoadState) => void;
  readonly autoRetry?: boolean;
  readonly retryDelaysMs?: readonly number[];
}

// One full provider snapshot. The Hub transport's own connection state is tracked separately.
class ToolActivityFrame {
  calls: LiveToolCall[] = [];
  summary: string = '';
  thinking: boolean = false;
  active: boolean = false;
  retryCount: string = '';
  compacting: boolean = false;

  static read(data: Record<string, Object>): ToolActivityFrame {
    const frame = new ToolActivityFrame(), seen = new Set<string>();
    for (const record of Wire.rows(data, 'tools')) {
      const id = Wire.text(record, 'id'), name = Wire.text(record, 'name');
      if (id && name && !seen.has(id)) {
        seen.add(id); frame.calls.push({id, name});
      }
    }
    frame.summary = typeof data['summary'] === 'string' ? Wire.text(data, 'summary').trim() : '';
    frame.thinking = data['thinking'] === true; frame.active = data['active'] === true; frame.compacting = data['compacting'] === true;
    const attempt = data['retry_attempt'], max = data['retry_max'];
    if (typeof attempt === 'number' && typeof max === 'number' && Number.isSafeInteger(attempt) &&
        Number.isSafeInteger(max) && attempt > 0 && max >= attempt) frame.retryCount = String(attempt) + '/' + String(max);
    return frame;
  }
  hasActivity(): boolean { return !!(this.calls.length || this.summary || this.thinking || this.active || this.retryCount || this.compacting); }
  same(other: ToolActivityFrame): boolean {
    return this.summary === other.summary && this.thinking === other.thinking && this.active === other.active &&
      this.retryCount === other.retryCount && this.compacting === other.compacting && this.calls.length === other.calls.length &&
      this.calls.every((tool, i) => tool.id === other.calls[i].id && tool.name === other.calls[i].name);
  }
}

interface OlderPage {
  owner: TranscriptSync;
  before: number;
  request: Promise<Record<string, Object>>;
  turnStartedAt?: number;
}

// A visible conversation owns its subscription, paging and continuity state.
export class TranscriptModel {
  /** Optional off-thread snapshot packer (bound to `packTranscriptSnapshot` in `EntryAbility`). */
  static snapshotPacker: ((snapshot: TranscriptSnapshot) => Promise<string>) | undefined = undefined;
  decisionSource(toolUseId: string): string { return decisionSourceItem(this.reducer.items, toolUseId); }
  history(): string { return this.reducer.history || ''; }
  tailBranches(): readonly TailBranchSummary[] { return this.latestTailBranches; }
  private reducer: TranscriptReducer = new TranscriptReducer();
  private sync: TranscriptSync = new TranscriptSync(this.reducer);
  private latestTailBranches: TailBranchSummary[] = [];
  private active: boolean = true;
  private historyReady: boolean = false;
  private fillRunning: boolean = false;
  private bufferedOlder?: OlderPage;
  private warmedBefore: number = -1;
  private mergingOlder?: Promise<void>;
  private mergingOwner?: TranscriptSync;
  private refreshing: boolean = false;
  private opening: boolean = false;
  private lastVerifiedHistory: number = 0;
  // A directory notification is a fallback for quiet/legacy sessions. Live batches and explicit reads remain immediate.
  canDeferDirectoryRead(): boolean {
    return this.opening || this.refreshing || this.lastVerifiedHistory > 0 && Date.now() - this.lastVerifiedHistory < 15000;
  }
  private refreshAgain: boolean = false;
  private fillRequested: boolean = false;
  private pendingFetches: Promise<void> = Promise.resolve();
  private static readonly PERSIST_THROTTLE_MS: number = 30000;
  private persistTimer: number = -1;
  private persistDirty: boolean = false;
  private lastPersistAt: number = 0;
  private lastPersistedPayload: string = '';
  private persistSequence: number = 0;
  private pendingPersist: Promise<void> = Promise.resolve();
  private readonly liveSubscription: boolean;
  private historyReaders: number = 0;
  private pendingItems: boolean = false;
  private pendingTools: boolean = false;
  private pendingPreview: boolean = false;
  private publishedVersion: number = -1;
  private cachedStamp: string = '';
  get readingHistory(): boolean { return this.historyReaders > 0; }
  private publishedItems: readonly TranscriptItem[] = [];
  private liveText: string = '';
  private toolActivity: ToolActivityFrame = new ToolActivityFrame();
  private paneThinking: boolean = false;
  private paneCompacting: boolean = false;
  get historyKey(): string { return this.reducer.history || ''; }
  get liveTools(): readonly LiveToolCall[] { return this.toolActivity.calls; }
  get liveSummary(): string { return this.toolActivity.summary; }
  get liveThinking(): boolean { return this.toolActivity.thinking || this.paneThinking; }
  get liveCompacting(): boolean { return this.paneCompacting || this.toolActivity.compacting; }
  get liveActive(): boolean { return this.toolActivity.active; }
  get liveRetryCount(): string { return this.toolActivity.retryCount; }
  private readonly toolsChanged: () => void;
  private liveThrough: number = 0;
  private liveEndTimer: number = -1;
  private deltaTimer: number = -1;
  private readonly pacer: DeltaPacer = new DeltaPacer(DELTA_PACER_WINDOW_MS);
  private readonly row: ResourceRow;
  private readonly repository: HubRepository;
  private readonly local: LocalStore;
  private readonly key: string;
  private readonly publish: (items: readonly TranscriptItem[], hasMore: boolean, historyReady: boolean) => void;
  private readonly failure: (error: Error) => void;
  private readonly preview: (text: string) => void;
  private readonly onLoadState?: (state: TranscriptLoadState) => void;
  private readonly autoRetryEnabled: boolean;
  private readonly retryDelaysMs: readonly number[];
  private _anchored: boolean = false;
  private rewritingAnchoredHistory: boolean = false;
  private _partial: boolean = false;
  private _pageError: ItemsLoadFailure | null = null;
  private _retrying: boolean = false;
  private _autoRetryPending: boolean = false;
  private autoRetryAttempts: number = 0;
  private autoRetryTimer: number = -1;

  get anchored(): boolean { return this._anchored; }
  get partial(): boolean { return this._partial; }
  get pageError(): ItemsLoadFailure | null { return this._pageError; }
  get retrying(): boolean { return this._retrying; }
  get autoRetryPending(): boolean { return this._autoRetryPending; }
  get hasPendingAutoRetryTimer(): boolean { return this.autoRetryTimer !== -1; }

  constructor(row: ResourceRow, repository: HubRepository, local: LocalStore, key: string,
    publish: (items: readonly TranscriptItem[], hasMore: boolean, historyReady: boolean) => void, failure: (error: Error) => void,
    preview: (text: string) => void = (_text: string): void => {}, toolsChanged: () => void = (): void => {},
    liveSubscription: boolean = true, options?: TranscriptModelOptions) {
    this.row = row; this.repository = repository; this.local = local; this.key = key; this.publish = publish; this.failure = failure; this.preview = preview; this.toolsChanged = toolsChanged;
    this.liveSubscription = liveSubscription;
    this.onLoadState = options?.onLoadState;
    this.autoRetryEnabled = options?.autoRetry ?? true;
    this.retryDelaysMs = options?.retryDelaysMs ?? ITEMS_AUTO_RETRY_DELAYS_MS;
  }
  loadState(): TranscriptLoadState {
    return {
      anchored: this._anchored,
      partial: this._partial,
      pageError: this._pageError,
      retrying: this._retrying,
      autoRetryPending: this._autoRetryPending
    };
  }
  private emitLoadState(): void {
    if (this.onLoadState) this.onLoadState(this.loadState());
  }
  private clearAutoRetryTimer(): void {
    if (this.autoRetryTimer !== -1) {
      clearTimeout(this.autoRetryTimer);
      this.autoRetryTimer = -1;
    }
  }
  private markAuthoritativeAnchored(): void {
    this.clearAutoRetryTimer();
    this._anchored = true;
    this.rewritingAnchoredHistory = false;
    this._partial = false;
    this._pageError = null;
    this._autoRetryPending = false;
    this.autoRetryAttempts = 0;
    this.emitLoadState();
  }
  private scheduleAutoRetry(): void {
    if (!this.active || !this.autoRetryEnabled || (this._anchored && !this._partial)) {
      this.clearAutoRetryTimer();
      this._autoRetryPending = false;
      this.emitLoadState();
      return;
    }
    if (this._pageError && !this._pageError.retryable) {
      this.clearAutoRetryTimer();
      this._autoRetryPending = false;
      this.emitLoadState();
      return;
    }
    if (this.autoRetryTimer !== -1) return;
    const delay = itemsAutoRetryDelayMs(this.autoRetryAttempts, this.retryDelaysMs);
    if (delay === null) {
      this._autoRetryPending = false;
      this.emitLoadState();
      return;
    }
    const owner = this.sync;
    this._autoRetryPending = true;
    this.emitLoadState();
    this.autoRetryTimer = setTimeout(() => {
      this.autoRetryTimer = -1;
      if (!this.active || owner !== this.sync || (this._anchored && !this._partial)) {
        this._autoRetryPending = false;
        this.emitLoadState();
        return;
      }
      this.autoRetryAttempts++;
      this._autoRetryPending = false;
      this.emitLoadState();
      void this.latest();
    }, delay);
  }
  pauseAutoRetry(): void {
    this.clearAutoRetryTimer();
    if (this._autoRetryPending) {
      this._autoRetryPending = false;
      this.emitLoadState();
    }
  }
  async retryNow(): Promise<void> {
    if (!this.active) return;
    this.clearAutoRetryTimer();
    this.autoRetryAttempts = 0;
    this._autoRetryPending = false;
    this._retrying = true;
    this.emitLoadState();
    try {
      await this.latest();
    } finally {
      if (this.active) {
        this._retrying = false;
        this.emitLoadState();
      }
    }
  }
  async onSocketReconnected(): Promise<void> {
    if (!this.active) return;
    if (this.liveSubscription) {
      await this.drive(this.sync.reconnect(this._anchored));
    }
    if (!this.active) return;
    if (!this._anchored && (!this._pageError || this._pageError.retryable)) {
      this.clearAutoRetryTimer();
      this.autoRetryAttempts = 0;
      this._autoRetryPending = false;
      this.emitLoadState();
      await this.latest();
    }
  }
  // A historical viewport can finish a gesture without rebuilding its live tail.
  // The reducer continues accepting every event. Explicit history reads still publish immediately.
  holdHistoryRendering(): () => void {
    this.historyReaders++;
    let released = false;
    return (): void => {
      if (released) return;
      released = true; this.historyReaders--;
      if (!this.active || this.historyReaders > 0) return;
      const items = this.pendingItems, tools = this.pendingTools, preview = this.pendingPreview;
      this.pendingItems = false; this.pendingTools = false; this.pendingPreview = false;
      if (preview) this.preview(this.liveText);
      if (items) this.emit();
      else if (tools) this.toolsChanged();
    };
  }
  private notifyPreview(): void {
    if (this.historyReaders > 0) this.pendingPreview = true;
    else this.preview(this.liveText);
  }
  private replaceLiveTools(frame: ToolActivityFrame, paneThinking: boolean, paneCompacting: boolean = false): void {
    if (paneThinking === this.paneThinking && paneCompacting === this.paneCompacting && frame.same(this.toolActivity)) return;
    this.toolActivity = frame; this.paneThinking = paneThinking; this.paneCompacting = paneCompacting;
    this.notifyToolDisplay();
  }
  private notifyToolDisplay(): void {
    if (this.historyReaders > 0) this.pendingTools = true;
    else this.toolsChanged();
  }
  clearLive(): void {
    this.clearPreview();
    this.replaceLiveTools(new ToolActivityFrame(), false);
  }
  private deltaPacerKey(): string {
    return this.key + ':' + this.row.machine + ':' + (this.row.session || this.row.id);
  }
  private clearDeltaTimer(): void {
    if (this.deltaTimer !== -1) {
      clearTimeout(this.deltaTimer);
      this.deltaTimer = -1;
    }
  }
  private pendingOrLiveText(): string {
    return this.pacer.pendingText(this.deltaPacerKey()) ?? this.liveText;
  }
  private commitPreview(text: string): void {
    if (!this.active) return;
    if (this.previewLandedForText(text)) {
      this.clearPreview();
      return;
    }
    if (text === this.liveText) return;
    this.liveText = text;
    this.notifyPreview();
  }
  private commitDuePreview(): void {
    if (!this.active) return;
    const dueText = this.pacer.due(this.deltaPacerKey());
    if (dueText !== undefined) this.commitPreview(dueText);
  }
  private flushBufferedPreview(): void {
    this.clearDeltaTimer();
    const trailing = this.pacer.flush(this.deltaPacerKey());
    if (trailing !== undefined && this.active) this.commitPreview(trailing);
  }
  clearPreview(): void {
    this.clearDeltaTimer();
    this.pacer.reset(this.deltaPacerKey());
    if (this.liveEndTimer !== -1) clearTimeout(this.liveEndTimer);
    this.liveEndTimer = -1;
    if (this.liveText) { this.liveText = ''; this.notifyPreview(); }
  }
  private receivePreview(text: string): void {
    if (!this.active) return;
    if (!text) {
      // Flush any trailing coalesced characters immediately when the turn/delta stream ends,
      // and keep them visible briefly until the durable transcript item lands.
      this.flushBufferedPreview();
      if (this.liveText && this.liveEndTimer === -1) this.liveEndTimer = setTimeout(() => this.clearPreview(), 2500);
      return;
    }
    if (this.liveEndTimer !== -1) clearTimeout(this.liveEndTimer);
    this.liveEndTimer = -1;
    const key = this.deltaPacerKey();
    const pending = this.pacer.pendingText(key);
    if (pending !== undefined ? pending === text : text === this.liveText) return;
    this.liveThrough = this.reducer.covered;
    if (this.previewLandedForText(text)) {
      this.clearPreview();
      return;
    }
    const decision = this.pacer.offer(key, text);
    if (decision.kind === 'draw') {
      this.clearDeltaTimer();
      this.commitPreview(decision.text);
    } else if (decision.kind === 'later' && this.deltaTimer === -1) {
      this.deltaTimer = setTimeout(() => {
        this.deltaTimer = -1;
        this.commitDuePreview();
      }, decision.waitMs);
    }
  }
  private previewLanded(): boolean {
    const activeText = this.pendingOrLiveText();
    return this.previewLandedForText(activeText);
  }
  private previewLandedForText(candidate: string): boolean {
    const items = this.publishedItems;
    const text = candidate.trim();
    if (!text) return false;
    let passedEnd = false;
    for (let i = items.length - 1; i >= 0; i--) {
      const item = items[i];
      if (item.kind === 'turn_duration') {
        if (item.seq > this.liveThrough) return true;
        if (passedEnd) return false;
        passedEnd = true; continue;
      }
      if (item.wake || (item.role === 'user' && item.kind === 'text' && !item.queued)) {
        return item.seq > this.liveThrough;
      }
      if (item.role !== 'assistant' || item.kind !== 'text') continue;
      const saved = (item.text || '').trim();
      if (!saved) continue;
      if (saved.startsWith(text)) return true;
      const cut = saved.lastIndexOf('\n…');
      if (item.full_size && cut > 0 && text.startsWith(saved.slice(0, cut))) return true;
      return this.row.kind === 'conversation' && item.seq > this.liveThrough;
    }
    return false;
  }
  private path(query: string): string {
    return '/api/v1/sessions/' + segment(this.row.machine) + '/' + segment(this.row.session || this.row.id) + '/items?' + query;
  }
  private observeHistory(history?: string | null): boolean {
    if (!history || history === this.reducer.history) return false;
    if (this.reducer.history) this.clearLive();
    this.publishedVersion = -1; this.cachedStamp = ''; this.publishedItems = []; this.bufferedOlder = undefined; this.warmedBefore = -1;
    // Cursors, in-flight fills and open folds belong to one version of the file.
    this.sync = new TranscriptSync(this.reducer);
    this.latestTailBranches = [];
    this.fillRunning = false;
    this.fillRequested = false;
    this.historyReady = false;
    this._anchored = false;
    this.rewritingAnchoredHistory = false;
    this._partial = false;
    this.clearAutoRetryTimer();
    this._autoRetryPending = false;
    this.autoRetryAttempts = 0;
    return true;
  }
  private observeTailBranches(data: Record<string, Object>, authoritative: boolean): void {
    if (Wire.has(data, 'tail_branches')) {
      const branches = parseTailBranches(data['tail_branches']);
      if (branches.length !== this.latestTailBranches.length ||
        (branches.length > 0 && JSON.stringify(branches) !== JSON.stringify(this.latestTailBranches))) {
        this.latestTailBranches = branches;
      }
    } else if (authoritative && this.latestTailBranches.length > 0) this.latestTailBranches = [];
  }
  private currentRead(owner: TranscriptSync): boolean { return this.active && owner === this.sync; }
  private cursorWasReplaced(batch: TranscriptBatch): boolean {
    if (!this.reducer.history || !batch.history || batch.history === this.reducer.history) return false;
    if (!this.observeHistory(batch.history)) return false;
    // The cursor named a position in the old file. Clear its cache before attempting the replacement read.
    this.reducer.restore({ items: [], history: batch.history ?? null, covered: 0, hasMore: null, loadedOnce: false });
    this.emit(true, true);
    return true;
  }
  private batch(data: Record<string, Object>): TranscriptBatch {
    // Presence matters: an older server omitted sequencing and has_more rather than returning zero/false.
    const canonical: Record<string, Object> = {};
    canonical['items'] = Wire.rows(data, 'items');
    if (Wire.has(data, 'history')) canonical['history'] = Wire.text(data, 'history');
    if (Wire.has(data, 'from_seq')) canonical['fromSeq'] = Wire.number(data, 'from_seq');
    if (Wire.has(data, 'to_seq')) canonical['toSeq'] = Wire.number(data, 'to_seq');
    if (Wire.has(data, 'backlog')) canonical['backlog'] = Wire.bool(data, 'backlog');
    if (Wire.has(data, 'has_more')) canonical['hasMore'] = Wire.bool(data, 'has_more');
    if (Wire.has(data, 'more_after')) canonical['moreAfter'] = Wire.bool(data, 'more_after');
    if (Wire.has(data, 'fallback')) canonical['fallback'] = Wire.bool(data, 'fallback');
    return canonical as Object as TranscriptBatch;
  }
  async open(): Promise<void> {
    this.opening = true;
    try {
      const owner = this.sync;
      const cached = await this.local.get('transcript:' + this.key);
      if (!this.active) return;
      if (cached && this.currentRead(owner)) {
        try {
          const snapshot = JSON.parse(cached) as TranscriptSnapshot;
          this.observeHistory(snapshot.history);
          this.reducer.restore(snapshot);
          this.lastPersistedPayload = cached;
          this.emit();
        } catch (_) {}
      }
      if (this.liveSubscription) await this.drive(this.sync.reconnect(this._anchored));
      await this.latest();
    } finally { this.opening = false; }
  }
  async latest(): Promise<void> {
    if (!this.active) return;
    let release: () => void = () => {};
    this.pendingFetches = new Promise<void>(resolve => { release = resolve; });
    if (this.refreshing) { this.refreshAgain = true; release(); return; }
    this.refreshing = true;
    let owner = this.sync;
    try {
      // Keep commentary in chronological order. A legacy work fold can contain several public paragraphs.
      const data = await this.repository.call(this.path('limit=80&lazy_images=1'));
      if (!this.active) return;
      // An unscoped latest page can still be current if a push established the same history in the meantime.
      if (owner !== this.sync && Wire.text(data, 'history') !== this.reducer.history) { this.refreshAgain = true; return; }
      const batch = this.batch(data);
      if (batch.fallback === true) {
        // Degraded fallback page: display items without anchoring, without clearing pageError,
        // without locking loadEarlier (`hasMore`), and without writing to local disk cache.
        this.reducer.mergeUnanchored(batch.items, batch.hasMore ?? null);
        this._partial = true;
        this._pageError = this._pageError ?? FALLBACK_ITEMS_FAILURE;
        this.emit(false);
        this.emitLoadState();
        this.scheduleAutoRetry();
        return;
      }
      this.observeHistory(batch.history);
      this.observeTailBranches(data, true);
      owner = this.sync;
      await this.drive(owner.settle(this.reducer.latest(batch)));
      if (this.currentRead(owner)) {
        this.lastVerifiedHistory = Date.now();
        this.historyReady = Wire.has(data, 'has_more');
        this.markAuthoritativeAnchored();
        this.emit();
      }
    } catch (error) {
      if (this.currentRead(owner)) {
        const classified = classifyItemsError(error as Object);
        this._pageError = classified;
        if (!classified.retryable) {
          this.clearAutoRetryTimer();
          this._autoRetryPending = false;
        }
        this.emitLoadState();
        this.failure(error as Error);
        if (classified.retryable) {
          this.scheduleAutoRetry();
        }
      } else {
        this.refreshAgain = this.active;
      }
    } finally {
      this.refreshing = false;
      // A push may overtake this latest page. Resume its fill only once anchored.
      if (this.currentRead(owner) && !this.fillRunning && this._anchored) {
        owner.finishFill();
        if (owner.behind || this.fillRequested || this.reducer.items.some((item) => item.seq > this.reducer.covered)) {
          this.fillRequested = false;
          this.drive(owner.continueFill()).catch((error: Error) => { if (this.currentRead(owner)) this.failure(error); });
        }
      }
      if (this.refreshAgain && this.active) { this.refreshAgain = false; this.latest(); }
      release();
    }
  }
  receive(data: Record<string, Object>): void {
    if (!this.active || Wire.text(data, 'machine_id') !== this.row.machine || Wire.text(data, 'session_id') !== (this.row.session || this.row.id)) return;
    if (Wire.text(data, 'type') === 'live_tools') {
      if (!Array.isArray(data['tools'])) return;
      const frame = ToolActivityFrame.read(data);
      this.replaceLiveTools(frame, this.paneThinking && frame.hasActivity(), this.paneCompacting && frame.hasActivity());
      return;
    }
    if (Wire.text(data, 'type') === 'live') {
      const pane = Wire.object(data, 'live');
      this.replaceLiveTools(this.toolActivity, pane['thinking'] === true, /^compact/i.test(Wire.text(pane, 'verb')));
      return;
    }
    if (Wire.text(data, 'type') === 'delta') {
      if (typeof data['text'] === 'string') this.receivePreview(Wire.text(data, 'text'));
      return;
    }
    const batch = this.batch(data), previouslyCovered = this.reducer.covered;
    if (batch.fallback === true) {
      this.reducer.mergeUnanchored(batch.items, batch.hasMore ?? null);
      this._partial = true;
      this._pageError = this._pageError ?? FALLBACK_ITEMS_FAILURE;
      if (this.historyReaders > 0) this.pendingItems = true;
      else this.emit(false);
      this.emitLoadState();
      this.scheduleAutoRetry();
      return;
    }
    const isReplace = Wire.text(data, 'type') === 'items_replace';
    const authoritativeReplay = isReplace || ((batch.backlog === true || batch.fromSeq === 0) && batch.moreAfter !== true);
    if (!this._anchored && !authoritativeReplay) {
      // Unanchored incremental WS push (whether cold or over cached history): display items without
      // clearing pageError, without stopping auto-retry, without advancing covered/loadedOnce,
      // without triggering fetch_after gap fill, and without disk persistence.
      this.reducer.mergeUnanchored(batch.items);
      if (this.historyReaders > 0) this.pendingItems = true;
      else this.emit(false);
      return;
    }
    const wasAnchored = this._anchored;
    const rewritten = this.observeHistory(batch.history);
    if (rewritten) this.historyReady = batch.fromSeq === 0 || (batch.backlog === true && batch.hasMore !== undefined);
    if (wasAnchored && rewritten && batch.fromSeq === 0 && batch.moreAfter === true) {
      this.rewritingAnchoredHistory = true;
    }
    this.observeTailBranches(data, isReplace);
    if (isReplace) {
      this.bufferedOlder = undefined; this.warmedBefore = -1;
      this.sync.reload(batch.items, batch.history || null, batch.toSeq || null, batch.hasMore === true);
      this.markAuthoritativeAnchored();
    }
    else {
      const gap = this.reducer.apply(batch);
      if (gap === 'fill') this.fillRequested = true;
      if (authoritativeReplay && gap === 'none') {
        this.markAuthoritativeAnchored();
      }
      this.drive(this.sync.settle(gap)).catch((error: Error) => this.failure(error));
    }
    if ((this.toolActivity.hasActivity() || this.paneThinking || this.paneCompacting) && !batch.backlog &&
        batch.items.some(item => item.kind === 'turn_duration' && item.seq > previouslyCovered)) {
      const turns = transcriptExchanges(this.reducer.items);
      const tail = turns[turns.length - 1];
      if (tail?.some(item => item.kind === 'turn_duration' && item.seq > previouslyCovered)) {
        this.replaceLiveTools(new ToolActivityFrame(), false);
      }
    }
    if (this.historyReaders > 0 && !rewritten && !isReplace) this.pendingItems = true;
    else this.emit(rewritten || isReplace);
  }
  /** Recover a summary-only plan without unfolding work or moving the chat's history cursor. */
  async readPlanDetails(wanted: ConversationPlan, stillOpen: () => boolean): Promise<ConversationPlan | undefined> {
    const owner = this.sync, replay = new ConversationPlanReplay();
    const current = (): boolean => this.currentRead(owner) && stillOpen();
    let history = this.reducer.history, cursor = 0;
    while (current()) {
      const data = await this.repository.call(this.path('after_seq=' + cursor + '&lazy_images=1'));
      if (!current()) return undefined;
      const batch = this.batch(data);
      if (history && batch.history && history !== batch.history) return undefined;
      if (batch.history) history = batch.history;
      if (typeof batch.fromSeq === 'number' && batch.fromSeq !== cursor) return undefined;
      replay.accept(batch.items.filter((item: TranscriptItem) => item.seq > cursor));
      if (!batch.moreAfter) {
        if (batch.hasMore) return undefined;
        const plan = replay.view();
        if (!plan?.complete) return undefined;
        // An aggregate can reach the phone before its final items. Never label a stale list as complete.
        if (!wanted.sourceId && !samePlanSummary(wanted.done, wanted.total, wanted.current, plan.steps)) return undefined;
        return plan;
      }
      const last = batch.items[batch.items.length - 1];
      const next = batch.toSeq ?? last?.seq;
      if (typeof next !== 'number' || next <= cursor) return undefined;
      cursor = next;
    }
    return undefined;
  }
  private olderPage(before: number): OlderPage {
    if (this.bufferedOlder?.owner === this.sync && this.bufferedOlder.before === before) return this.bufferedOlder;
    const page: OlderPage = { owner:this.sync, before,
      request:this.repository.call(this.path('before_seq=' + before + '&turns=3&limit=160&fold_work=1&lazy_images=1')) };
    this.bufferedOlder = page;
    page.request.catch(() => { if (this.bufferedOlder === page) this.bufferedOlder = undefined; });
    return page;
  }
  /** Read the opening from the same folded page the timeline prefetches, without inserting rows into the list. */
  turnStartedBefore(before: number): number {
    if (!this.active || !this.historyKey || before <= 0 || before !== this.reducer.firstSeq || this.reducer.hasMore !== true) return 0;
    this.prefetchOlder(before);
    const page = this.bufferedOlder;
    if (!page || page.owner !== this.sync || page.before !== before) return 0;
    if (page.turnStartedAt === undefined) {
      page.turnStartedAt = 0;
      page.request.then((data: Record<string, Object>): void => {
        if (!this.currentRead(page.owner) || this.bufferedOlder !== page || this.reducer.firstSeq !== before ||
          Wire.text(data, 'history') !== this.historyKey) return;
        const items = this.batch(data).items;
        if (!items.length || items[items.length - 1].seq >= before) return;
        page.turnStartedAt = currentTurnStartedAt(transcriptExchanges(items));
        if (page.turnStartedAt > 0) this.notifyToolDisplay();
      }).catch(() => {});
    }
    return page.turnStartedAt;
  }
  prefetchOlder(before: number): void {
    if (!this.active || before <= 0 || this.warmedBefore === before || this.reducer.hasMore !== true) return;
    this.warmedBefore = before; this.olderPage(before);
  }
  async older(): Promise<void> {
    const owner = this.sync;
    if (this.mergingOlder && this.mergingOwner === owner) return this.mergingOlder;
    const operation = this.drive(owner.loadOlder());
    this.mergingOlder = operation; this.mergingOwner = owner;
    try { await operation; }
    finally { if (this.mergingOlder === operation) { this.mergingOlder = undefined; this.mergingOwner = undefined; } }
  }
  async unfold(id: string): Promise<void> { await this.drive(this.sync.openFold(id)); }
  private async drive(actions: readonly TranscriptAction[]): Promise<void> {
    const owner = this.sync;
    for (const action of actions) {
      if (!this.currentRead(owner)) return;
      if (action.kind === 'fetch_after') {
        if (this.fillRunning) continue;
        this.fillRunning = true;
        try {
          let next: number | undefined = action.afterSeq;
          while (next !== undefined && this.currentRead(owner)) {
            const data = await this.repository.call(this.path('after_seq=' + next + '&lazy_images=1'));
            if (!this.currentRead(owner)) return;
            const batch = this.batch(data);
            if (this.cursorWasReplaced(batch)) { await this.latest(); return; }
            const result = owner.after(batch);
            if (this.rewritingAnchoredHistory && result.gap === 'none' && result.actions.length === 0 && batch.fallback !== true) {
              this.markAuthoritativeAnchored();
            }
            this.emit(false);
            await this.drive(result.actions.filter((candidate) => candidate.kind !== 'fetch_after'));
            const following = result.actions.find((candidate) => candidate.kind === 'fetch_after');
            next = following?.kind === 'fetch_after' ? following.afterSeq : undefined;
          }
          if (this.currentRead(owner)) this.flush().catch((error: Error) => { if (this.active) this.failure(error); });
        } catch (error) {
          if (!this.currentRead(owner)) return;
          this.rewritingAnchoredHistory = false;
          owner.finishFill();
          if (error instanceof Error) throw error;
          throw new Error('failed');
        } finally { if (this.currentRead(owner)) this.fillRunning = false; }
      } else if (action.kind === 'subscribe') {
        if (!this.liveSubscription) continue;
        const payload: Record<string, Object> = Wire.payload(['type', 'machine_id', 'session_id'], ['subscribe', this.row.machine, this.row.session || this.row.id]);
        if (this._anchored && action.sinceSeq !== undefined) payload['since_seq'] = action.sinceSeq;
        this.repository.transport.send(JSON.stringify(payload));
      } else if (action.kind === 'fetch_latest') {
        await this.pendingFetches;
        if (this.currentRead(owner)) await this.latest();
      } else if (action.kind === 'fetch_older') {
        try {
          const page = this.olderPage(action.beforeSeq);
          const data = await page.request;
          if (!this.currentRead(owner)) return;
          if (this.bufferedOlder !== page || this.reducer.firstSeq !== action.beforeSeq) { owner.finishOlder(); return; }
          this.bufferedOlder = undefined;
          const batch = this.batch(data);
          if (this.cursorWasReplaced(batch)) { await this.latest(); return; }
          owner.older(batch.items, batch.hasMore === true); this.historyReady = Wire.has(data, 'has_more'); this.emit();
        } catch (error) {
          if (!this.currentRead(owner)) return;
          owner.finishOlder();
          throw error instanceof Error ? error : new Error('failed');
        }
      } else if (action.kind === 'fetch_range') {
        try {
          const data = await this.repository.call(this.path('from_seq=' + action.fromSeq + '&through_seq=' + action.throughSeq + '&lazy_images=1'));
          if (!this.currentRead(owner)) return;
          const batch = this.batch(data); await this.drive(owner.range(batch.items, Wire.bool(data, 'more'))); this.emit();
        } catch (error) {
          if (!this.currentRead(owner)) return;
          owner.cancelFold();
          throw error instanceof Error ? error : new Error('failed');
        }
      }
    }
  }
  private clearPersistTimer(): void {
    if (this.persistTimer !== -1) {
      clearTimeout(this.persistTimer);
      this.persistTimer = -1;
    }
  }
  private writeSnapshotPayload(payload: string, sequence: number): Promise<void> {
    if (sequence !== this.persistSequence) return Promise.resolve();
    if (payload === this.lastPersistedPayload) return Promise.resolve();
    this.lastPersistedPayload = '';
    this.lastPersistAt = Date.now();
    return this.local.put('transcript:' + this.key, payload).then(() => {
      if (sequence === this.persistSequence) this.lastPersistedPayload = payload;
    }, (error: Error) => {
      if (sequence === this.persistSequence) {
        this.persistDirty = true;
        this.cachedStamp = '';
        if (this.active) this.failure(error);
      }
    });
  }
  private persistSnapshot(): Promise<void> {
    this.clearPersistTimer();
    this.persistDirty = false;
    if (!this.liveSubscription) return Promise.resolve();
    const sequence = ++this.persistSequence;
    const snapshot = this.reducer.snapshot();
    const packer = TranscriptModel.snapshotPacker;
    let operation: Promise<void>;
    if (packer) {
      operation = packer(snapshot).then(
        (payload: string): Promise<void> => this.writeSnapshotPayload(payload, sequence),
        (): Promise<void> => this.writeSnapshotPayload(boundedTranscriptCache(snapshot), sequence)
      );
    } else {
      const payload = boundedTranscriptCache(snapshot);
      operation = this.writeSnapshotPayload(payload, sequence);
    }
    this.pendingPersist = operation;
    return operation;
  }
  private emit(immediate: boolean = true, allowUnanchoredPersist: boolean = false): void {
    if (!this.active) return;
    this.pendingItems = false;
    if (this.publishedVersion !== this.reducer.contentVersion) {
      this.publishedItems = this.reducer.items;
      this.publishedVersion = this.reducer.contentVersion;
    }
    if ((this.liveText || this.pacer.pendingText(this.deltaPacerKey()) !== undefined) && this.previewLanded()) this.clearPreview();
    this.publish(this.publishedItems, this.reducer.hasMore === true, this.historyReady);
    if (!this.liveSubscription) return; // The visible chat owns its cache and WebSocket subscription.
    if ((!this._anchored || this._partial) && !allowUnanchoredPersist) return; // Never persist unanchored or fallback views.
    // Serialize the snapshot only when what it would hold changed, and write it at most every throttle period.
    const stamp = JSON.stringify([this.publishedVersion, this.reducer.history, this.reducer.covered, this.reducer.hasMore, this.reducer.loadedOnce]);
    if (stamp === this.cachedStamp && !this.persistDirty) return;
    this.cachedStamp = stamp;
    this.persistDirty = true;
    const now = Date.now();
    const elapsed = this.lastPersistAt > 0 ? now - this.lastPersistAt : TranscriptModel.PERSIST_THROTTLE_MS;
    if (immediate || elapsed >= TranscriptModel.PERSIST_THROTTLE_MS) {
      this.persistSnapshot().catch(() => {});
      return;
    }
    if (this.persistTimer === -1) {
      const delay = Math.max(100, TranscriptModel.PERSIST_THROTTLE_MS - elapsed);
      this.persistTimer = setTimeout(() => {
        this.persistTimer = -1;
        if (this.active && this.persistDirty && this._anchored && !this._partial) this.persistSnapshot().catch(() => {});
      }, delay);
    }
  }
  flush(): Promise<void> {
    this.clearPersistTimer();
    if (!this.liveSubscription) return Promise.resolve();
    if (!this._anchored || this._partial) return this.pendingPersist;
    if (!this.persistDirty) return this.pendingPersist;
    return this.persistSnapshot();
  }
  close(): Promise<void> {
    if (!this.active) return this.pendingPersist;
    this.clearAutoRetryTimer();
    this._autoRetryPending = false;
    this._retrying = false;
    if (this.liveSubscription && this.pendingItems && this._anchored && !this._partial) this.persistDirty = true;
    const flushed = this.flush().catch(() => {});
    this.active = false; this.clearLive(); this.publishedItems = []; this.bufferedOlder = undefined;
    if (!this.liveSubscription) return flushed;
    try { this.repository.transport.send(JSON.stringify(Wire.payload(['type', 'machine_id', 'session_id'], ['unsubscribe', this.row.machine, this.row.session || this.row.id]))); } catch (_) {}
    return flushed;
  }
}
