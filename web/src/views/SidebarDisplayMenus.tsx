import { t } from "../i18n";
import {
  isDefaultRowDisplay, resetSidebarRowDisplay, restoreSidebarRowDisplay, toggleSidebarRowDisplayOption,
  useSidebarRowDisplay,
} from "../lib/sidebar-display";
import { publicPlacementsSnapshot } from "../lib/ui-placements-client";
import { Menu, toast, type MenuItem } from "../ui/atoms";
import { SIDEBAR_ROW_META_DESCRIPTORS as rows, saveDisplayEdits, useDisplayLayout, visibilityEdit } from "./display-placement-edits";
import { projectSidebarConversations, SIDEBAR_CONVERSATIONS_REGION } from "./sidebar-placements";

export function SidebarRowDisplayMenu({
  anchor,
  onClose,
}: {
  anchor: HTMLElement;
  onClose: () => void;
}) {
  const layout = useDisplayLayout();
  const prefs = useSidebarRowDisplay(layout && projectSidebarConversations(layout.base, layout.formFactor).rowDisplay);
  const edit = (id: string, shown: boolean) => visibilityEdit(SIDEBAR_CONVERSATIONS_REGION, id, shown);
  const reset = async () => {
    let undo = () => restoreSidebarRowDisplay(prefs);
    if (layout) {
      const saved = await saveDisplayEdits(layout, rows.map((row) => edit(row.placementId, true)));
      if (!saved) return;
      undo = () => {
        const base = publicPlacementsSnapshot();
        const owner = layout.base.layout.owner;
        if (base?.layout.revision !== saved.revision || base.layout.owner.hub_scope !== owner.hub_scope || base.layout.owner.manager_id !== owner.manager_id) {
          toast(t("sidebar-display.save_failed"), "error");
          return;
        }
        void saveDisplayEdits({ ...layout, base }, rows.map((row) => edit(row.placementId, prefs[row.key])));
      };
    } else {
      resetSidebarRowDisplay();
    }
    toast(t("sidebar-display.row_reset_done"), "info", { label: t("sidebar-display.undo"), run: undo });
  };
  const items: MenuItem[] = [
    ...rows.map(({ key, labelKey, icon, placementId }) => ({
      key, label: t(labelKey), icon, checkbox: true, checked: prefs[key], keepOpen: true,
      onSelect: () => layout ? void saveDisplayEdits(layout, [edit(placementId, !prefs[key])]) : toggleSidebarRowDisplayOption(key),
    })),
    { key: "reset", label: t("sidebar-display.reset"), icon: "undo", divider: true, disabled: isDefaultRowDisplay(prefs), onSelect: reset },
  ];
  return <Menu anchor={anchor} onClose={onClose} align="right" width={240} header={t("sidebar-display.row_header")} items={items} />;
}
