import { decodePublicPlacementRead, publicPlacementAccess, publicPlacementOwner, samePlacementOwner } from './UIPlacementsLegacyCompat';
import type { PublicUIPlacementRead } from './UIPlacementsLegacyCompat';
import type { UIPlacementOwnerRef } from '../models/UIPlacementsWire';

type FetchPublicPlacement = () => Promise<Record<string, Object> | undefined>;

interface PlacementConnection {
  owner: UIPlacementOwnerRef;
  available: boolean;
  read: FetchPublicPlacement;
  reading: boolean;
  invalidated: boolean;
}

function ownerKey(owner: UIPlacementOwnerRef): string {
  return JSON.stringify([owner.hub_scope, owner.manager_id]);
}

export class UIPlacementReads {
  private active?: PlacementConnection;
  private readonly cache = new Map<string, PublicUIPlacementRead>();
  private readonly publish: (value: PublicUIPlacementRead | undefined) => void;

  constructor(publish: (value: PublicUIPlacementRead | undefined) => void) {
    this.publish = publish;
  }

  async connect(hello: Record<string, Object>, hubScope: string, read: FetchPublicPlacement): Promise<void> {
    this.disconnect();
    const access = publicPlacementAccess(hello, hubScope);
    this.publish(access ? this.cache.get(ownerKey(access.owner)) : undefined);
    if (!access) return;
    const connection: PlacementConnection = { owner: access.owner, available: access.available, read, reading: false, invalidated: false };
    this.active = connection;
    if (connection.available) await this.refresh(connection);
  }

  disconnect(): void { this.active = undefined; }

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
  }

  async invalidate(frame: Record<string, Object>): Promise<void> {
    const connection = this.active;
    const owner = publicPlacementOwner(frame['owner']);
    if (connection?.available && owner && samePlacementOwner(owner, connection.owner)) await this.refresh(connection);
  }

  private async refresh(connection: PlacementConnection): Promise<void> {
    if (connection.reading) {
      connection.invalidated = true;
      return;
    }
    connection.reading = true;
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
        if (value && !connection.invalidated) {
          this.cache.set(ownerKey(connection.owner), value);
          this.publish(value);
        }
      } while (connection.invalidated);
    } finally {
      connection.reading = false;
    }
  }
}
