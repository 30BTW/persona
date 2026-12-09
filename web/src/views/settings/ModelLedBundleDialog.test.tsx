// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
  })) as typeof window.matchMedia;
});
vi.mock("../../ui/Markdown", () => ({ Markdown: () => null }));
vi.mock("./ModelProfiles", () => ({ ModelProfiles: () => null }));
vi.mock("../../lib/managers", () => ({
  useRoster: () => ({ default: "assistant", managers: [{ id: "assistant", name: "Personal" }] }),
  managerOrder: (r: { managers: unknown[] }) => r.managers,
  managerOf: () => null,
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("./Skills", () => ({ SkillsGroup: () => null }));
vi.mock("../../lib/store", () => ({ useStore: () => [], refreshAssistant: vi.fn(), onHubEvent: () => () => {} }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: vi.fn() }));

import { initI18n } from "../../i18n";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import type { ModelLedBundleApplyRequest, ModelLedBundlePreview } from "../../lib/model-led-bundle";
import { toast } from "../../ui/atoms";
import { AssistantSettings } from "./AssistantSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const flush = async () => {
  await vi.dynamicImportSettled();
  for (let i = 0; i < 8; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

function makePreview(overrides: Partial<ModelLedBundlePreview> = {}): ModelLedBundlePreview {
  return {
    manager: "assistant",
    current_policy: "guided",
    target_policy: "model_led",
    policy_already_met: false,
    settings: [
      { key: "agent_card_supervision", tool_key: "assistant.agent_card_supervision", current: "main_only", recommended: "supervised", value_kind: "enum", already_met: false, default_checked: true },
      { key: "task_lessons", tool_key: "assistant.task_lessons", current: "false", recommended: "true", value_kind: "bool", already_met: false, default_checked: true },
      { key: "auto_supervision_mode", tool_key: "assistant.auto_supervision_mode", current: "all", recommended: "all", value_kind: "enum", already_met: true, default_checked: false },
      { key: "autopull_idle_directions", tool_key: "assistant.autopull_idle_directions", current: "false", recommended: "true", value_kind: "bool", already_met: false, default_checked: true },
      { key: "supervision_batch_minutes", tool_key: "assistant.supervision_batch_minutes", current: "0", recommended: "15", value_kind: "minutes", already_met: false, default_checked: true },
    ],
    directories: [
      { key: "m1|/srv/persona|edit", machine: "m1", machine_name: "Workstation", directory: "/srv/persona", project: "Persona", online: true, default_checked: true },
      { key: "m2|/srv/backup|edit", machine: "m2", machine_name: "BackupBox", directory: "/srv/backup", project: "Backup", online: false, default_checked: false },
    ],
    already_trusted_count: 1,
    skipped_offline_count: 1,
    ...overrides,
  };
}

describe("ModelLedBundleDialog & AssistantSettings integration", () => {
  let profile: Record<string, unknown>;
  let preview: ModelLedBundlePreview;
  let applyCalls: ModelLedBundleApplyRequest[];
  let directPuts: Record<string, unknown>[];
  let failApply: boolean;

  beforeEach(async () => {
    await initI18n("en");
    history.replaceState(null, "", "/settings?tab=assistant");
    resetManagerChoice();
    setRosterDefault("assistant");
    vi.mocked(toast).mockClear();
    profile = {
      manager: "assistant",
      orchestration_policy: "guided",
      agent_card_supervision: "main_only",
      task_lessons: false,
      auto_supervision_mode: "all",
      autopull_idle_directions: false,
      supervision_batch_minutes: 0,
    };
    preview = makePreview();
    applyCalls = [];
    directPuts = [];
    failApply = false;
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (path.endsWith("/assistant/settings/model-led-bundle")) {
        if (init?.method === "POST") {
          const body = JSON.parse(String(init.body)) as ModelLedBundleApplyRequest;
          applyCalls.push(body);
          if (failApply) return json({ error: "Store unavailable" }, 503);
          profile.orchestration_policy = "model_led";
          if (body.setting_keys.includes("agent_card_supervision")) profile.agent_card_supervision = "supervised";
          if (body.setting_keys.includes("task_lessons")) profile.task_lessons = true;
          if (body.setting_keys.includes("auto_supervision_mode")) profile.auto_supervision_mode = "all";
          if (body.setting_keys.includes("autopull_idle_directions")) profile.autopull_idle_directions = true;
          if (body.setting_keys.includes("supervision_batch_minutes")) profile.supervision_batch_minutes = 15;
          return json({
            manager: "assistant",
            orchestration_policy: profile.orchestration_policy,
            agent_card_supervision: profile.agent_card_supervision,
            task_lessons: profile.task_lessons,
            auto_supervision_mode: profile.auto_supervision_mode,
            autopull_idle_directions: profile.autopull_idle_directions,
            supervision_batch_minutes: profile.supervision_batch_minutes,
            applied_settings: body.setting_keys,
            added_trust_keys: body.directory_keys,
          });
        }
        return json(preview);
      }
      if (path.endsWith("/assistant")) {
        if (init?.method === "PUT") {
          const body = JSON.parse(String(init.body)) as Record<string, unknown>;
          directPuts.push(body);
          Object.assign(profile, body);
        }
        return json(profile);
      }
      if (path.endsWith("/tasks")) return json({ tasks: [] });
      if (path.endsWith("/memory")) return json({ files: [] });
      throw new Error(`Unexpected path: ${path}`);
    }));
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    vi.unstubAllGlobals();
    resetManagerChoice();
    await initI18n("zh-Hans");
  });

  async function openAdvanced() {
    await act(async () => root.render(<AssistantSettings />));
    await flush();
    const advanced = host.querySelector<HTMLButtonElement>('[data-settings-group="advanced-automation"] button[aria-expanded="false"]');
    if (advanced) {
      await act(async () => advanced.click());
      await flush();
    }
  }

  async function selectPolicy(value: string) {
    const btn = host.querySelector<HTMLButtonElement>(`[data-testid="orchestration-policy-${value}"]`)!;
    await act(async () => {
      btn.click();
    });
    await flush();
  }

  function selectedPolicy() {
    const checked = host.querySelector<HTMLButtonElement>('[data-testid="orchestration-policy-segmented"] [role="radio"][aria-checked="true"]');
    return checked?.getAttribute("data-testid")?.replace("orchestration-policy-", "") ?? "";
  }

  it("opens bundle dialog on switching to model_led, skips already-met items, and applies default selection atomically", async () => {
    await openAdvanced();
    await selectPolicy("model_led");

    const dialog = document.body.querySelector("[data-model-led-bundle-dialog]");
    expect(dialog).not.toBeNull();
    // Already-met auto_supervision_mode is omitted from checkboxes and noted in header.
    expect(dialog!.querySelector('[data-bundle-setting="auto_supervision_mode"]')).toBeNull();
    expect(dialog!.textContent).toContain("1 setting already matches");
    expect(dialog!.textContent).toContain("1 bound folder is already trusted");
    expect(dialog!.textContent).toContain("1 offline or unknown-computer folder was skipped");
    expect(dialog!.textContent).toContain("Offline");

    // 4 pending settings + 1 online dir checked by default; offline dir unchecked by default.
    const onlineDir = dialog!.querySelector<HTMLInputElement>('[data-bundle-dir="m1|/srv/persona|edit"]')!;
    const offlineDir = dialog!.querySelector<HTMLInputElement>('[data-bundle-dir="m2|/srv/backup|edit"]')!;
    expect(onlineDir.checked).toBe(true);
    expect(offlineDir.checked).toBe(false);

    const applyBtn = [...document.body.querySelectorAll("button")].find((b) => b.textContent?.includes("Enable & apply (5)"))!;
    expect(applyBtn).toBeTruthy();
    await act(async () => applyBtn.click());
    await flush();

    expect(applyCalls).toEqual([{
      setting_keys: ["agent_card_supervision", "task_lessons", "autopull_idle_directions", "supervision_batch_minutes"],
      directory_keys: ["m1|/srv/persona|edit"],
    }]);
    expect(directPuts).toEqual([]);
    expect(selectedPolicy()).toBe("model_led");
  });

  it("supports partial uncheck plus opting into an offline directory", async () => {
    await openAdvanced();
    await selectPolicy("model_led");

    const dialog = document.body.querySelector("[data-model-led-bundle-dialog]")!;
    const taskLessons = dialog.querySelector<HTMLInputElement>('[data-bundle-setting="task_lessons"]')!;
    const autopull = dialog.querySelector<HTMLInputElement>('[data-bundle-setting="autopull_idle_directions"]')!;
    const offlineDir = dialog.querySelector<HTMLInputElement>('[data-bundle-dir="m2|/srv/backup|edit"]')!;

    await act(async () => {
      taskLessons.click();
      autopull.click();
      offlineDir.click();
    });
    await flush();

    const applyBtn = [...document.body.querySelectorAll("button")].find((b) => b.textContent?.includes("Enable & apply (4)"))!;
    expect(applyBtn).toBeTruthy();
    await act(async () => applyBtn.click());
    await flush();

    expect(applyCalls).toEqual([{
      setting_keys: ["agent_card_supervision", "supervision_batch_minutes"],
      directory_keys: ["m1|/srv/persona|edit", "m2|/srv/backup|edit"],
    }]);
  });

  it("supports switching mode only without changing companion settings or tasks.trust", async () => {
    await openAdvanced();
    await selectPolicy("model_led");

    const modeOnlyBtn = [...document.body.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Switch mode only")!;
    expect(modeOnlyBtn).toBeTruthy();
    await act(async () => modeOnlyBtn.click());
    await flush();

    expect(applyCalls).toEqual([{ setting_keys: [], directory_keys: [] }]);
    expect(profile.agent_card_supervision).toBe("main_only");
    expect(profile.orchestration_policy).toBe("model_led");
  });

  it("switches directly without opening a dialog when all recommended settings and folders are already met", async () => {
    preview = makePreview({
      settings: makePreview().settings.map((s) => ({ ...s, already_met: true, default_checked: false })),
      directories: [],
      already_trusted_count: 2,
      skipped_offline_count: 0,
    });
    await openAdvanced();
    await selectPolicy("model_led");

    expect(document.body.querySelector("[data-model-led-bundle-dialog]")).toBeNull();
    expect(directPuts).toEqual([{ orchestration_policy: "model_led" }]);
    expect(applyCalls).toEqual([]);
  });

  it("shows empty directory state and surfaces entry row when already in model_led with unmet settings", async () => {
    profile.orchestration_policy = "model_led";
    preview = makePreview({
      current_policy: "model_led",
      policy_already_met: true,
      directories: [],
      already_trusted_count: 0,
      skipped_offline_count: 0,
    });
    await openAdvanced();

    expect(host.textContent).toContain("4 recommended settings are not enabled yet");
    const reviewBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Review bundle")!;
    expect(reviewBtn).toBeTruthy();
    await act(async () => reviewBtn.click());
    await flush();

    const dialog = document.body.querySelector("[data-model-led-bundle-dialog]")!;
    expect(dialog.textContent).toContain("No additional bound project folders need to be trusted.");
    const applySelected = [...document.body.querySelectorAll("button")].find((b) => b.textContent?.includes("Apply selected (4)"))!;
    expect(applySelected).toBeTruthy();
  });

  it("keeps dialog open and preserves policy on apply error", async () => {
    failApply = true;
    await openAdvanced();
    await selectPolicy("model_led");

    const applyBtn = [...document.body.querySelectorAll("button")].find((b) => b.textContent?.includes("Enable & apply"))!;
    await act(async () => applyBtn.click());
    await flush();

    const dialog = document.body.querySelector("[data-model-led-bundle-dialog]");
    expect(dialog).not.toBeNull();
    expect(dialog!.querySelector('[role="alert"]')?.textContent).toContain("Store unavailable");
    expect(selectedPolicy()).toBe("guided");
  });
});
