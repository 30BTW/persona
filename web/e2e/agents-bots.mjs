// Agents → Bots in the real app against the mock hub's made-up bots (scripts/mock/orca_bots_mock.py), wide and narrow,
// light and dark:
//   - a bot's row in the sidebar and on /a says what matters now (its question, Working, Paused, Offline, its last words
//     or what it is for) and counts what waits for the user; every other row is as it was (#41197);
//   - its row opens the bot's own Agent chat, also when the Agents list hides that chat, and stays lit; /a/<id> becomes the
//     chat in place, so Back leads where the reader came from; the sidebar stays with the bot's row, not its chat's other
//     one in the Agents list; the row follows the hub's `agents` event;
//   - a bot whose chat no list has keeps its conversation page: the work behind one closed line a turn, no JSON anywhere;
//   - an endpoint from a hub without `bot` keeps the first assignment → reply → follow-up flow it had (#12610).
//
//   MOCK_ORCA_BOTS=1 MOCK_PERSONAL_AGENTS=1 MOCK_SESSIONS_LIST=1 MOCK_MANAGERS=0 PORT=18797 python3 scripts/mock/mock_hub.py &
//   (cd web && PERSONA_HUB_URL=http://127.0.0.1:18797 npx vite --port 5197 --strictPort &)
//   node web/e2e/agents-bots.mjs http://127.0.0.1:5197 --hub http://127.0.0.1:18797 --shots <directory> [--executable <chromium>]
//
// Without --executable (or PERSONA_E2E_CHROMIUM) it drives the installed Chrome. Exits 1 on a failed check, 2 on its timeout.
import assert from "node:assert/strict";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined);
const base = (args[0] ?? "").replace(/\/$/, "");
const hub = flag("--hub")?.replace(/\/$/, "");
const shots = flag("--shots");
const executable = flag("--executable") || process.env.PERSONA_E2E_CHROMIUM;
if (!base || !hub || !shots) throw new Error("usage: agents-bots.mjs <web URL> --hub <mock URL> --shots <directory> [--executable <chromium>]");
mkdirSync(shots, { recursive: true });
const browser = await chromium.launch(executable ? { executablePath: executable, headless: true, args: ["--no-sandbox"] } : { channel: "chrome", headless: true, args: ["--no-sandbox"] });
const watchdog = setTimeout(() => { console.error("FAIL agents-bots browser harness: timeout"); process.exit(2); }, 420_000);
let activePage;

const FIXTURES = [
  { name: "wide-light", theme: "light", width: 1440, height: 1000 },
  { name: "wide-dark", theme: "dark", width: 1440, height: 1000 },
  { name: "narrow-light", theme: "light", width: 390, height: 844 },
  { name: "narrow-dark", theme: "dark", width: 390, height: 844 },
];

async function open(fixture, part) {
  const context = await browser.newContext({ viewport: { width: fixture.width, height: fixture.height }, colorScheme: fixture.theme, reducedMotion: "reduce", locale: "en-US", deviceScaleFactor: 2, hasTouch: fixture.width < 500, isMobile: fixture.width < 500 });
  const page = await context.newPage();
  activePage = page;
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  await page.addInitScript((theme) => {
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", theme);
    localStorage.setItem("sidebar.agents.always_show", "1"); // off by default since #50079; the checks below compare it with Bots
  }, fixture.theme);
  return {
    context, page, wide: fixture.width >= 1024,
    shot: (name) => page.screenshot({ path: join(shots, `${name}-${fixture.name}.png`), animations: "disabled" }),
    done: async () => {
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1), true, "no horizontal overflow");
      assert.deepEqual(errors, [], "no browser page errors");
      console.log(`PASS ${fixture.name}: ${part}`);
      await context.close();
    },
  };
}

// ── the bots of a hub that says what they are doing ──────────────────────────

const mock = async (query) => (await fetch(`${hub}/mock/orca-bots?${new URLSearchParams(query)}`, { headers: { Authorization: "Bearer mock" }, signal: AbortSignal.timeout(10_000) })).json();
/** What each bot's row says: its line, the line's mark, and whether what waits for the user stands at its end. */
const ROWS = {
  "Release bot": ["Publish the 2.4 notes today?", "alert", "1"],
  "Research bot": ["Working", "arc", ""],
  "Nightly watch": ["Paused", "", ""],
  "Docs helper": ["The install page now has the Linux steps, and the old screenshots are gone.", "", ""],
  "Starter bot": ["Answers questions about the build", "", ""],
  "Travel desk": ["Offline", "ring", ""],
  "Backup keeper": ["Last night's backup is complete.", "", ""],
  "Inbox sorter": ["Two of the twelve need an answer from you.", "", ""],
};
const OTHERS = ["周报助手", "旅行规划"]; // i18n-ignore: the mock's other personal agents, which have no `bot`

/** The bots' rows in a box of the page, as drawn, by the bot's name. */
const readRows = (box) => box.locator("a:has([data-bot-line])").evaluateAll((links) => Object.fromEntries(links.map((a) => {
  const line = a.querySelector("[data-bot-line]");
  const end = line.previousElementSibling;
  return [end.firstElementChild.textContent, {
    said: [line.textContent, line.querySelector(".status-mark")?.getAttribute("data-shape") ?? "", end.querySelector(".text-status-needs-ink")?.firstChild.textContent ?? ""],
    href: a.getAttribute("href"), height: Math.round(a.getBoundingClientRect().height), current: a.getAttribute("aria-current"),
  }];
})));
const noJSON = async (page, where) => assert.doesNotMatch(await page.locator(where).innerText(), /[{[]\s*"|"\s*:/, `no raw JSON in ${where}`);
const path = (page) => page.evaluate(() => decodeURIComponent(location.pathname));

async function bots(fixture) {
  await mock({ reset: "1" });
  const { bots: facts } = await mock({});
  const id = (title) => facts.find((b) => b.title === title).id;
  const chat = (title) => facts.find((b) => b.title === title).bot.sessionId;
  const { page, wide, shot, done } = await open(fixture, "rows, chats, links, live changes and the conversation page");
  // a bot's chat opens at its tab's address, /t/<computer>/<space>/<tab>/<session>, like any Agent's
  const inChat = (title) => page.waitForFunction((sid) => location.pathname.includes(sid), chat(title), { timeout: 20_000 });

  // the page /a: every state, one row height, other sources' rows as before
  await page.goto(`${base}/a?token=mock`, { waitUntil: "domcontentloaded", timeout: 60_000 });
  const main = page.locator("main");
  await main.locator("a:has([data-bot-line])").nth(7).waitFor({ state: "attached", timeout: 60_000 });
  await page.waitForTimeout(700); // the lists' entrance
  const onPage = await readRows(main);
  assert.deepEqual(Object.fromEntries(Object.entries(onPage).map(([k, v]) => [k, v.said])), ROWS, "the page's rows say what matters now");
  assert.equal(new Set(Object.values(onPage).map((r) => r.height)).size, 1, "every bot's row is as tall as the next");
  assert.equal(onPage["Inbox sorter"].href, `/a/${encodeURIComponent(id("Inbox sorter"))}`, "a bot whose chat no list has links to its conversation page");
  assert.equal(onPage["Release bot"].href, `/s/macbook/${chat("Release bot")}`, "a bot links to its own chat");
  for (const other of OTHERS) {
    const row = main.getByRole("link", { name: new RegExp(other) });
    assert.equal(await row.locator("[data-bot-line], [data-bot-avatar], time").count(), 0, `${other} is drawn as before`);
  }
  await noJSON(page, "main");
  await shot("bots-page");

  // the sidebar's section says the same, row for row
  if (!wide) await page.getByRole("button", { name: "Sidebar", exact: true }).first().click();
  const side = page.locator("[data-sidebar-column]");
  await side.locator("a:has([data-bot-line])").nth(7).waitFor({ state: "attached", timeout: 30_000 });
  await side.locator("a:has([data-bot-line])").first().scrollIntoViewIfNeeded();
  await page.waitForTimeout(400);
  const inSidebar = await readRows(side);
  assert.deepEqual(Object.fromEntries(Object.entries(inSidebar).map(([k, v]) => [k, [v.said, v.href]])), Object.fromEntries(Object.entries(onPage).map(([k, v]) => [k, [v.said, v.href]])), "the sidebar's rows are the page's");
  await shot("bots-sidebar");

  // the search finds a bot by its name and by its words, and only it
  const list = side.locator("[data-paged-sessions=personal]");
  await list.getByRole("searchbox").or(list.locator("input")).first().fill("notes");
  await page.waitForFunction(() => document.querySelectorAll("[data-sidebar-column] a:has([data-bot-line])").length === 1, null, { timeout: 15_000 });
  assert.deepEqual(Object.keys(await readRows(side)), ["Release bot"]);
  await list.locator("input").first().fill("");
  await side.locator("a:has([data-bot-line])").nth(7).waitFor({ state: "attached", timeout: 15_000 });

  // the hub's word for a bot changes in place, on the event alone
  await mock({ bot: "docs", status: "needs_you", ask: "Which page first?" });
  await side.locator("a", { hasText: "Which page first?" }).waitFor({ timeout: 10_000 });
  await mock({ bot: "docs", status: "idle" });
  await side.locator("a", { hasText: "Which page first?" }).waitFor({ state: "detached", timeout: 10_000 });

  // the row opens the chat, with the bot's question in it; the sidebar stays where it is, that row lit
  const scrolled = () => side.locator("a:has([data-bot-line])").first().evaluate((row) => {
    for (let box = row.parentElement; box; box = box.parentElement) if (/auto|scroll/.test(getComputedStyle(box).overflowY)) return box.scrollTop;
    throw new Error("the sidebar does not scroll");
  });
  const top = await scrolled();
  await side.getByRole("link", { name: /Release bot/ }).first().click();
  await inChat("Release bot");
  await page.getByText("Wait for Monday", { exact: true }).first().waitFor({ timeout: 30_000 });
  await page.waitForTimeout(600);
  if (wide) {
    assert.equal((await readRows(side))["Release bot"].current, "page", "the bot whose chat is open is lit");
    assert.equal(await scrolled(), top, "the sidebar did not jump to the chat's row in the Agents list");
  }
  await shot("bots-chat");
  await page.goBack();
  await page.waitForFunction(() => location.pathname === "/a", null, { timeout: 15_000 });

  // a chat the Agents list hides (its folder is on the hidden list) opens all the same
  if (wide) {
    await side.getByRole("link", { name: /Backup keeper/ }).first().click();
    await inChat("Backup keeper");
    await main.getByText("Last night's backup is complete.").first().waitFor({ timeout: 30_000 });
    await page.waitForTimeout(600);
    assert.equal(await side.locator("a[aria-current=page]").count(), 1, "the Agents list has no row for this chat");
    assert.equal((await readRows(side))["Backup keeper"].current, "page", "and the bot's own row is lit");
    await shot("bots-hidden-chat");
  }

  // With Bots shown, bot.home sessions leave the Agents list and Agents page, empty groups are not drawn, and the opened
  // chat is lit in one place (#42034). With Bots hidden (sources=off), they stay in Agents and on /agents with the Bot mark.
  const botInView = async (title) => {
    const seen = () => page.waitForFunction((title) => {
      const row = [...document.querySelectorAll("[data-sidebar-column] a[aria-current=page]:has([data-bot-line])")].find((a) => a.textContent.includes(title));
      const box = row?.getBoundingClientRect();
      return Boolean(box) && row.contains(document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2));
    }, title, { timeout: 15_000 });
    await seen();
    await page.waitForTimeout(900); // and no later list moves it away
    await seen();
  };
  if (wide) {
    await page.goto(`${base}/agents`, { waitUntil: "domcontentloaded" });
    await side.locator("a:has([data-bot-line])").nth(7).waitFor({ state: "attached", timeout: 30_000 });
    await main.locator("[data-testid=agents-directory]").waitFor({ state: "visible", timeout: 30_000 });
    await page.waitForTimeout(600);
    assert.equal(await side.locator(`[data-sidebar-agents] a[href*="${chat("Release bot")}"]`).count(), 0, "bot.home omitted from sidebar Agents block");
    assert.equal(await main.locator(`[data-agent-directory-row*="${chat("Release bot")}"]`).count(), 0, "bot.home omitted from /agents directory");
    assert.equal(await side.locator("[data-sidebar-agents]").innerText().then((t) => t.includes("Attic PC")), false, "empty Attic PC group omitted");
    await shot("bots-agents-shown");

    // Hide Bots sources -> bot.home sessions stay reachable in Agents and on /agents with the Bot mark.
    await mock({ sources: "off" });
    await side.locator(`[data-sidebar-agents] a[href*="${chat("Release bot")}"] [data-bot-mark]`).waitFor({ state: "visible", timeout: 15_000 });
    await main.locator(`[data-agent-directory-row*="${chat("Release bot")}"] [data-bot-mark]`).waitFor({ state: "visible", timeout: 15_000 });
    await page.waitForTimeout(400);
    await shot("bots-agents-hidden");
    await mock({ sources: "on" });
    await side.locator("a:has([data-bot-line])").nth(7).waitFor({ state: "attached", timeout: 15_000 });
    await page.waitForFunction((sid) => document.querySelectorAll(`[data-sidebar-agents] a[href*="${sid}"]`).length === 0, chat("Release bot"), { timeout: 15_000 });

    await page.goto(`${base}/a`, { waitUntil: "domcontentloaded" });
    await side.locator("a:has([data-bot-line])").nth(7).waitFor({ state: "attached", timeout: 30_000 });
    await main.getByRole("link", { name: /Docs helper/ }).click();
    await inChat("Docs helper");
    await botInView("Docs helper");
    assert.equal(await side.locator("a[aria-current=page]").count(), 1, "opened bot Home Chat is lit in one place");
  }

  // an older link to a bot is its chat now, with no step of its own in the history
  await page.goto(`${base}/inbox`, { waitUntil: "domcontentloaded" });
  await page.goto(`${base}/a/${encodeURIComponent(id("Research bot"))}`, { waitUntil: "domcontentloaded" });
  await inChat("Research bot");
  if (wide) await botInView("Research bot");
  await shot("bots-link");
  await page.goBack();
  await page.waitForFunction(() => location.pathname === "/inbox", null, { timeout: 15_000 });

  // the conversation page of a bot whose chat no list has
  await page.goto(`${base}/a/${encodeURIComponent(id("Inbox sorter"))}`, { waitUntil: "domcontentloaded" });
  await main.getByText("Sort the twelve new ones, please.").waitFor({ timeout: 30_000 });
  assert.match(await path(page), /^\/a\/bot_orca-/);
  const work = page.locator("[data-work-line]");
  assert.deepEqual(await work.allInnerTexts(), ["Work details · 5 steps"], "the turn's work is one closed line");
  assert.equal(await main.getByText("Group them by sender first").count(), 0, "thoughts are not in the open");
  await noJSON(page, "main");
  await shot("bots-conversation");
  await work.getByRole("button").first().click();
  await work.getByRole("button", { name: /shell/ }).click();
  await work.getByText("mail tag --all todo", { exact: true }).last().waitFor({ timeout: 10_000 });
  await page.waitForTimeout(500);
  await noJSON(page, "main");
  await shot("bots-conversation-open");
  await main.getByRole("button", { name: "Load earlier messages", exact: true }).click();
  await main.getByText("Anything urgent this morning?").waitFor({ timeout: 15_000 });
  assert.deepEqual(await work.evaluateAll((lines) => lines.map((l) => l.querySelector("button").getAttribute("aria-expanded"))), ["false", "true"], "earlier turns come closed, the opened one stays open");
  await page.locator("textarea").fill("Archive the rest");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await main.getByText("On it: Archive the rest", { exact: true }).waitFor({ timeout: 15_000 });
  await noJSON(page, "main");
  await done();
}

// ── an endpoint of a hub without `bot` ───────────────────────────────────────

const bot = { id: "bot_research:endpoint", source: "bot_research", sessionKey: "endpoint", accountId: "research", provider: "bot", title: "Research bot", kind: "bot", canSend: true, unreadCount: 0, rankTimeMs: 1 };
const textBlock = (text) => [{ type: "text", text }];

async function endpoint(fixture) {
  const { page, shot, done } = await open(fixture, "Agents → Bots → first assignment → reply → follow-up → reply");
  const sends = [];
  const replies = [];
  await page.route("**/api/v1/agents", (route) => route.fulfill({ json: { sources: [{ source: "bot_research", enabled: true, providers: [{ provider: "bot", available: true }], accounts: [{ accountId: "research", provider: "bot", displayName: "Research bot", sessionCount: 1 }] }] } }));
  const listBots = (route) => route.fulfill({ json: { sessions: [bot], total: 1, has_more: false, revision: "1", remove: [] } });
  await page.route("**/api/v1/agents/sessions", listBots);
  await page.route("**/api/v1/agents/sessions?*", listBots);
  await page.route("**/api/v1/agents/prefs", (route) => route.fulfill({ json: { pins: [], view: {}, sections: [], assign: {}, hidden: {} } }));
  await page.route("**/api/v1/agents/hidden", (route) => route.fulfill({ json: { sessions: [] } }));
  await page.route("**/api/v1/agents/outbox*", (route) => route.fulfill({ json: { outbox: [] } }));
  await page.route("**/api/v1/agents/sessions/**", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.pathname.endsWith("/messages")) {
      if (request.method() === "POST") {
        const input = request.postDataJSON();
        assert.equal(decodeURIComponent(url.pathname), "/api/v1/agents/sessions/bot_research:endpoint/messages");
        sends.push(input);
        replies.push(false);
        return route.fulfill({ json: { duplicate: false, outbox: { clientId: input.clientId, sessionId: bot.id, status: "sent" }, upstream: { accepted: true } } });
      }
      const messages = sends.flatMap((send, i) => {
        const rows = [{ externalId: `user-${i + 1}`, sessionKey: "endpoint", role: "user", createTimeMs: Date.now(), position: i * 2 + 1, blocks: textBlock(send.text) }];
        if (replies[i]) rows.push({ externalId: `assistant-${i + 1}`, sessionKey: "endpoint", role: "assistant", createTimeMs: Date.now() + 1, position: i * 2 + 2, blocks: textBlock(i === 0 ? "First bot reply" : "Follow-up bot reply") });
        return rows;
      });
      return route.fulfill({ json: { session: bot, messages, hasMore: false } });
    }
    if (url.pathname.endsWith("/read")) return route.fulfill({ json: { ok: true } });
    return route.fulfill({ json: { session: bot } });
  });

  await page.goto(`${base}/agents?token=mock`, { waitUntil: "domcontentloaded", timeout: 30_000 });
  const botsButton = page.locator("header").getByRole("button", { name: "Bots", exact: true });
  await botsButton.waitFor({ state: "visible", timeout: 30_000 });
  assert.equal(await botsButton.count(), 1, "Agents has one direct Bots destination");
  await page.getByRole("main").getByText("Loading…", { exact: true }).waitFor({ state: "hidden", timeout: 15_000 });
  await shot("agents-bots-navigation");
  await botsButton.click();
  await page.waitForFunction(() => location.pathname === "/a", null, { timeout: 15_000 });
  await page.getByRole("main").getByRole("link", { name: "Research bot", exact: true }).click();
  await page.waitForFunction(() => location.pathname.startsWith("/a/bot_research"), null, { timeout: 15_000 });
  const composer = page.locator("textarea");
  await composer.waitFor({ state: "visible", timeout: 15_000 });
  await composer.fill("First assignment");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await page.getByText("First assignment", { exact: true }).last().waitFor({ timeout: 15_000 });
  assert.equal(await page.getByText("First bot reply", { exact: true }).count(), 0, "accepted send is not bot completion");
  replies[0] = true;
  await page.evaluate(async (id) => {
    const agents = await import("/src/lib/agents.ts");
    agents.agentsChanged([id]);
  }, bot.id);
  await page.getByText("First bot reply", { exact: true }).waitFor({ timeout: 15_000 });
  assert.equal(await page.getByText("First bot reply", { exact: true }).count(), 1);

  await composer.fill("Follow-up assignment");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await page.getByText("Follow-up assignment", { exact: true }).last().waitFor({ timeout: 15_000 });
  assert.equal(await page.getByText("Follow-up bot reply", { exact: true }).count(), 0);
  replies[1] = true;
  await page.evaluate(async (id) => {
    const agents = await import("/src/lib/agents.ts");
    agents.agentsChanged([id]);
  }, bot.id);
  await page.getByText("Follow-up bot reply", { exact: true }).waitFor({ timeout: 15_000 });
  assert.equal(await page.getByText("First bot reply", { exact: true }).count(), 1);
  assert.equal(await page.getByText("Follow-up bot reply", { exact: true }).count(), 1);
  assert.deepEqual(sends.map((send) => send.text), ["First assignment", "Follow-up assignment"]);
  assert.notEqual(sends[0].clientId, sends[1].clientId);
  assert.equal(await page.locator("body").textContent().then((text) => text.includes("claude_registered_b")), false, "structured-session identity stays private");
  await shot("agents-bots");
  await done();
}

try {
  for (const fixture of FIXTURES) await bots(fixture);
  for (const fixture of FIXTURES) await endpoint(fixture);
  console.log("PASS agents-bots browser verification (synthetic data; wide/narrow and light/dark)");
} catch (error) {
  console.error("FAIL agents-bots browser verification:", error);
  if (activePage) {
    console.error("Active URL:", activePage.url());
    console.error("Page text:", (await activePage.locator("body").textContent().catch(() => "unavailable"))?.slice(0, 4000));
    await activePage.screenshot({ path: join(shots, "agents-bots-failure.png"), animations: "disabled" }).catch(() => {});
  }
  process.exitCode = 1;
} finally {
  clearTimeout(watchdog);
  await browser.close();
}
