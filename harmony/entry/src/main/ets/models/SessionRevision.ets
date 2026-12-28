import { util } from '@kit.ArkTS';
import {
  sessionRevisionCutItem,
  sessionRevisionEntry,
  sessionRevisionFingerprint,
  sessionRevisionHydrationMatches,
  sessionRevisionPrompts,
  sessionRevisionSnapshot,
  sessionRevisionTarget,
} from '../core/SessionRevision';
import type {
  SessionRevisionPrompt,
  SessionRevisionReason,
  SessionRevisionRestore,
  SessionRevisionTarget as RevisionTarget,
} from '../core/SessionRevision';
import {
  blockReasonToStringKey,
  countLaterTurns,
  currentEditBranches,
  matchesEditTail,
  evaluateRewindEligibility,
  editMessageFits,
  hydratedEditSource,
  InPlaceEditJournal,
  isTerminalClaudeSession,
  parseBranchGroup,
  parseBranchPayload,
  projectBranchView,
  resolveBranchStep,
  splitEditablePrefix,
  transcriptItemSourceKind,
} from '../core/RewindEdit';
import type {
  BranchGroupMeta,
  BranchPayload,
  BranchViewProjection,
  EditActionLabel,
  EditIntent,
  RewindCapabilities,
  RewindConfirmNotice,
  RewindEligibility,
  RewindEligibilityItem,
  RewindEligibilitySession,
  RewindTurnCounts,
  SelectedBranchRef,
  TailBranchSummary,
  ViewerRole,
} from '../core/RewindEdit';
import {
  buildRewindAnyPointBody,
  buildRewindPreviewBody,
  classifyRewindPointFailure,
  decodeRewindPreview,
  evaluateRewindPoint,
  rewindPointFailureToStringKey,
} from '../core/RewindPoints';
import type {
  RewindAnyPointOptions,
  RewindPointEligibility,
  RewindPointFailureKey,
  RewindPointPreview,
  RewindPointRequestBody,
} from '../core/RewindPoints';
import type { JsonObject, TranscriptItem } from '../core/Domain';
import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import { segment } from './HubRepository';
import { ResourceRow, Wire } from './Wire';
import { HttpFailure } from '../platform/HubTransport';

const FORK_PATH: string = '/fork';
const REWIND_PATH: string = '/rewind';
const MESSAGES_PATH: string = '/messages';
const TERMINAL_CLAUDE_EDIT_SETTLE_MS: number = 1500;
const REWIND_PREVIEW_TIMEOUT_MS: number = 30000;
const REWIND_EXECUTE_TIMEOUT_MS: number = 110000;
const TURN_PICKER_PAGE_TIMEOUT_MS: number = 30000;
const TURN_PICKER_TURNS_LIMIT: number = 20;
const MAX_CACHED_BRANCHES: number = 50;

export interface TurnPickerPage {
  readonly items: TranscriptItem[];
  readonly hasMore: boolean;
  readonly history: string;
}

export class RewindPointOutcome {
  state: string = 'failed';
  error: string = '';
  failureKey: RewindPointFailureKey | '' = '';
  prompt: string = '';
  restore: string = '';
  inputCleared: boolean = false;
  codeRestored: boolean = false;
  branchId: string = '';
  branchGroupId: string = '';
  history: string = '';
  capturedDraft: string = '';
  capturedDraftRevision: string = '';
  draftUnchanged: boolean = false;
  canFillDraft: boolean = false;
  prepared: boolean = false;
  posted: boolean = false;
}

function rewindPointBodyToRecord(body: RewindPointRequestBody): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['target_item_id'] = body.target_item_id;
  payload['restore'] = body.restore;
  if (body.reason !== undefined) payload['reason'] = body.reason;
  if (body.stop === true) payload['stop'] = true;
  if (body.expected_history !== undefined) payload['expected_history'] = body.expected_history;
  if (body.expected_boundary !== undefined) payload['expected_boundary'] = body.expected_boundary;
  return payload;
}

export class SessionRevisionOutcome {
  state: string = 'failed';
  error: string = '';
  prompt: string = '';
  restore: string = '';
  inputCleared: boolean = false;
  codeRestored: boolean = false;
  branchId: string = '';
  branchGroupId: string = '';
  history: string = '';
  capturedDraft: string = '';
  capturedDraftRevision: string = '';
  draftUnchanged: boolean = false;
  canFillDraft: boolean = false;
  prepared: boolean = false;
  posted: boolean = false;
}

function cloneRow(row: ResourceRow): ResourceRow {
  const copy = new ResourceRow(row.id, row.title, row.kind);
  copy.detail = row.detail;
  copy.state = row.state;
  copy.group = row.group;
  copy.manager = row.manager;
  copy.machine = row.machine;
  copy.session = row.session;
  copy.path = row.path;
  copy.raw = row.raw;
  return copy;
}

function isConversation(row: ResourceRow): boolean {
  return row.kind === 'conversation' || row.kind === 'session';
}

function sessionId(row: ResourceRow): string {
  return row.session || row.id;
}

function imageHasToolUse(item: TranscriptItem): boolean {
  return (item.tool_use_id !== undefined && item.tool_use_id !== null) ||
    (item.toolUseId !== undefined && item.toolUseId !== null);
}

function queuedItem(item: TranscriptItem): boolean {
  return item['queued'] === true;
}

function injectedItem(item: TranscriptItem): boolean {
  const value = item['injected'];
  return value === true || (value !== undefined && value !== null && typeof value === 'object');
}

function hasOwnQueuedEntries(data: Record<string, Object>): boolean {
  const raw = data['queued'];
  if (!Array.isArray(raw)) return false;
  const total = (raw as Object[]).length;
  if (total === 0) return false;
  const relayed = Wire.has(data, 'queued_relayed') ? Math.max(0, Math.floor(Wire.number(data, 'queued_relayed'))) : 0;
  return total > relayed;
}

function hasWaitingUndelivered(data: Record<string, Object>): boolean {
  return Wire.rows(data, 'undelivered').some((item: Record<string, Object>) => Wire.text(item, 'state') === 'waiting');
}

function defaultSettleDelay(ms: number): Promise<void> {
  return new Promise<void>((resolve: () => void) => {
    setTimeout(resolve, ms);
  });
}

function extractCapabilities(data: Record<string, Object>): RewindCapabilities | null {
  if (!Wire.has(data, 'capabilities')) return null;
  const raw = data['capabilities'];
  if (raw === null || raw === undefined || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const caps = Wire.record(raw);
  return {
    read: Wire.has(caps, 'read') ? Wire.bool(caps, 'read') : true,
    send: Wire.has(caps, 'send') ? Wire.bool(caps, 'send') : true,
    rewind: Wire.has(caps, 'rewind') ? Wire.bool(caps, 'rewind') : null,
    rewindCode: Wire.has(caps, 'rewind_code') ? Wire.bool(caps, 'rewind_code') : null,
    editInPlace: Wire.bool(caps, 'edit_in_place'),
    rewindAnyPoint: Wire.has(caps, 'rewind_any_point') ? Wire.bool(caps, 'rewind_any_point') : undefined,
  };
}

@ObservedV2
export class SessionRevision {
  @Trace forkState: string = 'idle';
  @Trace forkError: string = '';
  @Trace rewindState: string = 'idle';
  @Trace rewindError: string = '';
  @Trace rewindPointError: string = '';
  @Trace rewindPointFailureKey: RewindPointFailureKey | '' = '';

  // In-place edit state (#18238)
  @Trace editState: string = 'idle';
  @Trace editItemId: string = '';
  @Trace editText: string = '';
  @Trace editOriginalText: string = '';
  @Trace editOptimisticText: string = '';
  @Trace editError: string = '';
  @Trace editSourceState: string = 'ready';
  @Trace editCheckNeeded: boolean = false;
  @Trace editBranchChanged: boolean = false;
  @Trace editTurnsAfter: number = 0;
  @Trace editHiddenBackgroundTurns: number = 0;
  @Trace editConfirmNotice: string = '';
  @Trace editHasImages: boolean = false;

  // Read-only historical branch state (#18238)
  @Trace selectedBranchGroupId: string = '';
  @Trace selectedBranchId: string = '';
  @Trace branchLoading: boolean = false;
  @Trace branchError: string = '';
  @Trace branchRevision: number = 0;
  @Trace archivedNoticeCurrent: number = 0;
  @Trace archivedNoticeTotal: number = 0;

  private model: ClientModel | undefined;
  private row: ResourceRow | undefined;
  private repository: HubRepository | undefined;
  private ownerScope: string = '';
  private ownerTarget: string = '';
  private ownerGeneration: number = 0;
  private ownerRowKey: string = '';
  private ownerMachine: string = '';
  private ownerSession: string = '';
  private items: TranscriptItem[] = [];
  private itemIndexSnapshot: readonly TranscriptItem[] | undefined = undefined;
  private itemById: Map<string, TranscriptItem> = new Map<string, TranscriptItem>();
  private promptIndexSnapshot: readonly TranscriptItem[] | undefined = undefined;
  private promptByEntry: Map<string, SessionRevisionPrompt> = new Map<string, SessionRevisionPrompt>();
  private currentHistory: string = '';
  private currentTailBranches: TailBranchSummary[] = [];
  private visible: boolean = false;
  private epoch: number = 0;
  private forkInFlight: boolean = false;
  private rewindInFlight: boolean = false;

  // In-place edit internal latch & idempotency state
  private editEpoch: number = 0;
  private editSourcePrefix: string = '';
  private editFingerprint: string = '';
  private editExpectedHistory: string = '';
  private editBaseSnapshot: readonly TranscriptItem[] = [];
  private editBaseCutItemId: string = '';
  private editReceiptBranch: string = '';
  private replacementAnchor?: string;
  private snapshotVersion: number = -1;
  private resultRevision: number = 0;
  private editJournal: InPlaceEditJournal | undefined;
  private editRestoring: boolean = false;
  private retainedDraft?: EditIntent;
  private editDraftVersion: string = '';
  private editGroupId: string = '';
  private editIsTerminalClaude: boolean = false;

  // Lazy-loaded historical branch cache (bounded to MAX_CACHED_BRANCHES)
  private branchPayloads: Map<string, BranchPayload> = new Map();
  private branchFetchEpoch: number = 0;
  private branchRead?: Promise<boolean>;
  private branchDetails?: BranchPayload;
  private lastBranchDetails: boolean = false;
  private lastBranchGroupId: string = '';
  private lastBranchId: string = '';

  // Injectable delay for terminal Claude settle wait so unit tests run synchronously without sleeping.
  private settleDelay: (ms: number) => Promise<void> = defaultSettleDelay;

  setSettleDelayForTests(fn: (ms: number) => Promise<void>): void {
    this.settleDelay = fn;
  }

  /** Restore only local replacement state. Opening never starts network reads, rewinds or sends. */
  open(
    model: ClientModel,
    row: ResourceRow,
    items: readonly TranscriptItem[],
    visible: boolean = true,
    history: string = '',
    tailBranches: readonly TailBranchSummary[] = [],
  ): void {
    this.hide();
    this.epoch++;
    this.model = model;
    this.row = cloneRow(row);
    this.ownerScope = model.scope();
    this.ownerTarget = model.target(row);
    this.ownerGeneration = model.connectionGeneration();
    this.ownerRowKey = row.key();
    this.ownerMachine = row.machine;
    this.ownerSession = sessionId(row);
    this.items = sessionRevisionSnapshot(items);
    this.itemIndexSnapshot = undefined;
    this.itemById.clear();
    this.promptIndexSnapshot = undefined;
    this.promptByEntry.clear();
    this.currentHistory = history;
    this.currentTailBranches = currentEditBranches(this.items, tailBranches.slice());
    this.snapshotVersion = model.transcriptVersion ?? -1;
    this.visible = visible;
    try { this.repository = model.repo(); } catch (_) { this.repository = undefined; }
    this.forkState = 'idle';
    this.forkError = '';
    this.rewindState = 'idle';
    this.rewindError = '';
    this.rewindPointError = '';
    this.rewindPointFailureKey = '';
    this.forkInFlight = false;
    this.rewindInFlight = false;
    this.resetEditState();
    this.resetBranchState();
    if (this.isCurrent() && (!model.viewerRole || model.viewerRole === 'full') && typeof model.captureView === 'function') {
      const key = 'inline-edit:' + JSON.stringify([this.ownerTarget, row.manager, this.ownerMachine, this.ownerSession]);
      const lease = model.captureView(key);
      if (!lease.compareAndWrite) { this.rewindError = 'cache_unavailable'; return; }
      const journal = new InPlaceEditJournal({
        storageOwner: lease.storageOwner, storageKey: lease.storageKey, epoch: lease.epoch, valid: lease.valid, read: lease.read,
        compareAndWrite: lease.compareAndWrite, clearIfUnchanged: lease.clearIfUnchanged
      }, this.ownerTarget);
      this.editJournal = journal;
      this.editRestoring = true;
      void this.restoreEdit(journal, this.epoch);
    }
  }

  /** Replace the retained raw transcript snapshot. Rendered message strings are never accepted here. */
  updateItems(
    items: readonly TranscriptItem[],
    history?: string,
    tailBranches?: readonly TailBranchSummary[],
  ): void {
    if (!this.visible) return;
    if (history && this.currentHistory && history !== this.currentHistory) {
      this.resetBranchState();
      this.currentTailBranches = [];
    }
    this.items = sessionRevisionSnapshot(items);
    this.itemIndexSnapshot = undefined;
    this.itemById.clear();
    this.promptIndexSnapshot = undefined;
    this.promptByEntry.clear();
    if (history !== undefined) this.currentHistory = history;
    this.currentTailBranches = currentEditBranches(this.items, tailBranches?.slice() ?? this.currentTailBranches);
    this.snapshotVersion = this.model?.transcriptVersion ?? -1;
    if (this.retainedDraft && !this.editFingerprint) {
      if (this.canEditInPlace(this.retainedDraft.itemId)) {
        this.resumeEdit(this.retainedDraft);
      } else if (this.transcriptLoaded()) {
        this.markEditSourceUnavailable(this.retainedDraft.itemId);
      }
    }
    if (this.editState === 'editing' && this.editItemId) {
      const currentFingerprint = sessionRevisionFingerprint(this.items, this.editItemId, undefined, '', this.currentHistory);
      const historyChanged = this.editExpectedHistory.length > 0 && this.currentHistory.length > 0 &&
        this.currentHistory !== this.editExpectedHistory;
      if (!this.findItemById(this.editItemId) && this.transcriptLoaded()) {
        this.markEditSourceUnavailable(this.editItemId);
      } else if (currentFingerprint !== this.editFingerprint || historyChanged) {
        this.editBranchChanged = true;
      }
    }
    this.branchRevision++;
  }

  /** Revoke pending admissions and release the snapshot. No automatic work is stopped or started. */
  hide(): void {
    this.visible = false;
    this.epoch++;
    this.items = [];
    this.itemIndexSnapshot = undefined;
    this.itemById.clear();
    this.promptIndexSnapshot = undefined;
    this.promptByEntry.clear();
    this.currentHistory = '';
    this.currentTailBranches = [];
    this.model = undefined;
    this.row = undefined;
    this.repository = undefined;
    this.ownerScope = '';
    this.ownerTarget = '';
    this.ownerGeneration = 0;
    this.ownerRowKey = '';
    this.ownerMachine = '';
    this.ownerSession = '';
    this.rewindPointError = '';
    this.rewindPointFailureKey = '';
    const prevJournal = this.editJournal;
    this.editJournal = undefined;
    if (prevJournal?.hasUnsavedDraft()) void prevJournal.healFailed().catch((): void => {});
    this.editRestoring = false;
    this.resetEditState();
    this.resetBranchState();
  }

  private resetEditState(): void {
    this.editEpoch++;
    this.retainedDraft = undefined;
    this.editDraftVersion = '';
    this.editSourceState = 'ready';
    this.editState = 'idle';
    this.editItemId = '';
    this.editText = '';
    this.editOriginalText = '';
    this.editOptimisticText = '';
    this.editError = '';
    this.editBranchChanged = false;
    this.editTurnsAfter = 0;
    this.editHiddenBackgroundTurns = 0;
    this.editConfirmNotice = '';
    this.editSourcePrefix = '';
    this.editFingerprint = '';
    this.editExpectedHistory = '';
    this.editBaseSnapshot = [];
    this.editBaseCutItemId = '';
    this.editReceiptBranch = '';
    this.replacementAnchor = undefined;
    this.editHasImages = false;
    this.editCheckNeeded = false;
    this.editGroupId = '';
    this.editIsTerminalClaude = false;
  }

  private resetBranchState(): void {
    this.returnToCurrentBranch();
    this.branchPayloads.clear();
  }

  isCurrent(): boolean {
    return this.currentOwner(this.epoch);
  }

  currentEpoch(): number {
    return this.epoch;
  }

  history(): string {
    return this.currentHistory;
  }

  deliveryKey(): string {
    return JSON.stringify([this.epoch, this.editEpoch, this.resultRevision, this.currentHistory, this.model?.transcriptVersion,
      this.transcriptAnchored(), this.editState, this.editSourceState, this.editItemId, this.editCheckNeeded]);
  }

  /** Only the confirmed replacement segment may borrow the edited prompt's retry row. */
  ownsReplacement(target: string, history: string): boolean {
    const hasHistory = !!history || (this.row?.kind === 'session' && !this.editExpectedHistory);
    return hasHistory && this.currentOwner(this.epoch) && target === this.ownerTarget &&
      this.currentHistory === history && this.replacementCurrent(this.editExpectedHistory, this.editGroupId,
        this.editReceiptBranch, this.replacementAnchor);
  }

  private transcriptLoaded(): boolean {
    if (this.model?.chatHistoryLoading === true) return false;
    return this.model?.transcriptHistoryReady === true || this.items.length > 0 || this.currentHistory.length > 0;
  }

  private transcriptAnchored(): boolean {
    const model = this.model;
    if (!model) return false;
    if (model.chatHistoryLoading === true || model.itemsPartial === true) return false;
    if (model.transcriptHistoryReady === false || model.itemsAnchored === false) return false;
    if (model.transcriptHistoryReady === undefined && model.itemsAnchored === undefined) {
      return this.items.length > 0 || this.currentHistory.length > 0;
    }
    return true;
  }

  private markEditSourceUnavailable(itemId: string): void {
    const nextError = this.rewindBlock(itemId) || 'session_revision_target_changed';
    if (this.editSourceState !== 'failed' || this.editError !== nextError || !this.editBranchChanged) {
      this.resultRevision++;
    }
    this.editSourceState = 'failed';
    this.editBranchChanged = true;
    this.editError = nextError;
  }

  private replacementCurrent(history: string, group: string, branch: string, anchor?: string,
    admittedSnapshot?: readonly TranscriptItem[]): boolean {
    if ((this.model?.transcriptVersion ?? -1) !== this.snapshotVersion) return false;
    const model = this.model;
    if (model?.chatHistoryLoading === true || model?.itemsPartial === true) return false;
    const liveAdmitted = admittedSnapshot !== undefined && this.items === admittedSnapshot;
    if (!liveAdmitted && !this.transcriptAnchored()) return false;
    if (history && history !== this.currentHistory) return this.matchesRewoundTail(history, group, branch);
    // Phase one may complete before its new transcript arrives. Only the
    // original attempt may rely on that exact, still-mounted source snapshot.
    return anchor === undefined || liveAdmitted || matchesEditTail(this.items, anchor);
  }

  private beforeEdit(itemId: string): string | undefined {
    let index = this.items.findIndex((item: TranscriptItem): boolean => item.id === itemId);
    if (index < 0) return undefined;
    const entry = sessionRevisionEntry(itemId);
    while (index > 0 && entry && sessionRevisionEntry(this.items[index - 1].id) === entry) index--;
    return index > 0 ? this.items[index - 1].id : '';
  }

  // A node returns its physical span. The manager publishes a logical history.
  // Only the same active-tail branch and group can bridge those two namespaces.
  private matchesRewoundTail(history: string, group: string, branch: string): boolean {
    return this.row?.kind === 'conversation' && !!history && !history.startsWith('logical:') &&
      this.currentHistory.startsWith('logical:') && !!group && !!branch &&
      this.currentTailBranches.some((tail: TailBranchSummary): boolean =>
        tail.kind === 'edit' && tail.group_id === group && tail.branch_id === branch);
  }

  tailBranches(): readonly TailBranchSummary[] {
    return this.currentTailBranches.slice();
  }

  /** The native confirmation can retain this value and pass it back to fork/rewind. */
  fingerprint(itemId: string): string {
    if (!this.isCurrent()) return '';
    const selected = this.findItemById(itemId);
    if (!selected) return '';
    return sessionRevisionFingerprint(this.items, itemId, undefined, '', this.currentHistory, selected);
  }

  /** Evaluates the shared cross-platform edit/rewind eligibility contract for one item. */
  eligibility(itemId: string): RewindEligibility {
    const empty: RewindEligibility = {
      showEditAction: false,
      actionLabel: 'none',
      canEditInPlace: false,
      canRewind: false,
      canRewindCode: false,
      blockReason: 'unsupported',
      confirmNotice: null,
    };
    if (!this.currentOwner(this.epoch)) return empty;
    const model = this.model;
    const row = model?.selected;
    if (!model || !row || !isConversation(row)) return empty;
    const item = this.findItemById(itemId);
    if (!item) {
      return {
        showEditAction: false,
        actionLabel: 'none',
        canEditInPlace: false,
        canRewind: false,
        canRewindCode: false,
        blockReason: 'non_user_item',
        confirmNotice: null,
      };
    }
    const entry = sessionRevisionEntry(itemId);
    if (entry === undefined || (item.kind === 'image' && imageHasToolUse(item))) {
      return {
        showEditAction: false,
        actionLabel: 'none',
        canEditInPlace: false,
        canRewind: false,
        canRewindCode: false,
        blockReason: 'non_user_item',
        confirmNotice: null,
      };
    }
    const session = this.buildEligibilitySession(model, row);
    const candidateItem = this.buildEligibilityItem(item);
    const viewerRole: ViewerRole = model.viewerRole || 'full';
    return evaluateRewindEligibility(viewerRole, session, candidateItem);
  }

  /** Fork support is authoritative only when this row explicitly carries can_fork=true. */
  canFork(itemId?: string): boolean {
    if (this.forkGate(itemId, true) !== '') return false;
    return true;
  }

  /** Returns a stable reason key when rewind is unavailable, or an empty string when it can be confirmed. */
  rewindBlock(itemId: string): string {
    return this.rewindGate(itemId, true);
  }

  canRewind(itemId: string): boolean {
    return this.rewindBlock(itemId) === '';
  }

  canRewindCode(itemId: string): boolean {
    return this.canRewind(itemId) && this.eligibility(itemId).canRewindCode;
  }

  canEditInPlace(itemId: string): boolean {
    return this.rewindBlock(itemId) === '' && this.eligibility(itemId).canEditInPlace;
  }

  editActionLabel(itemId: string): EditActionLabel {
    return this.eligibility(itemId).actionLabel;
  }

  confirmNotice(itemId: string): RewindConfirmNotice | null {
    return this.eligibility(itemId).confirmNotice;
  }

  laterTurnCounts(itemId: string): RewindTurnCounts {
    return countLaterTurns(this.items, itemId, sessionRevisionEntry);
  }

  /** Evaluates the shared rewind-any-point rule for a loaded or turn-picker item. */
  rewindPointEligibility(itemId: string, pickerItem?: TranscriptItem): RewindPointEligibility {
    const refused: RewindPointEligibility = {
      canRewind: false,
      needsStop: false,
      blockReason: 'unsupported',
      alternative: null,
      restoresText: false,
    };
    if (!this.currentOwner(this.epoch)) return refused;
    const model = this.model;
    const row = model?.selected;
    if (!model || !row || !isConversation(row)) return refused;
    const item = pickerItem ?? this.findItemById(itemId);
    if (!item) {
      return {
        canRewind: false,
        needsStop: false,
        blockReason: 'not_yours',
        alternative: null,
        restoresText: false,
      };
    }
    const session = this.buildEligibilitySession(model, row);
    const candidateItem = this.buildEligibilityItem(item);
    const viewerRole: ViewerRole = model.viewerRole || 'full';
    const canFork = Wire.bool(row.data(), 'can_fork') === true;
    return evaluateRewindPoint(viewerRole, session, candidateItem, canFork);
  }

  /**
   * Dry-run preview for rewinding to any point (`POST .../rewind` with `restore: "preview"`).
   * Uses `requestDirect` so the read-only preview never enters the offline mutation journal.
   */
  async previewRewindPoint(targetItemId: string): Promise<RewindPointPreview | undefined> {
    const epoch = this.epoch;
    if (!this.currentOwner(epoch)) {
      return undefined;
    }
    const model = this.model, row = model?.selected, repo = this.repository;
    if (!model || !row || !repo || !isConversation(row)) {
      this.rewindPointError = 'session_revision_unsupported';
      this.rewindPointFailureKey = 'unsupported';
      return undefined;
    }
    if (!targetItemId) {
      this.rewindPointError = 'session_revision_target_invalid';
      this.rewindPointFailureKey = 'failed';
      return undefined;
    }
    this.rewindPointError = '';
    this.rewindPointFailureKey = '';
    const body = rewindPointBodyToRecord(buildRewindPreviewBody(targetItemId));
    try {
      const raw = await repo.requestDirect(this.path(REWIND_PATH), 'POST', body, REWIND_PREVIEW_TIMEOUT_MS);
      if (!this.currentOwner(epoch)) return undefined;
      const preview = decodeRewindPreview(raw);
      if (!preview) {
        this.rewindPointFailureKey = 'failed';
        this.rewindPointError = 'session_revision_failed';
        return undefined;
      }
      return preview;
    } catch (error) {
      if (!this.currentOwner(epoch)) return undefined;
      if (error instanceof HttpFailure) {
        const key = classifyRewindPointFailure(error.status, error.code, error.fields);
        this.rewindPointFailureKey = key;
        this.rewindPointError = rewindPointFailureToStringKey(key);
      } else {
        const msg = error instanceof Error ? error.message : '';
        const key: RewindPointFailureKey = msg.includes('timeout') ? 'timeout' : 'failed';
        this.rewindPointFailureKey = key;
        this.rewindPointError = rewindPointFailureToStringKey(key);
      }
      return undefined;
    }
  }

  /**
   * Rewinds the conversation to before an exact item id (`capabilities.rewind_any_point`, #41768).
   * Uses a 110s timeout because stopping a running turn and waiting for exit can take longer.
   */
  async rewindToPoint(
    targetItemId: string,
    opts?: RewindAnyPointOptions,
    operationId: string = '',
  ): Promise<RewindPointOutcome> {
    const outcome = new RewindPointOutcome();
    const epoch = this.epoch;
    if (!this.currentOwner(epoch)) {
      outcome.state = 'failed';
      outcome.error = 'request_updated';
      outcome.failureKey = '';
      return outcome;
    }
    const model = this.model, row = this.row, repo = this.repository;
    if (this.editRestoring || this.editState !== 'idle' || this.rewindInFlight || this.rewindState === 'pending' || this.rewindState === 'unknown' ||
      (model && model.operationBlocked(this.path(REWIND_PATH)))) {
      // Preserve any unresolved pending/unknown/rewinding/edit latch without overwriting rewindState with failed.
      outcome.state = this.rewindState === 'unknown' ? 'unknown' : 'pending';
      outcome.error = 'pending_action';
      outcome.failureKey = '';
      return outcome;
    }
    if (!targetItemId) {
      outcome.error = 'session_revision_target_invalid';
      outcome.failureKey = 'failed';
      this.setRewindPointState(epoch, 'failed', outcome.error, outcome.failureKey);
      return outcome;
    }
    const existingItem = this.items.find((candidate: TranscriptItem) => candidate.id === targetItemId);
    const gate = this.rewindAnyPointSessionGate(true, existingItem);
    if (gate === 'pending_action') {
      outcome.state = this.rewindState === 'unknown' ? 'unknown' : 'pending';
      outcome.error = 'pending_action';
      outcome.failureKey = '';
      return outcome;
    }
    if (gate !== '') {
      outcome.error = gate;
      if (gate === 'session_revision_before_compact') outcome.failureKey = 'before_compact';
      else if (gate === 'session_revision_retired_segment') outcome.failureKey = 'retired_segment';
      else if (gate === 'session_revision_unsupported') outcome.failureKey = 'unsupported';
      this.setRewindPointState(epoch, 'failed', gate, outcome.failureKey);
      return outcome;
    }
    if (!model || !row || !repo) {
      outcome.error = 'offline';
      this.setRewindPointState(epoch, 'failed', outcome.error, '');
      return outcome;
    }
    const path = this.path(REWIND_PATH);
    outcome.capturedDraft = model.draft;
    outcome.capturedDraftRevision = model.draftRevision;
    const body = rewindPointBodyToRecord(buildRewindAnyPointBody(targetItemId, opts));
    let posted = false;
    this.rewindInFlight = true;
    this.rewindState = 'rewinding';
    this.rewindError = '';
    this.rewindPointError = '';
    this.rewindPointFailureKey = '';
    try {
      posted = true;
      const result = await repo.call(
        path,
        'POST',
        body,
        operationId || util.generateRandomUUID(),
        (): boolean =>
          this.currentOwner(epoch) &&
          this.model === model &&
          this.row?.key() === row.key() &&
          this.repository === repo &&
          !this.editRestoring &&
          this.editState === 'idle' &&
          this.rewindAnyPointSessionGate(false) === '',
        false,
        undefined,
        false,
        undefined,
        undefined,
        REWIND_EXECUTE_TIMEOUT_MS,
      );
      if (!this.currentOwner(epoch) || this.model !== model || this.row?.key() !== row.key() || this.repository !== repo) {
        outcome.state = 'failed';
        outcome.error = 'request_updated';
        outcome.failureKey = '';
        outcome.prompt = '';
        outcome.inputCleared = false;
        outcome.draftUnchanged = false;
        outcome.canFillDraft = false;
        return outcome;
      }
      outcome.prompt = Wire.text(result, 'prompt');
      outcome.restore = Wire.text(result, 'restore', 'conversation');
      outcome.inputCleared = Wire.bool(result, 'input_cleared');
      outcome.codeRestored = Wire.bool(result, 'code_restored');
      outcome.branchId = Wire.text(result, 'branch_id');
      outcome.branchGroupId = Wire.text(result, 'branch_group_id');
      outcome.history = Wire.text(result, 'history');
      outcome.state = 'done';
      outcome.draftUnchanged =
        model.draft === outcome.capturedDraft &&
        model.draftRevision === outcome.capturedDraftRevision;
      outcome.canFillDraft = outcome.inputCleared && outcome.capturedDraft.trim().length === 0 && outcome.draftUnchanged;
      this.setRewindPointState(epoch, 'done', '', '');
      return outcome;
    } catch (error) {
      if (error instanceof HttpFailure) {
        if (error.resultPending) {
          outcome.state = 'pending';
          outcome.error = 'pending';
        } else if (error.resultUnknown) {
          outcome.state = 'unknown';
          outcome.error = 'result_unknown';
        } else {
          const key = classifyRewindPointFailure(error.status, error.code, error.fields);
          outcome.state = 'failed';
          outcome.failureKey = key;
          outcome.error = rewindPointFailureToStringKey(key);
        }
      } else {
        const msg = error instanceof Error ? error.message : '';
        outcome.state = posted ? 'unknown' : 'failed';
        if (['offline', 'pending_action', 'request_updated', 'permission_denied', 'storage_unavailable'].includes(msg)) {
          outcome.error = msg;
          outcome.failureKey = '';
        } else {
          const key: RewindPointFailureKey = msg.includes('timeout') ? 'timeout' : 'failed';
          outcome.failureKey = key;
          outcome.error = rewindPointFailureToStringKey(key);
        }
      }
      this.setRewindPointState(epoch, outcome.state, outcome.error, outcome.failureKey);
      return outcome;
    } finally {
      if (this.epoch === epoch) this.rewindInFlight = false;
    }
  }

  /**
   * Loads one page of turns for the rewind picker (`GET .../items?turns=20&lazy_images=1&fold_work=1[&before_seq=N]`).
   */
  async loadTurnPickerPage(beforeSeq?: number): Promise<TurnPickerPage | undefined> {
    const epoch = this.epoch;
    if (!this.currentOwner(epoch)) {
      return undefined;
    }
    const model = this.model, row = model?.selected, repo = this.repository;
    if (!model || !row || !repo || !isConversation(row)) {
      this.rewindPointError = 'session_revision_unsupported';
      return undefined;
    }
    let query = '?turns=' + String(TURN_PICKER_TURNS_LIMIT) + '&lazy_images=1&fold_work=1';
    if (beforeSeq !== undefined && Number.isFinite(beforeSeq) && beforeSeq >= 0) {
      query += '&before_seq=' + String(Math.floor(beforeSeq));
    }
    const itemsPath = this.path('/items' + query);
    try {
      const raw = await repo.call(
        itemsPath,
        'GET',
        {},
        '',
        (): boolean => this.currentOwner(epoch),
        false,
        undefined,
        false,
        undefined,
        undefined,
        TURN_PICKER_PAGE_TIMEOUT_MS,
      );
      if (!this.currentOwner(epoch)) return undefined;
      const rawItems = raw['items'];
      const items: TranscriptItem[] = [];
      if (Array.isArray(rawItems)) {
        for (const candidate of rawItems as Object[]) {
          if (candidate !== null && candidate !== undefined && typeof candidate === 'object' && !Array.isArray(candidate)) {
            items.push(candidate as TranscriptItem);
          }
        }
      }
      return {
        items: sessionRevisionSnapshot(items),
        hasMore: Wire.bool(raw, 'has_more'),
        history: Wire.text(raw, 'history'),
      };
    } catch (error) {
      if (this.currentOwner(epoch)) {
        this.rewindPointError = this.errorKey(error as Error, false);
      }
      return undefined;
    }
  }

  /** Create an offline branch from a transcript reply after native confirmation. */
  async fork(itemId: string, expectedFingerprint: string): Promise<ResourceRow | undefined> {
    const gate = this.forkGate(itemId, true);
    if (gate !== '') { this.forkState = 'failed'; this.forkError = gate; return undefined; }
    if (!expectedFingerprint || this.fingerprint(itemId) !== expectedFingerprint) {
      this.forkState = 'failed'; this.forkError = 'session_revision_target_changed'; return undefined;
    }
    if (this.forkInFlight) return undefined;
    const model = this.model, row = this.row, repo = this.repository, epoch = this.epoch;
    if (!model || !row || !repo) { this.forkState = 'failed'; this.forkError = 'offline'; return undefined; }
    const sourceSession = this.ownerSession;
    const path = this.path(FORK_PATH);
    if (model.operationBlocked(path)) { this.forkState = 'pending'; this.forkError = 'pending_action'; return undefined; }
    const fingerprint = expectedFingerprint;
    const op = util.generateRandomUUID();
    this.forkInFlight = true; this.forkState = 'branching'; this.forkError = '';
    try {
      const result = await repo.call(path, 'POST', Wire.payload(['at_item_id'], [itemId]), op,
        (): boolean => this.forkAdmitted(model, row, repo, epoch, itemId, fingerprint));
      const forkedSession = Wire.text(result, 'session_id');
      if (!forkedSession || forkedSession === sourceSession) {
        if (this.epoch === epoch) { this.forkState = 'unknown'; this.forkError = 'result_unknown'; }
        return undefined;
      }
      if (this.epoch === epoch) { this.forkState = 'done'; this.forkError = ''; }
      return this.forkedRow(row, forkedSession);
    } catch (error) {
      const key = this.errorKey(error as Error, false);
      if (this.epoch === epoch) {
        this.forkError = key;
        this.forkState = error instanceof HttpFailure && error.resultPending ? 'pending' :
          error instanceof HttpFailure && error.resultUnknown ? 'unknown' : 'failed';
      }
      return undefined;
    } finally { if (this.epoch === epoch) this.forkInFlight = false; }
  }

  /** Rewind one user message after confirmation or as phase 1 of an in-place edit. */
  async rewind(
    itemId: string,
    restore: SessionRevisionRestore,
    expectedFingerprint: string,
    reason: SessionRevisionReason = 'rewind',
    operationId: string = '',
    admitBeforePost?: () => boolean,
    preparePost?: (admit: () => boolean) => Promise<void>,
  ): Promise<SessionRevisionOutcome> {
    const outcome = new SessionRevisionOutcome();
    outcome.restore = restore;
    outcome.capturedDraft = this.model?.draft || '';
    outcome.capturedDraftRevision = this.model?.draftRevision || '';
    if (reason !== 'edit' && (this.editRestoring || this.editState !== 'idle')) {
      outcome.error = 'pending_action'; return outcome;
    }
    const gate = this.rewindGate(itemId, true);
    if (gate !== '') { outcome.error = gate; this.rewindState = 'failed'; this.rewindError = gate; return outcome; }
    if (restore !== 'conversation' && restore !== 'code_and_conversation') {
      outcome.error = 'unsupported'; this.rewindState = 'failed'; this.rewindError = outcome.error; return outcome;
    }
    const elig = this.eligibility(itemId);
    if (restore === 'code_and_conversation' && !elig.canRewindCode) {
      outcome.error = 'session_revision_unsupported'; this.rewindState = 'failed'; this.rewindError = outcome.error; return outcome;
    }
    if (!expectedFingerprint || this.fingerprint(itemId) !== expectedFingerprint) {
      outcome.error = 'session_revision_target_changed'; this.rewindState = 'failed'; this.rewindError = outcome.error; return outcome;
    }
    if (this.rewindInFlight) {
      outcome.error = 'pending_action'; this.rewindState = 'pending'; this.rewindError = outcome.error; return outcome;
    }
    const model = this.model, row = this.row, repo = this.repository, epoch = this.epoch;
    if (!model || !row || !repo) {
      outcome.error = 'offline'; this.rewindState = 'failed'; this.rewindError = outcome.error; return outcome;
    }
    const path = this.path(REWIND_PATH);
    if (model.operationBlocked(path)) {
      outcome.error = 'pending_action'; this.rewindState = 'pending'; this.rewindError = outcome.error; return outcome;
    }
    const fingerprint = expectedFingerprint;
    const snapshot = sessionRevisionSnapshot(this.items);
    const snapshotHistory = this.currentHistory;
    const sessionMeta = this.buildEligibilitySession(model, model.selected);
    const allowEmptyText = sessionMeta.capabilities?.editInPlace === true;
    let target: RevisionTarget | undefined = sessionRevisionTarget(snapshot, itemId, undefined, allowEmptyText);
    let hydratedItemId: string = '';
    let hydratedText: string | undefined = undefined;
    if (!target) {
      outcome.error = 'session_revision_no_text'; this.rewindState = 'failed'; this.rewindError = outcome.error; return outcome;
    }
    let posted = false;
    let prepareError: Error | undefined;
    this.rewindInFlight = true; this.rewindState = 'rewinding'; this.rewindError = '';
    try {
      const stillAdmittedBeforeHydration = (): boolean =>
        this.rewindAdmitted(model, row, repo, epoch, itemId, fingerprint) &&
        (!admitBeforePost || admitBeforePost());
      if (target.cutItemId) {
        hydratedItemId = target.cutItemId;
        const fullPath = this.path('/items/' + segment(hydratedItemId) + '/full');
        const full = await repo.call(fullPath, 'GET', {}, '', stillAdmittedBeforeHydration);
        hydratedText = Wire.text(full, 'text');
        if (reason === 'edit' && (hydratedText !== this.editSourcePrefix + this.editOriginalText ||
          Wire.text(full, 'id', hydratedItemId) !== hydratedItemId || Wire.number(full, 'full_size') > 0)) {
          outcome.error = 'session_revision_target_changed'; this.setRewindState(epoch, 'failed', outcome.error); return outcome;
        }
        if (!this.rewindHydratedAdmitted(model, row, repo, epoch, snapshot, snapshotHistory, itemId, hydratedText, hydratedItemId)) {
          outcome.error = 'session_revision_target_changed'; this.setRewindState(epoch, 'failed', outcome.error); return outcome;
        }
        target = sessionRevisionTarget(snapshot, itemId, hydratedText, allowEmptyText);
        if (!target) {
          outcome.error = 'session_revision_no_text'; this.setRewindState(epoch, 'failed', outcome.error); return outcome;
        }
      }
      const rewindStillAdmitted = (): boolean => hydratedText === undefined
        ? this.rewindAdmitted(model, row, repo, epoch, itemId, fingerprint)
        : this.rewindHydratedAdmitted(model, row, repo, epoch, snapshot, snapshotHistory, itemId, hydratedText, hydratedItemId);
      if (!rewindStillAdmitted()) {
        outcome.error = 'session_revision_target_changed'; this.setRewindState(epoch, 'failed', outcome.error); return outcome;
      }
      if (admitBeforePost && !admitBeforePost()) {
        outcome.error = this.rewindBlock(itemId) || 'request_updated'; this.setRewindState(epoch, 'failed', outcome.error); return outcome;
      }
      const body: Record<string, Object> = Wire.payload(
        ['prompt', 'occurrence', 'prompts_after', 'restore', 'target_item_id', 'reason'],
        [target.prompt, target.occurrence, target.promptsAfter, restore, itemId, reason],
      );
      if (snapshotHistory) body['expected_history'] = snapshotHistory;
      const runPrepare = async (): Promise<boolean> => {
        if (!preparePost) return true;
        if (!rewindStillAdmitted() || (admitBeforePost && !admitBeforePost())) return false;
        try {
          await preparePost((): boolean => rewindStillAdmitted() && (!admitBeforePost || admitBeforePost()));
          outcome.prepared = true;
          return true;
        } catch (error) {
          prepareError = error as Error;
          return false;
        }
      };
      const admitPost = (): boolean => {
        const ok = rewindStillAdmitted() && (!admitBeforePost || admitBeforePost());
        if (ok) {
          posted = true;
          outcome.posted = true;
        }
        return ok;
      };
      let result: Record<string, Object>;
      if (preparePost && repo.mutations) {
        result = await repo.call(
          path, 'POST', body, operationId || util.generateRandomUUID(),
          admitPost, false, undefined, false, undefined, undefined, undefined,
          async (_recordId: string): Promise<boolean> => runPrepare()
        );
      } else {
        if (preparePost) {
          const ok = await runPrepare();
          if (!ok) {
            outcome.error = prepareError
              ? (prepareError.message === 'request_updated' ? 'request_updated' : 'cache_unavailable')
              : (!rewindStillAdmitted() ? 'session_revision_target_changed' : (this.rewindBlock(itemId) || 'request_updated'));
            this.setRewindState(epoch, 'failed', outcome.error);
            return outcome;
          }
          if (!rewindStillAdmitted()) {
            outcome.error = 'session_revision_target_changed';
            this.setRewindState(epoch, 'failed', outcome.error);
            return outcome;
          }
          if (admitBeforePost && !admitBeforePost()) {
            outcome.error = this.rewindBlock(itemId) || 'request_updated';
            this.setRewindState(epoch, 'failed', outcome.error);
            return outcome;
          }
        }
        result = await repo.call(path, 'POST', body, operationId || util.generateRandomUUID(), admitPost);
      }
      posted = true;
      outcome.posted = true;
      outcome.prompt = Wire.text(result, 'prompt', target.prompt) || target.prompt;
      outcome.restore = Wire.text(result, 'restore', restore);
      outcome.inputCleared = Wire.bool(result, 'input_cleared');
      outcome.codeRestored = Wire.bool(result, 'code_restored');
      outcome.branchId = Wire.text(result, 'branch_id');
      outcome.branchGroupId = Wire.text(result, 'branch_group_id');
      outcome.history = Wire.text(result, 'history');
      outcome.state = 'done';
      outcome.draftUnchanged = this.currentOwner(epoch) && model.draft === outcome.capturedDraft &&
        model.draftRevision === outcome.capturedDraftRevision;
      outcome.canFillDraft = outcome.inputCleared && outcome.capturedDraft.trim().length === 0 && outcome.draftUnchanged;
      if (this.epoch === epoch) { this.rewindState = 'done'; this.rewindError = ''; }
      return outcome;
    } catch (error) {
      if (prepareError) {
        outcome.error = prepareError.message === 'request_updated' ? 'request_updated' : 'cache_unavailable';
        outcome.state = 'failed';
        if (this.epoch === epoch) { this.rewindState = 'failed'; this.rewindError = outcome.error; }
        return outcome;
      }
      const key = this.errorKey(error as Error, true);
      outcome.error = key;
      outcome.state = error instanceof HttpFailure ? (error.resultPending ? 'pending' :
        error.resultUnknown ? 'unknown' : 'failed') : posted ? 'unknown' : 'failed';
      if (this.epoch === epoch) { this.rewindState = outcome.state; this.rewindError = key; }
      return outcome;
    } finally { if (this.epoch === epoch) this.rewindInFlight = false; }
  }

  /** Opens the inline in-place editor on one eligible user bubble with zero network requests for untruncated text. */
  beginEdit(itemId: string, displayedText?: string): boolean {
    if (!this.isCurrent() || this.viewingHistory() || this.editRestoring) return false;
    if (this.editState !== 'idle' && !(this.editSourceState === 'failed' && this.editItemId === itemId)) return false;
    const elig = this.eligibility(itemId);
    if (!elig.canEditInPlace || this.rewindGate(itemId, true) !== '') return false;
    const model = this.model, row = model?.selected;
    if (!model || !row) return false;
    const prompt = this.promptForItem(itemId);
    const item = this.findItemById(itemId);
    if (!prompt || !item) return false;
    const rawText = prompt.raw;
    const shown = displayedText !== undefined ? displayedText : rawText;
    const split = splitEditablePrefix(rawText, shown);
    const counts = countLaterTurns(this.items, itemId, sessionRevisionEntry);
    const session = this.buildEligibilitySession(model, row);
    const existingGroup = parseBranchGroup(item['branch_group']);

    this.editEpoch++;
    this.editState = 'editing';
    this.editItemId = itemId;
    this.editSourcePrefix = split.prefix;
    this.editOriginalText = split.editable;
    this.editText = split.editable;
    this.editOptimisticText = '';
    this.editError = '';
    this.editBranchChanged = false;
    this.editTurnsAfter = counts.turnsAfter;
    this.editHiddenBackgroundTurns = counts.hiddenBackgroundTurns;
    this.editConfirmNotice = elig.confirmNotice || (session.assistant ? 'assistant_baseline' : 'agent_conversation');
    this.editFingerprint = this.fingerprint(itemId);
    this.editExpectedHistory = this.currentHistory;
    this.editBaseSnapshot = this.items;
    this.editHasImages = prompt.hasImages;
    this.editCheckNeeded = false;
    this.editGroupId = existingGroup?.group_id || '';
    this.editIsTerminalClaude = isTerminalClaudeSession(session);

    const cutId = sessionRevisionCutItem(this.items, itemId);
    this.editBaseCutItemId = cutId;
    this.editSourceState = cutId ? 'loading' : 'ready';
    if (cutId) {
      this.editText = '';
      void this.hydrateEditOriginal(cutId, false);
    }
    return true;
  }

  private async hydrateEditOriginal(cutItemId: string, hadBranchChange: boolean = false): Promise<void> {
    const repo = this.repository, epoch = this.epoch, editEpoch = this.editEpoch;
    const snapshot = this.items, history = this.currentHistory, item = this.editItemId;
    const current = (): boolean => this.currentOwner(epoch) && this.editEpoch === editEpoch &&
      this.editState === 'editing' && this.editItemId === item;
    this.editSourceState = 'loading';
    try {
      if (!repo) throw new Error('offline');
      const full = await repo.call(this.path('/items/' + segment(cutItemId) + '/full'), 'GET', {}, '', current);
      if (!current()) return;
      const text = Wire.text(full, 'text');
      if (!text || Wire.text(full, 'id', cutItemId) !== cutItemId || Wire.number(full, 'full_size') > 0 ||
        !sessionRevisionHydrationMatches(snapshot, this.items, item, text, cutItemId, history, this.currentHistory)) {
        this.editSourceState = 'failed';
        this.editError = 'session_revision_target_changed';
        return;
      }
      const original = snapshot.find((candidate: TranscriptItem) => candidate.id === cutItemId);
      const size = original?.['full_size'];
      const split = hydratedEditSource(text, this.editSourcePrefix, this.editOriginalText, typeof size === 'number' ? size : 0);
      if (!split) {
        this.editSourceState = 'failed';
        this.editError = 'session_revision_target_changed';
        return;
      }
      if (split.editable.length > 100000) {
        this.editSourceState = 'failed';
        this.editError = 'chat_attachment_text_too_large';
        return;
      }
      const diverged = hadBranchChange;
      this.editSourcePrefix = split.prefix;
      this.editOriginalText = split.editable;
      if (!diverged) {
        this.editFingerprint = this.fingerprint(item);
        this.editExpectedHistory = this.currentHistory;
        this.editBaseSnapshot = this.items;
        this.editBaseCutItemId = '';
      }
      this.editError = '';
      this.editSourceState = 'ready';
      if (this.retainedDraft) {
        this.restoreDraftText(this.retainedDraft);
        if (diverged) this.editBranchChanged = true;
      } else {
        this.editBranchChanged = diverged;
        if (!this.editText) this.editText = split.editable;
      }
    } catch (error) {
      if (!current()) return;
      this.editSourceState = 'failed';
      this.editError = this.errorKey(error as Error, false);
    }
  }

  updateEditText(text: string): void {
    if (this.editState !== 'editing' || this.editSourceState !== 'ready' || text === this.editText) return;
    this.editText = text;
    if (!this.editBranchChanged) this.editError = editMessageFits(this.editSourcePrefix + text) ? '' : 'chat_attachment_text_too_large';
    const journal = this.editJournal, editEpoch = this.editEpoch;
    if (!journal) { this.editError = 'cache_unavailable'; return; }
    try { this.editDraftVersion = util.generateRandomUUID(); }
    catch (_) { this.editError = 'cache_unavailable'; return; }
    const version = this.editDraftVersion;
    // This is an unsubmitted local revision, never an operation to replay.
    const draft: EditIntent = {
      phase: 'editing', target: this.ownerTarget, itemId: this.editItemId, history: this.editExpectedHistory,
      version, turnsAfter: this.editTurnsAfter, hiddenAfter: this.editHiddenBackgroundTurns,
      original: this.editOriginalText, review: this.editBranchChanged, prefix: this.editSourcePrefix, text,
      images: this.editHasImages, terminal: this.editIsTerminalClaude, groupId: this.editGroupId,
      rewindId: '', messageId: '', clearDraft: ''
    };
    void journal.checkpoint(draft).catch((error: Error): void => {
      if (this.editJournal === journal && editEpoch === this.editEpoch && this.editState === 'editing' &&
        this.editDraftVersion === version) {
        this.editError = error.message === 'request_updated' ? 'request_updated' : 'cache_unavailable';
      }
    });
  }

  canSubmitEdit(): boolean {
    if (this.editState !== 'editing' || !this.editItemId || this.editBranchChanged) return false;
    if (this.editSourceState !== 'ready' || !this.editText.trim() || this.editText === this.editOriginalText ||
      !editMessageFits(this.editSourcePrefix + this.editText)) return false;
    return !!this.editJournal && this.model?.canSend() === true && this.canEditInPlace(this.editItemId);
  }

  /** Cancels in-place editing or dismisses a failed replacement bubble with zero network requests. */
  cancelEdit(): void {
    if (this.editState === 'rewinding' || this.editState === 'sending') return;
    const journal = this.editJournal, epoch = this.epoch;
    this.resetEditState();
    if (journal) void journal.clear().catch((): void => {
      if (this.currentOwner(epoch)) this.rewindError = 'cache_unavailable';
    });
  }

  /** Refreshes the edit confirmation target after the transcript changed while the editor was open. */
  // Retry only the source read. A changed branch requires its own review.
  retry(): boolean {
    if (this.editSourceState !== 'failed') return false;
    return this.retryEditSource();
  }

  private currentEditSourceState(): string {
    return this.editSourceState;
  }

  private retryEditSource(): boolean {
    if (this.editState !== 'editing' || !this.editItemId || this.editSourceState !== 'failed') return false;
    if (this.retainedDraft && !this.editFingerprint) {
      if (!this.canEditInPlace(this.retainedDraft.itemId)) {
        this.markEditSourceUnavailable(this.retainedDraft.itemId);
        return false;
      }
      this.resumeEdit(this.retainedDraft);
      const state = this.currentEditSourceState();
      return state === 'ready' || state === 'loading';
    }
    if (!this.canEditInPlace(this.editItemId)) {
      this.editError = this.rewindBlock(this.editItemId) || 'session_revision_target_changed';
      return false;
    }
    const itemId = this.editItemId;
    const prompt = this.promptForItem(itemId);
    const item = this.findItemById(itemId);
    if (!prompt || !item) {
      this.markEditSourceUnavailable(itemId);
      return false;
    }
    const cutId = sessionRevisionCutItem(this.items, itemId);
    const currentFingerprint = this.fingerprint(itemId);
    const historyChanged = this.editExpectedHistory.length > 0 && this.currentHistory.length > 0 &&
      this.currentHistory !== this.editExpectedHistory;
    const hadBranchChange = this.editBranchChanged ||
      (this.editFingerprint.length > 0 && currentFingerprint !== this.editFingerprint) || historyChanged;
    this.editEpoch++;
    this.editError = '';
    if (cutId) {
      this.editSourceState = 'loading';
      void this.hydrateEditOriginal(cutId, hadBranchChange);
      return true;
    }
    // The full prompt is now already present inline in the transcript snapshot.
    const sameUnclipped = this.editBaseSnapshot.length > 0 && this.editBaseCutItemId.length > 0 &&
      sessionRevisionHydrationMatches(this.editBaseSnapshot, this.items, itemId, prompt.raw,
        this.editBaseCutItemId, this.editExpectedHistory, this.currentHistory);
    const diverged = hadBranchChange && !sameUnclipped;
    let prefix = '';
    let editable = '';
    if (this.editBaseCutItemId.length > 0) {
      const original = this.editBaseSnapshot.find((candidate: TranscriptItem) => candidate.id === this.editBaseCutItemId);
      const size = original?.['full_size'];
      const split = hydratedEditSource(prompt.raw, this.editSourcePrefix, this.editOriginalText, typeof size === 'number' ? size : 0);
      if (!split) {
        this.editSourceState = 'failed';
        this.editError = 'session_revision_target_changed';
        return false;
      }
      if (split.editable.length > 100000) {
        this.editSourceState = 'failed';
        this.editError = 'chat_attachment_text_too_large';
        return false;
      }
      prefix = split.prefix;
      editable = split.editable;
    } else {
      const shown = prompt.raw.startsWith(this.editSourcePrefix)
        ? prompt.raw.slice(this.editSourcePrefix.length)
        : (this.editOriginalText || prompt.raw);
      const split = splitEditablePrefix(prompt.raw, shown);
      prefix = split.prefix;
      editable = split.editable;
    }
    this.editSourcePrefix = prefix;
    this.editOriginalText = editable;
    if (!diverged) {
      this.editFingerprint = currentFingerprint;
      this.editExpectedHistory = this.currentHistory;
      this.editBaseSnapshot = this.items;
      this.editBaseCutItemId = '';
    }
    this.editSourceState = 'ready';
    if (this.retainedDraft) {
      this.restoreDraftText(this.retainedDraft);
      if (diverged) this.editBranchChanged = true;
    } else {
      this.editBranchChanged = diverged;
      if (!this.editText) this.editText = editable;
    }
    return true;
  }

  acknowledgeEditBranchChange(): boolean {
    if (this.editState !== 'editing' || !this.editItemId) return false;
    if (this.retainedDraft && !this.editFingerprint) {
      if (!this.canEditInPlace(this.retainedDraft.itemId)) {
        this.markEditSourceUnavailable(this.retainedDraft.itemId);
        return false;
      }
      this.resumeEdit(this.retainedDraft);
      const state = this.currentEditSourceState();
      return state === 'ready' || state === 'loading';
    }
    if (this.editSourceState === 'failed') return this.retryEditSource();
    if (this.editSourceState !== 'ready') return false;
    if (!this.canEditInPlace(this.editItemId)) {
      this.editError = this.rewindBlock(this.editItemId) || 'session_revision_target_changed';
      return false;
    }
    const counts = countLaterTurns(this.items, this.editItemId, sessionRevisionEntry);
    this.editFingerprint = this.fingerprint(this.editItemId);
    this.editExpectedHistory = this.currentHistory;
    this.editBaseSnapshot = this.items;
    this.editBaseCutItemId = '';
    this.editTurnsAfter = counts.turnsAfter;
    this.editHiddenBackgroundTurns = counts.hiddenBackgroundTurns;
    this.editBranchChanged = false;
    this.editError = '';
    return true;
  }

  /**
   * Executes two-phase in-place edit:
   * 1. `POST .../rewind` (`restore: 'conversation'`, `target_item_id`, `expected_history`, `reason: 'edit'`).
   *    If rewind fails, restores the inline editor with the user's edited text intact and never sends.
   * 2. `POST .../messages` (`client_msg_id`, `edit_group_id`, optional `reuse_images_from_item_id` / `clear_draft`).
   *    If send fails, preserves the edited text in `send_failed` state with Retry Send — never retrying rewind.
   */
  async submitEdit(): Promise<boolean> {
    if (this.editState !== 'editing' || !this.editItemId) return false;
    if (this.editSourceState !== 'ready' || !this.editText.trim() || this.editText === this.editOriginalText ||
      !editMessageFits(this.editSourcePrefix + this.editText)) return false;
    if (!this.currentOwner(this.epoch)) {
      this.editError = 'request_updated';
      return false;
    }
    const itemId = this.editItemId;
    const currentFingerprint = this.fingerprint(itemId);
    const historyChanged = this.editExpectedHistory.length > 0 && this.currentHistory.length > 0 &&
      this.currentHistory !== this.editExpectedHistory;
    if (this.editBranchChanged || !currentFingerprint || currentFingerprint !== this.editFingerprint || historyChanged) {
      this.editBranchChanged = true;
      this.editError = 'session_revision_target_changed';
      return false;
    }
    if (!this.canEditInPlace(itemId) || !this.model?.canSend()) {
      this.editError = this.rewindBlock(itemId) || 'session_revision_unsupported';
      return false;
    }
    const journal = this.editJournal;
    if (!journal || this.editRestoring) { this.editError = 'cache_unavailable'; return false; }
    const epoch = this.epoch, editEpoch = this.editEpoch, fingerprint = this.editFingerprint;
    const active = (): boolean => this.currentOwner(epoch) && this.editEpoch === editEpoch;
    const admitSubmit = (): boolean => active() && this.model?.canSend() === true;
    const sourceHistory = this.currentHistory, admittedSnapshot = this.items;
    const pending: EditIntent = {
      phase: 'rewinding', target: this.ownerTarget, itemId, history: this.currentHistory,
      precedingItemId: this.beforeEdit(itemId),
      rewindId: util.generateRandomUUID(), messageId: util.generateRandomUUID(),
      prefix: this.editSourcePrefix, text: this.editText, images: this.editHasImages,
      groupId: this.editGroupId, terminal: this.editIsTerminalClaude, clearDraft: ''
    };
    this.editOptimisticText = pending.text;
    this.editState = 'rewinding';
    this.editError = '';

    // MutationStore intentionally keeps no message bodies. Persist the local
    // rewinding intent only immediately before the HTTP POST, after full-item
    // hydration, rewind admission, and MutationStore.begin() have succeeded.
    const outcome = await this.rewind(
      itemId, 'conversation', fingerprint, 'edit', pending.rewindId,
      admitSubmit,
      async (admitRewind: () => boolean): Promise<void> => {
        await journal.save(pending, admitRewind);
      }
    );
    // Settlement belongs to the captured lease, even when another chat is now
    // visible. Publishing or sending on the replacement screen is forbidden.
    if (outcome.state === 'done') {
      pending.phase = 'ready';
      pending.history = outcome.history;
      pending.groupId = outcome.branchGroupId || pending.groupId;
      pending.branchId = outcome.branchGroupId ? outcome.branchId : '';
      pending.clearDraft = pending.terminal ? outcome.prompt : '';
    } else if (outcome.state === 'failed') {
      pending.phase = 'draft';
    }
    if (!outcome.prepared && !outcome.posted && journal.hasUnsavedDraft()) {
      if (await journal.healFailed() && outcome.error === 'cache_unavailable' && !admitSubmit()) {
        outcome.error = 'request_updated';
      }
    }
    if (outcome.prepared) {
      try {
        if (pending.phase === 'draft' && !outcome.posted) {
          try {
            await journal.rollbackUnposted(pending);
          } catch (_) {
            if (!await journal.healFailed()) throw new Error('cache_unavailable');
          }
        } else if (pending.phase !== 'rewinding') {
          await journal.save(pending);
        }
      } catch (_) {
        if (active()) {
          if (!outcome.posted) {
            this.editState = 'editing';
            this.editOptimisticText = '';
            this.editError = 'cache_unavailable';
          } else {
            this.showPendingEdit(pending, 'cache_unavailable', true);
          }
        }
        return false;
      }
    }
    if (!active()) return false;
    if (pending.phase === 'draft') {
      this.editState = 'editing';
      this.editOptimisticText = '';
      this.editError = outcome.error || 'session_revision_failed';
      if (outcome.error === 'session_revision_mismatch' || outcome.error === 'session_revision_target_changed') {
        this.editBranchChanged = true;
      }
      return false;
    }
    if (pending.phase !== 'ready') {
      this.showPendingEdit(pending, outcome.error || 'result_unknown', true);
      return false;
    }
    if (this.currentHistory !== sourceHistory && this.currentHistory !== pending.history) {
      this.showPendingEdit(pending, 'session_revision_target_changed', false);
      return false;
    }
    if (pending.history) this.currentHistory = pending.history;
    return this.dispatchEditedMessage(journal, pending, admittedSnapshot);
  }

  private async restoreEdit(journal: InPlaceEditJournal, epoch: number): Promise<void> {
    try {
      const item = await journal.load();
      if (this.epoch !== epoch || this.editJournal !== journal) return;
      this.editRestoring = false;
      if (item && this.currentOwner(epoch)) this.resumeEdit(item);
    } catch (_) {
      if (this.epoch === epoch) {
        this.editJournal = undefined;
        this.editRestoring = false;
        this.rewindError = 'cache_unavailable';
      }
    }
  }

  private restoreDraftText(item: EditIntent): void {
    this.retainedDraft = undefined;
    this.editText = item.text;
    this.editBranchChanged = item.phase === 'draft' || item.review === true || item.history !== this.currentHistory ||
      item.original !== this.editOriginalText || item.prefix !== this.editSourcePrefix || item.images !== this.editHasImages ||
      item.turnsAfter !== this.editTurnsAfter || item.hiddenAfter !== this.editHiddenBackgroundTurns ||
      item.groupId !== this.editGroupId || item.terminal !== this.editIsTerminalClaude;
    if (!editMessageFits(this.editSourcePrefix + item.text)) this.editError = 'chat_attachment_text_too_large';
    if (this.editJournal?.hasUnsavedDraft()) this.editError = 'cache_unavailable';
  }

  private resumeEdit(item: EditIntent): void {
    if (item.phase === 'editing' || item.phase === 'draft') {
      this.resetEditState();
      const raw = this.promptForItem(item.itemId)?.raw || '';
      this.retainedDraft = item;
      // A clipped quote can shorten the prefix while the visible body is intact.
      const displayed = raw.startsWith(item.prefix) ? raw.slice(item.prefix.length) :
        item.original && raw.endsWith(item.original) ? item.original : raw;
      if (!this.beginEdit(item.itemId, displayed)) {
        // Session restoration may precede the transcript or its capabilities.
        // Wait while unhydrated, or surface recovery controls once loaded without the prompt.
        this.editState = 'editing';
        this.editItemId = item.itemId;
        this.editSourceState = 'loading';
        if (this.transcriptLoaded()) this.markEditSourceUnavailable(item.itemId);
      }
      this.editText = item.text;
      if (this.editSourceState === 'ready') this.restoreDraftText(item);
      return;
    }
    const check = item.phase !== 'ready';
    this.showPendingEdit(item, check ? 'result_unknown' : 'request_updated', check);
  }

  private showPendingEdit(item: EditIntent, error: string, check: boolean): void {
    this.resultRevision++;
    this.editItemId = item.itemId;
    this.editExpectedHistory = item.target === this.ownerTarget ? item.history : '';
    this.editReceiptBranch = item.target === this.ownerTarget ? item.branchId || '' : '';
    this.replacementAnchor = item.precedingItemId;
    this.editGroupId = item.groupId;
    this.editText = item.text;
    this.editOptimisticText = item.text;
    this.editHasImages = item.images;
    this.editCheckNeeded = check;
    this.editError = error;
    this.editState = 'send_failed';
  }

  /** A status check never issues a write. Only a separately confirmed retry can dispatch a ready message. */
  async retryEditSend(): Promise<boolean> {
    const journal = this.editJournal, epoch = this.epoch, editEpoch = this.editEpoch;
    if (this.editState !== 'send_failed' || !journal || !this.currentOwner(epoch)) return false;
    this.resultRevision++;
    const current = (): boolean => this.currentOwner(epoch) && this.editEpoch === editEpoch;
    const check = this.editCheckNeeded;
    this.editState = 'sending';
    try {
      const local = journal.current();
      const pending = await journal.load();
      if (!current()) return false;
      if (!pending) { this.resetEditState(); return true; }
      if (!local || pending.messageId !== local.messageId) {
        this.resumeEdit(pending);
        return false;
      }
      if (check || pending.phase !== 'ready') {
        if (pending.phase === 'rewinding' || pending.phase === 'sending') {
          await this.checkEditReceipt(journal, pending, current);
        }
        if (!current()) return false;
        const updated = journal.current();
        if (!updated) { this.resetEditState(); return true; }
        this.resumeEdit(updated);
        return false;
      }
      return this.dispatchEditedMessage(journal, pending);
    } catch (error) {
      if (current()) {
        this.editError = this.errorKey(error as Error, false);
        this.editState = 'send_failed';
        this.editCheckNeeded = true;
      }
      return false;
    }
  }

  private async checkEditReceipt(journal: InPlaceEditJournal, pending: EditIntent, current: () => boolean): Promise<void> {
    const repo = this.repository, model = this.model;
    if (!repo || !model || !model.features?.includes('client_ops')) return;
    const rewind = pending.phase === 'rewinding';
    const id = rewind ? pending.rewindId : pending.messageId;
    const suffix = rewind ? REWIND_PATH : MESSAGES_PATH;
    const result = await repo.call('/api/v1/ops/' + segment(id), 'GET', {}, '', current);
    if (!current() || Wire.text(result, 'id') !== id || Wire.text(result, 'kind') !== (rewind ? 'rewind' : 'message')) return;
    const target = Wire.text(Wire.object(result, 'target'), 'path');
    if (target !== this.path(suffix) && target !== '/api/v1/sessions/' + this.ownerMachine + '/' + this.ownerSession + suffix) return;
    const state = Wire.text(result, 'state');
    if (state !== 'done' && state !== 'failed') return;
    const mutations = repo.mutations;
    const record = mutations?.blocked().find((operation) => operation.id === id) || mutations?.record(id);
    if (mutations && record) {
      if (record.state === 'done' && state !== 'done') return;
      if (record.state !== 'done') await mutations.finish(record, state, current);
      if (!current()) return;
      model.unresolvedWrites = mutations.blocked();
    }
    if (rewind) this.setRewindState(this.epoch, state, '');
    if (state === 'failed') {
      pending.phase = rewind ? 'draft' : 'ready';
    } else if (!rewind) {
      await journal.clear();
      return;
    } else {
      const reply = Wire.object(result, 'result');
      const encoded = Wire.text(reply, 'body');
      if (!encoded || encoded.length > Wire.maxBytes) return;
      const bytes = new util.Base64Helper().decodeSync(encoded);
      const body = Wire.parse(util.TextDecoder.create('utf-8', { fatal: true }).decodeToString(bytes));
      if (Wire.text(body, 'restore', 'conversation') !== 'conversation') return;
      const group = Wire.text(body, 'branch_group_id');
      pending.groupId = group || pending.groupId;
      pending.branchId = group ? Wire.text(body, 'branch_id') : '';
      const history = Wire.text(body, 'history');
      if (history && this.currentHistory === pending.history) this.currentHistory = history;
      pending.history = history;
      pending.clearDraft = pending.terminal ? Wire.text(body, 'prompt') : '';
      pending.phase = 'ready';
    }
    await journal.save(pending);
  }

  private async dispatchEditedMessage(journal: InPlaceEditJournal, pending: EditIntent,
    admittedSnapshot?: readonly TranscriptItem[]): Promise<boolean> {
    const epoch = this.epoch, editEpoch = this.editEpoch;
    const model = this.model, repo = this.repository;
    const current = (): boolean => this.currentOwner(epoch) && this.editEpoch === editEpoch;
    const admit = (): boolean => current() && pending.target === this.ownerTarget &&
      this.replacementCurrent(pending.history, pending.groupId, pending.branchId || '',
        pending.precedingItemId, admittedSnapshot) && !!model &&
      (!model.viewerRole || model.viewerRole === 'full') && model.canSend();
    if (!model || !repo || pending.phase !== 'ready' || !admit() || model.operationBlocked(this.path(MESSAGES_PATH))) {
      if (current()) this.showPendingEdit(pending, 'session_revision_target_changed', false);
      return false;
    }
    this.editExpectedHistory = pending.history;
    this.editReceiptBranch = pending.branchId || '';
    this.replacementAnchor = pending.precedingItemId;
    this.editGroupId = pending.groupId;
    this.editState = 'sending';
    this.editError = '';
    if (pending.terminal) {
      await this.settleDelay(TERMINAL_CLAUDE_EDIT_SETTLE_MS);
      if (!current()) return false;
    }
    const body = Wire.payload(['text', 'client_msg_id'], [pending.prefix + pending.text, pending.messageId]);
    if (pending.groupId) body['edit_group_id'] = pending.groupId;
    if (pending.images) body['reuse_images_from_item_id'] = pending.itemId;
    if (pending.clearDraft) body['clear_draft'] = pending.clearDraft;
    try {
      pending.phase = 'sending';
      await journal.save(pending);
      if (!admit()) throw new HttpFailure(0, 'request_updated');
      await repo.call(this.path(MESSAGES_PATH), 'POST', body, pending.messageId, admit, true);
      await journal.clear();
      if (!current()) return false;
      this.resetEditState();
      return true;
    } catch (error) {
      let message = this.errorKey(error as Error, false);
      if (error instanceof HttpFailure && !error.resultPending && !error.resultUnknown) {
        pending.phase = 'ready';
        try { await journal.save(pending); } catch (_) { message = 'cache_unavailable'; }
      }
      if (current()) this.showPendingEdit(pending, message, journal.current()?.phase !== 'ready');
      return false;
    }
  }

  /** Returns the selected historical branch ref, or null when viewing the active branch. */
  selectedBranch(): SelectedBranchRef | null {
    if (!this.selectedBranchId || !this.selectedBranchGroupId) return null;
    if (!this.branchPayloads.has(this.selectedBranchId)) return null;
    return { group_id: this.selectedBranchGroupId, branch_id: this.selectedBranchId };
  }

  viewingHistory(): boolean {
    return this.selectedBranch() !== null;
  }

  /** Computes the current active or read-only historical branch projection. */
  branchView(activeFeed: readonly JsonObject[] = []): BranchViewProjection {
    const payloads: Record<string, BranchPayload> = {};
    this.branchPayloads.forEach((payload: BranchPayload, key: string) => {
      payloads[key] = this.branchDetails?.branch_id === key ? this.branchDetails : payload;
    });
    return projectBranchView({
      active_items: this.items,
      active_feed: activeFeed,
      tail_branches: this.currentTailBranches,
      branch_payloads: payloads,
      selected_branch: this.selectedBranch(),
    });
  }

  /** Steps backward (`-1`) or forward (`+1`) on an edited bubble's `‹ k/n ›` pill. */
  async stepBranch(groupId: string, delta: -1 | 1): Promise<boolean> {
    if (!this.isCurrent() || this.editState !== 'idle') return false;
    const step = resolveBranchStep(this.items, this.selectedBranch(), groupId, delta);
    if (step.kind === 'active') {
      this.returnToCurrentBranch();
      return true;
    }
    if (step.kind === 'branch' && step.selected) {
      return this.selectBranch(step.selected.group_id, step.selected.branch_id);
    }
    return false;
  }

  /** Opens a detached pure-rewind tail branch read-only. */
  async openTailBranch(branchId?: string): Promise<boolean> {
    if (!this.isCurrent() || this.editState !== 'idle' || this.currentTailBranches.length === 0) return false;
    const target = branchId
      ? this.currentTailBranches.find((entry: TailBranchSummary) => entry.branch_id === branchId)
      : this.currentTailBranches[0];
    if (!target) return false;
    return this.selectBranch(target.group_id, target.branch_id);
  }

  /** Returns the decoded BranchGroup metadata for an active or historical transcript item if it has multiple versions. */
  branchGroupFor(itemId: string): BranchGroupMeta | undefined {
    if (!itemId) return undefined;
    const item = this.items.find((candidate: TranscriptItem) => candidate.id === itemId);
    if (item) {
      const activeGroup = parseBranchGroup(item['branch_group']);
      if (activeGroup !== undefined) return activeGroup;
    }
    const selected = this.selectedBranch();
    const payload = selected ? this.branchPayloads.get(selected.branch_id) : undefined;
    if (!payload) return undefined;
    const histItem = payload.items.find((candidate: TranscriptItem) => candidate.id === itemId);
    if (histItem) {
      const nested = parseBranchGroup(histItem['branch_group']);
      if (nested !== undefined) return nested;
    }
    const rootId = payload.replaced_item_id || (payload.items.length > 0 ? payload.items[0].id : '');
    if (itemId === rootId) {
      for (const candidate of this.items) {
        const group = parseBranchGroup(candidate['branch_group']);
        if (group !== undefined && group.group_id === payload.group_id) return group;
      }
    }
    return undefined;
  }

  /** Lazily fetches and enters a read-only historical branch via GET .../branches/{branch_id}. */
  async selectBranch(groupId: string, branchId: string): Promise<boolean> {
    if (!groupId || !branchId || !this.isCurrent() || this.editState !== 'idle') return false;
    if (this.branchRead && !this.lastBranchDetails && this.lastBranchId === branchId &&
      this.lastBranchGroupId === groupId) return this.branchRead;
    // A cache hit is also a navigation. It supersedes any pending branch or details response.
    this.branchFetchEpoch++;
    this.branchRead = undefined;
    this.branchLoading = false;
    this.lastBranchDetails = false;
    this.lastBranchGroupId = groupId;
    this.lastBranchId = branchId;
    this.archivedNoticeCurrent = 0;
    this.archivedNoticeTotal = 0;
    const cached = this.branchPayloads.get(branchId);
    if (cached && cached.group_id === groupId) {
      this.branchDetails = undefined;
      this.selectedBranchGroupId = groupId;
      this.selectedBranchId = branchId;
      this.branchError = '';
      this.branchLoading = false;
      this.branchRevision++;
      return true;
    }
    return this.readBranch(groupId, branchId, false);
  }

  /** An archive is read-only. Fetch its own raw tools only for an explicit disclosure.
   * The folded cache stays intact and the larger representation lives only on this page. */
  async expandBranchWork(): Promise<boolean> {
    const selected = this.selectedBranch();
    if (!selected || !this.isCurrent() || this.editState !== 'idle') return false;
    if (this.branchRead) return this.lastBranchDetails ? this.branchRead : false;
    if (this.branchDetails) return true;
    const base = this.branchPayloads.get(selected.branch_id);
    if (!base || !base.items.some((item: TranscriptItem): boolean => item.kind === 'fold')) return false;
    return this.readBranch(selected.group_id, selected.branch_id, true);
  }

  private async readBranch(groupId: string, branchId: string, details: boolean): Promise<boolean> {
    this.lastBranchGroupId = groupId;
    this.lastBranchId = branchId;
    this.lastBranchDetails = details;
    const repo = this.repository;
    if (!repo) {
      this.branchError = 'offline';
      return false;
    }
    const epoch = this.epoch;
    const fetchEpoch = this.branchFetchEpoch;
    this.branchLoading = true;
    this.branchError = '';
    const current = (): boolean => this.currentOwner(epoch) && this.branchFetchEpoch === fetchEpoch &&
      (!details || (this.selectedBranchGroupId === groupId && this.selectedBranchId === branchId));
    const read = this.fetchBranch(repo, groupId, branchId, details, current).catch((error: Error): boolean => {
      if (!current()) return false;
      if (error instanceof HttpFailure && [404, 405, 501].includes(error.status)) {
        this.branchError = 'branch_unavailable';
      } else {
        this.branchError = this.errorKey(error as Error, false);
      }
      return false;
    });
    this.branchRead = read;
    try {
      return await read;
    } finally {
      if (this.branchRead === read) {
        this.branchRead = undefined;
        this.branchLoading = false;
      }
    }
  }

  private async fetchBranch(repo: HubRepository, groupId: string, branchId: string, details: boolean,
    current: () => boolean): Promise<boolean> {
    const response = await repo.call(this.branchPath(branchId, details), 'GET', {}, '', current);
    if (!current()) return false;
    const payload = parseBranchPayload(response);
    if (!payload || payload.group_id !== groupId || payload.branch_id !== branchId || !payload.read_only ||
      (details && !this.matchesFoldedBranch(payload))) {
      this.branchError = 'branch_unavailable';
      return false;
    }
    if (details) {
      this.branchDetails = payload;
    } else {
      this.cacheBranchPayload(payload);
      this.branchDetails = undefined;
      this.selectedBranchGroupId = groupId;
      this.selectedBranchId = branchId;
    }
    this.branchRevision++;
    return true;
  }

  // A stale or truncated full reply must not erase the folded transcript. A raw
  // branch contains the original visible rows and the tail of each archived fold.
  private matchesFoldedBranch(details: BranchPayload): boolean {
    const base = this.branchPayloads.get(details.branch_id);
    if (!base || base.anchor_item_id !== details.anchor_item_id || base.replaced_item_id !== details.replaced_item_id) return false;
    let cursor = 0;
    for (const item of base.items) {
      const row = details.items[cursor];
      if (!row) return false;
      if (item.kind !== 'fold') {
        if (row.id !== item.id || row.kind !== item.kind) return false;
        cursor++;
        continue;
      }
      const fold = item.fold;
      if (!fold || row.kind === 'fold' || row.seq !== item.seq) return false;
      // A node subtree namespaces the outer item IDs for later segments. Its
      // nested through_id can still be local, and several parts share one seq.
      let through = fold.through_id;
      if (details.source === 'node' && item.id.startsWith('segment:') && through && !through.startsWith('segment:')) {
        const end = item.id.indexOf(':', 'segment:'.length);
        if (end > 0) through = item.id.slice(0, end + 1) + through;
      }
      const first = cursor;
      while (cursor < details.items.length && (details.items[cursor].seq < fold.through_seq ||
        (details.items[cursor].seq === fold.through_seq && through && details.items[cursor].id !== through))) cursor++;
      const last = details.items[cursor++];
      if (!last || last.seq !== fold.through_seq || (through && last.id !== through) ||
        (fold.items && cursor - first !== fold.items)) return false;
    }
    return cursor === details.items.length;
  }

  /** Retries the most recently requested historical branch after a transient load failure. */
  async retrySelectedBranch(): Promise<boolean> {
    if (this.branchLoading || !this.lastBranchGroupId || !this.lastBranchId) return false;
    if (this.lastBranchDetails) return this.expandBranchWork();
    return this.selectBranch(this.lastBranchGroupId, this.lastBranchId);
  }

  /** Opens an edited/archived historical branch version and records version notice metadata. */
  async openArchivedItem(groupId: string, branchId: string, currentIndex?: number, total?: number): Promise<boolean> {
    const ok = await this.selectBranch(groupId, branchId);
    if (!ok || this.selectedBranchGroupId !== groupId || this.selectedBranchId !== branchId) return false;
    const group = this.items
      .map((candidate: TranscriptItem) => parseBranchGroup(candidate['branch_group']))
      .find((entry: BranchGroupMeta | undefined) => entry !== undefined && entry.group_id === groupId);
    const matchedVersion = group?.versions.find((v) => v.branch_id === branchId);
    const resolvedCurrent = currentIndex ?? matchedVersion?.version_index ?? this.branchPayloads.get(branchId)?.version_index ?? 0;
    const resolvedTotal = total ?? group?.total ?? 0;
    if (resolvedCurrent > 0 && resolvedTotal > 1) {
      this.archivedNoticeCurrent = resolvedCurrent;
      this.archivedNoticeTotal = resolvedTotal;
    }
    this.branchRevision++;
    return true;
  }

  /** Returns immediately to the current active branch with zero network requests. */
  returnToCurrentBranch(): void {
    this.branchFetchEpoch++;
    this.branchRead = undefined;
    this.branchDetails = undefined;
    this.lastBranchDetails = false;
    this.selectedBranchGroupId = '';
    this.selectedBranchId = '';
    this.lastBranchGroupId = '';
    this.lastBranchId = '';
    this.branchLoading = false;
    this.branchError = '';
    this.archivedNoticeCurrent = 0;
    this.archivedNoticeTotal = 0;
    this.branchRevision++;
  }

  private cacheBranchPayload(payload: BranchPayload): void {
    if (this.branchPayloads.has(payload.branch_id)) {
      this.branchPayloads.delete(payload.branch_id);
    }
    this.branchPayloads.set(payload.branch_id, payload);
    while (this.branchPayloads.size > MAX_CACHED_BRANCHES) {
      const oldest = this.branchPayloads.keys().next().value as string | undefined;
      if (!oldest) break;
      this.branchPayloads.delete(oldest);
    }
  }

  private buildEligibilitySession(model: ClientModel, row: ResourceRow): RewindEligibilitySession {
    const sessRow = typeof model.revisionSessionRow === 'function' ? model.revisionSessionRow(row) : row;
    const convRow = typeof model.revisionConversationRow === 'function' ? model.revisionConversationRow(row) : undefined;
    const sessData = sessRow.data();
    const convData: Record<string, Object> = convRow ? convRow.data() : {};
    const caps = extractCapabilities(sessData) ?? extractCapabilities(convData);
    const sid = sessionId(row);
    const assistant = row.kind === 'conversation' || Wire.bool(sessData, 'assistant') || Wire.bool(convData, 'assistant');
    const agent = Wire.text(sessData, 'agent') || Wire.text(sessData, 'launcher') ||
      Wire.text(convData, 'agent') || Wire.text(convData, 'launcher');
    // Pass the raw driver descriptor through into the eligibility snapshot so the
    // RewindEdit branch can parse descriptor-declared behaviors (e.g. behaviors.rewind).
    const driver = Object.keys(Wire.object(sessData, 'driver')).length > 0
      ? Wire.object(sessData, 'driver')
      : (Object.keys(Wire.object(convData, 'driver')).length > 0 ? Wire.object(convData, 'driver') : undefined);
    const rawSource = Wire.text(sessData, 'source_kind') || Wire.text(convData, 'source_kind');
    const sourceKind = rawSource ? rawSource : null;
    const isSubagent = Wire.bool(sessData, 'is_subagent') || Wire.bool(convData, 'is_subagent') || sid.includes('@');
    const guest = Wire.bool(sessData, 'guest') || Wire.bool(convData, 'guest') ||
      !!Wire.text(sessData, 'guest_kind') || !!Wire.text(convData, 'guest_kind');
    const archived = Wire.bool(sessData, 'archived') || Wire.bool(convData, 'archived');
    const readOnly = Wire.bool(sessData, 'read_only', Wire.bool(sessData, 'readonly')) ||
      Wire.bool(convData, 'read_only', Wire.bool(convData, 'readonly'));

    const states = [
      Wire.text(sessData, 'state'),
      Wire.text(sessData, 'status'),
      Wire.text(convData, 'state'),
      Wire.text(convData, 'status'),
      sessRow.state,
      row.state,
    ];
    let state = 'idle';
    if (states.includes('needs_you') || states.includes('blocked')) state = 'needs_you';
    else if (states.includes('working')) state = 'working';
    else if (states.includes('offline')) state = 'offline';

    const starting = Wire.bool(sessData, 'starting') || Wire.bool(convData, 'starting');
    let pendingInteractions = Math.max(
      Wire.number(sessData, 'pending_interactions'),
      Wire.number(convData, 'pending_interactions'),
    );
    if (this.hasOpenDecision(model)) pendingInteractions = Math.max(1, pendingInteractions);

    const hasQueuedMessages = Wire.bool(sessData, 'has_queued_messages') || Wire.bool(convData, 'has_queued_messages') ||
      hasOwnQueuedEntries(sessData) || hasOwnQueuedEntries(convData) ||
      hasWaitingUndelivered(sessData) || hasWaitingUndelivered(convData);
    const hasPendingInput = Wire.bool(sessData, 'has_pending_input') || Wire.bool(convData, 'has_pending_input') ||
      Wire.bool(sessData, 'pending_input') || Wire.bool(convData, 'pending_input') ||
      Wire.bool(sessData, 'conversation_input_pending') || Wire.bool(convData, 'conversation_input_pending');
    const switching = Wire.bool(sessData, 'switching') || Wire.bool(convData, 'switching') ||
      Object.keys(Wire.object(sessData, 'pending_switch')).length > 0 ||
      Object.keys(Wire.object(convData, 'pending_switch')).length > 0;
    const compacting =
      Wire.text(Wire.object(sessData, 'compaction'), 'state') === 'running' ||
      Wire.text(Wire.object(convData, 'compaction'), 'state') === 'running' ||
      (typeof model.hasCompactionInFlight === 'function' ? model.hasCompactionInFlight() : false);
    const localSending = (typeof model.hasLocalSendInFlight === 'function' ? model.hasLocalSendInFlight() : false) || compacting;

    return {
      sessionId: sid,
      assistant,
      assistantKind: Wire.text(convData, 'assistant_kind', Wire.text(sessData, 'assistant_kind')) || undefined,
      agent,
      sourceKind,
      isSubagent,
      guest,
      archived,
      readOnly,
      state,
      starting,
      pendingInteractions,
      hasQueuedMessages,
      hasPendingInput,
      switching,
      localSending,
      capabilities: caps,
      driver,
    };
  }

  private findItemById(itemId: string): TranscriptItem | undefined {
    if (!itemId) return undefined;
    if (this.itemIndexSnapshot !== this.items) {
      this.itemIndexSnapshot = this.items;
      const next = new Map<string, TranscriptItem>();
      for (let i = 0; i < this.items.length; i++) {
        if (!next.has(this.items[i].id)) {
          next.set(this.items[i].id, this.items[i]);
        }
      }
      this.itemById = next;
    }
    return this.itemById.get(itemId);
  }

  private promptForItem(itemId: string): SessionRevisionPrompt | undefined {
    const entry = sessionRevisionEntry(itemId);
    if (entry === undefined) return undefined;
    if (this.promptIndexSnapshot !== this.items) {
      this.promptIndexSnapshot = this.items;
      const next = new Map<string, SessionRevisionPrompt>();
      const prompts = sessionRevisionPrompts(this.items);
      for (let i = 0; i < prompts.length; i++) {
        next.set(prompts[i].entry, prompts[i]);
      }
      this.promptByEntry = next;
    }
    return this.promptByEntry.get(entry);
  }

  private buildEligibilityItem(item: TranscriptItem): RewindEligibilityItem {
    const prompt = this.promptForItem(item.id);
    const hasImages = prompt ? prompt.hasImages : (item.kind === 'image' && !imageHasToolUse(item));
    const imageOnly = prompt ? prompt.imageOnly : (item.kind === 'image' && !imageHasToolUse(item));
    const from = typeof item['from'] === 'string' ? item['from'] as string : '';
    return {
      id: item.id,
      role: item.role || '',
      kind: item.kind,
      text: typeof item.text === 'string' ? item.text : '',
      hasImages,
      imageOnly,
      queued: queuedItem(item),
      wake: item.wake === true,
      from,
      injected: injectedItem(item),
      sourceKind: transcriptItemSourceKind(item),
      beforeCompact: item['before_compact'] === true,
      retiredSegment: item['retired_segment'] === true,
      withdrawn: (item as Object as Record<string, Object>)['withdrawn'] === true,
    };
  }

  private hasOpenDecision(model: ClientModel): boolean {
    const decision = model.decision;
    return !!decision && decision.machine === this.ownerMachine && decision.session === this.ownerSession &&
      ['open', 'pending', 'unknown', 'answering'].includes(decision.status);
  }

  private currentOwner(epoch: number): boolean {
    const model = this.model, row = this.row, repo = this.repository;
    if (!this.visible || epoch !== this.epoch || !model || !row || !repo || !this.ownerMachine || !this.ownerSession ||
      !model.connected) return false;
    if (model.connectionGeneration() !== this.ownerGeneration || model.scope() !== this.ownerScope || !model.owns(this.ownerGeneration, this.ownerScope)) return false;
    if (model.target() !== this.ownerTarget || model.target(row) !== this.ownerTarget || model.selected.key() !== this.ownerRowKey) return false;
    if (model.selected.manager !== row.manager || model.selected.machine !== this.ownerMachine || sessionId(model.selected) !== this.ownerSession) return false;
    try { if (model.repo() !== repo) return false; } catch (_) { return false; }
    return true;
  }

  private forkGate(itemId: string | undefined, includeBusy: boolean): string {
    if (!this.currentOwner(this.epoch)) return 'request_updated';
    const model = this.model;
    if (!model) return 'request_updated';
    const row = model.selected;
    const sid = this.ownerSession || sessionId(row);
    if (sid.includes('@') || Wire.bool(row.data(), 'is_subagent') || Wire.text(row.data(), 'source_kind') === 'subagent_transcript') {
      return 'session_revision_unsupported';
    }
    if (!isConversation(row) || Wire.bool(row.data(), 'can_fork') !== true) return 'session_revision_unsupported';
    if (includeBusy) {
      if (this.forkInFlight || this.forkState === 'pending' || this.forkState === 'unknown') return 'pending_action';
      if (model.operationBlocked(this.path(FORK_PATH))) return 'pending_action';
    }
    if (itemId !== undefined) {
      const item = this.findItemById(itemId);
      if (!item || item.role !== 'assistant' || sessionRevisionEntry(itemId) === undefined) return 'session_revision_target_invalid';
    }
    return '';
  }

  private rewindGate(itemId: string, includeBusy: boolean): string {
    if (!this.currentOwner(this.epoch)) return 'request_updated';
    const model = this.model, row = model?.selected;
    if (!row || !model || !isConversation(row)) return 'session_revision_unsupported';
    const elig = this.eligibility(itemId);
    if (!elig.canRewind) {
      if (elig.blockReason === 'needs_you' && this.hasOpenDecision(model)) return 'session_revision_open_request';
      return blockReasonToStringKey(elig.blockReason) || 'session_revision_unsupported';
    }
    if (includeBusy && (this.rewindInFlight || this.rewindState === 'pending' || this.rewindState === 'unknown' ||
      model.operationBlocked(this.path(REWIND_PATH)))) return 'pending_action';
    return '';
  }

  private forkAdmitted(model: ClientModel, row: ResourceRow, repo: HubRepository, epoch: number, itemId: string, fingerprint: string): boolean {
    return this.currentOwner(epoch) && this.model === model && this.row?.key() === row.key() && this.repository === repo &&
      this.forkGate(itemId, false) === '' &&
      sessionRevisionFingerprint(this.items, itemId, undefined, '', this.currentHistory) === fingerprint;
  }

  private rewindAdmitted(model: ClientModel, row: ResourceRow, repo: HubRepository, epoch: number, itemId: string, fingerprint: string): boolean {
    return this.currentOwner(epoch) && this.model === model && this.row?.key() === row.key() && this.repository === repo &&
      this.rewindGate(itemId, false) === '' &&
      sessionRevisionFingerprint(this.items, itemId, undefined, '', this.currentHistory) === fingerprint;
  }

  private rewindHydratedAdmitted(
    model: ClientModel,
    row: ResourceRow,
    repo: HubRepository,
    epoch: number,
    snapshot: readonly TranscriptItem[],
    snapshotHistory: string,
    itemId: string,
    full: string,
    hydratedItemId: string,
  ): boolean {
    return this.currentOwner(epoch) && this.model === model && this.row?.key() === row.key() && this.repository === repo &&
      this.rewindGate(itemId, false) === '' &&
      sessionRevisionHydrationMatches(snapshot, this.items, itemId, full, hydratedItemId, snapshotHistory, this.currentHistory);
  }

  private path(suffix: string): string {
    return '/api/v1/sessions/' + segment(this.ownerMachine) + '/' + segment(this.ownerSession) + suffix;
  }

  private branchPath(branchId: string, details: boolean): string {
    return '/api/v1/assistant/conversations/' + segment(this.ownerMachine) + '/' + segment(this.ownerSession) +
      '/branches/' + segment(branchId) + (details ? '?fold_work=0&lazy_images=1' : '?fold_work=1&lazy_images=1');
  }

  private forkedRow(source: ResourceRow, id: string): ResourceRow {
    const data = Wire.payload(['id', 'session_id', 'machine_id', 'manager', 'title', 'cwd', 'status', 'state', 'can_fork'],
      [id, id, source.machine, source.manager, source.title, source.path, 'offline', 'offline', Wire.bool(source.data(), 'can_fork')]);
    const row = ResourceRow.from(data, source.kind);
    row.manager = source.manager; row.machine = source.machine; row.session = id; row.path = source.path; row.state = 'offline';
    return row;
  }

  private rewindAnyPointSessionGate(includeBusy: boolean, item?: TranscriptItem): string {
    if (!this.currentOwner(this.epoch)) return 'request_updated';
    const model = this.model, row = model?.selected;
    if (!row || !model || !isConversation(row)) return 'session_revision_unsupported';
    const session = this.buildEligibilitySession(model, row);
    if (session.capabilities?.rewindAnyPoint !== true) return 'session_revision_unsupported';
    const candidateItem: RewindEligibilityItem = item
      ? this.buildEligibilityItem(item)
      : {
          id: '',
          role: 'assistant',
          kind: 'text',
          text: '',
          hasImages: false,
          imageOnly: false,
          queued: false,
          wake: false,
          from: '',
          injected: false,
          sourceKind: '',
          beforeCompact: false,
          retiredSegment: false,
          withdrawn: false,
        };
    const viewerRole: ViewerRole = model.viewerRole || 'full';
    const canFork = Wire.bool(row.data(), 'can_fork') === true;
    const elig = evaluateRewindPoint(viewerRole, session, candidateItem, canFork);
    if (!elig.canRewind) {
      const blockKey = elig.blockReason === 'not_yours'
        ? 'session_revision_target_invalid'
        : blockReasonToStringKey(elig.blockReason);
      return blockKey || 'session_revision_unsupported';
    }
    if (includeBusy && (this.rewindInFlight || this.rewindState === 'pending' || this.rewindState === 'unknown' ||
      model.operationBlocked(this.path(REWIND_PATH)))) return 'pending_action';
    return '';
  }

  private setRewindPointState(epoch: number, state: string, error: string, failureKey: RewindPointFailureKey | ''): void {
    if (!this.currentOwner(epoch)) return;
    if ((this.rewindState === 'pending' || this.rewindState === 'unknown') && state === 'failed') return;
    this.rewindState = state;
    this.rewindError = error;
    this.rewindPointError = error;
    this.rewindPointFailureKey = failureKey;
  }

  private setRewindState(epoch: number, state: string, error: string): void {
    if (this.epoch !== epoch) return;
    this.rewindState = state;
    this.rewindError = error;
  }

  private errorKey(error: Error, rewind: boolean): string {
    if (error instanceof HttpFailure) {
      if (error.resultPending) return 'pending';
      if (error.resultUnknown) return 'result_unknown';
      if (rewind && (error.status === 404 || error.status === 405) && error.code !== 'gone') return 'session_revision_hub_outdated';
      if (rewind && error.status === 403) return 'session_revision_full_access';
      if (error.code.includes('timeout')) return 'session_revision_timeout';
      if (rewind) {
        if (error.code === 'rewind_busy') return 'session_revision_working';
        if (error.code === 'dialog_open') return 'session_revision_dialog_open';
        if (error.code === 'input_draft') return 'session_revision_input_draft';
        if (error.code === 'rewind_unsupported' || error.code === 'node_outdated') return 'session_revision_unsupported';
        if (error.code === 'rewind_before_compact') return 'session_revision_before_compact';
        if (error.code === 'rewind_retired_segment') return 'session_revision_retired_segment';
        if (error.code === 'rewind_nothing') return 'session_revision_nothing';
        if (error.code === 'rewind_mismatch') return 'session_revision_mismatch';
        if (error.code === 'rewind_failed') return 'session_revision_failed';
      } else {
        if (error.code === 'fork_unsupported') return 'session_revision_unsupported';
        if (error.code === 'fork_turn_running') return 'session_revision_fork_turn_running';
        if (error.code === 'fork_item_missing') return 'session_revision_target_changed';
      }
      return error.code || 'failed';
    }
    if (['offline', 'pending_action', 'request_updated', 'permission_denied', 'storage_unavailable'].includes(error.message)) return error.message;
    if (error.message.includes('timeout')) return 'session_revision_timeout';
    return 'failed';
  }
}
