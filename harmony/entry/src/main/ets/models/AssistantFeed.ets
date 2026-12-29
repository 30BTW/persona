import { AssistantPlanController } from './AssistantPlanController';
import { AssistantTodoController } from './AssistantTodoController';
import type { AssistantFeedHost, AssistantRouteSnapshot } from './AssistantFeedActions';
import { feedSnapshot, hasId, segment, updated } from './AssistantFeedActions';
import type { BriefAction, BriefRoute } from './BriefRowActions';
import { BriefRowLedger, briefLedgerFor, briefRowPath, briefTake, briefWritable } from './BriefRowActions';
import { Wire, ResourceRow } from './Wire';
import {
  readLegacyTodoPages,
  domainDetailRow,
  isRouteAbsenceFailure,
  routeAbsenceEvidenceFromError,
  readCompleteCursorPages
} from './TaskRouteCompat';
import {
  directoryDomains,
  mergeDomainDirectoryPages,
  resolveTodoDomainCapabilities,
  type TodoDomainCapability,
  type TodoDomainDirectoryPage,
  type TodoDomainManagerEntry
} from './TodoDomainRead';
import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import type { ConversationTray } from './ConversationTrayWire';
import type { TraySyncDecision, TraySyncSnapshot } from './AssistantTrays';
import { acceptConversationTrayRecord, parseConversationTrayRecord } from './SessionArchive';
import {
  SURFACE_STREAM_EVENT_TYPE,
  SurfaceStreamReducer,
  SurfaceStreamStore
} from '../core/SurfaceStream';
import type { SurfaceStreamEnvelopeResult } from '../core/SurfaceStream';
import { SnapshotIndexCache, SnapshotStringSetCache } from '../core/ChatDiagnostics';
import type {
  OutboundMention,
  OutboundSendersSnapshot,
  OutboundSenderState,
  RawMentionInput
} from '../core/OutboundSenders';
import {
  buildInboxSendersPath,
  EMPTY_SENDERS_SNAPSHOT,
  extractDeliveredState,
  isDeliveredUnknown,
  isEligibleSenderSource,
  outboundSenderErrorKey,
  OutboundSendersCache,
  parseOutboundMentions,
  pickAvailableSenderKey,
  resolveOutboundSenderState,
  sanitizeOutboundMentions,
  shouldInvalidateInboxSenders
} from '../core/OutboundSenders';
import type { FeedPathOptions, PagedFeedSnapshot, TailPageLane, TailReadState } from '../core/FeedTailProtocol';
import {
  advanceTailReadState,
  buildConversationFeedPath,
  buildNextFeedSyncPath,
  ConversationCausality,
  ConversationFeedWindow,
  FeedPageOrder,
  conversationFeedWindow,
  forgetConversationFeed,
  latestFeedInstant,
  mergeFeedRows,
  createInitialTailReadState,
  DEFAULT_FEED_TAIL_LIMIT,
  hydrateFeedItemsWithPlans,
  MAIN_FEED_TAIL_LIMIT,
  parsePagedFeedSnapshot,
  resolveFeedItemPlan,
  shouldPrunePendingPlans,
  supportsFeedTail
} from '../core/FeedTailProtocol';

export type { FeedPathOptions, PagedFeedSnapshot, TailPageLane, TailReadState };
export {
  advanceTailReadState,
  buildNextFeedSyncPath,
  createInitialTailReadState,
  DEFAULT_FEED_TAIL_LIMIT,
  hydrateFeedItemsWithPlans,
  MAIN_FEED_TAIL_LIMIT,
  shouldPrunePendingPlans
};

const ASSISTANT_FEED_FULL_FEATURE: string = 'feed_full';

export interface DecisionBlockerState {
  readonly dialog: string;
  readonly mid: string;
  readonly sid: string;
  readonly recorded: boolean;
  readonly choice?: string;
  readonly round?: string;
  readonly fixedResponse?: string;
  readonly customReply?: boolean;
  readonly askId?: string;
  readonly origin?: string;
}

// The tray displays the exact recorded choice even when delivery to the Agent was refused.
function recordedBlocker(error: Record<string, Object>, choice: string, round: string, fixedResponse?: string,
  askId?: string, origin?: string): DecisionBlockerState {
  const dialog = Wire.text(error, 'dialog'), mid = Wire.text(error, 'machine_id'), sid = Wire.text(error, 'session_id');
  if (askId !== undefined) return { dialog, mid, sid, recorded: true, choice, round, customReply: true, askId, origin };
  return { dialog, mid, sid, recorded: true, choice, round, fixedResponse };
}

function makeMessageClientId(counter: number): string {
  return 'msg-' + Date.now().toString(36) + '-' + String(counter) + '-' + Math.random().toString(36).slice(2, 10);
}

function parseCreatedAtStamp(raw: Object | undefined | null): number {
  if (typeof raw === 'number' && Number.isFinite(raw)) {
    return raw > 0 && raw < 1e12 ? raw * 1000 : raw;
  }
  if (typeof raw === 'string') {
    const s = raw.trim();
    if (!s) return 0;
    if (/^\d+(?:\.\d+)?$/.test(s)) {
      const n = Number(s);
      if (Number.isFinite(n)) return n > 0 && n < 1e12 ? n * 1000 : n;
    }
    const parsed = Date.parse(s);
    return Number.isFinite(parsed) ? parsed : 0;
  }
  return 0;
}

function generateClientUuidV4(): string {
  const hex = '0123456789abcdef';
  let out = '';
  for (let i = 0; i < 36; i++) {
    if (i === 8 || i === 13 || i === 18 || i === 23) {
      out += '-';
    } else if (i === 14) {
      out += '4';
    } else if (i === 19) {
      out += hex.charAt((Math.floor(Math.random() * 16) & 0x3) | 0x8);
    } else {
      out += hex.charAt(Math.floor(Math.random() * 16));
    }
  }
  return out;
}

export interface FeedAcceptVerificationItem {
  readonly todo_id: string;
  readonly asked_at?: string;
}

export interface FeedAcceptVerificationResult {
  readonly todo_id: string;
  readonly result: string;
  readonly code?: string;
  readonly error?: string;
}

export interface FeedAcceptVerificationsReply {
  readonly results: FeedAcceptVerificationResult[];
  readonly accepted: number;
  readonly handled: number;
  readonly skipped: number;
  readonly failed: number;
  readonly detailCode?: string;
}

export function conversationFeedPath(
  conversation: string,
  manager: string,
  cursor: string = '',
  since: string = '',
  options?: FeedPathOptions
): string {
  return buildConversationFeedPath(conversation, manager, cursor, since, options);
}

export function supportsFeedTailForManager(managerInfo: Record<string, Object> | undefined): boolean {
  return supportsFeedTail(managerInfo);
}

export function parsePagedFeedResponse(
  response: Record<string, Object> | undefined,
  conversation: string = ''
): PagedFeedSnapshot {
  return parsePagedFeedSnapshot(response, conversation);
}

export function resolveFeedPlan(
  item: Record<string, Object>,
  planIndex: Record<string, Record<string, Object>>,
  conversation: string = ''
): Record<string, Object> | undefined {
  return resolveFeedItemPlan(item, planIndex, conversation);
}

function draftPlaceholder(value: string): string {
  const match = /【[^】\n]*】|\{\{[^}\n]*\}\}/.exec(value);
  return match ? match[0] : '';
}

interface BriefRowOwner {
  manager: string;
  target?: ResourceRow;
}

// Rows from a scoped read can omit ownership, but an explicit mismatch is never evidence for this owner.
function briefOwned(row: Record<string,Object>, group: string, manager: string): boolean {
  return (!Wire.has(row,'group') || row['group']===group) && (!Wire.has(row,'manager') || row['manager']===manager);
}

function responseHeaderValue(headers: Record<string, string> | undefined, name: string): string {
  if (!headers) return '';
  const wanted = name.toLowerCase();
  const key = Object.keys(headers).find((candidate: string): boolean => candidate.toLowerCase() === wanted);
  return key ? headers[key] || '' : '';
}

/** Editable values kept separately from the server's immutable plan until the owner presses Start. */
@ObservedV2
export class PlanEditTask {
  @Trace title: string = '';
  @Trace prompt: string = '';
  @Trace machine: string = '';
  @Trace cwd: string = '';
  @Trace launcher: string = '';
  @Trace model: string = '';
  @Trace effort: string = '';
  @Trace permission: string = '';
  @Trace readonly: boolean = false;

  constructor(source: Record<string, Object> = {}) {
    this.title = Wire.text(source, 'title');
    this.prompt = Wire.text(source, 'prompt');
    this.machine = Wire.text(source, 'machine');
    this.cwd = Wire.text(source, 'cwd');
    this.launcher = Wire.text(source, 'launcher');
    this.model = Wire.text(source, 'model');
    this.effort = Wire.text(source, 'effort');
    this.permission = Wire.text(source, 'permission', 'default');
    this.readonly = Wire.bool(source, 'readonly');
    if (this.readonly) this.permission = 'plan';
  }

  value(key: string): string {
    if (key === 'title') return this.title;
    if (key === 'prompt') return this.prompt;
    if (key === 'machine') return this.machine;
    if (key === 'cwd') return this.cwd;
    if (key === 'launcher') return this.launcher;
    if (key === 'model') return this.model;
    if (key === 'effort') return this.effort;
    if (key === 'permission') return this.permission;
    return '';
  }
}

export interface DecisionImageFetchResult {
  readonly bytes?: ArrayBuffer;
  readonly status: number;
  readonly permanent: boolean;
}

/** Scoped, in-memory projection of one assistant conversation's real Hub feed. */
@ObservedV2
export class AssistantFeedModel {
  @Trace briefRows: BriefRowLedger = new BriefRowLedger();
  @Trace loading: boolean = false;
  @Trace loadingMore: boolean = false;
  @Trace error: string = '';
  @Trace todoError: string = '';
  @Trace todosReady: boolean = false;
  @Trace itemLookupStatus: string = '';
  @Trace conversationId: string = '';
  @Trace owner: string = '';
  @Trace items: Record<string, Object>[] = [];
  @Trace plans: Record<string, Object> = {};
  @Trace freshPlanIds: string[] = [];
  @Trace loadingPlanIds: string[] = [];
  @Trace planActionErrors: Record<string, Object> = {};
  @Trace planActionMessages: Record<string, Object> = {};
  @Trace planActionTodoIds: Record<string, Object> = {};
  @Trace planPermissionPreviews: Record<string, Record<string, Object>> = {};
  @Trace planPermissionLoading: Record<string, boolean> = {};
  @Trace planPermissionErrors: Record<string, string> = {};
  @Trace planPermissionChanged: Record<string, boolean> = {};
  @Trace planPermissionOverrides: Record<string, Record<string, string>> = {};
  @Trace planOwnerConfirmed: Record<string, Record<string, string>> = {};
  @Trace taskCards: Record<string, Object>[] = [];
  @Trace todos: Record<string, Object>[] = [];
  @Trace directoryTodos: Record<string,Object>[] = [];
  @Trace views: Record<string, Object> = {};
  @Trace viewActions: Record<string, Object> = {};
  @Trace viewBlocks: string[] = [];
  @Trace surfaceRevision: number = 0;
  private surfaceStore: SurfaceStreamStore = new SurfaceStreamStore();
  @Trace nextCursor: string = '';
  @Trace hasLoaded: boolean = false;
  @Trace feedUnavailable: boolean = false;
  @Trace editing: boolean = false;
  @Trace editingPlanId: string = '';
  @Trace editingPlanVersion: string = '';
  @Trace editTasks: PlanEditTask[] = [];
  @Trace rememberPlans: string[] = [];
  @Trace busyKeys: string[] = [];
  @Trace uncertainKeys: string[] = [];
  @Trace acceptingVerifications: boolean = false;
  @Trace acceptAllError: string = '';
  @Trace pendingMessageIds: string[] = [];
  @Trace messageDrafts: Record<string, Object> = {};
  @Trace messageSenders: Record<string, Object> = {};
  @Trace messageSendersLoading: string[] = [];
  @Trace messageSendersFailed: string[] = [];
  @Trace messageSendersRevision: number = 0;
  @Trace messageSenderChoices: Record<string, Object> = {};
  @Trace messageMentionsMap: Record<string, Object> = {};
  @Trace laterPutAsideKeys: string[] = [];
  @Trace writeBackLaterIds: string[] = [];
  @Trace decisionOutcomes: Record<string, string> = {};
  @Trace decisionErrors: Record<string, string> = {};
  @Trace decisionBlockers: Record<string, DecisionBlockerState> = {};
  @Trace decisionArmedKey: string = '';
  @Trace replyOpenKeys: string[] = [];
  @Trace replyDrafts: Record<string, string> = {};
  @Trace replyStates: Record<string, string> = {};
  @Trace replyErrors: Record<string, string> = {};
  @Trace verifyReturnOpenKeys: string[] = [];
  @Trace verifyReturnDrafts: Record<string, string> = {};
  @Trace verifyReturnCriterion: Record<string, string> = {};
  @Trace verifyReturnStates: Record<string, string> = {};
  @Trace verifyReturnErrors: Record<string, string> = {};
  @Trace summaryTrayRequestSeq: number = 0;
  @Trace summaryTrayRequestConversation: string = '';
  private generation: number = 0;
  private sendersCache: OutboundSendersCache;
  private uncertainMessageClientIds: Map<string, string> = new Map();
  private messageClientIdSeq: number = 0;
  private readonly itemsByIdCache: SnapshotIndexCache<Record<string, Object>> = new SnapshotIndexCache<Record<string, Object>>();
  private readonly dirTodosByIdCache: SnapshotIndexCache<Record<string, Object>> = new SnapshotIndexCache<Record<string, Object>>();
  private readonly viewBlocksSetCache: SnapshotStringSetCache = new SnapshotStringSetCache();
  private readonly planController: AssistantPlanController;
  private readonly todoController: AssistantTodoController;

  constructor(now: () => number = (): number => Date.now()) {
    this.sendersCache = new OutboundSendersCache(now);
    const host: AssistantFeedHost = {
      client: (): ClientModel | undefined => this.client,
      repository: (): HubRepository | undefined => this.repository,
      generation: (): number => this.generation,
      current: (run: number): boolean => this.current(run),
      routeSnapshot: (): AssistantRouteSnapshot => this.routeSnapshot(),
      routeIsCurrent: (snapshot: AssistantRouteSnapshot): boolean => this.routeIsCurrent(snapshot),
      routeAdmitted: (): boolean => this.routeAdmitted(),
      ownerPath: (path: string): string => this.ownerPath(path),
      blocked: (path: string): boolean => this.blocked(path),
      markBusy: (key: string, value: boolean): void => this.markBusy(key, value),
      markUncertain: (path: string, value: boolean): void => this.markUncertain(path, value),
      refreshTodos: (run: number): Promise<void> => this.refreshTodos(run),
      refreshDecisionTodos: (run: number): Promise<boolean> => this.readTodos(run),
      errorKey: (error: Error): string => this.errorKey(error),
      isMainConversation: (): boolean => this.isMainConversation(),
      editTask: (task: Record<string, Object>): PlanEditTask => new PlanEditTask(task),
      recordedBlocker: (error: Record<string, Object>, choice: string, round: string, fixedResponse?: string,
        askId?: string, origin?: string): DecisionBlockerState => recordedBlocker(error, choice, round, fixedResponse, askId, origin),
      nextMessageId: (): string => makeMessageClientId(++this.messageClientIdSeq)
    };
    this.planController = new AssistantPlanController(this, host);
    this.todoController = new AssistantTodoController(this, host);
  }

  private feedWindow: ConversationFeedWindow = new ConversationFeedWindow();
  private windowKey: string = '';
  get timeline(): ConversationCausality { return this.feedWindow.timeline; }
  private machineId: string = '';
  private pageRead: number = 0;
  private pageOrder: FeedPageOrder = new FeedPageOrder();
  private todoRead: number = 0;
  private itemLookupSequence: number = 0;
  private lastPlanPage: number = 0;
  private tailState: TailReadState = createInitialTailReadState(false);
  private tailPendingPlanIds: string[] = [];
  private tailHasPendingPlanIds: boolean = false;
  private clientGeneration: number = -1;
  private scopeKey: string = '';
  private targetKey: string = '';
  private client: ClientModel | undefined;
  private repository: HubRepository | undefined;
  private routeAdmission: (() => boolean) | undefined;
  private routeAdmissionRevision: number = 0;
  @Trace serverTraySnapshot: TraySyncSnapshot | undefined = undefined;
  @Trace serverTrayRevision: number = 0;
  private refreshPromise: Promise<void> | undefined;
  private refreshRun: number = -1;
  private offEvents: (() => void) | undefined;
  private eventRefreshTimer: number = -1;
  private eventRefreshDueAt: number = 0;
  private refreshAfterFlight?: Promise<void>;
  private headRecoveryAttempts: number = 0;
  private lastEventRefreshAt: number = 0;
  private lastTodosReadAt: number = 0;
  private todosDirty: boolean = false;

  private current(run: number): boolean {
    const client = this.client;
    if (!client || run !== this.generation || !client.owns(this.clientGeneration, this.scopeKey) ||
      client.scope() !== this.scopeKey || client.target() !== this.targetKey) return false;
    // A reconnect can replace the transport while the selected conversation stays the same.
    try { return client.repo() === this.repository; } catch (_) { return false; }
  }

  /** The host supplies route visibility. Existing non-routed callers remain admitted by default. */
  setRouteAdmission(admit?: () => boolean): void {
    this.routeAdmission = admit;
    this.routeAdmissionRevision++;
  }

  private routeSnapshot(): AssistantRouteSnapshot {
    return { revision: this.routeAdmissionRevision, admit: this.routeAdmission };
  }

  private routeIsCurrent(snapshot: AssistantRouteSnapshot): boolean {
    try { return this.routeAdmissionRevision === snapshot.revision && (!snapshot.admit || snapshot.admit()); }
    catch (_) { return false; }
  }

  private routeAdmitted(): boolean {
    const snapshot: AssistantRouteSnapshot = this.routeSnapshot();
    return this.routeIsCurrent(snapshot);
  }

  private clearState(rewrite: boolean = false): void {
    this.loading = false; this.loadingMore = false; this.error = ''; this.todoError = ''; this.todosReady = false; this.itemLookupStatus = '';
    this.planController.reset(); this.lastPlanPage = 0;
    this.tailState = createInitialTailReadState(false); this.tailPendingPlanIds = []; this.tailHasPendingPlanIds = false;
    this.items = []; this.plans = {}; this.freshPlanIds = []; this.loadingPlanIds = []; this.planActionErrors = {}; this.planActionMessages = {}; this.planActionTodoIds = {}; this.taskCards = []; this.todos = []; this.directoryTodos = [];
    this.planPermissionPreviews = {}; this.planPermissionLoading = {}; this.planPermissionErrors = {}; this.planPermissionChanged = {}; this.planPermissionOverrides = {}; this.planOwnerConfirmed = {};
    this.views = {}; this.viewActions = {}; this.viewBlocks = []; this.surfaceStore.clear(); this.surfaceRevision++; this.nextCursor = ''; this.hasLoaded = false; this.feedUnavailable = false;
    this.serverTraySnapshot = undefined; this.serverTrayRevision++;
    this.summaryTrayRequestConversation = '';
    this.editing = false; this.editingPlanId = ''; this.editingPlanVersion = ''; this.editTasks = []; this.rememberPlans = [];
    this.busyKeys = []; this.uncertainKeys = []; this.pendingMessageIds = []; this.messageDrafts = {};
    this.messageSenders = {}; this.messageSendersLoading = []; this.messageSendersFailed = []; this.messageSendersRevision = 0;
    this.messageSenderChoices = {}; this.messageMentionsMap = {};
    this.sendersCache.clear(); this.uncertainMessageClientIds.clear();
    this.acceptingVerifications = false; this.acceptAllError = '';
    this.laterPutAsideKeys = []; this.writeBackLaterIds = [];
    this.decisionOutcomes = {}; this.decisionErrors = {}; this.decisionBlockers = {}; this.decisionArmedKey = '';
    // Drafts keyed by task and ask round remain local to this owner on rewind.
    if (!rewrite) {
      this.replyDrafts = {}; this.verifyReturnDrafts = {}; this.verifyReturnCriterion = {};
    }
    this.replyOpenKeys = []; this.replyStates = {}; this.replyErrors = {};
    this.verifyReturnOpenKeys = []; this.verifyReturnStates = {}; this.verifyReturnErrors = {};
  }

  /** Captures one conversation's generation, scope, selected identity and repository before starting any reads. */
  async open(model: ClientModel, row: ResourceRow, load: boolean = true, routeAdmission?: () => boolean): Promise<void> {
    this.close();
    if (routeAdmission) this.setRouteAdmission(routeAdmission);
    const run = this.generation;
    if (row.kind !== 'conversation' || !row.id || model.target() !== model.target(row)) {
      this.error = 'request_updated';
      return;
    }
    const owner = row.manager || model.profile.manager;
    if (owner !== model.profile.manager) {
      this.error = 'request_updated';
      return;
    }
    let repository: HubRepository;
    try { repository = model.repo(); } catch (_) { this.error = 'offline'; return; }
    this.client = model;
    this.briefRows = briefLedgerFor(model);
    this.repository = repository;
    this.clientGeneration = model.connectionGeneration();
    this.scopeKey = model.scope();
    this.targetKey = model.target(row);
    this.machineId = row.machine;
    this.conversationId = row.id;
    this.owner = owner;
    const cachedTray = model.conversationTraySnapshot?.(row.id);
    if (cachedTray) {
      this.serverTraySnapshot = cachedTray;
      this.serverTrayRevision++;
    }
    if (!this.current(run)) { this.error = 'request_updated'; return; }
    this.windowKey = JSON.stringify([this.targetKey, model.profile.hubId, model.profile.id, owner, model.pairingRevision?.()]);
    this.feedWindow = conversationFeedWindow(model, this.windowKey);
    const unbind = this.feedWindow.bind(repository, this.targetKey, (external: boolean, rewrite: boolean): void => this.advanceWindow(external, rewrite));
    let mounted = true;
    const off = model.observeEvents((raw: string): void => {
      if (mounted) this.receiveEvent(raw, this.generation);
    });
    this.offEvents = (): void => { mounted = false; off(); unbind(); };
    if (load) await this.refresh();
  }

  /** Accepts a parsed server `tray` payload monotonically (`epoch`/`rev`, `#26059`). */
  acceptServerTray(rawTray: Object | undefined | null): boolean {
    const viaClient: TraySyncSnapshot | undefined = this.client?.acceptConversationTrayPayload?.(this.conversationId, rawTray);
    const parsed: ConversationTray | undefined = viaClient ? viaClient.tray : parseConversationTrayRecord(rawTray);
    const decision: TraySyncDecision = acceptConversationTrayRecord(this.serverTraySnapshot, parsed);
    if (!decision.accepted || !decision.snapshot) return false;
    this.serverTraySnapshot = decision.snapshot;
    this.serverTrayRevision++;
    return true;
  }

  private clearEventRefreshTimer(): void {
    this.refreshAfterFlight = undefined;
    this.eventRefreshDueAt = 0;
    if (this.eventRefreshTimer !== -1) {
      clearTimeout(this.eventRefreshTimer);
      this.eventRefreshTimer = -1;
    }
  }

  private scheduleEventRefresh(run: number, dirtyTodos: boolean, minDelayMs: number = 400): void {
    if (!this.current(run) || this.feedUnavailable) return;
    if (dirtyTodos) this.todosDirty = true;
    if (this.refreshAfterFlight) return;
    const now = Date.now();
    const elapsed = this.lastEventRefreshAt > 0 ? Math.max(0, now - this.lastEventRefreshAt) : 1500;
    const waitMs = Math.max(minDelayMs, elapsed < 1500 ? 1500 - elapsed : 0);
    // Keep the earliest deadline. A deferred todo refresh must not hold up a feed head.
    if (this.eventRefreshTimer !== -1) {
      if (this.eventRefreshDueAt <= now + waitMs) return;
      this.clearEventRefreshTimer();
    }
    this.eventRefreshDueAt = now + waitMs;
    const timer: number = setTimeout((): void => {
      if (this.eventRefreshTimer !== timer) return;
      this.eventRefreshTimer = -1;
      this.eventRefreshDueAt = 0;
      if (!this.current(run)) return;
      if (this.refreshRun === run && this.refreshPromise) {
        // The active GET predates the delivery. Its owner schedules one trailing read.
        this.refreshAfterFlight = this.refreshPromise;
        return;
      }
      this.refresh(true).catch((error: Error): void => {
        if (this.current(run)) this.error = this.errorKey(error);
      });
    }, waitMs);
    this.eventRefreshTimer = timer;
  }

  private scheduleHeadRecovery(run: number): void {
    if (!this.current(run) || this.feedUnavailable || this.headRecoveryAttempts >= 3 || this.eventRefreshTimer !== -1 || this.refreshAfterFlight) return;
    this.headRecoveryAttempts++;
    if (this.refreshRun === run && this.refreshPromise) { this.refreshAfterFlight = this.refreshPromise; return; }
    this.scheduleEventRefresh(run, false);
  }
  private advanceWindow(fromTranscript: boolean, rewrite: boolean): void {
    if (!this.current(this.generation)) return;
    // A clear also retires orphaned live views that raced the very first page.
    // A cold page can continue its own initial read. Retire other requests and
    // mutations together, then resume the new segment with an unscoped head.
    const cold = !this.hasLoaded && !this.items.length && !this.pageRead;
    const first = !fromTranscript && !this.hasLoaded && !this.items.length && this.pageRead === 1;
    const continuing = !rewrite && (cold || first);
    const pending = this.loading, tail = this.tailState.tailSupported;
    const retained = this.feedWindow.retainedNotices(this.items);
    if (!continuing) { this.clearEventRefreshTimer(); this.headRecoveryAttempts = 0; }
    if (rewrite) this.pageOrder.stash(this.items, this.messageDrafts);
    else this.pageOrder = new FeedPageOrder();
    this.clearState(rewrite);
    if (retained.length) this.mergeItems(retained);
    if (continuing) { this.loading = pending; this.tailState = createInitialTailReadState(tail); return; }
    this.generation++; this.refreshPromise = undefined; this.refreshRun = -1;
    this.scheduleEventRefresh(this.generation, true);
  }

  close(): void {
    this.offEvents?.(); this.offEvents = undefined;
    this.windowKey = ''; this.feedWindow = new ConversationFeedWindow();
    this.pageOrder = new FeedPageOrder();
    this.machineId = ''; this.owner = ''; this.conversationId = ''; this.pageRead = 0;
    this.clearEventRefreshTimer();
    this.headRecoveryAttempts = 0;
    this.lastEventRefreshAt = 0; this.lastTodosReadAt = 0; this.todosDirty = false;
    this.setRouteAdmission(undefined);
    this.generation++;
    this.client = undefined; this.repository = undefined; this.refreshPromise = undefined; this.refreshRun = -1;
    this.clientGeneration = -1; this.scopeKey = ''; this.targetKey = '';
    this.clearState();
  }

  private mergeViews(views: Record<string, Object>): void {
    this.views = this.feedWindow.mergeViews(this.views, views, this.conversationId, this.owner);
  }
  private mergeViewActions(actions: Record<string, Object>): void {
    const next: Record<string, Object> = {};
    for (const key of Object.keys(this.viewActions)) next[key] = this.viewActions[key];
    for (const key of Object.keys(actions)) {
      const incoming = Wire.record(actions[key]), previous = Wire.record(next[key]);
      if (Wire.text(incoming, 'key') !== key || !Wire.text(incoming, 'action') || !Wire.text(incoming, 'client_msg_id') || !Wire.text(incoming, 'status')) continue;
      if (Object.keys(previous).length) {
        const immutable = ['action', 'client_msg_id', 'page', 'version', 'text'];
        const previousValues = Wire.object(previous, 'values'), incomingValues = Wire.object(incoming, 'values');
        if (immutable.some((field: string): boolean => feedSnapshot(previous[field] ?? '') !== feedSnapshot(incoming[field] ?? '')) ||
          (Wire.text(previous, 'kind') || 'action') !== (Wire.text(incoming, 'kind') || 'action') ||
          Object.keys(previousValues).length !== Object.keys(incomingValues).length || Object.keys(previousValues).some((name: string): boolean => previousValues[name] !== incomingValues[name]) ||
          Wire.number(incoming, 'revision') <= Wire.number(previous, 'revision')) continue;
      }
      next[key] = incoming;
    }
    this.viewActions = next;
  }
  private mergeViewBlocks(keys: string[]): void {
    const next = this.viewBlocks.slice();
    for (const key of keys) if (key && key.length <= 512 && !/[\u0000-\u001f\u007f]/.test(key) && !next.includes(key)) next.push(key);
    this.viewBlocks = next;
  }
  surfaceReducer(key: string): SurfaceStreamReducer | undefined {
    return this.surfaceStore.get(key);
  }
  applySurfaceStreamEnvelope(frame: Record<string, Object>): SurfaceStreamEnvelopeResult {
    const res = this.surfaceStore.applyEnvelope(frame);
    if (res.ok) {
      this.surfaceRevision++;
      if (res.registered && res.viewKey && res.version >= 1) {
        const reducer = this.surfaceStore.get(res.surfaceId);
        if (reducer) {
          const envelope = Wire.payload(
            ['id', 'conversation', 'version', 'view'],
            [res.viewKey, this.conversationId, res.version, reducer.buildView()]
          );
          this.mergeViews(Wire.payload([res.viewKey], [envelope]));
          if (!res.viewKey.startsWith('view_')) {
            this.mergeViewBlocks([res.viewKey]);
          }
        }
      }
    }
    return res;
  }
  private receiveEvent(raw: string, run: number): void {
    if (!this.current(run) || raw.length > 2 * 1024 * 1024) return;
    const frame = Wire.parse(raw);
    if (Wire.has(frame,'manager') && Wire.text(frame,'manager')!==this.owner) return;
    const type=Wire.text(frame,'type');
    if (type==='task_plan') {
      this.repository?.invalidateInFlightGets?.('/api/v1/todos');
      this.repository?.invalidateInFlightGets?.('/api/v1/tasks');
      this.repository?.invalidateInFlightGets?.('/api/v1/modules/personal-todos/items');
      const plan=Wire.object(frame,'plan'), id=Wire.text(plan,'id'), origin=Wire.text(plan,'conversation');
      if (!this.planController.matchesPlanOwner(id,plan) || !origin) return;
      if (origin!==this.conversationId && (!this.isMainConversation() || Wire.text(plan,'space')==='health')) return;
      this.lastPlanPage=++this.pageRead;
      this.planController.invalidatePlanRead(id, plan);
      if (this.plans[id] && this.planController.planInScope(id,plan) && ['started','dismissed'].includes(Wire.text(plan,'state'))) {
        this.planController.setPlan(id,plan); this.freshPlanIds=updated(this.freshPlanIds,id,false);
      }
      this.scheduleEventRefresh(run, true);
      return;
    }
    const eventConvId = Wire.text(frame, 'conversation') || Wire.text(frame, 'conversation_id') ||
      (type === 'conversation_deleted' ? Wire.text(frame, 'id') : '');
    if (eventConvId !== this.conversationId) return;
    if (type === 'assistant_tray' || type === 'conversation_tray') {
      const trayPayload = Wire.has(frame, 'tray') ? (frame['tray'] as Object | undefined) : (Wire.has(frame, 'entries') ? frame : undefined);
      this.acceptServerTray(trayPayload);
    } else if (type === 'conversation_deleted') {
      if (this.client) forgetConversationFeed(this.client, this.windowKey);
      this.close();
      this.error = 'conversation_deleted';
    } else if (type === 'assistant_view') {
      const view = Wire.object(frame, 'view'), id = Wire.text(view, 'id');
      if (!id) return;
      if (this.feedWindow.acceptsProjection(Wire.has(this.views, id))) this.mergeViews(Wire.payload([id], [view]));
      else this.scheduleEventRefresh(run, false);
    } else if (type === 'assistant_view_action') {
      const action = Wire.object(frame, 'action'), key = Wire.text(action, 'key');
      if (!key) return;
      if (this.feedWindow.acceptsProjection(Wire.has(this.viewActions, key))) this.mergeViewActions(Wire.payload([key], [action]));
      else this.scheduleEventRefresh(run, false);
    } else if (type === 'assistant_view_block') {
      const key = Wire.text(frame, 'key');
      if (!key) return;
      if (this.feedWindow.acceptsProjection(this.viewBlocksSetCache.forArray(this.viewBlocks).has(key))) this.mergeViewBlocks([key]);
      else this.scheduleEventRefresh(run, false);
    } else if (type === SURFACE_STREAM_EVENT_TYPE) {
      this.applySurfaceStreamEnvelope(frame);
    } else if (type === 'assistant_feed') {
      const item = Wire.object(frame, 'item');
      if (Wire.text(item, 'conversation', this.conversationId) !== this.conversationId || Wire.text(item, 'manager', this.owner) !== this.owner) return;
      if (!this.feedWindow.acceptsPush(item, this.itemById(Wire.text(item, 'id')))) {
        if (this.feedWindow.needsHead) this.scheduleEventRefresh(run, false);
        return;
      }
      this.pageOrder.pushed(Wire.text(item, 'id'), this.pageRead);
      this.mergeItems([item]);
      const view = Wire.object(Wire.object(item, 'body'), 'view'), id = Wire.text(view, 'id');
      if (id && Wire.text(item, 'ref') === id) this.mergeViews(Wire.payload([id], [view]));
      const itemKind = Wire.text(item, 'kind').toLowerCase();
      const bodyObj = Wire.object(item, 'body');
      const affectsTodos = itemKind.includes('todo') || itemKind.includes('task') || itemKind.includes('plan') ||
        itemKind.includes('decision') || itemKind.includes('brief') || !!Wire.text(item, 'todo_id') ||
        !!Wire.text(item, 'plan_id') || !!Wire.text(bodyObj, 'todo_id') || !!Wire.text(bodyObj, 'plan_id');
      this.scheduleEventRefresh(run, affectsTodos);
    }
  }

  private supportsTailRead(): boolean {
    const client = this.client;
    if (!client || !Array.isArray(client.managers)) return false;
    const managerId = this.owner || client.profile.manager || '';
    let entry: ResourceRow | undefined;
    if (managerId) {
      entry = client.managers.find((row: ResourceRow): boolean => {
        const data = row instanceof ResourceRow ? row.data() : Wire.record(row as Object);
        const rowId = typeof row.id === 'string' ? row.id : '';
        return rowId === managerId || Wire.text(data, 'id') === managerId;
      });
    } else if (client.managers.length === 1) {
      entry = client.managers[0];
    }
    if (!entry) return false;
    const data = entry instanceof ResourceRow ? entry.data() : Wire.record(entry as Object);
    return supportsFeedTail(data);
  }

  private feedPath(cursor: string = '', since: string = '', options?: FeedPathOptions): string {
    return conversationFeedPath(this.conversationId, this.owner, cursor, since, options);
  }

  private briefOwner(section: string, id: string): BriefRowOwner | undefined {
    const client=this.client;
    if (!client) return undefined;
    if (section==='later') return {manager:this.owner};
    if (section!=='accept') return undefined;
    const known=client.todos.filter((task:ResourceRow): boolean => task.id===id && (!task.group || task.group===client.profile.id));
    const own=known.find((task:ResourceRow): boolean => (task.manager || this.owner)===this.owner);
    const local=this.directoryTodos.some((task:Record<string,Object>): boolean => Wire.text(task,'id')===id);
    if (!own && !local && known.length>1) return undefined;
    // Only a task from a scoped directory can direct the request to another manager.
    const target=own || (!local && known.length===1 ? known[0] : undefined);
    return {manager:target?.manager || this.owner,target:target};
  }

  private briefScope(section: string, row: Record<string,Object>): string {
    if (!this.client || !this.current(this.generation)) return '';
    const owner=this.briefOwner(section,Wire.text(row,'id'));
    return owner && briefOwned(row,this.client.profile.id,owner.manager) ? feedSnapshot([this.client.profile.id,owner.manager]) : '';
  }

  briefOutcome(section: string, row: Record<string,Object>): string {
    const scope=this.briefScope(section,row);
    return scope ? this.briefRows.outcome(scope,section,row) : '';
  }
  briefError(section: string, row: Record<string,Object>): string {
    const scope=this.briefScope(section,row);
    return scope ? this.briefRows.error(scope,section,row) : '';
  }
  briefFailureDetail(section: string, row: Record<string,Object>): string {
    const scope=this.briefScope(section,row);
    return scope ? this.briefRows.detail(scope,section,row) : '';
  }

  /** Both the submit and its later reads must use the directory-verified task manager, not just a query on the home repository. */
  private briefOwnerRoute(client: ClientModel, repository: HubRepository, owner: BriefRowOwner, run: number, admit: () => boolean): BriefRoute {
    const group=client.profile.id, manager=owner.manager, target=owner.target;
    let destination: ClientModel | undefined, destinationRepository: HubRepository | undefined;
    let destinationGeneration=-1, destinationScope='';
    const current = (): boolean => this.current(run) && client.connected && admit() && (!destination ||
      destination.connected && destination.owns(destinationGeneration,destinationScope) && destination.profile.id===group &&
      destination.profile.manager===manager && destination.repo()===destinationRepository);
    const load=async ():Promise<HubRepository> => {
      if (!target || manager===this.owner) return repository;
      const view=await client.viewFor(target);
      if (!current() || !view.connected || view.profile.id!==group || view.profile.manager!==manager) throw new Error('request_updated');
      destination=view; destinationGeneration=view.connectionGeneration(); destinationScope=view.scope(); destinationRepository=view.repo();
      return destinationRepository;
    };
    return {scope:feedSnapshot([group,manager]),manager:manager,loadRepository:load,current:current,
      blocked:(path:string):boolean => (destination || client).operationBlocked(path), reloadTodos:(): Promise<void> => this.refreshTodos(run)};
  }

  private briefRoute(item: Record<string,Object>, section: string, row: Record<string,Object>, visible: () => boolean): BriefRoute | undefined {
    const client=this.client, repository=this.repository, run=this.generation, route=this.routeSnapshot();
    const itemId=Wire.text(item,'id'), id=Wire.text(row,'id'), round=Wire.text(row,'asked_at');
    if (!client || !repository || !itemId || !id || !['accept','later'].includes(section) || Wire.text(item,'kind')!=='brief' ||
        Wire.text(item,'conversation',this.conversationId)!==this.conversationId || !briefOwned(item,client.profile.id,this.owner)) return undefined;
    const owner=this.briefOwner(section,id);
    if (!owner || !briefOwned(row,client.profile.id,owner.manager)) return undefined;
    const targetTodo=owner.target, manager=owner.manager;
    const admit = (): boolean => {
      if (!this.routeIsCurrent(route) || !visible() || client.selected.kind!=='conversation' || !briefWritable(client.selected.data())) return false;
      const live = this.itemById(itemId);
      if (!live || Wire.text(live,'kind')!=='brief' || Wire.text(live,'conversation',this.conversationId)!==this.conversationId ||
          !briefOwned(live,client.profile.id,this.owner) || !briefWritable(live)) return false;
      const match=Wire.rows(Wire.object(live,'body'),section).find((v:Record<string,Object>): boolean => Wire.text(v,'id')===id &&
        (section==='later' || Wire.text(v,'asked_at')===round && Wire.text(v,'outcome')===Wire.text(row,'outcome') &&
          Wire.text(v,'recommend')===Wire.text(row,'recommend')));
      if (!match || !briefWritable(match) || !briefOwned(match,client.profile.id,manager) ||
          section==='accept' && Wire.bool(match,'handled')) return false;
      if (section==='later') return true;
      if (this.briefOwner(section,id)?.manager!==manager) return false;
      const fresh = this.directoryTodoById(id);
      if (fresh && (Wire.text(fresh,'manager',this.owner)!==manager || !briefWritable(fresh))) return false;
      if (!targetTodo) return true;
      const visibleTodo=client.todos.find((r:ResourceRow): boolean => r.id===id && (!r.group || r.group===client.profile.id) &&
        (r.manager || this.owner)===manager);
      return !!visibleTodo && briefWritable(visibleTodo.data());
    };
    const access=this.briefOwnerRoute(client,repository,owner,run,admit);
    return access.current() ? access : undefined;
  }

  canBriefAction(item: Record<string,Object>, section: string, row: Record<string,Object>, action: BriefAction): boolean {
    if (this.briefOutcome(section,row)) return false;
    if (action==='handled' ? section!=='later' : section!=='accept' || !Wire.text(row,'asked_at').trim() ||
        (action==='accept' ? !briefTake(row) : Wire.text(row,'outcome').trim()!=='decide')) return false;
    const route=this.briefRoute(item,section,row,(): boolean => true);
    return !!route && !route.blocked(briefRowPath(route.manager,Wire.text(row,'id'),action));
  }

  async performBriefAction(item: Record<string,Object>, section: string, row: Record<string,Object>, action: BriefAction,
    visible: () => boolean): Promise<boolean> {
    const route=this.briefRoute(item,section,row,visible);
    return route ? this.briefRows.perform(route,section,row,action) : false;
  }

  async acceptVerifications(items: readonly FeedAcceptVerificationItem[]): Promise<FeedAcceptVerificationsReply | undefined> {
    return this.todoController.acceptVerifications(items);
  }

  private ownerPath(path: string): string { return this.owner ? path + '?manager=' + segment(this.owner) : path; }

  private mergeItems(incoming: Record<string, Object>[]): void {
    this.items = mergeFeedRows(this.items, incoming, this.timeline);
    // Receipts can arrive after the directory; enrich recovery rows when they do.
    void this.todoController.ensureRecoveryDetails();
  }

  private isMainConversation(): boolean {
    const client=this.client;
    return !!client && client.mainId===this.conversationId && (!client.mainMachineId || client.mainMachineId===this.machineId);
  }

  private filterFeedItems(items: readonly Record<string, Object>[]): Record<string, Object>[] {
    return items.filter((item: Record<string, Object>): boolean => {
      const conversation = Wire.text(item, 'conversation');
      const manager = Wire.text(item, 'manager');
      return (!conversation || conversation === this.conversationId) && (!manager || manager === this.owner);
    });
  }

  private mergeTaskCards(incoming: Record<string, Object>[]): void {
    if (!incoming.length) return;
    const scoped = incoming.filter((card: Record<string, Object>): boolean => {
      const planId = Wire.text(card, 'plan_id');
      const conversation = planId ? Wire.text(this.plan(planId), 'conversation') : '';
      return !conversation || conversation === this.conversationId;
    });
    this.taskCards = mergeFeedRows(this.taskCards, scoped);
  }

  private mergePage(
    result: Record<string, Object>,
    sequence: number,
    complete: boolean,
    lane: TailPageLane,
    snapshot: PagedFeedSnapshot,
    scoped: Record<string, Object>[]
  ): void {
    const nextTailState = advanceTailReadState(this.tailState, snapshot, lane);
    this.tailState = nextTailState;
    if (lane === 'initial') {
      this.tailPendingPlanIds = snapshot.pendingPlanIds.slice();
      this.tailHasPendingPlanIds = snapshot.hasPendingPlanIds;
    } else if (lane === 'pending') {
      for (let i = 0; i < snapshot.pendingPlanIds.length; i++) {
        const id = snapshot.pendingPlanIds[i];
        if (!this.tailPendingPlanIds.includes(id)) this.tailPendingPlanIds.push(id);
      }
      if (snapshot.hasPendingPlanIds) this.tailHasPendingPlanIds = true;
    }
    const incomingItems = hydrateFeedItemsWithPlans(scoped, nextTailState.planIndex, this.conversationId);
    this.feedWindow.confirm(incomingItems);
    this.mergeItems(incomingItems);
    this.messageDrafts = this.pageOrder.recover(incomingItems, this.messageDrafts, lane === 'initial' && !snapshot.olderCursor && !snapshot.nextCursor);
    const related: string[] = [];
    incomingItems.forEach((item: Record<string, Object>): void => {
      const ref = Wire.text(item, 'ref');
      if (Wire.text(item, 'kind') === 'plan' && ref && !related.includes(ref)) related.push(ref);
    });
    if (sequence>=this.lastPlanPage) {
      this.lastPlanPage=sequence;
      const prunePending = lane !== 'older' && nextTailState.pendingComplete;
      const useMergedPendingIds = (lane === 'pending' || lane === 'initial') && this.tailHasPendingPlanIds && prunePending;
      this.planController.mergePlans(
        result,
        related,
        (complete || lane === 'pending') && prunePending,
        prunePending,
        useMergedPendingIds ? this.tailPendingPlanIds : undefined
      );
    }
    if (Wire.has(result, 'task_cards') && Array.isArray(result['task_cards'])) this.mergeTaskCards(Wire.rows(result, 'task_cards'));
    if (Wire.has(result, 'tray')) this.acceptServerTray(result['tray'] as Object | undefined);
    this.mergeViews(Wire.object(result, 'views'));
    this.mergeViewActions(Wire.object(result, 'view_actions'));
    this.mergeViewBlocks(Wire.strings(result, 'view_blocks'));
    this.pendingMessageIds = this.pendingMessageIds.filter((id: string): boolean => {
      const item = this.itemById(id);
      const body = Wire.object(item || {}, 'body');
      return !(Wire.text(body, 'sent_at') || Wire.text(body, 'filed_at') || Wire.text(body, 'dismissed_at'));
    });
    this.refreshExpiredMessageSenders();
  }

  private async readPage(
    run: number,
    cursor: string = '',
    since: string = '',
    options?: FeedPathOptions,
    lane: TailPageLane = 'since',
    publish?: () => boolean
  ): Promise<Record<string, Object> | undefined> {
    if (!this.current(run) || !this.repository) return undefined;
    const path = this.feedPath(cursor, since, options), sequence = ++this.pageRead;
    const headIntent = lane === 'initial' ? this.feedWindow.intent : undefined, rewriteEpoch = this.feedWindow.rewriteEpoch;
    const result = await this.repository.call(path, 'GET', {}, '', undefined, false, undefined, false, undefined, { 'X-Persona-Features': ASSISTANT_FEED_FULL_FEATURE });
    if (!this.current(run)) return undefined;
    const isComplete = !cursor && !since && !(options && options.pendingCursor) && !(options && options.olderCursor);
    if (!publish || publish()) {
      const snapshot = parsePagedFeedSnapshot(result, this.conversationId);
      const scoped = this.filterFeedItems(snapshot.hydratedItems);
      if (!this.feedWindow.acceptPage(snapshot, this.repository, this.targetKey, scoped, headIntent, rewriteEpoch)) {
        this.scheduleHeadRecovery(run);
        return undefined;
      }
      if (!this.current(run)) {
        if ((lane !== 'initial' && lane !== 'since') || !this.current(run + 1) || (publish && !publish())) return undefined;
        if (lane === 'since') this.feedWindow.requestHead();
      }
      const active = this.pageOrder.select(scoped, sequence, (id: string): Record<string, Object> | undefined => this.itemById(id), this.feedWindow);
      if (this.current(run)) { if (this.feedWindow.needsHead) this.scheduleHeadRecovery(run); else this.headRecoveryAttempts = 0; }
      this.mergePage(result, sequence, isComplete, lane, snapshot, active);
    }
    return result;
  }

  async refresh(fromEvent: boolean = false): Promise<void> {
    const run = this.generation;
    if (!this.current(run) || this.feedUnavailable) return;
    if (this.refreshPromise && this.refreshRun === run) return this.refreshPromise;
    // Joining an older request cannot satisfy a newer delivery. Only the caller
    // starting a fresh read takes ownership of the queued work.
    this.clearEventRefreshTimer();
    if (fromEvent) this.lastEventRefreshAt = Date.now();
    else this.headRecoveryAttempts = 0;
    this.loading = true; this.error = '';
    const work = this.refreshCurrent(run, fromEvent);
    this.refreshPromise = work; this.refreshRun = run;
    try { await work; }
    finally {
      if (this.refreshPromise === work) {
        const trailing = this.refreshAfterFlight === work;
        this.refreshPromise = undefined;
        this.refreshRun = -1;
        this.refreshAfterFlight = undefined;
        if (this.current(run)) {
          this.loading = false;
          if (trailing) this.scheduleEventRefresh(run, false);
        }
      }
    }
  }

  private async drainPendingTailPages(run: number, initialCursor: string): Promise<boolean> {
    let pendingCursor = initialCursor;
    const seen = new Set<string>();
    for (let page = 0; pendingCursor && page < 20; page++) {
      if (seen.has(pendingCursor)) break;
      seen.add(pendingCursor);
      const pendingResult = await this.readPage(run, '', '', { pendingCursor, plansRef: true }, 'pending');
      if (!pendingResult || !this.current(run)) return false;
      const next = Wire.text(pendingResult, 'pending_cursor').trim();
      if (next === pendingCursor) break;
      pendingCursor = next;
    }
    return this.current(run);
  }

  private async refreshCurrent(run: number, fromEvent: boolean = false): Promise<void> {
    try {
      const initial = !this.hasLoaded || this.feedWindow.needsHead;
      const tailSupported = this.supportsTailRead();
      if (initial && tailSupported) {
        this.tailState = createInitialTailReadState(true);
        const tailLimit = this.isMainConversation() ? MAIN_FEED_TAIL_LIMIT : DEFAULT_FEED_TAIL_LIMIT;
        let firstResult: Record<string, Object> | undefined;
        try {
          firstResult = await this.readPage(run, '', '', { tail: tailLimit, plansRef: true }, 'initial');
        } catch (error) {
          if (this.errorKey(error as Error) === 'unsupported') {
            if (this.current(run)) this.feedUnavailable = true;
            return;
          }
          throw error as Error;
        }
        if (!firstResult || !this.current(run)) return;
        const firstSnapshot = parsePagedFeedSnapshot(firstResult, this.conversationId);
        if (firstSnapshot.usedTailLane) {
          this.nextCursor = firstSnapshot.olderCursor;
          this.feedUnavailable = false;
          this.hasLoaded = true;
          if (firstSnapshot.pendingCursor) {
            const drained = await this.drainPendingTailPages(run, firstSnapshot.pendingCursor);
            if (!drained || !this.current(run)) return;
          }
          await this.refreshTodos(run, fromEvent);
          return;
        }
        // Manager rolled back or ignored `tail`: adopt legacy response cleanly.
        this.tailState = createInitialTailReadState(false);
        this.nextCursor = firstSnapshot.nextCursor;
        this.feedUnavailable = false;
        this.hasLoaded = true;
        let fallbackCursor = firstSnapshot.nextCursor;
        for (let page = 1; fallbackCursor && page < 4; page++) {
          const before = fallbackCursor;
          const nextResult = await this.readPage(run, fallbackCursor, '', undefined, 'older');
          if (!nextResult || !this.current(run)) return;
          fallbackCursor = Wire.text(nextResult, 'next_cursor');
          this.nextCursor = fallbackCursor;
          if (fallbackCursor === before) break;
        }
        if (!this.current(run)) return;
        await this.refreshTodos(run, fromEvent);
        return;
      }

      if (!initial && tailSupported && this.tailState.pendingCursor) {
        const drained = await this.drainPendingTailPages(run, this.tailState.pendingCursor);
        if (!drained || !this.current(run)) return;
      }

      const usePlansRef = tailSupported && this.tailState.tailSupported;
      const since = initial ? '' : (usePlansRef && this.tailState.watermark ? this.tailState.watermark : latestFeedInstant(this.items));
      const sinceOptions: FeedPathOptions | undefined = usePlansRef ? { plansRef: true } : undefined;
      let result: Record<string, Object> | undefined;
      try {
        result = await this.readPage(run, '', since, sinceOptions, initial ? 'initial' : 'since');
      } catch (error) {
        // Older Hubs provide the conversation transcript without the optional activity feed.
        if (initial && this.errorKey(error as Error) === 'unsupported') {
          if (this.current(run)) this.feedUnavailable = true;
          return;
        }
        throw error as Error;
      }
      if (!result || !this.current(run)) return;
      if (initial) this.nextCursor = Wire.text(result, 'next_cursor');
      this.feedUnavailable = false; this.hasLoaded = true;
      let cursor = Wire.text(result, 'next_cursor');
      // A refresh window can be large; bound it and continue from its newest timestamp on the next refresh.
      for (let page = 1; cursor && page < 4; page++) {
        const before = cursor;
        result = await this.readPage(run, cursor, '', sinceOptions, initial ? 'older' : 'since');
        if (!result || !this.current(run)) return;
        cursor = Wire.text(result, 'next_cursor');
        // The next cursor is the boundary after the newest page actually read.
        // Keep it only for the initial, full-history window: a later since
        // refresh has a separate cursor and must not replace the older-history
        // boundary exposed by Load more.
        if (initial) this.nextCursor = cursor;
        if (cursor === before) break;
      }
      if (!this.current(run)) return;
      await this.refreshTodos(run, fromEvent);
    } catch (error) {
      if (this.current(run)) this.error = this.errorKey(error as Error);
    }
  }

  async loadMore(): Promise<boolean> {
    const run = this.generation, cursor = this.nextCursor;
    if (!cursor || !this.current(run) || this.loadingMore) return false;
    this.loadingMore = true; this.todoError = ''; this.error = '';
    try {
      const useTail = this.tailState.tailSupported && this.supportsTailRead();
      const result = useTail
        ? await this.readPage(run, '', '', { olderCursor: cursor, plansRef: true }, 'older')
        : await this.readPage(run, cursor, '', undefined, 'older');
      if (!result || !this.current(run)) return false;
      const next = useTail ? Wire.text(result, 'older_cursor').trim() : Wire.text(result, 'next_cursor');
      if (next === cursor) { this.error = 'request_updated'; return false; }
      this.nextCursor = next;
      await this.refreshTodos(run);
      return this.current(run);
    } catch (error) { if (this.current(run)) this.error = this.errorKey(error as Error); return false; }
    finally { if (this.current(run)) this.loadingMore = false; }
  }

  private async completeLocateMatch(itemId: string, kind: string, found: Record<string, Object>, run: number, publish: () => boolean): Promise<string> {
    if (!this.current(run) || Wire.text(found, 'id') !== itemId) return 'error';
    const match = Wire.text(found, 'kind') === kind ? 'found' : 'mismatch';
    if (publish() && match === 'found' && kind === 'plan') {
      const planId = Wire.text(found, 'ref');
      if (planId) await this.planController.reconcilePlan(planId, run, publish);
    }
    if (publish()) await this.readTodos(run, publish);
    return this.current(run) ? match : 'error';
  }

  /** Reads the source feed from its head until the exact item is found or the authoritative history ends. */
  async locateItem(itemId: string, kind: string): Promise<string> {
    const run = this.generation, sequence = ++this.itemLookupSequence;
    if (!itemId || !kind || !this.current(run) || !this.repository || !this.routeAdmitted()) {
      this.itemLookupStatus = 'error';
      return 'error';
    }
    this.itemLookupStatus = 'loading';
    this.error = '';
    const route = this.routeSnapshot();
    const publish = (): boolean => this.current(run) && this.itemLookupSequence === sequence && this.routeIsCurrent(route);
    try {
      const status = await this.findFeedItem(itemId, kind, run, publish);
      if (publish()) this.itemLookupStatus = status;
      return this.current(run) ? status : 'error';
    } catch (error) {
      if (publish()) {
        this.error = this.errorKey(error as Error);
        this.itemLookupStatus = 'error';
      }
      return 'error';
    }
  }

  private async findFeedItem(itemId: string, kind: string, run: number, publish: () => boolean): Promise<string> {
    const seen = new Set<string>(), seenPending = new Set<string>();
    let tail = this.supportsTailRead(), cursor = '', pendingCursor = '';
    let pendingIncomplete = false;
    let lane: TailPageLane = 'initial';
    if (tail && publish()) this.tailState = createInitialTailReadState(true);
    while (publish()) {
      let options: FeedPathOptions | undefined;
      if (tail) {
        if (lane === 'initial') {
          const limit = this.isMainConversation() ? MAIN_FEED_TAIL_LIMIT : DEFAULT_FEED_TAIL_LIMIT;
          options = { tail: limit, plansRef: true };
        } else if (lane === 'pending') {
          options = { pendingCursor, plansRef: true };
        } else {
          options = { olderCursor: cursor, plansRef: true };
        }
      }
      const result = await this.readPage(run, tail ? '' : cursor, '', options, lane, publish);
      if (!result || !this.current(run) || !this.routeAdmitted()) return 'error';
      const page = parsePagedFeedSnapshot(result, this.conversationId);
      const found = this.filterFeedItems(page.hydratedItems).find((item: Record<string, Object>): boolean => Wire.text(item, 'id') === itemId);
      // A superseded read can still answer its caller from the page it fetched, but cannot
      // merge that page, move the shared cursor, start another read or refresh related data.
      if (!publish()) return found ? (Wire.text(found, 'kind') === kind ? 'found' : 'mismatch') : 'error';
      this.hasLoaded = true;
      if (tail && lane === 'initial' && !page.usedTailLane) {
        tail = false;
        this.tailState = createInitialTailReadState(false);
      }
      if (lane !== 'pending') cursor = tail ? page.olderCursor : page.nextCursor;
      if (tail && lane !== 'older') pendingCursor = page.pendingCursor;
      this.nextCursor = cursor;
      if (found) return this.completeLocateMatch(itemId, kind, found, run, publish);
      if (pendingCursor) {
        if (seenPending.size >= 20 || seenPending.has(pendingCursor)) {
          pendingIncomplete = true;
          pendingCursor = '';
          if (cursor && !seen.has(cursor)) {
            seen.add(cursor);
            lane = 'older';
          } else {
            return 'error';
          }
        } else {
          seenPending.add(pendingCursor);
          lane = 'pending';
        }
      } else if (cursor) {
        if (seen.has(cursor)) throw new Error('failed');
        seen.add(cursor);
        lane = 'older';
      } else {
        if (pendingIncomplete) return 'error';
        await this.readTodos(run, publish);
        return 'missing';
      }
    }
    return 'error';
  }

  /** Resolve briefing rows from their task owner's reads. A missing ask, a handled card, or a completed local write is not Agent delivery. */
  private async refreshBriefDecisions(run: number, current: () => boolean): Promise<void> {
    const client=this.client, repository=this.repository, items=this.items;
    if (!client || !repository || !current()) return;
    const group=client.profile.id, ledger=this.briefRows, seen=new Set<string>();
    // Do not refetch a page for each copy/round of a briefing; keep transcript evidence only for this refresh.
    const pages=new Map<string,Record<string,Object>>();
    for (const item of items) {
      if (Wire.text(item,'kind')!=='brief' || Wire.text(item,'conversation')!==this.conversationId || !briefOwned(item,group,this.owner)) continue;
      for (const row of Wire.rows(Wire.object(item,'body'),'accept')) {
        if (!current() || this.items!==items) return;
        const id=Wire.text(row,'id'), round=Wire.text(row,'asked_at');
        if (!id || !round) continue;
        const owner=this.briefOwner('accept',id);
        if (!owner || !briefOwned(row,group,owner.manager)) continue;
        const manager=owner.manager, local=manager===this.owner, scope=feedSnapshot([group,manager]);
        if (local) ledger.noteHandled(scope,row);
        if (Wire.text(row,'outcome')!=='decide') continue;
        const key=feedSnapshot([manager,id,round]);
        if (seen.has(key)) continue;
        seen.add(key);
        let todo=local ? this.directoryTodoById(id) : undefined;
        if (todo && ledger.reconcileBlocked(scope,row,todo)) continue;
        const waiting=ledger.waitingForDelivery(scope,row);
        if (!waiting && (local || Wire.bool(row,'handled') || ledger.outcome(scope,'accept',row))) continue;
        const access=this.briefOwnerRoute(client,repository,owner,run,(): boolean => current() && this.items===items && this.briefOwner('accept',id)?.manager===manager);
        try {
          const repo=await access.loadRepository();
          const read=async (path: string):Promise<Record<string,Object>> => {
            if (!access.current()) throw new Error('request_updated');
            const pageKey=feedSnapshot([manager,path]), known=pages.get(pageKey);
            if (known) return known;
            const page=await repo.call(path,'GET',{},'',access.current);
            if (!access.current() || !briefOwned(page,group,manager)) throw new Error('request_updated');
            pages.set(pageKey,page);
            return page;
          };
          if (!local) {
            // The canonical /tasks completion read answers {task}; the strict N-1 fallback answers the wide
            // {todo}. Decode both with the shared envelope reader instead of only {todo} (#38498 MA P2).
            todo=domainDetailRow(await read(briefRowPath(manager,id,'complete')));
            if (!todo || !access.current() || !briefOwned(todo,group,manager) || Wire.text(todo,'id')!==id || ledger.reconcileBlocked(scope,row,todo)) continue;
          }
          if (!todo || !waiting || !access.current()) continue;
          const origin=Wire.text(todo,'origin');
          if (!origin) continue;
          // The brief can be in the main conversation while the manager routed the recommendation in the task's origin.
          const relays=local && origin===this.conversationId ? items : Wire.rows(await read(conversationFeedPath(origin,manager)),'items');
          await ledger.reconcileEcho(scope,row,todo,relays.filter((r:Record<string,Object>): boolean => briefOwned(r,group,manager)),
            (mid:string, sid:string): Promise<Record<string, Object>> => read('/api/v1/sessions/'+segment(mid)+'/'+segment(sid)+'/items?limit=80&strict=1&lazy_images=1'), access.current);
        } catch (_) { /* The recorded answer stands; a missing or unreadable receipt is not a reason to send again. */ }
      }
    }
  }

  private async refreshTodos(run: number, fromEvent: boolean = false): Promise<void> {
    if (fromEvent && this.todosReady) {
      const elapsed = this.lastTodosReadAt > 0 ? Math.max(0, Date.now() - this.lastTodosReadAt) : 30000;
      if (!this.todosDirty && elapsed < 30000) return;
      if (this.todosDirty && elapsed < 10000) {
        this.scheduleEventRefresh(run, true, 10000 - elapsed);
        return;
      }
    }
    await this.readTodos(run);
  }

  private todoDomainCapabilities(): TodoDomainCapability {
    const client = this.client;
    const manager = this.owner || client?.profile.manager || client?.rosterDefaultId || '';
    const roster = (client?.managers || []).map((row: ResourceRow | Record<string, Object>): TodoDomainManagerEntry => {
      // Roster entries are normally ResourceRow instances; Node test doubles may be plain objects.
      const data: Record<string, Object> = typeof (row as ResourceRow).data === 'function'
        ? (row as ResourceRow).data()
        : (row as Record<string, Object>);
      const id = Wire.text(data, 'id', (row as ResourceRow).id);
      return {
        id,
        online: Wire.bool(data, 'online', (data['state'] === 'online')),
        tasks_contracts_v1: Wire.bool(data, 'tasks_contracts_v1'),
        module_features: Wire.has(data, 'module_features') ? Wire.strings(data, 'module_features') : undefined
      };
    });
    return resolveTodoDomainCapabilities({
      features: client?.features || [],
      defaultManager: client?.rosterDefaultId || '',
      targetManager: manager,
      roster
    });
  }

  private async readTodos(run: number, publish?: () => boolean): Promise<boolean> {
    if (!this.current(run) || !this.repository || !this.client) return false;
    const repository = this.repository;
    const sequence=++this.todoRead, route=this.routeSnapshot(), group=this.client.profile.id;
    const current=():boolean => this.current(run) && this.todoRead===sequence && (!publish || publish());
    this.todosDirty = false;
    if (!this.todosReady) this.todosReady = false;
    const managerQuery = this.owner ? '?manager=' + segment(this.owner) : '';
    try {
      const caps = this.todoDomainCapabilities();
      const domains = directoryDomains(caps);
      let rows: Record<string, Object>[];
      let originDeclared = false;
      if (domains.length === 1 && domains[0] === 'legacy') {
        // N-1 Hub or no Core contract: the wide merged ledger is already the rich row set
        // (origin/ask/agents/plan_id/start_error), so no attribution recovery read is needed.
        const result = await readLegacyTodoPages('/api/v1/todos' + managerQuery, (path: string): Promise<Record<string, Object>> => repository.call(path));
        if (!current()) return false;
        rows = result.rows;
      } else {
        // Canonical domains: Core tasks plus (when advertised) the personal module. Each read follows
        // next_cursor to the whole directory (Core defaults to 50/page) and is independent; a module 404
        // that is verifiably pre-handler absence degrades to tasks-only instead of failing the whole
        // directory (module disabled mid-session). A non-absence module failure must ALSO keep the already
        // fetched Core pages (#38498 MA P2): degrade rather than throw and discard the Core directory.
        const pages: TodoDomainDirectoryPage[] = [];
        const tasksPath = '/api/v1/tasks' + managerQuery;
        // X-Persona-Tasks-Close-Guard is emitted only by v0.28+ list pages (the same release
        // that adds TaskSummary.origin); its absence on an older hub means the sparse rows lack
        // conversation attribution, so the legacy ledger recovery below still runs.
        const tasksRead = await readCompleteCursorPages(tasksPath, async (path: string): Promise<Record<string, Object>> => {
          const page = await repository.callWithHeaders(path, 'GET');
          if (responseHeaderValue(page.headers, 'x-persona-tasks-close-guard') === '1') originDeclared = true;
          return page.data;
        });
        if (!current()) return false;
        for (const raw of tasksRead.pages) pages.push({ domain: 'tasks', raw });
        if (domains.includes('personal')) {
          try {
            const personalPath = '/api/v1/modules/personal-todos/items' +
              (this.owner ? '?manager=' + segment(this.owner) : '');
            const personalRead = await readCompleteCursorPages(personalPath, (path: string): Promise<Record<string, Object>> =>
              repository.call(path));
            if (!current()) return false;
            for (const raw of personalRead.pages) pages.push({ domain: 'personal', raw });
          } catch (personalError) {
            const evidence = personalError instanceof Error
              ? routeAbsenceEvidenceFromError(personalError as Object)
              : undefined;
            // A missing module route is expected on hubs without the extension. Any other failure (403/500/
            // network) is downgraded here but never hides the successful Core pages: the directory keeps
            // the Core rows instead of throwing into the outer catch (#38498 MA P2).
            if (!isRouteAbsenceFailure(evidence)) {
              const detail = personalError instanceof Error ? personalError.message : String(personalError);
              console.warn('personal-todos directory degraded to Core tasks:', detail);
            }
          }
        }
        rows = mergeDomainDirectoryPages(pages, this.owner);
      }
      if (!current()) return false;
      const directory = rows.filter((todo:Record<string,Object>): boolean =>
        !!Wire.text(todo,'id') && briefOwned(todo,group,this.owner));
      this.directoryTodos = directory;
      // v0.28+ TaskSummary carries origin and declares the list contract via the
      // X-Persona-Tasks-Close-Guard header, so the Core rows are sufficient. Older hubs
      // (v0.24-v0.27 advertise tasks_contracts_v1 but omit origin) still need the rich wide
      // ledger for conversation attribution; keep that single bounded recovery read for them.
      const needsRichAttribution = !originDeclared && directory.some((todo:Record<string,Object>): boolean =>
        Wire.text(todo,'item_type') !== 'personal' && !Wire.text(todo,'origin'));
      let attributed = directory;
      if (needsRichAttribution) {
        const richRows = await this.readRichConversationLedger(repository);
        if (!current()) return false;
        if (richRows.length > 0) {
          const richById = new Map<string, Record<string, Object>>();
          for (const richRow of richRows) {
            const id = Wire.text(richRow, 'id').trim();
            if (id && briefOwned(richRow, group, this.owner)) richById.set(id, richRow);
          }
          attributed = directory.map((row: Record<string, Object>): Record<string, Object> => {
            const richRow = richById.get(Wire.text(row, 'id').trim());
            return richRow ? this.mergeRichDirectoryRow(row, richRow) : row;
          });
          const knownIds = new Set(attributed.map((row: Record<string, Object>): string => Wire.text(row, 'id')));
          for (const richRow of richById.values()) {
            const id = Wire.text(richRow, 'id').trim();
            if (id && !knownIds.has(id)) attributed.push(richRow);
          }
        }
      }
      this.directoryTodos = attributed;
      // Workflow writes stay with the supervising conversation, even when its main tray lists the whole directory.
      this.todos = attributed.filter((todo:Record<string,Object>): boolean => Wire.text(todo,'origin') === this.conversationId);
      this.todoError = '';
      this.lastTodosReadAt = Date.now();
      this.todosReady = true;
      await this.refreshBriefDecisions(run,(): boolean => current() && this.routeIsCurrent(route));
      if (current()) {
        // Recovery detail fetching must not hold the directory refresh; failures retry on the next refresh.
        this.todoController.beginDirectoryRecovery();
        void this.todoController.ensureRecoveryDetails();
      }
      return current() && this.routeIsCurrent(route);
    } catch (error) { if (current()) { this.todoError = this.errorKey(error as Error); this.todosReady = false; } }
    return false;
  }

  /**
   * Rich wide-ledger fallback for conversation attribution on hubs older than v0.28, whose
   * Core TaskSummary omits origin. Use related_conversation_id (matches origin/supervisor) and
   * fall back to the paged whole ledger if the parameter is rejected or ignored. The caller
   * re-filters strictly by origin. v0.28+ list pages carry the CloseGuard header and never call this.
   */
  private async readRichConversationLedger(repository: HubRepository): Promise<Record<string, Object>[]> {
    const managerQuery = this.owner ? '&manager=' + segment(this.owner) : '';
    const relatedPath = '/api/v1/todos?related_conversation_id=' + segment(this.conversationId) + managerQuery;
    let received = false;
    try {
      const related = await readLegacyTodoPages(relatedPath, (path: string): Promise<Record<string, Object>> =>
        repository.call(path).then((page: Record<string, Object>) => { received = true; return page; }));
      if (related.rows.length > 0 || related.pages.some((page: Record<string, Object>): boolean =>
        Array.isArray(page['todos']) || Array.isArray(page['items']))) {
        return related.rows;
      }
    } catch (error) {
      if (received || routeAbsenceEvidenceFromError(error as Object)?.status !== 400) {
        throw error instanceof Error ? error : new Error(String(error));
      }
      // Older hubs may reject the unknown filter parameter; fall through to the unfiltered ledger.
    }
    const wide = await readLegacyTodoPages(
      '/api/v1/todos' + (this.owner ? '?manager=' + segment(this.owner) : ''),
      (path: string): Promise<Record<string, Object>> => repository.call(path));
    return wide.rows;
  }

  private mergeRichDirectoryRow(base: Record<string, Object>, rich: Record<string, Object>): Record<string, Object> {
    const out: Record<string, Object> = {};
    for (const key of Object.keys(base)) {
      if (key !== '__proto__') out[key] = base[key];
    }
    for (const key of Object.keys(rich)) {
      if (key === '__proto__') continue;
      const value = rich[key];
      if (value === undefined || value === null || value === '') continue;
      const current = out[key];
      if (current === undefined || current === null || current === '' || (Array.isArray(current) && current.length === 0)) {
        out[key] = value;
      }
    }
    return out;
  }

  private errorKey(error: Error): string {
    const data = error as Object as Record<string, Object>;
    if (data['resultUnknown'] === true) return 'result_unknown';
    const rawBody = typeof data['rawBody'] === 'string' ? data['rawBody'] as string : '';
    if (isDeliveredUnknown(rawBody, false)) return 'result_unknown';
    const status = typeof data['status'] === 'number' ? data['status'] as number : 0;
    const code = typeof data['code'] === 'string' ? data['code'] as string : '';
    const senderKey = outboundSenderErrorKey(status, code, rawBody, error.message);
    if (senderKey) return senderKey;
    if (status === 401 || status === 403) return 'permission_denied';
    if (status === 404) return 'unsupported';
    if (status === 409 || status === 410) return 'request_updated';
    return error.message === 'offline' ? 'offline' : 'failed';
  }

  private plan(id: string): Record<string, Object> { return this.planController.plan(id); }
  planState(id: string): string { return this.planController.planState(id); }
  planIsFresh(id: string): boolean { return this.planController.planIsFresh(id); }
  planLoading(id: string): boolean { return this.planController.planLoading(id); }
  planActionError(id: string): string { return this.planController.planActionError(id); }
  planActionMessage(id: string): string { return this.planController.planActionMessage(id); }
  planActionTodoId(id: string): string { return this.planController.planActionTodoId(id); }
  supportsPlanPermissionPreview(): boolean { return this.planController.supportsPlanPermissionPreview(); }
  planHasDeferredTasks(id: string): boolean { return this.planController.planHasDeferredTasks(id); }
  planIsPendingStart(id: string): boolean { return this.planController.planIsPendingStart(id); }
  planPermissionPreview(id: string): Record<string, Object> { return this.planController.planPermissionPreview(id); }
  planPermissionOverride(id: string, index: number): string { return this.planController.planPermissionOverride(id, index); }
  planPermissionTaskEdits(id: string): Record<string, Object>[] | undefined { return this.planController.planPermissionTaskEdits(id); }
  planOwnerConfirmedFor(id: string): Record<string, string> { return this.planController.planOwnerConfirmedFor(id); }
  setPlanOwnerConfirmed(id: string, index: number, revision: string): void {
    this.planController.setPlanOwnerConfirmed(id, index, revision);
  }
  clearPlanOwnerConfirmed(id: string): void { this.planController.clearPlanOwnerConfirmed(id); }
  setPlanPermissionOverride(id: string, index: number, mode: string): void {
    this.planController.setPlanPermissionOverride(id, index, mode);
  }
  async previewPlanPermissions(id: string, edits?: Record<string, Object>[]): Promise<boolean> {
    return this.planController.previewPlanPermissions(id, edits);
  }
  planCanStart(id: string): boolean { return this.planController.planCanStart(id); }
  planCanDismiss(id: string): boolean { return this.planController.planCanDismiss(id); }
  planCanEdit(id: string): boolean { return this.planController.planCanEdit(id); }
  planBusy(id: string): boolean { return this.planController.planBusy(id); }
  rememberPlan(id: string): boolean { return this.planController.rememberPlan(id); }
  toggleRememberPlan(id: string): void { this.planController.toggleRememberPlan(id); }
  beginEditPlan(id: string): boolean { return this.planController.beginEditPlan(id); }
  updateEditTask(index: number, key: string, value: string): void { this.planController.updateEditTask(index, key, value); }
  cancelPlanEdit(): void { this.planController.cancelPlanEdit(); }
  async startEditedPlan(): Promise<boolean> { return this.planController.startEditedPlan(); }
  async startPlan(
    id: string,
    remember: boolean = false,
    edits?: Record<string, Object>[],
    expectedVersion: string = '',
    permissions?: Record<string, Object>[],
    startReadyOnly: boolean = false,
    confirmUnverified?: number[]
  ): Promise<boolean> {
    return this.planController.startPlan(id, remember, edits, expectedVersion, permissions, startReadyOnly, confirmUnverified);
  }
  async dismissPlan(id: string, expectedVersion: string = ''): Promise<boolean> {
    return this.planController.dismissPlan(id, expectedVersion);
  }
  async editPlan(id: string): Promise<boolean> { return this.planController.editPlan(id); }
  async refreshPlan(id: string): Promise<boolean> { return this.planController.refreshPlan(id); }

  private blocked(path: string): boolean {
    if (hasId(this.uncertainKeys, path)) return true;
    return !!this.client && this.client.operationBlocked(path);
  }
  private markBusy(key: string, value: boolean): void { this.busyKeys = updated(this.busyKeys, key, value); }
  private markUncertain(path: string, value: boolean): void { this.uncertainKeys = updated(this.uncertainKeys, path, value); }
  receiptLeadAgent(todoId: string): Record<string, Object> { return this.todoController.receiptLeadAgent(todoId); }
  canRetryReceipt(receiptId: string, todoId: string, allowBusy: boolean = false): boolean {
    return this.todoController.canRetryReceipt(receiptId, todoId, allowBusy);
  }
  canContinueReceipt(receiptId: string, todoId: string, allowBusy: boolean = false): boolean {
    return this.todoController.canContinueReceipt(receiptId, todoId, allowBusy);
  }
  async retryReceipt(receiptId: string, todoId: string, action: string): Promise<boolean> {
    return this.todoController.retryReceipt(receiptId, todoId, action);
  }

  setMessageDraft(id: string, value: string): void {
    const next: Record<string, Object> = {};
    Object.keys(this.messageDrafts).forEach((key: string): void => { next[key] = this.messageDrafts[key]; });
    next[id] = value; this.messageDrafts = next;
  }
  messageDraft(item: Record<string, Object>): string {
    const id = Wire.text(item, 'id');
    const custom = this.messageDrafts[id];
    return typeof custom === 'string' ? custom as string : Wire.text(Wire.object(item, 'body'), 'draft');
  }
  setMessageMentions(id: string, mentions: readonly RawMentionInput[]): void {
    const next: Record<string, Object> = {};
    Object.keys(this.messageMentionsMap).forEach((key: string): void => { next[key] = this.messageMentionsMap[key]; });
    next[id] = sanitizeOutboundMentions(mentions);
    this.messageMentionsMap = next;
  }
  messageMentions(item: Record<string, Object>): OutboundMention[] {
    const id = Wire.text(item, 'id');
    if (Wire.has(this.messageMentionsMap, id) && Array.isArray(this.messageMentionsMap[id])) {
      return this.messageMentionsMap[id] as OutboundMention[];
    }
    return parseOutboundMentions(Wire.object(item, 'body')['mentions']);
  }
  private messageSenderEligible(item: Record<string, Object>): boolean {
    if (Wire.text(item, 'kind') !== 'message') return false;
    if (!Wire.text(item, 'ref') || this.messageState(item) !== 'open') return false;
    return isEligibleSenderSource(Wire.text(Wire.object(item, 'body'), 'source'));
  }
  private messageSenderCacheKey(item: Record<string, Object>): string {
    return OutboundSendersCache.inboxKey(this.scopeKey, this.owner, Wire.text(item, 'ref'));
  }
  private refreshExpiredMessageSenders(): void {
    for (const item of this.items) {
      if (!this.messageSenderEligible(item)) continue;
      const key = this.messageSenderCacheKey(item);
      if (this.sendersCache.peek(key) === null) {
        void this.loadMessageSenders(item, false);
      }
    }
  }
  messageSenderState(item: Record<string, Object>): OutboundSenderState {
    if (!this.messageSenderEligible(item)) return resolveOutboundSenderState([], '', '', false, '', false);
    const _rev = this.messageSendersRevision;
    void _rev;
    const key = this.messageSenderCacheKey(item);
    const id = Wire.text(item, 'id');
    const rawChoice = this.messageSenderChoices[id];
    const explicit = typeof rawChoice === 'string' ? rawChoice as string : '';
    const loading = hasId(this.messageSendersLoading, key);
    const cached = this.sendersCache.peek(key);
    if (cached !== null) {
      return resolveOutboundSenderState(cached.options, cached.defaultSender, explicit, loading, key, false);
    }
    // Preserve the last resolved display snapshot (200 with options, 200 empty, or 404/405 fail-open)
    // so editing a draft past the 30s cache TTL never deadlocks the card in an unrequested loading state.
    if (Wire.has(this.messageSenders, key)) {
      const snap = this.messageSenders[key] as OutboundSendersSnapshot;
      return resolveOutboundSenderState(snap.options, snap.defaultSender, explicit, loading, key, false);
    }
    if (hasId(this.messageSendersFailed, key) && !loading) {
      return resolveOutboundSenderState([], '', '', false, key, true);
    }
    // Never-loaded eligible card: treat as loading on frame 1 so blind send is impossible.
    return resolveOutboundSenderState([], '', '', true, key, false);
  }
  selectMessageSender(id: string, senderKey: string): void {
    const item = this.items.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === id);
    if (!item) return;
    const state = this.messageSenderState(item);
    const picked = pickAvailableSenderKey(state.options, senderKey);
    if (!picked) return;
    const next: Record<string, Object> = {};
    Object.keys(this.messageSenderChoices).forEach((k: string): void => { next[k] = this.messageSenderChoices[k]; });
    next[id] = picked;
    this.messageSenderChoices = next;
  }
  private setDisplayMessageSenderSnapshot(key: string, snapshot: OutboundSendersSnapshot | undefined): void {
    const next: Record<string, Object> = {};
    Object.keys(this.messageSenders).forEach((k: string): void => {
      if (k !== key) next[k] = this.messageSenders[k];
    });
    if (snapshot !== undefined) next[key] = snapshot;
    this.messageSenders = next;
  }
  private clearDisplayMessageSendersByPrefix(prefix: string): void {
    const next: Record<string, Object> = {};
    let changed = false;
    Object.keys(this.messageSenders).forEach((k: string): void => {
      if (k.startsWith(prefix)) changed = true;
      else next[k] = this.messageSenders[k];
    });
    if (changed) {
      this.messageSenders = next;
      this.messageSendersRevision++;
    }
  }
  async loadMessageSenders(item: Record<string, Object>, force: boolean = false): Promise<OutboundSenderState> {
    if (!this.messageSenderEligible(item)) return resolveOutboundSenderState([], '', '', false, '', false);
    const run = this.generation;
    const repository = this.repository;
    if (!repository || !this.current(run)) return this.messageSenderState(item);
    const ref = Wire.text(item, 'ref');
    const key = this.messageSenderCacheKey(item);
    if (!force) {
      const hit = this.sendersCache.peek(key);
      if (hit !== null) {
        this.setDisplayMessageSenderSnapshot(key, hit);
        this.messageSendersFailed = updated(this.messageSendersFailed, key, false);
        this.messageSendersRevision++;
        return this.messageSenderState(item);
      }
    }
    const path = buildInboxSendersPath(ref, this.owner);
    this.messageSendersLoading = updated(this.messageSendersLoading, key, true);
    this.messageSendersFailed = updated(this.messageSendersFailed, key, false);
    const isUnsupported = (error: Object): boolean => {
      const rec = error as Record<string, Object>;
      const status = typeof rec['status'] === 'number' ? rec['status'] as number : 0;
      return status === 404 || status === 405;
    };
    try {
      const loaded = await this.sendersCache.load(
        key,
        (): Promise<Record<string, Object>> => repository.call(path),
        isUnsupported,
        force
      );
      if (!this.current(run)) return this.messageSenderState(item);
      const snapshot = loaded === null ? EMPTY_SENDERS_SNAPSHOT : loaded;
      this.setDisplayMessageSenderSnapshot(key, snapshot);
      this.messageSendersFailed = updated(this.messageSendersFailed, key, false);
      const id = Wire.text(item, 'id');
      const existingChoice = typeof this.messageSenderChoices[id] === 'string' ? this.messageSenderChoices[id] as string : '';
      if (existingChoice && !pickAvailableSenderKey(snapshot.options, existingChoice)) {
        const nextChoices: Record<string, Object> = {};
        Object.keys(this.messageSenderChoices).filter((k: string): boolean => k !== id)
          .forEach((k: string): void => { nextChoices[k] = this.messageSenderChoices[k]; });
        this.messageSenderChoices = nextChoices;
      }
      this.messageSendersRevision++;
    } catch (_) {
      // Transient 5xx/network failure retains any prior resolved display snapshot; cold failures expose retry state.
      if (this.current(run)) {
        if (!Wire.has(this.messageSenders, key)) {
          this.messageSendersFailed = updated(this.messageSendersFailed, key, true);
        } else {
          this.messageSendersFailed = updated(this.messageSendersFailed, key, false);
        }
        this.messageSendersRevision++;
      }
    } finally {
      if (this.current(run)) {
        this.messageSendersLoading = updated(this.messageSendersLoading, key, false);
      }
    }
    return this.messageSenderState(item);
  }
  messageState(item: Record<string, Object>): string {
    const body = Wire.object(item, 'body');
    if (Wire.text(body, 'sent_at')) return 'sent';
    if (Wire.text(body, 'filed_at')) return 'filed';
    if (Wire.text(body, 'dismissed_at')) return 'dismissed';
    if (hasId(this.pendingMessageIds, Wire.text(item, 'id'))) return 'pending';
    return 'open';
  }
  messageCanSend(item: Record<string, Object>): boolean {
    const id = Wire.text(item, 'id'), body = Wire.object(item, 'body'), ref = Wire.text(item, 'ref');
    const path = this.ownerPath('/api/v1/inbox/' + segment(ref) + '/reply');
    const draft = this.messageDraft(item);
    const senderAllowed = !this.messageSenderEligible(item) || this.messageSenderState(item).canSend;
    return this.current(this.generation) && Wire.text(item, 'kind') === 'message' && !!id && !!ref &&
      this.messageState(item) === 'open' && draft.trim().length > 0 && !draftPlaceholder(draft) && senderAllowed &&
      !this.blocked(path) && !hasId(this.busyKeys, 'message:' + id) &&
      Wire.has(body, 'draft');
  }
  async sendMessage(id: string, text: string): Promise<boolean> {
    const run = this.generation, item = this.items.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === id);
    if (!item || !this.messageCanSend(item) || text !== this.messageDraft(item)) return false;
    const eligibleSender = this.messageSenderEligible(item);
    let senderState = eligibleSender ? this.messageSenderState(item) : resolveOutboundSenderState([], '', '', false, '', false);
    if (eligibleSender && (senderState.loading || !senderState.canSend)) {
      this.error = senderState.loading ? 'outbound_sender_loading' : senderState.loadFailed ? 'outbound_sender_load_failed' : 'invalid_sender_selection';
      return false;
    }
    if (eligibleSender && this.sendersCache.peek(this.messageSenderCacheKey(item)) === null) {
      const priorKey = senderState.effectiveKey;
      senderState = await this.loadMessageSenders(item, false);
      if (!this.current(run)) return false;
      if (senderState.loading || !senderState.canSend) {
        this.error = senderState.loading ? 'outbound_sender_loading' : senderState.loadFailed ? 'outbound_sender_load_failed' : 'invalid_sender_selection';
        return false;
      }
      if (priorKey && senderState.effectiveKey !== priorKey) {
        this.error = 'outbound_error_sender_changed';
        return false;
      }
    }
    const ref = Wire.text(item, 'ref');
    const path = '/api/v1/inbox/' + segment(ref) + '/reply' + (this.owner ? '?manager=' + segment(this.owner) : '');
    if (this.blocked(path)) { this.error = 'result_unknown'; return false; }
    const repository = this.repository;
    if (!repository || !this.current(run)) return false;
    const route = this.routeSnapshot();
    const clientId = this.uncertainMessageClientIds.get(id) || makeMessageClientId(++this.messageClientIdSeq);
    const mentions = this.messageMentions(item);
    const body: Record<string, Object> = Wire.payload(['text', 'card', 'client_id'], [text, id, clientId]);
    if (senderState.effectiveKey) body['selected_sender'] = senderState.effectiveKey;
    if (mentions.length > 0) {
      const wireMentions: Record<string, Object>[] = [];
      for (let i = 0; i < mentions.length; i++) {
        const entry: Record<string, Object> = {};
        entry['ref'] = mentions[i].ref;
        entry['name'] = mentions[i].name;
        wireMentions.push(entry);
      }
      body['mentions'] = wireMentions;
    }
    const admit = (): boolean => {
      const currentItem = this.items.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === id);
      return this.current(run) && this.repository === repository && this.routeIsCurrent(route) && !!currentItem &&
        this.messageState(currentItem) === 'open' && this.messageDraft(currentItem) === text &&
        Wire.text(currentItem, 'ref') === ref;
    };
    this.markBusy('message:' + id, true); this.error = '';
    try {
      if (!admit()) return false;
      await repository.call(path, 'POST', body, clientId, admit);
      if (!this.current(run)) return false;
      this.uncertainMessageClientIds.delete(id);
      this.pendingMessageIds = updated(this.pendingMessageIds, id, true);
      await this.refresh();
      return this.current(run);
    } catch (error) {
      if (!this.current(run)) return false;
      const data = error as Object as Record<string, Object>;
      const rawBody = typeof data['rawBody'] === 'string' ? data['rawBody'] as string : '';
      const delivered = extractDeliveredState(rawBody);
      const status = typeof data['status'] === 'number' ? data['status'] as number : 0;
      const code = typeof data['code'] === 'string' ? data['code'] as string : '';
      const ambiguous = isDeliveredUnknown(rawBody, data['resultUnknown'] === true);
      if (ambiguous) {
        this.uncertainMessageClientIds.set(id, clientId);
        this.error = 'result_unknown';
        this.pendingMessageIds = updated(this.pendingMessageIds, id, true);
        return false;
      }
      this.error = this.errorKey(error as Error);
      if (eligibleSender && shouldInvalidateInboxSenders(code, delivered, status, !!senderState.effectiveKey)) {
        const prefix = OutboundSendersCache.inboxPrefix(this.scopeKey, this.owner, ref);
        this.sendersCache.invalidatePrefix(prefix);
        this.clearDisplayMessageSendersByPrefix(prefix);
        void this.loadMessageSenders(item, true);
      }
      return false;
    } finally { if (this.current(run)) this.markBusy('message:' + id, false); }
  }

  messageCanDismiss(item: Record<string, Object>): boolean {
    const id = Wire.text(item, 'id'), body = Wire.object(item, 'body');
    const path = this.ownerPath('/api/v1/assistant/feed/' + segment(id) + '/dismiss');
    return this.current(this.generation) && Wire.text(item, 'kind') === 'message' && this.messageState(item) === 'open' &&
      !!Wire.text(body, 'draft') && !this.blocked(path) && !hasId(this.busyKeys, 'message:' + id);
  }
  async dismissMessage(id: string): Promise<boolean> {
    const run = this.generation, item = this.items.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === id);
    if (!item || !this.messageCanDismiss(item) || !this.repository) return false;
    const repository = this.repository, route = this.routeSnapshot();
    const path = '/api/v1/assistant/feed/' + segment(id) + '/dismiss' + (this.owner ? '?manager=' + segment(this.owner) : '');
    const draft = Wire.text(Wire.object(item, 'body'), 'draft');
    const admit = (): boolean => {
      const currentItem = this.items.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === id);
      return this.current(run) && this.repository === repository && this.routeIsCurrent(route) && !!currentItem &&
        this.messageState(currentItem) === 'open' && Wire.text(Wire.object(currentItem, 'body'), 'draft') === draft;
    };
    this.markBusy('message:' + id, true); this.error = '';
    try {
      if (!admit()) return false;
      const response = await repository.call(path, 'POST', Wire.payload(['draft'], [draft]), '', admit);
      if (!this.current(run)) return false;
      const updated = Wire.object(response, 'item');
      if (Wire.text(updated, 'id') !== id || Wire.text(updated, 'conversation') !== this.conversationId) { this.error = 'request_updated'; return false; }
      this.mergeItems([updated]); return true;
    } catch (error) {
      if (this.current(run)) {
        this.error = this.errorKey(error as Error);
        if (this.error === 'result_unknown') this.pendingMessageIds = updated(this.pendingMessageIds, id, true);
      }
      return false;
    }
    finally { if (this.current(run)) this.markBusy('message:' + id, false); }
  }
  messageCanUndo(item: Record<string, Object>): boolean {
    const id = Wire.text(item, 'id'), body = Wire.object(item, 'body'), token = Wire.text(body, 'dismissal_id');
    const path = this.ownerPath('/api/v1/assistant/feed/' + segment(id) + '/undo-dismiss');
    return this.current(this.generation) && Wire.text(item, 'kind') === 'message' && !!token && this.messageState(item) === 'dismissed' &&
      !this.blocked(path) && !hasId(this.busyKeys, 'message:' + id);
  }
  async undoDismissMessage(id: string): Promise<boolean> {
    const run = this.generation, item = this.items.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === id);
    if (!item || !this.messageCanUndo(item) || !this.repository) return false;
    const repository = this.repository, route = this.routeSnapshot();
    const token = Wire.text(Wire.object(item, 'body'), 'dismissal_id');
    const path = '/api/v1/assistant/feed/' + segment(id) + '/undo-dismiss' + (this.owner ? '?manager=' + segment(this.owner) : '');
    const admit = (): boolean => {
      const currentItem = this.items.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === id);
      return this.current(run) && this.repository === repository && this.routeIsCurrent(route) && !!currentItem &&
        this.messageState(currentItem) === 'dismissed' && Wire.text(Wire.object(currentItem, 'body'), 'dismissal_id') === token;
    };
    this.markBusy('message:' + id, true); this.error = '';
    try {
      if (!admit()) return false;
      const response = await repository.call(path, 'POST', Wire.payload(['dismissal_id'], [token]), '', admit);
      if (!this.current(run)) return false;
      const updated = Wire.object(response, 'item');
      if (Wire.text(updated, 'id') !== id || Wire.text(updated, 'conversation') !== this.conversationId) { this.error = 'request_updated'; return false; }
      this.mergeItems([updated]); return true;
    } catch (error) { if (this.current(run)) this.error = this.errorKey(error as Error); return false; }
    finally { if (this.current(run)) this.markBusy('message:' + id, false); }
  }

  private itemById(id: string): Record<string, Object> | undefined {
    return this.itemsByIdCache.get(this.items, id, (row: Record<string, Object>): string => Wire.text(row, 'id'));
  }

  private directoryTodoById(id: string): Record<string, Object> | undefined {
    return this.dirTodosByIdCache.get(this.directoryTodos, id, (row: Record<string, Object>): string => Wire.text(row, 'id'));
  }

  todo(todoId: string): Record<string, Object> { return this.todoController.todo(todoId); }
  taskCardsForConversation(): Record<string, Object>[] { return this.todoController.taskCardsForConversation(); }

  pinnedTopView(): Record<string, Object> | undefined {
    let picked: Record<string, Object> | undefined = undefined;
    let pickedVersion = -1;
    let pickedCreated = -1;
    let pickedId = '';
    const blocked = this.viewBlocksSetCache.forArray(this.viewBlocks);
    for (const key of Object.keys(this.views)) {
      if (blocked.has(key)) continue;
      const rec = Wire.record(this.views[key]);
      if (Wire.text(rec, 'pin') !== 'top') continue;
      const conv = Wire.text(rec, 'conversation');
      if (conv && this.conversationId && conv !== this.conversationId) continue;
      const version = Wire.number(rec, 'version');
      const created = parseCreatedAtStamp(rec['created_at'] ?? Wire.object(rec, 'view')['created_at']);
      const id = Wire.text(rec, 'id', key);
      if (!picked ||
        version > pickedVersion ||
        (version === pickedVersion && (created > pickedCreated || (created === pickedCreated && id >= pickedId)))) {
        picked = rec;
        pickedVersion = version;
        pickedCreated = created;
        pickedId = id;
      }
    }
    return picked;
  }

  requestSummaryTray(conversationId: string = this.conversationId): void {
    const conv = (conversationId || this.conversationId || '').trim();
    if (!conv) return;
    this.summaryTrayRequestConversation = conv;
    this.summaryTrayRequestSeq += 1;
  }

  async markPinnedCardOpened(viewKey: string, clientMsgId: string = ''): Promise<void> {
    const run = this.generation;
    const key = (viewKey || '').trim();
    if (!key || !this.conversationId || !this.current(run) || !this.repository) return;
    const existing = Wire.record(this.views[key]);
    const body = Wire.object(existing, 'view');
    const needsLook = Wire.bool(existing, 'needs_look') || Wire.bool(body, 'needs_look');
    if (!needsLook) return;
    const repository = this.repository, route = this.routeSnapshot();
    const path = '/api/v1/assistant/conversations/' + segment(this.conversationId) + '/views/' + segment(key) +
      '/actions' + (this.owner ? '?manager=' + segment(this.owner) : '');
    const msgId = (clientMsgId || '').trim() || generateClientUuidV4();
    const admit = (): boolean => this.current(run) && this.repository === repository && this.routeIsCurrent(route);
    try {
      await repository.call(path, 'POST', Wire.payload(['action', 'client_msg_id'], ['opened', msgId]), '', admit);
    } catch (_) {}
  }

  openTodo(id: string): ResourceRow | undefined { return this.todoController.openTodo(id); }
  openCoveringTodo(id: string, fallbackTitle: string = ''): ResourceRow | undefined {
    return this.todoController.openCoveringTodo(id, fallbackTitle);
  }
  async fetchDecisionVisualImageResult(todoId: string, imageUrl: string): Promise<DecisionImageFetchResult> {
    return this.todoController.fetchDecisionVisualImageResult(todoId, imageUrl);
  }
  async fetchDecisionVisualImageBytes(todoId: string, imageUrl: string): Promise<ArrayBuffer | undefined> {
    return this.todoController.fetchDecisionVisualImageBytes(todoId, imageUrl);
  }
  async fetchDecisionMachineImageResult(machineId: string, filePath: string, cwd: string = '~'): Promise<DecisionImageFetchResult> {
    return this.todoController.fetchDecisionMachineImageResult(machineId, filePath, cwd);
  }
  async fetchDecisionMachineImageBytes(machineId: string, filePath: string, cwd: string = '~'): Promise<ArrayBuffer | undefined> {
    return this.todoController.fetchDecisionMachineImageBytes(machineId, filePath, cwd);
  }
  openAgent(todoId: string, agent: Record<string, Object>): ResourceRow | undefined { return this.todoController.openAgent(todoId, agent); }
  decisionRoundKey(todoId: string, askedAt: string): string { return this.todoController.decisionRoundKey(todoId, askedAt); }
  isDecisionPutAside(todoId: string, askedAt: string): boolean { return this.todoController.isDecisionPutAside(todoId, askedAt); }
  putDecisionAsideLater(todoId: string, askedAt: string): void { this.todoController.putDecisionAsideLater(todoId, askedAt); }
  restoreDecisionAsideLater(todoId: string, askedAt: string): void { this.todoController.restoreDecisionAsideLater(todoId, askedAt); }
  isWriteBackAside(itemId: string): boolean { return this.todoController.isWriteBackAside(itemId); }
  putWriteBackAsideLater(itemId: string): void { this.todoController.putWriteBackAsideLater(itemId); }
  restoreWriteBackAsideLater(itemId: string): void { this.todoController.restoreWriteBackAsideLater(itemId); }
  decisionOutcome(key: string): string { return this.todoController.decisionOutcome(key); }
  decisionError(key: string): string { return this.todoController.decisionError(key); }
  decisionBlocker(key: string): DecisionBlockerState | undefined { return this.todoController.decisionBlocker(key); }
  isDecisionArmed(key: string, optionIdx: number): boolean { return this.todoController.isDecisionArmed(key, optionIdx); }
  armDecisionOption(key: string, optionIdx: number): boolean { return this.todoController.armDecisionOption(key, optionIdx); }
  isDecisionReplyOpen(key: string): boolean { return this.todoController.isDecisionReplyOpen(key); }
  openDecisionReply(key: string): void { this.todoController.openDecisionReply(key); }
  closeDecisionReply(key: string): void { this.todoController.closeDecisionReply(key); }
  decisionReplyDraft(key: string): string { return this.todoController.decisionReplyDraft(key); }
  setDecisionReplyDraft(key: string, value: string): void { this.todoController.setDecisionReplyDraft(key, value); }
  async refreshDecisionReplyStatus(key: string): Promise<void> { return this.todoController.refreshDecisionReplyStatus(key); }
  decisionReplyState(key: string): string { return this.todoController.decisionReplyState(key); }
  decisionReplyError(key: string): string { return this.todoController.decisionReplyError(key); }
  async answerTodoDecision(
    todoId: string,
    askedAt: string,
    option: string = '',
    fixedResponse: string = '',
    choiceLabel: string = '',
    executionMode: string = '',
    executionRevision: string = ''
  ): Promise<boolean> {
    return this.todoController.answerTodoDecision(todoId, askedAt, option, fixedResponse, choiceLabel, executionMode, executionRevision);
  }
  async sendTodoDecisionWords(
    todoId: string,
    askedAt: string,
    askId: string,
    origin: string,
    rawText: string
  ): Promise<boolean> { return this.todoController.sendTodoDecisionWords(todoId, askedAt, askId, origin, rawText); }
  async dismissTodoDecision(
    todoId: string,
    askedAt: string,
    askId: string = '',
    blockedRound: boolean = false
  ): Promise<boolean> { return this.todoController.dismissTodoDecision(todoId, askedAt, askId, blockedRound); }
  async setTodoDoneFromTray(todoId: string, done: boolean): Promise<boolean> {
    return this.todoController.setTodoDoneFromTray(todoId, done);
  }
  verifyReturnKey(todoId: string, askedAt: string): string { return this.todoController.verifyReturnKey(todoId, askedAt); }
  isVerifyReturnOpen(key: string): boolean { return this.todoController.isVerifyReturnOpen(key); }
  openVerifyReturn(key: string, defaultCriterion: string = ''): void { this.todoController.openVerifyReturn(key, defaultCriterion); }
  cancelVerifyReturn(key: string): void { this.todoController.cancelVerifyReturn(key); }
  verifyReturnDraft(key: string): string { return this.todoController.verifyReturnDraft(key); }
  setVerifyReturnDraft(key: string, text: string): void { this.todoController.setVerifyReturnDraft(key, text); }
  selectedVerifyReturnCriterion(key: string, fallback: string = ''): string {
    return this.todoController.selectedVerifyReturnCriterion(key, fallback);
  }
  selectVerifyReturnCriterion(key: string, criterion: string): void { this.todoController.selectVerifyReturnCriterion(key, criterion); }
  verifyReturnState(key: string): string { return this.todoController.verifyReturnState(key); }
  verifyReturnError(key: string): string { return this.todoController.verifyReturnError(key); }
  async submitVerifyReturn(
    todoId: string,
    askedAt: string,
    conversation: string,
    rawReason: string,
    fallbackReason: string = 'Returned for rework — please review and update.'
  ): Promise<boolean> {
    return this.todoController.submitVerifyReturn(todoId, askedAt, conversation, rawReason, fallbackReason);
  }
}
