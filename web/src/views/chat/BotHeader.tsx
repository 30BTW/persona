// What a bot's chat adds to the chat header (#50239): the bot's face and its name over the chat's own, so the header
// says which bot and which of its chats this is. Loaded for a session with `bot` only (ChatView.tsx).
import { t } from "../../i18n";
import { type AgentSession, useAgentRows } from "../../lib/agents";
import { botChatTarget, listedChatTitle } from "../../lib/bot-chats";
import { botRowOf, botStateName, hasTwin } from "../../lib/bot-rows";
import type { Session } from "../../lib/types";
import { AgentAvatar } from "../agents/AgentAvatar";

export { botRowOf };

/** The chat's name under its bot's: a Home Chat nobody named is titled after the bot, so it is named for what it is, and
 *  another chat nobody named goes by what the bot's list calls it, once that was read. */
export const botChatTitle = (session: Session, title: string) => (session.bot?.untitled ? listedChatTitle(session.machine_id, session.bot.id, session.session_id) || title : session.bot?.home && title.trim() === (session.bot.name ?? "").trim() ? t("bot-chats.home") : title);

/** The header action that lists the bot's chats; none while the hub cannot list them. */
export const botChatsAction = (row: AgentSession | undefined) => (botChatTarget(row) ? { menuKey: "bot-chats", label: t("bot-chats.action"), testId: "bot-chats-action" } : undefined);

export function BotFace({ row, machineName }: { row: AgentSession; machineName: string }) {
  const where = t("chat-chatview.agent_device", { device: row.bot?.machineName || machineName });
  return <span data-chat-bot-face role="img" aria-label={where} title={where} className="mr-2 inline-flex shrink-0"><AgentAvatar s={row} size={26} /></span>;
}

export function BotEyebrow({ session, row, machineName }: { session: Session; row?: AgentSession; machineName: string }) {
  const twin = useAgentRows((rows) => Boolean(row && hasTwin(rows, row)));
  const name = row?.title || session.bot?.name || t("lib-agents.bot");
  const state = row?.bot?.status;
  const computer = twin ? row?.bot?.machineName || machineName : "";
  const facts = [computer, state === "paused" || state === "unavailable" ? botStateName(state) : ""].filter(Boolean);
  return (
    <p data-chat-bot title={[name, ...facts].join(" · ")} className="flex min-w-0 items-baseline gap-1 text-label text-ink-2">
      {/* where there is no room for both (large text on a phone), the name stays and its facts give way */}
      <span className="max-w-full shrink-0 truncate font-medium">{name}</span>
      {facts.map((fact) => <span key={fact} className="min-w-0 truncate text-ink-3"><span aria-hidden>· </span>{fact}</span>)}
    </p>
  );
}
