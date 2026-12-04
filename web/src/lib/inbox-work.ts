import { useSyncExternalStore } from "react";
import { moduleOn, useModuleStates } from "../core/module-host";
import { resolveTasksCapability, supportsTasksInbox } from "../features/tasks/api";
import type { InboxItem } from "./inbox";
import { useKnownDefault } from "./manager-choice";
import { currentRoster, onRoster } from "./managers";
import type { Route } from "./router";
import { useStore } from "./store";
import { explicitTodoItemType, type Todo } from "./todos";

const PERSONAL_TODOS = "personal-todos";

export type InboxWorkKind = "task" | "personal";

export interface InboxWorkScope {
  manager?: string;
  tasksKernel: boolean;
  tasksInbox: boolean;
  personalTodos: boolean;
}

/** An Inbox item without a manager stamp belongs to the default assistant. */
export function useInboxWorkScope(): (manager?: string) => InboxWorkScope {
  useModuleStates();
  const roster = useSyncExternalStore(onRoster, currentRoster, currentRoster);
  const defaultManager = useKnownDefault();
  const { features, assistantManager, tasks_kernel } = useStore((s) => ({
    features: s.features, assistantManager: s.assistant?.manager, tasks_kernel: s.assistant?.tasks_kernel,
  }));
  return (manager) => {
    const owner = manager || roster?.default || defaultManager || undefined;
    const options = {
      features,
      roster,
      targetManager: owner,
      assistant: (assistantManager || roster?.default || defaultManager) === owner ? { tasks_kernel } : undefined,
    };
    const tasksKernel = resolveTasksCapability(options).canRead;
    return {
      manager: owner,
      tasksKernel,
      tasksInbox: tasksKernel && supportsTasksInbox(options),
      personalTodos: tasksKernel && moduleOn(PERSONAL_TODOS, undefined, owner),
    };
  };
}

export function canAddInboxTodo(scope: InboxWorkScope): boolean {
  return !scope.tasksKernel || scope.personalTodos;
}

/** The hub omits empty arrays. A manager with Inbox task commands also serves the projection. */
export function hasInboxWorkProjection(item: InboxItem, scope: InboxWorkScope): boolean {
  return scope.tasksInbox || item.linked_tasks !== undefined || item.linked_personal_todos !== undefined || item.external_entities !== undefined;
}

export function inboxWorkRoute(id: string, scope?: InboxWorkScope, kind: InboxWorkKind = "task"): Route | undefined {
  if (!scope?.tasksKernel) return { name: "todos", id };
  if (kind === "task") return { name: "tasks", id, manager: scope.manager };
  return scope.personalTodos ? {
    name: "module", module: PERSONAL_TODOS, base: PERSONAL_TODOS, path: ["items", id], manager: scope.manager,
  } : undefined;
}

/** The old parent and history links call both kinds "todo". Match the projection by ID before using older evidence. */
export function inboxWorkReference(id: string, item: InboxItem | undefined, legacy?: Todo, filedAsPersonal = false): {
  kind: InboxWorkKind;
  title?: string;
} {
  const task = item?.linked_tasks?.find((link) => link.id === id);
  if (task) return { kind: "task", title: task.title };
  const personal = item?.linked_personal_todos?.find((link) => link.id === id);
  if (personal) return { kind: "personal", title: personal.title };
  return { kind: explicitTodoItemType(legacy?.item_type) ?? (filedAsPersonal ? "personal" : "task"), title: legacy?.title };
}
