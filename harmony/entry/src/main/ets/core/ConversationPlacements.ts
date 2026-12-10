import { harmonyPlacementScope, projectUIPlacements, resolveUIPlacementBuckets } from './UIPlacementProjection';
import type { UIPlacementFormFactor, UIPlacementRegion } from './UIPlacementProjection';
import type { UIPlacementEditorStatus } from './UIPlacementReads';
import type { PublicUIPlacementRead } from './UIPlacementsLegacyCompat';
import { parseUIPlacementVisibility } from '../models/UIPlacementsWire';
import type { UIPlacementBucket, UIPlacementEntry, UIPlacementOp, UIPlacementPatch, UIPlacementTarget } from '../models/UIPlacementsWire';

const TOPICS: string = 'core/conversation.topics';
export const CONVERSATION_TOPICS_MENU_ID: string = 'chat.actions.topics';
export type ConversationTopicsEdit = 'more' | 'hidden' | 'restore';

export interface ConversationTopicsEditorState {
  shown: boolean;
  canEdit: boolean;
  canRestore: boolean;
  status: UIPlacementEditorStatus;
}

const CONVERSATION_HEADER: UIPlacementRegion = {
  id: 'core/conversation.header',
  entries: [TOPICS],
  variants: [],
};

function topicsEntry(bucket: UIPlacementBucket | undefined): UIPlacementEntry | undefined {
  const entries = bucket?.entries;
  return Array.isArray(entries) ? entries.find((entry: UIPlacementEntry) => entry?.id === TOPICS) : undefined;
}

export function showsConversationTopics(read: PublicUIPlacementRead | undefined, formFactor: UIPlacementFormFactor): boolean {
  if (!read) return true;
  const projection = projectUIPlacements(read.layout, read.recommendation, CONVERSATION_HEADER, formFactor);
  // The native action has one slot in More. Both visible intents use that slot.
  return topicsEntry(projection)?.visibility !== 'hidden';
}

export function canEditConversationTopics(read: PublicUIPlacementRead, formFactor: UIPlacementFormFactor): boolean {
  const recommended = resolveUIPlacementBuckets(CONVERSATION_HEADER, formFactor, read.recommendation.baseline);
  return typeof read.recommendation.digest === 'string' && !!read.recommendation.digest &&
    topicsEntry(recommended)?.binding?.hosts.includes('harmony') === true;
}

export function hasConversationTopicsOverride(read: PublicUIPlacementRead, formFactor: UIPlacementFormFactor): boolean {
  const scope = harmonyPlacementScope(formFactor);
  const bucket = read.layout.overrides.find((layer: UIPlacementBucket) =>
    layer?.scope === scope && layer.region_id === CONVERSATION_HEADER.id);
  const visibility = topicsEntry(bucket)?.visibility;
  return visibility !== undefined && typeof parseUIPlacementVisibility(visibility) === 'string';
}

export function conversationTopicsEditor(read: PublicUIPlacementRead | undefined, formFactor: UIPlacementFormFactor,
  status: UIPlacementEditorStatus): ConversationTopicsEditorState {
  const fresh = status === 'ready' || status === 'conflict' || status === 'failed';
  const canEdit = !!read && fresh && canEditConversationTopics(read, formFactor);
  return {
    shown: showsConversationTopics(read, formFactor),
    canEdit,
    canRestore: canEdit && !!read && hasConversationTopicsOverride(read, formFactor),
    status: fresh && !canEdit ? 'legacy' : status,
  };
}

export function conversationTopicsPatch(read: PublicUIPlacementRead, formFactor: UIPlacementFormFactor,
  edit: ConversationTopicsEdit): UIPlacementPatch | undefined {
  if (!canEditConversationTopics(read, formFactor)) return undefined;
  const target: UIPlacementTarget = { scope: harmonyPlacementScope(formFactor), region_id: CONVERSATION_HEADER.id, id: TOPICS };
  const revision = read.layout.revision;
  const operations: UIPlacementOp[] = [];
  if (edit === 'restore') {
    if (!hasConversationTopicsOverride(read, formFactor)) return undefined;
    operations.push({ op: 'clear_override', target, leaf: 'visibility' });
  } else {
    const accepted = resolveUIPlacementBuckets(CONVERSATION_HEADER, formFactor, read.layout.baseline, read.layout.overrides);
    if (!topicsEntry(accepted)?.binding?.hosts.includes('harmony')) {
      // The explicit visibility choice also confirms this entry's native binding in this scope.
      operations.push({ op: 'adopt_recommendation', revision, recommendation_digest: read.recommendation.digest,
        confirmed: [{ target, leaf: 'binding' }] });
    }
    operations.push({ op: 'set_visibility', target, visibility: edit });
  }
  return { owner: read.layout.owner, revision, operations };
}
