// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import * as edgeAuth from "../../lib/edge-auth";
import { ItemsLoadErrorHint, ItemsLoadErrorNotice } from "./ItemsLoadErrorNotice";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("ItemsLoadErrorNotice and 5s slow-load notices", () => {
  it("renders non-blocking slow-load notice with cached-content marker and Retry callback", () => {
    const onRetry = vi.fn();
    act(() => root.render(<ItemsLoadErrorNotice error="" slow hasCachedContent onRetry={onRetry} />));

    const banner = host.querySelector('[data-testid="chat-slow-load-notice"]');
    expect(banner).not.toBeNull();
    expect(banner?.getAttribute("data-has-cached")).toBe("1");
    expect(banner?.textContent).toContain(t("chat-chatview.server_slow_retrying"));

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="chat-slow-load-retry"]')!;
    act(() => btn.click());
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it("renders slow-load empty hint with slow-server message and Retry when no cached content exists", () => {
    const onRetry = vi.fn();
    act(() => root.render(<ItemsLoadErrorHint canCompose error="" slow onRetry={onRetry} />));

    const empty = host.querySelector('[data-testid="chat-slow-load-empty"]');
    expect(empty).not.toBeNull();
    expect(empty?.textContent).toContain(t("chat-chatview.server_slow_retrying"));

    const btn = host.querySelector<HTMLButtonElement>('[data-testid="chat-slow-load-empty-retry"]')!;
    act(() => btn.click());
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it("renders clickable Sign-in-again action for structured edge_auth kind regardless of message text", () => {
    const onRetry = vi.fn();
    const onSignIn = vi.fn();

    act(() =>
      root.render(
        <>
          <ItemsLoadErrorNotice error="Custom gateway expiry text" kind="edge_auth" onRetry={onRetry} onSignIn={onSignIn} />
          <ItemsLoadErrorHint canCompose error="Custom gateway expiry text" kind="edge_auth" onRetry={onRetry} onSignIn={onSignIn} />
        </>,
      ),
    );

    const topBtn = host.querySelector<HTMLButtonElement>('[data-testid="chat-items-sign-in"]');
    const inlineBtn = host.querySelector<HTMLButtonElement>('[data-testid="chat-items-sign-in-inline"]');
    expect(topBtn).not.toBeNull();
    expect(inlineBtn).not.toBeNull();
    expect(topBtn?.textContent).toContain(t("chat-chatview.sign_in_expired_action"));
    expect(host.querySelector('[data-testid="chat-items-retry"]')).toBeNull();

    act(() => topBtn!.click());
    act(() => inlineBtn!.click());
    expect(onSignIn).toHaveBeenCalledTimes(2);
    expect(onRetry).not.toHaveBeenCalled();
  });

  it("bypasses the 60s reload guard and invokes reloadForSignIn when edge_auth Sign-in-again is clicked without custom onSignIn", () => {
    const onRetry = vi.fn();
    sessionStorage.setItem("persona.edge-reload", String(Date.now()));
    const reloadSpy = vi.spyOn(edgeAuth, "reloadForSignIn").mockReturnValue(true);

    act(() =>
      root.render(
        <>
          <ItemsLoadErrorNotice error="" kind="edge_auth" onRetry={onRetry} />
          <ItemsLoadErrorHint canCompose error="" kind="edge_auth" onRetry={onRetry} />
        </>,
      ),
    );

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="chat-items-sign-in"]')!.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="chat-items-sign-in-inline"]')!.click());
    expect(reloadSpy).toHaveBeenCalledTimes(2);
    expect(reloadSpy).toHaveBeenNthCalledWith(1, expect.any(Number), undefined, undefined, true);
    expect(reloadSpy).toHaveBeenNthCalledWith(2, expect.any(Number), undefined, undefined, true);
    expect(onRetry).not.toHaveBeenCalled();
  });
});
