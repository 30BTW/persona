import {
  PinnedProgressView,
  PinnedViewCount,
  selectPinnedTopView,
  shouldResetPinnedExpanded,
  withoutLeadingStatusView
} from '../core/PinnedProgressModel';
import { Colors } from '../design/Colors';
import { Motion } from '../design/Motion';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { assistantCardResource } from '../models/AssistantCardLinks';
import { AssistantFeedModel } from '../models/AssistantFeed';
import { ClientModel } from '../models/ClientModel';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { AssistantViewCard } from './AssistantViewCard';
import { DisclosureChevron } from './Disclosure';

function semanticCountInk(colorName: string): ResourceColor {
  const c = (colorName || '').toLowerCase();
  if (c === 'accent' || c === 'needs_you' || c === 'blue') return Colors.v35SlateIndigo;
  if (c === 'caution' || c === 'waiting' || c === 'orange') return Colors.v35OchreSand;
  if (c === 'positive' || c === 'done' || c === 'green') return Colors.v35TealSage;
  if (c === 'danger' || c === 'red') return Colors.v35Terracotta;
  if (c === 'muted' || c === 'secondary') return Colors.secondary;
  return Colors.ink;
}

/**
 * Pinned expandable progress card anchored at the top of Main Chat (`45e9dc604a`, `ddfb55aa9e`).
 * Sits in layout flow above the message list so expanding/folding smoothly pushes the timeline down
 * without overlapping messages, displays up to 4 semantic counts, acknowledges `needs_look` on open,
 * and opens task/todo destinations cleanly.
 */
@ComponentV2
export struct PinnedProgressCard {
  @Require @Param model: ClientModel;
  @Require @Param feed: AssistantFeedModel;
  @Param active: boolean = true;
  @Param maxBodyHeight: number = 340;
  @Event onLink: (address: string) => void = (_address: string): void => {};
  @Event onOpenResource: (row: ResourceRow) => void = (_row: ResourceRow): void => {};
  @Local private expanded: boolean = false;
  @Local private lastPinnedId: string = '';
  @Local private env: NativeEnvironment = nativeEnvironment;

  private pinnedView(): PinnedProgressView | null {
    return selectPinnedTopView(this.feed.views, this.feed.conversationId, this.feed.viewBlocks);
  }

  @Monitor('feed.views', 'feed.viewBlocks', 'feed.conversationId') viewsChanged(): void {
    const current = this.pinnedView();
    const nextId = current ? current.id : '';
    if (shouldResetPinnedExpanded(this.lastPinnedId, nextId)) {
      this.lastPinnedId = nextId;
      // Only reset expansion when a new card arrives; live version ticks preserve `expanded` (`PinnedCard.swift:181`).
      this.expanded = false;
    }
  }

  aboutToAppear(): void {
    const current = this.pinnedView();
    this.lastPinnedId = current ? current.id : '';
  }

  private toggleExpanded(pinned: PinnedProgressView): void {
    const nextOpen = !this.expanded;
    Haptics.tap();
    Motion.run(this.getUIContext(), Motion.layout(this.env.reduceMotion), () => {
      this.expanded = nextOpen;
    });
    if (nextOpen && pinned.needsLook) {
      void this.feed.markPinnedCardOpened(pinned.id);
    }
  }

  private openAddress(address: string): void {
    if (!this.active) return;
    const row = assistantCardResource(
      address,
      this.model.profile.id,
      this.feed.owner,
      this.model.sessions.concat(this.model.conversations)
    );
    if (!row) {
      this.model.error = 'assistant_view_invalid_target';
      return;
    }
    if (!row.title) {
      row.title = tr(row.kind === 'todo' ? 'todos' : row.kind === 'knowledge' ? 'knowledge' : row.kind === 'conversation' ? 'main_chat' : 'agents');
    }
    this.onOpenResource(row);
  }

  private envelopeItem(pinned: PinnedProgressView): Record<string, Object> {
    return Wire.payload(
      ['id', 'kind', 'conversation', 'ref', 'body'],
      [
        'pin:' + pinned.id + ':v' + String(pinned.version),
        'view',
        pinned.conversation || this.feed.conversationId,
        pinned.id,
        Wire.payload(['view'], [withoutLeadingStatusView(pinned.view)])
      ]
    );
  }

  @Builder private headerCountItem(entry: PinnedViewCount) {
    Column({ space: 1 }) {
      Text(String(entry.count))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontWeight(FontWeight.Bold)
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(semanticCountInk(entry.color))
        .maxLines(1)
      Text(entry.label)
        .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('badge'))
        .maxFontScale(Tokens.typeMaxScale('badge'))
        .fontColor(Colors.secondary)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }
    .alignItems(HorizontalAlign.Center)
    .constraintSize({ minWidth: 36, maxWidth: 68 })
  }

  build() {
    if (this.pinnedView() !== null) {
      Column({ space: 0 }) {
        Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
          Row({ space: Tokens.spaceS }) {
            Column({ space: 2 }) {
              Row({ space: Tokens.spaceXs }) {
                if (this.pinnedView()!.needsLook) {
                  Circle()
                    .width(7)
                    .height(7)
                    .fill(Colors.link)
                    .accessibilityLevel('no')
                }
                Text(this.pinnedView()!.title || tr('pinned_card_while_you_were_away'))
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .flexShrink(1)
              }
              .alignItems(VerticalAlign.Center)

              if (this.pinnedView()!.status || this.pinnedView()!.needsLook) {
                Text(this.pinnedView()!.status || tr('pinned_card_needs_look'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(this.pinnedView()!.needsLook ? Colors.link : Colors.secondary)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
            }
            .layoutWeight(1)
            .alignItems(HorizontalAlign.Start)

            if (this.pinnedView()!.counts.length > 0) {
              Row({ space: Tokens.spaceS }) {
                ForEach(this.pinnedView()!.counts.slice(), (entry: PinnedViewCount, idx: number) => {
                  this.headerCountItem(entry)
                }, (entry: PinnedViewCount, idx: number) => String(idx) + ':' + entry.label + ':' + String(entry.count))
              }
              .alignItems(VerticalAlign.Center)
            }

            DisclosureChevron({
              open: this.expanded,
              tint: Colors.secondary,
              chevronSize: '12vp'
            })
          }
          .width('100%')
          .padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.spaceS, bottom: Tokens.spaceS })
          .alignItems(VerticalAlign.Center)
        }
        .width('100%')
        .height('auto')
        .padding(0)
        .backgroundColor(Color.Transparent)
        .constraintSize({ minHeight: Tokens.touch })
        .accessibilityText(
          (this.pinnedView()!.title || tr('pinned_card_while_you_were_away')) +
          (this.pinnedView()!.counts.length > 0
            ? ' · ' + this.pinnedView()!.counts.map((c: PinnedViewCount) => c.label + ' ' + String(c.count)).join(' · ')
            : '')
        )
        .accessibilityStateDescription(tr(this.expanded ? 'work_expanded' : 'work_collapsed'))
        .onClick(() => this.toggleExpanded(this.pinnedView()!))
        .id('chat.pinned.progress.toggle')

        if (this.expanded) {
          Divider()
            .strokeWidth(Tokens.divider)
            .color(Colors.divider)
          Scroll() {
            Column({ space: Tokens.spaceS }) {
              AssistantViewCard({
                model: this.model,
                feed: this.feed,
                item: this.envelopeItem(this.pinnedView()!),
                cardKey: this.pinnedView()!.id,
                active: this.active && this.expanded,
                showTitle: false,
                stripLeadingStatus: true,
                onLink: (address: string): void => this.onLink(address),
                onOpenResource: (address: string): void => this.openAddress(address)
              })
            }
            .width('100%')
            .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: Tokens.spaceXs, bottom: Tokens.spaceS })
          }
          .width('100%')
          .constraintSize({ maxHeight: Math.max(160, Math.min(420, Math.round(this.maxBodyHeight))) })
          .scrollBar(BarState.Auto)
          .id('chat.pinned.progress.body')
        }
      }
      .width('100%')
      .backgroundColor(Colors.v35Card)
      .borderRadius(Tokens.radiusSheetCard)
      .border({
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: PhoneStyle.cardBorder(this.env.dark),
        radius: Tokens.radiusSheetCard
      })
      .clip(true)
      .id('chat.pinned.progress.card')
    }
  }
}
