// Settings › Labs: 3-tab Assistant sidebar, inline derived work popover, and session lineage (#25221).
// Off by default and stored in this browser; turning it off immediately restores the default sidebar and navigation.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";
import { sidebarDerivedNav, subscribeSidebarDerivedNav, writeSidebarDerivedNav } from "./labs";

export { SIDEBAR_DERIVED_NAV_KEY, sidebarDerivedNav, useSidebarDerivedNav } from "./labs";
export const SIDEBAR_DERIVED_NAV_ID = "sidebar-derived-nav";
const FIELD = "derived_nav";

function document_(): ConfigurationDocument {
  const on = sidebarDerivedNav();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: SIDEBAR_DERIVED_NAV_ID,
    revision: String(on),
    title: t("settings-labs.area_sidebar"),
    groups: [{
      id: "sidebar",
      title: t("settings-labs.trial"),
      fields: [{
        id: FIELD,
        kind: "toggle",
        default: false,
        title: t("settings-labs.sidebar_derived_nav_title"),
        description: t("settings-labs.sidebar_derived_nav_hint"),
        details: [
          { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
          { title: t("settings-labs.activation"), description: t("settings-labs.sidebar_derived_nav_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.sidebar_derived_nav_rollback") },
        ],
      }],
    }],
    values: { [FIELD]: on },
  };
}

export function sidebarDerivedNavLabsSource(): ConfigurationSource {
  return {
    key: `labs:${SIDEBAR_DERIVED_NAV_ID}`,
    read: async () => document_(),
    update: async (u: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), u);
      if (refused) throw refused;
      const next = u.reset?.includes(FIELD) ? false : u.changes?.[FIELD] === true;
      if (!writeSidebarDerivedNav(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: subscribeSidebarDerivedNav,
  };
}
