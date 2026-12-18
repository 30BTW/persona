import { readFileSync } from "node:fs";
import Ajv from "ajv";
import { describe, expect, it } from "vitest";
import { evalExpr, resolveItemBindings, validateExprNode, type DataModelMap } from "../view-expr";
import type { Component, View } from "../extension-wire";
import {
  causeEffectFlow,
  dataTable,
  kpiRow,
  compareLine,
  mechanismDiagram,
  whatIfCalculator,
  MAX_COMPOUND_YEARS,
} from "./index";

// ── Schema validation (same JSON Schema the hub checks against) ────────────

const schemaDir = new URL("../../../../schema/extension/", import.meta.url);
function loadSchema(name: string) {
  const doc = JSON.parse(readFileSync(new URL(name, schemaDir), "utf8")) as Record<string, unknown>;
  delete doc.$schema;
  return doc;
}
const ajv = new Ajv({ allErrors: true });
ajv.addSchema(loadSchema("protocol.schema.json"), "protocol.schema.json");
ajv.addSchema(loadSchema("workspace.schema.json"), "workspace.schema.json");
const viewSchema = loadSchema("view.schema.json");
// The schema document is a `$defs` container; validate the actual `View` definition.
ajv.addSchema(viewSchema, "view.schema.json");
const validateView = ajv.getSchema("view.schema.json#/$defs/View")!;
if (!validateView) throw new Error("failed to compile view.schema.json#/$defs/View");

function schemaErrors(view: unknown): string[] {
  validateView(view);
  return (validateView.errors ?? []).map((e) => `${e.dataPath || "/"} ${e.message ?? ""}`);
}

function components(view: View): Component[] {
  return view.sections.flatMap((s) => s.items as Component[]);
}
function findByType(view: View, type: string): Component | undefined {
  return components(view).find((c) => c.type === type);
}

/** Recursively collect every `$expr` AST node in a view. */
function collectExprs(node: unknown, out: unknown[] = []): unknown[] {
  if (Array.isArray(node)) {
    for (const v of node) collectExprs(v, out);
  } else if (node && typeof node === "object") {
    const obj = node as Record<string, unknown>;
    if (Array.isArray(obj.$expr)) out.push(node);
    for (const v of Object.values(obj)) collectExprs(v, out);
  }
  return out;
}

// ── Sample fixtures ────────────────────────────────────────────────────────

const kpi = kpiRow([
  { label: "Revenue", value: "128.4k", detail: "+12% QoQ", tone: "positive" },
  { label: "Active users", value: 48210, detail: "last 30d" },
  { label: "Churn", value: "2.1%", tone: "caution" },
  { label: "NPS", value: 62, tone: "positive" },
]);

const line = compareLine({
  title: "Weekly throughput",
  categories: ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"],
  series: [
    { name: "API", values: [120, 132, 141, 138, 152, 149, 160], color: "blue" },
    { name: "Web", values: [80, 92, 88, 101, 104, 97, 110], color: "teal" },
  ],
  unit: "req/s",
  referenceValue: 150,
  referenceLabel: "Target",
});

const whatIf = whatIfCalculator({ base: 50000, rate: 7, years: 8 });

const mechanism = mechanismDiagram({
  title: "Request pipeline",
  nodes: [
    { id: "ingest", label: "Ingest", detail: "validate", color: "blue" },
    { id: "queue", label: "Queue", detail: "buffer", color: "purple" },
    { id: "worker", label: "Worker", detail: "process", color: "teal" },
    { id: "store", label: "Store", detail: "persist", color: "green" },
  ],
  edges: [
    { from: "ingest", to: "queue", label: "enqueue" },
    { from: "queue", to: "worker" },
    { from: "worker", to: "store" },
  ],
});

const flow = causeEffectFlow({
  title: "Incident cause chain",
  steps: [
    { title: "Traffic spike", detail: "3x baseline" },
    { title: "Pool exhaustion", detail: "connections full" },
    { title: "Timeouts", detail: "p99 > 5s" },
    { title: "User impact", detail: "checkout failures" },
  ],
});

const table = dataTable({
  title: "Quarterly metrics",
  columns: ["Metric", { title: "Q1", align: "end" }, { title: "Q2", align: "end" }, "Trend"],
  rows: [
    ["Revenue", "1.2M", "1.4M", "up"],
    ["Cost", "0.4M", "0.45M", "flat"],
    ["Margin", "67%", "68%", "up"],
  ],
  caption: "All figures USD.",
  sortable: true,
});

const ALL_VIEWS: [string, View][] = [
  ["kpiRow", kpi],
  ["compareLine", line],
  ["whatIfCalculator", whatIf],
  ["mechanismDiagram", mechanism],
  ["causeEffectFlow", flow],
  ["dataTable", table],
];

describe("visual templates — schema validity", () => {
  it.each(ALL_VIEWS)("%s produces JSON-schema-valid View output", (_name, view) => {
    const errors = schemaErrors(view);
    expect(errors, errors.join("\n")).toEqual([]);
  });

  it("all views are plain JSON (no undefined / non-finite leftovers)", () => {
    for (const [name, view] of ALL_VIEWS) {
      const json = JSON.stringify(view);
      expect(json, name).not.toContain("undefined");
      expect(json, name).not.toContain("NaN");
      expect(json, name).not.toContain("Infinity");
    }
  });
});

describe("kpiRow", () => {
  it("builds a stat_grid with the given cards", () => {
    const grid = findByType(kpi, "stat_grid") as Extract<Component, { type: "stat_grid" }>;
    expect(grid).toBeDefined();
    expect(grid.stats).toHaveLength(4);
    expect(grid.stats[0].label).toBe("Revenue");
    expect(grid.stats[0].value).toBe("128.4k");
    expect(grid.stats[3].value).toBe("62");
  });

  it("accepts 3 cards and caps at schema max 6", () => {
    expect(kpiRow([{ label: "A", value: 1 }, { label: "B", value: 2 }, { label: "C", value: 3 }]).sections[0].items[0].type).toBe("stat_grid");
    const many = kpiRow(Array.from({ length: 9 }, (_, i) => ({ label: `K${i}`, value: i })));
    const grid = findByType(many, "stat_grid") as Extract<Component, { type: "stat_grid" }>;
    expect(grid.stats).toHaveLength(6);
  });
});

describe("compareLine", () => {
  it("builds a multi-series line chart with aligned points", () => {
    const chart = findByType(line, "chart") as Extract<Component, { type: "chart" }>;
    expect(chart.kind).toBe("line");
    expect(chart.series).toHaveLength(2);
    expect(chart.series[0].name).toBe("API");
    expect(chart.series[0].points).toHaveLength(7);
    expect(chart.series[0].points[0]).toEqual({ label: "Mon", value: 120 });
    expect(chart.series[1].points[6].value).toBe(110);
    expect(chart.reference_lines?.[0]).toMatchObject({ value: 150, label: "Target" });
  });

  it("fills missing series values with 0 and caps series at 4 / points at 120", () => {
    const v = compareLine({ categories: ["a", "b"], series: [{ name: "s", values: [1] }] });
    const chart = findByType(v, "chart") as Extract<Component, { type: "chart" }>;
    expect(chart.series[0].points[1].value).toBe(0);
    const big = compareLine({
      categories: Array.from({ length: 200 }, (_, i) => `c${i}`),
      series: Array.from({ length: 6 }, (_, i) => ({ name: `s${i}`, values: [] })),
    });
    const bc = findByType(big, "chart") as Extract<Component, { type: "chart" }>;
    expect(bc.series).toHaveLength(4);
    expect(bc.series[0].points).toHaveLength(120);
  });
});

describe("whatIfCalculator", () => {
  it("bounds the model and emits three sliders + KPI + chart + reactive grid", () => {
    expect(whatIf.model).toEqual({ base: 50000, rate_pct: 7, years: 8 });
    const bars = components(whatIf).filter((c) => c.type === "control_bar");
    expect(bars).toHaveLength(3);
    const binds = bars.map((b) => (b as { bind: string }).bind);
    expect(binds).toEqual(["base", "rate_pct", "years"]);
    expect(findByType(whatIf, "stat_grid")).toBeDefined();
    expect(findByType(whatIf, "chart")).toBeDefined();
    const matrix = findByType(whatIf, "matrix_grid") as Extract<Component, { type: "matrix_grid" }>;
    expect(matrix.columns).toBe(MAX_COMPOUND_YEARS + 1);
    expect(matrix.cells).toHaveLength(MAX_COMPOUND_YEARS + 1);
  });

  it("accepts rate (percent) with ratePct as an alias and sane defaults", () => {
    expect(whatIfCalculator({ rate: 5 }).model?.rate_pct).toBe(5);
    expect(whatIfCalculator({ ratePct: 6 }).model?.rate_pct).toBe(6);
    expect(whatIfCalculator({ rate: 5, ratePct: 9 }).model?.rate_pct).toBe(5);
    expect(whatIfCalculator().model).toMatchObject({ base: 50000, rate_pct: 7, years: MAX_COMPOUND_YEARS });
  });

  it("all $expr nodes pass static validation and evaluate against the initial model", () => {
    const exprs = collectExprs(whatIf);
    expect(exprs.length).toBeGreaterThan(10);
    for (const expr of exprs) {
      const checked = validateExprNode(expr);
      expect(checked.ok, JSON.stringify(expr)).toBe(true);
      // The exhaustive sweep checks semantic correctness; the evaluator's strict 1 ms wall-clock
      // budget (an anti-abuse guard covered by view-expr.test.ts) is relaxed here so a loaded CI
      // worker's scheduling stall cannot false-fail this correctness sweep. The headline bindings
      // below are additionally asserted against the default budget.
      const res = evalExpr(expr, whatIf.model as DataModelMap, { budgetMs: 100 });
      expect(res.ok, res.error ?? "").toBe(true);
      expect(Number.isNaN(res.value as number)).toBe(false);
    }
  });

  it("computes the compound final balance correctly via the KPI binding", () => {
    const grid = findByType(whatIf, "stat_grid") as Extract<Component, { type: "stat_grid" }>;
    const finalBinding = grid.stats[0].value;
    const res = evalExpr(finalBinding, whatIf.model as DataModelMap);
    expect(res.ok).toBe(true);
    // 50000 * 1.07^8 = 85909.307... formatted to 2 decimals with currency prefix.
    expect(res.value).toBe("$85909.31");

    // Slider state change: 10000 at 10% for 3 years -> 13310.
    const changed = evalExpr(finalBinding, { base: 10000, rate_pct: 10, years: 3 });
    expect(changed.value).toBe("$13310.00");

    // Horizon shorter than max years must not compound beyond the selected year.
    const oneYear = evalExpr(finalBinding, { base: 10000, rate_pct: 10, years: 1 });
    expect(oneYear.value).toBe("$11000.00");
  });

  it("recomputes through the real resolveItemBindings path for stat + matrix", () => {
    const gridItem = components(whatIf).find((c) => c.type === "stat_grid") as unknown as Record<string, unknown>;
    const resolved = resolveItemBindings(gridItem, { base: 10000, rate_pct: 10, years: 3 });
    const stats = resolved.stats as { label: string; value: string }[];
    expect(stats[0].value).toBe("$13310.00");
    expect(stats[1].value).toBe("$3310.00"); // interest
    expect(stats[2].value).toBe("1.33x"); // multiple

    const matrixItem = components(whatIf).find((c) => c.type === "matrix_grid") as unknown as Record<string, unknown>;
    const resolvedMatrix = resolveItemBindings(matrixItem, { base: 10000, rate_pct: 10, years: 3 });
    const cells = resolvedMatrix.cells as { label: string; value: string; active: boolean }[];
    expect(cells[0].value).toBe("$10000");
    expect(cells[3].value).toBe("$13310");
    expect(cells[3].active).toBe(true);
    expect(cells[2].active).toBe(false);
  });

  it("respects a smaller configured maxYears within the AST budget", () => {
    const v = whatIfCalculator({ maxYears: 3, base: 1000, ratePct: 5, years: 3 });
    const exprs = collectExprs(v);
    for (const expr of exprs) {
      const checked = validateExprNode(expr);
      expect(checked.ok).toBe(true);
    }
    const errors = schemaErrors(v);
    expect(errors).toEqual([]);
  });
});

describe("mechanismDiagram", () => {
  it("emits a schema-valid diagram with view_box, safe paths and bounded primitives", () => {
    const diagram = findByType(mechanism, "diagram") as Extract<Component, { type: "diagram" }>;
    expect(diagram.alt.length).toBeGreaterThan(0);
    expect(diagram.view_box).toHaveLength(4);
    expect(diagram.nodes.length).toBeGreaterThan(0);
    expect(diagram.nodes.length).toBeLessThanOrEqual(128);
    const safe = /^[MmLlHhVvCcSsQqTtAaZz0-9eE.,+\-\s]+$/;
    for (const n of diagram.nodes) {
      if (n.kind === "path" && n.d) expect(safe.test(n.d), n.d).toBe(true);
      expect(["rect", "circle", "line", "path", "text", "group"]).toContain(n.kind);
    }
  });

  it("lays boxes out without overlapping fill rectangles", () => {
    const diagram = findByType(mechanism, "diagram") as Extract<Component, { type: "diagram" }>;
    const fills = diagram.nodes.filter((n) => n.kind === "rect" && n.fill_color !== undefined) as {
      x: number; y: number; w: number; h: number;
    }[];
    // One fill rect per node; pairs share geometry with outline rects, so compare fills only.
    expect(fills).toHaveLength(4);
    for (let i = 0; i < fills.length; i += 1) {
      for (let j = i + 1; j < fills.length; j += 1) {
        const a = fills[i];
        const b = fills[j];
        const overlap = a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;
        expect(overlap, `${a.x},${a.y} vs ${b.x},${b.y}`).toBe(false);
      }
    }
  });
});

describe("causeEffectFlow", () => {
  it("builds a numbered linear flow diagram", () => {
    const diagram = findByType(flow, "diagram") as Extract<Component, { type: "diagram" }>;
    expect(diagram.nodes.length).toBeLessThanOrEqual(128);
    const numbers = diagram.nodes.filter((n) => n.kind === "text" && typeof n.text === "string" && /^[1-4]$/.test(n.text));
    expect(numbers).toHaveLength(4);
    const paths = diagram.nodes.filter((n) => n.kind === "path" && n.d?.startsWith("M"));
    // 3 connectors each with a curve + arrowhead.
    expect(paths.length).toBe(6);
  });

  it("caps steps to a bounded count", () => {
    const v = causeEffectFlow({ steps: Array.from({ length: 30 }, (_, i) => ({ title: `Step ${i}` })) });
    const errors = schemaErrors(v);
    expect(errors).toEqual([]);
  });
});

describe("dataTable", () => {
  it("builds a table with string rows and aligned columns", () => {
    const tbl = findByType(table, "table") as Extract<Component, { type: "table" }>;
    expect(tbl.columns).toHaveLength(4);
    expect(tbl.rows).toHaveLength(3);
    expect(tbl.rows[0]).toEqual(["Revenue", "1.2M", "1.4M", "up"]);
    expect(tbl.sortable).toBe(true);
  });

  it("normalizes non-string cells and pads rows to column count", () => {
    const v = dataTable({ columns: ["A", "B"], rows: [[1, true, "extra"], [null]] });
    const t = findByType(v, "table") as Extract<Component, { type: "table" }>;
    expect(t.rows[0]).toEqual(["1", "true"]);
    expect(t.rows[1]).toEqual(["", ""]);
  });

  it("caps to 8 columns and 100 rows for schema validity", () => {
    const v = dataTable({
      columns: Array.from({ length: 12 }, (_, i) => `c${i}`),
      rows: Array.from({ length: 140 }, (_, r) => Array.from({ length: 12 }, (_, c) => `${r}-${c}`)),
    });
    const t = findByType(v, "table") as Extract<Component, { type: "table" }>;
    expect(t.columns).toHaveLength(8);
    expect(t.rows).toHaveLength(100);
  });
});
