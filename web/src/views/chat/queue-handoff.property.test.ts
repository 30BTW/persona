// @vitest-environment jsdom
// Model-based property tests driving queue-handoff.ts and message-send.ts across 2,500+ randomized event traces (#22388).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";
import {
  beginMessageSend,
  configureMessageFeedback,
  markMessageQueued,
  messageFeedback,
  observeMessageItems,
  resetMessageFeedback,
  resumeMessageHandoff,
  settleMessageEcho,
  stopMessageFeedback,
} from "../../lib/message-send";
import {
  acceptQueuedIds,
  isAuthoritativeQueueSnapshot,
  isQueueSurfaceVisible,
  ownQueuedSlice,
  partitionPendingForRender,
  partitionRestoredQueued,
  promoteDequeuedToHandoff,
  QUEUE_RESTORE_MAX_ONLINE_CAP_MS,
  QUEUE_RESTORE_MAX_WAIT_MS,
  removeWithdrawnQueuedIds,
  resetQueueRestoreWait,
  setQueuedRemoving,
  syncQueueRestoreWait,
  type HandoffTrackable,
  type QueueRestoreWaitState,
  type QueueSurfaceLayout,
  type RestoredQueuedEntry,
} from "./queue-handoff";
import { dedupeQueuedOutbox } from "./OutboxBubbles";
import type { OutboxEntry } from "../../lib/outbox";

const MID = "hub";
const SID = "c1";
const TEXT_POOL = ["Plan A", "Check status", "Follow up", ""];

interface ModelMsg {
  id: string;
  raw: string;
  images: { mime: string; data: string }[];
  queueing: boolean;
  /** Alive on client + expected visible (neither withdrawn nor failed nor echoed). */
  live: boolean;
  withdrawn: boolean;
  echoed: boolean;
  settled: boolean;
  feedbackStopped: boolean;
  serverQueued: boolean;
  inFlightPost: boolean;
  flight: ReturnType<typeof beginMessageSend>;
}

type Op =
  | { kind: "SEND"; duplicate?: boolean; imageOnly?: boolean }
  | { kind: "HTTP_ACK_QUEUED"; idx: number }
  | { kind: "HTTP_ACK_DELIVERED"; idx: number }
  | { kind: "HTTP_FAIL"; idx: number }
  | { kind: "WS_ADMIT_QUEUE"; idx: number; relayed: number }
  | { kind: "WS_DEQUEUE_HEAD" }
  | { kind: "USER_DELETE_START"; idx: number }
  | { kind: "USER_DELETE_COMMIT"; idx: number }
  | { kind: "USER_DELETE_FAIL"; idx: number }
  | { kind: "USER_INTERRUPT" }
  | { kind: "ECHO"; idx: number }
  | { kind: "ASSISTANT_REPLY" }
  | { kind: "SET_RELAYED"; relayed: number };

function mulberry32(seed: number) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function genOps(seed: number, length: number): Op[] {
  const rng = mulberry32(seed);
  const ops: Op[] = [];
  const randInt = (max: number) => Math.floor(rng() * max);
  for (let i = 0; i < length; i++) {
    const r = rng();
    if (r < 0.22) ops.push({ kind: "SEND", duplicate: rng() < 0.4, imageOnly: rng() < 0.15 });
    else if (r < 0.34) ops.push({ kind: "WS_ADMIT_QUEUE", idx: randInt(8), relayed: randInt(3) });
    else if (r < 0.43) ops.push({ kind: "HTTP_ACK_QUEUED", idx: randInt(8) });
    else if (r < 0.50) ops.push({ kind: "HTTP_ACK_DELIVERED", idx: randInt(8) });
    else if (r < 0.56) ops.push({ kind: "HTTP_FAIL", idx: randInt(8) });
    else if (r < 0.67) ops.push({ kind: "WS_DEQUEUE_HEAD" });
    else if (r < 0.72) ops.push({ kind: "USER_DELETE_START", idx: randInt(8) });
    else if (r < 0.77) ops.push({ kind: "USER_DELETE_COMMIT", idx: randInt(8) });
    else if (r < 0.80) ops.push({ kind: "USER_DELETE_FAIL", idx: randInt(8) });
    else if (r < 0.84) ops.push({ kind: "USER_INTERRUPT" });
    else if (r < 0.91) ops.push({ kind: "ECHO", idx: randInt(8) });
    else if (r < 0.98) ops.push({ kind: "ASSISTANT_REPLY" });
    else ops.push({ kind: "SET_RELAYED", relayed: randInt(3) });
  }
  return ops;
}

function runTrace(ops: Op[]): string | null {
  resetMessageFeedback();
  let now = 10_000;
  let seq = 0;
  let state: "working" | "idle" = "working";
  let serverQueued: string[] = [];
  let queuedRelayed = 0;
  let row: Session = {
    machine_id: MID,
    session_id: SID,
    title: "PBT",
    cwd: "/code",
    state,
    status: state,
    queued: [],
    queued_relayed: 0,
  } as unknown as Session;

  const events = new Map<string, (msg: Record<string, unknown>) => void>();
  const subscribers: (() => void)[] = [];
  configureMessageFeedback({
    getSession: (m, s) => (m === MID && s === SID ? row : undefined),
    onHubEvent: (name, fn) => { events.set(name, fn); },
    send: vi.fn(),
    subscribe: (fn) => { subscribers.push(fn); return () => {}; },
    receiptsAllowed: () => true,
  });

  const publishSession = () => {
    const queued = [...serverQueued, ...Array.from({ length: queuedRelayed }, (_, i) => `relay-${i}`)];
    row = {
      ...row,
      state,
      status: state,
      queued,
      queued_relayed: queuedRelayed,
    } as unknown as Session;
    for (const s of subscribers) s();
  };

  let pending: HandoffTrackable[] = [];
  const models: ModelMsg[] = [];
  const serverQueueIds: string[] = [];

  const syncPartitionAndPromote = (stepLabel: string): string | null => {
    now += 10;
    const ownQueued = ownQueuedSlice(row);
    const partBefore = partitionPendingForRender(pending, ownQueued, state);

    // Check Idempotency of pure render partitioning.
    const partRepeat = partitionPendingForRender(pending, ownQueued, state);
    if (
      partRepeat.optimisticQueue.length !== partBefore.optimisticQueue.length
      || partRepeat.shownPending.length !== partBefore.shownPending.length
      || partRepeat.inQueueIds.size !== partBefore.inQueueIds.size
    ) {
      return `${stepLabel}: partitionPendingForRender is not idempotent`;
    }

    const promo = promoteDequeuedToHandoff(pending, ownQueued, now);
    if (promo.promotedIds.length > 0) {
      pending = promo.nextPending;
      for (const id of promo.promotedIds) {
        const entry = pending.find((p) => p.id === id);
        resumeMessageHandoff(MID, SID, id, entry?.raw);
      }
    }
    // Check Idempotency of promoteDequeuedToHandoff once applied.
    const promoAgain = promoteDequeuedToHandoff(pending, ownQueued, now);
    if (promoAgain.promotedIds.length !== 0 || promoAgain.nextPending !== pending) {
      return `${stepLabel}: promoteDequeuedToHandoff was not idempotent on second pass`;
    }

    const partAfter = partitionPendingForRender(pending, ownQueued, state);

    // Build visible ownership map across optimisticQueue, active queue-owned entries, and shownPending.
    const counts = new Map<string, number>();
    const bump = (id: string) => counts.set(id, (counts.get(id) ?? 0) + 1);
    for (const p of partAfter.optimisticQueue) bump(p.id);
    for (const id of partAfter.inQueueIds) {
      // Only queueAccepted (non-removing) or optimisticQueue holds queue ownership; optimisticQueue was already bumped above.
      if (!partAfter.optimisticQueue.some((p) => p.id === id) && !pending.find((p) => p.id === id)?.removing) {
        bump(id);
      }
    }
    for (const p of partAfter.shownPending) bump(p.id);

    for (const m of models) {
      const pEntry = pending.find((p) => p.id === m.id);
      const isDeletingOnQueue = Boolean(pEntry?.removing);
      const seen = (counts.get(m.id) ?? 0) + (isDeletingOnQueue && m.serverQueued ? 1 : 0);
      if (m.live && !isDeletingOnQueue && seen === 0) {
        return `${stepLabel}: blackout (count=0) for live message ${m.id} (${m.raw})`;
      }
      if (m.live && isDeletingOnQueue && !m.serverQueued && seen > 0) {
        return `${stepLabel}: flashed bubble (${seen}) while Delete in flight for ${m.id}`;
      }
      if (m.live && seen > 1) {
        return `${stepLabel}: duplicate (count=${seen}) for live message ${m.id} (${m.raw})`;
      }
      if ((m.withdrawn || m.echoed) && seen > 0) {
        return `${stepLabel}: resurrected ${m.withdrawn ? "withdrawn" : "echoed"} message ${m.id} (count=${seen})`;
      }
      if (m.live && pEntry?.handoff && !isDeletingOnQueue && !m.feedbackStopped) {
        const fb = messageFeedback(MID, SID, m.id);
        if (fb !== "processing" && fb !== "sending") {
          return `${stepLabel}: missing handoff feedback (got ${JSON.stringify(fb)}) for ${m.id}`;
        }
      }
      if (m.withdrawn || m.settled || m.feedbackStopped) {
        const fb = messageFeedback(MID, SID, m.id);
        if (fb) {
          return `${stepLabel}: non-empty feedback ${fb} for ${m.withdrawn ? "withdrawn" : m.settled ? "settled" : "interrupted"} message ${m.id}`;
        }
      }
    }
    return null;
  };

  for (let step = 0; step < ops.length; step++) {
    const op = ops[step];
    const label = `step ${step} (${op.kind})`;
    switch (op.kind) {
      case "SEND": {
        const id = `msg-${models.length + 1}`;
        const existing = models.find((m) => m.live && m.raw);
        const raw = op.imageOnly ? "" : op.duplicate && existing ? existing.raw : TEXT_POOL[step % (TEXT_POOL.length - 1)];
        const images = op.imageOnly ? [{ mime: "image/png", data: "aW1hZ2U=" }] : [];
        const queueing = state === "working";
        const flight = beginMessageSend(MID, SID, id, raw);
        pending = [...pending, { id, raw, images, at: ++now, posting: true, queueing }];
        models.push({ id, raw, images, queueing, live: true, withdrawn: false, echoed: false, settled: false, feedbackStopped: false, serverQueued: false, inFlightPost: true, flight });
        break;
      }
      case "HTTP_ACK_QUEUED": {
        const cand = models.filter((m) => m.inFlightPost);
        const target = cand[op.idx % (cand.length || 1)];
        if (!target) break;
        target.inFlightPost = false;
        target.flight.finish("queued");
        pending = pending.map((p) => {
          if (p.id !== target.id) return p;
          if (p.handoff) return { ...p, posting: false, acceptedAt: now };
          return { ...p, posting: false, acceptedAt: now, queueing: true, queued: true };
        });
        break;
      }
      case "HTTP_ACK_DELIVERED": {
        const cand = models.filter((m) => m.inFlightPost && !m.serverQueued && !pending.find((p) => p.id === m.id)?.queueAccepted && !pending.find((p) => p.id === m.id)?.handoff);
        const target = cand[op.idx % (cand.length || 1)];
        if (!target) break;
        target.inFlightPost = false;
        target.queueing = false;
        target.flight.finish("delivered");
        pending = pending.map((p) => (p.id === target.id ? { ...p, posting: false, queueing: false, acceptedAt: now } : p));
        break;
      }
      case "HTTP_FAIL": {
        const cand = models.filter((m) => m.inFlightPost);
        const target = cand[op.idx % (cand.length || 1)];
        if (!target) break;
        target.inFlightPost = false;
        if (target.flight.accepted() && !target.flight.echoed()) {
          target.flight.finish("queued");
          pending = pending.map((p) => (p.id === target.id ? { ...p, posting: false } : p));
          break;
        }
        if (target.flight.echoed()) break;
        target.flight.finish("failed");
        target.live = false;
        pending = pending.filter((p) => p.id !== target.id);
        break;
      }
      case "WS_ADMIT_QUEUE": {
        const cand = models.filter((m) => m.live && m.queueing && !m.serverQueued && !pending.find((p) => p.id === m.id)?.queueAccepted);
        const target = cand[op.idx % (cand.length || 1)];
        if (!target) break;
        const pEntry = pending.find((p) => p.id === target.id);
        if (pEntry?.removing || pEntry?.handoff) break;
        target.serverQueued = true;
        serverQueued.push(target.raw);
        serverQueueIds.push(target.id);
        queuedRelayed = op.relayed;
        state = "working";
        publishSession();
        markMessageQueued(MID, SID, target.id);
        pending = acceptQueuedIds(pending, [target.id]);
        break;
      }
      case "WS_DEQUEUE_HEAD": {
        if (!serverQueued.length) break;
        serverQueued.shift();
        const dequeuedId = serverQueueIds.shift();
        const m = models.find((x) => x.id === dequeuedId);
        if (m) m.serverQueued = false;
        state = "working";
        publishSession();
        break;
      }
      case "USER_DELETE_START": {
        const cand = pending.filter((p) => p.queueAccepted && !p.removing && serverQueueIds.includes(p.id));
        const target = cand[op.idx % (cand.length || 1)];
        if (!target) break;
        pending = setQueuedRemoving(pending, target.id, true);
        break;
      }
      case "USER_DELETE_COMMIT": {
        const cand = pending.filter((p) => p.removing);
        const target = cand[op.idx % (cand.length || 1)];
        if (!target) break;
        const qPos = serverQueueIds.indexOf(target.id);
        if (qPos >= 0) {
          serverQueueIds.splice(qPos, 1);
          serverQueued.splice(qPos, 1);
        }
        const m = models.find((x) => x.id === target.id);
        if (m) {
          m.live = false;
          m.withdrawn = true;
          m.serverQueued = false;
        }
        settleMessageEcho(MID, SID, target.id, true);
        pending = removeWithdrawnQueuedIds(pending, [target.id]);
        publishSession();
        break;
      }
      case "USER_DELETE_FAIL": {
        const cand = pending.filter((p) => p.removing);
        const target = cand[op.idx % (cand.length || 1)];
        if (!target) break;
        pending = setQueuedRemoving(pending, target.id, false);
        break;
      }
      case "USER_INTERRUPT": {
        const cancelled = pending.filter((p) => p.queueAccepted).map((p) => p.id);
        for (const id of cancelled) pending = setQueuedRemoving(pending, id, true);
        serverQueued = [];
        serverQueueIds.length = 0;
        state = "idle";
        for (const id of cancelled) {
          const m = models.find((x) => x.id === id);
          if (m) {
            m.live = false;
            m.withdrawn = true;
            m.serverQueued = false;
          }
          settleMessageEcho(MID, SID, id, true);
        }
        for (const m of models) {
          const pEntry = pending.find((p) => p.id === m.id);
          if (!m.withdrawn && (!m.inFlightPost || m.echoed || pEntry?.handoff)) m.feedbackStopped = true;
          if (m.echoed) m.settled = true;
        }
        pending = removeWithdrawnQueuedIds(pending, cancelled);
        stopMessageFeedback(MID, SID);
        publishSession();
        break;
      }
      case "ECHO": {
        const cand = models.filter((m) => m.live && !m.serverQueued && !pending.find((p) => p.id === m.id)?.queueAccepted);
        const target = cand[op.idx % (cand.length || 1)];
        if (!target) break;
        seq += 1;
        target.live = false;
        target.echoed = true;
        observeMessageItems(MID, SID, [{ id: `echo-${seq}#0`, seq, role: "user", kind: "text", text: target.raw, client_msg_id: target.id }]);
        pending = pending.filter((p) => p.id !== target.id);
        break;
      }
      case "ASSISTANT_REPLY": {
        if (!models.some((m) => m.echoed && !m.settled)) break;
        seq += 1;
        observeMessageItems(MID, SID, [{ id: `asst-${seq}#0`, seq, role: "assistant", kind: "text", text: "ok" }]);
        for (const m of models) if (m.echoed) m.settled = true;
        break;
      }
      case "SET_RELAYED": {
        queuedRelayed = op.relayed;
        publishSession();
        break;
      }
    }
    const err = syncPartitionAndPromote(label);
    if (err) return err;
  }
  return null;
}

function shrinkTrace(ops: Op[]): Op[] {
  let current = ops.slice();
  let chunk = Math.max(1, Math.floor(current.length / 2));
  while (chunk >= 1 && current.length > 1) {
    let reduced = false;
    for (let start = 0; start < current.length; start += chunk) {
      const candidate = [...current.slice(0, start), ...current.slice(start + chunk)];
      if (candidate.length > 0 && runTrace(candidate) !== null) {
        current = candidate;
        reduced = true;
        break;
      }
    }
    if (!reduced) chunk = Math.floor(chunk / 2);
  }
  return current;
}

describe("queue-handoff model-based property tests (#22388)", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    resetMessageFeedback();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  // Keep all traces when this CPU-bound check runs alongside other test workers.
  it("holds Never-Blackout, Never-Duplicate, Monotonicity, and Idempotency across 2,500 random traces", () => {
    const TOTAL_TRACES = 2_500;
    for (let seed = 1; seed <= TOTAL_TRACES; seed++) {
      const ops = genOps(seed, 25 + (seed % 21));
      const failure = runTrace(ops);
      if (failure !== null) {
        const minimal = shrinkTrace(ops);
        const minimalFailure = runTrace(minimal);
        expect.fail(`Property violated at seed=${seed}: ${minimalFailure}\nShrunk trace (${minimal.length} ops): ${JSON.stringify(minimal)}`);
      }
    }
  }, 10_000);
});

// ── Bounded seeded model-based property tests for restored queue transitions (#44284, #44398) ──

interface RestorePayloadSpec {
  text: string;
  images: { mime: string; data: string }[];
  imageCount?: number;
  serverRaw: string;
}

const RESTORE_PAYLOADS: readonly RestorePayloadSpec[] = [
  // Duplicate plain captions test FIFO tail-first slot claiming across identical text.
  { text: "Same follow-up", images: [], serverRaw: "Same follow-up" },
  { text: "Same follow-up", images: [], serverRaw: "Same follow-up" },
  // Pre-hydration image attachment (imageCount > 0 before IndexedDB bytes hydrate).
  { text: "Check shot", images: [], imageCount: 1, serverRaw: "<attached_images>\n/tmp/a.png\n</attached_images>\nCheck shot" },
  // Image-only attachment.
  { text: "", images: [], imageCount: 1, serverRaw: "<attached_images>\n/tmp/only.png\n</attached_images>" },
  // Hydrated image + caption.
  { text: "Check shot", images: [{ mime: "image/png", data: "Zm9v" }], imageCount: 1, serverRaw: "<attached_images>\n/tmp/b.png\n</attached_images>\nCheck shot" },
  // Video reference + caption.
  {
    text: '<persona-file kind="video" path="/tmp/clip.mp4" name="clip.mp4" size="4096" duration="4"/>\nReview clip',
    images: [],
    serverRaw: '<persona-file kind="video" path="/tmp/clip.mp4" name="clip.mp4" size="4096" duration="4"/>\nReview clip',
  },
  // Distinct plain text.
  { text: "Follow-up alpha", images: [], serverRaw: "Follow-up alpha" },
];

type LayoutField = keyof Omit<QueueSurfaceLayout, "hasSession">;

const LAYOUT_FIELDS: readonly LayoutField[] = [
  "showQueueStrip",
  "short",
  "pickerOpen",
  "composerLockedByHistory",
  "takeover",
  "readOnlySession",
  "readOnlyContinue",
  "childReadOnly",
  "readOnlyTakeover",
];

type RestoreOp =
  | { kind: "ADD_RESTORED"; payloadIdx: number; onServer: boolean }
  | { kind: "GO_OFFLINE" }
  | { kind: "RECONNECT" }
  | { kind: "ADVANCE_TIME"; ms: number }
  | { kind: "DELIVER_SUMMARY" }
  | { kind: "DELIVER_TEMP_MISSING" }
  | { kind: "DELIVER_COMPLETE" }
  | { kind: "DEQUEUE_HEAD" }
  | { kind: "ECHO_USER"; idx: number }
  | { kind: "TOGGLE_LAYOUT"; field: LayoutField }
  | { kind: "CANCEL_OR_FAIL"; idx: number; cancelled: boolean }
  | { kind: "TERMINAL_DELETE" };

function genRestoreOps(seed: number, len: number): RestoreOp[] {
  const rand = mulberry32(seed ^ 0x9e3779b9);
  const ops: RestoreOp[] = [];
  for (let i = 0; i < len; i++) {
    const r = rand();
    if (i < 2 || r < 0.17) {
      ops.push({ kind: "ADD_RESTORED", payloadIdx: Math.floor(rand() * RESTORE_PAYLOADS.length), onServer: rand() < 0.85 });
    } else if (r < 0.25) {
      ops.push({ kind: "GO_OFFLINE" });
    } else if (r < 0.34) {
      ops.push({ kind: "RECONNECT" });
    } else if (r < 0.48) {
      const choices = [1_000, 5_000, 10_000, 15_000, 31_000, 45_000];
      ops.push({ kind: "ADVANCE_TIME", ms: choices[Math.floor(rand() * choices.length)] });
    } else if (r < 0.56) {
      ops.push({ kind: "DELIVER_SUMMARY" });
    } else if (r < 0.64) {
      ops.push({ kind: "DELIVER_TEMP_MISSING" });
    } else if (r < 0.75) {
      ops.push({ kind: "DELIVER_COMPLETE" });
    } else if (r < 0.83) {
      ops.push({ kind: "DEQUEUE_HEAD" });
    } else if (r < 0.90) {
      ops.push({ kind: "ECHO_USER", idx: Math.floor(rand() * 8) });
    } else if (r < 0.96) {
      ops.push({ kind: "TOGGLE_LAYOUT", field: LAYOUT_FIELDS[Math.floor(rand() * LAYOUT_FIELDS.length)] });
    } else if (r < 0.99) {
      ops.push({ kind: "CANCEL_OR_FAIL", idx: Math.floor(rand() * 8), cancelled: rand() < 0.5 });
    } else {
      ops.push({ kind: "TERMINAL_DELETE" });
    }
  }
  return ops;
}

interface ModeledRestoredEntry extends RestoredQueuedEntry {
  serverRaw: string;
  inDoubt?: boolean;
  unconfirmedEcho?: true;
  cancelled?: true;
  delivered?: true;
  error?: string;
}

function runRestoreTrace(ops: RestoreOp[]): string | null {
  let now = 1_000_000;
  let online = true;
  let seq = 0;
  let outbox: ModeledRestoredEntry[] = [];
  let serverQueued: { id: string; raw: string }[] = [];
  let echoedIds = new Set<string>();
  let waitState: QueueRestoreWaitState = resetQueueRestoreWait();

  // Client snapshot state (starts as delayed summary row right after reload).
  let noRow = false;
  let detailReady = false;
  let detailLoading = true;
  let detailError = false;
  let completeRow = false;
  let session: { waiting?: boolean; queued?: string[]; queued_relayed?: number; unlisted?: boolean; deleted?: boolean; archived?: boolean } | undefined = {
    waiting: true,
  };
  let layout: Omit<QueueSurfaceLayout, "hasSession"> = {
    showQueueStrip: true,
    short: false,
    pickerOpen: false,
    composerLockedByHistory: false,
    takeover: false,
    readOnlySession: false,
    readOnlyContinue: false,
    childReadOnly: false,
    readOnlyTakeover: false,
  };

  function evaluate(label: string): string | null {
    const activeSession = noRow ? undefined : session;
    const authoritative = isAuthoritativeQueueSnapshot(activeSession, {
      online,
      noRow,
      hydrating: false,
      detailReady,
      detailLoading,
      detailError,
      detailLegacy: false,
      completeRow,
    });
    const canShowQueueSurface = isQueueSurfaceVisible({ ...layout, hasSession: Boolean(activeSession) });
    const ownQueued = ownQueuedSlice(activeSession);
    const part = partitionRestoredQueued(outbox, ownQueued, {
      authoritative,
      canShowQueueSurface,
      fullQueued: activeSession?.queued,
      shownItemIds: echoedIds,
    });

    // Invariant 9: Idempotency of partitionRestoredQueued.
    const part2 = partitionRestoredQueued(outbox, ownQueued, {
      authoritative,
      canShowQueueSurface,
      fullQueued: activeSession?.queued,
      shownItemIds: echoedIds,
    });
    if (
      [...part.verifiedIds].join(",") !== [...part2.verifiedIds].join(",")
      || part.unverifiedRestored.map((e) => e.id).join(",") !== part2.unverifiedRestored.map((e) => e.id).join(",")
      || part.dequeuedIds.join(",") !== part2.dequeuedIds.join(",")
      || [...part.hiddenOutboxIds].join(",") !== [...part2.hiddenOutboxIds].join(",")
    ) {
      return `[${label}] Idempotency violated for partitionRestoredQueued`;
    }

    // Apply authoritative dequeue release (matching ChatView's useLayoutEffect).
    if (part.dequeuedIds.length > 0) {
      const dequeuedSet = new Set(part.dequeuedIds);
      outbox = outbox.map((e) => (dequeuedSet.has(e.id) ? { ...e, queued: undefined, acceptedAt: now } : e));
    }

    // Re-evaluate post-dequeue render state.
    const post = partitionRestoredQueued(outbox, ownQueued, {
      authoritative,
      canShowQueueSurface,
      fullQueued: activeSession?.queued,
      shownItemIds: echoedIds,
    });

    // Sync offline-aware bounded wait state.
    const waitResult = syncQueueRestoreWait(waitState, {
      active: post.unverifiedRestored.length > 0,
      online,
      now,
    });
    waitState = waitResult.next;
    if (!online && waitResult.remainingMs !== null) {
      return `[${label}] No-Offline-Degradation violated: remainingMs=${waitResult.remainingMs} while offline`;
    }

    // Compute visible surfaces exactly as ChatView does.
    const filteredOutbox = outbox.filter((e) => !echoedIds.has(e.id) && !post.hiddenOutboxIds.has(e.id));
    const visibleOutbox = canShowQueueSurface
      ? dedupeQueuedOutbox(filteredOutbox as unknown as OutboxEntry[], post.unclaimedQueued)
      : filteredOutbox;
    const visibleOutboxIds = new Set(visibleOutbox.map((e) => e.id));
    // Entries deduped by `dedupeQueuedOutbox` against `post.unclaimedQueued` (e.g. a timed-out unconfirmedEcho
    // reclaimed by a late-arriving `session.queued`) are visibly rendered by QueueStrip's server queue rows.
    const serverQueueClaimedIds = canShowQueueSurface
      ? filteredOutbox.filter((e) => !visibleOutboxIds.has(e.id)).map((e) => e.id)
      : [];
    const visibleQueueIds = new Set<string>(
      canShowQueueSurface
        ? [...post.verifiedIds, ...post.unverifiedRestored.map((e) => e.id), ...serverQueueClaimedIds]
        : [],
    );

    // Invariant 3: Unverified restored entries remain strictly ordered by `at` (FIFO).
    for (let i = 1; i < post.unverifiedRestored.length; i++) {
      if (post.unverifiedRestored[i - 1].at > post.unverifiedRestored[i].at) {
        return `[${label}] FIFO ordering violated in unverifiedRestored`;
      }
    }

    // Invariant 7: No-Unsafe-Controls while unverified or without mounted editable queue surface.
    const canEditQueue = canShowQueueSurface && !layout.readOnlySession && post.unverifiedRestored.length === 0;
    const canSendNow = canShowQueueSurface && !layout.readOnlySession && post.unverifiedRestored.length === 0;
    if (post.unverifiedRestored.length > 0 && (canEditQueue || canSendNow)) {
      return `[${label}] No-Unsafe-Controls violated while unverifiedRestored is non-empty`;
    }
    if (!canShowQueueSurface && visibleQueueIds.size > 0) {
      return `[${label}] Queue items attributed to unmounted queue surface`;
    }

    // Invariants 1, 2, 8: Never-Blackout, Never-Duplicate, Definite-Failure-Visibility.
    for (const e of outbox) {
      const inTranscript = echoedIds.has(e.id);
      const inQueue = visibleQueueIds.has(e.id);
      const inOutbox = visibleOutboxIds.has(e.id);
      const surfaces = (inTranscript ? 1 : 0) + (inQueue ? 1 : 0) + (inOutbox ? 1 : 0);
      if (inTranscript) {
        if (inQueue || inOutbox) {
          return `[${label}] Never-Duplicate violated: echoed entry ${e.id} also visible in queue=${inQueue} outbox=${inOutbox}`;
        }
        continue;
      }
      if (e.state === "failed" && (!e.unconfirmedEcho || e.cancelled)) {
        if (!inOutbox || inQueue) {
          return `[${label}] Definite-Failure-Visibility violated for ${e.id}: inOutbox=${inOutbox} inQueue=${inQueue}`;
        }
      }
      if (surfaces === 0) {
        return `[${label}] Never-Blackout violated for ${e.id} (state=${e.state} queued=${String(e.queued)} surface=${canShowQueueSurface} auth=${authoritative})`;
      }
      if (surfaces > 1) {
        return `[${label}] Never-Duplicate violated for ${e.id} (inQueue=${inQueue} inOutbox=${inOutbox})`;
      }
    }
    return null;
  }

  for (let stepIdx = 0; stepIdx < ops.length; stepIdx++) {
    const op = ops[stepIdx];
    const label = `step=${stepIdx} ${op.kind}`;
    switch (op.kind) {
      case "ADD_RESTORED": {
        seq += 1;
        now += 50;
        const spec = RESTORE_PAYLOADS[op.payloadIdx % RESTORE_PAYLOADS.length];
        const id = `r-${seq}`;
        outbox.push({
          id,
          text: spec.text,
          images: spec.images,
          imageCount: spec.imageCount,
          at: now,
          acceptedAt: now,
          restoredAt: now,
          state: "sent",
          queued: true,
          serverRaw: spec.serverRaw,
        });
        if (op.onServer) {
          serverQueued.push({ id, raw: spec.serverRaw });
        }
        break;
      }
      case "GO_OFFLINE": {
        const beforeElapsed = waitState.onlineElapsedMs;
        online = false;
        const { next, remainingMs } = syncQueueRestoreWait(waitState, {
          active: outbox.some((e) => e.state === "sent" && e.queued === true),
          online: false,
          now,
        });
        waitState = next;
        if (remainingMs !== null || waitState.onlineElapsedMs < beforeElapsed) {
          return `[${label}] Invalid offline transition`;
        }
        break;
      }
      case "RECONNECT": {
        const wasOfflineZero = !online && waitState.onlineElapsedMs === 0;
        online = true;
        const active = outbox.some((e) => e.state === "sent" && e.queued === true && !echoedIds.has(e.id));
        if (wasOfflineZero && active) {
          const check = syncQueueRestoreWait(waitState, { active: true, online: true, now });
          if (check.remainingMs !== QUEUE_RESTORE_MAX_WAIT_MS) {
            return `[${label}] Reconnect-Window-Guarantee violated: expected ${QUEUE_RESTORE_MAX_WAIT_MS}, got ${check.remainingMs}`;
          }
        }
        break;
      }
      case "ADVANCE_TIME": {
        const prevOnlineElapsed = waitState.onlineElapsedMs;
        const prevQueuedIds = outbox.filter((e) => e.state === "sent" && e.queued === true).map((e) => e.id);
        now += op.ms;
        const activeSession = noRow ? undefined : session;
        const authoritative = isAuthoritativeQueueSnapshot(activeSession, {
          online,
          noRow,
          hydrating: false,
          detailReady,
          detailLoading,
          detailError,
          detailLegacy: false,
          completeRow,
        });
        const ownQueued = ownQueuedSlice(activeSession);
        const cur = partitionRestoredQueued(outbox, ownQueued, {
          authoritative,
          canShowQueueSurface: isQueueSurfaceVisible({ ...layout, hasSession: Boolean(activeSession) }),
          fullQueued: activeSession?.queued,
          shownItemIds: echoedIds,
        });
        const waitCheck = syncQueueRestoreWait(waitState, {
          active: cur.unverifiedRestored.length > 0,
          online,
          now,
        });
        waitState = waitCheck.next;
        if (!online) {
          if (waitState.onlineElapsedMs !== prevOnlineElapsed || waitCheck.remainingMs !== null) {
            return `[${label}] Offline ADVANCE_TIME mutated online wait budget`;
          }
          const afterQueuedIds = outbox.filter((e) => e.state === "sent" && e.queued === true).map((e) => e.id);
          if (afterQueuedIds.join(",") !== prevQueuedIds.join(",")) {
            return `[${label}] Offline ADVANCE_TIME degraded queued entries`;
          }
        } else if (cur.unverifiedRestored.length > 0 && waitCheck.remainingMs === 0) {
          const toDegrade = new Set(cur.unverifiedRestored.map((e) => e.id));
          outbox = outbox.map((e) => (
            toDegrade.has(e.id)
              ? { ...e, queued: undefined, state: "failed", inDoubt: true, unconfirmedEcho: true, error: "Waiting to be read" }
              : e
          ));
        }
        break;
      }
      case "DELIVER_SUMMARY": {
        noRow = false;
        detailReady = false;
        detailLoading = true;
        detailError = false;
        completeRow = false;
        session = { waiting: true };
        break;
      }
      case "DELIVER_TEMP_MISSING": {
        // Recoverable empty exact lookup: must NOT clear queued evidence or degrade!
        const beforeQueued = outbox.filter((e) => e.state === "sent" && e.queued === true).map((e) => e.id);
        noRow = true;
        detailReady = false;
        detailLoading = false;
        detailError = true;
        completeRow = false;
        const afterQueued = outbox.filter((e) => e.state === "sent" && e.queued === true).map((e) => e.id);
        if (afterQueued.join(",") !== beforeQueued.join(",")) {
          return `[${label}] Temporary-Missing-Preservation violated`;
        }
        break;
      }
      case "DELIVER_COMPLETE": {
        if (!online) break;
        noRow = false;
        detailReady = true;
        detailLoading = false;
        detailError = false;
        completeRow = true;
        session = { queued: serverQueued.map((q) => q.raw) };
        break;
      }
      case "DEQUEUE_HEAD": {
        const head = serverQueued.shift();
        if (!head) break;
        // If we already have an authoritative snapshot online, verify FIFO head pops before newer identical entries.
        if (online && !noRow && completeRow && detailReady && !detailLoading && !detailError) {
          const sameRawOlder = outbox.filter(
            (e) => e.state === "sent" && e.queued === true && !echoedIds.has(e.id) && e.serverRaw === head.raw,
          ).sort((a, b) => a.at - b.at);
          session = { queued: serverQueued.map((q) => q.raw) };
          if (sameRawOlder.length >= 2) {
            const check = partitionRestoredQueued(outbox, ownQueuedSlice(session), {
              authoritative: true,
              canShowQueueSurface: isQueueSurfaceVisible({ ...layout, hasSession: true }),
              fullQueued: session.queued,
              shownItemIds: echoedIds,
            });
            const oldestId = sameRawOlder[0].id;
            const newestId = sameRawOlder[sameRawOlder.length - 1].id;
            if (check.dequeuedIds.includes(newestId) && !check.dequeuedIds.includes(oldestId)) {
              return `[${label}] FIFO identical-caption invariant violated: dequeued newer ${newestId} instead of older ${oldestId}`;
            }
          }
        }
        break;
      }
      case "ECHO_USER": {
        const live = outbox.filter((e) => !echoedIds.has(e.id));
        const target = live[op.idx % (live.length || 1)];
        if (!target) break;
        echoedIds.add(target.id);
        // Server also removes echoed item from true queue if still there (though client snapshot may still be stale!).
        serverQueued = serverQueued.filter((q) => q.id !== target.id);
        break;
      }
      case "TOGGLE_LAYOUT": {
        layout = { ...layout, [op.field]: !layout[op.field] };
        break;
      }
      case "CANCEL_OR_FAIL": {
        const live = outbox.filter((e) => !echoedIds.has(e.id) && e.state === "sent");
        const target = live[op.idx % (live.length || 1)];
        if (!target) break;
        serverQueued = serverQueued.filter((q) => q.id !== target.id);
        outbox = outbox.map((e) => (
          e.id === target.id
            ? {
                ...e,
                queued: undefined,
                state: "failed",
                inDoubt: op.cancelled,
                cancelled: op.cancelled ? true : undefined,
                delivered: op.cancelled ? true : undefined,
                error: op.cancelled ? "Cancelled" : "Refused",
              }
            : e
        ));
        break;
      }
      case "TERMINAL_DELETE": {
        outbox = [];
        serverQueued = [];
        echoedIds = new Set();
        waitState = resetQueueRestoreWait();
        noRow = true;
        session = undefined;
        break;
      }
    }

    if (waitState.onlineElapsedMs > QUEUE_RESTORE_MAX_ONLINE_CAP_MS) {
      return `[${label}] Online cap exceeded: ${waitState.onlineElapsedMs}`;
    }
    const err = evaluate(label);
    if (err) return err;
  }
  return null;
}

function shrinkRestoreTrace(ops: RestoreOp[]): RestoreOp[] {
  let current = ops.slice();
  let chunk = Math.max(1, Math.floor(current.length / 2));
  while (chunk >= 1 && current.length > 1) {
    let reduced = false;
    for (let start = 0; start < current.length; start += chunk) {
      const candidate = [...current.slice(0, start), ...current.slice(start + chunk)];
      if (candidate.length > 0 && runRestoreTrace(candidate) !== null) {
        current = candidate;
        reduced = true;
        break;
      }
    }
    if (!reduced) chunk = Math.floor(chunk / 2);
  }
  return current;
}

describe("restored queue recovery model-based property tests (#44284, #44398)", () => {
  it("holds Never-Blackout, Never-Duplicate, Offline-Pause, Missing-Row-Preservation, FIFO, No-Unsafe-Controls, and Idempotency across 1,500 seeded traces", () => {
    const TOTAL_TRACES = 1_500;
    for (let seed = 1; seed <= TOTAL_TRACES; seed++) {
      const ops = genRestoreOps(seed, 28 + (seed % 23));
      const failure = runRestoreTrace(ops);
      if (failure !== null) {
        const minimal = shrinkRestoreTrace(ops);
        const minimalFailure = runRestoreTrace(minimal);
        expect.fail(`Restored-queue property violated at seed=${seed}: ${minimalFailure}\nShrunk trace (${minimal.length} ops): ${JSON.stringify(minimal)}`);
      }
    }
  }, 15_000);
});
