import { resolveCandidatePin, resolveHubAndPin, validateCandidateURL } from "./connect-input.js";
import type { HubConnectInput } from "./connect-input.js";
import { isValidPin, keyPins, rotateKeyPins } from "./tls-pin.js";
import type { KeyPins } from "./tls-pin.js";
import { parseHubAddress } from "./urls.js";
import type { HubAddress } from "./urls.js";

export const MAX_GROUP_ADDRESSES = 32;
const MAX_REPORTED_HUBS = 32;
const MAX_REPORTED_ENDPOINTS = 16;
const MAX_LEGACY_CANDIDATES = 8;

export type HubAddressSource = "paired" | "manual" | "mesh";

export interface HubAddressEntry {
  readonly url: string;
  readonly source: HubAddressSource;
  readonly enabled: boolean;
  readonly pin?: string;
  readonly pinNext?: string;
  readonly member?: true;
  readonly memberHubId?: string;
  readonly memberName?: string;
  readonly offline?: true;
}

export interface SavedHubRoute {
  readonly primary: string;
  readonly hubId?: string;
  readonly alt?: readonly string[];
  readonly via?: readonly string[];
  readonly hubName?: string;
  readonly manualOrder?: true;
  readonly addresses?: readonly HubAddressEntry[];
}

export interface HubGroup extends SavedHubRoute {
  readonly addresses: readonly HubAddressEntry[];
}

export interface ReportedHub {
  readonly hubId: string;
  readonly name?: string;
  readonly online: boolean;
  readonly self: boolean;
  readonly center: boolean;
  readonly endpoints: readonly string[];
  readonly tlsPort?: string;
  readonly fp?: string;
  readonly fpNext?: string;
}

export interface HubTopology {
  readonly hubId: string;
  readonly hubName?: string;
  readonly tlsPort?: string;
  readonly fp?: string;
  readonly fpNext?: string;
  readonly endpoints: readonly string[];
  readonly mesh: readonly ReportedHub[];
}

function shortText(value: unknown, maximum = 256): string | undefined {
  if (typeof value !== "string") return undefined;
  const clean = value.replace(/[\u0000-\u001f\u007f]/g, "").trim().slice(0, maximum);
  return clean || undefined;
}

function portText(value: unknown): string | undefined {
  const port = typeof value === "string" ? Number(value.trim() || NaN) : value;
  return typeof port === "number" && Number.isInteger(port) && port >= 1 && port <= 65535 ? String(port) : undefined;
}

function pinText(value: unknown): string | undefined {
  return typeof value === "string" && isValidPin(value.trim()) ? value.trim() : undefined;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function entryPins(entry: HubAddressEntry): KeyPins | undefined {
  return keyPins(entry.pin, entry.pinNext);
}

function withPins(entry: HubAddressEntry, pins: KeyPins | undefined): HubAddressEntry {
  const { pin: _pin, pinNext: _pinNext, ...rest } = entry;
  return { ...rest, ...pins };
}

function normalizedURL(raw: string): string | undefined {
  try { return parseHubAddress(raw).url.href; } catch { return undefined; }
}

export function withAddresses(route: SavedHubRoute, addresses: readonly HubAddressEntry[]): HubGroup {
  const { alt: _alt, via: _via, addresses: _addresses, ...rest } = route;
  const usable = addresses.filter(entry => entry.enabled && entry.url !== route.primary);
  const alt = usable.filter(entry => !entry.member).map(entry => entry.url).slice(0, MAX_LEGACY_CANDIDATES);
  const via = route.hubId
    ? usable.filter(entry => entry.member && entry.url.startsWith("https:")).map(entry => entry.url).slice(0, MAX_LEGACY_CANDIDATES)
    : [];
  return {
    ...rest,
    ...(alt.length > 0 ? { alt } : {}),
    ...(via.length > 0 ? { via } : {}),
    addresses,
  };
}

export function parseAddressEntries(raw: unknown, primary: string, allowLoopbackHTTP: boolean): HubAddressEntry[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const entries: HubAddressEntry[] = [];
  const seen = new Set<string>();
  for (const item of raw) {
    if (entries.length >= MAX_GROUP_ADDRESSES) break;
    if (!isRecord(item) || typeof item.url !== "string") continue;
    const member = item.member === true;
    const valid = validateCandidateURL(item.url, { allowHTTP: !member, allowLoopbackHTTP });
    if (!valid || seen.has(valid.url.href)) continue;
    if (item.pin !== undefined && !pinText(item.pin)) continue;
    const pins = valid.url.protocol === "https:" ? keyPins(pinText(item.pin), pinText(item.pinNext)) : undefined;
    const memberHubId = shortText(item.memberHubId);
    const memberName = shortText(item.memberName);
    seen.add(valid.url.href);
    entries.push({
      url: valid.url.href,
      source: item.source === "manual" || item.source === "mesh" ? item.source : "paired",
      enabled: item.enabled !== false,
      ...pins,
      ...(member ? { member: true } : {}),
      ...(memberHubId ? { memberHubId } : {}),
      ...(memberName ? { memberName } : {}),
      ...(item.offline === true ? { offline: true } : {}),
    });
  }
  if (!seen.has(primary)) entries.unshift({ url: primary, source: "paired", enabled: entries.length === 0 });
  return entries;
}

export function toHubGroup(route: SavedHubRoute, pins: Readonly<Record<string, string>> = {}): HubGroup {
  if (route.addresses) return route as HubGroup;
  const direct = [route.primary, ...(route.alt ?? [])];
  const paired = (url: string): HubAddressEntry => ({
    url, source: "paired", enabled: true, ...(url.startsWith("https:") ? keyPins(pins[new URL(url).origin]) : undefined),
  });
  return withAddresses(route, [
    ...direct.map(paired),
    ...(route.via ?? []).map((url): HubAddressEntry => ({ url, source: "paired", enabled: true, member: true })),
  ]);
}

export function singleAddressGroup(hub: HubAddress, pins: Readonly<Record<string, string>> = {}): HubGroup {
  return toHubGroup({ primary: hub.url.href }, pins);
}

export function groupContains(route: SavedHubRoute | undefined, url: string): boolean {
  if (!route) return false;
  return route.primary === url || Boolean(route.addresses?.some(entry => entry.url === url)) ||
    Boolean(route.alt?.includes(url)) || Boolean(route.via?.includes(url));
}

export function directAddresses(route: SavedHubRoute | undefined): readonly string[] {
  if (!route) return [];
  const urls = route.addresses ? route.addresses.filter(entry => !entry.member).map(entry => entry.url) : route.alt ?? [];
  return [...new Set(urls)].filter(url => url !== route.primary);
}

export function memberAddresses(route: SavedHubRoute | undefined): readonly string[] {
  if (!route) return [];
  const urls = route.addresses ? route.addresses.filter(entry => entry.member).map(entry => entry.url) : route.via ?? [];
  const direct = directAddresses(route);
  return [...new Set(urls)].filter(url => url !== route.primary && !direct.includes(url));
}

function appendMissing(entries: HubAddressEntry[], added: readonly HubAddressEntry[]): void {
  for (const entry of added) {
    if (entries.length >= MAX_GROUP_ADDRESSES) return;
    if (!entries.some(known => known.url === entry.url)) entries.push(entry);
  }
}

export function pairingEntries(input: HubConnectInput): readonly HubAddressEntry[] {
  const direct = [input.hub, ...(input.alt ?? [])].map((hub): HubAddressEntry => ({
    url: hub.url.href,
    source: "paired",
    enabled: true,
    ...(hub === input.hub
      ? keyPins(input.pin?.fp, input.pin?.fpNext)
      : keyPins(input.altPins?.[hub.url.origin], input.altPinNext)),
  }));
  const members = input.hubId ? input.via ?? [] : [];
  return [
    ...direct,
    ...members.map((hub): HubAddressEntry => ({
      url: hub.url.href, source: "paired", enabled: true, member: true, ...input.viaPins?.[hub.url.href],
    })),
  ];
}

export function mergePairing(existing: SavedHubRoute | undefined, input: HubConnectInput, answered?: HubAddress): HubGroup {
  const incoming = pairingEntries(input);
  const hubId = input.hubId ?? existing?.hubId;
  const base: SavedHubRoute = {
    ...(existing ?? { primary: input.hub.url.href }),
    ...(hubId ? { hubId } : {}),
  };
  const byURL = new Map(incoming.map(entry => [entry.url, entry]));
  const entries = (existing ? toHubGroup(existing).addresses : []).map((entry): HubAddressEntry => {
    const update = byURL.get(entry.url);
    if (!update) return entry;
    const { offline: _offline, ...known } = entry;
    return withPins({
      ...known,
      source: entry.source === "manual" ? "manual" : "paired",
      enabled: entry.enabled || entry.url === answered?.url.href,
    }, entryPins(update) ?? entryPins(entry));
  });
  appendMissing(entries, incoming);
  return withAddresses(base, entries);
}

export function combineGroups(target: SavedHubRoute, other: SavedHubRoute): HubGroup {
  const base = toHubGroup(target);
  const own = new Map(ownAddresses(other).map(entry => [entry.url, entry]));
  const entries = base.addresses.map(entry => entry.source === "mesh" ? own.get(entry.url) ?? entry : entry);
  appendMissing(entries, toHubGroup(other).addresses);
  const hubId = target.hubId ?? other.hubId;
  const hubName = target.hubName ?? other.hubName;
  return withAddresses({ ...base, ...(hubId ? { hubId } : {}), ...(hubName ? { hubName } : {}) }, entries);
}

export function ownAddresses(route: SavedHubRoute): readonly HubAddressEntry[] {
  return toHubGroup(route).addresses.filter(entry => entry.source !== "mesh");
}

function sharesHub(route: SavedHubRoute, hubId: string | undefined, entries: readonly HubAddressEntry[]): boolean {
  if (route.hubId && hubId && route.hubId !== hubId) return false;
  const known = ownAddresses(route);
  const sameId = Boolean(route.hubId) && route.hubId === hubId;
  return entries.some(entry => known.some(other => {
    if (other.url === entry.url) return sameId || (!other.member && !entry.member);
    return sameId && Boolean(entry.pin) && !entry.member && !other.member && other.pin === entry.pin;
  }));
}

function listsAddressOf(route: SavedHubRoute, other: SavedHubRoute): boolean {
  return ownAddresses(other).some(entry => groupContains(route, entry.url));
}

export function sameHubGroup(a: SavedHubRoute, b: SavedHubRoute): boolean {
  return Boolean(a.hubId) && a.hubId === b.hubId && listsAddressOf(a, b) && listsAddressOf(b, a);
}

export function pinsByOrigin(routes: readonly SavedHubRoute[], pins: Readonly<Record<string, string>> = {}): Record<string, string> {
  const own = routes.flatMap(route => route.addresses?.filter(entry => entry.source !== "mesh" && !entry.member) ?? []);
  const listed = new Set(own.map(entry => new URL(entry.url).origin));
  return {
    ...Object.fromEntries(Object.entries(pins).filter(([origin]) => !listed.has(origin))),
    ...Object.fromEntries(own.flatMap(entry => entry.pin ? [[new URL(entry.url).origin, entry.pin]] : [])),
  };
}

function addsKey(known: HubAddressEntry, next: HubAddressEntry): boolean {
  return [next.pin, next.pinNext].some(key => key !== undefined && key !== known.pin && key !== known.pinNext);
}

export function replacedPins(before: SavedHubRoute | undefined, after: HubGroup): readonly string[] {
  return after.addresses.flatMap(entry => {
    const known = before?.addresses?.find(saved => saved.url === entry.url);
    return known && addsKey(known, entry) ? [entry.url] : [];
  });
}

export function pairingChanges(route: SavedHubRoute, input: HubConnectInput): readonly { readonly url: string; readonly newKey: boolean }[] {
  const saved = new Map(ownAddresses(route).map(entry => [entry.url, entry]));
  return pairingEntries(input).flatMap(entry => {
    const known = saved.get(entry.url);
    const newKey = Boolean(known && addsKey(known, entry));
    return !known || newKey ? [{ url: entry.url, newKey }] : [];
  });
}

export function namesOtherHub(route: SavedHubRoute, input: HubConnectInput): boolean {
  if (!route.hubId || !input.hubId || route.hubId === input.hubId) return false;
  const direct = pairingEntries(input).filter(entry => !entry.member);
  return ownAddresses(route).some(known => !known.member && direct.some(entry => entry.url === known.url));
}

export function groupForPairing(routes: readonly SavedHubRoute[], input: HubConnectInput): SavedHubRoute | undefined {
  const incoming = pairingEntries(input);
  return routes.find(route => sharesHub(route, input.hubId, incoming));
}

export function combineSavedRoutes(
  routes: Readonly<Record<string, SavedHubRoute>>,
  pins: Readonly<Record<string, string>> = {},
  activePrimary?: string,
): Record<string, SavedHubRoute> {
  const groups = Object.values(routes).map(route => toHubGroup(route, pins));
  groups.sort((a, b) => Number(b.primary === activePrimary) - Number(a.primary === activePrimary));
  let combined: HubGroup[] = [];
  for (const group of groups) {
    const related = combined.filter(known => sameHubGroup(known, group));
    const [first, ...others] = related;
    if (!first) { combined.push(group); continue; }
    const merged = [group, ...others].reduce<HubGroup>((target, other) => combineGroups(target, other), first);
    combined = combined.filter(known => !others.includes(known)).map(known => known === first ? merged : known);
  }
  return Object.fromEntries(combined.map(group => [group.primary, group]));
}

export function parseTopology(raw: unknown): HubTopology | undefined {
  if (!isRecord(raw)) return undefined;
  const hubId = shortText(raw.hubId);
  if (!hubId) return undefined;
  const endpoints = (value: unknown): string[] => Array.isArray(value)
    ? value.filter((item): item is string => typeof item === "string").slice(0, MAX_REPORTED_ENDPOINTS)
    : [];
  const keys = (record: Record<string, unknown>) => {
    const tlsPort = portText(record.tlsPort);
    const fp = pinText(record.fp);
    const fpNext = pinText(record.fpNext);
    const malformedNext = Boolean(shortText(record.fpNext)) && !fpNext;
    return { ...(tlsPort ? { tlsPort } : {}), ...(fp && !malformedNext ? { fp, ...(fpNext ? { fpNext } : {}) } : {}) };
  };
  const hubName = shortText(raw.hubName);
  const mesh: ReportedHub[] = [];
  for (const item of Array.isArray(raw.mesh) ? raw.mesh.slice(0, MAX_REPORTED_HUBS) : []) {
    if (!isRecord(item)) continue;
    const memberId = shortText(item.hubId);
    if (!memberId) continue;
    const name = shortText(item.name);
    mesh.push({
      hubId: memberId,
      ...(name ? { name } : {}),
      online: item.online !== false,
      self: item.self === true,
      center: item.center === true,
      endpoints: endpoints(item.endpoints),
      ...keys(item),
    });
  }
  return { hubId, ...(hubName ? { hubName } : {}), endpoints: endpoints(raw.endpoints), mesh, ...keys(raw) };
}

function reportedEntry(raw: string, hub: { readonly tlsPort?: string; readonly fp?: string; readonly fpNext?: string }): HubAddressEntry | undefined {
  const params = new URLSearchParams({ url: raw });
  if (hub.tlsPort) params.set("tls", hub.tlsPort);
  if (hub.fp) params.set("fp", hub.fp);
  let resolved: HubAddress | undefined;
  try { resolved = resolveHubAndPin(params)?.hub; } catch { return undefined; }
  const valid = resolved && validateCandidateURL(resolved.url.href, { allowHTTP: false });
  if (!valid) return undefined;
  const pin = resolveCandidatePin(valid, hub.fp, hub.tlsPort, hub.fpNext);
  return { url: valid.url.href, source: "mesh", enabled: true, ...(pin ? keyPins(pin.fp, pin.fpNext) : undefined) };
}

export function reportedEntries(topology: HubTopology): readonly HubAddressEntry[] {
  const own = topology.mesh.filter(hub => hub.self || hub.hubId === topology.hubId).flatMap(hub => hub.endpoints);
  const entries: HubAddressEntry[] = [];
  for (const raw of [...topology.endpoints, ...own]) {
    const entry = reportedEntry(raw, topology);
    if (entry) appendMissing(entries, [entry]);
  }
  for (const hub of topology.mesh) {
    if (hub.self || hub.hubId === topology.hubId) continue;
    for (const raw of hub.endpoints) {
      const entry = reportedEntry(raw, hub);
      if (!entry) continue;
      appendMissing(entries, [{
        ...entry,
        member: true,
        memberHubId: hub.hubId,
        ...(hub.name ? { memberName: hub.name } : {}),
        ...(hub.online ? {} : { offline: true }),
      }]);
    }
  }
  return entries;
}

export function mergeTopology(group: HubGroup, topology: HubTopology, inUse?: string): HubGroup {
  const reported = new Map(reportedEntries(topology).map(entry => [entry.url, entry]));
  const entries: HubAddressEntry[] = [];
  for (const entry of group.addresses) {
    const report = reported.get(entry.url);
    if (!report) {
      if (entry.source === "mesh" && entry.url !== inUse) continue;
      const pins = entryPins(entry);
      entries.push(pins && !entry.member ? withPins(entry, rotateKeyPins(pins, topology.fp, topology.fpNext)) : entry);
      continue;
    }
    const { offline: _offline, memberName: _memberName, ...known } = entry;
    const pins = entryPins(entry);
    const announced = entryPins(report);
    const nextPins = entry.source === "mesh" ? announced ?? pins : pins && rotateKeyPins(pins, announced?.pin, announced?.pinNext);
    entries.push(withPins({
      ...known,
      ...(report.member && entry.url !== group.primary ? { member: true } : {}),
      ...(report.memberHubId ? { memberHubId: report.memberHubId } : {}),
      ...(report.memberName ? { memberName: report.memberName } : {}),
      ...(report.offline && entry.url !== inUse ? { offline: true } : {}),
    }, nextPins));
  }
  appendMissing(entries, [...reported.values()].filter(entry => !entry.offline));
  const hubName = topology.hubName ?? group.hubName;
  return withAddresses({ ...group, hubId: topology.hubId, ...(hubName ? { hubName } : {}) }, entries);
}

export type AddressEdit =
  | { readonly action: "add"; readonly url: string; readonly pin?: string }
  | { readonly action: "remove" | "up" | "down" | "enable" | "disable"; readonly url: string };

export type AddressEditError = "invalid" | "scheme" | "duplicate" | "pin" | "limit" | "in_use" | "last" | "fixed";

export type AddressEditResult =
  | { readonly ok: true; readonly group: HubGroup }
  | { readonly ok: false; readonly error: AddressEditError };

export function addressInput(raw: string): { readonly url: string } | { readonly error: "invalid" | "scheme" } {
  const trimmed = raw.trim();
  const scheme = /^([a-z][a-z0-9+.-]*):\/\//i.exec(trimmed)?.[1]?.toLowerCase();
  if (scheme && scheme !== "https" && scheme !== "http") return { error: "scheme" };
  const valid = validateCandidateURL(scheme ? trimmed : `https://${trimmed}`, { allowHTTP: true });
  return valid ? { url: valid.url.href } : { error: "invalid" };
}

export function editAddresses(group: HubGroup, edit: AddressEdit, inUse?: string): AddressEditResult {
  const fail = (error: AddressEditError): AddressEditResult => ({ ok: false, error });
  if (edit.action === "add") {
    const parsed = addressInput(edit.url);
    if ("error" in parsed) return fail(parsed.error);
    const pin = edit.pin?.trim();
    if (pin && (!isValidPin(pin) || !parsed.url.startsWith("https:"))) return fail("pin");
    if (group.addresses.some(entry => entry.url === parsed.url)) return fail("duplicate");
    if (group.addresses.length >= MAX_GROUP_ADDRESSES) return fail("limit");
    return { ok: true, group: withAddresses(group, [...group.addresses, { url: parsed.url, source: "manual", enabled: true, ...keyPins(pin) }]) };
  }
  const url = normalizedURL(edit.url);
  const index = group.addresses.findIndex(entry => entry.url === url);
  const entry = group.addresses[index];
  if (!entry) return fail("invalid");
  const addresses = [...group.addresses];
  if (edit.action === "up" || edit.action === "down") {
    const other = index + (edit.action === "up" ? -1 : 1);
    if (other < 0 || other >= addresses.length) return { ok: true, group };
    addresses[index] = addresses[other]!;
    addresses[other] = entry;
    return { ok: true, group: withAddresses({ ...group, manualOrder: true }, addresses) };
  }
  if (edit.action === "enable") {
    addresses[index] = { ...entry, enabled: true };
    return { ok: true, group: withAddresses(group, addresses) };
  }
  if (entry.url === inUse) return fail("in_use");
  if (!addresses.some(known => known !== entry && known.enabled && !known.offline)) return fail("last");
  if (edit.action === "disable") {
    addresses[index] = { ...entry, enabled: false };
    return { ok: true, group: withAddresses(group, addresses) };
  }
  if (entry.url === group.primary || entry.source === "mesh") return fail("fixed");
  addresses.splice(index, 1);
  return { ok: true, group: withAddresses(group, addresses) };
}
