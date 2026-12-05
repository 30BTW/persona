// @vitest-environment node
import { describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => {
  class ApiError extends Error {
    constructor(public status: number, public code = "") { super(code); }
  }
  return { api: vi.fn(), ownerHeaders: vi.fn((manager?: string) => ({ manager })), ApiError };
});
vi.mock("../../../lib/api", () => ({ api: mocks.api, enc: encodeURIComponent, ApiError: mocks.ApiError }));
vi.mock("../../../lib/manager-choice", () => ({ ownerHeaders: mocks.ownerHeaders }));

import { fetchTodoJourney } from "./journey-client";
import { journeyFixture } from "./journey-fixtures";

describe("journey client", () => {
  it("loads the typed route on demand with manager scope and normalizes events", async () => {
    mocks.api.mockResolvedValue({ ...journeyFixture(), todo_id: "t", events: [
      { id: "ok", at: "2026-12-05T08:00:00Z", category: "run", code: "run_started", params: { machine_id: "m" } },
      { id: 42 },
    ] });
    const controller = new AbortController();
    const got = await fetchTodoJourney("t/1", controller.signal, "manager");
    expect(mocks.ownerHeaders).toHaveBeenCalledWith("manager");
    expect(mocks.api).toHaveBeenCalledWith("/todos/t%2F1/journey", { headers: { manager: "manager" }, signal: controller.signal });
    expect(got?.events).toHaveLength(1);
    expect(got?.events[0].params.machine_id).toBe("m");
    expect(got?.count).toBe(1);
  });

  it("maps missing or unsupported routes to null and propagates other failures", async () => {
    mocks.api.mockRejectedValueOnce(new mocks.ApiError(404, "todo_not_found"));
    expect(await fetchTodoJourney("missing")).toBeNull();
    mocks.api.mockRejectedValueOnce(new Error("offline"));
    await expect(fetchTodoJourney("t")).rejects.toThrow("offline");
  });
});
