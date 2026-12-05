import type { TodoJourneyGraph, TodoJourneyNode } from "./traceflow-types";

export const TRACE_FLOW_ORIGIN_RELATIONS = new Set(["origin", "blocker", "after"]);
export const TRACE_FLOW_OUTCOME_RELATIONS = new Set(["part_of", "split_from", "merged_into", "pr", "session"]);

export type TraceFlowStatusKind =
  | "open"
  | "working"
  | "blocked"
  | "needs_you"
  | "done"
  | "failed"
  | "cancelled"
  | "merged"
  | "unknown";

export type TraceFlowStatusTone = "neutral" | "accent" | "working" | "positive" | "danger";

/** Token classes only: the dot is never the sole state cue; the node also prints a localized status label. */
export const TRACE_FLOW_STATUS_TOKENS: Record<TraceFlowStatusTone, { dot: string; text: string }> = {
  neutral: { dot: "bg-ink-3", text: "text-ink-3" },
  accent: { dot: "bg-accent", text: "text-accent-ink" },
  working: { dot: "bg-orange", text: "text-orange" },
  positive: { dot: "bg-green", text: "text-green" },
  danger: { dot: "bg-red", text: "text-red" },
};

const STATUS_ALIASES: Record<Exclude<TraceFlowStatusKind, "unknown">, readonly string[]> = {
  open: ["open", "todo", "not_started", "new", "idle"],
  working: ["working", "running", "in_progress", "active", "queued", "pending", "started"],
  blocked: ["blocked", "blocker", "stuck"],
  needs_you: ["needs_you", "needs_user", "needs_input", "waiting_for_user", "action_required"],
  done: ["done", "completed", "complete", "closed", "resolved", "success", "succeeded", "passed", "released"],
  failed: ["failed", "failure", "error", "errored"],
  cancelled: ["cancelled", "canceled", "dismissed"],
  merged: ["merged"],
};

const STATUS_BY_ALIAS = new Map<string, Exclude<TraceFlowStatusKind, "unknown">>(
  Object.entries(STATUS_ALIASES).flatMap(([kind, aliases]) =>
    aliases.map((alias) => [alias, kind as Exclude<TraceFlowStatusKind, "unknown">] as const),
  ),
);

export function normalizeTraceFlowValue(value: string): string {
  return value.trim().toLowerCase().replace(/[\s-]+/g, "_");
}

export function traceFlowStatusKind(status?: string): TraceFlowStatusKind {
  return STATUS_BY_ALIAS.get(normalizeTraceFlowValue(status ?? "")) ?? "unknown";
}

export function traceFlowStatusTone(status?: string): TraceFlowStatusTone {
  switch (traceFlowStatusKind(status)) {
    case "done":
    case "merged":
      return "positive";
    case "failed":
    case "blocked":
      return "danger";
    case "working":
      return "working";
    case "needs_you":
    case "open":
      return "accent";
    case "cancelled":
    case "unknown":
      return "neutral";
  }
}

export interface TraceFlowPresentationNode {
  node: TodoJourneyNode;
  relation?: string;
  current: boolean;
}

export interface TraceFlowLayout {
  origin: TraceFlowPresentationNode[];
  current: TraceFlowPresentationNode | null;
  outcomes: TraceFlowPresentationNode[];
  layerCount: number;
}

function uniqueNodes(nodes: TodoJourneyNode[]): TodoJourneyNode[] {
  const seen = new Set<string>();
  return nodes.filter((node) => {
    if (seen.has(node.id)) return false;
    seen.add(node.id);
    return true;
  });
}

type TraceFlowDirection = "incoming" | "outgoing";

/** Maps upstream → current → downstream. Direct arrows win; relation names are only a legacy fallback. */
export function buildTraceFlowLayout(graph: TodoJourneyGraph, currentTodoId: string): TraceFlowLayout {
  const nodes = uniqueNodes(graph?.nodes ?? []);
  const edges = graph?.edges ?? [];
  const currentNode =
    nodes.find((node) => node.id === currentTodoId || node.id === "todo:" + currentTodoId) ??
    (nodes.length === 1 ? nodes[0] : undefined) ??
    nodes.find((node) => normalizeTraceFlowValue(node.kind) === "todo") ??
    nodes[0];
  if (!currentNode) return { origin: [], current: null, outcomes: [], layerCount: 0 };

  const relationByNode = new Map<string, string>();
  const directionByNode = new Map<string, TraceFlowDirection>();
  for (const edge of edges) {
    const relation = normalizeTraceFlowValue(edge.relation);
    // Keep a relation-only fallback for old or malformed one-hop data that does not name the current to-do.
    if (!relationByNode.has(edge.from)) relationByNode.set(edge.from, relation);
    if (!relationByNode.has(edge.to)) relationByNode.set(edge.to, relation);

    const incoming = edge.to === currentNode.id && edge.from !== currentNode.id;
    const outgoing = edge.from === currentNode.id && edge.to !== currentNode.id;
    if (!incoming && !outgoing) continue;
    const other = incoming ? edge.from : edge.to;
    if (directionByNode.has(other)) continue;
    directionByNode.set(other, incoming ? "incoming" : "outgoing");
    relationByNode.set(other, relation);
  }

  const origin: TraceFlowPresentationNode[] = [];
  const outcomes: TraceFlowPresentationNode[] = [];
  for (const node of nodes) {
    if (node.id === currentNode.id) continue;
    const relation = relationByNode.get(node.id);
    const direction = directionByNode.get(node.id);
    const item = { node, relation, current: false };
    if (direction === "incoming" || (direction === undefined && relation && TRACE_FLOW_ORIGIN_RELATIONS.has(relation))) {
      origin.push(item);
    } else {
      outcomes.push(item);
    }
  }

  return {
    origin,
    current: { node: currentNode, current: true },
    outcomes,
    layerCount: Number(origin.length > 0) + 1 + Number(outcomes.length > 0),
  };
}

/** The optional diagram is progressive disclosure for connected or four-plus-node graphs, never for a lone node. */
export function shouldOfferTraceFlowMermaid(graph: TodoJourneyGraph, currentTodoId: string): boolean {
  return (graph?.nodes ?? []).length >= 4 || buildTraceFlowLayout(graph, currentTodoId).layerCount > 1;
}
