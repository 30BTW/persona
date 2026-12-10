import { decodePublicPlacementLayout, decodePublicPlacementRead, publicPlacementAccess, publicPlacementOwner,
  samePlacementOwner } from './UIPlacementsLegacyCompat';
import type { PublicUIPlacementRead } from './UIPlacementsLegacyCompat';
import type { UIPlacementOwnerRef, UIPlacementPatch } from '../models/UIPlacementsWire';

type FetchPublicPlacement = () => Promise<Record<string, Object> | undefined>;
type PatchPublicPlacement = (patch: UIPlacementPatch) => Promise<Record<string, Object> | undefined>;
type PlacementWriteOutcome = 'ready' | 'conflict' | 'failed';
export type UIPlacementEditorStatus = PlacementWriteOutcome | 'legacy' | 'offline' | 'loading' | 'unavailable' | 'saving';

interface PlacementFailure {
  status?: number;
  code?: string;
}

const conflictCodes: readonly string[] = ['revision_conflict', 'recommendation_conflict', 'anchor_unavailable', 'owner_mismatch'];

interface PlacementConnection {
  owner: UIPlacementOwnerRef;
  available: boolean;
  read: FetchPublicPlacement;
  write?: PatchPublicPlacement;
  current?: PublicUIPlacementRead;
  reading: boolean;
  writing: boolean;
  invalidated: boolean;
}

function ownerKey(owner: UIPlacementOwnerRef): string {
  return JSON.stringify([owner.hub_scope, owner.manager_id]);
}

export class UIPlacementReads {
  private active?: PlacementConnection;
  private readonly cache = new Map<string, PublicUIPlacementRead>();
  private readonly publish: (value: PublicUIPlacementRead | undefined) => void;
  private readonly publishStatus: (value: UIPlacementEditorStatus) => void;

  constructor(publish: (value: PublicUIPlacementRead | undefined) => void,
    publishStatus: (value: UIPlacementEditorStatus) => void = () => {}) {
    this.publish = publish;
    this.publishStatus = publishStatus;
  }

  async connect(hello: Record<string, Object>, hubScope: string, read: FetchPublicPlacement, write?: PatchPublicPlacement): Promise<void> {
    this.active = undefined;
    const access = publicPlacementAccess(hello, hubScope);
    this.publish(access ? this.cache.get(ownerKey(access.owner)) : undefined);
    if (!access) {
      this.publishStatus('legacy');
      return;
    }
    const connection: PlacementConnection = { owner: access.owner, available: access.available, read, write,
      reading: false, writing: false, invalidated: false };
    this.active = connection;
    if (connection.available) await this.refresh(connection);
    else this.publishStatus('offline');
  }

  disconnect(): void {
    this.active = undefined;
    this.publishStatus('offline');
  }

  forgetHub(hubScope: string): void {
    if (this.active?.owner.hub_scope === hubScope) this.disconnect();
    for (const [key, read] of this.cache) {
      if (read.layout.owner.hub_scope === hubScope) this.cache.delete(key);
    }
  }

  get carrier(): string { return this.active?.owner.manager_id ?? ''; }

  // The live roster repeats the capability for this exact carrier as it disconnects or comes back.
  async setCarrierAvailable(manager: string, available: boolean): Promise<void> {
    const connection = this.active;
    if (!connection || connection.owner.manager_id !== manager || connection.available === available) return;
    connection.available = available;
    if (available) await this.refresh(connection);
    else {
      connection.current = undefined;
      this.publishStatus('offline');
    }
  }

  async invalidate(frame: Record<string, Object>): Promise<void> {
    const connection = this.active;
    const owner = publicPlacementOwner(frame['owner']);
    if (connection?.available && owner && samePlacementOwner(owner, connection.owner)) await this.refresh(connection);
  }

  async retry(): Promise<void> {
    const connection = this.active;
    if (connection?.available && !connection.writing && !connection.reading) await this.refresh(connection);
  }

  async patch(request: UIPlacementPatch): Promise<void> {
    const connection = this.active;
    const read = connection?.current;
    if (!connection?.available || !connection.write || !read || connection.reading || connection.writing ||
      !samePlacementOwner(read.layout.owner, request.owner) || request.owner.kind !== 'hub_public' ||
      read.layout.revision !== request.revision) return;

    connection.writing = true;
    this.publishStatus('saving');
    let outcome: PlacementWriteOutcome = 'ready';
    try {
      const receipt = await connection.write(request);
      if (this.active !== connection || !connection.available) return;
      const layout = decodePublicPlacementLayout(receipt, connection.owner);
      if (layout && layout.revision !== request.revision) {
        this.accept(connection, { layout, recommendation: read.recommendation });
      } else {
        outcome = 'failed';
      }
    } catch (error) {
      if (this.active !== connection || !connection.available) return;
      const failure = error as PlacementFailure | undefined;
      if (failure?.status === 503) {
        connection.current = undefined;
        this.publishStatus('unavailable');
        return;
      }
      outcome = failure?.status === 409 || conflictCodes.includes(failure?.code ?? '') ? 'conflict' : 'failed';
    } finally {
      connection.writing = false;
    }
    // Keep reads and writes ordered. A failed or unconfirmed write is reconciled by GET without replaying it.
    if (outcome !== 'ready' || connection.invalidated) await this.refresh(connection, outcome);
    else this.publishStatus('ready');
  }

  private accept(connection: PlacementConnection, value: PublicUIPlacementRead): void {
    connection.current = value;
    this.cache.set(ownerKey(connection.owner), value);
    this.publish(value);
  }

  private async refresh(connection: PlacementConnection, outcome: PlacementWriteOutcome = 'ready'): Promise<void> {
    if (connection.reading || connection.writing) {
      connection.invalidated = true;
      return;
    }
    connection.reading = true;
    this.publishStatus('loading');
    try {
      do {
        connection.invalidated = false;
        let value: PublicUIPlacementRead | undefined;
        try {
          value = decodePublicPlacementRead(await connection.read(), connection.owner);
        } catch (_) {
          // Offline, refused or malformed reads leave the last matching snapshot (or the bundled default).
        }
        if (this.active !== connection || !connection.available) return;
        if (!connection.invalidated) {
          if (value) this.accept(connection, value);
          else connection.current = undefined;
          this.publishStatus(value ? outcome : 'unavailable');
        }
      } while (connection.invalidated);
    } finally {
      connection.reading = false;
    }
  }
}
