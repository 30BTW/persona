// A bot kept to Orca (docs/web/web.md "Bots kept to Orca") in the built app against synthetic data: its folder is blocked
// while its chat, its dialog, its card or its row is open, and later it is open again. Nothing of it is shown, asked for
// or sent meanwhile, what was typed stays here, and the bot of the same name on another computer works as ever.
// PERSONA_BOT_SHOTS=<directory> keeps the screenshots.
import type { Page, Route } from "@playwright/test";
import { AT, expect, MACHINE, MAIN_SESSION, test } from "./fixtures/mock-hub";

const SIZES = [["wide", { width: 1280, height: 860 }, "light"], ["phone", { width: 390, height: 844 }, "dark"]] as const;
const NOW = Date.parse(AT);
const REFUSED = { error: "This Bot is handled in Orca only, because its folder is blocked in Persona.", code: "bot_blocked", retryable: false, delivered: "none" };
const TITLE = "Handle this bot in Orca";
const SAID = "The login page needs a new form.";
const ASK = "Roll back or fix first?";
type Json = Record<string, unknown>;

/** Two computers with a bot of the same name and id; the one on `studio` can be blocked. */
function hub() {
  const row = (mid: string, facts: Json = {}): Json => ({
    id: `bot_${mid}:endpoint`, source: `bot_${mid}`, sessionKey: "endpoint", accountId: mid, provider: "bot", kind: "bot", title: "Helper", canSend: true, unreadCount: 0, rankTimeMs: NOW - 60_000, previewText: mid === "attic" ? "The backup finished." : "",
    bot: { botId: "b1", machineId: mid, machineName: mid === "attic" ? "Attic PC" : "Studio", sessionId: "home", agent: "claude", status: "needs_you", needsYou: 1, openItems: 1, ask: ASK, chatsAvailable: true, waiting: [{ id: "q1", sessionId: "side", chatTitle: "Login page", ask: ASK }], ...facts },
  });
  const chat = (mid: string, sid: string, title: string): Json => ({
    machine_id: mid, session_id: sid, title, agent: "claude", state: "idle", status: "idle", cwd: "/home/me/helper", updated_at: AT, state_since: AT, started_by_persona: true, pending_interactions: 0, space_kind: "orca",
    capabilities: { read: true, send: true, interrupt: true, approve: true }, bot: { id: "b1", name: "Helper", home: sid === "home" },
  });
  const card: Json = {
    id: "i1", machine_id: "studio", session_id: "side", session_title: "Login page", kind: "question", agent: "claude", created_at: AT, bot: { id: "b1", name: "Helper", home: false }, tool_name: "AskUserQuestion",
    questions: [{ question: ASK, header: "Next step", multi_select: false, options: [{ label: "Roll back", description: "" }, { label: "Fix first", description: "" }] }],
  };
  const idle = { status: "idle", needsYou: 0, openItems: 0, ask: undefined, waiting: [] };
  const state = {
    rows: [row("studio"), row("attic", idle)], cards: [card], refuse: undefined as RegExp | undefined,
    chats: [chat("studio", "home", "Helper"), chat("studio", "side", "Login page"), chat("attic", "home", "Helper")],
    asked: [] as string[], send: undefined as undefined | ((m: Json) => void),
  };
  const push = () => state.send?.({ type: "sessions", machine_id: "studio", sessions: state.chats.filter((c) => c.machine_id === "studio") });
  const api = ({ path, method }: { path: string; method: string }) => {
    if (path === "/machines") return { body: { machines: [MACHINE, { id: "studio", name: "Studio", online: true, os: "linux", host: "orca" }, { id: "attic", name: "Attic PC", online: true, os: "linux", host: "orca" }] } };
    if (path === "/agents") return { body: { sources: state.rows.map((r) => ({ source: r.source, enabled: true, accounts: [{ accountId: r.accountId, provider: "bot", displayName: r.title }] })) } };
    if (path === "/agents/sessions") return { body: { sessions: state.rows } };
    if (path === "/agents/prefs") return { body: { pins: [], view: {}, sections: [], assign: {} } };
    if (path === "/interactions") return { body: { interactions: state.cards } };
    if (path === "/sessions" && method === "GET") return { body: { sessions: [MAIN_SESSION, ...state.chats] } };
    const [, own, rest = ""] = /^(\/agents\/sessions\/bot_studio(?::|%3A)endpoint|\/sessions\/studio\/[^/]+|\/interactions\/i1)(\/.*)?$/.exec(path) ?? [];
    if (own) {
      if (rest) state.asked.push(`${method} ${path}`);
      if (rest && state.refuse?.test(path)) return { status: 403, body: REFUSED };
    }
    if (/\/chats$/.test(path)) return { body: { machineId: "studio", botId: "b1", canCreate: true, chats: [{ chatId: "c1", sessionId: "home", home: true, title: "Home" }, { chatId: "c2", sessionId: "side", title: "Login page" }] } };
    if (/^\/agents\/sessions\/bot_/.test(path) && !rest) return { body: { session: state.rows.find((r) => path.includes(String(r.accountId))) } };
    const session = /^\/sessions\/(studio|attic)\/([^/]+)(\/.*)?$/.exec(path);
    if (!session) return undefined;
    const found = state.chats.find((c) => c.machine_id === session[1] && c.session_id === session[2]);
    if (session[3] === "/items") return { body: { has_more: false, items: [{ id: "u", seq: 1, role: "user", kind: "text", text: "What is wrong?", ts: AT }, { id: "a", seq: 2, role: "assistant", kind: "text", text: SAID, ts: AT }] } };
    return session[3] ? { body: { ok: true } } : found ? { body: { session: found } } : { status: 404, body: { error: "no such session", code: "session_gone" } };
  };
  /** The folder is blocked: the bot's row, its chats and its card as the hub tells them then. */
  const block = () => {
    state.refuse = /./;
    state.rows = [{ ...row("studio", { sessionId: undefined, chatsAvailable: undefined, ask: undefined, blocked: true, waiting: [{ id: "q1", terminalOnly: true }] }), canSend: false }, state.rows[1]];
    state.chats = state.chats.filter((c) => c.machine_id !== "studio");
    state.cards = [{ ...card, terminal_only: true, answer_in: "orca", bot: { ...(card.bot as Json), blocked: true } }];
  };
  const tell = () => { state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] }); push(); state.send!({ type: "interaction", interaction: state.cards[0] }); };
  const lift = () => {
    state.refuse = undefined;
    state.rows = [row("studio", { ...idle, sessionId: undefined }), state.rows[1]];
  };
  const back = () => { state.chats = [chat("studio", "home", "Helper"), chat("studio", "side", "Login page"), ...state.chats]; };
  return { state, options: { api, onSocketMessage: (_: Json, send: (m: Json) => void) => { state.send = send; } }, block, tell, lift, back, push, card };
}

const main = (page: Page) => page.locator("main");
const notice = (page: Page) => page.locator("[data-bot-blocked]");
const composer = async (page: Page) => {
  const box = page.locator("textarea[data-composer-input]").first(), folded = page.locator("[data-composer-collapsed-bar]");
  await expect(box.or(folded).first()).toBeVisible();
  if (!(await box.isVisible())) await folded.click();
  return box;
};
const shot = async (page: Page, name: string) => { if (process.env.PERSONA_BOT_SHOTS) { await page.waitForTimeout(350); await page.screenshot({ path: `${process.env.PERSONA_BOT_SHOTS}/blocked-${name}.png` }); } };
const refusals = (page: Page) => page.on("response", (r) => { if (r.status() === 403) test.info().annotations.push({ type: "expected-http-403", description: r.url() }); });

for (const [size, viewport, theme] of SIZES) {
  test(`an open chat gives way at once, keeps what was typed and comes back by itself later (${size})`, async ({ openApp, page }) => {
    refusals(page);
    const h = hub();
    await openApp({ ...h.options, viewport, theme, path: "/s/studio/side" });
    await expect(main(page).getByText(SAID)).toBeVisible();
    await expect(page.locator("[data-pending-card]")).toContainText(ASK);
    const own = page.locator("[data-pending-card] textarea").first();
    await own.fill("Neither, wait");
    const box = await composer(page);
    await box.fill("Ask Mia before Friday");
    await page.waitForTimeout(400);
    // a page of it that is on its way when the block comes
    let land = () => {};
    await page.route("**/sessions/studio/side/**", async (route) => { await new Promise<void>((r) => { land = r; }); await route.fulfill({ json: { has_more: false, items: [{ id: "z", seq: 3, role: "assistant", kind: "text", text: "Late words", ts: AT }] } }); });
    h.state.send!({ type: "items", machine_id: "studio", session_id: "side", from_seq: 9, items: [{ id: "n", seq: 9, role: "assistant", kind: "text", text: "Half a reply", ts: AT }] });
    h.block();
    h.tell();
    await expect(notice(page)).toContainText(TITLE);
    await expect(main(page).getByRole("heading", { level: 1 })).toHaveText("Helper");
    land();
    await expect(notice(page)).toContainText("Ask Mia before Friday");
    for (const gone of [SAID, ASK, "Late words", "Half a reply", "Login page"]) await expect(main(page)).not.toContainText(gone);
    await expect(page.locator("textarea, [data-pending-card], [data-composer-collapsed-bar]")).toHaveCount(0);
    expect(new URL(page.url()).pathname).toBe("/s/studio/side");
    await expect(page).not.toHaveTitle(/Login page/);
    await page.unroute("**/sessions/studio/side/**");
    // no key reaches it, and nothing is asked for it by itself
    h.state.asked = [];
    await page.keyboard.press("1");
    await page.keyboard.press("Enter");
    h.state.send!({ type: "items", machine_id: "studio", session_id: "side", from_seq: 10, items: [{ id: "n2", seq: 10, role: "assistant", kind: "text", text: "More of it", ts: AT }] });
    h.push();
    await page.waitForTimeout(800);
    expect(h.state.asked).toEqual([]);
    await expect(main(page)).not.toContainText("More of it");
    expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
    await shot(page, `chat-${size}`);

    // still so after a reload that reads nothing
    const away = async (route: Route) => { test.info().annotations.push({ type: "expected-http-502", description: route.request().url() }); await route.fulfill({ status: 502, json: { error: "away" } }); };
    await page.route("**/api/v1/agents/sessions", away);
    await page.route("**/api/v1/sessions**", away);
    await page.addInitScript(({ said }) => {
      new MutationObserver(() => { if (document.body?.innerText.includes(said)) (window as { flashed?: boolean }).flashed = true; }).observe(document, { subtree: true, childList: true, characterData: true });
    }, { said: SAID });
    await page.reload();
    await expect(notice(page)).toContainText("Ask Mia before Friday");
    expect(await page.evaluate(() => (window as { flashed?: boolean }).flashed)).toBeUndefined();
    await page.unroute("**/api/v1/agents/sessions");
    await page.unroute("**/api/v1/sessions**");

    // open again: the bot first, the chat once a list has it
    h.lift();
    h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    await page.waitForTimeout(600);
    await expect(notice(page)).toBeVisible();
    h.back();
    h.state.cards = [h.card];
    h.push();
    h.state.send!({ type: "interaction", interaction: h.card });
    await expect(main(page).getByText(SAID)).toBeVisible();
    await expect(notice(page)).toHaveCount(0);
    await expect(await composer(page)).toHaveValue("Ask Mia before Friday");
    await expect(own).toHaveValue("Neither, wait"); // the card is open for an answer again, with the one begun
    expect(h.state.asked.filter((a) => a.startsWith("POST") && !a.endsWith("/seen"))).toEqual([]);
  });

  test(`its row stays in its place and opens nothing of it, and its twin works (${size})`, async ({ openApp, page }) => {
    const h = hub();
    h.block();
    await openApp({ ...h.options, viewport, theme, path: "/inbox" });
    const phone = size === "phone", drawer = () => page.getByRole("button", { name: /^Sidebar/ }).first().click();
    // the card is there to read
    const card = main(page).locator("a, button").filter({ hasText: ASK }).first();
    await expect(card).toBeVisible();
    if (phone) await drawer();
    const rows = page.locator("[data-sidebar-column] a:has([data-bot-avatar])").filter({ hasText: "Helper" });
    await expect(rows).toHaveCount(2);
    await expect(page.locator("[data-bot-question]")).toContainText("Open it in Orca"); // what waits, still one
    if (!phone) {
      await rows.first().hover();
      await expect(page.locator("[data-sidebar-row-hover-card]")).toContainText(TITLE);
    }
    await shot(page, `row-${size}`);
    await rows.first().click();
    await expect(notice(page)).toContainText(TITLE);
    await expect(main(page)).not.toContainText(SAID);
    await page.waitForTimeout(500);
    expect(h.state.asked).toEqual([]);
    if (phone) await drawer();
    await rows.last().click();
    await expect.poll(() => new URL(page.url()).pathname).toBe("/s/attic/home");
    await expect(main(page).getByText(SAID)).toBeVisible();
    await expect(await composer(page)).toBeEnabled();
  });

  test(`a link nobody has a row for is told by the refusal, and an answer that is refused stays unanswered (${size})`, async ({ openApp, page }) => {
    refusals(page);
    const h = hub();
    await openApp({ ...h.options, viewport, theme, path: "/s/studio/side" });
    await expect(page.locator("[data-pending-card]")).toContainText(ASK);
    h.state.refuse = /\/resolve$/; // blocked, and nothing has told this page
    await page.locator("[data-pending-card]").getByText("Roll back", { exact: true }).click();
    await expect(notice(page)).toContainText(TITLE);
    expect(h.state.asked.filter((a) => a.endsWith("/resolve"))).toHaveLength(1);
    await page.goto(new URL("/inbox", page.url()).href);
    await expect(main(page).locator("a, button").filter({ hasText: ASK }).first()).toBeVisible(); // it waits as before
    h.state.refuse = /./;
    h.state.chats = h.state.chats.filter((c) => c.machine_id !== "studio");
    h.state.rows = h.state.rows.slice(1);
    await page.evaluate(() => { for (const k of Object.keys(localStorage)) if (k.endsWith(":bots-blocked")) localStorage.removeItem(k); });
    await page.goto(new URL("/s/studio/side", page.url()).href);
    await expect(notice(page)).toContainText(TITLE);
    await expect(main(page)).not.toContainText(SAID);
    await shot(page, `link-${size}`);
  });
}

test("a bot nobody blocked is not taken for one: a hidden, offline or older one", async ({ openApp, page }) => {
  const h = hub();
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/side" });
  await expect(main(page).getByText(SAID)).toBeVisible();
  const [studio, attic] = h.state.rows as [Json, Json];
  h.state.rows = [{ ...studio, canSend: false, bot: { ...(studio.bot as Json), status: "unavailable", sessionId: undefined, chatsAvailable: undefined, ask: undefined, waiting: [{ id: "q1", terminalOnly: true }] } }, attic];
  h.state.send!({ type: "agents", session_ids: [] });
  await page.waitForTimeout(600);
  await expect(main(page).getByText(SAID)).toBeVisible();
  await expect(notice(page)).toHaveCount(0);
});

test("its list of chats closes with it, and by account the group's own row tells it", async ({ openApp, page }) => {
  const h = hub();
  const owner = { kind: "hub_public", hub_scope: "mock", manager_id: "mock" };
  const shown = [{ scope: "web:regular", region_id: "core/conversation.header", entries: [{ id: "core/conversation.bot-chats", visibility: "pinned", binding: { hosts: ["web"] } }] }];
  let revision = 1;
  // the whole list hears nothing new: it goes on with the row it had
  const old = [...h.state.rows];
  const api: typeof h.options.api = (request) => {
    const q = new URLSearchParams((request as { search?: string }).search);
    if (request.path === "/navigation/placements") return { body: { layout: { owner, revision: "mock-1", baseline: [], overrides: shown }, recommendation: { digest: "mock", baseline: [] }, effective: shown } };
    if (request.path === "/agents/sessions") {
      const group = q.get("group"), rows = group ? h.state.rows.filter((r) => r.accountId === group) : old;
      if (q.has("counts")) return { body: { total: rows.length, revision: `r${revision}`, machine: {}, project: {}, state: {}, group: group ? {} : { studio: 1, attic: 1 } } };
      return { body: { sessions: q.has("since") && (!group || q.get("since") === `r${revision}`) ? [] : rows, remove: [], added: [], has_more: false, total: rows.length, revision: `r${revision}` } };
    }
    if (request.path === "/sessions" && q.has("counts")) return { body: { total: 0, revision: "s1", machine: {}, project: {}, state: {}, group: {} } };
    if (request.path === "/sessions") return { body: { sessions: h.state.chats, remove: [], added: [], has_more: false, total: h.state.chats.length, revision: "s1" } };
    return h.options.api(request);
  };
  await openApp({
    ...h.options, api, viewport: SIZES[0][1], path: "/s/studio/home", storage: { "persona.personalBrowseBy": "group" },
    features: ["sessions_list", "ui_placements_v1", "ui_placements_entry_presentation_v1"], hello: { ui_placements_owner: owner },
  });
  await page.getByTestId("bot-chats-action").click();
  await expect(page.getByTestId("bot-chat-new")).toBeVisible();
  h.block();
  h.state.refuse = undefined; // so that no refusal says it first
  revision++;
  await page.clock.setFixedTime(new Date(NOW + 5_000)); // a list reads once in two seconds at most
  h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
  await expect(notice(page)).toContainText(TITLE);
  await expect(page.locator("[data-bot-chats], [role=dialog]")).toHaveCount(0);
  await expect(main(page).getByRole("heading", { level: 1 })).toHaveText("Helper");
});

for (const [how, end] of [["refused", { status: 403, json: REFUSED }], ["taken", { json: { ok: true } }], ["without an answer", { status: 502, json: { error: "away", code: "node_unreachable", delivered: "unknown" } }]] as const) {
  test(`a message on its way when the block comes: ${how}`, async ({ openApp, page }) => {
    refusals(page);
    page.on("response", (r) => { if (r.status() === 502) test.info().annotations.push({ type: "expected-http-502", description: r.url() }); });
    const h = hub();
    h.state.cards = [];
    await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/home" });
    let land = () => {}, posts = 0;
    await page.route("**/sessions/studio/home/messages", async (route) => { posts++; await new Promise<void>((r) => { land = r; }); await route.fulfill(end); });
    const box = await composer(page);
    await box.fill("Water the plants");
    await box.press("Enter");
    await expect.poll(() => posts).toBe(1);
    h.block();
    h.tell();
    await expect(notice(page)).toContainText(TITLE);
    land();
    await page.waitForTimeout(500);
    const kept = notice(page).locator("[data-bot-kept]");
    if (how === "taken") await expect(kept.locator("li")).toHaveCount(0);
    else await expect(kept).toContainText("Water the plants");
    if (how === "without an answer") await expect(kept).toContainText("It isn’t certain whether this one arrived.");
    await shot(page, `sent-${how.split(" ")[0]}`);
    // open again: it is there with its Retry, and nothing went by itself
    h.lift();
    h.back();
    h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    h.push();
    await expect(main(page).getByText(SAID)).toBeVisible();
    await page.waitForTimeout(500);
    expect(posts).toBe(1);
    if (how === "refused") await expect(main(page).getByText("Water the plants")).toBeVisible();
  });
}

// An open subscription only goes quiet: each of the three things the hub sends then says it alone, with nothing refused.
for (const [size, viewport, theme] of SIZES) for (const word of ["the bot's row", "the card", "a refused subscription"]) {
  test(`an open chat that only goes quiet closes with ${word} (${size})`, async ({ openApp, page }) => {
    const h = hub();
    await openApp({ ...h.options, viewport, theme, path: "/s/studio/side" });
    await expect(main(page).getByText(SAID)).toBeVisible();
    await expect(page.locator("[data-pending-card]")).toContainText(ASK);
    // quiet, or a history that cannot be read for another reason: neither says that it is blocked
    h.state.send!({ type: "error", machine_id: "studio", session_id: "side", backlog: true, incomplete: true, code: "node_unreachable", retryable: true, error: "The computer did not answer." });
    h.state.send!({ type: "error", machine_id: "attic", session_id: "side", backlog: true, incomplete: true, code: "bot_blocked", retryable: false, delivered: "none", error: REFUSED.error }); // another computer's
    await page.waitForTimeout(600);
    await expect(notice(page)).toHaveCount(0);
    h.block();
    h.state.refuse = undefined;
    if (word === "the bot's row") h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
    else if (word === "the card") h.state.send!({ type: "interaction", interaction: h.state.cards[0] });
    else h.state.send!({ type: "error", machine_id: "studio", session_id: "side", backlog: true, incomplete: true, code: "bot_blocked", retryable: false, delivered: "none", error: REFUSED.error });
    await expect(notice(page)).toContainText(TITLE);
    await expect(main(page)).not.toContainText(SAID);
  });
}

test("the server or the computer starts again while it is blocked: the card is gone, not answered, and stays gone", async ({ openApp, page }) => {
  refusals(page);
  const h = hub();
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/inbox" });
  const card = main(page).locator("a, button").filter({ hasText: ASK }), waits = page.locator("[data-bot-question]");
  await expect(card.first()).toBeVisible();
  h.block();
  h.tell();
  await expect(waits).toContainText("Open it in Orca");
  await expect(card.first()).toBeVisible(); // to read
  // it starts again: another stream, and a list of cards without it
  h.state.cards = [];
  h.state.send!({ type: "hello", server_version: "demo", hub_name: "Demo hub", features: [], stream: "second" });
  await expect(card).toHaveCount(0);
  await expect(main(page)).not.toContainText("Answered");
  const row = page.locator("[data-sidebar-column] a:has([data-bot-avatar])").first();
  await expect(row).toContainText("1"); // what waits is still counted, and its line says where
  await expect(waits).toContainText("Open it in Orca");
  await page.reload();
  await expect(waits).toContainText("Open it in Orca");
  await expect(card).toHaveCount(0);
  // open again: the question still waits in Orca, and is not put up here
  h.state.refuse = undefined;
  h.back();
  h.state.rows = [{ ...h.state.rows[0], canSend: true, bot: { ...(h.state.rows[0].bot as Json), blocked: undefined, sessionId: "home", chatsAvailable: true } }, h.state.rows[1]];
  h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
  h.push();
  await row.click();
  await expect(main(page).getByText(SAID)).toBeVisible();
  await expect(page.locator("[data-pending-card]")).toHaveCount(0);
  await expect(waits).toContainText("Open it in Orca");
});

test("a message nobody could account for goes when the computer says later that it has it", async ({ openApp, page }) => {
  refusals(page);
  page.on("response", (r) => { if (r.status() === 502) test.info().annotations.push({ type: "expected-http-502", description: r.url() }); });
  const h = hub();
  h.state.cards = [];
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/home" });
  let posts = 0, id = "", has = false;
  await page.route("**/sessions/studio/home/messages", (route) => { posts++; id = (route.request().postDataJSON() as { client_msg_id: string }).client_msg_id; return route.fulfill({ status: 502, json: { error: "away", code: "node_unreachable", delivered: "unknown" } }); });
  await page.route("**/ops/*", (route) => route.fulfill({ json: { id, op_id: id, kind: "message", state: has ? "done" : "pending", terminal: has, target: { path: "/api/v1/sessions/studio/home/messages" }, created_at: AT, ...(has && { result: { status: 200, body: "{}" } }) } }));
  const box = await composer(page);
  await box.fill("Water the plants");
  await box.press("Enter");
  await expect.poll(() => posts).toBe(1);
  h.block();
  h.tell();
  await expect(notice(page).locator("[data-bot-kept]")).toContainText("It isn’t certain whether this one arrived.");
  has = true;
  for (let i = 1; i < 40 && (await notice(page).locator("[data-bot-kept] li").count()); i++) {
    await page.clock.setFixedTime(new Date(NOW + i * 30_000)); // the page asks for a receipt less and less often
    h.state.send!({ type: "sessions", machine_id: "attic", sessions: h.state.chats.filter((c) => c.machine_id === "attic") });
    await page.waitForTimeout(150);
  }
  await expect(notice(page).locator("[data-bot-kept] li")).toHaveCount(0);
  expect(posts).toBe(1);
});

// As the server does it: the bot's row is on no page of the list that was loaded and no card waits. The open subscription goes
// quiet, the chat's own row is read again while it still stands in the index, without the mark, and nothing is refused. What
// says it is the row in the list's next change, which this page shows nowhere.
const PANES = JSON.stringify({ layout: { kind: "split", id: "r", direction: "horizontal", sizes: [50, 50], children: [{ id: "p1", kind: "pane", target: { mid: "studio", sid: "home" } }, { id: "p2", kind: "pane", target: { mid: "attic", sid: "home" } }] }, focusedPaneId: "p1", activePreset: "cols-2" });
for (const [where, viewport] of [["a page", SIZES[0][1]], ["a phone", SIZES[1][1]], ["a split view", { width: 1500, height: 860 }]] as const) {
  test(`a bot on no loaded page of the list closes its chat on ${where}, and only the mark does`, async ({ openApp, page }) => {
    const h = hub();
    h.state.cards = [];
    const [studio, attic] = h.state.rows as [Json, Json];
    const idle = { status: "idle", needsYou: 0, openItems: 0, ask: undefined, waiting: [] };
    let target: Json = { ...studio, rankTimeMs: NOW - 9_000_000, bot: { ...(studio.bot as Json), ...idle } }, delta: { sessions: Json[]; remove: string[] } = { sessions: [], remove: [] }, revision = 1;
    const listed = Array.from({ length: 60 }, (_, i) => ({ ...attic, id: `bot_n${i}:endpoint`, source: `bot_n${i}`, title: `Bot ${i}`, rankTimeMs: NOW - i * 1000, bot: { ...(attic.bot as Json), botId: `n${i}`, sessionId: `n${i}` } }));
    const read: string[] = [];
    const api: typeof h.options.api = (request) => {
      const q = new URLSearchParams((request as { search?: string }).search);
      if (request.path.startsWith("/agents/sessions") || /^\/sessions\/studio\//.test(request.path)) read.push(request.path + ((request as { search?: string }).search ?? ""));
      if (request.path === "/agents/sessions") {
        if (q.has("counts")) return { body: { total: 62, revision: `r${revision}`, machine: {}, project: {}, state: {}, group: {} } };
        const from = Number(q.get("cursor") ?? 0), all = [...listed, attic, target];
        return { body: { ...(q.has("since") ? { ...(q.get("since") === `r${revision}` ? { sessions: [], remove: [] } : delta), has_more: false } : { sessions: all.slice(from, from + 50), remove: [], has_more: from === 0, ...(from === 0 && { next_cursor: "50" }) }), added: [], total: 62, revision: `r${revision}` } };
      }
      if (request.path === "/sessions" && q.has("counts")) return { body: { total: 3, revision: `s${revision}`, machine: {}, project: {}, state: {}, group: {} } };
      if (request.path === "/sessions") {
        const rows = q.has("session_id") ? h.state.chats.filter((c) => c.machine_id === q.get("machine_id") && c.session_id === q.get("session_id")) : q.has("since") ? [] : h.state.chats;
        return { body: { sessions: rows, remove: [], added: [], has_more: false, total: 3, revision: `s${revision}` } };
      }
      return h.options.api(request);
    };
    await openApp({ ...h.options, api, viewport, path: "/inbox", features: ["sessions_list", "sessions_lookup", "sessions_list_changes"], storage: { "persona.splitStage.v1": PANES } });
    await page.goto(new URL(where === "a split view" ? "/split" : "/s/studio/home", page.url()).href);
    const words = page.locator("[data-answer]").filter({ hasText: SAID }), shown = where === "a split view" ? 2 : 1;
    await expect(words).toHaveCount(shown);
    expect(read.some((r) => r.includes("cursor="))).toBe(false); // the first page alone
    const change = async (next: typeof delta) => {
      delta = next;
      revision++;
      await page.clock.setFixedTime(new Date(NOW + revision * 5_000)); // a list reads once in two seconds at most
      h.state.send!({ type: "sessions_list", revision: `s${revision}`, since: `s${revision - 1}`, changed: [["studio", "home"]] });
      h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
      await expect.poll(() => read.filter((r) => r.includes(`since=r${revision - 1}`)).length).toBeGreaterThan(0);
      await page.waitForTimeout(400);
    };
    // the row changed and has less in it, as of a computer that is away; then the list has no such row at all
    await change({ sessions: [{ ...target, canSend: false, bot: { ...(target.bot as Json), status: "unavailable", sessionId: undefined, chatsAvailable: undefined } }], remove: [] });
    await change({ sessions: [], remove: ["bot_studio:endpoint"] });
    await expect(notice(page)).toHaveCount(0);
    await expect(words).toHaveCount(shown);
    target = { ...target, canSend: false, bot: { ...(target.bot as Json), sessionId: undefined, chatsAvailable: undefined, blocked: true } };
    read.length = 0;
    await change({ sessions: [target], remove: [] });
    await expect(notice(page)).toContainText(TITLE);
    await expect(words).toHaveCount(shown - 1); // the bot of the same id on the other computer keeps its pane
    if (where === "a split view") await expect(page.locator("textarea[data-composer-input]")).toHaveCount(1);
    await page.waitForTimeout(600);
    expect(read.filter((r) => r.includes("/messages") || r.includes("cursor=") || /\/chats|\/info/.test(r))).toEqual([]); // neither the chat nor the rest of the list is read for it
  });
}

test("with Data Saver on an open chat closes, stays closed over a reload and opens again all the same", async ({ openApp, page }) => {
  await page.addInitScript(() => Object.defineProperty(navigator, "connection", { value: { saveData: true, addEventListener() {}, removeEventListener() {} } }));
  const h = hub();
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/side" });
  await expect(main(page).getByText(SAID)).toBeVisible();
  h.block();
  h.state.refuse = undefined;
  h.tell();
  await expect(notice(page)).toContainText(TITLE);
  await page.reload();
  await expect(notice(page)).toContainText(TITLE);
  h.lift();
  h.back();
  h.state.cards = [];
  h.state.send!({ type: "agents", session_ids: ["bot_studio:endpoint"] });
  h.push();
  await expect(main(page).getByText(SAID)).toBeVisible();
});

test("a chat closed by its card or a refusal alone reads nothing by itself", async ({ openApp, page }) => {
  refusals(page);
  const h = hub();
  const others = h.state.rows.slice(1); // no list has a row for it
  h.state.rows = others;
  await openApp({ ...h.options, viewport: SIZES[0][1], path: "/s/studio/side" });
  await expect(main(page).getByText(SAID)).toBeVisible();
  await page.waitForTimeout(2500);
  h.block();
  h.state.rows = others;
  const read: string[] = [];
  page.on("request", (r) => { const { pathname, search } = new URL(r.url()); if (/\/agents\/sessions|\/sessions(\/studio|\?|$)/.test(pathname + search)) read.push(pathname + search); });
  h.state.send!({ type: "interaction", interaction: h.state.cards[0] });
  await expect(notice(page)).toContainText(TITLE);
  await page.waitForTimeout(1200);
  expect(read).toEqual([]);
  await notice(page).getByRole("button", { name: "Try again" }).click(); // only when asked to
  await expect.poll(() => read.length).toBeGreaterThan(0);
  await expect(notice(page)).toContainText(TITLE);
});
