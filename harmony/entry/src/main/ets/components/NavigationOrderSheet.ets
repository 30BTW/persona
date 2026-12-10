/**
 * Navigation Order, Visibility & Start Page Editor (`GET`/`PUT /api/v1/navigation`)
 * aligned with `web/src/views/settings/SidebarPages.tsx` and Android `SidebarNavigation.kt`.
 */

import { LengthMetrics } from '@kit.ArkUI';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import type {
  NavigationPatchOptions,
  NavigationSyncStatus,
  SidebarPagesConfig
} from '../core/SidebarNavigation';
import {
  DEFAULT_HARMONY_SIDEBAR_KEYS,
  canonicalSidebarPageKey,
  hasSidebarPagesChoices,
  normalizeNavigationOrderList,
  orderNavigationKeys,
  preserveReorderedNavigationKeys
} from '../core/SidebarNavigation';
import { ClientModel } from '../models/ClientModel';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct NavigationOrderSheet {
  @Require @Param model: ClientModel;
  @Event onClose: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;

  private currentPages(): SidebarPagesConfig {
    return this.model.sidebarPagesConfig();
  }

  private editableKeys(): string[] {
    const pages = this.currentPages();
    const defaults = DEFAULT_HARMONY_SIDEBAR_KEYS.slice();
    return orderNavigationKeys(defaults, normalizeNavigationOrderList(pages.order));
  }

  private isHidden(key: string): boolean {
    const canon = canonicalSidebarPageKey(key);
    if (!canon || canon === 'settings') return false;
    return this.currentPages().hidden.some((item: string) => canonicalSidebarPageKey(item) === canon);
  }

  private pageTitle(key: string): string {
    if (!key) return tr('main_chat');
    if (key.startsWith('p:')) {
      const rest = key.slice(2);
      const slash = rest.indexOf('/');
      return slash > 0 && slash < rest.length - 1 ? rest.slice(slash + 1) : rest;
    }
    const k = canonicalSidebarPageKey(key);
    if (k === 'persona') return tr('main_chat');
    if (k === 'home') return tr('overview');
    if (k === 'todos') return tr('todos');
    if (k === 'health') return tr('phone_drawer_health');
    if (k === 'routines') return tr('phone_drawer_schedules');
    if (k === 'kb') return tr('knowledge');
    if (k === 'machines') return tr('resources');
    if (k === 'notifications') return tr('notif_center_title');
    if (k === 'recordings') return tr('knowledge_kind_meetings');
    return tr(k);
  }

  private syncBadgeText(status: NavigationSyncStatus): string {
    if (status === 'synced') return tr('navigation_sync_synced');
    if (status === 'localOnly') return tr('navigation_sync_local_only');
    if (status === 'readOnly') return tr('navigation_sync_read_only');
    if (status === 'error') return tr('navigation_sync_error');
    return tr('loading');
  }

  private syncBadgeColor(status: NavigationSyncStatus): ResourceColor {
    if (status === 'synced') return Colors.positive;
    if (status === 'readOnly' || status === 'error') return Colors.danger;
    return Colors.secondary;
  }

  private movePage(key: string, delta: -1 | 1): void {
    const canon = canonicalSidebarPageKey(key);
    const keys = this.editableKeys();
    const index = keys.indexOf(canon);
    const nextIndex = index + delta;
    if (index < 0 || nextIndex < 0 || nextIndex >= keys.length) return;
    const reordered = keys.slice();
    const temp = reordered[index];
    reordered[index] = reordered[nextIndex];
    reordered[nextIndex] = temp;
    Haptics.selection();
    const prev = this.currentPages();
    const updated: SidebarPagesConfig = {
      order: preserveReorderedNavigationKeys(normalizeNavigationOrderList(prev.order), reordered),
      shown: normalizeNavigationOrderList(prev.shown),
      hidden: normalizeNavigationOrderList(prev.hidden),
      more: prev.more,
      groups: prev.groups,
      assign: prev.assign,
      removed: prev.removed,
      otherFields: prev.otherFields
    };
    const patch: NavigationPatchOptions = { pages: updated };
    void this.model.saveNavigationPatch(patch);
  }

  private toggleVisibility(key: string, show: boolean): void {
    const canon = canonicalSidebarPageKey(key);
    if (!canon || canon === 'settings') return;
    Haptics.selection();
    const prev = this.currentPages();
    const shown = normalizeNavigationOrderList(prev.shown).filter((item: string) => item !== canon);
    const hidden = normalizeNavigationOrderList(prev.hidden).filter((item: string) => item !== canon);
    if (show) shown.push(canon);
    else hidden.push(canon);
    const baseOrder = this.editableKeys();
    const normalizedExisting = normalizeNavigationOrderList(prev.order);
    const updated: SidebarPagesConfig = {
      order: normalizedExisting.length ? preserveReorderedNavigationKeys(normalizedExisting, baseOrder) : baseOrder,
      shown: shown,
      hidden: hidden,
      more: prev.more,
      groups: prev.groups,
      assign: prev.assign,
      removed: prev.removed,
      otherFields: prev.otherFields
    };
    const patch: NavigationPatchOptions = { pages: updated };
    void this.model.saveNavigationPatch(patch);
  }

  private selectStartPage(key: string): void {
    const nextStart = !key || key === 'persona' ? '' : canonicalSidebarPageKey(key);
    if (nextStart === this.model.startPageKey) return;
    Haptics.selection();
    const patch: NavigationPatchOptions = { start: nextStart };
    void this.model.saveNavigationPatch(patch);
  }

  private resetLayout(): void {
    Haptics.tap();
    const patch: NavigationPatchOptions = { resetPages: true };
    void this.model.saveNavigationPatch(patch);
  }

  private startPageOptions(): string[] {
    const pages = this.currentPages();
    const keys = this.editableKeys();
    const out: string[] = [''];
    if (!this.isHidden('home')) {
      out.push('home');
    }
    for (const k of keys) {
      if (k !== 'home' && k !== 'settings' && !this.isHidden(k)) out.push(k);
    }
    for (const pKey of pages.order.concat(pages.shown)) {
      if (pKey.startsWith('p:') && !this.isHidden(pKey) && !out.includes(pKey)) {
        out.push(pKey);
      }
    }
    const curStart = this.model.startPageKey ? canonicalSidebarPageKey(this.model.startPageKey) : '';
    if (curStart && curStart !== 'persona' && !out.includes(curStart)) {
      out.push(curStart);
    }
    return out;
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('navigation_order_title'),
        closeIdentity: 'navigation.order.close',
        showDivider: true,
        onClose: () => this.onClose()
      })

      Scroll() {
        Column({ space: Tokens.spaceM }) {
          Row({ space: Tokens.spaceS }) {
            Text(this.syncBadgeText(this.model.navigationSyncStatus))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(this.syncBadgeColor(this.model.navigationSyncStatus))
              .padding({ left: 10, right: 10, top: 4, bottom: 4 })
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusCapsule)
              .id('navigation.sync.status')

            if (this.model.navigationSaving) {
              LoadingProgress().width(16).height(16).color(Colors.link)
            }
            Blank().layoutWeight(1)
            if (hasSidebarPagesChoices(this.currentPages())) {
              Button(tr('navigation_reset'), { buttonStyle: ButtonStyleMode.TEXTUAL })
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.link)
                .constraintSize({ minHeight: Tokens.controlBar })
                .enabled(!this.model.navigationSaving)
                .onClick(() => this.resetLayout())
                .id('navigation.order.reset')
            }
          }
          .width('100%')
          .alignItems(VerticalAlign.Center)

          if (this.model.navigationError) {
            Text(trError(this.model.navigationError))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger)
              .width('100%')
              .padding(10)
              .backgroundColor(Colors.sheetCard)
              .borderRadius(PhoneStyle.cardRadius)
              .id('navigation.order.error')
          }

          PersonaSectionLabel({ text: tr('navigation_start_page_title') })
          Flex({
            wrap: FlexWrap.Wrap,
            justifyContent: FlexAlign.SpaceBetween,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
          }) {
            Text(tr('navigation_start_page_label'))
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
              .flexShrink(1)
            Button({ type: ButtonType.Normal }) {
              Row({ space: 6 }) {
                Text(this.pageTitle(this.model.startPageKey ? canonicalSidebarPageKey(this.model.startPageKey) : ''))
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.link)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                SymbolGlyph(Symbols.down).fontSize('12vp').fontColor([Colors.secondary])
              }
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: 10, right: 10, top: 6, bottom: 6 })
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusCapsule)
            .flexShrink(0)
            .enabled(!this.model.navigationSaving && this.model.navigationSyncStatus !== 'readOnly')
            .bindMenu(this.startPageMenu)
            .id('navigation.start_page.picker')
          }
          .width('100%')
          .constraintSize({ minHeight: PhoneStyle.groupedRowHeight(this.env.fontScale) })
          .padding({ left: 16, right: 16, top: 8, bottom: 8 })
          .backgroundColor(Colors.sheetCard)
          .borderRadius(PhoneStyle.cardRadius)

          PersonaSectionLabel({ text: tr('navigation_pages_section') })
          Column() {
            ForEach(this.editableKeys(), (key: string, idx: number) => {
              if (idx > 0) {
                Divider().strokeWidth(0.5).color(Colors.divider).margin({ left: 16 })
              }
              Row({ space: Tokens.spaceS }) {
                Text(this.pageTitle(key))
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(this.isHidden(key) ? Colors.secondary : Colors.ink)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .layoutWeight(1)

                Button({ type: ButtonType.Circle }) {
                  SymbolGlyph(Symbols.up).fontSize('14vp').fontColor([idx > 0 ? Colors.link : Colors.tertiary])
                }
                .width(36)
                .height(36)
                .padding(0)
                .backgroundColor(Colors.control)
                .responseRegion(ButtonStyles.touchRegion(36))
                .enabled(idx > 0 && !this.model.navigationSaving && this.model.navigationSyncStatus !== 'readOnly')
                .accessibilityText(tr('navigation_move_up').replace('{name}', this.pageTitle(key)))
                .onClick(() => this.movePage(key, -1))
                .id('navigation.page.up.' + key)

                Button({ type: ButtonType.Circle }) {
                  SymbolGlyph(Symbols.down).fontSize('14vp').fontColor([idx + 1 < this.editableKeys().length ? Colors.link : Colors.tertiary])
                }
                .width(36)
                .height(36)
                .padding(0)
                .backgroundColor(Colors.control)
                .responseRegion(ButtonStyles.touchRegion(36))
                .enabled(idx + 1 < this.editableKeys().length && !this.model.navigationSaving && this.model.navigationSyncStatus !== 'readOnly')
                .accessibilityText(tr('navigation_move_down').replace('{name}', this.pageTitle(key)))
                .onClick(() => this.movePage(key, 1))
                .id('navigation.page.down.' + key)

                if (key === 'settings') {
                  Text(tr('navigation_always_shown'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                    .padding({ left: 6, right: 6 })
                    .id('navigation.page.locked.settings')
                } else {
                  Toggle({ type: ToggleType.Switch, isOn: !this.isHidden(key) })
                    .selectedColor(Colors.positive)
                    .enabled(!this.model.navigationSaving && this.model.navigationSyncStatus !== 'readOnly')
                    .accessibilityText(this.pageTitle(key))
                    .onChange((isOn: boolean) => {
                      if (isOn === this.isHidden(key)) {
                        this.toggleVisibility(key, isOn);
                      }
                    })
                    .id('navigation.page.visible.' + key)
                }
              }
              .width('100%')
              .constraintSize({ minHeight: PhoneStyle.groupedRowHeight(this.env.fontScale) })
              .padding({ left: 16, right: 16, top: 6, bottom: 6 })
              .id('navigation.page.row.' + key)
            }, (key: string) => key)
          }
          .width('100%')
          .backgroundColor(Colors.sheetCard)
          .borderRadius(PhoneStyle.cardRadius)
          .clip(true)

          Text(tr('navigation_order_footer'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
            .padding({ left: 8, right: 8, bottom: 24 })
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceL })
      }
      .layoutWeight(1)
      .width('100%')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('navigation.order.sheet')
  }

  @Builder startPageMenu() {
    Menu() {
      ForEach(this.startPageOptions(), (key: string) => {
        MenuItem({ content: this.pageTitle(key) })
          .selectIcon(true)
          .selected((this.model.startPageKey ? canonicalSidebarPageKey(this.model.startPageKey) : '') === key)
          .onClick(() => this.selectStartPage(key))
          .id('navigation.start_option.' + (key || 'main'))
      }, (key: string) => key)
    }
  }
}
