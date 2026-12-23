// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  api: vi.fn(),
  toast: vi.fn(),
  refreshAssistant: vi.fn(() => Promise.resolve()),
}));

vi.mock("../../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../lib/api")>();
  return { ...actual, api: mocks.api };
});

vi.mock("../../../lib/store", () => ({
  useStore: (selector: (state: { readOnlySession: boolean }) => unknown) =>
    selector({ readOnlySession: false }),
  refreshAssistant: mocks.refreshAssistant,
}));

vi.mock("../../../ui/atoms", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../ui/atoms")>();
  return { ...actual, toast: mocks.toast };
});

import { initI18n } from "../../../i18n";
import { TimelineAssistantBehaviorSection } from "./BackgroundBehaviorSection";

interface Profile {
  manager: string;
  main_tasks_quiet: boolean;
  main_background_to_notifications: boolean;
  interject_background: boolean;
}

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (error: Error) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (error: Error) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function profile(manager: string, quiet: boolean): Profile {
  return {
    manager,
    main_tasks_quiet: quiet,
    main_background_to_notifications: true,
    interject_background: false,
  };
}

const flush = async () => {
  for (let i = 0; i < 5; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }
};

describe("TimelineAssistantBehaviorSection manager-switch write generations", () => {
  let host: HTMLDivElement;
  let root: Root;
  let puts: Map<string, Deferred<Profile>>;
  let bQuiet: boolean;

  beforeEach(async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    mocks.api.mockReset();
    mocks.toast.mockClear();
    puts = new Map();
    bQuiet = false;
    mocks.api.mockImplementation((_path: string, init?: { method?: string; headers?: HeadersInit }) => {
      const headers = new Headers(init?.headers);
      const manager = headers.get("X-Persona-Manager") ?? "";
      if (init?.method === "PUT") {
        const pending = deferred<Profile>();
        puts.set(manager, pending);
        return pending.promise;
      }
      return Promise.resolve(profile(manager, manager === "B" && bQuiet));
    });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    await initI18n("zh-Hans");
  });

  async function renderManager(managerId: string) {
    await act(async () => {
      root.render(
        <TimelineAssistantBehaviorSection managerId={managerId} assistantName={managerId} />,
      );
    });
    await flush();
  }

  function quietSwitch(): HTMLButtonElement {
    return host.querySelector<HTMLButtonElement>(
      '[data-testid="uil-tl-behavior-quiet-row"] button[role="switch"]',
    )!;
  }

  it("drops a late success and does not clear the new assistant's busy state", async () => {
    await renderManager("A");
    act(() => quietSwitch().click());
    expect(puts.has("A")).toBe(true);

    await renderManager("B");
    expect(host.querySelector('[data-assistant-manager="B"]')).not.toBeNull();
    expect(quietSwitch().disabled).toBe(false);
    expect(quietSwitch().getAttribute("aria-checked")).toBe("false");

    act(() => quietSwitch().click());
    expect(puts.has("B")).toBe(true);
    expect(quietSwitch().disabled).toBe(true);

    await act(async () => {
      puts.get("A")!.resolve(profile("A", true));
      await puts.get("A")!.promise;
    });
    await flush();
    expect(host.querySelector('[data-assistant-manager="B"]')).not.toBeNull();
    expect(quietSwitch().getAttribute("aria-checked")).toBe("true");
    expect(quietSwitch().disabled).toBe(true);
    expect(mocks.toast).not.toHaveBeenCalled();

    await act(async () => {
      puts.get("B")!.resolve(profile("B", true));
      await puts.get("B")!.promise;
    });
    await flush();
    expect(quietSwitch().disabled).toBe(false);
    expect(quietSwitch().getAttribute("aria-checked")).toBe("true");
  });

  it("drops a late failure without rolling back the new assistant or showing a toast", async () => {
    bQuiet = true;
    await renderManager("A");
    act(() => quietSwitch().click());
    expect(puts.has("A")).toBe(true);

    await renderManager("B");
    expect(quietSwitch().getAttribute("aria-checked")).toBe("true");

    await act(async () => {
      puts.get("A")!.reject(new Error("late failure"));
      try {
        await puts.get("A")!.promise;
      } catch {
        // The component handles the rejection; awaiting it here only settles the deferred.
      }
    });
    await flush();

    expect(host.querySelector('[data-assistant-manager="B"]')).not.toBeNull();
    expect(quietSwitch().getAttribute("aria-checked")).toBe("true");
    expect(quietSwitch().disabled).toBe(false);
    expect(mocks.toast).not.toHaveBeenCalled();
  });
});
