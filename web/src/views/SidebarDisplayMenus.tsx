// Lazy-loaded display-options checklist menus for the Web sidebar (#27527).
// Loaded on hover/focus/click from SidebarDisplayControls so menu copy and rendering stay off the first screen.
import { t } from "../i18n";
import {
  isDefaultRowDisplay,
  isProtectedNavPage,
  resetHiddenNavPages,
  resetSidebarRowDisplay,
  restoreHiddenNavPages,
  restoreSidebarRowDisplay,
  toggleNavPageHidden,
  toggleSidebarRowDisplayOption,
  useHiddenNavPages,
  useSidebarRowDisplay,
} from "../lib/sidebar-display";
import { Menu, toast, type MenuItem } from "../ui/atoms";
import { NavPageIcon } from "./extensions/NavPageIcon";
import { pageIconStyle, useNavPages, type NavPage } from "./SidebarParts";

export function SidebarRowDisplayMenu({ anchor, onClose }: { anchor: HTMLElement; onClose: () => void }) {
  const prefs = useSidebarRowDisplay();
  const isDefault = isDefaultRowDisplay(prefs);
  const reset = () => {
    const before = resetSidebarRowDisplay();
    toast(t("sidebar-display.row_reset_done"), "info", {
      label: t("sidebar-display.undo"),
      run: () => restoreSidebarRowDisplay(before),
    });
  };
  const items: MenuItem[] = [
    {
      key: "machineBadge",
      label: t("sidebar-display.machine_badge"),
      icon: "machine",
      checkbox: true,
      checked: prefs.machineBadge,
      keepOpen: true,
      onSelect: () => toggleSidebarRowDisplayOption("machineBadge"),
    },
    {
      key: "originMark",
      label: t("sidebar-display.origin_mark"),
      icon: "fork",
      checkbox: true,
      checked: prefs.originMark,
      keepOpen: true,
      onSelect: () => toggleSidebarRowDisplayOption("originMark"),
    },
    {
      key: "timestamp",
      label: t("sidebar-display.timestamp"),
      icon: "clock",
      checkbox: true,
      checked: prefs.timestamp,
      keepOpen: true,
      onSelect: () => toggleSidebarRowDisplayOption("timestamp"),
    },
    {
      key: "secondaryHints",
      label: t("sidebar-display.secondary_hints"),
      icon: "info",
      checkbox: true,
      checked: prefs.secondaryHints,
      keepOpen: true,
      onSelect: () => toggleSidebarRowDisplayOption("secondaryHints"),
    },
    {
      key: "reset",
      label: t("sidebar-display.reset"),
      icon: "undo",
      divider: true,
      disabled: isDefault,
      onSelect: reset,
    },
  ];
  return (
    <Menu
      anchor={anchor}
      onClose={onClose}
      align="right"
      width={240}
      header={t("sidebar-display.row_header")}
      items={items}
    />
  );
}

export function SidebarNavDisplayMenu({ anchor, onClose, align = "right" }: { anchor: HTMLElement; onClose: () => void; align?: "left" | "right" }) {
  const { all } = useNavPages();
  const hidden = useHiddenNavPages();
  const builtIn = all.filter((p) => !p.k.startsWith("p:"));
  const extensions = all.filter((p) => p.k.startsWith("p:"));

  const toItem = (p: NavPage): MenuItem => {
    const protectedPage = isProtectedNavPage(p.k);
    const visible = protectedPage || !hidden.has(p.k);
    return {
      key: p.k,
      label: p.label,
      lead: (
        <span className="text-ink-3" style={pageIconStyle(p.color, false)}>
          <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={14} templateSize={15} />
        </span>
      ),
      checkbox: true,
      checked: visible,
      disabled: protectedPage,
      hint: protectedPage ? t("sidebar-display.required") : undefined,
      keepOpen: true,
      onSelect: () => toggleNavPageHidden(p.k),
    };
  };

  const reset = () => {
    const before = resetHiddenNavPages();
    toast(t("sidebar-display.nav_reset_done"), "info", {
      label: t("sidebar-display.undo"),
      run: () => restoreHiddenNavPages(before),
    });
  };

  const items: MenuItem[] = [
    ...builtIn.map(toItem),
    ...(extensions.length > 0
      ? [
          {
            key: "-extensions",
            label: t("sidebar-display.extensions_group"),
            heading: true,
            divider: builtIn.length > 0,
            onSelect: () => {},
          },
          ...extensions.map(toItem),
        ]
      : []),
    {
      key: "reset",
      label: t("sidebar-display.reset"),
      icon: "undo",
      divider: true,
      disabled: hidden.size === 0,
      onSelect: reset,
    },
  ];

  return (
    <Menu
      anchor={anchor}
      onClose={onClose}
      align={align}
      width={248}
      header={t("sidebar-display.nav_header")}
      items={items}
    />
  );
}
