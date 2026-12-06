import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { subscribeVerifyDrawer, verifyDrawerEnabled, writeVerifyDrawer } from "./labs";

export const VERIFY_DRAWER_LABS_ID = "verify-drawer";
export const VERIFY_DRAWER_FIELD = "enabled";

function document_(): ConfigurationDocument {
  const enabled = verifyDrawerEnabled();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: VERIFY_DRAWER_LABS_ID,
    revision: String(enabled),
    title: t("settings-labs.work_area"),
    groups: [{ id: "assistant", title: t("settings-labs.trial"), fields: [{
      id: VERIFY_DRAWER_FIELD, kind: "toggle", default: false,
      title: t("settings-labs.verify_drawer_title"), description: t("settings-labs.verify_drawer_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.verify_drawer_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.verify_drawer_rollback") },
      ],
    }] }],
    values: { [VERIFY_DRAWER_FIELD]: enabled },
  };
}

export function verifyDrawerLabsSource(): ConfigurationSource {
  return {
    key: `labs:${VERIFY_DRAWER_LABS_ID}`,
    read: async () => document_(),
    update: async (update) => {
      const refused = checkUpdate(document_(), update);
      if (refused) throw refused;
      if (!writeVerifyDrawer(update.changes?.[VERIFY_DRAWER_FIELD] === true)) {
        throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      }
      return document_();
    },
    subscribe: subscribeVerifyDrawer,
  };
}
