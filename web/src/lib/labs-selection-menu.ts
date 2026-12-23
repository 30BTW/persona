import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument } from "./configuration/contract";
import { uiLabFormSource } from "./ui-lab-source";

export const SELECTION_MENU_LAB_KEY = "persona.labs.selection_menu";
export const SELECTION_MENU_LABS_ID = "selection-menu";
const FIELD = "enabled";

function document_(enabled: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: SELECTION_MENU_LABS_ID,
    revision,
    title: t("settings-labs.area_selection"),
    groups: [{ id: SELECTION_MENU_LABS_ID, title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.selection_menu_title"), description: t("settings-labs.selection_menu_hint"),
      details: [
        { title: t("settings-labs.scope"), description: shared ? t("settings-labs.scope_shared_web") : t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.selection_menu_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.selection_menu_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function selectionMenuLabsSource(manager?: string) {
  return uiLabFormSource(manager, "selection_menu", FIELD, document_);
}
