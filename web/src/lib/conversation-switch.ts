// Explicit logical-conversation switching. Preparing never sends a model input;
// a retry keeps the exact operation/epoch after an uncertain response.
import { t } from "../i18n";
import { sessionAgent } from "./agent-kind";
import { api } from "./api";
import { assistantEngineId, assistantSwitchNeeded } from "./assistant-execution";
import { uuid } from "./format";
import { MANAGER_HEADER } from "./manager-choice";
import { executionMachineId } from "./mesh";
import type { Launcher, ModelPick, Session } from "./types";

export const ASSISTANT_SEGMENTS_FEATURE = "assistant_segments";
export interface ConversationSwitchRequest {
  operation_id: string;
  expected_epoch: number;
  source_machine_id: string;
  machine_id: string;
  /** The four dimensions' runtime and channel; the hub accepts them next to the launcher (logicalSwitchRequest). */
  runtime?: string;
  channel?: string;
  launcher: string;
  model?: string;
  effort?: string;
  permission_mode?: string;
}
export const conversationAPIPath = (session: Pick<Session, "session_id">) => `/assistant/conversations/${encodeURIComponent(session.session_id)}`;
export interface ConversationSwitchState {
  enabled: boolean;
  epoch: number;
  supervision_required?: boolean;
  direction_clear?: boolean;
  switch?: { phase: string } | null;
  agy_fallback_handoff_pending?: boolean;
  last_auto_fresh_segment?: number;
  /** Inclusive end of the preceding section in the logical transcript. */
  last_auto_fresh_segment_after_seq?: number;
}
export const conversationSwitchState = (session: Pick<Session, "machine_id" | "session_id">, signal?: AbortSignal, manager?: string, agyFallbackStatus?: boolean): Promise<ConversationSwitchState> => api(
  `${conversationAPIPath(session)}/segments?machine_id=${encodeURIComponent(session.machine_id)}${agyFallbackStatus ? "&agy_fallback_status=1" : ""}`,
  { signal, dedupe: signal ? false : undefined, headers: manager ? { [MANAGER_HEADER]: manager } : undefined },
);
export async function prepareConversationSwitch(session: Session, pick: ModelPick, targetMachineId?: string): Promise<ConversationSwitchRequest> {
  const state = await conversationSwitchState(session);
  if (!state.enabled || !Number.isSafeInteger(state.epoch) || state.epoch < 1) throw new Error(t("chat-modelpanel.switch_unavailable"));
  const destinationMachine = targetMachineId?.trim() || executionMachineId(session);
  // Built field by field: the hub decodes this body strictly (DisallowUnknownFields), so a pick that grows a field
  // must never leak it into the request and turn the switch into a 400.
  const request: ConversationSwitchRequest = {
    operation_id: uuid(), expected_epoch: state.epoch,
    source_machine_id: session.machine_id, machine_id: destinationMachine, launcher: pick.launcher,
  };
  if (pick.runtime) request.runtime = pick.runtime;
  if (pick.channel) request.channel = pick.channel;
  if (pick.model) request.model = pick.model;
  if (pick.effort) request.effort = pick.effort;
  if (session.permission_mode) request.permission_mode = session.permission_mode;
  return request;
}
export async function submitConversationSwitch(session: Session, request: ConversationSwitchRequest): Promise<void> {
  await api(`${conversationAPIPath(session)}/switch`, { method: "POST", json: request });
}

/** Explicit-switch check for both concrete launchers and spec/passthrough picks where `pick.launcher` is empty. */
export function assistantSpecSwitchNeeded(
  session: Session,
  pick: Pick<ModelPick, "launcher" | "runtime" | "channel">,
  target?: Launcher,
  engine?: string,
): boolean {
  if (target) {
    return assistantSwitchNeeded(session, target, engine || target.agent_type || target.agent || pick.runtime || "claude");
  }
  const targetEngine = engine || pick.runtime || "";
  if (targetEngine && assistantEngineId(sessionAgent(session).agent || "claude") !== assistantEngineId(targetEngine)) {
    return true;
  }
  if (session.launcher?.startsWith("persona_ext_")) return true;
  if (session.source_kind === "runtime" && (pick.runtime || pick.channel)) {
    if (session.source_instance_id === "agy" && assistantEngineId(targetEngine) === "agy" &&
        !session.launcher?.startsWith("agy@") && !pick.channel?.startsWith("shell:agy@")) return false;
    return Boolean(pick.channel && pick.channel !== session.source_instance_id);
  }
  return false;
}

export { assistantEngineId, assistantSwitchNeeded } from "./assistant-execution";
