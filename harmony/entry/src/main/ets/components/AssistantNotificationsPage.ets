import { LengthMetrics } from '@kit.ArkUI';
import type {
  AssistantNotificationDestination,
  AssistantNotificationEntry,
  AssistantNotificationsFilter,
  NotificationDeliveryBadge,
  NotificationFallbackBadge
} from '../core/AssistantNotifications';
import { formatNotificationRelativeTime } from '../core/AssistantNotifications';
import {
  DEFAULT_HISTORY_FILTER,
  HISTORY_FILTER_OPTIONS,
  filterHistoryEntries,
  resolveFocusedHistoryEntryId
} from '../core/InboxHistoryTab';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import type { PersonaStatusTone } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { AssistantNotificationsStore, assistantNotificationsStore } from '../models/AssistantNotificationsStore';
import { ActiveRecordingsStore, activeRecordingsStore } from '../models/ActiveRecordingsStore';
import { toastCenter } from '../models/ToastCenter';
import { ClientModel } from '../models/ClientModel';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct AssistantNotificationsPage {
  @Require @Param model: ClientModel;
  @Param embedded: boolean = false;
  @Param focusId: string = '';
  @Param focusSeq: number = 0;
  @Param externalRefreshSeq: number = 0;
  @Param waitingCardIds: string[] = [];
  @Event onOpenSession: (row: ResourceRow) => void = () => {};
  @Event onOpenTodo: (todoId: string) => void = () => {};
  @Event onOpenTaskRun: (taskId: string, runId?: string) => void = () => {};
  @Event onOpenLink: (url: string) => void = () => {};
  @Event onOpenSettings: () => void = () => {};
  @Event onOpenWeeklyReview: (reviewId?: string) => void = () => {};
  @Event onClose: () => void = () => {};

  @Local private store: AssistantNotificationsStore = assistantNotificationsStore;
  @Local private activeRecordings: ActiveRecordingsStore = activeRecordingsStore;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private filter: AssistantNotificationsFilter = DEFAULT_HISTORY_FILTER;
  @Local private refreshing: boolean = false;
  @Local private pressedId: string = '';
  @Local private focusedEntryId: string = '';
  private listScroller: Scroller = new Scroller();
  private appliedFocusToken: string = '';

  aboutToAppear(): void {
    this.store.configure(this.model);
    this.store.setVisible(true);
    this.activeRecordings.configure(this.model);
    this.activeRecordings.refresh(this.model).catch(() => undefined);
    this.syncFocusLanding();
  }

  aboutToDisappear(): void {
    this.store.setVisible(false);
  }

  @Monitor('model', 'model.profile', 'model.connected', 'model.demo')
  onModelScopeChanged(): void {
    this.store.configure(this.model);
    this.activeRecordings.configure(this.model);
  }

  @Monitor('model.todos', 'model.machines', 'model.mainMachineId')
  onDestinationsChanged(): void {
    this.store.refreshDestinations(this.model);
  }

  @Monitor('focusId', 'focusSeq', 'store.entries', 'waitingCardIds')
  onFocusLandingChanged(): void {
    this.syncFocusLanding();
  }

  @Monitor('externalRefreshSeq')
  onExternalRefreshChanged(): void {
    if (this.embedded && this.externalRefreshSeq > 0) {
      void this.refreshList();
    }
  }

  private waitingSet(): Set<string> {
    return new Set<string>(this.waitingCardIds);
  }

  private syncFocusLanding(): void {
    const cleanFocus = this.focusId.trim();
    if (!cleanFocus) {
      this.focusedEntryId = '';
      this.appliedFocusToken = '';
      return;
    }
    const token = String(this.focusSeq) + ':' + cleanFocus;
    const allVisible = filterHistoryEntries(this.store.entries, 'all', this.waitingSet());
    const target = resolveFocusedHistoryEntryId(allVisible, cleanFocus);
    if (!target || this.appliedFocusToken === token) return;
    this.appliedFocusToken = token;
    this.filter = DEFAULT_HISTORY_FILTER;
    this.focusedEntryId = target;
    const idx = allVisible.findIndex((entry: AssistantNotificationEntry) => entry.id === target);
    if (idx >= 0) {
      Promise.resolve().then(() => {
        try { this.listScroller.scrollToIndex(idx, true, ScrollAlign.CENTER); } catch (_) {}
      });
    }
  }

  private cardRim(): ResourceColor {
    return this.env.dark ? (Colors.styleEdge || Colors.hairlineGlass) : PhoneStyle.cardBorder(this.env.dark);
  }

  private filteredEntries(): AssistantNotificationEntry[] {
    return filterHistoryEntries(this.store.entries, this.filter, this.waitingSet());
  }

  private filterTitle(option: AssistantNotificationsFilter): string {
    if (option === 'unhandled') return tr('notif_filter_unhandled');
    if (option === 'handled') return tr('notif_filter_handled');
    return tr('notif_filter_all');
  }

  private openDestinationLabel(dest: AssistantNotificationDestination): string {
    if (dest.kind === 'session') return tr('notif_open_chat');
    if (dest.kind === 'todo') return tr('notif_open_todo');
    if (dest.kind === 'task_run') return tr('notif_open_task');
    return tr('notif_open_link');
  }

  private openDestination(dest: AssistantNotificationDestination): void {
    Haptics.selection();
    if (dest.kind === 'todo') {
      this.onClose();
      this.onOpenTodo(dest.todoId);
      return;
    }
    if (dest.kind === 'task_run') {
      this.onClose();
      this.onOpenTaskRun(dest.taskId, dest.runId);
      return;
    }
    if (dest.kind === 'url') {
      this.onClose();
      this.onOpenLink(dest.url);
      return;
    }
    const targetGroup = dest.group || this.model.profile.id;
    const targetManager = this.model.profile.manager;
    const pool = this.model.directorySessions.concat(this.model.sessions).concat(this.model.conversations);
    const existing = pool.find((r: ResourceRow) =>
      r.machine === dest.machineId &&
      (r.session || r.id) === dest.sessionId &&
      (r.group === targetGroup ||
        (!r.group && targetGroup === this.model.profile.id) ||
        (!!dest.group && dest.group === this.model.profile.hubId && r.group === this.model.profile.id)) &&
      (r.manager === targetManager || !r.manager)
    );
    if (existing) {
      this.onClose();
      this.onOpenSession(existing);
      return;
    }
    const rowGroup = dest.group && dest.group === this.model.profile.hubId
      ? this.model.profile.id
      : (dest.group || this.model.profile.id);
    const row = ResourceRow.from(
      Wire.payload(['id', 'session_id', 'machine_id', 'manager', 'title'],
        [dest.sessionId, dest.sessionId, dest.machineId, this.model.profile.manager, tr('agent_untitled')]),
      'session'
    );
    row.group = rowGroup;
    row.manager = this.model.profile.manager;
    row.machine = dest.machineId;
    row.session = dest.sessionId;
    this.onClose();
    this.onOpenSession(row);
  }

  private deliveryTone(badge: NotificationDeliveryBadge): PersonaStatusTone {
    if (badge.tone === 'danger') return 'danger';
    if (badge.tone === 'warning') return 'working';
    return 'neutral';
  }

  private fallbackTone(badge: NotificationFallbackBadge): PersonaStatusTone {
    if (badge.tone === 'positive') return 'teal';
    if (badge.tone === 'danger') return 'danger';
    return 'neutral';
  }

  private fallbackLabel(badge: NotificationFallbackBadge): string {
    const channelName = badge.channel.trim() || '-';
    return tr(badge.labelKey).replace('{channel}', channelName);
  }

  private destinationKey(dest: AssistantNotificationDestination | null | undefined): string {
    if (!dest) return 'none';
    if (dest.kind === 'session') {
      return 'session:' + dest.machineId + ':' + dest.sessionId + ':' + (dest.group || '');
    }
    if (dest.kind === 'todo') return 'todo:' + dest.todoId;
    if (dest.kind === 'task_run') return 'task_run:' + dest.taskId + ':' + (dest.runId || '');
    return 'url:' + dest.url;
  }

  private deliveryBadgeKey(badge: NotificationDeliveryBadge | undefined): string {
    if (!badge) return 'none';
    return badge.tone + '|' + badge.labelKey + '|' + (badge.detail || '');
  }

  private fallbackBadgeKey(badge: NotificationFallbackBadge | undefined): string {
    if (!badge) return 'none';
    return badge.tone + '|' + badge.labelKey + '|' + badge.channel + '|' + (badge.detail || '');
  }

  private isRecordingActiveForEntry(entry: AssistantNotificationEntry): boolean {
    if (!entry.recordingId) return false;
    return this.activeRecordings.recordings.some((r) => r.id === entry.recordingId);
  }

  private stopRecordingForEntry(entry: AssistantNotificationEntry): void {
    if (!entry.recordingId) return;
    Haptics.attention();
    void this.activeRecordings.stopRecording(this.model, entry.recordingId).then((state) => {
      if (state) {
        if (entry.canAck && !entry.isHandled) {
          void this.store.toggleAck(this.model, entry.id, true);
        }
      } else if (this.activeRecordings.lastError) {
        toastCenter.error(tr(this.activeRecordings.lastError));
      }
    });
  }

  private entryRenderKey(entry: AssistantNotificationEntry): string {
    return [
      entry.id,
      entry.isHandled ? '1' : '0',
      entry.canAck ? '1' : '0',
      entry.record?.held === true ? '1' : '0',
      entry.heldReasonKey,
      entry.title,
      entry.summary,
      String(entry.extraLines.length),
      entry.extraLines.join('\u001f'),
      entry.runStatus || '',
      entry.sourceLabel,
      String(entry.timestampMs),
      this.destinationKey(entry.destination),
      this.deliveryBadgeKey(entry.deliveryBadge),
      this.fallbackBadgeKey(entry.fallbackBadge),
      this.store.isBusy(entry.id) ? '1' : '0',
      this.focusedEntryId === entry.id ? '1' : '0',
      this.isRecordingActiveForEntry(entry) ? '1' : '0',
      entry.recordingId && this.activeRecordings.isStopping(entry.recordingId) ? '1' : '0'
    ].join('\u001e');
  }

  private runStatusTone(status: string): PersonaStatusTone {
    if (status === 'ok' || status === 'done') return 'teal';
    if (status === 'failed' || status === 'error') return 'danger';
    return 'neutral';
  }

  private runStatusLabel(status: string): string {
    if (status === 'ok' || status === 'done') return tr('notif_run_ok');
    if (status === 'failed' || status === 'error') return tr('notif_run_failed');
    if (status === 'skipped') return tr('notif_run_skipped');
    return status;
  }

  private async refreshList(): Promise<void> {
    this.refreshing = true;
    try {
      await this.store.load(this.model);
    } finally {
      this.refreshing = false;
    }
  }

  private cardAccessibleText(entry: AssistantNotificationEntry): string {
    const parts: string[] = [entry.title || tr('notif_untitled')];
    if (entry.summary) parts.push(entry.summary);
    if (entry.heldReasonKey) parts.push(tr(entry.heldReasonKey));
    const timeText = formatNotificationRelativeTime(entry.timestampMs);
    if (timeText) parts.push(timeText);
    return parts.join(', ');
  }

  @Builder swipeAckAction(entry: AssistantNotificationEntry) {
    if (entry.canAck) {
      Row() {
        Button(entry.isHandled ? tr('notif_mark_unhandled') : tr('notif_mark_handled'), { type: ButtonType.Normal })
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .fontColor(entry.isHandled ? Colors.ink : Colors.onAction)
          .backgroundColor(entry.isHandled ? Colors.control : Colors.action)
          .borderRadius(Tokens.radiusCard)
          .enabled(!this.store.isBusy(entry.id))
          .onClick(() => {
            Haptics.tap();
            void this.store.toggleAck(this.model, entry.id, !entry.isHandled);
          })
      }
      .padding({ left: Tokens.spaceS })
      .height('100%')
      .alignItems(VerticalAlign.Center)
    }
  }

  @Builder filterBar() {
    Row({ space: Tokens.spaceS }) {
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceSm), cross: LengthMetrics.vp(Tokens.spaceXs) }
      }) {
        ForEach(HISTORY_FILTER_OPTIONS.slice(), (option: AssistantNotificationsFilter) => {
          Button({ type: ButtonType.Capsule }) {
            Row({ space: Tokens.spaceXs }) {
              Text(this.filterTitle(option))
                .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontWeight(this.filter === option ? 600 : FontWeight.Medium)
                .fontColor(this.filter === option ? Colors.selectedFilterInk : Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
            .constraintSize({ minHeight: Tokens.controlBar })
            .alignItems(VerticalAlign.Center)
          }
          .backgroundColor(this.filter === option ? Colors.selectedFilterFill : Colors.control)
          .padding(0)
          .accessibilitySelected(this.filter === option)
          .onClick(() => {
            Haptics.selection();
            this.filter = option;
          })
          .id('notifications.filter.' + option)
        }, (option: AssistantNotificationsFilter) => option)
      }
      .layoutWeight(1)

      if (this.embedded && this.store.state !== 'unsupported') {
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(Symbols.refresh)
            .fontSize('16vp')
            .fontColor([Colors.ink])
        }
        .width(Tokens.controlBar)
        .height(Tokens.controlBar)
        .padding(0)
        .backgroundColor(Colors.control)
        .responseRegion(ButtonStyles.touchRegion(Tokens.controlBar))
        .accessibilityText(tr('inbox_history_refresh'))
        .bindTips(tr('inbox_history_refresh'))
        .enabled(!this.refreshing)
        .onClick(() => {
          Haptics.tap();
          void this.refreshList();
        })
        .id('notifications.center.refresh')
      }

      Button({ type: ButtonType.Circle }) {
        SymbolGlyph(Symbols.gear)
          .fontSize('16vp')
          .fontColor([Colors.ink])
      }
      .width(Tokens.controlBar)
      .height(Tokens.controlBar)
      .padding(0)
      .backgroundColor(Colors.control)
      .responseRegion(ButtonStyles.touchRegion(Tokens.controlBar))
      .accessibilityText(tr('notifications'))
      .bindTips(tr('notifications'))
      .onClick(() => {
        Haptics.tap();
        if (!this.embedded) this.onClose();
        this.onOpenSettings();
      })
      .id('notifications.center.settings')
    }
    .width('100%')
    .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
    .alignItems(VerticalAlign.Center)
  }

  @Builder notificationCard(entry: AssistantNotificationEntry) {
    Column({ space: Tokens.spaceS }) {
      // Meta row: source icon/label + relative timestamp + destination chevron
      Row({ space: Tokens.spaceSm }) {
        SymbolGlyph(entry.isRoutine ? $r('sys.symbol.clock') : $r('sys.symbol.bell'))
          .fontSize('14vp')
          .fontColor([entry.isRoutine ? Colors.working : Colors.link])
          .accessibilityLevel('no')
          .flexShrink(0)
        if (entry.isRoutine) {
          Text(tr('notif_kind_routine'))
            .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.working)
            .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: 2, bottom: 2 })
            .backgroundColor(Colors.workingWash)
            .borderRadius(Tokens.radiusBadge)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        if (entry.sourceLabel) {
          Text(entry.sourceLabel)
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
        } else {
          Blank().layoutWeight(1)
        }
        if (formatNotificationRelativeTime(entry.timestampMs)) {
          Text(formatNotificationRelativeTime(entry.timestampMs))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .maxLines(1)
            .flexShrink(0)
        }
        if (entry.destination) {
          SymbolGlyph(Symbols.expand)
            .fontSize('12vp')
            .fontColor([Colors.tertiary])
            .accessibilityLevel('no')
            .flexShrink(0)
        }
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      // Title & body summary
      Column({ space: Tokens.spaceXs }) {
        Text(entry.title || tr('notif_untitled'))
          .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.env.isCompactSlab))
          .fontWeight(entry.isHandled ? FontWeight.Normal : 600)
          .fontColor(entry.isHandled ? Colors.secondary : Colors.ink)
          .maxLines(3)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')

        if (entry.summary) {
          Text(entry.summary)
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .maxLines(3)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }

        ForEach(entry.extraLines, (extra: string) => {
          Text(extra)
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
        }, (extra: string, idx: number) => entry.id + ':extra:' + String(idx) + ':' + extra)
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)

      // Held reason callout
      if (entry.heldReasonKey) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.bell_slash'))
            .fontSize('14vp')
            .fontColor([Colors.secondary])
            .accessibilityLevel('no')
            .margin({ top: 2 })
            .flexShrink(0)
          Text(tr(entry.heldReasonKey))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .layoutWeight(1)
        }
        .width('100%')
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusControl)
        .alignItems(VerticalAlign.Top)
        .id('notifications.row.held_reason.' + entry.id)
      }

      // Delivery / Fallback / Routine status badges
      if (entry.deliveryBadge || entry.fallbackBadge || entry.runStatus) {
        Column({ space: Tokens.spaceXs }) {
          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceSm), cross: LengthMetrics.vp(Tokens.spaceXs) }
          }) {
            if (entry.runStatus) {
              PersonaStatusPill({
                tone: this.runStatusTone(entry.runStatus),
                label: this.runStatusLabel(entry.runStatus),
                showDot: true
              })
            }
            if (entry.deliveryBadge) {
              PersonaStatusPill({
                tone: this.deliveryTone(entry.deliveryBadge),
                label: tr(entry.deliveryBadge.labelKey),
                showDot: true,
                identity: 'notifications.row.delivery.' + entry.id
              })
            }
            if (entry.fallbackBadge) {
              PersonaStatusPill({
                tone: this.fallbackTone(entry.fallbackBadge),
                label: this.fallbackLabel(entry.fallbackBadge),
                showDot: true,
                identity: 'notifications.row.fallback.' + entry.id
              })
            }
          }
          .width('100%')

          if (entry.deliveryBadge && entry.deliveryBadge.detail) {
            Text(entry.deliveryBadge.detail)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(entry.deliveryBadge.tone === 'danger' ? Colors.danger : Colors.secondary)
              .maxLines(3)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
              .id('notifications.row.delivery_detail.' + entry.id)
          }

          if (entry.fallbackBadge && entry.fallbackBadge.detail) {
            Text(entry.fallbackBadge.detail)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(entry.fallbackBadge.tone === 'danger' ? Colors.danger : Colors.secondary)
              .maxLines(3)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
              .id('notifications.row.fallback_detail.' + entry.id)
          }
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
      }

      // Action bar: Open Destination + End Recording (if meeting reminder) + Mark Handled / Reopen
      if (entry.destination || entry.canAck || this.isRecordingActiveForEntry(entry)) {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          if (this.isRecordingActiveForEntry(entry)) {
            Button({ type: ButtonType.Capsule }) {
              Row({ space: Tokens.spaceXs }) {
                if (this.activeRecordings.isStopping(entry.recordingId!)) {
                  LoadingProgress().width(14).height(14).color(Colors.danger)
                }
                Text(tr(this.activeRecordings.isStopping(entry.recordingId!) ? 'supervision_meeting_stopping' : 'supervision_meeting_stop'))
                  .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontWeight(600)
                  .fontColor(Colors.danger)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
              .constraintSize({ minHeight: Tokens.controlBar })
              .alignItems(VerticalAlign.Center)
            }
            .padding(0)
            .backgroundColor(Colors.dangerWash)
            .enabled(!this.activeRecordings.isStopping(entry.recordingId!))
            .onClick(() => {
              this.stopRecordingForEntry(entry);
            })
            .id('notifications.row.stop_recording.' + entry.id)
          }
          if (entry.destination) {
            Button({ type: ButtonType.Capsule }) {
              Row({ space: Tokens.spaceXs }) {
                Text(this.openDestinationLabel(entry.destination))
                  .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontWeight(600)
                  .fontColor(Colors.link)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                SymbolGlyph(Symbols.expand)
                  .fontSize('12vp')
                  .fontColor([Colors.link])
                  .accessibilityLevel('no')
              }
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
              .constraintSize({ minHeight: Tokens.controlBar })
              .alignItems(VerticalAlign.Center)
            }
            .padding(0)
            .backgroundColor(Colors.selection)
            .onClick(() => {
              if (entry.destination) this.openDestination(entry.destination);
            })
            .id('notifications.row.source.' + entry.id)
          }

          if (entry.canAck) {
            Button({ type: ButtonType.Capsule }) {
              Row({ space: Tokens.spaceXs }) {
                if (this.store.isBusy(entry.id)) {
                  LoadingProgress().width(14).height(14).color(Colors.secondary)
                }
                Text(tr(entry.isHandled ? 'notif_mark_unhandled' : 'notif_mark_handled'))
                  .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(entry.isHandled ? Colors.secondary : Colors.ink)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
              .constraintSize({ minHeight: Tokens.controlBar })
              .alignItems(VerticalAlign.Center)
            }
            .padding(0)
            .backgroundColor(Colors.control)
            .enabled(!this.store.isBusy(entry.id))
            .onClick(() => {
              Haptics.tap();
              void this.store.toggleAck(this.model, entry.id, !entry.isHandled);
            })
            .id('notifications.row.ack.' + entry.id)
          }
        }
        .width('100%')
        .padding({ top: Tokens.spaceXxs })
      }
    }
    .width('100%')
    .padding(Tokens.spaceL)
    .backgroundColor(this.pressedId === entry.id ? Colors.pressOverlay : this.focusedEntryId === entry.id ? Colors.selection : Colors.sheetCard)
    .borderRadius(PhoneStyle.cardRadius)
    .border({
      width: this.focusedEntryId === entry.id ? 1.5 : PhoneStyle.surfaceEdgeWidth(0.5),
      color: this.focusedEntryId === entry.id ? Colors.link : this.cardRim(),
      radius: PhoneStyle.cardRadius
    })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText(this.cardAccessibleText(entry))
    .onTouch((event: TouchEvent) => {
      if (event.type === TouchType.Down && entry.destination) this.pressedId = entry.id;
      else if (event.type === TouchType.Up || event.type === TouchType.Cancel) {
        if (this.pressedId === entry.id) this.pressedId = '';
      }
    })
    .onClick(() => {
      if (entry.destination) this.openDestination(entry.destination);
    })
    .id('notifications.row.' + entry.id)
  }

  private emptyTitleKey(): string {
    if (this.store.state === 'unsupported') return 'notif_unsupported_title';
    if (this.store.state === 'failed') return 'notif_load_failed';
    if (this.filter === 'unhandled') return 'notif_empty_unhandled_title';
    if (this.filter === 'handled') return 'notif_empty_handled_title';
    return 'notif_empty_all_title';
  }

  private emptyBodyKey(): string {
    if (this.store.state === 'unsupported') return 'notif_unsupported_body';
    if (this.store.state === 'failed') return 'notif_load_failed_hint';
    if (this.filter === 'unhandled') return 'notif_empty_unhandled_body';
    if (this.filter === 'handled') return 'notif_empty_handled_body';
    return 'notif_empty_all_body';
  }

  @Builder emptyStateView() {
    Column({ space: Tokens.spaceM }) {
      if (this.store.state === 'idle' || this.store.state === 'loading') {
        LoadingProgress().width(32).height(32).color(Colors.link)
      } else {
        Stack({ alignContent: Alignment.Center }) {
          SymbolGlyph(
            this.store.state === 'failed'
              ? $r('sys.symbol.exclamationmark_triangle')
              : this.filter === 'handled'
                ? $r('sys.symbol.checkmark_circle')
                : $r('sys.symbol.bell')
          )
            .fontSize('26vp')
            .fontColor([this.store.state === 'failed' ? Colors.danger : Colors.secondary])
        }
        .width(56)
        .height(56)
        .borderRadius(Tokens.radiusPanel)
        .backgroundColor(this.store.state === 'failed' ? Colors.dangerWash : Colors.control)

        Text(tr(this.emptyTitleKey()))
          .fontSize(Tokens.typeSize('navTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('navTitle'))
          .maxFontScale(Tokens.typeMaxScale('navTitle'))
          .lineHeight(Tokens.typeLineHeightVp('navTitle', this.env.fontScale, this.env.isCompactSlab))
          .fontWeight(600)
          .fontColor(Colors.ink)
          .textAlign(TextAlign.Center)

        Text(this.store.state === 'failed' && this.store.errorMessage ? this.store.errorMessage : tr(this.emptyBodyKey()))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.secondary)
          .textAlign(TextAlign.Center)
          .constraintSize({ maxWidth: 320 })

        if (this.store.state === 'failed') {
          Button(tr('retry'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: 120, minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
            .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .fontColor(Colors.onAction)
            .backgroundColor(Colors.action)
            .onClick(() => {
              Haptics.tap();
              void this.refreshList();
            })
            .id('notifications.error.retry')
        }
      }
    }
    .width('100%')
    .layoutWeight(1)
    .padding(Tokens.spaceXl)
    .justifyContent(FlexAlign.Center)
    .alignItems(HorizontalAlign.Center)
    .id(
      this.store.state === 'unsupported'
        ? 'notifications.unsupported'
        : this.store.state === 'failed'
          ? 'notifications.error'
          : 'notifications.empty'
    )
  }

  build() {
    Column({ space: 0 }) {
      if (!this.embedded) {
        PersonaSheetHeader({
          title: tr('notif_center_title'),
          subtitle: tr('inbox_history_subtitle'),
          closeIdentity: 'notifications.center.close',
          trailingLabel: this.store.state !== 'unsupported' ? tr('refresh') : '',
          trailingIdentity: 'notifications.center.refresh',
          showDivider: true,
          onClose: () => this.onClose(),
          onTrailing: () => { void this.refreshList(); }
        })
      }

      this.filterBar()

      Row({ space: Tokens.spaceS }) {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.spaceS }) {
            SymbolGlyph(Symbols.calendar)
              .fontSize('16vp')
              .fontColor([Colors.link])
            Text(tr('weekly_review_title'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .layoutWeight(1)
              .textAlign(TextAlign.Start)
            SymbolGlyph(Symbols.expand)
              .fontSize('14vp')
              .fontColor([Colors.secondary])
          }
          .width('100%')
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
        }
        .buttonStyle(ButtonStyleMode.TEXTUAL)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: this.cardRim(), radius: PhoneStyle.cardRadius })
        .constraintSize({ minHeight: Tokens.touch })
        .width('100%')
        .onClick(() => {
          Haptics.tap();
          this.onOpenWeeklyReview('');
        })
        .id('notifications.weekly_review')
      }
      .width('100%')
      .padding({ left: Tokens.spaceL, right: Tokens.spaceL, bottom: Tokens.spaceS })

      if (this.store.errorMessage && this.filteredEntries().length > 0) {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          Text(this.store.errorMessage)
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.danger)
            .flexGrow(1)
            .flexShrink(1)
          Button(tr('retry'), { type: ButtonType.Normal })
            .buttonStyle(ButtonStyleMode.TEXTUAL)
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .fontColor(Colors.link)
            .onClick(() => {
              Haptics.tap();
              void this.refreshList();
            })
            .id('notifications.retry')
        }
        .width('calc(100% - 32vp)')
        .padding(Tokens.spaceM)
        .margin({ bottom: Tokens.spaceS })
        .backgroundColor(Colors.dangerWash)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: Colors.danger, radius: PhoneStyle.cardRadius })
      }

      if (this.filteredEntries().length === 0) {
        this.emptyStateView()
      } else {
        Refresh({ refreshing: $$this.refreshing }) {
          List({ space: Tokens.spaceM, scroller: this.listScroller }) {
            ForEach(this.filteredEntries(), (entry: AssistantNotificationEntry) => {
              ListItem() {
                this.notificationCard(entry)
              }
              .swipeAction(entry.canAck ? {
                end: () => this.swipeAckAction(entry)
              } : undefined)
            }, (entry: AssistantNotificationEntry) => this.entryRenderKey(entry))
          }
          .cachedCount(5)
          .width('100%')
          .height('100%')
          .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceXs, bottom: Tokens.spaceXl })
          .scrollBar(BarState.Off)
          .edgeEffect(EdgeEffect.Spring, { alwaysEnabled: true })
        }
        .layoutWeight(1)
        .onRefreshing(() => {
          void this.refreshList();
        })
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(this.embedded ? Colors.grouped : Colors.sheetBackground)
    .id(this.embedded ? 'inbox.history.panel' : 'notifications.center.sheet')
  }
}
