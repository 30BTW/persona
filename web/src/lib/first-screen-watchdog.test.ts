import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  FIRST_SCREEN_STALL_MS,
  FirstScreenWatchdog,
  firstScreenPhase,
  type FirstScreenPhase,
  type FirstScreenReadiness,
} from "./first-screen-watchdog-engine";

const ready: FirstScreenReadiness = {
  routeReady: true,
  socketOpen: true,
  helloReceived: true,
  criticalDataReady: true,
};

function pending(phase: FirstScreenPhase): FirstScreenReadiness {
  switch (phase) {
    case "lazy_route":
      return { ...ready, routeReady: false, socketOpen: false, helloReceived: false, criticalDataReady: false };
    case "ws_not_open":
      return { ...ready, socketOpen: false, helloReceived: false };
    case "ws_open_no_hello":
      return { ...ready, helloReceived: false, criticalDataReady: false };
    case "initial_data_pending":
      return { ...ready, criticalDataReady: false };
  }
}

describe("firstScreenPhase", () => {
  it("uses the visible blocker order", () => {
    expect(firstScreenPhase({ ...ready, routeReady: false, socketOpen: false })).toBe("lazy_route");
    expect(firstScreenPhase({ ...ready, socketOpen: false, helloReceived: false })).toBe("ws_not_open");
    expect(firstScreenPhase({ ...ready, helloReceived: false, criticalDataReady: false })).toBe("ws_open_no_hello");
    expect(firstScreenPhase({ ...ready, criticalDataReady: false })).toBe("initial_data_pending");
    expect(firstScreenPhase(ready)).toBeNull();
  });
});

describe("FirstScreenWatchdog", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(1_000_000);
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it.each([
    "lazy_route",
    "ws_not_open",
    "ws_open_no_hello",
    "initial_data_pending",
  ] as const)("reports %s after exactly 15 foreground seconds", (phase) => {
    const onStall = vi.fn();
    const watchdog = new FirstScreenWatchdog({ navigationId: "nav-1", onStall });
    watchdog.update(pending(phase));

    vi.advanceTimersByTime(FIRST_SCREEN_STALL_MS - 1);
    expect(onStall).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);

    expect(onStall).toHaveBeenCalledTimes(1);
    expect(onStall).toHaveBeenCalledWith(phase, "nav-1");
    expect(watchdog.isStalled).toBe(true);
    expect(watchdog.stalledAtPhase).toBe(phase);
    watchdog.dispose();
  });

  it("does not count time spent hidden and resumes with the remaining foreground time", () => {
    const onStall = vi.fn();
    const watchdog = new FirstScreenWatchdog({ navigationId: "nav-1", onStall });
    watchdog.update(pending("ws_not_open"));

    vi.advanceTimersByTime(10_000);
    watchdog.setVisible(false);
    vi.advanceTimersByTime(120_000);
    expect(onStall).not.toHaveBeenCalled();

    watchdog.setVisible(true);
    vi.advanceTimersByTime(4_999);
    expect(onStall).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(onStall).toHaveBeenCalledWith("ws_not_open", "nav-1");
    watchdog.dispose();
  });

  it("reports at most once for a navigation even when the blocker changes", () => {
    const onStall = vi.fn();
    const watchdog = new FirstScreenWatchdog({ navigationId: "nav-1", onStall });
    watchdog.update(pending("lazy_route"));
    vi.advanceTimersByTime(FIRST_SCREEN_STALL_MS);
    expect(onStall).toHaveBeenCalledTimes(1);

    watchdog.update(pending("ws_not_open"));
    watchdog.update(pending("initial_data_pending"));
    vi.advanceTimersByTime(60_000);
    expect(onStall).toHaveBeenCalledTimes(1);

    watchdog.setNavigation("nav-2");
    watchdog.update(pending("initial_data_pending"));
    vi.advanceTimersByTime(FIRST_SCREEN_STALL_MS);
    expect(onStall).toHaveBeenCalledTimes(2);
    expect(onStall).toHaveBeenLastCalledWith("initial_data_pending", "nav-2");
    watchdog.dispose();
  });

  it("stops watching once the first screen becomes ready", () => {
    const onStall = vi.fn();
    const watchdog = new FirstScreenWatchdog({ navigationId: "nav-1", onStall });
    watchdog.update(pending("ws_open_no_hello"));
    vi.advanceTimersByTime(10_000);
    watchdog.update(ready);
    vi.advanceTimersByTime(60_000);
    expect(onStall).not.toHaveBeenCalled();

    watchdog.update(pending("ws_open_no_hello"));
    vi.advanceTimersByTime(60_000);
    expect(onStall).not.toHaveBeenCalled();
    watchdog.dispose();
  });

  it("resets the wait when a new navigation starts before the threshold", () => {
    const onStall = vi.fn();
    const watchdog = new FirstScreenWatchdog({ navigationId: "nav-1", onStall });
    watchdog.update(pending("lazy_route"));
    vi.advanceTimersByTime(10_000);

    watchdog.setNavigation("nav-2");
    watchdog.update(pending("lazy_route"));
    vi.advanceTimersByTime(5_000);
    expect(onStall).not.toHaveBeenCalled();
    vi.advanceTimersByTime(10_000);
    expect(onStall).toHaveBeenCalledWith("lazy_route", "nav-2");
    watchdog.dispose();
  });
});
