// @vitest-environment jsdom
import { act } from "react";
import { describe, expect, it } from "vitest";
import { todoID } from "../../../lib/ids-wire";
import type { Todo, TodoBoardProjection } from "../../../lib/todos";
import { flush, host, HOUR, iso, menuRowByText, render, t, testBoard } from "../testdata/render-todos-v2";

// By due date (#19376): the hub's Overdue / Today / Later buckets drawn as they come, with no bucketing of the web's own.
const row = (id: string, title: string): Todo => ({ id, title, audience: "human", created_at: iso(5 * HOUR), updated_at: iso(HOUR) });
const todos = [row("a", "Pay the rent"), row("b", "Return the parcel"), row("c", "Call the plumber"), row("d", "Plan the trip"), row("e", "Read the book")];
// The hub's order inside a bucket is not the rows' order: a web that sorted would be caught.
const withDue = (): TodoBoardProjection => ({
  ...testBoard(todos),
  due: {
    groups: [
      { key: "overdue", total_count: 2, visible_count: 2, todo_ids: [todoID("b"), todoID("a")] },
      { key: "due_today", total_count: 0, visible_count: 0, todo_ids: [] },
      { key: "later", total_count: 3, visible_count: 3, todo_ids: [todoID("e"), todoID("c"), todoID("d")] },
    ],
    next_boundary: "2099-01-01T00:00:00Z",
    zone: "Europe/Berlin",
  },
});

const sections = () => [...host.querySelectorAll<HTMLElement>("[data-testid=todo-due-section]")];
const drawn = () => sections().map((sec) => ({
  key: sec.dataset.due,
  title: sec.querySelector("button span.font-semibold")?.textContent,
  count: sec.dataset.todos,
  ids: [...sec.querySelectorAll<HTMLElement>("[data-todo]")].map((el) => el.dataset.todo),
}));
const openGrouping = async () => {
  await act(async () => host.querySelector<HTMLElement>("[data-testid=todos-grouping-trigger]")!.click());
  await flush();
};

async function enter(field: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), "value")!.set!.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await flush();
}

describe("To-dos by due date (#19376)", () => {
  it("draws the hub's buckets in its order with its counts, Overdue in red, and no empty bucket", async () => {
    await render({ todos, todoBoard: withDue(), todosV2: true, grouping: "due" });
    expect(host.querySelector<HTMLElement>("[data-testid=todos-grouping-menu]")?.dataset.grouping).toBe("due");
    expect(drawn()).toEqual([
      { key: "overdue", title: t("todos.due_group_overdue"), count: "2", ids: ["b", "a"] },
      { key: "later", title: t("todos.due_group_later"), count: "3", ids: ["e", "c", "d"] },
    ]);
    expect(sections()[0].querySelector("button span.font-semibold")?.className).toContain("text-red");
    expect(sections()[1].querySelector("button span.font-semibold")?.className).not.toContain("text-red");
  });

  it("offers the choice in the grouping menu and switches to it", async () => {
    await render({ todos, todoBoard: withDue(), todosV2: true });
    expect(sections()).toHaveLength(0);
    await openGrouping();
    const choice = menuRowByText(t("todos.grouping_v2_due"));
    expect(choice).toBeTruthy();
    await act(async () => choice!.click());
    await flush();
    expect(drawn().map((sec) => sec.key)).toEqual(["overdue", "later"]);
    expect(localStorage.getItem("persona.todos.grouping")).toBe("due");
  });

  it("counts what a search leaves, in the hub's order", async () => {
    await render({ todos, todoBoard: withDue(), todosV2: true, grouping: "due" });
    await enter(host.querySelector<HTMLInputElement>(`input[placeholder="${t("todos.search_placeholder")}"]`)!, "the p");
    expect(drawn().map(({ key, count, ids }) => ({ key, count, ids }))).toEqual([
      { key: "overdue", count: "1", ids: ["b"] },
      { key: "later", count: "1", ids: ["c"] },
    ]);
  });

  it("falls back to status sections on a hub without due buckets and does not offer the choice", async () => {
    await render({ todos, todoBoard: testBoard(todos), todosV2: true, grouping: "due" });
    expect(sections()).toHaveLength(0);
    expect(host.querySelector<HTMLElement>("[data-testid=todos-grouping-menu]")?.dataset.grouping).toBe("status");
    expect(host.querySelector("[data-testid=todos-sections]")).toBeTruthy();
    await openGrouping();
    expect(menuRowByText(t("todos.grouping_v2_due"))).toBeNull();
    // the saved choice stays for a hub that sends the buckets
    expect(localStorage.getItem("persona.todos.grouping")).toBe("due");
  });
});
