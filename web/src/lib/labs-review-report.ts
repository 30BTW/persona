import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { reviewReportLab, subscribeReviewReportLab, writeReviewReportLab } from "./labs";

const ID = "review-report";
const FIELD = "review_report";

function document_(): ConfigurationDocument {
  const enabled = reviewReportLab();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: ID,
    revision: String(enabled),
    title: t("settings-labs.area_task_reviews"),
    groups: [{ id: ID, title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.review_report_title"), description: t("settings-labs.review_report_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.review_report_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.review_report_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function reviewReportLabsSource(): ConfigurationSource {
  return {
    key: `labs:${ID}`,
    read: async () => document_(),
    update: async (update) => {
      const refused = checkUpdate(document_(), update);
      if (refused) throw refused;
      const enabled = update.reset?.includes(FIELD) ? false : update.changes?.[FIELD] === true;
      if (!writeReviewReportLab(enabled)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: subscribeReviewReportLab,
  };
}
