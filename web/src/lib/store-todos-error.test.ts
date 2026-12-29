import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, errorText, HubTimeoutError, READ_TIMEOUT_MS } from "./api";
import { getState, refresh, refreshTodos, reset } from "./store";
import {
  TASK_CLOSE_GUARD_HEADER, TASK_CONTRACTS_FEATURE, TASK_OWNER_ROWS_HEADER, TASK_WORKSPACE_MODULE_FEATURE,
} from "./todo-domain-wire";
const todo = { id: "todo-1", title: "Release checklist", created_at: "", updated_at: "", spaces: [] };
const failure = (status = 503) => Response.json({ error: "Temporarily unavailable" }, { status });
const failureText = (status = 503) => errorText(new ApiError(status, "Temporarily unavailable", {}));

function answerTodos(answer: () => Response | Promise<Response>) {
  vi.stubGlobal("fetch", vi.fn((url: string) => new URL(url, "http://hub").pathname.endsWith("/todos") ? answer() : Promise.resolve(Response.json({}))));
}

function deferredResponse() {
  let resolve!: (response: Response) => void;
  const promise = new Promise<Response>((done) => { resolve = done; });
  return { promise, resolve };
}

beforeEach(() => {
  reset();
  vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
});

afterEach(() => {
  reset();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe.each([
  ["refresh", refresh],
  ["refreshTodos", refreshTodos],
] as const)("%s to-do read failures", (_name, load) => {
  it.each([500, 503])("records the explained HTTP %i failure and finishes loading", async (status) => {
    answerTodos(() => failure(status));
    await expect(load()).resolves.toBeUndefined();
    expect(getState()).toMatchObject({
      todos: [], todosLoaded: true, todosSupported: true, spacesSupported: true, todosError: failureText(status),
    });
  });

  it("records the existing read-timeout explanation", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit) => new URL(url, "http://hub").pathname.endsWith("/todos")
      ? new Promise<Response>((_resolve, reject) => {
        init.signal!.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true });
      })
      : Promise.resolve(Response.json({}))));
    const pending = load();
    await vi.advanceTimersByTimeAsync(READ_TIMEOUT_MS);
    await pending;
    expect(getState()).toMatchObject({ todos: [], todosLoaded: true, todosError: errorText(new HubTimeoutError()) });
  });

  it.each([{ todos: [] }, { todos: [todo] }])("clears the error when the next read succeeds with $todos", async ({ todos }) => {
    answerTodos(() => failure());
    await load();
    expect(getState().todosError).toBe(failureText());

    answerTodos(() => Response.json({ todos }));
    await load();
    expect(getState()).toMatchObject({ todos, todosLoaded: true, todosSupported: true, todosError: null });
  });

  it("preserves the last successful list when the next read fails", async () => {
    answerTodos(() => Response.json({ todos: [todo] }));
    await load();
    const previous = getState().todos;

    answerTodos(() => failure());
    await load();
    expect(getState().todos).toBe(previous);
    expect(getState().todosError).toBe(failureText());
  });

  it("keeps 404 compatibility handling and clears a previous read error", async () => {
    answerTodos(() => failure());
    await load();

    answerTodos(() => failure(404));
    await load();
    expect(getState()).toMatchObject({ todos: [], todosLoaded: true, todosSupported: false, spacesSupported: false, todosError: null });
  });

  it.each([404, 503])("ignores an older HTTP %i failure after a newer successful read", async (status) => {
    const old = deferredResponse();
    answerTodos(() => old.promise);
    const pending = load();

    answerTodos(() => Response.json({ todos: [] }));
    await refreshTodos();
    old.resolve(failure(status));
    await pending;
    expect(getState()).toMatchObject({ todos: [], todosLoaded: true, todosSupported: true, spacesSupported: true, todosError: null });
  });

  it("does not let an older success erase a newer read error", async () => {
    const old = deferredResponse();
    answerTodos(() => old.promise);
    const pending = load();

    answerTodos(() => failure());
    await refreshTodos();
    old.resolve(Response.json({ todos: [todo] }));
    await pending;
    expect(getState()).toMatchObject({ todos: [], todosLoaded: true, todosError: failureText() });
  });

  it.each([404, 503])("drops an HTTP %i failure belonging to the previous login", async (status) => {
    const old = deferredResponse();
    answerTodos(() => old.promise);
    const pending = load();
    reset();

    old.resolve(failure(status));
    await pending;
    expect(getState()).toMatchObject({ todos: [], todosLoaded: false, todosSupported: true, spacesSupported: true, todosError: null });
  });
});

it("clears an existing to-do read error on reset", async () => {
  answerTodos(() => failure());
  await refreshTodos();
  expect(getState().todosError).toBe(failureText());

  reset();
  expect(getState()).toMatchObject({ todos: [], todosLoaded: false, todosError: null });
});

it("shows the to-do failure without waiting for the initial sessions request", async () => {
  const sessions = deferredResponse();
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    if (url.endsWith("/sessions")) return sessions.promise;
    return Promise.resolve(new URL(url, "http://hub").pathname.endsWith("/todos") ? failure() : Response.json({}));
  }));
  const pending = refresh();
  try {
    await vi.waitFor(() => expect(getState().todosError).toBe(failureText()));
    expect(getState().todosLoaded).toBe(true);
    expect(getState().loaded).toBe(false);
  } finally {
    sessions.resolve(Response.json({ sessions: [] }));
    await pending;
  }
});

describe("restart gap keeps the last to-do list and recovers with backoff", () => {
  const gap = () => Response.json({ code: "tasks_contracts_unavailable", error: "unavailable" }, { status: 409 });

  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    reset();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("keeps the previous rows, shows recovering, and replaces them after the delayed retry succeeds", async () => {
    answerTodos(() => Response.json({ todos: [todo] }));
    await refreshTodos();
    const previous = getState().todos;

    answerTodos(() => gap());
    await refreshTodos();
    expect(getState()).toMatchObject({ todos: previous, todosError: null });
    expect(getState().todosRecovering).toBe(true);

    answerTodos(() => Response.json({ todos: [{ ...todo, title: "updated after restart" }] }));
    await vi.advanceTimersByTimeAsync(30_000);
    expect(getState().todosRecovering).toBe(false);
    expect(getState().todosError).toBeNull();
    expect(getState().todos[0]?.title).toBe("updated after restart");
  });

  it("stops auto-retrying after the cap and shows the error while keeping the rows", async () => {
    answerTodos(() => Response.json({ todos: [todo] }));
    await refreshTodos();
    const previous = getState().todos;

    answerTodos(() => gap());
    await refreshTodos();
    expect(getState().todosRecovering).toBe(true);

    for (let i = 0; i < 10; i++) await vi.advanceTimersByTimeAsync(30_000);
    expect(getState().todos).toBe(previous);
    expect(getState().todosRecovering).toBe(false);
    expect(getState().todosError).toBeTruthy();
  });

  it("shows a manager that is offline at once, keeps the rows, and still recovers by itself", async () => {
    answerTodos(() => Response.json({ todos: [todo] }));
    await refreshTodos();
    const previous = getState().todos;
    answerTodos(() => Response.json({ code: "assistant_offline", error: "offline" }, { status: 503 }));
    await refreshTodos();
    expect(getState().todos).toBe(previous);
    expect(getState().todosError).toBeTruthy();
    answerTodos(() => Response.json({ todos: [{ ...todo, title: "back" }] }));
    await vi.advanceTimersByTimeAsync(5_000);
    expect(getState()).toMatchObject({ todosError: null, todosRecovering: false });
    expect(getState().todos[0]?.title).toBe("back");
  });

  it("never keeps the validators of a read a restart broke, and a 304 clears the recovery", async () => {
    const asked: string[] = [];
    let tag = "a-1", title = "Before restart", active = 200, closed = 200, board = 200;
    const refusal = (status: number) =>
      Response.json({ code: status === 503 ? "assistant_offline" : "tasks_contracts_unavailable" }, { status });
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const { pathname, searchParams } = new URL(url, "http://hub");
      const match = new Headers(init?.headers).get("If-None-Match");
      if (pathname === "/api/v1/modules/task-workspace/board") {
        return board === 200 ? Response.json({ counts: {}, status_groups: [], direction_groups: [], sidebar_tree: [] }) : refusal(board);
      }
      // A 409 on the task contract falls back to the legacy list, which the same restart refuses.
      if (pathname === "/api/v1/todos" && active !== 200) return refusal(active);
      if (pathname !== "/api/v1/tasks") return Response.json({});
      const headers = { [TASK_OWNER_ROWS_HEADER]: "1", [TASK_CLOSE_GUARD_HEADER]: "1" };
      if (searchParams.get("filter") === "closed") {
        return closed === 200
          ? Response.json({ tasks: [{ ...todo, id: "closed-1", manager: "assistant", phase: "done", done_at: "2026-12-27T01:00:00Z" }], counts: { open: 1, closed: 1 } }, { headers: { ...headers, ETag: "c-1" } })
          : refusal(closed);
      }
      asked.push(match ?? "none");
      if (active !== 200) return refusal(active);
      if (match === tag) return new Response(null, { status: 304, headers: { ETag: tag } });
      return Response.json(
        { tasks: [{ ...todo, title, manager: "assistant", phase: "todo" }], cards: [], counts: { open: 1, closed: 1 } },
        { headers: { ...headers, ETag: tag } },
      );
    }));
    getState().features = [TASK_CONTRACTS_FEATURE, TASK_WORKSPACE_MODULE_FEATURE];
    const open = () => getState().todos.find((row) => row.id === "todo-1")?.title;
    await refreshTodos();
    expect(open()).toBe("Before restart");

    // The list is refused, then answers 304: the held rows stay and the hint goes.
    for (const status of [409, 503]) {
      active = status;
      await refreshTodos();
      expect(open()).toBe("Before restart");
      expect(getState().todosRecovering).toBe(true);
      expect(getState().todosError === null).toBe(status === 409);
      active = 200;
      await vi.advanceTimersByTimeAsync(5_000);
      expect(asked.at(-1)).toBe("a-1");
      expect(getState()).toMatchObject({ todosRecovering: false, todosError: null });
      expect(open()).toBe("Before restart");
    }

    // The list moved on but the board is still refused: its new tag must not hide the new rows behind a 304.
    tag = "a-2";
    title = "After restart";
    board = 503;
    await refreshTodos();
    expect(open()).toBe("Before restart");
    expect(getState().todosRecovering).toBe(true);
    board = 200;
    await vi.advanceTimersByTimeAsync(5_000);
    expect(asked.at(-1)).toBe("a-1");
    expect(open()).toBe("After restart");
    expect(getState().todosRecovering).toBe(false);

    // A refused closed window is not remembered as an empty one.
    closed = 409;
    await refreshTodos();
    closed = 200;
    await refreshTodos();
    expect(getState().todos.map((row) => row.id)).toContain("closed-1");
  });

  it("cancels a pending retry on logout", async () => {
    answerTodos(() => gap());
    await refreshTodos();
    expect(getState().todosRecovering).toBe(true);
    reset();
    const calls = vi.mocked(fetch).mock.calls.length;
    await vi.advanceTimersByTimeAsync(30_000);
    expect(fetch).toHaveBeenCalledTimes(calls);
    expect(getState().todosRecovering).toBe(false);
  });

  it("keeps the first restart read pending until a confirmed empty response", async () => {
    answerTodos(() => gap());
    await refreshTodos();
    await vi.advanceTimersByTimeAsync(0);
    expect(getState()).toMatchObject({ todos: [], todosLoaded: false, todosError: null });
    expect(getState().todosRecovering).toBe(true);
    answerTodos(() => Response.json({ todos: [] }));
    await vi.advanceTimersByTimeAsync(5_000);
    expect(getState()).toMatchObject({ todos: [], todosLoaded: true, todosError: null });
    expect(getState().todosRecovering).toBe(false);
  });
});
