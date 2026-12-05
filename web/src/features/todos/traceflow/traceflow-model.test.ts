import { describe, expect, it } from "vitest";
import { emptyTraceFlowGraph, richTraceFlowGraph, singleTraceFlowGraph } from "./traceflow-fixtures";
import {
  buildTraceFlowLayout,
  shouldOfferTraceFlowMermaid,
  TRACE_FLOW_STATUS_TOKENS,
  traceFlowStatusKind,
  traceFlowStatusTone,
} from "./traceflow-model";
import type { TodoJourneyGraph } from "./traceflow-types";

describe("trace-flow layering", () => {
  it("places direct upstream relations left, the selected to-do in the center, and downstream relations right", () => {
    const graph = richTraceFlowGraph("todo-current");
    const layout = buildTraceFlowLayout(graph, "todo-current");
    expect(layout.origin.map((item) => [item.node.id, item.relation])).toEqual([
      ["todo-current:origin", "origin"],
      ["todo-current:blocker", "blocker"],
      ["todo-current:after", "after"],
      ["todo-current:split", "split_from"],
    ]);
    expect(layout.current?.node.id).toBe("todo-current");
    expect(layout.current?.current).toBe(true);
    expect(layout.outcomes.map((item) => item.relation)).toEqual(["part_of", "merged_into", "pr", "session"]);
    expect(layout.layerCount).toBe(3);
  });

  it("places parents and split sources left but children and merged targets right by edge direction", () => {
    const graph: TodoJourneyGraph = {
      nodes: ["current", "parent", "split-source", "child", "merged-target"].map((id) => ({
        id,
        kind: "todo",
        label: id,
        status: "open",
      })),
      edges: [
        { from: "parent", to: "current", relation: "part_of" },
        { from: "split-source", to: "current", relation: "split_from" },
        { from: "current", to: "child", relation: "part_of" },
        { from: "current", to: "merged-target", relation: "merged_into" },
      ],
      truncated: false,
    };
    const layout = buildTraceFlowLayout(graph, "current");
    expect(layout.origin.map((item) => item.node.id)).toEqual(["parent", "split-source"]);
    expect(layout.outcomes.map((item) => item.node.id)).toEqual(["child", "merged-target"]);
  });

  it("uses a relation as the fallback only when its edge has no direction to the current to-do", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "current", kind: "todo", label: "Current", status: "open" },
        { id: "legacy-origin", kind: "todo", label: "Legacy origin", status: "done" },
      ],
      edges: [{ from: "legacy-origin", to: "not-in-graph", relation: "Origin" }],
    };
    const layout = buildTraceFlowLayout(graph, "current");
    expect(layout.origin.map((item) => item.node.id)).toEqual(["legacy-origin"]);
    expect(layout.outcomes).toEqual([]);
  });

  it("handles empty, omitted, single-node and missing-current graphs without dropping nodes", () => {
    expect(buildTraceFlowLayout(emptyTraceFlowGraph(), "missing").layerCount).toBe(0);
    expect(buildTraceFlowLayout({}, "missing")).toEqual({ origin: [], current: null, outcomes: [], layerCount: 0 });
    const single = buildTraceFlowLayout(singleTraceFlowGraph("only"), "only");
    expect(single.current?.node.id).toBe("only");
    expect(single.layerCount).toBe(1);

    const graph = singleTraceFlowGraph("fallback");
    const fallback = buildTraceFlowLayout(graph, "not-in-graph");
    expect(fallback.current?.node.id).toBe("fallback");
  });

  it("matches the backend's todo-prefixed current node before any fallback", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "todo:parent", kind: "todo", label: "Parent", status: "done" },
        { id: "todo:t", kind: "todo", label: "Current", status: "open" },
      ],
      edges: [{ from: "todo:parent", to: "todo:t", relation: "part_of" }],
      truncated: false,
    };
    const layout = buildTraceFlowLayout(graph, "t");
    expect(layout.current?.node.id).toBe("todo:t");
    expect(layout.origin.map((item) => item.node.id)).toEqual(["todo:parent"]);
  });

  it("deduplicates node definitions and keeps unknown future relations visible", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "current", kind: "todo", label: "Current", status: "open" },
        { id: "future", kind: "future-kind", label: "Future", status: "future-status" },
        { id: "future", kind: "future-kind", label: "Duplicate", status: "future-status" },
      ],
      edges: [{ from: "current", to: "future", relation: "future-relation" }],
      truncated: false,
    };
    const layout = buildTraceFlowLayout(graph, "current");
    expect(layout.outcomes).toHaveLength(1);
    expect(layout.outcomes[0].node.label).toBe("Future");
    expect(layout.outcomes[0].relation).toBe("future_relation");
  });
});

describe("status presentation", () => {
  it("normalizes wire statuses and reserves colors for their semantic states", () => {
    expect(traceFlowStatusKind(" In-Progress ")).toBe("working");
    expect(traceFlowStatusKind("needs_user")).toBe("needs_you");
    expect(traceFlowStatusKind("completed")).toBe("done");
    expect(traceFlowStatusKind("released")).toBe("done");
    expect(traceFlowStatusKind("dismissed")).toBe("cancelled");
    expect(traceFlowStatusKind("something-new")).toBe("unknown");
    expect(traceFlowStatusKind(undefined)).toBe("unknown");
    expect(traceFlowStatusTone("blocked")).toBe("danger");
    expect(traceFlowStatusTone("merged")).toBe("positive");
    expect(traceFlowStatusTone("cancelled")).toBe("neutral");
    expect(TRACE_FLOW_STATUS_TOKENS.positive.dot).toBe("bg-green");
    expect(TRACE_FLOW_STATUS_TOKENS.danger.text).toBe("text-red");
  });
});

describe("the Mermaid toggle predicate", () => {
  it("stays off for empty, omitted and single-node graphs", () => {
    expect(shouldOfferTraceFlowMermaid(emptyTraceFlowGraph(), "current")).toBe(false);
    expect(shouldOfferTraceFlowMermaid({}, "current")).toBe(false);
    expect(shouldOfferTraceFlowMermaid(singleTraceFlowGraph("current"), "current")).toBe(false);
  });

  it("turns on for multiple layers even with fewer than four nodes", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "origin", kind: "todo", label: "Origin", status: "done" },
        { id: "current", kind: "todo", label: "Current", status: "open" },
      ],
      edges: [{ from: "origin", to: "current", relation: "origin" }],
      truncated: false,
    };
    expect(shouldOfferTraceFlowMermaid(graph, "current")).toBe(true);
  });

  it("turns on at four nodes", () => {
    const graph: TodoJourneyGraph = {
      nodes: ["a", "b", "c", "d"].map((id) => ({ id, kind: "todo", label: id, status: "open" })),
      edges: [],
      truncated: false,
    };
    expect(graph.nodes ?? []).toHaveLength(4);
    expect(shouldOfferTraceFlowMermaid(graph, "a")).toBe(true);
  });
});
