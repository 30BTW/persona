// @vitest-environment jsdom
// A Persona conversation's live text ends at its empty delta or its reply item, both of which come through the
// session's subscription. When neither arrives, an idle preview settles and stays visible until the reply lands.
// The page checks its newest items when it still needs the saved reply (#28633, #28694).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, ItemsPage, Session } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";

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
const { setToken } = await import("../../lib/api");
const { ChatView } = await import("./ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { loadPages } = await import("../../lib/lazy-page");
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const question: Item = { id: "u#0", seq: 10, role: "user", kind: "text", text: "Anything unreleased?", ts: "2026-01-02T03:00:00Z" };
const thinking: Item = { id: "p#thinking", seq: 11, role: "assistant", kind: "thinking", text: "Checking...", ts: "2026-01-02T03:00:01Z" };
const reply: Item = { id: "p#text", seq: 12, role: "assistant", kind: "text", text: "FINAL ANSWER all merged changes are released.", ts: "2026-01-02T03:01:00Z" };
const turnEnd = { id: "d#12", seq: 12, role: "system", kind: "turn_duration", turn_duration: { duration_ms: 60000 }, ts: "2026-01-02T03:01:00Z" } as unknown as Item;
const PREVIEW = "PREVIEW half of the";
const QUIET_MS = 2_000;

const startSession: Partial<Session> = { status: "working", assistant: true };

function makeCase(): SyncCase {
  return {
    name: "live_quiet_end",
    description: "",
    chat: { machine_id: MID, session_id: SID, assistant: true },
    devices: ["a"],
    start: {
      hub: {
        history: "h1",
        lines: [question, thinking],
        to_seq: 11,
        interactions: [],
        session: { state: "working", ...startSession },
        event_stream: "e1",
        event_seq: 0,
      },
    },
    steps: [],
    end: {},
  };
}

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;
let debugLines: string[];

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(new Date("2026-01-02T03:05:00Z"));
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  setToken("tok");
  host = document.createElement("div");
  document.body.appendChild(host);
  debugLines = [];
  vi.spyOn(console, "debug").mockImplementation((...args: unknown[]) => { debugLines.push(args.map(String).join(" ")); });
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  store.disconnect();
  store.reset();
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
  localStorage.clear();
});

async function settle(ms = 0) {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(i === 0 ? ms : 17);
    });
  }
}

/** Mounts the conversation; after `serve` is set, page reads get that page instead of the hub's (what the hub holds
 *  when its pushes never reached this page). */
async function mount() {
  hub = new SyncHub(makeCase(), "a");
  FakeSocket.hub = hub;
  const reads = { count: 0, serve: undefined as Item[] | undefined };
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.includes("/items?") && url.includes("turns=")) {
      reads.count++; // a page read, which is what the fallback makes (not the index or a single item)
      if (reads.serve) {
        const page: ItemsPage = { items: reads.serve, history: "h1", has_more: false, to_seq: reads.serve.at(-1)!.seq };
        return new Response(JSON.stringify(page), { status: 200, headers: { "Content-Type": "application/json" } });
      }
    }
    return hub.fetch(input, init);
  });
  store.connect();
  await settle();
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
  await settle(100);
  await act(async () => { await vi.dynamicImportSettled(); });
  return reads;
}

async function streamPreview(text = PREVIEW) {
  await act(async () => { hub.push({ type: "delta", machine_id: MID, session_id: SID, text }); });
  await settle(150);
}

async function rowSays(status: "working" | "done") {
  const current = store.getSession(MID, SID)!;
  await act(async () => {
    hub.push({ type: "sessions", machine_id: MID, sessions: [{ ...current, state: status === "working" ? "working" : "idle", status }] });
  });
  await settle(50);
}

const shows = (text: string) => host.textContent?.includes(text) ?? false;

describe("a Persona conversation's live text when its turn's end never arrives (#28694)", () => {
  it("reads the newest items after a quiet period on a finished row and shows the reply instead of the preview", async () => {
    const reads = await mount();
    await streamPreview();
    expect(shows(PREVIEW)).toBe(true);
    // The empty delta and the reply's push are lost; the row still says the turn is over.
    await rowSays("done");
    reads.serve = [question, thinking, reply, turnEnd];
    const before = reads.count;
    await settle(QUIET_MS + 500);
    await act(async () => { await vi.dynamicImportSettled(); });
    await settle(200);
    expect(reads.count).toBeGreaterThan(before);
    expect(shows(reply.text!)).toBe(true);
    expect(shows(PREVIEW)).toBe(false);
    expect(debugLines.some((line) => line.includes("live text ended by fallback"))).toBe(true);
  });

  it("does not look while the row says the turn still runs", async () => {
    const reads = await mount();
    await streamPreview();
    reads.serve = [question, thinking, reply, turnEnd];
    const before = reads.count;
    await settle(QUIET_MS * 3);
    expect(reads.count).toBe(before);
    expect(shows(PREVIEW)).toBe(true);
    expect(debugLines.some((line) => line.includes("fallback"))).toBe(false);
  });

  it("keeps the preview visible after completion when the newest page still has no reply", async () => {
    const reads = await mount();
    await streamPreview();
    await rowSays("done");
    reads.serve = [question, thinking];
    const before = reads.count;
    await settle(QUIET_MS * 5);
    expect(reads.count).toBeGreaterThan(before);
    expect(shows(PREVIEW)).toBe(true);
    expect(host.querySelector('[data-work-group="live"]')).toBeNull();
    expect(debugLines.some((line) => line.includes("live text ended by fallback"))).toBe(true);

    await act(async () => {
      hub.push({ type: "items", machine_id: MID, session_id: SID, items: [reply, turnEnd], history: "h1", from_seq: 11, to_seq: 12 });
    });
    await settle();
    expect(shows(reply.text!)).toBe(true);
    expect(shows(PREVIEW)).toBe(false);
  });

  it("starts the live text again when a later turn's delta comes after the fallback ended it", async () => {
    const reads = await mount();
    await streamPreview();
    await rowSays("done");
    reads.serve = [question, thinking, reply, turnEnd];
    await settle(QUIET_MS + 500);
    await act(async () => { await vi.dynamicImportSettled(); });
    await settle(200);
    expect(shows(PREVIEW)).toBe(false);
    await rowSays("working");
    await streamPreview("NEXT TURN streaming");
    expect(shows("NEXT TURN streaming")).toBe(true);
  });
});
