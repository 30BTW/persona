// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const controller = vi.hoisted(() => ({
  update: vi.fn(),
  dispose: vi.fn(),
  create: vi.fn(),
}));

vi.mock("../views/FirstScreenStallController", () => ({
  createFirstScreenController: controller.create,
}));

import { useFirstScreenStall } from "./use-first-screen-stall";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

function Harness({ enabled, routeKey }: { enabled: boolean; routeKey: string }) {
  useFirstScreenStall({ enabled, routeKey, routeReady: true, criticalDataReady: true });
  return <div>shell</div>;
}

beforeEach(() => {
  controller.update.mockReset();
  controller.dispose.mockReset();
  controller.create.mockReset();
  controller.create.mockReturnValue({ update: controller.update, dispose: controller.dispose });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("useFirstScreenStall", () => {
  it("creates the controller only inside the enabled Shell and disposes it when offline", async () => {
    await act(async () => {
      root.render(<Harness enabled={false} routeKey="/persona" />);
      await Promise.resolve();
    });
    expect(controller.create).not.toHaveBeenCalled();

    await act(async () => {
      root.render(<Harness enabled routeKey="/persona" />);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(controller.create).toHaveBeenCalledTimes(1);
    expect(controller.update).toHaveBeenCalledWith({
      routeKey: "/persona",
      routeReady: true,
      criticalDataReady: true,
    });

    act(() => root.render(<Harness enabled={false} routeKey="/persona" />));
    expect(controller.dispose).toHaveBeenCalledTimes(1);
  });
});
