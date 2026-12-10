import { t } from "../../i18n";
import type { IconName } from "../../ui/icons";

export const CONVERSATION_TASKS = "core/conversation.tasks";

const placements = {
  [CONVERSATION_TASKS]: { label: () => t("sidepanel.conversation_tasks"), icon: "todo" },
} as const;

export type PlacementID = keyof typeof placements;

export interface ChatHeaderPlacement {
  id: PlacementID;
  checked: boolean;
  onSelect: (id: PlacementID) => void;
}

export interface ChatHeaderAction {
  key: PlacementID;
  label: string;
  icon: IconName;
  checked: boolean;
  onSelect: () => void;
}

export function resolveChatHeaderPlacement(logicalWidth: number, placement?: ChatHeaderPlacement): {
  compact: boolean;
  toolbar?: ChatHeaderAction;
  overflow: ChatHeaderAction[];
} {
  // Keep the original 640 px breakpoint on the header's layout box.
  const compact = logicalWidth > 0 && logicalWidth < 640;
  if (!placement) return { compact, overflow: [] };
  const { id, checked, onSelect } = placement;
  const { label, icon } = placements[id];
  const action: ChatHeaderAction = { key: id, label: label(), icon, checked, onSelect: () => onSelect(id) };
  return compact ? { compact, overflow: [action] } : { compact, toolbar: action, overflow: [] };
}
