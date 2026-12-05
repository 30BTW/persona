import { LengthMetrics } from '@kit.ArkUI';
import {
  buildTodosV2AttentionPatchPayload,
  isValidTodosV2QuietHours,
  LAB_ID_TASKS_KERNEL,
  LAB_ID_TIMELINE_HIGHLIGHTS,
  LAB_ID_TODOS_V2,
  TODOS_V2_AUTO_SEEN_OPTIONS,
  TODOS_V2_CAN_WAIT_SLA_OPTIONS,
  TODOS_V2_DIGEST_WINDOW_OPTIONS,
  TODOS_V2_PENDING_REVIEW_SLA_OPTIONS,
  TodosV2AutoSeen
} from '../core/LabsSettings';
import { LAB_ID_INTEGRATIONS_V2 } from '../core/IntegrationsV2';
import { Colors } from '../design/Colors';
import { PersonaSectionLabel } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct LabsSettingsPage {
  @Require @Param model: ClientModel;
  @Param active: boolean = true;

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private loading: boolean = false;
  @Local private loadError: string = '';
  @Local private quietHoursDraft: string = '';
  @Local private quietHoursDirty: boolean = false;
  @Local private quietHoursError: string = '';

  private mounted: boolean = false;
  private loadSeq: number = 0;

  aboutToAppear(): void {
    this.mounted = true;
    this.syncQuietHoursFromModel();
    this.loadAndMarkSeen();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.loadSeq++;
  }

  @Monitor('active', 'model.connected', 'model.profile')
  onScopeChanged(): void {
    if (!this.mounted || !this.active) return;
    this.quietHoursDirty = false;
    this.syncQuietHoursFromModel();
    this.loadAndMarkSeen();
  }

  @Monitor('model.assistantSettingsRevision')
  onAssistantSettingsUpdated(): void {
    if (!this.mounted || !this.active) return;
    if (!this.quietHoursDirty) this.syncQuietHoursFromModel();
  }

  private syncQuietHoursFromModel(): void {
    this.quietHoursDraft = this.model.todosV2Prefs.todos_v2_quiet_hours;
    this.quietHoursError = '';
  }

  private loadAndMarkSeen(): void {
    if (!this.model.connected && !this.model.demo) {
      this.loadError = tr('offline');
      this.loading = false;
      return;
    }
    const owner = this.model;
    const seq = ++this.loadSeq;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    this.loading = true;
    this.loadError = '';
    owner.refreshAssistantSettings().then(() => {
      if (!this.mounted || seq !== this.loadSeq || owner !== this.model || !owner.owns(generation, scope)) return;
      this.loading = false;
      this.loadError = '';
      if (!this.quietHoursDirty) this.syncQuietHoursFromModel();
      const seenToMark: string[] = [];
      if (owner.todosV2Supported) seenToMark.push(LAB_ID_TODOS_V2);
      if (owner.tasksKernelSupported) seenToMark.push(LAB_ID_TASKS_KERNEL);
      if (owner.integrationsV2Supported) seenToMark.push(LAB_ID_INTEGRATIONS_V2);
      if (owner.timelineHighlightsSupported) seenToMark.push(LAB_ID_TIMELINE_HIGHLIGHTS);
      if (seenToMark.length > 0) {
        owner.markLabsSeen(seenToMark).catch(() => undefined);
      }
    }).catch(() => {
      if (!this.mounted || seq !== this.loadSeq || owner !== this.model || !owner.owns(generation, scope)) return;
      this.loading = false;
      this.loadError = tr('failed');
    });
  }

  private async toggleTodosV2(nextValue: boolean): Promise<void> {
    if (!this.model.todosV2Supported || this.model.todosV2Saving || nextValue === this.model.todosV2) return;
    Haptics.tap();
    const ok = await this.model.setTodosV2(nextValue);
    if (!this.mounted) return;
    if (ok) {
      toastCenter.success(tr('labs_todos_v2_saved'));
    } else if (!this.model.todosV2Conflict) {
      toastCenter.error(trError(this.model.todosV2Error || 'failed'));
    }
  }

  private async toggleIntegrationsV2(nextValue: boolean): Promise<void> {
    if (!this.model.integrationsV2Supported || this.model.integrationsV2Saving || nextValue === this.model.integrationsV2) return;
    Haptics.tap();
    const ok = await this.model.setIntegrationsV2(nextValue);
    if (!this.mounted) return;
    if (ok) {
      toastCenter.success(tr('labs_integrations_v2_saved'));
    } else if (!this.model.integrationsV2Conflict) {
      toastCenter.error(trError(this.model.integrationsV2Error || 'failed'));
    }
  }

  private async toggleTimelineHighlights(nextValue: boolean): Promise<void> {
    if (!this.model.timelineHighlightsSupported || this.model.timelineHighlightsSaving || nextValue === this.model.timelineHighlights) return;
    Haptics.tap();
    const ok = await this.model.setTimelineHighlights(nextValue);
    if (!this.mounted) return;
    if (ok) {
      toastCenter.success(tr('labs_timeline_highlights_saved'));
    } else if (!this.model.timelineHighlightsConflict) {
      toastCenter.error(trError(this.model.timelineHighlightsError || 'failed'));
    }
  }

  private async toggleTasksKernel(nextValue: boolean): Promise<void> {
    if (!this.model.tasksKernelSupported || this.model.tasksKernelSaving || nextValue === this.model.tasksKernel) return;
    Haptics.tap();
    const ok = await this.model.setTasksKernel(nextValue);
    if (!this.mounted) return;
    if (ok) {
      toastCenter.success(tr('labs_tasks_kernel_saved'));
    } else if (!this.model.tasksKernelConflict) {
      toastCenter.error(trError(this.model.tasksKernelError || 'failed'));
    }
  }

  private async applyAttentionPatch(patch: Record<string, Object>): Promise<void> {
    if (!this.model.todosV2Supported || !this.model.todosV2 || this.model.todosV2Saving) return;
    Haptics.selection();
    const ok = await this.model.saveTodosV2AttentionPrefs(patch);
    if (!this.mounted) return;
    if (ok) {
      toastCenter.success(tr('labs_todos_v2_saved'));
    } else if (!this.model.todosV2Conflict) {
      toastCenter.error(trError(this.model.todosV2Error || 'failed'));
    }
  }

  private async saveQuietHours(clear: boolean = false): Promise<void> {
    const candidate = clear ? '' : this.quietHoursDraft.trim();
    if (!isValidTodosV2QuietHours(candidate)) {
      this.quietHoursError = tr('labs_todos_v2_quiet_hours_invalid');
      return;
    }
    this.quietHoursError = '';
    const patch = buildTodosV2AttentionPatchPayload({ todos_v2_quiet_hours: candidate });
    await this.applyAttentionPatch(patch);
    if (this.mounted) {
      this.quietHoursDraft = this.model.todosV2Prefs.todos_v2_quiet_hours;
      this.quietHoursDirty = false;
    }
  }

  private autoSeenLabel(mode: string): string {
    return tr('labs_todos_v2_auto_seen_' + mode);
  }

  private pendingReviewLabel(hours: number): string {
    return hours === 0
      ? tr('labs_todos_v2_pending_review_sla_off')
      : tr('labs_todos_v2_hours').replace('{hours}', String(hours));
  }

  private canWaitLabel(hours: number): string {
    return hours === 0
      ? tr('labs_todos_v2_can_wait_sla_off')
      : tr('labs_todos_v2_hours').replace('{hours}', String(hours));
  }

  private digestLabel(minutes: number): string {
    return minutes === 0
      ? tr('labs_todos_v2_digest_window_off')
      : tr('labs_todos_v2_minutes').replace('{minutes}', String(minutes));
  }

  @Builder detailLine(label: string, value: string) {
    Column({ space: Tokens.spaceXxs }) {
      Text(label)
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontWeight(600)
        .fontColor(Colors.ink)
      Text(value)
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
        .fontColor(Colors.secondary)
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
  }

  @Builder pickerMenu(kind: string) {
    Menu() {
      if (kind === 'auto_seen') {
        ForEach(TODOS_V2_AUTO_SEEN_OPTIONS.slice(), (mode: string) => {
          MenuItem({ content: this.autoSeenLabel(mode) })
            .selected(this.model.todosV2Prefs.todos_v2_auto_seen === mode)
            .selectIcon(true)
            .onClick(() => {
              void this.applyAttentionPatch(buildTodosV2AttentionPatchPayload({ todos_v2_auto_seen: mode as TodosV2AutoSeen }));
            })
            .id('settings.labs.auto_seen.' + mode)
        }, (mode: string) => mode)
      } else if (kind === 'pending_review') {
        ForEach(TODOS_V2_PENDING_REVIEW_SLA_OPTIONS.slice(), (hours: number) => {
          MenuItem({ content: this.pendingReviewLabel(hours) })
            .selected(this.model.todosV2Prefs.todos_v2_pending_review_sla_hours === hours)
            .selectIcon(true)
            .onClick(() => {
              void this.applyAttentionPatch(buildTodosV2AttentionPatchPayload({ todos_v2_pending_review_sla_hours: hours }));
            })
            .id('settings.labs.pending_review_sla.' + String(hours))
        }, (hours: number) => String(hours))
      } else if (kind === 'wait_sla') {
        ForEach(TODOS_V2_CAN_WAIT_SLA_OPTIONS.slice(), (hours: number) => {
          MenuItem({ content: this.canWaitLabel(hours) })
            .selected(this.model.todosV2Prefs.todos_v2_can_wait_sla_hours === hours)
            .selectIcon(true)
            .onClick(() => {
              void this.applyAttentionPatch(buildTodosV2AttentionPatchPayload({ todos_v2_can_wait_sla_hours: hours }));
            })
            .id('settings.labs.can_wait_sla.' + String(hours))
        }, (hours: number) => String(hours))
      } else {
        ForEach(TODOS_V2_DIGEST_WINDOW_OPTIONS.slice(), (minutes: number) => {
          MenuItem({ content: this.digestLabel(minutes) })
            .selected(this.model.todosV2Prefs.todos_v2_digest_window_minutes === minutes)
            .selectIcon(true)
            .onClick(() => {
              void this.applyAttentionPatch(buildTodosV2AttentionPatchPayload({ todos_v2_digest_window_minutes: minutes }));
            })
            .id('settings.labs.digest_window.' + String(minutes))
        }, (minutes: number) => String(minutes))
      }
    }
  }

  @Builder pickerRow(title: string, hint: string, valueText: string, identity: string, kind: string) {
    Column({ space: Tokens.spaceXs }) {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.spaceS }) {
          Column({ space: Tokens.spaceXxs }) {
            Text(title)
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
              .textAlign(TextAlign.Start)
            Text(hint)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .textAlign(TextAlign.Start)
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          Row({ space: Tokens.spaceXs }) {
            Text(valueText)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.link)
              .maxLines(1)
            SymbolGlyph(Symbols.down).fontSize('12vp').fontColor([Colors.secondary]).accessibilityLevel('no')
          }
          .flexShrink(0)
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
      }
      .width('100%')
      .padding(0)
      .backgroundColor(Color.Transparent)
      .enabled(this.model.todosV2Supported && this.model.todosV2 && !this.model.todosV2Saving)
      .bindMenu(this.pickerMenu(kind))
      .id(identity)
    }
    .width('100%')
  }

  build() {
    List({ space: Tokens.spaceL }) {
      ListItem() {
        Text(tr('labs_intro'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.secondary)
          .width('100%')
          .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
      }

      if (this.model.todosV2Conflict || this.model.integrationsV2Conflict ||
        this.model.timelineHighlightsConflict || this.model.tasksKernelConflict) {
        ListItem() {
          Column({ space: Tokens.spaceS }) {
            Row({ space: Tokens.spaceS }) {
              SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
                .fontSize('18vp')
                .fontColor([$r('app.color.persona_dock_warning')])
                .accessibilityLevel('no')
              Text(tr('labs_conflict_notice'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
                .layoutWeight(1)
            }
            .width('100%')
            .alignItems(VerticalAlign.Top)

            Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
              Button(tr('labs_reload'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.action)
                .fontColor(Colors.onAction)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => {
                  Haptics.tap();
                  this.model.clearTodosV2Conflict();
                  this.model.clearIntegrationsV2Conflict();
                  this.model.clearTimelineHighlightsConflict();
                  this.model.clearTasksKernelConflict();
                  this.loadAndMarkSeen();
                })
                .id('settings.labs.conflict.reload')

              Button(tr('close'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.control)
                .fontColor(Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => {
                  Haptics.selection();
                  this.model.clearTodosV2Conflict();
                  this.model.clearIntegrationsV2Conflict();
                  this.model.clearTimelineHighlightsConflict();
                  this.model.clearTasksKernelConflict();
                })
                .id('settings.labs.conflict.dismiss')
            }
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor($r('app.color.todo_review_caution_fill'))
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .id('settings.labs.conflict')
        }
      }

      if ((this.model.todosV2Error && !this.model.todosV2Conflict) ||
        (this.model.timelineHighlightsError && !this.model.timelineHighlightsConflict) ||
        (this.model.tasksKernelError && !this.model.tasksKernelConflict)) {
        ListItem() {
          Row({ space: Tokens.spaceS }) {
            SymbolGlyph($r('sys.symbol.exclamationmark_circle_fill'))
              .fontSize('18vp')
              .fontColor([Colors.danger])
              .accessibilityLevel('no')
            Text(trError(
              (!this.model.todosV2Conflict && this.model.todosV2Error) ||
              (!this.model.timelineHighlightsConflict && this.model.timelineHighlightsError) ||
              this.model.tasksKernelError
            ))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger)
              .layoutWeight(1)
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .id('settings.labs.error')
        }
      }

      if (this.loadError && !this.model.todosV2Supported) {
        ListItem() {
          Row({ space: Tokens.spaceS }) {
            Text(this.loadError)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger)
              .layoutWeight(1)
            Button(tr('retry'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .fontColor(Colors.link)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .onClick(() => {
                Haptics.tap();
                this.loadAndMarkSeen();
              })
              .id('settings.labs.retry')
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }
      }

      ListItem() {
        Column({ space: 0 }) {
          PersonaSectionLabel({ text: tr('labs_work_area') })
          Column({ space: 0 }) {
            Row({ space: Tokens.spaceM }) {
              Column({ space: Tokens.spaceXxs }) {
                Row({ space: Tokens.spaceS }) {
                  Text(tr('labs_todos_v2_title'))
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontWeight(600)
                    .fontColor(Colors.ink)
                  if (this.model.labsSeen !== null && !this.model.labsSeen.includes(LAB_ID_TODOS_V2)) {
                    Text(tr('labs_new_badge'))
                      .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('badge'))
                      .maxFontScale(Tokens.typeMaxScale('badge'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ai)
                      .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 2, bottom: 2 })
                      .backgroundColor(Colors.aiWash)
                      .borderRadius(Tokens.radiusCapsule)
                  }
                }
                Text(tr('labs_todos_v2_hint'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)

              if (this.loading && !this.model.todosV2Supported) {
                LoadingProgress().width(24).height(24)
              } else {
                Toggle({ type: ToggleType.Switch, isOn: this.model.todosV2 })
                  .selectedColor(Colors.positive)
                  .enabled(this.model.todosV2Supported && !this.model.todosV2Saving)
                  .accessibilityText(tr('labs_todos_v2_title'))
                  .onChange((isOn: boolean) => {
                    void this.toggleTodosV2(isOn);
                  })
                  .id('settings.labs.todos_v2')
              }
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding(Tokens.spaceL)

            if (!this.model.todosV2Supported && !this.loading) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              Row({ space: Tokens.spaceS }) {
                SymbolGlyph($r('sys.symbol.info_circle'))
                  .fontSize('15vp')
                  .fontColor([Colors.secondary])
                  .accessibilityLevel('no')
                Text(tr('labs_todos_v2_unsupported'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .layoutWeight(1)
              }
              .width('100%')
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
              .id('settings.labs.todos_v2.unsupported')
            }

            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
            Column({ space: Tokens.spaceS }) {
              this.detailLine(tr('labs_scope_label'), tr('labs_todos_v2_scope'))
              this.detailLine(tr('labs_activation_label'), tr('labs_todos_v2_activation'))
              this.detailLine(tr('labs_rollback_label'), tr('labs_todos_v2_rollback'))
            }
            .width('100%')
            .padding(Tokens.spaceL)
          }
          .width('100%')
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }
        .width('100%')
      }

      if (this.model.todosV2Supported && this.model.todosV2) {
        ListItem() {
          Column({ space: 0 }) {
            PersonaSectionLabel({ text: tr('labs_todos_v2_prefs_title') })
            Column({ space: 0 }) {
              this.pickerRow(
                tr('labs_todos_v2_auto_seen_label'),
                tr('labs_todos_v2_auto_seen_hint'),
                this.autoSeenLabel(this.model.todosV2Prefs.todos_v2_auto_seen),
                'settings.labs.auto_seen',
                'auto_seen'
              )
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              this.pickerRow(
                tr('labs_todos_v2_pending_review_sla_label'),
                tr('labs_todos_v2_pending_review_sla_hint'),
                this.pendingReviewLabel(this.model.todosV2Prefs.todos_v2_pending_review_sla_hours),
                'settings.labs.pending_review_sla',
                'pending_review'
              )
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              this.pickerRow(
                tr('labs_todos_v2_can_wait_sla_label'),
                tr('labs_todos_v2_can_wait_sla_hint'),
                this.canWaitLabel(this.model.todosV2Prefs.todos_v2_can_wait_sla_hours),
                'settings.labs.can_wait_sla',
                'wait_sla'
              )
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              this.pickerRow(
                tr('labs_todos_v2_digest_window_label'),
                tr('labs_todos_v2_digest_window_hint'),
                this.digestLabel(this.model.todosV2Prefs.todos_v2_digest_window_minutes),
                'settings.labs.digest_window',
                'digest'
              )
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              Row({ space: Tokens.spaceM }) {
                Column({ space: Tokens.spaceXxs }) {
                  Text(tr('labs_todos_v2_fold_children_label'))
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontColor(Colors.ink)
                  Text(tr('labs_todos_v2_fold_children_hint'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                }
                .layoutWeight(1)
                .alignItems(HorizontalAlign.Start)

                Toggle({ type: ToggleType.Switch, isOn: this.model.todosV2Prefs.todos_v2_fold_children })
                  .selectedColor(Colors.positive)
                  .enabled(!this.model.todosV2Saving)
                  .accessibilityText(tr('labs_todos_v2_fold_children_label'))
                  .onChange((isOn: boolean) => {
                    if (isOn !== this.model.todosV2Prefs.todos_v2_fold_children) {
                      void this.applyAttentionPatch(buildTodosV2AttentionPatchPayload({ todos_v2_fold_children: isOn }));
                    }
                  })
                  .id('settings.labs.fold_children')
              }
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding(Tokens.spaceL)

              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              Column({ space: Tokens.spaceS }) {
                Text(tr('labs_todos_v2_quiet_hours_label'))
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                Text(tr('labs_todos_v2_quiet_hours_hint'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
                  TextInput({
                    text: this.quietHoursDraft,
                    placeholder: tr('labs_todos_v2_quiet_hours_placeholder')
                  })
                    .constraintSize({ minWidth: 132, minHeight: Tokens.controlBar })
                    .flexGrow(1)
                    .flexShrink(1)
                    .backgroundColor(Colors.control)
                    .borderRadius(Tokens.radiusControl)
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontColor(Colors.ink)
                    .onChange((value: string) => {
                      this.quietHoursDraft = value;
                      this.quietHoursDirty = true;
                      this.quietHoursError = '';
                    })
                    .id('settings.labs.quiet_hours.input')

                  Button(tr('save'), { type: ButtonType.Capsule })
                    .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .backgroundColor(Colors.action)
                    .fontColor(Colors.onAction)
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .enabled(!this.model.todosV2Saving)
                    .onClick(() => {
                      void this.saveQuietHours(false);
                    })
                    .id('settings.labs.quiet_hours.save')

                  if (this.model.todosV2Prefs.todos_v2_quiet_hours || this.quietHoursDraft) {
                    Button(tr('clear'), { type: ButtonType.Capsule })
                      .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
                      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.ink)
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .enabled(!this.model.todosV2Saving)
                      .onClick(() => {
                        void this.saveQuietHours(true);
                      })
                      .id('settings.labs.quiet_hours.clear')
                  }
                }
                .width('100%')

                if (this.quietHoursError) {
                  Text(this.quietHoursError)
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.danger)
                    .id('settings.labs.quiet_hours.error')
                }
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceL)
            }
            .width('100%')
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
          }
          .width('100%')
        }
      }

      ListItem() {
        Column({ space: 0 }) {
          PersonaSectionLabel({ text: tr('integrations_v2_title') })
          Column({ space: 0 }) {
            Row({ space: Tokens.spaceM }) {
              Column({ space: Tokens.spaceXxs }) {
                Row({ space: Tokens.spaceS }) {
                  Text(tr('labs_integrations_v2_title'))
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontWeight(600)
                    .fontColor(Colors.ink)
                  if (this.model.integrationsV2Supported && this.model.labsSeen !== null && !this.model.labsSeen.includes(LAB_ID_INTEGRATIONS_V2)) {
                    Text(tr('labs_new_badge'))
                      .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('badge'))
                      .maxFontScale(Tokens.typeMaxScale('badge'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ai)
                      .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 2, bottom: 2 })
                      .backgroundColor(Colors.aiWash)
                      .borderRadius(Tokens.radiusCapsule)
                  }
                }
                Text(tr('labs_integrations_v2_hint'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)

              if (this.loading && !this.model.integrationsV2Supported) {
                LoadingProgress().width(24).height(24)
              } else {
                Toggle({ type: ToggleType.Switch, isOn: this.model.integrationsV2 })
                  .selectedColor(Colors.positive)
                  .enabled(this.model.integrationsV2Supported && !this.model.integrationsV2Saving)
                  .accessibilityText(tr('labs_integrations_v2_title'))
                  .onChange((isOn: boolean) => {
                    void this.toggleIntegrationsV2(isOn);
                  })
                  .id('settings.labs.integrations_v2')
              }
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding(Tokens.spaceL)

            if (!this.model.integrationsV2Supported && !this.loading) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              Row({ space: Tokens.spaceS }) {
                SymbolGlyph($r('sys.symbol.info_circle'))
                  .fontSize('15vp')
                  .fontColor([Colors.secondary])
                  .accessibilityLevel('no')
                Text(tr('labs_integrations_v2_unsupported'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .layoutWeight(1)
              }
              .width('100%')
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
              .id('settings.labs.integrations_v2.unsupported')
            }

            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
            Column({ space: Tokens.spaceS }) {
              this.detailLine(tr('labs_scope_label'), tr('labs_integrations_v2_scope'))
              this.detailLine(tr('labs_activation_label'), tr('labs_integrations_v2_activation'))
              this.detailLine(tr('labs_rollback_label'), tr('labs_integrations_v2_rollback'))
            }
            .width('100%')
            .padding(Tokens.spaceL)
          }
          .width('100%')
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }
        .width('100%')
      }

      ListItem() {
        Column({ space: 0 }) {
          PersonaSectionLabel({ text: tr('labs_tasks_kernel_section') })
          Column({ space: 0 }) {
            Row({ space: Tokens.spaceM }) {
              Column({ space: Tokens.spaceXxs }) {
                Flex({
                  wrap: FlexWrap.Wrap,
                  alignItems: ItemAlign.Center,
                  alignContent: FlexAlign.Center,
                  space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
                }) {
                  Text(tr('labs_tasks_kernel_title'))
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontWeight(600)
                    .fontColor(Colors.ink)
                  if (this.model.tasksKernelSupported && this.model.labsSeen !== null && !this.model.labsSeen.includes(LAB_ID_TASKS_KERNEL)) {
                    Text(tr('labs_new_badge'))
                      .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('badge'))
                      .maxFontScale(Tokens.typeMaxScale('badge'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ai)
                      .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 2, bottom: 2 })
                      .backgroundColor(Colors.aiWash)
                      .borderRadius(Tokens.radiusCapsule)
                  }
                  if (!this.model.tasksKernelSupported && !this.loading) {
                    Text(tr('labs_hub_update_needed'))
                      .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('badge'))
                      .maxFontScale(Tokens.typeMaxScale('badge'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.secondary)
                      .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 2, bottom: 2 })
                      .backgroundColor(Colors.control)
                      .borderRadius(Tokens.radiusCapsule)
                      .id('settings.labs.tasks_kernel.badge')
                  }
                }
                .width('100%')
                Text(tr('labs_tasks_kernel_hint'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)

              if (this.loading && !this.model.tasksKernelSupported) {
                LoadingProgress().width(24).height(24)
              } else {
                Toggle({ type: ToggleType.Switch, isOn: this.model.tasksKernel })
                  .selectedColor(Colors.positive)
                  .enabled(this.model.tasksKernelSupported && !this.model.tasksKernelSaving)
                  .accessibilityText(tr('labs_tasks_kernel_title'))
                  .onChange((isOn: boolean) => {
                    void this.toggleTasksKernel(isOn);
                  })
                  .id('settings.labs.tasks_kernel')
              }
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding(Tokens.spaceL)

            if (!this.model.tasksKernelSupported && !this.loading) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              Row({ space: Tokens.spaceS }) {
                SymbolGlyph($r('sys.symbol.info_circle'))
                  .fontSize('15vp')
                  .fontColor([Colors.secondary])
                  .accessibilityLevel('no')
                Text(tr('labs_tasks_kernel_unsupported'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .layoutWeight(1)
              }
              .width('100%')
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
              .id('settings.labs.tasks_kernel.unsupported')
            }

            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
            Column({ space: Tokens.spaceS }) {
              this.detailLine(tr('labs_scope_label'), tr('labs_tasks_kernel_scope'))
              this.detailLine(tr('labs_activation_label'), tr('labs_tasks_kernel_activation'))
              this.detailLine(tr('labs_rollback_label'), tr('labs_tasks_kernel_rollback'))
            }
            .width('100%')
            .padding(Tokens.spaceL)
          }
          .width('100%')
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }
        .width('100%')
      }

      ListItem() {
        Column({ space: 0 }) {
          PersonaSectionLabel({ text: tr('important_turns_title') })
          Column({ space: 0 }) {
            Row({ space: Tokens.spaceM }) {
              Column({ space: Tokens.spaceXxs }) {
                Row({ space: Tokens.spaceS }) {
                  Text(tr('labs_timeline_highlights_title'))
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontWeight(600)
                    .fontColor(Colors.ink)
                  if (this.model.timelineHighlightsSupported && this.model.labsSeen !== null && !this.model.labsSeen.includes(LAB_ID_TIMELINE_HIGHLIGHTS)) {
                    Text(tr('labs_new_badge'))
                      .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('badge'))
                      .maxFontScale(Tokens.typeMaxScale('badge'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ai)
                      .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 2, bottom: 2 })
                      .backgroundColor(Colors.aiWash)
                      .borderRadius(Tokens.radiusCapsule)
                  }
                }
                Text(tr('labs_timeline_highlights_hint'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)

              if (this.loading && !this.model.timelineHighlightsSupported) {
                LoadingProgress().width(24).height(24)
              } else {
                Toggle({ type: ToggleType.Switch, isOn: this.model.timelineHighlights })
                  .selectedColor(Colors.positive)
                  .enabled(this.model.timelineHighlightsSupported && !this.model.timelineHighlightsSaving)
                  .accessibilityText(tr('labs_timeline_highlights_title'))
                  .onChange((isOn: boolean) => {
                    void this.toggleTimelineHighlights(isOn);
                  })
                  .id('settings.labs.timeline_highlights')
              }
            }
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding(Tokens.spaceL)

            if (!this.model.timelineHighlightsSupported && !this.loading) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
              Row({ space: Tokens.spaceS }) {
                SymbolGlyph($r('sys.symbol.info_circle'))
                  .fontSize('15vp')
                  .fontColor([Colors.secondary])
                  .accessibilityLevel('no')
                Text(tr('labs_timeline_highlights_unsupported'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .layoutWeight(1)
              }
              .width('100%')
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
              .id('settings.labs.timeline_highlights.unsupported')
            }

            Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
            Column({ space: Tokens.spaceS }) {
              this.detailLine(tr('labs_scope_label'), tr('labs_timeline_highlights_scope'))
              this.detailLine(tr('labs_activation_label'), tr('labs_timeline_highlights_activation'))
              this.detailLine(tr('labs_rollback_label'), tr('labs_timeline_highlights_rollback'))
            }
            .width('100%')
            .padding(Tokens.spaceL)
          }
          .width('100%')
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }
        .width('100%')
      }
    }
    .cachedCount(5)
    .width('100%')
    .height('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.spaceXl })
    .backgroundColor(Colors.grouped)
    .id('settings-labs-list')
  }
}
