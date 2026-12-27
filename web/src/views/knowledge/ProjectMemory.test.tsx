// @vitest-environment jsdom
// Project memory section (#33599, PR #44155): lists effective records with type/time/text; retires with an optional
// reason and confirmation, removes immediately, rolls back on failure and shows the hub's list; an old hub without the
// route (404/405/501) hides the section silently; kb.changed memory frames refresh it.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => {
  const listeners = new Map<string, Set<(message: Record<string, unknown>) => void>>();
  return {
    listeners,
    onHubEvent: vi.fn((type: string, listener: (message: Record<string, unknown>) => void) => {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type)!.add(listener);
      return () => listeners.get(type)?.delete(listener);
    }),
  };
});

vi.mock("../../lib/store", () => ({ onHubEvent: hub.onHubEvent }));

import { initI18n, t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { ago } from "../../lib/format";
import { projectMemoryDeps, ProjectMemory } from "./ProjectMemory";
import type { ProjectMemoryDeps } from "./ProjectMemory";
import type { ProjectMemoryRecord, ProjectMemoryRetireResponse } from "../../lib/kb-project-memory";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

const NOW = Date.UTC(2026, 11, 27, 8, 0, 0);
const WHEN = new Date(NOW - 2 * 3600_000).toISOString();

const MEMORY: ProjectMemoryRecord[] = [
  { id: "dec-1", type: "decision", text: "Ship the memory route behind full credentials.", recorded_at: WHEN },
  { id: "pit-1", type: "pitfall", text: "Never fetch the personal fork.", recorded_at: WHEN },
  { id: "out-1", type: "outcome", text: "Owner route merged.", recorded_at: WHEN },
  { id: "dec-2", type: "decision", text: "Keep the UI in web/.", recorded_at: WHEN },
  { id: "pit-2", type: "pitfall", text: "Avoid the shared git stash.", recorded_at: WHEN },
  { id: "out-2", type: "outcome", text: "Gates green.", recorded_at: WHEN },
];

const listOf = (records: ProjectMemoryRecord[] = MEMORY) => vi.fn(async () => ({ records }));
const retireResult = (records: ProjectMemoryRecord[]): ProjectMemoryRetireResponse => ({
  status: "created",
  record: { id: records[0]?.id ?? "x" },
  records,
});

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const buttons = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === label);
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');

async function mount(deps: ProjectMemoryDeps) {
  await act(async () => root.render(<ProjectMemory deps={deps} current={() => true} />));
  await flush();
}

function setValue(el: HTMLTextAreaElement, value: string) {
  const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
  set.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  hub.listeners.clear();
  hub.onHubEvent.mockClear();
});

describe("ProjectMemory", () => {
  it("lists type label, time and text for each record", async () => {
    await mount({ list: listOf(MEMORY.slice(0, 3)), retire: vi.fn(), formatAgo: () => ago(WHEN, NOW) });
    const text = host.textContent ?? "";
    expect(text).toContain(t("knowledge-projectmemory.title"));
    expect(text).toContain(t("knowledge-projectmemory.kind_decision"));
    expect(text).toContain(t("knowledge-projectmemory.kind_pitfall"));
    expect(text).toContain(t("knowledge-projectmemory.kind_outcome"));
    expect(text).toContain("Ship the memory route behind full credentials.");
    expect(text).toContain(ago(WHEN, NOW));
    expect(host.querySelectorAll("li")).toHaveLength(3);
    expect(buttons(t("knowledge-projectmemory.retire"))).toHaveLength(3);
  });

  it("shows an empty state when the project has no effective memory", async () => {
    await mount({ list: listOf([]), retire: vi.fn() });
    expect(host.textContent).toContain(t("knowledge-projectmemory.title"));
    expect(host.textContent).toContain(t("knowledge-projectmemory.empty"));
    expect(host.querySelectorAll("li")).toHaveLength(0);
  });

  it("caps the list at five with Show all", async () => {
    await mount({ list: listOf(MEMORY), retire: vi.fn() });
    expect(host.querySelectorAll("li")).toHaveLength(5);
    const more = buttons(t("knowledge-projectmemory.show_all", { count: MEMORY.length }))[0];
    expect(more).toBeDefined();
    await act(async () => more.click());
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(6);
  });

  it.each([404, 405, 501])("hides completely on old hub status %s without an error", async (status) => {
    await mount({
      list: vi.fn(async () => { throw new ApiError(status, "not supported", {}); }),
      retire: vi.fn(),
    });
    expect(host.innerHTML).toBe("");
    expect(host.textContent).not.toContain(t("knowledge-projectmemory.load_failed", { error: "" }));
  });

  it("shows a retryable load error for other failures and recovers", async () => {
    let fail = true;
    const list = vi.fn(async () => {
      if (fail) throw new ApiError(500, "boom", {});
      return { records: MEMORY.slice(0, 1) };
    });
    await mount({ list, retire: vi.fn(), formatError: (e) => (e instanceof ApiError ? e.message : String(e)) });
    expect(host.textContent).toContain(t("knowledge-projectmemory.load_failed", { error: "boom" }));
    expect(buttons(t("knowledge-projectmemory.retry"))).toHaveLength(1);
    fail = false;
    await act(async () => buttons(t("knowledge-projectmemory.retry"))[0].click());
    await flush();
    expect(host.textContent).toContain("Ship the memory route behind full credentials.");
  });

  it("asks before retiring, sends the optional reason, removes immediately and adopts the hub list", async () => {
    let resolveDelete!: (value: ProjectMemoryRetireResponse) => void;
    const pending = new Promise<ProjectMemoryRetireResponse>((res) => { resolveDelete = res; });
    const retire = vi.fn(() => pending);
    await mount({ list: listOf(MEMORY.slice(0, 2)), retire });

    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0].click());
    expect(retire).not.toHaveBeenCalled();
    expect(dialog()).toBeTruthy();
    expect(document.body.textContent).toContain(t("knowledge-projectmemory.retire_body"));
    const area = document.querySelector<HTMLTextAreaElement>("textarea")!;
    await act(async () => setValue(area, "  obsolete now  "));

    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    expect(retire).toHaveBeenCalledWith("dec-1", "  obsolete now  ", expect.any(AbortSignal));
    // Immediate optimistic removal before the answer arrives.
    expect(host.textContent).not.toContain("Ship the memory route behind full credentials.");

    await act(async () => resolveDelete(retireResult([MEMORY[1]])));
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).toContain("Never fetch the personal fork.");
    expect(host.textContent).not.toContain("Ship the memory route behind full credentials.");
  });

  it("retries without a reason and disables confirm over the reason limit", async () => {
    const retire = vi.fn(async () => retireResult([]));
    await mount({ list: listOf(MEMORY.slice(0, 1)), retire });
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0].click());
    const area = document.querySelector<HTMLTextAreaElement>("textarea")!;
    await act(async () => setValue(area, "x".repeat(501)));
    expect(buttons(t("knowledge-projectmemory.retire")).at(-1)!.disabled).toBe(true);
    await act(async () => setValue(area, ""));
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(retire).toHaveBeenCalledWith("dec-1", "", expect.any(AbortSignal));
  });

  it("rolls the row back and shows the failure, then succeeds on retry", async () => {
    let fail = true;
    const retire = vi.fn(async () => {
      if (fail) throw new Error("Synthetic failure");
      return retireResult([MEMORY[1]]);
    });
    await mount({ list: listOf(MEMORY.slice(0, 2)), retire });
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0].click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    // The optimistic removal is rolled back and the dialog stays with an error.
    expect(host.textContent).toContain("Ship the memory route behind full credentials.");
    expect(document.body.textContent).toContain(t("knowledge-projectmemory.retire_failed", { error: "Synthetic failure" }));
    expect(dialog()).toBeTruthy();

    fail = false;
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).toContain("Never fetch the personal fork.");
  });

  it("fences an in-flight list read so a slow GET cannot resurrect a retired record", async () => {
    let resolveStale!: (value: { records: ProjectMemoryRecord[] }) => void;
    let staleSignal: AbortSignal | undefined;
    const list = vi.fn((signal?: AbortSignal) => {
      if (list.mock.calls.length === 1) return Promise.resolve({ records: MEMORY.slice(0, 2) });
      return new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => {
        staleSignal = signal;
        resolveStale = resolve;
      });
    });
    const retire = vi.fn(async () => retireResult([MEMORY[1]]));
    let notify: () => void = () => {};
    await mount({ list, retire, subscribeChanged: (listener) => { notify = listener; return () => {}; } });

    // A kb.changed refresh is already in flight when the owner confirms retirement.
    await act(async () => notify());
    await flush();
    expect(list).toHaveBeenCalledTimes(2);
    expect(staleSignal?.aborted).toBe(false);

    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0].click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());

    // Starting retirement cancels and invalidates that older list read.
    expect(staleSignal?.aborted).toBe(true);
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).toContain("Never fetch the personal fork.");

    // The slow GET answers after the fast DELETE; its stale list must not repaint the retired row.
    await act(async () => resolveStale({ records: MEMORY.slice(0, 2) }));
    await flush();
    expect(host.textContent).not.toContain("Ship the memory route behind full credentials.");
    expect(host.textContent).toContain("Never fetch the personal fork.");
  });

  it("keeps the failure rollback authoritative over a list read already in flight", async () => {
    let resolveStale!: (value: { records: ProjectMemoryRecord[] }) => void;
    let staleSignal: AbortSignal | undefined;
    const list = vi.fn((signal?: AbortSignal) => {
      if (list.mock.calls.length === 1) return Promise.resolve({ records: MEMORY.slice(0, 2) });
      return new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => {
        staleSignal = signal;
        resolveStale = resolve;
      });
    });
    const retire = vi.fn(async () => {
      throw new Error("Synthetic failure");
    });
    let notify: () => void = () => {};
    await mount({ list, retire, subscribeChanged: (listener) => { notify = listener; return () => {}; } });

    await act(async () => notify());
    await flush();

    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0].click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    expect(staleSignal?.aborted).toBe(true);
    await flush();
    // The DELETE failed: the snapshot is restored and the dialog keeps the error.
    expect(dialog()).toBeTruthy();
    expect(host.textContent).toContain("Ship the memory route behind full credentials.");
    expect(document.body.textContent).toContain(t("knowledge-projectmemory.retire_failed", { error: "Synthetic failure" }));

    // The old read resolves late with a list that also has a newer record; it must not overwrite the rollback.
    await act(async () => resolveStale({ records: [MEMORY[0], MEMORY[1], MEMORY[2]] }));
    await flush();
    expect(host.textContent).toContain("Ship the memory route behind full credentials.");
    expect(host.textContent).not.toContain("Owner route merged.");
  });

  it("refreshes when the subscribed project memory change event fires", async () => {
    let current = MEMORY.slice(0, 1);
    const list = vi.fn(async () => ({ records: current }));
    let notify: () => void = () => {};
    await mount({ list, retire: vi.fn(), subscribeChanged: (listener) => { notify = listener; return () => {}; } });
    expect(list).toHaveBeenCalledTimes(1);
    current = MEMORY.slice(0, 2);
    await act(async () => notify());
    await flush();
    expect(list).toHaveBeenCalledTimes(2);
    expect(host.textContent).toContain("Never fetch the personal fork.");
  });

  it("default subscription accepts only this project's kb.changed memory frames", () => {
    const deps = projectMemoryDeps("proj", { token: "t", tokenOwner: "o", headers: {} });
    const listener = vi.fn();
    const off = deps.subscribeChanged!(listener);
    const frame = (message: Record<string, unknown>) =>
      hub.listeners.get("kb.changed")!.forEach((l) => l(message));

    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory" });
    expect(listener).toHaveBeenCalledTimes(1);
    frame({ type: "kb.changed", kind: "projects", id: "other", what: "memory" });
    frame({ type: "kb.changed", kind: "topics", id: "proj", what: "memory" });
    frame({ type: "kb.changed", kind: "project", id: "proj", what: "memory" });
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "facts" });
    expect(listener).toHaveBeenCalledTimes(1);

    // Canonical slug matches even when the route id was an alias.
    const depsAlias = projectMemoryDeps("alias-name", { token: "t", tokenOwner: "o", headers: {} }, {
      canonicalId: () => "proj",
    });
    const aliasListener = vi.fn();
    depsAlias.subscribeChanged!(aliasListener);
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory" });
    expect(aliasListener).toHaveBeenCalledTimes(1);
    off();
  });
});
