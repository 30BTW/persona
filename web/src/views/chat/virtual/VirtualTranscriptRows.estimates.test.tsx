// @vitest-environment jsdom
// #35601: a hub push that re-renders the chat hands the list a new rows array; the unmeasured rows' estimates must not
// rebuild every exchange's work groups again when their segments did not change.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { forgetMeasuredHeights } from "./height-cache";
import type { VirtualTranscriptRow } from "./types";
import type { Segment } from "../../../lib/turns";

const counted = vi.hoisted(() => ({ calls: 0 }));
vi.mock("../../../lib/work-groups", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../lib/work-groups")>();
  return { ...actual, workBlocks: (...args: Parameters<typeof actual.workBlocks>) => { counted.calls++; return actual.workBlocks(...args); } };
});
const { VirtualTranscriptRows, estimateSegmentHeight } = await import("./VirtualTranscriptRows");
const { estimateTurnToolViews } = await import("../../../lib/turn-tool-view-estimate");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const measurements = { sessionKey: "mac/estimates", widthBucket: 20 };
const segments: Segment[] = Array.from({ length: 60 }, (_, index) => ({ id: `seg${index}#0`, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [] }) as unknown as Segment);
const rowsOf = (list: Segment[]): VirtualTranscriptRow[] => list.map((seg) => ({
  key: seg.id, lineId: seg.id, kind: "segment", segment: { identity: seg.id, seg, live: false }, node: <div>{seg.id}</div>,
}));

let scroller: HTMLDivElement;
let root: Root;
beforeEach(() => {
  forgetMeasuredHeights();
  scroller = document.createElement("div");
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 600 });
  Object.defineProperty(scroller, "clientWidth", { configurable: true, value: 800 });
  const host = document.createElement("div");
  scroller.append(host);
  document.body.append(scroller);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  scroller.remove();
});

it("estimates an unchanged exchange once across re-renders, and a changed one again", async () => {
  const draw = (list: Segment[]) => act(async () => root.render(<VirtualTranscriptRows measurements={measurements} rows={rowsOf(list)} scroller={scroller} />));
  await draw(segments);
  const first = counted.calls;
  expect(first).toBeGreaterThan(0);
  await draw(segments);
  await draw(segments);
  expect(counted.calls).toBe(first);
  const changed = [...segments.slice(0, -1), { ...segments.at(-1)!, id: "seg59#0" } as Segment];
  await draw(changed);
  expect(counted.calls).toBe(first + 1);
});

const longSupervisionText = "supervision terminal output line\n".repeat(40);

function supervisionSegment(id: string, steps: unknown[]): Segment {
  return {
    id,
    steps: steps as Segment["steps"],
    tools: 0,
    thoughts: 0,
    replies: 0,
    folds: [],
    user: {
      id: `${id}-user`,
      text: longSupervisionText,
      images: [],
      contexts: [],
      source: { kind: "supervision", title: "Supervision" },
    },
  } as unknown as Segment;
}

function toolStep(id: string, callId: string, name: string, toolViews?: unknown[], input?: Record<string, unknown>) {
  const use = { id: `u:${id}`, seq: 4, role: "assistant", kind: "tool_use", tool_use_id: callId, tool_name: name, ...(input ? { tool_input: input } : {}) };
  const result = { id: `r:${id}`, seq: 5, role: "user", kind: "tool_result", tool_use_id: callId, tool_name: name, ...(toolViews ? { tool_views: toolViews } : {}) };
  return { kind: "tool" as const, id, use, result, images: [] };
}

function virtualRows(list: Segment[]): VirtualTranscriptRow[] {
  return list.map((seg) => ({
    key: seg.id,
    lineId: seg.id,
    kind: "segment",
    segment: { identity: seg.id, seg, live: false, collaborationRoles: true },
    node: <div>{seg.id}</div>,
  }));
}

async function drawRows(list: VirtualTranscriptRow[]) {
  await act(async () => root.render(<VirtualTranscriptRows measurements={measurements} rows={list} scroller={scroller} />));
  await act(async () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve())));
}

it("does not reserve card height for invalid or duplicated supervision tool_views", () => {
  const fold = {
    kind: "fold" as const,
    id: "fold:1",
    item: {
      id: "fold:1", seq: 2, role: "assistant", kind: "fold" as const,
      fold: { items: 2, tools: 1, thoughts: 0, through_seq: 3, tool_views: [{ item_id: "r:dup", tool_use_id: "cdup", view: { sections: "nope" } }] },
    },
  };
  const steps = [
    fold,
    toolStep("dup", "cdup", "Bash", [{ sections: [] }]),
    toolStep("bad", "cbad", "Bash", [{ sections: [{ items: [{ type: "unknown_widget" }] }] }]),
    toolStep("empty-notify", "cn1", "notify_user", undefined, { title: "  ", body: "\n" }),
    toolStep("notify-1", "cn2", "notify_user", undefined, { title: "Done", body: "Checks passed." }),
    toolStep("notify-2", "cn3", "mcp__persona__notify_user", undefined, { title: "Ready", body: "Report ready." }),
  ];
  const seg = supervisionSegment("sup-a#0", steps);
  const estimate = estimateTurnToolViews(seg.steps);
  expect(estimate.views).toBe(0);
  expect(estimate.notifications).toBe(2);
  // Role card 54 + one collapsed work row 28 + two compact notify cards (2*66 + 8 gap) + block gaps.
  const height = estimateSegmentHeight(seg, true);
  expect(height).toBeLessThan(320);
  expect(height).toBeGreaterThan(200);
});

it("keeps full height for a valid unique declarative tool view (no under-estimate)", () => {
  const steps = [
    toolStep("v1", "cv1", "Bash", [{ title: "Report", sections: [{ items: [{ type: "text", text: "Line" }] }] }]),
  ];
  const seg = supervisionSegment("sup-b#0", steps);
  const estimate = estimateTurnToolViews(seg.steps);
  expect(estimate.views).toBe(1);
  expect(estimateSegmentHeight(seg, true)).toBeGreaterThanOrEqual(244 + 54);
});

it("positions two adjacent folded supervision rows at their compact estimates plus the row gap", async () => {
  const stepsA = [
    toolStep("a1", "ca1", "Bash", [{ sections: "nope" }]),
    toolStep("an1", "can1", "notify_user", undefined, { title: "Done", body: "One line." }),
  ];
  const stepsB = [
    toolStep("b1", "cb1", "Read", []),
    toolStep("bn1", "cbn1", "notify_user", undefined, { title: "Done", body: "One line." }),
  ];
  const a = supervisionSegment("sup-a#0", stepsA);
  const b = supervisionSegment("sup-b#0", stepsB);
  const rows = virtualRows([a, b]);
  await drawRows(rows);
  const tops = [...scroller.querySelectorAll<HTMLElement>("[data-virtual-row]")].map((el) => parseFloat(el.style.top || "0"));
  expect(tops).toHaveLength(2);
  const heightA = estimateSegmentHeight(a, true);
  expect(tops[1]! - tops[0]!).toBeCloseTo(heightA + 14, 0);
  // The reported gap was ~550 px from phantom 244 px cards; compact notify cards leave none of that.
  expect(tops[1]! - tops[0]!).toBeLessThan(320);
});
