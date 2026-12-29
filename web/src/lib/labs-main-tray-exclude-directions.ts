import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument } from "./configuration/contract";
import { uiLabFormSource } from "./ui-lab-source";

const ID = "main-tray-exclude-directions";
const FIELD = "main_tray_exclude_directions";

function document_(enabled: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: ID,
    revision,
    title: t("settings-labs.work_area"),
    groups: [{
      id: ID,
      title: t("settings-labs.trial"),
      fields: [{
        id: FIELD,
        kind: "toggle",
        default: false,
        title: t("settings-labs.main_tray_exclude_directions_title"),
        description: t("settings-labs.main_tray_exclude_directions_hint"),
        details: [
          { title: t("settings-labs.scope"), description: shared ? t("settings-labs.scope_shared_web") : t("settings-labs.scope_browser") },
          { title: t("settings-labs.activation"), description: t("settings-labs.main_tray_exclude_directions_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.main_tray_exclude_directions_rollback") },
        ],
      }],
    }],
    values: { [FIELD]: enabled },
  };
}

export function mainTrayExcludeDirectionsLabsSource(manager?: string) {
  return uiLabFormSource(manager, "main_tray_exclude_directions", FIELD, document_);
}
