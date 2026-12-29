// @vitest-environment jsdom
// Credential-fencing and PiP lifecycle regression tests for voice/outside.ts.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { resetDesktopLive } from "../../lib/desktop-live";
import type { DesktopLive, DesktopLiveAction } from "../../lib/desktop-types";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";

const lead = vi.hoisted(() => ({ text: "" }));
vi.mock("../../lib/attention-signals", () => ({
  setTitleLead: (s: string) => {
    lead.text = s;
  },
}));
vi.mock("../../i18n", async (orig) => ({
  ...(await orig<typeof import("../../i18n")>()),
  t: (k: string, a?: Record<string, string>) => (a ? `${k} ${Object.values(a).join(" ")}` : k),
}));

const pip = vi.hoisted(() => ({
  mounted: 0,
  unmounted: 0,
  liveMounts: 0,
  doubleUnmounts: 0,
  mountsByLabel: [] as string[],
}));

vi.mock("./chat/PipCall", () => ({
  mountPipCall: (_w: Window, o: { label: string }) => {
    pip.mounted++;
    pip.liveMounts++;
    pip.mountsByLabel.push(o.label);
    let done = false;
    return () => {
      if (done) {
        pip.doubleUnmounts++;
        return;
      }
      done = true;
      pip.unmounted++;
      pip.liveMounts--;
    };
  },
}));

import { openCallPip, showOutside } from "./outside";

interface FakePipWindow {
  closed: boolean;
  close: ReturnType<typeof vi.fn>;
  document: {
    head: { append: ReturnType<typeof vi.fn> };
    documentElement: { setAttribute: ReturnType<typeof vi.fn> };
    title: string;
  };
  addEventListener: (type: string, fn: () => void, opts?: { once?: boolean }) => void;
  firePageHide: () => void;
}

function makePipWindow(firePageHideOnClose = false): FakePipWindow {
  const pageHideListeners: Array<{ fn: () => void; once: boolean }> = [];
  const win: FakePipWindow = {
    closed: false,
    close: vi.fn(() => {
      if (win.closed) return;
      win.closed = true;
      if (firePageHideOnClose) win.firePageHide();
    }),
    document: {
      head: { append: vi.fn() },
      documentElement: { setAttribute: vi.fn() },
      title: "",
    },
    addEventListener(type: string, fn: () => void, opts?: { once?: boolean }) {
      if (type === "pagehide") pageHideListeners.push({ fn, once: Boolean(opts?.once) });
    },
    firePageHide() {
      const copy = pageHideListeners.splice(0);
      for (const entry of copy) {
        entry.fn();
        if (!entry.once) pageHideListeners.push(entry);
      }
    },
  };
  return win;
}

type Handler = (() => void) | null;
function makeMediaSession() {
  const handlers = new Map<string, Handler>();
  return {
    handlers,
    metadata: null as { init?: { title: string; artist: string } } | null,
    mic: [] as boolean[],
    setActionHandler(action: string, h: Handler) {
      handlers.set(action, h);
    },
    setMicrophoneActive(on: boolean) {
      this.mic.push(on);
    },
  };
}

interface FakeCall {
  owner: string;
  label: string;
  muted: boolean;
  mutedCalls: Array<{ muted: boolean; actualOwner: string }>;
  endCalls: Array<{ actualOwner: string }>;
  call: { getSnapshot: () => { muted: boolean }; setMuted: (m: boolean) => void };
  end: () => void;
}

function makeFakeCall(owner: string, label: string): FakeCall {
  const fake: FakeCall = {
    owner,
    label,
    muted: false,
    mutedCalls: [],
    endCalls: [],
    call: {
      getSnapshot: () => ({ muted: fake.muted }),
      setMuted: (m: boolean) => {
        fake.muted = m;
        fake.mutedCalls.push({ muted: m, actualOwner: credentialOwner() });
      },
    },
    end: () => {
      fake.endCalls.push({ actualOwner: credentialOwner() });
    },
  };
  return fake;
}

function setTokenCrossTab(token: string) {
  localStorage.setItem("persona.token", token);
  window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: token, storageArea: localStorage }));
}

let ms: ReturnType<typeof makeMediaSession>;
let desktopLive: DesktopLive | null;
let desktopAction: ((action: DesktopLiveAction) => void) | null;
let pendingWindows: Array<{ win: FakePipWindow; resolve: (w: FakePipWindow) => void; owner: string }>;
let requestWindowMock: ReturnType<typeof vi.fn>;

async function flushMicrotasks(rounds = 8) {
  await vi.dynamicImportSettled();
  for (let i = 0; i < rounds; i++) await Promise.resolve();
}

beforeEach(() => {
  localStorage.clear();
  setToken("owner-a");
  resetDesktopLive();
  lead.text = "";
  pip.mounted = 0;
  pip.unmounted = 0;
  pip.liveMounts = 0;
  pip.doubleUnmounts = 0;
  pip.mountsByLabel = [];
  desktopLive = null;
  desktopAction = null;
  pendingWindows = [];

  ms = makeMediaSession();
  Object.defineProperty(navigator, "mediaSession", { configurable: true, value: ms });
  vi.stubGlobal(
    "MediaMetadata",
    class {
      constructor(readonly init: { title: string; artist: string }) {}
    },
  );
  (window as unknown as { personaDesktop?: unknown }).personaDesktop = {
    setLive: (live: DesktopLive) => {
      desktopLive = live;
    },
    onLiveAction: (cb: (action: DesktopLiveAction) => void) => {
      desktopAction = cb;
    },
  };
  requestWindowMock = vi.fn(() => {
    const win = makePipWindow(false);
    return new Promise<FakePipWindow>((resolve) => {
      pendingWindows.push({ win, resolve, owner: credentialOwner() });
    });
  });
  (window as unknown as { documentPictureInPicture?: unknown }).documentPictureInPicture = {
    requestWindow: requestWindowMock,
  };
});

afterEach(() => {
  showOutside(null);
  resetDesktopLive();
  delete (window as unknown as { personaDesktop?: unknown }).personaDesktop;
  delete (window as unknown as { documentPictureInPicture?: unknown }).documentPictureInPicture;
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("voice/outside PiP lifecycle and credential fencing", () => {
  it("unmounts PipCall exactly once on closeCallPip (with or without pagehide) and clears all outside surfaces on credential switch", async () => {
    vi.useFakeTimers();
    try {
      const ownerA = credentialOwner();
      const callA = makeFakeCall(ownerA, "Secret A Call");
      showOutside({ call: callA.call as never, label: callA.label, since: Date.now(), end: callA.end });
      expect(lead.text).toMatch(/^● /);
      expect(ms.metadata?.init?.title).toBe("Secret A Call");
      expect(desktopLive?.call?.name).toBe("Secret A Call");

      // Open PiP (browser window does NOT fire pagehide on close).
      openCallPip();
      expect(pendingWindows).toHaveLength(1);
      const first = pendingWindows.shift()!;
      first.resolve(first.win);
      await flushMicrotasks();
      expect(pip.mounted).toBe(1);
      expect(pip.liveMounts).toBe(1);

      // In-tab credential switch must immediately unmount PipCall, close PiP, stop clock, and clear MediaSession + desktop tray.
      setToken("owner-b");
      expect(first.win.close).toHaveBeenCalledTimes(1);
      expect(pip.unmounted).toBe(1);
      expect(pip.liveMounts).toBe(0);
      expect(pip.doubleUnmounts).toBe(0);
      expect(lead.text).toBe("");
      expect(ms.metadata).toBeNull();
      expect(desktopLive?.call).toBeUndefined();

      // Advancing timers after switch must not re-populate Owner A's tab title.
      vi.advanceTimersByTime(5000);
      expect(lead.text).toBe("");

      // Even if a late pagehide arrives on the closed PiP window, unmount must not run twice.
      first.win.firePageHide();
      expect(pip.unmounted).toBe(1);
      expect(pip.doubleUnmounts).toBe(0);

      // Under Owner B, test a window whose close() synchronously dispatches pagehide, closed by cross-tab storage event.
      requestWindowMock.mockImplementationOnce(() => {
        const win = makePipWindow(true);
        return new Promise<FakePipWindow>((resolve) => {
          pendingWindows.push({ win, resolve, owner: credentialOwner() });
        });
      });
      const ownerB = credentialOwner();
      const callB = makeFakeCall(ownerB, "Owner B Call");
      showOutside({ call: callB.call as never, label: callB.label, since: Date.now(), end: callB.end });
      openCallPip();
      const second = pendingWindows.shift()!;
      second.resolve(second.win);
      await flushMicrotasks();
      expect(pip.mounted).toBe(2);
      expect(pip.liveMounts).toBe(1);

      setTokenCrossTab("owner-c");
      expect(second.win.close).toHaveBeenCalledTimes(1);
      expect(pip.unmounted).toBe(2);
      expect(pip.liveMounts).toBe(0);
      expect(pip.doubleUnmounts).toBe(0);
      expect(lead.text).toBe("");
      expect(ms.metadata).toBeNull();
      expect(desktopLive?.call).toBeUndefined();
    } finally {
      vi.useRealTimers();
    }
  });

  it("aborts in-flight openCallPip on credential switch and drops stale MediaSession/desktop actions after an unrendered token flip", async () => {
    const ownerA = credentialOwner();
    const callA = makeFakeCall(ownerA, "Owner A Call");
    showOutside({ call: callA.call as never, label: callA.label, since: Date.now(), end: callA.end });

    // Start opening PiP under Owner A, then switch credentials before requestWindow resolves.
    openCallPip();
    expect(pendingWindows).toHaveLength(1);
    const pendingA = pendingWindows.shift()!;
    setPairedToken("owner-a"); // same token, new paired epoch -> new credential owner!

    // Start a new call + PiP under Owner B.
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);
    const callB = makeFakeCall(ownerB, "Owner B Call");
    showOutside({ call: callB.call as never, label: callB.label, since: Date.now(), end: callB.end });
    openCallPip();
    expect(pendingWindows).toHaveLength(1);
    const pendingB = pendingWindows.shift()!;

    // Owner A's stale requestWindow resolves late: must close without copying styles or mounting PipCall.
    pendingA.resolve(pendingA.win);
    await flushMicrotasks();
    expect(pendingA.win.close).toHaveBeenCalledTimes(1);
    expect(pendingA.win.document.title).toBe("");
    expect(pip.mounted).toBe(0);

    // Owner B's window resolves cleanly.
    pendingB.resolve(pendingB.win);
    await flushMicrotasks();
    expect(pip.mounted).toBe(1);
    expect(pendingB.win.document.title).toBe("Owner B Call");

    // Simulate another tab overwriting persona.token in localStorage BEFORE the storage event arrives.
    const hangupHandler = ms.handlers.get("hangup")!;
    const toggleMicHandler = ms.handlers.get("togglemicrophone")!;
    expect(hangupHandler).toBeTypeOf("function");
    expect(toggleMicHandler).toBeTypeOf("function");

    localStorage.setItem("persona.token", "owner-c");
    hangupHandler();
    toggleMicHandler();
    desktopAction?.("mute");
    desktopAction?.("hang-up");

    // None of the stale external actions may reach Owner B's call, and surfaces must have been torn down.
    expect(callB.endCalls).toHaveLength(0);
    expect(callB.mutedCalls).toHaveLength(0);
    expect(pendingB.win.close).toHaveBeenCalledTimes(1);
    expect(pip.liveMounts).toBe(0);
    expect(lead.text).toBe("");
    expect(ms.metadata).toBeNull();
  });

  it("does not republish a stale call when showOutside() runs after a silent cross-tab credential switch before storage arrives", async () => {
    vi.useFakeTimers();
    try {
      const ownerA = credentialOwner();
      const callA = makeFakeCall(ownerA, "Secret A Call");
      showOutside({ call: callA.call as never, label: callA.label, since: Date.now(), end: callA.end });
      openCallPip();
      const winA = pendingWindows.shift()!;
      winA.resolve(winA.win);
      await flushMicrotasks();
      expect(pip.liveMounts).toBe(1);
      expect(lead.text).toMatch(/^● /);
      expect(ms.metadata?.init?.title).toBe("Secret A Call");
      expect(desktopLive?.call?.name).toBe("Secret A Call");

      // Another tab switches credentials in localStorage BEFORE the storage event arrives in this tab.
      localStorage.setItem("persona.token", "owner-b");

      // A voice snapshot reaches showOutside() before the queued storage event: credentialOwner() synchronously
      // emits the credential change, and showOutside() must keep all surfaces torn down instead of republishing callA.
      callA.muted = true;
      showOutside({ call: callA.call as never, label: callA.label, since: Date.now(), end: callA.end });

      expect(winA.win.close).toHaveBeenCalledTimes(1);
      expect(pip.liveMounts).toBe(0);
      expect(pip.doubleUnmounts).toBe(0);
      expect(lead.text).toBe("");
      expect(ms.metadata).toBeNull();
      expect(desktopLive?.call).toBeUndefined();

      // Delivering the queued storage event and advancing the clock must keep all surfaces cleared.
      window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "owner-b", storageArea: localStorage }));
      vi.advanceTimersByTime(5000);
      expect(lead.text).toBe("");
      expect(ms.metadata).toBeNull();
      expect(desktopLive?.call).toBeUndefined();

      // Re-invoking showOutside() later for the retired call (with or without explicit authOwner) stays dropped.
      showOutside({ call: callA.call as never, label: callA.label, since: Date.now(), end: callA.end });
      showOutside({ call: callA.call as never, authOwner: ownerA, label: callA.label, since: Date.now(), end: callA.end });
      expect(lead.text).toBe("");
      expect(ms.metadata).toBeNull();
      expect(desktopLive?.call).toBeUndefined();
    } finally {
      vi.useRealTimers();
    }
  });

  it("ignores stale showOutside() calls without clobbering a newer credential owner's active call and PiP", async () => {
    const ownerA = credentialOwner();
    const callA = makeFakeCall(ownerA, "Owner A Call");
    showOutside({ call: callA.call as never, authOwner: ownerA, label: callA.label, since: Date.now(), end: callA.end });

    setToken("owner-b");
    const ownerB = credentialOwner();
    const callB = makeFakeCall(ownerB, "Owner B Call");
    showOutside({ call: callB.call as never, authOwner: ownerB, label: callB.label, since: Date.now(), end: callB.end });
    openCallPip();
    const winB = pendingWindows.shift()!;
    winB.resolve(winB.win);
    await flushMicrotasks();
    expect(pip.liveMounts).toBe(1);

    // Stale calls from Owner A (both previously seen and newly constructed with stale authOwner) must be ignored
    // without disrupting Owner B's live outside surfaces or PiP window.
    const unseenStaleA = makeFakeCall(ownerA, "Late Unseen A Call");
    showOutside({ call: callA.call as never, label: callA.label, since: Date.now(), end: callA.end });
    showOutside({ call: callA.call as never, authOwner: ownerA, label: callA.label, since: Date.now(), end: callA.end });
    showOutside({ call: unseenStaleA.call as never, authOwner: ownerA, label: unseenStaleA.label, since: Date.now(), end: unseenStaleA.end });

    expect(ms.metadata?.init?.title).toBe("Owner B Call");
    expect(desktopLive?.call?.name).toBe("Owner B Call");
    expect(lead.text).toMatch(/^● /);
    expect(winB.win.close).not.toHaveBeenCalled();
    expect(pip.liveMounts).toBe(1);
    expect(pip.doubleUnmounts).toBe(0);
  });

  it("maintains PiP mount accounting and credential isolation across 30 seeded interleavings", async () => {
    const tokens = ["mbt-a", "mbt-b", "mbt-c"] as const;
    const coverage = {
      showCall: 0,
      clearCall: 0,
      openPip: 0,
      resolveCurrentPip: 0,
      resolveStalePip: 0,
      userClosePip: 0,
      switchInTab: 0,
      switchCrossTab: 0,
      staleExternalAction: 0,
      validExternalAction: 0,
      silentSwitchRepublish: 0,
      lateStaleShow: 0,
    };

    type Action =
      | { type: "show-call" }
      | { type: "clear-call" }
      | { type: "open-pip" }
      | { type: "resolve-pip"; index: number }
      | { type: "user-close-pip" }
      | { type: "switch-in-tab"; token: string }
      | { type: "switch-cross-tab"; token: string }
      | { type: "valid-action" }
      | { type: "stale-action"; nextToken: string }
      | { type: "silent-switch-republish"; nextToken: string; withOwner: boolean }
      | { type: "late-stale-show"; callIndex: number; withOwner: boolean };

    interface ModelState {
      token: string;
      owner: string;
      callSeq: number;
      activeCall: FakeCall | null;
      openWin: FakePipWindow | null;
      pipOpening: boolean;
      allCalls: FakeCall[];
    }

    interface Observed {
      liveMounts: number;
      doubleUnmounts: number;
      leadEmpty: boolean;
      mediaCleared: boolean;
      mediaTitle: string | null;
      desktopCleared: boolean;
      desktopName: string | null;
      staleCallMutation: boolean;
      mountedStalePip: boolean;
    }

    const model: AsyncMbtModel<ModelState, Action, Observed> = {
      name: "voice-outside-pip-credential-fencing",
      async initial() {
        showOutside(null);
        resetDesktopLive();
        localStorage.clear();
        setToken(tokens[0]);
        lead.text = "";
        pip.mounted = 0;
        pip.unmounted = 0;
        pip.liveMounts = 0;
        pip.doubleUnmounts = 0;
        pip.mountsByLabel = [];
        pendingWindows = [];
        desktopLive = null;
        return {
          token: tokens[0],
          owner: credentialOwner(),
          callSeq: 0,
          activeCall: null,
          openWin: null,
          pipOpening: false,
          allCalls: [],
        };
      },
      actions(s, rng) {
        const list: Action[] = [];
        const others = tokens.filter((tk) => tk !== s.token);
        if (!s.activeCall) {
          list.push({ type: "show-call" }, { type: "show-call" });
        } else {
          list.push({ type: "show-call" });
          list.push({ type: "clear-call" });
          list.push({ type: "valid-action" });
          list.push({ type: "stale-action", nextToken: rng.pick(others) });
          list.push({ type: "silent-switch-republish", nextToken: rng.pick(others), withOwner: rng.bool() });
          if (!s.openWin && !s.pipOpening) {
            list.push({ type: "open-pip" }, { type: "open-pip" }, { type: "open-pip" });
          }
        }
        const staleIndices = s.allCalls.map((c, i) => (c.owner !== s.owner ? i : -1)).filter((i) => i >= 0);
        if (staleIndices.length > 0) {
          list.push({ type: "late-stale-show", callIndex: rng.pick(staleIndices), withOwner: rng.bool() });
        }
        if (pendingWindows.length > 0) {
          list.push(
            { type: "resolve-pip", index: rng.int(pendingWindows.length) },
            { type: "resolve-pip", index: rng.int(pendingWindows.length) },
            { type: "resolve-pip", index: rng.int(pendingWindows.length) },
          );
        }
        if (s.openWin && !s.openWin.closed) {
          list.push({ type: "user-close-pip" }, { type: "user-close-pip" }, { type: "user-close-pip" });
        }
        list.push({ type: "switch-in-tab", token: rng.pick(others) });
        list.push({ type: "switch-cross-tab", token: rng.pick(others) });
        return list;
      },
      async step(prev, action) {
        const next: ModelState = { ...prev, allCalls: [...prev.allCalls] };
        let mountedStalePip = false;

        if (action.type === "show-call") {
          coverage.showCall++;
          next.callSeq++;
          const c = makeFakeCall(next.owner, `Call-${next.owner}-${next.callSeq}`);
          next.activeCall = c;
          next.allCalls.push(c);
          next.openWin = null;
          next.pipOpening = false;
          showOutside({ call: c.call as never, label: c.label, since: Date.now(), end: c.end });
        } else if (action.type === "clear-call") {
          coverage.clearCall++;
          next.activeCall = null;
          next.openWin = null;
          next.pipOpening = false;
          showOutside(null);
        } else if (action.type === "open-pip") {
          coverage.openPip++;
          const before = pendingWindows.length;
          openCallPip();
          if (pendingWindows.length > before) next.pipOpening = true;
        } else if (action.type === "resolve-pip") {
          const entry = pendingWindows.splice(action.index, 1)[0];
          if (entry) {
            const mountedBefore = pip.mounted;
            const isCurrent = Boolean(next.activeCall && next.pipOpening && entry.owner === next.owner && pendingWindows.length === 0);
            entry.resolve(entry.win);
            await flushMicrotasks();
            if (pip.mounted > mountedBefore) {
              if (!next.activeCall || entry.owner !== next.owner) {
                mountedStalePip = true;
              } else {
                coverage.resolveCurrentPip++;
                next.openWin = entry.win;
                next.pipOpening = false;
              }
            } else {
              if (isCurrent) next.pipOpening = false;
              coverage.resolveStalePip++;
            }
          }
        } else if (action.type === "user-close-pip") {
          coverage.userClosePip++;
          if (next.openWin) {
            next.openWin.closed = true;
            next.openWin.firePageHide();
            next.openWin = null;
          }
        } else if (action.type === "switch-in-tab") {
          coverage.switchInTab++;
          setToken(action.token);
          next.token = action.token;
          next.owner = credentialOwner();
          next.activeCall = null;
          next.openWin = null;
          next.pipOpening = false;
        } else if (action.type === "switch-cross-tab") {
          coverage.switchCrossTab++;
          setTokenCrossTab(action.token);
          next.token = action.token;
          next.owner = credentialOwner();
          next.activeCall = null;
          next.openWin = null;
          next.pipOpening = false;
        } else if (action.type === "valid-action") {
          coverage.validExternalAction++;
          ms.handlers.get("togglemicrophone")?.();
        } else if (action.type === "stale-action") {
          coverage.staleExternalAction++;
          const hangup = ms.handlers.get("hangup");
          localStorage.setItem("persona.token", action.nextToken);
          hangup?.();
          desktopAction?.("mute");
          window.dispatchEvent(
            new StorageEvent("storage", {
              key: "persona.token",
              newValue: action.nextToken,
              storageArea: localStorage,
            }),
          );
          next.token = action.nextToken;
          next.owner = credentialOwner();
          next.activeCall = null;
          next.openWin = null;
          next.pipOpening = false;
        } else if (action.type === "silent-switch-republish") {
          coverage.silentSwitchRepublish++;
          const staleCall = next.activeCall!;
          localStorage.setItem("persona.token", action.nextToken);
          showOutside({
            call: staleCall.call as never,
            ...(action.withOwner ? { authOwner: staleCall.owner } : {}),
            label: staleCall.label,
            since: Date.now(),
            end: staleCall.end,
          });
          window.dispatchEvent(
            new StorageEvent("storage", {
              key: "persona.token",
              newValue: action.nextToken,
              storageArea: localStorage,
            }),
          );
          next.token = action.nextToken;
          next.owner = credentialOwner();
          next.activeCall = null;
          next.openWin = null;
          next.pipOpening = false;
        } else if (action.type === "late-stale-show") {
          coverage.lateStaleShow++;
          const staleCall = next.allCalls[action.callIndex]!;
          showOutside({
            call: staleCall.call as never,
            ...(action.withOwner ? { authOwner: staleCall.owner } : {}),
            label: staleCall.label,
            since: Date.now(),
            end: staleCall.end,
          });
        }

        const staleCallMutation = next.allCalls.some(
          (c) =>
            c.endCalls.some((e) => e.actualOwner !== c.owner) ||
            c.mutedCalls.some((m) => m.actualOwner !== c.owner),
        );
        const observed: Observed = {
          liveMounts: pip.liveMounts,
          doubleUnmounts: pip.doubleUnmounts,
          leadEmpty: lead.text === "",
          mediaCleared: ms.metadata === null,
          mediaTitle: ms.metadata?.init?.title ?? null,
          desktopCleared: desktopLive?.call === undefined,
          desktopName: desktopLive?.call?.name ?? null,
          staleCallMutation,
          mountedStalePip,
        };
        return { state: next, observed };
      },
      invariants({ stateAfter, observed }) {
        const errors: string[] = [];
        const expectedMounts = stateAfter.openWin ? 1 : 0;
        if (observed.liveMounts !== expectedMounts) {
          errors.push(`liveMounts=${observed.liveMounts} expected=${expectedMounts}`);
        }
        if (observed.doubleUnmounts > 0) {
          errors.push(`doubleUnmounts=${observed.doubleUnmounts}`);
        }
        if (observed.staleCallMutation) {
          errors.push("stale external action mutated a call from a previous credential owner");
        }
        if (observed.mountedStalePip) {
          errors.push("late PiP window mounted after call cleared or credential switched");
        }
        if (!stateAfter.activeCall) {
          if (!observed.leadEmpty) errors.push("tab title lead not cleared");
          if (!observed.mediaCleared) errors.push("MediaSession metadata not cleared");
          if (!observed.desktopCleared) errors.push("desktop live call not cleared");
        } else {
          if (observed.mediaTitle !== stateAfter.activeCall.label) {
            errors.push(`mediaTitle=${String(observed.mediaTitle)} expected=${stateAfter.activeCall.label}`);
          }
          if (observed.desktopName !== stateAfter.activeCall.label) {
            errors.push(`desktopName=${String(observed.desktopName)} expected=${stateAfter.activeCall.label}`);
          }
        }
        return errors;
      },
    };

    for (let seed = 1; seed <= 30; seed++) {
      const res = await runMbtAsync(model, seed, { steps: 25 });
      expect(res.ok, res.violation ? `seed ${seed}: ${res.violation.message}` : undefined).toBe(true);
    }

    // Drain any trailing pending windows and verify zero leaks.
    while (pendingWindows.length > 0) {
      const p = pendingWindows.shift()!;
      p.resolve(p.win);
    }
    await flushMicrotasks();
    showOutside(null);
    expect(pip.liveMounts).toBe(0);
    expect(pip.doubleUnmounts).toBe(0);

    // Anti-vacuity coverage assertions.
    expect(coverage.showCall).toBeGreaterThan(0);
    expect(coverage.clearCall).toBeGreaterThan(0);
    expect(coverage.openPip).toBeGreaterThan(0);
    expect(coverage.resolveCurrentPip).toBeGreaterThan(0);
    expect(coverage.resolveStalePip).toBeGreaterThan(0);
    expect(coverage.userClosePip).toBeGreaterThan(0);
    expect(coverage.switchInTab).toBeGreaterThan(0);
    expect(coverage.switchCrossTab).toBeGreaterThan(0);
    expect(coverage.staleExternalAction).toBeGreaterThan(0);
    expect(coverage.validExternalAction).toBeGreaterThan(0);
    expect(coverage.silentSwitchRepublish).toBeGreaterThan(0);
    expect(coverage.lateStaleShow).toBeGreaterThan(0);
  });
});
