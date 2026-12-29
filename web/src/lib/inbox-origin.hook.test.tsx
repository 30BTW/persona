// @vitest-environment jsdom
// A direction's persistent conversation is never tied to an Inbox item by an old handling/chain link, and reading its
// origin does not start an Inbox list read it has no use for.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { openFirstScreenGate } from "./first-screen-gate";
import { reloadInbox, resetInboxForTests, type InboxItem } from "./inbox";
import { useInboxOrigin } from "./inbox-origin";
import { applyCompleteSessions, getState, reset } from "./store";
import type { AssistantInfo, Session } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "machine-a";
const SID = "session";
const item = (id: string, extra: Partial<InboxItem> = {}): InboxItem => ({
  id, source: "connector", kind: "dm", account: "account", account_name: "Account", title: `Title ${id}`, preview: "", count: 1, ...extra,
});
const session = (extra: Partial<Session> = {}): Session => ({
  machine_id: MID, session_id: SID, title: "Direction", cwd: "/work", status: "idle", ...extra,
});

let host: HTMLDivElement;
let root: Root;
let previousAssistant: AssistantInfo | null = null;
let fetchMock: ReturnType<typeof vi.fn>;

beforeEach(() => {
  resetInboxForTests();
  previousAssistant = getState().assistant;
  fetchMock = vi.fn(async () => new Response(JSON.stringify({ items: [], cursor: "full" }), { status: 200, headers: { "Content-Type": "application/json" } }));
  vi.stubGlobal("fetch", fetchMock);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), { assistant: previousAssistant });
  reset();
  resetInboxForTests();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const inboxLists = () => fetchMock.mock.calls.map(([url]) => String(url)).filter((url) => url.includes("/inbox?"));
const settle = async () => { for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); }); };

describe("a direction conversation's Inbox origin", () => {
  it("ignores an item linked only through handling and starts no list read", async () => {
    const linked = item("handed", { handling: { state: "done", machine_id: MID, session_id: SID } });
    fetchMock.mockImplementation(async () => new Response(JSON.stringify({ items: [linked], cursor: "full" }), { status: 200, headers: { "Content-Type": "application/json" } }));
    await act(async () => { await reloadInbox(); });
    Object.assign(getState(), { assistant: { machine_id: MID, main: "main", leaders: [SID], conversations: [] } });
    fetchMock.mockClear();

    const Origin = () => <span data-origin>{useInboxOrigin(MID, SID, session())?.title ?? "none"}</span>;
    await act(async () => root.render(<Origin />));
    await settle();
    expect(host.querySelector("[data-origin]")?.textContent).toBe("none");
    expect(inboxLists()).toEqual([]);
  });

  it("keeps the way back for an ordinary conversation with the same link", async () => {
    const linked = item("handed", { handling: { state: "done", machine_id: MID, session_id: SID } });
    fetchMock.mockImplementation(async () => new Response(JSON.stringify({ items: [linked], cursor: "full" }), { status: 200, headers: { "Content-Type": "application/json" } }));
    await act(async () => { await reloadInbox(); });
    Object.assign(getState(), { assistant: { machine_id: MID, main: "main", leaders: ["other"], conversations: [] } });

    const Origin = () => <span data-origin>{useInboxOrigin(MID, SID, session())?.title ?? "none"}</span>;
    await act(async () => root.render(<Origin />));
    await settle();
    expect(host.querySelector("[data-origin]")?.textContent).toBe(linked.title);
  });

  it("waits for the assistant profile on cold start and never reads the list for a direction", async () => {
    const linked = item("handed", { handling: { state: "done", machine_id: MID, session_id: SID } });
    fetchMock.mockImplementation(async () => new Response(JSON.stringify({ items: [linked], cursor: "full" }), { status: 200, headers: { "Content-Type": "application/json" } }));
    openFirstScreenGate();
    Object.assign(getState(), { assistant: null, loaded: false, assistantError: null });
    fetchMock.mockClear();

    const Origin = () => <span data-origin>{useInboxOrigin(MID, SID, session({ assistant: true }))?.title ?? "none"}</span>;
    await act(async () => root.render(<Origin />));
    await settle();
    expect(inboxLists()).toEqual([]);
    expect(host.querySelector("[data-origin]")?.textContent).toBe("none");

    // The profile arrives and names this conversation a direction: still no list read and no way back.
    await act(async () => {
      applyCompleteSessions([session({ assistant: true })], [], {
        assistant: { machine_id: MID, main: "main", leaders: [SID], conversations: [] },
        loaded: true,
      });
    });
    await settle();
    expect(inboxLists()).toEqual([]);
    expect(host.querySelector("[data-origin]")?.textContent).toBe("none");
  });

  it("reads the list once the profile settles for an ordinary conversation on a cold start", async () => {
    const linked = item("handed", { handling: { state: "done", machine_id: MID, session_id: SID } });
    fetchMock.mockImplementation(async () => new Response(JSON.stringify({ items: [linked], cursor: "full" }), { status: 200, headers: { "Content-Type": "application/json" } }));
    openFirstScreenGate();
    Object.assign(getState(), { assistant: null, loaded: false, assistantError: null });
    fetchMock.mockClear();

    const Origin = () => <span data-origin>{useInboxOrigin(MID, SID, session())?.title ?? "none"}</span>;
    await act(async () => root.render(<Origin />));
    await settle();
    expect(inboxLists()).toEqual([]);

    await act(async () => {
      applyCompleteSessions([session()], [], {
        assistant: { machine_id: MID, main: "main", leaders: ["other"], conversations: [] },
        loaded: true,
      });
    });
    await settle();
    expect(inboxLists().length).toBeGreaterThan(0);
    expect(host.querySelector("[data-origin]")?.textContent).toBe(linked.title);
  });
});
