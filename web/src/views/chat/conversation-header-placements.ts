import { t } from "../../i18n";
import { bundledConversationTasks } from "../../lib/ui-placements-legacy-compat";
import { projectUIPlacements, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { uIPlacementScope, type UIPlacementLayout, type UIPlacementRecommendation, type UIPlacementVisibility } from "../../lib/ui-placements-wire";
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

type ConversationTasksPlacements = Record<UIPlacementFormFactor, UIPlacementVisibility>;

export function projectConversationTasks(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation): ConversationTasksPlacements {
  const forFormFactor = (formFactor: UIPlacementFormFactor): UIPlacementVisibility => {
    const region = projectUIPlacements(layout, recommendation, uIPlacementScope(`web:${formFactor}`))
      .find((bucket) => bucket.region_id === "core/conversation.header");
    const tasks = region?.entries?.find((entry) => entry.id === CONVERSATION_TASKS && entry.binding?.hosts.includes("web"));
    if (tasks?.visibility === "pinned" && region?.limit === 0) return "more";
    return tasks?.visibility ?? "hidden";
  };
  return { compact: forFormFactor("compact"), regular: forFormFactor("regular") };
}

export function resolveChatHeaderPlacement(
  logicalWidth: number,
  placement?: ChatHeaderPlacement,
  projected?: ConversationTasksPlacements,
): {
  compact: boolean;
  toolbar?: ChatHeaderAction;
  overflow: ChatHeaderAction[];
} {
  // Keep the original 640 px breakpoint on the header's layout box.
  const compact = logicalWidth > 0 && logicalWidth < 640;
  const formFactor = compact ? "compact" : "regular";
  const visibility = projected?.[formFactor] ?? bundledConversationTasks(formFactor);
  if (!placement || visibility === "hidden") return { compact, overflow: [] };
  const { id, checked, onSelect } = placement;
  const { label, icon } = placements[id];
  const action: ChatHeaderAction = { key: id, label: label(), icon, checked, onSelect: () => onSelect(id) };
  return visibility === "more" ? { compact, overflow: [action] } : { compact, toolbar: action, overflow: [] };
}
