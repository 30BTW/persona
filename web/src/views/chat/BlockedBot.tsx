// What stands in place of a bot's chat, or of its own page, while its owner keeps the bot to Orca (lib/bot-blocked.ts):
// what to do in one line, and what was typed or left unsent here, to copy. Nothing is read, sent or opened from it. The
// view it replaces is gone with its subscription, dialogs and box, and comes back when the hub says the bot is open.
import { useCallback, useEffect, useState } from "react";
import { t } from "../../i18n";
import { agentPath } from "../../lib/agent-more";
import { personalAgentDraftKey, refreshAgentSessions, useAgentRows, type AgentSession, type Outgoing } from "../../lib/agents";
import { api } from "../../lib/api";
import { botIn, isRow } from "../../lib/bot-blocked";
import { again, botNews, shut, useShut } from "../../lib/bot-shut";
import { handledInApp } from "../../lib/bot-rows";
import { storedPageDraft } from "../../lib/drafts";
import { entryReason, outboxKey, type OutboxEntry } from "../../lib/outbox";
import { exactSession } from "../../lib/runtime-session";
import { applyCompleteSessions, getSession, useStore } from "../../lib/store";
import { parseUserText } from "../../lib/turns";
import { Button, copyText, IconButton } from "../../ui/atoms";
import { Empty } from "../../ui/Empty";

interface Kept { id: string; text: string; note?: string }
const NONE: OutboxEntry[] = [];

/** The words left here: what is in the box, then each message this device could not see arrive. One whose outcome nobody
 *  knows says that, never that it was not sent, and goes when its receipt says that the computer has it. */
function useKept(mid: string, sid: string, row: string, out: readonly Outgoing[]): Kept[] {
  const key = outboxKey(mid, sid);
  const failed = useStore((s) => s.outbox[key] ?? NONE).filter((e) => e.state !== "sent" && !e.delivered);
  const uncertain = t("bot-chats.blocked_uncertain");
  return [
    { id: "draft", text: storedPageDraft(row ? personalAgentDraftKey(row) : key) },
    ...failed.map((e) => ({ id: e.id, text: parseUserText(e.text).text, note: e.state !== "failed" || e.inDoubt || (!e.newId && !e.code) ? uncertain : entryReason(e) })),
    ...out.filter((o) => o.status !== "sent").map((o) => ({ id: o.clientId, text: o.text, note: o.status === "failed" && o.error ? o.error : uncertain })),
  ].filter((k) => k.text.trim());
}

/** The bot's name for the header over it: by its id on its computer, as the chat's own row is gone and another bot can
 *  have the name. */
export function useBlockedBotName(mid: string, sid: string): string {
  const bot = useShut(() => botIn(shut.get(`${mid}/${sid}`)));
  const listed = useAgentRows((rows) => rows.find(({ bot: b }) => b?.botId && bot === `${b.machineId}/${b.botId}`)?.title);
  const known = useStore(() => getSession(mid, sid)?.bot?.name);
  return listed || known || t("lib-agents.bot");
}

const NOTHING: readonly Outgoing[] = [];
/** Under the header of the page it is on. `row`: the bot's own page, which a row without a chat opens, and what it sent
 *  (`out`). */
export function BlockedBot({ mid = "", sid = "", row = "", out = NOTHING }: { mid?: string; sid?: string; row?: string; out?: readonly Outgoing[] }) {
  const kept = useKept(mid, sid, row, out);
  const open = useShut(() => again.has(`${mid}/${sid}`));
  const [busy, setBusy] = useState(false);
  // the bot's rows say whether it is open, the chat's own row whether the chat is: reading them asks for nothing in it
  const retry = useCallback(async () => {
    setBusy(true);
    try {
      await refreshAgentSessions();
      // by the id of the row that said so, as the list can have it on a page that is not loaded
      const of = botIn(shut.get(`${mid}/${sid}`)), own = row || (of && [...shut].find(([what, bot]) => botIn(bot) === of && isRow(what))?.[0]);
      const told = own && (await api<{ session: AgentSession }>(agentPath(own)).catch(() => undefined))?.session;
      if (told) botNews({ rows: [told] });
      const found = sid ? await exactSession(mid, sid) : undefined;
      if (found) { botNews({ chats: [found] }); applyCompleteSessions([found]); }
    } catch {
      // still refused, or out of reach: it stays as it is
    } finally {
      setBusy(false);
    }
  }, [mid, sid, row]);
  // once its bot is open again a chat only waits for a row of its own, also when that was before this was drawn. Of a bot that
  // no row called blocked, nothing says that it is open.
  useEffect(() => { if (open) void retry(); }, [open, retry]);
  return (
    <div data-bot-blocked className="flex min-h-0 flex-1 flex-col overflow-y-auto px-5 pb-6">
      <div role="status" className="flex flex-1 flex-col justify-center py-6">
        <Empty icon="monitor" title={handledInApp()} detail={t("bot-chats.blocked_detail")} action={<Button busy={busy} onClick={retry}>{t("bot-chats.try_again")}</Button>} />
      </div>
      {kept.length > 0 && (
        <section data-bot-kept aria-label={t("bot-chats.blocked_kept")} className="mx-auto flex w-full max-w-[560px] shrink-0 flex-col gap-2">
          <h2 className="text-label font-medium text-ink-2">{t("bot-chats.blocked_kept")}</h2>
          <p className="text-xs text-ink-3">{t("bot-chats.blocked_kept_hint")}</p>
          <ul className="flex flex-col gap-2">
            {kept.map((k) => (
              <li key={k.id} className="flex min-w-0 items-start gap-2 rounded-control bg-inset px-3 py-2.5">
                <div className="min-w-0 flex-1">
                  <p className="max-h-40 overflow-y-auto text-meta leading-snug whitespace-pre-wrap text-ink [overflow-wrap:anywhere]">{k.text}</p>
                  {k.note && <p className="mt-1 text-xs break-words text-ink-3">{k.note}</p>}
                </div>
                <IconButton icon="copy" label={t("bot-chats.blocked_copy")} onClick={() => void copyText(k.text)} className="shrink-0" />
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}
