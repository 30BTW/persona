import { requestHome } from '../core/RequestSource';
import {
  canQuickAnswerCard,
  establishesReviewState,
  guardQuickApproval,
  isQuickApprovePayload,
  QUICK_APPROVAL_NEEDS_CONFIRMATION,
  quickApprovalSnapshotFromWire,
  resolveStrictWireOwnership
} from '../core/QuickApprovalGuard';
import type { QuickApprovalCardSnapshot } from '../core/QuickApprovalGuard';
import type { DemoRepository } from './DemoRepository';
import { DELEGATED_KEPT_MAX, buildOwnerApprovalReplyBody, decodeInteractionDecision, extractOwnerApprovalPhrase, firstBlockingDecision, interactionCanSubmit, interactionCanUseOwnerApprovalPhrase, interactionCreatedAt, interactionOutboundBodyBlocked, interactionOutwardCard, interactionRawData, interactionRequiresFullCardReview, interactionResolution, isPersonaAskUserQuestion, parseDelegatedQuestions, parseResolutionInfo, reanswerErrorKey } from './InteractionDecision';
import type { DelegatedAnswer, DelegatedQuestion } from '../core/DelegateDecisions';
import { answeredViaToWire, parseAnsweredVia } from '../core/SupervisionFleet';
import { type AgentAttentionCard, agentAttentionCards } from './AgentAttention';
import { util } from '@kit.ArkTS';
import { HttpFailure } from '../platform/HubTransport';
import { type HubRepository, segment } from './HubRepository';
import { Wire, ResourceRow, Decision } from './Wire';
import { tr } from '../design/Strings';
import type { TranscriptModel } from './TranscriptModel';
import type { EffectiveSessionCapabilities } from '../core/Domain';
import type { QuestionReadsSnapshot } from '../core/QuestionReads';
import type { ClientModel } from './ClientModel';
export type { QuickApprovalCardSnapshot };

// Statuses that already settled locally or on the hub. A stale snapshot still listing the request as open never reopens them.
const SETTLED_DECISION_STATUSES: ReadonlySet<string> = new Set<string>([
  'resolved', 'pending', 'closed', 'dismissed', 'expired', 'cancelled', 'ended',
]);

// Outcome-only settlement metadata that sits beside the interaction payload itself: the fields an
// InteractionRecord (server/internal/db/interactions.go) adds once a card settles, plus the history
// record's derived reanswerable flag and flat answered_by. A delayed snapshot of the same occurrence
// and revision may omit or alter any of them, and that must not make a settled card actionable again.
const SETTLEMENT_METADATA_FIELDS: ReadonlySet<string> = new Set<string>([
  'status', 'resolution', 'resolved_at', 'ended_by', 'answered_via', 'reanswerable', 'answered_by',
]);

function withoutSettlementFields(record: Record<string, Object>): Record<string, Object> {
  const next: Record<string, Object> = {};
  for (const key of Object.keys(record)) {
    if (!SETTLEMENT_METADATA_FIELDS.has(key)) next[key] = record[key];
  }
  return next;
}

// Recursively serializes JSON with sorted object keys and array order preserved.
function canonicalJson(value: Object | null | undefined): string {
  if (value === null || value === undefined) return 'null';
  if (typeof value === 'string') return JSON.stringify(value as string);
  if (typeof value === 'number') {
    const number = value as number;
    return Number.isFinite(number) ? JSON.stringify(number) : 'null';
  }
  if (typeof value === 'boolean') return (value as boolean) ? 'true' : 'false';
  if (Array.isArray(value)) {
    const items = value as Object[];
    const parts: string[] = [];
    for (const item of items) parts.push(canonicalJson(item));
    return '[' + parts.join(',') + ']';
  }
  const record = Wire.record(value);
  const keys = Object.keys(record).sort();
  const parts: string[] = [];
  for (const key of keys) {
    const child = record[key];
    if (child === undefined) continue;
    parts.push(JSON.stringify(key) + ':' + canonicalJson(child));
  }
  return '{' + parts.join(',') + '}';
}

// Same interaction payload with only the server settlement metadata changed (for example
// expired -> open, or resolved_at/ended_by/answered_via added or altered at settlement).
function sameDecisionRequest(leftRaw: string, rightRaw: string): boolean {
  if (leftRaw === rightRaw) return true;
  try {
    const left = withoutSettlementFields(Wire.parse(leftRaw));
    const right = withoutSettlementFields(Wire.parse(rightRaw));
    const leftNested = Wire.object(left, 'interaction');
    const rightNested = Wire.object(right, 'interaction');
    if (Object.keys(leftNested).length > 0) left['interaction'] = withoutSettlementFields(leftNested);
    if (Object.keys(rightNested).length > 0) right['interaction'] = withoutSettlementFields(rightNested);
    return canonicalJson(left) === canonicalJson(right);
  } catch (_) {
    return false;
  }
}

function interactionBody(outer: Record<string, Object>): Record<string, Object> {
  const nested = Wire.object(outer, 'interaction');
  return Object.keys(nested).length > 0 ? nested : outer;
}

function hasRecordedResolution(record: Record<string, Object>): boolean {
  if (!Wire.has(record, 'resolution')) return false;
  const value = record['resolution'];
  if (value === undefined || value === null) return false;
  if (Array.isArray(value)) return true;
  if (typeof value === 'object') return Object.keys(Wire.record(value)).length > 0;
  return true;
}

function isResumablePayload(record: Record<string, Object>): boolean {
  const value = record['resumable'];
  return value === true || value === 'true';
}

// The hub only reopens a same-occurrence card when startup cleanup cancelled a non-resumable
// occurrence that has no owner resolution (server/internal/db/interactions.go InsertInteraction).
// A local settlement, a resumable occurrence, or any recorded resolution never reopens.
function serverCancelledOccurrenceCanReopen(old: Decision, request: Decision): boolean {
  if (old.status !== 'cancelled' || request.status !== 'open') return false;
  if (old.resolution && Object.keys(old.resolution).length > 0) return false;
  try {
    const previous = Wire.parse(old.raw);
    const previousBody = interactionBody(previous);
    if (Wire.text(previous, 'status', Wire.text(previousBody, 'status')) !== 'cancelled') return false;
    if (hasRecordedResolution(previous) || hasRecordedResolution(previousBody)) return false;
    const next = Wire.parse(request.raw);
    const nextBody = interactionBody(next);
    if (hasRecordedResolution(next) || hasRecordedResolution(nextBody)) return false;
    if (isResumablePayload(previous) || isResumablePayload(previousBody) ||
      isResumablePayload(next) || isResumablePayload(nextBody)) return false;
    return true;
  } catch (_) {
    return false;
  }
}

export interface ClientInteractionHost {
  cachedSessionByMachineSession: (machine: string, sid: string) => ResourceRow | undefined;
  conversationBySession: (sid: string, machine: string) => ResourceRow | undefined;
  capabilities: (row?: ResourceRow) => EffectiveSessionCapabilities;
  repository: () => HubRepository | undefined;
  attentionReadRevision: () => number;
  setAttentionReadRevision: (value: number) => void;
  setAttentionCards: (value: AgentAttentionCard[]) => void;
  setAttentionOwner: (value: string) => void;
  setRawPendingInteractions: (value: Record<string, Object>[]) => void;
  setRawPendingInteractionsLoaded: (value: boolean) => void;
  refreshMainBackgroundProjection: () => void;
  notifyStatusHooks: () => void;
  decisionRefreshSequence: () => number;
  setDecisionRefreshSequence: (value: number) => void;
  pendingDecisionTarget: () => string;
  setPendingDecisionTarget: (value: string) => void;
  setDecisionReadyTarget: (value: string) => void;
  transcript: () => TranscriptModel | undefined;
  publishMessages: () => void;
  failure: (error: Error) => void;
  queueRefresh: (background?: boolean) => void;
  demoRepository: () => DemoRepository | undefined;
  refreshDemo: () => void;
}

interface LiveObservedEntry {
  snapshot: QuickApprovalCardSnapshot;
  homeMachine: string;
  homeSession: string;
}

interface ReadSnapshotOrderTag {
  rows: Record<string, Object>[];
  readOrder: number;
}

export class ClientInteractionController {
  private readonly model: ClientModel;
  private readonly host: ClientInteractionHost;
  private delegatedScope: string = '';
  private delegatedAnswersList: DelegatedAnswer[] = [];
  private reansweredAnswers: Map<string, Record<string, string>> = new Map();
  private liveObservedScope: string = '';
  private liveObservedGeneration: number = -1;
  private liveSnapshotRevision: number = 0;
  private liveReadOrder: number = 0;
  private liveCommittedReadOrder: number = 0;
  private lastAppliedAttentionRevision: number = -1;
  private discardedReadSnapshots: Record<string, Object>[][] = [];
  private readSnapshotOrders: ReadSnapshotOrderTag[] = [];
  private liveObservedEntries: Map<string, LiveObservedEntry> = new Map();
  private liveObservedById: Map<string, LiveObservedEntry[]> = new Map();
  private pendingDecisionsIndexRef: Decision[] | undefined = undefined;
  private pendingDecisionsIndexLen: number = -1;
  private pendingDecisionsById: Map<string, Decision[]> = new Map();

  private rebuildPendingDecisionsIndex(decisions: Decision[]): void {
    this.pendingDecisionsById.clear();
    for (let i = 0; i < decisions.length; i++) {
      const dec = decisions[i];
      if (!dec) continue;
      const id = (dec.id || '').trim();
      if (!id) continue;
      const bucket = this.pendingDecisionsById.get(id);
      if (bucket) {
        bucket.push(dec);
      } else {
        this.pendingDecisionsById.set(id, [dec]);
      }
    }
    this.pendingDecisionsIndexRef = decisions;
    this.pendingDecisionsIndexLen = decisions.length;
  }

  private ensurePendingDecisionsIndex(): Map<string, Decision[]> {
    const decisions = this.model.pendingDecisions;
    if (this.pendingDecisionsIndexRef !== decisions || this.pendingDecisionsIndexLen !== decisions.length) {
      this.rebuildPendingDecisionsIndex(decisions);
    }
    return this.pendingDecisionsById;
  }

  private addLiveObservedToIndex(entry: LiveObservedEntry): void {
    const id = entry.snapshot.id;
    const bucket = this.liveObservedById.get(id);
    if (bucket) {
      bucket.push(entry);
    } else {
      this.liveObservedById.set(id, [entry]);
    }
  }

  private rebuildLiveObservedIndex(): void {
    this.liveObservedById.clear();
    this.liveObservedEntries.forEach((entry: LiveObservedEntry): void => {
      this.addLiveObservedToIndex(entry);
    });
  }

  constructor(model: ClientModel, host: ClientInteractionHost) {
    this.model = model;
    this.host = host;
  }

  private activeManager(): string {
    return this.model.profile.manager || this.model.rosterDefaultId || '';
  }

  private liveEntryKey(snap: QuickApprovalCardSnapshot): string {
    return [
      snap.manager || this.activeManager(),
      snap.machine || '',
      snap.session || '',
      snap.id,
      snap.createdAt || ''
    ].join('|');
  }

  private syncLiveObservedEpoch(): void {
    const scope = this.model.scope();
    const generation = this.model.connectionGeneration();
    if (this.liveObservedScope !== scope || this.liveObservedGeneration !== generation) {
      this.liveObservedScope = scope;
      this.liveObservedGeneration = generation;
      this.liveSnapshotRevision++;
      this.liveCommittedReadOrder = ++this.liveReadOrder;
      this.lastAppliedAttentionRevision = -1;
      this.liveObservedEntries.clear();
      this.liveObservedById.clear();
    }
  }

  private makeLiveObservedEntry(row: Record<string, Object>, scope: string): LiveObservedEntry | undefined {
    const snap = quickApprovalSnapshotFromWire(row, { group: scope, authoritativeLive: true });
    if (!snap) return undefined;
    const expectedManager = this.activeManager();
    if (snap.manager && expectedManager && snap.manager !== expectedManager) return undefined;
    const home = requestHome(row, this.model.features.includes('sessions_side_fold'));
    return {
      snapshot: snap,
      homeMachine: home.machine || snap.machine || '',
      homeSession: home.session || snap.session || ''
    };
  }

  private recordLiveObservedInteractions(interactions: Record<string, Object>[], readOrder?: number): void {
    this.syncLiveObservedEpoch();
    const effectiveOrder = readOrder !== undefined ? readOrder : ++this.liveReadOrder;
    if (effectiveOrder < this.liveCommittedReadOrder) return;
    this.liveCommittedReadOrder = effectiveOrder;
    this.liveSnapshotRevision++;
    const scope = this.model.scope();
    this.liveObservedEntries.clear();
    for (const row of interactions) {
      const entry = this.makeLiveObservedEntry(row, scope);
      if (!entry) continue;
      this.liveObservedEntries.set(this.liveEntryKey(entry.snapshot), entry);
    }
    this.rebuildLiveObservedIndex();
  }

  private recordSessionLiveObservedInteractions(
    interactions: Record<string, Object>[],
    row: ResourceRow,
    sourceReadOrder?: number
  ): void {
    this.syncLiveObservedEpoch();
    if (sourceReadOrder !== undefined) {
      if (sourceReadOrder < this.liveCommittedReadOrder) return;
      this.liveCommittedReadOrder = Math.max(this.liveCommittedReadOrder, sourceReadOrder);
    } else {
      this.liveCommittedReadOrder = ++this.liveReadOrder;
    }
    this.liveSnapshotRevision++;
    const scope = this.model.scope();
    const selectedSession = row.session || row.id;
    const toDelete: string[] = [];
    this.liveObservedEntries.forEach((entry: LiveObservedEntry, key: string): void => {
      if (
        (entry.snapshot.machine === row.machine && entry.snapshot.session === selectedSession) ||
        (entry.homeMachine === row.machine && entry.homeSession === selectedSession)
      ) {
        toDelete.push(key);
      }
    });
    for (const key of toDelete) {
      this.liveObservedEntries.delete(key);
    }
    for (const data of interactions) {
      const ownership = resolveStrictWireOwnership(data);
      if (!ownership) continue;
      if (!this.requestAtHome(row, ownership.machine, ownership.session, data)) continue;
      const entry = this.makeLiveObservedEntry(data, scope);
      if (!entry) continue;
      this.liveObservedEntries.set(this.liveEntryKey(entry.snapshot), entry);
    }
    this.rebuildLiveObservedIndex();
  }

  clearLiveObservedInteractions(): void {
    this.liveObservedScope = '';
    this.liveObservedGeneration = -1;
    this.liveCommittedReadOrder = ++this.liveReadOrder;
    this.lastAppliedAttentionRevision = -1;
    this.liveSnapshotRevision++;
    this.liveObservedEntries.clear();
    this.liveObservedById.clear();
  }

  liveObservedCardSnapshots(): QuickApprovalCardSnapshot[] {
    this.syncLiveObservedEpoch();
    const out: QuickApprovalCardSnapshot[] = [];
    this.liveObservedEntries.forEach((entry: LiveObservedEntry): void => {
      out.push(entry.snapshot);
    });
    return out;
  }

  liveObservedCardSnapshotsForIds(ids: ReadonlySet<string>): QuickApprovalCardSnapshot[] {
    this.syncLiveObservedEpoch();
    const out: QuickApprovalCardSnapshot[] = [];
    if (ids.size === 0 || this.liveObservedById.size === 0) return out;
    ids.forEach((id: string): void => {
      const bucket = this.liveObservedById.get(id);
      if (!bucket) return;
      for (let i = 0; i < bucket.length; i++) {
        out.push(bucket[i].snapshot);
      }
    });
    return out;
  }

  pendingDecisionsForIds(ids: ReadonlySet<string>): Decision[] {
    const out: Decision[] = [];
    if (ids.size === 0) return out;
    const index = this.ensurePendingDecisionsIndex();
    if (index.size === 0) return out;
    ids.forEach((id: string): void => {
      const bucket = index.get(id);
      if (!bucket) return;
      for (let i = 0; i < bucket.length; i++) {
        out.push(bucket[i]);
      }
    });
    return out;
  }

  private matchingLiveSnapshotsFor(
    id: string,
    occurrence: string | undefined,
    manager: string,
    machine: string,
    session: string
  ): QuickApprovalCardSnapshot[] {
    this.syncLiveObservedEpoch();
    const out: QuickApprovalCardSnapshot[] = [];
    const bucket = this.liveObservedById.get(id);
    if (!bucket) return out;
    for (let i = 0; i < bucket.length; i++) {
      const snap = bucket[i].snapshot;
      if (occurrence !== undefined && snap.createdAt !== occurrence) continue;
      if (manager && snap.manager && snap.manager !== manager) continue;
      if (machine && snap.machine !== machine) continue;
      if (session && snap.session !== session) continue;
      out.push(snap);
    }
    return out;
  }

  isLiveObservedDecision(decision: Decision): boolean {
    this.syncLiveObservedEpoch();
    if (!decision.id) return false;
    const createdAt = interactionCreatedAt(decision);
    const manager = this.activeManager();
    const matches = this.matchingLiveSnapshotsFor(
      decision.id,
      createdAt || undefined,
      manager,
      decision.machine || '',
      decision.session || ''
    );
    return matches.length > 0;
  }

  livePendingDecisions(): Decision[] {
    this.syncLiveObservedEpoch();
    return this.model.pendingDecisions.filter((decision: Decision): boolean => this.isLiveObservedDecision(decision));
  }

  private get repository(): HubRepository | undefined { return this.host.repository(); }
  private get attentionReadRevision(): number { return this.host.attentionReadRevision(); }
  private set attentionReadRevision(value: number) { this.host.setAttentionReadRevision(value); }
  private set attentionCards(value: AgentAttentionCard[]) { this.host.setAttentionCards(value); }
  private set attentionOwner(value: string) { this.host.setAttentionOwner(value); }
  private set rawPendingInteractions(value: Record<string, Object>[]) { this.host.setRawPendingInteractions(value); }
  private set rawPendingInteractionsLoaded(value: boolean) { this.host.setRawPendingInteractionsLoaded(value); }
  private get decisionRefreshSequence(): number { return this.host.decisionRefreshSequence(); }
  private set decisionRefreshSequence(value: number) { this.host.setDecisionRefreshSequence(value); }
  private get pendingDecisionTarget(): string { return this.host.pendingDecisionTarget(); }
  private set pendingDecisionTarget(value: string) { this.host.setPendingDecisionTarget(value); }
  private set decisionReadyTarget(value: string) { this.host.setDecisionReadyTarget(value); }
  private get transcript(): TranscriptModel | undefined { return this.host.transcript(); }
  private get demoRepository(): DemoRepository | undefined { return this.host.demoRepository(); }

  private ownsAnswer(answer: DelegatedAnswer): boolean {
    return (!answer.group || answer.group === this.model.profile.id) &&
      (!answer.manager || answer.manager === (this.model.profile.manager || this.model.rosterDefaultId));
  }

  delegatedForSelected(): DelegatedAnswer[] {
    if (!this.model.isChat() || this.delegatedScope !== this.model.scope()) return [];
    const machine = this.model.selected.machine;
    const session = this.model.selected.session || this.model.selected.id;
    const _rev = this.model.delegatedRevision;
    void _rev;
    return this.delegatedAnswersList.filter((item: DelegatedAnswer): boolean =>
      item.machineId === machine && item.sessionId === session && this.ownsAnswer(item)
    );
  }

  reansweredFor(uid: string): Record<string, string> | undefined {
    const _rev = this.model.delegatedRevision;
    void _rev;
    return this.delegatedScope === this.model.scope() ? this.reansweredAnswers.get(uid) : undefined;
  }

  dropDelegated(uid: string): void {
    if (this.delegatedScope !== this.model.scope()) return;
    const next = this.delegatedAnswersList.filter((item: DelegatedAnswer): boolean => item.id !== uid);
    if (next.length !== this.delegatedAnswersList.length) {
      this.delegatedAnswersList = next;
      this.model.delegatedRevision++;
    }
  }

  clearDelegatedState(): void {
    this.delegatedScope = this.model.scope();
    this.delegatedAnswersList = [];
    this.reansweredAnswers.clear();
    this.clearLiveObservedInteractions();
    this.model.delegatedRevision++;
  }

  keepDelegatedAnswer(decision: Decision, answeredBy: string, reason: string, answers: Record<string, string>): void {
    if (decision.kind !== 'question' || answeredBy !== 'assistant') return;
    const raw = interactionRawData(decision);
    const activeManager = this.model.profile.manager || this.model.rosterDefaultId;
    const manager = Wire.text(raw, 'manager') || activeManager;
    if (manager !== activeManager) return;
    if (this.delegatedScope !== this.model.scope()) this.clearDelegatedState();
    const group = this.model.profile.id;
    const uid = group ? group + '|' + decision.id : decision.id;
    if (this.delegatedAnswersList.some((item: DelegatedAnswer): boolean => item.id === uid)) return;
    const questions: DelegatedQuestion[] = parseDelegatedQuestions(raw);
    const entry: DelegatedAnswer = {
      id: uid,
      interactionId: decision.id,
      group,
      machineId: decision.machine,
      sessionId: decision.session,
      manager,
      questions,
      answers,
      reason,
      at: Date.now(),
      reanswerable: questions.length > 0,
      rawInteraction: raw
    };
    const next = this.delegatedAnswersList.concat([entry]);
    if (next.length > DELEGATED_KEPT_MAX) {
      next.splice(0, next.length - DELEGATED_KEPT_MAX);
    }
    this.delegatedAnswersList = next;
    this.model.delegatedRevision++;
  }

  noteReanswered(uidOrId: string, answers: Record<string, string>): void {
    const keys = Object.keys(answers);
    if (!uidOrId || keys.length === 0) return;
    if (this.delegatedScope !== this.model.scope()) this.clearDelegatedState();
    const candidates: string[] = [uidOrId];
    if (this.model.profile.id && !uidOrId.includes('|')) {
      candidates.push(this.model.profile.id + '|' + uidOrId);
    }
    for (const targetUid of candidates) {
      const existing = this.reansweredAnswers.get(targetUid) || {};
      const merged: Record<string, string> = {};
      for (const k of Object.keys(existing)) merged[k] = existing[k];
      for (const k of keys) merged[k] = answers[k];
      this.reansweredAnswers.set(targetUid, merged);
    }
    this.model.delegatedRevision++;
  }

  canChangeDelegatedAnswer(answer: DelegatedAnswer): boolean {
    if (!this.ownsAnswer(answer)) return false;
    if (!this.model.connected && !this.model.demo) return false;
    const machine = answer.machineId;
    const sid = answer.sessionId;
    const row = this.host.cachedSessionByMachineSession(machine, sid) ||
      this.host.conversationBySession(sid, machine);
    if (!row) {
      return this.model.isChat() && this.model.selected.machine === machine && (this.model.selected.session || this.model.selected.id) === sid && this.model.canCompose();
    }
    return this.host.capabilities(row).canSend;
  }

  async reanswerDelegated(answer: DelegatedAnswer, changedAnswers: Record<string, string>): Promise<string> {
    if (Object.keys(changedAnswers).length === 0) return tr('delegate_error_no_answer');
    if (!this.ownsAnswer(answer)) return tr('delegate_error_offline');
    if ((!this.model.connected && !this.model.demo) || !this.repository) return tr('delegate_error_offline');
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository;
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    try {
      await repo.reanswer(answer.interactionId, changedAnswers, answer.manager, current);
      if (!current()) return tr('delegate_error_offline');
      this.model.noteReanswered(answer.id, changedAnswers);
      return '';
    } catch (error) {
      if (!current()) return tr('delegate_error_offline');
      if (error instanceof HttpFailure) {
        const key = reanswerErrorKey(error.status, error.code, error.userMessage);
        const translated = tr(key);
        return translated !== key ? translated : (error.userMessage || tr('delegate_error_failed'));
      }
      return tr('delegate_error_failed');
    }
  }
  async readInteractionSnapshot(): Promise<Record<string, Object>[]> {
    this.syncLiveObservedEpoch();
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), revision = ++this.attentionReadRevision;
    const readOrder = ++this.liveReadOrder;
    const owner = this.repository;
    try {
      const values = await this.model.repo().decisions();
      if (
        revision === this.attentionReadRevision &&
        readOrder >= this.liveCommittedReadOrder &&
        owner === this.repository &&
        this.model.owns(generation, scope)
      ) {
        this.recordLiveObservedInteractions(values, readOrder);
        this.lastAppliedAttentionRevision = revision;
        this.attentionCards = agentAttentionCards(values, this.model.profile.manager);
        this.attentionOwner = JSON.stringify([generation, scope]);
        this.rawPendingInteractions = values.slice();
        this.rawPendingInteractionsLoaded = true;
        this.model.pendingSignalsRev++;
        this.host.refreshMainBackgroundProjection();
        this.host.notifyStatusHooks();
        if (this.readSnapshotOrders.length >= 32) {
          this.readSnapshotOrders.shift();
        }
        this.readSnapshotOrders.push({ rows: values, readOrder: readOrder });
        return values;
      }
      const discarded: Record<string, Object>[] = [];
      if (this.discardedReadSnapshots.length >= 32) {
        this.discardedReadSnapshots.shift();
      }
      this.discardedReadSnapshots.push(discarded);
      return discarded;
    } catch (error) {
      if (revision === this.attentionReadRevision && owner === this.repository && this.model.owns(generation, scope)) {
        this.rawPendingInteractionsLoaded = false;
        this.model.pendingSignalsRev++;
        this.host.refreshMainBackgroundProjection();
      }
      throw error as Error;
    }
  }
  // A folded request is displayed under the parent but must be sent to the child.
  private requestAtHome(row: ResourceRow, machine: string, session: string, data: Record<string, Object>): boolean {
    const selected = row.session || row.id;
    if (machine === row.machine && session === selected) return true;
    const home = requestHome(data, this.model.features.includes('sessions_side_fold'));
    return home.machine === row.machine && home.session === selected;
  }

  replacePendingDecisions(interactions: Record<string, Object>[], row: ResourceRow, target: string,
    generation: number, scope: string, sequence: number): void {
    const discardedIndex = this.discardedReadSnapshots.indexOf(interactions);
    if (discardedIndex >= 0) {
      this.discardedReadSnapshots.splice(discardedIndex, 1);
      return;
    }
    let sourceReadOrder: number | undefined = undefined;
    for (let i = this.readSnapshotOrders.length - 1; i >= 0; i--) {
      if (this.readSnapshotOrders[i].rows === interactions) {
        sourceReadOrder = this.readSnapshotOrders[i].readOrder;
        this.readSnapshotOrders.splice(i, 1);
        break;
      }
    }
    if (!this.model.owns(generation, scope) || this.model.target() !== target || sequence !== this.decisionRefreshSequence) return;
    if (sourceReadOrder !== undefined && sourceReadOrder < this.liveCommittedReadOrder) return;
    this.recordSessionLiveObservedInteractions(interactions, row, sourceReadOrder);
    const next: Decision[] = [], seen = new Set<string>(), previous = this.model.pendingDecisions;
    for (const data of interactions) {
      const ownership = resolveStrictWireOwnership(data);
      if (!ownership) continue;
      const machine = ownership.machine;
      const sessionId = ownership.session;
      const manager = ownership.manager;
      if (!this.requestAtHome(row, machine, sessionId, data) || manager && manager !== (this.model.profile.manager || this.model.rosterDefaultId)) continue;
      let request = this.decodeDecision(data);
      request.machine = machine; request.session = sessionId;
      if (!request.id || seen.has(request.id)) continue;
      seen.add(request.id);
      const old = previous.find((item: Decision): boolean => item.id === request.id);
      if (old) {
        const sameRevision = old.revision === request.revision;
        const sameRaw = sameRevision && old.raw === request.raw;
        if (SETTLED_DECISION_STATUSES.has(old.status) && request.status === 'open' &&
          sameRevision && (sameRaw || sameDecisionRequest(old.raw, request.raw))) {
          if (!serverCancelledOccurrenceCanReopen(old, request)) request = old;
        } else if (sameRaw) {
          old.status = request.status;
          request = old;
        }
      }
      next.push(request);
    }
    this.pendingDecisionTarget = target;
    this.model.pendingDecisions = next;
    this.rebuildPendingDecisionsIndex(next);
    this.model.personaQuestions = next.filter((request: Decision): boolean => isPersonaAskUserQuestion(request, this.model.selected.kind));
    this.model.decision = firstBlockingDecision(next, this.model.selected.kind);
    this.decisionReadyTarget = target;
    this.model.pendingSignalsRev++;
    this.host.refreshMainBackgroundProjection();
    if (this.transcript?.liveActive || this.transcript?.liveThinking) this.host.publishMessages();
  }
  async refreshDecisions(): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target(), row = this.model.selected;
    const sequence = ++this.decisionRefreshSequence, owner = this.repository;
    const pending = this.readInteractionSnapshot();
    const revision = this.attentionReadRevision;
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === owner &&
      this.model.target() === target && sequence === this.decisionRefreshSequence && revision === this.attentionReadRevision;
    try {
      const interactions = await pending;
      if (current() && this.lastAppliedAttentionRevision === revision) {
        this.replacePendingDecisions(interactions, row, target, generation, scope, sequence);
      }
    } catch (error) {
      if (!current()) return;
      this.host.failure(error as Error);
      throw error as Error;
    }
  }

  questionReadsFor(row: ResourceRow = this.model.selected): QuestionReadsSnapshot {
    const _rev = this.model.questionReadsRevision;
    void _rev;
    const mid = row.machine;
    const sid = row.session || row.id;
    return this.model.questionReadsBook.snapshot(mid, sid);
  }

  private async questionRead(repo: HubRepository, generation: number, scope: string, path: string, method: string,
    body?: Record<string, Object>): Promise<Record<string, Object>> {
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    if (!current()) throw new Error('request_updated');
    try {
      const reply = await repo.call(path, method, body || {}, '', current);
      if (current()) return reply;
    } catch (error) {
      if (current()) throw error as Error;
    }
    // Do not let an old 404 put the new owner's read book into local-only mode.
    throw new Error('request_updated');
  }

  async loadQuestionReads(row: ResourceRow = this.model.selected): Promise<void> {
    const mid = row.machine;
    const sid = row.session || row.id;
    if (!mid || !sid || !this.model.connected || !this.repository) return;
    const repo = this.repository, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const transport = (path: string, method: string, body?: Record<string, Object>): Promise<Record<string, Object>> =>
      this.questionRead(repo, generation, scope, path, method, body);
    await this.model.questionReadsBook.load(mid, sid, transport, Date.now());
    if (this.model.owns(generation, scope) && this.repository === repo) {
      this.model.questionReadsRevision++;
    }
  }

  async markQuestionAnswersRead(keys: readonly string[], row: ResourceRow = this.model.selected): Promise<void> {
    const mid = row.machine;
    const sid = row.session || row.id;
    if (!mid || !sid || !keys.length) return;
    const repo = this.repository, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const transport = repo && this.model.connected
      ? (path: string, method: string, body?: Record<string, Object>): Promise<Record<string, Object>> =>
          this.questionRead(repo, generation, scope, path, method, body)
      : undefined;
    const changed = await this.model.questionReadsBook.markRead(mid, sid, keys, transport, Date.now());
    if (changed && this.repository === repo && this.model.owns(generation, scope)) {
      this.model.questionReadsRevision++;
    }
  }
  private decodeDecision(data: Record<string, Object>): Decision {
    const decision = decodeInteractionDecision(data);
    const nested = Wire.object(data, 'interaction');
    if (!decision.revision) decision.revision = Wire.text(data, 'revision', Wire.text(nested, 'revision'));
    decision.machine = Wire.text(data, 'machine_id', decision.machine);
    decision.session = Wire.text(data, 'session_id', decision.session);
    if (this.model.operationBlocked('/api/v1/interactions/' + segment(decision.id) + '/resolve')) decision.status = 'unknown';
    return decision;
  }
  async sendOwnerApprovalPhrase(decision: Decision, admit?: () => boolean, ackHardBlocks: boolean = false): Promise<boolean> {
    if (admit && !admit()) return false;
    if (!this.model.connected || !interactionCanSubmit(decision)) return false;
    const rawData = interactionRawData(decision);
    const phrase = extractOwnerApprovalPhrase(rawData);
    if (!interactionCanUseOwnerApprovalPhrase(decision, '', undefined, '', ackHardBlocks)) {
      this.model.error = 'request_updated';
      return false;
    }
    const machine = decision.machine || Wire.text(rawData, 'machine_id') || this.model.selected.machine;
    const session = decision.session || Wire.text(rawData, 'session_id') ||
      (this.model.selected.kind === 'session' ? (this.model.selected.session || this.model.selected.id) : '');
    if (!phrase || !machine || !session) {
      this.model.error = 'request_updated';
      return false;
    }
    const canApproveTarget = (): boolean => {
      if (!this.model.connected || this.model.viewerRole === 'answer_only') return false;
      const targetSession = this.model.sessions.find((item: ResourceRow): boolean =>
        item.machine === machine && (item.session || item.id) === session
      );
      if (targetSession) return this.host.capabilities(targetSession).canApprove;
      const selectedTargetMatches = this.model.selected.kind === 'session' &&
        this.model.selected.machine === machine &&
        (this.model.selected.session || this.model.selected.id) === session;
      return selectedTargetMatches ? this.model.canApprove() : true;
    };
    if (!canApproveTarget()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    const id = decision.id, raw = decision.raw, revision = decision.revision;
    const matches = (item: Decision): boolean => item.id === id && item.raw === raw && item.revision === revision;
    const dispatch = (): boolean => this.model.owns(generation, scope) && this.repository === repo &&
      decision.status === 'pending' && matches(decision) && canApproveTarget() && (!admit || admit());
    this.model.error = '';
    let opId: string;
    try { opId = util.generateRandomUUID().toLowerCase(); }
    catch (error) { this.host.failure(error as Error); return false; }
    const replyBody = buildOwnerApprovalReplyBody(decision.id, Wire.text(rawData, 'created_at'), phrase, opId);
    decision.status = 'pending';
    try {
      const reply = await repo.replyOwnerApproval(machine, session, replyBody, opId, dispatch);
      if (!this.model.owns(generation, scope) || this.repository !== repo) return false;
      if (reply['approval_reply'] !== true || Wire.text(reply, 'interaction_id') !== id) {
        throw new HttpFailure(502, 'owner_approval_unconfirmed');
      }
      if (matches(decision)) decision.status = 'resolved';
      this.model.pendingDecisions = this.model.pendingDecisions.filter((item: Decision): boolean => !matches(item));
      this.rebuildPendingDecisionsIndex(this.model.pendingDecisions);
      if (this.model.decision && matches(this.model.decision)) this.model.decision = undefined;
      this.host.queueRefresh();
      return true;
    } catch (error) {
      if (!this.model.owns(generation, scope) || this.repository !== repo || !matches(decision)) return false;
      decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : 'open';
      this.host.failure(error as Error);
      return false;
    }
  }

  /** Asks about an assistant-owned approval without answering it (`POST /api/v1/interactions/{id}/clarify`,
   *  `can_clarify`). `clientMsgId` stays the same for a retry of the same words. Throws when it was not delivered. */
  async askAboutApproval(decision: Decision, text: string, clientMsgId: string): Promise<void> {
    const length = Array.from(text.trim()).length; // core/ApprovalQuestion.ts approvalQuestionReady
    if (!this.model.connected || length === 0 || length > 1000) throw new Error('request_updated');
    const createdAt = Wire.text(interactionRawData(decision), 'created_at');
    const headers: Record<string, string> | undefined = createdAt ? { 'X-Persona-Interaction-Created-At': createdAt } : undefined;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    try {
      await repo.call('/api/v1/interactions/' + encodeURIComponent(decision.id) + '/clarify', 'POST',
        Wire.payload(['text', 'client_msg_id'], [text, clientMsgId]), clientMsgId, current, false, undefined, false, undefined, headers);
    } catch (error) {
      if (current()) throw error as Error;
    }
    if (!current()) throw new Error('request_updated');
  }
  async answer(option: string, values: Record<string, Object>, expected?: Decision, admit?: () => boolean, fromCard: boolean = false): Promise<void> {
    if (admit && !admit()) return;
    if (!this.model.canApprove()) return;
    const row = this.model.selected, target = this.model.target();
    let decision = expected ? this.model.pendingDecisions.find((item: Decision): boolean => item.id === expected.id && item.raw === expected.raw) : this.model.decision;
    if (!decision && expected && !this.pendingDecisionTarget && this.model.pendingDecisions.length === 0 && this.model.decision === expected) decision = expected;
    if (!decision || expected && (expected.id !== decision.id || expected.raw !== decision.raw || expected.machine !== decision.machine || expected.session !== decision.session)) { this.model.error = 'request_updated'; return; }
    const session = row.session || row.id;
    let envelope: Record<string, Object> = {};
    if (this.pendingDecisionTarget && (decision.machine !== row.machine || decision.session !== session)) {
      // Folding metadata can be on the envelope rather than inside `interaction`.
      try { envelope = Wire.parse(decision.raw); }
      catch (_) { this.model.error = 'request_updated'; return; }
    }
    if (this.pendingDecisionTarget && (this.pendingDecisionTarget !== target || !this.model.pendingDecisions.some((item: Decision): boolean => item === decision) ||
      !this.requestAtHome(row, decision.machine, decision.session, envelope) || row.manager && row.manager !== (this.model.profile.manager || this.model.rosterDefaultId))) {
      this.model.error = 'request_updated'; return;
    }
    if (!interactionCanSubmit(decision)) return;
    this.model.error = '';
    const personaQuestion = isPersonaAskUserQuestion(decision, row.kind);
    const request = new Decision();
    request.id = decision.id; request.raw = decision.raw; request.kind = decision.kind; request.revision = decision.revision;
    request.machine = decision.machine; request.session = decision.session; request.prompt = decision.prompt;
    request.options = decision.options.slice(); request.fields = decision.fields.slice(); request.status = decision.status;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    const sameSessionOwned = (): boolean =>
      this.model.owns(generation, scope) && this.model.target() === target && this.repository === repo;
    const current = (): boolean => sameSessionOwned() &&
      (this.pendingDecisionTarget === target ? this.model.pendingDecisions.some((item: Decision): boolean => item === decision) :
        !this.pendingDecisionTarget && this.model.pendingDecisions.length === 0 && this.model.decision === decision);
    const ownedDecision = decision, previousState = this.model.operationState;
    let retiredBeforeSend = false;
    let snapshotRevisionRetired = false;
    let expectedResolveRevision: number | undefined = undefined;
    const dispatch = (): boolean => {
      const revisionMatch = expectedResolveRevision === undefined || this.liveSnapshotRevision === expectedResolveRevision;
      if (!revisionMatch) snapshotRevisionRetired = true;
      const allowed = current() && ownedDecision.status === 'pending' && ownedDecision.raw === request.raw &&
        (!this.pendingDecisionTarget || this.requestAtHome(this.model.selected, request.machine, request.session, envelope)) &&
        this.model.canApprove() && revisionMatch && (!admit || admit());
      if (!allowed) retiredBeforeSend = true;
      return allowed;
    };
    if (option === 'owner_reply') {
      const rawData = interactionRawData(decision);
      const phrase = extractOwnerApprovalPhrase(rawData);
      const requestedPhrase = Wire.text(values, 'phrase');
      const targetMachine = decision.machine || Wire.text(rawData, 'machine_id') || row.machine;
      const targetSession = decision.session || Wire.text(rawData, 'session_id') || session;
      const selectedSender = typeof values['selected_sender'] === 'string' ? (values['selected_sender'] as string) : '';
      const editedText = typeof values['edited_text'] === 'string' ? (values['edited_text'] as string) : undefined;
      const denyReason = Wire.text(values, 'message') || Wire.text(values, 'feedback');
      const ackHardBlocks = values['ack_hard_blocks'] === true;
      if (!phrase || !interactionCanUseOwnerApprovalPhrase(decision, selectedSender, editedText, denyReason, ackHardBlocks) ||
        (requestedPhrase && requestedPhrase !== phrase) || !targetMachine || !targetSession) {
        this.model.error = 'request_updated';
        return;
      }
      let opId: string;
      try { opId = util.generateRandomUUID().toLowerCase(); }
      catch (error) { this.host.failure(error as Error); return; }
      const createdAt = Wire.text(rawData, 'created_at');
      const replyBody = buildOwnerApprovalReplyBody(decision.id, createdAt, phrase, opId);
      decision.status = 'pending';
      this.model.operationState = 'pending';
      try {
        const reply = await repo.replyOwnerApproval(targetMachine, targetSession, replyBody, opId, dispatch);
        if (!current()) return;
        if (reply['approval_reply'] !== true || Wire.text(reply, 'interaction_id') !== decision.id) {
          throw new HttpFailure(502, 'owner_approval_unconfirmed');
        }
      } catch (error) {
        if (!current()) return;
        if (retiredBeforeSend) {
          if (decision.status === 'pending' && decision.raw === request.raw) {
            decision.status = 'open';
            if (this.model.operationState === 'pending') this.model.operationState = previousState;
          }
          return;
        }
        const gone = error instanceof HttpFailure && error.status === 410;
        decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : gone ? 'cancelled' : 'open';
        this.model.operationState = ['pending', 'unknown'].includes(decision.status) ? decision.status : 'failed';
        this.host.failure(error as Error);
        if (error instanceof HttpFailure && (error.status === 409 || error.status === 410)) await this.model.loadChat(row);
        return;
      }
      if (!current()) return;
      decision.status = 'resolved';
      this.model.operationState = 'done';
      if (this.model.demo && this.demoRepository === repo) this.host.refreshDemo();
      try { await this.model.loadChat(row); } catch (error) { if (this.model.owns(generation, scope) && this.repository === repo && this.model.target() === target) this.host.failure(error as Error); }
      return;
    }
    let submittedResolution: Record<string, Object> | undefined = undefined;
    try { submittedResolution = interactionResolution(request, option, values); } catch (_) {}
    const needsQuickGuard = !fromCard && submittedResolution !== undefined && isQuickApprovePayload(submittedResolution);
    const activeManager = this.activeManager();
    const expectedMachine = request.machine || row.machine;
    const expectedSession = request.session || session;
    const occurrence = interactionCreatedAt(request) || undefined;
    if (needsQuickGuard) {
      if (interactionRequiresFullCardReview(request) || interactionOutwardCard(request) || interactionOutboundBodyBlocked(request)) {
        this.model.error = 'request_updated';
        return;
      }
      const matchingLoaded = this.matchingLiveSnapshotsFor(
        request.id,
        occurrence,
        activeManager,
        expectedMachine,
        expectedSession
      );
      if (matchingLoaded.length > 0 && !canQuickAnswerCard(request.id, occurrence, true, false, matchingLoaded)) {
        this.model.error = 'request_updated';
        return;
      }
      if (!establishesReviewState(matchingLoaded) && typeof repo.decisions !== 'function') {
        this.model.error = 'request_updated';
        return;
      }
    }
    decision.status = 'pending';
    if (!personaQuestion) this.model.operationState = 'pending';
    let resolveResult: Record<string, Object> = {};
    try {
      if (needsQuickGuard) {
        const startSnapshotRevision = this.liveSnapshotRevision;
        expectedResolveRevision = startSnapshotRevision;
        resolveResult = await guardQuickApproval<Record<string, Object>>({
          id: request.id,
          group: scope,
          manager: activeManager,
          machine: expectedMachine,
          session: expectedSession,
          occurrence: occurrence,
          body: submittedResolution!,
          payloadRequiresReview: interactionRequiresFullCardReview(request),
          payloadIsOutwardCard: interactionOutwardCard(request) || interactionOutboundBodyBlocked(request),
          liveLoaded: this.liveObservedCardSnapshots(),
          fetchLiveCards: async (): Promise<readonly QuickApprovalCardSnapshot[]> => {
            if (typeof repo.decisions !== 'function') {
              throw new Error(QUICK_APPROVAL_NEEDS_CONFIRMATION);
            }
            const readOrder = ++this.liveReadOrder;
            const rows = await repo.decisions();
            const stillOwned = this.model.owns(generation, scope) && this.repository === repo;
            if (!stillOwned) throw new Error('request_updated');
            const activeRows: Record<string, Object>[] = [];
            const snapshots: QuickApprovalCardSnapshot[] = [];
            for (const rowData of rows) {
              const snap = quickApprovalSnapshotFromWire(rowData, { group: scope, authoritativeLive: true });
              if (!snap) continue;
              if (snap.manager && activeManager && snap.manager !== activeManager) continue;
              activeRows.push(rowData);
              snapshots.push(snap);
            }
            // Decouple cache commit from pending-approval admission:
            // If this live fetch is still newer than the last committed read order on the same
            // (generation, scope, repo), ALWAYS commit its authoritative rows (e.g. requires_review=true)
            // even when an older ordinary GET moved liveSnapshotRevision while we were in flight.
            const revisionMovedBeforeCommit = this.liveSnapshotRevision !== startSnapshotRevision;
            if (readOrder >= this.liveCommittedReadOrder) {
              this.recordLiveObservedInteractions(activeRows, readOrder);
            } else {
              throw new Error(QUICK_APPROVAL_NEEDS_CONFIRMATION);
            }
            if (!current() || revisionMovedBeforeCommit) {
              throw new Error(QUICK_APPROVAL_NEEDS_CONFIRMATION);
            }
            expectedResolveRevision = this.liveSnapshotRevision;
            return snapshots;
          },
          resolve: async (): Promise<Record<string, Object>> => {
            if (!current() || this.liveSnapshotRevision !== expectedResolveRevision) {
              throw new Error(QUICK_APPROVAL_NEEDS_CONFIRMATION);
            }
            return await repo.resolve(request, option, values, util.generateRandomUUID(), dispatch, fromCard);
          }
        });
      } else {
        resolveResult = await repo.resolve(request, option, values, util.generateRandomUUID(), dispatch, fromCard);
      }
    } catch (error) {
      const stillCurrentDecision = current();
      if (!stillCurrentDecision) {
        if (sameSessionOwned() && (snapshotRevisionRetired || retiredBeforeSend ||
          (error instanceof Error && error.message === QUICK_APPROVAL_NEEDS_CONFIRMATION))) {
          if (!personaQuestion && this.model.operationState === 'pending') {
            this.model.operationState = previousState;
          }
          this.model.error = 'request_updated';
        }
        return;
      }
      if (error instanceof Error && error.message === QUICK_APPROVAL_NEEDS_CONFIRMATION) {
        if (decision.status === 'pending' && decision.raw === request.raw) {
          decision.status = 'open';
          if (!personaQuestion && this.model.operationState === 'pending') this.model.operationState = previousState;
        }
        this.model.error = 'request_updated';
        return;
      }
      if (retiredBeforeSend) {
        if (decision.status === 'pending' && decision.raw === request.raw) {
          decision.status = 'open';
          if (!personaQuestion && this.model.operationState === 'pending') this.model.operationState = previousState;
        }
        if (snapshotRevisionRetired || needsQuickGuard) {
          this.model.error = 'request_updated';
        }
        return;
      }
      const gone = error instanceof HttpFailure && error.status === 410;
      decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : gone ? 'cancelled' : 'open';
      if (!personaQuestion) this.model.operationState = ['pending', 'unknown'].includes(decision.status) ? decision.status : 'failed';
      this.host.failure(error as Error);
      if (error instanceof HttpFailure && (error.status === 409 || error.status === 410)) await this.model.loadChat(row);
      return;
    }
    if (!current()) return;
    if (resolveResult['already'] === true && decision.kind === 'question') {
      const resInfo = parseResolutionInfo(resolveResult);
      if (resInfo.answered_by === 'assistant') {
        this.keepDelegatedAnswer(decision, resInfo.answered_by, resInfo.reason, resInfo.answers);
      }
    }
    const serverResolution = Wire.object(resolveResult, 'resolution');
    const authoritativeResolution = resolveResult['already'] === true && Object.keys(serverResolution).length > 0
      ? serverResolution
      : submittedResolution;
    if (authoritativeResolution) {
      decision.resolution = authoritativeResolution;
      if (expected && expected !== decision) expected.resolution = authoritativeResolution;
    }
    const viaWire = answeredViaToWire(parseAnsweredVia(resolveResult['answered_via']));
    if (viaWire) {
      const parsedRaw = Wire.parse(decision.raw);
      parsedRaw['answered_via'] = viaWire;
      try { decision.raw = JSON.stringify(parsedRaw); } catch (_) { /* Keep the acknowledged decision. */ }
      if (expected && expected !== decision) expected.raw = decision.raw;
    }
    decision.status = 'resolved';
    if (expected && expected !== decision) expected.status = 'resolved';
    if (!personaQuestion) this.model.operationState = 'done';
    if (this.model.demo && this.demoRepository === repo) this.host.refreshDemo();
    // A refresh failure cannot turn an acknowledged approval into another sendable decision.
    try { await this.model.loadChat(row); } catch (error) { if (this.model.owns(generation, scope) && this.repository === repo && this.model.target() === target) this.host.failure(error as Error); }
  }
}
