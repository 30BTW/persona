import { describe, expect, it, vi } from "vitest";
import {
  canShowLinkRoutingPicker,
  closeLinkRoutingRequest,
  getActiveLinkRoutingHost,
  getLinkRoutingRequest,
  openLinkRoutingRequest,
  registerLinkRoutingHost,
  setLinkRoutingHostProjection,
} from "./link-routing-picker-state";

describe("link routing host singleton", () => {
  it("keeps the first mounted host active and transfers on unmount", () => {
    const a = Symbol("host-a");
    const b = Symbol("host-b");
    const releaseA = registerLinkRoutingHost(a);
    const releaseB = registerLinkRoutingHost(b);
    expect(getActiveLinkRoutingHost()).toBe(a);

    releaseA();
    expect(getActiveLinkRoutingHost()).toBe(b);

    releaseB();
    expect(getActiveLinkRoutingHost()).toBeNull();
  });

  it("publishes and clears the open request", () => {
    expect(getLinkRoutingRequest()).toBeNull();
    const request = { url: "https://example.com", context: { surface: "test" } as never };
    openLinkRoutingRequest(request);
    expect(getLinkRoutingRequest()).toBe(request);
    closeLinkRoutingRequest();
    expect(getLinkRoutingRequest()).toBeNull();
  });

  it("closes a previous unconsumed popup when a new request replaces it", () => {
    const first = { closed: false, close: vi.fn() };
    openLinkRoutingRequest({
      url: "https://example.com/a",
      context: { surface: "test" } as never,
      gesturePopup: first as never,
    });

    const second = { closed: false, close: vi.fn() };
    openLinkRoutingRequest({
      url: "https://example.com/b",
      context: { surface: "test" } as never,
      gesturePopup: second as never,
    });

    expect(first.close).toHaveBeenCalledTimes(1);
    expect(second.close).not.toHaveBeenCalled();

    // Re-publishing the same window reference must not close it.
    openLinkRoutingRequest({
      url: "https://example.com/c",
      context: { surface: "test" } as never,
      gesturePopup: second as never,
    });
    expect(second.close).not.toHaveBeenCalled();
    closeLinkRoutingRequest();
    expect(second.close).toHaveBeenCalledTimes(1);
  });

  it("allows publishing only while the active host exposes the choose entry", () => {
    const id = Symbol("host-projection");
    const release = registerLinkRoutingHost(id);
    expect(canShowLinkRoutingPicker()).toBe(false);

    setLinkRoutingHostProjection(id, { chooseMachine: false, rememberRule: true });
    expect(canShowLinkRoutingPicker()).toBe(false);

    setLinkRoutingHostProjection(id, { chooseMachine: true, rememberRule: true });
    expect(canShowLinkRoutingPicker()).toBe(true);

    release();
    expect(canShowLinkRoutingPicker()).toBe(false);
  });
});
