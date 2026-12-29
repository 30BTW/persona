// What the hub's receipt of a sent message (GET /api/v1/ops/{id}) means for its bubble, and which messages the hub took
// after it. Loaded when a message waits on its receipt, to stay off the first screen; without it the bubble just stays.
import { t } from "../i18n";
import { api, ApiError, credentialOwner, getToken, isWriteBlockedByCompat, onCredentialChange, sessionPath, subscribeCredentialOwner } from "./api";
import { isEcho, type Seen } from "./echo";
import { activityOf, isUUID } from "./format";
import { getSession, getState, onHubEvent, subscribe } from "./store";
import { bindAutomaticReceiptChecks, checkOutbox, claimedLines, clearAutoCheck, clearFailure, CLOCK_SLACK_MS, FAILED_RETENTION_MS, failureDetails, heldOnComputer, inDoubtReason, isFastSettleCommand, neverAnswered, outboxEntry, outboxKey, outboxSent, receiptRefreshes, retryOutboxEntry, update, type ClientOperation, type OutboxCheck, type OutboxEntry, type ReceiptGate } from "./outbox";
import { usersShown } from "./outbox-ask";
import { timeNs, timeOrNaN } from "./times";
import { isKept, type KeptReply } from "./undelivered";
import { toast } from "../ui/atoms";

// A restored send that the hub is still delivering gets a brief wait before showing Check.
const PENDING_ASK_MS = 1_500;
const PENDING_ASKS = 20;

/** Initial cooldown after an inconclusive automatic inDoubt receipt check (5s -> 10s -> 20s ... capped at 5m). */
export const IN_DOUBT_BACKOFF_BASE_MS = 5_000;
/** Maximum cooldown between consecutive inconclusive automatic inDoubt receipt checks. */
export const IN_DOUBT_BACKOFF_MAX_MS = 5 * 60_000;
/** Maximum consecutive inconclusive automatic checks before background polling stops for an uncertain send. */
export const IN_DOUBT_MAX_AUTO_CHECKS = 8;
/** Maximum wall-clock age from send time for automatic inDoubt polling fallback (past hub 15m stale convergence). */
export const IN_DOUBT_AUTO_CHECK_MAX_AGE_MS = 20 * 60_000;

/** Exponential backoff delay (ms) after the n-th (1-based) inconclusive automatic receipt check. */
export function inDoubtBackoffMs(attempt: number): number {
  return Math.min(IN_DOUBT_BACKOFF_MAX_MS, IN_DOUBT_BACKOFF_BASE_MS * 2 ** Math.max(0, attempt - 1));
}

/** Whether automatic background polling may query the hub receipt for `entry` at `now`. */
export function canAutoCheckInDoubt(
  entry: Pick<OutboxEntry, "state" | "delivered" | "autoCheckStopped" | "autoCheckCount" | "nextAutoCheckAt" | "at">,
  now: number,
): boolean {
  if (entry.state !== "failed") return true;
  if (entry.autoCheckStopped) return false;
  if (entry.delivered) return true;
  if (entry.nextAutoCheckAt !== undefined && now < entry.nextAutoCheckAt) return false;
  if ((entry.autoCheckCount ?? 0) >= IN_DOUBT_MAX_AUTO_CHECKS) return false;
  if ((entry.autoCheckCount ?? 0) > 0 && entry.at > 0 && now - entry.at >= IN_DOUBT_AUTO_CHECK_MAX_AGE_MS) return false;
  return true;
}

/** Whether the model read the message, as the hub's receipt says: the one place that knows the field. A hub that does
 *  not say, or a computer that cannot tell, leaves it unconfirmed. */
const modelInput = (op: ClientOperation): "read" | "cancelled" | "unconfirmed" =>
  op.model_input === "read" || op.model_input === "cancelled" ? op.model_input : "unconfirmed";

function messageOperation(op: ClientOperation, mid: string, sid: string, id: string): boolean {
  // Go stores r.URL.Path, already decoded once. Compare the raw ids directly: decoding the receipt again would turn a
  // literal "%2F" in an id into a slash. Also accept the previously encoded form for compatibility.
  const decoded = `/api/v1/sessions/${mid}/${sid}/messages`, encoded = `/api/v1${sessionPath(mid, sid)}/messages`;
  return typeof op?.id === "string" && op.id.toLowerCase() === id.toLowerCase() && op.kind === "message" &&
    (op.target?.path === decoded || op.target?.path === encoded);
}

/** The saved HTTP outcome, when the hub recorded one. A recovered operation may have no result. */
function operationOutcome(op: ClientOperation): ApiError | undefined {
  const saved = op.result;
  if (!saved?.body || typeof saved.status !== "number") return;
  try {
    const bytes = Uint8Array.from(atob(saved.body), (c) => c.charCodeAt(0));
    const body = JSON.parse(new TextDecoder().decode(bytes)) as Record<string, unknown>;
    const message = typeof body.error === "string" && body.error ? body.error : `HTTP ${saved.status}`;
    return new ApiError(saved.status, message, body);
  } catch {
    // Missing or unreadable results have only the operation's state.
  }
}

/** The page's own requests for receipts wait their turn, two at a time: a page back online can hold many messages. */
const READS_AT_ONCE = 2;
let reading = 0;
const waiting: (() => void)[] = [];
async function inTurn<T>(read: () => Promise<T>, signal?: AbortSignal): Promise<T | undefined> {
  if (signal?.aborted) return undefined;
  if (reading < READS_AT_ONCE) reading++;
  else {
    const acquired = await new Promise<boolean>((resolve) => {
      const go = () => {
        signal?.removeEventListener("abort", cancel);
        resolve(true);
      };
      const cancel = () => {
        const index = waiting.indexOf(go);
        if (index >= 0) waiting.splice(index, 1);
        resolve(false);
      };
      waiting.push(go);
      signal?.addEventListener("abort", cancel, { once: true });
    });
    if (!acquired) return undefined;
  }
  try {
    return await read();
  } finally {
    const next = waiting.shift();
    if (next) next();
    else reading--;
  }
}

/** The name Persona signs what it sends through a Claude session's inbox with (server transcript.PersonaPeer). */
const PERSONA_PEER = "Persona";
/** How long the computer ties a line to a message after its send (server node/echo.go echoWithin). */
const TIED_WITHIN_MS = 2 * 60 * 60 * 1000;

/** A message held for approval at the computer went in after all: approved too late for the computer to tie its line,
 *  but signed as Persona's, which nothing typed there is. Its receipt never says so. */
function approvedLate(mid: string, sid: string, e: OutboxEntry): boolean {
  if (!heldOnComputer(e)) return false;
  const claimed = claimedLines(mid, sid);
  const line = usersShown(mid, sid).find((u) => u.id && !claimed.has(u.id) && !u.client_msg_id && u.from === PERSONA_PEER
    && timeOrNaN(u.ts) - e.at > TIED_WITHIN_MS && isEcho({ ...outboxSent(e), idOnly: false }, { ...u, from: undefined }));
  if (line) claimed.add(line.id!);
  return Boolean(line);
}

interface Verdict {
  result: OutboxCheck;
  patch?: Partial<OutboxEntry>;
  /** The model read it: the bubble goes. */
  gone?: true;
  /** The receipt has not resolved a send whose write never answered. */
  open?: true;
}

const pastCheckAge = (entry: OutboxEntry, now: number) => entry.at > 0 && now - entry.at >= IN_DOUBT_AUTO_CHECK_MAX_AGE_MS;
const stopChecking = { checkFailed: true, autoCheckStopped: true, nextAutoCheckAt: undefined } as const;

async function waitForPending(signal: AbortSignal): Promise<void> {
  if (signal.aborted) return;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let done!: () => void;
  try {
    await new Promise<void>((resolve) => {
      done = () => resolve();
      timer = setTimeout(done, PENDING_ASK_MS);
      signal.addEventListener("abort", done, { once: true });
    });
  } finally {
    clearTimeout(timer);
    signal.removeEventListener("abort", done);
  }
}

const pageReady = () => globalThis.document?.visibilityState !== "hidden"
  && globalThis.navigator?.onLine !== false
  && !isWriteBlockedByCompat();

export async function readReceipt(mid: string, sid: string, entry: OutboxEntry, auth: Parameters<typeof api>[1], gate?: ReceiptGate | boolean): Promise<Verdict> {
  const canDispatch = typeof gate === "function" ? gate : undefined;
  const watcherless = gate === true;
  if (watcherless && !pageReady()) return { result: "stale" };
  const auto = Boolean(gate);
  const manual = canDispatch ? undefined : new AbortController();
  const listenOwner = typeof window === "undefined" ? onCredentialChange : subscribeCredentialOwner;
  const offOwner = manual && listenOwner(() => manual.abort());
  const doc = watcherless ? globalThis.document : undefined;
  const win = watcherless ? globalThis.window : undefined;
  const onPause = () => { if (!pageReady()) manual!.abort(); };
  const onOffline = () => manual!.abort();
  doc?.addEventListener?.("visibilitychange", onPause);
  win?.addEventListener?.("offline", onOffline);
  const lifetime = canDispatch?.signal ?? manual!.signal;
  const signal = auth?.signal ? AbortSignal.any([auth.signal, lifetime]) : lifetime;
  const cancelled = (): Verdict => {
    canDispatch?.(); // Recovery may have scanned while the old request was still in flight.
    return { result: "stale" };
  };
  const gateReady = () => {
    if (canDispatch) return canDispatch();
    if (!watcherless) return true;
    if (pageReady()) return true;
    manual!.abort();
    return false;
  };
  let op: ClientOperation | undefined;
  let missing = false;
  let unavailable = false;
  let attempts = 0;
  try {
    // Check eligibility when the slot actually opens, not when joining its queue.
    const get = async () => {
      if (auth?.isAuthContextCurrent?.() === false || !gateReady() || signal.aborted) return;
      attempts++;
      return api<ClientOperation>(`/ops/${encodeURIComponent(entry.id)}`, { ...auth, signal });
    };
    const ask = () => auto ? inTurn(get, signal) : get(); // a Check does not wait for what the page asks by itself
    const canWait = () => !signal.aborted && !pastCheckAge(entry, Date.now()) && auth?.isAuthContextCurrent?.() !== false && gateReady();
    op = await ask();
    if (!attempts) return signal.aborted ? cancelled() : { result: "stale" };
    const limit = auto ? IN_DOUBT_MAX_AUTO_CHECKS - (entry.autoCheckCount ?? 0) : PENDING_ASKS + 1;
    while (entry.restored && entry.state === "failed" && !entry.checkFailed && op?.state === "pending" && !op.terminal
      && attempts < limit && canWait()) {
      await waitForPending(signal);
      if (!canWait()) break;
      const next = await ask();
      if (!next) break;
      op = next;
    }
  } catch (err) {
    if (signal.aborted) return cancelled();
    // A gateway or an older hub can return its own 404. Only the operation lookup can prove there is no receipt.
    missing = err instanceof ApiError && err.status === 404 && err.isJson && err.code === "not_found" && err.body.error === "no such operation";
    unavailable = !missing;
  } finally {
    offOwner?.();
    doc?.removeEventListener?.("visibilitychange", onPause);
    win?.removeEventListener?.("offline", onOffline);
  }
  const judged = judge(op, missing, entry, mid, sid);
  // Keep a definitive receipt that arrived before cancellation; it needs no further lookup.
  if (signal.aborted && (!judged || judged.result === "unknown")) return cancelled();
  if ((!judged || judged.result === "unknown") && !auto && approvedLate(mid, sid, entry)) return { result: "applied", gone: true };
  if (judged) return judged;
  const result: OutboxCheck = unavailable ? "unavailable" : "unknown";
  const open = entry.state === "failed" && neverAnswered(entry) ? true : undefined;
  if (entry.state === "failed" && (entry.inDoubt || open) && !entry.delivered) {
    const now = Date.now();
    const nextCount = (entry.autoCheckCount ?? 0) + (auto ? attempts : 0);
    if (entry.autoCheckStopped || nextCount >= IN_DOUBT_MAX_AUTO_CHECKS || pastCheckAge(entry, now)) {
      return { result, open, patch: { ...stopChecking, autoCheckCount: nextCount } };
    }
    if (auto) return { result, open, patch: { checkFailed: true, autoCheckCount: nextCount, nextAutoCheckAt: now + inDoubtBackoffMs(nextCount) } };
  }
  return { result, open };
}

/** What a receipt settles; undefined when it settles nothing. `missing`: the hub says it has no such operation. */
export function judge(op: ClientOperation | undefined, missing: boolean, entry: OutboxEntry, mid: string, sid: string): Verdict | undefined {
  const settled = { clearable: undefined, checkFailed: undefined, unconfirmedEcho: undefined, ...clearAutoCheck };
  const receipt = op && messageOperation(op, mid, sid, entry.id) ? op : undefined;
  const outcome = receipt && operationOutcome(receipt);
  // read is final whatever became of the send's own answer (docs/protocol/protocol.md "model input receipt")
  if (receipt && modelInput(receipt) === "read") return { result: "applied", gone: true };
  const delivered = receipt?.state === "failed" || receipt?.state === "unknown" ? outcome?.body.delivered : undefined;
  if (receipt && (receipt.state === "done" || delivered === "yes")) {
    // "later": the hub keeps it to send by itself, which is no delivery yet. A command never reaches the model.
    if (isKept(outcome?.body as KeptReply | undefined) || (!entry.lostImages && isFastSettleCommand(entry))) {
      return { result: "applied", patch: { ...clearFailure, ...settled, state: "sent", newId: undefined, inDoubt: undefined,
        acceptedAt: entry.state === "sent" ? entry.acceptedAt : Date.now() } };
    }
    const cancelled = modelInput(receipt) === "cancelled" ? true : undefined;
    if (entry.state === "sent" && entry.queued && !cancelled) {
      return { result: "unread", patch: { delivered: true, takenAt: receipt.created_at } };
    }
    if (entry.delivered && entry.cancelled === cancelled) return { result: "unread" };
    return { result: "unread", patch: { ...clearFailure, ...settled, queued: undefined, queuedScope: undefined, restoredAt: undefined, state: "failed", inDoubt: true, unconfirmedEcho: true, checkFailed: cancelled ? undefined : true, newId: false,
      delivered: true, cancelled, takenAt: receipt.created_at, error: t(cancelled ? "lib-outbox.cancelled" : "lib-outbox.delivered_unread") } };
  }
  if (entry.state === "sent" && !entry.queued) return undefined;
  if (receipt?.state === "failed" || delivered === "none") {
    const failure = outcome ? failureDetails(outcome) : { ...clearFailure, error: t("lib-outbox.delivery_failed") };
    return { result: "not_applied", patch: { ...failure, ...clearAutoCheck, queued: undefined, queuedScope: undefined, restoredAt: undefined, state: "failed", inDoubt: false, newId: true, checkFailed: undefined, unconfirmedEcho: undefined, inChat: undefined } };
  }
  const age = Date.now() - entry.at;
  // The hub keeps operations for 30 days, longer than a message is kept here, so none means it never got there.
  if (missing && isUUID(entry.id) && age >= 0 && age < FAILED_RETENTION_MS && !entry.lostImages && !inDoubtReason(entry.code, entry.relay)) {
    // The hub claims UUID operations before sending. Reuse the ID so that a concurrent original send still wins once.
    return { result: "not_applied", patch: { ...clearFailure, ...clearAutoCheck, queued: undefined, queuedScope: undefined, restoredAt: undefined, state: "failed", error: t("lib-outbox.delivery_not_recorded"), inDoubt: false, newId: false, checkFailed: undefined, unconfirmedEcho: undefined, inChat: undefined } };
  }
  if (entry.state === "sent") return undefined;
  if (receipt?.state === "unknown" && (receipt.terminal === true || outcome?.code === "op_timed_out")) {
    return { result: "unknown", patch: { checkFailed: true, autoCheckStopped: true, nextAutoCheckAt: undefined } };
  }
  return undefined;
}

/** Recheck before an explicit Resend. The hub answers an already delivered id from its receipt, so sending it
 *  again needs a new id and is allowed only if the bubble already explained the possible duplicate. */
export async function resendOutbox(mid: string, sid: string, id: string, onCheck?: (result: OutboxCheck) => void): Promise<boolean> {
  const entry = outboxEntry(mid, sid, id);
  if (entry?.state !== "failed" || (!entry.unconfirmedEcho && !entry.autoCheckStopped) || entry.lostImages) return false;
  const checked = await checkOutbox(mid, sid, id);
  const latest = outboxEntry(mid, sid, id);
  if ((entry.delivered && checked === "unread") || (latest?.autoCheckStopped && !heldOnComputer(latest) && checked === "unknown")) {
    return retryOutboxEntry(mid, sid, id, undefined, true).sent;
  }
  onCheck?.(checked);
  if (checked !== "not_applied" || latest?.inDoubt) return false;
  return retryOutboxEntry(mid, sid, id).sent;
}

export async function runReceiptAction(mid: string, sid: string, entry: OutboxEntry, resend: boolean, waiting: boolean): Promise<void> {
  const notify = (result: OutboxCheck) => {
    if (result === "applied" && heldOnComputer(entry)) toast(t("lib-answered.held_delivered"), "ok");
    else if (result === "unavailable") toast(t("lib-outbox.delivery_check_failed"), "error");
    else if (result === "unread") toast(t(waiting ? "lib-outbox.delivered_waiting_echo" : "lib-outbox.delivered_unread"), "info");
    else if (result === "unknown") toast(t(heldOnComputer(entry) ? "lib-outbox.still_held" : "lib-outbox.still_unknown"), "info");
  };
  if (resend) await resendOutbox(mid, sid, entry.id, notify);
  else notify(await checkOutbox(mid, sid, entry.id));
}

const RECHECK_DELAY_MS = 250;
const TRANSCRIPT_RECHECK_MS = 5_000;
const RECEIPT_BATCH_MS = 125;
/** How long after its send a cancelled message can still turn out read: the computer looks for 24 hours, and its report
 *  can come a little later. */
const LATE_READ_MS = 25 * 60 * 60 * 1000;
/** Whether the hub's "cancelled" can still change: until an answer that was asked for after that time. */
const cancelledForGood = (entry: OutboxEntry) =>
  Boolean(entry.cancelled && entry.asked?.ok && entry.asked.at >= entry.at + LATE_READ_MS);

/** Coalesce recovery signals and wake at the next due receipt, even without a socket reconnect. */
export function watchReceipts(
  read: (mid: string, sid: string, id: string, canStart: ReceiptGate) => Promise<OutboxCheck>,
  refresh: (key: string) => void,
  eligible: (entry: OutboxEntry) => boolean,
  inFlight: (entry: OutboxEntry) => boolean,
  asked: Set<string>,
): () => void {
  const needsFirstCheck = (entry: OutboxEntry) => (entry.restored && !entry.autoCheckStopped && !asked.has(entry.id))
    || (entry.state === "failed" && !entry.checkFailed && !entry.delivered);
  const awaitsTranscript = (entry: OutboxEntry) => entry.state === "failed"
    && Boolean(entry.inDoubt || entry.delivered || entry.nextAutoCheckAt !== undefined || entry.autoCheckStopped);
  const ready = () => document.visibilityState === "visible" && navigator.onLine !== false && Boolean(getToken()) && !isWriteBlockedByCompat();
  const lastRefresh = new Map<string, number>();
  // The next read allowed by the cooldown for each unresolved chat.
  const pendingRefresh = new Map<string, number>();
  const busy = new Set<string>();
  const blocked = new WeakSet<OutboxEntry>();
  const batches = new Map<string, { pending: number; deadline?: number }>();
  let timer: ReturnType<typeof setTimeout> | undefined;
  let signalAt = Infinity, scanAll = false, linkBack = false, active = true;
  let previous = getState().outbox;
  let autoReads = new AbortController();

  const expiry = (entry: OutboxEntry) => entry.state === "failed" && !entry.delivered && !entry.autoCheckStopped
    && (entry.autoCheckCount ?? 0) > 0 && entry.at > 0 ? entry.at + IN_DOUBT_AUTO_CHECK_MAX_AGE_MS : Infinity;
  const nextCheck = (entry: OutboxEntry, now: number) => {
    if (entry.state !== "failed" || entry.delivered || !eligible(entry) || inFlight(entry)) return Infinity;
    const at = Math.max(now, entry.nextAutoCheckAt ?? Infinity);
    return Math.min(expiry(entry), canAutoCheckInDoubt(entry, at) ? at : Infinity);
  };
  const reread = (key: string, fresh = false, recovered = false) => {
    const now = Date.now();
    const elapsed = now - (lastRefresh.get(key) ?? -Infinity);
    const entries = getState().outbox[key];
    if (!fresh && elapsed >= 0 && elapsed < TRANSCRIPT_RECHECK_MS) {
      if (recovered && entries?.some(awaitsTranscript)) pendingRefresh.set(key, now + TRANSCRIPT_RECHECK_MS - elapsed);
      return;
    }
    pendingRefresh.delete(key);
    if (entries?.length) lastRefresh.set(key, now);
    refresh(key);
  };
  const receiptDeadline = (key: string, now: number) => {
    const batch = batches.get(key);
    return batch ? (batch.deadline ??= now + RECEIPT_BATCH_MS) : now;
  };
  const flushReceipt = (key: string, now: number) => {
    if (receiptDeadline(key, now) <= now && receiptRefreshes.delete(key)) reread(key, true);
  };
  const pause = () => {
    batches.clear();
    autoReads.abort();
    autoReads = new AbortController();
    clearTimeout(timer);
    signalAt = Infinity;
    scanAll = linkBack = false;
  };
  const arm = () => {
    clearTimeout(timer);
    if (!active || !ready()) return;
    const now = Date.now();
    let at = signalAt;
    for (const key of receiptRefreshes) {
      pendingRefresh.delete(key);
      at = Math.min(at, receiptDeadline(key, now));
    }
    for (const due of pendingRefresh.values()) at = Math.min(at, due);
    for (const entries of Object.values(getState().outbox)) {
      for (const entry of entries) at = Math.min(at, nextCheck(entry, now));
    }
    if (Number.isFinite(at)) timer = setTimeout(scan, Math.min(IN_DOUBT_BACKOFF_MAX_MS, Math.max(0, at - now)));
  };
  function scan() {
    if (!active || !ready()) return;
    const owner = credentialOwner(), now = Date.now();
    // An overdue receipt can wake before the recovery debounce. Consume that recovery in the same scan.
    const signalled = scanAll || signalAt <= now, recovered = scanAll, reconnected = linkBack;
    if (signalled) { signalAt = Infinity; scanAll = linkBack = false; }
    // Keep the immediate check on reconnect for a write with no answer, within its original retry budget.
    const mayRead = (entry: OutboxEntry) => canAutoCheckInDoubt(entry, now) || (reconnected && neverAnswered(entry)
      && canAutoCheckInDoubt(entry, Math.max(now, entry.nextAutoCheckAt ?? now)));
    const settled = new Set(receiptRefreshes);
    for (const key of settled) {
      flushReceipt(key, now);
      if (credentialOwner() !== owner) return;
    }
    for (const [key, due] of pendingRefresh) if (due <= now) reread(key, true);
    for (const [key, entries] of Object.entries(getState().outbox)) {
      const split = key.indexOf("/");
      if (split <= 0) continue;
      const candidates = entries.filter((entry) => {
        if (!eligible(entry) || cancelledForGood(entry) || (entry.delivered && settled.has(key))) return false;
        if (inFlight(entry)) {
          blocked.add(entry);
          return false;
        }
        if (expiry(entry) <= now) {
          update(key, entry.id, stopChecking);
          return false;
        }
        return mayRead(entry) && (nextCheck(entry, now) <= now
          || (signalled && (needsFirstCheck(entry) || (recovered && entry.state === "failed"))));
      });
      // A stopped or cooling receipt can still be settled by the transcript of its mounted chat.
      if (recovered && !settled.has(key) && entries.some((entry) => awaitsTranscript(entry) && !mayRead(entry))) reread(key, false, true);
      if (!candidates.length) continue;
      const batch = batches.get(key) ?? { pending: 0 };
      if (batch.pending++ === 0) batches.set(key, batch);
      const jobs = candidates.map(async (entry) => {
        const result = await read(key.slice(0, split), key.slice(split + 1), entry.id, capture(entry));
        if (entry.restored && result !== "stale") asked.add(entry.id);
        return { entry, result };
      });
      // Let the batch finish early, but never wait past the first confirmation's deadline.
      void Promise.all(jobs).then((results) => {
        if (batches.get(key) !== batch) return;
        if (!--batch.pending) batches.delete(key);
        if (!active || credentialOwner() !== owner || !ready()) return;
        if (receiptRefreshes.has(key)) flushReceipt(key, Date.now());
        else if (results.some(({ entry, result }) => result !== "stale" && result !== "applied" && (result !== "unread" || entry.delivered))) {
          reread(key, false, recovered);
        }
        arm();
      });
    }
    arm();
  }
  const schedule = (all: boolean, back = false) => {
    if (!ready() || (!receiptRefreshes.size && !pendingRefresh.size && !Object.keys(previous).length)) return;
    scanAll ||= all;
    linkBack ||= back;
    signalAt = Date.now() + RECHECK_DELAY_MS;
    arm();
  };
  const recover = () => schedule(true);
  const capture = (entry: OutboxEntry): ReceiptGate => {
    const owner = credentialOwner(), { signal } = autoReads, wasReady = ready();
    return Object.assign(() => {
      if (!active || credentialOwner() !== owner || !ready()) return false;
      if (wasReady && !signal.aborted && expiry(entry) > Date.now()) return true;
      // If recovery ran while this check was still waiting, scan again after it leaves the queue.
      recover();
      return false;
    }, { signal });
  };
  const unbind = bindAutomaticReceiptChecks({ capture, wake: (entry) => {
    if (blocked.delete(entry) && !scanAll) recover();
    else arm();
  } });
  const reconnect = () => schedule(true, true);
  const foreground = () => { if (ready()) recover(); else pause(); };
  const offHello = onHubEvent("hello", reconnect);
  const offOwner = subscribeCredentialOwner(() => { pause(); busy.clear(); lastRefresh.clear(); pendingRefresh.clear(); });
  const changed = () => {
    const next = getState().outbox;
    let ended = false;
    for (const key of busy) if (!next[key]) busy.delete(key);
    for (const [key, entries] of Object.entries(next)) {
      if (!entries.some(awaitsTranscript)) { busy.delete(key); continue; }
      const split = key.indexOf("/");
      const row = getSession(key.slice(0, split), key.slice(split + 1));
      if (row && activityOf(row) === "working") busy.add(key);
      else if (row && busy.delete(key)) ended = true;
    }
    if (next === previous) { if (ended) recover(); return; }
    const now = Date.now();
    const added = Object.entries(next).some(([key, entries]) => entries.some((entry) => eligible(entry) && canAutoCheckInDoubt(entry, now)
      && needsFirstCheck(entry) && !previous[key]?.includes(entry)));
    previous = next;
    for (const key of lastRefresh.keys()) if (!next[key]) lastRefresh.delete(key);
    for (const key of pendingRefresh.keys()) if (!next[key]?.some(awaitsTranscript)) pendingRefresh.delete(key);
    if (ended || added) schedule(ended);
    else arm();
  };
  const offOutbox = subscribe(changed);
  changed();
  window.addEventListener("online", reconnect);
  window.addEventListener("offline", pause);
  window.addEventListener("focus", foreground);
  document.addEventListener("visibilitychange", foreground);
  recover();
  return () => {
    active = false;
    unbind();
    pause();
    offHello();
    offOwner();
    offOutbox();
    window.removeEventListener("online", reconnect);
    window.removeEventListener("offline", pause);
    window.removeEventListener("focus", foreground);
    document.removeEventListener("visibilitychange", foreground);
  };
}

/** One read per id: a receipt's time never changes. */
const taken = new Map<string, Promise<string | undefined>>();

function takenAt(mid: string, sid: string, id: string): Promise<string | undefined> {
  const key = `${credentialOwner()}/${outboxKey(mid, sid)}/${id}`;
  let read = taken.get(key);
  if (!read) {
    if (taken.size >= 200) taken.delete(taken.keys().next().value!);
    taken.set(key, read = api<ClientOperation>(`/ops/${encodeURIComponent(id)}`)
      .then((op) => messageOperation(op, mid, sid, id) ? op.created_at : undefined)
      .catch((err: unknown) => {
        if (!(err instanceof ApiError && err.status === 404)) taken.delete(key); // no answer now: ask again later
        return undefined;
      }));
  }
  return read;
}

/** The client_msg_ids, among the messages sent within the clocks' slack of `e`, that the hub took after it; undefined
 *  when none is that near. At most eight are asked about. */
export async function takenAfter(mid: string, sid: string, e: Pick<OutboxEntry, "id" | "at" | "takenAt">, users: Seen[]): Promise<string[] | undefined> {
  const near = [...new Set(users.flatMap((u) => u.client_msg_id && u.client_msg_id !== e.id && isUUID(u.client_msg_id)
    && Math.abs(timeOrNaN(u.ts) - e.at) <= CLOCK_SLACK_MS ? [u.client_msg_id] : []))].slice(-8);
  if (!near.length) return undefined;
  const times = await Promise.all(near.map((id) => takenAt(mid, sid, id)));
  const mine = timeNs(e.takenAt);
  return near.filter((_, i) => {
    const other = timeNs(times[i]);
    return mine !== null && other !== null && other > mine;
  });
}
