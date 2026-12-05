import { useContext, useEffect } from "react";
import { t } from "../i18n";
import { themeKey } from "./extension-theme";
import { ExtensionThemeProvider, PaletteContext, useActiveExtensionTheme } from "./extension-theme-provider";

export { ExtensionThemeProvider, useActiveExtensionTheme };

export function ExtensionThemePicker() {
  const { available, selected, select, want } = useContext(PaletteContext);
  useEffect(() => { want(); }, [want]);
  if (!available.length) return null;
  return <div className="flex items-center gap-3 px-4 py-2.5" data-settings-row="extension-theme">
    <span className="min-w-0 flex-1 text-[13px] text-ink">{t("ui-extensionthemepicker.label")}</span>
    <select aria-label={t("ui-extensionthemepicker.label")} value={selected} onChange={(e) => select(e.target.value)} className="h-8 max-w-[60%] rounded-control bg-field px-2.5 text-[12.5px] text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)]">
      <option value="">{t("ui-extensionthemepicker.default")}</option>
      {available.map((th) => <option key={themeKey(th)} value={themeKey(th)}>{th.name} · {th.extension_name}</option>)}
    </select>
  </div>;
}
