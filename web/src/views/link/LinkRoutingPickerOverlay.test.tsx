// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const store = vi.hoisted(() => {
  const listeners = new Set<() => void>();
  return {
    listeners,
    activeId: null as unknown,
    version: 0,
    request: { url: "https://example.com/docs", context: { surface: "message" } },
    close: vi.fn(),
  };
});

const exec = vi.hoisted(() => ({
  open: vi.fn(),
  browsers: vi.fn(async () => []),
}));

vi.mock("../../lib/link-routing-picker-state", () => ({
  subscribeLinkRoutingRequest: (cb: () => void) => {
    store.listeners.add(cb);
    return () => store.listeners.delete(cb);
  },
  getLinkRoutingRequest: () => store.request,
  getLinkRoutingHostVersion: () => store.version,
  getActiveLinkRoutingHost: () => store.activeId,
  registerLinkRoutingHost: (id: unknown) => {
    store.activeId = id;
    store.version += 1;
    store.listeners.forEach((listener) => listener());
  },
  setLinkRoutingHostProjection: vi.fn(),
  closeLinkRoutingRequest: store.close,
}));

vi.mock("../../lib/link-routing-execution", () => ({
  openRemoteLinkDetailed: exec.open,
  fetchMachineBrowsers: exec.browsers,
}));

vi.mock("../../lib/store", () => ({
  useStore: (selector: (s: { machines: unknown[] }) => unknown) =>
    selector({ machines: [{ id: "m2", name: "Target", online: true }] }),
  getState: () => ({ machines: [{ id: "m2", name: "Target", online: true }] }),
}));

vi.mock("../../lib/ui-placements-client", () => ({
  usePublicUIPlacements: () => undefined,
}));

vi.mock("./link-routing-placements", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./link-routing-placements")>()),
  projectLinkRouting: () => ({ showChooseMachine: true, showRememberRule: false }),
}));

vi.mock("../../i18n", () => ({ t: (key: string) => key }));
vi.mock("../../ui/atoms", () => ({
  toast: vi.fn(),
  Dialog: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}));
vi.mock("../../lib/link-routing-store", () => ({
  rememberLinkRoutingRule: vi.fn(),
}));

import { LinkRoutingPickerHost } from "./LinkRoutingPickerOverlay";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("LinkRoutingPickerHost open in-flight fence", () => {
  let root: Root;
  let host: HTMLDivElement;

  beforeEach(() => {
    store.activeId = null;
    store.version = 0;
    store.listeners.clear();
    store.close.mockReset();
    exec.open.mockReset();
    exec.browsers.mockClear();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("opens the remote browser once for repeated clicks while the request is in flight", async () => {
    let releaseOpen!: (value: { ok: true }) => void;
    exec.open.mockReturnValue(
      new Promise((resolve) => {
        releaseOpen = resolve;
      }),
    );

    await act(async () => {
      root.render(<LinkRoutingPickerHost formFactor="regular" />);
    });

    const button = await vi.waitFor(() => {
      const found = [...host.querySelectorAll<HTMLButtonElement>("button[data-ui-placement]")].find(
        (candidate) => candidate.textContent === "link-routing.open_elsewhere",
      );
      if (!found || found.disabled) throw new Error("open-elsewhere button not enabled yet");
      return found;
    });

    // Two rapid activations (the second can arrive before the disabled state paints).
    await act(async () => {
      button.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      button.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });

    expect(exec.open).toHaveBeenCalledTimes(1);
    expect(button.disabled).toBe(true);
    expect(button.getAttribute("aria-busy")).toBe("true");

    await act(async () => {
      releaseOpen({ ok: true });
    });
    await vi.waitFor(() => expect(store.close).toHaveBeenCalledTimes(1));
  });
});
