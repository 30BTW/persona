// @vitest-environment jsdom
// Unified Model Providers + Managed Execution Channels in Settings › Models › Connections (#49236):
// - Merges managed channels directly into the ModelProviders list without a standalone Shared model gateways card.
// - Hides duplicate read-only channel alias rows (`l.channel`) when their channel is loaded.
// - Opens ChannelEditor directly from row click, `?launcher=<alias>`, paste `editWith`, and `openExecutionChannel`.
// - Syncs both launchers and channels after save/delete/refresh/rollback, shows collapsible rollback history only when
//   non-empty, preserves native sign-in health, and degrades cleanly on older hubs (404 /execution/channels).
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

const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("./ProviderImport", () => ({ ProviderImport: () => null }));

import { initI18n, t } from "../../i18n";
import type { ChannelCatalogView } from "../../lib/execution";
import { getState, reset } from "../../lib/store";
import { openExecutionChannel } from "./ExecutionChannelsCard";
import { Models } from "./ModelProviders";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Call = { method: string; url: string; body?: Record<string, unknown> };
const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

let host: HTMLDivElement;
let root: Root;
let calls: Call[];
let launchers: Record<string, unknown>[];
let channelView: ChannelCatalogView | null;
let channelsStatus: number;
let healthRecords: Record<string, unknown>[];

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};
const testId = <T extends Element = HTMLElement>(id: string) => document.querySelector<T>(`[data-testid="${id}"]`);
const click = async (el: HTMLElement | null) => {
  expect(el).not.toBeNull();
  await act(async () => el!.click());
  await flush();
};

beforeEach(async () => {
  await initI18n("en");
  toast.mockClear();
  reset();
  Object.assign(getState(), {
    loaded: true,
    features: ["builtin_presets", "launcher_scope"],
    machines: [
      { id: "m1", name: "MacBook", online: true },
      { id: "m2", name: "WorkBox", online: true },
    ],
  });
  calls = [];
  channelsStatus = 200;
  launchers = [
    { name: "own", display_name: "Own Provider", source: "persona", kind: "launcher", agent: "claude", model: "claude-sonnet", base_url: "https://own.example" },
    { name: "gw-claude", display_name: "Claude Code · Team gateway", source: "persona", kind: "launcher", agent: "claude", base_url: "https://gw.example", channel: "gw" },
    { name: "gw-codex", display_name: "Codex · Team gateway", source: "persona", kind: "launcher", agent: "codex", base_url: "https://gw.example", channel: "gw" },
  ];
  channelView = {
    revision: 5,
    channels: [
      {
        name: "gw",
        display_name: "Team gateway",
        base_url: "https://gw.example",
        endpoints: [{ protocol: "anthropic_messages" }, { protocol: "openai_responses" }],
        has_key: true,
        share: "all",
        models: [{ canonical: "claude-opus-5-5" }],
      },
    ],
    rollbacks: [],
  };
  healthRecords = [];

  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ method, url, body });
      const clean = url.replace(/^.*\/api\/v1/, "").split("?")[0]!;
      if (method === "GET" && clean === "/launchers") return json({ launchers, sync: [] });
      if (method === "GET" && clean === "/launchers/presets") return json({ presets: [] });
      if (method === "GET" && clean === "/execution/channels") {
        return channelsStatus === 200 && channelView ? json(channelView) : json({ error: "not found" }, channelsStatus);
      }
      if (method === "GET" && clean === "/execution/health") return json({ records: healthRecords });
      if (method === "GET" && (clean === "/extensions" || clean === "/plugins")) {
        return json({ extensions: [{ id: "ext-gw", manager: "mgr-a", enabled: true, status: "running" }] });
      }
      if (method === "PUT" && clean.startsWith("/execution/channels/")) return json({ ok: true, revision: 6 });
      if (method === "DELETE" && clean.startsWith("/execution/channels/")) return json({ ok: true, revision: 6 });
      if (method === "POST" && clean.endsWith("/refresh-models")) return json({ ok: true, revision: 6 });
      if (method === "POST" && clean.endsWith("/sync-extension")) return json({ ok: true, revision: 6, health_state: "live" });
      if (method === "POST" && clean.endsWith("/detach-extension")) return json({ ok: true, revision: 6 });
      if (method === "POST" && clean === "/execution/channels/rollback") return json({ ok: true, revision: 6 });
      return json({});
    }),
  );

  history.replaceState(null, "", "/settings?tab=models&view=connections");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  reset();
  history.replaceState(null, "", "/settings");
  vi.unstubAllGlobals();
});

describe("ModelProviders unified channel integration", () => {
  it("merges managed channels into the provider list and hides duplicate read-only alias rows", async () => {
    healthRecords = [
      { machine: "m1", launcher: "gw", channel: "gw", channel_kind: "managed", state: "ok" },
      { machine: "m2", launcher: "claude", channel: "native:claude", channel_kind: "native", state: "not_logged_in", kind: "not_logged_in" },
    ];
    await act(async () => root.render(<Models />));
    await flush();

    // Preserves legacy #settings-execution-channels anchor on the unified managed providers group.
    expect(document.getElementById("settings-execution-channels")).not.toBeNull();
    // Renders unified channel row once, hides both gw-claude and gw-codex read-only aliases, keeps independent provider.
    const channelRow = host.querySelector('[data-channel="gw"]');
    expect(channelRow).not.toBeNull();
    expect(channelRow?.textContent).toContain("Team gateway");
    expect(channelRow?.textContent).toContain("gw.example");
    expect(channelRow?.textContent).toContain("Anthropic Messages");
    expect(channelRow?.textContent).toContain("OpenAI Responses");
    expect(host.querySelectorAll("[data-channel-alias]")).toHaveLength(0);
    expect(host.textContent).not.toContain("gw-claude");
    expect(host.textContent).not.toContain("gw-codex");
    expect(host.textContent).toContain("Own Provider");
    // Health pill rendered on channel row, native sign-in health preserved.
    expect(testId("channel-health-gw")?.textContent).toContain("MacBook");
    expect(host.querySelector('[data-native-channel="native:claude"]')?.textContent).toContain(t("execution.health_not_logged_in"));
    // No rollback disclosure when history is empty.
    expect(testId("channel-history-disclosure")).toBeNull();
  });

  it("opens ChannelEditor directly on row click and syncs both launchers and channels after save, refresh, and delete", async () => {
    await act(async () => root.render(<Models />));
    await flush();

    await click(testId("channel-edit-gw"));
    expect(document.querySelector("[data-channel-editor]")).not.toBeNull();
    expect(testId<HTMLInputElement>("channel-name")?.value).toBe("gw");

    const launchersBefore = calls.filter((c) => c.method === "GET" && c.url.includes("/launchers")).length;
    const channelsBefore = calls.filter((c) => c.method === "GET" && c.url.endsWith("/execution/channels")).length;
    await click(testId("channel-refresh-gw"));
    expect(calls.some((c) => c.method === "POST" && c.url.endsWith("/execution/channels/gw/refresh-models"))).toBe(true);
    expect(calls.filter((c) => c.method === "GET" && c.url.includes("/launchers")).length).toBeGreaterThan(launchersBefore);
    expect(calls.filter((c) => c.method === "GET" && c.url.endsWith("/execution/channels")).length).toBeGreaterThan(channelsBefore);

    await click(testId("channel-delete-gw"));
    await click(testId("channel-delete-confirm-gw"));
    expect(calls.some((c) => c.method === "DELETE" && c.url.includes("/execution/channels/gw?revision=5"))).toBe(true);
  });

  it("redirects ?launcher=<alias> deep links and openExecutionChannel straight to ChannelEditor", async () => {
    history.replaceState(null, "", "/settings?tab=models&launcher=gw-claude");
    await act(async () => root.render(<Models />));
    await flush();

    expect(document.querySelector("[data-channel-editor]")).not.toBeNull();
    expect(testId<HTMLInputElement>("channel-name")?.value).toBe("gw");

    // Closing cleans the URL and openExecutionChannel re-opens the editor.
    await click([...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.trim() === t("common.cancel"))!);
    expect(document.querySelector("[data-channel-editor]")).toBeNull();
    expect(location.search).not.toContain("launcher=");

    await act(async () => openExecutionChannel("gw"));
    await flush();
    expect(document.querySelector("[data-channel-editor]")).not.toBeNull();
    expect(testId<HTMLInputElement>("channel-name")?.value).toBe("gw");
  });

  it("shows collapsible rollback history when rollbacks exist and supports undo/rollback", async () => {
    channelView!.rollbacks = [
      { revision: 4, at: "2026-12-28T00:00:00Z", action: "save", channel: "gw", channels: ["gw"] },
      { revision: 3, at: "2026-12-27T00:00:00Z", action: "delete", channel: "old", channels: ["old"] },
    ];
    await act(async () => root.render(<Models />));
    await flush();

    const historyBox = testId("channel-history-disclosure")!;
    expect(historyBox).not.toBeNull();
    const toggle = historyBox.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    await click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    await click(testId("channel-rollback-4"));
    expect(calls.some((c) => c.method === "POST" && c.url.endsWith("/execution/channels/rollback") && c.body?.revision === 4)).toBe(true);
    await click(testId("channel-undo"));
    expect(calls.some((c) => c.method === "POST" && c.url.endsWith("/execution/channels/rollback") && c.body?.revision === undefined)).toBe(true);
  });

  it("keeps degraded extension sync/detach/jump actions accessible inline and degrades silently on 404 hubs", async () => {
    channelView!.channels = [
      {
        name: "deg-gw",
        display_name: "Degraded Gateway",
        base_url: "https://deg.example",
        endpoints: [{ protocol: "anthropic_messages" }],
        has_key: true,
        share: "all",
        extension_source: {
          extension_id: "ext-gw",
          contribution_id: "main",
          mode: "live",
          health_state: "cached_degraded",
          degraded_reason: "extension_crashed",
          last_error: "exit 1",
        },
      },
    ];
    const onOpenIntegration = vi.fn();
    await act(async () => root.render(<Models manager="mgr-a" onOpenIntegration={onOpenIntegration} />));
    await flush();

    expect(host.querySelector('[data-extension-degraded="deg-gw"]')?.textContent).toContain("exit 1");
    await click(testId("channel-ext-open-deg-gw"));
    expect(onOpenIntegration).toHaveBeenCalledWith({
      scope: { kind: "owned", manager: "mgr-a" },
      view: { kind: "extension", id: "ext-gw" },
      filter: "all",
    });
    await click(testId("channel-ext-sync-deg-gw"));
    await click(testId("channel-ext-detach-deg-gw"));
    expect(calls.some((c) => c.method === "POST" && c.url.endsWith("/execution/channels/deg-gw/sync-extension"))).toBe(true);
    expect(calls.some((c) => c.method === "POST" && c.url.endsWith("/execution/channels/deg-gw/detach-extension"))).toBe(true);

    // Older hub returning 404 on /execution/channels falls back silently without hiding alias rows.
    act(() => root.unmount());
    root = createRoot(host);
    channelsStatus = 404;
    await act(async () => root.render(<Models />));
    await flush();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(host.querySelector('[data-channel-alias="gw"]')).not.toBeNull();
  });

  it("creates a unified multi-protocol channel directly from Add Provider > Custom gateway without a duplicate entry", async () => {
    await act(async () => root.render(<Models />));
    await flush();

    const addBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("settings.add_provider")))!;
    await click(addBtn);
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // No duplicate Shared model gateways pick entry; only unified Custom gateway.
    expect(testId("provider-pick-channel")).toBeNull();
    const pickCustom = testId("provider-pick-custom");
    expect(pickCustom).not.toBeNull();
    await click(pickCustom);
    expect(testId("wizard-channel-protocols")).not.toBeNull();

    // Select OpenAI Responses in addition to default Anthropic Messages, fill address + key, and save.
    await click(testId("wizard-endpoint-openai_responses"));
    const url = document.body.querySelector<HTMLInputElement>('input[inputmode="url"]')!;
    const key = document.body.querySelector<HTMLInputElement>('input[type="password"]')!;
    const setVal = (el: HTMLInputElement, value: string) =>
      act(() => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
        el.dispatchEvent(new Event("input", { bubbles: true }));
      });
    setVal(url, "https://shared.example.com");
    setVal(key, "sk-shared-123456");

    const nextBtn = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.trim() === t("settings-providerwizard.next"))!;
    await click(nextBtn);

    const launchersBefore = calls.filter((c) => c.method === "GET" && c.url.includes("/launchers")).length;
    const channelsBefore = calls.filter((c) => c.method === "GET" && c.url.endsWith("/execution/channels")).length;
    const saveBtn = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.trim() === t("common.save"))!;
    await click(saveBtn);

    const put = calls.find((c) => c.method === "PUT" && c.url.endsWith("/execution/channels/shared-example-com"));
    expect(put?.body).toMatchObject({
      name: "shared-example-com",
      base_url: "https://shared.example.com",
      api_key: "sk-shared-123456",
      share: "all",
      revision: 5,
      endpoints: [{ protocol: "anthropic_messages" }, { protocol: "openai_responses" }],
    });
    expect(calls.filter((c) => c.method === "GET" && c.url.includes("/launchers")).length).toBeGreaterThan(launchersBefore);
    expect(calls.filter((c) => c.method === "GET" && c.url.endsWith("/execution/channels")).length).toBeGreaterThan(channelsBefore);
  });
});
