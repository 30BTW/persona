import { resolveUIPlacementBuckets, entryIn, harmonyPlacementRows, harmonyPlacementScope, nativePlacementActions, placementBindingOperations,
  placementResetPatch, placementVisibilityPatch, projectUIPlacements, scopedOverride } from './UIPlacementProjection';
import type { NativePlacementActions, UIPlacementChoice, UIPlacementFormFactor, UIPlacementOption, UIPlacementRegion, UIPlacementRow } from './UIPlacementProjection';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';
import type { UIPlacementEditorStatus } from './UIPlacementReads';
import type { UIPlacementEntryChoices, UIPlacementOp, UIPlacementPatch, UIPlacementTarget, UIPlacementVisibility } from '../models/UIPlacementsWire';

export type ConversationHeaderAction = 'core/conversation.new-chat' | 'core/conversation.share' |
  'core/conversation.ask-on-side' | 'core/conversation.export' | 'core/conversation.topics' |
  'core/conversation.files' | 'core/conversation.terminal';

export interface ConversationHeaderBinding {
  id: ConversationHeaderAction;
  menuID: string;
  label: string;
  compactOnly: boolean;
  defaultVisibility: UIPlacementVisibility;
}

export const NEW_CHAT_PLACEMENT: ConversationHeaderAction = 'core/conversation.new-chat';
export const TOPICS_PLACEMENT: ConversationHeaderAction = 'core/conversation.topics';

const headerID = 'core/conversation.header';
const HEADER_ACTIONS: readonly ConversationHeaderBinding[] = [
  { id: NEW_CHAT_PLACEMENT, menuID: 'chat.actions.new_chat', label: 'new_chat', compactOnly: false, defaultVisibility: 'pinned' },
  { id: 'core/conversation.share', menuID: 'chat.actions.share', label: 'assistant_share_title', compactOnly: false, defaultVisibility: 'more' },
  { id: 'core/conversation.ask-on-side', menuID: 'chat.actions.ask_side', label: 'ask_on_side', compactOnly: false, defaultVisibility: 'more' },
  { id: 'core/conversation.export', menuID: 'chat.actions.export', label: 'export_chat', compactOnly: false, defaultVisibility: 'more' },
  { id: TOPICS_PLACEMENT, menuID: 'chat.actions.topics', label: 'topics_title', compactOnly: false, defaultVisibility: 'more' },
  { id: 'core/conversation.files', menuID: 'session.mode.files', label: 'files', compactOnly: true, defaultVisibility: 'more' },
  { id: 'core/conversation.terminal', menuID: 'session.mode.terminal', label: 'terminal', compactOnly: true, defaultVisibility: 'more' },
];

export function conversationHeaderBinding(menuID: string): ConversationHeaderBinding | undefined {
  return HEADER_ACTIONS.find((action: ConversationHeaderBinding) => action.menuID === menuID);
}

function headerActions(formFactor: UIPlacementFormFactor): ConversationHeaderBinding[] {
  return HEADER_ACTIONS.filter((action: ConversationHeaderBinding) => formFactor === 'compact' || !action.compactOnly);
}

function headerRegion(actions: ConversationHeaderBinding[]): UIPlacementRegion {
  return { id: headerID, entries: actions.map((action: ConversationHeaderBinding) => action.id), variants: [] };
}

export interface ConversationHeaderLayout {
  // Defaults cover entries that were already shown natively before the Hub accepted a binding.
  visibility: Map<ConversationHeaderAction, UIPlacementVisibility>;
  pinned: ConversationHeaderAction[];
  limit: number;
}

export function conversationHeaderLayout(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  persona: boolean = false): ConversationHeaderLayout {
  const actions = headerActions(formFactor);
  const projection = read ? projectUIPlacements(read.layout, read.recommendation, headerRegion(actions), formFactor) : undefined;
  const visibility = new Map<ConversationHeaderAction, UIPlacementVisibility>();
  for (const action of actions) visibility.set(action.id, action.defaultVisibility);
  const pinned: ConversationHeaderAction[] = [];
  for (const entry of projection?.entries ?? []) {
    const action = actions.find((candidate: ConversationHeaderBinding) => candidate.id === entry.id);
    if (action && entry.visibility) {
      visibility.set(action.id, entry.visibility);
      if (entry.visibility === 'pinned') pinned.push(action.id);
    }
  }
  if (visibility.get(NEW_CHAT_PLACEMENT) === 'pinned' && !pinned.includes(NEW_CHAT_PLACEMENT)) {
    pinned.unshift(NEW_CHAT_PLACEMENT);
  }
  // Keep the default Persona shortcut in the available title space. Agent sessions use More
  // unless pinned, and an explicit visibility choice always takes precedence.
  const share = 'core/conversation.share';
  if (persona && visibility.get(share) === 'more' &&
    (!read || !entryIn(resolveUIPlacementBuckets(headerRegion(actions), formFactor, [], read.layout.overrides), share)?.visibility)) {
    pinned.push(share);
  }
  // These are the additional native title slots available alongside navigation and More.
  const capacity = formFactor === 'compact' ? 1 : 2;
  return { visibility, pinned, limit: Math.min(projection?.limit ?? capacity, capacity) };
}

export function conversationHeaderRows(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  status: UIPlacementEditorStatus): UIPlacementRow[] {
  const actions = headerActions(formFactor);
  return harmonyPlacementRows(read, headerRegion(actions), formFactor, status,
    actions.map((entry: ConversationHeaderBinding) => ({
      id: entry.id, label: entry.label, defaultVisibility: entry.defaultVisibility, fixedOrder: entry.id === NEW_CHAT_PLACEMENT,
    })));
}

export function conversationHeaderPatch(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  id: ConversationHeaderAction, choice: UIPlacementChoice): UIPlacementPatch | undefined {
  return placementVisibilityPatch(read, headerRegion(headerActions(formFactor)), formFactor, id, choice);
}

export type ConversationPlacementSection = 'header' | 'messages' | 'composer';

const messageActions: readonly UIPlacementOption[] = [
  { id: 'core/message.copy', label: 'copy', defaultVisibility: 'more' },
  { id: 'core/message.use-as-context', label: 'use_as_context', defaultVisibility: 'more' },
  { id: 'core/message.translate', label: 'reply_translate', defaultVisibility: 'pinned' },
  { id: 'core/message.turn-usage', label: 'reply_cost_title', defaultVisibility: 'pinned' },
  { id: 'core/message.edit', label: 'edit', defaultVisibility: 'more' },
  { id: 'core/message.star', label: 'star_message', defaultVisibility: 'more' },
  { id: 'core/message.fork', label: 'branch_chat', defaultVisibility: 'more' },
  { id: 'core/message.rewind-conversation', label: 'rewind_to_here', defaultVisibility: 'more' },
  { id: 'core/message.rewind-code', label: 'rewind_code_chat', defaultVisibility: 'more' },
  { id: 'core/message.quote', label: 'chat_lift_quote', defaultVisibility: 'more' },
  { id: 'core/message.forward', label: 'chat_forward_action', defaultVisibility: 'more' },
  { id: 'core/message.select-text', label: 'chat_lift_select', defaultVisibility: 'more' },
];

export const modelID = 'core/composer.model';
const composerActions: readonly UIPlacementOption[] = [
  { id: 'core/composer.open-attachments', label: 'attach', defaultVisibility: 'pinned' },
  { id: modelID, label: 'model', defaultVisibility: 'pinned' },
  { id: 'module/voice/dictation', label: 'phone_chat_dictation', defaultVisibility: 'pinned' },
  { id: 'core/composer.expand', label: 'phone_chat_expand_editor', defaultVisibility: 'pinned' },
  { id: 'core/composer.attach-local', label: 'conversation_layout_attach_local', defaultVisibility: 'more' },
  { id: 'core/composer.reference-file', label: 'conversation_layout_reference_file', defaultVisibility: 'more' },
  { id: 'core/composer.reference-session', label: 'conversation_layout_reference_session', defaultVisibility: 'more' },
];

function actionOptions(section: 'messages' | 'composer'): readonly UIPlacementOption[] {
  return section === 'messages' ? messageActions : composerActions;
}

function placementRegion(section: ConversationPlacementSection, formFactor: UIPlacementFormFactor): UIPlacementRegion {
  if (section === 'header') return headerRegion(headerActions(formFactor));
  return {
    id: section === 'messages' ? 'core/message.footer' : 'core/composer.actions',
    entries: actionOptions(section).map((action: UIPlacementOption) => action.id),
    variants: [],
  };
}

export function conversationActionLayout(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  section: 'messages' | 'composer'): NativePlacementActions {
  return nativePlacementActions(read, placementRegion(section, formFactor), formFactor, actionOptions(section), section === 'messages');
}

export type ComposerModelVariant = 'full' | 'compact';
export type ComposerModelChoice = ComposerModelVariant | 'restore';
export interface ComposerModelEditor {
  variant: ComposerModelVariant;
  choices: ComposerModelChoice[];
}

export function composerModelVariant(layout: NativePlacementActions): ComposerModelVariant {
  return entryIn(layout.presentation, modelID)?.variant === 'compact' ? 'compact' : 'full';
}

export function composerModelEditor(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor): ComposerModelEditor | undefined {
  if (!read?.entryPresentation || !read.recommendation.digest) return undefined;
  const layout = conversationActionLayout(read, formFactor, 'composer');
  const offered = layout.presentation?.entry_choices?.find((entry: UIPlacementEntryChoices) => entry.id === modelID)?.variants;
  if (!Array.isArray(offered)) return undefined;
  const choices: ComposerModelChoice[] = [];
  if (offered.includes('full')) choices.push('full');
  if (offered.includes('compact')) choices.push('compact');
  if (!choices.length) return undefined;
  const local = scopedOverride(read, placementRegion('composer', formFactor), formFactor);
  const variant = entryIn(local, modelID)?.variant;
  if ((variant === 'full' || variant === 'compact') && choices.includes(variant)) choices.push('restore');
  return { variant: composerModelVariant(layout), choices };
}

export function composerModelVariantPatch(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  choice: ComposerModelChoice): UIPlacementPatch | undefined {
  if (!composerModelEditor(read, formFactor)?.choices.includes(choice)) return undefined;
  const region = placementRegion('composer', formFactor);
  const target: UIPlacementTarget = { scope: harmonyPlacementScope(formFactor), region_id: region.id, id: modelID };
  const operations: UIPlacementOp[] = [];
  if (choice === 'restore') {
    operations.push({ op: 'clear_override', target, leaf: 'entry_variant' });
  } else {
    operations.push(...placementBindingOperations(read, region, formFactor, target));
    operations.push({ op: 'set_entry_variant', target, variant: choice });
  }
  return { owner: read.layout.owner, revision: read.layout.revision, operations };
}

export function conversationPlacementRows(read: UIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  status: UIPlacementEditorStatus, section: ConversationPlacementSection): UIPlacementRow[] {
  if (section === 'header') return conversationHeaderRows(read, formFactor, status);
  return harmonyPlacementRows(read, placementRegion(section, formFactor), formFactor, status, actionOptions(section),
    conversationActionLayout(read, formFactor, section));
}

export function conversationPlacementPatch(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  section: ConversationPlacementSection, id: string, choice: UIPlacementChoice): UIPlacementPatch | undefined {
  return placementVisibilityPatch(read, placementRegion(section, formFactor), formFactor, id, choice);
}

export function conversationPlacementReset(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  section: ConversationPlacementSection): UIPlacementPatch | undefined {
  const reset = placementResetPatch(read, placementRegion(section, formFactor), formFactor);
  if (section !== 'composer') return reset;
  const style = composerModelVariantPatch(read, formFactor, 'restore');
  if (!reset) return style;
  if (style) reset.operations.push(...style.operations);
  return reset;
}
