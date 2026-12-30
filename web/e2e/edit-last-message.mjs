// Run the real web client against a disposable loopback mock hub started with MOCK_REWIND=safeguards.
// No shared browser profile, CDP connection or production hub is used. All waits and requests are bounded.
// Edit last message (#2945), Up in an empty composer (#4503) and Esc Esc open the in-place bubble editor (#18238);
// Esc or Cancel closes it with nothing asked of the hub; sending runs one conversation-only rewind right before the
// edited message. Send history is seeded under the active credential-scoped key (PR #49904) alongside a decoy legacy
// unscoped key to verify Ctrl+R search and composer recall read only the scoped partition.
import assert from "node:assert/strict";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name, fallback) => (args.includes(name) ? args[args.indexOf(name) + 1] : fallback);
const base = args[0];
const hub = flag("--hub");
const out = flag("--out");
const channel = flag("--channel", "chrome");
if (!base || !hub || !out) throw new Error("usage: edit-last-message.mjs <web URL> --hub <mock hub URL> --out <directory> [--channel msedge]");
for (const url of [base, hub]) assert.equal(new URL(url).hostname, "127.0.0.1", "only a loopback mock is allowed");
mkdirSync(out, { recursive: true });
const mid = "macbook";
const sid = "a1f3c2d4-0000-4000-8000-000000000006";
const path = `/api/v1/sessions/${mid}/${sid}`;
const baseUrl = new URL(base);
const hubOrigin = baseUrl.origin + baseUrl.pathname.replace(/\/+$/, "");
const token = "mock";
// 64-bit FNV-1a fingerprint matching web/src/lib/feed-cache.ts and web/src/lib/send-history.ts
const fingerprint = (value) => {
  let hash = 0xcbf29ce484222325n;
  for (const byte of new TextEncoder().encode(value)) hash = BigInt.asUintN(64, (hash ^ BigInt(byte)) * 0x100000001b3n);
  return hash.toString(16).padStart(16, "0");
};
const scopedHistoryKey = `persona.sent.v2:${fingerprint(JSON.stringify([hubOrigin, token, "", ""]))}:${mid}/${sid}`;
const legacyHistoryKey = `persona.sent.${mid}/${sid}`;
const request = async (url) => (await fetch(url, { signal: AbortSignal.timeout(5000) })).json();
const rewindCount = async () => (await request(`${hub}/mock/rewinds`)).rewinds.length;
const browser = await chromium.launch({ channel, headless: true });
const results = [];
const timer = setTimeout(() => { void browser.close(); }, 180000);
try {
  // light: the mock's own safeguards fixture, Up commits; dark, at the Large text size: the prompt left after that, the
  // card's button commits
  for (const [theme, action, textSize] of [["light", "up", "standard"], ["dark", "button", "large"]]) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, colorScheme: theme });
    const page = await context.newPage();
    page.setDefaultTimeout(12000);
    const errors = [];
    const httpErrors = [];
    const writes = [];
    const isOptionalMock404 = (url) => {
      try {
        const pathname = new URL(url).pathname;
        return pathname.startsWith("/api/v1/") && !pathname.startsWith(path);
      } catch {
        return false;
      }
    };
    page.on("pageerror", (e) => errors.push(e.message));
    page.on("console", (m) => {
      if (m.type() !== "error") return;
      if (/^Failed to load resource: the server responded with a status of 404 /.test(m.text()) && isOptionalMock404(m.location().url)) return;
      errors.push(m.text());
    });
    page.on("response", (r) => {
      if (r.status() >= 500 || (r.status() >= 400 && !(r.status() === 404 && isOptionalMock404(r.url())))) {
        httpErrors.push(`${r.status()} ${r.request().method()} ${new URL(r.url()).pathname}`);
      }
    });
    // what changes the conversation: a rewind, a message, an interrupt (opening the chat may post other things, like read marks)
    page.on("request", (r) => { if (r.method() === "POST" && r.url().includes(path) && /\/(rewind|messages|interrupt)$/.test(r.url())) writes.push({ url: r.url(), body: r.postDataJSON() }); });
    await context.route("**/*", async (route) => {
      const url = new URL(route.request().url());
      if (![new URL(base).origin, new URL(hub).origin].includes(url.origin)) return route.abort();
      return route.continue();
    });
    // Seed both the active credential-scoped send-history key (PR #49904) and a decoy legacy unscoped key
    // to confirm Ctrl+R search and composer recall read only the active scoped partition (fail-closed on legacy keys).
    await page.addInitScript(({ theme, scopedHistoryKey, legacyHistoryKey, textSize, token }) => {
      localStorage.setItem("persona.token", token);
      localStorage.setItem("persona.language", "en");
      localStorage.setItem("persona.theme", theme);
      localStorage.setItem("persona.text-size", textSize);
      localStorage.setItem(scopedHistoryKey, JSON.stringify([{ text: "An older message", at: 1 }, { text: "Revise this paragraph", at: 2 }]));
      localStorage.setItem(legacyHistoryKey, JSON.stringify([{ text: "Legacy unscoped message", at: 3 }]));
    }, { theme, scopedHistoryKey, legacyHistoryKey, textSize, token });
    // The second run edits the last remaining mock input; add the same API error to its HTTP transcript, leaving prompt
    // ids/counts intact for the mock's actual rewind handler.
    if (action === "button") await page.route(`**${path}/items*`, async (route) => {
      const response = await route.fetch();
      const data = await response.json();
      if (Array.isArray(data.items) && data.items.length) {
        const last = data.items.at(-1);
        if (last.role === "assistant") last.text = "API Error: Opus 5.5's safeguards flagged this message. Details: [frontier_llm]";
      }
      await route.fulfill({ response, json: data });
    });
    await page.goto(`${base}/?token=${token}`);
    await page.locator("main textarea[data-composer-input]").waitFor();
    await page.evaluate((sid) => {
      history.pushState(null, "", `/s/macbook/${sid}`);
      dispatchEvent(new PopStateEvent("popstate"));
    }, sid);
    const input = page.locator("main textarea[data-composer-input]");
    const editCard = page.locator('[data-in-place-edit="editing"]');
    const editAny = page.locator("[data-in-place-edit]");
    const editInput = editCard.locator("[data-in-place-edit-input]");
    const edit = page.getByRole("button", { name: "Edit last message", exact: true });
    const cancel = editCard.getByRole("button", { name: "Cancel", exact: true });
    const sendEdit = editCard.getByRole("button", { name: "Send", exact: true });
    // a screenshot once the bar's fade-in and the quote's pop-in have finished
    const shot = async (name) => {
      await page.evaluate(() => Promise.all(document.getAnimations().filter((a) => a.effect?.getTiming().iterations !== Infinity).map((a) => a.finished)));
      await page.screenshot({ path: join(out, `${theme}-${name}.png`) });
    };
    await edit.waitFor();
    await shot("error");
    assert.equal(await page.getByRole("button", { name: "Retry", exact: true }).count(), 0);
    const before = await rewindCount();
    const untouched = async (what, value = "") => {
      assert.equal(await editAny.count(), 0, `${what}: no in-place editor`);
      assert.equal(await input.inputValue(), value, `${what}: the box keeps ${JSON.stringify(value)}`);
      assert.equal(await rewindCount(), before, `${what}: no rewind`);
      assert.equal(writes.length, 0, `${what}: no rewind, message or interrupt posted`);
    };
    const checks = [];
    const expectEditing = async (entry) => {
      await editCard.waitFor();
      assert.equal(await editInput.inputValue(), "Revise this paragraph");
      assert.equal(await input.inputValue(), "", `${entry}: the composer stays empty`);
      assert.equal(await rewindCount(), before, `${entry}: starting an edit rewinds nothing`);
      assert.equal(writes.length, 0, `${entry}: starting an edit posts nothing`);
      checks.push(`${entry} starts the in-place edit`);
    };

    if (action === "up") {
      // -- what must not start an edit --
      await input.fill("Keep this draft");
      await input.press("ArrowUp");
      await untouched("Up over a typed draft", "Keep this draft");
      await input.fill("line one\nline two");
      await input.press("End");
      await input.press("ArrowUp");
      await untouched("Up with the caret on the second line", "line one\nline two");
      assert.equal(await input.evaluate((el) => el.value.slice(0, el.selectionStart).includes("\n")), false, "Up moved the caret to the first line");
      await input.fill("");
      for (const mod of ["Shift", "Alt", "Control", "Meta"]) {
        await input.press(`${mod}+ArrowUp`);
        await untouched(`${mod}+Up`);
      }
      // an input method choosing a candidate with Up (isComposing, keyCode 229)
      await input.evaluate((el) => {
        const e = new KeyboardEvent("keydown", { key: "ArrowUp", code: "ArrowUp", bubbles: true, cancelable: true, isComposing: true });
        Object.defineProperty(e, "keyCode", { value: 229 });
        el.dispatchEvent(e);
      });
      await untouched("Up while an input method composes");
      await input.press("Control+r");
      const search = page.getByRole("combobox", { name: "Search sent messages" });
      await search.waitFor();
      const searchOptions = page.getByRole("listbox", { name: "Sent messages" }).getByRole("option");
      assert.deepEqual(
        (await searchOptions.allTextContents()).map((text) => text.trim()),
        ["Revise this paragraph", "An older message"],
        "Ctrl+R search reads only the active credential-scoped send history",
      );
      await page.keyboard.press("ArrowUp");
      await untouched("Up in the Ctrl+R search");
      await page.keyboard.press("Escape");
      await search.waitFor({ state: "detached" });
      await input.fill("/");
      await input.press("ArrowUp");
      await untouched("Up in the / menu", "/");
      await input.press("Escape");
      await input.fill("");
      checks.push("typed draft, caret below the first line, modifiers, IME, Ctrl+R and / menu leave Up alone");

      // -- Up starts the in-place edit; while editing, composer Up/Down walks the scoped sent history --
      await input.press("ArrowUp");
      await expectEditing("Up");
      assert.ok((await editCard.textContent()).includes("Example quote"));
      await shot("editing");
      await input.click();
      await input.press("ArrowUp");
      assert.equal(await input.inputValue(), "Revise this paragraph");
      await input.press("ArrowUp");
      assert.equal(await input.inputValue(), "An older message");
      await input.press("ArrowDown");
      assert.equal(await input.inputValue(), "Revise this paragraph");
      await input.press("ArrowDown");
      assert.equal(await input.inputValue(), "");
      checks.push("Up starts the in-place edit while composer Up/Down walks the scoped sent history");

      // -- Esc cancels: nothing asked of the hub, Claude not interrupted --
      await editInput.fill("Changed my mind");
      await editInput.press("Escape");
      await editAny.waitFor({ state: "detached" });
      await untouched("Esc while editing");
      checks.push("Esc cancels with no rewind, no message and no interrupt");

      // -- Esc Esc starts the same edit; Cancel cancels it --
      await input.click();
      await input.press("Escape");
      await input.press("Escape");
      await expectEditing("Esc Esc");
      await cancel.click();
      await editAny.waitFor({ state: "detached" });
      await untouched("Cancel while editing");
      checks.push("Cancel cancels the same way");

      // -- the card's button starts the same edit --
      await edit.click();
      await expectEditing("Edit last message");
      await editInput.press("Escape");
      await editAny.waitFor({ state: "detached" });
      await untouched("Esc after the card's button");
      // a narrow window: the in-place editor fits without horizontal overflow
      await page.setViewportSize({ width: 390, height: 844 });
      await input.click();
      await input.press("ArrowUp");
      await expectEditing("Up (narrow)");
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
      await shot("editing-narrow");
      await editInput.press("Escape");
      await editAny.waitFor({ state: "detached" });
      await page.setViewportSize({ width: 1280, height: 900 });
      await input.click();
      await input.press("ArrowUp");
    } else {
      await input.press("ArrowUp");
      await editCard.waitFor();
      await shot("editing");
      await editInput.press("Escape");
      await editAny.waitFor({ state: "detached" });
      await untouched("Esc while editing");
      await edit.click();
    }

    // -- sending the edit: the rewind first, then the message --
    await editCard.waitFor();
    const original = await editInput.inputValue();
    assert.equal(await rewindCount(), before);
    const edited = `Revised paragraph (${theme})`;
    await editInput.fill(edited);
    if (action === "up") await editInput.press("Enter");
    else await sendEdit.click();
    await page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith(`${path}/messages`));
    const after = (await request(`${hub}/mock/rewinds`)).rewinds;
    assert.equal(after.length, before + 1);
    assert.equal(after.at(-1).restore, "conversation");
    assert.equal(after.at(-1).occurrence, 1);
    assert.equal(after.at(-1).prompts_after, 0);
    assert.ok(after.at(-1).prompt.endsWith(original), "the rewind is to before the message being edited");
    assert.deepEqual(writes.map((w) => w.url.slice(w.url.lastIndexOf("/") + 1)), ["rewind", "messages"], "the rewind goes before the message");
    const sent = writes.filter((w) => w.url.endsWith("/messages"));
    assert.ok(sent[0].body.text.endsWith(edited));
    if (action === "up") assert.equal(sent[0].body.text, `> Example quote\n\n${edited}`);
    await editAny.waitFor({ state: "detached" });
    await shot("sent");
    assert.equal(writes.filter((w) => w.url.endsWith("/interrupt")).length, 0);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
    assert.deepEqual(httpErrors, []);
    assert.deepEqual(errors, []);
    checks.push("sending runs one conversation-only rewind for that message, then one message with the edit");
    results.push({ theme, textSize, action, rewinds: after.length - before, explicitSends: sent.length, consoleErrors: errors.length, httpErrors: httpErrors.length, checks, pass: true });
    await context.close();
  }
  writeFileSync(join(out, "results.json"), JSON.stringify(results, null, 2) + "\n");
  console.log(`PASS edit-last-message: ${results.length} themes; ${results.reduce((n, r) => n + r.checks.length, 0)} checks; one rewind, sent with the edit, per run`);
} finally {
  clearTimeout(timer);
  await browser.close();
}
