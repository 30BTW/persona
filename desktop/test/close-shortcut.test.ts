import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { runInNewContext } from "node:vm";
import type { Input } from "electron";
import ts from "typescript";
import type { DesktopBridge } from "../../spec/desktop-bridge.js";
import { isMacCloseShortcut, MacCloseShortcut } from "../src/close-shortcut.js";

class FakeWebContents extends EventEmitter {
  destroyed = false;
  loadingMainFrame = false;
  sendError: Error | undefined;
  readonly sent: Array<{ channel: string; args: unknown[] }> = [];

  isDestroyed(): boolean { return this.destroyed; }
  isLoadingMainFrame(): boolean { return this.loadingMainFrame; }
  send(channel: string, ...args: unknown[]): void {
    if (this.destroyed) throw new TypeError("Object has been destroyed");
    if (this.sendError) throw this.sendError;
    this.sent.push({ channel, args });
  }

  press(overrides: Partial<Input> = {}): boolean {
    let prevented = false;
    this.emit("before-input-event", { preventDefault: () => { prevented = true; } }, {
      type: "keyDown",
      key: "w",
      code: "KeyW",
      meta: true,
      control: false,
      alt: false,
      shift: false,
      isComposing: false,
      isAutoRepeat: false,
      ...overrides,
    });
    return prevented;
  }
}

test("isMacCloseShortcut matches macOS Cmd+W across layouts and ignores other chords", () => {
  const base = { type: "keyDown", key: "w", code: "KeyW", meta: true, control: false, alt: false, shift: false, isComposing: false } as const;
  assert.equal(isMacCloseShortcut(base), true);
  assert.equal(isMacCloseShortcut({ ...base, key: "W" }), true);
  assert.equal(isMacCloseShortcut({ ...base, key: "w", code: "Comma" }), true, "Dvorak Cmd+W");
  assert.equal(isMacCloseShortcut({ ...base, key: "w", code: "KeyZ" }), true, "AZERTY Cmd+W");
  assert.equal(isMacCloseShortcut({ ...base, key: "ц", code: "KeyW" }), true, "non-Latin layout Cmd+W");

  assert.equal(isMacCloseShortcut({ ...base, key: ",", code: "KeyW" }), false, "Dvorak Cmd+, stays Settings");
  assert.equal(isMacCloseShortcut({ ...base, key: "z", code: "KeyW" }), false, "AZERTY Cmd+Z stays Undo");
  assert.equal(isMacCloseShortcut({ ...base, meta: false, control: true }), false, "Ctrl+W stays terminal");
  assert.equal(isMacCloseShortcut({ ...base, shift: true }), false);
  assert.equal(isMacCloseShortcut({ ...base, alt: true }), false);
  assert.equal(isMacCloseShortcut({ ...base, control: true }), false);
  assert.equal(isMacCloseShortcut({ ...base, isComposing: true }), false);
  assert.equal(isMacCloseShortcut({ ...base, type: "keyUp" }), false);
});

test("macOS Cmd+W asks renderer first: handled keeps window open, unhandled closes window", () => {
  const contents = new FakeWebContents();
  let closed = 0;
  const handle = new MacCloseShortcut("darwin", { timeoutMs: 200 }).attach({
    webContents: contents,
    canAskRenderer: () => true,
    closeWindow: () => { closed += 1; },
  });

  // First press: renderer closes side pane and replies true -> window stays open.
  assert.equal(contents.press(), true);
  assert.equal(contents.sent.length, 1);
  assert.equal(contents.sent[0]?.channel, "desktop:close-request");
  const firstId = contents.sent[0]?.args[0];
  assert.equal(typeof firstId, "number");
  handle.handleReply(firstId, true);
  assert.equal(closed, 0);

  // Second press: renderer has no side pane left and replies false -> window closes.
  assert.equal(contents.press(), true);
  assert.equal(contents.sent.length, 2);
  const secondId = contents.sent[1]?.args[0];
  assert.notEqual(secondId, firstId);
  handle.handleReply(secondId, false);
  assert.equal(closed, 1);

  handle.dispose();
});

test("macOS Cmd+W falls back to closing window on renderer timeout or render-process-gone", async () => {
  const contents = new FakeWebContents();
  let closed = 0;
  const handle = new MacCloseShortcut("darwin", { timeoutMs: 20 }).attach({
    webContents: contents,
    canAskRenderer: () => true,
    closeWindow: () => { closed += 1; },
  });

  assert.equal(contents.press(), true);
  assert.equal(closed, 0);
  await new Promise(resolve => setTimeout(resolve, 45));
  assert.equal(closed, 1, "unresponsive renderer times out and closes window");

  // render-process-gone while a request is pending closes the window immediately.
  assert.equal(contents.press(), true);
  handle.cancel(true);
  assert.equal(closed, 2);

  // Navigation / background switch cancels without closing an unrelated view.
  assert.equal(contents.press(), true);
  handle.cancel(false);
  await new Promise(resolve => setTimeout(resolve, 45));
  assert.equal(closed, 2);

  handle.dispose();
});

test("macOS Cmd+W suppresses auto-repeat, deduplicates in-flight requests, and rejects stale replies", () => {
  const contents = new FakeWebContents();
  let closed = 0;
  const handle = new MacCloseShortcut("darwin", { timeoutMs: 200 }).attach({
    webContents: contents,
    canAskRenderer: () => true,
    closeWindow: () => { closed += 1; },
  });

  assert.equal(contents.press({ isAutoRepeat: true }), true);
  assert.equal(contents.sent.length, 0, "auto-repeat never sends a close request");

  assert.equal(contents.press(), true);
  assert.equal(contents.press(), true, "overlapping press is swallowed while in-flight");
  assert.equal(contents.sent.length, 1);

  const id = contents.sent[0]?.args[0] as number;
  handle.handleReply(id + 1, false);
  handle.handleReply("bad", false);
  handle.handleReply(id, "nope");
  assert.equal(closed, 0, "stale or malformed replies are ignored");

  handle.handleReply(id, true);
  assert.equal(closed, 0);
  handle.dispose();
});

test("macOS Cmd+W leaves native close intact when ineligible or on non-macOS platforms", () => {
  const ineligible = new FakeWebContents();
  let canAsk = false;
  let closed = 0;
  const handle = new MacCloseShortcut("darwin", { timeoutMs: 50 }).attach({
    webContents: ineligible,
    canAskRenderer: () => canAsk,
    closeWindow: () => { closed += 1; },
  });
  assert.equal(ineligible.press(), false, "fallback / non-foreground view lets native close handle Cmd+W");
  assert.equal(ineligible.sent.length, 0);

  canAsk = true;
  ineligible.loadingMainFrame = true;
  assert.equal(ineligible.press(), false, "loading main frame lets native close handle Cmd+W");
  assert.equal(ineligible.sent.length, 0);

  ineligible.loadingMainFrame = false;
  ineligible.sendError = new Error("send failed");
  assert.equal(ineligible.press(), true);
  assert.equal(closed, 1, "send failure falls back to closing window");
  handle.dispose();

  for (const platform of ["win32", "linux"] as const) {
    const other = new FakeWebContents();
    const otherHandle = new MacCloseShortcut(platform).attach({
      webContents: other,
      canAskRenderer: () => true,
      closeWindow: () => { closed += 1; },
    });
    assert.equal(other.listenerCount("before-input-event"), 0);
    assert.equal(other.press(), false);
    otherHandle.dispose();
  }
});

test("preload onCloseRequest replies immediately when unregistered, forwards handled results, catches errors, and guards subframes", async () => {
  const source = await readFile(new URL("../../src/preload.cts", import.meta.url), "utf8");
  const { outputText } = ts.transpileModule(source, {
    fileName: "preload.cts",
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2023 },
  });

  const mountPreload = (isMainFrame: boolean) => {
    const sent: Array<{ channel: string; args: unknown[] }> = [];
    const ipcRenderer = Object.assign(new EventEmitter(), {
      send(channel: string, ...args: unknown[]) { sent.push({ channel, args }); },
      sendSync() { return undefined; },
    });
    let bridge: DesktopBridge | undefined;
    runInNewContext(outputText, {
      exports: {},
      process: { platform: "darwin", isMainFrame },
      require(name: string) {
        assert.equal(name, "electron");
        return {
          contextBridge: {
            exposeInMainWorld(key: string, value: DesktopBridge) {
              assert.equal(key, "personaDesktop");
              bridge = value;
            },
          },
          ipcRenderer,
        };
      },
    });
    return { bridge: bridge!, ipcRenderer, sent };
  };

  const main = mountPreload(true);
  assert.ok(main.bridge.onCloseRequest);

  // Older page / pre-mount with no listener: replies false immediately instead of waiting for timeout.
  main.ipcRenderer.emit("desktop:close-request", {}, 1);
  assert.deepEqual(main.sent.at(-1), { channel: "desktop:close-request-reply", args: [1, false] });

  // Active listener returning true keeps window open; returning false lets window close.
  let nextResult = true;
  const off1 = main.bridge.onCloseRequest(() => nextResult);
  main.ipcRenderer.emit("desktop:close-request", {}, 2);
  assert.deepEqual(main.sent.at(-1), { channel: "desktop:close-request-reply", args: [2, true] });

  nextResult = false;
  main.ipcRenderer.emit("desktop:close-request", {}, 3);
  assert.deepEqual(main.sent.at(-1), { channel: "desktop:close-request-reply", args: [3, false] });

  // A throwing listener safely replies false so Cmd+W never goes dead.
  const off2 = main.bridge.onCloseRequest(() => { throw new Error("boom"); });
  main.ipcRenderer.emit("desktop:close-request", {}, 4);
  assert.deepEqual(main.sent.at(-1), { channel: "desktop:close-request-reply", args: [4, false] });

  // Stale unsubscribe from off1 must not clobber off2; unsubscribing off2 restores immediate false reply.
  off1();
  const off3 = main.bridge.onCloseRequest(() => true);
  off2();
  main.ipcRenderer.emit("desktop:close-request", {}, 5);
  assert.deepEqual(main.sent.at(-1), { channel: "desktop:close-request-reply", args: [5, true] });
  off3();
  main.ipcRenderer.emit("desktop:close-request", {}, 6);
  assert.deepEqual(main.sent.at(-1), { channel: "desktop:close-request-reply", args: [6, false] });

  // Invalid requestIds are ignored.
  const countBefore = main.sent.length;
  main.ipcRenderer.emit("desktop:close-request", {}, 0);
  main.ipcRenderer.emit("desktop:close-request", {}, "bad");
  assert.equal(main.sent.length, countBefore);

  // Subframes never listen to close requests or register a handler.
  const sub = mountPreload(false);
  let subCalled = false;
  const offSub = sub.bridge.onCloseRequest?.(() => { subCalled = true; return true; });
  sub.ipcRenderer.emit("desktop:close-request", {}, 7);
  assert.equal(subCalled, false);
  assert.equal(sub.sent.filter(item => item.channel === "desktop:close-request-reply").length, 0);
  offSub?.();
});
