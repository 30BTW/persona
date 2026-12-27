/** Pure headless Hub module flags, hidden page visibility, and LiveView push-route rules aligned with iOS. */

import { sharedSidebarPageKey } from './SidebarNavigation.ts';

export const HUB_MODULES_MARKER: string = 'modules';
export const HUB_MODULE_PREFIX: string = 'module.';
export const MAIL_MODULE_FEATURE: string = 'module.mail';
export const LARK_MODULE_FEATURE: string = 'module.lark';
export const RECORDING_MODULE_FEATURE: string = 'module.recording';
export const SCREEN_SHARE_MODULE_FEATURE: string = 'module.screen-share';
export const HEALTH_MODULE_FEATURE: string = 'module.health';
export const EXTERNAL_REVIEW_MODULE_FEATURE: string = 'module.external-review';
export const WEEKLY_REVIEW_MODULE_FEATURE: string = 'module.weekly-review';

/**
 * Strict opt-in Hub module gate for default-off modules (`module.recording`, `module.health`,
 * `module.external-review`, `module.weekly-review`):
 * returns `true` ONLY when a live connection explicitly announces BOTH `'modules'` and `featureKey`.
 * Off before first handshake, while disconnected/switching, and on older hubs without `'modules'`.
 * Default-on modules (`module.mail`, `module.lark`, etc.) keep `isHubModuleAllowed` with legacy compat.
 */
export function isOptInHubModuleAllowed(
  featureKey: string,
  liveFeatures: readonly string[],
  connected: boolean = true
): boolean {
  if (!connected || !liveFeatures || liveFeatures.length === 0) return false;
  return liveFeatures.includes(HUB_MODULES_MARKER) && liveFeatures.includes(featureKey);
}

/**
 * Extract the Hub's published module flags from a `hello` / `health` `features` list, matching iOS `HubModules`.
 * Returns `null` when the Hub does not announce the `modules` marker (older hub => every module allowed).
 * Returns a sorted array (possibly empty) of `module.*` flags when the `modules` marker is present.
 */
export function extractPublishedModules(features: readonly string[]): string[] | null {
  if (!features || features.length === 0) return null;
  if (!features.includes(HUB_MODULES_MARKER)) return null;
  const set = new Set<string>();
  for (let i = 0; i < features.length; i++) {
    const f = features[i];
    if (f && f.startsWith(HUB_MODULE_PREFIX)) set.add(f);
  }
  return Array.from(set).sort();
}

/**
 * Fail-closed Hub module gate matching iOS `HubModules.allows` (#15985 / #16073 / #16113):
 * returns `false` ONLY when `'modules'` is announced in the active feature list (or remembered modules when
 * `liveFeatures` is empty) and `featureKey` is absent. Live `features` takes precedence over remembered modules.
 */
export function isHubModuleAllowed(
  featureKey: string,
  liveFeatures: readonly string[],
  rememberedModules?: readonly string[] | null
): boolean {
  if (liveFeatures && liveFeatures.length > 0) {
    const published = extractPublishedModules(liveFeatures);
    if (published === null) return true;
    return published.includes(featureKey);
  }
  if (rememberedModules !== undefined && rememberedModules !== null) {
    return rememberedModules.includes(featureKey);
  }
  return true;
}

function normalizeHiddenPageId(raw: string): string {
  const normalized = raw.trim().toLowerCase();
  return normalized === 'todo' ? 'todos' : sharedSidebarPageKey(normalized);
}

function collectHiddenPageIds(list: Object | undefined, out: Set<string>): void {
  if (!Array.isArray(list)) return;
  for (let i = 0; i < list.length; i++) {
    const item = list[i];
    if (typeof item !== 'string') continue;
    const normalized = normalizeHiddenPageId(item);
    if (normalized) out.add(normalized);
  }
}

/**
 * Parse Hub `sidebarConfig` JSON matching iOS `HubPageVisibility.swift` (#16339).
 * Checks `hidden`, `hidden_pages`, and `pages` (`pages.hidden`, `pages.hidden_pages`, or `pages` array).
 * Fail-open empty set on empty or malformed JSON.
 */
export function parseHiddenHubPages(sidebarConfig: string): Set<string> {
  const out = new Set<string>();
  if (!sidebarConfig || !sidebarConfig.trim()) return out;
  try {
    const parsed = JSON.parse(sidebarConfig) as Record<string, Object>;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return out;
    collectHiddenPageIds(parsed['hidden'], out);
    collectHiddenPageIds(parsed['hidden_pages'], out);
    const pages = parsed['pages'];
    if (Array.isArray(pages)) {
      collectHiddenPageIds(pages, out);
    } else if (pages && typeof pages === 'object') {
      const pagesObj = pages as Record<string, Object>;
      collectHiddenPageIds(pagesObj['hidden'], out);
      collectHiddenPageIds(pagesObj['hidden_pages'], out);
    }
    return out;
  } catch (_) {
    return new Set<string>();
  }
}

export function isHubPageHidden(page: string, sidebarConfig: string, isDemo: boolean = false): boolean {
  if (isDemo) return false;
  const normalized = normalizeHiddenPageId(page);
  if (!normalized) return false;
  return parseHiddenHubPages(sidebarConfig).has(normalized);
}

/**
 * Whether this client has a confirmed registered Hub background push route (matching iOS #16783 `PushHealth`).
 * HarmonyOS currently uses foreground `ws_notify` without Push Kit registration, so `hasPushRegistration` is false.
 */
export function hasRegisteredPushRoute(hasPushRegistration: boolean): boolean {
  return hasPushRegistration;
}

/**
 * Whether an active LiveView must end immediately when transitioning to background (#16783):
 * ends only for an active non-demo session when the Hub lacks a background push route.
 */
export function shouldEndLiveViewOnBackground(hasPushRoute: boolean, isDemo: boolean, active: boolean): boolean {
  return active && !isDemo && !hasPushRoute;
}

/** Whether the connected Hub advertises the extension manager / marketplace capability. */
export function hasExtensionManagerFeature(features: readonly string[]): boolean {
  if (!features || features.length === 0) return false;
  return features.includes('extension_manager') || features.includes('plugin_manager');
}

export interface OfficialMarketInstallEntry {
  market: string;
  id: string;
}

export type ModuleOffConnectorPresentation = 'notice_only' | 'notice_with_install';

export interface ModuleOffConnectorInstallInput {
  features: readonly string[];
  catalogLoaded: boolean;
  markets: readonly Record<string, Object>[];
  extensions: readonly Record<string, Object>[];
  extensionId: string;
}

export interface ModuleOffConnectorInstallDecision {
  presentation: ModuleOffConnectorPresentation;
  showNotice: boolean;
  showInstallCatalog: boolean;
  autoPreview: boolean;
  match: OfficialMarketInstallEntry | null;
}

/**
 * Decides how a connector detail page renders when `connectorAllowed(id)` is false (`module_off`):
 * keeps the read-only explanation at the top in every case; shows the existing install catalog below it
 * only when the hub advertises extension management, the catalog loaded cleanly, and an uninstalled
 * official catalog entry matches `extensionId`; never auto-opens permission preview.
 */
export function resolveModuleOffConnectorPresentation(
  input: ModuleOffConnectorInstallInput
): ModuleOffConnectorInstallDecision {
  if (!hasExtensionManagerFeature(input.features) || !input.catalogLoaded) {
    return {
      presentation: 'notice_only',
      showNotice: true,
      showInstallCatalog: false,
      autoPreview: false,
      match: null,
    };
  }
  const match = findOfficialMarketInstallEntry(input.markets, input.extensions, input.extensionId);
  if (!match) {
    return {
      presentation: 'notice_only',
      showNotice: true,
      showInstallCatalog: false,
      autoPreview: false,
      match: null,
    };
  }
  return {
    presentation: 'notice_with_install',
    showNotice: true,
    showInstallCatalog: true,
    autoPreview: false,
    match,
  };
}

export type ConnectorDetailOutcome = 'module_off' | 'load_error' | 'not_installed' | 'ready';

export interface ConnectorDetailOutcomeInput {
  allowed: boolean;
  loading: boolean;
  error: string;
  loaded: boolean;
  found: boolean;
}

export interface ConnectorDetailPostLoad {
  loaded: boolean;
  restoredError: string;
  outcome: ConnectorDetailOutcome;
}

/**
 * Classifies connector detail display so module-off keeps read-only notice, failed connector list reads keep
 * their error, and only a successful read that truly omits the connector is treated as not installed.
 */
export function resolveConnectorDetailOutcome(input: ConnectorDetailOutcomeInput): ConnectorDetailOutcome {
  if (!input.allowed) return 'module_off';
  if (input.error.trim().length > 0) return 'load_error';
  if (!input.loading && input.loaded && !input.found) return 'not_installed';
  return 'ready';
}

/**
 * Runs the connector-detail post-load sequence without letting `ManagementModel.openConnector` wipe out an
 * earlier connector-list read error, then classifies the page outcome.
 */
export function finalizeConnectorDetailLoad(
  loadError: string,
  openConnector: () => void,
  restoreError: (err: string) => void,
  allowed: boolean,
  loading: boolean,
  found: () => boolean,
): ConnectorDetailPostLoad {
  const loaded = loadError.trim().length === 0;
  openConnector();
  const restoredError = loaded ? '' : loadError;
  if (!loaded) {
    restoreError(restoredError);
  }
  const outcome = resolveConnectorDetailOutcome({
    allowed,
    loading,
    error: restoredError,
    loaded,
    found: found(),
  });
  return { loaded, restoredError, outcome };
}

/**
 * Finds an installable, not-yet-installed extension matching `extensionId` in an error-free official
 * market, preferring verified signed markets when present. Never hardcodes a list of extension IDs.
 */
export function findOfficialMarketInstallEntry(
  markets: readonly Record<string, Object>[],
  extensions: readonly Record<string, Object>[],
  extensionId: string
): OfficialMarketInstallEntry | null {
  const target = (extensionId || '').trim().toLowerCase();
  if (!target || !Array.isArray(markets) || !Array.isArray(extensions)) return null;
  const officialMarkets = markets.filter((m: Record<string, Object>) => {
    const official = m['official'] === true;
    const err = typeof m['error'] === 'string' ? (m['error'] as string).trim() : '';
    return official && !err;
  });
  if (officialMarkets.length === 0) return null;
  const signedOfficial = new Set<string>();
  const allOfficial = new Set<string>();
  for (let i = 0; i < officialMarkets.length; i++) {
    const m = officialMarkets[i];
    const id = typeof m['id'] === 'string' ? (m['id'] as string).trim() : '';
    if (!id) continue;
    allOfficial.add(id);
    const sig = m['signature'] as Record<string, Object> | undefined;
    if (sig && typeof sig === 'object' && sig['state'] === 'signed') {
      signedOfficial.add(id);
    }
  }
  const pick = (allowed: Set<string>): OfficialMarketInstallEntry | null => {
    for (let i = 0; i < extensions.length; i++) {
      const ext = extensions[i];
      const market = typeof ext['market'] === 'string' ? (ext['market'] as string).trim() : '';
      const id = typeof ext['id'] === 'string' ? (ext['id'] as string).trim() : '';
      const installed = typeof ext['installed'] === 'string' ? (ext['installed'] as string).trim() : '';
      const problem = typeof ext['problem'] === 'string' ? (ext['problem'] as string).trim() : '';
      if (allowed.has(market) && id.toLowerCase() === target && !installed && !problem) {
        return { market, id };
      }
    }
    return null;
  };
  return (signedOfficial.size > 0 ? pick(signedOfficial) : null) ?? pick(allOfficial);
}
