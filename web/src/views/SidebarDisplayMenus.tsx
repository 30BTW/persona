import { t } from "../i18n";
import {
  DIRECTIONS_MAX_VISIBLE_DEFAULT, DIRECTIONS_MAX_VISIBLE_PRESETS, setDirectionsMaxVisible, useDirectionsMaxVisible,
} from "../lib/sidebar-directions";
import {
  isDefaultRowDisplay, resetSidebarRowDisplay, restoreSidebarRowDisplay, toggleSidebarRowDisplayOption,
  useSidebarRowDisplay,
} from "../lib/sidebar-display";
import {
  DEFAULT_TIME_SORT,
  DIRECTIONS_ORDER_DEFAULT,
  DIRECTIONS_ORDER_OPTIONS,
  isDefaultTimeSort,
  restoreSidebarTimeSort,
  setDirectionsOrder,
  setSidebarTimeSort,
  TIME_SORT_BUCKETS,
  TIME_SORT_REFRESHES,
  useDirectionsOrder,
  useSidebarTimeSort,
  type DirectionsOrder,
  type TimeSortBucket,
  type TimeSortRefresh,
} from "../lib/sidebar-time-sort";
import { publicPlacementsSnapshot } from "../lib/ui-placements-client";
import { Menu, toast, type MenuItem } from "../ui/atoms";
import { SIDEBAR_ROW_META_DESCRIPTORS as rows, saveDisplayEdits, useDisplayLayout, visibilityEdit } from "./display-placement-edits";
import { projectSidebarConversations, SIDEBAR_CONVERSATIONS_REGION } from "./sidebar-placements";
import { timeSortRefreshMenuItems } from "./sidebar-time-sort-menu";

const directionsOrderLabel = (value: DirectionsOrder) => t(`ui-look.directions_order_${value}`);
const timeBucketLabel = (value: TimeSortBucket) => t(`ui-look.time_bucket_${value}`);
const timeRefreshLabel = (value: TimeSortRefresh) => t(`ui-look.time_refresh_${value}`);

export function SidebarRowDisplayMenu({
  anchor,
  onClose,
}: {
  anchor: HTMLElement;
  onClose: () => void;
}) {
  const layout = useDisplayLayout();
  const prefs = useSidebarRowDisplay(layout && projectSidebarConversations(layout.base, layout.formFactor).rowDisplay);
  const maxDirections = useDirectionsMaxVisible();
  const directionsOrder = useDirectionsOrder();
  const timeSort = useSidebarTimeSort();
  const directionOptions: readonly number[] = (DIRECTIONS_MAX_VISIBLE_PRESETS as readonly number[]).includes(maxDirections)
    ? DIRECTIONS_MAX_VISIBLE_PRESETS
    : [...DIRECTIONS_MAX_VISIBLE_PRESETS, maxDirections].sort((left, right) => left - right);
  const directionLabel = (value: number) => (value === 0 ? t("sidebar-display.unlimited") : String(value));
  const timeSortHint = timeSort.enabled
    ? `${timeBucketLabel(timeSort.bucket)} · ${timeRefreshLabel(timeSort.refresh)}`
    : t("sidebar-display.time_sort_off");
  const edit = (id: string, shown: boolean) => visibilityEdit(SIDEBAR_CONVERSATIONS_REGION, id, shown);
  const reset = async () => {
    const prevMaxDirections = maxDirections;
    const prevDirectionsOrder = directionsOrder;
    const prevTimeSort = timeSort;
    const resetLocal = () => {
      setDirectionsMaxVisible(DIRECTIONS_MAX_VISIBLE_DEFAULT);
      setDirectionsOrder(DIRECTIONS_ORDER_DEFAULT);
      restoreSidebarTimeSort(DEFAULT_TIME_SORT);
    };
    const restoreLocal = () => {
      setDirectionsMaxVisible(prevMaxDirections);
      setDirectionsOrder(prevDirectionsOrder);
      restoreSidebarTimeSort(prevTimeSort);
    };
    let undo = () => {
      restoreSidebarRowDisplay(prefs);
      restoreLocal();
    };
    if (layout) {
      const saved = isDefaultRowDisplay(prefs) ? null : await saveDisplayEdits(layout, rows.map((row) => edit(row.placementId, true)));
      if (!isDefaultRowDisplay(prefs) && !saved) return;
      resetLocal();
      undo = () => {
        restoreLocal();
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
    && maxDirections === DIRECTIONS_MAX_VISIBLE_DEFAULT
    && directionsOrder === DIRECTIONS_ORDER_DEFAULT
    && isDefaultTimeSort(timeSort);
  const items: MenuItem[] = [
    ...rows.map(({ key, labelKey, icon, placementId }) => ({
      key, label: t(labelKey), icon, checkbox: true, checked: prefs[key], keepOpen: true,
      onSelect: () => layout ? void saveDisplayEdits(layout, [edit(placementId, !prefs[key])]) : toggleSidebarRowDisplayOption(key),
    })),
    {
      key: "directions-max-visible",
      label: t("sidebar-display.directions_max_visible"),
      icon: "layers",
      hint: directionLabel(maxDirections),
      divider: true,
      onSelect: () => {},
      children: directionOptions.map((value) => ({
        key: `directions-max-visible-${value}`,
        label: directionLabel(value),
        radio: true,
        checked: value === maxDirections,
        onSelect: () => setDirectionsMaxVisible(value),
      })),
    },
    {
      key: "directions-order",
      label: t("sidebar-display.directions_order"),
      icon: "list",
      hint: directionsOrderLabel(directionsOrder),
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
      hint: timeSortHint,
      onSelect: () => {},
      children: [
        {
          key: "time-sort-enabled",
          label: t("sidebar-display.time_sort_enable"),
          checkbox: true,
          checked: timeSort.enabled,
          keepOpen: true,
          onSelect: () => setSidebarTimeSort({ enabled: !timeSort.enabled }),
        },
        ...(timeSort.enabled ? [
          { key: "time-sort-bucket-heading", label: t("ui-look.sidebar_time_sort_bucket"), heading: true, divider: true, onSelect: () => {} },
          ...TIME_SORT_BUCKETS.map((value): MenuItem => ({
            key: `time-sort-bucket-${value}`,
            label: timeBucketLabel(value),
            radio: true,
            checked: timeSort.bucket === value,
            keepOpen: true,
            onSelect: () => setSidebarTimeSort({ bucket: value }),
          })),
          { key: "time-sort-refresh-heading", label: t("ui-look.sidebar_time_sort_refresh"), heading: true, divider: true, onSelect: () => {} },
          ...TIME_SORT_REFRESHES.map((value): MenuItem => ({
            key: `time-sort-refresh-${value}`,
            label: timeRefreshLabel(value),
            radio: true,
            checked: timeSort.refresh === value,
            keepOpen: true,
            onSelect: () => setSidebarTimeSort({ refresh: value }),
          })),
        ] : []),
      ],
    },
    ...timeSortRefreshMenuItems(timeSort.enabled),
    {
      key: "reset",
      label: t("sidebar-display.reset"),
      icon: "undo",
      divider: true,
      disabled: isAllDefault,
      onSelect: reset,
    },
  ];
  return <Menu anchor={anchor} onClose={onClose} align="right" width={256} header={t("sidebar-display.row_header")} items={items} />;
}
