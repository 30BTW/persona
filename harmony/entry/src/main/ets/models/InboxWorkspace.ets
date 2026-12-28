import { util } from '@kit.ArkTS';
import { ClientModel } from './ClientModel';
import { InboxMailComposeSnapshot, InboxMailDraft } from './InboxMailDraft';
import { InboxDraftStore, InboxReplyChoice } from './InboxDraftStore';
import { HubRepository, segment } from './HubRepository';
import { MutationRecord } from './MutationStore';
import { ResourceRow, Wire } from './Wire';
import { HttpFailure } from '../platform/HubTransport';
import { OperationSlot } from '../core/OperationSlot';
import type { ThreadChat, ThreadMessage } from '../core/ConnectorThread';
import type {
  ExternalEntityDisplayInfo,
  ExternalEntityLike,
  InboxFallbackBanner,
  InboxSuggestionOutcome
} from '../core/TasksKernel';
import {
  formatExternalEntityDisplay,
  hasInboxCurrentSuggestion,
  isInboxRecordDone,
  parseExternalEntities,
  parseInboxSuggestionFailure,
  resolveInboxFallbackBanner,
  shouldCloseSuggestionSheet
} from '../core/TasksKernel';
import {
  buildConnectorThreadPath,
  buildConnectorThreadReplyBody,
  buildConnectorThreadReplyPath,
  CONNECTOR_THREAD_DEFAULT_LIMIT,
  formatGitHubQuoteReply,
  isGitHubThreadKind,
  mergeOlderThreadMessages,
  mergeRefreshedThreadMessages,
  parseThreadPage
} from '../core/ConnectorThread';
import type {
  InboxBulkActionKind,
  InboxBulkFilter,
  InboxBulkReply,
  InboxDocChange,
  InboxDraftResult,
  InboxDueKind,
  InboxHandoffDestination,
  InboxHandoffMachineInput,
  InboxHandoffMemoryEntry,
  InboxHandoffMemoryReadResult,
  InboxHandoffOffers,
  InboxHandoffSessionInput,
  InboxHandoffTarget,
  InboxItemTarget,
  InboxMergeReply,
  InboxSkipEntry,
  InboxMute,
  InboxParentRef,
  InboxParentUpdateResult,
  InboxPolicy,
  InboxPolicyTier,
  InboxPolicyTwin,
  InboxTodoMadeRef,
  InboxTodoReply,
  InboxTreeData,
  InboxTriageStatus
} from '../core/InboxActions';
import {
  assistantTurnReceiptPath,
  buildCreateInboxMuteBody,
  buildCreateInboxPolicyBody,
  buildInboxBulkBody,
  buildInboxDoneBatchBody,
  buildInboxHandoffQueueRequest,
  buildInboxMergeBody,
  buildInboxMergeUndoBody,
  buildInboxParentBody,
  buildInboxTodoBody,
  buildInboxTodoUndoBody,
  buildReplyDocChangesPayload,
  buildUpdateInboxPolicyBody,
  canMergeCount,
  evaluateAgentHandoffDestination,
  formatStoredHandoffTarget,
  handoffUnavailableLabelKey,
  INBOX_HANDOFF_MEMORY_KEY,
  inboxBulkBatchIds,
  inboxBulkBatches,
  inboxBulkPath,
  inboxDoneBatchPath,
  inboxDraftPath,
  inboxHandoffPagePath,
  inboxHandoffQueuePath,
  inboxHandoffReceiptMatches,
  InboxHandoffPendingRetryTracker,
  inboxHandoffSourceKey,
  inboxMergePath,
  inboxMergeUndoPath,
  inboxMutePath,
  inboxMutesPath,
  inboxParentPath,
  inboxPoliciesPath,
  inboxPolicyPath,
  inboxTodoPath,
  inboxTodoUndoPath,
  inboxTreePath,
  isAgentSessionKeyAvailable,
  isParentCycleError,
  listInboxHandoffDestinations,
  mergeInboxBulkReplies,
  orderInboxHandoffDestinations,
  parseAgentDocChanges,
  parseHandoffMemoryEntries,
  parseInboxBulkReply,
  parseInboxHandoffOffers,
  parseInboxHandoffReceipt,
  parseInboxMergeReply,
  parseInboxMute,
  parseInboxMutesList,
  parseInboxMuteOptions,
  parseInboxPoliciesList,
  parseInboxPolicy,
  parseInboxTodoReply,
  parseInboxTreeData,
  parseInboxTriageStatus,
  recallHandoffMemory,
  rememberHandoffMemory,
  resolveHandoffOwner,
  resolveRememberedHandoffTarget,
  serializeInboxHandoffQueueRequest
} from '../core/InboxActions';
import type { InboxRetryBatch, InboxRetryRowLike, InboxRetrySummary } from '../core/InboxBulkRetry';
import {
  buildInboxRetryBatches,
  INBOX_BULK_RETRY_BATCH_SIZE,
  inboxRetryRequestManagerHeaders,
  isInboxItemRetryable,
  summarizeInboxBulkRetry
} from '../core/InboxBulkRetry';
import type {
  InboxFiledItemLike,
  InboxFolderCountSummary,
  InboxFolderEntry,
  InboxFolderMoveMode,
  InboxFolderTreeNode
} from '../core/InboxFolders';
import {
  buildInboxFoldersConfigPayload,
  buildInboxFolderTree,
  countUnfiledInboxItems,
  flattenInboxFolderTree,
  inboxFoldersPath,
  inboxItemFolderPath,
  itemFolderPath,
  knownInboxFolderPaths,
  matchesInboxFolderFilter,
  normalizeInboxFolderPath,
  parseInboxFoldersState
} from '../core/InboxFolders';
import type {
  OutboundMention,
  OutboundSendersSnapshot,
  OutboundSenderState,
  RawMentionInput
} from '../core/OutboundSenders';
import {
  buildInboxSendersPath,
  buildMessagingOutboundBody,
  buildMessagingOutboundPath,
  buildMessagingSendersPath,
  EMPTY_SENDERS_SNAPSHOT,
  extractDeliveredState,
  isAlternateMessagingSender,
  isDeliveredUnknown,
  isEligibleInboxSenderDetail,
  isEligibleSenderSource,
  OutboundSendersCache,
  parseOutboundMentions,
  pickAvailableSenderKey,
  resolveOutboundSenderState,
  sanitizeOutboundMentions,
  shouldInvalidateInboxSenders,
  shouldInvalidateMessagingSenders
} from '../core/OutboundSenders';
import type {
  TasksKernelCapabilityInput,
  TasksKernelConnectorThreadState,
  TasksKernelInboxFollow,
  TasksKernelInboxFollowTarget,
  TasksKernelInboxNowState,
  TasksKernelLinkedTask,
  TasksKernelManagerEntry,
  TasksKernelSessionTarget
} from '../core/TasksKernel';
import {
  canGovernInboxTaskLinks,
  isSuggestedLinkedTask,
  normalizeConnectorThreadState,
  normalizeInboxNowState,
  parseInboxFollow,
  parseInboxLinkedTasks,
  primaryConfirmedLinkedTask,
  resolveInboxFollowTarget
} from '../core/TasksKernel';
import type { InboxHttpErrorInput, InboxSourceOption } from '../core/InboxMessageHelpers';
import {
  addressLabel,
  buildHandoffMachineInput,
  buildHandoffSessionInput,
  buildInboxDraftStorageKey,
  buildInboxMessagePagePath,
  buildInboxReplyDraftPayload,
  buildMessageMediaPath,
  buildReferenceDetailPayload,
  buildTasksKernelRosterEntry,
  collectInboxLabelChoicesFromData,
  computeInboxReadFlushPlan,
  decodeInboxMailFields,
  decodeInboxMessageFields,
  extractAttachmentMime,
  genericConversationFromData,
  htmlToText,
  INBOX_MAX_IMAGE_UPLOAD_BYTES,
  INBOX_MAX_MAIL_ATTACHMENT_BYTES,
  INBOX_NOISE_REVIEW_WINDOW_MS,
  INBOX_SOURCE_LABEL_PREFIX,
  INBOX_SOURCE_LABELS_FEATURE,
  INBOX_TIERS,
  inboxDisplaySourceLabel,
  inboxJsonNull,
  inboxLineKeyFromData,
  inboxQuestionPreview,
  inboxRowMatchesFilters,
  inboxRowSourceLabel,
  inboxSourceGroupFromData,
  inboxSourceGroupOrder,
  inboxSourceLabelFilter,
  inboxTier,
  inboxTierLabel,
  inboxTimeGroupFromData,
  inboxTimeOrder,
  isDataDone,
  isDataWaiting,
  isFoldedNoiseInReviewWindow,
  isMeaningfulInboxTimestamp,
  isTodoReferenceKind,
  isValidAttachmentDraft,
  itemSourceFromData,
  managerQuery,
  messagingSource,
  numberArray,
  parseAddressField,
  parseFilterAccountAddresses,
  parseInboxSourceOptions,
  resolveInboxAccountName,
  resolveInboxErrorCode,
  resolveInboxMailRecipient,
  resolveInboxReplyAccountLabel,
  resolveInboxReplyRecipient,
  resolveInboxSourceName,
  resolveInboxTaskLinkErrorMessage,
  targetRevisionFromData,
  validEmail,
  wireMentionsPayload
} from '../core/InboxMessageHelpers';

export type { InboxSourceOption };
export {
  addressLabel,
  htmlToText,
  INBOX_NOISE_REVIEW_WINDOW_MS,
  INBOX_SOURCE_LABEL_PREFIX,
  INBOX_SOURCE_LABELS_FEATURE,
  inboxDisplaySourceLabel,
  inboxRowSourceLabel,
  inboxSourceLabelFilter,
  inboxTier,
  inboxTierLabel,
  isFoldedNoiseInReviewWindow,
  isMeaningfulInboxTimestamp,
  parseInboxSourceOptions
};

// A proposal belongs to the editor snapshot that requested it. Only the explicit
// accept action may transfer its text, mentions and document edits into the draft.
export interface InboxReplyPreview extends InboxDraftResult {
  readonly mentions: OutboundMention[];
  readonly current: () => boolean;
}

type InboxActionFeedback = 'inbox' | 'policies' | 'mutes';

interface ActiveSenderTarget {
  readonly kind: 'inbox' | 'messaging';
  readonly key: string;
  readonly path: string;
  readonly prefix: string;
}

function toHttpErrorInput(error: Error): InboxHttpErrorInput {
  if (error instanceof HttpFailure) {
    return {
      isHttpFailure: true,
      status: error.status,
      code: error.code,
      rawBody: error.rawBody,
      message: error.message,
      userMessage: error.userMessage,
      resultPending: error.resultPending,
      resultUnknown: error.resultUnknown
    };
  }
  return {
    isHttpFailure: false,
    status: 0,
    code: '',
    rawBody: '',
    message: error.message || '',
    userMessage: '',
    resultPending: false,
    resultUnknown: false
  };
}

interface OwnerSnapshot {
  client: ClientModel;
  repo: HubRepository;
  generation: number;
  scope: string;
  pageRevision: number;
  detailRequest?: number;
  detailEntry?: ResourceRow;
  rowKey: string;
  managerId: string;
  groupId: string;
}

export class InboxMessage {
  readonly viewport: number;
  id: string = '';
  position: string = '';
  sender: string = '';
  mine: boolean = false;
  text: string = '';
  state: string = '';
  privateMessage: boolean = false;
  raw: string = '{}';
  constructor(data: Record<string, Object> = {}, viewport: number = 0) {
    this.viewport = viewport;
    const decoded = decodeInboxMessageFields(data);
    this.id = decoded.id;
    this.position = decoded.position;
    this.sender = decoded.sender;
    this.mine = decoded.mine;
    this.text = decoded.text;
    this.state = decoded.state;
    this.privateMessage = decoded.privateMessage;
    this.raw = JSON.stringify(data);
  }
  data(): Record<string, Object> { return Wire.parse(this.raw); }
}

export class InboxMailMessage {
  accountId: string = '';
  mailbox: string = 'INBOX';
  uid: number = 0;
  messageId: string = '';
  subject: string = '';
  from: string = '';
  to: string = '';
  date: string = '';
  text: string = '';
  html: string = '';
  attachments: Record<string, Object>[] = [];
  raw: string = '{}';
  constructor(data: Record<string, Object> = {}) {
    const decoded = decodeInboxMailFields(data);
    this.accountId = decoded.accountId; this.mailbox = decoded.mailbox;
    this.uid = decoded.uid; this.messageId = decoded.messageId; this.subject = decoded.subject;
    this.from = decoded.from; this.to = decoded.to;
    this.date = decoded.date; this.text = decoded.text; this.html = decoded.html;
    this.attachments = decoded.attachments; this.raw = JSON.stringify(data);
  }
  data(): Record<string, Object> { return Wire.parse(this.raw); }
  bodyText(): string { return this.text || htmlToText(this.html); }
}

export class InboxAttachmentDraft {
  name: string = '';
  mime: string = 'application/octet-stream';
  kind: string = 'file';
  size: number = 0;
  data: ArrayBuffer = new ArrayBuffer(0);
  constructor(name: string, mime: string, kind: string, data: ArrayBuffer) {
    this.name = name; this.mime = mime; this.kind = kind; this.size = data.byteLength; this.data = data;
  }
}

export interface InboxAttachmentContent {
  data: ArrayBuffer;
  name: string;
  mime: string;
}

function done(row: ResourceRow): boolean { return isDataDone(row.readData()); }
function isTodoReference(row: ResourceRow): boolean { return isTodoReferenceKind(row.kind); }
function targetRevision(row: ResourceRow, detail: Record<string, Object>): string {
  return targetRevisionFromData({ manager: row.manager, kind: row.kind, session: row.session, data: row.data() }, detail);
}
function genericConversation(detail: Record<string, Object>, row: ResourceRow): Record<string, Object> {
  return genericConversationFromData(detail, row.data());
}
function itemSource(row: ResourceRow, detail: Record<string, Object> = row.readData()): string {
  return itemSourceFromData(row.readData(), detail);
}

export function collectInboxLabelChoices(
  rows: readonly ResourceRow[],
  options: readonly InboxSourceOption[]
): Map<string, string> {
  return collectInboxLabelChoicesFromData(rows.map((row: ResourceRow) => row.readData()), options);
}

function updateResourceList(rows: ResourceRow[], updated: ResourceRow): ResourceRow[] {
  const index = rows.findIndex((item: ResourceRow) => item.key() === updated.key());
  if (index < 0) return rows;
  const next = rows.slice(); next[index] = updated; return next;
}

// A receipt updates existing rows only. Scan each projection once and keep
// all unaffected row references, including the entire list on a no-op.
function patchInboxRecords(rows: ResourceRow[], updates: Map<string, ResourceRow>): ResourceRow[] {
  let next = rows;
  for (let i = 0; i < rows.length; i++) {
    const replacement = updates.get(rows[i].key());
    if (!replacement || rows[i].matches(replacement)) continue;
    if (next === rows) next = rows.slice();
    next[i] = replacement;
  }
  return next;
}

function handoffConversation(session: Record<string, Object>, managerId: string): ResourceRow | undefined {
  const machine = Wire.text(session, 'machine_id'), id = Wire.text(session, 'session_id');
  if (!machine.trim() || !id.trim()) return undefined;
  const row = new ResourceRow(id, '', 'conversation');
  row.manager = managerId; row.machine = machine; row.session = id;
  row.raw = JSON.stringify(Wire.payload(['id', 'machine_id', 'session_id', 'manager'], [id, machine, id, managerId]));
  return row;
}

export function inboxLineKey(row: ResourceRow): string {
  if (row.kind !== 'session') return row.key();
  return inboxLineKeyFromData(row.kind, row.key(), row.readData());
}

function inboxSourceGroup(row: ResourceRow): string {
  if (row.kind === 'session') return 'agents';
  return inboxSourceGroupFromData(row.kind, row.readData());
}

function inboxTimeGroup(row: ResourceRow, now: Date): string {
  if (row.kind === 'session') return 'agents';
  return inboxTimeGroupFromData(row.kind, row.readData(), now);
}

export class InboxListSection {
  key:string;
  rows:ResourceRow[] = [];
  groups:InboxListSection[] = [];
  constructor(key:string) { this.key=key; }
}

export class InboxQuickFilter {
  key:string;
  count:number;
  constructor(key:string,count:number) { this.key=key; this.count=count; }
}

export class InboxListView {
  choices:InboxQuickFilter[] = [];
  sections:InboxListSection[] = [];
}

// Selection is a snapshot of the rows the user picked, not a lookup in a
// potentially newer list. Each new pick also has an independent object identity.
class InboxPicks {
  readonly scope: string;
  readonly ids: string[];
  readonly keys: string[] = [];
  readonly keySet: Set<string> = new Set();
  readonly targets: InboxItemTarget[];
  readonly byId: Map<string, InboxItemTarget> = new Map();
  readonly byKey: Map<string, InboxItemTarget> = new Map();
  readonly rows: Map<string, ResourceRow> = new Map();
  readonly rowsByKey: Map<string, ResourceRow> = new Map();

  constructor(scope: string = '', targets: InboxItemTarget[] = [], snapshots?: Map<string, ResourceRow>) {
    this.scope = scope;
    this.targets = targets;
    this.ids = targets.map((target: InboxItemTarget): string => target.id);
    for (const target of targets) {
      this.byId.set(target.id, target);
      const row = snapshots?.get(target.id);
      if (row) {
        const key = row.key();
        this.rows.set(target.id, row);
        this.rowsByKey.set(key, row);
        this.byKey.set(key, target);
        this.keys.push(key);
        this.keySet.add(key);
      }
    }
  }
}

// A list read can supersede another list read without superseding metadata.
// Each independently throttled projection owns its request and successful age.
class InboxRefreshWindow {
  private readonly interval: number;
  private sequence: number = 0;
  private running: boolean = false;
  private stale: boolean = false;
  private refreshed: number = 0;

  constructor(interval: number) { this.interval = interval; }
  invalidate(): void { this.sequence++; this.running = false; this.refreshed = 0; }
  retry(): void { this.stale = true; }

  async run(force: boolean, valid: () => boolean, load: (current: () => boolean) => Promise<void>): Promise<void> {
    if (!force && (this.running || this.refreshed > 0 && Date.now() - this.refreshed < this.interval)) return;
    const request = ++this.sequence;
    const current = (): boolean => request === this.sequence && valid();
    this.running = true;
    this.stale = false;
    this.refreshed = 0;
    try {
      await load(current);
      if (current() && !this.stale) this.refreshed = Date.now();
    } finally {
      if (request === this.sequence) this.running = false;
    }
  }
}

@ObservedV2
export class InboxWorkspace {
  @Trace items: ResourceRow[] = [];
  @Trace selected: ResourceRow = new ResourceRow();
  @Trace detail: Record<string, Object> = {};
  @Trace kbChat: Record<string, Object> = {};
  @Trace sourceFilter: string = 'all';
  @Trace sourceLabelOptions: InboxSourceOption[] = [];
  @Trace accountFilter: string = 'all';
  @Trace kindFilter:string = '';
  @Trace folderFilter: string = '';
  @Trace foldersEnabled: boolean = false;
  @Trace folderRules: string = '';
  @Trace folders: InboxFolderEntry[] = [];
  @Trace foldersSupported: boolean = false;
  @Trace foldersBusy: boolean = false;
  @Trace foldersError: string = '';
  @Trace filterAddresses:Record<string,string> = {};
  @Trace statusFilter: string = 'action';
  private beforeSearch: string = '';
  @Trace doneItems: ResourceRow[] = [];
  @Trace waitingAgents:ResourceRow[] = [];
  @Trace haveDoneDays: boolean = false;
  @Trace historyBusy: boolean = false;
  @Trace historyEnded: boolean = false;
  private historyBefore: string = '';
  private historyBeforeID: string = '';
  private readonly historySlot: OperationSlot = new OperationSlot((busy: boolean): void => { this.historyBusy = busy; });
  @Trace search: string = '';
  @Trace loading: boolean = false;
  @Trace detailLoading: boolean = false;
  @Trace feedLoading: boolean = false;
  @Trace error: string = '';
  @Trace errorSource: 'main' | 'done' | '' = '';
  @Trace writeState: string = '';
  private writeOutbound: boolean = false;
  @Trace replyDraft: string = '';
  @Trace replyTargetChanged: boolean = false;
  @Trace draftLoading: boolean = false;
  @Trace draftReady: boolean = false;
  @Trace threadReplyTo: string = '';
  @Trace threadReply: boolean = false;
  @Trace feedMessages: InboxMessage[] = [];
  @Trace isTopicList: boolean = false;
  @Trace feedHasOlder: boolean = false;
  @Trace feedBefore: string = '';
  @Trace threadRoot: string = '';
  @Trace mailMessages: InboxMailMessage[] = [];
  @Trace mailReadUids: number[] = [];
  @Trace mailAccounts: Record<string, Object>[] = [];
  @Trace mailComposeOpen: boolean = false;
  @Trace private mailEditor: InboxMailDraft | undefined = undefined;
  @Trace private mailAccountsLoading: boolean = false;
  @Trace private mailError: string = '';
  private mailSession: number = 0;
  private mailOwner: OwnerSnapshot | undefined = undefined;
  private detachedMailWrites: Promise<void> = Promise.resolve();
  get mailComposeBusy(): boolean {
    const editor = this.mailEditor;
    return this.mailAccountsLoading || !!editor && (editor.busy || !editor.ready && !editor.error);
  }
  get mailComposeReady(): boolean { return !!this.mailEditor?.ready; }
  get mailComposeBlocked(): boolean { return !!this.mailEditor?.blocked(); }
  get mailComposeState(): string { return this.mailEditor?.state || 'draft'; }
  get mailComposeAccount(): string { return this.mailEditor?.accountId || ''; }
  get mailComposeTo(): string { return this.mailEditor?.to || ''; }
  get mailComposeCc(): string { return this.mailEditor?.cc || ''; }
  get mailComposeBcc(): string { return this.mailEditor?.bcc || ''; }
  get mailComposeSubject(): string { return this.mailEditor?.subject || ''; }
  get mailComposeText(): string { return this.mailEditor?.text || ''; }
  get mailComposeError(): string { return this.mailEditor?.error || this.mailError; }
  @Trace mailTranslation: Record<string, Object> = {};
  @Trace translatedMailUid: number = 0;
  @Trace translationError: string = '';
  @Trace translationBusy: boolean = false;
  @Trace translationTarget: string = 'zh-Hans';
  @Trace showOriginal: boolean = true;
  @Trace quickReactions: string[] = [];
  @Trace attachment: InboxAttachmentDraft | undefined;
  @Trace attachmentBusy: boolean = false;
  @Trace handoffDraft: string = '';
  @Trace handoffBusy: boolean = false;
  @Trace handoffChats: InboxHandoffDestination[] = [];
  @Trace handoffUnavailableChats: InboxHandoffDestination[] = [];
  @Trace handoffAgents: InboxHandoffDestination[] = [];
  @Trace handoffDestination: InboxHandoffTarget | null = { kind: 'main', machine_id: '', session_id: '', title: '' };
  @Trace handoffDestinationTab: 'chats' | 'agents' = 'chats';
  @Trace handoffMoreOpen: boolean = false;
  @Trace handoffSearchQuery: string = '';
  @Trace handoffMarkDone: boolean = false;
  @Trace handoffDestinationsLoading: boolean = false;
  @Trace handoffDestinationsError: string = '';
  @Trace handoffRestoreNotice: string = '';
  @Trace handoffRequiresChoice: boolean = false;
  @Trace handoffLastTime: boolean = false;
  @Trace retryBusy: boolean = false;
  @Trace retryError: string = '';
  @Trace retryNotice: string = '';
  @Trace suggestionBusy: boolean = false;
  @Trace suggestionError: string = '';
  @Trace suggestionNotice: string = '';
  @Trace detailExternalEntities: ExternalEntityLike[] = [];
  @Trace referenceMode: boolean = false;
  @Trace referenceThreadId: string = '';
  @Trace referenceThreadTitle: string = '';
  @Trace connectorThreadChat: ThreadChat | undefined = undefined;
  @Trace connectorThreadMessages: ThreadMessage[] = [];
  @Trace connectorThreadBefore: string = '';
  @Trace connectorThreadLoaded: boolean = false;
  @Trace connectorThreadLoading: boolean = false;
  @Trace connectorThreadLoadingOlder: boolean = false;
  @Trace connectorThreadSending: boolean = false;
  @Trace connectorThreadError: string = '';
  @Trace connectorThreadUnavailable: boolean = false;
  @Trace triageStatus: InboxTriageStatus | null = null;
  @Trace selecting: boolean = false;
  @Trace private picks: InboxPicks = new InboxPicks();
  private pickRevisionCounter: number = 0;
  private liveRowIndexItems: readonly ResourceRow[] | undefined = undefined;
  private liveRowsByKey: Map<string, ResourceRow> = new Map();
  private retryableLiveKeys: Set<string> = new Set();
  get selectedIds(): string[] { return this.picks.ids; }
  set selectedIds(ids: string[]) { this.selectAllIds(ids); }
  get pickRevision(): number { return this.pickRevisionCounter; }
  @Trace actionBusy: boolean = false;
  @Trace retryingFailed: boolean = false;
  @Trace listLoaded: boolean = false;
  @Trace policies: InboxPolicy[] = [];
  @Trace policiesLoading: boolean = false;
  @Trace policiesError: string = '';
  @Trace mutes: InboxMute[] = [];
  @Trace mutesLoading: boolean = false;
  @Trace mutesError: string = '';
  @Trace itemTree: InboxTreeData | null = null;
  @Trace itemTreeLoading: boolean = false;
  @Trace itemTreeError: string = '';
  private readonly actionSlot: OperationSlot = new OperationSlot((busy: boolean): void => { this.actionBusy = busy; });
  private readonly policiesSlot: OperationSlot = new OperationSlot((busy: boolean): void => { this.policiesLoading = busy; });
  private readonly mutesSlot: OperationSlot = new OperationSlot((busy: boolean): void => { this.mutesLoading = busy; });
  private readonly treeSlot: OperationSlot = new OperationSlot((busy: boolean): void => { this.itemTreeLoading = busy; });
  @Trace pendingReplyChanges: InboxDocChange[] = [];
  @Trace listAsOf: string = '';
  @Trace lastBulkUndoIds: string[] = [];
  @Trace lastMergeUndoId: string = '';
  @Trace lastTodoUndoItems: InboxTodoMadeRef[] = [];
  @Trace outboundSenders: OutboundSendersSnapshot = EMPTY_SENDERS_SNAPSHOT;
  @Trace outboundSendersLoading: boolean = false;
  @Trace outboundSendersFailed: boolean = false;
  @Trace outboundSendersResolved: boolean = false;
  @Trace outboundSendersKey: string = '';
  @Trace outboundSenderChoice: string = '';
  @Trace replyMentions: OutboundMention[] = [];
  @Trace connectorThreadWriteState: string = '';
  @Trace connectorThreadReplyTo: string = '';
  @Trace connectorThreadOpen: boolean = false;
  @Trace detailLinkedTasks: TasksKernelLinkedTask[] = [];
  @Trace detailFollow: TasksKernelInboxFollow | undefined = undefined;
  @Trace detailNowState: TasksKernelInboxNowState = '';
  @Trace detailConnectorThreadState: TasksKernelConnectorThreadState = '';
  @Trace taskLinkActionBusy: boolean = false;
  @Trace taskLinkActionTaskId: string = '';
  @Trace taskLinkActionKind: string = '';
  @Trace taskLinkError: string = '';
  @Trace taskLinkBusyRevision: number = 0;
  @Trace private uncertainRevision: number = 0;

  private client: ClientModel | undefined;
  private boundRepo: HubRepository | undefined;
  private active: boolean = false;
  private revision: number = 0;
  private selectedKey: string = '';
  private pendingRow: ResourceRow | undefined;
  private detailTargetRevision: string = '';
  private sourceDefinitions: Record<string, Object>[] = [];
  private sourceCapabilities: string[] = [];
  private sourceStatus: Record<string, Object> = {};
  private sourceMe: Record<string, Object> = {};
  private visibleReadTarget: string = '';
  private visibleReadOwner: OwnerSnapshot | undefined;
  private visibleReadIds: string[] = [];
  private visibleReadPositions: Record<string, string> = {};
  private visibleReadBadges: Record<string, number> = {};
  private readTimer: number = -1;
  private messageViewport: number = 0;
  private messagePageRequest: number = 0;
  private threadScope: string = '';
  private detailRequest: number = 0;
  private draftRestoreRequest: number = 0;
  private listRequest: number = 0;
  private activeListReads: Map<HubRepository, Map<string, number>> = new Map();
  private readonly listMetadata: InboxRefreshWindow = new InboxRefreshWindow(30000);
  private readonly messagingMetadata: InboxRefreshWindow = new InboxRefreshWindow(30000);
  private readonly waitingMetadata: InboxRefreshWindow = new InboxRefreshWindow(10000);
  private forceListMetadata: boolean = true;
  private lastMetaOwnerKey: string = '';
  private draftWrite: Promise<void> = Promise.resolve();
  private replyStore: InboxDraftStore | undefined = undefined;
  private replyRevision: number = 0;
  private replyEditorId: string = '';
  private replyChangesTarget: string = '';
  private stopReplyListener: (() => void) | undefined;
  @Trace private replySending: boolean = false;
  private replyReload: Promise<void> = Promise.resolve();
  @Trace replyDraftChoices: InboxReplyChoice[] = [];
  @Trace choosingReplyDraft: boolean = false;
  private openSeq: number = 0;
  private generatedDraftSeq: number = 0;
  private draftCommitSeq: number = 0;
  private get composeWrite(): Promise<void> {
    const editor = this.mailEditor;
    return editor ? Promise.all([this.detachedMailWrites, editor.flushed()]).then((): void => {}) : this.detachedMailWrites;
  }
  private currentSource: string = '';
  private currentConversation: string = '';
  private currentAccount: string = '';
  private currentAccountName: string = '';
  private currentIsGeneric: boolean = false;
  private currentThreadRootMessage: string = '';
  private currentThreadCanReply: boolean = false;
  private referenceThreadLoaded: boolean = false;
  private connectorThreadSeq: number = 0;
  private connectorThreadSendSeq: number = 0;
  private connectorThreadActiveKey: string = '';
  private sendersCache: OutboundSendersCache;
  private sendersSeq: number = 0;
  private sendersCacheScope: string = '';
  private uncertainClientIds: Map<string, string> = new Map();
  private taskLinkInFlight: Set<string> = new Set();
  private handoffDestinationsSeq: number = 0;
  private handoffOffers: InboxHandoffOffers | undefined = undefined;
  private handoffRetryTracker: InboxHandoffPendingRetryTracker = new InboxHandoffPendingRetryTracker();

  constructor(now: () => number = (): number => Date.now()) {
    this.sendersCache = new OutboundSendersCache(now);
  }

  private retireInboxOperations(): void {
    this.historySlot.invalidate();
    this.actionSlot.invalidate();
    this.retryingFailed = false;
    this.policiesSlot.invalidate();
    this.mutesSlot.invalidate();
    this.treeSlot.invalidate();
  }

  setSourceFilter(value: string, forceReset: boolean = false): void {
    const next = (value || '').trim() || 'all';
    if (!forceReset && this.sourceFilter === next) return;
    this.sourceFilter = next;
    this.historySlot.invalidate();
    this.historyEnded = false;
    this.historyBefore = '';
    this.historyBeforeID = '';
    this.doneItems = [];
    if (this.errorSource === 'done') {
      this.error = '';
      this.errorSource = '';
    }
  }

  private matchesRowFilters(row: ResourceRow, query: string, mentionLabel: string, nowMs: number): boolean {
    const data = row.readData();
    return inboxRowMatchesFilters({
      rowTitle: row.title,
      rowDetail: row.detail,
      rowData: data,
      kindFilter: this.kindFilter,
      folderFilter: this.folderFilter,
      matchesFolder: this.folderFilter ? matchesInboxFolderFilter(itemFolderPath(data), this.folderFilter) : true,
      sourceFilter: this.sourceFilter,
      accountFilter: this.accountFilter,
      query,
      mentionLabel,
      nowMs
    });
  }

  isLocalInboxRow(row: ResourceRow): boolean {
    if (row.kind !== 'inbox' || !row.id) return false;
    const profile = this.client?.profile;
    if (!profile) return true;
    return (!row.manager || row.manager === profile.manager) && (!row.group || row.group === profile.id);
  }

  isLocalInboxItem(item: Record<string, Object>): boolean {
    const profile = this.client?.profile;
    if (!profile) return true;
    const manager = Wire.text(item, 'manager') || Wire.text(item, 'manager_id');
    const group = Wire.text(item, 'group');
    return (!manager || manager === profile.manager) && (!group || group === profile.id);
  }

  clearableTargetsForTier(tier: string, mentionLabel: string = '', now: Date = new Date(),
    presented?: readonly ResourceRow[]): InboxItemTarget[] {
    const query = this.search.trim().toLocaleLowerCase();
    const nowMs = now.getTime();
    const out: InboxItemTarget[] = [];
    const seen = new Set<string>();
    const source = presented !== undefined ? presented : this.items;
    for (const row of source) {
      if (row.kind !== 'inbox' || done(row) || seen.has(row.id)) continue;
      // /bulk is manager-scoped. The same item ID can appear in another
      // manager's projection and must not supply the local target's version.
      if (!this.isLocalInboxRow(row)) continue;
      if (inboxTier(row.readData()) !== tier) continue;
      if (presented === undefined && !this.matchesRowFilters(row, query, mentionLabel, nowMs)) continue;
      seen.add(row.id);
      out.push(this.itemTargetFor(row));
    }
    return out;
  }

  setSearch(value:string):void {
    const previous = !!this.search.trim(), next = !!value.trim();
    if (!previous && next) { this.beforeSearch = this.statusFilter; this.statusFilter = 'all'; }
    if (previous && !next) { this.statusFilter = this.beforeSearch || 'action'; this.beforeSearch = ''; }
    this.search = value;
  }

  listView(mentionLabel:string='', requestLabel:(row:ResourceRow)=>string=() => '', byTime:boolean=false, now:Date=new Date()):InboxListView {
    const buckets = new Map<string,InboxListSection>(), seen = new Set<string>(), query = this.search.trim().toLocaleLowerCase();
    for (const key of INBOX_TIERS) buckets.set(key,new InboxListSection(key));
    if (this.sourceFilter === 'all' && this.accountFilter === 'all' && !this.folderFilter && (!this.kindFilter || this.kindFilter==='agent')) {
      for (const session of this.waitingAgents) {
        if (!query || [session.title,session.detail,requestLabel(session)].join(' ').toLocaleLowerCase().includes(query)) buckets.get('action')!.rows.push(session);
      }
    }
    const nowMs = now.getTime();
    for (const row of this.items.concat(this.doneItems)) {
      const identity = row.key();
      if (seen.has(identity)) continue;
      seen.add(identity);
      if (!this.matchesRowFilters(row, query, mentionLabel, nowMs)) continue;
      buckets.get(inboxTier(row.readData()))!.rows.push(row);
    }
    const result = new InboxListView();
    const chosen = this.statusFilter;
    for (const key of INBOX_TIERS) {
      const section = buckets.get(key)!;
      if (key === 'action' || section.rows.length || chosen === key ||
        key === 'done' && this.haveDoneDays && !query && !this.kindFilter && this.sourceFilter === 'all' && this.accountFilter === 'all') {
        result.choices.push(new InboxQuickFilter(key,section.rows.length));
      }
      if (chosen === 'all' || chosen === key || chosen === 'open' && key !== 'done') {
        if (key === 'done') section.rows.sort((a:ResourceRow,b:ResourceRow) => Wire.text(b.readData(),'done_at').localeCompare(Wire.text(a.readData(),'done_at')));
        if (section.rows.length) {
          if (key!=='working' && key!=='done') {
            const groups = new Map<string,InboxListSection>();
            for (const row of section.rows) {
              const groupKey = byTime ? inboxTimeGroup(row, now) : inboxSourceGroup(row);
              let group = groups.get(groupKey);
              if (!group) { group = new InboxListSection(groupKey); groups.set(groupKey, group); }
              group.rows.push(row);
            }
            if (groups.size > 1) section.groups = Array.from(groups.values()).sort((a:InboxListSection,b:InboxListSection) =>
              byTime ? inboxTimeOrder(a.key) - inboxTimeOrder(b.key) || b.key.localeCompare(a.key) :
                inboxSourceGroupOrder(a.key) - inboxSourceGroupOrder(b.key));
          }
          result.sections.push(section);
        }
      }
    }
    result.choices.push(new InboxQuickFilter('all',0));
    return result;
  }
  get filteredItems():ResourceRow[] {
    // Legacy callers may explicitly request every open row in the Hub's list order.
    if (this.statusFilter === 'open') {
      const keys = new Set<string>(this.listView().sections.flatMap((s:InboxListSection) => s.rows.map((r:ResourceRow) => r.key())));
      return this.items.filter((r:ResourceRow) => keys.has(r.key()));
    }
    return this.listView().sections.flatMap((section:InboxListSection) => section.rows);
  }

  private historyRow(data:Record<string,Object>,owner:OwnerSnapshot):ResourceRow | undefined {
    const id = Wire.text(data,'id');
    if (!id || !Wire.text(data,'done_at')) return undefined;
    const row=ResourceRow.from(data,'inbox'); if (!row.manager) row.manager = owner.managerId; return row;
  }
  async loadOlderDone():Promise<void> {
    if (this.historySlot.busy || this.historyEnded || this.referenceMode) return;
    let owner:OwnerSnapshot;
    try { owner = this.captureScope(); } catch (error) {
      this.error = this.errorCode(error as Error);
      this.errorSource = 'done';
      return;
    }
    const query = Wire.payload(['sources','limit'],['all','100']);
    const selectedLabel = inboxSourceLabelFilter(this.sourceFilter);
    if (selectedLabel) query['source_label'] = selectedLabel;
    else if (this.sourceFilter !== 'all' && this.sourceFilter !== 'connector') query['source'] = this.sourceFilter;
    if (this.historyBefore && this.historyBeforeID) { query['before']=this.historyBefore; query['before_id']=this.historyBeforeID; }
    const ticket = this.historySlot.begin();
    const admit = (): boolean => this.historySlot.owns(ticket) && this.owns(owner, false);
    this.error = '';
    this.errorSource = '';
    try {
      const result = await owner.repo.call('/api/v1/inbox/done' + managerQuery(owner.managerId,query));
      if (!admit()) return;
      const next = this.doneItems.slice(), known = new Set<string>(next.map((r:ResourceRow) => r.key()));
      for (const item of Wire.rows(result,'items')) {
        const row = this.historyRow(item,owner);
        if (row && !known.has(row.key())) { known.add(row.key()); next.push(row); }
      }
      const cursor = Wire.object(result,'next'), before = Wire.text(cursor,'before'), id=Wire.text(cursor,'before_id');
      this.historyEnded = !before || !id || before === this.historyBefore && id === this.historyBeforeID;
      this.historyBefore=before; this.historyBeforeID=id; this.doneItems=next;
    } catch (error) {
      if (admit()) {
        if (error instanceof HttpFailure && [404,501].includes(error.status)) this.historyEnded=true;
        else {
          this.error = this.errorCode(error as Error);
          this.errorSource = 'done';
        }
      }
    } finally { this.historySlot.finish(ticket); }
  }
  private async readWaitingAgents(owner:OwnerSnapshot,current:() => boolean):Promise<void> {
    if (!owner.client.sessions?.length) { if (current()) this.waitingAgents=[]; return; }
    try {
      const requests=await owner.repo.decisions();
      if (!current()) return;
      const found:ResourceRow[] = [], ids=new Set<string>();
      for (const item of requests) {
        const nested=Wire.object(item,'interaction'), id=Wire.text(item,'id') || Wire.text(nested,'id');
        const machine=Wire.text(item,'machine_id') || Wire.text(nested,'machine_id'), session=Wire.text(item,'session_id') || Wire.text(nested,'session_id');
        const manager=Wire.text(item,'manager') || Wire.text(item,'manager_id') || Wire.text(nested,'manager') || owner.managerId;
        const identity=JSON.stringify([manager,machine,session,id]);
        if (!id || !session || !machine || ids.has(identity) || manager !== owner.managerId || Wire.bool(item,'muted') || Wire.bool(nested,'muted')) continue;
        const origin=owner.client.sessions.find((row:ResourceRow) => row.machine === machine && (row.session || row.id) === session &&
          (!row.group || row.group === owner.groupId) && (!row.manager || row.manager === manager));
        if (!origin || Wire.bool(origin.data(),'muted')) continue;
        ids.add(identity);
        const request=Object.keys(nested).length ? nested : item, body=origin.data();
        body['inbox_interaction']=id;
        body['inbox_request_kind']=Wire.text(request,'kind');
        body['inbox_request_tool']=Wire.text(request,'tool_name');
        body['inbox_asked_at']=Wire.text(request,'created_at') || Wire.text(item,'created_at');
        const target=ResourceRow.from(body,'session'); target.group=owner.groupId; target.manager=manager;
        target.title=Wire.text(request,'session_title') || Wire.text(item,'session_title') || origin.title;
        target.detail=inboxQuestionPreview(request);
        found.push(target);
      }
      this.waitingAgents=found.sort((a:ResourceRow,b:ResourceRow) =>
        (Date.parse(Wire.text(a.readData(),'inbox_asked_at')) || 0)-(Date.parse(Wire.text(b.readData(),'inbox_asked_at')) || 0));
    } catch (_) { if (current()) { this.waitingAgents=[]; this.waitingMetadata.retry(); } }
  }
  private async readDoneDays(owner:OwnerSnapshot,current:() => boolean):Promise<void> {
    try {
      const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
      const result = await owner.repo.call('/api/v1/inbox/done/days' + managerQuery(owner.managerId,Wire.payload(['sources','tz'],['all',zone])));
      if (current()) this.haveDoneDays=Wire.rows(result,'days').some((day:Record<string,Object>) =>
        /^\d{4}-\d{2}-\d{2}$/.test(Wire.text(day,'day')) && Wire.number(day,'count')>0);
    } catch (error) {
      // Older Hubs list recent completed items in the main response.
      if (current() && !(error instanceof HttpFailure && [404, 405, 501].includes(error.status))) this.listMetadata.retry();
    }
  }

  labelChoices(): Map<string, string> {
    return collectInboxLabelChoices(this.items, this.sourceLabelOptions);
  }
  get labelFilterOptions(): string[] {
    const out: string[] = [];
    this.labelChoices().forEach((_name: string, slug: string) => {
      out.push(INBOX_SOURCE_LABEL_PREFIX + slug);
    });
    return out;
  }
  labelDisplayName(slug: string): string {
    if (!slug) return '';
    return this.labelChoices().get(slug) || slug;
  }
  private async readInboxSources(owner: OwnerSnapshot, current: () => boolean): Promise<void> {
    if (!owner.client || !Array.isArray(owner.client.features) || !owner.client.features.includes(INBOX_SOURCE_LABELS_FEATURE)) {
      if (current()) this.sourceLabelOptions = [];
      return;
    }
    try {
      const result = await owner.repo.call('/api/v1/inbox/sources' + managerQuery(owner.managerId));
      if (!current()) return;
      this.sourceLabelOptions = parseInboxSourceOptions(result);
    } catch (error) {
      // Older or offline managers still retain source_label choices from listed items.
      if (current() && !(error instanceof HttpFailure && [404, 405, 501].includes(error.status))) {
        this.listMetadata.retry();
      }
    }
  }
  get sourceOptions(): string[] {
    const values = this.items.map((row: ResourceRow) => itemSource(row)).filter((value: string, index: number, all: string[]) => value && all.indexOf(value) === index);
    return ['all'].concat(values).concat(this.labelFilterOptions);
  }
  get accountOptions(): string[] {
    const values = this.items.map((row: ResourceRow) => Wire.text(row.readData(), 'account')).filter((value: string, index: number, all: string[]) => value && all.indexOf(value) === index);
    return ['all'].concat(values);
  }
  get sourceAccounts():string[] {
    return this.accountOptions.filter((key:string) => key!=='all' && this.items.some((row:ResourceRow) => {
      const data=row.readData();
      return Wire.text(data,'account')===key && (itemSource(row,data)==='mail' || Object.keys(Wire.object(data,'connector')).length>0);
    }));
  }
  get channelOptions():string[] {
    return this.sourceOptions.filter((key:string) => key==='all' || key==='lark' || this.items.some((row:ResourceRow) => {
      const data=row.readData();
      return itemSource(row,data)===key && (!Wire.text(data,'account') || key!=='mail' && !Object.keys(Wire.object(data,'connector')).length);
    }));
  }
  filterAccountName(key:string):string { return this.filterAddresses[key] || this.accountName(key); }
  private mailAllowed(client: ClientModel | undefined = this.client): boolean {
    return !client || typeof client.mailModuleAllowed !== 'function' || client.mailModuleAllowed();
  }
  private async readFilterAccounts(owner:OwnerSnapshot,current:() => boolean):Promise<void> {
    if (!this.mailAllowed(owner.client)) {
      if (current()) this.filterAddresses = {};
      return;
    }
    try {
      const result=await owner.repo.call('/api/v1/mail/accounts'+managerQuery(owner.managerId));
      if (!current()) return;
      this.filterAddresses=parseFilterAccountAddresses(result);
    } catch (_) { if (current()) { this.filterAddresses={}; this.listMetadata.retry(); } }
  }
  canComposeMail():boolean { return this.mailAllowed() && this.active && !!this.client?.connected && Object.keys(this.filterAddresses).length>0 && this.canWrite(); }
  sourceName(value: string): string {
    const label = inboxSourceLabelFilter(value);
    return resolveInboxSourceName(value, this.sourceDefinitions, label ? this.labelDisplayName(label) : '');
  }
  accountName(value: string): string {
    if (value === 'all') return 'all';
    for (let i = 0; i < this.items.length; i++) {
      const data = this.items[i].readData();
      if (Wire.text(data, 'account') === value) {
        return resolveInboxAccountName(value, [data]);
      }
    }
    return value;
  }
  isHandled(row: ResourceRow = this.selected): boolean {
    if (row.key() === this.selectedKey && Object.keys(this.detail).length > 0) {
      return isDataDone(this.detail) || done(row);
    }
    return done(row);
  }
  isMail(row: ResourceRow = this.selected): boolean { return itemSource(row, row.key() === this.selectedKey ? this.detail : row.data()) === 'mail'; }
  isLark(row: ResourceRow = this.selected): boolean { return itemSource(row, row.key() === this.selectedKey ? this.detail : row.data()) === 'lark'; }
  isReference(): boolean { return this.referenceMode; }
  isThreadReference(): boolean { return this.referenceMode && this.selected.kind === 'todo_thread'; }
  workspaceThreadTitle(): string { return this.referenceThreadTitle; }
  canReplyReferenceThread(): boolean { return !this.isThreadReference() || this.referenceThreadLoaded && this.currentThreadCanReply; }
  referenceSourceLabel(): string { return this.sourceName(this.currentSource || messagingSource(Wire.text(this.selected.data(), 'channel'))); }
  isGeneric(): boolean { return this.currentIsGeneric; }
  capability(name: string): boolean { return this.sourceCapabilities.includes(name); }
  hasConversation(): boolean { return !!this.currentConversation && !!this.currentSource && (!this.isThreadReference() || this.referenceThreadLoaded); }
  canWrite(): boolean {
    if (this.hasUncertainGenericSend() || this.hasUncertainInboxReply()) return false;
    return !this.replySending && !this.handoffBusy && !this.attachmentBusy && !this.retryBusy && !['sending', 'saving', 'pending', 'unknown'].includes(this.writeState);
  }
  canRetryHandling(): boolean {
    if (this.referenceMode || !this.selectedKey || !this.selected.id || done(this.selected)) return false;
    if (Object.keys(Wire.object(this.detail, 'suggestion')).length > 0) return false;
    const handling = Wire.object(this.detail, 'handling');
    return Wire.text(this.detail, 'now') === 'failed' || Wire.text(handling, 'state') === 'failed';
  }
  private sendersScopeKey(client: ClientModel): string {
    return client.scope() + '#' + String(client.connectionGeneration());
  }

  private currentGenericOpKey(): string {
    if (!this.client || !this.currentIsGeneric || !this.currentSource || !this.currentConversation) return '';
    const manager = this.selected.manager || this.client.profile.manager;
    return JSON.stringify(['msg', this.client.scope(), manager, this.currentSource, this.currentConversation, this.currentAccount]);
  }

  private currentInboxOpKey(row: ResourceRow = this.selected): string {
    if (!this.client || this.referenceMode || !row.id) return '';
    const manager = row.manager || this.client.profile.manager;
    return JSON.stringify(['inbox', this.client.scope(), manager, row.id]);
  }

  private currentConnectorOpKey(): string {
    if (!this.client || !this.hasConnectorThread()) return '';
    const manager = this.selected.manager || this.client.profile.manager;
    return JSON.stringify(['connector', this.client.scope(), manager, this.connectorSourceId(), this.connectorThreadId()]);
  }

  hasUncertainGenericSend(): boolean {
    const _rev = this.uncertainRevision;
    void _rev;
    const key = this.currentGenericOpKey();
    return !!key && this.uncertainClientIds.has(key);
  }

  hasUncertainInboxReply(row: ResourceRow = this.selected): boolean {
    const _rev = this.uncertainRevision;
    void _rev;
    const key = this.currentInboxOpKey(row);
    return !!key && this.uncertainClientIds.has(key);
  }

  hasUncertainConnectorReply(): boolean {
    const _rev = this.uncertainRevision;
    void _rev;
    const key = this.currentConnectorOpKey();
    return !!key && this.uncertainClientIds.has(key);
  }

  private setUncertainClientId(opKey: string, clientId: string): void {
    this.uncertainClientIds.set(opKey, clientId);
    this.uncertainRevision++;
  }

  private clearUncertainClientId(opKey: string): void {
    if (this.uncertainClientIds.delete(opKey)) this.uncertainRevision++;
  }

  private clearAllUncertainClientIds(): void {
    if (this.uncertainClientIds.size > 0) {
      this.uncertainClientIds.clear();
      this.uncertainRevision++;
    }
  }

  setConnectorThreadOpen(open: boolean): void {
    const next = !!open;
    if (this.connectorThreadOpen === next) return;
    this.connectorThreadOpen = next;
    if (!next) {
      this.connectorThreadReplyTo = '';
    }
    if (this.active && this.client && this.selectedKey) {
      void this.syncOutboundSenders();
    }
  }

  setConnectorThreadReplyTo(messageId: string): void {
    const next = (messageId || '').trim();
    if (this.connectorThreadReplyTo === next) return;
    this.connectorThreadReplyTo = next;
    if (this.connectorThreadOpen && this.hasConnectorThread() && isEligibleSenderSource(this.connectorSourceId())) {
      void this.syncOutboundSenders();
    }
  }

  private activeSenderTarget(): ActiveSenderTarget | undefined {
    if (!this.active || !this.client || !this.selectedKey) return undefined;
    const scope = this.sendersScopeKey(this.client);
    const manager = this.selected.manager || this.client.profile.manager;
    if (this.connectorThreadOpen && this.hasConnectorThread()) {
      const source = this.connectorSourceId();
      if (!isEligibleSenderSource(source)) return undefined;
      if (this.connectorThreadChat && !this.connectorThreadChat.reply) return undefined;
      const threadId = this.connectorThreadId();
      const account = this.connectorAccountId();
      const cleanReplyTo = this.connectorThreadReplyTo.trim();
      return {
        kind: 'messaging',
        key: OutboundSendersCache.messagingKey(scope, manager, source, threadId, account, cleanReplyTo, false),
        path: buildMessagingSendersPath(source, threadId, manager, account, cleanReplyTo, false),
        prefix: OutboundSendersCache.messagingPrefix(scope, manager, source, threadId)
      };
    }
    if (this.currentIsGeneric && this.currentSource && this.currentConversation) {
      if (!isEligibleSenderSource(this.currentSource)) return undefined;
      const cleanReplyTo = this.threadReplyTo.trim();
      const effectiveThread = !!cleanReplyTo && this.threadReply;
      return {
        kind: 'messaging',
        key: OutboundSendersCache.messagingKey(scope, manager, this.currentSource, this.currentConversation, this.currentAccount, cleanReplyTo, effectiveThread),
        path: buildMessagingSendersPath(this.currentSource, this.currentConversation, manager, this.currentAccount, cleanReplyTo, effectiveThread),
        prefix: OutboundSendersCache.messagingPrefix(scope, manager, this.currentSource, this.currentConversation)
      };
    }
    if (!this.referenceMode && this.selected.id && isEligibleInboxSenderDetail(this.detail, this.isHandled())) {
      const rawVer = this.detail['version'];
      let version: number | undefined = undefined;
      if (typeof rawVer === 'number' && Number.isInteger(rawVer) && rawVer >= 0) version = rawVer as number;
      else if (typeof rawVer === 'string' && /^\d+$/.test(rawVer as string)) version = Number(rawVer as string);
      return {
        kind: 'inbox',
        key: OutboundSendersCache.inboxKey(scope, manager, this.selected.id, version),
        path: buildInboxSendersPath(this.selected.id, manager, version),
        prefix: OutboundSendersCache.inboxPrefix(scope, manager, this.selected.id)
      };
    }
    return undefined;
  }

  /**
   * Synchronous frame-1 sender state:
   * - Returns fresh cached options immediately when available (including 404/405 fail-open snapshots).
   * - Reports `loading: true` (`canSend: false`) on an uncached eligible target before `/senders` returns.
   * - Reports `loadFailed: true` (`canSend: false`, `loading: false`) when a cold `/senders` request fails
   *   with 5xx/network so users can retry without blind-sending or spinning forever.
   * - Retains a prior non-empty snapshot across transient 5xx refreshes.
   */
  outboundSenderState(): OutboundSenderState {
    const target = this.activeSenderTarget();
    if (!target) return resolveOutboundSenderState([], '', '', false, '', false);
    const cached = this.sendersCache.peek(target.key);
    if (cached !== null) {
      const reloading = this.outboundSendersLoading && this.outboundSendersKey === target.key;
      const explicit = this.outboundSendersKey === target.key ? this.outboundSenderChoice : '';
      return resolveOutboundSenderState(cached.options, cached.defaultSender, explicit, reloading, target.key, false);
    }
    if (this.outboundSendersKey === target.key) {
      if (this.outboundSendersLoading) {
        return resolveOutboundSenderState(
          this.outboundSenders.options,
          this.outboundSenders.defaultSender,
          this.outboundSenderChoice,
          true,
          target.key,
          false
        );
      }
      if (this.outboundSendersFailed) {
        return resolveOutboundSenderState([], '', '', false, target.key, true);
      }
      if (this.outboundSendersResolved) {
        return resolveOutboundSenderState(
          this.outboundSenders.options,
          this.outboundSenders.defaultSender,
          this.outboundSenderChoice,
          false,
          target.key,
          false
        );
      }
    }
    return resolveOutboundSenderState([], '', '', true, target.key, false);
  }

  selectOutboundSender(key: string): void {
    const state = this.outboundSenderState();
    const picked = pickAvailableSenderKey(state.options, key);
    if (!picked) return;
    if (state.scopeKey) this.outboundSendersKey = state.scopeKey;
    this.outboundSenderChoice = picked;
  }

  setReplyMentions(mentions: readonly RawMentionInput[]): void {
    this.generatedDraftSeq++;
    this.draftCommitSeq++;
    this.replyMentions = sanitizeOutboundMentions(mentions);
    void this.saveReplyEdit();
  }

  clearReplyMentions(): void { this.setReplyMentions([]); }

  async syncOutboundSenders(force: boolean = false): Promise<OutboundSenderState> {
    const target = this.activeSenderTarget();
    if (!target) {
      this.sendersSeq++;
      this.outboundSendersKey = '';
      this.outboundSenders = EMPTY_SENDERS_SNAPSHOT;
      this.outboundSendersLoading = false;
      this.outboundSendersFailed = false;
      this.outboundSendersResolved = false;
      this.outboundSenderChoice = '';
      return this.outboundSenderState();
    }
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (_) { return this.outboundSenderState(); }
    const ownerScopeKey = this.sendersScopeKey(owner.client);
    if (this.sendersCacheScope !== ownerScopeKey) {
      this.sendersCache.clear();
      this.sendersCacheScope = ownerScopeKey;
    }
    if (!force) {
      const hit = this.sendersCache.peek(target.key);
      if (hit !== null) {
        if (this.outboundSendersKey !== target.key) {
          this.outboundSenderChoice = '';
        }
        this.outboundSendersKey = target.key;
        this.outboundSenders = hit;
        this.outboundSendersLoading = false;
        this.outboundSendersFailed = false;
        this.outboundSendersResolved = true;
        return this.outboundSenderState();
      }
    }
    const sameKey = this.outboundSendersKey === target.key;
    if (!sameKey) {
      this.outboundSenders = EMPTY_SENDERS_SNAPSHOT;
      this.outboundSenderChoice = '';
      this.outboundSendersResolved = false;
    }
    this.outboundSendersKey = target.key;
    this.outboundSendersLoading = true;
    this.outboundSendersFailed = false;
    const seq = ++this.sendersSeq;
    const isUnsupported = (error: Object): boolean =>
      error instanceof HttpFailure && (error.status === 404 || error.status === 405);
    try {
      const loaded = await this.sendersCache.load(
        target.key,
        (): Promise<Record<string, Object>> => owner.repo.call(target.path),
        isUnsupported,
        force
      );
      if (seq !== this.sendersSeq || !this.owns(owner)) return this.outboundSenderState();
      const latestTarget = this.activeSenderTarget();
      if (!latestTarget || latestTarget.key !== target.key) return this.outboundSenderState();
      if (loaded === null) {
        this.outboundSenders = EMPTY_SENDERS_SNAPSHOT;
        this.outboundSenderChoice = '';
      } else {
        this.outboundSenders = loaded;
        this.outboundSenderChoice = pickAvailableSenderKey(loaded.options, this.outboundSenderChoice);
      }
      this.outboundSendersResolved = true;
      this.outboundSendersFailed = false;
      this.outboundSendersLoading = false;
    } catch (_) {
      // Transient 5xx/network failure retains any prior resolved snapshot for the same target;
      // on a cold load with no snapshot, surface loadFailed to block blind sends and allow retry.
      if (seq === this.sendersSeq && this.owns(owner)) {
        this.outboundSendersLoading = false;
        this.outboundSendersFailed = !this.outboundSendersResolved;
      }
    }
    return this.outboundSenderState();
  }

  private genericChannelReady(): boolean {
    const threadTargetReady = !this.isThreadReference() || this.referenceThreadLoaded && !!this.currentThreadRootMessage &&
      this.currentThreadCanReply && this.threadReply && this.threadReplyTo === this.currentThreadRootMessage;
    return this.canWrite() && !!this.client?.connected && !!this.boundRepo && threadTargetReady && (!this.referenceMode || !this.replyTargetChanged) &&
      this.currentIsGeneric && !!Wire.text(this.sourceMe, 'user_id') && Wire.bool(this.sourceStatus, 'configured') &&
      Wire.bool(this.sourceStatus, 'connected') && Wire.bool(this.sourceStatus, 'signed_in');
  }
  canSendGeneric(): boolean {
    if (this.threadRoot && (!this.threadReplyTo || this.feedLoading)) return false;
    const senderState = this.outboundSenderState();
    if (!senderState.canSend) return false;
    if (isAlternateMessagingSender(senderState, this.currentSource)) {
      const threadTargetReady = !this.isThreadReference() || this.referenceThreadLoaded && !!this.currentThreadRootMessage &&
        this.currentThreadCanReply && this.threadReply && this.threadReplyTo === this.currentThreadRootMessage;
      return this.canWrite() && !!this.client?.connected && !!this.boundRepo && threadTargetReady &&
        (!this.referenceMode || !this.replyTargetChanged) && this.currentIsGeneric;
    }
    return this.genericChannelReady();
  }
  canReplyToMessage(message: InboxMessage): boolean {
    return this.genericChannelReady() && Wire.bool(message.data(), 'can_reply', true);
  }
  canReact(message: InboxMessage): boolean { return this.currentIsGeneric ? this.capability('reactions') && Wire.bool(message.data(), 'can_react', true) : this.isLark() && Wire.bool(message.data(), 'can_react', true); }
  mailRecipient(): string {
    const targetUid = Wire.number(Wire.object(this.detail, 'reply_target'), 'uid');
    const message = this.mailMessages.find((item: InboxMailMessage) => item.uid === targetUid);
    return resolveInboxMailRecipient(this.detail, message ? Wire.object(message.data(), 'from') : undefined, this.selected.title);
  }
  replyAccountLabel(): string {
    return resolveInboxReplyAccountLabel(this.currentIsGeneric, this.currentAccountName, this.detail, this.selected.data());
  }
  replyRecipient(): string {
    if (this.isThreadReference()) return this.referenceThreadTitle || this.referenceThreadId;
    if (itemSource(this.selected, this.detail) === 'mail') return this.mailRecipient();
    return resolveInboxReplyRecipient({
      isThreadReference: false,
      referenceThreadTitle: this.referenceThreadTitle,
      referenceThreadId: this.referenceThreadId,
      rowTitle: this.selected.title,
      rowData: this.selected.readData(),
      detail: this.detail,
      mailRecipient: ''
    });
  }
  setPendingReplyChanges(changes: InboxDocChange[]): void {
    this.generatedDraftSeq++;
    this.draftCommitSeq++;
    this.pendingReplyChanges = changes.slice();
    this.replyChangesTarget = changes.length ? this.replyTargetSnapshot() : '';
    void this.saveReplyEdit();
  }
  replyConfirmationSnapshot(text: string): string {
    const client = this.client;
    const base: Object[] = [client ? client.scope() : '', this.selected.manager, itemSource(this.selected, this.detail), this.replyAccountLabel(),
      this.replyRecipient(), this.replyTargetSnapshot(), this.threadReplyTo, this.threadReply, text,
      this.selectedKey, this.revision, client?.connectionGeneration() || 0, this.draftCommitSeq,
      this.replyStore?.edits.capture() || 0];
    const senderState = this.outboundSenderState();
    if (senderState.hasOptions) {
      base.push(senderState.effectiveKey);
    }
    if (this.pendingReplyChanges.length > 0) {
      base.push(this.pendingReplyChanges.map((c: InboxDocChange) => [c.ref, c.field, c.value]));
    }
    return JSON.stringify(base);
  }
  replyTargetSnapshot(): string { return targetRevision(this.selected, this.detail); }
  canReplyToItem(): boolean {
    if (this.referenceMode) return false;
    const source = itemSource(this.selected, this.detail), connector = Wire.object(this.detail, 'connector');
    if (source === 'mail') {
      if (!this.mailAllowed()) return false;
      const target = Wire.object(this.detail, 'reply_target');
      return !!this.selected.id && !done(this.selected) && Wire.number(target, 'uid') > 0 && !!Wire.text(target, 'version');
    }
    if (source === 'lark') return !!this.selected.id && !!this.replyRecipient() && !done(this.selected);
    if (Object.keys(connector).length) return Wire.bool(connector, 'can_reply') && !!Wire.text(connector, 'reply_to') && !done(this.selected);
    return false;
  }
  private targetPath(row: ResourceRow): string { return '/api/v1/inbox/' + segment(row.id) + managerQuery(row.manager); }
  private targetActionPath(row: ResourceRow, action: string): string { return '/api/v1/inbox/' + segment(row.id) + '/' + action + managerQuery(row.manager); }
  private detailRow(data: Record<string, Object>, row: ResourceRow): ResourceRow {
    const next = ResourceRow.from(data, 'inbox');
    if (next.id && next.id !== row.id) throw new Error('identity_changed');
    if (next.manager && row.manager && next.manager !== row.manager) throw new Error('identity_changed');
    if (next.group && row.group && next.group !== row.group) throw new Error('identity_changed');
    next.id = row.id; next.group = row.group; next.manager = row.manager;
    next.machine = row.machine; next.session = row.session; return next;
  }
  private cloneRow(row: ResourceRow): ResourceRow {
    const next = ResourceRow.from(row.data(), row.kind || 'inbox');
    next.id = row.id || next.id; next.title = row.title || next.title; next.detail = row.detail || next.detail;
    next.group = row.group; next.manager = row.manager || next.manager; next.machine = row.machine || next.machine;
    next.session = row.session || next.session; next.path = row.path || next.path;
    return next;
  }

  async open(client: ClientModel, row?: ResourceRow): Promise<void> {
    this.retireInboxOperations();
    this.closeMailCompose();
    this.revision++; this.openSeq++; this.generatedDraftSeq++; this.draftCommitSeq++; this.active = true; this.client = client; this.boundRepo = undefined;
    this.resetListMetadata();
    this.sendersCache.clear(); this.sendersCacheScope = ''; this.clearAllUncertainClientIds();
    this.pendingRow = row ? this.cloneRow(row) : undefined;
    this.selected = new ResourceRow(); this.selectedKey = ''; this.detail = {}; this.items = [];
    this.error = ''; this.errorSource = ''; this.writeState = ''; this.sourceFilter = 'all'; this.sourceLabelOptions = []; this.accountFilter = 'all'; this.kindFilter=''; this.folderFilter = ''; this.foldersEnabled = false; this.folderRules = ''; this.folders = []; this.foldersSupported = false; this.foldersBusy = false; this.foldersError = ''; this.filterAddresses={}; this.statusFilter = 'action'; this.search = ''; this.beforeSearch = '';
    this.historyEnded=false; this.historyBefore=''; this.historyBeforeID=''; this.doneItems=[]; this.waitingAgents=[]; this.haveDoneDays=false;
    this.triageStatus = null; this.listAsOf = ''; this.listLoaded = false; this.retryingFailed = false; this.selecting = false; this.selectedIds = [];
    this.policies = []; this.policiesError = ''; this.mutes = []; this.mutesError = '';
    this.lastBulkUndoIds = []; this.lastMergeUndoId = ''; this.lastTodoUndoItems = [];
    this.taskLinkInFlight.clear();
    this.taskLinkBusyRevision++;
    this.clearDetailState();
    try { this.boundRepo = client.repo(); } catch (_) { this.error = client.demo ? 'demo_unavailable' : 'offline'; this.errorSource = 'main'; return; }
    if (row) await this.openRow(row); else await this.refresh();
  }

  async close(): Promise<void> {
    this.retireInboxOperations();
    const closeOpenSeq = this.openSeq;
    this.closeMailCompose();
    await this.draftWrite;
    await this.composeWrite;
    if (!this.active || this.openSeq !== closeOpenSeq) return;
    this.active = false; this.revision++; this.generatedDraftSeq++; this.draftCommitSeq++;
    this.listLoaded = false; this.retryingFailed = false;
    this.resetListMetadata();
    if (this.readTimer !== -1) clearTimeout(this.readTimer); this.readTimer = -1;
    this.visibleReadTarget = ''; this.visibleReadOwner = undefined; this.visibleReadIds = []; this.visibleReadPositions = {}; this.visibleReadBadges = {};
    this.client = undefined; this.boundRepo = undefined; this.pendingRow = undefined; this.selected = new ResourceRow(); this.selectedKey = '';
    this.detail = {}; this.feedMessages = []; this.mailMessages = []; this.attachment = undefined;
    this.sendersCache.clear(); this.sendersCacheScope = ''; this.clearAllUncertainClientIds();
    this.taskLinkInFlight.clear();
    this.taskLinkBusyRevision++;
    this.clearDetailState();
  }

  private admitWrite(owner: OwnerSnapshot): boolean {
    if (!this.owns(owner)) return false;
    this.writeOutbound = true;
    return true;
  }
  private writeFailureState(error: Error): string {
    if (error instanceof HttpFailure) return error.resultPending ? 'pending' : error.resultUnknown ? 'unknown' : 'failed';
    return this.writeOutbound ? 'unknown' : 'failed';
  }
  private interruptWrite(): void {
    if (this.writeState === 'sending' || this.writeState === 'saving') {
      this.writeState = this.writeOutbound ? 'unknown' : 'failed';
      if (this.writeOutbound) this.error = 'result_unknown';
    }
    this.writeOutbound = false;
  }

  onDisconnected(): void {
    this.retireInboxOperations();
    this.interruptWrite();
    if (this.mailComposeOpen) {
      this.mailSession++;
      this.mailAccountsLoading = false;
      this.mailAccounts = [];
      this.mailError = 'offline';
    }
    this.revision++; this.resetListMetadata(); this.boundRepo = undefined; this.error = 'offline'; this.errorSource = 'main'; this.loading = false; this.detailLoading = false; this.feedLoading = false; this.draftLoading = true; this.attachmentBusy = false; this.handoffBusy = false;
    this.connectorThreadSeq++; this.connectorThreadSendSeq++; this.connectorThreadActiveKey = '';
    this.connectorThreadLoading = false; this.connectorThreadLoadingOlder = false; this.connectorThreadSending = false;
    this.taskLinkActionBusy = false; this.taskLinkActionTaskId = ''; this.taskLinkActionKind = ''; this.taskLinkInFlight.clear(); this.taskLinkBusyRevision++;
    if (this.readTimer !== -1) clearTimeout(this.readTimer); this.readTimer = -1;
    this.visibleReadTarget = ''; this.visibleReadOwner = undefined; this.visibleReadIds = []; this.visibleReadPositions = {}; this.visibleReadBadges = {};
  }

  async reconnect(row?: ResourceRow): Promise<void> {
    if (!this.active || !this.client) return;
    this.retireInboxOperations();
    if (row && !this.selectedKey && !this.pendingRow) this.pendingRow = this.cloneRow(row);
    let repo: HubRepository;
    try { repo = this.client.repo(); }
    catch (error) { this.error = error instanceof Error ? error.message : 'offline'; return; }
    this.interruptWrite();
    this.boundRepo = repo;
    this.revision++;
    if (this.mailComposeOpen) void this.loadComposeAccounts();
    this.resetListMetadata();
    if (this.readTimer !== -1) clearTimeout(this.readTimer); this.readTimer = -1;
    this.visibleReadTarget = ''; this.visibleReadOwner = undefined; this.visibleReadIds = []; this.visibleReadPositions = {}; this.visibleReadBadges = {};
    this.loading = false; this.detailLoading = false; this.feedLoading = false; this.attachmentBusy = false; this.handoffBusy = false;
    this.connectorThreadSeq++; this.connectorThreadSendSeq++; this.connectorThreadActiveKey = '';
    this.connectorThreadLoading = false; this.connectorThreadLoadingOlder = false; this.connectorThreadSending = false;
    this.taskLinkActionBusy = false; this.taskLinkActionTaskId = ''; this.taskLinkActionKind = ''; this.taskLinkError = ''; this.taskLinkInFlight.clear(); this.taskLinkBusyRevision++;
    this.error = '';
    if (!this.selectedKey && this.pendingRow) {
      const next = this.pendingRow; this.pendingRow = undefined;
      await this.openRow(next); return;
    }
    if (!this.selectedKey) { await this.refresh(); return; }
    const rowSnapshot = this.selected, previousTarget = targetRevision(rowSnapshot, this.detail);
    const previousDraftTarget = this.detailTargetRevision, draft = this.replyDraft, draftWasReady = this.draftReady;
    const commitStartSeq = this.draftCommitSeq;
    let owner: OwnerSnapshot;
    try { owner = this.capture(rowSnapshot); }
    catch (error) { this.error = error instanceof Error ? error.message : 'offline'; return; }
    const priorDraftKey = draftWasReady ? (this.replyStore?.key || this.draftStorageKey(owner, rowSnapshot)) : '';
    this.detailLoading = true; this.draftLoading = true;
    if (this.referenceMode) {
      const previousThreadRoot = this.isThreadReference() ? '' : this.threadRoot;
      const previousThreadReplyTo = this.threadReplyTo, previousThreadReply = this.threadReply;
      if (!this.isThreadReference()) { this.threadRoot = ''; this.threadReplyTo = ''; this.threadReply = false; }
      await this.loadReference(owner, rowSnapshot);
      if (!this.owns(owner)) return;
      let replyTargetChangedDuringRestore = false;
      if (draftWasReady && previousThreadRoot && !this.isThreadReference() && this.hasConversation()) {
        const restoredThread = await this.openReferenceThread(owner, previousThreadRoot);
        if (!this.owns(owner)) return;
        if (restoredThread) {
          if (previousThreadReplyTo === previousThreadRoot) {
            this.threadReplyTo = previousThreadRoot; this.threadReply = previousThreadReply;
          } else if (previousThreadReplyTo) {
            const target = this.feedMessages.find((item: InboxMessage) => item.id === previousThreadReplyTo);
            if (target && this.currentIsGeneric && Wire.bool(target.data(), 'can_reply', true)) {
              this.threadReplyTo = previousThreadReplyTo; this.threadReply = previousThreadReply;
            } else { this.threadReplyTo = ''; this.threadReply = false; replyTargetChangedDuringRestore = true; }
          } else { this.threadReplyTo = ''; this.threadReply = false; }
        } else { this.threadRoot = ''; this.threadReplyTo = ''; this.threadReply = false; replyTargetChangedDuringRestore = true; }
      }
      if (this.draftCommitSeq === commitStartSeq && (!this.draftReady || this.replyStore?.key !== this.draftStorageKey(owner, this.selected))) {
        await this.restoreDraft(owner, this.selected);
      }
      if (!this.owns(owner)) return;
      await this.syncOutboundSenders();
      await this.finishReconnectDraft(owner, priorDraftKey, draft, draftWasReady, previousTarget, previousDraftTarget, commitStartSeq, replyTargetChangedDuringRestore);
    } else {
      const completed = await this.loadDetail(owner, rowSnapshot);
      if (!completed || !this.owns(owner)) return;
      if (this.draftCommitSeq === commitStartSeq && (!this.draftReady || this.replyStore?.key !== this.draftStorageKey(owner, this.selected))) {
        await this.restoreDraft(owner, this.selected);
      }
      await this.finishReconnectDraft(owner, priorDraftKey, draft, draftWasReady, previousTarget, previousDraftTarget, commitStartSeq, false);
    }
  }

  private async finishReconnectDraft(
    owner: OwnerSnapshot,
    priorDraftKey: string,
    draft: string,
    draftWasReady: boolean,
    previousTarget: string,
    previousDraftTarget: string,
    commitStartSeq: number,
    replyTargetChangedDuringRestore: boolean
  ): Promise<void> {
    if (!this.owns(owner)) return;
    const activeRow = this.selected;
    const resolvedKey = this.draftStorageKey(owner, activeRow);
    const sameDraftKey = !!priorDraftKey && priorDraftKey === resolvedKey;
    const currentTarget = targetRevision(activeRow, this.detail);
    const expectedTarget = this.detailTargetRevision || previousDraftTarget || (draftWasReady ? previousTarget : '');
    this.detailTargetRevision = expectedTarget || currentTarget;
    const draftMutatedDuringReconnect = this.draftCommitSeq !== commitStartSeq;
    if (!draftMutatedDuringReconnect && draftWasReady && !sameDraftKey) {
      // Default account or resolved mailbox key changed across reconnect.
      // Never overwrite the new account's restored draft with the old account's text.
      if (this.writeState === 'unknown') { this.draftLoading = false; return; }
      if (!this.draftReady || this.replyStore?.key !== resolvedKey) {
        await this.restoreDraft(owner, activeRow);
      }
      this.draftLoading = false;
      return;
    }
    if (!draftMutatedDuringReconnect && draftWasReady && !this.ownsReplyDraft(owner, activeRow)) {
      // A disconnected screen keeps its read-only uncertain-send context.
      // Never persist that presentation over the captured delivery's receipt.
      if (this.writeState === 'unknown') { this.draftLoading = false; return; }
      await this.restoreDraft(owner, activeRow);
      return;
    }
    if (!draftMutatedDuringReconnect && draftWasReady && sameDraftKey) this.replyDraft = draft;
    this.replyTargetChanged = this.replyTargetChanged || replyTargetChangedDuringRestore ||
      (!draftMutatedDuringReconnect && !!expectedTarget && expectedTarget !== currentTarget);
    this.draftLoading = false;
    if (!draftMutatedDuringReconnect && draftWasReady && sameDraftKey && this.draftReady && this.replyDraft && !this.replyTargetChanged) {
      await this.persistDraft(owner, activeRow, this.replyDraft);
    }
  }

  private clearDetailState(): void {
    this.draftRestoreRequest++;
    this.stopReplyListener?.();
    this.stopReplyListener = undefined;
    this.replySending = false;
    this.replyDraftChoices = [];
    this.replyEditorId = '';
    this.replyChangesTarget = '';
    this.choosingReplyDraft = false;
    this.replyStore?.release();
    this.replyStore = undefined;
    if (this.readTimer !== -1) clearTimeout(this.readTimer); this.readTimer = -1;
    this.detailTargetRevision = ''; this.replyDraft = ''; this.replyTargetChanged = false; this.draftLoading = false; this.draftReady = false;
    this.feedMessages = []; this.mailMessages = []; this.mailReadUids = []; this.visibleReadTarget = ''; this.visibleReadOwner = undefined;
    this.visibleReadIds = []; this.visibleReadPositions = {}; this.visibleReadBadges = {}; this.feedHasOlder = false;
    this.messageViewport++; this.messagePageRequest++; this.threadScope = ''; this.feedBefore = ''; this.threadRoot = ''; this.isTopicList = false; this.currentSource = ''; this.currentConversation = '';
    this.currentAccount = ''; this.currentAccountName = ''; this.currentIsGeneric = false; this.sourceCapabilities = [];
    this.sourceStatus = {}; this.sourceMe = {}; this.quickReactions = []; this.mailTranslation = {}; this.translationError = '';
    this.translatedMailUid = 0; this.translationBusy = false; this.showOriginal = true; this.writeState = ''; this.writeOutbound = false; this.attachment = undefined; this.attachmentBusy = false;
    this.threadReplyTo = ''; this.threadReply = false; this.handoffDraft = ''; this.handoffBusy = false;
    this.handoffDestinationsSeq++; this.handoffOffers = undefined;
    this.handoffChats = []; this.handoffUnavailableChats = []; this.handoffAgents = [];
    this.handoffDestination = { kind: 'main', machine_id: '', session_id: '', title: '' };
    this.handoffDestinationTab = 'chats'; this.handoffMoreOpen = false; this.handoffSearchQuery = '';
    this.handoffDestinationsLoading = false; this.handoffDestinationsError = '';
    this.handoffRestoreNotice = ''; this.handoffRequiresChoice = false; this.handoffLastTime = false;
    this.handoffRetryTracker.clear();
    this.retryBusy = false; this.retryError = ''; this.retryNotice = '';
    this.suggestionBusy = false; this.suggestionError = ''; this.suggestionNotice = '';
    this.detailExternalEntities = [];
    this.referenceMode = false; this.referenceThreadId = ''; this.referenceThreadTitle = '';
    this.currentThreadRootMessage = ''; this.currentThreadCanReply = false; this.referenceThreadLoaded = false;
    this.kbChat = {};
    this.connectorThreadSeq++; this.connectorThreadSendSeq++; this.connectorThreadActiveKey = '';
    this.connectorThreadChat = undefined; this.connectorThreadMessages = []; this.connectorThreadBefore = '';
    this.connectorThreadLoaded = false; this.connectorThreadLoading = false; this.connectorThreadLoadingOlder = false;
    this.connectorThreadSending = false; this.connectorThreadError = ''; this.connectorThreadUnavailable = false;
    this.treeSlot.invalidate();
    this.itemTree = null; this.itemTreeError = '';
    this.pendingReplyChanges = [];
    this.sendersSeq++;
    this.outboundSenders = EMPTY_SENDERS_SNAPSHOT; this.outboundSendersLoading = false;
    this.outboundSendersFailed = false; this.outboundSendersResolved = false;
    this.outboundSendersKey = ''; this.outboundSenderChoice = '';
    this.replyMentions = [];
    this.connectorThreadWriteState = '';
    this.connectorThreadReplyTo = '';
    this.connectorThreadOpen = false;
    this.detailLinkedTasks = [];
    this.detailFollow = undefined;
    this.detailNowState = '';
    this.detailConnectorThreadState = '';
    this.taskLinkActionBusy = false;
    this.taskLinkActionTaskId = '';
    this.taskLinkActionKind = '';
    this.taskLinkError = '';
  }

  private syncDetailProjection(data: Record<string, Object>): void {
    this.detailLinkedTasks = parseInboxLinkedTasks(data);
    this.detailFollow = parseInboxFollow(data);
    this.detailNowState = normalizeInboxNowState(Wire.text(data, 'now'));
    this.detailConnectorThreadState = normalizeConnectorThreadState(Wire.text(Wire.object(data, 'connector'), 'thread_state'));
    this.detailExternalEntities = parseExternalEntities(data['external_entities'] as Object | undefined);
    this.syncSelectedTaskLinkBusy();
  }

  private applyEmbeddedInboxItem(data: Record<string, Object>, row: ResourceRow): boolean {
    const id = Wire.text(data, 'id').trim();
    if (!id || id !== row.id) return false;
    try {
      const updated = this.detailRow(data, row);
      updated.id = row.id;
      this.selected = updated;
      this.selectedKey = updated.key();
      this.detail = data;
      this.syncDetailProjection(data);
      this.items = updateResourceList(this.items, updated);
      this.doneItems = done(updated)
        ? updateResourceList(this.doneItems, updated)
        : this.doneItems.filter((item: ResourceRow) => item.key() !== updated.key());
      return true;
    } catch (_) {
      return false;
    }
  }

  externalEntityDisplays(): ExternalEntityDisplayInfo[] {
    return this.detailExternalEntities.map((item: ExternalEntityLike) => formatExternalEntityDisplay(item));
  }

  fallbackSuggestionBanner(translatedError: string = '', translatedNotice: string = ''): InboxFallbackBanner | null {
    const isDone = this.isHandled();
    const hasSuggestion = Object.keys(Wire.object(this.detail, 'suggestion')).length > 0;
    return resolveInboxFallbackBanner(
      isDone,
      hasSuggestion,
      translatedError || this.suggestionError,
      translatedNotice || this.suggestionNotice
    );
  }

  private captureScope(): OwnerSnapshot {
    return this.capture(null);
  }

  private capture(row: ResourceRow | null = this.selected): OwnerSnapshot {
    const client = this.client, repo = this.boundRepo;
    if (!this.active || !client || !repo) throw new Error('offline');
    if (!client.connected) throw new Error('offline');
    if ((!client.profile?.debugMock && client.connectionGeneration() < 1) || client.scope() === '') throw new Error('request_updated');
    return { client: client, repo: repo, generation: client.connectionGeneration(), scope: client.scope(), pageRevision: this.revision,
      rowKey: row ? row.key() : '', managerId: (row && row.manager) ? row.manager : client.profile.manager, groupId: client.profile.id };
  }

  private ownsScope(owner: OwnerSnapshot): boolean {
    const client = this.client;
    if (!this.active || !client || client !== owner.client) return false;
    if (client.profile.id !== owner.groupId || client.connectionGeneration() !== owner.generation || client.scope() !== owner.scope) return false;
    try { return client.repo() === owner.repo && this.boundRepo === owner.repo; } catch (_) { return false; }
  }

  private ownsConnector(owner: OwnerSnapshot, expectedConnector: string, expectedThread: string): boolean {
    return this.owns(owner) && owner.client.owns(owner.generation, owner.scope) &&
      this.connectorSourceId() === expectedConnector && this.connectorThreadId() === expectedThread;
  }

  private owns(owner: OwnerSnapshot, rowRequired: boolean = true): boolean {
    if (owner.detailRequest !== undefined &&
      (owner.detailRequest !== this.detailRequest || this.selected !== owner.detailEntry)) return false;
    if (!this.ownsScope(owner) || this.revision !== owner.pageRevision) return false;
    const client = this.client;
    if (!client) return false;
    if (rowRequired && owner.rowKey && this.selected.key() !== owner.rowKey) return false;
    return true;
  }

  private resetListMetadata(): void {
    this.lastMetaOwnerKey = '';
    this.forceListMetadata = true;
    this.listMetadata.invalidate();
    this.waitingMetadata.invalidate();
    this.messagingMetadata.invalidate();
  }

  private async refreshListMetadata(owner: OwnerSnapshot, force: boolean): Promise<void> {
    const valid = (): boolean => this.owns(owner, false);
    if (!this.selectedKey) {
      void this.listMetadata.run(force, valid, async (current: () => boolean): Promise<void> => {
        await Promise.allSettled([
          this.readDoneDays(owner, current), this.readFilterAccounts(owner, current),
          this.readFolders(owner, current), this.readInboxSources(owner, current)
        ]);
      });
      void this.waitingMetadata.run(force, valid, (current: () => boolean): Promise<void> =>
        this.readWaitingAgents(owner, current));
    }
    await this.messagingMetadata.run(force, valid, async (current: () => boolean): Promise<void> => {
      try {
        const sources = await owner.repo.call('/api/v1/messaging' + managerQuery(owner.managerId));
        if (current()) this.sourceDefinitions = Wire.rows(sources, 'sources');
      } catch (_) {
        if (current()) this.messagingMetadata.retry();
      }
    });
  }

  async refresh(forceMeta: boolean = true): Promise<void> {
    if (this.referenceMode) { await this.refreshConversation(); return; }
    let owner: OwnerSnapshot;
    try { owner = this.captureScope(); } catch (error) { this.error = this.errorCode(error as Error); this.errorSource = 'main'; return; }
    if (!this.owns(owner, false)) return;
    if (this.picks.ids.length && this.picks.scope !== this.pickScope()) this.exitSelecting();
    const metaOwner = JSON.stringify([owner.scope, owner.generation, owner.managerId]);
    // Invalidate older projections as soon as a forced read starts. The next
    // admitted list response inherits this demand even if it was a passive read.
    if (forceMeta || metaOwner !== this.lastMetaOwnerKey) {
      this.resetListMetadata();
      this.lastMetaOwnerKey = metaOwner;
    }
    const request = ++this.listRequest;
    const current = (): boolean => request === this.listRequest && this.owns(owner, false);
    const inboxPath = '/api/v1/inbox' + managerQuery(owner.managerId, Wire.payload(['sources'], ['all']));
    let repoReads = this.activeListReads.get(owner.repo);
    if (repoReads && (repoReads.get(inboxPath) || 0) > 0 && typeof owner.repo.invalidateInFlightGets === 'function') {
      owner.repo.invalidateInFlightGets(inboxPath);
    }
    this.loading = true; this.error = ''; this.errorSource = '';
    if (!repoReads) {
      repoReads = new Map<string, number>();
      this.activeListReads.set(owner.repo, repoReads);
    }
    repoReads.set(inboxPath, (repoReads.get(inboxPath) || 0) + 1);
    let result: Record<string, Object>;
    try {
      try {
        result = await owner.repo.call(inboxPath);
      } finally {
        const curMap = this.activeListReads.get(owner.repo);
        if (curMap && curMap === repoReads) {
          const rem = (curMap.get(inboxPath) || 0) - 1;
          if (rem > 0) curMap.set(inboxPath, rem);
          else {
            curMap.delete(inboxPath);
            if (curMap.size === 0) this.activeListReads.delete(owner.repo);
          }
        }
      }
      if (!current()) return;
      this.listAsOf = Wire.text(result, 'as_of') || new Date().toISOString();
      this.triageStatus = parseInboxTriageStatus(result);
      const rows = Wire.rows(result, 'items').map((item: Record<string, Object>) => {
        const row = ResourceRow.from(item, 'inbox');
        if (!row.manager) row.manager = owner.managerId;
        return row;
      });
      // List reads rebuild membership; detail acknowledgements patch their existing row.
      const reconciledItems = ResourceRow.reconcile(this.items, rows);
      if (reconciledItems !== this.items) this.items = reconciledItems;
      this.listLoaded = true;
      const recentIds=new Set<string>(reconciledItems.map((row:ResourceRow) => row.key()));
      const nextDone = this.doneItems.filter((row:ResourceRow) => !recentIds.has(row.key()));
      if (nextDone.length !== this.doneItems.length) this.doneItems = nextDone;
      const force = this.forceListMetadata;
      this.forceListMetadata = false;
      await this.refreshListMetadata(owner, force);
    } catch (error) { if (current()) { this.error = this.errorCode(error as Error); this.errorSource = 'main'; } }
    finally { if (current()) this.loading = false; }
  }

  async openRow(row: ResourceRow): Promise<void> {
    if (!this.active || !this.client || !this.boundRepo) return;
    this.historySlot.invalidate();
    this.pendingRow = undefined;
    const next = this.cloneRow(row);
    next.manager = row.manager || this.client.profile.manager;
    this.revision++; this.selected = next; this.selectedKey = next.key(); this.detail = next.data();
    this.clearDetailState(); this.detailLoading = true;
    this.referenceMode = isTodoReference(next);
    if (this.referenceMode) {
      this.referenceThreadId = next.kind === 'todo_thread' ? Wire.text(next.data(), 'thread_id', next.session) : '';
      this.referenceThreadTitle = next.kind === 'todo_thread' ? Wire.text(next.data(), 'title', next.title) : '';
      this.detail = this.referenceDetail(next);
    } else {
      this.syncDetailProjection(this.detail);
    }
    this.error = '';
    let owner: OwnerSnapshot;
    try { owner = this.capture(next); } catch (error) { this.error = error instanceof Error ? error.message : 'offline'; this.detailLoading = false; return; }
    this.draftLoading = true; this.draftReady = false;
    // Todo references don't carry an account in their stored contract. Resolve the
    // source's selected/default account before restoring a draft so the storage key
    // is scoped to the account that will actually receive the reply.
    if (this.referenceMode) {
      await this.loadReference(owner, next);
      if (!this.owns(owner)) return;
    }
    // A linked route may carry only the item ID. A provisional empty-source
    // key must not open the editor before the detail resolves its account.
    const initial = next.readData();
    const detailStart = this.detailRequest;
    if (this.referenceMode || (Wire.text(initial, 'source') && Wire.text(initial, 'account'))) {
      await this.restoreDraft(owner, next);
      if (!this.owns(owner) || this.detailRequest !== detailStart) return;
    }
    if (this.referenceMode) {
      await this.syncOutboundSenders();
      if (!this.owns(owner)) return;
    }
    if (!this.referenceMode) {
      const completed = await this.loadDetail(owner, next);
      if (!completed || !this.owns(owner)) return;
      if (this.draftReady && this.replyStore?.key !== this.draftStorageKey(owner, this.selected)) {
        await this.restoreDraft(owner, this.selected);
        if (!this.owns(owner)) return;
      }
      if (!this.draftReady && !this.error) this.error = 'draft_restore_failed';
      else if (this.replyStore?.failed()) this.error = 'draft_save_failed';
    }
    if (this.hasUncertainGenericSend() || this.hasUncertainInboxReply()) {
      this.writeState = 'unknown';
    }
  }

  private draftStorageKey(owner: OwnerSnapshot, row: ResourceRow): string {
    return buildInboxDraftStorageKey({
      groupId: owner.groupId,
      manager: row.manager,
      kind: row.kind,
      id: row.id,
      session: row.session,
      data: row.data(),
      currentAccount: row.key() === this.selectedKey ? this.currentAccount : ''
    });
  }

  private async restoreDraft(owner: OwnerSnapshot, row: ResourceRow, clearedRevision: number = -1): Promise<void> {
    const restoreSeq = ++this.draftRestoreRequest;
    this.draftLoading = true; this.draftReady = false;
    const key = this.draftStorageKey(owner, row);
    try {
      const store = InboxDraftStore.acquire(owner.client, key);
      this.stopReplyListener?.();
      this.replyStore?.release();
      this.replyStore = store;
      const stillCurrent = (): boolean => restoreSeq === this.draftRestoreRequest && this.owns(owner) && this.replyStore === store;
      await store.load(stillCurrent);
      if (!stillCurrent()) return;
      this.replyRevision = store.edits.capture();
      this.replyEditorId = util.generateRandomUUID();
      this.replyDraftChoices = store.replyChoices();
      this.replySending = store.sendingReply();
      const stopConflict = store.onReplyConflict(() => this.replyConflictChanged(store));
      const stopDelivery = store.onReplyDelivery((state: string, cleared: number): Promise<void> =>
        this.replyDeliveryChanged(store, state, cleared));
      this.stopReplyListener = (): void => { stopConflict(); stopDelivery(); };
      if (store.failed()) this.error = 'draft_save_failed';
      else if (this.error === 'draft_restore_failed') this.error = '';
      const saved = store.value();
      this.replyDraft = '';
      this.replyMentions = [];
      this.pendingReplyChanges = [];
      this.replyChangesTarget = '';
      if (saved) {
        const record = Wire.parse(saved);
        this.replyDraft = Wire.text(record, 'text');
        this.replyMentions = parseOutboundMentions(record['mentions']);
        this.pendingReplyChanges = parseAgentDocChanges(record);
        this.detailTargetRevision = Wire.text(record, 'target_revision');
        if (this.pendingReplyChanges.length) this.replyChangesTarget = Wire.text(record, 'changes_target', this.detailTargetRevision);
        this.replyTargetChanged = !!this.detailTargetRevision && this.detailTargetRevision !== targetRevision(this.selected, this.detail);
        const savedReplyTo = Wire.text(record, 'reply_to'), savedThread = Wire.bool(record, 'thread');
        // Consuming a draft clears a child reply, not the open thread. Rebind
        // the live route only for that exact consumed revision, never a later edit.
        if (store.edits.current(clearedRevision) && this.threadRoot) {
          this.bindThreadRoot();
        } else if (this.isThreadReference()) {
          if (this.referenceThreadLoaded && this.currentThreadRootMessage && this.currentThreadCanReply) {
            this.threadReplyTo = this.currentThreadRootMessage; this.threadReply = true;
          } else { this.threadReplyTo = ''; this.threadReply = false; }
        } else if (this.referenceMode) {
          const savedThreadRoot = Wire.text(record, 'thread_root');
          const threadRestored = savedThreadRoot ? await this.openReferenceThread(owner, savedThreadRoot) : false;
          if (!this.owns(owner)) return;
          if (savedThreadRoot && !threadRestored) this.replyTargetChanged = true;
          if (!savedReplyTo) { this.threadReplyTo = ''; this.threadReply = false; }
          else if (savedThreadRoot && savedReplyTo === savedThreadRoot && threadRestored && this.currentThreadCanReply) {
            this.threadReplyTo = savedReplyTo; this.threadReply = savedThread;
          } else {
            const target = this.feedMessages.find((item: InboxMessage) => item.id === savedReplyTo);
            if (target && this.currentIsGeneric && Wire.bool(target.data(), 'can_reply', true) && !this.replyTargetChanged) {
              this.threadReplyTo = savedReplyTo; this.threadReply = savedThread;
            } else { this.threadReplyTo = ''; this.threadReply = false; this.replyTargetChanged = true; }
          }
        } else {
          this.threadReplyTo = savedReplyTo; this.threadReply = savedThread;
        }
      }
      this.draftReady = true;
    } catch (_) { if (restoreSeq === this.draftRestoreRequest && this.owns(owner)) { this.draftReady = false; this.error = 'draft_restore_failed'; } }
    finally { if (restoreSeq === this.draftRestoreRequest && this.owns(owner)) this.draftLoading = false; }
  }

  private async openReferenceThread(owner: OwnerSnapshot, rootMessageId: string): Promise<boolean> {
    if (!rootMessageId || !this.currentConversation) return false;
    try {
      if (this.currentIsGeneric) {
        if (!this.capability('threads') && !this.capability('topics')) return false;
        const result = await owner.repo.call('/api/v1/messaging/' + segment(this.currentSource) + '/messages/' + segment(rootMessageId) +
          managerQuery(owner.managerId, Wire.payload(['account'], [this.currentAccount])));
        if (!this.owns(owner)) return false;
        if (!this.messageAccountMatches(result, false)) return false;
        const message = Wire.object(result, 'message');
        if (Wire.text(message, 'id') !== rootMessageId) { this.error = 'inbox_reference_changed'; return false; }
        this.currentThreadCanReply = Wire.bool(message, 'can_reply', true);
        await this.openThread(new InboxMessage(message));
        return this.owns(owner) && this.threadRoot === rootMessageId && !this.error;
      }
      if (this.currentSource !== 'lark') return false;
      this.currentThreadCanReply = true;
      await this.openThread(new InboxMessage(Wire.payload(['id'], [rootMessageId])));
      return this.owns(owner) && this.threadRoot === rootMessageId && !this.error;
    } catch (error) {
      if (this.owns(owner)) this.error = this.errorCode(error as Error);
      return false;
    }
  }

  private referenceDetail(row: ResourceRow): Record<string, Object> {
    return buildReferenceDetailPayload({
      id: row.id,
      title: row.title,
      manager: row.manager,
      kind: row.kind,
      session: row.session,
      data: row.data()
    });
  }

  private async loadReference(owner: OwnerSnapshot, row: ResourceRow): Promise<void> {
    this.draftRestoreRequest++;
    const detail = this.detail, data = row.data();
    const conversation = Wire.object(detail, 'conversation'), source = Wire.text(conversation, 'source');
    const conversationId = Wire.text(conversation, 'id');
    if (!source || !conversationId) { if (this.owns(owner)) { this.error = 'inbox_reference_unavailable'; this.detailLoading = false; } return; }
    const isThread = row.kind === 'todo_thread';
    const rootMessageId = Wire.text(data, 'root_message_id', Wire.text(data, 'message_id'));
    this.referenceThreadLoaded = false;
    this.currentThreadRootMessage = isThread ? rootMessageId : '';
    this.currentThreadCanReply = false;
    try {
      await this.loadConversation(owner, row, detail, false);
      if (!this.owns(owner)) return;
      if (this.error) { this.currentSource = ''; this.currentConversation = ''; this.currentIsGeneric = false; return; }
      if (!this.currentSource || !this.currentConversation || !this.currentIsGeneric && this.currentSource !== 'lark') return;
      if (isThread) {
        const supportsThreadRead = this.currentIsGeneric ? this.capability('threads') || this.capability('topics') : source === 'lark';
        if (!rootMessageId || !supportsThreadRead) return;
        if (this.currentIsGeneric) {
          const result = await owner.repo.call('/api/v1/messaging/' + segment(source) + '/messages/' + segment(rootMessageId) +
            managerQuery(owner.managerId, Wire.payload(['account'], [this.currentAccount])));
          if (!this.owns(owner)) return;
          if (!this.messageAccountMatches(result, false)) return;
          const message = Wire.object(result, 'message');
          if (Wire.text(message, 'id') !== rootMessageId) { this.error = 'inbox_reference_changed'; return; }
          this.currentThreadCanReply = Wire.bool(message, 'can_reply', true);
          await this.openThread(new InboxMessage(message));
        } else {
          await this.openThread(new InboxMessage(Wire.payload(['id'], [rootMessageId])));
        }
        if (this.owns(owner)) await this.syncOutboundSenders();
        return;
      }

      let start = '';
      if (this.currentIsGeneric) start = await this.resolveReferencePosition(owner, source, this.currentAccount, row);
      if (!this.owns(owner)) return;
      if (this.error === 'account_changed') { this.currentSource = ''; this.currentConversation = ''; this.currentIsGeneric = false; return; }
      if (start) {
        const next = Wire.parse(JSON.stringify(this.detail));
        const nextConversation = Wire.object(next, 'conversation'); nextConversation['start_position'] = start;
        next['conversation'] = nextConversation; this.detail = next;
      }
      await this.refreshMessagePage(owner, start, false);
      if (this.owns(owner)) await this.syncOutboundSenders();
    } catch (error) { if (this.owns(owner)) this.error = this.errorCode(error as Error); }
    finally { if (this.owns(owner)) this.detailLoading = false; }
  }

  private async resolveReferencePosition(owner: OwnerSnapshot, source: string, account: string, row: ResourceRow): Promise<string> {
    const data = row.data(), first = Wire.text(data, 'message_id', row.session), second = Wire.text(data, 'anchor');
    const ids = [first, second].filter((value: string, index: number, values: string[]) => !!value && values.indexOf(value) === index);
    for (const id of ids) {
      if (!this.owns(owner)) return '';
      try {
        const result = await owner.repo.call('/api/v1/messaging/' + segment(source) + '/messages/' + segment(id) +
          managerQuery(owner.managerId, Wire.payload(['account'], [account])));
        if (!this.owns(owner)) return '';
        if (!this.messageAccountMatches(result, false)) return '';
        const message = Wire.object(result, 'message');
        if (Wire.text(message, 'id') !== id) continue;
        const position = Wire.text(message, 'position');
        if (/^\d{1,40}$/.test(position)) return position;
      } catch (_) { if (!this.owns(owner)) return ''; }
    }
    return '';
  }

  setReplyDraft(value: string): void {
    this.generatedDraftSeq++;
    void this.writeReplyDraft(value);
  }

  private writeReplyDraft(value: string): Promise<string> {
    if (!this.draftReady || !this.selectedKey) return Promise.resolve('');
    this.draftCommitSeq++;
    this.replyDraft = value;
    this.replyTargetChanged = this.replyChangesStale();
    return this.saveReplyEdit();
  }

  private saveReplyEdit(): Promise<string> {
    if (!this.draftReady || !this.selectedKey || !this.replyStore) return Promise.resolve('');
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (_) { this.error = 'request_updated'; return Promise.resolve('request_updated'); }
    return this.persistDraft(owner, this.selected, this.replyDraft, true);
  }

  private replyConflictChanged(store: InboxDraftStore): void {
    if (this.replyStore !== store) return;
    const previous = this.replyDraftChoices.length;
    this.replyDraftChoices = store.replyChoices();
    if (this.replyDraftChoices.length || !previous || !this.client?.connected) return;
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (_) { this.error = 'request_updated'; return; }
    if (this.draftStorageKey(owner, this.selected) === store.key) {
      this.replyReload = this.restoreDraft(owner, this.selected);
    }
  }

  async chooseReplyDraft(choice: InboxReplyChoice): Promise<boolean> {
    const store = this.replyStore;
    if (!store || !this.replyDraftChoices.includes(choice) || this.choosingReplyDraft) return false;
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (_) { this.error = 'request_updated'; return false; }
    if (!this.owns(owner) || this.draftStorageKey(owner, this.selected) !== store.key) return false;
    this.choosingReplyDraft = true;
    try {
      if (!await store.chooseReply(choice)) return false;
      await this.replyReload;
      if (!this.owns(owner) || this.replyStore !== store) return false;
      this.error = '';
      return !this.replyDraftChoices.length && this.draftReady;
    } catch (error) {
      if (this.owns(owner)) this.error = (error as Error).message === 'request_updated' ? 'request_updated' : 'draft_save_failed';
      return false;
    } finally {
      if (this.replyStore === store) this.choosingReplyDraft = false;
    }
  }

  replyChangesStale(): boolean {
    return this.pendingReplyChanges.length > 0 && this.replyChangesTarget !== this.replyTargetSnapshot();
  }

  private ownsReplyDraft(owner: OwnerSnapshot, row: ResourceRow): boolean {
    const store = this.replyStore;
    return !!store && store.valid() && store.hasBaseline() && store.key === this.draftStorageKey(owner, row) &&
      !this.replyDraftChoices.length && store.edits.current(this.replyRevision);
  }

  private async persistDraft(owner: OwnerSnapshot, row: ResourceRow, text: string, editing: boolean = false): Promise<string> {
    const store = this.replyStore;
    if (!store || !store.valid() || store.key !== this.draftStorageKey(owner, row) || !this.ownsScope(owner)) return '';
    if (!editing && !this.ownsReplyDraft(owner, row)) return '';
    const target = targetRevision(row, this.detail), threadRoot = this.referenceMode ? this.threadRoot : '';
    const payload = buildInboxReplyDraftPayload({
      text,
      targetRevision: target,
      replyTo: this.threadReplyTo,
      thread: this.threadReply,
      threadRoot,
      mentions: text && this.replyMentions.length > 0 ? this.replyMentions : []
    });
    if (this.pendingReplyChanges.length) {
      payload['agent'] = Wire.payload(['changes'], [buildReplyDocChangesPayload(this.pendingReplyChanges)]);
      payload['changes_target'] = this.replyChangesTarget;
    }
    const raw = JSON.stringify(payload);
    const hadBaseline = store.hasBaseline();
    const saving = editing ? store.editReply(this.replyRevision, this.replyEditorId, raw) : store.saveReplyState(raw);
    if (editing && hadBaseline) this.replyRevision = store.edits.capture();
    const revision = this.replyRevision;
    const current = (): boolean => this.owns(owner) && this.replyStore === store && this.replyRevision === revision;
    const write = saving.then((): string => {
      if (current()) {
        this.detailTargetRevision = target;
        if (this.error === 'draft_save_failed') this.error = '';
      }
      return '';
    }, (failure: Error): string => {
      const code = failure.message === 'request_updated' ? 'request_updated' : 'draft_save_failed';
      if (current()) this.error = code;
      return code;
    });
    this.draftWrite = Promise.all([this.draftWrite, write]).then((): void => undefined);
    return await write;
  }

  async applyGeneratedDraft(
    row: ResourceRow | undefined,
    expectedItemId: string,
    text: string,
    changes: InboxDocChange[],
    stillCurrent?: () => boolean,
    preview?: InboxReplyPreview
  ): Promise<string> {
    if (!this.active || !row || !row.id) return '';
    if (preview && (!preview.current() || this.selected.key() !== row.key())) return '';
    if (expectedItemId && row.id !== expectedItemId) return '';
    if (stillCurrent && !stillCurrent()) return '';
    const alreadySelected = !!this.selectedKey && this.selected.key() === row.key() && this.selected.id === row.id;
    if (alreadySelected && !this.draftReady) return '';
    const startClient = this.client;
    const startScope = startClient ? startClient.scope() : '';
    const startGen = startClient ? startClient.connectionGeneration() : 0;
    const draftSeq = ++this.generatedDraftSeq;
    let expectedRevision = this.revision;
    if (!alreadySelected) {
      await this.openRow(row);
      expectedRevision = expectedRevision + 1;
    }
    if (!this.active ||
      draftSeq !== this.generatedDraftSeq ||
      this.revision !== expectedRevision ||
      this.client !== startClient ||
      !this.client ||
      this.client.scope() !== startScope ||
      this.client.connectionGeneration() !== startGen ||
      (stillCurrent && !stillCurrent()) ||
      !this.selectedKey ||
      this.selected.key() !== row.key() ||
      this.selected.id !== row.id ||
      (expectedItemId && this.selected.id !== expectedItemId) ||
      !this.draftReady) {
      return '';
    }
    if (preview) this.replyMentions = preview.mentions.slice();
    this.pendingReplyChanges = changes.slice();
    this.replyChangesTarget = changes.length ? this.replyTargetSnapshot() : '';
    return await this.writeReplyDraft(text);
  }

  private async loadDetail(parent: OwnerSnapshot, row: ResourceRow): Promise<boolean> {
    if (isTodoReference(row)) { await this.loadReference(parent, row); return this.owns(parent); }
    if (!this.owns(parent)) return false;
    const owner = this.capture(row);
    owner.detailRequest = ++this.detailRequest;
    this.draftRestoreRequest++;
    owner.detailEntry = this.selected;
    try {
      const result = await owner.repo.call(this.targetPath(row));
      if (!this.owns(owner)) return false;
      const item = Wire.object(result, 'item'); const data = Object.keys(item).length ? item : result;
      const updated = this.detailRow(data, row);
      if (updated.id && updated.id !== row.id) { this.error = 'identity_changed'; return true; }
      updated.id = row.id; this.selected = updated; this.selectedKey = updated.key(); this.detail = data;
      owner.detailEntry = this.selected;
      this.syncDetailProjection(data);
      const topKbChat = Wire.object(result, 'kb_chat');
      this.kbChat = Object.keys(topKbChat).length ? topKbChat : Wire.object(data, 'kb_chat');
      const nextTargetRevision = targetRevision(updated, data);
      if (this.detailTargetRevision) this.replyTargetChanged = this.detailTargetRevision !== nextTargetRevision;
      this.detailTargetRevision = nextTargetRevision;
      this.items = updateResourceList(this.items, updated);
      this.error = '';
      if (this.isLocalInboxRow(updated) && (!this.itemTree || this.itemTree.node.id !== row.id || this.itemTree.node.kind !== 'inbox')) {
        void this.loadTree('inbox', row.id, updated);
      }
      const source = itemSource(updated, data);
      const conversation = genericConversation(data, updated);
      const deferredAccount = !!Wire.text(conversation, 'id') && !Wire.text(data, 'account') &&
        !Wire.text(conversation, 'account');
      if (!deferredAccount && (!this.draftReady || this.replyStore?.key !== this.draftStorageKey(owner, updated))) {
        await this.restoreDraft(owner, updated);
        if (!this.owns(owner)) return false;
      }
      if (source === 'mail') {
        if (this.mailAllowed(owner.client)) await this.loadMail(owner, updated, data);
        else this.mailMessages = [];
      }
      else if (Object.keys(genericConversation(data, updated)).length || Object.keys(Wire.object(data, 'lark')).length) await this.loadConversation(owner, updated, data);
      const accountResolved = !!this.currentAccount || (!this.error && !this.sourceCapabilities.includes('accounts'));
      if (this.owns(owner) && deferredAccount && accountResolved &&
        (!this.draftReady || this.replyStore?.key !== this.draftStorageKey(owner, updated))) await this.restoreDraft(owner, updated);
      if (this.owns(owner)) await this.syncOutboundSenders();
      return this.owns(owner);
    } catch (error) {
      if (this.owns(owner)) { this.error = this.errorCode(error as Error); return true; }
      return false;
    }
    finally { if (owner.detailRequest === this.detailRequest && this.owns(parent)) this.detailLoading = false; }
  }

  async refreshDetail(): Promise<void> {
    if (!this.selectedKey) return;
    if (this.referenceMode) { await this.refreshConversation(); return; }
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (error) { this.error = error instanceof Error ? error.message : 'offline'; return; }
    this.detailLoading = true; await this.loadDetail(owner, this.selected);
  }

  private async loadMail(owner: OwnerSnapshot, row: ResourceRow, detail: Record<string, Object>): Promise<void> {
    const mail = Wire.object(detail, 'mail'), account = Wire.text(mail, 'account_id'), mailbox = Wire.text(mail, 'mailbox', 'INBOX');
    const uids = numberArray(mail, 'uids');
    if (!account || !uids.length) { if (this.owns(owner)) this.error = 'mail_detail_unavailable'; return; }
    const messages: InboxMailMessage[] = [];
    for (const uid of uids) {
      if (!this.owns(owner)) return;
      const path = '/api/v1/mail/messages/' + segment(account) + '/' + String(uid) + managerQuery(owner.managerId, Wire.payload(['mailbox'], [mailbox]));
      const result = await owner.repo.call(path);
      if (!this.owns(owner)) return;
      const message = Wire.object(result, 'message');
      if (Object.keys(message).length) messages.push(new InboxMailMessage(message));
    }
    if (!this.owns(owner)) return;
    this.mailMessages = messages; this.showOriginal = true;
    this.mailReadUids = messages.filter((item: InboxMailMessage) => Wire.bool(item.data(), 'seen')).map((item: InboxMailMessage) => item.uid);
  }

  async markMailVisible(uid: number): Promise<void> {
    if (!this.isMail() || !this.mailAllowed() || this.mailReadUids.includes(uid) || !Number.isSafeInteger(uid) || uid <= 0) return;
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (_) { return; }
    const mail = Wire.object(this.detail, 'mail'), mailbox = Wire.text(mail, 'mailbox', 'INBOX'), account = Wire.text(mail, 'account_id');
    if (!account || !numberArray(mail, 'uids').includes(uid)) return;
    try {
      await owner.repo.call('/api/v1/mail/messages/' + segment(account) + '/' + String(uid) + '/flags' + managerQuery(owner.managerId), 'POST', Wire.payload(['mailbox', 'seen'], [mailbox, true]));
      if (!this.owns(owner)) return;
      this.mailReadUids = this.mailReadUids.concat([uid]);
    } catch (error) { if (this.owns(owner)) this.error = this.errorCode(error as Error); }
  }

  async downloadMailAttachment(message: InboxMailMessage, attachment: Record<string, Object>): Promise<InboxAttachmentContent> {
    const owner = this.capture();
    const id = Wire.text(attachment, 'id'), name = Wire.text(attachment, 'filename', 'attachment'), declaredMime = Wire.text(attachment, 'mime');
    const mime = declaredMime || 'application/octet-stream';
    const size = Wire.number(attachment, 'size');
    if (!id || !Number.isSafeInteger(size) || size < 0 || size > INBOX_MAX_MAIL_ATTACHMENT_BYTES || !message.accountId || !Number.isSafeInteger(message.uid) || message.uid <= 0) throw new Error('attachment_limit');
    const path = '/api/v1/mail/messages/' + segment(message.accountId) + '/' + String(message.uid) + '/attachments/' + segment(id) + managerQuery(owner.managerId, Wire.payload(['mailbox'], [message.mailbox]));
    const response = await owner.repo.transport.requestBytes(path, 'GET');
    if (!this.owns(owner) || response.data.byteLength > INBOX_MAX_MAIL_ATTACHMENT_BYTES || size > 0 && response.data.byteLength !== size) throw new Error('attachment_changed');
    const actualMime = extractAttachmentMime(response.contentType);
    if (declaredMime && actualMime && declaredMime.toLowerCase() !== actualMime) throw new Error('attachment_mime_changed');
    return { data: response.data, name: name, mime: actualMime || mime };
  }

  async downloadMessageMedia(media: string, name: string = 'attachment', expectedMime: string = ''): Promise<InboxAttachmentContent> {
    const owner = this.capture();
    const path = buildMessageMediaPath(this.currentIsGeneric, this.currentSource, this.currentAccount, owner.managerId, media);
    if (!path) throw new Error('media_unsupported');
    const response = await owner.repo.transport.requestBytes(path, 'GET');
    if (!this.owns(owner)) throw new Error('request_updated');
    if (!response.data.byteLength || response.data.byteLength > INBOX_MAX_MAIL_ATTACHMENT_BYTES) throw new Error('attachment_limit');
    const actualMime = extractAttachmentMime(response.contentType);
    if (!actualMime || expectedMime && expectedMime.toLowerCase() !== actualMime) throw new Error('attachment_mime_changed');
    if (actualMime.startsWith('image/') && response.data.byteLength > INBOX_MAX_IMAGE_UPLOAD_BYTES) throw new Error('attachment_limit');
    return { data: response.data, name: name, mime: actualMime };
  }

  private async loadConversation(owner: OwnerSnapshot, row: ResourceRow, detail: Record<string, Object>, loadMessages: boolean = true): Promise<void> {
    const conversation = genericConversation(detail, row), lark = Wire.object(detail, 'lark');
    let source = Wire.text(conversation, 'source'), conversationId = Wire.text(conversation, 'id');
    let account = Wire.text(conversation, 'account');
    const generic = !!source && !!conversationId && !!this.client && this.client.features.includes('messaging');
    const legacyLark = source === 'lark' || !conversationId && !!Wire.text(lark, 'feed_id');
    if (!generic && !conversationId && legacyLark) { source = 'lark'; conversationId = Wire.text(lark, 'feed_id'); account = Wire.text(lark, 'ol_account'); }
    if (!source || !conversationId) return;
    if (!generic && !legacyLark) { this.error = 'messaging_source_unavailable'; return; }
    this.currentSource = source; this.currentConversation = conversationId; this.currentAccount = account;
    this.currentIsGeneric = generic;
    if (generic) {
      if (!this.owns(owner)) return;
      const sourceList = await owner.repo.call('/api/v1/messaging' + managerQuery(owner.managerId));
      if (!this.owns(owner)) return;
      this.sourceDefinitions = Wire.rows(sourceList, 'sources');
      const definition = this.sourceDefinitions.find((item: Record<string, Object>) => Wire.text(item, 'id') === source);
      if (!definition) { this.error = 'messaging_source_unavailable'; return; }
      this.sourceCapabilities = Wire.strings(definition, 'capabilities');
      if (this.sourceCapabilities.includes('accounts')) {
        const accounts = await owner.repo.call('/api/v1/messaging/' + segment(source) + '/accounts' + managerQuery(owner.managerId));
        if (!this.owns(owner)) return;
        const values = Wire.rows(accounts, 'accounts'), defaultId = Wire.text(accounts, 'default');
        const accountId = account || defaultId;
        const accountRecord = values.find((item: Record<string, Object>) => Wire.text(item, 'id') === accountId);
        if (!accountId || !accountRecord) { this.error = 'account_changed'; return; }
        this.currentAccount = accountId;
        this.currentAccountName = Wire.text(accountRecord, 'name', Wire.text(accountRecord, 'email', accountId));
        if (isTodoReference(row)) {
          const resolved = Wire.parse(JSON.stringify(this.detail));
          resolved['account'] = accountId;
          const resolvedConversation = Wire.object(resolved, 'conversation'); resolvedConversation['account'] = accountId;
          resolved['conversation'] = resolvedConversation; this.detail = resolved;
        }
      }
      this.sourceStatus = await owner.repo.call('/api/v1/messaging/' + segment(source) + '/status' + managerQuery(owner.managerId, Wire.payload(['account'], [this.currentAccount])));
      if (!this.owns(owner)) return;
      this.sourceMe = await owner.repo.call('/api/v1/messaging/' + segment(source) + '/me' + managerQuery(owner.managerId, Wire.payload(['account'], [this.currentAccount])));
      if (!this.owns(owner)) return;
      if (!this.messageAccountMatches(this.sourceMe, false)) return;
      const meAccount = Wire.text(this.sourceMe, 'account', this.currentAccount);
      if (this.currentAccount && meAccount !== this.currentAccount) { this.error = 'account_changed'; return; }
      if (!this.currentAccountName) this.currentAccountName = Wire.text(this.sourceStatus, 'name', Wire.text(this.sourceMe, 'name', Wire.text(row.data(), 'account_name')));
      if (this.sourceCapabilities.includes('reactions')) {
        const quick = await owner.repo.call('/api/v1/messaging/' + segment(source) + '/reactions/quick' + managerQuery(owner.managerId, Wire.payload(['account'], [this.currentAccount])));
        if (!this.owns(owner)) return;
        this.quickReactions = Wire.strings(quick, 'keys').slice(0, 8);
      }
      if (loadMessages) await this.refreshMessagePage(owner, Wire.text(conversation, 'start_position'), Wire.bool(conversation, 'topic'));
    } else {
      this.sourceCapabilities = Wire.strings(Wire.object(detail, 'capabilities'), 'capabilities');
      const start = Wire.text(lark, 'start_position');
      const topic = Wire.bool(lark, 'is_topic');
      if (loadMessages) await this.refreshMessagePage(owner, start, topic);
    }
  }

  private messagePageScope(): string {
    return JSON.stringify([this.currentIsGeneric, this.currentSource, this.currentConversation, this.currentAccount]);
  }

  private retireVisibleRead(): void {
    if (this.readTimer !== -1) clearTimeout(this.readTimer);
    this.readTimer = -1;
    this.visibleReadTarget = '';
    this.visibleReadOwner = undefined;
    this.visibleReadIds = [];
    this.visibleReadPositions = {};
    this.visibleReadBadges = {};
  }

  private messagePagePath(owner: OwnerSnapshot, root: string, before: string, start: string, topic: boolean): string {
    return buildInboxMessagePagePath({
      isGeneric: this.currentIsGeneric,
      source: this.currentSource,
      conversation: this.currentConversation,
      account: this.currentAccount,
      managerId: owner.managerId,
      root,
      before,
      start,
      topic
    });
  }

  private applyMessagePage(result: Record<string, Object>, before: string): void {
    if (!before) {
      this.retireVisibleRead();
      this.messageViewport++;
    }
    const page = Wire.rows(result, 'messages').map((item: Record<string, Object>) => new InboxMessage(item, this.messageViewport));
    const existing: InboxMessage[] = before ? this.feedMessages : [];
    const seen = new Set<string>(existing.map((item: InboxMessage) => item.id));
    const fresh: InboxMessage[] = [];
    for (const item of page) {
      if (!item.id || seen.has(item.id)) continue;
      seen.add(item.id);
      fresh.push(item);
    }
    this.feedMessages = fresh.concat(existing);
    if (!before) this.isTopicList = !this.threadRoot && (Wire.bool(result, 'topic') ||
      fresh.some((item: InboxMessage) => Wire.text(item.data(), 'thread_kind') === 'topic'));
    // Extensions may use an opaque cursor or decimal positions larger than
    // a safe JS integer. Both must pass through without numeric conversion.
    const oldest = page.find((item: InboxMessage) => /^\d+$/.test(item.position));
    const cursor = Wire.text(result, 'older_cursor') || Wire.text(result, 'older_before') || oldest?.position || '';
    this.feedHasOlder = Wire.bool(result, 'has_older') && !!cursor && cursor !== before;
    this.feedBefore = this.feedHasOlder ? cursor : '';
  }

  private bindThreadRoot(): void {
    this.threadReplyTo = this.currentThreadCanReply && this.threadScope === this.messagePageScope() &&
      this.canReplyReferenceThread() ? this.threadRoot : '';
    this.threadReply = !!this.threadReplyTo;
  }

  private async refreshMessagePage(owner: OwnerSnapshot, start: string, topic: boolean): Promise<void> {
    if (this.threadRoot && this.threadScope !== this.messagePageScope()) {
      this.retireVisibleRead();
      this.threadRoot = ''; this.threadScope = '';
      this.threadReplyTo = ''; this.threadReply = false;
      this.replyTargetChanged = true;
    }
    await this.readMessagePage(owner, this.threadRoot, '', start, topic, this.currentThreadCanReply);
  }

  private async readMessagePage(owner: OwnerSnapshot, root: string, before: string, start: string,
    topic: boolean, rootAllowed: boolean, opening: boolean = false): Promise<void> {
    if (!this.owns(owner)) return;
    const ticket = ++this.messagePageRequest, scope = this.messagePageScope();
    const current = (): boolean => this.owns(owner) && this.messagePageRequest === ticket &&
      this.messagePageScope() === scope && this.threadRoot === root;
    const path = this.messagePagePath(owner, root, before, start, topic);
    this.feedLoading = true;
    try {
      const result = await owner.repo.call(path);
      if (!current() || !this.messageAccountMatches(result, !this.currentIsGeneric)) return;
      const returned = Wire.object(result, 'root'), rootId = Wire.text(returned, 'id');
      if ((rootId && rootId !== root) || (this.isThreadReference() && !before && rootId !== this.currentThreadRootMessage)) {
        this.error = 'inbox_reference_changed';
        return;
      }
      this.applyMessagePage(result, before);
      if (root && !before) {
        this.currentThreadCanReply = rootAllowed && (!this.currentIsGeneric || Wire.bool(returned, 'can_reply', true));
        if (this.isThreadReference()) this.referenceThreadLoaded = true;
        if (opening || this.threadReplyTo === root) {
          this.bindThreadRoot();
        } else if (this.threadReplyTo) {
          const chosen = this.feedMessages.find((row: InboxMessage) => row.id === this.threadReplyTo);
          if (!chosen || !Wire.bool(chosen.data(), 'can_reply', true)) {
            this.threadReplyTo = ''; this.threadReply = false; this.replyTargetChanged = true;
          }
        }
        await this.syncOutboundSenders();
      }
    } catch (error) {
      if (current()) this.error = this.errorCode(error as Error);
    } finally {
      if (this.messagePageRequest === ticket) this.feedLoading = false;
    }
  }

  private messageAccountMatches(result: Record<string, Object>, legacy: boolean): boolean {
    if (!legacy && this.currentIsGeneric && this.capability('accounts') && Wire.text(result, 'account') !== this.currentAccount) {
      this.error = 'account_changed'; return false;
    }
    return true;
  }

  async loadOlder(): Promise<void> {
    if (!this.feedHasOlder || this.feedLoading || !this.selectedKey || !this.feedBefore || !this.currentConversation) return;
    await this.readMessagePage(this.capture(), this.threadRoot, this.feedBefore, '', this.isTopicList, this.currentThreadCanReply);
  }

  async openThread(message: InboxMessage): Promise<void> {
    const openingReference = this.isThreadReference() && this.currentThreadRootMessage === message.id && !!this.currentConversation;
    if (!this.selectedKey || !message.id || (!this.hasConversation() && !openingReference)) return;
    if (this.currentIsGeneric && !(this.capability('threads') || this.capability('topics'))) return;
    const owner = this.capture();
    const allowed = this.isThreadReference() ? this.currentThreadCanReply :
      !this.currentIsGeneric || Wire.bool(message.data(), 'can_reply', true);
    if (this.isThreadReference()) this.referenceThreadLoaded = false;
    this.retireVisibleRead();
    this.threadScope = this.messagePageScope();
    this.threadRoot = message.id;
    this.currentThreadCanReply = false;
    this.threadReplyTo = ''; this.threadReply = false;
    this.feedMessages = []; this.feedBefore = ''; this.feedHasOlder = false;
    await this.readMessagePage(owner, message.id, '', '', false, allowed, true);
  }

  async closeThread(): Promise<void> {
    if (!this.threadRoot || !this.selectedKey || !this.currentConversation) return;
    const owner = this.capture();
    const start = Wire.text(Wire.object(this.detail, 'conversation'), 'start_position', Wire.text(Wire.object(this.detail, 'lark'), 'start_position'));
    this.retireVisibleRead();
    this.threadRoot = ''; this.threadScope = ''; this.threadReplyTo = ''; this.threadReply = false;
    this.feedMessages = []; this.feedBefore = ''; this.feedHasOlder = false;
    await this.readMessagePage(owner, '', '', start, false, true);
    if (this.owns(owner) && !this.threadRoot) await this.syncOutboundSenders();
  }

  async markMessageVisible(message: InboxMessage): Promise<void> {
    if (message.viewport !== this.messageViewport || (this.currentIsGeneric && !this.capability('read')) ||
      !this.hasConversation() || !message.id || !message.position || message.mine || ['pending', 'failed'].includes(message.state)) return;
    let owner: OwnerSnapshot; try { owner = this.capture(); } catch (_) { return; }
    const target = JSON.stringify([owner.scope, owner.generation, owner.pageRevision, owner.rowKey, this.currentSource,
      this.currentConversation, this.currentAccount, this.threadRoot, this.messageViewport]);
    if (this.visibleReadTarget !== target) {
      this.visibleReadTarget = target; this.visibleReadOwner = owner; this.visibleReadIds = []; this.visibleReadPositions = {}; this.visibleReadBadges = {};
    }
    if (!this.visibleReadIds.includes(message.id)) this.visibleReadIds = this.visibleReadIds.concat([message.id]);
    const positions: Record<string, string> = {};
    Object.keys(this.visibleReadPositions).forEach((id: string) => positions[id] = this.visibleReadPositions[id]);
    positions[message.id] = message.position; this.visibleReadPositions = positions;
    const badges: Record<string, number> = {};
    Object.keys(this.visibleReadBadges).forEach((id: string) => badges[id] = this.visibleReadBadges[id]);
    badges[message.id] = Wire.number(message.data(), 'badge_count'); this.visibleReadBadges = badges;
    if (this.readTimer !== -1) clearTimeout(this.readTimer);
    this.readTimer = setTimeout(() => {
      this.readTimer = -1;
      this.flushVisibleRead(target).catch((error: Error) => { if (this.active && this.visibleReadTarget === target) this.error = this.errorCode(error); });
    }, 300);
  }

  private async flushVisibleRead(target: string): Promise<void> {
    if (!this.hasConversation() || this.visibleReadTarget !== target || !this.visibleReadIds.length) return;
    if (this.currentIsGeneric && !this.capability('read')) { this.retireVisibleRead(); return; }
    const owner = this.visibleReadOwner;
    if (!owner || !this.owns(owner) || owner.rowKey !== this.selected.key()) return;
    const source = this.currentSource, conversation = this.currentConversation, account = this.currentAccount, generic = this.currentIsGeneric;
    const plan = computeInboxReadFlushPlan(this.visibleReadIds, this.visibleReadPositions, 100);
    const ids = plan.ids, sentPositions = plan.sentPositions;
    const position = plan.position, positionId = plan.positionId;
    if (!position) return;
    const path = generic ? '/api/v1/messaging/' + segment(source) + '/conversations/' + segment(conversation) + '/read' + managerQuery(owner.managerId, Wire.payload(['account'], [account]))
      : '/api/v1/lark/conversations/' + segment(conversation) + '/read' + managerQuery(owner.managerId, Wire.payload(['ol_account'], [account]));
    const numeric = Number(position);
    if (!generic && !Number.isSafeInteger(numeric)) throw new Error('read_position_unsafe');
    const body: Record<string, Object> = Wire.payload(['position', 'message_ids'], [generic ? position : numeric, ids]);
    if (!generic) body['badge_count'] = this.visibleReadBadges[positionId] || 0;
    await owner.repo.call(path, 'POST', body);
    if (!this.owns(owner) || target !== this.visibleReadTarget) return;
    const remaining: string[] = [], positions: Record<string, string> = {}, badges: Record<string, number> = {};
    this.visibleReadIds.forEach((id: string) => {
      if (ids.includes(id) && this.visibleReadPositions[id] === sentPositions[id]) return;
      remaining.push(id); positions[id] = this.visibleReadPositions[id] || ''; badges[id] = this.visibleReadBadges[id] || 0;
    });
    this.visibleReadIds = remaining; this.visibleReadPositions = positions; this.visibleReadBadges = badges;
    if (!remaining.length) { this.visibleReadTarget = ''; this.visibleReadOwner = undefined; }
    else {
      this.readTimer = setTimeout(() => {
        this.readTimer = -1; this.flushVisibleRead(target).catch((error: Error) => { if (this.owns(owner)) this.error = this.errorCode(error); });
      }, 0);
    }
  }

  private async readCurrentMe(owner: OwnerSnapshot): Promise<Record<string, Object>> {
    const result = await owner.repo.call('/api/v1/messaging/' + segment(this.currentSource) + '/me' + managerQuery(owner.managerId, Wire.payload(['account'], [this.currentAccount])));
    if (!this.owns(owner)) throw new Error('request_updated');
    const account = Wire.text(result, 'account', this.currentAccount);
    if (this.currentAccount && account !== this.currentAccount) throw new HttpFailure(409, 'account_changed');
    if (!Wire.text(result, 'user_id')) throw new HttpFailure(403, 'unknown_sender');
    return result;
  }

  async setThreadReply(value: string, replyTo: string = this.threadReplyTo, thread: boolean = this.threadReply): Promise<void> {
    if (this.isThreadReference()) { replyTo = this.currentThreadRootMessage; thread = true; }
    this.replyDraft = value; this.threadReplyTo = replyTo; this.threadReply = thread;
    if (this.draftReady && this.selectedKey) this.setReplyDraft(value);
  }

  setThreadTarget(replyTo: string, thread: boolean = false): void {
    if (!this.currentIsGeneric) return;
    if (this.isThreadReference()) {
      if (!this.referenceThreadLoaded || !this.currentThreadRootMessage) return;
      replyTo = this.currentThreadRootMessage; thread = true;
    }
    if (replyTo) {
      const target = this.feedMessages.find((item: InboxMessage) => item.id === replyTo);
      if (!target || !this.canReplyToMessage(target)) return;
    }
    this.threadReplyTo = replyTo; this.threadReply = !!replyTo && thread;
    if (this.draftReady) this.setReplyDraft(this.replyDraft);
    void this.syncOutboundSenders();
  }

  async sendConversation(
    text: string,
    replyTo: string = this.threadReplyTo,
    thread: boolean = this.threadReply,
    mentionsOverride?: readonly RawMentionInput[]
  ): Promise<boolean> {
    const value = text.trim();
    const cleanReplyTo = (replyTo || '').trim();
    const effectiveThread = !!cleanReplyTo && thread;
    if (this.hasUncertainGenericSend() || this.writeState === 'unknown') {
      this.writeState = 'unknown';
      this.error = 'result_unknown';
      return false;
    }
    if (this.threadRoot && (cleanReplyTo !== this.threadReplyTo || effectiveThread !== this.threadReply)) {
      this.error = 'request_updated'; return false;
    }
    if (this.isThreadReference() && (cleanReplyTo !== this.currentThreadRootMessage || !effectiveThread)) { this.error = 'write_unsupported'; return false; }
    const senderState = this.outboundSenderState();
    if (senderState.loading || !senderState.canSend) {
      this.error = senderState.loading ? 'outbound_sender_loading' : senderState.loadFailed ? 'outbound_sender_load_failed' : 'invalid_sender_selection';
      return false;
    }
    if (!value || !this.canSendGeneric() || !this.currentConversation) { this.error = 'write_unsupported'; return false; }
    const owner = this.capture(), source = this.currentSource, conversation = this.currentConversation, account = this.currentAccount;
    if (!this.ownsReplyDraft(owner, this.selected)) { this.error = 'request_updated'; return false; }
    const opKey = JSON.stringify(['msg', owner.scope, owner.managerId, source, conversation, account]);
    const clientId = this.uncertainClientIds.get(opKey) || util.generateRandomUUID();
    const cleanMentions = mentionsOverride !== undefined ? sanitizeOutboundMentions(mentionsOverride) : this.replyMentions.slice();
    const useOutbound = isAlternateMessagingSender(senderState, source);
    const senderTarget = this.activeSenderTarget();
    // The confirmation precedes account lookup. A successor entered during
    // that lookup belongs to a different revision even before transport starts.
    const delivery = this.replyStore;
    if (!delivery || !delivery.beginReplyDelivery(clientId, this.replyRevision)) {
      this.error = 'request_updated'; return false;
    }
    this.writeOutbound = false; this.writeState = 'sending'; this.error = '';
    let path = '';
    let body: Record<string, Object> = {};
    if (useOutbound) {
      path = buildMessagingOutboundPath(source, conversation, owner.managerId);
      body = buildMessagingOutboundBody(clientId, value, senderState.effectiveKey, cleanReplyTo, effectiveThread, cleanMentions, account);
    } else {
      let me: Record<string, Object>;
      try { me = await this.readCurrentMe(owner); }
      catch (error) {
        await delivery.finishReplyDelivery(clientId, 'failed');
        if (this.owns(owner)) { this.error = this.errorCode(error as Error); this.writeState = 'failed'; }
        return false;
      }
      if (!this.owns(owner)) { await delivery.finishReplyDelivery(clientId, 'failed'); return false; }
      body = Wire.payload(['client_id', 'text', 'expect_user'], [clientId, value, Wire.text(me, 'user_id')]);
      if (cleanReplyTo) {
        body['reply_to'] = cleanReplyTo;
        if (effectiveThread) body['thread'] = true;
      }
      if (cleanMentions.length > 0) body['mentions'] = wireMentionsPayload(cleanMentions);
      path = '/api/v1/messaging/' + segment(source) + '/conversations/' + segment(conversation) + '/messages' + managerQuery(owner.managerId, Wire.payload(['account'], [account]));
    }
    let acknowledged = false;
    try {
      await owner.repo.call(path, 'POST', body, clientId, () => this.admitWrite(owner));
      acknowledged = true;
      await delivery.finishReplyDelivery(clientId, 'sent');
      if (!this.owns(owner)) return false;
      this.clearUncertainClientId(opKey);
      this.writeState = 'sent';
      await this.refreshConversation();
      if (this.owns(owner)) await this.syncOutboundSenders();
      return this.owns(owner);
    } catch (error) {
      if (!acknowledged) await delivery.finishReplyDelivery(clientId, this.writeFailureState(error as Error));
      if (acknowledged) { if (this.owns(owner)) this.error = this.errorCode(error as Error); return this.owns(owner); }
      if (this.owns(owner)) {
        const failure = error as Error;
        const rawBody = failure instanceof HttpFailure ? failure.rawBody : '';
        const delivered = extractDeliveredState(rawBody);
        const ambiguous = isDeliveredUnknown(rawBody, failure instanceof HttpFailure && failure.resultUnknown);
        if (ambiguous) {
          this.setUncertainClientId(opKey, clientId);
          this.writeState = 'unknown';
          this.error = 'result_unknown';
        } else {
          this.writeState = this.writeFailureState(failure);
          this.error = this.errorCode(failure);
          const status = failure instanceof HttpFailure ? failure.status : 0;
          const code = failure instanceof HttpFailure ? failure.code : '';
          if (senderTarget && shouldInvalidateMessagingSenders(code, delivered, status, !!senderState.effectiveKey)) {
            this.sendersCache.invalidatePrefix(senderTarget.prefix);
            this.outboundSendersResolved = false;
            void this.syncOutboundSenders(true);
          }
        }
      }
      return false;
    }
  }

  async react(message: InboxMessage, key: string): Promise<boolean> {
    if (!this.canReact(message) || !message.id || !key) return false;
    const owner = this.capture(), old = Wire.rows(message.data(), 'reactions').find((item: Record<string, Object>) => Wire.text(item, 'key') === key);
    const remove = old && Wire.bool(old, 'mine');
    const path = this.currentIsGeneric ? '/api/v1/messaging/' + segment(this.currentSource) + '/messages/' + segment(message.id) + '/reactions' + managerQuery(owner.managerId, Wire.payload(['account'], [this.currentAccount]))
      : '/api/v1/lark/messages/' + segment(message.id) + '/reactions' + managerQuery(owner.managerId, Wire.payload(['ol_account'], [this.currentAccount]));
    try { await owner.repo.call(path, 'POST', Wire.payload(['key', 'remove'], [key, !!remove])); if (!this.owns(owner)) return false; await this.refreshConversation(); return this.owns(owner); }
    catch (error) { if (this.owns(owner)) this.error = this.errorCode(error as Error); return false; }
  }

  async refreshConversation(): Promise<void> {
    if (!this.currentConversation || !this.selectedKey) return;
    const owner = this.capture(), start = Wire.text(Wire.object(this.detail, 'conversation'), 'start_position', Wire.text(Wire.object(this.detail, 'lark'), 'start_position'));
    if (this.isThreadReference()) {
      if (!this.referenceThreadLoaded || !this.currentThreadRootMessage) return;
      const message = new InboxMessage(Wire.payload(['id', 'can_reply'], [this.currentThreadRootMessage, this.currentThreadCanReply]));
      await this.openThread(message); return;
    }
    if (this.referenceMode && this.threadRoot) { await this.openReferenceThread(owner, this.threadRoot); return; }
    await this.refreshMessagePage(owner, start, this.isTopicList);
  }

  private receiptEntry(receipt: Record<string, Object>): Record<string, Object> {
    return Wire.has(receipt, 'item') ? Wire.object(receipt, 'item') : receipt;
  }

  private acknowledgeEntry(row: ResourceRow, requireItem: boolean = false): (receipt: Record<string, Object>) => boolean {
    const expectedId = row.id;
    return (receipt: Record<string, Object>): boolean => {
      if ((requireItem && !Wire.has(receipt, 'item')) || !expectedId || Wire.text(this.receiptEntry(receipt), 'id') !== expectedId) {
        throw new HttpFailure(200, 'result_unknown', true);
      }
      return true;
    };
  }

  private async replyDeliveryChanged(store: InboxDraftStore, state: string, clearedRevision: number): Promise<void> {
    if (this.replyStore !== store) return;
    this.replySending = store.sendingReply();
    if (!this.active || !this.boundRepo || !this.client?.connected) return;
    if (state === 'unknown' || state === 'pending') {
      this.writeState = state;
      this.error = 'result_unknown';
      return;
    }
    if (state !== 'sent' && state !== 'draft_save_failed') return;
    // Only a reader displaying an obsolete version needs rehydrating. A
    // successor editor, including one with identical text, keeps its input.
    if (!store.edits.current(this.replyRevision)) {
      let owner: OwnerSnapshot;
      try { owner = this.capture(); } catch (_) { this.error = 'request_updated'; return; }
      if (this.draftStorageKey(owner, this.selected) !== store.key) return;
      this.generatedDraftSeq++;
      this.draftCommitSeq++;
      await this.restoreDraft(owner, this.selected, clearedRevision);
    }
    if (this.replyStore === store && state === 'draft_save_failed') this.error = state;
  }

  async replyInbox(
    text: string,
    confirmation: string,
    changesOverride?: InboxDocChange[],
    mentionsOverride?: readonly RawMentionInput[]
  ): Promise<boolean> {
    if (this.hasUncertainInboxReply() || this.writeState === 'unknown') {
      this.writeState = 'unknown';
      this.error = 'result_unknown';
      return false;
    }
    if (!this.canWrite()) return false;
    if (this.referenceMode) return false;
    const senderState = this.outboundSenderState();
    if (senderState.loading || !senderState.canSend) {
      this.error = senderState.loading ? 'outbound_sender_loading' : senderState.loadFailed ? 'outbound_sender_load_failed' : 'invalid_sender_selection';
      return false;
    }
    const value = text.trim();
    const changesToSend = changesOverride !== undefined ? changesOverride : this.pendingReplyChanges;
    const wireChanges = buildReplyDocChangesPayload(changesToSend);
    const cleanMentions = mentionsOverride !== undefined ? sanitizeOutboundMentions(mentionsOverride) : this.replyMentions.slice();
    if ((!value && !wireChanges.length) || !this.canReplyToItem()) { this.error = 'reply_unsupported'; return false; }
    if (!confirmation || confirmation !== this.replyConfirmationSnapshot(value)) { this.error = 'confirmation_required'; return false; }
    const row = this.selected, detail = this.detail, owner = this.capture(row);
    if (!this.ownsReplyDraft(owner, row) || this.replyChangesStale() ||
      JSON.stringify(wireChanges) !== JSON.stringify(buildReplyDocChangesPayload(this.pendingReplyChanges))) {
      this.error = 'request_updated';
      return false;
    }
    const opKey = JSON.stringify(['inbox', owner.scope, owner.managerId, row.id]);
    const clientId = this.uncertainClientIds.get(opKey) || util.generateRandomUUID();
    const senderTarget = this.activeSenderTarget();
    const body: Record<string, Object> = Wire.payload(['text', 'client_id'], [value, clientId]);
    if (senderState.effectiveKey) body['selected_sender'] = senderState.effectiveKey;
    if (wireChanges.length > 0) body['changes'] = wireChanges as Object;
    if (cleanMentions.length > 0) body['mentions'] = wireMentionsPayload(cleanMentions);
    const source = itemSource(row, detail), target = Wire.object(detail, 'reply_target');
    if (source === 'mail') {
      const uid = Wire.number(target, 'uid'), version = Wire.text(target, 'version');
      if (!Number.isSafeInteger(uid) || uid <= 0 || uid > 4294967295 || !version) { this.error = 'request_updated'; return false; }
      body['expected_uid'] = uid; body['expected_version'] = version;
    }
    const path = this.targetActionPath(row, 'reply');
    const sendDraftSeq = this.generatedDraftSeq, delivery = this.replyStore;
    if (!delivery || !delivery.beginReplyDelivery(clientId, this.replyRevision)) {
      this.error = 'request_updated'; return false;
    }
    this.writeOutbound = false; this.writeState = 'sending'; this.error = '';
    let acknowledged = false;
    try {
      const result = await owner.repo.call(path, 'POST', body, clientId, () => this.admitWrite(owner), false,
        this.acknowledgeEntry(row));
      acknowledged = true;
      await delivery.finishReplyDelivery(clientId, 'sent');
      if (!this.owns(owner)) return false;
      this.clearUncertainClientId(opKey);
      const data = this.receiptEntry(result);
      const updated = this.detailRow(data, row); this.selected = updated; this.selectedKey = updated.key(); this.detail = data;
      this.syncDetailProjection(data);
      this.items = updateResourceList(this.items, updated);
      this.writeState = 'sent';
      await this.syncOutboundSenders();
      return this.owns(owner);
    } catch (error) {
      if (!acknowledged) await delivery.finishReplyDelivery(clientId, this.writeFailureState(error as Error));
      if (acknowledged) { if (this.owns(owner)) this.error = this.errorCode(error as Error); return this.owns(owner); }
      if (!this.owns(owner)) return false;
      const failure = error as Error;
      const rawBody = failure instanceof HttpFailure ? failure.rawBody : '';
      const delivered = extractDeliveredState(rawBody);
      const ambiguous = isDeliveredUnknown(rawBody, failure instanceof HttpFailure && failure.resultUnknown);
      if (ambiguous) {
        this.setUncertainClientId(opKey, clientId);
        this.writeState = 'unknown';
        this.error = 'result_unknown';
        return false;
      }
      this.writeState = this.writeFailureState(failure);
      this.error = this.errorCode(failure);
      const status = failure instanceof HttpFailure ? failure.status : 0;
      const code = failure instanceof HttpFailure ? failure.code : '';
      if (senderTarget && shouldInvalidateInboxSenders(code, delivered, status, !!senderState.effectiveKey)) {
        this.sendersCache.invalidatePrefix(senderTarget.prefix);
        this.outboundSendersResolved = false;
        void this.syncOutboundSenders(true);
      }
      if (error instanceof HttpFailure && error.code === 'mail_reply_target_changed') {
        // A stale target is reread, but the retained text never gets submitted again without a new confirmation.
        await this.refreshDetail();
        if (this.owns(owner)) {
          if (this.generatedDraftSeq === sendDraftSeq) this.replyDraft = value;
          this.replyTargetChanged = true; this.writeState = 'target_changed';
        }
      }
      return false;
    }
  }

  async processInboxRow(row: ResourceRow): Promise<boolean> {
    const client = this.client;
    if (!client?.connected || !this.canWrite() || this.actionBusy || this.referenceMode || row.kind !== 'inbox' || !row.id) return false;
    // Swipe, row menu and keyboard commands all operate on the version the
    // user saw. A later list refresh must never supply a newer version.
    const target = this.itemTargetFor(row);
    if (!target.version?.trim() || (row.manager && row.manager !== client.profile.manager) ||
      (row.group && row.group !== client.profile.id)) { this.error = 'request_updated'; return false; }
    const nextDone = !this.isHandled(row);
    const reply = await this.doneBatch(nextDone, [target]);
    if (!reply || !this.settleBulkAction([target], reply, false)) return false;
    return reply.changed.length === 1;
  }

  async processInbox(): Promise<boolean> {
    if (!this.canWrite()) return false;
    if (this.referenceMode) return false;
    if (!this.selectedKey) return false;
    const row = this.selected, owner = this.capture(row), nextDone = !done(row), path = this.targetActionPath(row, 'done');
    this.writeOutbound = false; this.writeState = 'saving'; this.error = '';
    try {
      const result = await owner.repo.call(path, 'POST', Wire.payload(['done'], [nextDone]), '', () => this.admitWrite(owner), false, this.acknowledgeEntry(row));
      if (!this.owns(owner)) return false;
      const data = this.receiptEntry(result), updated = this.detailRow(data, row);
      this.selected = updated; this.selectedKey = updated.key(); this.detail = data; this.syncDetailProjection(data); this.items = updateResourceList(this.items, updated);
      this.doneItems = done(updated) ? updateResourceList(this.doneItems,updated) : this.doneItems.filter((row:ResourceRow) => row.key() !== updated.key());
      this.writeState = '';
      await this.syncOutboundSenders();
      return true;
    } catch (error) { if (this.owns(owner)) { this.writeState = this.writeFailureState(error as Error); this.error = this.errorCode(error as Error); } return false; }
  }

  async handoff(text: string): Promise<ResourceRow | undefined> {
    if (this.referenceMode) return undefined;
    if (!this.canWrite()) return undefined;
    const value = text.trim(); if (!value || !this.selectedKey) { this.error = 'text_required'; return undefined; }
    const row = this.selected, owner = this.capture(row), clientId = util.generateRandomUUID();
    const path = this.targetActionPath(row, 'handoff'); this.handoffBusy = true; this.writeOutbound = false; this.writeState = 'sending'; this.handoffDraft = value; this.error = '';
    try {
      const response = await owner.repo.call(path, 'POST', Wire.payload(['text', 'client_id'], [value, clientId]), clientId, () => this.admitWrite(owner), false, this.acknowledgeEntry(row, true));
      if (!this.owns(owner)) return undefined;
      this.writeState = 'handed_off'; this.handoffDraft = '';

      const acknowledgedItem = Wire.object(response, 'item');
      const acknowledgedId = Wire.text(acknowledgedItem, 'id');
      if (acknowledgedId === row.id) {
        const updated = this.detailRow(acknowledgedItem, row);
        updated.id = row.id; this.selected = updated; this.selectedKey = updated.key(); this.detail = acknowledgedItem;
        this.syncDetailProjection(acknowledgedItem);
        this.items = updateResourceList(this.items, updated);
      }

      let target = handoffConversation(Wire.object(response, 'session'), row.manager);
      if (target) return target;

      // The hand-off is acknowledged. Only recover the navigation target; a read failure must never make the
      // successful write look retryable.
      try {
        const refreshed = await owner.repo.call(this.targetPath(row));
        if (!this.owns(owner)) return undefined;
        const envelopeItem = Wire.object(refreshed, 'item');
        const detail = Object.keys(envelopeItem).length ? envelopeItem : refreshed;
        if (Wire.text(detail, 'id') === row.id) {
          const updated = this.detailRow(detail, row);
          updated.id = row.id; this.selected = updated; this.selectedKey = updated.key(); this.detail = detail;
          this.syncDetailProjection(detail);
          this.items = updateResourceList(this.items, updated);
          const handoffs = Wire.rows(detail, 'handoffs');
          target = handoffConversation(handoffs.length ? handoffs[handoffs.length - 1] : {}, row.manager);
        }
      } catch (_) {
        if (this.owns(owner)) this.error = 'inbox_handoff_target_unavailable';
        return undefined;
      }
      if (!target && this.owns(owner)) this.error = 'inbox_handoff_target_unavailable';
      return target;
    } catch (error) { if (this.owns(owner)) { this.writeState = this.writeFailureState(error as Error); this.error = this.errorCode(error as Error); } return undefined; }
    finally { if (this.owns(owner)) this.handoffBusy = false; }
  }

  private collectHandoffAgentRows(
    client: ClientModel,
    ownerId: string,
    defaultMgr: string,
    offers: InboxHandoffOffers
  ): InboxHandoffDestination[] {
    const rawMachines: ResourceRow[] = Array.isArray(client.machines) ? client.machines : [];
    const machineMap = new Map<string, InboxHandoffMachineInput>();
    for (const m of rawMachines) {
      const entry = buildHandoffMachineInput(m.id, m.title, m.manager, m.state, m.readData());
      if (entry) machineMap.set(entry.id, entry);
    }
    const rawSessions: ResourceRow[] = Array.isArray(client.sessions) ? client.sessions : [];
    const candidateAgents: InboxHandoffDestination[] = [];
    for (const s of rawSessions) {
      const sessionInput: InboxHandoffSessionInput = buildHandoffSessionInput(
        s.machine, s.session, s.id, s.manager, s.title, s.state, s.readData()
      );
      const dest = evaluateAgentHandoffDestination(
        sessionInput,
        machineMap.get(sessionInput.machine_id),
        ownerId,
        defaultMgr,
        offers
      );
      if (dest) candidateAgents.push(dest);
    }
    const rawPins = Wire.strings(Wire.object(Wire.parse(client.sidebarConfig || '{}'), 'pins'), 'sessions');
    return orderInboxHandoffDestinations(
      candidateAgents,
      rawPins,
      (dest: InboxHandoffDestination): string => dest.machine_id + '/' + dest.session_id
    );
  }

  private collectHandoffChatRows(
    client: ClientModel,
    offers: InboxHandoffOffers
  ): InboxHandoffDestination[] {
    const pinIds: string[] = typeof client.pinnedConversationIds === 'function' ? client.pinnedConversationIds() : [];
    const combined: InboxHandoffDestination[] = [];
    for (const c of offers.conversations) combined.push(c);
    for (const u of offers.unavailable) combined.push(u);
    return orderInboxHandoffDestinations(
      combined,
      pinIds,
      (dest: InboxHandoffDestination): string => dest.session_id
    );
  }

  private async readHandoffMemoryEntries(client: ClientModel): Promise<InboxHandoffMemoryReadResult> {
    if (typeof client.captureView !== 'function') return { ok: true, entries: [] };
    try {
      const raw = await client.captureView(INBOX_HANDOFF_MEMORY_KEY).read();
      return parseHandoffMemoryEntries(raw);
    } catch (_) {
      return { ok: false, entries: [] };
    }
  }

  private async writeHandoffMemoryEntry(client: ClientModel, target: InboxHandoffTarget): Promise<void> {
    if (typeof client.captureView !== 'function') return;
    const detailRec = Object.keys(this.detail).length ? this.detail : this.selected.readData();
    const source = Wire.text(detailRec, 'source');
    const mutes = parseInboxMuteOptions(detailRec);
    const defaultMgr = (client.rosterDefaultId || client.profile.manager || '').trim();
    const ownerMgr = resolveHandoffOwner(this.selected.manager || Wire.text(detailRec, 'manager'), defaultMgr);
    const key = inboxHandoffSourceKey(source, mutes, ownerMgr === defaultMgr ? '' : ownerMgr);
    if (!key) return;
    const stored = formatStoredHandoffTarget(target);
    if (!stored) return;
    try {
      const current = await this.readHandoffMemoryEntries(client);
      const next = rememberHandoffMemory(current.ok ? current.entries : [], key, stored);
      await client.captureView(INBOX_HANDOFF_MEMORY_KEY).write(JSON.stringify(next));
    } catch (_) {
      // Storage overflow only drops local memory preference.
    }
  }

  async loadHandoffDestinations(): Promise<void> {
    const row = this.selected;
    if (this.referenceMode || !row.id || !this.client || !this.boundRepo) return;
    const seq = ++this.handoffDestinationsSeq;
    let owner: OwnerSnapshot;
    try {
      owner = this.capture(row);
    } catch (_) {
      return;
    }
    this.handoffDestinationsLoading = true;
    this.handoffDestinationsError = '';
    try {
      const pageRaw = await owner.repo.call(inboxHandoffPagePath(row.id, row.manager));
      if (!this.owns(owner) || this.handoffDestinationsSeq !== seq) return;
      const itemObj = Wire.object(pageRaw, 'item');
      const pageItem = Object.keys(itemObj).length ? itemObj : pageRaw;
      const returnedId = Wire.text(pageItem, 'id');
      if (returnedId && returnedId !== row.id) throw new Error('inbox_handoff_conversation_unavailable');

      const offers = parseInboxHandoffOffers(pageRaw);
      this.handoffOffers = offers;
      const defaultMgr = (owner.client.rosterDefaultId || owner.client.profile.manager || '').trim();
      const ownerId = resolveHandoffOwner(row.manager || Wire.text(pageItem, 'manager'), defaultMgr);
      const chats = this.collectHandoffChatRows(owner.client, offers);
      const agents = this.collectHandoffAgentRows(owner.client, ownerId, defaultMgr, offers);
      this.handoffChats = chats;
      this.handoffUnavailableChats = offers.unavailable.slice();
      this.handoffAgents = agents;

      const mem = await this.readHandoffMemoryEntries(owner.client);
      if (!this.owns(owner) || this.handoffDestinationsSeq !== seq) return;
      const detailRec = Object.keys(pageItem).length ? pageItem : row.readData();
      const mutes = parseInboxMuteOptions(detailRec);
      const source = Wire.text(detailRec, 'source');
      const isDefaultAssistant = ownerId === '' || ownerId === defaultMgr;
      const storedTarget = mem.ok
        ? recallHandoffMemory(mem.entries, source, mutes, ownerId === defaultMgr ? '' : ownerId, isDefaultAssistant)
        : null;
      const resolved = resolveRememberedHandoffTarget(
        storedTarget,
        !mem.ok,
        chats,
        agents,
        offers.unavailable
      );
      this.handoffDestination = resolved.target;
      this.handoffLastTime = resolved.lastTime;
      this.handoffRequiresChoice = resolved.requiresExplicitChoice;
      this.handoffRestoreNotice = resolved.reasonKey;
      if (resolved.target?.kind === 'agent') this.handoffDestinationTab = 'agents';
      else if (resolved.target?.kind === 'conversation') this.handoffDestinationTab = 'chats';
    } catch (error) {
      if (this.owns(owner) && this.handoffDestinationsSeq === seq) {
        this.handoffDestinationsError = this.errorCode(error as Error);
      }
    } finally {
      if (this.owns(owner) && this.handoffDestinationsSeq === seq) {
        this.handoffDestinationsLoading = false;
      }
    }
  }

  selectHandoffDestination(target: InboxHandoffTarget): void {
    this.handoffDestination = target;
    this.handoffRequiresChoice = false;
    this.handoffRestoreNotice = '';
    this.handoffLastTime = false;
    this.error = '';
  }

  visibleHandoffChats(): InboxHandoffDestination[] {
    return listInboxHandoffDestinations(
      this.handoffChats,
      this.handoffMoreOpen && this.handoffDestinationTab === 'chats',
      this.handoffSearchQuery
    );
  }

  visibleHandoffAgents(): InboxHandoffDestination[] {
    return listInboxHandoffDestinations(
      this.handoffAgents,
      this.handoffMoreOpen && this.handoffDestinationTab === 'agents',
      this.handoffSearchQuery
    );
  }

  handoffDestinationTitleKey(target: InboxHandoffTarget | null = this.handoffDestination): string {
    if (!target) return 'inbox_handoff_choose_target';
    if (target.kind === 'main') return 'inbox_handoff_target_main';
    if (target.kind === 'new') return 'inbox_handoff_target_new';
    return target.title || (target.kind === 'conversation' ? 'inbox_handoff_untitled_chat' : 'inbox_handoff_agent_label');
  }

  async handoffToDestination(text: string, markDone: boolean = this.handoffMarkDone): Promise<ResourceRow | undefined> {
    if (this.referenceMode || !this.canWrite()) return undefined;
    const value = text.trim();
    if (!value || !this.selectedKey) {
      this.error = 'text_required';
      return undefined;
    }
    const chosen = this.handoffDestination;
    if (!chosen) {
      this.error = 'inbox_handoff_choose_target';
      return undefined;
    }
    if (chosen.kind === 'new') {
      const legacyTarget = await this.handoff(value);
      if (legacyTarget && this.client) {
        await this.writeHandoffMemoryEntry(this.client, chosen);
        this.handoffRetryTracker.clear();
      }
      return legacyTarget;
    }

    const row = this.selected;
    const owner = this.capture(row);
    const defaultMgr = (owner.client.rosterDefaultId || owner.client.profile.manager || '').trim();
    const expectedOwner = resolveHandoffOwner(row.manager, defaultMgr);
    this.handoffBusy = true;
    this.writeOutbound = false;
    this.writeState = 'sending';
    this.handoffDraft = value;
    this.error = '';

    const detailVersion = Wire.text(this.detail, 'version', Wire.text(row.data(), 'version'));
    const retryUncertain = this.handoffRetryTracker.isUncertain(this.selectedKey, value, chosen);
    const clientId = this.handoffRetryTracker.clientIdFor(
      this.selectedKey,
      value,
      chosen,
      value,
      detailVersion,
      (): string => util.generateRandomUUID()
    );

    try {
      if (chosen.kind === 'agent') {
        const pageRaw = await owner.repo.call(inboxHandoffPagePath(row.id, row.manager));
        if (!this.owns(owner)) return undefined;
        const offers = parseInboxHandoffOffers(pageRaw);
        const agents = this.collectHandoffAgentRows(owner.client, expectedOwner, defaultMgr, offers);
        const matched = agents.find((a: InboxHandoffDestination): boolean =>
          a.machine_id === chosen.machine_id && a.session_id === chosen.session_id);
        if (!matched || matched.reason !== '') {
          const reasonKey = matched ? handoffUnavailableLabelKey(matched.reason) : 'inbox_handoff_agent_unavailable';
          this.writeState = 'failed';
          this.error = reasonKey;
          this.handoffRequiresChoice = true;
          this.handoffRestoreNotice = reasonKey;
          return undefined;
        }
        const msgPath = '/api/v1/machines/' + segment(chosen.machine_id) + '/sessions/' + segment(chosen.session_id) + '/messages';
        await owner.repo.call(msgPath, 'POST', Wire.payload(['text', 'client_msg_id'], [value, clientId]), clientId, () => this.admitWrite(owner));
        if (!this.owns(owner)) return undefined;
        this.writeState = 'handed_off';
        this.handoffDraft = '';
        this.handoffRetryTracker.clear();
        await this.writeHandoffMemoryEntry(owner.client, chosen);
        if (markDone) {
          await owner.repo.call(this.targetActionPath(row, 'done'), 'POST', Wire.payload(['done'], [true]), util.generateRandomUUID(), () => this.admitWrite(owner));
        }
        const targetRow = handoffConversation(Wire.payload(['machine_id', 'session_id'], [chosen.machine_id, chosen.session_id]), row.manager);
        if (targetRow) targetRow.kind = 'session';
        return targetRow;
      }

      if (chosen.kind === 'conversation' && !retryUncertain) {
        const pageRaw = await owner.repo.call(inboxHandoffPagePath(row.id, row.manager));
        if (!this.owns(owner)) return undefined;
        const itemObj = Wire.object(pageRaw, 'item');
        const pageItem = Object.keys(itemObj).length ? itemObj : pageRaw;
        const pageOwner = resolveHandoffOwner(Wire.text(pageItem, 'manager') || row.manager, defaultMgr);
        if ((Wire.text(pageItem, 'id') && Wire.text(pageItem, 'id') !== row.id) || pageOwner !== expectedOwner) {
          this.writeState = 'failed';
          this.error = 'inbox_handoff_conversation_unavailable';
          return undefined;
        }
        const offers = parseInboxHandoffOffers(pageRaw);
        const blocked = offers.unavailable.find((u: InboxHandoffDestination): boolean =>
          u.machine_id === chosen.machine_id && u.session_id === chosen.session_id);
        const live = offers.conversations.find((c: InboxHandoffDestination): boolean =>
          c.machine_id === chosen.machine_id && c.session_id === chosen.session_id && c.reason === '');
        if (blocked || !live) {
          const reasonKey = blocked ? handoffUnavailableLabelKey(blocked.reason) : 'inbox_handoff_conversation_unavailable';
          this.writeState = 'failed';
          this.error = reasonKey;
          this.handoffRequiresChoice = true;
          this.handoffRestoreNotice = reasonKey;
          return undefined;
        }
      }

      const req = buildInboxHandoffQueueRequest({
        target: chosen,
        text: value,
        version: detailVersion,
        markDone,
        clientId
      });
      const payload = serializeInboxHandoffQueueRequest(req);
      let rawReceipt = await owner.repo.call(inboxHandoffQueuePath(row.id, row.manager), 'POST', payload, clientId, () => this.admitWrite(owner));
      if (!this.owns(owner)) return undefined;

      for (let poll = 0; poll < 40; poll++) {
        const receipt = parseInboxHandoffReceipt(rawReceipt);
        if (!receipt || !inboxHandoffReceiptMatches(receipt, req)) {
          this.handoffRetryTracker.markUncertain(clientId);
          this.writeState = 'unknown';
          this.error = 'inbox_handoff_uncertain_delivery';
          return undefined;
        }
        if (receipt.state === 'recording' || receipt.state === 'done') {
          const targetSess = receipt.session || req.session;
          this.writeState = 'handed_off';
          this.handoffDraft = '';
          this.handoffRetryTracker.clear();
          await this.writeHandoffMemoryEntry(owner.client, chosen);
          if (targetSess) {
            return handoffConversation(
              Wire.payload(['machine_id', 'session_id'], [targetSess.machine_id, targetSess.session_id]),
              row.manager
            );
          }
          return undefined;
        }
        if (receipt.state === 'failed') {
          this.handoffRetryTracker.clear();
          this.writeState = 'failed';
          this.error = receipt.error_code || receipt.error_detail || 'failed';
          return undefined;
        }
        if (receipt.state !== 'queued' && receipt.state !== 'running' && receipt.state !== 'pending') {
          this.handoffRetryTracker.markUncertain(clientId);
          this.writeState = 'unknown';
          this.error = 'inbox_handoff_uncertain_delivery';
          return undefined;
        }
        await new Promise<void>((resolve: () => void) => { setTimeout(() => resolve(), 500); });
        if (!this.owns(owner)) return undefined;
        try {
          rawReceipt = await owner.repo.call(assistantTurnReceiptPath(req.client_id, row.manager));
          if (!this.owns(owner)) return undefined;
        } catch (_) {
          this.handoffRetryTracker.markUncertain(clientId);
          this.writeState = 'unknown';
          this.error = 'inbox_handoff_uncertain_delivery';
          return undefined;
        }
      }
      this.handoffRetryTracker.markUncertain(clientId);
      this.writeState = 'unknown';
      this.error = 'inbox_handoff_uncertain_delivery';
      return undefined;
    } catch (error) {
      if (this.owns(owner)) {
        if (chosen.kind === 'main' && error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
          this.handoffBusy = false;
          this.writeState = '';
          this.handoffRetryTracker.clear();
          const fallbackTarget = await this.handoff(value);
          if (fallbackTarget) await this.writeHandoffMemoryEntry(owner.client, chosen);
          return fallbackTarget;
        }
        const failState = this.writeFailureState(error as Error);
        if (failState === 'unknown') {
          this.handoffRetryTracker.markUncertain(clientId);
          this.writeState = 'unknown';
          this.error = 'inbox_handoff_uncertain_delivery';
        } else {
          this.handoffRetryTracker.clear();
          this.writeState = failState;
          this.error = this.errorCode(error as Error);
        }
      }
      return undefined;
    } finally {
      if (this.owns(owner)) this.handoffBusy = false;
    }
  }

  async confirmSuggestion(): Promise<InboxSuggestionOutcome> {
    return this.runSuggestionAction('confirm', '');
  }

  async instructSuggestion(text: string): Promise<InboxSuggestionOutcome> {
    return this.runSuggestionAction('instruct', text);
  }

  private async runSuggestionAction(action: 'confirm' | 'instruct', rawText: string): Promise<InboxSuggestionOutcome> {
    const row = this.selected;
    if (this.referenceMode || !row.id || this.suggestionBusy || !this.canWrite()) {
      return { kind: 'failed', messageKey: 'failed', rawMessage: '', delivered: '', retryable: true };
    }
    const cleanText = rawText.trim();
    if (action === 'instruct' && !cleanText) {
      return { kind: 'failed', messageKey: 'text_required', rawMessage: '', delivered: '', retryable: true };
    }
    let owner: OwnerSnapshot;
    try {
      owner = this.capture(row);
    } catch (error) {
      const msg = error instanceof Error ? error.message : 'offline';
      this.suggestionError = msg;
      return { kind: 'failed', messageKey: msg, rawMessage: '', delivered: '', retryable: true };
    }
    const suggestion = Wire.object(this.detail, 'suggestion');
    const version = Wire.number(suggestion, 'version');
    const path = this.targetActionPath(row, 'suggestion');
    const clientId = util.generateRandomUUID();
    const payload: Record<string, Object> = {};
    payload['action'] = action;
    payload['client_id'] = clientId;
    if (version > 0) payload['version'] = version;
    if (action === 'instruct') payload['text'] = cleanText;

    this.suggestionBusy = true;
    this.suggestionError = '';
    this.suggestionNotice = '';
    try {
      const result = await owner.repo.call(
        path,
        'POST',
        payload,
        clientId,
        () => this.admitWrite(owner),
        false,
        this.acknowledgeEntry(row)
      );
      if (!this.owns(owner)) {
        return { kind: 'failed', messageKey: '', rawMessage: '', delivered: '', retryable: false };
      }
      const data = this.receiptEntry(result);
      this.applyEmbeddedInboxItem(data, row);
      return { kind: 'done', item: data, messageKey: '', rawMessage: '', delivered: 'sent', retryable: false };
    } catch (error) {
      if (!this.owns(owner)) {
        return { kind: 'failed', messageKey: '', rawMessage: '', delivered: '', retryable: false };
      }
      const outcome = parseInboxSuggestionFailure(error as Object, row.id, false);
      if (outcome.item) {
        this.applyEmbeddedInboxItem(outcome.item, row);
      }
      const msg = outcome.rawMessage || outcome.messageKey || this.errorCode(error as Error);
      if (outcome.kind === 'stale') {
        this.suggestionNotice = msg;
      } else {
        this.suggestionError = msg;
      }
      if (!outcome.item) {
        this.refreshDetail().catch(() => {});
      }
      return outcome;
    } finally {
      if (this.owns(owner)) this.suggestionBusy = false;
    }
  }

  shouldCloseSuggestionSheetForOutcome(outcome: InboxSuggestionOutcome): boolean {
    if (shouldCloseSuggestionSheet(outcome)) return true;
    if (isInboxRecordDone(this.detail) || !hasInboxCurrentSuggestion(this.detail)) return true;
    return false;
  }

  async retryInboxItem(): Promise<boolean> {
    if (!this.canRetryHandling() || !this.canWrite() || this.retryBusy) return false;
    const row = this.selected;
    let owner: OwnerSnapshot;
    try { owner = this.capture(row); } catch (error) {
      this.retryError = error instanceof Error ? error.message : 'offline';
      return false;
    }
    const path = this.targetActionPath(row, 'retry');
    this.retryBusy = true;
    this.retryError = '';
    this.retryNotice = '';
    try {
      const result = await owner.repo.call(path, 'POST', {}, '', () => this.owns(owner));
      if (!this.owns(owner)) return false;
      const data = this.receiptEntry(result);
      this.applyEmbeddedInboxItem(data, row);
      return true;
    } catch (error) {
      if (!this.owns(owner)) return false;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        try {
          const suggestPath = this.targetActionPath(row, 'suggestion');
          const clientId = util.generateRandomUUID();
          const fallback = await owner.repo.call(
            suggestPath,
            'POST',
            Wire.payload(['action', 'text', 'client_id'], ['instruct', 'Please try again.', clientId]),
            clientId,
            () => this.owns(owner)
          );
          if (!this.owns(owner)) return false;
          const data = this.receiptEntry(fallback);
          this.applyEmbeddedInboxItem(data, row);
          return true;
        } catch (fallbackError) {
          if (this.owns(owner)) {
            const fallbackOutcome = parseInboxSuggestionFailure(fallbackError as Object, row.id, false);
            if (fallbackOutcome.item) {
              this.applyEmbeddedInboxItem(fallbackOutcome.item, row);
            }
            const msg = fallbackOutcome.rawMessage || fallbackOutcome.messageKey || this.errorCode(fallbackError as Error);
            if (fallbackOutcome.kind === 'stale') {
              this.retryNotice = msg;
            } else {
              this.retryError = msg;
            }
          }
          return false;
        }
      }
      const outcome = parseInboxSuggestionFailure(error as Object, row.id, true);
      if (outcome.item) {
        this.applyEmbeddedInboxItem(outcome.item, row);
      }
      const msg = outcome.rawMessage || outcome.messageKey || (outcome.kind === 'stale' ? 'inbox_retry_stale' : this.errorCode(error as Error));
      if (outcome.kind === 'stale') {
        this.retryNotice = msg;
      } else {
        this.retryError = msg;
      }
      if (!outcome.item) {
        this.refreshDetail().catch(() => {});
      }
      return false;
    } finally {
      if (this.owns(owner)) this.retryBusy = false;
    }
  }

  async openMailCompose(): Promise<void> {
    if (!this.mailAllowed()) return;
    this.closeMailCompose();
    this.mailComposeOpen = true;
    await this.loadComposeAccounts();
  }

  private async loadComposeAccounts(): Promise<void> {
    if (!this.mailAllowed()) { this.closeMailCompose(); return; }
    const session = ++this.mailSession;
    this.mailAccounts = [];
    this.mailAccountsLoading = true;
    this.mailError = '';
    try {
      const previous = this.mailOwner, owner = this.capture(new ResourceRow());
      if (previous && (previous.client !== owner.client || previous.scope !== owner.scope ||
        previous.groupId !== owner.groupId || previous.managerId !== owner.managerId)) {
        this.closeMailCompose();
        return;
      }
      this.mailOwner = owner;
      const result = await owner.repo.call('/api/v1/mail/accounts' + managerQuery(owner.managerId));
      if (session !== this.mailSession || !this.ownsScope(owner)) return;
      this.mailAccounts = Wire.rows(result, 'accounts');
      if (!this.mailAccounts.length) { this.mailError = 'mail_account_unknown'; return; }
      this.mailAccountsLoading = false;
      // Reconnect may change the available senders. Never silently move an open draft.
      await this.selectMailComposeAccount(this.mailComposeAccount || Wire.text(this.mailAccounts[0], 'id'));
    } catch (error) {
      if (session === this.mailSession) this.mailError = this.errorCode(error as Error);
    } finally {
      if (session === this.mailSession) this.mailAccountsLoading = false;
    }
  }

  private detachMailEditor(): void {
    this.mailSession++;
    if (this.mailEditor) {
      this.detachedMailWrites = this.composeWrite;
      this.mailEditor.release();
      this.mailEditor = undefined;
    }
  }

  async selectMailComposeAccount(accountId: string): Promise<void> {
    const owner = this.mailOwner;
    if (!owner || !this.ownsScope(owner) || !this.mailComposeOpen || this.mailAccountsLoading ||
      !accountId || !this.mailAccounts.some((item: Record<string, Object>) => Wire.text(item, 'id') === accountId)) {
      this.mailError = 'account_changed'; return;
    }
    let editor = this.mailEditor;
    if (!editor || editor.accountId !== accountId || !editor.ready) {
      this.detachMailEditor();
      this.mailError = '';
      const key = 'inbox:mail-compose:' + JSON.stringify([owner.groupId, owner.managerId, accountId]);
      editor = InboxMailDraft.acquire(owner.client, key, accountId);
      this.mailEditor = editor;
    }
    const session = this.mailSession;
    await editor.loaded;
    const current = (): boolean => this.mailSession === session && this.mailEditor === editor && this.ownsScope(owner);
    if (current()) await editor.reconcile(owner.repo, owner.managerId, owner.client.features.includes('client_ops'), current);
  }

  mailComposeFieldChanged(field: string): (value: string) => void {
    const editor = this.mailEditor;
    return (value: string): void => {
      if (editor && this.mailEditor === editor) this.setMailComposeField(field, value);
    };
  }

  setMailComposeField(field: string, value: string): void {
    this.mailEditor?.edit(field, value);
  }

  closeMailCompose(): void {
    this.detachMailEditor();
    this.mailOwner = undefined;
    this.mailComposeOpen = false;
    this.mailAccountsLoading = false;
    this.mailError = '';
  }
  mailAccountName(id: string): string { const item = this.mailAccounts.find((value: Record<string, Object>) => Wire.text(value, 'id') === id); return Wire.text(item || {}, 'email', Wire.text(item || {}, 'name', id)); }
  mailComposeSnapshot(): InboxMailComposeSnapshot {
    return this.mailEditor?.snapshot(true) || new InboxMailComposeSnapshot('', '', '', '', '', '', '', 0);
  }
  mailComposeRecipients(snapshot: InboxMailComposeSnapshot): string { return parseAddressField(snapshot.to).map((item: Record<string, Object>) => addressLabel(item)).join(', '); }
  mailComposeCcRecipients(snapshot: InboxMailComposeSnapshot): string { return parseAddressField(snapshot.cc).map((item: Record<string, Object>) => addressLabel(item)).join(', '); }
  mailComposeBccRecipients(snapshot: InboxMailComposeSnapshot): string { return parseAddressField(snapshot.bcc).map((item: Record<string, Object>) => addressLabel(item)).join(', '); }
  mailComposeConfirmation(snapshot: InboxMailComposeSnapshot): string {
    const client = this.client;
    return JSON.stringify([client ? client.scope() : '', this.mailSession, snapshot.revision, snapshot.accountId, this.mailComposeRecipients(snapshot),
      this.mailComposeCcRecipients(snapshot), this.mailComposeBccRecipients(snapshot), snapshot.subject, snapshot.text]);
  }
  mailComposeValid(snapshot?: InboxMailComposeSnapshot): boolean {
    const value = snapshot || this.mailEditor?.snapshot(false);
    if (!value || !this.mailAccounts.some((item: Record<string, Object>) => Wire.text(item, 'id') === value.accountId)) return false;
    return this.mailComposeReady && !this.mailComposeBlocked && !!value.accountId && parseAddressField(value.to).length > 0 && parseAddressField(value.to).every((item: Record<string, Object>) => validEmail(Wire.text(item, 'email')))
      && parseAddressField(value.cc).every((item: Record<string, Object>) => validEmail(Wire.text(item, 'email')))
      && parseAddressField(value.bcc).every((item: Record<string, Object>) => validEmail(Wire.text(item, 'email')))
      && !!value.subject.trim() && !!value.text.trim();
  }
  async sendMailCompose(snapshot: InboxMailComposeSnapshot, confirmation: string): Promise<boolean> {
    const editor = this.mailEditor, owner = this.mailOwner, session = this.mailSession;
    if (!editor || !owner || !this.mailComposeValid(snapshot) || this.mailComposeBusy || !this.mailComposeOpen) {
      if (!this.mailError) this.mailError = 'mail_compose_invalid'; return false;
    }
    if (confirmation !== this.mailComposeConfirmation(snapshot) || !editor.matches(snapshot)) {
      this.mailError = 'confirmation_required'; return false;
    }
    const current = (): boolean => session === this.mailSession && this.mailEditor === editor && this.ownsScope(owner);
    const admit = (): boolean => current() && editor.matches(snapshot) && this.mailAllowed() &&
      this.mailAccounts.some((item: Record<string, Object>) => Wire.text(item, 'id') === snapshot.accountId);
    if (!admit()) { this.mailError = 'account_changed'; return false; }
    const body: Record<string, Object> = Wire.payload(['account_id', 'to', 'subject', 'text'], [snapshot.accountId, parseAddressField(snapshot.to), snapshot.subject, snapshot.text]);
    const cc = parseAddressField(snapshot.cc), bcc = parseAddressField(snapshot.bcc);
    if (cc.length) body['cc'] = cc; if (bcc.length) body['bcc'] = bcc;
    this.mailError = '';
    if (!await editor.begin(snapshot)) return false;
    try {
      if (!admit()) { await editor.finish(snapshot, 'draft', 'request_updated'); return false; }
      await owner.repo.call('/api/v1/mail/send' + managerQuery(owner.managerId), 'POST', body, snapshot.operationId, admit,
        false, (result: Record<string, Object>): boolean => Wire.bool(result, 'ok') || Wire.text(result, 'state') === 'sent');
    } catch (error) {
      const failure = error as Error;
      // A different pending send can reject journal admission before this operation exists.
      const refused = failure instanceof HttpFailure && failure.code === 'pending_action' &&
        !!owner.repo.mutations && !owner.repo.mutations.record(snapshot.operationId);
      const state = refused ? 'draft' : failure instanceof HttpFailure && failure.resultPending ? 'pending' :
        failure instanceof HttpFailure && !failure.resultUnknown ? 'draft' : 'unknown';
      await editor.finish(snapshot, state, this.errorCode(failure));
      // The sheet may have reopened while this request was in flight. Its original
      // editor still owns the journal handoff, independently of presentation lifetime.
      await editor.reconcile(owner.repo, owner.managerId);
      return false;
    }
    // Delivery belongs to the captured editor. Only its original presentation can close.
    const saved = await editor.finish(snapshot, 'sent', '');
    if (current() && editor.state === 'sent') {
      if (saved) this.closeMailCompose();
      else this.mailError = editor.error || 'draft_save_failed';
    }
    return true;
  }

  async translateMail(message: InboxMailMessage): Promise<void> {
    const owner = this.capture(); this.translationBusy = true; this.translationError = ''; this.showOriginal = true; this.translatedMailUid = 0;
    try {
      const result = await owner.repo.call('/api/v1/translate/mail' + managerQuery(owner.managerId), 'POST', Wire.payload(['account_id', 'uid', 'mailbox', 'target'], [message.accountId, message.uid, message.mailbox, this.translationTarget]));
      if (!this.owns(owner)) return;
      this.mailTranslation = result; this.translatedMailUid = message.uid; this.showOriginal = false;
    } catch (error) { if (this.owns(owner)) { this.mailTranslation = {}; this.showOriginal = true; this.translationError = error instanceof HttpFailure && error.code === 'model_switched_off' ? 'reply_translate_switched_off' : this.errorCode(error as Error); } }
    finally { if (this.owns(owner)) this.translationBusy = false; }
  }
  toggleOriginal(): void { if (Object.keys(this.mailTranslation).length) this.showOriginal = !this.showOriginal; }

  setAttachment(value: InboxAttachmentDraft): void {
    if (!this.canWrite()) return;
    if (!isValidAttachmentDraft(value.data.byteLength, value.name, value.mime, value.kind)) { this.error = 'attachment_limit'; return; }
    this.attachment = value; this.error = '';
  }
  removeAttachment(): void { if (this.canWrite()) this.attachment = undefined; }
  canAttachInConversation(): boolean {
    if (isAlternateMessagingSender(this.outboundSenderState(), this.currentSource)) return false;
    return this.canSendGeneric() && this.capability('attachments') && this.hasConversation();
  }
  canSendAttachment(): boolean {
    return !!this.attachment && this.canAttachInConversation();
  }

  async sendAttachment(): Promise<boolean> {
    const attachment = this.attachment, row = this.selected;
    if (!attachment || !this.canSendAttachment()) { this.error = 'write_unsupported'; return false; }
    const owner = this.capture(row), source = this.currentSource, conversation = this.currentConversation, account = this.currentAccount;
    this.writeOutbound = false; this.attachmentBusy = true; this.writeState = 'sending'; this.error = '';
    const replyTo = this.threadReplyTo, thread = this.threadReply;
    let me: Record<string, Object>;
    try { me = await this.readCurrentMe(owner); } catch (error) { if (this.owns(owner)) { this.error = this.errorCode(error as Error); this.attachmentBusy = false; this.writeState = 'failed'; } return false; }
    if (!this.owns(owner)) return false;
    const clientId = util.generateRandomUUID();
    const queryValues: Record<string, Object> = Wire.payload(['client_id', 'name', 'mime', 'kind', 'account'], [clientId, attachment.name, attachment.mime, attachment.kind, account]);
    if (replyTo) {
      if (!this.capability('attachment_replies')) { this.error = 'attachment_reply_unsupported'; this.attachmentBusy = false; this.writeState = 'failed'; return false; }
      queryValues['reply_to'] = replyTo; queryValues['thread'] = thread ? '1' : '';
    }
    const path = '/api/v1/messaging/' + segment(source) + '/conversations/' + segment(conversation) + '/attachments' + managerQuery(owner.managerId, queryValues);
    this.attachmentBusy = true; this.error = ''; this.writeState = 'sending';
    const mutations = owner.repo.mutations;
    if (!mutations) { this.attachmentBusy = false; this.writeState = 'failed'; this.error = 'storage_unavailable'; return false; }
    let record: MutationRecord | undefined;
    let acknowledged = false;
    try {
      const mutationPath = '/api/v1/messaging/' + segment(source) + '/conversations/' + segment(conversation) + '/attachments' + managerQuery(owner.managerId, Wire.payload(['account'], [account]));
      const admitted: MutationRecord = await mutations.begin(mutationPath, 'POST', '', clientId);
      record = admitted;
      if (!this.owns(owner)) { await mutations.finish(admitted, 'failed'); return false; }
      this.writeOutbound = true;
      const response = await owner.repo.transport.requestBytes(path, 'POST', attachment.data, attachment.mime, admitted.id);
      if (!this.owns(owner)) return false;
      if (response.data.byteLength > Wire.maxBytes) throw new HttpFailure(200, 'result_unknown', true);
      const receipt: Object = JSON.parse(util.TextDecoder.create('utf-8', { fatal: true }).decodeToString(new Uint8Array(response.data))) as Object;
      if (!receipt || typeof receipt !== 'object' || Array.isArray(receipt)) throw new HttpFailure(200, 'result_unknown', true);
      const result = receipt as Record<string, Object>;
      const messageId = result['message_id'];
      if (messageId !== undefined && (typeof messageId !== 'string' || Array.from(messageId as string).length > 200)) throw new HttpFailure(200, 'result_unknown', true);
      // A generic attachment receipt may be accepted without a message_id; the protocol forbids resending it automatically.
      if (Wire.text(result, 'state') === 'pending' || Wire.text(result, 'state') === 'unknown') throw new HttpFailure(202, 'result_unknown', true, Wire.text(result, 'state') === 'pending');
      acknowledged = true; this.attachment = undefined; this.writeState = 'sent';
      await mutations.finish(admitted, 'done');
      if (!this.owns(owner)) return false;
      await this.refreshConversation(); return this.owns(owner);
    } catch (error) {
      if (acknowledged) { if (this.owns(owner)) this.error = this.errorCode(error as Error); return this.owns(owner); }
      if (record && record.state === 'pending') {
        try { await mutations.finish(record, error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && !error.resultUnknown ? 'failed' : 'unknown'); } catch (_) { }
      }
      if (this.owns(owner)) { this.writeState = this.writeFailureState(error as Error); this.error = this.errorCode(error as Error); }
      return false;
    } finally { if (this.owns(owner)) this.attachmentBusy = false; }
  }

  private errorCode(error: Error): string {
    const code = resolveInboxErrorCode(toHttpErrorInput(error));
    return code === 'scope_changed' ? 'request_updated' : code;
  }

  connectorThreadId(): string {
    const connector = Wire.object(this.detail, 'connector');
    return Wire.text(connector, 'thread');
  }

  connectorSourceId(): string {
    return Wire.text(this.detail, 'source', Wire.text(this.selected.data(), 'source'));
  }

  connectorAccountId(): string {
    return this.currentAccount || Wire.text(this.detail, 'account', Wire.text(this.selected.data(), 'account'));
  }

  hasConnectorThread(): boolean {
    return !!this.connectorThreadId() && !!this.connectorSourceId();
  }

  async loadConnectorThread(): Promise<void> {
    const expectedConnector = this.connectorSourceId();
    const expectedThread = this.connectorThreadId();
    if (!expectedConnector || !expectedThread) return;
    this.connectorThreadOpen = true;
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (error) {
      this.connectorThreadError = error instanceof Error ? error.message : 'offline';
      this.connectorThreadLoaded = true;
      return;
    }
    const activeKey = `${owner.managerId}:${expectedConnector}:${expectedThread}`;
    if (this.connectorThreadLoading && this.connectorThreadActiveKey === activeKey) return;
    const seq = ++this.connectorThreadSeq;
    this.connectorThreadActiveKey = activeKey;
    this.connectorThreadLoading = true;
    this.connectorThreadLoadingOlder = false;
    this.connectorThreadError = '';
    try {
      const path = buildConnectorThreadPath(expectedConnector, expectedThread, '', CONNECTOR_THREAD_DEFAULT_LIMIT, owner.managerId);
      const raw = await owner.repo.call(path);
      if (seq !== this.connectorThreadSeq || !this.ownsConnector(owner, expectedConnector, expectedThread)) return;
      const page = parseThreadPage(raw);
      this.connectorThreadChat = page.chat;
      this.connectorThreadMessages = page.messages;
      this.connectorThreadBefore = page.before;
      this.connectorThreadUnavailable = false;
      if (this.hasUncertainConnectorReply()) {
        this.connectorThreadWriteState = 'unknown';
      }
      if (isEligibleSenderSource(expectedConnector)) {
        await this.syncOutboundSenders();
      }
    } catch (error) {
      if (seq !== this.connectorThreadSeq || !this.ownsConnector(owner, expectedConnector, expectedThread)) return;
      const httpError = error as HttpFailure;
      const noConv = httpError instanceof HttpFailure && (httpError.status === 404 || (httpError.status === 409 && httpError.code !== 'unavailable'));
      this.connectorThreadError = noConv ? '' : this.errorCode(error as Error);
      this.connectorThreadUnavailable = this.connectorThreadMessages.length === 0;
    } finally {
      if (seq === this.connectorThreadSeq) {
        this.connectorThreadLoading = false;
        this.connectorThreadActiveKey = '';
        if (this.ownsConnector(owner, expectedConnector, expectedThread)) {
          this.connectorThreadLoaded = true;
        }
      }
    }
  }

  async loadOlderConnectorThread(): Promise<boolean> {
    const expectedConnector = this.connectorSourceId();
    const expectedThread = this.connectorThreadId();
    const before = this.connectorThreadBefore;
    if (!expectedConnector || !expectedThread || !before || this.connectorThreadLoading || this.connectorThreadLoadingOlder) return false;
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (_) { return false; }
    const seq = this.connectorThreadSeq;
    this.connectorThreadLoadingOlder = true;
    try {
      const path = buildConnectorThreadPath(expectedConnector, expectedThread, before, CONNECTOR_THREAD_DEFAULT_LIMIT, owner.managerId);
      const raw = await owner.repo.call(path);
      if (seq !== this.connectorThreadSeq || !this.ownsConnector(owner, expectedConnector, expectedThread)) return false;
      const page = parseThreadPage(raw);
      this.connectorThreadMessages = mergeOlderThreadMessages(this.connectorThreadMessages, page.messages);
      this.connectorThreadBefore = page.before;
      this.connectorThreadError = '';
      return true;
    } catch (error) {
      if (seq === this.connectorThreadSeq && this.ownsConnector(owner, expectedConnector, expectedThread)) {
        this.connectorThreadError = this.errorCode(error as Error);
      }
      return false;
    } finally {
      if (seq === this.connectorThreadSeq) this.connectorThreadLoadingOlder = false;
    }
  }

  async replyConnectorThread(text: string, quote?: ThreadMessage, mentionsOverride?: readonly RawMentionInput[]): Promise<boolean> {
    const expectedConnector = this.connectorSourceId();
    const expectedThread = this.connectorThreadId();
    const action = this.connectorThreadChat?.reply || '';
    const trimmed = text.trim();
    if (this.connectorThreadWriteState === 'unknown' || this.hasUncertainConnectorReply()) {
      this.connectorThreadWriteState = 'unknown';
      this.connectorThreadError = 'result_unknown';
      return false;
    }
    if (!expectedConnector || !expectedThread || !action || !trimmed || this.connectorThreadSending) return false;
    const eligibleSender = isEligibleSenderSource(expectedConnector);
    const senderState = eligibleSender ? this.outboundSenderState() : resolveOutboundSenderState([], '', '', false, '', false);
    if (eligibleSender && (senderState.loading || !senderState.canSend)) {
      this.connectorThreadError = senderState.loading ? 'outbound_sender_loading' : senderState.loadFailed ? 'outbound_sender_load_failed' : 'invalid_sender_selection';
      return false;
    }
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (error) {
      this.connectorThreadError = error instanceof Error ? error.message : 'offline';
      return false;
    }
    const opKey = JSON.stringify(['connector', owner.scope, owner.managerId, expectedConnector, expectedThread]);
    const clientId = this.uncertainClientIds.get(opKey) || util.generateRandomUUID();
    const senderTarget = eligibleSender ? this.activeSenderTarget() : undefined;
    const sendSeq = ++this.connectorThreadSendSeq;
    const loadSeq = this.connectorThreadSeq;
    const isGitHub = this.connectorThreadChat ? isGitHubThreadKind(this.connectorThreadChat.kind) : false;
    const outboundText = isGitHub ? formatGitHubQuoteReply(quote, trimmed) : trimmed;
    const replyToId = isGitHub ? '' : (quote?.id || '').trim();
    const cleanMentions = mentionsOverride !== undefined ? sanitizeOutboundMentions(mentionsOverride) : this.replyMentions.slice();
    const useOutbound = eligibleSender && senderState.hasOptions && !!senderState.effectiveKey;
    this.connectorThreadSending = true;
    this.connectorThreadError = '';
    try {
      if (useOutbound) {
        const outboundPath = buildMessagingOutboundPath(expectedConnector, expectedThread, owner.managerId);
        const body = buildMessagingOutboundBody(
          clientId,
          outboundText,
          senderState.effectiveKey,
          replyToId,
          false,
          cleanMentions,
          this.connectorAccountId()
        );
        await owner.repo.call(outboundPath, 'POST', body, clientId);
      } else {
        const replyPath = buildConnectorThreadReplyPath(expectedConnector, owner.managerId);
        const body = buildConnectorThreadReplyBody(expectedThread, action, outboundText, replyToId);
        await owner.repo.call(replyPath, 'POST', body, clientId);
      }
      if (sendSeq !== this.connectorThreadSendSeq || !this.ownsConnector(owner, expectedConnector, expectedThread)) return false;
      this.clearUncertainClientId(opKey);
      this.connectorThreadWriteState = 'sent';
      this.replyMentions = [];
      this.connectorThreadReplyTo = '';
    } catch (error) {
      if (sendSeq === this.connectorThreadSendSeq && this.ownsConnector(owner, expectedConnector, expectedThread)) {
        const failure = error as Error;
        const rawBody = failure instanceof HttpFailure ? failure.rawBody : '';
        const delivered = extractDeliveredState(rawBody);
        const ambiguous = isDeliveredUnknown(rawBody, failure instanceof HttpFailure && failure.resultUnknown);
        if (ambiguous) {
          this.setUncertainClientId(opKey, clientId);
          this.connectorThreadWriteState = 'unknown';
          this.connectorThreadError = 'result_unknown';
        } else {
          this.connectorThreadError = this.errorCode(failure);
          const status = failure instanceof HttpFailure ? failure.status : 0;
          const code = failure instanceof HttpFailure ? failure.code : '';
          const shouldInvalidate = senderTarget
            ? (senderTarget.kind === 'inbox'
              ? shouldInvalidateInboxSenders(code, delivered, status, !!senderState.effectiveKey)
              : shouldInvalidateMessagingSenders(code, delivered, status, !!senderState.effectiveKey))
            : false;
          if (senderTarget && shouldInvalidate) {
            this.sendersCache.invalidatePrefix(senderTarget.prefix);
            this.outboundSendersResolved = false;
            void this.syncOutboundSenders(true);
          }
        }
      }
      return false;
    } finally {
      if (sendSeq === this.connectorThreadSendSeq) this.connectorThreadSending = false;
    }
    try {
      const refreshPath = buildConnectorThreadPath(expectedConnector, expectedThread, '', CONNECTOR_THREAD_DEFAULT_LIMIT, owner.managerId);
      const refreshedRaw = await owner.repo.call(refreshPath);
      if (sendSeq !== this.connectorThreadSendSeq || loadSeq !== this.connectorThreadSeq || !this.ownsConnector(owner, expectedConnector, expectedThread)) return false;
      const refreshed = parseThreadPage(refreshedRaw);
      this.connectorThreadMessages = mergeRefreshedThreadMessages(this.connectorThreadMessages, refreshed.messages);
      this.connectorThreadChat = refreshed.chat;
      this.connectorThreadBefore = refreshed.before || this.connectorThreadBefore;
    } catch (_) { /* Keep reply success even if follow-up refresh fails. */ }
    if (this.ownsConnector(owner, expectedConnector, expectedThread)) {
      await this.syncOutboundSenders();
    }
    return true;
  }

  toggleSelecting(): void {
    if (this.selecting) this.exitSelecting();
    else this.selecting = true;
  }

  exitSelecting(): void {
    this.selecting = false;
    this.picks = new InboxPicks();
    this.pickRevisionCounter++;
  }

  private ensureLiveRowIndex(): void {
    if (this.liveRowIndexItems === this.items) return;
    const byKey = new Map<string, ResourceRow>();
    const retryable = new Set<string>();
    for (let i = 0; i < this.items.length; i++) {
      const row = this.items[i];
      if (row.kind !== 'inbox' || !row.id) continue;
      const key = row.key();
      byKey.set(key, row);
      if (isInboxItemRetryable(row.readData())) retryable.add(key);
    }
    this.liveRowsByKey = byKey;
    this.retryableLiveKeys = retryable;
    this.liveRowIndexItems = this.items;
  }

  liveInboxRow(key: string): ResourceRow | undefined {
    this.ensureLiveRowIndex();
    return this.liveRowsByKey.get(key);
  }

  isLiveRowRetryable(key: string): boolean {
    this.ensureLiveRowIndex();
    return this.retryableLiveKeys.has(key);
  }

  private pickScope(): string {
    const client = this.client;
    return client ? JSON.stringify([client.scope(), client.profile.id, client.profile.manager]) : '';
  }

  hasPick(id: string): boolean { return this.picks.scope === this.pickScope() && this.picks.byId.has(id); }

  hasRowPick(row: ResourceRow): boolean {
    return this.isLocalInboxRow(row) && this.picks.scope === this.pickScope() && this.picks.keySet.has(row.key());
  }

  selectedRowKeys(): string[] {
    if (this.picks.scope !== this.pickScope()) return [];
    return this.picks.keys.slice();
  }

  toggleSelectedId(id: string): void {
    if (!id) return;
    const ids = this.hasPick(id) ? this.selectedIds.filter((item: string) => item !== id) : this.selectedIds.concat([id]);
    this.selectAllIds(ids, this.items, true);
  }

  selectRowKeys(keys: readonly string[], presented: ResourceRow[] = this.items, extend: boolean = false): void {
    const scope = this.pickScope();
    const wanted = new Set<string>(keys);
    const captured = new Map<string, InboxItemTarget>();
    const snapshots = new Map<string, ResourceRow>();
    const capturedIds = new Set<string>();
    if (extend && this.picks.scope === scope) {
      for (const key of this.picks.keys) {
        const pick = this.picks.byKey.get(key);
        const row = this.picks.rowsByKey.get(key);
        if (!pick || !row || !wanted.has(key) || capturedIds.has(pick.id)) continue;
        captured.set(key, pick);
        snapshots.set(pick.id, row);
        capturedIds.add(pick.id);
      }
    }
    for (const row of presented) {
      if (!wanted.size || captured.size === wanted.size) break;
      const key = row.key();
      if (!this.isLocalInboxRow(row) || !wanted.has(key) || captured.has(key) || capturedIds.has(row.id)) continue;
      captured.set(key, this.itemTargetFor(row));
      snapshots.set(row.id, row.copy());
      capturedIds.add(row.id);
    }
    const targets: InboxItemTarget[] = [];
    for (const key of wanted) {
      const pick = captured.get(key);
      if (pick) targets.push(pick);
    }
    this.picks = new InboxPicks(scope, targets, snapshots);
    this.pickRevisionCounter++;
  }

  selectAllIds(ids: readonly string[], presented: ResourceRow[] = this.items, extend: boolean = false): void {
    const scope = this.pickScope();
    const wanted = new Set<string>(ids);
    const captured = new Map<string, InboxItemTarget>();
    const snapshots = new Map<string, ResourceRow>();
    if (extend && this.picks.scope === scope) {
      for (const pick of this.picks.targets) {
        const row = this.picks.rows.get(pick.id);
        if (!row || !wanted.has(pick.id)) continue;
        captured.set(pick.id, pick);
        snapshots.set(pick.id, row);
      }
    }
    for (const row of presented) {
      if (!wanted.size || captured.size === wanted.size) break;
      if (!this.isLocalInboxRow(row) || !wanted.has(row.id) || captured.has(row.id)) continue;
      captured.set(row.id, this.itemTargetFor(row));
      snapshots.set(row.id, row.copy());
    }
    const targets: InboxItemTarget[] = [];
    for (const id of wanted) {
      const pick = captured.get(id);
      if (pick) targets.push(pick);
    }
    this.picks = new InboxPicks(scope, targets, snapshots);
    this.pickRevisionCounter++;
  }

  itemTargetFor(row: ResourceRow): InboxItemTarget {
    if (!this.isLocalInboxRow(row)) return { id: '' };
    const data = row.data();
    return {
      id: row.id,
      version: Wire.text(data, 'version') || undefined,
      title: row.title || Wire.text(data, 'title') || undefined
    };
  }

  selectedInboxRows(): ResourceRow[] {
    if (this.picks.scope !== this.pickScope()) return [];
    return Array.from(this.picks.rows.values());
  }

  selectedItemTargets(): InboxItemTarget[] {
    if (!this.picks.targets.length) return [];
    if (this.picks.scope !== this.pickScope() || this.picks.targets.some((pick: InboxItemTarget) => !pick.version?.trim())) {
      this.error = 'request_updated';
      return [];
    }
    return this.picks.targets.slice();
  }

  // Consume only the captured pick objects. A new pick for the same ID
  // may already refer to another version by the time the receipt arrives.
  private settleTargets(submitted: InboxItemTarget[], accepted: Set<string>, skipped: InboxSkipEntry[],
    failed: string[], selected: boolean, unchangedTodo?: string[], minimum: number = 1): number {
    for (const id of failed) accepted.delete(id);
    for (const skip of skipped) accepted.delete(skip.id);
    if (unchangedTodo) for (const id of unchangedTodo) accepted.delete(id);
    const completed = new Set<InboxItemTarget>(submitted.filter((pick: InboxItemTarget) => accepted.has(pick.id)));
    if (completed.size < submitted.length || completed.size < minimum) {
      if (unchangedTodo) {
        this.error = failed.length ? 'inbox_todo_failed' : skipped.length ? 'inbox_todo_skipped' :
          unchangedTodo.length ? 'inbox_todo_unchanged' : 'inbox_todo_unconfirmed';
      } else this.error = failed.length ? 'failed' : 'request_updated';
    }
    if (completed.size < minimum) return 0;
    if (selected && this.picks.scope === this.pickScope()) {
      const remaining = this.picks.targets.filter((pick: InboxItemTarget) => !completed.has(pick));
      if (remaining.length !== this.picks.targets.length) {
        if (remaining.length) {
          this.picks = new InboxPicks(this.picks.scope, remaining, this.picks.rows);
          this.pickRevisionCounter++;
        } else {
          this.exitSelecting();
        }
      }
    }
    return completed.size;
  }

  settleBulkAction(submitted: InboxItemTarget[], reply: InboxBulkReply, selected: boolean): boolean {
    if (selected && this.picks.scope !== this.pickScope()) return false;
    const settled = new Set<string>(reply.ids.concat(reply.unchanged));
    for (const row of reply.changed) settled.add(Wire.text(row, 'id'));
    return this.settleTargets(submitted, settled, reply.skipped, reply.failed, selected) > 0;
  }

  settleMerge(submitted: InboxItemTarget[], reply: InboxMergeReply): number {
    const merged = new Set<string>(reply.members);
    merged.add(Wire.text(reply.item, 'id'));
    return this.settleTargets(submitted, merged, reply.skipped, [], true, undefined, 2);
  }

  private settleTodos(submitted: InboxItemTarget[], reply: InboxTodoReply): InboxTodoReply {
    // Filing can roll back a provisional to-do. Only returned item/to-do
    // pairs identify creations. Unchanged rows did not create a to-do.
    const wanted = new Set<string>(submitted.map((target: InboxItemTarget) => target.id));
    const accepted = new Set<string>();
    const pairs = new Map<string, InboxTodoMadeRef>();
    for (const pair of reply.todos) {
      if (!wanted.has(pair.id) || !pair.todo_id.trim()) continue;
      const previous = pairs.get(pair.id);
      if (previous && previous.todo_id !== pair.todo_id) accepted.delete(pair.id);
      else if (!previous) { pairs.set(pair.id, pair); accepted.add(pair.id); }
    }
    this.settleTargets(submitted, accepted, reply.skipped, reply.failed, true, reply.unchanged);
    const todos = Array.from(pairs.values()).filter((pair: InboxTodoMadeRef) => accepted.has(pair.id));
    const allowed = new Map<string, string>();
    for (const item of reply.undoItems) allowed.set(item.id, item.todo_id);
    const undo = todos.filter((pair: InboxTodoMadeRef) => allowed.get(pair.id) === pair.todo_id);
    const changed = reply.changed.filter((row: Record<string, Object>) => accepted.has(Wire.text(row, 'id')));
    this.applyUpdatedInboxRecords(changed);
    if (todos.length) this.lastTodoUndoItems = undo;
    return { changed: changed, unchanged: reply.unchanged, skipped: reply.skipped, failed: reply.failed,
      todos: todos, undoItems: undo };
  }

  private applyUpdatedInboxRecords(changed: Record<string, Object>[]): void {
    if (!changed.length) return;
    const updates = new Map<string, ResourceRow>();
    const profileManager = this.client?.profile?.manager || '';
    for (const raw of changed) {
      const id = Wire.text(raw, 'id');
      if (!id) continue;
      const row = ResourceRow.from(raw, 'inbox');
      row.id = id;
      if (!row.manager && profileManager) row.manager = profileManager;
      if (!this.isLocalInboxRow(row)) continue;
      updates.set(row.key(), row);
      if (this.selected.kind === 'inbox' && this.selected.id === id && this.isLocalInboxRow(this.selected) &&
        (!row.manager || (this.selected.manager || profileManager) === row.manager) &&
        (!row.group || !this.selected.group || this.selected.group === row.group)) {
        const detail = this.detailRow(raw, this.selected);
        this.selected = detail;
        this.selectedKey = detail.key();
        this.detail = raw;
        this.syncDetailProjection(raw);
      }
    }
    const items = patchInboxRecords(this.items, updates);
    const history = patchInboxRecords(this.doneItems, updates);
    if (items !== this.items) this.items = items;
    if (history !== this.doneItems) this.doneItems = history;
  }

  private actionFeedback(channel: InboxActionFeedback, message: string): void {
    if (channel === 'mutes') this.mutesError = message;
    else if (channel === 'policies') this.policiesError = message;
    else { this.error = message; this.errorSource = ''; }
  }

  // A list action may outlive a row selection. It must never continue a batch or
  // publish its receipt after the list closes or the connection is replaced.
  private async runInboxAction<T>(
    channel: InboxActionFeedback,
    declined: T,
    run: (owner: OwnerSnapshot, current: () => boolean) => Promise<T>,
    failed?: (failure: Error) => T
  ): Promise<T> {
    if (this.actionSlot.busy) return declined;
    let owner: OwnerSnapshot;
    try { owner = this.captureScope(); } catch (error) {
      if (failed) return failed(error as Error);
      this.actionFeedback(channel, error instanceof Error ? error.message : 'offline');
      return declined;
    }
    if (!this.ownsScope(owner)) return declined;
    const ticket = this.actionSlot.begin();
    const current = (): boolean => this.actionSlot.owns(ticket) && this.ownsScope(owner);
    try {
      this.actionFeedback(channel, '');
      const result = await run(owner, current);
      return current() ? result : declined;
    } catch (error) {
      if (!current()) return declined;
      if (failed) return failed(error as Error);
      this.actionFeedback(channel, this.errorCode(error as Error));
      return declined;
    } finally {
      this.actionSlot.finish(ticket);
    }
  }

  async mergeItems(targets: InboxItemTarget[]): Promise<InboxMergeReply | null> {
    if (!canMergeCount(targets.length)) return null;
    return this.runInboxAction<InboxMergeReply | null>('inbox', null,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<InboxMergeReply | null> => {
        const path = inboxMergePath(owner.managerId);
        const raw = await owner.repo.call(path, 'POST', buildInboxMergeBody(targets), util.generateRandomUUID(), current);
        if (!current()) return null;
        const reply = parseInboxMergeReply(raw);
        this.lastMergeUndoId = reply.undoId;
        await this.refresh();
        return reply;
      });
  }

  async undoMerge(undoId: string = this.lastMergeUndoId): Promise<boolean> {
    if (!undoId.trim()) return false;
    return this.runInboxAction<boolean>('inbox', false,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<boolean> => {
        const raw = await owner.repo.call(inboxMergeUndoPath(owner.managerId), 'POST', buildInboxMergeUndoBody(undoId), util.generateRandomUUID(), current);
        if (!current()) return false;
        const changed = Wire.rows(raw, 'changed');
        if (!changed.some((item: Record<string, Object>) => Wire.text(item, 'id') === undoId)) {
          this.error = 'request_updated';
          return false;
        }
        this.applyUpdatedInboxRecords(changed);
        if (this.lastMergeUndoId === undoId) this.lastMergeUndoId = '';
        await this.refresh();
        return true;
      });
  }

  async addTodos(targets: InboxItemTarget[], dueKind: InboxDueKind, pickedAt?: Date): Promise<InboxTodoReply | null> {
    if (!targets.length || targets.some((target: InboxItemTarget) => !target.id.trim() || !target.version?.trim())) {
      if (targets.length) this.error = 'request_updated';
      return null;
    }
    return this.runInboxAction<InboxTodoReply | null>('inbox', null,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<InboxTodoReply | null> => {
        const body = buildInboxTodoBody(targets, dueKind, pickedAt);
        const raw = await owner.repo.call(inboxTodoPath(owner.managerId), 'POST', body, util.generateRandomUUID(), current);
        if (!current()) return null;
        return this.settleTodos(targets, parseInboxTodoReply(raw));
      });
  }

  async undoTodos(items: InboxTodoMadeRef[] = this.lastTodoUndoItems): Promise<boolean> {
    if (!items.length) return false;
    return this.runInboxAction<boolean>('inbox', false,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<boolean> => {
        const raw = await owner.repo.call(inboxTodoUndoPath(owner.managerId), 'POST', buildInboxTodoUndoBody(items), util.generateRandomUUID(), current);
        if (!current()) return false;
        const reply = parseInboxBulkReply(raw);
        const settled = new Set<string>(reply.unchanged);
        for (const row of reply.changed) settled.add(Wire.text(row, 'id'));
        for (const id of reply.failed) settled.delete(id);
        for (const skip of reply.skipped) settled.delete(skip.id);
        const completed = new Set<string>();
        for (const pair of items) if (settled.has(pair.id)) completed.add(JSON.stringify([pair.id, pair.todo_id]));
        this.applyUpdatedInboxRecords(reply.changed.filter((row: Record<string, Object>) => settled.has(Wire.text(row, 'id'))));
        this.lastTodoUndoItems = this.lastTodoUndoItems.filter((item: InboxTodoMadeRef) =>
          !completed.has(JSON.stringify([item.id, item.todo_id])));
        if (completed.size === items.length) return true;
        this.error = reply.failed.length ? 'failed' : 'request_updated';
        return false;
      });
  }

  canRetryFailedInView(): boolean {
    const client = this.client;
    if (!this.active || !client || client.demo || !client.connected || !this.boundRepo) return false;
    if (this.referenceMode || !this.listLoaded || this.loading || (!!this.error && this.errorSource !== 'done')) return false;
    return this.canWrite();
  }

  /**
   * Bulk retry failed inbox items (`POST /api/v1/inbox/bulk` with `action: "retry"`).
   * Groups strictly by manager (`X-Persona-Manager` + `?manager=`), chunks into `<= 1000`-ID
   * sequential batches, never offers Undo, never falls back to filing, and preserves unsent drafts.
   */
  async retryFailedItems(
    rows: readonly ResourceRow[],
    clearSelectionOnSuccess: boolean = true
  ): Promise<InboxRetrySummary | null> {
    if (!rows.length || !this.canRetryFailedInView() || this.retryingFailed || this.actionSlot.busy) return null;
    let owner: OwnerSnapshot;
    try { owner = this.captureScope(); } catch (_) { return null; }
    if (!this.ownsScope(owner)) return null;

    const retryRows: InboxRetryRowLike[] = [];
    const keyByManagerId = new Map<string, string>();
    this.ensureLiveRowIndex();
    for (let i = 0; i < rows.length; i++) {
      const row = rows[i];
      if (row.kind !== 'inbox' || !row.id) continue;
      if (row.group && row.group !== owner.groupId) continue;
      const key = row.key();
      // Always resolve against the current live row in `this.items` so items that
      // transitioned to `looking`/done since selection or confirmation are never retried.
      const live = this.liveRowsByKey.get(key);
      if (!live || !this.retryableLiveKeys.has(key)) continue;
      if (live.group && live.group !== owner.groupId) continue;
      const effectiveMgr = (live.manager || owner.managerId || '').trim();
      const pairKey = JSON.stringify([effectiveMgr, live.id]);
      if (!keyByManagerId.has(pairKey)) keyByManagerId.set(pairKey, key);
      retryRows.push({ key, id: live.id, manager: live.manager, data: live.readData() });
    }
    const batches = buildInboxRetryBatches(retryRows, owner.managerId, INBOX_BULK_RETRY_BATCH_SIZE);
    if (!batches.length) return null;

    const ticket = this.actionSlot.begin();
    this.retryingFailed = true;
    // Capture the exact InboxItemTarget pick instances submitted so a late response
    // can never clear a newer selection (even for the same key after exit+reselect)
    // and only confirmed (non-skipped, non-failed) picks are removed from selection.
    const submittedPickByKey = new Map<string, InboxItemTarget>();
    if (clearSelectionOnSuccess && this.picks.scope === this.pickScope()) {
      for (let i = 0; i < retryRows.length; i++) {
        const pick = this.picks.byKey.get(retryRows[i].key);
        if (pick) submittedPickByKey.set(retryRows[i].key, pick);
      }
    }
    const confirmedPicks = new Set<InboxItemTarget>();
    const current = (): boolean => this.actionSlot.owns(ticket) && this.ownsScope(owner);
    const dispatchedBatches: InboxRetryBatch[] = [];
    const replies: InboxBulkReply[] = [];
    let lostIds: string[] = [];
    let firstError: string = '';
    try {
      for (let i = 0; i < batches.length; i++) {
        if (!current()) return null;
        const batch = batches[i];
        // Revalidate each batch against live rows right before dispatching batch i so
        // items that transitioned to `looking`/done while earlier batches awaited are skipped.
        this.ensureLiveRowIndex();
        const liveIds: string[] = [];
        for (let j = 0; j < batch.ids.length; j++) {
          const id = batch.ids[j];
          const rowKey = keyByManagerId.get(JSON.stringify([batch.manager, id]));
          if (!rowKey || !this.retryableLiveKeys.has(rowKey)) continue;
          const live = this.liveRowsByKey.get(rowKey);
          if (!live || (live.group && live.group !== owner.groupId)) continue;
          liveIds.push(id);
        }
        if (!liveIds.length) continue;
        const liveBatch: InboxRetryBatch = { manager: batch.manager, ids: liveIds };
        dispatchedBatches.push(liveBatch);
        const batchAdmit = (): boolean => {
          if (!current()) return false;
          this.ensureLiveRowIndex();
          for (let j = 0; j < liveIds.length; j++) {
            const rowKey = keyByManagerId.get(JSON.stringify([liveBatch.manager, liveIds[j]]));
            if (!rowKey || !this.retryableLiveKeys.has(rowKey)) return false;
          }
          return true;
        };
        try {
          const raw = typeof owner.repo.retryFailedInbox === 'function'
            ? await owner.repo.retryFailedInbox(liveBatch.ids, liveBatch.manager, batchAdmit)
            : await owner.repo.call(
                inboxBulkPath(liveBatch.manager),
                'POST',
                buildInboxBulkBody('retry', undefined, liveBatch.ids),
                util.generateRandomUUID(),
                batchAdmit,
                false,
                undefined,
                false,
                undefined,
                inboxRetryRequestManagerHeaders(liveBatch.manager)
              );
          if (!current()) return null;
          const parsed = parseInboxBulkReply(raw);
          replies.push(parsed);
          if (parsed.changed.length > 0 && (!liveBatch.manager || liveBatch.manager === owner.managerId)) {
            this.applyUpdatedInboxRecords(parsed.changed);
          }
          if (submittedPickByKey.size > 0) {
            const acceptedIds = new Set<string>(parsed.ids.concat(parsed.unchanged));
            for (let k = 0; k < parsed.changed.length; k++) {
              const changedId = Wire.text(parsed.changed[k], 'id');
              if (changedId) acceptedIds.add(changedId);
            }
            for (let k = 0; k < parsed.failed.length; k++) acceptedIds.delete(parsed.failed[k]);
            for (let k = 0; k < parsed.skipped.length; k++) acceptedIds.delete(parsed.skipped[k].id);
            for (let k = 0; k < liveBatch.ids.length; k++) {
              const id = liveBatch.ids[k];
              if (!acceptedIds.has(id)) continue;
              const rowKey = keyByManagerId.get(JSON.stringify([liveBatch.manager, id]));
              const pick = rowKey ? submittedPickByKey.get(rowKey) : undefined;
              if (pick) confirmedPicks.add(pick);
            }
          }
        } catch (error) {
          if (!current()) return null;
          if (!firstError) {
            const err = error as Error;
            const code = this.errorCode(err);
            const serverMsg = err instanceof HttpFailure ? err.userMessage.trim() : '';
            firstError = (code === 'unsupported' || code === 'permission_denied' || code === 'pending' ||
              code === 'result_unknown' || code === 'offline' || code === 'request_updated')
              ? code
              : (serverMsg || code);
          }
          lostIds = lostIds.concat(liveBatch.ids);
        }
      }
      if (!current() || !dispatchedBatches.length) return null;
      const summary = summarizeInboxBulkRetry(dispatchedBatches, replies, lostIds, firstError);
      if (clearSelectionOnSuccess && confirmedPicks.size > 0 && this.picks.scope === this.pickScope()) {
        const remaining = this.picks.targets.filter((pick: InboxItemTarget): boolean => !confirmedPicks.has(pick));
        if (remaining.length !== this.picks.targets.length) {
          if (remaining.length) {
            this.picks = new InboxPicks(this.picks.scope, remaining, this.picks.rows);
            this.pickRevisionCounter++;
          } else {
            this.exitSelecting();
          }
        }
      }
      return summary;
    } finally {
      this.actionSlot.finish(ticket);
      if (this.ownsScope(owner)) {
        this.retryingFailed = false;
        void this.refresh(false);
      }
    }
  }

  async bulkAction(
    action: InboxBulkActionKind,
    targets?: InboxItemTarget[],
    ids?: string[],
    filter?: InboxBulkFilter,
    asOf?: string
  ): Promise<InboxBulkReply | null> {
    return this.runInboxAction<InboxBulkReply | null>('inbox', null,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<InboxBulkReply | null> => {
        const effectiveAsOf = asOf || (filter ? (this.listAsOf || new Date().toISOString()) : undefined);
        // Named items go in batches, one after another (a hub from before #31188 refuses more than INBOX_BULK_BATCH in
        // one request); a batch that fails keeps its items and the others' still count.
        const replies: InboxBulkReply[] = [];
        let lost: string[] = [];
        let firstError: Error | null = null;
        for (const batch of inboxBulkBatches(targets, ids, filter !== undefined)) {
          try {
            const body = buildInboxBulkBody(action, batch.targets, batch.ids, filter, effectiveAsOf);
            const raw = await owner.repo.call(inboxBulkPath(owner.managerId), 'POST', body, util.generateRandomUUID(), current);
            if (!current()) return null;
            replies.push(parseInboxBulkReply(raw));
          } catch (error) {
            if (!current()) return null;
            if (!firstError) firstError = error as Error;
            lost = lost.concat(inboxBulkBatchIds(batch));
          }
        }
        if (!replies.length) {
          this.error = this.errorCode(firstError || new Error('offline'));
          return null;
        }
        const reply = mergeInboxBulkReplies(replies, lost);
        this.applyUpdatedInboxRecords(reply.changed);
        this.lastBulkUndoIds = reply.undoIds.length ? reply.undoIds : reply.ids;
        if (reply.ids.length || reply.changed.length || lost.length) void this.refresh();
        if (firstError) this.error = this.errorCode(firstError); // after refresh() clears it
        return reply;
      });
  }

  async doneBatch(doneFlag: boolean, targets: InboxItemTarget[]): Promise<InboxBulkReply | null> {
    if (!targets.length) return null;
    return this.runInboxAction<InboxBulkReply | null>('inbox', null,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<InboxBulkReply | null> => {
        const raw = await owner.repo.call(inboxDoneBatchPath(owner.managerId), 'POST', buildInboxDoneBatchBody(doneFlag, targets), util.generateRandomUUID(), current);
        if (!current()) return null;
        const reply = parseInboxBulkReply(raw);
        // /done's changed rows are the only proof of a write. Reject
        // contradictory or foreign records before updating any local detail.
        const eligible = new Set<string>(targets.map((target: InboxItemTarget) => target.id));
        for (const id of reply.unchanged.concat(reply.failed)) eligible.delete(id);
        for (const skip of reply.skipped) eligible.delete(skip.id);
        for (const entry of reply.changed) {
          const manager = Wire.text(entry, 'manager') || Wire.text(entry, 'manager_id');
          if (!eligible.delete(Wire.text(entry, 'id')) || (manager && manager !== owner.managerId) ||
            isDataDone(entry) !== doneFlag) {
            void this.refresh();
            this.error = 'request_updated';
            return null;
          }
        }
        this.applyUpdatedInboxRecords(reply.changed);
        void this.refresh();
        return reply;
      });
  }

  async loadTree(kind: string, id: string, row?: ResourceRow): Promise<InboxTreeData | null> {
    if (!kind || !id) return null;
    if ((row && !this.isLocalInboxRow(row)) ||
      (!row && kind === 'inbox' && this.selected.kind === 'inbox' && this.selected.id === id && !this.isLocalInboxRow(this.selected))) {
      this.error = 'request_updated';
      return null;
    }
    let owner: OwnerSnapshot;
    try { owner = this.captureScope(); } catch (_) { return null; }
    const ticket = this.treeSlot.begin();
    const current = (): boolean => this.treeSlot.owns(ticket) && this.ownsScope(owner);
    this.itemTreeError = '';
    try {
      const raw = await owner.repo.call(inboxTreePath(kind, id, owner.managerId));
      if (!current()) return null;
      const tree = parseInboxTreeData(raw);
      this.itemTree = tree;
      return tree;
    } catch (error) {
      if (current()) this.itemTreeError = this.errorCode(error as Error);
      return null;
    } finally {
      this.treeSlot.finish(ticket);
    }
  }

  async setParent(itemId: string, parent: InboxParentRef | null, row?: ResourceRow,
    item?: Record<string, Object>): Promise<InboxParentUpdateResult> {
    if (!itemId) return { ok: false, conflict: false, error: 'invalid_item' };
    const declined: InboxParentUpdateResult = { ok: false, conflict: false, error: 'request_updated' };
    if ((row && !this.isLocalInboxRow(row)) || (item && !this.isLocalInboxItem(item)) ||
      (!row && (!item || item === this.detail) && this.selected.kind === 'inbox' && this.selected.id === itemId && !this.isLocalInboxRow(this.selected))) {
      this.error = 'request_updated';
      return declined;
    }
    return this.runInboxAction<InboxParentUpdateResult>('inbox', declined,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<InboxParentUpdateResult> => {
        const raw = await owner.repo.call(inboxParentPath(itemId, owner.managerId), 'PUT', buildInboxParentBody(parent), util.generateRandomUUID(), current);
        if (!current()) return declined;
        const itemObj = Object.keys(Wire.object(raw, 'item')).length ? Wire.object(raw, 'item') : raw;
        if (Wire.text(itemObj, 'id')) this.applyUpdatedInboxRecords([itemObj]);
        if (this.selected.kind === 'inbox' && this.selected.id && this.isLocalInboxRow(this.selected)) {
          await this.loadTree('inbox', this.selected.id, this.selected);
        } else if (!this.selected.id) {
          await this.loadTree('inbox', itemId, row);
        }
        return { ok: true, conflict: false, error: '' };
      }, (error: Error): InboxParentUpdateResult => {
        const status = error instanceof HttpFailure ? error.status : Wire.number(error as Object as Record<string, Object>, 'status', 0);
        const code = error instanceof HttpFailure ? error.code : this.errorCode(error as Error);
        const conflict = isParentCycleError(status, code);
        const message = conflict ? 'inbox_parent_cycle' : this.errorCode(error as Error);
        this.error = message;
        return { ok: false, conflict, error: message };
      });
  }

  async loadPolicies(): Promise<InboxPolicy[]> {
    let owner: OwnerSnapshot;
    try { owner = this.captureScope(); } catch (error) {
      this.policiesError = error instanceof Error ? error.message : 'offline';
      return [];
    }
    const ticket = this.policiesSlot.begin();
    const current = (): boolean => this.policiesSlot.owns(ticket) && this.ownsScope(owner);
    this.policiesError = '';
    try {
      const raw = await owner.repo.call(inboxPoliciesPath(owner.managerId));
      if (!current()) return [];
      const list = parseInboxPoliciesList(raw);
      this.policies = list;
      return list;
    } catch (error) {
      if (current()) this.policiesError = this.errorCode(error as Error);
      return [];
    } finally {
      this.policiesSlot.finish(ticket);
    }
  }

  async createPolicy(itemId: string, tag: string, tier: InboxPolicyTier, twin: InboxPolicyTwin,
    item?: Record<string, Object>): Promise<InboxPolicy | null> {
    if (!itemId || !tag) return null;
    if ((item && !this.isLocalInboxItem(item)) ||
      ((!item || item === this.detail) && this.selected.kind === 'inbox' && this.selected.id === itemId && !this.isLocalInboxRow(this.selected))) {
      this.error = 'request_updated';
      return null;
    }
    return this.runInboxAction<InboxPolicy | null>('policies', null,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<InboxPolicy | null> => {
        const raw = await owner.repo.call(inboxPoliciesPath(owner.managerId), 'POST', buildCreateInboxPolicyBody(itemId, tag, tier, twin), util.generateRandomUUID(), current);
        if (!current()) return null;
        const created = parseInboxPolicy(Wire.object(raw, 'policy'));
        await this.loadPolicies();
        if (current()) await this.refresh();
        return created;
      });
  }

  async patchPolicy(policyId: string, tier: InboxPolicyTier, twin: InboxPolicyTwin): Promise<boolean> {
    if (!policyId) return false;
    return this.runInboxAction<boolean>('policies', false,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<boolean> => {
        await owner.repo.call(inboxPolicyPath(policyId, owner.managerId), 'PATCH', buildUpdateInboxPolicyBody(tier, twin), util.generateRandomUUID(), current);
        if (!current()) return false;
        await this.loadPolicies();
        if (current()) await this.refresh();
        return true;
      });
  }

  async deletePolicy(policyId: string): Promise<boolean> {
    if (!policyId) return false;
    return this.runInboxAction<boolean>('policies', false,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<boolean> => {
        await owner.repo.call(inboxPolicyPath(policyId, owner.managerId), 'DELETE', {}, util.generateRandomUUID(), current);
        if (!current()) return false;
        this.policiesSlot.invalidate();
        this.policies = this.policies.filter((p: InboxPolicy) => p.id !== policyId);
        await this.refresh();
        return true;
      });
  }

  async loadMutes(): Promise<InboxMute[]> {
    let owner: OwnerSnapshot;
    try { owner = this.captureScope(); } catch (error) {
      this.mutesError = error instanceof Error ? error.message : 'offline';
      return [];
    }
    const ticket = this.mutesSlot.begin();
    const current = (): boolean => this.mutesSlot.owns(ticket) && this.ownsScope(owner);
    this.mutesError = '';
    try {
      const raw = await owner.repo.call(inboxMutesPath(owner.managerId));
      if (!current()) return [];
      const list = parseInboxMutesList(raw);
      this.mutes = list;
      return list;
    } catch (error) {
      if (current()) this.mutesError = this.errorCode(error as Error);
      return [];
    } finally {
      this.mutesSlot.finish(ticket);
    }
  }

  async muteItem(itemId: string, tag: string, item?: Record<string, Object>): Promise<InboxMute | null> {
    if (!itemId || !tag) return null;
    if ((item && !this.isLocalInboxItem(item)) ||
      ((!item || item === this.detail) && this.selected.kind === 'inbox' && this.selected.id === itemId && !this.isLocalInboxRow(this.selected))) {
      this.error = 'request_updated';
      return null;
    }
    return this.runInboxAction<InboxMute | null>('mutes', null,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<InboxMute | null> => {
        const raw = await owner.repo.call(inboxMutesPath(owner.managerId), 'POST', buildCreateInboxMuteBody(itemId, tag), util.generateRandomUUID(), current);
        if (!current()) return null;
        const mute = parseInboxMute(Wire.object(raw, 'mute'));
        await this.loadMutes();
        if (current()) await this.refresh();
        return mute;
      });
  }

  async deleteMute(muteId: string): Promise<boolean> {
    if (!muteId) return false;
    return this.runInboxAction<boolean>('mutes', false,
      async (owner: OwnerSnapshot, current: () => boolean): Promise<boolean> => {
        await owner.repo.call(inboxMutePath(muteId, owner.managerId), 'DELETE', {}, util.generateRandomUUID(), current);
        if (!current()) return false;
        this.mutesSlot.invalidate();
        this.mutes = this.mutes.filter((m: InboxMute) => m.id !== muteId);
        return true;
      });
  }

  private replyPreviewCurrent(owner: OwnerSnapshot, itemId: string): () => boolean {
    const edit = this.draftCommitSeq, target = this.replyTargetSnapshot();
    return (): boolean => this.owns(owner) && this.selected.id === itemId && this.draftReady &&
      this.draftCommitSeq === edit && this.replyTargetSnapshot() === target && this.ownsReplyDraft(owner, this.selected);
  }

  private replyPreview(data: Record<string, Object>, draft: string, mentions: Object | undefined,
    current: () => boolean): InboxReplyPreview {
    const agent = Wire.object(data, 'agent');
    return {
      draft,
      rawAgent: agent,
      changes: parseAgentDocChanges(data),
      sessionKey: isAgentSessionKeyAvailable(data),
      mentions: parseOutboundMentions(mentions || agent['mentions'] || data['mentions']),
      current
    };
  }

  savedReplyPreview(itemId: string): InboxReplyPreview | null {
    if (!itemId || itemId !== this.selected.id || !this.draftReady) return null;
    let owner: OwnerSnapshot;
    try { owner = this.capture(); } catch (_) { return null; }
    const draft = Wire.text(Wire.object(this.detail, 'agent'), 'draft');
    return this.replyPreview(this.detail, draft, undefined, this.replyPreviewCurrent(owner, itemId));
  }

  async fetchDraftReply(itemId: string, instruction: string = ''): Promise<InboxReplyPreview | null> {
    if (!itemId || itemId !== this.selected.id || !this.draftReady) return null;
    if (!this.isLocalInboxRow(this.selected)) { this.error = 'request_updated'; return null; }
    const owner = this.capture(), current = this.replyPreviewCurrent(owner, itemId);
    try {
      const body: Record<string, Object> = instruction.trim() ? Wire.payload(['instruction'], [instruction.trim()]) : {};
      const raw = await owner.repo.call(inboxDraftPath(itemId, owner.managerId), 'POST', body, util.generateRandomUUID(), current);
      if (!current()) return null;
      const item = Wire.object(raw, 'item');
      const data = Object.keys(item).length ? item : raw;
      if (Wire.text(data, 'id', itemId) !== itemId) return null;
      const draft = Wire.text(raw, 'text', Wire.text(raw, 'draft', Wire.text(Wire.object(data, 'agent'), 'draft')));
      return this.replyPreview(data, draft, raw['mentions'], current);
    } catch (error) {
      if (!current()) return null;
      throw new Error(this.errorCode(error as Error));
    }
  }

  private async readFolders(owner: OwnerSnapshot, current: () => boolean): Promise<void> {
    try {
      const raw = await owner.repo.call(inboxFoldersPath(true, owner.managerId));
      if (!current()) return;
      const state = parseInboxFoldersState(raw);
      this.foldersSupported = true;
      this.foldersEnabled = state.enabled;
      this.folderRules = state.rules;
      this.folders = state.folders;
      this.foldersError = '';
    } catch (error) {
      if (!current()) return;
      if (error instanceof HttpFailure && [404, 405, 501].includes(error.status)) {
        this.foldersSupported = false;
        this.foldersEnabled = false;
        this.folders = [];
      } else {
        this.listMetadata.retry();
      }
    }
  }

  async loadFolders(): Promise<void> {
    let owner: OwnerSnapshot;
    try { owner = this.captureScope(); } catch (_) { return; }
    const current = (): boolean => this.ownsScope(owner);
    await this.readFolders(owner, current);
  }

  setFolderFilter(folderPath: string): void {
    this.folderFilter = folderPath;
  }

  private itemFolderPaths(): string[] {
    const out: string[] = [];
    for (const row of this.items.concat(this.doneItems)) {
      const p = itemFolderPath(row.readData());
      if (p) out.push(p);
    }
    return out;
  }

  folderTreeNodes(): InboxFolderTreeNode[] {
    return flattenInboxFolderTree(buildInboxFolderTree(this.folders, this.itemFolderPaths()));
  }

  knownFolderPaths(): string[] {
    return knownInboxFolderPaths(this.folders, this.itemFolderPaths());
  }

  unfiledCounts(): InboxFolderCountSummary {
    const list: InboxFiledItemLike[] = [];
    const seen = new Set<string>();
    for (const row of this.items.concat(this.doneItems)) {
      const key = row.key();
      if (seen.has(key)) continue;
      seen.add(key);
      const data = row.readData();
      list.push({ folder: itemFolderPath(data), done: !!Wire.text(data, 'done_at') || row.isDone() });
    }
    return countUnfiledInboxItems(list);
  }

  async saveFolderSettings(enabled?: boolean, rules?: string): Promise<boolean> {
    let owner: OwnerSnapshot;
    try { owner = this.captureScope(); } catch (error) {
      this.foldersError = error instanceof Error ? error.message : 'offline';
      return false;
    }
    if (this.foldersBusy) return false;
    this.foldersBusy = true;
    this.foldersError = '';
    try {
      const body = buildInboxFoldersConfigPayload(enabled, rules);
      const raw = await owner.repo.call(
        inboxFoldersPath(true, owner.managerId),
        'PUT',
        body,
        util.generateRandomUUID(),
        () => this.ownsScope(owner)
      );
      if (!this.ownsScope(owner)) return false;
      const state = parseInboxFoldersState(raw);
      this.foldersSupported = true;
      this.foldersEnabled = state.enabled;
      this.folderRules = state.rules;
      this.folders = state.folders;
      return true;
    } catch (error) {
      if (this.ownsScope(owner)) this.foldersError = this.errorCode(error as Error);
      return false;
    } finally {
      if (this.ownsScope(owner)) this.foldersBusy = false;
    }
  }

  async moveItemToFolder(itemId: string, mode: InboxFolderMoveMode, folderPath: string = '', row?: ResourceRow): Promise<boolean> {
    if (!itemId) return false;
    if ((row && !this.isLocalInboxRow(row)) ||
      (!row && this.selected.kind === 'inbox' && this.selected.id === itemId && !this.isLocalInboxRow(this.selected))) {
      this.error = 'request_updated';
      return false;
    }
    let owner: OwnerSnapshot;
    try { owner = this.captureScope(); } catch (error) {
      this.foldersError = error instanceof Error ? error.message : 'offline';
      return false;
    }
    if (this.foldersBusy) return false;
    const body: Record<string, Object> = {};
    if (mode === 'auto') {
      body['folder'] = inboxJsonNull();
    } else if (mode === 'unfile') {
      body['folder'] = '';
    } else {
      const clean = normalizeInboxFolderPath(folderPath);
      if (!clean) {
        this.foldersError = 'inbox_folder_invalid_empty';
        return false;
      }
      body['folder'] = clean;
    }
    this.foldersBusy = true;
    this.foldersError = '';
    try {
      const raw = await owner.repo.call(
        inboxItemFolderPath(itemId, owner.managerId),
        'PUT',
        body,
        util.generateRandomUUID(),
        () => this.ownsScope(owner)
      );
      if (!this.ownsScope(owner)) return false;
      const itemObj = Wire.object(raw, 'item');
      const updated = Object.keys(itemObj).length ? itemObj : raw;
      if (Wire.text(updated, 'id')) {
        this.applyUpdatedInboxRecords([updated]);
      }
      await this.readFolders(owner, () => this.ownsScope(owner));
      return true;
    } catch (error) {
      if (this.ownsScope(owner)) this.foldersError = this.errorCode(error as Error);
      return false;
    } finally {
      if (this.ownsScope(owner)) this.foldersBusy = false;
    }
  }

  // ── Inbox linked-task progress projection, follow targets & TaskInboxRoutes governance ──

  rowLinkedTasks(row: ResourceRow): TasksKernelLinkedTask[] {
    if (row.kind !== 'inbox') return [];
    return parseInboxLinkedTasks(row.data());
  }

  rowPrimaryConfirmedTask(row: ResourceRow): TasksKernelLinkedTask | undefined {
    if (row.kind !== 'inbox') return undefined;
    return primaryConfirmedLinkedTask(parseInboxLinkedTasks(row.data()));
  }

  rowFollow(row: ResourceRow): TasksKernelInboxFollow | undefined {
    if (row.kind !== 'inbox') return undefined;
    return parseInboxFollow(row.data());
  }

  rowFollowTarget(row: ResourceRow): TasksKernelInboxFollowTarget | undefined {
    if (row.kind !== 'inbox') return undefined;
    const data = row.data();
    return resolveInboxFollowTarget(parseInboxFollow(data), parseInboxLinkedTasks(data));
  }

  rowNowState(row: ResourceRow): TasksKernelInboxNowState {
    if (row.kind !== 'inbox') return '';
    return normalizeInboxNowState(Wire.text(row.data(), 'now'));
  }

  rowConnectorThreadState(row: ResourceRow): TasksKernelConnectorThreadState {
    if (row.kind !== 'inbox') return '';
    return normalizeConnectorThreadState(Wire.text(Wire.object(row.data(), 'connector'), 'thread_state'));
  }

  detailFollowTarget(): TasksKernelInboxFollowTarget | undefined {
    return resolveInboxFollowTarget(this.detailFollow, this.detailLinkedTasks);
  }

  isRowWaiting(row: ResourceRow): boolean {
    if (row.kind !== 'inbox') return false;
    return isDataWaiting(row.data());
  }

  isDetailWaiting(): boolean {
    if (this.selected.kind !== 'inbox') return false;
    const data = Object.keys(this.detail).length > 0 ? this.detail : this.selected.data();
    return isDataWaiting(data);
  }

  private matchesNormalizedScope(
    candidate: ResourceRow,
    ownerGroup: string,
    ownerManager: string,
    defaultManager: string,
    targetGroup: string,
    targetManager: string
  ): boolean {
    const candGroup = (candidate.group || ownerGroup || '').trim();
    if (targetGroup && candGroup !== targetGroup) return false;
    const candManager = (candidate.manager || ownerManager || defaultManager || '').trim();
    return candManager === targetManager;
  }

  resolveLinkedTask(taskId: string, title: string, row: ResourceRow = this.selected): ResourceRow | undefined {
    const cleanId = (taskId || '').trim();
    const client = this.client;
    if (!cleanId || !client) return undefined;
    const defaultManager = (client.rosterDefaultId || '').trim();
    const targetGroup = (row.group || client.profile.id || '').trim();
    const rawTargetManager = (row.manager || client.profile.manager || '').trim();
    const targetManager = (rawTargetManager || defaultManager).trim();
    const todos = Array.isArray(client.todos) ? client.todos : [];
    const existing = todos.find((candidate: ResourceRow) =>
      candidate.id === cleanId &&
      this.matchesNormalizedScope(candidate, client.profile.id, client.profile.manager, defaultManager, targetGroup, targetManager)
    );
    if (existing) return existing;
    const todoRow = new ResourceRow(cleanId, title || cleanId, 'todo');
    todoRow.manager = rawTargetManager;
    todoRow.group = targetGroup;
    todoRow.raw = JSON.stringify(Wire.payload(['id', 'title', 'manager'], [cleanId, title || cleanId, rawTargetManager]));
    return todoRow;
  }

  async resolveLinkedLeaderSession(
    task: TasksKernelLinkedTask,
    target: TasksKernelSessionTarget,
    row: ResourceRow = this.selected
  ): Promise<ResourceRow | undefined> {
    const client = this.client;
    const machineId = (target.machineId || '').trim();
    const sessionId = (target.sessionId || '').trim();
    if (!client || !machineId || !sessionId) return undefined;

    const defaultManager = (client.rosterDefaultId || '').trim();
    const targetGroup = (row.group || client.profile.id || '').trim();
    const rawTargetManager = (row.manager || client.profile.manager || '').trim();
    const targetManager = (rawTargetManager || defaultManager).trim();

    const findInPool = (pool: ResourceRow[], ownerGroup: string, ownerManager: string): ResourceRow | undefined => {
      return pool.find((candidate: ResourceRow) =>
        candidate.machine === machineId &&
        (candidate.session || candidate.id) === sessionId &&
        this.matchesNormalizedScope(candidate, ownerGroup, ownerManager, defaultManager, targetGroup, targetManager)
      );
    };

    const localConversations = Array.isArray(client.conversations) ? client.conversations : [];
    const localDirectory = Array.isArray(client.directorySessions) ? client.directorySessions : [];
    const localSessions = Array.isArray(client.sessions) ? client.sessions : [];
    const localMatch =
      findInPool(localConversations, client.profile.id, client.profile.manager) ||
      findInPool(localDirectory, client.profile.id, '') ||
      findInPool(localSessions, client.profile.id, client.profile.manager);
    if (localMatch) return localMatch;

    let owner: OwnerSnapshot | undefined = undefined;
    try { owner = this.capture(row); } catch (_) { owner = undefined; }

    const sessionTitle = target.leaderName || task.title || sessionId;
    const probe = new ResourceRow(sessionId, sessionTitle, 'conversation');
    probe.machine = machineId;
    probe.session = sessionId;
    probe.manager = rawTargetManager;
    probe.group = targetGroup;

    let view: ClientModel | undefined = undefined;
    const clientNormManager = (client.profile.manager || defaultManager).trim();
    if (targetGroup === (client.profile.id || '').trim() && targetManager === clientNormManager) {
      view = client;
    } else if (typeof client.directoryOwnerFor === 'function') {
      view = client.directoryOwnerFor(probe);
    }
    if (!view && typeof client.viewFor === 'function') {
      try {
        view = await client.viewFor(probe, false);
      } catch (error) {
        if (owner && this.owns(owner)) {
          this.taskLinkError = this.taskLinkErrorMessage(error as Error);
        }
        return undefined;
      }
      if (owner && !this.owns(owner)) return undefined;
    }

    if (view) {
      const viewConversations = Array.isArray(view.conversations) ? view.conversations : [];
      const viewSessions = Array.isArray(view.sessions) ? view.sessions : [];
      const viewMatch = findInPool(
        viewConversations.concat(viewSessions),
        view.profile.id,
        view.profile.manager
      );
      if (viewMatch) return viewMatch;

      if (view.connected && typeof view.resolveSessionByIds === 'function') {
        try {
          const resolved = await view.resolveSessionByIds(machineId, sessionId, true);
          if (owner && !this.owns(owner)) return undefined;
          if (resolved) {
            if (!resolved.group) resolved.group = targetGroup;
            if (!resolved.manager && view.profile.manager) resolved.manager = view.profile.manager;
            return resolved;
          }
        } catch (_) {
          if (owner && !this.owns(owner)) return undefined;
        }
      }
    }

    const fallbackRow = new ResourceRow(sessionId, sessionTitle, 'conversation');
    fallbackRow.machine = machineId;
    fallbackRow.session = sessionId;
    fallbackRow.manager = view ? view.profile.manager : rawTargetManager;
    fallbackRow.group = targetGroup;
    fallbackRow.raw = JSON.stringify(Wire.payload(
      ['id', 'session_id', 'machine_id', 'manager', 'title', 'assistant'],
      [sessionId, sessionId, machineId, fallbackRow.manager, sessionTitle, true]
    ));
    return fallbackRow;
  }

  private rosterEntriesOf(client: ClientModel): TasksKernelManagerEntry[] {
    const rawManagers = client.managers;
    if (!Array.isArray(rawManagers)) return [];
    return rawManagers.map((m: ResourceRow): TasksKernelManagerEntry => buildTasksKernelRosterEntry(m.id, m.state, m.data()));
  }

  private viewerRoleOf(client: ClientModel | undefined = this.client): string {
    if (!client) return '';
    return (client.viewerRole || '').trim();
  }

  canGovernLinkedTasks(row: ResourceRow = this.selected): boolean {
    if (!this.active || this.referenceMode || !this.client || !this.client.connected) return false;
    if (row.kind !== 'inbox' || !row.id) return false;
    const defaultManager = (this.client.rosterDefaultId || '').trim();
    const targetManager = (row.manager || this.client.profile.manager || defaultManager).trim();
    const capInput: TasksKernelCapabilityInput = {
      features: Array.isArray(this.client.features) ? this.client.features : [],
      roster: this.rosterEntriesOf(this.client),
      defaultManager,
      targetManager
    };
    return canGovernInboxTaskLinks(capInput, this.viewerRoleOf(this.client));
  }

  private taskLinkTargetManager(owner: OwnerSnapshot, row: ResourceRow): string {
    return (row.manager || owner.managerId || '').trim();
  }

  private taskLinkDefaultOwner(owner: OwnerSnapshot): string {
    return (owner.client.rosterDefaultId || '').trim();
  }

  private taskLinkActionKey(scope: string, targetManager: string, inboxId: string, taskId: string): string {
    return scope + '\u0000' + targetManager + '\u0000' + inboxId + '\u0000' + taskId;
  }

  private taskLinkRowPrefix(scope: string, targetManager: string, inboxId: string): string {
    return scope + '\u0000' + targetManager + '\u0000' + inboxId + '\u0000';
  }

  private syncSelectedTaskLinkBusy(): void {
    const row = this.selected;
    if (!this.client || !row.id || row.kind !== 'inbox') {
      this.taskLinkActionBusy = false;
      this.taskLinkActionTaskId = '';
      this.taskLinkActionKind = '';
      return;
    }
    const scope = this.client.scope();
    const targetManager = (row.manager || this.client.profile.manager || '').trim();
    const prefix = this.taskLinkRowPrefix(scope, targetManager, row.id);
    let activeTaskId = '';
    this.taskLinkInFlight.forEach((key: string) => {
      if (!activeTaskId && key.startsWith(prefix)) {
        activeTaskId = key.slice(prefix.length);
      }
    });
    this.taskLinkActionBusy = activeTaskId.length > 0;
    if (!this.taskLinkActionBusy) {
      this.taskLinkActionTaskId = '';
      this.taskLinkActionKind = '';
    } else if (!this.taskLinkActionTaskId) {
      this.taskLinkActionTaskId = activeTaskId;
    }
  }

  isTaskLinkBusy(taskId: string, row: ResourceRow = this.selected): boolean {
    const _rev = this.taskLinkBusyRevision;
    if (_rev < 0) return false;
    const cleanTaskId = (taskId || '').trim();
    if (!cleanTaskId || !row.id || !this.client) return false;
    const scope = this.client.scope();
    const targetManager = (row.manager || this.client.profile.manager || '').trim();
    return this.taskLinkInFlight.has(this.taskLinkActionKey(scope, targetManager, row.id, cleanTaskId));
  }

  private taskLinkErrorMessage(error: Error): string {
    return resolveInboxTaskLinkErrorMessage(toHttpErrorInput(error));
  }

  private reportTaskLinkAuthFailure(owner: OwnerSnapshot, error: Error): void {
    if (error instanceof HttpFailure && error.status === 401 && typeof owner.client.reportError === 'function') {
      owner.client.reportError(error);
    }
  }

  private async refreshSelectedProjection(owner: OwnerSnapshot, row: ResourceRow): Promise<void> {
    try {
      const result = await owner.repo.call(this.targetPath(row));
      if (!this.owns(owner)) return;
      const item = Wire.object(result, 'item');
      const data = Object.keys(item).length ? item : result;
      const updated = this.detailRow(data, row);
      if (updated.id && updated.id !== row.id) return;
      updated.id = row.id;
      this.selected = updated;
      this.selectedKey = updated.key();
      this.detail = data;
      this.syncDetailProjection(data);
      this.items = updateResourceList(this.items, updated);
      this.doneItems = updateResourceList(this.doneItems, updated);
    } catch (error) {
      if (this.owns(owner)) this.reportTaskLinkAuthFailure(owner, error as Error);
      // Preserve the acknowledged link mutation even if the follow-up item refresh fails.
    }
  }

  async confirmLinkedTask(taskId: string): Promise<boolean> {
    const cleanTaskId = (taskId || '').trim();
    const row = this.selected;
    if (!cleanTaskId || !this.canGovernLinkedTasks(row)) return false;
    let owner: OwnerSnapshot;
    try { owner = this.capture(row); } catch (error) {
      this.taskLinkError = error instanceof Error ? error.message : 'offline';
      return false;
    }
    const targetManager = this.taskLinkTargetManager(owner, row);
    const defaultOwner = this.taskLinkDefaultOwner(owner);
    const actionKey = this.taskLinkActionKey(owner.scope, targetManager, row.id, cleanTaskId);
    if (this.taskLinkInFlight.has(actionKey)) return false;
    this.taskLinkInFlight.add(actionKey);
    this.taskLinkBusyRevision++;
    this.taskLinkActionBusy = true;
    this.taskLinkActionTaskId = cleanTaskId;
    this.taskLinkActionKind = 'confirm';
    this.taskLinkError = '';
    let succeeded = false;
    let isAuthFailure = false;
    let shouldRefresh = false;
    try {
      try {
        await owner.repo.confirmInboxTaskLink(cleanTaskId, row.id, targetManager, (): boolean => this.owns(owner), defaultOwner);
        succeeded = true;
        shouldRefresh = true;
      } catch (error) {
        const err = error as Error;
        isAuthFailure = err instanceof HttpFailure && err.status === 401;
        shouldRefresh = !isAuthFailure;
        if (this.owns(owner)) {
          this.reportTaskLinkAuthFailure(owner, err);
          this.taskLinkError = this.taskLinkErrorMessage(err);
        }
      }
      if (shouldRefresh && !isAuthFailure && this.owns(owner)) {
        await this.refreshSelectedProjection(owner, row);
      }
      return succeeded && this.owns(owner);
    } finally {
      this.taskLinkInFlight.delete(actionKey);
      this.taskLinkBusyRevision++;
      this.syncSelectedTaskLinkBusy();
    }
  }

  async dismissLinkedTask(taskId: string): Promise<boolean> {
    const cleanTaskId = (taskId || '').trim();
    if (!cleanTaskId) return false;
    const match = this.detailLinkedTasks.find((t: TasksKernelLinkedTask) => t.id === cleanTaskId);
    if (match) return this.unlinkLinkedTask(match);
    const fallback: TasksKernelLinkedTask = {
      id: cleanTaskId,
      title: '',
      phase: 'unknown',
      rawPhase: '',
      via: 'link',
      rawVia: 'link',
      binding_id: '',
      following: false,
      link_id: '',
      link_state: 'suggested',
      rawLinkState: 'suggested',
      source_kind: '',
      rawSourceKind: '',
      confidence: '',
      rawConfidence: '',
      rawProgressState: '',
      progress_summary: '',
      progress_on: '',
      progress_at: '',
      leader_name: '',
      leader_machine_id: '',
      leader_session_id: '',
      status_line: ''
    };
    return this.unlinkLinkedTask(fallback);
  }

  async unlinkLinkedTask(task: TasksKernelLinkedTask): Promise<boolean> {
    const cleanTaskId = (task.id || '').trim();
    const row = this.selected;
    if (!cleanTaskId || !this.canGovernLinkedTasks(row)) return false;
    if (task.via === 'entity' && !task.binding_id.trim()) return false;
    let owner: OwnerSnapshot;
    try { owner = this.capture(row); } catch (error) {
      this.taskLinkError = error instanceof Error ? error.message : 'offline';
      return false;
    }
    const targetManager = this.taskLinkTargetManager(owner, row);
    const defaultOwner = this.taskLinkDefaultOwner(owner);
    const actionKey = this.taskLinkActionKey(owner.scope, targetManager, row.id, cleanTaskId);
    if (this.taskLinkInFlight.has(actionKey)) return false;
    const isEntityStop = task.via === 'entity' && task.binding_id.trim().length > 0;
    const kind = isEntityStop ? 'stop_following' : isSuggestedLinkedTask(task) ? 'dismiss' : 'unlink';
    this.taskLinkInFlight.add(actionKey);
    this.taskLinkBusyRevision++;
    this.taskLinkActionBusy = true;
    this.taskLinkActionTaskId = cleanTaskId;
    this.taskLinkActionKind = kind;
    this.taskLinkError = '';
    let succeeded = false;
    let isAuthFailure = false;
    let shouldRefresh = false;
    try {
      try {
        if (isEntityStop) {
          try {
            await owner.repo.deleteExternalBinding(task.binding_id.trim(), targetManager, (): boolean => this.owns(owner), defaultOwner);
          } catch (bindError) {
            if (!(bindError instanceof HttpFailure && bindError.status === 404)) {
              throw (bindError instanceof Error ? bindError : new Error(String(bindError)));
            }
          }
          shouldRefresh = true;
          if (!this.owns(owner)) return false;
        }
        await owner.repo.unlinkInboxTaskLink(cleanTaskId, row.id, targetManager, (): boolean => this.owns(owner), defaultOwner);
        succeeded = true;
        shouldRefresh = true;
      } catch (error) {
        const err = error as Error;
        isAuthFailure = err instanceof HttpFailure && err.status === 401;
        shouldRefresh = !isAuthFailure;
        if (this.owns(owner)) {
          this.reportTaskLinkAuthFailure(owner, err);
          this.taskLinkError = this.taskLinkErrorMessage(err);
        }
      }
      if (shouldRefresh && !isAuthFailure && this.owns(owner)) {
        await this.refreshSelectedProjection(owner, row);
      }
      return succeeded && this.owns(owner);
    } finally {
      this.taskLinkInFlight.delete(actionKey);
      this.taskLinkBusyRevision++;
      this.syncSelectedTaskLinkBusy();
    }
  }

  async rebindLinkedTask(taskId: string, toTaskId: string): Promise<boolean> {
    const cleanTaskId = (taskId || '').trim();
    const cleanTarget = (toTaskId || '').trim();
    const row = this.selected;
    if (!cleanTaskId || !cleanTarget || cleanTaskId === cleanTarget || !this.canGovernLinkedTasks(row)) {
      return false;
    }
    let owner: OwnerSnapshot;
    try { owner = this.capture(row); } catch (error) {
      this.taskLinkError = error instanceof Error ? error.message : 'offline';
      return false;
    }
    const targetManager = this.taskLinkTargetManager(owner, row);
    const defaultOwner = this.taskLinkDefaultOwner(owner);
    const actionKey = this.taskLinkActionKey(owner.scope, targetManager, row.id, cleanTaskId);
    if (this.taskLinkInFlight.has(actionKey)) return false;
    this.taskLinkInFlight.add(actionKey);
    this.taskLinkBusyRevision++;
    this.taskLinkActionBusy = true;
    this.taskLinkActionTaskId = cleanTaskId;
    this.taskLinkActionKind = 'rebind';
    this.taskLinkError = '';
    let succeeded = false;
    let isAuthFailure = false;
    let shouldRefresh = false;
    try {
      try {
        await owner.repo.rebindInboxTaskLink(cleanTaskId, row.id, cleanTarget, targetManager, (): boolean => this.owns(owner), defaultOwner);
        succeeded = true;
        shouldRefresh = true;
      } catch (error) {
        const err = error as Error;
        isAuthFailure = err instanceof HttpFailure && err.status === 401;
        shouldRefresh = !isAuthFailure;
        if (this.owns(owner)) {
          this.reportTaskLinkAuthFailure(owner, err);
          this.taskLinkError = this.taskLinkErrorMessage(err);
        }
      }
      if (shouldRefresh && !isAuthFailure && this.owns(owner)) {
        await this.refreshSelectedProjection(owner, row);
      }
      return succeeded && this.owns(owner);
    } finally {
      this.taskLinkInFlight.delete(actionKey);
      this.taskLinkBusyRevision++;
      this.syncSelectedTaskLinkBusy();
    }
  }
}
