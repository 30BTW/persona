// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { Route } from "./router";

beforeEach(() => {
  history.replaceState(null, "", "/");
  vi.resetModules();
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
});

it("waits on the main conversation and stays open after the first items read", async () => {
  const { afterFirstMessages, deferMainRestCatalog, isFirstScreenGateOpen, openFirstScreenGate, openFirstScreenGateForRoute } = await import("./first-screen-gate");
  const catalogReady = vi.fn();
  const catalog = deferMainRestCatalog()!.then(catalogReady);
  openFirstScreenGateForRoute({ name: "persona" });
  expect(isFirstScreenGateOpen()).toBe(false);
  const ready = vi.fn();
  const pending = afterFirstMessages().then(ready);
  await Promise.resolve();
  expect(ready).not.toHaveBeenCalled();
  expect(catalogReady).not.toHaveBeenCalled();

  openFirstScreenGate();
  expect(isFirstScreenGateOpen()).toBe(true);
  await pending;
  await catalog;
  expect(ready).toHaveBeenCalledOnce();
  expect(catalogReady).toHaveBeenCalledOnce();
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
  const { afterFirstMessages, deferMainRestCatalog, isFirstScreenGateOpen, openFirstScreenGateForRoute } = await import("./first-screen-gate");
  const ready = vi.fn();
  void afterFirstMessages().then(ready);
  const catalogReady = vi.fn();
  void deferMainRestCatalog()!.then(catalogReady);
  openFirstScreenGateForRoute(route);
  expect(isFirstScreenGateOpen()).toBe(true);
  await Promise.resolve();
  expect(ready).toHaveBeenCalledOnce();
  expect(catalogReady).toHaveBeenCalledOnce();
  expect(vi.getTimerCount()).toBe(0);
});

it("gives the transcript ten seconds after startup even when the sidebar's four seconds run out", async () => {
  history.replaceState(null, "", "/persona");
  const { afterFirstMessages, deferMainRestCatalog } = await import("./first-screen-gate");
  const ready = vi.fn();
  void deferMainRestCatalog()!.then(ready);
  const sidebar = afterFirstMessages();
  await vi.advanceTimersByTimeAsync(4_000);
  await sidebar;
  await vi.advanceTimersByTimeAsync(5_999);
  expect(ready).not.toHaveBeenCalled();
  await vi.advanceTimersByTimeAsync(1);
  expect(ready).toHaveBeenCalledOnce();
});

it.each(["pointerdown", "keydown"])("fetches the rest on %s without releasing the sidebar", async (event) => {
  const { deferMainRestCatalog, isFirstScreenGateOpen } = await import("./first-screen-gate");
  const ready = vi.fn();
  void deferMainRestCatalog()!.then(ready);
  window.dispatchEvent(new Event(event));
  await Promise.resolve();
  expect(ready).toHaveBeenCalledOnce();
  expect(isFirstScreenGateOpen()).toBe(false);
  expect(vi.getTimerCount()).toBe(0);
});

it("defers under a reverse-proxy subpath", async () => {
  const base = document.createElement("base");
  base.href = "/prefix/";
  document.head.append(base);
  history.replaceState(null, "", "/prefix/persona");
  try {
    const { deferMainRestCatalog, openRestCatalogGate } = await import("./first-screen-gate");
    expect(deferMainRestCatalog()).toBeInstanceOf(Promise);
    openRestCatalogGate();
  } finally {
    base.remove();
  }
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
