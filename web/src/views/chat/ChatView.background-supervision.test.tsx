// @vitest-environment jsdom
// Assistant background model rounds keep Send available without disabling foreground interruption.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { initI18n, t } from "../../i18n";

await initI18n("zh-Hans");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const captured = vi.hoisted(() => ({
  session: { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session,
  conn: "online" as "online" | "connecting" | "offline",
}));
const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "", streamEnded: false, streamEndedThrough: undefined as number | undefined }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) =>
      select({ ...store.getState(), conn: captured.conn, sessions: { hub: [captured.session] } }),
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", id: "c1" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView } = await import("./ChatView");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  await act(() => vi.dynamicImportSettled());
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
beforeEach(async () => {
  localStorage.clear();
  captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session;
  const { setOutbox } = await import("../../lib/store");
  for (const key of Object.keys((await import("../../lib/store")).getState().outbox)) setOutbox(key, []);
  transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "What should I do today?", ts: "2026-11-13T01:00:00Z" }];
  transcript.loading = false;
  transcript.streaming = "";
  transcript.streamEnded = false;
  transcript.streamEndedThrough = undefined;
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  await flush();
  host.remove();
  vi.unstubAllGlobals();
});

describe("Assistant background supervision composer (#21177)", () => {
  const stopBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-stop"]');
  const dockInterrupt = () => host.querySelector<HTMLButtonElement>(`[data-running-status] button[aria-label="${t("chat-runningstatusbar.interrupt")}"]`);
  const composerInput = () => host.querySelector<HTMLTextAreaElement>("textarea");
  const escapeKey = () => act(() => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  });
  it.each([
    '<persona-context kind="message-source">{"kind":"supervision","title":"Background check"}</persona-context>\nCheck the fictional task.',
    // i18n-ignore: legacy supervision protocol fixture.
    '📋 督办：你派出去的任务有 2 个要你处理\n<persona-supervision level="triage" />\n这是 Persona 的督办消息\nCheck the fictional task.',
  ].flatMap((text) => [true, false].map((assistantPage) => ({ text, assistantPage }))))("shows Send for a background supervision round, including its streamed output (%#)", async ({ text, assistantPage }) => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code",
      status: "working", state: "working", assistant: true,
      capabilities: { send: true, interrupt: true },
      queued: ["A relayed message"], queued_relayed: 1,
    } as Session;
    transcript.items = [{ id: "bg#0", seq: 1, role: "user", kind: "text", text }];
    transcript.streaming = "Checking the fictional task";
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant={assistantPage} />));
    await flush();

    expect(stopBtn()).toBeNull();
    expect(host.querySelector('[data-testid="composer-send"]')).not.toBeNull();
    expect(composerInput()?.getAttribute("placeholder")).not.toBe(t("chat-chatview.queue_placeholder"));
    expect(dockInterrupt()).not.toBeNull();

    const box = composerInput()!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "A new owner request");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expect(stopBtn()).toBeNull();
    const send = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
    expect(send.disabled).toBe(false);
    act(() => send.click());
    await flush();
    expect(fetchMock.mock.calls.some((args) => String(args[0]).endsWith("/messages") && String(args[1]?.body).includes("A new owner request"))).toBe(true);

    // The owner's next foreground turn remains interruptible even with background work present.
    transcript.items = [...transcript.items, { id: "owner#0", seq: 2, role: "user", kind: "text", text: "A new owner request" }];
    captured.session = { ...captured.session, background: [{ id: "task", kind: "monitor", description: "Background check", started_at: "2026-11-13T01:00:02Z" }] };
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant={assistantPage} />));
    await flush();
    expect(stopBtn()).not.toBeNull();
    escapeKey();
    await flush();
    expect(fetchMock.mock.calls.some((args) => String(args[0]).endsWith("/interrupt"))).toBe(true);
  });

  it.each([
    { source: "supervision", action: "button" },
    { source: "conversation", action: "Escape" },
  ] as const)("can interrupt an active $source round with $action, then loses the action when the turn settles", async ({ source, action }) => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}"));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      ...captured.session, status: "working", state: "working", assistant: true, agent: "claude",
      capabilities: { send: true, interrupt: true },
      queued: ["A relayed message"], queued_relayed: 1,
    };
    transcript.items = [
      { id: "bg#0", seq: 1, role: "user", kind: "text", text: "Check the report.", source: { kind: source } },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "One check finished." },
      { id: "wake#-1", seq: 3, role: "system", kind: "notice", wake: true, text: "Background task updated" },
    ];
    const render = () => act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    const stops = () => fetchMock.mock.calls.filter(([url]) => String(url).endsWith("/interrupt"));
    render();
    await flush();

    expect(stopBtn()).toBeNull();
    if (action === "Escape") escapeKey();
    else act(() => dockInterrupt()?.click());
    // A repeat press during the same request cannot interrupt twice.
    escapeKey();
    await flush();
    expect(stops()).toHaveLength(1);
    expect(stops()[0][1]?.method).toBe("POST");

    captured.session = {
      ...captured.session,
      background_working: true,
      background_waiting: true,
      background: [{ id: "monitor", kind: "monitor", description: "Wait for a report", started_at: "2026-11-13T01:00:00Z" }],
    };
    render();
    await flush();
    expect(dockInterrupt()).toBeNull();
    expect(stopBtn()).toBeNull();
    escapeKey();
    await flush();
    expect(stops()).toHaveLength(1);
  });

  it.each([
    { capabilities: { send: true, interrupt: false } },
    { view: { phase: "working", reason: { kind: "background", waiting: true }, rank: 32 } },
    { state: "idle", status: "idle" },
  ] satisfies Partial<Session>[])("keeps Interrupt hidden for an inactive or unavailable supervision round (%#)", async (override) => {
    const fetchMock = vi.fn(async (_url: string | URL | Request) => new Response("{}"));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      ...captured.session, status: "working", state: "working", assistant: true,
      capabilities: { send: true, interrupt: true }, ...override,
    };
    transcript.items = [
      { id: "bg#0", seq: 1, role: "user", kind: "text", text: "Check the report.", source: { kind: "supervision" } },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "The check finished." },
    ];
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    expect(dockInterrupt()).toBeNull();
    expect(stopBtn()).toBeNull();
    escapeKey();
    await flush();
    expect(fetchMock.mock.calls.some(([url]) => String(url).endsWith("/interrupt"))).toBe(false);
  });

  it("keeps supervision previews off the main timeline while the user queues a message", async () => {
    const preview = "Private background working notes.";
    captured.session = {
      ...captured.session, status: "working", state: "working", assistant: true,
      capabilities: { send: true, interrupt: true },
    };
    transcript.items.push(
      { id: "prior#0", seq: 2, role: "assistant", kind: "text", text: "The previous result." },
      { id: "bg#0", seq: 3, role: "user", kind: "text", text: "Background check", source: { kind: "supervision" } },
    );
    transcript.streaming = preview;
    const render = () => act(() => root.render(<ChatView mid="hub" sid="c1" assistant mainCache={{ scope: "test" }} />));
    render();
    await flush();
    const chat = host.querySelector("[data-chat-scroll]")!;
    expect(chat.textContent).toContain("The previous result.");
    expect(chat.querySelector("[data-supervision]")).toBeNull();
    expect(chat.textContent).not.toContain(preview);

    const box = composerInput()!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, "My next request.");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const send = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
    act(() => send.click());
    await flush();
    expect(chat.textContent).toContain("My next request.");
    expect(chat.textContent).not.toContain(preview);

    transcript.streamEnded = true;
    transcript.streamEndedThrough = 3;
    captured.session = { ...captured.session, status: "done", state: "idle" };
    render();
    await flush();
    expect(chat.querySelector("[data-supervision]")).toBeNull();
    expect(chat.textContent).not.toContain(preview);
  });

  it("keeps the previous finished reply's action bar while a supervision round runs (#todo)", async () => {
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Explain the deployment layers", ts: "2026-12-03T12:00:00Z" },
      { id: "a2#0", seq: 2, role: "assistant", kind: "text", text: "REPLY_BAR_MARKER the hub routes and the node runs.", ts: "2026-12-03T12:00:30Z" },
      { id: "u3#0", seq: 3, role: "user", kind: "text", text: "Running background inspection.", injected: { kind: "system", state: "supervise", level: "triage", line: "@supervision-inspection" }, ts: "2026-12-03T12:01:00Z" } as Item,
      { id: "t4#0", seq: 4, role: "assistant", kind: "tool_use", tool_use_id: "call4", tool_name: "Exec", tool_input: {}, ts: "2026-12-03T12:01:05Z" } as Item,
    ];
    transcript.streaming = "";
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code",
      status: "working", state: "working", assistant: true,
      capabilities: { send: true, interrupt: true },
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    // The finished reply keeps its whole action row (copy, translate, more) even though the session is working:
    // that work belongs to the folded background supervision round, not to this reply's exchange.
    const bar = host.querySelector("[data-reply-bar]");
    expect(bar, "previous reply action bar").not.toBeNull();
    expect(bar?.querySelector('[data-testid="reply-translate"]'), "translate button").not.toBeNull();
  });

});
