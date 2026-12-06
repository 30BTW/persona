import { LengthMetrics } from '@kit.ArkUI';
import {
  buildCoreTaskAcceptRequest,
  buildCoreTaskCreateRequest,
  buildCoreTaskDeleteRequest,
  buildCoreTaskDetailRequest,
  buildCoreTaskDoneCheckRequest,
  buildCoreTaskEditRequest,
  buildCoreTaskQuietRequest,
  buildCoreTaskRetryRequest,
  buildCoreTaskSeenRequest,
  buildCoreTasksListRequest,
  CORE_TASKS_TAB_FILTERS,
  coreTaskPhaseLabelKey,
  coreTaskPhaseTone,
  coreTaskWaitLabelKey,
  filterCoreTaskSummaries,
  isTaskManagerOffline,
  isTaskNotFound,
  isTasksContractsUnavailable,
  isTerminalCoreTaskPhase,
  mergeCoreTaskPages,
  parseCoreTaskDetailResponse,
  parseCoreTasksListResponse,
  resolveTasksCapability,
  shouldContinueCoreTaskPaging
} from '../core/TasksKernel';
import type {
  CoreTasksTabFilter,
  TasksKernelAskOption,
  TasksKernelCapability,
  TasksKernelCounts,
  TasksKernelDecisionItem,
  TasksKernelDetailResponse,
  TasksKernelGateItem,
  TasksKernelItemSummary,
  TasksKernelLinkItem,
  TasksKernelManagerEntry
} from '../core/TasksKernel';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Motion } from '../design/Motion';
import { PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { HttpFailure } from '../platform/HubTransport';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { PersonaEmptyState } from './PersonaEmptyState';
import { PersonaSkeleton } from './PersonaSkeleton';
import { CardLinksView } from './CardLinksView';
import { SecondOpinionPanel } from './SecondOpinionPanel';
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
  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onScopedLink?: (address: string, manager: string) => void;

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

  private mounted: boolean = false;
  private lastScope: string = '';
  private listSeq: number = 0;
  private detailSeq: number = 0;
  private opCounter: number = 0;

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

  aboutToAppear(): void {
    this.mounted = true;
    this.lastScope = this.model.scope();
    void this.loadList(true);
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.listSeq++;
    this.detailSeq++;
  }

  private resetScopeState(): void {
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
      void this.loadList(true);
      return;
    }
    void this.loadList(false);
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
        tasks_inbox_v1: Wire.has(data, 'tasks_inbox_v1') ? Wire.bool(data, 'tasks_inbox_v1') : undefined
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

  private visibleTasks(): TasksKernelItemSummary[] {
    return filterCoreTaskSummaries(this.tasks, this.filter, this.query);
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
    if (resetCache) {
      this.etag = '';
      this.nextCursor = '';
    }
    if (!this.tasks.length || resetCache) this.loading = true;
    this.loadError = '';
    this.contractsUnavailable = false;
    this.managerOffline = false;

    const req = buildCoreTasksListRequest({
      filter: this.filter,
      limit: CORE_TASKS_PAGE_LIMIT,
      manager,
      etag: resetCache ? '' : this.etag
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
      if (parsed.etag) this.etag = parsed.etag;
      if (parsed.revision) this.revision = parsed.revision;
      this.loading = false;
      this.refreshing = false;
    } catch (err) {
      if (!this.mounted || seq !== this.listSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.loading = false;
      this.refreshing = false;
      if (err instanceof HttpFailure) {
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
    const req = buildCoreTasksListRequest({
      filter: this.filter,
      limit: CORE_TASKS_PAGE_LIMIT,
      cursor,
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
      if (parsed.etag) this.etag = parsed.etag;
      if (parsed.revision) this.revision = parsed.revision;
    } catch (_) {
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
      await this.loadList(true);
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
      await Promise.all([
        this.loadList(true),
        this.loadTaskDetail(taskId, manager)
      ]);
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
          this.filter = tab;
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
            label: tr(coreTaskPhaseLabelKey(task.phase))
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
          .onChange((val: string) => { this.query = val; })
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
          if (this.loading && !this.tasks.length) {
            ListItem() {
              PersonaSkeleton({ variant: 'list_row', rows: 4, identity: 'core_tasks.skeleton' })
            }
          } else if (!this.visibleTasks().length) {
            ListItem() {
              PersonaEmptyState({
                symbol: this.query.trim() ? Symbols.search : $r('sys.symbol.list_checkmark'),
                title: this.query.trim()
                  ? tr('core_tasks_empty_search_title')
                  : tr('core_tasks_empty_' + this.filter + '_title'),
                message: this.query.trim()
                  ? tr('core_tasks_empty_search_body')
                  : tr('core_tasks_empty_' + this.filter + '_body'),
                actionLabel: this.query.trim() ? tr('clear') : tr('refresh'),
                identity: 'core_tasks.empty',
                onAction: () => {
                  if (this.query.trim()) this.query = '';
                  else void this.loadList(true);
                }
              })
            }
          } else {
            ForEach(this.visibleTasks(), (task: TasksKernelItemSummary) => {
              ListItem() {
                this.taskRow(task)
              }
            }, (task: TasksKernelItemSummary) => task.manager + '|' + task.id + '|' + task.phase + '|' + task.updated_at)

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
              label: tr(coreTaskPhaseLabelKey(d.task.phase))
            })
            if (d.task.quiet) {
              PersonaStatusPill({ tone: 'neutral', label: tr('core_tasks_quiet') })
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
            Text(d.task.ask.question || d.task.ask.verdict || d.task.ask.summary)
              .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .width('100%')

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

        if (d.decisions.length > 0) {
          Column({ space: Tokens.spaceXs }) {
            Text(tr('core_tasks_decisions'))
              .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(600)
              .fontColor(Colors.secondary)
            ForEach(d.decisions, (dec: TasksKernelDecisionItem) => {
              Column({ space: Tokens.spaceXxs }) {
                Text(dec.question)
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                Text(dec.choice)
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.link)
                if (dec.links && dec.links.length > 0) {
                  CardLinksView({
                    links: dec.links,
                    todoId: dec.todo_id || d.task.id,
                    idPrefix: 'core_tasks.decision.link.' + dec.id,
                    compact: true,
                    onLink: (address: string) => { this.openTaskLink(address, d.task.manager); }
                  })
                }
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
            }, (dec: TasksKernelDecisionItem) => dec.id + '|' + dec.choice + '|' + (dec.links || []).map((l: CardDeliverableLink) => l.url + '|' + l.label + '|' + (l.knownKind || l.unknownKind)).join(','))
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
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
            Button(tr(isTerminalCoreTaskPhase(d.task.phase) ? 'reopen' : 'todo_complete'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.action)
              .fontColor(Colors.onAction)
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
          .onChange((val: string) => { this.newTitle = val; })
          .id('core_tasks.create.title')

        TextArea({ text: this.newNotes, placeholder: tr('core_tasks_new_notes_placeholder') })
          .constraintSize({ minHeight: Tokens.inputExpanded })
          .fontSize(Tokens.typeSize('bodyReading', this.isCompact))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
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
      if (this.showSplitDetail) {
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
          onDisappear: () => { this.composerOpen = false; }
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
