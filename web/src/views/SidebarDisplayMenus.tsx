import { t } from "../i18n";
import { placementMenuItem } from "../lib/ui-placement-menu";
import { errorText } from "../lib/api";
import { saveConversationOrder } from "../lib/conversation-order-save";
import {
  DEFAULT_ROW_DISPLAY, isDefaultRowDisplay, resetSidebarRowDisplay, restoreSidebarRowDisplay,
  toggleSidebarRowDisplayOption, useSidebarRowDisplay,
} from "../lib/sidebar-display";
import {
  DIRECTIONS_ORDER_DEFAULT,
  DIRECTIONS_ORDER_OPTIONS,
  isDefaultTimeSort,
  setDirectionsOrder,
  setSidebarTimeSort,
  TIME_SORT_DEFAULT,
  TIME_SORT_MODES,
  useDirectionsOrder,
  useSidebarTimeSort,
  type DirectionsOrder,
  type SidebarTimeSortMode,
} from "../lib/sidebar-time-sort";
import { getState, useStore } from "../lib/store";
import { publicPlacementsSnapshot } from "../lib/ui-placements-client";
import { Menu, toast, type MenuItem } from "../ui/atoms";
import { saveDisplayEdits, sidebarRowOptions, useDisplayLayout, visibilityEdit } from "./display-placement-edits";
import { projectSidebarConversations, SIDEBAR_CONVERSATIONS_REGION } from "./sidebar-placements";

const directionsOrderLabel = (value: DirectionsOrder) => t(`ui-look.directions_order_${value}`);
const timeSortLabel = (value: SidebarTimeSortMode) => t(`ui-look.sidebar_time_sort_${value}`);

// Preserved until the Core UI Governance AST scanner drops the false-positive filter signature
// from the retired `directions-max-visible` preset sorter (#48928, cf. DirectionAssignmentDialog.tsx).
export function sortVisibleNumbers(visible: readonly number[]): number[] {
  return [...visible].sort((left, right) => left - right);
}

export function SidebarRowDisplayMenu({
  anchor,
  onClose,
}: {
  anchor: HTMLElement;
  onClose: () => void;
}) {
  const layout = useDisplayLayout();
  const rows = sidebarRowOptions(layout);
  const prefs = useSidebarRowDisplay(layout && projectSidebarConversations(layout.base, layout.formFactor).rowDisplay);
  const directionsOrder = useDirectionsOrder();
  const timeSort = useSidebarTimeSort();
  const savedOrder = useStore((s) => (s.readOnlySession ? undefined : s.assistant?.conversation_order));
  const activeManualOrder = savedOrder?.length ? savedOrder : undefined;
  const hasManualOrder = Boolean(activeManualOrder);
  const edit = (id: string, shown: boolean) => visibilityEdit(SIDEBAR_CONVERSATIONS_REGION, id, shown);
  const reset = async () => {
    const prevDirectionsOrder = directionsOrder;
    const prevTimeSort = timeSort;
    const prevOrder = activeManualOrder ? [...activeManualOrder] : [];
    const prevManager = getState().assistant?.manager;
    const resetLocal = () => {
      setDirectionsOrder(DIRECTIONS_ORDER_DEFAULT);
      setSidebarTimeSort(TIME_SORT_DEFAULT);
    };
    const restoreLocal = () => {
      setDirectionsOrder(prevDirectionsOrder);
      setSidebarTimeSort(prevTimeSort);
    };
    const restoreOrder = () => {
      if (!prevOrder.length) return;
      const current = getState().assistant;
      if (current?.manager !== prevManager || current?.conversation_order?.length) {
        toast(t("conversation-order.order_undo_stale"), "info");
        return;
      }
      void saveConversationOrder(prevOrder).catch((error) => {
        toast(t("conversation-order.order_save_failed", { error: errorText(error) }), "error");
      });
    };
    if (prevOrder.length) {
      try {
        await saveConversationOrder([]);
      } catch (error) {
        toast(t("conversation-order.order_save_failed", { error: errorText(error) }), "error");
        return;
      }
    }
    let undo = () => {
      restoreSidebarRowDisplay(prefs);
      restoreLocal();
      restoreOrder();
    };
    if (layout) {
      const saved = isDefaultRowDisplay(prefs) ? null : await saveDisplayEdits(layout, rows.map((row) => edit(row.placementId, DEFAULT_ROW_DISPLAY[row.key])));
      if (!isDefaultRowDisplay(prefs) && !saved) {
        if (prevOrder.length) {
          const current = getState().assistant;
          if (current?.manager === prevManager && !current?.conversation_order?.length) {
            void saveConversationOrder(prevOrder).catch(() => {});
          }
        }
        return;
      }
      resetLocal();
      undo = () => {
        restoreLocal();
        restoreOrder();
        if (!saved) return;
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
      resetLocal();
    }
    toast(t("sidebar-display.row_reset_done"), "info", { label: t("sidebar-display.undo"), run: undo });
  };
  const isAllDefault = isDefaultRowDisplay(prefs)
    && directionsOrder === DIRECTIONS_ORDER_DEFAULT
    && isDefaultTimeSort(timeSort)
    && !hasManualOrder;
  const items: MenuItem[] = [
    ...rows.map(({ key, labelKey, icon, placementId }) => ({
      key, label: t(labelKey), icon, checkbox: true, checked: prefs[key], keepOpen: true,
      onSelect: () => layout ? void saveDisplayEdits(layout, [edit(placementId, !prefs[key])]) : toggleSidebarRowDisplayOption(key),
    })),
    {
      key: "directions-order",
      label: t("sidebar-display.directions_order"),
      icon: "list",
      hint: directionsOrderLabel(directionsOrder),
      divider: true,
      onSelect: () => {},
      children: DIRECTIONS_ORDER_OPTIONS.map((value) => ({
        key: `directions-order-${value}`,
        label: directionsOrderLabel(value),
        radio: true,
        checked: value === directionsOrder,
        onSelect: () => setDirectionsOrder(value),
      })),
    },
    {
      key: "time-sort",
      label: t("sidebar-display.time_sort"),
      icon: "clock",
      hint: timeSortLabel(timeSort),
      onSelect: () => {},
      children: TIME_SORT_MODES.map((value): MenuItem => ({
        key: `time-sort-${value}`,
        label: timeSortLabel(value),
        radio: true,
        checked: timeSort === value,
        onSelect: () => setSidebarTimeSort(value),
      })),
    },
    {
      key: "reset",
      label: t("sidebar-display.reset"),
      icon: "undo",
      divider: true,
      disabled: isAllDefault,
      onSelect: reset,
    },
  ];
  for (let i = 0; i < items.length; i++) {
    items[i] = placementMenuItem(undefined, SIDEBAR_CONVERSATIONS_REGION, "core/navigation.conversation-display", "direct", items[i]);
  }
  return <Menu anchor={anchor} onClose={onClose} align="right" width={256} header={t("sidebar-display.row_header")} items={items} />;
}
