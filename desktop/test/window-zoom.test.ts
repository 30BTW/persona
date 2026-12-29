import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import type { BrowserWindow, Input, KeyboardEvent, Menu, MenuItem, WebContents } from "electron";
import { JSONStore } from "../src/store.js";
import { WindowZoom } from "../src/window-zoom.js";
import { seeded } from "./seeded.js";

class Contents extends EventEmitter {
  factor = 1;
  mode = "default";
  destroyed = false;

  isDestroyed(): boolean { return this.destroyed; }
  destroy(emitEvent = true): void {
    this.destroyed = true;
    if (emitEvent) this.emit("destroyed");
  }
  getZoomFactor(): number {
    if (this.destroyed) throw new TypeError("Object has been destroyed");
    return this.factor;
  }
  setZoomFactor(factor: number): void {
    if (this.destroyed) throw new TypeError("Object has been destroyed");
    this.factor = factor;
  }
  setZoomMode(mode: string): void {
    if (this.destroyed) throw new TypeError("Object has been destroyed");
    this.mode = mode;
  }

  press(key: string, overrides: Partial<Input> = {}): boolean {
    let prevented = false;
    this.emit("before-input-event", { preventDefault: () => { prevented = true; } }, {
      type: "keyDown", key, control: true, ...overrides,
    });
    return prevented;
  }
}

for (const platform of ["win32", "linux"] as const) {
  test(`${platform} handles each zoom shortcut without a menu`, () => {
    const saved: number[] = [];
    const zoom = new WindowZoom(platform, async factor => { saved.push(factor); });
    const window = new Contents();
    zoom.attach(window);
    assert.equal(window.mode, "default");

    assert.equal(window.press("="), true);
    assert.equal(window.factor, 1.1);
    assert.equal(window.mode, "isolated");
    assert.equal(window.press("+", { shift: true }), true);
    assert.equal(window.factor, 1.25);
    assert.equal(window.press("-"), true);
    assert.equal(window.factor, 1.1);
    assert.equal(window.press("0"), true);
    assert.equal(window.factor, 1);
    assert.deepEqual(saved, [1.1, 1.25, 1.1, 1]);
  });
}

test("unrelated shortcuts, composing text and key-up events reach the page", () => {
  const window = new Contents();
  new WindowZoom("win32", async () => {}).attach(window);
  for (const modifier of [
    { control: false }, { alt: true }, { meta: true }, { isComposing: true }, { type: "keyUp" },
  ] as const) {
    assert.equal(window.press("=", modifier), false);
  }
  assert.equal(window.press("0", { shift: true }), false);
  assert.equal(window.press("-", { shift: true }), false);
  assert.equal(window.press("v"), false);
  assert.equal(window.factor, 1);
});

test("macOS retains Electron's own zoom mode and shortcut handling", () => {
  const window = new Contents();
  const zoom = new WindowZoom("darwin", async () => {});
  zoom.restore(2);
  zoom.attach(window);
  assert.equal(window.mode, "default");
  assert.equal(window.press("="), false);
  assert.equal(window.factor, 1);
});

test("invalid saved values fall back to actual size and repeated shortcuts stop at Chromium limits", async () => {
  for (const invalid of [undefined, "2", NaN, Infinity, 0.1, 6]) {
    const window = new Contents();
    const zoom = new WindowZoom("linux", async () => {});
    zoom.restore(invalid);
    zoom.attach(window);
    assert.equal(window.factor, 1);
  }
  const window = new Contents();
  let saves = 0;
  const zoom = new WindowZoom("win32", async () => { saves++; throw new Error("synthetic write failure"); });
  zoom.restore(4);
  zoom.attach(window);
  assert.equal(window.press("=", { isAutoRepeat: true }), true);
  assert.equal(window.press("=", { isAutoRepeat: true }), true);
  assert.equal(window.factor, 5);
  assert.equal(saves, 1);

  const minimum = new Contents();
  const otherZoom = new WindowZoom("win32", async () => { saves++; });
  otherZoom.restore(0.25);
  otherZoom.attach(minimum);
  assert.equal(minimum.press("-", { isAutoRepeat: true }), true);
  assert.equal(minimum.factor, 0.25);
  assert.equal(saves, 1);

  await Promise.resolve();
  assert.equal(window.press("0"), true);
  assert.equal(window.factor, 1);
  assert.equal(saves, 2);
});

test("a profile without the desktop preference keeps its Electron zoom until the first change", () => {
  const saved: number[] = [];
  const window = new Contents();
  window.factor = Math.sqrt(1.2);
  const zoom = new WindowZoom("win32", async factor => { saved.push(factor); });
  zoom.restore(undefined);
  zoom.attach(window);
  window.emit("did-navigate");
  assert.equal(window.factor, Math.sqrt(1.2));
  assert.equal(window.mode, "default");
  assert.deepEqual(saved, []);
  window.press("=");
  assert.equal(window.factor, 1.25);
  assert.equal(window.mode, "isolated");
  assert.deepEqual(saved, [1.25]);
});

test("a window created before state restoration receives the saved zoom unless it was already changed", () => {
  const window = new Contents();
  const zoom = new WindowZoom("win32", async () => {});
  zoom.attach(window);
  zoom.restore(1.5);
  assert.equal(window.mode, "isolated");
  assert.equal(window.factor, 1.5);

  const earlyWindow = new Contents();
  const earlyZoom = new WindowZoom("win32", async () => {});
  earlyZoom.attach(earlyWindow);
  earlyWindow.press("=");
  earlyZoom.restore(1.5);
  assert.equal(earlyWindow.mode, "isolated");
  assert.equal(earlyWindow.factor, 1.1);
});

test("zoom survives navigation, replacement windows and reopening the same state", async t => {
  const directory = await mkdtemp(join(tmpdir(), "persona-window-zoom-"));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const store = JSONStore.inUserData(directory);
  const hub = "https://example.com/";
  await store.update({ hub });
  let writes = 0;
  const zoom = new WindowZoom("win32", factor => {
    writes++;
    return store.update({ zoomFactor: factor });
  });
  const main = new Contents();
  const setup = new Contents();
  zoom.attach(main);
  zoom.attach(setup);
  main.press("=");
  setup.press("+");
  assert.equal(main.factor, 1.25);
  assert.equal(setup.factor, 1.25);

  main.factor = 1;
  main.emit("did-navigate");
  assert.equal(main.factor, 1.25);
  main.emit("destroyed");
  const replacement = new Contents();
  zoom.attach(replacement);
  assert.equal(replacement.factor, 1.25);
  replacement.press("-");
  assert.equal(main.factor, 1.25);
  assert.equal(setup.factor, 1.1);

  const saving = zoom.pendingSave();
  assert.ok(saving, "the last zoom write must remain available to the quit handler");
  await saving;
  assert.equal(zoom.pendingSave(), undefined);
  assert.equal(writes, 3);
  const saved = await store.read<{ hub: string; zoomFactor: number }>();
  assert.deepEqual(saved, { hub, zoomFactor: 1.1 });
  const restarted = new WindowZoom("win32", async () => {});
  restarted.restore(saved?.zoomFactor);
  const reopened = new Contents();
  restarted.attach(reopened);
  assert.equal(reopened.factor, 1.1);
});

test("destroyed windows are pruned safely, duplicate attach is idempotent, and menu clicks ignore destroyed windows", async () => {
  const saved: number[] = [];
  const zoom = new WindowZoom("linux", async factor => { saved.push(factor); });

  // Already-destroyed contents must not be registered or called.
  const deadBeforeAttach = new Contents();
  deadBeforeAttach.destroy(false);
  zoom.restore(1.5);
  assert.doesNotThrow(() => zoom.attach(deadBeforeAttach));

  const stale = new Contents();
  const live = new Contents();
  zoom.attach(stale);
  zoom.attach(live);
  // Attaching the same live contents twice must not register duplicate key listeners.
  zoom.attach(live);
  assert.equal(live.factor, 1.5);

  // Simulate a window destroyed before its "destroyed" event fires.
  stale.destroy(false);
  assert.equal(live.press("="), true);
  assert.equal(live.factor, 1.75, "single shortcut must advance only one zoom step and not abort on stale window");
  assert.deepEqual(saved, [1.75]);

  // Menu click against a destroyed BrowserWindow must not throw when accessing window.webContents.
  let nativeClicks = 0;
  const item = {
    role: "zoomIn",
    click: () => { nativeClicks++; },
  } as unknown as MenuItem;
  const menu = { items: [{ submenu: { items: [item] } }] } as unknown as Menu;
  zoom.connectMenu(menu);

  const destroyedWindow = {
    isDestroyed: () => true,
    get webContents(): WebContents { throw new TypeError("Object has been destroyed"); },
  } as unknown as BrowserWindow;
  const invokeClick = item.click as unknown as (event: KeyboardEvent, window: BrowserWindow | null, contents: WebContents | null) => void;
  assert.doesNotThrow(() => invokeClick({} as KeyboardEvent, destroyedWindow, null));
  assert.equal(nativeClicks, 1);

  // Menu click targeting a destroyed WebContents still in the map must prune it without throwing or falling back.
  const closing = new Contents();
  zoom.attach(closing);
  closing.destroy(false);
  assert.doesNotThrow(() => invokeClick({} as KeyboardEvent, null, closing as unknown as WebContents));
  assert.equal(nativeClicks, 1);
  await zoom.pendingSave();
});

test("out-of-order and failing saves keep pendingSave active until every in-flight write settles", async () => {
  const settles: Array<(ok?: boolean) => void> = [];
  const started: number[] = [];
  let inFlight = 0;

  const zoom = new WindowZoom("win32", factor => {
    started.push(factor);
    if (factor === 1.5) throw new Error("sync write failure");
    inFlight++;
    return new Promise<void>((resolve, reject) => {
      settles.push((ok = true) => {
        inFlight--;
        if (ok) resolve();
        else reject(new Error("async write failure"));
      });
    });
  });

  const window = new Contents();
  zoom.attach(window);
  window.press("="); // 1.1 (slow write #1)
  window.press("="); // 1.25 (fast write #2)
  window.press("="); // 1.5 (sync throw must not break live zoom or clear pendingSave)
  assert.equal(window.factor, 1.5);
  assert.deepEqual(started, [1.1, 1.25, 1.5]);

  const pending = zoom.pendingSave();
  assert.ok(pending);

  let drained = false;
  void pending.then(() => { drained = true; });

  // Write #2 finishes BEFORE write #1: pendingSave must remain active until write #1 settles too.
  settles[1]!();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(inFlight, 1);
  assert.equal(drained, false, "pendingSave must not resolve while an earlier write is still in flight");
  assert.ok(zoom.pendingSave(), "pendingSave must stay defined while an earlier write is still in flight");

  // Completing write #1 finally resolves pendingSave and clears it.
  settles[0]!(false);
  await pending;
  assert.equal(inFlight, 0);
  assert.equal(drained, true);
  assert.equal(zoom.pendingSave(), undefined);
});

test("seeded interleavings preserve pendingSave across out-of-order completions and isolate destroyed windows", async () => {
  const keys = ["=", "-", "0"] as const;
  for (let seed = 1; seed <= 50; seed++) {
    const next = seeded(seed);
    const activeWrites: Array<{ factor: number; settle: (ok: boolean) => void }> = [];
    let lastAttempted: number | undefined;

    const zoom = new WindowZoom("linux", factor => {
      lastAttempted = factor;
      if (next(10) === 0) throw new Error("sync disk error");
      return new Promise<void>((resolve, reject) => {
        const entry = {
          factor,
          settle: (ok: boolean) => {
            if (ok) resolve();
            else reject(new Error("disk error"));
          },
        };
        activeWrites.push(entry);
      });
    });

    const windows: Contents[] = [];
    const liveWindows = () => windows.filter(w => !w.destroyed);

    for (let step = 0; step < 30; step++) {
      const action = next(6);
      if (action === 0 || liveWindows().length === 0) {
        const w = new Contents();
        if (next(5) === 0) w.destroy(false);
        windows.push(w);
        zoom.attach(w);
        if (next(3) === 0) zoom.attach(w);
      } else if (action === 1) {
        const w = liveWindows()[next(liveWindows().length)]!;
        w.destroy(next(2) === 0);
      } else if (action === 2) {
        const w = liveWindows()[next(liveWindows().length)]!;
        w.press(keys[next(keys.length)]!);
      } else if (action === 3) {
        const w = liveWindows()[next(liveWindows().length)]!;
        w.factor = 1;
        w.emit("did-navigate");
      } else if (action === 4) {
        zoom.restore([0.5, 1, 1.5, 2][next(4)]);
      } else if (activeWrites.length > 0) {
        const idx = next(activeWrites.length);
        const [picked] = activeWrites.splice(idx, 1);
        picked!.settle(next(4) !== 0);
        await Promise.resolve();
        await Promise.resolve();
      }
      if (activeWrites.length > 0) {
        assert.ok(zoom.pendingSave(), `seed ${seed} step ${step}: pendingSave cleared while ${activeWrites.length} writes remain in flight`);
      }
    }

    const pending = zoom.pendingSave();
    let drained = false;
    if (pending) void pending.then(() => { drained = true; });
    while (activeWrites.length > 0) {
      assert.equal(drained, false, `seed ${seed}: pendingSave resolved with ${activeWrites.length} writes still active`);
      const idx = next(activeWrites.length);
      const [picked] = activeWrites.splice(idx, 1);
      picked!.settle(next(3) !== 0);
      await Promise.resolve();
    }
    if (pending) await pending;
    assert.equal(zoom.pendingSave(), undefined, `seed ${seed}: pendingSave leaked after drain`);

    const alive = liveWindows();
    if (lastAttempted !== undefined && alive.length > 0) {
      for (const w of alive) assert.equal(w.factor, lastAttempted, `seed ${seed}: live window diverged from latest zoom`);
    }
  }
});
