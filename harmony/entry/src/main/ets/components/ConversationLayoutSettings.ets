import { conversationTopicsEditor } from '../core/ConversationPlacements';
import type { ConversationTopicsEdit, ConversationTopicsEditorState } from '../core/ConversationPlacements';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct ConversationLayoutSettings {
  @Require @Param model: ClientModel;
  @Require @Param formFactor: UIPlacementFormFactor;
  @Require @Param active: boolean;
  @Local private environment: NativeEnvironment = nativeEnvironment;

  @Computed get topics(): ConversationTopicsEditorState {
    return conversationTopicsEditor(this.model.publicPlacementRead, this.formFactor, this.model.publicPlacementEditorStatus);
  }

  private noticeKey(): string {
    switch (this.topics.status) {
      case 'loading': return 'conversation_layout_checking';
      case 'saving': return 'saving';
      case 'legacy': return 'conversation_layout_legacy';
      case 'offline':
      case 'unavailable': return 'conversation_layout_offline';
      case 'conflict': return 'conversation_layout_conflict';
      case 'failed': return 'conversation_layout_unconfirmed';
      case 'ready': return '';
    }
  }

  private edit(edit: ConversationTopicsEdit): void {
    if (this.active && (edit === 'restore' ? this.topics.canRestore : this.topics.canEdit)) {
      void this.model.editConversationTopics(this.formFactor, edit);
    }
  }

  @Builder detail(key: string) {
    Text(tr(key))
      .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.secondary)
      .width('100%')
  }

  build() {
    Scroll() {
      Column({ space: Tokens.inset }) {
        this.detail(this.formFactor === 'compact' ? 'conversation_layout_scope_compact' : 'conversation_layout_scope_regular')
        Column() {
          Column({ space: Tokens.fine }) {
            Text(tr('topics_title'))
              .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontColor(Colors.ink)
              .width('100%')
            this.detail(this.topics.shown ? 'conversation_layout_topics_shown' : 'conversation_layout_topics_hidden')
          }.padding(Tokens.inset).width('100%').alignItems(HorizontalAlign.Start)
          Divider().strokeWidth(Tokens.divider).color(Colors.divider)
          Button(tr(this.topics.shown ? 'conversation_layout_hide' : 'conversation_layout_show'))
            .attributeModifier(ButtonStyles.quiet)
            .width('100%')
            .enabled(this.active && this.topics.canEdit)
            .onClick(() => this.edit(this.topics.shown ? 'hidden' : 'more'))
            .id('settings.conversation-layout.topics.visibility')
          Button(tr('conversation_layout_restore'))
            .attributeModifier(ButtonStyles.quiet)
            .width('100%')
            .enabled(this.active && this.topics.canRestore)
            .onClick(() => this.edit('restore'))
            .id('settings.conversation-layout.topics.restore')
        }.backgroundColor(Colors.surface).borderRadius(Tokens.card).width('100%')
        if (this.noticeKey()) this.detail(this.noticeKey())
        if (this.topics.status === 'unavailable') {
          Button(tr('retry'))
            .attributeModifier(ButtonStyles.quiet)
            .enabled(this.active)
            .onClick(() => { if (this.active) void this.model.retryPublicPlacements(); })
            .id('settings.conversation-layout.retry')
        }
      }.width('100%').padding(Tokens.page).alignItems(HorizontalAlign.Start)
    }.width('100%').height('100%').align(Alignment.TopStart)
      .backgroundColor(Colors.sheetBackground)
      .id('settings.conversation-layout')
  }
}
