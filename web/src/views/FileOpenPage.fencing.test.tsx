// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../test/mbt-engine";

interface Deferred<T = unknown> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T = unknown>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const mocks = vi.hoisted(() => ({
  api: vi.fn(),
  navigate: vi.fn(),
  signURL: vi.fn(),
  downloadHubFile: vi.fn(),
}));

vi.mock("../lib/api", async (orig) => {
  const real = await orig<typeof import("../lib/api")>();
  return {
    ...real,
    api: (...args: unknown[]) => mocks.api(...args),
    fileDownloadURL: (mid: string, path: string, cwd?: string, opts?: { inline?: boolean }) =>
      `/api/v1/machines/${encodeURIComponent(mid)}/file/download?path=${encodeURIComponent(path)}${cwd ? `&cwd=${encodeURIComponent(cwd)}` : ""}${opts?.inline ? "&inline=1" : ""}`,
  };
});

vi.mock("../lib/router", () => ({
  navigate: (...args: unknown[]) => mocks.navigate(...args),
}));

vi.mock("../lib/url-sign", () => ({
  signURL: (...args: unknown[]) => mocks.signURL(...args),
  downloadHubFile: (...args: unknown[]) => mocks.downloadHubFile(...args),
}));

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
});

import { initI18n, t } from "../i18n";
import { credentialOwner, setToken } from "../lib/api";
import { FileOpenPage } from "./FileOpenPage";

const flush = async (ticks = 4) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("tok-a", "id-a");
  mocks.api.mockReset();
  mocks.navigate.mockReset();
  mocks.signURL.mockReset();
  mocks.downloadHubFile.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("FileOpenPage credential-owner, route-switch, and redownload fencing", () => {
  it("aborts and re-runs handoff on credential-owner switch without leaking stale downloads or dir redirects", async () => {
    const statA = deferred<{ stats: { kind: string }[] }>();
    const statB = deferred<{ stats: { kind: string }[] }>();
    const signB = deferred<string>();
    const statSignals: AbortSignal[] = [];

    mocks.api
      .mockImplementationOnce((_path: string, init?: { signal?: AbortSignal }) => {
        if (init?.signal) statSignals.push(init.signal);
        return statA.promise;
      })
      .mockImplementationOnce((_path: string, init?: { signal?: AbortSignal }) => {
        if (init?.signal) statSignals.push(init.signal);
        return statB.promise;
      });
    mocks.signURL.mockImplementationOnce(() => signB.promise);

    const clicks: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function clickSpy(this: HTMLAnchorElement) {
      clicks.push(this.getAttribute("href") ?? "");
    });

    const route = { name: "file-open" as const, mid: "m1", path: "/repo/notes.txt", inline: true };
    act(() => root.render(<FileOpenPage route={route} />));
    await flush();
    expect(mocks.api).toHaveBeenCalledTimes(1);

    // Switch credential owner while Hub A's stat is in flight.
    await act(async () => {
      setToken("tok-b", "id-b");
    });
    await flush();

    // Hub A's stat must be aborted and Hub B must immediately start its own stat.
    expect(statSignals[0]?.aborted).toBe(true);
    expect(mocks.api).toHaveBeenCalledTimes(2);

    // Late resolution of Hub A's stat claiming "dir" must NOT redirect Hub B!
    await act(async () => {
      statA.resolve({ stats: [{ kind: "dir" }] });
    });
    await flush();
    expect(mocks.navigate).not.toHaveBeenCalled();

    // Resolve Hub B cleanly.
    await act(async () => {
      statB.resolve({ stats: [{ kind: "file" }] });
    });
    await flush();
    await act(async () => {
      signB.resolve("/signed/hub-b-notes.txt");
    });
    await flush();
    expect(clicks).toEqual(["/signed/hub-b-notes.txt"]);
    expect(host.textContent).toContain(t("file-open.download_started"));
  });

  it("blocks duplicate redownload clicks and fences stale redownload errors across route and owner switches", async () => {
    const dl1 = deferred<void>();
    const sign1 = deferred<string>();
    const sign2 = deferred<string>();
    mocks.api.mockResolvedValue({ stats: [{ kind: "file" }] });
    mocks.signURL
      .mockImplementationOnce(() => sign1.promise)
      .mockImplementationOnce(() => sign2.promise);
    mocks.downloadHubFile.mockImplementation(() => dl1.promise);
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});

    const route1 = { name: "file-open" as const, mid: "m1", path: "/repo/first.txt", download: true };
    act(() => root.render(<FileOpenPage route={route1} />));
    await flush();
    await act(async () => sign1.resolve("/signed/first.txt"));
    await flush();

    const dlBtn = [...host.querySelectorAll<HTMLButtonElement>("button")]
      .find((b) => b.textContent?.includes(t("file-open.download_again")))!;
    expect(dlBtn).toBeTruthy();

    // Synchronous double-click must dispatch only one downloadHubFile call.
    await act(async () => {
      dlBtn.click();
      dlBtn.click();
    });
    expect(mocks.downloadHubFile).toHaveBeenCalledTimes(1);

    // Switch route to second.txt while first.txt redownload is still in flight.
    const route2 = { name: "file-open" as const, mid: "m1", path: "/repo/second.txt", download: true };
    act(() => root.render(<FileOpenPage route={route2} />));
    // Synchronously enters loading state rather than showing first.txt's started card.
    expect(host.textContent).not.toContain("first.txt");

    await flush();
    await act(async () => sign2.resolve("/signed/second.txt"));
    await flush();
    expect(host.textContent).toContain("second.txt");

    // Rejecting first.txt's stale redownload must NOT flip second.txt into error state!
    await act(async () => {
      dl1.reject(new Error("stale-first-boom"));
    });
    await flush();
    expect(host.textContent).not.toContain("stale-first-boom");
    expect(host.textContent).toContain(t("file-open.download_started"));
  });

  it("holds target and owner isolation across seeded random interleavings (MBT)", async () => {
    const seeds = [7, 23, 53, 79, 103, 149];
    let routeSwitches = 0;
    let ownerSwitches = 0;
    let duplicateClicksBlocked = 0;
    let currentSettled = 0;
    let staleSettled = 0;

    interface Flight {
      kind: "sign" | "download";
      owner: string;
      file: string;
      signal?: AbortSignal;
      gate: Deferred<string>;
      settled: boolean;
    }

    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});

    for (const seed of seeds) {
      const prng = createPrng(seed);
      const flights: Flight[] = [];
      let tokSeq = 0;
      let file = "f1.txt";

      mocks.api.mockResolvedValue({ stats: [{ kind: "file" }] });
      mocks.signURL.mockImplementation((url: string, opts?: { signal?: AbortSignal }) => {
        const m = url.match(/(f\d+\.txt)/);
        const fName = m ? m[1] : file;
        const gate = deferred<string>();
        flights.push({ kind: "sign", owner: credentialOwner(), file: fName, signal: opts?.signal, gate, settled: false });
        return gate.promise;
      });
      mocks.downloadHubFile.mockImplementation((url: string) => {
        const m = url.match(/(f\d+\.txt)/);
        const fName = m ? m[1] : file;
        const gate = deferred<string>();
        flights.push({ kind: "download", owner: credentialOwner(), file: fName, gate, settled: false });
        return gate.promise.then(() => undefined);
      });

      const renderCurrent = () => {
        act(() => {
          root.render(<FileOpenPage route={{ name: "file-open", mid: "m1", path: `/repo/${file}`, download: true }} />);
        });
      };

      await act(async () => {
        setToken(`tok-fo-${seed}-${++tokSeq}`, `id-fo-${seed}-${tokSeq}`);
      });
      renderCurrent();
      await flush(3);

      for (let step = 0; step < 45; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = prng.next();

        if (pending.length > 0 && roll < 0.5) {
          const f = prng.pick(pending);
          f.settled = true;
          const isCurrent = f.owner === credentialOwner() && f.file === file && !f.signal?.aborted;
          await act(async () => {
            if (prng.bool(0.35)) {
              f.gate.reject(new Error(`ERR_${f.owner}_${f.file}#`));
            } else {
              f.gate.resolve(`/signed/${f.owner}/${f.file}`);
            }
          });
          await flush(3);
          if (isCurrent) currentSettled += 1;
          else staleSettled += 1;
        } else if (roll < 0.68) {
          const dlBtn = [...host.querySelectorAll<HTMLButtonElement>("button")]
            .find((b) => b.textContent?.includes(t("file-open.download_again")));
          if (dlBtn) {
            const before = flights.length;
            await act(async () => {
              dlBtn.click();
              dlBtn.click();
            });
            const added = flights.length - before;
            expect(added).toBeLessThanOrEqual(1);
            if (added === 1) duplicateClicksBlocked += 1;
            await flush(2);
          } else {
            file = file === "f1.txt" ? "f2.txt" : "f1.txt";
            routeSwitches += 1;
            renderCurrent();
            await flush(2);
          }
        } else if (roll < 0.84) {
          file = file === "f1.txt" ? "f2.txt" : "f1.txt";
          routeSwitches += 1;
          renderCurrent();
          await flush(2);
        } else {
          ownerSwitches += 1;
          await act(async () => {
            setToken(`tok-fo-${seed}-${++tokSeq}`, `id-fo-${seed}-${tokSeq}`);
          });
          await flush(2);
        }

        // Invariant: any rendered error marker MUST match the active (owner, file).
        const text = host.textContent ?? "";
        for (const match of text.matchAll(/ERR_(credential-\d+)_(f\d+\.txt)#/g)) {
          expect(match[1]).toBe(credentialOwner());
          expect(match[2]).toBe(file);
        }
      }

      act(() => root.unmount());
      for (const f of flights) {
        if (!f.settled) {
          f.settled = true;
          f.gate.reject(new Error("cleanup"));
        }
      }
      await flush(2);
      root = createRoot(host);
    }

    expect(routeSwitches).toBeGreaterThanOrEqual(15);
    expect(ownerSwitches).toBeGreaterThanOrEqual(15);
    expect(duplicateClicksBlocked).toBeGreaterThanOrEqual(10);
    expect(currentSettled).toBeGreaterThanOrEqual(20);
    expect(staleSettled).toBeGreaterThanOrEqual(15);
  });
});
