// @vitest-environment jsdom
// Bots on the page /a (#41197): the same row as the sidebar's in both lists, a bot's own chat in place of its address
// here, and for a bot whose chat no list has, a conversation that keeps the work behind one line a turn and never prints
// a block as JSON.
import { act, Fragment } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentBot, AgentMessage, AgentSession } from "../../lib/agents";

const state = vi.hoisted(() => ({
  features: [] as string[],
  interactions: [] as unknown[],
  list: { sessions: [] as unknown[], loaded: true, error: "", sources: null },
  page: {} as { session?: unknown; messages: unknown[]; hasMore: boolean; nextCursor?: string },
  older: [] as unknown[],
  reads: [] as string[],
  changed: new Set<(ids: string[]) => void>(),
}));
vi.mock("../../lib/agents", async (original) => ({
  ...(await original<typeof import("../../lib/agents")>()),
  useAgentList: () => state.list,
}));
vi.mock("../../lib/agent-more", async (original) => ({
  ...(await original<typeof import("../../lib/agent-more")>()),
  fetchHiddenSessions: async () => [],
  fetchAgentOutbox: async () => ({ outbox: [] }),
  fetchMessages: async (id: string, cursor?: string) => {
    state.reads.push(id);
    return cursor ? { messages: state.older, hasMore: false } : state.page;
  },
  markRead: async () => {},
  onAgentsChanged: (l: (ids: string[]) => void) => {
    state.changed.add(l);
    return () => state.changed.delete(l);
  },
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  useStore: <T,>(select: (s: { features: string[]; interactions: unknown[] }) => T): T => select({ features: state.features, interactions: state.interactions }),
}));
// the paged list reads its own rows; here it draws the ones the test lists, through the page's own renderRow
vi.mock("./PagedSessionList", () => ({ PagedSessionList: ({ renderRow }: { renderRow: (s: unknown) => React.ReactNode }) => <>{state.list.sessions.map((s, i) => <Fragment key={i}>{renderRow(s)}</Fragment>)}</> }));

import { AgentConversation, AgentsView } from "./AgentsView";
import { initI18n, t } from "../../i18n";
import { personalOutgoingStore, savePersonalOutgoing } from "../../lib/agent-outgoing";
import { setToken } from "../../lib/api";
import { personalAgentDraftKey } from "../../lib/agents";
import { storedPageDraft, storePageDraft } from "../../lib/drafts";
import { stateName } from "../../lib/state-labels";

vi.hoisted(() => {
  (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
});

const bot = (over: Partial<AgentBot> = {}): AgentSession => ({
  id: "bot_orca-1:endpoint", source: "bot_orca-1", sessionKey: "endpoint", provider: "bot", title: "Research bot", kind: "bot", canSend: true, unreadCount: 0, rankTimeMs: 1,
  bot: { machineId: "studio", agent: "codex", status: "idle", ...over },
});
const said = (id: string, role: string, ...blocks: AgentMessage["blocks"]): AgentMessage => ({ externalId: id, role, blocks, createTimeMs: Date.now(), position: Number(id.slice(1)) });
const text = (x: string) => ({ type: "text", text: x });

let root: Root;
let el: HTMLDivElement;
const flush = async () => { for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); }); };
const open = async (node: React.ReactNode = <AgentsView id="bot_orca-1:endpoint" onToggleSidebar={() => {}} />) => { await act(async () => root.render(node)); await flush(); };
const lines = () => [...el.querySelectorAll<HTMLElement>("[data-work-line]")];
const words = () => el.textContent ?? "";
const type = (value: string) => act(async () => {
  const box = el.querySelector("textarea")!;
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, value);
  box.dispatchEvent(new Event("input", { bubbles: true }));
});

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("synthetic-credential", "synthetic-device"); // what a message on its way is kept under
  state.features = [];
  state.interactions = [];
  state.list = { ...state.list, sessions: [] };
  state.page = { messages: [], hasMore: false };
  state.older = [];
  state.reads = [];
  state.changed.clear();
  history.replaceState(null, "", "/a/bot_orca-1%3Aendpoint");
  el = document.createElement("div");
  document.body.append(el);
  root = createRoot(el);
});
afterEach(() => {
  act(() => root.unmount());
  el.remove();
  setToken("");
  history.replaceState(null, "", "/");
});

describe("a bot's question line", () => {
  it("calls the chat that asks only what its card does (#50607)", async () => {
    history.replaceState(null, "", "/a");
    const helper = { id: "b", name: "Research bot", home: false };
    const waiting = [{ id: "q1", sessionId: "side", chatTitle: "Quarterly plan", ask: "Merge the fix today?" }, { id: "q2", chatTitle: "In the app only", ask: "Go on?" }];
    const lines = async (...cards: unknown[]) => {
      state.interactions = cards;
      state.list = { ...state.list, sessions: [bot({ status: "needs_you", needsYou: 2, sessionId: "6f1c", waiting })] };
      await open(<AgentsView key={JSON.stringify(cards)} onToggleSidebar={() => {}} />);
      return [...el.querySelectorAll("[data-bot-question]")].map((q) => q.lastElementChild!.textContent);
    };
    const card = { id: "i", machine_id: "studio", session_id: "side", kind: "question", bot: helper };
    const app = `${t("bot-chats.asked_in", { chat: "In the app only" })} · ${t("bot-chats.open_in_app", { app: "Orca" })}`;
    const named = [t("bot-chats.asked_in", { chat: "Quarterly plan" }), app], unnamed = [t("bot-chats.asked_in_untitled"), app];
    expect(await lines({ ...card, session_title: "Quarterly plan" })).toEqual(named);
    expect(await lines(card)).toEqual(unnamed);
    expect(await lines({ ...card, session_title: "Persona" })).toEqual(unnamed);
    expect(await lines({ ...card, machine_id: "attic" })).toEqual(named); // another computer's chat of the same id
  });
});

describe.each([["paged", ["sessions_list"]], ["legacy", []]])("bots in the %s list", (_, features) => {
  it("draw the sidebar's row and link to their chat; other rows stay as they were", async () => {
    state.features = features;
    history.replaceState(null, "", "/a");
    state.list.sessions = [bot({ status: "needs_you", needsYou: 1, ask: "Merge the fix today?", sessionId: "6f1c" }), { ...bot({ status: "paused" }), id: "bot_orca-2:endpoint", title: "Release bot" }, { id: "lark:a", title: "Cue", unreadCount: 2, rankTimeMs: 1 }];
    await open(<AgentsView onToggleSidebar={() => {}} />);
    const link = (name: string) => [...el.querySelectorAll<HTMLAnchorElement>("a")].find((a) => a.textContent?.includes(name))!;
    expect(link("Research bot").getAttribute("href")).toBe("/s/studio/6f1c");
    expect(link("Research bot").querySelector("[data-bot-line=needs_you]")?.textContent).toBe("Merge the fix today?");
    expect(link("Release bot").getAttribute("href")).toBe("/a/bot_orca-2%3Aendpoint");
    expect(link("Release bot").querySelector("[data-bot-line=paused]")?.textContent).toBe(stateName("paused"));
    expect(link("Cue").getAttribute("href")).toBe("/a/lark%3Aa");
    expect(link("Cue").querySelector("[data-bot-line], [data-bot-avatar]")).toBeNull();
    await act(async () => link("Research bot").click());
    expect(location.pathname).toBe("/s/studio/6f1c");
  });

  it("have the words left on a bot's own page in its chat's box once there is one", async () => {
    state.features = features;
    history.replaceState(null, "", "/a");
    storePageDraft(personalAgentDraftKey("bot_orca-1:endpoint"), "Also check the changelog");
    state.list.sessions = [bot()];
    await open(<AgentsView onToggleSidebar={() => {}} />);
    expect(storedPageDraft(personalAgentDraftKey("bot_orca-1:endpoint"))).toBe("Also check the changelog");
    state.list = { ...state.list, sessions: [bot({ sessionId: "6f1c" })] };
    await open(<AgentsView onToggleSidebar={() => {}} />);
    expect(storedPageDraft("studio/6f1c")).toBe("Also check the changelog");
    expect(storedPageDraft(personalAgentDraftKey("bot_orca-1:endpoint"))).toBe("");
  });
});

describe("the address of a bot whose chat the hub names", () => {
  it("becomes that chat's in place, without reading the log, so Back leads where the reader came from", async () => {
    history.replaceState(null, "", "/inbox");
    history.pushState(null, "", "/a/bot_orca-1%3Aendpoint");
    const entries = history.length;
    state.list.sessions = [bot({ sessionId: "6f1c" })];
    storePageDraft(personalAgentDraftKey("bot_orca-1:endpoint"), "Also check the changelog");
    await open();
    expect(location.pathname).toBe("/s/studio/6f1c");
    expect(history.length).toBe(entries);
    expect(state.reads).toEqual([]);
    expect(storedPageDraft("studio/6f1c")).toBe("Also check the changelog");
    await act(async () => { history.back(); await new Promise((r) => addEventListener("popstate", r, { once: true })); });
    expect(location.pathname).toBe("/inbox");
  });

  it("does so when only the page's own read names it, and never shows the log on the way", async () => {
    state.page = { session: bot({ sessionId: "6f1c" }), messages: [said("m1", "assistant", text("Morning."))], hasMore: false };
    await open();
    expect(location.pathname).toBe("/s/studio/6f1c");
    expect(words()).not.toContain("Morning.");
  });

  it("stays the page while no list has the chat, and gives way once one has", async () => {
    state.list.sessions = [bot()];
    state.page = { session: bot(), messages: [said("m1", "assistant", text("Morning."))], hasMore: false };
    await open();
    expect(location.pathname).toBe("/a/bot_orca-1%3Aendpoint");
    expect(words()).toContain("Morning.");
    state.list = { ...state.list, sessions: [bot({ sessionId: "6f1c" })] };
    await open();
    expect(location.pathname).toBe("/s/studio/6f1c");
  });

  it("does not leave while the reader types here, nor over a message that has not gone out", async () => {
    state.list.sessions = [bot()];
    await open();
    await type("Half a sent");
    state.list = { ...state.list, sessions: [bot({ sessionId: "6f1c" })] };
    await open();
    expect(location.pathname).toBe("/a/bot_orca-1%3Aendpoint");
    expect(el.querySelector("textarea")!.value).toBe("Half a sent");

    act(() => root.unmount());
    root = createRoot(el);
    storePageDraft(personalAgentDraftKey("bot_orca-1:endpoint"), "");
    savePersonalOutgoing(personalOutgoingStore("bot_orca-1:endpoint"), [{ clientId: "c1", text: "Never arrived", at: 1, updatedAt: 1, status: "failed", error: "offline" }]);
    await open();
    expect(location.pathname).toBe("/a/bot_orca-1%3Aendpoint");
    expect(words()).toContain("Never arrived");
  });

  it("keeps the conversation inside the Messages page", async () => {
    state.list.sessions = [bot({ sessionId: "6f1c" })];
    state.page = { messages: [said("m1", "assistant", text("Morning."))], hasMore: false };
    await open(<AgentConversation id="bot_orca-1:endpoint" />);
    expect(location.pathname).toBe("/a/bot_orca-1%3Aendpoint");
    expect(words()).toContain("Morning.");
  });
});

describe("the work in a personal agent's conversation", () => {
  const turn = [
    said("m1", "user", text("Is the build green?")),
    said("m2", "reasoning", text("**Check** the last run first.")),
    said("m3", "assistant", { type: "tool-call", name: "shell", status: "failed", input: { command: "make report", env: { CI: "1" } } }),
    said("m4", "assistant", { type: "tool-result", text: "2 targets failed" }),
    said("m5", "system", { type: "background-task", taskId: "b1", label: "Nightly build", state: "running", summary: "Compiling" }),
    said("m6", "assistant", { type: "usage_report", totals: { input: 12 } }, text("Two targets fail.")),
  ];

  // a source other than Orca's bots, and an older hub's rows, say the same blocks
  it.each([["a bot", bot()], ["another source's agent", { ...bot(), provider: "cue", bot: undefined }]])("sits behind one closed line a turn for %s, never as JSON", async (_, session) => {
    state.page = { session, messages: [...turn, said("m7", "user", text("And now?")), said("m8", "assistant", { type: "tool_call", name: "read" }, text("Green."))], hasMore: false };
    await open();
    expect(lines().map((l) => l.textContent)).toEqual([`${t("lib-work-groups.work")} · 5 steps`, `${t("lib-work-groups.work")} · 1 step`]);
    expect(lines().every((l) => l.querySelector("button")!.getAttribute("aria-expanded") === "false")).toBe(true);
    for (const said of ["Is the build green?", "Two targets fail.", "Green."]) expect(words()).toContain(said);
    for (const kept of ["last run first", "shell", "2 targets failed", "Nightly build", "usage report"]) expect(words()).not.toContain(kept);
    expect(words()).not.toMatch(/[{}[\]"]/);
    // the order they came in: the question, its work, its answer
    expect(words().indexOf("Is the build green?")).toBeLessThan(words().indexOf("5 steps"));
    expect(words().indexOf("5 steps")).toBeLessThan(words().indexOf("Two targets fail."));
  });

  it("opens by hand to every step in words, and stays open while the turn grows at either end", async () => {
    state.page = { session: bot(), messages: turn.slice(2, 5), hasMore: true, nextCursor: "c" };
    state.older = turn.slice(0, 2);
    await open();
    await act(async () => lines()[0].querySelector("button")!.click());
    expect(lines()[0].textContent).toContain("shell");
    expect(lines()[0].textContent).toContain(t("chat-subagentcard.status_failed"));
    expect(lines()[0].textContent).toContain(`${t("agents-agentsview.step_background")}Nightly build · Compiling`);
    await act(async () => [...lines()[0].querySelectorAll("button")].find((b) => b.textContent?.includes("shell"))!.click());
    const fields = [...lines()[0].querySelectorAll("dl > div")].map((x) => [x.querySelector("dt")?.textContent, x.querySelector("dd")?.textContent]);
    expect(fields).toEqual([["command", "make report"], ["env.CI", "1"]]);
    expect(lines()[0].textContent).not.toMatch(/[{}[\]"]/);

    await act(async () => [...el.querySelectorAll("button")].find((b) => b.textContent === t("agents-agentsview.load_older"))!.click());
    await flush();
    expect(lines()).toHaveLength(1);
    expect(lines()[0].querySelector("button")!.getAttribute("aria-expanded")).toBe("true");
    expect(lines()[0].textContent).toContain("Check the last run first.");
    state.page = { session: bot(), messages: turn.slice(2), hasMore: true, nextCursor: "c" };
    await act(async () => state.changed.forEach((l) => l([])));
    await flush();
    expect(lines()[0].textContent).toContain("5 steps");
    expect(lines()[0].textContent).toContain("usage report");
    await act(async () => lines()[0].querySelector("button")!.click());
    expect(lines()[0].querySelector("button")!.getAttribute("aria-expanded")).toBe("false");
  });
});
