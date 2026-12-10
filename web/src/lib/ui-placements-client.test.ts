// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { READ_TIMEOUT_MS, setPairedToken } from "./api";
import { UI_PLACEMENTS_FEATURE } from "./early-contract";
import { chooseManager, fromShownManager, setRosterDefault } from "./manager-choice";
import { connect, reset } from "./store";
import {
  patchPublicUIPlacements, publicPlacementsReadOnly, publicPlacementsSnapshot, type PublicPlacements,
} from "./ui-placements-client";
import { copyUIPlacementRegion, type UIPlacementEdit } from "./ui-placements-edits";
import { projectUIPlacements, webUIPlacementScope } from "./ui-placements-projection";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, uIPlacementVariantID,
  type UIPlacementBucket, type UIPlacementOwnerRef, type UIPlacementPatch,
} from "./ui-placements-wire";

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

const owner: UIPlacementOwnerRef = { kind: "hub_public", hub_scope: "hub-a", manager_id: uIPlacementManagerID("shared-owner") };
const path = "/api/v1/navigation/placements";
const revision = () => publicPlacementsSnapshot()?.layout.revision;
const response = (value: string, source: object = owner) => Response.json({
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

function hello(socket: Socket, source?: object, supported = false) {
  socket.push({
    type: "hello", features: supported ? [UI_PLACEMENTS_FEATURE] : [],
    ui_placements_owner: source,
  });
}

function invalidate(socket: Socket, source = { ...owner }) {
  socket.push({
    type: "ui_placements_changed", manager: source.manager_id, owner: source,
    revision: "changed", scopes: ["web:regular"],
  });
}

type Pending = { init: RequestInit; finish: (response: Response) => void; fail: (error: Error) => void };
let reads: Pending[];
let writes: Pending[];
const fetcher = vi.fn((url: string, init: RequestInit) => {
  if (new URL(url, window.location.origin).pathname !== path) return Promise.resolve(Response.json({}));
  return new Promise<Response>((finish, fail) => {
    (init.method === "PATCH" ? writes : reads).push({ init, finish, fail });
  });
});

beforeEach(() => {
  localStorage.clear();
  setPairedToken("test-session");
  chooseManager(null);
  reads = [];
  writes = [];
  fetcher.mockClear();
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("fetch", fetcher);
});

afterEach(() => {
  reset();
  for (const request of [...reads, ...writes]) request.finish(unavailable());
  vi.useRealTimers();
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
    invalidate(socket, { ...owner, manager_id: uIPlacementManagerID("shown-assistant") });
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

const region_id = uIPlacementRegionID("core/conversation.header");
const tasks = uIPlacementID("core/conversation.tasks");
const search = uIPlacementID("core/conversation.find");
const future = uIPlacementID("core/conversation.future");
const dense = uIPlacementVariantID("dense");
const webRegular = webUIPlacementScope("regular");
const macRegular = uIPlacementScope("macos:regular");
const binding = { hosts: ["web", "macos"] };

function bucket(scope: string, leaves: Partial<UIPlacementBucket>): UIPlacementBucket {
  return { region_id, scope: uIPlacementScope(scope), ...leaves };
}

function state(value = "first", overrides: UIPlacementBucket[] = [], digest = "recommended"): PublicPlacements {
  const baseline = [bucket("global", { entries: [
    { id: tasks, binding, visibility: "pinned" },
    { id: search, binding, visibility: "more" },
  ] })];
  return {
    layout: { owner, revision: uIPlacementRevision(value), baseline, overrides },
    recommendation: { digest, baseline },
  };
}

async function load(base = state()) {
  const socket = open();
  hello(socket, { ...owner }, true);
  reads.at(-1)!.finish(Response.json(base));
  await vi.waitFor(() => expect(revision()).toBe(base.layout.revision));
  return socket;
}

const sent = (n = 0): UIPlacementPatch => JSON.parse(String(writes[n].init.body));
const reject = (code?: string) => Response.json(code ? { code, reread: true } : {}, { status: 409 });
const hide: UIPlacementEdit = { op: "set_visibility", target: { region_id, id: tasks }, visibility: "hidden" };
const move: UIPlacementEdit = { op: "move_before", target: { region_id, id: search }, before_id: tasks };
const limit: UIPlacementEdit = { op: "set_limit", target: { region_id }, limit: 0 };
const variant: UIPlacementEdit = { op: "set_variant", target: { region_id }, variant: dense };
const clear: UIPlacementEdit = { op: "clear_override", target: { region_id, id: search }, leaf: "visibility" };
const edit = (base = state(), operations: readonly UIPlacementEdit[] = [hide]) =>
  patchPublicUIPlacements({ base, formFactor: "regular", operations });

describe("atomic public UI placement writes", () => {
  it("sends only named intents using the public owner and current Web scope", async () => {
    chooseManager("shown-assistant");
    const mac = bucket(macRegular, { entries: [{ id: tasks, visibility: "more" }] });
    const base = state("first", [mac]);
    await load(base);
    const saved = edit(base, [hide, move, limit, variant, clear]);
    expect(sent()).toEqual({
      owner, revision: "first", operations: [hide, move, limit, variant, clear].map((op) => ({
        ...op, target: { ...op.target, scope: "web:regular" },
      })),
    });
    expect(new Headers(writes[0].init.headers).has("X-Persona-Manager")).toBe(false);
    const next = state("saved", [
      mac,
      bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }], order: [search, tasks], limit: 0, variant: dense }),
    ]);
    writes[0].finish(Response.json({ layout: next.layout }));
    expect(await saved).toEqual({ status: "saved", revision: "saved" });
    reads.at(-1)!.finish(Response.json(next));
    await vi.waitFor(() => expect(revision()).toBe("saved"));
    const current = publicPlacementsSnapshot()!;
    expect(projectUIPlacements(current.layout, current.recommendation, macRegular)[0].entries?.[0].visibility).toBe("more");
    expect(projectUIPlacements(current.layout, current.recommendation, webRegular)[0].entries?.find((row) => row.id === tasks)?.visibility).toBe("hidden");
    expect(fetcher.mock.calls.filter(([url]) => url.includes("/navigation")).map(([url]) => url)).toEqual([path, path, path]);
  });

  it.each([
    { formFactor: "compact", expected: "web:compact" },
    { formFactor: "regular", scope: "compact", expected: "compact" },
    { formFactor: "compact", scope: "regular", expected: "regular" },
    { formFactor: "regular", scope: "global", expected: "global" },
  ] as const)("uses $expected when explicitly selected or editing the compact Web layout", async (options) => {
    const base = state();
    await load(base);
    const pending = patchPublicUIPlacements({
      base, formFactor: options.formFactor, operations: [hide], scope: "scope" in options ? options.scope : undefined,
    });
    expect(sent().operations).toEqual([{ ...hide, target: { ...hide.target, scope: options.expected } }]);
    writes[0].finish(unavailable());
    await pending;
  });

  it("rereads a 409, ignores edits in another client scope and replays only once", async () => {
    await load();
    const saving = edit();
    writes[0].finish(reject());
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(state("other-client", [bucket(macRegular, { limit: 1, order: [search, tasks] })])));
    await vi.waitFor(() => expect(writes).toHaveLength(2));
    expect(sent(1)).toEqual({ ...sent(), revision: "other-client" });
    writes[1].finish(reject("revision_conflict"));
    await vi.waitFor(() => expect(reads).toHaveLength(3));
    const latest = state("second-conflict");
    reads[2].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: "revision_conflict", latest });
    expect(writes).toHaveLength(2);
  });

  it.each([
    { name: "the edited property differs", op: hide, code: "revision_conflict", latest: state("changed", [bucket(webRegular, { entries: [{ id: tasks, visibility: "more" }] })]) },
    { name: "an inherited property differs", op: hide, code: "revision_conflict", latest: state("changed", [bucket("regular", { entries: [{ id: tasks, visibility: "more" }] })]) },
    { name: "the sparse override became explicit", op: hide, code: "revision_conflict", latest: state("changed", [bucket(webRegular, { entries: [{ id: tasks, visibility: "pinned" }] })]) },
    { name: "the order changed", op: move, code: "revision_conflict", latest: state("changed", [bucket(webRegular, { order: [search, tasks] })]) },
    { name: "the anchor is no longer available", op: move, code: "anchor_unavailable", latest: { ...state(), recommendation: { digest: "new", baseline: [bucket("global", { entries: [{ id: search, binding, visibility: "more" }] })] } } },
  ])("returns the canonical conflict when $name", async ({ op, code, latest }) => {
    await load();
    const saving = edit(state(), [op]);
    writes[0].finish(reject(code));
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: code, latest });
    expect(writes).toHaveLength(1);
  });

  it("can replay an anchored move after an unrelated visibility edit", async () => {
    await load();
    const saving = edit(state(), [move]);
    writes[0].finish(reject("revision_conflict"));
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(state("visibility-change", [bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }] })])));
    await vi.waitFor(() => expect(writes).toHaveLength(2));
    expect(sent(1).operations).toEqual(sent(0).operations);
    writes[1].finish(Response.json({ layout: state("moved").layout }));
    expect(await saving).toEqual({ status: "saved", revision: "moved" });
  });

  it("rereads a lost receipt and leaves its outcome unresolved", async () => {
    await load();
    const saving = edit();
    writes[0].fail(new TypeError("connection dropped"));
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    const latest = state("possibly-saved", [bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }] })]);
    reads[1].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: "outcome_unknown", latest });
    expect(writes).toHaveLength(1);
  });

  it("rereads when the receipt never arrives before the request deadline", async () => {
    await load();
    vi.useFakeTimers();
    const saving = edit();
    const { fail, init } = writes[0];
    init.signal?.addEventListener("abort", () => fail(new DOMException("aborted", "AbortError")), { once: true });
    await vi.advanceTimersByTimeAsync(READ_TIMEOUT_MS);
    expect(reads).toHaveLength(2);
    const latest = state("after-timeout");
    reads[1].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: "outcome_unknown", latest });
    expect(writes).toHaveLength(1);
  });

  it("keeps the newest canonical state when concurrent save receipts arrive out of order", async () => {
    const socket = await load();
    const first = edit();
    invalidate(socket);
    const nextBase = state("first-commit", [bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }] })]);
    reads[1].finish(Response.json(nextBase));
    await vi.waitFor(() => expect(revision()).toBe("first-commit"));
    const second = edit(nextBase, [limit]);
    const newest = state("second-commit", [bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }], limit: 0 })]);
    writes[1].finish(Response.json({ layout: newest.layout }));
    expect(await second).toEqual({ status: "saved", revision: "second-commit" });
    reads.at(-1)!.finish(Response.json(newest));
    await vi.waitFor(() => expect(revision()).toBe("second-commit"));
    writes[0].finish(Response.json({ layout: nextBase.layout }));
    expect(await first).toEqual({ status: "saved", revision: "first-commit" });
    expect(revision()).toBe("second-commit");
  });

  it.each([
    { hub_scope: "other-hub" },
    { manager_id: uIPlacementManagerID("other-owner") },
    { resign: true },
  ])("does not apply or replay a receipt after the active context changes (%j)", async (change) => {
    const base = state();
    await load(base);
    const saving = edit(base);
    if ("resign" in change) setPairedToken("test-session");
    hello(open(), { ...owner, ...change }, true);
    reads.at(-1)!.finish(response("other-owner"));
    writes[0].finish(reject("revision_conflict"));
    expect(await saving).toEqual({ status: "read_only", reason: "owner_changed" });
    expect(writes).toHaveLength(1);
    expect(reads).toHaveLength(2);
  });

  it("blocks an older Hub and a 503 carrier without falling back to old navigation writes", async () => {
    hello(open());
    expect(publicPlacementsReadOnly()).toBe("unsupported");
    expect(await edit()).toEqual({ status: "read_only", reason: "unsupported" });
    expect(reads).toHaveLength(0);
    expect(writes).toHaveLength(0);
    hello(open(), { ...owner });
    expect(publicPlacementsReadOnly()).toBe("owner_unavailable");
    expect(await edit()).toEqual({ status: "read_only", reason: "owner_unavailable" });
    expect(writes).toHaveLength(0);

    const socket = await load();
    expect(publicPlacementsReadOnly()).toBeUndefined();
    invalidate(socket);
    const saving = edit();
    writes[0].finish(unavailable());
    expect(await saving).toEqual({ status: "read_only", reason: "owner_unavailable" });
    expect(publicPlacementsReadOnly()).toBe("owner_unavailable");
    reads.at(-1)!.finish(Response.json(state("pre-outage")));
    await settle();
    expect(await edit()).toEqual({ status: "read_only", reason: "owner_unavailable" });
    expect(writes).toHaveLength(1);
    expect(revision()).toBe("first");

    invalidate(socket);
    const recovered = state("owner-returned");
    reads.at(-1)!.finish(Response.json(recovered));
    await vi.waitFor(() => expect(revision()).toBe("owner-returned"));
    expect(publicPlacementsReadOnly()).toBeUndefined();
    const editing = edit(recovered);
    expect(sent(1).revision).toBe("owner-returned");
    writes[1].finish(unavailable());
    await editing;
    expect(fetcher.mock.calls.filter(([url]) => url.includes("/navigation")).map(([url]) => url)).not.toContain("/api/v1/navigation");
  });

  it("blocks writing a same-owner cached revision when the fresh read answers 503", async () => {
    await load();
    hello(open(), { ...owner }, true);
    reads.at(-1)!.finish(unavailable());
    await vi.waitFor(async () => expect(await edit()).toEqual({ status: "read_only", reason: "owner_unavailable" }));
    expect(writes).toHaveLength(0);
    expect(revision()).toBe("first");
  });

  const adopt: UIPlacementEdit = {
    op: "adopt_recommendation", revision: uIPlacementRevision("first"), recommendation_digest: "recommended",
    confirmed: [{ target: { region_id, id: tasks }, leaf: "visibility" }],
  };

  it("sends only confirmed recommendation leaves and both preconditions at the default scope", async () => {
    await load();
    const saving = edit(state(), [adopt]);
    expect(sent()).toEqual({ owner, revision: "first", operations: [{
      ...adopt, confirmed: [{ target: { region_id, id: tasks, scope: webRegular }, leaf: "visibility" }],
    }] });
    writes[0].finish(Response.json({ layout: state("adopted").layout }));
    expect(await saving).toEqual({ status: "saved", revision: "adopted" });
  });

  it.each([
    { code: "revision_conflict", latest: state("unrelated-change") },
    { code: "recommendation_conflict", latest: state("first", [], "different-digest") },
  ])("requires fresh confirmation after a server $code, even when the edited leaf matches", async ({ code, latest }) => {
    await load();
    const saving = edit(state(), [adopt]);
    writes[0].finish(reject(code));
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(latest));
    expect(await saving).toEqual({ status: "conflict", reason: code, latest });
    expect(writes).toHaveLength(1);
  });

  it.each([
    { code: "revision_conflict", current: state("unrelated-change") },
    { code: "recommendation_conflict", current: state("first", [], "different-digest") },
  ])("does not send a preview with a stale local $code", async ({ code, current }) => {
    await load(current);
    const saving = edit(state(), [adopt]);
    await vi.waitFor(() => expect(reads).toHaveLength(2));
    reads[1].finish(Response.json(current));
    expect(await saving).toEqual({ status: "conflict", reason: code, latest: current });
    expect(writes).toHaveLength(0);
  });
});

describe("copying a region to another scope", () => {
  it("builds a batch for the explicit target with recognized shared entries and defined styles", async () => {
    const base = state("first", [
      bucket(webRegular, { entries: [{ id: tasks, visibility: "hidden" }], order: [search, tasks], limit: 0, variant: dense }),
    ]);
    base.layout.baseline[0].entries!.push({ id: future, binding, visibility: "pinned" });
    base.recommendation.variant_choices = [{ scope: macRegular, region_id, variants: [dense] }];
    const before = JSON.stringify(base);
    const copy = copyUIPlacementRegion(base, { region_id, from: webRegular, to: macRegular, entryIDs: [tasks, search] });
    expect(copy).toEqual({ scope: macRegular, operations: [hide, limit, variant, move] });
    expect(JSON.stringify(base)).toBe(before);

    await load(base);
    const saving = patchPublicUIPlacements({ base, formFactor: "regular", ...copy });
    expect(sent().operations.map((op) => "target" in op && op.target.scope)).toEqual(Array(4).fill(macRegular));
    writes[0].finish(Response.json({ layout: state("copied").layout }));
    await saving;
  });

  it("leaves inherited target styles and unmatched or unchanged entries alone", () => {
    const base = state("first", [bucket(macRegular, { limit: 2, variant: dense })]);
    expect(copyUIPlacementRegion(base, {
      region_id, from: webRegular, to: macRegular, entryIDs: [tasks, future],
    })).toEqual({ scope: macRegular, operations: [] });
  });

  it("omits styles and entries the destination does not offer", () => {
    const sourceOnly: UIPlacementBucket = bucket(webRegular, { variant: dense,
      entries: [{ id: future, binding: { hosts: ["web"] }, visibility: "pinned" }],
    });
    const base = state();
    base.layout.baseline.push(sourceOnly);
    expect(copyUIPlacementRegion(base, {
      region_id, from: webRegular, to: macRegular, entryIDs: [tasks, future],
    })).toEqual({ scope: macRegular, operations: [] });
  });
});
