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
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("./Skills", () => ({ SkillsGroup: () => null }));
vi.mock("../../lib/store", () => ({ useStore: () => [], refreshAssistant: vi.fn() }));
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
let mismatchedEcho: { manager?: string; orchestration_policy?: string } | null = null;
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
const selector = () => host.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-assistantsettings.orchestration_policy")}"]`);
async function choose(value: string) {
  await act(async () => { const node = selector()!; node.value = value; node.dispatchEvent(new Event("change", { bubbles: true })); });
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

afterEach(async () => { act(() => root.unmount()); host.remove(); vi.unstubAllGlobals(); resetManagerChoice(); });
async function render() {
  await act(async () => root.render(<AssistantSettings />));
  await flush();
  const advanced = host.querySelector<HTMLButtonElement>('[data-settings-group="advanced-automation"] button[aria-expanded="false"]');
  if (advanced) { await act(async () => advanced.click()); await flush(); }
}

it("renders guided/model_led picker with semantic font class and saves selected policy", async () => {
  await render();
  const node = selector()!;
  expect(node).not.toBeNull();
  expect(node.value).toBe("guided");
  expect(node.className).toContain("pointer-coarse:min-h-11");
  expect(node.classList.contains("text-meta")).toBe(true);
  expect([...node.options].map((o) => [o.value, o.textContent])).toEqual([
    ["guided", "Guided (default)"],
    ["model_led", "Model-led"],
  ]);
  expect(host.textContent).toContain("keeps safety and approval guardrails");
  await choose("model_led");
  expect(writes).toEqual([{ manager: "assistant", body: { orchestration_policy: "model_led" } }]);
  expect(selector()!.value).toBe("model_led");
  expect(toast).not.toHaveBeenCalled();
});

it("hides the row when talking to a legacy hub that omits orchestration_policy", async () => {
  policies = { assistant: undefined, work: undefined };
  await render();
  expect(selector()).toBeNull();
});

it("rolls back to the confirmed value on HTTP failure or echo mismatch", async () => {
  await render();
  rejectWrite = true;
  await choose("model_led");
  expect(selector()!.value).toBe("guided");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("Denied"), "error");

  vi.mocked(toast).mockClear();
  rejectWrite = false;
  mismatchedEcho = { manager: "assistant", orchestration_policy: "guided" };
  await choose("model_led");
  expect(selector()!.value).toBe("guided");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("did not confirm"), "error");

  vi.mocked(toast).mockClear();
  mismatchedEcho = { manager: "work", orchestration_policy: "model_led" };
  await choose("model_led");
  expect(selector()!.value).toBe("guided");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("did not confirm"), "error");
});

it("loads and saves each manager independently", async () => {
  await render();
  await choose("model_led");
  await current("work");
  expect(selector()!.value).toBe("model_led");
  await choose("guided");
  await current("assistant");
  expect(selector()!.value).toBe("model_led");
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
    const node = selector()!;
    node.value = "model_led";
    node.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await current("work");
  expect(selector()!.value).toBe("model_led");
  await act(async () => finish!(json({ manager: "assistant", orchestration_policy: "model_led" })));
  await flush();
  expect(selector()!.value).toBe("model_led");
  expect(toast).not.toHaveBeenCalled();
});
