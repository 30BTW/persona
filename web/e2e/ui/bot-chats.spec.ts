// Bots and their chats (#50239) in the built app against synthetic data: a waiting question opens in the chat that asked
// it, the bots that wait come first and are counted on a phone's home page, a bot's chats are listed, switched and
// started from its chat, and a Home Chat the bot has left says so. PERSONA_BOT_SHOTS=<directory> keeps the screenshots.
import { mkdirSync } from "node:fs";
import type { Page } from "@playwright/test";
import { AT, expect, MACHINE, MAIN_SESSION, test, type OpenAppFn } from "./fixtures/mock-hub";

const OUT = process.env.PERSONA_BOT_SHOTS;
const DESKTOP = { width: 1280, height: 860 };
const PHONE = { width: 390, height: 844 };
const NOW = Date.parse(AT);
const ago = (minutes: number) => NOW - minutes * 60_000;

const MACHINES = [MACHINE, { id: "studio", name: "Studio", online: true, os: "linux", host: "orca", home: "/home/me", engines: [{ id: "orca", name: "Orca", available: true, version: "1.4.327" }] }, { id: "attic", name: "Attic PC", online: true, os: "linux", host: "orca" }];
type Row = Record<string, unknown> & { id: string; bot: Record<string, unknown> };
const bot = (key: string, title: string, minutes: number, facts: Record<string, unknown>, over: Record<string, unknown> = {}): Row => ({
  id: `bot_orca-${key}:endpoint`, source: `bot_orca-${key}`, sessionKey: "endpoint", accountId: `orca-${key}`, provider: "bot", kind: "bot", title, canSend: true, unreadCount: 0, rankTimeMs: ago(minutes), ...over,
  bot: { botId: `b-${key}`, machineId: "studio", machineName: "Studio", sessionId: `${key}-home`, agent: "claude", status: "idle", needsYou: 0, openItems: 0, chatsAvailable: true, ...facts },
});
const WAITING = [
  { id: "q1", sessionId: "fix-login", chatTitle: "Login page is blank", ask: "Roll back or fix first?" },
  { id: "q2", sessionId: "fix-old", chatTitle: "Button styles", ask: "Keep the old button colors?", closed: true },
];
const rows = () => [
  bot("digest", "Data digest", 2, { status: "working", agent: "codex" }),
  bot("trip", "Trip planner", 5, {}, { previewText: "The hotel is booked for Friday." }),
  bot("helper-a", "Helper", 12, {}, { previewText: "Chapter three's references are checked." }),
  bot("helper-b", "Helper", 30, { machineId: "attic", machineName: "Attic PC" }, { previewText: "The backup finished." }),
  bot("watch", "Night watch", 60, { status: "paused" }),
  bot("fix", "Frontend fix", 90, { status: "needs_you", needsYou: 2, openItems: 2, ask: WAITING[0].ask, waiting: WAITING }),
  bot("release", "Release helper", 120, { status: "needs_you", needsYou: 1, openItems: 1, ask: "Publish the 2.4 notes today?", waiting: [{ id: "q3", sessionId: "release-home", chatTitle: "Release helper", ask: "Publish the 2.4 notes today?" }] }),
];
const chat = (sid: string, title: string, botId: string, name: string, over: Record<string, unknown> = {}) => ({
  machine_id: "studio", session_id: sid, title, agent: "claude", state: "idle", status: "idle", cwd: `/home/me/.orca/bots/${name.toLowerCase().replace(" ", "-")}`, updated_at: AT, state_since: AT, started_by_persona: true,
  pending_interactions: 0, space_kind: "orca", capabilities: { read: true, send: true, interrupt: true, approve: true }, bot: { id: botId, name, home: false }, ...over,
});
const question = (id: string, sid: string, title: string, text: string, answers: string[], owner: Record<string, unknown>) => ({
  id, machine_id: "studio", session_id: sid, session_title: title, kind: "question", agent: "claude", created_at: AT, bot: owner, tool_name: "AskUserQuestion",
  questions: [{ question: text, header: "Next step", multi_select: false, options: answers.map((label) => ({ label, description: "" })) }],
});

const OWNER = { kind: "hub_public", hub_scope: "mock", manager_id: "mock" };
/** Interface layout as someone who turned Bot chats on has it. */
const PLACEMENTS = (visibility: string) => {
  const turned = ["web:compact", "web:regular"].map((scope) => ({ scope, region_id: "core/conversation.header", entries: [{ id: "core/conversation.bot-chats", visibility, binding: { hosts: ["web"] } }] }));
  return {
    layout: { owner: OWNER, revision: "mock-1", baseline: [], overrides: turned },
    recommendation: { digest: "mock", baseline: [{ scope: "global", region_id: "core/conversation.header", entries: [{ id: "core/conversation.bot-chats", visibility: "hidden", binding: { hosts: ["web"] } }] }] },
    effective: turned,
  };
};

/** A hub with the bots: what it lists can change under the page, and what the page sends it is kept. */
function hub({ switcher = "pinned", old = false, sources = [] as Record<string, unknown>[] } = {}) {
  const fix = { id: "b-fix", name: "Frontend fix" };
  const state = {
    rows: rows(), cards: [] as Record<string, unknown>[], posts: [] as { path: string; body: Record<string, unknown> }[], reads: 0, send: undefined as undefined | ((m: Record<string, unknown>) => void),
    sessions: [
      MAIN_SESSION, chat("fix-home", "Frontend fix", "b-fix", "Frontend fix", { bot: { ...fix, home: true } }),
      chat("fix-login", "Login page is blank", "b-fix", "Frontend fix", { state: "needs_you", status: "blocked", pending_interactions: 1 }),
      chat("fix-library", "Component library upgrade", "b-fix", "Frontend fix"),
      // closed: the hub folds it under the bot's Home Chat as a side session
      chat("fix-old", "Button styles", "b-fix", "Frontend fix", { state: "needs_you", status: "offline", pending_interactions: 1, folded_under: "fix-home", folded_as: "side" }),
      chat("release-home", "Release helper", "b-release", "Release helper", { bot: { id: "b-release", name: "Release helper", home: true }, state: "needs_you", status: "blocked", pending_interactions: 1 }),
      chat("helper-a-home", "Helper", "b-helper-a", "Helper", { bot: { id: "b-helper-a", name: "Helper", home: true } }),
    ] as Record<string, unknown>[],
    chats: [
      { chatId: "c1", sessionId: "fix-home", title: "Home", home: true, lastActiveMs: ago(12) }, { chatId: "c2", sessionId: "fix-login", title: "Login page is blank", lastActiveMs: ago(90) },
      { chatId: "c3", sessionId: "fix-library", title: "Component library upgrade", lastActiveMs: ago(1500) },
      { chatId: "r1", sessionId: "run-1", title: "Morning check", automatic: true, lastActiveMs: ago(200) }, { chatId: "r2", sessionId: "run-2", title: "Weekly tidy-up", automatic: true, lastActiveMs: ago(3000) },
      { chatId: "c4", sessionId: "fix-old", title: "Button styles", closed: true, lastActiveMs: ago(4000) }, { chatId: "c5", title: "Icon audit", closed: true, canOpen: true, lastActiveMs: ago(9000) },
    ] as Record<string, unknown>[],
    /** What the next POST for a new chat is answered with; "lost": it reaches the hub and its answer never comes back. */
    create: undefined as undefined | ((n: number) => { status?: number; body: unknown } | "lost"),
  };
  state.cards = [
    question("i1", "fix-login", "Login page is blank", "Roll back or fix first?", ["Roll back", "Fix first"], { ...fix, home: false }),
    question("i2", "fix-old", "Button styles", "Keep the old button colors?", ["Keep", "Change"], { ...fix, home: false }),
    question("i3", "release-home", "Release helper", "Publish the 2.4 notes today?", ["Publish", "Wait"], { id: "b-release", name: "Release helper", home: true }),
  ];
  /** A chat that has just come up is in the hub's next list of its computer's sessions. */
  const arrive = (row: Record<string, unknown>) => {
    if (state.sessions.some((s) => s.session_id === row.session_id)) return;
    state.sessions.push(row);
    pushSessions();
  };
  const pushSessions = () => state.send?.({ type: "sessions", machine_id: "studio", sessions: state.sessions.filter((s) => s.machine_id === "studio") });
  const shown = () => (old ? state.rows.map((r) => { const { botId: _b, waiting: _w, chatsAvailable: _c, ...facts } = r.bot; return { ...r, bot: facts }; }) : state.rows);
  const api = ({ path, method, body }: { path: string; method: string; body: unknown }) => {
    if (path === "/navigation/placements") return { body: PLACEMENTS(switcher) };
    if (path === "/machines") return { body: { machines: MACHINES } };
    if (/^\/machines\/[^/]+\/metrics/.test(path)) return { body: { metrics: { points: [] } } };
    if (path === "/agents") return { body: { sources: [...state.rows.map((r) => ({ source: r.source, enabled: true, accounts: [{ accountId: r.accountId, provider: "bot", displayName: r.title }] })), ...sources] } };
    if (path === "/agents/sessions") return { body: { sessions: shown() } };
    if (path === "/agents/prefs") return { body: { pins: ["bot_orca-watch:endpoint"], view: {}, sections: [], assign: {} } };
    const own = /^\/agents\/sessions\/([^/]+)\/chats(\/open)?$/.exec(path);
    if (own) {
      const row = state.rows.find((r) => r.id === decodeURIComponent(own[1]))!;
      const names = { machineId: row.bot.machineId, botId: row.bot.botId };
      if (method === "GET") { state.reads++; return { body: { ...names, canCreate: true, chats: state.chats } }; }
      state.posts.push({ path, body: body as Record<string, unknown> });
      if (own[2]) { arrive(chat("fix-icons", "Icon audit", "b-fix", "Frontend fix")); return { body: { ...names, chatId: "c5", sessionId: "fix-icons" } }; }
      const said = state.create?.(state.posts.length);
      if (said === "lost") return { status: 502, body: { error: "The computer did not answer.", code: "bot_chat_unavailable" } };
      if (said) return said;
      arrive(chat("fix-new", "New chat", "b-fix", "Frontend fix"));
      return { body: { ...names, chatId: "c9", sessionId: "fix-new" } };
    }
    if (path === "/sessions" && method === "GET") return { body: { sessions: state.sessions } };
    if (path === "/interactions") return { body: { interactions: state.cards } };
    const session = /^\/sessions\/studio\/([^/]+)(\/.*)?$/.exec(path);
    if (session) {
      const row = state.sessions.find((s) => s.session_id === session[1]);
      if (!row) return { status: 404, body: { error: "no such session", code: "session_gone" } };
      if (method === "POST") { state.posts.push({ path, body: body as Record<string, unknown> }); return { body: { ok: true } }; }
      if (!session[2]) return { body: { session: row } };
      if (session[2] === "/items") {
        return { body: { has_more: false, items: session[1] === "fix-new" ? [] : [
          { id: `${session[1]}-u`, seq: 1, role: "user", kind: "text", text: `About: ${String(row.title)}`, ts: AT }, { id: `${session[1]}-a`, seq: 2, role: "assistant", kind: "text", text: "I looked into it and wrote down what I found.", ts: AT },
        ] } };
      }
    }
    return undefined;
  };
  const options = {
    features: ["ui_placements_v1", "ui_placements_entry_presentation_v1", "sessions_side_fold"], hello: { ui_placements_owner: OWNER }, api,
    onSocketMessage: (_: Record<string, unknown>, send: (m: Record<string, unknown>) => void) => { state.send = send; },
  };
  return { state, options, pushSessions };
}

async function shot(page: Page, name: string) {
  if (!OUT) return;
  mkdirSync(OUT, { recursive: true });
  await page.waitForTimeout(350); // the list's and the sheet's entrance
  await page.screenshot({ path: `${OUT}/${name}.png` });
}
const sidebar = (page: Page) => page.locator("[data-sidebar-column]");
const at = (page: Page, sid: string) => expect.poll(() => new URL(page.url()).pathname).toContain(sid);
const card = (page: Page, text: string) => page.locator("main").getByText(text, { exact: true }).last();
const noOverflow = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
const names = (page: Page) => sidebar(page).locator("a:has([data-bot-avatar])").evaluateAll((links) => links.map((a) => a.querySelector("[data-bot-avatar]")!.nextElementSibling!.firstElementChild!.firstElementChild!.textContent));
/** The message box, unfolded first where a phone keeps it to one button. */
const composer = async (page: Page) => {
  const box = page.locator("textarea");
  const folded = page.locator("[data-composer-collapsed-bar]");
  await expect(box.or(folded).first()).toBeVisible();
  if (!(await box.isVisible())) await folded.click();
  return box;
};
const openDrawer = async (page: Page) => { await page.getByRole("button", { name: /^Sidebar/ }).first().click(); };

for (const theme of ["light", "dark"] as const) {
  test(`each question opens in the chat that asked it, on a wide page (${theme})`, async ({ openApp }) => {
    const { options } = hub();
    const page = await openApp({ ...options, theme, viewport: DESKTOP, path: "/inbox" });
    const side = sidebar(page);
    await expect(side.locator("[data-bot-question]")).toHaveCount(3);
    // those that wait, then the pinned one, then the newest; two bots of one name say which computer each is on
    expect(await names(page)).toEqual(["Frontend fix", "Release helper", "Night watch", "Data digest", "Trip planner", "Helper", "Helper"]);
    expect(await side.locator("[data-bot-computer]").allTextContents()).toEqual(["Studio", "Attic PC"]);
    await shot(page, `list-wide-${theme}`);

    await side.getByRole("link", { name: /Roll back or fix first/ }).click();
    await at(page, "fix-login");
    await expect(card(page, "Roll back")).toBeVisible();
    await expect(page.locator("[data-chat-bot]")).toHaveText("Frontend fix");
    await expect(page.locator("[data-chat-title]")).toHaveText("Login page is blank");
    await expect(side.locator("a[aria-current=page]:has([data-bot-question])")).toHaveText(/Roll back or fix first/);
    await shot(page, `question-wide-${theme}`);

    // the second question of the same bot, asked in a chat that is closed by now
    await side.getByRole("link", { name: /Keep the old button colors/ }).click();
    await at(page, "fix-old");
    await expect(card(page, "Change")).toBeVisible();
    // its answer goes to the Home Chat: said before the choices, with a way there and nothing done by itself
    await expect(page.locator("[data-bot-answer-place]")).toHaveText("The chat that asked this is closed. Your answer goes to Frontend fix’s home chat.");
    await shot(page, `closed-question-wide-${theme}`);
    await page.locator("main nav").getByRole("link", { name: "Home chat" }).click();
    await at(page, "fix-home");
    await page.goBack();
    await at(page, "fix-old");
    await side.getByRole("link", { name: /Roll back or fix first/ }).click(); // an open branch keeps its answer
    await at(page, "fix-login");
    await expect(card(page, "Roll back")).toBeVisible();
    await expect(page.locator("[data-bot-answer-place]")).toHaveCount(0);
    // and the bot's row is still the way to its Home Chat
    await side.getByRole("link", { name: /^Frontend fix/ }).click();
    await at(page, "fix-home");
    await expect(page.locator("[data-chat-title]")).toHaveText("Home chat");
    await noOverflow(page);
  });

  test(`a phone's main chat says how many bots wait, and leads to the question (${theme})`, async ({ openApp }) => {
    const { options } = hub();
    const page = await openApp({ ...options, theme, viewport: PHONE, path: "/persona" });
    // the page reads its lists after the main chat's first messages, or after ten seconds as in this fixture
    await expect(page.getByRole("button", { name: "Sidebar, 2 need you" })).toBeVisible({ timeout: 15_000 });
    await shot(page, `home-phone-${theme}`);
    await openDrawer(page);
    const link = sidebar(page).getByRole("link", { name: /Roll back or fix first/ });
    await expect(link).toBeInViewport();
    await shot(page, `list-phone-${theme}`);
    await link.click();
    await at(page, "fix-login");
    await expect(card(page, "Roll back")).toBeVisible();
    await expect(page.locator("[data-chat-bot]")).toHaveText("Frontend fix");
    await noOverflow(page);
    await shot(page, `question-phone-${theme}`);
  });

  for (const [size, viewport] of [["wide", DESKTOP], ["phone", PHONE]] as const) {
    test(`lists, switches and folds a bot's chats (${size}, ${theme})`, async ({ openApp }) => {
      const { state, options } = hub();
      const page = await openApp({ ...options, theme, viewport, path: "/s/studio/fix-home" });
      await page.getByTestId("bot-chats-action").click();
      const box = page.getByRole("dialog");
      await expect(box.getByRole("link")).toHaveText([/^Home chat/, /^Login page is blankRoll back/, /^Component library upgrade/]);
      await expect(box.locator("[aria-current=page]")).toHaveText(/Home chat/);
      await expect(box.getByRole("button", { name: /^Automatic runs/ })).toHaveAttribute("aria-expanded", "false");
      await shot(page, `chats-${size}-${theme}`);
      await box.getByRole("button", { name: /^Closed/ }).click();
      await expect(box.getByRole("link", { name: /Button styles/ })).toBeVisible();
      await shot(page, `chats-closed-${size}-${theme}`);
      await box.getByRole("button", { name: "Icon audit" }).click(); // brought back first
      await at(page, "fix-icons");
      expect(state.posts.map((p) => p.body)).toEqual([{ machineId: "studio", botId: "b-fix", chatId: "c5" }]);
      await page.getByTestId("bot-chats-action").click();
      await box.getByRole("link", { name: /Component library/ }).click();
      await at(page, "fix-library");
      await expect(box).toHaveCount(0);
      await noOverflow(page);
    });
  }
}

const creates = (posts: { path: string; body: Record<string, unknown> }[]) => posts.filter((p) => p.path.endsWith("/chats"));

test("a double press starts one chat, and what is typed there goes there", async ({ openApp }) => {
  const { state, options } = hub();
  const page = await openApp({ ...options, viewport: DESKTOP, path: "/s/studio/fix-home" });
  await page.getByTestId("bot-chats-action").click();
  await page.getByTestId("bot-chat-new").dblclick();
  await at(page, "fix-new");
  expect(creates(state.posts)).toHaveLength(1);
  await page.locator("textarea").fill("Look at the footer next");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect.poll(() => state.posts.filter((p) => !p.path.endsWith("/chats")).map((p) => p.path)).toContainEqual(expect.stringContaining("/sessions/studio/fix-new/"));
  expect(state.posts.some((p) => p.path.includes("fix-home"))).toBe(false);
});

for (const viewport of [DESKTOP, PHONE]) {
  test(`a list as long as the hub makes it keeps New chat in reach (${viewport.width})`, async ({ openApp }) => {
    const { state, options } = hub();
    state.chats = [state.chats[0], ...Array.from({ length: 199 }, (_, i) => ({ chatId: `n${i}`, sessionId: `n${i}`, title: `Chat ${i}`, closed: i > 30, lastActiveMs: ago(100 + i) }))];
    const page = await openApp({ ...options, viewport, path: "/s/studio/fix-home" });
    await page.getByTestId("bot-chats-action").click();
    const box = page.getByRole("dialog"), start = page.getByTestId("bot-chat-new");
    await box.getByRole("button", { name: /^Closed/ }).click();
    await expect(box.getByRole("link")).toHaveCount(200);
    await expect(start).toBeInViewport({ ratio: 1 });
    // nothing of the list shows under it, and the last line is not behind it once scrolled to
    expect(await start.evaluate((b) => { const r = b.getBoundingClientRect(); return document.elementFromPoint(r.left + 20, r.bottom + 6)?.closest("li") ?? null; })).toBeNull();
    const note = box.getByText("The newest 200 chats are listed here. Older ones are in Orca.");
    await note.scrollIntoViewIfNeeded();
    expect(await note.evaluate((n) => { const r = n.getBoundingClientRect(); return document.elementFromPoint(r.left + 12, r.bottom - 3) === n; })).toBe(true);
    await shot(page, `chats-many-${viewport.width}`);
    await noOverflow(page);
  });
}

test("a lost answer, a reload and a retry are still one chat", async ({ openApp }, testInfo) => {
  const { state, options } = hub();
  state.create = (n) => (n === 1 ? "lost" : undefined as never);
  const page = await openApp({ ...options, viewport: DESKTOP, path: "/s/studio/fix-home" });
  testInfo.annotations.push({ type: "expected-http-502", description: `${new URL(page.url()).origin}/api/v1/agents/sessions/bot_orca-fix%3Aendpoint/chats` });
  await page.getByTestId("bot-chats-action").click();
  await page.getByTestId("bot-chat-new").click();
  await expect(page.getByRole("alert")).toContainText("never a second one");
  await at(page, "fix-home");
  await shot(page, "chats-unconfirmed");
  await page.reload();
  await page.getByTestId("bot-chats-action").click();
  await expect(page.getByRole("dialog")).toContainText("wasn’t confirmed");
  await page.getByRole("button", { name: "Try again" }).click();
  await at(page, "fix-new");
  const ids = creates(state.posts).map((p) => p.body.clientId);
  expect([ids.length, new Set(ids).size]).toEqual([2, 1]);
});

test("when the hub cannot tell, the list is read again and nothing starts by itself", async ({ openApp }, testInfo) => {
  const { state, options } = hub();
  state.create = () => ({ status: 409, body: { error: "unresolved", code: "bot_chat_unresolved" } });
  const page = await openApp({ ...options, viewport: PHONE, path: "/s/studio/fix-home" });
  testInfo.annotations.push({ type: "expected-http-409", description: `${new URL(page.url()).origin}/api/v1/agents/sessions/bot_orca-fix%3Aendpoint/chats` });
  await page.getByTestId("bot-chats-action").click();
  await expect(page.getByTestId("bot-chat-new")).toBeVisible();
  const reads = state.reads;
  await page.getByTestId("bot-chat-new").click();
  await expect(page.getByRole("alert")).toContainText("can’t tell");
  await expect.poll(() => state.reads).toBeGreaterThan(reads);
  expect(creates(state.posts)).toHaveLength(1);
  await at(page, "fix-home");
  await shot(page, "chats-unresolved-phone");
});

for (const theme of ["light", "dark"] as const) {
  test(`a Home Chat the bot has left says so and keeps the draft (${theme})`, async ({ openApp }) => {
    const { state, options, pushSessions } = hub();
    const page = await openApp({ ...options, theme, viewport: theme === "light" ? DESKTOP : PHONE, path: "/s/studio/fix-home" });
    await expect(page.locator("[data-chat-title]")).toHaveText("Home chat");
    await (await composer(page)).fill("One more thing about the header");
    const old = state.sessions.find((s) => s.session_id === "fix-home")!;
    // the old one is folded under the new one from now on; for a moment the new one is still folded under the old
    const next = chat("fix-home-2", "Frontend fix", "b-fix", "Frontend fix", { bot: { id: "b-fix", name: "Frontend fix", home: true }, folded_under: "fix-home", folded_as: "side" });
    Object.assign(old, { title: "Home", bot: { id: "b-fix", name: "Frontend fix", home: false }, folded_under: "fix-home-2", folded_as: "side" });
    state.sessions.push(next);
    state.rows.find((r) => r.title === "Frontend fix")!.bot.sessionId = "fix-home-2";
    pushSessions();
    state.send!({ type: "agents", session_ids: [] });
    const strip = page.locator("nav:has([data-bot-moved])");
    await expect(strip).toContainText("Frontend fix has a new home chat", { timeout: 5_000 });
    await at(page, "fix-home");
    await expect(page.locator("textarea")).toHaveValue("One more thing about the header");
    await shot(page, `moved-${theme}`);
    await strip.getByRole("link", { name: "Go to the new chat" }).click();
    await at(page, "fix-home-2");
    await expect(page.locator("[data-chat-title]")).toHaveText("Home chat");
    Object.assign(next, { folded_under: undefined, folded_as: undefined });
    pushSessions();
    await expect(await composer(page)).toHaveValue("");
    await page.goBack();
    await expect(strip).toBeVisible();
    await expect(await composer(page)).toHaveValue("One more thing about the header");
    await noOverflow(page);
  });
}

test("a message on a closed chat's page takes back where the answer goes, before anything answers it", async ({ openApp }) => {
  const { state, options, pushSessions } = hub();
  const page = await openApp({ ...options, viewport: DESKTOP, path: "/s/studio/fix-old" });
  const place = page.locator("[data-bot-answer-place]"), choice = card(page, "Change");
  await expect(place).toBeVisible();
  // the choices from the card's foot: any card moves up for the strip of a message on its way, not for the line
  const up = async () => Math.round((await page.getByText("Tap an option to answer").boundingBox())!.y - (await choice.boundingBox())!.y);
  await page.waitForTimeout(400); // the card's entrance
  const before = await up();
  let release!: () => void;
  const held = new Promise<void>((r) => { release = r; });
  await page.route("**/fix-old/messages", async (route) => { await held; await route.fallback(); });
  await page.locator("textarea[data-composer-input]").fill("One more thing first");
  await page.keyboard.press("Enter");
  await expect(place).toHaveCount(0, { timeout: 1_000 }); // no answer to the message yet, and the chat's row still says closed
  expect(await up()).toBe(before);
  // Orca opened the chat. The row that says closed comes once more, late, and changes nothing
  delete state.chats.find((c) => c.sessionId === "fix-old")!.closed;
  release();
  await expect.poll(() => state.posts.filter((p) => p.path.endsWith("/fix-old/messages")).map((p) => p.body.text)).toEqual(["One more thing first"]);
  pushSessions();
  await page.waitForTimeout(500);
  await expect(place).toHaveCount(0);
  expect(state.posts.filter((p) => p.path.includes("fix-home"))).toEqual([]);
});

test("a chat nobody has named is not called by Orca's word for it, and one somebody named so is", async ({ openApp }) => {
  const { state, options } = hub();
  const fix = { id: "b-fix", name: "Frontend fix", home: false };
  const now = (sid: string, over: Record<string, unknown>) => Object.assign(state.sessions.find((s) => s.session_id === sid)!, over);
  now("fix-library", { title: "Grok Chat", bot: { ...fix, untitled: true } });
  now("fix-old", { title: "Home", bot: { ...fix, untitled: true } });
  now("fix-login", { title: "Home" });
  delete state.chats.find((c) => c.sessionId === "fix-library")!.title;
  const page = await openApp({ ...options, viewport: DESKTOP, path: "/s/studio/fix-library" });
  const name = page.locator("[data-chat-title]");
  await expect(name).toHaveText("New chat");
  await expect(page).toHaveTitle(/New chat/);
  // the card's own copy still has the chat's earlier title: the chat's row is the newer one
  await page.goto(new URL("/inbox", page.url()).href);
  await expect(page.locator("main [data-bot-chat]").filter({ hasText: "Earlier chat" })).toHaveCount(1);
  await page.goto(new URL("/s/studio/fix-old", page.url()).href);
  await expect(name).toHaveText("Earlier chat");
  await page.getByTestId("bot-chats-action").click();
  await expect(page.getByTestId("bot-chat-new")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(name).toHaveText("Button styles"); // what the list calls it: the last words asked there
  await page.goto(new URL("/s/studio/fix-login", page.url()).href);
  await expect(name).toHaveText("Home");
  await shot(page, "untitled");
});

// #50538: what the review of the bots' pages found, at both widths
for (const [width, viewport] of [["wide", DESKTOP], ["phone", PHONE]] as const) {
  const phone = width === "phone";

  test(`a question's line has no menu of its own, and its bot keeps one (${width})`, async ({ openApp }) => {
    const { state, options } = hub();
    const page = await openApp({ ...options, viewport, path: "/s/studio/helper-a-home" });
    if (phone) await openDrawer(page);
    const question = sidebar(page).getByRole("link", { name: /Roll back or fix first\?/ }), own = sidebar(page).locator("a:has([data-bot-avatar])").filter({ hasText: "Frontend fix" });
    const menu = page.getByRole("menu");
    // a long press on a touch screen sends the same event as a right click
    const ask = (row: typeof own) => (phone ? row.dispatchEvent("contextmenu", { bubbles: true, cancelable: true }) : row.click({ button: "right" }));
    await ask(own);
    await expect(menu.getByRole("menuitem").first()).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(menu).toHaveCount(0);
    await ask(question);
    await page.waitForTimeout(300);
    await expect(menu).toHaveCount(0);
    await question.click();
    await at(page, "fix-login");
    expect(state.posts).toEqual([]);
  });

  test(`New Agent's page keeps out of a bot's own folder (${width})`, async ({ openApp }) => {
    const { state, options, pushSessions } = hub();
    // a home the user moved out of the app's own directory: only the bot's session tells
    const home = "/srv/helper";
    state.sessions.find((s) => s.session_id === "helper-a-home")!.cwd = home;
    state.sessions.push(
      { ...chat("guest", "Read the notes", "", ""), bot: undefined, cwd: `${home}/notes`, updated_at: AT },
      { ...chat("side", "Build the app", "b-helper-a", "Helper"), cwd: "/work/app" },
      { ...chat("elsewhere", "The same path", "", ""), bot: undefined, machine_id: "attic", cwd: home },
    );
    const api: typeof options.api = (request) => {
      if (/^\/machines\/[^/]+\/launchers$/.test(request.path)) return { body: { launchers: [{ name: "claude", agent: "claude", prompt_optional: true }] } };
      if (/^\/machines\/[^/]+\/dirs$/.test(request.path)) {
        const path = new URLSearchParams(request.search).get("path") || "/home/me";
        return { body: { path, parent: "/", entries: [], recent: [{ path: home, name: "helper" }, { path: "/work/app", name: "app" }] } };
      }
      if (/^\/machines\/[^/]+\/stat$/.test(request.path)) return { body: { stats: [] } };
      return options.api(request);
    };
    const page = await openApp({ ...options, api, viewport, path: "/agents/new", storage: { "new.machine": "studio", "new.cwd.studio": home } });
    const folder = page.getByTestId("new-agent-folder-trigger"), reason = page.getByTestId("new-agent-start-reason"), start = page.getByTestId("new-agent-start");
    await expect(folder).toContainText("app"); // not the last start's, nor where another Agent worked last
    await page.locator("textarea[data-composer-input]").fill("Look around");
    await expect(start).toBeEnabled();
    const to = async (path: string) => {
      if ((await folder.getAttribute("aria-expanded")) !== "true") await folder.click();
      await page.getByPlaceholder("~/code/project").fill(path);
    };
    for (const path of [home, `${home}/notes`, "/home/me/.orca/bots/trip-planner"]) {
      await to(path);
      await expect(reason).toHaveAttribute("data-blocker-code", "bot_folder");
      await expect(start).toBeDisabled();
    }
    await noOverflow(page);
    await shot(page, `new-agent-bot-folder-${width}`);
    await to("/srv/helper-app"); // a project beside it
    await expect(reason).toHaveCount(0);
    await expect(start).toBeEnabled();
    // a bot starts there while the page is open
    state.sessions.push(chat("late", "Newcomer", "b-late", "Newcomer", { cwd: "/srv/helper-app", bot: { id: "b-late", name: "Newcomer", home: true } }));
    pushSessions();
    await expect(reason).toHaveAttribute("data-blocker-code", "bot_folder");
    await expect(start).toBeDisabled();
    expect(state.posts).toEqual([]);
  });

  // #50607: the hub decides for each card whether it may name its chat, whatever the chat's own row is called
  test(`a card without a name for its chat goes by its bot, though the page knows the chat's name (${width})`, async ({ openApp }) => {
    const { state, options, pushSessions } = hub();
    const page = await openApp({ ...options, viewport, path: "/inbox" });
    const line = page.locator("main a").filter({ hasText: "Roll back or fix first?" }), asked = page.locator("[data-bot-question]").filter({ hasText: "Roll back or fix first?" });
    await expect(line.locator("[data-bot-chat]")).toHaveText("Login page is blank");
    // the same card again, without the name; the chat's row and the bot's own row go on having it
    const { session_title: _, ...bare } = state.cards[0];
    state.cards[0] = bare;
    state.send!({ type: "interaction", interaction: bare });
    await expect(line.locator("[data-bot-chat]")).toHaveText("New chat");
    await expect(line).toContainText("Frontend fix");
    pushSessions();
    await page.waitForTimeout(300);
    await expect(page.locator("main")).not.toContainText("Login page is blank");
    if (phone) await openDrawer(page);
    await expect(asked).toHaveText("Roll back or fix first?In another chat");
    // #50636: a line whose own entry loses the name, while its card keeps it, takes the name from nowhere
    const closed = page.locator("a:has([data-bot-question])").filter({ hasText: "Keep the old button colors?" });
    await expect(closed).toHaveText("Keep the old button colors?In “Button styles”, closed");
    const fix = state.rows.find((r) => r.title === "Frontend fix")!;
    fix.bot = { ...fix.bot, waiting: WAITING.map(({ chatTitle: _, ...entry }) => entry) };
    state.send!({ type: "agents", session_ids: [fix.id] });
    await expect(closed).toHaveText("Keep the old button colors?In a closed chat");
    await expect(closed).toHaveAttribute("href", /\/fix-old\b/);
    await shot(page, `card-without-name-${width}`);
    // read again from the start, and on Overview
    for (const path of ["/inbox", "/overview"]) {
      await page.goto(new URL(path, page.url()).href);
      const row = page.locator("main a, main button").filter({ hasText: "Roll back or fix first?" }).first();
      await expect(row).toContainText("New chat");
      await expect(row).toContainText("Frontend fix");
      await expect(page.locator("main")).not.toContainText("Login page is blank");
    }
    await shot(page, `card-without-name-overview-${width}`);
    // the chat's own page is called what its row is called
    await page.goto(new URL("/s/studio/fix-login", page.url()).href);
    await expect(page.locator("[data-chat-title]")).toHaveText("Login page is blank");
    await expect(page.locator("[data-bot-answer-place]")).toHaveCount(0);
    // and the name comes back with the card
    state.cards[0] = { ...bare, session_title: "Login page is blank" };
    await page.goto(new URL("/inbox", page.url()).href);
    await expect(line.locator("[data-bot-chat]")).toHaveText("Login page is blank");
  });

  // #50839: the dialog and the line over the closed chat's card read the bot's chats at the same time
  test(`a late list of chats gives a chat no title that a later one no longer has (${width})`, async ({ openApp }) => {
    const { state, options, pushSessions } = hub();
    Object.assign(state.sessions.find((s) => s.session_id === "fix-old")!, { title: "Home", bot: { id: "b-fix", name: "Frontend fix", home: false, untitled: true } });
    const page = await openApp({ ...options, viewport, path: "/inbox" });
    const name = page.locator("[data-chat-title]"), box = page.locator("textarea[data-composer-input]").first(), place = page.locator("[data-bot-answer-place]");
    let first: (() => void) | undefined, later = 0;
    await page.route("**/chats", async (route) => {
      const late = !first && !later;
      if (late) await new Promise<void>((r) => { first = r; });
      else later++;
      await route.fulfill({ json: { machineId: "studio", botId: "b-fix", canCreate: true, chats: late ? state.chats : state.chats.filter((c) => c.sessionId !== "fix-old") } });
    });
    await page.goto(new URL("/s/studio/fix-old", page.url()).href);
    await expect.poll(() => Boolean(first)).toBe(true); // the line's read, held back
    await expect(name).toHaveText("Earlier chat");
    const folded = page.locator("[data-composer-collapsed-bar]");
    if (await folded.isVisible()) await folded.click();
    await box.fill("One more thing");
    await page.getByTestId("bot-chats-action").click();
    await expect(page.getByTestId("bot-chat-new")).toBeVisible(); // the dialog's, answered
    expect(later).toBeGreaterThan(0);
    first!();
    await page.keyboard.press("Escape");
    await expect(place).toHaveText("The chat that asked this is closed. Your answer goes to Frontend fix’s home chat."); // what the first one was asked for
    Object.assign(state.sessions.find((s) => s.session_id === "fix-old")!, { updated_at: new Date(NOW + 1000).toISOString(), last_text: "More" });
    pushSessions();
    await page.waitForTimeout(300);
    await expect(name).toHaveText("Earlier chat");
    await expect(box).toHaveValue("One more thing");
    await noOverflow(page);
  });

  test(`a card whose chat gets another name keeps its place, the words typed and the caret (${width})`, async ({ openApp }) => {
    const { state, options } = hub();
    const answers: { path: string; body: unknown }[] = [];
    const api: typeof options.api = (request) => {
      if (request.method !== "POST" || !request.path.startsWith("/interactions/")) return options.api(request);
      if (request.path.endsWith("/resolve")) answers.push(request);
      return { body: { ok: true } };
    };
    const page = await openApp({ ...options, api, viewport, path: "/s/studio/fix-login" });
    const owner = { id: "b-fix", name: "Frontend fix", home: false };
    const first = question("i1", "fix-login", "Login page is blank", "Roll back or fix first?", ["Roll back", "Fix first"], owner);
    await expect(card(page, "Fix first")).toBeVisible();
    state.send!({ type: "interaction", interaction: { ...question("i4", "fix-login", "Login page is blank", "Tell the team?", ["Tell", "Not yet"], owner), created_at: new Date(NOW + 1000).toISOString() } });
    const box = page.locator("[data-pending-card] textarea").first();
    await box.fill("Neither, ask Mia");
    const before = await box.boundingBox();
    state.send!({ type: "interaction", interaction: { ...first, session_title: "Home", bot: { ...owner, untitled: true } } });
    await page.waitForTimeout(500);
    await expect(page.locator("[data-pending-card]").first()).toContainText("Roll back or fix first?");
    await expect(box).toHaveValue("Neither, ask Mia");
    await expect(box).toBeFocused();
    expect(await box.boundingBox()).toEqual(before);
    await box.press("Enter");
    await expect.poll(() => answers.map((a) => a.path)).toEqual(["/interactions/i1/resolve"]);
    expect(JSON.stringify(answers[0].body)).toContain("Neither, ask Mia");
    expect(state.posts).toEqual([]);
  });
}

// #50839: by account each group is read by itself, and the whole list beside them has its first page only
for (const beside of ["without the bot", "with the bot as it was"]) test(`the hover card follows the group its row is in, the whole list ${beside}`, async ({ openApp }) => {
  const { state, options } = hub();
  const old = state.rows.find((r) => r.title === "Frontend fix")!;
  let revision = 1;
  const listed = <T,>(rows: T[], q: URLSearchParams) => ({ sessions: q.has("since") && q.get("since") === `r${revision}` ? [] : rows, remove: [], added: [], has_more: false, total: rows.length, revision: `r${revision}` });
  const api: typeof options.api = (request) => {
    const q = new URLSearchParams(request.search);
    if (request.path === "/agents/sessions") {
      const group = q.get("group"), rows = group ? state.rows.filter((r) => r.accountId === group) : state.rows.flatMap((r) => (r.title !== "Frontend fix" ? [r] : beside === "without the bot" ? [] : [old]));
      if (q.has("counts")) return { body: { total: rows.length, revision: `r${revision}`, machine: {}, project: {}, state: {}, group: Object.fromEntries((group ? rows : state.rows).map((r) => [r.accountId, 1])) } };
      return { body: listed(rows, q) };
    }
    if (request.path === "/sessions" && request.method === "GET") return { body: q.has("counts") ? { total: 0, revision: "s1", machine: {}, project: {}, state: {}, group: {} } : { ...listed(state.sessions, new URLSearchParams()), revision: "s1" } };
    return options.api(request);
  };
  const page = await openApp({ ...options, features: [...options.features, "sessions_list"], api, viewport: DESKTOP, path: "/inbox", storage: { "persona.personalBrowseBy": "group" } });
  const row = sidebar(page).locator("a:has([data-bot-avatar])").filter({ hasText: "Frontend fix" }), hover = page.locator("[data-sidebar-row-hover-card]");
  const is = async (facts: Record<string, unknown>) => {
    state.rows = state.rows.map((r) => (r.title === "Frontend fix" ? { ...r, bot: { ...r.bot, ...facts } } : r));
    await page.clock.setFixedTime(new Date(NOW + ++revision * 3_000)); // a list reads once in two seconds at most
    state.send!({ type: "agents", session_ids: [old.id] });
  };
  await is({ ask: "Which one first?" });
  await expect(row).toBeVisible();
  await row.hover();
  await expect(hover).toContainText("Which one first?");
  await is({ ask: "Which one then?" });
  await expect(hover).toContainText("Which one then?");
  await is({ ask: undefined, sessionId: undefined, waiting: [{ id: "q1", terminalOnly: true }] });
  await expect(hover).not.toContainText("Which one");
  await expect(hover).not.toContainText("Roll back");
  await expect(hover).toContainText("Needs you");
  await shot(page, `hover-group-${beside.split(" ")[0]}`);
  state.rows = state.rows.filter((r) => r.title !== "Frontend fix"); // the group is gone, and the card with it
  await page.clock.setFixedTime(new Date(NOW + ++revision * 3_000));
  state.send!({ type: "agents", session_ids: [] });
  await expect(row).toHaveCount(0);
  await expect(hover).toHaveCount(0);
});

async function openAll(openApp: OpenAppFn, options: Parameters<OpenAppFn>[0]) {
  const page = await openApp({ ...options, viewport: DESKTOP, path: "/inbox" });
  await expect(sidebar(page).locator("a:has([data-bot-avatar])")).toHaveCount(7);
  return page;
}

test("an older hub's bots work as before: the row's question, its Home Chat, no switcher", async ({ openApp }) => {
  const { options } = hub({ old: true });
  const page = await openAll(openApp, options);
  const side = sidebar(page);
  expect((await names(page)).slice(0, 2)).toEqual(["Frontend fix", "Release helper"]);
  await expect(side.locator("[data-bot-question]")).toHaveCount(0);
  await side.getByRole("link", { name: /Roll back or fix first/ }).click();
  await at(page, "fix-home");
  await expect(page.locator("[data-chat-bot]")).toHaveText("Frontend fix");
  await expect(page.getByTestId("bot-chats-action")).toHaveCount(0);
  await shot(page, "older-hub-wide");
});

test("Bot chats is offered only once it is chosen, and a question needs no choosing", async ({ openApp }) => {
  const { options } = hub({ switcher: "hidden" });
  const page = await openAll(openApp, options);
  await sidebar(page).getByRole("link", { name: /Roll back or fix first/ }).click();
  await at(page, "fix-login");
  await expect(card(page, "Roll back")).toBeVisible();
  await expect(page.getByTestId("bot-chats-action")).toHaveCount(0);
  await page.locator("[data-chat-header]").getByRole("button", { name: "More actions" }).click();
  await expect(page.getByRole("menuitem", { name: "Bot chats" })).toHaveCount(0);
});

test("one source without an account hides no other bots", async ({ openApp }) => {
  const { options } = hub({ sources: [{ source: "gateway", enabled: true, setup: "no_accounts", accounts: [] }, { source: "off", enabled: false }] });
  await openAll(openApp, options);
});
