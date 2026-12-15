// What the Agents list's menus do (iOS AgentRowMenu / SpaceMenuItems): pin, mute, hand to Persona. Each change shows at
// once and is put back if the hub refuses it.
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { agentHandoffText } from "./agent-handoff";
import { credentialOwner, errorText, pastHub, sessionPath } from "./api";
import { activityOf } from "./format";
import { managerHeaderFor } from "./manager-choice";
import { stopMessageFeedback } from "./message-send";
import { apiOp } from "./ops";
import { unseen } from "./seen-outbox";
import { askPersona } from "./outbox";
import { isPinned, isSpacePinned, movedPin, spaceKey, togglePin, toggleSpacePin, toggled, type AgentPins } from "./pins";
import { isMuted, toggleMute } from "./session-actions";
import { getState, saveMutes, savePins } from "./store";
import type { Session } from "./types";

/** A finished reply can be marked as seen. Muting suppresses Just finished for legacy rows;
 *  with a manager view the phase and reason already account for the user's preferences. */
export function canMarkAgentSeen(s: Session, muted: boolean): boolean {
  return unseen(s) && (Boolean(s.view) || !muted || activityOf(s) === "unread");
}

/** What the hub answered a Stop: a settled turn ends now; "cancelling" means a slow conversation is unwinding in the
 *  background and its next session status ends the wait. Older hubs answer neither. */
export interface InterruptAck {
  settled?: boolean;
  state?: string;
}

const pendingInterrupts = new Map<string, Promise<InterruptAck>>();

/** The row and chat can interrupt the same turn while its first request is still in flight. The hub and node decide
 *  whether this Agent can be stopped: a message or a turn that already ended is refused there, not re-read here. */
export function interruptAgent(mid: string, sid: string): Promise<InterruptAck> {
  const path = `${sessionPath(mid, sid)}/interrupt`;
  const requestKey = () => JSON.stringify([credentialOwner(), managerHeaderFor(path), path]);
  const key = requestKey();
  const pending = pendingInterrupts.get(key);
  if (pending) return pending;
  const current = () => requestKey() === key;
  async function send() {
    const result = await apiOp<InterruptAck>(path, { method: "POST", timeout: pastHub(90_000), isAuthContextCurrent: current });
    if (!current()) throw new DOMException("Retired interrupt", "AbortError");
    if (result.state === "unknown") throw new Error(t("lib-new-agent.outcome_unknown"));
    stopMessageFeedback(mid, sid);
    return result;
  }
  const request = send().finally(() => pendingInterrupts.delete(key));
  pendingInterrupts.set(key, request);
  return request;
}

async function putPins(next: AgentPins, done: string) {
  try {
    await savePins(next);
    toast(done, "ok");
  } catch (e) {
    toast(t("lib-agent-actions.save_failed", { error: errorText(e) }), "error");
  }
}

export function flipPin(s: Session) {
  const pins = getState().pins;
  return putPins(togglePin(s, pins), isPinned(s, pins) ? t("lib-agent-actions.unpinned") : t("lib-agent-actions.pinned"));
}

/** A pinned Agent dragged next to another in the Pinned group (keys as lib/pins.ts agentKey). The new order shows at
 *  once and goes to the hub, which tells the other browsers; a refusal puts it back and says so. */
export async function movePin(key: string, target: string, after: boolean) {
  const pins = getState().pins;
  const next = movedPin(pins, key, target, after);
  if (next === pins) return;
  try {
    await savePins(next);
  } catch (e) {
    toast(t("lib-agent-actions.save_failed", { error: errorText(e) }), "error");
  }
}

export function flipSpacePin(machineId: string, spaceName: string) {
  const pins = getState().pins;
  return putPins(toggleSpacePin(machineId, spaceName, pins), isSpacePinned(machineId, spaceName, pins) ? t("lib-agent-actions.space_unpinned") : t("lib-agent-actions.space_pinned"));
}

async function putMutes(next: ReturnType<typeof getState>["mutes"], done: string) {
  try {
    await saveMutes(next);
    toast(done, "ok");
  } catch (e) {
    toast(t("lib-agent-actions.save_failed", { error: errorText(e) }), "error");
  }
}

/** One agent's notifications: its own switch sits on top of its space's. */
export function flipMute(s: Session) {
  const next = toggleMute(s, getState().mutes);
  return putMutes(next, isMuted(s, next) ? t("lib-agent-actions.muted") : t("lib-agent-actions.unmuted"));
}

/** A space's notifications (the agents turned back on inside it keep theirs). */
export function flipSpaceMute(machineId: string, spaceName: string) {
  const m = getState().mutes;
  const key = spaceKey(machineId, spaceName);
  return putMutes({ ...m, spaces: toggled(m.spaces, key) }, m.spaces.includes(key) ? t("lib-agent-actions.space_unmuted") : t("lib-agent-actions.space_muted"));
}

/** "Hand to Persona": the agent goes to Persona's main conversation (a new one becomes it when there is none), and the page
 * moves there (the app's askPersona). */
export async function handToPersona(s: Session, machineName?: string) {
  try {
    await askPersona(agentHandoffText(s, machineName));
  } catch (e) {
    toast(t("lib-agent-actions.send_failed", { error: errorText(e) }), "error");
  }
}
