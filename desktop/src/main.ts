import { ActiveRouteController, HubViewManager, SessionHandlerOwners, setHubViewLive } from "./hub-views.js";
import { hubViewWindow } from "./hub-view-window.js";
import { HubSwitcher, applyKnownHubEntries, extractHubsHandoff, savedHubRoutes, cleanHubEntries, type HubConnection, type HubHandoffEntry } from "./hub-switch.js";
import { networkInterfaces } from "node:os";
import { join } from "node:path";
import { BaseWindow, WebContentsView, BrowserWindow, Menu, app, clipboard, desktopCapturer, dialog, nativeTheme, net, protocol, screen, shell, powerMonitor, powerSaveBlocker, Notification } from "electron";
import type { ContextMenuParams, Session, WebContents } from "electron";
import { parseDeepLink, parseHubAddress, inHub, allowHubPermission } from "./urls.js";
import { AdminWindow, bindImagePreviewCleanup, ImagePreviewWindow, keepNavigation, openNewWindowLink, type HubLinkTargets } from "./hub-links.js";
import type { HubAddress } from "./urls.js";
import { appPairingURL } from "./pairing.js";
import { parseConnectInput, usesViaPairing, withInitialToken } from "./connect-input.js";
import { classifyConnectError } from "./connect-errors.js";
import {
  HubRouteController,
  HubRoutePreferences,
  buildSavedHubRoute,
  inspectCandidate,
  isConnectivityFailureError,
  pairingCandidates,
  parseSavedHubRoute,
  pickRoute,
  probePairing,
  routeCandidates,
} from "./hub-route.js";
import type { SavedHubRoute } from "./hub-route.js";
import { allowPinnedSessionRequest, isValidPin, verifyPinnedCertificate } from "./tls-pin.js";
import type { HubPin } from "./tls-pin.js";
import { HtmlSandboxController, isSandboxedWindowOpen } from "./html-sandbox.js";
import { setBadge } from "./badge.js";
import { installDesktopIPC, DesktopNotifications } from "./ipc.js";
import { installTerminalLocalIPC } from "./terminal-local-ipc.js";
import { applyDesktopThemeSource, parseDesktopThemeSource } from "./theme-source.js";
import { applyMacSurfaceStyle, liquidGlassVibrancy, seedMacSurfaceState } from "./surface-style.js";
import { PageRoutes } from "./page-routes.js";
import { installSetupIPC, installSetupProtocol } from "./setup-ipc.js";
import type { ConnectResponse } from "./setup-ipc.js";
import { SETUP_SCHEME, SETUP_URL } from "./setup-page.js";
import { EntryPreferences, type SavedEntries } from "./entry-preferences.js";
import { JSONStore } from "./store.js";
import { restoreWindow, DEFAULT_WINDOW } from "./window-state.js";
import { WindowZoom } from "./window-zoom.js";
import { MacCloseShortcut } from "./close-shortcut.js";
import { closeToTray, installTray } from "./tray.js";
import { openDesktop, trayLabels } from "./tray-menu.js";
import type { DesktopTray } from "./tray.js";
import { desktopLocale, loadStrings, type DesktopStrings } from "./strings.js";
import { appMenuTemplate } from "./app-menu.js";
import { installFileMenu } from "./file-menu.js";
import { installLinkMenu } from "./link-menu.js";
import { updateMenu } from "./update-state.js";
import type { UpdateMenuItem } from "./update-state.js";
import { hubPartition } from "./sessions.js";
import { confirmRouteSession } from "./route-session.js";
import { installSmokeCapture } from "./smoke.js";
import { installAutoUpdate } from "./updater.js";
import { HubWindowLifecycle, installHubBadgeReset } from "./hub-window-lifecycle.js";
import {
  MainWindowRecoveryController,
  RECOVERY_FALLBACK_PARTITION,
  allowFallbackSessionRequest,
  encodeRecoveryFallbackDataURL,
  isFallbackReloadURL,
  isRecoverableChildProcessGone,
  isRecoverableProcessGoneReason,
  recoveryFallbackCopy,
  sanitizeRecoveryURL,
  type HealthProbeOutcome,
  type RecoveryAttemptRequest,
  type RecoveryTrigger,
} from "./main-window-recovery.js";
import { desktopPresence } from "./presence.js";
import { NotchIsland, installIslandProtocol } from "./island.js";
import { EMPTY_ISLAND } from "./island-model.js";
import { deriveHubLabel, formatHubPrefix, MultiHubShellAggregator } from "./multi-hub.js";
import { SHORTCUTS, LIVE } from "./shell-actions.js";
import { DesktopLiveState, liveMenu, startsLive } from "./live.js";
import { DesktopRinger } from "./ring.js";
import { grantDisplay, pickScreen, screenSound } from "./display-capture.js";
import type { LiveLabels } from "./live.js";
import type { DesktopLive, DesktopLiveAction, DesktopSwitchHubOptions } from "../../spec/desktop-bridge.js";
import { ISLAND_SCHEME } from "./island-page.js";

installSmokeCapture();
// Electron takes this registration once, before the app is ready: every scheme of the app's own pages belongs here.
protocol.registerSchemesAsPrivileged([
  { scheme: ISLAND_SCHEME, privileges: { standard: true, secure: true } },
  { scheme: SETUP_SCHEME, privileges: { standard: true, secure: true } },
]);

let mainWindow: BrowserWindow | undefined;
let hostWindow: BaseWindow | undefined;
let fallbackView: WebContentsView | undefined;
let fallbackAuthorizedURL: string | undefined;
let fallbackThemeListener: (() => void) | undefined;
let lastMainHubURL: string | undefined;
interface KeptHub {
  readonly key: string;
  readonly window: BrowserWindow;
  readonly view: WebContentsView;
  readonly owner: HubAddress;
  route: SavedHubRoute | undefined;
  crashed: boolean;
  readonly ringer: DesktopRinger;
  setForeground(active: boolean): void;
  protected(): boolean;
  usable(): boolean;
  pendingManagerId?: string | undefined;
  managerReady: boolean;
  claimShellState(): void;
  dispose(): void;
}
const hubViews = new HubViewManager<KeptHub>(3);
const multiHub = new MultiHubShellAggregator(({ needsYou, working, unread }) =>
  (desktopStrings.island_counts ?? "{needsYou} need you, {working} working, {unread} unread")
    .replace("{needsYou}", String(needsYou)).replace("{working}", String(working)).replace("{unread}", String(unread)));
const hubLabels = new Map<string, string>();
const shellOwners = new Map<string, KeptHub>();
let lastHubBadgesJSON = "{}";
let lastHubRostersJSON = "[]";
let recentHubs: string[] = [];
let prewarmStarted = false;
let replacedInSetup = false;

function sendHubRosters(): void {
  const rosters = multiHub.rosterSnapshot();
  const json = JSON.stringify(rosters);
  if (json === lastHubRostersJSON) return;
  lastHubRostersJSON = json;
  for (const kept of shellOwners.values()) {
    if (kept.usable() && !kept.window.webContents.isDestroyed() && inHub(kept.owner, kept.window.webContents.getURL())) {
      kept.window.webContents.send("desktop:hub-rosters-changed", rosters);
    }
  }
}

function syncBadge(): void {
  setBadge(mainWindow, multiHub.totalBadge());
  const hubBadges = multiHub.badgeSnapshot();
  const hubBadgesJSON = JSON.stringify(hubBadges, Object.keys(hubBadges).sort());
  if (hubBadgesJSON !== lastHubBadgesJSON) {
    lastHubBadgesJSON = hubBadgesJSON;
    for (const kept of shellOwners.values()) {
      if (kept.usable() && !kept.window.webContents.isDestroyed() && inHub(kept.owner, kept.window.webContents.getURL())) {
        kept.window.webContents.send("desktop:hub-badges-changed", hubBadges);
      }
    }
  }
  sendHubRosters();
}

function syncHubShell(): void {
  const owners = [...shellOwners.values()].map(kept => kept.owner);
  const rosterByKey = new Map(multiHub.rosterSnapshot().map(roster => [roster.url, roster]));
  for (const kept of shellOwners.values()) {
    multiHub.setHubLabel(kept.key, deriveHubLabel(kept.owner, hubLabels, owners, kept.key, rosterByKey.get(kept.key)?.hubName));
    multiHub.setHubAliases(kept.key, hubAliasAddresses(kept));
  }
  multiHub.setForeground(hubViews.active?.key);
  syncBadge();
  live.set(multiHub.liveSnapshot());
  island.setState(multiHub.islandSnapshot(), hubViews.active?.window.webContents.id);
  island.setRings(multiHub.ringsSnapshot());
}

async function focusHub(kept: KeptHub, route?: string): Promise<void> {
  if (!kept.usable() || (route && !inHub(kept.owner, new URL(route, kept.owner.url)))) return;
  if (hubViews.active !== kept) {
    if (hubViews.get(kept.key) !== kept || !(await switchHub(kept.key)).ok) return;
  }
  if (hubViews.active !== kept || !kept.usable()) return;
  kept.window.show();
  kept.window.focus();
  kept.window.webContents.focus();
  if (route) openRoute(kept.window, route);
}
const sessionOwners = new SessionHandlerOwners<Electron.Session>();
let pendingHubView: { view: KeptHub; fresh: boolean } | undefined;
let pendingHubHandoff: readonly HubHandoffEntry[] | undefined;
let pendingManagerId: string | undefined;
let sharedSurfaceStyle: DesktopSurfaceStyle = "default";
function layoutHubViews(): void {
  if (!hostWindow || hostWindow.isDestroyed()) return;
  const [width = 0, height = 0] = hostWindow.getContentSize();
  const bounds = { x: 0, y: 0, width, height };
  hubViews.active?.view.setBounds(bounds);
  if (fallbackView && !fallbackView.webContents.isDestroyed()) fallbackView.setBounds(bounds);
}

function disposeFallbackView(restoreForeground = true): void {
  if (fallbackThemeListener) {
    nativeTheme.removeListener("updated", fallbackThemeListener);
    fallbackThemeListener = undefined;
  }
  const view = fallbackView;
  fallbackView = undefined;
  fallbackAuthorizedURL = undefined;
  if (view) {
    try {
      if (hostWindow && !hostWindow.isDestroyed()) hostWindow.contentView.removeChildView(view);
    } catch { /* Best-effort detachment during host teardown. */ }
    try {
      if (!view.webContents.isDestroyed()) view.webContents.close({ waitForBeforeUnload: false });
    } catch { /* Best-effort cleanup of fallback contents. */ }
  }
  if (restoreForeground && !quitting && hostWindow && !hostWindow.isDestroyed()) {
    const active = hubViews.active;
    if (active && active.window === mainWindow && isMainWindowUsable(active.window)) {
      try {
        active.view.setVisible(true);
      } catch { /* Best-effort foreground visibility restore. */ }
      layoutHubViews();
    }
  }
}

function isMainWindowUsable(window: BrowserWindow | undefined = mainWindow): boolean {
  if (!window || window.isDestroyed()) return false;
  const kept = keptWindows.get(window);
  if (!kept || !kept.usable()) return false;
  const contents = window.webContents;
  if (contents.isDestroyed()) return false;
  if (typeof contents.isCrashed === "function" && contents.isCrashed()) return false;
  return true;
}

function isMainViewHealthy(window: BrowserWindow | undefined = mainWindow): boolean {
  return isMainWindowUsable(window) && mainWindowRecovery.phase === "healthy";
}

function repaintMainWindow(): void {
  layoutHubViews();
  if (!mainWindow || mainWindow.isDestroyed() || mainWindow.webContents.isDestroyed()) return;
  if (typeof mainWindow.webContents.invalidate === "function") mainWindow.webContents.invalidate();
}

function showAndFocusMainWindow(): void {
  if (!mainWindow || mainWindow.isDestroyed()) return;
  if (mainWindow.isMinimized()) mainWindow.restore();
  mainWindow.show();
  if (!setupWindow || setupWindow.isDestroyed()) {
    mainWindow.focus();
    mainWindow.webContents.focus();
  }
}

async function probeMainViewHealth(): Promise<HealthProbeOutcome> {
  const window = mainWindow;
  const owner = hub;
  if (quitting || switchingHub || !owner || !window || window.isDestroyed()) return "skip";
  if (!isMainWindowUsable(window)) return "unhealthy";
  const contents = window.webContents;
  if (contents.isLoadingMainFrame()) return "skip";
  const currentURL = contents.getURL();
  if (!currentURL || !inHub(owner, currentURL)) return "skip";
  if (typeof contents.executeJavaScript !== "function") return "skip";
  try {
    // Read-only liveness check with zero DOM mutation and no requestAnimationFrame dependency
    // so healthy pages never lose unsent drafts or false-timeout on VSync pauses.
    const alive = await contents.executeJavaScript(
      "document.readyState !== undefined && document.body !== null",
      false,
    );
    return alive === true ? "healthy" : "unhealthy";
  } catch {
    return "unhealthy";
  }
}

function showRecoveryFallback(_trigger: RecoveryTrigger, shouldFocus: boolean): void {
  if (quitting) return;
  const host = hostWindow;
  if (!host || host.isDestroyed()) {
    if (shouldFocus && hub) void showSetup().catch(() => {});
    return;
  }
  disposeFallbackView(false);
  try {
    hubViews.active?.view.setVisible(false);
  } catch { /* Crashed foreground view may already be torn down. */ }
  const locale = desktopLocale(app.getLocale());
  const dataURL = encodeRecoveryFallbackDataURL(recoveryFallbackCopy(desktopStrings), locale);
  fallbackAuthorizedURL = dataURL;
  const view = new WebContentsView({
    webPreferences: {
      partition: RECOVERY_FALLBACK_PARTITION,
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      webSecurity: true,
      allowRunningInsecureContent: false,
      javascript: false,
      devTools: !app.isPackaged,
      nodeIntegrationInWorker: false,
      nodeIntegrationInSubFrames: false,
      webviewTag: false,
    },
  });
  view.setBackgroundColor(windowBackground());
  const contents = view.webContents;
  contents.setWindowOpenHandler(() => ({ action: "deny" }));
  contents.on("will-attach-webview", event => event.preventDefault());
  contents.on("will-redirect", event => event.preventDefault());
  contents.on("will-navigate", (event, url) => {
    event.preventDefault();
    if (isFallbackReloadURL(url)) mainWindowRecovery.onManualReload();
  });
  contents.on("render-process-gone", () => {
    if (fallbackView !== view) return;
    disposeFallbackView(false);
    if (quitting || !hostWindow || hostWindow.isDestroyed()) return;
    mainWindowRecovery.onFallbackRenderProcessGone();
  });
  const ses = contents.session;
  ses.webRequest.onBeforeRequest((details, callback) => {
    callback({ cancel: !allowFallbackSessionRequest(details.url, fallbackAuthorizedURL) });
  });
  ses.setPermissionRequestHandler((_sender, _permission, callback) => callback(false));
  ses.setPermissionCheckHandler(() => false);
  const onTheme = () => {
    if (fallbackView === view && !contents.isDestroyed()) view.setBackgroundColor(windowBackground());
  };
  fallbackThemeListener = onTheme;
  nativeTheme.on("updated", onTheme);
  fallbackView = view;
  host.contentView.addChildView(view);
  view.setVisible(true);
  layoutHubViews();
  if (shouldFocus && (!setupWindow || setupWindow.isDestroyed())) {
    if (host.isMinimized()) host.restore();
    host.show();
    host.focus();
  }
  void contents.loadURL(dataURL).catch(() => {});
}

async function recoverMainWindowView(request: RecoveryAttemptRequest): Promise<boolean> {
  const owner = hub;
  const route = hubRoute;
  if (quitting || switchingHub || !owner) return false;
  const generation = hubWindow.generation;
  const wasVisible = Boolean(hostWindow && !hostWindow.isDestroyed() && hostWindow.isVisible());
  const currentURL = mainWindow && !mainWindow.isDestroyed() && !mainWindow.webContents.isDestroyed()
    ? mainWindow.webContents.getURL()
    : lastMainHubURL;
  const targetURL = sanitizeRecoveryURL(currentURL, owner.url.href, url => inHub(owner, url));
  let candidate: BrowserWindow | undefined;
  try {
    candidate = await createHubView(owner, route, targetURL, true);
  } catch {
    return false;
  }
  const newKept = candidate && keptWindows.get(candidate);
  if (
    quitting ||
    switchingHub ||
    owner !== hub ||
    generation !== hubWindow.generation ||
    !candidate ||
    !newKept ||
    !newKept.usable()
  ) {
    if (newKept) newKept.dispose();
    else if (candidate && !candidate.isDestroyed()) candidate.destroy();
    return false;
  }
  disposeFallbackView(false);
  connectionFailed = false;
  hubViews.commit(newKept);
  mainWindow = newKept.window;
  lastMainHubURL = sanitizeRecoveryURL(candidate.webContents.getURL(), owner.url.href, url => inHub(owner, url));
  syncHubShell();
  layoutHubViews();
  syncRouteController();
  if (wasVisible && !request.userInitiated) {
    mainWindow.show();
  }
  return true;
}

function flushPendingDeepLink(): void {
  if (!pendingDeepLink) return;
  const queued = pendingDeepLink;
  pendingDeepLink = undefined;
  navigateFromDeepLink(queued);
}

function handleFallbackUnavailable(): void {
  if (quitting || switchingHub) return;
  const hostWasVisible = Boolean(hostWindow && !hostWindow.isDestroyed() && hostWindow.isVisible());
  if (hostWasVisible) hostWindow?.hide();
  if (!hostWasVisible && (!setupWindow || setupWindow.isDestroyed())) return;
  if (setupWindow && !setupWindow.isDestroyed()) {
    setupWindow.show();
    setupWindow.focus();
    return;
  }
  void showSetup().catch(() => {});
}

const mainWindowRecovery = new MainWindowRecoveryController({
  hasWindow: () => Boolean(hub && ((mainWindow && !mainWindow.isDestroyed()) || hubViews.active || fallbackView)),
  isWindowUsable: () => isMainWindowUsable(mainWindow),
  isWindowVisible: () => Boolean(hostWindow && !hostWindow.isDestroyed() && hostWindow.isVisible() && !hostWindow.isMinimized()),
  isWindowLoading: () => Boolean(mainWindow && !mainWindow.isDestroyed() && !mainWindow.webContents.isDestroyed() && mainWindow.webContents.isLoadingMainFrame()),
  isRecoveryBlocked: () => quitting || switchingHub,
  showAndFocus: showAndFocusMainWindow,
  onRecoveryHealthy: flushPendingDeepLink,
  repaint: repaintMainWindow,
  probeHealth: probeMainViewHealth,
  performRecovery: recoverMainWindowView,
  showFallback: showRecoveryFallback,
  clearFallback: disposeFallbackView,
  onFallbackUnavailable: handleFallbackUnavailable,
});

async function openOrRecoverMainWindow(): Promise<unknown> {
  if (quitting) return undefined;
  if ((mainWindow && !mainWindow.isDestroyed()) || hubViews.active || mainWindowRecovery.isFallbackActive) {
    mainWindowRecovery.onUserActivate();
    return mainWindow;
  }
  return showMain();
}
function publishToHubViews(channel: string, value: unknown): void {
  for (const kept of hubViews.views) if (!kept.window.isDestroyed()) kept.window.webContents.send(channel, value);
}
function refreshSurfaces(style: DesktopSurfaceStyle): void {
  sharedSurfaceStyle = style;
  for (const kept of hubViews.views) {
    if (process.platform === "darwin") applySurfaceStyle(kept.window, style);
    else kept.window.setBackgroundColor(windowBackground());
  }
}

let desktopStrings: DesktopStrings;
let entries: EntryPreferences;
let hub: HubAddress | undefined;
let hubRoute: SavedHubRoute | undefined;
let hubRoutes: Record<string, SavedHubRoute> = {};
let switchingHub = false;
const activeRouteController = new ActiveRouteController<SavedHubRoute, BrowserWindow, HubRouteController>();
const routePreferences = new WeakMap<SavedHubRoute, HubRoutePreferences>();
let hubPins: Record<string, string> = {};
const verifiedLinkPins = new Map<string, string>();
let pendingInitialURL: { readonly origin: string; readonly href: string } | undefined;
let connectionFailed = false;
let quitting = false;
let pendingDeepLink: string | undefined;
let setupWindow: BrowserWindow | undefined;
let screenLocked = false;
let presenceTimer: ReturnType<typeof setInterval> | undefined;
const hubWindow = new HubWindowLifecycle<BrowserWindow | undefined>();
const store = () => JSONStore.inUserData(app.getPath("userData"));
const windowZoom = new WindowZoom(process.platform, zoomFactor => store().update({ zoomFactor }));
const closeShortcut = new MacCloseShortcut(process.platform);

function normalizeHubKey(raw: unknown): string | undefined {
  if (typeof raw !== "string" || !raw.trim()) return undefined;
  try { return parseHubAddress(raw).url.href.replace(/\/+$/, ""); } catch { return undefined; }
}

function rememberHub(key: string): void {
  const normalized = normalizeHubKey(key);
  if (!normalized || recentHubs[0] === normalized) return;
  recentHubs = [normalized, ...recentHubs.filter(value => value !== normalized)].slice(0, hubViews.limit);
  void store().update({ recentHubs });
}

function persistHubDirectory(): void {
  void store().update({ recentHubs, hubLabels: Object.fromEntries(hubLabels) });
}

function routeMemberAddresses(route: SavedHubRoute | undefined): readonly string[] {
  if (!route) return [];
  const members = new Set<string>();
  for (const candidate of [...(route.alt ?? []), ...(route.via ?? [])]) {
    const value = candidate.trim();
    if (value && value !== route.primary) members.add(value);
  }
  return [...members];
}

function routeDirectAddresses(route: SavedHubRoute | undefined): readonly string[] {
  if (!route) return [];
  const addresses = new Set<string>();
  for (const candidate of route.alt ?? []) {
    const value = candidate.trim();
    if (value && value !== route.primary) addresses.add(value);
  }
  return [...addresses];
}

function routeViaAddresses(route: SavedHubRoute | undefined): readonly string[] {
  if (!route) return [];
  const direct = routeDirectAddresses(route);
  const addresses = new Set<string>();
  for (const candidate of route.via ?? []) {
    const value = candidate.trim();
    if (value && value !== route.primary && !direct.includes(value)) addresses.add(value);
  }
  return [...addresses];
}

/** 2 for a primary or direct alternate address, 1 for a relay member address, 0 otherwise. */
function routeAddressRank(route: SavedHubRoute | undefined, address: string): 0 | 1 | 2 {
  if (!route) return 0;
  if (route.primary === address || routeDirectAddresses(route).includes(address)) return 2;
  if (routeViaAddresses(route).includes(address)) return 1;
  return 0;
}

function keptHubAddressRank(kept: KeptHub, address: string): 0 | 1 | 2 {
  if (kept.route) return routeAddressRank(kept.route, address);
  return kept.key === address || kept.owner.url.href === address ? 2 : 0;
}

type AddressMatch<T> =
  | { readonly kind: "none" }
  | { readonly kind: "unique"; readonly match: T }
  | { readonly kind: "ambiguous" };

type AddressEntry =
  | { readonly kind: "route"; readonly route: SavedHubRoute; readonly rank: 1 | 2 }
  | { readonly kind: "view"; readonly kept: KeptHub; readonly route: SavedHubRoute | undefined; readonly rank: 1 | 2 };

function routeIdentity(route: SavedHubRoute): string {
  return `${route.primary}\u0000${route.hubId ?? ""}`;
}

/** Saved routes and retained views matching an address: exact primary or direct alternate matches win over relay
 *  members, and a supplied hubId requires an exact identity match first, so a relay address shared by different
 *  groups is refused rather than attributed to whichever route or view happens to come first. */
function addressEntries(address: string, hubId?: string): readonly AddressEntry[] {
  const entries: AddressEntry[] = [];
  for (const route of Object.values(hubRoutes)) {
    const rank = routeAddressRank(route, address);
    if (rank !== 0) entries.push({ kind: "route", route, rank });
  }
  for (const kept of hubViews.views) {
    const rank = keptHubAddressRank(kept, address);
    if (rank !== 0) entries.push({ kind: "view", kept, route: kept.route, rank });
  }
  const selected = hubId ? entries.filter(entry => entry.route?.hubId === hubId) : entries;
  const exact = selected.filter(entry => entry.rank === 2);
  return exact.length > 0 ? exact : selected;
}

function lookupSavedHubRoute(address: string, hubId?: string): AddressMatch<SavedHubRoute> {
  const routes = new Map<string, SavedHubRoute>();
  for (const entry of addressEntries(address, hubId)) {
    if (entry.route) routes.set(routeIdentity(entry.route), entry.route);
  }
  if (routes.size === 0) return { kind: "none" };
  if (routes.size > 1) return { kind: "ambiguous" };
  const route = routes.values().next().value;
  return route ? { kind: "unique", match: route } : { kind: "none" };
}

function findSavedHubRoute(address: string, hubId?: string): SavedHubRoute | undefined {
  const match = lookupSavedHubRoute(address, hubId);
  return match.kind === "unique" ? match.match : undefined;
}

function lookupRetainedHub(address: string, hubId?: string): AddressMatch<KeptHub> {
  const entries = addressEntries(address, hubId);
  const routes = new Set<string>();
  const views: KeptHub[] = [];
  for (const entry of entries) {
    if (entry.route) routes.add(routeIdentity(entry.route));
    if (entry.kind === "view") views.push(entry.kept);
  }
  if (routes.size > 1) return { kind: "ambiguous" };
  const first = views[0];
  if (!first) return { kind: "none" };
  return views.length === 1 ? { kind: "unique", match: first } : { kind: "ambiguous" };
}

function retainedHub(address: string, hubId?: string): KeptHub | undefined {
  const match = lookupRetainedHub(address, hubId);
  return match.kind === "unique" ? match.match : undefined;
}

/** Register only addresses that resolve uniquely to this view: the active connection address and relay members
 *  shared with another saved route or another group's exact address are left out so badges and rosters never
 *  attribute them to one group by iteration order. */
function hubAliasAddresses(kept: KeptHub): readonly string[] {
  if (!kept.route) return [...new Set<string>([kept.key, kept.owner.url.href])];
  const aliases = new Set<string>([kept.key]);
  for (const address of new Set<string>([kept.owner.url.href, ...routeMemberAddresses(kept.route)])) {
    if (!address || address === kept.key) continue;
    const routeMatch = lookupSavedHubRoute(address);
    if (routeMatch.kind !== "unique" || routeIdentity(routeMatch.match) !== routeIdentity(kept.route)) continue;
    const retainedMatch = lookupRetainedHub(address);
    if (retainedMatch.kind === "ambiguous") continue;
    if (retainedMatch.kind === "unique" && retainedMatch.match !== kept) continue;
    aliases.add(address);
  }
  return [...aliases];
}

function syncKnownHubs(entries: readonly HubHandoffEntry[]): void {
  recentHubs = applyKnownHubEntries({
    entries,
    recentHubs,
    hubLabels,
    limit: hubViews.limit,
    replacedInSetup,
    activeKey: hubViews.active?.key,
    resolvePrimary: address => retainedHub(address)?.key ?? findSavedHubRoute(address)?.primary,
    isRetained: address => Boolean(retainedHub(address)),
    onRemoved: address => {
      const kept = retainedHub(address);
      if (kept && kept !== hubViews.active && !kept.protected()) { hubViews.forget(kept); kept.dispose(); }
    },
  });
  persistHubDirectory();
  syncHubShell();
  if (!replacedInSetup && !process.env.PERSONA_HUB_URL && hubViews.active && hubViews.views.length < hubViews.limit && recentHubs.some(key => !retainedHub(parseHubAddress(key).url.href))) {
    void prewarmRecentHubs();
  }
}

function deliverManagerSelection(kept: KeptHub): void {
  if (!kept.managerReady || !kept.pendingManagerId || !kept.usable()) return;
  kept.window.webContents.send("desktop:select-manager", kept.pendingManagerId);
  kept.pendingManagerId = undefined;
}

// Calls and meetings (live.ts, #21379): what the page keeps live, which the tray offers to act on; the system is kept
// from suspending the app while one is, and Quit asks first. The tray's words come with the strings, once loaded.
let liveLabels: LiveLabels | undefined;
let drawLive: (live: DesktopLive) => void = () => {};
const live = new DesktopLiveState(powerSaveBlocker, next => {
  drawLive(next);
  island.setLive(next);
});
let quitConfirmed = false;
let quitWords: { call: string; recording: string; detail: string; quit: string; cancel: string } | undefined;

/** The tray's choice goes to the page; Call Persona and Start Meeting bring the window forward too. */
function liveAction(action: DesktopLiveAction): void {
  const key = multiHub.liveActionTarget(action);
  const target = key === undefined ? undefined : hubViews.get(key);
  if (!target?.usable()) return;
  const window = target.window;
  if (startsLive(action)) {
    // An open native menu can outlive the offer or the user's choice.
    if (!liveLabels || !liveMenu(live.get(), liveLabels, entries).some(item => item.action === action)) return;
    window.show();
    window.focus();
  }
  window.webContents.send("desktop:live-action", action);
}

/** Whether the app may quit now: always, unless a call or a recording is live, when the person is asked first and Quit
 *  is remembered (so the quit that follows does not ask again). */
function mayQuit(): boolean {
  if (quitConfirmed || !live.busy()) return true;
  const now = live.get();
  const words = quitWords ?? { call: "A call is on. Quit Persona anyway?", recording: "A meeting is being recorded. Quit Persona anyway?", detail: "Quitting ends it.", quit: "Quit", cancel: "Cancel" };
  const choice = dialog.showMessageBoxSync({ type: "warning", message: now.call ? words.call : words.recording, detail: words.detail, buttons: [words.quit, words.cancel], defaultId: 1, cancelId: 1 });
  quitConfirmed = choice === 0;
  return quitConfirmed;
}

// First of the before-quit listeners: while a call or a recording is live, Quit asks first (Cmd+Q, the tray, the Dock;
// Restart to update asks before it closes anything: updater.ts). Kept on: the others see defaultPrevented and leave
// everything as it was.
app.prependListener("before-quit", event => {
  if (mayQuit()) return;
  event.preventDefault();
  quitting = false;
});
function windowBackground(surface: "hub" | "setup" = "hub"): string {
  if (surface === "setup") {
    // Match --page in setup.css until the local renderer paints.
    return nativeTheme.shouldUseDarkColors ? "#0b0b0c" : "#f1f1f4";
  }
  // Match the Web shell canvas and its prepaint background.
  return nativeTheme.shouldUseDarkColors ? "#0b0b0c" : "#f1f1f4";
}
function applySurfaceStyle(window: BrowserWindow, style: DesktopSurfaceStyle): void {
  if (process.platform !== "darwin") return;
  applyMacSurfaceStyle(window, style, nativeTheme.shouldUseDarkColors, windowBackground());
}
// Each hub window's routes wait until its page listens (page-routes.ts, #10282): no route is sent around them.
const pageRoutes = new WeakMap<BrowserWindow, PageRoutes>();
function openRoute(window: BrowserWindow | undefined, route: string): void {
  if (window && !window.isDestroyed()) pageRoutes.get(window)?.open(route);
}
function activePinFor(address: HubAddress | undefined): HubPin | undefined {
  if (!address) return undefined;
  const fp = hubPins[address.url.origin];
  if (!fp || !isValidPin(fp)) return undefined;
  return { origin: address.url.origin, fp };
}
const windowPins = new WeakMap<BrowserWindow, string | undefined>();
const windowHtmlSandboxes = new WeakMap<BrowserWindow, HtmlSandboxController>();
function sessionPinKey(pin: HubPin | undefined): string | undefined {
  return pin ? `${pin.origin}#${pin.fp}` : undefined;
}
async function applySessionPin(window: BrowserWindow, owner: HubAddress): Promise<void> {
  if (window.isDestroyed()) return;
  const pin = activePinFor(owner);
  const ses = window.webContents.session;
  const sandbox = windowHtmlSandboxes.get(window);
  if (sandbox) {
    sandbox.applySessionPin(pin);
  } else {
    ses.webRequest.onBeforeRequest(
      pin
        ? (details, callback) => {
            callback({ cancel: !allowPinnedSessionRequest(details.url, pin) });
          }
        : null,
    );
  }
  ses.setCertificateVerifyProc((request, callback) => {
    callback(verifyPinnedCertificate({
      hostname: request.hostname,
      certificateData: request.certificate.data,
      verificationResult: request.verificationResult,
    }, pin));
  });
  windowPins.set(window, sessionPinKey(pin));
  await ses.closeAllConnections();
}

function drawAppMenu(): void {
  const applicationMenu = appMenuTemplate(process.platform, app.name, desktopStrings, entries, { locateInSidebar });
  if (applicationMenu) Menu.setApplicationMenu(Menu.buildFromTemplate(applicationMenu));
}

function locateInSidebar() {
  if (!entries.enabled("locateInSidebar") || !mainWindow || mainWindow.isDestroyed()) return;
  if (!mainWindow.isVisible()) mainWindow.show();
  mainWindow.focus();
  mainWindow.webContents.send("desktop:locate-in-sidebar");
}

// The island at the MacBook notch (#7669): off until the person turns it on; a clicked row opens as a notification does.
// Its calls and meetings (#21418): Answer and Decline go to the window's ringer as the notification's buttons do, a
// live row's words bring the window forward, and the rest go to the page as the tray's choices do.
const island = new NotchIsland(route => {
  const target = multiHub.resolveIslandRoute(route);
  const kept = target && hubViews.get(target.hubKey);
  if (kept) void focusHub(kept, target.route);
}, (action, targetKind) => {
  if (action === "answer" || action === "decline") {
    const target = targetKind ? multiHub.resolveRingTarget(targetKind) : undefined;
    if (target) hubViews.get(target.hubKey)?.ringer.act(target.ringId, action);
    return;
  }
  if (action === "open") {
    const key = multiHub.liveActionTarget(action, targetKind);
    const kept = key === undefined ? undefined : hubViews.get(key);
    if (kept) void focusHub(kept);
    return;
  }
  liveAction(action);
});

function allowLoopbackVia(): boolean {
  return !app.isPackaged;
}

function configuredHubAddress(): HubAddress | undefined {
  if (hubRoute) {
    try { return parseHubAddress(hubRoute.primary); } catch { /* fall back to active hub */ }
  }
  return hub;
}

function stopRouteController(): void {
  activeRouteController.stop();
}

/** Main-process hint for online and interface changes. It stays in memory and never authorizes a route. */
function routeNetwork(): string {
  const interfaces = Object.entries(networkInterfaces()).flatMap(([name, addresses]) =>
    (addresses ?? []).filter(address => !address.internal).map(address => JSON.stringify([name, address.cidr ?? address.address])),
  );
  return JSON.stringify([net.isOnline(), ...interfaces.sort()]);
}

function preferencesFor(route: SavedHubRoute): HubRoutePreferences {
  let preferences = routePreferences.get(route);
  if (!preferences) {
    preferences = new HubRoutePreferences();
    routePreferences.set(route, preferences);
  }
  return preferences;
}

async function pickSavedRoute(route: SavedHubRoute, signal?: AbortSignal): Promise<HubAddress | undefined> {
  const candidates = routeCandidates(route, hubPins, { allowLoopbackHTTP: allowLoopbackVia() });
  if (candidates.length === 1) return candidates[0]?.hub;
  const preferences = preferencesFor(route);
  const network = routeNetwork();
  const options = { preferences, network: routeNetwork, ...(signal ? { signal } : {}) };
  const picked = await pickRoute(candidates, options);
  if (signal?.aborted || routeNetwork() === network) return picked?.hub;
  return (await pickRoute(candidates, options))?.hub;
}

/** Read the group identity a switch target reports, to resolve an ambiguous relay address to its saved route. */
async function probeHubId(address: HubAddress): Promise<string | undefined> {
  const result = await inspectCandidate({ hub: address, center: false, address: 0, allowCenter: true });
  if (result.outcome !== "answers") return undefined;
  return result.identity?.centerHubId ?? result.identity?.hubId;
}

async function openSwitchedHub(target: HubConnection, initialURL?: string, options?: DesktopSwitchHubOptions): Promise<void> {
  if (quitting) throw new Error("The desktop app is closing.");
  pendingHubHandoff = extractHubsHandoff(initialURL);
  pendingManagerId = options?.managerId;
  pendingHubView = await hubViews.prepare(target.route?.primary ?? target.hub.url.href, async () => {
    const window = await createHubView(target.hub, target.route, initialURL, true);
    const kept = window && keptWindows.get(window);
    if (!kept || window?.isDestroyed() || quitting) throw new Error("The hub could not open.");
    return kept;
  });
}

const hubSwitcher = new HubSwitcher({
  current: () => hub ? { hub, route: hubRoute } : undefined,
  available: () => !quitting && (!setupWindow || setupWindow.isDestroyed()),
  confirm: () => true,
  active: value => {
    switchingHub = value;
    if (value) stopRouteController();
    else {
      const rollback = deferredSetupRollback;
      deferredSetupRollback = undefined;
      if (rollback && !quitting && isCurrentSetupAttempt(rollback.attemptId, rollback.generation, rollback.hubHref)) {
        rollback.run();
      }
      if (pendingPersistedReconcile) {
        pendingPersistedReconcile = false;
        reconcileToPersistedHub();
      }
      syncRouteController();
      mainWindowRecovery.onRecoveryUnblocked();
    }
  },
  resolve: async target => {
    const cached = retainedHub(target.url.href);
    if (cached?.usable()) return { hub: cached.owner, route: cached.route };
    let lookup = lookupSavedHubRoute(target.url.href);
    if (lookup.kind === "ambiguous") {
      const hubId = await probeHubId(target);
      if (hubId) {
        const matched = retainedHub(target.url.href, hubId);
        if (matched?.usable()) return { hub: matched.owner, route: matched.route };
        lookup = lookupSavedHubRoute(target.url.href, hubId);
      }
    }
    const targetRoute = lookup.kind === "unique" ? lookup.match : undefined;
    const next = targetRoute ? await pickSavedRoute(targetRoute) ?? target : target;
    return { hub: next, route: targetRoute };
  },
  open: openSwitchedHub,
  persist: async (target, previous) => {
    const nextRoutes = { ...hubRoutes };
    if (previous.route) nextRoutes[previous.route.primary] = previous.route;
    if (target.route) nextRoutes[target.route.primary] = target.route;
    await store().update({ hub: target.route?.primary ?? target.hub.url.href, hubRoute: target.route, hubRoutes: nextRoutes });
    hubRoutes = nextRoutes;
    recordPersistedHub(target.hub, target.route, hubPins, false);
  },
  commit: () => {
    const pending = pendingHubView;
    if (!pending) throw new Error("Missing Hub candidate");
    if (!pending.view.usable()) throw new Error("Hub view crashed before commit");
    const handoff = pendingHubHandoff;
    mainWindowRecovery.resetForHubChange();
    disposeFallbackView(false);
    hubViews.commit(pending.view);
    pendingHubView = undefined;
    pendingHubHandoff = undefined;
    hub = pending.view.owner;
    hubRoute = pending.view.route;
    mainWindow = pending.view.window;
    lastMainHubURL = sanitizeRecoveryURL(mainWindow.webContents.getURL(), pending.view.owner.url.href, url => inHub(pending.view.owner, url));
    clearSetupAttemptState();
    hubWindow.replace();
    pending.view.pendingManagerId = pendingManagerId;
    pendingManagerId = undefined;
    deliverManagerSelection(pending.view);
    replacedInSetup = false;
    rememberHub(pending.view.key);
    if (handoff?.length) syncKnownHubs(handoff);
    else syncHubShell();
    if (!pending.fresh && handoff?.length && !pending.view.window.isDestroyed() && inHub(pending.view.owner, pending.view.window.webContents.getURL())) {
      pending.view.window.webContents.send("desktop:hubs-handoff", handoff);
    }
    mainWindow.show();
    layoutHubViews();
    mainWindow.webContents.focus();
  },
  rollback: () => {
    if (pendingHubView) hubViews.discard(pendingHubView);
    pendingHubView = undefined;
    pendingHubHandoff = undefined;
    pendingManagerId = undefined;
  },
  recovery: async () => {
    // openSwitchedHub restored the prior owner before its load failed. Keep its saved state for Retry.
    stopRouteController();
    mainWindowRecovery.resetForHubChange();
    disposeFallbackView(false);
    const failed = mainWindow;
    mainWindow = undefined;
    if (lastPersistedHub) {
      lastPersistedHub = { ...lastPersistedHub, connectionFailed: true };
    }
    clearSetupAttemptState();
    hubWindow.replace();
    pendingInitialURL = undefined;
    if (failed && !failed.isDestroyed()) failed.destroy();
    connectionFailed = true;
    if (!quitting) await showSetup();
  },
  error: kind => desktopStrings[`switch_hub_${kind}`]!,
  report: detail => { if (!quitting) dialog.showMessageBoxSync({ type: "error", message: desktopStrings.switch_hub_failed!, detail }); },
});

function switchHub(rawUrl: string, options?: DesktopSwitchHubOptions) {
  return hubSwitcher.switchHub(rawUrl, options);
}

async function rerouteTo(target: HubAddress, signal: AbortSignal, reason: "latency" | "failure"): Promise<boolean> {
  return activeRouteController.withReroute(async () => {
    const route = hubRoute;
    const previousHub = hub;
    if (signal.aborted || quitting || switchingHub || !route || !previousHub || previousHub.url.href === target.url.href) return false;
    if (!mainWindow || mainWindow.isDestroyed()) return false;
    if (setupWindow && !setupWindow.isDestroyed()) return false;
    const network = routeNetwork();
    if (reason === "latency") {
      const owner = mainWindow;
      if (owner !== hubViews.active?.window) return false;
      if (!await confirmRouteSession(target, signal, applySessionPin, {
        hasLiveSession: session => sessionOwners.has(session),
        trackProbe: contents => {
          probeContents.add(contents);
          return () => { probeContents.delete(contents); };
        },
      }).catch(() => false)) return false;
      if (signal.aborted || quitting || hubRoute !== route || mainWindow !== owner || hubViews.active?.window !== owner || owner.isDestroyed() ||
          !owner.isVisible() || screenLocked || Boolean(hubViews.active && multiHub.hubBusy(hubViews.active.key)) || (setupWindow && !setupWindow.isDestroyed()) ||
          routeNetwork() !== network) return false;
    }
    const replacement = replaceMainWindow(target, window => window.destroy());
    const generation = hubWindow.generation;
    const ownsTarget = () => !switchingHub && hubRoute === route && hubWindow.generation === generation && hub?.url.href === target.url.href;
    try {
      await replacement;
      if (!ownsTarget() || quitting) return false;
      if (!signal.aborted && (!setupWindow || setupWindow.isDestroyed())) {
        const loaded = await showMain();
        if (loaded && !loaded.isDestroyed() && ownsTarget() && !signal.aborted && routeNetwork() === network) return true;
      }
    } catch {
      // Restore the previous route if the automatic handoff could not load.
    }
    if (!quitting && ownsTarget()) {
      try {
        const restore = replaceMainWindow(previousHub, window => window.destroy());
        const restoredGeneration = hubWindow.generation;
        await restore;
        if (quitting || hubRoute !== route || hubWindow.generation !== restoredGeneration) return false;
        hub = previousHub;
        await showMain();
      } catch { /* The regular connection recovery flow can retry the previous route. */ }
    }
    return false;
  }, () => Boolean(mainWindow && !mainWindow.isDestroyed() && hubRoute && activeRouteController.currentRoute === hubRoute && activeRouteController.currentWindow === mainWindow));
}

function syncRouteController(): void {
  activeRouteController.sync({
    enabled: !quitting && !switchingHub && Boolean(mainWindow && !mainWindow.isDestroyed()),
    route: hubRoute,
    window: mainWindow,
    activeHref: hub?.url.href,
    create: () => {
      if (!hub || !hubRoute) return undefined;
      const candidates = routeCandidates(hubRoute, hubPins, { allowLoopbackHTTP: allowLoopbackVia() });
      if (candidates.length <= 1) return undefined;
      return new HubRouteController({
        route: hubRoute,
        active: hub,
        pins: hubPins,
        allowLoopbackHTTP: allowLoopbackVia(),
        preferences: preferencesFor(hubRoute),
        network: routeNetwork,
        canRecheck: () => !quitting && !screenLocked && !(hubViews.active && multiHub.hubBusy(hubViews.active.key)) && (!setupWindow || setupWindow.isDestroyed()) &&
          Boolean(mainWindow && !mainWindow.isDestroyed() && mainWindow.isVisible()),
        onReroute: (target, signal, reason) => rerouteTo(target.hub, signal, reason),
      });
    },
  });
}

function attachFailoverWatch(window: BrowserWindow, owner: HubAddress): void {
  window.webContents.on("did-fail-load", (_event, _code, errorDescription, validatedURL, isMainFrame) => {
    if (!isMainFrame || window !== mainWindow || window.isDestroyed()) return;
    if (inHub(owner, validatedURL) && isConnectivityFailureError(errorDescription)) {
      void activeRouteController.current?.handleActiveFailure();
    }
  });
  window.webContents.session.webRequest.onErrorOccurred(details => {
    if (window !== mainWindow || window.isDestroyed()) return;
    if (inHub(owner, details.url) && isConnectivityFailureError(details.error)) {
      void activeRouteController.current?.handleActiveFailure();
    }
  });
  window.on("show", () => {
    if (window === mainWindow && !window.isDestroyed()) {
      void activeRouteController.current?.refreshNetwork();
    }
  });
}

function navigateFromDeepLink(raw: string): void {
  const link = parseDeepLink(raw);
  if (!link) return;
  if (!hub || !mainWindow || mainWindow.isDestroyed()) { pendingDeepLink = raw; void showSetup(); return; }
  if (!isMainViewHealthy(mainWindow)) {
    pendingDeepLink = raw;
    mainWindowRecovery.onUserActivate();
    return;
  }
  if (link.kind === "open" && link.route) openRoute(mainWindow, link.route);
  if (link.kind === "pair-app") {
    const pairing = appPairingURL(hub, raw, {
      ...(hubRoute?.hubId ? { hubId: hubRoute.hubId } : {}),
      allowLoopbackHTTP: allowLoopbackVia(),
    });
    if (pairing) {
      void mainWindow?.loadURL(pairing);
    }
  }
  if (link.kind === "pair-link") {
    // Link pairing belongs to the separate local app, not to the hub-loaded page. No automatic pairing here.
    void showSetup();
  }
  mainWindow?.show();
}

const previewContents = new WeakSet<WebContents>();
const probeContents = new WeakSet<WebContents>();

/** The Assistant view can delegate new-window links to its two auxiliary windows. */
function secureHubWindow(window: BrowserWindow, openAdmin?: (url: string) => void, owner: HubAddress | undefined = hub, openPreview?: (url: string) => void): void {
  const contents = window.webContents;
  const targets = { admin: openAdmin, browser: (url: string) => { void shell.openExternal(url); } };
  contents.setWindowOpenHandler(details => {
    if (isSandboxedWindowOpen(details)) return { action: "deny" };
    const { url } = details;
    openNewWindowLink(owner, url, { ...targets, preview: openPreview, here: page => { void window.loadURL(page); } });
    return { action: "deny" };
  });
  secureHubNavigation(contents, owner, targets);
  contents.session.setPermissionRequestHandler((sender, permission, callback, details) => {
    if (probeContents.has(sender)) { callback(false); return; }
    callback(!previewContents.has(sender) && allowHubPermission(owner, permission, details.isMainFrame, details.requestingUrl));
  });
  contents.session.setPermissionCheckHandler((sender, permission, _origin, details) => {
    if (sender && probeContents.has(sender)) return false;
    return !(sender && previewContents.has(sender)) && allowHubPermission(owner, permission, details.isMainFrame, details.requestingUrl);
  });
  // Sharing the screen (display-capture.ts, #21411): the hub's own top document, inside a click, gets the primary
  // screen (with the system's sound on Windows); macOS 15+ asks with the system's picker instead.
  contents.session.setDisplayMediaRequestHandler((request, callback) => {
    if (!mainWindow || request.frame !== mainWindow.webContents.mainFrame) { callback({}); return; }
    const top = request.frame !== null && request.frame.parent === null;
    if (!grantDisplay({ topFrame: top, origin: request.securityOrigin, userGesture: request.userGesture }, owner)) {
      callback({});
      return;
    }
    desktopCapturer.getSources({ types: ["screen"] }).then(sources => {
      const source = pickScreen(sources, String(screen.getPrimaryDisplay().id));
      if (!source) callback({});
      else callback(screenSound(process.platform) && request.audioRequested ? { video: source, audio: "loopback" } : { video: source });
    }, () => callback({}));
  }, { useSystemPicker: true });
}

/** Hub Admin's window (#16992): the Assistant window's hub session (its sign-in cookies, TLS pin and permission
 *  handlers) and the same link rules, but no preload, since the admin page uses no desktop capability, and the
 *  system's standard title bar, so no inset under the window controls is needed. */
function createAdminWindow(owner: HubAddress | undefined): BrowserWindow {
  const admin = new BrowserWindow({
    width: 1180,
    height: 800,
    minWidth: 760,
    minHeight: 560,
    show: false,
    title: "Persona",
    autoHideMenuBar: true,
    backgroundColor: windowBackground(),
    webPreferences: {
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      webSecurity: true,
      allowRunningInsecureContent: false,
      devTools: !app.isPackaged,
      nodeIntegrationInWorker: false,
      nodeIntegrationInSubFrames: false,
      webviewTag: false,
      spellcheck: true,
      ...(owner ? { partition: hubPartition(owner) } : {}),
    },
  });
  windowZoom.attach(admin.webContents);
  secureHubWindow(admin, undefined, owner);
  installLinkMenu(admin, () => owner, desktopStrings, { Menu, clipboard });
  admin.once("ready-to-show", () => {
    if (!quitting && !admin.isDestroyed()) admin.show();
  });
  return admin;
}

function secureHubNavigation(contents: WebContents, owner: HubAddress | undefined, targets: HubLinkTargets): void {
  contents.on("will-navigate", (event, url) => {
    if (!keepNavigation(owner, url, targets)) event.preventDefault();
  });
  contents.on("will-redirect", (event, url) => {
    if (!keepNavigation(owner, url, targets)) event.preventDefault();
  });
  contents.on("will-attach-webview", event => event.preventDefault());
}

/** Preview shares the initiating view's cookies and TLS pin, but has no Desktop bridge or popup targets. */
function createImagePreviewWindow(owner: HubAddress, session: Session): BrowserWindow {
  const preview = new BrowserWindow({
    ...DEFAULT_WINDOW,
    show: false,
    title: "Persona",
    autoHideMenuBar: true,
    backgroundColor: windowBackground(),
    webPreferences: {
      session,
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      webSecurity: true,
      allowRunningInsecureContent: false,
      devTools: !app.isPackaged,
      nodeIntegrationInWorker: false,
      nodeIntegrationInSubFrames: false,
      webviewTag: false,
    },
  });
  const contents = preview.webContents;
  previewContents.add(contents);
  secureHubNavigation(contents, owner, { browser: () => {} });
  contents.setWindowOpenHandler(() => ({ action: "deny" }));
  contents.on("render-process-gone", () => { if (!preview.isDestroyed()) preview.destroy(); });
  return preview;
}

// A different hub needs a new window and its own persistent session, not navigation of the old window.
async function replaceMainWindow(next: HubAddress, close: (window: BrowserWindow) => void): Promise<void> {
  const previous = mainWindow;
  if (!previous || previous.isDestroyed()) { clearSetupAttemptState(); hubWindow.replace(); return; }
  // Sub-path containment is not equality: /old/ is inside a new / hub, but still needs its own origin-isolated session.
  if (inHub(next, previous.webContents.getURL()) && (() => { try { return parseHubAddress(previous.webContents.getURL()).url.href === next.url.href; } catch { return false; } })()) return;
  // Setting hub first lets closeToTray destroy this window without putting the old hub back on screen.
  hub = next;
  lastMainHubURL = undefined;
  mainWindowRecovery.resetForHubChange();
  disposeFallbackView(false);
  clearSetupAttemptState();
  hubWindow.replace();
  const closed = new Promise<void>(done => previous.once("closed", done));
  close(previous);
  await closed;
  if (mainWindow === previous) mainWindow = undefined;
}

async function showMain(): Promise<BrowserWindow | undefined> {
  if (quitting) return undefined;
  return hubWindow.show(async (): Promise<BrowserWindow | undefined> => {
  const generation = hubWindow.generation;
  const owner = hub;
  if (!owner) {
    pendingInitialURL = undefined;
    if (!setupWindow || setupWindow.isDestroyed()) await showSetup();
    return undefined;
  }
  if (mainWindow && !mainWindow.isDestroyed()) {
    if (!isMainViewHealthy(mainWindow)) {
      mainWindowRecovery.resetForHubChange();
      disposeFallbackView(false);
      const stale = mainWindow;
      mainWindow = undefined;
      stale.destroy();
    } else {
      disposeFallbackView(true);
      connectionFailed = false;
      const initial = pendingInitialURL && pendingInitialURL.origin === owner.url.origin && inHub(owner, pendingInitialURL.href)
        ? pendingInitialURL.href
        : undefined;
      pendingInitialURL = undefined;
      if (initial || windowPins.get(mainWindow) !== sessionPinKey(activePinFor(owner))) {
        await applySessionPin(mainWindow, owner);
        if (quitting || owner !== hub || generation !== hubWindow.generation || mainWindow.isDestroyed()) return undefined;
      }
      if (initial) await mainWindow.loadURL(initial);
      if (quitting || owner !== hub || generation !== hubWindow.generation || mainWindow.isDestroyed()) return undefined;
      mainWindow.show();
      syncRouteController();
      return mainWindow;
    }
  }
  disposeFallbackView(false);
  return createHubView(owner, hubRoute);
  });
}

interface SetupRollbackTarget {
  readonly hub: HubAddress | undefined;
  readonly route: SavedHubRoute | undefined;
  readonly pins: Record<string, string>;
  readonly connectionFailed: boolean;
}

interface DeferredSetupRollback {
  readonly attemptId: number;
  readonly generation: number;
  readonly hubHref: string;
  readonly run: () => void;
}

let restoringHubGeneration: number | undefined;
let nextSetupAttemptId = 0;
let latestSetupAttempt: { readonly id: number; readonly generation: number; readonly hubHref: string } | undefined;
let lastPersistedHub: SetupRollbackTarget | undefined;
let pendingPersistedReconcile = false;
let deferredSetupRollback: DeferredSetupRollback | undefined;

function isCurrentSetupAttempt(attemptId: number, generation: number, hubHref: string): boolean {
  return (
    generation === hubWindow.generation &&
    hub?.url.href === hubHref &&
    latestSetupAttempt?.id === attemptId &&
    latestSetupAttempt.generation === generation &&
    latestSetupAttempt.hubHref === hubHref
  );
}

function clearSetupAttemptState(): void {
  latestSetupAttempt = undefined;
  deferredSetupRollback = undefined;
  pendingPersistedReconcile = false;
}

function beginSetupAttempt(
  attemptId: number,
  generation: number,
  hubHref: string,
): void {
  latestSetupAttempt = { id: attemptId, generation, hubHref };
  pendingPersistedReconcile = false;
  if (
    deferredSetupRollback &&
    (deferredSetupRollback.generation !== generation || deferredSetupRollback.attemptId < attemptId)
  ) {
    deferredSetupRollback = undefined;
  }
}

function recordPersistedHub(
  savedHub: HubAddress | undefined,
  savedRoute: SavedHubRoute | undefined,
  savedPins: Record<string, string>,
  failed = false,
): void {
  lastPersistedHub = {
    hub: savedHub,
    route: savedRoute,
    pins: { ...savedPins },
    connectionFailed: failed,
  };
}

function resolveSetupRollbackTarget(): SetupRollbackTarget | undefined {
  return lastPersistedHub;
}

function reconcileToPersistedHub(): void {
  if (quitting || switchingHub || latestSetupAttempt) return;
  const target = lastPersistedHub;
  if (!target) return;
  const sameHub = hub?.url.href === target.hub?.url.href;
  const liveOrRestoring = Boolean(
    (mainWindow && !mainWindow.isDestroyed()) ||
    (hubWindow.pending && restoringHubGeneration === hubWindow.generation),
  );
  if (sameHub && (!target.hub || target.connectionFailed || liveOrRestoring)) return;
  hub = target.hub;
  hubRoute = target.route;
  hubPins = { ...target.pins };
  pendingInitialURL = undefined;
  connectionFailed = target.connectionFailed;
  stopRouteController();
  lastMainHubURL = undefined;
  mainWindowRecovery.resetForHubChange();
  disposeFallbackView(false);
  const restoreGeneration = hubWindow.replace();
  const staleWindow = mainWindow;
  mainWindow = undefined;
  if (staleWindow && !staleWindow.isDestroyed()) staleWindow.destroy();
  if (canRestorePreviousHub(target.hub, target.connectionFailed)) {
    void restorePreviousHub(target.hub, restoreGeneration);
  } else if (!quitting && !switchingHub && (!setupWindow || setupWindow.isDestroyed())) {
    quitting = true;
    app.quit();
  }
}

function recordSetupSaveSettled(
  attemptId: number,
  generation: number,
  savedHub: HubAddress,
  savedRoute: SavedHubRoute | undefined,
  savedPins: Record<string, string>,
): void {
  if (quitting) return;
  const hubHref = savedHub.url.href;
  recordPersistedHub(savedHub, savedRoute, savedPins, false);
  if (generation === hubWindow.generation && hub?.url.href === hubHref) {
    if (
      deferredSetupRollback &&
      deferredSetupRollback.generation === generation &&
      (deferredSetupRollback.attemptId <= attemptId || deferredSetupRollback.hubHref === hubHref)
    ) {
      deferredSetupRollback = undefined;
    }
    return;
  }
  if (switchingHub) {
    pendingPersistedReconcile = true;
    return;
  }
  if (!latestSetupAttempt) {
    reconcileToPersistedHub();
  }
}

function canRestorePreviousHub(previousHub: HubAddress | undefined, previousConnectionFailed: boolean): previousHub is HubAddress {
  return Boolean(
    previousHub &&
    !previousConnectionFailed &&
    !quitting &&
    !switchingHub &&
    (!mainWindow || mainWindow.isDestroyed()),
  );
}

function restorePreviousHub(expectedHub: HubAddress, expectedGeneration: number): Promise<BrowserWindow | undefined> {
  restoringHubGeneration = expectedGeneration;
  return showMain().then(
    restored => {
      if (restoringHubGeneration === expectedGeneration) restoringHubGeneration = undefined;
      if (restored && !restored.isDestroyed()) {
        if (lastPersistedHub?.hub?.url.href === expectedHub.url.href && lastPersistedHub.connectionFailed) {
          lastPersistedHub = { ...lastPersistedHub, connectionFailed: false };
        }
        if (setupWindow && !setupWindow.isDestroyed() && !setupWindow.isMinimized()) setupWindow.focus();
        return restored;
      }
      if (
        !quitting &&
        !switchingHub &&
        hub === expectedHub &&
        hubWindow.generation === expectedGeneration &&
        (!mainWindow || mainWindow.isDestroyed()) &&
        (!setupWindow || setupWindow.isDestroyed())
      ) {
        quitting = true;
        app.quit();
      }
      return restored;
    },
    () => {
      if (restoringHubGeneration === expectedGeneration) restoringHubGeneration = undefined;
      if (hub === expectedHub && hubWindow.generation === expectedGeneration && lastPersistedHub?.hub?.url.href === expectedHub.url.href) {
        lastPersistedHub = { ...lastPersistedHub, connectionFailed: true };
      }
      if (
        !quitting &&
        !switchingHub &&
        hub === expectedHub &&
        hubWindow.generation === expectedGeneration &&
        (!mainWindow || mainWindow.isDestroyed()) &&
        (!setupWindow || setupWindow.isDestroyed())
      ) {
        quitting = true;
        app.quit();
      }
      return undefined;
    },
  );
}

async function prewarmRecentHubs(): Promise<void> {
  if (prewarmStarted || process.env.PERSONA_HUB_URL || quitting || switchingHub || !hubViews.active) return;
  prewarmStarted = true;
  try {
    // Insert oldest first. retainBackground keeps the foreground as the newest entry.
    for (const key of [...recentHubs].reverse()) {
      if (quitting || switchingHub || hubViews.views.length >= hubViews.limit) break;
      const primary = parseHubAddress(key);
      const routeLookup = lookupSavedHubRoute(primary.url.href);
      if (routeLookup.kind === "ambiguous") continue;
      const route = routeLookup.kind === "unique" ? routeLookup.match : undefined;
      const retained = (address: string) => retainedHub(address) ?? (route?.hubId ? retainedHub(address, route.hubId) : undefined);
      if (retained(primary.url.href) || !recentHubs.includes(key)) continue;
      const signal = AbortSignal.timeout(10_000);
      try {
        const owner = route ? await pickSavedRoute(route, signal) ?? primary : primary;
        if (signal.aborted || quitting || switchingHub || retained(owner.url.href) || (route && retainedHub(route.primary)) || !recentHubs.includes(key)) continue;
        const candidate = await createHubView(owner, route, undefined, true, signal);
        const kept = candidate && keptWindows.get(candidate);
        if (!kept) continue;
        if (quitting || switchingHub || !recentHubs.includes(key) || !hubViews.retainBackground(kept)) {
          kept.dispose();
          continue;
        }
        kept.claimShellState();
      } catch {
        // A background Hub can be offline. Its normal switch remains available.
      }
    }
  } finally {
    prewarmStarted = false;
  }
}

const keptWindows = new WeakMap<BrowserWindow, KeptHub>();
async function createHubView(owner: HubAddress, route: SavedHubRoute | undefined, initialURL?: string, provisional = false, signal?: AbortSignal): Promise<BrowserWindow | undefined> {
  const generation = hubWindow.generation;
  const saved = await store().read<{ window?: unknown; surfaceStyle?: unknown; themeSource?: unknown }>();
  const state = restoreWindow(saved?.window, screen.getAllDisplays().map(d => d.workArea));
  if (signal?.aborted || quitting || (!provisional && (owner !== hub || generation !== hubWindow.generation))) return undefined;
  const savedTheme = parseDesktopThemeSource(saved?.themeSource);
  if (savedTheme && nativeTheme.themeSource !== savedTheme) nativeTheme.themeSource = savedTheme;
  const initialStyle: DesktopSurfaceStyle = hubViews.active ? sharedSurfaceStyle : saved?.surfaceStyle === "liquid-glass" ? "liquid-glass" : "default";
  sharedSurfaceStyle = initialStyle;
  const initialVibrancy = liquidGlassVibrancy(nativeTheme.shouldUseDarkColors);
  const initialBackground = initialStyle === "liquid-glass" ? "#00000000" : windowBackground();
  const host = hostWindow && !hostWindow.isDestroyed() ? hostWindow : new BaseWindow({
    ...DEFAULT_WINDOW,
    ...state,
    show: false,
    title: "Persona",
    autoHideMenuBar: true,
    backgroundColor: initialBackground,
    ...(process.platform === "darwin" ? {
      titleBarStyle: "hiddenInset" as const,
      trafficLightPosition: { x: 14, y: 19 },
      ...(initialStyle === "liquid-glass" ? { vibrancy: initialVibrancy } : {}),
      visualEffectState: "active" as const,
    } : {}),
  });
  const view = new WebContentsView({
    webPreferences: {
      preload: join(import.meta.dirname, "preload.cjs"),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      webSecurity: true,
      allowRunningInsecureContent: false,
      devTools: !app.isPackaged,
      nodeIntegrationInWorker: false,
      nodeIntegrationInSubFrames: false,
      webviewTag: false,
      spellcheck: true,
      ...(owner ? { partition: hubPartition(owner) } : {}),
    },
  });
  view.setBackgroundColor(initialBackground);
  view.setVisible(false);
  const current = hubViewWindow(host, view);
  // Attaching even a hidden view can give its WebContents keyboard focus when Chromium loads it.
  // Startup prewarm only needs the renderer and its session until this Hub becomes foreground.
  let attached = !signal;
  if (attached) host.contentView.addChildView(view);
  if (hostWindow !== host) {
    hostWindow = host;
    for (const event of ["show", "resize", "move", "maximize", "unmaximize", "close"] as const) {
      (host as import("node:events").EventEmitter).on(event, (...args: unknown[]) => {
        hubViews.active?.window.emit(event, ...args);
        if (event === "show" || event === "resize" || event === "maximize" || event === "unmaximize") layoutHubViews();
        if (event === "show") mainWindowRecovery.onWindowShown();
      });
    }
    for (const event of ["enter-full-screen", "leave-full-screen"] as const) {
      (host as import("node:events").EventEmitter).on(event, () => { layoutHubViews(); for (const kept of hubViews.views) kept.window.emit(event); });
    }
    closeToTray(host, () => quitting, () => Boolean(hubViews.active));
    host.once("closed", () => { disposeFallbackView(false); hubViews.dispose(); hostWindow = undefined; });
  }
  if (!provisional) mainWindow = current;
  windowZoom.attach(current.webContents);
  const closeRequest = closeShortcut.attach({
    webContents: current.webContents,
    canAskRenderer: () => {
      if (
        quitting ||
        switchingHub ||
        mainWindowRecovery.isFallbackActive ||
        current !== mainWindow ||
        !hostWindow ||
        hostWindow.isDestroyed() ||
        !hostWindow.isVisible() ||
        current.isDestroyed() ||
        current.webContents.isDestroyed()
      ) return false;
      try {
        const frame = current.webContents.mainFrame;
        return Boolean(frame && !frame.detached && inHub(owner, frame.url));
      } catch {
        return false;
      }
    },
    closeWindow: () => {
      if (hostWindow && !hostWindow.isDestroyed()) hostWindow.close();
    },
  });
  let surfaceStyle: DesktopSurfaceStyle = initialStyle;
  if (process.platform === "darwin") {
    seedMacSurfaceState(current, {
      vibrancy: initialStyle === "liquid-glass" ? initialVibrancy : null,
      background: initialBackground,
    });
  }
  const readWindowChrome = (): DesktopWindowChrome => ({
    unifiedTitlebar: process.platform === "darwin",
    fullScreen: !current.isDestroyed() && current.isFullScreen(),
    focused: !current.isDestroyed() && current.isFocused(),
  });
  const publishChrome = () => {
    if (!current.isDestroyed()) current.webContents.send("desktop:window-chrome-changed", readWindowChrome());
  };
  current.on("enter-full-screen", publishChrome);
  current.on("leave-full-screen", publishChrome);
  const onThemeUpdated = () => {
    if (current.isDestroyed()) return;
    surfaceStyle = sharedSurfaceStyle;
    if (process.platform === "darwin") applySurfaceStyle(current, surfaceStyle);
    else current.setBackgroundColor(windowBackground());
  };
  nativeTheme.on("updated", onThemeUpdated);
  const routes = new PageRoutes(route => {
    if (!current.isDestroyed()) current.webContents.send("desktop:notification-open", route);
  });
  pageRoutes.set(current, routes);
  const hubSession = current.webContents.session;
  const sessionOwner = sessionOwners.claim(hubSession);
  if (!app.isPackaged && process.env.PERSONA_DESKTOP_DEBUG === "1") {
    const log = (value: unknown) => {
      const line = `${typeof value === "string" ? value : JSON.stringify(value)}\n`;
      void import("node:fs/promises").then(({ appendFile }) => appendFile(process.env.PERSONA_DESKTOP_DEBUG_LOG ?? "/tmp/persona-desktop-debug.log", line, "utf8"));
    };
    current.webContents.openDevTools({ mode: "detach" });
    current.webContents.on("console-message", event => log(event.message));
    current.webContents.on("preload-error", (_event, _path, error) => log(error));
    current.webContents.on("render-process-gone", (_event, details) => log(details));
    current.webContents.on("did-finish-load", () => {
      void current.webContents.executeJavaScript("({title: document.title, text: document.body.innerText.slice(0, 500), html: document.body.innerHTML.slice(0, 500)})").then(value => log(value));
    });
  }
  const admin = new AdminWindow(() => createAdminWindow(owner));
  const preview = new ImagePreviewWindow(() => createImagePreviewWindow(owner, hubSession));
  bindImagePreviewCleanup(current, preview);
  secureHubWindow(current, url => { admin.open(url); }, owner, url => {
    if (current === mainWindow && !quitting && !current.isDestroyed() && current.isVisible() &&
        !current.webContents.isLoadingMainFrame() && inHub(owner, current.webContents.getURL())) {
      preview.open(url);
    }
  });
  let showLinkMenu: ((params: ContextMenuParams) => boolean) | undefined;
  if (process.platform === "darwin") {
    installFileMenu(current, () => mainWindow === current ? hub : undefined, desktopStrings, { Menu, shell, dialog }, entries, undefined, host, params => {
      showLinkMenu?.(params);
    });
  }
  showLinkMenu = installLinkMenu(current, () => mainWindow === current ? hub : undefined, desktopStrings, { Menu, clipboard }, host);
  // Tier 1 native HTML sandbox (ADR-2): frame-level navigation + webRequest blocking and non-persistent detached views.
  const htmlSandbox = new HtmlSandboxController(current, {
    getPin: () => activePinFor(owner),
    isHostDestroyed: () => host.isDestroyed(),
  });
  windowHtmlSandboxes.set(current, htmlSandbox);
  htmlSandbox.install();
  htmlSandbox.setForeground(false);
  const removeTerminalIPC = process.platform === "darwin" ? installTerminalLocalIPC(current, owner) : () => {};
  // A call ringing in this window's page (ring.ts, #21403): its notification's Answer and Decline, the Dock bouncing
  // (the taskbar flashing elsewhere), and the window shown in front without taking the keyboard.
  const ringer = new DesktopRinger({
    notify: (n, on) => {
      const note = new Notification({ title: formatHubPrefix(notificationPrefix(), n.title, 200), body: n.body, actions: n.buttons.map(text => ({ type: "button" as const, text })), timeoutType: "never", urgency: "critical" });
      note.on("action", (details, index) => on.action(typeof details?.actionIndex === "number" ? details.actionIndex : index));
      note.on("click", on.click);
      note.show();
      return { close: () => note.close() };
    },
    attention: () => {
      if (process.platform === "darwin" && app.dock) {
        const id = app.dock.bounce("critical");
        return () => app.dock?.cancelBounce(id);
      }
      if (!current.isDestroyed()) current.flashFrame(true);
      return () => { if (!current.isDestroyed()) current.flashFrame(false); };
    },
    showInactive: () => { if (current === mainWindow && !current.isDestroyed()) current.showInactive(); },
    focus: () => { void focusHub(kept); },
    send: (id, action) => { if (kept.usable()) current.webContents.send("desktop:ring-action", id, action); },
  }, rings => {
    if (shellOwners.get(kept.key) !== kept) return;
    multiHub.setRings(kept.key, rings);
    island.setRings(multiHub.ringsSnapshot());
  });
  const notificationPrefix = () => multiHub.multiHub ? multiHub.labelFor(kept.key) : undefined;
  let initialLive: unknown;
  let initialIsland: unknown;
  let initialBadge = 0;
  let initialRoster: unknown;
  let initialKnownHubs: HubHandoffEntry[] | undefined;
  const ownsShellState = () => shellOwners.get(kept.key) === kept;
  const claimShellState = () => {
    if (ownsShellState()) return;
    if (shellOwners.has(kept.key)) multiHub.removeHub(kept.key);
    shellOwners.set(kept.key, kept);
    multiHub.setHubLabel(kept.key, deriveHubLabel(owner, hubLabels, undefined, kept.key));
    multiHub.setHubAliases(kept.key, hubAliasAddresses(kept));
    multiHub.setBadge(kept.key, initialBadge);
    multiHub.setIsland(kept.key, initialIsland);
    if (initialRoster) multiHub.setRoster(kept.key, initialRoster);
    setHubViewLive(multiHub, kept.key, current.webContents, initialLive);
    initialBadge = 0;
    initialIsland = initialLive = initialRoster = undefined;
    if (initialKnownHubs) syncKnownHubs(initialKnownHubs);
    else syncHubShell();
    initialKnownHubs = undefined;
  };
  const kept: KeptHub = {
    key: route?.primary ?? owner.url.href, window: current, view, owner, route, ringer,
    crashed: false,
    managerReady: false,
    claimShellState,
    protected: () => multiHub.hubBusy(kept.key) || ringer.size > 0,
    usable: () => !kept.crashed && !current.isDestroyed(),
    setForeground: active => {
      if (active && !attached) {
        host.contentView.addChildView(view);
        attached = true;
      }
      view.setVisible(active);
      htmlSandbox.setForeground(active);
      if (!active) {
        preview.close();
        current.emit("desktop-background");
        return;
      }
      claimShellState();
      refreshSurfaces(sharedSurfaceStyle);
      layoutHubViews();
      publishChrome();
    },
    dispose: () => { htmlSandbox.dispose(); current.destroy(); },
  };
  keptWindows.set(current, kept);
  // Each retained page owns its badge regardless of which Hub is foreground.
  installHubBadgeReset(current, () => undefined, () => {
    initialBadge = 0;
    if (ownsShellState()) {
      multiHub.clearRoster(kept.key);
      multiHub.resetBadge(kept.key);
      syncBadge();
    }
  });
  current.webContents.on("did-navigate", () => {
    initialIsland = EMPTY_ISLAND;
    setLive(undefined);
    ringer.stopAll();
    kept.pendingManagerId = undefined;
    kept.managerReady = false;
    initialRoster = initialKnownHubs = undefined;
    if (ownsShellState()) {
      multiHub.setIsland(kept.key, EMPTY_ISLAND);
      syncHubShell();
    }
  });
  current.webContents.on("did-finish-load", () => {
    const contents = current.webContents;
    if (current.isDestroyed() || contents.isDestroyed() || (typeof contents.isCrashed === "function" && contents.isCrashed())) {
      return;
    }
    kept.crashed = false;
    if (current === mainWindow) {
      lastMainHubURL = sanitizeRecoveryURL(contents.getURL(), owner.url.href, url => inHub(owner, url));
      mainWindowRecovery.onLoadSucceeded();
    }
  });
  current.webContents.on("did-navigate-in-page", () => {
    if (current === mainWindow) {
      lastMainHubURL = sanitizeRecoveryURL(current.webContents.getURL(), owner.url.href, url => inHub(owner, url));
    }
  });
  current.webContents.on("unresponsive", () => {
    if (current === mainWindow) mainWindowRecovery.onUnresponsive();
  });
  current.webContents.on("responsive", () => {
    if (current === mainWindow) mainWindowRecovery.onResponsive();
  });
  function setLive(value: unknown): void {
    if (!ownsShellState()) { initialLive = value; return; }
    setHubViewLive(multiHub, kept.key, current.webContents, value);
    live.set(multiHub.liveSnapshot());
  }
  const removeIPC = installDesktopIPC(current, {
    // The partition is immutable, so derive authorization from this window's actual origin, never a later global hub.
    hub: () => {
      const url = current.webContents.getURL();
      if (owner && inHub(owner, url)) return owner;
      return undefined;
    },
    foreground: () => current === mainWindow,
    presence: () => desktopPresence(powerMonitor.getSystemIdleTime(), screenLocked, Notification.isSupported()),
    openLocalSettings: () => { if (!switchingHub) void showSetup(); },
    badge: value => {
      if (!ownsShellState()) { initialBadge = value; return; }
      multiHub.setBadge(kept.key, value);
      syncBadge();
    },
    hubBadges: () => multiHub.badgeSnapshot(),
    switchHub: (raw, options) => current === mainWindow && !current.isDestroyed() ? switchHub(raw, options) : Promise.resolve({ ok: false, error: desktopStrings.switch_hub_unavailable! }),
    setHubRoster: report => {
      if (!ownsShellState()) { initialRoster = report; return; }
      multiHub.setRoster(kept.key, report);
      syncHubShell();
    },
    hubRosters: () => multiHub.rosterSnapshot(),
    selectManagerReady: () => {
      kept.managerReady = true;
      deliverManagerSelection(kept);
    },
    syncKnownHubs: raw => {
      const entries = cleanHubEntries(raw);
      if (!entries) return;
      if (ownsShellState()) syncKnownHubs(entries);
      else initialKnownHubs = entries;
    },
    routes,
    island: {
      status: () => island.status(),
      set: async enabled => {
        await entries.setIsland(enabled);
        return island.applyPreference(entries);
      },
      state: value => {
        if (!ownsShellState()) { initialIsland = value; return; }
        multiHub.setIsland(kept.key, value);
        island.setState(multiHub.islandSnapshot(), mainWindow?.webContents.id);
      },
    },
    notifications: new DesktopNotifications(route => { void focusHub(kept, route); }, notificationPrefix),
    windowChrome: readWindowChrome,
    live: {
      set: setLive,
      clear: () => setLive(undefined),
    },
    ring: { ring: value => { if (ownsShellState() && kept.usable()) ringer.ring(value); }, stop: id => ringer.stop(id), stopAll: () => ringer.stopAll() },
    setSurfaceStyle: style => {
      surfaceStyle = style;
      refreshSurfaces(style);
      void store().update({ surfaceStyle: style });
    },
    setThemeSource: theme => {
      applyDesktopThemeSource(nativeTheme, theme, () => refreshSurfaces(sharedSurfaceStyle));
      void store().update({ themeSource: theme });
    },
    htmlSandbox,
    closeRequest,
  });
  const save = () => {
    if (current.isDestroyed() || current.isMinimized()) return;
    const maximized = current.isMaximized();
    const bounds = maximized ? current.getNormalBounds() : current.getBounds();
    void store().saveWindow({ ...bounds, maximized });
  };
  current.on("resize", save);
  current.on("move", save);
  current.on("maximize", save);
  current.on("unmaximize", save);
  current.on("close", save);
  current.once("ready-to-show", () => {
    if (quitting || owner !== hub || generation !== hubWindow.generation || current.isDestroyed()) return;
    if (state.maximized) current.maximize();
    current.show();
    if (pendingDeepLink) navigateFromDeepLink(pendingDeepLink);
    pendingDeepLink = undefined;
  });
  current.webContents.on("render-process-gone", () => {
    preview.close();
  });
  current.webContents.on("render-process-gone", (_event, details) => {
    if (quitting) return;
    const isMain = current === mainWindow;
    if (isMain && !isRecoverableProcessGoneReason(details?.reason)) return;
    kept.crashed = true;
    initialIsland = EMPTY_ISLAND;
    if (ownsShellState()) {
      multiHub.setIsland(kept.key, EMPTY_ISLAND);
      setHubViewLive(multiHub, kept.key, current.webContents, undefined);
      ringer.stopAll();
    }
    if (!current.isDestroyed() && !isMain) {
      hubViews.forget(kept);
      kept.dispose();
      return;
    }
    syncHubShell();
    if (isMain) mainWindowRecovery.onRenderProcessGone(details?.reason);
  });
  current.once("closed", () => {
    nativeTheme.removeListener("updated", onThemeUpdated);
    removeIPC();
    removeTerminalIPC();
    closeRequest.dispose();
    activeRouteController.windowClosed(current);
    hubViews.forget(kept);
    sessionOwners.release(hubSession, sessionOwner);
    htmlSandbox.dispose();
    admin.close();
    preview.close();
    if (mainWindow === current) mainWindow = undefined;
    if (ownsShellState()) {
      shellOwners.delete(kept.key);
      multiHub.removeHub(kept.key);
      syncHubShell();
    }
    kept.pendingManagerId = undefined;
    if (!hubViews.active && hostWindow && !hostWindow.isDestroyed()) hostWindow.hide();
  });
  if (owner) {
    await applySessionPin(current, owner);
    const targetURL = pendingInitialURL && pendingInitialURL.origin === owner.url.origin && inHub(owner, pendingInitialURL.href)
      ? pendingInitialURL.href
      : initialURL ?? owner.url.href;
    pendingInitialURL = undefined;
    const abort = () => { if (!current.isDestroyed()) current.destroy(); };
    signal?.addEventListener("abort", abort, { once: true });
    try {
      signal?.throwIfAborted();
      await current.loadURL(targetURL);
    } catch (error) {
      removeIPC();
      htmlSandbox.dispose();
      if (mainWindow === current) mainWindow = undefined;
      if (!current.isDestroyed()) current.destroy();
      if (!provisional && owner === hub && generation === hubWindow.generation) connectionFailed = true;
      if (provisional) throw error;
      if (owner === hub && generation === hubWindow.generation) throw error;
      return undefined;
    } finally {
      signal?.removeEventListener("abort", abort);
    }
    if (quitting || (!provisional && (owner !== hub || generation !== hubWindow.generation)) || current.isDestroyed()) {
      removeIPC();
      htmlSandbox.dispose();
      if (mainWindow === current) mainWindow = undefined;
      if (!current.isDestroyed()) current.destroy();
      return undefined;
    }
    if (!provisional) { connectionFailed = false; hubViews.commit(kept); syncHubShell(); if (state.maximized) current.maximize(); current.show(); layoutHubViews(); current.emit("ready-to-show"); }
    attachFailoverWatch(current, owner);
    if (!provisional) syncRouteController();
    return current;
  }
  return undefined;
}

async function showSetup(): Promise<void> {
  // A second instance can queue a link during startup. Let startup open the window once its preferences are ready.
  if (quitting || !entries) return;
  const isSettings = Boolean(mainWindow && !mainWindow.isDestroyed());
  if (!isSettings) syncBadge();
  if (setupWindow && !setupWindow.isDestroyed()) { setupWindow.show(); setupWindow.focus(); return; }
  const isRecovery = !isSettings && connectionFailed && Boolean(hub);
  const bounds = isSettings
    ? { width: 760, height: 560, minWidth: 640, minHeight: 480 }
    : isRecovery
      ? { width: 460, height: 440, minWidth: 400, minHeight: 380 }
      : { width: 480, height: 620, minWidth: 420, minHeight: 480 };
  const setup = new BrowserWindow({
    ...bounds,
    show: false,
    title: isSettings ? "Persona Settings" : "Persona",
    autoHideMenuBar: true,
    backgroundColor: windowBackground("setup"),
    ...(process.platform === "darwin" ? { titleBarStyle: "hiddenInset", trafficLightPosition: { x: 16, y: 16 } } : {}),
    webPreferences: {
      preload: join(import.meta.dirname, "setup-preload.cjs"),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      webSecurity: true,
      devTools: !app.isPackaged,
      webviewTag: false,
    },
  });
  setupWindow = setup;
  windowZoom.attach(setup.webContents);
  setup.once("ready-to-show", () => {
    if (!quitting && !setup.isDestroyed()) setup.show();
  });
  type ConnectionAttempt = {
    readonly id: number;
    generation?: number;
    next: HubAddress;
    previousHub: HubAddress | undefined;
    previousRoute: SavedHubRoute | undefined;
    previousPins: Record<string, string>;
    previousConnectionFailed: boolean;
    persisting?: boolean;
  };
  let activeConnection: ConnectionAttempt | undefined;
  let connectQueue: Promise<unknown> = Promise.resolve();
  setup.setMenu(null);
  setup.webContents.setWindowOpenHandler(() => ({ action: "deny" }));
  setup.webContents.on("will-navigate", event => event.preventDefault());
  setup.once("closed", () => {
    removeIPC();
    if (setupWindow === setup) setupWindow = undefined;
    // Quitting closes setup too; closing onboarding or recovery exits cleanly instead of respawning (#9458).
    if (quitting) return;
    const attempt = activeConnection;
    if (attempt && !attempt.persisting) {
      activeConnection = undefined;
      const currentGeneration = attempt.generation === undefined || attempt.generation === hubWindow.generation;
      const currentOwner = hub === attempt.next || hub === attempt.previousHub;
      const currentAttempt = attempt.generation === undefined
        ? attempt.id >= (latestSetupAttempt?.id ?? 0)
        : isCurrentSetupAttempt(attempt.id, attempt.generation, attempt.next.url.href);
      if (currentGeneration && currentOwner && currentAttempt && !switchingHub) {
        const resolved = resolveSetupRollbackTarget();
        if (resolved) {
          attempt.previousHub = resolved.hub;
          attempt.previousRoute = resolved.route;
          attempt.previousPins = { ...resolved.pins };
          attempt.previousConnectionFailed = resolved.connectionFailed;
        }
        clearSetupAttemptState();
        hub = attempt.previousHub;
        hubRoute = attempt.previousRoute;
        hubPins = attempt.previousPins;
        connectionFailed = attempt.previousConnectionFailed;
        pendingInitialURL = undefined;
        const restoreGeneration = hubWindow.replace();
        const pendingWindow = mainWindow;
        mainWindow = undefined;
        if (pendingWindow && !pendingWindow.isDestroyed()) pendingWindow.destroy();
        if (canRestorePreviousHub(attempt.previousHub, attempt.previousConnectionFailed)) {
          void restorePreviousHub(attempt.previousHub, restoreGeneration);
          return;
        }
      }
      if (switchingHub || (hubWindow.pending && restoringHubGeneration === hubWindow.generation)) return;
      if (!mainWindow || mainWindow.isDestroyed()) {
        quitting = true;
        app.quit();
      }
      return;
    }
    // Retire a pending connection when its setup closes. A late result must not reopen the last window.
    if (hubWindow.pending) {
      if (switchingHub || restoringHubGeneration === hubWindow.generation) return;
      pendingInitialURL = undefined;
      clearSetupAttemptState();
      hubWindow.replace();
      const pendingWindow = mainWindow;
      mainWindow = undefined;
      if (pendingWindow && !pendingWindow.isDestroyed()) pendingWindow.destroy();
      quitting = true;
      app.quit();
      return;
    }
    if (!switchingHub && (!mainWindow || mainWindow.isDestroyed())) {
      quitting = true;
      app.quit();
    }
  });
  const removeIPC = installSetupIPC(setup, {
    entries,
    shortcutChanged: surface => {
      if (surface === "view") drawAppMenu();
      if (surface === "tray") drawLive(live.get());
      // The file menu reads the current choice on each right-click.
    },
    hub: () => configuredHubAddress(),
    hasMainWindow: () => Boolean(mainWindow && !mainWindow.isDestroyed()),
    connectionFailed: () => connectionFailed,
    onVerifiedLinkPin: pin => {
      if (isValidPin(pin.fp)) verifiedLinkPins.set(pin.origin, pin.fp);
    },
    connect: async (raw: string): Promise<ConnectResponse> => {
      if (switchingHub) return { ok: false, error: desktopStrings.switch_hub_unavailable! };
      const parsed = parseConnectInput(raw, { allowLoopbackHTTP: allowLoopbackVia() });
      if (parsed.kind === "link-pair") {
        return {
          ok: false,
          errorCode: "link_pair_input",
          linkURL: parsed.linkURL,
          ...(parsed.suggestedHub ? { suggestedHub: parsed.suggestedHub.url.href } : {}),
          error: "This is a Persona Link pairing code for running Agents on this computer.",
        };
      }
      const verifiedPin = parsed.pin ?? (() => {
        const fp = verifiedLinkPins.get(parsed.hub.url.origin);
        return fp && isValidPin(fp) ? { origin: parsed.hub.url.origin, fp } : undefined;
      })();
      let next: HubAddress = parsed.hub;
      let nextInitialURL: string | undefined = parsed.autoSignIn ? parsed.initialURL : undefined;
      let nextRoute: SavedHubRoute | undefined;

      const candidates = pairingCandidates({ ...parsed, ...(verifiedPin ? { pin: verifiedPin } : {}) });
      if (candidates.length > 1) {
        const preferences = new HubRoutePreferences();
        const probeAbort = new AbortController();
        const cancelProbe = () => probeAbort.abort();
        setup.once("closed", cancelProbe);
        let probed;
        try {
          probed = await probePairing(candidates, { signal: probeAbort.signal, preferences, network: routeNetwork });
        } finally {
          if (!setup.isDestroyed()) setup.removeListener("closed", cancelProbe);
        }
        if (quitting || setup.isDestroyed()) {
          return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        }
        if (!probed.winner) {
          if (probed.tried.some(t => t.outcome === "not_your_hub")) {
            return {
              ok: false,
              errorCode: "unknown",
              error: "This hub does not match the pairing link.",
            };
          }
          const primaryError = probed.tried[0]?.error;
          const info = classifyConnectError(primaryError ?? new Error("ERR_CONNECTION_REFUSED"), Boolean(verifiedPin));
          return {
            ok: false,
            errorCode: info.code,
            ...(info.technical ? { technical: info.technical } : {}),
            error: "Could not connect to the hub.",
          };
        }
        next = probed.winner.hub;
        nextInitialURL = withInitialToken(probed.winner.hub, parsed.initialURL);
        nextRoute = buildSavedHubRoute({
          primary: parsed.hub,
          ...(parsed.hubId ? { hubId: parsed.hubId } : {}),
          ...(parsed.alt ? { alt: parsed.alt } : {}),
          ...(usesViaPairing(parsed) ? { via: parsed.via } : {}),
          ...(!probed.winner.center ? { answeredMember: probed.winner.hub } : {}),
        });
        if (nextRoute) routePreferences.set(nextRoute, preferences);
      } else if (
        hubRoute &&
        parsed.hub.url.href === hubRoute.primary &&
        (!parsed.hubId || parsed.hubId === hubRoute.hubId)
      ) {
        nextRoute = hubRoute;
        if (!parsed.autoSignIn) {
          const probeAbort = new AbortController();
          const cancelProbe = () => probeAbort.abort();
          setup.once("closed", cancelProbe);
          try {
            next = await pickSavedRoute(nextRoute, probeAbort.signal) ?? next;
          } finally {
            if (!setup.isDestroyed()) setup.removeListener("closed", cancelProbe);
          }
        }
      }

      const previous = connectQueue;
      let generation: number | undefined;
      const run = async (): Promise<ConnectResponse> => {
      if (quitting || setup.isDestroyed()) return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
      if (switchingHub) return { ok: false, error: desktopStrings.switch_hub_unavailable! };
      const attemptId = ++nextSetupAttemptId;
      let previousHub = hub;
      let previousRoute = hubRoute;
      let previousPins = { ...hubPins };
      const attempt: ConnectionAttempt = { id: attemptId, next, previousHub, previousRoute, previousPins, previousConnectionFailed: connectionFailed };
      activeConnection = attempt;
      try {
        stopRouteController();
        await replaceMainWindow(next, window => window.destroy());
        if (quitting || setup.isDestroyed()) return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        const generationValue = hubWindow.generation;
        generation = generationValue;
        attempt.generation = generationValue;
        beginSetupAttempt(attemptId, generationValue, next.url.href);
        hub = next;
        hubRoute = nextRoute;
        if (verifiedPin || parsed.altPins) {
          hubPins = {
            ...hubPins,
            ...(parsed.altPins ?? {}),
            ...(verifiedPin ? { [verifiedPin.origin]: verifiedPin.fp } : {}),
          };
        }
        pendingInitialURL = nextInitialURL ? { origin: next.url.origin, href: nextInitialURL } : undefined;
        const loadedWindow = await showMain();
        // An obsolete or destroyed load cannot persist or close setup.
        if (generation !== hubWindow.generation || hub?.url.href !== next.url.href ||
            !isCurrentSetupAttempt(attemptId, generationValue, next.url.href) ||
            !loadedWindow || loadedWindow !== mainWindow || loadedWindow.isDestroyed()) {
          return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        }
        try {
          attempt.persisting = true;
          const primary = nextRoute?.primary ?? next.url.href;
          const replacing = primary !== (previousRoute?.primary ?? previousHub?.url.href);
          const nextRecent = replacing ? [primary.replace(/\/+$/, "")] : recentHubs;
          const savedPins = { ...hubPins };
          await store().update({
            hub: nextRoute?.primary ?? next.url.href,
            hubRoute: nextRoute,
            ...(verifiedPin || parsed.altPins ? { pins: hubPins } : {}),
            recentHubs: nextRecent,
            hubRoutes: { ...hubRoutes, ...(previousRoute ? { [previousRoute.primary]: previousRoute } : {}), ...(nextRoute ? { [nextRoute.primary]: nextRoute } : {}) },
          });
          recentHubs = nextRecent;
          if (replacing) replacedInSetup = true;
          if (previousRoute) hubRoutes[previousRoute.primary] = previousRoute;
          if (nextRoute) hubRoutes[nextRoute.primary] = nextRoute;
          recordSetupSaveSettled(attemptId, generationValue, next, nextRoute, savedPins);
        } catch (error) {
          // Do not leave a live window using a hub that the setup state no longer owns.
          const rollbackUnpersistedHub = () => {
            if (!isCurrentSetupAttempt(attemptId, generationValue, next.url.href)) return;
            const resolved = resolveSetupRollbackTarget();
            if (resolved) {
              previousHub = resolved.hub;
              previousRoute = resolved.route;
              previousPins = { ...resolved.pins };
              attempt.previousHub = resolved.hub;
              attempt.previousRoute = resolved.route;
              attempt.previousPins = previousPins;
              attempt.previousConnectionFailed = resolved.connectionFailed;
            }
            clearSetupAttemptState();
            hub = previousHub;
            hubRoute = previousRoute;
            hubPins = previousPins;
            pendingInitialURL = undefined;
            connectionFailed = attempt.previousConnectionFailed;
            if (
              previousHub?.url.href === next.url.href &&
              !attempt.previousConnectionFailed &&
              mainWindow &&
              !mainWindow.isDestroyed() &&
              windowPins.get(mainWindow) === sessionPinKey(activePinFor(previousHub))
            ) {
              syncRouteController();
              return;
            }
            stopRouteController();
            const restoreGeneration = hubWindow.replace();
            const failedWindow = mainWindow;
            mainWindow = undefined;
            if (failedWindow && !failedWindow.isDestroyed()) failedWindow.destroy();
            if (canRestorePreviousHub(previousHub, attempt.previousConnectionFailed)) {
              void restorePreviousHub(previousHub, restoreGeneration);
            } else if (!quitting && !switchingHub && (!setupWindow || setupWindow.isDestroyed())) {
              quitting = true;
              app.quit();
            }
          };
          if (isCurrentSetupAttempt(attemptId, generationValue, next.url.href)) {
            if (switchingHub) {
              if (!deferredSetupRollback || deferredSetupRollback.generation !== generationValue || attemptId >= deferredSetupRollback.attemptId) {
                deferredSetupRollback = { attemptId, generation: generationValue, hubHref: next.url.href, run: rollbackUnpersistedHub };
              }
            } else {
              rollbackUnpersistedHub();
            }
          }
          if (!quitting && !setup.isDestroyed() && (!setupWindow || setupWindow.isDestroyed())) void showSetup().catch(() => {});
          return { ok: false, error: error instanceof Error ? error.message : "Could not save the hub connection." };
        }
        if (generation !== hubWindow.generation || hub?.url.href !== next.url.href ||
            loadedWindow !== mainWindow || loadedWindow.isDestroyed()) {
          return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        }
        if (activeConnection === attempt) activeConnection = undefined;
        if (!setup.isDestroyed()) setup.close();
        return { ok: true };
      } catch (error) {
        if (generation !== hubWindow.generation || hub?.url.href !== next.url.href || switchingHub ||
            (generation !== undefined && !isCurrentSetupAttempt(attemptId, generation, next.url.href))) {
          return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        }
        const resolved = resolveSetupRollbackTarget();
        if (resolved) {
          previousHub = resolved.hub;
          previousRoute = resolved.route;
          previousPins = { ...resolved.pins };
          attempt.previousHub = resolved.hub;
          attempt.previousRoute = resolved.route;
          attempt.previousPins = previousPins;
          attempt.previousConnectionFailed = resolved.connectionFailed;
        }
        clearSetupAttemptState();
        const failedWindow = mainWindow;
        if (failedWindow && !failedWindow.isDestroyed()) {
          // A failed connection must not leave a live window after its generation is retired.
          mainWindow = undefined;
          hubWindow.replace();
          failedWindow.destroy();
        }
        const info = classifyConnectError(error, Boolean(activePinFor(next)));
        hub = previousHub;
        hubRoute = previousRoute;
        hubPins = previousPins;
        pendingInitialURL = undefined;
        connectionFailed = attempt.previousConnectionFailed;
        const restoreGeneration = hubWindow.replace();
        syncRouteController();
        if (canRestorePreviousHub(previousHub, attempt.previousConnectionFailed)) {
          void restorePreviousHub(previousHub, restoreGeneration);
        } else if (!quitting && !switchingHub && (!setupWindow || setupWindow.isDestroyed())) {
          quitting = true;
          app.quit();
        }
        return {
          ok: false,
          errorCode: info.code,
          ...(info.technical ? { technical: info.technical } : {}),
          error: error instanceof Error ? error.message : "Could not connect to the hub.",
        };
      } finally {
        if (activeConnection === attempt) activeConnection = undefined;
        if (latestSetupAttempt?.id === attemptId && deferredSetupRollback?.attemptId !== attemptId) {
          latestSetupAttempt = undefined;
          if (!quitting && !switchingHub && pendingPersistedReconcile) {
            pendingPersistedReconcile = false;
            reconcileToPersistedHub();
          }
        }
      }
      };
      const result = previous.catch(() => {}).then(run);
      connectQueue = result.catch(() => {});
      return result;
    },
  });
  await setup.loadURL(SETUP_URL);
}

const locked = app.requestSingleInstanceLock();
if (!locked) app.quit();
else {
  // Windows and Linux start the app with the link as an argument when it is not running (macOS: open-url below); it
  // waits like any link that comes before the window, and its route then waits for the page (#10282).
  pendingDeepLink = process.argv.find(value => /^(?:persona|jarvis):\/\//i.test(value));
  app.on("second-instance", (_event, argv) => {
    const raw = argv.find(value => /^(?:persona|jarvis):\/\//i.test(value));
    if (raw) navigateFromDeepLink(raw);
    if (mainWindow && !mainWindow.isDestroyed()) {
      if (!isMainViewHealthy(mainWindow)) {
        mainWindowRecovery.onUserActivate();
      } else {
        if (mainWindow.isMinimized()) mainWindow.restore();
        mainWindow.show();
        mainWindow.focus();
        mainWindowRecovery.onWindowShown();
      }
    } else if (setupWindow && !setupWindow.isDestroyed()) {
      if (setupWindow.isMinimized()) setupWindow.restore();
      setupWindow.show();
      setupWindow.focus();
    } else if (hub) {
      void openOrRecoverMainWindow().catch(() => { void showSetup().catch(() => {}); });
    }
  });
  app.on("open-url", (event, raw) => {
    event.preventDefault();
    navigateFromDeepLink(raw);
  });
  app.whenReady().then(async () => {
    installIslandProtocol();
    installSetupProtocol();
    const publishPresence = () => {
      if (!mainWindow || mainWindow.isDestroyed()) return;
      const presence = desktopPresence(powerMonitor.getSystemIdleTime(), screenLocked, Notification.isSupported());
      publishToHubViews("desktop:presence-changed", presence);
      void activeRouteController.current?.refreshNetwork();
    };
    powerMonitor.on("lock-screen", () => { screenLocked = true; publishPresence(); });
    powerMonitor.on("unlock-screen", () => {
      screenLocked = false;
      publishPresence();
      mainWindowRecovery.onPowerWake("unlock-screen");
    });
    powerMonitor.on("suspend", () => { screenLocked = true; publishPresence(); });
    // Resume by itself is not proof that the person unlocked the computer; only unlock-screen restores presence.
    powerMonitor.on("resume", () => {
      publishPresence();
      mainWindowRecovery.onPowerWake("resume");
    });
    app.on("child-process-gone", (_event, details) => {
      if (quitting || !isRecoverableChildProcessGone(details?.type, details?.reason)) return;
      if (!hub || (!mainWindow && !hubViews.active && !fallbackView)) return;
      mainWindowRecovery.onChildProcessGone(details.type, details.reason);
    });
    presenceTimer = setInterval(publishPresence, 30_000);
    const strings = await loadStrings(join(import.meta.dirname, "locales"), desktopLocale(app.getLocale()));
    desktopStrings = strings;
    liveLabels = {
      call: strings[SHORTCUTS[LIVE.call.tray].title] ?? "Call Persona",
      startMeeting: strings[SHORTCUTS[LIVE["start-meeting"].tray].title] ?? "Start Meeting",
      onCall: strings.tray_on_call ?? "On a call with {name}", mute: strings.tray_mute ?? "Mute", unmute: strings.tray_unmute ?? "Unmute",
      hangUp: strings.tray_hang_up ?? "Hang Up", recording: strings.tray_recording ?? "Recording “{name}”", stopRecording: strings.tray_stop_recording ?? "Stop Recording",
    };
    island.setLiveWords({
      mute: liveLabels.mute, unmute: liveLabels.unmute, hangUp: liveLabels.hangUp, stop: strings.island_stop ?? "Stop",
      pause: strings.island_pause ?? "Pause", resume: strings.island_resume ?? "Resume",
      recording: strings.island_recording ?? "Recording", paused: strings.island_paused ?? "Paused",
    });
    quitWords = {
      call: strings.quit_live_call ?? "A call is on. Quit Persona anyway?", recording: strings.quit_live_recording ?? "A meeting is being recorded. Quit Persona anyway?",
      detail: strings.quit_live_detail ?? "Quitting ends it.", quit: strings.quit_live_quit ?? "Quit", cancel: strings.quit_live_cancel ?? "Cancel",
    };
    // The first check starts here, before any window loads; its state is kept until the tray exists to show it.
    let tray: DesktopTray | undefined;
    let updateItems: readonly UpdateMenuItem[] = [];
    const updates = installAutoUpdate({
      changed: state => { updateItems = updateMenu(state, strings); tray?.setUpdate(updateItems); },
      prepareQuit: () => { quitting = true; },
      mayQuit,
    });
    const saved = await store().read<SavedEntries & { hub?: string; hubRoute?: unknown; hubRoutes?: Record<string, SavedHubRoute>; pins?: Record<string, string>; zoomFactor?: unknown; recentHubs?: unknown; hubLabels?: unknown }>();
    entries = new EntryPreferences(process.platform, store(), saved);
    drawAppMenu();
    if (process.platform === "darwin") {
      app.setAboutPanelOptions({ applicationName: "Persona" });
    } else {
      windowZoom.connectMenu(Menu.getApplicationMenu());
    }
    windowZoom.restore(saved?.zoomFactor);
    if (Array.isArray(saved?.recentHubs)) recentHubs = [...new Set(saved.recentHubs.map(normalizeHubKey).filter((key): key is string => Boolean(key)))].slice(0, hubViews.limit);
    if (saved?.hubLabels && typeof saved.hubLabels === "object" && !Array.isArray(saved.hubLabels)) {
      for (const [key, value] of Object.entries(saved.hubLabels).slice(0, 20)) {
        const normalized = normalizeHubKey(key);
        if (normalized && typeof value === "string" && value.trim()) hubLabels.set(normalized, value.replace(/[\u0000-\u001f\u007f]/g, "").trim().slice(0, 256));
      }
    }
    if (saved?.pins && typeof saved.pins === "object" && !Array.isArray(saved.pins)) {
      for (const [origin, fp] of Object.entries(saved.pins)) {
        if (typeof fp === "string" && isValidPin(fp)) {
          try {
            hubPins[new URL(origin).origin] = fp;
          } catch { /* ignore invalid saved pin origin */ }
        }
      }
    }
    try { hub = parseHubAddress(process.env.PERSONA_HUB_URL ?? saved?.hub ?? ""); } catch { hub = undefined; }
    hubRoute = hub && !process.env.PERSONA_HUB_URL
      ? parseSavedHubRoute(saved?.hubRoute, { expectedPrimary: hub, allowLoopbackHTTP: allowLoopbackVia() })
      : undefined;
    hubRoutes = savedHubRoutes(saved?.hubRoutes, hubRoute, allowLoopbackVia());
    if (hub && hubRoute) {
      hub = await pickSavedRoute(hubRoute) ?? hub;
    }
    island.applyPreference(entries);
    for (const scheme of ["persona", "jarvis"]) {
      if (!app.isDefaultProtocolClient(scheme)) app.setAsDefaultProtocolClient(scheme);
    }
    if (hub) await showMain().catch(() => {});
    recordPersistedHub(hub, hubRoute, hubPins, connectionFailed);
    if (quitting) return;
    if (hub && mainWindow && !mainWindow.isDestroyed()) {
      rememberHub(hubRoute?.primary ?? hub.url.href);
      void prewarmRecentHubs();
    }
    if (!mainWindow) await showSetup();
    tray = installTray(trayLabels(strings), () => {
      const healthy = isMainViewHealthy(mainWindow);
      openDesktop(mainWindow, hub ? openOrRecoverMainWindow : undefined, showSetup, () => healthy);
      if (healthy) mainWindowRecovery.onWindowShown();
    }, () => { quitting = true; app.quit(); }, action => {
      updates?.[action]();
    }, liveAction);
    tray.setUpdate(updateItems);
    const shownTray = tray;
    drawLive = next => shownTray.setLive(liveLabels ? liveMenu(next, liveLabels, entries) : []);
    drawLive(live.get());
  }).catch(error => {
    if (quitting) return;
    dialog.showErrorBox("Persona could not start", error instanceof Error ? error.message : String(error));
    app.quit();
  });
}
app.on("before-quit", event => {
  if (event.defaultPrevented) return; // kept on (a call or a recording is live, above)
  quitting = true;
  mainWindowRecovery.markQuitting();
  disposeFallbackView(false);
  restoringHubGeneration = undefined;
  clearSetupAttemptState();
  if (pendingHubView) { hubViews.discard(pendingHubView); pendingHubView = undefined; }
  pendingHubHandoff = undefined;
  if (presenceTimer) clearInterval(presenceTimer);
  stopRouteController();
});
app.on("will-quit", event => {
  // Preserve the last zoom when a shortcut is immediately followed by a normal quit.
  const savingZoom = windowZoom.pendingSave();
  if (!savingZoom) return;
  event.preventDefault();
  void savingZoom.then(() => app.quit());
});
app.on("window-all-closed", () => {
  // Closing to the tray deliberately keeps the app alive; an explicit Quit exits on every platform.
});

// Developing Persona (#9675): the shell's own record while the page's switch is on (dev-diagnostics.ts).
import { installDevDiagnostics } from "./dev-diagnostics.js";
import type { DesktopSurfaceStyle, DesktopThemeSource, DesktopWindowChrome } from "../../spec/desktop-bridge.js";
installDevDiagnostics();
