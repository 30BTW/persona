import { describe, expect, it } from "vitest";
import { defaultBugFixPipeline, shortHead } from "./role-pipeline";

describe("default Bug Fix pipeline", () => {
  it("is investigate → implement → review with verifiable contracts", () => {
    const stages = defaultBugFixPipeline();
    expect(stages.map((s) => s.role)).toEqual(["@codeinsight", "@dev", "@review"]);
    expect(stages.map((s) => s.kind)).toEqual(["investigate", "implement", "review"]);
    expect(stages[0].readonly).toBe(true);
    expect(stages[0].contract).toEqual({ artifact: true });
    expect(stages[1].worktree).toBe(true);
    expect(stages[1].contract).toEqual({ commit: true });
    expect(stages[2].contract).toEqual({ commit: true, verdict: true });
  });

  it("names commits by a short prefix", () => {
    expect(shortHead("0123456789abcdef0123456789abcdef01234567")).toBe("0123456789");
    expect(shortHead(undefined)).toBe("");
  });
});
