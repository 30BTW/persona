// @vitest-environment jsdom
// Per-computer work folder setting (Issue #51147): tests source badges, pending restart notice,
// degraded recovery, offline/unsupported/read-only/env-override disabled states, Save & Reset,
// structured error code mapping, multi-manager header routing, and MachineDetail collapsed-by-default disclosure.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { MANAGER_HEADER, setRosterDefault, settleRosterDefault } from "../../lib/manager-choice";
import { setToken } from "../../lib/api";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { placedEntries } from "../../test/placed-entries";
import type { Machine } from "../../lib/types";

vi.hoisted(() => {
  Object.assign(globalThis, {
    IS_REACT_ACT_ENVIRONMENT: true,
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
  });
  const kept = new Map<string, string>();
  const g = globalThis as unknown as { localStorage: Pick<Storage, "getItem" | "setItem" | "removeItem"> };
  g.localStorage = {
    getItem: (k: string) => kept.get(k) ?? null,
    setItem: (k: string, v: string) => void kept.set(k, v),
    removeItem: (k: string) => void kept.delete(k),
  };
});

const helloListeners = new Set<() => void>();
const mocks = vi.hoisted(() => ({
  toast: vi.fn(),
  machines: [{ id: "dev-box", name: "Dev Box", online: true }] as Machine[],
  publicPlacements: undefined as PublicPlacements | undefined,
}));

vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  return {
    ...real,
    onHello: (fn: () => void) => {
      helloListeners.add(fn);
      return () => { helloListeners.delete(fn); };
    },
    onHubEvent: () => () => {},
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({ ...real.getState(), loaded: true, machines: mocks.machines, features: [] }),
  };
});
vi.mock("../../lib/sessions", async (original) => ({
  ...(await original<typeof import("../../lib/sessions")>()),
  useFullAgentSessions: () => ({ sessions: [], loaded: true }),
}));
vi.mock("../../lib/current-assistant", async (original) => ({
  ...(await original<typeof import("../../lib/current-assistant")>()),
  useScopedMachines: () => mocks.machines,
}));
vi.mock("../../lib/workspace-catalog", async (original) => ({
  ...(await original<typeof import("../../lib/workspace-catalog")>()),
  useWorkspaceCatalog: () => ({ workspaces: [], manager: "", owner: "", failedMachines: [] }),
}));
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => mocks.publicPlacements,
}));
vi.mock("../../ui/atoms", async (original) => {
  const real = await original<typeof import("../../ui/atoms")>();
  return { ...real, toast: (...args: unknown[]) => mocks.toast(...args) };
});

import { WorkDirSetting } from "./WorkDirSetting";
import { MachineDetail } from "./MachineDetail";

const json = (v: unknown, status = 200) =>
  new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

const input = () => host.querySelector<HTMLInputElement>('input[type="text"]');
const btnByText = (text: string) =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === text);
const setInputValue = (el: HTMLInputElement, value: string) => {
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

beforeEach(async () => {
  helloListeners.clear();
  mocks.toast.mockReset();
  mocks.machines = [{ id: "dev-box", name: "Dev Box", online: true }];
  mocks.publicPlacements = undefined;
  await initI18n("en");
  await act(async () => setToken("wd-test-token"));
  setRosterDefault("assistant");
  settleRosterDefault();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("WorkDirSetting", () => {
  it("loads default state, saves a custom path, displays pending restart, and resets to default", async () => {
    let state = { effective: "/home/dev/.persona", pending: "", source: "default", error_code: "" };
    const requests: { method: string; url: string; body: unknown; manager: string | null }[] = [];

    vi.stubGlobal("fetch", vi.fn((inputUrl: RequestInfo | URL, init?: RequestInit) => {
      const url = String(inputUrl);
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      const manager = new Headers(init?.headers).get(MANAGER_HEADER);
      requests.push({ method, url, body, manager });
      if (url === "/api/v1/machines/dev-box/work-dir") {
        if (method === "PUT") {
          const p = (body as { path: string }).path;
          state = p
            ? { effective: "/home/dev/.persona", pending: p, source: "default", error_code: "" }
            : { effective: "/srv/persona-work", pending: "/home/dev/.persona", source: "setting", error_code: "" };
        }
        return Promise.resolve(json(state));
      }
      return Promise.resolve(json({ error: "not found" }, 404));
    }));

    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online manager="mgr-b" />));
    await flush();

    expect(requests[0]).toEqual({
      method: "GET",
      url: "/api/v1/machines/dev-box/work-dir",
      body: undefined,
      manager: "mgr-b",
    });
    expect(host.querySelector('[data-testid="work-dir-effective"]')?.textContent).toBe("/home/dev/.persona");
    expect(host.textContent).toContain("Default");
    expect(input()?.value).toBe("");
    expect(btnByText("Save")?.disabled).toBe(true);
    expect(btnByText("Reset to default")?.disabled).toBe(true);
    expect(host.querySelector('[data-testid="work-dir-pending"]')).toBeNull();

    // Save custom path.
    await act(async () => {
      setInputValue(input()!, "/srv/persona-work");
    });
    await act(async () => {
      btnByText("Save")!.click();
    });
    await flush();

    expect(requests[1]).toEqual({
      method: "PUT",
      url: "/api/v1/machines/dev-box/work-dir",
      body: { path: "/srv/persona-work" },
      manager: "mgr-b",
    });
    expect(host.querySelector('[data-testid="work-dir-pending"]')?.textContent).toContain("/srv/persona-work");
    expect(host.querySelector('[data-testid="work-dir-pending"]')?.textContent).toContain("not moved automatically");
    expect(btnByText("Reset to default")?.disabled).toBe(false);

    // Reset to default sends empty path string.
    await act(async () => {
      btnByText("Reset to default")!.click();
    });
    await flush();
    expect(requests[2]).toEqual({
      method: "PUT",
      url: "/api/v1/machines/dev-box/work-dir",
      body: { path: "" },
      manager: "mgr-b",
    });
    expect(host.querySelector('[data-testid="work-dir-pending"]')?.textContent).toContain("/home/dev/.persona");
    expect(input()?.value).toBe("");
    expect(btnByText("Save")?.disabled).toBe(true);
    expect(mocks.toast).toHaveBeenCalledTimes(2);
  });

  it("keeps Save disabled for an unchanged custom setting until edited to a different path", async () => {
    vi.stubGlobal("fetch", vi.fn(() =>
      Promise.resolve(json({ effective: "/srv/persona-work", pending: "", source: "setting", error_code: "" })),
    ));

    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online />));
    await flush();

    expect(input()?.value).toBe("/srv/persona-work");
    expect(btnByText("Save")?.disabled).toBe(true);

    await act(async () => {
      setInputValue(input()!, "/srv/persona-work");
    });
    expect(btnByText("Save")?.disabled).toBe(true);

    await act(async () => {
      setInputValue(input()!, "/srv/persona-work-2");
    });
    expect(btnByText("Save")?.disabled).toBe(false);
  });

  it("distinguishes 503 assistant_offline and 404 unknown_machine from computer-offline and outdated-node errors", async () => {
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({ code: "assistant_offline", error: "manager down" }, 503))));
    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online />));
    await flush();
    expect(host.textContent).toContain(t("lib-api.manager_offline"));
    expect(host.textContent).not.toContain("Dev Box is offline");

    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({ code: "unknown_machine", error: "no such machine" }, 404))));
    act(() => root.render(<WorkDirSetting machineID="other-box" machineName="Other Box" online />));
    await flush();
    expect(host.textContent).toContain("Other Box could not be found on the server");
    expect(host.textContent).not.toContain("Update Persona");
  });

  it("disables controls and skips fetching when offline", async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal("fetch", fetchSpy);

    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online={false} />));
    await flush();

    expect(fetchSpy).not.toHaveBeenCalled();
    expect(input()?.disabled).toBe(true);
    expect(btnByText("Save")?.disabled).toBe(true);
    expect(btnByText("Reset to default")?.disabled).toBe(true);
    expect(host.querySelector('[data-testid="work-dir-disabled-reason"]')?.textContent).toContain("Dev Box is offline");
  });

  it.each([
    { status: 409, code: "node_outdated" },
    { status: 404, code: "" },
    { status: 405, code: "" },
    { status: 501, code: "" },
  ])("handles unsupported node/hub response ($status $code) gracefully", async ({ status, code }) => {
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json(code ? { code, error: "unsupported" } : { error: "unsupported" }, status))));

    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online />));
    await flush();

    expect(input()?.disabled).toBe(true);
    expect(btnByText("Save")?.disabled).toBe(true);
    expect(btnByText("Reset to default")?.disabled).toBe(true);
    expect(host.querySelector('[data-testid="work-dir-disabled-reason"]')?.textContent).toContain("Update Persona on this computer");
  });

  it("shows read-only state for PERSONA_WORK_DIR environment override", async () => {
    vi.stubGlobal("fetch", vi.fn(() =>
      Promise.resolve(json({ effective: "/opt/persona-work", pending: "", source: "environment", error_code: "" })),
    ));

    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online />));
    await flush();

    expect(host.textContent).toContain("Environment override");
    expect(host.querySelector('[data-testid="work-dir-effective"]')?.textContent).toBe("/opt/persona-work");
    expect(input()?.disabled).toBe(true);
    expect(btnByText("Save")?.disabled).toBe(true);
    expect(btnByText("Reset to default")?.disabled).toBe(true);
    expect(host.querySelector('[data-testid="work-dir-disabled-reason"]')?.textContent).toContain("PERSONA_WORK_DIR");
  });

  it("shows degraded startup alert and allows remote reset recovery", async () => {
    let resetDone = false;
    vi.stubGlobal("fetch", vi.fn((_url: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "PUT") {
        resetDone = true;
        return Promise.resolve(json({ effective: "", pending: "/home/dev/.persona", source: "setting", error_code: "not_found" }));
      }
      return Promise.resolve(json({
        effective: "",
        pending: resetDone ? "/home/dev/.persona" : "",
        source: "setting",
        error_code: "not_found",
      }));
    }));

    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online />));
    await flush();

    expect(host.textContent).toContain("Needs attention");
    expect(host.querySelector('[data-testid="work-dir-degraded"]')?.textContent).toContain("does not exist");
    expect(host.querySelector('[data-testid="work-dir-effective"]')?.textContent).toContain("Unavailable");
    expect(btnByText("Reset to default")?.disabled).toBe(false);

    await act(async () => {
      btnByText("Reset to default")!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="work-dir-pending"]')?.textContent).toContain("/home/dev/.persona");
  });

  it("disables controls on 403 read_only credentials", async () => {
    vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(json({ code: "read_only", error: "denied" }, 403))));

    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online />));
    await flush();

    expect(input()?.disabled).toBe(true);
    expect(btnByText("Save")?.disabled).toBe(true);
    expect(host.querySelector('[data-testid="work-dir-disabled-reason"]')?.textContent).toContain("full access");
  });

  it("shows Retry on 504 deadline timeout and recovers on retry", async () => {
    let calls = 0;
    vi.stubGlobal("fetch", vi.fn(() => {
      calls += 1;
      if (calls === 1) return Promise.resolve(json({ code: "deadline", error: "timeout" }, 504));
      return Promise.resolve(json({ effective: "/home/dev/.persona", pending: "", source: "default", error_code: "" }));
    }));

    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online />));
    await flush();

    expect(host.textContent).toContain("did not respond in time");
    await act(async () => {
      btnByText(t("app.retry"))!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="work-dir-effective"]')?.textContent).toBe("/home/dev/.persona");
  });

  it.each([
    ["env_override", "PERSONA_WORK_DIR"],
    ["unc_not_allowed", "UNC"],
    ["invalid_path", "local absolute folder path"],
    ["not_found", "does not exist"],
    ["not_directory", "not a folder"],
    ["not_empty", "not empty"],
    ["invalid_config", "could not be read"],
    ["write_failed", "Could not save"],
  ])("maps structured error code %s to a localized user message", async (code, expectedSubstring) => {
    vi.stubGlobal("fetch", vi.fn((_url: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "PUT") {
        return Promise.resolve(json({ code, error: "raw-server-msg" }, 400));
      }
      return Promise.resolve(json({ effective: "/home/dev/.persona", pending: "", source: "default", error_code: "" }));
    }));

    act(() => root.render(<WorkDirSetting machineID="dev-box" machineName="Dev Box" online />));
    await flush();
    await act(async () => {
      setInputValue(input()!, "/srv/candidate");
    });
    await act(async () => {
      btnByText("Save")!.click();
    });
    await flush();

    expect(host.querySelector('[data-testid="work-dir-save-error"]')?.textContent).toContain(expectedSubstring);
    expect(input()?.getAttribute("aria-invalid")).toBe("true");
  });

  it("stays hidden in MachineDetail by default and renders collapsed under Advanced when placement is enabled", async () => {
    const workDirCalls: string[] = [];
    vi.stubGlobal("fetch", vi.fn((inputUrl: RequestInfo | URL) => {
      const url = String(inputUrl);
      if (url.includes("/work-dir")) {
        workDirCalls.push(url);
        return Promise.resolve(json({ effective: "/home/dev/.persona", pending: "", source: "default", error_code: "" }));
      }
      if (url.includes("/launchers")) return Promise.resolve(json({ launchers: [] }));
      if (url.includes("/persona-session-filter")) return Promise.resolve(json({ on: false, source: "default" }));
      return Promise.resolve(json({}));
    }));

    history.replaceState(null, "", "/machines/dev-box/management");
    act(() => root.render(<MachineDetail mid="dev-box" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    // Hidden by default when placement is not enabled.
    expect(host.querySelector('[data-ui-placement="core/devices.work-dir"]')).toBeNull();
    expect(btnByText("Advanced")).toBeUndefined();
    expect(workDirCalls).toEqual([]);

    // Enable the core/devices.work-dir placement and re-render.
    mocks.publicPlacements = placedEntries({ "core/devices.work-dir": "pinned" });
    act(() => root.render(<MachineDetail mid="dev-box" subview="management" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector('[data-ui-placement="core/devices.work-dir"]')).not.toBeNull();
    const advancedBtn = btnByText("Advanced");
    expect(advancedBtn).toBeDefined();
    expect(advancedBtn?.getAttribute("aria-expanded")).toBe("false");
    expect(workDirCalls).toEqual([]);
    expect(host.querySelector('[data-testid="work-dir-setting"]')).toBeNull();

    await act(async () => {
      advancedBtn!.click();
    });
    await flush();

    expect(advancedBtn?.getAttribute("aria-expanded")).toBe("true");
    expect(workDirCalls).toEqual(["/api/v1/machines/dev-box/work-dir"]);
    expect(host.querySelector('[data-testid="work-dir-setting"]')).not.toBeNull();
  });
});
