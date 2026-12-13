// Server-backed ordinary conversation pins (#31269): pure parsing, sidebar resolution,
// eligibility checks, subtree navigation deduplication, and Manager-scoped optimistic mutations.
// Reuses the shared api() client and current Manager routing without adding any Labs toggle.
import { api, credentialOwner, enc, getToken, onCredentialChange } from "./api";
import { filterOrdinaryPins, normalizeConversationPins } from "./assistant-snapshot";
import { isBackgroundSupervisor } from "./background-supervisor";
import { availableConversation } from "./conversation-deleted";
import { isAside } from "./conversation-origins";
import type { DirectionFiledSession } from "./direction-tree";
import { currentHeaders, onDefaultManager, onManagerChoice, ownerHeaders, sameManager, shownManager } from "./manager-choice";
import { getState, patchAssistant, refreshAssistant } from "./store";
import type { AssistantInfo, ConversationPin, ConversationPinReceipt, EndAndPinReceipt, Session } from "./types";

const DISALLOWED_PIN_ORIGINS = new Set(["aside", "subagent", "meeting", "weekly_review"]);

/** Parses and deduplicates server-owned `pinned_conversations` references. */
export function parseConversationPins(raw: unknown): ConversationPin[] {
  return normalizeConversationPins(raw) ?? [];
}

/** Whether ordinary conversation pin actions are supported on the current Hub + Manager connection. */
export function conversationPinsSupported(
  assistant: Pick<AssistantInfo, "conversation_pins_supported"> | null | undefined,
  readOnly = false,
): boolean {
  return !readOnly && assistant?.conversation_pins_supported === true;
}

/** Ordered ordinary pinned conversation IDs, excluding main, background supervisor, and active directions. */
export function conversationPinIds(
  assistant: Pick<AssistantInfo, "pinned_conversations" | "main" | "background_supervisor" | "leaders"> | null | undefined,
): string[] {
  if (!assistant?.pinned_conversations?.length) return [];
  const filtered = filterOrdinaryPins(assistant.pinned_conversations, assistant) ?? [];
  return filtered.map((pin) => pin.conversation_id);
}

/** Whether `sessionId` is currently an ordinary pinned conversation in `assistant`. */
export function isConversationPinned(
  assistant: Pick<AssistantInfo, "pinned_conversations" | "main" | "background_supervisor" | "leaders"> | null | undefined,
  sessionId: string | undefined,
): boolean {
  if (!sessionId) return false;
  return conversationPinIds(assistant).includes(sessionId);
}

/**
 * Resolves visible unarchived ordinary pinned conversations in hub order, before Recent filters or caps.
 * Never includes main, background supervisor, active directions, archived, deleted, or aside chats.
 * Scheduled tasks and derived ordinary chats remain eligible when explicitly pinned by the user.
 */
export function resolveSidebarPinnedConversations({
  pins,
  main,
  backgroundSupervisor,
  leaders,
  conversations,
}: {
  pins: readonly ConversationPin[] | undefined;
  main?: string;
  backgroundSupervisor?: string;
  leaders: readonly string[];
  conversations: readonly Session[];
}): Session[] {
  if (!pins?.length) return [];
  const excluded = new Set<string>(leaders);
  if (main) excluded.add(main);
  if (backgroundSupervisor) excluded.add(backgroundSupervisor);

  const byId = new Map<string, Session[]>();
  for (const c of conversations) {
    if (c.archived || !availableConversation(c) || isAside(c) || c.space) continue;
    const list = byId.get(c.session_id) ?? [];
    list.push(c);
    byId.set(c.session_id, list);
  }

  const seen = new Set<string>();
  const out: Session[] = [];
  for (const pin of pins) {
    const id = pin.conversation_id?.trim();
    if (!id || seen.has(id) || excluded.has(id)) continue;
    seen.add(id);
    const candidates = byId.get(id);
    if (!candidates?.length) continue;
    const matched = (pin.machine_id && candidates.find((c) => c.machine_id === pin.machine_id || c.execution_machine_id === pin.machine_id))
      ?? candidates[0];
    if (matched) out.push(matched);
  }
  return out;
}

/** Whether `s` is eligible for ordinary Pin/Unpin actions on the current connection. */
export function canPinConversation(
  s: Session,
  o: {
    assistant?: Pick<AssistantInfo, "conversation_pins_supported" | "main" | "background_supervisor" | "leaders" | "manager"> | null;
    main?: boolean;
    leader?: boolean;
    builtIn?: boolean;
    readOnly?: boolean;
  },
): boolean {
  if (!conversationPinsSupported(o.assistant, o.readOnly)) return false;
  if (o.main || o.leader || o.builtIn) return false;
  if (o.assistant && (s.session_id === o.assistant.main || isBackgroundSupervisor(o.assistant, s.session_id))) return false;
  if (o.assistant?.leaders?.includes(s.session_id)) return false;
  if (s.assistant === false || s.archived || s.deleted || s.space || s.agent_introduced || s.is_subagent) return false;
  if (s.origin && DISALLOWED_PIN_ORIGINS.has(s.origin)) return false;
  if (s.manager && o.assistant?.manager && !sameManager(s.manager, o.assistant.manager)) return false;
  return true;
}

/** Whether a real conversation-backed direction `s` can convert to an ordinary pin via `/end-and-pin`. */
export function canConvertDirectionToPin(
  s: Session,
  o: {
    assistant?: Pick<AssistantInfo, "conversation_pins_supported" | "main" | "background_supervisor" | "manager"> | null;
    main?: boolean;
    leader?: boolean;
    builtIn?: boolean;
    external?: boolean;
    readOnly?: boolean;
  },
): boolean {
  if (!conversationPinsSupported(o.assistant, o.readOnly)) return false;
  if (!o.leader || o.main || o.builtIn || o.external) return false;
  if (s.assistant === false || s.archived || s.deleted || s.space) return false;
  if (s.manager && o.assistant?.manager && !sameManager(s.manager, o.assistant.manager)) return false;
  return true;
}

/**
 * Checks whether a filed session row in an expanded direction/conversation tree duplicates a conversation
 * already displayed in the top-level Pinned section of this sidebar container.
 * Matches canonical logical conversation identity + machine scope so unrelated Agents on other machines
 * with the same bare session_id are never suppressed, and never relies solely on `filed.assistant`.
 */
export function matchesDisplayedPinnedConversation(
  filed: Pick<DirectionFiledSession, "machine_id" | "session_id" | "assistant">,
  displayedPins: readonly Session[],
  assistantMachineId?: string,
): boolean {
  if (!displayedPins.length) return false;
  for (const pin of displayedPins) {
    if (pin.session_id !== filed.session_id) continue;
    if (!filed.machine_id) return true;
    if (filed.machine_id === pin.machine_id) return true;
    if (pin.execution_machine_id && filed.machine_id === pin.execution_machine_id) return true;
    if (filed.assistant === true && assistantMachineId && filed.machine_id === assistantMachineId) return true;
  }
  return false;
}

// ── Manager- and Hub-scoped optimistic mutations ────────────────────────────────

interface PinScope {
  readonly owner: string;
  readonly token: string;
  readonly manager: string;
  readonly generation: number;
}

let scopeGeneration = 0;
const pendingByTarget = new Map<string, number>();

function resetPendingPins() {
  scopeGeneration++;
  pendingByTarget.clear();
}

onCredentialChange(resetPendingPins);
onManagerChoice(resetPendingPins);
onDefaultManager(resetPendingPins);

/** Tests only: resets in-flight pending state across test cases. */
export function resetConversationPinMutations() {
  resetPendingPins();
}

function captureScope(manager: string): PinScope {
  return {
    owner: credentialOwner(),
    token: getToken(),
    manager,
    generation: scopeGeneration,
  };
}

function isScopeCurrent(scope: PinScope): boolean {
  return scope.generation === scopeGeneration
    && scope.owner === credentialOwner()
    && scope.token === getToken()
    && scope.manager === shownManager();
}

function requestHeaders(s: Session, assistant: AssistantInfo | null): Record<string, string> | undefined {
  const manager = s.manager || assistant?.manager;
  return ownerHeaders(manager) ?? currentHeaders();
}

function samePins(a: readonly ConversationPin[] | undefined, b: readonly ConversationPin[] | undefined): boolean {
  if (!a && !b) return true;
  if (!a || !b || a.length !== b.length) return false;
  return a.every((item, i) => item.conversation_id === b[i]?.conversation_id && item.machine_id === b[i]?.machine_id);
}

function sameStrings(a: readonly string[] | undefined, b: readonly string[] | undefined): boolean {
  if (!a && !b) return true;
  if (!a || !b || a.length !== b.length) return false;
  return a.every((id, i) => id === b[i]);
}

function optimisticPinList(
  current: readonly ConversationPin[] | undefined,
  s: Session,
  pin: boolean,
): ConversationPin[] {
  const list = [...(current ?? [])];
  if (!pin) return list.filter((item) => item.conversation_id !== s.session_id);
  if (list.some((item) => item.conversation_id === s.session_id)) return list;
  return [{ conversation_id: s.session_id, machine_id: s.machine_id }, ...list];
}

/**
 * Pins or unpins an ordinary Persona conversation with immediate optimistic feedback,
 * rollback on error, and authoritative Manager reconciliation. Never writes `conversation_order`.
 */
export async function setConversationPinned(s: Session, pin: boolean): Promise<ConversationPinReceipt> {
  const st = getState();
  const assistant = st.assistant;
  if (!conversationPinsSupported(assistant, st.readOnlySession)) {
    throw new Error("conversation pins are not supported");
  }
  const manager = assistant?.manager || shownManager();
  const scope = captureScope(manager);
  const targetKey = `${manager}\u0000${s.session_id}`;
  const seq = (pendingByTarget.get(targetKey) ?? 0) + 1;
  pendingByTarget.set(targetKey, seq);

  const beforePins = assistant?.pinned_conversations;
  const nextPins = optimisticPinList(beforePins, s, pin);
  const patched = Boolean(assistant) && !samePins(beforePins, nextPins);
  if (patched) {
    patchAssistant({ pinned_conversations: nextPins });
  }

  try {
    const receipt = await api<ConversationPinReceipt>(`/assistant/conversations/${enc(s.session_id)}/pin`, {
      method: pin ? "POST" : "DELETE",
      ...(pin ? { json: {} } : {}),
      headers: requestHeaders(s, assistant),
      skipManagerSelection: true,
      isAuthContextCurrent: () => isScopeCurrent(scope),
    });
    if (isScopeCurrent(scope) && pendingByTarget.get(targetKey) === seq) {
      const cur = getState().assistant;
      if (cur) {
        const reconciled = optimisticPinList(cur.pinned_conversations, s, receipt.pinned);
        if (!samePins(cur.pinned_conversations, reconciled)) {
          patchAssistant({ pinned_conversations: reconciled });
        }
      }
    }
    return receipt;
  } catch (error) {
    if (isScopeCurrent(scope) && pendingByTarget.get(targetKey) === seq) {
      const cur = getState().assistant;
      if (patched && cur && samePins(cur.pinned_conversations, nextPins)) {
        patchAssistant({ pinned_conversations: beforePins });
      }
      await refreshAssistant().catch(() => {});
    }
    throw error;
  } finally {
    if (pendingByTarget.get(targetKey) === seq) {
      pendingByTarget.delete(targetKey);
    }
  }
}

/**
 * Atomically ends a real conversation-backed direction and pins it via `POST /api/v1/assistant/directions/{id}/end-and-pin`.
 * Never falls back to legacy `/directions/{id}/end`.
 */
export async function endDirectionAndPin(s: Session): Promise<EndAndPinReceipt> {
  const st = getState();
  const assistant = st.assistant;
  if (!conversationPinsSupported(assistant, st.readOnlySession)) {
    throw new Error("conversation pins are not supported");
  }
  const manager = assistant?.manager || shownManager();
  const scope = captureScope(manager);
  const targetKey = `${manager}\u0000${s.session_id}`;
  const seq = (pendingByTarget.get(targetKey) ?? 0) + 1;
  pendingByTarget.set(targetKey, seq);

  const beforeLeaders = assistant?.leaders;
  const beforePins = assistant?.pinned_conversations;
  const nextLeaders = (beforeLeaders ?? []).filter((id) => id !== s.session_id);
  const nextPins = optimisticPinList(beforePins, s, true);
  const patched = Boolean(assistant);
  if (patched) {
    patchAssistant({ leaders: nextLeaders, pinned_conversations: nextPins });
  }

  try {
    const receipt = await api<EndAndPinReceipt>(`/assistant/directions/${enc(s.session_id)}/end-and-pin`, {
      method: "POST",
      json: {},
      headers: requestHeaders(s, assistant),
      skipManagerSelection: true,
      isAuthContextCurrent: () => isScopeCurrent(scope),
    });
    if (isScopeCurrent(scope) && pendingByTarget.get(targetKey) === seq) {
      const cur = getState().assistant;
      if (cur) {
        const reconciledLeaders = (cur.leaders ?? []).filter((id) => id !== s.session_id);
        const reconciledPins = optimisticPinList(cur.pinned_conversations, s, receipt.pinned);
        if (!sameStrings(cur.leaders, reconciledLeaders) || !samePins(cur.pinned_conversations, reconciledPins)) {
          patchAssistant({ leaders: reconciledLeaders, pinned_conversations: reconciledPins });
        }
      }
    }
    return receipt;
  } catch (error) {
    if (isScopeCurrent(scope) && pendingByTarget.get(targetKey) === seq) {
      const cur = getState().assistant;
      if (patched && cur && sameStrings(cur.leaders, nextLeaders) && samePins(cur.pinned_conversations, nextPins)) {
        patchAssistant({ leaders: beforeLeaders, pinned_conversations: beforePins });
      }
      await refreshAssistant().catch(() => {});
    }
    throw error;
  } finally {
    if (pendingByTarget.get(targetKey) === seq) {
      pendingByTarget.delete(targetKey);
    }
  }
}
