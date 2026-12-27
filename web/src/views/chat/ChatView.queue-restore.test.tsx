// @vitest-environment jsdom
// Web reload/reconnect queue recovery regressions (#44284): keep confirmed-queued follow-ups stable in order near
// the composer across delayed/missing snapshots, distinguish summary vs authoritative dequeue, scope positive queue
// evidence to account/machine/conversation, bound reconciliation, and surface real cancellations and failures.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";
import { matchesQueuedEntry } from "./queue-match";
import {
  isAuthoritativeQueueSnapshot,
  partitionRestoredQueued,
  QUEUE_RESTORE_MAX_WAIT_MS,
} from "./queue-handoff";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover/.test(q), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Readiness", () => ({
  useReadinessGate: () => ({ readiness: null, step: null, blocked: undefined, dialog: null, help() {}, confirm() {} }),
  ReadinessCard: () => null,
  ChatOnlyNote: () => null,
  FailureCard: () => null,
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
  TaskDock: () => null,
  TaskQuestions: () => null,
}));

const store = await import("../../lib/store");
const { setPairedToken, setToken } = await import("../../lib/api");
const outbox = await import("../../lib/outbox");
const { initI18n, t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { resetMessageFeedback } = await import("../../lib/message-send");
const { loadPages } = await import("../../lib/lazy-page");
const { preloadQueuePanel } = await import("../shell/chat/QueueStrip");
const { SESSIONS_LOOKUP_FEATURE } = await import("../../lib/runtime-list");
await Promise.all([initI18n("en"), loadPages(), preloadQueuePanel(), import("../../lib/outbox-receipts")]);
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const NOW = Date.parse("2026-01-02T03:05:00Z");
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

describe("queue-restore pure helpers", () => {
  it("matches video-only, file-only, stand-in caption, and pre-hydration imageCount entries", () => {
    const videoTag = '<persona-file kind="video" path="/tmp/clip.mp4" name="clip.mp4" size="2048" duration="4"/>';
    expect(matchesQueuedEntry(videoTag, { raw: videoTag })).toBe(true);
    expect(matchesQueuedEntry(`${videoTag}\n请看视频`, { raw: videoTag })).toBe(true);
    expect(matchesQueuedEntry("<attached_images>\n/tmp/a.png\n</attached_images>\nCheck this", {
      raw: "Check this",
      images: [],
      imageCount: 1,
    })).toBe(true);
    expect(matchesQueuedEntry("<attached_images>\n/tmp/a.png\n</attached_images>", {
      raw: "",
      images: [],
      imageCount: 1,
    })).toBe(true);
    expect(matchesQueuedEntry("<attached_images>\n/tmp/a.png\n</attached_images>\nCheck this", {
      raw: "Check this",
      images: [],
      imageCount: 0,
    })).toBe(false);
  });

  it("distinguishes summary, loading, errored, and offline rows from authoritative snapshots", () => {
    const base = {
      online: true, noRow: false, hydrating: false,
      detailReady: true, detailLoading: false, detailError: false,
      detailLegacy: false, completeRow: true,
    };
    const fullRow = { waiting: undefined, unlisted: false, deleted: false, archived: false };
    expect(isAuthoritativeQueueSnapshot(fullRow, base)).toBe(true);
    expect(isAuthoritativeQueueSnapshot({ ...fullRow, waiting: true }, base)).toBe(false);
    expect(isAuthoritativeQueueSnapshot({ ...fullRow, waiting: false }, base)).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, detailLoading: true })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, detailReady: false })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, detailError: true })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, completeRow: false })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, online: false })).toBe(false);
    expect(isAuthoritativeQueueSnapshot(fullRow, { ...base, completeRow: false, detailLegacy: true })).toBe(true);
  });

  it("partitions identical restored captions FIFO without letting dequeued head steal the tail slot", () => {
    const entries = [
      { id: "m1", text: "Same caption", images: [], at: 1_000, state: "sent" as const, queued: true as const },
      { id: "m2", text: "Same caption", images: [], at: 2_000, state: "sent" as const, queued: true as const },
    ];
    // Delayed snapshot: both remain unverified in chronological order.
    const delayed = partitionRestoredQueued(entries, [], { authoritative: false });
    expect(delayed.unverifiedRestored.map((e) => e.id)).toEqual(["m1", "m2"]);
    expect(delayed.dequeuedIds).toEqual([]);
    expect([...delayed.hiddenOutboxIds]).toEqual(["m2", "m1"]);

    // Authoritative FIFO dequeue leaves only the newer copy in ownQueued.
    const afterDequeue = partitionRestoredQueued(entries, ["Same caption"], { authoritative: true, fullQueued: ["Same caption"] });
    expect([...afterDequeue.verifiedIds]).toEqual(["m2"]);
    expect(afterDequeue.dequeuedIds).toEqual(["m1"]);
    expect(afterDequeue.unverifiedRestored).toEqual([]);
    expect(afterDequeue.unclaimedQueued).toEqual([]);
    expect(afterDequeue.hiddenOutboxIds.has("m1")).toBe(false);
    expect(afterDequeue.hiddenOutboxIds.has("m2")).toBe(true);
  });
});

describe("ChatView Web queue recovery across reload and reconnect (#44284)", () => {
  let host: HTMLDivElement;
  let root: Root;
  let hub: SyncHub;
  let stopRechecks: () => void;
  let messagePosts: { id: string; text: string; images?: unknown[] }[];
  let detailCalls: number;
  let detailResponse: () => Promise<Response>;
  let receiptResponse: (id: string) => Response | Promise<Response>;
  let currentQueued: string[];
  let currentState: "working" | "idle";
  let seq: number;

  const baseQuestion = (): Item => ({
    id: "u-base#0", seq: 10, role: "user", kind: "text",
    text: "Run the long verification task.", ts: new Date(NOW - 120_000).toISOString(),
  });

  const completeRow = (over: Partial<Session> = {}): Session => ({
    machine_id: MID,
    session_id: SID,
    title: "Main",
    cwd: "/code",
    agent: "claude",
    assistant: true,
    status: currentState,
    state: currentState,
    updated_at: new Date(Date.now()).toISOString(),
    capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    queued: currentQueued.length ? [...currentQueued] : undefined,
    ...over,
  });

  const summaryRow = (over: Partial<Session> = {}): Session => ({
    machine_id: MID,
    session_id: SID,
    title: "Main",
    cwd: "/code",
    agent: "claude",
    assistant: true,
    status: currentState,
    state: currentState,
    waiting: currentState === "working",
    updated_at: new Date(Date.now()).toISOString(),
    capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    ...over,
  });

  async function settle(ms = 0) {
    for (let i = 0; i < 5; i++) {
      await act(async () => { await vi.advanceTimersByTimeAsync(i === 0 ? ms : 20); });
    }
    await act(async () => { await vi.dynamicImportSettled(); });
    await act(async () => { await vi.advanceTimersByTimeAsync(20); });
  }

  async function mountChat(sid = SID) {
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={sid} assistant />));
    await settle(100);
  }

  async function setupChat(opts: { initialSummaryOnly?: boolean; initialMissingRow?: boolean; sid?: string } = {}) {
    const sid = opts.sid ?? SID;
    const chat: SyncCase = {
      name: "queue_restore", description: "", chat: { machine_id: MID, session_id: sid, assistant: true }, devices: ["a"],
      start: {
        hub: {
          history: "h1",
          lines: [baseQuestion()],
          to_seq: 10,
          interactions: [],
          session: { state: currentState },
          event_stream: "e1",
          event_seq: 0,
        },
      },
      steps: [],
      end: {},
    };
    hub = new SyncHub(chat, "a");
    FakeSocket.hub = hub;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const op = /\/ops\/([^/?]+)$/.exec(url)?.[1];
      if (op) return receiptResponse(op);
      if (url.includes("/sessions?") && url.includes("summary=0")) {
        detailCalls++;
        return detailResponse();
      }
      if (url.endsWith("/messages")) {
        const body = JSON.parse(String(init?.body)) as { client_msg_id: string; text: string; images?: unknown[] };
        messagePosts.push({ id: body.client_msg_id, text: body.text, images: body.images });
        return json({ ok: true, queued: true });
      }
      return hub.fetch(input, init);
    });
    await act(async () => { store.connect(); });
    await settle(50);
    // Enable sessions_lookup so exact detail fetch drives complete row authoritative status.
    await act(async () => {
      const row = opts.initialSummaryOnly ? summaryRow({ session_id: sid }) : completeRow({ session_id: sid });
      store.applyCompleteSessions([], [], {});
      if (opts.initialMissingRow) {
        store.patchAssistant({
          machine_id: MID,
          main: sid,
          conversations: [],
        } as unknown as Parameters<typeof store.patchAssistant>[0]);
        store.getState().sessions[MID] = [];
      } else if (opts.initialSummaryOnly) {
        // Seed summary row into assistant conversations (no complete-row mark, `waiting` boolean present).
        store.patchAssistant({
          machine_id: MID,
          main: sid,
          conversations: [row],
        } as unknown as Parameters<typeof store.patchAssistant>[0]);
        // Replace machine sessions with the summary row only.
        store.getState().sessions[MID] = [row];
      } else {
        store.applyCompleteSessions([row]);
      }
      (store.getState() as { features: string[] }).features = [SESSIONS_LOOKUP_FEATURE];
    });
    await mountChat(sid);
  }

  async function reloadChat(opts: { initialSummaryOnly?: boolean; initialMissingRow?: boolean; sid?: string } = {}) {
    await act(async () => root.unmount());
    store.disconnect();
    store.reset();
    outbox.resetRestoredForTests();
    resetMessageFeedback();
    resetStalePullsForTests();
    await setupChat(opts);
  }

  async function sendFromComposer(text: string) {
    const box = host.querySelector<HTMLTextAreaElement>("[data-composer-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, text);
      box.dispatchEvent(new Event("input", { bubbles: true }));
      box.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await settle(50);
  }

  const queueRows = () => [...host.querySelectorAll<HTMLElement>("[data-queue-row]")].map((el) => el.textContent?.trim() ?? "");
  const outboxIds = () => [...host.querySelectorAll<HTMLElement>("[data-outbox]")].map((el) => el.dataset.outbox ?? "");

  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
    vi.setSystemTime(NOW);
    vi.stubGlobal("WebSocket", FakeSocket);
    localStorage.clear();
    sessionStorage.clear();
    outbox.resetRestoredForTests();
    resetMessageFeedback();
    resetStalePullsForTests();
    setToken("tok-account-a");
    messagePosts = [];
    detailCalls = 0;
    currentQueued = [];
    currentState = "working";
    seq = 12;
    detailResponse = async () => json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-1", total: 1 });
    receiptResponse = (id) => json({
      id, kind: "message", state: "done", model_input: "unconfirmed",
      created_at: new Date(NOW).toISOString(),
      target: { path: `/api/v1/sessions/${MID}/${SID}/messages` },
      result: { status: 200, body: btoa(JSON.stringify({ ok: true, queued: true })) },
    });
    stopRechecks = outbox.startOutboxRechecks();
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(async () => {
    stopRechecks();
    await act(async () => root?.unmount());
    store.disconnect();
    store.reset();
    outbox.resetRestoredForTests();
    resetMessageFeedback();
    resetStalePullsForTests();
    host.remove();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it("keeps two >60s confirmed-queued follow-ups (image + video refs) in order near the composer across delayed snapshot reload, with no Waiting-to-be-read bubbles or unsafe controls", async () => {
    const imgFollowUp = "<attached_images>\n/tmp/shot.png\n</attached_images>\nCheck the screenshot details";
    const videoFollowUp = '<persona-file kind="video" path="/tmp/demo.mp4" name="demo.mp4" size="4096" duration="6"/>\nReview this screen recording';

    await setupChat();
    await sendFromComposer(imgFollowUp);
    await sendFromComposer(videoFollowUp);
    expect(messagePosts).toHaveLength(2);
    currentQueued = [imgFollowUp, videoFollowUp];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);
    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([]);

    // Turn runs past SENT_GRACE_MS (90s > 60s), then browser reloads while exact detail lookup is delayed
    // and only a summary row (without `queued`) is available.
    await settle(90_000);
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    const postsBeforeReload = messagePosts.length;

    await reloadChat({ initialSummaryOnly: true });
    await settle(500); // Allow receipt watcher to check /ops/{id} -> state: "done", unread

    // Both follow-ups remain in order near the composer, never jumping to Waiting-to-be-read bubbles.
    expect(queueRows()).toHaveLength(2);
    expect(queueRows()[0]).toContain("Check the screenshot details");
    expect(queueRows()[1]).toContain("Review this screen recording");
    expect(host.querySelector('[data-queue-mark="photo"]')).not.toBeNull();
    expect(host.querySelector('[data-queue-mark="video"]')).not.toBeNull();
    expect(outboxIds()).toEqual([]);
    expect(host.textContent).not.toContain(t("lib-outbox.delivered_waiting_echo"));
    expect(host.textContent).not.toContain(t("lib-outbox.delivered_unread"));

    // While unverified, no Edit / Delete / Send now controls target stale or unverified rows.
    expect(host.querySelector("[data-queue-edit]")).toBeNull();
    expect(host.querySelector("[data-queue-delete]")).toBeNull();
    expect(host.querySelector("[data-send-now]")).toBeNull();
    // Read-only reconciliation: zero blind replay POSTs.
    expect(messagePosts).toHaveLength(postsBeforeReload);

    // Delayed authoritative complete row arrives with both queued items.
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-2", total: 1 }));
    });
    await settle(100);

    // Still exactly 2 rows in order, 0 outbox bubbles, and verified row controls are now enabled.
    expect(queueRows()).toHaveLength(2);
    expect(queueRows()[0]).toContain("Check the screenshot details");
    expect(queueRows()[1]).toContain("Review this screen recording");
    expect(outboxIds()).toEqual([]);
    expect(host.querySelectorAll("[data-queue-edit]")).toHaveLength(2);
    expect(host.querySelectorAll("[data-queue-delete]")).toHaveLength(2);
    expect(host.querySelector("[data-send-now]")).not.toBeNull();
  });

  it("handles identical captions, rapid add during delayed restore, and FIFO dequeue-to-echo without duplication", async () => {
    const same = "Continue with the same check";
    await setupChat();
    await sendFromComposer(same);
    await settle(10);
    await sendFromComposer(same);
    const [firstId, secondId] = messagePosts.map((p) => p.id);
    currentQueued = [same, same];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Reload >60s later with a delayed queue snapshot.
    await settle(75_000);
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    await reloadChat({ initialSummaryOnly: true });
    await settle(300);

    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([]);

    // Rapidly add a third follow-up while the snapshot is still delayed.
    const third = "Third rapid follow-up";
    await sendFromComposer(third);
    const thirdId = messagePosts.at(-1)!.id;
    expect(queueRows()).toHaveLength(3);
    expect(queueRows()[0]).toContain(same);
    expect(queueRows()[1]).toContain(same);
    expect(queueRows()[2]).toContain(third);

    // Authoritative complete snapshot confirms all three.
    currentQueued = [same, same, third];
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-3", total: 1 }));
    });
    await settle(100);
    expect(queueRows()).toHaveLength(3);
    expect(outboxIds()).toEqual([]);

    // Authoritative FIFO dequeue removes the first identical follow-up before its transcript echo lands.
    currentQueued = [same, third];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);
    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([firstId]);
    // Smooth handoff: no Check / error alert while waiting for echo.
    expect(host.querySelector(`[data-outbox="${firstId}"] [role="alert"]`)).toBeNull();
    expect(host.querySelector(`[data-outbox="${firstId}"] [role="status"]`)).toBeNull();

    // First follow-up echoes into the transcript -> shown once, 0 outbox bubbles, 2 rows still queued.
    const echo1: Item = { id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: same, client_msg_id: firstId, ts: new Date(Date.now()).toISOString() };
    hub.apply({ append: [echo1] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [echo1], history: hub.truth.history, from_seq: echo1.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(outboxIds()).toEqual([]);
    expect(queueRows()).toHaveLength(2);
    expect(host.querySelectorAll(`[data-user-bubble][data-items="${echo1.id}"]`)).toHaveLength(1);

    // Second and third dequeue and echo cleanly.
    currentQueued = [];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    const echo2: Item = { id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: same, client_msg_id: secondId, ts: new Date(Date.now()).toISOString() };
    const echo3: Item = { id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: third, client_msg_id: thirdId, ts: new Date(Date.now()).toISOString() };
    hub.apply({ append: [echo2, echo3] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [echo2, echo3], history: hub.truth.history, from_seq: echo2.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([]);
    expect([...host.querySelectorAll<HTMLElement>("[data-user-bubble]")].filter((el) => el.textContent?.includes(same))).toHaveLength(2);
    expect([...host.querySelectorAll<HTMLElement>("[data-user-bubble]")].filter((el) => el.textContent?.includes(third))).toHaveLength(1);
  });

  it("surfaces cancellation and definite failures immediately without hiding them in a restored queue", async () => {
    const cancelText = "Cancelled queued follow-up";
    const failText = "Failed queued follow-up";
    await setupChat();
    await sendFromComposer(cancelText);
    await sendFromComposer(failText);
    const [cancelId, failId] = messagePosts.map((p) => p.id);

    await settle(75_000);
    // Keep queue snapshot delayed while receipts report authoritative cancellation and definite failure.
    detailResponse = () => new Promise<Response>(() => {});
    receiptResponse = (id) => {
      if (id === cancelId) {
        return json({
          id, kind: "message", state: "done", model_input: "cancelled",
          created_at: new Date(NOW).toISOString(),
          target: { path: `/api/v1/sessions/${MID}/${SID}/messages` },
        });
      }
      return json({
        id, kind: "message", state: "failed",
        created_at: new Date(NOW).toISOString(),
        target: { path: `/api/v1/sessions/${MID}/${SID}/messages` },
        result: { status: 400, body: btoa(JSON.stringify({ error: "Session refused input", delivered: "none" })) },
      });
    };

    await reloadChat({ initialSummaryOnly: true });
    await settle(500);

    expect(queueRows()).toHaveLength(0);
    expect(outboxIds().sort()).toEqual([cancelId, failId].sort());
    expect(host.querySelector(`[data-outbox="${cancelId}"] [role="status"]`)?.textContent).toContain(t("lib-outbox.cancelled"));
    const failAlert = host.querySelector(`[data-outbox="${failId}"] [role="alert"]`);
    expect(failAlert?.textContent).toContain("Session refused input");
    expect([...failAlert!.querySelectorAll("button")].map((b) => b.textContent)).toContain(t("chat-outboxbubbles.retry"));
  });

  it("bounds automatic reconciliation when a queue snapshot never arrives so no phantom queue persists indefinitely", async () => {
    await setupChat();
    await sendFromComposer("Bounded reconciliation check");
    const postsBeforeReload = messagePosts.length;
    await settle(75_000);

    // Exact detail lookup keeps failing with 503; receipt stays done/unread.
    detailCalls = 0;
    detailResponse = async () => json({ error: "temporary outage" }, 503);
    await reloadChat({ initialSummaryOnly: true });
    await settle(500);

    // Initially held calmly in QueuePanel (read-only) while bounded reconciliation runs.
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);

    // Advance past QUEUE_RESTORE_MAX_WAIT_MS: bounded retries occurred, no blind POST replay,
    // and the unverified queue row exits to manual Check/Copy/Delete recovery.
    await settle(QUEUE_RESTORE_MAX_WAIT_MS + 1_000);
    expect(detailCalls).toBeGreaterThanOrEqual(2);
    expect(messagePosts).toHaveLength(postsBeforeReload);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toHaveLength(1);
    const statusButtons = [...host.querySelectorAll('[data-outbox] [role="status"] button')].map((b) => b.textContent);
    expect(statusButtons).toEqual([t("chat-outboxbubbles.check"), t("chat-outboxbubbles.copy"), t("chat-outboxbubbles.delete")]);
  });

  it("surfaces a 404 missing operation immediately instead of keeping a phantom queued row", async () => {
    await setupChat();
    await sendFromComposer("Never reached hub");
    const [missingId] = messagePosts.map((p) => p.id);
    await settle(75_000);

    detailResponse = () => new Promise<Response>(() => {});
    receiptResponse = () => json({ code: "not_found", error: "no such operation" }, 404);
    await reloadChat({ initialSummaryOnly: true });
    await settle(500);

    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([missingId]);
    const alert = host.querySelector(`[data-outbox="${missingId}"] [role="alert"]`);
    expect(alert?.textContent).toContain(t("lib-outbox.delivery_not_recorded"));
    expect([...alert!.querySelectorAll("button")].map((b) => b.textContent)).toContain(t("chat-outboxbubbles.retry"));
  });

  it("reconciles cleanly after reload when authoritative idle empty queue arrives and receipt confirms read", async () => {
    await setupChat();
    await sendFromComposer("Consumed while reloading");
    const [consumedId] = messagePosts.map((p) => p.id);
    await settle(75_000);

    // Reload while summary row still reports working and detail lookup is delayed.
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    await reloadChat({ initialSummaryOnly: true });
    await settle(400);
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);

    // Authoritative complete row arrives showing turn ended with empty queue, and receipt reports model read.
    currentState = "idle";
    currentQueued = [];
    receiptResponse = (id) => json({
      id, kind: "message", state: "done", model_input: "read",
      created_at: new Date(NOW).toISOString(),
      target: { path: `/api/v1/sessions/${MID}/${SID}/messages` },
    });
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-idle", total: 1 }));
    });
    await settle(400);

    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([]);
    expect(store.getState().outbox[`${MID}/${SID}`] ?? []).toEqual([]);
    expect(localStorage.getItem(`outbox-msg:${MID}/${SID}/${consumedId}`)).toBeNull();
  });

  it("never infers queue membership from age alone for ordinary non-queued sends", async () => {
    const plainId = crypto.randomUUID();
    const oldAt = NOW - 90_000;
    localStorage.setItem(`outbox-msg:${MID}/${SID}/${plainId}`, JSON.stringify({
      id: plainId,
      text: "Plain non-queued message",
      at: oldAt,
      acceptedAt: oldAt,
      state: "sent",
      images: 0,
    }));

    detailResponse = () => new Promise<Response>(() => {});
    await setupChat({ initialSummaryOnly: true });
    await settle(500);

    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([plainId]);
  });

  it("scopes persisted positive queue evidence to account, machine, and conversation", async () => {
    await setupChat();
    await sendFromComposer("Account A private queued note");
    await settle(75_000);

    detailResponse = () => new Promise<Response>(() => {});

    // Different conversation on same account sees nothing.
    await reloadChat({ initialSummaryOnly: true, sid: "s2" });
    await settle(300);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([]);

    // Switching to Account B on the same (mid, sid) must not restore Account A's queued rows.
    await act(async () => setPairedToken("tok-account-b", "dev-account-b"));
    await reloadChat({ initialSummaryOnly: true, sid: SID });
    await settle(300);
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([]);
  });

  it("hides an echoed restored row immediately before a stale queue refresh without early notice disappearance or duplicates", async () => {
    const first = "Same queued follow-up";
    const second = "Same queued follow-up";
    await setupChat();
    await sendFromComposer(first);
    await settle(10);
    await sendFromComposer(second);
    const [firstId] = messagePosts.map((p) => p.id);
    currentQueued = [first, second];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Reload >60s later and receive the complete queue snapshot with both identical rows.
    await settle(75_000);
    await reloadChat();
    await settle(200);
    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([]);

    // An injected/notice item tagged with firstId must NOT retire the queued row before a rendered user segment arrives.
    const notice: Item = {
      id: `n-${seq}#0`, seq: seq++, role: "user", kind: "text", text: "System notice",
      client_msg_id: firstId, injected: { kind: "system", state: "supervise", line: "Notice" },
      ts: new Date(Date.now()).toISOString(),
    };
    hub.apply({ append: [notice] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [notice], history: hub.truth.history, from_seq: notice.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(queueRows()).toHaveLength(2);
    expect(outboxIds()).toEqual([]);

    // Now the real rendered user echo for firstId lands BEFORE the stale session.queued snapshot drops it.
    const echo1: Item = {
      id: `u-${seq}#0`, seq: seq++, role: "user", kind: "text", text: first,
      client_msg_id: firstId, ts: new Date(Date.now()).toISOString(),
    };
    hub.apply({ append: [echo1] });
    await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [echo1], history: hub.truth.history, from_seq: echo1.seq - 1, to_seq: hub.truth.toSeq }));
    await settle(50);
    expect(host.querySelectorAll(`[data-user-bubble][data-items="${echo1.id}"]`)).toHaveLength(1);
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);

    // Stale queue catches up to the remaining second row: still shown once with verified controls.
    currentQueued = [second];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);
    expect(queueRows()).toHaveLength(1);
    expect(outboxIds()).toEqual([]);
    expect(host.querySelectorAll("[data-queue-edit]")).toHaveLength(1);
  });

  it("keeps restored confirmed-queued items visible instead of invisible when no session row has arrived yet", async () => {
    const first = "First while session missing";
    const second = "Second while session missing";
    await setupChat();
    await sendFromComposer(first);
    await settle(10);
    await sendFromComposer(second);
    const [firstId, secondId] = messagePosts.map((p) => p.id);
    currentQueued = [first, second];
    await act(async () => store.applyCompleteSessions([completeRow()]));
    await settle(50);

    // Reload >60s later while the main session row is completely absent (both summary and detail still pending).
    await settle(75_000);
    let resolveDetail!: (res: Response) => void;
    detailResponse = () => new Promise<Response>((resolve) => { resolveDetail = resolve; });
    await reloadChat({ initialMissingRow: true });
    await settle(300);

    // QueueStrip cannot mount without a session row, so restored entries remain visible as plain sent bubbles
    // (never invisible and never degraded to Waiting-to-be-read / Check).
    expect(queueRows()).toHaveLength(0);
    expect(outboxIds()).toEqual([firstId, secondId]);
    expect(host.querySelector('[data-outbox] [role="status"], [data-outbox] [role="alert"]')).toBeNull();

    // Once the complete session row arrives, both move cleanly into QueueStrip with verified controls.
    await act(async () => {
      resolveDetail(json({ sessions: [completeRow()], remove: [], has_more: false, revision: "rev-arrived", total: 1 }));
    });
    await settle(100);
    expect(queueRows()).toHaveLength(2);
    expect(queueRows()[0]).toContain(first);
    expect(queueRows()[1]).toContain(second);
    expect(outboxIds()).toEqual([]);
    expect(host.querySelectorAll("[data-queue-edit]")).toHaveLength(2);
  });
});
