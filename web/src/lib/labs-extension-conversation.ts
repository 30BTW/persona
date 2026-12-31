import { t } from "../i18n";
import { CONFIGURATION_VERSION, type ConfigurationDocument } from "./configuration/contract";
import { localUILabChoice } from "./labs-catalog";
import { uiLabFormSource } from "./ui-lab-source";

const field = "extension_conversation";

function discussionDocument(enabled: boolean, revision: string, shared: boolean): ConfigurationDocument {
  return {
    schema_version: CONFIGURATION_VERSION, id: "extension-conversation", revision,
    title: t("sidepanel.ext_lab_title"),
    groups: [{ id: "discussion", title: t("settings-labs.trial"), fields: [{
      id: field, kind: "toggle", default: false,
      title: t("sidepanel.ext_lab_toggle"), description: shared ? t("sidepanel.ext_lab_hint") : t("sidepanel.ext_lab_local_hint"),
      details: [
        { title: t("settings-labs.scope"), description: shared ? t("settings-labs.scope_shared_web") : t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("sidepanel.ext_lab_activation") },
        { title: t("settings-labs.rollback"), description: t("sidepanel.ext_lab_rollback") },
      ],
    }] }],
    values: { [field]: enabled },
  };
}

export function extensionConversationSource(manager?: string) {
  return {
    ...uiLabFormSource(manager, field, field, discussionDocument),
    hasOverride({ revision }: ConfigurationDocument) {
      return revision === "hub:true" || revision === "hub:false" || localUILabChoice(field) !== null;
    },
  };
}
