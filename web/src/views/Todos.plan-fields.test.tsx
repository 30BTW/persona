// @vitest-environment jsdom
// Audit item 2: the to-do page's due date and reminder are saved once they are entered, not on every typed digit. A day
// typed segment by segment is a valid date after its first digit; saving it then stored a day the user was still typing
// ("1" of "15" saved the 1st) and disabled the field while it saved, which took the focus away before the "5". Typed
// changes wait for Enter or for the field to be left; a pick from the browser's picker (a change with no key before it)
// still saves at once. Leaving the field while that save is on its way sends it no second time. The fields are the
// to-do page's info rows (D-6): a value reads as text ("None" without one) and a click on it opens the same fields in
// place, the row going back to text once the focus leaves it or on Enter. The hub is faked; the data made up.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Todo } from "../lib/todos";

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
vi.mock("../lib/api", async (orig) => ({
  ...(await orig<typeof import("../lib/api")>()),
  api: (path: string, init?: unknown) => api(path, init),
}));

const { t } = await import("../i18n");
const { getState, refreshTodos, reset } = await import("../lib/store");
const { todoDueText } = await import("../lib/todos");
const { localParts, safeISO, TodosView, validDay } = await import("./Todos");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
// The page reads its due day against today: a fixed today keeps the fixture's due day and the typed dates ahead of it.
const NOW = Date.parse("2026-12-01T12:00:00.000Z");
const iso = (agoMs: number) => new Date(NOW - agoMs).toISOString();
const todo ={ id: "plan", title: "Renew the passport", created_at: iso(7_200_000), updated_at: iso(3_600_000), due_date: "2026-12-05", agents: [] } as unknown as Todo;
const seed = (patch: Record<string, unknown>) => Object.assign(getState() as unknown as Record<string, unknown>, patch);
const before = { ...getState() };
let current: Todo;

beforeEach(async () => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(NOW);
  reset();
  api.mockReset();
  // the hub keeps what it is sent
  current = todo;
  api.mockImplementation(async (path, init) => {
    if ((init as { method?: string })?.method === "PATCH") current = { ...current, ...(init as { json?: Partial<Todo> }).json };
    return path === "/todos" ? { todos: [current] } : { todo: current };
  });
  seed({ todos: [todo], todosLoaded: true, sessions: {}, interactions: [], answered: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root.render(<TodosView selectedId="plan" />));
  await flush();
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  seed(before);
  vi.useRealTimers();
});

const field = (id: string) => host.querySelector<HTMLInputElement>(`[data-testid=${id}]`)!;
// a row's value as it reads at rest, and a click on it: the row's fields, the first one focused
const value = (row: "due" | "remind") => host.querySelector<HTMLButtonElement>(`[data-testid=todo-plan-${row}-value]`);
const edit = async (row: "due" | "remind") => {
  await act(async () => value(row)!.click());
  return field(row === "due" ? "todo-plan-due" : "todo-plan-remind");
};
const patches = () => api.mock.calls.filter(([, init]) => (init as { method?: string })?.method === "PATCH").map(([, init]) => (init as { json?: unknown }).json);
// what the browser does for a typed digit: the key, then the field's new value
const type = async (el: HTMLInputElement, key: string, value: string) => {
  await act(async () => {
    el.focus();
    el.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }));
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

describe("the to-do page's date fields", () => {
  it("keep typed digits unsaved and the field usable until it is left, then save what was typed once", async () => {
    const due = await edit("due");
    await type(due, "1", "2026-12-01");
    expect(patches()).toEqual([]);
    expect(due.disabled).toBe(false);
    expect(document.activeElement).toBe(due);
    await type(due, "5", "2026-12-15");
    expect(patches()).toEqual([]);
    expect(due.value).toBe("2026-12-15");
    await act(async () => due.blur());
    await flush();
    expect(patches()).toEqual([{ due_date: "2026-12-15" }]);
    // left, the row reads as text again, with the day just saved
    expect(field("todo-plan-due")).toBeNull();
    expect(value("due")?.textContent).toBe(todoDueText({ ...todo, due_date: "2026-12-15" }));
  });

  it("save a typed reminder on Enter, which ends the editing", async () => {
    const remind = await edit("remind");
    await type(remind, "2", "2026-12-05T02:30");
    await type(remind, "1", "2026-12-05T21:30");
    expect(patches()).toEqual([]);
    await act(async () => remind.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await flush();
    expect(patches()).toEqual([{ remind_at: new Date("2026-12-05T21:30").toISOString() }]);
    expect(field("todo-plan-remind")).toBeNull();
    expect(value("remind")?.textContent).not.toBe(t("todos.detail_info_none"));
    expect(document.activeElement).toBe(value("remind"));
  });

  it("save once when the field is left before the save from Enter is through", async () => {
    // the hub answers the PATCH only when the test says so
    let answer = () => {};
    api.mockImplementation(async (path, init) => {
      if ((init as { method?: string })?.method === "PATCH") await new Promise<void>((r) => (answer = r));
      return path === "/todos" ? { todos: [todo] } : { todo };
    });
    // Enter saves and leaves the field (the row goes back to text) while the save is still out
    const due = await edit("due");
    await type(due, "2", "2026-12-12");
    await act(async () => due.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    expect(patches()).toEqual([{ due_date: "2026-12-12" }]);
    expect(field("todo-plan-due")).toBeNull();
    expect(value("due")?.textContent).toBe(todoDueText({ ...todo, due_date: "2026-12-12" }));
    // opened again before the answer, the field shows the day on its way; leaving it sends nothing more
    const again = await edit("due");
    expect(again.value).toBe("2026-12-12");
    await act(async () => again.blur());
    await act(async () => answer());
    await flush();
    expect(patches()).toEqual([{ due_date: "2026-12-12" }]);
  });

  it("keeps later priority edits visible across queued writes and a failed background read", async () => {
    let commitFirst!: () => void;
    const held = new Promise<void>((resolve) => { commitFirst = resolve; });
    api.mockImplementation(async (path, init) => {
      if (path === "/todos") throw new Error("List unavailable");
      const patch = (init as { json?: { priority?: string } })?.json;
      if (patch?.priority === "high") await held;
      if (patch) current = { ...current, ...patch };
      return { todo: current };
    });
    const priority = host.querySelector<HTMLSelectElement>("[data-testid=todo-plan-priority]")!;
    const choose = (value: string) => act(async () => {
      priority.value = value;
      priority.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await choose("high");
    expect(priority.value).toBe("high");
    await choose("low");
    expect(priority.value).toBe("low");
    expect(patches()).toEqual([{ priority: "high" }]);
    await act(async () => commitFirst());
    await flush();
    expect(patches()).toEqual([{ priority: "high" }, { priority: "low" }]);
    expect(priority.value).toBe("low");
    expect(getState().todos[0].priority).toBe("low");
    expect(getState().todosError).toContain("List unavailable");
    expect(host.querySelector("[data-testid=todo-plan]")?.getAttribute("aria-busy")).toBe("false");
  });

  it("read as text at rest: None for an empty reminder, the choices' names, a past day red with how long ago it was", async () => {
    expect(host.querySelector("input[type=date], input[type=time], input[type=datetime-local]")).toBeNull();
    expect(value("due")?.textContent).toBe(todoDueText(todo));
    expect(value("remind")?.textContent).toBe(t("todos.detail_info_none"));
    expect(value("remind")?.className).toContain("text-ink-3");
    expect(host.querySelector<HTMLSelectElement>("[data-testid=todo-plan-priority]")?.selectedOptions[0]?.textContent).toBe(t("todos.priority_normal"));
    expect(host.querySelector<HTMLSelectElement>("[data-testid=todo-plan-project]")?.selectedOptions[0]?.textContent).toBe(t("todos.project_none"));

    const day = localParts(Date.now() - 3 * 86_400_000).day;
    current = { ...todo, due_date: day };
    await act(refreshTodos);
    await flush();
    expect(value("due")?.textContent).toBe(`${todoDueText({ ...todo, due_date: day })} · ${t("todos.detail_overdue_days", { count: 3 })}`);
    expect(value("due")?.className).toContain("text-red");
  });

  it("edit an empty reminder in place: its field opens focused, a pick saves it, and the row reads it once left", async () => {
    const remind = await edit("remind");
    expect(remind.type).toBe("datetime-local");
    expect(document.activeElement).toBe(remind);
    await act(async () => {
      remind.dispatchEvent(new Event("pointerdown", { bubbles: true }));
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(remind, "2026-12-06T09:00");
      remind.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expect(patches()).toEqual([{ remind_at: new Date("2026-12-06T09:00").toISOString() }]);
    await act(async () => remind.blur());
    expect(field("todo-plan-remind")).toBeNull();
    expect(value("remind")?.textContent).not.toBe(t("todos.detail_info_none"));
    expect(patches()).toHaveLength(1);
  });

  it("save a day picked without typing at once", async () => {
    const due = await edit("due");
    await act(async () => {
      due.dispatchEvent(new Event("pointerdown", { bubbles: true }));
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(due, "2026-12-24");
      due.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expect(patches()).toEqual([{ due_date: "2026-12-24" }]);
  });

  it("leave the saved day alone when what was typed is the same", async () => {
    const due = await edit("due");
    await type(due, "5", "2026-12-05");
    await act(async () => due.blur());
    await flush();
    expect(patches()).toEqual([]);
  });

  it("ignores out-of-range and rollover dates on pure-date due, timed due, and reminder fields without crashing or sticking drafts", async () => {
    // Pure validators reject out-of-range years, 2-digit year expansion, and V8 silent calendar rollover dates.
    expect(validDay("2026-12-05")).toBe(true);
    expect(validDay("275761-01-01")).toBe(false);
    expect(validDay("2026-02-30")).toBe(false);
    expect(validDay("0050-01-01")).toBe(false);
    expect(safeISO("2026-12-05T21:30")).toBe(new Date("2026-12-05T21:30").toISOString());
    expect(safeISO("275761-01-01T00:00")).toBeUndefined();
    expect(safeISO("2026-02-30T10:00")).toBeUndefined();
    expect(safeISO("2026-12-05T25:00")).toBeUndefined();
    expect(localParts(Date.parse("+010000-01-02T00:00:00.000Z"))).toEqual({ day: "", time: "" });
    expect(localParts(NaN)).toEqual({ day: "", time: "" });

    // 1. Pure-date todo (no due_at / no due.time): 6-digit year typed in browser-like date field must not fire PATCH.
    const pureDue = await edit("due");
    await type(pureDue, "1", "275761-01-01");
    await act(async () => pureDue.blur());
    await flush();
    expect(patches()).toEqual([]);
    expect(value("due")?.textContent).toBe(todoDueText(todo));

    // 2. Reminder rejects out-of-range year and V8 silent rollover date without firing PATCH.
    let remind = await edit("remind");
    await type(remind, "1", "275761-01-01T00:00");
    await act(async () => remind.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await flush();
    expect(patches()).toEqual([]);
    expect(value("remind")?.textContent).toBe(t("todos.detail_info_none"));

    remind = await edit("remind");
    await type(remind, "0", "2026-02-30T10:00");
    await act(async () => remind.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await flush();
    expect(patches()).toEqual([]);
    expect(remind.value).toBe("");

    // 3. Timed due date rejects out-of-range year and out-of-range persisted remind_at renders cleanly as "" (never "T...").
    const timedTodo = { ...todo, due_at: "2026-12-05T09:30:00.000Z", remind_at: "+010000-01-02T00:00:00.000Z" } as unknown as Todo;
    current = timedTodo;
    await act(refreshTodos);
    await flush();
    expect(value("remind")?.textContent).toBe(t("todos.detail_info_none"));
    expect((await edit("remind")).value).toBe("");
    const due = await edit("due");
    await type(due, "1", "275761-01-01");
    await act(async () => due.blur());
    await flush();
    expect(patches()).toEqual([]);
  });
});
