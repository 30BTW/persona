import { beforeEach, describe, expect, it, vi } from "vitest";
import { DEEP_KB_KINDS } from "../../lib/deep-links";
import { extensionDestination } from "../../lib/extension-navigation";
import { openPageDestination } from "./open-page-destination";

const mock = vi.hoisted(() => ({
  navigate: vi.fn(), toast: vi.fn(), refresh: vi.fn(), manager: "current",
  conversations: [] as { session_id: string; archived?: boolean; deleted?: boolean }[],
}));
vi.mock("../../lib/router", () => ({ navigate: mock.navigate }));
vi.mock("../../lib/manager-choice", () => ({ shownManager: () => mock.manager }));
vi.mock("../../lib/store", () => ({
  refreshAssistant: mock.refresh,
  getState: () => ({ assistant: { main: "main", conversations: mock.conversations } }),
}));
vi.mock("../../ui/atoms", () => ({ toast: mock.toast }));
vi.mock("../../i18n", () => ({ t: (key: string) => key }));

const open = (path: string) => openPageDestination("persona://" + path, () => true);
beforeEach(() => {
  vi.clearAllMocks();
  mock.manager = "current";
  mock.conversations = [{ session_id: "active" }, { session_id: "past", archived: true }, { session_id: "gone", deleted: true }];
  mock.refresh.mockResolvedValue(true);
});

describe("extension UI 19 navigation", () => {
  it.each(DEEP_KB_KINDS)("opens %s on both routes and decodes the ID once", async kind => {
    for (const prefix of ["open/kb", "kb"]) {
      expect(await open(`${prefix}/${kind}/a%2Fb/c%252Fd`)).toBe(true);
      expect(mock.navigate).toHaveBeenCalledWith({ name: "kb", kind, id: "a/b/c%2Fd" });
    }
    expect(mock.refresh).not.toHaveBeenCalled();
  });

  it.each(["open/persona/new", "open/persona/%6eew", "open/persona/a/b", "open/persona/a%2fb",
    "open/persona/a?", "open/persona/a#", "open/persona/a?manager=other", "open/persona/a#part",
    "open/persona/%00", "open/persona/%FF", "open/kb/unknown/a", "kb/docs/a%2F..%2Fb",
    "open/kb/docs/a//b", "kb/docs/a?hub=other", "kb/docs/a#part", "open/kb/docs/", "open/settings",
  ])("rejects %s before navigation", async path => {
    expect(await open(path)).toBe(false);
    expect(mock.navigate).not.toHaveBeenCalled();
    expect(mock.refresh).not.toHaveBeenCalled();
    expect(mock.toast).toHaveBeenCalledWith("ui-assistantcard.cannot_open", "error");
  });

  it.each(["active", "main"])("opens the current assistant's %s conversation", async sid => {
    expect(await open("open/persona/" + sid)).toBe(true);
    expect(mock.navigate).toHaveBeenCalledWith({ name: "persona", sid });
  });

  it.each(["unknown", "past", "gone"])("shows the unavailable state for %s", async sid => {
    expect(await open("open/persona/" + sid)).toBe(false);
    expect(mock.toast).toHaveBeenCalledWith("chat-chatview.session_gone_placeholder", "error");
    expect(mock.navigate).not.toHaveBeenCalled();
  });

  it("ignores a late answer after switching assistants", async () => {
    const pending = open("open/persona/active");
    mock.manager = "other";
    expect(await pending).toBe(false);
    expect(mock.navigate).not.toHaveBeenCalled();
  });

  it("leaves session and task links to the original handler", () => {
    for (const path of ["session/m/s", "task/t", "session/m/a%2Fb", "task/a%2Fb"]) {
      expect(extensionDestination("persona://" + path)).toBeUndefined();
    }
  });
});
