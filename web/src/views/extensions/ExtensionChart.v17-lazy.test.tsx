// @vitest-environment jsdom
// The UI v17 engine is a chunk of its own (ExtensionChart.tsx): a v17 chart drawn before that chunk is in shows the
// chart's frame around an empty plot of its height, then the chart in the same height, so nothing below it moves.
// Its own file, so the chunk is not already loaded by another test.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { UIItem } from "../../lib/extension-ui";
import { LABEL_H, plotHeight } from "./ChartFrame";
import { ExtensionChart } from "./ExtensionChart";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const WIDTH = 326;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", class {
    constructor(private cb: ResizeObserverCallback) {}
    observe() { this.cb([{ contentRect: { width: WIDTH } } as ResizeObserverEntry], this as unknown as ResizeObserver); }
    unobserve() {}
    disconnect() {}
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const goal: UIItem = {
  type: "chart", kind: "line", title: "Weight", unit: "kg",
  reference_lines: [{ value: 67.5, label: "Goal", tone: "caution" }],
  series: [{ name: "Weight", points: [{ label: "D1", value: 68 }, { label: "D2", value: 67.8 }, { label: "D3", value: 67.6 }] }],
};

// One draw per file: once the chunk is in, every later draw renders the chart at once.
it("draws a same-height placeholder in the chart's frame until the v17 chunk is in", async () => {
  const height = plotHeight(false) + LABEL_H;
  act(() => root.render(<ExtensionChart item={goal} />));
  const placeholder = host.querySelector<HTMLElement>("[data-chart-placeholder]");
  expect(placeholder).not.toBeNull();
  expect(placeholder!.style.height).toBe(`${height}px`);
  expect(host.querySelector("svg[role=img]")).toBeNull();
  expect(host.textContent).toContain("Weight");

  await vi.waitFor(async () => {
    await act(async () => {});
    expect(host.querySelector("svg[role=img]")).not.toBeNull();
  });
  expect(host.querySelector("[data-chart-placeholder]")).toBeNull();
  expect(Number(host.querySelector("svg[role=img]")!.getAttribute("height"))).toBe(height);
  expect(host.textContent).toContain("Weight");
});
