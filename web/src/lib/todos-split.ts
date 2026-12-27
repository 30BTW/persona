import type { TargetTasksCapability } from "../features/tasks/target-capability";
import { useShownManager } from "./manager-choice";
import { useRoster } from "./managers";
import type { Route } from "./router";
import { useStore } from "./store";

export { isPersonalTodosAddress, PERSONAL_TODOS_PAGE } from "./personal-todos-address";

/** Whether the Task Kernel reads are on for the assistant shown: its roster entry's flag, else the hub's. */
export function useTodosSplit(): boolean {
  const roster = useRoster();
  const shown = useShownManager();
  const hub = useStore((s) => s.features.includes("tasks_contracts_v1") || s.assistant?.tasks_kernel === true);
  const entry = roster?.managers.find((m) => m.id === shown);
  return entry ? entry.tasks_contracts_v1 === true : hub;
}

export type TodosRoute = Extract<Route, { name: "todos" }>;
type LegacyTarget = Extract<TargetTasksCapability, { status: "confirmed_legacy" }>;
export type TodosLinkStatus = "unknown" | "offline" | "forbidden";

export type TodosDestination =
  | { kind: "legacy"; target: LegacyTarget }
  | { kind: "unavailable"; status: TodosLinkStatus }
  | { kind: "read-item"; manager: string; id: string }
  | { kind: "replace"; route: Extract<Route, { name: "tasks" | "module" }> };
