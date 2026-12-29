// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, setPairedToken, setToken } from "../../../lib/api";
import { CREDENTIAL_EPOCH_KEY } from "../../../lib/credential-epoch";
import {
  meetingBookingID,
  meetingEventID,
  meetingProviderID,
  type MeetingBooking,
  type MeetingJoin,
  type MeetingOccurrence,
} from "../../../lib/meetings-wire";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";

const apiMock = vi.hoisted(() => vi.fn());

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: apiMock,
}));

const {
  askCalendarGrant,
  book,
  bookKey,
  cancelBooking,
  cancelJoin,
  grantKey,
  joinNow,
  meetingsState,
  pollJoin,
  readBookings,
  readMore,
  readUpcoming,
  resetMeetingsForTest,
  skipBooking,
  storeKeptJoin,
} = await import("./meeting-join");

interface Deferred<T = unknown> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T = unknown>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const ev = (id: string, provider = "feishu"): MeetingOccurrence =>
  ({
    provider,
    event_id: id,
    title: id,
    start: "2030-03-10T10:00:00.000Z",
    end: "2030-03-10T11:00:00.000Z",
  }) as MeetingOccurrence;

const booking = (id: string, eventId = "ev-1"): MeetingBooking =>
  ({
    id,
    provider: "feishu",
    title: id,
    repeat: "once",
    next: { event_id: eventId, start: "2030-03-10T10:00:00.000Z", end: "2030-03-10T11:00:00.000Z" },
  }) as unknown as MeetingBooking;

beforeEach(() => {
  localStorage.clear();
  apiMock.mockReset();
  setToken("tok-initial");
  resetMeetingsForTest();
});

describe("meeting-join credential-owner isolation and busy-lock fencing", () => {
  it("resets module state and persisted waiting join on credential switch and drops stale owner reads", async () => {
    setToken("tok-owner-a");
    resetMeetingsForTest();

    const upA = deferred<unknown>();
    const bookA = deferred<unknown>();
    apiMock.mockImplementation((path: string, init?: { method?: string }) => {
      if (path.startsWith("/meetings/upcoming")) return upA.promise;
      if (path === "/meetings/bookings" && !init?.method) return bookA.promise;
      if (path === "/meetings/join" && init?.method === "POST") {
        return Promise.resolve({ state: "waiting", join_id: "join-a", provider: "feishu", message: "Waiting" });
      }
      return Promise.resolve({});
    });

    const pUpA = readUpcoming();
    const pBookA = readBookings();
    await joinNow({ input: "111 222 333" }, "Owner A Standup", "feishu");
    expect(meetingsState().join?.joinId).toBe("join-a");
    expect(localStorage.getItem("persona.meetings.join")).toContain("join-a");

    // Switch credentials to Owner B while Owner A's reads are still in flight.
    setToken("tok-owner-b");
    expect(meetingsState().join).toBeNull();
    expect(meetingsState().upcoming).toEqual({ state: "loading" });
    expect(meetingsState().bookings).toBeNull();
    expect(localStorage.getItem("persona.meetings.join")).toBeNull();

    // Owner A's stale responses settle after the switch: must NOT pollute Owner B.
    upA.resolve({
      providers: [{ provider: "feishu", calendar: "ready" }],
      events: [ev("owner-a-secret")],
      until: "2030-03-24T00:00:00Z",
    });
    bookA.resolve({ bookings: [booking("bk-a")] });
    await Promise.all([pUpA, pBookA]);

    expect(meetingsState().upcoming).toEqual({ state: "loading" });
    expect(meetingsState().bookings).toBeNull();
    expect(meetingsState().off).toBe(false);
  });

  it("prevents a stale once() write from releasing the next credential owner's busy lock", async () => {
    setToken("tok-owner-a");
    resetMeetingsForTest();

    const grantA = deferred<{ link: string }>();
    const grantB = deferred<{ link: string }>();
    let calls = 0;
    apiMock.mockImplementation((path: string) => {
      if (path === "/meetings/calendar-grant") {
        calls += 1;
        return calls === 1 ? grantA.promise : grantB.promise;
      }
      return Promise.resolve({});
    });

    const pGrantA = askCalendarGrant("zoom");
    expect(meetingsState().busy[grantKey("zoom")]).toBe(true);

    // Credential switch clears Owner A's busy map and lets Owner B start its own grant request.
    setToken("tok-owner-b");
    expect(meetingsState().busy[grantKey("zoom")]).toBeUndefined();

    const pGrantB = askCalendarGrant("zoom");
    expect(meetingsState().busy[grantKey("zoom")]).toBe(true);

    // Owner A's stale grant resolves: must NOT clear Owner B's busy lock or patch Owner B's state.
    grantA.resolve({ link: "https://example.com/stale-a" });
    await pGrantA;
    expect(meetingsState().busy[grantKey("zoom")]).toBe(true);

    // Duplicate click under Owner B must still be suppressed while grantB is in flight.
    expect(await askCalendarGrant("zoom")).toBeNull();
    expect(calls).toBe(2);

    grantB.resolve({ link: "https://example.com/fresh-b" });
    expect(await pGrantB).toBe("https://example.com/fresh-b");
    expect(meetingsState().busy[grantKey("zoom")]).toBeUndefined();
  });

  it("ignores stale askCalendarGrant manual-grant and unavailable responses after a credential switch", async () => {
    setToken("tok-grant-a");
    resetMeetingsForTest();

    const grantA = deferred<unknown>();
    apiMock.mockImplementation((path: string) => {
      if (path === "/meetings/calendar-grant") return grantA.promise;
      if (path.startsWith("/meetings/upcoming")) {
        return Promise.resolve({
          providers: [{ provider: "zoom", calendar: "needs_grant" }],
          events: [],
          until: "2030-03-24T00:00:00Z",
        });
      }
      return Promise.resolve({});
    });

    await readUpcoming();
    const pGrantA = askCalendarGrant("zoom");

    // Switch to Owner B and load Owner B's upcoming providers.
    setToken("tok-grant-b");
    await readUpcoming();

    // Owner A's grant fails with calendar_grant_unavailable: must NOT mark Owner B's zoom provider unavailable.
    grantA.reject(new ApiError(400, "Unavailable", { code: "calendar_grant_unavailable", error: "unavailable" }));
    expect(await pGrantA).toBeNull();

    const up = meetingsState().upcoming;
    expect(up.state).toBe("ready");
    if (up.state === "ready") {
      expect(up.providers).toEqual([{ provider: "zoom", calendar: "needs_grant" }]);
    }
  });

  it("hides the section and clears the join when cancelJoin receives meetings_off or forbidden", async () => {
    apiMock.mockImplementation((path: string, init?: { method?: string }) => {
      if (path === "/meetings/join" && init?.method === "POST") {
        return Promise.resolve({ state: "waiting", join_id: "join-off", provider: "feishu", message: "Waiting" });
      }
      if (path === "/meetings/joins/join-off" && init?.method === "DELETE") {
        return Promise.reject(new ApiError(403, "Forbidden", { code: "forbidden", error: "Device forbidden" }));
      }
      if (path.startsWith("/meetings/upcoming")) {
        return Promise.resolve({ providers: [], events: [], until: "2030-03-24T00:00:00Z" });
      }
      if (path === "/meetings/bookings") {
        return Promise.resolve({ bookings: [] });
      }
      return Promise.resolve({});
    });

    await joinNow({ input: "555 666" }, "Policy Check", "feishu");
    expect(meetingsState().join?.phase).toBe("waiting");

    const ok = await cancelJoin();
    expect(ok).toBe(false);
    expect(meetingsState().off).toBe(true);
    expect(meetingsState().join).toBeNull();
  });

  it("ignores stale book, cancelBooking, skipBooking, and pollJoin settlements after a credential switch", async () => {
    setToken("tok-a");
    resetMeetingsForTest();

    const bookDef = deferred<MeetingBooking>();
    const cancelDef = deferred<{ bookings: MeetingBooking[] }>();
    const skipDef = deferred<MeetingBooking>();
    const pollDef = deferred<MeetingJoin>();

    apiMock.mockImplementation((path: string, init?: { method?: string }) => {
      if (path === "/meetings/bookings" && init?.method === "POST") return bookDef.promise;
      if (path.startsWith("/meetings/bookings/bk-1?") && init?.method === "DELETE") return cancelDef.promise;
      if (path === "/meetings/bookings/bk-2/skip" && init?.method === "POST") return skipDef.promise;
      if (path === "/meetings/join" && init?.method === "POST") {
        return Promise.resolve({ state: "waiting", join_id: "j-a", provider: "feishu", message: "" });
      }
      if (path === "/meetings/joins/j-a" && !init?.method) return pollDef.promise;
      if (path.startsWith("/meetings/upcoming")) return Promise.resolve({ providers: [], events: [], until: "2030-03-24T00:00:00Z" });
      if (path === "/meetings/bookings" && !init?.method) return Promise.resolve({ bookings: [booking("bk-1"), booking("bk-2")] });
      return Promise.resolve({});
    });

    await readBookings();
    await joinNow({ input: "999 888" }, "A Join", "feishu");

    const pBook = book(
      { provider: meetingProviderID("feishu"), event_id: meetingEventID("ev-a") },
      bookKey({ provider: meetingProviderID("feishu"), event_id: meetingEventID("ev-a") }),
    );
    const pCancel = cancelBooking(meetingBookingID("bk-1"), "once");
    const pSkip = skipBooking(meetingBookingID("bk-2"), meetingEventID("ev-2"));
    const pPoll = pollJoin();

    setToken("tok-b");
    const callsAfterSwitch = apiMock.mock.calls.length;

    // Resolve/reject Owner A's in-flight operations with errors and payloads that would mutate state if unfenced.
    bookDef.reject(new ApiError(403, "Off", { code: "meetings_off", error: "off" }));
    cancelDef.resolve({ bookings: [booking("stale-a")] });
    skipDef.reject(new ApiError(403, "Forbidden", { code: "forbidden", error: "forbidden" }));
    pollDef.resolve({ state: "joined", join_id: "j-a", provider: "feishu", message: "" } as MeetingJoin);
    await Promise.all([pBook, pCancel, pSkip, pPoll]);

    // Owner B must remain clean with zero follow-up fetches triggered by Owner A's stale settlements.
    expect(meetingsState().off).toBe(false);
    expect(meetingsState().bookings).toBeNull();
    expect(meetingsState().join).toBeNull();
    expect(meetingsState().busy).toEqual({});
    expect(apiMock.mock.calls.length).toBe(callsAfterSwitch);
  });

  it("preserves a persisted waiting join on initial owner publication in a fresh module realm without storing raw credentials", async () => {
    localStorage.clear();
    setToken("tok-fresh-reload");
    storeKeptJoin({
      request: { input: "123 456" },
      title: "Reloaded Standup",
      provider: "feishu",
      join_id: "join-restored-1",
    });
    const rawStored = localStorage.getItem("persona.meetings.join");
    expect(rawStored).toContain("join-restored-1");
    expect(rawStored).not.toContain("tok-fresh-reload");

    vi.resetModules();
    vi.doUnmock("../../../lib/api");

    const fetchMock = vi.fn(async (_input?: RequestInfo | URL) =>
      Response.json({
        state: "waiting",
        join_id: "join-restored-1",
        provider: "feishu",
        message: "Still waiting",
      }),
    );
    vi.stubGlobal("fetch", fetchMock);
    try {
      // Import meeting-join first so it is the realm's initial credentialOwner() consumer.
      const freshMod = await import("./meeting-join");
      const freshApi = await import("../../../lib/api");

      expect(freshApi.credentialOwner()).toBe("credential-1");
      expect(freshMod.meetingsState().join?.joinId).toBe("join-restored-1");
      expect(localStorage.getItem("persona.meetings.join")).toContain("join-restored-1");

      await freshMod.pollJoin();
      expect(fetchMock).toHaveBeenCalledOnce();
      expect(String(fetchMock.mock.calls[0]?.[0])).toContain("/meetings/joins/join-restored-1");
      expect(freshMod.meetingsState().join?.joinId).toBe("join-restored-1");
      expect(freshMod.meetingsState().join?.phase).toBe("waiting");
      expect(localStorage.getItem("persona.meetings.join")).toContain("join-restored-1");

      // A genuine subsequent credential switch still clears the restored join and storage.
      freshApi.setToken("tok-fresh-next");
      expect(freshMod.meetingsState().join).toBeNull();
      expect(localStorage.getItem("persona.meetings.join")).toBeNull();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("refuses to restore a prior account's or unscoped waiting join when lazy-loaded after sign-out, switch, or re-pair", async () => {
    // 1. Account A persists a waiting join, then signs out and Account B signs in before the module loads.
    localStorage.clear();
    setToken("tok-lazy-account-a");
    storeKeptJoin({
      request: { input: "555 0100" },
      title: "Account A Confidential Review",
      provider: "feishu",
      join_id: "join-secret-a",
    });
    expect(localStorage.getItem("persona.meetings.join")).toContain("join-secret-a");

    vi.resetModules();
    vi.doUnmock("../../../lib/api");
    const fetchMock = vi.fn(async () => Response.json({ state: "waiting", join_id: "join-secret-a", provider: "feishu" }));
    vi.stubGlobal("fetch", fetchMock);
    try {
      const freshApi = await import("../../../lib/api");
      freshApi.setToken("");
      freshApi.setPairedToken("tok-lazy-account-b");

      // Lazy-load meeting-join AFTER sign-out and sign-in as Account B.
      const freshMod = await import("./meeting-join");
      expect(freshMod.meetingsState().join).toBeNull();
      expect(localStorage.getItem("persona.meetings.join")).toBeNull();
      await freshMod.pollJoin();
      expect(fetchMock).not.toHaveBeenCalled();

      // 2. Account B saves a waiting join, then re-pairs with the same token (new credentialEpoch) while unloaded.
      freshMod.storeKeptJoin({
        request: { input: "555 0200" },
        title: "Account B Earlier Session",
        provider: "feishu",
        join_id: "join-secret-b",
      });
      expect(localStorage.getItem("persona.meetings.join")).toContain("join-secret-b");

      vi.resetModules();
      vi.doUnmock("../../../lib/api");
      const freshApi2 = await import("../../../lib/api");
      freshApi2.setPairedToken("tok-lazy-account-b");
      const freshMod2 = await import("./meeting-join");
      expect(freshMod2.meetingsState().join).toBeNull();
      expect(localStorage.getItem("persona.meetings.join")).toBeNull();
      await freshMod2.pollJoin();
      expect(fetchMock).not.toHaveBeenCalled();

      // 3. Unscoped legacy record without an owner binding fails closed on load.
      localStorage.setItem(
        "persona.meetings.join",
        JSON.stringify({
          request: { input: "555 0300" },
          title: "Unscoped Legacy Join",
          provider: "feishu",
          join_id: "join-legacy",
        }),
      );
      vi.resetModules();
      vi.doUnmock("../../../lib/api");
      const freshMod3 = await import("./meeting-join");
      expect(freshMod3.meetingsState().join).toBeNull();
      expect(localStorage.getItem("persona.meetings.join")).toBeNull();
      await freshMod3.pollJoin();
      expect(fetchMock).not.toHaveBeenCalled();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("preserves and hydrates an incoming owner's waiting join persisted by another tab during a cross-tab switch", async () => {
    setToken("tok-cross-a");
    resetMeetingsForTest();

    apiMock.mockImplementation((path: string, init?: { method?: string }) => {
      if (path === "/meetings/join" && init?.method === "POST") {
        return Promise.resolve({ state: "waiting", join_id: "join-cross-a", provider: "feishu", message: "Waiting" });
      }
      return Promise.resolve({});
    });

    await joinNow({ input: "100 200" }, "Owner A Join", "feishu");
    expect(meetingsState().join?.joinId).toBe("join-cross-a");

    // Simulate another tab switching to Owner B and persisting Owner B's waiting join before this tab processes storage.
    localStorage.setItem("persona.token", "tok-cross-b");
    storeKeptJoin({
      request: { input: "300 400" },
      title: "Owner B Tab Join",
      provider: "feishu",
      join_id: "join-cross-b",
    });

    // A stale Cancel click from Owner A's card before the storage event must switch to Owner B without cancelling join-cross-b.
    const callsBeforeCancel = apiMock.mock.calls.length;
    expect(await cancelJoin()).toBe(true);
    expect(apiMock.mock.calls.length).toBe(callsBeforeCancel);
    expect(meetingsState().join?.joinId).toBe("join-cross-b");
    expect(meetingsState().join?.title).toBe("Owner B Tab Join");
    expect(localStorage.getItem("persona.meetings.join")).toContain("join-cross-b");

    // Subsequent storage event for the same already-observed token preserves Owner B's waiting join.
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "tok-cross-b", storageArea: localStorage }));
    expect(meetingsState().join?.joinId).toBe("join-cross-b");
    expect(meetingsState().join?.title).toBe("Owner B Tab Join");
    expect(localStorage.getItem("persona.meetings.join")).toContain("join-cross-b");
  });

  it("resets waiting join and busy locks on forced same-token setPairedToken() when epoch storage is blocked", async () => {
    setToken("tok-same-owner");
    resetMeetingsForTest();

    const grantA = deferred<{ link: string }>();
    const grantB = deferred<{ link: string }>();
    const bookA = deferred<MeetingBooking>();
    const bookB = deferred<MeetingBooking>();
    const cancelA = deferred<{ bookings: MeetingBooking[] }>();
    const cancelB = deferred<{ bookings: MeetingBooking[] }>();
    const skipA = deferred<MeetingBooking>();
    const skipB = deferred<MeetingBooking>();
    let grantCalls = 0;
    let bookCalls = 0;
    let cancelCalls = 0;
    let skipCalls = 0;

    apiMock.mockImplementation((path: string, init?: { method?: string }) => {
      if (path === "/meetings/join" && init?.method === "POST") {
        return Promise.resolve({ state: "waiting", join_id: "join-same-1", provider: "feishu", message: "Waiting" });
      }
      if (path === "/meetings/calendar-grant") {
        grantCalls += 1;
        return grantCalls === 1 ? grantA.promise : grantB.promise;
      }
      if (path === "/meetings/bookings" && init?.method === "POST") {
        bookCalls += 1;
        return bookCalls === 1 ? bookA.promise : bookB.promise;
      }
      if (path.startsWith("/meetings/bookings/bk-1?") && init?.method === "DELETE") {
        cancelCalls += 1;
        return cancelCalls === 1 ? cancelA.promise : cancelB.promise;
      }
      if (path === "/meetings/bookings/bk-2/skip" && init?.method === "POST") {
        skipCalls += 1;
        return skipCalls === 1 ? skipA.promise : skipB.promise;
      }
      if (path.startsWith("/meetings/upcoming")) {
        return Promise.resolve({ providers: [], events: [], until: "2030-03-24T00:00:00Z" });
      }
      if (path === "/meetings/bookings" && !init?.method) {
        return Promise.resolve({ bookings: [booking("bk-1"), booking("bk-2")] });
      }
      return Promise.resolve({});
    });

    await joinNow({ input: "111 222 333" }, "Same-Token Standup", "feishu");
    const feishuProvider = meetingProviderID("feishu");
    const sameEvent = meetingEventID("ev-same");
    const evKey = bookKey({ provider: feishuProvider, event_id: sameEvent });
    const pGrantA = askCalendarGrant("zoom");
    const pBookA = book({ provider: feishuProvider, event_id: sameEvent }, evKey);
    const pCancelA = cancelBooking(meetingBookingID("bk-1"), "once");
    const pSkipA = skipBooking(meetingBookingID("bk-2"), meetingEventID("ev-2"));

    expect(meetingsState().join?.joinId).toBe("join-same-1");
    expect(meetingsState().busy).toEqual({
      [grantKey("zoom")]: true,
      [evKey]: true,
      "bk-1": true,
      "bk-2": true,
    });

    // Block epoch persistence so renewCredentialEpoch() returns false and setPairedToken() takes the fallback publish path.
    const origSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === CREDENTIAL_EPOCH_KEY) throw new DOMException("blocked", "SecurityError");
      return origSetItem.call(this, k, v);
    });
    try {
      setPairedToken("tok-same-owner");
    } finally {
      setItemSpy.mockRestore();
    }

    // State and busy map MUST reset immediately even though token and persisted epoch did not change.
    expect(meetingsState().join).toBeNull();
    expect(meetingsState().busy).toEqual({});
    expect(localStorage.getItem("persona.meetings.join")).toBeNull();

    // New owner can immediately re-acquire all controls without being permanently stuck.
    const pGrantB = askCalendarGrant("zoom");
    const pBookB = book({ provider: feishuProvider, event_id: sameEvent }, evKey);
    const pCancelB = cancelBooking(meetingBookingID("bk-1"), "once");
    const pSkipB = skipBooking(meetingBookingID("bk-2"), meetingEventID("ev-2"));
    expect(meetingsState().busy).toEqual({
      [grantKey("zoom")]: true,
      [evKey]: true,
      "bk-1": true,
      "bk-2": true,
    });

    // Settling the retired owner's writes must NOT release the new owner's busy locks.
    grantA.resolve({ link: "https://example.com/stale-same" });
    bookA.resolve(booking("stale-same"));
    cancelA.resolve({ bookings: [] });
    skipA.resolve(booking("stale-skip"));
    await Promise.all([pGrantA, pBookA, pCancelA, pSkipA]);
    expect(meetingsState().busy).toEqual({
      [grantKey("zoom")]: true,
      [evKey]: true,
      "bk-1": true,
      "bk-2": true,
    });

    // Settling the new owner's writes releases every busy lock cleanly.
    grantB.resolve({ link: "https://example.com/fresh-same" });
    bookB.resolve(booking("fresh-same"));
    cancelB.resolve({ bookings: [] });
    skipB.resolve(booking("fresh-skip"));
    expect(await pGrantB).toBe("https://example.com/fresh-same");
    expect((await pBookB)?.ok).toBe(true);
    expect(await pCancelB).toBe("ok");
    expect(await pSkipB).toBe(true);
    expect(meetingsState().busy).toEqual({});
  });

  it("resets busy locks on cookie-mode setPairedToken('') when all storage writes throw", async () => {
    setToken("");
    resetMeetingsForTest();

    const grantA = deferred<{ link: string }>();
    const grantB = deferred<{ link: string }>();
    let calls = 0;
    apiMock.mockImplementation((path: string) => {
      if (path === "/meetings/calendar-grant") {
        calls += 1;
        return calls === 1 ? grantA.promise : grantB.promise;
      }
      return Promise.resolve({});
    });

    const pGrantA = askCalendarGrant("zoom");
    expect(meetingsState().busy[grantKey("zoom")]).toBe(true);

    const setSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    const rmSpy = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    try {
      setPairedToken("");
    } finally {
      setSpy.mockRestore();
      rmSpy.mockRestore();
    }

    expect(meetingsState().busy).toEqual({});
    const pGrantB = askCalendarGrant("zoom");
    expect(meetingsState().busy[grantKey("zoom")]).toBe(true);

    grantA.resolve({ link: "https://example.com/stale-cookie" });
    await pGrantA;
    expect(meetingsState().busy[grantKey("zoom")]).toBe(true);

    grantB.resolve({ link: "https://example.com/fresh-cookie" });
    expect(await pGrantB).toBe("https://example.com/fresh-cookie");
    expect(meetingsState().busy).toEqual({});
  });

  it("maintains cross-owner isolation and busy-lock ownership across seeded MBT interleavings", async () => {
    type Owner = "owner-a" | "owner-b";
    interface PendingReq {
      id: number;
      owner: Owner;
      ownerSeq: number;
      kind: "upcoming" | "more" | "bookings" | "grant" | "book" | "cancelJoin";
      d: Deferred<unknown>;
      done: Promise<unknown>;
    }
    interface State {
      owner: Owner;
      ownerToken: string;
      ownerSeq: number;
      nextId: number;
      pending: PendingReq[];
      ownerSwitches: number;
      sameTokenRepairs: number;
      staleDropped: number;
      grantCompletions: number;
      cancelPolicyOffs: number;
    }
    type Action =
      | { kind: "switchOwner" }
      | { kind: "repairSameTokenBlockedEpoch" }
      | { kind: "startUpcoming" }
      | { kind: "startMore" }
      | { kind: "startBookings" }
      | { kind: "startGrant" }
      | { kind: "startBook" }
      | { kind: "startJoinAndCancel" }
      | { kind: "settle"; reqIndex: number; mode: "ok" | "forbidden" | "err" };

    const seeds = [11, 29, 47, 83, 101, 137];
    let totalSwitches = 0;
    let totalSameTokenRepairs = 0;
    let totalStaleDropped = 0;
    let totalGrantCompletions = 0;
    let totalCancelJoins = 0;

    for (const seed of seeds) {
      let currentDeferred: Deferred<unknown> | null = null;
      apiMock.mockReset();
      apiMock.mockImplementation((path: string, init?: { method?: string }) => {
        if (path === "/meetings/join" && init?.method === "POST") {
          return Promise.resolve({ state: "waiting", join_id: "j-mbt", provider: "zoom", message: "" });
        }
        if (currentDeferred) {
          const d = currentDeferred;
          currentDeferred = null;
          return d.promise;
        }
        if (path.startsWith("/meetings/upcoming")) return Promise.resolve({ providers: [], events: [], until: "2030-03-24T00:00:00Z" });
        if (path === "/meetings/bookings" && !init?.method) return Promise.resolve({ bookings: [] });
        return Promise.resolve({});
      });

      const model: AsyncMbtModel<State, Action, { owner: Owner }> = {
        name: "meeting-join-credential-fencing",
        initial() {
          localStorage.clear();
          setToken("tok-owner-a-0");
          resetMeetingsForTest();
          return {
            owner: "owner-a",
            ownerToken: "tok-owner-a-0",
            ownerSeq: 0,
            nextId: 1,
            pending: [],
            ownerSwitches: 0,
            sameTokenRepairs: 0,
            staleDropped: 0,
            grantCompletions: 0,
            cancelPolicyOffs: 0,
          };
        },
        actions(s: State, rng: Prng) {
          const out: Action[] = [
            s.ownerSeq % 2 === 0 ? { kind: "switchOwner" } : { kind: "repairSameTokenBlockedEpoch" },
          ];
          if (s.pending.length < 6) {
            out.push(
              { kind: "startUpcoming" },
              { kind: "startBookings" },
              { kind: "startGrant" },
              { kind: "startBook" },
            );
            if (meetingsState().upcoming.state === "ready") out.push({ kind: "startMore" });
            if (!meetingsState().join) out.push({ kind: "startJoinAndCancel" });
          }
          if (s.pending.length > 0) {
            const idx = rng.int(s.pending.length);
            const modes = ["ok", "forbidden", "err"] as const;
            out.push({ kind: "settle", reqIndex: idx, mode: rng.pick(modes) });
          }
          return out;
        },
        async step(s: State, action: Action) {
          const next: State = { ...s, pending: [...s.pending] };
          if (action.kind === "switchOwner") {
            const nextOwner: Owner = s.owner === "owner-a" ? "owner-b" : "owner-a";
            next.owner = nextOwner;
            next.ownerSeq = s.ownerSeq + 1;
            next.ownerToken = `tok-${nextOwner}-${next.ownerSeq}`;
            next.ownerSwitches += 1;
            setToken(next.ownerToken);
          } else if (action.kind === "repairSameTokenBlockedEpoch") {
            next.ownerSeq = s.ownerSeq + 1;
            next.sameTokenRepairs += 1;
            const origSetItem = Storage.prototype.setItem;
            const spy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
              if (k === CREDENTIAL_EPOCH_KEY) throw new DOMException("blocked", "SecurityError");
              return origSetItem.call(this, k, v);
            });
            try {
              setPairedToken(s.ownerToken);
            } finally {
              spy.mockRestore();
            }
          } else if (action.kind === "startUpcoming") {
            const d = deferred<unknown>();
            currentDeferred = d;
            const done = readUpcoming();
            next.pending.push({ id: next.nextId++, owner: s.owner, ownerSeq: s.ownerSeq, kind: "upcoming", d, done });
          } else if (action.kind === "startMore") {
            const d = deferred<unknown>();
            currentDeferred = d;
            const done = readMore().catch(() => {});
            if (currentDeferred === null) {
              next.pending.push({ id: next.nextId++, owner: s.owner, ownerSeq: s.ownerSeq, kind: "more", d, done });
            }
            currentDeferred = null;
          } else if (action.kind === "startBookings") {
            const d = deferred<unknown>();
            currentDeferred = d;
            const done = readBookings();
            next.pending.push({ id: next.nextId++, owner: s.owner, ownerSeq: s.ownerSeq, kind: "bookings", d, done });
          } else if (action.kind === "startGrant") {
            const d = deferred<unknown>();
            currentDeferred = d;
            const done = askCalendarGrant("zoom").catch(() => null);
            if (currentDeferred === null) {
              next.pending.push({ id: next.nextId++, owner: s.owner, ownerSeq: s.ownerSeq, kind: "grant", d, done });
            }
            currentDeferred = null;
          } else if (action.kind === "startBook") {
            const d = deferred<unknown>();
            currentDeferred = d;
            const done = book(
              { provider: meetingProviderID("zoom"), event_id: meetingEventID("ev-1") },
              bookKey({ provider: meetingProviderID("zoom"), event_id: meetingEventID("ev-1") }),
            );
            if (currentDeferred === null) {
              next.pending.push({ id: next.nextId++, owner: s.owner, ownerSeq: s.ownerSeq, kind: "book", d, done });
            }
            currentDeferred = null;
          } else if (action.kind === "startJoinAndCancel") {
            await joinNow({ input: "123 456" }, `Join-${s.owner}`, "zoom");
            if (meetingsState().join?.phase === "waiting") {
              const d = deferred<unknown>();
              currentDeferred = d;
              const done = cancelJoin();
              if (currentDeferred === null) {
                next.pending.push({ id: next.nextId++, owner: s.owner, ownerSeq: s.ownerSeq, kind: "cancelJoin", d, done });
              }
              currentDeferred = null;
            }
          } else if (action.kind === "settle") {
            const [req] = next.pending.splice(action.reqIndex, 1);
            if (req) {
              const stale = req.ownerSeq !== s.ownerSeq;
              if (stale) next.staleDropped += 1;
              if (action.mode === "ok") {
                if (req.kind === "upcoming") {
                  req.d.resolve({
                    providers: [{ provider: "zoom", calendar: "needs_grant" }],
                    events: [ev(`ev-${req.owner}-${req.ownerSeq}`, "zoom")],
                    until: "2030-03-24T00:00:00Z",
                  });
                } else if (req.kind === "more") {
                  req.d.resolve({ events: [ev(`more-${req.owner}-${req.ownerSeq}`, "zoom")], until: "2030-04-07T00:00:00Z" });
                } else if (req.kind === "bookings") {
                  req.d.resolve({ bookings: [booking(`bk-${req.owner}-${req.ownerSeq}`)] });
                } else if (req.kind === "grant") {
                  if (!stale) next.grantCompletions += 1;
                  req.d.resolve({ link: `https://example.com/${req.owner}-${req.ownerSeq}` });
                } else if (req.kind === "book") {
                  req.d.resolve(booking(`bk-${req.owner}-${req.ownerSeq}`));
                } else if (req.kind === "cancelJoin") {
                  next.cancelPolicyOffs += 1;
                  req.d.resolve({ state: "cancelled", join_id: "j-mbt" });
                }
              } else if (action.mode === "forbidden") {
                if (req.kind === "cancelJoin") next.cancelPolicyOffs += 1;
                req.d.reject(new ApiError(403, "Forbidden", { code: "forbidden", error: "forbidden" }));
              } else {
                req.d.reject(new Error("transient"));
              }
              await req.done;
            }
          }
          return { state: next, observed: { owner: next.owner } };
        },
        invariants({ stateAfter }) {
          const errors: string[] = [];
          const snap = meetingsState();
          const currentPrefix = `${stateAfter.owner}-${stateAfter.ownerSeq}`;
          // Events and bookings shown MUST belong to the current owner sequence (never a prior owner).
          if (snap.upcoming.state === "ready") {
            for (const e of snap.upcoming.events) {
              if (!e.event_id.includes(currentPrefix)) {
                errors.push(`cross-owner event leaked: ${e.event_id} under ${currentPrefix}`);
              }
            }
          }
          if (snap.bookings) {
            for (const b of snap.bookings) {
              if (!b.id.includes(currentPrefix)) {
                errors.push(`cross-owner booking leaked: ${b.id} under ${currentPrefix}`);
              }
            }
          }
          // Active current-owner grant/book requests MUST retain their busy locks; inactive ones MUST NOT stay stuck.
          const activeGrant = stateAfter.pending.some((p) => p.ownerSeq === stateAfter.ownerSeq && p.kind === "grant");
          if (activeGrant && !snap.busy[grantKey("zoom")]) {
            errors.push(`active current-owner grant lost busy lock under ${currentPrefix}`);
          }
          if (!activeGrant && snap.busy[grantKey("zoom")]) {
            errors.push(`stale grant busy lock remained stuck under ${currentPrefix}`);
          }
          const activeBook = stateAfter.pending.some((p) => p.ownerSeq === stateAfter.ownerSeq && p.kind === "book");
          const zoomBookKey = bookKey({ provider: meetingProviderID("zoom"), event_id: meetingEventID("ev-1") });
          if (activeBook && !snap.busy[zoomBookKey]) {
            errors.push(`active current-owner book lost busy lock under ${currentPrefix}`);
          }
          if (!activeBook && snap.busy[zoomBookKey]) {
            errors.push(`stale book busy lock remained stuck under ${currentPrefix}`);
          }
          return errors;
        },
      };

      const result = await runMbtAsync(model, seed, { steps: 60 });
      expect(result.ok, result.violation?.message).toBe(true);
      const last = result.steps.at(-1)!.stateAfter;
      // Drain remaining pending promises cleanly.
      for (const req of last.pending) {
        req.d.reject(new Error("cleanup"));
        await req.done;
      }
      totalSwitches += last.ownerSwitches;
      totalSameTokenRepairs += last.sameTokenRepairs;
      totalStaleDropped += last.staleDropped;
      totalGrantCompletions += last.grantCompletions;
      totalCancelJoins += last.cancelPolicyOffs;
    }

    // Anti-vacuity assertions: ensure every key interleaving path actually executed.
    expect(totalSwitches).toBeGreaterThan(0);
    expect(totalSameTokenRepairs).toBeGreaterThan(0);
    expect(totalStaleDropped).toBeGreaterThan(0);
    expect(totalGrantCompletions).toBeGreaterThan(0);
    expect(totalCancelJoins).toBeGreaterThan(0);
  });
});
