import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api } from "./api";
import { resolveMissingSession } from "./session-info-fallback";
import { canResumeOnSend } from "./stopped-resume";
import type { Session } from "./types";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));

const AGY_SID = "agy-11111111-2222-4333-8444-555555555555";

beforeEach(() => { vi.clearAllMocks(); });
afterEach(() => { vi.mocked(api).mockReset(); });

describe("resolveMissingSession for Antigravity sessions", () => {
  it("returns a strict read-only unlisted row for hub-synthesized offline agy history", async () => {
    vi.mocked(api).mockResolvedValueOnce({
      machine_id: "box-1",
      session_id: AGY_SID,
      manager: "owner-1",
      agent: "agy",
      cwd: "/work/demo",
      title: "Historical Antigravity task",
      archived: false,
      status: "offline",
      state: "offline",
      can_fork: true,
      capabilities: {
        read: true, send: false, interrupt: false, approve: false, terminal: false, attach: false,
        modes: false, model: false, close: false, rename: false, queue_edit: false, queue_send_now: false,
        rewind: false, rewind_code: false,
      },
    } as Session);

    const res = await resolveMissingSession("box-1", AGY_SID, { archives: true, lookup: true });
    expect(res.liveUnlisted).toBeUndefined();
    expect(res.row).toBeDefined();
    expect(res.row?.unlisted).toBe(true);
    expect(res.row?.status).toBe("offline");
    expect(res.row?.can_fork).toBe(false);
    expect(res.row?.capabilities).toMatchObject({
      read: true, send: false, interrupt: false, approve: false, terminal: false,
      modes: false, model: false, close: false, rename: false,
    });
    expect(canResumeOnSend(res.row, {
      assistant: false, offline: false, readOnlySession: false, archived: false, subagent: false,
    })).toBe(false);
  });

  it("keeps liveUnlisted retry behavior for minimal live agy info payloads without offline synthesis", async () => {
    vi.mocked(api).mockResolvedValueOnce({
      session_id: AGY_SID,
      agent: "agy",
      context_tokens: 0,
      output_tokens: 0,
      compactions: 0,
      turns: 0,
      usage_unknown: true,
      stop_cause: "",
    } as unknown as Session);

    const res = await resolveMissingSession("box-1", AGY_SID, { archives: true, lookup: true });
    expect(res).toEqual({ row: undefined, liveUnlisted: true });
  });

  it("keeps liveUnlisted retry behavior when /info explicitly reports a live status", async () => {
    vi.mocked(api).mockResolvedValueOnce({
      session_id: AGY_SID,
      agent: "agy",
      status: "working",
      state: "working",
    } as unknown as Session);

    const res = await resolveMissingSession("box-1", AGY_SID, { archives: true, lookup: true });
    expect(res).toEqual({ row: undefined, liveUnlisted: true });
  });

  it("never accepts an unlisted offline agy row that claims write capabilities", async () => {
    vi.mocked(api).mockResolvedValueOnce({
      machine_id: "box-1",
      session_id: AGY_SID,
      agent: "agy",
      archived: false,
      status: "offline",
      capabilities: { read: true, send: true },
    } as Session);

    const res = await resolveMissingSession("box-1", AGY_SID, { archives: true, lookup: true });
    expect(res).toEqual({ row: undefined });
  });
});
