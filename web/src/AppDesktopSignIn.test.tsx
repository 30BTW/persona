// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const authMock = vi.hoisted(() => ({ pair: vi.fn<(token: string) => Promise<void>>() }));
const bridge = vi.hoisted(() => {
  const mock = { takeHubSignIn: vi.fn<() => Promise<string | undefined>>(), forgetHubSignIn: vi.fn(async () => {}) };
  Object.assign(window, { personaDesktop: mock });
  return mock;
});

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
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

vi.mock("./lib/auth", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./lib/auth")>()),
  pair: authMock.pair,
}));

vi.mock("./views/Login", () => ({
  Login: ({ error = "" }: { error?: string; onDone?: () => void }) => (
    <div data-testid="login-stub">
      <input aria-label="login field" />
      <p role="alert">{error}</p>
    </div>
  ),
}));

import { ApiError, setToken } from "./lib/api";
import { t } from "./i18n";
import { App } from "./App";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async (times = 12) => {
  await act(async () => {
    for (let i = 0; i < times; i++) await Promise.resolve();
  });
};

beforeEach(() => {
  authMock.pair.mockReset();
  bridge.takeHubSignIn.mockReset();
  bridge.forgetHubSignIn.mockClear();
  localStorage.clear();
  history.replaceState(null, "", "/");
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response("{}", { headers: { "Content-Type": "application/json" } })),
  );
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const login = () => host.querySelector("[data-testid='login-stub']");

describe("sign-in handed over by the desktop app", () => {
  it("signs in without showing the sign-in page", async () => {
    let finish!: (token: string) => void;
    bridge.takeHubSignIn.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    authMock.pair.mockImplementation(async (token) => setToken(token));
    await act(async () => root.render(<App />));
    await flush();
    expect(login()).toBeNull();
    expect(host.textContent).toContain(t("app.joining"));
    await act(async () => finish("jd_handed_over"));
    await vi.waitFor(() => expect(authMock.pair).toHaveBeenCalledExactlyOnceWith("jd_handed_over"));
    await flush();
    expect(login()).toBeNull();
    expect(location.href).not.toContain("jd_");
  });

  it("shows the sign-in page when there is nothing to hand over", async () => {
    bridge.takeHubSignIn.mockResolvedValue(undefined);
    await act(async () => root.render(<App />));
    await vi.waitFor(() => expect(login()).not.toBeNull());
    expect(authMock.pair).not.toHaveBeenCalled();
    expect(login()!.querySelector("[role='alert']")!.textContent).toBe("");
  });

  it("forgets a rejected token and falls back to the sign-in page", async () => {
    bridge.takeHubSignIn.mockResolvedValue("jd_revoked");
    authMock.pair.mockRejectedValue(new ApiError(401, "Unauthorized", {}));
    await act(async () => root.render(<App />));
    await vi.waitFor(() => expect(login()).not.toBeNull());
    expect(bridge.forgetHubSignIn).toHaveBeenCalledExactlyOnceWith("jd_revoked");
  });
});
