// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../../i18n";
import { credentialOwner, setToken } from "../../../lib/api";
import { setRoster } from "../../../lib/managers";
import { bindScopedAssistant, ownedAssistant, type ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { createPrng } from "../../../test/mbt-engine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({
    matches: false,
    media,
    addEventListener() {},
    removeEventListener() {},
  })) as typeof window.matchMedia;
});

const mocks = vi.hoisted(() => ({
  toast: vi.fn(),
  uninstallExtension: vi.fn(),
  extensionDetail: vi.fn(),
  listExtensionsInfo: vi.fn(),
}));

vi.mock("../../../ui/atoms", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../../ui/atoms")>();
  return { ...real, toast: (...args: unknown[]) => mocks.toast(...args) };
});
vi.mock("../../../lib/extension-market", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../../lib/extension-market")>();
  return { ...real, uninstallExtension: (...args: unknown[]) => mocks.uninstallExtension(...args) };
});
vi.mock("../../../lib/extensions", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../../lib/extensions")>();
  return {
    ...real,
    extensionDetail: (...args: unknown[]) => mocks.extensionDetail(...args),
    listExtensionsInfo: (...args: unknown[]) => mocks.listExtensionsInfo(...args),
  };
});

import { UninstallDialog } from "./ExtensionPack";

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const uninstallBtn = () =>
  [...(dialog()?.querySelectorAll<HTMLButtonElement>("button") ?? [])].find(
    (b) => b.textContent?.trim() === t("settings-extensionmarket.uninstall"),
  );

beforeEach(async () => {
  await initI18n("en");
  mocks.toast.mockReset();
  mocks.uninstallExtension.mockReset();
  mocks.extensionDetail.mockReset().mockResolvedValue({ id: "ext-a", name: "Ext A" });
  mocks.listExtensionsInfo.mockReset().mockResolvedValue({ extensions: [] });
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Main", builtin: true, online: true }] });
  await act(async () => setToken("ep-init"));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  setRoster(null);
  await initI18n("zh-Hans");
});

describe("UninstallDialog fencing", () => {
  it("blocks same-tick double uninstall, resets across extension/owner switches, and delivers same-scope unmount onDone", async () => {
    interface PendingUninstall {
      id: number;
      extId: string;
      owner: string;
      settled: boolean;
      resolve: (r: { ok: boolean; warnings?: string[] }) => void;
      reject: (e: Error) => void;
    }
    const calls: PendingUninstall[] = [];
    mocks.uninstallExtension.mockImplementation((extId: string) =>
      new Promise<{ ok: boolean; warnings?: string[] }>((resolve, reject) => {
        const entry: PendingUninstall = {
          id: calls.length + 1,
          extId,
          owner: credentialOwner(),
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        calls.push(entry);
      }),
    );

    const onClose = vi.fn();
    const onDone = vi.fn();

    await act(async () => setToken("ep-owner-a"));
    const clientA = bindScopedAssistant(ownedAssistant("assistant"), { kind: "extension", id: "ext-a" });
    await act(async () =>
      root.render(
        <UninstallDialog
          id="ext-a"
          name="Ext A"
          pack={[]}
          turnOffWarnings={[]}
          client={clientA}
          onClose={onClose}
          onDone={onDone}
        />,
      ),
    );
    await flush();

    // 1. Same-tick double click dispatches only one uninstallExtension call.
    await act(async () => {
      uninstallBtn()!.click();
      uninstallBtn()!.click();
    });
    expect(calls).toHaveLength(1);

    // 2. Switching extension id in place resets busy/error state; ext-a resolving must NOT call onDone or toast on ext-b.
    const clientB = bindScopedAssistant(ownedAssistant("assistant"), { kind: "extension", id: "ext-b" });
    await act(async () =>
      root.render(
        <UninstallDialog
          id="ext-b"
          name="Ext B"
          pack={[]}
          turnOffWarnings={[]}
          client={clientB}
          onClose={onClose}
          onDone={onDone}
        />,
      ),
    );
    await flush();
    expect(uninstallBtn()?.disabled).toBe(false);

    await act(async () => calls[0].resolve({ ok: true }));
    await flush();
    expect(onDone).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();

    // 3. Switching credential owner mid-uninstall suppresses onDone, toast, and error state.
    await act(async () => uninstallBtn()!.click());
    expect(calls).toHaveLength(2);
    await act(async () => setToken("ep-owner-b"));
    const clientOwnerB = bindScopedAssistant(ownedAssistant("assistant"), { kind: "extension", id: "ext-b" });
    await act(async () =>
      root.render(
        <UninstallDialog
          id="ext-b"
          name="Ext B"
          pack={[]}
          turnOffWarnings={[]}
          client={clientOwnerB}
          onClose={onClose}
          onDone={onDone}
        />,
      ),
    );
    await flush();

    await act(async () => calls[1].resolve({ ok: true }));
    await flush();
    expect(onDone).not.toHaveBeenCalled();
    expect(mocks.toast).not.toHaveBeenCalled();

    // 4. Local unmount within the SAME scope still delivers onDone reconciliation on success,
    // while suppressing local setState and error state on rejection.
    await act(async () => uninstallBtn()!.click());
    expect(calls).toHaveLength(3);
    await act(async () => root.render(null));
    await act(async () => calls[2].resolve({ ok: true }));
    await flush();
    expect(onDone).toHaveBeenCalledTimes(1);

    // Remount, start uninstall, unmount, and reject -> no crash, no onDone.
    await act(async () =>
      root.render(
        <UninstallDialog
          id="ext-b"
          name="Ext B"
          pack={[]}
          turnOffWarnings={[]}
          client={clientOwnerB}
          onClose={onClose}
          onDone={onDone}
        />,
      ),
    );
    await flush();
    await act(async () => uninstallBtn()!.click());
    expect(calls).toHaveLength(4);
    await act(async () => root.render(null));
    await act(async () => calls[3].reject(new Error("late-fail")));
    await flush();
    expect(onDone).toHaveBeenCalledTimes(1);
  });

  it("maintains fencing invariants across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      extId: string;
      owner: string;
      settled: boolean;
      resolve: (r: { ok: boolean; warnings?: string[] }) => void;
      reject: (e: Error) => void;
    }
    const flights: InFlight[] = [];
    const doneLog: { owner: string; extId: string }[] = [];

    mocks.uninstallExtension.mockImplementation((extId: string) =>
      new Promise<{ ok: boolean; warnings?: string[] }>((resolve, reject) => {
        const entry: InFlight = {
          id: flights.length + 1,
          extId,
          owner: credentialOwner(),
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        flights.push(entry);
      }),
    );

    const stats = {
      clicks: 0,
      doubleClicksBlocked: 0,
      extSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      resolves: 0,
      rejects: 0,
      sameScopeUnmountDones: 0,
      crossScopeSuppressed: 0,
    };

    for (const seed of [19, 41, 71, 103]) {
      const rng = createPrng(seed);
      flights.length = 0;
      doneLog.length = 0;
      mocks.toast.mockClear();

      let ownerIdx = 0;
      let curExt = "ext-a";
      let mounted = true;
      let scopeEpoch = 0;
      const flightEpoch = new Map<number, number>();
      let curClient!: ScopedAssistantClient;

      const rebuildClient = () => {
        curClient = bindScopedAssistant(ownedAssistant("assistant"), { kind: "extension", id: curExt });
      };

      const switchOwner = async () => {
        ownerIdx++;
        await act(async () => setToken(`mbt-ep-${seed}-${ownerIdx}`));
        rebuildClient();
      };

      await switchOwner();

      const renderCur = async () => {
        if (!mounted) {
          await act(async () => root.render(null));
          return;
        }
        const boundExt = curExt;
        await act(async () =>
          root.render(
            <UninstallDialog
              id={boundExt}
              name={boundExt}
              pack={[]}
              turnOffWarnings={[]}
              client={curClient}
              onClose={() => {}}
              onDone={() => doneLog.push({ owner: credentialOwner(), extId: boundExt })}
            />,
          ),
        );
      };
      await renderCur();
      await flush();

      for (let step = 0; step < 65; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (mounted && roll < 28) {
          const btn = uninstallBtn();
          if (btn && !btn.disabled) {
            const before = flights.length;
            const dbl = rng.bool(0.5);
            await act(async () => {
              btn.click();
              if (dbl) btn.click();
            });
            expect(flights.length - before).toBe(1);
            flightEpoch.set(flights[flights.length - 1].id, scopeEpoch);
            stats.clicks++;
            if (dbl) stats.doubleClicksBlocked++;
          }
        } else if (mounted && roll < 44) {
          curExt = curExt === "ext-a" ? "ext-b" : "ext-a";
          rebuildClient();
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
        } else if (roll < 74) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await renderCur();
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const curOwner = credentialOwner();
          const donesBefore = doneLog.length;
          const toastsBefore = mocks.toast.mock.calls.length;
          const sameOwner = flight.owner === curOwner;
          const sameEpoch = flightEpoch.get(flight.id) === scopeEpoch;

          if (rng.bool(0.7)) {
            stats.resolves++;
            await act(async () => flight.resolve({ ok: true }));
            await flush();
            if (!sameOwner || !sameEpoch) {
              expect(doneLog.length).toBe(donesBefore);
              expect(mocks.toast.mock.calls.length).toBe(toastsBefore);
              stats.crossScopeSuppressed++;
            } else {
              expect(doneLog.length).toBe(donesBefore + 1);
              if (!mounted) stats.sameScopeUnmountDones++;
            }
          } else {
            stats.rejects++;
            await act(async () => flight.reject(new Error(`err-${flight.id}`)));
            await flush();
            expect(doneLog.length).toBe(donesBefore);
          }
        }
      }

      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () => flight.resolve({ ok: true }));
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.clicks).toBeGreaterThan(8);
    expect(stats.doubleClicksBlocked).toBeGreaterThan(2);
    expect(stats.extSwitches).toBeGreaterThan(4);
    expect(stats.ownerSwitches).toBeGreaterThan(4);
    expect(stats.unmounts).toBeGreaterThan(3);
    expect(stats.resolves).toBeGreaterThan(4);
    expect(stats.rejects).toBeGreaterThan(1);
    expect(stats.sameScopeUnmountDones).toBeGreaterThan(0);
    expect(stats.crossScopeSuppressed).toBeGreaterThan(0);
  });
});
