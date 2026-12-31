// @vitest-environment jsdom
// Deep-link focus test for Settings › Interface Layout search targets (#51196).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { InterfaceLayoutPage } from "./InterfaceLayoutPage";
import { interfaceLayoutItemAnchor } from "./interface-layout-search";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  if (typeof g.ResizeObserver === "undefined") {
    g.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
  (g.Element as { prototype: { scrollIntoView?: () => void } }).prototype.scrollIntoView = () => {};
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  localStorage.clear();
  await initI18n("zh-Hans");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  vi.restoreAllMocks();
});

describe("InterfaceLayoutPage deep-link anchor focus", () => {
  it("focuses a hidden advanced control when opened via its search anchor", async () => {
    const anchor = interfaceLayoutItemAnchor("core/navigation.conversation-row-origin");
    await act(async () => {
      root.render(<InterfaceLayoutPage targetAnchor={anchor} />);
    });
    await vi.waitFor(async () => {
      await act(async () => {
        await Promise.resolve();
      });
      const focused = host.querySelector('[data-ui-placement="core/navigation.conversation-row-origin"][data-ui-focused="true"]');
      expect(focused).not.toBeNull();
    });
  });
});
