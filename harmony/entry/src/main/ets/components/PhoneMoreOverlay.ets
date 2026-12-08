import { Colors } from '../design/Colors';
import { PhoneIconButton, PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

/**
 * Right-edge phone `More` places overlay (#25823):
 * Rides in from the trailing screen edge on a sideways swipe and dispatches directly
 * to the chosen place without reusing or toggling the left-hand Spaces drawer.
 */
@ComponentV2
export struct PhoneMoreOverlay {
  @Require @Param spaces: string[];
  @Param inboxCount: number = 0;
  @Param todoCount: number = 0;
  @Param hubName: string = '';
  @Param interactive: boolean = true;
  @Event onSelectSpace: (kind: string) => void = (_kind: string): void => {};
  @Event onClose: () => void = (): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;

  private titleFor(kind: string): string {
    if (kind === 'hub') return this.hubName || tr('hub');
    if (kind === 'persona') return tr('main_chat');
    if (kind === 'overview') return tr('overview');
    if (kind === 'todo') return tr('todos');
    if (kind === 'health') return tr('phone_drawer_health');
    if (kind === 'schedules') return tr('phone_drawer_schedules');
    if (kind === 'resources') return tr('resources');
    if (kind === 'devices') return tr('phone_machines');
    if (kind === 'notifications') return tr('notif_center_title');
    if (kind === 'token_usage') return tr('token_usage_title');
    if (kind === 'recordings') return tr('knowledge_kind_meetings');
    return tr(kind);
  }

  private symbolFor(kind: string): Resource {
    if (kind === 'persona') return $r('sys.symbol.house');
    if (kind === 'overview') return Symbols.apps;
    if (kind === 'schedules') return $r('sys.symbol.alarm');
    if (kind === 'recordings' || kind === 'agents') return Symbols.agents;
    if (kind === 'projects') return Symbols.folder;
    if (kind === 'inbox') return $r('sys.symbol.inbox');
    if (kind === 'todo') return $r('sys.symbol.list_checkmark');
    if (kind === 'knowledge') return $r('sys.symbol.books_vertical_fill');
    if (kind === 'health') return $r('sys.symbol.heart');
    if (kind === 'devices') return $r('sys.symbol.matebook_and_phone_fill');
    if (kind === 'notifications') return $r('sys.symbol.bell');
    if (kind === 'token_usage' || kind === 'resources') return Symbols.health;
    if (kind === 'settings') return Symbols.gear;
    if (kind === 'applications') return Symbols.apps;
    return Symbols.spaces;
  }

  private badgeCount(kind: string): number {
    if (kind === 'inbox') return this.inboxCount;
    if (kind === 'todo') return this.todoCount;
    return 0;
  }

  private destinationKeys(): string[] {
    const out: string[] = [];
    for (const key of this.spaces) {
      if (key && !out.includes(key)) out.push(key);
    }
    if (!out.includes('settings')) out.push('settings');
    return out;
  }

  build() {
    Column() {
      Row({ space: Tokens.spaceS }) {
        PhoneIconButton({
          symbol: 'navigationBack',
          label: tr('back'),
          identity: 'phone_more.back',
          action: () => {
            Haptics.tap();
            this.onClose();
          }
        })
        Text(tr('phone_strip_more'))
          .fontSize(Tokens.typeSize('navTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('navTitle'))
          .maxFontScale(Tokens.typeMaxScale('navTitle'))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.ink)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
      }
      .width('100%')
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
      .alignItems(VerticalAlign.Center)

      List({ space: Tokens.spaceS }) {
        ForEach(this.destinationKeys(), (kind: string) => {
          ListItem() {
            Row({ space: Tokens.spaceM }) {
              SymbolGlyph(this.symbolFor(kind))
                .fontSize('20vp')
                .fontColor([kind === 'inbox' || kind === 'overview' ? Colors.link : Colors.ink])
                .width(24)
              Text(this.titleFor(kind))
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
              if (this.badgeCount(kind) > 0) {
                Text(this.badgeCount(kind) > 99 ? '99+' : String(this.badgeCount(kind)))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.link)
                  .padding({ left: 8, right: 8, top: 2, bottom: 2 })
                  .backgroundColor(Colors.control)
                  .borderRadius(Tokens.radiusCapsule)
                  .maxLines(1)
              }
              SymbolGlyph(Symbols.expand)
                .fontSize('12vp')
                .fontColor([Colors.secondary])
            }
            .width('100%')
            .constraintSize({ minHeight: PhoneStyle.sidebarMetric(48, this.env.fontScale) })
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceS, bottom: Tokens.spaceS })
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          }
          .accessibilityText(this.badgeCount(kind) > 0 ? this.titleFor(kind) + ' · ' + String(this.badgeCount(kind)) : this.titleFor(kind))
          .onClick(() => {
            if (!this.interactive) return;
            Haptics.tap();
            this.onSelectSpace(kind);
          })
          .id('phone_more.item.' + kind)
        }, (kind: string) => kind)
      }
      .cachedCount(6)
      .width('100%')
      .layoutWeight(1)
      .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXl })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.grouped)
    .hitTestBehavior(this.interactive ? HitTestMode.Default : HitTestMode.None)
    .accessibilityLevel(this.interactive ? 'auto' : 'no-hide-descendants')
    .id('shell.phone_more')
  }
}
