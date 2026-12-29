// @vitest-environment jsdom
// Unified Custom gateway -> multi-protocol Channel (PUT /execution/channels/{name}) in ProviderWizard (#49267):
// - PickStep keeps a single Custom gateway entry (no duplicate Shared model gateways row).
// - When channelTarget is provided, Connect uses multi-select protocol checkboxes with per-protocol sub-URL & direct API
//   options, preserves automatic/manual connection test & model discovery (including auth auto-detection), maps checked
//   models and Claude Code tiers to ChannelRuntimeSettings, generates a collision-free channel name, and saves via
//   PUT /execution/channels/{name} with strict auth values ("", "api_key", "bearer").
// - When channelTarget is null (older hubs returning 404 on /execution/channels), Custom gateway degrades cleanly back
//   to the legacy single-engine POST /launchers flow.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("./ClaudeAPIWarning", () => ({
  useClaudeAPIWarning: () => ({ warning: "", ready: true, loaded: true }),
  ClaudeAPIWarning: () => null,
}));

import { initI18n, t } from "../../i18n";
import type { ChannelSaveTarget } from "../../lib/provider-channel";
import { resetReadiness } from "../../lib/readiness";
import { getState, reset } from "../../lib/store";
import { ProviderWizard } from "./ProviderWizard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Call = { method: string; path: string; body?: Record<string, unknown> };
let calls: Call[];
let discovered: Record<string, unknown>[];
let testReply: (body: Record<string, unknown>) => Record<string, unknown>;
let host: HTMLDivElement;
let root: Root;

const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const testId = <T extends HTMLElement = HTMLElement>(id: string) => document.body.querySelector<T>(`[data-testid="${id}"]`);
const button = (label: string) => {
  const buttons = [...document.body.querySelectorAll("button")];
  return buttons.find((b) => b.textContent?.trim() === label) ?? buttons.find((b) => b.textContent?.trim().startsWith(label));
};
const click = async (el: HTMLElement | null | undefined) => {
  expect(el).toBeTruthy();
  await act(async () => { el!.click(); });
  await flush();
};
const type = (el: HTMLInputElement | HTMLTextAreaElement, value: string) => {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  act(() => {
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};
const leave = (el: HTMLInputElement) => act(() => { el.focus(); el.blur(); });
const urlInput = () => document.body.querySelector<HTMLInputElement>('[data-provider-field="base_url"] input')!;
const keyInput = () => document.body.querySelector<HTMLInputElement>('input[type="password"]')!;
const fieldByLabel = (label: string) => {
  const lbl = [...document.body.querySelectorAll("label")].find((l) => l.textContent?.trim() === label);
  return lbl ? (document.getElementById(lbl.htmlFor) as HTMLInputElement | null) : null;
};

beforeEach(async () => {
  await initI18n("en");
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  toast.mockClear();
  reset();
  resetReadiness();
  Object.assign(getState(), {
    features: ["builtin_presets", "launcher_auto_name", "launcher_auth_auto", "launcher_secret_references", "launcher_import_parse"],
    machines: [{ id: "m1", name: "MacBook", online: true }],
  });
  calls = [];
  discovered = [
    { id: "claude-opus-5-5", context_window: 200000, efforts: ["low", "high"], default_effort: "high" },
    { id: "claude-sonnet-5-5" },
    { id: "claude-haiku-5-5" },
  ];
  testReply = (b) => ({ ok: true, ms: 95, model: b.model, ...(b.auth === "auto" ? { auth: "api_key" } : {}) });
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input).split("?")[0]!;
    const method = (init?.method ?? "GET").toUpperCase();
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ method, path, body });
    if (path.endsWith("/launchers/presets")) return json({ presets: [] });
    if (path.endsWith("/launchers/discover")) return json({ models: discovered });
    if (path.endsWith("/launchers/test")) return json(testReply(body ?? {}));
    if (path.endsWith("/assistant/readiness")) return json({ error: "not found" }, 404);
    if (method === "PUT" && path.includes("/execution/channels/")) {
      return json({ ok: true, revision: 6, channel: { name: body?.name, display_name: body?.display_name } });
    }
    if (method === "POST" && path.endsWith("/launchers")) {
      return json({ launcher: { name: body?.name || "legacy-gw", display_name: body?.display_name || "legacy-gw" } });
    }
    return json({});
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  reset();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

async function openWizard(channelTarget: ChannelSaveTarget | null) {
  const onSaved = vi.fn();
  const onClose = vi.fn();
  act(() => root.render(<ProviderWizard existing="new" onClose={onClose} onSaved={onSaved} channelTarget={channelTarget} />));
  await flush();
  return { onSaved, onClose };
}

describe("ProviderWizard unified multi-protocol custom gateway", () => {
  it("keeps a single Custom gateway entry, discovers/tests with auth auto-detection, and saves PUT /execution/channels/{name}", async () => {
    const { onSaved, onClose } = await openWizard({ revision: 5, existingNames: new Set(["team-relay"]) });

    // Only one custom gateway entry; no duplicate Shared model gateways row.
    expect(testId("provider-pick-channel")).toBeNull();
    expect(testId("provider-pick-custom")).not.toBeNull();
    expect(testId("provider-pick-custom")?.textContent).toContain(t("settings-providerwizard.custom_detail"));

    await click(testId("provider-pick-custom"));

    // Multi-protocol checkboxes replace the legacy 5-way single-engine radio group.
    expect(testId("wizard-channel-protocols")).not.toBeNull();
    expect(document.body.querySelector(`[role="radiogroup"][aria-label="${t("settings-providerwizard.kind")}"]`)).toBeNull();
    expect(testId<HTMLInputElement>("wizard-endpoint-anthropic_messages")?.checked).toBe(true);
    expect(testId<HTMLInputElement>("wizard-endpoint-openai_responses")?.checked).toBe(false);

    // Enable OpenAI Responses and set a per-protocol URL override + direct API toggle.
    await click(testId("wizard-endpoint-openai_responses"));
    await click(button(t("settings-providerwizard.endpoint_options")));
    type(testId<HTMLInputElement>("wizard-endpoint-url-openai_responses")!, "https://gw.example.com/v1");
    await click(testId("wizard-endpoint-api-anthropic_messages"));

    type(fieldByLabel(t("settings-providerwizard.display_name"))!, "Team Relay");
    type(urlInput(), "https://gw.example.com");
    leave(urlInput());
    type(keyInput(), "sk-channel-123456");

    // Automatic discovery + connection test runs and detects x-api-key -> stored as "api_key".
    await act(async () => { await vi.advanceTimersByTimeAsync(700); });
    await flush();
    expect(calls.find((c) => c.path.endsWith("/launchers/discover"))?.body).toMatchObject({
      base_url: "https://gw.example.com",
      api: "messages",
      agent: "claude",
      auth: "auto",
      api_key: "sk-channel-123456",
    });
    expect(calls.find((c) => c.path.endsWith("/launchers/test"))?.body).toMatchObject({
      api: "messages",
      auth: "auto",
      model: "claude-opus-5-5",
    });
    expect(document.body.textContent).toContain(t("settings-providerwizard.auth_found", { method: "x-api-key" }));

    // Next -> Choose models shows discovered models and Claude Code tiers.
    await click(button(t("settings-providerwizard.next")));
    expect(document.body.textContent).toContain(t("settings-providerwizard.tiers_title"));

    // Save writes PUT /execution/channels/team-relay-2 (avoiding collision with existing "team-relay").
    await click(button(t("common.save")));

    const put = calls.find((c) => c.method === "PUT" && c.path.includes("/execution/channels/"));
    expect(put).toBeDefined();
    expect(put!.path).toMatch(/\/api\/v1\/execution\/channels\/team-relay-2$/);
    expect(put!.body).toMatchObject({
      name: "team-relay-2",
      display_name: "Team Relay",
      base_url: "https://gw.example.com",
      api_key: "sk-channel-123456",
      auth: "api_key",
      share: "all",
      revision: 5,
      model_policy: { mode: "passthrough" },
      endpoints: [
        { protocol: "anthropic_messages", api: true },
        { protocol: "openai_responses", base_url: "https://gw.example.com/v1" },
      ],
      runtime_settings: [
        expect.objectContaining({
          runtime: "claude",
          model: "claude-opus-5-5",
          sonnet_model: "claude-sonnet-5-5",
          small_model: "claude-haiku-5-5",
        }),
      ],
    });
    expect(put!.body!.auth).not.toBe("x-api-key");
    expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/launchers"))).toBe(false);
    expect(onSaved).toHaveBeenCalledOnce();
    expect(onClose).toHaveBeenCalledOnce();
    expect(toast).toHaveBeenCalledWith(t("settings-providerwizard.added", { name: "Team Relay" }), "ok");
  });

  it("maps non-Anthropic protocol probes, supports custom startup ID + api_key_reference, and hides Claude tiers", async () => {
    discovered = [{ id: "gpt-5.4" }];
    await openWizard({ revision: 9, existingNames: new Set() });
    await click(testId("provider-pick-custom"));

    // Switch to OpenAI Responses only.
    await click(testId("wizard-endpoint-anthropic_messages"));
    await click(testId("wizard-endpoint-openai_responses"));

    // Auth option is not asked for OpenAI Responses-only gateways; startup ID stays editable under More options.
    await click(button(t("settings-providerwizard.more_options")));
    expect(document.body.querySelector(`[role="radiogroup"][aria-label="${t("settings-providerwizard.auth")}"]`)).toBeNull();
    type(fieldByLabel(t("settings-providerwizard.startup_id"))!, "my_codex_gw");

    type(urlInput(), "https://responses.example.com/v1");
    leave(urlInput());
    type(keyInput(), "sk-resp-123456");

    await click(button(t("settings-providerwizard.discover")));
    expect(calls.find((c) => c.path.endsWith("/launchers/discover"))?.body).toEqual({
      base_url: "https://responses.example.com/v1",
      api: "responses",
      agent: "codex",
      api_key: "sk-resp-123456",
    });

    // Switch key to secret reference before saving.
    const refSwitch = [...document.body.querySelectorAll<HTMLButtonElement>('button[role="switch"]')][0]!;
    await click(refSwitch);
    const refInput = document.body.querySelector<HTMLInputElement>('[data-provider-field="api_key"] input')!;
    type(refInput, "op://vault/codex/key");

    await click(button(t("settings-providerwizard.next")));
    expect(document.body.textContent).not.toContain(t("settings-providerwizard.tiers_title"));

    await click(button(t("common.save")));
    const put = calls.find((c) => c.method === "PUT" && c.path.endsWith("/execution/channels/my_codex_gw"));
    expect(put?.body).toMatchObject({
      name: "my_codex_gw",
      base_url: "https://responses.example.com/v1",
      api_key_reference: "op://vault/codex/key",
      share: "all",
      revision: 9,
      endpoints: [{ protocol: "openai_responses" }],
      models: [{ canonical: "gpt-5.4" }],
    });
    expect(put?.body).not.toHaveProperty("api_key");
    expect(put?.body).not.toHaveProperty("auth");
    expect(put?.body).not.toHaveProperty("runtime_settings");
  });

  it("supports pasting a configuration draft in channel mode and infers matching protocol + direct API", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0]!;
      const method = (init?.method ?? "GET").toUpperCase();
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ method, path, body });
      if (path.endsWith("/launchers/presets")) return json({ presets: [] });
      if (path.endsWith("/launchers/import/parse")) {
        return json({
          format: "curl",
          notes: [],
          drafts: [
            {
              label: "Pasted Responses",
              provider: {
                kind: "api",
                api: "responses",
                base_url: "https://pasted.example.com/v1",
                api_key: "sk-pasted-123456",
                model: "gpt-5.4",
                models: [{ id: "gpt-5.4" }],
              },
            },
          ],
        });
      }
      if (path.endsWith("/launchers/discover")) return json({ models: [{ id: "gpt-5.4" }] });
      if (path.endsWith("/launchers/test")) return json({ ok: true, ms: 50, model: "gpt-5.4" });
      if (method === "PUT" && path.includes("/execution/channels/")) return json({ ok: true, revision: 12 });
      return json({});
    }));

    await openWizard({ revision: 11, existingNames: new Set() });
    await click(button(t("settings-providerwizard.paste_title")));
    const textarea = document.body.querySelector<HTMLTextAreaElement>("textarea")!;
    type(textarea, "curl https://pasted.example.com/v1/responses -H 'Authorization: Bearer sk-pasted-123456'");
    await act(async () => { await vi.advanceTimersByTimeAsync(700); });
    await flush();
    await click(button(t("settings-providerwizard.paste_continue")));

    expect(testId<HTMLInputElement>("wizard-endpoint-openai_responses")?.checked).toBe(true);
    expect(testId<HTMLInputElement>("wizard-endpoint-anthropic_messages")?.checked).toBe(false);
    expect(testId<HTMLInputElement>("wizard-endpoint-api-openai_responses")?.checked).toBe(true);

    await click(button(t("settings-providerwizard.next")));
    await click(button(t("common.save")));

    const put = calls.find((c) => c.method === "PUT" && c.path.endsWith("/execution/channels/pasted-example-com"));
    expect(put?.body).toMatchObject({
      name: "pasted-example-com",
      base_url: "https://pasted.example.com/v1",
      api_key: "sk-pasted-123456",
      share: "all",
      revision: 11,
      endpoints: [{ protocol: "openai_responses", api: true }],
      models: [{ canonical: "gpt-5.4" }],
    });
  });

  it("falls back cleanly to legacy single-engine POST /launchers when hub lacks /execution/channels", async () => {
    await openWizard(null);
    await click(testId("provider-pick-custom"));

    expect(testId("wizard-channel-protocols")).toBeNull();
    expect(document.body.querySelector(`[role="radiogroup"][aria-label="${t("settings-providerwizard.kind")}"]`)).not.toBeNull();

    type(urlInput(), "https://legacy.example.com");
    leave(urlInput());
    type(keyInput(), "sk-legacy-123456");
    await act(async () => { await vi.advanceTimersByTimeAsync(700); });
    await flush();

    await click(button(t("settings-providerwizard.next")));
    await click(button(t("common.save")));

    expect(calls.some((c) => c.method === "POST" && c.path.endsWith("/launchers"))).toBe(true);
    expect(calls.some((c) => c.method === "PUT" && c.path.includes("/execution/channels/"))).toBe(false);
  });
});
