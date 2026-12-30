// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setLinkRoutingPickerVisible } from "../lib/link-more";

const apiMock = vi.hoisted(() => vi.fn());
const openRemote = vi.hoisted(() => vi.fn());
const requestOpen = vi.hoisted(() => vi.fn());
const canShowPicker = vi.hoisted(() => vi.fn(() => true));

vi.mock("../lib/api", async (original) => ({
  ...(await original<typeof import("../lib/api")>()),
  api: (...args: unknown[]) => apiMock(...args),
}));
vi.mock("../lib/link-routing-execution", () => ({
  openRemoteLink: (...args: unknown[]) => openRemote(...args),
  fetchMachineBrowsers: vi.fn(),
}));
vi.mock("../lib/link-routing-picker-state", () => ({
  openLinkRoutingRequest: (...args: unknown[]) => requestOpen(...args),
  closeLinkRoutingRequest: vi.fn(),
  getLinkRoutingRequest: () => null,
  subscribeLinkRoutingRequest: () => () => undefined,
  canShowLinkRoutingPicker: () => canShowPicker(),
}));
vi.mock("../lib/ui-placements-client", () => ({
  usePublicUIPlacements: () => undefined,
}));
vi.mock("../views/link/link-routing-placements", () => ({
  LINK_ROUTING_CHOOSE_MACHINE: "core/link-routing.choose-machine",
  LINK_ROUTING_REMEMBER_RULE: "core/link-routing.remember-rule",
  projectLinkRouting: () => ({ showChooseMachine: true, showRememberRule: true }),
}));

import { Markdown } from "./Markdown";
import { getState } from "../lib/store";
import { getLinkRoutingConfig, loadLinkRoutingConfig, resetLinkRoutingStoreForTest } from "../lib/link-routing-store";
import { linkRoutingRuleID, type LinkRoutingConfig } from "../lib/link-routing-wire";
import { machineID } from "../lib/ids-wire";
import { linkRoutingBrowserID, linkRoutingProfileID } from "../lib/link-routing-wire";

const config: LinkRoutingConfig = {
  version: 1,
  revision: 2,
  default_action: "open_local",
  rules: [{
    id: linkRoutingRuleID("rule_test"),
    action: "open_machine",
    source_machine_id: machineID("m1"),
    target_machine_id: machineID("m2"),
    browser_id: linkRoutingBrowserID("chrome"),
    profile_id: linkRoutingProfileID("work"),
  }],
};

describe("Markdown link routing gestures", () => {
  let root: Root;
  let host: HTMLDivElement;
  let windowOpenSpy: ReturnType<typeof vi.spyOn> | undefined;
  const popupClose = vi.fn();
  const popupLocation = { href: "" };

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    resetLinkRoutingStoreForTest();
    apiMock.mockReset();
    openRemote.mockReset();
    requestOpen.mockReset();
    canShowPicker.mockReset();
    canShowPicker.mockReturnValue(true);
    setLinkRoutingPickerVisible(true);
    popupClose.mockReset();
    popupLocation.href = "";
    windowOpenSpy = vi.spyOn(window, "open").mockImplementation((() => {
      const popup = {
        closed: false,
        close() {
          popup.closed = true;
          popupClose();
        },
        location: popupLocation,
        opener: {},
      };
      return popup;
    }) as unknown as typeof window.open);
    Object.assign(getState(), {
      readOnlySession: false,
      machines: [{ id: "m1", name: "Source", online: true }, { id: "m2", name: "Target", online: true }],
    });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    windowOpenSpy?.mockRestore();
    windowOpenSpy = undefined;
    vi.unstubAllGlobals();
  });

  async function draw() {
    await act(async () => {
      root.render(<Markdown text="[Docs](https://example.com/docs)" mid="m1" sid="s1" />);
    });
    return host.querySelector<HTMLAnchorElement>("a")!;
  }

  it("opens the picker on Option-click with the real source machine and session", async () => {
    const link = await draw();
    const event = new MouseEvent("click", { altKey: true, bubbles: true, cancelable: true });
    expect(link.dispatchEvent(event)).toBe(false);
    await vi.waitFor(() => expect(requestOpen).toHaveBeenCalledTimes(1));
    const request = requestOpen.mock.calls[0][0];
    expect(request).toMatchObject({
      url: "https://example.com/docs",
      context: { sourceMachineId: "m1", sessionId: "s1", surface: "message", gesture: "option" },
    });
    // A visible picker must not flash an about:blank placeholder and must not carry one in the request.
    expect(windowOpenSpy).not.toHaveBeenCalled();
    expect(request.gesturePopup).toBeUndefined();

    // The in-dialog "open here" click is a fresh gesture and opens the target itself.
    request.openLocal?.();
    await vi.waitFor(() =>
      expect(windowOpenSpy).toHaveBeenCalledWith("https://example.com/docs", "_blank", "noopener,noreferrer"),
    );
  });

  it("closes the transient placeholder and publishes an ask request without it", async () => {
    apiMock.mockResolvedValue({ ...config, rules: [], default_action: "ask" });
    const link = await draw();
    const event = new MouseEvent("click", { bubbles: true, cancelable: true });
    expect(link.dispatchEvent(event)).toBe(false);
    // Left click creates the placeholder synchronously; the visible picker must close it before publishing.
    expect(windowOpenSpy).toHaveBeenCalledWith("about:blank", "_blank");
    await vi.waitFor(() => expect(requestOpen).toHaveBeenCalledTimes(1));
    expect(popupClose).toHaveBeenCalledTimes(1);
    const request = requestOpen.mock.calls[0][0];
    expect(request.gesturePopup).toBeUndefined();

    // "Open here" must not navigate the closed placeholder; it opens a fresh tab.
    popupLocation.href = "";
    request.openLocal?.();
    await vi.waitFor(() =>
      expect(windowOpenSpy).toHaveBeenLastCalledWith("https://example.com/docs", "_blank", "noopener,noreferrer"),
    );
    expect(popupLocation.href).toBe("");
  });

  it("reuses the placeholder for Option-click when no governed host is visible", async () => {
    canShowPicker.mockReturnValue(false);
    setLinkRoutingPickerVisible(false);
    const link = await draw();
    const event = new MouseEvent("click", { altKey: true, bubbles: true, cancelable: true });
    expect(link.dispatchEvent(event)).toBe(false);
    await vi.waitFor(() => expect(popupLocation.href).toBe("https://example.com/docs"));
    expect(windowOpenSpy).toHaveBeenCalledWith("about:blank", "_blank");
    expect(popupClose).not.toHaveBeenCalled();
    expect(requestOpen).not.toHaveBeenCalled();
  });

  it("executes a machine rule on a plain left click", async () => {
    apiMock.mockResolvedValue(config);
    await loadLinkRoutingConfig(true);
    const link = await draw();
    const event = new MouseEvent("click", { bubbles: true, cancelable: true });
    expect(link.dispatchEvent(event)).toBe(false);
    await vi.waitFor(() => expect(openRemote).toHaveBeenCalledWith(expect.objectContaining({
      machineId: "m2",
      url: "https://example.com/docs",
      browserId: "chrome",
      profileId: "work",
    })));
    // Remote routing owns the click; the synchronous placeholder must not linger as a blank tab.
    expect(popupClose).toHaveBeenCalledTimes(1);
  });

  it("opens the placeholder synchronously and navigates it when the decision is local", async () => {
    apiMock.mockResolvedValue({ ...config, rules: [], default_action: "open_local" });
    const link = await draw();
    const event = new MouseEvent("click", { bubbles: true, cancelable: true });
    expect(link.dispatchEvent(event)).toBe(false);
    // User activation is still live inside the dispatch; the tab exists before the config read resolves.
    expect(windowOpenSpy).toHaveBeenCalledWith("about:blank", "_blank");
    await vi.waitFor(() => expect(popupLocation.href).toBe("https://example.com/docs"));
    expect(popupClose).not.toHaveBeenCalled();
  });

  it("publishes the selector request from the link context menu", async () => {
    const link = await draw();
    await act(async () => {
      link.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 20 }));
    });
    const contextCall = requestOpen.mock.calls.find(([req]) => req.context.gesture === "context");
    expect(contextCall).toBeDefined();
    expect(contextCall![0].context).toMatchObject({ gesture: "context", sourceMachineId: "m1" });
  });

  it("keeps the native context menu when no governed host is visible", async () => {
    canShowPicker.mockReturnValue(false);
    setLinkRoutingPickerVisible(false);
    const link = await draw();
    const event = new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 20 });
    link.dispatchEvent(event);
    expect(event.defaultPrevented).toBe(false);
    expect(requestOpen).not.toHaveBeenCalled();
  });

  it("loads config on the first click when the background read has not run", async () => {
    apiMock.mockResolvedValue(config);
    const link = await draw();
    expect(getLinkRoutingConfig()).toBeNull();
    link.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    await vi.waitFor(() => expect(openRemote).toHaveBeenCalledWith(expect.objectContaining({
      machineId: "m2",
      url: "https://example.com/docs",
    })));
    expect(getLinkRoutingConfig()).not.toBeNull();
  });
});
