// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { addCatalogs, initI18n } from "../../i18n";
import { executionPools as executionPoolsModule } from "./module";
import { PoolsStudioView } from "./PoolsStudioView";
import { resetPoolSlotsForTest } from "./pool-slots";

vi.mock("./ExecutionPoolsCard", () => ({
  ExecutionPoolsCard: () => <div data-testid="mock-execution-pools-card">Pools Card</div>,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  await addCatalogs(executionPoolsModule.locales!);
  localStorage.clear();
  resetPoolSlotsForTest();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetPoolSlotsForTest();
  vi.unstubAllGlobals();
});

describe("PoolsStudioView", () => {
  it("switches between pool detail and the collapsible usage board, and saves core purpose pool slots", async () => {
    const calls: Array<{ url: string; method: string; body?: unknown }> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = (init?.method ?? "GET").toUpperCase();
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        calls.push({ url, method, body });
        if (url.endsWith("/execution/pools")) {
          return json({
            revision: 1,
            pools: [
              { id: "pool-node-1", name: "Primary Node Pool", kind: "node", ready_machines: ["m1"], active_tasks: 0, available_slots: -1 },
              { id: "pool-node-2", name: "Backup Node Pool", kind: "node", ready_machines: ["m2"], active_tasks: 0, available_slots: -1 },
              { id: "pool-api-1", name: "Fast API Pool", kind: "api", ready_machines: [], active_tasks: 0, available_slots: -1 },
            ],
            rollbacks: [],
          });
        }
        if (url.endsWith("/model-config")) {
          return json({
            purposes: [
              { id: "assistant.main", name: "Main chat", group: "", kind: "launcher", override: {}, effective: {}, revision: 2, pool: "pool-node-1" },
              { id: "agent.new", name: "Default Agent", group: "", kind: "launcher", override: {}, effective: {}, revision: 1 },
              { id: "assistant.supervise", name: "Supervision", group: "", kind: "launcher", override: {}, effective: {}, revision: 1 },
            ],
            providers: [],
          });
        }
        if (url.includes("/model-config/purposes/") && method === "PATCH") {
          return json({ ok: true });
        }
        return json({});
      }),
    );

    await act(async () => {
      root.render(<PoolsStudioView />);
    });
    await flush();

    // Left rail lists pools with quiet usage badge on pool-node-1 and right pane shows selected pool + UsedByLine.
    expect(host.querySelector('[data-testid="mock-execution-pools-card"]')).toBeTruthy();
    expect(host.querySelectorAll('[data-testid="pool-usage-badge"]')).toHaveLength(1);
    expect(host.querySelector('[data-testid="pool-used-by"]')?.textContent).toContain("Main chat");

    // Clicking "Where pools are used" opens the collapsible PoolSlotsBoard.
    const entry = host.querySelector<HTMLButtonElement>('[data-testid="pool-usage-entry"]')!;
    await act(async () => {
      entry.click();
    });
    await flush();
    expect(entry.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-testid="pool-slots-board"]')).toBeTruthy();

    // Main chat (required, bound) lists only node pools (no API pool, no "no pool" option).
    const chatSelect = host.querySelector<HTMLSelectElement>('[data-pool-slot="chat"] select')!;
    expect(Array.from(chatSelect.options).map((o) => o.value)).toEqual(["pool:pool-node-1", "pool:pool-node-2"]);

    // Default Agent (inheriting) keeps the "" ("Follow main chat") option + node pools only.
    const agentSelect = host.querySelector<HTMLSelectElement>('[data-pool-slot="agent"] select')!;
    expect(Array.from(agentSelect.options).map((o) => o.value)).toEqual(["", "pool:pool-node-1", "pool:pool-node-2"]);

    // Switching Default Agent to pool-node-2 PATCHes /model-config/purposes/agent.new.
    await act(async () => {
      agentSelect.value = "pool:pool-node-2";
      agentSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const patchCall = calls.find((c) => c.url.endsWith("/model-config/purposes/agent.new") && c.method === "PATCH");
    expect(patchCall?.body).toEqual({ revision: 1, pool: "pool-node-2" });
  });
});
