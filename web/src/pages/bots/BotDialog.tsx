// A bot's chats (#50239), from the chat header's Bot chats action (hidden until chosen in Settings › Interface layout):
// its Home Chat first, then its other chats, with its own runs and the closed chats folded, and New chat at the foot.
// A card on a wide page, a sheet on a phone (ui/atoms.tsx Dialog). The list is read again when the hub says the bot
// changed; only the answer to the latest read is drawn, and one that comes after the dialog closed opens nothing.
import { useCallback, useEffect, useMemo, useRef, useState, type MouseEvent, type ReactNode } from "react";
import { t } from "../../i18n";
import { onAgentsChanged } from "../../lib/agent-more";
import type { AgentSession, BotWaiting } from "../../lib/agents";
import { ApiError, credentialOwner, errorText, isAbort } from "../../lib/api";
import { BOT_CHATS_MAX, BotChatMismatch, botChatTarget, botTargetKey, createBotChat, fetchBotChats, groupBotChats, openBotChat, unconfirmedBotChat, unresolvedBotChat, type BotChat, type BotChats, type OpenedBotChat } from "../../lib/bot-chats";
import { botApp, botChatRoute, handledInApp } from "../../lib/bot-rows";
import { unnamedBotChat } from "../../lib/format";
import { href, navigate, onLinkClick } from "../../lib/router";
import { Button, cx, Dialog, Spinner, toast } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { ListError, ListLoading } from "../../ui/ListError";
import { StatusMark } from "../../ui/StatusMark";
import { When } from "../../ui/When";
import { NeedsCount } from "../../views/SidebarSection";

/** What the last read said of each bot's chats, so a reopened dialog has rows while it reads. */
const held = new Map<string, BotChats>();

/** How soon the list is read again while it has a chat Persona has not listed yet, as one just started has. */
const SETTLE_MS = 3_000;
const SETTLE_TRIES = 10;

/** The refusals `errorText` has plain words of its own for: this server or the bot's computer cannot be reached. */
const WORDED = new Set(["assistant_offline", "node_unreachable", "timeout"]);

/** Why it did not work, in this page's words: what the hub writes for programs (its codes, a request's id) is not shown. */
function reasonOf(e: unknown): string {
  if (e instanceof BotChatMismatch) return t("bot-chats.wrong_answer");
  if (!(e instanceof ApiError) || WORDED.has(e.code ?? "")) return errorText(e);
  if (e.code === "bot_blocked") return handledInApp();
  if (e.status === 403) return t("bot-chats.why_forbidden");
  if (e.code === "bot_chat_unavailable") return t("bot-chats.why_unavailable");
  if (e.code === "bot_chat_unsupported") return t("bot-chats.why_unsupported");
  return t("bot-chats.why_refused");
}

export function BotChatsDialog({ open, onClose, row, sid }: { open: boolean; onClose: () => void; row: AgentSession; sid: string }) {
  // out of reach while it is open, the bot is still the one it was opened for: its chats stay, and a read says what is wrong
  const now = useMemo(() => botChatTarget(row), [row]);
  const [last, setLast] = useState(now);
  if (now && now !== last) setLast(now);
  const target = now ?? (last?.rowId === row.id ? last : undefined);
  const key = target && botTargetKey(target);
  return (
    <Dialog open={open} onClose={onClose} title={t("bot-chats.title", { bot: row.title })} width={420}>
      {open && target && key && <Chats key={key} target={target} row={row} sid={sid} onClose={onClose} />}
    </Dialog>
  );
}

function Chats({ target, row, sid, onClose }: { target: NonNullable<ReturnType<typeof botChatTarget>>; row: AgentSession; sid: string; onClose: () => void }) {
  const key = botTargetKey(target);
  const [heldKey] = useState(() => `${credentialOwner()}\n${key}`);
  // a bot whose row names no chat of its own shows none from an earlier list (#50763), only what is read now
  const named = Boolean(row.bot?.sessionId);
  const [chats, setChats] = useState(() => (named ? held.get(heldKey) : undefined));
  const [fresh, setFresh] = useState(false); // read since the dialog opened: only then may New chat be offered
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(""); // "new", or the closed chat being brought back
  const [failed, setFailed] = useState(""); // what became of the last press, in words
  const [unconfirmed, setUnconfirmed] = useState(() => unconfirmedBotChat(target));
  // the target's object changes with every push of the bot's row; what it names does not (the dialog is keyed by it)
  const bot = useRef(target);
  const live = useRef(true);
  const starting = useRef(false); // a second press can come before `busy` is drawn
  const reading = useRef<AbortController | null>(null);

  const read = useCallback(async () => {
    reading.current?.abort();
    const mine = (reading.current = new AbortController());
    try {
      const next = await fetchBotChats(bot.current, mine.signal);
      if (reading.current !== mine) return;
      held.set(heldKey, next);
      setChats(next);
      setFresh(true);
      setError("");
    } catch (e) {
      if (reading.current !== mine || isAbort(e)) return;
      setFresh(false);
      setError(reasonOf(e));
    }
  }, [heldKey]);
  useEffect(() => {
    live.current = true;
    if (!named) setChats(undefined);
    void read();
    const off = onAgentsChanged((ids) => { if (!ids.length || ids.includes(bot.current.rowId)) void read(); });
    return () => {
      live.current = false;
      off();
      reading.current?.abort();
      reading.current = null;
    };
  }, [read, named]);

  const settling = Boolean(chats?.chats.some(notListed));
  const settles = useRef(0);
  useEffect(() => {
    if (!settling || !fresh || settles.current >= SETTLE_TRIES) return;
    const timer = setTimeout(() => {
      settles.current++;
      void read();
    }, SETTLE_MS);
    return () => clearTimeout(timer);
  }, [settling, fresh, chats, read]);

  const go = (to: OpenedBotChat) => {
    onClose();
    navigate(botChatRoute(to.machineId, to.sessionId));
  };
  /** Runs one request that ends in an open chat. The user may have moved on by the time it answers: then it only says so. */
  const start = async (what: string, request: () => Promise<OpenedBotChat>) => {
    if (starting.current) return;
    starting.current = true;
    setBusy(what);
    setFailed("");
    try {
      const opened = await request();
      if (live.current) go(opened);
      else toast(t("bot-chats.ready", { bot: row.title }), "ok", { label: t("bot-chats.open"), run: () => navigate(botChatRoute(opened.machineId, opened.sessionId)) });
    } catch (e) {
      starting.current = false;
      if (!live.current) return;
      const open = what === "new" && unconfirmedBotChat(bot.current);
      setFailed(unresolvedBotChat(e) ? t("bot-chats.unresolved") : t(open ? "bot-chats.unconfirmed" : what === "new" ? "bot-chats.new_failed" : "bot-chats.open_failed", { reason: reasonOf(e) }));
      setBusy("");
      setUnconfirmed(unconfirmedBotChat(bot.current));
      void read();
    }
  };

  if (!chats) return error ? <ListError text={t("bot-chats.read_failed")} original={error} onRetry={() => { setError(""); void read(); }} /> : <ListLoading />;

  const { home, open, automatic, closed } = groupBotChats(chats.chats);
  const asks = new Map<string, BotWaiting[]>();
  for (const w of row.bot?.waiting ?? []) if (w.sessionId) asks.set(w.sessionId, [...(asks.get(w.sessionId) ?? []), w]);
  const line = (chat: BotChat) => (
    <ChatLine key={chat.chatId} chat={chat} machineId={target.machineId} asks={chat.sessionId ? asks.get(chat.sessionId) : undefined}
      current={Boolean(chat.sessionId) && chat.sessionId === sid} busy={busy === chat.chatId} disabled={Boolean(busy)} onPick={onClose}
      onOpen={() => void start(chat.chatId, () => openBotChat(bot.current, chat.chatId))} />
  );
  const fold = (kind: "automatic" | "closed", list: BotChat[]) => list.length > 0 && (
    <DisclosureSection lazy defaultOpen={list.some((c) => c.sessionId === sid)} data-bot-chats-fold={kind}
      headerClassName="flex min-h-11 w-full min-w-0 items-center gap-2 rounded-row px-2 text-label font-medium text-ink-2 hover:bg-hover"
      header={<><span className="min-w-0 truncate">{t(`bot-chats.${kind}`)}</span><span className="text-ink-3 tabular-nums">{list.length}</span><NeedsCount n={list.reduce((n, c) => n + (c.sessionId ? asks.get(c.sessionId)?.length ?? 0 : 0), 0)} /></>}>
      <ul className="flex flex-col gap-px">{list.map(line)}</ul>
    </DisclosureSection>
  );
  return (
    <div data-bot-chats className="-mx-2 flex flex-col gap-1">
      {error && <ListError text={t("bot-chats.read_failed")} original={error} onRetry={() => { setError(""); void read(); }} />}
      {home || open.length ? <ul className="flex flex-col gap-px">{home && line(home)}{open.map(line)}</ul>
        : <p className="px-2 py-2 text-meta text-ink-3">{t("bot-chats.empty")}</p>}
      {fold("automatic", automatic)}
      {fold("closed", closed)}
      {chats.chats.length >= BOT_CHATS_MAX && <p data-bot-chats-more className="px-2 py-2 text-xs text-ink-3">{t("bot-chats.newest_only", { count: BOT_CHATS_MAX, app: botApp() })}</p>}
      {/* within reach however long the list is, over the dialog's own lower padding (ui/atoms.tsx Dialog) */}
      <div className="sticky -bottom-4 z-[1] -mb-4 flex flex-col gap-2 bg-surface px-2 pt-2 pb-4 max-sm:-bottom-[calc(--spacing(4)+env(safe-area-inset-bottom))] max-sm:-mb-[calc(--spacing(4)+env(safe-area-inset-bottom))] max-sm:pb-[calc(--spacing(4)+env(safe-area-inset-bottom))]">
        {failed && <p role="alert" className="text-xs break-words text-red">{failed}</p>}
        {!failed && unconfirmed && <p role="status" className="text-xs text-ink-2">{t("bot-chats.unconfirmed_earlier")}</p>}
        {fresh && chats.canCreate
          ? <Button tone="primary" icon={unconfirmed ? "retry" : "plus"} busy={busy === "new"} disabled={Boolean(busy)} testId="bot-chat-new" className="min-h-11 w-full" onClick={() => void start("new", () => createBotChat(bot.current))}>{t(unconfirmed ? "bot-chats.try_again" : "bot-chats.new")}</Button>
          : fresh && <p className="text-xs text-ink-3">{t("bot-chats.no_new", { app: botApp() })}</p>}
      </div>
    </div>
  );
}

/** An open chat that Persona has no session of yet: it cannot be opened until the list names one. */
const notListed = (c: BotChat) => !c.sessionId && !c.closed && !c.canOpen;

function ChatLine({ chat, machineId, asks, current, busy, disabled, onPick, onOpen }: {
  chat: BotChat; machineId: string; asks?: BotWaiting[]; current: boolean; busy: boolean; disabled: boolean; onPick: () => void; onOpen: () => void;
}) {
  const title = chat.home ? t("bot-chats.home") : chat.title?.trim() || unnamedBotChat(chat.closed ? "offline" : "idle");
  const at = chat.lastActiveMs ? new Date(chat.lastActiveMs) : undefined;
  const ask = asks?.[0]?.ask?.trim();
  const box = "flex min-h-11 w-full min-w-0 items-center gap-2 rounded-row px-2 py-1.5 text-left transition-colors duration-150 motion-reduce:transition-none";
  const said = (end: ReactNode, note = "") => <>
    <span className="flex min-w-0 flex-1 flex-col">
      <span className={cx("truncate text-meta", current || asks ? "font-medium text-ink" : "text-ink")}>{title}</span>
      {ask ? <span className="flex min-w-0 items-center gap-1.5 text-submeta text-ink-2"><StatusMark state="needs_you" size="sm" label={false} /><span className="min-w-0 truncate">{ask}</span></span>
        : note && <span className="truncate text-submeta text-ink-3">{note}</span>}
    </span>
    {asks ? <NeedsCount n={asks.length} /> : at && Number.isFinite(at.getTime()) && <When at={at.toISOString()} className="shrink-0 text-submeta text-ink-3" />}
    {end}
  </>;
  const mark = <span className="flex size-4 shrink-0 items-center justify-center text-ink-2">{current && <Icon name="check" size={13} stroke={2.2} />}</span>;
  if (chat.sessionId) {
    const to = botChatRoute(machineId, chat.sessionId);
    const pick = (e: MouseEvent<HTMLAnchorElement>) => {
      const elsewhere = e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0;
      if (elsewhere) return; // a new tab or window: this page stays as it is
      onPick();
      onLinkClick(e, to);
    };
    return <li><a href={href(to)} onClick={pick} aria-current={current ? "page" : undefined} className={cx(box, current ? "bg-hover-2" : "hover:bg-hover")}>{said(mark)}</a></li>;
  }
  if (chat.canOpen) return <li><button type="button" disabled={disabled} aria-busy={busy || undefined} onClick={onOpen} className={cx(box, "enabled:hover:bg-hover disabled:cursor-default")}>{said(busy ? <Spinner /> : mark)}</button></li>;
  return <li><div aria-disabled className={cx(box, "opacity-60")}>{said(mark, t(notListed(chat) ? "bot-chats.not_listed" : "bot-chats.open_in_app", { app: botApp() }))}</div></li>;
}
