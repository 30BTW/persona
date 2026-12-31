import assert from "node:assert/strict";
import type { NetworkInterfaceInfo } from "node:os";
import test from "node:test";
import { networkFingerprint, watchNetwork } from "../src/network-watch.js";

function address(value: string, internal = false): NetworkInterfaceInfo {
  return { address: value, netmask: "255.255.255.0", family: "IPv4", mac: "00:00:00:00:00:00", internal, cidr: `${value}/24` };
}

test("the network fingerprint follows connectivity and addresses, not interface order or loopback", () => {
  const home = networkFingerprint(true, { en0: [address("192.0.2.5")], utun3: [address("198.51.100.2")] });
  assert.equal(networkFingerprint(true, { utun3: [address("198.51.100.2")], lo0: [address("127.0.0.1", true)], en0: [address("192.0.2.5")] }), home);
  assert.notEqual(networkFingerprint(false, { en0: [address("192.0.2.5")], utun3: [address("198.51.100.2")] }), home);
  assert.notEqual(networkFingerprint(true, { en0: [address("192.0.2.5")] }), home);
  assert.notEqual(networkFingerprint(true, { en0: [address("203.0.113.9")], utun3: [address("198.51.100.2")] }), home);
});

test("the network watch reports each change once and stops on request", t => {
  t.mock.timers.enable({ apis: ["setInterval"] });
  let current = "a";
  let changes = 0;
  const stop = watchNetwork({ read: () => current, changed: () => { changes++; }, intervalMs: 1_000 });
  t.mock.timers.tick(3_000);
  assert.equal(changes, 0);
  current = "b";
  t.mock.timers.tick(1_000);
  t.mock.timers.tick(2_000);
  assert.equal(changes, 1);
  stop();
  current = "c";
  t.mock.timers.tick(5_000);
  assert.equal(changes, 1);
});
