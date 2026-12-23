import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument } from "./configuration/contract";
import { uiLabFormSource } from "./ui-lab-source";

export const WORKSPACE_LAB_KEY = "persona.labs.side_workspace";
export const WORKSPACE_LABS_ID = "side-workspace";
const FIELD = "enabled";

function document_(enabled: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: WORKSPACE_LABS_ID,
    revision,
    title: t("settings-labs.area_side_panel"),
    groups: [{ id: WORKSPACE_LABS_ID, title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.side_workspace_title"), description: t("settings-labs.side_workspace_hint"),
      details: [
        { title: t("settings-labs.scope"), description: shared ? t("settings-labs.scope_shared_web") : t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.side_workspace_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.side_workspace_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function workspaceLabsSource(manager?: string) {
  return uiLabFormSource(manager, "side_workspace", FIELD, document_);
}
