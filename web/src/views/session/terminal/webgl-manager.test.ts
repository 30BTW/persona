// @vitest-environment jsdom
import type { Terminal } from "@xterm/xterm";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const gpu = vi.hoisted(() => ({
  fail: "" as "" | "unavailable" | "partial",
  addons: [] as {
    canvas?: HTMLCanvasElement;
    dispose: () => void;
    reportLoss: () => void;
  }[],
}));

vi.mock("@xterm/addon-webgl", () => ({
  WebglAddon: class {
    canvas?: HTMLCanvasElement;
    dispose = vi.fn(() => this.canvas?.remove());
    private loss?: () => void;

    constructor() {
      gpu.addons.push(this);
    }

    onContextLoss(callback: () => void) {
      this.loss = callback;
      return { dispose: () => { this.loss = undefined; } };
    }

    activate(term: Terminal) {
      this.canvas = document.createElement("canvas");
      if (!this.canvas.getContext("webgl2")) throw new Error("WebGL unavailable");
      term.element!.querySelector(".xterm-screen")!.append(this.canvas);
      if (gpu.fail === "partial") throw new Error("WebGL initialization failed");
    }

    reportLoss() {
      this.loss?.();
    }
  },
}));

import { TerminalWebgl, WEBGL_BUDGET, type TerminalRendererState } from "./webgl-manager";

const WEBGL = { renderer: "webgl", rendererFellBack: false };
const DOM = { renderer: "standard", rendererFellBack: false };
const FALLBACK = { renderer: "standard", rendererFellBack: true };

function contextFor(canvas: HTMLCanvasElement) {
  let lost = false;
  const loseContext = vi.fn(() => {
    lost = true;
    canvas.dispatchEvent(new Event("webglcontextlost"));
  });
  return {
    loseContext,
    isContextLost: () => lost,
    getExtension: () => ({ loseContext }),
    getParameter: vi.fn(),
  };
}

const contexts = new Map<HTMLCanvasElement, ReturnType<typeof contextFor>>();
const managers: TerminalWebgl[] = [];

function open() {
  const host = document.body.appendChild(document.createElement("div"));
  const element = host.appendChild(document.createElement("div"));
  element.appendChild(document.createElement("div")).className = "xterm-screen";
  const repaint = vi.fn();
  const changed = vi.fn<(state: TerminalRendererState) => void>();
  const term = {
    element,
    rows: 24,
    refresh: repaint,
    loadAddon(addon: { activate: (term: unknown) => void }) { addon.activate(term); },
  } as unknown as Terminal;
  const manager = new TerminalWebgl(term, host, changed);
  managers.push(manager);
  return { manager, host, element, repaint, changed };
}

const currentContext = () => contexts.get(gpu.addons.at(-1)!.canvas!)!;
const settle = () => vi.dynamicImportSettled();

beforeEach(() => {
  vi.useFakeTimers();
  vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(function (this: HTMLCanvasElement, type: string) {
    if (type !== "webgl2" || gpu.fail === "unavailable") return null;
    if (!contexts.has(this)) contexts.set(this, contextFor(this));
    return contexts.get(this) as unknown as WebGLRenderingContext;
  });
});

afterEach(() => {
  for (const manager of managers.splice(0)) manager.dispose();
  document.body.replaceChildren();
  contexts.clear();
  gpu.addons.length = 0;
  gpu.fail = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("terminal WebGL surfaces", () => {
  it("evicts the least recently used renderer, explicitly releasing its context", async () => {
    const views = Array.from({ length: WEBGL_BUDGET }, open);
    await settle();
    expect(gpu.addons).toHaveLength(WEBGL_BUDGET);
    const oldest = contexts.get(gpu.addons[0].canvas!)!;
    const next = contexts.get(gpu.addons[1].canvas!)!;
    views[0].host.dispatchEvent(new Event("pointerdown"));

    const newView = open();
    await settle();

    expect(oldest.isContextLost()).toBe(false);
    expect(next.loseContext).toHaveBeenCalledOnce();
    expect(gpu.addons[1].dispose).toHaveBeenCalledOnce();
    expect(views[1].changed).toHaveBeenLastCalledWith(DOM);
    expect(newView.changed).toHaveBeenLastCalledWith(WEBGL);
    expect([...contexts.values()].filter((gl) => !gl.isContextLost())).toHaveLength(WEBGL_BUDGET);
  });

  it("hibernates under an inert ancestor, wakes with a fresh context and releases on disposal", async () => {
    const { manager, host, changed, repaint } = open();
    await settle();
    const first = currentContext();
    document.body.setAttribute("inert", "");
    await settle();
    document.body.removeAttribute("inert");
    expect(first.loseContext).toHaveBeenCalledOnce();
    expect(changed).toHaveBeenLastCalledWith(DOM);
    await settle();
    expect(changed).toHaveBeenLastCalledWith(WEBGL);
    expect(repaint).toHaveBeenLastCalledWith(0, 23);
    expect(gpu.addons).toHaveLength(2);
    expect(host.querySelectorAll("canvas")).toHaveLength(1);
    const latest = currentContext();
    manager.dispose();
    expect(latest.loseContext).toHaveBeenCalledOnce();
    expect(host.querySelector("canvas")).toBeNull();
  });

  it("wakes when a retained surface's styles settle after its attributes change", async () => {
    const { host, changed } = open();
    await settle();
    host.setAttribute("inert", "");
    await settle();
    expect(changed).toHaveBeenLastCalledWith(DOM);

    const getStyle = globalThis.getComputedStyle;
    let hidden = true;
    vi.spyOn(globalThis, "getComputedStyle").mockImplementation((element) => {
      if (element === host && hidden) return { visibility: "hidden" } as CSSStyleDeclaration;
      return getStyle(element);
    });
    host.removeAttribute("inert");
    await settle();
    await vi.advanceTimersByTimeAsync(100);
    expect(gpu.addons).toHaveLength(1);
    hidden = false;
    await vi.advanceTimersByTimeAsync(20);
    expect(changed).toHaveBeenLastCalledWith(WEBGL);
  });

  it("keeps the buffer's screen connected through a Full View host move", async () => {
    const { manager, element, changed } = open();
    await settle();
    const before = currentContext();
    const destination = document.body.appendChild(document.createElement("div"));
    manager.setPresented(false);
    expect(element.querySelector("canvas")).toBeNull();
    destination.append(element);
    manager.observeHost(destination);
    manager.setPresented(true);
    await settle();
    expect(destination.firstChild).toBe(element);
    expect(before.loseContext).toHaveBeenCalledOnce();
    expect(changed).toHaveBeenLastCalledWith(WEBGL);
    expect(destination.querySelector("canvas")).toBe(gpu.addons[1].canvas);
  });

  it("repaints on native context loss before reattaching", async () => {
    const { changed, repaint } = open();
    await settle();
    currentContext().loseContext();
    expect(changed).toHaveBeenLastCalledWith(DOM);
    expect(repaint).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(99);
    expect(gpu.addons).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(changed).toHaveBeenLastCalledWith(WEBGL);
    expect(gpu.addons).toHaveLength(2);
  });

  it("restores the device-pixel viewport when CSS pixels shrink the canvas", async () => {
    vi.stubGlobal("devicePixelRatio", 1.25);
    const { repaint } = open();
    await settle();
    const canvas = gpu.addons[0].canvas!;
    currentContext().getParameter.mockReturnValue(new Int32Array([0, 0, 125, 100]));
    canvas.style.width = "100px";
    canvas.style.height = "80px";
    canvas.width = 100;
    canvas.height = 80;
    await settle();
    expect([canvas.width, canvas.height]).toEqual([125, 100]);
    expect(repaint).toHaveBeenCalledTimes(2);
  });

  it.each([
    { kind: "null", viewport: null },
    { kind: "a short array", viewport: new Int32Array([0, 0, 125]) },
  ])("skips the canvas size correction when VIEWPORT is $kind", async ({ viewport }) => {
    vi.stubGlobal("devicePixelRatio", 1.25);
    const { repaint } = open();
    await settle();
    const canvas = gpu.addons[0].canvas!;
    const { getParameter } = currentContext();
    getParameter.mockReturnValue(viewport);
    canvas.style.width = "100px";
    canvas.style.height = "80px";
    canvas.width = 100;
    canvas.height = 80;
    await settle();
    expect(getParameter).toHaveBeenCalledOnce();
    expect([canvas.width, canvas.height]).toEqual([100, 80]);
    expect(repaint).toHaveBeenCalledOnce();
  });

  it("backs off twice for a loss notification, then leaves that instance on DOM", async () => {
    const { changed, host } = open();
    await settle();
    gpu.fail = "unavailable";
    gpu.addons[0].reportLoss();
    expect(changed).toHaveBeenLastCalledWith(DOM);
    await vi.advanceTimersByTimeAsync(100);
    expect(gpu.addons).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(199);
    expect(gpu.addons).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(1);
    expect(changed).toHaveBeenLastCalledWith(FALLBACK);
    gpu.fail = "";
    host.dispatchEvent(new Event("pointerdown"));
    await vi.advanceTimersByTimeAsync(1000);
    expect(gpu.addons).toHaveLength(3);
    const other = open();
    await settle();
    expect(other.changed).toHaveBeenLastCalledWith(WEBGL);
  });

  it("suspends pending recovery while hidden and stops after repeated early losses", async () => {
    const { changed, host } = open();
    await settle();
    currentContext().loseContext();
    host.hidden = true;
    await settle();
    await vi.advanceTimersByTimeAsync(1000);
    expect(gpu.addons).toHaveLength(1);
    host.hidden = false;
    await settle();
    await vi.advanceTimersByTimeAsync(100);
    currentContext().loseContext();
    await vi.advanceTimersByTimeAsync(200);
    currentContext().loseContext();
    await vi.advanceTimersByTimeAsync(1000);
    expect(gpu.addons).toHaveLength(3);
    expect(changed).toHaveBeenLastCalledWith(FALLBACK);
  });

  it("releases the canvas when addon activation fails after context creation", async () => {
    gpu.fail = "partial";
    const { host, changed } = open();
    await settle();
    expect(currentContext().loseContext).toHaveBeenCalledOnce();
    expect(gpu.addons[0].dispose).toHaveBeenCalledOnce();
    expect(host.querySelector("canvas")).toBeNull();
    expect(changed).toHaveBeenLastCalledWith(FALLBACK);
  });

  it("does not allocate a context after the terminal closes", async () => {
    const { manager } = open();
    manager.dispose();
    await settle();
    expect(gpu.addons).toHaveLength(0);
  });
});
