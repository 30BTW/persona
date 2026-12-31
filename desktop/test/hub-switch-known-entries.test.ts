import { toHubGroup } from "../src/hub-group.js";
import assert from "node:assert/strict";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { Worker } from "node:worker_threads";
import { applyKnownHubEntries, type HubHandoffEntry } from "../src/hub-switch.js";

test("removing a hub by primary address removes its alt address and blocks alt-address resurrection", () => {
  const primary = "https://center.example";
  const alt = "https://alt.example";
  const other = "https://other.example";
  const retained = new Map<string, { primary: string; alts: Set<string> }>([
    [`${primary}/`, { primary: `${primary}/`, alts: new Set([`${alt}/`]) }],
  ]);
  const removedCalls: string[] = [];
  const resolvePrimary = (address: string): string | undefined => {
    for (const entry of retained.values()) {
      if (entry.primary === address || entry.alts.has(address)) return entry.primary;
    }
    return undefined;
  };
  const onRemoved = (address: string) => {
    removedCalls.push(address);
    // Production main.ts forgets the retained view inside onRemoved, so resolvePrimary
    // can no longer see the alt -> primary mapping afterwards if it was only in retainedHub.
    for (const [key, entry] of retained) {
      if (entry.primary === address || entry.alts.has(address)) retained.delete(key);
    }
  };

  const hubLabels = new Map<string, string>([
    [alt, "Alt Label"],
    [other, "Other Hub"],
  ]);
  const entries: HubHandoffEntry[] = [
    { removed: primary, at: 200 },
    { url: alt, label: "Resurrected Alt", added: 100 },
    { url: other, label: "Other Updated", added: 150 },
  ];

  const recent = applyKnownHubEntries({
    entries,
    recentHubs: [alt, other],
    hubLabels,
    limit: 5,
    replacedInSetup: false,
    activeKey: other,
    resolvePrimary,
    isRetained: address => Boolean(resolvePrimary(address)),
    onRemoved,
  });

  assert.deepEqual(recent, [other], "removed hub's alt address must be evicted and not resurrected");
  assert.equal(hubLabels.has(alt), false, "removed hub's alt label must not be kept or re-added");
  assert.equal(hubLabels.get(other), "Other Updated");
  assert.deepEqual(removedCalls, [`${primary}/`]);
});

test("removing a hub by one alt address evicts primary and sibling alt addresses and suppresses removed activeKey", () => {
  const primary = "https://center.example";
  const alt1 = "https://alt-1.example";
  const alt2 = "https://alt-2.example";
  const resolvePrimary = (address: string): string | undefined => {
    if ([`${primary}/`, `${alt1}/`, `${alt2}/`].includes(address)) return `${primary}/`;
    return undefined;
  };

  const hubLabels = new Map<string, string>([
    [primary, "Center"],
    [alt1, "Alt 1"],
    [alt2, "Alt 2"],
  ]);
  const entries: HubHandoffEntry[] = [
    { removed: alt1, at: 300 },
    { url: alt2, label: "Sibling Alt", added: 100 },
    { url: primary, label: "Center Resurrect", added: 100 },
  ];

  const recent = applyKnownHubEntries({
    entries,
    recentHubs: [primary, alt2],
    hubLabels,
    limit: 5,
    replacedInSetup: false,
    activeKey: alt2,
    resolvePrimary,
    isRetained: () => false,
    onRemoved: () => {},
  });

  assert.deepEqual(recent, [], "removing via one alt must evict primary, sibling alts, and matching activeKey");
  assert.equal(hubLabels.size, 0, "all labels associated with the removed hub must be cleared");
});

const localesDir = join(import.meta.dirname, "..", "..", "src", "locales");

interface SavedStateSnapshot {
  readonly hub?: string;
  readonly hubRoute?: {
    readonly primary: string;
    readonly hubId?: string;
    readonly alt?: readonly string[];
    readonly via?: readonly string[];
  };
  readonly hubRoutes?: Record<string, {
    readonly primary: string;
    readonly hubId?: string;
    readonly alt?: readonly string[];
    readonly via?: readonly string[];
  }>;
  readonly recentHubs?: readonly string[];
  readonly hubLabels?: Record<string, string>;
}

interface RosterSnapshotEntry {
  readonly url: string;
  readonly aliases: readonly string[];
  readonly label: string;
}

interface ViaMainScenarioResult {
  readonly liveViews: ReadonlyArray<{ readonly url: string; readonly visible: boolean }>;
  readonly totalCreatedViews: number;
  readonly loadCounts: Readonly<Record<string, number>>;
  readonly rosters: readonly RosterSnapshotEntry[];
  readonly badges: Readonly<Record<string, number>>;
  readonly switchResult?: { readonly ok: boolean; readonly error?: string };
  readonly connectResult?: { readonly ok: boolean; readonly error?: string };
  readonly saved: SavedStateSnapshot | undefined;
}

const VIA_MAIN_HARNESS = `
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { parentPort, workerData } from "node:worker_threads";

const { userData, localesDir, mainUrl, scenario, healthMap, failLoadUrls, targetUrl, connectInput } = workerData;

const state = {
  inFlightReads: 0,
  inFlightWrites: 0,
  inFlightLoads: 0,
  inFlightCloses: 0,
  seq: 0,
  startupErrors: [],
  hosts: [],
  views: [],
  setupWindows: [],
  ipcHandlers: new Map(),
  sessions: new Map(),
  nextContentsId: 1,
  loadCounts: new Map(),
  failLoadSet: new Set(failLoadUrls ?? []),
};

const waiters = new Set();
function note() {
  state.seq++;
  for (const wake of waiters) wake();
  waiters.clear();
}
function waitActivity(maxMs) {
  return new Promise(resolve => {
    let done = false;
    const finish = () => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      waiters.delete(finish);
      resolve();
    };
    const timer = setTimeout(finish, maxMs);
    waiters.add(finish);
  });
}
async function flushTurn() {
  for (let i = 0; i < 6; i++) await Promise.resolve();
  await new Promise(resolve => setImmediate(resolve));
  for (let i = 0; i < 6; i++) await Promise.resolve();
}
function activeOps() {
  return state.inFlightReads + state.inFlightWrites + state.inFlightLoads + state.inFlightCloses;
}
async function waitQuiescent(label, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs;
  let stable = 0;
  let last = state.seq;
  while (Date.now() < deadline) {
    if (state.startupErrors.length) throw new Error("Startup error (" + label + "): " + state.startupErrors.join(" | "));
    await flushTurn();
    if (activeOps() === 0 && state.seq === last) {
      if (++stable >= 3) return;
    } else {
      stable = 0;
      last = state.seq;
      if (activeOps() > 0) await waitActivity(Math.min(25, Math.max(1, deadline - Date.now())));
    }
  }
  throw new Error("Timed out waiting for quiescence: " + label);
}
async function waitFor(predicate, label, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (state.startupErrors.length) throw new Error("Startup error (" + label + "): " + state.startupErrors.join(" | "));
    const val = predicate();
    if (val) return val;
    await waitActivity(Math.min(25, Math.max(1, deadline - Date.now())));
  }
  throw new Error("Timed out waiting for: " + label);
}

function makeSession(partition) {
  const key = partition || "__default__";
  if (state.sessions.has(key)) return state.sessions.get(key);
  const ses = {
    partition: key,
    webRequest: { onBeforeRequest() {}, onErrorOccurred() {} },
    setCertificateVerifyProc() {},
    setPermissionRequestHandler() {},
    setPermissionCheckHandler() {},
    setDisplayMediaRequestHandler() {},
    async closeAllConnections() {
      state.inFlightCloses++;
      note();
      try { await Promise.resolve(); }
      finally { state.inFlightCloses--; note(); }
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
    const self = this;
    this.mainFrame = { detached: false, parent: null, get url() { return self._url; } };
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
    state.loadCounts.set(url, (state.loadCounts.get(url) ?? 0) + 1);
    this._loading = true;
    state.inFlightLoads++;
    note();
    try {
      await Promise.resolve();
      if (state.failLoadSet.has(url)) throw new Error("ERR_CONNECTION_REFUSED");
      if (this._destroyed) throw new Error("ERR_ABORTED");
      this._url = url;
      this.emit("did-finish-load");
    } finally {
      this._loading = false;
      state.inFlightLoads--;
      note();
    }
  }
  close() {
    if (this._destroyed) return;
    this._destroyed = true;
    note();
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
  close() { if (!this._destroyed) this.destroy(); }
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
  setVisible(value) { this._visible = Boolean(value); note(); }
  getVisible() { return this._visible; }
  setBounds() {}
}

class FakeBrowserWindow extends EventEmitter {
  constructor(opts = {}) {
    super();
    this._destroyed = false;
    this._visible = Boolean(opts.show);
    this.webContents = new FakeWebContents(opts.webPreferences?.partition);
    state.setupWindows.push(this);
  }
  isDestroyed() { return this._destroyed; }
  isVisible() { return !this._destroyed && this._visible; }
  isMinimized() { return false; }
  isFocused() { return false; }
  setMenu() {}
  show() { if (!this._destroyed) this._visible = true; }
  focus() {}
  restore() {}
  async loadURL(url) { this.webContents._url = url; this.emit("ready-to-show"); }
  close() { this.destroy(); }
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
  const event = { defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  app.emit("before-quit", event);
  for (const w of state.setupWindows) if (!w.isDestroyed()) w.destroy();
  for (const h of state.hosts) if (!h.isDestroyed()) h.destroy();
};
app.dock = { setBadge() {}, bounce() { return 1; }, cancelBounce() {} };

const nativeTheme = new EventEmitter();
nativeTheme.shouldUseDarkColors = false;
nativeTheme.themeSource = "system";

const electronStub = {
  app,
  autoUpdater: new EventEmitter(),
  BaseWindow: FakeBaseWindow,
  BrowserWindow: FakeBrowserWindow,
  WebContentsView: FakeWebContentsView,
  ipcMain: {
    handle(channel, fn) { state.ipcHandlers.set(channel, fn); },
    removeHandler(channel) { state.ipcHandlers.delete(channel); },
    on() {},
    removeListener() {},
  },
  Menu: { buildFromTemplate: t => t, setApplicationMenu() {}, getApplicationMenu: () => null },
  Tray: class FakeTray extends EventEmitter {
    constructor() { super(); }
    isDestroyed() { return false; }
    setToolTip() {}
    setContextMenu() {}
  },
  nativeTheme,
  nativeImage: { createFromPath: () => ({ isEmpty: () => true, resize: () => ({}) }), createFromBuffer: () => ({}), createFromDataURL: () => ({ isEmpty: () => true, resize: () => ({}) }) },
  net: { isOnline: () => true, fetch: async () => new Response("") },
  protocol: { registerSchemesAsPrivileged() {}, handle() {} },
  screen: { getAllDisplays: () => [{ workArea: { x: 0, y: 0, width: 1440, height: 900 } }], getPrimaryDisplay: () => ({ id: 1 }) },
  safeStorage: { isEncryptionAvailable: () => true, getSelectedStorageBackend: () => "keychain", encryptString: text => Buffer.from(text, "utf8").map(byte => byte ^ 0x5a), decryptString: sealed => Buffer.from(sealed.map(byte => byte ^ 0x5a)).toString("utf8") },
  shell: { openExternal: async () => {} },
  powerMonitor: Object.assign(new EventEmitter(), { getSystemIdleTime: () => 0 }),
  powerSaveBlocker: { start: () => 1, stop() {}, isStarted: () => false },
  Notification: Object.assign(class FakeNotification extends EventEmitter { show() {} close() {} }, { isSupported: () => true }),
  dialog: { showMessageBoxSync: () => 1, showErrorBox(title, content) { state.startupErrors.push(title + ": " + content); } },
  desktopCapturer: { getSources: async () => [] },
  clipboard: { writeText() {} },
  crashReporter: { start() {} },
  session: { fromPartition: makeSession },
  webContents: { getAllWebContents: () => [] },
};

const httpsStub = {
  request(urlObj) {
    const req = new EventEmitter();
    const href = typeof urlObj === "string" ? urlObj : urlObj.href;
    let destroyed = false;
    req.destroy = () => { destroyed = true; };
    req.end = () => {
      const entry = healthMap?.[href];
      const deliver = () => {
        if (destroyed) return;
        if (!entry) {
          req.emit("error", Object.assign(new Error("ERR_CONNECTION_REFUSED"), { code: "ERR_CONNECTION_REFUSED" }));
          return;
        }
        const res = new EventEmitter();
        res.statusCode = entry.status ?? 200;
        res.destroy = () => {};
        req.emit("response", res);
        res.emit("data", Buffer.from(JSON.stringify(entry.body), "utf8"));
        res.emit("end");
      };
      if (entry?.delayMs) setTimeout(deliver, entry.delayMs);
      else queueMicrotask(deliver);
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
    if (specifier === "node:https") return { url: "stub:https", shortCircuit: true };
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
        'export async function loadStrings() {',
        '  return JSON.parse(await readFile(join(globalThis.__LOCALES_DIR__, "en.json"), "utf8"));',
        '}',
      ].join("\\n");
      return { format: "module", source: body, shortCircuit: true };
    }
    return nextLoad(url, context);
  },
});

const storeModule = await import(new URL("./store.js", mainUrl).href);
const origRead = storeModule.JSONStore.prototype.read;
storeModule.JSONStore.prototype.read = async function () {
  state.inFlightReads++; note();
  try { return await origRead.call(this); }
  finally { state.inFlightReads--; note(); }
};
const origUpdate = storeModule.JSONStore.prototype.update;
storeModule.JSONStore.prototype.update = async function (patch) {
  state.inFlightWrites++; note();
  try { return await origUpdate.call(this, patch); }
  finally { state.inFlightWrites--; note(); }
};

await import(mainUrl);

const liveViews = () => state.views.filter(v => !v.webContents.isDestroyed());
const foregroundView = () => liveViews().find(v => v.getVisible());

function emitKnownHubs(view, entries) {
  const wc = view.webContents;
  wc.ipc.emit("desktop:known-hubs", { sender: wc, senderFrame: wc.mainFrame }, entries);
}
function emitBadge(view, value) {
  const wc = view.webContents;
  wc.ipc.emit("desktop:badge", { sender: wc, senderFrame: wc.mainFrame }, value);
}
function queryRosters(view) {
  const wc = view.webContents;
  const event = { sender: wc, senderFrame: wc.mainFrame, returnValue: undefined };
  wc.ipc.emit("desktop:hub-rosters", event);
  return event.returnValue ?? [];
}
function queryBadges(view) {
  const wc = view.webContents;
  const event = { sender: wc, senderFrame: wc.mainFrame, returnValue: undefined };
  wc.ipc.emit("desktop:hub-badges", event);
  return event.returnValue ?? {};
}
async function invokeSwitchHub(view, rawUrl) {
  const wc = view.webContents;
  const fn = wc.ipc._handlers.get("desktop:switch-hub");
  if (!fn) throw new Error("desktop:switch-hub handler missing");
  return fn({ sender: wc, senderFrame: wc.mainFrame }, rawUrl);
}
async function readSaved() {
  try {
    return JSON.parse(await readFile(join(userData, "desktop-state.json"), "utf8"));
  } catch {
    return undefined;
  }
}

await waitFor(() => foregroundView()?.webContents.getURL(), "initial foreground view");
await waitQuiescent("initial startup");

let switchResult;
let connectResult;
if (scenario === "via-retained-dedupe-and-aliases") {
  const fg = foregroundView();
  emitBadge(fg, 4);
  emitKnownHubs(fg, [
    { url: "https://hub-a.example", label: "Hub Primary" },
    { url: "https://relay-a.example", label: "Hub Relay" },
  ]);
  await waitQuiescent("after syncKnownHubs with via member");
} else if (scenario === "via-remove-primary-evicts-unretained-via") {
  const fg = foregroundView();
  emitKnownHubs(fg, [
    { removed: "https://hub-b.example", at: 200 },
    { url: "https://relay-b.example", label: "Resurrected Relay", added: 100 },
  ]);
  await waitQuiescent("after primary removal against unretained via");
} else if (scenario === "via-remove-via-evicts-unretained-primary") {
  const fg = foregroundView();
  emitKnownHubs(fg, [
    { removed: "https://relay-b.example", at: 300 },
    { url: "https://hub-b.example", label: "Resurrected Primary", added: 100 },
  ]);
  await waitQuiescent("after via removal against unretained primary");
} else if (scenario === "via-remove-disposes-retained-background-view") {
  await waitFor(() => liveViews().length === 2, "prewarmed background hub-b view");
  await waitQuiescent("after prewarm");
  const fg = foregroundView();
  emitKnownHubs(fg, [
    { removed: "https://relay-b.example", at: 300 },
  ]);
  await waitQuiescent("after removing retained background hub by via address");
} else if (scenario === "via-cold-switch-preserves-route-and-hub-id") {
  const fg = foregroundView();
  switchResult = await invokeSwitchHub(fg, "https://relay-b.example/");
  await waitQuiescent("after cold switch to via member");
} else if (scenario === "via-warm-switch-reuses-retained-view-and-route") {
  await waitFor(() => liveViews().length === 2, "prewarmed background hub-b view");
  await waitQuiescent("after prewarm");
  const fg = foregroundView();
  switchResult = await invokeSwitchHub(fg, "https://relay-b.example/");
  await waitQuiescent("after warm switch to via member");
} else if (scenario === "via-prewarm-dedupes-recent-via-entry") {
  await waitFor(() => liveViews().length >= 2, "prewarmed hub-b view");
  await waitQuiescent("after prewarm with duplicate via entry");
} else if (scenario === "via-shared-relay-cold-switch-ambiguous") {
  const fg = foregroundView();
  switchResult = await invokeSwitchHub(fg, targetUrl);
  await waitQuiescent("after ambiguous cold switch");
} else if (scenario === "via-shared-relay-remove-keeps-other-view") {
  await waitFor(() => liveViews().length === 2, "prewarmed background hub view");
  await waitQuiescent("after prewarm");
  const fg = foregroundView();
  emitKnownHubs(fg, [
    { removed: targetUrl, at: 300 },
  ]);
  await waitQuiescent("after removing shared via address");
} else if (scenario === "via-shared-relay-prewarm-skips-ambiguous") {
  await new Promise(resolve => setTimeout(resolve, 150));
  await waitQuiescent("after prewarm with ambiguous shared via entry");
} else if (scenario === "via-shared-relay-hub-id-switch") {
  const fg = foregroundView();
  switchResult = await invokeSwitchHub(fg, targetUrl);
  await waitQuiescent("after hub-id disambiguated switch");
} else if (scenario === "via-exact-primary-over-via-switch") {
  const fg = foregroundView();
  switchResult = await invokeSwitchHub(fg, targetUrl);
  await waitQuiescent("after exact primary switch");
} else if (scenario === "via-exact-direct-over-via-switch") {
  const fg = foregroundView();
  switchResult = await invokeSwitchHub(fg, targetUrl);
  await waitQuiescent("after exact direct switch");
} else if (scenario === "via-exact-primary-removal-keeps-via-view") {
  const fg = foregroundView();
  emitKnownHubs(fg, [
    { removed: targetUrl, at: 300 },
  ]);
  await waitQuiescent("after removing exact primary address");
} else if (scenario === "via-shared-relay-connected-alias-no-leak") {
  const fg = foregroundView();
  emitBadge(fg, 4);
  await waitQuiescent("after badge on shared relay connection");
} else if (scenario === "via-exact-primary-relay-connected-alias-no-leak") {
  const fg = foregroundView();
  emitBadge(fg, 5);
  await waitQuiescent("after badge on exact primary relay connection");
} else if (scenario === "via-probe-rejects-failed-health") {
  const fg = foregroundView();
  switchResult = await invokeSwitchHub(fg, targetUrl);
  await waitQuiescent("after switch with failed health probe");
} else if (scenario === "via-probe-ignores-unknown-hub-id") {
  const fg = foregroundView();
  switchResult = await invokeSwitchHub(fg, targetUrl);
  await waitQuiescent("after switch with unknown hub identity");
} else if (scenario === "via-prewarm-legacy-routeless-view-dedupes") {
  await new Promise(resolve => setTimeout(resolve, 150));
  await waitQuiescent("after prewarm with legacy routeless view");
} else if (scenario === "via-dynamic-route-refreshes-stale-aliases") {
  await waitFor(() => liveViews().length === 2, "prewarmed background hub view");
  await waitQuiescent("after prewarm");
  healthMap["https://relay.example.test/api/v1/health"] = {
    body: { ok: true, hub_id: "relay-hub-id", center: { hub_id: "beta-hub-id" } },
    delayMs: 20,
  };
  const fg = foregroundView();
  fg.webContents.ipc.emit("desktop:open-local-settings", { sender: fg.webContents, senderFrame: fg.webContents.mainFrame });
  const setup = await waitFor(() => state.setupWindows.find(w => !w.isDestroyed() && w.webContents.getURL() === "persona-setup://app/setup.html"), "setup window loaded");
  const handler = state.ipcHandlers.get("desktop:hub-set");
  if (!handler) throw new Error("desktop:hub-set handler missing");
  connectResult = await handler({ sender: setup.webContents, senderFrame: setup.webContents.mainFrame }, connectInput);
  await waitFor(() => setup.isDestroyed(), "setup closed after connect");
  await waitQuiescent("after dynamic route connect");
  const active = foregroundView();
  emitKnownHubs(active, []);
  await waitQuiescent("after shell refresh with new shared via route");
} else {
  throw new Error("Unknown scenario: " + scenario);
}

const active = foregroundView();
const rosters = active ? queryRosters(active) : [];
const badges = active ? queryBadges(active) : {};
const saved = await readSaved();
const result = {
  liveViews: liveViews().map(v => ({ url: v.webContents.getURL(), visible: v.getVisible() })),
  totalCreatedViews: state.views.length,
  loadCounts: Object.fromEntries(state.loadCounts),
  rosters,
  badges,
  switchResult,
  connectResult,
  saved,
};

app.quit();
parentPort.postMessage(result);
`;

async function runViaMainScenario(params: {
  readonly scenario: string;
  readonly initialPreferences: Record<string, unknown>;
  readonly healthMap?: Record<string, { readonly status?: number; readonly body: Record<string, unknown>; readonly delayMs?: number }>;
  readonly failLoadUrls?: readonly string[];
  readonly targetUrl?: string;
  readonly connectInput?: string;
}): Promise<ViaMainScenarioResult> {
  const dir = await mkdtemp(join(tmpdir(), "persona-via-route-"));
  try {
    await writeFile(join(dir, "desktop-state.json"), JSON.stringify(params.initialPreferences), "utf8");
    const mainUrl = new URL("../src/main.js", import.meta.url).href;
    const worker = new Worker(VIA_MAIN_HARNESS, {
      eval: true,
      workerData: {
        userData: dir,
        localesDir,
        mainUrl,
        scenario: params.scenario,
        healthMap: params.healthMap ?? {},
        failLoadUrls: params.failLoadUrls ?? [],
        targetUrl: params.targetUrl ?? "",
        connectInput: params.connectInput ?? "",
      },
    });
    return await new Promise<ViaMainScenarioResult>((resolve, reject) => {
      const timer = setTimeout(() => {
        void worker.terminate();
        reject(new Error(`Via main scenario timed out: ${params.scenario}`));
      }, 10_000);
      worker.once("message", msg => {
        clearTimeout(timer);
        void worker.terminate();
        resolve(msg as ViaMainScenarioResult);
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

test("syncKnownHubs and setHubAliases recognize SavedHubRoute.via members without prewarming a duplicate view", async () => {
  const hubPrimary = "https://hub-a.example/";
  const hubAlt = "https://alt-a.example/";
  const hubRelay = "https://relay-a.example/";
  const result = await runViaMainScenario({
    scenario: "via-retained-dedupe-and-aliases",
    initialPreferences: {
      hub: hubPrimary,
      hubRoute: {
        primary: hubPrimary,
        hubId: "hub-a-id",
        alt: [hubAlt],
        via: [hubRelay],
      },
      recentHubs: ["https://hub-a.example"],
    },
    healthMap: {
      "https://hub-a.example/api/v1/health": { body: { ok: true, hub_id: "hub-a-id" } },
      "https://alt-a.example/api/v1/health": { body: { ok: true, hub_id: "hub-a-id" }, delayMs: 20 },
      "https://relay-a.example/api/v1/health": { body: { ok: true, hub_id: "relay-a-id", center: { hub_id: "hub-a-id" } }, delayMs: 40 },
    },
  });

  assert.equal(result.liveViews.length, 1, "known-hubs via member must not prewarm a second view");
  assert.equal(result.totalCreatedViews, 1, "must keep a single view when via member appears in syncKnownHubs");
  assert.equal(result.loadCounts[hubRelay] ?? 0, 0, "via member URL must not be loaded as a duplicate hub view");
  assert.deepEqual(result.saved?.recentHubs, ["https://hub-a.example"], "via member must not be appended as a duplicate recentHub");
  assert.equal(result.rosters.length, 1, "roster must contain only one entry for the hub");
  assert.ok(result.rosters[0]?.aliases.includes("https://hub-a.example"), "aliases must include primary address");
  assert.ok(result.rosters[0]?.aliases.includes("https://alt-a.example"), "aliases must include alt address");
  assert.ok(result.rosters[0]?.aliases.includes("https://relay-a.example"), "aliases must include via member address");
  assert.equal(result.badges["https://hub-a.example"], 4, "badge must be exposed under primary alias");
  assert.equal(result.badges["https://alt-a.example"], 4, "badge must be exposed under alt alias");
  assert.equal(result.badges["https://relay-a.example"], 4, "badge must be exposed under via member alias");
});

test("resolvePrimary maps unretained via member addresses so removals evict labels, recentHubs, and block resurrection", async () => {
  const hubPrimary = "https://hub-primary.example/";
  const hubB = "https://hub-b.example/";
  const relayB = "https://relay-b.example/";
  const sharedRoutes = {
    [hubB]: { primary: hubB, hubId: "hub-b-id", via: [relayB] },
  };
  const sharedHealth = {
    "https://hub-b.example/api/v1/health": { body: { ok: true, hub_id: "hub-b-id" } },
    "https://relay-b.example/api/v1/health": { body: { ok: true, hub_id: "relay-b-id", center: { hub_id: "hub-b-id" } }, delayMs: 20 },
  };

  const removedByPrimary = await runViaMainScenario({
    scenario: "via-remove-primary-evicts-unretained-via",
    initialPreferences: {
      hub: hubPrimary,
      hubRoutes: sharedRoutes,
      recentHubs: ["https://hub-primary.example", "https://relay-b.example"],
      hubLabels: {
        "https://relay-b.example": "Relay Member",
        "https://hub-b.example": "Hub Member",
      },
    },
    healthMap: sharedHealth,
    failLoadUrls: [hubB, relayB],
  });
  assert.equal(removedByPrimary.liveViews.length, 1, "unretained hub B stays offline during setup");
  assert.deepEqual(removedByPrimary.saved?.recentHubs, ["https://hub-primary.example"], "removing primary must evict unretained via recentHub and block resurrection");
  assert.equal(removedByPrimary.saved?.hubLabels?.["https://relay-b.example"], undefined, "removing primary must clear via member label");
  assert.equal(removedByPrimary.saved?.hubLabels?.["https://hub-b.example"], undefined, "removing primary must clear primary label");

  const removedByVia = await runViaMainScenario({
    scenario: "via-remove-via-evicts-unretained-primary",
    initialPreferences: {
      hub: hubPrimary,
      hubRoutes: sharedRoutes,
      recentHubs: ["https://hub-primary.example", "https://hub-b.example"],
      hubLabels: {
        "https://hub-b.example": "Hub Member",
        "https://relay-b.example": "Relay Member",
      },
    },
    healthMap: sharedHealth,
    failLoadUrls: [hubB, relayB],
  });
  assert.equal(removedByVia.liveViews.length, 1, "unretained hub B stays offline during setup");
  assert.deepEqual(removedByVia.saved?.recentHubs, ["https://hub-primary.example"], "removing via address must evict primary recentHub and block resurrection");
  assert.equal(removedByVia.saved?.hubLabels?.["https://hub-b.example"], undefined, "removing via address must clear primary label");
  assert.equal(removedByVia.saved?.hubLabels?.["https://relay-b.example"], undefined, "removing via address must clear via label");
});

test("removing a hub by its via member address forgets and disposes its retained background view", async () => {
  const hubPrimary = "https://hub-primary.example/";
  const hubB = "https://hub-b.example/";
  const relayB = "https://relay-b.example/";
  const result = await runViaMainScenario({
    scenario: "via-remove-disposes-retained-background-view",
    initialPreferences: {
      hub: hubPrimary,
      hubRoutes: {
        [hubB]: { primary: hubB, hubId: "hub-b-id", via: [relayB] },
      },
      recentHubs: ["https://hub-primary.example", "https://hub-b.example"],
    },
    healthMap: {
      "https://hub-b.example/api/v1/health": { body: { ok: true, hub_id: "hub-b-id" } },
      "https://relay-b.example/api/v1/health": { body: { ok: true, hub_id: "relay-b-id", center: { hub_id: "hub-b-id" } }, delayMs: 20 },
    },
  });

  assert.equal(result.liveViews.length, 1, "removing by via address must dispose the retained background hub view");
  assert.equal(result.liveViews[0]?.url, hubPrimary, "foreground hub view must remain active");
  assert.equal(result.rosters.length, 1, "disposed background hub must be removed from multi-hub rosters");
  assert.deepEqual(result.saved?.recentHubs, ["https://hub-primary.example"], "removed hub must be evicted from recentHubs");
});

test("switching to a via member address preserves hubRoute and hubId for both cold and warm retained hubs", async () => {
  const hubPrimary = "https://hub-primary.example/";
  const hubB = "https://hub-b.example/";
  const relayB = "https://relay-b.example/";
  const hubBRoute = { primary: hubB, hubId: "hub-b-id", via: [relayB] };
  const sharedHealth = {
    "https://hub-b.example/api/v1/health": { body: { ok: true, hub_id: "hub-b-id" } },
    "https://relay-b.example/api/v1/health": { body: { ok: true, hub_id: "relay-b-id", center: { hub_id: "hub-b-id" } }, delayMs: 20 },
  };

  const cold = await runViaMainScenario({
    scenario: "via-cold-switch-preserves-route-and-hub-id",
    initialPreferences: {
      hub: hubPrimary,
      hubRoutes: { [hubB]: hubBRoute },
      recentHubs: ["https://hub-primary.example"],
    },
    healthMap: sharedHealth,
  });
  assert.equal(cold.switchResult?.ok, true, "cold switch to via member must succeed");
  assert.equal(cold.saved?.hub, hubB, "cold switch via member must persist canonical primary hub address");
  assert.deepEqual(cold.saved?.hubRoute, toHubGroup(hubBRoute), "cold switch via member must preserve full hubRoute including hubId and via");
  assert.deepEqual(cold.saved?.hubRoutes?.[hubB], toHubGroup(hubBRoute), "hubRoutes entry must remain intact after cold switch");
  const coldRoster = cold.rosters.find(entry => entry.url === hubB);
  assert.ok(coldRoster?.aliases.includes("https://relay-b.example"), "switched hub roster aliases must include via member");

  const warm = await runViaMainScenario({
    scenario: "via-warm-switch-reuses-retained-view-and-route",
    initialPreferences: {
      hub: hubPrimary,
      hubRoutes: { [hubB]: hubBRoute },
      recentHubs: ["https://hub-primary.example", "https://hub-b.example"],
    },
    healthMap: sharedHealth,
  });
  assert.equal(warm.switchResult?.ok, true, "warm switch to via member must succeed");
  assert.equal(warm.totalCreatedViews, 2, "warm switch to via member must reuse retained background view without creating a duplicate");
  assert.equal(warm.liveViews.length, 2, "exactly two hub views should remain retained");
  assert.equal(warm.saved?.hub, hubB, "warm switch via member must persist canonical primary hub address");
  assert.deepEqual(warm.saved?.hubRoute, toHubGroup(hubBRoute), "warm switch via member must preserve hubRoute and hubId");
});

test("prewarmRecentHubs deduplicates stored via member entries against the saved route primary", async () => {
  const hubPrimary = "https://hub-primary.example/";
  const hubB = "https://hub-b.example/";
  const relayB = "https://relay-b.example/";
  const result = await runViaMainScenario({
    scenario: "via-prewarm-dedupes-recent-via-entry",
    initialPreferences: {
      hub: hubPrimary,
      hubRoutes: {
        [hubB]: { primary: hubB, hubId: "hub-b-id", via: [relayB] },
      },
      recentHubs: ["https://hub-primary.example", "https://hub-b.example", "https://relay-b.example"],
    },
    healthMap: {
      "https://hub-b.example/api/v1/health": { body: { ok: true, hub_id: "hub-b-id" } },
      "https://relay-b.example/api/v1/health": { body: { ok: true, hub_id: "relay-b-id", center: { hub_id: "hub-b-id" } }, delayMs: 20 },
    },
  });

  assert.equal(result.liveViews.length, 2, "duplicate via entry in recentHubs must not prewarm a third view");
  assert.equal(result.totalCreatedViews, 2, "prewarmRecentHubs must create only one background view for the route");
  const hubBRoster = result.rosters.find(entry => entry.url === hubB);
  assert.ok(hubBRoster, "prewarmed hub must register under its canonical primary key");
  assert.ok(hubBRoster?.aliases.includes("https://relay-b.example"), "prewarmed hub aliases must include via member");
});

test("shared via relay cold switch refuses to guess a saved route when the target identity is unavailable", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const relay = "https://relay.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [relay] };
  const routeB = { primary: hubB, hubId: "beta-hub-id", via: [relay] };
  const result = await runViaMainScenario({
    scenario: "via-shared-relay-cold-switch-ambiguous",
    targetUrl: relay,
    initialPreferences: {
      hub: hubA,
      hubRoute: routeA,
      hubRoutes: { [hubA]: routeA, [hubB]: routeB },
      recentHubs: ["https://alpha.example.test"],
    },
    healthMap: {
      "https://alpha.example.test/api/v1/health": { body: { ok: true, hub_id: "alpha-hub-id" } },
    },
  });

  assert.equal(result.switchResult?.ok, true, "ambiguous relay switch must still open the requested address");
  assert.equal(result.saved?.hub, "https://relay.example.test/", "ambiguous relay switch must not persist the stale primary of either saved route");
  assert.equal(result.saved?.hubRoute, undefined, "ambiguous relay switch must not reuse either saved route");
  assert.deepEqual(result.saved?.hubRoutes?.[hubA], toHubGroup(routeA), "saved routes must remain available after an ambiguous switch");
  assert.deepEqual(result.saved?.hubRoutes?.[hubB], toHubGroup(routeB), "saved routes must remain available after an ambiguous switch");
});

test("removing a shared via relay keeps retained views, recent hubs, labels, and aliases of both groups", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const relay = "https://relay.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [relay] };
  const routeB = { primary: hubB, hubId: "beta-hub-id", via: [relay] };
  const result = await runViaMainScenario({
    scenario: "via-shared-relay-remove-keeps-other-view",
    targetUrl: relay,
    initialPreferences: {
      hub: hubB,
      hubRoute: routeB,
      hubRoutes: { [hubA]: routeA, [hubB]: routeB },
      recentHubs: ["https://beta.example.test", "https://alpha.example.test"],
      hubLabels: {
        "https://alpha.example.test": "Alpha Hub",
        "https://beta.example.test": "Beta Hub",
        "https://relay.example.test": "Shared Relay",
      },
    },
    healthMap: {
      "https://alpha.example.test/api/v1/health": { body: { ok: true, hub_id: "alpha-hub-id" } },
      "https://beta.example.test/api/v1/health": { body: { ok: true, hub_id: "beta-hub-id" } },
      "https://relay.example.test/api/v1/health": { body: { ok: true, hub_id: "relay-hub-id", center: { hub_id: "beta-hub-id" } }, delayMs: 20 },
    },
  });

  assert.equal(result.liveViews.length, 2, "removing a shared via relay must not dispose either retained view");
  assert.equal(result.liveViews.find(view => view.visible)?.url, hubB, "foreground hub must remain active");
  assert.equal(result.rosters.length, 2, "both groups must remain registered in the multi-hub shell");
  assert.deepEqual([...(result.saved?.recentHubs ?? [])].sort(), ["https://alpha.example.test", "https://beta.example.test"], "removing a shared via relay must not evict either group from recent hubs");
  assert.equal(result.saved?.hubLabels?.["https://alpha.example.test"], "Alpha Hub", "the other group's label must survive");
  assert.equal(result.saved?.hubLabels?.["https://beta.example.test"], "Beta Hub", "the active group's label must survive");
  assert.equal(result.saved?.hubLabels?.["https://relay.example.test"], undefined, "the removed relay label must be cleared");
  for (const roster of result.rosters) {
    assert.equal(roster.aliases.includes("https://relay.example.test"), false, "a shared via alias must not be attributed to either group");
  }
});

test("prewarmRecentHubs skips a recent entry that matches several saved routes through the same via member", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const hubX = "https://gamma.example.test/";
  const relay = "https://relay.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [relay] };
  const routeB = { primary: hubB, hubId: "beta-hub-id", via: [relay] };
  const result = await runViaMainScenario({
    scenario: "via-shared-relay-prewarm-skips-ambiguous",
    initialPreferences: {
      hub: hubX,
      hubRoutes: { [hubA]: routeA, [hubB]: routeB },
      recentHubs: ["https://gamma.example.test", "https://relay.example.test"],
    },
    healthMap: {
      "https://gamma.example.test/api/v1/health": { body: { ok: true, hub_id: "gamma-hub-id" } },
      "https://alpha.example.test/api/v1/health": { body: { ok: true, hub_id: "alpha-hub-id" } },
      "https://beta.example.test/api/v1/health": { body: { ok: true, hub_id: "beta-hub-id" } },
      "https://relay.example.test/api/v1/health": { body: { ok: true, hub_id: "relay-hub-id", center: { hub_id: "beta-hub-id" } } },
    },
  });

  assert.equal(result.liveViews.length, 1, "an ambiguous shared via entry must not prewarm a background view");
  assert.equal(result.totalCreatedViews, 1, "no view may be created for an ambiguous shared via entry");
  assert.equal(result.loadCounts[hubA] ?? 0, 0, "the first matching saved route must not be opened");
  assert.equal(result.loadCounts[relay] ?? 0, 0, "the ambiguous relay address must not be opened directly");
  assert.deepEqual(result.saved?.recentHubs, ["https://gamma.example.test", "https://relay.example.test"], "recent hubs must stay intact when prewarm skips an ambiguous entry");
});

test("shared via relay switch disambiguates saved routes by the hub identity reported at the target", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const relay = "https://relay.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [relay] };
  const routeB = { primary: hubB, hubId: "beta-hub-id", via: [relay] };
  const sharedHealth = {
    "https://alpha.example.test/api/v1/health": { body: { ok: true, hub_id: "alpha-hub-id" } },
    "https://beta.example.test/api/v1/health": { body: { ok: true, hub_id: "beta-hub-id" } },
  };
  const basePreferences = {
    hub: hubB,
    hubRoute: routeB,
    hubRoutes: { [hubA]: routeA, [hubB]: routeB },
    recentHubs: ["https://beta.example.test"],
  };

  const sameGroup = await runViaMainScenario({
    scenario: "via-shared-relay-hub-id-switch",
    targetUrl: relay,
    initialPreferences: basePreferences,
    healthMap: {
      ...sharedHealth,
      "https://relay.example.test/api/v1/health": { body: { ok: true, hub_id: "relay-hub-id", center: { hub_id: "beta-hub-id" } }, delayMs: 20 },
    },
  });
  assert.equal(sameGroup.switchResult?.ok, true, "switch resolved by the reported hub identity must succeed");
  assert.equal(sameGroup.saved?.hub, hubB, "a target reporting beta's group must resolve to beta's saved route");
  assert.deepEqual(sameGroup.saved?.hubRoute, toHubGroup(routeB), "the resolved route must keep beta's hub identifier");
  assert.equal(sameGroup.liveViews.length, 1, "reusing the retained beta view must not create a duplicate");

  const otherGroup = await runViaMainScenario({
    scenario: "via-shared-relay-hub-id-switch",
    targetUrl: relay,
    initialPreferences: basePreferences,
    healthMap: {
      ...sharedHealth,
      "https://relay.example.test/api/v1/health": { body: { ok: true, hub_id: "relay-hub-id", center: { hub_id: "alpha-hub-id" } }, delayMs: 20 },
    },
  });
  assert.equal(otherGroup.switchResult?.ok, true, "switch resolved to the other group's route must succeed");
  assert.equal(otherGroup.saved?.hub, hubA, "a target reporting alpha's group must resolve to alpha's saved route");
  assert.deepEqual(otherGroup.saved?.hubRoute, toHubGroup(routeA), "the resolved route must keep alpha's hub identifier");
  assert.deepEqual(otherGroup.saved?.hubRoutes?.[hubB], toHubGroup(routeB), "the previous route must remain saved");
});

test("an exact primary or direct alt address wins over another saved route's via match", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const altB = "https://alt-beta.example.test/";
  const primaryViaRoute = { primary: hubA, hubId: "alpha-hub-id", via: [hubB] };
  const directRoute = { primary: hubB, hubId: "beta-hub-id", alt: [altB] };
  const healthMap = {
    "https://alpha.example.test/api/v1/health": { body: { ok: true, hub_id: "alpha-hub-id" } },
  };
  const basePreferences = {
    hub: hubA,
    hubRoute: primaryViaRoute,
    hubRoutes: { [hubA]: primaryViaRoute, [hubB]: directRoute },
    recentHubs: ["https://alpha.example.test"],
  };

  const byPrimary = await runViaMainScenario({
    scenario: "via-exact-primary-over-via-switch",
    targetUrl: hubB,
    initialPreferences: basePreferences,
    healthMap,
  });
  assert.equal(byPrimary.switchResult?.ok, true, "switch to an exact primary address must succeed");
  assert.equal(byPrimary.saved?.hub, hubB, "an exact primary address must resolve to its own saved route");
  assert.deepEqual(byPrimary.saved?.hubRoute, toHubGroup(directRoute), "the exact primary route must keep its hub identifier and alt");
  assert.deepEqual(byPrimary.saved?.hubRoutes?.[hubA], toHubGroup(primaryViaRoute), "the route that only lists the address as a via member must remain saved");

  const directViaRoute = { primary: hubA, hubId: "alpha-hub-id", via: [altB] };
  const byDirect = await runViaMainScenario({
    scenario: "via-exact-direct-over-via-switch",
    targetUrl: altB,
    initialPreferences: {
      ...basePreferences,
      hubRoute: directViaRoute,
      hubRoutes: { [hubA]: directViaRoute, [hubB]: directRoute },
    },
    healthMap,
  });
  assert.equal(byDirect.switchResult?.ok, true, "switch to an exact direct alt address must succeed");
  assert.equal(byDirect.saved?.hub, hubB, "an exact direct alt address must resolve to its own saved route");
  assert.deepEqual(byDirect.saved?.hubRoute, toHubGroup(directRoute), "the exact direct route must keep its hub identifier and alt");
});

test("removing an exact primary address keeps the route that only lists it as a via member", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const altB = "https://alt-beta.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [hubB] };
  const routeB = { primary: hubB, hubId: "beta-hub-id", alt: [altB] };
  const result = await runViaMainScenario({
    scenario: "via-exact-primary-removal-keeps-via-view",
    targetUrl: hubB,
    initialPreferences: {
      hub: hubA,
      hubRoute: routeA,
      hubRoutes: { [hubA]: routeA, [hubB]: routeB },
      recentHubs: ["https://alpha.example.test"],
      hubLabels: {
        "https://alpha.example.test": "Alpha Hub",
        "https://beta.example.test": "Beta Hub",
        "https://alt-beta.example.test": "Alt Beta",
      },
    },
    healthMap: {
      "https://alpha.example.test/api/v1/health": { body: { ok: true, hub_id: "alpha-hub-id" } },
      "https://beta.example.test/api/v1/health": { body: { ok: true, hub_id: "beta-hub-id" } },
      "https://alt-beta.example.test/api/v1/health": { body: { ok: true, hub_id: "beta-hub-id" } },
    },
  });

  assert.equal(result.liveViews.length, 1, "removing beta's primary address must not dispose alpha's retained view");
  assert.equal(result.liveViews[0]?.url, hubA, "alpha's foreground view must remain active");
  assert.deepEqual(result.saved?.recentHubs, ["https://alpha.example.test"], "removing beta must not evict alpha from recent hubs");
  assert.equal(result.saved?.hubLabels?.["https://alpha.example.test"], "Alpha Hub", "removing beta must not clear alpha's label");
  assert.equal(result.saved?.hubLabels?.["https://beta.example.test"], undefined, "beta's label must be cleared");
  assert.equal(result.saved?.hubLabels?.["https://alt-beta.example.test"], undefined, "beta's alt label must be cleared");
});

test("a view connected through a shared via relay never exposes the relay as an alias or badge", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const relay = "https://relay.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [relay] };
  const routeB = { primary: hubB, hubId: "beta-hub-id", via: [relay] };
  const result = await runViaMainScenario({
    scenario: "via-shared-relay-connected-alias-no-leak",
    initialPreferences: {
      hub: hubA,
      hubRoute: routeA,
      hubRoutes: { [hubA]: routeA, [hubB]: routeB },
      recentHubs: ["https://alpha.example.test"],
    },
    healthMap: {
      "https://relay.example.test/api/v1/health": { body: { ok: true, hub_id: "relay-hub-id", center: { hub_id: "alpha-hub-id" } } },
    },
  });

  assert.equal(result.liveViews.length, 1, "only the alpha view must be created");
  assert.equal(result.liveViews[0]?.url, relay, "the alpha view must connect through the reachable relay when its primary is offline");
  assert.equal(result.rosters.length, 1, "only the alpha group must be registered");
  assert.deepEqual(result.rosters[0]?.aliases, ["https://alpha.example.test"], "the shared relay must not be registered as an alpha alias");
  assert.equal(result.badges["https://alpha.example.test"], 4, "the badge must stay under alpha's own address");
  assert.equal(result.badges["https://relay.example.test"], undefined, "the shared relay must not receive a badge");
});

test("a view connected through another group's exact primary address never exposes that primary as an alias or badge", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const altB = "https://alt-beta.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [hubB] };
  const routeB = { primary: hubB, hubId: "beta-hub-id", alt: [altB] };
  const result = await runViaMainScenario({
    scenario: "via-exact-primary-relay-connected-alias-no-leak",
    initialPreferences: {
      hub: hubA,
      hubRoute: routeA,
      hubRoutes: { [hubA]: routeA, [hubB]: routeB },
      recentHubs: ["https://alpha.example.test"],
    },
    healthMap: {
      "https://beta.example.test/api/v1/health": { body: { ok: true, hub_id: "beta-hub-id", center: { hub_id: "alpha-hub-id" } } },
    },
  });

  assert.equal(result.liveViews.length, 1, "only the alpha view must be created");
  assert.equal(result.liveViews[0]?.url, hubB, "the alpha view must connect through beta's reachable primary address");
  assert.equal(result.rosters.length, 1, "only the alpha group must be registered");
  assert.deepEqual(result.rosters[0]?.aliases, ["https://alpha.example.test"], "beta's primary address must not be registered as an alpha alias");
  assert.equal(result.badges["https://alpha.example.test"], 5, "the badge must stay under alpha's own address");
  assert.equal(result.badges["https://beta.example.test"], undefined, "beta's primary address must not receive an alpha badge");
});

test("an ambiguous relay switch ignores a health response that is not ok", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const relay = "https://relay.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [relay] };
  const routeB = { primary: hubB, hubId: "beta-hub-id", via: [relay] };
  const result = await runViaMainScenario({
    scenario: "via-probe-rejects-failed-health",
    targetUrl: relay,
    initialPreferences: {
      hub: hubA,
      hubRoute: routeA,
      hubRoutes: { [hubA]: routeA, [hubB]: routeB },
      recentHubs: ["https://alpha.example.test"],
    },
    healthMap: {
      "https://alpha.example.test/api/v1/health": { body: { ok: true, hub_id: "alpha-hub-id" } },
      "https://beta.example.test/api/v1/health": { body: { ok: true, hub_id: "beta-hub-id" } },
      "https://relay.example.test/api/v1/health": { body: { ok: false, hub_id: "relay-hub-id", center: { hub_id: "beta-hub-id" } } },
    },
  });

  assert.equal(result.switchResult?.ok, true, "switch must still open the requested address");
  assert.equal(result.saved?.hub, relay, "a failed health probe must not select a saved route");
  assert.equal(result.saved?.hubRoute, undefined, "a failed health probe must not reuse either saved route");
});

test("an ambiguous relay switch never falls back to a saved route without a hub identifier when the target reports another hub", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const relay = "https://relay.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [relay] };
  const routeLegacy = { primary: hubB, via: [relay] };
  const result = await runViaMainScenario({
    scenario: "via-probe-ignores-unknown-hub-id",
    targetUrl: relay,
    initialPreferences: {
      hub: hubA,
      hubRoute: routeA,
      hubRoutes: { [hubA]: routeA, [hubB]: routeLegacy },
      recentHubs: ["https://alpha.example.test"],
    },
    healthMap: {
      "https://alpha.example.test/api/v1/health": { body: { ok: true, hub_id: "alpha-hub-id" } },
      "https://beta.example.test/api/v1/health": { body: { ok: true, hub_id: "legacy-hub-id" } },
      "https://relay.example.test/api/v1/health": { body: { ok: true, hub_id: "relay-hub-id", center: { hub_id: "third-party-hub-id" } } },
    },
  });

  assert.equal(result.switchResult?.ok, true, "switch must still open the requested address");
  assert.equal(result.saved?.hub, relay, "an unrelated reported hub identity must not select a saved route without a hub identifier");
  assert.equal(result.saved?.hubRoute, undefined, "no saved route may be reused for an unrelated reported hub identity");
});

test("prewarmRecentHubs keeps a legacy retained view without a saved route instead of creating a duplicate", async () => {
  const hubA = "https://alpha.example.test/";
  const relay = "https://relay.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [relay] };
  const result = await runViaMainScenario({
    scenario: "via-prewarm-legacy-routeless-view-dedupes",
    initialPreferences: {
      hub: relay,
      hubRoutes: { [hubA]: routeA },
      recentHubs: ["https://relay.example.test", "https://alpha.example.test"],
    },
    healthMap: {
      "https://relay.example.test/api/v1/health": { body: { ok: true, hub_id: "relay-hub-id", center: { hub_id: "alpha-hub-id" } } },
    },
  });

  assert.equal(result.liveViews.length, 1, "the existing routeless view must remain the only view");
  assert.equal(result.totalCreatedViews, 1, "prewarm must not create a duplicate view for the address already shown");
  assert.equal(result.loadCounts[relay] ?? 0, 1, "prewarm must not reload the address already shown by the routeless view");
});

test("syncHubShell refreshes stale aliases of a retained view after a new route shares its via member", async () => {
  const hubA = "https://alpha.example.test/";
  const hubB = "https://beta.example.test/";
  const hubX = "https://gamma.example.test/";
  const relay = "https://relay.example.test/";
  const routeA = { primary: hubA, hubId: "alpha-hub-id", via: [relay] };
  const connectInput = JSON.stringify({ url: hubB, token: "pair-token", hub_id: "beta-hub-id", via: [relay] });
  const result = await runViaMainScenario({
    scenario: "via-dynamic-route-refreshes-stale-aliases",
    connectInput,
    initialPreferences: {
      hub: hubX,
      hubRoutes: { [hubA]: routeA },
      recentHubs: ["https://gamma.example.test", "https://alpha.example.test"],
    },
    healthMap: {
      "https://gamma.example.test/api/v1/health": { body: { ok: true, hub_id: "gamma-hub-id" } },
      "https://alpha.example.test/api/v1/health": { body: { ok: true, hub_id: "alpha-hub-id" } },
      "https://beta.example.test/api/v1/health": { body: { ok: true, hub_id: "beta-hub-id" } },
    },
  });

  assert.equal(result.connectResult?.ok, true, "setup connect must add the new saved route");
  assert.equal(result.liveViews.length, 2, "the background alpha view and the new beta view must both stay live");
  const alphaRoster = result.rosters.find(entry => entry.url === hubA);
  const betaRoster = result.rosters.find(entry => entry.url === hubB);
  assert.ok(alphaRoster, "the retained alpha view must remain registered");
  assert.ok(betaRoster, "the new beta view must be registered");
  assert.equal(alphaRoster?.aliases.includes("https://relay.example.test"), false, "the stale relay alias must be dropped after the shared route is added");
  assert.deepEqual(alphaRoster?.aliases, ["https://alpha.example.test"], "alpha must keep only its own address after refresh");
  assert.deepEqual(betaRoster?.aliases, ["https://beta.example.test"], "beta must keep only its own address after refresh");
});
