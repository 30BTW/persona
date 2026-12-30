import { afterEach, describe, expect, it, vi } from "vitest";
import {
  AGENT_SESSION_VISIBILITY_FEATURE,
  getShowHiddenAgents,
  hideAgentSession,
  isSessionHidden,
  listHiddenAgentSessions,
  resetShowHiddenAgents,
  setShowHiddenAgents,
  subscribeShowHiddenAgents,
  supportsAgentSessionVisibility,
  toggleShowHiddenAgents,
  unhideAgentSession,
} from "./hidden-sessions";
import { api } from "./api";

const credListeners = vi.hoisted(() => new Set<() => void>());
vi.mock("./api", async (orig) => {
  const actual = await orig<typeof import("./api")>();
  return {
    ...actual,
    api: vi.fn(),
    onCredentialChange: (fn: () => void) => {
      credListeners.add(fn);
      return () => { credListeners.delete(fn); };
    },
  };
});

const apiMock = vi.mocked(api);

afterEach(() => {
  apiMock.mockReset();
  resetShowHiddenAgents();
});

describe("hidden-sessions", () => {
  it("detects feature support and hidden session flags", () => {
    expect(supportsAgentSessionVisibility([AGENT_SESSION_VISIBILITY_FEATURE])).toBe(true);
    expect(supportsAgentSessionVisibility([])).toBe(false);
    expect(isSessionHidden({ session_hidden: true })).toBe(true);
    expect(isSessionHidden({ hidden_by_directory: true })).toBe(true);
    expect(isSessionHidden({})).toBe(false);
    expect(isSessionHidden(undefined)).toBe(false);
  });

  it("calls list, hide, and unhide endpoints with encoded paths", async () => {
    apiMock.mockResolvedValue({
      sessions: [{ machine_id: "mac", session_id: "s-1", hidden_at: "2026-12-29T00:00:00Z" }],
    });
    const list = await listHiddenAgentSessions();
    expect(list).toHaveLength(1);
    expect(apiMock).toHaveBeenCalledWith("/sessions/hidden");

    apiMock.mockResolvedValue({ ok: true, machine_id: "mac", session_id: "s/1", hidden: true });
    await hideAgentSession("mac", "s/1", "user rule");
    expect(apiMock).toHaveBeenCalledWith("/sessions/mac/s%2F1/hide", {
      method: "POST",
      body: JSON.stringify({ reason: "user rule" }),
    });

    apiMock.mockResolvedValue({ ok: true, machine_id: "mac", session_id: "s/1", hidden: false });
    await unhideAgentSession("mac", "s/1");
    expect(apiMock).toHaveBeenCalledWith("/sessions/mac/s%2F1/unhide", {
      method: "POST",
      body: "{}",
    });
  });

  it("manages in-memory show-hidden state and resets on credential change", () => {
    expect(getShowHiddenAgents()).toBe(false);
    const seen: boolean[] = [];
    const off = subscribeShowHiddenAgents(() => seen.push(getShowHiddenAgents()));
    try {
      toggleShowHiddenAgents();
      expect(getShowHiddenAgents()).toBe(true);
      setShowHiddenAgents(true); // no-op when unchanged
      expect(seen).toEqual([true]);

      for (const listener of credListeners) listener();
      expect(getShowHiddenAgents()).toBe(false);
      expect(seen).toEqual([true, false]);
    } finally {
      off();
    }
  });
});
