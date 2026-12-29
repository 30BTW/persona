// @vitest-environment jsdom
// The full cold-start sequence for the Inbox way back on a direction's persistent conversation: a cached ChatView can
// mount before the assistant profile answers, while a legacy Inbox item already sits in memory. The direction must not
// flash a way back from that handling link, start an Inbox list read, or keep the strip once the profile names it a
// direction; a direct Inbox origin stays authoritative through the same sequence.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("../../lib/panel", async (load) => ({ ...(await load<typeof import("../../lib/panel")>()), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../../lib/store", async (load) => ({
  ...(await load<typeof import("../../lib/store")>()),
  listenSession: () => () => {},
}));

import { reloadInbox, resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { applyCompleteSessions, reset } from "../../lib/store";
import type { Session } from "../../lib/types";
import { ChatView } from "../shell/chat/ChatView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

beforeAll(async () => {
  await import("./InboxBack");
  await import("../assistant/HandoffCard");
});

const item = (id: string, extra: Partial<InboxItem> = {}): InboxItem => ({
  id, source: "connector", kind: "dm", account: "account", account_name: "Account", title: `Title ${id}`, preview: "", count: 1, ...extra,
});
const row = (extra: Partial<Session> = {}): Session => ({
  machine_id: "m1", session_id: "s1", title: "Direction", cwd: "", status: "idle", state: "idle", assistant: true, ...extra,
});
const directionProfile = { machine_id: "m1", main: "main", leaders: ["s1"], conversations: [] };

let host: HTMLDivElement;
let root: Root;
let fetchMock: ReturnType<typeof vi.fn>;
const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });
const inboxLists = () => fetchMock.mock.calls.map(([url]) => String(url)).filter((url) => url.includes("/inbox?"));

beforeEach(() => {
  resetInboxForTests();
  localStorage.clear();
  history.replaceState(null, "", "/s/m1/s1");
  fetchMock = vi.fn(async (url: string) => Response.json(String(url).includes("/inbox?") ? { items: [] } : {}));
  vi.stubGlobal("fetch", fetchMock);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  history.replaceState(null, "", "/");
  reset();
  resetInboxForTests();
  vi.unstubAllGlobals();
});

describe("a direction conversation's Inbox way back across a cold start", () => {
  it("waits for the profile, then shows no way back and starts no list read for a legacy handling link", async () => {
    const linked = item("handed", { handling: { state: "done", machine_id: "m1", session_id: "s1" } });
    fetchMock.mockImplementation(async (url: string) => Response.json(String(url).includes("/inbox?") ? { items: [linked] } : {}));
    await act(async () => { await reloadInbox(); });
    fetchMock.mockClear();

    // Cold start: the cached conversation renders before the assistant profile answers.
    act(() => applyCompleteSessions([row()], [], { assistant: null, loaded: false, assistantError: null }));
    act(() => root.render(<ChatView mid="m1" sid="s1" assistant />));
    for (let i = 0; i < 6; i++) await settle();
    expect(host.querySelector("[data-inbox-back]")).toBeNull();
    expect(inboxLists()).toEqual([]);

    // The profile arrives and names this conversation a direction: still no strip and no list read.
    act(() => applyCompleteSessions([row()], [], { assistant: directionProfile, loaded: true }));
    for (let i = 0; i < 6; i++) await settle();
    expect(host.querySelector("[data-inbox-back]")).toBeNull();
    expect(inboxLists()).toEqual([]);
  });

  it("keeps the way back for a direction conversation opened directly from its Inbox item", async () => {
    const direct = item("matter", { title: "Launch planning" });
    fetchMock.mockImplementation(async (url: string) => Response.json(String(url).includes("/inbox?") ? { items: [direct] } : {}));
    await act(async () => { await reloadInbox(); });
    fetchMock.mockClear();

    const directRow = row({ origin: "inbox", origin_ref: "matter" });
    act(() => applyCompleteSessions([directRow], [], { assistant: null, loaded: false, assistantError: null }));
    act(() => root.render(<ChatView mid="m1" sid="s1" assistant />));
    await vi.waitFor(() => expect(host.querySelector("[data-inbox-back]")).not.toBeNull(), { timeout: 2_000 });
    expect(host.querySelector("[data-inbox-back] button")?.textContent).toContain("Launch planning");
    expect(inboxLists()).toEqual([]);

    // The profile calling it a direction does not hide an explicit Inbox origin.
    act(() => applyCompleteSessions([directRow], [], { assistant: directionProfile, loaded: true }));
    for (let i = 0; i < 6; i++) await settle();
    expect(host.querySelector("[data-inbox-back]")).not.toBeNull();
    expect(host.querySelector(`button[aria-label="${t("chat-backstrip.handoff_dismiss")}"]`)).not.toBeNull();
  });
});
