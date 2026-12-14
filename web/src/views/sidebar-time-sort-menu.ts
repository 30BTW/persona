// Shared menu item helper for manual immediate reorder refresh when stabilized time sorting is enabled (#31791).
import { t } from "../i18n";
import { refreshSidebarTimeOrder } from "../lib/sidebar-time-sort";
import type { MenuItem } from "../ui/atoms";

/** Returns a single "Refresh order now" menu item when stabilized time sorting is active, or an empty array otherwise. */
export function timeSortRefreshMenuItems(active: boolean, onAfter?: () => void): MenuItem[] {
  if (!active) return [];
  return [
    {
      key: "refresh-time-order",
      label: t("sidebar-display.refresh_order_now"),
      icon: "retry",
      divider: true,
      onSelect: () => {
        refreshSidebarTimeOrder();
        onAfter?.();
      },
    },
  ];
}
