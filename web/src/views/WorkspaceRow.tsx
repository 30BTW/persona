// The right-hand workspace as drawn (#30419, views/WorkspaceTabs.tsx works out what is in it): its tab row (ui/Tabs) and,
// beside a Persona chat, the picker of the Agent it follows. The side panel loads it only once the trial is on, apart
// from its own chunk, so that chunk does not list ui/Tabs, the menu or the marks among the files it needs: a list the
// first screen carries for every lazy page.
import type { ReactNode } from "react";
import { t } from "../i18n";
import { useStore } from "../lib/store";
import type { WorkspaceTab } from "../lib/workspace";
import { cx, Menu, useMenu, type MenuItem } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { PANEL_TITLE_TEXT } from "../ui/PanelHeader";
import { StatusMark } from "../ui/StatusMark";
import { Tabs, type TabItem } from "../ui/Tabs";
// types only from WorkspaceTabs: a value imported from it would make that module a chunk shared by two lazy parts
import type { ChatAgent } from "./WorkspaceTabs";

export function WorkspaceTabRow({ items, value, onChange, onClose, end }: {
  items: TabItem<WorkspaceTab>[];
  value: WorkspaceTab;
  onChange: (id: WorkspaceTab) => void;
  onClose: () => void;
  end: ReactNode;
}) {
  return (
    <Tabs
      items={items}
      value={value}
      onChange={onChange}
      label={t("sidepanel.workspace")}
      onClose={onClose}
      closeLabel={t("side-question.close_tab")}
      end={end}
      data-workspace-tabs=""
      className="shrink-0 flex-nowrap px-3 pt-2"
    />
  );
}

/** The Agent a Persona chat's workspace follows, as the slim bar's title: its state, name and computer; a menu of the
 *  chat's Agents changes it, the tab shown staying. */
export function SubjectPicker({ agents, shown, onPick }: { agents: readonly ChatAgent[]; shown?: ChatAgent; onPick: (a: ChatAgent) => void }) {
  const menu = useMenu();
  const machines = useStore((s) => s.machines);
  const where = (mid: string) => machines.find((m) => m.id === mid)?.name || mid;
  const items: MenuItem[] = agents.map((a) => ({
    key: a.key, label: a.label, state: a.state, hint: where(a.mid), radio: true, checked: a === shown, onSelect: () => onPick(a),
  }));
  return (
    <div className="min-w-0 flex-1">
      <button
        type="button"
        data-workspace-subject={shown?.key ?? ""}
        aria-haspopup="menu"
        aria-expanded={Boolean(menu.anchor)}
        aria-label={t("sidepanel.pick_agent")}
        onClick={menu.open}
        className="touch-hit -ml-1.5 flex max-w-full min-w-0 items-center gap-1.5 rounded-control px-1.5 py-1 text-left hover:bg-hover"
      >
        {shown?.state && <StatusMark state={shown.state} size="sm" label={false} />}
        <span className={cx("min-w-0 truncate", PANEL_TITLE_TEXT)}>{shown?.label ?? ""}</span>
        {shown && <span className="shrink-0 text-submeta text-ink-3">· {where(shown.mid)}</span>}
        <Icon name="chevron" size={12} stroke={2.1} className="shrink-0 text-ink-3" />
      </button>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} items={items} width={320} />}
    </div>
  );
}
