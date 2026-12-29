// Pure batch eligibility, selection, and submission policy for the Task Workspace decision queue.
// Missing or unknown ask risk values fail closed as open. A batch action is allowed only when
// the ask is explicitly safe and no option carries an execution permission.
import type {
  WorkspaceDecisionAnswer,
  WorkspaceDecisionAsk,
  WorkspaceDecisionOption,
  WorkspaceDecisionReceipt,
  WorkspacePendingDecision,
} from "./api";

export type WorkspaceBatchRisk = "safe" | "open";

export type WorkspaceBatchBlockReason = "risk_open" | "execution_permission";

export interface WorkspaceBatchEligibility {
  risk: WorkspaceBatchRisk;
  batchable: boolean;
  blockReason: WorkspaceBatchBlockReason | null;
  quickOptions: readonly WorkspaceDecisionOption[];
}

export interface WorkspaceBatchReceiptFollowUp {
  refresh: boolean;
  replay: readonly WorkspaceDecisionAnswer[];
}

export interface WorkspaceBatchSelectionFence {
  ask_id: string;
  asked_at: string;
}

export type WorkspaceBatchSelection = ReadonlyMap<string, WorkspaceBatchSelectionFence>;

export interface WorkspaceBatchPolicy {
  classifyRisk(ask: WorkspaceDecisionAsk | undefined): WorkspaceBatchRisk;
  optionRequiresExecutionPermission(option: WorkspaceDecisionOption): boolean;
  isRecommendedOption(ask: WorkspaceDecisionAsk, option: WorkspaceDecisionOption): boolean;
  isGroupSelectable(item: WorkspacePendingDecision, eligibility: WorkspaceBatchEligibility): boolean;
  selectionFence(item: WorkspacePendingDecision): WorkspaceBatchSelectionFence;
  selectionFenceMatches(
    item: WorkspacePendingDecision,
    fence: WorkspaceBatchSelectionFence,
  ): boolean;
  followUpAfterReceipt(
    receipt: WorkspaceDecisionReceipt,
    sent: readonly WorkspaceDecisionAnswer[],
  ): WorkspaceBatchReceiptFollowUp;
  allowSubmit(inFlight: boolean): boolean;
}

export const defaultWorkspaceBatchPolicy: WorkspaceBatchPolicy = {
  classifyRisk(ask) {
    return ask?.risk === "safe" ? "safe" : "open";
  },
  optionRequiresExecutionPermission(option) {
    return Boolean(option.execution_permission);
  },
  isRecommendedOption(ask, option) {
    return Boolean(ask.recommend) && option.label === ask.recommend;
  },
  isGroupSelectable(_item, eligibility) {
    return eligibility.batchable;
  },
  selectionFence(item) {
    return { ask_id: item.ask_id, asked_at: item.asked_at };
  },
  selectionFenceMatches(item, fence) {
    return fence.ask_id === item.ask_id && fence.asked_at === item.asked_at;
  },
  followUpAfterReceipt(_receipt, _sent) {
    return { refresh: true, replay: [] };
  },
  allowSubmit(inFlight) {
    return !inFlight;
  },
};

export function workspaceBatchEligibility(
  item: WorkspacePendingDecision,
  policy: WorkspaceBatchPolicy = defaultWorkspaceBatchPolicy,
): WorkspaceBatchEligibility {
  const ask = item.ask;
  const risk = policy.classifyRisk(ask);
  const options = ask?.options ?? [];
  const needsPermission = options.some((option) => policy.optionRequiresExecutionPermission(option));
  const blockReason: WorkspaceBatchBlockReason | null =
    risk !== "safe" ? "risk_open" : needsPermission ? "execution_permission" : null;
  const batchable = blockReason === null;
  const quickOptions = batchable && ask ? options.filter((option) => policy.isRecommendedOption(ask, option)) : [];
  return { risk, batchable, blockReason, quickOptions };
}

export function workspaceSelectableTaskIds(
  items: readonly WorkspacePendingDecision[],
  policy: WorkspaceBatchPolicy = defaultWorkspaceBatchPolicy,
): string[] {
  const seen = new Set<string>();
  const ids: string[] = [];
  for (const item of items) {
    if (seen.has(item.task_id)) continue;
    const eligibility = workspaceBatchEligibility(item, policy);
    if (!policy.isGroupSelectable(item, eligibility)) continue;
    seen.add(item.task_id);
    ids.push(item.task_id);
  }
  return ids;
}

export function workspaceItemSelected(
  selection: WorkspaceBatchSelection,
  item: WorkspacePendingDecision,
  policy: WorkspaceBatchPolicy = defaultWorkspaceBatchPolicy,
): boolean {
  const fence = selection.get(item.task_id);
  if (!fence) return false;
  if (!workspaceBatchEligibility(item, policy).batchable) return false;
  return policy.selectionFenceMatches(item, fence);
}

export function workspaceSelectedItems(
  selection: WorkspaceBatchSelection,
  items: readonly WorkspacePendingDecision[],
  policy: WorkspaceBatchPolicy = defaultWorkspaceBatchPolicy,
): WorkspacePendingDecision[] {
  const selected: WorkspacePendingDecision[] = [];
  const seen = new Set<string>();
  for (const item of items) {
    if (seen.has(item.task_id)) continue;
    if (!workspaceItemSelected(selection, item, policy)) continue;
    seen.add(item.task_id);
    selected.push(item);
  }
  return selected;
}

export function workspaceToggleSelection(
  current: WorkspaceBatchSelection,
  taskId: string,
  items: readonly WorkspacePendingDecision[],
  policy: WorkspaceBatchPolicy = defaultWorkspaceBatchPolicy,
): WorkspaceBatchSelection {
  const item = items.find((candidate) => candidate.task_id === taskId);
  if (!item) return current;
  const eligibility = workspaceBatchEligibility(item, policy);
  if (!eligibility.batchable) return current;
  const next = new Map(current);
  if (workspaceItemSelected(current, item, policy)) next.delete(taskId);
  else next.set(taskId, policy.selectionFence(item));
  return next;
}

export function workspaceToggleSelectionMany(
  current: WorkspaceBatchSelection,
  candidateIds: readonly string[],
  items: readonly WorkspacePendingDecision[],
  policy: WorkspaceBatchPolicy = defaultWorkspaceBatchPolicy,
): WorkspaceBatchSelection {
  const candidateSet = new Set(candidateIds);
  const selectable = workspaceSelectableTaskIds(items, policy).filter((id) => candidateSet.has(id));
  if (selectable.length === 0) return current;
  const itemById = new Map<string, WorkspacePendingDecision>();
  for (const item of items) {
    if (!itemById.has(item.task_id)) itemById.set(item.task_id, item);
  }
  const allSelected = selectable.every((id) => {
    const item = itemById.get(id);
    return item !== undefined && workspaceItemSelected(current, item, policy);
  });
  const next = new Map(current);
  for (const id of selectable) {
    const item = itemById.get(id);
    if (!item) continue;
    if (allSelected) next.delete(id);
    else next.set(id, policy.selectionFence(item));
  }
  return next;
}

export function workspacePruneSelection(
  current: WorkspaceBatchSelection,
  items: readonly WorkspacePendingDecision[],
  policy: WorkspaceBatchPolicy = defaultWorkspaceBatchPolicy,
): WorkspaceBatchSelection {
  const itemById = new Map<string, WorkspacePendingDecision>();
  for (const item of items) {
    if (!itemById.has(item.task_id)) itemById.set(item.task_id, item);
  }
  let changed = false;
  const kept = new Map<string, WorkspaceBatchSelectionFence>();
  for (const [id, fence] of current) {
    const item = itemById.get(id);
    if (
      !item ||
      !workspaceBatchEligibility(item, policy).batchable ||
      !policy.selectionFenceMatches(item, fence)
    ) {
      changed = true;
      continue;
    }
    kept.set(id, fence);
  }
  return changed ? kept : current;
}

export function workspaceSharedBatchOptions(
  items: readonly WorkspacePendingDecision[],
  policy: WorkspaceBatchPolicy = defaultWorkspaceBatchPolicy,
): string[] {
  if (items.length === 0) return [];
  const eligible = items.filter((item) => workspaceBatchEligibility(item, policy).batchable);
  if (eligible.length !== items.length) return [];
  let labels: string[] | null = null;
  for (const item of eligible) {
    const allowed = workspaceBatchEligibility(item, policy).quickOptions
      .map((option) => option.label)
      .filter(Boolean);
    labels = labels === null ? allowed : labels.filter((label) => allowed.includes(label));
  }
  return labels ?? [];
}

export function workspaceBatchAnswers(
  items: readonly WorkspacePendingDecision[],
  choice: { option?: string; reply?: string },
): WorkspaceDecisionAnswer[] {
  const option = choice.option?.trim() ?? "";
  const reply = choice.reply?.trim() ?? "";
  return items.map((item) => ({
    task_id: item.task_id,
    expected_ask_id: item.ask_id,
    expected_asked_at: item.asked_at,
    ...(option ? { option } : {}),
    ...(reply ? { reply } : {}),
  }));
}
