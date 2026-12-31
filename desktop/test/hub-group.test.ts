import assert from "node:assert/strict";
import test from "node:test";
import { parseConnectInput } from "../src/connect-input.js";
import type { HubConnectInput } from "../src/connect-input.js";
import {
  combineGroups,
  combineSavedRoutes,
  editAddresses,
  groupForPairing,
  mergePairing,
  namesOtherHub,
  mergeTopology,
  pairingChanges,
  parseTopology,
  pinsByOrigin,
  replacedPins,
  sameHubGroup,
  toHubGroup,
} from "../src/hub-group.js";
import type { AddressEdit, HubGroup } from "../src/hub-group.js";

const PIN = "A".repeat(43);
const NEXT = "B".repeat(43);
const MEMBER_PIN = "C".repeat(43);
const MEMBER_NEXT = "D".repeat(43);
const HUB = "https://192.0.2.10:18662/";

function pairing(params: readonly (readonly [string, string])[]): HubConnectInput {
  const parsed = parseConnectInput(`persona://pair?${new URLSearchParams([["token", "jp_group"], ...params.map(([name, value]): [string, string] => [name, value])])}`);
  if (parsed.kind !== "hub") throw new Error("expected a hub pairing");
  return parsed;
}

const urls = (group: { readonly addresses?: HubGroup["addresses"] } | undefined) => group?.addresses?.map(entry => entry.url);

function edited(group: HubGroup, edit: AddressEdit, inUse?: string): HubGroup {
  const result = editAddresses(group, edit, inUse);
  assert.ok(result.ok, JSON.stringify(result));
  return result.group;
}

function topology(overrides: Record<string, unknown> = {}) {
  const parsed = parseTopology({
    hubId: "hub-a", hubName: "Home", endpoints: ["http://192.0.2.10:18660", "http://198.51.100.7:18660"], tlsPort: 18662, fp: PIN,
    mesh: [
      { hubId: "hub-a", self: true, center: true, online: true, endpoints: ["https://hub.example"] },
      { hubId: "hub-m", name: "Studio", online: true, self: false, center: false, endpoints: ["http://203.0.113.5:18660"], tlsPort: 18662, fp: MEMBER_PIN, fpNext: MEMBER_NEXT },
    ],
    ...overrides,
  });
  assert.ok(parsed);
  return parsed;
}

test("routes saved by older versions become one ordered address list and keep the fields older versions read", () => {
  const group = toHubGroup({ primary: HUB, hubId: "hub-a", alt: ["https://hub.example/"], via: ["https://member.example/"] }, { "https://192.0.2.10:18662": PIN });
  assert.deepEqual(group.addresses, [
    { url: HUB, source: "paired", enabled: true, pin: PIN },
    { url: "https://hub.example/", source: "paired", enabled: true },
    { url: "https://member.example/", source: "paired", enabled: true, member: true },
  ]);
  assert.deepEqual([group.alt, group.via], [["https://hub.example/"], ["https://member.example/"]]);
  const off = edited(group, { action: "disable", url: "https://hub.example" });
  assert.equal(off.alt, undefined);
  assert.equal(off.addresses[1]?.enabled, false);
});

test("a new pairing adds addresses after the user's own and keeps their order and switches", () => {
  let group: HubGroup = toHubGroup({ primary: HUB, hubId: "hub-a", alt: ["https://hub.example/"] });
  group = edited(group, { action: "add", url: "backup.example" });
  group = edited(group, { action: "up", url: "https://backup.example/" });
  group = edited(group, { action: "disable", url: "https://hub.example/" });
  const input = pairing([
    ["url", "https://hub.example"], ["hub", "hub-a"], ["alt", "https://192.0.2.10:18662"], ["tls", "18662"], ["fp", PIN], ["fp_next", NEXT],
    ["alt", "https://new.example"], ["via", "https://203.0.113.5:18662"], ["via_fp", MEMBER_PIN], ["via_fp_next", MEMBER_NEXT],
  ]);
  assert.equal(groupForPairing([group], input), group);
  const merged = mergePairing(group, input);
  assert.deepEqual(urls(merged), [HUB, "https://backup.example/", "https://hub.example/", "https://new.example/", "https://203.0.113.5:18662/"]);
  assert.equal(merged.primary, HUB);
  assert.equal(merged.manualOrder, true);
  assert.deepEqual(merged.addresses.map(entry => entry.enabled), [true, true, false, true, true]);
  assert.equal(merged.addresses[1]?.source, "manual");
  assert.deepEqual(merged.addresses[4], { url: "https://203.0.113.5:18662/", source: "paired", enabled: true, member: true, pin: MEMBER_PIN, pinNext: MEMBER_NEXT });
  assert.equal(mergePairing(group, input, input.hub).addresses[2]?.enabled, true);
});

test("saved groups join only when they share an address or key as well as a hub identifier", () => {
  const input = pairing([["url", "https://hub.example"], ["hub", "hub-a"]]);
  assert.equal(groupForPairing([{ primary: "https://unrelated.example/", hubId: "hub-a" }], input), undefined);
  assert.equal(groupForPairing([{ primary: "https://hub.example/", hubId: "hub-b" }], input), undefined);
  const relayed = { primary: "https://center.example/", hubId: "hub-b", via: ["https://hub.example/"] };
  assert.equal(groupForPairing([relayed], pairing([["url", "https://hub.example"]])), undefined);

  const combined = combineSavedRoutes({
    "https://hub.example/": { primary: "https://hub.example/", hubId: "hub-a", alt: ["https://shared.example/"] },
    [HUB]: { primary: HUB, hubId: "hub-a", alt: ["https://shared.example/"] },
    "https://lookalike.example/": { primary: "https://lookalike.example/", hubId: "hub-a" },
  }, {}, HUB);
  assert.deepEqual(Object.keys(combined).sort(), [HUB, "https://lookalike.example/"].sort());
  assert.deepEqual(urls(combined[HUB]), [HUB, "https://shared.example/", "https://hub.example/"]);
});

test("a hub that copies another hub's identifier and lists its address cannot take over its group", () => {
  const mine = toHubGroup({ primary: "https://hub.example/", hubId: "hub-a" });
  const copied = mergeTopology(toHubGroup({ primary: "https://stranger.example/", hubId: "hub-a" }), topology({ endpoints: ["https://hub.example"], fp: PIN, mesh: [] }));
  assert.ok(urls(copied)?.includes("https://hub.example/"));
  assert.equal(sameHubGroup(copied, mine), false);
  assert.equal(Object.keys(combineSavedRoutes({ [copied.primary]: copied, [mine.primary]: mine })).length, 2);
  const link = pairing([["url", "https://hub.example"], ["hub", "hub-a"]]);
  assert.equal(groupForPairing([copied, mine], link), mine);
  assert.equal(groupForPairing([copied], link), undefined);

  const returned = mergeTopology(mine, topology({ endpoints: ["https://stranger.example"], mesh: [] }));
  assert.equal(sameHubGroup(copied, returned), true, "two groups join once each hub lists the other's address");
});

test("a pairing link names every address or key it would change in a saved group", () => {
  const group = mergeTopology(toHubGroup({ primary: HUB, hubId: "hub-a", alt: ["https://hub.example/"] }, { "https://192.0.2.10:18662": PIN }),
    topology({ endpoints: ["https://listed.example"], fp: PIN, fpNext: NEXT, mesh: [] }));
  const changes = (params: readonly (readonly [string, string])[]) => pairingChanges(group, pairing([["url", "https://192.0.2.10:18662"], ["hub", "hub-a"], ...params]));
  assert.deepEqual(changes([["fp", PIN], ["alt", "https://hub.example"]]), []);
  assert.deepEqual(changes([["fp", NEXT]]), [], "an announced key is a renewal");
  assert.deepEqual(changes([["fp", MEMBER_PIN]]), [{ url: HUB, newKey: true }]);
  assert.deepEqual(changes([["fp", PIN], ["alt", "https://listed.example"], ["alt", "https://new.example"]]).map(change => change.url), ["https://listed.example/", "https://new.example/"]);
  const replaced = mergePairing(group, pairing([["url", "https://192.0.2.10:18662"], ["hub", "hub-a"], ["fp", MEMBER_PIN]]));
  assert.deepEqual(replacedPins(group, replaced), [HUB]);
  assert.deepEqual(replacedPins(group, mergePairing(group, pairing([["url", "https://192.0.2.10:18662"], ["hub", "hub-a"], ["fp", NEXT]]))), []);
});

test("a link that puts a new key on a reported or keyless address takes back its sign-in, and a report does not", () => {
  const member = "https://198.51.100.7:18662/";
  const group = toHubGroup({ primary: "https://hub.example/", hubId: "hub-a", addresses: [
    { url: "https://hub.example/", source: "paired", enabled: true },
    { url: member, source: "mesh", enabled: true, member: true, pin: MEMBER_PIN },
  ] });
  const link = (fp: string) => mergePairing(group, pairing([["url", "https://hub.example"], ["hub", "hub-a"], ["via", member], ["via_fp", fp]]));
  assert.deepEqual(replacedPins(group, link(PIN)), [member]);
  assert.deepEqual(replacedPins(group, link(MEMBER_PIN)), []);
  assert.deepEqual(replacedPins(group, mergePairing(group, pairing([["url", "https://hub.example"], ["hub", "hub-a"], ["tls", "443"], ["fp", PIN]]))), ["https://hub.example/"]);
  const pinned = toHubGroup({ primary: HUB, hubId: "hub-a" }, { "https://192.0.2.10:18662": PIN });
  const announced = pairing([["url", "https://192.0.2.10:18662"], ["hub", "hub-a"], ["fp", PIN], ["fp_next", NEXT]]);
  assert.deepEqual(pairingChanges(pinned, announced), [{ url: HUB, newKey: true }]);
  assert.deepEqual(replacedPins(pinned, mergePairing(pinned, announced)), [HUB]);
  const reported = mergeTopology(group, topology({ endpoints: ["https://hub.example"], tlsPort: "443", fp: PIN, mesh: [] }));
  assert.equal(reported.addresses[0]?.pin, undefined);
});

test("older apps get the keys of the user's own addresses, and never a key that another hub reported", () => {
  const group = mergeTopology(toHubGroup({ primary: HUB, hubId: "hub-a" }, { "https://192.0.2.10:18662": PIN }), topology({ endpoints: ["https://198.51.100.7:18662"], fp: PIN, fpNext: NEXT, mesh: [] }));
  const renewed = mergeTopology(group, topology({ fp: NEXT, endpoints: [], mesh: [] }));
  assert.deepEqual(pinsByOrigin([renewed], { "https://192.0.2.10:18662": PIN, "https://other.example": MEMBER_PIN }), {
    "https://192.0.2.10:18662": NEXT, "https://other.example": MEMBER_PIN,
  });
  const readded = toHubGroup({ primary: "https://other.example/", addresses: [{ url: "https://other.example/", source: "manual", enabled: true }] });
  assert.deepEqual(pinsByOrigin([readded], { "https://other.example": MEMBER_PIN }), {});
});

test("the address in use stays in the group while the hub no longer lists it", () => {
  const start = mergeTopology(toHubGroup({ primary: HUB }), topology());
  const [listed] = start.addresses.filter(entry => entry.source === "mesh" && !entry.member).map(entry => entry.url);
  const linked = start.addresses.find(entry => entry.member)!.url;
  const silent = topology({ endpoints: [], mesh: [] });
  assert.ok(urls(mergeTopology(start, silent, listed ?? linked))?.includes(listed ?? linked));
  const [center] = topology().mesh.filter(hub => !hub.self && hub.endpoints.length > 0);
  const asleep = mergeTopology(start, topology({ mesh: [{ ...center!, online: false }] }), linked);
  assert.equal(asleep.addresses.find(entry => entry.url === linked)?.offline, undefined);
  assert.equal(urls(mergeTopology(start, silent, HUB))?.length, 1);
});

test("a signed-in hub adds online linked hubs, marks offline ones and removes unlinked ones", () => {
  const start = toHubGroup({ primary: HUB }, { "https://192.0.2.10:18662": PIN });
  const online = mergeTopology(start, topology());
  assert.equal(online.hubId, "hub-a");
  assert.equal(online.hubName, "Home");
  assert.deepEqual(urls(online), [HUB, "https://198.51.100.7:18662/", "https://hub.example/", "https://203.0.113.5:18662/"]);
  assert.deepEqual(online.addresses[1], { url: "https://198.51.100.7:18662/", source: "mesh", enabled: true, pin: PIN });
  assert.equal(online.addresses[2]?.pin, undefined);
  assert.deepEqual(online.addresses[3], {
    url: "https://203.0.113.5:18662/", source: "mesh", enabled: true, member: true, memberHubId: "hub-m", memberName: "Studio", pin: MEMBER_PIN, pinNext: MEMBER_NEXT,
  });

  const member = { hubId: "hub-m", name: "Studio", self: false, center: false, endpoints: ["http://203.0.113.5:18660"], tlsPort: 18662, fp: MEMBER_PIN };
  const asleep = mergeTopology(online, topology({ mesh: [{ ...member, online: false }] }));
  assert.equal(asleep.addresses.find(entry => entry.member)?.offline, true);
  assert.equal(mergeTopology(start, topology({ mesh: [{ ...member, online: false }] })).addresses.some(entry => entry.member), false);
  assert.equal(mergeTopology(asleep, topology({ mesh: [] })).addresses.some(entry => entry.member), false);
});

test("hub reports never change the user's order, switches or own addresses", () => {
  let group = mergeTopology(toHubGroup({ primary: HUB }, { "https://192.0.2.10:18662": PIN }), topology());
  group = edited(group, { action: "add", url: "https://manual.example" });
  group = edited(group, { action: "up", url: "https://203.0.113.5:18662/" });
  group = edited(group, { action: "disable", url: "https://hub.example/" });
  const again = mergeTopology(group, topology());
  assert.deepEqual(urls(again), urls(group));
  assert.deepEqual(again.addresses.map(entry => entry.enabled), group.addresses.map(entry => entry.enabled));
  assert.equal(again.manualOrder, true);
  assert.equal(mergeTopology(group, topology({ endpoints: [], mesh: [] })).addresses.some(entry => entry.url === "https://manual.example/"), true);
});

test("announced key rotation moves the saved key forward and rejects an unrelated or malformed key", () => {
  const start = toHubGroup({ primary: HUB }, { "https://192.0.2.10:18662": PIN });
  const pins = (group: HubGroup) => [group.addresses[0]?.pin, group.addresses[0]?.pinNext];
  const announced = mergeTopology(start, topology({ fpNext: NEXT }));
  assert.deepEqual(pins(announced), [PIN, NEXT]);
  assert.deepEqual(pins(mergeTopology(announced, topology({ fp: NEXT }))), [NEXT, undefined]);
  assert.deepEqual(pins(mergeTopology(start, topology({ fp: MEMBER_PIN }))), [PIN, undefined]);
  assert.deepEqual(pins(mergeTopology(announced, topology({ fpNext: "short" }))), [PIN, NEXT]);
});

test("malformed reports are ignored and list sizes are bounded", () => {
  assert.equal(parseTopology(undefined), undefined);
  assert.equal(parseTopology({ endpoints: [] }), undefined);
  const noisy = parseTopology({ hubId: "hub-a", endpoints: Array.from({ length: 90 }, (_, i) => `https://e${i}.example`), mesh: [null, {}, { hubId: "hub-m", endpoints: "x" }] });
  assert.equal(noisy?.endpoints.length, 16);
  assert.deepEqual(noisy?.mesh.map(hub => hub.hubId), ["hub-m"]);
  const plain = mergeTopology(toHubGroup({ primary: HUB }), topology({ endpoints: ["http://plain.example", "javascript:alert(1)"], tlsPort: undefined, fp: undefined, mesh: [] }));
  assert.deepEqual(urls(plain), [HUB]);
});

test("address edits validate input and protect the address in use", () => {
  const group = toHubGroup({ primary: HUB, alt: ["https://hub.example/"] });
  const error = (edit: AddressEdit, inUse?: string) => {
    const result = editAddresses(group, edit, inUse);
    return result.ok ? undefined : result.error;
  };
  assert.equal(error({ action: "add", url: "ftp://hub.example" }), "scheme");
  assert.equal(error({ action: "add", url: "https://user@hub.example" }), "invalid");
  assert.equal(error({ action: "add", url: "HTTPS://HUB.example:443" }), "duplicate");
  assert.equal(error({ action: "add", url: "https://new.example", pin: "short" }), "pin");
  assert.equal(error({ action: "add", url: "http://new.example", pin: PIN }), "pin");
  assert.equal(error({ action: "remove", url: HUB }), "fixed");
  assert.equal(error({ action: "remove", url: "https://hub.example/" }, "https://hub.example/"), "in_use");
  assert.equal(error({ action: "disable", url: "https://missing.example/" }), "invalid");
  assert.equal(edited(group, { action: "add", url: "new.example", pin: PIN }).addresses[2]?.pin, PIN);
  assert.deepEqual(urls(edited(group, { action: "remove", url: "https://hub.example" })), [HUB]);
  const single = editAddresses(toHubGroup({ primary: HUB }), { action: "disable", url: HUB });
  assert.deepEqual(single, { ok: false, error: "last" });
  const mesh = mergeTopology(group, topology());
  assert.deepEqual(editAddresses(mesh, { action: "remove", url: "https://203.0.113.5:18662/" }), { ok: false, error: "fixed" });
});

test("a link that names another hub for a saved address is recognized, and a linked hub's own link is not", () => {
  const group = toHubGroup({ primary: "https://alpha.example/", hubId: "hub-a", alt: ["https://alpha-lan.example/"], via: ["https://beta.example/"] });
  const names = (...params: (readonly [string, string])[]) => namesOtherHub(group, pairing(params));
  assert.equal(names(["url", "https://alpha.example"], ["hub", "hub-x"]), true);
  assert.equal(names(["url", "https://new.example"], ["alt", "https://alpha-lan.example"], ["hub", "hub-x"]), true);
  assert.equal(names(["url", "https://beta.example"], ["hub", "hub-b"], ["via", "https://alpha.example"]), false);
  assert.equal(names(["url", "https://alpha.example"], ["hub", "hub-a"]), false);
  assert.equal(names(["url", "https://alpha.example"]), false);
});

test("joining two saved groups keeps the user's own entry over a reported one", () => {
  const spare = "https://spare.example/";
  const target = toHubGroup({ primary: HUB, hubId: "hub-a", addresses: [{ url: HUB, source: "paired", enabled: true }, { url: spare, source: "mesh", enabled: true }] });
  const other = toHubGroup({ primary: spare, hubId: "hub-a", addresses: [{ url: spare, source: "manual", enabled: false, pin: PIN }] });
  assert.deepEqual(combineGroups(target, other).addresses[1], other.addresses[0]);
});
