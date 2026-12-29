// Actual-app check: a question card whose supporting text is longer than its fold and whose options are taller than the
// room left for the card (web/src/views/chat/Interactions.tsx, QuestionBodyPreview).
// Usage: node web/e2e/ask-card-long-text.mjs <web-origin> <artifactDir> [--chromium <executable>]
// Every hub request and the socket are answered in the browser with invented data; nothing reaches a hub.
// Checks, wide and at phone width, light and dark: Show full text is right under the fading line; opening leaves the text
// where it is and lets it be read to its last line; closing leaves the button where it is; the last option still answers.
import assert from "node:assert/strict";
import { mkdir, writeFile } from "node:fs/promises";
import { resolve } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const chromiumAt = args.includes("--chromium") ? args.splice(args.indexOf("--chromium"), 2)[1] : undefined;
const [address, artifacts, ...extra] = args;
assert.ok(address && artifacts && !extra.length, "Supply the web origin and artifact directory");
const base = new URL(address);
assert.ok(["127.0.0.1", "localhost", "[::1]"].includes(base.hostname), "Use a loopback web server");
const output = resolve(artifacts);
await mkdir(output, { recursive: true });

const AT = "2026-01-01T10:00:00Z";
const MAIN = "example-main";
const MACHINE = { id: "example", name: "Computer A", online: true, os: "linux" };
const SESSION = { machine_id: MACHINE.id, session_id: MAIN, title: "Persona", state: "needs_you", status: "needs_you", cwd: "/example", updated_at: AT, started_by_persona: true, assistant: true, capabilities: { send: true, interrupt: true, approve: true } };
const NOTES = Array.from({ length: 24 }, (_, i) => `**Note ${i + 1}.** Each day asks something else of the volunteers, the school and the neighbors.`);
const ASK = {
  id: "example-ask", machine_id: MACHINE.id, session_id: MAIN, kind: "question", agent: "claude", tool_name: "ask_user", created_at: AT,
  questions: [{
    question: "Which day should the garden club's open day be?",
    header: "Open day",
    body: [...NOTES, "This is the last line of the supporting text."].join("\n\n"),
    body_format: "markdown",
    options: Array.from({ length: 8 }, (_, i) => ({ label: `Day ${i + 1}`, description: "What this day needs before the invitations go out." })),
  }],
};

const result = { status: "running", runs: [] };
const browser = await chromium.launch(chromiumAt ? { executablePath: chromiumAt, args: ["--no-sandbox"] } : { channel: "chrome" });
const deadline = setTimeout(() => { result.status = "timeout"; void browser.close(); }, 90_000);

async function check(width, height, theme) {
  const name = `${width}x${height}-${theme}`;
  const touch = width < 500;
  const context = await browser.newContext({ viewport: { width, height }, locale: "en-US", colorScheme: theme, reducedMotion: "reduce", isMobile: touch, hasTouch: touch });
  await context.addInitScript(`localStorage.setItem('persona.token','example');localStorage.setItem('persona.language','en');localStorage.setItem('persona.theme','${theme}');`);
  await context.route(/^https?:\/\/(?!127\.0\.0\.1|localhost|\[::1\])/, (route) => route.abort());
  const answers = [];
  await context.route("**/api/v1/**", (route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/v1", "");
    if (route.request().method() !== "GET") {
      if (path === `/interactions/${ASK.id}/resolve`) answers.push(route.request().postDataJSON());
      return route.fulfill({ status: 200, contentType: "application/json", body: "{}" });
    }
    const data = path === "/machines" ? { machines: [MACHINE] }
      : path === "/sessions" ? { sessions: [SESSION] }
      : path === "/interactions" ? { interactions: [ASK] }
      : path === "/assistant" ? { machine_id: MACHINE.id, main: MAIN, conversations: [SESSION], tasks: [], memory: [] }
      : path.endsWith("/feed") ? { items: [], plans: {}, task_cards: [] }
      : path === "/todos" ? { todos: [] }
      : path.endsWith("/items") ? { items: [], has_more: false }
      : /^\/sessions\/[^/]+\/[^/]+$/.test(path) ? { session: SESSION }
      : {};
    return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(data) });
  });
  await context.routeWebSocket("**/api/v1/ws**", (ws) => {
    ws.send(JSON.stringify({ type: "hello", server_version: "example", hub_name: "Example hub", features: [] }));
    ws.onMessage((m) => { if (String(m).includes("app_ping")) ws.send(JSON.stringify({ type: "pong" })); });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  await page.goto(new URL("/", base).href);
  const card = page.locator(`[data-card="${ASK.id}"]`);
  const well = card.locator("[data-question-body]");
  const button = well.locator("button");
  await button.waitFor({ timeout: 30_000 });
  // the fold's motion (1 ms here) and the card's own late measurements
  const settle = () => page.evaluate(() => new Promise((r) => setTimeout(() => requestAnimationFrame(r), 300)));
  await settle();
  const fold = () => well.evaluate((el) => {
    const box = el.querySelector(".question-body-preview");
    const toggle = el.querySelector("button");
    const seen = (node) => {
      const r = node.getBoundingClientRect();
      const top = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return Boolean(top && (top === node || node.contains(top)));
    };
    const [text, control] = [box.getBoundingClientRect(), toggle.getBoundingClientRect()];
    return { text: text.top, end: text.bottom, button: control.top, buttonSeen: seen(toggle), lastSeen: seen([...box.querySelectorAll("p")].at(-1)) };
  });
  /** Scrolls the card so that the button is `offset` px under the top of the box it scrolls in. */
  const scrollTo = async (offset) => {
    await button.evaluate((el, y) => {
      const box = el.closest("[data-scroll-box]");
      box.scrollTop += el.getBoundingClientRect().top - box.getBoundingClientRect().top - y;
    }, offset);
    await settle();
  };
  // pressed in the page: Playwright's own click scrolls the button into view first
  const press = async () => { await button.evaluate((el) => el.click()); await settle(); };

  const first = await fold();
  await page.screenshot({ path: `${output}/${name}-folded.png` });
  await scrollTo(4);
  const before = await fold();
  await press();
  const opened = await fold();
  await scrollTo(100);
  const end = await fold();
  await page.screenshot({ path: `${output}/${name}-end.png` });
  await press();
  const closed = await fold();
  await card.locator("button[aria-pressed]").last().click();
  await settle();
  const run = { name, first, before, opened, end, closed, answers, errors };
  result.runs.push(run);
  console.log(JSON.stringify(run));
  await context.close();
  const near = (a, b) => Math.abs(a - b) <= 2;
  assert.ok(first.buttonSeen && first.button >= first.end && first.button - first.end < 16, `${name}: Show full text is not right under the fading line`);
  assert.ok(near(opened.text, before.text), `${name}: opening moved the text`);
  assert.ok(end.lastSeen, `${name}: the last line cannot be read`);
  assert.ok(closed.buttonSeen && near(closed.button, end.button), `${name}: closing moved the button`);
  assert.deepEqual(answers, [{ answers: { [ASK.questions[0].question]: "Day 8" } }], `${name}: the last option does not answer`);
  assert.deepEqual(errors, [], `${name}: page errors`);
}

try {
  await check(1280, 800, "light");
  await Promise.all([check(1280, 800, "dark"), check(390, 844, "light"), check(390, 844, "dark")]);
  result.status = "pass";
} catch (error) {
  result.status = result.status === "timeout" ? "timeout" : "fail";
  result.error = String(error);
} finally {
  clearTimeout(deadline);
  await writeFile(`${output}/results.json`, JSON.stringify(result, null, 2));
  await browser.close().catch(() => {});
  console.log(`${result.status.toUpperCase()} ask card long text check${result.error ? `: ${result.error.split("\n")[0]}` : ""}`);
  process.exit(result.status === "pass" ? 0 : 1);
}
