// @vitest-environment jsdom
// Credential-fencing and async state-machine regression tests for LiveRecording.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setToken } from "../../../lib/api";
import { runMbtAsync, type AsyncMbtModel } from "../../../test/mbt-engine";
import type { Recording } from "./recorder";

interface PendingStop {
  owner: string;
  recId: string;
  resolve: () => void;
}

const state = vi.hoisted(() => ({
  on: false,
  route: { name: "session" } as { name: string; base?: string },
  rec: null as Recording | null,
  to: [] as string[],
  finishCalls: [] as string[],
  pauseCalls: [] as Array<{ on: boolean; owner: string; recId: string }>,
  stopCalls: [] as Array<{ owner: string; recId: string }>,
  pendingStops: [] as PendingStop[],
  deferredStop: false,
  moduleListeners: new Set<() => void>(),
  routeListeners: new Set<() => void>(),
  recListeners: new Set<() => void>(),
}));

vi.mock("../../../core/module-host", async (orig) => {
  const real = await orig<typeof import("../../../core/module-host")>();
  const { useSyncExternalStore } = await import("react");
  return {
    ...real,
    moduleOn: () => state.on,
    useModuleStates: () =>
      useSyncExternalStore(
        (fn) => {
          state.moduleListeners.add(fn);
          return () => state.moduleListeners.delete(fn);
        },
        () => (state.on ? "on" : "off"),
        () => (state.on ? "on" : "off"),
      ),
  };
});

vi.mock("../../../lib/router", async (orig) => {
  const real = await orig<typeof import("../../../lib/router")>();
  const { useSyncExternalStore } = await import("react");
  return {
    ...real,
    navigate: (to: string) => void state.to.push(to),
    useRoute: () =>
      useSyncExternalStore(
        (fn) => {
          state.routeListeners.add(fn);
          return () => state.routeListeners.delete(fn);
        },
        () => state.route,
        () => state.route,
      ),
  };
});

vi.mock("./recorder", () => ({
  finishKeptMeetings: async () => {
    state.finishCalls.push(credentialOwner());
  },
  pauseRecording: (on: boolean) => {
    state.pauseCalls.push({ on, owner: credentialOwner(), recId: state.rec?.id ?? "" });
  },
  stopRecording: () => {
    const owner = credentialOwner();
    const recId = state.rec?.id ?? "";
    state.stopCalls.push({ owner, recId });
    if (!state.deferredStop) return Promise.resolve();
    return new Promise<void>((resolve) => {
      state.pendingStops.push({ owner, recId, resolve });
    });
  },
  keepRecording: () => {},
}));

vi.mock("./MeetingsPage", async () => {
  const { useSyncExternalStore } = await import("react");
  return {
    useRecording: () =>
      useSyncExternalStore(
        (fn) => {
          state.recListeners.add(fn);
          return () => state.recListeners.delete(fn);
        },
        () => state.rec,
        () => state.rec,
      ),
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeRec(id: string, phase: Recording["phase"] = "recording", withReminder = false): Recording {
  return {
    phase,
    id,
    title: `Meeting ${id}`,
    source: "mic",
    shared: false,
    screen: false,
    startedAt: 0,
    seconds: 120,
    lines: [],
    interim: null,
    link: "live",
    problem: null,
    error: null,
    bookmarks: [],
    reminder: withReminder ? { reason: "quiet", minutes: 15 } : null,
  };
}

function notifyAll() {
  for (const fn of state.moduleListeners) fn();
  for (const fn of state.routeListeners) fn();
  for (const fn of state.recListeners) fn();
}

function setTokenCrossTab(token: string) {
  localStorage.setItem("persona.token", token);
  window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: token, storageArea: localStorage }));
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  setToken("owner-a");
  state.on = false;
  state.route = { name: "session" };
  state.rec = makeRec("rec-1", "recording", false);
  state.to = [];
  state.finishCalls = [];
  state.pauseCalls = [];
  state.stopCalls = [];
  state.pendingStops = [];
  state.deferredStop = false;
  state.moduleListeners.clear();
  state.routeListeners.clear();
  state.recListeners.clear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
});

async function mountPanel(place: "sidebar" | "top" | "rail" = "sidebar") {
  const { LiveRecording } = await import("./LiveRecording");
  await act(async () => {
    root.render(<LiveRecording place={place} />);
  });
}

function confirmButton(): HTMLElement | null {
  return document.querySelector('[data-testid="meeting-live-end-confirm"]');
}

describe("LiveRecording credential fencing", () => {
  it("closes the End confirmation dialog and re-runs finishKeptMeetings on credential switches, recording swaps, and route hide", async () => {
    await mountPanel("sidebar");
    expect(state.finishCalls).toHaveLength(1);
    const ownerA = state.finishCalls[0]!;

    // Open the stop confirmation dialog under Owner A.
    act(() => (host.querySelector('[data-testid="meeting-live-end"]') as HTMLElement).click());
    expect(confirmButton()).not.toBeNull();

    // In-tab credential switch to Owner B must close the dialog and run finishKeptMeetings for Owner B.
    await act(async () => {
      setToken("owner-b");
    });
    expect(confirmButton()).toBeNull();
    expect(state.finishCalls).toHaveLength(2);
    expect(state.finishCalls[1]).not.toBe(ownerA);
    const ownerB = state.finishCalls[1]!;

    // Re-open dialog under Owner B for rec-1, then swap to rec-2: dialog must close immediately.
    act(() => (host.querySelector('[data-testid="meeting-live-end"]') as HTMLElement).click());
    expect(confirmButton()).not.toBeNull();
    await act(async () => {
      state.rec = makeRec("rec-2", "recording", false);
      notifyAll();
    });
    expect(confirmButton()).toBeNull();

    // Re-open dialog for rec-2, then switch credentials via cross-tab storage event: dialog closes & finishKeptMeetings re-runs.
    act(() => (host.querySelector('[data-testid="meeting-live-end"]') as HTMLElement).click());
    expect(confirmButton()).not.toBeNull();
    await act(async () => {
      setTokenCrossTab("owner-c");
    });
    expect(confirmButton()).toBeNull();
    expect(state.finishCalls).toHaveLength(3);
    expect(state.finishCalls[2]).not.toBe(ownerB);

    // Re-open dialog for rec-2, navigate onto the Meetings route (hides live panel), then return: dialog stays closed.
    act(() => (host.querySelector('[data-testid="meeting-live-end"]') as HTMLElement).click());
    expect(confirmButton()).not.toBeNull();
    await act(async () => {
      state.route = { name: "module", base: "meetings" };
      notifyAll();
    });
    expect(confirmButton()).toBeNull();
    await act(async () => {
      state.route = { name: "session" };
      notifyAll();
    });
    expect(confirmButton()).toBeNull();
  });

  it("drops stale confirm/pause actions after an unrendered credential flip and deduplicates rapid double-clicks on confirm", async () => {
    state.deferredStop = true;
    await mountPanel("sidebar");

    act(() => (host.querySelector('[data-testid="meeting-live-end"]') as HTMLElement).click());
    const confirm = confirmButton();
    expect(confirm).not.toBeNull();
    const pause = host.querySelector('button[aria-label]') as HTMLElement;
    expect(pause).not.toBeNull();

    // Simulate a cross-tab token write arriving in localStorage before the storage event re-renders React.
    localStorage.setItem("persona.token", "owner-b");
    await act(async () => {
      confirm!.click();
      pause.click();
    });
    expect(state.stopCalls).toHaveLength(0);
    expect(state.pauseCalls).toHaveLength(0);

    // Reconcile the storage event so the component updates to Owner B.
    await act(async () => {
      window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "owner-b", storageArea: localStorage }));
    });
    expect(confirmButton()).toBeNull();

    // Under Owner B, open the confirm dialog and fire two synchronous clicks while stopRecording is in flight.
    act(() => (host.querySelector('[data-testid="meeting-live-end"]') as HTMLElement).click());
    const confirmB = confirmButton()!;
    expect(confirmB).not.toBeNull();
    await act(async () => {
      confirmB.click();
      confirmB.click();
    });
    expect(state.stopCalls).toHaveLength(1);
    expect(state.stopCalls[0]).toEqual({ owner: credentialOwner(), recId: "rec-1" });

    // Switching to a new recording while rec-1's stop is still pending must not block confirming rec-2.
    await act(async () => {
      state.rec = makeRec("rec-2", "recording", false);
      notifyAll();
    });
    act(() => (host.querySelector('[data-testid="meeting-live-end"]') as HTMLElement).click());
    await act(async () => {
      confirmButton()!.click();
    });
    expect(state.stopCalls).toHaveLength(2);
    expect(state.stopCalls[1]).toEqual({ owner: credentialOwner(), recId: "rec-2" });

    // Resolve all pending stops cleanly.
    await act(async () => {
      while (state.pendingStops.length > 0) state.pendingStops.shift()!.resolve();
    });
  });

  it("preserves dialog scoping, credential fencing, and stop deduplication across 30 seeded interleavings", async () => {
    const tokens = ["mbt-a", "mbt-b", "mbt-c"] as const;
    const coverage = {
      openAsk: 0,
      confirmStop: 0,
      doubleClickDedup: 0,
      staleDrop: 0,
      switchInTab: 0,
      switchCrossTab: 0,
      swapRecording: 0,
      routeHide: 0,
      settleStop: 0,
    };

    type Action =
      | { type: "open-ask" }
      | { type: "confirm-stop"; doubleClick: boolean }
      | { type: "stale-confirm"; nextToken: string }
      | { type: "switch-in-tab"; token: string }
      | { type: "switch-cross-tab"; token: string }
      | { type: "swap-rec"; recId: string; phase: "recording" | "paused" | "ended" }
      | { type: "toggle-route" }
      | { type: "toggle-module" }
      | { type: "settle-stop" };

    interface ModelState {
      token: string;
      owner: string;
      recId: string;
      phase: "recording" | "paused" | "ended";
      onMeetingsRoute: boolean;
      moduleOn: boolean;
      askingScope: string | null;
      inFlightStopScope: string | null;
      expectedFinishCalls: number;
      expectedStopCalls: number;
    }

    interface Observed {
      dialogOpen: boolean;
      expectedDialogOpen: boolean;
      finishCalls: number;
      stopCalls: number;
      lastStopOwner: string | null;
      staleViolation: boolean;
    }

    const activeScopeOf = (s: Pick<ModelState, "owner" | "recId" | "phase" | "onMeetingsRoute">) =>
      !s.onMeetingsRoute && (s.phase === "recording" || s.phase === "paused") ? `${s.owner}:${s.recId}` : null;

    const model: AsyncMbtModel<ModelState, Action, Observed> = {
      name: "LiveRecording-credential-fencing",
      async initial() {
        act(() => root.unmount());
        host.remove();
        localStorage.clear();
        setToken(tokens[0]);
        state.on = false;
        state.route = { name: "session" };
        state.rec = makeRec("rec-1", "recording", true);
        state.to = [];
        state.finishCalls = [];
        state.pauseCalls = [];
        state.stopCalls = [];
        state.pendingStops = [];
        state.deferredStop = true;
        state.moduleListeners.clear();
        state.routeListeners.clear();
        state.recListeners.clear();
        host = document.createElement("div");
        document.body.appendChild(host);
        root = createRoot(host);
        await mountPanel("sidebar");
        return {
          token: tokens[0],
          owner: credentialOwner(),
          recId: "rec-1",
          phase: "recording",
          onMeetingsRoute: false,
          moduleOn: false,
          askingScope: null,
          inFlightStopScope: null,
          expectedFinishCalls: 1,
          expectedStopCalls: 0,
        };
      },
      actions(s, rng) {
        const list: Action[] = [];
        const active = activeScopeOf(s);
        const dialogOpen = Boolean(active && s.askingScope === active);
        const otherTokens = tokens.filter((tk) => tk !== s.token);
        if (active && !dialogOpen) {
          list.push({ type: "open-ask" });
        }
        if (dialogOpen) {
          list.push({ type: "confirm-stop", doubleClick: false });
          list.push({ type: "confirm-stop", doubleClick: true });
          list.push({ type: "stale-confirm", nextToken: rng.pick(otherTokens) });
        }
        list.push({ type: "switch-in-tab", token: rng.pick(otherTokens) });
        list.push({ type: "switch-cross-tab", token: rng.pick(otherTokens) });
        list.push({
          type: "swap-rec",
          recId: s.recId === "rec-1" ? "rec-2" : "rec-1",
          phase: rng.pick(["recording", "paused", "ended"] as const),
        });
        list.push({ type: "toggle-route" });
        list.push({ type: "toggle-module" });
        if (state.pendingStops.length > 0) {
          list.push({ type: "settle-stop" });
        }
        return list;
      },
      async step(prev, action) {
        const next: ModelState = { ...prev };
        let staleViolation = false;
        const stopsBefore = state.stopCalls.length;

        if (action.type === "open-ask") {
          coverage.openAsk++;
          const btn = (host.querySelector('[data-testid="meeting-live-end"]') ??
            host.querySelector('[data-testid="meeting-reminder-end"]')) as HTMLElement | null;
          if (btn) {
            await act(async () => {
              btn.click();
            });
            next.askingScope = activeScopeOf(next);
          }
        } else if (action.type === "confirm-stop") {
          const btn = confirmButton();
          if (btn) {
            const scope = activeScopeOf(next);
            const canStop = scope !== null && next.inFlightStopScope !== scope;
            if (action.doubleClick) coverage.doubleClickDedup++;
            coverage.confirmStop++;
            await act(async () => {
              btn.click();
              if (action.doubleClick) btn.click();
            });
            next.askingScope = null;
            if (canStop) {
              next.expectedStopCalls += 1;
              next.inFlightStopScope = scope;
            }
          }
        } else if (action.type === "stale-confirm") {
          const btn = confirmButton();
          if (btn) {
            coverage.staleDrop++;
            localStorage.setItem("persona.token", action.nextToken);
            await act(async () => {
              btn.click();
            });
            if (state.stopCalls.length !== stopsBefore) staleViolation = true;
            await act(async () => {
              window.dispatchEvent(
                new StorageEvent("storage", {
                  key: "persona.token",
                  newValue: action.nextToken,
                  storageArea: localStorage,
                }),
              );
            });
            next.token = action.nextToken;
            next.owner = credentialOwner();
            next.askingScope = null;
            next.inFlightStopScope = null;
            next.expectedFinishCalls += 1;
          }
        } else if (action.type === "switch-in-tab") {
          coverage.switchInTab++;
          await act(async () => {
            setToken(action.token);
          });
          next.token = action.token;
          next.owner = credentialOwner();
          next.askingScope = null;
          next.inFlightStopScope = null;
          next.expectedFinishCalls += 1;
        } else if (action.type === "switch-cross-tab") {
          coverage.switchCrossTab++;
          await act(async () => {
            setTokenCrossTab(action.token);
          });
          next.token = action.token;
          next.owner = credentialOwner();
          next.askingScope = null;
          next.inFlightStopScope = null;
          next.expectedFinishCalls += 1;
        } else if (action.type === "swap-rec") {
          coverage.swapRecording++;
          await act(async () => {
            state.rec = makeRec(action.recId, action.phase, true);
            notifyAll();
          });
          next.recId = action.recId;
          next.phase = action.phase;
          const active = activeScopeOf(next);
          if (next.askingScope !== active) next.askingScope = null;
          if (next.inFlightStopScope !== active) next.inFlightStopScope = null;
        } else if (action.type === "toggle-route") {
          next.onMeetingsRoute = !next.onMeetingsRoute;
          if (next.onMeetingsRoute) coverage.routeHide++;
          await act(async () => {
            state.route = next.onMeetingsRoute ? { name: "module", base: "meetings" } : { name: "session" };
            notifyAll();
          });
          const active = activeScopeOf(next);
          if (next.askingScope !== active) next.askingScope = null;
          if (next.inFlightStopScope !== active) next.inFlightStopScope = null;
        } else if (action.type === "toggle-module") {
          next.moduleOn = !next.moduleOn;
          await act(async () => {
            state.on = next.moduleOn;
            notifyAll();
          });
        } else if (action.type === "settle-stop") {
          coverage.settleStop++;
          const pending = state.pendingStops.shift();
          if (pending) {
            await act(async () => {
              pending.resolve();
            });
            const settledScope = `${pending.owner}:${pending.recId}`;
            if (next.inFlightStopScope === settledScope) next.inFlightStopScope = null;
          }
        }

        const expectedDialogOpen = Boolean(activeScopeOf(next) && next.askingScope === activeScopeOf(next));
        const observed: Observed = {
          dialogOpen: confirmButton() !== null,
          expectedDialogOpen,
          finishCalls: state.finishCalls.length,
          stopCalls: state.stopCalls.length,
          lastStopOwner: state.stopCalls.at(-1)?.owner ?? null,
          staleViolation,
        };
        return { state: next, observed };
      },
      invariants({ stateAfter, observed }) {
        const errors: string[] = [];
        if (observed.dialogOpen !== observed.expectedDialogOpen) {
          errors.push(`dialogOpen=${observed.dialogOpen} expected=${observed.expectedDialogOpen}`);
        }
        if (observed.finishCalls !== stateAfter.expectedFinishCalls) {
          errors.push(`finishCalls=${observed.finishCalls} expected=${stateAfter.expectedFinishCalls}`);
        }
        if (observed.stopCalls !== stateAfter.expectedStopCalls) {
          errors.push(`stopCalls=${observed.stopCalls} expected=${stateAfter.expectedStopCalls}`);
        }
        if (observed.staleViolation) {
          errors.push("stale confirm fired stopRecording after credential flip");
        }
        return errors;
      },
    };

    for (let seed = 1; seed <= 30; seed++) {
      const res = await runMbtAsync(model, seed, { steps: 25 });
      expect(res.ok, res.violation ? `seed ${seed}: ${res.violation.message}` : undefined).toBe(true);
    }

    // Anti-vacuity coverage assertions.
    expect(coverage.openAsk).toBeGreaterThan(0);
    expect(coverage.confirmStop).toBeGreaterThan(0);
    expect(coverage.doubleClickDedup).toBeGreaterThan(0);
    expect(coverage.staleDrop).toBeGreaterThan(0);
    expect(coverage.switchInTab).toBeGreaterThan(0);
    expect(coverage.switchCrossTab).toBeGreaterThan(0);
    expect(coverage.swapRecording).toBeGreaterThan(0);
    expect(coverage.routeHide).toBeGreaterThan(0);
    expect(coverage.settleStop).toBeGreaterThan(0);
  });
});
