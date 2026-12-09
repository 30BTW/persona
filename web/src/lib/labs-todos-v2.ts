// The temporary todos_v2 experiment form. Task attention settings are also used outside Labs.
import { t } from "../i18n";
import { api, ApiError } from "./api";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import { getTodosV2State, readTaskAttentionSettings, recordTodosV2State, type AssistantAttentionSettings } from "./settings/task-attention";
import { onHubEvent, patchAssistant, refreshTodos } from "./store";

// Compatibility for the existing Labs consumers until the experiment is retired.
export {
  DEFAULT_TODOS_V2_ATTENTION_PREFS,
  getTodosV2State,
  isValidTodosV2QuietHours,
  parseTodosV2QuietHours,
  resetTodosV2StateForTest,
  resolveTodosV2AttentionPrefs,
  saveTodosV2AttentionPrefs,
  subscribeTodosV2State,
  TODOS_V2_AUTO_SEEN_OPTIONS,
  TODOS_V2_CAN_WAIT_SLA_OPTIONS,
  TODOS_V2_DIGEST_WINDOW_OPTIONS,
  TODOS_V2_PENDING_REVIEW_SLA_OPTIONS,
  type ResolvedTodosV2AttentionPrefs,
  type TodosV2ManagerSnapshot,
} from "./settings/task-attention";

const field = "todos_v2";

function document(state: AssistantAttentionSettings, saved = false): ConfigurationDocument {
  const supported = typeof state.todos_v2 === "boolean";
  return {
    schema_version: CONFIGURATION_VERSION,
    id: "assistant-todos-v2",
    revision: state.settings_revision ?? String(state.todos_v2),
    title: t("settings-labs.work_area"),
    groups: [{ id: "todos-v2", title: t("settings-labs.trial"), fields: [{
      id: field, kind: "toggle", default: true,
      title: t("settings-labs.todos_v2_title"), description: t("settings-labs.todos_v2_hint"),
      ...(!supported && { read_only: true, disabled_reason: t("settings-labs.todos_v2_unsupported") }),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.todos_v2_scope") },
        { title: t("settings-labs.activation"), description: t("settings-labs.todos_v2_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.todos_v2_rollback") },
      ],
    }] }],
    values: { [field]: state.todos_v2 === true },
    ...(saved && { notices: { [field]: { kind: "info", message: t("settings-labs.todos_v2_saved") } } }),
  };
}

export function todosV2LabsSource(manager: string): ConfigurationSource {
  const headers = { [MANAGER_HEADER]: manager };
  return {
    key: `labs:assistant-todos-v2:${manager}`,
    subscribe: (changed) => onHubEvent("assistant_settings", (event) => {
      if (event.manager === manager) changed();
    }),
    read: async (signal) => {
      const { settings } = await readTaskAttentionSettings(manager, { signal });
      return document(settings);
    },
    update: async (update, signal) => {
      const current = getTodosV2State(manager);
      const expected = current?.revision ? current.enabled : update.revision === "true";
      const refused = checkUpdate(document({ todos_v2: expected, settings_revision: current?.revision }), update);
      if (refused) throw refused;
      const value = update.reset?.includes(field) ? true : update.changes?.[field];
      try {
        const state = await api<AssistantAttentionSettings>("/assistant", { method: "PUT", headers, signal,
          json: { todos_v2: value, expected_todos_v2: expected } });
        if (state.manager !== manager || state.todos_v2 !== value) throw new ConfigurationError("configuration_unavailable");
        const { prefs } = recordTodosV2State(manager, state);
        if (sameManager(manager, shownManager())) {
          const { settings_revision, todo_contract } = state;
          patchAssistant({ todos_v2: state.todos_v2, ...prefs,
            ...(settings_revision && { settings_revision, todo_contract }) });
        }
        if (state.todos_v2 !== expected) void refreshTodos({ invalidate: true });
        return document(state, true);
      } catch (e) {
        if (e instanceof ApiError) throw ConfigurationError.fromBody(e.body, e.status);
        throw e;
      }
    },
  };
}
