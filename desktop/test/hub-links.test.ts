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
