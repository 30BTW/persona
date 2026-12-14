// @vitest-environment jsdom
// The Lark bot's token source in the credentials disclosure: App Secret (unchanged) or an installed extension. The extension
// option is off with a hint while none is installed; "Test and switch" saves nothing on the page and takes the hub's answer;
// extension mode shows the provider and the last check; switching back needs an App Secret through "Verify and save".
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeishuBotStatus, TokenSourceSwitch } from "../../../lib/feishu-bot";
import { legacyDetailModel } from "./compat/legacy-catalog-adapter";

type Pending = { resolve: (s: FeishuBotStatus) => void; reject: (e: Error) => void };
const calls = vi.hoisted(() => ({
  status: [] as Pending[],
  update: [] as (Pending & { body: unknown })[],
  switch: [] as (Pending & { body: TokenSourceSwitch })[],
  test: [] as Pending[],
}));
const toastSpy = vi.hoisted(() => vi.fn());
vi.mock("../../../lib/channels", async (original) => ({
  ...(await original<typeof import("../../../lib/channels")>()),
  bindChannel: () => new Promise(() => {}),
  forgetChannels: () => {},
  channelDetail: async () => ({
    id: "feishu", name: "Feishu", kind: "im", source: "builtin", installed: true, enabled: true,
    state: "connected", capabilities: {}, bind: "fields", waiting: { answers: 0, asks: 0 },
  }),
}));
vi.mock("../../../lib/feishu-bot", async (original) => ({
  ...(await original<typeof import("../../../lib/feishu-bot")>()),
  botStatus: () => new Promise<FeishuBotStatus>((resolve, reject) => calls.status.push({ resolve, reject })),
  updateBot: (body: unknown) => new Promise<FeishuBotStatus>((resolve, reject) => calls.update.push({ resolve, reject, body })),
  switchTokenSource: (body: TokenSourceSwitch) => new Promise<FeishuBotStatus>((resolve, reject) => calls.switch.push({ resolve, reject, body })),
  testTokenSource: () => new Promise<FeishuBotStatus>((resolve, reject) => calls.test.push({ resolve, reject })),
  pairBot: () => new Promise<FeishuBotStatus>(() => {}),
}));
vi.mock("../../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../../ui/atoms")>()),
  toast: (...args: unknown[]) => toastSpy(...args),
}));
import { t } from "../../../i18n";
import { FeishuBotDetail } from "./FeishuBotSection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const PROVIDER = { id: "example-tokens/lark", name: "Example tokens", extension: "example-tokens" };

const saved = (over: Partial<FeishuBotStatus> = {}): FeishuBotStatus => ({
  enabled: true,
  app_id: "cli_saved",
  domain: "https://open.feishu.cn",
  has_secret: true,
  from_config: false,
  features: { main: true, cards: true, all_cards: false, pushes: false, sync: false, agents: false, reports: true, board: false },
  connected: true,
  owner: { name: "owner", paired_at: 1 },
  pairing: null,
  ...over,
});

const extensionMode = (over: Partial<FeishuBotStatus> = {}): FeishuBotStatus => saved({
  has_secret: true,
  configured: true,
  secret_stored: false,
  token_source: "extension",
  token_provider: PROVIDER.id,
  token_provider_name: PROVIDER.name,
  token_providers: [PROVIDER],
  token_status: { at: Math.floor(Date.now() / 1000) - 120, ok: true, call: "tenant" },
  ...over,
});

let host: HTMLDivElement;
let root: Root;

const manager = "assistant";
const target = { kind: "builtin", id: "feishu-bot", channelId: "feishu", connectorId: "larkcli", manager } as const;
const model = {
  ...legacyDetailModel({ kind: "service", id: target.id, manager }, true, () => {}, false),
  readConnectors: () => Promise.resolve([]),
};

async function open(status: FeishuBotStatus) {
  await act(async () => root.render(<FeishuBotDetail manager={manager} resourceKey={target.id} target={target} model={model} />));
  await act(async () => calls.status[0].resolve(status));
  await act(async () => host.querySelector<HTMLButtonElement>(`[data-disclosure-row="feishu-credentials"] button[aria-expanded]`)!.click());
}

const select = (label: string) => host.querySelector<HTMLSelectElement>(`select[aria-label="${label}"]`);
const input = (label: string) => host.querySelector<HTMLInputElement>(`input[aria-label="${label}"]`);
const button = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label);
const choose = (label: string, value: string) => act(async () => {
  const el = select(label)!;
  Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("change", { bubbles: true }));
});
const type = (label: string, value: string) => act(async () => {
  const el = input(label)!;
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
});
const extensionOption = () => select(t("settings-feishubot.token_source"))!.querySelector<HTMLOptionElement>('option[value="extension"]')!;

beforeEach(() => {
  calls.status.length = 0;
  calls.update.length = 0;
  calls.switch.length = 0;
  calls.test.length = 0;
  toastSpy.mockReset();
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ bindings: [] }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("Lark bot token source", () => {
  it("keeps the App Secret form of a hub from before, with the extension option off and a hint to install one", async () => {
    await open(saved());

    expect(select(t("settings-feishubot.token_source"))!.value).toBe("secret");
    expect(extensionOption().disabled).toBe(true);
    expect(host.textContent).toContain(t("settings-feishubot.token_source_no_provider"));
    expect(input("App Secret")).not.toBeNull();
    expect(button(t("settings-feishubot.verify_save"))).toBeDefined();
    expect(select(t("settings-feishubot.token_provider"))).toBeNull();

    // Secret mode saves as before: the PUT with the secret.
    await type("App Secret", "new-secret");
    await act(async () => button(t("settings-feishubot.verify_save"))!.click());
    expect(calls.update[0].body).toEqual({ app_id: "cli_saved", domain: "feishu", app_secret: "new-secret" });
    expect(calls.switch).toHaveLength(0);
  });

  it("offers the installed providers, hides the secret, and switches only on the hub's success", async () => {
    await open(saved({ token_source: "secret", token_providers: [PROVIDER] }));
    expect(extensionOption().disabled).toBe(false);
    expect(host.textContent).not.toContain(t("settings-feishubot.token_source_no_provider"));

    await choose(t("settings-feishubot.token_source"), "extension");
    expect(input("App Secret")).toBeNull();
    expect(button(t("settings-feishubot.verify_save"))).toBeUndefined();
    const picker = select(t("settings-feishubot.token_provider"))!;
    expect([...picker.options].map((o) => o.textContent)).toEqual([PROVIDER.name]);
    expect(host.textContent).toContain(t("settings-feishubot.token_extension_note"));

    await act(async () => button(t("settings-feishubot.token_test_switch"))!.click());
    expect(calls.switch).toHaveLength(1);
    expect(calls.switch[0].body).toEqual({ provider: PROVIDER.id, app_id: "cli_saved", domain: "feishu" });
    expect(calls.update).toHaveLength(0);

    await act(async () => calls.switch[0].resolve(extensionMode()));
    expect(toastSpy).toHaveBeenCalledWith(t("settings-feishubot.token_switched", { provider: PROVIDER.name }), "ok");
    expect(host.textContent).toContain(t("settings-feishubot.token_summary", { provider: PROVIDER.name }));
    expect(button(t("settings-feishubot.token_test_again"))).toBeDefined();
    expect(host.textContent).toContain(t("settings-feishubot.token_extension_secret_note"));
  });

  it("shows the hub's words when the test fails and stays on the App Secret", async () => {
    await open(saved({ token_source: "secret", token_providers: [PROVIDER] }));
    await choose(t("settings-feishubot.token_source"), "extension");
    await act(async () => button(t("settings-feishubot.token_test_switch"))!.click());
    await act(async () => calls.switch[0].reject(new Error("the extension refused: this app is not set up with it")));

    expect(host.querySelector('[role="alert"]')?.textContent).toContain("the extension refused: this app is not set up with it");
    expect(toastSpy).toHaveBeenCalledWith(expect.stringContaining("the extension refused"), "error");
    expect(calls.update).toHaveLength(0);
    // The status read after the failure (it records the failed test) still says App Secret: nothing switched.
    await act(async () => calls.status.at(-1)!.resolve(saved({ token_source: "secret", token_providers: [PROVIDER] })));
    expect(host.textContent).not.toContain(t("settings-feishubot.token_summary", { provider: PROVIDER.name }));
  });

  it("in extension mode shows the provider and the last check, tests again, and needs an App Secret to switch back", async () => {
    await open(extensionMode({ token_status: { at: Math.floor(Date.now() / 1000) - 60, ok: false, call: "endpoint", error: "the provider is not ready" } }));

    expect(select(t("settings-feishubot.token_source"))!.value).toBe("extension");
    expect(select(t("settings-feishubot.token_provider"))!.value).toBe(PROVIDER.id);
    expect(host.textContent).toContain(t("settings-feishubot.token_status"));
    expect(host.textContent).toContain("the provider is not ready");
    expect(host.textContent).toContain(t("settings-feishubot.token_status_failed", { when: "" }).trim());
    expect(input("App Secret")).toBeNull();
    // Pairing, tests and the chat features count the app as configured.
    expect(host.textContent).not.toContain(t("lib-feishu-bot.state_no_credentials"));

    // The app and its platform stay as they are while the extension supplies the tokens.
    expect(input("App ID")!.disabled).toBe(true);
    expect(select(t("settings-feishubot.platform"))!.disabled).toBe(true);
    expect(host.textContent).toContain(t("settings-feishubot.token_app_locked"));

    // "Test again" only tests: no switch, no app in the request.
    await act(async () => button(t("settings-feishubot.token_test_again"))!.click());
    expect(calls.test).toHaveLength(1);
    expect(calls.switch).toHaveLength(0);
    await act(async () => calls.test[0].resolve(extensionMode()));
    expect(toastSpy).toHaveBeenCalledWith(t("settings-feishubot.token_test_ok"), "ok");

    await choose(t("settings-feishubot.token_source"), "secret");
    expect(input("App ID")!.disabled).toBe(false);
    expect(input("App Secret")).not.toBeNull();
    expect(input("App Secret")!.placeholder).toBe(t("settings-feishubot.required")); // no secret is stored to keep
    expect(host.textContent).toContain(t("settings-feishubot.token_back_to_secret"));
    const save = () => button(t("settings-feishubot.verify_save"))!;
    expect(save().disabled).toBe(true);
    await type("App Secret", "back-to-secret");
    expect(save().disabled).toBe(false);
    await act(async () => save().click());
    expect(calls.update[0].body).toEqual({ app_id: "cli_saved", domain: "feishu", app_secret: "back-to-secret" });
  });

  it("says when the server's configuration still holds an App Secret that extension mode ignores", async () => {
    await open(extensionMode({ config_secret_ignored: true }));
    expect(host.textContent).toContain(t("settings-feishubot.token_config_secret_ignored"));
    expect(host.textContent).not.toContain(t("settings-feishubot.token_extension_secret_note"));
  });

  it("warns that switching to another App ID ends the pairing", async () => {
    await open(saved({ token_source: "secret", token_providers: [PROVIDER] }));
    await type("App ID", "cli_other");
    await choose(t("settings-feishubot.token_source"), "extension");
    expect(host.textContent).toContain(t("settings-feishubot.token_switch_unpairs"));
    await type("App ID", "cli_saved");
    expect(host.textContent).not.toContain(t("settings-feishubot.token_switch_unpairs"));
  });

  it("keeps extension mode selectable when its provider was uninstalled, so the status still shows", async () => {
    await open(extensionMode({ token_providers: [] }));
    expect(select(t("settings-feishubot.token_source"))!.value).toBe("extension");
    expect(extensionOption().disabled).toBe(false);
    expect([...select(t("settings-feishubot.token_provider"))!.options].map((o) => o.value)).toEqual([PROVIDER.id]);
  });
});
