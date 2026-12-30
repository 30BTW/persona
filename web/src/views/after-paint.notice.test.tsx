// @vitest-environment jsdom
import { act, Component, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// A fetch of the chunk while the network is gone or the Persona server was redeployed under the page: toggle a single
// hoisted mock mode instead of queuing overlapping vi.doUnmock/vi.doMock pairs across tests (in Vitest's mocker,
// concurrent resolveMocks() calls can drain pendingIds out of order when an async unmock overlaps the next doMock).
const { failed, noticeMode, unreachable } = vi.hoisted(() => {
  const failed = { n: 0 };
  const noticeMode: { current: "real" | "offline" | "crash" } = { current: "real" };
  const unreachable = () => {
    failed.n += 1;
    throw new TypeError("Failed to fetch dynamically imported module: https://persona.example/assets/ItemsLoadErrorNotice.js");
  };
  return { failed, noticeMode, unreachable };
});
vi.mock("./chat/ItemsLoadErrorNotice", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./chat/ItemsLoadErrorNotice")>();
  return {
    get ItemsLoadErrorNotice() {
      if (noticeMode.current === "offline") return unreachable();
      if (noticeMode.current === "crash") {
        return () => {
          throw new Error("a render crash");
        };
      }
      return actual.ItemsLoadErrorNotice;
    },
    get ItemsLoadErrorHint() {
      if (noticeMode.current === "offline") return unreachable();
      if (noticeMode.current === "crash") return () => null;
      return actual.ItemsLoadErrorHint;
    },
  };
});
function offline() {
  vi.resetModules();
  noticeMode.current = "offline";
}
function online() {
  vi.resetModules();
  noticeMode.current = "real";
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
const realTimeout = globalThis.setTimeout;
const settle = async (done: () => boolean = () => false) => {
  for (let i = 0; i < 40 && !done(); i++) await act(async () => { await new Promise((r) => realTimeout(r, 50)); });
};
const drawn = (id: string) => () => host.querySelector(`[data-testid=${id}]`) !== null;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.resetModules();
  noticeMode.current = "real";
  failed.n = 0;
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

describe("the items-load error notice and hint, prefetched after the first render", () => {
  it("draw in the same render with the network gone once preloadAfterPaint has fetched them", async () => {
    const parts = await import("./after-paint");
    await parts.preloadAfterPaint();
    expect(parts.loadErrorReady()).toBe(true);
    offline();
    act(() =>
      root.render(
        <Shell>
          <parts.ItemsLoadErrorNotice error="The server did not answer" onRetry={() => {}} />
          <parts.ItemsLoadErrorHint canCompose error="The server did not answer" onRetry={() => {}} />
        </Shell>,
      ),
    );
    expect(host.querySelector("[data-testid=chat-items-load-error]")?.textContent).toContain("The server did not answer");
    expect(host.querySelector("[data-testid=chat-items-load-hint]")).not.toBeNull();
    expect(failed.n).toBe(0);
  });

  it("without the prefetch, offline: draw nothing in their place, keep the shell up, and come once back online", async () => {
    offline();
    const parts = await import("./after-paint");
    await act(async () => {
      root.render(
        <Shell>
          <div data-testid="chat" />
          <parts.ItemsLoadErrorNotice error="The server did not answer" onRetry={() => {}} />
        </Shell>,
      );
    });
    await settle(() => failed.n > 0);
    expect(failed.n).toBeGreaterThan(0);
    expect(host.querySelector("[data-testid=shell-down]")).toBeNull();
    expect(host.querySelector("[data-testid=chat]")).not.toBeNull();
    expect(host.querySelector("[data-testid=chat-items-load-error]")).toBeNull();

    online();
    await act(async () => { window.dispatchEvent(new Event("online")); });
    await settle(drawn("chat-items-load-error"));
    expect(host.querySelector("[data-testid=chat-items-load-error]")?.textContent).toContain("The server did not answer");
    expect(host.querySelector("[data-testid=shell-down]")).toBeNull();
  });

  it("ask again on their own a while later when no online event comes (a redeployed server)", async () => {
    // only the part's own wait is held back; React's and the module loader's timers run as usual
    const retryMs = (await import("./after-paint")).RETRY_MS;
    const waits: (() => void)[] = [];
    vi.spyOn(globalThis, "setTimeout").mockImplementation(((run: () => void, ms?: number, ...rest: unknown[]) => {
      if (ms === retryMs) {
        waits.push(run);
        return 0 as unknown as ReturnType<typeof setTimeout>;
      }
      return realTimeout(run, ms, ...rest);
    }) as typeof setTimeout);
    offline();
    const parts = await import("./after-paint");
    await act(async () => {
      root.render(
        <Shell>
          <parts.ItemsLoadErrorNotice error="The server did not answer" onRetry={() => {}} />
        </Shell>,
      );
    });
    await settle(() => failed.n > 0);
    expect(host.querySelector("[data-testid=chat-items-load-error]")).toBeNull();
    expect(waits).toHaveLength(1);
    online();
    await act(async () => waits[0]());
    await settle(drawn("chat-items-load-error"));
    expect(host.querySelector("[data-testid=chat-items-load-error]")).not.toBeNull();
  });

  it("draw the updating notice they are given in their place without their own chunk, as the notice does", async () => {
    offline();
    const parts = await import("./after-paint");
    act(() =>
      root.render(
        <Shell>
          <parts.ItemsLoadErrorNotice error="refused" onRetry={() => {}} updating={<div data-testid="updating" />} />
          <parts.ItemsLoadErrorHint canCompose error="refused" onRetry={() => {}} updating={<div data-testid="updating-hint" />} />
        </Shell>,
      ),
    );
    expect(host.querySelector("[data-testid=updating]")).not.toBeNull();
    expect(host.querySelector("[data-testid=updating-hint]")).not.toBeNull();
    expect(failed.n).toBe(0);
  });

  it("let any other error go on to the shell's boundary, as before the move", async () => {
    noticeMode.current = "crash";
    const parts = await import("./after-paint");
    await parts.preloadAfterPaint();
    act(() =>
      root.render(
        <Shell>
          <parts.ItemsLoadErrorNotice error="" onRetry={() => {}} />
        </Shell>,
      ),
    );
    expect(host.querySelector("[data-testid=shell-down]")).not.toBeNull();
  });

  it("a prefetch that failed is asked again once the browser is back online", async () => {
    offline();
    const parts = await import("./after-paint");
    await expect(parts.preloadAfterPaint()).rejects.toThrow();
    expect(parts.loadErrorReady()).toBe(false);
    online();
    await act(async () => { window.dispatchEvent(new Event("online")); });
    await settle(() => parts.loadErrorReady());
    expect(parts.loadErrorReady()).toBe(true);
  });

  it("stop waiting when they unmount while their chunk cannot be had, and report the failure once a page", async () => {
    offline();
    // after the reset, so it is the instance after-paint.tsx imports
    const reports = await import("../lib/error-hook");
    const report = vi.spyOn(reports, "reportBoundary").mockImplementation(() => {});
    const cleared = vi.spyOn(globalThis, "clearTimeout");
    const removed = vi.spyOn(window, "removeEventListener");
    const added = vi.spyOn(window, "addEventListener");
    const parts = await import("./after-paint");
    await act(async () => {
      root.render(
        <Shell>
          <parts.ItemsLoadErrorNotice error="The server did not answer" onRetry={() => {}} />
          <parts.ItemsLoadErrorHint canCompose error="The server did not answer" onRetry={() => {}} />
        </Shell>,
      );
    });
    await settle(() => report.mock.calls.length > 0);
    expect(report).toHaveBeenCalledTimes(1);
    // the boundaries' own waits: an "online" listener without { once } (the prefetch's retry uses { once: true })
    const waits = () => added.mock.calls.filter(([type, , opts]) => type === "online" && !opts).map(([, f]) => f);
    expect(waits().length).toBeGreaterThan(0);
    act(() => root.render(<Shell><div /></Shell>));
    expect(cleared).toHaveBeenCalled();
    const gone = new Set(removed.mock.calls.filter(([type]) => type === "online").map(([, f]) => f));
    expect(waits().every((f) => gone.has(f))).toBe(true);
  });

  it("with Data Saver's `notice`, load only the notice and its hint", async () => {
    const parts = await import("./after-paint");
    await parts.preloadAfterPaint("notice");
    expect(parts.loadErrorReady()).toBe(true);
    expect(parts.SplitDropZones.ready()).toBe(false);
  });

  // the second failed try asks the server about the file the error names (lib/chunk-recovery.ts staleBuild, real here)
  async function failTwice(answer: () => Promise<Response>) {
    const reloads: unknown[] = [];
    const heads: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "HEAD") heads.push(String(url));
      return answer();
    }));
    const realTimeout = globalThis.setTimeout;
    const retryMs = (await import("./after-paint")).RETRY_MS;
    const waits: (() => void)[] = [];
    vi.spyOn(globalThis, "setTimeout").mockImplementation(((run: () => void, ms?: number, ...rest: unknown[]) => {
      if (ms === retryMs) {
        waits.push(run);
        return 0 as unknown as ReturnType<typeof setTimeout>;
      }
      return realTimeout(run, ms, ...rest);
    }) as typeof setTimeout);
    offline();
    vi.doMock("../lib/chunk-recovery", async (orig) => ({
      ...(await orig<typeof import("../lib/chunk-recovery")>()),
      reloadForStaleChunk: (error: unknown) => (reloads.push(error), true),
    }));
    const parts = await import("./after-paint");
    await act(async () => { root.render(<Shell><parts.ItemsLoadErrorNotice error="The server did not answer" onRetry={() => {}} /></Shell>); });
    await settle(() => waits.length > 0);
    expect(heads).toEqual([]);
    await act(async () => waits[0]());
    await settle(() => waits.length > 1);
    await settle(() => heads.length > 0 && (reloads.length > 0 || waits.length > 1));
    return { reloads, heads, waits };
  }

  it("reload the page once when the second try fails and the server says the file is gone (a redeploy)", async () => {
    const { reloads, heads } = await failTwice(async () => new Response(null, { status: 404 }));
    await settle(() => reloads.length > 0);
    expect(heads).toHaveLength(1);
    expect(heads[0]).toContain("/assets/ItemsLoadErrorNotice.js");
    expect(reloads).toHaveLength(1);
    expect(host.querySelector("[data-testid=shell-down]")).toBeNull();
    vi.unstubAllGlobals();
  });

  it("keep waiting, with no reload, when the second try fails and the server cannot be reached", async () => {
    const { reloads, heads, waits } = await failTwice(async () => { throw new TypeError("Failed to fetch"); });
    await settle(() => false);
    expect(heads).toHaveLength(1);
    expect(reloads).toEqual([]);
    expect(waits.length).toBeGreaterThan(1);
    expect(host.querySelector("[data-testid=shell-down]")).toBeNull();
    vi.unstubAllGlobals();
  });
});
