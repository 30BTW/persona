import type { TaskSummary } from "../../features/tasks";
import { recheckDecision } from "../../lib/todo-triage";
import { decisionSourceCheck } from "../DecisionSourceCheck";

// A separate live request (e.g. a tool approval) keeps its own attention treatment.
export function taskDecisionCue(task: Pick<TaskSummary, "phase" | "needs" | "ask_pending" | "freshness" | "freshness_reason" | "freshness_checked_at" | "quiet">) {
  if (task.phase !== "needs_you" || (task.needs && task.needs.kind !== "decision")) return;
  const recheck = recheckDecision(task);
  const quiet = task.quiet && (task.needs?.kind === "decision" || task.ask_pending || recheck);
  return { recheck, quiet, muted: recheck || quiet, check: decisionSourceCheck(task) };
}
