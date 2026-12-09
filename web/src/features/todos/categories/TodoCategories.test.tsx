// @vitest-environment jsdom
import { act } from "react";
import { describe, expect, it, vi } from "vitest";
import en from "../../../i18n/locales/en/todo-categories.json";
import ja from "../../../i18n/locales/ja/todo-categories.json";
import zh from "../../../i18n/locales/zh-Hans/todo-categories.json";
import { ApiError } from "../../../lib/api";
import { api, flush, getState, host, remountRoot, render, root, sampleTodos, t, visibleTodoIds } from "../testdata/render-todos-v2";
import type { TodoCategorySettings, TodoCategorySettingsDraft } from "./todo-categories";

const catalog: TodoCategorySettings = { revision: 3, enabled: true, categories: [
  { id: "cat_follow_up", name: "Follow-up" },
  { id: "cat_review", name: "Code review", rules: [{ kind: "keyword", value: "review" }] },
] };
const empty: TodoCategorySettings = { revision: 0, enabled: false, categories: [] };
const sample = sampleTodos.map((todo) => ({ ...todo,
  category_id: ["personal_plain", "task_agent"].includes(todo.id) ? "cat_review" : undefined,
}));

function installRead(settings: TodoCategorySettings | undefined) {
  api.mockImplementation(async (path) => {
    if (path === "/todos/categories") return settings;
    if (path === "/todos") return { todos: getState().todos };
    return {};
  });
}

const toolbar = () => host.querySelector('[data-testid="todos-v2-toolbar"]')!;
const grouping = () => host.querySelector<HTMLButtonElement>('[data-testid="todos-grouping-trigger"]')!;
const byLabel = (label: string, from: ParentNode = document) =>
  [...from.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.getAttribute("aria-label") === label || button.textContent?.trim() === label);
const menuItem = (label: string) => [...document.querySelectorAll<HTMLElement>('[role^="menuitem"]')].find((item) => item.textContent?.trim() === label);
async function click(button: HTMLElement | undefined) {
  expect(button).toBeDefined();
  await act(async () => button!.click());
  await flush();
}

describe("Smart Categories in To-dos", () => {
  it("keeps the unopened toolbar and detail unchanged with empty settings, and hides the setup action for an older hub", async () => {
    installRead(undefined);
    await render({ todos: sample, todosV2: true, selectedId: "personal_plain" });
    const original = toolbar().innerHTML;
    await click(grouping());
    expect(menuItem(t("todo-categories.manage"))).toBeUndefined();
    await act(async () => root.unmount());
    remountRoot();

    installRead(empty);
    await render({ todos: sample, todosV2: true, selectedId: "personal_plain" });
    expect(toolbar().innerHTML).toBe(original);
    expect(host.querySelector('[data-testid="todo-category-editor"]')).toBeNull();
  });

  it("filters by category and retains the category groups in configured order", async () => {
    installRead(catalog);
    await render({ todos: sample, todosV2: true, selectedId: "personal_plain" });
    const expected = t("todo-categories.filter_label", { name: t("todo-categories.all") });
    await click(byLabel(expected, toolbar()));
    await click(menuItem("Code review"));
    expect(visibleTodoIds().sort()).toEqual(["personal_plain", "task_agent"]);

    await click(grouping());
    await click(menuItem(t("todo-categories.group")));
    const group = host.querySelector('[data-group="todos-category:cat_review"]');
    expect(group?.textContent).toContain("Code review");
    expect(group?.querySelector('[data-todo="personal_plain"]')).not.toBeNull();
    expect(host.querySelector('[data-group="todos-category:cat_follow_up"]')).toBeNull();
    expect(group?.querySelector('[data-todo="task_agent"]')).not.toBeNull();
  });

  it("sets up starter categories on demand and requires an explicit automation choice", async () => {
    let request: TodoCategorySettingsDraft | undefined;
    api.mockImplementation(async (path, init) => {
      if (path === "/todos/categories" && (init as { method?: string })?.method === "PUT") {
        request = (init as { json: TodoCategorySettingsDraft }).json;
        return { ...request, revision: 1, categories: request.categories.map((category, index) => ({ ...category, id: `cat_${index}` })) };
      }
      if (path === "/todos/categories") return empty;
      if (path === "/todos") return { todos: getState().todos };
      return {};
    });
    await render({ todosV2: true });
    expect(document.querySelector('[data-testid="todo-category-settings"]')).toBeNull();
    await import("./TodoCategoryDialog");
    await click(grouping());
    await click(menuItem(t("todo-categories.manage")));
    await vi.waitFor(() => expect(document.querySelector('[data-testid="todo-category-settings"]')).not.toBeNull());
    await click(byLabel(t("todo-categories.starters")));
    const auto = byLabel(t("todo-categories.automatic"))!;
    expect(auto.getAttribute("aria-checked")).toBe("false");
    expect(request).toBeUndefined();
    await click(auto);
    await click(byLabel(t("todo-categories.save")));
    expect(request).toMatchObject({ revision: 0, enabled: true, use_ai: false });
    expect(request?.categories).toHaveLength(3);
    expect(byLabel(t("todo-categories.filter_label", { name: t("todo-categories.all") }), toolbar())).toBeDefined();
  });

  it("corrects a to-do inline and saves the returned rule with one action", async () => {
    const rule = { kind: "keyword", value: "buy coffee beans" };
    api.mockImplementation(async (path) => {
      if (path === "/todos/categories") return catalog;
      if (path === "/todos/personal_plain/category") return { category_id: "cat_follow_up", category_source: "manual", rule };
      if (path === "/todos/personal_plain/category/rule") return { ...catalog, revision: 4 };
      if (path === "/todos") return { todos: getState().todos };
      return {};
    });
    await render({ todos: sample, todosV2: true, selectedId: "personal_plain" });
    await click(byLabel(t("todo-categories.edit_label", { name: "Code review" })));
    await click(menuItem("Follow-up"));
    expect(api).toHaveBeenCalledWith("/todos/personal_plain/category", expect.objectContaining({ method: "PUT", json: { category_id: "cat_follow_up" } }));
    expect(getState().todos.find(({ id }) => id === "personal_plain")).toMatchObject({ category_id: "cat_follow_up", category_source: "manual" });
    const editor = host.querySelector('[data-testid="todo-category-editor"]')!;
    expect(editor.textContent).toContain(t("todo-categories.suggest_keyword", { value: rule.value }));
    await click(byLabel(t("todo-categories.save_rule"), editor));
    expect(api).toHaveBeenCalledWith("/todos/personal_plain/category/rule", expect.objectContaining({ method: "PUT", json: { category_id: "cat_follow_up", rule } }));
    expect(editor.textContent).toContain(t("todo-categories.rule_saved"));
  });

  it("restores the current category and offers retry after a failed inline change", async () => {
    api.mockImplementation(async (path) => {
      if (path === "/todos/categories") return catalog;
      if (path === "/todos/personal_plain/category") throw new Error("Save failed");
      return {};
    });
    await render({ todos: sample, todosV2: true, selectedId: "personal_plain" });
    const edit = t("todo-categories.edit_label", { name: "Code review" });
    await click(byLabel(edit));
    await click(menuItem("Follow-up"));
    expect(byLabel(edit)?.disabled).toBe(false);
    expect(host.querySelector('[data-testid="todo-category-editor"] [role="alert"]')?.textContent).toBe("Save failed");
    expect(getState().todos.find(({ id }) => id === "personal_plain")?.category_id).toBe("cat_review");
  });

  it("treats a missing category API as an older manager or a restricted role", async () => {
    api.mockImplementation(async (path) => {
      if (path === "/todos/categories") throw new ApiError(404, "Not found", {});
      return {};
    });
    await render({ todosV2: true });
    await click(grouping());
    expect(menuItem(t("todo-categories.manage"))).toBeUndefined();
    expect(byLabel(t("todo-categories.filter_label", { name: t("todo-categories.all") }))).toBeUndefined();
  });

  it("ships every category label and interpolation in English, Simplified Chinese and Japanese", () => {
    const tokens = (value: string) => [...value.matchAll(/\{\w+\}/g)].map((m) => m[0]).sort();
    for (const locale of [zh, ja]) {
      expect(Object.keys(locale).sort()).toEqual(Object.keys(en).sort());
      for (const key of Object.keys(en) as (keyof typeof en)[]) {
        expect(locale[key].trim()).not.toBe("");
        expect(tokens(locale[key])).toEqual(tokens(en[key]));
      }
    }
  });
});
