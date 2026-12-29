// A hand-off card that arrives after its row (#46869): in the main conversation, the hand-off runs come from a chunk of
// their own (views/assistant/Handoff.tsx HandoffFeedRun), drawn as an empty placeholder until it is in. The run holds
// that chunk back, then lets it in, and checks that a reader at the end is still at the end and one who scrolled up is
// left where they read, in the plain transcript and in the virtualized one a long conversation uses.
//
// The card chunks are held by their URLs, as a build or Vite's dev server serves them; a run that held none fails.
// Start the mock with MOCK_TASKS=1 (hand-off cards in the main conversation; add MOCK_LONG_ASSISTANT=1 for a long one,
// which is virtualized) and the built web app pointing at it (`vite build`, then `vite preview` with PERSONA_HUB_URL);
// Vite's dev server works too, its module URLs are held as well.
// node web/e2e/late-card.mjs <loopback web URL> <artifact directory> [--long] [Chromium executable]
// `--long`: the mock runs with MOCK_LONG_ASSISTANT=1; the window is 2,400 px tall so the cards' rows are mounted.
import { mkdirSync } from "node:fs";
import { chromium } from "playwright";

const args = process.argv.slice(2);
const long = args.includes("--long");
const [base, shots, executable] = args.filter((a) => a !== "--long");
if (!base || !shots || !/^https?:\/\/(127\.0\.0\.1|localhost)(:\d+)?\/?$/.test(base)) {
  console.error("usage: node web/e2e/late-card.mjs <loopback web URL> <artifact directory> [--long] [Chromium executable]");
  process.exit(2);
}
mkdirSync(shots, { recursive: true });
const watchdog = setTimeout(() => {
  console.error("RESULT: late-card timed out (240s)");
  process.exit(124);
}, 240_000);
const root = base.replace(/\/$/, "");
// The card chunks as a build names them (/assets/HandoffGroup-<hash>.js) and as Vite's dev server serves their modules
// (/src/views/assistant/HandoffGroup.tsx, with or without a query); the run fails unless it held at least one.
const CARD_CHUNKS = /\/(?:assets\/(?:HandoffGroup|InboxForwardGroup|HandoffTaskCard)-[A-Za-z0-9_-]{8}\.js|src\/views\/assistant\/(?:HandoffGroup|InboxForwardGroup|HandoffTaskCard)\.tsx)(?:\?.*)?$/;
const failures = [];
const check = (name, ok, detail) => {
  console.log(`${ok ? "PASS" : "FAIL"}: ${name} (${detail})`);
  if (!ok) failures.push(name);
};

const browser = await chromium.launch(executable ? { executablePath: executable } : { channel: "chrome" });
async function run(how) {
  const context = await browser.newContext({ viewport: { width: 1440, height: long ? 2400 : 900 }, serviceWorkers: "block" });
  await context.addInitScript(() => localStorage.setItem("persona.language", "en"));
  let release;
  const held = new Promise((r) => (release = r));
  let holding = 0;
  await context.route(CARD_CHUNKS, async (route) => {
    holding++;
    await held;
    await route.continue();
  });
  const page = await context.newPage();
  const view = () => page.evaluate(() => {
    const s = document.querySelector("[data-chat-scroll]");
    return { top: Math.round(s.scrollTop), height: s.scrollHeight, gap: Math.round(s.scrollHeight - s.scrollTop - s.clientHeight), virtual: document.querySelectorAll("[data-virtual-row]").length };
  });
  // the conversation's layout has settled: its height has stayed the same for 600 ms
  const settled = () => page.waitForFunction(() => new Promise((done) => {
    const s = document.querySelector("[data-chat-scroll]");
    let last = -1, since = performance.now();
    const frame = (now) => {
      if (s.scrollHeight !== last) { last = s.scrollHeight; since = now; }
      if (now - since >= 600) done(true);
      else requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
  }), null, { timeout: 30_000 });
  try {
    await page.goto(`${root}/?token=mock`);
    await page.waitForSelector("[data-chat-scroll]", { timeout: 30_000 });
    await page.waitForFunction(() => document.querySelectorAll("[data-chat-scroll] [data-row-loading]").length > 0, null, { timeout: 30_000 });
    await settled();
    if (how === "up") {
      await page.mouse.move(900, 400);
      await page.mouse.wheel(0, -300);
      await page.waitForFunction(() => { const s = document.querySelector("[data-chat-scroll]"); return s.scrollHeight - s.scrollTop - s.clientHeight >= 250; }, null, { timeout: 10_000 });
      await settled();
    }
    const before = await view();
    // without a held request the cards came in with the rest, and nothing below tests a late card
    check(`${long ? "long" : "short"} conversation: a card chunk was held back`, holding > 0, `${holding} request(s) held`);
    if (!holding) return;
    if (how === "end") check(`${long ? "long" : "short"} conversation: the reader is at the end while the cards are on their way`, before.gap <= 2, `gap ${before.gap}`);
    release();
    await page.waitForFunction(() => document.querySelectorAll("[data-chat-scroll] [data-row-loading]").length === 0, null, { timeout: 20_000 });
    await settled();
    const after = await view();
    const where = `${long ? "virtualized" : "plain"}, ${after.virtual} virtual rows, content ${before.height} -> ${after.height} px`;
    if (how === "end") check(`${long ? "long" : "short"} conversation: a reader at the end is still at the end once the cards are in`, after.gap <= 2, `gap ${before.gap} -> ${after.gap}; ${where}`);
    else check(`${long ? "long" : "short"} conversation: a reader who scrolled up is left where they read`, Math.abs(after.top - before.top) <= 2, `top ${before.top} -> ${after.top}; ${where}`);
    if (long) check("the long conversation is virtualized", after.virtual > 0, `${after.virtual} virtual rows`);
    await page.screenshot({ path: `${shots}/late-card-${long ? "long" : "short"}-${how}.png` });
  } finally {
    release();
    await context.close();
  }
}
try {
  await run("end");
  await run("up");
} catch (e) {
  check("the run reached its end", false, String(e).slice(0, 300));
} finally {
  await browser.close();
  clearTimeout(watchdog);
  console.log(`RESULT: late-card ${failures.length ? `FAIL (${failures.join("; ")})` : "OK"}`);
  process.exit(failures.length ? 1 : 0);
}
