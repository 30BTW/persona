// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { reloadCardChunk } from "./card-chunk-reload";
import { newVersionChecker } from "./new-version";
import { reloadForStaleChunk } from "./chunk-recovery";

describe("rolling update", () => {
  it("holds old chunks, rejects stale callbacks after failure or a newer shell, and reloads once", async () => {
    let build = "B";
    const reload = vi.fn();
    const gate = vi.fn();
    const notify = vi.fn();
    const checker = newVersionChecker({
      running: () => "/assets/A.js",
      fetchShell: async () => {
        if (!build) throw new Error("offline");
        return `<script type="module" src="/assets/${build}.js"></script>`;
      },
      gate, reload, notify, now: Date.now,
      calm: () => ({ hidden: false, draft: false, overlay: false, quietMs: 90_000 }),
    });
    await checker.check(true);
    const old = gate.mock.calls[0];
    expect(reloadForStaleChunk(new Error("Failed to fetch dynamically imported module: old.js"), reload)).toBe(false);
    reloadCardChunk("test-card");
    expect(sessionStorage.getItem("test-card")).toBeNull();
    build = "";
    await checker.check(true);
    old[1]();
    expect(reload).not.toHaveBeenCalled();
    build = "B";
    await checker.check(true);
    const second = gate.mock.calls.at(-1)!;
    expect(second[2]).not.toBe(old[2]);
    build = "C";
    await checker.check(true);
    second[1]();
    expect(reload).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledOnce();
    const latest = gate.mock.calls.at(-1)!;
    expect(latest[2]).not.toBe(second[2]);
    latest[1]();
    latest[1]();
    expect(reload).toHaveBeenCalledOnce();
  });
});
