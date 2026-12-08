// Settings › Labs source for reusing dependency build caches between Git worktrees (worktree_build_cache).
// Off by default. When on, a new worktree starts from a copy-on-write clone of the main checkout's build caches
// (APFS on Mac, Btrfs/XFS on Linux) or, on ext4, from hard links to read-only third-party packages only.
// Turning it off is lossless: new worktrees build their own caches again and existing ones are left untouched.
// Wired to GET/PUT /api/v1/assistant with the compare-and-swap `expected_worktree_build_cache` field.
import { t } from "../i18n";
import { api, ApiError } from "./api";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import { onHubEvent, patchAssistant } from "./store";

const field = "worktree_build_cache";
type Settings = { manager?: string; worktree_build_cache?: boolean };

function document(manager: string, state: Settings, saved = false): ConfigurationDocument {
  if (state.manager !== manager) throw new ConfigurationError("configuration_unavailable");
  // Older managers omit the field: show the switch off and read-only until the assistant is updated.
  const supported = typeof state.worktree_build_cache === "boolean";
  return {
    schema_version: CONFIGURATION_VERSION,
    id: "assistant-worktree-build-cache",
    revision: String(state.worktree_build_cache === true),
    title: t("settings-labs.area_agents"),
    groups: [{
      id: "worktree-build-cache",
      title: t("settings-labs.trial"),
      fields: [{
        id: field,
        kind: "toggle",
        default: false,
        title: t("settings-labs.worktree_build_cache_title"),
        description: t("settings-labs.worktree_build_cache_hint"),
        ...(!supported && { read_only: true, disabled_reason: t("settings-labs.worktree_build_cache_unsupported") }),
        details: [
          { title: t("settings-labs.scope"), description: t("settings-labs.worktree_build_cache_scope") },
          { title: t("settings-labs.activation"), description: t("settings-labs.worktree_build_cache_activation") },
          { title: t("settings-labs.rollback"), description: t("settings-labs.worktree_build_cache_rollback") },
        ],
      }],
    }],
    values: { [field]: state.worktree_build_cache === true },
    ...(saved && { notices: { [field]: { kind: "info", message: t("settings-labs.worktree_build_cache_saved") } } }),
  };
}

export function worktreeBuildCacheLabsSource(manager: string): ConfigurationSource {
  const headers = { [MANAGER_HEADER]: manager };
  return {
    key: `labs:assistant-worktree-build-cache:${manager}`,
    // Another tab or device changed the assistant's settings: re-read so the switch stays in sync.
    subscribe: (changed) =>
      onHubEvent("assistant_settings", (event) => {
        if (event.manager === manager) changed();
      }),
    read: async (signal) => document(manager, await api<Settings>("/assistant", { headers, signal })),
    update: async (update, signal) => {
      const expected = update.revision === "true";
      const refused = checkUpdate(document(manager, { manager, worktree_build_cache: expected }), update);
      if (refused) throw refused;
      const value = update.reset?.includes(field) ? false : update.changes?.[field] === true;
      try {
        const state = await api<Settings>("/assistant", {
          method: "PUT",
          headers,
          signal,
          json: { worktree_build_cache: value, expected_worktree_build_cache: expected },
        });
        if (state.worktree_build_cache !== value) throw new ConfigurationError("configuration_unavailable");
        if (sameManager(manager, shownManager())) patchAssistant({ worktree_build_cache: state.worktree_build_cache });
        return document(manager, state, true);
      } catch (e) {
        if (e instanceof ApiError) throw ConfigurationError.fromBody(e.body, e.status);
        throw e;
      }
    },
  };
}
