import { useMemo, useSyncExternalStore } from "react";
import type { DesktopBridge, DesktopHubGroup, DesktopHubGroupAddress, DesktopHubRosterEntry } from "../../../spec/desktop-bridge";
import { here } from "./hubs";
import { sameValue } from "./stable-lines";

const EMPTY: readonly DesktopHubRosterEntry[] = Object.freeze([]);
export function normalizedHubURL(value: string): string { return value.replace(/\/+$/, ""); }
export function rosterForHub(url: string, rosters: readonly DesktopHubRosterEntry[]): DesktopHubRosterEntry | undefined {
  const key = normalizedHubURL(url);
  return rosters.find((entry) => [entry.url, ...entry.aliases].some((alias) => normalizedHubURL(alias) === key));
}
export const addedDirectly = (address: DesktopHubGroupAddress) => !address.member && (address.source === "paired" || address.source === "manual");
export function groupOfHub(url: string, groups: readonly DesktopHubGroup[]): DesktopHubGroup | undefined {
  const same = (known: string) => normalizedHubURL(known) === normalizedHubURL(url);
  return groups.find((group) => group.current && group.addresses.some((address) => address.inUse && same(address.url))) ??
    groups.find((group) => same(group.url)) ??
    groups.find((group) => group.addresses.some((address) => same(address.url) && addedDirectly(address)));
}
const hubGroups = (): readonly DesktopHubGroup[] => (typeof window === "undefined" ? undefined : window.personaDesktop?.hubGroups?.()) ?? [];
export function outsideCurrentHub(): (hub: { readonly url: string }) => boolean {
  const groups = hubGroups();
  return (hub) => !groupOfHub(hub.url, groups)?.current;
}
export function hubToRemember(): string {
  const group = hubGroups().find((known) => known.current && known.addresses.some((address) => address.inUse && !addedDirectly(address)));
  return group ? normalizedHubURL(group.url) : here();
}
const noop = () => () => {};
/** Snapshot reads are synchronous IPC. Cache them until the shell publishes a change. */
export function useDesktopSnapshot<T>(
  read: (() => T) | undefined,
  listen: ((update: (value: T) => void) => () => void) | undefined,
  empty: T,
  clean?: (value: T) => T,
): T {
  const store = useMemo(() => {
    if (typeof read !== "function" || typeof listen !== "function") return { get: () => empty, subscribe: noop };
    let snapshot = clean ? clean(read()) : read();
    return {
      get: () => snapshot,
      subscribe(notify: () => void) {
        const update = (value: T) => {
          const next = clean ? clean(value) : value;
          if (sameValue(snapshot, next)) return;
          snapshot = next;
          notify();
        };
        const off = listen(update);
        update(read());
        return off;
      },
    };
  }, [read, listen, empty, clean]);
  return useSyncExternalStore(store.subscribe, store.get, () => empty);
}

export function useHubRosters(deps?: { readonly bridge?: Pick<DesktopBridge, "hubRosters" | "onHubRostersChange">; readonly enabled?: boolean }): readonly DesktopHubRosterEntry[] {
  const bridge = deps?.enabled === false ? undefined : deps?.bridge ?? (typeof window === "undefined" ? undefined : window.personaDesktop);
  return useDesktopSnapshot(bridge?.hubRosters, bridge?.onHubRostersChange, EMPTY);
}
