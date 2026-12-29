/**
 * Read-only Health protocol v1 coordination. The native adapter supplies bounded rows;
 * this module owns deterministic ordering, duplicate suppression, cursor monotonicity,
 * explicit snapshot timestamps and revocation cleanup.
 */

import {
  DeviceRelayError,
  HealthRelayCursorStore,
  compareHealthCursor,
  decodeHealthCursor,
  encodeHealthCursor,
  isRecord,
  parseHealthRelayQuery,
  relayError
} from './DeviceRelayProtocol';
import type {
  DeviceRelayOriginBinding,
  HealthCursorPosition,
  HealthRelayQuery
} from './DeviceRelayProtocol';

export interface HealthRelayRow {
  id: string;
  /** Record end for records/workouts, aggregate end for summaries, changed_at for changes. */
  endMs: number;
  source: string;
  value: Record<string, Object>;
}

export interface HealthRelayNativePage {
  rows: HealthRelayRow[];
  snapshotAtMs: number;
}

export interface HealthRelayCapabilities {
  permission: string;
  availability: string;
  types: Record<string, Object>[];
}

export interface HealthRelayDataSource {
  capabilities(): Promise<HealthRelayCapabilities>;
  read(query: HealthRelayQuery, isCancelled?: () => boolean): Promise<HealthRelayNativePage>;
}

/** Optional durable cache. Implementations must key entries by installation generation. */
export interface HealthRelayCache {
  remember(
    origin: DeviceRelayOriginBinding,
    query: HealthRelayQuery,
    rows: HealthRelayRow[],
    snapshotAtMs: number
  ): Promise<void>;
  clearInstallation(origin: DeviceRelayOriginBinding): Promise<void>;
  clearAccount(accountKey?: string, retiredBacking?: Object): Promise<void>;
}

function copyRecord(value: Record<string, Object>): Record<string, Object> {
  const copy: Record<string, Object> = {};
  for (const key of Object.keys(value)) copy[key] = value[key];
  return copy;
}

function errorCode(error: Object): string {
  if (error instanceof DeviceRelayError) return error.code;
  if (isRecord(error as Record<string, Object>)) {
    const code = (error as Record<string, Object>)['code'];
    if (typeof code === 'string') return code;
  }
  return '';
}

function asRelayError(error: Object): DeviceRelayError {
  if (error instanceof DeviceRelayError) return error;
  const code = errorCode(error);
  if (code === 'permission_denied' || code === 'permission_required' || code === 'unavailable' ||
    code === 'unsupported' || code === 'cursor_expired' || code === 'cancelled') {
    return relayError(code, 'health read is not available for this installation');
  }
  return relayError('unavailable', 'health read failed without claiming an empty result');
}

export class HealthRelayService {
  private readonly source: HealthRelayDataSource;
  private readonly cache: HealthRelayCache | undefined;
  private readonly now: () => number;
  private readonly cursors: HealthRelayCursorStore = new HealthRelayCursorStore();
  private accountEpoch: number = 0;
  private readonly installationEpochs: Map<string, number> = new Map<string, number>();

  constructor(source: HealthRelayDataSource, cache?: HealthRelayCache, now?: () => number) {
    this.source = source;
    this.cache = cache;
    this.now = now || ((): number => Date.now());
  }

  private installationEpochKey(origin: DeviceRelayOriginBinding): string {
    return origin.installation_id + '\u0000' + String(origin.installation_generation);
  }

  private isCallStale(
    accountEpoch: number,
    instKey: string,
    instEpoch: number,
    isCancelled?: () => boolean
  ): boolean {
    if (isCancelled && isCancelled()) return true;
    if (this.accountEpoch !== accountEpoch) return true;
    return (this.installationEpochs.get(instKey) ?? 0) !== instEpoch;
  }

  async handle(
    raw: Object | null | undefined,
    origin: DeviceRelayOriginBinding,
    isCancelled?: () => boolean
  ): Promise<Record<string, Object>> {
    const query = parseHealthRelayQuery(raw, this.now());
    const startAccountEpoch = this.accountEpoch;
    const instKey = this.installationEpochKey(origin);
    const startInstEpoch = this.installationEpochs.get(instKey) ?? 0;
    const checkActive = (): boolean => !this.isCallStale(startAccountEpoch, instKey, startInstEpoch, isCancelled);
    if (!checkActive()) throw relayError('cancelled', 'relay call cancelled');
    if (query.op === 'capabilities') return await this.capabilities(checkActive);

    const previous = query.cursor
      ? decodeHealthCursor(query.cursor, origin, query.queryKey)
      : { endMs: 0, id: '' };
    let nativePage: HealthRelayNativePage;
    try {
      nativePage = await this.source.read(query, () => !checkActive());
    } catch (error) {
      const relayFailure = asRelayError(error as Object);
      if (relayFailure.code === 'permission_denied' || relayFailure.code === 'permission_required') {
        await this.clearForRevocation(origin);
      }
      throw relayFailure;
    }
    if (!checkActive()) throw relayError('cancelled', 'relay call cancelled');

    const snapshotAtMs = Number.isSafeInteger(nativePage.snapshotAtMs) && nativePage.snapshotAtMs > 0
      ? nativePage.snapshotAtMs : this.now();
    const rows = this.normalizeRows(nativePage.rows);
    if (this.cache) {
      try {
        await this.cache.remember(origin, query, rows, snapshotAtMs);
      } catch (_) {
        // A cache write failure never changes the authoritative read or its snapshot time.
      }
      if (!checkActive()) throw relayError('cancelled', 'relay call cancelled');
    }

    // A fresh query without a cursor starts at the beginning of its requested window. The
    // stored high-water is still retained separately for monotonic change/cache bookkeeping.
    const forward = rows.filter((row: HealthRelayRow): boolean => compareHealthCursor(row, previous) > 0);
    const page = forward.slice(0, query.limit);
    const hasMore = forward.length > page.length;
    const stored = this.cursors.get(origin, query.queryKey);
    let highWater = stored;
    for (const row of rows) highWater = this.cursors.commit(origin, query.queryKey, highWater, row);

    const items: Record<string, Object>[] = [];
    for (let i = 0; i < page.length; i++) {
      const row = page[i];
      const item = copyRecord(row.value);
      if (query.op === 'changes') {
        // Each change carries a cursor bound to this exact installation and query shape.
        item['cursor'] = encodeHealthCursor(origin, query.queryKey, row);
      }
      items.push(item);
    }

    const response: Record<string, Object> = {
      protocol_version: 1,
      items: items,
      has_more: hasMore,
      snapshot_at: new Date(snapshotAtMs).toISOString()
    };
    if (hasMore && page.length > 0) {
      const last = page[page.length - 1];
      response['next_cursor'] = encodeHealthCursor(origin, query.queryKey, last);
    }
    // Keep the committed variable explicit: commit() above intentionally never returns a
    // lower position, even when every observed row is late or duplicated.
    void highWater;
    return response;
  }

  async clearInstallation(origin: DeviceRelayOriginBinding): Promise<void> {
    const key = this.installationEpochKey(origin);
    this.installationEpochs.set(key, (this.installationEpochs.get(key) ?? 0) + 1);
    this.cursors.clearInstallation(origin);
    if (this.cache) {
      try { await this.cache.clearInstallation(origin); } catch (_) { }
    }
  }

  async clearAccount(accountKey?: string, retiredBacking?: Object): Promise<void> {
    this.accountEpoch++;
    this.installationEpochs.clear();
    this.cursors.clearAccount();
    if (this.cache) {
      try { await this.cache.clearAccount(accountKey, retiredBacking); } catch (_) { }
    }
  }

  private async clearForRevocation(origin: DeviceRelayOriginBinding): Promise<void> {
    await this.clearInstallation(origin);
  }

  private async capabilities(checkActive: () => boolean): Promise<Record<string, Object>> {
    let capabilities: HealthRelayCapabilities;
    try {
      capabilities = await this.source.capabilities();
    } catch (error) {
      if (!checkActive()) throw relayError('cancelled', 'relay call cancelled');
      const failure = asRelayError(error as Object);
      if (failure.code !== 'unavailable') throw failure;
      capabilities = {
        permission: 'unknown',
        availability: 'unavailable',
        types: []
      };
    }
    if (!checkActive()) throw relayError('cancelled', 'relay call cancelled');
    return {
      protocol_version: 1,
      protocol_versions: [1],
      permission: capabilities.permission,
      availability: capabilities.availability,
      types: capabilities.types,
      snapshot_at: new Date(this.now()).toISOString()
    };
  }

  private normalizeRows(rows: HealthRelayRow[]): HealthRelayRow[] {
    const byId = new Map<string, HealthRelayRow>();
    for (const row of rows) {
      if (!row || !row.id || row.id.length > 256 ||
        !Number.isSafeInteger(row.endMs) || row.endMs <= 0 || !isRecord(row.value)) {
        throw relayError('unavailable', 'native health returned an invalid record');
      }
      const prior = byId.get(row.id);
      if (!prior || prior.endMs < row.endMs) byId.set(row.id, row);
    }
    const ordered = Array.from(byId.values());
    ordered.sort((a: HealthRelayRow, b: HealthRelayRow): number => compareHealthCursor(a, b));
    return ordered;
  }
}

/** Convenience for native adapters that need a monotonic position without a full page. */
export function nextMonotonicCursor(
  current: HealthCursorPosition,
  candidate: HealthCursorPosition
): HealthCursorPosition {
  return compareHealthCursor(candidate, current) > 0
    ? { endMs: candidate.endMs, id: candidate.id }
    : { endMs: current.endMs, id: current.id };
}
