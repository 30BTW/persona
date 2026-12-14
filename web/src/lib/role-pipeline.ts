// The multi-role stage pipeline (Labs: collaboration_roles): one durable document per to-do, served by the manager.
// Only loaded when the Labs switch is on; a default install makes no request.
import { api } from "./api";
import { MANAGER_HEADER } from "./manager-choice";

export type RoleStageKind = "investigate" | "design" | "implement" | "verify" | "review" | "custom";
export type RolePipelineState = "ready" | "running" | "rework" | "pending_review" | "completed" | "needs_user" | "cancelled";

export interface RoleStageContract {
  commit?: boolean;
  artifact?: boolean;
  verdict?: boolean;
  summary?: boolean;
}

export interface RolePipelineStage {
  id: string;
  kind: RoleStageKind;
  role: string;
  runtime?: string;
  model?: string;
  launcher?: string;
  worktree?: boolean;
  readonly?: boolean;
  prompt?: string;
  contract: RoleStageContract;
}

export interface RolePipelineAttempt {
  stage_index: number;
  role: string;
  kind: string;
  round: number;
  head?: string;
  artifact_ref?: string;
  verdict?: string;
  summary?: string;
  findings?: string[];
  rework_to_stage?: number;
  accepted: boolean;
  reason?: string;
  at: string;
}

export interface RolePipelineRework {
  from_stage: number;
  to_stage: number;
  round: number;
  findings: string[];
  head?: string;
  artifact_ref?: string;
  summary?: string;
  at: string;
}

export interface RolePipelineHotSwap {
  stage_index: number;
  from_role: string;
  to_role: string;
  runtime?: string;
  model?: string;
  launcher?: string;
  reason?: string;
  handoff_sent: boolean;
  at: string;
}

export interface RolePipeline {
  todo_id: string;
  title?: string;
  stages: RolePipelineStage[];
  max_rework_rounds: number;
  state: RolePipelineState;
  current: number;
  rework_rounds: number;
  attempts?: RolePipelineAttempt[];
  reworks?: RolePipelineRework[];
  hot_swaps?: RolePipelineHotSwap[];
  stage_heads?: string[];
  created_at: string;
  updated_at: string;
  revision?: number;
}

export interface RolePipelineResponse {
  pipeline?: RolePipeline;
}

export interface CollaborationRole {
  role: string;
  name: string;
  purpose: string;
  avoid?: string;
  kind: RoleStageKind;
  capability: RoleStageKind;
  default_kind: RoleStageKind;
  runtime: string;
  model?: string;
  delegation_mode?: string;
  readonly: boolean;
  worktree: boolean;
  default_contract: RoleStageContract;
  custom?: boolean;
}

export interface RolePipelinePlanSpec {
  enabled: boolean;
  stages?: RolePipelineStage[];
  max_rework_rounds?: number;
}

const headers = (manager?: string) => (manager ? { [MANAGER_HEADER]: manager } : undefined);

/** A local pipeline change (start, hot swap, cancel) tells every rail of the same task to refresh at once, so the
 *  standalone Agent page and its TaskPanel never disagree for a poll interval. */
export const ROLE_PIPELINE_CHANGED_EVENT = "persona:role-pipeline-changed";

export function announceRolePipelineChange(todoId: string) {
  if (typeof window !== "undefined") window.dispatchEvent(new CustomEvent(ROLE_PIPELINE_CHANGED_EVENT, { detail: { todoId } }));
}

/** The to-do's pipeline, or null when it has none (404). */
export async function readRolePipeline(todoId: string, manager?: string, signal?: AbortSignal): Promise<RolePipeline | null> {
  try {
    const res = await api<RolePipelineResponse>(`/todos/${encodeURIComponent(todoId)}/pipeline`, { headers: headers(manager), signal });
    return res.pipeline ?? null;
  } catch (e) {
    if ((e as { status?: number }).status === 404) return null;
    throw e;
  }
}

export async function startRolePipeline(todoId: string, manager: string | undefined, stages: RolePipelineStage[], maxReworkRounds: number): Promise<RolePipeline> {
  const res = await api<RolePipelineResponse>(`/todos/${encodeURIComponent(todoId)}/pipeline`, {
    method: "POST", headers: headers(manager), json: { stages, max_rework_rounds: maxReworkRounds },
  });
  if (!res.pipeline) throw new Error("no pipeline");
  return res.pipeline;
}

export async function hotSwapRole(todoId: string, manager: string | undefined, role: string, reason?: string): Promise<RolePipeline> {
  const res = await api<RolePipelineResponse>(`/todos/${encodeURIComponent(todoId)}/pipeline/hot-swap`, {
    method: "POST", headers: headers(manager), json: { role, reason },
  });
  if (!res.pipeline) throw new Error("no pipeline");
  return res.pipeline;
}

export async function cancelRolePipeline(todoId: string, manager?: string): Promise<RolePipeline> {
  const res = await api<RolePipelineResponse>(`/todos/${encodeURIComponent(todoId)}/pipeline/cancel`, {
    method: "POST", headers: headers(manager), json: {},
  });
  if (!res.pipeline) throw new Error("no pipeline");
  return res.pipeline;
}

export interface CollaborationRoleConfig {
  role: string;
  name: string;
  purpose: string;
  avoid?: string;
  kind?: RoleStageKind;
  capability?: RoleStageKind;
  runtime?: string;
  model?: string;
  delegation_mode?: string;
  readonly?: boolean;
  worktree?: boolean;
  default_contract?: RoleStageContract;
}

export async function readCollaborationRoles(manager?: string, signal?: AbortSignal): Promise<CollaborationRole[]> {
  const res = await api<{ roles: CollaborationRole[] }>("/assistant/collaboration-roles", { headers: headers(manager), signal });
  return res.roles ?? [];
}

/** Replace the owner's configured role definitions; the defaults and this catalog resolve into the stage catalog. */
export async function writeCollaborationRoles(manager: string | undefined, roles: CollaborationRoleConfig[]): Promise<CollaborationRole[]> {
  const res = await api<{ roles: CollaborationRole[] }>("/assistant/collaboration-roles", {
    method: "PUT", headers: headers(manager), json: { roles },
  });
  return res.roles ?? [];
}

/** The default Bug Fix pipeline: read-only investigation → isolated implementation → exact-commit review. */
export function defaultBugFixPipeline(): RolePipelineStage[] {
  return [
    {
      id: "investigate", kind: "investigate", role: "@codeinsight", runtime: "claude", readonly: true,
      prompt: "Find the failing path, the smallest safe fix and the tests that prove it. Hand on your findings as an artifact.",
      contract: { artifact: true },
    },
    {
      id: "implement", kind: "implement", role: "@dev", runtime: "claude", worktree: true,
      prompt: "Implement the fix in this task's isolated worktree, add the regression test, and commit it. Report the full commit SHA.",
      contract: { commit: true },
    },
    {
      id: "review", kind: "review", role: "@review", runtime: "claude",
      prompt: "Review exactly the reported commit: correctness, regressions, tests and scope. Pass it, or list every blocking problem and send it back.",
      contract: { commit: true, verdict: true },
    },
  ];
}

export function shortHead(head?: string): string {
  if (!head) return "";
  return head.slice(0, 10);
}
