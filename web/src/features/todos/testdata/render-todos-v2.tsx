// Shared fixtures for the Web Todos v2 route regression suites.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, vi } from "vitest";
import { todoID } from "../../../lib/ids-wire";
import { todoAskID, type TodoBoardProjection } from "../../../lib/todo-board-wire";
import type { Todo } from "../../../lib/todos";
import type { TodoSummary } from "../../../lib/todo-view-wire";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const api = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: (path: string, init?: unknown) => api(path, init),
}));

const { getState, patchAssistant, reset } = await import("../../../lib/store");
const { TodosView } = await import("../../../views/Todos");
const { t } = await import("../../../i18n");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const NOW = Date.parse("2026-11-24T12:00:00.000Z");
const HOUR = 3_600_000;
const iso = (agoMs: number) => new Date(NOW - agoMs).toISOString();

let host: HTMLDivElement;
let root: Root;
const remountRoot = () => { root = createRoot(host); };
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const seed = (patch: Record<string, unknown>) => Object.assign(getState() as unknown as Record<string, unknown>, patch);

// The view as the wire carries it: raw strings, which may be a newer hub's values the closed types do not know.
const view = (section: string, reason: string, phase: string, rank = 0): TodoSummary => ({ phase, section, reason, rank }) as TodoSummary;

const sampleTodos: Todo[] = [
  // Personal to-do without project
  {
    id: "personal_plain",
    title: "Buy coffee beans",
    created_at: iso(5 * HOUR),
    updated_at: iso(4 * HOUR),
    view: view("todo", "rest", "todo", 0),
  },
  // Personal to-do with explicit audience="human" and assigned project
  {
    id: "personal_proj",
    title: "Plan Q4 offsite",
    project: "ops",
    audience: "human",
    created_at: iso(4 * HOUR),
    updated_at: iso(3 * HOUR),
    view: view("todo", "rest", "todo", 1),
  },
  // Agent-backed task with assigned project
  {
    id: "task_agent",
    title: "Fix login timeout",
    project: "persona",
    agents: [{ machine_id: "m1", session_id: "s1", linked_at: iso(2 * HOUR) }],
    created_at: iso(3 * HOUR),
    updated_at: iso(2 * HOUR),
    view: view("working", "agent_running", "working", 0),
  },
  // Supervised task without project
  {
    id: "task_supervised",
    title: "Audit release checklist",
    origin: "conv-main",
    supervision: { supervisor: "main", state: "needs_user" },
    created_at: iso(2 * HOUR),
    updated_at: iso(1 * HOUR),
    view: view("needs_you", "owner_decides", "needs_you", 0),
  },
  // Explicit autonomous task, done
  {
    id: "task_done",
    title: "Run nightly benchmark",
    audience: "autonomous",
    created_at: iso(6 * HOUR),
    updated_at: iso(1 * HOUR),
    done_at: iso(1 * HOUR),
    view: view("done", "closed", "done", 0),
  },
];

const kbProjects = [
  { id: "persona", slug: "persona", name: "Persona Core" },
  { id: "ops", slug: "ops", name: "Operations" },
];

beforeEach(() => {
  reset();
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(NOW);
  api.mockReset();
  api.mockImplementation(async (path: string) => {
    if (path.includes("/kb")) return { items: kbProjects };
    return {};
  });
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  remountRoot();
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  localStorage.clear();
  reset();
  vi.useRealTimers();
});

export function testBoard(todos: readonly Todo[]): TodoBoardProjection {
  const open = todos.filter((todo) => !todo.done_at);
  const done = todos.filter((todo) => todo.done_at && !todo.cancelled_at);
  const cancelled = todos.filter((todo) => todo.cancelled_at);
  const decisions = open.filter((todo) => todo.ask?.outcome === "decide");
  const group = (key: TodoBoardProjection["status_groups"][number]["key"], rows: readonly Todo[]) => ({
    key, total_count: rows.length, visible_count: rows.length, entries: rows.map((row) => ({ todo_id: todoID(row.id) })),
  });
  return {
    status_groups: [group("needs_you", decisions), group("todo", open.filter((todo) => !decisions.includes(todo))),
      group("done", done), group("cancelled", cancelled)],
    direction_groups: [],
    sidebar_tree: [],
    counts: { needs_you: decisions.length, todo: open.length - decisions.length, open_total: open.length,
      in_progress: 0, pending_review: 0, waiting: 0, can_wait: 0, someday: 0, done: done.length, cancelled: cancelled.length },
    pending_decisions: decisions.map(({ id, ask }) => ({
      todo_id: todoID(id), ask_id: todoAskID("ask-" + id), asked_at: ask!.asked_at,
      ask: { outcome: "decide", verdict: ask!.verdict, asked_at: ask!.asked_at, question: ask!.question,
        recommend: ask!.recommend, options: ask!.options?.map(({ label, leads_to }) => ({ label, leads_to: leads_to ?? "" })) },
    })),
  };
}

const render = async ({
  todos = sampleTodos,
  sharedBlockers = [],
  todoBoard = null,
  sessions = {},
  todosV2,
  assistantManager,
  leaders,
  conversations = [],
  grouping = "status",
  selectedId,
}: {
  todos?: Todo[];
  sharedBlockers?: unknown[];
  todoBoard?: TodoBoardProjection | null;
  sessions?: Record<string, unknown[]>;
  todosV2?: boolean;
  assistantManager?: string;
  leaders?: string[];
  conversations?: unknown[];
  grouping?: "status" | "folder" | "direction" | "due";
  selectedId?: string;
} = {}) => {
  localStorage.setItem("persona.todos.grouping", grouping);
  seed({
    todos,
    sharedBlockers,
    todoBoard,
    todosLoaded: true,
    sessions,
    interactions: [],
    answered: {},
    features: ["todo_view"],
    assistant:
      todosV2 === undefined && assistantManager === undefined && leaders === undefined && conversations.length === 0
        ? { machine_id: "m1", main: "main", conversations: [] }
        : {
            machine_id: "m1",
            main: "main",
            conversations,
            ...(leaders !== undefined ? { leaders } : {}),
            ...(assistantManager !== undefined ? { manager: assistantManager } : {}),
            ...(todosV2 !== undefined ? { todos_v2: todosV2 } : {}),
          },
  });
  await act(async () => root.render(<TodosView selectedId={selectedId} />));
  await flush();
};

const summary = () => host.querySelector("[data-testid=todos-summary]")?.textContent ?? "";
const visibleTodoIds = () => [...host.querySelectorAll<HTMLElement>("[data-todo]")].map((el) => el.dataset.todo);
const openFilterMenu = async () => {
  const trigger = host.querySelector<HTMLElement>('[data-testid="todos-filter"] button');
  expect(trigger, "expected the filter/sort menu trigger").toBeTruthy();
  await act(async () => trigger!.click());
  await flush();
};
// #18023: the type choice (All / Personal / Tasks) lives in the filter menu's first section, no longer a standalone
// segmented control. The section's heading separates its three radio rows from the status filters (whose "All" label
// otherwise collides), so rows are read between that heading and the next one.
const menuEl = () => document.body.querySelector<HTMLElement>("[data-menu]");
// A generic menu row by its visible text: menu rows carry no stable key attribute, and labels are localized anyway.
const menuRowByText = (needle: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>("[data-menu] button")].find((b) => b.textContent?.includes(needle)) ?? null;
const kindMenuRows = (): HTMLButtonElement[] => {
  const menu = menuEl();
  if (!menu) return [];
  const heading = [...menu.querySelectorAll<HTMLElement>('[role="presentation"]')]
    .find((el) => el.textContent?.trim() === t("todos.kind_filter_label"));
  if (!heading) return [];
  const rows: HTMLButtonElement[] = [];
  let node = heading.nextElementSibling;
  while (node && node.getAttribute("role") !== "presentation") {
    if (node.matches('button[role="menuitemradio"],button[role="menuitem"]')) rows.push(node as HTMLButtonElement);
    node = node.nextElementSibling;
  }
  return rows;
};
const kindFilterEl = () => {
  const rows = kindMenuRows();
  return rows.length ? (rows[0]!.closest("[data-menu]") as HTMLElement | null) : null;
};
const clickKind = async (label: string) => {
  if (!kindMenuRows().length) await openFilterMenu();
  const btn = kindMenuRows().find((b) => b.textContent?.trim() === label);
  expect(btn, `expected kind filter option "${label}"`).toBeTruthy();
  await act(async () => btn!.click());
  await flush();
};

export {
  api,
  clickKind,
  flush,
  getState,
  host,
  HOUR,
  iso,
  kbProjects,
  kindFilterEl,
  kindMenuRows,
  menuRowByText,
  NOW,
  openFilterMenu,
  patchAssistant,
  render,
  remountRoot,
  root,
  sampleTodos,
  seed,
  summary,
  t,
  TodosView,
  view,
  visibleTodoIds,
};
