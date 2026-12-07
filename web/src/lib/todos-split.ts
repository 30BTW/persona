// To-dos split into Personal To-dos and Tasks (#24893): once the Task Kernel is on for the assistant shown, the sidebar
// lists those two pages in To-dos' place and a To-dos address opens the matching one. Personal To-dos is there from the
// first moment, its module loaded or not: until the module is up its address shows how far it is (a restart under way,
// one to do, or why it did not start, views/PersonalTodosStarting.tsx), never To-dos again. With the Task Kernel off,
// To-dos stays as it was (docs/web/web.md "To-dos, Personal To-dos and Tasks").
import { enabledNavItems, moduleById, useModuleStates, type ModuleNavItem } from "../core/module-host";
import { api } from "./api";
import { itemHeaders, useShownManager } from "./manager-choice";
import { useRoster } from "./managers";
import type { Route } from "./router";
import { PERSONAL_TODOS_PAGE } from "./personal-todos-address";
import { useStore } from "./store";
import { isAgentTask, type Todo } from "./todos";

export { isPersonalTodosAddress, PERSONAL_TODOS_PAGE } from "./personal-todos-address";

/** Whether the Task Kernel reads are on for the assistant shown: its roster entry's flag, else the hub's. */
export function useTasksKernelOn(): boolean {
  const roster = useRoster();
  const shown = useShownManager();
  const hub = useStore((s) => s.features.includes("tasks_contracts_v1") || s.assistant?.tasks_kernel === true);
  const entry = roster?.managers.find((m) => m.id === shown);
  return entry ? entry.tasks_contracts_v1 === true : hub;
}

/** Whether To-dos has given way to Personal To-dos and Tasks: the Task Kernel is on. */
export const useTodosSplit = useTasksKernelOn;

/** Whether the Personal To-dos module's page is up (served and not switched off here). */
export function usePersonalTodosReady(): boolean {
  useModuleStates();
  return enabledNavItems().some((n) => n.key === PERSONAL_TODOS_PAGE);
}

/** Personal To-dos' sidebar entry while its module is not up: the module's own, which this build has registered
 *  (none in a build without the module). */
export function personalTodosNavItem(): ModuleNavItem | undefined {
  return moduleById(PERSONAL_TODOS_PAGE)?.navItems?.find((n) => n.key === PERSONAL_TODOS_PAGE);
}

type TodosRoute = Extract<Route, { name: "todos" }>;

/** Where a To-dos address goes once To-dos is split: a to-do to its own page, Personal To-dos' for one of its items
 *  (a task with a personal schedule stays a task) and Tasks' otherwise, the addresses the Inbox opens them at
 *  (`inboxWorkRoute`, lib/inbox-work.ts); the calendar to Personal To-dos' calendar; anything else to Tasks, where what
 *  needs the owner is. Whose an item is: the module's answer while it is up, else the to-do as this app read it. */
export async function todosSplitTarget(route: TodosRoute, ready: boolean, signal?: AbortSignal, known?: (id: string) => Todo | undefined): Promise<Route> {
  const manager = route.manager ? { manager: route.manager } : {};
  const personal = (path: string[]): Route => ({ name: "module", module: PERSONAL_TODOS_PAGE, base: PERSONAL_TODOS_PAGE, path, ...manager });
  if (!route.id) return route.view === "calendar" ? personal(["calendar"]) : { name: "tasks", ...manager };
  const mine = ready ? await isPersonalItem(route.id, route.manager, signal) : isPersonalTodo(known?.(route.id));
  return mine ? personal(["items", route.id]) : { name: "tasks", id: route.id, ...manager };
}

/** Whether `id` is one of Personal To-dos' own items: the module answers 404 for one outside its checklist. Any other
 *  failure counts as a task, whose page says what went wrong. */
async function isPersonalItem(id: string, manager: string | undefined, signal?: AbortSignal): Promise<boolean> {
  try {
    const res = await api<{ item?: { schedule_only?: boolean } }>(`/modules/personal-todos/items/${encodeURIComponent(id)}`, {
      headers: itemHeaders(manager),
      signal,
    });
    return res?.item !== undefined && res.item.schedule_only !== true;
  } catch (e) {
    if (signal?.aborted) throw e;
    return false;
  }
}

/** A to-do this app has read is a personal one when it is not an Agent's task (`isAgentTask`); one it has not read
 *  counts as a task. */
function isPersonalTodo(todo: Todo | undefined): boolean {
  return todo !== undefined && !isAgentTask(todo);
}
