// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import * as edgeAuth from "../../lib/edge-auth";
import { resetEdgeAuthNoticeForTests } from "../../lib/edge-auth-notice";
import {
  noteSignInRecovered,
  preserveForSignInReload,
  registerSignInPreserver,
  resetSignInPreservationForTests,
} from "../../lib/sign-in-preservation";
import * as atoms from "../../ui/atoms";
import { ItemsLoadErrorHint, ItemsLoadErrorNotice } from "./ItemsLoadErrorNotice";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

async function flushMicrotasks(turns = 10): Promise<void> {
  for (let i = 0; i < turns; i++) await Promise.resolve();
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  resetSignInPreservationForTests();
  resetEdgeAuthNoticeForTests();
  await initI18n();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetEdgeAuthNoticeForTests();
  resetSignInPreservationForTests();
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

  it("flushes once and waits for pending durable writes before reloading on Sign-in-again click", async () => {
    const onRetry = vi.fn();
    const flush = vi.fn();
    let finishWrite!: (ok: boolean) => void;
    const write = new Promise<boolean>((resolve) => { finishWrite = resolve; });
    const unregister = registerSignInPreserver({ flush, hasWork: () => true, pending: () => write });
    const reloadSpy = vi.spyOn(edgeAuth, "reloadForSignIn").mockReturnValue(true);

    try {
      act(() => root.render(<ItemsLoadErrorNotice error="" kind="edge_auth" onRetry={onRetry} />));

      const btn = host.querySelector<HTMLButtonElement>('[data-testid="chat-items-sign-in"]')!;
      act(() => btn.click());
      act(() => btn.click());
      await flushMicrotasks();
      expect(flush).toHaveBeenCalledTimes(1);
      expect(reloadSpy).not.toHaveBeenCalled();

      finishWrite(true);
      await expect.poll(() => reloadSpy.mock.calls.length).toBe(1);
      expect(reloadSpy).toHaveBeenCalledWith(expect.any(Number), undefined, undefined, true);
      expect(onRetry).not.toHaveBeenCalled();
    } finally {
      unregister();
    }
  });

  it("blocks reload on save failure and allows a retry click to reload once persistence succeeds", async () => {
    const onRetry = vi.fn();
    let shouldFail = true;
    const unregister = registerSignInPreserver({ hasWork: () => true, pending: async () => !shouldFail });
    const reloadSpy = vi.spyOn(edgeAuth, "reloadForSignIn").mockReturnValue(true);
    const toastSpy = vi.spyOn(atoms, "toast").mockImplementation(() => {});

    try {
      act(() => root.render(<ItemsLoadErrorHint canCompose error="" kind="edge_auth" onRetry={onRetry} />));

      const btn = host.querySelector<HTMLButtonElement>('[data-testid="chat-items-sign-in-inline"]')!;
      act(() => btn.click());
      await expect.poll(() => toastSpy.mock.calls.some((call) => call[0] === t("app.edge_auth_save_failed") && call[1] === "error")).toBe(true);
      expect(reloadSpy).not.toHaveBeenCalled();

      shouldFail = false;
      act(() => btn.click());
      await expect.poll(() => reloadSpy.mock.calls.length).toBe(1);
      expect(reloadSpy).toHaveBeenCalledWith(expect.any(Number), undefined, undefined, true);
    } finally {
      unregister();
    }
  });

  it("still blocks reload when a concurrent preserveForSignInReload runs during a failing write", async () => {
    const onRetry = vi.fn();
    let finishWrite!: (ok: boolean) => void;
    const write = new Promise<boolean>((resolve) => { finishWrite = resolve; });
    const unregister = registerSignInPreserver({ hasWork: () => true, pending: () => write });
    const reloadSpy = vi.spyOn(edgeAuth, "reloadForSignIn").mockReturnValue(true);
    const toastSpy = vi.spyOn(atoms, "toast").mockImplementation(() => {});

    try {
      act(() => root.render(<ItemsLoadErrorNotice error="" kind="edge_auth" onRetry={onRetry} />));

      act(() => host.querySelector<HTMLButtonElement>('[data-testid="chat-items-sign-in"]')!.click());
      expect(preserveForSignInReload()).toBe(false);

      finishWrite(false);
      await expect.poll(() => toastSpy.mock.calls.some((call) => call[0] === t("app.edge_auth_save_failed") && call[1] === "error")).toBe(true);
      await flushMicrotasks();
      expect(reloadSpy).not.toHaveBeenCalled();
    } finally {
      unregister();
    }
  });

  it("aborts reload when sign-in recovers while pending writes are finishing and releases the single-flight lock", async () => {
    const onRetry = vi.fn();
    let finishWrite!: (ok: boolean) => void;
    const write = new Promise<boolean>((resolve) => { finishWrite = resolve; });
    let unregister: (() => void) | undefined = registerSignInPreserver({ hasWork: () => true, pending: () => write });
    const reloadSpy = vi.spyOn(edgeAuth, "reloadForSignIn").mockReturnValue(true);

    try {
      act(() => root.render(<ItemsLoadErrorNotice error="" kind="edge_auth" onRetry={onRetry} />));

      const btn = host.querySelector<HTMLButtonElement>('[data-testid="chat-items-sign-in"]')!;
      act(() => btn.click());
      noteSignInRecovered();
      finishWrite(true);
      await write;
      // Drain the full async chain (Promise.allSettled -> settlePreservation -> then -> catch -> finally) before cleanup.
      await flushMicrotasks();
      expect(reloadSpy).not.toHaveBeenCalled();

      // Confirm finally released the shared single-flight lock so a subsequent click proceeds immediately.
      unregister();
      unregister = undefined;
      act(() => btn.click());
      expect(reloadSpy).toHaveBeenCalledTimes(1);
    } finally {
      unregister?.();
    }
  });
});
