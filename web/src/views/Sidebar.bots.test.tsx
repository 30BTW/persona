// @vitest-environment jsdom
// Bots in the real sidebar, over the real REST client (#41197): a row follows the hub's answers and the `agents` event,
// opens the bot's own chat, stays lit while that chat is open whatever the Agents list shows, and keeps its pin and its
// "Remove from list".
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
import { initI18n, t } from "../i18n";
import { agentsChanged, personalAgentDraftKey, personalSessions, refreshAgentSessions, resetAgents, setAgentListMode, updateAgentPrefs, type AgentBot, type AgentSession } from "../lib/agents";
import { fetchBotChats } from "../lib/bot-chats";
import { storedPageDraft, storePageDraft } from "../lib/drafts";
import { openFirstScreenGate } from "../lib/first-screen-gate";
import { loadPages } from "../lib/lazy-page";
import type { Route } from "../lib/router";
import { type ListCounts } from "../lib/session-list";
import { sidebarScrollHeld, stepSidebarRow } from "../lib/sidebar-api";
import { resetSidebarRowDisplay, setSidebarRowDisplayOption } from "../lib/sidebar-display";
import { STATE_LABEL, stateCount, stateName } from "../lib/state-labels";
import { connect, disconnect, flushPushes, getState, refresh, reset } from "../lib/store";
import { setAgentGrouping } from "../lib/sidebar-api";
import type { Session } from "../lib/types";
import { Sidebar } from "./shell/navigation/Sidebar";
import { SidebarRowHoverHost } from "./SidebarRowHover";
import { NAV_CONVERSATION_ROW_SECONDARY_HINTS, NAV_CONVERSATION_ROW_TIMESTAMP } from "./sidebar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const bot = (key: string, title: string, over: Partial<AgentBot> = {}): AgentSession => ({
  id: `bot_${key}:endpoint`, source: `bot_${key}`, sessionKey: "endpoint", accountId: key, provider: "bot", title, kind: "bot", canSend: true, unreadCount: 0,
  rankTimeMs: 2, bot: { machineId: "studio", sessionId: `chat-${key}`, agent: "claude", status: "idle", ...over },
});
const other: AgentSession = { id: "example:keep", source: "example", sessionKey: "keep", provider: "example", title: "Weekly brief", canSend: true, unreadCount: 0, rankTimeMs: 1 };
const response = (body: unknown) => new Response(JSON.stringify(body));
let host: HTMLDivElement, root: Root;
let listed: AgentSession[];
let posts: string[];
const flush = async () => { for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); }); };
const rows = () => [...host.querySelectorAll<HTMLAnchorElement>("aside a")];
const rowOf = (title: string, at = 0) => rows().filter((a) => a.textContent?.includes(title))[at];
const draw = async (route: Route) => {
  await act(async () => root.render(<Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
};

beforeAll(loadPages); // a bot's row is a chunk of its own (views/agents/bot-parts.ts)
beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  localStorage.setItem("sidebar.agents.always_show", "1");
  resetAgents();
  listed = [bot("research", "Research bot"), bot("review", "Review bot", { sessionId: undefined }), other];
  posts = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const path = new URL(url, "https://example.invalid").pathname;
    if (init?.method === "POST") posts.push(path);
    if (init?.method === "PUT") return new Response(init.body as string); // the hub keeps the pins it is sent
    if (path === "/api/v1/agents/sessions") return response({ sessions: listed });
    if (path === "/api/v1/agents") return response({ sources: listed.map((s) => ({ source: s.source, enabled: true })) });
    if (path === "/api/v1/machines") return response({ machines: [{ id: "studio", name: "Studio", online: true }] });
    // the bot's chat is a session of its computer like any other
    if (path === "/api/v1/sessions") return response({ sessions: [{ machine_id: "studio", session_id: "chat-research", title: "Nightly notes", cwd: "/home/example", status: "working", state: "working" }] });
    return response({});
  });
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => { await refreshAgentSessions(); });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.querySelectorAll("[role=menu]").forEach((m) => m.remove());
  setAgentListMode(false);
  reset();
  resetAgents();
  vi.unstubAllGlobals();
});

describe("a bot in the sidebar", () => {
  it("follows the agents event: the question, then Working, with nothing else drawn again", async () => {
    await draw({ name: "home" });
    expect(rowOf("Research bot").querySelector("[data-bot-line]")).toBeNull();
    listed = [bot("research", "Research bot", { status: "needs_you", needsYou: 1, ask: "Merge the fix today?" }), ...listed.slice(1)];
    await act(async () => agentsChanged([listed[0].id]));
    await flush();
    expect(rowOf("Research bot").textContent).toContain("Merge the fix today?");
    listed = [bot("research", "Research bot", { status: "working" }), ...listed.slice(1)];
    await act(async () => agentsChanged([listed[0].id]));
    await flush();
    expect(rowOf("Research bot").querySelector("[data-bot-line]")?.textContent).toBe(stateName("working"));
    expect(rowOf("Weekly brief").querySelector("[data-bot-line]")).toBeNull();
  });

  it("opens its chat on a plain click with the words left on its page, and leaves a modified click to the browser", async () => {
    storePageDraft(personalAgentDraftKey(listed[0].id), "Also check the changelog");
    await draw({ name: "home" });
    const row = rowOf("Research bot");
    expect(row.getAttribute("href")).toBe("/s/studio/chat-research");
    const held = new MouseEvent("click", { bubbles: true, cancelable: true, metaKey: true });
    row.addEventListener("click", (e) => { expect(e.defaultPrevented).toBe(false); }, { once: true });
    await act(async () => { row.dispatchEvent(held); });
    expect(held.defaultPrevented).toBe(false);
    expect(location.pathname).toBe("/");
    await act(async () => row.click());
    expect(location.pathname).toBe("/s/studio/chat-research");
    expect(storedPageDraft("studio/chat-research")).toBe("Also check the changelog");
    // its session's own row in the Agents list does not pull the sidebar away from the row just pressed
    expect(sidebarScrollHeld("s:studio/chat-research")).toBe(true);
    await act(async () => rowOf("Review bot").click());
    expect(location.pathname).toBe("/a/bot_review%3Aendpoint");
  });

  it("is lit while its chat is open, with or without a row for that chat in the Agents list", async () => {
    await draw({ name: "session", mid: "studio", sid: "chat-research" });
    expect(rows().filter((a) => a.getAttribute("aria-current") === "page").map((a) => a.getAttribute("href"))).toEqual(["/s/studio/chat-research"]);
    await act(async () => { await refresh(); });
    await flush();
    expect(rowOf("Nightly notes")).toBeTruthy();
    expect(rowOf("Research bot").getAttribute("aria-current")).toBe("page");
    expect(rowOf("Nightly notes").getAttribute("aria-current")).toBe("page");
    expect(rowOf("Review bot").getAttribute("aria-current")).toBeNull();
  });

  it("keeps to the sidebar's row display: no line without its hints, no time without its timestamps, always the count", async () => {
    listed = [bot("research", "Research bot", { status: "needs_you", needsYou: 2, ask: "Merge the fix today?" }), { ...bot("review", "Review bot"), previewText: "All green.", rankTimeMs: Date.now() - 300_000 }];
    await act(async () => { await refreshAgentSessions(); });
    await draw({ name: "home" });
    const placed = (id: string) => rows().filter((a) => a.querySelector(`[data-ui-placement="${id}"]`)).map((a) => a.getAttribute("href"));
    expect(placed(NAV_CONVERSATION_ROW_SECONDARY_HINTS)).toEqual(["/s/studio/chat-research", "/s/studio/chat-review"]); // the one that waits first (#50239)
    expect(placed(NAV_CONVERSATION_ROW_TIMESTAMP)).toEqual(["/s/studio/chat-review"]);
    act(() => { setSidebarRowDisplayOption("secondaryHints", false); setSidebarRowDisplayOption("timestamp", false); });
    expect(rowOf("Research bot").querySelector("[data-bot-line], time")).toBeNull();
    expect(rowOf("Review bot").querySelector("[data-bot-line], time")).toBeNull();
    expect(rowOf("Research bot").querySelector(`[title="${stateCount("needs_you", 2)}"]`)).toBeTruthy();
    act(() => resetSidebarRowDisplay());
    expect(rowOf("Review bot").querySelector("[data-bot-line]")?.textContent).toBe("All green.");
  });

  it("links each waiting question to the chat that asked it, and the row itself to the Home Chat (#50239)", async () => {
    const waiting = [
      { id: "q1", sessionId: "side-1", chatTitle: "Login page", ask: "Roll back or fix first?" },
      { id: "q2", sessionId: "chat-research", ask: "Which paper next?" },
      { id: "q3", sessionId: "old-1", chatTitle: "Sketch", ask: "Proceed?", closed: true, terminalOnly: true },
      { id: "q4", chatTitle: "Elsewhere", ask: "Use the new key?" },
    ];
    listed = [bot("research", "Research bot", { status: "needs_you", needsYou: 4, ask: waiting[0].ask, waiting }), ...listed.slice(1)];
    await act(async () => { await refreshAgentSessions(); });
    await draw({ name: "session", mid: "studio", sid: "side-1" });
    const questions = () => rows().filter((a) => a.querySelector("[data-bot-question]"));
    const shown = () => questions().map((a) => [a.getAttribute("href"), a.textContent]);
    expect(rowOf("Research bot").getAttribute("href")).toBe("/s/studio/chat-research");
    expect(rowOf("Research bot").querySelector("[data-bot-line]")).toBeNull(); // the questions say it below
    const said = [
      ["/s/studio/side-1?view=chat", `${waiting[0].ask}${t("bot-chats.asked_in", { chat: "Login page" })}`],
      ["/s/studio/chat-research?view=chat", `${waiting[1].ask}${t("bot-chats.asked_in_home")}`],
      ["/s/studio/old-1?view=chat", `${waiting[2].ask}${t("bot-chats.asked_in_closed", { chat: "Sketch" })} · ${t("bot-chats.answer_in_app", { app: "Orca" })}`],
      // a chat the hub cannot open is told, never a link to the Home Chat in its place
      [null, `${waiting[3].ask}${t("bot-chats.asked_in", { chat: "Elsewhere" })} · ${t("bot-chats.open_in_app", { app: "Orca" })}`],
    ];
    expect(shown()).toEqual(said);
    expect(questions().map((a) => a.getAttribute("aria-current"))).toEqual(["page", null, null, null]);
    expect(questions().map((a) => a.getAttribute("aria-disabled"))).toEqual([null, null, null, "true"]);
    // hiding the rows' hints hides no question
    act(() => setSidebarRowDisplayOption("secondaryHints", false));
    expect(shown()).toEqual(said);
    act(() => resetSidebarRowDisplay());
    history.replaceState(null, "", "/");
    await act(async () => questions()[3].click());
    expect(location.pathname).toBe("/");
    await act(async () => questions()[0].click());
    expect(location.pathname + location.search).toBe("/s/studio/side-1?view=chat");
  });

  it("names the computer of bots that share a name, and only of those", async () => {
    listed = [bot("a", "Helper", { machineId: "studio", machineName: "Studio" }), bot("b", "helper ", { machineId: "attic", machineName: "Attic" }), bot("c", "Other bot", { machineName: "Studio" })];
    await act(async () => { await refreshAgentSessions(); });
    await draw({ name: "home" });
    expect(rows().filter((a) => a.querySelector("[data-bot-avatar]")).map((a) => a.querySelector("[data-bot-computer]")?.textContent)).toEqual(["Studio", "Attic", undefined]);
  });

  it("lets the previous / next row shortcut walk past a chat that has two rows", async () => {
    vi.spyOn(HTMLElement.prototype, "getClientRects").mockReturnValue([{}] as unknown as DOMRectList);
    Element.prototype.scrollIntoView ??= () => {};
    await act(async () => { await refresh(); });
    await draw({ name: "home" });
    const second = rowOf("Nightly notes");
    await act(async () => second.click());
    await draw({ name: "session", mid: "studio", sid: "chat-research" });
    // both are the open page; the walk goes on from the one pressed, not from the bot's row above it
    const pressed = vi.fn();
    host.addEventListener("click", (e) => pressed((e.target as Element).closest("a")), true);
    await act(async () => { stepSidebarRow(-1); });
    const all = rows();
    expect(all.indexOf(pressed.mock.lastCall![0])).toBeGreaterThan(all.indexOf(rowOf("Research bot")));
    vi.restoreAllMocks();
  });

  it("keeps its pin and Remove from list", async () => {
    await draw({ name: "home" });
    await act(async () => rowOf("Review bot").closest("div")!.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.pin")}"]`)!.click());
    await flush();
    expect(host.textContent).toContain(t("lib-agents.pinned"));
    expect(rows().indexOf(rowOf("Review bot"))).toBeLessThan(rows().indexOf(rowOf("Research bot")));
    await act(async () => rowOf("Research bot").closest("div")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true })));
    await act(async () => vi.dynamicImportSettled());
    await flush();
    const item = [...document.querySelectorAll<HTMLElement>("[role=menuitem]")].find((b) => b.textContent?.includes(t("lib-agents.remove")));
    listed = listed.slice(1);
    await act(async () => item!.click());
    await flush();
    expect(posts).toContain("/api/v1/agents/sessions/bot_research%3Aendpoint/hide");
    expect(rowOf("Research bot")).toBeUndefined();
  });
});

// #50636: the hub decides for each entry whether it may name its chat, and an entry without `chatTitle` replaces one that had it
describe.each([["the complete list", false], ["pages by account", true]])("the name on a question's line, from %s", (_, paged) => {
  class Socket {
    static last: Socket;
    static readonly OPEN = 1;
    readyState = 1;
    onopen: (() => void) | null = null;
    onmessage: ((ev: { data: string }) => void) | null = null;
    constructor() { Socket.last = this; }
    send() {}
    close() { this.readyState = 3; }
  }
  const waiting = (first?: string, second?: string, ask = "Roll back or fix first?") => [
    { id: "q1", sessionId: "side-1", ask, ...(first !== undefined && { chatTitle: first }) },
    { id: "q2", sessionId: "side-2", ask: "Which paper next?", ...(second !== undefined && { chatTitle: second }) },
  ];
  const asking = (key: string, machineId: string, entries: ReturnType<typeof waiting>) => bot(key, `Bot on ${machineId}`, { botId: "b-1", machineId, status: "needs_you", needsYou: 2, waiting: entries, chatsAvailable: true });
  // another computer's bot of the same id, whose chats and questions have the same ids too
  const twin = asking("twin", "attic", waiting("Attic notes", "Attic plan"));
  const chat = (machine_id: string, session_id: string, title: string): Session => ({ machine_id, session_id, title, cwd: "/home/example", status: "blocked", state: "needs_you", bot: { id: "b-1", name: "Bot", home: false } });
  let epoch: string, hold: boolean, held: { release: () => void; names: (string | undefined)[] } | undefined;
  let whole: AgentSession[] | undefined; // what the whole list answers with, when that is not what an account's section gets
  // a list, and each open section of it, reads once in two seconds at most
  const settle = async () => {
    await act(async () => { await vi.advanceTimersByTimeAsync(2_100); });
    await flush();
  };
  const push = async (msg: Record<string, unknown>) => {
    act(() => { Socket.last.onmessage?.({ data: JSON.stringify(msg) }); flushPushes(); });
    await settle();
  };
  const online = async () => {
    act(() => { connect(); Socket.last.onopen?.(); });
    await push({ type: "hello", server_version: "v1", event_stream: epoch, event_seq: 1, features: paged ? ["sessions_list"] : [] });
  };
  const list = (first?: string, second?: string) => { listed = [asking("research", "studio", waiting(first, second)), twin, other]; };
  const tell = async (first?: string, second?: string) => {
    list(first, second);
    epoch += "+";
    await push({ type: "agents", session_ids: [listed[0].id] });
  };
  const lines = () => rows().filter((a) => a.querySelector("[data-bot-question]")).map((a) => [a.getAttribute("href"), a.querySelector("[data-bot-question]")!.lastElementChild!.textContent]);
  const inChat = (name?: string) => (name ? t("bot-chats.asked_in", { chat: name }) : t("bot-chats.asked_in_untitled"));
  const expected = (first?: string, second?: string) => [
    ["/s/studio/side-1?view=chat", inChat(first)], ["/s/studio/side-2?view=chat", inChat(second)],
    ["/s/attic/side-1?view=chat", inChat("Attic notes")], ["/s/attic/side-2?view=chat", inChat("Attic plan")],
  ];

  beforeEach(async () => {
    [epoch, hold, held, whole] = ["r", false, undefined, undefined];
    let prefs = "{}"; // the hub keeps the pins it is sent
    vi.stubGlobal("WebSocket", Socket);
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      const { pathname: path, searchParams: q } = new URL(url, "https://example.invalid");
      if (path === "/api/v1/agents/prefs") return new Response(init?.method === "PUT" ? (prefs = init.body as string) : prefs);
      if (path === "/api/v1/agents/sessions") {
        const mine = q.get("group") ? listed.filter((s) => s.accountId === q.get("group")) : whole ?? listed, since = q.get("since");
        if (q.has("counts")) return response({ total: mine.length, revision: epoch, machine: {}, project: {}, group: Object.fromEntries((q.get("group") ? mine : listed).map((s) => [s.accountId ?? "", 1])), state: { needs_you: 2 } });
        // another start of the hub does not know the revision
        if (since && !epoch.startsWith(since)) return new Response(JSON.stringify({ error: "expired", code: "revision_expired" }), { status: 409 });
        const sent = !paged || !since ? mine : since === epoch ? [] : mine.filter((s) => s.id === listed[0].id || s === listed[1]);
        const answer = response(paged ? { sessions: sent, remove: [], added: [], has_more: false, total: mine.length, revision: epoch } : { sessions: sent });
        // the read the lines are drawn from: by account that is the section's, not the whole list's beside it
        if (!hold || (paged && q.get("group") !== listed[0].accountId)) return answer;
        hold = false;
        return new Promise<Response>((r) => { held = { release: () => r(answer), names: sent.filter((s) => s === listed[0]).flatMap((s) => s.bot!.waiting!.map((w) => w.chatTitle)) }; });
      }
      // everything else the page has goes on naming the chats: the bot's list of them, their rows and the first one's card
      if (path.endsWith("/chats")) return response({ machineId: "studio", botId: "b-1", canCreate: false, chats: [{ chatId: "c1", sessionId: "side-1", title: "Login page" }, { chatId: "c2", sessionId: "side-2", title: "Sketch" }] });
      if (path === "/api/v1/sessions") return response({ sessions: [chat("studio", "side-1", "Login page"), chat("studio", "side-2", "Sketch"), chat("attic", "side-1", "Attic notes")] });
      if (path === "/api/v1/interactions") return response({ interactions: [{ id: "i1", machine_id: "studio", session_id: "side-1", session_title: "Login page", kind: "question", bot: { id: "b-1", name: "Bot", home: false } }] });
      if (path === "/api/v1/agents") return response({ sources: listed.map((s) => ({ source: s.source, enabled: true, accounts: [{ accountId: s.accountId ?? "", provider: s.provider, displayName: s.title }] })) });
      if (path === "/api/v1/machines") return response({ machines: [{ id: "studio", name: "Studio", online: true }, { id: "attic", name: "Attic PC", online: true }] });
      return response({});
    });
    if (paged) localStorage.setItem("persona.personalBrowseBy", "group"); // jsdom draws no row of the one flat list, which is virtual
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    list("Login page", "Sketch");
    openFirstScreenGate(); // the bots are read after the first screen
    await online();
    await act(async () => { await refresh(); await fetchBotChats({ rowId: listed[0].id, machineId: "studio", botId: "b-1" }); });
    await draw({ name: "home" });
    await act(async () => { await vi.dynamicImportSettled(); });
    await settle();
  });
  afterEach(() => { disconnect(); vi.useRealTimers(); });

  it("goes with the entry's own, comes back with it, and leaves the line, its place and its way to the chat", async () => {
    expect(host.querySelector("[data-session-groups=group]") !== null).toBe(paged);
    expect(getState().interactions.map((ix) => ix.session_title)).toEqual(["Login page"]);
    expect(lines()).toEqual(expected("Login page", "Sketch"));
    const count = () => rowOf("Bot on studio").querySelector(`[title="${stateCount("needs_you", 2)}"]`);
    expect(count()).toBeTruthy();

    await tell(undefined, "");
    expect(lines()).toEqual(expected());
    expect(count()).toBeTruthy();
    // the hub starts again: the list is read from the start, over the rows on screen
    epoch = "s";
    await online();
    expect(lines()).toEqual(expected());

    await tell(undefined, "Drafts");
    expect(lines()).toEqual(expected(undefined, "Drafts"));
    await tell("Login page", "Drafts");
    expect(lines()).toEqual(expected("Login page", "Drafts"));

    await tell();
    await act(async () => rows().find((a) => a.textContent?.includes("Roll back or fix first?"))!.click());
    expect(location.pathname + location.search).toBe("/s/studio/side-1?view=chat");
  });

  it("does not come back with an answer from before it went", async () => {
    // the first question is put otherwise while both chats still have their names, and the answer that says so is on its way
    listed = [asking("research", "studio", waiting("Login page", "Sketch", "Roll back now?")), twin, other];
    epoch += "+";
    hold = true;
    await push({ type: "agents", session_ids: [listed[0].id] });
    expect(held?.names).toEqual(["Login page", "Sketch"]);
    expect(host.textContent).not.toContain("Roll back now?");
    // the names go. The lines are drawn from the read that is out, so they still have them
    await tell();
    expect(lines()).toEqual(expected("Login page", "Sketch"));
    await act(async () => held!.release());
    await settle();
    expect(lines()).toEqual(expected());
  });

  it("keeps an open hover card with the row it is over, whatever the whole list has of it", async () => {
    const says = (row: AgentSession, ask?: string, previewText?: string): AgentSession => ({ ...row, previewText, bot: { ...row.bot!, ask, waiting: row.bot!.waiting!.map((w) => ({ ...w, ask })) } });
    const mine = asking("research", "studio", waiting("Login page", "Sketch"));
    const is = async (row: AgentSession, theirs = twin) => {
      listed = [row, theirs, other];
      epoch += "+";
      await push({ type: "agents", session_ids: [row.id, theirs.id] });
    };
    const card = () => document.querySelector("[data-sidebar-row-hover-card]")?.textContent;
    const box = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 260, 32)); // over a row without a height it closes
    const media = vi.spyOn(window, "matchMedia").mockImplementation((query) => ({ matches: /pointer: fine/.test(query), media: query, addEventListener() {}, removeEventListener() {} }) as unknown as MediaQueryList);
    onTestFinished(() => { box.mockRestore(); media.mockRestore(); });
    act(() => root.render(<><Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} /><SidebarRowHoverHost /></>));
    await flush();
    // the whole list, which a paged one reads beside its sections: the same row, an older one, and none (it is not among the first)
    for (const beside of [undefined, [says(mine, "Words of long ago", "Older still"), twin, other], [twin, other]]) {
      if (beside && !paged) continue;
      whole = beside;
      for (const line of [0, 1]) {
        await is(says(mine, "Which paper first?", "The draft is on your desk"));
        const over = () => (line ? rows().find((a) => a.querySelector("[data-bot-question]") && a.getAttribute("href")?.includes("/studio/"))! : rowOf("Bot on studio"));
        act(() => { over().focus(); over().dispatchEvent(new PointerEvent("pointerover", { pointerType: "mouse", bubbles: true, relatedTarget: document.body })); });
        await act(async () => { await vi.advanceTimersByTimeAsync(300); });
        await act(async () => { await vi.dynamicImportSettled(); });
        expect(card()).toContain("Which paper first?");
        await is(says(mine, "Which paper second?"), says(twin, "Another computer's words"));
        expect(card()).toContain("Which paper second?");
        await is(says(mine), says(twin, "Another computer's words"));
        expect(card()).toContain(stateName("needs_you"));
        expect(card()).not.toMatch(/paper|draft|long ago|Older|Another computer's/);
        expect(document.activeElement).toBe(over()); // the row keeps the focus
        act(() => over().dispatchEvent(new PointerEvent("pointerout", { pointerType: "mouse", bubbles: true, relatedTarget: document.body })));
        expect(card()).toBeUndefined();
      }
    }
    // the bot leaves the list, and by account its section with it: so does the card, whatever the whole list says
    whole = paged ? [says(mine, "Words of long ago"), twin, other] : undefined;
    await is(says(mine, "Which paper first?"));
    act(() => rowOf("Bot on studio").dispatchEvent(new PointerEvent("pointerover", { pointerType: "mouse", bubbles: true, relatedTarget: document.body })));
    await act(async () => { await vi.advanceTimersByTimeAsync(300); });
    expect(card()).toContain("Which paper first?");
    listed = [twin, other];
    epoch = "t";
    await push({ type: "agents", session_ids: [mine.id] });
    expect(card()).toBeUndefined();
  });

  // a row can come without all that the bot's chats say and which chats they are, and with everything else it had
  it("shows the bot, its state, count and pin, and none of its words, once its row comes without them", async () => {
    const secret = ["Roll back or fix first?", "Which paper next?", "Login page", "Sketch", "The draft is on your desk"];
    const full = (): AgentSession => ({ ...asking("research", "studio", waiting("Login page", "Sketch")), previewText: secret[4] });
    const { sessionId: _, ask: __, ...facts } = full().bot!;
    const bare = (over: Partial<AgentBot> = {}): AgentSession => ({ ...asking("research", "studio", []), previewText: undefined, bot: { ...facts, waiting: facts.waiting!.map((w) => ({ id: w.id, terminalOnly: true })), ...over } });
    const is = async (row: AgentSession) => {
      listed = [row, twin, other];
      epoch += "+";
      await push({ type: "agents", session_ids: [row.id] });
    };
    const own = () => rows().filter((a) => a.querySelector("[data-bot-avatar], [data-bot-question]") && !a.textContent?.includes("Bot on attic") && !a.getAttribute("href")?.includes("/attic/"));
    const words = () => own().map((a) => a.textContent).join("\n");
    await is(full());
    await act(async () => { updateAgentPrefs((p) => ({ ...p, pins: [listed[0].id] })); });
    for (const word of secret.slice(0, 4)) expect(words()).toContain(word);

    const withheld = `${stateName("needs_you")}${t("bot-chats.asked_in_untitled")} · ${t("bot-chats.open_in_app", { app: "Orca" })}`;
    const seen = () => {
      for (const word of secret) expect(words()).not.toContain(word);
      expect(own().slice(1).map((a) => [a.getAttribute("href"), a.getAttribute("aria-disabled"), a.textContent])).toEqual([[null, "true", withheld], [null, "true", withheld]]);
      expect(own()[0].getAttribute("href")).toBe("/a/bot_research%3Aendpoint"); // no chat of it is named, so none is guessed
      expect(own()[0].querySelector(`[title="${stateCount("needs_you", 2)}"]`)).toBeTruthy();
      expect(own()[0].closest("div")!.querySelector(`button[aria-label="${t("sidebar.unpin")}"]`)).toBeTruthy();
    };
    await is(bare());
    seen();
    await act(async () => own()[1].click());
    expect(location.pathname).toBe("/");
    epoch = "s"; // the hub starts again
    await online();
    seen();
    // at rest a row without its newest words says what the bot is for
    await is(bare({ status: "idle", needsYou: 0, waiting: [], purpose: "Reads papers" }));
    expect(own()).toHaveLength(1);
    expect(own()[0].querySelector("[data-bot-line]")!.textContent).toBe("Reads papers");

    await is(full());
    for (const word of secret.slice(0, 4)) expect(words()).toContain(word);
    expect(own()[0].getAttribute("href")).toBe("/s/studio/chat-research");
  });
});

describe("bot Home Chats in the sidebar (#42034)", () => {
  const botHomeSession = (mid: string, sid: string, title: string, space: string, over: Partial<Session> = {}): Session => ({
    machine_id: mid,
    session_id: sid,
    title,
    cwd: `/home/example/bots/${space}`,
    space_kind: "orca",
    space_id: `bots::${space}`,
    space_name: space,
    status: "idle",
    state: "idle",
    bot: { id: `bot_${space}`, name: title, home: true },
    ...over,
  });

  const plainSession: Session = {
    machine_id: "studio",
    session_id: "work-1",
    title: "Fix sidebar layout",
    cwd: "/home/example/app",
    space_kind: "orca",
    space_id: "app::main",
    space_name: "app",
    status: "working",
    state: "working",
  };

  it("omits bot.home from Agents, hides groups that become empty, excludes it from counts, and lights only the Bots row", async () => {
    setAgentGrouping("space");
    listed = [
      bot("research", "Research bot", { machineId: "studio", sessionId: "chat-research", status: "needs_you", needsYou: 1 }),
      bot("travel", "Travel desk", { machineId: "attic", sessionId: "chat-travel", status: "unavailable" }),
    ];
    const hubSessions: Session[] = [
      botHomeSession("studio", "chat-research", "Research home", "research-folder", { state: "needs_you", status: "blocked", pending_interactions: 1 }),
      botHomeSession("attic", "chat-travel", "Travel home", "travel-folder", { state: "offline", status: "offline" }),
      plainSession,
    ];
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url, "https://example.invalid").pathname;
      if (path === "/api/v1/agents/sessions") return response({ sessions: listed });
      if (path === "/api/v1/agents") return response({ sources: listed.map((s) => ({ source: s.source, enabled: true })) });
      if (path === "/api/v1/machines") return response({
        machines: [
          { id: "studio", name: "Studio", online: true },
          { id: "attic", name: "Attic PC", online: false },
        ],
      });
      if (path === "/api/v1/sessions") return response({ sessions: hubSessions });
      return response({});
    });
    await act(async () => { await refreshAgentSessions(); await refresh(); });
    await draw({ name: "session", mid: "studio", sid: "chat-research" });

    const agentsBlock = host.querySelector("[data-sidebar-agents]")!;
    expect(agentsBlock.textContent).not.toContain("Research home");
    expect(agentsBlock.textContent).not.toContain("research-folder");
    expect(agentsBlock.textContent).not.toContain("Travel home");
    expect(agentsBlock.textContent).not.toContain("travel-folder");
    expect(agentsBlock.textContent).toContain("Fix sidebar layout");
    // Needs you chip must not count the omitted Research bot home chat.
    expect(agentsBlock.querySelector('[role="radio"][aria-label*="Needs you"]')).toBeNull();
    // Single active highlight across the entire sidebar: only the Bots row is lit.
    const lit = rows().filter((a) => a.getAttribute("aria-current") === "page");
    expect(lit).toHaveLength(1);
    expect(lit[0]!.textContent).toContain("Research bot");

    // Switching to By machine omits Attic PC because its only session was Travel desk's Home Chat.
    await act(async () => { setAgentGrouping("machine"); });
    await flush();
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).not.toContain("Attic PC");
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).toContain("Studio");
  });

  it("keeps bot.home in Agents with a bot mark until bots load, when Bots is hidden, or when filtered out of Bots", async () => {
    setAgentGrouping("space");
    resetAgents();
    let resolveBots!: (value: Response) => void;
    let sourcesEnabled = true;
    const home = botHomeSession("studio", "chat-research", "Research home", "research-folder", { state: "needs_you", status: "blocked", pending_interactions: 1 });
    const nonHome: Session = {
      machine_id: "studio",
      session_id: "chat-side",
      title: "Research side thread",
      cwd: "/home/example/app",
      space_kind: "orca",
      space_id: "app::main",
      space_name: "app",
      status: "idle",
      state: "idle",
      bot: { id: "bot_research", name: "Research bot", home: false },
    };
    listed = [bot("research", "Research bot", { machineId: "studio", sessionId: "chat-research" })];
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url, "https://example.invalid").pathname;
      if (path === "/api/v1/agents/sessions") return new Promise<Response>((r) => { resolveBots = r; });
      if (path === "/api/v1/agents") return response({ sources: sourcesEnabled ? listed.map((s) => ({ source: s.source, enabled: true })) : [] });
      if (path === "/api/v1/machines") return response({ machines: [{ id: "studio", name: "Studio", online: true }] });
      if (path === "/api/v1/sessions") return response({ sessions: [home, nonHome, plainSession] });
      return response({});
    });
    await act(async () => { await refresh(); });
    await draw({ name: "session", mid: "studio", sid: "chat-research" });

    // Before bots finish loading: chat stays in Agents with a visible + screen-reader bot mark (even with pending_interactions > 0).
    let agentsBlock = host.querySelector("[data-sidebar-agents]")!;
    expect(agentsBlock.textContent).toContain("Research home");
    const homeRowBefore = [...agentsBlock.querySelectorAll("a")].find((a) => a.textContent?.includes("Research home"))!;
    const mark = homeRowBefore.querySelector("[data-bot-mark]");
    expect(mark).not.toBeNull();
    expect(mark!.textContent).toBe(t("lib-agents.bot"));
    expect(mark!.querySelector("svg")).not.toBeNull();
    // Plain session has no bot mark.
    const plainRow = [...agentsBlock.querySelectorAll("a")].find((a) => a.textContent?.includes("Fix sidebar layout"))!;
    expect(plainRow.querySelector("[data-bot-mark]")).toBeNull();

    // Once bots load: Research home leaves Agents and appears once in Bots; non-home bot chat stays in Agents with its bot mark.
    let pull!: Promise<void>;
    await act(async () => { pull = refreshAgentSessions(); });
    await act(async () => { resolveBots(response({ sessions: listed })); await pull; });
    await flush();
    agentsBlock = host.querySelector("[data-sidebar-agents]")!;
    expect(agentsBlock.textContent).not.toContain("Research home");
    expect(rows().filter((a) => a.getAttribute("aria-current") === "page")).toHaveLength(1);
    const sideRow = [...agentsBlock.querySelectorAll("a")].find((a) => a.textContent?.includes("Research side thread"))!;
    expect(sideRow.querySelector("[data-bot-mark]")?.textContent).toBe(t("lib-agents.bot"));

    // Filtering Bots so Research bot has no row there brings Research home back into Agents with its bot mark.
    const searchBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.search_personal")}"]`)!;
    await act(async () => searchBtn.click());
    const searchInput = host.querySelector<HTMLInputElement>(`input[placeholder="${t("sidebar.search_personal")}"]`)!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(searchInput, "zzz-no-bot");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).toContain("Research home");
    expect(rows().filter((a) => a.getAttribute("aria-current") === "page")).toHaveLength(1);

    // Clearing Bots search hides Research home from Agents again; disabling Bots sources returns it to Agents.
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(searchInput, "");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).not.toContain("Research home");

    sourcesEnabled = false;
    vi.stubGlobal("fetch", async (url: string) => {
      const path = new URL(url, "https://example.invalid").pathname;
      if (path === "/api/v1/agents/sessions") return response({ sessions: listed });
      if (path === "/api/v1/agents") return response({ sources: [] });
      if (path === "/api/v1/machines") return response({ machines: [{ id: "studio", name: "Studio", online: true }] });
      if (path === "/api/v1/sessions") return response({ sessions: [home, nonHome, plainSession] });
      return response({});
    });
    await act(async () => { await refreshAgentSessions(); });
    await flush();
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).toContain("Research home");
    expect(rows().filter((a) => a.getAttribute("aria-current") === "page")).toHaveLength(1);
  });

  it("keeps filtered account-grouped bot Home Chats out of Agents on a paged hub (#42034)", async () => {
    await loadPages();
    setAgentGrouping("space");
    setAgentListMode(true);
    localStorage.setItem("persona.personalBrowseBy", "group");
    const researchBot: AgentSession = {
      ...bot("research", "Research bot", { machineId: "studio", sessionId: "chat-research", status: "idle" }),
      unreadCount: 0,
    };
    const travelBot: AgentSession = {
      ...bot("travel", "Travel desk", { machineId: "studio", sessionId: "chat-travel", status: "idle" }),
      unreadCount: 1,
    };
    listed = [researchBot, travelBot];
    const hubSessions: Session[] = [
      botHomeSession("studio", "chat-research", "Research home", "research-folder", { state: "needs_you", status: "blocked", pending_interactions: 1 }),
      botHomeSession("studio", "chat-travel", "Travel home", "travel-folder", { state: "needs_you", status: "blocked", pending_interactions: 1 }),
      plainSession,
    ];
    const stateOfBot = (s: AgentSession) => (s.unreadCount > 0 ? "unread" : "idle");
    const tally = (list: readonly AgentSession[], key: (s: AgentSession) => string): Record<string, number> => {
      const out: Record<string, number> = {};
      for (const item of list) out[key(item)] = (out[key(item)] ?? 0) + 1;
      return out;
    };
    vi.stubGlobal("fetch", async (url: string) => {
      const parsed = new URL(url, "https://example.invalid");
      const path = parsed.pathname;
      const q = parsed.searchParams;
      if (path === "/api/v1/agents/sessions") {
        const matched = listed.filter((s) => {
          if (q.get("group") && s.accountId !== q.get("group")) return false;
          if (q.get("state") && stateOfBot(s) !== q.get("state")) return false;
          const term = q.get("q")?.toLowerCase();
          if (term && !s.title.toLowerCase().includes(term)) return false;
          return true;
        });
        const counts: ListCounts = {
          total: matched.length,
          revision: "r1",
          group: tally(matched, (s) => s.accountId ?? ""),
          state: tally(matched, stateOfBot),
          machine: {},
          project: {},
        };
        if (q.has("counts")) return response(counts);
        return response({ sessions: matched, remove: [], has_more: false, total: matched.length, revision: "r1" });
      }
      if (path === "/api/v1/agents") {
        return response({
          sources: listed.map((s) => ({
            source: s.source,
            enabled: true,
            accounts: [{ accountId: s.accountId!, provider: "bot", displayName: s.title }],
          })),
        });
      }
      if (path === "/api/v1/machines") return response({ machines: [{ id: "studio", name: "Studio", online: true }] });
      if (path === "/api/v1/sessions") return response({ sessions: hubSessions });
      return response({});
    });
    const wait = async (ms = 20) => {
      for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, ms)); });
    };
    await act(async () => {
      await refreshAgentSessions();
      await personalSessions.load();
      await refresh();
      Object.assign(getState(), { features: ["sessions_list"] });
    });
    await draw({ name: "home" });
    await wait();

    // Unfiltered Browse by account: both bots appear in Bots and neither Home Chat appears in Agents.
    expect(host.querySelector('[data-paged-sessions="personal"] [data-session-groups="group"]')).not.toBeNull();
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).not.toContain("Research home");
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).not.toContain("Travel home");

    // Search under Browse by account with no account picked: Research bot stays drawn in its account section
    // and omitted from Agents; Travel desk is filtered out of Bots so Travel home returns to Agents with a Bot mark.
    const personalBlock = host.querySelector<HTMLElement>('[data-paged-sessions="personal"]')!;
    const searchInput = personalBlock.querySelector<HTMLInputElement>(`input[aria-label="${t("paged-agents.search")}"]`)!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(searchInput, "Research");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await wait(80);
    expect(personalBlock.textContent).toContain("Research bot");
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).not.toContain("Research home");
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).toContain("Travel home");

    // Clear search and choose the Unread state filter: Travel desk stays drawn in its account section and omitted
    // from Agents, while Research home returns to Agents.
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(searchInput, "");
      searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await wait(80);
    const unreadChip = [...personalBlock.querySelectorAll<HTMLButtonElement>(`[aria-label="${t("sidebar.quick_filters")}"] [role="radio"]`)]
      .find((b) => (b.getAttribute("aria-label") ?? "").startsWith(STATE_LABEL.unread))!;
    await act(async () => unreadChip.click());
    await wait();
    expect(personalBlock.textContent).toContain("Travel desk");
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).not.toContain("Travel home");
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).toContain("Research home");

    // Returning to All hides both bot Home Chats from Agents again.
    const allChip = [...personalBlock.querySelectorAll<HTMLButtonElement>(`[aria-label="${t("sidebar.quick_filters")}"] [role="radio"]`)]
      .find((b) => b.getAttribute("aria-label") === t("paged-agents.all"))!;
    await act(async () => allChip.click());
    await wait();
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).not.toContain("Research home");
    expect(host.querySelector("[data-sidebar-agents]")!.textContent).not.toContain("Travel home");
  });
});
