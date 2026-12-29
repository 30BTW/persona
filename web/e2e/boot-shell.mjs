// npm run test:boot builds the production shell and exercises real service workers on loopback.
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { readFile } from "node:fs/promises";
import { join, extname } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { chromium } from "playwright-core";

const mime = { ".html": "text/html", ".css": "text/css", ".js": "text/javascript", ".png": "image/png",
  ".webmanifest": "application/manifest+json", ".woff2": "font/woff2" };
const empty = { machines: [], sessions: [], agents: [], groups: [], items: [], interactions: [], todos: [], workflows: [],
  extensions: [], conversations: [], providers: [], channels: [], personas: [], count: 0, total: 0 };
const responses = {
  "extensions/-/ui": { ui: ["home", "new"].map((id) => ({ extension: "space-conversations", id, title: "Spaces", placement: "nav_page" })) },
  "extensions/space-conversations/-/ui/new": { view: { title: "New space", sections: [
    { items: [{ type: "text", text: "Create a space here" }] },
  ] } },
  managers: { managers: [{ id: "assistant", name: "Persona", builtin: true, online: true }], default: "assistant" },
  assistant: { manager: "assistant", conversations: [] }, sessions: { sessions: [] }, machines: { machines: [] },
  interactions: { interactions: [] }, tasks: { tasks: [] }, extensions: { extensions: [] },
};
const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE });
const shots = process.env.SHOTS_DIR;

async function run(name, { path = "/", latency = 0, slow = false, warm = false, recovery, colorScheme = "light" } = {}) {
  const errors = [];
  const reports = [];
  const requests = [];
  let delay = warm ? 0 : latency;
  const stream = name === "stream";
  let slowRequest;
  let page;
  const server = createServer(async (req, res) => {
    const url = new URL(req.url, "http://localhost");
    const file = url.pathname;
    requests.push(file);
    if (file.endsWith("/web-boot-errors")) reports.push(file);
    if (slow && file === "/api/v1/assistant") {
      slowRequest = Date.now();
      await sleep(15_000);
    } else if (delay) await sleep(delay);
    if (file.startsWith("/api/")) {
      res.writeHead(200, { "Content-Type": "application/json" });
      return res.end(JSON.stringify(responses[file.slice(8)] ?? empty));
    }
    const asset = extname(file) ? file : "/index.html";
    try {
      const body = await readFile(new URL("../dist" + asset, import.meta.url));
      if (name === "weak" && file.startsWith("/assets/app-first-")) await sleep(4500);
      res.writeHead(200, { "Content-Type": mime[extname(asset)] ?? "application/octet-stream", "Cache-Control": "no-store" });
      if (stream && delay && file.startsWith("/assets/app-first-")) {
        // Keep one response open longer than the foreground stall threshold.
        for (let i = 0; i < 12; i++) {
          res.write(body.subarray(i * 4096, (i + 1) * 4096));
          await sleep(1000);
        }
        res.end(body.subarray(12 * 4096));
      } else res.end(body);
    } catch {
      res.writeHead(404).end();
    }
  });
  const context = await browser.newContext({ colorScheme, locale: "en-US", viewport: { width: 390, height: 780 } });
  try {
    await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
    const base = "http://127.0.0.1:" + server.address().port;
    await context.routeWebSocket(/\/api\/v1\/ws/, (socket) => {
      socket.onMessage((data) => {
        if (JSON.parse(String(data)).type !== "client_hello") return;
        const features = ["managers"];
        if (path === "/tracks/new") features.push("extensions", "extension_ui_slots");
        socket.send(JSON.stringify({ type: "hello", server_version: "fixture", features }));
      });
    });
    await context.addInitScript(() => {
      localStorage.setItem("persona.token", "fixture");
      performance.mark(navigator.serviceWorker.controller ? "controlled" : "cold");
      const observer = new MutationObserver(() => {
        if (document.querySelector(".boot-shell")) {
          performance.mark("static");
          observer.disconnect();
        }
      });
      observer.observe(document, { childList: true, subtree: true });
      window.addEventListener("persona-app-commit", () => performance.mark("app"));
    });
    page = await context.newPage();
    page.on("pageerror", (error) => errors.push(error.message));
    page.setDefaultTimeout(40_000);
    if (warm) {
      await page.goto(base, { waitUntil: "commit" });
      await page.waitForFunction(() => window.__personaAppMounted && navigator.serviceWorker.controller);
      const deadline = Date.now() + 40_000;
      while (!await page.evaluate(async () => !!(await caches.match("/")))) {
        assert.ok(Date.now() < deadline, "The worker did not keep a complete shell");
        await sleep(250);
      }
      const kept = await page.evaluate(() => Math.round(performance.now()));
      assert.ok(kept >= 15_000);
      console.log(name, "shell cached at", kept);
      if (stream) {
        const removed = await page.evaluate(async () => {
          const cache = await caches.open("persona-assets-v1");
          const key = (await cache.keys()).find((r) => r.url.includes("/assets/app-first-"));
          return key && cache.delete(key);
        });
        assert.equal(removed, true);
      }
      requests.length = 0;
      delay = latency;
    }
    let navigations = 0;
    page.on("framenavigated", (frame) => {
      if (frame === page.mainFrame()) navigations++;
    });
    await page.goto(base + path, { waitUntil: "commit" });
    const mark = (label) => page.evaluate((key) => performance.mark(key), label);
    if (recovery) {
      const button = page.locator('[data-boot-action="' + recovery + '"]');
      await button.click({ trial: true });
      await mark("interactive");
      if (shots) await page.screenshot({ path: join(shots, name + ".png") });
      await sleep(11_000);
      assert.equal(await page.locator("button:enabled").count(), 2);
      assert.equal(requests.filter((file) => file.startsWith("/assets/") || file.startsWith("/api/")).length, 0);
      const resources = await page.evaluate(() => performance.getEntriesByType("resource")
        .filter((r) => /\/(assets|api)\//.test(new URL(r.name).pathname)).length);
      assert.equal(resources, 0, "Recovery must also skip assets served by the worker");
      assert.equal(navigations, 1);
    } else {
      if (shots && latency && (!warm || stream)) {
        await page.locator(".boot-shell").waitFor();
        await page.screenshot({ path: join(shots, name + ".png") });
      }
      await page.waitForFunction(() => window.__personaAppMounted);
      if (slow) {
        assert.ok(slowRequest && Date.now() - slowRequest < 15_000);
        await page.waitForResponse((r) => new URL(r.url()).pathname === "/api/v1/assistant");
        await mark("api");
      }
      if (path === "/tracks/new") {
        await page.waitForURL("**/extension/space-conversations/new");
        await page.getByText("Create a space here").waitFor();
        await mark("space");
      }
      assert.equal(await page.locator("#persona-boot-fallback,[data-startup-fallback]").count(), 0);
    }
    const metrics = await page.evaluate(() => Object.fromEntries(
      ["mark", "paint"].flatMap((type) => performance.getEntriesByType(type).map((m) => [m.name, Math.round(m.startTime)])),
    ));
    assert.ok((warm ? "controlled" : "cold") in metrics);
    assert.ok("static" in metrics);
    if (recovery) {
      assert.ok(!("app" in metrics));
      await page.locator('[data-boot-action="' + recovery + '"]').click();
      await page.waitForURL((url) => !url.searchParams.has("safe_ui"), { waitUntil: "commit" });
    } else {
      assert.ok(metrics.app >= metrics["react-shell"]);
      if (stream) {
        assert.ok(metrics.app - metrics["react-shell"] > 10_000);
        const asset = requests.find((file) => file.startsWith("/assets/app-first-"));
        assert.ok(asset);
        const bytes = (await readFile(new URL("../dist" + asset, import.meta.url))).length;
        await page.waitForFunction(async ({ asset, bytes }) => {
          const cached = await caches.match(asset);
          return cached && (await cached.arrayBuffer()).byteLength === bytes;
        }, { asset, bytes }, { timeout: 8000, polling: 250 });
        metrics.cachedBytes = bytes;
      }
      if (name === "weak" || stream) {
        const end = await page.evaluate(() => performance.getEntriesByType("resource")
          .find((r) => r.name.includes("/assets/app-first-"))?.responseEnd);
        assert.ok(end > metrics["react-shell"], "The React shell must commit before app-first finishes");
        metrics.appFirst = Math.round(end);
      }
    }
    assert.deepEqual(reports, []);
    assert.deepEqual(errors, []);
    console.log(name, JSON.stringify(metrics), "reports", reports.length);
  } catch (error) {
    console.error(name, errors, reports, requests.slice(-12), await page?.locator("body").innerText({ timeout: 1000 }).catch(() => ""));
    throw error;
  } finally {
    await context.close();
    server.close();
    server.closeAllConnections();
  }
}

try {
  await run("cold");
  await run("warm", { warm: true });
  await run("slow-api", { slow: true });
  await run("new-space", { path: "/tracks/new" });
  await run("weak", { latency: 1500 });
  await run("weak-controlled", { latency: 1500, warm: true, colorScheme: "dark" });
  await run("stream", { latency: 1500, warm: true, colorScheme: "dark" });
  await run("recovery", { path: "/?safe_ui=1", latency: 1500, recovery: "reload" });
  await run("recovery-controlled", { path: "/?safe_ui=1", latency: 1500, recovery: "reset", warm: true, colorScheme: "dark" });
} finally {
  await browser.close();
}
