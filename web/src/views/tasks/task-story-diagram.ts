import {
  layoutDiagram,
  type DiagramLayout,
  type LaidOutDiagramEdge,
} from "../../lib/diagram-layout";

/** The only lifecycle semantics the Task Story graph may display. Delivery and verification are evidence, not states. */
export type TaskStoryDiagramState = "done" | "current" | "needs_you" | "not_started";

/** Fixed semantic slots keep identity independent of labels, array indices and worker churn. */
export const TASK_STORY_DIAGRAM_SLOTS = [
  "request",
  "key-decision",
  "completed-work",
  "current",
  "blocker",
  "outcome",
] as const;

export type TaskStoryDiagramSlot = (typeof TASK_STORY_DIAGRAM_SLOTS)[number];
export type TaskStoryDiagramEdgeKind = "recorded" | "planned" | "inferred" | "unknown";
export type TaskStoryDiagramOmitReason =
  | "narrow"
  | "routine"
  | "simple"
  | "missing-context"
  | "missing-evidence"
  | "mostly-inferred";

/** The read-only subset of the Task Story projection consumed by this adapter. */
export interface TaskStoryDiagramStep {
  /** Identity in the Task Story/Journey record, not a visual layout ID. */
  id: string;
  label: string;
  state: TaskStoryDiagramState;
  /** References into the scene's existing evidence collection. */
  evidence_ids: readonly string[];
  /** Agent-only claims stay qualified and are never promoted to verified. */
  reported?: boolean;
}

export interface TaskStoryDiagramRelation {
  from: string;
  to: string;
  kind: TaskStoryDiagramEdgeKind;
}

export interface TaskStoryDiagramStory {
  task_id: string;
  as_of: string;
  source_revision: string;
  kind?: "task" | "routine_reminder";
  request?: TaskStoryDiagramStep;
  /** A material prior decision. Pending decisions belong in `pending_decision`. */
  key_decision?: TaskStoryDiagramStep;
  /** Ordered oldest to newest; the newest labels the completed-work slot. */
  completed_work?: readonly TaskStoryDiagramStep[];
  /** Current work items or parallel workers; all collapse to one stable node. */
  current?: readonly TaskStoryDiagramStep[];
  blockers?: readonly TaskStoryDiagramStep[];
  pending_decision?: TaskStoryDiagramStep;
  outcome?: TaskStoryDiagramStep;
  /** Typed relations between the records above, never model-authored coordinates. */
  relations?: readonly TaskStoryDiagramRelation[];
}

export interface TaskStoryDiagramNode {
  id: TaskStoryDiagramSlot;
  label: string;
  state: TaskStoryDiagramState;
  evidence_ids: readonly string[];
  reported: boolean;
  current_focus: boolean;
  completed_count: number;
  blocker_count: number;
  worker_count: number;
  /** Every record aggregated into this slot; IDs are unique within the slot. */
  members: readonly TaskStoryDiagramStep[];
}

export interface TaskStoryDiagramLayoutEdge extends LaidOutDiagramEdge {
  kind: TaskStoryDiagramEdgeKind;
}

export interface TaskStoryDiagramSelection {
  task_id: string;
  node_id: TaskStoryDiagramSlot;
  evidence_ids: readonly string[];
}

interface TaskStoryDiagramBase {
  task_id: string;
  as_of: string;
  source_revision: string;
  nodes: readonly TaskStoryDiagramNode[];
}

export interface TaskStoryDiagramText extends TaskStoryDiagramBase {
  kind: "text";
  reason: TaskStoryDiagramOmitReason;
}

export interface TaskStoryDiagramGraph extends TaskStoryDiagramBase {
  kind: "diagram";
  edges: readonly (Pick<TaskStoryDiagramLayoutEdge, "from" | "to" | "kind">)[];
  layout: Omit<DiagramLayout, "edges"> & { edges: TaskStoryDiagramLayoutEdge[] };
}

export type TaskStoryDiagramResult = TaskStoryDiagramText | TaskStoryDiagramGraph;

export const TASK_STORY_DIAGRAM_MAX_NODES = 9;

const NODE_WIDTH = 184;
const NODE_HEIGHT = 88;
const STATES: ReadonlySet<string> = new Set(["done", "current", "needs_you", "not_started"]);
const RELATION_KINDS: ReadonlySet<string> = new Set(["recorded", "planned", "inferred", "unknown"]);

function text(value: unknown): string {
  return typeof value === "string" ? value.trim() : "";
}

function strings(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  const seen = new Set<string>();
  const result: string[] = [];
  for (const raw of value) {
    const item = text(raw);
    if (!item || seen.has(item)) continue;
    seen.add(item);
    result.push(item);
  }
  return result;
}

function step(value: TaskStoryDiagramStep | undefined): TaskStoryDiagramStep | undefined {
  if (!value) return undefined;
  const id = text(value.id);
  const label = text(value.label);
  if (!id || !label || !STATES.has(value.state)) return undefined;
  return {
    id,
    label,
    state: value.state,
    evidence_ids: strings(value.evidence_ids),
    ...(value.reported === true ? { reported: true } : {}),
  };
}

function steps(value: readonly TaskStoryDiagramStep[] | undefined): TaskStoryDiagramStep[] {
  const seen = new Set<string>();
  const result: TaskStoryDiagramStep[] = [];
  for (const item of Array.isArray(value) ? value : []) {
    const clean = step(item);
    if (!clean || seen.has(clean.id)) continue;
    seen.add(clean.id);
    result.push(clean);
  }
  return result;
}

function evidenceOf(items: readonly TaskStoryDiagramStep[]): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const item of items) {
    for (const id of item.evidence_ids) {
      if (seen.has(id)) continue;
      seen.add(id);
      result.push(id);
    }
  }
  return result;
}

function groupedState(items: readonly TaskStoryDiagramStep[]): TaskStoryDiagramState {
  if (items.some((item) => item.state === "needs_you")) return "needs_you";
  if (items.some((item) => item.state === "current")) return "current";
  if (items.length > 0 && items.every((item) => item.state === "done")) return "done";
  return "not_started";
}

function pair(from: string, to: string): string {
  return `${from}\u0000${to}`;
}

/**
 * Resolve selection against the current revision. Hosts call this during render instead of retaining a click-time
 * evidence array: worker additions are reflected immediately and a removed slot clears to null.
 */
export function resolveTaskStoryDiagramSelection(
  model: TaskStoryDiagramResult,
  selectedNodeId: TaskStoryDiagramSlot | null | undefined,
): TaskStoryDiagramSelection | null {
  if (!selectedNodeId) return null;
  const node = model.nodes.find((candidate) => candidate.id === selectedNodeId);
  return node ? { task_id: model.task_id, node_id: node.id, evidence_ids: node.evidence_ids } : null;
}

/**
 * Derive a bounded LR graph from a Task Story snapshot. The input is an immutable, read-only projection;
 * no status, delivery, verification or layout is inferred from prose.
 */
export function deriveTaskStoryDiagram(
  story: TaskStoryDiagramStory,
  options: { narrow?: boolean } = {},
): TaskStoryDiagramResult {
  const request = step(story.request);
  const decision = step(story.key_decision);
  const completed = steps(story.completed_work);
  const current = steps(story.current);
  const blockers = steps(story.blockers);
  const pending = step(story.pending_decision);
  const outcome = step(story.outcome);
  const blockerItems = steps(pending ? [pending, ...blockers] : blockers);

  const groups = new Map<TaskStoryDiagramSlot, readonly TaskStoryDiagramStep[]>();
  if (request) groups.set("request", [request]);
  if (decision) groups.set("key-decision", [decision]);
  if (completed.length) groups.set("completed-work", completed);
  if (current.length) groups.set("current", current);
  if (blockerItems.length) groups.set("blocker", blockerItems);
  if (outcome) groups.set("outcome", [outcome]);

  const recordSlot = new Map<string, TaskStoryDiagramSlot>();
  for (const slot of TASK_STORY_DIAGRAM_SLOTS) {
    for (const item of groups.get(slot) ?? []) {
      // Ambiguous duplicate record IDs stay with their first semantic slot.
      if (!recordSlot.has(item.id)) recordSlot.set(item.id, slot);
    }
  }

  const derivedNodes: TaskStoryDiagramNode[] = TASK_STORY_DIAGRAM_SLOTS.flatMap((slot) => {
    const items = groups.get(slot);
    if (!items?.length) return [];
    const representative = slot === "completed-work" ? items[items.length - 1] : items[0];
    return [{
      id: slot,
      label: representative.label,
      state: slot === "current" || slot === "blocker" ? groupedState(items) : representative.state,
      evidence_ids: evidenceOf(items),
      reported: items.some((item) => item.reported === true),
      current_focus: false,
      completed_count: slot === "completed-work" ? items.length : 0,
      blocker_count: slot === "blocker" ? items.length : 0,
      worker_count: slot === "current" ? items.length : 0,
      members: items,
    }];
  });
  const bySlot = new Map(derivedNodes.map((node) => [node.id, node]));
  // Focus follows the states actually rendered after grouping, never an unrendered representative's state.
  const focus: TaskStoryDiagramSlot | undefined =
    (bySlot.get("blocker")?.state === "needs_you" ? "blocker" : undefined) ??
    derivedNodes.find((node) => node.state === "needs_you")?.id ??
    (bySlot.get("current")?.state === "current" ? "current" : undefined) ??
    derivedNodes.find((node) => node.state === "current")?.id ??
    (bySlot.has("outcome") ? "outcome" : undefined) ??
    (bySlot.has("completed-work") ? "completed-work" : undefined) ??
    (bySlot.has("request") ? "request" : undefined);
  const nodes = derivedNodes.map((node) => ({ ...node, current_focus: node.id === focus }));

  const base = {
    task_id: story.task_id,
    as_of: story.as_of,
    source_revision: story.source_revision,
    nodes,
  };
  const asText = (reason: TaskStoryDiagramOmitReason): TaskStoryDiagramText => ({ kind: "text", reason, ...base });

  if (options.narrow) return asText("narrow");
  if (story.kind === "routine_reminder") return asText("routine");
  if (!request || !outcome) return asText("missing-context");
  if (nodes.length < 5) return asText("simple");
  if (nodes.length > TASK_STORY_DIAGRAM_MAX_NODES) return asText("simple");
  if (nodes.some((node) => node.evidence_ids.length === 0)) return asText("missing-evidence");

  const relations = new Map<string, TaskStoryDiagramRelation["kind"]>();
  const rank: Record<TaskStoryDiagramRelation["kind"], number> = { unknown: 0, inferred: 1, planned: 2, recorded: 3 };
  const relationRows: readonly TaskStoryDiagramRelation[] = Array.isArray(story.relations) ? story.relations : [];
  for (const relation of relationRows) {
    if (!relation) continue;
    const from = recordSlot.get(text(relation.from));
    const to = recordSlot.get(text(relation.to));
    if (!from || !to || from === to || !RELATION_KINDS.has(relation.kind)) continue;
    const key = pair(from, to);
    const previous = relations.get(key);
    if (!previous || rank[relation.kind] > rank[previous]) relations.set(key, relation.kind);
  }

  const presentSlots = TASK_STORY_DIAGRAM_SLOTS.filter((slot) => groups.has(slot));
  const edges: { from: TaskStoryDiagramSlot; to: TaskStoryDiagramSlot; kind: TaskStoryDiagramEdgeKind }[] = [];
  for (let i = 0; i < presentSlots.length - 1; i++) {
    const from = presentSlots[i];
    const to = presentSlots[i + 1];
    const relation = relations.get(pair(from, to));
    edges.push({ from, to, kind: relation ?? "inferred" });
  }
  const recorded = edges.filter((edge) => edge.kind === "recorded").length;
  if (recorded * 2 < edges.length) return asText("mostly-inferred");

  // Non-rendered anchors reserve all six columns. Adding/removing an optional decision or blocker therefore
  // cannot move the surviving nodes. Fixed boxes also make coordinates independent of label edits.
  const layoutInput = TASK_STORY_DIAGRAM_SLOTS.map((slot, layer) => ({
    id: groups.has(slot) ? slot : `__task-story-${slot}`,
    layer,
    width: NODE_WIDTH,
    height: NODE_HEIGHT,
  }));
  const full = layoutDiagram(layoutInput, edges, {
    direction: "lr",
    nodeWidth: NODE_WIDTH,
    nodeHeight: NODE_HEIGHT,
    minNodeWidth: NODE_WIDTH,
    maxNodeWidth: NODE_WIDTH,
    minNodeHeight: NODE_HEIGHT,
    maxNodeHeight: NODE_HEIGHT,
    gapAlong: 42,
    gapCross: 16,
    padding: 16,
  });
  const edgeKind = new Map(edges.map((edge) => [pair(edge.from, edge.to), edge.kind]));
  return {
    kind: "diagram",
    ...base,
    edges,
    layout: {
      ...full,
      nodes: full.nodes.filter((node) => groups.has(node.id as TaskStoryDiagramSlot)),
      edges: full.edges.map((edge) => ({
        ...edge,
        kind: edgeKind.get(pair(edge.from, edge.to)) ?? "inferred",
      })),
    },
  };
}
