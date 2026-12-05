// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { richTraceFlowGraph, singleTraceFlowGraph } from "./traceflow-fixtures";

vi.mock("../../../ui/Mermaid", () => ({
  MermaidBlock: ({ code }: { code: string }) => <pre data-testid="todo-traceflow-mermaid-code">{code}</pre>,
}));

const { initI18n } = await import("../../../i18n");
const { TodoTraceFlowSection } = await import("./TodoTraceFlowSection");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("TodoTraceFlowSection", () => {
  it("renders graph props and toggles to the lazy Mermaid view without a data loader", async () => {
    await act(async () => root.render(<TodoTraceFlowSection graph={richTraceFlowGraph("todo-current")} todoId="todo-current" manager="mgr-b" />));
    await flush();
    expect(host.querySelector('[data-column="current"]')?.getAttribute("href")).toBe("/todos?id=todo-current&manager=mgr-b");
    expect(host.querySelector('[data-testid="todo-traceflow-graph"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="todo-traceflow-mermaid-code"]')).toBeNull();

    const flowchart = host.querySelector<HTMLButtonElement>('[data-testid="todo-traceflow-flowchart-view"]')!;
    expect(flowchart.getAttribute("aria-pressed")).toBe("false");
    await act(async () => {
      flowchart.click();
      await import("./TraceFlowMermaid");
    });
    await flush();
    expect(host.querySelector('[data-testid="todo-traceflow-mermaid-code"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="todo-traceflow-mermaid-code"]')?.textContent).toContain("flowchart LR");
    expect(host.querySelector('[data-testid="todo-traceflow-graph"]')).toBeNull();

    const layers = host.querySelector<HTMLButtonElement>('[data-testid="todo-traceflow-layers-view"]')!;
    await act(async () => layers.click());
    expect(host.querySelector('[data-testid="todo-traceflow-graph"]')).not.toBeNull();
  });

  it("hides the optional view for a single node", async () => {
    await act(async () => root.render(<TodoTraceFlowSection graph={singleTraceFlowGraph("only")} todoId="only" />));
    await flush();
    expect(host.querySelector('[data-testid="todo-traceflow-flowchart-view"]')).toBeNull();
    expect(host.querySelectorAll('[data-testid="todo-traceflow-node"]')).toHaveLength(1);
  });
});
