import { afterEach, describe, expect, it, vi } from "vitest";
import { parse, routePath } from "./router";
import { todosSplitTarget } from "./todos-split";

afterEach(() => vi.unstubAllGlobals());

describe("Tasks GA legacy links", () => {
  it.each([
    {
      path: "/todos",
      query: "?conversation=conversation-one&manager=m-0a0a0a&id=same",
      expected: { name: "todos", view: "list", conversation: "conversation-one", manager: "m-0a0a0a", id: "same" },
    },
    {
      path: "/todos",
      query: "?direction=release%20notes&manager=m-0b0b0b",
      expected: { name: "todos", direction: "release notes", manager: "m-0b0b0b" },
    },
    {
      path: "/todos",
      query: "?view=calendar&mode=week&date=2026-09-01",
      expected: { name: "todos", view: "calendar", mode: "week", date: "2026-09-01" },
    },
    {
      path: "/todos/same",
      query: "?manager=m-0b0b0b",
      expected: { name: "todos", manager: "m-0b0b0b", id: "same" },
    },
  ])("preserves the link scope for $path$query through a round trip", ({ path, query, expected }) => {
    const route = parse(path, query);
    expect(route).toEqual(expected);
    const url = new URL(routePath(route), "https://example.test");
    expect(parse(url.pathname, url.search)).toEqual(expected);
  });

  it("classifies the same ID independently on each target Manager", async () => {
    const fetchItem = vi.fn<typeof fetch>(async (_url, init) => Response.json({
      item: { id: "same", schedule_only: new Headers(init?.headers).get("X-Persona-Manager") === "m-0b0b0b" },
    }));
    vi.stubGlobal("fetch", fetchItem);

    const [personal, task] = await Promise.all([
      todosSplitTarget(todosAddress("/todos", "?id=same&manager=m-0a0a0a"), true),
      todosSplitTarget(todosAddress("/todos/same", "?manager=m-0b0b0b"), true),
    ]);
    expect(routePath(personal)).toBe("/personal-todos/items/same?manager=m-0a0a0a");
    expect(routePath(task)).toBe("/tasks/same?manager=m-0b0b0b");
    expect(fetchItem.mock.calls.map(([url, init]) => [url, new Headers(init?.headers).get("X-Persona-Manager")])).toEqual([
      ["/api/v1/modules/personal-todos/items/same", "m-0a0a0a"],
      ["/api/v1/modules/personal-todos/items/same", "m-0b0b0b"],
    ]);
  });

  it("gives regular items one home in Tasks with Personal To-dos off and keeps the explicit calendar address", async () => {
    const fetchItem = vi.fn<typeof fetch>();
    vi.stubGlobal("fetch", fetchItem);

    const item = await todosSplitTarget(todosAddress("/todos", "?id=same&manager=m-0a0a0a"), false);
    const list = await todosSplitTarget(todosAddress("/todos"), false);
    const calendar = await todosSplitTarget(todosAddress("/todos", "?view=calendar"), false);
    expect(routePath(item)).toBe("/tasks/same?manager=m-0a0a0a");
    expect(routePath(list)).toBe("/tasks");
    expect(routePath(calendar)).toBe("/personal-todos/calendar");
    expect(fetchItem).not.toHaveBeenCalled();
  });
});

function todosAddress(path: string, query?: string) {
  const route = parse(path, query);
  if (route.name !== "todos") throw new Error(`Expected a To-dos address for ${path}`);
  return route;
}
