import {
  buildVerifyDrawerContent,
  VerifyDrawerCheckItem,
  VerifyDrawerContent,
  VerifyDrawerDeliverable
} from '../core/VerifyDrawer';
import { Colors } from '../design/Colors';
import { PersonaSectionLabel, PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { AssistantFeedModel } from '../models/AssistantFeed';
import { ClientModel } from '../models/ClientModel';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { BriefRowActions } from './BriefRowActions';
import { CardLinksView } from './CardLinksView';
import { sanitizeCardDeliverableUrl } from '../core/CardLinks';

@ComponentV2
export struct VerifyDrawerSheet {
  @Require @Param model: ClientModel;
  @Require @Param feed: AssistantFeedModel;
  @Require @Param item: Record<string, Object>;
  @Require @Param row: Record<string, Object>;
  @Param active: boolean = false;
  @Param showsOpen: boolean = false;
  @Event onOpen: () => void = () => {};
  @Event onClose: () => void = () => {};
  @Event onLink: (address: string) => void = (_address: string) => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private checksExpanded: boolean = false;

  private remainingFileDeliverables(content: VerifyDrawerContent): VerifyDrawerDeliverable[] {
    const todoId = Wire.text(this.row, 'id');
    const shownUrls = new Set<string>();
    for (let i = 0; i < content.deliverableLinks.length; i++) {
      shownUrls.add(content.deliverableLinks[i].url.toLowerCase());
    }
    const out: VerifyDrawerDeliverable[] = [];
    for (let i = 0; i < content.deliverables.length; i++) {
      const deliv = content.deliverables[i];
      const safe = sanitizeCardDeliverableUrl(deliv.target, todoId);
      if (safe && shownUrls.has(safe.toLowerCase())) continue;
      if (deliv.kind === 'link' && !safe) continue;
      out.push(deliv);
    }
    return out;
  }

  private resolveLinkedTodo(): Record<string, Object> | undefined {
    const id = Wire.text(this.row, 'id');
    if (!id) return undefined;
    if (Array.isArray(this.feed.directoryTodos)) {
      const fromFeed = this.feed.directoryTodos.find((t: Record<string, Object>) => Wire.text(t, 'id') === id);
      if (fromFeed) return fromFeed;
    }
    if (this.model && Array.isArray(this.model.todos)) {
      const fromModel = this.model.todos.find((r: ResourceRow) => r.id === id);
      if (fromModel) return fromModel.data();
    }
    return undefined;
  }

  private drawerContent(): VerifyDrawerContent {
    return buildVerifyDrawerContent(this.row, this.resolveLinkedTodo());
  }

  private deliverableIcon(kind: string): Resource {
    if (kind === 'image') return $r('sys.symbol.picture');
    if (kind === 'link') return Symbols.expand;
    return Symbols.document;
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('labs_verify_drawer_title'),
        closeIdentity: 'verify.drawer.close',
        closeLabel: tr('close'),
        showDivider: true,
        onClose: () => { this.onClose(); }
      })

      Scroll() {
        Column({ space: Tokens.spaceL }) {
          Column({ space: Tokens.spaceSm }) {
            Text(this.drawerContent().title)
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(600)
              .fontColor(Colors.ink)
              .width('100%')

            if (this.drawerContent().summarySentences.length > 0) {
              Column({ space: Tokens.spaceXs }) {
                Text(tr('verify_drawer_summary_label'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.secondary)
                ForEach(this.drawerContent().summarySentences, (sentence: string, index: number) => {
                  Text(sentence)
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontColor(Colors.ink)
                    .width('100%')
                    .id('verify.drawer.summary.' + String(index))
                }, (sentence: string, index: number) => String(index) + ':' + sentence)
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .id('verify.drawer.summary')
            }

            if (this.drawerContent().recommend) {
              Text(tr('session_brief_recommended').replace('{value}', this.drawerContent().recommend))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .width('100%')
            }
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })

          if (this.drawerContent().deliverableLinks.length > 0 || this.remainingFileDeliverables(this.drawerContent()).length > 0) {
            Column({ space: Tokens.spaceS }) {
              PersonaSectionLabel({ text: tr('verify_drawer_deliverables_label') })
              if (this.drawerContent().deliverableLinks.length > 0) {
                CardLinksView({
                  links: this.drawerContent().deliverableLinks,
                  todoId: Wire.text(this.row, 'id'),
                  idPrefix: 'verify.drawer.link',
                  useSurfaceFill: true,
                  onLink: (address: string) => this.onLink(address)
                })
              }
              if (this.remainingFileDeliverables(this.drawerContent()).length > 0) {
                Column({ space: 0 }) {
                  ForEach(this.remainingFileDeliverables(this.drawerContent()), (deliv: VerifyDrawerDeliverable, idx: number) => {
                    Row({ space: Tokens.spaceM }) {
                      SymbolGlyph(this.deliverableIcon(deliv.kind))
                        .fontSize('18vp')
                        .fontColor([Colors.iconAccent])
                        .accessibilityLevel('no')
                      Column({ space: Tokens.spaceXxs }) {
                        Text(deliv.label)
                          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                          .minFontScale(Tokens.typeMinScale('bodyUi'))
                          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                          .fontColor(Colors.ink)
                          .maxLines(2)
                          .textOverflow({ overflow: TextOverflow.Ellipsis })
                        if (deliv.target && deliv.target !== deliv.label) {
                          Text(deliv.target)
                            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.secondary)
                            .maxLines(1)
                            .textOverflow({ overflow: TextOverflow.Ellipsis })
                        }
                      }
                      .layoutWeight(1)
                      .alignItems(HorizontalAlign.Start)
                    }
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
                    .accessibilityGroup(true)
                    .accessibilityText(deliv.label)
                    .onClick(() => {
                      const safe = sanitizeCardDeliverableUrl(deliv.target, Wire.text(this.row, 'id'));
                      if (safe) this.onLink(safe);
                    })

                    if (idx < this.remainingFileDeliverables(this.drawerContent()).length - 1) {
                      Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                    }
                  }, (deliv: VerifyDrawerDeliverable, idx: number) => String(idx) + ':' + deliv.target)
                }
                .width('100%')
                .backgroundColor(Colors.surface)
                .borderRadius(PhoneStyle.cardRadius)
                .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
              }
            }
            .width('100%')
            .id('verify.drawer.deliverables')
          }

          if (this.drawerContent().goal) {
            Column({ space: 0 }) {
              PersonaSectionLabel({ text: tr('verify_drawer_goal_label') })
              Column() {
                Text(this.drawerContent().goal)
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.ink)
                  .width('100%')
              }
              .width('100%')
              .padding(Tokens.spaceL)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            }
            .width('100%')
            .id('verify.drawer.goal')
          }

          if (this.drawerContent().checks.length > 0) {
            Column({ space: 0 }) {
              PersonaSectionLabel({ text: tr('verify_drawer_checks_label') })
              Column({ space: 0 }) {
                Row({ space: Tokens.spaceS }) {
                  Text(tr('verify_drawer_checks_count')
                    .replace('{passed}', String(this.drawerContent().passedCheckCount))
                    .replace('{total}', String(this.drawerContent().totalCheckCount)))
                    .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('bodyUi'))
                    .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                    .layoutWeight(1)
                  SymbolGlyph(this.checksExpanded ? Symbols.up : Symbols.down)
                    .fontSize('14vp')
                    .fontColor([Colors.secondary])
                    .accessibilityLevel('no')
                }
                .width('100%')
                .constraintSize({ minHeight: Tokens.controlTouch })
                .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceM, bottom: Tokens.spaceM })
                .accessibilityGroup(true)
                .accessibilityRole(AccessibilityRoleType.BUTTON)
                .accessibilityText(tr('verify_drawer_checks_count')
                  .replace('{passed}', String(this.drawerContent().passedCheckCount))
                  .replace('{total}', String(this.drawerContent().totalCheckCount)))
                .accessibilityDescription(tr(this.checksExpanded ? 'control_expanded' : 'control_collapsed'))
                .onClick(() => {
                  Haptics.selection();
                  this.checksExpanded = !this.checksExpanded;
                })
                .id('verify.drawer.checks.toggle')

                if (this.checksExpanded) {
                  ForEach(this.drawerContent().checks, (chk: VerifyDrawerCheckItem, idx: number) => {
                    Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                    Row({ space: Tokens.spaceS }) {
                      SymbolGlyph(chk.passed ? $r('sys.symbol.checkmark_circle') : $r('sys.symbol.exclamationmark_circle_fill'))
                        .fontSize('16vp')
                        .fontColor([chk.passed ? Colors.positive : Colors.needs])
                        .accessibilityLevel('no')
                      Column({ space: Tokens.spaceXxs }) {
                        Text(chk.label)
                          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                          .minFontScale(Tokens.typeMinScale('secondary'))
                          .maxFontScale(Tokens.typeMaxScale('secondary'))
                          .fontColor(Colors.ink)
                        if (chk.detail) {
                          Text(chk.detail)
                            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.secondary)
                        }
                      }
                      .layoutWeight(1)
                      .alignItems(HorizontalAlign.Start)
                    }
                    .width('100%')
                    .padding({ left: Tokens.spaceL, right: Tokens.spaceL, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
                  }, (chk: VerifyDrawerCheckItem, idx: number) => String(idx) + ':' + chk.label)
                }
              }
              .width('100%')
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            }
            .width('100%')
            .id('verify.drawer.checks')
          }

          if (this.drawerContent().detailNote) {
            Column({ space: 0 }) {
              PersonaSectionLabel({ text: tr('verify_drawer_detail_label') })
              Column() {
                Text(this.drawerContent().detailNote)
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .width('100%')
              }
              .width('100%')
              .padding(Tokens.spaceL)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            }
            .width('100%')
          }
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceXl })
      }
      .layoutWeight(1)
      .width('100%')
      .scrollBar(BarState.Off)
      .backgroundColor(Colors.sheetBackground)

      Divider().strokeWidth(Tokens.divider).color(Colors.divider)
      Column() {
        BriefRowActions({
          feed: this.feed,
          item: this.item,
          row: this.row,
          section: 'accept',
          active: this.active,
          showsOpen: this.showsOpen,
          onOpen: () => {
            this.onClose();
            this.onOpen();
          }
        })
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceL })
      .backgroundColor(Colors.surface)
      .id('verify.drawer.actions')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
  }
}
