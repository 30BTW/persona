// A browser-only trial until shared navigation settings own this placement (#49019).
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { discussionEnabled, setDiscussionEnabled, subscribeDiscussion } from "./extension-conversation-placement";

const field = "extension_conversation";

function discussionDocument(): ConfigurationDocument {
  const enabled = discussionEnabled();
  return {
    schema_version: CONFIGURATION_VERSION, id: "extension-conversation", revision: String(enabled),
    title: t("sidepanel.ext_lab_title"),
    groups: [{ id: "discussion", title: t("settings-labs.trial"), fields: [{
      id: field, kind: "toggle", default: false,
      title: t("sidepanel.ext_lab_toggle"), description: t("sidepanel.ext_lab_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("sidepanel.ext_lab_activation") },
        { title: t("settings-labs.rollback"), description: t("sidepanel.ext_lab_rollback") },
      ],
    }] }],
    values: { [field]: enabled },
  };
}

export const extensionConversationSource: ConfigurationSource = {
  key: "labs:extension-conversation",
  read: async () => discussionDocument(),
  async update(update) {
    const refused = checkUpdate(discussionDocument(), update);
    if (refused) throw refused;
    const enabled = !update.reset?.includes(field) && update.changes?.[field] === true;
    if (!setDiscussionEnabled(enabled)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
    return discussionDocument();
  },
  subscribe: subscribeDiscussion,
};
