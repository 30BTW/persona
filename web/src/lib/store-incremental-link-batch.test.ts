// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  applyCompleteSessions,
  connect,
  dropSession,
  flushPushes,
  getSession,
  getState,
  onHubEvent,
  putTodo,
  refreshTodos,
  reset,
  storePerfStatsForTests,
  subscribe,
  upsertSession,
  viewSession,
  type State,
} from "./store";
import { getSeenVisit, noteShownUnseen } from "./seen-rows";
import { runtimeAgents, runtimeSessions } from "./runtime-list";
import { taskSummaryToTodo, withLinkedAgents } from "./todo-domain-wire";
import type { TaskSummary } from "../features/tasks/types";
import type { Session } from "./types";
import type { Todo } from "./todos";

class FakeSocket {
  static OPEN = 1;
  static all: FakeSocket[] = [];
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: ((ev: { code: number; reason?: string }) => void) | null = null;
  sent: Record<string, unknown>[] = [];
  constructor(public url: string) {
    FakeSocket.all.push(this);
  }
  send(raw: string) {
    this.sent.push(JSON.parse(raw));
  }
  close() {
    this.readyState = 3;
  }
  open() {
    this.readyState = 1;
    this.onopen?.();
  }
  push(msg: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }
}

let frames: (FrameRequestCallback | null)[] = [];
const runFrame = () => {
  const due = frames;
  frames = [];
  due.forEach((f) => f?.(0));
};

function online(features: string[] = ["sessions_delta", "sessions_list", "sessions_lookup"]) {
  connect();
  const s = FakeSocket.all[FakeSocket.all.length - 1];
  s.open();
  s.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 1, resumed: true, features });
  runFrame();
  return s;
}

const narrowTodo = (id: string, over: Partial<Omit<TaskSummary, "manager">> & { manager?: string } = {}): Todo =>
  taskSummaryToTodo({
    id,
    manager: "m1",
    title: id,
    phase: "working",
    updated_at: "2026-12-29T00:00:00Z",
    ...over,
  } as TaskSummary);

const makeSession = (mid: string, sid: string, over: Partial<Session> = {}): Session =>
  ({
    machine_id: mid,
    session_id: sid,
    state: "working",
    status: "working",
    title: `${mid}/${sid}`,
    cwd: `/work/${sid}`,
    started_at: "2026-12-29T00:00:00Z",
    manager: "m1",
    ...over,
  }) as Session;

function* fullScanSessions(s: State) {
  for (const rows of Object.values(s.sessions)) yield* rows;
  yield* s.sessionSummaries;
  yield* s.agentSummaries;
  yield* Object.values(s.taskRows);
}

/** Reference oracle: recompute linked agents from scratch via full-scan withLinkedAgents on raw seed todos. */
function expectFullScanParity(seedTodos: readonly Todo[]) {
  const current = getState();
  const oracle = withLinkedAgents(seedTodos, fullScanSessions(current));
  expect(current.todos).toEqual(oracle);
}

function publishRuntimeSummaries(rows: Session[]) {
  (runtimeSessions as unknown as { publish: (p: { rows: Session[]; loaded?: boolean }) => void }).publish({
    rows,
    loaded: true,
  });
}

function publishAgentSummaries(rows: Session[]) {
  (runtimeAgents as unknown as { publish: (p: { rows: Session[]; loaded?: boolean }) => void }).publish({
    rows,
    loaded: true,
  });
}

beforeEach(() => {
  reset();
  FakeSocket.all = [];
  frames = [];
  vi.spyOn(document, "hasFocus").mockReturnValue(true);
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("requestAnimationFrame", (f: FrameRequestCallback) => frames.push(f));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => {
    frames[id - 1] = null;
  });
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem: () => {}, removeItem: () => {} });
  vi.stubGlobal("fetch", vi.fn().mockImplementation(() => Promise.resolve(new Response("{}", { status: 200 }))));
});

afterEach(() => {
  reset();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("incremental linkTaskAgents parity and slice isolation", () => {
  it("matches full-scan withLinkedAgents across add, update, precedence, and delete of all 5 sources", () => {
    const sock = online();
    const tOpen = narrowTodo("t_open");
    const tClosed = narrowTodo("t_closed", { phase: "done", done_at: "2026-12-29T01:00:00Z" });
    const tOtherMgr = narrowTodo("t_other", { manager: "m2" });
    const tStatic: Todo = {
      ...narrowTodo("t_static"),
      agents: [{ machine_id: "mx", session_id: "sx", linked_at: "2026-12-29T00:00:00Z" }],
    };
    const seedTodos = [tOpen, tClosed, tOtherMgr, tStatic];
    // putTodo inserts at the front when missing, so insert in reverse to preserve seedTodos order.
    for (const todo of [...seedTodos].reverse()) putTodo(todo, true);
    expectFullScanParity(seedTodos);

    // 1. Add sessions across multiple machines (with open todo, completed_todo, other manager, and deleted row).
    sock.push({
      type: "sessions",
      machine_id: "m1",
      sessions: [
        makeSession("m1", "s1", { todo: { id: "t_open", title: "t_open" }, title: "From sessions" }),
        makeSession("m1", "s_done", { completed_todo: { id: "t_closed", title: "t_closed" }, title: "Closed worker" }),
        makeSession("m1", "s_leak", { completed_todo: { id: "t_open", title: "t_open" } }),
        makeSession("m1", "s_wrong_mgr", { todo: { id: "t_other", title: "t_other" }, manager: "m1" }),
      ],
    });
    sock.push({
      type: "sessions",
      machine_id: "m2",
      sessions: [
        makeSession("m2", "s2", { todo: { id: "t_other", title: "t_other" }, manager: "m2" }),
      ],
    });
    runFrame();
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_open")?.agents?.map((a) => [a.session_id, a.title])).toEqual([["s1", "From sessions"]]);
    expect(getState().todos.find((t) => t.id === "t_closed")?.agents?.map((a) => a.session_id)).toEqual(["s_done"]);
    expect(getState().todos.find((t) => t.id === "t_other")?.agents?.map((a) => a.session_id)).toEqual(["s2"]);
    expect(getState().todos.find((t) => t.id === "t_static")?.agents?.map((a) => a.session_id)).toEqual(["sx"]);

    // 2. Add sessionSummaries & agentSummaries including a lower-precedence duplicate of m1/s1 and a unique summary row.
    publishRuntimeSummaries([
      makeSession("m1", "s1", { todo: { id: "t_open", title: "t_open" }, title: "Lower precedence summary" }),
      makeSession("m3", "s_sum", { todo: { id: "t_open", title: "t_open" }, title: "Summary agent" }),
    ]);
    publishAgentSummaries([
      makeSession("m3", "s_sum", { todo: { id: "t_open", title: "t_open" }, title: "Lower precedence agentSummary" }),
      makeSession("m4", "s_agent", { todo: { id: "t_open", title: "t_open" }, title: "Agent summary row" }),
    ]);
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_open")?.agents?.map((a) => [a.session_id, a.title])).toEqual([
      ["s1", "From sessions"],
      ["s_sum", "Summary agent"],
      ["s_agent", "Agent summary row"],
    ]);

    // 3. Update link-relevant metadata (title, cwd, agent, started_at) via sessions_delta.
    sock.push({
      type: "sessions_delta",
      machine_id: "m1",
      upsert: [makeSession("m1", "s1", { todo: { id: "t_open", title: "t_open" }, title: "Renamed", cwd: "/new", agent: "codex" })],
      remove: [],
    });
    runFrame();
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_open")?.agents?.[0]).toMatchObject({
      session_id: "s1",
      title: "Renamed",
      cwd: "/new",
      agent: "codex",
    });

    // 4. Delete from sessions[m1]: sessionSummaries' lower-precedence copy of m1/s1 must now take over!
    dropSession("m1", "s1");
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_open")?.agents?.[0]).toMatchObject({
      session_id: "s1",
      title: "Lower precedence summary",
    });

    // 5. Clear sessionSummaries and agentSummaries -> agents disappear cleanly.
    publishRuntimeSummaries([]);
    publishAgentSummaries([]);
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_open")?.agents).toBeUndefined();
  });

  it("re-indexes only the changed slice and keeps todos referentially stable on unrelated updates", () => {
    const sock = online();
    putTodo(narrowTodo("t_1"), true);
    putTodo(narrowTodo("t_2"), true);

    // Seed 5 machines (20 sessions each, only m1 has a linked session).
    for (let m = 1; m <= 5; m++) {
      const mid = `m${m}`;
      const rows = Array.from({ length: 20 }, (_, i) =>
        makeSession(mid, `s${i}`, m === 1 && i === 0 ? { todo: { id: "t_1", title: "t_1" } } : {}),
      );
      sock.push({ type: "sessions", machine_id: mid, sessions: rows });
    }
    runFrame();
    const todosBefore = getState().todos;
    expect(todosBefore.find((t) => t.id === "t_1")?.agents?.map((a) => a.session_id)).toEqual(["s0"]);

    // 1. Update an unrelated session on m3: only m3 is scanned (1 slice scan), todos reference is unchanged.
    const beforeUnrelated = storePerfStatsForTests();
    sock.push({
      type: "sessions_delta",
      machine_id: "m3",
      upsert: [makeSession("m3", "s5", { last_text: "streaming chunk" })],
      remove: [],
    });
    runFrame();
    const afterUnrelated = storePerfStatsForTests();
    expect(afterUnrelated.linkRuns - beforeUnrelated.linkRuns).toBe(1);
    expect(afterUnrelated.linkSliceScans - beforeUnrelated.linkSliceScans).toBe(1);
    expect(getState().todos).toBe(todosBefore);

    // 2. Update non-link fields on the linked session m1/s0: only m1 is scanned, todos stays referentially identical.
    const beforeNonLink = storePerfStatsForTests();
    sock.push({
      type: "sessions_delta",
      machine_id: "m1",
      upsert: [makeSession("m1", "s0", { todo: { id: "t_1", title: "t_1" }, last_text: "new output", updated_at: "2026-12-29T00:05:00Z" })],
      remove: [],
    });
    runFrame();
    const afterNonLink = storePerfStatsForTests();
    expect(afterNonLink.linkSliceScans - beforeNonLink.linkSliceScans).toBe(1);
    expect(getState().todos).toBe(todosBefore);

    // 3. Add a new todo while sessions are unchanged: zero slice scans!
    const beforeTodoOnly = storePerfStatsForTests();
    putTodo(narrowTodo("t_3"), true);
    const afterTodoOnly = storePerfStatsForTests();
    expect(afterTodoOnly.linkSliceScans - beforeTodoOnly.linkSliceScans).toBe(0);
    expect(getState().todos.find((t) => t.id === "t_1")?.agents?.map((a) => a.session_id)).toEqual(["s0"]);

    // 4. Update only sessionSummaries: exactly 1 slice scan (sessionSummaries only, none of the 5 machines).
    const beforeSum = storePerfStatsForTests();
    publishRuntimeSummaries([makeSession("m9", "s_new", { todo: { id: "t_2", title: "t_2" } })]);
    const afterSum = storePerfStatsForTests();
    expect(afterSum.linkSliceScans - beforeSum.linkSliceScans).toBe(1);
    expect(getState().todos.find((t) => t.id === "t_2")?.agents?.map((a) => a.session_id)).toEqual(["s_new"]);
  });

  it("tracks taskRows add, update, and delete with full-scan parity and single-slice re-indexing", async () => {
    vi.useFakeTimers();
    const tSeed: Todo = {
      id: "t_owner",
      manager: "m1",
      title: "Owner",
      created_at: "2026-12-29T00:00:00Z",
      updated_at: "2026-12-29T00:00:00Z",
      agents: [{ machine_id: "m_off", session_id: "s_offpage", linked_at: "2026-12-29T00:00:00Z" }],
    };
    const tLink = narrowTodo("t_link");
    const seedTodos = [tOwnerWithCopy(tSeed), tLink];
    let deltaStep = 0;

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const parsed = new URL(url, "http://hub");
      if (parsed.pathname === "/api/v1/todos") {
        return Promise.resolve(Response.json({ todos: [tOwnerWithCopy(tSeed), tLink] }));
      }
      if (parsed.pathname === "/api/v1/sessions" && parsed.searchParams.get("session_id") === "s_offpage") {
        return Promise.resolve(Response.json({
          sessions: [makeSession("m_off", "s_offpage", { todo: { id: "t_link", title: "t_link" }, title: "Task row v1" })],
        }));
      }
      if (parsed.pathname === "/api/v1/sessions" && parsed.searchParams.has("since")) {
        if (deltaStep === 1) {
          return Promise.resolve(Response.json({
            revision: "r2",
            sessions: [makeSession("m_off", "s_offpage", { todo: { id: "t_link", title: "t_link" }, title: "Task row v2" })],
            remove: [],
            has_more: false,
            total: 1,
          }));
        }
        return Promise.resolve(Response.json({
          revision: "r3",
          sessions: [],
          remove: [JSON.stringify(["m_off", "s_offpage"])],
          has_more: false,
          total: 0,
        }));
      }
      if (parsed.pathname === "/api/v1/sessions") {
        return Promise.resolve(Response.json({ sessions: [], remove: [], has_more: false, revision: "r1", total: 0 }));
      }
      return Promise.resolve(Response.json({}));
    }));

    const sock = online();
    await runtimeSessions.load();
    for (let m = 1; m <= 3; m++) {
      sock.push({ type: "sessions", machine_id: `m${m}`, sessions: [makeSession(`m${m}`, "s0")] });
    }
    runFrame();

    // Refresh todos -> populates state.taskRows via exact lookup for m_off/s_offpage.
    await refreshTodos();
    for (let i = 0; i < 16; i++) await Promise.resolve();
    expect(Object.keys(getState().taskRows)).toHaveLength(1);
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_link")?.agents?.[0]).toMatchObject({
      session_id: "s_offpage",
      title: "Task row v1",
    });

    // Updating m1 sessions scans only m1 (not m2/m3 or taskRows) and preserves taskRows parity.
    const beforeComplete = storePerfStatsForTests();
    applyCompleteSessions([makeSession("m1", "s_extra", { todo: { id: "t_link", title: "t_link" }, title: "From m1" })]);
    const afterComplete = storePerfStatsForTests();
    expect(afterComplete.linkSliceScans - beforeComplete.linkSliceScans).toBe(1);
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_link")?.agents?.map((a) => a.session_id)).toEqual(["s_extra", "s_offpage"]);

    // Update taskRows via sessions_list delta -> taskRows updates and matches full scan.
    deltaStep = 1;
    sock.push({ type: "sessions_list", revision: "r2" });
    await vi.advanceTimersByTimeAsync(2_100);
    for (let i = 0; i < 16; i++) await Promise.resolve();
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_link")?.agents?.find((a) => a.session_id === "s_offpage")?.title).toBe("Task row v2");

    // Remove taskRow via sessions_list delta + drop m1/s_extra -> linked agents clear with full-scan parity.
    deltaStep = 2;
    sock.push({ type: "sessions_list", revision: "r3" });
    await vi.advanceTimersByTimeAsync(2_100);
    for (let i = 0; i < 16; i++) await Promise.resolve();
    dropSession("m1", "s_extra");
    expect(Object.keys(getState().taskRows)).toHaveLength(0);
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_link")?.agents).toBeUndefined();
  });

  it("handles empty todos transition and repopulation without missing session changes", () => {
    const sock = online();
    const t1 = narrowTodo("t_empty_cycle");
    putTodo(t1, true);
    sock.push({
      type: "sessions",
      machine_id: "m1",
      sessions: [makeSession("m1", "s1", { todo: { id: "t_empty_cycle", title: "t_empty_cycle" }, title: "v1" })],
    });
    runFrame();
    expect(getState().todos[0].agents?.[0].title).toBe("v1");

    // Reset clears todos to empty; push new sessions while todos is empty, then add todo back.
    reset();
    const sock2 = online();
    sock2.push({
      type: "sessions",
      machine_id: "m1",
      sessions: [makeSession("m1", "s1", { todo: { id: "t_empty_cycle", title: "t_empty_cycle" }, title: "v2" })],
    });
    runFrame();
    putTodo(t1, true);
    expectFullScanParity([t1]);
    expect(getState().todos[0].agents?.[0].title).toBe("v2");
  });
});

function tOwnerWithCopy(todo: Todo): Todo {
  return { ...todo, agents: todo.agents ? todo.agents.map((a) => ({ ...a })) : undefined };
}

describe("high-frequency WebSocket burst coalescing", () => {
  it("coalesces a 50-frame burst in one animation frame into 1 linkTaskAgents and 1 notify while firing '*' in exact order", () => {
    const sock = online();
    const t1 = narrowTodo("t_burst");
    putTodo(t1, true);
    // Seed 4 machines to ensure unchanged machines are never rescanned during the burst.
    for (let m = 1; m <= 4; m++) {
      sock.push({ type: "sessions", machine_id: `m${m}`, sessions: [makeSession(`m${m}`, "base")] });
    }
    runFrame();

    let notifies = 0;
    const offSub = subscribe(() => { notifies++; });
    const starSeqs: number[] = [];
    const offStar = onHubEvent("*", (msg) => {
      if (typeof msg.event_seq === "number") starSeqs.push(msg.event_seq);
    });

    const before = storePerfStatsForTests();
    for (let i = 1; i <= 50; i++) {
      sock.push({
        type: "sessions_delta",
        machine_id: "m1",
        event_seq: 100 + i,
        upsert: [
          makeSession("m1", "s_worker", {
            todo: { id: "t_burst", title: "t_burst" },
            title: `Step ${i}`,
            last_text: `output ${i}`,
          }),
        ],
        remove: [],
      });
    }

    // Before the animation frame fires: 0 notifies, 0 linkTaskAgents runs, all 50 '*' events delivered in exact order!
    const mid = storePerfStatsForTests();
    expect(notifies).toBe(0);
    expect(mid.linkRuns - before.linkRuns).toBe(0);
    expect(mid.notedRuns - before.notedRuns).toBe(0);
    expect(starSeqs).toHaveLength(50);
    expect(starSeqs).toEqual(Array.from({ length: 50 }, (_, i) => 101 + i));

    // Animation frame flushes once: 1 linkTaskAgents run, 1 slice scan (m1 only), 1 notify, exact final state!
    runFrame();
    const after = storePerfStatsForTests();
    expect(notifies).toBe(1);
    expect(after.linkRuns - before.linkRuns).toBe(1);
    expect(after.linkSliceScans - before.linkSliceScans).toBe(1);
    expect(after.notedRuns - before.notedRuns).toBe(1);
    expectFullScanParity([t1]);
    expect(getState().todos[0].agents?.[0]).toMatchObject({ session_id: "s_worker", title: "Step 50" });

    offSub();
    offStar();
  });

  it("guarantees zero stale reads when getState() or getSession() is called mid-burst", () => {
    const sock = online();
    const t1 = narrowTodo("t_live");
    putTodo(t1, true);
    runFrame();

    let notifies = 0;
    const offSub = subscribe(() => { notifies++; });

    for (let i = 1; i <= 20; i++) {
      sock.push({
        type: "sessions_delta",
        machine_id: "m1",
        upsert: [makeSession("m1", "s1", { todo: { id: "t_live", title: "t_live" }, title: `Mid ${i}` })],
        remove: [],
      });
    }

    // Mid-burst read sees up-to-date linked todos immediately, without firing view notifications yet.
    expect(getState().todos[0].agents?.[0].title).toBe("Mid 20");
    expect(getSession("m1", "s1")?.title).toBe("Mid 20");
    expect(notifies).toBe(0);

    // More frames before rAF, then rAF flushes once.
    for (let i = 21; i <= 40; i++) {
      sock.push({
        type: "sessions_delta",
        machine_id: "m1",
        upsert: [makeSession("m1", "s1", { todo: { id: "t_live", title: "t_live" }, title: `Mid ${i}` })],
        remove: [],
      });
    }
    runFrame();
    expect(notifies).toBe(1);
    expect(getState().todos[0].agents?.[0].title).toBe("Mid 40");
    offSub();
  });

  it("flushes immediately on hello, error, flushPushes, and synchronous non-pushing optimistic set()", () => {
    const sock = online();
    const t1 = narrowTodo("t_imm");
    putTodo(t1, true);
    runFrame();

    // 1. error frame flushes pending derived work immediately before '*' sees it.
    let seenOnError: string | undefined;
    const offErr = onHubEvent("error", () => {
      seenOnError = getState().todos[0].agents?.[0]?.title;
    });
    const beforeErr = storePerfStatsForTests();
    sock.push({
      type: "sessions_delta",
      machine_id: "m1",
      upsert: [makeSession("m1", "s1", { todo: { id: "t_imm", title: "t_imm" }, title: "Before error" })],
      remove: [],
    });
    expect(storePerfStatsForTests().linkRuns - beforeErr.linkRuns).toBe(0);
    sock.push({ type: "error", error: "transient" });
    expect(storePerfStatsForTests().linkRuns - beforeErr.linkRuns).toBe(1);
    expect(seenOnError).toBe("Before error");
    offErr();
    runFrame();

    // 2. hello frame flushes pending derived work immediately.
    const beforeHello = storePerfStatsForTests();
    sock.push({
      type: "sessions_delta",
      machine_id: "m1",
      upsert: [makeSession("m1", "s1", { todo: { id: "t_imm", title: "t_imm" }, title: "Before hello" })],
      remove: [],
    });
    expect(storePerfStatsForTests().linkRuns - beforeHello.linkRuns).toBe(0);
    sock.push({ type: "hello", server_version: "v1", event_stream: "s1", event_seq: 99, resumed: true, features: ["sessions_delta", "sessions_list", "sessions_lookup"] });
    expect(storePerfStatsForTests().linkRuns - beforeHello.linkRuns).toBe(1);
    expect(getState().todos[0].agents?.[0].title).toBe("Before hello");
    runFrame();

    // 3. Optimistic non-pushing update (upsertSession) stays synchronous and drains pending pushes.
    let notifies = 0;
    const offSub = subscribe(() => { notifies++; });
    sock.push({
      type: "sessions_delta",
      machine_id: "m1",
      upsert: [makeSession("m1", "s1", { todo: { id: "t_imm", title: "t_imm" }, title: "From WS" })],
      remove: [],
    });
    expect(notifies).toBe(0);
    upsertSession(makeSession("m1", "s2", { todo: { id: "t_imm", title: "t_imm" }, title: "Optimistic" }));
    expect(notifies).toBe(1);
    expect(getState().todos[0].agents?.map((a) => a.title)).toEqual(["From WS", "Optimistic"]);
    // Frame was already drained by the synchronous optimistic notify.
    runFrame();
    expect(notifies).toBe(1);

    // 4. flushPushes() flushes deferred work and notifies immediately.
    sock.push({
      type: "sessions_delta",
      machine_id: "m1",
      upsert: [makeSession("m1", "s1", { todo: { id: "t_imm", title: "t_imm" }, title: "Via flushPushes" })],
      remove: [],
    });
    flushPushes();
    expect(notifies).toBe(2);
    expect(getState().todos[0].agents?.find((a) => a.session_id === "s1")?.title).toBe("Via flushPushes");
    offSub();
  });

  it("coalesces seeViewed and holdNotedSeen during bursts while keeping getSeenVisit() and hidden-tab fallback exact", () => {
    const sock = online();
    sock.push({
      type: "sessions",
      machine_id: "m1",
      sessions: [
        makeSession("m1", "open", { state: "working", status: "working" }),
        makeSession("m1", "away", { state: "unread", status: "idle" }),
      ],
    });
    runFrame();
    noteShownUnseen({ "m1/away": "unread" });
    const closeView = viewSession("m1", "open");
    sock.sent = [];

    // 30-frame burst in one frame: both open chat finishing and away chat read elsewhere.
    const before = storePerfStatsForTests();
    for (let i = 1; i <= 30; i++) {
      sock.push({
        type: "sessions_delta",
        machine_id: "m1",
        upsert: [
          makeSession("m1", "open", { state: "unread", status: "idle", updated_at: `2026-12-29T00:00:${String(i).padStart(2, "0")}Z` }),
          makeSession("m1", "away", { state: "idle", status: "idle", last_text: `tick ${i}` }),
        ],
        remove: [],
      });
    }
    const mid = storePerfStatsForTests();
    expect(mid.seeViewedRuns - before.seeViewedRuns).toBe(0);
    expect(mid.notedRuns - before.notedRuns).toBe(0);

    // Calling getSeenVisit() mid-burst flushes derived seen/noted passes immediately (zero stale reads).
    const visit = getSeenVisit();
    expect(visit.open["m1/open"]).toBe("unread");
    expect(visit.seen["m1/away"]).toBe("unread");
    const afterVisit = storePerfStatsForTests();
    expect(afterVisit.seeViewedRuns - before.seeViewedRuns).toBe(1);
    expect(afterVisit.notedRuns - before.notedRuns).toBe(1);
    // Only a single seen command went over the socket for the 30-frame burst!
    expect(sock.sent.filter((m) => m.type === "seen")).toHaveLength(1);
    runFrame();
    closeView();

    // Hidden-tab 100ms fallback timer also flushes deferred derived work and notifies once.
    vi.useFakeTimers();
    const tHidden = narrowTodo("t_hidden");
    putTodo(tHidden, true);
    let notifies = 0;
    const offSub = subscribe(() => { notifies++; });
    const beforeHidden = storePerfStatsForTests();
    for (let i = 1; i <= 25; i++) {
      sock.push({
        type: "sessions_delta",
        machine_id: "m1",
        upsert: [makeSession("m1", "s_h", { todo: { id: "t_hidden", title: "t_hidden" }, title: `Hidden ${i}` })],
        remove: [],
      });
    }
    expect(notifies).toBe(0);
    expect(storePerfStatsForTests().linkRuns - beforeHidden.linkRuns).toBe(0);
    vi.advanceTimersByTime(110);
    expect(notifies).toBe(1);
    expect(storePerfStatsForTests().linkRuns - beforeHidden.linkRuns).toBe(1);
    expect(getState().todos.find((t) => t.id === "t_hidden")?.agents?.[0].title).toBe("Hidden 25");
    offSub();
  });

  it("handles a 100-frame multi-machine stress burst with 1 link pass and only changed machines rescanned", () => {
    const sock = online();
    const seedTodos = Array.from({ length: 20 }, (_, i) => narrowTodo(`t_${i}`));
    for (const todo of [...seedTodos].reverse()) putTodo(todo, true);

    // Seed 10 machines x 50 sessions = 500 sessions.
    for (let m = 0; m < 10; m++) {
      const mid = `m${m}`;
      const rows = Array.from({ length: 50 }, (_, s) =>
        makeSession(mid, `s${s}`, s < 2 ? { todo: { id: `t_${m * 2 + s}`, title: `t_${m * 2 + s}` }, title: `init-${m}-${s}` } : {}),
      );
      sock.push({ type: "sessions", machine_id: mid, sessions: rows });
    }
    runFrame();
    expectFullScanParity(seedTodos);

    let notifies = 0;
    const offSub = subscribe(() => { notifies++; });
    const before = storePerfStatsForTests();

    // Burst 100 frames touching only 2 of the 10 machines (m2 and m7).
    for (let i = 1; i <= 100; i++) {
      const mid = i % 2 === 0 ? "m2" : "m7";
      const todoIdx = mid === "m2" ? 4 : 14;
      sock.push({
        type: "sessions_delta",
        machine_id: mid,
        upsert: [
          makeSession(mid, "s0", {
            todo: { id: `t_${todoIdx}`, title: `t_${todoIdx}` },
            title: `burst-${mid}-${i}`,
            last_text: `chunk-${i}`,
          }),
        ],
        remove: [],
      });
    }

    expect(notifies).toBe(0);
    expect(storePerfStatsForTests().linkRuns - before.linkRuns).toBe(0);

    runFrame();
    const after = storePerfStatsForTests();
    expect(notifies).toBe(1);
    expect(after.linkRuns - before.linkRuns).toBe(1);
    // Only the 2 mutated machines (m2, m7) were re-indexed out of 10 machines + 3 other sources!
    expect(after.linkSliceScans - before.linkSliceScans).toBe(2);
    expectFullScanParity(seedTodos);
    expect(getState().todos.find((t) => t.id === "t_4")?.agents?.[0].title).toBe("burst-m2-100");
    expect(getState().todos.find((t) => t.id === "t_14")?.agents?.[0].title).toBe("burst-m7-99");
    offSub();
  });
});
