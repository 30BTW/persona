import { describe, expect, it } from "vitest";
import { emptyTraceFlowGraph } from "./traceflow-fixtures";
import { escapeTraceFlowMermaidLabel, toMermaidFlowchart } from "./traceflow-mermaid";
import type { TodoJourneyGraph } from "./traceflow-types";

describe("toMermaidFlowchart", () => {
  it("uses kind and status shapes with deterministic synthetic ids", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "open id", kind: "todo", label: "Open", status: "open" },
        { id: "done id", kind: "todo", label: "Done", status: "done" },
        { id: "blocked id", kind: "todo", label: "Blocked", status: "blocked" },
        { id: "pr id", kind: "pr", label: "PR", status: "open" },
        { id: "session id", kind: "session", label: "Session", status: "running" },
      ],
      edges: [
        { from: "open id", to: "done id", relation: "origin" },
        { from: "done id", to: "blocked id", relation: "" },
      ],
      truncated: false,
    };
    expect(toMermaidFlowchart(graph)).toBe([
      "flowchart LR",
      '  n0["Open"]',
      '  n1(("Done"))',
      '  n2{{"Blocked"}}',
      '  n3[["PR"]]',
      '  n4(["Session"])',
      '  n0 -->|"Origin"| n1',
      "  n1 --> n2",
    ].join("\n"));
  });

  it("escapes labels, quotes, entities, HTML and attempted statement injection", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        {
          id: 'x"]\nn9["injected',
          kind: "todo",
          label: '<img src=x onerror="alert(1)"> "quoted" &amp;\nflowchart TD',
          status: "open",
        },
        { id: "safe", kind: "todo", label: "Safe", status: "open" },
      ],
      edges: [{ from: 'x"]\nn9["injected', to: "safe", relation: "origin" }],
      truncated: false,
    };
    const code = toMermaidFlowchart(graph);
    expect(code).not.toContain("<");
    expect(code).not.toContain("<img");
    expect(code).not.toContain("n9[\"injected\"]");
    expect(code).not.toContain('"quoted"');
    expect(code).toContain("&#60;img");
    expect(code).toContain("&#34;quoted&#34;");
    expect(code).toContain("&#38;amp;");
    expect(code.split("\n")).toHaveLength(4);
    expect(code).toContain("n0 -->|");
  });

  it("escapes relation labels supplied by a localization callback", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "a", kind: "todo", label: "A", status: "open" },
        { id: "b", kind: "todo", label: "B", status: "open" },
      ],
      edges: [{ from: "a", to: "b", relation: 'bad|-->n9\n<script>' }],
      truncated: false,
    };
    const code = toMermaidFlowchart(graph, { relationLabel: (relation) => relation });
    expect(code).toContain('n0 -->|"bad&#124;--&#62;n9 &#60;script&#62;"| n1');
    expect(code).not.toContain("<script>");
    expect(code.split("\n")).toHaveLength(4);
  });

  it("preserves Unicode text and escapes punctuation without double-decoding entities", () => {
    expect(escapeTraceFlowMermaidLabel("計画 & 计划 <ready>")).toBe("計画 &#38; 计划 &#60;ready&#62;");
  });

  it("escapes every percent sign so a label cannot start a Mermaid %% comment", () => {
    expect(escapeTraceFlowMermaidLabel("CPU 100%% alert")).toBe("CPU 100&#37;&#37; alert");
    expect(escapeTraceFlowMermaidLabel("100%")).toBe("100&#37;");
  });

  it("normalizes case and hyphens in default relation labels", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "a", kind: "todo", label: "A", status: "open" },
        { id: "b", kind: "todo", label: "B", status: "open" },
      ],
      edges: [{ from: "a", to: "b", relation: " Part-Of " }],
    };
    expect(toMermaidFlowchart(graph)).toContain('n0 -->|"Part of"| n1');
  });

  it("uses the run vocabulary emitted by the backend", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "todo:t", kind: "todo", label: "Current", status: "open" },
        { id: "session:m/s1", kind: "session", label: "Worker", status: "released" },
      ],
      edges: [{ from: "todo:t", to: "session:m/s1", relation: "run" }],
    };
    expect(toMermaidFlowchart(graph)).toContain('n0 -->|"Run"| n1');
  });

  it("ignores missing edge endpoints and duplicate node ids", () => {
    const graph: TodoJourneyGraph = {
      nodes: [
        { id: "a", kind: "todo", label: "First", status: "open" },
        { id: "a", kind: "todo", label: "Duplicate", status: "open" },
      ],
      edges: [
        { from: "a", to: "missing", relation: "origin" },
        { from: "missing", to: "a", relation: "origin" },
      ],
      truncated: false,
    };
    expect(toMermaidFlowchart(graph)).toBe('flowchart LR\n  n0["First"]');
  });

  it("returns a valid header for empty arrays and omitted arrays", () => {
    expect(toMermaidFlowchart(emptyTraceFlowGraph())).toBe("flowchart LR");
    expect(toMermaidFlowchart({})).toBe("flowchart LR");
  });
});
