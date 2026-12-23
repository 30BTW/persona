// @vitest-environment jsdom
// The Collab group's seat picker searches the hub for the Agents the page does not hold (#39431): the page's matches at
// once, the hub's after them, and an Agent picked from the hub's finds stays picked when the search changes.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { initI18n, t } from "../../i18n";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { CollabGroupModal } from "./CollabGroupModal";

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (load) => ({ ...await load<typeof import("../../lib/api")>(), api: (path: string, init?: RequestInit) => api(path, init) }));
vi.mock("react-dom", async (original) => ({ ...(await original<typeof import("react-dom")>()), createPortal: (children: React.ReactNode) => children }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = getState();
const before = { ...state };
const agent = (sid: string, title: string, minutesAgo: number): Session =>
  ({ machine_id: "mac", session_id: sid, title, cwd: `/code/${sid}`, status: "idle", state: "idle", updated_at: new Date(Date.now() - minutesAgo * 60_000).toISOString() }) as Session;
const near = agent("near", "Release checklist", 5);
const older = agent("older", "Release notes draft", 60 * 30);
const key = (s: Session) => JSON.stringify([s.machine_id, s.session_id]);
const page = (rows: Session[]) => ({ sessions: rows, search_hits: Object.fromEntries(rows.map((s) => [key(s), { score: 85 }])), has_more: false, revision: "r1", total: rows.length });

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] });
  await initI18n("en");
  api.mockReset();
  api.mockImplementation(async (path: string) => {
    const url = new URL(path, "http://hub.invalid");
    if (url.pathname === "/sessions" && url.searchParams.has("search")) return page([near, older]);
    return new Promise(() => {});
  });
  Object.assign(state, {
    loaded: true,
    features: ["sessions_list", "sessions_search"],
    machines: [{ id: "mac", name: "Work Mac", online: true }],
    sessions: {},
    sessionSummaries: [near],
    assistant: { machine_id: "hub", conversations: [] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(state, before);
  vi.useRealTimers();
  await initI18n("zh-Hans");
});

const settle = async (ms = 300) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const candidates = () => [...document.querySelectorAll<HTMLElement>("[data-collab-candidate]")].map((el) => el.dataset.collabCandidate);
async function type(q: string) {
  const field = document.querySelector<HTMLInputElement>('input[type="search"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, q);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("the Collab group's seat picker and the hub's search", () => {
  it("lists the page's match at once and the hub's after it, and keeps a picked find when the search changes", async () => {
    act(() => root.render(<CollabGroupModal open onClose={() => {}} onCreated={() => {}} />));
    await type("release");
    expect(candidates()).toEqual(["coding:mac/near"]);
    await settle();
    expect(candidates()).toEqual(["coding:mac/near", "coding:mac/older"]);
    await act(async () => document.querySelector<HTMLInputElement>('[data-collab-candidate="coding:mac/older"] input')!.click());
    expect(document.body.textContent).toContain(t("messages.collab_selected", { count: 1 }));
    await type("");
    expect(candidates()).toContain("coding:mac/older");
    expect(document.querySelector<HTMLInputElement>('[data-collab-candidate="coding:mac/older"] input')!.checked).toBe(true);
  });
});
