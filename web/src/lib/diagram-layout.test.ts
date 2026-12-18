import { describe, expect, it } from "vitest";
import {
  DIAGRAM_LAYOUT_MAX_EDGES,
  DIAGRAM_LAYOUT_MAX_NODES,
  layoutDiagram,
  estimateNodeSize,
  type DiagramLayout,
} from "./diagram-layout";

const smallGraph = () => ({
  nodes: [
    { id: "input" },
    { id: "process" },
    { id: "output" },
    { id: "feedback" },
  ],
  edges: [
    { from: "input", to: "process" },
    { from: "process", to: "output" },
    { from: "output", to: "feedback" },
    { from: "feedback", to: "process" },
  ],
});

const SAFE_PATH_RE = /^[MmLlHhVvCcSsQqTtAaZz0-9eE.,+\-\s]+$/;

describe("diagram-layout", () => {
  it("is deterministic for the same input (deep equal, repeated calls)", () => {
    const a = layoutDiagram(smallGraph().nodes, smallGraph().edges);
    const b = layoutDiagram(smallGraph().nodes, smallGraph().edges);
    expect(a).toEqual(b);
  });

  it("is stable when node/edge object identity changes but data is equal", () => {
    const g = smallGraph();
    const a = layoutDiagram(g.nodes, g.edges);
    const b = layoutDiagram(
      g.nodes.map((n) => ({ ...n })),
      g.edges.map((e) => ({ ...e })),
    );
    expect(a.nodes.map((n) => [n.id, n.x, n.y])).toEqual(b.nodes.map((n) => [n.id, n.x, n.y]));
    expect(a.edges.map((e) => e.path)).toEqual(b.edges.map((e) => e.path));
  });

  it("assigns finite coordinates and a covering viewBox", () => {
    const layout = layoutDiagram(smallGraph().nodes, smallGraph().edges);
    for (const n of layout.nodes) {
      for (const v of [n.x, n.y, n.w, n.h, n.cx, n.cy]) {
        expect(Number.isFinite(v), `${n.id} coordinate ${v}`).toBe(true);
      }
      expect(n.w).toBeGreaterThan(0);
      expect(n.h).toBeGreaterThan(0);
    }
    expect(layout.viewBox[2]).toBeGreaterThan(0);
    expect(layout.viewBox[3]).toBeGreaterThan(0);
    expect(layout.width).toBeGreaterThanOrEqual(layout.viewBox[2]);
    expect(layout.height).toBeGreaterThanOrEqual(layout.viewBox[3]);
    for (const n of layout.nodes) {
      expect(n.x + n.w).toBeLessThanOrEqual(layout.width + 0.01);
      expect(n.y + n.h).toBeLessThanOrEqual(layout.height + 0.01);
    }
  });

  it("never overlaps nodes on a small graph", () => {
    const layout = layoutDiagram(smallGraph().nodes, smallGraph().edges);
    const overlap = (a: DiagramLayout["nodes"][number], b: DiagramLayout["nodes"][number]) =>
      a.x < b.x + b.w - 0.01 &&
      a.x + a.w > b.x + 0.01 &&
      a.y < b.y + b.h - 0.01 &&
      a.y + a.h > b.y + 0.01;
    for (let i = 0; i < layout.nodes.length; i += 1) {
      for (let j = i + 1; j < layout.nodes.length; j += 1) {
        expect(overlap(layout.nodes[i], layout.nodes[j]), `${layout.nodes[i].id} vs ${layout.nodes[j].id}`).toBe(false);
      }
    }
  });

  it("places a linear chain in increasing layers", () => {
    const nodes = [1, 2, 3, 4, 5].map((i) => ({ id: `n${i}` }));
    const edges = [1, 2, 3, 4].map((i) => ({ from: `n${i}`, to: `n${i + 1}` }));
    const layout = layoutDiagram(nodes, edges);
    const layer = Object.fromEntries(layout.nodes.map((n) => [n.id, n.layer]));
    expect(layer.n1).toBe(0);
    expect(layer.n2).toBe(1);
    expect(layer.n3).toBe(2);
    expect(layer.n4).toBe(3);
    expect(layer.n5).toBe(4);
    // Layers advance along x in lr mode.
    const byId = Object.fromEntries(layout.nodes.map((n) => [n.id, n]));
    expect(byId.n2.cx).toBeGreaterThan(byId.n1.cx);
    expect(byId.n3.cx).toBeGreaterThan(byId.n2.cx);
  });

  it("produces border anchors and safe cubic paths for every edge", () => {
    const layout = layoutDiagram(smallGraph().nodes, smallGraph().edges);
    expect(layout.edges).toHaveLength(4);
    const byId = Object.fromEntries(layout.nodes.map((n) => [n.id, n]));
    for (const e of layout.edges) {
      expect(SAFE_PATH_RE.test(e.path), e.path).toBe(true);
      expect(e.arrow === "" || SAFE_PATH_RE.test(e.arrow), e.arrow).toBe(true);
      const a = byId[e.from];
      const b = byId[e.to];
      // Source anchor lies on/inside the source box.
      expect(e.x1).toBeGreaterThanOrEqual(a.x - 0.01);
      expect(e.x1).toBeLessThanOrEqual(a.x + a.w + 0.01);
      expect(e.y1).toBeGreaterThanOrEqual(a.y - 0.01);
      expect(e.y1).toBeLessThanOrEqual(a.y + a.h + 0.01);
      expect(e.x2).toBeGreaterThanOrEqual(b.x - 0.01);
      expect(e.x2).toBeLessThanOrEqual(b.x + b.w + 0.01);
    }
  });

  it("ignores edges with unknown endpoints and duplicate pairs", () => {
    const layout = layoutDiagram(
      [{ id: "a" }, { id: "b" }],
      [
        { from: "a", to: "b" },
        { from: "a", to: "b" },
        { from: "a", to: "ghost" },
        { from: "ghost", to: "b" },
      ],
    );
    expect(layout.nodes).toHaveLength(2);
    expect(layout.edges).toHaveLength(1);
  });

  it("terminates and stays finite on cyclic graphs", () => {
    const nodes = Array.from({ length: 12 }, (_, i) => ({ id: `n${i}` }));
    const edges = nodes.map((_, i) => ({ from: `n${i}`, to: `n${(i + 1) % nodes.length}` }));
    const layout = layoutDiagram(nodes, edges);
    expect(layout.nodes).toHaveLength(12);
    expect(layout.edges).toHaveLength(12);
    for (const n of layout.nodes) expect(Number.isFinite(n.x) && Number.isFinite(n.y)).toBe(true);
  });

  it("caps nodes and edges to schema bounds", () => {
    const nodes = Array.from({ length: 200 }, (_, i) => ({ id: `n${i}` }));
    const edges = Array.from({ length: 400 }, (_, i) => ({ from: `n${i % 200}`, to: `n${(i + 1) % 200}` }));
    const layout = layoutDiagram(nodes, edges);
    expect(layout.nodes.length).toBeLessThanOrEqual(DIAGRAM_LAYOUT_MAX_NODES);
    expect(layout.edges.length).toBeLessThanOrEqual(DIAGRAM_LAYOUT_MAX_EDGES);
  });

  it("supports top-to-bottom direction and explicit layers", () => {
    const layout = layoutDiagram(
      [
        { id: "a", layer: 0 },
        { id: "b", layer: 2 },
      ],
      [{ from: "a", to: "b" }],
      { direction: "tb" },
    );
    expect(layout.direction).toBe("tb");
    const byId = Object.fromEntries(layout.nodes.map((n) => [n.id, n]));
    expect(byId.b.cy).toBeGreaterThan(byId.a.cy);
  });

  it("estimateNodeSize is deterministic and bounds width", () => {
    const a = estimateNodeSize("Short");
    const b = estimateNodeSize("Short");
    expect(a).toEqual(b);
    expect(a.w).toBeGreaterThan(0);
    const wide = estimateNodeSize("A very long label that should be clamped");
    expect(wide.w).toBeLessThanOrEqual(280);
    const cjk = estimateNodeSize("机制图", { minWidth: 0 });
    expect(cjk.w).toBeGreaterThan(estimateNodeSize("abc", { minWidth: 0 }).w);
  });
});
