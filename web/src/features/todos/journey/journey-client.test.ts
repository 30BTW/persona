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

  it("preserves the optional adaptive v14 view from real backend JSON", async () => {
    mocks.api.mockResolvedValue({
      ...journeyFixture(),
      adaptive_visual: {
        view: { model: { progress: 32 }, sections: [{ items: [{ type: "diagram", alt: "Verification", view_box: [0, 0, 120, 40], nodes: [{ kind: "rect", x: 4, y: 4, w: { $expr: ["get", "progress"] }, h: 12, fill_color: "blue" }] }] }] },
        summary: "Verified the implementation", stale: true, updated_at: "2026-12-05T09:00:00Z", sensitivity: "sensitive",
      },
    });
    const got = await fetchTodoJourney("t");
    expect(got?.adaptive_visual?.summary).toBe("Verified the implementation");
    expect(got?.adaptive_visual?.stale).toBe(true);
    expect(got?.adaptive_visual?.view.sections[0].items[0].type).toBe("diagram");
    expect(got?.adaptive_visual?.view.model?.progress).toBe(32);
  });

  it("drops malformed adaptive data without breaking the existing journey", async () => {
    mocks.api.mockResolvedValue({ ...journeyFixture(), adaptive_visual: { view: {}, summary: "", stale: false } });
    const got = await fetchTodoJourney("t");
    expect(got?.todo_id).toBe("todo-1");
    expect(got?.adaptive_visual).toBeUndefined();
  });

  it("normalizes real backend freshness JSON without internal payload or fingerprint fields", async () => {
    mocks.api.mockResolvedValue({
      ...journeyFixture(),
      freshness_signals: [
        { source_kind: "external_run", source_ref: "workflow/run-2", summary: "Verification finished", observed_at: "2026-12-05T10:03:00Z",
          material_changed_at: "2026-12-05T10:02:00Z", payload: { hidden: "raw-secret" }, fingerprint: "internal-fingerprint" },
        { source_kind: "pr_status", source_ref: " https://example.test/pr/1 ", summary: "PR approved", observed_at: "2026-12-05T09:00:00Z",
          material_changed_at: "2026-12-05T09:00:00Z" },
        { source_kind: "machine_online", summary: "missing timestamps" },
      ],
    });
    const got = await fetchTodoJourney("t");
    expect(got?.freshness_signals).toHaveLength(2);
    expect(got?.freshness_signals?.[0]).toEqual({
      source_kind: "external_run", source_ref: "workflow/run-2", summary: "Verification finished",
      observed_at: "2026-12-05T10:03:00Z", material_changed_at: "2026-12-05T10:02:00Z",
    });
    expect(got?.freshness_signals?.[1].source_ref).toBe("https://example.test/pr/1");
    expect(JSON.stringify(got)).not.toContain("raw-secret");
    expect(JSON.stringify(got)).not.toContain("internal-fingerprint");
  });

  it("distinguishes a full-role empty source read from scoped or malformed omission", async () => {
    mocks.api.mockResolvedValueOnce({ ...journeyFixture(), freshness_signals: [] });
    const empty = await fetchTodoJourney("t");
    expect(empty?.freshness_signals).toEqual([]);
    mocks.api.mockResolvedValueOnce({ ...journeyFixture() });
    expect((await fetchTodoJourney("t"))?.freshness_signals).toBeUndefined();
    mocks.api.mockResolvedValueOnce({ ...journeyFixture(), freshness_signals: [{ source_kind: "pr_status", summary: "invalid" }] });
    expect((await fetchTodoJourney("t"))?.freshness_signals).toBeUndefined();
  });

  it("preserves typed wait details and unreleased-link counts from backend JSON", async () => {
    mocks.api.mockResolvedValue({
      ...journeyFixture(),
      progress: { ...journeyFixture().progress, runs: { total: 1, active: 0, unreleased: 1, succeeded: 0, failed: 0 } },
      next_action: {
        action: "review_wait", reason: "supervision_parked", target: "wait", age_seconds: 93_600,
        wait: { reason: "Waiting for an upstream result", wake_at: "2026-12-06T14:00:00Z", until: "2026-12-06T14:00:00Z" },
      },
    });
    const got = await fetchTodoJourney("todo_synthetic_park");
    expect(got?.progress.runs).toMatchObject({ total: 1, active: 0, unreleased: 1 });
    expect(got?.next_action).toMatchObject({
      action: "review_wait", target: "wait",
      wait: { reason: "Waiting for an upstream result", wake_at: "2026-12-06T14:00:00Z" },
    });
  });

  it("maps missing or unsupported routes to null and propagates other failures", async () => {
    mocks.api.mockRejectedValueOnce(new mocks.ApiError(404, "todo_not_found"));
    expect(await fetchTodoJourney("missing")).toBeNull();
    mocks.api.mockRejectedValueOnce(new Error("offline"));
    await expect(fetchTodoJourney("t")).rejects.toThrow("offline");
  });
});
