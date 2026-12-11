import { findLeadingContextBlocks } from "./compatibility";
import { tagAttrs } from "./turns";
import type { Item } from "./types";
import type { ContextBreakdownCategory, SessionContextBreakdown } from "./session-insights";

export const INSPECTOR_BUCKETS = ["system_and_rules", "tools_and_mcp", "persona_context", "turns_and_outputs"] as const;
export type InspectorBucketKey = typeof INSPECTOR_BUCKETS[number];
export const PREVIEW_LIMIT = 6000;
export const SEGMENT_LIMIT = 80;
const CONTEXT_SCAN_LIMIT = 64_000;
export interface ContextSegment {
  id: string;
  label?: string;
  kind: "runtime" | "system" | "tools" | "context" | "recovery" | "user" | "assistant" | "tool" | "other";
  flag: "estimated" | "R--" | "INJ" | "RW+";
  weight: number;
  tokens: number;
  itemId?: string;
  parts: { text?: string; input?: Record<string, unknown> }[];
  truncated?: boolean;
}
export interface InspectorCategory extends Omit<ContextBreakdownCategory, "key"> { key: InspectorBucketKey }
export interface InspectorBreakdown extends Omit<SessionContextBreakdown, "segments" | "topConsumer"> {
  segments: InspectorCategory[];
  topConsumer: InspectorCategory | null;
}
export interface InspectorBucket { key: InspectorBucketKey; segments: ContextSegment[]; tokens: number }

/** Stop traversing before serializing: slicing JSON.stringify afterwards still visits huge inputs. */
export function payloadPreview(value: unknown): { text: string; truncated: boolean } {
  if (typeof value === "string") return { text: value.slice(0, PREVIEW_LIMIT), truncated: value.length > PREVIEW_LIMIT };
  let text = "", visited = 0, truncated = false;
  const seen = new Set<object>();
  const append = (s: string) => {
    const room = PREVIEW_LIMIT - text.length;
    text += s.slice(0, room);
    if (s.length > room) truncated = true;
  };
  const visit = (v: unknown, depth: number) => {
    if (text.length >= PREVIEW_LIMIT || ++visited > 256 || depth > 8) { truncated = true; return; }
    if (v === null || typeof v !== "object") {
      if (typeof v === "string" && v.length > PREVIEW_LIMIT) truncated = true;
      append(JSON.stringify(typeof v === "string" ? v.slice(0, PREVIEW_LIMIT) : v) ?? "null");
      return;
    }
    if (seen.has(v)) { truncated = true; return; }
    seen.add(v);
    const array = Array.isArray(v);
    append(array ? "[" : "{");
    let count = 0;
    for (const key in v) {
      if (!Object.hasOwn(v, key)) continue;
      if (text.length >= PREVIEW_LIMIT || visited >= 256) { truncated = true; break; }
      if (count++) append(", ");
      if (!array) append(JSON.stringify(key.slice(0, PREVIEW_LIMIT)) + ": ");
      visit((v as Record<string, unknown>)[key], depth + 1);
    }
    append(array ? "]" : "}");
    seen.delete(v);
  };
  visit(value, 0);
  return { text, truncated };
}

export function segmentPreview(segment: ContextSegment): { text: string; truncated: boolean } {
  let text = "", truncated = Boolean(segment.truncated);
  for (const part of segment.parts) {
    const preview = payloadPreview(part.input ?? part.text ?? "");
    const next = (text ? "\n\n" : "") + preview.text;
    const room = PREVIEW_LIMIT - text.length;
    text += next.slice(0, room);
    truncated ||= preview.truncated || next.length > room;
    if (text.length >= PREVIEW_LIMIT) { truncated ||= part !== segment.parts.at(-1); break; }
  }
  return { text, truncated };
}

/** Presentation only: loaded transcript weights are not runtime token or prompt-cache telemetry. */
export function buildContextInspector(items: readonly Item[], reported?: SessionContextBreakdown | null, window?: number) {
  const buckets: InspectorBucket[] = INSPECTOR_BUCKETS.map(key => ({ key, segments: [], tokens: 0 }));
  const bucket = (key: InspectorBucketKey) => buckets.find(b => b.key === key)!;
  const weights = new Map<InspectorBucketKey, number>();
  const tools = new Map<string, ContextSegment>();
  const names = new Set<string>();
  const top: ContextSegment[] = [];
  let limited = false;
  const rank = (segment: ContextSegment) => {
    const old = top.indexOf(segment);
    if (old >= 0) top.splice(old, 1);
    const at = top.findIndex(s => s.weight < segment.weight);
    top.splice(at < 0 ? top.length : at, 0, segment);
    if (top.length > 5) top.pop();
  };
  const add = (key: InspectorBucketKey, segment: ContextSegment) => {
    weights.set(key, (weights.get(key) ?? 0) + segment.weight);
    const list = bucket(key).segments;
    if (list.length < SEGMENT_LIMIT) list.push(segment);
    else {
      limited = true;
      let rest = list.at(-1)!;
      if (rest.kind !== "other") {
        rest = { id: key + "-other", kind: "other", flag: "estimated", weight: 0, tokens: 0, parts: [] };
        list.push(rest);
      }
      rest.weight += segment.weight;
    }
  };
  for (const item of items) {
    if (item.kind === "tool_result" && item.tool_use_id && tools.has(item.tool_use_id)) {
      const call = tools.get(item.tool_use_id)!;
      const weight = (item.text?.length ?? 0) / 4;
      call.weight += weight;
      if (call.parts.length < 16) call.parts.push({ text: item.text });
      else call.truncated = true;
      weights.set("turns_and_outputs", (weights.get("turns_and_outputs") ?? 0) + weight);
      const rest = bucket("turns_and_outputs").segments.find(s => s.kind === "other");
      if (rest && !bucket("turns_and_outputs").segments.includes(call)) rest.weight += weight;
      rank(call);
      continue;
    }
    const input = item.tool_input ? payloadPreview(item.tool_input) : null;
    const segment: ContextSegment = {
      id: item.id, kind: item.kind === "tool_use" || item.kind === "tool_result" ? "tool" : item.role,
      flag: item.role === "system" ? "R--" : "RW+", label: item.tool_name?.slice(0, 160), itemId: item.id,
      weight: ((item.text?.length ?? 0) + (input?.text.length ?? 0)) / 4, tokens: 0,
      parts: [{ text: item.text }, ...(input ? [{ text: input.text }] : [])], truncated: input?.truncated,
    };
    if (item.kind === "tool_use") {
      if (item.tool_use_id) tools.set(item.tool_use_id, segment);
      if (item.tool_name && names.size < SEGMENT_LIMIT) names.add(item.tool_name.slice(0, 160));
    }
    if (item.injected || item.compact || item.kind === "recap") {
      segment.kind = item.compact || item.kind === "recap" ? "recovery" : "context";
      segment.flag = "INJ";
      segment.label = item.injected?.title?.slice(0, 160);
      if (!item.text && item.injected) {
        const text = [item.injected.line, item.injected.detail].filter(Boolean).join("\n");
        segment.parts = [{ text }];
        segment.weight = text.length / 4;
      }
      add("persona_context", segment);
      continue;
    }
    if (item.role === "user" && item.kind === "text" && item.text) {
      const { blocks, end } = findLeadingContextBlocks(item.text.slice(0, CONTEXT_SCAN_LIMIT));
      limited ||= item.text.length > CONTEXT_SCAN_LIMIT;
      for (const [i, block] of blocks.entries()) {
        const attrs = tagAttrs(block.attrs);
        add("persona_context", {
          id: item.id + "-context-" + i, kind: attrs.kind === "compaction-recovery" ? "recovery" : "context", flag: "INJ",
          label: attrs.title?.slice(0, 160), itemId: item.id, weight: (block.end - block.start) / 4, tokens: 0,
          parts: [{ text: item.text.slice(block.start, block.end) }],
        });
      }
      segment.parts[0] = { text: item.text.slice(end) };
      segment.weight = (item.text.length - end) / 4;
    }
    if (segment.weight > 0 || item.kind === "tool_use") add(item.role === "system" ? "system_and_rules" : "turns_and_outputs", segment);
    if (segment.weight > 0 && (segment.kind === "tool" || segment.kind === "user" || segment.kind === "assistant")) rank(segment);
  }
  const raw = (key: string) => reported?.segments.find(s => s.key === key)?.tokens ?? 0;
  const personaWeight = weights.get("persona_context") ?? 0;
  const turnsWeight = weights.get("turns_and_outputs") ?? 0;
  const historyTokens = raw("conversation") + raw("tool_outputs");
  const personaTokens = reported ? Math.min(raw("conversation"), Math.round(historyTokens * personaWeight / (personaWeight + turnsWeight || 1))) : Math.ceil(personaWeight);
  const totals: Record<InspectorBucketKey, number> = {
    system_and_rules: reported ? raw("system_and_rules") : Math.ceil(weights.get("system_and_rules") ?? 0),
    tools_and_mcp: raw("tools_and_mcp"), persona_context: personaTokens,
    turns_and_outputs: reported ? historyTokens - personaTokens : Math.ceil(turnsWeight),
  };
  for (const b of buckets) {
    b.tokens = totals[b.key];
    const visible = weights.get(b.key) ?? 0;
    if (b.key === "system_and_rules" || b.key === "tools_and_mcp") {
      b.segments.unshift({ id: b.key + "-runtime", kind: "runtime", flag: "estimated", weight: Math.max(0, b.tokens - visible), tokens: 0, parts: [] });
    }
    const totalWeight = b.segments.reduce((n, s) => n + s.weight, 0);
    let cumulative = 0, allocated = 0;
    for (const s of b.segments) {
      cumulative += s.weight;
      const next = totalWeight ? Math.round(b.tokens * cumulative / totalWeight) : 0;
      s.tokens = next - allocated;
      allocated = next;
    }
    if (b.key === "tools_and_mcp" && names.size) b.segments.push({ id: "observed-tools", kind: "tools", flag: "estimated", weight: 0, tokens: 0, parts: [{ text: [...names].join("\n") }] });
  }
  for (const s of top) {
    if (!bucket("turns_and_outputs").segments.includes(s)) s.tokens = turnsWeight ? Math.round(totals.turns_and_outputs * s.weight / turnsWeight) : 0;
  }
  const occupiedTokens = buckets.reduce((n, b) => n + b.tokens, 0);
  const capacity = typeof window === "number" && Number.isFinite(window) && window > 0 ? window : 0;
  const totalTokens = reported?.totalTokens || (capacity ? Math.max(capacity, occupiedTokens) : 0);
  const freeTokens = reported?.freeTokens ?? (capacity ? Math.max(0, capacity - occupiedTokens) : null);
  const categories = buckets.map(b => ({ key: b.key, tokens: b.tokens, windowShare: totalTokens ? 100 * b.tokens / totalTokens : 0, usedShare: occupiedTokens ? 100 * b.tokens / occupiedTokens : 0 }));
  const breakdown: InspectorBreakdown = {
    source: "estimated", segments: categories, occupiedTokens, totalTokens,
    freeTokens, freeShare: reported?.freeShare ?? (freeTokens !== null && totalTokens ? 100 * freeTokens / totalTokens : null),
    autoCompactThreshold: reported?.autoCompactThreshold ?? null, autoCompactShare: reported?.autoCompactShare ?? null,
    topConsumer: categories.reduce<InspectorCategory | null>((best, s) => s.tokens > (best?.tokens ?? 0) ? s : best, null),
  };
  return { buckets, breakdown, top, limited };
}
