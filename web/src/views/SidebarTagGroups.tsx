// Lazy-loaded collapsible user-pinned tag groups under "Persona chats" in the sidebar.
// Only fetched when the user has configured at least one pinned tag in `assistant.conversation_tag_filters`,
// keeping the default first-screen bundle untouched.
import type { ReactNode } from "react";
import { t } from "../i18n";
import { tagGroupFoldedCounts, type ConversationTagGroup } from "../lib/conversation-tag-groups";
import type { LeaderCounts } from "../lib/direction-names";
import { hasFoldedCounts } from "../lib/folded-counts";
import type { Session } from "../lib/types";
import { Collapse, sidebarFoldMotion } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { StateTally } from "../ui/StatusMark";
import { GroupCount } from "./SidebarParts";
import { unreadShown } from "./SidebarRows";

export interface SidebarTagGroupsProps {
  groups: readonly ConversationTagGroup<Session>[];
  isGroupFolded: (tag: string) => boolean;
  onToggleGroup: (tag: string) => void;
  counts: ReadonlyMap<string, LeaderCounts>;
  renderRow: (s: Session) => ReactNode;
}

export function SidebarTagGroups({
  groups,
  isGroupFolded,
  onToggleGroup,
  counts,
  renderRow,
}: SidebarTagGroupsProps) {
  return (
    <>
      {groups.map((group) => {
        const folded = isGroupFolded(group.tag);
        const foldedCounts = folded ? tagGroupFoldedCounts(group.items, counts, unreadShown) : null;
        return (
          <div key={group.tag} data-tag-group={group.tag}>
            <div className="flex items-center gap-1 px-2 py-0.5">
              <div role="heading" aria-level={3} className="min-w-0 flex-1 text-submeta font-semibold text-ink-3">
                <button
                  type="button"
                  aria-expanded={!folded}
                  onClick={() => onToggleGroup(group.tag)}
                  className="touch-hit relative flex w-full min-w-0 items-center gap-1 whitespace-nowrap rounded-[5px] text-left hover:text-ink-2 [@media(pointer:coarse)]:min-h-11"
                >
                  <Icon name="tag" size={10} stroke={2.2} className="shrink-0 text-ink-3" />
                  <span className="min-w-0 truncate">{group.tag}</span>
                  <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 transition-transform" style={{ ...sidebarFoldMotion(!folded), transform: folded ? "rotate(-90deg)" : "none" }} />
                </button>
              </div>
              {foldedCounts && hasFoldedCounts(foldedCounts) && <StateTally chats counts={foldedCounts} />}
              {group.items.length !== 1 && <GroupCount n={group.items.length} label={t("conversation-tag-filters.tag_group_count", { tag: group.tag, count: group.items.length })} className="shrink-0" />}
            </div>
            <Collapse open={!folded} sidebarFold>
              <div className="sidebar-indent" inert={folded || undefined}>
                {group.items.length > 0
                  ? group.items.map(renderRow)
                  : <p className="px-2 py-1 text-submeta text-ink-3">{t("conversation-tag-filters.tag_group_empty")}</p>}
              </div>
            </Collapse>
          </div>
        );
      })}
    </>
  );
}

export default SidebarTagGroups;
