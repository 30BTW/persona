/// <reference types="node" />
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const read = (file: string) => readFileSync(new URL(file, import.meta.url), "utf8");

const FILES = [
  "./TodoTraceFlowSection.tsx",
  "./TraceFlowGraph.tsx",
  "./TraceFlowMermaid.tsx",
  "./traceflow-mermaid.ts",
  "./traceflow-model.ts",
  "./traceflow-labels.ts",
];

describe("trace-flow lazy imports", () => {
  it("never imports Mermaid directly from any trace-flow module", () => {
    for (const file of FILES) {
      const source = read(file);
      expect(source, file).not.toMatch(/^import\s+(?!type\b)[^;]*from\s+["']mermaid["']/m);
      expect(source, file).not.toContain('import("mermaid")');
    }
  });

  it("loads the optional view on selection and reuses the existing Mermaid renderer", () => {
    const section = read("./TodoTraceFlowSection.tsx");
    expect(section).toMatch(/lazyPage\(\(\) => import\("\.\/TraceFlowMermaid"\)\.then\(\(module\) => module\.TraceFlowMermaid\)\)/);
    const mermaid = read("./TraceFlowMermaid.tsx");
    expect(mermaid).toMatch(/^import\s+\{ MermaidBlock \}\s+from\s+["']\.\.\/\.\.\/\.\.\/ui\/Mermaid["']/m);
    expect(read("../../../lib/mermaid.ts")).toContain('import("mermaid")');
  });

  it("keeps the adaptive v14 renderer behind the shared lazy ViewSections dispatch", () => {
    const canvas = read("../journey/VisualCanvas.tsx");
    expect(canvas).toContain('from "../../../views/extensions/view-sections-lazy"');
    expect(canvas).not.toContain("ViewBody14");
    expect(canvas).not.toMatch(/^import\s+(?!type\b)[^;]*views\/extensions\/ViewBody["']/m);
  });

  it("keeps data access in T1 and passes its fetched graph directly to the fetch-free content component", () => {
    expect(read("./TodoTraceFlowSection.tsx")).not.toContain("loadJourneyGraph");
    expect(read("../journey/TodoJourneyView.tsx")).toContain("graph={state.data.graph}");
  });
});
