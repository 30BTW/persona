import { t } from "../i18n";
import { useBotChatShut } from "../lib/bot-shut";
import { navigate } from "../lib/router";
import { Button, IconButton } from "../ui/atoms";
import { BlockedBot, useBlockedBotName } from "./chat/BlockedBot";

/** A deleted chat has no transcript or send controls, including when opened through an old link. Nor has a chat of a bot kept
 *  to Orca (`mid` / `sid`, lib/bot-shut.ts), which is still there: its page says so, with what was left unsent here. */
export function DeletedConversation({ mid = "", sid = "", onToggleSidebar, onClose }: { mid?: string; sid?: string; onToggleSidebar?: () => void; onClose?: () => void }) {
  const blocked = useBotChatShut(mid, sid), bot = useBlockedBotName(mid, sid);
  return <div className="flex h-full min-h-0 flex-col">
    <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
      {onToggleSidebar && <IconButton icon="sidebar" label={t("assistant-history.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
      <h1 className="min-w-0 flex-1 truncate text-sm leading-normal font-semibold text-ink">{blocked ? bot : t("conversation-delete.deleted_title")}</h1>
      {onClose && <IconButton icon="x" label={t("ui-atoms.close")} onClick={onClose} />}
    </header>
    {blocked ? <BlockedBot mid={mid} sid={sid} /> : <div role="status" className="flex flex-1 flex-col items-center justify-center gap-3 px-5 text-center">
      <p className="text-meta text-ink-2">{t("conversation-delete.deleted_body")}</p>
      <Button onClick={() => navigate({ name: "history" })}>{t("conversation-delete.all_chats")}</Button>
    </div>}
  </div>;
}
