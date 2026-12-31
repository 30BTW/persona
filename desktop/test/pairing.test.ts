import assert from "node:assert/strict";
import test from "node:test";
import { pairingIsKnown, parsePairingLink } from "../src/pairing.js";
import { NEEDS_YOU_OVERLAY } from "../src/badge-art.js";
import { toHubGroup } from "../src/hub-group.js";

const PIN = "A".repeat(43);
const NEXT = "B".repeat(43);
const strict = { allowLoopbackHTTP: false };

function link(params: readonly (readonly [string, string])[]): string {
  return `persona://pair?${new URLSearchParams(params.map(([name, value]): [string, string] => [name, value]))}`;
}

function known(group: Parameters<typeof toHubGroup>[0], raw: string, options = strict, pins = {}): boolean {
  const input = parsePairingLink(raw, options);
  assert.ok(input, raw);
  return pairingIsKnown(toHubGroup(group, pins), input);
}

test("only complete app pairing links are parsed, with the token kept out of the query", () => {
  const parsed = parsePairingLink("persona://pair/?url=https%3A%2F%2Fhub.example%2Fpersona&token=jp_slash", strict);
  assert.equal(parsed?.hub.url.href, "https://hub.example/persona/");
  assert.equal(parsed?.initialURL, "https://hub.example/persona/#token=jp_slash");
  for (const raw of [
    "persona://pair?url=https%3A%2F%2Fhub.example&token=",
    "persona://pair/extra?url=https%3A%2F%2Fhub.example&token=jp_extra",
    "persona://link?url=https%3A%2F%2Fhub.example&token=jp_link",
    "https://hub.example/?token=jp_example",
    "https://hub.example/",
  ]) assert.equal(parsePairingLink(raw, strict), undefined, raw);
});

test("a link signs in directly only when every address and key is already saved for the hub", () => {
  const group = { primary: "https://hub.example/", hubId: "hub-a", alt: ["https://192.0.2.10:18662/"], via: ["https://member.example/"] };
  const base = [["url", "https://hub.example"], ["hub", "hub-a"], ["token", "jp_known"]] as const;
  assert.equal(known(group, link(base)), true);
  assert.equal(known(group, link([...base, ["via", "https://member.example"]])), true);
  assert.equal(known(group, link([...base, ["alt", "https://new.example"]])), false);
  assert.equal(known(group, link([...base, ["via", "https://other-member.example"]])), false);
  assert.equal(known(group, link([["url", "https://hub.example"], ["hub", "hub-b"], ["token", "jp_other"]])), false);
  assert.equal(known(group, link([["url", "https://other.example"], ["token", "jp_other"]])), false);

  const direct = [["url", "http://192.0.2.10:18660"], ["tls", "18662"], ["hub", "hub-a"], ["token", "jp_pin"]] as const;
  const pins = { "https://192.0.2.10:18662": PIN };
  assert.equal(known(group, link([...direct, ["fp", PIN]]), strict, pins), true);
  assert.equal(known(group, link([...direct, ["fp", NEXT]]), strict, pins), false);
  assert.equal(known(group, link([...direct, ["fp", PIN], ["fp_next", NEXT]]), strict, pins), false);
});

test("a pairing link without a hub id matches the active LAN address, and plain linked hubs are dropped", () => {
  const raw = "persona://pair?url=https://hub.example/persona&alt=http://home.example:18660/persona&token=jp_lan";
  assert.equal(known({ primary: "http://home.example:18660/persona/", alt: ["https://hub.example/persona/"] }, raw), true);
  assert.equal(known({ primary: "http://home.example:18660/" }, raw), false);

  const viaPlain = "persona://pair?url=https%3A%2F%2Fcenter.example&hub=hub-a&via=http%3A%2F%2Fmember.example.com&token=jp_via";
  assert.deepEqual(parsePairingLink(viaPlain, { allowLoopbackHTTP: true })?.via ?? [], []);
  const viaLoopback = "persona://pair?url=http%3A%2F%2F127.0.0.1%3A18660&hub=hub-a&via=http%3A%2F%2F127.0.0.1%3A18661&token=jp_loop";
  assert.deepEqual(parsePairingLink(viaLoopback, strict)?.via ?? [], []);
  assert.equal(parsePairingLink(viaLoopback, { allowLoopbackHTTP: true })?.via?.[0]?.url.href, "http://127.0.0.1:18661/");
});

test("the Windows overlay is a visible local asset", () => {
  assert.ok(NEEDS_YOU_OVERLAY.startsWith("data:image/svg+xml;base64,"));
  const svg = Buffer.from(NEEDS_YOU_OVERLAY.split(",")[1]!, "base64").toString("utf8");
  assert.match(svg, /<circle[^>]*fill="#df3f3f"/);
});
