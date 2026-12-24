import { describe, expect, it } from "vitest";
import {
  activeSegmentItems,
  buildContextInspector,
  formatToolPayload,
  parseContextBlock,
  payloadPreview,
  PREVIEW_LIMIT,
  SEGMENT_LIMIT,
  segmentPreview,
} from "./context-inspector";
import { normalizeContextBreakdown } from "./session-insights";
import type { Item } from "./types";
const item = (id: string, text: string, fields: Partial<Item> = {}): Item => ({ id, seq: 1, role: "user", kind: "text", text, ...fields });
const reported = normalizeContextBreakdown({ source: "exact", system_and_rules: 100, tools_and_mcp: 200, conversation: 400, tool_outputs: 300, auto_compact_threshold: 800 }, 1000)!;

describe("context inspector projection", () => {
  it("attributes skills inside system usage and separates handoff and supervision on the same input", () => {
    const handoff = '<persona-context kind="engine-switch">' + "h".repeat(9000) + '</persona-context>';
    const data = buildContextInspector([item("input", handoff + "Notice", { source: { kind: "supervision" } })],
      reported, 1000, false, {
        skills: [{ id: "one", name: "check", label: "check", scope: "user", preview: "body", estimated_tokens: 15, truncated: false }],
        rules: [{ id: "rule", label: "AGENTS.md", scope: "workspace", preview: "rule", estimated_tokens: 20, truncated: false }],
      });
    expect(data.buckets.map(b => b.key)).toEqual(["system_and_rules", "skills", "tools_and_mcp", "injections", "turns_and_outputs"]);
    expect(data.breakdown.occupiedTokens).toBe(1000);
    expect(data.buckets[0].segments.map(s => s.tokens)).toEqual([20, 65]);
    expect(data.buckets[1].tokens).toBe(15);
    expect(data.buckets[3].segments.map(s => segmentPreview(s).text)).toEqual([handoff, "Notice"]);
  });

  it("keeps category totals authoritative when estimates overlap or totals are missing", () => {
    const partial = normalizeContextBreakdown({ source: "estimated", system_and_rules: 20,
      rule_sources: [{ label: "AGENTS.md", estimated_tokens: 25 }],
      mcp_servers: [{ name: "notes", eager_tools: 0, lazy_tools: 0, estimated_tokens: 0, configured_only: true }],
    });
    const data = buildContextInspector([], partial);
    expect(data.breakdown.occupiedTokens).toBe(20);
    expect(data.buckets[0]).toMatchObject({ tokens: 20, segments: [{ label: "AGENTS.md", tokens: 25 }] });
    expect(data.buckets[2].unavailable).toBe(true);
    expect(data.buckets[2].segments[0].server).toEqual(partial?.mcpServers?.[0]);
  });

  it("distinguishes missing telemetry from zero, including recorded labels without measurements", () => {
    const partial = normalizeContextBreakdown({ source: "estimated", conversation: 3000, tool_outputs: 37000, free: 60000 }, 100000)!;
    const data = buildContextInspector([item("s", "Recorded event", { role: "system" })], partial);
    expect(data.breakdown.partial).toBe(true);
    expect(data.buckets.filter(b => b.unavailable).map(b => b.key)).toEqual(["system_and_rules", "skills", "tools_and_mcp", "injections"]);
    expect(data.breakdown.occupiedTokens).toBe(40000);
    expect(data.breakdown.freeShare).toBe(60);
    const zero = normalizeContextBreakdown({ source: "estimated", system_and_rules: 0, tools_and_mcp: 0, conversation: 3000, tool_outputs: 37000 }, 100000)!;
    const known = buildContextInspector([], zero);
    expect(known.breakdown.partial).toBe(false);
    expect(known.buckets[0]).toMatchObject({ tokens: 0, unavailable: false });
    expect(known.buckets[2]).toMatchObject({ tokens: 0, unavailable: false });
  });

  it("separates results from calls without inflating the weight of an injected block", () => {
    const items = [
      item("u", '<persona-context kind="memory">note</persona-context>hello'),
      item("call", "question", { role: "assistant", kind: "tool_use", tool_name: "read", tool_use_id: "c" }),
      item("output", "answer", { kind: "tool_result", tool_use_id: "c" }),
    ];
    const data = buildContextInspector(items, reported, 1000, true);
    const [, , , persona, conversation, outputs] = data.buckets;
    expect(data.breakdown.occupiedTokens).toBe(1000);
    expect(persona.tokens + conversation.tokens).toBe(400);
    expect(conversation.segments.map(s => s.id)).toEqual(["u", "call"]);
    expect(outputs).toMatchObject({ key: "tool_outputs", tokens: 300, segments: [{ id: "output", label: "read", tokens: 300 }] });
    expect(segmentPreview(outputs.segments[0]).text).toBe("answer");
    expect(data.top.find(s => s.id === "output")?.bucket).toBe("tool_outputs");
    const lessOutput = normalizeContextBreakdown({ source: "estimated", conversation: 400, tool_outputs: 0 }, 1000)!;
    expect(buildContextInspector(items, lessOutput, 1000, true).buckets[3].tokens).toBe(persona.tokens);
  });

  it("uses the current window reading for headroom when only some sources report counts", () => {
    const data = normalizeContextBreakdown({ source: "estimated", conversation: 9000 }, 100000, 40000)!;
    expect(data.freeTokens).toBe(60000);
    expect(data.segments[0].windowShare).toBeCloseTo(9);
    const split = buildContextInspector([], data, 100000, true);
    expect(split.buckets.find(b => b.key === "tool_outputs")?.unavailable).toBe(true);
  });

  it("conserves reported totals, marks attribution estimated and preserves the compact threshold", () => {
    const data = buildContextInspector([item("u", '<persona-context kind="memory" title="Saved context">remember this</persona-context>hello')], reported);
    expect(data.breakdown.occupiedTokens).toBe(1000);
    expect(data.breakdown.source).toBe("estimated");
    expect(data.breakdown.autoCompactShare).toBe(80);
    expect(data.buckets[3].segments[0]).toMatchObject({ label: "Saved context", flag: "INJ", itemId: "u" });
    expect(segmentPreview(data.buckets[4].segments[0]).text).toBe("hello");
    expect(data.buckets[3].tokens + data.buckets[4].tokens).toBe(700);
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
    expect(data.buckets[3].segments.map(s => s.kind)).toEqual(["context", "recovery"]);
    expect(segmentPreview(data.buckets[3].segments[0]).text).toBe("actual notice");
    expect(data.buckets[4].segments.at(-1)?.id).toBe("quoted");
  });
  it("pairs tool input and output without double-counting and ranks the heaviest calls stably", () => {
    const data = buildContextInspector([
      item("small", "hi"),
      item("call", "", { role: "assistant", kind: "tool_use", tool_name: "mcp__files__read", tool_use_id: "tool1", tool_input: { path: "notes.txt" } }),
      item("result", "x".repeat(1000), { role: "user", kind: "tool_result", tool_use_id: "tool1" }),
      item("orphan", "orphan output", { kind: "tool_result", tool_use_id: "missing" }),
    ], reported);
    expect(data.top[0].id).toBe("call");
    expect(data.buckets[4].segments.map(s => s.id)).toEqual(["small", "call", "orphan"]);
    expect(segmentPreview(data.top[0]).text).toContain('"path": "notes.txt"');
    expect(segmentPreview(data.top[0]).text).toContain("x".repeat(1000));
    expect(segmentPreview(data.buckets[2].segments[1]).text).toBe("mcp__files__read");
    expect(data.buckets[2].segments[1].tokens).toBe(0);
  });
  it("does not interpret tool output as a user context injection", () => {
    const data = buildContextInspector([item("out", '<persona-context kind="memory">tool output only</persona-context>', { kind: "tool_result" })]);
    expect(data.buckets[3].segments).toEqual([]);
    expect(data.buckets[4].segments[0].id).toBe("out");
  });
  it("keeps empty and unavailable payloads honest", () => {
    const data = buildContextInspector([]);
    expect(data.breakdown.occupiedTokens).toBe(0);
    expect(data.buckets[3].segments).toEqual([]);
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
    expect(data.buckets[4].segments.length).toBe(SEGMENT_LIMIT + 1);
    expect(data.buckets[4].segments.at(-1)?.weight).toBeGreaterThan(2500);
    expect(data.top[0]).toMatchObject({ id: "late", itemId: "late" });
    expect(data.top[0].tokens).toBeGreaterThan(0);
    expect(data.top.length).toBeLessThanOrEqual(5);
    expect(data.buckets[4].segments.reduce((n, s) => n + s.tokens, 0)).toBe(data.buckets[4].tokens);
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

describe("active-segment scoping, runtime injections, formatting and send order", () => {
  it("excludes retired and prior-segment items when a logical conversation switches engines", () => {
    const merged: Item[] = [
      item("old-u1", '<persona-context kind="owner-request">Old channel prompt</persona-context>Earlier AGY question', { retired_segment: true }),
      item("old-tool", "", { role: "assistant", kind: "tool_use", tool_name: "mcp__old__search", tool_use_id: "t-old", retired_segment: true }),
      item("old-res", "Old tool output", { kind: "tool_result", tool_use_id: "t-old", retired_segment: true }),
      item("segment:seg2:u1", "New Codex question"),
      item("segment:seg2:t1", "", { role: "assistant", kind: "tool_use", tool_name: "mcp__persona__kb_search", tool_use_id: "t-new", tool_input: { q: "notes" } }),
      item("segment:seg2:r1", '{"hits":2}', { kind: "tool_result", tool_use_id: "t-new" }),
    ];
    const data = buildContextInspector(merged, reported, 1000, true, {
      active_segment_id: "seg2",
      active_segment_ordinal: 2,
      injections: [{
        id: "runtime-injection-0",
        label: "Conversation continuity",
        scope: "runtime",
        kind: "context",
        estimated_tokens: 45,
        preview: "Switched from agy to codex.",
        truncated: false,
      }],
    });
    const allIds = data.buckets.flatMap(b => b.segments.map(s => s.id));
    expect(allIds).not.toContain("old-u1");
    expect(allIds).not.toContain("old-u1-context-0");
    expect(allIds).not.toContain("old-tool");
    expect(allIds).not.toContain("old-res");
    expect(data.buckets.find(b => b.key === "injections")?.segments.map(s => s.id)).toEqual(["runtime-injection-0"]);
    expect(data.buckets.find(b => b.key === "injections")?.segments[0].contextKind).toBe("handoff");
    expect(data.buckets.find(b => b.key === "conversation")?.segments.map(s => s.id)).toEqual(["segment:seg2:u1", "segment:seg2:t1"]);
    expect(data.buckets.find(b => b.key === "tool_outputs")?.segments.map(s => s.id)).toEqual(["segment:seg2:r1"]);
    const observed = data.buckets.find(b => b.key === "tools_and_mcp")?.segments.find(s => s.id === "observed-tools");
    expect(observed?.parts[0]?.text).toBe("mcp__persona__kb_search");
  });

  it("scopes by latest segment:<id>: prefix even when retired_segment is absent or across three segments", () => {
    const threeSegs: Item[] = [
      item("u1", "seg1 msg"),
      item("segment:seg2:u2", "seg2 msg"),
      item("segment:seg3:u3", "seg3 msg"),
      item("segment:seg3:a3", "seg3 reply", { role: "assistant" }),
    ];
    expect(activeSegmentItems(threeSegs).map(i => i.id)).toEqual(["segment:seg3:u3", "segment:seg3:a3"]);
    // When explicit active_segment_ordinal > 1 has no items yet, prior segment items still never bleed in.
    expect(activeSegmentItems([item("u1", "seg1 only")], { active_segment_id: "seg2", active_segment_ordinal: 2 })).toEqual([]);
    // Single-segment conversations keep all items unchanged.
    const single = [item("u1", "hello"), item("a1", "world", { role: "assistant" })];
    expect(activeSegmentItems(single).map(i => i.id)).toEqual(["u1", "a1"]);
  });

  it("deduplicates runtime injections already present in the first active user item", () => {
    const items = [
      item("segment:seg2:u1", '<persona-context kind="context" title="Conversation continuity">Previous notes</persona-context>Hi'),
    ];
    const data = buildContextInspector(items, reported, 1000, false, {
      injections: [{
        id: "runtime-injection-0",
        label: "Conversation continuity",
        scope: "runtime",
        kind: "context",
        estimated_tokens: 20,
        preview: "Previous notes",
        truncated: false,
      }],
    });
    expect(data.buckets.find(b => b.key === "injections")?.segments).toHaveLength(1);
  });

  it("builds sendOrder in strict model delivery order without hoisting top items", () => {
    const items = [
      item("u1", '<persona-context>Snapshot text</persona-context>First short question'),
      item("a1", "First reply", { role: "assistant" }),
      item("u2", "Very long second message " + "z".repeat(4000)),
    ];
    const data = buildContextInspector(items, reported, 1000, false, {
      rules: [{ id: "global-AGENTS.md", label: "AGENTS.md", scope: "global", estimated_tokens: 10, preview: "# Rule", truncated: false }],
      skills: [{ id: "skill-1", label: "plan", name: "plan", scope: "user", estimated_tokens: 5, preview: "Skill body", truncated: false }],
      mcp_servers: [{ name: "persona", eager_tools: 1, lazy_tools: 0, estimated_tokens: 5, eager_tool_names: ["kb_search"] }],
      memory_index: { id: "memory", label: "MEMORY.md", scope: "assistant", estimated_tokens: 8, preview: "Mem", truncated: false },
    });
    expect(data.top[0].id).toBe("u2");
    const ids = data.sendOrder.map(s => s.id);
    expect(ids.indexOf("global-AGENTS.md")).toBeLessThan(ids.indexOf("skill-1"));
    expect(ids.indexOf("skill-1")).toBeLessThan(ids.indexOf("mcp-persona"));
    expect(ids.indexOf("mcp-persona")).toBeLessThan(ids.indexOf("memory"));
    expect(ids.indexOf("memory")).toBeLessThan(ids.indexOf("u1-context-0"));
    expect(ids.indexOf("u1-context-0")).toBeLessThan(ids.indexOf("u1"));
    expect(ids.indexOf("u1")).toBeLessThan(ids.indexOf("a1"));
    expect(ids.indexOf("a1")).toBeLessThan(ids.indexOf("u2"));
  });

  it("parses persona-context blocks and formats JSON tool payloads safely", () => {
    const parsed = parseContextBlock('<persona-context kind="engine-switch" title="Handoff" from="agy" to="codex" model="gpt-5.4">\n# Summary\nDone\n</persona-context>');
    expect(parsed).toEqual({
      kind: "engine-switch",
      title: "Handoff",
      attrs: { kind: "engine-switch", title: "Handoff", from: "agy", to: "codex", model: "gpt-5.4" },
      body: "# Summary\nDone",
    });
    const pretty = formatToolPayload('{"path":"notes.txt","lines":[1,2]}');
    expect(pretty.isJson).toBe(true);
    expect(pretty.truncated).toBe(false);
    expect(pretty.text).toBe('{\n  "path": "notes.txt",\n  "lines": [\n    1,\n    2\n  ]\n}');

    const truncatedJson = formatToolPayload('{"path":"notes.txt","body":"unterminated');
    expect(truncatedJson.isJson).toBe(false);
    expect(truncatedJson.text).toBe('{"path":"notes.txt","body":"unterminated');
  });
});
