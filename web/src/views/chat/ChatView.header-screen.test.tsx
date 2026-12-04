// @vitest-environment jsdom
// A chat's Screen button (#22670): the live screen of the computer the conversation runs on, opened in the side panel
// beside the chat, where that computer shares its screen (lib/screen-offer.ts showsScreen); a Persona chat that switched
// computers shows the one it runs on now. On a phone the entry is the ⋯'s, in the session section under More.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Machine, Session } from "../../lib/types";

const media = vi.hoisted(() => {
  const state = { phone: false };
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    media: query,
    get matches() { return state.phone ? /max-width: (639|767|1023)px|hover: none|pointer: coarse/.test(query) : /pointer: *fine|hover: *hover/.test(query); },
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  return state;
});

const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "", loadingEarlier: false }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { Header } = await import("./ChatView");
const { getState, reset } = await import("../../lib/store");
const { closePanel, getPanel } = await import("../../lib/panel");
const { openAgentMore } = await import("../../test/agent-menu");
const { initI18n, t } = await import("../../i18n");
const { registerModule, resetModulesForTest } = await import("../../core/module-host");
const { SCREEN_PAGE } = await import("../../lib/screen-offer");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const SCREEN = () => t("chat-chatview.screen");
const sharing = { id: "mac", name: "Mac Studio", online: true, computer: { enabled: true, screen_sharing: true } } as Machine;
const agent = { machine_id: "mac", session_id: "s1", title: "Checks", cwd: "/code", status: "idle", state: "idle" } as Session;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const header = () => host.querySelector("header")!;
const screenButton = () => header().querySelector<HTMLButtonElement>(`button[aria-label="${SCREEN()}"]`);
const draw = (session: Session) => act(() => root.render(<Header session={session} title={session.title ?? ""} machineName="Test" siblings={[]} onInterrupt={() => {}} />));

beforeEach(async () => {
  await initI18n("zh-Hans");
  media.phone = false;
  // a synthetic module draws the screen page (the core-only lane has none of the real ones)
  resetModulesForTest();
  registerModule({ id: "live-screen", title: () => "Live screen", description: () => "", standalonePages: [SCREEN_PAGE], load: async () => ({ Standalone: () => null }) });
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  act(() => closePanel());
  host.remove();
  reset();
  resetModulesForTest();
  vi.unstubAllGlobals();
});

describe("a chat's Screen button", () => {
  it("opens the computer's live screen in the side panel and closes it again", () => {
    Object.assign(getState(), { machines: [sharing] });
    draw(agent);
    expect(screenButton()).not.toBeNull();
    act(() => screenButton()!.click());
    expect(getPanel()).toEqual({ kind: "screen", mid: "mac" });
    act(() => screenButton()!.click());
    expect(getPanel()).toBeNull();
  });

  it("is not there where the computer shares no screen, is offline, or no module draws the screen", () => {
    Object.assign(getState(), { machines: [{ ...sharing, computer: { enabled: true, screen_sharing: false } }] });
    draw(agent);
    expect(screenButton()).toBeNull();
    Object.assign(getState(), { machines: [{ ...sharing, online: false }] });
    draw({ ...agent, session_id: "s2" });
    expect(screenButton()).toBeNull();
    resetModulesForTest();
    Object.assign(getState(), { machines: [sharing] });
    draw({ ...agent, session_id: "s3" });
    expect(screenButton()).toBeNull();
  });

  it("shows a switched Persona chat's current computer", () => {
    Object.assign(getState(), { machines: [{ id: "hub", name: "Hub", online: true } as Machine, sharing] });
    const persona = { machine_id: "hub", execution_machine_id: "mac", session_id: "c1", title: "Persona", status: "idle", state: "idle", assistant: true, agent: "claude" } as Session;
    act(() => root.render(<Header session={persona} title="Persona" machineName="Hub" siblings={[]} onInterrupt={() => {}} assistant />));
    act(() => screenButton()!.click());
    expect(getPanel()).toEqual({ kind: "screen", mid: "mac" });
  });

  it("is the ⋯'s on a phone, in the session section", async () => {
    media.phone = true;
    Object.assign(getState(), { machines: [sharing] });
    draw(agent);
    await flush();
    act(() => header().querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-chatview.more_actions")}"]`)!.click());
    await flush();
    const more = openAgentMore();
    const row = [...more.querySelectorAll<HTMLElement>('[role^="menuitem"]')].find((r) => r.textContent?.includes(SCREEN()));
    expect(row).toBeDefined();
    act(() => row!.click());
    expect(getPanel()).toEqual({ kind: "screen", mid: "mac" });
  });
});
