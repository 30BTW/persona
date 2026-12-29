// @vitest-environment jsdom
// A SidebarSpaces chunk that fails to load offline after a deploy must not bubble to PageBoundary ("This page didn't
// load") and take the shell down (#48635).
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const failed = vi.hoisted(() => ({ loads: 0 }));
vi.mock("./SidebarSpaces", () => {
  failed.loads++;
  return Promise.reject(new TypeError("Failed to fetch dynamically imported module: /assets/SidebarSpaces-BfaQ4oYW.js"));
});
const reported = vi.hoisted(() => [] as string[]);
vi.mock("../lib/error-hook", async (load) => ({
  ...(await load<typeof import("../lib/error-hook")>()),
  reportBoundary: (_e: unknown, where: string) => reported.push(where),
}));
import { PageBoundary } from "./PageBoundary";
import { SidebarSpacesSlot } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

it("draws nothing and keeps the shell alive when the SidebarSpaces chunk cannot load", async () => {
  vi.spyOn(console, "error").mockImplementation(() => {});
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  const noopReg = () => () => {};
  const noopHover = () => {};
  const noopGo = () => () => {};
  await act(async () => {
    root.render(
      <PageBoundary page="shell">
        <div>
          <span data-testid="sibling">Chats</span>
          <SidebarSpacesSlot route={{ name: "persona" }} reg={noopReg} hover={noopHover} activeKey="persona" go={noopGo} />
        </div>
      </PageBoundary>,
    );
  });
  for (let i = 0; i < 100 && !reported.length; i++) await act(async () => new Promise((r) => setTimeout(r, 5)));
  expect(reported).toEqual(["sidebar_spaces"]);
  expect(failed.loads).toBeGreaterThan(0);
  expect(host.querySelector('[data-testid="sibling"]')?.textContent).toBe("Chats");
  expect(host.querySelector('[role="alert"]')).toBeNull();
  act(() => root.unmount());
  host.remove();
});
