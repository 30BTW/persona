// Switch all models (docs/assistant/model-config.md "Switch all models"): preview, apply and undo through the
// selected Manager. The hub decides every change; this file only calls it and words what it said.
import { api } from "./api";
import { MANAGER_HEADER } from "./manager-choice";
import type { ModelConfigurationBody } from "./model-config";
import type {
  ModelConversationPicks,
  ModelDirectionPin,
  ModelDirectionPinRequest,
  ModelDirectionPins,
  ModelSwitchAllRequest,
  ModelSwitchAllResult,
  ModelSwitchSources,
} from "./model-switch-all-wire";

const managerHeaders = (manager?: string) => (manager ? { [MANAGER_HEADER]: manager } : undefined);

/** The catalog offers Switch all models only when the Manager and the Hub both support it. */
export function canSwitchAll(catalog: ModelConfigurationBody | null | undefined): boolean {
  return catalog?.switch_all === true;
}

export const modelSwitchSources = (manager?: string) =>
  api<ModelSwitchSources>("/model-config/switch-sources", { headers: managerHeaders(manager) });

export function switchAllModels(request: ModelSwitchAllRequest, manager?: string): Promise<ModelSwitchAllResult> {
  return api<ModelSwitchAllResult>("/model-config/switch-all", { method: "POST", json: request, headers: managerHeaders(manager) });
}

/** The direction pins and, from a server that lists them, every direction lead (docs/assistant/model-config.md
 *  "Direction pins"). */
export const directionPins = (manager?: string) =>
  api<ModelDirectionPins>("/model-config/direction-pins", { headers: managerHeaders(manager) });

/** Pins direction lead `direction` (a launcher provider, an optional model and effort) for itself and its Agents. */
export const putDirectionPin = (direction: string, pin: ModelDirectionPinRequest, manager?: string) =>
  api<ModelDirectionPin>(`/model-config/direction-pins/${encodeURIComponent(direction)}`, { method: "PUT", json: pin, headers: managerHeaders(manager) });

/** Returns direction lead `direction` to the defaults. */
export const deleteDirectionPin = (direction: string, manager?: string) =>
  api<{ removed: boolean }>(`/model-config/direction-pins/${encodeURIComponent(direction)}`, { method: "DELETE", headers: managerHeaders(manager) });

/** The conversations with a model of their own (each says whether it is pinned) and the scheduled tasks with theirs. */
export const conversationPicks = (manager?: string) =>
  api<ModelConversationPicks>("/model-config/conversation-picks", { headers: managerHeaders(manager) });

/** How many pinned directions and pinned conversations (not leads) a switch will leave alone. */
export function pinnedCounts(pins: ModelDirectionPins | null, picks: ModelConversationPicks | null): { directions: number; conversations: number } {
  const leads = new Set((pins?.pins ?? []).map((p) => p.direction_id));
  const conversations = (picks?.conversations ?? []).filter((c) => c.pinned && !leads.has(c.session_id)).length;
  return { directions: leads.size, conversations };
}
