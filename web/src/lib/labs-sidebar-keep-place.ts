// Settings › Labs: keep the sidebar where it is when an Agent under a to-do is opened (#21604). Local to this browser
// (localStorage), off by default: off, a click reveals the matching Agents row as it always did. The Labs page draws it
// through the generic configuration form, as the terminal renderer's module (lib/labs-terminal.ts) does.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";
import { DEFAULT_SIDEBAR_KEEP_PLACE, readSidebarKeepPlace, subscribeSidebarKeepPlace, writeSidebarKeepPlace } from "./labs";

export { SIDEBAR_KEEP_PLACE_KEY, sidebarKeepPlace } from "./labs";
export const SIDEBAR_KEEP_PLACE_ID = "sidebar-keep-place";
const FIELD = "keep_place";

function document_(): ConfigurationDocument {
  const choice = readSidebarKeepPlace();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: SIDEBAR_KEEP_PLACE_ID,
    revision: String(choice),
    title: t("settings-labs.area_sidebar"),
    groups: [{ id: "sidebar", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: DEFAULT_SIDEBAR_KEEP_PLACE,
      title: t("settings-labs.sidebar_keep_place_title"), description: t("settings-labs.sidebar_keep_place_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.sidebar_keep_place_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.sidebar_keep_place_rollback") },
      ],
    }] }],
    values: { [FIELD]: choice ?? DEFAULT_SIDEBAR_KEEP_PLACE },
  };
}

export function sidebarKeepPlaceLabsSource(): ConfigurationSource {
  return {
    key: `labs:${SIDEBAR_KEEP_PLACE_ID}`,
    read: async () => document_(),
    update: async (u: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), u);
      if (refused) throw refused;
      const next = u.reset?.includes(FIELD) ? null : u.changes?.[FIELD] === true;
      if (!writeSidebarKeepPlace(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: subscribeSidebarKeepPlace,
  };
}
