// Keep the knowledge store out of Settings to avoid a new preload entry (FIRST_SCREEN_BUDGET).
import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument } from "./configuration/contract";
import { uiLabFormSource } from "./ui-lab-source";

export const KB_TOPIC_TREE_ID = "kb-topic-tree";
const FIELD = "topic_tree";

function document_(enabled: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: KB_TOPIC_TREE_ID,
    revision,
    title: t("settings-labs.area_knowledge"),
    groups: [{ id: "kb-topic-tree", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.kb_topic_tree_title"), description: t("settings-labs.kb_topic_tree_hint"),
      details: [
        { title: t("settings-labs.scope"), description: shared ? t("settings-labs.scope_shared_web") : t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.kb_topic_tree_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.kb_topic_tree_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function kbTopicTreeLabsSource(manager?: string) {
  return uiLabFormSource(manager, "kb_topic_tree", FIELD, document_);
}
