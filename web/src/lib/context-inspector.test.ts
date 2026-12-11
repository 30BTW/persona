import { describe, expect, it } from "vitest";
import { buildContextInspector, payloadPreview, PREVIEW_LIMIT, SEGMENT_LIMIT, segmentPreview } from "./context-inspector";
import { normalizeContextBreakdown } from "./session-insights";
import type { Item } from "./types";
const item = (id: string, text: string, fields: Partial<Item> = {}): Item => ({ id, seq: 1, role: "user", kind: "text", text, ...fields });
const reported = normalizeContextBreakdown({ source: "exact", system_and_rules: 100, tools_and_mcp: 200, conversation: 400, tool_outputs: 300, auto_compact_threshold: 800 }, 1000)!;

describe("context inspector projection", () => {
  it("conserves reported totals, marks attribution estimated and preserves the compact threshold", () => {
    const data = buildContextInspector([item("u", '<persona-context kind="memory" title="Saved context">remember this</persona-context>hello')], reported);
    expect(data.breakdown.occupiedTokens).toBe(1000);
    expect(data.breakdown.source).toBe("estimated");
    expect(data.breakdown.autoCompactShare).toBe(80);
    expect(data.buckets[2].segments[0]).toMatchObject({ label: "Saved context", flag: "INJ", itemId: "u" });
    expect(segmentPreview(data.buckets[3].segments[0]).text).toBe("hello");
    expect(data.buckets[2].tokens + data.buckets[3].tokens).toBe(700);
    expect(data.buckets[0].segments[0]).toMatchObject({ kind: "runtime", flag: "estimated", parts: [] });
  });
  it("uses only visible sources and distinguishes system text, injections and recovery", () => {
    const data = buildContextInspector([
      item("s", "actual rule", { role: "system" }),
      item("i", "", { injected: { kind: "system", title: "Notice", line: "actual notice" } }),
      item("r", '<persona-context kind="compaction-recovery">actual recovery</persona-context>continue'),
      item("quoted", 'quote: <persona-context kind="memory">not an injection</persona-context>'),
    ]);
    expect(segmentPreview(data.buckets[0].segments[1]).text).toBe("actual rule");
    expect(data.buckets[2].segments.map(s => s.kind)).toEqual(["context", "recovery"]);
    expect(segmentPreview(data.buckets[2].segments[0]).text).toBe("actual notice");
    expect(data.buckets[3].segments.at(-1)?.id).toBe("quoted");
  });
  it("pairs tool input and output without double-counting and ranks the heaviest calls stably", () => {
    const data = buildContextInspector([
      item("small", "hi"),
      item("call", "", { role: "assistant", kind: "tool_use", tool_name: "mcp__files__read", tool_use_id: "tool1", tool_input: { path: "notes.txt" } }),
      item("result", "x".repeat(1000), { role: "user", kind: "tool_result", tool_use_id: "tool1" }),
      item("orphan", "orphan output", { kind: "tool_result", tool_use_id: "missing" }),
    ], reported);
    expect(data.top[0].id).toBe("call");
    expect(data.buckets[3].segments.map(s => s.id)).toEqual(["small", "call", "orphan"]);
    expect(segmentPreview(data.top[0]).text).toContain('"path": "notes.txt"');
    expect(segmentPreview(data.top[0]).text).toContain("x".repeat(1000));
    expect(segmentPreview(data.buckets[1].segments[1]).text).toBe("mcp__files__read");
    expect(data.buckets[1].segments[1].tokens).toBe(0);
  });
  it("does not interpret tool output as a user context injection", () => {
    const data = buildContextInspector([item("out", '<persona-context kind="memory">tool output only</persona-context>', { kind: "tool_result" })]);
    expect(data.buckets[2].segments).toEqual([]);
    expect(data.buckets[3].segments[0].id).toBe("out");
  });
  it("keeps empty and unavailable payloads honest", () => {
    const data = buildContextInspector([]);
    expect(data.breakdown.occupiedTokens).toBe(0);
    expect(data.buckets[2].segments).toEqual([]);
    expect(data.top).toEqual([]);
    expect(segmentPreview(data.buckets[0].segments[0])).toEqual({ text: "", truncated: false });
    const partial = buildContextInspector([item("u", "12345678")], null, 100);
    expect(partial.breakdown.freeTokens).toBeNull();
    expect(partial.breakdown.freeShare).toBeNull();
  });
  it("bounds segment rendering but keeps late large calls and their matching outputs in the totals", () => {
    const messages = Array.from({ length: SEGMENT_LIMIT + 10 }, (_, i) => item("u" + i, "small"));
    messages.push(item("late", "", { role: "assistant", kind: "tool_use", tool_name: "read", tool_use_id: "late", tool_input: { file: "notes" } }));
    messages.push(item("out", "x".repeat(10000), { kind: "tool_result", tool_use_id: "late" }));
    const data = buildContextInspector(messages, reported);
    expect(data.limited).toBe(true);
    expect(data.buckets[3].segments.length).toBe(SEGMENT_LIMIT + 1);
    expect(data.buckets[3].segments.at(-1)?.weight).toBeGreaterThan(2500);
    expect(data.top[0]).toMatchObject({ id: "late", itemId: "late" });
    expect(data.top[0].tokens).toBeGreaterThan(0);
    expect(data.top.length).toBeLessThanOrEqual(5);
    expect(data.buckets[3].segments.reduce((n, s) => n + s.tokens, 0)).toBe(data.buckets[3].tokens);
  });
});

describe("bounded payload preview", () => {
  it("limits strings, wide objects, deep objects and cycles before rendering", () => {
    expect(payloadPreview("x".repeat(100000))).toEqual({ text: "x".repeat(PREVIEW_LIMIT), truncated: true });
    expect(payloadPreview(Object.fromEntries(Array.from({ length: 10000 }, (_, i) => [i, i]))).truncated).toBe(true);
    const cycle: Record<string, unknown> = {}; cycle.self = cycle;
    expect(payloadPreview(cycle).truncated).toBe(true);
    const deep = Array.from({ length: 20 }).reduce<object>(v => ({ v }), {});
    expect(payloadPreview(deep).truncated).toBe(true);
    const nested = payloadPreview({ body: "x".repeat(100000) });
    expect(nested.text.length).toBeLessThanOrEqual(PREVIEW_LIMIT);
    expect(nested.truncated).toBe(true);
  });
});
