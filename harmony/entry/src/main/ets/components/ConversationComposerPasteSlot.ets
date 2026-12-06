import type { InlinePasteOffer } from '../core/ComposerPastePrompt';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';

@ComponentV2
export struct ConversationComposerPasteSlot {
  @Param @Require offer: InlinePasteOffer;
  @Param promptPoints: number = 15;
  @Param minActionHeight: number = Tokens.touch;
  @Event onPaste: (offer: InlinePasteOffer) => void = () => {};

  build() {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      Row({ space: Tokens.spaceXs }) {
        if (this.offer.kind === 'image') {
          Stack({ alignContent: Alignment.Center }) {
            SymbolGlyph($r('sys.symbol.picture'))
              .fontSize('12vp')
              .fontColor([Colors.secondary])
          }
          .width(20)
          .height(20)
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusBadge)
          .accessibilityLevel('no')
        } else {
          SymbolGlyph($r('sys.symbol.doc_text_on_doc_text'))
            .fontSize('13vp')
            .fontColor([Colors.secondary])
            .accessibilityLevel('no')
        }
        Text(tr(this.offer.labelKey))
          .fontSize(String(this.promptPoints) + 'vp')
          .minFontSize(String(this.promptPoints / 2) + 'vp')
          .maxFontSize(String(this.promptPoints) + 'vp')
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
      .backgroundColor(Colors.control)
      .borderRadius(Tokens.radiusBadge)
    }
    .padding(0)
    .backgroundColor(Color.Transparent)
    .constraintSize({ minHeight: this.minActionHeight })
    .responseRegion(ButtonStyles.touchRegion(Tokens.touch))
    .accessibilityText(tr(this.offer.labelKey))
    .onClick(() => this.onPaste(this.offer))
    .id(this.offer.kind === 'image' ? 'chat.composer.paste_image' : 'chat.composer.paste_text')
  }
}
