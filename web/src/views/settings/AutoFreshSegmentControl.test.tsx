// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { AutoFreshSegmentSettings } from "../../lib/types";
import { AutoFreshSegmentControl } from "./AutoFreshSegmentControl";

const { api } = vi.hoisted(() => ({ api: vi.fn() }));
vi.mock("../../lib/api", async (original) => ({ ...await original<typeof import("../../lib/api")>(), api }));
vi.mock("../../lib/store", () => ({ refreshAssistant: async () => true }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const defaults = {
  enabled: false, idle_minutes: 30, min_compactions: 3,
  idle_minutes_default: 30, min_compactions_default: 3,
  idle_minutes_min: 1, idle_minutes_max: 10080, min_compactions_max: 1000,
};

let saved: AutoFreshSegmentSettings;
let host: HTMLDivElement;
let root: Root;

function Settings({ initial }: { initial: AutoFreshSegmentSettings }) {
  const [value, setValue] = useState(initial);
  return <AutoFreshSegmentControl value={value} manager="personal" onSaved={setValue} disabled={false} />;
}

const toggle = () => host.querySelector<HTMLButtonElement>('[role="switch"]')!;
const idle = () => host.querySelector<HTMLInputElement>('[aria-label="Idle time (minutes)"]');
const button = (name: string) => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === name)!;
const click = async (target: HTMLButtonElement) => { await act(async () => target.click()); };
const enterIdle = async (text: string) => {
  await act(async () => {
    const input = idle()!;
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  saved = { ...defaults };
  api.mockReset().mockImplementation(async (_path, request) => {
    saved = { ...saved, ...request.json.auto_fresh_segment };
    return { manager: "personal", auto_fresh_segment: saved };
  });
});

afterEach(() => { act(() => root.unmount()); host.remove(); });

it("discloses the thresholds only while on, checks the range, and saves only changed fields", async () => {
  await act(async () => root.render(<Settings initial={saved} />));
  expect(toggle().getAttribute("aria-checked")).toBe("false");
  expect(idle()).toBeNull();
  await click(toggle());
  expect(toggle().getAttribute("aria-checked")).toBe("true");
  expect(idle()?.value).toBe("30");
  await enterIdle("10081");
  expect(idle()?.getAttribute("aria-invalid")).toBe("true");
  expect(host.textContent).toContain("Enter a whole number from 1 to 10080.");
  expect(button("Save").disabled).toBe(true);
  await enterIdle("75");
  await click(button("Save"));
  expect(api.mock.calls.map(([path, request]) => [path, request.headers, request.json])).toEqual([
    ["/assistant", { "X-Persona-Manager": "personal" }, { auto_fresh_segment: { enabled: true } }],
    ["/assistant", { "X-Persona-Manager": "personal" }, { auto_fresh_segment: { idle_minutes: 75 } }],
  ]);
  await act(async () => root.render(<Settings key="reloaded" initial={saved} />));
  expect(idle()?.value).toBe("75");
  await click(button("Restore default"));
  expect(saved).toEqual({ ...defaults, enabled: true });
  await click(toggle());
  expect(idle()).toBeNull();
  expect(saved).toEqual(defaults);
});

it("keeps an edit available after a failed or unconfirmed save", async () => {
  saved.enabled = true;
  await act(async () => root.render(<Settings initial={saved} />));
  await enterIdle("50");
  api.mockRejectedValueOnce(new Error("network"));
  await click(button("Save"));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("Couldn’t save");
  expect(idle()?.value).toBe("50");
  expect(saved.idle_minutes).toBe(30);
  api.mockResolvedValueOnce({ manager: "team", auto_fresh_segment: { ...saved, idle_minutes: 50 } });
  await click(button("Save"));
  expect(host.querySelector('[role="alert"]')).not.toBeNull();
  expect(idle()?.value).toBe("50");
  await click(button("Save"));
  expect(host.querySelector('[role="status"]')?.textContent).toBe("Saved");
  expect(saved.idle_minutes).toBe(50);
});

const showManager = async (manager: string, value: AutoFreshSegmentSettings, onSaved = vi.fn()) => {
  await act(async () => root.render(<AutoFreshSegmentControl manager={manager} value={value} disabled={false} onSaved={onSaved} />));
};

it("drops an unfinished edit when the selected assistant changes", async () => {
  await showManager("personal", { ...defaults, enabled: true });
  await enterIdle("75");
  expect(idle()?.value).toBe("75");

  await showManager("team", { ...defaults, enabled: true, idle_minutes: 45 });

  expect(idle()?.value).toBe("45");
  expect(button("Save").disabled).toBe(true);
  expect(api).not.toHaveBeenCalled();
});

it.each(["saved", "failed"])("removes %s feedback when the selected assistant changes", async (result) => {
  saved.enabled = true;
  await showManager("personal", saved);
  await enterIdle("75");
  if (result === "failed") api.mockRejectedValueOnce(new Error("Network unavailable"));
  await click(button("Save"));
  expect(host.querySelector(result === "saved" ? '[role="status"]' : '[role="alert"]')).not.toBeNull();

  await showManager("team", { ...defaults, enabled: true, idle_minutes: 45 });

  expect(host.querySelector('[role="status"], [role="alert"]')).toBeNull();
  expect(idle()?.value).toBe("45");
});

it("ignores an earlier assistant's save response after switching assistants", async () => {
  const personal = { ...defaults, enabled: true };
  const onPersonalSaved = vi.fn();
  const onTeamSaved = vi.fn();
  let finishSave!: (value: { manager: string; auto_fresh_segment: AutoFreshSegmentSettings }) => void;
  api.mockImplementationOnce(() => new Promise((resolve) => { finishSave = resolve; }));
  await showManager("personal", personal, onPersonalSaved);
  await enterIdle("75");
  await click(button("Save"));
  expect(host.querySelector('[role="status"]')?.textContent).toBe("Saving…");

  await showManager("team", { ...defaults, enabled: true, idle_minutes: 45 }, onTeamSaved);
  expect(idle()?.value).toBe("45");
  expect(host.querySelector('[role="status"]')).toBeNull();
  await act(async () => finishSave({ manager: "personal", auto_fresh_segment: { ...personal, idle_minutes: 75 } }));

  expect(onPersonalSaved).not.toHaveBeenCalled();
  expect(onTeamSaved).not.toHaveBeenCalled();
  expect(idle()?.value).toBe("45");
  expect(host.querySelector('[role="status"], [role="alert"]')).toBeNull();
});
