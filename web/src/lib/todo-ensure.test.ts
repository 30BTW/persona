// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ensureTodo, getState, reset } from "./store";

describe("ensureTodo", () => {
  let listReads = 0;
  let rowReads: string[] = [];
  // a to-do closed long after it was made: past the list's closed window, still on the hub
  const closedLong = { id: "todo_closed_long", title: "Closed long after it was made", done_at: "2026-12-15T10:00:00Z", done_by: "review", created_at: "2026-11-01T10:00:00Z", agents: [] };
  const notFound = () => new Response(JSON.stringify({ error: "not found", code: "todo_not_found" }), { status: 404, headers: { "Content-Type": "application/json" } });
  let rowAnswer: (id: string) => Response = notFound;

  const settle = async () => {
    await vi.dynamicImportSettled(); // the row read loads with the first row the list leaves out
    await new Promise((resolve) => setTimeout(resolve, 0));
  };

  beforeEach(() => {
    reset();
    listReads = 0;
    rowReads = [];
    rowAnswer = notFound;
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example").pathname;
      if (path === "/api/v1/todos") {
        listReads++;
        return new Response(JSON.stringify({ todos: [], todo_write_seq: 5 }), {
          status: 200,
          headers: { "Content-Type": "application/json", "X-Persona-Todo-Write-Seq": "5" },
        });
      }
      if (path.startsWith("/api/v1/todos/")) {
        const id = decodeURIComponent(path.slice("/api/v1/todos/".length));
        rowReads.push(id);
        return rowAnswer(id);
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } });
    }));
  });

  afterEach(async () => {
    await settle(); // a row read a test started finishes inside it
    reset();
    vi.unstubAllGlobals();
  });

  it("coalesces concurrent unknown ids into one forced full read and records the confirmation", async () => {
    await Promise.all([ensureTodo("todo_missing_a", 5), ensureTodo("todo_missing_b", 5)]);
    expect(listReads).toBe(1);
    expect(getState().todoWriteSeq).toBe(5);
    expect(getState().todoRefetchDone.todo_missing_a).toBeTypeOf("number");
    expect(getState().todoRefetchDone.todo_missing_b).toBeTypeOf("number");
    expect(getState().todoRefreshing).toBe(false);
  });

  it("asks each row the caught-up list left out once; only a 404 records it gone", async () => {
    await ensureTodo("todo_missing_a", 5);
    await settle();
    expect(rowReads).toEqual(["todo_missing_a"]);
    expect(getState().todoGone.todo_missing_a).toBe(true);
    // gone is settled: a later ensure reads the list again but not the row
    await ensureTodo("todo_missing_a", 5);
    await settle();
    expect(rowReads).toEqual(["todo_missing_a"]);
  });

  it("brings in a closed row the list's closed window left out, and keeps it across the next list read", async () => {
    rowAnswer = () => new Response(JSON.stringify({ todo: closedLong }), { status: 200, headers: { "Content-Type": "application/json" } });
    await ensureTodo(closedLong.id, 5);
    await settle();
    expect(getState().todoGone[closedLong.id]).toBeUndefined();
    expect(getState().todos.find((x) => x.id === closedLong.id)?.title).toBe(closedLong.title);
    expect(getState().olderClosedTodos.map((x) => x.id)).toContain(closedLong.id);
    await ensureTodo("todo_missing_b", 5); // another full list read, which again has no closed rows
    await settle();
    expect(getState().todos.some((x) => x.id === closedLong.id)).toBe(true);
  });

  it("a failed row read says nothing and is asked again by the next ensure", async () => {
    rowAnswer = () => new Response(JSON.stringify({ error: "unavailable" }), { status: 503, headers: { "Content-Type": "application/json" } });
    await ensureTodo("todo_missing_a", 5);
    await settle();
    expect(getState().todoGone.todo_missing_a).toBeUndefined();
    await ensureTodo("todo_missing_a", 5);
    await settle();
    expect(rowReads).toEqual(["todo_missing_a", "todo_missing_a"]);
  });
});
