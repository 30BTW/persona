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

interface InFlightColdPin {
  promise: Promise<void>;
  readonly target: string;
  readonly ownerAlive: () => boolean;
  ownerAborted: boolean;
}

interface SessionProbeState {
  activeCount: number;
  pendingColdPins: number;
  coldPinDirty: boolean;
  coldPinVerifiedTarget: string | undefined;
  coldPinInFlight: InFlightColdPin | undefined;
  coldPermissionsInstalled: boolean;
  webRequestInstalled: boolean;
  lastLiveChecker: ((session: Session) => boolean) | undefined;
  readonly probes: Map<number, ProbeWebRequestEntry>;
  readonly liveCheckers: Map<number, (session: Session) => boolean>;
}

const sessionStates = new WeakMap<Session, SessionProbeState>();

function getSessionState(session: Session): SessionProbeState {
  let state = sessionStates.get(session);
  if (!state) {
    state = {
      activeCount: 0,
      pendingColdPins: 0,
      coldPinDirty: false,
      coldPinVerifiedTarget: undefined,
      coldPinInFlight: undefined,
      coldPermissionsInstalled: false,
      webRequestInstalled: false,
      lastLiveChecker: undefined,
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
  if (state.lastLiveChecker?.(session)) return true;
  return false;
}

function resetColdOwnership(state: SessionProbeState): void {
  state.coldPinDirty = false;
  state.coldPinVerifiedTarget = undefined;
  state.coldPermissionsInstalled = false;
}

function deleteSessionStateIfIdle(session: Session, state: SessionProbeState): void {
  if (
    state.activeCount === 0 &&
    state.pendingColdPins === 0 &&
    state.probes.size === 0 &&
    !state.webRequestInstalled &&
    sessionStates.get(session) === state
  ) {
    sessionStates.delete(session);
  }
}

function installColdPermissions(session: Session, state: SessionProbeState): void {
  if (state.coldPermissionsInstalled) return;
  let requestSet = false;
  let checkSet = false;
  try {
    session.setPermissionRequestHandler((_contents, _permission, callback) => callback(false));
    requestSet = true;
    session.setPermissionCheckHandler(() => false);
    checkSet = true;
    session.setDisplayMediaRequestHandler?.((_request, callback) => callback({}));
    state.coldPermissionsInstalled = true;
  } catch (error) {
    if (checkSet) {
      try { session.setPermissionCheckHandler(null); } catch {}
    }
    if (requestSet) {
      try { session.setPermissionRequestHandler(null); } catch {}
    }
    throw error;
  }
}

function installWebRequestMux(session: Session, state: SessionProbeState): void {
  if (state.webRequestInstalled) return;
  const requests = session.webRequest;
  let beforeSendSet = false;
  try {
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
    beforeSendSet = true;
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
  } catch (error) {
    if (beforeSendSet) {
      try { requests.onBeforeSendHeaders(null); } catch {}
    }
    throw error;
  }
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
  if (state.coldPinDirty || forcePinCleanup) {
    try { session.webRequest.onBeforeRequest?.(null); } catch {}
    try { session.setCertificateVerifyProc?.(null); } catch {}
    state.coldPinDirty = false;
    state.coldPinVerifiedTarget = undefined;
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
  if (hasLiveSession) {
    state.liveCheckers.set(contentsID, hasLiveSession);
    state.lastLiveChecker = hasLiveSession;
  }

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

      const prepareAndLoad = async (): Promise<void> => {
        while (true) {
          if (ended) return;
          if (isSessionLive(session, state, hasLiveSession)) {
            // A live Hub view already owns this session's sandbox filter, TLS pin, permissions, and connections.
            resetColdOwnership(state);
            break;
          }
          const existing = state.coldPinInFlight;
          if (existing) {
            try {
              await existing.promise;
            } catch {
              if (ended) return;
              if (!existing.ownerAborted && existing.target === target.url.href) {
                abort();
                return;
              }
            }
            continue;
          }
          if (state.coldPinVerifiedTarget === target.url.href) {
            break;
          }
          state.coldPinDirty = true;
          state.coldPinVerifiedTarget = undefined;
          let started: Promise<void>;
          try {
            started = Promise.resolve(applyPin(probe, target));
          } catch {
            abort();
            return;
          }
          state.pendingColdPins++;
          const inFlight: InFlightColdPin = {
            promise: undefined as unknown as Promise<void>,
            target: target.url.href,
            ownerAlive: () => !ended && !probe.isDestroyed(),
            ownerAborted: false,
          };
          const settledPin = started.then(
            () => {
              state.pendingColdPins = Math.max(0, state.pendingColdPins - 1);
              if (state.coldPinInFlight === inFlight) state.coldPinInFlight = undefined;
              const liveNow = isSessionLive(session, state, hasLiveSession);
              if (liveNow) {
                resetColdOwnership(state);
              } else {
                state.coldPinDirty = true;
                state.coldPinVerifiedTarget = inFlight.ownerAlive() ? target.url.href : undefined;
                if (ended && sessionStates.get(session) === state && state.activeCount === 0) {
                  clearColdSessionHandlers(session, state, true);
                }
              }
              deleteSessionStateIfIdle(session, state);
            },
            (error: unknown) => {
              inFlight.ownerAborted = !inFlight.ownerAlive();
              state.pendingColdPins = Math.max(0, state.pendingColdPins - 1);
              if (state.coldPinInFlight === inFlight) state.coldPinInFlight = undefined;
              const liveNow = isSessionLive(session, state, hasLiveSession);
              if (liveNow) {
                resetColdOwnership(state);
              } else {
                state.coldPinDirty = true;
                state.coldPinVerifiedTarget = undefined;
                if (ended && sessionStates.get(session) === state && state.activeCount === 0) {
                  clearColdSessionHandlers(session, state, true);
                }
              }
              deleteSessionStateIfIdle(session, state);
              throw error;
            },
          );
          inFlight.promise = settledPin;
          settledPin.catch(() => {});
          state.coldPinInFlight = inFlight;
          try {
            await settledPin;
          } catch {
            if (!ended) abort();
            return;
          }
          if (ended) return;
          if (isSessionLive(session, state, hasLiveSession)) {
            resetColdOwnership(state);
          }
          break;
        }

        if (ended) return;
        if (probe.isDestroyed()) {
          abort();
          return;
        }
        if (isSessionLive(session, state, hasLiveSession)) {
          resetColdOwnership(state);
        } else {
          installColdPermissions(session, state);
        }
        if (ended) return;
        if (probe.isDestroyed()) {
          abort();
          return;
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
        try {
          installWebRequestMux(session, state);
        } catch (error) {
          state.probes.delete(contentsID);
          registered = false;
          throw error;
        }
        if (ended) return;
        if (probe.isDestroyed()) {
          abort();
          return;
        }
        await probe.loadURL(target.url.href);
      };

      void prepareAndLoad().catch(() => {
        if (!ended) abort();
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
      if (!stillLive) clearColdSessionHandlers(session, state);
      deleteSessionStateIfIdle(session, state);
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
