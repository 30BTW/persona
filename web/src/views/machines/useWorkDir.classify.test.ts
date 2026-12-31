// Error classification for the work folder setting (Issue #51147): a hub or manager that lacks
// the route answers a generic 404 not_found, which must read as unsupported, while the node's own
// missing-folder verdict arrives as 400 not_found.
import { describe, expect, it } from "vitest";
import { ApiError } from "../../lib/api";
import { classifyWorkDirError } from "./useWorkDir";

const apiErr = (status: number, code?: string) =>
  new ApiError(status, "x", code ? { code } : {}, true, undefined, "/api/v1/machines/m1/work-dir");

describe("classifyWorkDirError", () => {
  it("treats a missing route as unsupported and keeps the node's missing folder distinct", () => {
    expect(classifyWorkDirError(apiErr(404, "not_found"))).toBe("unsupported");
    expect(classifyWorkDirError(apiErr(404))).toBe("unsupported");
    expect(classifyWorkDirError(apiErr(405))).toBe("unsupported");
    expect(classifyWorkDirError(apiErr(409, "node_outdated"))).toBe("unsupported");
    expect(classifyWorkDirError(apiErr(400, "not_found"))).toBe("not_found");
    expect(classifyWorkDirError(apiErr(404, "unknown_machine"))).toBe("unknown_machine");
  });
});
