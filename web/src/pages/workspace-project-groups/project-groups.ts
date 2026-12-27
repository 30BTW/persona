import { t } from "../../i18n";
import { api, enc } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import type { OwnedWorkspaceTarget } from "../../lib/worktree-actions";

interface Group {
  id: string; name: string; path: string; parent_id?: string; project_count: number; can_delete: boolean;
}
interface Project { id: string; name: string; path: string; group_id?: string }
export interface ProjectCatalog {
  revision: string; groups: Group[]; projects: Project[]; changed_group_id?: string;
}
export type GroupChange =
  | { op: "create"; name: string; parent_id?: string }
  | { op: "rename"; group_id: string; name: string }
  | { op: "delete"; group_id: string; confirm: true }
  | { op: "move"; project_id: string; group_id: string }
  | { op: "ungroup"; project_id: string };

type Request = { op: "list" } | (GroupChange & { revision: string });

/** Every write names the exact catalog the user reviewed. The response replaces that catalog in host order. */
export async function requestGroups(target: OwnedWorkspaceTarget, request: Request, signal: AbortSignal, current: () => boolean) {
  const data = await api<ProjectCatalog>(`/machines/${enc(target.machineId)}/worktree/project-groups`, {
    method: "POST", headers: { [MANAGER_HEADER]: target.manager }, signal, timeout: 55_000, isAuthContextCurrent: current,
    json: { kind: "orca", workspace_id: target.workspaceId, ...request },
  });
  if (!data || typeof data.revision !== "string" || !data.revision || !validRows(data.groups) || !validRows(data.projects)
    || data.groups.some((g) => !Number.isSafeInteger(g.project_count) || g.project_count < 0 || typeof g.can_delete !== "boolean")) {
    throw new Error(t("worktree-actions.group_list_invalid"));
  }
  return data;
}

function validRows(rows: readonly (Group | Project)[]): boolean {
  return Array.isArray(rows) && rows.every((r) => r && typeof r.id === "string" && r.id
    && typeof r.name === "string" && typeof r.path === "string")
    && new Set(rows.map((r) => r.id)).size === rows.length;
}

/** Number only colliding breadcrumbs, in host order. Keep the distinction visible even when a narrow picker clips the end. */
export function groupOptions(groups: readonly Group[]) {
  const counts = new Map<string, number>();
  for (const group of groups) counts.set(group.path, (counts.get(group.path) ?? 0) + 1);
  const next = new Map<string, number>();
  return groups.map(({ id, path }) => {
    if (counts.get(path) === 1) return { value: id, label: path };
    const number = (next.get(path) ?? 0) + 1;
    next.set(path, number);
    return { value: id, label: `(${number}) ${path}` };
  });
}
