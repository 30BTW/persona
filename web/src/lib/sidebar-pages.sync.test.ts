// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { setPairedToken } from "./api";
import { adoptSidebarPrefs, getSidebarPrefs, setPageShown } from "./sidebar-pages";
import "./start-page";

const hubEvents = vi.hoisted(() => new Map<string, (msg: Record<string, unknown>) => void>());
vi.mock("./store", () => ({
  onHubEvent: (type: string, handler: (msg: Record<string, unknown>) => void) => hubEvents.set(type, handler),
  useStore: vi.fn(),
}));

afterEach(() => {
  adoptSidebarPrefs(null);
  setPairedToken("");
  localStorage.clear();
  vi.unstubAllGlobals();
});

it.each([false, true])("round-trips pages.more=%s and fields this browser does not edit", async (more) => {
  const original = { order: ["home"], shown: [], hidden: [], more, layoutHint: { compact: false } };
  const writes: unknown[] = [];
  setPairedToken("test-token");
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    if (new URL(input, location.href).pathname !== "/api/v1/navigation") return Response.json({});
    if (init?.method === "PUT") {
      const body = JSON.parse(String(init.body));
      writes.push(body);
      return Response.json(body);
    }
    return Response.json({ pages: original });
  }));

  hubEvents.get("hello")!({ type: "hello", features: [] });
  await vi.waitFor(() => expect(getSidebarPrefs().order).toEqual(["home"]));
  setPageShown("kb", true);

  const updated = { ...original, shown: ["kb"] };
  await vi.waitFor(() => expect(writes).toHaveLength(1));
  expect(writes).toEqual([{ pages: updated }]);
  expect(getSidebarPrefs()).toEqual(updated);
});
