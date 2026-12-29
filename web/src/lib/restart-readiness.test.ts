// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { createReadinessGate, listsRecovered, reserveReload } from "./restart-readiness";
import { clientCompatRefusal, resetClientCompatRefusal, setToken } from "./api";
import type { Calm } from "./new-version";

const calm: Calm = { hidden: false, draft: false, overlay: false, quietMs: 60_000 };

describe("createReadinessGate", () => {
  it.each([[true, 60_000], [false, 90_000]] as const)("requires continuous stability when hidden=%s", async (hidden, duration) => {
    let now = 0;
    let ready = true;
    const gate = createReadinessGate(() => now, async () => ready);
    const check = () => gate.gate({ ...calm, hidden });
    for (; now < duration; now += 15_000) expect(await check()).toBe(false);
    ready = false;
    expect(await check()).toBe(false);
    ready = true;
    const end = now + 15_000 + duration;
    for (now += 15_000; now < end; now += 15_000) expect(await check()).toBe(false);
    expect(await check()).toBe(true);
  });

  it("discards a late success from an older build and resets after a suspended tab", async () => {
    let now = 0;
    let finish!: (ok: boolean) => void;
    const probe = vi.fn(async () => true).mockImplementationOnce(() => new Promise<boolean>(r => { finish = r; }));
    const gate = createReadinessGate(() => now, probe);
    const old = gate.gate(calm, 1);
    expect(await gate.gate(calm, 2)).toBe(false);
    finish(true);
    expect(await old).toBe(false);
    now += 180_000;
    expect(await gate.gate(calm, 2)).toBe(false);
  });

  it("never releases a permanently unstable page and skips busy tabs", async () => {
    let now = 0;
    const probe = vi.fn(async () => false);
    const gate = createReadinessGate(() => now, probe);
    for (; now <= 300_000; now += 15_000) expect(await gate.gate(calm)).toBe(false);
    await gate.gate({ ...calm, hidden: true, held: "Recording" });
    expect(probe).toHaveBeenCalledTimes(21);
  });

  it("spaces simultaneous tab reservations and lets the second tab proceed later", async () => {
    localStorage.clear();
    const first = await reserveReload(100_000);
    expect(first).toBe(true);
    expect(await reserveReload(100_000)).toBe(false);
    expect(await reserveReload(115_000)).toBe(true);
  });

  it("fails closed on any refused probe and immediately forwards mandatory upgrades", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ code: "app_too_old" }, { status: 409 })));
    try {
      expect(await listsRecovered()).toBe(false);
      expect(clientCompatRefusal()?.code).toBe("app_too_old");
      resetClientCompatRefusal();
      for (const status of [400, 403, 404, 409, 429, 500, 501]) {
        vi.stubGlobal("fetch", vi.fn(async () => Response.json({ error: "refused" }, { status })));
        expect(await listsRecovered()).toBe(false);
      }
    } finally {
      resetClientCompatRefusal();
      vi.unstubAllGlobals();
    }
  });

  it("signs its probes like every other read, since the hub answers a bare fetch 401", async () => {
    setToken("probe-token");
    vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) =>
      new Headers(init?.headers).get("Authorization") === "Bearer probe-token"
        ? Response.json({})
        : Response.json({ error: "unauthorized" }, { status: 401 })));
    try {
      expect(await listsRecovered()).toBe(true);
    } finally {
      setToken("");
      vi.unstubAllGlobals();
    }
  });

  it("probes the exact first-screen list reads, including assistant tasks and the federated session query", async () => {
    const calls: string[] = [];
    const fetchMock = vi.fn(async (url: string) => {
      calls.push(url);
      // Live restart test 2026-12-29: a bare limit=1 probe answered 200 while the real cross-machine session query
      // still answered 409 and /assistant/tasks took ~10 s. Those must keep the old page.
      if (url.includes("/sessions?") && url.includes("cross_machine_hierarchy=1")) {
        return new Response(JSON.stringify({ code: "revision_expired" }), {
          status: 409, headers: { "content-type": "application/json" },
        });
      }
      if (url.includes("/assistant/tasks")) {
        return new Response(JSON.stringify({ code: "assistant_offline" }), {
          status: 503, headers: { "content-type": "application/json" },
        });
      }
      return new Response("{}", { status: 200, headers: { "content-type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);
    expect(await listsRecovered()).toBe(false);
    expect(calls.some((u) => u.includes("/tasks/revision"))).toBe(false);
    expect(calls.some((u) => u.includes("/tasks?limit=1"))).toBe(true);
    expect(calls.some((u) => u.includes("cross_machine_hierarchy=1"))).toBe(true);
    expect(calls.some((u) => u.includes("/assistant/tasks"))).toBe(true);

    // every real first-screen read answers 200: ready to reload
    fetchMock.mockImplementation(async (url: string) => {
      calls.push(url);
      return new Response("{}", { status: 200, headers: { "content-type": "application/json" } });
    });
    expect(await listsRecovered()).toBe(true);
    vi.unstubAllGlobals();
  });

  it("does not release while /assistant/tasks is still starting even if the other lists answer", async () => {
    const fetchMock = vi.fn(async (url: string) => {
      if (url.includes("/assistant/tasks")) {
        return new Response("slow", { status: 503, headers: { "content-type": "application/json" } });
      }
      return new Response("{}", { status: 200, headers: { "content-type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);
    expect(await listsRecovered()).toBe(false);
    vi.unstubAllGlobals();
  });

  it("keeps waiting through repeated 409s and releases only after both lists recover", async () => {
    let status = 409;
    let calls = 0;
    let now = 0;
    const gate = createReadinessGate(() => now, async () => {
      calls += 1;
      return status === 200;
    });
    expect(await gate.gate(calm)).toBe(false);
    expect(await gate.gate(calm)).toBe(false);
    expect(calls).toBe(2); // each completed tick re-probes within the window
    status = 200;
    for (; now < 90_000; now += 15_000) expect(await gate.gate(calm)).toBe(false);
    expect(await gate.gate(calm)).toBe(true);
  });

  describe("a manager that does not offer Core Tasks", () => {
    const unavailable = { code: "tasks_contracts_unavailable", error: "off" };
    let now = 0;
    let tasks: () => Response;
    const start = () => {
      now = 0;
      vi.stubGlobal("fetch", vi.fn(async (url: string) => url.includes("/tasks?limit=1") ? tasks() : Response.json({})));
      return createReadinessGate(() => now, listsRecovered);
    };
    afterEach(() => vi.unstubAllGlobals());

    it.each([true, false])("updates once that answer has held for five minutes (hidden=%s)", async (hidden) => {
      tasks = () => Response.json(unavailable, { status: 409 });
      const gate = start();
      for (; now < 300_000; now += 15_000) expect(await gate.gate({ ...calm, hidden })).toBe(false);
      expect(await gate.gate({ ...calm, hidden })).toBe(true);
    });

    it("never counts a restart's temporary 409 toward the wait for recovered lists", async () => {
      tasks = () => Response.json(unavailable, { status: 409 });
      const gate = start();
      for (; now < 240_000; now += 15_000) expect(await gate.gate(calm)).toBe(false);
      tasks = () => Response.json({});
      const recovered = now;
      for (; now < recovered + 90_000; now += 15_000) expect(await gate.gate(calm)).toBe(false);
      expect(await gate.gate(calm)).toBe(true);
    });

    it("starts the five minutes again after an outage, and never accepts another 409", async () => {
      tasks = () => Response.json(unavailable, { status: 409 });
      const gate = start();
      for (; now < 285_000; now += 15_000) expect(await gate.gate(calm)).toBe(false);
      tasks = () => Response.json({ code: "assistant_offline" }, { status: 503 });
      expect(await gate.gate(calm)).toBe(false);
      tasks = () => Response.json(unavailable, { status: 409 });
      now += 15_000;
      expect(await gate.gate(calm)).toBe(false);
      tasks = () => Response.json({ code: "revision_expired" }, { status: 409 });
      for (let i = 0; i < 30; i++, now += 15_000) expect(await gate.gate(calm)).toBe(false);
    });
  });

  it("does not start a second probe while one is in flight", async () => {
    let resolve!: (v: boolean) => void;
    const probe = vi.fn(() => new Promise<boolean>((r) => { resolve = r; }));
    const gate = createReadinessGate(() => 1_000, probe);
    const first = gate.gate(calm);
    const second = gate.gate(calm);
    expect(await second).toBe(false);
    expect(probe).toHaveBeenCalledOnce();
    resolve(true);
    expect(await first).toBe(false);
  });

  it("swallows a rejecting probe and keeps waiting", async () => {
    const gate = createReadinessGate(() => 1_000, async () => { throw new Error("boom"); });
    await expect(gate.gate(calm)).resolves.toBe(false);
  });
});
