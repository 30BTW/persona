// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import { readReloadReasons, recordReloadReason } from "./reload-reasons";

describe("reload reason ring", () => {
  beforeEach(() => sessionStorage.clear());

  it("records entry, build and detail without user content, capped to the last eight", () => {
    document.head.innerHTML = '<script type="module" src="/assets/index-OLD.js"></script>';
    recordReloadReason("new-build-ready", "entry=/assets/index-OLD.js");
    for (let i = 0; i < 10; i++) recordReloadReason("gate-module-unavailable");
    const reasons = readReloadReasons();
    expect(reasons).toHaveLength(8);
    expect(reasons[0]).toMatchObject({ entry: "gate-module-unavailable", build: "index-OLD.js" });
    expect(reasons[7]).toMatchObject({ entry: "gate-module-unavailable" });
    expect(JSON.stringify(reasons)).not.toMatch(/token|cookie|Bearer/i);
  });
});
