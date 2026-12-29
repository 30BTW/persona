// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import enHubConnector from "../../i18n/locales/en/settings-hubconnector.json";
import jaHubConnector from "../../i18n/locales/ja/settings-hubconnector.json";
import zhHansHubConnector from "../../i18n/locales/zh-Hans/settings-hubconnector.json";
import { ApiError, errorText } from "../../lib/api";
import { LARKCLI_SEND_AS_USER_SCOPE, type ConnectorPrompt } from "../../lib/connectors";

const { login, toast } = vi.hoisted(() => ({ login: vi.fn(), toast: vi.fn() }));
vi.mock("../../lib/connectors", async (original) => ({
  ...(await original<typeof import("../../lib/connectors")>()), connectorLogin: login,
}));
vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()), toast,
}));
import { bindScopedAssistant, ownedAssistant } from "../../lib/scoped-assistant-api";
import { SignInSteps } from "./integrations/ConnectorSignIn";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = bindScopedAssistant(ownedAssistant("work"), { kind: "connector", id: "github" });
const larkClient = bindScopedAssistant(ownedAssistant("work"), { kind: "connector", id: "larkcli" });

beforeEach(() => {
  login.mockReset();
  toast.mockReset();
});

it("reports a failed first device-code request and allows retry", async () => {
  const failure = new ApiError(502, "context deadline exceeded", { code: "internal" });
  let reject!: (e: Error) => void;
  login.mockImplementationOnce(() => new Promise<ConnectorPrompt>((_, fail) => { reject = fail; }));
  login.mockResolvedValueOnce({ step: "device", kind: "device_code", user_code: "ABCD-1234", url: "https://github.com/login/device" });
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => root.render(<SignInSteps client={client} c={{ id: "github", name: "GitHub", status: "not_signed_in" }} reload={async () => {}} />));
    const start = host.querySelector("button")!;
    await act(async () => start.click());
    expect(start.disabled).toBe(true);
    await act(async () => reject(failure));
    expect(toast).toHaveBeenCalledWith(errorText(failure), "error");
    expect(start.disabled).toBe(false);
    await act(async () => start.click());
    expect(login.mock.calls).toEqual([["github", "", {}, client], ["github", "", {}, client]]);
    expect(host.textContent).toContain("ABCD-1234");
  } finally {
    act(() => root.unmount());
    host.remove();
  }
});

it("hides device-code open button for unsafe or single-slash URLs and opens safe https URLs", async () => {
  const openSpy = vi.spyOn(window, "open").mockImplementation(() => null);
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    for (const bad of ["javascript:alert(1)", "https:/admin", "https://@evil.example/login", "https://good.example\\@evil.example/login"]) {
      login.mockResolvedValueOnce({ step: "device", kind: "device_code", user_code: "SAFE-1111", url: bad });
      await act(async () => root.render(<SignInSteps client={client} c={{ id: "github", name: "GitHub", status: "not_signed_in" }} reload={async () => {}} />));
      const start = host.querySelector("button")!;
      await act(async () => start.click());
      expect(host.textContent).toContain("SAFE-1111");
      expect([...host.querySelectorAll("button")].some((b) => b.textContent?.includes("GitHub"))).toBe(false);
      await act(async () => root.render(null));
    }
    expect(openSpy).not.toHaveBeenCalled();

    login.mockResolvedValueOnce({ step: "device", kind: "device_code", user_code: "GOOD-2222", url: "https://github.com/login/device" });
    await act(async () => root.render(<SignInSteps client={client} c={{ id: "github", name: "GitHub", status: "not_signed_in" }} reload={async () => {}} />));
    const start = host.querySelector("button")!;
    await act(async () => start.click());
    const openBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("GitHub"))!;
    expect(openBtn).toBeTruthy();
    await act(async () => openBtn.click());
    expect(openSpy).toHaveBeenCalledWith("https://github.com/login/device", "_blank", "noopener,noreferrer");
  } finally {
    act(() => root.unmount());
    host.remove();
    openSpy.mockRestore();
  }
});

it("keeps larkcli sign-in read-only by default and sends allowlisted extra_scopes when opted in", async () => {
  login.mockResolvedValue({ step: "device", kind: "device_code", user_code: "READ-1", url: "https://accounts.feishu.cn/device?user_code=READ-1" });
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => root.render(
      <SignInSteps client={larkClient} c={{ id: "larkcli", name: "Lark · my messages", status: "not_signed_in" }} reload={async () => {}} />,
    ));
    const checkbox = host.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    expect(checkbox).not.toBeNull();
    expect(checkbox.checked).toBe(false);

    // Unchecked default sends empty values (ReadAsMeScopes only).
    const startBtn = host.querySelector<HTMLButtonElement>("button")!;
    await act(async () => startBtn.click());
    expect(login).toHaveBeenLastCalledWith("larkcli", "", {}, larkClient);

    // Remount fresh and opt in to sending as user.
    await act(async () => root.render(null));
    await act(async () => root.render(
      <SignInSteps client={larkClient} c={{ id: "larkcli", name: "Lark · my messages", status: "not_signed_in" }} reload={async () => {}} />,
    ));
    const optIn = host.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    await act(async () => optIn.click());
    expect(optIn.checked).toBe(true);
    await act(async () => host.querySelector<HTMLButtonElement>("button")!.click());
    expect(login).toHaveBeenLastCalledWith("larkcli", "", { extra_scopes: LARKCLI_SEND_AS_USER_SCOPE }, larkClient);
  } finally {
    act(() => root.unmount());
    host.remove();
  }
});

it("offers one-click incremental send-as-user authorization for signed-in larkcli and stops polling on missing scope error", async () => {
  vi.useFakeTimers();
  const openSpy = vi.spyOn(window, "open").mockImplementation(() => null);
  const reload = vi.fn(async () => {});
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    login
      .mockResolvedValueOnce({
        step: "device",
        kind: "device_code",
        user_code: "INC-1111",
        url: "https://accounts.feishu.cn/device?user_code=INC-1111",
        interval: 2,
      })
      .mockResolvedValueOnce({
        step: "device",
        kind: "device_code",
        user_code: "INC-1111",
        url: "https://accounts.feishu.cn/device?user_code=INC-1111",
        interval: 2,
        error: "lark-cli is missing permission: im:message:send_as_user",
        link: "https://open.feishu.cn/app/cli_example/auth",
      })
      .mockResolvedValueOnce({
        step: "device",
        kind: "device_code",
        user_code: "INC-2222",
        url: "https://accounts.feishu.cn/device?user_code=INC-2222",
        interval: 2,
      });

    await act(async () => root.render(
      <SignInSteps
        client={larkClient}
        c={{ id: "larkcli", name: "Lark · my messages", status: "ok", account: "Example User" }}
        startLabel={t("settings-hubconnector.sign_in_again")}
        startTone="quiet"
        reload={reload}
      />,
    ));

    const buttons = [...host.querySelectorAll<HTMLButtonElement>("button")];
    const incrementalBtn = buttons.find((b) => b.textContent?.includes(t("settings-hubconnector.larkcli_send_as_user_button")))!;
    expect(incrementalBtn).toBeTruthy();

    await act(async () => incrementalBtn.click());
    expect(login).toHaveBeenCalledWith("larkcli", "", { extra_scopes: LARKCLI_SEND_AS_USER_SCOPE }, larkClient);
    reload.mockClear();

    // First poll returns missing_permission for the same device code.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2100);
    });
    expect(login).toHaveBeenCalledTimes(2);
    expect(login).toHaveBeenLastCalledWith("larkcli", "device", {}, larkClient);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("im:message:send_as_user");

    // Polling must stop so the error is never overwritten by a stale restart message.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10000);
    });
    expect(login).toHaveBeenCalledTimes(2);

    // Platform permission link opens safely.
    const permBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("settings-hubconnector.open_platform_permissions")),
    )!;
    expect(permBtn).toBeTruthy();
    await act(async () => permBtn.click());
    expect(openSpy).toHaveBeenCalledWith("https://open.feishu.cn/app/cli_example/auth", "_blank", "noopener,noreferrer");

    // Restart preserves the incremental send_as_user scope request.
    const restartBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("settings-loginsteps.restart")),
    )!;
    await act(async () => restartBtn.click());
    expect(login).toHaveBeenCalledTimes(3);
    expect(login).toHaveBeenLastCalledWith("larkcli", "", { extra_scopes: LARKCLI_SEND_AS_USER_SCOPE }, larkClient);
    expect(host.textContent).toContain("INC-2222");
  } finally {
    act(() => root.unmount());
    host.remove();
    openSpy.mockRestore();
    vi.useRealTimers();
  }
});

it("keeps polling when a device-code flow rotates to a new user_code with an expiry notice", async () => {
  vi.useFakeTimers();
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    login
      .mockResolvedValueOnce({ step: "device", kind: "device_code", user_code: "OLD-1", url: "https://github.com/login/device", interval: 2 })
      .mockResolvedValueOnce({ step: "device", kind: "device_code", user_code: "NEW-2", url: "https://github.com/login/device", interval: 2, error: "Code expired, generated a new one" })
      .mockResolvedValueOnce({ done: true, account: "octocat" });

    await act(async () => root.render(
      <SignInSteps client={client} c={{ id: "github", name: "GitHub", status: "not_signed_in" }} reload={async () => {}} />,
    ));
    await act(async () => host.querySelector<HTMLButtonElement>("button")!.click());
    expect(host.textContent).toContain("OLD-1");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2100);
    });
    expect(host.textContent).toContain("NEW-2");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2100);
    });
    expect(login).toHaveBeenCalledTimes(3);
    expect(toast).toHaveBeenCalledWith(t("settings-hubconnector.signed_in", { name: "octocat" }), "ok");
  } finally {
    act(() => root.unmount());
    host.remove();
    vi.useRealTimers();
  }
});

it("ships trilingual copy for larkcli incremental sign-in keys", () => {
  for (const key of [
    "sign_in_again",
    "open_platform_permissions",
    "larkcli_send_as_user_toggle",
    "larkcli_send_as_user_button",
    "larkcli_send_as_user_hint",
  ] as const) {
    expect(enHubConnector[key].trim().length).toBeGreaterThan(0);
    expect(zhHansHubConnector[key].trim().length).toBeGreaterThan(0);
    expect(jaHubConnector[key].trim().length).toBeGreaterThan(0);
  }
});
