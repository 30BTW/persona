import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => vi.fn());
vi.mock("./api", async (original) => ({ ...(await original<typeof import("./api")>()), api }));

import { t } from "../i18n";
import { ApiError } from "./api";
import { followConversationSwitch } from "./conversation-switch";

const session = { machine_id: "box", session_id: "chat", title: "" };

/** Runs the follow to its end against `answers`, the last of which repeats. */
async function follow(...answers: (string | Error)[]) {
  api.mockReset();
  for (const [i, a] of answers.entries()) {
    const answer = () => (a instanceof Error ? Promise.reject(a) : Promise.resolve({ phase: a }));
    if (i === answers.length - 1) api.mockImplementation(answer); else api.mockImplementationOnce(answer);
  }
  const notify = vi.fn();
  const done = followConversationSwitch(session, "op 1", "Codex · GPT Fast", notify);
  await vi.advanceTimersByTimeAsync(400_000);
  await done;
  return notify.mock.calls;
}

describe("followConversationSwitch", () => {
  beforeEach(() => { vi.useFakeTimers(); });
  afterEach(() => { vi.useRealTimers(); });

  const switched = [t("chat-modelpanel.switch_done", { name: "Codex · GPT Fast" }), "ok"];
  const failed = (chat: string) => [t("chat-modelpanel.switch_failed", { chat }), "error"];

  it("says once that the new connection is in use, a failed read notwithstanding", async () => {
    expect(await follow("preparing", new ApiError(502, "away", {}), "prepared", "active", "active", "accepted")).toEqual([switched]);
    expect(api).toHaveBeenCalledTimes(6);
    expect(api.mock.calls[0]?.[0]).toBe("/assistant/conversations/chat/switch/op%201?machine_id=box");
  });

  it("says that a switch was undone, without the hub's own reason", async () => {
    expect(await follow("preparing", "rejected")).toEqual([failed(t("chat-modelpanel.pin_this_chat"))]);
  });

  it("takes it back when the new connection refuses its first message", async () => {
    expect(await follow("preparing", "active", "rejected")).toEqual([switched, failed(t("chat-modelpanel.pin_this_chat"))]);
  });

  it("says nothing when it cannot follow the switch", async () => {
    expect(await follow(new ApiError(404, "not found", {}))).toEqual([]);
    expect(api).toHaveBeenCalledTimes(1);
  });

  it("stops after the hub would have undone the switch", async () => {
    expect(await follow("preparing")).toEqual([]);
    expect(api.mock.calls.length).toBeLessThan(100);
  });

  it("says nothing late, when the page slept past the end", async () => {
    api.mockReset();
    api.mockImplementation(() => { vi.setSystemTime(Date.now() + 7_200_000); return Promise.resolve({ phase: "active" }); });
    const notify = vi.fn();
    const done = followConversationSwitch(session, "op 1", "Codex", notify);
    await vi.advanceTimersByTimeAsync(2_000);
    await done;
    expect(notify).not.toHaveBeenCalled();
  });

  it("follows only the later of two switches of a chat, and tells which chat it was", async () => {
    api.mockReset();
    api.mockImplementation((path: string) => Promise.resolve({ phase: path.includes("first") ? "accepted" : "rejected" }));
    const notify = vi.fn();
    const chat = { ...session, title: "Trip plan" };
    const first = followConversationSwitch(chat, "first", "Codex", notify);
    const second = followConversationSwitch(chat, "second", "Claude", notify);
    const other = followConversationSwitch({ ...session, session_id: "other" }, "first", "Codex", vi.fn());
    await vi.advanceTimersByTimeAsync(400_000);
    expect([await first, await second, await other]).toEqual([false, true, false]);
    expect(notify.mock.calls).toEqual([failed("Trip plan")]);
  });
});
