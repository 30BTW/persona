// Over the answers of a question card on a bot's chat that is closed (#50239): that the answer goes to the bot's Home Chat
// and not to that one. Wherever the card is (the chat's page, the Home Chat's, the Inbox) it goes by the chat's own row, by
// computer and session, kept current. On the chat's page the way there is in the bar under the header
// (SessionRelationBar.tsx). Only words: what is picked, typed and sent stays as it is.
import { useContext, useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { useAgentRows } from "../../lib/agents";
import { botChatTarget, botTargetKey, fetchBotChats, type BotChatTarget } from "../../lib/bot-chats";
import { answerHome, quietSince, watchBotSends } from "../../lib/bot-home";
import { botRowOf } from "../../lib/bot-rows";
import { isTransient } from "../../lib/ops";
import { useRuntimeSession } from "../../lib/runtime-session";
import { useStore } from "../../lib/store";
import type { Interaction } from "../../lib/types";
import { ApprovalHostChat } from "./chat-context";

const AGAIN_MS = 5_000;

/** Whether Orca itself has the chat closed. Its list of the bot's chats is read there on each request, while the chat's
 *  row follows a second or more later. Read anew whenever that may have changed (`since` names the time; undefined while
 *  there is nothing to ask), and only what was asked since then counts. No answer is no. */
function useClosedInOrca(target: BotChatTarget | undefined, sid: string, since: string | undefined): boolean {
  const bot = target && since !== undefined ? botTargetKey(target) : "";
  const ask = useMemo(() => ({ bot, sid, since }), [bot, sid, since]);
  const [closed, setClosed] = useState<object>();
  useEffect(() => {
    if (!ask.bot) return;
    const [machineId, botId, rowId] = JSON.parse(ask.bot) as [string, string, string];
    const gone = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const read = () => fetchBotChats({ machineId, botId, rowId }, gone.signal).then(
      ({ chats }) => { if (!gone.signal.aborted && chats.some((c) => c.sessionId === ask.sid && c.closed)) setClosed(ask); },
      (e) => { if (!gone.signal.aborted && isTransient(e)) timer = setTimeout(() => void read(), AGAIN_MS); },
    );
    void read();
    return () => { gone.abort(); clearTimeout(timer); };
  }, [ask]);
  return Boolean(bot) && closed === ask;
}

export function BotAnswerPlace({ ix }: { ix: Interaction }) {
  const { machine_id: mid, session_id: sid } = ix;
  const page = useContext(ApprovalHostChat);
  // the chat's own page reads its row already (ChatView); anywhere else no list has a closed chat's
  const { session } = useRuntimeSession(mid, sid, !(page?.mid === mid && page.sid === sid));
  const machine = useStore((s) => s.machines.find((m) => m.id === mid));
  const home = useAgentRows((rows) => session && answerHome(session, rows, machine));
  const row = useAgentRows((rows) => botRowOf(rows, session));
  const quiet = useSyncExternalStore(watchBotSends, () => quietSince(mid, sid));
  const closed = useClosedInOrca(botChatTarget(row), sid, home && quiet !== undefined ? `${home} ${quiet}` : undefined);
  if (!closed) return null;
  return <p role="status" data-bot-answer-place className="mb-2 text-label leading-snug break-words text-ink-2">{t("bot-chats.answers_home", { bot: ix.bot?.name || t("lib-agents.bot") })}</p>;
}
