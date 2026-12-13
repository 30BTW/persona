import { contextMeter } from '../core/ModelDisplay';
import type { ContextUsageTier, UnifiedContextUsage } from '../core/ContextUsage';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

function tierColor(tier: ContextUsageTier): ResourceColor {
  if (tier === 'danger') return Colors.danger;
  if (tier === 'warn') return Colors.working;
  return Colors.teal;
}

function tierTextColor(tier: ContextUsageTier): ResourceColor {
  if (tier === 'danger') return Colors.danger;
  if (tier === 'warn') return Colors.working;
  return Colors.secondary;
}

function formatNumber(value: number, language: string): string {
  try {
    return language ? value.toLocaleString(language) : value.toLocaleString();
  } catch (_) {
    return String(value);
  }
}

@ComponentV2
export struct ContextUsagePill {
  @Require @Param usage: UnifiedContextUsage;
  @Param language: string = '';
  @Param reduceMotion: boolean = false;
  @Local private popupOpen: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private summaryText(): string {
    return tr('chat_context_tokens')
      .replace('{used}', formatNumber(this.usage.tokens, this.language))
      .replace('{window}', formatNumber(this.usage.window, this.language))
      .replace('{left}', String(this.usage.leftPercent));
  }

  private ratioText(): string {
    return tr('context_used_window')
      .replace('{used}', formatNumber(this.usage.tokens, this.language))
      .replace('{window}', formatNumber(this.usage.window, this.language));
  }

  private cacheLine(): string {
    if (this.usage.cacheHitPercent !== null) {
      return tr('context_cache_hit').replace('{rate}', String(this.usage.cacheHitPercent));
    }
    if (this.usage.cacheExpired) {
      return tr('context_cache_expired');
    }
    return '';
  }

  @Builder popupContent() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceM }) {
        Text(tr('context_remaining_title'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .layoutWeight(1)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        Text(tr('context_left_percent').replace('{left}', String(this.usage.leftPercent)))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(600)
          .fontColor(tierTextColor(this.usage.tier))
          .maxLines(1)
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      Progress({ value: this.usage.usedPercent, total: 100, type: ProgressType.Linear })
        .width('100%')
        .style({ strokeWidth: 6, enableSmoothEffect: !this.reduceMotion })
        .color(tierColor(this.usage.tier))
        .backgroundColor(Colors.control)
        .accessibilityLevel('no')

      Text(this.ratioText())
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(Colors.secondary)
        .width('100%')
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })

      if (this.cacheLine()) {
        Text(this.cacheLine())
          .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(this.usage.cacheExpired ? Colors.working : Colors.secondary)
          .width('100%')
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .id('chat.context.usage.cache')
      }
    }
    .width(248)
    .padding(Tokens.spaceM)
    .alignItems(HorizontalAlign.Start)
    .id('chat.context.usage.popup')
  }

  build() {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      Row({ space: Tokens.fine }) {
        Progress({ value: this.usage.usedPercent, total: 100, type: ProgressType.Ring })
          .width(13)
          .height(13)
          .style({ strokeWidth: 2, enableSmoothEffect: !this.reduceMotion })
          .color(tierColor(this.usage.tier))
          .backgroundColor(Colors.control)
          .accessibilityLevel('no')
        Text(contextMeter(this.usage.tokens, this.usage.window, tr))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(this.usage.tier === 'ok' ? FontWeight.Regular : FontWeight.Medium)
          .fontColor(tierTextColor(this.usage.tier))
          .maxLines(1)
      }
    }
    .padding({ left: Tokens.fine, right: Tokens.fine })
    .constraintSize({ minHeight: 28 })
    .responseRegion(ButtonStyles.barTouchRegion(28))
    .backgroundColor(Color.Transparent)
    .accessibilityText(tr('chat_context_used').replace('{percent}', String(this.usage.usedPercent)))
    .accessibilityDescription(this.summaryText())
    .onClick(() => {
      this.popupOpen = !this.popupOpen;
    })
    .bindPopup(this.popupOpen, {
      builder: (): void => this.popupContent(),
      placement: Placement.TopRight,
      autoCancel: true,
      popupColor: Colors.styleID === 'glass' ? Colors.elevatedGlass : Colors.surface,
      onStateChange: (event: PopupStateChangeParam): void => {
        if (!event.isVisible) this.popupOpen = false;
      },
    })
    .id('chat.context.usage')
  }
}

@ComponentV2
export struct ContextUsageDetailRow {
  @Require @Param usage: UnifiedContextUsage;
  @Param iconColumn: number = 28;
  @Param infoScale: number = 1;
  @Param language: string = '';
  @Local private env: NativeEnvironment = nativeEnvironment;

  private ratioText(): string {
    return tr('context_used_window')
      .replace('{used}', formatNumber(this.usage.tokens, this.language))
      .replace('{window}', formatNumber(this.usage.window, this.language));
  }

  private cacheLine(): string {
    if (this.usage.cacheHitPercent !== null) {
      return tr('context_cache_hit').replace('{rate}', String(this.usage.cacheHitPercent));
    }
    if (this.usage.cacheExpired) {
      return tr('context_cache_expired');
    }
    return '';
  }

  build() {
    Row({ space: 13 }) {
      Stack() {
        SymbolGlyph(Symbols.health)
          .fontSize(String(Math.round(22 * this.infoScale * 10) / 10) + 'vp')
          .fontColor([tierColor(this.usage.tier)])
      }
      .width(this.iconColumn)
      .accessibilityLevel('no')
      .id('session.info.icon.context')

      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceS }) {
          Text(tr('phone_session_context'))
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          Text(tr('context_left_percent').replace('{left}', String(this.usage.leftPercent)))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(this.usage.tier === 'ok' ? FontWeight.Medium : 600)
            .fontColor(tierTextColor(this.usage.tier))
            .maxLines(1)
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        Progress({ value: this.usage.usedPercent, total: 100, type: ProgressType.Linear })
          .width('100%')
          .style({ strokeWidth: 5, enableSmoothEffect: !this.env.reduceMotion })
          .color(tierColor(this.usage.tier))
          .backgroundColor(Colors.control)
          .accessibilityLevel('no')

        Row({ space: Tokens.spaceS }) {
          Text(this.ratioText())
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          if (this.cacheLine()) {
            Text(this.cacheLine())
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(this.usage.cacheExpired ? Colors.working : Colors.secondary)
              .maxLines(1)
          }
        }
        .width('100%')
      }
      .layoutWeight(1)
      .alignItems(HorizontalAlign.Start)
    }
    .width('100%')
    .constraintSize({ minHeight: 30 + 20 * this.infoScale })
    .padding({ left: 16, right: 18, top: 9, bottom: 9 })
    .accessibilityGroup(true)
    .id('session.info.context')
  }
}
