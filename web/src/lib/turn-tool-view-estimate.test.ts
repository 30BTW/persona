// @vitest-environment jsdom
// Height estimates for out-of-band tool views must match what the lazy card region actually draws: candidates are
// validated structurally, deduplicated across fold history and live tool results, capped per turn, and notify_user
// calls without title/body draw no compact card.
import { describe, expect, it } from "vitest";
import {
  estimateTurnToolViews,
  hasEstimableToolView,
  MAX_TURN_TOOL_VIEWS,
} from "./turn-tool-view-estimate";
import { turnToolViews } from "./turn-tool-views";
import type { Step } from "./turns";
import type { Item } from "./types";

const textView = (text = "Line") => ({
  title: "View",
  sections: [{ items: [{ type: "text", text }] }],
});

const foldStep = (id: string, toolViews: NonNullable<NonNullable<Item["fold"]>["tool_views"]>): Step => ({
  kind: "fold",
  id,
  item: {
    id,
    seq: 2,
    role: "assistant",
    kind: "fold",
    fold: { items: 2, tools: 1, thoughts: 0, through_seq: 3, tool_views: toolViews },
  },
});

const toolStep = (
  id: string,
  callId: string,
  toolName: string,
  toolViews?: unknown[],
  input?: Record<string, unknown>,
): Step => {
  const use: Item = {
    id: `u:${id}`,
    seq: 4,
    role: "assistant",
    kind: "tool_use",
    tool_use_id: callId,
    tool_name: toolName,
    ...(input ? { tool_input: input } : {}),
  };
  const result: Item = {
    id: `r:${id}`,
    seq: 5,
    role: "user",
    kind: "tool_result",
    tool_use_id: callId,
    tool_name: toolName,
    ...(toolViews ? { tool_views: toolViews } : {}),
  };
  return { kind: "tool", id, use, result, images: [] };
};

describe("hasEstimableToolView", () => {
  it("rejects missing, malformed and content-free views", () => {
    expect(hasEstimableToolView(null)).toBe(false);
    expect(hasEstimableToolView("nope")).toBe(false);
    expect(hasEstimableToolView([])).toBe(false);
    expect(hasEstimableToolView({})).toBe(false);
    expect(hasEstimableToolView({ sections: "nope" })).toBe(false);
    expect(hasEstimableToolView({ sections: [] })).toBe(false);
    expect(hasEstimableToolView({ sections: [null] })).toBe(false);
    expect(hasEstimableToolView({ sections: [{}] })).toBe(false);
    expect(hasEstimableToolView({ sections: [{ items: [] }] })).toBe(false);
    expect(hasEstimableToolView({ sections: [{ items: [{ type: "unknown_widget" }] }] })).toBe(false);
    // An item without a known type still draws nothing even when the array is non-empty.
    expect(hasEstimableToolView({ sections: [{ items: [{ type: "html", text: "x" }] }] })).toBe(false);
  });

  it("accepts known items, a footer and a valid more action", () => {
    expect(hasEstimableToolView({ sections: [{ items: [{ type: "text", text: "ok" }] }] })).toBe(true);
    expect(hasEstimableToolView({ sections: [{ footer: "Done" }] })).toBe(true);
    expect(hasEstimableToolView({ sections: [{ footer: "" }] })).toBe(false);
    expect(hasEstimableToolView({ sections: [{ more: { action: { id: "open" } } }] })).toBe(true);
    expect(hasEstimableToolView({ sections: [{ more: { action: "open" } }] })).toBe(false);
  });
});

describe("estimateTurnToolViews", () => {
  it("counts fold and live views once after validation, and filters invalid payloads", () => {
    const steps: Step[] = [
      foldStep("fold:1", [
        { item_id: "r:live-1", tool_use_id: "c1", tool: "Bash", view: textView("folded") },
      ]),
      // Same item/tool-use identity as the fold entry: a duplicate, not a second card.
      toolStep("live-1", "c1", "Bash", [textView("live")]),
      // Invalid and empty candidates draw nothing.
      toolStep("bad-1", "b1", "Bash", [{ sections: "nope" }]),
      toolStep("bad-2", "b2", "Bash", [{ title: "Empty", sections: [] }]),
      toolStep("bad-3", "b3", "Bash", [{ sections: [{ items: [{ type: "future_widget" }] }] }]),
      // A successful notify_user with content is one compact card; an empty one draws none.
      toolStep("notify-1", "n1", "notify_user", undefined, { title: "Done", body: "All checks passed." }),
      toolStep("notify-2", "n2", "notify_user", undefined, { title: "   ", body: "\n" }),
      // The persona wrapper resolves to notify_user like the renderer does.
      toolStep("notify-3", "n3", "mcp__persona__persona_tool_call", undefined, {
        name: "notify_user",
        arguments: { title: "Wrapped", body: "Wrapped body." },
      }),
    ];

    const estimate = estimateTurnToolViews(steps);
    expect(estimate.views).toBe(1);
    expect(estimate.notifications).toBe(2);
    // The estimate must not overcount the same candidates the lazy renderer drops.
    expect(turnToolViews(steps, "m1", "s1")).toHaveLength(1);
  });

  it("caps declarative views at MAX_TURN_TOOL_VIEWS but counts every notification", () => {
    const many = Array.from({ length: MAX_TURN_TOOL_VIEWS + 4 }, (_, i) =>
      toolStep(`t${i}`, `c${i}`, "Bash", [textView(`Line ${i}`)]),
    );
    const notifications = Array.from({ length: 3 }, (_, i) =>
      toolStep(`n${i}`, `n${i}`, "notify_user", undefined, { title: `T${i}`, body: "Body" }),
    );
    const estimate = estimateTurnToolViews([...many, ...notifications]);
    expect(estimate.views).toBe(MAX_TURN_TOOL_VIEWS);
    expect(estimate.notifications).toBe(3);
  });

  it("is conservative for a known item the renderer's field-level validation rejects", () => {
    // The lightweight gate knows the map item type; readView still rejects map geometry. Estimating one card is
    // safe: it reserves a little extra height until the row mounts and measures the null card.
    const steps = [
      toolStep("map-bad", "m1", "mcp__amap__maps_direction_driving", [
        { title: "Route", sections: [{ items: [{ type: "map", alt: "no geometry" }] }] },
      ]),
    ];
    const estimate = estimateTurnToolViews(steps);
    expect(estimate.views).toBe(1);
    expect(turnToolViews(steps)).toHaveLength(0);
  });
});
