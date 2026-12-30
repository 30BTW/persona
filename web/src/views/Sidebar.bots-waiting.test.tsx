// @vitest-environment jsdom
// Bots that wait for you, in the real sidebar on a paging hub (#50239): they come first, Needs you counts and lists the
// same rows on a hub that files them so and on one that files them as Seen, and the phone's sidebar button says how many.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: ({ count, getItemKey }: { count: number; getItemKey: (i: number) => string }) => ({
    getVirtualItems: () => Array.from({ length: count }, (_, index) => ({ index, key: getItemKey(index), start: index * 32 })),
    getTotalSize: () => count * 32,
    measureElement: () => {},
    scrollToIndex: () => {},
  }),
}));
import { initI18n, t } from "../i18n";
import { refreshAgentSessions, resetAgents, setAgentListMode, togglePin, updateAgentPrefs, type AgentSession } from "../lib/agents";
import { loadPages } from "../lib/lazy-page";
import { SESSIONS_LIST_FEATURE } from "../lib/session-list";
import { STATE_LABEL } from "../lib/state-labels";
import { getState, reset } from "../lib/store";
import { ChatSidebarButton } from "./ShellSwitch";
import { Sidebar } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const bot = (key: string, at: number, status = "idle"): AgentSession => ({
  id: `bot_${key}:endpoint`, source: `bot_${key}`, sessionKey: "endpoint", accountId: key, provider: "bot", title: `Bot ${key}`, kind: "bot", canSend: true, unreadCount: 0, rankTimeMs: at,
  bot: { machineId: "studio", sessionId: `chat-${key}`, status, ...(status === "needs_you" ? { needsYou: 2, ask: `Ask ${key}?` } : {}) },
});
const response = (body: unknown) => new Response(JSON.stringify(body));
let host: HTMLDivElement, root: Root;
let listed: AgentSession[];
let filesWaiting: boolean; // a hub from #50238 on; an older one says such a bot is Seen
let asked: string[];
const wait = async () => { for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 20)); }); };
const names = () => [...host.querySelectorAll("aside [data-session-row] a")].filter((a) => a.querySelector("[data-bot-avatar]")).map((a) => /Bot [a-z]/.exec(a.textContent ?? "")![0]);
const chip = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("aside [data-paged-sessions=personal] [role=radio]")].find((b) => b.getAttribute("aria-label")?.startsWith(label));

beforeAll(loadPages);
beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetAgents();
  asked = [];
  listed = [bot("a", 9), bot("b", 8, "needs_you"), bot("c", 7), bot("d", 6, "needs_you"), bot("e", 5)];
  const stateOf = (s: AgentSession) => (filesWaiting && s.bot?.status === "needs_you" ? "needs_you" : "idle");
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const { pathname: path, searchParams: q } = new URL(url, "https://example.invalid");
    if (init?.method === "PUT") return new Response(init.body as string);
    if (path === "/api/v1/agents/sessions") {
      if (q.get("state")) asked.push(q.get("state")!);
      const found = listed.filter((s) => !q.get("state") || stateOf(s) === q.get("state"));
      const state: Record<string, number> = {};
      for (const s of found) state[stateOf(s)] = (state[stateOf(s)] ?? 0) + 1;
      const counts = { total: found.length, revision: "r1", group: {}, state, machine: {}, project: {} };
      return response(q.has("counts") ? counts : { sessions: found, remove: [], has_more: false, total: found.length, revision: "r1" });
    }
    if (path === "/api/v1/agents") return response({ sources: listed.map((s) => ({ source: s.source, enabled: true })) });
    if (path === "/api/v1/machines") return response({ machines: [{ id: "studio", name: "Studio", online: true }] });
    return response({});
  });
  getState().features = [SESSIONS_LIST_FEATURE];
  setAgentListMode(true);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await updateAgentPrefs((p) => ({ ...p, pins: [] }));
  act(() => root.unmount());
  host.remove();
  setAgentListMode(false);
  reset();
  resetAgents();
  vi.unstubAllGlobals();
});

describe.each([[true, "files them as Needs you"], [false, "files them as Seen"]])("bots that wait, on a hub that (%s) %s", (files) => {
  it("come first, then the pinned ones, and Needs you counts and lists just them", async () => {
    filesWaiting = files;
    await act(async () => { await refreshAgentSessions(); });
    await act(async () => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await wait();
    expect(names()).toEqual(["Bot b", "Bot d", "Bot a", "Bot c", "Bot e"]);
    await act(async () => { await updateAgentPrefs((p) => togglePin(togglePin(p, listed[4].id), listed[3].id)); });
    await wait();
    expect(names()).toEqual(["Bot d", "Bot b", "Bot e", "Bot a", "Bot c"]); // a pin moves its row at once
    const needs = chip(STATE_LABEL.needs_you)!;
    expect(needs.getAttribute("aria-label")).toBe(`${STATE_LABEL.needs_you} 2`); // two bots, however many questions
    await act(async () => needs.click());
    await wait();
    expect(names()).toEqual(["Bot d", "Bot b"]);
    expect(chip(STATE_LABEL.needs_you)!.getAttribute("aria-label")).toBe(`${STATE_LABEL.needs_you} 2`);
    expect(asked.includes("needs_you")).toBe(files); // the older hub's own answer would be an empty list
  });
});

it("says on the phone's sidebar button how many bots wait, when the header has no Agents count", async () => {
  filesWaiting = true;
  setAgentListMode(false);
  await act(async () => { await refreshAgentSessions(); });
  await act(async () => root.render(<ChatSidebarButton counted={false} onClick={() => {}} />));
  const label = () => host.querySelector("button")!.getAttribute("aria-label");
  expect(label()).toBe(t("shellswitch.waiting_label", { label: t("chat-chatview.sidebar"), count: 2 }));
  listed = [bot("a", 9)];
  await act(async () => { await refreshAgentSessions(); });
  expect(label()).toBe(t("chat-chatview.sidebar"));
  // with Agents in the header's switch, the switch has the number
  listed = [bot("b", 8, "needs_you")];
  localStorage.setItem("sidebar.agents.always_show", "1");
  await act(async () => { await refreshAgentSessions(); window.dispatchEvent(new StorageEvent("storage", { key: "sidebar.agents.always_show" })); });
  act(() => root.render(<ChatSidebarButton key="again" counted={false} onClick={() => {}} />));
  expect(label()).toBe(t("chat-chatview.sidebar"));
});
