// The extension selects an object. Only the host can supply a conversation or confirm a first turn.
import { t } from "../i18n";
import { api, ApiError, credentialOwner, enc, HubTimeoutError, isTransient, READ_TIMEOUT_MS, sessionPath } from "./api";
import type { EphemeralChat } from "./ephemeral-chat";
import { type ConversationBinding, type ExtensionConversation, hasBoundConversation, startUnavailableMessageKeys, type StartUnavailableReason } from "./extension-conversation";
import { accessLost } from "./extension-visit";
import { uiPath } from "./extension-ui";
import { uuid } from "./format";
import { stampedHeaders } from "./manager-choice";
import { OP_HEADER } from "./ops";
import { inSendOrder } from "./outbox";
import { assertDelivered, type KeptReply } from "./undelivered";

type Reply = {
  status: string;
  revision: number;
  conversation?: { mid: string; sid: string };
  start_available?: boolean;
  start_unavailable_reason?: unknown;
  turn_id?: string;
};

type Receipt = {
  operation_id: string;
  state: string;
  session?: { machine_id: string; session_id: string };
  error?: { start_unavailable_reason?: unknown };
};

function readStartUnavailableReason(value: unknown): StartUnavailableReason | undefined {
  if (typeof value === "string" && Object.hasOwn(startUnavailableMessageKeys, value)) return value as StartUnavailableReason;
}

function unavailableBinding(reason?: StartUnavailableReason, revision?: number): ConversationBinding {
  return {
    status: "unsupported", revision, start_available: false,
    ...(reason ? { start_unavailable_reason: reason } : { reason: t("sidepanel.ext_start_unavailable") }),
  };
}

function bindingOf(reply: Reply): ConversationBinding {
  const { status, conversation, revision, start_available, turn_id } = reply;
  if (!Number.isSafeInteger(revision) || revision < 0) throw new Error("Invalid revision");
  const fields = { revision, start_available, turn_id };
  if (status === "unbound" || (status === "invalidated" && revision > 0)) {
    const reason = start_available === false ? readStartUnavailableReason(reply.start_unavailable_reason) : undefined;
    return { ...fields, status, ...(reason && { start_unavailable_reason: reason }) };
  }
  if ((status === "active" || status === "archived") && revision > 0 &&
    typeof conversation?.mid === "string" && conversation.mid && typeof conversation.sid === "string" && conversation.sid) {
    return { ...fields, status, mid: conversation.mid, sid: conversation.sid };
  }
  throw new Error("Invalid conversation binding");
}

/** The mounted composer owns recovery, and its visit signal fences queued dispatches. */
export function createEphemeralChat(page: ExtensionConversation, onUncertain: () => void): EphemeralChat {
  const { draftKey, signal, request } = page;
  function send(mid: string, sid: string, id: string, payload: object) {
    return inSendOrder(draftKey, async function post() {
      if (signal.aborted) return false;
      try {
        const reply = await request<KeptReply>(`${sessionPath(mid, sid)}/messages`, {
          method: "POST", headers: { [OP_HEADER]: id }, json: { ...payload, client_msg_id: id },
        });
        if (signal.aborted) return false;
        assertDelivered(reply);
        return true;
      } catch {
        if (!signal.aborted) onUncertain();
        return false;
      }
    });
  }
  return { draftKey, signal, request, send };
}

export async function connectExtensionConversation(page: ExtensionConversation, signal: AbortSignal, resume?: string) {
  const { origin, intent } = page;
  const path = uiPath(origin.extension, origin.ui) + "/conversation/";
  const owner = origin.owner ?? credentialOwner();
  const current = () => !page.signal.aborted && !signal.aborted && owner === credentialOwner();
  const options = {
    headers: stampedHeaders(origin.manager), skipManagerSelection: true, signal,
    timeout: READ_TIMEOUT_MS, isAuthContextCurrent: current, dedupe: false,
  };
  let pending = resume;
  let busy = false;

  async function post(action: "resolve" | "send" | "replace", fields?: object) {
    if (!current()) throw new DOMException("Visit ended", "AbortError");
    return api<Reply>(path + action, { ...options, method: "POST", json: { intent, ...fields } });
  }

  async function resolve() {
    const binding = bindingOf(await post("resolve"));
    if ((binding.status === "unbound" || binding.status === "invalidated") && binding.start_available !== true) {
      return unavailableBinding(binding.start_unavailable_reason, binding.revision);
    }
    return binding;
  }

  // A lost POST response may already have reserved a thread. Only read that operation on retry.
  async function receipt(id: string, admitted?: ConversationBinding): Promise<ConversationBinding> {
    const deadline = Date.now() + 240_000;
    while (current() && Date.now() < deadline) {
      const turn = await api<Receipt>(`/assistant/turns/${enc(id)}`, options);
      if (!current() || turn.operation_id !== id) break;
      if (turn.state === "failed") {
        pending = undefined;
        const reason = readStartUnavailableReason(turn.error?.start_unavailable_reason);
        if (reason) return unavailableBinding(reason);
        return { status: "unsupported", reason: t("lib-api.turn_failed") };
      }
      if (turn.state === "done") {
        const binding = admitted ?? await resolve();
        if (!current() || !hasBoundConversation(binding) ||
          turn.session?.machine_id !== binding.mid || turn.session.session_id !== binding.sid) break;
        pending = undefined;
        page.setDraft("");
        return { ...binding, turn_id: id };
      }
      if (!["queued", "running", "recording", "pending"].includes(turn.state)) break;
      if (page.getSnapshot().binding.status !== "processing") page.applyBinding({ status: "processing", turn_id: id });
      await new Promise((resume) => setTimeout(resume, 600));
    }
    return { status: "unsupported", reason: t("lib-api.turn_outcome_uncertain"), turn_id: id };
  }

  async function start(text: string, revision?: number): Promise<ConversationBinding> {
    const operation_id = uuid();
    const input = { operation_id, text };
    page.applyBinding({ status: "sending", turn_id: operation_id });
    let reply: Reply;
    try {
      reply = await (revision ? post("replace", { ...input, revision }) : post("send", input));
    } catch (error) {
      if (!current() || accessLost(error)) throw error;
      if (error instanceof ApiError && error.status === 409) {
        if (error.code === "operation_reused") return { status: "unsupported", reason: t("sidepanel.ext_reused") };
        if (!error.code && error.body.status) return resolve();
      }
      if (error instanceof ApiError && error.status === 503 && error.code === "start_unavailable") {
        return unavailableBinding(readStartUnavailableReason(error.body.start_unavailable_reason), revision);
      }
      if (!(error instanceof HubTimeoutError || isTransient(error))) throw error;
      pending = operation_id;
      return receipt(operation_id);
    }
    if (!current()) throw new DOMException("Visit ended", "AbortError");
    pending = operation_id;
    const binding = bindingOf(reply);
    if (binding.turn_id !== operation_id || binding.status !== "active") {
      return { status: "unsupported", reason: t("lib-api.turn_outcome_uncertain"), turn_id: operation_id };
    }
    page.applyBinding({ status: "processing", turn_id: operation_id });
    return receipt(operation_id, binding);
  }

  async function run(action: () => Promise<ConversationBinding>) {
    const { binding } = page.getSnapshot();
    if (busy || !current() || binding.status === "revoked" || binding.status === "archived") return;
    busy = true;
    try {
      const binding = await action();
      if (current()) page.applyBinding(binding);
    } catch (error) {
      if (!current()) return;
      if (accessLost(error)) {
        pending = undefined;
        page.applyBinding({ status: "revoked" });
        return;
      }
      if (!pending && error instanceof ApiError && error.status === 503) {
        page.applyBinding(unavailableBinding());
        return;
      }
      const reason = t(pending ? "lib-api.turn_outcome_uncertain" : "sidepanel.ext_action_failed");
      page.applyBinding({ status: "unsupported", reason, turn_id: pending });
    } finally {
      busy = false;
    }
  }

  function retry() {
    return run(() => pending ? receipt(pending) : resolve());
  }

  async function sendDraft(text: string) {
    const { binding } = page.getSnapshot();
    if (binding.status === "unbound" && binding.start_available && text.trim()) await run(() => start(text.trim()));
  }

  async function startNew(text: string) {
    const { binding } = page.getSnapshot();
    if (binding.status === "invalidated" && binding.start_available && binding.revision && text.trim()) {
      await run(() => start(text.trim(), binding.revision));
    }
  }

  page.setActions({ retry, sendDraft, startNew, reconnect: retry });
  await retry();
}
