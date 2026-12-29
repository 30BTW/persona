// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { chooseManager, MANAGER_HEADER, resetManagerChoice } from "../../lib/manager-choice";
import type { AutoFreshSegmentSettings } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";
import { AutoFreshSegmentControl } from "./AutoFreshSegmentControl";

interface ApiCall {
  id: number;
  manager: string;
  owner: string;
  patch: Partial<AutoFreshSegmentSettings>;
  settled: boolean;
  resolve: (v: { manager: string; auto_fresh_segment: AutoFreshSegmentSettings }) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const refreshAssistantMock = vi.fn(async () => true);
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (
      _path: string,
      options?: {
        headers?: Record<string, string>;
        json?: { auto_fresh_segment: Partial<AutoFreshSegmentSettings> };
      },
    ) =>
      new Promise<{ manager: string; auto_fresh_segment: AutoFreshSegmentSettings }>((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          manager: options?.headers?.[MANAGER_HEADER] ?? "",
          owner: actual.credentialOwner(),
          patch: options?.json?.auto_fresh_segment ?? {},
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
  };
});

vi.mock("../../lib/store", () => ({
  refreshAssistant: () => refreshAssistantMock(),
}));

const baseSettings: AutoFreshSegmentSettings = {
  enabled: true,
  idle_minutes: 30,
  min_compactions: 3,
  max_items: 1000,
  max_tokens: 0,
  idle_minutes_default: 30,
  min_compactions_default: 3,
  max_items_default: 1000,
  max_tokens_default: 0,
  idle_minutes_min: 1,
  idle_minutes_max: 10080,
  min_compactions_max: 1000,
  max_items_max: 100000,
  max_tokens_max: 10_000_000_000,
};

const mkSettings = (overrides: Partial<AutoFreshSegmentSettings> = {}): AutoFreshSegmentSettings => ({
  ...baseSettings,
  ...overrides,
});

let host: HTMLDivElement;
let root: Root;

const getSwitch = () => host.querySelector<HTMLButtonElement>('[role="switch"]');
const getIdleInput = () => host.querySelector<HTMLInputElement>('input[aria-label="Idle time (minutes)"]');
const getSaveButton = () => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Save") ?? null;
const getStatus = () => host.querySelector<HTMLElement>('[role="status"]');
const getAlert = () => host.querySelector<HTMLElement>('[role="alert"]');

const enterIdle = async (text: string) => {
  const input = getIdleInput()!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  refreshAssistantMock.mockClear();
  nextCallId = 1;
  resetManagerChoice();
  setToken("afs-init");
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

describe("AutoFreshSegmentControl fencing", () => {
  it("blocks same-tick double-clicks and fences PUT responses, drafts, and refreshAssistant across credential-owner switches", async () => {
    await act(async () => setToken("afs-owner-a"));
    chooseManager("mgr-a");
    const onSaved = vi.fn();
    const initial = mkSettings({ enabled: true, idle_minutes: 30 });

    await act(async () => root.render(<AutoFreshSegmentControl manager="mgr-a" value={initial} disabled={false} onSaved={onSaved} />));
    await enterIdle("60");
    expect(getIdleInput()?.value).toBe("60");

    // Same-tick double-click on Save must dispatch only one PUT.
    await act(async () => {
      getSaveButton()!.click();
      getSaveButton()!.click();
    });
    expect(calls).toHaveLength(1);
    const putA = calls[0];
    expect(putA).toMatchObject({ manager: "mgr-a", patch: { idle_minutes: 60 } });
    expect(getSwitch()?.disabled).toBe(true);

    // Switch credential owner on the same manager while putA is in flight.
    await act(async () => setPairedToken("afs-owner-b"));
    expect(getSwitch()?.disabled).toBe(false);
    expect(getIdleInput()?.value).toBe("30");
    expect(getStatus()).toBeNull();

    // Owner B starts editing idle_minutes locally.
    await enterIdle("90");
    expect(getIdleInput()?.value).toBe("90");

    // Late resolution from Owner A must not call onSaved, clear Owner B's draft, or call refreshAssistant.
    await act(async () => putA.resolve({ manager: "mgr-a", auto_fresh_segment: mkSettings({ enabled: true, idle_minutes: 60 }) }));
    expect(onSaved).not.toHaveBeenCalled();
    expect(refreshAssistantMock).not.toHaveBeenCalled();
    expect(getIdleInput()?.value).toBe("90");
    expect(getStatus()).toBeNull();
  });

  it("completes explicit-manager saves even when the global pick differs or changes mid-flight", async () => {
    await act(async () => setToken("afs-explicit-pick"));
    chooseManager("work");
    const onSaved = vi.fn();
    const initial = mkSettings({ enabled: true, idle_minutes: 30 });

    await act(async () => root.render(<AutoFreshSegmentControl manager="home" value={initial} disabled={false} onSaved={onSaved} />));
    await enterIdle("45");
    await act(async () => getSaveButton()!.click());
    expect(calls).toHaveLength(1);
    const putOk = calls[0];
    expect(putOk).toMatchObject({ manager: "home", patch: { idle_minutes: 45 } });
    expect(getStatus()?.textContent).toBe("Saving…");
    expect(getSwitch()?.disabled).toBe(true);

    // Global chosenManager drifts to another manager and back to default while explicit manager="home" stays mounted.
    chooseManager("other");
    chooseManager(null);

    const confirmed = mkSettings({ enabled: true, idle_minutes: 45 });
    await act(async () => putOk.resolve({ manager: "home", auto_fresh_segment: confirmed }));
    expect(onSaved).toHaveBeenCalledTimes(1);
    expect(onSaved).toHaveBeenCalledWith(confirmed);
    expect(refreshAssistantMock).toHaveBeenCalledTimes(1);
    expect(getStatus()?.textContent).toBe("Saved");
    expect(getSwitch()?.disabled).toBe(false);

    // Failed save under a drifting global pick must also clear Saving… and surface failure so retries remain possible.
    await act(async () => root.render(<AutoFreshSegmentControl manager="home" value={confirmed} disabled={false} onSaved={onSaved} />));
    await act(async () => getSwitch()!.click());
    expect(calls).toHaveLength(2);
    const putFail = calls[1];
    chooseManager("work");
    await act(async () => putFail.reject(new Error("home-save-failed")));
    expect(getAlert()?.textContent).toContain("Couldn’t save");
    expect(getSwitch()?.disabled).toBe(false);

    // Subsequent retry succeeds immediately (busyRef was cleared).
    await act(async () => getSwitch()!.click());
    expect(calls).toHaveLength(3);
  });

  it("drops stale saves across explicit manager switches (keyed and in-place) even when global pick is unchanged, and on unmount", async () => {
    await act(async () => setToken("afs-explicit-switch"));
    chooseManager("unrelated");
    const onSaved = vi.fn();
    const initial = mkSettings({ enabled: false });

    // Keyed manager switch (e.g. ?manager=home -> ?manager=work) while global chosenManager stays "unrelated".
    await act(async () => root.render(<AutoFreshSegmentControl key="home" manager="home" value={initial} disabled={false} onSaved={onSaved} />));
    await act(async () => getSwitch()!.click());
    expect(calls).toHaveLength(1);
    const putHomeKeyed = calls[0];
    await act(async () => root.render(<AutoFreshSegmentControl key="work" manager="work" value={initial} disabled={false} onSaved={onSaved} />));
    await act(async () => putHomeKeyed.resolve({ manager: "home", auto_fresh_segment: mkSettings({ enabled: true }) }));
    expect(onSaved).not.toHaveBeenCalled();
    expect(refreshAssistantMock).not.toHaveBeenCalled();

    // In-place manager switch while global chosenManager is null (default assistant).
    chooseManager(null);
    await act(async () => root.render(<AutoFreshSegmentControl manager="home" value={initial} disabled={false} onSaved={onSaved} />));
    await act(async () => getSwitch()!.click());
    expect(calls).toHaveLength(2);
    const putHomeInPlace = calls[1];
    await act(async () => root.render(<AutoFreshSegmentControl manager="work" value={initial} disabled={false} onSaved={onSaved} />));
    await act(async () => putHomeInPlace.resolve({ manager: "home", auto_fresh_segment: mkSettings({ enabled: true }) }));
    expect(onSaved).not.toHaveBeenCalled();
    expect(refreshAssistantMock).not.toHaveBeenCalled();

    // Unmount drops late settlement even when global pick and credential owner did not change.
    await act(async () => getSwitch()!.click());
    expect(calls).toHaveLength(3);
    const putBeforeUnmount = calls[2];
    await act(async () => root.unmount());
    await act(async () => putBeforeUnmount.resolve({ manager: "work", auto_fresh_segment: mkSettings({ enabled: true }) }));
    expect(onSaved).not.toHaveBeenCalled();
    expect(refreshAssistantMock).not.toHaveBeenCalled();
  });

  it("bounded seeded interleaving property holds across explicit manager switches, global pick drift, owner switches, double-clicks, and unmount", async () => {
    const seeds = [29, 59, 89, 113, 157];
    const managers = ["mgr-a", "mgr-b"] as const;
    const picks: readonly (string | null)[] = [null, "mgr-a", "mgr-b", "unrelated"];
    const tokens = ["afs-tok-a", "afs-tok-b"] as const;
    const hits = {
      ownerSwitchSameManager: 0,
      managerSwitchInPlace: 0,
      managerSwitchKeyed: 0,
      globalPickDriftDuringSave: 0,
      unmountDrop: 0,
      crossScopeDropped: 0,
      liveWriteSucceeded: 0,
      liveWriteFailed: 0,
      doubleClickBlocked: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      refreshAssistantMock.mockClear();
      nextCallId = 1;

      await act(async () => setPairedToken(`afs-init-s${seed}`));
      let curOwner = credentialOwner();
      let curManager: string = managers[0];
      let curKey = "shared";
      chooseManager(rng.pick(picks));
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const values: Record<string, AutoFreshSegmentSettings> = {
        "mgr-a": mkSettings({ enabled: false }),
        "mgr-b": mkSettings({ enabled: true }),
      };
      const model: {
        savingEnabled: boolean | undefined;
        result: "saved" | "failed" | undefined;
        expectedOnSaved: number;
      } = {
        savingEnabled: undefined,
        result: undefined,
        expectedOnSaved: 0,
      };

      const onSaved = vi.fn((saved: AutoFreshSegmentSettings) => {
        values[curManager] = saved;
      });

      interface Tracked {
        call: ApiCall;
        scopeEpoch: number;
        mountToken: number;
        pickDrifted: boolean;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) tracked.set(c.id, { call: c, scopeEpoch, mountToken, pickDrifted: false });
        }
      };

      const renderCurrent = async () => {
        await act(async () =>
          root.render(
            <AutoFreshSegmentControl
              key={curKey}
              manager={curManager}
              value={values[curManager]}
              disabled={false}
              onSaved={onSaved}
            />,
          ),
        );
      };
      await renderCurrent();

      const assertInvariants = () => {
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        for (const r of livePuts) {
          expect(r.call.owner).toBe(curOwner);
          expect(r.call.manager).toBe(curManager);
        }
        expect(onSaved).toHaveBeenCalledTimes(model.expectedOnSaved);
        expect(refreshAssistantMock).toHaveBeenCalledTimes(model.expectedOnSaved);

        if (!mounted) return;
        const sw = getSwitch();
        expect(sw).not.toBeNull();
        expect(sw!.getAttribute("aria-checked")).toBe(String(model.savingEnabled ?? values[curManager].enabled));
        expect(sw!.disabled).toBe(model.savingEnabled !== undefined);
        expect(Boolean(getAlert())).toBe(model.result === "failed");
        if (model.savingEnabled !== undefined) {
          expect(getStatus()?.textContent).toBe("Saving…");
        } else if (model.result === "saved") {
          expect(getStatus()?.textContent).toBe("Saved");
        } else {
          expect(getStatus()).toBeNull();
        }
      };

      for (let step = 0; step < 56; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const livePut = pending.find((r) => mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken);
        const stalePuts = pending.filter((r) => r !== livePut);
        const action = rng.int(100);

        if (!mounted) {
          if (stalePuts.length > 0 && action < 55) {
            const req = rng.pick(stalePuts);
            hits.unmountDrop++;
            hits.crossScopeDropped++;
            await act(async () => {
              if (rng.bool(0.65)) {
                const saved = mkSettings({ ...values[req.call.manager], ...req.call.patch });
                req.call.resolve({ manager: req.call.manager, auto_fresh_segment: saved });
              } else {
                req.call.reject(new Error(`unm-err-${req.call.id}`));
              }
            });
          } else if (action < 70) {
            const tok = rng.pick(tokens);
            await act(async () => setPairedToken(`${tok}-unm-s${seed}-${step}`));
            curOwner = credentialOwner();
            scopeEpoch++;
            hits.ownerSwitchSameManager++;
          } else {
            mounted = true;
            mountToken++;
            model.savingEnabled = undefined;
            model.result = undefined;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 24 && livePut) {
          if (livePut.pickDrifted) hits.globalPickDriftDuringSave++;
          if (rng.bool(0.6)) {
            const saved = mkSettings({ ...values[livePut.call.manager], ...livePut.call.patch });
            model.savingEnabled = undefined;
            model.result = "saved";
            model.expectedOnSaved++;
            hits.liveWriteSucceeded++;
            await act(async () => livePut.call.resolve({ manager: livePut.call.manager, auto_fresh_segment: saved }));
            await renderCurrent();
          } else {
            model.savingEnabled = undefined;
            model.result = "failed";
            hits.liveWriteFailed++;
            await act(async () => livePut.call.reject(new Error(`put-err-${livePut.call.id}`)));
          }
        } else if (action < 40 && stalePuts.length > 0) {
          const req = rng.pick(stalePuts);
          hits.crossScopeDropped++;
          await act(async () => {
            if (rng.bool(0.6)) {
              const saved = mkSettings({ ...values[req.call.manager], ...req.call.patch });
              req.call.resolve({ manager: req.call.manager, auto_fresh_segment: saved });
            } else {
              req.call.reject(new Error(`stale-err-${req.call.id}`));
            }
          });
        } else if (action < 58 && model.savingEnabled === undefined) {
          const sw = getSwitch()!;
          const before = calls.length;
          const doDouble = rng.bool(0.45);
          model.savingEnabled = !values[curManager].enabled;
          model.result = undefined;
          await act(async () => {
            sw.click();
            if (doDouble) sw.click();
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action < 68) {
          // Drift global chosenManager independently of explicit manager prop.
          chooseManager(rng.pick(picks));
          if (livePut) livePut.pickDrifted = true;
        } else if (action < 76) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          scopeEpoch++;
          model.savingEnabled = undefined;
          model.result = undefined;
          hits.ownerSwitchSameManager++;
        } else if (action < 85) {
          // Explicit manager switch in place without changing global chosenManager.
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          scopeEpoch++;
          model.savingEnabled = undefined;
          model.result = undefined;
          hits.managerSwitchInPlace++;
          await renderCurrent();
        } else if (action < 93) {
          // Explicit manager switch via keyed remount without changing global chosenManager.
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          curKey = `${curManager}-${step}`;
          scopeEpoch++;
          mountToken++;
          model.savingEnabled = undefined;
          model.result = undefined;
          hits.managerSwitchKeyed++;
          await renderCurrent();
        } else {
          mounted = false;
          scopeEpoch++;
          model.savingEnabled = undefined;
          model.result = undefined;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitchSameManager).toBeGreaterThan(0);
    expect(hits.managerSwitchInPlace).toBeGreaterThan(0);
    expect(hits.managerSwitchKeyed).toBeGreaterThan(0);
    expect(hits.globalPickDriftDuringSave).toBeGreaterThan(0);
    expect(hits.unmountDrop).toBeGreaterThan(0);
    expect(hits.crossScopeDropped).toBeGreaterThan(0);
    expect(hits.liveWriteSucceeded).toBeGreaterThan(0);
    expect(hits.liveWriteFailed).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
  });
});
