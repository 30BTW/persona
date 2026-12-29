import { util } from '@kit.ArkTS';
import type { ClientModel } from './ClientModel';
import { Wire } from './Wire';
import {
  DEFAULT_HEALTH_HISTORY_LIMIT,
  appendUniqueHealthHistoryRows,
  countHealthHistoryNdjsonLines,
  healthHistoryExportPath,
  healthHistoryHeaders,
  healthHistoryPath,
  normalizeHealthHistoryPage,
  parseHealthHistoryExportFilename,
  readResponseHeaderCaseInsensitive
} from '../core/HealthHistory';
import type {
  HealthHistoryDataset,
  HealthHistoryExportResult,
  HealthHistoryQuery,
  HealthHistoryRow
} from '../core/HealthHistory';

const HEALTH_HISTORY_EXPORT_TIMEOUT_MS: number = 60000;
const HEALTH_HISTORY_EXPORT_MAX_BYTES: number = 32 * 1024 * 1024;

/**
 * Stateful host-owned permanent Health read-only history & export model (#41710).
 *
 * Reads `/api/v1/assistant/health/history/{intake,strength,samples}` and `/export` directly
 * from the Hub with strict Manager / `mid` isolation and zero dependency on whether the
 * Health extension or built-in Health module is enabled.
 */
@ObservedV2
export class HealthHistoryModel {
  @Trace dataset: HealthHistoryDataset = 'intake';
  @Trace rows: HealthHistoryRow[] = [];
  @Trace nextCursor: string = '0';
  @Trace hasMore: boolean = false;
  @Trace highWater: string = '';
  @Trace loading: boolean = false;
  @Trace loadingMore: boolean = false;
  @Trace exporting: boolean = false;
  @Trace error: string = '';
  @Trace loadMoreError: string = '';
  @Trace exportError: string = '';
  @Trace lastExportFilename: string = '';
  @Trace lastExportRecordCount: number = 0;
  @Trace boundManager: string = '';
  @Trace boundMachineId: string = '';

  private client: ClientModel | undefined;
  private boundScope: string = '';
  private boundDefaultManager: string = '';
  private readSeq: number = 0;
  private exportSeq: number = 0;

  /**
   * Binds this model to a `ClientModel` and optional explicit `manager` / `machineId` scope.
   * Changing the Hub scope, explicit manager, default manager, or `mid` clears previous rows
   * and invalidates any in-flight read or export so data never leaks across owners.
   */
  bind(client: ClientModel, manager: string = '', machineId: string = '', defaultManager: string = ''): boolean {
    const scope = client.scope();
    const cleanManager = manager.trim();
    const cleanMachine = machineId.trim();
    const cleanDefault = defaultManager.trim() || client.rosterDefaultId || '';
    const changed = this.client !== client ||
      this.boundScope !== scope ||
      this.boundManager !== cleanManager ||
      this.boundMachineId !== cleanMachine ||
      this.boundDefaultManager !== cleanDefault;
    if (!changed) return false;
    this.readSeq++;
    this.exportSeq++;
    this.client = client;
    this.boundScope = scope;
    this.boundManager = cleanManager;
    this.boundMachineId = cleanMachine;
    this.boundDefaultManager = cleanDefault;
    this.resetData();
    return true;
  }

  async open(client: ClientModel, manager: string = '', machineId: string = '', defaultManager: string = ''): Promise<void> {
    this.bind(client, manager, machineId, defaultManager);
    await this.refresh();
  }

  dispose(): void {
    this.readSeq++;
    this.exportSeq++;
    this.client = undefined;
    this.boundScope = '';
    this.boundManager = '';
    this.boundMachineId = '';
    this.boundDefaultManager = '';
    this.resetData();
  }

  private resetData(): void {
    this.rows = [];
    this.nextCursor = '0';
    this.hasMore = false;
    this.highWater = '';
    this.loading = false;
    this.loadingMore = false;
    this.exporting = false;
    this.error = '';
    this.loadMoreError = '';
    this.exportError = '';
    this.lastExportFilename = '';
    this.lastExportRecordCount = 0;
  }

  private sameBinding(
    client: ClientModel,
    scope: string,
    manager: string,
    machineId: string,
    defaultManager: string
  ): boolean {
    return this.client === client &&
      this.boundScope === scope &&
      this.boundManager === manager &&
      this.boundMachineId === machineId &&
      this.boundDefaultManager === defaultManager;
  }

  private sameOwner(
    client: ClientModel,
    scope: string,
    manager: string,
    machineId: string,
    defaultManager: string
  ): boolean {
    return this.sameBinding(client, scope, manager, machineId, defaultManager) &&
      !client.demo &&
      client.scope() === scope;
  }

  private current(
    client: ClientModel,
    generation: number,
    scope: string,
    manager: string,
    machineId: string,
    defaultManager: string
  ): boolean {
    return this.sameOwner(client, scope, manager, machineId, defaultManager) &&
      client.connected &&
      client.owns(generation, scope);
  }

  private effectiveHeaders(): Record<string, string> {
    return healthHistoryHeaders(this.boundManager, this.boundDefaultManager);
  }

  async selectDataset(next: HealthHistoryDataset): Promise<void> {
    if (this.dataset === next && (this.rows.length > 0 || this.loading)) return;
    this.dataset = next;
    this.exportSeq++;
    this.exporting = false;
    this.exportError = '';
    await this.refresh();
  }

  async refresh(limit: number = DEFAULT_HEALTH_HISTORY_LIMIT, types?: readonly string[]): Promise<void> {
    const client = this.client;
    const seq = ++this.readSeq;
    const target = this.dataset;
    this.rows = [];
    this.nextCursor = '0';
    this.hasMore = false;
    this.highWater = '';
    this.loadingMore = false;
    this.loadMoreError = '';
    this.error = '';

    if (!client || client.demo) {
      this.loading = false;
      return;
    }
    if (!client.connected) {
      this.loading = false;
      this.error = 'offline';
      return;
    }

    const generation = client.connectionGeneration();
    const scope = client.scope();
    const manager = this.boundManager;
    const machineId = this.boundMachineId;
    const defaultManager = this.boundDefaultManager;
    const query: HealthHistoryQuery = { limit, types };
    const path = healthHistoryPath(target, query);
    const headers = this.effectiveHeaders();
    const admit = (): boolean =>
      seq === this.readSeq && target === this.dataset &&
      this.current(client, generation, scope, manager, machineId, defaultManager);

    this.loading = true;
    try {
      const raw = await client.repo().call(path, 'GET', {}, '', admit, false, undefined, false, undefined, headers);
      if (!admit()) {
        if (seq === this.readSeq && target === this.dataset &&
          this.sameOwner(client, scope, manager, machineId, defaultManager) && !client.connected) {
          this.error = 'offline';
        }
        return;
      }
      const page = normalizeHealthHistoryPage(target, raw);
      this.rows = page.changes;
      this.nextCursor = page.next;
      this.hasMore = page.has_more;
      this.highWater = page.high_water || '';
      this.error = '';
    } catch (failure) {
      if (seq !== this.readSeq || target !== this.dataset ||
        !this.sameOwner(client, scope, manager, machineId, defaultManager)) {
        return;
      }
      if (!client.connected) {
        this.error = 'offline';
        return;
      }
      if (!client.owns(generation, scope)) {
        return;
      }
      this.error = this.errorCode(failure as Error);
    } finally {
      if (seq === this.readSeq && this.sameBinding(client, scope, manager, machineId, defaultManager)) {
        this.loading = false;
      }
    }
  }

  async loadMore(limit: number = DEFAULT_HEALTH_HISTORY_LIMIT, types?: readonly string[]): Promise<void> {
    const client = this.client;
    if (!client || client.demo || !client.connected || this.loading || this.loadingMore || !this.hasMore) {
      return;
    }
    const seq = ++this.readSeq;
    const target = this.dataset;
    const after = this.nextCursor;
    const generation = client.connectionGeneration();
    const scope = client.scope();
    const manager = this.boundManager;
    const machineId = this.boundMachineId;
    const defaultManager = this.boundDefaultManager;
    const path = healthHistoryPath(target, { after, limit, types });
    const headers = this.effectiveHeaders();
    const admit = (): boolean =>
      seq === this.readSeq && target === this.dataset &&
      this.current(client, generation, scope, manager, machineId, defaultManager);

    this.loadingMore = true;
    this.loadMoreError = '';
    try {
      const raw = await client.repo().call(path, 'GET', {}, '', admit, false, undefined, false, undefined, headers);
      if (!admit()) {
        if (seq === this.readSeq && target === this.dataset &&
          this.sameOwner(client, scope, manager, machineId, defaultManager) && !client.connected) {
          this.loadMoreError = 'offline';
        }
        return;
      }
      const page = normalizeHealthHistoryPage(target, raw, after);
      this.rows = appendUniqueHealthHistoryRows(target, this.rows, page.changes);
      this.nextCursor = page.next;
      this.hasMore = page.has_more;
      if (page.high_water) this.highWater = page.high_water;
      this.loadMoreError = '';
    } catch (failure) {
      if (seq !== this.readSeq || target !== this.dataset ||
        !this.sameOwner(client, scope, manager, machineId, defaultManager)) {
        return;
      }
      if (!client.connected) {
        this.loadMoreError = 'offline';
        return;
      }
      if (!client.owns(generation, scope)) {
        return;
      }
      this.loadMoreError = this.errorCode(failure as Error);
    } finally {
      if (seq === this.readSeq && this.sameBinding(client, scope, manager, machineId, defaultManager)) {
        this.loadingMore = false;
      }
    }
  }

  async exportDataset(
    dataset: HealthHistoryDataset = this.dataset,
    query?: HealthHistoryQuery
  ): Promise<HealthHistoryExportResult | undefined> {
    const client = this.client;
    if (!client || client.demo) return undefined;
    if (!client.connected) {
      this.exportError = 'offline';
      return undefined;
    }
    const seq = ++this.exportSeq;
    const generation = client.connectionGeneration();
    const scope = client.scope();
    const manager = this.boundManager;
    const machineId = this.boundMachineId;
    const defaultManager = this.boundDefaultManager;
    const path = healthHistoryExportPath(dataset, query);
    const headers = this.effectiveHeaders();

    this.exporting = true;
    this.exportError = '';
    try {
      const transport = client.repo().transport;
      let ndjson = '';
      let responseHeaders: Record<string, string> = {};
      if (typeof transport.requestBytes === 'function') {
        const res = await transport.requestBytes(
          path, 'GET', undefined, 'application/octet-stream', '',
          HEALTH_HISTORY_EXPORT_MAX_BYTES, HEALTH_HISTORY_EXPORT_MAX_BYTES, undefined, headers
        );
        ndjson = util.TextDecoder.create('utf-8', { fatal: false }).decodeToString(new Uint8Array(res.data));
        responseHeaders = res.headers || {};
      } else if (typeof transport.requestWithResponse === 'function') {
        const res = await transport.requestWithResponse(
          path, 'GET', '', '', false, HEALTH_HISTORY_EXPORT_TIMEOUT_MS, headers
        );
        ndjson = res.body;
        responseHeaders = res.headers || {};
      } else {
        ndjson = await transport.request(path, 'GET', '', '', undefined, HEALTH_HISTORY_EXPORT_TIMEOUT_MS, headers);
      }
      if (seq !== this.exportSeq || !this.current(client, generation, scope, manager, machineId, defaultManager)) {
        if (seq === this.exportSeq &&
          this.sameOwner(client, scope, manager, machineId, defaultManager) && !client.connected) {
          this.exportError = 'offline';
        }
        return undefined;
      }
      const disposition = readResponseHeaderCaseInsensitive(responseHeaders, 'content-disposition');
      const filename = parseHealthHistoryExportFilename(disposition, dataset);
      const recordCount = countHealthHistoryNdjsonLines(ndjson);
      const bytes = new util.TextEncoder().encodeInto(ndjson).length;
      this.lastExportFilename = filename;
      this.lastExportRecordCount = recordCount;
      this.exportError = '';
      return { dataset, filename, ndjson, recordCount, bytes };
    } catch (failure) {
      if (seq !== this.exportSeq || !this.sameOwner(client, scope, manager, machineId, defaultManager)) {
        return undefined;
      }
      if (!client.connected) {
        this.exportError = 'offline';
        return undefined;
      }
      if (!client.owns(generation, scope)) {
        return undefined;
      }
      this.exportError = this.errorCode(failure as Error);
      return undefined;
    } finally {
      if (seq === this.exportSeq && this.sameBinding(client, scope, manager, machineId, defaultManager)) {
        this.exporting = false;
      }
    }
  }

  private errorCode(error: Error): string {
    const data = error as Object as Record<string, Object>;
    const status = Wire.number(data, 'status');
    if (status === 401 || status === 403) return 'permission_denied';
    if (status === 404 || status === 501) return 'health_history_unsupported';
    if (status === 503) return 'health_history_unavailable';
    if (error.message === 'offline' || error.message === 'permission_denied') return error.message;
    return 'health_history_load_failed';
  }
}
