import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { readFile } from "node:fs/promises";
import { registerHooks } from "node:module";
import { join } from "node:path";
import test from "node:test";
import type { BrowserWindow, BrowserWindowConstructorOptions, Session, WebContents } from "electron";
import { SessionHandlerOwners } from "../src/hub-views.js";
import { hubPartition } from "../src/sessions.js";
import { parseHubAddress } from "../src/urls.js";
import { seeded } from "./seeded.js";

interface RequestDetails {
  webContentsId?: number;
  method: string;
  url: string;
}
interface ResponseDetails {
  webContentsId: number;
  frame: object;
  initiatorOrigin: string;
  resourceType: string;
  url: string;
  statusCode: number;
}
type WebRequestHandler<Details> = (details: Details, callback: (response: { cancel?: boolean }) => void) => void;
type BeforeRequestHandler = (details: { url: string }, callback: (response: { cancel?: boolean }) => void) => void;
type CertVerifyProc = (request: { hostname: string }, callback: (result: number) => void) => void;
type PermissionRequestHandler = (contents: unknown, permission: string, callback: (granted: boolean) => void) => void;
type PermissionCheckHandler = (contents?: unknown, permission?: string) => boolean;
type DisplayMediaHandler = (_request: unknown, callback: (streams: Record<string, unknown>) => void) => void;

interface MockSession {
  readonly partition: string;
  beforeRequest: BeforeRequestHandler | null;
  beforeRequestCalls: number;
  beforeSendHeaders: WebRequestHandler<RequestDetails> | null;
  headersReceived: WebRequestHandler<ResponseDetails> | null;
  errorOccurred: ((details: unknown) => void) | null;
  certificateVerifyProc: CertVerifyProc | null;
  certificateVerifyProcCalls: number;
  permissionRequest: PermissionRequestHandler | null;
  permissionRequestCalls: number;
  permissionCheck: PermissionCheckHandler | null;
  permissionCheckCalls: number;
  displayMediaRequest: DisplayMediaHandler | null;
  displayMediaRequestCalls: number;
  closedConnections: number;
  readonly cookies: never;
  readonly webRequest: {
    onBeforeRequest(handler: BeforeRequestHandler | null): void;
    onBeforeSendHeaders(handler: WebRequestHandler<RequestDetails> | null): void;
    onHeadersReceived(handler: WebRequestHandler<ResponseDetails> | null): void;
    onErrorOccurred(handler: ((details: unknown) => void) | null): void;
  };
  setCertificateVerifyProc(proc: CertVerifyProc | null): void;
  setPermissionRequestHandler(handler: PermissionRequestHandler | null): void;
  setPermissionCheckHandler(handler: PermissionCheckHandler | null): void;
  setDisplayMediaRequestHandler(handler: DisplayMediaHandler | null): void;
  closeAllConnections(): Promise<void>;
}

let fixtureNumber = 0;

function createMockSession(partition: string): MockSession {
  const ses: MockSession = {
    partition,
    beforeRequest: null,
    beforeRequestCalls: 0,
    beforeSendHeaders: null,
    headersReceived: null,
    errorOccurred: null,
    certificateVerifyProc: null,
    certificateVerifyProcCalls: 0,
    permissionRequest: null,
    permissionRequestCalls: 0,
    permissionCheck: null,
    permissionCheckCalls: 0,
    displayMediaRequest: null,
    displayMediaRequestCalls: 0,
    closedConnections: 0,
    get cookies(): never { return assert.fail("confirmation must not read session credentials"); },
    webRequest: {
      onBeforeRequest(handler) {
        ses.beforeRequest = handler;
        ses.beforeRequestCalls++;
      },
      onBeforeSendHeaders(handler) {
        ses.beforeSendHeaders = handler;
      },
      onHeadersReceived(handler) {
        ses.headersReceived = handler;
      },
      onErrorOccurred(handler) {
        ses.errorOccurred = handler;
      },
    },
    setCertificateVerifyProc(proc) {
      ses.certificateVerifyProc = proc;
      ses.certificateVerifyProcCalls++;
    },
    setPermissionRequestHandler(handler) {
      ses.permissionRequest = handler;
      ses.permissionRequestCalls++;
    },
    setPermissionCheckHandler(handler) {
      ses.permissionCheck = handler;
      ses.permissionCheckCalls++;
    },
    setDisplayMediaRequestHandler(handler) {
      ses.displayMediaRequest = handler;
      ses.displayMediaRequestCalls++;
    },
    async closeAllConnections() {
      ses.closedConnections++;
    },
  };
  return ses;
}

async function routeSessionFixture(t: test.TestContext) {
  const events = new EventEmitter();
  const sessions = new Map<string, MockSession>();
  const getOrCreateSession = (partition: string): MockSession => {
    let existing = sessions.get(partition);
    if (!existing) {
      existing = createMockSession(partition);
      sessions.set(partition, existing);
    }
    return existing;
  };

  let nextWebContentsId = 41;
  const windows: MockWindow[] = [];
  class MockWindow {
    readonly partition: string;
    readonly session: MockSession;
    readonly webContents: EventEmitter & {
      id: number;
      mainFrame: object;
      session: MockSession;
      openWindow: (() => { action: string }) | undefined;
      setWindowOpenHandler(handler: () => { action: string }): void;
      isDestroyed(): boolean;
    };
    destroyed = false;
    loadedURL: string | undefined;
    constructor(readonly options: BrowserWindowConstructorOptions) {
      this.partition = options.webPreferences?.partition ?? "";
      this.session = getOrCreateSession(this.partition);
      const owner = this;
      this.webContents = Object.assign(new EventEmitter(), {
        id: nextWebContentsId++,
        mainFrame: {},
        session: this.session,
        openWindow: undefined as (() => { action: string }) | undefined,
        setWindowOpenHandler(handler: () => { action: string }) { this.openWindow = handler; },
        isDestroyed() { return owner.destroyed; },
      });
      windows.push(this);
    }
    async loadURL(url: string) {
      this.loadedURL = url;
      events.emit("load", url, this);
    }
    isDestroyed() { return this.destroyed; }
    destroy() { this.destroyed = true; }
  }
  const id = ++fixtureNumber;
  const stubKey = `__personaRouteSession${id}`;
  const electronUrl = `virtual:electron-route-session?case=${id}`;
  Reflect.set(globalThis, stubKey, MockWindow);
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      return specifier === "electron" ? { url: electronUrl, shortCircuit: true } : nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url !== electronUrl) return nextLoad(url, context);
      return { format: "module", shortCircuit: true, source: `export const BrowserWindow = globalThis[${JSON.stringify(stubKey)}];` };
    },
  });
  t.after(() => {
    hooks.deregister();
    Reflect.deleteProperty(globalThis, stubKey);
  });
  const { confirmRouteSession } = await import(`../src/route-session.js?case=${id}`) as typeof import("../src/route-session.js");

  const activeSession = (window?: MockWindow) => {
    const targetWindow = window ?? windows.at(-1);
    assert.ok(targetWindow, "expected at least one probe window");
    return targetWindow.session;
  };

  return {
    confirmRouteSession: async (...args: Parameters<typeof confirmRouteSession>) => {
      try {
        return await confirmRouteSession(...args);
      } finally {
        events.emit("settled");
      }
    },
    windows,
    sessions,
    sessionFor: getOrCreateSession,
    loaded: () => new Promise<unknown[]>((resolve, reject) => {
      const onLoad = (...args: unknown[]) => {
        events.off("settled", onSettled);
        resolve(args);
      };
      const onSettled = () => {
        events.off("load", onLoad);
        reject(new Error("probe settled before loadURL"));
      };
      events.once("load", onLoad);
      events.once("settled", onSettled);
    }),
    blocksRequest(details: RequestDetails, window?: MockWindow) {
      const ses = activeSession(window);
      assert.ok(ses.beforeSendHeaders);
      let cancel: boolean | undefined;
      ses.beforeSendHeaders(details, result => { cancel = result.cancel; });
      return cancel;
    },
    blocksResponse(details: ResponseDetails, window?: MockWindow) {
      const ses = activeSession(window);
      assert.ok(ses.headersReceived);
      let cancel: boolean | undefined;
      ses.headersReceived(details, result => { cancel = result.cancel; });
      return cancel;
    },
    assertNoPermissions(window?: MockWindow) {
      const ses = activeSession(window);
      const wc = window?.webContents ?? windows.at(-1)?.webContents ?? null;
      assert.equal(ses.permissionCheck?.(wc, "notifications"), false);
      assert.ok(ses.permissionRequest);
      ses.permissionRequest(wc, "notifications", granted => assert.equal(granted, false));
      if (ses.displayMediaRequest) {
        let streams: Record<string, unknown> | undefined;
        ses.displayMediaRequest({}, result => { streams = result; });
        assert.deepEqual(streams, {});
      }
    },
    assertCleaned(window?: MockWindow, options?: { liveSession?: boolean }) {
      const targets = window ? [window] : windows;
      for (const win of targets) {
        assert.equal(win.destroyed, true);
        assert.equal(win.session.beforeSendHeaders, null);
        assert.equal(win.session.headersReceived, null);
        if (!options?.liveSession) {
          assert.equal(win.session.beforeRequest, null);
          assert.equal(win.session.certificateVerifyProc, null);
          assert.equal(win.session.permissionRequest, null);
          assert.equal(win.session.permissionCheck, null);
          assert.equal(win.session.displayMediaRequest, null);
        }
        assert.equal(win.webContents.listenerCount("will-navigate"), 0);
        assert.equal(win.webContents.listenerCount("will-redirect"), 0);
        assert.equal(win.webContents.listenerCount("render-process-gone"), 0);
        assert.equal(win.webContents.listenerCount("destroyed"), 0);
        assert.equal(win.webContents.listenerCount("did-fail-load"), 0);
      }
    },
  };
}

function makeRealisticApplyPin() {
  let calls = 0;
  const fn = async (window: BrowserWindow) => {
    calls++;
    if (window.isDestroyed()) return;
    const ses = window.webContents.session;
    ses.webRequest.onBeforeRequest((details, callback) => {
      callback({ cancel: !details.url.startsWith("https://candidate.example/") && !details.url.startsWith("wss://candidate.example/") });
    });
    ses.setCertificateVerifyProc((_request, callback) => callback(0));
    await ses.closeAllConnections();
  };
  return { fn, get calls() { return calls; } };
}

const target = parseHubAddress("https://candidate.example/persona/");
const websocketURL = "wss://candidate.example/persona/api/v1/ws?client=desktop";

test("only the authenticated upgrade from the candidate's top frame confirms its session", async t => {
  const fixture = await routeSessionFixture(t);
  const signal = new AbortController().signal;
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, signal, async (window, address) => {
    assert.equal(window, fixture.windows[0]);
    assert.equal(address, target);
  });
  const [loadedUrl] = await loaded;
  assert.equal(loadedUrl, target.url.href);
  const window = fixture.windows[0]!;
  assert.equal(window.options.show, false);
  // Preserves hubPartition(target) so persisted localStorage["persona.token"] authenticates /api/v1/ws.
  assert.deepEqual(window.options.webPreferences, {
    partition: hubPartition(target), sandbox: true, contextIsolation: true, nodeIntegration: false,
  });
  fixture.assertNoPermissions(window);
  assert.deepEqual(window.webContents.openWindow?.(), { action: "deny" });
  for (const event of ["will-navigate", "will-redirect"]) {
    let prevented = false;
    window.webContents.emit(event, { preventDefault: () => { prevented = true; } });
    assert.equal(prevented, true);
  }

  const upgrade = {
    webContentsId: window.webContents.id,
    frame: window.webContents.mainFrame,
    initiatorOrigin: target.url.origin,
    resourceType: "webSocket",
    url: websocketURL,
    statusCode: 101,
  };
  for (const invalid of [
    { webContentsId: window.webContents.id + 1 }, { frame: {} }, { initiatorOrigin: "https://other.example" },
    { resourceType: "xhr" }, { url: "wss://other.example/persona/api/v1/ws" },
    { url: "wss://candidate.example/api/v1/ws" }, { statusCode: 401 }, { statusCode: 200 },
  ]) {
    assert.equal(fixture.blocksResponse({ ...upgrade, ...invalid }, window), false);
    assert.equal(window.destroyed, false);
  }
  assert.equal(fixture.blocksResponse(upgrade, window), true);
  assert.equal(await result, true);
  fixture.assertCleaned(window);
});

test("live hubPartition session keeps sandbox filter, cert pin, permissions, active connections, and live traffic intact", async t => {
  const fixture = await routeSessionFixture(t);
  const owners = new SessionHandlerOwners<MockSession>();
  const probeContents = new WeakSet<object>();
  const realHubSession = fixture.sessionFor(hubPartition(target));
  const liveViewContents = { id: 7 };

  // Simulate an existing live/retained Hub view already owning hubPartition(target).
  const ownerToken = owners.claim(realHubSession);
  assert.equal(owners.has(realHubSession), true);

  const hubSandboxBeforeRequest: BeforeRequestHandler = (_details, callback) => callback({ cancel: false });
  const hubCertVerifyProc: CertVerifyProc = (_req, callback) => callback(0);
  const hubPermRequest: PermissionRequestHandler = (sender, _perm, callback) => {
    callback(!probeContents.has(sender as object));
  };
  const hubPermCheck: PermissionCheckHandler = sender => !(sender && probeContents.has(sender as object));
  const hubDisplayMedia: DisplayMediaHandler = (_req, callback) => callback({ video: "primary-screen" });

  realHubSession.webRequest.onBeforeRequest(hubSandboxBeforeRequest);
  realHubSession.setCertificateVerifyProc(hubCertVerifyProc);
  realHubSession.setPermissionRequestHandler(hubPermRequest);
  realHubSession.setPermissionCheckHandler(hubPermCheck);
  realHubSession.setDisplayMediaRequestHandler(hubDisplayMedia);

  const beforeRequestCallsBefore = realHubSession.beforeRequestCalls;
  const certVerifyCallsBefore = realHubSession.certificateVerifyProcCalls;
  const permReqCallsBefore = realHubSession.permissionRequestCalls;
  const permCheckCallsBefore = realHubSession.permissionCheckCalls;
  const displayMediaCallsBefore = realHubSession.displayMediaRequestCalls;

  const pin = makeRealisticApplyPin();
  const loaded = fixture.loaded();
  const probePromise = fixture.confirmRouteSession(target, new AbortController().signal, pin.fn, {
    hasLiveSession: ses => owners.has(ses as unknown as MockSession),
    trackProbe: contents => {
      probeContents.add(contents);
      return () => { probeContents.delete(contents); };
    },
  });
  await loaded;

  const probeWindow = fixture.windows[0]!;
  assert.equal(probeWindow.partition, hubPartition(target), "probe must run in hubPartition(target) to access localStorage token");
  assert.equal(probeWindow.session, realHubSession);
  assert.equal(pin.calls, 0, "must not call applyPin or closeAllConnections on a live hub session");
  assert.equal(probeContents.has(probeWindow.webContents), true, "probe WebContents must be tracked while active");

  // Shared permission handlers must deny the probe while continuing to grant the live Hub view.
  assert.equal(realHubSession.permissionCheck?.(probeWindow.webContents, "notifications"), false);
  realHubSession.permissionRequest?.(probeWindow.webContents, "media", granted => assert.equal(granted, false));
  assert.equal(realHubSession.permissionCheck?.(liveViewContents, "notifications"), true);
  realHubSession.permissionRequest?.(liveViewContents, "media", granted => assert.equal(granted, true));

  // onBeforeSendHeaders must block probe writes/off-hub requests without blocking the live Hub view's requests.
  assert.equal(fixture.blocksRequest({ webContentsId: liveViewContents.id, method: "POST", url: target.url.href }, probeWindow), undefined);
  assert.equal(fixture.blocksRequest({ webContentsId: liveViewContents.id, method: "GET", url: "https://other.example/img.png" }, probeWindow), undefined);
  assert.equal(fixture.blocksRequest({ method: "POST", url: target.url.href }, probeWindow), undefined, "service worker requests on live session must not be cancelled");
  assert.equal(fixture.blocksRequest({ webContentsId: probeWindow.webContents.id, method: "POST", url: target.url.href }, probeWindow), true);
  assert.equal(fixture.blocksRequest({ webContentsId: probeWindow.webContents.id, method: "GET", url: "https://other.example/persona/" }, probeWindow), true);
  assert.equal(fixture.blocksRequest({ webContentsId: probeWindow.webContents.id, method: "GET", url: target.url.href }, probeWindow), false);

  // Live Hub view's WebSocket upgrade must not be cancelled or mistaken for the probe's upgrade.
  assert.equal(fixture.blocksResponse({
    webContentsId: liveViewContents.id,
    frame: {},
    initiatorOrigin: target.url.origin,
    resourceType: "webSocket",
    url: websocketURL,
    statusCode: 101,
  }, probeWindow), false);
  assert.equal(probeWindow.destroyed, false);

  // Probe's own top-frame 101 upgrade confirms the route session.
  assert.equal(fixture.blocksResponse({
    webContentsId: probeWindow.webContents.id,
    frame: probeWindow.webContents.mainFrame,
    initiatorOrigin: target.url.origin,
    resourceType: "webSocket",
    url: websocketURL,
    statusCode: 101,
  }, probeWindow), true);
  assert.equal(await probePromise, true);

  fixture.assertCleaned(probeWindow, { liveSession: true });
  assert.equal(probeContents.has(probeWindow.webContents), false, "probe WebContents must be removed from probeContents on teardown");

  // All 4 invariants on the live hubPartition(target) must remain completely untouched.
  assert.equal(realHubSession.beforeRequest, hubSandboxBeforeRequest);
  assert.equal(realHubSession.beforeRequestCalls, beforeRequestCallsBefore);
  assert.equal(realHubSession.certificateVerifyProc, hubCertVerifyProc);
  assert.equal(realHubSession.certificateVerifyProcCalls, certVerifyCallsBefore);
  assert.equal(realHubSession.permissionRequest, hubPermRequest);
  assert.equal(realHubSession.permissionRequestCalls, permReqCallsBefore);
  assert.equal(realHubSession.permissionCheck, hubPermCheck);
  assert.equal(realHubSession.permissionCheckCalls, permCheckCallsBefore);
  assert.equal(realHubSession.displayMediaRequest, hubDisplayMedia);
  assert.equal(realHubSession.displayMediaRequestCalls, displayMediaCallsBefore);
  assert.equal(realHubSession.closedConnections, 0, "live hub active connections must never be closed by route probe");

  // Releasing the last owner clears SessionHandlerOwners.has(session).
  assert.equal(owners.release(realHubSession, ownerToken), true);
  assert.equal(owners.has(realHubSession), false);
});

test("cold probe preserves a real Hub view that opens mid-probe before pin or teardown settles", async t => {
  const fixture = await routeSessionFixture(t);
  const owners = new SessionHandlerOwners<MockSession>();
  const probeContents = new WeakSet<object>();
  const realHubSession = fixture.sessionFor(hubPartition(target));

  let finishPin!: () => void;
  const pinGate = new Promise<void>(resolve => { finishPin = resolve; });
  const abort = new AbortController();
  const loaded = fixture.loaded();
  const probePromise = fixture.confirmRouteSession(target, abort.signal, async window => {
    window.webContents.session.webRequest.onBeforeRequest((_d, cb) => cb({ cancel: false }));
    window.webContents.session.setCertificateVerifyProc((_r, cb) => cb(0));
    await pinGate;
  }, {
    hasLiveSession: ses => owners.has(ses as unknown as MockSession),
    trackProbe: contents => {
      probeContents.add(contents);
      return () => { probeContents.delete(contents); };
    },
  });

  // While the cold probe is awaiting applyPin, a real Hub view claims the same hubPartition(target).
  const ownerToken = owners.claim(realHubSession);
  const liveSandboxFilter: BeforeRequestHandler = (_d, cb) => cb({ cancel: false });
  const liveCertProc: CertVerifyProc = (_r, cb) => cb(0);
  const livePermReq: PermissionRequestHandler = (sender, _p, cb) => cb(!probeContents.has(sender as object));
  const livePermCheck: PermissionCheckHandler = sender => !(sender && probeContents.has(sender as object));
  const liveDisplayMedia: DisplayMediaHandler = (_r, cb) => cb({ video: "screen" });
  realHubSession.webRequest.onBeforeRequest(liveSandboxFilter);
  realHubSession.setCertificateVerifyProc(liveCertProc);
  realHubSession.setPermissionRequestHandler(livePermReq);
  realHubSession.setPermissionCheckHandler(livePermCheck);
  realHubSession.setDisplayMediaRequestHandler(liveDisplayMedia);

  finishPin();
  await loaded;

  // Probe must NOT have overwritten the newly-opened real Hub view's permission handlers.
  assert.equal(realHubSession.permissionRequest, livePermReq);
  assert.equal(realHubSession.permissionCheck, livePermCheck);
  assert.equal(realHubSession.displayMediaRequest, liveDisplayMedia);

  // Tearing down the probe must NOT clear the real Hub view's sandbox filter, cert proc, or permissions.
  abort.abort();
  assert.equal(await probePromise, false);
  const probeWindow = fixture.windows[0]!;
  fixture.assertCleaned(probeWindow, { liveSession: true });
  assert.equal(probeContents.has(probeWindow.webContents), false);
  assert.equal(realHubSession.beforeRequest, liveSandboxFilter);
  assert.equal(realHubSession.certificateVerifyProc, liveCertProc);
  assert.equal(realHubSession.permissionRequest, livePermReq);
  assert.equal(realHubSession.permissionCheck, livePermCheck);
  assert.equal(realHubSession.displayMediaRequest, liveDisplayMedia);

  owners.release(realHubSession, ownerToken);
});

test("concurrent route probes on the same hubPartition multiplex webRequest hooks cleanly in both live and cold modes", async t => {
  for (const live of [true, false]) {
    const fixture = await routeSessionFixture(t);
    const owners = new SessionHandlerOwners<MockSession>();
    const probeContents = new WeakSet<object>();
    const realHubSession = fixture.sessionFor(hubPartition(target));
    const hubSandboxFilter: BeforeRequestHandler = (_d, cb) => cb({ cancel: false });
    const hubCertProc: CertVerifyProc = (_r, cb) => cb(0);
    const hubPermCheck: PermissionCheckHandler = sender => !(sender && probeContents.has(sender as object));

    let ownerToken: object | undefined;
    if (live) {
      ownerToken = owners.claim(realHubSession);
      realHubSession.webRequest.onBeforeRequest(hubSandboxFilter);
      realHubSession.setCertificateVerifyProc(hubCertProc);
      realHubSession.setPermissionCheckHandler(hubPermCheck);
    }

    const pin = makeRealisticApplyPin();
    const opts = {
      hasLiveSession: (ses: Session) => owners.has(ses as unknown as MockSession),
      trackProbe: (contents: WebContents) => {
        probeContents.add(contents);
        return () => { probeContents.delete(contents); };
      },
    };

    const abort1 = new AbortController();
    const abort2 = new AbortController();
    const loaded1 = fixture.loaded();
    const probe1 = fixture.confirmRouteSession(target, abort1.signal, pin.fn, opts);
    await loaded1;
    const win1 = fixture.windows[0]!;

    const loaded2 = fixture.loaded();
    const probe2 = fixture.confirmRouteSession(target, abort2.signal, pin.fn, opts);
    await loaded2;
    const win2 = fixture.windows[1]!;

    assert.equal(win1.session, realHubSession);
    assert.equal(win2.session, realHubSession);
    assert.equal(pin.calls, live ? 0 : 1, "live session must skip applyPin; cold concurrent probes must apply pin once without kicking sibling");

    // Abort probe 1 while probe 2 is still active.
    abort1.abort();
    assert.equal(await probe1, false);
    assert.equal(win1.destroyed, true);
    assert.equal(probeContents.has(win1.webContents), false);

    // Probe 2 must keep its webRequest interceptors, pin, and permission denial intact.
    assert.equal(win2.destroyed, false);
    assert.equal(probeContents.has(win2.webContents), true);
    assert.ok(realHubSession.beforeSendHeaders, "probe 2 onBeforeSendHeaders must survive probe 1 teardown");
    assert.ok(realHubSession.headersReceived, "probe 2 onHeadersReceived must survive probe 1 teardown");
    assert.ok(realHubSession.beforeRequest, "pin onBeforeRequest must remain active while probe 2 runs");
    assert.ok(realHubSession.certificateVerifyProc, "cert proc must remain active while probe 2 runs");
    assert.equal(fixture.blocksRequest({ webContentsId: win2.webContents.id, method: "POST", url: target.url.href }, win2), true);

    // Probe 2 confirms via 101 upgrade and then performs final teardown.
    assert.equal(fixture.blocksResponse({
      webContentsId: win2.webContents.id,
      frame: win2.webContents.mainFrame,
      initiatorOrigin: target.url.origin,
      resourceType: "webSocket",
      url: websocketURL,
      statusCode: 101,
    }, win2), true);
    assert.equal(await probe2, true);
    assert.equal(probeContents.has(win2.webContents), false);
    fixture.assertCleaned(win2, { liveSession: live });

    if (live) {
      assert.equal(realHubSession.beforeRequest, hubSandboxFilter);
      assert.equal(realHubSession.certificateVerifyProc, hubCertProc);
      assert.equal(realHubSession.permissionCheck, hubPermCheck);
      assert.equal(realHubSession.closedConnections, 0);
      if (ownerToken) owners.release(realHubSession, ownerToken);
    }
  }
});

test("SessionHandlerOwners.has and main.ts wiring protect live hub partitions and deny probeContents permissions", async () => {
  const owners = new SessionHandlerOwners<MockSession>();
  const ses = createMockSession(hubPartition(target));
  assert.equal(owners.has(ses), false);
  const first = owners.claim(ses);
  assert.equal(owners.has(ses), true);
  const second = owners.claim(ses);
  assert.equal(owners.has(ses), true);
  assert.equal(owners.release(ses, first), false);
  assert.equal(owners.has(ses), true);
  assert.equal(owners.release(ses, second), true);
  assert.equal(owners.has(ses), false);

  const main = await readFile(join(import.meta.dirname, "..", "..", "src", "main.ts"), "utf8");
  assert.ok(main.includes("const probeContents = new WeakSet<WebContents>();"), "main.ts must track probe WebContents");
  const secure = main.slice(main.indexOf("function secureHubWindow"), main.indexOf("function createAdminWindow"));
  assert.ok(secure.includes("if (probeContents.has(sender)) { callback(false); return; }"), "secureHubWindow permission request handler must deny probeContents");
  assert.ok(secure.includes("if (sender && probeContents.has(sender)) return false;"), "secureHubWindow permission check handler must deny probeContents");
  const reroute = main.slice(main.indexOf("async function rerouteTo"), main.indexOf("function syncRouteController"));
  assert.ok(reroute.includes("hasLiveSession: session => sessionOwners.has(session)"), "rerouteTo must pass sessionOwners.has to confirmRouteSession");
  assert.ok(reroute.includes("probeContents.add(contents)") && reroute.includes("probeContents.delete(contents)"), "rerouteTo must register and unregister probeContents");
});

test("session confirmation times out cleanly and cleans up cold handlers", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const fixture = await routeSessionFixture(t);
  const pin = makeRealisticApplyPin();
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, new AbortController().signal, pin.fn);
  await loaded;
  const win = fixture.windows[0]!;
  assert.equal(win.destroyed, false);
  t.mock.timers.tick(5_000);
  assert.equal(await result, false);
  fixture.assertCleaned(win);
});

test("async applyPin failure, late applyPin settlement, and loadURL rejection clean up cold hooks safely", async t => {
  const fixture = await routeSessionFixture(t);
  const pinRejected = await fixture.confirmRouteSession(target, new AbortController().signal, async window => {
    window.webContents.session.webRequest.onBeforeRequest((_d, cb) => cb({ cancel: false }));
    window.webContents.session.setCertificateVerifyProc((_r, cb) => cb(0));
    throw new Error("async pin failed");
  });
  assert.equal(pinRejected, false);
  fixture.assertCleaned(fixture.windows[0]!);

  const loadFailed = fixture.confirmRouteSession(target, new AbortController().signal, async window => {
    window.loadURL = async () => { throw new Error("ERR_CONNECTION_REFUSED"); };
    await makeRealisticApplyPin().fn(window);
  });
  assert.equal(await loadFailed, false);
  fixture.assertCleaned(fixture.windows[1]!);

  // Late-settling applyPin after abort must clean up any late-installed handlers without calling loadURL.
  const abort = new AbortController();
  let finishLatePin!: () => void;
  const lateGate = new Promise<void>(resolve => { finishLatePin = resolve; });
  const lateResult = fixture.confirmRouteSession(target, abort.signal, async window => {
    await lateGate;
    window.webContents.session.webRequest.onBeforeRequest((_d, cb) => cb({ cancel: false }));
    window.webContents.session.setCertificateVerifyProc((_r, cb) => cb(0));
  });
  const lateWin = fixture.windows[2]!;
  abort.abort();
  assert.equal(await lateResult, false);
  finishLatePin();
  await lateGate;
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(lateWin.loadedURL, undefined);
  fixture.assertCleaned(lateWin);
});

test("session confirmation blocks writes and unrelated requests and tears down on abort", async t => {
  const fixture = await routeSessionFixture(t);
  const abort = new AbortController();
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, abort.signal, async () => {});
  await loaded;
  assert.equal(fixture.blocksRequest({ method: "GET", url: websocketURL }), false);
  assert.equal(fixture.blocksRequest({ method: "GET", url: target.url.href }), false);
  assert.equal(fixture.blocksRequest({ method: "HEAD", url: target.url.href }), false);
  assert.equal(fixture.blocksRequest({ method: "POST", url: target.url.href }), true);
  assert.equal(fixture.blocksRequest({ method: "GET", url: "https://other.example/persona/" }), true);
  assert.equal(fixture.blocksRequest({ method: "GET", url: "https://candidate.example/outside/" }), true);
  abort.abort();
  assert.equal(await result, false);
  fixture.assertCleaned();
});

test("abort before session confirmation or during pin setup prevents a page load", async t => {
  const fixture = await routeSessionFixture(t);
  assert.equal(await fixture.confirmRouteSession(target, AbortSignal.abort(), async () => {
    assert.fail("an aborted confirmation must not begin pin setup");
  }), false);
  assert.equal(fixture.windows.length, 0);
  const abort = new AbortController();
  let finishPinSetup!: () => void;
  const pinSetup = new Promise<void>(resolve => { finishPinSetup = resolve; });
  const result = fixture.confirmRouteSession(target, abort.signal, () => pinSetup);
  assert.equal(fixture.windows.length, 1);
  abort.abort();
  assert.equal(await result, false);
  fixture.assertCleaned();
  finishPinSetup();
  await pinSetup;
  assert.equal(fixture.windows[0]?.loadedURL, undefined);
  fixture.assertCleaned();
});

test("onHeadersReceived still invokes callback and fails closed when mainFrame throws after destruction", async t => {
  const fixture = await routeSessionFixture(t);
  const abort = new AbortController();
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, abort.signal, async () => {});
  await loaded;
  const window = fixture.windows[0]!;
  Object.defineProperty(window.webContents, "mainFrame", {
    configurable: true,
    get() { throw new Error("Object has been destroyed"); },
  });
  const cancel = fixture.blocksResponse({
    webContentsId: window.webContents.id,
    frame: {},
    initiatorOrigin: target.url.origin,
    resourceType: "webSocket",
    url: websocketURL,
    statusCode: 101,
  });
  assert.equal(cancel, false);
  abort.abort();
  assert.equal(await result, false);
  fixture.assertCleaned();
});

test("synchronous applyPin throw settles false, cleans up abort listener and clears probe", async t => {
  const fixture = await routeSessionFixture(t);
  const abort = new AbortController();
  let removed = 0;
  const origRemove = abort.signal.removeEventListener.bind(abort.signal);
  abort.signal.removeEventListener = ((...args: Parameters<typeof abort.signal.removeEventListener>) => {
    if (args[0] === "abort") removed++;
    return origRemove(...args);
  }) as typeof abort.signal.removeEventListener;

  const ok = await fixture.confirmRouteSession(target, abort.signal, () => {
    throw new Error("pin setup sync boom");
  });
  assert.equal(ok, false);
  assert.equal(removed, 1, "abort listener must be removed when applyPin throws synchronously");
  fixture.assertCleaned();
});

test("render-process-gone, webContents destroyed, and main-frame did-fail-load abort early while subframe failures do not", async t => {
  for (const trigger of ["render-process-gone", "destroyed", "did-fail-load"] as const) {
    const fixture = await routeSessionFixture(t);
    const abort = new AbortController();
    const loaded = fixture.loaded();
    const result = fixture.confirmRouteSession(target, abort.signal, async () => {});
    await loaded;
    const window = fixture.windows[0]!;

    // Subframe load failure (e.g. blocked third-party iframe) must not abort confirmation.
    window.webContents.emit("did-fail-load", {}, -20, "ERR_BLOCKED_BY_CLIENT", "https://other.example/", false);
    assert.equal(window.destroyed, false);

    if (trigger === "did-fail-load") {
      window.webContents.emit("did-fail-load", {}, -105, "ERR_NAME_NOT_RESOLVED", target.url.href, true);
    } else {
      window.webContents.emit(trigger);
    }
    assert.equal(await result, false, `${trigger} must settle confirmation immediately`);
    fixture.assertCleaned();
  }
});

test("webRequest handlers and probeContents tracking are still cleared even if probe.destroy throws", async t => {
  const fixture = await routeSessionFixture(t);
  const probeContents = new WeakSet<object>();
  const abort = new AbortController();
  const loaded = fixture.loaded();
  const result = fixture.confirmRouteSession(target, abort.signal, async () => {}, {
    trackProbe: contents => {
      probeContents.add(contents);
      return () => { probeContents.delete(contents); };
    },
  });
  await loaded;
  const window = fixture.windows[0]!;
  assert.equal(probeContents.has(window.webContents), true);
  window.destroy = () => {
    window.destroyed = true;
    throw new Error("destroy boom");
  };
  abort.abort();
  await assert.rejects(result, /destroy boom/);
  assert.equal(probeContents.has(window.webContents), false, "probeContents must be unregistered even when destroy throws");
  fixture.assertCleaned();
});

test("seeded overlapping probe interleavings settle cleanly without stalling webRequest callbacks or leaking handlers", async t => {
  const fixture = await routeSessionFixture(t);
  const owners = new SessionHandlerOwners<MockSession>();
  const probeContents = new WeakSet<object>();
  const realHubSession = fixture.sessionFor(hubPartition(target));

  for (let seed = 1; seed <= 80; seed++) {
    const next = seeded(seed);
    const initiallyLive = next(2) === 1;
    let live = initiallyLive;
    let ownerToken: object | undefined;
    const hubBeforeRequest: BeforeRequestHandler = (_d, cb) => cb({ cancel: false });
    const hubCertProc: CertVerifyProc = (_r, cb) => cb(0);
    const hubPermCheck: PermissionCheckHandler = sender => !(sender && probeContents.has(sender as object));
    const claimLive = () => {
      if (ownerToken) return;
      ownerToken = owners.claim(realHubSession);
      realHubSession.webRequest.onBeforeRequest(hubBeforeRequest);
      realHubSession.setCertificateVerifyProc(hubCertProc);
      realHubSession.setPermissionCheckHandler(hubPermCheck);
      live = true;
    };
    if (initiallyLive) claimLive();

    const aborts = [new AbortController(), new AbortController()];
    let resolvePin!: () => void;
    let rejectPin!: (error: Error) => void;
    let applyPinCalls = 0;
    const pinMode = next(3);
    const pinPromise = new Promise<void>((res, rej) => { resolvePin = res; rejectPin = rej; });
    const results = aborts.map(abort => fixture.confirmRouteSession(target, abort.signal, () => {
      applyPinCalls++;
      if (pinMode === 0) throw new Error("sync pin error");
      return pinPromise;
    }, {
      hasLiveSession: ses => owners.has(ses as unknown as MockSession),
      trackProbe: contents => {
        probeContents.add(contents);
        return () => { probeContents.delete(contents); };
      },
    }));
    if (initiallyLive) {
      assert.equal(applyPinCalls, 0, `seed ${seed}: live session must never call applyPin`);
      pinPromise.catch(() => {});
    }
    if (seed % 3 === 0) aborts[0]!.abort();
    const windows = [fixture.windows.at(-2)!, fixture.windows.at(-1)!];
    const upgrades = windows.map(window => ({
      webContentsId: window.webContents.id,
      frame: window.webContents.mainFrame,
      initiatorOrigin: target.url.origin,
      resourceType: "webSocket",
      url: websocketURL,
      statusCode: 101,
    }));

    const actions = [
      () => { if (pinMode === 1) resolvePin(); else if (pinMode === 2) rejectPin(new Error("async pin error")); },
      () => aborts[0]!.abort(),
      () => aborts[1]!.abort(),
      claimLive,
      ...windows.flatMap((window, index) => [
        () => window.webContents.emit("render-process-gone"),
        () => {
          Object.defineProperty(window.webContents, "mainFrame", {
            configurable: true,
            get() { throw new Error("Object has been destroyed"); },
          });
          window.webContents.emit("destroyed");
        },
        () => window.webContents.emit("did-fail-load", {}, -20, "blocked", "https://other.example/", false),
        () => window.webContents.emit("did-fail-load", {}, -105, "failed", target.url.href, true),
        () => {
          try { fixture.blocksResponse(upgrades[index]!, window); } catch (err) {
            if (!(err instanceof assert.AssertionError)) throw err;
          }
        },
      ]),
    ];
    for (let step = 0; step < 5; step++) {
      if (seed % 4 === 0 && step === 2) claimLive();
      else actions[next(actions.length)]!();
      await Promise.resolve();
    }
    if (seed % 2 === 0) {
      aborts[0]!.abort();
      aborts[1]!.abort();
    }
    if (pinMode === 1) resolvePin();
    else if (pinMode === 2) rejectPin(new Error("async pin error"));
    aborts[0]!.abort();
    aborts[1]!.abort();

    const verified = await Promise.all(results);
    await new Promise<void>(resolve => setImmediate(resolve));
    for (const [index, result] of verified.entries()) {
      assert.equal(typeof result, "boolean", `seed ${seed}, probe ${index}`);
      const window = windows[index]!;
      assert.equal(probeContents.has(window.webContents), false, `seed ${seed}, probe ${index}`);
      fixture.assertCleaned(window, { liveSession: live });
    }
    if (live) {
      assert.equal(realHubSession.beforeRequest, hubBeforeRequest, `seed ${seed}`);
      assert.equal(realHubSession.certificateVerifyProc, hubCertProc, `seed ${seed}`);
      assert.equal(realHubSession.permissionCheck, hubPermCheck, `seed ${seed}`);
      if (initiallyLive) assert.equal(realHubSession.closedConnections, 0, `seed ${seed}`);
      if (ownerToken) owners.release(realHubSession, ownerToken);
      realHubSession.webRequest.onBeforeRequest(null);
      realHubSession.setCertificateVerifyProc(null);
    }
  }
});

test("late applyPin settlement from an aborted cold probe does not clear a newer probe's TLS pin or race its pin setup", async t => {
  const fixture = await routeSessionFixture(t);
  const realHubSession = fixture.sessionFor(hubPartition(target));

  let settleFirstPin!: () => void;
  const firstPinGate = new Promise<void>(resolve => { settleFirstPin = resolve; });
  const abort1 = new AbortController();
  let pin1Finished = false;
  let pin2StartedBeforePin1Settled = false;

  const probe1 = fixture.confirmRouteSession(target, abort1.signal, async window => {
    await firstPinGate;
    pin1Finished = true;
    // Simulate an applyPin that finishes after probe 1 was aborted.
    if (!window.isDestroyed()) {
      window.webContents.session.webRequest.onBeforeRequest((_d, cb) => cb({ cancel: false }));
      window.webContents.session.setCertificateVerifyProc((_r, cb) => cb(0));
    }
  });

  // Abort probe 1 while its applyPin is still pending.
  abort1.abort();
  assert.equal(await probe1, false);
  const win1 = fixture.windows[0]!;
  assert.equal(win1.destroyed, true);

  // Start probe 2 on the same hubPartition BEFORE probe 1's applyPin settles.
  let probe2PinCalls = 0;
  const probe2BeforeRequest: BeforeRequestHandler = (_d, cb) => cb({ cancel: false });
  const probe2CertProc: CertVerifyProc = (_r, cb) => cb(0);
  const loaded2 = fixture.loaded();
  const abort2 = new AbortController();
  const probe2 = fixture.confirmRouteSession(target, abort2.signal, async window => {
    probe2PinCalls++;
    if (!pin1Finished) pin2StartedBeforePin1Settled = true;
    window.webContents.session.webRequest.onBeforeRequest(probe2BeforeRequest);
    window.webContents.session.setCertificateVerifyProc(probe2CertProc);
  });

  // Now settle probe 1's late applyPin (resolving while probe 2 is active on the same session).
  settleFirstPin();
  await loaded2;
  const win2 = fixture.windows[1]!;

  assert.equal(pin2StartedBeforePin1Settled, false, "probe 2 must wait for probe 1's unsettled applyPin before running its own");
  assert.equal(probe2PinCalls, 1, "probe 2 must run applyPin with its live window after probe 1's aborted pin settles");
  assert.equal(realHubSession.beforeRequest, probe2BeforeRequest, "aborted probe 1 late cleanup must not clear probe 2's onBeforeRequest pin filter");
  assert.equal(realHubSession.certificateVerifyProc, probe2CertProc, "aborted probe 1 late cleanup must not clear probe 2's certificateVerifyProc");

  // Confirm probe 2 succeeds cleanly and cleans up on exit.
  assert.equal(fixture.blocksResponse({
    webContentsId: win2.webContents.id,
    frame: win2.webContents.mainFrame,
    initiatorOrigin: target.url.origin,
    resourceType: "webSocket",
    url: websocketURL,
    statusCode: 101,
  }, win2), true);
  assert.equal(await probe2, true);
  fixture.assertCleaned(win2);
});

test("late applyPin rejection from an aborted cold probe without hasLiveSession does not wipe a newer probe or live Hub view", async t => {
  const fixture = await routeSessionFixture(t);
  const owners = new SessionHandlerOwners<MockSession>();
  const realHubSession = fixture.sessionFor(hubPartition(target));

  let rejectFirstPin!: (err: Error) => void;
  const firstPinGate = new Promise<void>((_resolve, reject) => { rejectFirstPin = reject; });
  const abort1 = new AbortController();

  // Probe 1 has no hasLiveSession option and aborts while its applyPin is still pending.
  const probe1 = fixture.confirmRouteSession(target, abort1.signal, () => firstPinGate);
  abort1.abort();
  assert.equal(await probe1, false);

  // A live Hub view claims the session and installs its handlers; probe 2 runs with hasLiveSession and finishes.
  const ownerToken = owners.claim(realHubSession);
  const liveBeforeRequest: BeforeRequestHandler = (_d, cb) => cb({ cancel: false });
  const liveCertProc: CertVerifyProc = (_r, cb) => cb(0);
  const livePermCheck: PermissionCheckHandler = () => true;
  realHubSession.webRequest.onBeforeRequest(liveBeforeRequest);
  realHubSession.setCertificateVerifyProc(liveCertProc);
  realHubSession.setPermissionCheckHandler(livePermCheck);

  const loaded2 = fixture.loaded();
  const abort2 = new AbortController();
  const probe2 = fixture.confirmRouteSession(target, abort2.signal, async () => {
    assert.fail("live session must not invoke applyPin");
  }, {
    hasLiveSession: ses => owners.has(ses as unknown as MockSession),
  });
  await loaded2;
  abort2.abort();
  assert.equal(await probe2, false);

  // Now probe 1's stale applyPin rejects after probe 2 already finished.
  rejectFirstPin(new Error("late pin boom"));
  await Promise.resolve();
  await Promise.resolve();
  await Promise.resolve();

  assert.equal(realHubSession.beforeRequest, liveBeforeRequest, "late rejection must not clear live Hub view onBeforeRequest");
  assert.equal(realHubSession.certificateVerifyProc, liveCertProc, "late rejection must not clear live Hub view certificateVerifyProc");
  assert.equal(realHubSession.permissionCheck, livePermCheck, "late rejection must not clear live Hub view permissionCheck");
  owners.release(realHubSession, ownerToken);
});

test("synchronous applyPin throw while a sibling probe is active does not mark cold pin verified for subsequent probes", async t => {
  const fixture = await routeSessionFixture(t);
  const owners = new SessionHandlerOwners<MockSession>();
  const realHubSession = fixture.sessionFor(hubPartition(target));

  // Probe 1 starts while a live Hub view owns the session, keeping activeCount > 0 on hubPartition(target).
  const ownerToken = owners.claim(realHubSession);
  const loaded1 = fixture.loaded();
  const abort1 = new AbortController();
  const probe1 = fixture.confirmRouteSession(target, abort1.signal, async () => {
    assert.fail("live probe 1 must not call applyPin");
  }, {
    hasLiveSession: ses => owners.has(ses as unknown as MockSession),
  });
  await loaded1;

  // Live Hub view closes while probe 1 is still active on the same session.
  owners.release(realHubSession, ownerToken);

  // Probe 2 enters cold mode on the same target and throws synchronously inside applyPin.
  const probe2 = await fixture.confirmRouteSession(target, new AbortController().signal, () => {
    throw new Error("sync pin throw for target");
  }, {
    hasLiveSession: ses => owners.has(ses as unknown as MockSession),
  });
  assert.equal(probe2, false);

  // Probe 3 targets the same session while probe 1 is still active: it must NOT skip applyPin!
  let probe3PinCalls = 0;
  const probe3CertProc: CertVerifyProc = (_r, cb) => cb(0);
  const loaded3 = fixture.loaded();
  const abort3 = new AbortController();
  const probe3 = fixture.confirmRouteSession(target, abort3.signal, async window => {
    probe3PinCalls++;
    window.webContents.session.webRequest.onBeforeRequest((_d, cb) => cb({ cancel: false }));
    window.webContents.session.setCertificateVerifyProc(probe3CertProc);
  }, {
    hasLiveSession: ses => owners.has(ses as unknown as MockSession),
  });
  await loaded3;
  assert.equal(probe3PinCalls, 1, "subsequent probe must re-run applyPin after a synchronous applyPin throw");
  assert.equal(realHubSession.certificateVerifyProc, probe3CertProc);

  abort1.abort();
  abort3.abort();
  assert.equal(await probe1, false);
  assert.equal(await probe3, false);
  fixture.assertCleaned();
});

test("concurrent probe sharing an in-flight applyPin re-applies pin if the first probe aborts before installing hooks", async t => {
  const fixture = await routeSessionFixture(t);
  const realHubSession = fixture.sessionFor(hubPartition(target));

  let releaseFirstPin!: () => void;
  const firstPinGate = new Promise<void>(resolve => { releaseFirstPin = resolve; });
  let pinCalls = 0;
  const installedCertProc: CertVerifyProc = (_r, cb) => cb(0);

  const applyPin = async (window: BrowserWindow) => {
    pinCalls++;
    if (pinCalls === 1) {
      await firstPinGate;
    }
    // Mirrors main.ts applySessionPin: bails out without installing hooks if window was destroyed.
    if (window.isDestroyed()) return;
    window.webContents.session.webRequest.onBeforeRequest((_d, cb) => cb({ cancel: false }));
    window.webContents.session.setCertificateVerifyProc(installedCertProc);
  };

  const abort1 = new AbortController();
  const probe1 = fixture.confirmRouteSession(target, abort1.signal, applyPin);

  // Probe 2 joins concurrently on the same target while probe 1's applyPin is still in flight.
  const abort2 = new AbortController();
  const probe2 = fixture.confirmRouteSession(target, abort2.signal, applyPin);

  // Probe 1 aborts and destroys its window BEFORE applyPin finishes, so call #1 returns early without installing hooks.
  abort1.abort();
  assert.equal(await probe1, false);
  const loaded2 = fixture.loaded();
  releaseFirstPin();
  await loaded2;

  assert.equal(pinCalls, 2, "probe 2 must run applyPin itself because probe 1 was destroyed before pin setup completed");
  assert.equal(realHubSession.certificateVerifyProc, installedCertProc, "probe 2 must not loadURL without verified pin hooks");

  abort2.abort();
  assert.equal(await probe2, false);
  fixture.assertCleaned();
});

test("waiting probe aborted after prior probe installs late pin hooks still cleans up session handlers", async t => {
  const fixture = await routeSessionFixture(t);
  const realHubSession = fixture.sessionFor(hubPartition(target));

  let releaseFirstPin!: () => void;
  const firstPinGate = new Promise<void>(resolve => { releaseFirstPin = resolve; });
  const abort1 = new AbortController();
  const probe1 = fixture.confirmRouteSession(target, abort1.signal, async window => {
    await firstPinGate;
    // Install handlers late even after probe 1 aborted.
    window.webContents.session.webRequest.onBeforeRequest((_d, cb) => cb({ cancel: false }));
    window.webContents.session.setCertificateVerifyProc((_r, cb) => cb(0));
  });

  // Probe 1 aborts while applyPin is pending -> finally clears initial dirty flag while state stays retained.
  abort1.abort();
  assert.equal(await probe1, false);

  // Probe 2 starts and awaits probe 1's unsettled pin.
  const abort2 = new AbortController();
  let probe2PinCalls = 0;
  const probe2 = fixture.confirmRouteSession(target, abort2.signal, async () => {
    probe2PinCalls++;
  });

  // Probe 1's pin finishes late and installs handlers; immediately abort probe 2 before it runs its own pin.
  releaseFirstPin();
  await firstPinGate;
  abort2.abort();
  assert.equal(await probe2, false);
  assert.equal(probe2PinCalls, 0);
  fixture.assertCleaned();
});

test("concurrent probe inherits live-owner applyPin rejection while recovering if the prior owner had aborted", async t => {
  // Case 1: probe 1 stays alive and its applyPin rejects -> probe 2 sharing that pin fails cleanly without retrying.
  {
    const fixture = await routeSessionFixture(t);
    let rejectPin!: (err: Error) => void;
    const gate = new Promise<void>((_res, rej) => { rejectPin = rej; });
    let calls = 0;
    const applyPin = () => {
      calls++;
      return gate;
    };
    const p1 = fixture.confirmRouteSession(target, new AbortController().signal, applyPin);
    const p2 = fixture.confirmRouteSession(target, new AbortController().signal, applyPin);
    rejectPin(new Error("pin rejected for live probe"));
    assert.equal(await p1, false);
    assert.equal(await p2, false);
    assert.equal(calls, 1, "concurrent same-target probe should share a live owner's applyPin failure");
    fixture.assertCleaned();
  }

  // Case 2: probe 1 aborts before its applyPin rejects -> probe 2 recovers by running its own applyPin cleanly.
  {
    const fixture = await routeSessionFixture(t);
    const realHubSession = fixture.sessionFor(hubPartition(target));
    let rejectFirstPin!: (err: Error) => void;
    const gate = new Promise<void>((_res, rej) => { rejectFirstPin = rej; });
    let calls = 0;
    const probe2CertProc: CertVerifyProc = (_r, cb) => cb(0);
    const applyPin = async (window: BrowserWindow) => {
      calls++;
      if (calls === 1) return gate;
      window.webContents.session.webRequest.onBeforeRequest((_d, cb) => cb({ cancel: false }));
      window.webContents.session.setCertificateVerifyProc(probe2CertProc);
    };
    const abort1 = new AbortController();
    const p1 = fixture.confirmRouteSession(target, abort1.signal, applyPin);
    const abort2 = new AbortController();
    const p2 = fixture.confirmRouteSession(target, abort2.signal, applyPin);
    abort1.abort();
    assert.equal(await p1, false);
    const loaded2 = fixture.loaded();
    rejectFirstPin(new Error("aborted window applyPin error"));
    await loaded2;
    assert.equal(calls, 2, "probe 2 must recover and run its own applyPin when aborted probe 1's pin rejects");
    assert.equal(realHubSession.certificateVerifyProc, probe2CertProc);
    abort2.abort();
    assert.equal(await p2, false);
    fixture.assertCleaned();
  }
});

test("partial cold permission or webRequest hook installation error cleans up already-registered hooks", async t => {
  const fixture = await routeSessionFixture(t);
  const realHubSession = fixture.sessionFor(hubPartition(target));

  // Case 1: setPermissionCheckHandler throws after setPermissionRequestHandler succeeded.
  const origSetPermCheck = realHubSession.setPermissionCheckHandler;
  let throwPermCheck = true;
  realHubSession.setPermissionCheckHandler = handler => {
    if (throwPermCheck && handler !== null) {
      throwPermCheck = false;
      throw new Error("perm check install boom");
    }
    origSetPermCheck(handler);
  };
  const permFail = await fixture.confirmRouteSession(target, new AbortController().signal, async () => {});
  assert.equal(permFail, false);
  assert.equal(realHubSession.permissionRequest, null, "partially installed permissionRequest handler must be cleaned up");
  fixture.assertCleaned(fixture.windows[0]!);

  // Case 2: onHeadersReceived throws after onBeforeSendHeaders succeeded.
  const origOnHeaders = realHubSession.webRequest.onHeadersReceived;
  let throwHeaders = true;
  realHubSession.webRequest.onHeadersReceived = handler => {
    if (throwHeaders && handler !== null) {
      throwHeaders = false;
      throw new Error("headers received install boom");
    }
    origOnHeaders(handler);
  };
  const muxFail = await fixture.confirmRouteSession(target, new AbortController().signal, async () => {});
  assert.equal(muxFail, false);
  assert.equal(realHubSession.beforeSendHeaders, null, "partially installed onBeforeSendHeaders handler must be cleaned up");
  fixture.assertCleaned(fixture.windows[1]!);

  // Case 3: concurrent probes sharing a settled pin recover when one fails partway through permission setup.
  {
    const concurrentFixture = await routeSessionFixture(t);
    const sharedSession = concurrentFixture.sessionFor(hubPartition(target));
    const origCheck = sharedSession.setPermissionCheckHandler;
    let failOnce = true;
    sharedSession.setPermissionCheckHandler = handler => {
      if (failOnce && handler !== null) {
        failOnce = false;
        throw new Error("one-time perm check failure");
      }
      origCheck(handler);
    };
    let releasePin!: () => void;
    const pinGate = new Promise<void>(resolve => { releasePin = resolve; });
    const p1 = concurrentFixture.confirmRouteSession(target, new AbortController().signal, () => pinGate);
    const abort2 = new AbortController();
    const p2 = concurrentFixture.confirmRouteSession(target, abort2.signal, () => pinGate);
    releasePin();
    assert.equal(await p1, false);
    await new Promise<void>(resolve => setImmediate(resolve));
    const win2 = concurrentFixture.windows[1]!;
    assert.equal(win2.loadedURL, target.url.href);
    concurrentFixture.assertNoPermissions(win2);
    abort2.abort();
    assert.equal(await p2, false);
    concurrentFixture.assertCleaned();
  }

  // Case 4: concurrent probes sharing a settled pin recover when one fails partway through webRequest setup.
  {
    const concurrentFixture = await routeSessionFixture(t);
    const sharedSession = concurrentFixture.sessionFor(hubPartition(target));
    const origHeaders = sharedSession.webRequest.onHeadersReceived;
    let failOnce = true;
    sharedSession.webRequest.onHeadersReceived = handler => {
      if (failOnce && handler !== null) {
        failOnce = false;
        throw new Error("one-time headersReceived failure");
      }
      origHeaders(handler);
    };
    let releasePin!: () => void;
    const pinGate = new Promise<void>(resolve => { releasePin = resolve; });
    const p1 = concurrentFixture.confirmRouteSession(target, new AbortController().signal, () => pinGate);
    const p2 = concurrentFixture.confirmRouteSession(target, new AbortController().signal, () => pinGate);
    releasePin();
    assert.equal(await p1, false);
    await new Promise<void>(resolve => setImmediate(resolve));
    const win2 = concurrentFixture.windows[1]!;
    assert.equal(win2.loadedURL, target.url.href);
    assert.equal(concurrentFixture.blocksResponse({
      webContentsId: win2.webContents.id,
      frame: win2.webContents.mainFrame,
      initiatorOrigin: target.url.origin,
      resourceType: "webSocket",
      url: websocketURL,
      statusCode: 101,
    }, win2), true);
    assert.equal(await p2, true);
    concurrentFixture.assertCleaned();
  }
});
