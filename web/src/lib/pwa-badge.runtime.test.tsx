// @vitest-environment jsdom
// End-to-end integration tests for installed PWA Dock badge reconciliation inside useAttentionSignals (#49156):
// truth table, mute & push grading separation, minimize -> complete -> open/read clearing, cross-device read sync,
// multi-window idempotency, reconnect reconciliation, shell unmount clearing, Electron isolation, and safe fallback.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentMutes } from "./agent-groups";
import type { AgentState, Interaction, Session } from "./types";

let sessions: Session[] = [];
let interactions: Interaction[] = [];
let mutes: AgentMutes = { spaces: [], sessions: [], allowed: [] };
let pushGrading = false;
let badgeCount = 0;
let loaded = true;
const helloListeners = new Set<() => void>();

vi.mock("./store", () => ({
  useStore: (select: (s: { loaded: boolean; interactions: Interaction[]; pushGrading: boolean; mutes: AgentMutes }) => unknown) =>
    select({ loaded, interactions, pushGrading, mutes }),
  getState: () => ({ mutes, interactions, pushGrading, features: [], sessions: {} }),
  onHello: (fn: () => void) => {
    helloListeners.add(fn);
    return () => void helloListeners.delete(fn);
  },
  onHubEvent: () => () => {},
  appSocketReady: () => true,
  send: () => {},
  connect: () => {},
  disconnect: () => {},
  DESKTOP_UNREGISTER_FEATURE: "desktop_unregister",
  setHelloExtras: () => {},
  sayHello: () => {},
}));

vi.mock("./sessions", () => ({
  useCounts: () => ({ badge: badgeCount }),
  useAgentSessions: () => sessions,
}));

vi.mock("./api", async (original) => ({
  ...(await original<typeof import("./api")>()),
  api: async () => ({ input: true, done: "long", long_turn_seconds: 60 }),
  enc: encodeURIComponent,
}));

const { AttentionSignals, preloadAttentionSignals } = await import("./attention-signals");
await preloadAttentionSignals();

const session = (id: string, state: AgentState, extra: Partial<Session> = {}): Session => ({
  machine_id: "m",
  session_id: id,
  title: id,
  cwd: "/p",
  status: state,
  state,
  last_text: `${id} done`,
  ...extra,
});

describe("PWA Badging API integration via AttentionSignals (#49156)", () => {
  let root: Root;
  let host: HTMLDivElement;
  let focused = false;
  let visibility: DocumentVisibilityState = "visible";
  let setAppBadge: ReturnType<typeof vi.fn>;
  let clearAppBadge: ReturnType<typeof vi.fn>;
  let posted: { title: string; tag?: string }[];

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    sessions = [];
    interactions = [];
    mutes = { spaces: [], sessions: [], allowed: [] };
    pushGrading = false;
    badgeCount = 0;
    loaded = true;
    focused = false;
    visibility = "visible";
    helloListeners.clear();
    posted = [];
    localStorage.clear();
    document.title = "";
    delete (window as { personaDesktop?: unknown }).personaDesktop;

    setAppBadge = vi.fn(() => Promise.resolve());
    clearAppBadge = vi.fn(() => Promise.resolve());
    Object.defineProperty(navigator, "setAppBadge", { value: setAppBadge, configurable: true, writable: true });
    Object.defineProperty(navigator, "clearAppBadge", { value: clearAppBadge, configurable: true, writable: true });
    Object.defineProperty(document, "visibilityState", { get: () => visibility, configurable: true });
    vi.spyOn(document, "hasFocus").mockImplementation(() => focused);

    class FakeNotification {
      static permission = "granted";
      static requestPermission = async () => "granted";
      constructor(title: string, opts?: { tag?: string }) {
        posted.push({ title, tag: opts?.tag });
      }
      close() {}
    }
    vi.stubGlobal("Notification", FakeNotification);

    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    delete (window as { personaDesktop?: unknown }).personaDesktop;
    delete (navigator as unknown as { setAppBadge?: unknown }).setAppBadge;
    delete (navigator as unknown as { clearAppBadge?: unknown }).clearAppBadge;
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    localStorage.clear();
  });

  async function renderShell(pane?: { mid: string; sid: string }) {
    await act(async () => {
      root.render(<AttentionSignals label="Persona" pane={pane} />);
    });
  }

  it("follows the exact truth table and precedence across Needs you and unread Agent results", async () => {
    // 0 needs, 0 unread -> clear
    await renderShell();
    expect(clearAppBadge).toHaveBeenCalledTimes(1);
    expect(setAppBadge).not.toHaveBeenCalled();

    // 0 needs, 1 unread -> dot (argument-free setAppBadge())
    sessions = [session("a", "unread")];
    await renderShell();
    expect(setAppBadge).toHaveBeenCalledTimes(1);
    expect(setAppBadge).toHaveBeenLastCalledWith();

    // 0 needs, 3 unread -> stays dot without redundant Badging calls
    sessions = [session("a", "unread"), session("b", "unread"), session("c", "unread")];
    await renderShell();
    expect(setAppBadge).toHaveBeenCalledTimes(1);

    // 2 needs, 3 unread -> numeric badge (2), never inflated by unread count
    badgeCount = 2;
    await renderShell();
    expect(setAppBadge).toHaveBeenCalledTimes(2);
    expect(setAppBadge).toHaveBeenLastCalledWith(2);

    // Needs resolved (0 needs, 3 unread remaining) -> drops back to dot
    badgeCount = 0;
    await renderShell();
    expect(setAppBadge).toHaveBeenCalledTimes(3);
    expect(setAppBadge).toHaveBeenLastCalledWith();

    // All unread read (cross-device sync) -> clearAppBadge()
    sessions = [session("a", "idle"), session("b", "idle"), session("c", "idle")];
    await renderShell();
    expect(clearAppBadge).toHaveBeenCalledTimes(2);
  });

  it("keeps passive unread dot when push grading suppresses interruptive completion banners while respecting explicit mutes", async () => {
    localStorage.setItem("persona.systemNotify", "1");
    pushGrading = true;
    badgeCount = 0;

    sessions = [session("a", "working"), session("muted", "working"), session("held", "working")];
    await renderShell();
    expect(clearAppBadge).toHaveBeenCalledTimes(1);

    // P1 held card + muted unread: neither triggers a numeric badge nor an unread dot.
    mutes = { spaces: [], sessions: ["m/muted"], allowed: [] };
    sessions = [session("a", "working"), session("muted", "unread"), session("held", "needs_you")];
    interactions = [{ id: "ix_p1", machine_id: "m", session_id: "held", kind: "permission", summary: "run tests", push_level: "P1" }];
    await renderShell();
    expect(setAppBadge).not.toHaveBeenCalled();
    expect(posted).toEqual([]);

    // Non-muted Agent completes while push grading is ON: banner stays suppressed, passive Dock dot appears.
    sessions = [session("a", "unread"), session("muted", "unread"), session("held", "needs_you")];
    await renderShell();
    expect(posted).toEqual([]);
    expect(setAppBadge).toHaveBeenCalledTimes(1);
    expect(setAppBadge).toHaveBeenLastCalledWith();

    // Explicitly muting the remaining unread session clears the passive dot immediately
    // (in production useAgentSessions subscribes to store.mutes and emits a fresh sessions array).
    mutes = { spaces: [], sessions: ["m/muted", "m/a"], allowed: [] };
    sessions = [...sessions];
    await renderShell();
    expect(clearAppBadge).toHaveBeenCalledTimes(2);
  });

  it("keeps the dot while minimized on the completing session and clears it once focused and viewed", async () => {
    // User starts a task on session "a" and minimizes Persona.
    focused = false;
    visibility = "hidden";
    sessions = [session("a", "working")];
    await renderShell({ mid: "m", sid: "a" });
    setAppBadge.mockClear();
    clearAppBadge.mockClear();

    // Session "a" completes while Persona is minimized: Dock dot must appear.
    sessions = [session("a", "unread")];
    await renderShell({ mid: "m", sid: "a" });
    expect(setAppBadge).toHaveBeenCalledTimes(1);
    expect(setAppBadge).toHaveBeenLastCalledWith();

    // User restores and focuses the window on session "a": dot clears immediately.
    focused = true;
    visibility = "visible";
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      window.dispatchEvent(new Event("focus"));
    });
    expect(clearAppBadge).toHaveBeenCalledTimes(1);
  });

  it("reconciles authoritatively on reconnect (hello) without accumulating local counts across multiple windows", async () => {
    // Mount a second window against the same authoritative hub state.
    const host2 = document.createElement("div");
    document.body.append(host2);
    const root2 = createRoot(host2);
    try {
      badgeCount = 2;
      sessions = [session("a", "unread")];
      await renderShell();
      await act(async () => {
        root2.render(<AttentionSignals label="Persona" pane={undefined} />);
      });
      // Both windows report the exact authoritative count 2 (never 4).
      expect(setAppBadge.mock.calls).toEqual([[2], [2]]);

      // Reconnect (`hello`) forces an idempotent authoritative reconciliation (e.g. overriding any stale SW badge).
      setAppBadge.mockClear();
      clearAppBadge.mockClear();
      badgeCount = 0;
      sessions = [];
      await renderShell();
      await act(async () => {
        root2.render(<AttentionSignals label="Persona" pane={undefined} />);
      });
      expect(clearAppBadge).toHaveBeenCalled();

      clearAppBadge.mockClear();
      await act(async () => {
        helloListeners.forEach((fn) => fn());
      });
      expect(clearAppBadge).toHaveBeenCalledTimes(2);
    } finally {
      act(() => root2.unmount());
      host2.remove();
    }
  });

  it("clears the PWA badge immediately when the signed-in shell unmounts (revoked credential / sign-out)", async () => {
    badgeCount = 2;
    await renderShell();
    expect(setAppBadge).toHaveBeenLastCalledWith(2);

    clearAppBadge.mockClear();
    await act(async () => {
      root.render(null);
    });
    expect(clearAppBadge).toHaveBeenCalledTimes(1);
  });

  it("does not touch navigator Badging API inside Electron desktop hosts", async () => {
    const desktopSetBadge = vi.fn();
    Object.defineProperty(window, "personaDesktop", {
      value: {
        setBadge: desktopSetBadge,
        deviceName: "Mac",
        notificationPermission: () => "granted",
        desktopPresence: () => ({ active: true, notifies: true }),
      },
      configurable: true,
    });

    badgeCount = 3;
    sessions = [session("a", "unread")];
    await renderShell();
    expect(desktopSetBadge).toHaveBeenLastCalledWith(3);
    expect(setAppBadge).not.toHaveBeenCalled();
    expect(clearAppBadge).not.toHaveBeenCalled();

    await act(async () => {
      root.render(null);
    });
    expect(desktopSetBadge).toHaveBeenLastCalledWith(0);
    expect(clearAppBadge).not.toHaveBeenCalled();
  });

  it("degrades safely without Badging API or when Badging API rejects, leaving title and notifications intact", async () => {
    delete (navigator as unknown as { setAppBadge?: unknown }).setAppBadge;
    delete (navigator as unknown as { clearAppBadge?: unknown }).clearAppBadge;

    badgeCount = 2;
    sessions = [session("a", "unread")];
    await expect(renderShell()).resolves.toBeUndefined();
    expect(document.title).toBe("(2) Persona");

    // Rejected promises from a restricted Badging API are swallowed cleanly.
    Object.defineProperty(navigator, "setAppBadge", {
      value: vi.fn(() => Promise.reject(new Error("permission denied"))),
      configurable: true,
    });
    Object.defineProperty(navigator, "clearAppBadge", {
      value: vi.fn(() => Promise.reject(new Error("permission denied"))),
      configurable: true,
    });
    badgeCount = 0;
    await expect(renderShell()).resolves.toBeUndefined();
    sessions = [];
    await expect(renderShell()).resolves.toBeUndefined();
    expect(document.title).toBe("Persona");
  });
});
