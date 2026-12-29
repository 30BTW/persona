import { ConversationFrame, ConversationLine, ConversationTranscriptReading } from './ConversationTranscriptReading';
import { DeviceLookColorSet } from '../core/DeviceLook';
import { ConversationMarkdownCache } from '../core/Markdown';
import type { UIContext } from '@kit.ArkUI';
import { LengthMetrics } from '@kit.ArkUI';
import { i18n } from '@kit.LocalizationKit';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { DeviceLook } from './DeviceLook';
import { AgentEventDisplay, sessionIssueDisplay } from '../core/AgentEvents';
import { transcriptRecord } from '../core/Domain';
import type { JsonObject, TranscriptItem, ToolTurnProjection, WorkInspectionStep } from '../core/Domain';
import { onlyPlanUpdates, planPinned, planPosition } from '../core/ConversationPlan';
import type { ConversationPlan } from '../core/ConversationPlan';
import { ConversationRevisionLease, restoreAcknowledgedSessionDraft } from '../core/ConversationRevisionLease';
import { SessionRevision, SessionRevisionOutcome } from './SessionRevision';
import type { BranchBannerState, BranchSwitcherState, RewindEligibility, TailDisclosureState } from '../core/RewindEdit';
import { canonicalRewindPointTarget, stuckRewindTurn } from '../core/RewindPoints';
import type { RewindPointChatSnapshot } from '../core/RewindPoints';
import { conversationImageEntries, conversationImageKey } from '../core/MessageImageGallery';
import type { MessageImageGalleryEntry } from '../core/MessageImageGallery';
import { offersReplyTranslation, ttsLocaleForTarget } from '../core/ReplyTranslation';
import { replyTranslationStore, ReplyTranslationEntry, ReplyTranslationStore } from './ReplyTranslationStore';
import { AssistantFeedModel, resolveFeedPlan } from './AssistantFeed';
import { directStartFeedIds } from '../core/AssistantDispatch';
import { common } from '@kit.AbilityKit';
import {
  reconcileTimelineRows, timelineFeedCard, TimelineViewport,
  TimelineFrame, TimelineEntry, TimelineCard, TimelinePositionIndex
} from '../core/ConversationTimeline';
import { ClientModel } from './ClientModel';
import { ChatMessage, Decision, ResourceRow, Wire } from './Wire';
import { EngineStretchesLoader } from './EngineStretches';
import type { ModelChangeCandidateLine, ModelChangePoint, RefusalFallbackMeta } from '../core/EngineSwitch';
import { markModelChanges } from '../core/EngineSwitch';
import { lineSummaryViewKey } from '../core/PinnedProgressModel';
import { contextMeter } from '../core/ModelDisplay';
import { extractFeedViewId, placeCardReplies } from '../core/CardReplyPlace';
import type { CardReplyPlacementItem, CardReplyPlacementPlan, CardReplyTimelineEntry } from '../core/CardReplyPlace';
import { splitSentQuotes } from '../core/SentQuotes';
import type { SentQuotesSplit } from '../core/SentQuotes';
import { codexWaitingComputerName, isCodexWaitingSession } from '../core/CodexWaiting';
import { collectMissingReplyCatalogIds, computeMessageExchangeUsages, fetchCatalogPricesForIds, resolveEffectiveReplyUsage } from './ConversationWave38Support';
import { Tokens } from '../design/Tokens';
import { activityHeading } from '../core/WorkPresentation';
import { formatCount } from '../core/LocalePluralize';
import { tr } from '../design/Strings';
import type { ClientViewLease } from './ClientModel';
import { Motion } from '../design/Motion';
import { Haptics } from '../platform/Haptics';
import { shownSessionCloseout, stripCloseoutBlock } from '../core/Closeout';
import { ChildCard, ChildRowInput, PlacementMessage, childCardsOf, placeChildCards } from '../core/ChildCards';
import { isPlainMainChatHiddenFeedKind, shouldKeepPlainMainChatLine } from '../core/NativeTemplates';
import { nativeTemplateStore } from '../platform/NativeTemplateStore';
import { parseSessionSubagents, parseSessionWorkflows, shownWorkflows } from '../core/WorkflowCards';
import type { SubagentItem, WorkflowRun } from '../core/WorkflowCards';
import { hidesBotmuxSentinel, isBotmuxSessionData, parseBotmuxExternalTrigger } from '../core/BotmuxPresentation';
import type { BotmuxExternalTrigger } from '../core/BotmuxPresentation';
import { evaluateBubbleFold } from '../core/BubbleFold';
import type { BubbleFoldDecision } from '../core/BubbleFold';
import { isVerifiedStarSource } from '../core/StarredMessages';
import type { StarredSource } from '../core/StarredMessages';
import { StarredStore } from './StarredStore';
import { DiagnosticLineLike, ExchangeReplyUsageLookup, ModelListPrice, ReplyTokenUsage, SessionContextDiagnostic,
  chatTrace, extractSessionContextDiagnostic, findAdjacentUserTurnIndex, findFirstUnreadLineIndex, replyUsageFooterLabel } from '../core/ChatDiagnostics';
import { nativeReadAloud, NativeReadAloudController } from '../platform/NativeReadAloud';

// Long disclosures participate in the transcript's own virtual list. Only nearby batches acquire ArkUI nodes.
const workBatchSize: number = 6;
export const inlineWorkLimit: number = 18;

function stretchPrefixOf(id: string): string {
  if (!id.startsWith('stretch:')) return '';
  const second = id.indexOf(':', 8);
  if (second < 0) return '';
  const third = id.indexOf(':', second + 1);
  return third > second ? id.slice(0, third + 1) : '';
}

function messageLegPrefix(message: ChatMessage): string {
  return message.historical ? stretchPrefixOf(message.id) : '';
}

function scopedProcessId(prefix: string, id: string): string {
  return prefix && id && !id.startsWith(prefix) ? prefix + id : id;
}

function processKeyOf(reply: ChatMessage): string {
  return scopedProcessId(messageLegPrefix(reply), reply.itemId || reply.id);
}

// One exchange can be split into many inspection groups around public prose. Keep
// those groups intact for disclosure, including each call's own receipts and images.
class TurnDisclosure {
  readonly owner: ChatMessage;
  readonly settled: boolean;
  readonly turnKey: string;
  readonly legPrefix: string;
  private readonly anchor: ChatMessage;
  header?: ChatMessage;
  preview?: ChatMessage;
  failures: number = 0;
  constructor(turnId: string, message: ChatMessage, reply?: ChatMessage, legPrefix: string = '') {
    this.legPrefix = legPrefix;
    this.turnKey = legPrefix + 'turn-work:' + turnId;
    this.settled = !!reply;
    this.anchor = reply ?? message;
    this.owner = reply ?? new ChatMessage(this.turnKey, 'work');
    if (!reply) {
      this.owner.itemId = this.turnKey;
      this.owner.ownerTarget = message.ownerTarget;
      this.owner.historical = message.historical;
      this.owner.processIds = [];
    }
  }
  record(message: ChatMessage, work: ToolTurnProjection): void {
    if (!this.settled) {
      this.owner.toolCount += work.toolCount;
      this.owner.running = work.running;
      if (work.running && work.unresolvedToolCount > 0) this.owner.work = work;
      this.owner.liveSummary = message.liveSummary;
    }
    for (const step of work.inspectionSteps) {
      if (step.kind === 'tool' && step.failed && !step.recovered) this.failures++;
      if (step.kind === 'fold' && step.item.fold?.errors === step.toolCount) this.failures += step.toolCount;
    }
  }
  // Stream-only updates need not invalidate the work row. Share only within
  // the same projected source object; another history may reuse every wire id.
  present(header: ChatMessage, cache: WeakMap<ChatMessage, ChatMessage>): void {
    const previous = cache.get(this.anchor);
    const ids = header.processIds, prior = previous?.processIds;
    if (previous && previous.itemId === header.itemId && previous.liveSummary === header.liveSummary &&
      previous.work === header.work && previous.running === header.running && previous.toolCount === header.toolCount &&
      (ids === prior || (ids && prior && ids.length === prior.length && ids.every((id: string, i: number): boolean => id === prior[i])))) {
      this.header = previous;
      return;
    }
    this.header = header;
    cache.set(this.anchor, header);
  }
}

interface MessageHost {
  workflowsForWork: (work: ToolTurnProjection) => WorkflowRun[];
  subagentsForWork: (work: ToolTurnProjection) => SubagentItem[];
  activityFeed: (visibleFeed: Record<string, Object>[], directStartIds: Set<string>) => Record<string, Object>[];
  displayLines: (styled: ConversationLine[]) => ConversationLine[];
  model: () => ClientModel;
  feed: () => AssistantFeedModel;
  active: () => boolean;
  mounted: () => boolean;
  reading: () => ConversationTranscriptReading;
  environment: () => NativeEnvironment;
  availableWidth: () => number;
  revisions: () => SessionRevision;
  engineStretches: () => EngineStretchesLoader;
  dismissedNextStep: () => string;
  look: () => DeviceLook;
  starred: () => StarredStore;
  readAloud: () => NativeReadAloudController;
  getUIContext: () => UIContext | undefined;
  isAssistantConversationRow: () => boolean;
}

// Row state belongs to the conversation, not a recycled native list item.
@ObservedV2
export class ConversationMessages {
  private readonly host: MessageHost;
  constructor(host: MessageHost) { this.host = host; }

  @Trace private translationStore: ReplyTranslationStore = replyTranslationStore;
  @Trace viewingHistory: boolean = false;
  @Trace branchBanner: BranchBannerState | null = null;
  @Trace branchPartial: boolean = false;
  @Trace branchSwitchers: Record<string, BranchSwitcherState> = {};
  @Trace tailDisclosure: TailDisclosureState | null = null;
  @Trace lines: ConversationLine[] = [];
  @Trace editRecoveryVisible: boolean = false;
  @Trace imageGallery: MessageImageGalleryEntry[] = [];
  readonly imageIndices: Map<string, number> = new Map();
  @Trace expanded: string[] = [];
  @Trace unfoldedBubbles: string[] = [];
  @Trace cardReplyPlan: CardReplyPlacementPlan = placeCardReplies([]);
  private quoteSplitCache: WeakMap<ChatMessage, SentQuotesSplit> = new WeakMap<ChatMessage, SentQuotesSplit>();
  private lastBranchMessages: ChatMessage[] = [];
  private lastBranchItems: readonly TranscriptItem[] = [];
  private lastBranchFeed: Record<string, Object>[] = [];
  private lastBranchBanner: BranchBannerState | null = null;
  private lastBranchSwitchers: Record<string, BranchSwitcherState> = {};
  linesPosVersion: number = 0;
  readonly lineIndexCache: TimelinePositionIndex = new TimelinePositionIndex();
  private readonly timelineViewport: TimelineViewport = new TimelineViewport();
  @Trace replyCostPricesRevision: number = 0;
  readonly replyCostPrices: Map<string, ModelListPrice | null> = new Map();
  private replyCostFetching: Set<string> = new Set();
  private replyUsageLookup: ExchangeReplyUsageLookup | null = null;
  @Trace timeMessageId: string = '';
  @Trace workReady: boolean = false;
  private workTarget: string = '';
  shownPlanReport: string = '';
  private workView: ClientViewLease | undefined;
  @Trace openProcesses: string[] = [];
  @Trace closedSoloGroups: string[] = [];
  // Archive disclosure is local to the selected version. The three main arrays
  // above are persisted by the reading-position and work-preference stores.
  @Trace private historyProcesses: string[] = [];
  @Trace private historyExpanded: string[] = [];
  @Trace private historyClosedSolo: string[] = [];
  private historyDisclosure: string = '';
  private processRevision: number = 0;
  readonly documents: ConversationMarkdownCache = new ConversationMarkdownCache();
  private workBatches: WeakMap<ToolTurnProjection, WorkInspectionStep[][]> = new WeakMap();
  private readonly workHeaders: WeakMap<ChatMessage, ChatMessage> = new WeakMap();
  readonly hiddenProcessAnchors: Map<string, string> = new Map();

  get model(): ClientModel { return this.host.model(); }
  get feed(): AssistantFeedModel { return this.host.feed(); }
  get active(): boolean { return this.host.active(); }
  get mounted(): boolean { return this.host.mounted(); }
  get reading(): ConversationTranscriptReading { return this.host.reading(); }
  get environment(): NativeEnvironment { return this.host.environment(); }
  get availableWidth(): number { return this.host.availableWidth(); }
  get revisions(): SessionRevision { return this.host.revisions(); }
  get engineStretches(): EngineStretchesLoader { return this.host.engineStretches(); }
  get dismissedNextStep(): string { return this.host.dismissedNextStep(); }
  get look(): DeviceLook { return this.host.look(); }
  get starred(): StarredStore { return this.host.starred(); }
  get readAloud(): NativeReadAloudController { return this.host.readAloud(); }
  isAssistantConversationRow(): boolean { return this.host.isAssistantConversationRow(); }

  showWelcome(): boolean {
    return this.model.selected.kind === 'conversation' && this.active && this.model.connected && this.model.transcriptHistoryReady &&
      this.model.itemsAnchored && !this.model.itemsPageError &&
      !this.viewingHistory && this.tailDisclosure === null &&
      !this.model.hasMoreMessages && !this.lines.length && !this.model.error && !this.feed.error;
  }
  private cloneMessageWithText(source: ChatMessage, text: string): ChatMessage {
    const copy = new ChatMessage(source.id, source.role, text);
    copy.recaps = source.recaps; copy.terminalRecap = source.terminalRecap; copy.at = source.at; copy.work = source.work;
    copy.toolCount = source.toolCount; copy.thoughtCount = source.thoughtCount; copy.imageId = source.imageId; copy.imageIds = source.imageIds;
    copy.taskBrief = source.taskBrief; copy.userTextClipped = source.userTextClipped; copy.narration = source.narration; copy.queued = source.queued;
    copy.event = source.event; copy.turnChanges = source.turnChanges; copy.turnDuration = source.turnDuration; copy.turnMilliseconds = source.turnMilliseconds;
    copy.processIds = source.processIds; copy.leadIds = source.leadIds; copy.partialProcess = source.partialProcess; copy.liveSummary = source.liveSummary;
    copy.providerRetry = source.providerRetry; copy.nextStep = source.nextStep; copy.itemId = source.itemId; copy.textLang = source.textLang;
    copy.sourceFingerprint = source.sourceFingerprint; copy.ownerTarget = source.ownerTarget; copy.imagePaths = source.imagePaths; copy.filePaths = source.filePaths;
    copy.running = source.running; copy.failed = source.failed; copy.deliveryState = source.deliveryState; copy.held = source.held;
    copy.localOperation = source.localOperation; copy.localImageCount = source.localImageCount; copy.source = source.source;
    copy.branchGroup = source.branchGroup; copy.beforeCompact = source.beforeCompact; copy.retiredSegment = source.retiredSegment;
    copy.historical = source.historical; copy.raw = source.raw;
    return copy;
  }
  private insertTimelinePlan(lines: ConversationLine[], plan: ConversationPlan): void {
    const card = new ConversationLine('plan:' + this.model.target());
    card.plan = plan;
    card.planPinned = planPinned(lines, plan, this.model.turnWorking());
    const anchor = this.reading.readingPlan === card.id ? lines.findIndex((line: ConversationLine): boolean => line.id === this.reading.beforePlan) : -1;
    lines.splice(anchor >= 0 ? anchor + 1 : planPosition(lines, plan.sourceId, card.planPinned), 0, card);
  }
  syncTimeline(): void {
    this.reading.timelinePending = false;
    // A model selection can notify before the outgoing feed closes. Never let its
    // cards render or its retained history absorb another conversation's snapshot.
    const selected = this.model.selected;
    const feedMatches = selected.kind === 'conversation' &&
      (!this.feed.conversationId || this.feed.conversationId === selected.id) &&
      (!this.feed.owner || (this.feed.owner === this.model.profile.manager && (!selected.manager || this.feed.owner === selected.manager)));
    const currentFeed: Record<string, Object>[] = feedMatches ? this.feed.items : [];
    const rawFeed: JsonObject[] = currentFeed.map((item: Record<string, Object>): JsonObject => item as Object as JsonObject);
    const view = this.revisions.branchView(rawFeed);
    const keepBranchWhileLoading = !view.viewing_history && this.revisions.branchLoading && this.lastBranchMessages.length > 0;
    this.syncHistoryRevisionVisibility(view.viewing_history || keepBranchWhileLoading, this.revisions.branchLoading);
    const disclosure = this.viewingHistory ?
      JSON.stringify([this.model.target(), this.revisions.selectedBranchGroupId, this.revisions.selectedBranchId]) : '';
    if (disclosure !== this.historyDisclosure) {
      this.historyDisclosure = disclosure;
      this.historyProcesses = [];
      this.historyExpanded = [];
      this.historyClosedSolo = [];
      this.processRevision++;
    }
    this.branchBanner = keepBranchWhileLoading ? this.lastBranchBanner : view.banner;
    this.branchPartial = view.partial;
    this.branchSwitchers = keepBranchWhileLoading ? this.lastBranchSwitchers : view.switchers;
    this.tailDisclosure = view.tail_disclosure;

    if (!this.viewingHistory && this.active && this.model.transcriptHistoryReady && this.model.hasMoreMessages) this.model.prefetchOlder();
    let pendingReplacement = '';
    let boundEdit = false;
    let displayMessages: ChatMessage[];
    let displayFeed: Record<string, Object>[];
    let stretchSources: Map<string, TranscriptItem> | undefined;
    if (keepBranchWhileLoading) {
      displayMessages = this.lastBranchMessages;
      displayFeed = this.lastBranchFeed;
    } else if (view.viewing_history) {
      displayMessages = this.model.projectTranscriptItems(view.visible_items, false, true);
      displayFeed = view.visible_feed.map((card: JsonObject): Record<string, Object> => card as Object as Record<string, Object>);
      this.lastBranchMessages = displayMessages;
      this.lastBranchFeed = displayFeed;
      this.lastBranchBanner = view.banner;
      this.lastBranchSwitchers = view.switchers;
    } else {
      this.lastBranchMessages = []; this.lastBranchFeed = []; this.lastBranchBanner = null; this.lastBranchSwitchers = {};
      displayMessages = this.model.messages;
      displayFeed = currentFeed;
      const editing = this.revisions.editState === 'rewinding' || this.revisions.editState === 'sending' ||
        this.revisions.editState === 'send_failed';
      boundEdit = editing && !!this.revisions.editItemId &&
        this.revisions.ownsReplacement(this.model.target(), this.model.transcriptHistory());
      if (boundEdit) {
        const editIdx = displayMessages.findIndex((msg: ChatMessage): boolean => msg.itemId === this.revisions.editItemId);
        const editedText = this.revisions.editOptimisticText || this.revisions.editText;
        if (editIdx >= 0) {
          displayMessages = displayMessages.slice(0, editIdx + 1);
          displayMessages[editIdx] = this.cloneMessageWithText(displayMessages[editIdx], editedText);
        } else {
          // Server already pushed the rewound transcript while phase 2 send is still in flight or failed:
          // keep a synthetic tail bubble so Updating / Retry Send stays visible until completed or cancelled.
          const pending = new ChatMessage('edit-pending:' + this.revisions.editItemId, 'user', editedText);
          pending.itemId = this.revisions.editItemId;
          pending.ownerTarget = this.model.target();
          pendingReplacement = pending.id;
          displayMessages = displayMessages.concat([pending]);
        }
      }
      if (this.model.selected.kind === 'session') {
        const stretchProj = this.engineStretches.project(
          this.model.selected.session || this.model.selected.id,
          this.model.transcriptItems(),
          (items: readonly TranscriptItem[], running: boolean, historical: boolean): ChatMessage[] => this.model.projectTranscriptItems(items, running, historical)
        );
        if (stretchProj.messages.length > 0) {
          displayMessages = stretchProj.messages.concat(displayMessages);
          stretchSources = stretchProj.sources;
        }
      }
    }

    this.imageGallery = conversationImageEntries(displayMessages, this.model.target());
    this.imageIndices.clear();
    this.imageGallery.forEach((entry: MessageImageGalleryEntry, index: number): void => { this.imageIndices.set(entry.key, index); });
    const messages = new Map<string, ChatMessage>(), cards = new Map<string, Record<string, Object>>();
    for (const message of displayMessages) messages.set(message.id, message);
    if (!keepBranchWhileLoading) this.lastBranchItems = view.viewing_history ? view.visible_items : [];
    const rawUsageItems = this.viewingHistory ? this.lastBranchItems : this.model.transcriptItems();
    const plainMain = nativeTemplateStore.plainMainChat && this.host.isAssistantConversationRow() && !view.viewing_history;
    const visibleFeed = displayFeed.filter((item: Record<string, Object>): boolean => {
      const kind = Wire.text(item, 'kind');
      if (plainMain && isPlainMainChatHiddenFeedKind(kind)) return false;
      return kind !== 'today' &&
        (view.viewing_history || !this.model.feedInBackground(kind, Date.parse(Wire.text(item, 'at'))));
    });
    const planIndex = this.feed.plans as Record<string, Record<string, Object>>;
    const directStartIds = directStartFeedIds(visibleFeed, (item: Record<string, Object>): Record<string, Object> | undefined =>
      resolveFeedPlan(item, planIndex, Wire.text(item, 'conversation', this.feed.conversationId)));
    const activities: TimelineCard[] = this.host.activityFeed(visibleFeed, directStartIds)
      .map((item: Record<string, Object>): TimelineCard => {
        const card = timelineFeedCard(item);
        cards.set(card.id, item);
        return card;
      });
    const live = !this.viewingHistory && feedMatches;
    const retry = this.model.itemsAutoRetryPending || this.model.itemsRetrying;
    const anchored = this.model.transcriptHistoryReady && this.model.itemsAnchored &&
      !this.model.itemsPartial && !this.model.chatHistoryLoading && !retry;
    const frame: TimelineFrame = {
      timeline: live ? this.feed.timeline : undefined,
      history: live ? this.model.transcriptHistory() : '',
      ownerTarget: live ? this.model.target() : '',
      pendingReplacement: pendingReplacement,
      authoritative: live && anchored,
      ready: !live || (anchored && !this.model.turnWorking()),
      error: live && !!this.model.itemsPageError && !retry,
      hasMore: live && this.model.hasMoreMessages
    };
    const distinct = messages.size === displayMessages.length ? displayMessages : Array.from(messages.values());
    const lines = this.timelineViewport.render(distinct, rawUsageItems, activities, frame, this.model.transcriptVersion)
      .map((entry: TimelineEntry): ConversationLine => new ConversationLine(entry.id, messages.get(entry.messageId), cards.get(entry.cardId)));
    const report = transcriptRecord(this.currentSessionData?.plan);
    this.shownPlanReport = JSON.stringify(report ?? null);
    const plan = view.viewing_history ? undefined : this.model.executionPlan(report);
    if (plan) this.insertTimelinePlan(lines, plan);
    if (!view.viewing_history) this.model.personaQuestions.forEach((request: Decision): void => {
      lines.push(new ConversationLine('persona-question:' + request.id, undefined, undefined, request));
    });
    if ((!plan || this.reading.readingPlan !== 'plan:' + this.model.target()) && this.reading.readingPlan) this.reading.setPlanReading(this.reading.readingPlan, false);
    const baseVisible = lines.filter((line: ConversationLine): boolean => {
      if ((line.message?.id === this.dismissedNextStep && !line.message?.nextStep?.selected) ||
        onlyPlanUpdates(line.message?.work)) {
        return false;
      }
      if (!plainMain) return true;
      if (line.message?.supervisionActivity) {
        return shouldKeepPlainMainChatLine({
          kind: 'supervision',
          supervisionLive: line.message.supervisionActivity.status === 'running'
        });
      }
      if (line.card) {
        return shouldKeepPlainMainChatLine({
          kind: 'feed',
          feedKind: Wire.text(line.card, 'kind')
        });
      }
      return true;
    });
    this.replyUsageLookup = computeMessageExchangeUsages(rawUsageItems);
    const revisionById = new Map<string, TranscriptItem>();
    if (stretchSources) {
      stretchSources.forEach((item: TranscriptItem, key: string): void => {
        if (key && !revisionById.has(key)) revisionById.set(key, item);
      });
    }
    for (let i = 0; i < rawUsageItems.length; i++) {
      const item = rawUsageItems[i];
      if (item.id && !revisionById.has(item.id)) revisionById.set(item.id, item);
    }
    const styled = this.insertModelChangeDividers(this.virtualWorkLines(this.processLines(baseVisible, plan, revisionById)));
    this.cardReplyPlan = placeCardReplies(styled.map((line: ConversationLine): CardReplyTimelineEntry => {
      const m = line.message, user = m?.role === 'user';
      return { lineId: line.id, role: m ? m.role : (line.card ? 'card' : ''), messageId: m?.id,
        cardViewId: line.card ? extractFeedViewId(line.card) : undefined,
        cardItemId: m && m.role === 'assistant' && m.itemId ? m.itemId : undefined,
        cardReply: user && m ? this.model.cardReplyFor(m) : undefined,
        inOutbox: m ? !!(m.held || m.failed || m.localOperation || (m.deliveryState && m.deliveryState !== 'done')) : false,
        editing: m ? (this.revisions.editState === 'editing' && !!m.itemId && m.itemId === this.revisions.editItemId) : false,
        hasForward: m ? this.model.sentForwards(m).length > 0 : false,
        hasOtherSource: m ? !!this.model.sentOtherSourceTitle(m) : false,
        hasMedia: m ? (m.imagePaths.length > 0 || m.imageIds.length > 0 || !!m.imageId || m.filePaths.length > 0) : false,
        hasQuotes: user && m ? this.quoteSplit(m).hasQuotes : false };
    }));
    const display = this.host.displayLines(styled);
    for (let i = 0; i < display.length; i++) {
      const line = display[i];
      const attached = this.cardReplyPlan.attachedByCardLineId.get(line.id);
      line.cardReplyAttachedKey = attached ? attached.map((item: CardReplyPlacementItem): string => item.messageId + ':' + item.viewId).join(',') : '';
      const receipt = line.message ? this.cardReplyPlan.receiptByMessageId.get(line.message.id) : undefined;
      line.cardReplyReceiptKey = receipt ? receipt.viewId + ':' + receipt.targetLineId : '';
      line.summaryViewKey = !view.viewing_history && line.card ? lineSummaryViewKey(line.card, this.feed.views, this.feed.conversationId, this.feed.viewBlocks) : '';
    }
    // A node receipt, restored draft, and projected history may arrive in any order.
    // Keep active edit/recovery controls reachable even when the original prompt is absent.
    const editState = this.revisions.editState;
    const hasEditRow = !!this.revisions.editItemId && display.some((line: ConversationLine): boolean =>
      line.message?.role === 'user' && line.message?.itemId === this.revisions.editItemId);
    const activeEdit = editState === 'send_failed' || editState === 'editing' ||
      editState === 'rewinding' || editState === 'sending';
    this.editRecoveryVisible = !this.viewingHistory && activeEdit && this.revisions.isCurrent() &&
      (editState === 'editing' ? !hasEditRow : (!boundEdit || !hasEditRow));
    this.reading.markLatest(display);
    this.prefetchReplyCatalogPrices(displayMessages);
    const place = this.reading.readingPlace(), placed = place ? this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', place.id) : -1;
    if (reconcileTimelineRows(this.lines, display, ConversationLine.same)) this.linesPosVersion++;
    const traceKey = this.model.target();
    if (chatTrace.isEnabled(traceKey)) chatTrace.noteLines(traceKey, display.length, this.model.turnWorking());
    this.reading.restoreRelationAnchor();
    this.reading.keepReadingPlace(place, placed);
    this.reading.pinLatest();
    this.reading.followReading();
  }
  private extractRefusalFallbackMeta(line: ConversationLine): RefusalFallbackMeta | undefined {
    const eventItem = line.message?.event;
    if (!eventItem) return undefined;
    const refusal = transcriptRecord(eventItem.model_refusal);
    if (!refusal) return undefined;
    const textField = (key: string): string => {
      const value = refusal[key];
      return typeof value === 'string' ? value : '';
    };
    return {
      originalModel: textField('original_model'),
      fallbackModel: textField('fallback_model'),
      category: textField('category'),
      subtype: textField('subtype'),
      explanation: textField('explanation'),
      text: textField('text')
    };
  }

  private insertModelChangeDividers(lines: ConversationLine[]): ConversationLine[] {
    if (lines.length < 1) return lines;
    const candidates: ModelChangeCandidateLine[] = lines.map((line: ConversationLine): ModelChangeCandidateLine => ({
      id: line.id,
      role: line.message ? line.message.role : (line.card ? 'card' : line.decision ? 'decision' : ''),
      startsExchange: !!line.processReply || line.message?.role === 'work' || !!line.message?.engineSwitch,
      inFoldedRound: false,
      isSupervisionOrRecap: !!line.decision || line.message?.role === 'recap' || !!line.card,
      isUserNoticeOrImages: line.message?.role === 'user' && !line.message.text && (line.message.imagePaths.length > 0 || !!line.message.imageId),
      replyModel: line.message?.role === 'assistant' ? line.message.replyModel : '',
      replySeq: line.message?.role === 'assistant' ? line.message.replySeq : 0,
      refusalFallback: this.model.selected.kind === 'conversation' ? this.extractRefusalFallbackMeta(line) : undefined
    }));
    if (this.model.selected.kind === 'session') {
      for (let i = 0; i < lines.length; i++) {
        const meta = this.extractRefusalFallbackMeta(lines[i]);
        if (meta) candidates[i].refusalFallback = meta;
      }
    }
    // Ordinary switches are attributed to the next reply, never to a separate timeline row.
    const marks = markModelChanges(candidates).filter((point: ModelChangePoint): boolean => !!point.hasRefusal);
    if (!marks.length) return lines;
    const mergedNoticeIds = new Set<string>();
    for (let m = 0; m < marks.length; m++) {
      if (marks[m].mergedNoticeLineId) mergedNoticeIds.add(marks[m].mergedNoticeLineId!);
    }
    const out: ConversationLine[] = [];
    let markIdx = 0;
    for (let i = 0; i < lines.length; i++) {
      while (markIdx < marks.length && marks[markIdx].before && marks[markIdx].lineIndex === i) {
        const mc = new ConversationLine(marks[markIdx].id);
        mc.modelChange = marks[markIdx];
        out.push(mc);
        markIdx++;
      }
      if (!mergedNoticeIds.has(lines[i].id)) {
        out.push(lines[i]);
      }
      while (markIdx < marks.length && !marks[markIdx].before && marks[markIdx].lineIndex === i) {
        const mc = new ConversationLine(marks[markIdx].id);
        mc.modelChange = marks[markIdx];
        out.push(mc);
        markIdx++;
      }
    }
    return out;
  }
  private virtualWorkLines(lines: ConversationLine[]): ConversationLine[] {
    const result: ConversationLine[] = [];
    for (const header of lines) {
      result.push(header);
      const message = header.message, work = message?.work;
      if (!message || !work || work.inspectionSteps.length <= inlineWorkLimit) continue;
      const open = this.viewingHistory ? this.workExpanded(header) :
        header.soleProcessGroup ? !this.closedSoloGroups.includes(message.id) : this.expanded.includes(message.id);
      if (!open) continue;
      let batches = this.workBatches.get(work);
      if (!batches) {
        const rows = work.inspectionSteps;
        batches = [];
        for (let i = 0; i < rows.length; i += workBatchSize) batches.push(rows.slice(i, i + workBatchSize));
        this.workBatches.set(work, batches);
      }
      header.workBatch = batches[0]; header.joinsNext = batches.length > 1;
      for (let i = 1; i < batches.length; i++) {
        const batch = batches[i];
        const id = 'work-batch:' + JSON.stringify([header.readingId, batch[0].kind, batch[0].id]);
        const line = new ConversationLine(id, message);
        line.readingId = id; line.workBatch = batch; line.continuation = true; line.joinsNext = i + 1 < batches.length;
        result.push(line);
      }
    }
    return result;
  }
  private workProcesses(lines: ConversationLine[], owners: Map<string, ChatMessage>,
    sources: Map<string, TranscriptItem>): Map<ChatMessage, TurnDisclosure> {
    const starts = new Map<string, TurnDisclosure>(), turns = new Map<ChatMessage, TurnDisclosure>();
    for (const line of lines) {
      const message = line.message, work = message?.work;
      if (!message || !work?.turnId || !work.inspectionSteps.length) continue;
      const leg = messageLegPrefix(message);
      const turnScopeId = scopedProcessId(leg, work.turnId);
      let turn = starts.get(turnScopeId);
      if (!turn) {
        turn = new TurnDisclosure(work.turnId, message, owners.get(message.id), leg);
        starts.set(turnScopeId, turn);
        for (const input of work.userMessages) starts.set(scopedProcessId(leg, input.id), turn);
        turns.set(turn.owner, turn);
      }
      turn.record(message, work);
    }
    // A partial page can start with a private thought, absent from the visible rows.
    // Seed each engine leg independently so earlier stretches never cross into live work.
    const firstByLeg = new Map<string, string>();
    for (const key of sources.keys()) {
      const leg = stretchPrefixOf(key);
      if (!firstByLeg.has(leg)) firstByLeg.set(leg, key);
    }
    let activeLeg: string | undefined;
    let active: TurnDisclosure | undefined;
    for (const line of lines) {
      const message = line.message;
      if (!message) continue;
      const leg = messageLegPrefix(message);
      if (leg !== activeLeg) {
        activeLeg = leg;
        const seed = firstByLeg.get(leg);
        active = seed ? starts.get(seed) : undefined;
      }
      const id = scopedProcessId(leg, message.itemId || message.id);
      if (message.work) active = starts.get(scopedProcessId(leg, message.work.turnId));
      else if (starts.has(id) || message.role === 'user' || message.role === 'recap' ||
        message.event?.wake || message.event?.kind === 'turn_duration') active = starts.get(id);
      if (message.role === 'assistant') {
        // Claude also projects uncommitted answer text as a narration row. Only
        // the wire annotation authorizes folding; a streamed replacement has no itemId.
        const source = message.itemId ? sources.get(scopedProcessId(leg, message.itemId)) : undefined;
        if (source?.kind !== 'text' || source.role !== 'assistant' || source['narration'] !== true ||
          source['is_error'] || source['model_refusal'] || message.failed ||
          message.imageId || message.imageIds.length || message.filePaths.length || message.imagePaths.length) {
          if (active) active.preview = undefined;
          if (source) owners.delete(message.id);
          continue;
        }
      } else if (!message.work) continue;
      if (!active || active.settled || active.legPrefix !== leg || active.owner.ownerTarget !== message.ownerTarget) continue;
      if (!message.work) active.preview = message;
      active.owner.processIds?.push(message.id);
      owners.set(message.id, active.owner);
    }
    return turns;
  }
  private processLines(lines: ConversationLine[], plan?: ConversationPlan, sources?: Map<string, TranscriptItem>): ConversationLine[] {
    const legPrefix = (message: ChatMessage): string => {
      if (!message.historical || !message.id.startsWith('stretch:')) return '';
      const second = message.id.indexOf(':', 8);
      if (second < 0) return '';
      const third = message.id.indexOf(':', second + 1);
      return third > second ? message.id.slice(0, third + 1) : '';
    };
    const scoped = (prefix: string, id: string): string => prefix && id && !id.startsWith(prefix) ? prefix + id : id;
    const keyOf = (reply: ChatMessage): string => scoped(legPrefix(reply), reply.itemId || reply.id);
    const owners = new Map<string, ChatMessage>(), leads = new Map<string, ChatMessage>();
    for (const line of lines) {
      const reply = line.message;
      if (reply?.processIds) {
        const leg = legPrefix(reply);
        for (const id of reply.processIds) owners.set(scoped(leg, id), reply);
        for (const id of reply.leadIds ?? []) leads.set(scoped(leg, id), reply);
      }
    }
    const expanded = new Set(this.viewingHistory ? this.historyProcesses : this.openProcesses);
    const turns = sources ? this.workProcesses(lines, owners, sources) : new Map<ChatMessage, TurnDisclosure>();
    this.hiddenProcessAnchors.clear();
    turns.forEach((turn: TurnDisclosure, owner: ChatMessage): void => {
      const ownerKey = keyOf(owner);
      // Keep an explicitly opened trace open as its real reply replaces the live header.
      // Partial replies retain their wire id for paging through missing history.
      const continuing = turn.settled && !owner.partialProcess && expanded.has(turn.turnKey);
      if (turn.settled && !continuing) {
        this.hiddenProcessAnchors.set('process:' + turn.turnKey, 'process:' + ownerKey);
        if (!turn.failures) return;
      }
      const header = turn.settled ? this.cloneMessageWithText(owner, owner.text) : owner;
      if (continuing) {
        expanded.add(ownerKey);
        header.itemId = turn.turnKey;
      } else if (turn.settled && turn.legPrefix && header.itemId !== ownerKey) {
        header.itemId = ownerKey;
      }
      if (turn.failures) header.liveSummary = tr('work_failure_count').replace('{n}', String(turn.failures));
      turn.present(header, this.workHeaders);
    });
    const visibleProcess = new Set<string>();
    for (const line of lines) {
      const owner = line.message && owners.get(line.message.id);
      if (!owner) continue;
      visibleProcess.add(keyOf(owner));
    }
    const planOwner = plan?.sourceId ? this.model.messages.find((m: ChatMessage): boolean =>
      !!m.work?.inspectionSteps.some((step: WorkInspectionStep): boolean => step.id === plan.sourceId)) : undefined;
    const shown = new Set<string>(), hidden = new Set<string>(), result: ConversationLine[] = [];
    const addHeader = (reply: ChatMessage): void => {
      const replyKey = keyOf(reply);
      if (shown.has(replyKey)) return;
      let display = turns.get(reply)?.header ?? reply;
      if (display === reply && legPrefix(reply) && display.itemId !== replyKey) {
        const cached = this.workHeaders.get(reply);
        if (cached && cached.itemId === replyKey && cached.text === reply.text) display = cached;
        else {
          display = this.cloneMessageWithText(reply, reply.text);
          display.itemId = replyKey;
          this.workHeaders.set(reply, display);
        }
      }
      const header = new ConversationLine('process:' + keyOf(display));
      header.processReply = display; result.push(header); shown.add(replyKey);
    };
    for (const line of lines) {
      const lead = line.message && leads.get(line.message.id);
      if (lead && visibleProcess.has(keyOf(lead))) addHeader(lead);
      // A pinned plan has left its update, so it neither folds nor hides with the process of that turn.
      const owner = owners.get(line.message?.id || (line.plan && !line.planPinned ? planOwner?.id || '' : ''));
      const turn = owner ? turns.get(owner) : undefined;
      if (owner && !(line.plan && turn && !turn.settled)) {
        const key = keyOf(owner);
        if (line.plan && !visibleProcess.has(key) && !(owner.partialProcess && this.model.hasMoreMessages)) continue;
        if (owner.leadIds?.length || (turn && !turn.settled)) addHeader(owner);
        if (!expanded.has(key) && (!line.message || turn?.preview !== line.message)) {
          hidden.add(key); this.hiddenProcessAnchors.set(line.readingId, 'process:' + key);
          if (line.plan && this.reading.readingPlan === line.id) this.reading.setPlanReading(line.id, false);
          continue;
        }
        addHeader(owner);
        // Each section belongs to this one explicit disclosure. Keep per-section
        // closes, but do not require an extra tap for every intervening paragraph.
        line.soleProcessGroup = !!line.message?.work;
      }
      const reply = line.message;
      if (reply && (hidden.has(keyOf(reply)) || (reply.partialProcess && this.model.hasMoreMessages))) addHeader(reply);
      line.hasProcess = !!reply && shown.has(keyOf(reply));
      result.push(line);
    }
    return result;
  }
  processOpen(itemId: string): boolean {
    return (this.viewingHistory ? this.historyProcesses : this.openProcesses).includes(itemId);
  }
  toggleProcess(reply: ChatMessage): void {
    if (!this.active || reply.ownerTarget !== this.model.target()) return;
    const historical = this.viewingHistory, disclosure = this.historyDisclosure;
    if (historical && (!reply.historical || (!this.lastBranchMessages.includes(reply) &&
      !this.lines.some((line: ConversationLine): boolean => line.processReply === reply)))) return;
    if (!historical && reply.historical && !this.lines.some((line: ConversationLine): boolean => line.processReply === reply)) return;
    const key = processKeyOf(reply);
    const opening = !this.processOpen(key);
    const archivedWork = historical && opening ? new Set<string>(reply.processIds || []) : undefined;
    const needsDetails = !!archivedWork && this.lastBranchMessages.some((message: ChatMessage): boolean =>
      archivedWork.has(message.id) && !!message.work?.inspectionSteps.some((step: WorkInspectionStep): boolean => step.kind === 'fold'));
    const revision = ++this.processRevision, epoch = this.reading.readingEpoch, motion = this.reading.readingMotion;
    const headerId = 'process:' + key;
    const nativeIndex = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', headerId) + this.reading.readingPrefix();
    let offset: number = Number.NaN;
    try { offset = this.reading.scroller.getItemRect(nativeIndex).y; } catch (_) {}
    this.reading.holdWorkReading((): void => {
      if (opening) this.reading.atEnd = false;
      const ids = historical ? this.historyProcesses : this.openProcesses;
      const next = opening ? ids.concat([key]) : ids.filter((id: string): boolean => id !== key);
      if (historical) this.historyProcesses = next;
      else this.openProcesses = next;
      this.syncTimeline();
    });
    if (!opening) return;
    const isOpen = (): boolean => this.mounted && this.active && epoch === this.reading.readingEpoch &&
      this.historyDisclosure === disclosure && this.processOpen(key);
    const expansion = historical ? (needsDetails ? this.revisions.expandBranchWork() : Promise.resolve(false)) :
      this.model.expandTurnProcess(reply, isOpen);
    void expansion.then((): void => {
      if (!isOpen()) return;
      const restore = new ConversationFrame((): void => {
        if (!isOpen() || this.processRevision !== revision || this.reading.readingMotion !== motion || !Number.isFinite(offset)) return;
        const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', headerId);
        if (index < 0) return;
        try {
          const nativeIndex = this.reading.readingPrefix() + index, rect = this.reading.scroller.getItemRect(nativeIndex);
          if (!rect.height || Math.abs(rect.y - offset) > Tokens.hairline) {
            this.reading.scroller.scrollToIndex(nativeIndex, false, ScrollAlign.START, {extraOffset:LengthMetrics.vp(-offset)});
          }
        } catch (_) { /* The native list may have detached after expansion. */ }
      });
      try { this.host.getUIContext()?.postFrameCallback(restore); } catch (_) { /* The view has detached. */ }
    });
  }
  processLabel(reply: ChatMessage): string {
    const ms = reply.turnMilliseconds;
    if (ms === undefined || !Number.isFinite(ms) || ms < 0) {
      if (reply.liveSummary) return reply.liveSummary;
      if (reply.work?.running) return activityHeading(reply.work, tr).title;
      if (reply.role === 'work' && reply.toolCount) return tr('activity_total_calls').replace('{n}', String(reply.toolCount));
      return tr('turn_process');
    }
    const sec = Math.floor(ms / 1000), min = Math.floor(sec / 60);
    const key = min >= 60 ? 'turn_elapsed_hours' : min ? 'turn_elapsed_minutes' : ms > 0 && ms < 1000 ? 'turn_elapsed_short' : 'turn_elapsed_seconds';
    const elapsed = tr(key).replace('{h}', String(Math.floor(min / 60))).replace('{m}', String(min % 60)).replace('{s}', String(sec % 60));
    return reply.liveSummary ? reply.liveSummary + ' · ' + elapsed : elapsed;
  }
  async syncWork(): Promise<void> {
    const target = this.model.target();
    if (this.workTarget === target && this.workView?.valid()) return;
    const lease = this.model.captureView('work:' + target);
    this.workTarget = target; this.workView = lease; this.workReady = false; this.expanded = [];
    try {
      const value = await lease.read();
      if (value && this.workView === lease && lease.valid()) this.expanded = Wire.strings(Wire.parse(value), 'expanded');
    } catch (_) { /* Unreadable preferences start folded. */ }
    if (this.workView === lease && lease.valid()) this.workReady = true;
  }
  private toggleWork(message: ChatMessage): void {
    const lease = this.workView, id = message.id;
    if (!this.active || !this.workReady || !lease?.valid() || message.ownerTarget !== this.model.target() || this.workTarget !== message.ownerTarget) return;
    this.expanded = this.expanded.includes(id) ? this.expanded.filter((value: string): boolean => value !== id) : this.expanded.concat([id]);
    lease.write(JSON.stringify(Wire.payload(['expanded'], [this.expanded]))).catch((): void => {
      if (this.workView === lease && lease.valid()) this.model.error = 'cache_unavailable';
    });
    if (this.expanded.includes(id) && !message.historical) void this.model.expandWork(message);
  }
  retireWork(): void {
    this.workView = undefined;
    this.workTarget = '';
  }

  workExpanded(line: ConversationLine): boolean {
    const id = line.message!.id;
    const closed = this.viewingHistory ? this.historyClosedSolo : this.closedSoloGroups;
    const expanded = this.viewingHistory ? this.historyExpanded : this.expanded;
    return line.soleProcessGroup ? !closed.includes(id) : expanded.includes(id);
  }

  loadWorkGroup(message: ChatMessage): void {
    if (!this.active || message.ownerTarget !== this.model.target()) return;
    if (!this.viewingHistory) {
      if (!message.historical) void this.model.expandWork(message);
      return;
    }
    if (message.historical && this.lastBranchMessages.includes(message) &&
      message.work?.inspectionSteps.some((step: WorkInspectionStep): boolean => step.kind === 'fold')) {
      void this.revisions.expandBranchWork();
    }
  }

  toggleWorkGroup(line: ConversationLine): void {
    const message = line.message!;
    if (this.viewingHistory) {
      if (!this.active || !message.historical || message.ownerTarget !== this.model.target() || !this.lastBranchMessages.includes(message)) return;
      const ids = line.soleProcessGroup ? this.historyClosedSolo : this.historyExpanded;
      const next = ids.includes(message.id) ? ids.filter((id: string): boolean => id !== message.id) : ids.concat([message.id]);
      if (line.soleProcessGroup) this.historyClosedSolo = next;
      else this.historyExpanded = next;
      if (this.workExpanded(line)) this.loadWorkGroup(message);
      this.syncTimeline();
      return;
    }
    // Earlier engine stretches are read-only too, but their local rows are part
    // of the live list. Reject a stale archive callback once its row detached.
    if (message.historical && !this.lines.includes(line)) return;
    if (!line.soleProcessGroup) { this.toggleWork(message); return; }
    if (this.closedSoloGroups.includes(message.id)) {
      this.closedSoloGroups = this.closedSoloGroups.filter((id: string): boolean => id !== message.id);
      this.loadWorkGroup(message);
    } else this.closedSoloGroups = this.closedSoloGroups.concat([message.id]);
  }

  @Computed get bubbleColors(): DeviceLookColorSet {
    const palette = this.look.palette(this.model.style);
    return this.environment.dark ? palette.dark : palette.light;
  }
  @Computed get bubbleMaximum(): number {
    return Math.max(Tokens.touch, Math.min(this.availableWidth, Tokens.readingMax) - Tokens.page * 2 - Tokens.touch);
  }
  messageMaximum(message: ChatMessage): number {
    const hasAttachments = message.imagePaths.length > 0 || message.imageIds.length > 0 || !!message.imageId || message.filePaths.length > 0;
    return this.bubbleMaximum + (hasAttachments ? Tokens.touch - Tokens.section : 0);
  }
  @Computed get markdownWorkspace(): string {
    const row = this.model.selected;
    return row.machine ? row.path || Wire.text(row.data(), 'cwd') : '';
  }

  @Computed get currentSessionData(): JsonObject | undefined {
    if (this.model.selected.kind !== 'session') return undefined;
    const row = this.model.sessions.find((item: ResourceRow): boolean => item.machine === this.model.selected.machine &&
      (item.session || item.id) === (this.model.selected.session || this.model.selected.id)) || this.model.selected;
    return row.data() as Object as JsonObject;
  }
  @Computed get sessionWorkflows(): WorkflowRun[] {
    return parseSessionWorkflows(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get visibleHeaderWorkflows(): WorkflowRun[] {
    return shownWorkflows(this.sessionWorkflows);
  }
  // The child sessions folded under this one (core/ChildCards.ts): rows read only when the session list changes, placed per exchange.
  @Computed get childCardRows(): ChildCard[] {
    const selected = this.model.selected, sid = selected.session || selected.id;
    if (selected.kind !== 'session') return [];
    const rows = this.model.sessions.filter((r: ResourceRow): boolean => r.raw.includes(sid))
      .map((r: ResourceRow): ChildRowInput => ({
        machine: r.machine, session: r.session || r.id, title: r.title, state: r.state, data: r.data()
      }));
    const agents = new Set<string>(this.sessionSubagents.map((a: SubagentItem): string => a.session_id));
    return childCardsOf(rows, selected.machine, sid, agents);
  }
  @Computed get childCardPlaces(): Map<string, ChildCard[]> {
    const rows = this.childCardRows.length ? this.model.messages.map((m: ChatMessage): PlacementMessage =>
      ({ id: m.id, role: m.role, at: m.at })) : [];
    return placeChildCards(rows, this.childCardRows, !this.model.hasMoreMessages);
  }
  @Computed get sessionSubagents(): SubagentItem[] {
    return parseSessionSubagents(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get showsCloseoutCard(): boolean {
    if (this.model.selected.kind !== 'session' || this.model.turnWorking()) return false;
    return !!shownSessionCloseout(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get lastAssistantLineId(): string {
    for (let i = this.lines.length - 1; i >= 0; i--) {
      const candidate = this.lines[i]?.message;
      if (!candidate) continue;
      if (candidate.role === 'user' || candidate.event?.supervision_user === true) break;
      if (candidate.role === 'assistant' && !candidate.narration) return candidate.id;
    }
    return '';
  }
  @Computed get isBotmuxSession(): boolean {
    if (this.model.selected.kind !== 'session') return false;
    return isBotmuxSessionData(this.currentSessionData as Object as Record<string, Object> | undefined) ||
      this.model.messages.some((m: ChatMessage): boolean => !!m.botmux);
  }
  @Computed get botmuxExternalTrigger(): BotmuxExternalTrigger | undefined {
    return parseBotmuxExternalTrigger(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  workflowsForWork(work: ToolTurnProjection): WorkflowRun[] { return this.host.workflowsForWork(work); }
  subagentsForWork(work: ToolTurnProjection): SubagentItem[] { return this.host.subagentsForWork(work); }
  @Computed get sessionIssue(): AgentEventDisplay | undefined {
    if (!this.currentSessionData) return undefined;
    return sessionIssueDisplay(this.currentSessionData, tr);
  }
  @Computed get issueEchoId(): string {
    const issue = this.sessionIssue;
    if (!issue) return '';
    const last = this.model.messages.filter((m: ChatMessage): boolean => m.role === 'assistant' || m.role === 'user' || m.event?.kind === 'provider_error').pop();
    if (!last || last.role === 'user') return '';
    const text = last.event?.kind === 'provider_error' ? last.event.text : last.text;
    if (!text) return '';
    if (text.trim() === issue.body.trim()) return last.id;
    // The Hub prefixes the recorded Codex failure but stores the unprefixed session error.
    return last.event?.kind === 'provider_error' && text.trim().replace(/^API Error:\s*/i, '') === issue.body.trim()
      ? last.id : '';
  }
  @Computed get replySession(): JsonObject | undefined {
    if (this.viewingHistory || !this.model.connected) return undefined;
    return this.model.revisionSessionRow().data() as Object as JsonObject;
  }

  private liveSelectedRow(): ResourceRow | undefined {
    const selected = this.model.selected;
    if (!selected || !selected.id) return undefined;
    const targetSession = selected.session || selected.id;
    const pool = selected.kind === 'conversation' ? this.model.conversations : this.model.sessions;
    const matched = pool.find((row: ResourceRow): boolean =>
      (row.session || row.id) === targetSession &&
      (!selected.machine || row.machine === selected.machine) &&
      (!selected.manager || row.manager === selected.manager)
    );
    return matched || selected;
  }

  @Computed get sessionDiagnostics(): SessionContextDiagnostic | null {
    const source = this.liveSelectedRow();
    if (!source || Wire.bool(source.data(), 'usage_unknown')) return null;
    const result = extractSessionContextDiagnostic(source.data());
    // The composer already owns the context meter. Preserve cache diagnostics without repeating its counts.
    if (!result || this.viewingHistory) return result;
    return result.cacheHitPercent !== null ? result : null;
  }

  sessionDiagnosticText(): string {
    const data = this.sessionDiagnostics;
    if (!data) return '';
    const context = this.viewingHistory ? contextMeter(data.contextTokens, data.contextWindow, tr) : '';
    const cache = data.cacheHitPercent !== null ? tr('context_cache_hit').replace('{rate}', String(data.cacheHitPercent)) : '';
    return [context, cache].filter((part: string): boolean => !!part).join(' · ');
  }

  private diagnosticLines(): DiagnosticLineLike[] {
    return this.lines.map((line: ConversationLine): DiagnosticLineLike => ({
      id: line.id,
      role: line.message?.role || '',
      at: line.message?.at || 0,
      unread: line.message?.unread === true
    }));
  }
  @Computed get firstUnreadLineId(): string {
    const source = this.liveSelectedRow();
    const seenAtStr = source ? Wire.text(source.data(), 'seen_at') : '';
    const seenAtMs = seenAtStr ? Date.parse(seenAtStr) : 0;
    const idx = findFirstUnreadLineIndex(this.diagnosticLines(), Number.isFinite(seenAtMs) ? seenAtMs : 0);
    return idx >= 0 && idx < this.lines.length ? this.lines[idx].id : '';
  }

  @Computed get userTurnCount(): number {
    let count = 0;
    for (const line of this.lines) {
      if (line.message?.role === 'user') count++;
    }
    return count;
  }

  jumpToUserTurn(direction: -1 | 1): void {
    const anchor = Math.max(0, this.reading.firstVisibleIndex - this.reading.readingPrefix());
    const idx = findAdjacentUserTurnIndex(this.diagnosticLines(), anchor, direction);
    if (idx < 0) return;
    Haptics.tap();
    const turn = this.lines[idx];
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    const history = owner.transcriptHistory(), branch = this.revisions.selectedBranchId;
    const epoch = this.reading.readingEpoch, motion = this.reading.readingMotion;
    const current = (): boolean => this.mounted && this.active && this.model === owner && owner.owns(generation, scope) &&
      owner.target() === target && owner.transcriptHistory() === history && this.revisions.selectedBranchId === branch &&
      this.reading.readingEpoch === epoch && this.reading.readingMotion === motion;
    this.reading.requestLineJump(idx, turn.id, current, (): void => {}, ScrollAlign.START, false);
  }
  isCodexWaiting(): boolean {
    if (this.model.selected.kind !== 'session') return false;
    const row = this.liveSelectedRow() ?? this.model.selected;
    return isCodexWaitingSession(row.data(), row.state);
  }
  codexWaitingComputer(): string {
    return codexWaitingComputerName(this.model.machineName(this.model.selected.machine), tr('codex_waiting_computer_fallback'));
  }
  @Trace revisionResult: string = '';
  @Trace revisionCacheError: string = '';
  private revisionKey: string = '';
  private revisionVersion: number = -1;
  private revisionContextKey: string = '';
  private wasBranchLoading: boolean = false;
  private stuckRewindCacheKey: string = '';
  private stuckRewindCacheSelRaw: string = '';
  private stuckRewindCacheSessRaw: string = '';
  private stuckRewindCacheConvRaw: string = '';
  private stuckRewindCacheValue: string = '';
  revisionVisibilityRevision: number = 0;
  private revisionMenuLease: ConversationRevisionLease | undefined = undefined;
  syncRevision(): void {
    if (!this.active || !this.model.connected || !this.model.isChat()) {
      if (this.revisionContextKey) this.invalidateRevisionMenuContext();
      this.revisionContextKey = '';
      this.wasBranchLoading = false;
      this.revisions.hide(); this.revisionKey = ''; return;
    }
    const key = JSON.stringify([this.model.connectionGeneration(), this.model.scope(), this.model.target()]);
    if (key !== this.revisionContextKey) {
      this.revisionContextKey = key;
      this.invalidateRevisionMenuContext();
    }
    if (key !== this.revisionKey) {
      this.revisionKey = key; this.revisionResult = ''; this.revisionCacheError = '';
      this.revisions.open(this.model, this.model.selected, this.model.transcriptItems(), true, this.model.transcriptHistory(), this.model.tailBranches);
      this.revisionVersion = this.model.transcriptVersion;
    } else if (this.revisionVersion !== this.model.transcriptVersion) {
      this.revisions.updateItems(this.model.transcriptItems(), this.model.transcriptHistory(), this.model.tailBranches);
      this.revisionVersion = this.model.transcriptVersion;
    }
  }
  async submitInPlaceEdit(): Promise<void> {
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    const ok = await this.revisions.submitEdit();
    if (ok && this.active && this.model === owner && owner.owns(generation, scope) && owner.target() === target) {
      Haptics.success();
      owner.loadChat(owner.selected).catch((): void => {});
    }
  }
  displaysEditUpdating(line?: ConversationLine): boolean {
    const busy = this.revisions.editState === 'rewinding' || this.revisions.editState === 'sending';
    if (!busy) return false;
    if (!line) return this.editRecoveryVisible;
    const message = line.message;
    return !this.editRecoveryVisible && message?.role === 'user' && !!message.itemId &&
      message.itemId === this.revisions.editItemId;
  }
  displaysEditControls(line?: ConversationLine): boolean {
    const recoverable = this.revisions.editState === 'send_failed' ||
      (this.revisions.editState === 'editing' && this.editRecoveryVisible);
    if (!recoverable) return false;
    if (!line) return this.editRecoveryVisible;
    const message = line.message;
    return !this.editRecoveryVisible && message?.role === 'user' && !!message.itemId &&
      message.itemId === this.revisions.editItemId;
  }
  editDeliveryError(): string {
    if (this.revisions.editState === 'editing') {
      return this.revisions.editError || 'session_revision_target_changed';
    }
    return this.editRecoveryVisible && !this.revisions.editCheckNeeded ? 'session_revision_target_changed' :
      this.revisions.editError || 'failed';
  }
  editControlKey(): string {
    if (this.revisions.editState !== 'send_failed' &&
      !(this.revisions.editState === 'editing' && this.editRecoveryVisible)) return '';
    return this.revisions.deliveryKey() + (this.editRecoveryVisible ? '/recovery' : '/row');
  }
  acceptsEditControl(editor: SessionRevision, intent: string): boolean {
    const active = editor.editState === 'send_failed' || (editor.editState === 'editing' && this.editRecoveryVisible);
    return this.mounted && this.active && !this.viewingHistory && this.revisions === editor && editor.isCurrent() &&
      active && this.editControlKey() === intent;
  }
  async retryInPlaceEditSend(): Promise<void> {
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    if (this.editRecoveryVisible && (this.revisions.editState === 'editing' || !this.revisions.editCheckNeeded)) {
      if (this.active && this.revisions.isCurrent()) {
        await owner.loadChat(owner.selected).catch((error: Error): void => {
          if (this.model === owner && owner.owns(generation, scope) && owner.target() === target) owner.reportError(error);
        });
        if (this.active && this.model === owner && owner.owns(generation, scope) && owner.target() === target &&
          this.revisions.isCurrent() && this.revisions.editState === 'editing' && this.revisions.editSourceState === 'failed') {
          this.revisions.retry();
        }
      }
      return;
    }
    const ok = await this.revisions.retryEditSend();
    if (ok && this.active && this.model === owner && owner.owns(generation, scope) && owner.target() === target) {
      Haptics.success();
      owner.loadChat(owner.selected).catch((): void => {});
    }
  }
  retireRevision(): void {
    this.invalidateRevisionMenuContext();
    this.revisionContextKey = '';
    this.wasBranchLoading = false;
    this.revisions.hide();
    this.revisionKey = '';
  }
  syncHistoryRevisionVisibility(nextViewingHistory: boolean, loadingBranch: boolean): void {
    const wasViewingHistory = this.viewingHistory;
    this.viewingHistory = nextViewingHistory;
    if ((!wasViewingHistory && this.viewingHistory) || (!this.wasBranchLoading && loadingBranch)) {
      this.invalidateRevisionMenuContext();
    }
    this.wasBranchLoading = loadingBranch;
  }
  private invalidateRevisionMenuContext(): void { this.revisionVisibilityRevision++; this.revisionMenuLease = undefined; }
  captureRevisionMenuLease(message: ChatMessage): void {
    this.revisionMenuLease = undefined;
    const id = message.itemId, target = this.model.target(), generation = this.model.connectionGeneration(), scope = this.model.scope();
    if (!id || message.ownerTarget !== target || !this.active || !this.model.connected || !this.model.isChat() ||
      !this.model.owns(generation, scope) || !this.revisions.isCurrent()) return;
    const fingerprint = this.revisions.fingerprint(id);
    if (!fingerprint || (!this.revisions.canFork(id) && !this.revisions.canRewind(id))) return;
    this.revisionMenuLease = new ConversationRevisionLease(this.model, generation, scope, target, this.revisionVisibilityRevision,
      id, fingerprint, message.ownerTarget);
  }
  revisionOwnerCurrent(lease: ConversationRevisionLease, message: ChatMessage): boolean {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const currentSession = this.revisions.isCurrent() && this.model.owns(lease.generation, lease.scope);
    return lease.owns(this.model, this.active, this.model.connected, this.model.demo, generation, scope, target,
      this.revisionVisibilityRevision, message.itemId, message.ownerTarget, currentSession);
  }
  revisionLeaseCurrent(lease: ConversationRevisionLease, message: ChatMessage): boolean {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const currentSession = this.revisions.isCurrent() && this.model.owns(lease.generation, lease.scope);
    return lease.matches(this.model, this.active, this.model.connected, this.model.demo, generation, scope, target,
      this.revisionVisibilityRevision, message.itemId, this.revisions.fingerprint(lease.itemId), message.ownerTarget, currentSession);
  }
  takeRevisionMenuLease(message: ChatMessage): ConversationRevisionLease | undefined {
    const lease = this.revisionMenuLease;
    this.revisionMenuLease = undefined;
    return lease && this.revisionLeaseCurrent(lease, message) ? lease : undefined;
  }
  async restoreRevisionDraft(outcome: SessionRevisionOutcome, lease: ConversationRevisionLease, message: ChatMessage): Promise<void> {
    await restoreAcknowledgedSessionDraft(this.model, outcome, (): boolean => this.revisionOwnerCurrent(lease, message), (): void => {
      this.revisionCacheError = 'cache_unavailable';
    });
  }
  async finishRewindDraftConfirmation(outcome: SessionRevisionOutcome, lease: ConversationRevisionLease, message: ChatMessage): Promise<void> {
    if (this.revisionOwnerCurrent(lease, message)) await this.restoreRevisionDraft(outcome, lease, message);
    if (this.revisionOwnerCurrent(lease, message)) this.model.loadChat(this.model.selected).catch((): void => {});
  }

  messageEligibility(message: ChatMessage): RewindEligibility {
    const empty: RewindEligibility = {
      showEditAction: false,
      actionLabel: 'none',
      canEditInPlace: false,
      canRewind: false,
      canRewindCode: false,
      blockReason: null,
      confirmNotice: null,
    };
    if (this.viewingHistory || message.historical || message.role !== 'user' || !message.itemId ||
      message.ownerTarget !== this.model.target() || message.held || message.failed ||
      (message.localOperation && message.deliveryState !== 'done')) {
      return empty;
    }
    return this.revisions.eligibility(message.itemId);
  }
  isSubagentSession(): boolean {
    const selected = this.model.selected;
    const sid = selected.session || selected.id;
    const sessData = typeof this.model.revisionSessionRow === 'function' ? this.model.revisionSessionRow(selected).data() : selected.data();
    const convRow = typeof this.model.revisionConversationRow === 'function' ? this.model.revisionConversationRow(selected) : undefined;
    const convData: Record<string, Object> = convRow ? convRow.data() : {};
    return sid.includes('@') ||
      Wire.bool(sessData, 'is_subagent') || Wire.bool(convData, 'is_subagent') ||
      Wire.text(sessData, 'source_kind') === 'subagent_transcript' || Wire.text(convData, 'source_kind') === 'subagent_transcript';
  }
  supportsRewindAnyPoint(): boolean {
    if (this.isSubagentSession() || !this.model.isChat()) return false;
    const selected = this.model.selected;
    const sessData = typeof this.model.revisionSessionRow === 'function' ? this.model.revisionSessionRow(selected).data() : selected.data();
    const convRow = typeof this.model.revisionConversationRow === 'function' ? this.model.revisionConversationRow(selected) : undefined;
    const convData: Record<string, Object> = convRow ? convRow.data() : {};
    const sessCaps = Wire.object(sessData, 'capabilities');
    if (Wire.has(sessCaps, 'rewind_any_point')) return Wire.bool(sessCaps, 'rewind_any_point');
    const convCaps = Wire.object(convData, 'capabilities');
    return Wire.has(convCaps, 'rewind_any_point') && Wire.bool(convCaps, 'rewind_any_point');
  }
  rewindPointChatSnapshot(): RewindPointChatSnapshot {
    const selected = this.model.selected;
    const sessRow = typeof this.model.revisionSessionRow === 'function' ? this.model.revisionSessionRow(selected) : selected;
    const sessData = sessRow.data();
    const convRow = typeof this.model.revisionConversationRow === 'function' ? this.model.revisionConversationRow(selected) : undefined;
    const convData: Record<string, Object> = convRow ? convRow.data() : {};
    const states = [Wire.text(sessData, 'state'), Wire.text(sessData, 'status'), Wire.text(convData, 'state'), Wire.text(convData, 'status'), sessRow.state, selected.state];
    const starting = Wire.bool(sessData, 'starting') || Wire.bool(convData, 'starting');
    const pendingInteractions = Math.max(
      Wire.number(sessData, 'pending_interactions'),
      Wire.number(convData, 'pending_interactions'),
      Wire.number(sessData, 'pending_questions'),
      Wire.number(convData, 'pending_questions'),
    );
    const hasOpenDecision = !!this.model.decision &&
      this.model.decision.machine === selected.machine &&
      this.model.decision.session === (selected.session || selected.id) &&
      ['open', 'pending', 'unknown', 'answering'].includes(this.model.decision.status);
    const running = states.includes('working') || states.includes('needs_you') || states.includes('blocked') ||
      starting || pendingInteractions > 0 || hasOpenDecision;
    const queuedCount = Array.isArray(sessData['queued'])
      ? (sessData['queued'] as Object[]).length
      : Array.isArray(convData['queued'])
        ? (convData['queued'] as Object[]).length
        : 0;
    const pendingSwitch =
      Object.keys(Wire.object(sessData, 'pending_switch')).length > 0 ||
      Object.keys(Wire.object(convData, 'pending_switch')).length > 0;
    const switching = Wire.bool(sessData, 'switching') || Wire.bool(convData, 'switching') || pendingSwitch;
    const canFork = Wire.bool(selected.data(), 'can_fork') === true;
    const history = this.model.transcriptHistory();
    const listSignature = [
      history,
      running ? '1' : '0',
      String(queuedCount),
      String(pendingInteractions),
      hasOpenDecision ? '1' : '0',
      switching ? '1' : '0',
      pendingSwitch ? '1' : '0',
      canFork ? '1' : '0',
      this.model.viewerRole || 'full',
      String(this.revisions.branchRevision),
      running ? '' : String(this.model.revisionItemsVersion),
    ].join('|');
    return { history, running, queuedCount, items: this.model.transcriptItems(), listSignature };
  }
  canonicalRewindItemId(itemId: string): string {
    if (!itemId.includes('#')) return itemId;
    return canonicalRewindPointTarget(itemId, this.model.transcriptItems());
  }
  stuckRewindTurnItemId(): string {
    if (this.viewingHistory || !this.model.connected || !this.model.isChat()) return '';
    if (this.revisions.rewindState === 'rewinding' || this.revisions.branchLoading || this.revisions.editState !== 'idle') return '';
    const selected = this.model.selected;
    const sessRow = typeof this.model.revisionSessionRow === 'function' ? this.model.revisionSessionRow(selected) : selected;
    const convRow = typeof this.model.revisionConversationRow === 'function' ? this.model.revisionConversationRow(selected) : undefined;
    const convRaw = convRow ? convRow.raw : '';
    const decision = this.model.decision;
    const localSending = typeof this.model.hasLocalSendInFlight === 'function' && this.model.hasLocalSendInFlight();
    const compacting = typeof this.model.hasCompactionInFlight === 'function' && this.model.hasCompactionInFlight();
    const cacheKey = [
      this.model.target(),
      selected.key(),
      selected.state,
      sessRow.key(),
      sessRow.state,
      convRow ? convRow.key() : '',
      convRow ? convRow.state : '',
      String(this.model.revisionItemsVersion),
      this.model.viewerRole || 'full',
      decision ? decision.machine + ':' + decision.session + ':' + decision.status : '',
      localSending ? '1' : '0',
      compacting ? '1' : '0',
      this.revisions.rewindState,
      String(this.revisions.currentEpoch()),
      String(this.revisions.branchRevision),
      this.revisions.isCurrent() ? '1' : '0',
    ].join('|');
    if (
      cacheKey === this.stuckRewindCacheKey &&
      selected.raw === this.stuckRewindCacheSelRaw &&
      sessRow.raw === this.stuckRewindCacheSessRaw &&
      convRaw === this.stuckRewindCacheConvRaw
    ) {
      return this.stuckRewindCacheValue;
    }
    let result = '';
    if (this.supportsRewindAnyPoint()) {
      const sessData = sessRow.data();
      const convData: Record<string, Object> = convRow ? convRow.data() : {};
      const states = [Wire.text(sessData, 'state'), Wire.text(sessData, 'status'), Wire.text(convData, 'state'), Wire.text(convData, 'status'), sessRow.state, selected.state];
      const starting = Wire.bool(sessData, 'starting') || Wire.bool(convData, 'starting');
      const unlisted = Wire.bool(sessData, 'unlisted') || Wire.bool(convData, 'unlisted');
      if (!states.includes('working') && !starting && !unlisted) {
        const failed = [
          Wire.text(sessData, 'turn_error'), Wire.text(sessData, 'turn_error_kind'), Wire.text(sessData, 'turn_error_code'),
          Wire.text(convData, 'turn_error'), Wire.text(convData, 'turn_error_kind'), Wire.text(convData, 'turn_error_code'),
        ].some((value: string): boolean => value.trim().length > 0);
        const items = this.model.transcriptItems();
        const entry = stuckRewindTurn(items, failed);
        if (entry) {
          const canonicalId = canonicalRewindPointTarget(entry.id, items);
          const canonicalItem = canonicalId === entry.id ? entry : items.find((item: TranscriptItem): boolean => item.id === canonicalId) ?? entry;
          if (this.revisions.rewindPointEligibility(canonicalItem.id, canonicalItem).canRewind) {
            result = canonicalItem.id;
          }
        }
      }
    }
    this.stuckRewindCacheKey = cacheKey;
    this.stuckRewindCacheSelRaw = selected.raw;
    this.stuckRewindCacheSessRaw = sessRow.raw;
    this.stuckRewindCacheConvRaw = convRaw;
    this.stuckRewindCacheValue = result;
    return result;
  }
  switcherForMessage(message: ChatMessage): BranchSwitcherState | undefined {
    const key = message.itemId || message.id;
    return key ? this.branchSwitchers[key] : undefined;
  }
  inlineEditNoticeText(): string {
    const isAssistant = this.revisions.editConfirmNotice === 'assistant_baseline' ||
      this.isAssistantConversationRow();
    const count = this.revisions.editTurnsAfter;
    let text = tr(isAssistant ? 'edit_notice_assistant_single' : 'edit_notice_agent_single');
    if (count > 0) {
      text = isAssistant
        ? formatCount(tr, 'edit_notice_assistant_turns_one', 'edit_notice_assistant_turns', count)
        : formatCount(tr, 'edit_notice_agent_turns_one', 'edit_notice_agent_turns', count);
    }
    if (this.revisions.editHiddenBackgroundTurns > 0) {
      text += ' ' + formatCount(tr, 'edit_notice_hidden_turns_one', 'edit_notice_hidden_turns', this.revisions.editHiddenBackgroundTurns);
    }
    return text;
  }
  starSourceFor(message: ChatMessage): StarredSource | undefined {
    const row = this.model.selected;
    const machine = row.machine;
    const session = row.session || row.id;
    const itemId = message.itemId || message.id;
    if (!machine || !session || !itemId || message.ownerTarget !== this.model.target()) return undefined;
    if (message.role !== 'user' && message.role !== 'assistant') return undefined;
    if (message.held || message.failed || (message.localOperation && message.deliveryState !== 'done')) return undefined;
    const conversation = row.kind === 'conversation' ? 'assistant' : 'agent';
    const source: StarredSource = {
      machine_id: machine,
      session_id: session,
      item_id: itemId,
      conversation: conversation,
      source_fingerprint: message.sourceFingerprint || undefined
    };
    return isVerifiedStarSource(source) ? source : undefined;
  }
  canStarMessage(message: ChatMessage): boolean {
    if (!this.active || !this.model.connected || !this.model.isChat()) return false;
    if (!this.starred.canWriteFor(this.model)) return false;
    if (!message.text.trim()) return false;
    return this.starSourceFor(message) !== undefined;
  }
  isMessageStarred(message: ChatMessage): boolean {
    void this.starred.indexRevision;
    const source = this.starSourceFor(message);
    if (!source) return false;
    return this.starred.isStarred(this.model, source);
  }
  isStarPending(message: ChatMessage): boolean {
    void this.starred.pendingRevision;
    const source = this.starSourceFor(message);
    if (!source) return false;
    return this.starred.isPending(this.model, source);
  }
  isTranslationCandidate(message: ChatMessage): boolean {
    return message.role === 'assistant' && !message.narration && !!message.text.trim() &&
      !this.isStreamingMessage(message) && message.ownerTarget === this.model.target();
  }
  translationEntry(message: ChatMessage): ReplyTranslationEntry | undefined {
    if (!this.isTranslationCandidate(message)) return undefined;
    return this.translationStore.entryFor(
      this.model.scope(),
      message.id,
      message.text,
      this.model.replyTranslationTarget(),
      this.viewingHistory || message.historical
    );
  }
  /** Translate is offered on a finished reply, unless the owner switched it off and none is on this one. */
  offersTranslation(message: ChatMessage): boolean {
    if (!this.isTranslationCandidate(message)) return false;
    if (!this.translationStore.isSwitchedOff(this.model.scope())) return true;
    const entry = this.translationEntry(message);
    return !!entry && (entry.shown || entry.running);
  }
  offersInlineTranslateButton(message: ChatMessage): boolean {
    if (!this.offersTranslation(message)) return false;
    const entry = this.translationEntry(message);
    if (entry && (entry.shown || entry.running || !!entry.error)) return true;
    return offersReplyTranslation(message.textLang, this.model.replyTranslationTarget());
  }
  renderedMessageText(message: ChatMessage): string {
    const entry = this.translationEntry(message);
    if (entry && entry.visible) {
      return entry.inPlace ? entry.translatedMarkdown() : entry.bilingualMarkdown();
    }
    if (this.showsCloseoutCard && message.role === 'assistant' && !message.narration && message.id === this.lastAssistantLineId) {
      return stripCloseoutBlock(message.text);
    }
    return message.text;
  }
  extractsTranslationSlots(message: ChatMessage): boolean {
    const entry = this.translationEntry(message);
    return !!(entry && entry.visible && !entry.inPlace);
  }
  copyTextForMessage(message: ChatMessage): string {
    const entry = this.translationEntry(message);
    if (entry && entry.visible) return entry.copiedText();
    return message.text;
  }
  toggleMessageTranslation(message: ChatMessage): void {
    if (!this.isTranslationCandidate(message)) return;
    Haptics.tap();
    this.model.toggleReplyTranslation(
      message.id,
      message.text,
      this.viewingHistory || message.historical
    );
  }
  retryMessageTranslation(message: ChatMessage): void {
    if (!this.isTranslationCandidate(message)) return;
    Haptics.tap();
    this.model.retryReplyTranslation(
      message.id,
      message.text,
      this.viewingHistory || message.historical
    );
  }
  private readAloudTranslationArticleId(message: ChatMessage): string {
    return (message.itemId || message.id) + ':tr';
  }
  isReadingTranslation(message: ChatMessage): boolean {
    return this.readAloud.active && this.readAloud.activeArticleId === this.readAloudTranslationArticleId(message);
  }
  readAloudTranslation(message: ChatMessage): void {
    const entry = this.translationEntry(message);
    if (!entry || !entry.hasSpeakableText) return;
    const articleId = this.readAloudTranslationArticleId(message);
    if (this.readAloud.active && this.readAloud.activeArticleId === articleId) {
      void this.readAloud.stop();
      return;
    }
    const text = entry.speakableText();
    if (!text.trim()) return;
    Haptics.tap();
    const locale = ttsLocaleForTarget(entry.target, text);
    void this.readAloudText(text, this.model.selected.title || tr('persona'), articleId, locale);
  }
  async readAloudText(text: string, title: string, articleId: string, preferredLocale?: string): Promise<void> {
    let ctx: common.Context | undefined;
    try {
      const ui = this.host.getUIContext();
      if (!ui) return;
      ctx = ui.getHostContext() as common.Context | undefined;
    } catch (_) { return; }
    await nativeReadAloud.speak(ctx, text, title, articleId, preferredLocale);
  }
  timeHint(message: ChatMessage): string {
    if (message.role !== 'user' || !(message.at > 0)) return '';
    return tr(this.timeMessageId === message.id ? 'chat_hide_sent_time' : 'chat_show_sent_time');
  }
  displayLanguage(): string | undefined {
    if (this.model.language !== 'default') return this.model.language;
    try { return i18n.System.getSystemLanguage() || undefined; } catch (_) { return undefined; }
  }
  toggleMessageTime(message: ChatMessage): void {
    if (!this.active || !this.timeHint(message) || (message.ownerTarget && message.ownerTarget !== this.model.target())) return;
    this.reading.holdWorkReading((): void => { this.timeMessageId = this.timeMessageId === message.id ? '' : message.id; });
  }
  isStreamingMessage(message: ChatMessage): boolean {
    if (!this.active || message.role !== 'assistant' || !this.lines.length) return false;
    const working = this.model.assistantReplyWorking() || this.model.canStop();
    if (!working) return false;
    for (let i = this.lines.length - 1; i >= 0; i--) {
      const candidate = this.lines[i].message;
      if (!candidate) continue;
      // Working is conversation-wide. A later turn owns it even before its
      // first assistant delta, so never repair an earlier reply as a live tail.
      if (candidate.role === 'user' || candidate.event?.supervision_user === true) return false;
      if (candidate.role === 'assistant') return candidate.id === message.id;
    }
    return false;
  }
  private userBubbleFold(message: ChatMessage, maxBubbleWidth: number): BubbleFoldDecision {
    const typed = this.quoteSplit(message).rest;
    if (message.role !== 'user' || !typed) return { foldable: false, estimatedLines: 1, foldedText: typed };
    return evaluateBubbleFold(typed, maxBubbleWidth, this.environment.fontScale);
  }
  quoteSplit(message: ChatMessage): SentQuotesSplit {
    if (message.role !== 'user') return { hasQuotes: false, onlyQuotes: false, quotes: [], rest: message.text };
    let cached = this.quoteSplitCache.get(message);
    if (!cached) { cached = splitSentQuotes(message.text); this.quoteSplitCache.set(message, cached); }
    return cached;
  }
  cardReplyAttached(lineId: string): readonly CardReplyPlacementItem[] { return this.cardReplyPlan.attachedByCardLineId.get(lineId) || []; }
  cardReplyReceipt(messageId: string): CardReplyPlacementItem | undefined { return this.cardReplyPlan.receiptByMessageId.get(messageId); }
  toggleBubbleFold(id: string): void {
    Haptics.tap();
    const next = this.unfoldedBubbles.includes(id)
      ? this.unfoldedBubbles.filter((entry: string): boolean => entry !== id)
      : this.unfoldedBubbles.concat([id]);
    try {
      Motion.run(this.host.getUIContext(), Motion.layout(this.environment.reduceMotion), (): void => { this.unfoldedBubbles = next; });
    } catch (_) { this.unfoldedBubbles = next; }
  }
  isUserMessageFoldable(message: ChatMessage): boolean {
    return message.role === 'user' && this.userBubbleFold(message, this.messageMaximum(message)).foldable;
  }
  renderedUserMessageText(message: ChatMessage): string {
    const typed = this.quoteSplit(message).rest;
    if (message.role !== 'user' || !typed) return typed;
    const fold = this.userBubbleFold(message, this.messageMaximum(message));
    return !fold.foldable || this.unfoldedBubbles.includes(message.id) ? typed : fold.foldedText;
  }

  effectiveReplyUsage(message: ChatMessage): ReplyTokenUsage | null {
    return resolveEffectiveReplyUsage(message, this.replyUsageLookup);
  }

  private prefetchReplyCatalogPrices(messages: readonly ChatMessage[]): void {
    if (!this.active || !this.model.connected || this.model.demo) return;
    const missing = collectMissingReplyCatalogIds(messages, this.replyCostPrices, this.replyCostFetching, this.replyUsageLookup);
    if (missing.length > 0) void this.fetchCatalogPrices(missing);
  }

  async fetchCatalogPrices(ids: string[]): Promise<void> {
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration();
    await fetchCatalogPricesForIds(
      owner,
      ids,
      this.replyCostPrices,
      this.replyCostFetching,
      (): boolean => this.mounted && this.model === owner && owner.owns(generation, scope),
      (): void => { this.replyCostPricesRevision++; }
    );
  }

  replyUsagePillLabel(message: ChatMessage): string {
    void this.replyCostPricesRevision;
    const usage = this.effectiveReplyUsage(message);
    if (!usage) return '';
    return replyUsageFooterLabel(usage, this.isAssistantConversationRow(), tr, this.replyCostPrices, message.replyModel);
  }

  imageKey(message: ChatMessage, kind: string, source: string, index: number = 0): string {
    return conversationImageKey(message.ownerTarget, message.id, kind, source, index);
  }
  imageIndex(message: ChatMessage, kind: string, source: string, index: number = 0): number {
    return this.imageIndices.get(this.imageKey(message, kind, source, index)) ?? -1;
  }
  showsBubble(message: ChatMessage): boolean {
    if (this.bodyKind(message) !== 'text') return false;
    if (message.role === 'user' && this.quoteSplit(message).onlyQuotes) return false;
    return message.role === 'assistant' || message.text.length > 0 || this.cardReplyPlan.outboxBadgeMessageIds.has(message.id);
  }

  bodyKind(message: ChatMessage): 'receipt' | 'activity' | 'editing' | 'hidden' | 'decoded' | 'text' {
    if (message.role === 'user' && this.cardReplyReceipt(message.id)) return 'receipt';
    if (message.role === 'live_activity') return 'activity';
    if (this.revisions.editState === 'editing' && !this.viewingHistory && message.role === 'user' &&
      message.itemId && message.itemId === this.revisions.editItemId) return 'editing';
    if (hidesBotmuxSentinel(message.text, message.role, this.model.botmuxDisplayMode)) return 'hidden';
    if (this.model.botmuxDisplayMode === 'decode' && message.botmux) return 'decoded';
    if (message.taskBrief || message.id === this.issueEchoId) return 'hidden';
    const visible = message.role === 'assistant' ? this.renderedMessageText(message).trim().length > 0 :
      message.text.length > 0 || this.cardReplyPlan.outboxBadgeMessageIds.has(message.id) ||
        this.model.sideRequestFor(message)?.isSideRequest === true;
    return visible ? 'text' : 'hidden';
  }
}
