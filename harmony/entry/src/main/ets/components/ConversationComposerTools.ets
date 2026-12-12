import { SymbolGlyphModifier } from '@kit.ArkUI';
import { Colors } from '../design/Colors';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { ButtonStyles } from '../design/Controls';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { NativeVisionTools } from '../platform/NativeVisionTools';
import { nativeActionOrder } from '../core/UIPlacementProjection';
import type { NativePlacementActions } from '../core/UIPlacementProjection';
import type { ComposerOverlaySession } from '../models/ComposerOverlayWorkspace';

export class ComposerChoice implements AttributeModifier<ListItemAttribute> {
  readonly session: ComposerOverlaySession; readonly key: string; readonly title: ResourceStr;
  readonly symbol: Resource | undefined; readonly action: (() => void) | undefined;
  constructor(session: ComposerOverlaySession, key: string, title: ResourceStr, symbol?: Resource, action?: () => void) {
    this.session = session; this.key = key; this.title = title; this.symbol = symbol; this.action = action;
  }
  applyNormalAttribute(node: ListItemAttribute): void {
    node.accessibilityGroup(true);
    // API 26 resolves the string and Resource accessibility overloads separately.
    if (typeof this.title === 'string') node.accessibilityText(this.title);
    else node.accessibilityText(this.title);
  }
}

export type ComposerAttachmentSurface = 'tools' | 'local' | 'attachment-submenu';

function inMore(layout: NativePlacementActions, id: string): boolean { return layout.visibility.get(id) === 'more'; }

export function separateReferenceChoices(layout: NativePlacementActions): boolean {
  return !inMore(layout, 'core/composer.reference-file') || !inMore(layout, 'core/composer.reference-session') ||
    layout.orders.some((order: string[]) =>
      order.includes('core/composer.reference-file') || order.includes('core/composer.reference-session'));
}

export function composerAttachmentChoices(session: ComposerOverlaySession, surface: ComposerAttachmentSurface,
  layout: NativePlacementActions, modelAvailable: boolean, expandAvailable: boolean, dictationAvailable: boolean): ComposerChoice[] {
  const model = session.owner;
  if (model.demo) {
    return [new ComposerChoice(session, 'demo_annotate', tr('image_editor_demo_entry'), $r('sys.symbol.paintbrush_pointed'))];
  }
  const local = [new ComposerChoice(session, 'photos', tr('photos'), Symbols.apps),
    new ComposerChoice(session, 'files', tr('files'), Symbols.document)];
  if (surface === 'local') return local;
  const groups = new Map<string, ComposerChoice[]>();
  if (surface === 'tools' && inMore(layout, 'core/composer.open-attachments')) {
    groups.set('core/composer.open-attachments', [
      new ComposerChoice(session, 'open-attachments', tr('attach'), Symbols.plus)
    ]);
  } else {
    if (inMore(layout, 'core/composer.attach-local')) groups.set('core/composer.attach-local', local);
    groups.set('context', [
      new ComposerChoice(session, 'knowledge', tr('knowledge'), Symbols.document),
      new ComposerChoice(session, 'todo', tr('todos'), Symbols.calendar),
      new ComposerChoice(session, 'inbox', tr('inbox'), Symbols.inbox),
    ]);
    if (NativeVisionTools.isOcrSupported()) {
      groups.set('ocr', [new ComposerChoice(session, 'ocr', tr('vision_ocr_extract'), Symbols.document)]);
    }
    if (NativeVisionTools.isDocScanSupported()) {
      groups.set('doc_scan', [new ComposerChoice(session, 'doc_scan', tr('vision_scan_document'), Symbols.document)]);
    }
  }
  if (surface !== 'attachment-submenu') {
    if (typeof model.canAskOnTheSide === 'function' && model.canAskOnTheSide(model.selected)) {
      groups.set('ask_side', [new ComposerChoice(session, 'ask_side', tr('ask_on_side'), Symbols.persona)]);
    }
    if (!separateReferenceChoices(layout)) {
      groups.set('mention', [new ComposerChoice(session, 'mention', tr('mention_menu_action'), Symbols.agents)]);
    } else {
      if (model.selected.kind === 'conversation' || model.chatCollaborationRolesEnabled()) {
        groups.set('mention', [new ComposerChoice(session, 'mention', tr('mention_menu_action'), Symbols.agents)]);
      }
      const fileKey = 'core/composer.reference-file', sessionKey = 'core/composer.reference-session';
      if (inMore(layout, fileKey)) {
        groups.set(fileKey, [new ComposerChoice(session, fileKey, tr('conversation_layout_reference_file'), Symbols.document)]);
      }
      if (inMore(layout, sessionKey)) {
        groups.set(sessionKey, [new ComposerChoice(session, sessionKey, tr('conversation_layout_reference_session'), Symbols.agents)]);
      }
    }
    if (inMore(layout, 'core/composer.model') && modelAvailable) {
      groups.set('core/composer.model', [new ComposerChoice(session, 'core/composer.model', tr('model'), Symbols.agents)]);
    }
    if (dictationAvailable && inMore(layout, 'module/voice/dictation')) {
      groups.set('module/voice/dictation', [new ComposerChoice(session, 'module/voice/dictation', tr('phone_chat_dictation'), $r('sys.symbol.mic'))]);
    }
    if (inMore(layout, 'core/composer.expand') && expandAvailable) {
      groups.set('core/composer.expand', [new ComposerChoice(session, 'core/composer.expand',
        tr('phone_chat_expand_editor'), $r('sys.symbol.arrow_up_left_and_arrow_down_right'))]);
    }
  }
  // The existing attachment menu orders OCR and Scan after references.
  const ids = Array.from(groups.keys()).filter((id: string) => id !== 'ocr' && id !== 'doc_scan');
  if (groups.has('ocr')) ids.push('ocr');
  if (groups.has('doc_scan')) ids.push('doc_scan');
  const choices: ComposerChoice[] = [];
  for (const id of nativeActionOrder(ids, layout)) choices.push(...groups.get(id)!);
  return choices;
}

@ComponentV2
export struct ComposerAttachmentLauncher {
  @Require @Param actionSize: number;
  @Require @Param label: string;
  @Param launcherEnabled: boolean = true;
  @Param bindLongPress: boolean = false;
  @Param attachmentShown: boolean = false;
  @Param actionsShown: boolean = false;
  @Param attachmentOptions: MenuOptions | undefined = undefined;
  @Param actionsOptions: ContextMenuOptions | undefined = undefined;
  @Event onOpen: (event: ClickEvent) => void = () => {};
  @Event onLongPress: () => void = () => {};
  @BuilderParam glyph: () => void;
  @BuilderParam menu: () => void;

  build() {
    if (this.bindLongPress) {
      Button({ type: ButtonType.Circle }) { this.glyph() }
        .attributeModifier(ButtonStyles.quiet).width(this.actionSize).height(this.actionSize).padding(0)
        .responseRegion(ButtonStyles.touchRegion(this.actionSize)).accessibilityText(this.label)
        .enabled(this.launcherEnabled).onClick(this.onOpen).id('chat.attach')
        .bindMenu(this.attachmentShown, this.menu, this.attachmentOptions)
        .parallelGesture(LongPressGesture().onAction(() => this.onLongPress()))
        .bindContextMenu(this.actionsShown, this.menu, this.actionsOptions)
    } else {
      Button({ type: ButtonType.Circle }) { this.glyph() }
        .attributeModifier(ButtonStyles.quiet).width(this.actionSize).height(this.actionSize).padding(0)
        .responseRegion(ButtonStyles.touchRegion(this.actionSize)).accessibilityText(this.label)
        .enabled(this.launcherEnabled).onClick(this.onOpen).id('chat.attach')
        .bindMenu(this.attachmentShown, this.menu, this.attachmentOptions)
    }
  }
}

@ComponentV2
export struct ComposerPinnedTools {
  @Require @Param ordered: string[];
  @Require @Param actionSize: number;
  @Require @Param ink: ResourceColor;
  @Param modelAvailable: boolean = false;
  @Param expandAvailable: boolean = false;
  @Param dictationAvailable: boolean = false;
  @Param attachmentsEnabled: boolean = false;
  @Param referencesEnabled: boolean = false;
  @Param showExtraTools: boolean = true;
  @BuilderParam attachments: () => void;
  @BuilderParam model: () => void;
  @BuilderParam dictation: () => void;
  @BuilderParam expand: () => void;
  @Event onPick: (id: string, event: ClickEvent) => void = () => {};

  @Computed get visibleTools(): string[] {
    return this.ordered.filter((id: string) => {
      switch (id) {
        case 'core/composer.open-attachments': return true;
        case 'core/composer.model': return this.modelAvailable;
        case 'module/voice/dictation': return this.dictationAvailable;
        case 'core/composer.expand': return this.expandAvailable;
        case 'core/composer.attach-local':
        case 'core/composer.reference-file':
        case 'core/composer.reference-session':
          return this.showExtraTools;
        default: return false;
      }
    });
  }

  @Builder shortcut(id: string, label: string, symbol: Resource) {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph(symbol).fontSize(Tokens.symbolFont).fontColor([this.ink])
    }.attributeModifier(ButtonStyles.quiet).width(this.actionSize).height(this.actionSize).padding(0)
      .responseRegion(ButtonStyles.touchRegion(this.actionSize))
      .enabled(id === 'core/composer.attach-local' ? this.attachmentsEnabled : this.referencesEnabled)
      .accessibilityText(tr(label)).bindTips(tr(label)).id('chat.composer.tool.' + id)
      .onClick((event: ClickEvent) => this.onPick(id, event))
  }

  build() {
    Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
      ForEach(this.visibleTools, (id: string) => {
        if (id === 'core/composer.open-attachments') this.attachments()
        else if (id === 'core/composer.model') {
          Row() { this.model() }.constraintSize({ maxWidth: '50%' })
        } else if (id === 'module/voice/dictation') this.dictation()
        else if (id === 'core/composer.expand') this.expand()
        else if (id === 'core/composer.attach-local')
          this.shortcut(id, 'conversation_layout_attach_local', Symbols.document)
        else if (id === 'core/composer.reference-file')
          this.shortcut(id, 'conversation_layout_reference_file', Symbols.document)
        else if (id === 'core/composer.reference-session')
          this.shortcut(id, 'conversation_layout_reference_session', Symbols.agents)
      }, (id: string) => id)
      if (!this.ordered.includes('core/composer.open-attachments')) this.attachments()
    }.width('100%')
  }
}

function composerChoiceID(choice: ComposerChoice): string {
  return choice.key === 'demo_annotate' ? 'chat.attach.demo_annotate' : 'chat.attachment.choice.' + choice.key;
}

@ComponentV2
export struct ComposerAttachmentChoiceList {
  @Require @Param choices: ComposerChoice[];
  @Require @Param widthVp: number;
  @Require @Param heightVp: number;
  @Event isChoiceEnabled: (choice: ComposerChoice) => boolean = () => false;
  @Event choose: (choice: ComposerChoice) => void = () => {};
  @Event onHeight: (choice: ComposerChoice, index: number, height: number) => void = () => {};
  @Local private environment: NativeEnvironment = nativeEnvironment;

  build() {
    List() {
      ForEach(this.choices, (choice: ComposerChoice, index: number) => {
        ListItem() {
          Row({ space: Tokens.inset }) {
            if (choice.symbol) SymbolGlyph(choice.symbol).fontSize(Tokens.cappedFontVp('bodyUi', this.environment.fontScale, this.environment.isCompactSlab)).fontColor([Colors.link]).width(Tokens.symbol)
            Text(choice.title)
              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink).layoutWeight(1)
          }.constraintSize({ minHeight: Tokens.input }).padding({ left: Tokens.page, right: Tokens.page, top: Tokens.gap, bottom: Tokens.gap }).width('100%')
            .onAreaChange((_old: Area, area: Area) => this.onHeight(choice, index, Number(area.height)))
        }.enabled(this.isChoiceEnabled(choice)).onClick(() => this.choose(choice)).attributeModifier(choice)
          .id(composerChoiceID(choice))
      }, (choice: ComposerChoice) => choice.session.id + ':' + choice.key)
    }.width(this.widthVp).height(this.heightVp).scrollBar(BarState.Auto)
      .divider({ strokeWidth: Tokens.divider, startMargin: Tokens.page, endMargin: Tokens.page, color: Colors.divider })
  }
}

@ComponentV2
export struct ComposerAttachmentChoicesMenu {
  @Require @Param choices: ComposerChoice[];
  @Event isChoiceEnabled: (choice: ComposerChoice) => boolean = () => false;
  @Event choose: (choice: ComposerChoice) => void = () => {};

  build() {
    Menu() {
      ForEach(this.choices, (choice: ComposerChoice) => {
        MenuItem({ content: choice.title, symbolStartIcon: choice.symbol ? new SymbolGlyphModifier(choice.symbol) : undefined })
          .constraintSize({ minHeight: Tokens.touch }).enabled(this.isChoiceEnabled(choice)).onClick(() => this.choose(choice))
          .id(composerChoiceID(choice))
      }, (choice: ComposerChoice) => choice.session.id + ':' + choice.key)
    }
  }
}
