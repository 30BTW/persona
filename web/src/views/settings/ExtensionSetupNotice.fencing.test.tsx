// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { resetManagerChoice } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { ExtensionSetupNotice } from "./ExtensionSetupNotice";

interface DetailResult {
  id: string;
  name?: string;
  status?: string;
  manager?: string;
  needs_setup?: string[];
}

interface DetailCall {
  id: number;
  extension: string;
  manager: string;
  owner: string;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: DetailResult) => void;
  reject: (e: Error) => void;
}

const calls: DetailCall[] = [];
let nextCallId = 1;

vi.mock("../../lib/extensions", () => ({
  extensionDetail: (
    extension: string,
    options?: { headers?: Record<string, string>; signal?: AbortSignal },
  ) =>
    new Promise<DetailResult>((resolve, reject) => {
      const entry: DetailCall = {
        id: nextCallId++,
        extension,
        manager: options?.headers?.["X-Persona-Manager"] ?? "",
        owner: credentialOwner(),
        signal: options?.signal,
        settled: false,
        resolve: (v) => {
          entry.settled = true;
          resolve(v);
        },
        reject: (e) => {
          entry.settled = true;
          reject(e);
        },
      };
      calls.push(entry);
    }),
}));

let host: HTMLDivElement;
let root: Root;

const heading = () => host.querySelector("h2")?.textContent ?? null;
const hasFallback = () => host.querySelector('[data-testid="fallback"]') !== null;
const flushMicrotasks = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  nextCallId = 1;
  resetManagerChoice();
  setToken("esn-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  await initI18n("zh-Hans");
});

describe("ExtensionSetupNotice fencing", () => {
  it("synchronously clears stale setup cards across extension, manager, check, and credential-owner switches", async () => {
    await act(async () => setToken("esn-owner-a"));
    await act(async () =>
      root.render(
        <ExtensionSetupNotice check={true} extension="ext-a" manager="mgr-a">
          <div data-testid="fallback">404</div>
        </ExtensionSetupNotice>,
      ),
    );
    await flushMicrotasks();
    expect(calls).toHaveLength(1);
    const callA = calls[0];
    await act(async () =>
      callA.resolve({ id: "ext-a", name: "Alpha Ext", status: "needs_setup", manager: "mgr-a", needs_setup: ["API Key"] }),
    );
    expect(heading()).toContain("Alpha Ext");
    expect(hasFallback()).toBe(false);

    // Switch extension in place to ext-b: Alpha Ext banner must disappear immediately while ext-b loads.
    await act(async () =>
      root.render(
        <ExtensionSetupNotice check={true} extension="ext-b" manager="mgr-a">
          <div data-testid="fallback">404</div>
        </ExtensionSetupNotice>,
      ),
    );
    expect(heading()).toBeNull();
    expect(hasFallback()).toBe(false);
    await flushMicrotasks();
    expect(calls).toHaveLength(2);
    const callB = calls[1];
    expect(callB).toMatchObject({ extension: "ext-b", manager: "mgr-a" });
    await act(async () => callB.resolve({ id: "ext-b", name: "Beta Ext", status: "needs_setup", manager: "mgr-a", needs_setup: ["Token"] }));
    expect(heading()).toContain("Beta Ext");

    // Switch credential owner while check=true: must immediately drop Beta Ext and re-fetch for new owner.
    await act(async () => setPairedToken("esn-owner-b"));
    expect(heading()).toBeNull();
    await flushMicrotasks();
    expect(calls).toHaveLength(3);
    const callOwnerB = calls[2];
    expect(callOwnerB.owner).toBe(credentialOwner());

    // Flip check false -> true on a new extension: stale setup=null must not flash fallback before fetch finishes.
    await act(async () => callOwnerB.resolve({ id: "ext-b", status: "running", manager: "mgr-a" }));
    expect(hasFallback()).toBe(true);

    await act(async () =>
      root.render(
        <ExtensionSetupNotice check={false} extension="ext-b" manager="mgr-a">
          <div data-testid="fallback">404</div>
        </ExtensionSetupNotice>,
      ),
    );
    expect(hasFallback()).toBe(true);

    await act(async () =>
      root.render(
        <ExtensionSetupNotice check={true} extension="ext-b" manager="mgr-a">
          <div data-testid="fallback">404</div>
        </ExtensionSetupNotice>,
      ),
    );
    // Must show Loading (not stale fallback) while fresh check is in flight.
    expect(hasFallback()).toBe(false);
    expect(heading()).toBeNull();
  });

  it("bounded seeded interleaving property holds across extension/manager/owner/check switches and out-of-order responses", async () => {
    const seeds = [47, 79, 109, 149, 181];
    const extensions = ["ext-a", "ext-b"] as const;
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["esn-tok-a", "esn-tok-b"] as const;
    const hits = {
      resolvedSetup: 0,
      resolvedFallback: 0,
      rejectedFallback: 0,
      staleDropped: 0,
      extensionSwitch: 0,
      managerSwitch: 0,
      ownerSwitch: 0,
      checkToggle: 0,
      unmountMidFlight: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`esn-init-s${seed}`));
      let curExt: (typeof extensions)[number] = extensions[0];
      let curMgr: (typeof managers)[number] = managers[0];
      let curCheck = true;
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const model: {
        view: "loading" | "fallback" | "setup";
        setupName: string | null;
      } = {
        view: "loading",
        setupName: null,
      };

      interface Tracked {
        call: DetailCall;
        scopeEpoch: number;
        mountToken: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) tracked.set(c.id, { call: c, scopeEpoch, mountToken });
        }
      };

      const renderCurrent = async () => {
        await act(async () =>
          root.render(
            <ExtensionSetupNotice check={curCheck} extension={curExt} manager={curMgr}>
              <div data-testid="fallback">404</div>
            </ExtensionSetupNotice>,
          ),
        );
        await flushMicrotasks();
        syncNewCalls();
      };
      await renderCurrent();

      const assertInvariants = () => {
        if (!mounted) return;
        if (!curCheck || model.view === "fallback") {
          expect(hasFallback()).toBe(true);
          expect(heading()).toBeNull();
        } else if (model.view === "loading") {
          expect(hasFallback()).toBe(false);
          expect(heading()).toBeNull();
        } else {
          expect(hasFallback()).toBe(false);
          expect(heading()).toContain(model.setupName!);
        }
      };

      for (let step = 0; step < 50; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveCall = pending.find(
          (r) => mounted && curCheck && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken && !r.call.signal?.aborted,
        );
        const staleCalls = pending.filter((r) => r !== liveCall);
        const action = rng.int(100);

        if (!mounted) {
          if (staleCalls.length > 0 && action < 55) {
            const req = rng.pick(staleCalls);
            hits.staleDropped++;
            await act(async () => req.call.resolve({ id: req.call.extension, name: `Name-${req.call.id}`, status: "needs_setup", manager: req.call.manager }));
          } else {
            mounted = true;
            mountToken++;
            scopeEpoch++;
            model.view = curCheck ? "loading" : "fallback";
            model.setupName = null;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 28 && liveCall) {
          const outcome = rng.int(3);
          if (outcome === 0) {
            const name = `Ext-${liveCall.call.id}`;
            model.view = "setup";
            model.setupName = name;
            hits.resolvedSetup++;
            await act(async () =>
              liveCall.call.resolve({ id: liveCall.call.extension, name, status: "needs_setup", manager: liveCall.call.manager, needs_setup: ["Key"] }),
            );
          } else if (outcome === 1) {
            model.view = "fallback";
            model.setupName = null;
            hits.resolvedFallback++;
            await act(async () => liveCall.call.resolve({ id: liveCall.call.extension, status: "running", manager: liveCall.call.manager }));
          } else {
            model.view = "fallback";
            model.setupName = null;
            hits.rejectedFallback++;
            await act(async () => liveCall.call.reject(new Error(`err-${liveCall.call.id}`)));
          }
        } else if (action < 48 && staleCalls.length > 0) {
          const req = rng.pick(staleCalls);
          hits.staleDropped++;
          if (rng.bool(0.7)) {
            await act(async () => req.call.resolve({ id: req.call.extension, name: `Stale-${req.call.id}`, status: "needs_setup", manager: req.call.manager }));
          } else {
            await act(async () => req.call.reject(new Error(`stale-err-${req.call.id}`)));
          }
        } else if (action < 62) {
          curExt = curExt === extensions[0] ? extensions[1] : extensions[0];
          scopeEpoch++;
          model.view = curCheck ? "loading" : "fallback";
          model.setupName = null;
          hits.extensionSwitch++;
          await renderCurrent();
        } else if (action < 74) {
          curMgr = curMgr === managers[0] ? managers[1] : managers[0];
          scopeEpoch++;
          model.view = curCheck ? "loading" : "fallback";
          model.setupName = null;
          hits.managerSwitch++;
          await renderCurrent();
        } else if (action < 84) {
          const tok = rng.pick(tokens);
          scopeEpoch++;
          model.view = curCheck ? "loading" : "fallback";
          model.setupName = null;
          hits.ownerSwitch++;
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          await flushMicrotasks();
          syncNewCalls();
        } else if (action < 93) {
          curCheck = !curCheck;
          scopeEpoch++;
          model.view = curCheck ? "loading" : "fallback";
          model.setupName = null;
          hits.checkToggle++;
          await renderCurrent();
        } else {
          if (liveCall) hits.unmountMidFlight++;
          mounted = false;
          model.view = "loading";
          model.setupName = null;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.resolvedSetup).toBeGreaterThan(0);
    expect(hits.resolvedFallback).toBeGreaterThan(0);
    expect(hits.rejectedFallback).toBeGreaterThan(0);
    expect(hits.staleDropped).toBeGreaterThan(0);
    expect(hits.extensionSwitch).toBeGreaterThan(0);
    expect(hits.managerSwitch).toBeGreaterThan(0);
    expect(hits.ownerSwitch).toBeGreaterThan(0);
    expect(hits.checkToggle).toBeGreaterThan(0);
    expect(hits.unmountMidFlight).toBeGreaterThan(0);
  });
});
