// With the Task Kernel on, a To-dos address opens Tasks or Personal To-dos. Personal To-dos joins the sidebar
// once its module is available. Its address offers setup while the module is off (views/PersonalTodosStarting.tsx).
import { enabledNavItems, useModuleStates } from "../core/module-host";
import { api } from "./api";
import { itemHeaders, useShownManager } from "./manager-choice";
import { useRoster } from "./managers";
import type { Route } from "./router";
import { PERSONAL_TODOS_PAGE } from "./personal-todos-address";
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

/** Whether the Personal To-dos module's page is up (served and not switched off here). */
export function usePersonalTodosReady(): boolean {
  useModuleStates();
  return enabledNavItems().some((n) => n.key === PERSONAL_TODOS_PAGE);
}

type TodosRoute = Extract<Route, { name: "todos" }>;

/** Where a To-dos address goes once To-dos is split: a to-do to its own page, Personal To-dos' for one of its items
 *  (a task with a personal schedule stays a task) and Tasks' otherwise, the addresses the Inbox opens them at
 *  (`inboxWorkRoute`, lib/inbox-work.ts); the calendar to Personal To-dos' calendar; anything else to Tasks, where what
 *  needs the owner is. While Personal To-dos is not on, Tasks is every to-do's home (the hub lists them all there,
 *  #26743): a to-do opens in Tasks, never on a page that only offers to turn a module on. */
export async function todosSplitTarget(route: TodosRoute, ready: boolean, signal?: AbortSignal): Promise<Route> {
  const manager = route.manager ? { manager: route.manager } : {};
  const personal = (path: string[]): Route => ({ name: "module", module: PERSONAL_TODOS_PAGE, base: PERSONAL_TODOS_PAGE, path, ...manager });
  if (!route.id) return route.view === "calendar" ? personal(["calendar"]) : { name: "tasks", ...manager };
  const mine = await isPersonalItem(route.id, route.manager, ready, signal);
  return mine ? personal(["items", route.id]) : { name: "tasks", id: route.id, ...manager };
}

/** Whether `id` is an item of Personal To-dos, which is on. Tasks handles items that cannot be read. */
async function isPersonalItem(id: string, manager: string | undefined, ready: boolean, signal?: AbortSignal): Promise<boolean> {
  if (!ready) return false;
  const key = encodeURIComponent(id);
  try {
    const { item } = await api<{ item?: { schedule_only?: boolean } }>(`/modules/personal-todos/items/${key}`, { headers: itemHeaders(manager), signal });
    return item !== undefined && item.schedule_only !== true;
  } catch (e) {
    if (signal?.aborted) throw e;
    return false;
  }
}
