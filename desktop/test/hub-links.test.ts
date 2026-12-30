import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import test from "node:test";
import { AdminWindow, bindImagePreviewCleanup, ImagePreviewWindow, isHubAdmin, keepNavigation, openNewWindowLink } from "../src/hub-links.js";
import type { AdminWindowLike } from "../src/hub-links.js";
import { parseHubAddress } from "../src/urls.js";
import { seeded } from "./seeded.js";

const source = async (name: string) => (await readFile(join(import.meta.dirname, "..", "..", "src", name), "utf8")).replace(/\r\n/g, "\n");
const hub = parseHubAddress("https://hub.example");

/** A window as Electron's, recording what was asked of it. */
class FakeWindow implements AdminWindowLike {
  readonly loads: string[] = [];
  shows = 0;
  focuses = 0;
  destroyed = false;
  visible = false;
  url = "";
  fail: Error | undefined;
  #closed: (() => void) | undefined;
  readonly webContents = { getURL: () => this.url };
  isDestroyed() { return this.destroyed; }
  isVisible() { return this.visible; }
  show() { this.shows++; this.visible = true; }
  focus() { this.focuses++; }
  destroy() { this.destroyed = true; this.#closed?.(); }
  once(_event: "closed", listener: () => void) { this.#closed = listener; return this; }
  loadURL(url: string) {
    this.loads.push(url);
    if (this.fail) return Promise.reject(this.fail);
    this.url = url;
    return Promise.resolve();
  }
}

/** An Assistant window's links, as main.ts wires them: Hub Admin to its own window, the rest as before. */
function assistant() {
  const created: FakeWindow[] = [];
  const admin = new AdminWindow(() => { const w = new FakeWindow(); created.push(w); return w; });
  const here: string[] = [], browser: string[] = [];
  const targets = { admin: (url: string) => { admin.open(url); }, browser: (url: string) => { browser.push(url); } };
  return {
    created, admin, here, browser,
    open: (url: string) => openNewWindowLink(hub, url, { ...targets, here: page => { here.push(page); } }),
    navigate: (url: string) => keepNavigation(hub, url, targets),
  };
}

const settle = () => new Promise(done => setImmediate(done));

test("Hub Admin is the hub's own /admin pages, in any letter case, and nothing else", () => {
  for (const url of ["https://hub.example/admin", "https://hub.example/admin/", "https://hub.example/admin/machines?x=1", "https://hub.example/ADMIN/usage"]) {
    assert.equal(isHubAdmin(hub, url), true, url);
  }
  for (const url of ["https://hub.example/", "https://hub.example/administrator", "https://hub.example/api/v1/admin/state", "https://hub.example/settings?tab=admin", "https://other.example/admin", "http://hub.example/admin", "not a url"]) {
    assert.equal(isHubAdmin(hub, url), false, url);
  }
  const prefixed = parseHubAddress("https://hub.example/persona");
  assert.equal(isHubAdmin(prefixed, "https://hub.example/persona/admin/machines"), true);
  assert.equal(isHubAdmin(prefixed, "https://hub.example/admin"), false, "outside the prefix is not the hub");
});

test("a same-hub admin link opens a separate admin window and leaves the Assistant window's page alone", async () => {
  const a = assistant();
  a.open("https://hub.example/admin/machines");
  assert.equal(a.created.length, 1);
  assert.deepEqual(a.created[0]!.loads, ["https://hub.example/admin/machines"]);
  assert.deepEqual(a.here, [], "the Assistant window is not navigated");
  assert.deepEqual(a.browser, []);
  await settle();
  assert.equal(a.created[0]!.destroyed, false);
});

test("a second admin link focuses the open admin window, on the link's page when it is another one", () => {
  const a = assistant();
  a.open("https://hub.example/admin");
  const first = a.created[0]!;
  first.visible = true; // ready-to-show
  a.open("https://hub.example/admin");
  assert.equal(a.created.length, 1, "no second admin window");
  assert.deepEqual(first.loads, ["https://hub.example/admin"], "the same page is not reloaded");
  assert.equal(first.focuses, 1);
  a.open("https://hub.example/admin/usage");
  assert.equal(a.created.length, 1);
  assert.deepEqual(first.loads, ["https://hub.example/admin", "https://hub.example/admin/usage"]);
  assert.equal(first.focuses, 2);
  assert.deepEqual(a.here, []);
});

test("an admin window the person closed is opened again; closing the Assistant window closes it", () => {
  const a = assistant();
  a.open("https://hub.example/admin");
  a.created[0]!.destroy();
  assert.equal(a.admin.window, undefined);
  a.open("https://hub.example/admin");
  assert.equal(a.created.length, 2);
  a.admin.close();
  assert.equal(a.created[1]!.destroyed, true);
  assert.equal(a.admin.window, undefined);
});

test("an admin window whose first load failed is not left hidden, but a replaced load keeps it", async () => {
  const failing = new AdminWindow(() => Object.assign(new FakeWindow(), { fail: new Error("ERR_CONNECTION_REFUSED") }));
  const broken = failing.open("https://hub.example/admin");
  await settle();
  assert.equal(broken.destroyed, true);
  assert.equal(failing.window, undefined);
  const replaced = new AdminWindow(() => Object.assign(new FakeWindow(), { fail: Object.assign(new Error("ERR_ABORTED (-3)"), { code: "ERR_ABORTED" }) }));
  const kept = replaced.open("https://hub.example/admin");
  await settle();
  assert.equal(kept.destroyed, false);
  assert.equal(replaced.window, kept);
});

test("AdminWindow avoids reloading an in-flight URL, allows returning to the committed URL mid-navigation, and fences stale load failures", async () => {
  type Deferred = { url: string; resolve: () => void; reject: (error: Error) => void };
  class AsyncWindow implements AdminWindowLike {
    readonly loads: string[] = [];
    readonly pending: Deferred[] = [];
    shows = 0;
    focuses = 0;
    destroyed = false;
    visible = false;
    url = "";
    #closed: (() => void) | undefined;
    readonly webContents = { getURL: () => this.url };
    isDestroyed() { return this.destroyed; }
    isVisible() { return this.visible; }
    show() { this.shows++; }
    focus() { this.focuses++; }
    destroy() { this.destroyed = true; this.#closed?.(); }
    once(_event: "closed", listener: () => void) { this.#closed = listener; return this; }
    loadURL(url: string) {
      this.loads.push(url);
      return new Promise<void>((resolve, reject) => {
        this.pending.push({
          url,
          resolve: () => { this.url = url; resolve(); },
          reject,
        });
      });
    }
  }

  const created: AsyncWindow[] = [];
  const admin = new AdminWindow(() => { const w = new AsyncWindow(); created.push(w); return w; });

  // Rapid repeat open of the same URL while initial load has not committed must not reload.
  const win = admin.open("https://hub.example/admin");
  assert.equal(win.webContents.getURL(), "");
  admin.open("https://hub.example/admin");
  assert.deepEqual(win.loads, ["https://hub.example/admin"]);
  assert.equal(win.shows, 1);
  assert.equal(win.focuses, 1);

  // Superseding with another URL while hidden: stale non-aborted failure from first load must not destroy the window.
  admin.open("https://hub.example/admin/usage");
  assert.deepEqual(win.loads, ["https://hub.example/admin", "https://hub.example/admin/usage"]);
  win.pending[0]!.reject(new Error("ERR_CONNECTION_REFUSED"));
  await settle();
  assert.equal(win.destroyed, false, "a stale load failure must not destroy a window superseded by a newer open()");
  assert.equal(admin.window, win);

  // Commit the second load and mark visible.
  win.pending[1]!.resolve();
  win.visible = true;
  await settle();
  assert.equal(win.webContents.getURL(), "https://hub.example/admin/usage");

  // While navigating away to /machines (not yet committed), opening the still-committed /usage must cancel it and load /usage.
  admin.open("https://hub.example/admin/machines");
  assert.equal(win.webContents.getURL(), "https://hub.example/admin/usage");
  admin.open("https://hub.example/admin/usage");
  assert.deepEqual(win.loads, [
    "https://hub.example/admin",
    "https://hub.example/admin/usage",
    "https://hub.example/admin/machines",
    "https://hub.example/admin/usage",
  ]);
  win.pending[2]!.reject(Object.assign(new Error("ERR_ABORTED"), { code: "ERR_ABORTED" }));
  win.pending[3]!.resolve();
  await settle();

  // After a failed navigation on a visible window, retrying the same URL must issue loadURL again.
  admin.open("https://hub.example/admin/tokens");
  win.pending[4]!.reject(new Error("ERR_CONNECTION_RESET"));
  await settle();
  assert.equal(win.destroyed, false);
  admin.open("https://hub.example/admin/tokens");
  assert.equal(win.loads.at(-1), "https://hub.example/admin/tokens");
  assert.equal(win.loads.length, 6);
  win.pending[5]!.resolve();
  await settle();

  // If the latest load fails while a window is still hidden, it must be destroyed even if it was the second load.
  admin.close();
  const second = admin.open("https://hub.example/admin");
  admin.open("https://hub.example/admin/billing");
  second.pending[1]!.reject(new Error("ERR_CONNECTION_REFUSED"));
  await settle();
  assert.equal(second.destroyed, true, "the latest failed load on a still-hidden window must clean up the window");
  assert.equal(admin.window, undefined);
});

test("other same-hub links and off-hub links keep today's behaviour", () => {
  const a = assistant();
  a.open("https://hub.example/inbox");
  a.open("https://hub.example/settings?tab=admin");
  assert.deepEqual(a.here, ["https://hub.example/inbox", "https://hub.example/settings?tab=admin"], "a same-hub page loads in this window");
  a.open("https://example.com/elsewhere");
  a.open("https://hub.example.evil.test/admin");
  assert.deepEqual(a.browser, ["https://example.com/elsewhere", "https://hub.example.evil.test/admin"], "off-hub links go to the system browser");
  a.open("file:///etc/hosts");
  a.open("javascript:alert(1)");
  assert.equal(a.here.length, 2);
  assert.equal(a.browser.length, 2, "anything else opens nowhere");
  assert.equal(a.created.length, 0, "no admin window for any of them");
});

test("the Assistant window's own navigation to Hub Admin goes to the admin window; other navigation is unchanged", () => {
  const a = assistant();
  assert.equal(a.navigate("https://hub.example/admin/usage"), false, "the Assistant window keeps its page");
  assert.deepEqual(a.created[0]!.loads, ["https://hub.example/admin/usage"]);
  assert.equal(a.navigate("https://hub.example/inbox"), true);
  assert.equal(a.navigate("https://example.com/takeover"), false);
  assert.deepEqual(a.browser, ["https://example.com/takeover"]);
  assert.equal(a.created.length, 1);
});

test("in the admin window itself, admin links and navigation stay in it", () => {
  const here: string[] = [], browser: string[] = [];
  const targets = { browser: (url: string) => { browser.push(url); } };
  openNewWindowLink(hub, "https://hub.example/admin/machines", { ...targets, here: url => { here.push(url); } });
  assert.deepEqual(here, ["https://hub.example/admin/machines"]);
  assert.equal(keepNavigation(hub, "https://hub.example/admin/usage", targets), true);
  assert.equal(keepNavigation(hub, "https://example.com/", targets), false);
  assert.deepEqual(browser, ["https://example.com/"]);
  assert.equal(keepNavigation(undefined, "https://hub.example/admin", targets), false, "no hub: nothing is a hub page");
});

test("main.ts gives only the Assistant window an admin window, sharing its hub session without a preload", async () => {
  const main = await source("main.ts");
  const showMain = main.slice(main.indexOf("async function showMain"), main.indexOf("async function showSetup"));
  assert.match(showMain, /const admin = new AdminWindow\(\(\) => createAdminWindow\(owner\)\);/);
  assert.match(showMain, /secureHubWindow\(current, url => \{ admin\.open\(url\); \}, owner,/);
  assert.match(showMain, /current\.once\("closed", \(\) => \{[\s\S]*?admin\.close\(\);/, "the admin window closes with its Assistant window");
  const create = main.slice(main.indexOf("function createAdminWindow"), main.indexOf("function secureHubNavigation"));
  assert.ok(create.includes("secureHubWindow(admin, undefined, owner);"), "the admin window keeps the hub link rules, without an admin target of its own");
  assert.ok(create.includes("partition: hubPartition(owner)"), "the admin window uses the hub's session (sign-in, TLS pin)");
  assert.ok(!create.includes("preload"), "the admin page gets no desktop bridge");
  assert.ok(!create.includes("titleBarStyle"), "the admin window keeps the standard title bar");
  const secure = main.slice(main.indexOf("function secureHubWindow"), main.indexOf("/** Hub Admin's window"));
  assert.ok(secure.includes("openNewWindowLink(owner, url,"));
  assert.ok(secure.includes("secureHubNavigation(contents, owner, targets);"));
  const navigate = main.slice(main.indexOf("function secureHubNavigation"), main.indexOf("function createImagePreviewWindow"));
  for (const event of ["will-navigate", "will-redirect"]) {
    assert.ok(navigate.includes(`contents.on("${event}", (event, url) => {\n    if (!keepNavigation(owner, url, targets)) event.preventDefault();`));
  }
});

test("isHubAdmin matches percent-encoded and dot-normalized /admin paths consistent with Hub adminPath", () => {
  for (const url of [
    "https://hub.example/%61dmin",
    "https://hub.example/%61dmin/machines",
    "https://hub.example/%41DMIN/usage?tab=1",
    "https://hub.example/foo/%2e%2e/admin/tokens",
  ]) {
    assert.equal(isHubAdmin(hub, url), true, url);
  }
  const prefixed = parseHubAddress("https://hub.example/persona");
  assert.equal(isHubAdmin(prefixed, "https://hub.example/persona/%61dmin/machines"), true);
  assert.equal(isHubAdmin(prefixed, "https://hub.example/persona/foo/%2e%2e/admin"), true);
  assert.equal(isHubAdmin(prefixed, "https://hub.example/persona/admin%2f..%2finbox"), false);
  assert.equal(isHubAdmin(hub, "https://hub.example/%ZZadmin"), false);

  // Encoded /admin navigation in the Assistant window must route to AdminWindow rather than staying in-window.
  const a = assistant();
  assert.equal(a.navigate("https://hub.example/%61dmin/machines"), false);
  assert.equal(a.created.length, 1);
  assert.deepEqual(a.created[0]!.loads, ["https://hub.example/%61dmin/machines"]);
});

test("AdminWindow recovers from synchronous loadURL throws and destroyed webContents without leaking hidden windows", async () => {
  class ThrowingWindow implements AdminWindowLike {
    readonly loads: string[] = [];
    destroyed = false;
    webContentsDestroyed = false;
    visible = false;
    shows = 0;
    focuses = 0;
    throwOnLoad = false;
    url = "";
    #closed: (() => void) | undefined;
    readonly webContents = {
      isDestroyed: () => this.webContentsDestroyed,
      getURL: () => {
        if (this.destroyed || this.webContentsDestroyed) throw new TypeError("Object has been destroyed");
        return this.url;
      },
    };
    isDestroyed() { return this.destroyed; }
    isVisible() { return this.visible; }
    show() { if (this.destroyed) throw new TypeError("Object has been destroyed"); this.shows++; this.visible = true; }
    focus() { if (this.destroyed) throw new TypeError("Object has been destroyed"); this.focuses++; }
    destroy() { this.destroyed = true; this.webContentsDestroyed = true; this.#closed?.(); }
    once(_event: "closed", listener: () => void) { this.#closed = listener; return this; }
    loadURL(url: string) {
      this.loads.push(url);
      if (this.throwOnLoad) throw new TypeError("Object has been destroyed");
      this.url = url;
      return Promise.resolve();
    }
  }

  const created: ThrowingWindow[] = [];
  const admin = new AdminWindow(() => {
    const w = new ThrowingWindow();
    if (created.length === 0) w.throwOnLoad = true;
    created.push(w);
    return w;
  });

  // 1. Synchronous throw from loadURL on a hidden window must not escape open() and must destroy the broken window.
  const broken = admin.open("https://hub.example/admin");
  await settle();
  assert.equal(broken.destroyed, true);
  assert.equal(admin.window, undefined);

  // 2. If webContents is destroyed before window.isDestroyed() flips, open() replaces the dead window instead of throwing.
  const second = admin.open("https://hub.example/admin");
  await settle();
  second.visible = true;
  second.webContentsDestroyed = true;
  const third = admin.open("https://hub.example/admin/usage");
  await settle();
  assert.notEqual(third, second);
  assert.equal(second.destroyed, true);
  assert.equal(admin.window, third);
  assert.deepEqual(third.loads, ["https://hub.example/admin/usage"]);
});

test("AdminWindow 60-seed lifecycle interleaving preserves single live window and never throws on teardown races", async () => {
  type Deferred = { url: string; resolve: () => void; reject: (error: Error) => void };
  class SeededWindow implements AdminWindowLike {
    readonly loads: string[] = [];
    readonly pending: Deferred[] = [];
    destroyed = false;
    webContentsDestroyed = false;
    visible = false;
    throwNextLoad = false;
    url = "";
    #closed: (() => void) | undefined;
    readonly webContents = {
      isDestroyed: () => this.webContentsDestroyed,
      getURL: () => {
        if (this.destroyed || this.webContentsDestroyed) throw new TypeError("Object has been destroyed");
        return this.url;
      },
    };
    isDestroyed() { return this.destroyed; }
    isVisible() { return this.visible; }
    show() { if (this.destroyed) throw new TypeError("Object has been destroyed"); this.visible = true; }
    focus() { if (this.destroyed) throw new TypeError("Object has been destroyed"); }
    destroy() { if (!this.destroyed) { this.destroyed = true; this.webContentsDestroyed = true; this.#closed?.(); } }
    once(_event: "closed", listener: () => void) { this.#closed = listener; return this; }
    loadURL(url: string) {
      this.loads.push(url);
      if (this.throwNextLoad) {
        this.throwNextLoad = false;
        throw new TypeError("Object has been destroyed");
      }
      return new Promise<void>((resolve, reject) => {
        this.pending.push({ url, resolve: () => { this.url = url; resolve(); }, reject });
      });
    }
  }

  const urls = ["https://hub.example/admin", "https://hub.example/admin/usage", "https://hub.example/admin/machines"];
  for (let seed = 1; seed <= 60; seed++) {
    const next = seeded(seed);
    const created: SeededWindow[] = [];
    const admin = new AdminWindow(() => {
      const w = new SeededWindow();
      if (next(6) === 0) w.throwNextLoad = true;
      created.push(w);
      return w;
    });
    for (let step = 0; step < 25; step++) {
      const active = admin.window;
      switch (next(7)) {
        case 0:
        case 1:
          admin.open(urls[next(urls.length)]!);
          break;
        case 2:
          admin.close();
          break;
        case 3:
          if (active && active.pending.length > 0) {
            const d = active.pending.splice(next(active.pending.length), 1)[0]!;
            if (next(2) === 0) d.resolve();
            else d.reject(next(2) === 0 ? Object.assign(new Error("ERR_ABORTED"), { code: "ERR_ABORTED" }) : new Error("ERR_FAILED"));
          }
          break;
        case 4:
          if (active) active.webContentsDestroyed = true;
          break;
        case 5:
          if (active) active.destroy();
          break;
        case 6:
          if (active) active.throwNextLoad = true;
          break;
      }
      await settle();
      const live = created.filter(w => !w.destroyed);
      assert.ok(live.length <= 1, `seed ${seed} step ${step}: at most one live admin window`);
      if (live.length === 1) assert.equal(admin.window, live[0], `seed ${seed} step ${step}`);
    }
    admin.close();
    await settle();
    assert.equal(admin.window, undefined, `seed ${seed}: closed cleanly`);
    assert.equal(created.filter(w => !w.destroyed).length, 0, `seed ${seed}: no leaked windows`);
  }
});

const previewRoute = "file?target=%2Fapi%2Fv1%2Ffiles%2Fsample.png&name=sample.png";

function previewLinks(owner: ReturnType<typeof parseHubAddress> | undefined, enabled = true) {
  const preview: string[] = [], here: string[] = [], browser: string[] = [], admin: string[] = [];
  const targets = {
    ...(enabled ? { preview: (url: string) => { preview.push(url); } } : {}),
    here: (url: string) => { here.push(url); },
    browser: (url: string) => { browser.push(url); },
    admin: (url: string) => { admin.push(url); },
  };
  return { preview, here, browser, admin, open: (url: string) => openNewWindowLink(owner, url, targets) };
}

for (const base of ["https://hub.example/", "https://hub.example/persona/"]) {
  test(`an original image opens in a preview without navigating the chat at ${base}`, () => {
    const chat = previewLinks(parseHubAddress(base));
    const original = base + previewRoute;
    chat.open(original);
    assert.deepEqual({ preview: chat.preview, here: chat.here, browser: chat.browser, admin: chat.admin }, {
      preview: [original], here: [], browser: [], admin: [],
    });
  });
}

test("only the exact file route on the initiating Hub may open a preview", () => {
  const base = "https://hub.example/persona/";
  const chat = previewLinks(parseHubAddress(base));
  const local = ["inbox", "file/", "file/history", "files", "FILE", "%66ile"].map(path => base + path);
  const external = [
    "https://hub.example/" + previewRoute,
    "https://hub.example/persona-next/" + previewRoute,
    "https://other.example/persona/" + previewRoute,
    "https://hub.example:8443/persona/" + previewRoute,
    "http://hub.example/persona/" + previewRoute,
  ];
  for (const url of [...local, ...external, base + "admin/usage", "data:text/plain,image", "file:///sample.png", "about:blank", "https://sample@hub.example/persona/" + previewRoute]) chat.open(url);
  assert.deepEqual(chat.preview, []);
  assert.deepEqual(chat.here, local);
  assert.deepEqual(chat.browser, external);
  assert.deepEqual(chat.admin, [base + "admin/usage"]);
  const unpaired = previewLinks(undefined);
  unpaired.open(base + previewRoute);
  assert.deepEqual(unpaired.preview, []);
  assert.deepEqual(unpaired.browser, [base + previewRoute]);
  const auxiliary = previewLinks(parseHubAddress(base), false);
  auxiliary.open(base + previewRoute);
  assert.deepEqual(auxiliary.preview, []);
  assert.deepEqual(auxiliary.here, [base + previewRoute]);
});

class DeferredPreview extends FakeWindow {
  readonly pending: { resolve: () => void; reject: (error: Error) => void }[] = [];
  override readonly webContents = { getURL: () => this.url, isDestroyed: () => this.contentsDestroyed };
  contentsDestroyed = false;
  throwOnLoad = false;

  override loadURL(url: string): Promise<void> {
    this.loads.push(url);
    if (this.throwOnLoad) throw new Error("renderer gone");
    return new Promise<void>((resolve, reject) => {
      this.pending.push({ resolve: () => { this.url = url; resolve(); }, reject });
    });
  }
}

function previewWindows() {
  const windows: DeferredPreview[] = [];
  const preview = new ImagePreviewWindow(() => {
    const window = new DeferredPreview();
    windows.push(window);
    return window;
  });
  return { preview, windows };
}

const firstImage = `https://hub.example/${previewRoute}`;
const nextImage = `${firstImage}&other=1`;

test("preview stays hidden until the latest load succeeds, then focuses without reloading", async () => {
  const { preview, windows } = previewWindows();
  preview.open(firstImage);
  preview.open(firstImage);
  const window = windows[0]!;
  assert.deepEqual(window.loads, [firstImage]);
  assert.equal(window.visible, false);
  preview.open(nextImage);
  window.pending[0]!.resolve();
  await settle();
  assert.equal(window.visible, false, "superseded success cannot show the window");
  window.pending[1]!.resolve();
  await settle();
  assert.equal(windows.length, 1);
  assert.equal(window.visible, true);
  assert.equal(window.focuses, 1);
  preview.open(nextImage);
  assert.deepEqual(window.loads, [firstImage, nextImage]);
  assert.equal(window.focuses, 2);
  preview.close();
  assert.equal(window.destroyed, true);
});

test("the latest failed preview closes; stale failures leave a newer image alone", async () => {
  const { preview, windows } = previewWindows();
  preview.open(firstImage);
  const window = windows[0]!;
  preview.open(nextImage);
  window.pending[0]!.reject(new Error("superseded"));
  await settle();
  assert.equal(window.destroyed, false);
  window.pending[1]!.reject(Object.assign(new Error("aborted with no replacement"), { code: "ERR_ABORTED" }));
  await settle();
  assert.equal(window.destroyed, true, "no hidden window left on failure");
  preview.open(firstImage);
  const reopened = windows[1]!;
  reopened.pending[0]!.resolve();
  await settle();
  reopened.throwOnLoad = true;
  preview.open(nextImage);
  await settle();
  assert.equal(reopened.destroyed, true, "synchronous failures also close visible previews");
});

test("closing and reopening a preview cannot interfere with another view or a pending load", async () => {
  const left = previewWindows(), right = previewWindows();
  left.preview.open(firstImage);
  right.preview.open(nextImage);
  const closedByUser = left.windows[0]!;
  closedByUser.destroy();
  left.preview.open(firstImage);
  const reopened = left.windows[1]!;
  const independent = right.windows[0]!;
  closedByUser.pending[0]!.reject(new Error("closed"));
  await settle();
  assert.equal(reopened.destroyed, false);
  reopened.contentsDestroyed = true;
  left.preview.open(nextImage);
  const fresh = left.windows[2]!;
  assert.equal(reopened.destroyed, true);
  left.preview.close();
  reopened.pending[0]!.resolve();
  fresh.pending[0]!.resolve();
  independent.pending[0]!.resolve();
  await settle();
  assert.equal(fresh.destroyed, true);
  assert.equal(fresh.shows, 0);
  assert.equal(independent.visible, true);
  assert.equal(independent.destroyed, false);
  right.preview.close();
  assert.equal(independent.destroyed, true);
});

test("preview state machine preserves per-view ownership across 64 fixed seeds", async () => {
  for (let seed = 1; seed <= 64; seed++) {
    const next = seeded(seed);
    const owners = [previewWindows(), previewWindows()].map(owner => ({
      ...owner,
      active: undefined as { window: DeferredPreview; url: string; ticket: number; ready: boolean } | undefined,
      loads: [] as { window: DeferredPreview; index: number; ticket: number }[],
    }));
    let ticket = 0;
    for (let step = 0; step < 40; step++) {
      const owner = owners[next(owners.length)]!;
      const active = owner.active;
      switch (next(6)) {
        case 0:
        case 1:
          {
            const url = next(2) === 0 ? firstImage : nextImage;
            owner.preview.open(url);
            const window = active?.window ?? owner.windows.at(-1)!;
            if (url !== active?.url) {
              owner.active = { window, url, ticket: ++ticket, ready: active?.ready ?? false };
              owner.loads.push({ window, index: window.pending.length - 1, ticket });
            }
          }
          break;
        case 2:
          owner.preview.close();
          owner.active = undefined;
          break;
        case 3:
          active?.window.destroy();
          owner.active = undefined;
          break;
        default:
          if (owner.loads.length) {
            const old = owner.loads.splice(next(owner.loads.length), 1)[0]!;
            const pending = old.window.pending[old.index]!;
            const succeeded = next(2) === 0;
            if (succeeded) pending.resolve();
            else pending.reject(new Error("failed"));
            if (active && active.ticket === old.ticket) {
              if (succeeded) active.ready = true;
              else owner.active = undefined;
            }
          }
      }
      await settle();
      for (const state of owners) {
        const context = `seed ${seed}, step ${step}`;
        const live = state.windows.filter(window => !window.destroyed);
        assert.deepEqual(live, state.active ? [state.active.window] : [], context);
        if (state.active) assert.equal(state.active.window.visible, state.active.ready, context);
      }
    }
    for (const owner of owners) {
      owner.preview.close();
      for (const load of owner.loads) load.window.pending[load.index]!.resolve();
    }
    await settle();
    assert.ok(owners.every(owner => owner.windows.every(window => window.destroyed)), `seed ${seed}: no leaked window`);
  }
});

function previewOwner() {
  const owner = Object.assign(new EventEmitter(), { webContents: new EventEmitter() });
  const { preview, windows } = previewWindows();
  bindImagePreviewCleanup(owner, preview);
  return { owner, preview, windows };
}

test("top-document navigation closes visible and loading previews before commit", async () => {
  const { owner, preview, windows } = previewOwner();
  preview.open(firstImage);
  const visible = windows[0]!;
  visible.pending[0]!.resolve();
  await settle();
  assert.equal(visible.visible, true);

  owner.webContents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: true });
  owner.webContents.emit("did-start-navigation", { isMainFrame: false, isSameDocument: false });
  assert.equal(visible.destroyed, false, "a SPA route or subframe never owns the preview");

  owner.webContents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false });
  assert.equal(visible.destroyed, true, "closing a document's preview cannot wait for navigation to finish");
  preview.open(nextImage);
  const loading = windows[1]!;
  assert.equal(loading.visible, false);
  owner.webContents.emit("did-start-navigation", { isMainFrame: true, isSameDocument: false });
  loading.pending[0]!.resolve();
  await settle();
  assert.equal(loading.destroyed, true);
  assert.equal(loading.shows, 0, "a late image cannot reopen the preview after a reload");
});

test("owner close-to-tray closes previews but keeps the owner available for reopening", async () => {
  const { owner, preview, windows } = previewOwner();
  const other = previewOwner();
  other.preview.open(nextImage);
  preview.open(firstImage);
  const loading = windows[0]!;
  owner.emit("close", { defaultPrevented: true });
  assert.equal(loading.destroyed, true, "close is enough even when closed never fires");
  assert.equal(other.windows[0]!.destroyed, false, "a close affects only the emitting owner");

  preview.open(firstImage);
  const reopened = windows[1]!;
  loading.pending[0]!.resolve();
  reopened.pending[0]!.resolve();
  await settle();
  assert.equal(loading.shows, 0);
  assert.equal(reopened.visible, true);
  owner.emit("close", { defaultPrevented: true });
  assert.equal(reopened.destroyed, true);
  other.preview.close();
});

test("only the foreground Assistant creates an isolated preview with its own Hub session", async () => {
  const main = await source("main.ts");
  const view = main.slice(main.indexOf("async function createHubView"), main.indexOf("async function showSetup"));
  assert.match(view, /const hubSession = current\.webContents\.session;/);
  assert.match(view, /new ImagePreviewWindow\(\(\) => createImagePreviewWindow\(owner, hubSession\)\)/);
  assert.match(view, /bindImagePreviewCleanup\(current, preview\);/);
  assert.match(view, /secureHubWindow\(current, url => \{ admin\.open\(url\); \}, owner, url => \{\s*if \(current === mainWindow && !quitting && !current\.isDestroyed\(\) && current\.isVisible\(\) &&\s*!current\.webContents\.isLoadingMainFrame\(\) && inHub\(owner, current\.webContents\.getURL\(\)\)\) \{\s*preview\.open\(url\);/);
  assert.match(view, /if \(!active\) \{\s*preview\.close\(\);\s*current\.emit\("desktop-background"\);/);
  assert.match(view, /current\.webContents\.on\("render-process-gone", \(\) => \{\s*preview\.close\(\);/);
  assert.match(view, /current\.once\("closed", \(\) => \{[\s\S]*?admin\.close\(\);\s*preview\.close\(\);/);

  const create = main.slice(main.indexOf("function createImagePreviewWindow"), main.indexOf("// A different hub needs a new window"));
  assert.match(create, /webPreferences: \{\s*session,/);
  for (const pref of ["contextIsolation: true", "nodeIntegration: false", "sandbox: true", "webSecurity: true", "allowRunningInsecureContent: false", "devTools: !app.isPackaged", "nodeIntegrationInWorker: false", "nodeIntegrationInSubFrames: false", "webviewTag: false"]) {
    assert.ok(create.includes(pref), pref);
  }
  assert.doesNotMatch(create, /preload|installDesktopIPC|setPermission|shell\.openExternal/);
  assert.match(create, /secureHubNavigation\(contents, owner, \{ browser: \(\) => \{\} \}\)/);
  assert.match(create, /contents\.setWindowOpenHandler\(\(\) => \(\{ action: "deny" \}\)\)/);
  assert.match(create, /previewContents\.add\(contents\)/);
  assert.match(main, /callback\(!previewContents\.has\(sender\) && allowHubPermission\(owner,/);
  assert.match(main, /!\(sender && previewContents\.has\(sender\)\) && allowHubPermission\(owner,/);
  assert.match(main, /if \(isSandboxedWindowOpen\(details\)\) return \{ action: "deny" \};\s*const \{ url \} = details;\s*openNewWindowLink\(owner, url, \{ \.\.\.targets, preview: openPreview,/);
});

test("isHubAdmin closes subpath re-entry, partial malformed escape, backslash, and multi-pass bypasses", () => {
  const prefixed = parseHubAddress("https://hub.example/persona");
  for (const url of [
    "https://hub.example/%61dmin/%ZZ",
    "https://hub.example/%61dmin%2f%FF",
    "https://hub.example/%61dmin/logs/100%",
    "https://hub.example/admin%5cusage",
    "https://hub.example/admin/..%5Cusage",
    "https://hub.example/x%5c..%5cadmin",
    "https://hub.example/%2561dmin/machines",
    "https://hub.example/admin/%252e%252e/inbox",
  ]) {
    assert.equal(isHubAdmin(hub, url), true, `root hub should classify as admin: ${url}`);
  }
  for (const url of [
    "https://hub.example/persona/x/%2e%2e/%2e%2e/persona/admin/machines",
    "https://hub.example/persona/x/%252e%252e/%252e%252e/persona/admin",
    "https://hub.example/persona/%2561dmin/machines",
    "https://hub.example/persona/admin/%252e%252e/inbox",
    "https://hub.example/persona/admin%5cusage",
    "https://hub.example/persona/admin/..%5Cusage",
    "https://hub.example/persona/x%5c..%5cadmin",
  ]) {
    assert.equal(isHubAdmin(prefixed, url), true, `prefixed hub should classify as admin: ${url}`);
  }

  // Non-admin paths must stay non-admin.
  for (const url of [
    "https://hub.example/%ZZadmin",
    "https://hub.example/admin2",
    "https://hub.example/admin%2f..%2finbox",
    "https://hub.example/admin/%2e%2e/inbox",
    "https://hub.example/inbox/..%5Cfoo",
  ]) {
    assert.equal(isHubAdmin(hub, url), false, `root hub should stay non-admin: ${url}`);
  }
  for (const url of [
    "https://hub.example/persona/admin%2f..%2finbox",
    "https://hub.example/persona/admin/%2e%2e/inbox",
    "https://hub.example/persona/x/%2e%2e/persona/admin",
    "https://hub.example/persona/admin2",
  ]) {
    assert.equal(isHubAdmin(prefixed, url), false, `prefixed hub should stay non-admin: ${url}`);
  }

  // Verify Assistant navigation intercepts subpath re-entry rather than loading Hub Admin in-window.
  const adminLoaded: string[] = [];
  assert.equal(
    keepNavigation(prefixed, "https://hub.example/persona/x/%2e%2e/%2e%2e/persona/admin/machines", {
      admin: url => { adminLoaded.push(url); },
      browser: () => {},
    }),
    false,
  );
  assert.deepEqual(adminLoaded, ["https://hub.example/persona/x/%2e%2e/%2e%2e/persona/admin/machines"]);
});

test("ImagePreviewWindow re-shows hidden loaded previews, closes dead webContents, and survives teardown throws", async () => {
  class TeardownPreview extends DeferredPreview {
    throwOnShow = false;
    throwOnFocus = false;
    throwOnDestroy = false;

    override show() {
      if (this.throwOnShow || this.destroyed) throw new TypeError("Object has been destroyed");
      super.show();
    }
    override focus() {
      if (this.throwOnFocus || this.destroyed) throw new TypeError("Object has been destroyed");
      super.focus();
    }
    override destroy() {
      if (this.throwOnDestroy) {
        this.destroyed = true;
        throw new TypeError("Object has been destroyed");
      }
      super.destroy();
    }
  }

  const created: TeardownPreview[] = [];
  const preview = new ImagePreviewWindow(() => {
    const w = new TeardownPreview();
    created.push(w);
    return w;
  });

  // 1. Loaded preview hidden by user/OS must re-show and focus on same-URL reopen without reloading.
  preview.open(firstImage);
  const w1 = created[0]!;
  w1.pending[0]!.resolve();
  await settle();
  assert.equal(w1.visible, true);
  assert.equal(w1.shows, 1);
  assert.equal(w1.focuses, 1);

  w1.visible = false;
  preview.open(firstImage);
  assert.deepEqual(w1.loads, [firstImage], "same loaded URL should not reload");
  assert.equal(w1.visible, true, "hidden loaded preview must be shown again");
  assert.equal(w1.shows, 2);
  assert.equal(w1.focuses, 2);

  // 2. If webContents dies before loadURL resolves, #load must close the window instead of showing it.
  preview.close();
  preview.open(nextImage);
  const w2 = created[1]!;
  w2.contentsDestroyed = true;
  w2.pending[0]!.resolve();
  await settle();
  assert.equal(w2.shows, 0, "dead webContents must not be shown");
  assert.equal(w2.destroyed, true, "dead webContents window must be closed");

  // 3. Throwing show()/focus()/destroy() during teardown must not escape and must recreate a healthy window immediately.
  preview.open(firstImage);
  const w3 = created[2]!;
  w3.pending[0]!.resolve();
  await settle();
  w3.visible = false;
  w3.throwOnShow = true;
  w3.throwOnDestroy = true;
  assert.doesNotThrow(() => preview.open(firstImage));
  assert.equal(w3.destroyed, true);
  assert.equal(created.length, 4, "failed reopen should immediately create a replacement preview window");
  const w4 = created[3]!;
  assert.notEqual(w4, w3);
  w4.pending[0]!.resolve();
  await settle();
  assert.equal(w4.visible, true);
  preview.close();
  assert.equal(w4.destroyed, true);
});

test("AdminWindow.open recovers when show() or focus() throws or tears down the window synchronously", async () => {
  class ShowThrowWindow extends FakeWindow {
    throwOnShow = false;
    throwOnFocus = false;
    destroyOnShow = false;

    override show() {
      if (this.throwOnShow) throw new TypeError("Object has been destroyed");
      super.show();
      if (this.destroyOnShow) this.destroy();
    }
    override focus() {
      if (this.throwOnFocus || this.destroyed) throw new TypeError("Object has been destroyed");
      super.focus();
    }
  }

  const created: ShowThrowWindow[] = [];
  const admin = new AdminWindow(() => {
    const w = new ShowThrowWindow();
    created.push(w);
    return w;
  });

  const first = admin.open("https://hub.example/admin");
  await settle();
  first.visible = true;
  first.throwOnShow = true;
  const second = admin.open("https://hub.example/admin/usage");
  await settle();
  assert.notEqual(second, first);
  assert.equal(first.destroyed, true);
  assert.equal(admin.window, second);
  assert.deepEqual(second.loads, ["https://hub.example/admin/usage"]);

  second.visible = true;
  second.destroyOnShow = true;
  const third = admin.open("https://hub.example/admin/machines");
  await settle();
  assert.notEqual(third, second);
  assert.equal(second.destroyed, true);
  assert.equal(admin.window, third);
  assert.deepEqual(third.loads, ["https://hub.example/admin/machines"]);
  admin.close();
});

test("ImagePreviewWindow 64-seed lifecycle with hide, dead webContents, and show/focus teardown throws", async () => {
  class StressPreview extends DeferredPreview {
    throwNextShow = false;
    throwNextFocus = false;

    override show() {
      if (this.throwNextShow || this.destroyed) {
        this.throwNextShow = false;
        throw new TypeError("Object has been destroyed");
      }
      super.show();
    }
    override focus() {
      if (this.throwNextFocus || this.destroyed) {
        this.throwNextFocus = false;
        throw new TypeError("Object has been destroyed");
      }
      super.focus();
    }
  }

  const urls = [firstImage, nextImage];
  for (let seed = 1; seed <= 64; seed++) {
    const next = seeded(seed);
    const created: StressPreview[] = [];
    const preview = new ImagePreviewWindow(() => {
      const w = new StressPreview();
      created.push(w);
      return w;
    });
    for (let step = 0; step < 30; step++) {
      const live = created.filter(w => !w.destroyed);
      const current = live[0];
      switch (next(8)) {
        case 0:
        case 1:
          assert.doesNotThrow(() => preview.open(urls[next(urls.length)]!));
          break;
        case 2:
          if (current) current.visible = false;
          break;
        case 3:
          if (current) current.contentsDestroyed = true;
          break;
        case 4:
          if (current) current.throwNextShow = true;
          break;
        case 5:
          if (current) current.throwNextFocus = true;
          break;
        case 6:
          if (current && current.pending.length > 0) {
            const p = current.pending.splice(next(current.pending.length), 1)[0]!;
            if (next(2) === 0) p.resolve();
            else p.reject(new Error("failed"));
          }
          break;
        case 7:
          preview.close();
          break;
      }
      await settle();
      const remaining = created.filter(w => !w.destroyed);
      assert.ok(remaining.length <= 1, `seed ${seed} step ${step}: leaked preview window`);
    }
    preview.close();
    for (const w of created) {
      while (w.pending.length > 0) w.pending.pop()!.resolve();
    }
    await settle();
    assert.equal(created.filter(w => !w.destroyed).length, 0, `seed ${seed}: uncleaned preview window`);
  }
});
