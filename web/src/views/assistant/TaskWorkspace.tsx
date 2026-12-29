import { Suspense } from "react";
import { t } from "../../i18n";
import type { PlanTask, TaskPlan, TaskWorkspace, TaskWorkspaceMode } from "../../lib/feed";
import { lazyPage } from "../../lib/lazy-page";

const WorkspaceControls = lazyPage(() => import("./TaskWorkspaceControls").then((m) => m.TaskWorkspaceControls));

const WORKSPACE_MODE_KEYS: Record<TaskWorkspaceMode, string> = {
  new: "assistant-tasks.workspace_new",
  existing: "assistant-tasks.workspace_existing",
  none: "assistant-tasks.workspace_none",
  scratch: "assistant-tasks.workspace_scratch",
  backend: "assistant-tasks.workspace_backend",
  container: "assistant-tasks.workspace_container",
  space: "assistant-tasks.workspace_space",
};

function knownWorkspaceMode(w?: TaskWorkspace): TaskWorkspaceMode | undefined {
  if (!w) return undefined;
  if (typeof w === "string") {
    const mode = w.trim();
    return Object.hasOwn(WORKSPACE_MODE_KEYS, mode) ? (mode as TaskWorkspaceMode) : undefined;
  }
  if (typeof w === "object") {
    const rec = w as Record<string, unknown>;
    if (typeof rec.mode === "string") {
      const mode = rec.mode.trim();
      if (Object.hasOwn(WORKSPACE_MODE_KEYS, mode)) return mode as TaskWorkspaceMode;
    }
    if ("backend" in rec && rec.backend) return "backend";
    if ("container" in rec && rec.container) return "container";
    if ("existing" in rec && typeof rec.existing === "string") return "existing";
    if ("new" in rec && rec.new !== undefined) return "new";
    if ("scratch" in rec && rec.scratch) return "scratch";
    if ("none" in rec && rec.none) return "none";
  }
  return undefined;
}

export function workspaceMode(w?: TaskWorkspace): TaskWorkspaceMode {
  return knownWorkspaceMode(w) ?? "none";
}

export function TaskWorkspaceLine({ task, compact }: { task: PlanTask; compact?: boolean }) {
  if (!task.workspace) return null;
  const path = task.workspace_resolved?.path ?? task.cwd;
  const mode = knownWorkspaceMode(task.workspace);
  const parts = [t("assistant-tasks.workspace"), mode ? t(WORKSPACE_MODE_KEYS[mode]) : "", path].filter(Boolean);
  return <div className={compact ? "min-w-0 truncate text-label text-ink-2" : "min-w-0 text-[12px] break-all text-ink-2"} title={compact ? path : undefined} data-task-workspace>
    {parts.join(" · ")}
  </div>;
}

export interface TaskWorkspaceEditorProps {
  plan: TaskPlan; index: number; disabled?: boolean; onChange: (workspace: TaskWorkspace) => void;
}

function isEditableWorkspaceMode(mode: TaskWorkspaceMode): mode is "new" | "existing" | "none" {
  return mode === "new" || mode === "existing" || mode === "none";
}

/** Only a plan with workspace policy needs the editor; the first screen keeps just its summary. */
export function TaskWorkspaceEditor(props: TaskWorkspaceEditorProps) {
  const task = props.plan.tasks[props.index];
  if (!task.workspace) return null; // Older hubs retain their original card.
  const mode = knownWorkspaceMode(task.workspace);
  if (!mode || !isEditableWorkspaceMode(mode)) return <TaskWorkspaceLine task={task} />;
  return <Suspense fallback={<TaskWorkspaceLine task={task} />}>
    <WorkspaceControls {...props} mode={mode} />
  </Suspense>;
}
