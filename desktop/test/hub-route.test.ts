import assert from "node:assert/strict";
import { createHash, createSign, generateKeyPairSync } from "node:crypto";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { createServer as createHTTPServer } from "node:http";
import { createServer as createHTTPSServer } from "node:https";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { parseConnectInput, usesViaPairing, withInitialToken } from "../src/connect-input.js";
import {
  CENTER_GRACE_MS,
  CENTER_RECHECK_MS,
  HubRouteController,
  buildSavedHubRoute,
  classifyHealthResponse,
  inspectCandidate,
  isConnectivityFailureError,
  pairingCandidates,
  parseSavedHubRoute,
  pickRoute,
  preferredCandidates,
  probePairing,
  routeCandidates,
} from "../src/hub-route.js";
import type { CandidateInspector, RouteCandidate } from "../src/hub-route.js";
import { JSONStore } from "../src/store.js";
import { parseHubAddress } from "../src/urls.js";

const source = (name: string) => readFile(join(import.meta.dirname, "..", "..", "src", name), "utf8");

function derLength(len: number): Buffer {
  if (len < 0x80) return Buffer.from([len]);
  const bytes: number[] = [];
  let n = len;
  while (n > 0) {
    bytes.unshift(n & 0xff);
    n >>= 8;
  }
  return Buffer.from([0x80 | bytes.length, ...bytes]);
}
const derTag = (tag: number, content: Buffer): Buffer => Buffer.concat([Buffer.from([tag]), derLength(content.length), content]);
const derSequence = (...items: Buffer[]): Buffer => derTag(0x30, Buffer.concat(items));
const derBitString = (content: Buffer): Buffer => derTag(0x03, Buffer.concat([Buffer.from([0x00]), content]));
const derOID = (oidBytes: number[]): Buffer => derTag(0x06, Buffer.from(oidBytes));

function makeSelfSignedCert(): { key: string; cert: string; pin: string } {
  const { publicKey, privateKey } = generateKeyPairSync("ec", { namedCurve: "prime256v1" });
  const spki = publicKey.export({ type: "spki", format: "der" });
  const pin = createHash("sha256").update(spki).digest("base64url");
  const sigAlg = derSequence(derOID([0x2a, 0x86, 0x48, 0xce, 0x3d, 0x04, 0x03, 0x02]));
  const cn = derSequence(derTag(0x31, derSequence(derOID([0x55, 0x04, 0x03]), derTag(0x0c, Buffer.from("127.0.0.1", "utf8")))));
  const validity = derSequence(
    derTag(0x17, Buffer.from("250101000000Z", "ascii")),
    derTag(0x17, Buffer.from("350101000000Z", "ascii")),
  );
  const tbs = derSequence(derTag(0xa0, derTag(0x02, Buffer.from([0x02]))), derTag(0x02, Buffer.from([0x01])), sigAlg, cn, validity, cn, spki);
  const signature = createSign("SHA256").update(tbs).sign(privateKey);
  const certDer = derSequence(tbs, sigAlg, derBitString(signature));
  const b64 = certDer.toString("base64").match(/.{1,64}/g)!.join("\n");
  return {
    key: privateKey.export({ type: "pkcs8", format: "pem" }).toString(),
    cert: `-----BEGIN CERTIFICATE-----\n${b64}\n-----END CERTIFICATE-----\n`,
    pin,
  };
}

class FakeClock {
  nowMs = 1_000_000;
  private nextId = 1;
  private readonly timers = new Map<number, { due: number; fn: () => void }>();

  readonly setTimer = (fn: () => void, ms: number): ReturnType<typeof setTimeout> => {
    const id = this.nextId++;
    this.timers.set(id, { due: this.nowMs + ms, fn });
    return id as unknown as ReturnType<typeof setTimeout>;
  };

  readonly clearTimer = (handle: ReturnType<typeof setTimeout>): void => {
    this.timers.delete(handle as unknown as number);
  };

  readonly now = (): number => this.nowMs;

  get pendingCount(): number { return this.timers.size; }

  async advance(ms: number): Promise<void> {
    this.nowMs += ms;
    while (true) {
      let next: { id: number; due: number; fn: () => void } | undefined;
      for (const [id, entry] of this.timers) {
        if (entry.due <= this.nowMs && (!next || entry.due < next.due)) {
          next = { id, ...entry };
        }
      }
      if (!next) break;
      this.timers.delete(next.id);
      next.fn();
      await new Promise(resolve => setImmediate(resolve));
    }
  }
}

test("classifyHealthResponse accepts matching hub_id or member center.hub_id and rejects unrelated hubs", () => {
  const direct = classifyHealthResponse(200, JSON.stringify({ ok: true, hub_id: "hub-center", hub_name: "Center" }), "hub-center", true);
  assert.equal(direct.outcome, "answers");
  assert.deepEqual(direct.identity, { hubId: "hub-center", hubName: "Center" });

  const memberAllowed = classifyHealthResponse(
    200,
    JSON.stringify({ ok: true, hub_id: "hub-member", hub_name: "Member", center: { hub_id: "hub-center" } }),
    "hub-center",
    true,
  );
  assert.equal(memberAllowed.outcome, "answers");
  assert.deepEqual(memberAllowed.identity, { hubId: "hub-member", hubName: "Member", centerHubId: "hub-center" });

  const memberDisallowed = classifyHealthResponse(
    200,
    JSON.stringify({ ok: true, hub_id: "hub-member", center: { hub_id: "hub-center" } }),
    "hub-center",
    false,
  );
  assert.equal(memberDisallowed.outcome, "not_your_hub");

  const wrongHub = classifyHealthResponse(
    200,
    JSON.stringify({ ok: true, hub_id: "hub-other", center: { hub_id: "hub-wrong-center" } }),
    "hub-center",
    true,
  );
  assert.equal(wrongHub.outcome, "not_your_hub");

  const notOk = classifyHealthResponse(200, JSON.stringify({ ok: false, hub_id: "hub-center" }), "hub-center", true);
  assert.equal(notOk.outcome, "unreachable");

  const missingIds = classifyHealthResponse(200, JSON.stringify({ ok: true }), "hub-center", true);
  assert.equal(missingIds.outcome, "unreachable");

  const non200 = classifyHealthResponse(503, JSON.stringify({ code: "center_unreachable", center: { hub_id: "hub-center" } }), "hub-center", true);
  assert.equal(non200.outcome, "unreachable");

  const badJSON = classifyHealthResponse(200, "not-json", "hub-center", true);
  assert.equal(badJSON.outcome, "unreachable");
});

test("probePairing prefers center within grace, finishes immediately when center fails, and picks member when center hangs", async () => {
  const link = parseConnectInput(
    "persona://pair?url=https%3A%2F%2Fcenter.example.com&token=jp_1&hub=hub-center&alt=https%3A%2F%2Falt.example.com&via=https%3A%2F%2Fmember.example.com",
  );
  assert.equal(usesViaPairing(link), true);
  if (!usesViaPairing(link)) throw new Error("expected via pairing");
  const candidates = pairingCandidates(link);
  assert.deepEqual(
    candidates.map(c => ({ url: c.hub.url.href, center: c.center, address: c.address, allowCenter: c.allowCenter })),
    [
      { url: "https://center.example.com/", center: true, address: 0, allowCenter: true },
      { url: "https://alt.example.com/", center: true, address: 1, allowCenter: true },
      { url: "https://member.example.com/", center: false, address: 0, allowCenter: true },
    ],
  );

  // 1. Member answers first, center answers within grace -> center wins.
  const centerWins = await probePairing(candidates, {
    graceMs: 120,
    inspect: async c => {
      if (c.hub.url.href === "https://member.example.com/") {
        return { outcome: "answers", identity: { hubId: "hub-member", centerHubId: "hub-center" } };
      }
      if (c.hub.url.href === "https://center.example.com/") {
        await new Promise(resolve => setTimeout(resolve, 25));
        return { outcome: "answers", identity: { hubId: "hub-center" } };
      }
      return { outcome: "unreachable" };
    },
  });
  assert.equal(centerWins.winner?.hub.url.href, "https://center.example.com/");

  // 2. Center and alt fail immediately while member answers -> returns immediately without waiting full grace.
  const start = Date.now();
  const memberFast = await probePairing(candidates, {
    graceMs: 5_000,
    inspect: async c => {
      if (c.hub.url.href === "https://member.example.com/") {
        return { outcome: "answers", identity: { hubId: "hub-member", centerHubId: "hub-center" } };
      }
      return { outcome: "unreachable" };
    },
  });
  assert.equal(memberFast.winner?.hub.url.href, "https://member.example.com/");
  assert.ok(Date.now() - start < 1_000, "must not wait full grace when better-ranked probes already failed");

  // 3. Center hangs, member answers -> member wins after grace and hanging center probe is aborted.
  let centerAborted = false;
  const memberAfterGrace = await probePairing(candidates, {
    graceMs: 40,
    inspect: async (c, signal) => {
      if (c.hub.url.href === "https://member.example.com/") {
        return { outcome: "answers", identity: { hubId: "hub-member", centerHubId: "hub-center" } };
      }
      if (c.hub.url.href === "https://center.example.com/") {
        await new Promise<void>(resolve => {
          signal.addEventListener("abort", () => { centerAborted = true; resolve(); }, { once: true });
        });
        return { outcome: "unreachable" };
      }
      return { outcome: "unreachable" };
    },
  });
  assert.equal(memberAfterGrace.winner?.hub.url.href, "https://member.example.com/");
  assert.equal(centerAborted, true);

  // 4. All candidates report another hub -> rejected with not_your_hub and no winner.
  const rejected = await probePairing(candidates, {
    graceMs: 40,
    inspect: async () => ({ outcome: "not_your_hub", identity: { hubId: "hub-intruder" } }),
  });
  assert.equal(rejected.winner, undefined);
  assert.equal(rejected.tried.every(t => t.outcome === "not_your_hub"), true);
});

test("alt-only pairing checks the named hub's own identity before handing off the token", async () => {
  const parsed = parseConnectInput(
    "persona://pair?url=https://hub.example&alt=http://home.example:18660&hub=hub-home&token=jp_example",
  );
  assert.equal(parsed.kind, "hub");
  const candidates = pairingCandidates(parsed);
  const inspectHealth = (body: object): CandidateInspector => async candidate => candidate.address === 0
    ? { outcome: "unreachable" }
    : classifyHealthResponse(200, JSON.stringify(body), candidate.hubId, candidate.allowCenter);
  const paired = await probePairing(candidates, { inspect: inspectHealth({ ok: true, hub_id: "hub-home" }) });
  assert.ok(paired.winner);
  assert.equal(withInitialToken(paired.winner.hub, parsed.initialURL), "http://home.example:18660/#token=jp_example");

  const otherHub = await probePairing(candidates, {
    inspect: inspectHealth({ ok: true, hub_id: "hub-other", center: { hub_id: "hub-home" } }),
  });
  assert.equal(otherHub.winner, undefined);
  assert.equal(otherHub.tried[1]?.outcome, "not_your_hub");
  const unnamed = await probePairing(candidates, { inspect: inspectHealth({ ok: true }) });
  assert.equal(unnamed.winner, undefined);
});

test("alt-only pairing without a hub id saves addresses and pins for startup and live failover", async t => {
  const dir = await mkdtemp(join(tmpdir(), "persona-alt-route-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const store = new JSONStore(join(dir, "desktop-state.json"));

  const primary = "https://hub.example/persona/";
  const lan = "http://home.example:18660/";
  const tls = "https://home.example:18662/";
  const fp = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
  const parsed = parseConnectInput(
    `persona://pair?url=${primary}&alt=${lan}&alt=${tls}&tls=18662&fp=${fp}&token=jp_example`,
  );
  assert.equal(parsed.kind, "hub");
  assert.equal(parsed.hubId, undefined);
  assert.equal(parsed.via, undefined);
  const candidates = pairingCandidates(parsed);
  const reachable = new Set([lan]);
  const inspect: CandidateInspector = async c => reachable.has(c.hub.url.href)
    ? classifyHealthResponse(200, '{"ok":true}', c.hubId, c.allowCenter)
    : { outcome: "unreachable" };

  const paired = await probePairing(candidates, { inspect });
  assert.equal(paired.winner?.hub.url.href, lan);
  assert.deepEqual(candidates[2]?.pin, { origin: new URL(tls).origin, fp });
  const savedRoute = buildSavedHubRoute({ primary: parsed.hub, alt: parsed.alt ?? [] });
  await store.update({ hub: primary, hubRoute: savedRoute, pins: parsed.altPins });

  const saved = await store.read<{ hub: string; hubRoute: unknown; pins: Record<string, string> }>();
  assert.ok(saved);
  const restored = parseSavedHubRoute(saved.hubRoute, { expectedPrimary: parseHubAddress(saved.hub) });
  assert.deepEqual(restored, { primary, alt: [lan, tls] });
  assert.ok(restored);
  const restoredCandidates = routeCandidates(restored, saved.pins);
  assert.deepEqual(restoredCandidates[2]?.pin, candidates[2]?.pin);
  const startup = await pickRoute(restoredCandidates, { inspect });
  assert.equal(startup?.hub.url.href, lan);
  assert.ok(startup);

  const controller = new HubRouteController({ route: restored, active: startup.hub, pins: saved.pins, inspect, onReroute: async () => true });
  t.after(() => controller.stop());
  reachable.add(primary);
  await controller.recheckPreferred();
  assert.equal(controller.active.url.href, primary);
  reachable.delete(primary);
  await controller.handleActiveFailure();
  assert.equal(controller.active.url.href, lan);
});

test("an alt address does not enable via members without a hub id", () => {
  const parsed = parseConnectInput(
    "persona://pair?url=https://hub.example&alt=http://home.example:18660&via=https://member.example&token=jp_example",
  );
  assert.equal(parsed.kind, "hub");
  assert.deepEqual(pairingCandidates(parsed).map(c => c.hub.url.href), ["https://hub.example/", "http://home.example:18660/"]);
});

test("inspectCandidate probes real local HTTP member and pinned HTTPS center without sending tokens", async t => {
  const seenRequests: Array<{ path: string; auth: string | undefined }> = [];
  const memberServer = createHTTPServer((req, res) => {
    seenRequests.push({ path: req.url ?? "", auth: req.headers.authorization });
    if (req.url === "/persona/api/v1/health") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ ok: true, hub_id: "hub-member", hub_name: "Cloud Member", center: { hub_id: "hub-center" } }));
      return;
    }
    res.writeHead(404);
    res.end();
  });
  const wrongServer = createHTTPServer((req, res) => {
    if (req.url === "/api/v1/health") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ ok: true, hub_id: "hub-other" }));
      return;
    }
    res.writeHead(404);
    res.end();
  });
  const redirectServer = createHTTPServer((_req, res) => {
    res.writeHead(302, { location: "https://example.com/api/v1/health" });
    res.end();
  });
  const hugeServer = createHTTPServer((_req, res) => {
    res.writeHead(200, { "content-type": "application/json" });
    res.end(`{"ok":true,"hub_id":"hub-center","pad":"${"x".repeat(70_000)}"}`);
  });

  const centerCert = makeSelfSignedCert();
  const wrongCert = makeSelfSignedCert();
  const pinnedCenterServer = createHTTPSServer({ key: centerCert.key, cert: centerCert.cert }, (req, res) => {
    if (req.url === "/api/v1/health") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ ok: true, hub_id: "hub-center", hub_name: "Home Center" }));
      return;
    }
    res.writeHead(404);
    res.end();
  });

  await Promise.all([
    new Promise<void>(resolve => memberServer.listen(0, "127.0.0.1", resolve)),
    new Promise<void>(resolve => wrongServer.listen(0, "127.0.0.1", resolve)),
    new Promise<void>(resolve => redirectServer.listen(0, "127.0.0.1", resolve)),
    new Promise<void>(resolve => hugeServer.listen(0, "127.0.0.1", resolve)),
    new Promise<void>(resolve => pinnedCenterServer.listen(0, "127.0.0.1", resolve)),
  ]);
  t.after(() => {
    memberServer.close();
    wrongServer.close();
    redirectServer.close();
    hugeServer.close();
    pinnedCenterServer.close();
  });

  const memberPort = (memberServer.address() as AddressInfo).port;
  const wrongPort = (wrongServer.address() as AddressInfo).port;
  const redirectPort = (redirectServer.address() as AddressInfo).port;
  const hugePort = (hugeServer.address() as AddressInfo).port;
  const centerPort = (pinnedCenterServer.address() as AddressInfo).port;

  // Member-only pairing over loopback HTTP when center is closed/unreachable.
  const pairLink = parseConnectInput(
    `persona://pair?url=http%3A%2F%2F127.0.0.1%3A1&token=jp_secret_tok&hub=hub-center&via=http%3A%2F%2F127.0.0.1%3A${wrongPort}&via=http%3A%2F%2F127.0.0.1%3A${memberPort}%2Fpersona`,
    { allowLoopbackHTTP: true },
  );
  assert.equal(usesViaPairing(pairLink), true);
  if (!usesViaPairing(pairLink)) throw new Error("expected via pairing");
  const probed = await probePairing(pairingCandidates(pairLink), { graceMs: 100 });
  assert.equal(probed.winner?.hub.url.href, `http://127.0.0.1:${memberPort}/persona/`);
  assert.equal(probed.identity?.hubId, "hub-member");
  assert.equal(probed.identity?.centerHubId, "hub-center");
  assert.deepEqual(seenRequests, [{ path: "/persona/api/v1/health", auth: undefined }]);
  assert.equal(withInitialToken(probed.winner!.hub, pairLink.initialURL), `http://127.0.0.1:${memberPort}/persona/#token=jp_secret_tok`);

  // Redirect on health is not followed, and oversized health responses (> 64 KB) are rejected.
  const redirResult = await inspectCandidate({
    hub: parseHubAddress(`http://127.0.0.1:${redirectPort}/`),
    center: false,
    address: 0,
    hubId: "hub-center",
    allowCenter: true,
  });
  assert.equal(redirResult.outcome, "unreachable");

  const hugeResult = await inspectCandidate({
    hub: parseHubAddress(`http://127.0.0.1:${hugePort}/`),
    center: true,
    address: 0,
    hubId: "hub-center",
    allowCenter: true,
  });
  assert.equal(hugeResult.outcome, "unreachable");

  // Direct TLS center with matching SPKI pin passes; mismatched pin fails closed; unpinned self-signed member fails closed.
  const pinnedCandidate: RouteCandidate = {
    hub: parseHubAddress(`https://127.0.0.1:${centerPort}/`),
    center: true,
    address: 0,
    hubId: "hub-center",
    allowCenter: true,
    pin: { origin: `https://127.0.0.1:${centerPort}`, fp: centerCert.pin },
  };
  const pinMatch = await inspectCandidate(pinnedCandidate);
  assert.equal(pinMatch.outcome, "answers");
  assert.equal(pinMatch.identity?.hubId, "hub-center");

  const pinMismatch = await inspectCandidate({
    ...pinnedCandidate,
    pin: { origin: `https://127.0.0.1:${centerPort}`, fp: wrongCert.pin },
  });
  assert.equal(pinMismatch.outcome, "tls_error");

  const unpinnedSelfSigned = await inspectCandidate({
    hub: parseHubAddress(`https://127.0.0.1:${centerPort}/`),
    center: false,
    address: 0,
    hubId: "hub-center",
    allowCenter: true,
  });
  assert.equal(unpinnedSelfSigned.outcome, "tls_error");
});

test("SavedHubRoute persists through JSONStore and pickRoute routes cold starts through member or center", async t => {
  const dir = await mkdtemp(join(tmpdir(), "persona-route-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const store = new JSONStore(join(dir, "desktop-state.json"));

  const center = parseHubAddress("https://center.internal:18662/");
  const member = parseHubAddress("https://member.example.com/");
  const savedRoute = buildSavedHubRoute({ primary: center, hubId: "hub-center", via: [member] });
  assert.ok(savedRoute);
  await store.update({ hub: center.url.href, hubRoute: savedRoute });

  const raw = await store.read<{ hub?: string; hubRoute?: unknown }>();
  const restored = parseSavedHubRoute(raw?.hubRoute, { expectedPrimary: center });
  assert.deepEqual(restored, {
    primary: "https://center.internal:18662/",
    hubId: "hub-center",
    via: ["https://member.example.com/"],
  });

  // Stale route does not attach to an overridden or manually changed hub.
  assert.equal(parseSavedHubRoute(raw?.hubRoute, { expectedPrimary: parseHubAddress("https://other.example.com/") }), undefined);

  // A pairing with no alternate address saves no hubRoute.
  assert.equal(buildSavedHubRoute({ primary: center, hubId: "hub-center" }), undefined);

  const candidates = routeCandidates(restored!);
  assert.equal(candidates.length, 2);
  assert.equal(candidates[0]!.allowCenter, false);
  assert.equal(candidates[1]!.allowCenter, true);

  // Cold start when center is unreachable -> falls back to member.
  const viaMember = await pickRoute(candidates, {
    graceMs: 50,
    inspect: async c => (c.hub.url.href === member.url.href ? { outcome: "answers", identity: { hubId: "hub-member", centerHubId: "hub-center" } } : { outcome: "unreachable" }),
  });
  assert.equal(viaMember?.hub.url.href, member.url.href);

  // Cold start when center is back -> prefers center.
  const viaCenter = await pickRoute(candidates, {
    graceMs: 50,
    inspect: async () => ({ outcome: "answers", identity: { hubId: "hub-center" } }),
  });
  assert.equal(viaCenter?.hub.url.href, center.url.href);

  // Cold start when nothing responds -> falls back to primary.
  const noneUp = await pickRoute(candidates, {
    graceMs: 50,
    inspect: async () => ({ outcome: "unreachable" }),
  });
  assert.equal(noneUp?.hub.url.href, center.url.href);

  // Single candidate skips probing completely.
  let probeCalls = 0;
  const single = await pickRoute([candidates[0]!], {
    inspect: async () => { probeCalls++; return { outcome: "unreachable" }; },
  });
  assert.equal(single?.hub.url.href, center.url.href);
  assert.equal(probeCalls, 0);
});

test("HubRouteController falls back to member on center outage and returns to center on 5-minute recovery", async () => {
  const clock = new FakeClock();
  const center = parseHubAddress("https://center.internal:18662/");
  const member = parseHubAddress("https://member.example.com/");
  const route = buildSavedHubRoute({ primary: center, hubId: "hub-center", via: [member] })!;

  let centerOnline = false;
  let memberOnline = true;
  let allowRecheck = true;
  const reroutes: string[] = [];
  const probed: string[] = [];

  const inspect: CandidateInspector = async c => {
    probed.push(c.hub.url.href);
    if (c.hub.url.href === center.url.href) {
      return centerOnline ? { outcome: "answers", identity: { hubId: "hub-center" } } : { outcome: "unreachable" };
    }
    if (c.hub.url.href === member.url.href) {
      return memberOnline ? { outcome: "answers", identity: { hubId: "hub-member", centerHubId: "hub-center" } } : { outcome: "unreachable" };
    }
    return { outcome: "unreachable" };
  };

  // Start paired on member while center is unreachable.
  const controller = new HubRouteController({
    route,
    active: member,
    inspect,
    graceMs: 20,
    recheckMs: CENTER_RECHECK_MS,
    failoverCooldownMs: 10_000,
    canRecheck: () => allowRecheck,
    onReroute: async target => {
      reroutes.push(target.hub.url.href);
      return true;
    },
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
    now: clock.now,
  });

  assert.equal(CENTER_GRACE_MS, 1_500);
  assert.equal(CENTER_RECHECK_MS, 5 * 60 * 1_000);
  assert.equal(controller.onFallback, true);
  assert.deepEqual(preferredCandidates(routeCandidates(route), member).map(c => c.hub.url.href), [center.url.href]);

  controller.start();
  assert.equal(clock.pendingCount, 1);

  // First 5-minute tick: center still down -> stays on member and reschedules.
  await clock.advance(CENTER_RECHECK_MS);
  assert.deepEqual(reroutes, []);
  assert.equal(controller.active.url.href, member.url.href);
  assert.equal(clock.pendingCount, 1);

  // Center recovers, but canRecheck is false (e.g. live call / screen locked) -> defers switch-back.
  centerOnline = true;
  allowRecheck = false;
  await clock.advance(CENTER_RECHECK_MS);
  assert.deepEqual(reroutes, []);
  assert.equal(controller.active.url.href, member.url.href);

  // Next 5-minute tick with canRecheck true -> probes center, switches back once, stops recheck timer!
  allowRecheck = true;
  await clock.advance(CENTER_RECHECK_MS);
  assert.deepEqual(reroutes, [center.url.href]);
  assert.equal(controller.active.url.href, center.url.href);
  assert.equal(controller.onFallback, false);
  assert.equal(clock.pendingCount, 0);

  // Transient error while center is still healthy -> stays on center (no spurious switch to member).
  await controller.handleActiveFailure();
  assert.deepEqual(reroutes, [center.url.href]);
  assert.equal(controller.active.url.href, center.url.href);

  // Advance past cooldown; center goes down -> handleActiveFailure falls back to member and resumes 5-minute recheck.
  clock.nowMs += 15_000;
  centerOnline = false;
  await controller.handleActiveFailure();
  assert.deepEqual(reroutes, [center.url.href, member.url.href]);
  assert.equal(controller.active.url.href, member.url.href);
  assert.equal(controller.onFallback, true);
  assert.equal(clock.pendingCount, 1);

  // Explicit on-demand recheck (e.g. resume / unlock) when center is back switches immediately.
  centerOnline = true;
  await controller.recheckPreferred();
  assert.deepEqual(reroutes, [center.url.href, member.url.href, center.url.href]);
  assert.equal(controller.active.url.href, center.url.href);
  assert.equal(clock.pendingCount, 0);

  controller.stop();
  assert.ok(probed.length > 0);
});

test("HubRouteController keeps a healthy active member instead of flip-flopping and fails over when it drops", async () => {
  const clock = new FakeClock();
  const center = parseHubAddress("https://center.internal:18662/");
  const member1 = parseHubAddress("https://member1.example.com/");
  const member2 = parseHubAddress("https://member2.example.com/");
  const route = buildSavedHubRoute({ primary: center, hubId: "hub-center", via: [member1, member2] })!;

  let member1Online = true;
  const reroutes: string[] = [];
  const controller = new HubRouteController({
    route,
    active: member1,
    graceMs: 30,
    failoverCooldownMs: 10_000,
    inspect: async c => {
      if (c.hub.url.href === member2.url.href) {
        return { outcome: "answers", identity: { hubId: "hub-member-2", centerHubId: "hub-center" } };
      }
      if (c.hub.url.href === member1.url.href) {
        await new Promise(resolve => setTimeout(resolve, 10));
        return member1Online
          ? { outcome: "answers", identity: { hubId: "hub-member-1", centerHubId: "hub-center" } }
          : { outcome: "unreachable" };
      }
      return { outcome: "unreachable" };
    },
    onReroute: async target => {
      reroutes.push(target.hub.url.href);
      return true;
    },
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
    now: clock.now,
  });

  // Even when member2 answers slightly faster, healthy active member1 stays put.
  await controller.handleActiveFailure();
  assert.deepEqual(reroutes, []);
  assert.equal(controller.active.url.href, member1.url.href);

  // When member1 actually goes down, failover moves to member2.
  clock.nowMs += 15_000;
  member1Online = false;
  await controller.handleActiveFailure();
  assert.deepEqual(reroutes, [member2.url.href]);
  assert.equal(controller.active.url.href, member2.url.href);
  controller.stop();
});

test("isConnectivityFailureError distinguishes network outages from aborts", () => {
  assert.equal(isConnectivityFailureError("ERR_CONNECTION_REFUSED"), true);
  assert.equal(isConnectivityFailureError("ERR_CONNECTION_TIMED_OUT"), true);
  assert.equal(isConnectivityFailureError("ERR_NAME_NOT_RESOLVED"), true);
  assert.equal(isConnectivityFailureError("ERR_ADDRESS_UNREACHABLE"), true);
  assert.equal(isConnectivityFailureError("ERR_NETWORK_CHANGED"), true);
  assert.equal(isConnectivityFailureError("ERR_ABORTED"), false);
  assert.equal(isConnectivityFailureError("ERR_CERT_AUTHORITY_INVALID"), false);
});

test("main.ts probes every multi-address pairing before loading and wires saved route recovery", async () => {
  const main = await source("main.ts");
  assert.match(main, /const candidates = pairingCandidates\([^;]+\);\s+if \(candidates.length > 1\) \{/, "connect must probe when any alternate address is eligible");
  assert.match(main, /probePairing\(candidates,/);
  assert.match(main, /hubRoute/, "main.ts must persist and restore saved route candidates");
  assert.match(main, /HubRouteController/, "main.ts must drive member fallback and center recovery");
  assert.match(main, /!live\.busy\(\)/, "center recovery must not interrupt a live call or meeting recording");
});
