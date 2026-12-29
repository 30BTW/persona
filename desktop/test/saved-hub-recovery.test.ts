import assert from "node:assert/strict";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { Worker } from "node:worker_threads";
import { HubSwitcher, type HubConnection } from "../src/hub-switch.js";
import { HubWindowLifecycle } from "../src/hub-window-lifecycle.js";
import { DesktopIPCOwner } from "../src/ipc-owner.js";
import { hubPartition } from "../src/sessions.js";
import { loadStrings } from "../src/strings.js";
import { parseHubAddress, type HubAddress } from "../src/urls.js";
import { seeded } from "./seeded.js";

const source = (name: string) => readFile(join(import.meta.dirname, "..", "..", "src", name), "utf8");
const locales = join(import.meta.dirname, "..", "..", "src", "locales");

function section(text: string, start: string, end?: string): string {
  const from = text.indexOf(start);
  assert.notEqual(from, -1, `missing source section: ${start}`);
  const to = end ? text.indexOf(end, from + start.length) : -1;
  if (end) assert.notEqual(to, -1, `missing source section: ${end}`);
  return text.slice(from, to < 0 ? undefined : to);
}

test("AC1: an offline saved-hub launch keeps its owner, partition and saved address while opening local setup", async () => {
  const main = await source("main.ts");
  const startup = section(main, "const saved = await store().read", "tray = installTray");
  const recovery = startup.slice(startup.indexOf("if (hub) await showMain()"));
  assert.notEqual(recovery.indexOf("if (hub) await showMain()"), -1, "the saved hub must still be loaded at startup");
  assert.match(recovery, /showSetup\(\)/, "connection recovery must reuse the existing local setup window");
  assert.doesNotMatch(recovery, /store\(\)\.update/, "startup recovery must not persist over the saved hub");
  assert.doesNotMatch(recovery, /hub\s*=\s*undefined/, "a connection failure is not a first-run, unconfigured profile");
  assert.doesNotMatch(recovery, /hubWindow\.replace\(\)/, "startup failure must not retire the saved hub's generation");

  const showMain = section(main, "async function showMain", "async function showSetup");
  assert.ok(showMain.indexOf("const owner = hub;") < showMain.indexOf("new WebContentsView"));
  assert.match(showMain, /partition: hubPartition\(owner\)/, "the retry owner must retain its authenticated session partition");
});

test("AC2: a failed connection remains retryable without clearing or overwriting its saved hub", async () => {
  const main = await source("main.ts");
  const connect = section(main, "connect: async", "await setup.loadURL(SETUP_URL)");
  const failure = connect.slice(connect.lastIndexOf("} catch (error)"));
  assert.match(failure, /generation !== hubWindow\.generation/, "obsolete failures must remain generation-guarded");
  assert.doesNotMatch(failure, /store\(\)\.update/, "a failed load must not persist a replacement or empty address");
  assert.doesNotMatch(failure, /hub\s*=\s*undefined/, "the failed address must remain available to Retry and to setup's hub getter");

  const lifecycle = new HubWindowLifecycle<string>();
  let attempts = 0;
  const saved = "https://hub.example.test/persona/";
  await assert.rejects(lifecycle.show(async () => { attempts++; throw new Error("offline"); }));
  const loaded = await lifecycle.show(async () => { attempts++; return saved; });
  assert.equal(loaded, saved, "a retry loads the same saved address");
  assert.equal(attempts, 2, "a settled failure must not leave the lifecycle stuck in its pending attempt");
});

test("AC1/AC2: local setup presents a connection explanation, Retry and an explicit Local settings choice", async () => {
  const html = await source("setup.html");
  const script = await source("setup.js");
  assert.match(html, /data-i18n="hub_connection_failed"/, "setup must explain the connection failure rather than looking like first run");
  for (const [id, key] of [["retry", "retry"], ["local-settings", "local_settings"]] as const) {
    assert.match(html, new RegExp(`id="${id}"`), `setup needs a #${id} action`);
    assert.match(html, new RegExp(`data-i18n="${key}"`), `#${id} needs localized text`);
    assert.match(script, new RegExp(`querySelector\\("#${id}"\\)`), `#${id} must have a renderer action`);
  }
  const retry = script.indexOf('querySelector("#retry")');
  assert.match(script.slice(retry < 0 ? 0 : retry), /saveHub\(field\.value\)/, "Retry must resubmit the unchanged address through the existing validated setup bridge");
});

test("AC5: connection recovery copy is complete and plain-language in every shipped locale", async () => {
  for (const locale of ["en", "zh-Hans", "ja"] as const) {
    const strings = await loadStrings(locales, locale);
    for (const key of ["hub_connection_failed", "retry", "local_settings"]) {
      assert.ok(strings[key]?.trim(), `${locale} is missing ${key}`);
      assert.notEqual(strings[key], key, `${locale} exposes the raw ${key} key`);
    }
  }
  const english = await loadStrings(locales, "en");
  assert.match(english.hub_connection_failed ?? "", /hub/i);
  assert.match(english.hub_connection_failed ?? "", /connect/i);
  assert.equal(english.retry, "Retry");
  assert.equal(english.local_settings, "Local settings");
});

test("AC3: an old-generation failure cannot destroy the replacement's lifecycle or IPC ownership", async () => {
  const lifecycle = new HubWindowLifecycle<string>();
  const ipc = new DesktopIPCOwner();
  let rejectOld: ((error: Error) => void) | undefined;
  const old = lifecycle.show(() => new Promise<string>((_, reject) => { rejectOld = reject; }));
  const oldIPC = ipc.install();
  lifecycle.replace();
  const replacement = lifecycle.show(async () => "https://new.example.test/");
  const newIPC = ipc.install();
  rejectOld!(new Error("old hub is offline"));
  await assert.rejects(old, /offline/);
  oldIPC();
  assert.equal(await replacement, "https://new.example.test/");
  assert.equal(ipc.active, true, "old cleanup must not remove the replacement's IPC handlers");
  newIPC();
  assert.equal(ipc.active, false);

  const main = await source("main.ts");
  const showMain = section(main, "async function showMain", "async function showSetup");
  const loadFailure = showMain.slice(showMain.indexOf("} catch (error) {", showMain.indexOf("await current.loadURL")));
  assert.match(loadFailure, /if \(owner === hub && generation === hubWindow\.generation\) throw error;/, "only the current owner may escalate its load failure");
  const connect = section(main, "connect: async", "await setup.loadURL(SETUP_URL)");
  assert.ok(connect.indexOf("generation !== hubWindow.generation") < connect.indexOf("await store().update("), "stale loads must be rejected before persistence");
});

test("AC4: quitting during pending startup cannot reopen recovery", async () => {
  const main = await source("main.ts");
  const startup = section(main, "if (hub) await showMain()", "tray = installTray");
  const startupSetup = startup.indexOf("await showSetup()");
  assert.notEqual(startupSetup, -1);
  assert.ok(startup.slice(0, startupSetup).includes("quitting"), "startup recovery must check quitting before opening another window");
  assert.match(main, /setup\.once\("closed"[\s\S]*?if \(quitting\) return;/, "the existing setup close path must keep its quit guard");
});

test("AC4: closing setup during a pending retry cannot reopen it when that attempt fails", async () => {
  const main = await source("main.ts");
  const connect = section(main, "connect: async", "await setup.loadURL(SETUP_URL)");
  const failure = connect.slice(connect.lastIndexOf("} catch (error)"));
  assert.doesNotMatch(failure, /showSetup\(\)/, "a failed pending retry must not recreate setup after the person closed its last window");
});

test("AC4: a queued connection cannot start after its setup window has closed", async () => {
  const main = await source("main.ts");
  const connect = section(main, "connect: async", "await setup.loadURL(SETUP_URL)");
  const run = section(connect, "const run = async", "const result = previous");
  const guard = run.indexOf("if (quitting || setup.isDestroyed())");
  assert.notEqual(guard, -1, "a queued submission must check that its setup still exists before starting another generation");
  assert.ok(guard < run.indexOf("await replaceMainWindow"), "the closed-setup guard must run before any new hub load or persistence");
});

test("AC4: cancelling a hub replacement restores the prior owner without touching a newer generation", async () => {
  const main = await source("main.ts");
  const closed = section(main, 'setup.once("closed"', "const removeIPC = installSetupIPC");
  assert.match(closed, /previousHub/, "closing an active replacement must restore the hub that was already saved");
  assert.match(closed, /previousConnectionFailed/, "the prior connection state must return with its owner");
  assert.match(closed, /generation === hubWindow\.generation|generation === currentGeneration/, "rollback must be fenced to the cancelled attempt's generation");
});

test("offline recovery keeps a second-instance deep link for the successful retry", async () => {
  const main = await source("main.ts");
  const navigate = section(main, "function navigateFromDeepLink", "function secureHubWindow");
  assert.match(navigate, /if \(!hub \|\| !mainWindow \|\| mainWindow\.isDestroyed\(\)\) \{ pendingDeepLink = raw; void showSetup\(\); return; \}/);
  const ready = section(main, 'current.once("ready-to-show"', 'current.webContents.on("render-process-gone"');
  assert.match(ready, /navigateFromDeepLink\(pendingDeepLink\)/, "the existing ready-to-show path must deliver the queued link after Retry");
});

test("a deep link during startup cannot open Setup with uninitialized shortcut preferences", async () => {
  const main = await source("main.ts");
  const setup = section(main, "async function showSetup", "const setup = new BrowserWindow");
  assert.match(setup, /if \(quitting \|\| !entries\) return;/);
  const startup = section(main, "app.whenReady().then", "if (!mainWindow) await showSetup()");
  assert.match(startup, /entries = new EntryPreferences\(process.platform, store\(\), saved\)/);
});

test("second-instance guards destroyed mainWindow and raises setupWindow when no hub window is live", async () => {
  const main = await source("main.ts");
  const secondInstance = section(main, 'app.on("second-instance"', 'app.on("open-url"');
  assert.doesNotMatch(secondInstance, /mainWindow\?\.(?:show|focus)\(\)/, "second-instance must not call show/focus on a destroyed mainWindow");
  assert.match(secondInstance, /if \(mainWindow && !mainWindow\.isDestroyed\(\)\)/, "second-instance must check !mainWindow.isDestroyed() before focusing mainWindow");
  assert.match(secondInstance, /setupWindow && !setupWindow\.isDestroyed\(\)/, "second-instance must raise setupWindow when onboarding or recovery is open");
  assert.match(secondInstance, /setupWindow\.show\(\)/, "second-instance must show setupWindow");
  assert.match(secondInstance, /setupWindow\.focus\(\)/, "second-instance must focus setupWindow");
});

test("open-url delegates through navigateFromDeepLink so destroyed or missing mainWindow safely queues and raises Setup", async () => {
  const main = await source("main.ts");
  const openUrl = section(main, 'app.on("open-url"', "app.whenReady().then");
  assert.doesNotMatch(openUrl, /if \(mainWindow\)/, "open-url must not gate on unguarded mainWindow or bypass showSetup()");
  assert.match(openUrl, /navigateFromDeepLink\(raw\)/, "open-url must delegate to navigateFromDeepLink(raw)");
});

test("a failed store().update during setup connect restores previousHub instead of clearing hub", async () => {
  const main = await source("main.ts");
  const connect = section(main, "connect: async", "await setup.loadURL(SETUP_URL)");
  const persistCatch = section(connect, "attempt.persisting = true;", "Could not save the hub connection.");
  const rollback = persistCatch.slice(persistCatch.indexOf("} catch (error)"));
  assert.doesNotMatch(rollback, /\bhub\s*=\s*undefined\b/, "persistence failure rollback must not wipe the previously saved hub");
  assert.match(rollback, /\bhub\s*=\s*previousHub\b/, "persistence failure rollback must restore previousHub alongside previousRoute and previousPins");
  assert.match(rollback, /\bpendingInitialURL\s*=\s*undefined\b/, "persistence failure rollback must clear any unconsumed initial URL token");
  assert.match(rollback, /\bconnectionFailed\s*=\s*attempt\.previousConnectionFailed\b/, "persistence failure rollback must restore previousConnectionFailed");
});

interface MainScenarioResult {
  readonly quitCalls: number;
  readonly quitDuringSwitch: number;
  readonly maxLiveViews: number;
  readonly storeUpdateRejections: number;
  readonly setupOpens: number;
  readonly liveSetupCount: number;
  readonly liveViews: ReadonlyArray<{ readonly url: string; readonly partition: string | undefined; readonly visible: boolean }>;
  readonly hostVisible: boolean;
  readonly hostCount: number;
  readonly themeListeners: number;
  readonly hubALoadCount: number;
  readonly savedHub: string | undefined;
  readonly connectResult?: Record<string, unknown>;
  readonly secondConnectResult?: Record<string, unknown>;
  readonly switchResult?: Record<string, unknown>;
  readonly seededSteps?: number;
}

const MAIN_HARNESS_SCRIPT = `
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { parentPort, workerData } from "node:worker_threads";

const { userData, localesDir, mainUrl, scenario, seed } = workerData;

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

async function waitFor(predicate, label, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (state.startupErrors.length) {
      throw new Error("Startup error while waiting for " + label + ": " + state.startupErrors.join(" | "));
    }
    const value = predicate();
    if (value) return value;
    await new Promise(resolve => setTimeout(resolve, 5));
  }
  throw new Error("Timed out waiting for: " + label);
}

const state = {
  quitCalls: 0,
  quitDuringSwitch: 0,
  activeSwitchCount: 0,
  maxLiveViews: 0,
  storeUpdateRejections: 0,
  storeUpdateHook: null,
  setupOpens: 0,
  startupErrors: [],
  hosts: [],
  views: [],
  setupWindows: [],
  ipcHandlers: new Map(),
  sessions: new Map(),
  nextContentsId: 1,
  loadBehavior: new Map(),
  loadCounts: new Map(),
  pendingLoads: new Map(),
};

function recordLiveViewCount() {
  const count = state.views.filter(v => !v.webContents.isDestroyed() && v.getVisible()).length;
  if (count > state.maxLiveViews) state.maxLiveViews = count;
}

function makeSession(partition) {
  const key = partition || "__default__";
  if (state.sessions.has(key)) return state.sessions.get(key);
  const ses = {
    partition: key,
    webRequest: {
      onBeforeRequest() {},
      onErrorOccurred() {},
    },
    setCertificateVerifyProc() {},
    setPermissionRequestHandler() {},
    setPermissionCheckHandler() {},
    setDisplayMediaRequestHandler() {},
    async closeAllConnections() {},
  };
  state.sessions.set(key, ses);
  return ses;
}

class FakeWebContents extends EventEmitter {
  constructor(partition) {
    super();
    this.id = state.nextContentsId++;
    this.partition = partition;
    this.session = makeSession(partition);
    this._url = "";
    this._destroyed = false;
    this._loading = false;
    this._zoom = 1;
    this._bgThrottling = true;
    this.mainFrame = { detached: false, parent: null, get url() { return self._url; } };
    const self = this;
    const ipc = new EventEmitter();
    ipc._handlers = new Map();
    ipc.handle = (channel, fn) => ipc._handlers.set(channel, fn);
    ipc.removeHandler = channel => ipc._handlers.delete(channel);
    this.ipc = ipc;
  }
  isDestroyed() { return this._destroyed; }
  isLoadingMainFrame() { return this._loading; }
  getURL() { return this._url; }
  setWindowOpenHandler() {}
  setZoomFactor(factor) { this._zoom = factor; }
  getZoomFactor() { return this._zoom; }
  getBackgroundThrottling() { return this._bgThrottling; }
  setBackgroundThrottling(value) { this._bgThrottling = Boolean(value); }
  send() {}
  focus() {}
  openDevTools() {}
  async loadURL(url) {
    const count = (state.loadCounts.get(url) ?? 0) + 1;
    state.loadCounts.set(url, count);
    this._loading = true;
    try {
      const handler = state.loadBehavior.get(url);
      if (typeof handler === "function") {
        await handler(count, this);
      }
      if (this._destroyed) throw new Error("ERR_ABORTED");
      this._url = url;
      this.emit("did-finish-load");
    } finally {
      this._loading = false;
    }
  }
  close() {
    if (this._destroyed) return;
    this._destroyed = true;
    this.emit("destroyed");
  }
}

class FakeBaseWindow extends EventEmitter {
  constructor() {
    super();
    this._destroyed = false;
    this._visible = false;
    this._minimized = false;
    this._maximized = false;
    this._fullScreen = false;
    this._focused = false;
    this._bounds = { x: 0, y: 0, width: 1200, height: 800 };
    this._children = new Set();
    this.contentView = {
      addChildView: view => this._children.add(view),
      removeChildView: view => this._children.delete(view),
    };
    state.hosts.push(this);
  }
  static getAllWindows() { return state.hosts.filter(h => !h._destroyed); }
  isDestroyed() { return this._destroyed; }
  isVisible() { return !this._destroyed && this._visible; }
  isMinimized() { return this._minimized; }
  isMaximized() { return this._maximized; }
  isFullScreen() { return this._fullScreen; }
  isFocused() { return this._focused; }
  show() { if (!this._destroyed) { this._visible = true; this.emit("show"); } }
  showInactive() { if (!this._destroyed) this._visible = true; }
  hide() { this._visible = false; }
  focus() { if (!this._destroyed) this._focused = true; }
  restore() { this._minimized = false; }
  maximize() { this._maximized = true; this.emit("maximize"); }
  getContentSize() { return [this._bounds.width, this._bounds.height]; }
  getBounds() { return { ...this._bounds }; }
  getNormalBounds() { return { ...this._bounds }; }
  setBackgroundColor() {}
  setVibrancy() {}
  setOverlayIcon() {}
  flashFrame() {}
  close() {
    if (this._destroyed) return;
    const event = { defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
    this.emit("close", event);
    if (!event.defaultPrevented) this.destroy();
  }
  destroy() {
    if (this._destroyed) return;
    this._destroyed = true;
    this._visible = false;
    this.emit("closed");
  }
}

class FakeWebContentsView {
  constructor(opts = {}) {
    this.partition = opts.webPreferences?.partition;
    this.webContents = new FakeWebContents(this.partition);
    this._visible = true;
    state.views.push(this);
  }
  setBackgroundColor() {}
  setVisible(value) { this._visible = Boolean(value); recordLiveViewCount(); }
  getVisible() { return this._visible; }
  setBounds() {}
}

class FakeBrowserWindow extends EventEmitter {
  constructor(opts = {}) {
    super();
    this._destroyed = false;
    this._visible = Boolean(opts.show);
    this._minimized = false;
    this._focused = false;
    this.title = opts.title ?? "";
    this.webContents = new FakeWebContents(opts.webPreferences?.partition);
    state.setupOpens++;
    state.setupWindows.push(this);
  }
  isDestroyed() { return this._destroyed; }
  isVisible() { return !this._destroyed && this._visible; }
  isMinimized() { return this._minimized; }
  isFocused() { return this._focused; }
  setMenu() {}
  show() { if (!this._destroyed) this._visible = true; }
  focus() { if (!this._destroyed) this._focused = true; }
  restore() { this._minimized = false; }
  async loadURL(url) {
    this.webContents._url = url;
    this.emit("ready-to-show");
  }
  close() {
    if (this._destroyed) return;
    this.destroy();
  }
  destroy() {
    if (this._destroyed) return;
    this._destroyed = true;
    this._visible = false;
    this.webContents.close();
    this.emit("closed");
  }
}

const app = new EventEmitter();
app.name = "Persona";
app.isPackaged = false;
app.requestSingleInstanceLock = () => true;
app.getPath = name => name === "userData" ? userData : join(userData, name);
app.getAppPath = () => userData;
app.getLocale = () => "en-US";
app.getVersion = () => "0.1.0";
app.isDefaultProtocolClient = () => true;
app.setAsDefaultProtocolClient = () => true;
app.setAboutPanelOptions = () => {};
app.setBadgeCount = () => true;
app.whenReady = () => Promise.resolve();
app.quit = () => {
  state.quitCalls++;
  if (state.activeSwitchCount > 0) state.quitDuringSwitch++;
  const event = { defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  app.emit("before-quit", event);
  if (!event.defaultPrevented) {
    for (const w of state.setupWindows) if (!w.isDestroyed()) w.destroy();
    for (const h of state.hosts) if (!h.isDestroyed()) h.destroy();
  }
};
app.dock = { setBadge() {}, bounce() { return 1; }, cancelBounce() {} };

const nativeTheme = new EventEmitter();
nativeTheme.shouldUseDarkColors = false;
nativeTheme.themeSource = "system";

const ipcMain = {
  handle(channel, fn) { state.ipcHandlers.set(channel, fn); },
  removeHandler(channel) { state.ipcHandlers.delete(channel); },
  on() {},
  removeListener() {},
};

const electronStub = {
  app,
  autoUpdater: new EventEmitter(),
  BaseWindow: FakeBaseWindow,
  BrowserWindow: FakeBrowserWindow,
  WebContentsView: FakeWebContentsView,
  ipcMain,
  Menu: { buildFromTemplate: t => t, setApplicationMenu() {}, getApplicationMenu: () => null },
  Tray: class FakeTray extends EventEmitter {
    constructor() { super(); this._destroyed = false; }
    isDestroyed() { return this._destroyed; }
    setToolTip() {}
    setContextMenu() {}
  },
  nativeTheme,
  nativeImage: { createFromPath: () => ({ isEmpty: () => true, resize: () => ({}) }), createFromBuffer: () => ({}) },
  net: { isOnline: () => true, fetch: async () => new Response("") },
  protocol: { registerSchemesAsPrivileged() {}, handle() {} },
  screen: { getAllDisplays: () => [{ workArea: { x: 0, y: 0, width: 1440, height: 900 } }], getPrimaryDisplay: () => ({ id: 1 }) },
  shell: { openExternal: async () => {} },
  powerMonitor: Object.assign(new EventEmitter(), { getSystemIdleTime: () => 0 }),
  powerSaveBlocker: { start: () => 1, stop() {}, isStarted: () => false },
  Notification: Object.assign(class FakeNotification extends EventEmitter { show() {} close() {} }, { isSupported: () => true }),
  dialog: { showMessageBoxSync: () => 1, showErrorBox(title, content) { state.startupErrors.push(title + ": " + content); } },
  desktopCapturer: { getSources: async () => [] },
  crashReporter: { start() {} },
  session: { fromPartition: makeSession },
  webContents: { getAllWebContents: () => [] },
};

globalThis.__ELECTRON_STUB__ = electronStub;
globalThis.__LOCALES_DIR__ = localesDir;

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === "electron") return { url: "stub:electron", shortCircuit: true };
    if (specifier === "electron-updater") return { url: "stub:electron-updater", shortCircuit: true };
    return nextResolve(specifier, context);
  },
  load(url, context, nextLoad) {
    if (url === "stub:electron") {
      const names = Object.keys(electronStub);
      const body = names.map(n => "export const " + n + " = globalThis.__ELECTRON_STUB__." + n + ";").join("\\n") + "\\nexport default globalThis.__ELECTRON_STUB__;";
      return { format: "module", source: body, shortCircuit: true };
    }
    if (url === "stub:electron-updater") {
      return { format: "module", source: "import { EventEmitter } from 'node:events'; export default { autoUpdater: new EventEmitter() };", shortCircuit: true };
    }
    if (url.endsWith("/dist-test/src/strings.js")) {
      const body = [
        'import { join } from "node:path";',
        'import { readFile } from "node:fs/promises";',
        'export function desktopLocale() { return "en"; }',
        'export async function loadStrings(_dir, _locale) {',
        '  return JSON.parse(await readFile(join(globalThis.__LOCALES_DIR__, "en.json"), "utf8"));',
        '}',
      ].join("\\n");
      return { format: "module", source: body, shortCircuit: true };
    }
    return nextLoad(url, context);
  },
});

const liveViews = () => state.views.filter(v => !v.webContents.isDestroyed());
const liveSetups = () => state.setupWindows.filter(w => !w.isDestroyed());

function openSettingsFromHub(view) {
  const wc = view.webContents;
  wc.ipc.emit("desktop:open-local-settings", { sender: wc, senderFrame: wc.mainFrame });
}

async function invokeHubSet(setup, raw) {
  const fn = state.ipcHandlers.get("desktop:hub-set");
  if (!fn) throw new Error("desktop:hub-set handler missing");
  const wc = setup.webContents;
  return fn({ sender: wc, senderFrame: wc.mainFrame }, raw);
}

async function invokeSwitchHub(view, rawUrl) {
  const wc = view.webContents;
  const fn = wc.ipc._handlers.get("desktop:switch-hub");
  if (!fn) throw new Error("desktop:switch-hub handler missing");
  return fn({ sender: wc, senderFrame: wc.mainFrame }, rawUrl);
}

const storeModule = await import(new URL("./store.js", mainUrl).href);
const originalStoreUpdate = storeModule.JSONStore.prototype.update;
storeModule.JSONStore.prototype.update = function patchedStoreUpdate(patch) {
  if (typeof state.storeUpdateHook === "function") {
    return state.storeUpdateHook(patch, () => originalStoreUpdate.call(this, patch));
  }
  return originalStoreUpdate.call(this, patch);
};

const HUB_A = "https://hub-a.example.test/";
const HUB_B = "https://hub-b.example.test/";
const HUB_C = "https://hub-c.example.test/";

let connectResult;
let secondConnectResult;
let switchResult;
let seededSteps;

if (scenario === "switch-fail-restores-healthy-hub") {
  state.loadBehavior.set(HUB_B, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  connectResult = await invokeHubSet(setup, HUB_B);
  // Wait for either restoration or a short settle window
  await new Promise(resolve => setTimeout(resolve, 60));
  setup.close();
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "close-settings-while-switch-pending-restores-hub") {
  const hubBDeferred = deferred();
  state.loadBehavior.set(HUB_B, async () => { await hubBDeferred.promise; });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  const connectPromise = invokeHubSet(setup, HUB_B);
  await waitFor(() => (state.loadCounts.get(HUB_B) ?? 0) === 1 && initialView.webContents.isDestroyed(), "hub B load started and hub A destroyed");
  setup.close();
  // Resolve the cancelled hub B load AFTER setup closed; it must not hijack or duplicate the restored hub A window.
  hubBDeferred.resolve();
  connectResult = await connectPromise;
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "close-settings-during-restore-preserves-restore") {
  const hubARestoreDeferred = deferred();
  state.loadBehavior.set(HUB_A, async count => {
    if (count >= 2) await hubARestoreDeferred.promise;
  });
  state.loadBehavior.set(HUB_B, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  connectResult = await invokeHubSet(setup, HUB_B);
  await new Promise(resolve => setTimeout(resolve, 30));
  // Close settings BEFORE Hub A restoration finishes loading
  setup.close();
  await new Promise(resolve => setTimeout(resolve, 20));
  hubARestoreDeferred.resolve();
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "close-settings-when-previous-hub-unreachable-quits") {
  const hubBDeferred = deferred();
  state.loadBehavior.set(HUB_A, async count => {
    if (count >= 2) throw new Error("ERR_CONNECTION_REFUSED");
  });
  state.loadBehavior.set(HUB_B, async () => { await hubBDeferred.promise; });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  const connectPromise = invokeHubSet(setup, HUB_B);
  await waitFor(() => (state.loadCounts.get(HUB_B) ?? 0) === 1 && initialView.webContents.isDestroyed(), "hub B pending");
  setup.close();
  hubBDeferred.reject(new Error("ERR_ABORTED"));
  connectResult = await connectPromise;
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "onboarding-close-quits-without-restore") {
  state.loadBehavior.set(HUB_B, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  await import(mainUrl);
  const setup = await waitFor(() => liveSetups()[0], "onboarding setup open");
  connectResult = await invokeHubSet(setup, HUB_B);
  await new Promise(resolve => setTimeout(resolve, 40));
  setup.close();
  await new Promise(resolve => setTimeout(resolve, 40));
} else if (scenario === "offline-recovery-pending-close-quits-without-restore") {
  const hubBDeferred = deferred();
  state.loadBehavior.set(HUB_A, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  state.loadBehavior.set(HUB_B, async () => { await hubBDeferred.promise; });
  await import(mainUrl);
  const setup = await waitFor(() => liveSetups()[0], "recovery setup open");
  const connectPromise = invokeHubSet(setup, HUB_B);
  await waitFor(() => (state.loadCounts.get(HUB_B) ?? 0) === 1, "hub B pending");
  setup.close();
  hubBDeferred.reject(new Error("ERR_ABORTED"));
  connectResult = await connectPromise;
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "rapid-switch-supersedes-pending-restore-without-duplicates") {
  const hubARestoreDeferred = deferred();
  state.loadBehavior.set(HUB_A, async count => {
    if (count >= 2) await hubARestoreDeferred.promise;
  });
  state.loadBehavior.set(HUB_B, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  connectResult = await invokeHubSet(setup, HUB_B);
  await new Promise(resolve => setTimeout(resolve, 25));
  secondConnectResult = await invokeHubSet(setup, HUB_C);
  hubARestoreDeferred.resolve();
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "persist-failure-restores-healthy-hub") {
  state.storeUpdateHook = async (patch, proceed) => {
    if (patch?.hub === HUB_B) {
      state.storeUpdateRejections++;
      throw new Error("EIO: deterministic store persistence failure");
    }
    return proceed();
  };
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await new Promise(resolve => setTimeout(resolve, 40));
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  connectResult = await invokeHubSet(setup, HUB_B);
  await new Promise(resolve => setTimeout(resolve, 60));
  setup.close();
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "persist-reject-while-hub-switch-active-commits-new-hub") {
  const persistBDeferred = deferred();
  const hubCLoadDeferred = deferred();
  let persistBStarted = false;
  state.storeUpdateHook = async (patch, proceed) => {
    if (patch?.hub === HUB_B) {
      persistBStarted = true;
      await persistBDeferred.promise;
    }
    return proceed();
  };
  state.loadBehavior.set(HUB_C, async () => { await hubCLoadDeferred.promise; });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  const connectPromise = invokeHubSet(setup, HUB_B);
  await waitFor(() => persistBStarted && liveViews().some(v => v.webContents.getURL() === HUB_B), "hub B loaded and persist pending");
  // Close settings while store().update(HUB_B) is still pending; hub B remains usable.
  setup.close();
  const hubBView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_B), "usable hub B view");
  // User starts another hub switch from the usable hub B window while store().update(HUB_B) is still pending.
  state.activeSwitchCount++;
  const switchPromise = invokeSwitchHub(hubBView, HUB_C);
  await waitFor(() => (state.loadCounts.get(HUB_C) ?? 0) === 1, "hub C switch active");
  // Old store().update(HUB_B) rejects while switchingHub === true; must not call app.quit() or abort hub C.
  state.storeUpdateRejections++;
  persistBDeferred.reject(new Error("EIO: delayed setup persistence failure"));
  connectResult = await connectPromise;
  await new Promise(resolve => setTimeout(resolve, 30));
  state.activeSwitchCount--;
  hubCLoadDeferred.resolve();
  switchResult = await switchPromise;
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "persist-reject-while-hub-switch-active-then-new-switch-fails-restores-previous") {
  const persistBDeferred = deferred();
  const hubCLoadDeferred = deferred();
  let persistBStarted = false;
  state.storeUpdateHook = async (patch, proceed) => {
    if (patch?.hub === HUB_B) {
      persistBStarted = true;
      await persistBDeferred.promise;
    }
    return proceed();
  };
  state.loadBehavior.set(HUB_C, async () => { await hubCLoadDeferred.promise; });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  const connectPromise = invokeHubSet(setup, HUB_B);
  await waitFor(() => persistBStarted && liveViews().some(v => v.webContents.getURL() === HUB_B), "hub B loaded and persist pending");
  setup.close();
  const hubBView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_B), "usable hub B view");
  state.activeSwitchCount++;
  const switchPromise = invokeSwitchHub(hubBView, HUB_C);
  await waitFor(() => (state.loadCounts.get(HUB_C) ?? 0) === 1, "hub C switch active");
  state.storeUpdateRejections++;
  persistBDeferred.reject(new Error("EIO: delayed setup persistence failure"));
  connectResult = await connectPromise;
  await new Promise(resolve => setTimeout(resolve, 20));
  // Now the superseding switch to hub C also fails; deferred rollback must restore healthy hub A.
  state.activeSwitchCount--;
  hubCLoadDeferred.reject(new Error("ERR_CONNECTION_REFUSED"));
  switchResult = await switchPromise;
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "persist-reject-while-hub-switch-active-onboarding-then-fails-quits") {
  const persistBDeferred = deferred();
  const hubCLoadDeferred = deferred();
  let persistBStarted = false;
  state.storeUpdateHook = async (patch, proceed) => {
    if (patch?.hub === HUB_B) {
      persistBStarted = true;
      await persistBDeferred.promise;
    }
    return proceed();
  };
  state.loadBehavior.set(HUB_C, async () => { await hubCLoadDeferred.promise; });
  await import(mainUrl);
  const setup = await waitFor(() => liveSetups()[0], "onboarding setup open");
  const connectPromise = invokeHubSet(setup, HUB_B);
  await waitFor(() => persistBStarted && liveViews().some(v => v.webContents.getURL() === HUB_B), "hub B loaded and persist pending");
  setup.close();
  const hubBView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_B), "usable hub B view");
  state.activeSwitchCount++;
  const switchPromise = invokeSwitchHub(hubBView, HUB_C);
  await waitFor(() => (state.loadCounts.get(HUB_C) ?? 0) === 1, "hub C switch active");
  state.storeUpdateRejections++;
  persistBDeferred.reject(new Error("EIO: delayed onboarding persistence failure"));
  connectResult = await connectPromise;
  await new Promise(resolve => setTimeout(resolve, 20));
  // Superseding switch fails too and there is no previousHub or setup window: must quit cleanly without headless zombie.
  state.activeSwitchCount--;
  hubCLoadDeferred.reject(new Error("ERR_CONNECTION_REFUSED"));
  switchResult = await switchPromise;
  await new Promise(resolve => setTimeout(resolve, 60));
} else if (scenario === "seeded-fsm-interleaving") {
  let rng = (seed >>> 0) || 1;
  const pick = bound => {
    rng ^= rng << 13;
    rng ^= rng >>> 17;
    rng ^= rng << 5;
    return (rng >>> 0) % bound;
  };
  const mode = seed % 3; // 0: healthy saved hub A, 1: offline saved hub A, 2: onboarding
  const restoreShouldFail = pick(2) === 1;
  const loadMode = pick(3); // 0: load succeeds, 1: load fails, 2: load hangs until setup closes
  const persistMode = pick(3); // 0: persist succeeds, 1: persist rejects while setup open, 2: persist hangs -> setup closes -> hubSwitcher starts -> persist rejects
  const switchShouldFail = pick(2) === 1;
  const closeDuringRestore = pick(2) === 1;
  const supersedeRestore = pick(2) === 1;

  let hubARestoreDeferred;
  const hubBLoadDeferred = deferred();
  const hubCLoadDeferred = deferred();
  const persistBDeferred = deferred();
  let persistBStarted = false;

  state.loadBehavior.set(HUB_A, async count => {
    if (mode === 1 && count === 1) throw new Error("ERR_CONNECTION_REFUSED");
    if (count >= 2) {
      hubARestoreDeferred = deferred();
      await hubARestoreDeferred.promise;
      if (restoreShouldFail) throw new Error("ERR_CONNECTION_REFUSED");
    }
  });
  state.loadBehavior.set(HUB_B, async () => {
    if (loadMode === 1) throw new Error("ERR_CONNECTION_REFUSED");
    if (loadMode === 2) await hubBLoadDeferred.promise;
  });
  state.loadBehavior.set(HUB_C, async () => {
    if (persistMode === 2 && loadMode === 0) {
      await hubCLoadDeferred.promise;
      if (switchShouldFail) throw new Error("ERR_CONNECTION_REFUSED");
    }
  });
  state.storeUpdateHook = async (patch, proceed) => {
    if (patch?.hub === HUB_B && loadMode === 0) {
      if (persistMode === 1) {
        state.storeUpdateRejections++;
        throw new Error("EIO: seeded persist failure");
      }
      if (persistMode === 2) {
        persistBStarted = true;
        await persistBDeferred.promise;
      }
    }
    return proceed();
  };

  await import(mainUrl);
  seededSteps = 0;

  if (mode === 0) {
    const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
    openSettingsFromHub(initialView);
    seededSteps++;
  }
  const setup = await waitFor(() => liveSetups()[0], "setup window open");
  seededSteps++;

  const connectPromise = invokeHubSet(setup, HUB_B);
  seededSteps++;

  if (loadMode === 2) {
    await waitFor(() => (state.loadCounts.get(HUB_B) ?? 0) === 1, "hub B load pending");
    setup.close();
    seededSteps++;
    if (pick(2) === 0) hubBLoadDeferred.resolve();
    else hubBLoadDeferred.reject(new Error("ERR_ABORTED"));
    connectResult = await connectPromise;
    seededSteps++;
  } else if (loadMode === 0 && persistMode === 2) {
    await waitFor(() => persistBStarted && liveViews().some(v => v.webContents.getURL() === HUB_B), "hub B persist pending");
    setup.close();
    seededSteps++;
    const hubBView = liveViews().find(v => v.webContents.getURL() === HUB_B);
    if (hubBView) {
      state.activeSwitchCount++;
      const switchPromise = invokeSwitchHub(hubBView, HUB_C);
      seededSteps++;
      await waitFor(() => (state.loadCounts.get(HUB_C) ?? 0) === 1, "hub C active switch");
      state.storeUpdateRejections++;
      persistBDeferred.reject(new Error("EIO: seeded delayed persist failure"));
      connectResult = await connectPromise;
      seededSteps++;
      await new Promise(resolve => setTimeout(resolve, 15));
      state.activeSwitchCount--;
      hubCLoadDeferred.resolve();
      switchResult = await switchPromise;
      seededSteps++;
    } else {
      persistBDeferred.reject(new Error("EIO: seeded delayed persist failure"));
      connectResult = await connectPromise;
    }
  } else {
    connectResult = await connectPromise;
    seededSteps++;
    if (connectResult?.ok === false && !setup.isDestroyed()) {
      await new Promise(resolve => setTimeout(resolve, 20));
      if (supersedeRestore && hubARestoreDeferred) {
        secondConnectResult = await invokeHubSet(setup, HUB_C);
        seededSteps++;
      } else if (closeDuringRestore) {
        setup.close();
        seededSteps++;
      }
    }
  }

  // Drain any in-flight hub A restore (including stale restores after a superseding switch).
  await new Promise(resolve => setTimeout(resolve, 25));
  if (hubARestoreDeferred) {
    hubARestoreDeferred.resolve();
    seededSteps++;
  }
  await new Promise(resolve => setTimeout(resolve, 40));
  for (const w of liveSetups()) {
    w.close();
    seededSteps++;
  }
  await new Promise(resolve => setTimeout(resolve, 50));
}

let savedHub;
try {
  const raw = JSON.parse(await readFile(join(userData, "desktop-state.json"), "utf8"));
  savedHub = raw.hub;
} catch {}

parentPort.postMessage({
  quitCalls: state.quitCalls,
  quitDuringSwitch: state.quitDuringSwitch,
  maxLiveViews: state.maxLiveViews,
  storeUpdateRejections: state.storeUpdateRejections,
  setupOpens: state.setupOpens,
  liveSetupCount: liveSetups().length,
  liveViews: liveViews().map(v => ({ url: v.webContents.getURL(), partition: v.partition, visible: v.getVisible() })),
  hostVisible: state.hosts.some(h => h.isVisible()),
  hostCount: state.hosts.filter(h => !h.isDestroyed()).length,
  themeListeners: nativeTheme.listenerCount("updated"),
  hubALoadCount: state.loadCounts.get(HUB_A) ?? 0,
  savedHub,
  connectResult,
  secondConnectResult,
  switchResult,
  seededSteps,
});
`;

async function runMainScenario(scenario: string, initialPreferences?: Record<string, unknown>, seed?: number): Promise<MainScenarioResult> {
  const dir = await mkdtemp(join(tmpdir(), "persona-main-recovery-"));
  try {
    if (initialPreferences) {
      await writeFile(join(dir, "desktop-state.json"), JSON.stringify(initialPreferences), "utf8");
    }
    const mainUrl = new URL("../src/main.js", import.meta.url).href;
    const worker = new Worker(MAIN_HARNESS_SCRIPT, {
      eval: true,
      workerData: { userData: dir, localesDir: locales, mainUrl, scenario, seed },
    });
    return await new Promise<MainScenarioResult>((resolve, reject) => {
      const timer = setTimeout(() => {
        void worker.terminate();
        reject(new Error(`Main scenario timed out: ${scenario}`));
      }, 10_000);
      worker.once("message", msg => {
        clearTimeout(timer);
        void worker.terminate();
        resolve(msg as MainScenarioResult);
      });
      worker.once("error", err => {
        clearTimeout(timer);
        reject(err);
      });
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

test("failed settings hub switch restores the previous healthy hub window with its session intact and closing settings does not quit", async () => {
  const hubA = "https://hub-a.example.test/";
  const expectedPartition = hubPartition(parseHubAddress(hubA));
  const result = await runMainScenario("switch-fail-restores-healthy-hub", { hub: hubA });
  assert.equal(result.connectResult?.ok, false, "unreachable hub B must report failure");
  assert.equal(result.quitCalls, 0, "closing settings after a failed switch must not quit Persona when previousHub is restored");
  assert.equal(result.liveViews.length, 1, "exactly one restored hub view must remain live");
  assert.equal(result.liveViews[0]?.url, hubA, "the restored view must load previousHub");
  assert.equal(result.liveViews[0]?.partition, expectedPartition, "the restored view must preserve previousHub's authenticated session partition");
  assert.equal(result.liveViews[0]?.visible, true, "the restored hub view must be foreground and visible");
  assert.equal(result.hostVisible, true, "the host window must be visible again after restoration");
  assert.equal(result.hostCount, 1, "restoration must reuse the single host window");
  assert.equal(result.themeListeners, 1, "destroyed views must clean up nativeTheme listeners");
  assert.equal(result.savedHub, hubA, "failed switch must keep previousHub saved on disk");
});

test("closing settings while a hub switch is pending restores the healthy previous hub instead of idling headless", async () => {
  const hubA = "https://hub-a.example.test/";
  const expectedPartition = hubPartition(parseHubAddress(hubA));
  const result = await runMainScenario("close-settings-while-switch-pending-restores-hub", { hub: hubA });
  assert.equal(result.connectResult?.ok, false);
  assert.equal(result.connectResult?.replaced, true, "cancelled pending switch must settle as replaced");
  assert.equal(result.quitCalls, 0, "cancelling a pending switch with a healthy previousHub must keep the app alive");
  assert.equal(result.liveSetupCount, 0);
  assert.equal(result.liveViews.length, 1, "the healthy previousHub must be reopened instead of leaving zero windows");
  assert.equal(result.liveViews[0]?.url, hubA);
  assert.equal(result.liveViews[0]?.partition, expectedPartition);
  assert.equal(result.liveViews[0]?.visible, true);
  assert.equal(result.hostVisible, true);
  assert.equal(result.themeListeners, 1, "old views must not leak nativeTheme listeners");
});

test("closing settings while previousHub restoration is still in flight lets restoration finish instead of quitting", async () => {
  const hubA = "https://hub-a.example.test/";
  const result = await runMainScenario("close-settings-during-restore-preserves-restore", { hub: hubA });
  assert.equal(result.connectResult?.ok, false);
  assert.equal(result.quitCalls, 0, "closing settings during an active previousHub restore must not abort it and quit");
  assert.equal(result.liveViews.length, 1);
  assert.equal(result.liveViews[0]?.url, hubA);
  assert.equal(result.liveViews[0]?.visible, true);
  assert.equal(result.hostVisible, true);
});

test("closing settings when the previous hub is also unreachable exits cleanly without headless idle or setup respawn", async () => {
  const hubA = "https://hub-a.example.test/";
  const result = await runMainScenario("close-settings-when-previous-hub-unreachable-quits", { hub: hubA });
  assert.equal(result.quitCalls, 1, "failed restoration after settings closes must quit instead of leaving a windowless process");
  assert.equal(result.setupOpens, 1, "failed restoration must never reopen setup in a loop");
  assert.equal(result.liveViews.length, 0);
  assert.equal(result.liveSetupCount, 0);
});

test("onboarding without a previous hub and offline recovery still quit cleanly when setup closes", async () => {
  const onboarding = await runMainScenario("onboarding-close-quits-without-restore");
  assert.equal(onboarding.connectResult?.ok, false);
  assert.equal(onboarding.quitCalls, 1, "closing onboarding after a failed connect must quit");
  assert.equal(onboarding.setupOpens, 1, "closing onboarding must not respawn setup");
  assert.equal(onboarding.liveViews.length, 0);

  const recovery = await runMainScenario("offline-recovery-pending-close-quits-without-restore", { hub: "https://hub-a.example.test/" });
  assert.equal(recovery.quitCalls, 1, "closing offline recovery during a pending switch must quit instead of restoring an unhealthy hub");
  assert.equal(recovery.setupOpens, 1, "closing offline recovery must not respawn setup");
  assert.equal(recovery.hubALoadCount, 1, "closing offline recovery must not attempt to reload an already-failed previousHub");
  assert.equal(recovery.liveViews.length, 0);
});

test("a rapid follow-up hub switch supersedes an in-flight previousHub restore without duplicate windows or listener leaks", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubC = "https://hub-c.example.test/";
  const result = await runMainScenario("rapid-switch-supersedes-pending-restore-without-duplicates", { hub: hubA });
  assert.equal(result.connectResult?.ok, false);
  assert.equal(result.secondConnectResult?.ok, true, "the follow-up valid hub switch must succeed");
  assert.equal(result.quitCalls, 0);
  assert.equal(result.liveSetupCount, 0, "settings must close after the follow-up switch succeeds");
  assert.equal(result.liveViews.length, 1, "stale restoration must be discarded so only hub C stays live");
  assert.equal(result.liveViews[0]?.url, hubC);
  assert.equal(result.liveViews[0]?.visible, true);
  assert.equal(result.themeListeners, 1, "stale restored view must clean up its listeners");
  assert.equal(result.savedHub, hubC);
});

test("persistence failure during settings hub switch rolls back and restores the healthy previous hub window", async () => {
  const hubA = "https://hub-a.example.test/";
  const expectedPartition = hubPartition(parseHubAddress(hubA));
  const result = await runMainScenario("persist-failure-restores-healthy-hub", { hub: hubA });
  assert.equal(result.storeUpdateRejections, 1, "portable persistence failure injection must reject store().update deterministically");
  assert.equal(result.connectResult?.ok, false);
  assert.equal(result.quitCalls, 0, "closing settings after a persistence failure must not quit when previousHub is restored");
  assert.equal(result.liveViews.length, 1);
  assert.equal(result.liveViews[0]?.url, hubA);
  assert.equal(result.liveViews[0]?.partition, expectedPartition, "restored view must preserve previousHub's session partition");
  assert.equal(result.liveViews[0]?.visible, true);
  assert.equal(result.savedHub, hubA);
});

test("delayed setup persistence failure does not quit or abort an active hub switch, and falls back cleanly if the new switch fails", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubC = "https://hub-c.example.test/";
  const expectedPartitionA = hubPartition(parseHubAddress(hubA));

  // 1. Setup closes while store().update(HUB_B) is pending, user starts switchHub(HUB_C), then old write rejects:
  //    app.quit() must NOT run and HUB_C must commit cleanly.
  const committed = await runMainScenario("persist-reject-while-hub-switch-active-commits-new-hub", { hub: hubA });
  assert.equal(committed.storeUpdateRejections, 1);
  assert.equal(committed.connectResult?.ok, false);
  assert.equal(committed.quitDuringSwitch, 0, "delayed persistence rejection must never call app.quit() while switchingHub is active");
  assert.equal(committed.quitCalls, 0, "active hub switch must complete without quitting Persona");
  assert.equal(committed.switchResult?.ok, true, "superseding hub switch to hub C must commit cleanly");
  const committedVisible = committed.liveViews.filter(v => v.visible);
  assert.equal(committedVisible.length, 1, "exactly one foreground hub view must be visible");
  assert.equal(committedVisible[0]?.url, hubC);
  assert.equal(committed.maxLiveViews, 1, "never show two foreground hub views simultaneously");
  assert.equal(committed.savedHub, hubC);

  // 2. Same race, except superseding switchHub(HUB_C) also fails: deferred rollback restores healthy hub A instead of idling windowless.
  const restored = await runMainScenario("persist-reject-while-hub-switch-active-then-new-switch-fails-restores-previous", { hub: hubA });
  assert.equal(restored.storeUpdateRejections, 1);
  assert.equal(restored.quitDuringSwitch, 0, "must not quit while the superseding switch is still in flight");
  assert.equal(restored.quitCalls, 0, "after the superseding switch fails, deferred rollback must restore healthy hub A");
  assert.equal(restored.switchResult?.ok, false);
  assert.equal(restored.liveViews.length, 1);
  assert.equal(restored.liveViews[0]?.url, hubA);
  assert.equal(restored.liveViews[0]?.partition, expectedPartitionA);
  assert.equal(restored.liveViews[0]?.visible, true);
  assert.equal(restored.savedHub, hubA);

  // 3. Same race from onboarding (no previousHub) when superseding switchHub(HUB_C) fails:
  //    never quits while switchingHub is true, then quits cleanly once the switch fails with zero windows left.
  const onboardingQuit = await runMainScenario("persist-reject-while-hub-switch-active-onboarding-then-fails-quits");
  assert.equal(onboardingQuit.storeUpdateRejections, 1);
  assert.equal(onboardingQuit.quitDuringSwitch, 0, "must not call app.quit() while the superseding switch is still in flight");
  assert.equal(onboardingQuit.switchResult?.ok, false);
  assert.equal(onboardingQuit.quitCalls, 1, "when no previousHub or setup window remains after the switch fails, app must quit cleanly");
  assert.equal(onboardingQuit.liveViews.length, 0);
  assert.equal(onboardingQuit.liveSetupCount, 0);
});

async function flushMicrotasks(turns = 8): Promise<void> {
  for (let i = 0; i < turns; i++) await Promise.resolve();
}

test("bounded seeded rollback FSM model: 250 random interleavings preserve single-window, generation fence, switch non-quit, partition and liveness invariants", async () => {
  const HUBS = [
    parseHubAddress("https://hub-a.example.test/"),
    parseHubAddress("https://hub-b.example.test/"),
    parseHubAddress("https://hub-c.example.test/"),
  ] as const;

  const coverage = {
    persistFailWhileSwitchingThenCommit: 0,
    persistFailWhileSwitchingThenFail: 0,
    setupCloseDuringPendingLoad: 0,
    setupCloseDuringPendingRestore: 0,
    staleRestoreSettled: 0,
    restoreSucceeded: 0,
    restoreFailedAndQuit: 0,
    beforeQuitFired: 0,
  };

  interface SimWindow {
    readonly id: number;
    readonly hub: HubAddress;
    readonly partition: string;
    destroyed: boolean;
  }

  interface SimAttempt {
    generation: number;
    readonly next: HubAddress;
    readonly previousHub: HubAddress | undefined;
    readonly previousConnectionFailed: boolean;
    persisting: boolean;
  }

  interface PendingRestore {
    readonly expectedHub: HubAddress;
    readonly expectedGeneration: number;
    settled: boolean;
    resolve: (ok: boolean) => void;
  }

  for (let seed = 1; seed <= 250; seed++) {
    const nextRand = seeded(seed);
    const hubWindow = new HubWindowLifecycle<SimWindow | undefined>();
    const liveMainWindows = new Set<SimWindow>();
    let nextWindowId = 1;

    const initialMode = seed % 3; // 0: healthy hub A, 1: offline recovery hub A, 2: onboarding
    let hub: HubAddress | undefined = initialMode === 2 ? undefined : HUBS[0];
    let savedHub: HubAddress | undefined = initialMode === 2 ? undefined : HUBS[0];
    let connectionFailed = initialMode === 1;
    let switchingHub = false;
    let quitting = false;
    let externalBeforeQuit = false;
    let quitCalls = 0;
    let quitDuringSwitch = 0;
    let setupOpen = initialMode !== 0;
    let restoringHubGeneration: number | undefined;
    let deferredSetupRollback: (() => void) | undefined;
    let activeConnection: SimAttempt | undefined;

    const createWindow = (owner: HubAddress): SimWindow => {
      const win: SimWindow = { id: nextWindowId++, hub: owner, partition: hubPartition(owner), destroyed: false };
      liveMainWindows.add(win);
      return win;
    };
    const destroyWindow = (win: SimWindow | undefined): void => {
      if (!win || win.destroyed) return;
      win.destroyed = true;
      liveMainWindows.delete(win);
      if (mainWindow === win) mainWindow = undefined;
    };

    let mainWindow: SimWindow | undefined = initialMode === 0 ? createWindow(HUBS[0]) : undefined;

    const appQuit = () => {
      if (switchingHub) quitDuringSwitch++;
      quitCalls++;
      quitting = true;
      restoringHubGeneration = undefined;
      deferredSetupRollback = undefined;
      setupOpen = false;
      for (const w of [...liveMainWindows]) destroyWindow(w);
    };

    const canRestorePreviousHub = (previousHub: HubAddress | undefined, previousConnectionFailed: boolean): previousHub is HubAddress =>
      Boolean(previousHub && !previousConnectionFailed && !quitting && !switchingHub && (!mainWindow || mainWindow.destroyed));

    const pendingRestores: PendingRestore[] = [];
    let pendingSetupLoad: {
      readonly attempt: SimAttempt;
      readonly generation: number;
      readonly target: HubAddress;
      readonly candidate: SimWindow;
      settled: boolean;
    } | undefined;
    let pendingSetupPersist: {
      readonly attempt: SimAttempt;
      readonly generation: number;
      readonly target: HubAddress;
      readonly loadedWindow: SimWindow;
      settled: boolean;
    } | undefined;

    const startRestorePreviousHub = (expectedHub: HubAddress, expectedGeneration: number) => {
      restoringHubGeneration = expectedGeneration;
      let finish!: (ok: boolean) => void;
      const entry: PendingRestore = {
        expectedHub,
        expectedGeneration,
        settled: false,
        resolve: ok => finish(ok),
      };
      pendingRestores.push(entry);
      const restorePromise = hubWindow.show(() => new Promise<SimWindow | undefined>((resolve, reject) => {
        finish = ok => {
          if (quitting || hub !== expectedHub || hubWindow.generation !== expectedGeneration) {
            resolve(undefined);
            return;
          }
          if (!ok) {
            connectionFailed = true;
            reject(new Error("ERR_CONNECTION_REFUSED"));
            return;
          }
          if (mainWindow && !mainWindow.destroyed) {
            resolve(mainWindow);
            return;
          }
          const restored = createWindow(expectedHub);
          mainWindow = restored;
          connectionFailed = false;
          resolve(restored);
        };
      }));
      void restorePromise.then(
        restored => {
          if (restoringHubGeneration === expectedGeneration) restoringHubGeneration = undefined;
          if (restored && !restored.destroyed) {
            coverage.restoreSucceeded++;
            assert.equal(restored.hub.url.href, expectedHub.url.href, `seed=${seed}: restored window hub mismatch`);
            assert.equal(restored.partition, hubPartition(expectedHub), `seed=${seed}: restored window partition mismatch`);
            return;
          }
          if (
            !quitting &&
            !switchingHub &&
            hub === expectedHub &&
            hubWindow.generation === expectedGeneration &&
            (!mainWindow || mainWindow.destroyed) &&
            !setupOpen
          ) {
            coverage.restoreFailedAndQuit++;
            quitting = true;
            appQuit();
          }
        },
        () => {
          if (restoringHubGeneration === expectedGeneration) restoringHubGeneration = undefined;
          if (
            !quitting &&
            !switchingHub &&
            hub === expectedHub &&
            hubWindow.generation === expectedGeneration &&
            (!mainWindow || mainWindow.destroyed) &&
            !setupOpen
          ) {
            coverage.restoreFailedAndQuit++;
            quitting = true;
            appQuit();
          }
        },
      );
    };

    // Real HubSwitcher driving multi-hub switches with explicit open/persist gates for interleaving.
    let pendingSwitchOpen: { target: HubConnection; resolve: () => void; reject: (err: Error) => void } | undefined;
    let pendingSwitchPersist: { target: HubConnection; resolve: () => void; reject: (err: Error) => void } | undefined;
    let stagedSwitchTarget: HubConnection | undefined;
    let persistFailedWhileSwitching = false;

    const hubSwitcher = new HubSwitcher({
      current: () => hub ? { hub, route: undefined } : undefined,
      available: () => !quitting && !setupOpen,
      confirm: () => true,
      active: value => {
        switchingHub = value;
        if (!value) {
          const rollback = deferredSetupRollback;
          deferredSetupRollback = undefined;
          if (rollback && !quitting) rollback();
        }
      },
      resolve: async target => ({ hub: target, route: undefined }),
      open: target => new Promise<void>((resolve, reject) => {
        stagedSwitchTarget = target;
        pendingSwitchOpen = { target, resolve, reject };
      }),
      persist: target => new Promise<void>((resolve, reject) => {
        pendingSwitchPersist = { target, resolve, reject };
      }),
      commit: () => {
        const target = stagedSwitchTarget;
        if (!target) throw new Error("missing staged target");
        stagedSwitchTarget = undefined;
        destroyWindow(mainWindow);
        const committed = createWindow(target.hub);
        hub = target.hub;
        savedHub = target.hub;
        mainWindow = committed;
        connectionFailed = false;
        hubWindow.replace();
        if (persistFailedWhileSwitching) {
          coverage.persistFailWhileSwitchingThenCommit++;
          persistFailedWhileSwitching = false;
        }
      },
      rollback: () => {
        stagedSwitchTarget = undefined;
        if (persistFailedWhileSwitching) {
          coverage.persistFailWhileSwitchingThenFail++;
          persistFailedWhileSwitching = false;
        }
      },
      recovery: async () => {
        destroyWindow(mainWindow);
        hubWindow.replace();
        connectionFailed = true;
        if (!quitting) setupOpen = true;
      },
      error: kind => kind,
      report: () => {},
    });

    const settleSetupLoad = (ok: boolean) => {
      const pending = pendingSetupLoad;
      if (!pending || pending.settled) return;
      pending.settled = true;
      pendingSetupLoad = undefined;
      const { attempt, generation, target, candidate } = pending;
      if (!ok) {
        destroyWindow(candidate);
        if (generation !== hubWindow.generation || hub?.url.href !== target.url.href || switchingHub) {
          if (activeConnection === attempt) activeConnection = undefined;
          return;
        }
        destroyWindow(mainWindow);
        hub = attempt.previousHub;
        connectionFailed = attempt.previousConnectionFailed;
        const restoreGeneration = hubWindow.replace();
        if (activeConnection === attempt) activeConnection = undefined;
        if (canRestorePreviousHub(attempt.previousHub, attempt.previousConnectionFailed)) {
          startRestorePreviousHub(attempt.previousHub, restoreGeneration);
        } else if (!quitting && !switchingHub && !setupOpen) {
          quitting = true;
          appQuit();
        }
        return;
      }
      if (quitting || generation !== hubWindow.generation || hub?.url.href !== target.url.href || candidate.destroyed || mainWindow !== candidate) {
        destroyWindow(candidate);
        if (activeConnection === attempt) activeConnection = undefined;
        return;
      }
      connectionFailed = false;
      attempt.persisting = true;
      pendingSetupPersist = { attempt, generation, target, loadedWindow: candidate, settled: false };
    };

    const settleSetupPersist = (ok: boolean) => {
      const pending = pendingSetupPersist;
      if (!pending || pending.settled) return;
      pending.settled = true;
      pendingSetupPersist = undefined;
      const { attempt, generation, target, loadedWindow } = pending;
      if (!ok) {
        const rollbackUnpersistedHub = () => {
          if (generation !== hubWindow.generation || hub?.url.href !== target.url.href) return;
          hub = attempt.previousHub;
          connectionFailed = attempt.previousConnectionFailed;
          const restoreGeneration = hubWindow.replace();
          destroyWindow(mainWindow);
          if (canRestorePreviousHub(attempt.previousHub, attempt.previousConnectionFailed)) {
            startRestorePreviousHub(attempt.previousHub, restoreGeneration);
          } else if (!quitting && !switchingHub && !setupOpen) {
            quitting = true;
            appQuit();
          }
        };
        if (generation === hubWindow.generation && hub?.url.href === target.url.href) {
          if (switchingHub) {
            persistFailedWhileSwitching = true;
            deferredSetupRollback = rollbackUnpersistedHub;
          } else {
            rollbackUnpersistedHub();
          }
        }
        if (activeConnection === attempt) activeConnection = undefined;
        return;
      }
      savedHub = target;
      if (generation !== hubWindow.generation || hub?.url.href !== target.url.href || loadedWindow !== mainWindow || loadedWindow.destroyed) {
        if (activeConnection === attempt) activeConnection = undefined;
        return;
      }
      if (activeConnection === attempt) activeConnection = undefined;
      setupOpen = false;
    };

    const closeSetup = () => {
      if (!setupOpen) return;
      setupOpen = false;
      if (quitting) return;
      const attempt = activeConnection;
      if (attempt && !attempt.persisting) {
        coverage.setupCloseDuringPendingLoad++;
        activeConnection = undefined;
        const currentGeneration = attempt.generation === hubWindow.generation;
        const currentOwner = hub === attempt.next || hub === attempt.previousHub;
        if (currentGeneration && currentOwner && !switchingHub) {
          hub = attempt.previousHub;
          connectionFailed = attempt.previousConnectionFailed;
          const restoreGeneration = hubWindow.replace();
          destroyWindow(mainWindow);
          if (canRestorePreviousHub(attempt.previousHub, attempt.previousConnectionFailed)) {
            startRestorePreviousHub(attempt.previousHub, restoreGeneration);
            return;
          }
        }
        if (switchingHub || (hubWindow.pending && restoringHubGeneration === hubWindow.generation)) return;
        if (!mainWindow || mainWindow.destroyed) {
          quitting = true;
          appQuit();
        }
        return;
      }
      if (hubWindow.pending) {
        if (switchingHub || restoringHubGeneration === hubWindow.generation) {
          if (restoringHubGeneration === hubWindow.generation) coverage.setupCloseDuringPendingRestore++;
          return;
        }
        hubWindow.replace();
        destroyWindow(mainWindow);
        quitting = true;
        appQuit();
        return;
      }
      if (!switchingHub && (!mainWindow || mainWindow.destroyed)) {
        quitting = true;
        appQuit();
      }
    };

    const assertStepInvariants = (label: string) => {
      assert.equal(quitDuringSwitch, 0, `seed=${seed} (${label}): app.quit() called while switchingHub === true`);
      assert.ok(liveMainWindows.size <= 1, `seed=${seed} (${label}): duplicate live main windows (${liveMainWindows.size})`);
      if (mainWindow && !mainWindow.destroyed) {
        assert.equal(mainWindow.partition, hubPartition(mainWindow.hub), `seed=${seed} (${label}): mainWindow partition drifted`);
      }
    };

    const steps = 20;
    for (let step = 0; step < steps && !quitting; step++) {
      const action = nextRand(11);
      const prevQuitCalls = quitCalls;
      const wasSwitching = switchingHub;

      if (action === 0) {
        // Open settings/setup if not switching
        if (!switchingHub && !quitting) setupOpen = true;
      } else if (action === 1 || action === 2) {
        // Start setup switch (also exercises superseding an in-flight restore)
        if (setupOpen && !switchingHub && !pendingSetupLoad && !pendingSetupPersist) {
          const target = HUBS[1 + nextRand(2)]!;
          const previousHub = hub;
          const previousConnectionFailed = connectionFailed;
          destroyWindow(mainWindow);
          const generation = hubWindow.replace();
          hub = target;
          const attempt: SimAttempt = { generation, next: target, previousHub, previousConnectionFailed, persisting: false };
          activeConnection = attempt;
          const candidate = createWindow(target);
          mainWindow = candidate;
          pendingSetupLoad = { attempt, generation, target, candidate, settled: false };
        }
      } else if (action === 3) {
        // Setup load succeeds or fails
        if (pendingSetupLoad) settleSetupLoad(nextRand(2) === 0);
      } else if (action === 4) {
        // Setup persist succeeds or fails
        if (pendingSetupPersist) settleSetupPersist(nextRand(3) === 0);
      } else if (action === 5) {
        // Close setup
        closeSetup();
      } else if (action === 6) {
        // Settle a pending restore (including stale/expired restoringHubGeneration!)
        const activeRestores = pendingRestores.filter(r => !r.settled);
        if (activeRestores.length > 0) {
          const picked = activeRestores[nextRand(activeRestores.length)]!;
          const isStale = picked.expectedGeneration !== hubWindow.generation || hub !== picked.expectedHub;
          const beforeWin = mainWindow;
          const beforeHub = hub;
          const beforeGen = hubWindow.generation;
          const beforeQuit = quitCalls;
          picked.settled = true;
          picked.resolve(nextRand(2) === 0);
          await flushMicrotasks();
          if (isStale) {
            coverage.staleRestoreSettled++;
            assert.equal(mainWindow, beforeWin, `seed=${seed} step=${step}: stale restore clobbered mainWindow`);
            assert.equal(hub, beforeHub, `seed=${seed} step=${step}: stale restore clobbered hub`);
            assert.equal(hubWindow.generation, beforeGen, `seed=${seed} step=${step}: stale restore changed generation`);
            assert.equal(quitCalls, beforeQuit, `seed=${seed} step=${step}: stale restore triggered quit`);
          }
        }
      } else if (action === 7 || action === 8) {
        // Start multi-hub HubSwitcher when setup is closed and a usable main window exists (including while setup persist is pending!)
        if (!setupOpen && !switchingHub && mainWindow && !mainWindow.destroyed && hub) {
          const target = HUBS.find(candidate => candidate.url.href !== hub!.url.href) ?? HUBS[2];
          void hubSwitcher.switchHub(target.url.href);
          await flushMicrotasks();
        }
      } else if (action === 9) {
        // Advance in-flight HubSwitcher open or persist
        if (pendingSwitchOpen) {
          const currentOpen = pendingSwitchOpen;
          pendingSwitchOpen = undefined;
          if (nextRand(2) === 0) currentOpen.resolve();
          else currentOpen.reject(new Error("ERR_CONNECTION_REFUSED"));
          await flushMicrotasks();
        } else if (pendingSwitchPersist) {
          const currentPersist = pendingSwitchPersist;
          pendingSwitchPersist = undefined;
          if (nextRand(2) === 0) currentPersist.resolve();
          else currentPersist.reject(new Error("EIO: switch persist failed"));
          await flushMicrotasks();
        }
      } else if (action === 10) {
        // Occasional before-quit event (3% of total steps)
        if (nextRand(3) === 0) {
          coverage.beforeQuitFired++;
          externalBeforeQuit = true;
          quitting = true;
          restoringHubGeneration = undefined;
          deferredSetupRollback = undefined;
          setupOpen = false;
          for (const w of [...liveMainWindows]) destroyWindow(w);
        }
      }

      if (wasSwitching && switchingHub) {
        assert.equal(quitCalls, prevQuitCalls, `seed=${seed} step=${step}: quitCalls incremented during active hub switch`);
      }
      assertStepInvariants(`step=${step}`);
    }

    // Drain all remaining in-flight operations to quiescence and close setup so liveness invariant can be checked.
    let guard = 0;
    while (guard++ < 40) {
      if (pendingSetupLoad) { settleSetupLoad(nextRand(2) === 0); continue; }
      if (pendingSetupPersist) { settleSetupPersist(nextRand(2) === 0); continue; }
      if (pendingSwitchOpen) {
        const currentOpen = pendingSwitchOpen;
        pendingSwitchOpen = undefined;
        if (nextRand(2) === 0) currentOpen.resolve();
        else currentOpen.reject(new Error("ERR_CONNECTION_REFUSED"));
        await flushMicrotasks();
        continue;
      }
      if (pendingSwitchPersist) {
        const currentPersist = pendingSwitchPersist;
        pendingSwitchPersist = undefined;
        if (nextRand(2) === 0) currentPersist.resolve();
        else currentPersist.reject(new Error("EIO: switch persist failed"));
        await flushMicrotasks();
        continue;
      }
      const nextRestore = pendingRestores.find(r => !r.settled);
      if (nextRestore) {
        nextRestore.settled = true;
        nextRestore.resolve(nextRand(2) === 0);
        await flushMicrotasks();
        continue;
      }
      if (setupOpen && !quitting) {
        closeSetup();
        await flushMicrotasks();
        continue;
      }
      break;
    }
    await flushMicrotasks();

    assertStepInvariants("quiescent");
    assert.equal(switchingHub, false, `seed=${seed}: switchingHub wedged true at quiescence`);
    assert.equal(restoringHubGeneration, undefined, `seed=${seed}: restoringHubGeneration leaked at quiescence`);
    assert.equal(deferredSetupRollback, undefined, `seed=${seed}: deferredSetupRollback leaked at quiescence`);
    if (liveMainWindows.size === 0 && !setupOpen) {
      assert.equal(quitting, true, `seed=${seed}: windowless zombie state with quitting=false`);
      if (!externalBeforeQuit) {
        assert.ok(quitCalls >= 1, `seed=${seed}: windowless quiescent state must invoke app.quit()`);
      }
    }
    if (!quitting) {
      assert.equal(liveMainWindows.size, 1, `seed=${seed}: non-quitting quiescent app must have one healthy main window`);
      assert.ok(mainWindow && !mainWindow.destroyed, `seed=${seed}: missing mainWindow`);
      assert.equal(mainWindow.partition, hubPartition(mainWindow.hub), `seed=${seed}: final partition mismatch`);
      assert.equal(savedHub?.url.href, hub?.url.href, `seed=${seed}: live hub drifted from saved hub`);
    }
  }

  // Non-vacuity gates: prove every critical interleaving class was exercised across the 250 seeds.
  assert.ok(coverage.persistFailWhileSwitchingThenCommit > 0, `expected persistFailWhileSwitchingThenCommit > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.persistFailWhileSwitchingThenFail > 0, `expected persistFailWhileSwitchingThenFail > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.setupCloseDuringPendingLoad > 0, `expected setupCloseDuringPendingLoad > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.setupCloseDuringPendingRestore > 0, `expected setupCloseDuringPendingRestore > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.staleRestoreSettled > 0, `expected staleRestoreSettled > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.restoreSucceeded > 0, `expected restoreSucceeded > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.restoreFailedAndQuit > 0, `expected restoreFailedAndQuit > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.beforeQuitFired > 0, `expected beforeQuitFired > 0, got ${JSON.stringify(coverage)}`);
});

test("bounded seeded real-main interleavings preserve all rollback FSM invariants", async () => {
  const hubA = "https://hub-a.example.test/";
  let sawActiveSwitchCommit = 0;
  let sawActiveSwitchFallback = 0;
  let sawCleanQuit = 0;
  let sawHealthyLiveHub = 0;

  for (let seed = 1; seed <= 16; seed++) {
    const initialPrefs = seed % 3 === 2 ? undefined : { hub: hubA };
    const result = await runMainScenario("seeded-fsm-interleaving", initialPrefs, seed);
    const visibleViews = result.liveViews.filter(v => v.visible);

    assert.equal(result.quitDuringSwitch, 0, `seed=${seed}: real main.ts called app.quit() while switchingHub was active`);
    assert.ok(result.maxLiveViews <= 1, `seed=${seed}: real main.ts showed duplicate foreground hub views (${result.maxLiveViews})`);
    assert.ok(visibleViews.length <= 1, `seed=${seed}: more than one foreground hub view alive (${visibleViews.length})`);
    assert.equal(result.themeListeners, result.liveViews.length, `seed=${seed}: nativeTheme listener leak`);

    if (visibleViews.length === 1) {
      sawHealthyLiveHub++;
      const active = visibleViews[0]!;
      assert.equal(active.partition, hubPartition(parseHubAddress(active.url)), `seed=${seed}: restored/live view lost its hubPartition`);
      assert.equal(result.savedHub, active.url, `seed=${seed}: savedHub drifted from active foreground hub`);
      assert.equal(result.quitCalls, 0, `seed=${seed}: live foreground hub should not have called app.quit()`);
    } else if (result.liveSetupCount === 0) {
      sawCleanQuit++;
      assert.ok(result.quitCalls >= 1, `seed=${seed}: windowless real main.ts must quit cleanly instead of idling headless`);
    }

    if (result.switchResult?.ok === true) sawActiveSwitchCommit++;
    if (result.switchResult?.ok === false) sawActiveSwitchFallback++;
  }

  assert.ok(sawHealthyLiveHub > 0, "real-main seeded suite must exercise healthy surviving/restored hubs");
  assert.ok(sawCleanQuit > 0, "real-main seeded suite must exercise clean windowless quits");
  assert.ok(sawActiveSwitchCommit + sawActiveSwitchFallback > 0, "real-main seeded suite must exercise persist-fail + active-switch races");
});
