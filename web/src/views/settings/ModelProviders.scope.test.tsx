// @vitest-environment jsdom
// ModelProviders list & detail simplification:
// 1. Managed provider rows omit redundant "Persona" and "pi too" pills, and the managed group omits the redundant footer.
// 2. LauncherDetailDialog hides the Devices KV row for default all-computer sync (and ordinary legacy_scope) providers,
//    while preserving it for providers that carry custom multi-machine isolation or per-machine keys.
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
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("./ProviderWizard", () => ({ ProviderWizard: () => null }));
vi.mock("./ProviderImport", () => ({ ProviderImport: () => null }));

const fixtures = vi.hoisted(() => ({
  list: [] as Record<string, unknown>[],
  byName: new Map<string, Record<string, unknown>>(),
}));

vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: (path: string) => {
    const clean = path.split("?")[0]!;
    if (clean === "/launchers") return Promise.resolve({ launchers: fixtures.list, sync: [] });
    if (clean.startsWith("/launchers/")) {
      const name = decodeURIComponent(clean.slice("/launchers/".length));
      const found = fixtures.byName.get(name);
      if (found) return Promise.resolve({ launcher: found });
    }
    return Promise.resolve({});
  },
}));

import { getState } from "../../lib/store";
import { LauncherDetailDialog, Models } from "./ModelProviders";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  fixtures.list = [];
  fixtures.byName.clear();
  Object.assign(getState(), {
    features: ["builtin_presets", "launcher_scope"],
    machines: [
      { id: "mbp", name: "MacBook", online: true },
      { id: "box", name: "WorkBox", online: true },
    ],
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  Object.assign(getState(), { machines: [] });
});

describe("ModelProviders simplified list and detail scope display", () => {
  it("omits the managed group footer and redundant Persona / pi-too pills on managed rows", async () => {
    fixtures.list = [
      {
        name: "glm",
        display_name: "智谱 GLM",
        source: "persona",
        kind: "launcher",
        agent: "claude",
        model: "glm-5",
        base_url: "https://open.example.cn",
        pi: true,
        share: "all",
        delivery: "on_demand",
        own_service: "use",
      },
      {
        name: "direct_api",
        display_name: "直连网关",
        source: "persona",
        kind: "api",
        api: "responses",
        model: "gpt-5",
        base_url: "https://api.example.com",
        pi: true,
        share: "all",
        delivery: "on_demand",
        own_service: "use",
      },
    ];

    act(() => root.render(<Models />));
    await flush();

    const text = host.textContent ?? "";
    expect(text).toContain("在 Persona 中添加的模型账号");
    expect(text).toContain("智谱 GLM");
    expect(text).toContain("直连网关");
    // Footer copy removed
    expect(text).not.toContain("Persona 服务器加密存储密钥");
    // Direct API pill stays; redundant "Persona" and "支持 pi" pills are removed from managed rows
    const rowButtons = [...host.querySelectorAll("button")].filter((b) => b.textContent?.includes("智谱 GLM") || b.textContent?.includes("直连网关"));
    expect(rowButtons).toHaveLength(2);
    for (const btn of rowButtons) {
      const pills = [...btn.querySelectorAll("span")].map((s) => s.textContent?.trim());
      expect(pills).not.toContain("Persona");
      expect(pills).not.toContain("支持 pi");
    }
    expect(rowButtons.find((b) => b.textContent?.includes("直连网关"))?.textContent).toContain("直接 API");
  });

  it("hides the Devices KV row in detail dialog for default all-computer sync and ordinary legacy providers", async () => {
    fixtures.byName.set("default-gw", {
      name: "default-gw",
      display_name: "默认供应商",
      source: "persona",
      kind: "launcher",
      agent: "claude",
      model: "m1",
      base_url: "https://gw.example.com",
      has_key: true,
      share: "all",
      delivery: "on_demand",
      own_service: "use",
    });
    fixtures.byName.set("legacy-gw", {
      name: "legacy-gw",
      display_name: "旧版供应商",
      source: "persona",
      kind: "launcher",
      agent: "claude",
      model: "m1",
      base_url: "https://legacy.example.com",
      has_key: true,
      share: "all",
      delivery: "push",
      own_service: "use",
      legacy_scope: true,
    });

    for (const name of ["default-gw", "legacy-gw"]) {
      act(() => root.render(<LauncherDetailDialog name={name} onClose={() => {}} onChanged={() => {}} onEdit={() => {}} />));
      await flush();
      const dialogText = document.body.querySelector('[role="dialog"]')?.textContent ?? "";
      expect(dialogText).toContain("https://");
      expect(dialogText).not.toContain("所有电脑 · 按需获取");
      expect(dialogText).not.toContain("所有电脑 · 每台本地保存");
      expect(dialogText).not.toContain("单台电脑的 Key");
    }
  });

  it("keeps the Devices and Machine Keys KV rows in detail dialog when non-default isolation is configured", async () => {
    fixtures.byName.set("scoped-gw", {
      name: "scoped-gw",
      display_name: "公司隔离网关",
      source: "persona",
      kind: "launcher",
      agent: "claude",
      model: "m1",
      base_url: "https://corp.example.com",
      has_key: true,
      share: "selected",
      scope_machines: ["box"],
      delivery: "on_demand",
      own_service: "skip",
      key_machines: ["box"],
    });

    act(() => root.render(<LauncherDetailDialog name="scoped-gw" onClose={() => {}} onChanged={() => {}} onEdit={() => {}} />));
    await flush();

    const dialogText = document.body.querySelector('[role="dialog"]')?.textContent ?? "";
    expect(dialogText).toContain("电脑");
    expect(dialogText).toContain("WorkBox · 按需获取");
    expect(dialogText).toContain("单独的 Key");
  });
});
