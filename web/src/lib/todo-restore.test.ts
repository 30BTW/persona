// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getState } from "./store";
import { resetRestoredCache, restoreTodo, tellHubOfKeptRestores } from "./todo-restore";
import type { Todo } from "./todos";

const at = "2026-12-08T09:00:00Z";
const todo = (id: string, patch: Partial<Todo> = {}): Todo => ({ id, title: id, origin: "main", created_at: at, updated_at: at, ...patch });

describe("a restore from Shelved (#25810 D4)", () => {
  let puts: string[];
  beforeEach(() => {
    localStorage.clear();
    resetRestoredCache();
    puts = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      if (init?.method === "PUT") puts.push(String(url));
      return new Response(JSON.stringify({ todo: {} }), { headers: { "Content-Type": "application/json" } });
    }));
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    getState().features = [];
    getState().todos = [];
  });

  it("is told to a hub that keeps restores, once, and kept here either way", async () => {
    getState().features = ["todo_view"];
    getState().todos = [todo("old")];
    restoreTodo("old");
    restoreTodo("old", Date.now() - 1); // an older moment: no second call for the same to-do is needed
    await vi.waitFor(() => expect(puts).toHaveLength(2));
    expect(puts.every((url) => url.endsWith("/todos/old/restored"))).toBe(true);
    expect(JSON.parse(localStorage.getItem("persona.todos.restored")!)).toHaveProperty("old");
  });

  it("stays this browser's on a hub without restores", async () => {
    getState().features = ["todos"];
    restoreTodo("old");
    await Promise.resolve();
    expect(puts).toEqual([]);
    expect(JSON.parse(localStorage.getItem("persona.todos.restored")!)).toHaveProperty("old");
  });

  it("tells the hub of the restores kept before, unless it has a later one or the to-do closed", async () => {
    const now = Date.now();
    localStorage.setItem("persona.todos.restored", JSON.stringify({ kept: now - 1000, known: now - 1000, closed: now - 1000 }));
    resetRestoredCache();
    getState().features = ["todo_view"];
    getState().todos = [todo("kept"), todo("known", { restored_at: new Date(now).toISOString() }), todo("closed", { done_at: at })];
    tellHubOfKeptRestores();
    tellHubOfKeptRestores();
    await vi.waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0]).toMatch(/\/todos\/kept\/restored$/);
  });
});
