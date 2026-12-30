// @vitest-environment jsdom
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PageBoundary } from "./PageBoundary";

const reload = vi.hoisted(() => vi.fn());
vi.mock("../lib/chunk-recovery", async (importOriginal) => ({
  ...await importOriginal<typeof import("../lib/chunk-recovery")>(),
  reloadClearingShell: reload,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  reload.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PageBoundary first-screen stall recovery", () => {
  it("passes a plain page boundary through without an extra element", () => {
    act(() => {
      root.render(
        <PageBoundary page="/chat">
          <p>plain page</p>
        </PageBoundary>,
      );
    });

    expect(host.children).toHaveLength(1);
    expect(host.firstElementChild?.tagName).toBe("P");
    expect(host.firstElementChild?.textContent).toBe("plain page");
  });

  it("keeps the same page subtree mounted when the stall row appears", () => {
    let mounts = 0;
    let unmounts = 0;
    function PageContent() {
      useEffect(() => {
        mounts += 1;
        return () => { unmounts += 1; };
      }, []);
      return <div data-page-content>existing page state</div>;
    }
    const render = (stalledPhase: "ws_not_open" | null) => {
      act(() => {
        root.render(
          <PageBoundary page="/persona" stalledPhase={stalledPhase}>
            <PageContent />
          </PageBoundary>,
        );
      });
    };

    render(null);
    const content = host.querySelector("[data-page-content]");
    expect(content).not.toBeNull();
    expect(mounts).toBe(1);

    render("ws_not_open");

    expect(host.querySelector("[data-page-content]")).toBe(content);
    expect(mounts).toBe(1);
    expect(unmounts).toBe(0);
    expect(host.querySelector("[data-first-screen-stall]")?.getAttribute("data-phase")).toBe("ws_not_open");
    expect(host.textContent).toContain("existing page state");
  });

  it("keeps the page mounted and reloads only when the recovery button is pressed", () => {
    act(() => {
      root.render(
        <PageBoundary page="/persona" stalledPhase="ws_not_open">
          <div>existing page state</div>
        </PageBoundary>,
      );
    });

    expect(host.textContent).toContain("existing page state");
    const banner = host.querySelector("[data-first-screen-stall]");
    const button = banner?.querySelector("button");
    expect(banner?.getAttribute("data-phase")).toBe("ws_not_open");
    expect(reload).not.toHaveBeenCalled();

    act(() => button!.click());
    expect(reload).toHaveBeenCalledTimes(1);
  });
});
