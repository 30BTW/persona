// What a bot's row says (#41197), the same in the sidebar and on the page /a: its avatar, its name, one line of what
// matters now (lib/bot-rows.ts botLine), and at the end what waits for the user, else when it was last active. The list
// around it brings the link, the highlight, the pin and the menu. A bot whose hub lists its waiting questions has one
// line of the list for each under its row (lib/bot-rows.ts personalLines), and those stand in for the row's own line.
// The sidebar loads this file with the first bot listed (paged-list.ts BotRow), not with its first screen.
import { t } from "../../i18n";
import { type AgentBot, type AgentSession, type BotWaiting, useAgentRows } from "../../lib/agents";
import { useBotChatShut } from "../../lib/bot-shut";
import { askedIn, botLine, type BotState, hasTwin, useBotKept } from "../../lib/bot-rows";
import { unnamedCardChat } from "../../lib/format";
import { stateName } from "../../lib/state-labels";
import { useStore } from "../../lib/store";
import type { StatusMarkState } from "../../lib/types";
import { cx } from "../../ui/atoms";
import type { CodingAgentAvatarRing } from "../../ui/CodingAgentAvatar";
import { Icon } from "../../ui/icons";
import { SESSION_LIST_METRICS } from "../../ui/list-metrics";
import { StatusMark } from "../../ui/StatusMark";
import { When } from "../../ui/When";
import { NeedsCount } from "../SidebarSection";
import { AgentAvatar } from "./AgentAvatar";

/** What a waiting question's line says: the question, and under it which chat asked. Indented to the bot's name. */
function BotQuestion({ bot, w: listed }: { bot: AgentBot; w: BotWaiting }) {
  // the bot, or this chat, can be known as kept to Orca before the row comes anew: this one is from before that (lib/bot-shut.ts)
  const kept = useBotKept(bot), closed = useBotChatShut(bot.machineId, listed.sessionId ?? "");
  const w = kept || closed ? { id: listed.id, terminalOnly: true } : listed;
  // the chat has no name here while its card comes without one (#50607)
  const unnamed = useStore((s) => s.interactions.some((ix) => ix.session_id === w.sessionId && ix.machine_id === bot.machineId && unnamedCardChat(ix) !== undefined));
  return (
    <span data-bot-question className="flex min-w-0 flex-1 flex-col pl-7.5">
      <span className="flex min-w-0 items-center gap-1.5 text-meta text-ink">
        <StatusMark state="needs_you" size="sm" label={false} />
        <span className="min-w-0 flex-1 truncate">{w.ask?.trim() || stateName("needs_you")}</span>
      </span>
      <span className="truncate text-submeta text-ink-3">{askedIn(bot, unnamed ? { ...w, chatTitle: undefined } : w)}</span>
    </span>
  );
}

/** The mark before the line: the agents' own for their states. At rest the words stand alone, and a paused bot has the
 *  pause sign, which no agent's state is. */
const MARK: Partial<Record<BotState, StatusMarkState>> = { needs_you: "needs_you", working: "working", unavailable: "offline" };

/** `open`: the page it leads to is open. `ring`: what the row sits on. In the sidebar a pin shows over the row's end while
 *  the pointer is on it: the time makes way for it, the count moves over (the open row keeps room for it). There the line
 *  is a conversation row's secondary hint and the time its timestamp, so each has that placement's id and is left out when
 *  the sidebar's row display leaves it out (`line`, `time`). */
export function BotRow({ s, open = false, ring, line = true, time = true, placementId, timePlacementId }: {
  s: AgentSession;
  open?: boolean;
  ring?: CodingAgentAvatarRing;
  line?: boolean;
  time?: boolean;
  placementId?: string;
  timePlacementId?: string;
}) {
  const twin = useAgentRows((rows) => hasTwin(rows, s));
  const kept = useBotKept(s.bot);
  if (s.question && s.bot) return <BotQuestion bot={s.bot} w={s.question} />;
  const { state, text } = botLine(s, kept);
  const needs = s.bot?.needsYou ?? 0;
  const mark = MARK[state];
  const active = new Date(s.rankTimeMs);
  const machine = twin && s.bot?.machineName;
  return (
    <>
      <AgentAvatar s={s} size={SESSION_LIST_METRICS.avatar} ring={ring} />
      {/* the row's end stands beside the name, so the line under it has the row's whole width */}
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="flex min-w-0 items-center gap-2">
          <span className={cx("min-w-0 truncate text-meta", !machine && "flex-1", state === "unavailable" && !open ? "text-ink-3" : "text-ink", (open || state === "needs_you") && "font-medium")}>{s.title || t("lib-format.untitled_session")}</span>
          {machine && <span data-bot-computer className="min-w-0 flex-1 truncate text-submeta text-ink-3">{machine}</span>}
          {needs > 0
            ? <span className={cx("shrink-0", !open && "transition-[margin] duration-150 group-hover/row:mr-5 motion-reduce:transition-none")}><NeedsCount n={needs} /></span>
            : time && s.rankTimeMs > 0 && Number.isFinite(active.getTime()) && <When at={active.toISOString()} placementId={timePlacementId} className={cx("shrink-0 whitespace-nowrap text-submeta text-ink-3", !open && "group-hover/row:invisible")} />}
        </span>
        {line && text && !s.bot?.waiting?.length && (
          <span data-bot-line={state} data-ui-placement={placementId} className={cx("flex h-4 min-w-0 items-center gap-1.5 text-submeta leading-4", state === "needs_you" ? "text-ink-2" : "text-ink-3")}>
            {mark ? <StatusMark state={mark} size="sm" label={false} /> : state === "paused" && <Icon name="pause" size={10} stroke={2.2} className="shrink-0" />}
            <span className="min-w-0 flex-1 truncate">{text}</span>
          </span>
        )}
      </span>
    </>
  );
}
