import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  dismissSignInRequired,
  finishSignInPreservation,
  prepareSignInReload,
  preserveForSignInReload,
  registerSignInPreserver,
  resetSignInPreservationForTests,
  signInPreservationState,
  subscribeSignInPreservation,
} from "./sign-in-preservation";

beforeEach(() => {
  resetSignInPreservationForTests();
});

describe("sign-in reload preservation", () => {
  it("flushes every owner before checking stored work and defers reload when a draft remains", () => {
    const order: string[] = [];
    registerSignInPreserver({
      hasWork: () => { order.push("draft-work"); return false; },
    });
    registerSignInPreserver({
      flush: () => { order.push("composer-flush"); },
      hasWork: () => { order.push("composer-work"); return true; },
    });

    expect(preserveForSignInReload()).toBe(false);
    expect(order).toEqual(["composer-flush", "draft-work", "composer-work"]);
    expect(signInPreservationState()).toMatchObject({ required: true });
  });

  it("allows an immediate reload when no owner holds work", () => {
    const flush = vi.fn();
    registerSignInPreserver({ flush, hasWork: () => false });
    expect(preserveForSignInReload()).toBe(true);
    expect(flush).toHaveBeenCalledOnce();
    expect(signInPreservationState().required).toBe(false);
  });

  it("waits for asynchronous image writes before the explicit sign-in action continues", async () => {
    let finishWrite!: () => void;
    const write = new Promise<void>((resolve) => { finishWrite = resolve; });
    registerSignInPreserver({ hasWork: () => true, pending: () => write });

    expect(preserveForSignInReload()).toBe(false);
    expect(signInPreservationState().saving).toBe(true);
    let done = false;
    const finishing = finishSignInPreservation().then(() => { done = true; });
    await Promise.resolve();
    expect(done).toBe(false);
    finishWrite();
    await finishing;
    expect(signInPreservationState()).toMatchObject({ required: true, saving: false, persistenceFailed: false });
  });

  it("blocks the explicit reload when a durable image write reports failure", async () => {
    registerSignInPreserver({ hasWork: () => true, pending: async () => false });
    expect(preserveForSignInReload()).toBe(false);
    expect(await finishSignInPreservation()).toBe(false);
    expect(signInPreservationState()).toMatchObject({ required: true, persistenceFailed: true });
  });

  it("does not republish a required notice when recovery lands while writes are finishing", async () => {
    let finishWrite!: (ok: boolean) => void;
    registerSignInPreserver({ hasWork: () => true, pending: () => new Promise<boolean>((resolve) => { finishWrite = resolve; }) });
    preserveForSignInReload();
    const finishing = finishSignInPreservation();
    dismissSignInRequired();
    finishWrite(true);
    expect(await finishing).toBe(true);
    expect(signInPreservationState().required).toBe(false);
  });

  it("publishes notice changes and can be dismissed", () => {
    const listener = vi.fn();
    const unsubscribe = subscribeSignInPreservation(listener);
    registerSignInPreserver({ hasWork: () => true });
    preserveForSignInReload();
    expect(listener).toHaveBeenCalled();
    dismissSignInRequired();
    expect(signInPreservationState()).toMatchObject({ required: false, saving: false, persistenceFailed: false });
    unsubscribe();
  });

  it("still blocks reload when a concurrent preserveForSignInReload runs while a failing write is settling", async () => {
    let finishWrite!: (ok: boolean) => void;
    const write = new Promise<boolean>((resolve) => { finishWrite = resolve; });
    registerSignInPreserver({ hasWork: () => true, pending: () => write });

    expect(preserveForSignInReload()).toBe(false);
    const finishing = finishSignInPreservation();

    // Concurrent background 302 bumps generation without recovery.
    expect(preserveForSignInReload()).toBe(false);
    expect(signInPreservationState().required).toBe(true);

    finishWrite(false);
    expect(await finishing).toBe(false);
    expect(signInPreservationState()).toMatchObject({ required: true, saving: false, persistenceFailed: true });
  });

  it("waits for newly added pending work created during a concurrent preserveForSignInReload", async () => {
    let finishFirst!: (ok: boolean) => void;
    let finishSecond!: (ok: boolean) => void;
    const first = new Promise<boolean>((resolve) => { finishFirst = resolve; });
    const second = new Promise<boolean>((resolve) => { finishSecond = resolve; });
    let phase = 1;
    registerSignInPreserver({ hasWork: () => true, pending: () => (phase === 1 ? first : second) });

    expect(preserveForSignInReload()).toBe(false);
    const finishing = finishSignInPreservation();

    phase = 2;
    expect(preserveForSignInReload()).toBe(false);
    finishFirst(true);
    finishSecond(false);

    expect(await finishing).toBe(false);
    expect(signInPreservationState()).toMatchObject({ required: true, saving: false, persistenceFailed: true });
  });

  it("treats a synchronous preserver.flush() failure as writeFailed and blocks reload", async () => {
    let shouldThrow = true;
    registerSignInPreserver({
      flush: () => { if (shouldThrow) throw new Error("quota exceeded"); },
      hasWork: () => false,
    });

    expect(preserveForSignInReload()).toBe(false);
    expect(signInPreservationState()).toMatchObject({ required: true, persistenceFailed: true });
    expect(await finishSignInPreservation()).toBe(false);
    expect(signInPreservationState()).toMatchObject({ required: true, persistenceFailed: true });

    shouldThrow = false;
    expect(await finishSignInPreservation()).toBe(true);
    expect(signInPreservationState()).toMatchObject({ required: true, persistenceFailed: false });
  });

  it("prepareSignInReload runs flushAll once for both empty fast-path and deferred writes", async () => {
    const flush = vi.fn();
    let hasWork = false;
    let finishWrite!: (ok: boolean) => void;
    const write = new Promise<boolean>((resolve) => { finishWrite = resolve; });
    registerSignInPreserver({ flush, hasWork: () => hasWork, pending: () => (hasWork ? write : undefined) });

    expect(prepareSignInReload()).toBe("preserved");
    expect(flush).toHaveBeenCalledTimes(1);

    hasWork = true;
    const pendingOutcome = prepareSignInReload();
    expect(pendingOutcome).not.toBe("preserved");
    expect(flush).toHaveBeenCalledTimes(2);
    finishWrite(true);
    expect(await pendingOutcome).toBe("preserved");
    expect(flush).toHaveBeenCalledTimes(2);
  });
});
