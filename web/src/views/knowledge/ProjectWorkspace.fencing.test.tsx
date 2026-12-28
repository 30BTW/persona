// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";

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
  toast: vi.fn(),
  assistant: { machine_id: "mac-1", cwd: "/assistant", manager: "mgr-1" } as { machine_id: string; cwd: string; manager: string } | undefined,
}));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (...args: unknown[]) => mocks.api(...args),
  };
});

vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(select: (s: { assistant: typeof mocks.assistant }) => T): T => select({ assistant: mocks.assistant }),
  };
});

vi.mock("../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../ui/atoms")>();
  return {
    ...real,
    toast: (...args: unknown[]) => mocks.toast(...args),
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
  g.matchMedia ??= (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} });
});

import { initI18n } from "../../i18n";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { ProjectWorkspace, RenameProject, useProjectDesks } from "./ProjectWorkspace";

const flush = async (ticks = 4) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const makeAuth = (tokenOwner: string, manager = "mgr-1") => ({
  token: `tok-${tokenOwner}`,
  tokenOwner,
  headers: { [MANAGER_HEADER]: manager },
});

let latestDesks: ReturnType<typeof useProjectDesks>;
function DesksHarness({ project, auth, current, expanded = false }: {
  project: string;
  auth: ReturnType<typeof makeAuth>;
  current: () => boolean;
  expanded?: boolean;
}) {
  latestDesks = useProjectDesks(project, auth, current);
  return <ProjectWorkspace workspace={latestDesks} expanded={expanded} current={current} />;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  mocks.api.mockReset();
  mocks.toast.mockReset();
  mocks.assistant = { machine_id: "mac-1", cwd: "/assistant", manager: "mgr-1" };
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("ProjectWorkspace scope, desk-file, and RenameProject fencing", () => {
  it("isolates useProjectDesks and useDeskFile across project switches sharing the same projects.json path", async () => {
    const indexCalls: { projectHint: string; gate: Deferred<{ text: string }> }[] = [];
    const fileCalls: { path: string; gate: Deferred<{ text?: string }> }[] = [];

    mocks.api.mockImplementation((path: string) => {
      if (path.includes("projects.json")) {
        const gate = deferred<{ text: string }>();
        indexCalls.push({ projectHint: String(indexCalls.length), gate });
        return gate.promise;
      }
      const gate = deferred<{ text?: string }>();
      fileCalls.push({ path, gate });
      return gate.promise;
    });

    const authA = makeAuth("owner-a", "mgr-1");
    const current = () => true;
    act(() => root.render(<DesksHarness project="alpha" auth={authA} current={current} />));
    await flush();
    expect(indexCalls).toHaveLength(1);
    expect(latestDesks.loading).toBe(true);

    // Resolve alpha's projects.json and CURRENT.md / DECISIONS.md.
    const indexJson = JSON.stringify([
      { project: "alpha", name: "Alpha Desk", direction_id: "d-alpha", folder: "proj/directions/alpha" },
      { project: "beta", name: "Beta Desk", direction_id: "d-beta", folder: "proj/directions/beta" },
    ]);
    await act(async () => {
      indexCalls[0].gate.resolve({ text: indexJson });
    });
    await flush();
    expect(latestDesks.desks?.map((d) => d.name)).toEqual(["Alpha Desk"]);
    expect(latestDesks.loading).toBe(false);

    const alphaCurrent = fileCalls.find((c) => c.path.includes("alpha%2FCURRENT.md"));
    expect(alphaCurrent).toBeTruthy();
    await act(async () => {
      alphaCurrent!.gate.resolve({ text: "Alpha secret progress" });
    });
    await flush();
    expect(host.textContent).toContain("Alpha secret progress");

    // Switch to project "beta" on the exact same assistant (identical projects.json path!).
    act(() => root.render(<DesksHarness project="beta" auth={authA} current={current} />));
    // Synchronously on the switch render, Alpha Desk must NOT leak into Beta, and loading must be true.
    expect(latestDesks.desks).toBeUndefined();
    expect(latestDesks.loading).toBe(true);
    expect(host.textContent).not.toContain("Alpha Desk");
    expect(host.textContent).not.toContain("Alpha secret progress");

    await flush();
    expect(indexCalls).toHaveLength(2);
    await act(async () => {
      indexCalls[1].gate.resolve({ text: indexJson });
    });
    await flush();
    expect(latestDesks.desks?.map((d) => d.name)).toEqual(["Beta Desk"]);

    // Switch credential owner (same mid/cwd/project) -> Beta Desk must clear synchronously.
    const authB = makeAuth("owner-b", "mgr-1");
    act(() => root.render(<DesksHarness project="beta" auth={authB} current={current} />));
    expect(latestDesks.desks).toBeUndefined();
    expect(latestDesks.loading).toBe(true);
    expect(host.textContent).not.toContain("Beta Desk");
  });

  it("blocks duplicate RenameProject submissions, closes draft on scope switch, and preserves same-scope onSaved after local unmount", async () => {
    const put1 = deferred<unknown>();
    const put2 = deferred<unknown>();
    mocks.api
      .mockImplementationOnce(() => put1.promise)
      .mockImplementationOnce(() => put2.promise);

    let scopeAlive = true;
    const onSaved = vi.fn();
    const authA = makeAuth("owner-a", "mgr-1");

    act(() => {
      root.render(
        <RenameProject project="alpha" name="Alpha" auth={authA} current={() => scopeAlive} onSaved={onSaved} />,
      );
    });
    await flush();

    // Open rename dialog and edit draft.
    const trigger = host.querySelector<HTMLButtonElement>("button")!;
    await act(async () => trigger.click());
    await flush();
    const input = document.body.querySelector<HTMLInputElement>("input")!;
    expect(input).toBeTruthy();
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Alpha Renamed");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    // Double-submit synchronously -> only ONE PUT request.
    const form = document.body.querySelector<HTMLFormElement>("form")!;
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(mocks.api).toHaveBeenCalledTimes(1);

    // Local unmount while still in the same scope (`scopeAlive === true`): onSaved MUST still fire on settle!
    act(() => root.unmount());
    await act(async () => {
      put1.resolve({ ok: true });
    });
    await flush();
    expect(onSaved).toHaveBeenCalledTimes(1);

    // Remount on alpha, open draft, then switch project to beta while open -> dialog closes immediately.
    root = createRoot(host);
    act(() => {
      root.render(
        <RenameProject project="alpha" name="Alpha" auth={authA} current={() => scopeAlive} onSaved={onSaved} />,
      );
    });
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>("button")!.click());
    await flush();
    expect(document.body.querySelector("input")).toBeTruthy();

    act(() => {
      root.render(
        <RenameProject project="beta" name="Beta" auth={authA} current={() => scopeAlive} onSaved={onSaved} />,
      );
    });
    await flush();
    expect(document.body.querySelector("input")).toBeNull();

    // Submit on beta, then invalidate scope before PUT resolves -> onSaved MUST NOT fire for stale scope.
    await act(async () => host.querySelector<HTMLButtonElement>("button")!.click());
    await flush();
    const input2 = document.body.querySelector<HTMLInputElement>("input")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input2, "Beta Renamed");
      input2.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    await act(async () => {
      document.body.querySelector<HTMLFormElement>("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(mocks.api).toHaveBeenCalledTimes(2);
    scopeAlive = false;
    await act(async () => {
      put2.resolve({ ok: true });
    });
    await flush();
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it("preserves project/owner desk isolation across seeded random interleavings (MBT)", async () => {
    const seeds = [13, 31, 59, 83, 107, 139];
    let projectSwitches = 0;
    let ownerSwitches = 0;
    let currentSettled = 0;
    let staleSettled = 0;

    interface Flight {
      owner: string;
      project: string;
      kind: "index" | "file";
      signal?: AbortSignal;
      gate: Deferred<{ text: string }>;
      settled: boolean;
    }

    for (const seed of seeds) {
      const prng = createPrng(seed);
      const flights: Flight[] = [];
      let activeOwner = "owner-1";
      let activeProject = "alpha";
      let epoch = 1;

      mocks.api.mockImplementation((path: string, init?: { tokenOwner?: string; signal?: AbortSignal }) => {
        const gate = deferred<{ text: string }>();
        const kind = path.includes("projects.json") ? "index" : "file";
        flights.push({
          owner: init?.tokenOwner ?? activeOwner,
          project: activeProject,
          kind,
          signal: init?.signal,
          gate,
          settled: false,
        });
        return gate.promise;
      });

      const renderActive = () => {
        const myEpoch = epoch;
        const auth = makeAuth(activeOwner, "mgr-1");
        act(() => {
          root.render(<DesksHarness project={activeProject} auth={auth} current={() => epoch === myEpoch} />);
        });
      };

      renderActive();
      await flush(3);

      for (let step = 0; step < 40; step++) {
        const pending = flights.filter((f) => !f.settled);
        const roll = prng.next();

        if (pending.length > 0 && roll < 0.55) {
          const f = prng.pick(pending);
          f.settled = true;
          const isCurrent = f.owner === activeOwner && f.project === activeProject && !f.signal?.aborted;
          await act(async () => {
            if (f.kind === "index") {
              f.gate.resolve({
                text: JSON.stringify([
                  { project: f.project, name: `DESK_${f.owner}_${f.project}#`, direction_id: `d-${f.project}`, folder: `p/directions/${f.project}` },
                ]),
              });
            } else {
              f.gate.resolve({ text: `FILE_${f.owner}_${f.project}#` });
            }
          });
          await flush(3);
          if (isCurrent) currentSettled += 1;
          else staleSettled += 1;
        } else if (roll < 0.78) {
          activeProject = activeProject === "alpha" ? "beta" : "alpha";
          projectSwitches += 1;
          epoch += 1;
          renderActive();
          await flush(2);
        } else {
          activeOwner = activeOwner === "owner-1" ? "owner-2" : "owner-1";
          ownerSwitches += 1;
          epoch += 1;
          renderActive();
          await flush(2);
        }

        // Invariant: every rendered desk or file marker must match the active (owner, project).
        const text = host.textContent ?? "";
        for (const m of text.matchAll(/(?:DESK|FILE)_(owner-\d+)_(alpha|beta)#/g)) {
          expect(m[1]).toBe(activeOwner);
          expect(m[2]).toBe(activeProject);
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

    expect(projectSwitches).toBeGreaterThanOrEqual(20);
    expect(ownerSwitches).toBeGreaterThanOrEqual(15);
    expect(currentSettled).toBeGreaterThanOrEqual(20);
    expect(staleSettled).toBeGreaterThanOrEqual(15);
  });
});
