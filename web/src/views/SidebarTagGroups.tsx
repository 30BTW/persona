// The sidebar's groups of Persona chats (#25940, lib/conversation-groups.ts), drawn like a browser's tab groups: a
// colored capsule that folds the group, a bar of its color beside its chats, ✎ to rename and recolor it, a right click
// (a phone: ✎) for Edit / Move up / Move down / Ungroup, and the capsule dragged to reorder the groups. A held chat
// dropped on a capsule or among a group's rows moves into it (hold-arrange.ts reads data-arrange-group / -group-head).
// Loaded only once there is a group, so the first screen stays as it was.
import { useRef, useState, type CSSProperties, type ReactNode } from "react";
import { t } from "../i18n";
import { hue } from "../lib/extension-ui-colors";
import { moveGroupTo, tagGroupFoldedCounts, type ConversationTagGroup } from "../lib/conversation-groups";
import type { LeaderCounts } from "../lib/direction-names";
import { hasFoldedCounts } from "../lib/folded-counts";
import type { ConversationGroup, Session } from "../lib/types";
import { Collapse, cx, IconButton, Menu, sidebarFoldMotion } from "../ui/atoms";
import { contextMenuProps } from "../ui/context-menu";
import { Icon } from "../ui/icons";
import type { MenuAt } from "../ui/menu-model";
import { StateTally } from "../ui/StatusMark";
import { GroupCount } from "./SidebarParts";
import { unreadShown } from "./SidebarRows";

export interface SidebarTagGroupsProps {
  groups: readonly ConversationTagGroup<Session>[];
  isGroupFolded: (tag: string) => boolean;
  onToggleGroup: (tag: string) => void;
  counts: ReadonlyMap<string, LeaderCounts>;
  renderRow: (s: Session) => ReactNode;
  /** The hub edits groups (lib/conversation-groups.ts groupsSupported); without it the groups are only drawn. */
  editable?: boolean;
  onEdit?: (tag: string, anchor: HTMLElement) => void;
  onReorder?: (next: ConversationGroup[]) => void;
  onUngroup?: (tag: string) => void;
}

const GROUP_DRAG_MIME = "application/x-persona-conversation-group";
// Inline, as the pinned directions' drop line (SidebarDirections.tsx): no new classes in the first-screen stylesheet.
const DROP_LINE: CSSProperties = { position: "absolute", left: 8, right: 8, height: 2, borderRadius: 1, background: "var(--color-accent)", zIndex: 2, pointerEvents: "none" };
const capsuleStyle = (color: string): CSSProperties => ({ background: `color-mix(in srgb, ${hue(color)} 18%, transparent)` });
const barStyle = (color: string): CSSProperties => ({ position: "absolute", left: 5, top: 3, bottom: 3, width: 2, borderRadius: 1, background: hue(color) });

export function SidebarTagGroups({ groups, isGroupFolded, onToggleGroup, counts, renderRow, editable = false, onEdit, onReorder, onUngroup }: SidebarTagGroupsProps) {
  const [menu, setMenu] = useState<{ tag: string; at: MenuAt; anchor: HTMLElement } | null>(null);
  const [drop, setDrop] = useState<{ from: string; over: string | null; after: boolean } | null>(null);
  const dropRef = useRef(drop);
  const updateDrop = (next: typeof drop) => {
    dropRef.current = next;
    setDrop(next);
  };
  const list: ConversationGroup[] = groups.map((g) => ({ tag: g.tag, color: g.color }));
  const canReorder = editable && Boolean(onReorder) && groups.length > 1;
  const reorder = (tag: string, index: number) => {
    const next = moveGroupTo(list, tag, index);
    if (next.some((g, i) => g.tag !== list[i].tag)) onReorder?.(next);
  };
  const menuItems = menu ? (() => {
    const index = list.findIndex((g) => g.tag === menu.tag);
    return [
      { key: "edit", label: t("conversation-groups.edit_group"), icon: "pencil" as const, onSelect: () => onEdit?.(menu.tag, menu.anchor) },
      { key: "up", label: t("conversation-groups.move_up"), icon: "arrowUp" as const, divider: true, disabled: index <= 0, onSelect: () => reorder(menu.tag, index - 1) },
      { key: "down", label: t("conversation-groups.move_down"), icon: "arrowDown" as const, disabled: index >= list.length - 1, onSelect: () => reorder(menu.tag, index + 1) },
      { key: "ungroup", label: t("conversation-groups.ungroup"), icon: "x" as const, divider: true, onSelect: () => onUngroup?.(menu.tag) },
    ];
  })() : [];

  return (
    <>
      {groups.map((group) => {
        const folded = isGroupFolded(group.tag);
        const foldedCounts = folded ? tagGroupFoldedCounts(group.items, counts, unreadShown) : null;
        const dragging = drop?.from === group.tag;
        const line = drop && drop.over === group.tag && drop.from !== group.tag ? (drop.after ? "after" : "before") : undefined;
        return (
          <div
            key={group.tag}
            data-tag-group={group.tag}
            data-arrange-group={group.tag}
            className={cx("relative", dragging && "opacity-50")}
            onDragOver={canReorder ? (e) => {
              const cur = dropRef.current;
              if (!cur) return;
              e.preventDefault();
              if (cur.from === group.tag) return void (cur.over !== null && updateDrop({ ...cur, over: null }));
              const box = e.currentTarget.getBoundingClientRect();
              const after = e.clientY > box.top + box.height / 2;
              if (cur.over !== group.tag || cur.after !== after) updateDrop({ from: cur.from, over: group.tag, after });
            } : undefined}
            onDrop={canReorder ? (e) => {
              const cur = dropRef.current;
              if (!cur) return;
              e.preventDefault();
              updateDrop(null);
              if (cur.from === group.tag) return;
              const target = list.findIndex((g) => g.tag === group.tag);
              const from = list.findIndex((g) => g.tag === cur.from);
              const after = cur.over === group.tag ? cur.after : false;
              reorder(cur.from, target + (after ? 1 : 0) - (from < target ? 1 : 0));
            } : undefined}
          >
            {line && <span aria-hidden data-group-drop-line={line} style={{ ...DROP_LINE, [line === "after" ? "bottom" : "top"]: -1.5 }} />}
            <div className="group/row flex items-center gap-1 px-1 py-0.5">
              <div role="heading" aria-level={3} className="flex min-w-0 flex-1">
                <button
                  type="button"
                  aria-expanded={!folded}
                  data-arrange-group-head={group.tag}
                  draggable={canReorder || undefined}
                  onDragStart={canReorder ? (e) => {
                    e.dataTransfer.effectAllowed = "move";
                    e.dataTransfer.setData(GROUP_DRAG_MIME, group.tag);
                    e.dataTransfer.setData("text/plain", group.tag);
                    updateDrop({ from: group.tag, over: null, after: false });
                  } : undefined}
                  onDragEnd={canReorder ? () => updateDrop(null) : undefined}
                  onClick={() => onToggleGroup(group.tag)}
                  {...(editable ? contextMenuProps((at, el) => setMenu({ tag: group.tag, at, anchor: el })) : {})}
                  style={capsuleStyle(group.color)}
                  className="touch-hit relative inline-flex h-5 max-w-full min-w-0 items-center gap-1 rounded-full pr-1.5 pl-2 text-label font-semibold whitespace-nowrap text-ink [@media(pointer:coarse)]:min-h-11"
                >
                  <span className="min-w-0 truncate">{group.tag}</span>
                  <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 text-ink-2 transition-transform" style={{ ...sidebarFoldMotion(!folded), transform: folded ? "rotate(-90deg)" : "none" }} />
                </button>
              </div>
              {foldedCounts && hasFoldedCounts(foldedCounts) && <StateTally chats counts={foldedCounts} />}
              {group.items.length !== 1 && <GroupCount n={group.items.length} label={t("conversation-groups.group_count", { name: group.tag, count: group.items.length })} className="shrink-0" />}
              {editable && onEdit && (
                <IconButton
                  icon="pencil"
                  size={20}
                  iconSize={12}
                  label={t("conversation-groups.edit_named", { name: group.tag })}
                  onClick={(e) => onEdit(group.tag, e.currentTarget)}
                  className="touch-hit shrink-0 opacity-0 group-hover/row:opacity-100 focus-visible:opacity-100 [@media(hover:none)]:opacity-100"
                />
              )}
            </div>
            <Collapse open={!folded} sidebarFold>
              <div className="sidebar-indent relative" inert={folded || undefined}>
                <span aria-hidden style={barStyle(group.color)} />
                {group.items.length > 0
                  ? group.items.map(renderRow)
                  : <p className="px-2 py-1 text-submeta text-ink-3">{t("conversation-groups.drop_here")}</p>}
              </div>
            </Collapse>
          </div>
        );
      })}
      {menu && <Menu items={menuItems} anchor={menu.at.anchor ?? menu.anchor} point={menu.at.point} onClose={() => setMenu(null)} width={200} />}
    </>
  );
}

export default SidebarTagGroups;
