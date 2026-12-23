// The selected assistant uses this choice only when a switch leaves the handoff unspecified.
import { t } from "../i18n";
import { api, ApiError, credentialOwner } from "./api";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import { onHubEvent, patchAssistant } from "./store";
import type { AssistantInfo } from "./types";

const field = "switch_reference_handoff";
const id = "assistant-switch-reference-handoff";
type Settings = Pick<AssistantInfo, "manager" | "switch_reference_handoff" | "settings_revision">;

function document(manager: string, state: Settings, saved = false): ConfigurationDocument {
  if (state.manager !== manager) throw new ConfigurationError("configuration_unavailable");
  const supported = typeof state.switch_reference_handoff === "boolean";
  return {
    schema_version: CONFIGURATION_VERSION,
    id,
    revision: supported ? String(state.switch_reference_handoff) : "unsupported",
    title: t("settings-labs.work_area"),
    groups: [{ id: "switch-reference-handoff", title: t("settings-labs.trial"), fields: [{
      id: field, kind: "toggle", default: false,
      title: t("settings-labs.switch_reference_handoff_title"), description: t("settings-labs.switch_reference_handoff_hint"),
      ...(!supported && { read_only: true, disabled_reason: t("settings-labs.collaboration_roles_unsupported") }),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.switch_reference_handoff_scope") },
        { title: t("settings-labs.activation"), description: t("settings-labs.switch_reference_handoff_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.switch_reference_handoff_rollback") },
      ],
    }] }],
    values: { [field]: state.switch_reference_handoff === true },
    ...(saved && { notices: { [field]: { kind: "info", message: t("settings-labs.switch_reference_handoff_saved") } } }),
  };
}

export function switchReferenceHandoffLabsSource(manager: string): ConfigurationSource {
  const headers = { [MANAGER_HEADER]: manager };
  return {
    key: `labs:${id}:${manager}`,
    subscribe: (changed) => onHubEvent("assistant_settings", (event) => {
      if (event.manager === manager) changed();
    }),
    read: async (signal) => document(manager, await api<Settings>("/assistant", { headers, signal })),
    update: async (update, signal) => {
      const expected = update.revision === "true" ? true : update.revision === "false" ? false : undefined;
      const refused = checkUpdate(document(manager, { manager, switch_reference_handoff: expected }), update);
      if (refused) throw refused;
      const enabled = !update.reset?.includes(field) && update.changes?.[field] === true;
      const owner = credentialOwner();
      try {
        const state = await api<Settings>("/assistant", { method: "PUT", headers, signal,
          json: { switch_reference_handoff: enabled, expected_switch_reference_handoff: expected } });
        if (state.switch_reference_handoff !== enabled) throw new ConfigurationError("configuration_unavailable");
        const result = document(manager, state, true);
        if (!signal?.aborted && owner === credentialOwner() && sameManager(manager, shownManager())) {
          patchAssistant({ switch_reference_handoff: enabled, ...(state.settings_revision && { settings_revision: state.settings_revision }) });
        }
        return result;
      } catch (error) {
        if (error instanceof ApiError) throw ConfigurationError.fromBody(error.body, error.status);
        throw error;
      }
    },
  };
}
