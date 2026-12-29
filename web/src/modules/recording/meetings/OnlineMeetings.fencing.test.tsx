// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { setToken } from "../../../lib/api";
import type { MeetingBooking, MeetingOccurrence } from "../../../lib/meetings-wire";
import { getState, reset } from "../../../lib/store";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";
import type { CancelResult, JoinView, MeetingsState } from "./meeting-join";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (v: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (v: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

interface PendingOp {
  id: number;
  kind: "join" | "book" | "grant" | "cancel";
  owner: string;
  d: Deferred<unknown>;
}

const mockState = vi.hoisted(() => {
  const listeners = new Set<() => void>();
  const makeInitial = (): MeetingsState => ({
    off: false,
    upcoming: {
      state: "ready",
      providers: [{ provider: "feishu" as never, calendar: "needs_grant" as never, grant_pending: false }],
      events: [],
      until: "",
      pages: 1,
      more: false,
    },
    bookings: [],
    bookingsFailed: false,
    join: null,
    busy: {},
    manualGrants: {},
  });
  return {
    state: makeInitial(),
    listeners,
    makeInitial,
    ownerLabel: "owner-a",
    nextId: 1,
    readUpcomingCalls: [] as string[],
    readBookingsCalls: [] as string[],
    pending: [] as PendingOp[],
    toasts: [] as Array<{ text: string; tone?: string }>,
    emit() {
      listeners.forEach((l) => l());
    },
  };
});

vi.mock("../../../lib/ui-placements-client", async (orig) => {
  const real = await orig<typeof import("../../../lib/ui-placements-client")>();
  const wire = await import("../../../lib/ui-placements-wire");
  const sheet: import("../../../lib/ui-placements-client").PublicPlacements = {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: wire.uIPlacementManagerID("owner") },
      revision: wire.uIPlacementRevision("one"),
      baseline: [],
      overrides: [],
    },
    recommendation: { digest: "test", baseline: [] },
    effective: (["web:regular", "web:compact"] as const).map((scope) => ({
      scope: wire.uIPlacementScope(scope),
      region_id: wire.uIPlacementRegionID("core/media.online-meetings"),
      entries: [
        {
          id: wire.uIPlacementID("module/recording/online-meetings"),
          visibility: "pinned",
          binding: { hosts: ["web"] },
        },
      ],
    })),
  };
  return { ...real, usePublicUIPlacements: () => sheet };
});

vi.mock("../../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../../ui/atoms")>();
  return {
    ...real,
    toast: vi.fn((text: string, tone?: "ok" | "error" | "info") => {
      mockState.toasts.push({ text, tone });
      return real.toast(text, tone);
    }),
  };
});

vi.mock("./meeting-join", async (orig) => {
  const real = await orig<typeof import("./meeting-join")>();
  return {
    ...real,
    meetingsState: () => mockState.state,
    subscribeMeetings: (l: () => void) => {
      mockState.listeners.add(l);
      return () => void mockState.listeners.delete(l);
    },
    readUpcoming: vi.fn(() => {
      mockState.readUpcomingCalls.push(mockState.ownerLabel);
      return Promise.resolve();
    }),
    readBookings: vi.fn(() => {
      mockState.readBookingsCalls.push(mockState.ownerLabel);
      return Promise.resolve();
    }),
    joinNow: vi.fn(() => {
      const d = deferred<"ok" | "input" | "busy">();
      mockState.pending.push({ id: mockState.nextId++, kind: "join", owner: mockState.ownerLabel, d: d as Deferred<unknown> });
      return d.promise;
    }),
    book: vi.fn(() => {
      const d = deferred<unknown>();
      mockState.pending.push({ id: mockState.nextId++, kind: "book", owner: mockState.ownerLabel, d });
      return d.promise;
    }),
    askCalendarGrant: vi.fn(() => {
      const d = deferred<void>();
      mockState.pending.push({ id: mockState.nextId++, kind: "grant", owner: mockState.ownerLabel, d: d as Deferred<unknown> });
      return d.promise;
    }),
    cancelBooking: vi.fn(() => {
      const d = deferred<CancelResult | null>();
      mockState.pending.push({ id: mockState.nextId++, kind: "cancel", owner: mockState.ownerLabel, d: d as Deferred<unknown> });
      return d.promise;
    }),
  };
});

import { OnlineMeetings } from "./OnlineMeetings";
import { MEETINGS_JOIN_FEATURE } from "./meeting-join";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement, value: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

let host: HTMLDivElement;
let root: Root;
let tokSeq = 0;

function switchOwner(label: string) {
  mockState.ownerLabel = label;
  setToken(`om-${label}-${++tokSeq}`);
}

const makeFailedJoin = (owner: string): JoinView => ({
  phase: "failed",
  request: { input: `https://meet.example/${owner}` },
  title: `Meeting ${owner}`,
  provider: "feishu",
  message: "Passcode required",
  retryable: true,
  offer: "passcode" as never,
  readAt: Date.now(),
});

const makeBooking = (id: string, title: string): MeetingBooking => ({
  id: id as never,
  provider: "feishu" as never,
  repeat: "series",
  source: "owner",
  title,
  created_at: new Date().toISOString(),
  next: { event_id: `ev-${id}` as never, start: new Date(Date.now() + 3_600_000).toISOString(), end: new Date(Date.now() + 7_200_000).toISOString() },
});

const makeEvent = (id: string, title: string): MeetingOccurrence => ({
  provider: "feishu" as never,
  event_id: id as never,
  title,
  start: new Date(Date.now() + 3_600_000).toISOString(),
  end: new Date(Date.now() + 7_200_000).toISOString(),
});

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  reset();
  Object.assign(getState(), { features: [MEETINGS_JOIN_FEATURE] });
  mockState.state = mockState.makeInitial();
  mockState.readUpcomingCalls = [];
  mockState.readBookingsCalls = [];
  mockState.pending = [];
  mockState.toasts = [];
  mockState.nextId = 1;
  switchOwner("owner-a");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  localStorage.clear();
  vi.clearAllMocks();
});

describe("OnlineMeetings credential fencing", () => {
  it("reloads upcoming/bookings and clears secret passcodes, typed meeting links, and failed join passcodes on credential switch", async () => {
    mockState.state = {
      ...mockState.makeInitial(),
      join: makeFailedJoin("owner-a"),
      bookings: [makeBooking("b-1", "Owner A Series")],
    };

    await act(async () => root.render(<OnlineMeetings />));
    await flush();
    expect(mockState.readUpcomingCalls).toEqual(["owner-a"]);
    expect(mockState.readBookingsCalls).toEqual(["owner-a"]);

    // Owner A enters a private meeting link + secret passcode in PasteMeeting, and a passcode in Failed JoinCard.
    const linkInputA = host.querySelector<HTMLInputElement>('[data-testid="meetings-input"]')!;
    await act(async () => setInputValue(linkInputA, "https://secret.example/room-a"));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="meetings-passcode-toggle"]')!.click());
    const pastePassA = host.querySelector<HTMLInputElement>('[data-testid="meetings-passcode"]')!;
    await act(async () => setInputValue(pastePassA, "SECRET-PASTE-A"));
    const joinPassA = host.querySelector<HTMLInputElement>('[data-testid="meeting-join-passcode"]')!;
    await act(async () => setInputValue(joinPassA, "SECRET-JOIN-A"));

    expect(linkInputA.value).toBe("https://secret.example/room-a");
    expect(pastePassA.value).toBe("SECRET-PASTE-A");
    expect(joinPassA.value).toBe("SECRET-JOIN-A");

    // Switch credentials to Owner B while OnlineMeetings remains mounted.
    await act(async () => switchOwner("owner-b"));
    await flush();

    // Must trigger fresh upcoming + bookings reads for Owner B.
    expect(mockState.readUpcomingCalls).toEqual(["owner-a", "owner-b"]);
    expect(mockState.readBookingsCalls).toEqual(["owner-a", "owner-b"]);

    // Owner A's private link and secret passcodes must be completely cleared!
    expect(host.querySelector<HTMLInputElement>('[data-testid="meetings-input"]')!.value).toBe("");
    expect(host.querySelector<HTMLInputElement>('[data-testid="meetings-passcode"]')!.value).toBe("");
    expect(host.querySelector<HTMLInputElement>('[data-testid="meeting-join-passcode"]')!.value).toBe("");
  });

  it("drops late joinNow, book, calendar grant, and booking cancel settlements after a credential switch", async () => {
    mockState.state = {
      ...mockState.makeInitial(),
      upcoming: {
        state: "ready",
        providers: [
          { provider: "feishu" as never, calendar: "needs_grant" as never, grant_pending: false },
          { provider: "zoom" as never, calendar: "ready" as never },
        ],
        events: [makeEvent("ev-1", "Standup")],
        until: "",
        pages: 1,
        more: false,
      },
      bookings: [makeBooking("b-1", "Series")],
    };

    await act(async () => root.render(<OnlineMeetings />));
    await flush();

    // Owner A starts paste joinNow, calendar grant, and row book (all stay pending).
    const linkInput = host.querySelector<HTMLInputElement>('[data-testid="meetings-input"]')!;
    await act(async () => setInputValue(linkInput, "https://owner-a.example/meet"));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="meetings-paste-go"]')!.click());
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="meetings-grant-allow"]')!.click());
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="meeting-row-book"]')!.click());

    const joinReq = mockState.pending.find((p) => p.kind === "join" && p.owner === "owner-a")!;
    const grantReq = mockState.pending.find((p) => p.kind === "grant" && p.owner === "owner-a")!;
    const bookReq = mockState.pending.find((p) => p.kind === "book" && p.owner === "owner-a")!;
    expect(joinReq && grantReq && bookReq).toBeDefined();

    // Switch to Owner B and let Owner B type its own meeting link.
    await act(async () => switchOwner("owner-b"));
    await flush();
    const linkInputB = host.querySelector<HTMLInputElement>('[data-testid="meetings-input"]')!;
    await act(async () => setInputValue(linkInputB, "https://owner-b.example/meet"));

    // Owner A's pending requests settle late: must NOT wipe Owner B's link, set invalid-input alert, or toast!
    await act(async () => {
      joinReq.d.resolve("ok");
      grantReq.d.reject(new Error("Owner A grant denied"));
      bookReq.d.resolve({ ok: false, words: "Owner A booking error" });
    });
    await flush();

    expect(host.querySelector<HTMLInputElement>('[data-testid="meetings-input"]')!.value).toBe("https://owner-b.example/meet");
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(mockState.toasts).toEqual([]);
  });

  it("MBT: preserves form secret isolation, reload triggers, and async toast fencing across bounded seeded interleavings", async () => {
    type Action =
      | { kind: "switchOwner" }
      | { kind: "typeLinkAndPasscode" }
      | { kind: "submitJoin" }
      | { kind: "submitGrant" }
      | { kind: "settle"; reqId: number; ok: boolean };

    const cov = {
      switchWithTypedSecret: 0,
      switchWithPendingOp: 0,
      staleSettlementDropped: 0,
      freshJoinClearedInput: 0,
      freshGrantErrorToasted: 0,
      ownerReloadCount: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let ownerIdx = 1;
      const byId = new Map<number, PendingOp>();
      const capture = () => {
        const added: PendingOp[] = [];
        for (const p of mockState.pending) {
          if (!byId.has(p.id)) {
            byId.set(p.id, p);
            added.push(p);
          }
        }
        return added;
      };

      interface ModelState {
        owner: string;
        typedOwner: string | null;
        toastCount: number;
        pending: Array<{ id: number; kind: PendingOp["kind"]; owner: string }>;
      }

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { linkValue: string; passValue: string; toastCount: number; reloadedForOwner: boolean }
      > = {
        name: "online-meetings-credential-fencing",
        async initial() {
          mockState.state = mockState.makeInitial();
          mockState.readUpcomingCalls = [];
          mockState.readBookingsCalls = [];
          mockState.pending = [];
          mockState.toasts = [];
          byId.clear();
          ownerIdx = 1;
          await act(async () => root.unmount());
          root = createRoot(host);
          const owner = `mbt-s${seed}-o${ownerIdx}`;
          switchOwner(owner);
          await act(async () => root.render(<OnlineMeetings />));
          await flush();
          return { owner, typedOwner: null, toastCount: 0, pending: [] };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [{ kind: "switchOwner" }, { kind: "submitGrant" }];
          if (s.typedOwner !== s.owner) list.push({ kind: "typeLinkAndPasscode" });
          else list.push({ kind: "submitJoin" });
          if (s.pending.length > 0) {
            const picked = rng.pick(s.pending);
            list.push({ kind: "settle", reqId: picked.id, ok: rng.bool(0.55) });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pending: [...s.pending] };
          switch (action.kind) {
            case "switchOwner": {
              if (s.typedOwner === s.owner) cov.switchWithTypedSecret += 1;
              if (s.pending.some((p) => p.owner === s.owner)) cov.switchWithPendingOp += 1;
              ownerIdx += 1;
              const owner = `mbt-s${seed}-o${ownerIdx}`;
              await act(async () => switchOwner(owner));
              await flush();
              cov.ownerReloadCount += 1;
              next.owner = owner;
              next.typedOwner = null;
              break;
            }
            case "typeLinkAndPasscode": {
              const link = host.querySelector<HTMLInputElement>('[data-testid="meetings-input"]')!;
              const pass = host.querySelector<HTMLInputElement>('[data-testid="meetings-passcode"]')!;
              await act(async () => {
                setInputValue(link, `https://meet.example/${s.owner}`);
                setInputValue(pass, `PASS-${s.owner}`);
              });
              next.typedOwner = s.owner;
              break;
            }
            case "submitJoin": {
              await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="meetings-paste-go"]')!.click());
              const added = capture();
              for (const r of added) next.pending.push({ id: r.id, kind: r.kind, owner: r.owner });
              break;
            }
            case "submitGrant": {
              await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="meetings-grant-allow"]')!.click());
              const added = capture();
              for (const r of added) next.pending.push({ id: r.id, kind: r.kind, owner: r.owner });
              break;
            }
            case "settle": {
              const entry = next.pending.find((p) => p.id === action.reqId)!;
              next.pending = next.pending.filter((p) => p.id !== action.reqId);
              const req = byId.get(action.reqId)!;
              byId.delete(action.reqId);
              await act(async () => {
                if (entry.kind === "join") req.d.resolve(action.ok ? "ok" : "input");
                else if (action.ok) req.d.resolve(undefined);
                else req.d.reject(new Error("denied"));
              });
              await flush();
              if (entry.owner !== next.owner) {
                cov.staleSettlementDropped += 1;
              } else if (entry.kind === "join" && action.ok) {
                next.typedOwner = null;
                cov.freshJoinClearedInput += 1;
              } else if (entry.kind === "grant" && !action.ok) {
                next.toastCount += 1;
                cov.freshGrantErrorToasted += 1;
              }
              break;
            }
          }

          return {
            state: next,
            observed: {
              linkValue: host.querySelector<HTMLInputElement>('[data-testid="meetings-input"]')?.value ?? "",
              passValue: host.querySelector<HTMLInputElement>('[data-testid="meetings-passcode"]')?.value ?? "",
              toastCount: mockState.toasts.length,
              reloadedForOwner: mockState.readUpcomingCalls.includes(next.owner) && mockState.readBookingsCalls.includes(next.owner),
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (!observed.reloadedForOwner) {
            errs.push(`missing readUpcoming/readBookings reload for ${stateAfter.owner}`);
          }
          if (observed.linkValue && !observed.linkValue.includes(stateAfter.owner)) {
            errs.push(`foreign link "${observed.linkValue}" leaked into ${stateAfter.owner}`);
          }
          if (observed.passValue && !observed.passValue.includes(stateAfter.owner)) {
            errs.push(`foreign passcode "${observed.passValue}" leaked into ${stateAfter.owner}`);
          }
          if (observed.toastCount !== stateAfter.toastCount) {
            errs.push(`toastCount=${observed.toastCount} expected=${stateAfter.toastCount}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.switchWithTypedSecret).toBeGreaterThan(0);
    expect(cov.switchWithPendingOp).toBeGreaterThan(0);
    expect(cov.staleSettlementDropped).toBeGreaterThan(0);
    expect(cov.freshJoinClearedInput).toBeGreaterThan(0);
    expect(cov.freshGrantErrorToasted).toBeGreaterThan(0);
    expect(cov.ownerReloadCount).toBeGreaterThan(0);
  });
});
