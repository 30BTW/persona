// Adapt the selected Assistant's main_context_menu Labs setting to the Labs form (#30048).
import { t } from "../i18n";
import { api, ApiError } from "./api";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import { onHubEvent, patchAssistant } from "./store";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";

const field = "main_context_menu";
type Settings = { manager?: string; main_context_menu?: boolean | null };

function document(manager: string, state: Settings, saved = false): ConfigurationDocument {
  if (state.manager !== manager) throw new ConfigurationError("configuration_unavailable");
  const supported = state.main_context_menu !== undefined;
  return {
    schema_version: CONFIGURATION_VERSION,
    id: "assistant-main-context-menu",
    revision: String(state.main_context_menu),
    title: t("settings-labs.work_area"),
    groups: [{
      id: "main-context-menu",
      title: t("settings-labs.trial"),
      fields: [{
        id: field,
        kind: "toggle",
        default: false,
        title: t("settings-labs.main_context_menu_title"),
        description: t("settings-labs.main_context_menu_hint"),
        ...(!supported && { read_only: true, disabled_reason: t("settings-labs.main_context_menu_unsupported") }),
        details: [
          { title: t("settings-labs.scope"), description: t("settings-labs.main_context_menu_scope") },
          { title: t("settings-labs.activation"), description: t("settings-labs.main_context_menu_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.main_context_menu_rollback") },
        ],
      }],
    }],
    values: { [field]: state.main_context_menu === true },
    ...(saved && { notices: { [field]: { kind: "info", message: t("settings-labs.main_context_menu_saved") } } }),
  };
}

export function mainContextMenuLabsSource(manager: string): ConfigurationSource {
  const headers = { [MANAGER_HEADER]: manager };
  return {
    key: `labs:assistant-main-context-menu:${manager}`,
    subscribe: (changed) => onHubEvent("assistant_settings", (event) => {
      if (event.manager === manager) changed();
    }),
    read: async (signal) => document(manager, await api<Settings>("/assistant", { headers, signal })),
    update: async (update, signal) => {
      const expected = update.revision === "null" ? null : update.revision === "true";
      const refused = checkUpdate(document(manager, { manager, main_context_menu: expected }), update);
      if (refused) throw refused;
      const value = update.reset?.includes(field) ? null : update.changes?.[field];
      try {
        const state = await api<Settings>("/assistant", {
          method: "PUT",
          headers,
          signal,
          json: { main_context_menu: value, expected_ui_labs: { main_context_menu: expected } },
        });
        if (state.manager !== manager || state.main_context_menu !== value) throw new ConfigurationError("configuration_unavailable");
        if (sameManager(manager, shownManager())) patchAssistant({ main_context_menu: state.main_context_menu });
        return document(manager, state, true);
      } catch (e) {
        if (e instanceof ApiError) throw ConfigurationError.fromBody(e.body, e.status);
        throw e;
      }
    },
  };
}
