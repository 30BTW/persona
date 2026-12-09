// @vitest-environment jsdom
// Component tests for the formal Manager built-in modules panel (#19908, #27236).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { connectModuleHub, registerModule, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches, MODULE_SWITCH_KEY } from "../../core/module-switch";
import { initI18n, t } from "../../i18n";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { resetRoster, setRoster, type ManagerList } from "../../lib/managers";
import type { AssistantModulesView } from "../../lib/settings/manager-modules";
import { getState, reset as resetStore, subscribe } from "../../lib/store";
import { ManagerModulesPanel } from "./ManagerModulesPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const settle = async (ticks = 6) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const click = async (el: HTMLElement) => {
  act(() => el.click());
  await settle();
};

function makeRoster(managers: ManagerList["managers"], defaultId = "assistant"): ManagerList {
  return { default: defaultId, managers };
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  connectModuleHub(getState, subscribe);
  setRosterDefault("assistant");
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  resetStore();
  resetRoster();
  resetManagerChoice();
  resetModulesForTest();
  forgetModuleSwitches();
  localStorage.clear();
  await initI18n("zh-Hans");
});

describe("ManagerModulesPanel", () => {
  it("loads Manager modules, saves switches with pending-restart guidance, restarts and reloads, and never touches localStorage", async () => {
    let view: AssistantModulesView = {
      enabled: [],
      disabled: [],
      opt_in: ["personal-todos", "task-workspace"],
      loaded: ["voice"],
      restart_required: false,
    };
    let rosterState = makeRoster([
      { id: "work", name: "Work Assistant", online: true, since: "2026-12-09T10:00:00Z" },
    ], "work");
    setRoster(rosterState);
    registerModule({
      id: "voice",
      title: () => "Voice chat",
      description: () => "Voice chat module",
      load: async () => ({}),
    });

    const requests: Array<{ method: string; url: string; managerHeader: string | null; body: unknown }> = [];
    let restartPosts = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = init?.method ?? "GET";
      const managerHeader = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.endsWith("/api/v1/managers")) return Response.json(rosterState);
      if (url.endsWith("/api/v1/assistant/modules")) {
        const body = init?.body ? JSON.parse(String(init.body)) : null;
        requests.push({ method, url, managerHeader, body });
        if (method === "PUT") {
          const { module: mod, state } = body as { module: string; state: string };
          if (state === "enabled") {
            view = {
              ...view,
              enabled: [...new Set([...view.enabled, mod])],
              disabled: view.disabled.filter((x) => x !== mod),
              restart_required: true,
            };
          } else {
            view = {
              ...view,
              enabled: view.enabled.filter((x) => x !== mod),
              disabled: [...new Set([...view.disabled, mod])],
              restart_required: true,
            };
          }
        }
        return Response.json(view);
      }
      if (url.endsWith("/api/v1/managers/work/restart") && method === "POST") {
        restartPosts++;
        return Response.json({ ok: true, manager: "work", mode: "service" });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<ManagerModulesPanel manager="work" />));
    await settle();

    // Lists personal-todos, task-workspace first, followed by other loaded modules.
    const rows = [...host.querySelectorAll<HTMLElement>("[data-manager-module]")];
    expect(rows.map((row) => row.dataset.managerModule)).toEqual(["personal-todos", "task-workspace", "voice"]);

    const ptRow = host.querySelector<HTMLElement>('[data-manager-module="personal-todos"]')!;
    const ptSwitch = ptRow.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(ptSwitch.getAttribute("aria-checked")).toBe("false");

    // Enabling personal-todos sends PUT /api/v1/assistant/modules with X-Persona-Manager and leaves localStorage untouched.
    await click(ptSwitch);
    expect(requests.at(-1)).toEqual({
      method: "PUT",
      url: "/api/v1/assistant/modules",
      managerHeader: "work",
      body: { module: "personal-todos", state: "enabled" },
    });
    expect(localStorage.getItem(MODULE_SWITCH_KEY)).toBeNull();
    expect(ptSwitch.getAttribute("aria-checked")).toBe("true");
    expect(ptRow.getAttribute("data-module-pending-restart")).toBe("true");
    expect(ptRow.textContent).toContain(t("settings-labs.module_pending_restart_badge"));
    expect(ptRow.textContent).toContain(t("settings-labs.module_saved_on_pending_restart"));

    const restartBar = host.querySelector<HTMLElement>("[data-manager-modules-restart-bar]")!;
    expect(restartBar.getAttribute("data-restart-required")).toBe("true");
    expect(restartBar.textContent).toContain(t("settings-meta.restart"));
    expect(host.querySelector('[data-testid="manager-modules-saved"]')?.textContent).toContain(t("settings-configuration.saved"));

    // Confirm restart -> restarting -> reconnect -> reloads modules and clears pending restart.
    await click(host.querySelector<HTMLButtonElement>('[data-testid="manager-modules-restart-button"]')!);
    expect(restartPosts).toBe(0);
    await click(host.querySelector<HTMLButtonElement>('[data-testid="manager-modules-restart-confirm"]')!);
    expect(restartPosts).toBe(1);
    expect(restartBar.getAttribute("data-restart-phase")).toBe("restarting");

    view = {
      ...view,
      loaded: ["personal-todos", "voice"],
      restart_required: false,
    };
    rosterState = makeRoster([
      { id: "work", name: "Work Assistant", online: true, since: "2026-12-09T10:01:00Z" },
    ], "work");
    act(() => setRoster(rosterState));
    await settle();

    expect(restartBar.getAttribute("data-restart-phase")).toBe("restarted");
    expect(restartBar.getAttribute("data-restart-required")).toBe("false");
    expect(ptRow.getAttribute("data-module-pending-restart")).toBeNull();
    expect(ptRow.textContent).toContain(t("settings-labs.personal_todos_status_active"));
    expect(localStorage.getItem(MODULE_SWITCH_KEY)).toBeNull();
  });

  it("shows saving state during in-flight write and refreshes once on 409 conflict without repeating the write", async () => {
    let view: AssistantModulesView = {
      enabled: [],
      disabled: [],
      opt_in: ["personal-todos", "task-workspace"],
      loaded: [],
      restart_required: false,
    };
    const rosterState = makeRoster([{ id: "work", name: "Work", online: true }], "work");
    setRoster(rosterState);

    let finishPut!: (res: Response) => void;
    const putPromise = new Promise<Response>((resolve) => {
      finishPut = resolve;
    });
    const methods: string[] = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = init?.method ?? "GET";
      if (url.endsWith("/api/v1/managers")) return Response.json(rosterState);
      if (url.endsWith("/api/v1/assistant/modules")) {
        methods.push(method);
        if (method === "PUT") return putPromise;
        return Response.json(view);
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<ManagerModulesPanel manager="work" />));
    await settle();

    const twRow = host.querySelector<HTMLElement>('[data-manager-module="task-workspace"]')!;
    const twSwitch = twRow.querySelector<HTMLButtonElement>('[role="switch"]')!;
    act(() => twSwitch.click());
    await settle(2);

    // In-flight saving state locks switch and displays busy spinner.
    expect(twSwitch.disabled).toBe(true);
    expect(twRow.querySelector('[aria-busy="true"]')).not.toBeNull();

    // Server returns 409 conflict; another session enabled personal-todos.
    view = {
      enabled: ["personal-todos"],
      disabled: [],
      opt_in: ["personal-todos", "task-workspace"],
      loaded: [],
      restart_required: true,
    };
    finishPut(Response.json({ code: "configuration_conflict", error: "Modules changed" }, { status: 409 }));
    await settle();

    expect(methods).toEqual(["GET", "PUT", "GET"]);
    expect(host.querySelector('[data-testid="manager-modules-conflict"]')?.textContent).toContain(
      t("settings-features.manager_modules_conflict_refreshed"),
    );
    expect(twSwitch.disabled).toBe(false);
    expect(twSwitch.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector('[data-manager-module="personal-todos"] [role="switch"]')?.getAttribute("aria-checked")).toBe("true");

    // Clicking Reload clears the conflict notice and refreshes from the Manager.
    await click(host.querySelector<HTMLButtonElement>('[data-testid="manager-modules-conflict-reload"]')!);
    expect(methods).toEqual(["GET", "PUT", "GET", "GET"]);
    expect(host.querySelector('[data-testid="manager-modules-conflict"]')).toBeNull();
  });

  it("recovers from read failure via Retry and degrades cleanly on 404 unsupported Managers", async () => {
    const rosterState = makeRoster([{ id: "assistant", name: "Personal", online: true }]);
    setRoster(rosterState);

    let mode: "fail" | "ready" | "unsupported" = "fail";
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/managers")) return Response.json(rosterState);
      if (url.endsWith("/api/v1/assistant/modules")) {
        if (mode === "fail") return Response.json({ error: "Access denied" }, { status: 403 });
        if (mode === "unsupported") return Response.json({ error: "Not found" }, { status: 404 });
        return Response.json({
          enabled: ["personal-todos"],
          disabled: [],
          opt_in: ["personal-todos", "task-workspace"],
          loaded: ["personal-todos"],
          restart_required: false,
        });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<ManagerModulesPanel manager="assistant" />));
    await settle();
    expect(host.textContent).toContain("Access denied");

    mode = "ready";
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.includes(t("settings-features.manager_modules_reload")),
    )!;
    await click(retryBtn);
    expect(host.querySelector('[data-manager-module="personal-todos"]')).not.toBeNull();

    mode = "unsupported";
    await click(host.querySelector<HTMLButtonElement>('[data-testid="manager-modules-reload"]')!);
    expect(host.textContent).toContain(t("settings-features.manager_modules_unsupported"));
    expect(host.querySelector('[role="alert"]')).toBeNull();
  });
});
