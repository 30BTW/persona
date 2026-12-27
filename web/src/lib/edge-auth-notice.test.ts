// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { dropToastsSaying, toast } from "../ui/atoms";
import { reloadForSignIn } from "./edge-auth";
import { resetEdgeAuthNoticeForTests, watchEdgeAuthPreservation } from "./edge-auth-notice";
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
    stop();
    unregister();
  });

  it("does not stack repeat interceptions, and arms again after the connection recovers", () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    const stop = watchEdgeAuthPreservation();
    preserveForSignInReload();
    preserveForSignInReload();
    expect(toast).toHaveBeenCalledTimes(1);

    noteSignInRecovered();
    preserveForSignInReload();
    expect(toast).toHaveBeenCalledTimes(2);
    stop();
    unregister();
  });

  it("arms a new interception generation after the toast is closed", () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    const stop = watchEdgeAuthPreservation();
    preserveForSignInReload();
    vi.mocked(toast).mock.calls[0][2]!.onClose?.();
    preserveForSignInReload();
    expect(toast).toHaveBeenCalledTimes(2);
    stop();
    unregister();
  });

  it("drops the notice and invalidates its close callback on cleanup", () => {
    const unregister = registerSignInPreserver({ hasWork: () => true });
    const stop = watchEdgeAuthPreservation();
    preserveForSignInReload();
    const action = vi.mocked(toast).mock.calls[0][2]!;
    stop();
    expect(dropToastsSaying).toHaveBeenCalledWith(t("app.edge_auth_required"));
    action.onClose?.();
    vi.mocked(toast).mockClear();
    preserveForSignInReload();
    expect(toast).not.toHaveBeenCalled();
    unregister();
  });

  it("does not reload when durable image persistence fails", async () => {
    const unregister = registerSignInPreserver({ hasWork: () => true, pending: async () => false });
    const stop = watchEdgeAuthPreservation();
    preserveForSignInReload();
    vi.mocked(toast).mock.calls[0][2]!.run();

    await expect.poll(() => vi.mocked(toast).mock.calls.some((call) => call[0] === t("app.edge_auth_save_failed"))).toBe(true);
    expect(reloadForSignIn).not.toHaveBeenCalled();
    stop();
    unregister();
  });

  it("opens one sticky clickable sign-in toast when persona:edge-auth-expired fires after guard suppression", async () => {
    const stop = watchEdgeAuthPreservation();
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

    vi.mocked(toast).mock.calls[0][2]!.run();
    await expect.poll(() => vi.mocked(reloadForSignIn).mock.calls.length).toBe(1);
    expect(reloadForSignIn).toHaveBeenCalledWith(expect.any(Number), undefined, undefined, true);
    stop();
  });
});
