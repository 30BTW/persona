// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setPairedToken } from "./api";
import { UI_PLACEMENTS_FEATURE } from "./early-contract";
import { chooseManager, fromShownManager, setRosterDefault } from "./manager-choice";
import { connect, reset } from "./store";
import { publicPlacementsSnapshot } from "./ui-placements-client";

class Socket {
  static OPEN = 1;
  static last: Socket;
  readyState = Socket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  sent: string[] = [];
  constructor() { Socket.last = this; }
  send(message: string) { this.sent.push(message); }
  close() { this.readyState = 3; }
  push(message: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(message) }); }
}

const owner = { kind: "hub_public", hub_scope: "hub-a", manager_id: "shared-owner" };
const path = "/api/v1/navigation/placements";
const revision = () => publicPlacementsSnapshot()?.layout.revision;
const response = (value: string, source = owner) => Response.json({
  layout: { owner: source, revision: value, baseline: [], overrides: [] },
  recommendation: { digest: "example", baseline: [] },
});
const unavailable = () => Response.json({ code: "assistant_offline" }, { status: 503 });
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

function open() {
  connect();
  const socket = Socket.last;
  socket.onopen!();
  return socket;
}

function hello(socket: Socket, source?: typeof owner, supported = false) {
  socket.push({
    type: "hello", features: supported ? [UI_PLACEMENTS_FEATURE] : [],
    ui_placements_owner: source,
  });
}

function invalidate(socket: Socket, source = owner) {
  socket.push({
    type: "ui_placements_changed", manager: source.manager_id, owner: source,
    revision: "changed", scopes: ["web:regular"],
  });
}

type Pending = { init: RequestInit; finish: (response: Response) => void; fail: (error: Error) => void };
let reads: Pending[];
const fetcher = vi.fn((url: string, init: RequestInit) => {
  if (new URL(url, window.location.origin).pathname !== path) return Promise.resolve(Response.json({}));
  return new Promise<Response>((finish, fail) => reads.push({ init, finish, fail }));
});

beforeEach(() => {
  localStorage.clear();
  setPairedToken("test-session");
  chooseManager(null);
  reads = [];
  fetcher.mockClear();
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("fetch", fetcher);
});

afterEach(() => {
  reset();
  for (const read of reads) read.finish(unavailable());
  vi.unstubAllGlobals();
});

describe("the public UI placements reader", () => {
  it("opts in on the socket and reads invalidations from the public owner while a different assistant is shown", async () => {
    setRosterDefault("default-assistant");
    chooseManager("shown-assistant");
    expect(fromShownManager({ type: "ui_placements_changed", manager: owner.manager_id })).toBe(false);

    const socket = open();
    expect(JSON.parse(socket.sent[0]).features).toContain(UI_PLACEMENTS_FEATURE);
    hello(socket, owner, true);
    expect(reads).toHaveLength(1);
    reads[0].finish(response("first"));
    await vi.waitFor(() => expect(revision()).toBe("first"));

    invalidate(socket, { ...owner, kind: "assistant_private" });
    invalidate(socket, { ...owner, hub_scope: "other-hub" });
    invalidate(socket, { ...owner, manager_id: "shown-assistant" });
    expect(reads).toHaveLength(1);
    invalidate(socket);
    expect(reads).toHaveLength(2);
    expect(new Headers(reads[1].init.headers).has("X-Persona-Manager")).toBe(false);
    reads[1].finish(response("second"));
    await vi.waitFor(() => expect(revision()).toBe("second"));
    const navigation = fetcher.mock.calls.filter(([url]) => url.includes("/navigation"));
    expect(navigation.map(([url, init]) => [url, init.method ?? "GET"])).toEqual([[path, "GET"], [path, "GET"]]);
  });

  it("requires hello capability and uses cached state only when hello confirms the owner", async () => {
    const socket = open();
    invalidate(socket);
    hello(socket);
    invalidate(socket);
    expect(reads).toHaveLength(0);
    expect(revision()).toBeUndefined();

    hello(open(), owner, true);
    reads[0].finish(response("cached"));
    await vi.waitFor(() => expect(revision()).toBe("cached"));

    const offline = open();
    hello(offline, owner);
    invalidate(offline);
    expect(reads).toHaveLength(1);
    expect(revision()).toBe("cached");
    hello(open());
    expect(revision()).toBeUndefined();
    expect(reads).toHaveLength(1);
  });

  it("uses the same-owner cache on HTTP or network failures, including a mismatched response", async () => {
    const socket = open();
    hello(socket, owner, true);
    reads[0].finish(response("cached"));
    await vi.waitFor(() => expect(revision()).toBe("cached"));

    invalidate(socket);
    reads[1].finish(unavailable());
    await settle();
    expect(revision()).toBe("cached");

    invalidate(socket);
    reads[2].finish(Response.json({ code: "internal" }, { status: 500 }));
    await settle();
    expect(revision()).toBe("cached");

    invalidate(socket);
    reads[3].fail(new TypeError("fetch failed"));
    await settle();
    expect(revision()).toBe("cached");

    invalidate(socket);
    reads[4].finish(response("wrong-source", { ...owner, manager_id: "other-carrier" }));
    await settle();
    expect(revision()).toBe("cached");
  });

  it.each([
    { dimension: "Hub scope", scope: { hub_scope: "hub-b" } },
    { dimension: "owner identity", scope: { manager_id: "replacement-owner" } },
  ])("partitions the cache when hello changes the $dimension", async ({ scope }) => {
    hello(open(), owner, true);
    reads[0].finish(response("cached"));
    await vi.waitFor(() => expect(revision()).toBe("cached"));

    hello(open(), { ...owner, ...scope }, true);
    expect(revision()).toBeUndefined();
    reads[1].finish(unavailable());
    await settle();
    expect(revision()).toBeUndefined();

    hello(open(), owner);
    expect(revision()).toBe("cached");
    expect(reads).toHaveLength(2);
  });

  it("retires a pending read on invalidation and on a new sign-in, including when the token is reused", async () => {
    const socket = open();
    hello(socket, owner, true);
    invalidate(socket);
    expect(reads[0].init.signal?.aborted).toBe(true);
    reads[1].finish(response("fresh"));
    await vi.waitFor(() => expect(revision()).toBe("fresh"));

    reads[0].finish(response("stale"));
    await settle();
    expect(revision()).toBe("fresh");
    invalidate(socket);
    expect(reads).toHaveLength(3);
    setPairedToken("test-session");
    expect(reads[2].init.signal?.aborted).toBe(true);
    expect(revision()).toBeUndefined();
    hello(socket, owner, true);
    invalidate(socket);
    reads[2].finish(response("retired"));
    await settle();
    expect(revision()).toBeUndefined();

    hello(open(), owner, true);
    reads[3].finish(response("new-session"));
    await vi.waitFor(() => expect(revision()).toBe("new-session"));
    expect(reads).toHaveLength(4);
  });
});
