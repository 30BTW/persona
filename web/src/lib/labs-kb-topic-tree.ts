// Adapt the topic tree Labs setting to the Labs form: topics under their parent topics on the knowledge map, subtopics
// at any depth on a topic page (docs/web/web.md "Labs"). Local to this browser (localStorage,
// lib/labs-kb-topic-tree-store.ts), off by default, as the sidebar's keep-place lab is: the knowledge base's files hold
// the parents, so nothing about the tree needs the hub to remember the choice.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";
import { kbTopicTree, subscribeKbTopicTree, writeKbTopicTree } from "./labs-kb-topic-tree-store";

export const KB_TOPIC_TREE_ID = "kb-topic-tree";
const FIELD = "topic_tree";

function document_(): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION,
    id: KB_TOPIC_TREE_ID,
    revision: String(kbTopicTree()),
    title: t("settings-labs.area_knowledge"),
    groups: [{ id: "kb-topic-tree", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.kb_topic_tree_title"), description: t("settings-labs.kb_topic_tree_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.kb_topic_tree_scope") },
        { title: t("settings-labs.activation"), description: t("settings-labs.kb_topic_tree_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.kb_topic_tree_rollback") },
      ],
    }] }],
    values: { [FIELD]: kbTopicTree() },
  };
}

export function kbTopicTreeLabsSource(): ConfigurationSource {
  return {
    key: `labs:${KB_TOPIC_TREE_ID}`,
    read: async () => document_(),
    update: async (u: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), u);
      if (refused) throw refused;
      const next = u.reset?.includes(FIELD) ? false : u.changes?.[FIELD] === true;
      if (!writeKbTopicTree(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: subscribeKbTopicTree,
  };
}
