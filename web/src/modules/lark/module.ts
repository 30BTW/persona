// The optional Lark connector module: provides the shortcut row in Settings › Connectors › Lark pointing to
// the first-class Settings › Messages page. The Messages surface itself (`/messages`) and its sidebar/phone
// navigation entries live in the default panel (`src/views/messages/`), independent of this optional module.
import { byLanguage, t, type CatalogModule } from "../../i18n";
import { moduleFeature } from "../../core/module-flags";
import { defineModule } from "../../core/module-host";

export const lark = defineModule({
  id: "lark",
  feature: moduleFeature("lark"),
  title: () => t("sidebar.module_lark"),
  description: () => t("sidebar.module_lark_hint"),
  settingsRows: ["connectors.lark"],
  i18nNamespaces: ["lark-homeswitch"],
  locales: byLanguage(import.meta.glob<CatalogModule>("../../i18n/locales/*/_meta.json", { query: "?catalog=module-lark" })),
  load: () => import("./lark-code").then((m) => m.code),
});
