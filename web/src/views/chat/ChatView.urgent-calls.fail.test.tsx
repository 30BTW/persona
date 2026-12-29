// @vitest-environment jsdom
// When an assistant chat opens offline without the urgent-calls chunk cached, the dynamic import must not emit an
// unhandled promise rejection or replace the page with PageBoundary (#48635).
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});
const failed = vi.hoisted(() => ({ loads: 0 }));
vi.mock("../assistant/urgent-calls", () => {
  failed.loads++;
  return Promise.reject(new TypeError("Failed to fetch dynamically imported module: /assets/urgent-calls-CEbYvPG-.js"));
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("../../lib/feed", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/feed")>(),
  loadFeed: () => Promise.resolve(),
  loadToday: () => Promise.resolve(),
  retainFeedConversation: () => () => {},
}));

const { t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { PageBoundary } = await import("../PageBoundary");
await (await import("../after-paint")).preloadAfterPaint();

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => {
  vi.restoreAllMocks();
});

it("handles a missing urgent-calls chunk without an unhandled rejection or PageBoundary takeover", async () => {
  const unhandled: unknown[] = [];
  const onUnhandled = (reason: unknown) => unhandled.push(reason);
  process.on("unhandledRejection", onUnhandled);
  vi.spyOn(console, "error").mockImplementation(() => {});
  vi.stubGlobal("fetch", vi.fn(() => Promise.reject(new TypeError("Failed to fetch"))));
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => {
      root.render(
        <PageBoundary page="/">
          <ChatView mid="m1" sid="main-1" assistant inPage />
        </PageBoundary>,
      );
    });
    await vi.waitFor(() => {
      expect(failed.loads).toBeGreaterThan(0);
      expect(host.querySelector('[data-testid="chat-items-load-error"]')).not.toBeNull();
    });
    // Flush microtasks so any unhandled rejection from the failed dynamic import would fire before assertions.
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(unhandled).toEqual([]);
    expect(host.querySelector(".session-workspace")).not.toBeNull();
    expect(host.textContent).not.toContain(t("pageboundary.chunk_title"));
    expect(host.textContent).not.toContain(t("pageboundary.error_title"));
  } finally {
    process.off("unhandledRejection", onUnhandled);
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  }
});
