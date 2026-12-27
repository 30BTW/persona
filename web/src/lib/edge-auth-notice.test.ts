// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { dropToastsSaying, toast } from "../ui/atoms";
import { reloadForSignIn } from "./edge-auth";
import {
  preserveAndReloadForSignIn,
  resetEdgeAuthNoticeForTests,
  watchEdgeAuthPreservation,
} from "./edge-auth-notice";
import {
  noteSignInRecovered,
  preserveForSignInReload,
  registerSignInPreserver,
  resetSignInPreservationForTests,
} from "./sign-in-preservation";

vi.mock("../ui/atoms", () => ({ toast: vi.fn(), dropToastsSaying: vi.fn() }));
vi.mock("./edge-auth", async (actual) => ({
  ...await actual<typeof import("./edge-auth")>(),
  reloadForSignIn: vi.fn(() => true),
}));

async function flushMicrotasks(turns = 10): Promise<void> {
  for (let i = 0; i < turns; i++) await Promise.resolve();
}

beforeEach(() => {
  resetSignInPreservationForTests();
  resetEdgeAuthNoticeForTests();
  vi.mocked(toast).mockClear();
  vi.mocked(dropToastsSaying).mockClear();
  vi.mocked(reloadForSignIn).mockClear();
});

describe("deferred sign-in notice", () => {
  it("uses one sticky non-destructive toast whose action continues after preservation", async () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    const stop = watchEdgeAuthPreservation();
    try {
      preserveForSignInReload();

      expect(toast).toHaveBeenCalledWith(t("app.edge_auth_required"), "info", expect.objectContaining({
        label: t("app.edge_auth_sign_in"),
        sticky: true,
      }));
      expect(reloadForSignIn).not.toHaveBeenCalled();

      const action = vi.mocked(toast).mock.calls[0][2]!;
      action.run();
      await expect.poll(() => vi.mocked(reloadForSignIn).mock.calls.length).toBe(1);
      expect(reloadForSignIn).toHaveBeenCalledWith(expect.any(Number), undefined, undefined, true);
    } finally {
      stop();
      unregister();
    }
  });

  it("does not stack repeat interceptions, and arms again after the connection recovers", () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    const stop = watchEdgeAuthPreservation();
    try {
      preserveForSignInReload();
      preserveForSignInReload();
      expect(toast).toHaveBeenCalledTimes(1);

      noteSignInRecovered();
      preserveForSignInReload();
      expect(toast).toHaveBeenCalledTimes(2);
    } finally {
      stop();
      unregister();
    }
  });

  it("arms a new interception generation after the toast is closed", () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    const stop = watchEdgeAuthPreservation();
    try {
      preserveForSignInReload();
      vi.mocked(toast).mock.calls[0][2]!.onClose?.();
      preserveForSignInReload();
      expect(toast).toHaveBeenCalledTimes(2);
    } finally {
      stop();
      unregister();
    }
  });

  it("drops the notice and invalidates its close callback on cleanup", () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    const stop = watchEdgeAuthPreservation();
    try {
      preserveForSignInReload();
      const action = vi.mocked(toast).mock.calls[0][2]!;
      stop();
      expect(dropToastsSaying).toHaveBeenCalledWith(t("app.edge_auth_required"));
      action.onClose?.();
      vi.mocked(toast).mockClear();
      preserveForSignInReload();
      expect(toast).not.toHaveBeenCalled();
    } finally {
      stop();
      unregister();
    }
  });

  it("does not reload when durable image persistence fails", async () => {
    const unregister = registerSignInPreserver({ hasWork: () => true, pending: async () => false });
    const stop = watchEdgeAuthPreservation();
    try {
      preserveForSignInReload();
      vi.mocked(toast).mock.calls[0][2]!.run();

      await expect.poll(() => vi.mocked(toast).mock.calls.some((call) => call[0] === t("app.edge_auth_save_failed"))).toBe(true);
      expect(reloadForSignIn).not.toHaveBeenCalled();
    } finally {
      stop();
      unregister();
    }
  });

  it("opens one sticky clickable sign-in toast when persona:edge-auth-expired fires and retires it on recovery", async () => {
    const stop = watchEdgeAuthPreservation();
    try {
      const firstEv = new CustomEvent("persona:edge-auth-expired", { cancelable: true });
      const secondEv = new CustomEvent("persona:edge-auth-expired", { cancelable: true });
      window.dispatchEvent(firstEv);
      window.dispatchEvent(secondEv);

      expect(firstEv.defaultPrevented).toBe(true);
      expect(secondEv.defaultPrevented).toBe(true);
      expect(toast).toHaveBeenCalledTimes(1);
      expect(toast).toHaveBeenCalledWith(t("app.edge_auth_required"), "info", expect.objectContaining({
        label: t("app.edge_auth_sign_in"),
        sticky: true,
      }));

      window.dispatchEvent(new CustomEvent("persona:edge-auth-recovered"));
      expect(dropToastsSaying).toHaveBeenCalledWith(t("app.edge_auth_required"));

      window.dispatchEvent(new CustomEvent("persona:edge-auth-expired", { cancelable: true }));
      expect(toast).toHaveBeenCalledTimes(2);
      vi.mocked(toast).mock.calls[1][2]!.run();
      await expect.poll(() => vi.mocked(reloadForSignIn).mock.calls.length).toBe(1);
      expect(reloadForSignIn).toHaveBeenCalledWith(expect.any(Number), undefined, undefined, true);
    } finally {
      stop();
    }
  });

  it("flushes once and awaits newly added unsent work before reloading when opened via persona:edge-auth-expired", async () => {
    const stop = watchEdgeAuthPreservation();
    let unregister: (() => void) | undefined;
    try {
      window.dispatchEvent(new CustomEvent("persona:edge-auth-expired", { cancelable: true }));
      expect(toast).toHaveBeenCalledTimes(1);

      const flush = vi.fn();
      let finishWrite!: (ok: boolean) => void;
      const write = new Promise<boolean>((resolve) => { finishWrite = resolve; });
      unregister = registerSignInPreserver({ flush, hasWork: () => true, pending: () => write });

      vi.mocked(toast).mock.calls[0][2]!.run();
      await flushMicrotasks();
      expect(flush).toHaveBeenCalledTimes(1);
      expect(reloadForSignIn).not.toHaveBeenCalled();

      finishWrite(true);
      await expect.poll(() => vi.mocked(reloadForSignIn).mock.calls.length).toBe(1);
      expect(reloadForSignIn).toHaveBeenCalledWith(expect.any(Number), undefined, undefined, true);
    } finally {
      stop();
      unregister?.();
    }
  });

  it("blocks reload on failure after persona:edge-auth-expired and succeeds when the re-offered action is retried", async () => {
    const stop = watchEdgeAuthPreservation();
    let unregister: (() => void) | undefined;
    try {
      window.dispatchEvent(new CustomEvent("persona:edge-auth-expired", { cancelable: true }));
      expect(toast).toHaveBeenCalledTimes(1);

      let shouldFail = true;
      unregister = registerSignInPreserver({ hasWork: () => true, pending: async () => !shouldFail });
      vi.mocked(toast).mock.calls[0][2]!.run();

      await expect.poll(() => vi.mocked(toast).mock.calls.some((call) => call[0] === t("app.edge_auth_save_failed"))).toBe(true);
      expect(reloadForSignIn).not.toHaveBeenCalled();
      const stickyCalls = vi.mocked(toast).mock.calls.filter((call) => call[0] === t("app.edge_auth_required"));
      expect(stickyCalls).toHaveLength(2);

      // Retry after transient persistence failure resolves.
      shouldFail = false;
      stickyCalls[1][2]!.run();
      await expect.poll(() => vi.mocked(reloadForSignIn).mock.calls.length).toBe(1);
      expect(reloadForSignIn).toHaveBeenCalledWith(expect.any(Number), undefined, undefined, true);
    } finally {
      stop();
      unregister?.();
    }
  });

  it("still blocks reload and shows save-failed toast when a concurrent preserveForSignInReload fires during a failing write", async () => {
    const stop = watchEdgeAuthPreservation();
    let unregister: (() => void) | undefined;
    try {
      let finishWrite!: (ok: boolean) => void;
      const write = new Promise<boolean>((resolve) => { finishWrite = resolve; });
      unregister = registerSignInPreserver({ hasWork: () => true, pending: () => write });
      preserveForSignInReload();

      vi.mocked(toast).mock.calls[0][2]!.run();
      // Background 302 bumps generation while the durable write is still in flight.
      expect(preserveForSignInReload()).toBe(false);

      finishWrite(false);
      await expect.poll(() => vi.mocked(toast).mock.calls.some((call) => call[0] === t("app.edge_auth_save_failed"))).toBe(true);
      await flushMicrotasks();
      expect(reloadForSignIn).not.toHaveBeenCalled();
    } finally {
      stop();
      unregister?.();
    }
  });

  it("coalesces concurrent double-clicks and cross-entry calls through the shared single-flight lock", async () => {
    const stop = watchEdgeAuthPreservation();
    let unregister: (() => void) | undefined;
    try {
      window.dispatchEvent(new CustomEvent("persona:edge-auth-expired", { cancelable: true }));
      const flush = vi.fn();
      let finishWrite!: (ok: boolean) => void;
      const write = new Promise<boolean>((resolve) => { finishWrite = resolve; });
      unregister = registerSignInPreserver({ flush, hasWork: () => true, pending: () => write });

      const action = vi.mocked(toast).mock.calls[0][2]!;
      action.run();
      action.run();
      // Concurrent invocation from the chat error notice entry point shares the same in-flight lock.
      void preserveAndReloadForSignIn({ fallbackReload: true });

      await flushMicrotasks();
      expect(flush).toHaveBeenCalledTimes(1);
      expect(reloadForSignIn).not.toHaveBeenCalled();

      finishWrite(true);
      await expect.poll(() => vi.mocked(reloadForSignIn).mock.calls.length).toBe(1);
      await flushMicrotasks();
      expect(reloadForSignIn).toHaveBeenCalledTimes(1);
    } finally {
      stop();
      unregister?.();
    }
  });

  it("skips reload when sign-in recovers while awaiting newly added work and releases the single-flight lock", async () => {
    const stop = watchEdgeAuthPreservation();
    let unregister: (() => void) | undefined;
    try {
      window.dispatchEvent(new CustomEvent("persona:edge-auth-expired", { cancelable: true }));

      let finishWrite!: (ok: boolean) => void;
      const write = new Promise<boolean>((resolve) => { finishWrite = resolve; });
      unregister = registerSignInPreserver({ hasWork: () => true, pending: () => write });

      vi.mocked(toast).mock.calls[0][2]!.run();
      noteSignInRecovered();
      finishWrite(true);
      await write;
      // Drain the full async chain (Promise.allSettled -> settlePreservation -> then -> catch -> finally) before stop().
      await flushMicrotasks();
      expect(reloadForSignIn).not.toHaveBeenCalled();

      // Confirm finally released the shared single-flight lock so a subsequent reload action proceeds immediately.
      unregister();
      unregister = undefined;
      void preserveAndReloadForSignIn();
      expect(reloadForSignIn).toHaveBeenCalledTimes(1);
    } finally {
      stop();
      unregister?.();
    }
  });
});
