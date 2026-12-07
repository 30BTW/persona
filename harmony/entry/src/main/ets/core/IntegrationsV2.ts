/**
 * Pure TypeScript core logic for `integrations-v2` unified projection (`integrations_projection_v1`),
 * assistant-scoped `integrations_v2` Labs toggle with `expected_integrations_v2`,
 * and `expected_revision` optimistic concurrency conflict recovery for extension configs,
 * channels, and extension trust.
 *
 * Uses Harmony-local type names (`HarmonyIntegration*`) so zero type names collide with
 * `schema/wire/integrations-projection.schema.json`.
 * Zero ArkUI imports so Node host tests and ArkTS can import directly.
 */

export const LAB_ID_INTEGRATIONS_V2: string = 'integrations_v2';
export const INTEGRATIONS_MANAGER_HEADER: string = 'X-Persona-Manager';

export type HarmonyIntegrationKind =
  | 'service'
  | 'extension'
  | 'channel'
  | 'connector'
  | 'push_source'
  | 'subscription';

export type HarmonyIntegrationOrigin =
  | 'builtin_service'
  | 'builtin_extension'
  | 'installed_extension'
  | 'configured_extension'
  | 'standalone_channel'
  | 'standalone_connector'
  | 'standalone_push_source'
  | 'standalone_subscription';

export type HarmonyIntegrationCapability = 'channels' | 'data' | 'tools';
export type HarmonyIntegrationFilterKey = 'all' | 'channels' | 'data' | 'tools';

export type HarmonyIntegrationState =
  | 'available'
  | 'module_off'
  | 'needs_setup'
  | 'disabled'
  | 'read_only'
  | 'unavailable';

export type HarmonyIntegrationReason =
  | 'read_failed'
  | 'not_connected'
  | 'runtime_error'
  | 'managed_elsewhere'
  | 'rate_limited'
  | 'incompatible';

export type HarmonyIntegrationSourceName =
  | 'extensions'
  | 'channels'
  | 'connectors'
  | 'subscriptions'
  | 'service';

export type HarmonyIntegrationRelationshipIssue =
  | 'ambiguous_owner'
  | 'owner_missing'
  | 'owner_unavailable'
  | 'owner_conflict';

export type HarmonyIntegrationAlertState =
  | 'failing'
  | 'needs_recipe'
  | 'rate_limited'
  | 'not_connected';

export type HarmonyIntegrationSectionKind =
  | 'connection'
  | 'conversation_and_push'
  | 'inbox_and_sync'
  | 'external_sources'
  | 'extension_configuration'
  | 'information_access'
  | 'lifecycle';

export type HarmonyIntegrationConfigGroup =
  | 'connection'
  | 'channel'
  | 'inbox'
  | 'advanced'
  | 'general';

export type HarmonyIntegrationSectionEdit = 'settings' | 'read_only';

export interface HarmonyIntegrationRef {
  readonly manager: string;
  readonly kind: HarmonyIntegrationKind;
  readonly id: string;
}

export interface HarmonyIntegrationAvailability {
  readonly state: HarmonyIntegrationState;
  readonly reason: string;
}

export interface HarmonyIntegrationCapAvailability {
  readonly capability: HarmonyIntegrationCapability;
  readonly availability: HarmonyIntegrationAvailability;
}

export interface HarmonyIntegrationSourceStatus {
  readonly source: HarmonyIntegrationSourceName;
  readonly ref?: HarmonyIntegrationRef;
  readonly module_feature: string;
  readonly availability: HarmonyIntegrationAvailability;
}

export interface HarmonyIntegrationSubAlert {
  readonly count: number;
  readonly state: HarmonyIntegrationAlertState;
  readonly label: string;
  readonly message: string;
}

export interface HarmonyIntegrationItem {
  readonly ref: HarmonyIntegrationRef;
  readonly name: string;
  readonly origin: HarmonyIntegrationOrigin;
  readonly capabilities: HarmonyIntegrationCapability[];
  readonly availability: HarmonyIntegrationAvailability;
  readonly capability_availability: HarmonyIntegrationCapAvailability[];
  readonly relationship_issue: string;
  readonly subscription_alert?: HarmonyIntegrationSubAlert;
  readonly extension_id?: string;
}

export interface LegacyHubConnector {
  readonly id: string;
  readonly name: string;
  readonly description: string;
  readonly connected: boolean;
  readonly configured: boolean;
  readonly extensionId: string;
  readonly manager: string;
  readonly hasInbox: boolean;
}

export interface HarmonyIntegrationCounts {
  readonly all: number;
  readonly channels: number;
  readonly data: number;
  readonly tools: number;
}

export interface HarmonyIntegrationCatalog {
  readonly items: HarmonyIntegrationItem[];
  readonly counts: HarmonyIntegrationCounts;
  readonly availability: HarmonyIntegrationSourceStatus[];
}

export interface HarmonyIntegrationSection {
  readonly kind: HarmonyIntegrationSectionKind;
  readonly ref: HarmonyIntegrationRef;
  readonly availability: HarmonyIntegrationAvailability;
  readonly edit: HarmonyIntegrationSectionEdit;
  readonly configuration_groups: HarmonyIntegrationConfigGroup[];
  readonly credentials_read_only: boolean;
}

export interface HarmonyIntegrationDetail {
  readonly item: HarmonyIntegrationItem;
  readonly sections: HarmonyIntegrationSection[];
  readonly availability: HarmonyIntegrationSourceStatus[];
}

export type HarmonyConflictResourceKind = 'extension_config' | 'channel' | 'extension_trust';

export interface HarmonySettingsConflict {
  readonly resourceKind: HarmonyConflictResourceKind;
  readonly resourceId: string;
  readonly code: string;
  readonly message: string;
  readonly currentRevision: string;
  readonly currentConfig?: Record<string, Object>;
  readonly currentTrust: string;
  readonly currentCategories: string[];
}

export interface HarmonyLegacyTargetRoute {
  readonly page: 'extension_detail' | 'channel_detail' | 'connector_detail' | 'phone_inbox_sources' | '';
  readonly id: string;
}

export const HARMONY_INTEGRATION_FILTERS: readonly HarmonyIntegrationFilterKey[] = [
  'all',
  'channels',
  'data',
  'tools'
];

const VALID_KINDS: readonly string[] = [
  'service', 'extension', 'channel', 'connector', 'push_source', 'subscription'
];
const VALID_ORIGINS: readonly string[] = [
  'builtin_service', 'builtin_extension', 'installed_extension', 'configured_extension',
  'standalone_channel', 'standalone_connector', 'standalone_push_source', 'standalone_subscription'
];
const VALID_CAPS: readonly string[] = ['channels', 'data', 'tools'];
const VALID_STATES: readonly string[] = [
  'available', 'module_off', 'needs_setup', 'disabled', 'read_only', 'unavailable'
];
const VALID_REASONS: readonly string[] = [
  'read_failed', 'not_connected', 'runtime_error', 'managed_elsewhere', 'rate_limited', 'incompatible'
];
const VALID_SOURCES: readonly string[] = [
  'extensions', 'channels', 'connectors', 'subscriptions', 'service'
];
const VALID_REL_ISSUES: readonly string[] = [
  'ambiguous_owner', 'owner_missing', 'owner_unavailable', 'owner_conflict'
];
const VALID_ALERT_STATES: readonly string[] = [
  'failing', 'needs_recipe', 'rate_limited', 'not_connected'
];
const VALID_SECTION_KINDS: readonly string[] = [
  'connection', 'conversation_and_push', 'inbox_and_sync', 'external_sources',
  'extension_configuration', 'information_access', 'lifecycle'
];
const VALID_CONFIG_GROUPS: readonly string[] = [
  'connection', 'channel', 'inbox', 'advanced', 'general'
];
const VALID_SECTION_EDITS: readonly string[] = ['settings', 'read_only'];

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function str(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const value = rec[key];
  return typeof value === 'string' ? value : fallback;
}

function num(rec: Record<string, Object>, key: string, fallback: number = 0): number {
  const value = rec[key];
  return typeof value === 'number' && Number.isFinite(value) ? Math.max(0, Math.floor(value)) : fallback;
}

function bool(rec: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const value = rec[key];
  return typeof value === 'boolean' ? value : fallback;
}

export function integrationsCatalogPath(): string {
  return '/api/v1/assistant/integrations';
}

export function integrationsDetailPath(kind: HarmonyIntegrationKind, id: string): string {
  return '/api/v1/assistant/integrations/' + encodeURIComponent(kind) + '/' + encodeURIComponent((id || '').trim());
}

export function supportsIntegrationsProjectionFromRoster(
  managers: readonly Record<string, Object>[],
  managerId: string
): boolean {
  const cleanId = (managerId || '').trim();
  for (const row of managers) {
    const id = str(row, 'id') || str(row, 'manager');
    if (cleanId && id !== cleanId) continue;
    if (bool(row, 'integrations_projection_v1', false)) return true;
    if (cleanId) return false;
  }
  return false;
}

export function isIntegrationsV2Supported(raw: Record<string, Object> | undefined): boolean {
  if (!raw) return false;
  return typeof raw['integrations_v2'] === 'boolean';
}

export function resolveIntegrationsV2Enabled(
  raw: Record<string, Object> | undefined,
  fallback: boolean = true
): boolean {
  if (!raw) return fallback;
  const flag = raw['integrations_v2'];
  if (typeof flag === 'boolean') return flag;
  return fallback;
}

/**
 * Enable unified Integrations V2 surface when the active manager advertises
 * `integrations_projection_v1` and the assistant has not explicitly opted out (`integrations_v2: false`).
 * Older hubs omitting `integrations_projection_v1` stay on the legacy 4-surface settings.
 */
export function shouldUseIntegrationsV2(
  projectionCapable: boolean,
  settingSupported: boolean,
  settingEnabled: boolean
): boolean {
  if (!projectionCapable) return false;
  if (settingSupported) return settingEnabled;
  return true;
}

export function buildIntegrationsV2TogglePayload(value: boolean, expected: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['integrations_v2'] = value;
  payload['expected_integrations_v2'] = expected;
  return payload;
}

function parseRef(raw: Object | undefined, expectedManager: string): HarmonyIntegrationRef | null {
  const rec = asRecord(raw);
  const manager = str(rec, 'manager').trim();
  const kind = str(rec, 'kind').trim();
  const id = str(rec, 'id').trim();
  if (!manager || !id || !VALID_KINDS.includes(kind)) return null;
  if (expectedManager && manager !== expectedManager) return null;
  return {
    manager,
    kind: kind as HarmonyIntegrationKind,
    id
  };
}

function parseAvailability(raw: Object | undefined): HarmonyIntegrationAvailability | null {
  const rec = asRecord(raw);
  const state = str(rec, 'state').trim();
  if (!VALID_STATES.includes(state)) return null;
  const rawReason = str(rec, 'reason').trim();
  const reason = VALID_REASONS.includes(rawReason) ? rawReason : rawReason;
  return {
    state: state as HarmonyIntegrationState,
    reason
  };
}

function parseSubAlert(raw: Object | undefined): HarmonyIntegrationSubAlert | undefined {
  const rec = asRecord(raw);
  const count = num(rec, 'count', 0);
  const state = str(rec, 'state').trim();
  if (count <= 0 || !VALID_ALERT_STATES.includes(state)) return undefined;
  return {
    count,
    state: state as HarmonyIntegrationAlertState,
    label: str(rec, 'label'),
    message: str(rec, 'message')
  };
}

function parseItem(raw: Object | undefined, expectedManager: string): HarmonyIntegrationItem | null {
  const rec = asRecord(raw);
  const ref = parseRef(rec['ref'], expectedManager);
  if (!ref) return null;
  const origin = str(rec, 'origin').trim();
  if (!VALID_ORIGINS.includes(origin)) return null;
  const name = str(rec, 'name');
  if (typeof rec['name'] !== 'string') return null;
  const availability = parseAvailability(rec['availability']);
  if (!availability) return null;
  if (!Array.isArray(rec['capabilities'])) return null;
  const capabilities: HarmonyIntegrationCapability[] = [];
  for (const cap of rec['capabilities'] as Object[]) {
    if (typeof cap === 'string' && VALID_CAPS.includes(cap) && !capabilities.includes(cap as HarmonyIntegrationCapability)) {
      capabilities.push(cap as HarmonyIntegrationCapability);
    }
  }
  const capAvailability: HarmonyIntegrationCapAvailability[] = [];
  if (Array.isArray(rec['capability_availability'])) {
    for (const entry of rec['capability_availability'] as Object[]) {
      const eRec = asRecord(entry);
      const cap = str(eRec, 'capability').trim();
      const av = parseAvailability(eRec['availability']);
      if (VALID_CAPS.includes(cap) && av) {
        capAvailability.push({
          capability: cap as HarmonyIntegrationCapability,
          availability: av
        });
      }
    }
  }
  const rawRel = str(rec, 'relationship_issue').trim();
  const relIssue = VALID_REL_ISSUES.includes(rawRel) ? rawRel : '';
  const extId = str(rec, 'extension_id').trim();
  return {
    ref,
    name,
    origin: origin as HarmonyIntegrationOrigin,
    capabilities,
    availability,
    capability_availability: capAvailability,
    relationship_issue: relIssue,
    subscription_alert: parseSubAlert(rec['subscription_alert']),
    extension_id: extId || undefined
  };
}

function parseSourceAvailabilityList(
  raw: Object | undefined,
  expectedManager: string
): HarmonyIntegrationSourceStatus[] | null {
  if (!Array.isArray(raw)) return null;
  const out: HarmonyIntegrationSourceStatus[] = [];
  for (const entry of raw as Object[]) {
    const rec = asRecord(entry);
    const source = str(rec, 'source').trim();
    const av = parseAvailability(rec['availability']);
    if (!VALID_SOURCES.includes(source) || !av) continue;
    let ref: HarmonyIntegrationRef | undefined = undefined;
    if (rec['ref'] !== undefined && rec['ref'] !== null) {
      const parsedRef = parseRef(rec['ref'], expectedManager);
      if (!parsedRef) return null;
      ref = parsedRef;
    }
    out.push({
      source: source as HarmonyIntegrationSourceName,
      ref,
      module_feature: str(rec, 'module_feature'),
      availability: av
    });
  }
  return out;
}

export function parseHarmonyIntegrationCatalog(
  raw: Record<string, Object>,
  expectedManager: string = ''
): HarmonyIntegrationCatalog | null {
  const cleanManager = (expectedManager || '').trim();
  if (!Array.isArray(raw['items'])) return null;
  const countsRec = asRecord(raw['counts']);
  if (typeof countsRec['all'] !== 'number') return null;
  const availability = parseSourceAvailabilityList(raw['availability'], cleanManager);
  if (availability === null) return null;

  const items: HarmonyIntegrationItem[] = [];
  for (const entry of raw['items'] as Object[]) {
    const rec = asRecord(entry);
    const refRec = asRecord(rec['ref']);
    const refManager = str(refRec, 'manager').trim();
    if (cleanManager && refManager && refManager !== cleanManager) {
      return null;
    }
    const parsed = parseItem(entry, cleanManager);
    if (parsed) items.push(parsed);
  }

  return {
    items,
    counts: {
      all: num(countsRec, 'all', items.length),
      channels: num(countsRec, 'channels', 0),
      data: num(countsRec, 'data', 0),
      tools: num(countsRec, 'tools', 0)
    },
    availability
  };
}

export function parseHarmonyIntegrationDetail(
  raw: Record<string, Object>,
  expectedManager: string = '',
  requestedKind: string = '',
  requestedId: string = ''
): HarmonyIntegrationDetail | null {
  const cleanManager = (expectedManager || '').trim();
  if (!Array.isArray(raw['sections'])) return null;
  const item = parseItem(raw['item'], cleanManager);
  if (!item) return null;
  const availability = parseSourceAvailabilityList(raw['availability'], cleanManager);
  if (availability === null) return null;

  const sections: HarmonyIntegrationSection[] = [];
  for (const entry of raw['sections'] as Object[]) {
    const rec = asRecord(entry);
    const kind = str(rec, 'kind').trim();
    const edit = str(rec, 'edit').trim();
    const ref = parseRef(rec['ref'], cleanManager);
    const av = parseAvailability(rec['availability']);
    if (!ref || !av || !VALID_SECTION_KINDS.includes(kind) || !VALID_SECTION_EDITS.includes(edit)) continue;
    const groups: HarmonyIntegrationConfigGroup[] = [];
    if (Array.isArray(rec['configuration_groups'])) {
      for (const g of rec['configuration_groups'] as Object[]) {
        if (typeof g === 'string' && VALID_CONFIG_GROUPS.includes(g) && !groups.includes(g as HarmonyIntegrationConfigGroup)) {
          groups.push(g as HarmonyIntegrationConfigGroup);
        }
      }
    }
    sections.push({
      kind: kind as HarmonyIntegrationSectionKind,
      ref,
      availability: av,
      edit: edit as HarmonyIntegrationSectionEdit,
      configuration_groups: groups,
      credentials_read_only: bool(rec, 'credentials_read_only', false)
    });
  }

  if (requestedKind && requestedId) {
    const matchesItem = item.ref.kind === requestedKind && item.ref.id === requestedId;
    const matchesSection = sections.some((s: HarmonyIntegrationSection) => s.ref.kind === requestedKind && s.ref.id === requestedId);
    if (!matchesItem && !matchesSection) return null;
  }

  return { item, sections, availability };
}

export function filterHarmonyIntegrationItems(
  items: readonly HarmonyIntegrationItem[],
  filter: HarmonyIntegrationFilterKey,
  query: string = ''
): HarmonyIntegrationItem[] {
  const q = (query || '').trim().toLowerCase();
  const out: HarmonyIntegrationItem[] = [];
  for (const item of items) {
    if (filter !== 'all' && !item.capabilities.includes(filter)) continue;
    if (q) {
      const hay = (item.name + ' ' + item.ref.id + ' ' + item.ref.kind + ' ' + item.origin + ' ' + item.capabilities.join(' ')).toLowerCase();
      if (!hay.includes(q)) continue;
    }
    out.push(item);
  }
  return out;
}

export function degradedHarmonyIntegrationSources(
  availability: readonly HarmonyIntegrationSourceStatus[]
): HarmonyIntegrationSourceStatus[] {
  return availability.filter((s: HarmonyIntegrationSourceStatus) => s.availability.state !== 'available');
}

export function countForIntegrationFilter(
  counts: HarmonyIntegrationCounts,
  filter: HarmonyIntegrationFilterKey
): number {
  switch (filter) {
    case 'channels': return counts.channels;
    case 'data': return counts.data;
    case 'tools': return counts.tools;
    default: return counts.all;
  }
}

export function countDeduplicatedIntegrations(
  items: readonly HarmonyIntegrationItem[],
  filter: HarmonyIntegrationFilterKey
): number {
  if (filter === 'all') return items.length;
  return items.filter((item: HarmonyIntegrationItem) => item.capabilities.includes(filter)).length;
}

export function integrationLegacyTargetForRef(ref: HarmonyIntegrationRef): HarmonyLegacyTargetRoute {
  if (ref.kind === 'extension') return { page: 'extension_detail', id: ref.id };
  if (ref.kind === 'channel') return { page: 'channel_detail', id: ref.id };
  if (ref.kind === 'connector') return { page: 'connector_detail', id: ref.id };
  if (ref.kind === 'subscription' || ref.kind === 'push_source') return { page: 'phone_inbox_sources', id: ref.id };
  return { page: '', id: ref.id };
}

export function integrationStateLabelKey(state: HarmonyIntegrationState): string {
  switch (state) {
    case 'available': return 'integrations_v2_state_available';
    case 'module_off': return 'integrations_v2_state_module_off';
    case 'needs_setup': return 'integrations_v2_state_needs_setup';
    case 'disabled': return 'integrations_v2_state_disabled';
    case 'read_only': return 'integrations_v2_state_read_only';
    default: return 'integrations_v2_state_unavailable';
  }
}

export function integrationSectionLabelKey(kind: HarmonyIntegrationSectionKind): string {
  switch (kind) {
    case 'connection': return 'integrations_v2_section_connection';
    case 'conversation_and_push': return 'integrations_v2_section_conversation_and_push';
    case 'inbox_and_sync': return 'integrations_v2_section_inbox_and_sync';
    case 'external_sources': return 'integrations_v2_section_external_sources';
    case 'extension_configuration': return 'integrations_v2_section_extension_configuration';
    case 'information_access': return 'integrations_v2_section_information_access';
    case 'lifecycle': return 'integrations_v2_section_lifecycle';
  }
}

export function isSettingsMovedConflict(status: number, code: string): boolean {
  if (status !== 409) return false;
  const clean = (code || '').trim();
  return clean === 'settings_moved' || clean === 'extension_trust_moved' || clean === 'configuration_conflict';
}

export function parseSettingsMovedConflict(
  resourceKind: HarmonyConflictResourceKind,
  resourceId: string,
  status: number,
  code: string,
  rawBody: string,
  fallbackMessage: string = ''
): HarmonySettingsConflict | null {
  if (!isSettingsMovedConflict(status, code)) return null;
  let parsed: Record<string, Object> = {};
  if (rawBody && rawBody.trim()) {
    try {
      const obj = JSON.parse(rawBody) as Object;
      if (obj && typeof obj === 'object' && !Array.isArray(obj)) {
        parsed = obj as Record<string, Object>;
      }
    } catch (_) {
      parsed = {};
    }
  }
  const current = asRecord(parsed['current']);
  const currentRevision = str(current, 'revision').trim();
  const rawConfig = current['config'];
  const currentConfig: Record<string, Object> | undefined =
    rawConfig && typeof rawConfig === 'object' && !Array.isArray(rawConfig)
      ? (rawConfig as Record<string, Object>)
      : undefined;
  const currentTrust = str(current, 'trust').trim();
  const currentCategories: string[] = [];
  if (Array.isArray(current['categories'])) {
    for (const item of current['categories'] as Object[]) {
      if (typeof item === 'string' && item.trim()) currentCategories.push(item.trim());
    }
  }
  const message = str(parsed, 'error') || str(parsed, 'message') || fallbackMessage;
  return {
    resourceKind,
    resourceId,
    code: (code || '').trim() || 'settings_moved',
    message,
    currentRevision,
    currentConfig,
    currentTrust,
    currentCategories
  };
}

export function buildExtensionConfigPutBody(
  config: Record<string, Object>,
  expectedRevision?: string
): Record<string, Object> {
  const body: Record<string, Object> = {};
  body['config'] = config;
  const rev = (expectedRevision || '').trim();
  if (rev) body['expected_revision'] = rev;
  return body;
}

export function buildChannelPutBody(
  fields: Record<string, Object>,
  expectedRevision?: string
): Record<string, Object> {
  const body: Record<string, Object> = {};
  const keys = Object.keys(fields);
  for (const key of keys) {
    body[key] = fields[key];
  }
  const rev = (expectedRevision || '').trim();
  if (rev) body['expected_revision'] = rev;
  return body;
}

export function buildExtensionTrustPutBodyWithRevision(
  trust: string,
  categories: readonly string[],
  expectedRevision?: string
): Record<string, Object> {
  const body: Record<string, Object> = {};
  body['trust'] = trust;
  body['categories'] = categories.slice();
  const rev = (expectedRevision || '').trim();
  if (rev) body['expected_revision'] = rev;
  return body;
}

/**
 * Resolves the hosting extension ID for a `/api/v1/connectors` item, falling back to
 * the connector's own `id` for older hubs that omit `extension_id` (#24928 / #25492).
 */
export function connectorHostingExtensionId(connector: {
  readonly id: string;
  readonly extensionId?: string;
  readonly extension_id?: string;
}): string {
  const explicit = (connector.extensionId || connector.extension_id || '').trim();
  return explicit || (connector.id || '').trim();
}

export function parseHubConnectorsResponse(
  raw: Record<string, Object> | undefined | null,
  expectedManager: string = ''
): LegacyHubConnector[] {
  if (!raw) return [];
  const list = Array.isArray(raw['connectors']) ? (raw['connectors'] as Object[]) : [];
  const cleanManager = (expectedManager || '').trim();
  const out: LegacyHubConnector[] = [];
  for (const entry of list) {
    const rec = asRecord(entry);
    const id = str(rec, 'id').trim();
    if (!id) continue;
    const manager = str(rec, 'manager').trim();
    if (cleanManager && manager && manager !== cleanManager) continue;
    out.push({
      id,
      name: str(rec, 'name') || id,
      description: str(rec, 'description'),
      connected: bool(rec, 'connected', false),
      configured: bool(rec, 'configured', false),
      extensionId: str(rec, 'extension_id').trim(),
      manager,
      hasInbox: rec['inbox'] !== undefined && rec['inbox'] !== null
    });
  }
  return out;
}

export function deduplicateStandaloneConnectors(
  connectors: readonly LegacyHubConnector[],
  installedExtensionIds: readonly string[]
): LegacyHubConnector[] {
  const installed = new Set<string>(
    installedExtensionIds.map((id: string) => (id || '').trim()).filter((id: string) => !!id)
  );
  return connectors.filter((c: LegacyHubConnector) => !installed.has(connectorHostingExtensionId(c)));
}

export function connectorsHostedByExtension(
  connectors: readonly LegacyHubConnector[],
  extensionId: string,
  declaredIds: readonly string[] = []
): LegacyHubConnector[] {
  const cleanExt = (extensionId || '').trim();
  if (!cleanExt) return [];
  const seen = new Set<string>();
  const out: LegacyHubConnector[] = [];
  for (const id of declaredIds) {
    const cleanId = (id || '').trim();
    if (!cleanId) continue;
    const match = connectors.find((c: LegacyHubConnector) =>
      c.id === cleanId &&
      (!c.extensionId || c.extensionId === cleanExt)
    );
    if (match && !seen.has(match.id)) {
      seen.add(match.id);
      out.push(match);
    }
  }
  for (const c of connectors) {
    if (connectorHostingExtensionId(c) === cleanExt && !seen.has(c.id)) {
      seen.add(c.id);
      out.push(c);
    }
  }
  return out;
}

export function deduplicateCatalogWithHostedConnectors(
  items: readonly HarmonyIntegrationItem[],
  installedExtensionIds: readonly string[]
): HarmonyIntegrationItem[] {
  const installed = new Set<string>(
    installedExtensionIds.map((id: string) => (id || '').trim()).filter((id: string) => !!id)
  );
  for (const item of items) {
    if (item.ref.kind === 'extension' && item.ref.id) installed.add(item.ref.id);
  }
  return items.filter((item: HarmonyIntegrationItem) => {
    if (item.ref.kind !== 'connector') return true;
    const hostId = (item.extension_id || '').trim() || item.ref.id;
    return !installed.has(hostId);
  });
}
