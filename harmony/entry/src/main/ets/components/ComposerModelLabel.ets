import { resolveComposerModelAppearance } from '../core/FoldChromeLayout';
import { Colors } from '../design/Colors';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct ComposerModelLabel {
  @Require @Param compact: boolean;
  @Require @Param name: string;
  @Require @Param effort: string;
  @Param dark?: boolean = undefined;
  @Local private env: NativeEnvironment = nativeEnvironment;

  @Computed get resolvedDark(): boolean {
    return resolveComposerModelAppearance(this.dark, this.env.dark);
  }

  private pickerLabel(): string {
    return this.compact ? tr('model') : this.name;
  }

  private effortLabel(): string {
    return this.compact ? '' : this.effort;
  }

  build() {
    Row() {
      ForEach([this.resolvedDark], (_isDark: boolean) => {
        Row({ space: Tokens.fine }) {
          if (this.pickerLabel()) {
            Text(this.pickerLabel())
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .flexShrink(1)
          }
          if (this.effortLabel()) {
            Text(this.effortLabel())
              .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
              .maxLines(1)
          }
        }.constraintSize({ maxWidth: '100%' })
      }, (isDark: boolean) => isDark ? 'dark' : 'light')
    }.constraintSize({ maxWidth: '100%' })
  }
}
