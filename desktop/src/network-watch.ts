import { networkInterfaces } from "node:os";
import type { NetworkInterfaceInfo } from "node:os";

export const NETWORK_POLL_MS = 1_500;

export function networkFingerprint(
  online: boolean,
  interfaces: NodeJS.Dict<NetworkInterfaceInfo[]> = networkInterfaces(),
): string {
  const addresses = Object.entries(interfaces).flatMap(([name, entries]) =>
    (entries ?? []).filter(entry => !entry.internal).map(entry => JSON.stringify([name, entry.cidr ?? entry.address])),
  );
  return JSON.stringify([online, ...addresses.sort()]);
}

export interface NetworkWatchOptions {
  readonly read: () => string;
  readonly changed: () => void;
  readonly intervalMs?: number;
}

export function watchNetwork({ read, changed, intervalMs = NETWORK_POLL_MS }: NetworkWatchOptions): () => void {
  let known = read();
  const timer = setInterval(() => {
    const current = read();
    if (current === known) return;
    known = current;
    changed();
  }, intervalMs);
  timer.unref?.();
  return () => clearInterval(timer);
}
