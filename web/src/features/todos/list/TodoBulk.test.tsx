// @vitest-environment jsdom
// Selecting several to-dos and acting on them at once (2026-12-01): Select in the toolbar turns check boxes on, a click,
// a section's Select all, Cmd/Ctrl+A and Shift+click pick rows, and the bar at the list's foot completes, re-dates or
// deletes each picked to-do through its own existing call, keeping the failed ones picked for Retry. Overview's "only
// these" view picks them all in one click. The hub is faked; the data made up.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { dayKey } from "../../../lib/todo-calendar";
import type { Todo } from "../../../lib/todos";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const api = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: (path: string, init?: unknown) => api(path, init),
}));

const { getState } = await import("../../../lib/store");
const { clearOnlyTodos, showOnlyTodos } = await import("../../../lib/todo-only");
const { dueChoices } = await import("../../../views/todo-row-menu");
const { TodosView } = await import("../../../views/Todos");
const { Toasts } = await import("../../../ui/atoms");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const stamp = new Date(2026, 10, 1).toISOString();
const timed = new Date(2026, 10, 12, 15, 30).toISOString();
const todo = (id: string, title: string, extra: Partial<Todo> = {}): Todo =>
  ({ id, title, due_date: "2026-11-10", created_at: stamp, updated_at: stamp, ...extra }) as Todo;

let hub: Todo[] = [];
/** A PATCH or DELETE to one of these fails, with this error, while it is set. */
let failing = new Map<string, string>();
const fakeHub = async (path: string, init?: unknown): Promise<unknown> => {
  const { method, json } = (init ?? {}) as { method?: string; json?: Record<string, unknown> };
  const id = path.startsWith("/todos/") ? path.slice("/todos/".length) : "";
  if (id && failing.has(id) && (method === "PATCH" || method === "DELETE")) throw new Error(failing.get(id));
  if (method === "PATCH" && id) {
    const i = hub.findIndex((x) => x.id === id);
    const done = json?.done === true ? { done_at: new Date().toISOString() } : json?.done === false ? { done_at: null } : {};
    hub[i] = { ...hub[i], ...done, ...("due_date" in (json ?? {}) ? { due_date: json!.due_date as string, due_at: null } : {}),
      ...("due_at" in (json ?? {}) ? { due_at: json!.due_at as string | null, ...(json!.due_at === null ? { due_date: null } : {}) } : {}) };
    return { todo: hub[i] };
  }
  if (method === "DELETE" && id) {
    hub = hub.filter((x) => x.id !== id);
    return { ok: true };
  }
  if (path === "/todos" && !method) return { todos: hub };
  return path.endsWith("/launchers") ? { launchers: [] } : {};
};
const writes = (method: string) =>
  api.mock.calls.filter(([, init]) => (init as { method?: string } | undefined)?.method === method)
    .map(([path, init]) => [path, (init as { json?: unknown }).json]);

const q = <T extends Element = HTMLElement>(sel: string) => document.querySelector<T>(sel);
const rowButton = (id: string) => q<HTMLButtonElement>(`[data-testid=todos-list-column] [data-todo="${id}"] [data-testid=todo-row-open]`);
const picked = () =>
  [...document.querySelectorAll<HTMLElement>("[data-testid=todos-list-column] [data-todo] [data-testid=todo-row-open][aria-checked=true]")]
    .map((b) => b.closest<HTMLElement>("[data-todo]")!.dataset.todo);
const bar = () => q("[data-testid=todos-bulk-bar]");
const status = () => q("[data-testid=todos-bulk-status]")?.textContent ?? "";
const press = async (el: Element | null, init: MouseEventInit = {}) => {
  expect(el, "element").toBeTruthy();
  await act(async () => void el!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, ...init })));
  await flush();
};
const key = async (k: string, init: KeyboardEventInit = {}) => {
  await act(async () => void window.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...init })));
  await flush();
};
const menuItem = (label: string) => [...document.querySelectorAll<HTMLElement>("[role^=menuitem]")].find((m) => m.textContent?.trim().startsWith(label));
const button = (label: string, scope: ParentNode = document) =>
  [...scope.querySelectorAll<HTMLElement>("button")].find((b) => b.textContent?.trim() === label);
const selectMode = () => press(q("[data-testid=todos-bulk-toggle]"));

const render = async () => {
  await act(async () => root.render(<><TodosView view="list" /><Toasts /></>));
  await flush();
};

beforeEach(async () => {
  api.mockReset();
  api.mockImplementation(fakeHub);
  failing = new Map();
  hub = [
    todo("t1", "Expense report"),
    todo("t2", "Renew the domain", { due_date: null, due_at: timed }),
    todo("t3", "Weekly notes"),
    todo("t4", "Call the plumber", { due_date: null }),
  ];
  Object.assign(getState() as unknown as Record<string, unknown>, { todos: [...hub], todosLoaded: true, machines: [], sessions: {} });
  history.replaceState(null, "", "/todos");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await render();
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  clearOnlyTodos();
});

describe("selecting several to-dos", () => {
  it("Select turns check boxes on; a row's click picks it instead of opening it; Done and Esc leave", async () => {
    expect(bar()).toBeNull();
    expect(rowButton("t1")?.getAttribute("role")).toBeNull();
    await selectMode();
    expect(bar()).toBeTruthy();
    expect(q("[data-testid=todos-bulk-toggle]")?.getAttribute("aria-pressed")).toBe("true");
    expect(rowButton("t1")?.getAttribute("role")).toBe("checkbox");
    expect(document.querySelectorAll("[data-testid=todo-bulk-check]").length).toBe(4);
    const before = location.href;
    await press(rowButton("t3"));
    expect(picked()).toEqual(["t3"]);
    expect(location.href).toBe(before);
    expect(status()).toBe(t("todos.bulk_selected", { count: 1 }));
    await press(rowButton("t3"));
    expect(picked()).toEqual([]);

    await press(q("[data-testid=todos-bulk-exit]"));
    expect(bar()).toBeNull();
    expect(rowButton("t1")?.getAttribute("role")).toBeNull();

    await selectMode();
    await press(rowButton("t1"));
    await key("Escape");
    expect(bar()).toBeNull();
    // back in, nothing is still picked
    await selectMode();
    expect(picked()).toEqual([]);
  });

  it("picks by section, with Cmd/Ctrl+A and with a Shift+click range", async () => {
    await selectMode();
    const order = [...document.querySelectorAll<HTMLElement>("[data-testid=todos-list-column] [data-todo]")].map((r) => r.dataset.todo!);
    expect(order).toHaveLength(4);

    await press(rowButton(order[0]));
    await press(rowButton(order[2]), { shiftKey: true });
    expect(picked()).toEqual(order.slice(0, 3));

    // a section's header: all of its to-dos, then none of them
    await press(rowButton(order[0]));
    const toggle = q("[data-testid=todo-bulk-section]")!;
    expect(toggle.textContent).toBe(t("todos.bulk_section_all"));
    await press(toggle);
    expect(picked()).toEqual(order);
    expect(q("[data-testid=todo-bulk-section]")!.textContent).toBe(t("todos.bulk_section_none"));
    await press(q("[data-testid=todo-bulk-section]"));
    expect(picked()).toEqual([]);

    await key("a", { metaKey: true });
    expect(picked()).toEqual(order);
    await press(q("[data-testid=todo-bulk-section]"));
    await key("a", { ctrlKey: true });
    expect(picked()).toEqual(order);
    expect(status()).toBe(t("todos.bulk_selected", { count: 4 }));
  });

  // a right click (the owner, 2026-12-03): a row menu's Select starts selecting with the row picked; while selecting, a right
  // click on a row picks it and opens the bar's actions there, for all that is picked
  it("a right click's Select starts selecting with the row; a right click while selecting picks it and completes all", async () => {
    const rightClick = async (id: string) => {
      const row = q(`[data-testid=todos-list-column] [data-todo="${id}"]`);
      const target = row?.querySelector("[data-testid=todo-row-open]")?.parentElement ?? row;
      await act(async () => void target!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 })));
      await flush();
    };
    await rightClick("t2");
    await press(menuItem(t("todos.bulk_select")) ?? null);
    expect(bar()).toBeTruthy();
    expect(picked()).toEqual(["t2"]);
    await rightClick("t4");
    expect(picked()).toEqual(["t2", "t4"]);
    await press(menuItem(t("todos.bulk_complete")) ?? null);
    expect(writes("PATCH").sort()).toEqual([["/todos/t2", { done: true }], ["/todos/t4", { done: true }]]);
  });

  it("completes each picked to-do with its own PATCH, and one Undo on the bar (no toast over it) reopens them all", async () => {
    await selectMode();
    await press(rowButton("t1"));
    await press(rowButton("t3"));
    await press(q("[data-testid=todos-bulk-complete]"));
    expect(writes("PATCH").sort()).toEqual([["/todos/t1", { done: true }], ["/todos/t3", { done: true }]]);
    expect(picked()).toEqual([]);
    expect(getState().todos.filter((x) => x.done_at).map((x) => x.id).sort()).toEqual(["t1", "t3"]);

    // the bar says it, with Undo, where Cancel stays in reach
    expect(q("[data-testid=todos-bulk-status]")?.textContent).toContain(t("todos.bulk_completed", { count: 2 }));
    expect([...document.querySelectorAll("[data-toast], [role=alert]")].some((el) => el.textContent?.includes(t("todos.bulk_completed", { count: 2 })))).toBe(false);
    api.mockClear();
    await press(q("[data-testid=todos-bulk-undo]"));
    expect(writes("PATCH").sort()).toEqual([["/todos/t1", { done: false }], ["/todos/t3", { done: false }]]);
    expect(getState().todos.filter((x) => x.done_at)).toEqual([]);
  });

  it("changes each picked to-do's due date as the row menu writes it, and clears it", async () => {
    await selectMode();
    await press(rowButton("t1"));
    await press(rowButton("t2"));
    await press(q("[data-testid=todos-bulk-due]"));
    const { tomorrow } = dueChoices(Date.now());
    await press(menuItem(t("todos-menu.due_tomorrow"))!);
    const d = new Date(tomorrow);
    // a day stays a day; a moment keeps its time of day
    expect(writes("PATCH").sort()).toEqual([
      ["/todos/t1", { due_date: dayKey(tomorrow) }],
      ["/todos/t2", { due_at: new Date(d.getFullYear(), d.getMonth(), d.getDate(), 15, 30).toISOString() }],
    ]);
    expect(picked()).toEqual([]);

    api.mockClear();
    await press(rowButton("t1"));
    await press(rowButton("t4"));
    await press(q("[data-testid=todos-bulk-due]"));
    await press(menuItem(t("todos-menu.due_none"))!);
    // t4 has no due date: nothing to clear, nothing sent
    expect(writes("PATCH")).toEqual([["/todos/t1", { due_at: null }]]);
  });

  it("deletes the picked to-dos only after a confirmation that says how many", async () => {
    await selectMode();
    await press(rowButton("t1"));
    await press(rowButton("t4"));
    await press(q("[data-testid=todos-bulk-delete]"));
    const dialog = q("[role=dialog]")!;
    expect(dialog.textContent).toContain(t("todos.bulk_delete_title", { count: 2 }));
    await press(button(t("common.cancel"), dialog)!);
    expect(writes("DELETE")).toEqual([]);

    await press(q("[data-testid=todos-bulk-delete]"));
    await press(q("[data-testid=todos-bulk-delete-confirm]"));
    expect(writes("DELETE").map(([path]) => path).sort()).toEqual(["/todos/t1", "/todos/t4"]);
    expect(rowButton("t1")).toBeNull();
    expect(rowButton("t4")).toBeNull();
    expect(getState().todos.map((x) => x.id).sort()).toEqual(["t2", "t3"]);
    expect(status()).toBe(t("todos.bulk_selected", { count: 0 }));
  });

  it("keeps the five-second undo alongside a concern's reason without offering Retry", async () => {
    hub[2] = { ...hub[2], kind: "concern" };
    Object.assign(getState(), { todos: [...hub] });
    await render();
    await selectMode();
    await press(rowButton("t1"));
    await press(rowButton("t3"));
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      await press(q("[data-testid=todos-bulk-complete]"));
      expect(writes("PATCH")).toEqual([["/todos/t1", { done: true }]]);
      expect(status()).toContain(t("todos.bulk_completed", { count: 1 }));
      expect(status()).toContain(t("todos.bulk_failed", { count: 1 }));
      expect(q("[data-testid=todos-bulk-retry]")).toBeNull();
      await press(q("[data-testid=todos-bulk-reasons]"));
      expect(q("[role=dialog]")?.textContent).toContain(t("todos.bulk_concern"));
      await key("Escape");

      await act(async () => vi.advanceTimersByTimeAsync(4999));
      expect(q("[data-testid=todos-bulk-undo]")).toBeTruthy();
      await act(async () => vi.advanceTimersByTimeAsync(1));
      expect(q("[data-testid=todos-bulk-undo]")).toBeNull();
      expect(status()).toContain(t("todos.bulk_failed", { count: 1 }));
    } finally {
      vi.useRealTimers();
    }
  });

  it("retries only transient failures and can undo both successful completions", async () => {
    hub[1] = { ...hub[1], kind: "concern" };
    Object.assign(getState(), { todos: [...hub] });
    await render();
    failing.set("t3", "disk full");
    await selectMode();
    for (const id of ["t1", "t2", "t3"]) await press(rowButton(id));
    await press(q("[data-testid=todos-bulk-complete]"));
    expect(status()).toContain(t("todos.bulk_failed", { count: 2 }));
    expect(q("[data-testid=todos-bulk-undo]")).toBeTruthy();

    failing.clear();
    api.mockClear();
    await press(q("[data-testid=todos-bulk-retry]"));
    expect(writes("PATCH")).toEqual([["/todos/t3", { done: true }]]);
    expect(picked()).toEqual(["t2"]);
    expect(status()).toContain(t("todos.bulk_failed", { count: 1 }));
    expect(q("[data-testid=todos-bulk-retry]")).toBeNull();
    await press(q("[data-testid=todos-bulk-undo]"));
    expect(writes("PATCH").slice(1).sort()).toEqual([["/todos/t1", { done: false }], ["/todos/t3", { done: false }]]);
    expect(status()).toContain(t("todos.bulk_failed", { count: 1 }));
  });

  it("keeps a failed one picked and marked with why, and Retry sends only it again", async () => {
    failing.set("t3", "disk full");
    await selectMode();
    await press(rowButton("t1"));
    await press(rowButton("t3"));
    await press(rowButton("t4"));
    await press(q("[data-testid=todos-bulk-complete]"));
    expect(writes("PATCH").map(([path]) => path).sort()).toEqual(["/todos/t1", "/todos/t3", "/todos/t4"]);
    expect(picked()).toEqual(["t3"]);
    const mark = q(`[data-todo="t3"] [data-testid=todo-bulk-error]`);
    expect(mark?.textContent).toBe("disk full");
    expect(mark?.getAttribute("title")).toBe("disk full");
    expect(status()).toContain(t("todos.bulk_failed", { count: 1 }));

    failing.clear();
    api.mockClear();
    await press(q("[data-testid=todos-bulk-retry]"));
    expect(writes("PATCH")).toEqual([["/todos/t3", { done: true }]]);
    expect(picked()).toEqual([]);
    expect(q("[data-testid=todo-bulk-error]")).toBeNull();
    // The retried completion joins the original two while their Undo windows are still open.
    expect(status()).toContain(t("todos.bulk_completed", { count: 3 }));
    expect(q("[data-testid=todos-bulk-undo]")).not.toBeNull();
  });
});

describe("the list sent to a set of to-dos", () => {
  it("picks every one of them in one click", async () => {
    await act(async () => showOnlyTodos(["t1", "t3"]));
    await flush();
    await press(q("[data-testid=todos-only-select-all]"));
    expect(bar()).toBeTruthy();
    expect(picked().sort()).toEqual(["t1", "t3"]);
    expect(status()).toBe(t("todos.bulk_selected", { count: 2 }));
  });
});
