// @vitest-environment jsdom
import { act, Suspense, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { Settings } from "./Settings";

const { profile, loadV2 } = vi.hoisted(() => ({
  profile: { settings_v2: undefined as boolean | undefined },
  loadV2: vi.fn(),
}));

vi.mock("../lib/store", () => ({
  useStore: (select: (state: { assistant: typeof profile }) => boolean) => select({ assistant: profile }),
}));
vi.mock("./SettingsLegacy", () => ({
  Settings: ({ onToggleSidebar }: { onToggleSidebar: () => void }) => <button onClick={onToggleSidebar}>Legacy Settings</button>,
  assistantFooter: vi.fn(),
  LauncherDetailDialog: vi.fn(),
}));
vi.mock("./settings-v2/SettingsV2Entry", () => {
  loadV2();
  return { default: ({ children }: { children: ReactNode }) => <div data-settings-v2>{children}</div> };
});

it("loads v2 only on opt-in and goes back to the legacy entry when disabled", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const host = document.createElement("div");
  const root = createRoot(host);
  const toggleSidebar = vi.fn();
  const render = () => act(async () => root.render(
    <Suspense fallback={null}><Settings onToggleSidebar={toggleSidebar} /></Suspense>,
  ));
  try {
    await render();
    expect(host.textContent).toBe("Legacy Settings");
    expect(loadV2).not.toHaveBeenCalled();

    profile.settings_v2 = false;
    await render();
    expect(host.textContent).toBe("Legacy Settings");
    expect(loadV2).not.toHaveBeenCalled();

    profile.settings_v2 = true;
    await render();
    await vi.waitFor(() => expect(host.querySelector("[data-settings-v2]")?.textContent).toBe("Legacy Settings"));
    expect(loadV2).toHaveBeenCalledOnce();
    act(() => host.querySelector("button")!.click());
    expect(toggleSidebar).toHaveBeenCalledOnce();

    profile.settings_v2 = false;
    await render();
    expect(host.textContent).toBe("Legacy Settings");
    expect(host.querySelector("[data-settings-v2]")).toBeNull();
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});
