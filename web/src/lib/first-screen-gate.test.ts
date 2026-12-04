import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Route } from "./router";

beforeEach(() => {
  vi.resetModules();
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
});

it("waits on the main conversation and stays open after the first items read", async () => {
  const { afterFirstMessages, isFirstScreenGateOpen, openFirstScreenGate, openFirstScreenGateForRoute } = await import("./first-screen-gate");
  openFirstScreenGateForRoute({ name: "persona" });
  expect(isFirstScreenGateOpen()).toBe(false);
  const ready = vi.fn();
  const pending = afterFirstMessages().then(ready);
  await Promise.resolve();
  expect(ready).not.toHaveBeenCalled();

  openFirstScreenGate();
  expect(isFirstScreenGateOpen()).toBe(true);
  await pending;
  expect(ready).toHaveBeenCalledOnce();
  expect(vi.getTimerCount()).toBe(0);

  openFirstScreenGateForRoute({ name: "persona" });
  void afterFirstMessages().then(ready);
  await Promise.resolve();
  expect(ready).toHaveBeenCalledTimes(2);
});

it.each([
  { name: "persona", sid: "linked-chat" },
  { name: "persona-new" },
  { name: "agents" },
  { name: "settings" },
] satisfies Route[])("opens immediately on $name ($sid)", async (route) => {
  const { afterFirstMessages, isFirstScreenGateOpen, openFirstScreenGateForRoute } = await import("./first-screen-gate");
  const ready = vi.fn();
  void afterFirstMessages().then(ready);
  openFirstScreenGateForRoute(route);
  expect(isFirstScreenGateOpen()).toBe(true);
  await Promise.resolve();
  expect(ready).toHaveBeenCalledOnce();
  expect(vi.getTimerCount()).toBe(0);
});

it("limits the wait to four seconds even if another subscriber arrives later", async () => {
  const { afterFirstMessages } = await import("./first-screen-gate");
  const first = vi.fn();
  const later = vi.fn();
  void afterFirstMessages().then(first);
  await vi.advanceTimersByTimeAsync(3_999);
  void afterFirstMessages().then(later);
  expect(first).not.toHaveBeenCalled();
  await vi.advanceTimersByTimeAsync(1);
  expect(first).toHaveBeenCalledOnce();
  expect(later).toHaveBeenCalledOnce();
});
