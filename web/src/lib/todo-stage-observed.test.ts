import { describe, expect, it } from "vitest";
import { observedTodoStage } from "./todo-stage-observed";
import type { PRFacts } from "./todos";

const pr = (overrides: Partial<PRFacts> = {}): PRFacts => ({
  url: "https://github.com/example/demo/pull/12",
  state: "open",
  draft: false,
  review: "pending",
  checks: "none",
  conflicts: false,
  checked_at: "2026-12-27T00:00:00Z",
  ...overrides,
});

describe("observedTodoStage", () => {
  it("keeps the legacy prose stage as the fallback and draws the same index", () => {
    expect(observedTodoStage({ stage: "review", stage_kind: "code" })).toMatchObject({
      stage: "review",
      index: 2,
      done: false,
    });
    expect(observedTodoStage({ stage: "unknown", stage_kind: "code" }).index).toBe(-1);
    expect(observedTodoStage({ stage: undefined }).index).toBe(-1);
  });

  it("advances from an open non-draft PR even when prose still says develop", () => {
    const out = observedTodoStage({
      stage: "develop",
      stage_kind: "code",
      pr_url: "https://github.com/example/demo/pull/12",
      pr_status: pr({ review: "pending", checks: "pending" }),
    });
    expect(out.stage).toBe("review");
    expect(out.index).toBe(2);
    expect(out.prURL).toBe("https://github.com/example/demo/pull/12");
  });

  it("moves an approved PR with green or absent checks to the merge step", () => {
    expect(
      observedTodoStage({ stage: "develop", pr_status: pr({ review: "approved", checks: "success" }) }).stage,
    ).toBe("merge");
    expect(
      observedTodoStage({ stage: "develop", pr_status: pr({ review: "approved", checks: "none" }) }).stage,
    ).toBe("merge");
    // Review or CI trouble keeps the strip on review rather than claiming it is ready.
    expect(
      observedTodoStage({ stage: "develop", pr_status: pr({ review: "changes_requested", checks: "success" }) }).stage,
    ).toBe("review");
    expect(
      observedTodoStage({ stage: "develop", pr_status: pr({ review: "approved", checks: "failure" }) }).stage,
    ).toBe("review");
    expect(
      observedTodoStage({ stage: "develop", pr_status: pr({ review: "approved", checks: "pending" }) }).stage,
    ).toBe("review");
    expect(
      observedTodoStage({ stage: "develop", pr_status: pr({ review: "approved", checks: "success", conflicts: true }) })
        .stage,
    ).toBe("review");
  });

  it("keeps draft PRs at develop", () => {
    expect(observedTodoStage({ stage: "plan", stage_kind: "code", pr_status: pr({ draft: true }) }).stage).toBe("develop");
  });

  it("waits for every open PR: one draft keeps develop, one unready keeps review", () => {
    expect(
      observedTodoStage({
        stage: "develop",
        pr_status: pr({ review: "approved", checks: "success" }),
        other_prs: [pr({ url: "https://github.com/example/demo/pull/7", draft: true })],
      }).stage,
    ).toBe("develop");
    expect(
      observedTodoStage({
        stage: "develop",
        pr_status: pr({ review: "approved", checks: "success" }),
        other_prs: [pr({ url: "https://github.com/example/demo/pull/7", review: "changes_requested" })],
      }).stage,
    ).toBe("review");
  });

  it("does not let an older merged PR advance past a newer open follow-up PR", () => {
    expect(
      observedTodoStage({
        stage: "develop",
        pr_status: pr({ url: "https://github.com/example/demo/pull/43", review: "pending" }),
        other_prs: [pr({ url: "https://github.com/example/demo/pull/42", state: "merged" })],
      }).stage,
    ).toBe("review");
  });

  it("advances through a merged PR and delivery states in order", () => {
    expect(
      observedTodoStage({ stage: "review", pr_status: pr({ state: "merged" }), delivery: { state: "merged" } }).stage,
    ).toBe("merge");
    expect(
      observedTodoStage({ stage: "merge", pr_status: pr({ state: "merged" }), delivery: { state: "live" } }).stage,
    ).toBe("deploy");
    expect(
      observedTodoStage({ stage: "merge", delivery: { state: "off" } }).stage,
    ).toBe("deploy");
  });

  it("never moves backwards: a later prose stage beats an older open PR", () => {
    expect(
      observedTodoStage({ stage: "verify", pr_status: pr(), delivery: { state: "pr" } }).stage,
    ).toBe("verify");
  });

  it("uses other_prs when the current PR URL is missing facts", () => {
    const out = observedTodoStage({
      stage: "develop",
      other_prs: [pr({ state: "merged" })],
    });
    expect(out.stage).toBe("merge");
    expect(out.prURL).toBe("https://github.com/example/demo/pull/12");
  });

  it("does not advance on closed-without-merge PRs or unknown delivery states", () => {
    expect(observedTodoStage({ stage: "develop", pr_status: pr({ state: "closed" }) }).stage).toBe("develop");
    expect(observedTodoStage({ stage: "develop", delivery: { state: "none" } }).stage).toBe("develop");
  });

  it("hides the six steps for general work but keeps the PR URL", () => {
    const out = observedTodoStage({
      stage: "develop",
      stage_kind: "general",
      pr_url: "https://example.com/group/project/-/merge_requests/8",
      pr_status: pr({ url: "https://example.com/group/project/-/merge_requests/8" }),
    });
    expect(out.stage).toBeNull();
    expect(out.index).toBe(-1);
    expect(out.prURL).toBe("https://example.com/group/project/-/merge_requests/8");
  });

  it("reports done only from the hub's stage_done or the caller's terminal phase", () => {
    expect(observedTodoStage({ stage: "merge", stage_done: true }).done).toBe(true);
    expect(observedTodoStage({ stage: "merge" }).done).toBe(false);
  });

  it("prefers the observed PR URL over the prose URL", () => {
    expect(
      observedTodoStage({ stage: "review", pr_url: "https://example.com/old/7", pr_status: pr({ url: "https://example.com/new/8" }) }).prURL,
    ).toBe("https://example.com/new/8");
  });
});
