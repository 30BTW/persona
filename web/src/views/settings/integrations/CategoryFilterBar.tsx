// Compact dropdown filter bar (source, category, configuration status), search field,
// layout switcher, and collapsible advanced built-in capabilities section (#28451, #49345).
// Lives inside the lazy Settings › Integrations chunk so first-screen bundle delta stays 0 B.
import { useId, useMemo, useRef, type ReactNode } from "react";
import { t } from "../../../i18n";
import type { IntegrationCategoryID, IntegrationCategoryMeta } from "../../../lib/capabilities-catalog-wire";
import { Collapse, cx, Menu, useMenu, type MenuItem } from "../../../ui/atoms";
import { Icon, type IconName } from "../../../ui/icons";
import { SearchField } from "../../../ui/SearchField";
import { Group } from "../SettingsParts";
import { settingsSelectTriggerClass } from "../SettingsSelect";
import type {
  IntegrationConfigStatusFilter,
  IntegrationListLayout,
  IntegrationSourceFilter,
  IntegrationTone,
} from "./catalog";
import { resolveCategoryIcon } from "./projectedCatalog";

const ALL_CATEGORY_VALUE = "__all__";

const DOT_CLASS: Record<IntegrationTone, string> = {
  green: "bg-green",
  orange: "bg-orange",
  red: "bg-red",
  idle: "bg-line-strong",
};

interface FilterSelectOption<T extends string> {
  value: T;
  label: string;
  count?: number;
  icon?: IconName;
  dot?: "red" | "orange";
  dividerBefore?: boolean;
}

/** Compact Settings-style dropdown built on Persona's Menu popover, supporting icons, status dots, and counts. */
export function IntegrationFilterSelect<T extends string>({
  value,
  options,
  onChange,
  ariaLabel,
  active = false,
  disabled = false,
  showCount = true,
  align = "left",
  menuWidth = 220,
  testId,
  dataAttr,
  className,
}: {
  value: T;
  options: readonly FilterSelectOption<T>[];
  onChange: (value: T) => void;
  ariaLabel: string;
  active?: boolean;
  disabled?: boolean;
  showCount?: boolean;
  align?: "left" | "right";
  menuWidth?: number;
  testId?: string;
  dataAttr?: Record<string, string>;
  className?: string;
}) {
  const menu = useMenu();
  const triggerRef = useRef<HTMLButtonElement>(null);
  const isDisabled = disabled || options.length === 0;
  const open = Boolean(menu.anchor) && !isDisabled;
  const selected = options.find((opt) => opt.value === value) ?? options[0];

  const items: MenuItem[] = options.map((opt) => ({
    key: opt.value || "__empty__",
    label: opt.label,
    icon: opt.dot ? undefined : opt.icon,
    lead: opt.dot ? (
      <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", DOT_CLASS[opt.dot])} />
    ) : undefined,
    hint: showCount && opt.count !== undefined ? String(opt.count) : undefined,
    divider: opt.dividerBefore,
    radio: true,
    checked: opt.value === value,
    onSelect: () => {
      if (opt.value !== value) onChange(opt.value);
    },
  }));

  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={ariaLabel}
        data-testid={testId}
        data-settings-select=""
        data-value={value}
        disabled={isDisabled}
        {...dataAttr}
        onClick={(e) => {
          if (isDisabled) return;
          menu.open(e);
        }}
        onKeyDown={(e) => {
          if (isDisabled || open) return;
          if (e.key === "ArrowDown" || e.key === "ArrowUp" || e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            menu.openAt(triggerRef.current);
          }
        }}
        className={cx(
          settingsSelectTriggerClass,
          "w-auto shrink-0 gap-1.5 px-2.5 text-label whitespace-nowrap",
          active && "bg-accent-tint font-medium text-accent-ink shadow-[0_0_0_1px_var(--accent)]",
          open && !active && "bg-hover shadow-[0_0_0_1px_var(--line-strong)]",
          className,
        )}
      >
        {selected?.dot ? (
          <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", DOT_CLASS[selected.dot])} />
        ) : selected?.icon ? (
          <Icon
            name={selected.icon}
            size={13}
            className={cx("shrink-0", active ? "text-accent-ink" : "text-ink-3")}
          />
        ) : null}
        <span className="max-w-36 truncate">{selected?.label ?? ""}</span>
        {showCount && selected?.count !== undefined && (
          <span className={cx("shrink-0 tabular-nums text-submeta", active ? "text-accent-ink" : "text-ink-3")}>
            {selected.count}
          </span>
        )}
        <Icon
          name="chevron"
          size={11}
          stroke={2}
          className={cx(
            "shrink-0 transition-transform duration-150",
            active ? "text-accent-ink" : "text-ink-3",
            open && "rotate-180",
          )}
        />
      </button>
      {open && (
        <Menu
          items={items}
          anchor={menu.anchor}
          onClose={menu.close}
          align={align}
          width={Math.max(triggerRef.current?.offsetWidth ?? 0, menuWidth)}
          maxHeight={320}
        />
      )}
    </>
  );
}

/** Shared configuration status dropdown used by both category-enabled and legacy fallback toolbars. */
export function ConfigStatusSelect({
  configStatus,
  onConfigStatus,
  statusCounts,
  loaded,
  align = "left",
}: {
  configStatus: IntegrationConfigStatusFilter;
  onConfigStatus: (next: IntegrationConfigStatusFilter) => void;
  statusCounts: Record<IntegrationConfigStatusFilter, number>;
  loaded: boolean;
  align?: "left" | "right";
}) {
  const options: FilterSelectOption<IntegrationConfigStatusFilter>[] = [
    {
      value: "all",
      label: t("settings-integrations.status_filter_all"),
      count: statusCounts.all,
      icon: "sliders",
    },
    {
      value: "configured",
      label: t("settings-integrations.status_filter_configured"),
      count: statusCounts.configured,
      icon: "check",
    },
    {
      value: "unconfigured",
      label: t("settings-integrations.status_filter_unconfigured"),
      count: statusCounts.unconfigured,
      icon: "eyeOff",
    },
  ];

  return (
    <IntegrationFilterSelect<IntegrationConfigStatusFilter>
      value={configStatus}
      options={options}
      onChange={onConfigStatus}
      ariaLabel={t("settings-integrations.status_filter_label")}
      active={configStatus !== "all"}
      showCount={loaded}
      align={align}
      menuWidth={208}
      testId="integrations-status-select"
      dataAttr={{ "data-integrations-status-select": "" }}
    />
  );
}

export interface CapabilityControlsBarProps {
  categories: readonly IntegrationCategoryMeta[];
  sourceFilter: IntegrationSourceFilter;
  onSourceFilter: (next: IntegrationSourceFilter) => void;
  sourceCounts: Record<IntegrationSourceFilter, number>;
  hasRedAttention: boolean;
  selectedCategory: IntegrationCategoryID | null;
  onSelectCategory: (next: IntegrationCategoryID | null) => void;
  configStatus: IntegrationConfigStatusFilter;
  onConfigStatus: (next: IntegrationConfigStatusFilter) => void;
  statusCounts: Record<IntegrationConfigStatusFilter, number>;
  searchQuery: string;
  onSearchChange: (next: string) => void;
  listLayout: IntegrationListLayout;
  onListLayout: (next: IntegrationListLayout) => void;
  loaded: boolean;
}

export function CapabilityControlsBar({
  categories,
  sourceFilter,
  onSourceFilter,
  sourceCounts,
  hasRedAttention,
  selectedCategory,
  onSelectCategory,
  configStatus,
  onConfigStatus,
  statusCounts,
  searchQuery,
  onSearchChange,
  listLayout,
  onListLayout,
  loaded,
}: CapabilityControlsBarProps) {
  const nonEmptyCategories = useMemo(
    () => categories.filter((c) => c.count > 0 || c.id === selectedCategory),
    [categories, selectedCategory],
  );

  const sourceOptions = useMemo<FilterSelectOption<IntegrationSourceFilter>[]>(
    () => [
      { value: "all", label: t("settings-integrations.source_all"), count: sourceCounts.all, icon: "grid" },
      { value: "installed", label: t("settings-integrations.source_installed"), count: sourceCounts.installed, icon: "plug" },
      { value: "builtin", label: t("settings-integrations.source_builtin"), count: sourceCounts.builtin, icon: "layers" },
      ...(sourceCounts.attention > 0 || sourceFilter === "attention"
        ? [{
            value: "attention" as const,
            label: t("settings-integrations.filter_attention"),
            count: sourceCounts.attention,
            dot: (hasRedAttention ? "red" : "orange") as "red" | "orange",
            dividerBefore: true,
          }]
        : []),
    ],
    [sourceCounts, sourceFilter, hasRedAttention],
  );

  const categoryOptions = useMemo<FilterSelectOption<string>[]>(
    () => [
      {
        value: ALL_CATEGORY_VALUE,
        label: t("settings-integrations.categories_all"),
        count: sourceCounts.all,
        icon: "filter",
      },
      ...nonEmptyCategories.map((cat, idx) => ({
        value: cat.id as string,
        label: cat.label,
        count: cat.count,
        icon: resolveCategoryIcon(cat.icon),
        dividerBefore: idx === 0,
      })),
    ],
    [nonEmptyCategories, sourceCounts.all],
  );

  return (
    <div data-integrations-controls className="flex flex-wrap items-center justify-between gap-2">
      <div
        role="group"
        aria-label={t("settings-integrations.filter_group_label")}
        data-integrations-filters
        data-integrations-source-filters
        data-integrations-categories
        className="flex min-w-0 flex-wrap items-center gap-2"
      >
        <IntegrationFilterSelect<IntegrationSourceFilter>
          value={sourceFilter}
          options={sourceOptions}
          onChange={onSourceFilter}
          ariaLabel={t("settings-integrations.source_filter_label")}
          active={sourceFilter !== "all"}
          showCount={loaded}
          align="left"
          menuWidth={208}
          testId="integrations-source-select"
          dataAttr={{ "data-integrations-source-select": "" }}
        />

        {categories.length > 0 && (
          <IntegrationFilterSelect<string>
            value={selectedCategory ?? ALL_CATEGORY_VALUE}
            options={categoryOptions}
            onChange={(next) => onSelectCategory(next === ALL_CATEGORY_VALUE ? null : (next as IntegrationCategoryID))}
            ariaLabel={t("settings-integrations.categories_label")}
            active={selectedCategory !== null}
            showCount={loaded}
            align="left"
            menuWidth={248}
            testId="integrations-category-select"
            dataAttr={{ "data-integrations-category-picker": "" }}
          />
        )}

        <ConfigStatusSelect
          configStatus={configStatus}
          onConfigStatus={onConfigStatus}
          statusCounts={statusCounts}
          loaded={loaded}
        />
      </div>

      <div data-integrations-view-prefs className="flex min-w-0 flex-1 flex-wrap items-center justify-end gap-2 sm:flex-none">
        <div data-integrations-search className="min-w-40 flex-1 sm:w-52 sm:flex-none">
          <SearchField
            value={searchQuery}
            onChange={onSearchChange}
            placeholder={t("settings-integrations.search_placeholder")}
            label={t("settings-integrations.search_label")}
            tone="surface"
            size="sm"
          />
        </div>

        <div
          role="radiogroup"
          aria-label={t("settings-integrations.layout_label")}
          data-integrations-layout-switch
          className="inline-flex h-8 shrink-0 items-center rounded-control bg-inset p-0.5 shadow-hairline"
        >
          {(
            [
              { id: "flat", icon: "list", labelKey: "settings-integrations.layout_flat" },
              { id: "grouped", icon: "layers", labelKey: "settings-integrations.layout_grouped_category" },
            ] as const
          ).map((option) => {
            const active = listLayout === option.id;
            return (
              <button
                key={option.id}
                type="button"
                role="radio"
                aria-checked={active}
                data-integration-layout={option.id}
                onClick={() => onListLayout(option.id)}
                className={cx(
                  "inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-2.5 text-label whitespace-nowrap transition-colors",
                  active
                    ? "bg-surface font-medium text-ink shadow-hairline"
                    : "text-ink-3 hover:text-ink-2",
                )}
              >
                <Icon name={option.icon} size={12} className="shrink-0" />
                <span>{t(option.labelKey)}</span>
              </button>
            );
          })}
        </div>
      </div>
    </div>
  );
}

export function AdvancedBuiltinGroup({
  count,
  open,
  onToggle,
  children,
}: {
  count: number;
  open: boolean;
  onToggle: () => void;
  children: ReactNode;
}) {
  const contentId = useId();
  return (
    <div data-integration-group="advanced-builtin">
      <Group anchor="advanced-builtin">
        <button
          type="button"
          data-integrations-advanced-toggle
          aria-expanded={open}
          aria-controls={contentId}
          onClick={onToggle}
          className="flex w-full items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-hover"
        >
          <span className="flex size-8 shrink-0 items-center justify-center rounded-control bg-inset text-ink-2 shadow-hairline">
            <Icon name="sliders" size={14} />
          </span>
          <span className="min-w-0 flex-1">
            <span className="block truncate text-meta font-medium text-ink">
              {t("settings-integrations.group_advanced_builtin", { count })}
            </span>
            <span className="mt-0.5 block truncate text-submeta text-ink-3">
              {t("settings-integrations.group_advanced_builtin_hint")}
            </span>
          </span>
          <Icon
            name="chevron"
            size={12}
            stroke={2}
            className="shrink-0 text-ink-3 motion-safe:transition-transform"
            style={{ transform: open ? "none" : "rotate(-90deg)" }}
          />
        </button>
        <Collapse open={open}>
          <div id={contentId} data-integrations-advanced-items className="divide-y divide-line border-t border-line">
            {children}
          </div>
        </Collapse>
      </Group>
    </div>
  );
}
