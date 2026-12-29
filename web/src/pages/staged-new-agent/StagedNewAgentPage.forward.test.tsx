// @vitest-environment jsdom
// A forward to a new Agent and the computer Auto picks (#41717): the hub is asked for the engine this start runs, no model
// panel opens with nothing to pick, a launcher a computer lacks keeps its own mark, a forward alone is a first message,
// an old draft stays out of it and stays kept, and the forwarded message is shown while there is no computer.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { clearExecutionCatalogCache } from "../../lib/execution";
import { forwardRef } from "../../lib/forward-block";
import type { NewAgentPreset } from "../../lib/new-agent";
import { recentSetupsKey } from "../../lib/recent-setups";
import { modeTitle } from "../../lib/session-actions";
import { resetModelListsForTests } from "../../lib/session-models";
import type { Machine } from "../../lib/types";

const state = vi.hoisted(() => ({ loaded: true, features: [] as string[], machines: [] as Machine[] }));

vi.mock("../../lib/current-assistant", async () => {
  const store = (await import("../../lib/store")) as unknown as { useStore: <T>(select: (s: { machines: unknown[] }) => T) => T };
  return { useScopedMachines: () => store.useStore((s) => s.machines) };
});
vi.mock("../../lib/store", () => ({
  getState: () => state,
  useStore: (selector: (value: typeof state) => unknown) => selector(state),
  hubHas: (features: string[], feature: string, unknown = false) => (features.length ? features.includes(feature) : unknown),
  onUIPlacementMessage: () => () => {},
  onHubEvent: () => () => {},
  onAppSocket: () => () => {},
}));
const launched = vi.hoisted(() => [] as Record<string, unknown>[]);
vi.mock("../../lib/new-agent", async (original) => ({
  ...(await original<typeof import("../../lib/new-agent")>()),
  launchAgent: (input: Record<string, unknown>) => {
    launched.push(input);
    return "local-1";
  },
}));

import { StagedNewAgentPage } from "./StagedNewAgentPage";
import { storeFirstMessageDraft } from "./useFirstMessageDraft";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const DRAFT = "draft:new-agent";
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const MODELS: Record<string, unknown> = {
  agy: { agent: "agy", models: [{ id: "example-pro", name: "Example Pro", default: true }] },
  claude: { agent: "claude", models: [{ id: "opus", name: "Opus", default: true }] },
  codex: { agent: "codex", models: [{ id: "gpt-example", name: "GPT Example", default: true }] },
};
/** The computers from the least busy to the busiest, and what each can start. */
const ORDER = ["tower", "mini", "studio"];
let offers: Record<string, string[]>;
/** Model settings › New agent, and the default each computer's list names when it is another. */
let follows: string;
let ownDefault: Record<string, string>;
let recommended: (string | undefined)[];
/** The least busy computer for a launcher, where it is not the first of ORDER that has it. */
let bestFor: Record<string, string>;
/** Computers the hub rules out whatever they start: no memory left. */
let full: string[];
/** The hub knows engines and channels, and blocks Antigravity with Cursor as the way out. */
let blocksAgy: boolean;
let blockCode: string;
let cursorRuns: boolean;
/** Holds the hub's answers about Auto back until it is called. */
let answer: Promise<void> | undefined;

/** As the hub: the least busy computer that has the launcher; without one, by the background tasks' own (Claude Code). */
function recommend(launcher: string | undefined) {
  recommended.push(launcher);
  const able = (id: string) => !full.includes(id) && (offers[id] ?? []).includes(launcher || "claude");
  return {
    complete: true, machines: [], hub_fallback: false, auto_machine_id: bestFor[launcher ?? ""] ?? ORDER.find(able) ?? "",
    recommendations: ORDER.map((id) => ({ machine_id: id, name: state.machines.find((m) => m.id === id)?.name ?? id, eligible: able(id), summary: able(id) ? "free" : "launcher missing", exclusions: able(id) ? undefined : [
      ...((offers[id] ?? []).includes(launcher || "claude") ? [] : [{ key: "launcher_missing", reason: "launcher missing" }]), ...(full.includes(id) ? [{ key: "memory", reason: "RAM below 4 GiB" }] : [])] })),
  };
}

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 4; i++) {
    await act(async () => { await vi.dynamicImportSettled(); });
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
  }
};
const q = <T extends HTMLElement = HTMLElement>(sel: string) => document.body.querySelector<T>(sel);
const box = () => q<HTMLTextAreaElement>("textarea[data-composer-input]")!;
const send = () => q<HTMLButtonElement>('[data-testid="new-agent-start"]')!;
const computer = () => q('[data-testid="new-agent-machine-trigger"]')?.textContent ?? "";
const engine = () => q('[data-testid="new-agent-model"] [data-pill-engine]')?.dataset.pillEngine;
const panel = () => q("[data-model-panel]");
const problem = () => q('[data-testid="new-agent-problem"]');
const type = (text: string) => act(() => {
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box(), text);
  box().dispatchEvent(new Event("input", { bubbles: true }));
});
const chooseComputer = async (id: string) => {
  act(() => q<HTMLButtonElement>('[data-testid="new-agent-machine-trigger"]')!.click());
  act(() => q<HTMLButtonElement>(`[data-machine-chip="${id}"]`)!.click());
  await flush();
};
const typeFolder = async (path: string) => {
  act(() => q<HTMLButtonElement>('[data-testid="new-agent-folder-trigger"]')!.click());
  const folder = q<HTMLInputElement>('[data-testid="new-agent-folder-popover"] input')!;
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(folder, path);
    folder.dispatchEvent(new Event("input", { bubbles: true }));
  });
};
let opened = 0;
/** Picks a model in the pill's panel by its row's key. */
const pickModel = async (row: string) => {
  act(() => q<HTMLButtonElement>("[data-testid=new-agent-model] [data-model-pill]")!.click());
  await flush();
  act(() => q<HTMLButtonElement>('[data-panel-view="models"] [data-panel-view-toggle]')?.click());
  await flush();
  for (const group of document.body.querySelectorAll<HTMLButtonElement>('[data-panel-launcher][aria-expanded="false"]')) act(() => group.click());
  act(() => [...document.body.querySelectorAll<HTMLElement>("[data-panel-row]")].find((r) => r.dataset.panelRow === row)!.click());
  await flush();
};
/** Opens the page as the app does: a page of its own for every "New agent". */
const open = async (preset: NewAgentPreset | null = null) => {
  opened++;
  await act(async () => root.render(<StagedNewAgentPage key={opened} open preset={preset} presetRev={opened} onClose={() => {}} />));
  await flush();
};
const forward = (text = "Retries live in **RetryPolicy**") => forwardRef(text, { mid: "tower", sid: "s1", item: "i1", role: "agent", author: "Claude", chat: "Network tests" });

beforeEach(() => {
  resetModelListsForTests();
  clearExecutionCatalogCache();
  state.machines = ORDER.map((id) => ({ id, name: id[0].toUpperCase() + id.slice(1), online: true, home: "/home/me" }) as Machine);
  offers = { tower: ["claude"], mini: ["claude", "agy"], studio: ["claude", "agy"] };
  follows = "agy";
  ownDefault = {};
  recommended = [];
  bestFor = {};
  full = [];
  blocksAgy = false;
  blockCode = "runtime_not_ready";
  cursorRuns = true;
  answer = undefined;
  launched.length = 0;
  localStorage.clear();
  localStorage.setItem("new.machine", "tower");
  for (const id of ORDER) localStorage.setItem(`new.cwd.${id}`, "/home/me/app");
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url.includes("/assistant/machine-resources")) return json(recommend(undefined));
    if (url.includes("/assistant/placement/recommend")) {
      await answer;
      return json(recommend(JSON.parse(String(init?.body)).launcher));
    }
    if (url.includes("/model-config/purposes/")) return json({ purpose: { id: "agent.new", effective: { provider: `launcher.${follows}` } }, providers: [] });
    if (url.includes("/execution/catalog")) return json(blocksAgy ? {
      runtimes: [{ runtime: "agy" }, { runtime: "cursor" }], verdicts: [], machines: state.machines.map((m) => ({ machine: m.id, name: m.name, online: true, known: true })),
      channels: ["agy", "cursor"].map((id) => ({ name: `native:${id}`, kind: "native", runtime: id })),
    } : null);
    if (url.includes("/execution/validate")) {
      const spec = JSON.parse(String(init?.body)).spec;
      return json(blocksAgy && !(cursorRuns && spec.runtime === "cursor") && JSON.parse(String(init?.body)).machine === "tower"
        ? { spec: { ...spec, runtime: "agy", channel: "native:agy" }, level: "blocked", recommended: false, reasons: [{ code: blockCode, text: "Tower doesn't have agy." }], alternatives: [{ runtime: "cursor", channel: "native:cursor" }] }
        : { spec, level: "allowed", recommended: true });
    }
    const list = /\/machines\/([^/]+)\/launchers\/([^/?]+)\/models/.exec(url);
    if (list) {
      const name = decodeURIComponent(list[2]);
      return offers[list[1]].includes(name) ? json(MODELS[name.split("@")[0]]) : json({ error: "not installed" }, 502);
    }
    const on = /\/machines\/([^/]+)\/launchers/.exec(url)?.[1];
    if (on) return json({ launchers: offers[on].map((name) => ({ name, agent: name.split("@")[0], prompt_optional: name !== "codex" })), default: { provider: ownDefault[on] ?? follows } });
    if (url.includes("/dirs?")) return json({ path: "/home/me/app", parent: "/", entries: [] });
    return json({});
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("the computer Auto picks", () => {
  it("is one that has the engine this start runs, and its model panel stays closed", async () => {
    await open();
    expect(computer()).toContain("Mini");
    expect(new Set(recommended)).toEqual(new Set(["agy"]));
    expect(panel()).toBeNull();
    expect(send().getAttribute("aria-describedby")).toBeNull(); // nothing asks for an account
  });

  it("is none when no computer has it, and the page says so", async () => {
    offers = { tower: ["claude"], mini: ["claude"], studio: ["claude"] };
    await open();
    expect(computer()).toBe("Tower");
    expect(q('[data-testid="new-agent-machine-recommendation"]')?.textContent).toBe(t("newagent.machine_rec_none_has", { engine: "Antigravity" }));
  });

  it("no longer talks of an engine the start has left", async () => {
    offers = { tower: ["claude"], mini: ["claude"], studio: ["claude"] };
    blocksAgy = true;
    await open();
    await vi.waitFor(async () => { // the combination is asked about once it holds still
      await flush();
      expect(problem()?.textContent).toContain(t("execution.runtime_missing", { machine: "Tower", runtime: "Antigravity" }));
    });
    expect(problem()?.textContent).toContain(t("newagent.found_nowhere_else", { reason: "" }).trim());
    expect(q('[data-testid="new-agent-machine-rec-switch"]')).toBeNull(); // no computer to offer
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-other-ways"]')!.click());
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-way-0"]')!.click());
    await vi.waitFor(async () => {
      await flush();
      expect(problem()).toBeNull();
    });
    expect(document.body.textContent).not.toContain(t("newagent.machine_rec_none_has", { engine: "Antigravity" }));
  });

  it("says once why it can't be sent from a computer without the engine, and one click moves it to one that has it", async () => {
    blocksAgy = true;
    await open({ machineId: "tower" });
    type("Look at the retries");
    await vi.waitFor(async () => { await flush(); expect(problem()).not.toBeNull(); });
    const missing = t("execution.runtime_missing", { machine: "Tower", runtime: "Antigravity" });
    expect(problem()!.textContent).toContain(t("newagent.cannot_send", { reason: missing }));
    expect(send().getAttribute("aria-describedby")).toBe(q('[data-testid="new-agent-start-reason"]')!.id);
    // nowhere else on the page, in no other words
    expect(document.body.textContent!.split("Antigravity").length - 1).toBe(document.body.querySelector('[data-execution-check]')?.textContent?.includes("Antigravity") ? 2 : 1);
    for (const sel of ['[data-verdict="blocked"]', '[data-testid="new-agent-machine-recommendation"]', '[data-testid="new-agent-models-failed"]']) expect(q(sel), sel).toBeNull();
    expect(document.body.textContent).not.toContain(t("newagent.start_blocked_execution"));
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-machine-rec-switch"]')!.click());
    await vi.waitFor(async () => { await flush(); expect(problem()).toBeNull(); });
    expect(computer()).toContain("Mini");
    expect(engine()).toBe("agy"); // the model stays
    expect(box().value).toBe("Look at the retries");
    expect(document.activeElement).toBe(box());
    expect(send().disabled).toBe(false);
  });

  it("asks which account after the offered move when one had been picked by hand", async () => {
    blocksAgy = true;
    offers.mini = ["claude", "agy", "agy@work"];
    await open({ machineId: "mini", launcher: "agy@work" });
    await chooseComputer("tower");
    await vi.waitFor(async () => { await flush(); expect(problem()).not.toBeNull(); });
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-machine-rec-switch"]')!.click());
    await vi.waitFor(async () => { await flush(); expect(q('[data-blocker-code="account_required"]')).not.toBeNull(); });
    expect(computer()).toContain("Mini");
  });

  it("offers no computer for a route picked by hand, which the move would drop", async () => {
    blocksAgy = true;
    cursorRuns = false;
    await open({ machineId: "tower" });
    await vi.waitFor(async () => { await flush(); expect(problem()?.querySelector('[data-testid="new-agent-machine-rec-switch"]')).toBeTruthy(); });
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-other-ways"]')!.click());
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-way-0"]')!.click());
    await new Promise((r) => setTimeout(r, 400)); // the new combination is asked about once it holds still
    await flush();
    expect(problem()).not.toBeNull();
    expect(q('[data-testid="new-agent-machine-rec-switch"]')).toBeNull();
  });

  it("offers no computer for a block that moving can't lift", async () => {
    blocksAgy = true;
    blockCode = "model_not_offered";
    await open({ machineId: "tower" });
    await vi.waitFor(async () => { await flush(); expect(problem()).not.toBeNull(); });
    expect(problem()!.textContent).toContain("Tower doesn't have agy."); // the hub's own words
    expect(q('[data-testid="new-agent-machine-rec-switch"]')).toBeNull();
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-other-ways"]')!.click());
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-way-0"]')!.click());
    await vi.waitFor(async () => { await flush(); expect(problem()).toBeNull(); });
    expect(q('[data-testid="new-agent-machine-rec-switch"]')).toBeNull(); // nor beside a start that can go
  });

  it.each([true, false])("takes a permission mode chosen on the page along, not one this computer only remembers (chosen %s)", async (chosen) => {
    blocksAgy = true;
    localStorage.setItem("new.mode.tower", "bypassPermissions");
    localStorage.setItem("new.mode.mini", "acceptEdits");
    await open({ machineId: "tower" });
    await vi.waitFor(async () => { await flush(); expect(problem()).not.toBeNull(); });
    const chip = () => q<HTMLButtonElement>('[data-testid="new-agent-permission-trigger"]')!;
    expect(chip().textContent).toContain(modeTitle("bypassPermissions"));
    if (chosen) {
      act(() => chip().click());
      act(() => [...document.body.querySelectorAll<HTMLElement>('[role="radio"]')].find((row) => row.textContent?.includes(modeTitle("plan")))!.click());
      expect(chip().textContent).toContain(modeTitle("plan"));
    }
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-machine-rec-switch"]')!.click());
    await vi.waitFor(async () => { await flush(); expect(problem()).toBeNull(); });
    expect(computer()).toContain("Mini");
    expect(chip().textContent).toContain(modeTitle(chosen ? "plan" : "acceptEdits"));
  });

  it("keeps a computer's other reasons beside a missing engine, for a route picked by hand without the engine", async () => {
    blocksAgy = true;
    full = ["tower"];
    await open({ machineId: "tower" });
    await vi.waitFor(async () => { await flush(); expect(problem()).not.toBeNull(); });
    const tower = () => q('[data-machine-chip="tower"]')!;
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-machine-trigger"]')!.click());
    expect(tower().textContent).toContain(`${t("newagent.machine_lacks", { engine: "Antigravity" })} · RAM below 4 GiB`);
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-machine-trigger"]')!.click());
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-other-ways"]')!.click());
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-way-0"]')!.click());
    await vi.waitFor(async () => { await flush(); expect(problem()).toBeNull(); });
    const strip = q('[data-testid="new-agent-machine-recommendation"]');
    expect(strip?.textContent).toBe("RAM below 4 GiB"); // no other computer, no Antigravity
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-machine-trigger"]')!.click());
    expect(tower().textContent).toContain("RAM below 4 GiB");
    expect(tower().textContent).not.toContain("Antigravity");
  });

  it("says of the computer Auto is held on what it says of that computer, not of the engine the start has left", async () => {
    offers = { tower: ["claude"], mini: ["claude"], studio: ["claude"] };
    blocksAgy = true;
    await open(); // Auto, on the first computer, which nobody recommends
    await vi.waitFor(async () => { await flush(); expect(problem()).not.toBeNull(); });
    const trigger = () => q<HTMLButtonElement>('[data-testid="new-agent-machine-trigger"]')!;
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-other-ways"]')!.click());
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-way-0"]')!.click());
    await vi.waitFor(async () => { await flush(); expect(problem()).toBeNull(); });
    act(() => trigger().click());
    const words = [trigger().title, ...[...document.body.querySelectorAll("[data-machine-chip]")].map((chip) => chip.textContent ?? "")].join("|");
    expect(words).toContain("Tower");
    expect(words).not.toMatch(/launcher missing|Antigravity/);
  });

  it("offers no computer beside a start on a route picked by hand that runs here", async () => {
    blocksAgy = true;
    offers.tower = ["claude", "agy"];
    bestFor = { agy: "mini" };
    await open({ machineId: "tower" });
    await vi.waitFor(async () => { await flush(); expect(problem()).not.toBeNull(); });
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-other-ways"]')!.click());
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-way-0"]')!.click());
    await vi.waitFor(async () => { await flush(); expect(problem()).toBeNull(); });
    expect(q('[data-testid="new-agent-machine-recommendation"]')).toBeNull();
  });

  it("says nothing of an engine for a launcher that is an account's or the owner's own", async () => {
    follows = "agy@work"; // the computers may well have Antigravity, under another account
    await open();
    expect(q('[data-testid="new-agent-machine-recommendation"]')?.textContent).toBe(t("newagent.machine_rec_no_match"));
  });

  it("is none while the ones that have it are full, which is not that nobody has it", async () => {
    full = ["mini", "studio"];
    await open();
    expect(q('[data-testid="new-agent-machine-recommendation"]')?.textContent).toBe(t("newagent.machine_rec_no_match"));
  });

  it("does not go back and forth between computers whose own defaults differ", async () => {
    follows = "claude";
    ownDefault = { tower: "agy", mini: "claude" };
    offers.tower = ["claude", "agy"];
    await open();
    expect(computer()).toContain("Tower");
    expect(recommended.every((l) => l === "claude")).toBe(true);
    expect(recommended.length).toBeLessThanOrEqual(2);
  });

  // Studio is the less busy one for Codex: only what was picked on Tower keeps the start there
  const codexAlsoOnStudio = () => {
    follows = "claude";
    offers = { tower: ["claude", "codex"], mini: ["claude"], studio: ["claude", "codex"] };
    bestFor = { codex: "studio" };
  };

  it("stays the one whose model was picked by hand", async () => {
    codexAlsoOnStudio();
    await open();
    expect(computer()).toContain("Tower");
    await pickModel("model:codex\ngpt-example");
    expect(recommended.at(-1)).toBe("codex");
    expect(computer()).toContain("Tower");
    expect(engine()).toBe("codex");
    // back to Auto from a computer picked by hand: the best one for it
    await chooseComputer("tower");
    expect(computer()).toBe("Tower");
    await chooseComputer("auto");
    expect(computer()).toContain("Studio");
    expect(engine()).toBe("codex");
  });

  it("keeps a pick whatever the hub says of its computer since", async () => {
    follows = "claude";
    offers = { tower: ["claude", "agy"], mini: ["claude"], studio: ["claude", "agy"] };
    await open();
    expect(computer()).toContain("Tower");
    full = ["tower"];
    await pickModel("model:agy\nexample-pro");
    expect(recommended.at(-1)).toBe("agy");
    expect(computer()).toContain("Tower");
    expect(engine()).toBe("agy");
    expect(q('[data-blocker-code="account_required"]')).toBeNull();
  });

  it("does not move under a folder chosen before the hub answered", async () => {
    let release!: () => void;
    answer = new Promise((r) => { release = r; });
    await open();
    expect(computer()).toBe("Tower");
    await typeFolder("/home/me/other");
    release();
    await flush();
    expect(recommended).toEqual(["agy"]);
    expect(computer()).toContain("Tower");
    expect(q('[data-testid="new-agent-folder-trigger"]')?.textContent).toContain("other");
  });

  it("does not trade a permission mode chosen before the hub answered for the other computer's", async () => {
    follows = "claude";
    bestFor = { claude: "mini" };
    localStorage.setItem("new.mode.mini", "bypassPermissions");
    let release!: () => void;
    answer = new Promise((r) => { release = r; });
    await open();
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-permission-trigger"]')!.click());
    act(() => [...document.body.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent?.includes(modeTitle("plan")))!.click());
    release();
    await flush();
    expect(computer()).toContain("Tower");
    type("Look around");
    act(() => send().click());
    expect(launched).toMatchObject([{ machineId: "tower", permissionMode: "plan" }]);
  });

  it("is the computer the link names, with the account asked there, though another is the best for the default", async () => {
    follows = "claude";
    offers = { tower: ["claude", "agy"], mini: ["claude"], studio: ["claude", "agy"] };
    await open();
    expect(computer()).toContain("Tower");
    full = ["tower"];
    await pickModel("model:agy\nexample-pro");
    const link = q<HTMLButtonElement>('[data-testid="new-agent-machine-rec-switch"]')!;
    expect(link.textContent).toContain("Studio");
    await act(async () => link.click());
    await flush();
    expect(computer()).toContain("Studio");
    expect(q('[data-blocker-code="account_required"]')).not.toBeNull();
  });

  it("gives no reason from an earlier answer once another engine was picked", async () => {
    const line = () => q('[data-testid="new-agent-machine-recommendation"]');
    await open({ machineId: "tower" });
    expect(line()?.textContent).toContain(t("newagent.machine_lacks", { engine: "Antigravity" }));
    answer = new Promise(() => {});
    await pickModel("model:claude\nopus");
    expect(recommended).toEqual(["agy"]);
    expect(line()).toBeNull();
  });

  it("says so when the computer something was picked on can't run the start, and offers the one that can", async () => {
    let release!: () => void;
    answer = new Promise((r) => { release = r; });
    await open();
    await typeFolder("/home/me/other");
    release();
    await flush();
    expect(computer()).toContain("Tower");
    expect(q('[data-testid="new-agent-machine-recommendation"]')?.textContent).toContain(t("newagent.machine_lacks", { engine: "Antigravity" }));
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-machine-rec-switch"]')!.click());
    await flush();
    expect(computer()).toContain("Mini");
  });

  it("is left for the one a recent setup names, on this computer too", async () => {
    codexAlsoOnStudio();
    localStorage.setItem(recentSetupsKey(), JSON.stringify([{ machine: "tower", cwd: "/home/me/app", launcher: "codex", model: "", agent_type: "codex", mode: "", effort: "", at: "2026-01-01T00:00:00Z" }]));
    await open();
    expect(computer()).toContain("Tower");
    await act(async () => q<HTMLButtonElement>("[data-recent-setup]")!.click());
    await flush();
    expect(recommended.at(-1)).toBe("codex");
    expect(computer()).toBe("Tower");
    expect(engine()).toBe("codex");
  });
});

describe("changing the computer after Antigravity", () => {
  it("opens no panel on a computer without an account, whose engine keeps its mark", async () => {
    await open({ machineId: "mini" });
    expect(engine()).toBe("agy");
    await chooseComputer("tower");
    expect(computer()).toBe("Tower");
    expect(panel()).toBeNull();
    expect(q('[data-blocker-code="account_required"]')).toBeNull();
    expect(engine()).toBe("agy");
  });

  it("still asks which account on a computer that has one", async () => {
    await open({ machineId: "mini" });
    await chooseComputer("studio");
    expect(q('[data-blocker-code="account_required"]')).not.toBeNull();
    expect(panel()).not.toBeNull();
  });

  it("asks too when the link to Auto's computer is what changed it", async () => {
    offers.mini = ["claude"];
    offers.tower = ["claude", "agy"];
    full = ["tower"];
    await open();
    expect(computer()).toContain("Studio");
    expect(q('[data-blocker-code="account_required"]')).toBeNull(); // Auto's own move
    await open({ machineId: "tower" });
    await act(async () => q<HTMLButtonElement>('[data-testid="new-agent-machine-rec-switch"]')!.click());
    await flush();
    expect(computer()).toContain("Studio");
    expect(q('[data-blocker-code="account_required"]')).not.toBeNull();
  });

  it("says its own default is used where that is another engine", async () => {
    ownDefault = { tower: "claude" };
    await open({ machineId: "mini" });
    await chooseComputer("tower");
    expect(engine()).toBe("claude");
    expect(q('[data-testid="new-agent-dropped"]')?.textContent).toBe(t("newagent.carry_dropped", { name: "Antigravity CLI", computer: "Tower" }));
    expect(panel()).toBeNull();
  });
});

describe("a forward", () => {
  it("is a first message of its own for Codex, which asks for one", async () => {
    follows = "codex";
    offers = { tower: ["codex"], mini: ["codex"], studio: ["codex"] };
    await open();
    expect(q('[data-blocker-code="prompt_required"]')).not.toBeNull();
    await open({ forwards: [forward()] });
    expect(send().disabled).toBe(false);
    act(() => send().click());
    expect(String(launched[0]?.text)).toContain("RetryPolicy");
  });

  it("starts with an empty box; the draft from before stays for the next New agent", async () => {
    storeFirstMessageDraft("Old draft");
    await open({ forwards: [forward()] });
    expect(box().value).toBe("");
    type("Start from this");
    act(() => send().click());
    expect(launched).toHaveLength(1);
    expect(String(launched[0].text)).toContain("Start from this");
    expect(String(launched[0].text)).not.toContain("Old draft");
    expect(localStorage.getItem(DRAFT)).toBe("Old draft");
    await open();
    expect(box().value).toBe("Old draft");
  });

  it("left unsent loses neither its words nor the draft", async () => {
    storeFirstMessageDraft("Old draft");
    await open({ forwards: [forward()] });
    type("Start from this");
    await open({ forwards: [forward("Another")] });
    expect(box().value).toBe("");
    await open();
    expect(box().value).toBe("Old draft\n\nStart from this");
  });

  it("keeps the words it comes with, without the draft", async () => {
    storeFirstMessageDraft("Old draft");
    await open({ forwards: [forward()], prompt: "Look into this" });
    expect(box().value.trim()).toBe("Look into this");
  });

  it("left unsent keeps the words it came with once, however often it was opened, and none of them once it is sent", async () => {
    storeFirstMessageDraft("Old draft");
    const handOff = { forwards: [forward()], prompt: "Look into this" };
    await open(handOff);
    await open(handOff);
    expect(localStorage.getItem(DRAFT)?.trim()).toBe("Old draft\n\nLook into this"); // typed in the dialog it comes from, perhaps
    await open(handOff);
    act(() => send().click());
    await open();
    expect(box().value).toBe("Old draft");
  });

  it("reads as text over the box, and stays in view while there is no computer", async () => {
    const quote = () => q("[data-new-agent-forward]")?.textContent;
    await open({ forwards: [forward("> **Two** deadlines\n## Friday\n1. the `table`")] });
    expect(quote()).toContain("Two deadlines\nFriday\n1. the table");
    state.machines = [];
    await open({ forwards: [forward("> **Two** deadlines")] });
    expect(q('[data-testid="new-agent-no-computer"]')).not.toBeNull();
    expect(quote()).toContain("Two deadlines");
  });
});
