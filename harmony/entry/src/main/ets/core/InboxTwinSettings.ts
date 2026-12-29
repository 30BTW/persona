/**
 * Pure TypeScript Inbox AI Twin settings models, field-presence parser, strict single-field
 * patch builder, missing-computer detector, error classifier, and route helpers.
 *
 * Mirrors Apple `InboxTwinSettingsModel.swift` (#46884) and Server
 * `server/internal/extmgr/inbox_twin_settings.go` (#46030).
 * Zero ArkUI / `@kit.*` imports so Node host unit tests import and exercise it directly.
 */

export const INBOX_TWIN_SETTINGS_PAGE: string = 'inbox_twin';
export const INBOX_TWIN_SETTINGS_PATH: string = '/api/v1/settings/inbox-twin';
export const INBOX_TWIN_MACHINES_PATH: string = '/api/v1/machines';
export const INBOX_TWIN_READ_ONLY_CODE: string = 'inbox_twin_read_only';

export interface InboxTwinSettings {
  readonly enabled: boolean;
  readonly auto_start_agent?: boolean;
  readonly machine?: string;
  readonly writable?: boolean;
  readonly hasAutoStartAgent: boolean;
  readonly hasMachine: boolean;
  readonly hasWritable: boolean;
}

export interface InboxTwinEnabledPatch {
  readonly kind: 'enabled';
  readonly value: boolean;
}

export interface InboxTwinAutoStartPatch {
  readonly kind: 'auto_start_agent';
  readonly value: boolean;
}

export interface InboxTwinMachinePatch {
  readonly kind: 'machine';
  readonly value: string;
}

export type InboxTwinPatch =
  | InboxTwinEnabledPatch
  | InboxTwinAutoStartPatch
  | InboxTwinMachinePatch;

export interface InboxTwinMachineSummary {
  readonly id: string;
  readonly name: string;
  readonly online: boolean;
}

export type InboxTwinErrorKind = 'unsupported' | 'read_only' | 'save_failed' | 'load_failed';

export interface InboxTwinErrorClassification {
  readonly kind: InboxTwinErrorKind;
  readonly messageKey: string;
  readonly revert: boolean;
  readonly markReadOnly: boolean;
  readonly unsupported: boolean;
}

function hasOwnField(raw: Record<string, Object>, key: string): boolean {
  return Object.keys(raw).includes(key);
}

/**
 * Parses a `GET` or `PUT /api/v1/settings/inbox-twin` JSON payload while preserving exact
 * field presence (`hasAutoStartAgent`, `hasMachine`, `hasWritable`) for older-hub compatibility.
 */
export function parseInboxTwinSettings(
  raw: Record<string, Object> | null | undefined
): InboxTwinSettings | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  if (!hasOwnField(raw, 'enabled') || typeof raw['enabled'] !== 'boolean') return null;

  const hasAutoStartAgent = hasOwnField(raw, 'auto_start_agent') && typeof raw['auto_start_agent'] === 'boolean';
  const hasMachine = hasOwnField(raw, 'machine') && typeof raw['machine'] === 'string';
  const hasWritable = hasOwnField(raw, 'writable') && typeof raw['writable'] === 'boolean';

  return {
    enabled: raw['enabled'] === true,
    auto_start_agent: hasAutoStartAgent ? (raw['auto_start_agent'] === true) : undefined,
    machine: hasMachine ? (raw['machine'] as string) : undefined,
    writable: hasWritable ? (raw['writable'] === true) : undefined,
    hasAutoStartAgent,
    hasMachine,
    hasWritable
  };
}

/**
 * Fail-closed writability check matching Apple `settings.writable == true`:
 * omitting `writable` on an older hub keeps controls read-only.
 */
export function isInboxTwinWritable(settings: InboxTwinSettings | null | undefined): boolean {
  return !!settings && settings.hasWritable && settings.writable === true;
}

/**
 * Builds a strict single-field `PUT /api/v1/settings/inbox-twin` JSON body.
 * Server decodes with `DisallowUnknownFields()` and rejects empty or unknown keys.
 */
export function buildInboxTwinPatch(patch: InboxTwinPatch): Record<string, Object> {
  const payload: Record<string, Object> = {};
  if (patch.kind === 'enabled') {
    payload['enabled'] = patch.value === true;
  } else if (patch.kind === 'auto_start_agent') {
    payload['auto_start_agent'] = patch.value === true;
  } else {
    payload['machine'] = patch.value;
  }
  return payload;
}

/**
 * Computes the next optimistic `InboxTwinSettings` state for a patch, or `null` when
 * the change is disallowed (read-only, unsupported field, auto-start while AI twin is off)
 * or a no-op.
 */
export function applyInboxTwinPatchOptimistically(
  current: InboxTwinSettings | null | undefined,
  patch: InboxTwinPatch
): InboxTwinSettings | null {
  if (!current || !isInboxTwinWritable(current)) return null;
  if (patch.kind === 'enabled') {
    if (current.enabled === patch.value) return null;
    return {
      enabled: patch.value,
      auto_start_agent: current.auto_start_agent,
      machine: current.machine,
      writable: current.writable,
      hasAutoStartAgent: current.hasAutoStartAgent,
      hasMachine: current.hasMachine,
      hasWritable: current.hasWritable
    };
  }
  if (patch.kind === 'auto_start_agent') {
    if (!current.enabled || !current.hasAutoStartAgent || current.auto_start_agent === patch.value) {
      return null;
    }
    return {
      enabled: current.enabled,
      auto_start_agent: patch.value,
      machine: current.machine,
      writable: current.writable,
      hasAutoStartAgent: current.hasAutoStartAgent,
      hasMachine: current.hasMachine,
      hasWritable: current.hasWritable
    };
  }
  if (!current.hasMachine || current.machine === patch.value) return null;
  return {
    enabled: current.enabled,
    auto_start_agent: current.auto_start_agent,
    machine: patch.value,
    writable: current.writable,
    hasAutoStartAgent: current.hasAutoStartAgent,
    hasMachine: current.hasMachine,
    hasWritable: current.hasWritable
  };
}

/** Returns a copy of `settings` downgraded to read-only (`writable: false`). */
export function withInboxTwinReadOnly(settings: InboxTwinSettings): InboxTwinSettings {
  return {
    enabled: settings.enabled,
    auto_start_agent: settings.auto_start_agent,
    machine: settings.machine,
    writable: false,
    hasAutoStartAgent: settings.hasAutoStartAgent,
    hasMachine: settings.hasMachine,
    hasWritable: true
  };
}

/**
 * Returns the configured machine ID when it is non-empty and absent from the assistant's
 * known machines list so the UI can display it as a disabled checked row while keeping
 * "Follow assistant default" (`""`) and all known computers selectable.
 */
export function findMissingTwinMachine(
  machineId: string | undefined,
  machines: readonly InboxTwinMachineSummary[]
): string | null {
  if (typeof machineId !== 'string' || machineId.length === 0) return null;
  for (let i = 0; i < machines.length; i++) {
    if (machines[i].id === machineId) return null;
  }
  return machineId;
}

/** Formats a known assistant-scoped computer row label (`${name || id} · Online/Offline`). */
export function formatTwinMachineLabel(
  machine: InboxTwinMachineSummary,
  onlineLabel: string,
  offlineLabel: string
): string {
  const displayName = (machine.name || '').trim() || machine.id;
  return displayName + ' · ' + (machine.online ? onlineLabel : offlineLabel);
}

/**
 * Parses a merged `GET /api/v1/machines` response into deduplicated `InboxTwinMachineSummary`
 * entries scoped to `targetManager`, matching `HubRepository.ets` merged-fleet filtering
 * (rows omitting `manager` belong to `defaultManager`; foreign-manager rows are excluded
 * before ID deduplication) and `machineOnline()` semantics (`state !== 'offline' && online !== false`).
 */
export function parseInboxTwinMachinesResponse(
  raw: Record<string, Object> | null | undefined,
  targetManager: string = '',
  defaultManager: string = ''
): InboxTwinMachineSummary[] {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return [];
  const rows = raw['machines'];
  if (!Array.isArray(rows)) return [];
  const cleanTarget = (targetManager || '').trim();
  const cleanDefault = (defaultManager || '').trim();
  const effectiveTarget = cleanTarget || cleanDefault;
  const out: InboxTwinMachineSummary[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < (rows as Object[]).length; i++) {
    const entry = (rows as Object[])[i];
    if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
    const rec = entry as Record<string, Object>;
    const rowManager = hasOwnField(rec, 'manager')
      ? (typeof rec['manager'] === 'string' ? (rec['manager'] as string).trim() : '')
      : cleanDefault;
    if (rowManager !== effectiveTarget) continue;
    const rawId = rec['id'];
    const id = typeof rawId === 'string' ? rawId.trim() : '';
    if (!id || seen.has(id)) continue;
    seen.add(id);
    const rawName = typeof rec['name'] === 'string'
      ? (rec['name'] as string).trim()
      : typeof rec['title'] === 'string'
        ? (rec['title'] as string).trim()
        : '';
    const state = typeof rec['state'] === 'string' ? (rec['state'] as string).trim() : '';
    const onlineFlag = typeof rec['online'] === 'boolean' ? (rec['online'] as boolean) : true;
    out.push({
      id,
      name: rawName || id,
      online: state !== 'offline' && onlineFlag
    });
  }
  return out;
}

/** Extracts an error code from a transport error or JSON response body when present. */
export function extractInboxTwinErrorCode(code: string = '', rawBody: string = ''): string {
  const cleanCode = (code || '').trim();
  if (cleanCode && cleanCode !== 'http_error' && cleanCode !== 'request_failed') {
    return cleanCode;
  }
  const cleanBody = (rawBody || '').trim();
  if (cleanBody.startsWith('{')) {
    try {
      const parsed = JSON.parse(cleanBody) as Record<string, Object>;
      if (parsed && typeof parsed === 'object' && typeof parsed['code'] === 'string') {
        const bodyCode = (parsed['code'] as string).trim();
        if (bodyCode) return bodyCode;
      }
    } catch (_) {
      return cleanCode;
    }
  }
  return cleanCode;
}

/**
 * Classifies `GET` and `PUT /api/v1/settings/inbox-twin` failures:
 * - `GET` 404/405 -> `unsupported` (`inbox_twin_unsupported`)
 * - `GET` other -> `load_failed` (`inbox_twin_load_failed`)
 * - `PUT` 404/405 or 503 with `code === 'inbox_twin_read_only'` -> `read_only` (revert + mark read-only + `inbox_twin_save_failed`)
 * - `PUT` 400/403/503/network -> `save_failed` (revert + `inbox_twin_save_failed`)
 */
export function classifyInboxTwinError(
  method: 'GET' | 'PUT',
  status: number,
  code: string = ''
): InboxTwinErrorClassification {
  const cleanCode = (code || '').trim();
  if (method === 'GET') {
    if (status === 404 || status === 405) {
      return {
        kind: 'unsupported',
        messageKey: 'inbox_twin_unsupported',
        revert: false,
        markReadOnly: false,
        unsupported: true
      };
    }
    return {
      kind: 'load_failed',
      messageKey: 'inbox_twin_load_failed',
      revert: false,
      markReadOnly: false,
      unsupported: false
    };
  }

  if (status === 404 || status === 405 || (status === 503 && cleanCode === INBOX_TWIN_READ_ONLY_CODE)) {
    return {
      kind: 'read_only',
      messageKey: 'inbox_twin_save_failed',
      revert: true,
      markReadOnly: true,
      unsupported: false
    };
  }
  return {
    kind: 'save_failed',
    messageKey: 'inbox_twin_save_failed',
    revert: true,
    markReadOnly: false,
    unsupported: false
  };
}

/** Formats the Harmony settings route string for Inbox AI Twin, preserving an optional manager override. */
export function formatInboxTwinSettingsRoute(manager?: string): string {
  const clean = (manager || '').trim();
  if (!clean) return INBOX_TWIN_SETTINGS_PAGE;
  return INBOX_TWIN_SETTINGS_PAGE + '?manager=' + encodeURIComponent(clean);
}

/** Returns true when `page` targets the Inbox AI Twin settings page (with or without `?manager=`). */
export function isInboxTwinSettingsRoute(page: string): boolean {
  const clean = (page || '').trim();
  return clean === INBOX_TWIN_SETTINGS_PAGE || clean.startsWith(INBOX_TWIN_SETTINGS_PAGE + '?');
}

/** Extracts an optional `manager` query parameter from an Inbox AI Twin settings route string. */
export function parseInboxTwinRouteManager(page: string): string {
  const clean = (page || '').trim();
  if (!clean.startsWith(INBOX_TWIN_SETTINGS_PAGE + '?')) return '';
  const query = clean.slice(INBOX_TWIN_SETTINGS_PAGE.length + 1);
  const parts = query.split('&');
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    const eq = part.indexOf('=');
    const key = eq >= 0 ? part.slice(0, eq) : part;
    if (key !== 'manager') continue;
    const rawVal = eq >= 0 ? part.slice(eq + 1) : '';
    try {
      return decodeURIComponent(rawVal.replace(/\+/g, '%20')).trim();
    } catch (_) {
      return rawVal.trim();
    }
  }
  return '';
}
