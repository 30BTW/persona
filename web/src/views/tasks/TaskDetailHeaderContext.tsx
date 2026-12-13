// Panel-tier React context bridging Core TaskDetailView's sticky top bar breadcrumb and
// Tier-2 external sources with optional `tasks.detail` slot contributors (zero module imports,
// keeps Core unaware of modules, #19908 P4-14b / P4-19c).
import { createContext, useContext } from "react";

import type { MenuItem } from "../../ui/menu-model";

export interface TaskDetailBoundRepository {
  id: string;
  label: string;
  providerName?: string;
  url?: string;
}

export interface TaskDetailBreadcrumbData {
  direction?: {
    id: string;
    label: string;
    onOpen?: () => void;
  };
  parent?: {
    id: string;
    title: string;
    onOpen: () => void;
  };
  childProgress?: {
    done: number;
    total: number;
    needsYou?: number;
  };
}

export interface TaskDetailHeaderBridge {
  setTools?: (items: MenuItem[]) => void;
  setBreadcrumb: (data: TaskDetailBreadcrumbData | null) => void;
  setRepositories?: (repositories: readonly TaskDetailBoundRepository[]) => void;
}

export const TaskDetailHeaderContext = createContext<TaskDetailHeaderBridge | null>(null);

export function useTaskDetailHeaderBridge(): TaskDetailHeaderBridge | null {
  return useContext(TaskDetailHeaderContext);
}
