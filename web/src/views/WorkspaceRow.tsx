// The right-hand workspace's tab row as drawn (#30419, views/WorkspaceTabs.tsx works out what is in it): ui/Tabs, which
// the side panel loads only once the trial is on. Kept apart from the side panel's chunk so that chunk does not list
// ui/Tabs among the files it needs, a list the first screen carries for every lazy page.
import type { ReactNode } from "react";
import { t } from "../i18n";
import type { WorkspaceTab } from "../lib/workspace";
import { Tabs, type TabItem } from "../ui/Tabs";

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
