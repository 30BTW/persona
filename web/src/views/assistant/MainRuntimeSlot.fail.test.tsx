// @vitest-environment jsdom
// MainRuntimeSlot renders on `/` unconditionally; if its lazy MainRuntimeBadge chunk cannot be fetched offline,
// it must degrade to nothing instead of taking the page down to PageBoundary ("This page didn't load") (#48635).
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
const failed = vi.hoisted(() => ({ loads: 0 }));
vi.mock("./MainRuntimeBadge", () => {
  failed.loads++;
  return Promise.reject(new TypeError("Failed to fetch dynamically imported module: /assets/MainRuntimeBadge-x.js"));
});
const reported = vi.hoisted(() => [] as string[]);
vi.mock("../../lib/error-hook", async (load) => ({
  ...(await load<typeof import("../../lib/error-hook")>()),
  reportBoundary: (_e: unknown, where: string) => reported.push(where),
}));
import { PageBoundary } from "../PageBoundary";
import { MainRuntimeSlot } from "./MainRuntimeSlot";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

it("draws nothing and keeps the page alive when MainRuntimeBadge cannot load", async () => {
  vi.spyOn(console, "error").mockImplementation(() => {});
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  await act(async () => {
    root.render(
      <PageBoundary page="/">
        <div>
          <span data-testid="chat-body">Persona</span>
          <MainRuntimeSlot sid="main-1" />
        </div>
      </PageBoundary>,
    );
  });
  for (let i = 0; i < 100 && !reported.length; i++) await act(async () => new Promise((r) => setTimeout(r, 5)));
  expect(reported).toEqual(["overlay_boundary"]);
  expect(failed.loads).toBeGreaterThan(0);
  expect(host.querySelector('[data-testid="chat-body"]')?.textContent).toBe("Persona");
  expect(host.querySelector('[role="alert"]')).toBeNull();
  act(() => root.unmount());
  host.remove();
});
