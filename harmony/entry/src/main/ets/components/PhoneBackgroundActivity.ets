import { SupervisionRoleActivity } from './SupervisionRoleActivity';
import { resolveChatEntityNavigation } from '../models/SideSessions';
import type { BackgroundRound } from '../core/BackgroundActivity';
import { activityFeedRound, splitBackgroundRounds } from '../core/BackgroundActivity';
import type { BackgroundStallPresentation } from '../core/HomeTerminal';
import { resolveBackgroundStallPresentation } from '../core/HomeTerminal';
import type { TranscriptItem } from '../core/Domain';
import { i18n } from '@kit.LocalizationKit';
import { phoneWhenText } from '../core/PhoneDate';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { PhoneStyle } from '../design/PhoneStyle';
import { TodoWorkspacePage } from './TodoWorkspacePage';
import { Colors } from '../design/Colors';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { conversationFeedPath } from '../models/AssistantFeed';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { ClientModel } from '../models/ClientModel';
import { TodoWorkspaceAgent, TodoWorkspaceItem, todoWorkspaceStatus } from '../models/TodoWorkspace';
import { TranscriptModel } from '../models/TranscriptModel';
import { ResourceRow, Wire } from '../models/Wire';
import { Motion } from '../design/Motion';
import { Haptics } from '../platform/Haptics';
import { WorkingArcSpinner } from './StatusMotionMarks';
import { Disclosure, DisclosureChevron } from './Disclosure';

const VERDICT_LABELS = new Map<string, string>([
  ['accepted', 'phone_todo_row_accepted'],
  ['rework', 'phone_todo_review_rework'],
  ['needs_user', 'phone_todo_review_needs_user'],
  ['cancelled', 'phone_todo_row_cancelled']
]);

@ComponentV2
export struct PhoneBackgroundActivity {
  @Require @Param model: ClientModel;
  @Require @Param row: ResourceRow;
  @Event onClose: () => void = () => {};

  @Event onOpen: (row: ResourceRow) => void = (_row: ResourceRow) => {};

  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onScopedLink?: (address: string, manager: string) => void;
  @Event onCreateAgent: (todo: ResourceRow) => void = (_todo: ResourceRow) => {};
  @Local taskSheet: boolean = false;
  @Local detailTask: ResourceRow | undefined = undefined;
  @Local detailTitle: string = '';

  @Local taskRows: ResourceRow[] = [];
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local viewport: number = 0;
  @Local rounds: BoundRow<BackgroundRound>[] = [];
  @Local feed: Record<string, Object>[] = [];
  @Local opened: string[] = [];
  @Local more: boolean = false;
  @Local cursor: string = '';
  @Local busy: boolean = true;
  @Local error: string = '';
  @Local private stallTickNow: number = Date.now();

  private transcript: TranscriptModel | undefined = undefined;
  private ticket: number = 0;
  private generation: number = -1;
  private scope: string = '';
  private target: string = '';
  private stallTimer: number = -1;

  private current(ticket: number): boolean {
    const main = this.model.mainActivityRow();
    return this.ticket === ticket && this.model.owns(this.generation, this.scope) &&
      main !== undefined && this.model.target(main) === this.target;
  }

  @Monitor('model.collaborationRolesEnabled')
  rolesChanged(): void { if (this.current(this.ticket)) void this.load(); }

  private rolesEnabled(): boolean {
    return this.model.collaborationRolesEnabledFor(this.row.manager);
  }

  @Monitor('model.profile', 'model.connected', 'model.mainId', 'model.mainMachineId')
  accountChanged(): void { if (!this.current(this.ticket)) this.onClose(); }

  aboutToAppear(): void {
    this.stallTickNow = Date.now();
    if (this.stallTimer !== -1) clearInterval(this.stallTimer);
    this.stallTimer = setInterval(() => {
      if (!this.model.isAppInForeground()) return;
      const now = Date.now();
      let needsSecondTick = false;
      let needsMinuteTick = false;
      for (const entry of this.feed) {
        if (!this.isActiveDispatchStage(entry)) continue;
        for (const ag of this.agents(entry)) {
          const pres = this.dispatchStallPresentation(entry, ag);
          if (!pres) continue;
          if (!pres.stalled && pres.activeElapsed) needsSecondTick = true;
          else if (pres.stalled) needsMinuteTick = true;
        }
      }
      if (needsSecondTick || (needsMinuteTick && now - this.stallTickNow >= 60000)) {
        this.stallTickNow = now;
      }
    }, 1000);
    this.load();
  }
  aboutToDisappear(): void {
    this.ticket++;
    this.transcript?.close();
    this.transcript = undefined;
    if (this.stallTimer !== -1) {
      clearInterval(this.stallTimer);
      this.stallTimer = -1;
    }
  }

  private async load(): Promise<void> {
    const ticket = ++this.ticket;
    this.transcript?.close(); this.transcript = undefined;
    this.generation = this.model.connectionGeneration(); this.scope = this.model.scope(); this.target = this.model.target(this.row);
    this.taskRows = this.model.todos;
    this.busy = true; this.error = ''; this.more = false; this.cursor = ''; this.feed = []; this.rounds = []; this.opened = [];
    try {
      this.transcript = this.model.readActivityTranscript(this.row, (items: readonly TranscriptItem[], more: boolean): void => {
        if (!this.current(ticket)) return;
        const actual = this.model.mainActivityRow();
        const running = actual?.state === 'working' || actual?.state === 'running' || Wire.bool(actual?.data() || {}, 'working');
        const next = Array.from(splitBackgroundRounds(items, running, this.rolesEnabled()).rounds);
        this.rounds = reconcileBoundRows(this.rounds, next, (round: BackgroundRound) => round.id,
          this.model, this.model, this.scope, this.scope);
        this.more = more;
      }, (error: Error): void => { if (this.current(ticket)) this.error = error.message; });
      await Promise.all([this.transcript?.open(), this.readFeed(ticket, ''), this.readTasks(ticket)]);
    } catch (error) {
      if (this.current(ticket)) this.error = (error as Error).message || 'failed';
    } finally { if (this.current(ticket)) this.busy = false; }
  }

  private async readTasks(ticket: number): Promise<void> {
    if (!this.model.connected || this.model.demo) return;
    const rows = await this.model.repo().todos();
    if (this.current(ticket)) this.taskRows = rows;
  }

  private async readFeed(ticket: number, cursor: string): Promise<void> {
    if (!this.model.connected || this.model.demo || !this.current(ticket)) return;
    const path = conversationFeedPath(this.row.id, this.row.manager || this.model.profile.manager, cursor);
    const page = await this.model.repo().call(path);
    if (!this.current(ticket)) return;
    const items = new Map<string, Record<string, Object>>();
    for (const item of this.feed.concat(Wire.rows(page, 'items'))) {
      const id = Wire.text(item, 'id');
      if (id) items.set(id, item);
    }
    this.feed = Array.from(items.values());
    const next = Wire.text(page, 'next_cursor');
    this.cursor = next !== cursor ? next : '';
  }

  private async older(): Promise<void> {
    if (this.busy) return;
    this.busy = true; this.error = '';
    const ticket = this.ticket;
    try {
      if (this.more) await this.transcript?.older();
      if (this.current(ticket) && this.cursor) await this.readFeed(ticket, this.cursor);
    } catch (error) { if (this.current(ticket)) this.error = (error as Error).message || 'failed'; }
    finally { if (this.current(ticket)) this.busy = false; }
  }

  private toggle(key: string): void {
    Haptics.tap();
    const opening = !this.opened.includes(key);
    Motion.run(this.getUIContext(), Motion.layout(nativeEnvironment.reduceMotion), () => {
      this.opened = opening ? this.opened.concat([key]) : this.opened.filter((id: string) => id !== key);
    });
    if (opening && key.startsWith('work:')) {
      const round = this.rounds.find((binding: BoundRow<BackgroundRound>) => 'work:' + binding.value.id === key);
      if (round) this.readFoldedWork(round.value, key, this.ticket);
    }
  }

  private async readFoldedWork(round: BackgroundRound, key: string, ticket: number): Promise<void> {
    try {
      for (const item of round.items) {
        if (!this.current(ticket) || !this.opened.includes(key)) return;
        if (item.kind === 'fold') await this.transcript?.unfold(item.id);
      }
    } catch (error) { if (this.current(ticket)) this.error = (error as Error).message; }
  }

  private roundFeed(round: BackgroundRound): Record<string, Object>[] {
    return this.feed.filter((item: Record<string, Object>): boolean =>
      activityFeedRound([round], Wire.text(item, 'kind'), Date.parse(Wire.text(item, 'at'))) === round.id)
      .sort((left: Record<string, Object>, right: Record<string, Object>): number =>
        Date.parse(Wire.text(left, 'at')) - Date.parse(Wire.text(right, 'at')));
  }

  private transcriptLabel(item: TranscriptItem): string {
    if (item.kind !== 'tool_use') return item.text || '';
    const input = Wire.object(Wire.record(item as Object), 'tool_input');
    return Wire.text(input, 'description') || Wire.text(input, 'text') || String(item.tool_name || '');
  }

  private changeFold(item: TranscriptItem): void {
    const ticket = this.ticket;
    this.transcript?.unfold(item.id).catch((error: Error): void => { if (this.current(ticket)) this.error = error.message; });
  }

  private task(item: Record<string, Object>): ResourceRow | undefined {
    const id = Wire.text(item, 'ref');
    const owner = this.row.manager || this.model.profile.manager;
    return this.taskRows.find((row: ResourceRow) => row.id === id && (!row.manager || row.manager === owner) &&
      (!row.group || row.group === this.row.group || row.group === this.model.profile.id));
  }

  private taskTitle(item: Record<string, Object>): string {
    return this.task(item)?.title || Wire.text(Wire.object(item, 'body'), 'title') || tr('activity_task');
  }

  private agents(item: Record<string, Object>): TodoWorkspaceAgent[] {
    const raw = this.task(item)?.data();
    if (!raw) return [];
    const agents = Wire.rows(raw, 'agents').map((agent: Record<string, Object>) => new TodoWorkspaceAgent(agent))
      .filter((agent: TodoWorkspaceAgent) => agent.machineId && agent.sessionId && !agent.startError);
    if (!agents.length) return [];
    // The hub can later attach another Agent. Only the Agents linked together at this handoff belong on its card.
    const times = agents.map((agent: TodoWorkspaceAgent) => Date.parse(agent.linkedAt));
    if (times.some((at: number) => !Number.isFinite(at))) return agents.filter((_agent: TodoWorkspaceAgent, i: number) => !Number.isFinite(times[i]));
    const first = Math.min(...times);
    return agents.filter((_agent: TodoWorkspaceAgent, i: number) => times[i] - first <= 120000);
  }

  private listed(agent: TodoWorkspaceAgent): ResourceRow | undefined {
    const owner = this.row.manager || this.model.profile.manager;
    return this.model.sessions.find((session: ResourceRow) => session.manager === owner &&
      session.machine === agent.machineId && (session.session || session.id) === agent.sessionId);
  }

  private follow(item: Record<string, Object>, agent?: TodoWorkspaceAgent): void {
    const task = this.task(item);
    if (!this.current(this.ticket) || !task) return;
    if (!agent) {
      this.detailTask = task; this.detailTitle = task.title; this.taskSheet = true;
      return;
    }
    const current = this.agents(item).find((row: TodoWorkspaceAgent) =>
      row.machineId === agent.machineId && row.sessionId === agent.sessionId);
    if (!current) return;
    const existing = this.listed(current);
    if (existing) { this.onOpen(existing); return; }
    const row = new ResourceRow(current.sessionId, current.title || task.title, 'session');
    row.machine = current.machineId; row.session = current.sessionId; row.manager = task.manager || this.model.profile.manager;
    row.group = task.group || this.row.group; row.path = current.cwd; row.raw = current.raw;
    this.onOpen(row);
  }

  private titleFor(item: Record<string, Object>, agent?: TodoWorkspaceAgent): string {
    return (agent ? this.listed(agent)?.title.trim() || agent.title.trim() : '') || this.taskTitle(item);
  }

  private badge(item: Record<string, Object>): string {
    const wake = Wire.text(Wire.object(item, 'body'), 'wake');
    return tr('activity_handoff_' + (['active', 'resumed', 'continuation'].includes(wake) ? wake : 'new'));
  }

  private status(item: Record<string, Object>, agent?: TodoWorkspaceAgent): string {
    const task = this.task(item);
    if (!task) return tr('activity_task_gone');
    const todo = new TodoWorkspaceItem(task.data(), task.manager);
    if (todo.startError) return tr('activity_start_failed');
    if (!agent) return tr(todo.doneAt ? 'activity_closed' : 'activity_starting_agent');
    const stage = todoWorkspaceStatus(todo, this.model.sessions);
    const session = this.listed(agent);
    if (!session || Wire.bool(session.data(), 'starting')) return tr('activity_starting');
    return tr(['needs_you', 'working'].includes(stage) ? stage : 'todo_state_' + stage);
  }

  private activityTime(agent: TodoWorkspaceAgent): string {
    const row = this.listed(agent);
    const data = row?.data() || {};
    const at = Wire.text(data, 'activity_at') || Wire.text(data, 'updated_at');
    const locale = this.model.language && this.model.language !== 'default' ? this.model.language : i18n.getSystemLanguage();
    return phoneWhenText(at, Date.now(), locale) || tr('activity_no_motion');
  }

  private isActiveDispatchStage(item: Record<string, Object>): boolean {
    const task = this.task(item);
    if (!task) return false;
    const todo = new TodoWorkspaceItem(task.data(), task.manager);
    if (todo.doneAt) return false;
    const stage = todoWorkspaceStatus(todo, this.model.sessions);
    return stage !== 'done' && stage !== 'cancelled';
  }

  private dispatchStallPresentation(item: Record<string, Object>, agent?: TodoWorkspaceAgent): BackgroundStallPresentation | undefined {
    if (!agent || !this.isActiveDispatchStage(item)) return undefined;
    const row = this.listed(agent);
    if (!row) return undefined;
    const pres = resolveBackgroundStallPresentation(row.data(), this.stallTickNow);
    if (!pres.stalled && !pres.activeElapsed) return undefined;
    return pres;
  }

  private dispatchStallText(item: Record<string, Object>, agent?: TodoWorkspaceAgent): string {
    const pres = this.dispatchStallPresentation(item, agent);
    if (!pres) return '';
    if (pres.stalled && pres.quiet) {
      return tr(pres.quiet.key).replace('{n}', String(pres.quiet.value));
    }
    return pres.activeElapsed;
  }

  @Builder disclosure(label: string, key: string, identity: string) {
    Disclosure({
      open: this.opened.includes(key),
      label: label,
      tint: Colors.secondary,
      compact: false,
      fullWidth: true,
      viewId: identity,
      onToggle: () => this.toggle(key)
    })
  }

  @Builder dispatch(item: Record<string, Object>, agent?: TodoWorkspaceAgent, disambiguate: boolean = false) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: 12 }) {
        Stack({ alignContent: Alignment.Center }) {
          PhoneOutlineIcon({name:'dispatchToAgent',color:Colors.ink})
        }.width(32).height(32).backgroundColor($r('app.color.activity_icon_well')).borderRadius(16).accessibilityLevel('no')
        Column({ space: 4 }) {
          Row({ space: 6 }) {
            Text(this.titleFor(item, agent))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
            Text(this.badge(item))
              .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('badge'))
              .maxFontScale(Tokens.typeMaxScale('badge'))
              .fontWeight(FontWeight.Bold)
              .fontColor(Wire.text(Wire.object(item, 'body'), 'wake') === 'active' ? Colors.ink : Colors.surface)
              .backgroundColor(Wire.text(Wire.object(item, 'body'), 'wake') === 'active' ? Color.Transparent : Colors.ink)
              .padding({ left: 6, right: 6, top: 1, bottom: 1 }).border({ width: 0.5, color: Colors.ink, radius: 10 }).maxLines(1).id('dispatch.badge')
          }.width('100%')
          Row({ space: 4 }) {
            if (agent) {
              Text(this.activityTime(agent) + ' ·')
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.tertiary).maxLines(1)
              WorkingArcSpinner({ diameter: 12, tint: Colors.workingMark, surface: Color.Transparent, showCoreDot: false })
            }
            Text(this.status(item, agent))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).maxLines(2)
          }
          if (this.dispatchStallText(item, agent)) {
            Text(this.dispatchStallText(item, agent))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(this.dispatchStallPresentation(item, agent)?.stalled ? Colors.working : Colors.secondary)
              .maxLines(1)
              .id('dispatch.stall.' + Wire.text(item, 'ref'))
          }
        }.alignItems(HorizontalAlign.Start).layoutWeight(1)
        if (this.task(item)) { SymbolGlyph($r('sys.symbol.arrow_up_right')).fontSize('13vp').fontColor([Colors.secondary]).accessibilityLevel('no') }
      }.width('100%').padding(12).constraintSize({ minHeight: 64 })
    }.width('100%').padding(0).backgroundColor(Colors.styleCard || $r('app.color.activity_task_card')).border({ width: 0.5, color: $r('app.color.activity_card_edge'), radius: 15 })
      .enabled(!!this.task(item)).onClick(() => this.follow(item, agent))
      .id('dispatch.task.' + Wire.text(item, 'ref') + (disambiguate && agent ? '.' + agent.sessionId : ''))
  }

  @Builder answered(item: Record<string, Object>) {
    Column({ space: 6 }) {
      Button({ type: ButtonType.Capsule }) {
        Row({ space: 6 }) {
          DisclosureChevron({ open: this.opened.includes(Wire.text(item, 'id')), tint: Colors.secondary, chevronSize: '10vp' })
          SymbolGlyph(Symbols.check).fontSize('12vp').fontColor([Colors.secondary])
          Text(this.taskTitle(item) + ' · ' + (Wire.text(Wire.object(item, 'body'), 'answer') || tr('activity_answered')))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
        }.padding({ left: 11, right: 11, top: 5, bottom: 5 }).constraintSize({ minHeight: 28 })
      }.padding(0).backgroundColor($r('app.color.activity_answer_chip')).constraintSize({ maxWidth: '100%' })
        .responseRegion({ x: 0, y: -8, width: '100%', height: Tokens.controlBar })
        .accessibilitySelected(this.opened.includes(Wire.text(item,'id'))).onClick(() => this.toggle(Wire.text(item, 'id'))).id('answered-line')
      if (this.opened.includes(Wire.text(item, 'id'))) {
        Column({ space: 6 }) {
          Text(Wire.text(Wire.object(item, 'body'), 'question')).fontColor(Colors.ink)
            .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .fontWeight(FontWeight.Medium)
          Text(Wire.text(Wire.object(item, 'body'), 'answer')).fontColor(Colors.secondary)
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
          if (Wire.text(Wire.object(item, 'body'), 'reason')) {
            Text(Wire.text(Wire.object(item, 'body'), 'reason')).fontColor(Colors.secondary)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
          }
        }.width('100%').padding(12).alignItems(HorizontalAlign.Start).backgroundColor($r('app.color.activity_answer_chip')).borderRadius(14).id('answered-detail')
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder routed(item: Record<string, Object>) {
    Column({ space: 4 }) {
      Button({ type: ButtonType.Normal }) {
        Row({ space: 4 }) {
          Text(Wire.text(Wire.object(item, 'body'), 'from') === 'assistant' ? 'Persona →' : tr('activity_me') + ' →')
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
          Text('@' + this.taskTitle(item))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }.padding(0).backgroundColor(Color.Transparent)
        .constraintSize({ minHeight: Tokens.controlBar })
        .enabled(!!this.task(item)).onClick(() => this.follow(item)).id('activity.routed.task')
      Text(Wire.text(Wire.object(item, 'body'), 'text')).width('100%').textAlign(TextAlign.Start)
        .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .fontColor(Colors.ink).padding({ left: 16, right: 16, top: 12, bottom: 12 }).backgroundColor($r('app.color.activity_exchange_fill')).borderRadius(17)
        .id('exchange.text')
    }.width('100%').padding({ right: 32 }).alignItems(HorizontalAlign.Start).id('exchange.routed')
  }

  @Builder feedRow(item: Record<string, Object>) {
    if (Wire.text(item, 'kind') === 'task') {
      if (this.agents(item).length) {
        Column({ space: 8 }) {
          ForEach(this.agents(item), (agent: TodoWorkspaceAgent) => { this.dispatch(item, agent, this.agents(item).length > 1) },
            (agent: TodoWorkspaceAgent) => agent.machineId + ':' + agent.sessionId)
        }.width('100%')
      } else { this.dispatch(item) }
    } else if (Wire.text(item, 'kind') === 'routed') { this.routed(item) }
    else if (Wire.text(item, 'kind') === 'answered') { this.answered(item) }
  }

  private recordOutcome(round: BackgroundRound): string {
    const summary = round.summary;
    if (!summary) return '';
    const verdict = summary.verdict === 'rework' && !summary.round ? 'todo_wait_blocker_changes_requested'
      : VERDICT_LABELS.get(summary.verdict || '');
    return verdict ? tr(verdict).replace('{round}', String(summary.round || '')) + ' · ' + summary.text : summary.text;
  }

  private recordLabel(round: BackgroundRound): string {
    const outcome = this.recordOutcome(round);
    if (!outcome) return round.sourceTitle || tr('activity_record');
    const source = round.sourceTitle || (round.sourceKind === 'notice' ? tr('activity_task_notice') : '');
    const label = round.sourceKind === 'supervision'
      ? '@' + (source || tr('chat_forward_source_supervision')).replace(/^@/, '') : source;
    return label ? label + ' · ' + outcome : outcome;
  }

  @Builder activity(binding: BoundRow<BackgroundRound>) {
    Column({ space: 16 }) {
      if (binding.value.supervisionActivity && this.rolesEnabled()) {
        SupervisionRoleActivity({
          activity: binding.value.supervisionActivity!, model: this.model, row: this.row, identity: binding.value.id,
          outcome: this.recordOutcome(binding.value), open: this.opened.includes(binding.value.id),
          onToggle: (): void => this.toggle(binding.value.id),
          onLink: (address: string): void => {
            if (!this.current(this.ticket) || !this.rolesEnabled()) return;
            const owner = this.row.manager || this.model.profile.manager;
            const navigation = resolveChatEntityNavigation(address, this.model, owner);
            if (navigation.row) this.onOpen(navigation.row);
            else if (this.onScopedLink) this.onScopedLink(address, owner);
            else this.onLink(address);
          }
        })
      } else {
        this.disclosure(this.recordLabel(binding.value), binding.value.id, 'supervision-record')
      }
      if (this.opened.includes(binding.value.id)) {
        if (!binding.value.supervisionActivity || !this.rolesEnabled()) {
          Column({ space: 6 }) {
            Text(tr('activity_input'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
            Text(binding.value.items[0].text || '').width('100%')
              .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyReading'))
              .maxFontScale(Tokens.typeMaxScale('bodyReading'))
              .fontColor(Colors.ink)
          }.width('100%').padding(12).alignItems(HorizontalAlign.Start).backgroundColor($r('app.color.activity_answer_chip')).borderRadius(14).id('supervision-input')
        }
        this.disclosure(tr('work_summary'), 'work:' + binding.value.id, 'work-head')
        if (this.opened.includes('work:' + binding.value.id)) {
          ForEach(binding.value.items.slice(1), (item: TranscriptItem) => {
            if (item.kind === 'fold') {
              Button(tr('activity_expand'))
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .onClick(() => this.changeFold(item)).id('activity.fold.' + item.id)
            } else if (this.transcriptLabel(item)) {
              Text(this.transcriptLabel(item)).width('100%')
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink).textAlign(TextAlign.Start)
            }
          }, (item: TranscriptItem) => item.id)
        }
      }
      ForEach(this.roundFeed(binding.value), (item: Record<string, Object>) => { this.feedRow(item) }, (item: Record<string, Object>) => Wire.text(item, 'id'))
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder taskDetail() {
    if (this.detailTask) {
      Column() {
        PersonaSheetHeader({
          title: this.detailTitle,
          closeIdentity: 'activity.task.close',
          onClose: () => { this.taskSheet = false; }
        })
        TodoWorkspacePage({ model: this.model, row: this.detailTask, list: false, visible: this.taskSheet,
          onTitle: (title: string) => { this.detailTitle = title; },
          onOpen: (row: ResourceRow) => { this.taskSheet = false; this.onOpen(row); },
          onOpenResource: (row: ResourceRow) => { this.taskSheet = false; this.onOpen(row); },
          onLink: (address: string) => this.onLink(address),
          onScopedLink: (address: string, manager: string) => { if (this.onScopedLink) { this.onScopedLink(address, manager); } else { this.onLink(address); } },
          onCreateAgent: (row: ResourceRow) => { this.taskSheet = false; this.onCreateAgent(row); } })
      }.width('100%').height('100%').backgroundColor(Colors.sheetBackground).id('activity.task.page')
    }
  }

  build() {
    Column() {
      Row().width(60).height(4).borderRadius(2).backgroundColor($r('app.color.activity_grabber')).margin({ top: 5, bottom: 4 }).accessibilityLevel('no')
      PersonaSheetHeader({
        title: tr('background_activity'),
        closeIdentity: 'activity.close',
        onClose: () => this.onClose()
      })
      if (this.error) {
        Text(trError(this.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).padding(12)
        Button(tr('retry'))
          .constraintSize({ minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .onClick(() => this.load()).id('activity.retry')
      }
      if (!this.rounds.length && this.busy) {
        Blank()
        LoadingProgress().width(32).height(32)
        Blank()
      } else if (!this.rounds.length && !this.more && !this.cursor && !this.error) {
        Blank()
        SymbolGlyph($r('sys.symbol.clock')).fontSize('38vp').fontColor([Colors.secondary])
        Text(tr('activity_empty'))
          .fontSize(Tokens.typeSize('pageTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('pageTitle'))
          .maxFontScale(Tokens.typeMaxScale('pageTitle'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).margin({ top: 10 })
        Text(tr('activity_empty_detail'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).margin({ top: 6 }).id('background-activity-empty')
        Blank()
      } else {
        Scroll() {
          Column({ space: 16 }) {
            if (this.more || this.cursor) {
              Button(tr('load_more'))
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .enabled(!this.busy).onClick(() => this.older()).id('activity.older')
            }
            ForEach(this.rounds, (binding: BoundRow<BackgroundRound>) => { this.activity(binding) },
              (binding: BoundRow<BackgroundRound>) => binding.key)
          }.width('100%').constraintSize({ minHeight: this.viewport }).justifyContent(FlexAlign.End)
            .padding({ left: 16, right: 16, top: 12, bottom: 82 })
        }.width('100%').layoutWeight(1).align(Alignment.Top).scrollBar(BarState.Off)
          .onAreaChange((_old: Area, area: Area) => { this.viewport = Number(area.height); }).id('activity.scroll')
      }
    }.width('100%').height('100%').backgroundColor(Colors.stylePage || $r('app.color.activity_sheet_fill')).id('background-activity-page')
      .bindSheet($$this.taskSheet, this.taskDetail(), { height: SheetSize.LARGE, dragBar: true, showClose: false,
        onDisappear: () => { this.taskSheet = false; this.detailTask = undefined; } })
  }
}
