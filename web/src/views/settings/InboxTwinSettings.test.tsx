// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setToken } from "../../lib/api";
import { createPrng } from "../../test/mbt-engine";
import { InboxTwinSettings } from "./InboxTwinSettings";
import {
  productionWriteFencePolicy,
  useInboxTwin,
  useWriteFence,
  WriteFencePolicyProvider,
  type WriteFencePolicy,
  type InboxTwinSaveOperation,
} from "./inbox-twin";

vi.mock("../../lib/store", async (original) => ({
  ...await original<typeof import("../../lib/store")>(),
  useStore: (select: (state: { machines: unknown[] }) => unknown) => select({ machines: [
    { manager: "example-manager", id: "desk", name: "Desktop", online: true },
    { manager: "example-manager", id: "travel", name: "Laptop", online: false },
    { manager: "other", id: "other", name: "Other", online: true },
  ] }),
}));

let root: Root;
let host: HTMLDivElement;
let fetcher: ReturnType<typeof vi.fn>;
const toggle = () => host.querySelector<HTMLButtonElement>('[role="switch"]');
const state = (enabled: boolean, writable = true) => Response.json({ enabled, writable });

beforeEach(async () => {
  await initI18n("en");
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  fetcher = vi.fn();
  vi.stubGlobal("fetch", fetcher);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const render = () => act(async () => root.render(<InboxTwinSettings manager="example-manager" />));

it("offers only this assistant's computers and saves or clears a machine without changing other fields", async () => {
  const view = (machine: string) => Response.json({ enabled: true, writable: true, machine });
  fetcher.mockResolvedValueOnce(view("")).mockResolvedValueOnce(view("travel"))
    .mockResolvedValueOnce(Response.json({}, { status: 503 })).mockResolvedValueOnce(view(""));
  await render();
  const picker = host.querySelector<HTMLSelectElement>('select[aria-label="AI twin computer"]')!;
  expect([...picker.options].map((option) => option.text)).toEqual(["Follow assistant default", "Desktop · Online", "Laptop · Offline"]);
  const choose = (value: string) => act(async () => {
    picker.value = value;
    picker.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await choose("travel");
  expect(picker.value).toBe("travel");
  await choose("desk");
  expect(picker.value).toBe("travel");
  await choose("");
  expect(picker.value).toBe("");
  expect(fetcher.mock.calls.slice(1).map(([, init]) => {
    expect(new Headers(init.headers).get("X-Persona-Manager")).toBe("example-manager");
    return JSON.parse(init.body);
  })).toEqual([{ machine: "travel" }, { machine: "desk" }, { machine: "" }]);
});

it("keeps an unavailable computer visible on a read-only hub", async () => {
  fetcher.mockResolvedValueOnce(Response.json({ enabled: false, machine: "missing", writable: false }));
  await render();
  const picker = host.querySelector("select")!;
  expect(picker.value).toBe("missing");
  expect(picker.disabled).toBe(true);
});

it("shows the Hub's state and responds immediately while the scoped write is pending", async () => {
  let finish!: (response: Response) => void;
  const pending = new Promise<Response>((resolve) => { finish = resolve; });
  fetcher.mockResolvedValueOnce(state(false)).mockReturnValueOnce(pending).mockResolvedValueOnce(state(false));
  await render();
  expect(toggle()?.getAttribute("aria-checked")).toBe("false");
  expect(host.querySelector('select[aria-label="AI twin computer"]')).toBeNull();
  expect(host.textContent).toContain("returns unfinished draft work to Needs you");

  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("true");
  expect(toggle()?.disabled).toBe(true);
  await act(async () => finish(state(true)));
  expect(toggle()?.disabled).toBe(false);
  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("false");

  const requests = fetcher.mock.calls.map(([url, init]) => ({
    url, manager: new Headers(init.headers).get("X-Persona-Manager"), patch: init.body && JSON.parse(init.body),
  }));
  expect(requests.map((r) => [r.url, r.manager])).toEqual(Array(3).fill(["/api/v1/settings/inbox-twin", "example-manager"]));
  expect(requests.slice(1).map((r) => r.patch)).toEqual([{ enabled: true }, { enabled: false }]);
});

it("keeps the switch editable and restores its last value after a failed save", async () => {
  fetcher.mockResolvedValueOnce(state(false)).mockResolvedValueOnce(Response.json({ error: "unavailable" }, { status: 503 }))
    .mockResolvedValueOnce(state(true));
  await render();
  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("false");
  expect(toggle()?.disabled).toBe(false);
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("Couldn’t save");
  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("true");
  expect(host.querySelector('[role="alert"]')).toBeNull();
});

it("shows a known read-only state and sends no write", async () => {
  fetcher.mockResolvedValueOnce(state(true, false));
  await render();
  expect(toggle()?.getAttribute("aria-checked")).toBe("true");
  expect(toggle()?.disabled).toBe(true);
  expect(host.textContent).toContain("can only show the current setting");
  await act(async () => toggle()!.click());
  expect(fetcher).toHaveBeenCalledTimes(1);
});

it("explains an older Hub without treating the unknown state as off", async () => {
  fetcher.mockResolvedValueOnce(Response.json({ error: "not found" }, { status: 404 }));
  await render();
  expect(toggle()).toBeNull();
  const row = host.querySelector<HTMLElement>('[data-settings-row="inbox-twin"]')!;
  expect(row.textContent).toContain("Update your Persona server to see and change this setting.");
  // The old-hub sentence is a wrapping hint, not a right-side value that crushes the text column on a phone.
  const hint = row.querySelector("[data-row-hint]");
  expect(hint?.textContent).toContain("Update your Persona server");
  // The right-side value slot stays empty: a long old-hub sentence must not be crammed beside the label.
  expect(row.children[1]?.textContent ?? "").toBe("");
  expect(row.children[1]?.querySelector("span,button")).toBeNull();
});

it("keeps the last known value if an older Hub only supports reading", async () => {
  fetcher.mockResolvedValueOnce(state(false)).mockResolvedValueOnce(Response.json({ error: "not found" }, { status: 405 }));
  await render();
  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("false");
  expect(toggle()?.disabled).toBe(true);
  expect(host.textContent).toContain("can only show the current setting");
});

const fullState = (enabled: boolean, auto_start_agent: boolean, auto_start_delay_minutes: number, writable = true) =>
  Response.json({ enabled, auto_start_agent, auto_start_delay_minutes, writable });

it("renders auto-start switch and wait time controls, supports 0 min immediate and custom 0-60 min values", async () => {
  fetcher
    .mockResolvedValueOnce(fullState(false, false, 5))
    .mockResolvedValueOnce(fullState(true, false, 5))
    .mockResolvedValueOnce(fullState(true, true, 5))
    .mockResolvedValueOnce(fullState(true, true, 0))
    .mockResolvedValueOnce(fullState(true, true, 12));
  await render();

  const switches = () => [...host.querySelectorAll<HTMLButtonElement>('[role="switch"]')];
  expect(switches()).toHaveLength(2);
  // Auto-start switch stays disabled while AI twin is off.
  expect(switches()[1].disabled).toBe(true);
  expect(host.querySelector("[data-auto-start-delay-select]")).toBeNull();

  // Turn on AI twin.
  await act(async () => switches()[0].click());
  expect(switches()[1].disabled).toBe(false);

  // Turn on Auto-start Agent -> reveals wait-time selector defaulted to 5 min.
  await act(async () => switches()[1].click());
  const select = () => host.querySelector<HTMLSelectElement>("[data-auto-start-delay-select]")!;
  expect(select().value).toBe("5");

  // Select 0 min (immediate).
  await act(async () => {
    select().value = "0";
    select().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(select().value).toBe("0");

  // Switch to custom and validate range before committing 12 min.
  await act(async () => {
    select().value = "custom";
    select().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const input = () => host.querySelector<HTMLInputElement>("[data-auto-start-delay-input]")!;
  const setInput = (value: string) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input(), value);
    input().dispatchEvent(new Event("input", { bubbles: true }));
  };
  await act(async () => {
    setInput("61");
  });
  await act(async () => {
    input().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  });
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 60");
  expect(fetcher).toHaveBeenCalledTimes(4);

  await act(async () => {
    setInput("12");
  });
  await act(async () => {
    input().dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
  });
  expect(host.querySelector('[role="alert"]')).toBeNull();

  const patches = fetcher.mock.calls.slice(1).map(([, init]) => JSON.parse(init.body));
  expect(patches).toEqual([
    { enabled: true },
    { auto_start_agent: true },
    { auto_start_delay_minutes: 0 },
    { auto_start_delay_minutes: 12 },
  ]);
});

const extendedState = (over: Record<string, unknown> = {}) =>
  Response.json({
    enabled: true,
    auto_start_agent: true,
    auto_start_delay_minutes: 5,
    auto_start_off_hours_only: false,
    auto_start_off_hours_delay_minutes: null,
    concurrency: 1,
    group_debounce_seconds: 0,
    writable: true,
    ...over,
  });

it("folds advanced timing & parallel options by default, summarizes non-default values, and persists changes", async () => {
  fetcher
    .mockResolvedValueOnce(extendedState())
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, auto_start_off_hours_delay_minutes: 1 }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, auto_start_off_hours_delay_minutes: null }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, concurrency: 3 }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, concurrency: 3, group_debounce_seconds: 30 }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, concurrency: 3, group_debounce_seconds: 45 }));
  await render();

  const switches = () => [...host.querySelectorAll<HTMLButtonElement>('[role="switch"]')];
  expect(switches()).toHaveLength(3); // AI twin, Auto-start Agent, Off-hours only

  const advancedToggle = () => host.querySelector<HTMLButtonElement>('[data-inbox-twin-advanced] button[aria-expanded]')!;
  const advancedSummary = () => host.querySelector<HTMLElement>("[data-inbox-twin-advanced-summary]")!;

  // Advanced timing & parallel options start folded with default summary.
  expect(advancedToggle().getAttribute("aria-expanded")).toBe("false");
  expect(advancedSummary().textContent).toBe("Using defaults");
  expect(advancedToggle().textContent).not.toContain("Customized");
  expect(host.querySelector("[data-off-hours-delay-select]")).toBeNull();
  expect(host.querySelector("[data-concurrency-select]")).toBeNull();
  expect(host.querySelector("[data-group-debounce-select]")).toBeNull();

  // Toggle off-hours only ON from the primary section.
  await act(async () => switches()[2].click());

  // Expand the progressive disclosure section to configure off-hours wait, parallel tasks, and rapid group wait.
  await act(async () => advancedToggle().click());
  expect(advancedToggle().getAttribute("aria-expanded")).toBe("true");
  expect(host.textContent).toContain("Parallel tasks");
  expect(host.textContent).toContain("Wait for rapid group messages");

  // Set off-hours wait time to 1 min, then back to same as normal (null).
  const offSelect = () => host.querySelector<HTMLSelectElement>("[data-off-hours-delay-select]")!;
  expect(offSelect().value).toBe("same");
  await act(async () => {
    offSelect().value = "1";
    offSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedToggle().textContent).toContain("Customized");
  expect(advancedSummary().textContent).toContain("Off-hours wait: 1 min");

  await act(async () => {
    offSelect().value = "same";
    offSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("Using defaults");

  // Set parallel tasks to 3.
  const concSelect = () => host.querySelector<HTMLSelectElement>("[data-concurrency-select]")!;
  expect(concSelect().value).toBe("1");
  await act(async () => {
    concSelect().value = "3";
    concSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toContain("3 at once");

  // Set rapid group message wait to recommended 30 s, then custom with invalid 121 and valid 45 s.
  const debSelect = () => host.querySelector<HTMLSelectElement>("[data-group-debounce-select]")!;
  expect(debSelect().value).toBe("0");
  await act(async () => {
    debSelect().value = "30";
    debSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("3 at once · Group wait: 30 s");

  await act(async () => {
    debSelect().value = "custom";
    debSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const debInput = () => host.querySelector<HTMLInputElement>("[data-group-debounce-input]")!;
  const setDebInput = (value: string) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(debInput(), value);
    debInput().dispatchEvent(new Event("input", { bubbles: true }));
  };
  await act(async () => setDebInput("121"));
  await act(async () => debInput().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 120");
  expect(fetcher).toHaveBeenCalledTimes(6);

  await act(async () => setDebInput("45"));
  await act(async () => debInput().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
  expect(host.querySelector('[role="alert"]')).toBeNull();
  expect(advancedSummary().textContent).toBe("3 at once · Group wait: 45 s");

  // Folding keeps the live summary visible on the collapsed header.
  await act(async () => advancedToggle().click());
  expect(advancedToggle().getAttribute("aria-expanded")).toBe("false");
  expect(advancedToggle().textContent).toContain("Customized");
  expect(advancedSummary().textContent).toBe("3 at once · Group wait: 45 s");

  const patches = fetcher.mock.calls.slice(1).map(([, init]) => JSON.parse(init.body));
  expect(patches).toEqual([
    { auto_start_off_hours_only: true },
    { auto_start_off_hours_delay_minutes: 1 },
    { auto_start_off_hours_delay_minutes: null },
    { concurrency: 3 },
    { group_debounce_seconds: 30 },
    { group_debounce_seconds: 45 },
  ]);
});

it("highlights non-default advanced values on the collapsed disclosure header on initial load", async () => {
  fetcher.mockResolvedValueOnce(
    extendedState({
      auto_start_off_hours_only: true,
      auto_start_off_hours_delay_minutes: 0,
      concurrency: 2,
      group_debounce_seconds: 30,
    }),
  );
  await render();

  const toggleBtn = host.querySelector<HTMLButtonElement>('[data-inbox-twin-advanced] button[aria-expanded]')!;
  const summary = host.querySelector<HTMLElement>("[data-inbox-twin-advanced-summary]")!;
  expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");
  expect(toggleBtn.textContent).toContain("Customized");
  expect(summary.textContent).toBe("Off-hours wait: immediate · 2 at once · Group wait: 30 s");
});

const fullSecondsState = (over: Record<string, unknown> = {}) =>
  Response.json({
    enabled: true,
    auto_start_agent: true,
    auto_start_delay_minutes: 5,
    auto_start_delay_seconds: 300,
    auto_start_off_hours_only: false,
    auto_start_off_hours_delay_minutes: null,
    concurrency: 1,
    group_debounce_seconds: 0,
    dm_debounce_seconds: 0,
    active_chat_cooldown_seconds: 180,
    writable: true,
    ...over,
  });

it("supports second-level auto-start delay (30 s preset and custom 0-3600 s), DM debounce, and active chat cooldown", async () => {
  fetcher
    .mockResolvedValueOnce(fullSecondsState())
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 30 }))
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 45 }))
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 45, dm_debounce_seconds: 15 }))
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 45, dm_debounce_seconds: 15, active_chat_cooldown_seconds: 0 }))
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 45, dm_debounce_seconds: 15, active_chat_cooldown_seconds: 240 }));
  await render();

  const advancedToggle = () => host.querySelector<HTMLButtonElement>('[data-inbox-twin-advanced] button[aria-expanded]')!;
  const advancedSummary = () => host.querySelector<HTMLElement>("[data-inbox-twin-advanced-summary]")!;

  // Default 180s active chat cooldown counts as default, not Customized.
  expect(advancedSummary().textContent).toBe("Using defaults");
  expect(advancedToggle().textContent).not.toContain("Customized");

  // Select 30 s preset on second-level auto-start delay selector.
  const delaySelect = () => host.querySelector<HTMLSelectElement>("[data-auto-start-delay-select]")!;
  expect(delaySelect().value).toBe("300");
  await act(async () => {
    delaySelect().value = "30";
    delaySelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(delaySelect().value).toBe("30");

  // Custom second-level input rejects > 3600 and commits 45 s.
  await act(async () => {
    delaySelect().value = "custom";
    delaySelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const delayInput = () => host.querySelector<HTMLInputElement>("[data-auto-start-delay-input]")!;
  const setVal = (el: HTMLInputElement, value: string) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  };
  await act(async () => setVal(delayInput(), "3601"));
  await act(async () => delayInput().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 3600");

  await act(async () => setVal(delayInput(), "45"));
  await act(async () => delayInput().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
  expect(host.querySelector('[role="alert"]')).toBeNull();

  // Expand Advanced to configure DM debounce (15 s) and active chat cooldown (0 s, then custom 240 s).
  await act(async () => advancedToggle().click());
  const dmSelect = () => host.querySelector<HTMLSelectElement>("[data-dm-debounce-select]")!;
  expect(dmSelect().value).toBe("0");
  await act(async () => {
    dmSelect().value = "15";
    dmSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("DM wait: 15 s");

  const cooldownSelect = () => host.querySelector<HTMLSelectElement>("[data-active-chat-cooldown-select]")!;
  expect(cooldownSelect().value).toBe("180");
  await act(async () => {
    cooldownSelect().value = "0";
    cooldownSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("DM wait: 15 s · Active cooldown: off");

  await act(async () => {
    cooldownSelect().value = "custom";
    cooldownSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const cooldownInput = () => host.querySelector<HTMLInputElement>("[data-active-chat-cooldown-input]")!;
  await act(async () => setVal(cooldownInput(), "1801"));
  await act(async () => cooldownInput().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 1800");

  await act(async () => setVal(cooldownInput(), "240"));
  await act(async () => cooldownInput().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
  expect(host.querySelector('[role="alert"]')).toBeNull();
  expect(advancedSummary().textContent).toBe("DM wait: 15 s · Active cooldown: 4 min");

  const patches = fetcher.mock.calls.slice(1).map(([, init]) => JSON.parse(init.body));
  expect(patches).toEqual([
    { auto_start_delay_seconds: 30 },
    { auto_start_delay_seconds: 45 },
    { dm_debounce_seconds: 15 },
    { active_chat_cooldown_seconds: 0 },
    { active_chat_cooldown_seconds: 240 },
  ]);
});

it("configures same-chat context reuse window (presets, custom validation, and default summary)", async () => {
  fetcher
    .mockResolvedValueOnce(fullSecondsState({ session_reuse_window_minutes: 20 }))
    .mockResolvedValueOnce(fullSecondsState({ session_reuse_window_minutes: 0 }))
    .mockResolvedValueOnce(fullSecondsState({ session_reuse_window_minutes: 25 }));
  await render();

  const advancedToggle = () => host.querySelector<HTMLButtonElement>('[data-inbox-twin-advanced] button[aria-expanded]')!;
  const advancedSummary = () => host.querySelector<HTMLElement>("[data-inbox-twin-advanced-summary]")!;

  // Default 20 min counts as default, not Customized.
  expect(advancedSummary().textContent).toBe("Using defaults");
  expect(advancedToggle().textContent).not.toContain("Customized");

  await act(async () => advancedToggle().click());
  const reuseSelect = () => host.querySelector<HTMLSelectElement>("[data-session-reuse-select]")!;
  expect(reuseSelect().value).toBe("20");

  await act(async () => {
    reuseSelect().value = "0";
    reuseSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("Same-chat reuse: off");

  await act(async () => {
    reuseSelect().value = "custom";
    reuseSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const reuseInput = () => host.querySelector<HTMLInputElement>("[data-session-reuse-input]")!;
  const setVal = (el: HTMLInputElement, value: string) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  };
  await act(async () => setVal(reuseInput(), "61"));
  await act(async () => reuseInput().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 60");

  await act(async () => setVal(reuseInput(), "25"));
  await act(async () => reuseInput().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
  expect(host.querySelector('[role="alert"]')).toBeNull();
  expect(advancedSummary().textContent).toBe("Same-chat reuse: 25 min");

  const patches = fetcher.mock.calls.slice(1).map(([, init]) => JSON.parse(init.body));
  expect(patches).toEqual([
    { session_reuse_window_minutes: 0 },
    { session_reuse_window_minutes: 25 },
  ]);
});


const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

describe("inbox twin write fencing regressions", () => {
  afterEach(() => { setToken(""); });

  it("rejects a same-tick double toggle with one PUT", async () => {
    let finishPut!: (response: Response) => void;
    fetcher.mockImplementation((_input, init) => {
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "PUT") return new Promise<Response>((resolve) => { finishPut = resolve; });
      return Promise.resolve(state(false));
    });
    await render();
    await act(async () => {
      toggle()!.click();
      toggle()!.click();
    });
    await flush();
    const puts = fetcher.mock.calls.filter(([, init]) => (init?.method ?? "GET").toUpperCase() === "PUT");
    expect(puts).toHaveLength(1);
    await act(async () => finishPut(state(true)));
    await flush();
    expect(toggle()!.getAttribute("aria-checked")).toBe("true");
    expect(toggle()!.disabled).toBe(false);
  });

  it("ignores an old manager's late PUT reply after switching assistants away and back", async () => {
    let finishOldPut!: (response: Response) => void;
    fetcher.mockImplementation((_input, init) => {
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "PUT") {
        return new Promise<Response>((resolve) => { finishOldPut = resolve; });
      }
      return Promise.resolve(state(false));
    });
    await render();
    await act(async () => toggle()!.click());
    await flush(2);
    await act(async () => root.render(<InboxTwinSettings manager="other" />));
    await flush(2);
    await act(async () => root.render(<InboxTwinSettings manager="example-manager" />));
    await flush(2);
    expect(toggle()!.getAttribute("aria-checked")).toBe("false");
    await act(async () => finishOldPut(state(true)));
    await flush();
    expect(toggle()!.getAttribute("aria-checked")).toBe("false");
  });

  it("does not show a stale save error after the credential owner changes", async () => {
    let rejectPut!: (error: unknown) => void;
    fetcher.mockImplementation((_input, init) => {
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "PUT") return new Promise<Response>((_resolve, reject) => { rejectPut = reject; });
      return Promise.resolve(state(false));
    });
    await render();
    await act(async () => toggle()!.click());
    await flush(2);
    await act(async () => { setToken("another-owner-token"); });
    await flush(2);
    await act(async () => { rejectPut(new Error("late failure")); });
    await flush();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(host.textContent).not.toContain("Couldn\u2019t save");
  });

  it("single-flights hook saves and ignores a reply from before retry", async () => {
    let putResolve!: (response: Response) => void;
    let putCount = 0;
    fetcher.mockImplementation((_input, init) => {
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "PUT") {
        putCount += 1;
        return new Promise<Response>((resolve) => { putResolve = resolve; });
      }
      return Promise.resolve(state(false));
    });
    let hook: ReturnType<typeof useInboxTwin> | undefined;
    function Harness() {
      hook = useInboxTwin("example-manager");
      return <span data-state={hook.state?.kind ?? "loading"} />;
    }
    await act(async () => root.render(<Harness />));
    await flush();
    expect(hook?.state?.kind).toBe("ready");
    await act(async () => {
      void hook!.save({ enabled: true });
      void hook!.save({ enabled: true });
    });
    await flush();
    expect(putCount).toBe(1);
    await act(async () => { hook!.retry(); });
    await flush();
    await act(async () => { putResolve(state(true)); });
    await flush();
    expect(hook?.state?.kind).toBe("ready");
    if (hook?.state?.kind === "ready") expect(hook.state.enabled).toBe(false);
  });

  it("keeps a newer read-only authority when an earlier save returns a stale full view", async () => {
    let finishPut!: (response: Response) => void;
    fetcher.mockImplementation((_input, init) => {
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "PUT") return new Promise<Response>((resolve) => { finishPut = resolve; });
      return Promise.resolve(state(false));
    });
    let hook: ReturnType<typeof useInboxTwin> | undefined;
    function Harness() {
      hook = useInboxTwin("example-manager");
      return <span data-state={hook.state?.kind ?? "loading"} />;
    }
    await act(async () => root.render(<Harness />));
    await flush();
    expect(hook?.state?.kind).toBe("ready");
    await act(async () => { void hook!.save({ enabled: true }); });
    await flush(2);
    await act(async () => { hook!.readOnly(); });
    await flush();
    await act(async () => { finishPut(state(true)); });
    await flush();
    expect(hook?.state?.kind).toBe("ready");
    if (hook?.state?.kind === "ready") {
      expect(hook.state.enabled).toBe(false);
      expect(hook.state.writable).toBe(false);
    }
  });

  it("rejects stale full responses for fields owned by a pending write", async () => {
    let fence!: ReturnType<typeof useWriteFence>;
    function Harness() {
      fence = useWriteFence("example-manager");
      return <span />;
    }
    await act(async () => root.render(<Harness />));
    await flush();
    const snapshot = fence.snapshotAuthorities();
    let ticket!: NonNullable<ReturnType<typeof fence.begin>>;
    await act(async () => {
      ticket = fence.begin("save", ["enabled"])!;
    });
    expect(fence.filterAuthoritativeFields(snapshot, ["enabled"], ticket)).toEqual(["enabled"]);
    expect(fence.filterAuthoritativeFields(snapshot, ["enabled"])).toEqual([]);
    await act(async () => { fence.confirmFields(["enabled"]); });
    expect(fence.filterAuthoritativeFields(snapshot, ["enabled"], ticket)).toEqual([]);
  });
});


type InboxTwinProbeValue = ReturnType<typeof useInboxTwin>;

function InboxTwinProbe({ manager, onProbe }: { manager: string; onProbe: (probe: InboxTwinProbeValue) => void }) {
  const probe = useInboxTwin(manager);
  onProbe(probe);
  return <span data-manager={manager} />;
}

function mutantPolicies(): Record<string, WriteFencePolicy> {
  return {
    "no-lock": {
      ...productionWriteFencePolicy,
      tryAcquire: (_lock, ticket) => ticket,
    },
    "no-mounted": {
      ...productionWriteFencePolicy,
      accepts: (ticket, stamp) => ticket.owner === stamp.owner
        && ticket.manager === stamp.manager
        && ticket.seq === stamp.seq,
    },
    "no-owner": {
      ...productionWriteFencePolicy,
      accepts: (ticket, stamp) => stamp.mounted
        && ticket.manager === stamp.manager
        && ticket.seq === stamp.seq,
    },
    "no-manager": {
      ...productionWriteFencePolicy,
      accepts: (ticket, stamp) => stamp.mounted
        && ticket.owner === stamp.owner
        && ticket.seq === stamp.seq,
    },
    "no-seq": {
      ...productionWriteFencePolicy,
      accepts: (ticket, stamp) => stamp.mounted
        && ticket.owner === stamp.owner
        && ticket.manager === stamp.manager,
    },
    "no-rollback-guard": {
      ...productionWriteFencePolicy,
      shouldRollback: () => true,
    },
    "value-only-rollback": {
      ...productionWriteFencePolicy,
      shouldRollback: (current, optimistic) => Object.is(current, optimistic),
    },
    "ignore-authority-revision": {
      ...productionWriteFencePolicy,
      shouldRollback: (current, optimistic, check) => Boolean(check?.claim)
        && check!.state.ownerToken === check!.claim!.token
        && Object.is(current, optimistic),
    },
    "ignore-owner-token": {
      ...productionWriteFencePolicy,
      shouldRollback: (current, optimistic, check) => Boolean(check?.claim)
        && check!.state.revision === check!.claim!.revision
        && Object.is(current, optimistic),
    },
    "ignore-claim": {
      ...productionWriteFencePolicy,
      shouldRollback: (current, optimistic, check) => check !== null && Object.is(current, optimistic),
    },
  };
}

type PendingPut = {
  manager: string;
  resolve: (response: Response) => void;
  reject: (error: unknown) => void;
  operation?: InboxTwinSaveOperation;
  outcome?: Promise<"resolved" | "rejected">;
  oracle?: {
    token: number;
    gen: number;
    mountId: number;
    owner: string;
    manager: string;
  };
};

async function runInboxTwinModel(policy: WriteFencePolicy, seed: number, steps: number) {
  const rng = createPrng(seed);
  const violations: string[] = [];
  const stats = {
    saves: 0,
    duplicateBlocked: 0,
    liveSuccess: 0,
    liveError: 0,
    staleSuccessIgnored: 0,
    staleErrorIgnored: 0,
    managerSwitches: 0,
    ownerSwitches: 0,
    retries: 0,
    unmounts: 0,
    mounts: 0,
    gateRejects: 0,
    rollbackChecks: 0,
  };
  const fail = (message: string) => {
    if (violations.length < 6) violations.push(`seed ${seed}: ${message}`);
  };
  const managers = ["alpha", "beta"];
  const server: Record<string, boolean> = { alpha: false, beta: false };
  const pendingPuts: PendingPut[] = [];
  setToken("token-a");
  const world = {
    mounted: false,
    manager: managers[0]!,
    owner: credentialOwner(),
    token: "token-a",
    gen: 0,
    mountId: 0,
    lockHeld: false,
    lockToken: 0,
    nextToken: 0,
    hookValue: undefined as boolean | undefined,
  };
  let probe: InboxTwinProbeValue | undefined;
  let localHost: HTMLDivElement | undefined;
  let localRoot: Root | undefined;

  const fetchStub = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input).split("?")[0];
    const method = (init?.method ?? "GET").toUpperCase();
    const manager = new Headers(init?.headers).get("X-Persona-Manager") ?? managers[0]!;
    if (method === "PUT" && path.endsWith("/settings/inbox-twin")) {
      return new Promise<Response>((resolve, reject) => {
        pendingPuts.push({ manager, resolve, reject });
      });
    }
    return state(server[manager] ?? false);
  });
  vi.stubGlobal("fetch", fetchStub);

  const mount = async () => {
    localHost = document.createElement("div");
    document.body.append(localHost);
    localRoot = createRoot(localHost);
    world.mounted = true;
    world.mountId += 1;
    world.gen += 1;
    world.lockHeld = false;
    world.lockToken = 0;
    await act(async () => {
      localRoot!.render(
        <WriteFencePolicyProvider policy={policy}>
          <InboxTwinProbe manager={world.manager} onProbe={(next) => { probe = next; }} />
        </WriteFencePolicyProvider>,
      );
    });
    await flush(4);
    world.hookValue = server[world.manager] ?? false;
    stats.mounts += 1;
  };

  const unmount = async () => {
    if (!localRoot) return;
    await act(async () => { localRoot!.unmount(); });
    localHost?.remove();
    localHost = undefined;
    localRoot = undefined;
    world.mounted = false;
    world.gen += 1;
    world.lockHeld = false;
    world.lockToken = 0;
    world.mountId += 1;
    stats.unmounts += 1;
  };

  const checkVisible = () => {
    if (!world.mounted || !probe) return;
    const visible = probe.state;
    if (!visible || visible.kind !== "ready") {
      fail(`visible state should be ready, got ${visible?.kind ?? "undefined"}`);
      return;
    }
    if (world.hookValue !== undefined && visible.enabled !== world.hookValue) {
      fail(`visible enabled ${visible.enabled} != oracle ${world.hookValue}`);
    }
  };

  const beginOracleOperation = (operation: InboxTwinSaveOperation | null, label: string) => {
    const expectedAccepted = world.mounted && !world.lockHeld;
    if ((operation !== null) !== expectedAccepted) {
      fail(`${label}: accepted=${operation !== null}, oracle expected ${expectedAccepted}`);
      return false;
    }
    if (!operation) return false;
    world.nextToken += 1;
    world.gen += 1;
    world.lockHeld = true;
    world.lockToken = world.nextToken;
    const oracle = {
      token: world.nextToken,
      gen: world.gen,
      mountId: world.mountId,
      owner: world.owner,
      manager: world.manager,
    };
    const outcome = operation.done.then(() => "resolved" as const, () => "rejected" as const);
    return { operation, outcome, oracle };
  };

  await mount();

  const actionNames = ["save", "double-save", "resolve", "reject", "switch-manager", "switch-owner", "retry", "unmount", "mount"] as const;
  for (let step = 0; step < steps && violations.length === 0; step++) {
    const action = rng.pick(actionNames);
    if (action === "save" || action === "double-save") {
      if (!world.mounted || !probe) continue;
      const before = pendingPuts.length;
      const patch = { enabled: rng.bool() };
      if (action === "save") {
        const operation = probe.save(patch);
        const started = beginOracleOperation(operation, "save");
        stats.saves += 1;
        if (!started) stats.duplicateBlocked += 1;
        await flush(4);
        const expectedPuts = before + (started ? 1 : 0);
        if (pendingPuts.length !== expectedPuts) {
          fail(`save should send ${started ? "one" : "no"} PUT, got ${pendingPuts.length - before}`);
          break;
        }
        if (started) {
          const put = pendingPuts[pendingPuts.length - 1]!;
          put.operation = operation!;
          put.outcome = started.outcome;
          put.oracle = started.oracle;
        }
      } else {
        const first = probe.save(patch);
        const second = probe.save({ enabled: !patch.enabled });
        const started = beginOracleOperation(first, "double-save first");
        if (second !== null) fail("double-save second call must be rejected synchronously");
        if (world.mounted && !world.lockHeld) fail("double-save oracle expected first lock");
        if (second === null) stats.duplicateBlocked += 1;
        stats.saves += 1;
        await flush(4);
        const expectedPuts = before + (started ? 1 : 0);
        if (pendingPuts.length !== expectedPuts) {
          fail(`double-save should send ${started ? "one" : "no"} PUT, got ${pendingPuts.length - before}`);
          break;
        }
        if (started) {
          const put = pendingPuts[pendingPuts.length - 1]!;
          put.operation = first!;
          put.outcome = started.outcome;
          put.oracle = started.oracle;
        }
      }
    } else if (action === "resolve" || action === "reject") {
      if (pendingPuts.length === 0) continue;
      const index = rng.int(pendingPuts.length);
      const put = pendingPuts.splice(index, 1)[0]!;
      const oracle = put.oracle;
      if (!oracle) { fail("pending PUT without oracle"); break; }
      const live = world.mounted
        && oracle.mountId === world.mountId
        && oracle.owner === world.owner
        && oracle.manager === world.manager
        && oracle.gen === world.gen;
      if (action === "resolve") {
        const value = rng.bool();
        server[put.manager] = value;
        await act(async () => { put.resolve(state(value)); });
        await flush(4);
        if (put.operation!.accepted !== live) {
          fail(`resolve accepted=${put.operation!.accepted}, oracle expected ${live}`);
          break;
        }
        const outcome = await put.outcome!;
        if (outcome !== "resolved") fail(`resolve outcome=${outcome}, expected resolved`);
        if (live) {
          world.hookValue = value;
          stats.liveSuccess += 1;
        } else {
          stats.staleSuccessIgnored += 1;
        }
      } else {
        await act(async () => { put.reject(new Error("network failure")); });
        await flush(4);
        if (put.operation!.accepted !== live) {
          fail(`reject accepted=${put.operation!.accepted}, oracle expected ${live}`);
          break;
        }
        const outcome = await put.outcome!;
        if (outcome !== (live ? "rejected" : "resolved")) {
          fail(`reject outcome=${outcome}, oracle expected ${live ? "rejected" : "resolved"}`);
        }
        if (live) stats.liveError += 1;
        else stats.staleErrorIgnored += 1;
      }
      if (world.lockToken === oracle.token) {
        world.lockHeld = false;
        world.gen += 1;
      }
    } else if (action === "switch-manager") {
      if (!world.mounted || !localRoot) continue;
      const next = managers.find((name) => name !== world.manager) ?? managers[0]!;
      world.manager = next;
      world.gen += 1;
      world.lockHeld = false;
      world.lockToken = 0;
      await act(async () => {
        localRoot!.render(
          <WriteFencePolicyProvider policy={policy}>
            <InboxTwinProbe manager={next} onProbe={(p) => { probe = p; }} />
          </WriteFencePolicyProvider>,
        );
      });
      await flush(4);
      world.hookValue = server[next] ?? false;
      stats.managerSwitches += 1;
    } else if (action === "switch-owner") {
      if (!world.mounted) continue;
      const nextToken = world.token === "token-a" ? "token-b" : "token-a";
      await act(async () => { setToken(nextToken); });
      world.token = nextToken;
      const nextOwner = credentialOwner();
      if (nextOwner !== world.owner) {
        world.owner = nextOwner;
        world.gen += 1;
        world.lockHeld = false;
        world.lockToken = 0;
      }
      await flush(4);
      world.hookValue = server[world.manager] ?? false;
      stats.ownerSwitches += 1;
    } else if (action === "retry") {
      if (!world.mounted || !probe) continue;
      await act(async () => { probe!.retry(); });
      world.gen += 1;
      world.lockHeld = false;
      world.lockToken = 0;
      await flush(4);
      world.hookValue = server[world.manager] ?? false;
      stats.retries += 1;
    } else if (action === "unmount") {
      if (!world.mounted) continue;
      await unmount();
    } else if (action === "mount") {
      if (world.mounted) continue;
      await mount();
    }
    checkVisible();
  }

  // Randomized policy gate oracle: only a fully matching live stamp may be accepted.
  for (let i = 0; i < 24; i++) {
    const baseTicket = { owner: "owner-a", manager: "manager-a", seq: 7 };
    const baseStamp = { mounted: true, ...baseTicket };
    const kind = rng.pick(["match", "mounted", "owner", "manager", "seq"] as const);
    const ticket = { ...baseTicket };
    const stamp = { ...baseStamp };
    if (kind === "mounted") stamp.mounted = false;
    if (kind === "owner") ticket.owner = "owner-b";
    if (kind === "manager") ticket.manager = "manager-b";
    if (kind === "seq") ticket.seq = 8;
    const expected = stamp.mounted
      && ticket.owner === stamp.owner
      && ticket.manager === stamp.manager
      && ticket.seq === stamp.seq;
    if (!expected) stats.gateRejects += 1;
    if (policy.accepts(ticket, stamp) !== expected) {
      fail(`gate ${kind}: accepts=${policy.accepts(ticket, stamp)}, expected ${expected}`);
    }
  }
  const rollbackCases = [
    { label: "match", check: { claim: { token: 1, revision: 2 }, state: { ownerToken: 1, revision: 2 } }, current: "next", optimistic: "next" },
    { label: "value-mismatch", check: { claim: { token: 1, revision: 2 }, state: { ownerToken: 1, revision: 2 } }, current: "next", optimistic: "stale" },
    { label: "owner-mismatch", check: { claim: { token: 1, revision: 2 }, state: { ownerToken: 2, revision: 2 } }, current: "next", optimistic: "next" },
    { label: "revision-mismatch", check: { claim: { token: 1, revision: 2 }, state: { ownerToken: 1, revision: 3 } }, current: "next", optimistic: "next" },
    { label: "no-claim", check: null, current: "next", optimistic: "next" },
  ] as const;
  for (const rollbackCase of rollbackCases) {
    const expectedRollback = Boolean(rollbackCase.check?.claim)
      && rollbackCase.check!.state.ownerToken === rollbackCase.check!.claim!.token
      && rollbackCase.check!.state.revision === rollbackCase.check!.claim!.revision
      && Object.is(rollbackCase.current, rollbackCase.optimistic);
    stats.rollbackChecks += 1;
    if (policy.shouldRollback(rollbackCase.current, rollbackCase.optimistic, rollbackCase.check) !== expectedRollback) {
      fail(`rollback guard ${rollbackCase.label}`);
    }
  }
  for (let i = 0; i < 16; i++) {
    const hasClaim = rng.bool();
    const claimToken = rng.bool() ? 1 : 2;
    const stateOwner = rng.pick([null, 1, 2] as const);
    const claimRevision = rng.int(3);
    const stateRevision = rng.int(3);
    const check = hasClaim
      ? { claim: { token: claimToken, revision: claimRevision }, state: { ownerToken: stateOwner, revision: stateRevision } }
      : null;
    const current = rng.bool() ? "next" : "stale";
    const optimistic = rng.bool() ? "next" : "other";
    const expectedRollback = Boolean(check?.claim)
      && check!.state.ownerToken === check!.claim!.token
      && check!.state.revision === check!.claim!.revision
      && Object.is(current, optimistic);
    stats.rollbackChecks += 1;
    if (policy.shouldRollback(current, optimistic, check) !== expectedRollback) {
      fail(`rollback guard random claim=${JSON.stringify(check)} current=${current} optimistic=${optimistic}`);
    }
  }

  await unmount();
  for (const put of pendingPuts) {
    put.resolve(state(server[put.manager] ?? false));
  }
  await flush(2);
  setToken("");
  return { violations, stats };
}

describe("inbox twin bounded seeded write-fence property test", () => {
  afterEach(() => { setToken(""); });

  it("preserves lock, fourfold generation fencing, stale-response isolation, and rollback guards across seeded interleavings", async () => {
    const seeds = [11, 23, 37, 53, 71, 89];
    const totals = {
      duplicateBlocked: 0,
      liveSuccess: 0,
      liveError: 0,
      staleSuccessIgnored: 0,
      staleErrorIgnored: 0,
      managerSwitches: 0,
      ownerSwitches: 0,
      retries: 0,
      unmounts: 0,
      mounts: 0,
      gateRejects: 0,
      rollbackChecks: 0,
    };
    for (const seed of seeds) {
      const result = await runInboxTwinModel(productionWriteFencePolicy, seed, 40);
      expect(result.violations, `production policy seed ${seed}`).toEqual([]);
      for (const key of Object.keys(totals) as (keyof typeof totals)[]) totals[key] += result.stats[key];
    }
    expect(totals.duplicateBlocked).toBeGreaterThan(0);
    expect(totals.liveSuccess).toBeGreaterThan(0);
    expect(totals.liveError).toBeGreaterThan(0);
    expect(totals.staleSuccessIgnored).toBeGreaterThan(0);
    expect(totals.staleErrorIgnored).toBeGreaterThan(0);
    expect(totals.managerSwitches).toBeGreaterThan(0);
    expect(totals.ownerSwitches).toBeGreaterThan(0);
    expect(totals.retries).toBeGreaterThan(0);
    expect(totals.unmounts).toBeGreaterThan(0);
    expect(totals.mounts).toBeGreaterThan(0);
    expect(totals.gateRejects).toBeGreaterThan(0);
    expect(totals.rollbackChecks).toBeGreaterThan(0);

    for (const [name, policy] of Object.entries(mutantPolicies())) {
      const result = await runInboxTwinModel(policy, 23, 24);
      expect(result.violations.length, `mutant ${name} must be killed`).toBeGreaterThan(0);
    }
  }, 60000);
});
