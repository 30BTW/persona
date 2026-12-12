import { useSyncExternalStore } from "react";
import { t } from "../../i18n";
import type { ExtensionConversation } from "../../lib/extension-conversation";
import { PanelHeader } from "../../ui/PanelHeader";

export default function ExtensionConversationPanel({ conversation, onClose }: {
  conversation: ExtensionConversation;
  onClose: () => void;
}) {
  const { draft } = useSyncExternalStore(conversation.subscribe, conversation.getSnapshot);
  return <>
    <PanelHeader icon="sideSessions" title={t("sidepanel.inbox_chat")} onClose={onClose} />
    <label className="flex flex-col gap-2 p-4 text-meta text-ink-2">
      {t("sidepanel.local_draft")}
      <textarea className="rounded-control bg-field p-3 text-ink" rows={4} value={draft} onChange={(event) => conversation.setDraft(event.target.value)} />
    </label>
  </>;
}
