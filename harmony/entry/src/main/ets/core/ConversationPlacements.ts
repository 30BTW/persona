import { projectUIPlacements } from './UIPlacementProjection';
import type { UIPlacementFormFactor, UIPlacementRegion } from './UIPlacementProjection';
import type { PublicUIPlacementRead } from './UIPlacementsLegacyCompat';
import type { UIPlacementEntry } from '../models/UIPlacementsWire';

const TOPICS: string = 'core/conversation.topics';
export const CONVERSATION_TOPICS_MENU_ID: string = 'chat.actions.topics';

const CONVERSATION_HEADER: UIPlacementRegion = {
  id: 'core/conversation.header',
  entries: [TOPICS],
  variants: [],
};

export function showsConversationTopics(read: PublicUIPlacementRead | undefined, formFactor: UIPlacementFormFactor): boolean {
  if (!read) return true;
  const projection = projectUIPlacements(read.layout, read.recommendation, CONVERSATION_HEADER, formFactor);
  const topics = projection.entries?.find((entry: UIPlacementEntry) => entry.id === TOPICS);
  // The native action has one slot in More. Both visible intents use that slot.
  return topics?.visibility !== 'hidden';
}
