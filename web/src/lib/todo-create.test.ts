// #34278: the default create no longer guesses POST /todos while the Task contract is unknown. It waits for the
// startup capability window, then tries Core /tasks first; only a strict pre-handler route absence replays the same
// logical create once at /todos with the same X-Persona-Op-Id. A manager that explicitly withholds the contract is
// the one case that goes straight to the legacy ledger.
// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("./api", async (original) => {
  const actual = await original<typeof import("./api")>();
  return { ...actual, api: vi.fn(), apiBlob: vi.fn() };
});

import { api, ApiError } from "./api";
import { OP_HEADER } from "./ops";
import { getState, reset } from "./store";
import { resetRoster, setRoster } from "./managers";
import { createTodo } from "./todo-writes";

const apiMock = vi.mocked(api);

function route404(): ApiError {
  return new ApiError(404, "Not Found", { code: "not_found", error: "Not Found" });
}

function handler409(): ApiError {
  return new ApiError(409, "Write conflict", { code: "todo_write_conflict", error: "Write conflict" });
}

const coreReply = (id: string) => ({ task: { id, title: "New task", updated_at: "2026-12-29T00:00:00Z" } });
const legacyReply = (id: string) => ({ todo: { id, title: "New task", created_at: "2026-12-29T00:00:00Z", updated_at: "2026-12-29T00:00:00Z" } });

function calls(): Array<[string, (RequestInit & { json?: unknown }) | undefined]> {
  return apiMock.mock.calls.map(([path, init]) => [path, init] as [string, RequestInit & { json?: unknown }]);
}

beforeEach(() => {
  apiMock.mockReset();
  reset();
  resetRoster();
});

describe("createTodo transport selection (#34278)", () => {
  it("creates through /tasks when the contract is advertised", async () => {
    getState().features = ["tasks_contracts_v1"];
    apiMock.mockResolvedValueOnce(coreReply("t1"));

    const todo = await createTodo("New task");

    expect(todo.id).toBe("t1");
    expect(calls()).toHaveLength(1);
    expect(calls()[0]![0]).toBe("/tasks");
    expect(new Headers(calls()[0]![1]?.headers).get(OP_HEADER)).toMatch(/^[0-9a-f-]{36}$/);
  });

  it("tries /tasks first while capabilities are unknown and never writes the legacy route directly on success", async () => {
    // No features and no discovery promise: the wait resolves at once, and the Core-first attempt wins.
    apiMock.mockResolvedValueOnce(coreReply("t1"));

    await createTodo("New task");

    const paths = calls().map(([path]) => path);
    expect(paths).toEqual(["/tasks"]);
  });

  it("replays once at /todos with the same operation id when the Core route is provably absent", async () => {
    apiMock
      .mockRejectedValueOnce(route404())
      .mockResolvedValueOnce(legacyReply("t1"));

    const todo = await createTodo("New task");

    expect(todo.id).toBe("t1");
    expect(calls()).toHaveLength(2);
    expect(calls()[0]![0]).toBe("/tasks");
    expect(calls()[1]![0]).toBe("/todos");
    const firstOp = new Headers(calls()[0]![1]?.headers).get(OP_HEADER);
    const secondOp = new Headers(calls()[1]![1]?.headers).get(OP_HEADER);
    expect(firstOp).toBe(secondOp);
    expect(firstOp).toBeTruthy();
    expect(calls()[1]![1]?.json).toMatchObject({ title: "New task" });
  });

  it("does not replay after a handler refusal, so the create cannot run twice", async () => {
    apiMock.mockRejectedValueOnce(handler409());

    await expect(createTodo("New task")).rejects.toBeInstanceOf(ApiError);
    expect(calls()).toHaveLength(1);
    expect(calls()[0]![0]).toBe("/tasks");
  });

  it("does not replay after a timeout/transport error (ambiguous write outcome)", async () => {
    apiMock.mockRejectedValueOnce(new Error("network down"));

    await expect(createTodo("New task")).rejects.toThrow("network down");
    expect(calls()).toHaveLength(1);
  });

  it("goes straight to /todos when the target roster row explicitly withholds the contract", async () => {
    setRoster({ default: "old", managers: [{ id: "old", name: "Old", online: true, tasks_contracts_v1: false }] });
    apiMock.mockResolvedValueOnce(legacyReply("t1"));

    await createTodo("New task", undefined, undefined, { manager: "old" });

    expect(calls()).toHaveLength(1);
    expect(calls()[0]![0]).toBe("/todos");
  });

  it("goes straight to /todos when an online roster row omits the contract flag (old hub omitempty)", async () => {
    // Real legacy managers omit the bool entirely instead of sending false.
    setRoster({ default: "old", managers: [{ id: "old", name: "Old", online: true }] });
    apiMock.mockResolvedValueOnce(legacyReply("t1"));

    await createTodo("New task", undefined, undefined, { manager: "old" });

    expect(calls()).toHaveLength(1);
    expect(calls()[0]![0]).toBe("/todos");
  });

  it("still tries Core first for an offline/unknown roster row and falls back on route absence", async () => {
    setRoster({ default: "away", managers: [{ id: "away", name: "Away", online: false }] });
    apiMock
      .mockRejectedValueOnce(route404())
      .mockResolvedValueOnce(legacyReply("t1"));

    await createTodo("New task", undefined, undefined, { manager: "away" });

    // setRoster settles the default manager; store.ts's onDefaultManager subscription fires the existing background
    // GET /assistant refresh (store.ts), unrelated to createTodo. Assert only the create route sequence.
    expect(calls().map(([path]) => path).filter((path) => path !== "/assistant")).toEqual(["/tasks", "/todos"]);
  });

  it("keeps an explicit operation id across the Core attempt and the legacy replay", async () => {
    apiMock
      .mockRejectedValueOnce(route404())
      .mockResolvedValueOnce(legacyReply("t1"));

    await createTodo("New task", undefined, undefined, { operationId: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" });

    for (const [, init] of calls()) {
      expect(new Headers(init?.headers).get(OP_HEADER)).toBe("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee");
    }
  });
});
