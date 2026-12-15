import type { ModelProfileTier, ModelProfileTierCandidate, ModelRoles } from "./model-profiles";
import type { RoleStageKind } from "./role-pipeline";
import { stripToolResultTimestampHeaders } from "./turns";

export interface RoleIdentity {
  handle?: string;
  presetDisplayName?: string;
  engine?: string;
  builtInName?: string;
}

export function normalizeRoleHandle(value: unknown): string | undefined {
  if (typeof value !== "string") return;
  const handle = value.trim().replace(/^@/, "").toLowerCase();
  return /^[a-z0-9_-]+$/.test(handle) ? handle : undefined;
}

export const roleMention = (name: string): string => `@${name.trim().replace(/^@+/, "")}`;

export type RoleDelegationMode = "prefer" | "always";

/** The role's delegation mode; an absent or unknown stored value is the default "prefer". */
export function roleDelegationMode(role?: Pick<ModelProfileTier, "delegation_mode">): RoleDelegationMode {
  return role?.delegation_mode === "always" ? "always" : "prefer";
}

/** The fallback policy the role editor should show; an absent value is the default quota-aware "pace". */
export function roleFallbackPolicy(role?: Pick<ModelProfileTier, "candidate_policy">): "pace" | "ordered" {
  return role?.candidate_policy === "ordered" ? "ordered" : "pace";
}

const ROLE_STAGE_KINDS: readonly RoleStageKind[] = ["investigate", "design", "implement", "verify", "review", "custom"];
const INFERRED_ROLE_KINDS: Record<string, RoleStageKind> = {
  codeinsight: "investigate", review: "review", qa: "verify", verify: "verify", architect: "design", design: "design",
};

/**
 * The stage defaults a collaboration role projects, mirroring the server's rolepipeline.FromTier: an explicit
 * pipeline_kind wins; otherwise the handle and read-only constraint name the kind (codeinsight investigates, review
 * reviews, qa/verify verify, architect/design design, another read-only role investigates, another writable role
 * implements in a worktree). An explicit pipeline_worktree overrides the implement default; a read-only, review or
 * verify role never uses one.
 */
export function rolePipelineDefaults(
  id: string,
  role: Pick<ModelProfileTier, "pipeline_kind" | "pipeline_worktree" | "readonly">,
): { kind: RoleStageKind; readonly: boolean; worktree: boolean } {
  const handle = id.trim().replace(/^@/, "").toLowerCase();
  let readonly = Boolean(role.readonly);
  let kind: RoleStageKind;
  if (role.pipeline_kind && (ROLE_STAGE_KINDS as readonly string[]).includes(role.pipeline_kind)) {
    kind = role.pipeline_kind;
  } else {
    const inferred = INFERRED_ROLE_KINDS[handle];
    if (inferred) {
      kind = inferred;
      readonly = true;
    } else {
      kind = readonly ? "investigate" : "implement";
    }
  }
  let worktree = kind === "implement" && !readonly;
  if (role.pipeline_worktree !== undefined) worktree = role.pipeline_worktree;
  if (readonly || kind === "review" || kind === "verify") worktree = false;
  return { kind, readonly, worktree };
}

/**
 * Whether a fallback chain shares one point of failure: every candidate on the same source, or every named model
 * identical. It is advisory only: a shared-source chain can still be saved.
 */
export function fallbackDiversityIssue(
  candidates: Pick<ModelProfileTierCandidate, "launcher" | "model">[],
): "source" | "model" | undefined {
  const filled = candidates.filter((candidate) => Boolean(candidate.launcher || candidate.model));
  if (filled.length < 2) return;
  const launchers = new Set(filled.map((candidate) => candidate.launcher).filter(Boolean));
  if (launchers.size === 1) return "source";
  const models = filled.map((candidate) => candidate.model?.trim()).filter(Boolean);
  if (models.length === filled.length && new Set(models).size === 1) return "model";
  return;
}

/** Undefined means the live catalog has yet to answer. Null means the hub has no role catalog. */
export function resolveCollaborationRole(identity: RoleIdentity, catalog?: ModelRoles | null) {
  const handle = normalizeRoleHandle(identity.handle);
  const entries = Object.entries(catalog?.roles ?? {});
  const entry = handle ? entries.find(([key]) => normalizeRoleHandle(key) === handle)
    ?? entries.find(([, role]) => role.aliases?.some((alias) => normalizeRoleHandle(alias) === handle)) : undefined;
  const role = entry?.[1];
  return {
    handle,
    name: identity.presetDisplayName?.trim() || role?.display_name?.trim() || identity.builtInName ||
      (catalog !== undefined && handle ? `@${handle}` : undefined),
    engine: identity.engine || role?.runtime || role?.launcher,
  };
}

const record = (value: unknown): Record<string, unknown> | undefined =>
  value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : undefined;
const textOf = (value: unknown) => typeof value === "string" ? value.trim() || undefined : undefined;

/** A role snapshot may be in a launch receipt or the resolved task in a single-task plan. */
export function collaborationReceipt(text?: string) {
  const body = text && stripToolResultTimestampHeaders(text).trim();
  if (!body || !body.startsWith("{")) return;
  let raw: Record<string, unknown> | undefined;
  try {
    raw = record(JSON.parse(body));
  } catch {
    return;
  }
  if (!raw) return;
  const planTasks = record(raw.plan)?.tasks ?? raw.tasks;
  const task = Array.isArray(planTasks) && planTasks.length === 1 ? record(planTasks[0]) : undefined;
  const launch = record(raw.launch) ?? record(task?.resolved) ?? raw;
  const session_id = textOf(raw.session_id);
  const handle = textOf(launch.preset);
  const presetDisplayName = textOf(launch.preset_display_name);
  if (!session_id && !handle && !presetDisplayName) return;
  return {
    raw, session_id, machine_id: textOf(raw.machine_id), todo_id: textOf(raw.todo_id),
    role: { handle, presetDisplayName, engine: textOf(launch.agent) ?? textOf(launch.runtime) ?? textOf(launch.legacy_launcher) },
    model: textOf(launch.actual_model) ?? textOf(launch.model), speed: textOf(launch.speed),
  };
}
