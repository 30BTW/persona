// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { ApiError } from "../../lib/api";
import { AutoFreshSegmentNotice } from "./AutoFreshSegmentNotice";

const { read } = vi.hoisted(() => ({ read: vi.fn() }));
vi.mock("../../lib/conversation-switch", () => ({ conversationSwitchState: read }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;

beforeEach(async () => {
  await initI18n("en");
  read.mockReset();
  host = document.createElement("div");
  root = createRoot(host);
});

afterEach(() => { act(() => root.unmount()); vi.useRealTimers(); });

const show = async (history: string, sid = "main", manager = "assistant", clearFloorSeq?: number) => {
  await act(async () => root.render(
    <AutoFreshSegmentNotice mid="demo" sid={sid} manager={manager} history={history} clearFloorSeq={clearFloorSeq} />,
  ));
};

it("only shows the server's confirmed section, with a route scoped to its assistant", async () => {
  read.mockResolvedValueOnce({ enabled: true, epoch: 9 }); // a manual switch can also increase the epoch
  await show("one");
  expect(host.textContent).toBe("");
  read.mockResolvedValueOnce({ enabled: true, epoch: 10, last_auto_fresh_segment: 3 });
  await show("two");
  expect(host.querySelector('[role="status"]')?.textContent).toBe("Section 3 started automatically. Scroll up for earlier messages.");
  expect(read).toHaveBeenLastCalledWith({ session_id: "main", machine_id: "demo" }, expect.any(AbortSignal), "assistant");
  read.mockResolvedValueOnce({ enabled: false, epoch: 10, last_auto_fresh_segment: 3 });
  await show("two", "lead", "other");
  expect(host.textContent).toBe("");
  expect(read).toHaveBeenLastCalledWith({ session_id: "lead", machine_id: "demo" }, expect.any(AbortSignal), "other");
});

it("waits for an activated switch to be accepted before announcing it", async () => {
  vi.useFakeTimers();
  read.mockResolvedValueOnce({ enabled: true, epoch: 2, switch: { phase: "active" } });
  await show("new-history");
  expect(host.textContent).toBe("");
  read.mockResolvedValueOnce({ enabled: true, epoch: 2, last_auto_fresh_segment: 2 });
  await act(async () => vi.advanceTimersToNextTimerAsync());
  expect(host.textContent).toContain("Section 2 started automatically.");
  expect(read).toHaveBeenCalledTimes(2);
});

it("backs off and stops reading a switch that stays active", async () => {
  vi.useFakeTimers();
  read.mockResolvedValue({ enabled: true, epoch: 2, switch: { phase: "active" } });
  await show("new-history");

  for (const [index, delay] of [2_000, 4_000, 8_000, 16_000].entries()) {
    await act(async () => vi.advanceTimersByTimeAsync(delay - 1));
    expect(read).toHaveBeenCalledTimes(index + 1);
    await act(async () => vi.advanceTimersByTimeAsync(1));
    expect(read).toHaveBeenCalledTimes(index + 2);
  }
  await act(async () => vi.advanceTimersByTimeAsync(120_000));
  expect(read).toHaveBeenCalledTimes(5);
});

it("keeps the confirmed section visible through a failed read and updates it when the switch settles", async () => {
  vi.useFakeTimers();
  read
    .mockResolvedValueOnce({ enabled: true, epoch: 4, switch: { phase: "active" }, last_auto_fresh_segment: 3 })
    .mockRejectedValueOnce(new TypeError("Network unavailable"))
    .mockResolvedValueOnce({ enabled: true, epoch: 4, last_auto_fresh_segment: 4 });
  await show("previous-history");

  await act(async () => vi.advanceTimersByTimeAsync(2_000));
  expect(host.textContent).toContain("Section 3 started automatically.");
  await act(async () => vi.advanceTimersByTimeAsync(4_000));
  expect(host.textContent).toContain("Section 4 started automatically.");
  await act(async () => vi.advanceTimersByTimeAsync(60_000));
  expect(read).toHaveBeenCalledTimes(3);
});

it("keeps a section through a failed history refresh and drops it after a clear", async () => {
  vi.useFakeTimers();
  read.mockResolvedValueOnce({ enabled: true, epoch: 3, last_auto_fresh_segment: 3 });
  await show("first-history");

  read.mockRejectedValueOnce(new TypeError("Network unavailable"));
  await show("refreshed-history");
  expect(host.textContent).toContain("Section 3 started automatically.");

  read.mockRejectedValueOnce(new TypeError("Network unavailable"));
  await show("cleared-history", "main", "assistant", 42);
  expect(host.textContent).toBe("");
});

it("clears the notice and stops retrying when access is refused", async () => {
  vi.useFakeTimers();
  read
    .mockResolvedValueOnce({ enabled: true, epoch: 4, switch: { phase: "active" }, last_auto_fresh_segment: 3 })
    .mockRejectedValueOnce(new ApiError(403, "Forbidden", { code: "forbidden" }));
  await show("new-history");

  await act(async () => vi.advanceTimersByTimeAsync(2_000));
  expect(host.textContent).toBe("");
  await act(async () => vi.advanceTimersByTimeAsync(60_000));
  expect(read).toHaveBeenCalledTimes(2);
});
