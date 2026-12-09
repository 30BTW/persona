// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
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

const show = async (history: string, sid = "main", manager = "assistant") => {
  await act(async () => root.render(<AutoFreshSegmentNotice mid="demo" sid={sid} manager={manager} history={history} />));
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
