import type { AssistantInfo } from "./types";

export const ASSISTANT_LABS = ["timeline_highlights", "collaboration_roles", "agents_highlights"] as const;
export const UI_LABS = ["focused_directions", "task_detail_tabs", "rpg_role_icons"] as const;
export type UILabId = (typeof UI_LABS)[number];
export const TERMINAL_LABS_ID = "terminal";
export const TERMINAL_LOCAL_OUTPUT_LABS_ID = "terminal-local-output";
export const LABS_CATALOG = [...ASSISTANT_LABS, ...UI_LABS, TERMINAL_LABS_ID, TERMINAL_LOCAL_OUTPUT_LABS_ID] as const;
export type LabId = (typeof LABS_CATALOG)[number];
export type LabSettings = Pick<AssistantInfo, (typeof ASSISTANT_LABS)[number] | UILabId>;
export interface TerminalLabsSettings {
  webgl: boolean;
  localOutput: boolean;
}

function isAvailable(id: LabId, settings: LabSettings): boolean {
  return id === TERMINAL_LABS_ID || id === TERMINAL_LOCAL_OUTPUT_LABS_ID || settings[id] !== undefined;
}

export function visibleLabs(settings: LabSettings): LabId[] {
  return LABS_CATALOG.filter((id) => isAvailable(id, settings));
}

export function unseenLabs(settings: LabSettings, terminal: TerminalLabsSettings, seen: readonly string[], pending: readonly string[] = []): LabId[] {
  return LABS_CATALOG.filter((id) => isUnseenLab(id, settings, terminal, seen, pending));
}

export function isUnseenLab(id: LabId, settings: LabSettings, terminal: TerminalLabsSettings, seen: readonly string[], pending: readonly string[]): boolean {
  if (!isAvailable(id, settings) || seen.includes(id) || pending.includes(id)) return false;
  if (id === TERMINAL_LABS_ID) return !terminal.webgl;
  if (id === TERMINAL_LOCAL_OUTPUT_LABS_ID) return !terminal.localOutput;
  return settings[id] !== true;
}
