import { lazy, Suspense } from "react";
// Conversation-row actions load with the sidebar menu or History, not with the first screen.
import { errorText } from "../lib/api";
import { conversationPage } from "../lib/conversation-page";
import { openInNewTabItems } from "../lib/open-in-tab";
import { href, mainChatHref } from "../lib/router";
import { activityOf, copyableSessionId, sessionTitle } from "../lib/format";
import { manualRead } from "../lib/manual-read";
import { markRead } from "../lib/store";
import type { Session } from "../lib/types";
import { Dialog, Loading, type MenuItem } from "../ui/atoms";
import { t } from "../i18n";
import {
  assistantContextItems,
  conversationArchiveItem,
  conversationMenuDeps,
  type ConversationMenuDeps,
  type ConversationMenuOptions,
} from "./ConversationMenu";

const reread = (deps: ConversationMenuDeps) => void deps.refresh().catch(() => {});

/** A running conversation can be ended (iOS `status.isLive`). */
export const conversationLive = (s: Session) => s.status !== "offline";

/** 设为常驻 / 取消常驻 for a conversation that is not the main one (`leader`: it is one now). Both ask a second time
 * before the hub call (#6214): the first choice only arms the row, the second runs it, and the detail says what moves —
 * unpinning sends the chat back to 最近 and returns its open tasks to the main chat's supervision, nothing deleted. */
export function leaderItem(s: Session, leader: boolean, deps: ConversationMenuDeps = conversationMenuDeps): MenuItem {
  const title = sessionTitle(s);
  return (
    // ui-placement-ok: host-owned direction leader toggle outside sidebar-conversation-menu placements
    {
    key: "leader",
    label: leader ? t("conversation-menu.end_leader") : t("conversation-menu.make_leader"),
    icon: "pin",
    accel: "p",
    confirm: leader ? t("conversation-menu.end_leader_confirm") : t("conversation-menu.make_leader_confirm"),
    confirmDetail: leader
      ? t("conversation-menu.end_leader_confirm_detail")
      : t("conversation-menu.make_leader_confirm_detail"),
    // The menu stays open while the hub call runs, shows a refusal in place, and closes only on success.
    inline: true,
    onSelect: async () => {
      try {
        await deps.lead(s, !leader);
        deps.notify(leader ? t("conversation-menu.leader_ended", { title }) : t("conversation-menu.leader_made", { title }), "ok");
      } catch (e) {
        deps.notify(t("conversation-menu.leader_failed", { error: errorText(e) }), "error");
      }
      reread(deps);
    },
  });
}

/** `leader`: the conversation is a direction leader now. `builtIn`: it is the background supervisor, which the hub keeps
 *  listed and running: no leader toggle, Rename, Archive, main actions, or End. */
export function conversationMenuItems(s: Session, o: ConversationMenuOptions, deps: ConversationMenuDeps = conversationMenuDeps): MenuItem[] {
  const copyBase: MenuItem =
    // ui-placement-ok: projected through core/navigation.conversation-copy-id
    { key: "copy", label: t("conversation-menu.copy_id"), icon: "copy", accel: "c", onSelect: () => void deps.copy(copyableSessionId(s)) };
  // Manual mark as read (#7356): an Unread conversation is read from its row, as from its chat's header
  const read: MenuItem[] = manualRead() && activityOf(s) === "unread"
    ? [
        // ui-placement-ok: projected through core/navigation.conversation-mark-read
        { key: "mark-read", label: t("mark-read.action"), icon: "check", onSelect: () => (deps.markRead ?? ((x: Session) => markRead(x.machine_id, x.session_id)))(s) },
      ]
    : [];
  // in a browser, the row's page in a tab of its own first (the user, 2026-12-11); the main chat's at /persona, not the Start page
  const tab = openInNewTabItems(o.main ? mainChatHref() : href(conversationPage(s.session_id, s.machine_id, s.manager, undefined, true)));
  const first = (items: MenuItem[]) => (tab.length && items.length ? [...tab, { ...items[0], divider: true }, ...items.slice(1)] : [...tab, ...items]);
  if (o.builtIn) return first([...read, copyBase]);
  const own: MenuItem[] = o.main
    ? assistantContextItems(s, o, true, deps)
    : [
        leaderItem(s, !!o.leader, deps),
        ...(!o.leader && o.onMoveToDirection
          ? [
              // ui-placement-ok: projected through core/navigation.conversation-move-direction
              {
              key: "move-to-direction",
              label: t("conversation-menu.move_to_direction"),
              icon: "folder" as const,
              keepOpen: true,
              onSelect: o.onMoveToDirection,
            }]
          : []),
        // ui-placement-ok: projected through core/navigation.conversation-rename
        {
          key: "rename",
          label: t("conversation-menu.rename"),
          icon: "pencil",
          accel: "r",
          onSelect: () => {},
          rename: {
            value: s.title ?? "",
            placeholder: t("conversation-menu.title_placeholder"),
            commit: async (name) => {
              await deps.rename(s, name).catch((e) => Promise.reject(new Error(t("conversation-menu.rename_failed", { error: errorText(e) }))));
              deps.notify(t("conversation-menu.renamed"), "ok");
              reread(deps);
            },
          },
        },
        conversationArchiveItem(s, deps),
      ];
  const copy: MenuItem = o.main && own.length > 0 ? { ...copyBase, divider: true } : copyBase;
  return first([
    ...read,
    ...own,
    copy,
    ...(!o.main && o.canDelete && o.onDelete
      ? [
          // ui-placement-ok: projected through core/navigation.conversation-delete
          { key: "delete", label: t("conversation-menu.delete"), icon: "trash" as const, danger: true, divider: true, keepOpen: true, onSelect: o.onDelete },
        ]
      : []),
    ...(conversationLive(s)
      ? [
          // ui-placement-ok: host-owned stop control for live conversations
          {
            key: "end",
            label: t("conversation-menu.end"),
            icon: "stop" as const,
            danger: true,
            divider: true,
            closes: true,
            confirm: t("conversation-menu.end_confirm"),
            inline: true,
            onSelect: async () => {
              await deps.end(s).catch((e) => Promise.reject(new Error(t("conversation-menu.end_failed", { error: errorText(e) }))));
              deps.notify(t("conversation-menu.ended"), "ok");
              reread(deps);
            },
          },
        ]
      : []),
  ]);
}

const DeleteConversationDialog = lazy(() => import("./DeleteConversationDialog").then((m) => ({ default: m.DeleteConversationDialog })));

/** The destructive confirmation loads on intent, keeping the common first screen small. */
export function ConversationDeleteConfirmation(props: { s: Session; onClose: () => void }) {
  return <Suspense fallback={<Dialog open title={t("conversation-menu.delete")} onClose={props.onClose}><Loading /></Dialog>}>
    <DeleteConversationDialog {...props} />
  </Suspense>;
}
