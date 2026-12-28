// @vitest-environment jsdom
// "Start new Agents as Orca chats" under a computer's Engine (#17650): shown only where the hub sends the switch (Orca in the
// engine set), flipped at once and settled on the hub's answer, rolled back with a message when the save fails.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import type { Machine } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mocks = vi.hoisted(() => ({ api: vi.fn(), applyMachine: vi.fn(), toast: vi.fn() }));

vi.mock("../../lib/api", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/api")>();
  return { ...real, api: (...args: unknown[]) => mocks.api(...args) };
});
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return { ...real, applyMachine: (...args: unknown[]) => mocks.applyMachine(...args) };
});
vi.mock("../../ui/atoms", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../ui/atoms")>();
  return { ...real, toast: (...args: unknown[]) => mocks.toast(...args) };
});

import { EngineSection } from "./EngineSection";
import { OrcaChatStarts } from "./OrcaChatStarts";

function machine(hosts: string[], orca?: string, id = "box"): Machine {
  return {
    id, name: id, online: true, engine: hosts[0] ?? "herdr", engine_hosts: hosts, engine_default: hosts[0] ?? "",
    engines: [{ id: "herdr", name: "herdr", available: true }, { id: "orca", name: "Orca", available: true }],
    ...(orca === undefined ? {} : { orca_chat_starts: orca }),
  } as Machine;
}

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
};
const render = async (m: Machine) => {
  await act(async () => root.render(<EngineSection machine={m} heading={<h2>Engine</h2>} />));
  await flush();
};
const toggle = () => host.querySelector<HTMLButtonElement>('[data-testid="orca-chat-starts"] button[role="switch"]');

beforeEach(() => {
  mocks.api.mockReset();
  mocks.applyMachine.mockReset();
  mocks.toast.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("OrcaChatStarts", () => {
  it("shows only where the hub sends the switch", async () => {
    await render(machine(["herdr"]));
    expect(host.querySelector('[data-testid="orca-chat-starts"]')).toBeNull();
    await render(machine(["orca"], "later-state"));
    expect(host.querySelector('[data-testid="orca-chat-starts"]')).toBeNull();
    await render(machine(["herdr", "orca"], "off"));
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(toggle()?.getAttribute("aria-label")).toBe(t("machines-orcachatstarts.title"));
    expect(host.textContent).toContain(t("machines-orcachatstarts.detail"));
  });

  it("flips at once, saves, and follows the hub's answer", async () => {
    let resolve!: (v: { on: boolean }) => void;
    mocks.api.mockReturnValueOnce(new Promise((r) => { resolve = r; }));
    await render(machine(["orca"], "off"));
    await act(async () => toggle()!.click());
    expect(toggle()?.getAttribute("aria-checked")).toBe("true"); // before the hub answers
    expect(mocks.api).toHaveBeenCalledWith("/machines/box/orca-chat-starts", { method: "PUT", json: { on: true } });
    await act(async () => resolve({ on: true }));
    await flush();
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    expect(mocks.applyMachine).toHaveBeenCalledWith({ id: "box", orca_chat_starts: "on" });
    // the machine's push says so too; later another device turns it off, and that push moves the switch
    await render(machine(["orca"], "on"));
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
    await render(machine(["orca"], "off"));
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
  });

  it("goes back and says why when the save fails", async () => {
    mocks.api.mockRejectedValueOnce(new Error("offline"));
    await render(machine(["orca"], "off"));
    await act(async () => toggle()!.click());
    await flush();
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    expect(mocks.toast).toHaveBeenCalledWith(t("machines-orcachatstarts.save_failed", { error: "offline" }), "error");
    expect(mocks.applyMachine).not.toHaveBeenCalled();
  });

  it("blocks same-tick double toggles, fences machine and credential switches, and reconciles same-owner unmount writes", async () => {
    interface PendingPut {
      id: number;
      machineId: string;
      owner: string;
      next: boolean;
      resolve: (v: { on: boolean }) => void;
      reject: (e: Error) => void;
    }
    const puts: PendingPut[] = [];
    mocks.api.mockImplementation((path: string, opts?: { json?: { on?: boolean } }) =>
      new Promise<{ on: boolean }>((resolve, reject) => {
        const match = /^\/machines\/([^/]+)\/orca-chat-starts$/.exec(path);
        puts.push({
          id: puts.length + 1,
          machineId: match ? decodeURIComponent(match[1]) : "",
          owner: credentialOwner(),
          next: Boolean(opts?.json?.on),
          resolve,
          reject,
        });
      }),
    );

    await act(async () => setToken("orca-owner-a"));
    const renderDirect = async (m: Machine) => {
      await act(async () => root.render(<OrcaChatStarts machine={m} />));
      await flush();
    };

    // 1. Same-tick double-click only issues one PUT.
    await renderDirect(machine(["orca"], "off", "box-a"));
    await act(async () => {
      toggle()!.click();
      toggle()!.click();
    });
    expect(puts).toHaveLength(1);
    expect(toggle()?.disabled).toBe(true);

    // 2. Switching machine in place resets saving/optimistic state immediately; old PUT settling
    // reconciles store for box-a (same owner) without touching box-b UI.
    await renderDirect(machine(["orca"], "off", "box-b"));
    expect(toggle()?.disabled).toBe(false);
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");

    await act(async () => puts[0].resolve({ on: true }));
    await flush();
    expect(mocks.applyMachine).toHaveBeenCalledTimes(1);
    expect(mocks.applyMachine).toHaveBeenCalledWith({ id: "box-a", orca_chat_starts: "on" });
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");

    // 3. Switching credential owner while PUT is in flight suppresses both applyMachine and error toast.
    await act(async () => toggle()!.click());
    expect(puts).toHaveLength(2);
    await act(async () => setToken("orca-owner-b"));
    await flush();
    expect(toggle()?.disabled).toBe(false);
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");

    await act(async () => puts[1].resolve({ on: true }));
    await flush();
    expect(mocks.applyMachine).toHaveBeenCalledTimes(1);

    // Rejecting an old-owner write after owner switch must not toast or mutate UI.
    await act(async () => toggle()!.click());
    expect(puts).toHaveLength(3);
    await act(async () => setToken("orca-owner-c"));
    await flush();
    await act(async () => puts[2].reject(new Error("old-owner-fail")));
    await flush();
    expect(mocks.toast).not.toHaveBeenCalled();
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");

    // 4. Local unmount within the same credential owner still delivers applyMachine on success,
    // while suppressing error toast on failure.
    await act(async () => toggle()!.click());
    expect(puts).toHaveLength(4);
    await act(async () => root.render(null));
    await act(async () => puts[3].resolve({ on: true }));
    await flush();
    expect(mocks.applyMachine).toHaveBeenCalledTimes(2);
    expect(mocks.applyMachine).toHaveBeenLastCalledWith({ id: "box-b", orca_chat_starts: "on" });

    // Remount same machine, start save, unmount, and reject -> no error toast post-unmount.
    await renderDirect(machine(["orca"], "on", "box-b"));
    await act(async () => toggle()!.click());
    expect(puts).toHaveLength(5);
    await act(async () => root.render(null));
    await act(async () => puts[4].reject(new Error("after-unmount")));
    await flush();
    expect(mocks.toast).not.toHaveBeenCalled();
  });

  it("preserves fencing invariants across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      machineId: string;
      owner: string;
      next: boolean;
      settled: boolean;
      resolve: (v: { on: boolean }) => void;
      reject: (e: Error) => void;
    }
    const flights: InFlight[] = [];
    const ownerTokens = ["mbt-orca-a", "mbt-orca-b", "mbt-orca-c"] as const;
    const machineIds = ["box-1", "box-2"] as const;
    const savedByScope = new Map<string, boolean>();
    const appliedLog: { ownerAtApply: string; id: string; on: boolean }[] = [];

    mocks.api.mockImplementation((path: string, opts?: { json?: { on?: boolean } }) =>
      new Promise<{ on: boolean }>((resolve, reject) => {
        const match = /^\/machines\/([^/]+)\/orca-chat-starts$/.exec(path);
        const entry: InFlight = {
          id: flights.length + 1,
          machineId: match ? decodeURIComponent(match[1]) : "",
          owner: credentialOwner(),
          next: Boolean(opts?.json?.on),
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
        flights.push(entry);
      }),
    );
    mocks.applyMachine.mockImplementation((patch: Machine) => {
      const curOwner = credentialOwner();
      const on = patch.orca_chat_starts === "on";
      savedByScope.set(`${curOwner}\0${patch.id}`, on);
      appliedLog.push({ ownerAtApply: curOwner, id: patch.id, on });
    });

    const stats = {
      clicks: 0,
      doubleClicks: 0,
      machineSwitches: 0,
      ownerSwitches: 0,
      unmounts: 0,
      remounts: 0,
      resolves: 0,
      rejects: 0,
      sameOwnerUnmountApplies: 0,
      crossOwnerSuppressed: 0,
    };

    const seeds = [11, 29, 47, 83];
    for (const seed of seeds) {
      const rng = createPrng(seed);
      flights.length = 0;
      savedByScope.clear();
      appliedLog.length = 0;
      mocks.toast.mockClear();

      let currentTokenIdx = 0;
      await act(async () => setToken(`${ownerTokens[currentTokenIdx]}-${seed}-0`));
      let currentMachine: string = machineIds[0];
      let mounted = true;
      let tokenSwitchCount = 0;

      const latestSeqByScope = new Map<string, number>();

      const currentSaved = () => savedByScope.get(`${credentialOwner()}\0${currentMachine}`) ?? false;
      const renderCurrent = async () => {
        if (!mounted) {
          await act(async () => root.render(null));
          return;
        }
        await act(async () =>
          root.render(<OrcaChatStarts machine={machine(["orca"], currentSaved() ? "on" : "off", currentMachine)} />),
        );
      };

      await renderCurrent();

      for (let step = 0; step < 50; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = rng.int(100);

        if (mounted && roll < 28) {
          const btn = toggle();
          if (btn && !btn.disabled) {
            const beforeCount = flights.length;
            const doubleClick = rng.bool(0.45);
            await act(async () => {
              btn.click();
              if (doubleClick) btn.click();
            });
            stats.clicks++;
            if (doubleClick) {
              stats.doubleClicks++;
              expect(flights.length - beforeCount).toBe(1);
            }
            const created = flights[flights.length - 1];
            latestSeqByScope.set(`${created.owner}\0${created.machineId}`, created.id);
          }
        } else if (roll < 44) {
          currentMachine = currentMachine === machineIds[0] ? machineIds[1] : machineIds[0];
          stats.machineSwitches++;
          await renderCurrent();
        } else if (roll < 58) {
          currentTokenIdx = (currentTokenIdx + 1) % ownerTokens.length;
          tokenSwitchCount++;
          await act(async () => setToken(`${ownerTokens[currentTokenIdx]}-${seed}-${tokenSwitchCount}`));
          stats.ownerSwitches++;
          await renderCurrent();
        } else if (roll < 70) {
          mounted = !mounted;
          if (mounted) stats.remounts++;
          else stats.unmounts++;
          await renderCurrent();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const ownerBefore = credentialOwner();
          const appliesBefore = appliedLog.length;
          const toastsBefore = mocks.toast.mock.calls.length;
          const isSameOwner = flight.owner === ownerBefore;
          const isLatestForScope = latestSeqByScope.get(`${flight.owner}\0${flight.machineId}`) === flight.id;

          if (rng.bool(0.65)) {
            stats.resolves++;
            await act(async () => flight.resolve({ on: flight.next }));
            await flush();
            if (!isSameOwner) {
              expect(appliedLog.length).toBe(appliesBefore);
              stats.crossOwnerSuppressed++;
            } else if (isLatestForScope) {
              expect(appliedLog.length).toBe(appliesBefore + 1);
              expect(appliedLog[appliedLog.length - 1]).toEqual({
                ownerAtApply: ownerBefore,
                id: flight.machineId,
                on: flight.next,
              });
              if (!mounted) stats.sameOwnerUnmountApplies++;
            } else {
              expect(appliedLog.length).toBe(appliesBefore);
            }
          } else {
            stats.rejects++;
            await act(async () => flight.reject(new Error(`err-${flight.id}`)));
            await flush();
            if (!mounted || !isSameOwner || flight.machineId !== currentMachine) {
              expect(mocks.toast.mock.calls.length).toBe(toastsBefore);
            }
          }
          await renderCurrent();
        }
      }

      // Drain remaining flights cleanly without errors or cross-owner leakage.
      for (const flight of flights.filter((f) => !f.settled)) {
        const ownerBefore = credentialOwner();
        const appliesBefore = appliedLog.length;
        await act(async () => flight.resolve({ on: flight.next }));
        await flush();
        if (flight.owner !== ownerBefore) {
          expect(appliedLog.length).toBe(appliesBefore);
          stats.crossOwnerSuppressed++;
        }
      }
    }

    // Anti-vacuity assertions: verify the seeded interleavings exercised every failure mode.
    expect(stats.clicks).toBeGreaterThan(10);
    expect(stats.doubleClicks).toBeGreaterThan(3);
    expect(stats.machineSwitches).toBeGreaterThan(5);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(3);
    expect(stats.resolves).toBeGreaterThan(5);
    expect(stats.rejects).toBeGreaterThan(2);
    expect(stats.sameOwnerUnmountApplies).toBeGreaterThan(0);
    expect(stats.crossOwnerSuppressed).toBeGreaterThan(0);
  });
});
