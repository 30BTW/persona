import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import test from "node:test";
import type { BaseWindow } from "electron";

const STUB_KEY = "__personaDesktopTrayStub";
let stubSeq = 0;

interface FakeTrayInstance {
  destroyed: boolean;
  toolTip: string;
  menus: unknown[];
  isDestroyed(): boolean;
  setToolTip(tip: string): void;
  setContextMenu(menu: unknown): void;
  destroy(): void;
  on(event: string, listener: (...args: unknown[]) => void): this;
  emit(event: string, ...args: unknown[]): boolean;
}

interface StubState {
  app: EventEmitter;
  trays: FakeTrayInstance[];
  builtTemplates: unknown[];
}

async function loadTrayWithStubs(t: test.TestContext) {
  const app = new EventEmitter();
  const trays: FakeTrayInstance[] = [];
  const builtTemplates: unknown[] = [];
  const state: StubState = { app, trays, builtTemplates };
  (globalThis as Record<string, unknown>)[STUB_KEY] = state;

  const caseId = ++stubSeq;
  const electronUrl = `virtual:electron-tray?case=${caseId}`;
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === "electron") return { url: electronUrl, shortCircuit: true };
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url === electronUrl) {
        return {
          format: "module",
          shortCircuit: true,
          source: `import { EventEmitter } from "node:events";
const s = globalThis[${JSON.stringify(STUB_KEY)}];
export const app = s.app;
export const nativeImage = { createFromPath: (p) => ({ path: p }) };
export const Menu = {
  buildFromTemplate: (tpl) => {
    s.builtTemplates.push(tpl);
    return { template: tpl };
  },
};
export class Tray extends EventEmitter {
  destroyed = false;
  toolTip = "";
  menus = [];
  constructor(_icon) {
    super();
    s.trays.push(this);
  }
  isDestroyed() { return this.destroyed; }
  setToolTip(tip) {
    if (this.destroyed) throw new TypeError("Object has been destroyed");
    this.toolTip = tip;
  }
  setContextMenu(menu) {
    if (this.destroyed) throw new TypeError("Object has been destroyed");
    this.menus.push(menu);
  }
  destroy() { this.destroyed = true; }
}`,
        };
      }
      return nextLoad(url, context);
    },
  });

  t.after(() => {
    hooks.deregister();
    delete (globalThis as Record<string, unknown>)[STUB_KEY];
  });

  const mod = await import(`../src/tray.js?case=${caseId}`) as typeof import("../src/tray.js");
  return { state, installTray: mod.installTray, closeToTray: mod.closeToTray };
}

test("installTray ignores late setUpdate and setLive updates after the tray is destroyed", async (t) => {
  const { state, installTray } = await loadTrayWithStubs(t);
  let opened = 0;
  let quitted = 0;
  const desktopTray = installTray(
    { open: "Open Persona", quit: "Quit Persona" },
    () => { opened += 1; },
    () => { quitted += 1; },
    () => {},
    () => {},
  );

  assert.equal(state.trays.length, 1);
  const fakeTray = state.trays[0]!;
  assert.equal(fakeTray.menus.length, 1);

  desktopTray.setUpdate([{ label: "Checking…" }]);
  desktopTray.setLive([{ label: "On a call", action: "mute" }]);
  assert.equal(fakeTray.menus.length, 3);
  fakeTray.emit("click");
  assert.equal(opened, 1);
  assert.equal(quitted, 0);

  // Simulate Electron tearing down the Tray on quit while late live.clear() / update / click callbacks fire.
  fakeTray.destroy();
  const menusBeforeDestroy = fakeTray.menus.length;
  const builtBeforeDestroy = state.builtTemplates.length;
  assert.doesNotThrow(() => desktopTray.setUpdate([]));
  assert.doesNotThrow(() => desktopTray.setLive([]));
  fakeTray.emit("click");
  assert.equal(opened, 1);
  assert.equal(fakeTray.menus.length, menusBeforeDestroy);
  assert.equal(state.builtTemplates.length, builtBeforeDestroy);
});

test("closeToTray does not leak app activate listeners when given an already-destroyed window", async (t) => {
  const { state, closeToTray } = await loadTrayWithStubs(t);
  const win = Object.assign(new EventEmitter(), {
    destroyed: true,
    visible: false,
    minimized: false,
    isDestroyed() { return this.destroyed; },
    isVisible() { return this.visible; },
    isMinimized() { return this.minimized; },
    hide() { this.visible = false; },
    show() { this.visible = true; },
  });

  closeToTray(win as unknown as BaseWindow, () => false);
  assert.equal(state.app.listenerCount("activate"), 0, "destroyed window must not attach orphaned app activate listener");
  assert.equal(win.listenerCount("close"), 0, "destroyed window must not attach close listener");
});

test("closeToTray hides on non-quit close, allows close on quit, and detaches activate listener when closed", async (t) => {
  const { state, closeToTray } = await loadTrayWithStubs(t);
  let isQuitting = false;
  let hides = 0;
  let shows = 0;
  const win = Object.assign(new EventEmitter(), {
    destroyed: false,
    visible: true,
    minimized: false,
    isDestroyed() { return this.destroyed; },
    isVisible() { return this.visible; },
    isMinimized() { return this.minimized; },
    hide() { this.visible = false; hides += 1; },
    show() { this.visible = true; shows += 1; },
  });

  closeToTray(win as unknown as BaseWindow, () => isQuitting);

  let prevented = false;
  win.emit("close", { preventDefault() { prevented = true; } });
  assert.equal(prevented, true);
  assert.equal(hides, 1);

  if (process.platform === "darwin") {
    state.app.emit("activate");
    assert.equal(shows, 1);
  }

  isQuitting = true;
  prevented = false;
  win.emit("close", { preventDefault() { prevented = true; } });
  assert.equal(prevented, false);

  win.destroyed = true;
  win.emit("closed");
  assert.equal(state.app.listenerCount("activate"), 0);
});
