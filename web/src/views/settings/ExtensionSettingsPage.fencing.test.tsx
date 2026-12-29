// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { CatalogItem, getCatalog } from "../../lib/extension-market";
type MarketCatalog = Awaited<ReturnType<typeof getCatalog>>;
import type { ExtensionUpgrade, HubExtensionDetail } from "../../lib/extensions";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mocks = vi.hoisted(() => ({
  getCatalog: vi.fn(),
  extensionUpgrades: vi.fn(),
}));

vi.mock("../../lib/extension-market", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/extension-market")>();
  return { ...real, getCatalog: (...args: unknown[]) => mocks.getCatalog(...args) };
});
vi.mock("../../lib/extensions", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/extensions")>();
  return { ...real, extensionUpgrades: (...args: unknown[]) => mocks.extensionUpgrades(...args) };
});

import { Updates } from "./ExtensionSettingsPage";

function makeDetail(id: string, version = "1.0.0"): HubExtensionDetail {
  return {
    id,
    name: id,
    kind: "process",
    source: "installed",
    status: "running",
    version,
    enabled: true,
    origin: `market:official/${id}`,
    auto_upgrade: true,
  };
}

function makeCatalog(market: string, items: CatalogItem[]): MarketCatalog {
  return {
    markets: [{ id: market, name: market, error: "" }],
    extensions: items,
  } as MarketCatalog;
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const checkBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("settings-extensions.check_updates")));

beforeEach(async () => {
  await initI18n("en");
  mocks.getCatalog.mockReset();
  mocks.extensionUpgrades.mockReset().mockResolvedValue(true);
  resetManagerChoice();
  await act(async () => setToken("ext-upd-init"));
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

describe("ExtensionSettingsPage Updates fencing", () => {
  it("blocks same-tick double checks, fences cross-extension/owner switches, catches extensionUpgrades rejections, and delivers same-scope unmount reconciliation", async () => {
    interface PendingCatalog {
      id: number;
      market: string;
      manager?: string;
      owner: string;
      resolve: (c: MarketCatalog) => void;
      reject: (e: Error) => void;
    }
    const catalogs: PendingCatalog[] = [];
    mocks.getCatalog.mockImplementation((_q: unknown, market: string, _fresh: boolean, manager?: string) =>
      new Promise<MarketCatalog>((resolve, reject) => {
        catalogs.push({ id: catalogs.length + 1, market, manager, owner: credentialOwner(), resolve, reject });
      }),
    );

    // Verify rejected extensionUpgrades does not cause an unhandled rejection.
    mocks.extensionUpgrades.mockRejectedValueOnce(new Error("upgrades-offline"));

    const onChecked = vi.fn(async () => {});
    const onUpgradeDetected = vi.fn();

    await act(async () => setToken("ext-owner-a"));
    await act(async () =>
      root.render(
        <Updates
          d={makeDetail("ext-a")}
          manager="mgr-a"
          busy={false}
          market="official"
          canCheck={true}
          automatic={true}
          reason=""
          onToggle={() => {}}
          onUpgrade={() => {}}
          onChecked={onChecked}
          onUpgradeDetected={onUpgradeDetected}
        />,
      ),
    );
    await flush();

    // 1. Same-tick double-click on Check for updates dispatches only one getCatalog.
    await act(async () => {
      checkBtn()!.click();
      checkBtn()!.click();
    });
    expect(catalogs).toHaveLength(1);

    // 2. Switching to ext-b while ext-a's check is in flight resets state immediately;
    // ext-a settling must NOT call onChecked or report ext-a's upgrade on ext-b!
    onUpgradeDetected.mockClear();
    await act(async () =>
      root.render(
        <Updates
          d={makeDetail("ext-b")}
          manager="mgr-a"
          busy={false}
          market="official"
          canCheck={true}
          automatic={true}
          reason=""
          onToggle={() => {}}
          onUpgrade={() => {}}
          onChecked={onChecked}
          onUpgradeDetected={onUpgradeDetected}
        />,
      ),
    );
    await flush();
    expect(checkBtn()?.disabled).toBe(false);

    await act(async () =>
      catalogs[0].resolve(
        makeCatalog("official", [
          { id: "ext-a", market: "official", version: "2.0.0", installed: "1.0.0", upgradable: true } as CatalogItem,
        ]),
      ),
    );
    await flush();
    expect(onChecked).not.toHaveBeenCalled();
    expect(host.textContent).not.toContain("2.0.0");
    expect(onUpgradeDetected.mock.calls.every(([u]) => u === null)).toBe(true);

    // 3. Switching credential owner while check is in flight suppresses onChecked and error alerts.
    await act(async () => checkBtn()!.click());
    expect(catalogs).toHaveLength(2);
    await act(async () => setToken("ext-owner-b"));
    await flush();
    await act(async () =>
      catalogs[1].resolve(
        makeCatalog("official", [
          { id: "ext-b", market: "official", version: "3.0.0", installed: "1.0.0", upgradable: true } as CatalogItem,
        ]),
      ),
    );
    await flush();
    expect(onChecked).not.toHaveBeenCalled();
    expect(host.textContent).not.toContain("3.0.0");

    // 4. Local disclosure unmount within the SAME scope still delivers onChecked and onUpgradeDetected!
    onUpgradeDetected.mockClear();
    await act(async () => checkBtn()!.click());
    expect(catalogs).toHaveLength(3);
    await act(async () => root.render(null));

    await act(async () =>
      catalogs[2].resolve(
        makeCatalog("official", [
          { id: "ext-b", market: "official", version: "4.0.0", installed: "1.0.0", upgradable: true } as CatalogItem,
        ]),
      ),
    );
    await flush();
    expect(onChecked).toHaveBeenCalledTimes(1);
    expect(onUpgradeDetected).toHaveBeenCalledWith(
      expect.objectContaining({ id: "ext-b", market: "official", to: "4.0.0", state: "available" }),
    );
  });

  it("maintains scope isolation and same-scope unmount reconciliation across seeded random interleavings (MBT)", async () => {
    interface InFlightCatalog {
      id: number;
      extId: string;
      owner: string;
      manager: string | undefined;
      chosenAtStart: string | null;
      settled: boolean;
      resolve: (c: MarketCatalog) => void;
      reject: (e: Error) => void;
    }
    const flights: InFlightCatalog[] = [];
    const checkedLog: { owner: string; extId: string }[] = [];
    const detectedLog: { owner: string; upgrade: ExtensionUpgrade | null }[] = [];

    let curExt = "ext-a";
    let curManager: string | undefined = "mgr-a";

    mocks.getCatalog.mockImplementation((_q: unknown, _market: string, _fresh: boolean, manager?: string) =>
      new Promise<MarketCatalog>((resolve, reject) => {
        const entry: InFlightCatalog = {
          id: flights.length + 1,
          extId: curExt,
          owner: credentialOwner(),
          manager,
          chosenAtStart: manager === undefined ? (curManager ?? null) : null,
          settled: false,
          resolve: (c) => { entry.settled = true; resolve(c); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        flights.push(entry);
      }),
    );

    const stats = {
      checks: 0,
      doubleChecksBlocked: 0,
      extSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      resolves: 0,
      rejects: 0,
      sameScopeUnmountChecks: 0,
      crossScopeSuppressed: 0,
    };

    for (const seed of [31, 59, 83, 107]) {
      const rng = createPrng(seed);
      flights.length = 0;
      checkedLog.length = 0;
      detectedLog.length = 0;
      resetManagerChoice();

      let ownerIdx = 0;
      const switchOwner = async () => {
        ownerIdx++;
        await act(async () => setToken(`mbt-ext-${seed}-${ownerIdx}`));
      };
      await switchOwner();
      curExt = "ext-a";
      curManager = "mgr-a";
      let mounted = true;

      const onChecked = async () => {
        checkedLog.push({ owner: credentialOwner(), extId: curExt });
      };
      const onUpgradeDetected = (u: ExtensionUpgrade | null) => {
        detectedLog.push({ owner: credentialOwner(), upgrade: u });
      };

      const renderCur = async () => {
        if (!mounted) {
          await act(async () => root.render(null));
          return;
        }
        await act(async () =>
          root.render(
            <Updates
              d={makeDetail(curExt)}
              manager={curManager}
              busy={false}
              market="official"
              canCheck={true}
              automatic={true}
              reason=""
              onToggle={() => {}}
              onUpgrade={() => {}}
              onChecked={onChecked}
              onUpgradeDetected={onUpgradeDetected}
            />,
          ),
        );
      };
      await renderCur();
      await flush();

      let scopeEpoch = 0;
      const flightEpoch = new Map<number, number>();

      for (let step = 0; step < 50; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (mounted && roll < 28) {
          const btn = checkBtn();
          if (btn && !btn.disabled) {
            const before = flights.length;
            const dbl = rng.bool(0.5);
            await act(async () => {
              btn.click();
              if (dbl) btn.click();
            });
            expect(flights.length - before).toBe(1);
            flightEpoch.set(flights[flights.length - 1].id, scopeEpoch);
            stats.checks++;
            if (dbl) stats.doubleChecksBlocked++;
          }
        } else if (mounted && roll < 44) {
          curExt = curExt === "ext-a" ? "ext-b" : "ext-a";
          scopeEpoch++;
          stats.extSwitches++;
          await renderCur();
          await flush();
        } else if (roll < 58) {
          await switchOwner();
          scopeEpoch++;
          stats.ownerSwitches++;
          await renderCur();
          await flush();
        } else if (roll < 64) {
          await act(async () => chooseManager(rng.bool(0.5) ? "mgr-b" : null));
          await flush();
        } else if (roll < 74) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderCur();
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const curOwner = credentialOwner();
          const checksBefore = checkedLog.length;
          const sameOwner = flight.owner === curOwner;
          const sameEpoch = flightEpoch.get(flight.id) === scopeEpoch;

          if (rng.bool(0.7)) {
            stats.resolves++;
            await act(async () =>
              flight.resolve(
                makeCatalog("official", [
                  {
                    id: flight.extId,
                    market: "official",
                    version: `2.${flight.id}.0`,
                    installed: "1.0.0",
                    upgradable: true,
                  } as CatalogItem,
                ]),
              ),
            );
            await flush();
            if (!sameOwner || !sameEpoch) {
              expect(checkedLog.length).toBe(checksBefore);
              stats.crossScopeSuppressed++;
            } else {
              expect(checkedLog.length).toBe(checksBefore + 1);
              if (!mounted) stats.sameScopeUnmountChecks++;
            }
          } else {
            stats.rejects++;
            await act(async () => flight.reject(new Error(`err-${flight.id}`)));
            await flush();
            expect(checkedLog.length).toBe(checksBefore);
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () => flight.resolve(makeCatalog("official", [])));
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.checks).toBeGreaterThan(8);
    expect(stats.doubleChecksBlocked).toBeGreaterThan(2);
    expect(stats.extSwitches).toBeGreaterThan(4);
    expect(stats.ownerSwitches).toBeGreaterThan(4);
    expect(stats.unmounts).toBeGreaterThan(3);
    expect(stats.resolves).toBeGreaterThan(4);
    expect(stats.rejects).toBeGreaterThan(1);
    expect(stats.sameScopeUnmountChecks).toBeGreaterThan(0);
    expect(stats.crossScopeSuppressed).toBeGreaterThan(0);
  });
});
