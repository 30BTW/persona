// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
vi.hoisted(() => { window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia; });
vi.mock("../../ui/Markdown", () => ({ Markdown: () => null }));
vi.mock("./ModelProfiles", () => ({ ModelProfiles: () => null }));
vi.mock("../../lib/managers", () => ({
  useRoster: () => ({ default: "assistant", managers: [{ id: "assistant", name: "Personal" }, { id: "work", name: "Work" }] }),
  managerOrder: (r: { managers: unknown[] }) => r.managers,
  managerOf: () => null,
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("./Skills", () => ({ SkillsGroup: () => null }));
vi.mock("../../lib/store", () => ({ useStore: () => [], refreshAssistant: vi.fn(), onHubEvent: () => () => {} }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: vi.fn() }));
import { initI18n, t } from "../../i18n";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { toast } from "../../ui/atoms";
import { AssistantSettings } from "./AssistantSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
let policies: Record<string, string | undefined>;
let writes: { manager: string; body: Record<string, unknown> }[];
let rejectWrite = false;
let rejectAutonomousOldHub = false;
let mismatchedEcho: { manager?: string; orchestration_policy?: string } | null = null;
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
const segmented = () => host.querySelector<HTMLElement>('[data-testid="orchestration-policy-segmented"]');
const optionButton = (value: string) => host.querySelector<HTMLButtonElement>(`[data-testid="orchestration-policy-${value}"]`);
const selectedValue = () => {
  const checked = host.querySelector<HTMLButtonElement>('[data-testid="orchestration-policy-segmented"] [role="radio"][aria-checked="true"]');
  const id = checked?.getAttribute("data-testid") ?? "";
  return id.replace("orchestration-policy-", "");
};
async function clickOption(value: string) {
  await act(async () => { optionButton(value)!.click(); });
  await flush();
}
async function current(id: string) {
  await act(async () => chooseManager(id));
  await flush();
  const advanced = host.querySelector<HTMLButtonElement>('[data-settings-group="advanced-automation"] button[aria-expanded="false"]');
  if (advanced) { await act(async () => advanced.click()); await flush(); }
}

beforeEach(async () => {
  await initI18n("en");
  history.replaceState(null, "", "/settings?tab=assistant");
  resetManagerChoice(); setRosterDefault("assistant");
  policies = { assistant: "guided", work: "model_led" };
  writes = [];
  rejectWrite = false;
  rejectAutonomousOldHub = false;
  mismatchedEcho = null;
  vi.mocked(toast).mockClear();
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input).split("?")[0];
    const manager = new Headers(init?.headers).get("X-Persona-Manager")!;
    if (path.endsWith("/assistant")) {
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)); writes.push({ manager, body });
        if (rejectWrite) return json({ error: "Denied" }, 403);
        if (rejectAutonomousOldHub && body.orchestration_policy === "autonomous") {
          return json({ error: "Task orchestration policy must be guided or model_led." }, 400);
        }
        if (body.orchestration_policy === "autonomous" && body.confirm_autonomous !== true) {
          return json({ code: "autonomous_confirmation_required", error: "Confirmation required" }, 400);
        }
        if (mismatchedEcho) return json({ manager: mismatchedEcho.manager ?? manager, orchestration_policy: mismatchedEcho.orchestration_policy ?? policies[manager] });
        if (body.orchestration_policy) policies[manager] = body.orchestration_policy;
      }
      return json({ manager, ...(policies[manager] !== undefined ? { orchestration_policy: policies[manager] } : {}) });
    }
    if (path.endsWith("/model-led-bundle")) return json({}, 404);
    if (path.endsWith("/tasks")) return json({ tasks: [] });
    if (path.endsWith("/memory")) return json({ files: [] });
    throw new Error(`Unexpected path: ${path}`);
  }));
});

afterEach(async () => { act(() => root.unmount()); host.remove(); document.body.innerHTML = ""; vi.unstubAllGlobals(); resetManagerChoice(); });
async function render() {
  await act(async () => root.render(<AssistantSettings />));
  await flush();
  const advanced = host.querySelector<HTMLButtonElement>('[data-settings-group="advanced-automation"] button[aria-expanded="false"]');
  if (advanced) { await act(async () => advanced.click()); await flush(); }
}

it("renders three-tier segmented picker, requires explicit confirmation for autonomous, and allows one-click downgrade", async () => {
  await render();
  const group = segmented()!;
  expect(group).not.toBeNull();
  expect(group.getAttribute("role")).toBe("radiogroup");
  expect(selectedValue()).toBe("guided");
  expect([...group.querySelectorAll('[role="radio"]')].map((n) => n.textContent)).toEqual([
    "Guided",
    "Fewer check-ins",
    "Full autonomy",
  ]);
  expect(host.textContent).toContain("step-by-step workflow and asks for the usual approvals");

  // Switching to Balanced works directly when bundle endpoint returns 404.
  await clickOption("model_led");
  expect(writes).toEqual([{ manager: "assistant", body: { orchestration_policy: "model_led" } }]);
  expect(selectedValue()).toBe("model_led");
  expect(host.textContent).toContain("usual safety checks and approvals still apply");

  // Clicking Autonomous opens confirmation dialog and sends NO PUT until confirmed.
  await clickOption("autonomous");
  const dialog = document.body.querySelector("[data-autonomous-confirm-dialog]");
  expect(dialog).not.toBeNull();
  expect(dialog!.textContent).toContain("You still enter passwords");
  expect(dialog!.textContent).toContain("Only you can turn on Full autonomy");
  expect(dialog!.textContent).toContain("Switch back to Guided or Fewer check-ins anytime");
  expect(writes).toHaveLength(1);

  // Cancelling keeps Balanced and sends zero PUTs.
  const cancelBtn = [...document.body.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("common.cancel"))!;
  await act(async () => cancelBtn.click());
  await flush();
  expect(document.body.querySelector("[data-autonomous-confirm-dialog]")).toBeNull();
  expect(selectedValue()).toBe("model_led");
  expect(writes).toHaveLength(1);

  // Confirming sends explicit confirm_autonomous: true.
  await clickOption("autonomous");
  const confirmBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="autonomous-confirm-submit"]')!;
  await act(async () => confirmBtn.click());
  await flush();
  expect(document.body.querySelector("[data-autonomous-confirm-dialog]")).toBeNull();
  expect(writes).toEqual([
    { manager: "assistant", body: { orchestration_policy: "model_led" } },
    { manager: "assistant", body: { orchestration_policy: "autonomous", confirm_autonomous: true } },
  ]);
  expect(selectedValue()).toBe("autonomous");
  expect(toast).not.toHaveBeenCalled();

  // One-click downgrade from Autonomous -> Balanced and Conservative needs NO dialog and NO confirm flag.
  await clickOption("model_led");
  expect(document.body.querySelector("[data-autonomous-confirm-dialog]")).toBeNull();
  expect(document.body.querySelector("[data-model-led-bundle-dialog]")).toBeNull();
  expect(selectedValue()).toBe("model_led");
  expect(writes.at(-1)).toEqual({ manager: "assistant", body: { orchestration_policy: "model_led" } });

  await clickOption("guided");
  expect(selectedValue()).toBe("guided");
  expect(writes.at(-1)).toEqual({ manager: "assistant", body: { orchestration_policy: "guided" } });
});

it("hides the row when talking to a legacy hub that omits orchestration_policy", async () => {
  policies = { assistant: undefined, work: undefined };
  await render();
  expect(segmented()).toBeNull();
});

it("handles older hub rejecting autonomous gracefully and rolls back on HTTP failure or echo mismatch", async () => {
  await render();
  rejectAutonomousOldHub = true;
  await clickOption("autonomous");
  await act(async () => {
    document.body.querySelector<HTMLButtonElement>('[data-testid="autonomous-confirm-submit"]')!.click();
  });
  await flush();
  expect(document.body.querySelector("[data-autonomous-confirm-dialog]")).toBeNull();
  expect(selectedValue()).toBe("guided");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("guided or model_led"), "error");

  vi.mocked(toast).mockClear();
  rejectAutonomousOldHub = false;
  rejectWrite = true;
  await clickOption("model_led");
  expect(selectedValue()).toBe("guided");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("Denied"), "error");

  vi.mocked(toast).mockClear();
  rejectWrite = false;
  mismatchedEcho = { manager: "assistant", orchestration_policy: "guided" };
  await clickOption("model_led");
  expect(selectedValue()).toBe("guided");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("did not confirm"), "error");

  vi.mocked(toast).mockClear();
  mismatchedEcho = { manager: "work", orchestration_policy: "model_led" };
  await clickOption("model_led");
  expect(selectedValue()).toBe("guided");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("did not confirm"), "error");
});

it("keeps unknown future policy visible without coercion and allows switching to known tiers", async () => {
  policies = { assistant: "future_tier", work: "guided" };
  await render();
  const row = host.querySelector('[data-settings-row="orchestration-policy"]')!;
  expect(row.textContent).toContain("future_tier");
  expect(selectedValue()).toBe("");
  await clickOption("guided");
  expect(selectedValue()).toBe("guided");
});

it("loads and saves each manager independently", async () => {
  await render();
  await clickOption("model_led");
  await current("work");
  expect(selectedValue()).toBe("model_led");
  await clickOption("guided");
  await current("assistant");
  expect(selectedValue()).toBe("model_led");
  expect(writes).toEqual([
    { manager: "assistant", body: { orchestration_policy: "model_led" } },
    { manager: "work", body: { orchestration_policy: "guided" } },
  ]);
});

it("ignores a late save response after switching managers", async () => {
  await render();
  let finish: ((response: Response) => void) | undefined;
  const realFetch = globalThis.fetch;
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const manager = new Headers(init?.headers).get("X-Persona-Manager")!;
    if (init?.method === "PUT" && manager === "assistant") {
      return new Promise<Response>((resolve) => { finish = resolve; });
    }
    return realFetch(input, init);
  }));
  await act(async () => {
    optionButton("model_led")!.click();
  });
  await current("work");
  expect(selectedValue()).toBe("model_led");
  await act(async () => finish!(json({ manager: "assistant", orchestration_policy: "model_led" })));
  await flush();
  expect(selectedValue()).toBe("model_led");
  expect(toast).not.toHaveBeenCalled();
});
