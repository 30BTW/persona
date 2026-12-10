import { t } from "../i18n";
import { appArchiveDeps, archiveAgent, archiveOffers, closeOffer, offerSessionDelete, restoreAgent } from "../lib/agent-archives";
import { errorText } from "../lib/api";
import { closeAgentAction } from "../lib/close-agent-menu";
import type { Session } from "../lib/types";
import type { ArchiveCloseActions, NoticeTone } from "./AgentMenus";
import type { MenuItem } from "../ui/menu-model";
import { CONVERSATION_TASKS } from "./chat/conversation-header-placements";

// DESIGN_SYSTEM §3.4: both Web entry points lay out the actions they actually offer.
// Keep Web-specific session actions in their original order within their section.
export function groupAgentMenu(items: MenuItem[], paneItems: MenuItem[] = []): MenuItem[] {
  const remaining = new Map(items.map((item) => [item.key, item]));
  const take = (...keys: string[]) => keys.flatMap((key) => {
    const item = remaining.get(key);
    remaining.delete(key);
    return item ? [item] : [];
  });

  const top = take("back-to-chat", "stop", "seen", "rename", "pin");
  const last = take(remaining.has("close") ? "close" : "delete");
  // Share… heads More, as it heads a Persona conversation's menu (#26515); the header's Share button is the first way in.
  const navigation = take("share", "files", "git", "review", "preview", "sides", "space-agents", "attach", "open-spatial", "takeover", "takeover-continue");
  const session = take("clear", "mute", "todo-detail", "link-todo", "relink-todo", "unlink-todo", "move-to-direction", "persona");
  const utilities = take("sid", "cwd", "terminal", "resume", "resume-terminal");
  const deletion = take("delete");

  // Node actions own their keys. Place their copy commands alongside the chat's equivalents.
  const pane = paneItems.map((item) => ({ ...item, key: `pane:${item.key}` }));
  const nodeCopies = pane.filter((item) => item.key.startsWith("pane:node-copy-"));
  const nodeActions = pane.filter((item) => !item.key.startsWith("pane:node-copy-"));
  const groups = [navigation, [...session, ...remaining.values()], [...nodeCopies, ...utilities], nodeActions, deletion];

  const children = groups.filter((group) => group.length).flatMap((group, section) =>
    group.map((item, index) => ({ ...item, divider: index === 0 && section > 0 || item.divider })),
  );
  if (children.length) top.push({ key: "more", label: t("sidebar.more"), icon: "more", children, onSelect: () => {} });
  return [...top, ...last.map((item) => ({ ...item, divider: true }))];
}

// A Persona conversation's ⋯ (#26515, after the owner's 2026-12-02 "grouped, the same items in the same order" as the
// phone): Share… first; the conversation's places (Knowledge, Details, Background activity; the web's own panes and
// pages; Back to Main Chat last); its context (Ask on the side, Clear, New Main Chat…); the conversation itself
// (Rename…, Export, Interrupt); then one **Developer** submenu with what only someone looking under the hood needs
// (Session Info, Compact, Copy Folder Path, Copy Info, Copy Session ID, the resume command); Archive and any other way
// out last. Every item offered is drawn once: one this list does not know closes the places.
export function groupAssistantMenu(items: MenuItem[]): MenuItem[] {
  const remaining = new Map(items.map((item) => [item.key, item]));
  const take = (...keys: string[]) => keys.flatMap((key) => {
    const item = remaining.get(key);
    remaining.delete(key);
    return item ? [item] : [];
  });
  const share = take("share");
  const last = take("archive", "restore", "close", "delete");
  const developer = take("info", "compact", "cwd", "copyinfo", "sid", "resume");
  const context = take("side-chat", "clear", "newmain");
  const session = take("rename", "export", "stop");
  const back = take("main");
  const places = [
    ...share,
    ...take("kb", "profile", "background-activity", "search", "important-turns", CONVERSATION_TASKS, "sides",
      "files", "git", "review", "preview", "todo-detail", "relink-todo", "unlink-todo", "link-todo", "move-to-direction", "attach", "feishu"),
    ...remaining.values(),
    ...back,
  ];
  const tools: MenuItem[] = developer.length
    ? [{ key: "developer", label: t("agentmenus.developer"), icon: "code", children: developer.map((item) => ({ ...item, divider: false })), onSelect: () => {} }]
    : [];
  return [places, context, session, tools, last]
    .filter((group) => group.length)
    .flatMap((group, section) => group.map((item, index) => ({ ...item, divider: (index === 0 && section > 0) || item.divider })));
}

const isPromiseLike = (v: unknown): v is PromiseLike<unknown> => Boolean(v) && typeof (v as PromiseLike<unknown>).then === "function";

export function runControlled(fn: () => void | Promise<void>, onNotice?: (message: string, tone: NoticeTone) => void) {
  try {
    const res = fn();
    if (isPromiseLike(res)) void Promise.resolve(res).catch((e) => { onNotice?.(errorText(e), "error"); });
  } catch (e) { onNotice?.(errorText(e), "error"); }
}

/** "Archive" and "Close…" after a hairline (#7125). Archive (lib/agent-archives.ts) only hides the agent, so a busy one
 *  shows it disabled, saying what to wait for. Close… (lib/close-agent.ts) asks, then archives and closes an agent that
 *  is not busy, and says what closing interrupts before it closes a busy one. The chat's ⋯ offers the same. */
export function archiveCloseItems(s: Session, features: readonly string[], actions?: ArchiveCloseActions): MenuItem[] {
  const archive = archiveOffers(s, features).archive;
  const items: MenuItem[] = [
    ...(archive !== "no"
      ? [{ key: "archive", label: t("agentmenus.archive"), icon: "archive" as const, disabled: archive === "busy", detail: archive === "busy" ? t("agentmenus.archive_busy") : undefined,
          onSelect: () => { if (archive !== "busy") actions?.onArchive ? runControlled(() => actions.onArchive!(s), actions.onNotice) : void archiveAgent(s, false, appArchiveDeps); } }]
      : []),
    ...closeItems(s, features, actions?.onCloseAgent),
  ];
  return items.map((it, i) => (i === 0 ? { ...it, divider: true } : it));
}

/** "Close…" alone: an archived chat's ⋯ has it under Restore while its agent is still open on the computer. */
export function closeItems(s: Session, features: readonly string[], onCloseAgent?: (s: Session) => void): MenuItem[] {
  if (onCloseAgent) {
    const offer = closeOffer(s, features);
    if (offer === "no") return [];
    return [{ key: "close", label: t("agentmenus.close"), icon: "x" as const, danger: true,
      ...(offer === "busy" ? { disabled: true, detail: t("agentmenus.close_busy"), onSelect: () => {} } : { onSelect: () => onCloseAgent(s) }) }];
  }
  const close = closeAgentAction(s, features);
  return close ? [{ key: "close", label: t("agentmenus.close"), icon: "x" as const, danger: true, ...close }] : [];
}

/** The open chat uses the same archive and close actions as the Agent row. */
export function chatArchiveItems(s: Session, features: readonly string[], archived: Session | undefined, onDelete: () => void): MenuItem[] {
  if (archived) return [
    { key: "restore", label: t("agents-archives.restore"), icon: "undo", divider: true, onSelect: () => void restoreAgent(archived, appArchiveDeps) },
    ...closeItems({ ...s, archived: true }, features),
  ];
  return [
    ...archiveCloseItems(s, features),
    ...(offerSessionDelete(s, features) ? [{ key: "delete", label: t("chat-chatview.delete_chat"), icon: "trash" as const, danger: true, onSelect: onDelete }] : []),
  ];
}
