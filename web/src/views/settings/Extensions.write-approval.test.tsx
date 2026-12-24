// @vitest-environment jsdom
// Per-extension write-tool approval skip switch on the Extension detail page.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { HubExtensionDetail } from "../../lib/extensions";
import { resetManagerChoice } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { toast } from "../../ui/atoms";
import { IntegrationDetail } from "../../test/legacy-integration-detail";

vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  return { ...real, getState: () => ({ ...real.getState(), features: ["extensions"] }) };
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface RecordedRequest {
  url: string;
  method: string;
  body: unknown;
}

const ROSTER = {
  default: "assistant",
  managers: [{ id: "assistant", name: "Default", builtin: true, online: true }],
};

const OFFLINE_ROSTER = {
  default: "assistant",
  managers: [{ id: "assistant", name: "Default", builtin: true, online: false }],
};

const ok = (body: unknown) => ({
  ok: true,
  status: 200,
  text: async () => JSON.stringify(body),
  headers: new Headers(),
});

const fail = (status: number, code: string, message: string) => ({
  ok: false,
  status,
  text: async () => JSON.stringify({ code, error: message }),
  headers: new Headers(),
});

const flush = async () => {
  for (let i = 0; i < 12; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let host: HTMLDivElement;
let root: Root;
let requests: RecordedRequest[];
let counter = 0;

function makeDetail(overrides: Partial<HubExtensionDetail> = {}): HubExtensionDetail {
  counter += 1;
  return {
    id: `write-ext-${counter}`,
    name: "Write Tools Extension",
    kind: "assistant",
    source: "installed",
    status: "running",
    version: "1.0.0",
    enabled: true,
    origin: "market:official/write-ext",
    permissions: [],
    ...overrides,
  };
}

function writeApprovalSwitch(): HTMLButtonElement | null {
  return host.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-extensions.write_approval_skip")}"]`);
}

function dialogButton(dialog: Element, label: string): HTMLButtonElement {
  const found = [...dialog.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);
  if (!found) throw new Error(`Dialog button "${label}" not found`);
  return found;
}

beforeEach(() => {
  requests = [];
  vi.mocked(toast).mockReset();
  resetManagerChoice();
  setRoster(ROSTER);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  setRoster(null);
  resetManagerChoice();
});

describe("write-tool approval skip switch", () => {
  it("hides the switch when the extension has no eligible write tools", async () => {
    const detail = makeDetail({ skip_write_approval: undefined });
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.endsWith("/managers")) return ok(ROSTER);
      if (url.includes(`/${detail.id}/-/`)) return ok(detail);
      return fail(404, "not_found", "not found");
    }));

    act(() => root.render(<IntegrationDetail target={{ kind: "extension", id: detail.id, manager: "assistant" }} />));
    await flush();

    expect(writeApprovalSwitch()).toBeNull();
    expect(host.querySelector("[data-extension-write-approval]")).toBeNull();
  });

  it("shows confirmation when turning on, saves via PUT write-approval, and turns off without dialog", async () => {
    let current = makeDetail({ skip_write_approval: false });
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      requests.push({ url, method, body });
      if (url.endsWith("/managers")) return ok(ROSTER);
      if (method === "PUT" && url.includes(`/${current.id}/-/write-approval`)) {
        current = { ...current, skip_write_approval: Boolean((body as { skip?: boolean })?.skip) };
        return ok(current);
      }
      if (url.includes(`/${current.id}/-/`)) return ok(current);
      return fail(404, "not_found", "not found");
    }));

    act(() => root.render(<IntegrationDetail target={{ kind: "extension", id: current.id, manager: "assistant" }} />));
    await flush();

    const sw = writeApprovalSwitch();
    expect(sw).not.toBeNull();
    expect(sw!.getAttribute("aria-checked")).toBe("false");
    expect(sw!.disabled).toBe(false);
    expect(host.textContent).toContain(t("settings-extensions.write_approval_skip_hint"));

    // Turning on opens confirmation dialog before sending PUT.
    act(() => sw!.click());
    await flush();
    expect(requests.filter((r) => r.method === "PUT")).toHaveLength(0);
    const dialog = document.body.querySelector('[role="dialog"]');
    expect(dialog).not.toBeNull();
    expect(dialog!.textContent).toContain(t("settings-extensions.write_approval_confirm_body"));

    // Confirming sends PUT {"skip": true} and shows ok toast.
    act(() => dialogButton(dialog!, t("settings-extensions.write_approval_confirm_action")).click());
    await flush();

    const putOn = requests.filter((r) => r.method === "PUT");
    expect(putOn).toHaveLength(1);
    expect(putOn[0].url).toContain(`/extensions/${current.id}/-/write-approval`);
    expect(putOn[0].body).toEqual({ skip: true });
    expect(writeApprovalSwitch()!.getAttribute("aria-checked")).toBe("true");
    expect(toast).toHaveBeenCalledWith(t("settings-extensions.write_approval_on"), "ok");

    // Turning off sends PUT {"skip": false} directly.
    act(() => writeApprovalSwitch()!.click());
    await flush();

    const puts = requests.filter((r) => r.method === "PUT");
    expect(puts).toHaveLength(2);
    expect(puts[1].body).toEqual({ skip: false });
    expect(writeApprovalSwitch()!.getAttribute("aria-checked")).toBe("false");
    expect(toast).toHaveBeenCalledWith(t("settings-extensions.write_approval_off"), "ok");
  });

  it("keeps the switch off and shows an error toast when saving fails", async () => {
    const detail = makeDetail({ skip_write_approval: false });
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (url.endsWith("/managers")) return ok(ROSTER);
      if (init?.method === "PUT" && url.includes(`/${detail.id}/-/write-approval`)) {
        return fail(403, "forbidden", "read only device");
      }
      if (url.includes(`/${detail.id}/-/`)) return ok(detail);
      return fail(404, "not_found", "not found");
    }));

    act(() => root.render(<IntegrationDetail target={{ kind: "extension", id: detail.id, manager: "assistant" }} />));
    await flush();

    act(() => writeApprovalSwitch()!.click());
    await flush();
    const dialog = document.body.querySelector('[role="dialog"]')!;
    act(() => dialogButton(dialog, t("settings-extensions.write_approval_confirm_action")).click());
    await flush();

    expect(writeApprovalSwitch()!.getAttribute("aria-checked")).toBe("false");
    expect(toast).toHaveBeenCalledWith(
      expect.stringContaining("read only device"),
      "error",
    );
  });

  it("disables the switch when the manager is offline or the extension is read-only", async () => {
    setRoster(OFFLINE_ROSTER);
    const offlineDetail = makeDetail({ skip_write_approval: false });
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.endsWith("/managers")) return ok(OFFLINE_ROSTER);
      if (url.includes(`/${offlineDetail.id}/-/`)) return ok(offlineDetail);
      return fail(404, "not_found", "not found");
    }));

    act(() => root.render(<IntegrationDetail target={{ kind: "extension", id: offlineDetail.id, manager: "assistant" }} />));
    await flush();
    expect(writeApprovalSwitch()!.disabled).toBe(true);

    setRoster(ROSTER);
    const readOnlyDetail = makeDetail({ skip_write_approval: false, read_only: true });
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      if (url.endsWith("/managers")) return ok(ROSTER);
      if (url.includes(`/${readOnlyDetail.id}/-/`)) return ok(readOnlyDetail);
      return fail(404, "not_found", "not found");
    }));

    act(() => root.render(<IntegrationDetail target={{ kind: "extension", id: readOnlyDetail.id, manager: "assistant" }} />));
    await flush();
    expect(writeApprovalSwitch()!.disabled).toBe(true);
  });
});
