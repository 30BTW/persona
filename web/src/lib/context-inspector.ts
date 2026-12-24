import { findContextBlocks, findLeadingContextBlocks } from "./compatibility";
import { injectedOf } from "./injected";
import { tagAttrs } from "./turns";
import type { ContextMCPServer, ContextRuleSource, Item } from "./types";
import type { ContextBreakdownCategory, SessionContextBreakdown } from "./session-insights";

export const INSPECTOR_BUCKETS = ["system_and_rules", "skills", "tools_and_mcp", "injections", "turns_and_outputs"] as const;
const SPLIT_BUCKETS = ["system_and_rules", "skills", "tools_and_mcp", "injections", "conversation", "tool_outputs"] as const;
export type InspectorBucketKey = typeof INSPECTOR_BUCKETS[number] | typeof SPLIT_BUCKETS[number];
export const PREVIEW_LIMIT = 6000;
export const SEGMENT_LIMIT = 80;
const CONTEXT_SCAN_LIMIT = 64_000;
const SEGMENT_PREFIX_RE = /^segment:([^:]+):/;
const HANDOFF_TITLE_RE = /\b(conversation continuity|handoff|engine handoff|segment handoff)\b|接上旧主对话|对话延续|交接/i;

export type InjectionSemanticKind =
  | "handoff"
  | "recovery"
  | "snapshot"
  | "channel"
  | "supervision"
  | "task_notice"
  | "followup"
  | "memory"
  | "quote"
  | "forward"
  | "extension_event"
  | "context";

export interface ContextDocument extends ContextRuleSource {
  id: string;
  scope: "global" | "assistant" | "workspace" | "supervision" | "user" | "builtin" | "runtime";
  kind?: string;
  name?: string;
  description?: string;
  preview: string;
  truncated: boolean;
}
export interface ContextServer extends ContextMCPServer {
  eager_tool_names?: string[];
  lazy_tool_names?: string[];
}
export interface ContextDetail {
  rules?: ContextDocument[];
  skills?: ContextDocument[];
  memory_index?: ContextDocument;
  injections?: ContextDocument[];
  mcp_servers?: ContextServer[];
  active_segment_id?: string;
  active_segment_ordinal?: number;
  truncated?: boolean;
}

export interface ContextSegment {
  document?: ContextDocument;
  server?: ContextServer;
  bucket?: InspectorBucketKey;
  id: string;
  label?: string;
  kind: "runtime" | "system" | "tools" | "context" | "recovery" | "user" | "assistant" | "tool" | "other";
  contextKind?: InjectionSemanticKind;
  contextAttrs?: Record<string, string>;
  flag: "estimated" | "R--" | "INJ" | "RW+";
  weight: number;
  tokens: number;
  itemId?: string;
  parts: { text?: string; input?: Record<string, unknown>; role?: "input" | "output" }[];
  truncated?: boolean;
}
export interface InspectorCategory extends Omit<ContextBreakdownCategory, "key"> { key: InspectorBucketKey }
export interface InspectorBreakdown extends Omit<SessionContextBreakdown, "segments" | "topConsumer"> {
  segments: InspectorCategory[];
  topConsumer: InspectorCategory | null;
}
export interface InspectorBucket {
  unavailable?: boolean;
  key: InspectorBucketKey;
  segments: ContextSegment[];
  tokens: number;
}
export interface ParsedContextBlock {
  kind?: string;
  title?: string;
  attrs: Record<string, string>;
  body: string;
}

/** Extract the logical segment ID from a `segment:<id>:<source>` item ID, or null for unprefixed IDs. */
export function segmentPrefixOf(id: string): string | null {
  const match = SEGMENT_PREFIX_RE.exec(id);
  return match ? match[1] : null;
}

function hasEngineSwitchBlock(item: Item): boolean {
  if (item.role !== "user" || item.kind !== "text" || !item.text) return false;
  const { blocks } = findLeadingContextBlocks(item.text.slice(0, CONTEXT_SCAN_LIMIT));
  return blocks.some((b) => tagAttrs(b.attrs).kind === "engine-switch");
}

/** Restrict a merged logical feed to items belonging to the currently active runtime segment. */
export function activeSegmentItems(
  items: readonly Item[],
  detail?: Pick<ContextDetail, "active_segment_id" | "active_segment_ordinal">,
): Item[] {
  if (!items.length) return [];
  const live = items.filter((it) => !it.retired_segment);
  if (!live.length) return [];

  const explicitSeg = detail?.active_segment_id;
  const explicitOrd = detail?.active_segment_ordinal;
  if (explicitSeg) {
    if (explicitOrd === 1) {
      return live.filter((it) => segmentPrefixOf(it.id) === null);
    }
    let lastMatchedIdx = -1;
    for (let i = live.length - 1; i >= 0; i--) {
      if (segmentPrefixOf(live[i].id) === explicitSeg) {
        lastMatchedIdx = i;
        break;
      }
    }
    if ((explicitOrd ?? 0) > 1 || lastMatchedIdx >= 0) {
      if (lastMatchedIdx < 0) return [];
      return live.filter((it, idx) => {
        const pref = segmentPrefixOf(it.id);
        return pref === explicitSeg || (pref === null && idx > lastMatchedIdx);
      });
    }
  }

  let latestSeg: string | null = null;
  let lastScopedIdx = -1;
  for (let i = live.length - 1; i >= 0; i--) {
    const pref = segmentPrefixOf(live[i].id);
    if (pref) {
      latestSeg = pref;
      lastScopedIdx = i;
      break;
    }
  }
  if (latestSeg) {
    return live.filter((it, idx) => {
      const pref = segmentPrefixOf(it.id);
      return pref === latestSeg || (pref === null && idx > lastScopedIdx);
    });
  }

  for (let i = live.length - 1; i > 0; i--) {
    if (hasEngineSwitchBlock(live[i])) {
      return live.slice(i);
    }
  }
  return live;
}

/** Parse a standalone `<persona-context ...>...</persona-context>` block into attributes and clean body text. */
export function parseContextBlock(raw: string): ParsedContextBlock | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const blocks = findContextBlocks(trimmed);
  if (blocks.length !== 1 || blocks[0].start !== 0 || blocks[0].end !== trimmed.length) return null;
  const attrs = tagAttrs(blocks[0].attrs);
  return {
    kind: attrs.kind || undefined,
    title: attrs.title || undefined,
    attrs,
    body: blocks[0].body.trim(),
  };
}

/** Format a tool payload safely, pretty-printing valid JSON while gracefully preserving truncated or plain text. */
export function formatToolPayload(raw: string): { text: string; isJson: boolean; truncated: boolean } {
  const trimmed = raw.trim();
  if (!trimmed) return { text: "", isJson: false, truncated: false };
  const first = trimmed[0];
  if ((first === "{" || first === "[") && trimmed.length <= PREVIEW_LIMIT * 2) {
    try {
      const parsed: unknown = JSON.parse(trimmed);
      if (parsed !== null && typeof parsed === "object") {
        const pretty = JSON.stringify(parsed, null, 2);
        if (pretty.length > PREVIEW_LIMIT) {
          return { text: pretty.slice(0, PREVIEW_LIMIT), isJson: true, truncated: true };
        }
        return { text: pretty, isJson: true, truncated: false };
      }
    } catch {
      // Truncated preview or non-JSON text starting with `{`/`[`: keep raw text safely.
    }
  }
  if (raw.length > PREVIEW_LIMIT) {
    return { text: raw.slice(0, PREVIEW_LIMIT), isJson: false, truncated: true };
  }
  return { text: raw, isJson: false, truncated: false };
}

function classifyInjectionKind(opts: {
  rawKind?: string;
  title?: string;
  item?: Item;
  injectedKind?: string;
  injectedState?: string;
}): InjectionSemanticKind {
  const raw = opts.rawKind?.trim().toLowerCase() ?? "";
  const title = opts.title?.trim() ?? "";
  if (raw === "engine-switch" || raw === "handoff" || (raw === "context" && HANDOFF_TITLE_RE.test(title))) return "handoff";
  if (raw === "compaction-recovery" || opts.item?.compact || opts.item?.kind === "recap") return "recovery";
  if (raw === "snapshot" || (!raw && !title && !opts.item?.injected && !opts.item?.source)) return "snapshot";
  if (raw === "owner-request" || raw === "channel" || opts.item?.source?.kind === "channel") return "channel";
  if (raw === "supervision" || opts.item?.source?.kind === "supervision" || opts.injectedState === "supervise") return "supervision";
  if (opts.injectedKind === "task_notice") return "task_notice";
  if (opts.injectedKind === "followup") return "followup";
  if (opts.injectedKind === "extension_event") return "extension_event";
  if (raw === "memory") return "memory";
  if (raw === "quote") return "quote";
  if (raw === "forward") return "forward";
  return "context";
}

function injectionFingerprint(kind: string | undefined, title: string | undefined, body: string): string {
  const normalizedKind = (kind ?? "").trim().toLowerCase();
  const normalizedTitle = (title ?? "").trim().toLowerCase();
  const normalizedBody = body.trim().replace(/\s+/g, " ").slice(0, 160);
  return `${normalizedKind}\0${normalizedTitle}\0${normalizedBody}`;
}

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
  if (segment.document) return { text: segment.document.preview, truncated: segment.document.truncated };
  if (segment.flag === "INJ") return { text: segment.parts[0]?.text ?? "", truncated: Boolean(segment.truncated) };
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
export function buildContextInspector(items: readonly Item[], reported?: SessionContextBreakdown | null, window?: number, split = false, detail?: ContextDetail) {
  const scopedItems = activeSegmentItems(items, detail);
  const buckets: InspectorBucket[] = (split ? SPLIT_BUCKETS : INSPECTOR_BUCKETS).map(key => ({ key, segments: [], tokens: 0 }));
  const bucket = (key: InspectorBucketKey) => buckets.find(b => b.key === key)!;
  const weights = new Map<InspectorBucketKey, number>();
  const tools = new Map<string, ContextSegment>();
  const names = new Set<string>();
  const top: ContextSegment[] = [];
  const transcriptOrder: ContextSegment[] = [];
  const seenInjectionKeys = new Set<string>();
  let limited = false;
  const rank = (segment: ContextSegment) => {
    const old = top.indexOf(segment);
    if (old >= 0) top.splice(old, 1);
    const at = top.findIndex(s => s.weight < segment.weight);
    top.splice(at < 0 ? top.length : at, 0, segment);
    if (top.length > 5) top.pop();
  };
  const add = (key: InspectorBucketKey, segment: ContextSegment, trackOrder = false) => {
    segment.bucket = key;
    weights.set(key, (weights.get(key) ?? 0) + segment.weight);
    const list = bucket(key).segments;
    if (list.length < SEGMENT_LIMIT) {
      list.push(segment);
      if (trackOrder) transcriptOrder.push(segment);
    } else {
      limited = true;
      let rest = list.at(-1)!;
      if (rest.kind !== "other") {
        rest = { id: key + "-other", bucket: key, kind: "other", flag: "estimated", weight: 0, tokens: 0, parts: [] };
        list.push(rest);
        if (trackOrder) transcriptOrder.push(rest);
      }
      rest.weight += segment.weight;
    }
  };
  for (const item of scopedItems) {
    const call = item.kind === "tool_result" && item.tool_use_id ? tools.get(item.tool_use_id) : undefined;
    if (call && !split) {
      const weight = (item.text?.length ?? 0) / 4;
      call.weight += weight;
      if (call.parts.length < 16) call.parts.push({ text: item.text, role: "output" });
      else call.truncated = true;
      weights.set("turns_and_outputs", (weights.get("turns_and_outputs") ?? 0) + weight);
      const rest = bucket("turns_and_outputs").segments.find(s => s.kind === "other");
      if (rest && !bucket("turns_and_outputs").segments.includes(call)) rest.weight += weight;
      rank(call);
      continue;
    }
    const input = item.tool_input ? payloadPreview(item.tool_input) : null;
    const parts: ContextSegment["parts"] = [];
    if (item.text !== undefined) {
      parts.push({ text: item.text, role: item.kind === "tool_result" ? "output" : undefined });
    }
    if (input) {
      parts.push({ text: input.text, role: "input" });
    }
    if (!parts.length) parts.push({ text: item.text });
    const segment: ContextSegment = {
      id: item.id, kind: item.kind === "tool_use" || item.kind === "tool_result" ? "tool" : item.role,
      flag: item.role === "system" ? "R--" : "RW+", label: item.tool_name?.slice(0, 160) || call?.label, itemId: item.id,
      weight: ((item.text?.length ?? 0) + (input?.text.length ?? 0)) / 4, tokens: 0,
      parts, truncated: input?.truncated,
    };
    if (item.kind === "tool_use") {
      if (item.tool_use_id) tools.set(item.tool_use_id, segment);
      if (item.tool_name && names.size < SEGMENT_LIMIT) names.add(item.tool_name.slice(0, 160));
    }
    if (item.role === "user" && item.kind === "text" && item.text) {
      const { blocks, end } = findLeadingContextBlocks(item.text.slice(0, CONTEXT_SCAN_LIMIT));
      limited ||= item.text.length > CONTEXT_SCAN_LIMIT;
      for (const [i, block] of blocks.entries()) {
        const attrs = tagAttrs(block.attrs);
        const contextKind = classifyInjectionKind({ rawKind: attrs.kind, title: attrs.title });
        seenInjectionKeys.add(injectionFingerprint(attrs.kind || "snapshot", attrs.title, block.body));
        add("injections", {
          id: item.id + "-context-" + i,
          kind: attrs.kind === "compaction-recovery" ? "recovery" : "context",
          contextKind,
          contextAttrs: Object.keys(attrs).length ? attrs : undefined,
          flag: "INJ",
          label: attrs.title?.slice(0, 160),
          itemId: item.id,
          weight: (block.end - block.start) / 4,
          tokens: 0,
          parts: [{ text: item.text.slice(block.start, block.end) }],
        }, true);
      }
      segment.parts[0] = { text: item.text.slice(end) };
      segment.weight = (item.text.length - end) / 4;
    }
    const injected = item.injected ?? (item.text && item.text.length > CONTEXT_SCAN_LIMIT ? null : injectedOf(item));
    if (injected || item.compact || item.kind === "recap" || item.source?.kind === "supervision") {
      segment.kind = item.compact || item.kind === "recap" ? "recovery" : "context";
      segment.flag = "INJ";
      segment.label = (injected?.title || item.source?.title || injected?.line)?.slice(0, 160);
      segment.contextKind = classifyInjectionKind({
        title: segment.label,
        item,
        injectedKind: injected?.kind,
        injectedState: injected?.state,
      });
      if (!segment.parts[0]?.text && injected) {
        const text = [injected.line, injected.detail].filter(Boolean).join("\n");
        segment.parts = [{ text }];
        segment.weight = text.length / 4;
      }
      if (segment.weight || !item.text) add("injections", segment, true);
      continue;
    }
    const key = split && item.kind === "tool_result" ? "tool_outputs"
      : item.role === "system" ? "system_and_rules" : split ? "conversation" : "turns_and_outputs";
    if (segment.weight > 0 || item.kind === "tool_use") add(key, segment, key !== "system_and_rules");
    if (segment.weight > 0 && key !== "system_and_rules") rank(segment);
  }
  const documents = (docs: readonly (ContextRuleSource | ContextDocument)[]): ContextSegment[] =>
    docs.map((entry, index) => {
      const doc = "id" in entry ? entry : undefined;
      return { id: doc?.id ?? "rule-" + index, label: doc?.name ?? entry.label, document: doc,
        kind: "system", flag: "R--", weight: entry.estimated_tokens, tokens: entry.estimated_tokens, parts: [] };
    });
  const sources = reported?.ruleSources ?? [];
  const listing = sources.filter(r => r.label === "skills");
  const rules = sources.filter(r => r.label !== "skills");
  const skills = documents(detail?.skills?.length ? detail.skills : listing);
  skills.sort((a, b) => (a.document?.scope ?? "").localeCompare(b.document?.scope ?? ""));
  const skillEstimate = listing.length ? listing.reduce((n, s) => n + s.estimated_tokens, 0) : skills.reduce((n, s) => n + s.tokens, 0);
  const memory = detail?.memory_index;
  const runtimeInjections: ContextSegment[] = [];
  for (const doc of detail?.injections ?? []) {
    const fp = injectionFingerprint(doc.kind, doc.label, doc.preview);
    if (seenInjectionKeys.has(fp)) continue;
    const contextKind = classifyInjectionKind({ rawKind: doc.kind, title: doc.label });
    runtimeInjections.push({
      id: doc.id,
      bucket: "injections",
      label: doc.label || undefined,
      document: doc,
      kind: doc.kind === "compaction-recovery" ? "recovery" : "context",
      contextKind,
      contextAttrs: doc.kind ? { kind: doc.kind, ...(doc.label ? { title: doc.label } : {}) } : undefined,
      flag: "INJ",
      weight: doc.estimated_tokens,
      tokens: doc.estimated_tokens,
      parts: [],
    });
  }
  const memorySegment: ContextSegment | null = memory
    ? { ...documents([memory])[0], bucket: "injections", kind: "context", contextKind: "memory", flag: "INJ" }
    : null;
  const startupInjections = [
    ...(memorySegment ? [memorySegment] : []),
    ...runtimeInjections,
  ];
  const startupInjectionTokens = startupInjections.reduce((sum, s) => sum + s.weight, 0);
  if (startupInjections.length) {
    const list = bucket("injections").segments;
    for (let i = startupInjections.length - 1; i >= 0; i--) {
      const seg = startupInjections[i];
      weights.set("injections", (weights.get("injections") ?? 0) + seg.weight);
      list.unshift(seg);
    }
  }
  const servers = new Map<string, ContextServer>((reported?.mcpServers ?? []).map(m => [m.name, m]));
  for (const m of detail?.mcp_servers ?? []) {
    const summary = servers.get(m.name);
    if (!summary || summary.configured_only || !m.configured_only) servers.set(m.name, m);
  }
  const inventory: Partial<Record<InspectorBucketKey, ContextSegment[]>> = {
    system_and_rules: documents(detail?.rules?.length ? detail.rules : rules),
    skills,
    tools_and_mcp: Array.from(servers.values(), server => ({
      id: "mcp-" + server.name, kind: "tools", flag: "estimated", server, label: server.name,
      weight: server.estimated_tokens, tokens: server.estimated_tokens, parts: [],
    })),
  };
  // Missing protocol fields are unknown. Keep that distinct from a measured zero,
  // including when recorded event labels happen to be visible in the transcript.
  const raw = (key: string) => reported?.segments.find(s => s.key === key)?.tokens;
  const weight = (key: InspectorBucketKey) => weights.get(key) ?? 0;
  const conversation = raw("conversation");
  const outputs = raw("tool_outputs");
  const history = (conversation ?? 0) + (outputs ?? 0);
  const prose = weight(split ? "conversation" : "turns_and_outputs");
  const injected = Math.max(0, weight("injections") - startupInjectionTokens);
  const injectionTokens = (injected || startupInjectionTokens > 0) && conversation !== undefined
    ? Math.min(conversation, startupInjectionTokens + (injected ? Math.round((split ? conversation : history) * injected / (injected + prose)) : 0))
    : undefined;
  const system = raw("system_and_rules");
  const skillTokens = skills.length && system !== undefined ? Math.min(system, skillEstimate) : undefined;
  const counts: Record<InspectorBucketKey, number | undefined> = {
    system_and_rules: system === undefined ? undefined : system - (skillTokens ?? 0),
    skills: skillTokens,
    tools_and_mcp: raw("tools_and_mcp"),
    injections: injectionTokens,
    conversation: conversation === undefined ? undefined : conversation - (injectionTokens ?? 0),
    tool_outputs: outputs,
    turns_and_outputs: conversation === undefined && outputs === undefined ? undefined : history - (injectionTokens ?? 0),
  };
  for (const b of buckets) {
    const entries = inventory[b.key] ?? [];
    for (const entry of entries) entry.bucket = b.key;
    const cost = entries.reduce((sum, e) => sum + e.tokens, 0);
    const count = reported ? counts[b.key] : weight(b.key) || cost ? Math.ceil(weight(b.key)) + cost : undefined;
    b.unavailable = count === undefined;
    b.tokens = count ?? 0;
    const visible = weights.get(b.key) ?? 0;
    let remaining = b.tokens;
    if (b.key === "system_and_rules" || b.key === "tools_and_mcp") {
      remaining = Math.max(0, b.tokens - cost);
      if (!entries.length || remaining > visible || b.unavailable) {
        b.segments.unshift({ id: b.key + "-runtime", bucket: b.key, kind: "runtime", flag: "estimated", weight: Math.max(0, remaining - visible), tokens: 0, parts: [] });
      }
    }
    const totalWeight = b.segments.reduce((n, s) => n + s.weight, 0);
    let cumulative = 0, allocated = 0;
    for (const s of b.segments) {
      cumulative += s.weight;
      const next = totalWeight ? Math.round(remaining * cumulative / totalWeight) : 0;
      s.tokens = next - allocated;
      allocated = next;
    }
    b.segments.unshift(...entries);
    if (b.key === "tools_and_mcp" && names.size) b.segments.push({ id: "observed-tools", bucket: b.key, kind: "tools", flag: "estimated", weight: 0, tokens: 0, parts: [{ text: [...names].join("\n") }] });
  }
  for (const s of top) {
    // A late top item may have been folded into its bucket's overflow row.
    const owner = bucket(s.bucket!);
    if (!owner.segments.includes(s)) s.tokens = Math.round(owner.tokens * s.weight / weight(owner.key));
  }
  const sendOrder: ContextSegment[] = [
    ...bucket("system_and_rules").segments,
    ...bucket("skills").segments,
    ...bucket("tools_and_mcp").segments,
    ...startupInjections,
    ...transcriptOrder,
  ];
  const occupiedTokens = buckets.reduce((n, b) => n + b.tokens, 0);
  const capacity = typeof window === "number" && Number.isFinite(window) && window > 0 ? window : 0;
  const totalTokens = reported?.totalTokens || (capacity ? Math.max(capacity, occupiedTokens) : 0);
  const freeTokens = reported?.freeTokens ?? null;
  const categories = buckets.map(b => ({ key: b.key, tokens: b.tokens, unavailable: b.unavailable, windowShare: totalTokens ? 100 * b.tokens / totalTokens : 0, usedShare: occupiedTokens ? 100 * b.tokens / occupiedTokens : 0 }));
  const breakdown: InspectorBreakdown = {
    source: "estimated", partial: reported?.partial ?? !reported, segments: categories, occupiedTokens, totalTokens,
    freeTokens, freeShare: reported?.freeShare ?? null,
    autoCompactThreshold: reported?.autoCompactThreshold ?? null, autoCompactShare: reported?.autoCompactShare ?? null,
    topConsumer: categories.reduce<InspectorCategory | null>((best, s) => s.tokens > (best?.tokens ?? 0) ? s : best, null),
  };
  return { buckets, breakdown, top, sendOrder, limited: limited || Boolean(detail?.truncated) };
}
