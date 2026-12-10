// Settings › Appearance › "Show in sidebar & More": which pages the sidebar and its More list show at all (#27527's
// checklist, moved here from the sliders button under the sidebar's page list). One check per built-in page, Settings
// always on (Required), the extensions' pages under their own heading, and Reset to defaults with Undo. The choice is
// this browser's (lib/sidebar-display.ts) and the sidebar follows it at once; a hidden page stays reachable from search
// and its link. Where the shown pages sit (the list or More, their order and groups) is "Sidebar pages", just above.
import { t } from "../../i18n";
import {
  isProtectedNavPage,
  resetHiddenNavPages,
  restoreHiddenNavPages,
  toggleNavPageHidden,
  useHiddenNavPages,
} from "../../lib/sidebar-display";
import { Button, cx, toast } from "../../ui/atoms";
import { CheckMark } from "../../ui/CheckMark";
import { useNavPages, type NavPage } from "../Sidebar";
import { NavPageIcon } from "../extensions/NavPageIcon";
import { Group } from "./SettingsParts";

function PageCheck({ page, shown }: { page: NavPage; shown: boolean }) {
  const required = isProtectedNavPage(page.k);
  return (
    <button
      type="button"
      role="checkbox"
      aria-checked={shown}
      disabled={required}
      data-nav-visibility={page.k}
      onClick={() => toggleNavPageHidden(page.k)}
      className={cx(
        "flex min-h-11 w-full items-center gap-3 px-3 py-2 text-left transition-colors",
        required ? "cursor-default" : "hover:bg-hover",
      )}
    >
      <CheckMark on={shown} className={required ? "opacity-60" : undefined} />
      <span aria-hidden className="flex size-7 shrink-0 items-center justify-center rounded-control bg-inset text-ink-2 shadow-hairline">
        <NavPageIcon icon={page.icon} navIconUrl={page.navIconUrl} manager={page.manager} size={14} templateSize={15} />
      </span>
      <span className="min-w-0 flex-1 break-words text-meta text-ink">{page.label}</span>
      {required && <span className="shrink-0 text-submeta text-ink-3">{t("sidebar-display.required")}</span>}
    </button>
  );
}

export function SidebarNavVisibilityGroup() {
  const { all } = useNavPages();
  const hidden = useHiddenNavPages();
  const builtIn = all.filter((p) => !p.k.startsWith("p:"));
  const extensions = all.filter((p) => p.k.startsWith("p:"));
  const shown = (p: NavPage) => isProtectedNavPage(p.k) || !hidden.has(p.k);

  const reset = () => {
    const before = resetHiddenNavPages();
    toast(t("sidebar-display.nav_reset_done"), "info", {
      label: t("sidebar-display.undo"),
      run: () => restoreHiddenNavPages(before),
    });
  };

  return (
    <Group
      anchor="sidebar-visibility"
      title={t("sidebar-display.nav_header")}
      right={hidden.size > 0 ? <Button tone="quiet" onClick={reset} className="-mb-1 h-6 px-2 text-submeta">{t("sidebar-display.reset")}</Button> : undefined}
    >
      {builtIn.map((p) => <PageCheck key={p.k} page={p} shown={shown(p)} />)}
      {extensions.length > 0 && (
        <div className="flex min-h-11 items-center bg-inset px-3 py-1.5">
          <h3 className="min-w-0 flex-1 break-words text-meta font-medium text-ink-2">{t("sidebar-display.extensions_group")}</h3>
        </div>
      )}
      {extensions.map((p) => <PageCheck key={p.k} page={p} shown={shown(p)} />)}
    </Group>
  );
}
