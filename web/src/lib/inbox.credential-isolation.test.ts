// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const hub = vi.hoisted(() => ({
  listeners: new Map<string, Set<(message: Record<string, unknown>) => void>>(),
}));

vi.mock("./store", () => ({
  getState: () => ({ features: [] }),
  syncConversationFeatures: () => {},
  syncCountsRoster: () => {},
  onHubEvent: (type: string, listener: (message: Record<string, unknown>) => void) => {
    let set = hub.listeners.get(type);
    if (!set) {
      set = new Set();
      hub.listeners.set(type, set);
    }
    set.add(listener);
    return () => {
      set?.delete(listener);
    };
  },
}));
vi.mock("../ui/atoms", () => ({
  toast: vi.fn(),
}));

import {
  credentialOwner,
  setPairedToken,
  setToken,
} from "./api";
import {
  BULK_BATCH,
  droppedChanges,
  groupNext,
  needInboxPage,
  reloadInbox,
  resetInboxForTests,
  unsentReplies,
  useInbox,
  useInboxRoster,
  type InboxItem,
} from "./inbox";
import {
  loadDoneDays,
  loadDoneGroup,
} from "./inbox-list";
import {
  draftWithAgent,
  getInbox,
  handOffToMain,
  loadOlderDone,
  loadRoutedItem,
  movingKey,
  refreshInbox,
  refreshInboxItem,
  setDone,
} from "./inbox-more";
import {
  moveToFolder,
  muteItem,
  retryFailedItems,
  saveInboxPolicy,
  sendReply,
  setAllDone,
  setDocStatus,
} from "./inbox-writes";
import { toast } from "../ui/atoms";
import { createElement, useLayoutEffect } from "react";
import { createRoot } from "react-dom/client";
import { act } from "react";

function emitHubEvent(type: string, message: Record<string, unknown> = {}) {
  for (const listener of [...(hub.listeners.get(type) ?? [])]) listener(message);
}

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function jsonResponse(body: unknown, init?: { status?: number; headers?: Record<string, string> }): Response {
  return new Response(JSON.stringify(body), {
    status: init?.status ?? 200,
    headers: { "Content-Type": "application/json", ...(init?.headers ?? {}) },
  });
}

function makeItem(id: string, patch: Partial<InboxItem> = {}): InboxItem {
  return {
    id,
    source: "lark",
    kind: "dm",
    account: "feishu",
    account_name: "Feishu",
    title: `Title ${id}`,
    preview: `Preview ${id}`,
    count: 1,
    updated_at: "2026-10-30T10:00:00Z",
    tier: "action",
    ...patch,
  };
}

interface RecordedRequest {
  url: string;
  method: string;
  ifNoneMatch: string | null;
  auth: string | null;
  body?: string | null;
  signal?: AbortSignal | null;
}

let requests: RecordedRequest[] = [];

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  requests = [];
  hub.listeners.clear();
  vi.mocked(toast).mockReset();
  setToken("");
  resetInboxForTests();
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  localStorage.clear();
  sessionStorage.clear();
  hub.listeners.clear();
  setToken("");
  resetInboxForTests();
});

function stubFetch(handler: (req: RecordedRequest, index: number) => Promise<Response> | Response) {
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const headers = new Headers(init?.headers);
      const req: RecordedRequest = {
        url: String(input),
        method: (init?.method ?? "GET").toUpperCase(),
        ifNoneMatch: headers.get("If-None-Match"),
        auth: headers.get("Authorization"),
        body: typeof init?.body === "string" ? init.body : null,
        signal: init?.signal,
      };
      requests.push(req);
      return Promise.resolve(handler(req, requests.length - 1));
    }),
  );
}

describe("inbox credential isolation", () => {
  it("clears list, cursors, ETag, unsent drafts, group cursors, and notifies UI subscribers immediately on account switch", async () => {
    const itemA = makeItem("acct-a-1");
    const itemB = makeItem("acct-b-1");

    setToken("synthetic-token-a");
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a" && req.url.includes("/inbox?")) {
        return jsonResponse(
          {
            items: [itemA],
            cursor: "cursor-a-1",
            triage: { state: "ok", waiting: 0 },
            stored_sources: { lark: true, mail: false },
          },
          { headers: { ETag: 'W/"etag-a"' } },
        );
      }
      if (req.auth === "Bearer synthetic-token-a" && req.url.includes("/inbox/done?")) {
        return jsonResponse({
          items: [makeItem("done-a-1", { done_at: "2026-10-29T10:00:00Z", done_by: "user" })],
          next: { before: "2026-10-29T10:00:00Z", before_id: "done-a-1" },
        });
      }
      if (req.auth === "Bearer synthetic-token-b" && req.url.includes("/inbox?")) {
        return jsonResponse(
          {
            items: [itemB],
            cursor: "cursor-b-1",
            triage: { state: "ok", waiting: 0 },
          },
          { headers: { ETag: 'W/"etag-b"' } },
        );
      }
      return jsonResponse({ items: [] });
    });

    const snapshots: string[][] = [];
    function Probe() {
      const ids = useInbox((s) => s.items.map((it) => it.id), false);
      snapshots.push(ids);
      return createElement("div", { "data-testid": "ids" }, ids.join(","));
    }

    const host = document.createElement("div");
    const root = createRoot(host);
    await act(async () => {
      root.render(createElement(Probe));
    });

    await act(async () => {
      await reloadInbox();
      await loadOlderDone([undefined]);
    });

    unsentReplies.set(itemA.id, "Account A secret draft");
    droppedChanges.set(itemA.id, ["row|field"]);
    groupNext.set("|2026-10", { before: "2026-10-28T00:00:00Z", before_id: "done-a-1" });

    expect(getInbox().items.map((it) => it.id)).toEqual(["acct-a-1"]);
    expect(getInbox().history.map((it) => it.id)).toEqual(["done-a-1"]);
    expect(host.textContent).toBe("acct-a-1");

    // Switch to Account B: Account A state must disappear immediately and notify React subscribers.
    await act(async () => {
      setToken("synthetic-token-b");
    });

    expect(getInbox().items).toEqual([]);
    expect(getInbox().history).toEqual([]);
    expect(getInbox().loaded).toBe(false);
    expect(getInbox().triage).toBeNull();
    expect(getInbox().storedSources).toBeNull();
    expect(unsentReplies.size).toBe(0);
    expect(droppedChanges.size).toBe(0);
    expect(groupNext.size).toBe(0);
    expect(host.textContent).toBe("");
    expect(snapshots[snapshots.length - 1]).toEqual([]);

    // Account B's first reload must start from a clean baseline without Account A's cursor or ETag.
    requests = [];
    await act(async () => {
      await reloadInbox();
    });

    expect(requests).toHaveLength(1);
    expect(requests[0].url).toContain("since=0");
    expect(requests[0].url).not.toContain("cursor-a-1");
    expect(requests[0].ifNoneMatch).toBe('W/"i1-"');
    expect(getInbox().items.map((it) => it.id)).toEqual(["acct-b-1"]);
    expect(host.textContent).toBe("acct-b-1");

    await act(async () => {
      root.unmount();
    });
  });

  it("clears state on sign-out, temporary view exit, and same-token re-pairing, without clearing on initial load or no-op updates", async () => {
    // 1. Fresh module import with pre-existing persisted token must NOT wipe state on first credentialOwner() call.
    vi.resetModules();
    localStorage.setItem("persona.token", "synthetic-existing-a");
    stubFetch(() => jsonResponse({ items: [makeItem("existing-a-1")], cursor: "cur-init" }, { headers: { ETag: 'W/"etag-init"' } }));

    const freshApi = await import("./api");
    const freshInbox = await import("./inbox");
    const freshMore = await import("./inbox-more");

    freshInbox.unsentReplies.set("existing-a-1", "keep-on-init");
    expect(freshApi.credentialOwner()).toBeTruthy();
    expect(freshInbox.unsentReplies.get("existing-a-1")).toBe("keep-on-init");

    await freshInbox.reloadInbox();
    expect(freshMore.getInbox().items.map((it) => it.id)).toEqual(["existing-a-1"]);

    // No-op setToken with the exact same token must NOT clear loaded state.
    freshApi.setToken("synthetic-existing-a");
    expect(freshMore.getInbox().items.map((it) => it.id)).toEqual(["existing-a-1"]);
    expect(freshInbox.unsentReplies.get("existing-a-1")).toBe("keep-on-init");

    // Same-token re-pairing (setPairedToken renews credentialEpoch) MUST clear state.
    freshApi.setPairedToken("synthetic-existing-a");
    expect(freshMore.getInbox().items).toEqual([]);
    expect(freshMore.getInbox().loaded).toBe(false);
    expect(freshInbox.unsentReplies.size).toBe(0);

    // Reload and sign out -> must clear; repeated sign-out stays idempotent.
    await freshInbox.reloadInbox();
    expect(freshMore.getInbox().items.map((it) => it.id)).toEqual(["existing-a-1"]);
    freshApi.setToken("");
    expect(freshMore.getInbox().items).toEqual([]);
    expect(freshMore.getInbox().loaded).toBe(false);
    freshApi.setToken("");
    expect(freshMore.getInbox().items).toEqual([]);

    // Temporary read-only view link -> load -> exit read-only view -> must clear.
    freshApi.setTemporaryViewToken("jv_synthetic-readonly-1");
    await freshInbox.reloadInbox();
    freshInbox.unsentReplies.set("existing-a-1", "readonly-note");
    expect(freshMore.getInbox().items.map((it) => it.id)).toEqual(["existing-a-1"]);

    freshApi.clearTemporaryViewToken();
    expect(freshMore.getInbox().items).toEqual([]);
    expect(freshMore.getInbox().loaded).toBe(false);
    expect(freshInbox.unsentReplies.size).toBe(0);

    // Clean up module state
    freshInbox.resetInboxForTests();
  });

  it("drops late reloadInbox success and error responses from Account A after switching to Account B", async () => {
    setToken("synthetic-token-a");
    const lateSuccess = deferred<Response>();
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a") return lateSuccess.promise;
      return jsonResponse({ items: [makeItem("acct-b-clean")], cursor: "cur-b" }, { headers: { ETag: 'W/"etag-b"' } });
    });

    const pA = reloadInbox();
    setToken("synthetic-token-b");

    // Simulate a late Account A response resolving despite abort signal (e.g. already parsed / non-abortable transport).
    lateSuccess.resolve(
      jsonResponse(
        { items: [makeItem("acct-a-leaked")], cursor: "cur-a-leaked", triage: { state: "ok", waiting: 2 } },
        { headers: { ETag: 'W/"etag-a-leaked"' } },
      ),
    );
    await pA;

    expect(getInbox().items).toEqual([]);
    expect(getInbox().loaded).toBe(false);
    expect(getInbox().triage).toBeNull();

    // Account B's subsequent reload must not inherit Account A's cursor or ETag.
    requests = [];
    await reloadInbox();
    expect(requests).toHaveLength(1);
    expect(requests[0].url).toContain("since=0");
    expect(requests[0].url).not.toContain("cur-a-leaked");
    expect(requests[0].ifNoneMatch).toBe('W/"i1-"');
    expect(getInbox().items.map((it) => it.id)).toEqual(["acct-b-clean"]);

    // Now test late error from Account B after switching to Account C: must not stamp error or loaded=true on C.
    const lateError = deferred<Response>();
    stubFetch(() => lateError.promise);
    const pB = reloadInbox();
    setToken("synthetic-token-c");
    lateError.reject(new Error("account-b-network-boom"));
    await pB;

    expect(getInbox().error).toBe("");
    expect(getInbox().loaded).toBe(false);
  });

  it("isolates reloadInbox inFlight across credential switches so Account B starts fresh and Account A finally cannot clobber B", async () => {
    setToken("synthetic-token-a");
    // Prime Account A with a cached ETag and cursor first.
    stubFetch(() =>
      jsonResponse(
        { items: [makeItem("acct-a-primed")], cursor: "cur-a-primed" },
        { headers: { ETag: 'W/"etag-a-primed"' } },
      ),
    );
    await reloadInbox();
    expect(getInbox().items.map((it) => it.id)).toEqual(["acct-a-primed"]);

    // Start an in-flight reload for Account A, then switch to Account B and immediately call reloadInbox().
    const respA = deferred<Response>();
    const respB = deferred<Response>();
    requests = [];
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a") return respA.promise;
      return respB.promise;
    });

    const pA = reloadInbox();
    expect(requests).toHaveLength(1);
    expect(requests[0].url).toContain("since=cur-a-primed");
    expect(requests[0].ifNoneMatch).toBe('W/"etag-a-primed"');

    setToken("synthetic-token-b");
    const pB = reloadInbox();
    expect(pB).not.toBe(pA);
    expect(requests).toHaveLength(2);
    expect(requests[1].auth).toBe("Bearer synthetic-token-b");
    expect(requests[1].url).toContain("since=0");
    expect(requests[1].url).not.toContain("cur-a-primed");
    expect(requests[1].ifNoneMatch).toBe('W/"i1-"');
    expect(getInbox().loading).toBe(true);

    // Account A settles while Account B is still in flight: A's finally must NOT clear B's loading or inFlight.
    respA.resolve(
      jsonResponse(
        { items: [makeItem("acct-a-stale")], cursor: "cur-a-stale" },
        { headers: { ETag: 'W/"etag-a-stale"' } },
      ),
    );
    await pA;

    expect(getInbox().loading).toBe(true);
    expect(getInbox().items).toEqual([]);
    // Coalescing within Account B still sees pB as inFlight (not wiped to null by pA's finally).
    const pBCoalesced = reloadInbox();
    expect(pBCoalesced).toBe(pB);
    expect(requests).toHaveLength(2);

    // Resolve Account B's first request (and its coalesced follow-up).
    respB.resolve(
      jsonResponse(
        { items: [makeItem("acct-b-fresh")], cursor: "cur-b-fresh" },
        { headers: { ETag: 'W/"etag-b-fresh"' } },
      ),
    );
    await pB;

    expect(getInbox().loading).toBe(false);
    expect(getInbox().items.map((it) => it.id)).toEqual(["acct-b-fresh"]);
  });

  it("isolates inFlight and cached ETag/cursor even when setPairedToken cannot persist credentialEpoch", async () => {
    setToken("synthetic-token-same");
    stubFetch(() =>
      jsonResponse(
        { items: [makeItem("pair-1-item")], cursor: "cur-pair-1" },
        { headers: { ETag: 'W/"etag-pair-1"' } },
      ),
    );
    await reloadInbox();

    const resp1 = deferred<Response>();
    const resp2 = deferred<Response>();
    let call = 0;
    requests = [];
    stubFetch(() => (++call === 1 ? resp1.promise : resp2.promise));

    const p1 = reloadInbox();
    expect(requests[0].url).toContain("since=cur-pair-1");

    // Simulate blocked credentialEpoch persistence during same-token setPairedToken:
    // credentialOwner() still advances via publishCredentialOwner(), even though epoch didn't persist.
    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new Error("quota exceeded");
      return realSetItem.call(this, k, v);
    });
    const prevOwner = credentialOwner();
    setPairedToken("synthetic-token-same");
    const nextOwner = credentialOwner();
    setItemSpy.mockRestore();
    expect(nextOwner).not.toBe(prevOwner);

    const p2 = reloadInbox();
    expect(p2).not.toBe(p1);
    expect(requests).toHaveLength(2);
    expect(requests[1].url).toContain("since=0");
    expect(requests[1].ifNoneMatch).toBe('W/"i1-"');

    resp1.resolve(
      jsonResponse(
        { items: [makeItem("pair-1-stale")], cursor: "cur-pair-1-stale" },
        { headers: { ETag: 'W/"etag-pair-1-stale"' } },
      ),
    );
    await p1;
    expect(getInbox().loading).toBe(true);
    expect(reloadInbox()).toBe(p2);

    resp2.resolve(
      jsonResponse(
        { items: [makeItem("pair-2-item")], cursor: "cur-pair-2" },
        { headers: { ETag: 'W/"etag-pair-2"' } },
      ),
    );
    await p2;
    expect(getInbox().items.map((it) => it.id)).toEqual(["pair-2-item"]);
    expect(getInbox().loading).toBe(false);
  });

  it("aborts and drops a late reloadInbox response when setPairedToken advances credentialOwner without persisting credentialEpoch", async () => {
    setToken("synthetic-token-unaborted");
    const resp = deferred<Response>();
    stubFetch(() => resp.promise);

    const pending = reloadInbox();
    expect(requests).toHaveLength(1);
    expect(requests[0].signal?.aborted).toBe(false);

    // Same-token setPairedToken with blocked credentialEpoch write still publishes a new owner and triggers reset/abort.
    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new Error("quota exceeded");
      return realSetItem.call(this, k, v);
    });
    setPairedToken("synthetic-token-unaborted");
    setItemSpy.mockRestore();
    expect(requests[0].signal?.aborted).toBe(true);

    // Even if a non-abortable transport still resolves, the stale response must be discarded.
    resp.resolve(
      jsonResponse(
        { items: [makeItem("stale-unaborted")], cursor: "cur-stale-unaborted" },
        { headers: { ETag: 'W/"etag-stale-unaborted"' } },
      ),
    );
    await pending;

    expect(getInbox().items).toEqual([]);
    expect(getInbox().loaded).toBe(false);
  });

  it("blocks late inbox-more refreshInbox success and error writebacks after credential switch", async () => {
    setToken("synthetic-token-a");
    const refreshA = deferred<Response>();
    const reloadB = deferred<Response>();
    stubFetch((req) => {
      if (req.url.includes("/inbox/refresh")) return refreshA.promise;
      return reloadB.promise;
    });

    const pRefreshA = refreshInbox();
    setToken("synthetic-token-b");
    const pReloadB = reloadInbox();
    expect(getInbox().loading).toBe(true);

    // Late Account A refresh resolves while Account B is loading.
    refreshA.resolve(
      jsonResponse({
        items: [makeItem("refresh-a-leaked")],
        triage: { state: "ok", waiting: 5 },
      }),
    );
    await pRefreshA;

    expect(getInbox().items).toEqual([]);
    expect(getInbox().triage).toBeNull();
    expect(getInbox().loaded).toBe(false);
    expect(getInbox().loading).toBe(true);

    reloadB.resolve(jsonResponse({ items: [makeItem("reload-b-ok")], cursor: "cur-b" }));
    await pReloadB;
    expect(getInbox().items.map((it) => it.id)).toEqual(["reload-b-ok"]);
    expect(getInbox().loading).toBe(false);

    // Late Account B refresh failure after switching to Account C must not toast or clobber loading.
    const refreshBFail = deferred<Response>();
    stubFetch(() => refreshBFail.promise);
    const pRefreshBFail = refreshInbox();
    setToken("synthetic-token-c");
    refreshBFail.reject(new Error("refresh-b-failed"));
    await pRefreshBFail;

    expect(toast).not.toHaveBeenCalled();
    expect(getInbox().items).toEqual([]);
  });

  it("blocks late inbox-more loadOlderDone history items, cursors, and 404 exhaustion after credential switch", async () => {
    // Part 1: late fulfilled history page from Account A must not pollute Account B's history or historyNext cursor.
    setToken("synthetic-token-a");
    const doneA = deferred<Response>();
    const doneB = deferred<Response>();
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a" && req.url.includes("/inbox/done?")) return doneA.promise;
      if (req.auth === "Bearer synthetic-token-b" && req.url.includes("/inbox/done?")) return doneB.promise;
      return jsonResponse({ items: [] });
    });

    const pDoneA = loadOlderDone([undefined]);
    setToken("synthetic-token-b");

    doneA.resolve(
      jsonResponse({
        items: [makeItem("done-a-leaked", { done_at: "2026-10-20T00:00:00Z", done_by: "user" })],
        next: { before: "2026-10-20T00:00:00Z", before_id: "done-a-leaked" },
      }),
    );
    await pDoneA;

    expect(getInbox().history).toEqual([]);
    expect(getInbox().historyLoading).toBe(false);

    requests = [];
    const pDoneB = loadOlderDone([undefined]);
    doneB.resolve(
      jsonResponse({
        items: [makeItem("done-b-1", { done_at: "2026-10-25T00:00:00Z", done_by: "user" })],
        next: { before: "2026-10-25T00:00:00Z", before_id: "done-b-1" },
      }),
    );
    await pDoneB;

    expect(requests).toHaveLength(1);
    expect(requests[0].url).not.toContain("before=");
    expect(requests[0].url).not.toContain("done-a-leaked");
    expect(getInbox().history.map((it) => it.id)).toEqual(["done-b-1"]);

    // Part 2: late 404 from Account B must not mark Account C's historyNext as exhausted (null).
    const doneB404 = deferred<Response>();
    const doneC = deferred<Response>();
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-b" && req.url.includes("/inbox/done?")) return doneB404.promise;
      if (req.auth === "Bearer synthetic-token-c" && req.url.includes("/inbox/done?")) return doneC.promise;
      return jsonResponse({ items: [] });
    });

    const pDoneB2 = loadOlderDone([undefined]);
    setToken("synthetic-token-c");
    doneB404.resolve(jsonResponse({ error: "not found" }, { status: 404 }));
    await pDoneB2;

    requests = [];
    const pDoneC = loadOlderDone([undefined]);
    doneC.resolve(
      jsonResponse({
        items: [makeItem("done-c-1", { done_at: "2026-10-26T00:00:00Z", done_by: "user" })],
      }),
    );
    await pDoneC;
    expect(requests).toHaveLength(1);
    expect(getInbox().history.map((it) => it.id)).toEqual(["done-c-1"]);
  });

  it("blocks late inbox-more loadRoutedItem writebacks and preserves Account B routing/dedupe entries", async () => {
    setToken("synthetic-token-a");
    const routeA = deferred<Response>();
    const routeB = deferred<Response>();
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a") return routeA.promise;
      return routeB.promise;
    });

    const pRouteA = loadRoutedItem("shared-id", undefined);
    setToken("synthetic-token-b");

    // Account B requests the exact same routed item id while Account A's read is still in flight.
    const pRouteB = loadRoutedItem("shared-id", undefined);
    expect(pRouteB).not.toBe(pRouteA);
    expect(getInbox().routing).toHaveLength(1);

    // Account A's late response arrives before Account B's.
    routeA.resolve(jsonResponse(makeItem("shared-id", { title: "Account A secret title" })));
    await pRouteA;

    expect(getInbox().history).toEqual([]);
    // Account B's routing indicator and in-flight dedupe promise must stay intact.
    expect(getInbox().routing).toHaveLength(1);
    expect(loadRoutedItem("shared-id", undefined)).toBe(pRouteB);

    routeB.resolve(jsonResponse(makeItem("shared-id", { title: "Account B real title" })));
    await pRouteB;

    expect(getInbox().routing).toEqual([]);
    expect(getInbox().history.map((it) => it.title)).toEqual(["Account B real title"]);

    // Also verify a late error from Account B does not delete Account C's routesAsked entry.
    const routeBFail = deferred<Response>();
    const routeC = deferred<Response>();
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-b") return routeBFail.promise;
      return routeC.promise;
    });
    const pRouteBFail = loadRoutedItem("shared-id-2", undefined);
    setToken("synthetic-token-c");
    const pRouteC = loadRoutedItem("shared-id-2", undefined);
    routeBFail.reject(new Error("route-b-failed"));
    await pRouteBFail;
    expect(loadRoutedItem("shared-id-2", undefined)).toBe(pRouteC);
    expect(getInbox().routing).toHaveLength(1);
    routeC.resolve(jsonResponse(makeItem("shared-id-2", { title: "Account C title" })));
    await pRouteC;
    expect(getInbox().history.map((it) => it.title)).toEqual(["Account C title"]);
  });

  it("blocks late inbox-more item mutations (refreshInboxItem, setDone, handOffToMain, draftWithAgent) after credential switch", async () => {
    const shared = makeItem("item-1", { title: "Account A original" });
    const sharedB = makeItem("item-1", { title: "Account B original" });

    setToken("synthetic-token-a");
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a" && req.url.includes("/inbox?")) {
        return jsonResponse({ items: [shared] });
      }
      if (req.auth === "Bearer synthetic-token-b" && req.url.includes("/inbox?")) {
        return jsonResponse({ items: [sharedB] });
      }
      return jsonResponse({});
    });
    await reloadInbox();

    const dRefreshItem = deferred<Response>();
    const dDone = deferred<Response>();
    const dHandoff = deferred<Response>();
    const dDraft = deferred<Response>();
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a" && req.url.endsWith("/inbox/item-1")) return dRefreshItem.promise;
      if (req.auth === "Bearer synthetic-token-a" && req.url.endsWith("/inbox/item-1/done")) return dDone.promise;
      if (req.auth === "Bearer synthetic-token-a" && req.url.endsWith("/inbox/item-1/handoff")) return dHandoff.promise;
      if (req.auth === "Bearer synthetic-token-a" && req.url.endsWith("/inbox/item-1/draft-agent")) return dDraft.promise;
      return jsonResponse({ items: [sharedB] });
    });

    const pRefreshItem = refreshInboxItem(shared);
    const pDone = setDone(shared, true);
    const pHandoff = handOffToMain(shared, "handoff text", "cid-1");
    const pDraft = draftWithAgent(shared, { instruction: "draft it" });

    setToken("synthetic-token-b");
    await reloadInbox();
    expect(getInbox().items[0].title).toBe("Account B original");
    expect(getInbox().items[0].done_at).toBeUndefined();

    dRefreshItem.resolve(jsonResponse(makeItem("item-1", { title: "Account A refreshed" })));
    dDone.resolve(jsonResponse(makeItem("item-1", { title: "Account A done", done_at: "2026-10-30T11:00:00Z", done_by: "user" })));
    dHandoff.resolve(jsonResponse({ session: { machine_id: "m1", session_id: "s1" }, item: makeItem("item-1", { title: "Account A handoff" }) }));
    dDraft.resolve(jsonResponse({ session: { machine_id: "m1", session_id: "s2" }, item: makeItem("item-1", { title: "Account A draft" }) }));

    await Promise.all([pRefreshItem, pDone, pHandoff, pDraft]);

    expect(getInbox().items).toHaveLength(1);
    expect(getInbox().items[0].title).toBe("Account B original");
    expect(getInbox().items[0].done_at).toBeUndefined();
    expect(toast).not.toHaveBeenCalled();
  });

  it("blocks late loadDoneDays and loadDoneGroup responses from overwriting Account B day counts, cursors, history, and group state", async () => {
    const range = {
      start: Date.parse("2026-10-01T00:00:00Z"),
      end: Date.parse("2026-11-01T00:00:00Z"),
    };

    // Part 1: loadDoneDays
    setToken("synthetic-token-a");
    const daysA = deferred<Response>();
    const daysB = deferred<Response>();
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a" && req.url.includes("/inbox/done/days")) return daysA.promise;
      if (req.auth === "Bearer synthetic-token-b" && req.url.includes("/inbox/done/days")) return daysB.promise;
      return jsonResponse({ days: [] });
    });

    const pDaysA = loadDoneDays([undefined]);
    setToken("synthetic-token-b");
    const pDaysB = loadDoneDays([undefined]);
    daysB.resolve(jsonResponse({ days: [{ day: "2026-10-30", count: 3 }] }));
    await pDaysB;
    expect(getInbox().doneDays[""]).toEqual({ "2026-10-30": 3 });

    // Late Account A 404 (null) or day counts must not overwrite Account B's day counts or return fallback managers.
    daysA.resolve(jsonResponse({ error: "not found" }, { status: 404 }));
    const staleWithout = await pDaysA;
    expect(staleWithout).toEqual([]);
    expect(getInbox().doneDays[""]).toEqual({ "2026-10-30": 3 });

    // Part 2: loadDoneGroup success while Account B is loading the same group key
    setToken("synthetic-token-a");
    const groupA = deferred<Response>();
    const groupB = deferred<Response>();
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a" && req.url.includes("/inbox/done?")) return groupA.promise;
      if (req.auth === "Bearer synthetic-token-b" && req.url.includes("/inbox/done?")) return groupB.promise;
      return jsonResponse({ items: [] });
    });

    const pGroupA = loadDoneGroup(undefined, "2026-10", range);
    setToken("synthetic-token-b");
    const pGroupB = loadDoneGroup(undefined, "2026-10", range);
    expect(getInbox().groupLoading).toEqual(["|2026-10"]);

    groupA.resolve(
      jsonResponse({
        items: [makeItem("done-a-group", { done_at: "2026-10-20T00:00:00Z", done_by: "user" })],
        next: { before: "2026-10-20T00:00:00Z", before_id: "done-a-group" },
      }),
    );
    await pGroupA;

    expect(getInbox().history).toEqual([]);
    expect(groupNext.get("|2026-10")).toBeUndefined();
    expect(getInbox().groupLoading).toEqual(["|2026-10"]);
    expect(getInbox().groupComplete).toEqual([]);

    groupB.resolve(
      jsonResponse({
        items: [makeItem("done-b-group", { done_at: "2026-10-25T00:00:00Z", done_by: "user" })],
      }),
    );
    await pGroupB;

    expect(getInbox().history.map((it) => it.id)).toEqual(["done-b-group"]);
    expect(getInbox().groupLoading).toEqual([]);
    expect(getInbox().groupComplete).toEqual(["|2026-10"]);

    // Part 3: late loadDoneGroup error from Account B after switching to Account C must not stamp historyError or clear C's groupLoading
    const groupBFail = deferred<Response>();
    const groupC = deferred<Response>();
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-b" && req.url.includes("/inbox/done?")) return groupBFail.promise;
      if (req.auth === "Bearer synthetic-token-c" && req.url.includes("/inbox/done?")) return groupC.promise;
      return jsonResponse({ items: [] });
    });

    const pGroupBFail = loadDoneGroup(undefined, "2026-09", range);
    setToken("synthetic-token-c");
    const pGroupC = loadDoneGroup(undefined, "2026-09", range);
    groupBFail.reject(new Error("done-group-b-failed"));
    await pGroupBFail;

    expect(getInbox().historyError).toEqual({});
    expect(getInbox().groupLoading).toEqual(["|2026-09"]);

    groupC.resolve(jsonResponse({ items: [] }));
    await pGroupC;
    expect(getInbox().groupLoading).toEqual([]);
  });

  it("blocks late inbox-writes success writebacks (sendReply, setDocStatus, moveToFolder, muteItem, saveInboxPolicy, retryFailedItems) and preserves Account B sending/moving keys", async () => {
    const docStatusA = { field: "f1", name: "Status", value: "Todo", options: [{ name: "Todo" }, { name: "Done" }] };
    const docRowA = { ref: "row-1", title: "Spec", status: [docStatusA] };
    const docStatusB = { field: "f1", name: "Status", value: "Review", options: [{ name: "Review" }, { name: "Shipped" }] };
    const docRowB = { ref: "row-1", title: "Spec B", status: [docStatusB] };
    const muteOpt = { tag: "chat", value: "chat-1", name: "Chat 1" };

    const itemsA = [
      makeItem("reply-1", { title: "A reply" }),
      makeItem("doc-1", { title: "A doc", kind: "doc", doc: { url: "https://example.com/a", type: "base", notice: "mention", rows: [docRowA] } }),
      makeItem("folder-1", { title: "A folder", folder: "a-old" }),
      makeItem("mute-1", { title: "A mute", mutes: [muteOpt] }),
      makeItem("policy-1", { title: "A policy", tier: "action", mutes: [muteOpt] }),
    ];
    const itemsB = [
      makeItem("reply-1", { title: "B reply" }),
      makeItem("doc-1", { title: "B doc", kind: "doc", doc: { url: "https://example.com/b", type: "base", notice: "mention", rows: [docRowB] } }),
      makeItem("folder-1", { title: "B folder", folder: "b-keep" }),
      makeItem("mute-1", { title: "B mute", mutes: [muteOpt] }),
      makeItem("policy-1", { title: "B policy", tier: "action", mutes: [muteOpt] }),
    ];

    setToken("synthetic-token-a");
    stubFetch(() => jsonResponse({ items: itemsA }));
    await reloadInbox();

    const dReplyA = deferred<Response>();
    const dDocA = deferred<Response>();
    const dFolderA = deferred<Response>();
    const dMuteA = deferred<Response>();
    const dPolicyA = deferred<Response>();
    const dRetryA = deferred<Response>();
    const dReplyB = deferred<Response>();
    const dDocB = deferred<Response>();

    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a") {
        if (req.url.endsWith("/inbox/reply-1/reply")) return dReplyA.promise;
        if (req.url.endsWith("/inbox/doc-1/doc/status")) return dDocA.promise;
        if (req.url.endsWith("/inbox/folder-1/folder")) return dFolderA.promise;
        if (req.url.endsWith("/inbox/mutes")) return dMuteA.promise;
        if (req.url.endsWith("/inbox/policies")) return dPolicyA.promise;
        if (req.url.endsWith("/inbox/bulk")) return dRetryA.promise;
      }
      if (req.auth === "Bearer synthetic-token-b") {
        if (req.url.includes("/inbox?")) return jsonResponse({ items: itemsB });
        if (req.url.endsWith("/inbox/reply-1/reply")) return dReplyB.promise;
        if (req.url.endsWith("/inbox/doc-1/doc/status")) return dDocB.promise;
      }
      return jsonResponse({});
    });

    const pReplyA = sendReply(itemsA[0], "A reply text");
    const pDocA = setDocStatus(itemsA[1], docRowA, docStatusA, "Done");
    const pFolderA = moveToFolder(itemsA[2], "a-new");
    const pMuteA = muteItem(itemsA[3], muteOpt);
    const pPolicyA = saveInboxPolicy({ item: itemsA[4], option: muteOpt, source: "lark" }, "noise", "");
    const pRetryA = retryFailedItems([itemsA[0]]);

    // Switch to Account B and start B's own sendReply and setDocStatus for the same item keys.
    setToken("synthetic-token-b");
    await reloadInbox();
    const pReplyB = sendReply(itemsB[0], "B reply text");
    const pDocB = setDocStatus(itemsB[1], docRowB, docStatusB, "Shipped");
    const bMovingKey = movingKey(itemsB[1], docRowB, docStatusB);
    expect(getInbox().sending).toEqual(["reply-1"]);
    expect(getInbox().moving).toEqual([bMovingKey]);
    requests = [];

    // Resolve all stale Account A mutations.
    dReplyA.resolve(jsonResponse(makeItem("reply-1", { title: "A reply leaked" })));
    dDocA.resolve(jsonResponse(makeItem("doc-1", { title: "A doc leaked", kind: "doc", doc: { url: "https://example.com/a", type: "base", notice: "mention", rows: [{ ref: "row-1", title: "Spec", status: [{ ...docStatusA, value: "Done" }] }] } })));
    dFolderA.resolve(jsonResponse(makeItem("folder-1", { title: "A folder leaked", folder: "a-new" })));
    dMuteA.resolve(jsonResponse({ ok: true }));
    dPolicyA.resolve(jsonResponse({ policy: { id: "pol-a", source: "lark", ...muteOpt, tier: "noise" } }));
    dRetryA.resolve(jsonResponse({ changed: [itemsA[0]], unchanged: [], skipped: [] }));

    await Promise.all([pReplyA, pDocA, pFolderA, pMuteA, pPolicyA, pRetryA]);

    expect(getInbox().sending).toEqual(["reply-1"]);
    expect(getInbox().moving).toEqual([bMovingKey]);
    expect(getInbox().items.find((it) => it.id === "reply-1")?.title).toBe("B reply");
    expect(getInbox().items.find((it) => it.id === "doc-1")?.title).toBe("B doc");
    expect(getInbox().items.find((it) => it.id === "folder-1")?.folder).toBe("b-keep");
    expect(getInbox().items.find((it) => it.id === "folder-1")?.title).toBe("B folder");
    expect(getInbox().items.find((it) => it.id === "mute-1")?.done_at).toBeUndefined();
    expect(getInbox().items.find((it) => it.id === "policy-1")?.tier).toBe("action");
    expect(toast).not.toHaveBeenCalled();
    // Stale retryFailedItems must not trigger a reloadInbox for Account B.
    expect(requests.filter((r) => r.url.includes("/inbox?"))).toHaveLength(0);

    // Finish Account B's own operations cleanly.
    dReplyB.resolve(jsonResponse(makeItem("reply-1", { title: "B reply sent", done_at: "2026-10-30T12:00:00Z", done_by: "replied" })));
    dDocB.resolve(jsonResponse(makeItem("doc-1", { title: "B doc shipped", kind: "doc", doc: { url: "https://example.com/b", type: "base", notice: "mention", rows: [{ ref: "row-1", title: "Spec B", status: [{ ...docStatusB, value: "Shipped" }] }] } })));
    await Promise.all([pReplyB, pDocB]);
    expect(getInbox().sending).toEqual([]);
    expect(getInbox().moving).toEqual([]);
  });

  it("blocks late inbox-writes failure rollbacks and draft restoration (sendReply, setDocStatus, moveToFolder, muteItem, saveInboxPolicy, retryFailedItems)", async () => {
    const docStatusA = { field: "f1", name: "Status", value: "Todo", options: [{ name: "Todo" }, { name: "Done" }] };
    const docRowA = { ref: "row-1", title: "Spec", status: [docStatusA] };
    const docStatusB = { field: "f1", name: "Status", value: "Done", options: [{ name: "Todo" }, { name: "Done" }] };
    const docRowB = { ref: "row-1", title: "Spec B", status: [docStatusB] };
    const muteOpt = { tag: "chat", value: "chat-1", name: "Chat 1" };

    const itemsA = [
      makeItem("reply-1", { title: "A reply" }),
      makeItem("doc-1", { title: "A doc", kind: "doc", doc: { url: "https://example.com/a", type: "base", notice: "mention", rows: [docRowA] } }),
      makeItem("folder-1", { title: "A folder", folder: "a-before" }),
      makeItem("mute-1", { title: "A mute", mutes: [muteOpt], done_at: null, done_by: null, reason: "a-reason" }),
      makeItem("policy-1", { title: "A policy", tier: "fyi", mutes: [muteOpt] }),
    ];
    const itemsB = [
      makeItem("reply-1", { title: "B reply", done_at: "2026-10-30T11:00:00Z", done_by: "user" }),
      makeItem("doc-1", { title: "B doc", kind: "doc", doc: { url: "https://example.com/b", type: "base", notice: "mention", rows: [docRowB] } }),
      makeItem("folder-1", { title: "B folder", folder: "b-folder", folder_by: "user" }),
      makeItem("mute-1", { title: "B mute", mutes: [muteOpt], done_at: "2026-10-30T11:30:00Z", done_by: "user", reason: "b-reason" }),
      makeItem("policy-1", { title: "B policy", tier: "action", mutes: [muteOpt] }),
    ];

    setToken("synthetic-token-a");
    stubFetch(() => jsonResponse({ items: itemsA }));
    await reloadInbox();

    unsentReplies.set("reply-1", "Account A secret draft");
    droppedChanges.set("reply-1", ["row-1|f1"]);

    const dReplyA = deferred<Response>();
    const dDocA = deferred<Response>();
    const dFolderA = deferred<Response>();
    const dMuteA = deferred<Response>();
    const dPolicyA = deferred<Response>();
    const dRetryA = deferred<Response>();
    const dReplyB = deferred<Response>();
    const dDocB = deferred<Response>();
    const onReplyErrorA = vi.fn();

    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a") {
        if (req.url.endsWith("/inbox/reply-1/reply")) return dReplyA.promise;
        if (req.url.endsWith("/inbox/doc-1/doc/status")) return dDocA.promise;
        if (req.url.endsWith("/inbox/folder-1/folder")) return dFolderA.promise;
        if (req.url.endsWith("/inbox/mutes")) return dMuteA.promise;
        if (req.url.endsWith("/inbox/policies")) return dPolicyA.promise;
        if (req.url.endsWith("/inbox/bulk")) return dRetryA.promise;
      }
      if (req.auth === "Bearer synthetic-token-b") {
        if (req.url.includes("/inbox?")) return jsonResponse({ items: itemsB });
        if (req.url.endsWith("/inbox/reply-1/reply")) return dReplyB.promise;
        if (req.url.endsWith("/inbox/doc-1/doc/status")) return dDocB.promise;
      }
      return jsonResponse({});
    });

    const pReplyA = sendReply(itemsA[0], "Account A secret draft", [], undefined, undefined, onReplyErrorA);
    const pDocA = setDocStatus(itemsA[1], docRowA, docStatusA, "Done");
    const pFolderA = moveToFolder(itemsA[2], "a-target");
    const pMuteA = muteItem(itemsA[3], muteOpt);
    const pPolicyA = saveInboxPolicy({ item: itemsA[4], option: muteOpt, source: "lark" }, "noise", "");
    const pRetryA = retryFailedItems([itemsA[0]]);

    setToken("synthetic-token-b");
    await reloadInbox();

    const pReplyB = sendReply(itemsB[0], "B reply");
    const pDocB = setDocStatus(itemsB[1], docRowB, docStatusB, "Todo");
    const bMovingKey = movingKey(itemsB[1], docRowB, docStatusB);

    // Reject all stale Account A requests.
    dReplyA.reject(new Error("a-reply-boom"));
    dDocA.reject(new Error("a-doc-boom"));
    dFolderA.reject(new Error("a-folder-boom"));
    dMuteA.reject(new Error("a-mute-boom"));
    dPolicyA.reject(new Error("a-policy-boom"));
    dRetryA.reject(new Error("a-retry-boom"));

    await Promise.all([pReplyA, pDocA, pFolderA, pMuteA, pPolicyA, pRetryA]);

    // Account A's failures must not restore A's drafts/dropped changes, roll back B's rows, clear B's sending/moving, or toast.
    expect(unsentReplies.size).toBe(0);
    expect(droppedChanges.size).toBe(0);
    expect(onReplyErrorA).not.toHaveBeenCalled();
    expect(getInbox().sending).toEqual(["reply-1"]);
    expect(getInbox().moving).toEqual([bMovingKey]);
    expect(getInbox().items.find((it) => it.id === "doc-1")?.doc?.rows?.[0]?.status?.[0]?.value).toBe("Todo");
    expect(getInbox().items.find((it) => it.id === "folder-1")?.folder).toBe("b-folder");
    expect(getInbox().items.find((it) => it.id === "mute-1")?.done_at).toBe("2026-10-30T11:30:00Z");
    expect(getInbox().items.find((it) => it.id === "mute-1")?.reason).toBe("b-reason");
    expect(getInbox().items.find((it) => it.id === "policy-1")?.title).toBe("B policy");
    expect(getInbox().items.find((it) => it.id === "policy-1")?.tier).toBe("action");
    expect(toast).not.toHaveBeenCalled();

    dReplyB.resolve(jsonResponse(itemsB[0]));
    dDocB.resolve(jsonResponse(itemsB[1]));
    await Promise.all([pReplyB, pDocB]);
  });

  it("restarts mounted full inbox read, hub push watch, and useInboxRoster after cross-tab in-place token replacement without remounting", async () => {
    setToken("synthetic-token-a");
    let bReads = 0;
    const inflightA = deferred<Response>();
    let firstA = true;
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-a" && req.url.includes("/inbox?")) {
        if (firstA) {
          firstA = false;
          // Abort-aware fetch matching real browser fetch behavior.
          return new Promise<Response>((resolve, reject) => {
            if (req.signal?.aborted) {
              reject(new DOMException("aborted", "AbortError"));
              return;
            }
            req.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
            void inflightA.promise.then(resolve, reject);
          });
        }
        return jsonResponse({ items: [makeItem("acct-a-1")], cursor: "cur-a-1" });
      }
      if (req.auth === "Bearer synthetic-token-b" && req.url.includes("/inbox?")) {
        bReads++;
        return jsonResponse({
          items: [makeItem(`acct-b-${bReads}`)],
          cursor: `cur-b-${bReads}`,
        });
      }
      return jsonResponse({ items: [] });
    });

    function MountedInboxPage() {
      useLayoutEffect(() => {
        needInboxPage();
      }, []);
      const ids = useInbox((s) => s.items.map((it) => it.id));
      return createElement("div", { "data-testid": "mounted-inbox" }, ids.join(","));
    }

    const host = document.createElement("div");
    const root = createRoot(host);
    await act(async () => {
      root.render(createElement(MountedInboxPage));
    });

    // Initial Account A read is still in flight; replace token in localStorage from another tab.
    expect(requests.some((r) => r.auth === "Bearer synthetic-token-a")).toBe(true);
    requests = [];
    await act(async () => {
      localStorage.setItem("persona.token", "synthetic-token-b");
      window.dispatchEvent(new StorageEvent("storage", {
        key: "persona.token",
        oldValue: "synthetic-token-a",
        newValue: "synthetic-token-b",
      }));
    });
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    // Mounted Inbox must automatically restart a FULL inbox read (no folded=omit) for Account B without remounting.
    const bReq = requests.find((r) => r.auth === "Bearer synthetic-token-b" && r.url.includes("/inbox?"));
    expect(bReq).toBeDefined();
    expect(bReq?.url).toContain("since=0");
    expect(bReq?.url).not.toContain("folded=omit");
    expect(host.textContent).toBe("acct-b-1");

    // Hub inbox push must still be wired after the reset and update Account B's list.
    await act(async () => {
      emitHubEvent("inbox");
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(bReads).toBeGreaterThanOrEqual(2);
    expect(host.textContent).toBe(`acct-b-${bReads}`);

    await act(async () => {
      root.unmount();
    });

    // Also verify useInboxRoster restarts reads on credential change even when roster itself stays null.
    resetInboxForTests();
    requests = [];
    setToken("synthetic-token-c");
    stubFetch((req) => {
      if (req.auth === "Bearer synthetic-token-c") return jsonResponse({ items: [makeItem("roster-c")] });
      if (req.auth === "Bearer synthetic-token-d") return jsonResponse({ items: [makeItem("roster-d")] });
      return jsonResponse({ items: [] });
    });

    function MountedRosterConsumer() {
      useInboxRoster("default", "badge");
      const ids = useInbox((s) => s.items.map((it) => it.id), false);
      return createElement("div", null, ids.join(","));
    }

    const rosterRoot = createRoot(host);
    await act(async () => {
      rosterRoot.render(createElement(MountedRosterConsumer));
    });
    expect(host.textContent).toBe("roster-c");

    requests = [];
    await act(async () => {
      setToken("synthetic-token-d");
    });
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(requests.some((r) => r.auth === "Bearer synthetic-token-d" && r.url.includes("/inbox?"))).toBe(true);
    expect(host.textContent).toBe("roster-d");

    await act(async () => {
      rosterRoot.unmount();
    });
  });

  it("resets rows, drafts, routesAsked, pendingHandoffs, and Done cursors when setPairedToken cannot persist credentialEpoch", async () => {
    const itemA = makeItem("same-tok-1");
    setToken("synthetic-token-same-fallback");

    const routeA = deferred<Response>();
    const routeB = deferred<Response>();
    const handoffA = deferred<Response>();
    const handoffB = deferred<Response>();
    let routeCalls = 0;
    let handoffCalls = 0;
    let doneCalls = 0;

    stubFetch((req) => {
      if (req.url.includes("/inbox?")) return jsonResponse({ items: [itemA], cursor: "cur-a" });
      if (req.url.includes("/inbox/done?")) {
        doneCalls++;
        return jsonResponse({
          items: [makeItem(`done-${doneCalls}`, { done_at: "2026-10-20T00:00:00Z", done_by: "user" })],
          next: { before: "2026-10-20T00:00:00Z", before_id: `done-${doneCalls}` },
        });
      }
      if (req.url.endsWith("/inbox/same-tok-1/handoff")) return ++handoffCalls === 1 ? handoffA.promise : handoffB.promise;
      if (req.url.endsWith("/inbox/shared-route")) return ++routeCalls === 1 ? routeA.promise : routeB.promise;
      return jsonResponse({});
    });

    await reloadInbox();
    await loadOlderDone([undefined]);
    unsentReplies.set(itemA.id, "Account A fallback draft");
    droppedChanges.set(itemA.id, ["r|f"]);
    groupNext.set("|2026-10", { before: "2026-10-19T00:00:00Z", before_id: "done-1" });
    const pRouteA = loadRoutedItem("shared-route", undefined);
    const pHandoffA = handOffToMain(itemA, "hand off", "cid-same");

    // Block credentialEpoch persistence so setPairedToken uses the publishCredentialOwner() fallback.
    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new Error("quota exceeded");
      return realSetItem.call(this, k, v);
    });
    setPairedToken("synthetic-token-same-fallback");
    setItemSpy.mockRestore();

    // All A state must be reset immediately even though token & epoch did not change in storage.
    expect(getInbox().items).toEqual([]);
    expect(getInbox().history).toEqual([]);
    expect(getInbox().loaded).toBe(false);
    expect(unsentReplies.size).toBe(0);
    expect(droppedChanges.size).toBe(0);
    expect(groupNext.size).toBe(0);

    // Same-key routed read and handoff must NOT reuse A's pending promises.
    const pRouteB = loadRoutedItem("shared-route", undefined);
    const pHandoffB = handOffToMain(itemA, "hand off", "cid-same");
    expect(pRouteB).not.toBe(pRouteA);
    expect(pHandoffB).not.toBe(pHandoffA);

    // Done history must start from a clean cursor (no before= carried over from A).
    requests = [];
    await loadOlderDone([undefined]);
    expect(requests.some((r) => r.url.includes("/inbox/done?") && !r.url.includes("before="))).toBe(true);

    routeA.resolve(jsonResponse(makeItem("shared-route", { title: "A route" })));
    handoffA.resolve(jsonResponse({ session: { machine_id: "m1", session_id: "a" } }));
    routeB.resolve(jsonResponse(makeItem("shared-route", { title: "B route" })));
    handoffB.resolve(jsonResponse({ session: { machine_id: "m1", session_id: "b" } }));
    await Promise.all([pRouteA, pRouteB, pHandoffA, pHandoffB]);
  });

  it("resolves awaiting deferred reloadInbox and retryFailedItems when resetInboxState cancels a deferred read", async () => {
    vi.resetModules();
    const freshGate = await import("./first-screen-gate");
    const freshApi = await import("./api");
    const freshInbox = await import("./inbox");
    const freshWrites = await import("./inbox-writes");

    freshApi.setToken("synthetic-token-a");
    stubFetch((req) => {
      if (req.url.endsWith("/inbox/bulk")) return jsonResponse({ changed: [makeItem("r-1")], unchanged: [], skipped: [] });
      return jsonResponse({ items: [makeItem("r-1")] });
    });

    // Put the first-screen gate into pending state so start() schedules a deferredRead.
    freshGate.openFirstScreenGateForRoute({ name: "persona" });
    expect(freshGate.isMainFirstScreenPending()).toBe(true);

    function DeferredStarter() {
      freshInbox.useInbox((s) => s.items, true);
      return createElement("div");
    }

    const host = document.createElement("div");
    const root = createRoot(host);
    await act(async () => {
      root.render(createElement(DeferredStarter));
    });

    let reloadSettled = false;
    let retrySettled = false;
    const pReload = freshInbox.reloadInbox().then(() => { reloadSettled = true; });
    const pRetry = freshWrites.retryFailedItems([makeItem("r-1")]).then(() => { retrySettled = true; });

    await Promise.resolve();
    await Promise.resolve();
    expect(reloadSettled).toBe(false);
    expect(retrySettled).toBe(false);

    // Unmount before switching token so the reset cancels deferredRead cleanly without immediately scheduling another.
    await act(async () => {
      root.unmount();
    });

    // Switch credentials: resetInboxState() cancels deferredRead and MUST resolve all awaiting callers promptly.
    freshApi.setToken("synthetic-token-b");

    const settled = await Promise.race([
      Promise.all([pReload, pRetry]).then(() => true),
      new Promise<boolean>((resolve) => setTimeout(() => resolve(false), 150)),
    ]);

    expect(settled).toBe(true);
    expect(reloadSettled).toBe(true);
    expect(retrySettled).toBe(true);

    freshGate.openFirstScreenGate();
    freshInbox.resetInboxForTests();
  });

  it("aborts before POST /inbox/done fallback when credentials switch while /inbox/bulk returns 404 or 405", async () => {
    for (const { status, action, initialDone, paired } of [
      { status: 404, action: "done" as const, initialDone: false, paired: false },
      { status: 405, action: "reopen" as const, initialDone: true, paired: false },
      { status: 404, action: "dismiss" as const, initialDone: false, paired: true },
    ]) {
      resetInboxForTests();
      requests = [];
      vi.mocked(toast).mockReset();

      const itemA = makeItem("shared-bulk-id", {
        title: "Account A item",
        version: "v1",
        ...(initialDone ? { done_at: "2026-10-29T10:00:00Z", done_by: "user" } : {}),
      });
      const itemB = makeItem("shared-bulk-id", {
        title: "Account B item",
        version: "v1",
        ...(initialDone ? { done_at: "2026-10-29T11:00:00Z", done_by: "user" } : {}),
      });

      setToken("synthetic-token-a");
      stubFetch(() => jsonResponse({ items: [itemA] }));
      await reloadInbox();

      const bulkA = deferred<Response>();
      requests = [];
      stubFetch((req) => {
        if (req.url.endsWith("/inbox/bulk") && req.method === "POST") return bulkA.promise;
        if (req.url.includes("/inbox?")) return jsonResponse({ items: [itemB] });
        if (req.url.endsWith("/inbox/done") && req.method === "POST") {
          return jsonResponse({ changed: [itemB], unchanged: [], skipped: [] });
        }
        return jsonResponse({});
      });

      const pending = setAllDone([itemA], action);
      expect(requests.filter((r) => r.url.endsWith("/inbox/bulk") && r.method === "POST")).toHaveLength(1);

      if (paired) {
        setPairedToken("synthetic-token-a");
      } else {
        setToken("synthetic-token-b");
      }
      await reloadInbox();
      expect(getInbox().items).toHaveLength(1);
      expect(getInbox().items[0].title).toBe("Account B item");

      bulkA.resolve(jsonResponse({ error: "unsupported" }, { status }));
      await pending;

      // Fallback POST /inbox/done must never be sent after the credential owner changed.
      expect(requests.filter((r) => r.url.endsWith("/inbox/done") && r.method === "POST")).toHaveLength(0);
      expect(getInbox().items).toHaveLength(1);
      expect(getInbox().items[0].title).toBe("Account B item");
      expect(Boolean(getInbox().items[0].done_at)).toBe(initialDone);
      expect(toast).not.toHaveBeenCalled();
    }
  });

  it("still falls back from /inbox/bulk 404 and 405 to POST /inbox/done when the credential owner is unchanged", async () => {
    const openItem = makeItem("legacy-done-1", { version: "v2" });
    const doneItem = makeItem("legacy-reopen-1", {
      version: "v3",
      done_at: "2026-10-29T10:00:00Z",
      done_by: "user",
    });

    setToken("synthetic-token-legacy");
    stubFetch(() => jsonResponse({ items: [openItem, doneItem] }));
    await reloadInbox();

    // 404 on done -> falls back to POST /inbox/done with done: true.
    requests = [];
    stubFetch((req) => {
      if (req.url.endsWith("/inbox/bulk") && req.method === "POST") {
        return jsonResponse({ error: "not found" }, { status: 404 });
      }
      if (req.url.endsWith("/inbox/done") && req.method === "POST") {
        return jsonResponse({
          changed: [{ ...openItem, done_at: "2026-10-30T12:00:00Z", done_by: "user" }],
          unchanged: [],
          skipped: [],
        });
      }
      return jsonResponse({});
    });

    await setAllDone([openItem], "done");
    const doneFallbacks = requests.filter((r) => r.url.endsWith("/inbox/done") && r.method === "POST");
    expect(doneFallbacks).toHaveLength(1);
    expect(doneFallbacks[0].auth).toBe("Bearer synthetic-token-legacy");
    expect(JSON.parse(doneFallbacks[0].body ?? "{}")).toEqual({
      done: true,
      items: [{ id: "legacy-done-1", version: "v2" }],
    });
    expect(getInbox().items.find((it) => it.id === "legacy-done-1")?.done_at).toBe("2026-10-30T12:00:00Z");

    // 405 on reopen -> falls back to POST /inbox/done with done: false.
    requests = [];
    stubFetch((req) => {
      if (req.url.endsWith("/inbox/bulk") && req.method === "POST") {
        return jsonResponse({ error: "method not allowed" }, { status: 405 });
      }
      if (req.url.endsWith("/inbox/done") && req.method === "POST") {
        return jsonResponse({
          changed: [{ ...doneItem, done_at: null, done_by: null }],
          unchanged: [],
          skipped: [],
        });
      }
      return jsonResponse({});
    });

    await setAllDone([doneItem], "reopen");
    const reopenFallbacks = requests.filter((r) => r.url.endsWith("/inbox/done") && r.method === "POST");
    expect(reopenFallbacks).toHaveLength(1);
    expect(reopenFallbacks[0].auth).toBe("Bearer synthetic-token-legacy");
    expect(JSON.parse(reopenFallbacks[0].body ?? "{}")).toEqual({
      done: false,
      items: [{ id: "legacy-reopen-1", version: "v3" }],
    });
    expect(getInbox().items.find((it) => it.id === "legacy-reopen-1")?.done_at).toBeNull();
  });

  it("stops multi-batch bulk fallback immediately when credentials switch mid-batch or mid-fallback", async () => {
    const manyItems = Array.from({ length: BULK_BATCH + 1 }, (_, i) => makeItem(`batch-item-${i}`, { version: "v1" }));
    const accountBItem = makeItem("batch-item-0", { title: "Account B untouched", version: "v1" });

    // Case 1: switch happens while batch 1 /inbox/bulk is in flight (405) -> 0 /inbox/done calls and 0 batch 2 calls.
    setToken("synthetic-token-a");
    stubFetch(() => jsonResponse({ items: manyItems }));
    await reloadInbox();

    const batch1Bulk = deferred<Response>();
    requests = [];
    stubFetch((req) => {
      if (req.url.endsWith("/inbox/bulk") && req.method === "POST") return batch1Bulk.promise;
      if (req.url.includes("/inbox?")) return jsonResponse({ items: [accountBItem] });
      return jsonResponse({ changed: [], unchanged: [], skipped: [] });
    });

    const pCase1 = setAllDone(manyItems, "done");
    expect(requests.filter((r) => r.url.endsWith("/inbox/bulk") && r.method === "POST")).toHaveLength(1);

    setToken("synthetic-token-b");
    await reloadInbox();
    batch1Bulk.resolve(jsonResponse({ error: "method not allowed" }, { status: 405 }));
    await pCase1;

    expect(requests.filter((r) => r.url.endsWith("/inbox/bulk") && r.method === "POST")).toHaveLength(1);
    expect(requests.filter((r) => r.url.endsWith("/inbox/done") && r.method === "POST")).toHaveLength(0);
    expect(getInbox().items).toHaveLength(1);
    expect(getInbox().items[0].title).toBe("Account B untouched");
    expect(getInbox().items[0].done_at).toBeUndefined();
    expect(toast).not.toHaveBeenCalled();

    // Case 2: batch 1 enters /inbox/done under Account A, then credentials switch while /inbox/done is in flight -> batch 2 must never start.
    resetInboxForTests();
    vi.mocked(toast).mockReset();
    setToken("synthetic-token-a");
    stubFetch(() => jsonResponse({ items: manyItems }));
    await reloadInbox();

    const batch1Fallback = deferred<Response>();
    requests = [];
    stubFetch((req) => {
      if (req.url.endsWith("/inbox/bulk") && req.method === "POST") {
        return jsonResponse({ error: "not found" }, { status: 404 });
      }
      if (req.url.endsWith("/inbox/done") && req.method === "POST") {
        return batch1Fallback.promise;
      }
      if (req.url.includes("/inbox?")) return jsonResponse({ items: [accountBItem] });
      return jsonResponse({ changed: [], unchanged: [], skipped: [] });
    });

    const pCase2 = setAllDone(manyItems, "done");
    await vi.waitFor(() => {
      expect(requests.filter((r) => r.url.endsWith("/inbox/done") && r.method === "POST")).toHaveLength(1);
    });
    expect(requests.filter((r) => r.url.endsWith("/inbox/done") && r.method === "POST")[0].auth).toBe("Bearer synthetic-token-a");

    setToken("synthetic-token-b");
    await reloadInbox();
    batch1Fallback.resolve(jsonResponse({ changed: manyItems.slice(0, BULK_BATCH), unchanged: [], skipped: [] }));
    await pCase2;

    // Only batch 1 ran under Account A; batch 2 must not fire /inbox/bulk or /inbox/done under Account B.
    expect(requests.filter((r) => r.url.endsWith("/inbox/bulk") && r.method === "POST")).toHaveLength(1);
    expect(requests.filter((r) => r.url.endsWith("/inbox/done") && r.method === "POST")).toHaveLength(1);
    expect(getInbox().items).toHaveLength(1);
    expect(getInbox().items[0].title).toBe("Account B untouched");
    expect(getInbox().items[0].done_at).toBeUndefined();
    expect(toast).not.toHaveBeenCalled();
  });
});
