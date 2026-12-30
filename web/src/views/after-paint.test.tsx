// @vitest-environment jsdom
import { act, Component, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const split = vi.hoisted(() => ({ calls: [] as unknown[][], routes: [] as unknown[] }));
vi.mock("../lib/split-stage", () => ({ splitWithTwoSessions: (...args: unknown[]) => split.calls.push(args) }));
vi.mock("../lib/router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../lib/router")>()),
  navigate: (to: unknown) => split.routes.push(to),
}));

// A fetch of the chunk while the network is gone or the Persona server was redeployed under the page: after
// vi.resetModules every load of SplitDropZones.tsx fails with the browser's error, and `failed` counts the tries.
// (Thrown from the factory itself, Vitest would wrap it in an error of its own.)
const failed = { n: 0 };
function offline() {
  vi.resetModules();
  const unreachable = () => {
    failed.n += 1;
    throw new TypeError("Failed to fetch dynamically imported module: https://persona.example/assets/after-paint.js");
  };
  vi.doMock("./SplitDropZones", () => ({
    get SplitDropZones() {
      return unreachable();
    },
  }));
}

// What stands for PageBoundary: the shell going down shows here.
class Shell extends Component<{ children: ReactNode }, { down: boolean }> {
  state = { down: false };
  static getDerivedStateFromError() {
    return { down: true };
  }
  render() {
    return this.state.down ? <div data-testid="shell-down" /> : this.props.children;
  }
}

// Loading the real module reads and transforms files, so this waits in real time, up to 2 s, for `done`.
const settle = async (done: () => boolean) => {
  for (let i = 0; i < 40 && !done(); i++) await act(async () => { await new Promise((r) => setTimeout(r, 50)); });
};
const zone = (where: string) => host.querySelector(`[data-chat-split-drop=${where}]`);

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.resetModules();
  vi.doUnmock("./SplitDropZones");
  failed.n = 0;
  split.calls = [];
  split.routes = [];
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  vi.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("the rare parts prefetched after the first paint", () => {
  it("draw the split drop zones in the same render with the network gone once preloadAfterPaint has fetched them", async () => {
    const parts = await import("./after-paint");
    await parts.preloadAfterPaint();
    offline();
    act(() => root.render(<Shell><parts.SplitDropZones mid="m1" sid="s1" onClose={() => {}} /></Shell>));
    expect(zone("right")).not.toBeNull();
    expect(zone("bottom")).not.toBeNull();
    expect(failed.n).toBe(0);
  });

  it("split the view with the dragged session when it is dropped on a zone, as before the move", async () => {
    const parts = await import("./after-paint");
    const drag = await import("../lib/split-drag");
    await parts.preloadAfterPaint();
    // what the browser carries from the drag's start to its drop (split-drag.ts clears its own copy as the drop begins)
    const carried = new Map<string, string>();
    const dataTransfer = { setData: (k: string, v: string) => void carried.set(k, v), getData: (k: string) => carried.get(k) ?? "", effectAllowed: "", dropEffect: "" };
    act(() => drag.startSplitDrag({ kind: "session", mid: "m2", sid: "s2" }, dataTransfer as unknown as DataTransfer));
    act(() => root.render(<Shell><parts.SplitDropZones mid="m1" sid="s1" onClose={() => {}} /></Shell>));
    const drop = Object.assign(new Event("drop", { bubbles: true, cancelable: true }), { dataTransfer });
    await act(async () => { zone("right")!.dispatchEvent(drop); });
    await settle(() => split.calls.length > 0);
    expect(split.calls).toEqual([[{ mid: "m1", sid: "s1" }, { mid: "m2", sid: "s2" }, "right"]]);
    expect(split.routes).toEqual([{ name: "split" }]);
    expect(drag.getActiveSplitDrag()).toBeNull();

    // Persona chats preserve assistant + title hints across the drop.
    split.calls = [];
    carried.clear();
    act(() => drag.startSplitDrag({ kind: "session", mid: "hub", sid: "chat-1", assistant: true, title: "Plan" }, dataTransfer as unknown as DataTransfer));
    const dropChat = Object.assign(new Event("drop", { bubbles: true, cancelable: true }), { dataTransfer });
    await act(async () => { zone("bottom")!.dispatchEvent(dropChat); });
    await settle(() => split.calls.length > 0);
    expect(split.calls).toEqual([[{ mid: "m1", sid: "s1" }, { mid: "hub", sid: "chat-1", assistant: true, title: "Plan" }, "bottom"]]);
  });

  it("keep the shell up and draw nothing, saying nothing, when their chunk cannot be had, and draw again on the next drag", async () => {
    offline();
    const parts = await import("./after-paint");
    const atoms = await import("../ui/atoms");
    const toast = vi.spyOn(atoms, "toast").mockImplementation(() => {});
    await act(async () => { root.render(<Shell><div data-testid="chat" /><parts.SplitDropZones mid="m1" sid="s1" onClose={() => {}} /></Shell>); });
    await settle(() => failed.n > 0);
    expect(failed.n).toBeGreaterThan(0);
    expect(host.querySelector("[data-testid=shell-down]")).toBeNull();
    expect(host.querySelector("[data-testid=chat]")).not.toBeNull();
    expect(zone("right")).toBeNull();
    // a drag is no request to open something: no notice (one at every drag would pile up)
    expect(toast).not.toHaveBeenCalled();

    // the drag ends, the network comes back, the next drag draws them
    act(() => root.render(<Shell><div data-testid="chat" /></Shell>));
    vi.resetModules();
    vi.doUnmock("./SplitDropZones");
    await act(async () => { root.render(<Shell><div data-testid="chat" /><parts.SplitDropZones mid="m1" sid="s1" onClose={() => {}} /></Shell>); });
    await settle(() => zone("right") !== null);
    expect(zone("right")).not.toBeNull();
  });
});
