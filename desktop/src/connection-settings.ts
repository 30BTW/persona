import type { AddressEdit, AddressEditError, HubAddressSource, HubGroup } from "./hub-group.js";
import type { ProbeOutcome } from "./hub-route.js";

export interface AddressProbe {
  readonly outcome: ProbeOutcome;
  readonly rttMs?: number;
}

export interface ConnectionAddress {
  readonly url: string;
  readonly source: HubAddressSource;
  readonly enabled: boolean;
  readonly offline: boolean;
  readonly inUse: boolean;
  readonly pinned: boolean;
  readonly rotating: boolean;
  readonly removable: boolean;
  readonly memberName?: string;
  readonly probe?: AddressProbe;
}

export interface ConnectionSnapshot {
  readonly hubName?: string;
  readonly inUse?: string;
  readonly manualOrder: boolean;
  readonly members: readonly { readonly name: string; readonly online: boolean }[];
  readonly addresses: readonly ConnectionAddress[];
}

export type ConnectionEdit = AddressEdit | { readonly action: "use"; readonly url: string };
export type ConnectionEditResult =
  | { readonly ok: true }
  | { readonly ok: false; readonly error: AddressEditError | "unavailable" | "unreachable" | "different_hub" };

export function parseConnectionEdit(value: unknown): ConnectionEdit | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value)) return undefined;
  const { action, url, pin } = value as Record<string, unknown>;
  if (typeof url !== "string" || !url.trim() || url.length > 4096) return undefined;
  if (action === "add") {
    if (pin !== undefined && (typeof pin !== "string" || pin.length > 128)) return undefined;
    return { action, url, ...(pin ? { pin } : {}) };
  }
  return action === "use" || action === "remove" || action === "up" || action === "down" || action === "enable" || action === "disable"
    ? { action, url }
    : undefined;
}

export function describeConnection(
  group: HubGroup,
  inUse: string | undefined,
  probes: ReadonlyMap<string, AddressProbe>,
): ConnectionSnapshot {
  const members = new Map<string, { name: string; online: boolean }>();
  for (const entry of group.addresses) {
    if (!entry.member) continue;
    const key = entry.memberHubId ?? entry.url;
    const known = members.get(key);
    members.set(key, { name: entry.memberName ?? known?.name ?? new URL(entry.url).host, online: !entry.offline || known?.online === true });
  }
  return {
    ...(group.hubName ? { hubName: group.hubName } : {}),
    ...(inUse ? { inUse } : {}),
    manualOrder: group.manualOrder === true,
    members: [...members.values()],
    addresses: group.addresses.map(entry => {
      const probe = probes.get(entry.url);
      return {
        url: entry.url,
        source: entry.source,
        enabled: entry.enabled,
        offline: entry.offline === true,
        inUse: entry.url === inUse,
        pinned: entry.pin !== undefined,
        rotating: entry.pinNext !== undefined,
        removable: entry.url !== group.primary && entry.source !== "mesh" && entry.url !== inUse,
        ...(entry.memberName ? { memberName: entry.memberName } : {}),
        ...(probe ? { probe } : {}),
      };
    }),
  };
}
