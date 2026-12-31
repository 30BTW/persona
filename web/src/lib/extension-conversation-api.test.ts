import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { HubTimeoutError } from "./api";
import { ExtensionConversation, readConversation } from "./extension-conversation";
import { connectExtensionConversation } from "./extension-conversation-api";

const intent = readConversation({ conversation: { scope: "list", object_ref: "obj_aaaa" } })!;
const root = "/api/v1/extensions/example/-/ui/lists/conversation/";
const origin = { manager: "work", extension: "example", ui: "lists" };
const unbound = { status: "unbound", revision: 0, start_available: true };
const conversation = { mid: "machine", sid: "thread" };
const active = { status: "active", revision: 8, conversation };
const session = { machine_id: "machine", session_id: "thread" };
const requests: { path: string; method: string; body?: Record<string, unknown> }[] = [];
let page: ExtensionConversation;
let controller: AbortController;

function mock(...responses: Array<object | (() => Response)>) {
  vi.stubGlobal("fetch", (path: string, init: RequestInit) => {
    requests.push({ path, method: init.method ?? "GET", body: init.body ? JSON.parse(String(init.body)) : undefined });
    expect(new Headers(init.headers).get("X-Persona-Manager")).toBe("work");
    const reply = responses.shift();
    if (!reply) throw new Error("Unexpected request");
    return typeof reply === "function" ? reply() : Response.json(reply);
  });
}

const id = () => requests[1].body!.operation_id as string;
const admitted = () => Response.json({ ...active, turn_id: id() });
const done = () => Response.json({ state: "done", operation_id: id(), session });
const connect = () => connectExtensionConversation(page, controller.signal);
const send = () => page.getActions()!.sendDraft!("Review", page);
const retry = () => page.getActions()!.retry!(page);

beforeEach(() => {
  requests.length = 0;
  controller = new AbortController();
  page = new ExtensionConversation(origin, intent);
  page.setDraft("Review");
});
afterEach(() => {
  controller.abort();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it.each(["send", "replace"])("starts once via %s and waits for the matching receipt", async (action) => {
  vi.useFakeTimers();
  const replace = action === "replace";
  mock(replace ? { ...unbound, status: "invalidated", revision: 7 } : unbound, admitted,
    () => Response.json({ operation_id: id(), state: "queued" }), done);
  await connect();
  const start = replace ? page.getActions()!.startNew! : page.getActions()!.sendDraft!;
  const sending = start("Review", page);
  await start("Review", page);
  expect(page.getSnapshot().binding.status).toBe("sending");
  await vi.advanceTimersByTimeAsync(1);
  expect(page.getSnapshot()).toMatchObject({ binding: { status: "processing", turn_id: id() }, draft: "Review" });
  await vi.advanceTimersByTimeAsync(600);
  await sending;
  expect(id()).toMatch(/^[0-9a-f-]{36}$/);
  expect(requests).toEqual([
    { path: root + "resolve", method: "POST", body: { intent } },
    { path: root + action, method: "POST", body: { intent, text: "Review", operation_id: id(), ...(replace && { revision: 7 }) } },
    ...Array(2).fill({ path: "/api/v1/assistant/turns/" + id(), method: "GET" }),
  ]);
  expect(page.getSnapshot()).toMatchObject({ binding: { status: "active", ...conversation, revision: 8, turn_id: id() }, draft: "" });
});

it("re-resolves a binding conflict without sending the draft into the winner", async () => {
  mock(unbound, () => Response.json(active, { status: 409 }), { ...active, status: "archived" });
  await connect();
  await send();
  await send();
  await page.getActions()!.startNew!("Review", page);
  expect(requests.map((r) => r.path)).toEqual(["resolve", "send", "resolve"].map((path) => root + path));
  expect(page.getSnapshot()).toMatchObject({ draft: "Review", binding: { status: "archived", ...conversation } });
});

it("distinguishes operation_reused from a 409 carrying a binding", async () => {
  mock(unbound, () => Response.json({ code: "operation_reused" }, { status: 409 }));
  await connect();
  await send();
  await send();
  expect(requests).toHaveLength(2);
  expect(page.getSnapshot()).toMatchObject({ draft: "Review", binding: { reason: t("sidepanel.ext_reused") } });
});

it.each(["launcher_unsupported", "machine_offline", "node_reconnecting", "no_device", "launcher_unavailable"])(
  "decodes the known resolve reason %s",
  async (reason) => {
    mock({ ...unbound, start_available: false, start_unavailable_reason: reason });
    await connect();
    await send();
    expect(page.getSnapshot()).toMatchObject({
      draft: "Review", binding: { status: "unsupported", start_available: false, start_unavailable_reason: reason },
    });
    expect(requests.map((r) => r.path)).toEqual([root + "resolve"]);
  },
);

it.each([undefined, "future_reason", "toString", { code: "machine_offline" }])(
  "falls back for an absent or unrecognized resolve reason %j",
  async (reason) => {
    mock({ ...unbound, status: "invalidated", revision: 7, start_available: false, start_unavailable_reason: reason });
    await connect();
    const { binding } = page.getSnapshot();
    expect(binding).toMatchObject({ status: "unsupported", revision: 7, reason: t("sidepanel.ext_start_unavailable") });
    expect(binding).not.toHaveProperty("start_unavailable_reason");
  },
);

it.each([
  { ...unbound },
  { ...active, start_available: false },
  { ...active, status: "archived", start_available: false },
])("ignores an unrelated start reason on a %j binding", async (reply) => {
  mock({ ...reply, start_unavailable_reason: "machine_offline" });
  await connect();
  expect(page.getSnapshot().binding.status).toBe(reply.status);
  expect(page.getSnapshot().binding).not.toHaveProperty("start_unavailable_reason");
});

it.each(["send", "replace"])("decodes a definitive 503 on %s without polling or repeating the write", async (action) => {
  const replace = action === "replace";
  const before = replace ? { ...unbound, status: "invalidated", revision: 7 } : unbound;
  mock(before, () => Response.json({ code: "start_unavailable", start_unavailable_reason: "node_reconnecting" }, { status: 503 }), before);
  await connect();
  await (replace ? page.getActions()!.startNew!("Review", page) : send());
  expect(page.getSnapshot()).toMatchObject({
    draft: "Review", binding: { status: "unsupported", start_available: false, start_unavailable_reason: "node_reconnecting" },
  });
  await retry();
  expect(requests.map((r) => r.path)).toEqual(["resolve", action, "resolve"].map((path) => root + path));
});

it("keeps the draft on 503 and refuses starts until resolve advertises availability", async () => {
  mock(unbound, () => Response.json({ code: "start_unavailable" }, { status: 503 }), { ...unbound, start_available: false }, unbound);
  await connect();
  await send();
  expect(page.getSnapshot()).toMatchObject({ draft: "Review", binding: { reason: t("sidepanel.ext_start_unavailable") } });
  await retry();
  await send();
  expect(page.getSnapshot().binding.start_available).toBe(false);
  await retry();
  expect(page.getSnapshot().binding.start_available).toBe(true);
  expect(requests.filter((r) => r.path.endsWith("/send"))).toHaveLength(1);
});

it("uses the generic message for an unknown 503 reason", async () => {
  mock(unbound, () => Response.json({ code: "start_unavailable", start_unavailable_reason: "future_reason" }, { status: 503 }));
  await connect();
  await send();
  expect(page.getSnapshot()).toMatchObject({ draft: "Review", binding: { reason: t("sidepanel.ext_start_unavailable") } });
  expect(page.getSnapshot().binding).not.toHaveProperty("start_unavailable_reason");
  expect(requests.map((r) => r.path)).toEqual([root + "resolve", root + "send"]);
});

it("keeps the draft and reports a classified worker refusal from the matching failed receipt", async () => {
  mock(unbound, admitted, () => Response.json({
    state: "failed", operation_id: id(), error: { start_unavailable_reason: "machine_offline" },
  }), active);
  await connect();
  await send();
  expect(page.getSnapshot()).toMatchObject({
    draft: "Review", binding: { status: "unsupported", start_unavailable_reason: "machine_offline" },
  });
  expect(page.getSnapshot().binding).not.toHaveProperty("turn_id");
  await retry();
  expect(requests.map((r) => r.path)).toEqual([root + "resolve", root + "send", "/api/v1/assistant/turns/" + id(), root + "resolve"]);
});

it.each([401, 403, 404])("discards local content on %i during resolution, send or polling", async (status) => {
  for (const replies of [[], [unbound], [unbound, admitted]]) {
    requests.length = 0;
    page = new ExtensionConversation(origin, intent);
    page.setContext({ title: "Private" });
    page.setDraft("Review");
    mock(...replies, () => Response.json({}, { status }));
    await connect();
    if (replies.length) await send();
    expect(page.getSnapshot()).toEqual({ draft: "", binding: { status: "revoked" } });
    expect(page.getActions()).toBeUndefined();
    expect(page.getContext()).toBeUndefined();
  }
});

it("recovers a lost POST from its operation ID, rechecking the binding before opening", async () => {
  mock(unbound, () => { throw new HubTimeoutError(); }, done, active);
  await connect();
  await send();
  expect(requests.map((r) => r.path)).toEqual([root + "resolve", root + "send", "/api/v1/assistant/turns/" + id(), root + "resolve"]);
  expect(page.getSnapshot()).toMatchObject({ draft: "", binding: { ...conversation, turn_id: id() } });
});

it("keeps an uncertain send on the same receipt across retries, rejecting another session", async () => {
  mock(unbound, admitted, () => { throw new HubTimeoutError(); },
    () => Response.json({ state: "done", operation_id: id(), session: { ...session, session_id: "other" } }), active, done, active);
  await connect();
  await send();
  await retry();
  expect(page.getSnapshot()).toMatchObject({ draft: "Review", binding: { status: "unsupported", turn_id: id() } });
  await retry();
  expect(page.getSnapshot().binding.status).toBe("active");
  expect(requests.filter((r) => r.method === "GET").map((r) => r.path)).toEqual(Array(3).fill("/api/v1/assistant/turns/" + id()));
  expect(requests.filter((r) => r.path.endsWith("/send"))).toHaveLength(1);
});

it("does not install a late response from an abandoned visit", async () => {
  mock(() => { controller.abort(); return Response.json(active); });
  await connect();
  expect(page.getSnapshot().binding.status).toBe("unsupported");
});

it("drops a disconnected initial write without queuing a replay", async () => {
  mock(unbound, () => { throw new TypeError("Failed to fetch"); });
  await connect();
  await send();
  expect(page.getSnapshot()).toEqual({ binding: { status: "revoked" }, draft: "" });
  expect(requests.map((r) => r.path)).toEqual([root + "resolve", root + "send"]);
});

it("ignores a late receipt and only reads the original operation when reopened", async () => {
  mock(unbound, admitted, () => { page.dispose(); return done(); }, done, active);
  await connect();
  await send();
  expect(page.getSnapshot()).toEqual({ binding: { status: "revoked" }, draft: "" });
  const reopened = new ExtensionConversation(origin, intent);
  await connectExtensionConversation(reopened, reopened.signal, id());
  expect(reopened.getSnapshot().binding).toMatchObject({ status: "active", ...conversation });
  expect(requests.filter((r) => r.path.endsWith("/send"))).toHaveLength(1);
  expect(requests.at(-2)?.path).toBe("/api/v1/assistant/turns/" + id());
  reopened.dispose();
});
