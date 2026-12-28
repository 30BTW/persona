// @vitest-environment jsdom
// How the online meetings are written (meeting-join.ts): by day in this computer's time zone, a meeting going on now under
// today; the day headings; the start typed beside a pasted meeting; a provider's label; and async state-machine fencing.
import { beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { ApiError } from "../../../lib/api";
import type { MeetingJoin, MeetingOccurrence, MeetingProviderStatus } from "../../../lib/meetings-wire";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";

const apiMock = vi.hoisted(() => vi.fn());

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: apiMock,
}));

const {
  askCalendarGrant,
  byDay,
  cancelJoin,
  dayTitle,
  hm,
  joinNow,
  leaveJoin,
  MAX_PAGES,
  meetingsState,
  pollJoin,
  providerName,
  readMore,
  readUpcoming,
  resetMeetingsForTest,
  typedStart,
} = await import("./meeting-join");

const local = (y: number, m: number, d: number, h: number, min = 0) => new Date(y, m - 1, d, h, min);
const ev = (id: string, start: Date, end: Date): MeetingOccurrence =>
  ({ provider: "feishu", event_id: id, title: id, start: start.toISOString(), end: end.toISOString() }) as MeetingOccurrence;

describe("byDay", () => {
  it("groups by the local day in order, a meeting that started yesterday and goes on now under today", () => {
    const now = local(2030, 3, 10, 9, 30);
    const days = byDay([
      ev("overnight", local(2030, 3, 9, 23), local(2030, 3, 10, 10)),
      ev("later", local(2030, 3, 10, 15), local(2030, 3, 10, 16)),
      ev("next-week", local(2030, 3, 17, 9), local(2030, 3, 17, 10)),
      ev("tomorrow", local(2030, 3, 11, 9), local(2030, 3, 11, 10)),
    ], now);
    expect(days.map((d) => d.events.map((e) => e.event_id))).toEqual([["overnight", "later"], ["tomorrow"], ["next-week"]]);
    expect(days[0].date.getTime()).toBe(local(2030, 3, 10, 0).getTime());
  });
});

describe("dayTitle", () => {
  it("says Today and Tomorrow with the date beside them, and the date alone after", () => {
    const now = local(2030, 3, 10, 9);
    expect(dayTitle(local(2030, 3, 10, 0), now).title).toBe(t("recording.meetings_today"));
    expect(dayTitle(local(2030, 3, 10, 0), now).detail).not.toBe("");
    expect(dayTitle(local(2030, 3, 11, 0), now).title).toBe(t("recording.meetings_tomorrow"));
    const later = dayTitle(local(2030, 3, 14, 0), now);
    expect(later.detail).toBe("");
    expect(later.title).not.toBe(t("recording.meetings_today"));
  });
});

describe("typedStart", () => {
  it("takes a local date and time as the hub's instant, and nothing for none or no time", () => {
    expect(typedStart("2030-01-02T09:30")).toBe(local(2030, 1, 2, 9, 30).toISOString());
    expect(typedStart("")).toBeNull();
    expect(typedStart("  ")).toBeNull();
    expect(typedStart("soon")).toBeNull();
  });
});

describe("labels", () => {
  it("writes times on the app's clock and a known provider by its name, any other as the hub names it", () => {
    expect(hm(local(2030, 1, 2, 9, 5).toISOString())).toBe("09:05");
    expect(hm("not a time")).toBe("");
    expect(providerName("feishu")).toBe(t("recording.meetings_provider_feishu"));
    expect(providerName("example")).toBe("example");
  });
});

describe("readMore and cancelJoin async fencing", () => {
  beforeEach(() => {
    localStorage.clear();
    apiMock.mockReset();
    resetMeetingsForTest();
  });

  it("preserves provider updates applied by askCalendarGrant while readMore is in flight", async () => {
    const first = ev("ev-1", local(2030, 3, 10, 10), local(2030, 3, 10, 11));
    const second = ev("ev-2", local(2030, 3, 25, 10), local(2030, 3, 25, 11));
    apiMock.mockResolvedValueOnce({
      providers: [{ provider: "zoom", calendar: "needs_grant" }],
      events: [first],
      until: "2030-03-24T00:00:00Z",
    });
    await readUpcoming();

    let resolveMore!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((res) => { resolveMore = res; }));
    const morePromise = readMore();

    // User clicks Allow while Show more is still loading.
    apiMock.mockResolvedValueOnce({ link: "https://example.com/grant-zoom" });
    const link = await askCalendarGrant("zoom");
    expect(link).toBe("https://example.com/grant-zoom");

    // Show more finishes; it must append ev-2 without reverting the pending grant link.
    resolveMore({ events: [second], until: "2030-04-07T00:00:00Z" });
    await morePromise;

    const up = meetingsState().upcoming;
    expect(up.state).toBe("ready");
    if (up.state === "ready") {
      expect(up.events.map((e) => e.event_id)).toEqual(["ev-1", "ev-2"]);
      expect(up.providers).toEqual([
        { provider: "zoom", calendar: "needs_grant", grant_pending: true, grant_link: "https://example.com/grant-zoom" },
      ]);
    }
  });

  it("fences stale cancelJoin completions across joinGen generations even when joinId repeats", async () => {
    let resolveDelete!: (v: unknown) => void;

    apiMock.mockImplementation((path: string, init?: { method?: string }) => {
      if (path === "/meetings/join" && init?.method === "POST") {
        return Promise.resolve({ state: "waiting", join_id: "join-1", provider: "feishu", message: "Waiting" });
      }
      if (path === "/meetings/joins/join-1" && init?.method === "DELETE") {
        return new Promise((res) => { resolveDelete = res; });
      }
      if (path.startsWith("/meetings/upcoming")) {
        return Promise.resolve({ providers: [], events: [], until: "2030-03-24T00:00:00Z" });
      }
      if (path === "/meetings/bookings") {
        return Promise.resolve({ bookings: [] });
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    });

    await joinNow({ input: "123 456 789" }, "Standup", "feishu");
    expect(meetingsState().join?.phase).toBe("waiting");

    const cancelPromise = cancelJoin();
    expect(meetingsState().join?.cancelling).toBe(true);

    // Leave and start a new join that resolves with the same joinId before DELETE settles.
    leaveJoin();
    await joinNow({ input: "123 456 789" }, "Standup", "feishu");
    expect(meetingsState().join?.joinId).toBe("join-1");
    expect(meetingsState().join?.cancelling).toBe(false);

    // Stale DELETE from the previous generation must not wipe out the newer join.
    resolveDelete({ state: "cancelled", join_id: "join-1" });
    await cancelPromise;
    expect(meetingsState().join?.phase).toBe("waiting");
    expect(meetingsState().join?.joinId).toBe("join-1");
  });
});

describe("bounded seeded model-based concurrency exploration", () => {
  type ProviderName = "feishu" | "zoom";
  type JoinId = "join-1" | "join-2";

  interface Deferred<T = unknown> {
    promise: Promise<T>;
    resolve: (v: T) => void;
    reject: (err: unknown) => void;
  }

  function createDeferred<T = unknown>(): Deferred<T> {
    let resolve!: (v: T) => void;
    let reject!: (err: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  }

  interface RefProvider {
    provider: string;
    calendar: "ready" | "needs_grant" | "unavailable";
    grant_pending: boolean;
    grant_link: string | null;
  }

  interface RefEvent {
    provider: string;
    event_id: string;
    join_state: string | null;
  }

  type RefUpcoming =
    | { state: "loading" }
    | { state: "failed" }
    | { state: "ready"; providers: RefProvider[]; events: RefEvent[]; until: string; pages: number; more: boolean };

  interface RefJoin {
    phase: "joining" | "joined" | "waiting" | "failed";
    provider: string;
    eventId: string | null;
    input: string | null;
    joinId: string | null;
    recordingId: string | null;
    cancelling: boolean;
    note: "off" | "forbidden" | "request" | "late" | null;
  }

  type PendingReq =
    | {
      id: number;
      kind: "upcoming_page";
      gen: number;
      quiet: boolean;
      targetPages: number;
      pageIndex: number;
      accumProviders: RefProvider[];
      accumEvents: RefEvent[];
      deferred: Deferred;
      ownerDone: Promise<unknown>;
    }
    | {
      id: number;
      kind: "read_more";
      gen: number;
      deferred: Deferred;
      ownerDone: Promise<unknown>;
    }
    | {
      id: number;
      kind: "grant";
      provider: ProviderName;
      deferred: Deferred;
      ownerDone: Promise<unknown>;
    }
    | {
      id: number;
      kind: "join_post";
      gen: number;
      beforeJoin: RefJoin | null;
      provider: ProviderName;
      eventId: string | null;
      input: string | null;
      deferred: Deferred;
      ownerDone: Promise<unknown>;
    }
    | {
      id: number;
      kind: "join_poll";
      gen: number;
      joinId: string;
      provider: string;
      eventId: string | null;
      deferred: Deferred;
      ownerDone: Promise<unknown>;
    }
    | {
      id: number;
      kind: "join_cancel";
      gen: number;
      joinId: string;
      provider: string;
      eventId: string | null;
      deferred: Deferred;
      ownerDone: Promise<unknown>;
    };

  type SettleOutcome =
    | "ok"
    | "waiting"
    | "joined"
    | "failed"
    | "cancelled"
    | "unavailable"
    | "invalid_request"
    | "not_found"
    | "error"
    | "meetings_off";

  type ModelAction =
    | { kind: "read_upcoming"; quiet: boolean }
    | { kind: "read_more" }
    | { kind: "ask_grant"; provider: ProviderName }
    | { kind: "join_now"; provider: ProviderName; eventId: string | null; input: string | null }
    | { kind: "poll_join" }
    | { kind: "cancel_join" }
    | { kind: "leave_join" }
    | { kind: "settle"; reqId: number; outcome: SettleOutcome; joinId?: JoinId; seq?: number };

  interface ModelState {
    off: boolean;
    upcoming: RefUpcoming;
    busyGrants: Set<ProviderName>;
    join: RefJoin | null;
    readGen: number;
    joinGen: number;
    nextReqId: number;
    pending: PendingReq[];
  }

  interface Snapshot {
    off: boolean;
    upcoming: RefUpcoming;
    busyKeys: string[];
    join: RefJoin | null;
  }

  const coverage = {
    readMoreOverlappedByGrantLink: 0,
    readMoreOverlappedByGrantUnavailable: 0,
    staleReadMoreOk: 0,
    staleReadMoreError: 0,
    staleReadMore404: 0,
    staleCancelAfterLeaveRejoinSameIdOk: 0,
    staleCancelAfterLeaveRejoinSameId404: 0,
    staleCancelAfterLeaveRejoinSameIdError: 0,
    staleCancelAfterLeaveRejoinSameIdJoined: 0,
    staleCancelWhileNewJoinCancellingSameIdError: 0,
    stalePollDropped: 0,
    duplicateReadMoreSuppressed: 0,
    duplicateGrantSuppressed: 0,
    duplicateCancelSuppressed: 0,
    duplicateJoinSuppressed: 0,
    joinMovedTriggeredRefreshDuringReadMore: 0,
  };

  function isJoinActive(join: RefJoin | null): boolean {
    return Boolean(join && (join.phase === "joining" || join.phase === "waiting" || join.phase === "joined"));
  }

  function snapshotActual(): Snapshot {
    const s = meetingsState();
    const upcoming: RefUpcoming = s.upcoming.state !== "ready"
      ? { state: s.upcoming.state }
      : {
        state: "ready",
        providers: s.upcoming.providers.map((p) => ({
          provider: p.provider,
          calendar: p.calendar,
          grant_pending: Boolean(p.grant_pending),
          grant_link: p.grant_link ?? null,
        })),
        events: s.upcoming.events.map((e) => ({
          provider: e.provider,
          event_id: e.event_id,
          join_state: e.join_state ?? null,
        })),
        until: s.upcoming.until,
        pages: s.upcoming.pages,
        more: s.upcoming.more,
      };
    const join: RefJoin | null = s.join
      ? {
        phase: s.join.phase,
        provider: s.join.provider,
        eventId: s.join.request.event_id ?? null,
        input: s.join.request.input ?? null,
        joinId: s.join.joinId ?? null,
        recordingId: s.join.recordingId ?? null,
        cancelling: Boolean(s.join.cancelling),
        note: s.join.note ?? null,
      }
      : null;
    return {
      off: s.off,
      upcoming,
      busyKeys: Object.keys(s.busy).sort(),
      join,
    };
  }

  function snapshotModel(m: ModelState): Snapshot {
    return {
      off: m.off,
      upcoming: m.upcoming,
      busyKeys: [...m.busyGrants].map((p) => `grant:${p}`).sort(),
      join: m.join,
    };
  }

  function cloneRefUpcoming(u: RefUpcoming): RefUpcoming {
    if (u.state !== "ready") return { ...u };
    return {
      ...u,
      providers: u.providers.map((p) => ({ ...p })),
      events: u.events.map((e) => ({ ...e })),
    };
  }

  function makeEvent(provider: ProviderName, id: string, dayOffset: number, joinState?: "waiting" | "joined"): MeetingOccurrence {
    const start = local(2030, 3, 1 + dayOffset, 10);
    const end = local(2030, 3, 1 + dayOffset, 11);
    return {
      provider: provider as never,
      event_id: id as never,
      title: id,
      start: start.toISOString(),
      end: end.toISOString(),
      ...(joinState ? { join_state: joinState } : {}),
    };
  }

  function refTake(m: ModelState, answer: Partial<MeetingJoin>) {
    if (!m.join) return;
    const cur = m.join;
    const nextBase: RefJoin = {
      ...cur,
      cancelling: false,
      note: null,
      provider: typeof answer.provider === "string" && answer.provider ? answer.provider : cur.provider,
      joinId: typeof answer.join_id === "string" && answer.join_id ? answer.join_id : cur.joinId,
      recordingId: typeof answer.recording_id === "string" && answer.recording_id ? answer.recording_id : cur.recordingId,
    };
    if (answer.state === "cancelled") {
      m.join = null;
      return;
    }
    if (answer.state === "joined") {
      m.join = { ...nextBase, phase: "joined" };
      return;
    }
    if (answer.state === "waiting") {
      m.join = { ...nextBase, phase: "waiting" };
      return;
    }
    m.join = { ...nextBase, phase: "failed" };
  }

  function refStripJoinState(m: ModelState, provider: string, eventId: string | null) {
    if (!isJoinActive(m.join) && eventId && m.upcoming.state === "ready") {
      m.upcoming = {
        ...m.upcoming,
        events: m.upcoming.events.map((e) =>
          e.join_state && e.event_id === eventId && (!provider || e.provider === provider)
            ? { ...e, join_state: null }
            : e,
        ),
      };
    }
  }

  function runSeed(seed: number, stepCount: number) {
    interface RawCall {
      method: string;
      path: string;
      deferred: Deferred;
    }
    const rawCalls: RawCall[] = [];
    let onNextUpcomingCall: ((call: RawCall) => void) | null = null;

    const model: AsyncMbtModel<ModelState, ModelAction, { actual: Snapshot; expected: Snapshot; extraCalls: number }> = {
      name: "meeting-join-concurrency",
      initial() {
        rawCalls.length = 0;
        onNextUpcomingCall = null;
        localStorage.clear();
        apiMock.mockReset();
        resetMeetingsForTest();
        apiMock.mockImplementation((path: string, init?: { method?: string }) => {
          const method = init?.method ?? "GET";
          if (path === "/meetings/bookings") return Promise.resolve({ bookings: [] });
          const deferred = createDeferred();
          const call: RawCall = { method, path, deferred };
          if (onNextUpcomingCall && method === "GET" && path.startsWith("/meetings/upcoming")) {
            const cb = onNextUpcomingCall;
            onNextUpcomingCall = null;
            cb(call);
          } else {
            rawCalls.push(call);
          }
          return deferred.promise;
        });
        return {
          off: false,
          upcoming: { state: "loading" },
          busyGrants: new Set<ProviderName>(),
          join: null,
          readGen: 0,
          joinGen: 0,
          nextReqId: 1,
          pending: [],
        };
      },

      actions(s: ModelState, rng: Prng): readonly ModelAction[] {
        const list: ModelAction[] = [];
        const providers: readonly ProviderName[] = ["feishu", "zoom"];
        const pendingUpcoming = s.pending.filter((p) => p.kind === "upcoming_page").length;
        const pendingPolls = s.pending.filter((p) => p.kind === "join_poll").length;
        const hasPendingCancel = s.pending.some((p) => p.kind === "join_cancel");

        // Trigger actions (bounded pending fanout so both readMore/grant and cancelJoin/leave/rejoin paths stay dense).
        if (pendingUpcoming < 3) {
          list.push({ kind: "read_upcoming", quiet: rng.bool(0.5) });
        }
        list.push({ kind: "read_more" });
        if (s.upcoming.state === "ready" && !s.upcoming.more) {
          list.push({ kind: "read_more" });
        }
        list.push({ kind: "ask_grant", provider: rng.pick(providers) });

        const mkJoin = (): ModelAction => (rng.bool(0.5)
          ? { kind: "join_now", provider: rng.pick(providers), eventId: rng.pick(["ev-1", "ev-2"]), input: null }
          : { kind: "join_now", provider: rng.pick(providers), eventId: null, input: "123 456 789" });
        list.push(mkJoin());
        if (!s.join) {
          list.push(mkJoin());
          if (hasPendingCancel) list.push(mkJoin(), mkJoin());
        }
        if (pendingPolls < 2) {
          list.push({ kind: "poll_join" });
        }
        list.push({ kind: "cancel_join" });
        if (s.join?.phase === "waiting" && !s.join.cancelling) {
          list.push({ kind: "cancel_join" }, { kind: "cancel_join" });
          if (hasPendingCancel) list.push({ kind: "cancel_join" }, { kind: "cancel_join" });
        }
        if (s.join) {
          list.push({ kind: "leave_join" });
          if (s.join.cancelling) list.push({ kind: "leave_join" }, { kind: "leave_join" });
        }

        // Settlement actions for every in-flight request (arbitrary out-of-order completion).
        for (const req of s.pending) {
          if (req.kind === "upcoming_page") {
            const outcomes: readonly SettleOutcome[] = ["ok", "ok", "ok", "not_found", "error", "meetings_off"];
            list.push({ kind: "settle", reqId: req.id, outcome: rng.pick(outcomes), seq: rng.int(4) });
          } else if (req.kind === "read_more") {
            const outcomes: readonly SettleOutcome[] = ["ok", "ok", "not_found", "error", "meetings_off"];
            list.push({ kind: "settle", reqId: req.id, outcome: rng.pick(outcomes), seq: rng.int(4) });
          } else if (req.kind === "grant") {
            const outcomes: readonly SettleOutcome[] = ["ok", "ok", "unavailable", "not_found", "error", "meetings_off"];
            list.push({ kind: "settle", reqId: req.id, outcome: rng.pick(outcomes) });
          } else if (req.kind === "join_post") {
            const outcomes: readonly SettleOutcome[] = [
              "waiting",
              "waiting",
              "waiting",
              "joined",
              "failed",
              "cancelled",
              "invalid_request",
              "not_found",
              "error",
            ];
            const joinId: JoinId = rng.bool(0.75) ? "join-1" : "join-2";
            list.push({ kind: "settle", reqId: req.id, outcome: rng.pick(outcomes), joinId });
            if (hasPendingCancel) list.push({ kind: "settle", reqId: req.id, outcome: "waiting", joinId: "join-1" });
          } else if (req.kind === "join_poll") {
            const outcomes: readonly SettleOutcome[] = ["waiting", "joined", "failed", "cancelled", "not_found", "error"];
            list.push({ kind: "settle", reqId: req.id, outcome: rng.pick(outcomes) });
          } else if (req.kind === "join_cancel") {
            const outcomes: readonly SettleOutcome[] = ["cancelled", "joined", "waiting", "failed", "not_found", "error"];
            list.push({ kind: "settle", reqId: req.id, outcome: rng.pick(outcomes) });
            if (req.gen !== s.joinGen && s.join?.joinId === req.joinId) {
              list.push({ kind: "settle", reqId: req.id, outcome: rng.pick(outcomes) });
              if (s.join.cancelling) {
                list.push({ kind: "settle", reqId: req.id, outcome: "error" });
              }
            }
          }
        }
        return list;
      },

      async step(prev: ModelState, action: ModelAction) {
        const m: ModelState = {
          off: prev.off,
          upcoming: cloneRefUpcoming(prev.upcoming),
          busyGrants: new Set(prev.busyGrants),
          join: prev.join ? { ...prev.join } : null,
          readGen: prev.readGen,
          joinGen: prev.joinGen,
          nextReqId: prev.nextReqId,
          pending: [...prev.pending],
        };

        const takeCall = (expectedMethod: string, expectedPrefix: string): RawCall => {
          const idx = rawCalls.findIndex((c) => c.method === expectedMethod && c.path.startsWith(expectedPrefix));
          if (idx === -1) {
            throw new Error(`expected API call ${expectedMethod} ${expectedPrefix}, got ${JSON.stringify(rawCalls.map((c) => `${c.method} ${c.path}`))}`);
          }
          return rawCalls.splice(idx, 1)[0]!;
        };

        const pushJoinMovedRead = () => {
          const hadReadMore = m.pending.some((p) => p.kind === "read_more" && p.gen === m.readGen);
          if (hadReadMore) coverage.joinMovedTriggeredRefreshDuringReadMore++;
          const targetPages = m.upcoming.state === "ready" ? m.upcoming.pages : 1;
          m.readGen++;
          if (m.upcoming.state !== "ready") m.upcoming = { state: "loading" };
          const call = takeCall("GET", "/meetings/upcoming?");
          m.pending.push({
            id: m.nextReqId++,
            kind: "upcoming_page",
            gen: m.readGen,
            quiet: true,
            targetPages,
            pageIndex: 0,
            accumProviders: [],
            accumEvents: [],
            deferred: call.deferred,
            ownerDone: Promise.resolve(),
          });
        };

        if (action.kind === "read_upcoming") {
          const targetPages = m.upcoming.state === "ready" ? m.upcoming.pages : 1;
          m.readGen++;
          if (!action.quiet || m.upcoming.state !== "ready") m.upcoming = { state: "loading" };
          const ownerDone = readUpcoming(action.quiet).catch(() => {});
          const call = takeCall("GET", "/meetings/upcoming?");
          m.pending.push({
            id: m.nextReqId++,
            kind: "upcoming_page",
            gen: m.readGen,
            quiet: action.quiet,
            targetPages,
            pageIndex: 0,
            accumProviders: [],
            accumEvents: [],
            deferred: call.deferred,
            ownerDone,
          });
        } else if (action.kind === "read_more") {
          const canRun = m.upcoming.state === "ready" && !m.upcoming.more && Boolean(m.upcoming.until) && m.upcoming.pages < MAX_PAGES;
          if (m.upcoming.state === "ready" && m.upcoming.more) coverage.duplicateReadMoreSuppressed++;
          const ownerDone = readMore().catch(() => {});
          if (canRun && m.upcoming.state === "ready") {
            m.readGen++;
            m.upcoming = { ...m.upcoming, more: true };
            const call = takeCall("GET", "/meetings/upcoming?");
            m.pending.push({
              id: m.nextReqId++,
              kind: "read_more",
              gen: m.readGen,
              deferred: call.deferred,
              ownerDone,
            });
          } else {
            await ownerDone;
          }
        } else if (action.kind === "ask_grant") {
          const alreadyBusy = m.busyGrants.has(action.provider);
          if (alreadyBusy) coverage.duplicateGrantSuppressed++;
          const ownerDone = askCalendarGrant(action.provider).catch(() => {});
          if (!alreadyBusy) {
            m.busyGrants.add(action.provider);
            const call = takeCall("POST", "/meetings/calendar-grant");
            m.pending.push({
              id: m.nextReqId++,
              kind: "grant",
              provider: action.provider,
              deferred: call.deferred,
              ownerDone,
            });
          } else {
            await ownerDone;
          }
        } else if (action.kind === "join_now") {
          const active = isJoinActive(m.join);
          if (active) coverage.duplicateJoinSuppressed++;
          const request = action.eventId
            ? { provider: action.provider as never, event_id: action.eventId as never }
            : { input: action.input ?? "123 456 789" };
          const ownerDone = joinNow(request, "Standup", action.provider);
          if (!active) {
            const beforeJoin = m.join;
            m.joinGen++;
            m.join = {
              phase: "joining",
              provider: action.provider,
              eventId: action.eventId,
              input: action.input,
              joinId: null,
              recordingId: null,
              cancelling: false,
              note: null,
            };
            const call = takeCall("POST", "/meetings/join");
            m.pending.push({
              id: m.nextReqId++,
              kind: "join_post",
              gen: m.joinGen,
              beforeJoin,
              provider: action.provider,
              eventId: action.eventId,
              input: action.input,
              deferred: call.deferred,
              ownerDone,
            });
          } else {
            await ownerDone;
          }
        } else if (action.kind === "poll_join") {
          const canPoll = Boolean(m.join && m.join.phase === "waiting" && m.join.joinId && !m.join.cancelling);
          const ownerDone = pollJoin();
          if (canPoll && m.join && m.join.joinId) {
            const call = takeCall("GET", `/meetings/joins/${encodeURIComponent(m.join.joinId)}`);
            m.pending.push({
              id: m.nextReqId++,
              kind: "join_poll",
              gen: m.joinGen,
              joinId: m.join.joinId,
              provider: m.join.provider,
              eventId: m.join.eventId,
              deferred: call.deferred,
              ownerDone,
            });
          } else {
            await ownerDone;
          }
        } else if (action.kind === "cancel_join") {
          if (m.join?.cancelling) coverage.duplicateCancelSuppressed++;
          const ownerDone = cancelJoin();
          if (!m.join || m.join.cancelling) {
            await ownerDone;
          } else if (!m.join.joinId) {
            m.joinGen++;
            m.join = null;
            await ownerDone;
          } else {
            const cur = m.join;
            m.join = { ...cur, cancelling: true };
            const call = takeCall("DELETE", `/meetings/joins/${encodeURIComponent(cur.joinId!)}`);
            m.pending.push({
              id: m.nextReqId++,
              kind: "join_cancel",
              gen: m.joinGen,
              joinId: cur.joinId!,
              provider: cur.provider,
              eventId: cur.eventId,
              deferred: call.deferred,
              ownerDone,
            });
          }
        } else if (action.kind === "leave_join") {
          leaveJoin();
          m.joinGen++;
          m.join = null;
        } else if (action.kind === "settle") {
          const idx = m.pending.findIndex((p) => p.id === action.reqId);
          if (idx === -1) throw new Error(`missing pending req ${action.reqId}`);
          const req = m.pending.splice(idx, 1)[0]!;

          if (req.kind === "upcoming_page") {
            if (action.outcome === "ok") {
              const pageUntil = action.seq === 3 ? "" : `2030-03-${String(14 + req.pageIndex + (action.seq ?? 0)).padStart(2, "0")}T00:00:00Z`;
              const pageEvents: MeetingOccurrence[] = [
                makeEvent("feishu", `ev-${req.pageIndex}-${action.seq ?? 0}`, req.pageIndex + 1, req.pageIndex === 0 ? "waiting" : undefined),
                makeEvent("zoom", `ev-shared-${req.pageIndex}`, req.pageIndex + 2),
              ];
              const providers: MeetingProviderStatus[] = [
                { provider: "feishu" as never, calendar: "ready" },
                { provider: "zoom" as never, calendar: "needs_grant" },
              ];
              const accumProviders: RefProvider[] = req.pageIndex === 0
                ? providers.map((p) => ({ provider: p.provider, calendar: p.calendar, grant_pending: false, grant_link: null }))
                : req.accumProviders;
              const seen = new Set(req.accumEvents.map((e) => `${e.provider}\n${e.event_id}`));
              const accumEvents = [...req.accumEvents];
              for (const evItem of pageEvents) {
                const k = `${evItem.provider}\n${evItem.event_id}`;
                if (!seen.has(k)) {
                  seen.add(k);
                  accumEvents.push({ provider: evItem.provider, event_id: evItem.event_id, join_state: evItem.join_state ?? null });
                }
              }
              const needsMorePages = req.pageIndex + 1 < req.targetPages && Boolean(pageUntil);
              if (needsMorePages) {
                const nextCallPromise = new Promise<RawCall>((resolve) => {
                  onNextUpcomingCall = resolve;
                });
                req.deferred.resolve({ providers, events: pageEvents, until: pageUntil });
                const nextCall = await nextCallPromise;
                m.pending.push({
                  id: m.nextReqId++,
                  kind: "upcoming_page",
                  gen: req.gen,
                  quiet: req.quiet,
                  targetPages: req.targetPages,
                  pageIndex: req.pageIndex + 1,
                  accumProviders,
                  accumEvents,
                  deferred: nextCall.deferred,
                  ownerDone: req.ownerDone,
                });
              } else {
                req.deferred.resolve({ providers, events: pageEvents, until: pageUntil });
                await req.ownerDone;
                await Promise.resolve();
                await Promise.resolve();
                if (req.gen === m.readGen) {
                  m.upcoming = {
                    state: "ready",
                    providers: accumProviders,
                    events: accumEvents,
                    until: pageUntil,
                    pages: req.targetPages,
                    more: false,
                  };
                }
              }
            } else {
              const err = action.outcome === "not_found"
                ? new ApiError(404, "not found", { code: "not_found" })
                : action.outcome === "meetings_off"
                  ? new ApiError(403, "off", { code: "meetings_off" })
                  : new Error("upcoming failed");
              req.deferred.reject(err);
              await req.ownerDone;
              await Promise.resolve();
              await Promise.resolve();
              if (req.gen === m.readGen) {
                if (action.outcome === "meetings_off") {
                  m.off = true;
                } else if (!req.quiet || m.upcoming.state !== "ready") {
                  m.upcoming = { state: "failed" };
                } else if (m.upcoming.more) {
                  m.upcoming = { ...m.upcoming, more: false };
                }
              }
            }
          } else if (req.kind === "read_more") {
            const isStale = req.gen !== m.readGen;
            if (action.outcome === "ok") {
              if (isStale) coverage.staleReadMoreOk++;
              const nextUntil = `2030-04-${String(1 + (action.seq ?? 0)).padStart(2, "0")}T00:00:00Z`;
              const moreEvents: MeetingOccurrence[] = [
                makeEvent("feishu", `ev-more-${req.id}`, 15 + (req.id % 10)),
                makeEvent("zoom", "ev-shared-0", 2), // overlaps page 1 to verify deduplication against live events
              ];
              req.deferred.resolve({ events: moreEvents, until: nextUntil });
              await req.ownerDone;
              if (!isStale && m.upcoming.state === "ready") {
                const live = m.upcoming;
                const seen = new Set(live.events.map((e) => `${e.provider}\n${e.event_id}`));
                const added: RefEvent[] = [];
                for (const evItem of moreEvents) {
                  const k = `${evItem.provider}\n${evItem.event_id}`;
                  if (!seen.has(k)) {
                    seen.add(k);
                    added.push({ provider: evItem.provider, event_id: evItem.event_id, join_state: null });
                  }
                }
                m.upcoming = {
                  ...live,
                  events: [...live.events, ...added],
                  until: nextUntil,
                  pages: live.pages + 1,
                  more: false,
                };
              }
            } else {
              if (isStale && action.outcome === "not_found") coverage.staleReadMore404++;
              if (isStale && action.outcome === "error") coverage.staleReadMoreError++;
              const err = action.outcome === "not_found"
                ? new ApiError(404, "not found", { code: "not_found" })
                : action.outcome === "meetings_off"
                  ? new ApiError(403, "off", { code: "meetings_off" })
                  : new Error("more failed");
              req.deferred.reject(err);
              await req.ownerDone;
              if (!isStale) {
                if (action.outcome === "meetings_off") {
                  m.off = true;
                } else if (m.upcoming.state === "ready") {
                  m.upcoming = { ...m.upcoming, more: false };
                }
              }
            }
          } else if (req.kind === "grant") {
            const readMoreLive = m.pending.some((p) => p.kind === "read_more" && p.gen === m.readGen);
            if (action.outcome === "ok") {
              if (readMoreLive) coverage.readMoreOverlappedByGrantLink++;
              const link = `https://example.com/grant-${req.provider}-${req.id}`;
              req.deferred.resolve({ link });
              await req.ownerDone;
              m.busyGrants.delete(req.provider);
              if (m.upcoming.state === "ready") {
                m.upcoming = {
                  ...m.upcoming,
                  providers: m.upcoming.providers.map((p) =>
                    p.provider === req.provider ? { ...p, grant_pending: true, grant_link: link } : p,
                  ),
                };
              }
            } else if (action.outcome === "unavailable") {
              if (readMoreLive) coverage.readMoreOverlappedByGrantUnavailable++;
              req.deferred.reject(new ApiError(400, "unavailable", { code: "calendar_grant_unavailable" }));
              await req.ownerDone;
              m.busyGrants.delete(req.provider);
              if (m.upcoming.state === "ready") {
                m.upcoming = {
                  ...m.upcoming,
                  providers: m.upcoming.providers.map((p) =>
                    p.provider === req.provider ? { ...p, calendar: "unavailable", grant_pending: false, grant_link: null } : p,
                  ),
                };
              }
            } else {
              const err = action.outcome === "not_found"
                ? new ApiError(404, "not found", { code: "not_found" })
                : action.outcome === "meetings_off"
                  ? new ApiError(403, "off", { code: "meetings_off" })
                  : new Error("grant failed");
              req.deferred.reject(err);
              await req.ownerDone;
              m.busyGrants.delete(req.provider);
              if (action.outcome === "meetings_off") m.off = true;
            }
          } else if (req.kind === "join_post") {
            const isStale = req.gen !== m.joinGen;
            if (action.outcome === "waiting" || action.outcome === "joined" || action.outcome === "failed" || action.outcome === "cancelled") {
              const answer: Partial<MeetingJoin> = {
                state: action.outcome,
                join_id: (action.joinId ?? "join-1") as never,
                provider: req.provider as never,
                ...(action.outcome === "joined" ? { recording_id: `rec-${req.id}` as never } : {}),
                ...(action.outcome === "failed" ? { message: "failed", retryable: true } : {}),
              };
              req.deferred.resolve(answer);
              await req.ownerDone;
              if (!isStale) {
                refTake(m, answer);
                refStripJoinState(m, req.provider, req.eventId);
                pushJoinMovedRead();
              }
            } else {
              const err = action.outcome === "invalid_request"
                ? new ApiError(400, "invalid", { code: "invalid_request" })
                : action.outcome === "not_found"
                  ? new ApiError(404, "not found", { code: "not_found" })
                  : new Error("join failed");
              req.deferred.reject(err);
              await req.ownerDone;
              if (!isStale && m.join) {
                if (action.outcome === "invalid_request" && req.input) {
                  m.join = req.beforeJoin;
                } else {
                  m.join = { ...m.join, phase: "failed", note: "request" };
                }
              }
            }
          } else if (req.kind === "join_poll") {
            const isStale = req.gen !== m.joinGen || m.join?.phase !== "waiting" || m.join.joinId !== req.joinId || m.join.cancelling;
            if (isStale) coverage.stalePollDropped++;
            if (action.outcome === "waiting" || action.outcome === "joined" || action.outcome === "failed" || action.outcome === "cancelled") {
              const answer: Partial<MeetingJoin> = {
                state: action.outcome,
                join_id: req.joinId as never,
                ...(action.outcome === "joined" ? { recording_id: `rec-p-${req.id}` as never } : {}),
              };
              req.deferred.resolve(answer);
              await req.ownerDone;
              if (!isStale) {
                refTake(m, answer);
                if (m.join?.phase !== "waiting") {
                  refStripJoinState(m, req.provider, req.eventId);
                  pushJoinMovedRead();
                }
              }
            } else {
              const err = action.outcome === "not_found"
                ? new ApiError(404, "not found", { code: "not_found" })
                : new Error("poll failed");
              req.deferred.reject(err);
              await req.ownerDone;
              if (!isStale && action.outcome === "not_found") {
                m.join = null;
                refStripJoinState(m, req.provider, req.eventId);
                pushJoinMovedRead();
              }
            }
          } else if (req.kind === "join_cancel") {
            const sameIdNewGen = req.gen !== m.joinGen && m.join?.joinId === req.joinId;
            if (action.outcome === "error") {
              if (sameIdNewGen) coverage.staleCancelAfterLeaveRejoinSameIdError++;
              if (sameIdNewGen && m.join?.cancelling) coverage.staleCancelWhileNewJoinCancellingSameIdError++;
              req.deferred.reject(new Error("delete failed"));
              await req.ownerDone;
              if (req.gen === m.joinGen && m.join?.joinId === req.joinId) {
                m.join = { ...m.join, cancelling: false };
              }
            } else if (action.outcome === "not_found") {
              if (sameIdNewGen) coverage.staleCancelAfterLeaveRejoinSameId404++;
              req.deferred.reject(new ApiError(404, "not found", { code: "not_found" }));
              await req.ownerDone;
              if (req.gen === m.joinGen && m.join?.joinId === req.joinId) {
                m.joinGen++;
                m.join = null;
                refStripJoinState(m, req.provider, req.eventId);
                pushJoinMovedRead();
              }
            } else if (action.outcome === "cancelled" || action.outcome === "joined" || action.outcome === "waiting" || action.outcome === "failed") {
              if (sameIdNewGen && action.outcome === "cancelled") coverage.staleCancelAfterLeaveRejoinSameIdOk++;
              if (sameIdNewGen && action.outcome === "joined") coverage.staleCancelAfterLeaveRejoinSameIdJoined++;
              const answer: Partial<MeetingJoin> = {
                state: action.outcome,
                join_id: req.joinId as never,
                ...(action.outcome === "joined" ? { recording_id: `rec-c-${req.id}` as never } : {}),
              };
              req.deferred.resolve(answer);
              await req.ownerDone;
              if (req.gen === m.joinGen && m.join?.joinId === req.joinId) {
                if (action.outcome === "joined") {
                  refTake(m, answer);
                  if (m.join) m.join = { ...m.join, note: "late" };
                  refStripJoinState(m, req.provider, req.eventId);
                  pushJoinMovedRead();
                } else if (action.outcome === "waiting") {
                  refTake(m, answer);
                } else {
                  m.joinGen++;
                  m.join = null;
                  refStripJoinState(m, req.provider, req.eventId);
                  pushJoinMovedRead();
                }
              }
            } else {
              throw new Error(`a join cancel cannot settle as ${action.outcome}`);
            }
          }
        }

        const actual = snapshotActual();
        const expected = snapshotModel(m);
        return { state: m, observed: { actual, expected, extraCalls: rawCalls.length } };
      },

      invariants({ observed, stateAfter }) {
        const problems: string[] = [];
        if (observed.extraCalls !== 0) {
          problems.push(`unexpected unconsumed API calls: ${observed.extraCalls}`);
        }
        if (JSON.stringify(observed.actual) !== JSON.stringify(observed.expected)) {
          problems.push(`state mismatch:\nactual:   ${JSON.stringify(observed.actual)}\nexpected: ${JSON.stringify(observed.expected)}`);
        }
        if (stateAfter.upcoming.state === "ready" && stateAfter.upcoming.pages > MAX_PAGES) {
          problems.push(`pages exceeded MAX_PAGES: ${stateAfter.upcoming.pages}`);
        }
        return problems;
      },
    };

    return runMbtAsync(model, seed, { steps: stepCount });
  }

  it("preserves live-state merging and joinGen/readGen fencing across deterministic seeded interleavings", async () => {
    const seeds = Array.from({ length: 200 }, (_, i) => 1001 + i);
    for (const seed of seeds) {
      const result = await runSeed(seed, 80);
      if (!result.ok) {
        const history = result.steps.map((s) => `${s.index}: ${JSON.stringify(s.action)}`).join("\n");
        expect.fail(`seed ${seed} failed at step ${result.violation?.stepIndex}: ${result.violation?.message}\n${history}`);
      }
    }

    // Anti-vacuity: verify every critical interleaving class was exercised across the seeded exploration.
    expect(coverage.readMoreOverlappedByGrantLink).toBeGreaterThan(0);
    expect(coverage.readMoreOverlappedByGrantUnavailable).toBeGreaterThan(0);
    expect(coverage.staleReadMoreOk).toBeGreaterThan(0);
    expect(coverage.staleReadMoreError).toBeGreaterThan(0);
    expect(coverage.staleReadMore404).toBeGreaterThan(0);
    expect(coverage.staleCancelAfterLeaveRejoinSameIdOk).toBeGreaterThan(0);
    expect(coverage.staleCancelAfterLeaveRejoinSameId404).toBeGreaterThan(0);
    expect(coverage.staleCancelAfterLeaveRejoinSameIdError).toBeGreaterThan(0);
    expect(coverage.staleCancelAfterLeaveRejoinSameIdJoined).toBeGreaterThan(0);
    expect(coverage.staleCancelWhileNewJoinCancellingSameIdError).toBeGreaterThan(0);
    expect(coverage.stalePollDropped).toBeGreaterThan(0);
    expect(coverage.duplicateReadMoreSuppressed).toBeGreaterThan(0);
    expect(coverage.duplicateGrantSuppressed).toBeGreaterThan(0);
    expect(coverage.duplicateCancelSuppressed).toBeGreaterThan(0);
    expect(coverage.duplicateJoinSuppressed).toBeGreaterThan(0);
    expect(coverage.joinMovedTriggeredRefreshDuringReadMore).toBeGreaterThan(0);
  });
});
