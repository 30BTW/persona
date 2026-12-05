// One record of the Inbox History tab as a compact row (#23235): an icon tile whose light tint says the type and how it
// went (lib/inbox-history.ts historyTone), the title, a short state word, one line of summary, the time, ›. The whole
// row opens where the record came from; the exact time and the other ways there (the to-do, the session) are in its ⋯
// and right-click menu. A run of one scheduled task's routine successes is one row ("Evening review · all 2 runs done")
// that opens in place. The owner approved this design in the Persona main chat on 2026-12-06.
import { useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { whenExact } from "../../lib/format";
import { historyTone, type HistoryTone } from "../../lib/inbox-history";
import { notificationHeldReasonKey, type UnifiedNotificationItem, type UnifiedNotificationLink } from "../../lib/notifications-timeline";
import { href, navigate, onLinkClick } from "../../lib/router";
import { Collapse, cx, IconButton, Menu } from "../../ui/atoms";
import { contextMenuProps } from "../../ui/context-menu";
import { Icon, type IconName } from "../../ui/icons";
import type { MenuAt } from "../../ui/menu-model";
import { When } from "../../ui/When";

/** The tile is a light tint of the tone's color with the icon in it (P2 of the 2026-12-06 redesign): a solid fill of
 *  six of them in a list reads as a warning each time, which a record that went fine is not. */
const TILE: Record<HistoryTone, string> = {
  ok: "bg-green-tint text-green",
  failed: "bg-danger-wash text-red",
  notice: "bg-status-needs/10 text-status-needs-ink",
  neutral: "bg-field text-ink-3",
};
const WORD: Record<HistoryTone, string> = { ok: "text-green", failed: "text-red", notice: "text-ink-3", neutral: "text-ink-3" };

function linkLabel(link: UnifiedNotificationLink): string {
  switch (link.kind) {
    case "conversation":
      return t("notifications.open_conversation");
    case "session":
      return t("notifications.open_session");
    case "todo":
      return t("notifications.open_todo");
    case "request":
      return t("notifications.open_request");
  }
}

function itemTitle(item: UnifiedNotificationItem): string {
  if (item.title) return item.title;
  switch (item.kind) {
    case "interaction":
      return t("notifications.untitled_interaction");
    case "routine_push":
      return t("notifications.untitled_routine");
    default:
      return t("notifications.untitled_notification");
  }
}

function itemIcon(item: UnifiedNotificationItem): IconName {
  switch (item.kind) {
    case "notify_user":
      return "bell";
    case "needs_user":
      return "todo";
    case "interaction":
      return item.interactionKind === "question" ? "chat" : "shield";
    case "routine_push":
      return "clock";
  }
}

/** The short word after the title: how a run went, how a card or decision was answered, or that a notice was held. */
function stateWord(item: UnifiedNotificationItem): string {
  if (item.held) return t("notifications.badge_held");
  if (item.kind === "routine_push") {
    if (item.runStatus === "ok") return t("notifications.routine_run_ok");
    if (item.runStatus === "failed") return t("notifications.routine_run_failed");
    if (item.runStatus === "skipped") return t("notifications.routine_run_skipped");
    return "";
  }
  switch (item.outcomeKind) {
    case "answered":
      return t("notifications.state_answered");
    case "answered_by_assistant":
      return t("notifications.state_answered_by_assistant");
    case "allowed":
    case "declined":
    case "resolved":
    case "expired":
    case "cancelled":
    case "dismissed":
    case "accepted":
    case "done":
    case "rework":
    case "ongoing":
      return t(`notifications.outcome_${item.outcomeKind}`);
    default:
      return "";
  }
}

// Where a card was answered (answered_via, #22663): which device, extension or chat channel.
function answeredViaText(item: UnifiedNotificationItem): string | undefined {
  const via = item.answeredVia;
  switch (via?.kind) {
    case "device":
      return via.device?.trim() ? t("notifications.answered_on_device", { device: via.device.trim() }) : t("notifications.answered_on_unnamed_device");
    case "extension":
      return t("notifications.answered_by_extension", { extension: via.extension?.trim() || "?" });
    case "channel": {
      const channel = via.channel === "lark" || via.channel === "feishu" ? t("notifications.channel_lark") : via.channel?.trim() || "?";
      return t("notifications.answered_in_channel", { channel });
    }
    case "token":
      return t("notifications.answered_without_device");
    default:
      return undefined;
  }
}

/** The one line after the state word: what the record said and, for an answered card, where the answer was given; a
 *  held notice that said nothing itself explains instead why it did not ring. */
function Summary({ item }: { item: UnifiedNotificationItem }) {
  const heldKey = notificationHeldReasonKey(item.held, item.heldReason);
  const via = answeredViaText(item);
  const words = item.outcomeText || item.summary;
  if (!words && !via && !heldKey) return <span className="min-w-0 flex-1" />;
  return (
    <span className="min-w-0 flex-1 truncate text-label text-ink-3">
      {words}
      {words && via && <span aria-hidden="true">{" · "}</span>}
      {via && <span data-notification-answered-via>{via}</span>}
      {!words && !via && heldKey && <span data-notification-held-reason>{t(`notifications.${heldKey}`)}</span>}
    </span>
  );
}

/** The ways there for the ⋯ and right-click menu: where the record came from, then the other place it names. */
function linkItems(item: UnifiedNotificationItem) {
  return [item.primaryLink, item.secondaryLink]
    .filter((l): l is UnifiedNotificationLink => Boolean(l))
    .map((l, i) => ({ key: `link${i}`, label: linkLabel(l), icon: (l.kind === "todo" ? "todo" : l.kind === "session" ? "agent" : "chat") as IconName, onSelect: () => navigate(l.route) }));
}

const ROW = "flex min-h-11 min-w-0 flex-1 items-center gap-3 py-2 pr-2 outline-none";

/** The row's shell: the whole row is the way to where the record came from, and carries its menu. */
function RowFrame({ item, tone, focused, showTime, indent, children }: { item: UnifiedNotificationItem; tone: HistoryTone; focused: boolean; showTime: boolean; indent?: boolean; children: ReactNode }) {
  const [menu, setMenu] = useState<MenuAt | null>(null);
  const items = linkItems(item);
  const link = item.primaryLink;
  const body = (
    <>
      {children}
      {showTime && <When at={item.at} className="shrink-0 text-submeta tabular-nums text-ink-3" />}
      <Icon name="chevronRight" size={14} className="shrink-0 text-ink-3" />
    </>
  );
  return (
    <div
      data-notification-row={item.id}
      data-notification-kind={item.kind}
      data-notification-tone={tone}
      data-notification-focused={focused || undefined}
      tabIndex={focused ? -1 : undefined}
      className={cx(
        "group/row relative flex min-w-0 items-center transition-colors duration-150 hover:bg-hover/40",
        indent && "bg-inset",
        focused && "ring-2 ring-accent ring-inset",
      )}
      {...(items.length ? contextMenuProps((at) => setMenu(at)) : {})}
    >
      {link ? (
        <a
          data-notification-primary-link
          href={href(link.route)}
          onClick={(e) => onLinkClick(e, link.route)}
          className={cx(ROW, indent ? "pl-13" : "pl-3", "focus-visible:ring-2 focus-visible:ring-accent focus-visible:ring-inset")}
        >
          {body}
        </a>
      ) : (
        <div className={cx(ROW, indent ? "pl-13" : "pl-3")}>{body}</div>
      )}
      {items.length > 0 && (
        <IconButton
          icon="more"
          label={t("notifications.more_actions")}
          size={24}
          iconSize={14}
          onClick={(e) => setMenu({ anchor: e.currentTarget })}
          className="mr-2 opacity-0 group-focus-within/row:opacity-100 group-hover/row:opacity-100 max-sm:opacity-100"
        />
      )}
      {menu && (
        <Menu
          anchor={menu.anchor ?? null}
          point={menu.point}
          onClose={() => setMenu(null)}
          width={208}
          header={whenExact(item.at)}
          headerAsWritten
          items={items}
        />
      )}
    </div>
  );
}

function Tile({ tone, icon }: { tone: HistoryTone; icon: IconName }) {
  return (
    <span aria-hidden className={cx("flex size-7 shrink-0 items-center justify-center rounded-control", TILE[tone])}>
      <Icon name={icon} size={14} stroke={2} />
    </span>
  );
}

/** The title, the state word and the summary of one record. */
function RowWords({ item, tone, indent }: { item: UnifiedNotificationItem; tone: HistoryTone; indent?: boolean }) {
  const word = stateWord(item);
  return (
    <>
      <span className={cx("min-w-0 max-w-[46%] shrink truncate text-meta text-ink", indent ? "font-normal" : "font-medium")}>{itemTitle(item)}</span>
      {word && (
        <span data-notification-state className={cx("shrink-0 text-label", WORD[tone])}>
          {word}
        </span>
      )}
      <Summary item={item} />
    </>
  );
}

/** One record. `showTime`: today's rows say how long ago; an earlier day's sit under its date heading and keep the
 *  exact time for the menu (P1 of the 2026-12-06 redesign). */
export function HistoryRow({ item, focused, showTime, indent }: { item: UnifiedNotificationItem; focused: boolean; showTime: boolean; indent?: boolean }) {
  const tone = historyTone(item);
  return (
    <RowFrame item={item} tone={tone} focused={focused} showTime={showTime} indent={indent}>
      {!indent && <Tile tone={tone} icon={itemIcon(item)} />}
      <RowWords item={item} tone={tone} indent={indent} />
    </RowFrame>
  );
}

/** A run of one scheduled task's routine successes (newest first): one row that opens in place onto each run. */
export function HistoryRunRow({ id, items, focus, showTime, defaultOpen }: { id: string; items: UnifiedNotificationItem[]; focus?: string; showTime: boolean; defaultOpen: boolean }) {
  const [open, setOpen] = useState(defaultOpen);
  const first = items[0];
  const panel = `${id}-runs`;
  return (
    <div data-notification-run={id}>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={panel}
        onClick={() => setOpen((o) => !o)}
        className={cx(ROW, "w-full pl-3 text-left transition-colors duration-150 hover:bg-hover/40 focus-visible:ring-2 focus-visible:ring-accent focus-visible:ring-inset")}
      >
        <Tile tone="ok" icon="layers" />
        {/* the scheduled task's own name, not what one of its runs said: the runs under it say that */}
        <span className="min-w-0 max-w-[46%] shrink truncate text-meta font-medium text-ink">{first.sourceLabel?.trim() || itemTitle(first)}</span>
        <span data-notification-state className="shrink-0 text-label text-green">
          {t("notifications.run_all_done", { count: items.length })}
        </span>
        <span className="min-w-0 flex-1" />
        {showTime && <When at={first.at} className="shrink-0 text-submeta tabular-nums text-ink-3" />}
        <Icon name="chevron" size={14} className={cx("shrink-0 text-ink-3 transition-transform duration-150", open && "rotate-180")} />
      </button>
      <Collapse open={open} lazy>
        <div id={panel} className="divide-y divide-line border-t border-line">
          {items.map((item) => (
            <HistoryRow key={item.id} item={item} focused={item.id === focus} showTime={showTime} indent />
          ))}
        </div>
      </Collapse>
    </div>
  );
}
