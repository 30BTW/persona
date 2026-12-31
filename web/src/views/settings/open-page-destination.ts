import { t } from "../../i18n";
import { activeConversation, extensionDestination } from "../../lib/extension-navigation";
import { shownManager } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { getState, refreshAssistant } from "../../lib/store";
import { toast } from "../../ui/atoms";

// HTTP and native pages share the same current-assistant check. Never ask the extension to resolve an ID.
export function openPageDestination(target: string, current: () => boolean): Promise<boolean> | undefined {
  const destination = extensionDestination(target);
  if (destination === undefined) return undefined;
  if (!destination) {
    toast(t("ui-assistantcard.cannot_open"), "error");
    return Promise.resolve(false);
  }
  if (destination.page === "knowledge-entry") {
    navigate({ name: "kb", kind: destination.kind, id: destination.id });
    return Promise.resolve(true);
  }
  const assistant = shownManager();
  return refreshAssistant({ coalesce: true }).catch(() => false).then(loaded => {
    if (!current() || assistant !== shownManager()) return false;
    if (!loaded || !activeConversation(getState().assistant, destination.id)) {
      toast(t("chat-chatview.session_gone_placeholder"), "error");
      return false;
    }
    navigate({ name: "persona", sid: destination.id });
    return true;
  });
}
