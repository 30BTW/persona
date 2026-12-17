import { describe, expect, it } from "vitest";
import { watchMatchLine, type ExternalWatchView } from "./watches";

function watch(partial: Partial<ExternalWatchView>): ExternalWatchView {
  return {
    id: "watch_1",
    title: "Review watch",
    source: "github",
    on_match: "wake",
    one_shot: false,
    status: "active",
    trigger_count: 0,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    ...partial,
  };
}

describe("watchMatchLine kinds", () => {
  it("shows the structured event kinds alongside the source", () => {
    const line = watchMatchLine(watch({ kinds: ["review_requested", "comment"] }));
    expect(line).toContain("review_requested");
    expect(line).toContain("comment");
  });

  it("keeps kinds combined with other filters", () => {
    const line = watchMatchLine(watch({ kinds: ["review_requested"], keywords: ["billing"] }));
    expect(line).toContain("review_requested");
    expect(line).toContain("billing");
  });

  it("falls back to the server summary when no local filter is known", () => {
    const line = watchMatchLine(watch({ match_summary: "GitHub · Any new update" }));
    expect(line).toBe("GitHub · Any new update");
  });
});
