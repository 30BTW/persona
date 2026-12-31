import type { DesktopHubGroup, DesktopHubSessionReport, DesktopKnownHubEntry, DesktopMeshHubReport } from "../../../spec/desktop-bridge";
import { ApiError, getToken, isTemporaryViewSession } from "./api";
import { pair } from "./auth";
import { canonicalAppURL } from "./compatibility";
import { addedDirectly, groupOfHub, normalizedHubURL, useDesktopSnapshot } from "./desktop-hub-rosters";
import { loadHubs, loadRemoved, type SavedHub } from "./hubs";

const NO_GROUPS: readonly DesktopHubGroup[] = Object.freeze([]);

const text = (value: unknown) => (typeof value === "string" ? value.trim() : "");
const records = (value: unknown) => (Array.isArray(value) ? value : []).filter((item): item is Record<string, unknown> => Boolean(item) && typeof item === "object");

function serverKeys(record: Record<string, unknown>) {
  const tlsPort = Number(record.tls_port);
  const fp = text(record.fp);
  const fpNext = text(record.fp_next);
  return {
    ...(Number.isInteger(tlsPort) && tlsPort > 0 ? { tlsPort } : {}),
    ...(fp ? { fp } : {}),
    ...(fpNext ? { fpNext } : {}),
  };
}

export function hubSessionReport(msg: Record<string, unknown>, token: string): DesktopHubSessionReport | undefined {
  const hubId = text(msg.hub_id);
  if (!hubId) return undefined;
  const hubName = text(msg.hub_name);
  const mesh = (msg.mesh as { hubs?: unknown } | undefined)?.hubs;
  return {
    hubId,
    ...(hubName ? { hubName } : {}),
    endpoints: [...records(msg.endpoints).map((endpoint) => text(endpoint.url)), text(msg.public_url)].filter(Boolean),
    ...serverKeys(msg),
    mesh: records(mesh).filter((hub) => text(hub.hub_id)).map((hub): DesktopMeshHubReport => ({
      hubId: text(hub.hub_id),
      ...(text(hub.name) ? { name: text(hub.name) } : {}),
      online: hub.online === true,
      self: hub.self === true,
      center: hub.center === true,
      endpoints: (Array.isArray(hub.endpoints) ? hub.endpoints : []).map(text).filter(Boolean),
      ...serverKeys(hub),
    })),
    ...(token.startsWith("jd_") ? { deviceToken: token } : {}),
  };
}

export function reportHubSession(msg: Record<string, unknown>, token: string): void {
  if (msg.read_only === true || isTemporaryViewSession() || token !== getToken()) return;
  const report = hubSessionReport(msg, token);
  if (report) window.personaDesktop?.reportHubSession?.(report);
}

export async function signInFromDesktop(rejectedToken?: string): Promise<boolean> {
  const bridge = window.personaDesktop;
  if (rejectedToken) await bridge?.forgetHubSignIn?.(rejectedToken);
  const token = await bridge?.takeHubSignIn?.();
  if (!token || token === rejectedToken || getToken()) return Boolean(getToken());
  try {
    await pair(token);
    return true;
  } catch (error) {
    if (!(error instanceof ApiError) || error.status !== 401) throw error;
    await bridge?.forgetHubSignIn?.(token);
    return false;
  }
}

export function knownHubEntries(): DesktopKnownHubEntry[] {
  return [
    ...loadHubs(),
    ...loadRemoved().map(({ url, at }) => ({ removed: url, at })),
  ];
}

export function isPairingLink(value: string): boolean {
  return /^persona:\/\/pair\/?\?/i.test(canonicalAppURL(value.trim()));
}

export function pairingLinkHost(link: string): string {
  try {
    return new URL(new URL(link.trim()).searchParams.get("url") ?? "").host;
  } catch {
    return "";
  }
}

export function useHubGroups(): readonly DesktopHubGroup[] {
  const bridge = typeof window === "undefined" ? undefined : window.personaDesktop;
  return useDesktopSnapshot(bridge?.hubGroups, bridge?.onHubGroupsChange, NO_GROUPS);
}

export interface GroupedHub {
  readonly hub: SavedHub;
  readonly group?: DesktopHubGroup;
  readonly others: readonly SavedHub[];
}

export function groupSavedHubs(hubs: readonly SavedHub[], groups: readonly DesktopHubGroup[]): GroupedHub[] {
  const rows = new Map<DesktopHubGroup | SavedHub, SavedHub[]>();
  for (const hub of hubs) {
    const key = groupOfHub(hub.url, groups) ?? hub;
    rows.set(key, [...(rows.get(key) ?? []), hub]);
  }
  return [...rows].map(([key, saved]) => {
    if (!("addresses" in key)) return { hub: key, others: [] };
    const isPrimary = (hub: SavedHub) => normalizedHubURL(hub.url) === normalizedHubURL(key.url);
    const own = saved.filter((hub) => isPrimary(hub) ||
      key.addresses.some((address) => addedDirectly(address) && normalizedHubURL(address.url) === normalizedHubURL(hub.url)));
    const hub = own.find(isPrimary) ?? own[0] ?? saved[0]!;
    const others = own.filter((other) => other !== hub);
    const label = hub.label || others.find((other) => other.label)?.label;
    return { hub: label ? { ...hub, label } : hub, group: key, others };
  });
}

export function availableAddresses(group: DesktopHubGroup): number {
  return group.addresses.filter((address) => address.enabled && address.online).length;
}
