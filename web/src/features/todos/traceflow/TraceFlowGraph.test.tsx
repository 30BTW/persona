// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { emptyTraceFlowGraph, richTraceFlowGraph, singleTraceFlowGraph, truncatedTraceFlowGraph } from "./traceflow-fixtures";
import type { TodoJourneyGraph } from "./traceflow-types";

const { initI18n } = await import("../../../i18n");
const { TraceFlowGraph } = await import("./TraceFlowGraph");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  window.history.replaceState(null, "", "/");
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  window.history.replaceState(null, "", "/");
});

async function render(graph: TodoJourneyGraph, todoId = "todo-current", manager?: string) {
  await act(async () => root.render(<TraceFlowGraph graph={graph} todoId={todoId} manager={manager} />));
}

describe("TraceFlowGraph render smoke", () => {
  it("renders a single current node without empty side columns or connectors", async () => {
    await render(singleTraceFlowGraph("todo-current"));
    expect(host.querySelectorAll('[data-testid="todo-traceflow-node"]')).toHaveLength(1);
    expect(host.querySelector('[data-column="current"]')?.getAttribute("data-current")).toBe("true");
    expect(host.querySelector('[data-testid="todo-traceflow-column-origin"]')).toBeNull();
    expect(host.querySelector('[data-testid="todo-traceflow-column-outcomes"]')).toBeNull();
    expect(host.querySelector('[data-testid="todo-traceflow-origin-connector"]')).toBeNull();
  });

  it("renders multiple layers, clipped node links and the highlighted current to-do", async () => {
    await render(richTraceFlowGraph("todo-current"));
    expect(host.querySelectorAll('[data-column="origin"]')).toHaveLength(4);
    expect(host.querySelectorAll('[data-column="current"]')).toHaveLength(1);
    expect(host.querySelectorAll('[data-column="outcomes"]')).toHaveLength(4);
    const current = host.querySelector<HTMLAnchorElement>('[data-column="current"]')!;
    expect(current.getAttribute("aria-current")).toBe("page");
    expect(current.getAttribute("href")).toBe("/todos?id=todo-current");
    expect(current.textContent).toContain("In progress");
    const pr = host.querySelector<HTMLAnchorElement>('[data-node-id="todo-current:pr"]')!;
    expect(pr.getAttribute("href")).toBe("https://example.com/pull/42");
    expect(pr.getAttribute("target")).toBe("_blank");
    expect(pr.getAttribute("rel")).toContain("noopener");
    const session = host.querySelector<HTMLAnchorElement>('[data-node-id="todo-current:session"]')!;
    expect(session.getAttribute("href")).toBe("/s/demo/launch-planning");
    expect(session.getAttribute("target")).toBeNull();
    expect(session.getAttribute("rel")).toBeNull();
    await act(async () => session.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0 })));
    expect(window.location.pathname).toBe("/s/demo/launch-planning");
  });

  it("keeps todo and conversation links on the journey's manager", async () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "todo:current", kind: "todo", label: "Current", status: "open", deep_link: "/todos/current" },
        { id: "todo:parent", kind: "todo", label: "Parent", status: "done", deep_link: "/todos/parent" },
        { id: "conversation:c1", kind: "conversation", label: "Origin", status: "done", deep_link: "/persona/c1" },
      ],
      edges: [
        { from: "todo:parent", to: "todo:current", relation: "part_of" },
        { from: "conversation:c1", to: "todo:current", relation: "origin" },
      ],
    };
    await render(graph, "todo:current", "mgr-b");
    expect(host.querySelector('[data-node-id="todo:current"]')?.getAttribute("href")).toBe("/todos?id=current&manager=mgr-b");
    expect(host.querySelector('[data-node-id="todo:parent"]')?.getAttribute("href")).toBe("/todos?id=parent&manager=mgr-b");
    const conversation = host.querySelector<HTMLAnchorElement>('[data-node-id="conversation:c1"]')!;
    expect(conversation.getAttribute("href")).toBe("/persona/c1?manager=mgr-b");
    await act(async () => conversation.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0 })));
    expect(window.location.pathname + window.location.search).toBe("/persona/c1?manager=mgr-b");
  });

  it("shows the truncation affordance without fabricating a count", async () => {
    await render(truncatedTraceFlowGraph("todo-current"));
    const note = host.querySelector('[data-testid="todo-traceflow-truncated"]')!;
    expect(note.textContent).toContain("+ more");
    expect(note.textContent).toContain("Some linked items aren’t shown.");
    expect(note.textContent).not.toContain("+1 more");
  });

  it("renders an empty graph gracefully", async () => {
    await render(emptyTraceFlowGraph());
    expect(host.querySelector('[data-testid="todo-traceflow-empty"]')?.textContent).toContain("No linked work yet.");
    expect(host.querySelector('[data-testid="todo-traceflow-graph"]')).toBeNull();

    await render({});
    expect(host.querySelector('[data-testid="todo-traceflow-empty"]')?.textContent).toContain("No linked work yet.");
    expect(host.querySelector('[data-testid="todo-traceflow-graph"]')).toBeNull();
  });

  it("does not turn an unsafe deep link into a clickable node", async () => {
    const graph: TodoJourneyGraph = {
      nodes: [{ id: "session", kind: "session", label: "Unsafe link", status: "running", deep_link: "javascript:alert(1)" }],
      edges: [],
      truncated: false,
    };
    await render(graph, "missing");
    expect(host.querySelectorAll("a[data-testid=\"todo-traceflow-node\"]")).toHaveLength(0);
    expect(host.querySelector("div[data-testid=\"todo-traceflow-node\"]")?.textContent).toContain("Unsafe link");
  });
});
