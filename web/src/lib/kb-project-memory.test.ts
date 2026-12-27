// @vitest-environment jsdom
// The owner-direct project memory API client (#33599, PR #44155): exact paths, method, encoded ids and the optional
// reason body, plus the statuses that mark an old hub without the routes.
import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ api: vi.fn() }));
vi.mock("./api", async (original) => ({
  ...(await original<typeof import("./api")>()),
  api: (...args: unknown[]) => mocks.api(...args),
}));

import {
  getProjectMemory,
  isProjectMemoryUnavailableStatus,
  projectMemoryPath,
  retireProjectMemory,
} from "./kb-project-memory";

const auth = { token: "tok", tokenOwner: "owner-a", headers: { "X-Manager": "assistant" } };

beforeEach(() => {
  mocks.api.mockReset();
  mocks.api.mockResolvedValue({ records: [] });
});

describe("project memory API", () => {
  it("builds the list path and encodes the project id", async () => {
    await getProjectMemory("proj/alpha", auth);
    expect(mocks.api).toHaveBeenCalledTimes(1);
    const [path, init] = mocks.api.mock.calls[0];
    expect(path).toBe("/kb/projects/proj%2Falpha/memory");
    expect(init.token).toBe("tok");
    expect(init.headers["X-Manager"]).toBe("assistant");
    expect(init.method).toBeUndefined();
  });

  it("passes an abort signal through on the list call", async () => {
    const controller = new AbortController();
    await getProjectMemory("p", auth, controller.signal);
    expect(mocks.api.mock.calls[0][1].signal).toBe(controller.signal);
  });

  it("retires one record with DELETE and the optional reason body", async () => {
    mocks.api.mockResolvedValue({ status: "created", record: { id: "r1" }, records: [] });
    const result = await retireProjectMemory("proj alpha", "outcome/1/decision/2", " outdated ", auth);
    expect(result.status).toBe("created");
    const [path, init] = mocks.api.mock.calls[0];
    expect(path).toBe("/kb/projects/proj%20alpha/memory/outcome%2F1%2Fdecision%2F2");
    expect(init.method).toBe("DELETE");
    expect(init.json).toEqual({ reason: " outdated " });
  });

  it("sends an empty reason body when none is given and threads the signal", async () => {
    const controller = new AbortController();
    await retireProjectMemory("p", "r1", "", auth, controller.signal);
    const init = mocks.api.mock.calls[0][1];
    expect(init.json).toEqual({ reason: "" });
    expect(init.signal).toBe(controller.signal);
  });

  it("marks only 404, 405 and 501 as an unavailable route", () => {
    expect(isProjectMemoryUnavailableStatus(404)).toBe(true);
    expect(isProjectMemoryUnavailableStatus(405)).toBe(true);
    expect(isProjectMemoryUnavailableStatus(501)).toBe(true);
    expect(isProjectMemoryUnavailableStatus(403)).toBe(false);
    expect(isProjectMemoryUnavailableStatus(400)).toBe(false);
    expect(isProjectMemoryUnavailableStatus(409)).toBe(false);
    expect(isProjectMemoryUnavailableStatus(500)).toBe(false);
  });

  it("uses the same base path helper for list and retire", () => {
    expect(projectMemoryPath("p")).toBe("/kb/projects/p/memory");
  });
});
