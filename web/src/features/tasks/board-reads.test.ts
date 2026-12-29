// Scoped board reads follow the target manager's module state (#34278): an advertised task-workspace module is read
// from its own route, an explicitly switched-off module never falls back to the legacy /todos ledger, and a roster
// without module flags (older hub) keeps the legacy envelope.
// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../lib/api", async (original) => {
  const actual = await original<typeof import("../../lib/api")>();
  return { ...actual, api: vi.fn() };
});

import { api } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { getState, reset } from "../../lib/store";
import { resetRoster, setRoster } from "../../lib/managers";
import { refreshScopedTodoBoard } from "./board-reads";
import type { TodoBoardProjection } from "../../lib/todo-board-wire";

const apiMock = vi.mocked(api);

function sourceBoard(): TodoBoardProjection {
  return {} as TodoBoardProjection;
}

function rosterWith(moduleFeatures: string[] | undefined) {
  setRoster({
    default: "work",
    managers: [{ id: "work", name: "Work", online: true, ...(moduleFeatures === undefined ? {} : { module_features: moduleFeatures }) }],
  });
}

beforeEach(() => {
  apiMock.mockReset();
  reset();
  resetRoster();
});

afterEach(() => {
  resetRoster();
});

describe("refreshScopedTodoBoard module selection", () => {
  it("reads the module board when the target manager serves task-workspace", async () => {
    rosterWith(["modules", "module.task-workspace"]);
    const source = sourceBoard();
    getState().todoBoard = source;
    apiMock.mockResolvedValueOnce({ sections: [] });

    await refreshScopedTodoBoard("work", source);

    expect(apiMock).toHaveBeenCalledTimes(1);
    const [path, init] = apiMock.mock.calls[0]!;
    expect(path).toBe("/modules/task-workspace/board");
    expect(new Headers(init?.headers).get(MANAGER_HEADER)).toBe("work");
  });

  it("keeps the previous projection and sends no request when the module is explicitly off", async () => {
    rosterWith(["modules"]);
    const source = sourceBoard();
    getState().todoBoard = source;

    await refreshScopedTodoBoard("work", source);

    expect(apiMock).not.toHaveBeenCalled();
    expect(getState().scopedTodoBoard).toBeUndefined();
  });

  it("reads the legacy ledger for an older roster without module flags", async () => {
    rosterWith(undefined);
    const source = sourceBoard();
    getState().todoBoard = source;
    apiMock.mockResolvedValueOnce({ board: { sections: [] }, count_revision: "rev-1" });

    await refreshScopedTodoBoard("work", source);

    expect(apiMock).toHaveBeenCalledTimes(1);
    const [path, init] = apiMock.mock.calls[0]!;
    expect(path).toBe("/todos");
    const query = init?.query as Record<string, string> | undefined;
    expect(query?.fields).toBe("list");
    expect(query?.closed_limit).toBeTruthy();
    expect(new Headers(init?.headers).get(MANAGER_HEADER)).toBe("work");
  });

  it("applies a module board to the scoped state", async () => {
    rosterWith(["modules", "module.task-workspace"]);
    const source = sourceBoard();
    getState().todoBoard = source;
    const board = { sections: [{ key: "needs_you", total_count: 1, visible_count: 1, entries: [] }] } as unknown as TodoBoardProjection;
    apiMock.mockResolvedValueOnce(board);

    await refreshScopedTodoBoard("work", source);

    expect(getState().scopedTodoBoard?.manager).toBe("work");
    expect(getState().scopedTodoBoard?.board).toBe(board);
  });

  it("does not apply a stale response after the source projection changed", async () => {
    rosterWith(["modules", "module.task-workspace"]);
    const source = sourceBoard();
    getState().todoBoard = source;
    let resolve!: (value: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { resolve = r; }));

    const pending = refreshScopedTodoBoard("work", source);
    getState().todoBoard = sourceBoard();
    resolve({ sections: [] });
    await pending;

    expect(getState().scopedTodoBoard).toBeUndefined();
  });
});
