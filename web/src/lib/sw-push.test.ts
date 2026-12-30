import { describe, expect, it, vi } from "vitest";
import { applyPushBadge, pushBadgeUpdate, pushedNotification, pushTag, pushUrl, readPushMessage } from "./sw-push";

const scope = "https://hub.example/";

describe("pushedNotification (#7459)", () => {
  it("shows a card as the phone does: the title, then the conversation and computer over what it asks", () => {
    const n = pushedNotification(
      { v: 1, kind: "interaction", title: "Needs your permission", subtitle: "Fix the login · Laptop", body: "Bash: npm test", machine_id: "laptop", session_id: "s 1", interaction_id: "ix1" },
      scope,
    );
    expect(n.title).toBe("Needs your permission");
    expect(n.options.body).toBe("Fix the login · Laptop\nBash: npm test");
    expect(n.options.tag).toBe("laptop/s 1#needs"); // the page's tag for the same agent
    expect(n.options.silent).toBe(false);
    expect(n.options.data).toEqual({ url: "https://hub.example/s/laptop/s%201?view=chat", pushed: true, kind: "interaction" });
    expect(n.options.icon).toBe("https://hub.example/app-icon-192.png");
  });

  it("tags each kind as the page does, and opens what it is about", () => {
    const cases: [Record<string, unknown>, string | undefined, string][] = [
      [{ kind: "done", machine_id: "m", session_id: "s" }, "m/s#finished", "https://hub.example/s/m/s"],
      [{ kind: "done", machine_id: "m", session_id: "s", interaction_id: "ix1" }, "m/s#finished", "https://hub.example/s/m/s"],
      [{ kind: "reply", machine_id: "m", session_id: "s" }, "m/s#needs", "https://hub.example/s/m/s?view=chat"],
      [{ kind: "interaction", interaction_id: "ix/2" }, "card:ix/2#needs", "https://hub.example/requests/ix%2F2"],
      [{ kind: "interaction", machine_id: "m", session_id: "s", interaction_id: "ix1" }, "m/s#needs", "https://hub.example/s/m/s?view=chat"],
      [{ kind: "assistant", todo_id: "td1" }, "todo:td1", "https://hub.example/todos/td1"],
      [{ kind: "alert", id: "a1" }, "alert:a1", "https://hub.example/"],
      [{ kind: "alert" }, undefined, "https://hub.example/"],
      [{ kind: "test" }, "webpush-test", "https://hub.example/"],
    ];
    for (const [msg, tag, url] of cases) {
      expect(pushTag(readPushMessage(msg))).toBe(tag);
      expect(pushUrl(readPushMessage(msg), scope)).toBe(url);
    }
    expect(pushUrl(readPushMessage({ machine_id: "m", session_id: "s" }), "https://hub.example")).toBe("https://hub.example/s/m/s");
    expect(pushUrl(readPushMessage({ kind: "reply", machine_id: "m", session_id: "s", link: "/reviews/reply" }), scope)).toBe("https://hub.example/reviews/reply");
  });

  it("opens the page a push names, and nothing but an app path (#19126)", () => {
    const at = (link: string, s = scope) => pushUrl(readPushMessage({ kind: "assistant", machine_id: "m", session_id: "s", link }), s);
    expect(at("/reviews/2026-W49")).toBe("https://hub.example/reviews/2026-W49");
    expect(at("/reviews/v1.2~draft")).toBe("https://hub.example/reviews/v1.2~draft");
    expect(at(`/${"a".repeat(199)}`)).toBe(`https://hub.example/${"a".repeat(199)}`);
    for (const bad of [
      "https://evil.example/x",
      "//evil.example/x",
      "/reviews/../settings",
      "/..",
      "/reviews/..",
      "/.",
      "/reviews/.",
      "/reviews/./2026-W49",
      "/reviews//2026-W49",
      `/${"a".repeat(200)}`,
      "/reviews?id=1",
      "reviews/1",
      "",
    ]) {
      expect(at(bad), bad).toBe("https://hub.example/s/m/s");
    }
    const subpath = "https://hub.example/persona/";
    expect(at("/..", subpath)).toBe("https://hub.example/persona/s/m/s");
    expect(pushUrl(readPushMessage({ kind: "call", id: "call_9", link: "/.." }), subpath)).toBe("https://hub.example/persona/?call=call_9");
  });

  it("rings for an urgent call: under the call's tag, staying until handled, opening its conversation with the call", () => {
    const n = pushedNotification({ v: 1, kind: "call", id: "call_7", title: "加急来电", body: "云账单扣费失控", link: "/persona/conv_1" }, scope);
    expect(n.options.tag).toBe("call:call_7");
    expect(n.options.requireInteraction).toBe(true);
    expect(n.options.silent).toBe(false);
    expect(n.options.data.url).toBe("https://hub.example/persona/conv_1?call=call_7");
    expect(pushUrl(readPushMessage({ kind: "call", id: "call 8" }), scope)).toBe("https://hub.example/?call=call%208");
    expect(pushedNotification({ kind: "done", machine_id: "m", session_id: "s" }, scope).options.requireInteraction).toBeUndefined();
  });

  it("comes without a sound inside quiet hours", () => {
    expect(pushedNotification({ kind: "interaction", title: "t", quiet: true }, scope).options.silent).toBe(true);
  });

  it("is still a notification for a push it can't read: the browser revokes a subscription whose pushes show nothing", () => {
    for (const raw of [undefined, null, "text", 3, [], { kind: 5, title: {} }]) {
      const n = pushedNotification(raw, scope);
      expect(n.title).toBe("Persona");
      expect(n.options.data.url).toBe(scope);
    }
    // no title: the subtitle is the title
    expect(pushedNotification({ subtitle: "Laptop", body: "Done" }, scope)).toMatchObject({ title: "Laptop", options: { body: "Done" } });
  });

  it("keeps a long body to what a notification shows", () => {
    const n = pushedNotification({ title: "t", body: "x".repeat(2000) }, scope);
    expect(n.options.body.length).toBe(400);
    expect(n.options.body.endsWith("…")).toBe(true);
  });
});

describe("service worker push badge updates (#49156)", () => {
  it("maps explicit needs/badge counts and completion pushes to the right Badging API action", () => {
    expect(pushBadgeUpdate({ kind: "interaction", needs: 3 })).toEqual({ kind: "count", count: 3 });
    expect(pushBadgeUpdate({ kind: "interaction", badge: 2 })).toEqual({ kind: "count", count: 2 });
    expect(pushBadgeUpdate({ kind: "interaction", needs: 4, badge: 1 })).toEqual({ kind: "count", count: 4 });
    expect(pushBadgeUpdate({ kind: "done", needs: 0 })).toEqual({ kind: "dot" });
    expect(pushBadgeUpdate({ kind: "done", badge: 0 })).toEqual({ kind: "dot" });
    expect(pushBadgeUpdate({ kind: "interaction", needs: 0 })).toEqual({ kind: "clear" });
    expect(pushBadgeUpdate({ badge: 0 })).toEqual({ kind: "clear" });
    for (const kind of ["done", "interaction", "reply", "assistant", "alert", "call"]) {
      expect(pushBadgeUpdate({ kind }), kind).toEqual({ kind: "dot" });
    }
    expect(pushBadgeUpdate({ kind: "test" })).toEqual({ kind: "none" });
    expect(pushBadgeUpdate({ kind: "test", needs: 5 })).toEqual({ kind: "none" });
    expect(pushBadgeUpdate(undefined)).toEqual({ kind: "none" });
    expect(pushBadgeUpdate("not json")).toEqual({ kind: "none" });
  });

  it("updates the PWA badge while no Persona window is open or visible", async () => {
    const setAppBadge = vi.fn(() => Promise.resolve());
    const clearAppBadge = vi.fn(() => Promise.resolve());
    const closedClients = { matchAll: vi.fn(async () => []) };

    expect(await applyPushBadge({ kind: "interaction", needs: 2 }, { setAppBadge, clearAppBadge }, closedClients)).toBe(true);
    expect(setAppBadge).toHaveBeenLastCalledWith(2);

    expect(await applyPushBadge({ kind: "done", machine_id: "m", session_id: "s" }, { setAppBadge, clearAppBadge }, closedClients)).toBe(true);
    expect(setAppBadge).toHaveBeenLastCalledWith();

    expect(await applyPushBadge({ badge: 0 }, { setAppBadge, clearAppBadge }, closedClients)).toBe(true);
    expect(clearAppBadge).toHaveBeenCalledOnce();

    // Hidden app window or visible /admin tab still allows background push badge updates.
    const bgClients = {
      matchAll: vi.fn(async () => [
        { focused: false, visibilityState: "hidden", url: "https://hub.example/" },
        { focused: true, visibilityState: "visible", url: "https://hub.example/admin/overview" },
      ]),
    };
    setAppBadge.mockClear();
    expect(await applyPushBadge({ kind: "done" }, { setAppBadge, clearAppBadge }, bgClients)).toBe(true);
    expect(setAppBadge).toHaveBeenCalledWith();
  });

  it("skips overwriting the badge when an active foreground Persona window owns authoritative state", async () => {
    const setAppBadge = vi.fn(() => Promise.resolve());
    const clearAppBadge = vi.fn(() => Promise.resolve());
    const activeClients = {
      matchAll: vi.fn(async () => [{ focused: true, visibilityState: "visible", url: "https://hub.example/s/m/s" }]),
    };
    expect(await applyPushBadge({ kind: "done" }, { setAppBadge, clearAppBadge }, activeClients)).toBe(false);
    expect(setAppBadge).not.toHaveBeenCalled();
    expect(clearAppBadge).not.toHaveBeenCalled();
  });

  it("falls back safely when worker Badging API is missing, throws, or rejects", async () => {
    expect(await applyPushBadge({ kind: "done" }, undefined)).toBe(false);
    expect(await applyPushBadge({ kind: "done" }, {})).toBe(false);
    expect(await applyPushBadge({ kind: "test" }, { setAppBadge: vi.fn() })).toBe(false);
    expect(await applyPushBadge({ kind: "done" }, { setAppBadge: () => Promise.reject(new Error("denied")) })).toBe(false);
    expect(await applyPushBadge({ kind: "done" }, { setAppBadge: () => { throw new Error("boom"); } })).toBe(false);
    expect(
      await applyPushBadge(
        { kind: "done" },
        { setAppBadge: vi.fn(() => Promise.resolve()) },
        { matchAll: () => Promise.reject(new Error("clients unavailable")) },
      ),
    ).toBe(true);
  });
});
