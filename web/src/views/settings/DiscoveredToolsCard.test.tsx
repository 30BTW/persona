// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { clearExecutionCatalogCache, type DiscoveredToolsResponse } from "../../lib/execution";
import { createPrng } from "../../test/mbt-engine";
import { DiscoveredToolsCard } from "./DiscoveredToolsCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const toastSpy = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../ui/atoms")>();
  return { ...real, toast: (...args: unknown[]) => toastSpy(...args) };
});

let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, code = 200) =>
  new Response(JSON.stringify(body), { status: code, headers: { "content-type": "application/json" } });

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  toastSpy.mockReset();
  clearExecutionCatalogCache();
  await initI18n("en");
  await act(async () => setToken("discovered-init"));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("DiscoveredToolsCard", () => {
  it("hides cleanly on 404 for older hubs", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ error: "not found" }, 404)));
    await act(async () => root.render(<DiscoveredToolsCard />));
    await flush();
    expect(host.innerHTML).toBe("");
  });

  it("renders per-machine external tools, source badges, references, auto-grandfathered notice, and toggles opt-in state", async () => {
    let state: DiscoveredToolsResponse = {
      version: 1,
      entries: [
        { key: "runtime:dsh:dsh", machine: "box-1", source: "dsh", launcher: "dsh", enabled: true, auto_grandfathered: true, reason: "referenced by task:rt_1" },
      ],
      tools: [],
      machines: [
        {
          machine: "box-1",
          name: "Office Mac",
          online: true,
          tools: [
            {
              key: "runtime:dsh:dsh",
              machine: "box-1",
              machine_name: "Office Mac",
              online: true,
              launcher: "dsh",
              source: "dsh",
              source_kind: "runtime_socket",
              enabled: true,
              auto_grandfathered: true,
              reason: "referenced by task:rt_1",
              references: ["task:rt_1"],
            },
            {
              key: "shell:zshrc:pi",
              machine: "box-1",
              machine_name: "Office Mac",
              online: true,
              launcher: "pi",
              source: "zshrc",
              source_kind: "shell_path",
              enabled: false,
            },
          ],
        },
      ],
    };

    const calls: { method: string; url: string; body?: unknown }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
      calls.push({ method, url, body });
      if (method === "GET" && url.endsWith("/execution/discovered")) {
        return json(state);
      }
      if (method === "PUT" && url.endsWith("/execution/discovered")) {
        state = {
          ...state,
          ok: true,
          machines: state.machines.map((m) => ({
            ...m,
            tools: m.tools.map((tool) =>
              tool.machine === body.machine && tool.launcher === body.launcher
                ? { ...tool, enabled: body.enabled, auto_grandfathered: false }
                : tool,
            ),
          })),
        };
        return json(state);
      }
      return json({ error: "not found" }, 404);
    }));

    await act(async () => root.render(<DiscoveredToolsCard />));
    await flush();

    expect(host.textContent).toContain(t("execution.discovered_title"));
    expect(host.textContent).toContain("Office Mac");
    expect(host.textContent).toContain(t("execution.discovered_source_runtime"));
    expect(host.textContent).toContain(t("execution.discovered_source_shell"));
    expect(host.textContent).toContain(t("execution.discovered_grandfathered"));
    expect(host.textContent).toContain("task:rt_1");

    const piRow = host.querySelector('[data-discovered-tool="box-1:pi"]')!;
    const piSwitch = piRow.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(piSwitch.getAttribute("aria-checked")).toBe("false");

    await act(async () => {
      piSwitch.click();
    });
    await flush();

    expect(calls.some((c) => c.method === "PUT" && c.url.endsWith("/execution/discovered"))).toBe(true);
    const put = calls.find((c) => c.method === "PUT")!;
    expect(put.body).toEqual({ machine: "box-1", source: "zshrc", launcher: "pi", enabled: true });
    expect(piSwitch.getAttribute("aria-checked")).toBe("true");

    // Turning off a grandfathered tool sends enabled=false and clears the auto-grandfathered badge.
    const dshRow = host.querySelector('[data-discovered-tool="box-1:dsh"]')!;
    const dshSwitch = dshRow.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(dshSwitch.getAttribute("aria-checked")).toBe("true");
    await act(async () => {
      dshSwitch.click();
    });
    await flush();
    expect(dshSwitch.getAttribute("aria-checked")).toBe("false");
    expect(dshRow.textContent).not.toContain(t("execution.discovered_grandfathered"));
  });

  it("shows empty hint when no external tools are discovered", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => json({ version: 1, tools: [], machines: [], entries: [] })));
    await act(async () => root.render(<DiscoveredToolsCard />));
    await flush();
    expect(host.textContent).toContain(t("execution.discovered_empty"));
  });

  it("hides core auto-enabled cursor entries while keeping external tools toggleable", async () => {
    const state: DiscoveredToolsResponse = {
      version: 1,
      entries: [],
      tools: [],
      machines: [
        {
          machine: "box-1",
          name: "Office Mac",
          online: true,
          tools: [
            {
              key: "shell:zshrc:cursor",
              machine: "box-1",
              machine_name: "Office Mac",
              online: true,
              launcher: "cursor",
              display_name: "Cursor",
              agent: "cursor",
              source: "zshrc",
              source_kind: "shell_path",
              enabled: false,
            },
            {
              key: "shell:zshrc:pi",
              machine: "box-1",
              machine_name: "Office Mac",
              online: true,
              launcher: "pi",
              source: "zshrc",
              source_kind: "shell_path",
              enabled: false,
            },
          ],
        },
      ],
    };
    vi.stubGlobal("fetch", vi.fn(async () => json(state)));
    await act(async () => root.render(<DiscoveredToolsCard />));
    await flush();
    expect(host.querySelector('[data-discovered-tool="box-1:cursor"]')).toBeNull();
    expect(host.querySelector('[data-discovered-tool="box-1:pi"]')).not.toBeNull();
  });

  it("serializes toggles, reloads cleanly on credential switches, and fences stale reads and writes", async () => {
    const makeResponse = (prefix: string, aOn: boolean, bOn: boolean): DiscoveredToolsResponse => ({
      version: 1,
      entries: [],
      tools: [],
      machines: [
        {
          machine: `${prefix}-box`,
          name: `${prefix} Box`,
          online: true,
          tools: [
            {
              key: `shell:zshrc:${prefix}-a`,
              machine: `${prefix}-box`,
              online: true,
              launcher: `${prefix}-a`,
              source: "zshrc",
              source_kind: "shell_path",
              enabled: aOn,
            },
            {
              key: `shell:zshrc:${prefix}-b`,
              machine: `${prefix}-box`,
              online: true,
              launcher: `${prefix}-b`,
              source: "zshrc",
              source_kind: "shell_path",
              enabled: bOn,
            },
          ],
        },
      ],
    });

    interface PendingReq {
      id: number;
      method: string;
      owner: string;
      body?: { machine: string; launcher: string; enabled: boolean };
      resolve: (r: Response) => void;
      reject: (e: Error) => void;
    }
    const reqs: PendingReq[] = [];
    vi.stubGlobal("fetch", vi.fn((_input: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        const method = init?.method ?? "GET";
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        reqs.push({ id: reqs.length + 1, method, owner: credentialOwner(), body, resolve, reject });
      }),
    ));

    await act(async () => setToken("disc-owner-a"));
    await act(async () => root.render(<DiscoveredToolsCard />));
    await flush();
    expect(reqs).toHaveLength(1);
    expect(reqs[0].method).toBe("GET");

    // 1. Hub A read resolves.
    await act(async () => reqs[0].resolve(json(makeResponse("hubA", false, false))));
    await flush();
    const switchA = () => host.querySelector<HTMLButtonElement>('[data-discovered-tool="hubA-box:hubA-a"] [role="switch"]');
    const switchB = () => host.querySelector<HTMLButtonElement>('[data-discovered-tool="hubA-box:hubA-b"] [role="switch"]');
    expect(switchA()?.getAttribute("aria-checked")).toBe("false");
    expect(switchB()?.getAttribute("aria-checked")).toBe("false");

    // 2. Same-tick double click on switch A and simultaneous click on switch B must dispatch only ONE PUT.
    await act(async () => {
      switchA()!.click();
      switchA()!.click();
      switchB()!.click();
    });
    expect(reqs.filter((r) => r.method === "PUT")).toHaveLength(1);
    expect(switchA()?.disabled).toBe(true);
    expect(switchB()?.disabled).toBe(true);

    // 3. Switch credential owner to Hub B while Hub A's PUT is in flight -> immediately resets and fetches Hub B.
    await act(async () => setToken("disc-owner-b"));
    await flush();
    expect(host.querySelector('[data-discovered-tool="hubA-box:hubA-a"]')).toBeNull();
    const hubBGet = reqs.find((r) => r.method === "GET" && r.owner === credentialOwner());
    expect(hubBGet).toBeDefined();

    // Hub A's in-flight PUT settles AFTER switching to Hub B -> must NOT overwrite Hub B or toast!
    const hubAPut = reqs.find((r) => r.method === "PUT")!;
    await act(async () => hubAPut.resolve(json(makeResponse("hubA", true, false))));
    await flush();
    expect(host.querySelector('[data-discovered-tool="hubA-box:hubA-a"]')).toBeNull();
    expect(toastSpy).not.toHaveBeenCalled();

    // Hub B's GET resolves with 404 (hides card), then switching to Hub C reloads cleanly and shows Hub C tools!
    await act(async () => hubBGet!.resolve(json({ error: "not found" }, 404)));
    await flush();
    expect(host.innerHTML).toBe("");

    await act(async () => setToken("disc-owner-c"));
    await flush();
    const hubCGet = reqs.find((r) => r.method === "GET" && r.owner === credentialOwner());
    expect(hubCGet).toBeDefined();
    await act(async () => hubCGet!.resolve(json(makeResponse("hubC", true, false))));
    await flush();
    expect(host.querySelector('[data-discovered-tool="hubC-box:hubC-a"]')).not.toBeNull();

    // 4. Unmounting while a PUT is in flight suppresses post-unmount toast.
    const hubCSwitch = host.querySelector<HTMLButtonElement>('[data-discovered-tool="hubC-box:hubC-a"] [role="switch"]')!;
    await act(async () => hubCSwitch.click());
    const hubCPut = reqs[reqs.length - 1];
    expect(hubCPut.method).toBe("PUT");
    await act(async () => root.render(null));
    await act(async () => hubCPut.reject(new Error("late-fail")));
    await flush();
    expect(toastSpy).not.toHaveBeenCalled();
  });

  it("maintains owner isolation and serialized snapshots across seeded random interleavings (MBT)", async () => {
    interface InFlight {
      id: number;
      method: "GET" | "PUT";
      owner: string;
      launcher?: string;
      next?: boolean;
      settled: boolean;
      resolve: (r: Response) => void;
      reject: (e: Error) => void;
    }
    const flights: InFlight[] = [];
    const serverState = new Map<string, { a: boolean; b: boolean }>();
    const ownerTag = new Map<string, string>();

    const snapshotFor = (owner: string): DiscoveredToolsResponse => {
      const tag = ownerTag.get(owner) ?? "unk";
      const st = serverState.get(owner) ?? { a: false, b: false };
      return {
        version: 1,
        entries: [],
        tools: [],
        machines: [
          {
            machine: `${tag}-m`,
            name: `${tag}-m`,
            online: true,
            tools: [
              { key: `${tag}:a`, machine: `${tag}-m`, online: true, launcher: `${tag}-a`, source: "zshrc", source_kind: "shell_path", enabled: st.a },
              { key: `${tag}:b`, machine: `${tag}-m`, online: true, launcher: `${tag}-b`, source: "zshrc", source_kind: "shell_path", enabled: st.b },
            ],
          },
        ],
      };
    };

    vi.stubGlobal("fetch", vi.fn((_input: RequestInfo | URL, init?: RequestInit) =>
      new Promise<Response>((resolve, reject) => {
        const method = (init?.method ?? "GET") as "GET" | "PUT";
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : undefined;
        const entry: InFlight = {
          id: flights.length + 1,
          method,
          owner: credentialOwner(),
          launcher: body?.launcher,
          next: body?.enabled,
          settled: false,
          resolve: (r) => { entry.settled = true; resolve(r); },
          reject: (e) => { entry.settled = true; reject(e); },
        };
        flights.push(entry);
      }),
    ));

    const stats = {
      getsResolved: 0,
      getsRejected: 0,
      putsDispatched: 0,
      doubleTogglesBlocked: 0,
      putsResolved: 0,
      putsRejected: 0,
      ownerSwitches: 0,
      unmounts: 0,
      crossOwnerSuppressed: 0,
    };

    for (const seed of [13, 37, 61, 89]) {
      const rng = createPrng(seed);
      flights.length = 0;
      serverState.clear();
      ownerTag.clear();
      toastSpy.mockClear();

      let ownerIdx = 0;
      const switchOwner = async () => {
        ownerIdx++;
        const tag = `o${seed}_${ownerIdx}`;
        await act(async () => setToken(`mbt-disc-${tag}`));
        const cur = credentialOwner();
        ownerTag.set(cur, tag);
        serverState.set(cur, { a: false, b: false });
      };

      await switchOwner();
      let mounted = true;
      await act(async () => root.render(<DiscoveredToolsCard />));
      await flush();

      for (let step = 0; step < 50; step++) {
        const pending = flights.filter((f) => !f.settled);
        const curOwner = credentialOwner();
        const curTag = ownerTag.get(curOwner)!;
        const roll = rng.int(100);

        // Invariant: if mounted, NEVER render another owner's discovered machines.
        if (mounted) {
          const shownMachines = [...host.querySelectorAll("[data-discovered-machine]")].map((el) =>
            el.getAttribute("data-discovered-machine"),
          );
          for (const m of shownMachines) expect(m).toBe(`${curTag}-m`);
        }

        if (mounted && roll < 28) {
          const switches = [...host.querySelectorAll<HTMLButtonElement>('[role="switch"]')];
          if (switches.length > 0 && !switches[0].disabled) {
            const target = rng.pick(switches);
            const other = switches[switches.length - 1];
            const putsBefore = flights.filter((f) => f.method === "PUT").length;
            const dbl = rng.bool(0.5);
            await act(async () => {
              target.click();
              if (dbl) other.click();
            });
            const putsAfter = flights.filter((f) => f.method === "PUT").length;
            expect(putsAfter - putsBefore).toBe(1);
            stats.putsDispatched++;
            if (dbl) stats.doubleTogglesBlocked++;
          }
        } else if (roll < 44) {
          await switchOwner();
          stats.ownerSwitches++;
          await flush();
        } else if (roll < 56) {
          mounted = !mounted;
          if (!mounted) stats.unmounts++;
          await act(async () => root.render(mounted ? <DiscoveredToolsCard /> : null));
          await flush();
        } else if (pending.length > 0) {
          const flight = rng.pick(pending);
          const ownerBefore = credentialOwner();
          const toastsBefore = toastSpy.mock.calls.length;
          const sameOwner = flight.owner === ownerBefore;

          if (flight.method === "GET") {
            if (rng.bool(0.8)) {
              stats.getsResolved++;
              await act(async () => flight.resolve(json(snapshotFor(flight.owner))));
            } else {
              stats.getsRejected++;
              await act(async () => flight.resolve(json({ error: "not found" }, 404)));
            }
            await flush();
            if (!sameOwner) stats.crossOwnerSuppressed++;
          } else {
            if (rng.bool(0.7)) {
              stats.putsResolved++;
              const st = serverState.get(flight.owner) ?? { a: false, b: false };
              if (flight.launcher?.endsWith("-a")) st.a = Boolean(flight.next);
              else st.b = Boolean(flight.next);
              serverState.set(flight.owner, st);
              await act(async () => flight.resolve(json(snapshotFor(flight.owner))));
            } else {
              stats.putsRejected++;
              await act(async () => flight.reject(new Error(`put-fail-${flight.id}`)));
            }
            await flush();
            if (!mounted || !sameOwner) {
              expect(toastSpy.mock.calls.length).toBe(toastsBefore);
              if (!sameOwner) stats.crossOwnerSuppressed++;
            }
          }
        }
      }

      // Drain remaining flights cleanly.
      for (const flight of flights.filter((f) => !f.settled)) {
        await act(async () => flight.resolve(json(snapshotFor(flight.owner))));
        await flush();
      }
    }

    // Anti-vacuity assertions.
    expect(stats.getsResolved).toBeGreaterThan(5);
    expect(stats.putsDispatched).toBeGreaterThan(5);
    expect(stats.doubleTogglesBlocked).toBeGreaterThan(2);
    expect(stats.putsResolved).toBeGreaterThan(3);
    expect(stats.putsRejected).toBeGreaterThan(1);
    expect(stats.ownerSwitches).toBeGreaterThan(5);
    expect(stats.unmounts).toBeGreaterThan(3);
    expect(stats.crossOwnerSuppressed).toBeGreaterThan(0);
  });
});
