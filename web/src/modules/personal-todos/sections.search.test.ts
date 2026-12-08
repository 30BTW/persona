// D2 (#24893): what a Personal To-dos search matches.
import { describe, expect, it } from "vitest";
import type { PersonalTodo } from "./api";
import { buildDueGroups, matchesPersonalSearch } from "./sections";

const item = (over: Partial<PersonalTodo>): PersonalTodo => ({ id: "todo_x", title: "", created_at: "", updated_at: "", ...over });

describe("matchesPersonalSearch", () => {
  it("matches the title, notes, section and checklist steps, case ignored and the query trimmed", () => {
    expect(matchesPersonalSearch(item({ title: "Buy Oat Milk" }), "oat")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "x", notes: "Two cartons" }), "CARTON")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "x", section: "Health" }), " health ")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "x", checklist: [{ id: "s", title: "Passport", done: true }] }), "pass")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "Buy oat milk", notes: "Two cartons" }), "ryokan")).toBe(false);
  });

  it("matches everything for an empty query", () => {
    expect(matchesPersonalSearch(item({ title: "anything" }), "")).toBe(true);
    expect(matchesPersonalSearch(item({ title: "anything" }), "   ")).toBe(true);
  });
});

// #25804: the module's due buckets joined to the items shown, nothing bucketed here.
describe("buildDueGroups", () => {
  const due = {
    groups: [
      { key: "overdue" as const, total_count: 2, visible_count: 2, todo_ids: ["b", "gone"] },
      { key: "due_today" as const, total_count: 0, visible_count: 0, todo_ids: [] },
      { key: "later" as const, total_count: 3, visible_count: 3, todo_ids: ["d", "a", "b"] },
    ],
  };
  const shown = ["a", "b", "c", "d"].map((id) => item({ id, title: id }));

  it("keeps the module's order and counts, drops empty and unknown buckets, and leaves unnamed items to the rest", () => {
    const withUnknown = { ...due, groups: [...due.groups, { key: "someday_new" as never, total_count: 1, visible_count: 1, todo_ids: ["c"] }] };
    const { groups, rest } = buildDueGroups(withUnknown, shown, false);
    expect(groups.map((g) => [g.key, g.items.map((x) => x.id), g.count])).toEqual([
      ["overdue", ["b"], 2],
      ["later", ["d", "a"], 3],
    ]);
    expect(rest.map((x) => x.id)).toEqual(["c"]);
  });

  it("counts the items shown while a search narrows the list", () => {
    const { groups } = buildDueGroups(due, [shown[1], shown[3]], true);
    expect(groups.map((g) => g.count)).toEqual([1, 1]);
  });
});
