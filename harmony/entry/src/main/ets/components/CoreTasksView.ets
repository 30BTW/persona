import { LengthMetrics } from '@kit.ArkUI';
import { util } from '@kit.ArkTS';
import { i18n } from '@kit.LocalizationKit';
import {
  buildCoreTaskAcceptRequest,
  buildCoreTaskCreateRequest,
  buildCoreTaskDeleteRequest,
  buildCoreTaskDetailRequest,
  buildCoreTaskDoneCheckRequest,
  buildCoreTaskEditRequest,
  buildCoreTaskHandOffMessage,
  buildCoreTaskQuietRequest,
  buildCoreTaskRetryRequest,
  buildCoreTaskSeenRequest,
  buildCoreTasksListRequest,
  buildHandOffToExistingAgentRequest,
  buildNewAgentHandOffRawJson,
  combineNewAgentHandOffNotes,
  CORE_TASKS_FILTER_STORAGE_KEY,
  CORE_TASKS_SEARCH_DEBOUNCE_MS,
  CORE_TASKS_TAB_FILTERS,
  coreTaskIdleCueKey,
  coreTaskPhaseLabelKey,
  coreTaskPhaseTone,
  coreTaskWaitLabelKey,
  criterionObservedStateLabelKey,
  filterCoreTaskSummaries,
  formatCoreTaskStatusLabelKey,
  isTaskManagerOffline,
  isTaskNotFound,
  isTaskSearchUnavailable,
  isTasksContractsUnavailable,
  isTerminalCoreTaskPhase,
  mergeCoreTaskPages,
  normalizeRememberedCoreTasksFilter,
  offersCoreTaskHandOff,
  parseCoreTaskDetailResponse,
  parseCoreTasksListResponse,
  parseProgressEntryCount,
  projectCoreTaskCriterion,
  resolveProgressNoNewKey,
  resolveTasksCapability,
  shouldContinueCoreTaskPaging,
  supportsCoreTasksSearch
} from '../core/TasksKernel';
import type {
  CoreTasksTabFilter,
  TasksKernelAgentRef,
  TasksKernelAskOption,
  TasksKernelCapability,
  TasksKernelCounts,
  TasksKernelCriterionItem,
  TasksKernelDecisionItem,
  TasksKernelDetailResponse,
  TasksKernelGateItem,
  TasksKernelItemSummary,
  TasksKernelLinkItem,
  TasksKernelManagerEntry
} from '../core/TasksKernel';
import { clientLocale } from '../core/ClientLocale';
import { formatTaskIdleSince, hasDistinctIdleReason } from '../core/TaskIdleReason';
import { formatWhen } from '../core/TimeRule';
import type { TodoDecision } from '../core/TodoDecisions';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Motion } from '../design/Motion';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { TodoWorkspaceItem } from '../models/TodoWorkspace';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { HttpFailure } from '../platform/HubTransport';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { PersonaEmptyState } from './PersonaEmptyState';
import { PersonaSkeleton } from './PersonaSkeleton';
import { CardLinksView } from './CardLinksView';
import { SecondOpinionPanel } from './SecondOpinionPanel';
import { TodoDecisionsSection } from './TodoDecisionsSection';
import { decisionContentHash, supportsSecondOpinion } from '../core/CrossModelReview';
import type { SecondOpinionDecisionInput, SecondOpinionDecisionOption } from '../core/CrossModelReview';
import type { CardDeliverableInput, CardDeliverableLink } from '../core/CardLinks';
import { normalizeCardDeliverableLinks } from '../core/CardLinks';

const CORE_TASKS_PAGE_LIMIT: number = 50;

@ComponentV2
export struct CoreTasksView {
  @Require @Param model: ClientModel;
  @Param visible: boolean = true;
  @Param createRevision: number = 0;
  @Param initialTaskId: string = '';
  @Param initialTaskManager: string = '';
  @Param directDetailOnly: boolean = false;
  @Event onTitle: (title: string) => void = (_title: string) => {};
  @Event onFallbackPersonal?: () => void;
  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onScopedLink?: (address: string, manager: string) => void;
  @Event onHandOffNewAgent?: (taskRow: ResourceRow) => void;

  private coreTaskAskHash(d: TasksKernelDetailResponse): string {
    const ask = d.task.ask;
    if (!ask) return '';
    const options: SecondOpinionDecisionOption[] = ask.options.map((opt: TasksKernelAskOption): SecondOpinionDecisionOption => {
      const mapped: SecondOpinionDecisionOption = {
        label: opt.label,
        leads_to: opt.leads_to
      };
      return mapped;
    });
    const input: SecondOpinionDecisionInput = {
      todo_id: d.task.id,
      asked_at: ask.asked_at,
      title: d.task.title,
      question: ask.question,
      headline: ask.headline || '',
      detail: ask.detail || '',
      recommend: ask.recommend,
      why_owner: ask.why_owner || '',
      cost_of_waiting: ask.cost_of_waiting || '',
      options
    };
    return decisionContentHash(input);
  }

  private coreTaskAskRecord(d: TasksKernelDetailResponse): Record<string, Object> {
    const ask = d.task.ask;
    const rec: Record<string, Object> = {};
    if (!ask) return rec;
    rec['asked_at'] = ask.asked_at;
    rec['question'] = ask.question;
    rec['headline'] = ask.headline || '';
    rec['detail'] = ask.detail || '';
    rec['recommend'] = ask.recommend;
    rec['why_owner'] = ask.why_owner || '';
    rec['cost_of_waiting'] = ask.cost_of_waiting || '';
    rec['options'] = ask.options.map((opt: TasksKernelAskOption): Record<string, Object> =>
      Wire.payload(['label', 'leads_to'], [opt.label, opt.leads_to])
    );
    return rec;
  }

  private openTaskLink(address: string, manager: string): void {
    if (this.onScopedLink) {
      this.onScopedLink(address, manager);
      return;
    }
    this.onLink(address);
  }

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private paneWidth: number = 360;
  @Local private filter: CoreTasksTabFilter = 'active';
  @Local private query: string = '';
  @Local private hubQuery: string = '';
  @Local private loadedHubQuery: string = '';
  @Local private searchRefused: boolean = false;
  @Local private tasks: TasksKernelItemSummary[] = [];
  @Local private counts: TasksKernelCounts = { open: 0, closed: 0, needs_you: 0 };
  @Local private nextCursor: string = '';
  @Local private etag: string = '';
  @Local private revision: string = '';
  @Local private loading: boolean = false;
  @Local private loadingMore: boolean = false;
  @Local private refreshing: boolean = false;
  @Local private loadError: string = '';
  @Local private contractsUnavailable: boolean = false;
  @Local private managerOffline: boolean = false;

  @Local private selectedTaskId: string = '';
  @Local private selectedTaskManager: string = '';
  @Local private detail: TasksKernelDetailResponse | undefined = undefined;
  @Local private detailLoading: boolean = false;
  @Local private detailError: string = '';
  @Local private detailNotFound: boolean = false;
  @Local private detailSheetOpen: boolean = false;
  @Local private actionBusy: boolean = false;

  @Local private composerOpen: boolean = false;
  @Local private newTitle: string = '';
  @Local private newNotes: string = '';
  @Local private creating: boolean = false;
  @Local private handOffSheetOpen: boolean = false;
  @Local private handOffMode: 'new' | 'existing' = 'new';
  @Local private handOffInstruction: string = '';
  @Local private handOffSessionKey: string = '';
  @Local private handOffBusy: boolean = false;
  @Local private handOffError: string = '';

  private mounted: boolean = false;
  private lastScope: string = '';
  private listSeq: number = 0;
  private filterSeq: number = 0;
  private detailSeq: number = 0;
  private opCounter: number = 0;
  private searchTimer: number = -1;
  private activeTextInputs: Set<string> = new Set<string>();

  private activeLocale(): string {
    const lang = (this.model.language || '').trim();
    if (lang && lang !== 'default') return clientLocale(lang);
    try {
      return clientLocale(i18n.System.getSystemLanguage());
    } catch (_) {
      return 'en';
    }
  }

  private setTextFieldFocused(fieldKey: string, focused: boolean): void {
    const hadFocus = this.activeTextInputs.size > 0;
    if (focused) this.activeTextInputs.add(fieldKey);
    else this.activeTextInputs.delete(fieldKey);
    const hasFocus = this.activeTextInputs.size > 0;
    if (!hadFocus && hasFocus) this.env.enterTextInput();
    else if (hadFocus && !hasFocus) this.env.leaveTextInput();
  }

  private clearTextInputsFocus(): void {
    if (this.activeTextInputs.size > 0) {
      this.activeTextInputs.clear();
      this.env.leaveTextInput();
    }
  }

  private criterionObservedStateText(observedState?: string): string {
    const clean = (observedState || '').trim();
    if (!clean) return '';
    const key = criterionObservedStateLabelKey(clean);
    return key ? tr(key) : clean;
  }

  private detailProgressEntryNumber(d: TasksKernelDetailResponse): number | undefined {
    const parsed = parseProgressEntryCount(d.progressView);
    return parsed !== undefined ? parsed : d.progressEntryCount;
  }

  private detailProgressNoNewText(d: TasksKernelDetailResponse): string {
    const entryCount = this.detailProgressEntryNumber(d);
    if (entryCount !== undefined) {
      return entryCount === 0 && !isTerminalCoreTaskPhase(d.task.phase) ? tr(resolveProgressNoNewKey()) : '';
    }
    if (d.roundsCount === 0 && !d.task.external_run && (!d.agents || d.agents.length === 0) && !isTerminalCoreTaskPhase(d.task.phase)) {
      return tr(resolveProgressNoNewKey());
    }
    return '';
  }

  private coreTaskAsTodoItem(d: TasksKernelDetailResponse): TodoWorkspaceItem {
    const item = new TodoWorkspaceItem();
    item.id = d.task.id;
    item.title = d.task.title;
    item.notes = d.task.notes;
    item.manager = d.task.manager;
    item.updatedAt = d.task.updated_at;
    item.doneAt = d.task.done_at;
    return item;
  }

  private coreTaskDecisionsForSection(d: TasksKernelDetailResponse): TodoDecision[] {
    return d.decisions.map((dec: TasksKernelDecisionItem): TodoDecision => ({
      id: dec.id,
      todoId: dec.todo_id || d.task.id,
      question: dec.question,
      choice: dec.choice,
      reason: dec.reason,
      source: dec.source || 'agent',
      sourceMachine: '',
      sourceSession: '',
      sourceMessage: '',
      supersedesId: '',
      supersededBy: dec.superseded_by,
      createdAt: dec.created_at,
      links: (dec.links || []).map((l: CardDeliverableLink) => l)
    }));
  }

  private liveAgentSessions(manager: string): ResourceRow[] {
    return this.model.sessions.filter((s: ResourceRow): boolean => {
      if (Wire.bool(s.data(), 'assistant')) return false;
      const st = (s.state || '').toLowerCase();
      if (!['working', 'idle', 'waiting', 'needs_you', 'running'].includes(st)) return false;
      if (s.group && this.model.profile.id && s.group !== this.model.profile.id) return false;
      if (manager && s.manager && s.manager !== manager) return false;
      return !!(s.machine && (s.session || s.id));
    });
  }

  private openHandOffSheet(): void {
    Haptics.tap();
    this.handOffMode = 'new';
    this.handOffInstruction = '';
    this.handOffSessionKey = '';
    this.handOffError = '';
    this.handOffSheetOpen = true;
  }

  private launchNewAgentForTask(d: TasksKernelDetailResponse): void {
    this.setTextFieldFocused('handoff_instructions', false);
    const row = new ResourceRow(d.task.id, d.task.title, 'todo');
    const handOffNotes = combineNewAgentHandOffNotes(d.task.notes, this.handOffInstruction);
    row.manager = d.task.manager || this.activeManagerId();
    row.group = this.model.profile.id;
    row.detail = handOffNotes;
    row.raw = buildNewAgentHandOffRawJson(d.task.id, d.task.title, handOffNotes, row.manager);
    this.handOffSheetOpen = false;
    if (this.onHandOffNewAgent) {
      this.onHandOffNewAgent(row);
    }
  }

  private async submitExistingAgentHandOff(d: TasksKernelDetailResponse): Promise<void> {
    if (this.handOffBusy || !this.handOffSessionKey) return;
    const target = this.liveAgentSessions(d.task.manager).find((s: ResourceRow) => s.key() === this.handOffSessionKey);
    if (!target) {
      this.handOffError = 'session_not_found';
      return;
    }
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const manager = d.task.manager || this.activeManagerId();
    const clientMsgId = util.generateRandomUUID();
    const msgText = buildCoreTaskHandOffMessage(d.task.title, d.task.notes, this.handOffInstruction, tr('core_tasks_tab_tasks'));
    const req = buildHandOffToExistingAgentRequest(
      target.machine,
      target.session || target.id,
      d.task.id,
      msgText,
      clientMsgId,
      manager,
      owner.rosterDefaultId
    );
    this.handOffBusy = true;
    this.handOffError = '';
    try {
      await owner.repo().call(req.path, req.method, req.body, clientMsgId, undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || owner !== this.model || !owner.owns(gen, scope)) return;
      Haptics.success();
      this.setTextFieldFocused('handoff_instructions', false);
      this.handOffSheetOpen = false;
      toastCenter.info(tr('core_tasks_handoff_sent'));
      if (this.directDetailOnly) {
        await this.loadTaskDetail(d.task.id, d.task.manager);
      } else {
        await Promise.all([
          this.loadList(true),
          this.loadTaskDetail(d.task.id, d.task.manager)
        ]);
      }
    } catch (err) {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        Haptics.error();
        this.handOffError = err instanceof HttpFailure ? (err.userMessage || err.code || 'failed') : 'failed';
      }
    } finally {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        this.handOffBusy = false;
      }
    }
  }

  private coreTaskDetailDeliverables(d: TasksKernelDetailResponse): CardDeliverableLink[] {
    if (d.deliverableLinks && d.deliverableLinks.length > 0) {
      return d.deliverableLinks;
    }
    const rawInputs: CardDeliverableInput[] = d.links.map((item: TasksKernelLinkItem): CardDeliverableInput => ({
      label: item.label || item.kind,
      url: item.url,
      kind: item.kind
    }));
    return normalizeCardDeliverableLinks(rawInputs, [], d.task.id);
  }

  private openInitialTaskDetail(openSheetIfNeeded: boolean): void {
    if (!this.initialTaskId) return;
    const targetManager = this.initialTaskManager || this.activeManagerId();
    this.selectedTaskId = this.initialTaskId;
    this.selectedTaskManager = targetManager;
    void this.loadTaskDetail(this.initialTaskId, targetManager);
    if (openSheetIfNeeded && !this.directDetailOnly && !this.showSplitDetail) this.detailSheetOpen = true;
  }

  aboutToAppear(): void {
    this.mounted = true;
    this.lastScope = this.model.scope();
    void this.restoreFilterAndLoad();
    this.openInitialTaskDetail(true);
  }

  private async restoreFilterAndLoad(): Promise<void> {
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const fSeq = ++this.filterSeq;
    if (owner.profile?.id && typeof owner.captureView === 'function') {
      try {
        const saved = await owner.captureView(CORE_TASKS_FILTER_STORAGE_KEY).read();
        if (!this.mounted || this.filterSeq !== fSeq || owner !== this.model || !owner.owns(gen, scope)) {
          return;
        }
        this.filter = normalizeRememberedCoreTasksFilter(saved);
      } catch (_) {
        if (!this.mounted || this.filterSeq !== fSeq || owner !== this.model || !owner.owns(gen, scope)) {
          return;
        }
      }
    }
    if (this.mounted && !this.directDetailOnly && this.filterSeq === fSeq && owner === this.model && owner.owns(gen, scope)) {
      void this.loadList(true);
    }
  }

  private clearSearchDebounce(): void {
    if (this.searchTimer !== -1) {
      clearTimeout(this.searchTimer);
      this.searchTimer = -1;
    }
  }

  private rememberFilter(tab: CoreTasksTabFilter): void {
    if (this.model.profile?.id && typeof this.model.captureView === 'function') {
      void this.model.captureView(CORE_TASKS_FILTER_STORAGE_KEY).write(tab).catch(() => {});
    }
  }

  @Monitor('initialTaskId', 'initialTaskManager', 'directDetailOnly')
  onInitialTaskChanged(): void {
    if (!this.mounted || !this.initialTaskId) return;
    this.openInitialTaskDetail(true);
  }

  aboutToDisappear(): void {
    this.clearSearchDebounce();
    this.clearTextInputsFocus();
    this.mounted = false;
    this.filterSeq++;
    this.listSeq++;
    this.detailSeq++;
  }

  private resetScopeState(): void {
    this.clearSearchDebounce();
    this.filterSeq++;
    this.query = '';
    this.hubQuery = '';
    this.loadedHubQuery = '';
    this.searchRefused = false;
    this.tasks = [];
    this.counts = { open: 0, closed: 0, needs_you: 0 };
    this.nextCursor = '';
    this.etag = '';
    this.revision = '';
    this.loadingMore = false;
    this.refreshing = false;
    this.loadError = '';
    this.contractsUnavailable = false;
    this.managerOffline = false;
    this.selectedTaskId = '';
    this.selectedTaskManager = '';
    this.detail = undefined;
    this.detailLoading = false;
    this.detailError = '';
    this.detailNotFound = false;
    this.detailSheetOpen = false;
    this.composerOpen = false;
    this.creating = false;
    this.handOffSheetOpen = false;
    this.handOffBusy = false;
    this.handOffError = '';
    this.actionBusy = false;
    this.detailSeq++;
  }

  @Monitor('model.connected', 'model.profile', 'model.tasksKernel', 'visible')
  onContextChanged(): void {
    if (!this.mounted || !this.visible) return;
    const currentScope = this.model.scope();
    if (currentScope !== this.lastScope) {
      this.lastScope = currentScope;
      this.resetScopeState();
      if (!this.directDetailOnly) {
        void this.restoreFilterAndLoad();
      }
      this.openInitialTaskDetail(false);
      return;
    }
    if (this.directDetailOnly && this.initialTaskId && !this.detail) {
      this.openInitialTaskDetail(false);
    } else if (!this.directDetailOnly) {
      void this.loadList(false);
    }
  }

  @Monitor('createRevision')
  onCreateRequested(): void {
    if (!this.mounted || !this.visible) return;
    const cap = this.listCapability();
    if (cap.known && !cap.canWrite) return;
    Haptics.impactMedium();
    this.composerOpen = true;
  }

  @Computed get isCompact(): boolean {
    return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth);
  }

  @Computed get showSplitDetail(): boolean {
    return this.paneWidth >= 680;
  }

  private rosterEntries(): TasksKernelManagerEntry[] {
    return this.model.managers.map((m: ResourceRow): TasksKernelManagerEntry => {
      const data = m.data();
      return {
        id: m.id,
        online: m.state === 'online' || Wire.bool(data, 'online', true),
        tasks_contracts_v1: Wire.has(data, 'tasks_contracts_v1') ? Wire.bool(data, 'tasks_contracts_v1') : undefined,
        tasks_write_routes_v1: Wire.has(data, 'tasks_write_routes_v1') ? Wire.bool(data, 'tasks_write_routes_v1') : undefined,
        tasks_inbox_v1: Wire.has(data, 'tasks_inbox_v1') ? Wire.bool(data, 'tasks_inbox_v1') : undefined,
        tasks_search_v1: Wire.has(data, 'tasks_search_v1') ? Wire.bool(data, 'tasks_search_v1') : undefined
      };
    });
  }

  private activeManagerId(): string {
    return (this.model.profile.manager || this.model.rosterDefaultId || '').trim();
  }

  private listCapability(): TasksKernelCapability {
    return resolveTasksCapability({
      features: this.model.features,
      assistantTasksKernel: this.model.tasksKernel,
      roster: this.rosterEntries(),
      defaultManager: this.model.rosterDefaultId,
      targetManager: this.activeManagerId()
    });
  }

  private detailCapability(managerId: string): TasksKernelCapability {
    return resolveTasksCapability({
      features: this.model.features,
      assistantTasksKernel: this.model.tasksKernel,
      roster: this.rosterEntries(),
      defaultManager: this.model.rosterDefaultId,
      targetManager: managerId || this.activeManagerId()
    });
  }

  private nextOpId(prefix: string): string {
    this.opCounter++;
    return prefix + '-' + String(Date.now()) + '-' + String(this.opCounter);
  }

  private searchOnHub(): boolean {
    return supportsCoreTasksSearch({
      roster: this.rosterEntries(),
      targetManager: this.activeManagerId()
    });
  }

  private activeSearchWords(): string {
    return this.query.trim();
  }

  private isLoadedOnlySearch(): boolean {
    const words = this.activeSearchWords();
    return !!words && (!this.searchOnHub() || this.searchRefused);
  }

  private loadedInCurrentFilterCount(): number {
    return filterCoreTaskSummaries(this.tasks, this.filter, '').length;
  }

  private onQueryChanged(val: string): void {
    this.query = val;
    const words = val.trim();
    if (!words) {
      this.searchRefused = false;
    }
    this.clearSearchDebounce();
    if (!words || !this.searchOnHub() || this.searchRefused) {
      if (this.hubQuery) {
        this.hubQuery = '';
        void this.loadList(true);
      }
      return;
    }
    const targetWords = words;
    this.searchTimer = setTimeout(() => {
      this.searchTimer = -1;
      if (!this.mounted || this.activeSearchWords() !== targetWords || !this.searchOnHub() || this.searchRefused) {
        return;
      }
      if (this.hubQuery !== targetWords) {
        this.hubQuery = targetWords;
        void this.loadList(true);
      }
    }, CORE_TASKS_SEARCH_DEBOUNCE_MS);
  }

  private submitSearch(): void {
    const words = this.activeSearchWords();
    this.clearSearchDebounce();
    if (!words || !this.searchOnHub() || this.searchRefused) return;
    if (this.hubQuery !== words) {
      this.hubQuery = words;
      void this.loadList(true);
    }
  }

  private clearSearch(): void {
    this.onQueryChanged('');
  }

  private isSearchPending(): boolean {
    if (this.loadError) return false;
    const words = this.activeSearchWords();
    if (words && this.searchOnHub() && !this.searchRefused) {
      return this.searchTimer !== -1 || this.hubQuery !== words || this.loadedHubQuery !== words;
    }
    return this.loading && this.loadedHubQuery !== '';
  }

  private visibleTasks(): TasksKernelItemSummary[] {
    const words = this.activeSearchWords();
    const localQuery = this.loadedHubQuery && this.loadedHubQuery === words && !this.searchRefused ? '' : words;
    return filterCoreTaskSummaries(this.tasks, this.filter, localQuery);
  }

  private canLoadMore(): boolean {
    return shouldContinueCoreTaskPaging({
      filter: this.filter,
      tasks: this.tasks,
      counts: this.counts,
      nextCursor: this.nextCursor
    });
  }

  private filterCount(tab: CoreTasksTabFilter): number {
    if (tab === 'needs_you') return this.counts.needs_you;
    if (tab === 'closed') return this.counts.closed;
    return this.counts.open;
  }

  private filterLabel(tab: CoreTasksTabFilter): string {
    return tr('core_tasks_filter_' + tab);
  }

  private async loadList(resetCache: boolean): Promise<void> {
    if (!this.model.connected && !this.model.demo) {
      this.loadError = 'offline';
      this.loading = false;
      return;
    }
    const owner = this.model;
    const seq = ++this.listSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const manager = this.activeManagerId();
    const activeHubQuery = !this.searchRefused ? this.hubQuery.trim() : '';
    const bypassEtag = resetCache || !!activeHubQuery;
    if (bypassEtag) {
      this.etag = '';
      this.nextCursor = '';
    }
    if (!this.tasks.length || bypassEtag) this.loading = true;
    this.loadError = '';
    this.contractsUnavailable = false;
    this.managerOffline = false;

    const req = buildCoreTasksListRequest({
      filter: this.filter,
      limit: CORE_TASKS_PAGE_LIMIT,
      search: activeHubQuery || undefined,
      manager,
      etag: bypassEtag ? '' : this.etag
    });

    try {
      const repo = owner.repo();
      const res = await repo.callWithHeaders(req.path, req.method, {}, '', req.headers, true);
      if (!this.mounted || seq !== this.listSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      const parsed = parseCoreTasksListResponse(res.data, res.status, res.headers, this.etag, this.revision);
      if (!parsed.notModified) {
        this.tasks = parsed.tasks;
        this.counts = parsed.counts;
        this.nextCursor = parsed.next_cursor;
      }
      this.loadedHubQuery = activeHubQuery;
      if (!activeHubQuery && parsed.etag) this.etag = parsed.etag;
      if (parsed.revision) this.revision = parsed.revision;
      this.loading = false;
      this.refreshing = false;
    } catch (err) {
      if (!this.mounted || seq !== this.listSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.loading = false;
      this.refreshing = false;
      if (err instanceof HttpFailure) {
        if (isTaskSearchUnavailable(err.status, err.code) && (!!activeHubQuery || !!this.activeSearchWords())) {
          this.searchRefused = true;
          this.hubQuery = '';
          this.loadedHubQuery = '';
          this.loadError = '';
          void this.loadList(true);
          return;
        }
        if (isTasksContractsUnavailable(err.status, err.code)) {
          this.contractsUnavailable = true;
          this.loadError = 'core_tasks_unavailable';
          return;
        }
        if (isTaskManagerOffline(err.status, err.code)) {
          this.managerOffline = true;
          this.loadError = 'core_tasks_manager_offline';
          return;
        }
        this.loadError = err.code || 'failed';
      } else {
        this.loadError = 'failed';
      }
    }
  }

  private async loadMore(): Promise<void> {
    if (!this.nextCursor || this.loadingMore || (!this.model.connected && !this.model.demo)) return;
    const owner = this.model;
    const seq = this.listSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const cursor = this.nextCursor;
    const activeHubQuery = !this.searchRefused ? this.hubQuery.trim() : '';
    const req = buildCoreTasksListRequest({
      filter: this.filter,
      limit: CORE_TASKS_PAGE_LIMIT,
      cursor,
      search: activeHubQuery || undefined,
      manager: this.activeManagerId()
    });
    this.loadingMore = true;
    try {
      const res = await owner.repo().callWithHeaders(req.path, req.method, {}, '', req.headers, true);
      if (!this.mounted || seq !== this.listSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      const parsed = parseCoreTasksListResponse(res.data, res.status, res.headers, this.etag, this.revision);
      if (!parsed.notModified) {
        this.tasks = mergeCoreTaskPages(this.tasks, parsed.tasks);
        this.counts = parsed.counts;
        this.nextCursor = parsed.next_cursor !== cursor ? parsed.next_cursor : '';
      }
      if (!activeHubQuery && parsed.etag) this.etag = parsed.etag;
      if (parsed.revision) this.revision = parsed.revision;
    } catch (err) {
      if (this.mounted && seq === this.listSeq && owner === this.model && owner.owns(gen, scope) &&
        err instanceof HttpFailure && isTaskSearchUnavailable(err.status, err.code) && (!!activeHubQuery || !!this.activeSearchWords())) {
        this.loadingMore = false;
        this.searchRefused = true;
        this.hubQuery = '';
        this.loadedHubQuery = '';
        this.loadError = '';
        void this.loadList(true);
        return;
      }
      // Keep already-loaded rows intact on paging error.
    } finally {
      if (this.mounted && seq === this.listSeq && owner === this.model && owner.owns(gen, scope)) {
        this.loadingMore = false;
      }
    }
  }

  private async openTask(task: TasksKernelItemSummary): Promise<void> {
    Haptics.selection();
    this.selectedTaskId = task.id;
    this.selectedTaskManager = task.manager || this.activeManagerId();
    if (!this.showSplitDetail) {
      this.detailSheetOpen = true;
    }
    await this.loadTaskDetail(task.id, this.selectedTaskManager);
  }

  private async loadTaskDetail(taskId: string, manager: string): Promise<void> {
    if (!taskId || (!this.model.connected && !this.model.demo)) return;
    const owner = this.model;
    const seq = ++this.detailSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    this.detailLoading = true;
    this.detailError = '';
    this.detailNotFound = false;

    const req = buildCoreTaskDetailRequest(taskId, manager);
    try {
      const raw = await owner.repo().call(req.path, req.method, {}, '', undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || seq !== this.detailSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      const parsed = parseCoreTaskDetailResponse(raw);
      if (parsed) {
        this.detail = parsed;
        if (parsed.task.title) {
          this.onTitle(parsed.task.title);
        }
      } else {
        this.detailError = 'failed';
      }
      this.detailLoading = false;
    } catch (err) {
      if (!this.mounted || seq !== this.detailSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.detailLoading = false;
      if (err instanceof HttpFailure) {
        if (isTaskNotFound(err.status, err.code)) {
          this.detailNotFound = true;
          this.detailError = 'core_tasks_not_found';
          if (this.directDetailOnly && this.onFallbackPersonal) {
            this.onFallbackPersonal();
          }
          return;
        }
        if (isTasksContractsUnavailable(err.status, err.code)) {
          this.detailError = 'core_tasks_unavailable';
          return;
        }
        this.detailError = err.code || 'failed';
      } else {
        this.detailError = 'failed';
      }
    }
  }

  private async createNewTask(): Promise<void> {
    const title = this.newTitle.trim();
    if (!title || this.creating || (!this.model.connected && !this.model.demo)) return;
    const cap = this.listCapability();
    if (cap.known && !cap.canWrite) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const req = buildCoreTaskCreateRequest(title, this.newNotes.trim(), this.activeManagerId(), this.nextOpId('create'));
    this.creating = true;
    Haptics.impactMedium();
    try {
      const reply = await owner.repo().call(req.path, req.method, req.body || {}, '', undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || owner !== this.model || !owner.owns(gen, scope)) return;
      const taskObj = Wire.object(reply, 'task');
      const createdId = Wire.text(taskObj, 'id').trim();
      const createdMgr = Wire.text(taskObj, 'manager', this.activeManagerId()).trim();
      this.newTitle = '';
      this.newNotes = '';
      this.composerOpen = false;
      Haptics.success();
      toastCenter.success(tr('core_tasks_created'));
      await this.loadList(true);
      if (createdId && this.mounted && owner === this.model && owner.owns(gen, scope)) {
        this.selectedTaskId = createdId;
        this.selectedTaskManager = createdMgr;
        if (!this.showSplitDetail) this.detailSheetOpen = true;
        await this.loadTaskDetail(createdId, createdMgr);
      }
    } catch (err) {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        Haptics.error();
        toastCenter.error(trError(err instanceof HttpFailure ? err.code : 'failed'));
      }
    } finally {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) this.creating = false;
    }
  }

  private async toggleDone(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const cap = this.detailCapability(t.manager);
    if (cap.known && !cap.canWrite) return;
    const nextDone = !isTerminalCoreTaskPhase(t.phase);
    const req = buildCoreTaskEditRequest(t.id, { done: nextDone }, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private async toggleQuiet(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskQuietRequest(t.id, !t.quiet, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private async markSeen(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskSeenRequest(t.id, true, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private async runDoneCheck(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskDoneCheckRequest(t.id, true, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private async retryStart(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskRetryRequest(t.id, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private async acceptRecommendation(detail: TasksKernelDetailResponse, option?: string): Promise<void> {
    const t = detail.task;
    const ask = t.ask;
    if (!ask || !ask.asked_at || this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskAcceptRequest(t.id, { asked_at: ask.asked_at, option }, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private confirmDeleteTask(detail: TasksKernelDetailResponse): void {
    const t = detail.task;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    this.getUIContext().showAlertDialog({
      title: tr('delete'),
      message: t.title,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('delete'),
        action: () => {
          if (owner === this.model && owner.owns(gen, scope)) {
            void this.performDeleteTask(t.id, t.manager);
          }
        }
      }
    });
  }

  private async performDeleteTask(taskId: string, manager: string): Promise<void> {
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const req = buildCoreTaskDeleteRequest(taskId, manager);
    this.actionBusy = true;
    try {
      await owner.repo().call(req.path, req.method, {}, '', undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || owner !== this.model || !owner.owns(gen, scope)) return;
      Haptics.success();
      this.detail = undefined;
      this.selectedTaskId = '';
      this.selectedTaskManager = '';
      this.detailSheetOpen = false;
      if (!this.directDetailOnly) {
        await this.loadList(true);
      }
    } catch (err) {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        toastCenter.error(trError(err instanceof HttpFailure ? err.code : 'failed'));
      }
    } finally {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) this.actionBusy = false;
    }
  }

  private async runTaskMutation(
    path: string,
    method: string,
    body: Record<string, Object>,
    headers: Record<string, string>,
    taskId: string,
    manager: string
  ): Promise<void> {
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    this.actionBusy = true;
    Haptics.tap();
    try {
      await owner.repo().call(path, method, body, '', undefined, false, undefined, false, undefined, headers);
      if (!this.mounted || owner !== this.model || !owner.owns(gen, scope)) return;
      Haptics.success();
      if (this.directDetailOnly) {
        await this.loadTaskDetail(taskId, manager);
      } else {
        await Promise.all([
          this.loadList(true),
          this.loadTaskDetail(taskId, manager)
        ]);
      }
    } catch (err) {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        Haptics.error();
        toastCenter.error(trError(err instanceof HttpFailure ? err.code : 'failed'));
      }
    } finally {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) this.actionBusy = false;
    }
  }

  @Builder filterBar() {
    Flex({
      wrap: FlexWrap.Wrap,
      alignItems: ItemAlign.Center,
      alignContent: FlexAlign.Center,
      space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) }
    }) {
      ForEach(CORE_TASKS_TAB_FILTERS.slice(), (tab: CoreTasksTabFilter) => {
        Button({ type: ButtonType.Capsule }) {
          Row({ space: Tokens.spaceXs }) {
            Text(this.filterLabel(tab))
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(this.filter === tab ? FontWeight.Bold : FontWeight.Medium)
              .fontColor(this.filter === tab ? Colors.onAction : Colors.ink)
              .maxLines(1)
            Text(String(this.filterCount(tab)))
              .fontSize(Tokens.typeSize('label', this.isCompact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .fontWeight(FontWeight.Bold)
              .fontColor(this.filter === tab ? Colors.onAction : Colors.secondary)
              .maxLines(1)
          }
        }
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(this.filter === tab ? Colors.action : Colors.surface)
        .accessibilitySelected(this.filter === tab)
        .onClick(() => {
          if (this.filter === tab) return;
          Haptics.selection();
          this.filterSeq++;
          this.filter = tab;
          this.rememberFilter(tab);
          void this.loadList(true);
        })
        .id('core_tasks.filter.' + tab)
      }, (tab: CoreTasksTabFilter) => tab + ':' + String(this.filterCount(tab)))
    }
    .width('100%')
  }

  @Builder taskRow(task: TasksKernelItemSummary) {
    Button({ type: ButtonType.Normal }) {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceS }) {
          Text(task.title || task.id)
            .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(FontWeight.Medium)
            .fontColor(isTerminalCoreTaskPhase(task.phase) ? Colors.secondary : Colors.ink)
            .decoration({ type: isTerminalCoreTaskPhase(task.phase) ? TextDecorationType.LineThrough : TextDecorationType.None })
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
            .textAlign(TextAlign.Start)
          PersonaStatusPill({
            tone: coreTaskPhaseTone(task.phase),
            label: tr(formatCoreTaskStatusLabelKey(task))
          })
        }
        .width('100%')
        .alignItems(VerticalAlign.Top)

        if (task.wait) {
          Row({ space: Tokens.spaceXs }) {
            SymbolGlyph($r('sys.symbol.clock'))
              .fontSize('13vp')
              .fontColor([Colors.secondary])
              .accessibilityLevel('no')
            Text(task.wait.reason || tr(coreTaskWaitLabelKey(task.wait.kind)))
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
          }
          .width('100%')
        } else if (hasDistinctIdleReason(task.phase, task.idle) || (task.phase === 'idle' && formatTaskIdleSince(task.idle, formatWhen, Date.now(), this.activeLocale()))) {
          Row({ space: Tokens.spaceXs }) {
            if (coreTaskIdleCueKey(task)) {
              Text(tr(coreTaskIdleCueKey(task) || ''))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
            if (formatTaskIdleSince(task.idle, formatWhen, Date.now(), this.activeLocale())) {
              Text(tr('core_tasks_idle_since').replace('{when}', formatTaskIdleSince(task.idle, formatWhen, Date.now(), this.activeLocale())))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.tertiary)
                .maxLines(1)
            }
          }
          .width('100%')
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding(Tokens.spaceL)
    }
    .width('100%')
    .constraintSize({ minHeight: Tokens.controlBar })
    .padding(0)
    .backgroundColor(
      this.selectedTaskId === task.id && this.selectedTaskManager === task.manager
        ? Colors.selection
        : Colors.surface
    )
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: this.selectedTaskId === task.id && this.selectedTaskManager === task.manager
        ? Colors.link
        : PhoneStyle.cardBorder(this.env.dark),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .onClick(() => { void this.openTask(task); })
    .id('core_tasks.row.' + task.id)
  }

  @Builder listPane() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        this.filterBar()
      }
      .width('100%')

      Row({ space: Tokens.spaceS }) {
        Search({ value: this.query, placeholder: tr('core_tasks_search_placeholder') })
          .layoutWeight(1)
          .constraintSize({ minHeight: Tokens.controlBar })
          .textFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact) })
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact) })
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .accessibilityText(tr('core_tasks_search_placeholder'))
          .onFocus(() => { this.setTextFieldFocused('search', true); })
          .onBlur(() => { this.setTextFieldFocused('search', false); })
          .onChange((val: string) => { this.onQueryChanged(val); })
          .onSubmit(() => { this.submitSearch(); })
          .id('core_tasks.search')

        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(Symbols.refresh).fontSize(Tokens.symbolFont).fontColor([Colors.link])
        }
        .attributeModifier(ButtonStyles.chrome)
        .accessibilityText(tr('refresh'))
        .onClick(() => {
          Haptics.tap();
          void this.loadList(true);
        })
        .id('core_tasks.refresh')

        if (!this.listCapability().known || this.listCapability().canWrite) {
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(Symbols.plus).fontSize(Tokens.symbolFont).fontColor([Colors.link])
          }
          .attributeModifier(ButtonStyles.chrome)
          .accessibilityText(tr('create'))
          .onClick(() => {
            Haptics.impactMedium();
            this.composerOpen = true;
          })
          .id('core_tasks.add')
        }
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      if (this.loadError) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
            .fontSize('16vp')
            .fontColor([Colors.danger])
            .accessibilityLevel('no')
          Text(trError(this.loadError))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.danger)
            .layoutWeight(1)
          Button(tr('retry'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.link)
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .onClick(() => { void this.loadList(true); })
            .id('core_tasks.retry')
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .id('core_tasks.error')
      }

      Refresh({ refreshing: $$this.refreshing }) {
        List({ space: Tokens.spaceS }) {
          if ((this.loading && (!this.tasks.length || (!this.activeSearchWords() && this.loadedHubQuery !== ''))) ||
              (!this.visibleTasks().length && this.isSearchPending())) {
            ListItem() {
              PersonaSkeleton({ variant: 'list_row', rows: 4, identity: 'core_tasks.skeleton' })
            }
          } else if (!this.visibleTasks().length) {
            ListItem() {
              Column({ space: Tokens.spaceS }) {
                PersonaEmptyState({
                  symbol: this.activeSearchWords() ? Symbols.search : $r('sys.symbol.list_checkmark'),
                  title: this.activeSearchWords()
                    ? tr('core_tasks_search_empty_title').replace('{query}', this.activeSearchWords())
                    : tr('core_tasks_empty_' + this.filter + '_title'),
                  message: this.activeSearchWords()
                    ? (this.isLoadedOnlySearch()
                      ? tr('core_tasks_search_empty_loaded_body')
                          .replace('{filter}', this.filterLabel(this.filter))
                          .replace('{count}', String(this.loadedInCurrentFilterCount()))
                      : tr('core_tasks_search_empty_hub_body')
                          .replace('{filter}', this.filterLabel(this.filter)))
                    : tr('core_tasks_empty_' + this.filter + '_body'),
                  actionLabel: this.activeSearchWords() ? tr('core_tasks_search_clear') : tr('refresh'),
                  identity: 'core_tasks.empty',
                  onAction: () => {
                    if (this.activeSearchWords()) this.clearSearch();
                    else void this.loadList(true);
                  }
                })
                if (this.activeSearchWords() && this.isLoadedOnlySearch() && this.canLoadMore()) {
                  Row() {
                    Button(this.loadingMore ? tr('loading') : tr('core_tasks_load_more'), { type: ButtonType.Capsule })
                      .constraintSize({ minWidth: 120, minHeight: Tokens.controlBar })
                      .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.link)
                      .fontSize(Tokens.typeSize('caption', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .enabled(!this.loadingMore)
                      .onClick(() => { void this.loadMore(); })
                      .id('core_tasks.search.load_more')
                  }
                  .width('100%')
                  .justifyContent(FlexAlign.Center)
                }
              }
              .width('100%')
            }
          } else {
            ForEach(this.visibleTasks(), (task: TasksKernelItemSummary) => {
              ListItem() {
                this.taskRow(task)
              }
            }, (task: TasksKernelItemSummary) => task.manager + '|' + task.id + '|' + task.phase + '|' + task.updated_at + '|' +
              (task.idle ? task.idle.reason + '|' + (task.idle.since || '') : ''))

            if (this.isLoadedOnlySearch()) {
              ListItem() {
                Text(tr('core_tasks_search_loaded_only').replace('{count}', String(this.loadedInCurrentFilterCount())))
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .fontFeature(Tokens.tabularNumerals)
                  .width('100%')
                  .textAlign(TextAlign.Center)
                  .padding({ top: Tokens.spaceS, bottom: Tokens.spaceS })
                  .id('core_tasks.search.loaded_only')
              }
            }

            if (this.canLoadMore()) {
              ListItem() {
                Row() {
                  Button(this.loadingMore ? tr('loading') : tr('core_tasks_load_more'), { type: ButtonType.Capsule })
                    .constraintSize({ minWidth: 120, minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                    .backgroundColor(Colors.control)
                    .fontColor(Colors.link)
                    .fontSize(Tokens.typeSize('caption', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .enabled(!this.loadingMore)
                    .onClick(() => { void this.loadMore(); })
                    .id('core_tasks.load_more')
                }
                .width('100%')
                .justifyContent(FlexAlign.Center)
                .padding({ top: Tokens.spaceS, bottom: Tokens.spaceS })
              }
            }
          }
        }
        .cachedCount(5)
        .width('100%')
        .height('100%')
      }
      .layoutWeight(1)
      .width('100%')
      .onRefreshing(() => {
        this.refreshing = true;
        void this.loadList(true);
      })
    }
    .width('100%')
    .height('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
  }

  @Builder detailBody(d: TasksKernelDetailResponse) {
    Scroll() {
      Column({ space: Tokens.spaceM }) {
        Column({ space: Tokens.spaceS }) {
          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
          }) {
            PersonaStatusPill({
              tone: coreTaskPhaseTone(d.task.phase),
              label: tr(formatCoreTaskStatusLabelKey(d.task))
            })
            if (d.task.quiet) {
              PersonaStatusPill({ tone: 'neutral', label: tr('core_tasks_quiet') })
            }
            if ((this.detailProgressEntryNumber(d) || 0) > 0) {
              PersonaStatusPill({ tone: 'neutral', label: String(this.detailProgressEntryNumber(d)) })
            }
            if (d.task.phase === 'idle' && formatTaskIdleSince(d.task.idle, formatWhen, Date.now(), this.activeLocale())) {
              Text(tr('core_tasks_idle_since').replace('{when}', formatTaskIdleSince(d.task.idle, formatWhen, Date.now(), this.activeLocale())))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
                .id('core_tasks.detail.idle_since')
            }
          }
          .width('100%')

          Text(d.task.title || d.task.id)
            .fontSize(Tokens.typeSize('pageTitle', this.isCompact))
            .minFontScale(Tokens.typeMinScale('pageTitle'))
            .maxFontScale(Tokens.typeMaxScale('pageTitle'))
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.ink)
            .width('100%')

          if (d.task.notes) {
            Text(d.task.notes)
              .fontSize(Tokens.typeSize('bodyReading', this.isCompact))
              .minFontScale(Tokens.typeMinScale('bodyReading'))
              .maxFontScale(Tokens.typeMaxScale('bodyReading'))
              .lineHeight(Tokens.typeLineHeightVp('bodyReading', this.env.fontScale, this.isCompact))
              .fontColor(Colors.ink)
              .width('100%')
          } else {
            Text(tr('todo_detail_empty_notes'))
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
              .width('100%')
          }
          if (this.detailProgressNoNewText(d)) {
            Text(this.detailProgressNoNewText(d))
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
              .id('core_tasks.detail.progress_none')
          }
        }
        .width('100%')
        .padding(Tokens.spaceL)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })

        if (d.task.wait || d.task.wait_state) {
          Column({ space: Tokens.spaceXs }) {
            Text(tr('core_tasks_waiting_section'))
              .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(600)
              .fontColor(Colors.secondary)
            Text(
              d.task.wait?.reason ||
              d.task.wait_state?.reason ||
              d.task.wait_state?.waiting_on ||
              tr(coreTaskWaitLabelKey(d.task.wait?.kind))
            )
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.ink)
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }

        if (d.task.ask) {
          Column({ space: Tokens.spaceS }) {
            Text(tr('core_tasks_waiting_you'))
              .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(600)
              .fontColor(Colors.needs)
              .width('100%')

            if (d.task.ask.headline) {
              Text(d.task.ask.headline)
                .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .width('100%')
            }

            Text(d.task.ask.question || d.task.ask.verdict || d.task.ask.summary)
              .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .width('100%')

            if (d.task.ask.detail) {
              Text(d.task.ask.detail)
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .width('100%')
            }

            if (d.task.ask.options && d.task.ask.options.length > 0) {
              Column({ space: Tokens.spaceXs }) {
                ForEach(d.task.ask.options, (opt: TasksKernelAskOption) => {
                  Button({ type: ButtonType.Normal }) {
                    Column({ space: Tokens.spaceXxs }) {
                      Text(opt.label)
                        .fontSize(Tokens.typeSize('secondary', this.isCompact))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .fontWeight(opt.label === d.task.ask?.recommend ? FontWeight.Bold : FontWeight.Medium)
                        .fontColor(Colors.ink)
                        .width('100%')
                        .textAlign(TextAlign.Start)
                      if (opt.leads_to) {
                        Text(opt.leads_to)
                          .fontSize(Tokens.typeSize('caption', this.isCompact))
                          .minFontScale(Tokens.typeMinScale('caption'))
                          .maxFontScale(Tokens.typeMaxScale('caption'))
                          .fontColor(Colors.secondary)
                          .width('100%')
                          .textAlign(TextAlign.Start)
                      }
                    }
                    .width('100%')
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
                  }
                  .width('100%')
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .backgroundColor(opt.label === d.task.ask?.recommend ? Colors.selection : Colors.surface)
                  .borderRadius(Tokens.radiusControl)
                  .enabled(!this.actionBusy && (!this.detailCapability(d.task.manager).known || this.detailCapability(d.task.manager).canWrite))
                  .onClick(() => { void this.acceptRecommendation(d, opt.label); })
                  .id('core_tasks.detail.ask_option.' + opt.label)
                }, (opt: TasksKernelAskOption) => opt.label + '|' + opt.leads_to)
              }
              .width('100%')
            }

            if (d.task.ask.links && d.task.ask.links.length > 0) {
              CardLinksView({
                links: d.task.ask.links,
                todoId: d.task.id,
                idPrefix: 'core_tasks.ask.link',
                compact: true,
                useSurfaceFill: true,
                onLink: (address: string) => { this.openTaskLink(address, d.task.manager); }
              })
            }

            if (!this.detailCapability(d.task.manager).known || this.detailCapability(d.task.manager).canWrite) {
              Flex({
                wrap: FlexWrap.Wrap,
                alignItems: ItemAlign.Center,
                alignContent: FlexAlign.Center,
                space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
              }) {
                if (d.task.ask.recommend) {
                  Button(tr('core_tasks_accept_recommend'), { type: ButtonType.Capsule })
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .backgroundColor(Colors.action)
                    .fontColor(Colors.onAction)
                    .fontSize(Tokens.typeSize('caption', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .enabled(!this.actionBusy)
                    .onClick(() => { void this.acceptRecommendation(d, d.task.ask?.recommend); })
                    .id('core_tasks.detail.accept')
                }
                Button(tr('core_tasks_done_check'), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.link)
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .enabled(!this.actionBusy)
                  .onClick(() => { void this.runDoneCheck(d); })
                  .id('core_tasks.detail.done_check')
              }
              .width('100%')
              if (!isTerminalCoreTaskPhase(d.task.phase) && supportsSecondOpinion(this.model.features)) {
                SecondOpinionPanel({
                  model: this.model,
                  kind: 'decision',
                  todoId: d.task.id,
                  decisionTitle: d.task.title,
                  decisionAsk: this.coreTaskAskRecord(d),
                  askedAt: d.task.ask.asked_at,
                  currentHash: this.coreTaskAskHash(d),
                  manager: d.task.manager,
                  idPrefix: 'core_tasks.second_opinion.' + d.task.id
                })
              }
            }
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.needsWash)
          .borderRadius(PhoneStyle.cardRadius)
        }

        if (d.task.external_run) {
          Column({ space: Tokens.spaceXs }) {
            Text(tr('core_tasks_external_run'))
              .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(600)
              .fontColor(Colors.secondary)
            Text(d.task.external_run.source + ' · ' + d.task.external_run.status)
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.ink)
            if (d.task.external_run.summary) {
              Text(d.task.external_run.summary)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }
            if (d.task.external_run.url) {
              Button(tr('open'), { type: ButtonType.Capsule })
                .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.control)
                .fontColor(Colors.link)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => { this.openTaskLink(d.task.external_run?.url || '', d.task.manager); })
                .id('core_tasks.detail.external_url')
            }
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }

        TodoDecisionsSection({
          model: this.model,
          todo: this.coreTaskAsTodoItem(d),
          editable: !this.detailCapability(d.task.manager).known || this.detailCapability(d.task.manager).canWrite,
          titleKey: 'core_tasks_decisions_made',
          preloaded: this.coreTaskDecisionsForSection(d),
          onChanged: () => { void this.loadTaskDetail(d.task.id, d.task.manager); },
          onLink: (address: string) => { this.openTaskLink(address, d.task.manager); }
        })

        if (d.agents && d.agents.length > 0) {
          Column({ space: Tokens.spaceXs }) {
            Text(tr('core_tasks_linked_agents'))
              .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(600)
              .fontColor(Colors.secondary)
              .width('100%')
            ForEach(d.agents, (ag: TasksKernelAgentRef) => {
              Row({ space: Tokens.spaceS }) {
                Column({ space: Tokens.spaceXxs }) {
                  Text(ag.title || ag.session_id)
                    .fontSize(Tokens.typeSize('secondary', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                    .width('100%')
                  if (ag.machine_id) {
                    Text(ag.machine_id)
                      .fontSize(Tokens.typeSize('caption', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.secondary)
                      .width('100%')
                  }
                }
                .layoutWeight(1)
                .alignItems(HorizontalAlign.Start)

                PersonaStatusPill({
                  tone: !ag.released_at && !ag.start_error ? 'working' : 'neutral',
                  label: tr(!ag.released_at && !ag.start_error ? 'core_tasks_agent_active' : 'core_tasks_agent_released')
                })
              }
              .width('100%')
              .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
            }, (ag: TasksKernelAgentRef) => ag.machine_id + '|' + ag.session_id + '|' + (ag.released_at || ''))
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .id('core_tasks.detail.agents')
        }

        if (d.gates.length > 0 || d.links.length > 0 || (d.deliverableLinks && d.deliverableLinks.length > 0) || d.criteriaCount > 0 || d.roundsCount > 0) {
          Column({ space: Tokens.spaceXs }) {
            if (d.criteriaCount > 0) {
              Text(tr('core_tasks_criteria_summary')
                .replace('{met}', String(d.criteriaMetCount))
                .replace('{total}', String(d.criteriaCount)))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
            }
            if (d.criteria && d.criteria.length > 0) {
              ForEach(d.criteria, (crit: TasksKernelCriterionItem) => {
                this.criterionRow(crit, d.task.manager)
              }, (crit: TasksKernelCriterionItem) => crit.id + '|' + crit.state + '|' + String(crit.stale) + '|' + (crit.observed_at || ''))
              Text(tr('core_tasks_criterion_readonly_hint'))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.tertiary)
                .width('100%')
                .padding({ top: Tokens.spaceXxs })
            }
            if (d.roundsCount > 0) {
              Text(tr('core_tasks_rounds_summary').replace('{count}', String(d.roundsCount)))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
            }
            ForEach(d.gates, (gate: TasksKernelGateItem) => {
              Text(gate.kind + ': ' + gate.target + ' (' + gate.state + ')')
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }, (gate: TasksKernelGateItem) => gate.id + '|' + gate.state)
            if ((d.deliverableLinks && d.deliverableLinks.length > 0) || d.links.length > 0) {
              CardLinksView({
                links: this.coreTaskDetailDeliverables(d),
                todoId: d.task.id,
                idPrefix: 'core_tasks.detail.link',
                compact: true,
                onLink: (address: string) => { this.openTaskLink(address, d.task.manager); }
              })
            }
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }

        if (!this.detailCapability(d.task.manager).known || this.detailCapability(d.task.manager).canWrite) {
          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
          }) {
            if (offersCoreTaskHandOff(d.task.phase, d.task.done_at, d.agents)) {
              Button(tr('core_tasks_hand_to_agent'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.action)
                .fontColor(Colors.onAction)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .enabled(!this.actionBusy && !this.handOffBusy)
                .onClick(() => { this.openHandOffSheet(); })
                .id('core_tasks.detail.hand_to_agent')
            }

            Button(tr(isTerminalCoreTaskPhase(d.task.phase) ? 'reopen' : 'todo_complete'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(offersCoreTaskHandOff(d.task.phase, d.task.done_at, d.agents) ? Colors.control : Colors.action)
              .fontColor(offersCoreTaskHandOff(d.task.phase, d.task.done_at, d.agents) ? Colors.ink : Colors.onAction)
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .enabled(!this.actionBusy)
              .onClick(() => { void this.toggleDone(d); })
              .id('core_tasks.detail.done')

            Button(tr(d.task.quiet ? 'core_tasks_unquiet' : 'core_tasks_quiet'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .fontColor(Colors.ink)
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .enabled(!this.actionBusy)
              .onClick(() => { void this.toggleQuiet(d); })
              .id('core_tasks.detail.quiet')

            Button(tr('core_tasks_mark_seen'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .fontColor(Colors.link)
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .enabled(!this.actionBusy)
              .onClick(() => { void this.markSeen(d); })
              .id('core_tasks.detail.seen')

            if (d.task.start_error) {
              Button(tr('retry'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.control)
                .fontColor(Colors.link)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .enabled(!this.actionBusy)
                .onClick(() => { void this.retryStart(d); })
                .id('core_tasks.detail.retry')
            }

            Button(tr('delete'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.dangerWash)
              .fontColor(Colors.danger)
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .enabled(!this.actionBusy)
              .onClick(() => { this.confirmDeleteTask(d); })
              .id('core_tasks.detail.delete')
          }
          .width('100%')
        }
      }
      .width('100%')
      .padding(Tokens.page)
    }
    .width('100%')
    .layoutWeight(1)
  }

  @Builder detailPane() {
    Column({ space: 0 }) {
      if (this.detailLoading && !this.detail) {
        Column() {
          PersonaSkeleton({ variant: 'list_row', rows: 3, identity: 'core_tasks.detail.skeleton' })
        }
        .padding(Tokens.page)
        .width('100%')
      } else if (this.detailError) {
        PersonaEmptyState({
          symbol: $r('sys.symbol.exclamationmark_circle'),
          title: trError(this.detailError),
          message: '',
          actionLabel: this.detailNotFound ? '' : tr('retry'),
          identity: 'core_tasks.detail.error',
          onAction: () => {
            if (!this.detailNotFound) void this.loadTaskDetail(this.selectedTaskId, this.selectedTaskManager);
          }
        })
      } else if (this.detail) {
        this.detailBody(this.detail)
      } else {
        PersonaEmptyState({
          symbol: $r('sys.symbol.list_checkmark'),
          title: tr('core_tasks_empty_select_title'),
          message: tr('core_tasks_empty_select_body'),
          identity: 'core_tasks.detail.placeholder'
        })
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.grouped)
  }

  @Builder detailSheet() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: this.detail?.task.title || tr('core_tasks_tab_label'),
        closeIdentity: 'core_tasks.detail.close',
        showDivider: true,
        onClose: () => { this.detailSheetOpen = false; }
      })
      Column() {
        this.detailPane()
      }
      .layoutWeight(1)
      .width('100%')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
  }

  @Builder criterionRow(crit: TasksKernelCriterionItem, manager: string) {
    Column({ space: Tokens.spaceXxs }) {
      Row({ space: Tokens.spaceXs }) {
        PersonaStatusPill({
          tone: projectCoreTaskCriterion(crit).effectiveState === 'met'
            ? 'teal'
            : (projectCoreTaskCriterion(crit).effectiveState === 'expired' || projectCoreTaskCriterion(crit).effectiveState === 'failed'
              ? 'danger'
              : 'neutral'),
          label: tr(projectCoreTaskCriterion(crit).badgeKey)
        })
        Text(crit.criterion)
          .fontSize(Tokens.typeSize('secondary', this.isCompact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(projectCoreTaskCriterion(crit).effectiveState === 'dropped' ? Colors.tertiary : Colors.ink)
          .decoration({ type: projectCoreTaskCriterion(crit).effectiveState === 'dropped' ? TextDecorationType.LineThrough : TextDecorationType.None })
          .layoutWeight(1)
      }
      .width('100%')
      .alignItems(VerticalAlign.Top)

      if (crit.evidence) {
        Text(crit.evidence)
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }
      if (crit.return_reason) {
        Text(crit.return_reason)
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger)
          .width('100%')
      }
      if (crit.observed_state) {
        Text(this.criterionObservedStateText(crit.observed_state))
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('core_tasks.criterion.observed_state.' + crit.id)
      }
      if (crit.observed_at) {
        Text(formatWhen(crit.observed_at, Date.now(), this.activeLocale())
          ? tr('core_tasks_criterion_observed').replace('{when}', formatWhen(crit.observed_at, Date.now(), this.activeLocale()))
          : tr('core_tasks_criterion_observation_old'))
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.tertiary)
          .width('100%')
      }
      if (crit.artifact_url) {
        Button(crit.artifact_label || crit.artifact_url, { type: ButtonType.Normal })
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .constraintSize({ minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.link)
          .onClick(() => { this.openTaskLink(crit.artifact_url || '', manager); })
      }
    }
    .width('100%')
    .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    .alignItems(HorizontalAlign.Start)
    .id('core_tasks.criterion.' + crit.id)
  }

  @Builder handOffSheet() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('core_tasks_handoff_title'),
        closeIdentity: 'core_tasks.handoff.close',
        showDivider: true,
        onClose: () => { if (!this.handOffBusy) this.handOffSheetOpen = false; }
      })
      if (this.detail) {
        Scroll() {
          Column({ space: Tokens.spaceL }) {
            Row({ space: Tokens.spaceXs }) {
              Button(tr('core_tasks_handoff_new_agent'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .layoutWeight(1)
                .backgroundColor(this.handOffMode === 'new' ? Colors.action : Colors.control)
                .fontColor(this.handOffMode === 'new' ? Colors.onAction : Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => { this.handOffMode = 'new'; })
                .id('core_tasks.handoff.mode.new')

              Button(tr('core_tasks_handoff_existing_agent'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .layoutWeight(1)
                .backgroundColor(this.handOffMode === 'existing' ? Colors.action : Colors.control)
                .fontColor(this.handOffMode === 'existing' ? Colors.onAction : Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => { this.handOffMode = 'existing'; })
                .id('core_tasks.handoff.mode.existing')
            }
            .width('100%')

            if (this.handOffMode === 'new') {
              Text(tr('core_tasks_handoff_new_hint'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .width('100%')
            } else {
              if (this.liveAgentSessions(this.detail.task.manager).length === 0) {
                Text(tr('core_tasks_handoff_existing_empty'))
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .width('100%')
              } else {
                Column({ space: Tokens.spaceXs }) {
                  ForEach(this.liveAgentSessions(this.detail.task.manager), (sess: ResourceRow) => {
                    Button({ type: ButtonType.Normal }) {
                      Row({ space: Tokens.spaceS }) {
                        Column({ space: Tokens.spaceXxs }) {
                          Text(sess.title || sess.id)
                            .fontSize(Tokens.typeSize('secondary', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('secondary'))
                            .maxFontScale(Tokens.typeMaxScale('secondary'))
                            .fontWeight(FontWeight.Medium)
                            .fontColor(Colors.ink)
                            .width('100%')
                            .textAlign(TextAlign.Start)
                          Text(sess.machine + (sess.detail ? ' · ' + sess.detail : ''))
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.secondary)
                            .width('100%')
                            .textAlign(TextAlign.Start)
                        }
                        .layoutWeight(1)
                        .alignItems(HorizontalAlign.Start)
                        if (this.handOffSessionKey === sess.key()) {
                          SymbolGlyph(Symbols.check).fontSize('15vp').fontColor([Colors.link])
                        }
                      }
                      .width('100%')
                      .padding(Tokens.spaceM)
                    }
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .backgroundColor(this.handOffSessionKey === sess.key() ? Colors.selection : Colors.surface)
                    .borderRadius(Tokens.radiusControl)
                    .onClick(() => { this.handOffSessionKey = sess.key(); })
                    .id('core_tasks.handoff.session.' + sess.id)
                  }, (sess: ResourceRow) => sess.key() + '|' + sess.title + '|' + sess.state)
                }
                .width('100%')
              }
            }

            Column({ space: Tokens.spaceXs }) {
              PersonaSectionLabel({ text: tr('core_tasks_handoff_instructions') })
              TextArea({ text: this.handOffInstruction, placeholder: tr('core_tasks_handoff_instructions_hint') })
                .width('100%')
                .height(96)
                .fontSize(Tokens.typeSize('bodyReading', this.isCompact))
                .minFontScale(Tokens.typeMinScale('bodyReading'))
                .maxFontScale(Tokens.typeMaxScale('bodyReading'))
                .onFocus(() => { this.setTextFieldFocused('handoff_instructions', true); })
                .onBlur(() => { this.setTextFieldFocused('handoff_instructions', false); })
                .onChange((val: string) => { this.handOffInstruction = val; })
                .id('core_tasks.handoff.instructions')
            }
            .width('100%')

            Column({ space: Tokens.spaceXs }) {
              Text(tr('core_tasks_handoff_context_prefix').replace('{title}', this.detail.task.title || this.detail.task.id))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .width('100%')
              if (this.detail.task.notes) {
                Text(this.detail.task.notes)
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .maxLines(3)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .width('100%')
              }
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.surface)
            .borderRadius(Tokens.radiusControl)

            if (this.handOffError) {
              Text(trError(this.handOffError))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .width('100%')
            }

            Button(
              this.handOffBusy
                ? tr('loading')
                : tr(this.handOffMode === 'new' ? 'core_tasks_handoff_continue' : 'core_tasks_handoff_send'),
              { type: ButtonType.Capsule }
            )
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlBar })
              .backgroundColor(Colors.action)
              .fontColor(Colors.onAction)
              .fontSize(Tokens.typeSize('buttonPrimary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
              .enabled(!this.handOffBusy && (this.handOffMode === 'new' || !!this.handOffSessionKey))
              .onClick(() => {
                if (!this.detail) return;
                if (this.handOffMode === 'new') {
                  this.launchNewAgentForTask(this.detail);
                } else {
                  void this.submitExistingAgentHandOff(this.detail);
                }
              })
              .id('core_tasks.handoff.submit')
          }
          .padding(Tokens.page)
          .width('100%')
          .alignItems(HorizontalAlign.Start)
        }
        .layoutWeight(1)
        .width('100%')
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('core_tasks.handoff.sheet')
  }

  @Builder createSheet() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('core_tasks_new_title'),
        closeIdentity: 'core_tasks.create.close',
        showDivider: true,
        onClose: () => { this.composerOpen = false; }
      })
      Column({ space: Tokens.spaceM }) {
        TextInput({ text: this.newTitle, placeholder: tr('core_tasks_new_title_placeholder') })
          .constraintSize({ minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .onFocus(() => { this.setTextFieldFocused('create_title', true); })
          .onBlur(() => { this.setTextFieldFocused('create_title', false); })
          .onChange((val: string) => { this.newTitle = val; })
          .id('core_tasks.create.title')

        TextArea({ text: this.newNotes, placeholder: tr('core_tasks_new_notes_placeholder') })
          .constraintSize({ minHeight: Tokens.inputExpanded })
          .fontSize(Tokens.typeSize('bodyReading', this.isCompact))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .onFocus(() => { this.setTextFieldFocused('create_notes', true); })
          .onBlur(() => { this.setTextFieldFocused('create_notes', false); })
          .onChange((val: string) => { this.newNotes = val; })
          .id('core_tasks.create.notes')

        Flex({
          wrap: FlexWrap.Wrap,
          justifyContent: FlexAlign.End,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
        }) {
          Button(tr('cancel'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .onClick(() => { this.composerOpen = false; })
            .id('core_tasks.create.cancel')

          Button(tr('create'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
            .backgroundColor(Colors.action)
            .fontColor(Colors.onAction)
            .fontSize(Tokens.typeSize('buttonPrimary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .enabled(!!this.newTitle.trim() && !this.creating)
            .onClick(() => { void this.createNewTask(); })
            .id('core_tasks.create.submit')
        }
        .width('100%')
      }
      .padding(Tokens.page)
      .width('100%')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
  }

  build() {
    Stack() {
      if (this.directDetailOnly) {
        Column() {
          this.detailPane()
        }
        .width('100%')
        .height('100%')
      } else if (this.showSplitDetail) {
        Row({ space: 0 }) {
          Column() {
            this.listPane()
          }
          .width(Tokens.master)
          .height('100%')

          Divider().vertical(true).strokeWidth(Tokens.divider).color(Colors.divider)

          Column() {
            this.detailPane()
          }
          .layoutWeight(1)
          .height('100%')
        }
        .width('100%')
        .height('100%')
      } else {
        this.listPane()
      }

      Column().width(0).height(0)
        .bindSheet($$this.detailSheetOpen, this.detailSheet(), {
          detents: [SheetSize.LARGE],
          dragBar: true,
          showClose: false,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => { this.detailSheetOpen = false; }
        })

      Column().width(0).height(0)
        .bindSheet($$this.composerOpen, this.createSheet(), {
          detents: [SheetSize.MEDIUM, SheetSize.LARGE],
          dragBar: true,
          showClose: false,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => {
            this.setTextFieldFocused('create_title', false);
            this.setTextFieldFocused('create_notes', false);
            this.composerOpen = false;
          }
        })

      Column().width(0).height(0)
        .bindSheet($$this.handOffSheetOpen, this.handOffSheet(), {
          detents: [SheetSize.MEDIUM, SheetSize.LARGE],
          dragBar: true,
          showClose: false,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => {
            this.setTextFieldFocused('handoff_instructions', false);
            this.handOffSheetOpen = false;
          }
        })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.grouped)
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) {
        this.paneWidth = w;
      }
    })
    .id('core_tasks.root')
  }
}
