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
  readonly saved: SavedStateSnapshot | undefined;
}

const VIA_MAIN_HARNESS = `
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { parentPort, workerData } from "node:worker_threads";

const { userData, localesDir, mainUrl, scenario, healthMap, failLoadUrls } = workerData;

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
  assert.deepEqual(cold.saved?.hubRoute, hubBRoute, "cold switch via member must preserve full hubRoute including hubId and via");
  assert.deepEqual(cold.saved?.hubRoutes?.[hubB], hubBRoute, "hubRoutes entry must remain intact after cold switch");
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
  assert.deepEqual(warm.saved?.hubRoute, hubBRoute, "warm switch via member must preserve hubRoute and hubId");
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
