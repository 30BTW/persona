import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument } from "./configuration/contract";
import { uiLabFormSource } from "./ui-lab-source";

export const SESSION_INSIGHTS_LAB_ID = "session-insights";
const FIELD = "session_insights";

function document_(enabled: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: SESSION_INSIGHTS_LAB_ID,
    revision,
    title: t("settings-labs.work_area"),
    groups: [
      {
        id: SESSION_INSIGHTS_LAB_ID,
        title: t("settings-labs.trial"),
        fields: [
          {
            id: FIELD,
            kind: "toggle",
            default: false,
            title: t("settings-labs.session_insights_title"),
            description: t("settings-labs.session_insights_hint"),
            details: [
              { title: t("settings-labs.scope"), description: shared ? t("settings-labs.scope_shared_web") : t("settings-labs.scope_browser") },
              { title: t("settings-labs.activation"), description: t("settings-labs.session_insights_activation") },
              { title: t("settings-labs.rollback"), description: t("settings-labs.session_insights_rollback") },
            ],
          },
        ],
      },
    ],
    values: { [FIELD]: enabled },
  };
}

export function sessionInsightsLabsSource(manager?: string) {
  return uiLabFormSource(manager, "session_insights", FIELD, document_);
}
