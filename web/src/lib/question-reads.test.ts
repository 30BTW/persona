// The hub-kept read marks of a chat's answers (#13021): loaded once, a mark shown at once and sent behind it, an older hub
// without them answered locally; and the summary published from the same marks.
import { afterEach, describe, expect, it, vi } from "vitest";

type Init = { method?: string; json?: { ids?: string[] } };
const hub = vi.hoisted(() => ({ calls: [] as { path: string; init?: Init }[], answer: (_path: string, _init?: Init): Promise<unknown> => Promise.resolve({}) }));
vi.mock("./api", async (orig) => {
  const real = await orig<typeof import("./api")>();
  return { ...real, api: (path: string, init?: Init) => { hub.calls.push({ path, init }); return hub.answer(path, init); } };
});

const { ApiError, setPairedToken } = await import("./api");
const { loadQuestionReads, markQuestionsRead, publishQuestionMarks, questionReadsOf, resetQuestionReads, summaryOf, QUESTION_READS_BATCH } = await import("./question-reads");
const { rowOpened } = await import("../views/chat/useQuestionMarks");

const flush = async () => { for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0)); };
const posts = () => hub.calls.filter((c) => c.init?.method === "POST");

afterEach(() => {
  resetQuestionReads();
  hub.calls = [];
});

describe("question reads", () => {
  it("loads the hub's marks once, with when marks began", async () => {
    hub.answer = () => Promise.resolve({ since: "2026-11-01T09:00:00Z", ids: ["u1"] });
    await loadQuestionReads("mac", "main");
    await loadQuestionReads("mac", "main");
    expect(hub.calls.map((c) => c.path)).toEqual(["/sessions/mac/main/question-reads"]);
    const r = questionReadsOf("mac", "main");
    expect([...r.ids]).toEqual(["u1"]);
    expect(r.since).toBe(Date.parse("2026-11-01T09:00:00Z"));
  });

  it("shows a mark at once and sends it; a refused send goes again with the next mark", async () => {
    hub.answer = (_p, init) => (init?.method === "POST" ? Promise.reject(new ApiError(503, "offline", {}, true)) : Promise.resolve({ ids: [] }));
    await loadQuestionReads("mac", "main");
    markQuestionsRead("mac", "main", ["u2"]);
    expect(questionReadsOf("mac", "main").ids.has("u2")).toBe(true);
    await flush();
    hub.answer = () => Promise.resolve({ ok: true });
    markQuestionsRead("mac", "main", ["u3"]);
    await flush();
    expect(posts().map((c) => c.init?.json?.ids)).toEqual([["u2"], ["u2", "u3"]]);
    markQuestionsRead("mac", "main", ["u3"]); // already read: nothing to send
    await flush();
    expect(posts()).toHaveLength(2);
  });

  it("marked before the first read: sent once the read is in", async () => {
    hub.answer = (_p, init) => Promise.resolve(init?.method === "POST" ? { ok: true } : { ids: [] });
    markQuestionsRead("mac", "main", ["u4"]);
    expect(posts()).toHaveLength(0);
    await loadQuestionReads("mac", "main");
    await flush();
    expect(posts().map((c) => c.init?.json?.ids)).toEqual([["u4"]]);
  });

  it("sends at most a batch per request", async () => {
    hub.answer = (_p, init) => Promise.resolve(init?.method === "POST" ? { ok: true } : { ids: [] });
    await loadQuestionReads("mac", "main");
    markQuestionsRead("mac", "main", Array.from({ length: QUESTION_READS_BATCH + 5 }, (_, i) => `u${i}`));
    await flush();
    expect(posts().map((c) => c.init?.json?.ids?.length)).toEqual([QUESTION_READS_BATCH, 5]);
  });

  it("an older hub without marks (404) keeps them in this page only", async () => {
    hub.answer = () => Promise.reject(new ApiError(404, "not found", {}, true));
    const before = Date.now();
    await loadQuestionReads("mac", "main");
    markQuestionsRead("mac", "main", ["u5"]);
    await flush();
    expect(posts()).toHaveLength(0);
    const r = questionReadsOf("mac", "main");
    expect(r.ids.has("u5")).toBe(true);
    expect(r.since).toBeGreaterThanOrEqual(before - 1000); // nothing older than this page shows unread
  });

  it("publishes the summary of the chat's marks and clears it", async () => {
    const { useQuestionSummary } = await import("./question-reads");
    expect(typeof useQuestionSummary).toBe("function");
    publishQuestionMarks("mac/main", new Map([
      ["seg:1", { state: "running", key: "u1" }],
      ["seg:2", { state: "unread", key: "u2" }],
      ["seg:3", { state: "read", key: "u3" }],
    ]));
    const { summaryOf } = await import("./question-reads");
    expect(summaryOf("mac/main")).toEqual({ working: 1, unread: 1, total: 3 });
    publishQuestionMarks("mac/main", undefined);
    expect(summaryOf("mac/main")).toEqual({ working: 0, unread: 0, total: 0 });
  });
});

describe("rowOpened", () => {
  const view = { top: 0, bottom: 800 };
  it("needs half of a short exchange on screen", () => {
    expect(rowOpened({ top: 700, bottom: 900 }, view)).toBe(true);
    expect(rowOpened({ top: 750, bottom: 950 }, view)).toBe(false);
    expect(rowOpened({ top: 900, bottom: 1000 }, view)).toBe(false);
  });
  it("needs half the view of an exchange taller than it", () => {
    expect(rowOpened({ top: 300, bottom: 3000 }, view)).toBe(true);
    expect(rowOpened({ top: 500, bottom: 3000 }, view)).toBe(false);
  });
});

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function lcg(seed: number) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s;
  };
}

describe("question-reads credential isolation and send serialization", () => {
  it("clears books and summaries on credential switch without window and drops stale in-flight loads/posts", async () => {
    expect(typeof window).toBe("undefined");
    setPairedToken("owner-a");
    resetQuestionReads();
    hub.calls = [];

    const loadA = deferred<{ since?: string; ids?: string[] }>();
    hub.answer = (_p, init) => (init?.method === "POST" ? Promise.resolve({ ok: true }) : loadA.promise);

    const loadPromise = loadQuestionReads("mac", "main");
    markQuestionsRead("mac", "main", ["a-unsent"]);
    publishQuestionMarks("mac/main", new Map([["seg:1", { state: "unread", key: "u1" }]]));
    expect(summaryOf("mac/main").unread).toBe(1);

    // Switch credentials before Owner A's GET settles.
    setPairedToken("owner-b");
    expect(questionReadsOf("mac", "main").ids.size).toBe(0);
    expect(summaryOf("mac/main")).toEqual({ working: 0, unread: 0, total: 0 });

    // Owner A's stale load lands: must NOT leak Owner A's ids or POST Owner A's unsent marks to Owner B.
    loadA.resolve({ since: "2026-11-01T09:00:00Z", ids: ["a-secret"] });
    await loadPromise;
    await flush();
    expect(questionReadsOf("mac", "main").ids.has("a-secret")).toBe(false);
    expect(posts()).toHaveLength(0);
  });

  it("serializes concurrent markQuestionsRead calls so in-flight ids are never sent twice", async () => {
    setPairedToken("owner-a");
    resetQuestionReads();
    hub.calls = [];

    const post1 = deferred<unknown>();
    const post2 = deferred<unknown>();
    let postCount = 0;
    hub.answer = (_p, init) => {
      if (init?.method !== "POST") return Promise.resolve({ ids: [] });
      postCount++;
      return postCount === 1 ? post1.promise : post2.promise;
    };

    await loadQuestionReads("mac", "main");
    markQuestionsRead("mac", "main", ["q1"]);
    // Second mark while POST #1 is still in flight must NOT fire a duplicate overlapping POST containing q1.
    markQuestionsRead("mac", "main", ["q2"]);
    expect(posts().map((c) => c.init?.json?.ids)).toEqual([["q1"]]);

    post1.resolve({ ok: true });
    await flush();
    expect(posts().map((c) => c.init?.json?.ids)).toEqual([["q1"], ["q2"]]);
    post2.resolve({ ok: true });
    await flush();
    expect(posts()).toHaveLength(2);
  });

  it("preserves owner isolation and single-flight POST serialization across 24 seeded interleavings", async () => {
    const owners = ["owner-a", "owner-b", "owner-c"];

    for (let seed = 1; seed <= 24; seed++) {
      const nextInt = lcg(seed);
      let currentOwner = owners[0];
      setPairedToken(currentOwner);
      resetQuestionReads();
      hub.calls = [];

      type PendingGet = { owner: string; gen: number; d: Deferred<{ ids: string[] }> };
      type PendingPost = { owner: string; gen: number; ids: string[]; d: Deferred<unknown> };
      const gets: PendingGet[] = [];
      const activePosts: PendingPost[] = [];
      let inFlightPostsForCurrentGen = 0;
      let modelGen = 0;
      const modelIds = new Set<string>();

      hub.answer = (_p, init) => {
        if (init?.method === "POST") {
          const d = deferred<unknown>();
          const ids = [...(init.json?.ids ?? [])];
          inFlightPostsForCurrentGen++;
          // Invariant: at most one POST in flight per chat in the active generation.
          expect(inFlightPostsForCurrentGen).toBeLessThanOrEqual(1);
          // Invariant: POSTed ids must belong exclusively to currentOwner.
          for (const id of ids) expect(id.startsWith(`${currentOwner}:`)).toBe(true);
          activePosts.push({ owner: currentOwner, gen: modelGen, ids, d });
          return d.promise;
        }
        const d = deferred<{ ids: string[] }>();
        gets.push({ owner: currentOwner, gen: modelGen, d });
        return d.promise;
      };

      for (let step = 0; step < 30; step++) {
        const op = nextInt() % 6;
        if (op === 0) {
          void loadQuestionReads("mac", "main");
        } else if (op === 1) {
          const id = `${currentOwner}:q${nextInt() % 5}`;
          markQuestionsRead("mac", "main", [id]);
          modelIds.add(id);
        } else if (op === 2 && gets.length > 0) {
          const req = gets.splice(nextInt() % gets.length, 1)[0];
          const remoteId = `${req.owner}:remote${step}`;
          req.d.resolve({ ids: [remoteId] });
          await flush();
          if (req.gen === modelGen && req.owner === currentOwner) modelIds.add(remoteId);
        } else if (op === 3 && activePosts.length > 0) {
          const req = activePosts.splice(nextInt() % activePosts.length, 1)[0];
          if (req.gen === modelGen) inFlightPostsForCurrentGen = Math.max(0, inFlightPostsForCurrentGen - 1);
          if ((nextInt() % 3) === 0) req.d.reject(new ApiError(503, "offline", {}, true));
          else req.d.resolve({ ok: true });
          await flush();
        } else {
          currentOwner = owners[(owners.indexOf(currentOwner) + 1 + (nextInt() % 2)) % owners.length];
          modelGen++;
          inFlightPostsForCurrentGen = 0;
          modelIds.clear();
          setPairedToken(currentOwner);
        }

        const gotIds = questionReadsOf("mac", "main").ids;
        for (const id of gotIds) {
          expect(id.startsWith(`${currentOwner}:`)).toBe(true);
        }
        expect([...gotIds].sort()).toEqual([...modelIds].sort());
      }

      while (gets.length > 0) gets.shift()!.d.resolve({ ids: ["late-drop"] });
      while (activePosts.length > 0) activePosts.shift()!.d.resolve({ ok: true });
      await flush();
      for (const id of questionReadsOf("mac", "main").ids) {
        expect(id.startsWith(`${currentOwner}:`)).toBe(true);
      }
    }
  });
});
