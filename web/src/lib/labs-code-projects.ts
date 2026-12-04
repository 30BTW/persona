// Settings › Labs: optional Code projects grouping (#22416), local to this browser and off by default. Enabling it only
// adds a choice to the existing sidebar grouping control; it does not change the current grouping or any shared data.
import { t } from "../i18n";
import { codeProjectsEnabled, subscribeCodeProjects, writeCodeProjectsEnabled } from "./code-projects-preferences";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";

export { CODE_PROJECTS_LABS_KEY, codeProjectsEnabled } from "./code-projects-preferences";
export const CODE_PROJECTS_LABS_ID = "code-projects";
const FIELD = "enabled";

function document_(): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: CODE_PROJECTS_LABS_ID,
    revision: String(codeProjectsEnabled()),
    title: t("settings-labs.area_sidebar"),
    groups: [{ id: "sidebar", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.code_projects_title"), description: t("settings-labs.code_projects_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.code_projects_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.code_projects_rollback") },
      ],
    }] }],
    values: { [FIELD]: codeProjectsEnabled() },
  };
}

export function codeProjectsLabsSource(): ConfigurationSource {
  return {
    key: `labs:${CODE_PROJECTS_LABS_ID}`,
    read: async () => document_(),
    update: async (update: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), update);
      if (refused) throw refused;
      const next = update.reset?.includes(FIELD) ? false : update.changes?.[FIELD] === true;
      if (!writeCodeProjectsEnabled(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: subscribeCodeProjects,
  };
}
