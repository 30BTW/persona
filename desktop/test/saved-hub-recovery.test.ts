import { toHubGroup } from "../src/hub-group.js";
import assert from "node:assert/strict";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { Worker } from "node:worker_threads";
import { HubSwitcher, type HubConnection } from "../src/hub-switch.js";
import { HubWindowLifecycle } from "../src/hub-window-lifecycle.js";
import { DesktopIPCOwner } from "../src/ipc-owner.js";
import type { HubGroup } from "../src/hub-group.js";
import { hubPartition } from "../src/sessions.js";
import { loadStrings } from "../src/strings.js";
import { parseHubAddress, type HubAddress } from "../src/urls.js";
import { seeded } from "./seeded.js";
import { makeSelfSignedCert } from "./self-signed-cert.js";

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
  assert.match(ready, /flushPendingDeepLink\(\)/, "the existing ready-to-show path must deliver the queued link after Retry");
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

interface SavedRouteSnapshot {
  readonly primary: string;
  readonly hubId?: string;
  readonly alt?: readonly string[];
  readonly via?: readonly string[];
}

interface MainScenarioHealthEntry {
  readonly status?: number;
  readonly body: unknown;
}

interface MainScenarioOptions {
  readonly connectInput?: string;
  readonly followUpInput?: string;
  readonly healthMap?: Readonly<Record<string, MainScenarioHealthEntry>>;
  readonly switchHealthAfterStartup?: Readonly<Record<string, MainScenarioHealthEntry | null>>;
  readonly failInitialLoad?: boolean;
  readonly report?: unknown;
  readonly laterReport?: unknown;
  readonly acceptQuestions?: boolean;
  readonly certificate?: string;
  readonly keyFromSettings?: boolean;
  readonly linkedPartition?: string;
  readonly targetURL?: string;
  readonly mismatchURL?: string;
  readonly firstPartition?: string;
  readonly knownLink?: string;
  readonly newLink?: string;
  readonly links?: readonly string[];
  readonly otherHub?: string;
}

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
  readonly hubBLoadCount: number;
  readonly savedHub: string | undefined;
  readonly savedHubRoute: SavedRouteSnapshot | undefined;
  readonly connectHealthRequests: readonly string[];
  readonly healthRequests: readonly string[];
  readonly connectResult?: Record<string, unknown>;
  readonly secondConnectResult?: Record<string, unknown>;
  readonly switchResult?: Record<string, unknown>;
  readonly seededSteps?: number;
  readonly groupSteps?: Record<string, unknown>;
}

const MAIN_HARNESS_SCRIPT = `
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import { mkdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { parentPort, workerData } from "node:worker_threads";

const { userData, localesDir, mainUrl, scenario, seed, options } = workerData;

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
    await waitForActivity(Math.min(25, Math.max(1, deadline - Date.now())));
  }
  throw new Error("Timed out waiting for: " + label);
}

const activityWaiters = new Set();
function noteActivity() {
  state.asyncActivitySeq++;
  for (const wake of activityWaiters) wake();
  activityWaiters.clear();
}

function waitForActivity(maxMs) {
  return new Promise(resolve => {
    let settled = false;
    const done = () => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      activityWaiters.delete(done);
      resolve();
    };
    const timer = setTimeout(done, maxMs);
    activityWaiters.add(done);
  });
}

async function flushTurn() {
  for (let i = 0; i < 6; i++) await Promise.resolve();
  await new Promise(resolve => setImmediate(resolve));
  for (let i = 0; i < 6; i++) await Promise.resolve();
}

const groupSteps = {};

function activeAsyncOps() {
  return (
    state.inFlightStoreReads +
    state.inFlightStoreWrites +
    state.inFlightLoads +
    state.inFlightSessionCloses
  );
}

async function waitForQuiescence(label, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs;
  let stableTurns = 0;
  let lastSeq = state.asyncActivitySeq;
  while (Date.now() < deadline) {
    if (state.startupErrors.length) {
      throw new Error("Startup error while waiting for quiescence (" + label + "): " + state.startupErrors.join(" | "));
    }
    await flushTurn();
    const seq = state.asyncActivitySeq;
    if (activeAsyncOps() === 0 && seq === lastSeq) {
      stableTurns++;
      if (stableTurns >= 3) return;
    } else {
      stableTurns = 0;
      lastSeq = seq;
      if (activeAsyncOps() > 0) {
        await waitForActivity(Math.min(25, Math.max(1, deadline - Date.now())));
      }
    }
  }
  throw new Error(
    "Timed out waiting for quiescence (" + label + "): " +
    JSON.stringify({
      reads: state.inFlightStoreReads,
      writes: state.inFlightStoreWrites,
      loads: state.inFlightLoads,
      closes: state.inFlightSessionCloses,
    })
  );
}

const state = {
  clearedStorage: [], questions: [],
  quitCalls: 0,
  quitDuringSwitch: 0,
  activeSwitchCount: 0,
  maxLiveViews: 0,
  storeUpdateRejections: 0,
  storeReadHook: null,
  storeUpdateHook: null,
  inFlightStoreReads: 0,
  inFlightStoreWrites: 0,
  inFlightLoads: 0,
  inFlightSessionCloses: 0,
  asyncActivitySeq: 0,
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
      onBeforeRequest(listener) { ses.requestFilter = listener; },
      onErrorOccurred() {},
    },
    setCertificateVerifyProc() {},
    setPermissionRequestHandler() {},
    setPermissionCheckHandler() {},
    setDisplayMediaRequestHandler() {},
    async clearStorageData(options) { state.clearedStorage.push([key, options?.storages]); },
    async closeAllConnections() {
      state.inFlightSessionCloses++;
      noteActivity();
      try {
        await Promise.resolve();
      } finally {
        state.inFlightSessionCloses--;
        noteActivity();
      }
    },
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
    state.inFlightLoads++;
    noteActivity();
    try {
      const handler = state.loadBehavior.get(url);
      if (typeof handler === "function") {
        await handler(count, this);
      }
      if (this._destroyed) throw new Error("ERR_ABORTED");
      this._url = url;
      this.emit("did-navigate", {}, url);
      this.emit("did-finish-load");
    } finally {
      this._loading = false;
      state.inFlightLoads--;
      noteActivity();
    }
  }
  close() {
    if (this._destroyed) return;
    this._destroyed = true;
    noteActivity();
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
  setVisible(value) { this._visible = Boolean(value); recordLiveViewCount(); noteActivity(); }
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
    state.inFlightLoads++;
    noteActivity();
    try {
      this.webContents._url = url;
      this.emit("ready-to-show");
    } finally {
      state.inFlightLoads--;
      noteActivity();
    }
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
    noteActivity();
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
  noteActivity();
  const event = { defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  app.emit("before-quit", event);
  if (!event.defaultPrevented) {
    for (const w of state.setupWindows) if (!w.isDestroyed()) w.destroy();
    for (const h of state.hosts) if (!h.isDestroyed()) h.destroy();
  }
  noteActivity();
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
  safeStorage: { isEncryptionAvailable: () => true, getSelectedStorageBackend: () => "keychain", encryptString: text => Buffer.from(text, "utf8").map(byte => byte ^ 0x5a), decryptString: sealed => Buffer.from(sealed.map(byte => byte ^ 0x5a)).toString("utf8") },
  shell: { openExternal: async () => {} },
  powerMonitor: Object.assign(new EventEmitter(), { getSystemIdleTime: () => 0 }),
  powerSaveBlocker: { start: () => 1, stop() {}, isStarted: () => false },
  Notification: Object.assign(class FakeNotification extends EventEmitter { show() {} close() {} }, { isSupported: () => true }),
  dialog: { showMessageBox: async (...args) => { state.questions.push(args.at(-1)); return { response: options?.acceptQuestions ? 0 : 1 }; }, showMessageBoxSync: () => 1, showErrorBox(title, content) { state.startupErrors.push(title + ": " + content); } },
  desktopCapturer: { getSources: async () => [] },
  clipboard: { writeText() {} },
  crashReporter: { start() {} },
  session: { fromPartition: makeSession },
  webContents: { getAllWebContents: () => [] },
};

const activeHealthMap = options?.healthMap ? { ...options.healthMap } : undefined;
const healthRequests = [];
let connectHealthRequests = [];

const httpsStub = {
  request(urlObj) {
    const req = new EventEmitter();
    const href = typeof urlObj === "string" ? urlObj : urlObj.href;
    healthRequests.push(href);
    let destroyed = false;
    req.destroy = () => { destroyed = true; };
    req.end = () => {
      const entry = activeHealthMap?.[href];
      queueMicrotask(() => {
        if (destroyed) return;
        if (!entry) {
          req.emit("error", Object.assign(new Error("ERR_CONNECTION_REFUSED"), { code: "ERR_CONNECTION_REFUSED" }));
          return;
        }
        const socket = Object.assign(new EventEmitter(), {
          authorized: !options?.certificate,
          getPeerCertificate: () => ({ raw: Buffer.from(options?.certificate ?? "", "base64") }),
        });
        req.emit("socket", socket);
        socket.emit("secureConnect");
        const res = new EventEmitter();
        res.statusCode = entry.status ?? 200;
        res.destroy = () => {};
        req.emit("response", res);
        res.emit("data", Buffer.from(JSON.stringify(entry.body), "utf8"));
        res.emit("end");
      });
    };
    return req;
  },
};

globalThis.__ELECTRON_STUB__ = electronStub;
globalThis.__HTTPS_STUB__ = httpsStub;
globalThis.__LOCALES_DIR__ = localesDir;

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === "electron") return { url: "stub:electron", shortCircuit: true };
    if (specifier === "electron-updater") return { url: "stub:electron-updater", shortCircuit: true };
    if (activeHealthMap && specifier === "node:https") return { url: "stub:https", shortCircuit: true };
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
    if (url === "stub:https") {
      return { format: "module", source: "export const request = globalThis.__HTTPS_STUB__.request; export default globalThis.__HTTPS_STUB__;", shortCircuit: true };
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
const originalStoreRead = storeModule.JSONStore.prototype.read;
storeModule.JSONStore.prototype.read = async function patchedStoreRead() {
  state.inFlightStoreReads++;
  noteActivity();
  try {
    if (typeof state.storeReadHook === "function") {
      return await state.storeReadHook(() => originalStoreRead.call(this));
    }
    return await originalStoreRead.call(this);
  } finally {
    state.inFlightStoreReads--;
    noteActivity();
  }
};
const originalStoreUpdate = storeModule.JSONStore.prototype.update;
storeModule.JSONStore.prototype.update = async function patchedStoreUpdate(patch) {
  state.inFlightStoreWrites++;
  noteActivity();
  try {
    if (typeof state.storeUpdateHook === "function") {
      return await state.storeUpdateHook(patch, () => originalStoreUpdate.call(this, patch));
    }
    return await originalStoreUpdate.call(this, patch);
  } finally {
    state.inFlightStoreWrites--;
    noteActivity();
  }
};

const HUB_A = "https://hub-a.example.test/";
const HUB_B = "https://hub-b.example.test/";
const HUB_C = "https://hub-c.example.test/";

let connectResult;
let secondConnectResult;
let switchResult;
let seededSteps;

const hasVisibleHub = url => liveViews().some(v => v.webContents.getURL() === url && v.getVisible());

if (scenario === "switch-fail-restores-healthy-hub" || scenario === "switch-fail-restores-healthy-hub-with-slow-store-read") {
  if (scenario === "switch-fail-restores-healthy-hub-with-slow-store-read") {
    let readCount = 0;
    state.storeReadHook = async proceed => {
      readCount++;
      // Delay the restore-time store().read() well past the legacy 60 ms + 60 ms fixed pauses to prove waitFor + quiescence waits for lifecycle completion.
      if (readCount >= 3) await new Promise(resolve => setTimeout(resolve, 180));
      return proceed();
    };
  }
  state.loadBehavior.set(HUB_B, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  connectResult = await invokeHubSet(setup, HUB_B);
  await waitFor(() => hasVisibleHub(HUB_A), "hub A restored after hub B load failure");
  setup.close();
  await waitFor(() => liveSetups().length === 0, "settings closed");
  await waitForQuiescence(scenario);
} else if (scenario === "close-settings-while-switch-pending-restores-hub") {
  const hubBDeferred = deferred();
  state.loadBehavior.set(HUB_B, async () => { await hubBDeferred.promise; });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  const connectPromise = invokeHubSet(setup, HUB_B);
  await waitFor(() => (state.loadCounts.get(HUB_B) ?? 0) === 1 && initialView.webContents.isDestroyed(), "hub B load started and hub A destroyed");
  setup.close();
  // Resolve the cancelled hub B load AFTER setup closed; it must not hijack or duplicate the restored hub A window.
  hubBDeferred.resolve();
  connectResult = await connectPromise;
  await waitFor(() => hasVisibleHub(HUB_A), "hub A restored after cancelled pending switch");
  await waitForQuiescence(scenario);
} else if (scenario === "close-settings-during-restore-preserves-restore") {
  const hubARestoreDeferred = deferred();
  state.loadBehavior.set(HUB_A, async count => {
    if (count >= 2) await hubARestoreDeferred.promise;
  });
  state.loadBehavior.set(HUB_B, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  connectResult = await invokeHubSet(setup, HUB_B);
  await waitFor(() => (state.loadCounts.get(HUB_A) ?? 0) === 2, "hub A restore load in flight");
  // Close settings BEFORE Hub A restoration finishes loading
  setup.close();
  await waitFor(() => liveSetups().length === 0, "settings closed during restore");
  await flushTurn();
  hubARestoreDeferred.resolve();
  await waitFor(() => hasVisibleHub(HUB_A), "hub A restore completed after settings closed");
  await waitForQuiescence(scenario);
} else if (scenario === "close-settings-when-previous-hub-unreachable-quits") {
  const hubBDeferred = deferred();
  state.loadBehavior.set(HUB_A, async count => {
    if (count >= 2) throw new Error("ERR_CONNECTION_REFUSED");
  });
  state.loadBehavior.set(HUB_B, async () => { await hubBDeferred.promise; });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  const connectPromise = invokeHubSet(setup, HUB_B);
  await waitFor(() => (state.loadCounts.get(HUB_B) ?? 0) === 1 && initialView.webContents.isDestroyed(), "hub B pending");
  setup.close();
  hubBDeferred.reject(new Error("ERR_ABORTED"));
  connectResult = await connectPromise;
  await waitFor(() => state.quitCalls > 0, "app.quit after unreachable hub A restore failed");
  await waitForQuiescence(scenario);
} else if (scenario === "onboarding-close-quits-without-restore") {
  state.loadBehavior.set(HUB_B, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  await import(mainUrl);
  const setup = await waitFor(() => liveSetups()[0], "onboarding setup open");
  await waitForQuiescence("onboarding startup");
  connectResult = await invokeHubSet(setup, HUB_B);
  await waitForQuiescence("onboarding failed connect settled");
  setup.close();
  await waitFor(() => state.quitCalls > 0, "app.quit after onboarding closed");
  await waitForQuiescence(scenario);
} else if (scenario === "offline-recovery-pending-close-quits-without-restore") {
  const hubBDeferred = deferred();
  state.loadBehavior.set(HUB_A, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  state.loadBehavior.set(HUB_B, async () => { await hubBDeferred.promise; });
  await import(mainUrl);
  const setup = await waitFor(() => liveSetups()[0], "recovery setup open");
  await waitForQuiescence("offline recovery startup");
  const connectPromise = invokeHubSet(setup, HUB_B);
  await waitFor(() => (state.loadCounts.get(HUB_B) ?? 0) === 1, "hub B pending");
  setup.close();
  hubBDeferred.reject(new Error("ERR_ABORTED"));
  connectResult = await connectPromise;
  await waitFor(() => state.quitCalls > 0, "app.quit after offline recovery closed");
  await waitForQuiescence(scenario);
} else if (scenario === "rapid-switch-supersedes-pending-restore-without-duplicates") {
  const hubARestoreDeferred = deferred();
  state.loadBehavior.set(HUB_A, async count => {
    if (count >= 2) await hubARestoreDeferred.promise;
  });
  state.loadBehavior.set(HUB_B, async () => { throw new Error("ERR_CONNECTION_REFUSED"); });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  connectResult = await invokeHubSet(setup, HUB_B);
  await waitFor(() => (state.loadCounts.get(HUB_A) ?? 0) === 2, "hub A restore started");
  secondConnectResult = await invokeHubSet(setup, HUB_C);
  hubARestoreDeferred.resolve();
  await waitFor(() => hasVisibleHub(HUB_C) && liveSetups().length === 0, "hub C active and settings closed");
  await waitForQuiescence(scenario);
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
  await waitForQuiescence("initial hub A startup");
  openSettingsFromHub(initialView);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  connectResult = await invokeHubSet(setup, HUB_B);
  await waitFor(() => hasVisibleHub(HUB_A), "hub A restored after persistence failure");
  setup.close();
  await waitFor(() => liveSetups().length === 0, "settings closed");
  await waitForQuiescence(scenario);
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
  await waitForQuiescence("initial hub A startup");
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
  await flushTurn();
  state.activeSwitchCount--;
  hubCLoadDeferred.resolve();
  switchResult = await switchPromise;
  await waitFor(() => hasVisibleHub(HUB_C), "hub C committed");
  await waitForQuiescence(scenario);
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
  await waitForQuiescence("initial hub A startup");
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
  await flushTurn();
  // Now the superseding switch to hub C also fails; deferred rollback must restore healthy hub A.
  state.activeSwitchCount--;
  hubCLoadDeferred.reject(new Error("ERR_CONNECTION_REFUSED"));
  switchResult = await switchPromise;
  await waitFor(() => hasVisibleHub(HUB_A), "hub A restored by deferred rollback");
  await waitForQuiescence(scenario);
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
  await waitForQuiescence("onboarding startup");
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
  await flushTurn();
  // Superseding switch fails too and there is no previousHub or setup window: must quit cleanly without headless zombie.
  state.activeSwitchCount--;
  hubCLoadDeferred.reject(new Error("ERR_CONNECTION_REFUSED"));
  switchResult = await switchPromise;
  await waitFor(() => state.quitCalls > 0, "app.quit after onboarding deferred rollback");
  await waitForQuiescence(scenario);
} else if (
  scenario === "sequential-same-hub-retry-succeeds-supersedes-stale-deferred-rollback" ||
  scenario === "sequential-same-hub-retry-newer-succeeds-before-older-fails" ||
  scenario === "sequential-same-hub-retry-both-fail-restores-last-persisted-primary" ||
  scenario === "sequential-same-hub-retry-older-succeeds-newer-fails-keeps-persisted-hub" ||
  scenario === "sequential-same-hub-retry-newer-fails-then-older-succeeds-keeps-persisted-hub" ||
  scenario === "sequential-same-hub-retry-older-fails-before-switch-fails-then-newer-succeeds"
) {
  const persistB1 = deferred();
  const persistB2 = deferred();
  const hubCLoadDeferred = deferred();
  let persistBCount = 0;
  state.storeUpdateHook = async (patch, proceed) => {
    if (patch?.hub === HUB_B) {
      persistBCount++;
      const gate = persistBCount === 1 ? persistB1 : persistB2;
      await gate.promise;
    }
    return proceed();
  };
  state.loadBehavior.set(HUB_C, async () => { await hubCLoadDeferred.promise; });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");

  // Settings #1 connects to HUB_B (generation 2); its store().update(HUB_B) remains pending.
  openSettingsFromHub(initialView);
  const setup1 = await waitFor(() => liveSetups()[0], "first settings open");
  const connect1Promise = invokeHubSet(setup1, HUB_B);
  await waitFor(() => persistBCount === 1 && liveViews().some(v => v.webContents.getURL() === HUB_B), "first hub B persist pending");
  setup1.close();
  await waitFor(() => liveSetups().length === 0, "first settings closed");

  // Settings #2 retries the same HUB_B (keeps the same hub-window generation!) while attempt #1's save is still pending.
  const hubBView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_B), "usable hub B view");
  openSettingsFromHub(hubBView);
  const setup2 = await waitFor(() => liveSetups()[0], "second settings open");
  const connect2Promise = invokeHubSet(setup2, HUB_B);
  await waitFor(() => persistBCount === 2, "second hub B persist pending");
  setup2.close();
  await waitFor(() => liveSetups().length === 0, "second settings closed");

  // Multi-hub switch to HUB_C starts while both same-generation saves are pending.
  state.activeSwitchCount++;
  const switchPromise = invokeSwitchHub(hubBView, HUB_C);
  await waitFor(() => (state.loadCounts.get(HUB_C) ?? 0) === 1, "hub C switch active");

  if (scenario === "sequential-same-hub-retry-succeeds-supersedes-stale-deferred-rollback") {
    state.storeUpdateRejections++;
    persistB1.reject(new Error("EIO: older attempt failed"));
    connectResult = await connect1Promise;
    await flushTurn();
    persistB2.resolve();
    secondConnectResult = await connect2Promise;
    await flushTurn();
  } else if (scenario === "sequential-same-hub-retry-newer-succeeds-before-older-fails") {
    persistB2.resolve();
    secondConnectResult = await connect2Promise;
    await flushTurn();
    state.storeUpdateRejections++;
    persistB1.reject(new Error("EIO: stale older attempt failed after newer save succeeded"));
    connectResult = await connect1Promise;
    await flushTurn();
  } else if (scenario === "sequential-same-hub-retry-both-fail-restores-last-persisted-primary") {
    state.storeUpdateRejections++;
    persistB1.reject(new Error("EIO: first attempt failed"));
    connectResult = await connect1Promise;
    await flushTurn();
    state.storeUpdateRejections++;
    persistB2.reject(new Error("EIO: second attempt failed"));
    secondConnectResult = await connect2Promise;
    await flushTurn();
  } else if (scenario === "sequential-same-hub-retry-older-succeeds-newer-fails-keeps-persisted-hub") {
    persistB1.resolve();
    connectResult = await connect1Promise;
    await flushTurn();
    state.storeUpdateRejections++;
    persistB2.reject(new Error("EIO: second attempt failed after first already persisted"));
    secondConnectResult = await connect2Promise;
    await flushTurn();
  } else if (scenario === "sequential-same-hub-retry-newer-fails-then-older-succeeds-keeps-persisted-hub") {
    state.storeUpdateRejections++;
    persistB2.reject(new Error("EIO: newer attempt failed first during active switch"));
    secondConnectResult = await connect2Promise;
    await flushTurn();
    persistB1.resolve();
    connectResult = await connect1Promise;
    await flushTurn();
  } else {
    // Older attempt rejects during active switch, switch fails while newer attempt is STILL pending, then newer attempt succeeds.
    state.storeUpdateRejections++;
    persistB1.reject(new Error("EIO: older attempt failed while newer save still pending"));
    connectResult = await connect1Promise;
    await flushTurn();
    state.activeSwitchCount--;
    hubCLoadDeferred.reject(new Error("ERR_CONNECTION_REFUSED"));
    switchResult = await switchPromise;
    await flushTurn();
    persistB2.resolve();
    secondConnectResult = await connect2Promise;
    await waitForQuiescence(scenario);
    await waitFor(() => liveViews().some(v => v.getVisible()) || state.quitCalls > 0, "visible hub or quit after late newer save");
    await waitForQuiescence(scenario + " final");
  }

  if (scenario !== "sequential-same-hub-retry-older-fails-before-switch-fails-then-newer-succeeds") {
    // Multi-hub switch to HUB_C fails without committing.
    state.activeSwitchCount--;
    hubCLoadDeferred.reject(new Error("ERR_CONNECTION_REFUSED"));
    switchResult = await switchPromise;
    await waitForQuiescence(scenario);
    await waitFor(() => liveViews().some(v => v.getVisible()) || state.quitCalls > 0, "visible hub or quit after switch failure");
    await waitForQuiescence(scenario + " final");
  }
} else if (
  scenario === "cross-gen-retry-new-load-fails-then-old-persist-fails-restores-persisted-hub" ||
  scenario === "cross-gen-retry-new-load-fails-then-old-persist-succeeds-reconciles-to-persisted-hub" ||
  scenario === "cross-gen-retry-old-persist-succeeds-before-new-load-fails-restores-persisted-hub"
) {
  const persistCDeferred = deferred();
  const hubBLoadDeferred = deferred();
  let persistCStarted = false;
  state.storeUpdateHook = async (patch, proceed) => {
    if (patch?.hub === HUB_C) {
      persistCStarted = true;
      await persistCDeferred.promise;
    }
    return proceed();
  };
  state.loadBehavior.set(HUB_B, async () => {
    if (scenario === "cross-gen-retry-old-persist-succeeds-before-new-load-fails-restores-persisted-hub") {
      await hubBLoadDeferred.promise;
    }
    throw new Error("ERR_CONNECTION_REFUSED");
  });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");

  // Settings #1 connects to HUB_C (generation 2); store().update(HUB_C) remains pending.
  openSettingsFromHub(initialView);
  const setup1 = await waitFor(() => liveSetups()[0], "first settings open");
  const connectC = invokeHubSet(setup1, HUB_C);
  await waitFor(() => persistCStarted && liveViews().some(v => v.webContents.getURL() === HUB_C), "hub C persist pending");
  setup1.close();
  await waitFor(() => liveSetups().length === 0, "first settings closed");

  // Settings #2 opens from live (unpersisted) HUB_C and connects to HUB_B (generation 3, cross-generation!).
  const hubCView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_C), "usable hub C view");
  openSettingsFromHub(hubCView);
  const setup2 = await waitFor(() => liveSetups()[0], "second settings open");
  const connectB = invokeHubSet(setup2, HUB_B);

  if (scenario === "cross-gen-retry-old-persist-succeeds-before-new-load-fails-restores-persisted-hub") {
    await waitFor(() => (state.loadCounts.get(HUB_B) ?? 0) === 1, "hub B load pending");
    persistCDeferred.resolve();
    connectResult = await connectC;
    await flushTurn();
    hubBLoadDeferred.resolve();
    secondConnectResult = await connectB;
    await waitFor(() => hasVisibleHub(HUB_C), "hub C restored after B load fails post-persist");
  } else {
    secondConnectResult = await connectB;
    await waitFor(() => liveViews().some(v => v.getVisible()) && state.inFlightLoads === 0 && state.inFlightStoreReads === 0, "rollback hub restored after B load fails");
    await flushTurn();
    if (scenario === "cross-gen-retry-new-load-fails-then-old-persist-fails-restores-persisted-hub") {
      state.storeUpdateRejections++;
      persistCDeferred.reject(new Error("EIO: old hub C persist failed"));
      connectResult = await connectC;
    } else {
      persistCDeferred.resolve();
      connectResult = await connectC;
      await waitFor(() => hasVisibleHub(HUB_C), "late hub C persist reconciles visible hub to C");
    }
  }
  setup2.close();
  await waitFor(() => liveSetups().length === 0, "second settings closed");
  await waitForQuiescence(scenario + " final");
} else if (scenario === "same-hub-retry-close-settings-during-pending-load-restores-persisted-hub") {
  const HUB_B_RETRY_TOKEN = HUB_B + "#token=retry-signin";
  const persistB1Deferred = deferred();
  const retryLoadDeferred = deferred();
  let persistB1Started = false;
  state.storeUpdateHook = async (patch, proceed) => {
    if (patch?.hub === HUB_B) {
      persistB1Started = true;
      await persistB1Deferred.promise;
    }
    return proceed();
  };
  state.loadBehavior.set(HUB_B_RETRY_TOKEN, async () => {
    await retryLoadDeferred.promise;
  });
  await import(mainUrl);
  const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");

  // Settings #1 connects to HUB_B (generation 2); store().update(HUB_B) remains pending.
  openSettingsFromHub(initialView);
  const setup1 = await waitFor(() => liveSetups()[0], "first settings open");
  const connect1Promise = invokeHubSet(setup1, HUB_B);
  await waitFor(() => persistB1Started && liveViews().some(v => v.webContents.getURL() === HUB_B), "hub B persist pending");
  setup1.close();
  await waitFor(() => liveSetups().length === 0, "first settings closed");

  // Settings #2 retries the same HUB_B with an auto-sign-in token so showMain() pauses in pending load
  // while keeping the same hub-window generation and attempt.persisting === false.
  const hubBView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_B), "usable hub B view");
  openSettingsFromHub(hubBView);
  const setup2 = await waitFor(() => liveSetups()[0], "second settings open");
  const connect2Promise = invokeHubSet(setup2, HUB_B_RETRY_TOKEN);
  await waitFor(() => (state.loadCounts.get(HUB_B_RETRY_TOKEN) ?? 0) === 1, "same-hub retry load pending");

  // Closing Settings #2 during the pending load must resolve the last persisted hub (HUB_A), not unpersisted HUB_B.
  setup2.close();
  await waitFor(() => liveSetups().length === 0, "second settings closed");
  retryLoadDeferred.reject(new Error("ERR_ABORTED"));
  secondConnectResult = await connect2Promise;
  await waitFor(() => liveViews().some(v => v.getVisible()) && state.inFlightLoads === 0 && state.inFlightStoreReads === 0, "rollback hub restored after setup2 close");
  await flushTurn();

  // Now the older HUB_B save rejects: disk remains HUB_A and visible hub must be HUB_A.
  state.storeUpdateRejections++;
  persistB1Deferred.reject(new Error("EIO: older hub B persist failed"));
  connectResult = await connect1Promise;
  await waitForQuiescence(scenario + " final");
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
  const persistMode = pick(4); // 0: persist succeeds, 1: persist rejects while setup open, 2: persist hangs -> setup closes -> hubSwitcher starts -> persist rejects, 3: sequential same-hub retry during active switch
  const switchShouldFail = pick(2) === 1;
  const closeDuringRestore = pick(2) === 1;
  const supersedeRestore = pick(2) === 1;
  const retryFirstFails = pick(2) === 1;
  const retrySecondFails = pick(2) === 1;
  const retryNewerSettlesFirst = pick(2) === 1;

  const pendingHubARestores = [];
  const hubBLoadDeferred = deferred();
  const hubCLoadDeferred = deferred();
  const persistB1Deferred = deferred();
  const persistB2Deferred = deferred();
  let persistBCount = 0;

  state.loadBehavior.set(HUB_A, async count => {
    if (mode === 1 && count === 1) throw new Error("ERR_CONNECTION_REFUSED");
    if (count >= 2) {
      const gate = deferred();
      pendingHubARestores.push(gate);
      noteActivity();
      await gate.promise;
      if (restoreShouldFail) throw new Error("ERR_CONNECTION_REFUSED");
    }
  });
  state.loadBehavior.set(HUB_B, async () => {
    if (loadMode === 1) throw new Error("ERR_CONNECTION_REFUSED");
    if (loadMode === 2) await hubBLoadDeferred.promise;
  });
  state.loadBehavior.set(HUB_C, async () => {
    if ((persistMode === 2 || persistMode === 3) && loadMode === 0) {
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
      if (persistMode === 2 || persistMode === 3) {
        persistBCount++;
        const gate = persistBCount === 1 ? persistB1Deferred : persistB2Deferred;
        await gate.promise;
      }
    }
    return proceed();
  };

  await import(mainUrl);
  seededSteps = 0;

  if (mode === 0) {
    const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
    await waitForQuiescence("seeded initial hub A startup");
    openSettingsFromHub(initialView);
    seededSteps++;
  }
  const setup = await waitFor(() => liveSetups()[0], "setup window open");
  await waitForQuiescence("seeded setup open");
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
  } else if (loadMode === 0 && (persistMode === 2 || persistMode === 3)) {
    await waitFor(() => persistBCount === 1 && liveViews().some(v => v.webContents.getURL() === HUB_B), "hub B persist pending");
    setup.close();
    await waitFor(() => liveSetups().length === 0, "first setup closed");
    seededSteps++;
    let secondPromise;
    const hubBView = liveViews().find(v => v.webContents.getURL() === HUB_B);
    if (hubBView && persistMode === 3) {
      openSettingsFromHub(hubBView);
      const setup2 = await waitFor(() => liveSetups()[0], "second setup open");
      secondPromise = invokeHubSet(setup2, HUB_B);
      await waitFor(() => persistBCount === 2, "second hub B persist pending");
      setup2.close();
      await waitFor(() => liveSetups().length === 0, "second setup closed");
      seededSteps++;
    }
    if (hubBView) {
      state.activeSwitchCount++;
      const switchPromise = invokeSwitchHub(hubBView, HUB_C);
      seededSteps++;
      await waitFor(() => (state.loadCounts.get(HUB_C) ?? 0) === 1, "hub C active switch");
      if (persistMode === 3 && secondPromise) {
        const settleFirst = async () => {
          if (retryFirstFails) {
            state.storeUpdateRejections++;
            persistB1Deferred.reject(new Error("EIO: seeded retry first persist failure"));
          } else {
            persistB1Deferred.resolve();
          }
          connectResult = await connectPromise;
          seededSteps++;
          await flushTurn();
        };
        const settleSecond = async () => {
          if (retrySecondFails) {
            state.storeUpdateRejections++;
            persistB2Deferred.reject(new Error("EIO: seeded retry second persist failure"));
          } else {
            persistB2Deferred.resolve();
          }
          secondConnectResult = await secondPromise;
          seededSteps++;
          await flushTurn();
        };
        if (retryNewerSettlesFirst) {
          await settleSecond();
          await settleFirst();
        } else {
          await settleFirst();
          await settleSecond();
        }
      } else {
        state.storeUpdateRejections++;
        persistB1Deferred.reject(new Error("EIO: seeded delayed persist failure"));
        connectResult = await connectPromise;
        seededSteps++;
        await flushTurn();
      }
      state.activeSwitchCount--;
      hubCLoadDeferred.resolve();
      switchResult = await switchPromise;
      seededSteps++;
    } else {
      persistB1Deferred.reject(new Error("EIO: seeded delayed persist failure"));
      connectResult = await connectPromise;
    }
  } else {
    connectResult = await connectPromise;
    seededSteps++;
    if (connectResult?.ok === false && !setup.isDestroyed()) {
      if (mode === 0) {
        await waitFor(() => pendingHubARestores.length > 0, "seeded hub A restore started");
      } else {
        await waitForQuiescence("seeded non-restore failure");
      }
      if (supersedeRestore && pendingHubARestores.length > 0) {
        secondConnectResult = await invokeHubSet(setup, HUB_C);
        seededSteps++;
      } else if (closeDuringRestore) {
        setup.close();
        seededSteps++;
      }
    }
  }

  // Drain any in-flight hub A restore (including restores started via deferred rollback after switch failure).
  const drainPendingRestore = async label => {
    const deadline = Date.now() + 4000;
    let stableTurns = 0;
    let lastSeq = state.asyncActivitySeq;
    while (Date.now() < deadline) {
      if (state.startupErrors.length) {
        throw new Error("Startup error while draining " + label + ": " + state.startupErrors.join(" | "));
      }
      if (pendingHubARestores.length > 0) {
        while (pendingHubARestores.length > 0) {
          pendingHubARestores.shift().resolve();
          seededSteps++;
        }
        stableTurns = 0;
        lastSeq = state.asyncActivitySeq;
        await flushTurn();
        continue;
      }
      await flushTurn();
      if (pendingHubARestores.length > 0) continue;
      const seq = state.asyncActivitySeq;
      if (activeAsyncOps() === 0 && seq === lastSeq) {
        stableTurns++;
        if (stableTurns >= 3) return;
      } else {
        stableTurns = 0;
        lastSeq = seq;
        if (activeAsyncOps() > 0) {
          await waitForActivity(Math.min(25, Math.max(1, deadline - Date.now())));
        }
      }
    }
    throw new Error("Timed out draining seeded restore: " + label);
  };
  await drainPendingRestore("seeded restore drain");
  for (const w of liveSetups()) {
    w.close();
    seededSteps++;
  }
  await drainPendingRestore("seeded post-close drain");
} else if (scenario === "autosignin-saved-route") {
  if (options?.failInitialLoad) {
    state.loadBehavior.set(HUB_A, async count => {
      if (count === 1) throw new Error("ERR_CONNECTION_REFUSED");
    });
  }
  await import(mainUrl);
  let setup;
  if (options?.failInitialLoad) {
    setup = await waitFor(() => liveSetups()[0], "offline recovery setup open");
    await waitForQuiescence("offline recovery startup");
  } else {
    const initialView = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
    await waitForQuiescence("initial hub A startup");
    openSettingsFromHub(initialView);
    setup = await waitFor(() => liveSetups()[0], "settings open");
  }
  if (activeHealthMap && options?.switchHealthAfterStartup) {
    for (const [href, value] of Object.entries(options.switchHealthAfterStartup)) {
      if (value === null) delete activeHealthMap[href];
      else activeHealthMap[href] = value;
    }
  }
  healthRequests.length = 0;
  connectResult = await invokeHubSet(setup, options.connectInput);
  connectHealthRequests = [...healthRequests];
  if (connectResult.ok) await waitFor(() => liveSetups().length === 0, "settings closed after connect");
  await waitForQuiescence("post-connect quiescence");
  if (options?.followUpInput) {
    const liveView = await waitFor(() => liveViews().find(v => v.getVisible()), "visible view before follow-up");
    openSettingsFromHub(liveView);
    const setup2 = await waitFor(() => liveSetups()[0], "follow-up settings open");
    secondConnectResult = await invokeHubSet(setup2, options.followUpInput);
    await waitFor(() => liveSetups().length === 0, "follow-up settings closed");
    await waitForQuiescence("post-follow-up quiescence");
  }
}

if (scenario === "group-sign-in") {
  await import(mainUrl);
  const first = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  const event = view => ({ sender: view.webContents, senderFrame: view.webContents.mainFrame });
  const call = (view, channel, ...args) => view.webContents.ipc._handlers.get(channel)(event(view), ...args);
  const groups = view => {
    const asked = event(view);
    view.webContents.ipc.emit("desktop:hub-groups", asked);
    return asked.returnValue;
  };
  const saved = async () => JSON.parse(await readFile(join(userData, "desktop-state.json"), "utf8"));
  const signIns = () => readFile(join(userData, "hub-sign-ins.json"), "utf8").catch(() => "");
  const note = (name, value) => { groupSteps[name] = value; };

  note("takeBeforeSignIn", await call(first, "desktop:hub-sign-in-take"));
  first.webContents.ipc.emit("desktop:hub-session", event(first), options.report);
  await waitFor(() => groups(first)[0]?.addresses.length > 1, "group update");
  await waitForQuiescence("group saved");
  note("groups", groups(first));
  note("stateAfterReport", await saved());
  note("stateText", JSON.stringify(groupSteps.stateAfterReport));
  note("signInsText", await signIns());

  openSettingsFromHub(first);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  const edit = change => state.ipcHandlers.get("desktop:connection-edit")({ sender: setup.webContents, senderFrame: setup.webContents.mainFrame }, change);
  note("useMismatch", await edit({ action: "use", url: options.mismatchURL }));
  note("use", await edit({ action: "use", url: options.targetURL }));
  const second = await waitFor(() => liveViews().find(v => v.webContents.getURL() === options.targetURL), "target load");
  note("targetURL", second.webContents.getURL());
  note("foreignFrameTake", await second.webContents.ipc._handlers.get("desktop:hub-sign-in-take")({ sender: second.webContents, senderFrame: { ...second.webContents.mainFrame, url: "https://evil.example/", parent: {} } }));
  note("take", await call(second, "desktop:hub-sign-in-take"));
  note("takeAgain", await call(second, "desktop:hub-sign-in-take"));
  second.webContents.emit("did-navigate", {}, options.targetURL);
  note("takeAfterReload", await call(second, "desktop:hub-sign-in-take"));
  note("groupsAfterUse", groups(second));

  for (const partition of [options.firstPartition, options.linkedPartition]) {
    await mkdir(join(userData, "Partitions", partition.replace("persist:", "")), { recursive: true });
  }
  second.webContents.emit("did-navigate", {}, options.targetURL);
  await call(second, "desktop:hub-sign-in-forget");
  note("takeAfterSignOut", await call(second, "desktop:hub-sign-in-take"));
  second.webContents.emit("did-navigate", {}, options.targetURL);
  note("takeAfterSignOutReload", await call(second, "desktop:hub-sign-in-take"));
  note("signInsAfterSignOut", await signIns());
  note("clearedStorage", state.clearedStorage);
} else if (scenario === "opened-pairing-link") {
  await import(mainUrl);
  const first = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  app.emit("open-url", { preventDefault() {} }, options.knownLink);
  await waitFor(() => liveViews().some(v => v.webContents.getURL().endsWith("#token=jp_known")), "known link sign-in");
  await waitForQuiescence("known link settled");
  groupSteps.knownSetupOpens = state.setupOpens;
  groupSteps.knownURL = first.webContents.getURL();
  app.emit("open-url", { preventDefault() {} }, options.newLink);
  const setup = await waitFor(() => liveSetups()[0], "settings open for a new link");
  await waitForQuiescence("new link settled");
  const event = { sender: setup.webContents, senderFrame: setup.webContents.mainFrame };
  groupSteps.loadedBeforeConfirm = [...state.loadCounts.keys()].filter(url => url.includes("jp_new"));
  groupSteps.offered = await state.ipcHandlers.get("desktop:setup-pair-link-take")(event);
  groupSteps.offeredAgain = await state.ipcHandlers.get("desktop:setup-pair-link-take")(event);
  connectResult = await invokeHubSet(setup, groupSteps.offered);
  await waitFor(() => liveSetups().length === 0, "settings closed after connect");
  await waitForQuiescence("new link connected");
  groupSteps.connectedURL = liveViews().find(v => v.getVisible())?.webContents.getURL();
} else if (scenario === "cold-start-pairing-link") {
  process.argv.push(options.newLink);
  await import(mainUrl);
  const setup = await waitFor(() => liveSetups()[0], "settings open for the starting link");
  await waitForQuiescence("starting link settled");
  groupSteps.offered = await state.ipcHandlers.get("desktop:setup-pair-link-take")({ sender: setup.webContents, senderFrame: setup.webContents.mainFrame });
  groupSteps.loadedBeforeConfirm = [...state.loadCounts.keys()].filter(url => url.includes("jp_new"));
  connectResult = await invokeHubSet(setup, groupSteps.offered);
  await waitForQuiescence("starting link connected");
} else if (scenario === "address-settings-offline") {
  state.loadBehavior.set(HUB_A, async () => { if (!groupSteps.addresses) throw new Error("ERR_CONNECTION_REFUSED"); });
  await import(mainUrl);
  const setup = await waitFor(() => liveSetups()[0], "settings after a failed start");
  await waitForQuiescence("failed start settled");
  const event = { sender: setup.webContents, senderFrame: setup.webContents.mainFrame };
  const edit = change => state.ipcHandlers.get("desktop:connection-edit")(event, change);
  const saved = async () => JSON.parse(await readFile(join(userData, "desktop-state.json"), "utf8"));
  groupSteps.links = [];
  for (const url of options.links) groupSteps.links.push(await edit({ action: "add", url }));
  groupSteps.addresses = (await saved()).hubRoute.addresses.map(entry => entry.url);
  groupSteps.inUseBefore = (await state.ipcHandlers.get("desktop:connection-get")(event))?.inUse;
  groupSteps.use = await edit({ action: "use", url: HUB_A });
  await waitForQuiescence("connected again");
  groupSteps.shown = liveViews().find(v => v.getVisible())?.webContents.getURL();
} else if (scenario === "plain-address") {
  await import(mainUrl);
  const first = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  const event = view => ({ sender: view.webContents, senderFrame: view.webContents.mainFrame });
  const saved = async () => JSON.parse(await readFile(join(userData, "desktop-state.json"), "utf8"));
  const signIns = () => readFile(join(userData, "hub-sign-ins.json"), "utf8").catch(() => "");
  const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
  const savedHubId = async expected => {
    for (let tries = 0; tries < 100 && (await saved()).hubRoute?.hubId !== expected; tries++) await pause(20);
    return (await saved()).hubRoute?.hubId;
  };
  first.webContents.ipc.emit("desktop:hub-session", event(first), options.report);
  await first.webContents.ipc._handlers.get("desktop:hub-sign-in-forget")(event(first));
  await pause(150);
  groupSteps.afterEarlySignOut = [await signIns(), (await saved()).hubRoute];
  first.webContents.ipc.emit("desktop:hub-session", event(first), options.report);
  groupSteps.hubId = await savedHubId(options.report.hubId);

  activeHealthMap[HUB_A + "api/v1/health"] = { body: { ok: true, hub_id: options.laterReport.hubId } };
  first.webContents.ipc.emit("desktop:hub-session", event(first), options.laterReport);
  await pause(150);
  groupSteps.hubIdAfterClaim = (await saved()).hubRoute?.hubId;
  openSettingsFromHub(first);
  const setup = await waitFor(() => liveSetups()[0], "settings open");
  connectResult = await invokeHubSet(setup, HUB_A);
  await waitFor(() => liveSetups().length === 0, "settings closed after connect");
  await waitForQuiescence("connected again");
  const second = liveViews().find(v => v.getVisible());
  second.webContents.ipc.emit("desktop:hub-session", event(second), options.laterReport);
  groupSteps.hubIdAfterConnect = await savedHubId(options.laterReport.hubId);

  const blocks = url => {
    let cancelled;
    second.webContents.session.requestFilter?.({ url, resourceType: "xhr", webContentsId: second.webContents.id }, result => { cancelled = result.cancel; });
    return Boolean(cancelled);
  };
  const otherPort = HUB_A.slice(0, -1) + ":8443/";
  groupSteps.blockedBeforeKey = blocks(otherPort);
  if (options.keyFromSettings) {
    openSettingsFromHub(second);
    groupSteps.paired = await invokeHubSet(await waitFor(() => liveSetups()[0], "settings open for the key"), options.links[0]);
    await waitFor(() => liveSetups().length === 0, "settings closed after the key");
  } else groupSteps.paired = await second.webContents.ipc._handlers.get("desktop:pair-hub")(event(second), options.links[0], {});
  await waitForQuiescence("new key accepted");
  groupSteps.blockedAfterKey = [blocks(otherPort), blocks(HUB_A)];
  openSettingsFromHub(second);
  const again = await waitFor(() => liveSetups()[0], "settings open again");
  groupSteps.linked = await invokeHubSet(again, options.links[1]);
  await waitFor(() => liveSetups().length === 0, "settings closed after the link");
  liveViews().find(v => v.getVisible()).webContents.ipc.emit("desktop:hub-session", event(liveViews().find(v => v.getVisible())), { ...options.laterReport, hubName: "Renamed" });
  for (let tries = 0; tries < 100 && (await saved()).hubRoute?.hubName !== "Renamed"; tries++) await pause(20);
  groupSteps.savedAfterLink = (await saved()).hubRoute;
} else if (scenario === "claimed-server") {
  await import(mainUrl);
  const first = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  const event = { sender: first.webContents, senderFrame: first.webContents.mainFrame };
  const channel = options.links ? "desktop:pair-hub" : "desktop:switch-hub";
  groupSteps.opened = await first.webContents.ipc._handlers.get(channel)(event, options.links?.[0] ?? options.otherHub, {});
  await waitForQuiescence("other server opened");
  const shown = liveViews().find(v => v.getVisible());
  groupSteps.shown = shown.webContents.getURL().split("#")[0];
  let blocked = false;
  shown.webContents.session.requestFilter?.({ url: options.otherHub.slice(0, -1) + ":8443/", resourceType: "xhr", webContentsId: shown.webContents.id }, result => { blocked = Boolean(result.cancel); });
  groupSteps.limitedToReportedKey = blocked;
  const page = { sender: shown.webContents, senderFrame: shown.webContents.mainFrame };
  const savedGroups = async () => Object.keys(JSON.parse(await readFile(join(userData, "desktop-state.json"), "utf8")).hubRoutes ?? {});
  shown.webContents.ipc.emit("desktop:known-hubs", page, [{ url: options.otherHub }, { removed: HUB_A, at: Date.now() }]);
  await waitForQuiescence("first server removed");
  await new Promise(resolve => setTimeout(resolve, 50));
  groupSteps.firstRemoved = !(await savedGroups()).includes(HUB_A);
  shown.webContents.ipc.emit("desktop:known-hubs", page, [{ url: options.otherHub }]);
  await new Promise(resolve => setTimeout(resolve, 50));
  groupSteps.staysRemoved = !(await savedGroups()).includes(HUB_A);
} else if (scenario === "page-changes-groups") {
  await import(mainUrl);
  const first = await waitFor(() => liveViews().find(v => v.webContents.getURL() === HUB_A), "initial hub A load");
  await waitForQuiescence("initial hub A startup");
  const event = { sender: first.webContents, senderFrame: first.webContents.mainFrame };
  const saved = async () => JSON.parse(await readFile(join(userData, "desktop-state.json"), "utf8"));
  const before = await saved();
  groupSteps.answers = [];
  for (const link of options.links) groupSteps.answers.push(await first.webContents.ipc._handlers.get("desktop:pair-hub")(event, link, {}));
  const asked = await waitFor(() => liveSetups()[0], "settings for a link that names another hub");
  groupSteps.offered = await state.ipcHandlers.get("desktop:setup-pair-link-take")({ sender: asked.webContents, senderFrame: asked.webContents.mainFrame });
  groupSteps.questions = state.questions.map(({ message, detail, cancelId, defaultId }) => ({ message, detail, cancelId, defaultId }));
  groupSteps.unchanged = JSON.stringify((await saved()).hubRoutes) === JSON.stringify(before.hubRoutes);
  first.webContents.ipc.emit("desktop:hub-session", event, options.report);
  await waitForQuiescence("copied hub report");
  groupSteps.routesAfterReport = (await saved()).hubRoutes;
  groupSteps.currentAfterReport = (await saved()).hubRoute;
  first.webContents.ipc.emit("desktop:known-hubs", event, [{ url: HUB_A }, { removed: options.otherHub, at: Date.now() }]);
  await waitForQuiescence("other hub removed");
  groupSteps.routesAfterRemove = Object.keys((await saved()).hubRoutes);
  first.webContents.ipc.emit("desktop:known-hubs", event, [{ url: HUB_A }, { url: options.otherHub }]);
  await waitForQuiescence("other hub restored");
  groupSteps.routesAfterUndo = (await saved()).hubRoutes;
}

let savedHub;
let savedHubRoute;
try {
  const raw = JSON.parse(await readFile(join(userData, "desktop-state.json"), "utf8"));
  savedHub = raw.hub;
  savedHubRoute = raw.hubRoute;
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
  hubBLoadCount: state.loadCounts.get(HUB_B) ?? 0,
  savedHub,
  savedHubRoute,
  connectHealthRequests,
  healthRequests,
  connectResult,
  secondConnectResult,
  switchResult,
  seededSteps,
  groupSteps,
});
`;

async function runMainScenario(
  scenario: string,
  initialPreferences?: Record<string, unknown>,
  seed?: number,
  options?: MainScenarioOptions,
): Promise<MainScenarioResult> {
  const dir = await mkdtemp(join(tmpdir(), "persona-main-recovery-"));
  try {
    if (initialPreferences) {
      await writeFile(join(dir, "desktop-state.json"), JSON.stringify(initialPreferences), "utf8");
    }
    const mainUrl = new URL("../src/main.js", import.meta.url).href;
    const worker = new Worker(MAIN_HARNESS_SCRIPT, {
      eval: true,
      workerData: { userData: dir, localesDir: locales, mainUrl, scenario, seed, options },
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

test("sequential same-hub Settings retries fence deferredSetupRollback by setup attempt and supersede stale rollbacks", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubB = "https://hub-b.example.test/";
  const expectedPartitionA = hubPartition(parseHubAddress(hubA));
  const expectedPartitionB = hubPartition(parseHubAddress(hubB));

  // 1. Older attempt fails during active multi-hub switch, then newer same-generation retry succeeds, then switch fails:
  //    newer successful save must supersede the older attempt's rollback so visible hub stays HUB_B (matching disk).
  const superseded = await runMainScenario("sequential-same-hub-retry-succeeds-supersedes-stale-deferred-rollback", { hub: hubA });
  assert.equal(superseded.connectResult?.ok, false);
  assert.equal(superseded.secondConnectResult?.ok, true);
  assert.equal(superseded.switchResult?.ok, false);
  assert.equal(superseded.quitDuringSwitch, 0);
  assert.equal(superseded.quitCalls, 0);
  assert.equal(superseded.savedHub, hubB);
  assert.equal(superseded.liveViews.length, 1);
  assert.equal(superseded.liveViews[0]?.url, hubB, "newer same-generation save must supersede stale deferred rollback");
  assert.equal(superseded.liveViews[0]?.partition, expectedPartitionB);
  assert.equal(superseded.liveViews[0]?.visible, true);
  assert.equal(superseded.hubBLoadCount, 1, "superseded older failure must not destroy and reload the live HUB_B window");

  // 2. Newer same-generation retry succeeds first, then older pending attempt rejects during active switch, then switch fails:
  //    stale older failure must not register or execute a rollback over the already-persisted HUB_B.
  const staleIgnored = await runMainScenario("sequential-same-hub-retry-newer-succeeds-before-older-fails", { hub: hubA });
  assert.equal(staleIgnored.secondConnectResult?.ok, true);
  assert.equal(staleIgnored.connectResult?.ok, false);
  assert.equal(staleIgnored.switchResult?.ok, false);
  assert.equal(staleIgnored.quitDuringSwitch, 0);
  assert.equal(staleIgnored.quitCalls, 0);
  assert.equal(staleIgnored.savedHub, hubB);
  assert.equal(staleIgnored.liveViews.length, 1);
  assert.equal(staleIgnored.liveViews[0]?.url, hubB, "older failure after newer save must not roll back persisted HUB_B");
  assert.equal(staleIgnored.liveViews[0]?.partition, expectedPartitionB);
  assert.equal(staleIgnored.liveViews[0]?.visible, true);
  assert.equal(staleIgnored.hubBLoadCount, 1, "stale older failure must not destroy and reload the persisted HUB_B window");

  // 3. Both sequential same-generation attempts fail during active switch, then switch fails:
  //    neither attempt persisted HUB_B, so rollback must restore the last persisted primary (HUB_A), not unpersisted HUB_B.
  const bothFailed = await runMainScenario("sequential-same-hub-retry-both-fail-restores-last-persisted-primary", { hub: hubA });
  assert.equal(bothFailed.connectResult?.ok, false);
  assert.equal(bothFailed.secondConnectResult?.ok, false);
  assert.equal(bothFailed.switchResult?.ok, false);
  assert.equal(bothFailed.quitDuringSwitch, 0);
  assert.equal(bothFailed.quitCalls, 0);
  assert.equal(bothFailed.savedHub, hubA);
  assert.equal(bothFailed.liveViews.length, 1);
  assert.equal(bothFailed.liveViews[0]?.url, hubA, "double same-generation failure must restore the last persisted primary HUB_A");
  assert.equal(bothFailed.liveViews[0]?.partition, expectedPartitionA);
  assert.equal(bothFailed.liveViews[0]?.visible, true);

  // 4. Older attempt succeeds first (persisting HUB_B), then newer retry fails during active switch, then switch fails:
  //    visible hub must stay consistent with the persisted HUB_B rather than rolling back to HUB_A.
  const olderSaved = await runMainScenario("sequential-same-hub-retry-older-succeeds-newer-fails-keeps-persisted-hub", { hub: hubA });
  assert.equal(olderSaved.connectResult?.ok, true);
  assert.equal(olderSaved.secondConnectResult?.ok, false);
  assert.equal(olderSaved.switchResult?.ok, false);
  assert.equal(olderSaved.quitDuringSwitch, 0);
  assert.equal(olderSaved.quitCalls, 0);
  assert.equal(olderSaved.savedHub, hubB);
  assert.equal(olderSaved.liveViews.length, 1);
  assert.equal(olderSaved.liveViews[0]?.url, hubB, "failed retry after earlier same-generation save persisted must keep HUB_B");
  assert.equal(olderSaved.liveViews[0]?.partition, expectedPartitionB);
  assert.equal(olderSaved.liveViews[0]?.visible, true);

  // 5. Newer attempt fails first during active switch, then older pending save succeeds (persisting HUB_B), then switch fails:
  //    deferred rollback resolves the now-persisted HUB_B target instead of stale HUB_A.
  const lateOlderSaved = await runMainScenario("sequential-same-hub-retry-newer-fails-then-older-succeeds-keeps-persisted-hub", { hub: hubA });
  assert.equal(lateOlderSaved.secondConnectResult?.ok, false);
  assert.equal(lateOlderSaved.connectResult?.ok, true);
  assert.equal(lateOlderSaved.switchResult?.ok, false);
  assert.equal(lateOlderSaved.quitDuringSwitch, 0);
  assert.equal(lateOlderSaved.quitCalls, 0);
  assert.equal(lateOlderSaved.savedHub, hubB);
  assert.equal(lateOlderSaved.liveViews.length, 1);
  assert.equal(lateOlderSaved.liveViews[0]?.url, hubB, "late same-generation save persisting HUB_B must prevent rollback to stale HUB_A");
  assert.equal(lateOlderSaved.liveViews[0]?.partition, expectedPartitionB);
  assert.equal(lateOlderSaved.liveViews[0]?.visible, true);

  // 6. Older attempt fails during active switch, switch fails while newer retry is STILL pending, then newer retry succeeds:
  //    attempt fencing must keep the older failure from rolling back HUB_B to HUB_A before the newer retry persists HUB_B.
  const olderFailBeforeNewerSettles = await runMainScenario("sequential-same-hub-retry-older-fails-before-switch-fails-then-newer-succeeds", { hub: hubA });
  assert.equal(olderFailBeforeNewerSettles.connectResult?.ok, false);
  assert.equal(olderFailBeforeNewerSettles.secondConnectResult?.ok, true);
  assert.equal(olderFailBeforeNewerSettles.switchResult?.ok, false);
  assert.equal(olderFailBeforeNewerSettles.quitDuringSwitch, 0);
  assert.equal(olderFailBeforeNewerSettles.quitCalls, 0);
  assert.equal(olderFailBeforeNewerSettles.savedHub, hubB);
  assert.equal(olderFailBeforeNewerSettles.liveViews.length, 1);
  assert.equal(olderFailBeforeNewerSettles.liveViews[0]?.url, hubB, "older attempt failure must not roll back to HUB_A while newer same-generation retry is still pending");
  assert.equal(olderFailBeforeNewerSettles.liveViews[0]?.partition, expectedPartitionB);
  assert.equal(olderFailBeforeNewerSettles.liveViews[0]?.visible, true);
  assert.equal(olderFailBeforeNewerSettles.hubBLoadCount, 1);
});

test("cross-generation setup retries anchor rollback to the last persisted hub and reconcile late saves", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubC = "https://hub-c.example.test/";
  const expectedPartitionA = hubPartition(parseHubAddress(hubA));
  const expectedPartitionC = hubPartition(parseHubAddress(hubC));

  // 1. Seed 2208 regression: persisted A -> C persist pending -> B (new generation) load fails -> C persist fails.
  //    Rollback must restore persisted HUB_A, never unpersisted HUB_C.
  const bothUnpersistedFailed = await runMainScenario("cross-gen-retry-new-load-fails-then-old-persist-fails-restores-persisted-hub", { hub: hubA });
  assert.equal(bothUnpersistedFailed.secondConnectResult?.ok, false);
  assert.equal(bothUnpersistedFailed.connectResult?.ok, false);
  assert.equal(bothUnpersistedFailed.quitCalls, 0);
  assert.equal(bothUnpersistedFailed.savedHub, hubA);
  assert.equal(bothUnpersistedFailed.liveViews.length, 1);
  assert.equal(bothUnpersistedFailed.liveViews[0]?.url, hubA, "cross-generation rollback must restore persisted HUB_A instead of unpersisted HUB_C");
  assert.equal(bothUnpersistedFailed.liveViews[0]?.partition, expectedPartitionA);
  assert.equal(bothUnpersistedFailed.liveViews[0]?.visible, true);

  // 2. Reverse settlement: persisted A -> C persist pending -> B load fails (rolls back to A) -> C persist later succeeds.
  //    Late persisted save must reconcile visible hub to HUB_C so live hub matches disk.
  const latePersistSucceeded = await runMainScenario("cross-gen-retry-new-load-fails-then-old-persist-succeeds-reconciles-to-persisted-hub", { hub: hubA });
  assert.equal(latePersistSucceeded.secondConnectResult?.ok, false);
  assert.equal(latePersistSucceeded.quitCalls, 0);
  assert.equal(latePersistSucceeded.savedHub, hubC);
  assert.equal(latePersistSucceeded.liveViews.length, 1);
  assert.equal(latePersistSucceeded.liveViews[0]?.url, hubC, "late cross-generation save settling on disk must reconcile visible hub to HUB_C");
  assert.equal(latePersistSucceeded.liveViews[0]?.partition, expectedPartitionC);
  assert.equal(latePersistSucceeded.liveViews[0]?.visible, true);

  // 3. Early settlement: persisted A -> C persist pending -> B pending load -> C persist succeeds -> B load fails.
  //    Rollback must restore the now-persisted HUB_C.
  const earlyPersistSucceeded = await runMainScenario("cross-gen-retry-old-persist-succeeds-before-new-load-fails-restores-persisted-hub", { hub: hubA });
  assert.equal(earlyPersistSucceeded.secondConnectResult?.ok, false);
  assert.equal(earlyPersistSucceeded.quitCalls, 0);
  assert.equal(earlyPersistSucceeded.savedHub, hubC);
  assert.equal(earlyPersistSucceeded.liveViews.length, 1);
  assert.equal(earlyPersistSucceeded.liveViews[0]?.url, hubC, "cross-generation rollback after C persisted must restore HUB_C");
  assert.equal(earlyPersistSucceeded.liveViews[0]?.partition, expectedPartitionC);
  assert.equal(earlyPersistSucceeded.liveViews[0]?.visible, true);
});

test("closing settings during a same-hub retry pending load rolls back to the last persisted hub", async () => {
  const hubA = "https://hub-a.example.test/";
  const expectedPartitionA = hubPartition(parseHubAddress(hubA));

  const result = await runMainScenario("same-hub-retry-close-settings-during-pending-load-restores-persisted-hub", { hub: hubA });
  assert.equal(result.secondConnectResult?.ok, false);
  assert.equal(result.connectResult?.ok, false);
  assert.equal(result.quitCalls, 0);
  assert.equal(result.liveSetupCount, 0);
  assert.equal(result.savedHub, hubA);
  assert.equal(result.liveViews.length, 1);
  assert.equal(result.liveViews[0]?.url, hubA, "closing settings during a same-hub retry pending load must restore persisted HUB_A, not unpersisted HUB_B");
  assert.equal(result.liveViews[0]?.partition, expectedPartitionA);
  assert.equal(result.liveViews[0]?.visible, true);
});

test("recovery harness waits for lifecycle completion and quiescence even when restore store().read() is slow", async () => {
  const hubA = "https://hub-a.example.test/";
  const expectedPartition = hubPartition(parseHubAddress(hubA));
  const result = await runMainScenario("switch-fail-restores-healthy-hub-with-slow-store-read", { hub: hubA });
  assert.equal(result.connectResult?.ok, false);
  assert.equal(result.quitCalls, 0);
  assert.equal(result.liveViews.length, 1, "lifecycle waitFor + quiescence must wait past a 180 ms store().read() delay");
  assert.equal(result.liveViews[0]?.url, hubA);
  assert.equal(result.liveViews[0]?.partition, expectedPartition);
  assert.equal(result.liveViews[0]?.visible, true);
  assert.equal(result.hostVisible, true);
  assert.equal(result.savedHub, hubA);
});

async function flushMicrotasks(turns = 8): Promise<void> {
  for (let i = 0; i < turns; i++) await Promise.resolve();
}

test("bounded seeded rollback FSM model: 5000 random interleavings preserve single-window, generation fence, setup attempt fence, cross-generation persistence truth, switch non-quit, partition and liveness invariants", async () => {
  const HUBS = [
    parseHubAddress("https://hub-a.example.test/"),
    parseHubAddress("https://hub-b.example.test/"),
    parseHubAddress("https://hub-c.example.test/"),
  ] as const;

  const coverage = {
    persistFailWhileSwitchingThenCommit: 0,
    persistFailWhileSwitchingThenFail: 0,
    sameGenRetryOverlapped: 0,
    sameGenStaleFailureIgnored: 0,
    sameGenSaveSupersededRollback: 0,
    sameGenRetryCloseDuringPendingLoad: 0,
    crossGenPendingPersistRollback: 0,
    crossGenLateSaveReconciled: 0,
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

  interface SimRollbackTarget {
    readonly hub: HubAddress | undefined;
    readonly connectionFailed: boolean;
  }

  interface SimAttempt {
    readonly id: number;
    generation: number;
    readonly next: HubAddress;
    previousHub: HubAddress | undefined;
    previousConnectionFailed: boolean;
    persisting: boolean;
    readonly sameLiveHub: boolean;
  }

  interface PendingRestore {
    readonly expectedHub: HubAddress;
    readonly expectedGeneration: number;
    settled: boolean;
    resolve: (ok: boolean) => void;
  }

  interface PendingSetupPersist {
    readonly attempt: SimAttempt;
    readonly generation: number;
    readonly target: HubAddress;
    readonly loadedWindow: SimWindow;
    settled: boolean;
  }

  for (let seed = 1; seed <= 5000; seed++) {
    const nextRand = seeded(seed);
    const hubWindow = new HubWindowLifecycle<SimWindow | undefined>();
    const liveMainWindows = new Set<SimWindow>();
    let nextWindowId = 1;
    let nextSetupAttemptId = 0;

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
    let latestSetupAttempt: { readonly id: number; readonly generation: number; readonly hubHref: string } | undefined;
    let lastPersistedHub: SimRollbackTarget = { hub, connectionFailed };
    let pendingPersistedReconcile = false;
    let deferredSetupRollback: { readonly attemptId: number; readonly generation: number; readonly hubHref: string; readonly run: () => void } | undefined;
    let activeConnection: SimAttempt | undefined;

    const isCurrentSetupAttempt = (attemptId: number, generation: number, hubHref: string) =>
      generation === hubWindow.generation &&
      hub?.url.href === hubHref &&
      latestSetupAttempt?.id === attemptId &&
      latestSetupAttempt.generation === generation &&
      latestSetupAttempt.hubHref === hubHref;

    const clearSetupAttemptState = () => {
      latestSetupAttempt = undefined;
      deferredSetupRollback = undefined;
      pendingPersistedReconcile = false;
    };

    const recordPersistedHub = (persisted: HubAddress | undefined, failed = false) => {
      lastPersistedHub = { hub: persisted, connectionFailed: failed };
    };

    const resolveSetupRollbackTarget = (): SimRollbackTarget => lastPersistedHub;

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
      clearSetupAttemptState();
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
    const pendingSetupPersists: PendingSetupPersist[] = [];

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
            if (lastPersistedHub.hub?.url.href === expectedHub.url.href && lastPersistedHub.connectionFailed) {
              lastPersistedHub = { ...lastPersistedHub, connectionFailed: false };
            }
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
          if (hub === expectedHub && hubWindow.generation === expectedGeneration && lastPersistedHub.hub?.url.href === expectedHub.url.href) {
            lastPersistedHub = { ...lastPersistedHub, connectionFailed: true };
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
      );
    };

    const reconcileToPersistedHub = () => {
      if (quitting || switchingHub || latestSetupAttempt) return;
      const target = lastPersistedHub;
      const sameHub = hub?.url.href === target.hub?.url.href;
      const liveOrRestoring = Boolean(
        (mainWindow && !mainWindow.destroyed) ||
        (hubWindow.pending && restoringHubGeneration === hubWindow.generation),
      );
      if (sameHub && (!target.hub || target.connectionFailed || liveOrRestoring)) return;
      coverage.crossGenLateSaveReconciled++;
      hub = target.hub;
      connectionFailed = target.connectionFailed;
      const restoreGeneration = hubWindow.replace();
      destroyWindow(mainWindow);
      if (canRestorePreviousHub(target.hub, target.connectionFailed)) {
        startRestorePreviousHub(target.hub, restoreGeneration);
      } else if (!quitting && !switchingHub && !setupOpen) {
        quitting = true;
        appQuit();
      }
    };

    const finishAttemptLifecycle = (attemptId: number) => {
      if (latestSetupAttempt?.id === attemptId && deferredSetupRollback?.attemptId !== attemptId) {
        latestSetupAttempt = undefined;
        if (!quitting && !switchingHub && pendingPersistedReconcile) {
          pendingPersistedReconcile = false;
          reconcileToPersistedHub();
        }
      }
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
          if (rollback && !quitting && isCurrentSetupAttempt(rollback.attemptId, rollback.generation, rollback.hubHref)) {
            rollback.run();
          }
          if (pendingPersistedReconcile) {
            pendingPersistedReconcile = false;
            reconcileToPersistedHub();
          }
        }
      },
      resolve: async target => ({ hub: target, route: undefined }),
      open: target => new Promise<void>((resolve, reject) => {
        stagedSwitchTarget = target;
        pendingSwitchOpen = { target, resolve, reject };
      }),
      persist: target => new Promise<void>((resolve, reject) => {
        pendingSwitchPersist = {
          target,
          resolve: () => {
            savedHub = target.hub;
            recordPersistedHub(target.hub, false);
            resolve();
          },
          reject,
        };
      }),
      commit: () => {
        const target = stagedSwitchTarget;
        if (!target) throw new Error("missing staged target");
        stagedSwitchTarget = undefined;
        destroyWindow(mainWindow);
        const committed = createWindow(target.hub);
        hub = target.hub;
        mainWindow = committed;
        connectionFailed = false;
        clearSetupAttemptState();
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
        lastPersistedHub = { ...lastPersistedHub, connectionFailed: true };
        clearSetupAttemptState();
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
        if (candidate !== mainWindow || !candidate.destroyed) {
          if (mainWindow === candidate && generation === hubWindow.generation && hub?.url.href === target.url.href) {
            destroyWindow(candidate);
          }
        }
        if (generation !== hubWindow.generation || hub?.url.href !== target.url.href || switchingHub || !isCurrentSetupAttempt(attempt.id, generation, target.url.href)) {
          if (activeConnection === attempt) activeConnection = undefined;
          finishAttemptLifecycle(attempt.id);
          return;
        }
        const resolved = resolveSetupRollbackTarget();
        if (pendingSetupPersists.some(p => !p.settled && p.generation !== generation)) {
          coverage.crossGenPendingPersistRollback++;
        }
        attempt.previousHub = resolved.hub;
        attempt.previousConnectionFailed = resolved.connectionFailed;
        clearSetupAttemptState();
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
      if (quitting || generation !== hubWindow.generation || hub?.url.href !== target.url.href || !isCurrentSetupAttempt(attempt.id, generation, target.url.href) || candidate.destroyed || mainWindow !== candidate) {
        if (activeConnection === attempt) activeConnection = undefined;
        finishAttemptLifecycle(attempt.id);
        return;
      }
      connectionFailed = false;
      attempt.persisting = true;
      pendingSetupPersists.push({ attempt, generation, target, loadedWindow: candidate, settled: false });
    };

    const settleSetupPersist = (pending: PendingSetupPersist, ok: boolean) => {
      if (pending.settled) return;
      pending.settled = true;
      const idx = pendingSetupPersists.indexOf(pending);
      if (idx >= 0) pendingSetupPersists.splice(idx, 1);
      const { attempt, generation, target, loadedWindow } = pending;
      if (!ok) {
        const rollbackUnpersistedHub = () => {
          if (!isCurrentSetupAttempt(attempt.id, generation, target.url.href)) return;
          const resolved = resolveSetupRollbackTarget();
          attempt.previousHub = resolved.hub;
          attempt.previousConnectionFailed = resolved.connectionFailed;
          clearSetupAttemptState();
          hub = attempt.previousHub;
          connectionFailed = attempt.previousConnectionFailed;
          if (attempt.previousHub?.url.href === target.url.href && !attempt.previousConnectionFailed && mainWindow && !mainWindow.destroyed) {
            return;
          }
          const restoreGeneration = hubWindow.replace();
          destroyWindow(mainWindow);
          if (canRestorePreviousHub(attempt.previousHub, attempt.previousConnectionFailed)) {
            startRestorePreviousHub(attempt.previousHub, restoreGeneration);
          } else if (!quitting && !switchingHub && !setupOpen) {
            quitting = true;
            appQuit();
          }
        };
        if (isCurrentSetupAttempt(attempt.id, generation, target.url.href)) {
          if (switchingHub) {
            persistFailedWhileSwitching = true;
            if (!deferredSetupRollback || deferredSetupRollback.generation !== generation || attempt.id >= deferredSetupRollback.attemptId) {
              deferredSetupRollback = { attemptId: attempt.id, generation, hubHref: target.url.href, run: rollbackUnpersistedHub };
            }
          } else {
            rollbackUnpersistedHub();
          }
        } else if (generation === hubWindow.generation && hub?.url.href === target.url.href) {
          coverage.sameGenStaleFailureIgnored++;
        }
        if (activeConnection === attempt) activeConnection = undefined;
        finishAttemptLifecycle(attempt.id);
        return;
      }
      if (!quitting) {
        savedHub = target;
        recordPersistedHub(target, false);
        if (generation === hubWindow.generation && hub?.url.href === target.url.href) {
          if (deferredSetupRollback && deferredSetupRollback.generation === generation && (deferredSetupRollback.attemptId <= attempt.id || deferredSetupRollback.hubHref === target.url.href)) {
            deferredSetupRollback = undefined;
            coverage.sameGenSaveSupersededRollback++;
          }
        } else if (switchingHub) {
          pendingPersistedReconcile = true;
        } else if (!latestSetupAttempt) {
          reconcileToPersistedHub();
        }
      }
      if (generation !== hubWindow.generation || hub?.url.href !== target.url.href || loadedWindow !== mainWindow || loadedWindow.destroyed) {
        if (activeConnection === attempt) activeConnection = undefined;
        finishAttemptLifecycle(attempt.id);
        return;
      }
      if (activeConnection === attempt) activeConnection = undefined;
      finishAttemptLifecycle(attempt.id);
      setupOpen = false;
    };

    const closeSetup = () => {
      if (!setupOpen) return;
      setupOpen = false;
      if (quitting) return;
      const attempt = activeConnection;
      if (attempt && !attempt.persisting) {
        coverage.setupCloseDuringPendingLoad++;
        if (attempt.sameLiveHub) coverage.sameGenRetryCloseDuringPendingLoad++;
        activeConnection = undefined;
        const currentGeneration = attempt.generation === hubWindow.generation;
        const currentOwner = hub === attempt.next || hub === attempt.previousHub;
        const currentAttempt = isCurrentSetupAttempt(attempt.id, attempt.generation, attempt.next.url.href);
        if (currentGeneration && currentOwner && currentAttempt && !switchingHub) {
          const resolved = resolveSetupRollbackTarget();
          attempt.previousHub = resolved.hub;
          attempt.previousConnectionFailed = resolved.connectionFailed;
          clearSetupAttemptState();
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
        clearSetupAttemptState();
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

    const steps = 28;
    for (let step = 0; step < steps && !quitting; step++) {
      const action = nextRand(11);
      const prevQuitCalls = quitCalls;
      const wasSwitching = switchingHub;

      if (action === 0) {
        // Open settings/setup if not switching (including while an older Settings window's store().update is still pending!)
        if (!switchingHub && !quitting) {
          if (!setupOpen) activeConnection = undefined;
          setupOpen = true;
        }
      } else if (action === 1 || action === 2) {
        // Start setup switch (including same-hub retry keeping the same generation while an older persist is still pending!)
        if (setupOpen && !switchingHub && !pendingSetupLoad && !activeConnection) {
          const retrySameHub = mainWindow && !mainWindow.destroyed && hub && pendingSetupPersists.some(p => p.generation === hubWindow.generation && p.target.url.href === hub!.url.href) && nextRand(2) === 0;
          const target = retrySameHub ? hub! : HUBS[1 + nextRand(2)]!;
          const sameLiveHub = Boolean(mainWindow && !mainWindow.destroyed && mainWindow.hub.url.href === target.url.href);
          const attemptId = ++nextSetupAttemptId;
          const previousHub = hub;
          const previousConnectionFailed = connectionFailed;
          let generation: number;
          let candidate: SimWindow;
          if (sameLiveHub) {
            generation = hubWindow.generation;
            candidate = mainWindow!;
            if (pendingSetupPersists.some(p => p.generation === generation && p.target.url.href === target.url.href)) {
              coverage.sameGenRetryOverlapped++;
            }
          } else {
            destroyWindow(mainWindow);
            clearSetupAttemptState();
            generation = hubWindow.replace();
            hub = target;
            candidate = createWindow(target);
            mainWindow = candidate;
          }
          latestSetupAttempt = { id: attemptId, generation, hubHref: target.url.href };
          pendingPersistedReconcile = false;
          if (deferredSetupRollback && (deferredSetupRollback.generation !== generation || deferredSetupRollback.attemptId < attemptId)) {
            deferredSetupRollback = undefined;
            coverage.sameGenSaveSupersededRollback++;
          }
          const attempt: SimAttempt = { id: attemptId, generation, next: target, previousHub, previousConnectionFailed, persisting: false, sameLiveHub };
          activeConnection = attempt;
          if (sameLiveHub && nextRand(2) === 0) {
            // Plain URL retry on reused mainWindow enters persistence immediately; token/pin retries enter pendingSetupLoad.
            attempt.persisting = true;
            pendingSetupPersists.push({ attempt, generation, target, loadedWindow: candidate, settled: false });
          } else {
            pendingSetupLoad = { attempt, generation, target, candidate, settled: false };
          }
        }
      } else if (action === 3) {
        // Setup load succeeds or fails
        if (pendingSetupLoad) settleSetupLoad(nextRand(2) === 0);
      } else if (action === 4) {
        // Settle any pending setup persist (in arbitrary order when multiple saves overlap!)
        if (pendingSetupPersists.length > 0) {
          const picked = pendingSetupPersists[nextRand(pendingSetupPersists.length)]!;
          settleSetupPersist(picked, nextRand(3) === 0);
        }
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
        // Start multi-hub HubSwitcher when setup is closed and a usable main window exists (including while setup persists are pending!)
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
          clearSetupAttemptState();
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
    while (guard++ < 80) {
      if (pendingSetupLoad) { settleSetupLoad(nextRand(2) === 0); continue; }
      if (pendingSetupPersists.length > 0) {
        // Allow BOTH success and failure for both same-generation and stale cross-generation persists!
        const nextPersist = pendingSetupPersists[0]!;
        settleSetupPersist(nextPersist, nextRand(2) === 0);
        continue;
      }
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
    assert.equal(pendingPersistedReconcile, false, `seed=${seed}: pendingPersistedReconcile leaked at quiescence`);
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
      assert.equal(savedHub?.url.href, hub?.url.href, `seed=${seed}: live hub drifted from saved hub (saved=${savedHub?.url.href}, live=${hub?.url.href})`);
    }
  }

  // Non-vacuity gates: prove every critical interleaving class was exercised across all 5000 seeds.
  assert.ok(coverage.persistFailWhileSwitchingThenCommit > 0, `expected persistFailWhileSwitchingThenCommit > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.persistFailWhileSwitchingThenFail > 0, `expected persistFailWhileSwitchingThenFail > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.sameGenRetryOverlapped > 0, `expected sameGenRetryOverlapped > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.sameGenStaleFailureIgnored > 0, `expected sameGenStaleFailureIgnored > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.sameGenRetryCloseDuringPendingLoad > 0, `expected sameGenRetryCloseDuringPendingLoad > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.crossGenPendingPersistRollback > 0, `expected crossGenPendingPersistRollback > 0, got ${JSON.stringify(coverage)}`);
  assert.ok(coverage.crossGenLateSaveReconciled > 0, `expected crossGenLateSaveReconciled > 0, got ${JSON.stringify(coverage)}`);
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
  let sawSequentialRetry = 0;

  for (let seed = 1; seed <= 24; seed++) {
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
    if (result.secondConnectResult !== undefined && result.switchResult !== undefined) sawSequentialRetry++;
  }

  assert.ok(sawHealthyLiveHub > 0, "real-main seeded suite must exercise healthy surviving/restored hubs");
  assert.ok(sawCleanQuit > 0, "real-main seeded suite must exercise clean windowless quits");
  assert.ok(sawActiveSwitchCommit + sawActiveSwitchFallback > 0, "real-main seeded suite must exercise persist-fail + active-switch races");
  assert.ok(sawSequentialRetry > 0, "real-main seeded suite must exercise sequential same-hub retries during active switch");
});

test("same-primary token auto-sign-in preserves saved multi-address hubRoute and hubId without running pickSavedRoute", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubAAlt = "https://hub-a-alt.example.test/";
  const relayA = "https://relay-a.example.test/";
  const savedRoute: SavedRouteSnapshot = {
    primary: hubA,
    hubId: "hub-alpha-id",
    alt: [hubAAlt],
    via: [relayA],
  };
  const healthMap: Record<string, MainScenarioHealthEntry> = {
    [`${hubA}api/v1/health`]: { body: { ok: true, hub_id: "hub-alpha-id" } },
    [`${hubAAlt}api/v1/health`]: { body: { ok: true, hub_id: "hub-alpha-id" } },
    [`${relayA}api/v1/health`]: { body: { ok: true, center: { hub_id: "hub-alpha-id" } } },
  };

  // 1. Settings auto-sign-in via https://P/#token=... keeps saved hubRoute on disk and in memory without calling pickSavedRoute,
  //    while a subsequent plain-URL retry still invokes pickSavedRoute and fails over to the saved alt route.
  const settingsResult = await runMainScenario(
    "autosignin-saved-route",
    { hub: hubA, hubRoute: savedRoute },
    undefined,
    {
      connectInput: `${hubA}#token=fresh-signin`,
      followUpInput: hubA,
      healthMap,
      switchHealthAfterStartup: { [`${hubA}api/v1/health`]: null },
    },
  );
  assert.equal(settingsResult.connectResult?.ok, true, "same-primary token auto-sign-in must succeed");
  assert.deepEqual(settingsResult.connectHealthRequests, [], "auto-sign-in must not invoke pickSavedRoute probes");
  assert.equal(settingsResult.secondConnectResult?.ok, true, "follow-up plain retry must succeed using the preserved saved route");
  assert.ok(settingsResult.healthRequests.length > 0, "follow-up non-auto-sign-in retry must still run pickSavedRoute");
  assert.equal(settingsResult.savedHub, hubA);
  assert.deepEqual(settingsResult.savedHubRoute, toHubGroup(savedRoute), "same-primary token auto-sign-in must preserve saved hubRoute, alt, via, and hubId");
  assert.equal(settingsResult.liveViews.length, 1);
  assert.equal(settingsResult.liveViews[0]?.url, hubAAlt, "follow-up plain retry must route to alt using the preserved in-memory hubRoute");

  // 2. Offline recovery auto-sign-in via https://P/#token=... also preserves saved hubRoute and loads the token URL directly.
  const recoveryResult = await runMainScenario(
    "autosignin-saved-route",
    { hub: hubA, hubRoute: savedRoute },
    undefined,
    {
      connectInput: `${hubA}#token=recover-signin`,
      healthMap,
      switchHealthAfterStartup: { [`${hubA}api/v1/health`]: null },
      failInitialLoad: true,
    },
  );
  assert.equal(recoveryResult.connectResult?.ok, true, "offline recovery token auto-sign-in must succeed");
  assert.deepEqual(recoveryResult.connectHealthRequests, [], "offline recovery auto-sign-in must not invoke pickSavedRoute");
  assert.equal(recoveryResult.savedHub, hubA);
  assert.deepEqual(recoveryResult.savedHubRoute, toHubGroup(savedRoute), "offline recovery token auto-sign-in must preserve saved hubRoute and hubId");
  assert.equal(recoveryResult.liveViews.length, 1);
  assert.equal(recoveryResult.liveViews[0]?.url, `${hubA}#token=recover-signin`, "offline recovery auto-sign-in must load the primary token URL directly");
});

test("same-primary single-candidate persona://pair auto-sign-in preserves saved hubRoute when hubId matches or is omitted", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubAAlt = "https://hub-a-alt.example.test/";
  const relayA = "https://relay-a.example.test/";
  const savedRoute: SavedRouteSnapshot = {
    primary: hubA,
    hubId: "hub-alpha-id",
    alt: [hubAAlt],
    via: [relayA],
  };
  const healthMap: Record<string, MainScenarioHealthEntry> = {
    [`${hubA}api/v1/health`]: { body: { ok: true, hub_id: "hub-alpha-id" } },
    [`${hubAAlt}api/v1/health`]: { body: { ok: true, hub_id: "hub-alpha-id" } },
    [`${relayA}api/v1/health`]: { body: { ok: true, center: { hub_id: "hub-alpha-id" } } },
  };

  const withMatchingHubId = await runMainScenario(
    "autosignin-saved-route",
    { hub: hubA, hubRoute: savedRoute },
    undefined,
    {
      connectInput: `persona://pair?url=${encodeURIComponent(hubA)}&token=pair-same-id&hub=hub-alpha-id`,
      healthMap,
      switchHealthAfterStartup: { [`${hubA}api/v1/health`]: null },
    },
  );
  assert.equal(withMatchingHubId.connectResult?.ok, true);
  assert.deepEqual(withMatchingHubId.connectHealthRequests, [], "matching-hubId pair auto-sign-in must not invoke pickSavedRoute");
  assert.equal(withMatchingHubId.savedHub, hubA);
  assert.deepEqual(withMatchingHubId.savedHubRoute, toHubGroup(savedRoute), "matching hubId pair link must preserve saved hubRoute");
  assert.equal(withMatchingHubId.liveViews[0]?.url, `${hubA}#token=pair-same-id`);

  const withoutHubId = await runMainScenario(
    "autosignin-saved-route",
    { hub: hubA, hubRoute: savedRoute },
    undefined,
    {
      connectInput: `persona://pair?url=${encodeURIComponent(hubA)}&token=pair-no-id`,
      healthMap,
      switchHealthAfterStartup: { [`${hubA}api/v1/health`]: null },
    },
  );
  assert.equal(withoutHubId.connectResult?.ok, true);
  assert.deepEqual(withoutHubId.connectHealthRequests, [], "omitted-hubId pair auto-sign-in must not invoke pickSavedRoute");
  assert.equal(withoutHubId.savedHub, hubA);
  assert.deepEqual(withoutHubId.savedHubRoute, toHubGroup(savedRoute), "pair link without hubId must preserve saved hubRoute");
  assert.equal(withoutHubId.liveViews[0]?.url, `${hubA}#token=pair-no-id`);
});

test("auto-sign-in with conflicting hubId, unpinned saved route plus explicit hubId, or different primary never reuses the old hubRoute", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubB = "https://hub-b.example.test/";
  const hubAAlt = "https://hub-a-alt.example.test/";
  const relayA = "https://relay-a.example.test/";
  const savedRoute: SavedRouteSnapshot = {
    primary: hubA,
    hubId: "hub-alpha-id",
    alt: [hubAAlt],
    via: [relayA],
  };
  const unpinnedSavedRoute: SavedRouteSnapshot = {
    primary: hubA,
    alt: [hubAAlt],
  };
  const healthMap: Record<string, MainScenarioHealthEntry> = {
    [`${hubA}api/v1/health`]: { body: { ok: true, hub_id: "hub-alpha-id" } },
    [`${hubAAlt}api/v1/health`]: { body: { ok: true, hub_id: "hub-alpha-id" } },
    [`${relayA}api/v1/health`]: { body: { ok: true, center: { hub_id: "hub-alpha-id" } } },
  };

  const conflictingHubId = await runMainScenario(
    "autosignin-saved-route",
    { hub: hubA, hubRoute: savedRoute },
    undefined,
    {
      connectInput: `persona://pair?url=${encodeURIComponent(hubA)}&token=pair-other-id&hub=hub-beta-id`,
      healthMap,
    },
  );
  assert.equal(conflictingHubId.connectResult?.ok, false, "a link for another hub must not connect to the hub that answers");
  assert.equal(conflictingHubId.connectResult?.error, "This hub does not match the pairing link.");
  assert.deepEqual(conflictingHubId.savedHubRoute, savedRoute, "a rejected link must leave the saved route unchanged");

  const replacedHub = await runMainScenario(
    "autosignin-saved-route",
    { hub: hubA, hubRoute: savedRoute },
    undefined,
    {
      connectInput: `persona://pair?url=${encodeURIComponent(hubA)}&token=pair-other-id&hub=hub-beta-id`,
      healthMap,
      switchHealthAfterStartup: { [`${hubA}api/v1/health`]: { body: { ok: true, hub_id: "hub-beta-id" } } },
    },
  );
  assert.equal(replacedHub.connectResult?.ok, true);
  assert.equal(replacedHub.savedHub, hubA);
  assert.deepEqual(replacedHub.savedHubRoute, toHubGroup({ primary: hubA, hubId: "hub-beta-id" }), "another hub at the same address must not inherit the old routes");

  const unpinnedMismatch = await runMainScenario(
    "autosignin-saved-route",
    { hub: hubA, hubRoute: unpinnedSavedRoute },
    undefined,
    {
      connectInput: `persona://pair?url=${encodeURIComponent(hubA)}&token=pair-explicit-id&hub=hub-beta-id`,
      healthMap,
    },
  );
  assert.equal(unpinnedMismatch.connectResult?.ok, false);
  assert.deepEqual(unpinnedMismatch.savedHubRoute, unpinnedSavedRoute, "a rejected link must not add its hub identifier to the saved route");

  const differentPrimaryToken = await runMainScenario(
    "autosignin-saved-route",
    { hub: hubA, hubRoute: savedRoute },
    undefined,
    {
      connectInput: `${hubB}#token=other-hub-signin`,
      healthMap,
    },
  );
  assert.equal(differentPrimaryToken.connectResult?.ok, true);
  assert.equal(differentPrimaryToken.savedHub, hubB);
  assert.equal(differentPrimaryToken.savedHubRoute, undefined, "different primary token link must never reuse hub A's saved hubRoute");

  const differentPrimarySameHubId = await runMainScenario(
    "autosignin-saved-route",
    { hub: hubA, hubRoute: savedRoute },
    undefined,
    {
      connectInput: `persona://pair?url=${encodeURIComponent(hubB)}&token=other-primary-same-id&hub=hub-alpha-id`,
      healthMap: { ...healthMap, [`${hubB}api/v1/health`]: { body: { ok: true, hub_id: "hub-alpha-id" } } },
    },
  );
  assert.equal(differentPrimarySameHubId.connectResult?.ok, true);
  assert.equal(differentPrimarySameHubId.savedHub, hubB);
  assert.deepEqual(
    differentPrimarySameHubId.savedHubRoute,
    toHubGroup({ primary: hubB, hubId: "hub-alpha-id" }),
    "a matching hub identifier alone must not join two saved groups",
  );
});

test("a signed-in hub shares its sign-in with its other addresses through one-time handoffs until sign-out", async () => {
  const hubA = "https://hub-a.example.test/";
  const spare = "https://spare-a.example.test/";
  const replaced = "https://replaced.example.test/";
  const token = `jd_${"c3".repeat(24)}`;
  const answers = (hubId: string): MainScenarioHealthEntry => ({ body: { ok: true, hub_id: hubId } });
  const firstPartition = hubPartition(parseHubAddress(hubA));
  const linked = "https://linked.example.test/";
  const linkedRoute = { primary: linked, hubId: "linked-id", addresses: [{ url: linked, source: "paired", enabled: true }, { url: hubA, source: "mesh", enabled: true, member: true }] };
  const { groupSteps: steps } = await runMainScenario("group-sign-in", { hub: hubA, hubRoutes: { [linked]: linkedRoute } }, undefined, {
    healthMap: { [`${hubA}api/v1/health`]: answers("hub-a-id"), [`${spare}api/v1/health`]: answers("hub-a-id"), [`${replaced}api/v1/health`]: answers("other-id") },
    report: { hubId: "hub-a-id", hubName: "Home", endpoints: [hubA, spare, replaced], mesh: [{ hubId: "linked-id", online: true, endpoints: [linked] }], deviceToken: token },
    targetURL: spare,
    mismatchURL: replaced,
    firstPartition,
    linkedPartition: hubPartition(parseHubAddress(linked)),
  });
  assert.ok(steps);
  assert.equal(steps.takeBeforeSignIn, undefined);
  const saved = steps.stateAfterReport as { hub: string; hubRoute: SavedRouteSnapshot & { addresses: { url: string; source: string }[] } };
  assert.equal(saved.hub, hubA);
  assert.equal(saved.hubRoute.hubId, "hub-a-id");
  assert.deepEqual(saved.hubRoute.addresses.map(entry => [entry.url, entry.source]), [[hubA, "paired"], [spare, "mesh"], [replaced, "mesh"], [linked, "mesh"]]);
  assert.deepEqual(saved.hubRoute.alt, [spare, replaced]);
  assert.ok(!String(steps.stateText).includes("jd_"), "desktop state must never contain a device token");
  assert.ok(String(steps.signInsText).includes("hub-a-id") && !String(steps.signInsText).includes("jd_"));
  const [group] = steps.groups as { current: boolean; activeUrl: string; hubName: string }[];
  assert.deepEqual([group?.current, group?.activeUrl, group?.hubName], [true, hubA, "Home"]);

  assert.deepEqual(steps.useMismatch, { ok: false, error: "different_hub" });
  assert.deepEqual(steps.use, { ok: true });
  assert.equal(steps.targetURL, spare, "the address must load without a token in its URL");
  assert.equal(steps.foreignFrameTake, undefined);
  assert.equal(steps.take, token);
  assert.equal(steps.takeAgain, undefined);
  assert.equal(steps.takeAfterReload, token);
  assert.equal((steps.groupsAfterUse as { activeUrl: string }[])[0]?.activeUrl, spare);

  assert.equal(steps.takeAfterSignOut, undefined);
  assert.equal(steps.takeAfterSignOutReload, undefined);
  assert.equal(steps.signInsAfterSignOut, "");
  assert.deepEqual(steps.clearedStorage, [[firstPartition, ["cookies", "localstorage", "indexdb"]]]);
});

test("a pairing link that starts the app reaches Local Settings and keeps the hub's next key", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubB = "https://hub-b.example.test:18662/";
  const [pin, next] = ["A".repeat(43), "B".repeat(43)];
  const newLink = `persona://pair?url=${encodeURIComponent(hubB)}&tls=18662&fp=${pin}&fp_next=${next}&token=jp_new`;
  const { groupSteps: steps, connectResult, savedHubRoute } = await runMainScenario("cold-start-pairing-link", { hub: hubA, hubRoute: { primary: hubA, hubId: "hub-a-id" } }, undefined, {
    healthMap: { [`${hubA}api/v1/health`]: { body: { ok: true, hub_id: "hub-a-id" } } }, newLink,
  });
  assert.equal(steps?.offered, newLink);
  assert.deepEqual(steps?.loadedBeforeConfirm, []);
  assert.equal(connectResult?.ok, true);
  assert.deepEqual((savedHubRoute as HubGroup | undefined)?.addresses, [{ url: hubB, source: "paired", enabled: true, pin, pinNext: next }]);
});

test("while the hub is unreachable, address settings check pairing links and can connect to the saved address again", async () => {
  const hubA = "https://hub-a.example.test/";
  const spare = "https://spare-a.example.test/";
  const answers = (hubId: string): MainScenarioHealthEntry => ({ body: { ok: true, hub_id: hubId } });
  const link = (url: string, hub = "") => `persona://pair?url=${encodeURIComponent(url)}&token=jp_add${hub && `&hub=${hub}`}`;
  const { groupSteps: steps } = await runMainScenario("address-settings-offline", { hub: hubA, hubRoute: { primary: hubA, hubId: "hub-a-id", addresses: [{ url: hubA, source: "paired", enabled: true }] } }, undefined, {
    healthMap: {
      [`${hubA}api/v1/health`]: answers("hub-a-id"), [`${spare}api/v1/health`]: answers("hub-a-id"),
      ["https://stranger.example.test/api/v1/health"]: answers("other-id"),
    },
    links: [link("https://stranger.example.test/", "hub-a-id"), link("https://silent.example.test/", "hub-a-id"), link(spare, "hub-b-id"), link(spare), link(spare, "hub-a-id")],
  });
  assert.ok(steps);
  assert.deepEqual(steps.links, [
    { ok: false, error: "different_hub" }, { ok: false, error: "unreachable" }, { ok: false, error: "different_hub" }, { ok: false, error: "different_hub" }, { ok: true },
  ]);
  assert.deepEqual(steps.addresses, [hubA, spare]);
  assert.equal(steps.inUseBefore, undefined);
  assert.deepEqual(steps.use, { ok: true });
  assert.equal(steps.shown, hubA);
});

test("a hub that reports another server's address and key affects neither opening nor pairing that server", async () => {
  const hubA = "https://hub-a.example.test/";
  const claimed = "https://claimed.example.test/";
  const answers = (id: string) => ({ body: { ok: true, hub_id: id } });
  for (const member of [true, false]) {
    for (const links of [undefined, [`persona://pair?url=${encodeURIComponent(claimed)}&hub=claimed-id&token=jp_new`]]) {
      const addresses = [{ url: hubA, source: "paired", enabled: true }, { url: claimed, source: "mesh", enabled: true, member, pin: "C".repeat(43) }];
      const { groupSteps: steps } = await runMainScenario("claimed-server", { hub: hubA, hubRoute: { primary: hubA, hubId: "hub-a-id", addresses } }, undefined, {
        healthMap: { [`${hubA}api/v1/health`]: answers("hub-a-id"), [`${claimed}api/v1/health`]: answers("claimed-id") },
        otherHub: claimed,
        ...(links ? { links } : {}),
      });
      assert.deepEqual(steps, { opened: { ok: true }, shown: claimed, limitedToReportedKey: false, firstRemoved: true, staysRemoved: true });
    }
  }
});

test("a page cannot change a saved group without the user's answer or take over another hub's group", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubB = "https://hub-b.example.test:18662/";
  const pin = "A".repeat(43);
  const copiedPin = "C".repeat(43);
  const saved = { primary: hubB, hubId: "hub-b-id", addresses: [{ url: hubB, source: "paired", enabled: true, pin }, { url: "https://spare-b.example.test/", source: "manual", enabled: true }] };
  const link = (url: string, hub: string, extra = "") => `persona://pair?url=${encodeURIComponent(url)}&hub=${hub}&token=jp_page${extra}`;
  const links = [
    link(hubA, "hub-a-id", `&alt=${encodeURIComponent("https://stranger.example.test/")}`),
    link(hubB, "hub-b-id", `&tls=18662&fp=${copiedPin}`),
    link(hubB, "hub-b-id", `&tls=18662&fp=${pin}&fp_next=${copiedPin}`),
    link(hubA, "hub-b-id"),
  ];
  const { groupSteps: steps } = await runMainScenario("page-changes-groups", { hub: hubA, hubRoute: { primary: hubA, hubId: "hub-a-id", addresses: [{ url: hubA, source: "paired", enabled: true }] }, hubRoutes: { [hubB]: saved } }, undefined, {
    healthMap: { [`${hubA}api/v1/health`]: { body: { ok: true, hub_id: "hub-b-id" } } },
    otherHub: hubB,
    links,
    report: { hubId: "hub-b-id", endpoints: [hubA, hubB], mesh: [], deviceToken: `jd_${"d4".repeat(24)}` },
  });
  assert.ok(steps);
  assert.deepEqual(steps.answers, Array(4).fill({ ok: false, cancelled: true }));
  assert.equal(steps.offered, links.at(-1));
  const questions = steps.questions as { detail: string; cancelId: number; defaultId: number }[];
  assert.deepEqual(questions.map(question => question.detail), ["stranger.example.test", "hub-b.example.test:18662 (new certificate)", "hub-b.example.test:18662 (new certificate)"]);
  assert.ok(questions.every(question => question.cancelId === 1 && question.defaultId === 1));
  assert.equal(steps.unchanged, true);
  const routes = steps.routesAfterReport as Record<string, typeof saved>;
  assert.deepEqual(routes[hubB]?.addresses, saved.addresses);
  assert.equal(routes[hubA], undefined);
  assert.equal((steps.currentAfterReport as typeof saved).hubId, "hub-a-id");
  assert.ok(!(steps.routesAfterRemove as string[]).includes(hubB));
  assert.deepEqual((steps.routesAfterUndo as Record<string, typeof saved>)[hubB]?.addresses, saved.addresses);
});

test("a plain address keeps its hub until the user connects again, and a new key limits the open window at once", async () => {
  const hubA = "https://hub-a.example.test/";
  const { cert, pin } = makeSelfSignedCert();
  for (const keyFromSettings of [false, true]) {
    const { groupSteps: steps, connectResult } = await runMainScenario("plain-address", { hub: hubA }, undefined, {
      healthMap: { [`${hubA}api/v1/health`]: { body: { ok: true, hub_id: "hub-a-id" } } },
      report: { hubId: "hub-a-id", endpoints: [], mesh: [], deviceToken: `jd_${"d4".repeat(24)}` },
      laterReport: { hubId: "hub-new-id", endpoints: [], mesh: [], deviceToken: `jd_${"e5".repeat(24)}` },
      acceptQuestions: true,
      keyFromSettings,
      certificate: cert.replace(/-----[^-]+-----|\s/g, ""),
      links: ["jp_key", `jp_alt&alt=${encodeURIComponent("https://spare.example.test/")}`]
        .map(token => `persona://pair?url=${encodeURIComponent(hubA)}&hub=hub-new-id&tls=443&fp=${pin}&token=${token}`),
    });
    assert.ok(steps);
    assert.deepEqual(steps.afterEarlySignOut, ["", undefined]);
    assert.equal(steps.hubId, "hub-a-id");
    assert.equal(steps.hubIdAfterClaim, "hub-a-id");
    assert.equal(connectResult?.ok, true);
    assert.equal(steps.hubIdAfterConnect, "hub-new-id");
    assert.equal(steps.blockedBeforeKey, false);
    assert.equal((steps.paired as { ok: boolean }).ok, true);
    assert.deepEqual(steps.blockedAfterKey, [true, false]);
    assert.equal((steps.linked as { ok: boolean }).ok, true);
    const kept = steps.savedAfterLink as { hubName?: string; addresses: { url: string }[] };
    assert.equal(kept.hubName, "Renamed");
    assert.deepEqual(kept.addresses.map(entry => entry.url), [hubA, "https://spare.example.test/"]);
  }
});

test("an opened pairing link signs in to its known hub directly and asks before connecting to a new one", async () => {
  const hubA = "https://hub-a.example.test/";
  const hubB = "https://hub-b.example.test/";
  const result = await runMainScenario("opened-pairing-link", { hub: hubA, hubRoute: { primary: hubA, hubId: "hub-a-id" } }, undefined, {
    healthMap: {
      [`${hubA}api/v1/health`]: { body: { ok: true, hub_id: "hub-a-id" } },
      [`${hubB}api/v1/health`]: { body: { ok: true, hub_id: "hub-b-id" } },
    },
    knownLink: `persona://pair?url=${encodeURIComponent(hubA)}&hub=hub-a-id&token=jp_known`,
    newLink: `persona://pair?url=${encodeURIComponent(hubB)}&hub=hub-b-id&token=jp_new`,
  });
  const steps = result.groupSteps!;
  assert.equal(steps.knownSetupOpens, 0);
  assert.equal(steps.knownURL, `${hubA}#token=jp_known`);
  assert.deepEqual(steps.loadedBeforeConfirm, [], "a new hub must wait for the user to press Connect");
  assert.match(String(steps.offered), /jp_new/);
  assert.equal(steps.offeredAgain, undefined);
  assert.equal(result.connectResult?.ok, true);
  assert.equal(steps.connectedURL, `${hubB}#token=jp_new`);
  assert.equal(result.savedHub, hubB);
  assert.equal(result.savedHubRoute?.hubId, "hub-b-id");
});
