// Settings › Labs: workflow runs with one progress bar per phase and one for the whole run (#30401). Local
// to this browser (localStorage), off by default: it only changes how this browser draws what the hub already sends for
// a run, so it never reaches the assistant, another browser or another user, and grants nothing. The Labs page draws it
// through the generic configuration form, as the terminal renderer's module (lib/labs-terminal.ts) does.
//
// Only Settings writes the switch, so the write is here, not in lib/labs.ts, which the first screen loads
// (FIRST_SCREEN_BUDGET). A write sends a storage event, which open runs and this form hear as they hear another tab's
// change, as lib/sidebar-usage-settings.ts does.
import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource, type ConfigurationUpdate } from "./configuration/contract";
import { subscribeWorkflowPhaseBarsLab, WORKFLOW_PHASE_BARS_KEY, workflowPhaseBarsLab } from "./labs";

export { useWorkflowPhaseBarsLab, WORKFLOW_PHASE_BARS_KEY, workflowPhaseBarsLab } from "./labs";
export const WORKFLOW_PHASE_BARS_ID = "workflow-phase-bars";
const FIELD = "workflow_phase_bars";

/** Turns the lab on or off in this browser and tells open runs; false when the store did not keep it. */
export function writeWorkflowPhaseBarsLab(on: boolean): boolean {
  const raw = on ? "1" : null;
  try {
    if (raw === null) localStorage.removeItem(WORKFLOW_PHASE_BARS_KEY);
    else localStorage.setItem(WORKFLOW_PHASE_BARS_KEY, raw);
    if (localStorage.getItem(WORKFLOW_PHASE_BARS_KEY) !== raw) return false;
  } catch {
    return false;
  }
  dispatchEvent(new StorageEvent("storage", { key: WORKFLOW_PHASE_BARS_KEY }));
  return true;
}

function document_(): ConfigurationDocument {
  const enabled = workflowPhaseBarsLab();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: WORKFLOW_PHASE_BARS_ID,
    revision: String(enabled),
    title: t("settings-labs.area_workflows"),
    groups: [{ id: "workflows", title: t("settings-labs.trial"), fields: [{
      id: FIELD, kind: "toggle", default: false,
      title: t("settings-labs.workflow_bars_title"), description: t("settings-labs.workflow_bars_hint"),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
        { title: t("settings-labs.activation"), description: t("settings-labs.workflow_bars_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.workflow_bars_rollback") },
      ],
    }] }],
    values: { [FIELD]: enabled },
  };
}

export function workflowPhaseBarsLabsSource(): ConfigurationSource {
  return {
    key: `labs:${WORKFLOW_PHASE_BARS_ID}`,
    read: async () => document_(),
    update: async (u: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), u);
      if (refused) throw refused;
      const next = u.reset?.includes(FIELD) ? false : u.changes?.[FIELD] === true;
      if (!writeWorkflowPhaseBarsLab(next)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      return document_();
    },
    subscribe: subscribeWorkflowPhaseBarsLab,
  };
}
