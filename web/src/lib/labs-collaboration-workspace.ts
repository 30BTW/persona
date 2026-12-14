// One Labs block for the two halves of the concurrent orchestration plane: collaboration_roles (durable multi-role
// stage pipelines and in-task hot-swap) and workspace_checkpoint_rewind (atomic conversation + hidden-ref file
// rewind). They share one reversible trial and one live preview, while each keeps its own independent toggle and the
// existing profile CAS keys (collaboration_roles / expected_collaboration_roles and
// workspace_checkpoint_rewind / expected_workspace_checkpoint_rewind).
import { t } from "../i18n";
import { api, ApiError } from "./api";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { MANAGER_HEADER, sameManager, shownManager } from "./manager-choice";
import { onHubEvent, patchAssistant } from "./store";

const COLLABORATION = "collaboration_roles";
const CHECKPOINT = "workspace_checkpoint_rewind";

interface Settings {
  manager?: string;
  collaboration_roles?: boolean;
  workspace_checkpoint_rewind?: boolean;
}

const revisionOf = (settings: Settings) => `${settings.collaboration_roles === true}|${settings.workspace_checkpoint_rewind === true}`;

function parseRevision(revision: string): { collaboration: boolean; checkpoint: boolean } {
  const [collaboration, checkpoint] = revision.split("|");
  return { collaboration: collaboration === "true", checkpoint: checkpoint === "true" };
}

export function collaborationWorkspaceDocument(manager: string, state: Settings, savedField?: string): ConfigurationDocument {
  if (state.manager !== manager) throw new ConfigurationError("configuration_unavailable");
  const collaborationSupported = typeof state.collaboration_roles === "boolean";
  const checkpointSupported = typeof state.workspace_checkpoint_rewind === "boolean";
  const collaboration = state.collaboration_roles === true;
  const checkpoint = state.workspace_checkpoint_rewind === true;
  return {
    schema_version: CONFIGURATION_VERSION,
    id: "assistant-collaboration-workspace",
    revision: revisionOf(state),
    title: t("settings-labs.work_area"),
    groups: [{
      id: "collaboration-workspace",
      title: t("settings-labs.collaboration_workspace_title"),
      fields: [
        {
          id: COLLABORATION,
          kind: "toggle",
          default: false,
          title: t("settings-labs.collaboration_roles_title"),
          description: t("settings-labs.collaboration_roles_hint"),
          ...(!collaborationSupported && { read_only: true, disabled_reason: t("settings-labs.collaboration_roles_unsupported") }),
          details: [
            { title: t("settings-labs.scope"), description: t("settings-labs.collaboration_roles_scope") },
            { title: t("settings-labs.activation"), description: t("settings-labs.collaboration_roles_activation") },
            { title: t("settings-labs.rollback"), description: t("settings-labs.collaboration_roles_rollback") },
          ],
        },
        {
          id: CHECKPOINT,
          kind: "toggle",
          default: false,
          title: t("settings-labs.checkpoint_rewind_title"),
          description: t("settings-labs.checkpoint_rewind_hint"),
          ...(!checkpointSupported && { read_only: true, disabled_reason: t("settings-labs.checkpoint_rewind_unsupported") }),
          details: [
            { title: t("settings-labs.scope"), description: t("settings-labs.checkpoint_rewind_scope") },
            { title: t("settings-labs.activation"), description: t("settings-labs.checkpoint_rewind_activation") },
            { title: t("settings-labs.rollback"), description: t("settings-labs.checkpoint_rewind_rollback") },
          ],
        },
      ],
    }],
    values: { [COLLABORATION]: collaboration, [CHECKPOINT]: checkpoint },
    ...(savedField && {
      notices: { [savedField]: { kind: "info", message: savedField === COLLABORATION
        ? t("settings-labs.collaboration_roles_saved")
        : t("settings-labs.checkpoint_rewind_saved") } },
    }),
  };
}

export function collaborationWorkspaceLabsSource(manager: string): ConfigurationSource {
  const headers = { [MANAGER_HEADER]: manager };
  return {
    key: `labs:assistant-collaboration-workspace:${manager}`,
    subscribe: (changed) => onHubEvent("assistant_settings", (event) => {
      if (event.manager === manager) changed();
    }),
    read: async (signal) => collaborationWorkspaceDocument(manager, await api<Settings>("/assistant", { headers, signal })),
    update: async (update, signal) => {
      const prev = parseRevision(update.revision);
      const refused = checkUpdate(collaborationWorkspaceDocument(manager, {
        manager, collaboration_roles: prev.collaboration, workspace_checkpoint_rewind: prev.checkpoint,
      }), update);
      if (refused) throw refused;
      const collaboration = update.reset?.includes(COLLABORATION)
        ? false
        : update.changes?.[COLLABORATION] === undefined ? prev.collaboration : update.changes[COLLABORATION] === true;
      const checkpoint = update.reset?.includes(CHECKPOINT)
        ? false
        : update.changes?.[CHECKPOINT] === undefined ? prev.checkpoint : update.changes[CHECKPOINT] === true;
      const changedField = update.reset?.includes(COLLABORATION) || update.changes?.[COLLABORATION] !== undefined
        ? COLLABORATION
        : CHECKPOINT;
      try {
        const state = await api<Settings>("/assistant", {
          method: "PUT",
          headers,
          signal,
          json: {
            collaboration_roles: collaboration, expected_collaboration_roles: prev.collaboration,
            workspace_checkpoint_rewind: checkpoint, expected_workspace_checkpoint_rewind: prev.checkpoint,
          },
        });
        if (state.collaboration_roles !== collaboration || state.workspace_checkpoint_rewind !== checkpoint) {
          throw new ConfigurationError("configuration_unavailable");
        }
        if (sameManager(manager, shownManager())) {
          patchAssistant({ collaboration_roles: collaboration, workspace_checkpoint_rewind: checkpoint });
        }
        return collaborationWorkspaceDocument(manager, state, changedField);
      } catch (e) {
        if (e instanceof ApiError) throw ConfigurationError.fromBody(e.body, e.status);
        throw e;
      }
    },
  };
}
