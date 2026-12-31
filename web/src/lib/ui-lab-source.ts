import { t } from "../i18n";
import { api, ApiError, credentialOwner } from "./api";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { channelChoice, localUILabChoice, type UILabId } from "./labs-catalog";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import { getState, onHubEvent, patchAssistant } from "./store";
import type { AssistantInfo } from "./types";
import { storesExplicitOff, subscribeLocalUILab, writeLocalUILab } from "./ui-lab-preferences";

type Profile = Pick<AssistantInfo, "manager" | "settings_revision" | "features" | "feature_channel_changes" | UILabId>;

// A lab with no choice anywhere that the feature channel turns on: its revision says so, so the form redraws when the
// channel changes, and a write still compares against the stored choice alone.
const CHANNEL_ON = "+channel";

export function uiLabSource(manager: string, id: "focused_directions" | "task_detail_tabs" | "rpg_role_icons"): ConfigurationSource {
  return uiLabFormSource(manager, id, id, (enabled, revision, shared) => {
    const icons = id === "rpg_role_icons";
    const taskTabs = id === "task_detail_tabs";
    return {
      schema_version: CONFIGURATION_VERSION, id, revision,
      title: t(icons ? "settings-labs.area_sidebar" : taskTabs ? "tasks-core.title" : "settings-labs.todo_detail_area"),
      groups: [{ id, title: t("settings-labs.trial"), fields: [{
        id, kind: "toggle", default: false,
        title: t(icons ? "settings-labs.rpg_role_icons_title" : taskTabs ? "settings-labs.task_tabs_title" : "settings-labs.focused_directions_title"),
        description: t(icons ? "settings-labs.rpg_role_icons_hint" : taskTabs ? "settings-labs.task_tabs_hint" : "settings-labs.focused_directions_hint"),
        details: [
          { title: t("settings-labs.scope"), description: shared
            ? t(taskTabs || icons ? "settings-labs.task_tabs_scope" : "settings-labs.focused_directions_scope")
            : t("settings-labs.scope_browser") },
          { title: t("settings-labs.activation"), description: t(icons ? "settings-labs.rpg_role_icons_activation" : taskTabs ? "settings-labs.task_tabs_activation" : "settings-labs.focused_directions_activation") },
          { title: t("settings-labs.rollback"), description: t(icons ? "settings-labs.rpg_role_icons_rollback" : taskTabs ? "settings-labs.task_tabs_rollback" : "settings-labs.focused_directions_rollback") },
        ],
      }] }],
      values: { [id]: enabled },
    };
  });
}

export function uiLabFormSource(manager: string | undefined, id: UILabId, field: string,
  render: (enabled: boolean, revision: string, shared: boolean) => ConfigurationDocument,
  writeLocal: (on: boolean) => boolean | void = (on) => writeLocalUILab(id, on), defaultEnabled = false): ConfigurationSource {
  const headers = manager ? { [MANAGER_HEADER]: manager } : undefined;
  function document(profile: Profile): ConfigurationDocument {
    if (manager && !sameManager(profile.manager, manager)) throw new ConfigurationError("configuration_unavailable");
    const raw = profile[id];
    const local = localUILabChoice(id);
    const channel = raw === null && local === null && channelChoice(profile, id) === true;
    // `channel` is a plain boolean: a false channel decision must not shadow a default-on preference.
    const enabled = raw ?? local ?? (channel ? true : undefined) ?? defaultEnabled;
    // A legacy choice can change in another tab while the shared field stays unset.
    const fallback = raw === null && id === "extension_conversation" && local !== null ? `+local:${local}` : "";
    const revision = raw !== undefined ? `hub:${raw}${channel ? CHANNEL_ON : fallback}` : String(storesExplicitOff(id) ? local : enabled);
    return render(enabled, revision, raw !== undefined);
  }
  const read = async (signal?: AbortSignal) => document(manager ? await api<Profile>("/assistant", { headers, signal }) : {});
  return {
    key: `labs:${id}${manager ? `:${manager}` : ""}`,
    read,
    subscribe(changed) {
      const local = subscribeLocalUILab(id, changed);
      if (!manager) return local;
      const hub = onHubEvent("assistant_settings", (event) => {
        if (event.manager === manager) changed();
      });
      return () => { local(); hub(); };
    },
    async update(update, signal) {
      const owner = credentialOwner();
      const shared = update.revision.startsWith("hub:");
      const channel = update.revision.endsWith(CHANNEL_ON);
      const [stored] = update.revision.split("+");
      const expected = stored === "hub:null" ? null : stored === "hub:true";
      const features = channel ? [{ id, stage: "beta" as const, effective: true, source: "channel" as const }] : undefined;
      // Recheck local-only forms in case the manager has upgraded since the read.
      const refused = checkUpdate(shared ? document({ manager, [id]: expected, features }) : await read(signal), update);
      if (refused) throw refused;
      const reset = update.reset?.includes(field);
      const enabled = !reset && update.changes?.[field] === true;
      if (!shared) {
        const saved = reset && storesExplicitOff(id) ? writeLocalUILab(id, null) : writeLocal(enabled);
        if (saved === false) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
        return document({ manager });
      }
      if (!manager) throw new ConfigurationError("configuration_unavailable");
      const next = reset && id === "extension_conversation" ? null : enabled;
      try {
        const profile = await api<Profile>("/assistant", {
          method: "PUT", headers, signal, json: { [id]: next, expected_ui_labs: { [id]: expected } },
        });
        if (profile[id] !== next) throw new ConfigurationError("configuration_unavailable");
        // Clear the legacy choice only after the manager accepted the reset.
        if (next === null && !signal?.aborted && owner === credentialOwner() && localUILabChoice(id) !== null
          && !writeLocalUILab(id, null)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
        const result = document(profile);
        if (!signal?.aborted && owner === credentialOwner() && sameManager(manager, shownManager()) && sameManager(manager, getState().assistant?.manager)) {
          patchAssistant({
            [id]: next, ...(profile.settings_revision && { settings_revision: profile.settings_revision }),
            ...(profile.features && { features: profile.features, feature_channel_changes: profile.feature_channel_changes }),
          });
        }
        return result;
      } catch (error) {
        if (error instanceof ApiError) throw ConfigurationError.fromBody(error.body, error.status);
        throw error;
      }
    },
  };
}
