import { IconButton } from "../../ui/atoms";
import type { ChatHeaderAction } from "./conversation-header-placements";

/** The managed toolbar slot. Its host supplies the resolved action and handles selection. */
export function ChatHeaderActions({ action }: { action: ChatHeaderAction | undefined }) {
  return action && <IconButton icon={action.icon} label={action.label} pressed={action.checked} onClick={action.onSelect} />;
}
