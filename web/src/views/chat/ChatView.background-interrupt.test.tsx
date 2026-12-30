// @vitest-environment jsdom
// Real backend interrupt/background-task contract & STOP_SETTLE_MS request-sequence isolation (#32423):
// 1. Background-only states without a live foreground turn never render a fake Stop button or fire plain /interrupt
//    (preserving #17647/#28623 and matching runtime turn_over_background rejections).
// 2. Queued or undelivered messages blocked by background tasks stay recoverable via the real backend contracts:
//    POST .../queue/send-now (with stop_background: true confirmation) and POST .../undelivered/{msg}/stop-background-and-send.
// 3. Foreground turns held by background commands expose Stop waiting unless offline (conn === "offline" or offline prop).
// 4. STOP_SETTLE_MS timers and in-flight interrupt responses are strictly isolated by request sequence across rapid
//    re-stops, late responses, session switches, and unmount.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { BackgroundTask, Item, Session, UndeliveredMessage } from "../../lib/types";
import { ComposerSurfaceContext } from "../../lib/composer-collapse";
import { refreshAgentSessions, resetAgents } from "../../lib/agents";
import { PersonalAgents } from "../shell/navigation/SidebarRows";
import { resetAllBindings, setEscapeMode } from "../../lib/shortcuts-edit";
import { NARROW } from "../../lib/viewport";

await initI18n("zh-Hans");

const media = vi.hoisted(() => new Set<string>());
const confirmMock = vi.hoisted(() => vi.fn<(req: { title: string; message?: string; confirmLabel: string }) => Promise<boolean>>());
const toastMock = vi.hoisted(() => vi.fn<(msg: string, tone?: "ok" | "error") => void>());

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    get matches() { return media.has(query); },
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const captured = vi.hoisted(() => ({
  sessions: {} as Record<string, Session>,
  conn: "online" as "online" | "connecting" | "offline",
  readOnlySession: false,
  view: "chat" as "chat" | "term",
}));
const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  loading: false,
  error: "",
  hasMore: false,
  streaming: "",
  streamEnded: false,
  streamEndedThrough: undefined as number | undefined,
}));

vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", id: "c1", view: captured.view }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../../ui/confirm", () => ({ askConfirm: confirmMock }));
vi.mock("../../ui/atoms", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/atoms")>();
  return { ...actual, toast: toastMock };
});

const store = await import("../../lib/store");
const feed = await import("./useTranscript");
const { ChatView } = await import("../shell/chat/ChatView");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(() => vi.dynamicImportSettled());
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
  if (!vi.isFakeTimers()) {
    for (let i = 0; i < 4; i++) {
      await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    }
  }
};

const timerTask: BackgroundTask = {
  id: "timer-1",
  kind: "monitor",
  description: "Timer: 30m",
  started_at: "2026-12-23T06:35:26Z",
};

const shellTask: BackgroundTask = {
  id: "shell-1",
  kind: "shell",
  description: "Build release",
  command: "make release",
  started_at: "2026-12-23T06:40:00Z",
};

const sessionKey = (mid: string, sid: string) => `${mid}/${sid}`;
const setSession = (s: Session) => {
  captured.sessions[sessionKey(s.machine_id, s.session_id)] = s;
};
const stopBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-stop"]');
const visible = (el: Element | null) => el !== null && !el.closest('[hidden], [aria-hidden="true"]');
const pressEscape = (target: EventTarget = window) => act(() => {
  target.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
});

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

beforeEach(() => {
  media.clear();
  localStorage.clear();
  confirmMock.mockReset();
  toastMock.mockReset();
  captured.conn = "online";
  captured.readOnlySession = false;
  captured.view = "chat";
  captured.sessions = {};
  setSession({
    machine_id: "hub",
    session_id: "c1",
    title: "Conversation",
    cwd: "/code",
    status: "idle",
    state: "idle",
  } as Session);
  transcript.items = [
    { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Schedule a 30m check", ts: "2026-12-23T06:35:00Z" },
    { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Scheduled a 30m timer.", ts: "2026-12-23T06:35:27Z" },
  ];
  transcript.loading = false;
  transcript.streaming = "";
  transcript.streamEnded = false;
  transcript.streamEndedThrough = undefined;
  vi.spyOn(feed, "useTranscript").mockReturnValue(transcript as ReturnType<typeof feed.useTranscript>);
  vi.spyOn(store, "getSession").mockImplementation((mid, sid) => captured.sessions[sessionKey(mid, sid)]);
  // The interrupt callback gates on the live connection state, not on a render's snapshot: read it through the same knob.
  const realGetState = store.getState;
  vi.spyOn(store, "getState").mockImplementation(() => ({ ...realGetState(), conn: captured.conn }));
  vi.spyOn(store, "useStore").mockImplementation((select) =>
    select({
      ...store.getState(),
      conn: captured.conn,
      readOnlySession: captured.readOnlySession,
      sessions: { hub: Object.values(captured.sessions) },
    }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  await flush();
  host.remove();
  resetAllBindings();
  vi.useRealTimers();
  vi.restoreAllMocks();
  store.reset();
  resetAgents();
  vi.unstubAllGlobals();
});

describe("Escape ownership", () => {
  const interrupts: string[] = [];
  beforeEach(() => {
    interrupts.length = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/agents")) return Response.json({ sources: [{ source: "example", enabled: true, accounts: [{ accountId: "example", provider: "example" }] }] });
      if (url.endsWith("/agents/sessions")) return Response.json({ sessions: [{
        id: "example:agent", source: "example", sessionKey: "agent", provider: "example", title: "Example", canSend: true, unreadCount: 0, rankTimeMs: 1,
      }] });
      if (url.endsWith("/interrupt")) interrupts.push(url);
      return Response.json({});
    }));
    for (const session_id of ["c1", "c2"]) {
      setSession({ ...captured.sessions["hub/c1"]!, session_id, state: "working", status: "working",
        capabilities: { send: true, interrupt: true } });
    }
  });

  const pane = (sid: string, focused: boolean) => (
    <div data-split-pane={sid} data-focused={String(focused)}>
      <ComposerSurfaceContext.Provider value="split">
        <ChatView mid="hub" sid={sid} embedded />
      </ComposerSurfaceContext.Provider>
    </div>
  );
  const split = async () => {
    await act(async () => root.render(<>{pane("c1", false)}{pane("c2", true)}</>));
    await flush();
  };

  const prompt = (scope: Element = host) => scope.textContent?.includes(t("chat-chatview.escape_again"));
  const escape = (target: EventTarget = document.body) => {
    const event = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
    act(() => { target.dispatchEvent(event); });
    return event.defaultPrevented;
  };

  it.each(["split", "standalone"])("leaves Escape unclaimed with stopping off in %s", async (mode) => {
    setEscapeMode("off");
    if (mode === "split") await split();
    else await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    expect(escape()).toBe(false);
    expect(escape()).toBe(false);
    await flush();
    expect(prompt()).toBe(false);
    expect(interrupts).toEqual([]);
  });

  it("arms each split pane separately and stops only the pane pressed twice", async () => {
    setEscapeMode("double");
    await split();
    const [left, right] = host.querySelectorAll("[data-split-pane]");
    expect(escape(left)).toBe(true);
    expect(prompt(left)).toBe(true);
    expect(prompt(right)).toBe(false);
    expect(escape(right)).toBe(true);
    expect(prompt(right)).toBe(true);
    await flush();
    expect(interrupts).toEqual([]);
    expect(escape(right)).toBe(true);
    expect(prompt(right)).toBe(false);
    await flush();
    expect(interrupts).toEqual(["/api/v1/sessions/hub/c2/interrupt"]);
  });

  it("drops a first press on expiry, blur, idle, session switch, preference change and Stop", async () => {
    setEscapeMode("double");
    const render = async (sid = "c1") => {
      await act(async () => root.render(<ChatView mid="hub" sid={sid} />));
      await flush();
    };
    await render();
    vi.useFakeTimers();
    expect(escape()).toBe(true);
    expect(prompt()).toBe(true);
    act(() => { vi.advanceTimersByTime(1500); });
    expect(prompt()).toBe(false);
    vi.useRealTimers();
    escape();
    expect(prompt()).toBe(true);
    act(() => { window.dispatchEvent(new Event("blur")); });
    expect(prompt()).toBe(false);
    escape();
    const active = captured.sessions["hub/c1"]!;
    setSession({ ...active, state: "idle", status: "idle" });
    await render();
    expect(prompt()).toBe(false);
    setSession(active);
    await render();
    escape();
    await render("c2");
    expect(prompt()).toBe(false);
    escape();
    act(() => setEscapeMode("off"));
    expect(prompt()).toBe(false);
    act(() => setEscapeMode("double"));
    escape();
    expect(prompt()).toBe(true);
    await flush();
    expect(interrupts).toEqual([]);
    act(() => stopBtn()!.click());
    await flush();
    expect(prompt()).toBe(false);
    expect(interrupts).toEqual(["/api/v1/sessions/hub/c2/interrupt"]);
  });

  it("does not carry a prompt to a new round even without an idle render", async () => {
    setEscapeMode("double");
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    escape();
    expect(prompt()).toBe(true);
    transcript.items = [...transcript.items, { ...transcript.items[0]!, id: "u2#0", seq: 3, text: "Next question" }];
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(prompt()).toBe(false);
    escape();
    expect(prompt()).toBe(true);
    expect(interrupts).toEqual([]);
  });

  it("leaves the first press available after UI-owned Escape, including a loading tray", async () => {
    setEscapeMode("double");
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    const pane = host.querySelector("[data-chat-pane]")!;
    const control = document.createElement("button");
    pane.append(control);
    control.dataset.sessionOverview = "";
    escape(control);
    delete control.dataset.sessionOverview;
    control.dataset.queueWaitInspector = "open";
    escape();
    delete control.dataset.queueWaitInspector;
    control.dataset.trayEntry = "";
    control.setAttribute("aria-expanded", "true");
    const close = vi.fn();
    control.onclick = close;
    const input = document.createElement("textarea");
    input.dataset.composerInput = "";
    pane.append(input);
    expect(escape(input)).toBe(true);
    expect(close).toHaveBeenCalledOnce();
    control.remove();
    input.remove();
    expect(prompt()).toBe(false);
    expect(escape()).toBe(true);
    expect(prompt()).toBe(true);
    await flush();
    expect(interrupts).toEqual([]);
    escape();
    await flush();
    expect(interrupts).toEqual(["/api/v1/sessions/hub/c1/interrupt"]);
  });

  it.each([
    ["split", "single"], ["standalone", "single"], ["split", "double"], ["standalone", "double"],
  ] as const)("Escape closes personal agent search without stopping a %s reply (%s)", async (mode, policy) => {
    setEscapeMode(policy);
    await refreshAgentSessions();
    await act(async () => root.render(<>
      <aside><PersonalAgents reg={() => () => {}} hover={() => {}} activeKey="" go={() => () => {}} /></aside>
      {mode === "split" ? <>{pane("c1", false)}{pane("c2", true)}</> : <ChatView mid="hub" sid="c1" />}
    </>));
    await flush();
    const sidebar = host.querySelector("aside")!;
    const open = () => act(() => sidebar.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.search_personal")}"]`)!.click());
    open();
    const input = sidebar.querySelector("input")!;
    expect(document.activeElement).toBe(input);
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "missing");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(sidebar.textContent).toContain(t("sidebar.no_match"));
    for (const ime of [{ isComposing: true }, { keyCode: 229 }]) {
      const key = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true, ...ime });
      act(() => { input.dispatchEvent(key); });
      expect(key.defaultPrevented).toBe(false);
      expect(document.activeElement).toBe(input);
      expect(input.value).toBe("missing");
    }
    pressEscape(input);
    await flush();
    expect(sidebar.querySelector("input")).toBeNull();
    expect(prompt()).toBe(false);
    open();
    expect(sidebar.querySelector("input")!.value).toBe("");
    expect(interrupts).toEqual([]);
  });

  it("interrupts only the selected pane when focus is outside both working chats", async () => {
    await split();
    pressEscape(document.body);
    await flush();
    expect(interrupts).toEqual(["/api/v1/sessions/hub/c2/interrupt"]);
  });

  it("routes Escape from a pane's composer there even before the selected marker catches up", async () => {
    await split();
    const first = host.querySelector('[data-split-pane="c1"]')!;
    act(() => first.querySelector<HTMLButtonElement>("[data-composer-collapsed-bar]")!.click());
    await flush();
    const input = first.querySelector<HTMLElement>("[data-composer-input]")!;
    act(() => input.focus());
    expect(document.activeElement).toBe(input);
    pressEscape(input);
    await flush();
    expect(interrupts).toEqual(["/api/v1/sessions/hub/c1/interrupt"]);
  });

  it("never falls through from an idle pane to a working sibling", async () => {
    setSession({ ...captured.sessions["hub/c2"]!, state: "idle", status: "idle" });
    await split();
    pressEscape(document.body);
    await flush();
    expect(interrupts).toEqual([]);
  });

  it.each(["single", "double"] as const)("keeps overlay, IME, repeated and already handled Escape out of both panes (%s)", async (policy) => {
    setEscapeMode(policy);
    await split();
    const overlay = document.createElement("div");
    host.append(overlay);
    for (const role of ["menu", "dialog", "alertdialog"]) {
      overlay.setAttribute("role", role);
      pressEscape(overlay);
    }
    overlay.remove();
    expect(prompt()).toBe(false);
    for (const init of [{ isComposing: true }, { keyCode: 229 }, { repeat: true }, {}]) {
      const event = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true, ...init });
      if (!Object.keys(init).length) event.preventDefault();
      act(() => { document.body.dispatchEvent(event); });
    }
    await flush();
    expect(prompt()).toBe(false);
    expect(interrupts).toEqual([]);
  });

  it("leaves Escape in the Team panel to the panel rather than its worker or the selected split chat", async () => {
    const { SidePanelView } = await import("../shell/overlays/SidePanel");
    const close = vi.fn();
    await act(async () => root.render(<>
      {pane("c1", true)}
      <SidePanelView panel={{ kind: "team", mid: "hub", sid: "c1" }} width={400} maxWidth={600}
        onClose={close} onResize={vi.fn()} onCommitWidth={vi.fn()} onResetWidth={vi.fn()}
        renderPanel={() => <ChatView mid="hub" sid="c2" embedded embeddedPanel="team" />} />
    </>));
    await flush();
    pressEscape(host.querySelector("[data-side-panel] [data-chat-pane]")!);
    await flush();
    expect(close).toHaveBeenCalledTimes(1);
    expect(interrupts).toEqual([]);
  });

  it("does not opt other embedded or panel conversations into window Escape", async () => {
    await act(async () => root.render(<>
      <ChatView mid="hub" sid="c1" embedded embeddedPanel="team" />
      <ChatView mid="hub" sid="c2" panel={{ kind: "agent", onClose: vi.fn() }} />
    </>));
    await flush();
    pressEscape();
    await flush();
    expect(interrupts).toEqual([]);
  });

  it("leaves Escape to the terminal view", async () => {
    captured.view = "term";
    await act(async () => root.render(<ChatView mid="hub" sid="c1" inPage />));
    await flush();
    pressEscape(document.body);
    await flush();
    expect(interrupts).toEqual([]);
  });

  it("keeps standalone Escape and the selected-pane fallback for an unhandled sidebar key", async () => {
    const sidebar = document.createElement("button");
    host.before(sidebar);
    try {
      await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
      await flush();
      pressEscape(sidebar);
      await flush();
      await split();
      pressEscape(sidebar);
      await flush();
      expect(interrupts).toEqual(["/api/v1/sessions/hub/c1/interrupt", "/api/v1/sessions/hub/c2/interrupt"]);
    } finally {
      sidebar.remove();
    }
  });

  it("does not enable type-anywhere in a maximized split pane", async () => {
    await act(async () => root.render(pane("c1", true)));
    await flush();
    act(() => host.querySelector<HTMLButtonElement>("[data-composer-collapsed-bar]")!.click());
    await flush();
    const input = host.querySelector<HTMLElement>("[data-composer-input]")!;
    act(() => input.blur());
    act(() => { document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "a", bubbles: true })); });
    expect(document.activeElement).not.toBe(input);
    pressEscape(document.body);
    await flush();
    expect(interrupts).toEqual(["/api/v1/sessions/hub/c1/interrupt"]);
  });
});

describe("Background-task recovery and real interrupt contracts (#32423)", () => {
  it("keeps plain /interrupt Stop and Esc hidden during pure background-only wait/work states (#17647/#28623)", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) {
        interrupts.push(url);
        return Response.json({ code: "turn_over_background", error: "This turn had already ended" }, { status: 409 });
      }
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      cwd: "/code",
      agent: "agy",
      source_kind: "runtime",
      status: "working",
      state: "working",
      state_since: "2026-12-23T06:35:27Z",
      background_working: true,
      background_waiting: true,
      background: [timerTask],
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    } as Session);

    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(stopBtn()).toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).toEqual([]);

    // Narrow viewport keeps PR #38984 collapsed composer controls without fabricating a collapsed Stop button.
    media.add(NARROW);
    setSession({
      ...captured.sessions["hub/c1"]!,
      model: "gemini-2.5-pro",
      permission_mode: "default",
      available_models: [{ id: "gemini-2.5-pro", label: "Gemini 2.5 Pro", efforts: ["low", "medium", "high"] }],
      available_modes: ["default", "plan", "auto"],
      capabilities: { send: true, interrupt: true, modes: true, queue_edit: true, queue_send_now: true },
    } as Session);
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(host.querySelector("[data-composer-collapsed-bar]")).not.toBeNull();
    expect(stopBtn()).toBeNull();
    expect(host.textContent).toContain("Gemini 2.5 Pro");
    pressEscape();
    await flush();
    expect(interrupts).toEqual([]);
  });

  it("recovers queued agy messages behind a background timer via queue/send-now + stop_background confirmation without calling /interrupt", async () => {
    const requests: { url: string; body?: unknown }[] = [];
    const reason = "This message can't join the work in progress, and 1 background task is still running (Timer: 30m).";
    let sendNowAttempts = 0;

    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request, init?: RequestInit) => {
      const url = String(input);
      const body = typeof init?.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      requests.push({ url, body });
      if (url.endsWith("/queue/send-now")) {
        sendNowAttempts += 1;
        if (sendNowAttempts === 1) {
          return Response.json({
            code: "busy",
            delivered: "none",
            retryable: true,
            reason: "background_tasks",
            error: reason,
            background_tasks: [{ description: "Timer: 30m" }],
            background_tasks_count: 1,
          }, { status: 409 });
        }
        return Response.json({ sent: true });
      }
      return Response.json({});
    }));
    confirmMock.mockResolvedValue(true);

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      agent: "agy",
      source_kind: "runtime",
      status: "working",
      state: "working",
      state_since: "2026-12-23T06:35:27Z",
      background_working: true,
      background_waiting: true,
      background: [timerTask],
      queued: ["Follow-up message"],
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    } as Session);

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    // Background-ended turn never exposes plain /interrupt Stop or Esc, avoiding turn_over_background and queue drop.
    expect(stopBtn()).toBeNull();
    pressEscape();
    await flush();

    const waitToggle = host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]");
    expect(waitToggle).not.toBeNull();
    await act(async () => waitToggle!.click());
    await flush();
    expect(host.querySelector("[data-queue-wait-inspector]")).not.toBeNull();
    expect(host.querySelector("[data-queue-wait-stop]")).toBeNull();

    // Send now follows the real stop_background confirmation contract.
    const sendNowBtn = host.querySelector<HTMLButtonElement>("[data-send-now]");
    expect(sendNowBtn).not.toBeNull();
    await act(async () => sendNowBtn!.click());
    await flush();

    expect(confirmMock).toHaveBeenCalledTimes(1);
    expect(confirmMock.mock.calls[0]![0]).toMatchObject({
      title: t("chat-queuepanel.stop_background_title"),
      confirmLabel: t("chat-queuepanel.stop_background_confirm"),
    });
    expect(confirmMock.mock.calls[0]![0].message).toContain("Timer: 30m");

    const sendNowCalls = requests.filter((r) => r.url.endsWith("/queue/send-now"));
    expect(sendNowCalls).toHaveLength(2);
    expect(sendNowCalls[0]!.body).toEqual({});
    expect(sendNowCalls[1]!.body).toEqual({ stop_background: true });
    expect(requests.some((r) => r.url.endsWith("/interrupt"))).toBe(false);
  });

  it("reports QueuePanel send-now failures with send_now_failed rather than generic update failure", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      if (String(input).endsWith("/queue/send-now")) {
        return Response.json({ code: "busy", error: "The conversation is being rewound" }, { status: 409 });
      }
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      agent: "agy",
      source_kind: "runtime",
      status: "working",
      state: "working",
      background_working: true,
      background_waiting: true,
      background: [timerTask],
      queued: ["Follow-up message"],
      capabilities: { send: true, interrupt: true, queue_edit: true, queue_send_now: true },
    } as Session);

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    const sendNowBtn = host.querySelector<HTMLButtonElement>("[data-send-now]");
    expect(sendNowBtn).not.toBeNull();
    await act(async () => sendNowBtn!.click());
    await flush();

    expect(toastMock).toHaveBeenCalledWith(
      t("chat-queuepanel.send_now_failed", { error: "The conversation is being rewound" }),
      "error",
    );
    expect(toastMock).not.toHaveBeenCalledWith(
      t("chat-queuepanel.failed", { error: "The conversation is being rewound" }),
      "error",
    );
  });

  it("surfaces stop-background-and-send on both DeliveryBanner and UndeliveredBubble for blocker: background_tasks", async () => {
    const stopBgCalls: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.includes("/stop-background-and-send")) {
        stopBgCalls.push(url);
        return Response.json({ ok: true });
      }
      return Response.json({});
    }));

    const blocked: UndeliveredMessage = {
      id: "u-bg-1",
      text: "Please check deployment status",
      at: "2026-12-23T06:40:00Z",
      state: "waiting",
      queued: true,
      blocker: "background_tasks",
      background_tasks: [{ description: "Timer: 30m", started_at: "2026-12-23T06:35:26Z" }],
      background_tasks_count: 1,
      error: "Waiting for 1 background task (Timer: 30m) — will send when it ends",
    };

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      agent: "agy",
      source_kind: "runtime",
      status: "working",
      state: "working",
      background_working: true,
      background_waiting: true,
      background: [timerTask],
      undelivered: [blocked],
      capabilities: { send: true, interrupt: true },
    } as Session);

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    expect(stopBtn()).toBeNull();
    const bannerBtn = host.querySelector<HTMLButtonElement>('[data-delivery-stop-background="u-bg-1"]');
    const bubbleBtn = host.querySelector<HTMLButtonElement>('[data-undelivered-stop-background="u-bg-1"]');
    expect(bannerBtn).not.toBeNull();
    expect(bubbleBtn).not.toBeNull();

    await act(async () => bannerBtn!.click());
    await flush();

    expect(stopBgCalls).toHaveLength(1);
    expect(stopBgCalls[0]).toContain("/assistant/conversations/c1/undelivered/u-bg-1/stop-background-and-send");
  });

  it("hides QueuePanel Stop waiting and Composer Stop when offline (conn offline or offline prop) even on an open foreground turn", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) interrupts.push(url);
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      status: "working",
      state: "working",
      background: [shellTask],
      queued: ["Next step"],
      capabilities: { send: true, interrupt: true },
    } as Session);

    // Online foreground turn held by a background command shows Stop waiting and Composer Stop.
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(visible(stopBtn())).toBe(true);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]")!.click());
    await flush();
    expect(host.querySelector("[data-queue-wait-stop]")).not.toBeNull();

    // Machine/line offline hides Stop waiting.
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant offline="Machine offline" />));
    await flush();
    expect(host.querySelector("[data-queue-wait-stop]")).toBeNull();

    // Hub WebSocket offline disables canInterrupt everywhere (Composer Stop, Stop waiting, and Esc).
    captured.conn = "offline";
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(stopBtn()).toBeNull();
    expect(host.querySelector("[data-queue-wait-stop]")).toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).toEqual([]);
  });
});

describe("Header overflow Interrupt follows the hub's connection (PR #39438 follow-up)", () => {
  const moreButton = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-chatview.more_actions")}"]`);
  const interruptRow = () => [...document.querySelectorAll<HTMLElement>('[role="menu"] [role^="menuitem"]')]
    .find((row) => row.textContent?.includes(t("chat-chatview.interrupt")));
  const menuOpen = () => document.querySelector('[role="menu"]') !== null;
  const openMore = async () => {
    // A second click on More closes the menu it opened: start from closed so every call really opens it.
    if (menuOpen()) {
      await act(async () => { moreButton()!.click(); });
      await flush();
      expect(menuOpen()).toBe(false);
    }
    const more = moreButton();
    expect(more, "the header's More button should be reachable").toBeTruthy();
    await act(async () => { more!.click(); });
    await flush();
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(menuOpen(), "the header menu should be open").toBe(true);
    expect(document.querySelectorAll('[role="menu"] [role^="menuitem"]').length).toBeGreaterThan(0);
  };
  // An agent row with interrupt, kept at its last working state while the hub goes away.
  const workingAgent = (): Session => ({
    machine_id: "hub",
    session_id: "c1",
    title: "Agent c1",
    cwd: "/code",
    agent: "agy",
    source_kind: "runtime",
    status: "working",
    state: "working",
    state_since: "2026-12-23T06:35:27Z",
    capabilities: { send: true, interrupt: true },
  } as Session);

  it("hides the ⋯ Interrupt row while the hub is offline and shows it again once connected", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) interrupts.push(url);
      return Response.json({});
    }));
    setSession(workingAgent());

    // Online: the row is the one the turn's own Interrupt is.
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    await openMore();
    expect(interruptRow()).toBeTruthy();

    // The hub drops while the row still reads working: the ⋯ Interrupt row goes with the composer's Stop.
    captured.conn = "offline";
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    await openMore();
    expect(interruptRow()).toBeUndefined();
    expect(interrupts).toEqual([]);
  });

  it("never posts an interrupt once the hub drops after the menu opened", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) interrupts.push(url);
      return Response.json({});
    }));
    setSession(workingAgent());

    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    await openMore();
    const row = interruptRow();
    expect(row).toBeTruthy();

    // The row was drawn while online; the connection drops before the click. The callback's own gate must hold.
    captured.conn = "offline";
    await act(async () => { row!.click(); });
    await flush();
    expect(interrupts).toEqual([]);
    expect(toastMock).not.toHaveBeenCalledWith(expect.stringContaining(t("chat-chatview.interrupt_failed", { error: "" })), "error");
  });
});

describe("STOP_SETTLE_MS and in-flight interrupt sequence isolation (P2)", () => {
  const workingSession = (sid: string): Session => ({
    machine_id: "hub",
    session_id: sid,
    title: `Agent ${sid}`,
    cwd: "/code",
    agent: "agy",
    source_kind: "runtime",
    status: "working",
    state: "working",
    state_since: "2026-12-23T06:35:27Z",
    background_working: false,
    capabilities: { send: true, interrupt: true },
  } as Session);

  const idleSession = (sid: string): Session => ({
    ...workingSession(sid),
    status: "idle",
    state: "idle",
  } as Session);

  it("never lets an earlier stop's late settled response unlock a newer stop in flight", async () => {
    const interruptMod = await import("../../lib/interrupt-agent");
    const first = deferred<{ settled?: boolean; state?: string }>();
    const second = deferred<{ settled?: boolean; state?: string }>();
    let callCount = 0;
    vi.spyOn(interruptMod, "interruptAgent").mockImplementation(() => {
      callCount += 1;
      return callCount === 1 ? first.promise : second.promise;
    });

    setSession(workingSession("p2-settled"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-settled" />));
    await flush();

    // Start Stop #1 (in flight).
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(1);
    expect(stopBtn()?.disabled).toBe(true);

    // Session settles idle while Stop #1 is still in flight, then a new foreground turn starts.
    setSession(idleSession("p2-settled"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-settled" />));
    await flush();
    setSession(workingSession("p2-settled"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-settled" />));
    await flush();
    expect(stopBtn()?.disabled).toBe(false);

    // Start Stop #2 (also in flight).
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(2);
    expect(stopBtn()?.disabled).toBe(true);

    // Stop #1 resolves late with settled: true — MUST NOT unlock Stop #2.
    await act(async () => {
      first.resolve({ settled: true });
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Clicking Stop again while Stop #2 is still in flight must remain deduplicated.
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(2);

    // Only Stop #2 settling unlocks Stop.
    await act(async () => {
      second.resolve({ settled: true });
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(false);
  });

  it("never lets an earlier stop's late unsettled response arm a 5s timer that prematurely unlocks a newer stop", async () => {
    vi.useFakeTimers();
    const interruptMod = await import("../../lib/interrupt-agent");
    const first = deferred<{ settled?: boolean; state?: string }>();
    const second = deferred<{ settled?: boolean; state?: string }>();
    let callCount = 0;
    vi.spyOn(interruptMod, "interruptAgent").mockImplementation(() => {
      callCount += 1;
      return callCount === 1 ? first.promise : second.promise;
    });

    setSession(workingSession("p2-timer"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-timer" />));
    await flush();

    // Start Stop #1.
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(1);

    // Turn settles early -> Stop #2 starts and remains in flight.
    setSession(idleSession("p2-timer"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-timer" />));
    await flush();
    setSession(workingSession("p2-timer"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-timer" />));
    await flush();

    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(callCount).toBe(2);
    expect(stopBtn()?.disabled).toBe(true);

    // Stop #1 resolves late WITHOUT settled: true (previously armed a 5s STOP_SETTLE_MS timer unconditionally).
    await act(async () => {
      first.resolve({});
      await Promise.resolve();
    });
    await flush();

    // Advance past STOP_SETTLE_MS (5_000ms): Stop #2 is STILL in flight and must stay locked.
    await act(async () => { vi.advanceTimersByTime(5_500); });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Stop #2 finally resolves unsettled -> its own 5s timer unlocks after 5_000ms.
    await act(async () => {
      second.resolve({});
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);
    await act(async () => { vi.advanceTimersByTime(4_900); });
    expect(stopBtn()?.disabled).toBe(true);
    await act(async () => { vi.advanceTimersByTime(200); });
    await flush();
    expect(stopBtn()?.disabled).toBe(false);
  });

  it("never lets an earlier stop's late rejection unlock a newer stop in flight", async () => {
    const interruptMod = await import("../../lib/interrupt-agent");
    const first = deferred<{ settled?: boolean; state?: string }>();
    const second = deferred<{ settled?: boolean; state?: string }>();
    let callCount = 0;
    vi.spyOn(interruptMod, "interruptAgent").mockImplementation(() => {
      callCount += 1;
      return callCount === 1 ? first.promise : second.promise;
    });

    setSession(workingSession("p2-reject"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-reject" />));
    await flush();

    await act(async () => { stopBtn()!.click(); });
    await flush();

    setSession(idleSession("p2-reject"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-reject" />));
    await flush();
    setSession(workingSession("p2-reject"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-reject" />));
    await flush();

    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Stop #1 rejects late — MUST NOT unlock Stop #2.
    await act(async () => {
      first.reject(new Error("stale error"));
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    await act(async () => {
      second.resolve({ settled: true });
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(false);
  });

  it("resets stopping lock and isolates timers when switching sessions and on unmount", async () => {
    vi.useFakeTimers();
    const first = deferred<Response>();
    const second = deferred<Response>();
    const urls: string[] = [];

    vi.stubGlobal("fetch", vi.fn((input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) {
        urls.push(url);
        return urls.length === 1 ? first.promise : second.promise;
      }
      return Promise.resolve(Response.json({}));
    }));

    setSession(workingSession("p2-switch-1"));
    setSession(workingSession("p2-switch-2"));
    await act(async () => root.render(<ChatView mid="hub" sid="p2-switch-1" />));
    await flush();

    // Start Stop on session 1.
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Switch to session 2: session 2 must not inherit session 1's stopping lock.
    await act(async () => root.render(<ChatView mid="hub" sid="p2-switch-2" />));
    await flush();
    expect(stopBtn()?.disabled).toBe(false);

    // Start Stop on session 2.
    await act(async () => { stopBtn()!.click(); });
    await flush();
    expect(urls).toEqual(["/api/v1/sessions/hub/p2-switch-1/interrupt", "/api/v1/sessions/hub/p2-switch-2/interrupt"]);
    expect(stopBtn()?.disabled).toBe(true);

    // Session 1's stop resolves late with settled: true -> MUST NOT unlock session 2.
    await act(async () => {
      first.resolve(Response.json({ ok: true, settled: true }));
      await Promise.resolve();
    });
    await flush();
    expect(stopBtn()?.disabled).toBe(true);

    // Session 2 resolves unsettled (arms 5s timer), then unmount clears pending timer cleanly.
    const clearSpy = vi.spyOn(globalThis, "clearTimeout");
    await act(async () => {
      second.resolve(Response.json({ ok: true }));
      await Promise.resolve();
    });
    await flush();
    const clearsBeforeUnmount = clearSpy.mock.calls.length;
    await act(async () => root.unmount());
    expect(clearSpy.mock.calls.length).toBeGreaterThan(clearsBeforeUnmount);
    await act(async () => { vi.advanceTimersByTime(6_000); });
  });

  it("keeps the foreground Stop while a tool call is unresolved even when background_working is set (#40410)", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) {
        interrupts.push(url);
        return Response.json({ ok: true });
      }
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      status: "working",
      state: "working",
      state_since: "2026-12-24T07:40:52Z",
      background_working: true,
      background: [shellTask],
      capabilities: { send: true, interrupt: true },
    } as Session);

    // The last segment streams an interim sentence and then a long Bash call whose result has not arrived yet.
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Trace the lineage", ts: "2026-12-24T07:39:48Z" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "能查血缘。先看宽表的返回结构。", ts: "2026-12-24T07:40:28Z" },
      { id: "a1#1", seq: 3, role: "assistant", kind: "tool_use", tool_use_id: "call-long-bash", tool_name: "Bash",
        tool_input: { command: "python3 crawl.py" }, ts: "2026-12-24T07:40:52Z" },
    ] as Item[];

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    // The turn is still foreground work: the composer Stop stays and Esc interrupts, instead of the finished-row action bar.
    expect(stopBtn()).not.toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).toEqual(["/api/v1/sessions/hub/c1/interrupt"]);

    // Once the tool result lands, the same hub flag folds the turn as background-only and Stop disappears.
    transcript.items = [
      ...transcript.items,
      { id: "u2#0", seq: 4, role: "user", kind: "tool_result", tool_use_id: "call-long-bash",
        content: "Exit code 1\nDone", ts: "2026-12-24T07:43:43Z" } as Item,
    ];
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(stopBtn()).toBeNull();
  });

  it("hides Stop and does not interrupt when an interrupted turn leaves a resultless tool while background work runs (#40411 follow-up)", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) {
        interrupts.push(url);
        return Response.json({ ok: true });
      }
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      status: "working",
      state: "working",
      state_since: "2026-12-24T08:05:00Z",
      background_working: true,
      background: [shellTask],
      capabilities: { send: true, interrupt: true },
    } as Session);

    // The user interrupted the turn while the Bash call was unresolved; the hub records the canonical Interrupted
    // notice and closes the turn, but the tool_use stays without a result (share_projection_test.go).
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Run the long suite", ts: "2026-12-24T08:04:00Z" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Starting the tests.", ts: "2026-12-24T08:04:10Z" },
      { id: "a1#1", seq: 3, role: "assistant", kind: "tool_use", tool_use_id: "call-interrupted-bash", tool_name: "Bash",
        tool_input: { command: "npm test -- --run" }, ts: "2026-12-24T08:04:12Z" },
      { id: "n1#0", seq: 4, role: "system", kind: "notice", text: "Interrupted", ts: "2026-12-24T08:05:00Z" }, // i18n-ignore: transcript marker
    ] as Item[];

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    // The closing notice wins over the missing tool result: only the background task is running, so no Stop and Esc
    // must not POST /interrupt (the hub rejects a plain interrupt of a background-only turn with turn_over_background).
    expect(stopBtn()).toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).toEqual([]);
  });

  it("keeps Stop for a genuinely running foreground tool with background work and no closing record (#40411 follow-up)", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) {
        interrupts.push(url);
        return Response.json({ ok: true });
      }
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      status: "working",
      state: "working",
      state_since: "2026-12-24T08:10:00Z",
      background_working: true,
      background: [shellTask],
      capabilities: { send: true, interrupt: true },
    } as Session);

    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Keep watching the build", ts: "2026-12-24T08:09:00Z" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "tool_use", tool_use_id: "call-live-bash", tool_name: "Bash",
        tool_input: { command: "tail -f build.log" }, ts: "2026-12-24T08:10:00Z" },
    ] as Item[];

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    expect(stopBtn()).not.toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).toEqual(["/api/v1/sessions/hub/c1/interrupt"]);
  });

  it("shows Stop again when a new foreground turn starts after the interrupted resultless tool (#40411 follow-up)", async () => {
    const interrupts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: string | URL | Request) => {
      const url = String(input);
      if (url.endsWith("/interrupt")) {
        interrupts.push(url);
        return Response.json({ ok: true });
      }
      return Response.json({});
    }));

    setSession({
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant",
      cwd: "/code",
      assistant: true,
      status: "working",
      state: "working",
      state_since: "2026-12-24T08:15:00Z",
      background_working: true,
      background: [shellTask],
      capabilities: { send: true, interrupt: true },
    } as Session);

    // The interrupted turn stays in the transcript, then the user starts a new turn whose tool is genuinely running.
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Run the long suite", ts: "2026-12-24T08:04:00Z" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "tool_use", tool_use_id: "call-interrupted-bash", tool_name: "Bash",
        tool_input: { command: "npm test -- --run" }, ts: "2026-12-24T08:04:12Z" },
      { id: "n1#0", seq: 3, role: "system", kind: "notice", text: "Interrupted", ts: "2026-12-24T08:05:00Z" }, // i18n-ignore: transcript marker
      { id: "u2#0", seq: 4, role: "user", kind: "text", text: "Now inspect the hang instead", ts: "2026-12-24T08:14:00Z" },
      { id: "a2#0", seq: 5, role: "assistant", kind: "tool_use", tool_use_id: "call-new-bash", tool_name: "Bash",
        tool_input: { command: "ps aux | grep node" }, ts: "2026-12-24T08:15:00Z" },
    ] as Item[];

    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    expect(stopBtn()).not.toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).toEqual(["/api/v1/sessions/hub/c1/interrupt"]);
  });
});

describe("foreground work after a background task wakes the Assistant", () => {
  const wakeAt = "2026-12-24T08:20:00Z";
  const interruptPath = "/api/v1/sessions/hub/c1/interrupt";
  const interrupts = vi.fn();
  const oldTool: Item = {
    id: "a1#1", seq: 3, role: "assistant", kind: "tool_use", tool_use_id: "old-bash", tool_name: "Bash",
    tool_input: { command: "sleep 30" },
  };
  const interrupted: Item = { id: "n1#0", seq: 4, role: "system", kind: "notice", text: "Interrupted" }; // i18n-ignore: transcript marker
  const duration: Item = { id: "d1#0", seq: 4, role: "system", kind: "turn_duration" as Item["kind"] };
  const wake: Item = {
    id: "w1#0", seq: 5, role: "system", kind: "notice", wake: true, ts: wakeAt,
    text: "Background timer completed.",
    task: { kind: "shell", task_id: timerTask.id, status: "completed" },
  };
  const checking: Item = {
    id: "a2#0", seq: 6, role: "assistant", kind: "text", text: "Checking the timer output.",
  };
  const newTool: Item = {
    id: "a2#1", seq: 7, role: "assistant", kind: "tool_use", tool_use_id: "new-bash", tool_name: "Bash",
    tool_input: { command: "sleep 60" },
  };
  const thinking: Item = { id: "a2#0", seq: 6, role: "assistant", kind: "thinking", text: "Reviewing the result." };

  beforeEach(() => {
    interrupts.mockClear();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).endsWith("/interrupt")) interrupts(String(input), init?.method);
      return Response.json({ ok: true });
    }));
    setSession({
      ...captured.sessions["hub/c1"]!,
      assistant: true,
      status: "working",
      state: "working",
      background_working: true,
      background: [shellTask],
      capabilities: { send: true, interrupt: true },
    });
  });

  const draw = async (...items: Item[]) => {
    transcript.items = [...transcript.items, ...items];
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
  };

  it.each([
    { ending: "turn_duration", prior: [duration] },
    { ending: "Interrupted with an unresolved tool", prior: [oldTool, interrupted] },
  ])("keeps Stop and Esc for a new tool after $ending", async ({ prior }) => {
    await draw(...prior, wake, checking, newTool);

    expect.soft(visible(stopBtn())).toBe(true);
    const liveWork = host.querySelector('[data-work-group="live"]');
    expect.soft(liveWork?.querySelector(":scope > button")?.getAttribute("aria-expanded")).toBe("false");
    const interimAnswer = host.querySelector('[data-answer][data-items~="a2#0"]');
    expect.soft(interimAnswer?.closest("[data-segment]")?.querySelector("[data-reply-bar]") ?? null).toBeNull();
    pressEscape();
    await flush();
    expect(interrupts.mock.calls).toEqual([[interruptPath, "POST"]]);
  });

  it("hides Stop after the woken turn answers and closes, even with an old unresolved tool", async () => {
    const reply = { ...checking, text: "The timer finished successfully." };
    await draw(oldTool, interrupted, wake, reply);
    expect(stopBtn()).toBeNull();

    await draw({ ...duration, id: "d2#0", seq: 7 });
    expect(stopBtn()).toBeNull();
    expect(host.querySelector('[data-work-group="live"]')).toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).not.toHaveBeenCalled();
  });

  it("keeps the foreground live when the woken turn starts thinking while background work remains", async () => {
    await draw(duration, wake, thinking);

    expect(visible(stopBtn())).toBe(true);
    expect(host.querySelector('[data-work-group="live"]')).not.toBeNull();
  });

  it("hides Stop and ignores Esc after a task notice before the opener's duration", async () => {
    await draw({ ...wake, role: "user", kind: "text", wake: false }, newTool,
      { ...duration, seq: 8, turn_duration: { user_item_id: "u1#0" } } as Item);
    expect(stopBtn()).toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).not.toHaveBeenCalled();
  });

  it("keeps Stop and Esc for a same-record patrol after a tool result and late owner duration", async () => {
    await draw(
      { id: "entry#0", seq: 5, role: "user", kind: "text", text: "Owner" },
      { id: "entry#1", seq: 5, role: "user", kind: "tool_result", tool_use_id: "previous" },
      { id: "entry#2", seq: 5, role: "user", kind: "text", text: "Patrol" },
      newTool, { ...duration, seq: 8, turn_duration: { user_item_id: "entry#0" } } as Item,
    );
    expect(visible(stopBtn())).toBe(true);
    pressEscape();
    await flush();
    expect(interrupts.mock.calls).toEqual([[interruptPath, "POST"]]);
  });

  it("keeps Stop and Esc for the live tool when a late duration names the previous input", async () => {
    const lateDuration: Item = {
      id: "d0#0", seq: 8, role: "system", kind: "turn_duration" as Item["kind"],
      turn_duration: { duration_ms: 1000, source: "test", user_item_id: "u1#0" },
    } as Item;
    await draw(wake, newTool, lateDuration);

    expect.soft(visible(stopBtn())).toBe(true);
    expect(host.querySelector('[data-work-group="live"]')).not.toBeNull();
    pressEscape();
    await flush();
    expect(interrupts.mock.calls).toEqual([[interruptPath, "POST"]]);
  });

  it("keeps Stop and Esc when a wake is still queued inside the running turn", async () => {
    const queuedWake: Item = { ...wake, id: "wq#0", seq: 8, queued: true };
    await draw(newTool, queuedWake);

    expect.soft(visible(stopBtn())).toBe(true);
    expect(host.querySelector('[data-work-group="live"]')).not.toBeNull();
    pressEscape();
    await flush();
    expect(interrupts.mock.calls).toEqual([[interruptPath, "POST"]]);
  });

  it.each([1, 2])("keeps Stop and Esc for a running tool after %i queued follow-ups", async (count) => {
    const followUps = [8, 9].slice(0, count).map((seq): Item =>
      ({ id: `q${seq}#0`, seq, role: "user", kind: "text", text: "Also check the logs", queued: true }));
    await draw(newTool, ...followUps);

    expect.soft(visible(stopBtn())).toBe(true);
    pressEscape();
    await flush();
    expect(interrupts.mock.calls).toEqual([[interruptPath, "POST"]]);
  });

  it("hides Stop when the turn a follow-up joined was interrupted with its tool unresolved", async () => {
    await draw({ ...oldTool }, { ...interrupted, id: "q4#0", role: "user", kind: "text", text: "Also", queued: true },
      { ...interrupted, seq: 5 });
    expect(stopBtn()).toBeNull();
    pressEscape();
    await flush();
    expect(interrupts).not.toHaveBeenCalled();
  });

  it("uses the wake time to wait for a lagging session status", async () => {
    vi.spyOn(Date, "now").mockReturnValue(Date.parse(wakeAt) + 1_000);
    transcript.streamEnded = true;
    transcript.streamEndedThrough = interrupted.seq;
    setSession({
      ...captured.sessions["hub/c1"]!,
      state: "idle",
      status: "idle",
      background_working: false,
    });
    await draw(oldTool, interrupted, wake, thinking);

    expect(visible(stopBtn())).toBe(true);
    expect(host.querySelector('[data-work-group="live"]')).not.toBeNull();
  });
});
