import { LengthMetrics } from '@kit.ArkUI';
import {
  extractProgressSortingLabel,
  PinnedProgressView,
  PinnedViewCount
} from '../core/PinnedProgressModel';
import { WorkingArcSpinner } from './StatusMotionMarks';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

/** Maps hub semantic color tokens onto Harmony palette inks without raw hex literals. */
export function semanticCountInk(colorName: string): ResourceColor {
  const c = (colorName || '').trim().toLowerCase();
  if (c === 'accent' || c === 'needs_you' || c === 'blue') return Colors.v35SlateIndigo;
  if (c === 'caution' || c === 'waiting' || c === 'orange' || c === 'amber') return Colors.v35OchreSand;
  if (c === 'positive' || c === 'done' || c === 'green') return Colors.v35TealSage;
  if (c === 'danger' || c === 'red') return Colors.v35Terracotta;
  if (c === 'purple' || c === 'iris') return Colors.v35Iris;
  if (c === 'indigo') return Colors.v35SlateIndigo;
  if (c === 'teal' || c === 'cyan') return Colors.v35TealSage;
  if (c === 'muted' || c === 'secondary' || c === 'gray' || c === 'grey') return Colors.secondary;
  return Colors.ink;
}

/**
 * Single-line transcript Summary row (`#25615`) placed inline where the Hub posted the current
 * `pin === 'top'` progress card. Older replaced cards keep their full card rendering; tapping this
 * row opens the bottom capsule Summary tray.
 */
@ComponentV2
export struct SummaryLine {
  @Require @Param view: PinnedProgressView;
  @Event onOpenSummary: () => void = (): void => {};
  @Local private env: NativeEnvironment = nativeEnvironment;

  private displayTitle(): string {
    const title = (this.view.title || '').trim();
    return title || tr('summary_entry_title');
  }

  private visibleCounts(): PinnedViewCount[] {
    return this.view.counts.slice(0, 4);
  }

  private sortingLabel(): string {
    return extractProgressSortingLabel(this.view.view);
  }

  private lineAccessibilityText(): string {
    const parts: string[] = [tr('summary_open_title').replace('{title}', this.displayTitle())];
    if (this.sortingLabel()) {
      parts.push(this.sortingLabel());
    }
    const counts = this.visibleCounts();
    for (let i = 0; i < counts.length; i++) {
      parts.push(counts[i].label + ' ' + String(counts[i].count));
    }
    if (this.view.needsLook) {
      parts.push(tr('summary_entry_new'));
    }
    return parts.join(' · ');
  }

  @Builder private countBadge(entry: PinnedViewCount) {
    Row({ space: Tokens.fine }) {
      Text(String(entry.count))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontWeight(FontWeight.Bold)
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(semanticCountInk(entry.color))
        .maxLines(1)
      Text(entry.label)
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }
    .alignItems(VerticalAlign.Center)
  }

  build() {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      Row({ space: Tokens.spaceS }) {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceM), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          Row({ space: Tokens.spaceXs }) {
            if (this.view.needsLook) {
              Circle()
                .width(7)
                .height(7)
                .fill(Colors.link)
                .accessibilityLevel('no')
                .id('summary-line.new')
            }
            Text(this.displayTitle())
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .flexShrink(1)
              .id('summary-line.title')
          }
          .alignItems(VerticalAlign.Center)

          if (this.visibleCounts().length > 0) {
            ForEach(this.visibleCounts(), (entry: PinnedViewCount, idx: number) => {
              this.countBadge(entry)
            }, (entry: PinnedViewCount, idx: number) => entry.label + ':' + entry.color + ':' + String(entry.count) + ':' + String(idx))
          }
          if (this.sortingLabel()) {
            Row({ space: Tokens.spaceXs }) {
              WorkingArcSpinner({ diameter: 11, tint: Colors.workingMark, surface: Color.Transparent, showCoreDot: true })
                .accessibilityLevel('no')
              Text(this.sortingLabel())
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.working)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
            .alignItems(VerticalAlign.Center)
            .id('summary-line.sorting')
          }
        }
        .layoutWeight(1)

        SymbolGlyph(Symbols.expand)
          .fontSize('12vp')
          .fontColor([Colors.secondary])
          .accessibilityLevel('no')
      }
      .width('100%')
      .padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.spaceS, bottom: Tokens.spaceS })
      .alignItems(VerticalAlign.Center)
    }
    .width('100%')
    .height('auto')
    .padding(0)
    .backgroundColor(Colors.v35Card)
    .borderRadius(Tokens.radiusSheetCard)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.env.dark),
      radius: Tokens.radiusSheetCard
    })
    .constraintSize({ minHeight: Tokens.touch })
    .accessibilityText(this.lineAccessibilityText())
    .onClick(() => {
      Haptics.tap();
      this.onOpenSummary();
    })
    .id('summary-line')
  }
}
