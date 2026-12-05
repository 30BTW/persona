import { t } from "../../../i18n";
import { stateName } from "../../../lib/state-labels";
import { normalizeTraceFlowValue, traceFlowStatusKind, type TraceFlowStatusKind } from "./traceflow-model";
import type { TodoJourneyNode } from "./traceflow-types";

export function traceFlowKindLabel(kind: string): string {
  switch (normalizeTraceFlowValue(kind)) {
    case "todo":
      return t("todo-traceflow.kind_todo");
    case "pr":
      return t("todo-traceflow.kind_pr");
    case "session":
      return t("todo-traceflow.kind_session");
    case "conversation":
      return t("todo-traceflow.kind_conversation");
    default:
      return t("todo-traceflow.kind_other");
  }
}

export function traceFlowRelationLabel(relation: string): string {
  switch (normalizeTraceFlowValue(relation)) {
    case "origin":
      return t("todo-traceflow.relation_origin");
    case "blocker":
      return t("todo-traceflow.relation_blocker");
    case "after":
      return t("todo-traceflow.relation_after");
    case "part_of":
      return t("todo-traceflow.relation_part_of");
    case "split_from":
      return t("todo-traceflow.relation_split_from");
    case "merged_into":
      return t("todo-traceflow.relation_merged_into");
    case "pr":
      return t("todo-traceflow.relation_pr");
    case "session":
      return t("todo-traceflow.relation_session");
    case "run":
      return t("todo-traceflow.relation_run");
    default:
      return t("todo-traceflow.relation_other");
  }
}

export function traceFlowStatusLabel(status?: string): string {
  const kind: TraceFlowStatusKind = traceFlowStatusKind(status);
  switch (kind) {
    case "open":
      return t("todo-traceflow.status_open");
    case "working":
      return t("todo-traceflow.status_working");
    case "blocked":
      return t("todo-traceflow.status_blocked");
    case "needs_you":
      return stateName("needs_you");
    case "done":
      return t("todo-traceflow.status_done");
    case "failed":
      return t("todo-traceflow.status_failed");
    case "cancelled":
      return t("todo-traceflow.status_cancelled");
    case "merged":
      return t("todo-traceflow.status_merged");
    case "unknown":
      return t("todo-traceflow.status_unknown");
  }
}

export function traceFlowNodeLabel(node: TodoJourneyNode): string {
  return node.label.trim() || t("todo-traceflow.untitled");
}
