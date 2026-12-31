import type { DesktopHubGroup } from "../../spec/desktop-bridge.js";
import { hasSecureChannel, isDeviceToken, signInKey } from "./group-credentials.js";
import type { GroupCredentialStore } from "./group-credentials.js";
import { mergeTopology, ownAddresses, parseTopology, reportedEntries, withAddresses } from "./hub-group.js";
import type { HubGroup } from "./hub-group.js";
import type { ProbeResult, RouteCandidate } from "./hub-route.js";
import type { HubPin } from "./tls-pin.js";
import type { HubAddress } from "./urls.js";

export interface HubSessionReportDeps {
  readonly owner: HubAddress;
  readonly group: () => HubGroup;
  readonly pin: () => HubPin | undefined;
  readonly current: () => boolean;
  readonly signedOut: () => boolean;
  readonly credentials: GroupCredentialStore;
  readonly inspect: (candidate: RouteCandidate) => Promise<ProbeResult>;
  readonly mayCheckToken: () => boolean;
  readonly accepts: (address: string, token: string, signal: AbortSignal) => Promise<boolean>;
}

async function mayShareToken(key: string, token: string, deps: HubSessionReportDeps): Promise<boolean> {
  const { credentials, owner } = deps;
  if (!credentials.has(key) || credentials.holds(key, owner.url.href) || credentials.matches(key, token)) return true;
  if (!deps.mayCheckToken()) return false;
  const reachable = new Set(deps.group().addresses.filter(entry => entry.enabled && !entry.offline).map(entry => entry.url));
  const finished = new AbortController();
  const checks = credentials.addresses(key).filter(address => reachable.has(address)).map(async address => {
    if (!await deps.accepts(address, token, finished.signal)) throw new Error("ERR_TOKEN_NOT_ACCEPTED");
  });
  return Promise.any(checks).then(() => true, () => false).finally(() => finished.abort());
}

export type HubGroupUpdate = (group: HubGroup) => HubGroup | undefined;

export async function applyHubSessionReport(raw: unknown, deps: HubSessionReportDeps): Promise<HubGroupUpdate | undefined> {
  const topology = parseTopology(raw);
  if (!topology) return undefined;
  const { credentials, owner } = deps;
  const { hubId } = topology;
  const address = owner.url.href;
  const known = deps.group();
  if (known.hubId && known.hubId !== hubId) return undefined;
  if (!known.hubId) {
    const pin = deps.pin();
    const result = await deps.inspect({ hub: owner, center: false, address: 0, hubId, allowCenter: true, ...(pin ? { pin } : {}) });
    if (result.outcome !== "answers" || !deps.current()) return undefined;
  }
  const key = signInKey({ primary: known.primary, hubId })!;
  const token = (raw as { deviceToken?: unknown }).deviceToken;
  const newSignIn = isDeviceToken(token) && !credentials.matches(key, token);
  if (isDeviceToken(token) && hasSecureChannel(address) && await mayShareToken(key, token, deps) && deps.current()) {
    await credentials.remember(key, token, address);
  }
  const trusted = hasSecureChannel(address) && (!credentials.has(key) || credentials.holds(key, address));
  if (trusted) {
    const listed = reportedEntries(topology).filter(entry => !entry.offline);
    await credentials.allow(key, address, [...listed, ...(newSignIn ? ownAddresses(deps.group()) : [])].map(entry => entry.url));
  }
  if (isDeviceToken(token) && deps.signedOut()) await credentials.forget(key, token);
  return group => {
    if (group.hubId && group.hubId !== hubId) return undefined;
    if (trusted) return mergeTopology(group, topology, address);
    const hubName = topology.hubName ?? group.hubName;
    return withAddresses({ ...group, hubId, ...(hubName ? { hubName } : {}) }, group.addresses);
  };
}

export function describeHubGroup(group: HubGroup, activeURL: string | undefined, current: boolean): DesktopHubGroup {
  const members = new Set(group.addresses.flatMap(entry => entry.member ? [entry.memberHubId ?? entry.url] : []));
  return {
    url: group.primary,
    ...(group.hubId ? { hubId: group.hubId } : {}),
    ...(group.hubName ? { hubName: group.hubName } : {}),
    current,
    ...(activeURL ? { activeUrl: activeURL } : {}),
    members: members.size,
    addresses: group.addresses.map(entry => ({
      url: entry.url,
      source: entry.source,
      enabled: entry.enabled,
      online: !entry.offline,
      inUse: entry.url === activeURL,
      ...(entry.member ? { member: true } : {}),
      ...(entry.memberName ? { memberName: entry.memberName } : {}),
    })),
  };
}
