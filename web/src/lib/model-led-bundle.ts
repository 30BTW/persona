import { api, ApiError } from "./api";
import { MANAGER_HEADER } from "./manager-choice";

export type ModelLedBundleSettingKey =
  | "agent_card_supervision"
  | "task_lessons"
  | "auto_supervision_mode"
  | "autopull_idle_directions"
  | "supervision_batch_minutes";

export type ModelLedBundleValueKind = "enum" | "bool" | "minutes";

export interface ModelLedBundleSettingItem {
  key: ModelLedBundleSettingKey;
  tool_key: string;
  current: string;
  recommended: string;
  value_kind: ModelLedBundleValueKind;
  already_met: boolean;
  pinned?: boolean;
  default_checked: boolean;
}

export interface ModelLedBundleDirectoryItem {
  key: string;
  machine: string;
  machine_name: string;
  directory: string;
  project?: string;
  online: boolean;
  default_checked: boolean;
}

export interface ModelLedBundlePreview {
  manager: string;
  current_policy: string;
  target_policy: string;
  policy_already_met: boolean;
  settings: ModelLedBundleSettingItem[];
  directories: ModelLedBundleDirectoryItem[];
  already_trusted_count: number;
  skipped_offline_count: number;
}

export interface ModelLedBundleApplyRequest {
  setting_keys: ModelLedBundleSettingKey[];
  directory_keys: string[];
}

export interface ModelLedBundleApplyResult {
  manager: string;
  orchestration_policy: string;
  agent_card_supervision: string;
  task_lessons: boolean;
  auto_supervision_mode: string;
  autopull_idle_directions: boolean;
  supervision_batch_minutes: number;
  applied_settings?: ModelLedBundleSettingKey[];
  skipped_settings?: ModelLedBundleSettingKey[];
  added_trust_keys?: string[];
  skipped_trust_keys?: string[];
}

export interface ModelLedCompanionSnapshot {
  orchestration_policy?: string;
  agent_card_supervision?: string;
  agent_cards_to_owner?: boolean;
  task_lessons?: boolean;
  auto_supervision_mode?: string;
  auto_supervision_messages?: boolean;
  autopull_idle_directions?: boolean;
  supervision_batch_minutes?: number;
}

export function pendingBundleSettings(preview: ModelLedBundlePreview): ModelLedBundleSettingItem[] {
  return preview.settings.filter((item) => !item.already_met && !item.pinned);
}

export function alreadyMetBundleSettingsCount(preview: ModelLedBundlePreview): number {
  return preview.settings.filter((item) => item.already_met).length;
}

export function pinnedBundleSettingsCount(preview: ModelLedBundlePreview): number {
  return preview.settings.filter((item) => item.pinned && !item.already_met).length;
}

export function hasPendingBundleItems(preview: ModelLedBundlePreview): boolean {
  return pendingBundleSettings(preview).length > 0 || preview.directories.length > 0;
}

export function defaultSelectedSettingKeys(preview: ModelLedBundlePreview): ModelLedBundleSettingKey[] {
  return pendingBundleSettings(preview)
    .filter((item) => item.default_checked)
    .map((item) => item.key);
}

export function defaultSelectedDirectoryKeys(preview: ModelLedBundlePreview): string[] {
  return preview.directories
    .filter((item) => item.default_checked)
    .map((item) => item.key);
}

/**
 * Counts how many of the 5 recommended companion settings reported on GET /assistant are not yet at their
 * model_led recommended value, without making an extra network call on page load.
 */
export function countUnmetModelLedSettings(info: ModelLedCompanionSnapshot | null | undefined): number {
  if (!info || info.orchestration_policy !== "model_led") return 0;
  let unmet = 0;
  if (typeof info.agent_card_supervision === "string" && info.agent_card_supervision !== "supervised") unmet++;
  if (typeof info.task_lessons === "boolean" && !info.task_lessons) unmet++;
  if (typeof info.auto_supervision_mode === "string" && info.auto_supervision_mode !== "all") unmet++;
  if (typeof info.autopull_idle_directions === "boolean" && !info.autopull_idle_directions) unmet++;
  if (typeof info.supervision_batch_minutes === "number" && info.supervision_batch_minutes !== 15) unmet++;
  return unmet;
}

/**
 * Fetches the live model_led enablement bundle preview for manager.
 * Returns null when the hub returns 404 (older hub without the bundle endpoint) so callers can fall back cleanly.
 */
export async function fetchModelLedBundlePreview(manager: string, signal?: AbortSignal): Promise<ModelLedBundlePreview | null> {
  try {
    return await api<ModelLedBundlePreview>("/assistant/settings/model-led-bundle", {
      headers: { [MANAGER_HEADER]: manager },
      signal,
    });
  } catch (err) {
    if (err instanceof ApiError && err.status === 404) return null;
    throw err;
  }
}

export async function applyModelLedBundle(
  manager: string,
  req: ModelLedBundleApplyRequest,
): Promise<ModelLedBundleApplyResult> {
  return await api<ModelLedBundleApplyResult>("/assistant/settings/model-led-bundle", {
    method: "POST",
    headers: { [MANAGER_HEADER]: manager },
    json: req,
  });
}
