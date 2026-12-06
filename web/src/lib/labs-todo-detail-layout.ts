// Settings › Labs (#24096): a browser-local layout choice for the existing to-do detail page.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { subscribeTodoDetailLayout, todoDetailLayout, writeTodoDetailLayout } from "./labs";

const ID = "todo-detail-layout";
const FIELD = "layout";

function document_(): ConfigurationDocument {
  const enabled = todoDetailLayout();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: ID,
    revision: String(enabled),
    title: t("settings-labs.todo_detail_area"),
    groups: [{ id: "todo-detail", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.todo_detail_title"), description: t("settings-labs.todo_detail_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.todo_detail_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.todo_detail_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function todoDetailLayoutLabsSource() {
  return {
    key: `labs:${ID}`,
    read: async () => document_(),
    update: async (update) => {
      const refused = checkUpdate(document_(), update);
      if (refused) throw refused;
      if (!writeTodoDetailLayout(update.changes?.[FIELD] === true)) {
        throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      }
      return document_();
    },
    subscribe: subscribeTodoDetailLayout,
  } satisfies ConfigurationSource;
}
