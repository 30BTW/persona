import { normalizeTraceFlowValue, traceFlowStatusKind } from "./traceflow-model";
import type { TodoJourneyGraph, TodoJourneyNode } from "./traceflow-types";

export interface TraceFlowMermaidOptions {
  nodeLabel?: (node: TodoJourneyNode) => string;
  relationLabel?: (relation: string) => string;
}

const DEFAULT_RELATIONS: Record<string, string> = {
  origin: "Origin",
  blocker: "Blocker",
  after: "Prerequisite",
  part_of: "Part of",
  split_from: "Split",
  merged_into: "Merged",
  pr: "Pull request",
  session: "Session",
  run: "Run",
};

/** Text, not Mermaid/HTML syntax. All metacharacters become numeric entities and line breaks become spaces. */
export function escapeTraceFlowMermaidLabel(value: string): string {
  const oneLine = value.replace(/[\p{Cc}\p{Zl}\p{Zp}]+/gu, " ").trim();
  let out = "";
  for (const char of oneLine) {
    // '%' is excluded: Mermaid treats a %% prefix as a comment, even inside an otherwise valid label.
    if (/[\p{L}\p{N}]/u.test(char) || " _.,:;!?()/@+=-".includes(char)) out += char;
    else out += `&#${char.codePointAt(0)};`;
  }
  return out || "&#8203;";
}

function nodeShape(node: TodoJourneyNode): { open: string; close: string } {
  const kind = node.kind.trim().toLowerCase();
  if (kind === "pr") return { open: "[[\"", close: "\"]]" };
  if (kind === "session") return { open: "([\"", close: "\"])" };
  switch (traceFlowStatusKind(node.status)) {
    case "done":
    case "merged":
      return { open: "((\"", close: "\"))" };
    case "blocked":
    case "failed":
    case "cancelled":
      return { open: "{{\"", close: "\"}}" };
    case "working":
      return { open: "([\"", close: "\"])" };
    default:
      return { open: "[\"", close: "\"]" };
  }
}

/**
 * Converts the journey graph to a flowchart without trusting server ids, labels or relations.
 * Synthetic ids make statements impossible to inject; missing edge endpoints are ignored.
 */
export function toMermaidFlowchart(graph: TodoJourneyGraph, options: TraceFlowMermaidOptions = {}): string {
  const nodes = graph?.nodes ?? [];
  const edges = graph?.edges ?? [];
  const ids = new Map<string, string>();
  const unique: TodoJourneyNode[] = [];
  for (const node of nodes) {
    if (ids.has(node.id)) continue;
    ids.set(node.id, `n${unique.length}`);
    unique.push(node);
  }

  const lines = ["flowchart LR"];
  unique.forEach((node, index) => {
    const shape = nodeShape(node);
    const label = escapeTraceFlowMermaidLabel(options.nodeLabel?.(node) ?? node.label);
    lines.push(`  n${index}${shape.open}${label}${shape.close}`);
  });
  for (const edge of edges) {
    const from = ids.get(edge.from);
    const to = ids.get(edge.to);
    if (!from || !to) continue;
    if (!edge.relation.trim()) {
      lines.push(`  ${from} --> ${to}`);
      continue;
    }
    const relation =
      options.relationLabel?.(edge.relation) ?? DEFAULT_RELATIONS[normalizeTraceFlowValue(edge.relation)] ?? "Related";
    lines.push(`  ${from} -->|"${escapeTraceFlowMermaidLabel(relation)}"| ${to}`);
  }
  return lines.join("\n");
}
