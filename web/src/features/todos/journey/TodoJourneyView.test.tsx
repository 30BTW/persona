// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { richTraceFlowGraph } from "../traceflow/traceflow-fixtures";

const mocks = vi.hoisted(() => ({ fetch: vi.fn() }));
vi.mock("./journey-client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./journey-client")>()),
  fetchTodoJourney: mocks.fetch,
}));

const { TodoJourneyView } = await import("./TodoJourneyView");
const { journeyFixture } = await import("./journey-fixtures");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: ReturnType<typeof createRoot> | undefined;
let host: HTMLDivElement | undefined;
beforeAll(async () => { await initI18n("en"); });
afterEach(async () => {
  if (root) await act(async () => root!.unmount());
  root = undefined;
  host?.remove();
  host = undefined;
  mocks.fetch.mockReset();
});

describe("TodoJourneyView", () => {
  it("uses one on-demand read for the summary and canvas, and refreshes on updated_at", async () => {
    mocks.fetch.mockResolvedValue(journeyFixture());
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => root!.render(<TodoJourneyView todoId="t" manager="manager" updatedAt="one" personal={false} />));
    expect(mocks.fetch).toHaveBeenCalledTimes(1);
    expect(mocks.fetch.mock.calls[0][0]).toBe("t");
    expect(mocks.fetch.mock.calls[0][2]).toBe("manager");
    expect(host.querySelector("[data-testid='todo-journey-summary']")).toBeTruthy();
    expect(host.querySelector("[data-testid='todo-visual-canvas']")).toBeTruthy();
    await act(async () => root!.render(<TodoJourneyView todoId="t" manager="manager" updatedAt="two" personal={false} />));
    expect(mocks.fetch).toHaveBeenCalledTimes(2);
  });

  it("passes the fetched graph to relationship mode in the same canvas without another read", async () => {
    mocks.fetch.mockResolvedValue(journeyFixture({ todo_id: "t", graph: richTraceFlowGraph("t") }));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => root!.render(<TodoJourneyView todoId="t" personal={false} />));
    const canvas = host.querySelector("[data-testid='todo-visual-canvas']")!;
    expect(canvas.getAttribute("data-mode")).toBe("facts");

    await act(async () => host!.querySelector("[data-testid='todo-visual-canvas-mode-relationships']")!
      .dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(host.querySelector("[data-testid='todo-visual-canvas']")).toBe(canvas);
    expect(canvas.getAttribute("data-mode")).toBe("relationships");
    expect(host.querySelector("[data-node-id='t']")?.getAttribute("data-current")).toBe("true");
    expect(host.querySelectorAll("[data-testid='todo-traceflow-node']")).toHaveLength(9);
    expect(mocks.fetch).toHaveBeenCalledTimes(1);
  });

  it("routes real prefixed backend todo nodes by their deep links and renders run/conversation vocabulary", async () => {
    mocks.fetch.mockResolvedValue(journeyFixture({
      todo_id: "t",
      graph: {
        nodes: [
          { id: "todo:t", kind: "todo", label: "Current", status: "open", deep_link: "/todos/t" },
          { id: "todo:parent", kind: "todo", label: "Parent", status: "closed", deep_link: "/todos/parent" },
          { id: "conversation:c1", kind: "conversation", label: "Origin conversation", deep_link: "/persona/c1" },
          { id: "session:m/s1", kind: "session", label: "Worker", status: "released", deep_link: "/s/m/s1" },
        ],
        edges: [
          { from: "todo:parent", to: "todo:t", relation: "part_of" },
          { from: "conversation:c1", to: "todo:t", relation: "origin" },
          { from: "todo:t", to: "session:m/s1", relation: "run" },
        ],
        truncated: false,
      },
    }));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => root!.render(<TodoJourneyView todoId="t" manager="mgr-b" personal={false} />));
    await act(async () => host!.querySelector("[data-testid='todo-visual-canvas-mode-relationships']")!
      .dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(host.querySelector("[data-node-id='todo:t']")?.getAttribute("data-current")).toBe("true");
    const parent = host.querySelector("[data-node-id='todo:parent']")!;
    expect(parent.getAttribute("href")).toBe("/todos?id=parent&manager=mgr-b");
    expect(parent.getAttribute("href")).not.toContain("todo%3A");
    expect(host.querySelector("[data-node-id='conversation:c1']")?.getAttribute("href")).toBe("/persona/c1?manager=mgr-b");
    expect(host.textContent).toContain("Conversation");
    expect(host.textContent).toContain("Run");
    expect(host.textContent).toContain("Done");
  });

  it("hides an unsupported route and retries failures", async () => {
    mocks.fetch.mockResolvedValueOnce(null);
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    await act(async () => root!.render(<TodoJourneyView todoId="t" personal={false} />));
    expect(host.innerHTML).toBe("");

    mocks.fetch.mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(journeyFixture());
    await act(async () => root!.render(<TodoJourneyView todoId="t2" personal={false} />));
    expect(host.querySelector("[data-testid='todo-journey-error']")).toBeTruthy();
    await act(async () => host!.querySelector("[data-testid='todo-journey-retry']")!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    expect(host.querySelector("[data-testid='todo-journey-summary']")).toBeTruthy();
  });
});
