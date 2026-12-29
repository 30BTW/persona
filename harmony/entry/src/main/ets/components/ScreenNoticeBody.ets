import { LengthMetrics } from '@kit.ArkUI';
import {
  formatScreenCountdown,
  screenNoticeOriginalText,
  screenNoticeRiskLineKey,
  shouldTickScreenCountdown
} from '../core/ScreenNotice';
import type { ScreenNotice } from '../core/ScreenNotice';
import { Colors } from '../design/Colors';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

/**
 * Shared plain-language warning, expandable terminal original text, and live 1-second countdown
 * for generic screen permission cards (#44307). Emits nothing (0 vp) when neither a non-empty
 * warning nor a valid deadline (>= 2000-01-01) is present.
 */
@ComponentV2
export struct ScreenNoticeBody {
  @Param notice: ScreenNotice | null = null;
  @Param compact: boolean = false;
  @Param requestKey: string = '';

  @Local private showsOriginal: boolean = false;
  @Local private nowMs: number = Date.now();
  @Local private env: NativeEnvironment = nativeEnvironment;
  private countdownTimer: number = -1;
  private mounted: boolean = false;
  private lastNoticeSignature: string = '';

  private noticeSignature(): string {
    const n = this.notice;
    if (!n) return JSON.stringify(this.requestKey) + '|null';
    return [
      JSON.stringify(this.requestKey),
      JSON.stringify(n.warning || ''),
      JSON.stringify(n.risk || ''),
      JSON.stringify(n.deadline || ''),
      n.deadlineAllows ? '1' : '0',
      n.deadlineAtMs !== undefined ? String(n.deadlineAtMs) : ''
    ].join('|');
  }

  aboutToAppear(): void {
    this.mounted = true;
    this.lastNoticeSignature = this.noticeSignature();
    this.nowMs = Date.now();
    this.syncCountdownTimer();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.clearCountdownTimer();
  }

  @Monitor('notice', 'requestKey')
  onNoticeChanged(): void {
    const nextSignature = this.noticeSignature();
    if (nextSignature === this.lastNoticeSignature) return;
    this.lastNoticeSignature = nextSignature;
    this.showsOriginal = false;
    this.nowMs = Date.now();
    this.syncCountdownTimer();
  }

  private clearCountdownTimer(): void {
    if (this.countdownTimer !== -1) {
      clearInterval(this.countdownTimer);
      this.countdownTimer = -1;
    }
  }

  private syncCountdownTimer(): void {
    this.clearCountdownTimer();
    if (!this.mounted || !shouldTickScreenCountdown(this.notice, this.nowMs)) return;
    this.countdownTimer = setInterval(() => {
      if (!this.mounted) {
        this.clearCountdownTimer();
        return;
      }
      this.nowMs = Date.now();
      if (!shouldTickScreenCountdown(this.notice, this.nowMs)) {
        this.clearCountdownTimer();
      }
    }, 1000);
  }

  // Method name required by Core UI Governance discovery.REQUIRED atomic exemption.
  private toggleExpanded(): void {
    Haptics.selection();
    this.showsOriginal = !this.showsOriginal;
  }

  private riskText(): string {
    const key = screenNoticeRiskLineKey(this.notice);
    return key ? tr(key) : '';
  }

  private originalText(): string {
    return screenNoticeOriginalText(this.notice);
  }

  private hasCountdown(): boolean {
    return Boolean(this.notice && this.notice.deadlineAtMs !== undefined);
  }

  private countdownInlineInHeader(): boolean {
    return this.hasCountdown() && (this.compact || !this.riskText());
  }

  private countdownLabel(): string {
    const state = formatScreenCountdown(this.notice, this.nowMs);
    if (!state) return '';
    if (state.expired) return tr(state.key);
    return tr(state.key).replace('{time}', () => state.formattedTime);
  }

  private hasRenderableNotice(): boolean {
    return Boolean(this.riskText() || this.hasCountdown());
  }

  @Builder warningRow() {
    Row({ space: Tokens.spaceXs }) {
      SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
        .fontSize('14vp')
        .fontColor([Colors.working])
        .accessibilityLevel('no')
      Text(this.riskText())
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.working)
        .wordBreak(WordBreak.BREAK_WORD)
        .layoutWeight(this.compact ? 0 : 1)
    }
    .alignItems(VerticalAlign.Center)
    .accessibilityGroup(true)
    .accessibilityText(this.riskText())
    .id('interaction.screen.notice.warning')
  }

  @Builder countdownRow() {
    Row({ space: Tokens.spaceXs }) {
      SymbolGlyph(Symbols.waiting)
        .fontSize('13vp')
        .fontColor([Colors.secondary])
        .accessibilityLevel('no')
      Text(this.countdownLabel())
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.secondary)
        .fontFeature(Tokens.tabularNumerals)
        .wordBreak(WordBreak.BREAK_WORD)
    }
    .alignItems(VerticalAlign.Center)
    .accessibilityGroup(true)
    .accessibilityText(this.countdownLabel())
    .id('interaction.screen.notice.countdown')
  }

  @Builder originalToggleButton() {
    Button(tr(this.showsOriginal ? 'screen_hide_original' : 'screen_show_original'), {
      type: ButtonType.Normal,
      buttonStyle: ButtonStyleMode.TEXTUAL
    })
      .constraintSize({ minHeight: Tokens.touch })
      .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontWeight(FontWeight.Medium)
      .fontColor(Colors.link)
      .backgroundColor(Color.Transparent)
      .onClick(() => this.toggleExpanded())
      .id('interaction.screen.notice.original.toggle')
  }

  @Builder expandedOriginalText() {
    Text(this.originalText())
      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
      .fontColor(Colors.secondary)
      .wordBreak(WordBreak.BREAK_WORD)
      .copyOption(CopyOptions.LocalDevice)
      .width('100%')
      .id('interaction.screen.notice.original')
  }

  build() {
    if (this.hasRenderableNotice()) {
      Column({ space: Tokens.spaceXs }) {
        if (this.riskText() || this.countdownInlineInHeader() || this.originalText()) {
          Flex({
            wrap: FlexWrap.Wrap,
            justifyContent: FlexAlign.SpaceBetween,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXxs) }
          }) {
            if (this.riskText()) {
              this.warningRow()
            }
            if (this.countdownInlineInHeader()) {
              this.countdownRow()
            }
            if (this.originalText()) {
              this.originalToggleButton()
            }
          }
          .width('100%')
        }

        if (this.hasCountdown() && !this.countdownInlineInHeader()) {
          this.countdownRow()
        }

        if (this.showsOriginal && this.originalText()) {
          this.expandedOriginalText()
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id('interaction.screen.notice')
    }
  }
}
