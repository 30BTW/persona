// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("./store", () => ({
  onHubEvent: () => () => {},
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
  droppedChanges,
  groupNext,
  reloadInbox,
  resetInboxForTests,
  unsentReplies,
  useInbox,
  type InboxItem,
} from "./inbox";
import {
  draftWithAgent,
  getInbox,
  handOffToMain,
  loadOlderDone,
  loadRoutedItem,
  refreshInbox,
  refreshInboxItem,
  setDone,
} from "./inbox-more";
import { toast } from "../ui/atoms";
import { createElement } from "react";
import { createRoot } from "react-dom/client";
import { act } from "react";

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
  signal?: AbortSignal | null;
}

let requests: RecordedRequest[] = [];

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  requests = [];
  vi.mocked(toast).mockReset();
  setToken("");
  resetInboxForTests();
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  localStorage.clear();
  sessionStorage.clear();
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

  it("drops an unaborted reloadInbox response when credentialOwner advances before settlement", async () => {
    setToken("synthetic-token-unaborted");
    const resp = deferred<Response>();
    stubFetch(() => resp.promise);

    const pending = reloadInbox();
    expect(requests).toHaveLength(1);
    expect(requests[0].signal?.aborted).toBe(false);

    // Advance credentialOwner() without triggering resetInboxState() abort (blocked credentialEpoch write).
    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new Error("quota exceeded");
      return realSetItem.call(this, k, v);
    });
    setPairedToken("synthetic-token-unaborted");
    setItemSpy.mockRestore();
    expect(requests[0].signal?.aborted).toBe(false);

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
});
