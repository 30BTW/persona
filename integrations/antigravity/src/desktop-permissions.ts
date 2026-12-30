// Antigravity Desktop's permission preset, as Persona's permission modes. A conversation's own preset is an annotation
// on it; without one it takes its project's, then the global one. Persona only ever writes the conversation's.

const PRESET = "AGENT_PERMISSION_PRESET_";
const UNSET = `${PRESET}UNSPECIFIED`;
export const TURBO = `${PRESET}TURBO`;
/** Desktop's strictest preset. */
export const REQUEST_REVIEW = `${PRESET}REQUEST_REVIEW`;

/** The modes a Desktop conversation can be switched between: its own approval, and Turbo. */
export const DESKTOP_MODES = ["default", "bypassPermissions"] as const;
export type DesktopMode = (typeof DESKTOP_MODES)[number];

// Desktop's own picker writes the conversation's preset only with both on, and otherwise the project's or the global one.
const REQUIRED_FLAGS = ["permission-v2", "enable-conversation-scoped-permissions"];

type Dict = Record<string, unknown>;
export type DesktopCall = (method: string, body: Dict) => Promise<unknown>;

/** Why a preset change is refused: `reason` is what the server words for the user (apierr reasonKeys). */
export interface Refusal {
  reason: "desktop_modes_outdated" | "desktop_modes_managed";
  message: string;
}

export interface PresetDefaults {
  /** Set when a conversation's preset cannot be switched to Turbo here. */
  refusal?: Refusal;
  /** The preset a conversation of the project runs in without its own; "" when Desktop does not say. */
  inherited(projectId: string): string;
}

const dict = (v: unknown): Dict => (v && typeof v === "object" && !Array.isArray(v) ? (v as Dict) : {});
const list = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);
const text = (v: unknown): string => (typeof v === "string" ? v : "");
const missing = (err: unknown): boolean => {
  const e = dict(err);
  return e.httpStatus === 404 || e.connectCode === "unimplemented";
};

/** A preset with "not set" as "", however Desktop spells it. */
export const presetOf = (v: unknown): string => (text(v) === UNSET ? "" : text(v));
export const modeOf = (preset: string): DesktopMode | undefined =>
  preset ? (preset === TURBO ? "bypassPermissions" : "default") : undefined;

/** The conversation's own preset and its project, off its trajectory summary. */
export function conversationPreset(traj: unknown): { own: string; projectId: string } {
  const annotations = dict(dict(traj).annotations);
  return {
    own: presetOf(annotations.permissionPreset),
    projectId: text(annotations.projectId) || text(dict(dict(traj).trajectoryMetadata).projectId),
  };
}

// A project older than presets sets the policies one by one; Desktop reads "always proceed" there as Turbo.
function projectPreset(settings: Dict): string {
  const preset = presetOf(settings.permissionPreset);
  if (preset) return preset;
  const execution = text(settings.autoExecutionPolicy);
  if (execution.endsWith("_EAGER")) return TURBO;
  const set = [execution, text(settings.fileAccessPolicy)].some((v) => v && !v.endsWith("_UNSPECIFIED"));
  return set || typeof settings.sandboxMode === "boolean" ? `${PRESET}DEFAULT` : "";
}

/** What Desktop allows and what its conversations inherit. Throws when Desktop does not answer. */
export async function readPresetDefaults(call: DesktopCall, projectIds: Iterable<string>): Promise<PresetDefaults> {
  const absent = (err: unknown): undefined => {
    if (!missing(err)) throw err;
    return undefined;
  };
  const isProject = (id: string) => /^[0-9a-f-]{36}$/i.test(id);
  const ids = [...new Set(projectIds)].filter(isProject);
  const [flags, settings, admin, projects] = await Promise.all([
    call("GetMendelFlags", {}).catch(absent),
    call("GetPermissionSettings", {}).catch(absent),
    call("FetchAdminControls", {}).catch(absent),
    ids.length ? call("ReadProjects", { ids }).catch(absent) : undefined,
  ]);
  const on = new Set(
    list(dict(dict(flags).experimentConfig).experiments)
      .map(dict)
      .filter((e) => e.disabled !== true)
      .map((e) => text(e.keyString)),
  );
  let refusal: Refusal | undefined;
  if (!settings || !REQUIRED_FLAGS.every((flag) => on.has(flag))) {
    refusal = {
      reason: "desktop_modes_outdated",
      message: "This Antigravity Desktop cannot change the permissions of a single conversation. Update it, or change them in its settings",
    };
  } else if (dict(admin).adminControlsApplicable === true) {
    const agent = dict(dict(admin).agentControls);
    const ceiling = presetOf(agent.maxPermissionPreset);
    if (agent.permissionPresetLocked === true || agent.permissionPresetFrozen === true || (ceiling && ceiling !== TURBO)) {
      refusal = { reason: "desktop_modes_managed", message: "Your organization does not allow Turbo in Antigravity Desktop" };
    }
  }
  const global = presetOf(dict(settings).globalPreset);
  const byProject = new Map<string, string>();
  for (const project of list(dict(projects).projects).map(dict)) {
    byProject.set(text(project.id), projectPreset(dict(project.settings)) || global);
  }
  for (const id of list(dict(projects).failedIds).map(text)) byProject.set(id, "");
  // A project Desktop said nothing about may have a preset of its own: unknown, never the global one.
  return { refusal, inherited: (projectId) => byProject.get(projectId) ?? (isProject(projectId) ? "" : global) };
}

/**
 * The preset to write for `mode`, undefined where the conversation already runs in it. `before` is the conversation's
 * own preset from before Persona switched it to Turbo ("" for none), undefined when not known. Leaving Turbo goes back
 * to it, and to Request Review where it is not known or would be Turbo again: never to less asking than it had.
 */
export function presetFor(mode: DesktopMode, own: string, inherited: string, before: string | undefined): string | undefined {
  const now = modeOf(own || inherited);
  if (now === mode) return undefined;
  if (mode === "bypassPermissions") return TURBO;
  return before !== undefined && modeOf(before || inherited) === "default" ? before || UNSET : REQUEST_REVIEW;
}
