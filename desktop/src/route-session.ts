import { BrowserWindow } from "electron";
import type {
  OnBeforeSendHeadersListenerDetails,
  OnHeadersReceivedListenerDetails,
  Session,
  WebContents,
} from "electron";
import { hubPartition } from "./sessions.js";
import { inHub } from "./urls.js";
import type { HubAddress } from "./urls.js";

const SESSION_PROBE_MS = 5_000;

export interface ConfirmRouteSessionOptions {
  /** Returns true when a live or retained Hub view already owns handlers and connections on this session. */
  readonly hasLiveSession?: (session: Session) => boolean;
  /** Registers a probe WebContents so shared session permission handlers deny it; returns an unregister callback. */
  readonly trackProbe?: (contents: WebContents) => () => void;
}

interface ProbeWebRequestEntry {
  onBeforeSendHeaders(details: OnBeforeSendHeadersListenerDetails): boolean;
  onHeadersReceived(
    details: OnHeadersReceivedListenerDetails,
    callback: (response: { cancel?: boolean }) => void,
  ): void;
}

interface SessionProbeState {
  activeCount: number;
  coldPinApplied: boolean;
  coldPinTarget: string | undefined;
  coldPinPromise: Promise<void> | undefined;
  coldPermissionsInstalled: boolean;
  webRequestInstalled: boolean;
  readonly probes: Map<number, ProbeWebRequestEntry>;
  readonly liveCheckers: Map<number, (session: Session) => boolean>;
}

const sessionStates = new WeakMap<Session, SessionProbeState>();

function getSessionState(session: Session): SessionProbeState {
  let state = sessionStates.get(session);
  if (!state) {
    state = {
      activeCount: 0,
      coldPinApplied: false,
      coldPinTarget: undefined,
      coldPinPromise: undefined,
      coldPermissionsInstalled: false,
      webRequestInstalled: false,
      probes: new Map(),
      liveCheckers: new Map(),
    };
    sessionStates.set(session, state);
  }
  return state;
}

function isSessionLive(session: Session, state: SessionProbeState, fallback?: (session: Session) => boolean): boolean {
  if (fallback?.(session)) return true;
  for (const check of state.liveCheckers.values()) {
    if (check(session)) return true;
  }
  return false;
}

function installWebRequestMux(session: Session, state: SessionProbeState): void {
  if (state.webRequestInstalled) return;
  const requests = session.webRequest;
  requests.onBeforeSendHeaders((details, callback) => {
    const id = details.webContentsId;
    if (id !== undefined) {
      const entry = state.probes.get(id);
      if (!entry) {
        callback({});
        return;
      }
      callback({ cancel: entry.onBeforeSendHeaders(details) });
      return;
    }
    if (isSessionLive(session, state)) {
      callback({});
      return;
    }
    let cancel = false;
    for (const entry of state.probes.values()) {
      if (entry.onBeforeSendHeaders(details)) {
        cancel = true;
        break;
      }
    }
    callback({ cancel });
  });
  requests.onHeadersReceived((details, callback) => {
    const id = details.webContentsId;
    const entry = id !== undefined ? state.probes.get(id) : undefined;
    if (!entry) {
      callback({ cancel: false });
      return;
    }
    entry.onHeadersReceived(details, callback);
  });
  state.webRequestInstalled = true;
}

function uninstallWebRequestMuxIfIdle(session: Session, state: SessionProbeState): void {
  if (state.probes.size > 0 || !state.webRequestInstalled) return;
  state.webRequestInstalled = false;
  const requests = session.webRequest;
  try { requests.onBeforeSendHeaders(null); } catch {}
  try { requests.onHeadersReceived(null); } catch {}
}

function clearColdSessionHandlers(session: Session, state: SessionProbeState, forcePinCleanup = false): void {
  if (state.coldPermissionsInstalled) {
    try { session.setPermissionRequestHandler(null); } catch {}
    try { session.setPermissionCheckHandler(null); } catch {}
    try { session.setDisplayMediaRequestHandler?.(null); } catch {}
    state.coldPermissionsInstalled = false;
  }
  if (state.coldPinApplied || forcePinCleanup) {
    try { session.webRequest.onBeforeRequest?.(null); } catch {}
    try { session.setCertificateVerifyProc?.(null); } catch {}
    state.coldPinApplied = false;
    state.coldPinTarget = undefined;
  }
}

/** Check whether the target profile already has a working sign-in before replacing a healthy window. */
export async function confirmRouteSession(
  target: HubAddress,
  signal: AbortSignal,
  applyPin: (window: BrowserWindow, target: HubAddress) => Promise<void>,
  options?: ConfirmRouteSessionOptions,
): Promise<boolean> {
  if (signal.aborted) return false;
  const probe = new BrowserWindow({
    show: false,
    webPreferences: { partition: hubPartition(target), sandbox: true, contextIsolation: true, nodeIntegration: false },
  });
  const contents = probe.webContents;
  const contentsID = contents.id;
  const session = contents.session;
  const hasLiveSession = options?.hasLiveSession;
  const state = getSessionState(session);
  state.activeCount++;
  if (hasLiveSession) state.liveCheckers.set(contentsID, hasLiveSession);

  let untrackProbe: (() => void) | undefined;
  const preventNavigation = (event: { preventDefault: () => void }) => event.preventDefault();
  const socket = new URL("api/v1/ws", target.url);
  socket.protocol = target.url.protocol === "https:" ? "wss:" : "ws:";
  const isHubSocket = (url: string) => url.split("?", 1)[0] === socket.href;
  const sameMainFrame = (frame: unknown): boolean => {
    if (probe.isDestroyed() || (typeof contents.isDestroyed === "function" && contents.isDestroyed())) return false;
    try {
      return frame === contents.mainFrame;
    } catch {
      return false;
    }
  };
  let registered = false;
  try {
    untrackProbe = options?.trackProbe?.(contents);
    contents.setWindowOpenHandler(() => ({ action: "deny" }));
    contents.on("will-navigate", preventNavigation);
    contents.on("will-redirect", preventNavigation);

    return await new Promise<boolean>(resolve => {
      let ended = false;
      const finish = (verified: boolean) => {
        if (ended) return;
        ended = true;
        clearTimeout(timer);
        signal.removeEventListener("abort", abort);
        contents.removeListener("render-process-gone", abort);
        contents.removeListener("destroyed", abort);
        contents.removeListener("did-fail-load", onFailLoad);
        resolve(verified);
      };
      const abort = () => finish(false);
      const onFailLoad = (...args: unknown[]) => {
        if (args[4] === true) abort();
      };
      const timer = setTimeout(abort, SESSION_PROBE_MS);
      timer.unref?.();
      signal.addEventListener("abort", abort, { once: true });
      contents.once("render-process-gone", abort);
      contents.once("destroyed", abort);
      contents.on("did-fail-load", onFailLoad);

      const liveAtStart = isSessionLive(session, state, hasLiveSession);
      let startedColdPin = false;
      let pin: Promise<void>;
      if (liveAtStart) {
        // A live Hub view already owns this session's sandbox filter, TLS pin, permissions, and connections.
        state.coldPinApplied = false;
        state.coldPinTarget = undefined;
        state.coldPermissionsInstalled = false;
        pin = Promise.resolve();
      } else if (state.coldPinPromise && state.coldPinTarget === target.url.href) {
        pin = state.coldPinPromise;
      } else if (state.coldPinApplied && state.coldPinTarget === target.url.href) {
        pin = Promise.resolve();
      } else {
        startedColdPin = true;
        state.coldPinApplied = true;
        state.coldPinTarget = target.url.href;
        try {
          const started = Promise.resolve(applyPin(probe, target));
          state.coldPinPromise = started;
          pin = started;
        } catch {
          state.coldPinPromise = undefined;
          abort();
          return;
        }
      }

      void pin.then(() => {
        if (state.coldPinPromise === pin) state.coldPinPromise = undefined;
        if (ended) {
          if (state.activeCount === 0 && !isSessionLive(session, state, hasLiveSession)) {
            clearColdSessionHandlers(session, state, startedColdPin);
          }
          return;
        }
        if (isSessionLive(session, state, hasLiveSession)) {
          state.coldPinApplied = false;
          state.coldPinTarget = undefined;
          state.coldPermissionsInstalled = false;
        } else if (!state.coldPermissionsInstalled) {
          session.setPermissionRequestHandler((_contents, _permission, callback) => callback(false));
          session.setPermissionCheckHandler(() => false);
          session.setDisplayMediaRequestHandler?.((_request, callback) => callback({}));
          state.coldPermissionsInstalled = true;
        }
        state.probes.set(contentsID, {
          onBeforeSendHeaders(details) {
            const read = details.method === "GET" || details.method === "HEAD";
            return ended || !read || !(inHub(target, details.url) || isHubSocket(details.url));
          },
          onHeadersReceived(details, callback) {
            const verified = !ended && details.webContentsId === contentsID && sameMainFrame(details.frame) &&
              details.initiatorOrigin === target.url.origin && details.resourceType === "webSocket" &&
              isHubSocket(details.url) && details.statusCode === 101;
            // The hub authenticates before upgrading. Stop the provisional socket before it runs the app session.
            callback({ cancel: verified });
            if (verified) finish(true);
          },
        });
        registered = true;
        installWebRequestMux(session, state);
        return probe.loadURL(target.url.href);
      }).catch(() => {
        if (state.coldPinPromise === pin) {
          state.coldPinPromise = undefined;
          state.coldPinTarget = undefined;
        }
        if (ended) {
          if (state.activeCount === 0 && !isSessionLive(session, state, hasLiveSession)) {
            clearColdSessionHandlers(session, state, startedColdPin);
          }
          return;
        }
        abort();
      });
    });
  } finally {
    let destroyError: unknown;
    let hasDestroyError = false;
    if (registered) {
      state.probes.delete(contentsID);
      uninstallWebRequestMuxIfIdle(session, state);
    }
    state.activeCount = Math.max(0, state.activeCount - 1);
    const stillLive = isSessionLive(session, state, hasLiveSession);
    state.liveCheckers.delete(contentsID);
    if (state.activeCount === 0) {
      state.coldPinPromise = undefined;
      if (!stillLive) clearColdSessionHandlers(session, state);
      if (state.probes.size === 0 && !state.webRequestInstalled) sessionStates.delete(session);
    }
    try {
      if (!probe.isDestroyed()) probe.destroy();
    } catch (error) {
      destroyError = error;
      hasDestroyError = true;
    }
    try {
      contents.removeListener("will-navigate", preventNavigation);
      contents.removeListener("will-redirect", preventNavigation);
    } catch {}
    try { untrackProbe?.(); } catch {}
    if (hasDestroyError) throw destroyError;
  }
}
