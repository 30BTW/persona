import { describe, expect, it } from "vitest";
import { composerQuotaTarget, launcherQuotaRoute, type ComposerQuotaSession, type ComposerQuotaTarget } from "./composer-quota-target";
import type { ComposerQuotaWindow } from "./composer-quota-window";
import type { UnreadUsageSeat, UsageAccount, UsageSeat, UsageSeatState, UsageWindow } from "./usage-windows";

const HOUR = 3_600_000;
const later = (hours: number) => new Date(Date.now() + hours * HOUR).toISOString();
const win = (label: "5h" | "7d", left: number, more: Partial<UsageWindow> = {}): UsageWindow => ({
  label, window_minutes: label === "5h" ? 300 : 10080, used_percent: 100 - left, resets_at: later(label === "5h" ? 2 : 48), ...more,
});
const POOL = "src-1";
/** An account of the usage source POOL, which says it can use it unless `place` says otherwise. */
const seat = (id: string, windows: UsageWindow[], place: Partial<UsageSeat> = {}, more: Partial<UsageAccount> = {}): UsageAccount => ({
  id, provider: "claude", name: `Seat ${id}`, sources: ["Relay"], sampled_at: new Date().toISOString(), windows,
  seats: [{ source: POOL, state: "available", ...place }], ...more,
});
const local = (id: string, windows: UsageWindow[], more: Partial<UsageAccount> = {}) => seat(id, windows, {}, { sources: undefined, seats: undefined, local: true, ...more });
const unread = (state: UsageSeat["state"], more: Partial<UnreadUsageSeat> = {}): UnreadUsageSeat => ({ source: POOL, provider: "claude", state, ...more });
const old = (hours: number) => ({ stale: true, sampled_at: later(-hours) });

const OPUS = ["opus", "claude-opus-5-6"];
const session: ComposerQuotaSession = { machineId: "m1", machineName: "Desk", engine: "claude", launcher: "work", modelIds: OPUS, route: { source: POOL, provider: "auto" } };
const resolve = (accounts: UsageAccount[], s: Partial<ComposerQuotaSession> = {}, mode: ComposerQuotaWindow = "tightest", left: UnreadUsageSeat[] = []) =>
  composerQuotaTarget(accounts, left, { ...session, ...s }, mode);

function pool(target: ComposerQuotaTarget | undefined) {
  if (target?.kind !== "pool") throw new Error(`expected a pool, got ${target?.kind}`);
  return target;
}
function single(target: ComposerQuotaTarget | undefined) {
  if (target?.kind !== "account") throw new Error(`expected an account, got ${target?.kind}`);
  return target;
}
function stale(target: ComposerQuotaTarget | undefined) {
  if (target?.kind !== "stale") throw new Error(`expected stale readings, got ${target?.kind}`);
  return target;
}
const states = (target: ComposerQuotaTarget | undefined) => Object.fromEntries(pool(target).seats.map((s) => [s.key, s.state]));

describe("a launcher's route", () => {
  it("is what its manager resolved, an empty one included", () => {
    expect(launcherQuotaRoute("claude", [{ name: "claude", quota_route: {} }])).toEqual({});
    expect(launcherQuotaRoute("work", [{ name: "work", base_url: "https://gateway.example.com", quota_route: { source: POOL } }])).toEqual({ source: POOL });
  });

  it("is only assumed local for an agent's own name without a gateway, once the list is read", () => {
    expect(launcherQuotaRoute("claude", [{ name: "claude" }])).toEqual({ local: true });
    expect(launcherQuotaRoute("codex", [])).toEqual({ local: true });
    expect(launcherQuotaRoute("claude")).toBeUndefined();
    expect(launcherQuotaRoute("claude", [{ name: "claude", base_url: "https://gateway.example.com" }])).toBeUndefined();
    expect(launcherQuotaRoute("work", [{ name: "work" }])).toBeUndefined();
  });
});

describe("a local account", () => {
  const plain = { launcher: "claude", route: { local: true } };

  it("is drawn with the window the choice picks", () => {
    const mine = local("mine", [win("5h", 58), win("7d", 90)]);
    expect(single(resolve([mine], plain))).toEqual({ kind: "account", account: mine, window: mine.windows[0] });
    expect(single(resolve([mine], plain, "7d")).window).toBe(mine.windows[1]);
  });

  it("stays blank when two match, and never takes a gateway's", () => {
    const mine = local("mine", [win("5h", 58)]);
    expect(single(resolve([mine, seat("a", [win("5h", 20)])], plain)).account.id).toBe("mine");
    expect(resolve([mine, local("other", [win("5h", 40)])], plain)).toBeUndefined();
    expect(resolve([seat("a", [win("5h", 20)])], plain)).toBeUndefined();
  });

  it("must be bound to the launcher when the hub bound it to any on that computer, or when the route is not known", () => {
    const mine = local("mine", [win("5h", 58)]);
    const bound = (name: string) => ({ ...mine, machine_launchers: { m1: [name] } });
    expect(resolve([bound("personal")], plain)).toBeUndefined();
    expect(single(resolve([bound("claude")], plain)).account.id).toBe("mine");
    expect(resolve([mine], { route: undefined })).toBeUndefined();
    expect(single(resolve([bound("work")], { route: undefined })).account.id).toBe("mine");
  });

  it("binds before it looks at the age: a bound account's old reading leaves no room for an unbound one", () => {
    const bound = (more: Partial<UsageAccount> = {}) => local("bound", [win("5h", 58)], { ...old(9), machine_launchers: { m1: ["claude"] }, ...more });
    const loose = local("loose", [win("5h", 20)]);
    for (const accounts of [[bound(), loose], [loose, bound()]]) expect(stale(resolve(accounts, plain)).accounts.map((a) => a.id)).toEqual(["bound"]);
    // Older than any account is kept for, or started over since: still not the other account's quota.
    expect(stale(resolve([bound(old(24 * 5)), loose], plain)).accounts.map((a) => a.id)).toEqual(["bound"]);
    expect(resolve([bound({ stale: false, sampled_at: later(0), windows: [win("5h", 58, { resets_at: later(-1) })] }), loose], plain)).toBeUndefined();
    expect(single(resolve([local("old", [win("5h", 58)], old(9)), loose], plain)).account.id).toBe("loose");
  });

  it("is never another computer's, even while this one's name is not loaded", () => {
    const theirs = local("theirs", [win("5h", 58)], { machines: ["Laptop"] });
    for (const machineName of ["Desk", "", undefined]) {
      expect(resolve([theirs], { ...plain, machineName })).toBeUndefined();
      expect(resolve([{ ...theirs, ...old(9) }], { ...plain, machineName })).toBeUndefined();
      expect(resolve([{ ...theirs, machines: undefined, machine_launchers: { m2: ["claude"] } }], { ...plain, machineName })).toBeUndefined();
    }
    expect(single(resolve([{ ...theirs, machines: ["Laptop", "Desk"] }], plain)).account.id).toBe("theirs");
    expect(single(resolve([{ ...theirs, machines: ["Laptop"], machine_launchers: { m1: ["claude"] } }], { ...plain, machineName: undefined })).account.id).toBe("theirs");
  });

  it("is the one that measures the session's model, before its age counts", () => {
    const agy = (id: string, scope: string, more: Partial<UsageAccount> = {}) => local(id, [win("7d", id === "g" ? 80 : 30, { model_scope: scope })], { provider: "antigravity", ...more });
    const s = (model: string) => ({ engine: "agy", launcher: "antigravity", route: { local: true }, modelIds: [model] });
    const both = [agy("g", "gemini"), agy("c", "claude/gpt")];
    expect(single(resolve(both, s("gemini-3.5-pro"))).account.id).toBe("g");
    expect(single(resolve(both, s("claude-opus-5-6"))).account.id).toBe("c");
    // An old reading of the other group says nothing of this model.
    expect(resolve([agy("g", "gemini", old(9))], s("claude-opus-5-6"))).toBeUndefined();
    expect(stale(resolve([agy("g", "gemini", old(9)), agy("c", "claude/gpt", old(8))], s("claude-opus-5-6"))).accounts.map((a) => a.id)).toEqual(["c"]);
    expect(single(resolve([agy("g", "gemini", old(9)), agy("c", "claude/gpt")], s("claude-opus-5-6"))).account.id).toBe("c");
  });

  it("counts a model's exclusive window instead of the plan's of the same length", () => {
    const mine = local("mine", [win("5h", 80), win("7d", 60), win("7d", 5, { model: "Opus", exclusive: true })]);
    expect(single(resolve([mine], plain)).window).toBe(mine.windows[2]);
    expect(single(resolve([mine], { ...plain, modelIds: ["claude-sonnet-5-6"] })).window).toBe(mine.windows[1]);
  });
});

describe("which quota a session draws on", () => {
  const relay = seat("a", [win("5h", 70)]);

  it("is the bound source's alone, whatever other gateways are called", () => {
    const twin = seat("t", [win("5h", 30)], { source: "src-2" });
    expect(single(resolve([twin, relay])).account).toBe(relay);
    expect(single(resolve([twin, relay], { route: { source: "src-2" } })).account).toBe(twin);
    expect(resolve([twin, relay], { route: { source: "src-3" } })).toBeUndefined();
  });

  it("is nothing for a direct API, whose launcher only looks like the gateway's", () => {
    const mine = local("mine", [win("5h", 58)]);
    expect(resolve([relay, mine], { route: {} })).toBeUndefined();
    expect(resolve([relay, { ...mine, machine_launchers: { m1: ["work"] } }], { route: {} })).toBeUndefined();
  });

  it("never falls back to an unbound local account", () => {
    const mine = local("mine", [win("5h", 58)]);
    expect(resolve([mine], {})).toBeUndefined();
    expect(resolve([mine, relay], { route: undefined })).toBeUndefined();
    expect(resolve([mine, relay], { route: undefined, launcher: "claude" })).toBeUndefined();
  });

  it("stays blank for a model whose pool has a name the manager does not send out", () => {
    const route = { source: POOL, provider: "claude", model_pools: { "claude-opus-5-6": "" } };
    expect(resolve([relay], { route })).toBeUndefined();
    expect(single(resolve([relay], { route, modelIds: ["claude-sonnet-5-6"] })).account).toBe(relay);
  });

  it("follows the provider the binding or the model's own pool names, and stays blank when they conflict", () => {
    const codex = seat("c", [win("5h", 40)], {}, { provider: "codex" });
    const gpt = { modelIds: ["gpt-6.2-sol"] };
    expect(single(resolve([relay, codex])).account).toBe(relay);
    expect(single(resolve([relay, codex], { ...gpt, engine: "codex" })).account).toBe(codex);
    expect(single(resolve([relay, codex], { ...gpt, route: { source: POOL, provider: "auto", model_pools: { "gpt-6.2-sol": "codex" } } })).account).toBe(codex);
    expect(resolve([relay, codex], { route: { source: POOL, provider: "codex" } })).toBeUndefined();
    expect(resolve([relay, codex], { ...gpt, route: { source: POOL, provider: "claude", model_pools: { "gpt-6.2-sol": "codex" } } })).toBeUndefined();
  });

  it("stays blank for another vendor's model unless a seat offers it", () => {
    const other = { modelIds: ["deepseek-chat"] };
    expect(resolve([relay], other)).toBeUndefined();
    const offering = seat("o", [win("5h", 30)], { models: [{ names: ["deepseek-chat"], state: "available" }] });
    expect(single(resolve([offering], other)).account).toBe(offering);
  });
});

describe("the windows of the session's model", () => {
  const agy = { engine: "agy", route: { source: POOL, provider: "antigravity" } };
  const group = (id: string, left: number, scope?: string, more: Partial<UsageAccount> = {}) =>
    seat(id, [win("7d", left, scope ? { model_scope: scope } : {})], {}, { provider: "antigravity", ...more });
  const gemini = { ...agy, modelIds: ["gemini-3.5-pro"] };
  const claude = { ...agy, modelIds: ["claude-opus-5-6"] };

  it("keeps Antigravity's two groups apart when only the account's name or group tells them", () => {
    const accounts = [group("g", 80, "gemini", { name: "Seat · Gemini" }), group("c", 0, "claude/gpt", { name: "Seat · Claude/GPT" })];
    expect(single(resolve(accounts, gemini)).account.id).toBe("g");
    const other = pool(resolve(accounts, claude));
    expect([other.available, other.total, other.seats[0].account?.id]).toEqual([0, 1, "c"]);
  });

  it("leaves accounts that only measure another model out before it judges how old they are", () => {
    const accounts = [group("g", 80, "gemini", old(9)), group("c", 60, "claude/gpt")];
    expect(single(resolve(accounts, claude)).account.id).toBe("c");
    expect(stale(resolve(accounts, gemini)).accounts.map((a) => a.id)).toEqual(["g"]);
  });

  it("does not apply Antigravity's grouping to another provider", () => {
    const mixed = seat("a", [win("7d", 70), win("7d", 0, { model: "gpt-6.2-mini" })], {}, { provider: "codex" });
    const target = single(resolve([mixed], { engine: "codex", modelIds: ["gpt-6.2-sol"] }));
    expect(target.window).toBe(mixed.windows[0]);
  });

  it("counts a model's own window next to the plan's, and an exclusive one instead of it", () => {
    const own = (more: Partial<UsageWindow>) => resolve([seat("a", [win("7d", 60), win("7d", 0, { model: "Opus", ...more })]), seat("b", [win("7d", 50)])]);
    expect(states(own({}))).toEqual({ b: "available", a: "cooling" });
    const swapped = seat("a", [win("7d", 0), win("7d", 40, { model: "Opus", exclusive: true })]);
    expect(single(resolve([swapped])).window).toBe(swapped.windows[1]);
    expect(states(resolve([swapped], { modelIds: ["claude-sonnet-5-6"] }))).toEqual({ a: "cooling" });
  });

  it("reads a pooled model under the name the gateway counts it by", () => {
    const counted = seat("a", [win("7d", 90), win("7d", 20, { model: "premium" })]);
    const route = { source: POOL, provider: "claude", model_pools: { "claude-opus-5-6": "premium" } };
    expect(single(resolve([counted], { route })).window).toBe(counted.windows[1]);
    expect(single(resolve([counted], { route, modelIds: ["claude-sonnet-5-6"] })).window).toBe(counted.windows[0]);
  });
});

describe("which seats are available", () => {
  it("follows the gateway's own word over what is left", () => {
    const target = resolve([
      seat("open", [win("5h", 60)]),
      seat("paused", [win("5h", 95)], { state: "paused" }),
      seat("resting", [win("5h", 90)], { state: "cooling", recovers_at: later(1) }),
      seat("off", [win("5h", 99)], { state: "disabled" }),
    ]);
    expect(states(target)).toEqual({ open: "available", resting: "cooling", paused: "paused", off: "off" });
    expect(pool(target)).toMatchObject({ gateway: "Relay", total: 3, available: 1, average: 60, reported: true });
  });

  it("asks for the model: held, not offered and usable ones", () => {
    const roster = (id: string, state: UsageSeatState, name = "claude-opus-5-6") =>
      seat(id, [win("5h", 80)], { models: [{ names: [name], state, ...(state === "cooling" ? { recovers_at: later(3) } : {}) }] });
    const accounts = [roster("yes", "available"), roster("held", "cooling"), roster("other", "available", "claude-haiku-5-5")];
    expect(states(resolve(accounts))).toEqual({ yes: "available", held: "cooling", other: "paused" });
    expect(pool(resolve(accounts)).seats[1].recovery?.at).toBe(accounts[1].seats![0].models![0].recovers_at);
  });

  it("finds a model in the roster under a public alias, and never counts a seat whose roster lacks it", () => {
    const roster = (id: string, ...names: string[]) => seat(id, [win("5h", 80)], { models: [{ names, state: "available" }] });
    const accounts = [roster("alias", "claude-opus-5-6", "opus"), roster("full", "claude-opus-5-6"), roster("private")];
    expect(states(resolve(accounts, { modelIds: ["opus"] }))).toEqual({ alias: "available", full: "paused", private: "paused" });
    expect(states(resolve(accounts, { modelIds: ["example/claude-opus-5-6[1m]"] }))).toEqual({ alias: "available", full: "available", private: "paused" });
    expect(pool(resolve([roster("other", "sonnet")], { modelIds: ["opus"] }))).toMatchObject({ available: 0, average: 0 });
    // With no ID there is nothing to look up.
    expect(resolve(accounts, { modelIds: [], model: "Opus 5.6" })).toBeUndefined();
  });

  it("needs quota left too", () => {
    const target = resolve([seat("a", [win("5h", 60)]), seat("spent", [win("5h", 0)]), seat("reserve", [win("5h", 10, { protect_percent: 90 })])]);
    expect(states(target)).toEqual({ a: "available", spent: "cooling", reserve: "cooling" });
    expect(pool(target).average).toBe(60);
  });

  it("counts out-of-date and unlisted seats in the total, apart from the available ones", () => {
    const target = resolve(
      [seat("a", [win("5h", 60)]), seat("old", [win("5h", 90)], {}, old(9)), seat("lost", [win("5h", 90)], { state: "unknown" })],
      {}, "tightest", [unread("available"), unread("paused"), unread("available", { source: "src-2" }), unread("available", { provider: "codex" })],
    );
    expect(states(target)).toEqual({ a: "available", "unread:0": "available", "unread:1": "paused", old: "stale", lost: "stale" });
    expect(pool(target)).toMatchObject({ total: 5, available: 2, average: 60 });
  });

  it("is told apart from mere quota readings when a source says nothing of scheduling", () => {
    const target = pool(resolve([seat("a", [win("5h", 60)], { state: undefined }), seat("b", [win("5h", 20)], { state: undefined }), seat("c", [], { state: undefined })]));
    expect(target).toMatchObject({ reported: false, total: 2, available: 2, average: 40 });
    expect(pool(resolve([seat("a", [win("5h", 60)]), seat("b", [win("5h", 20)], { state: undefined })])).reported).toBe(false);
    // The average is then of what is left, not of what the reserve leaves to schedule.
    const reserve = [win("5h", 60, { protect_percent: 80 })];
    expect(pool(resolve([seat("a", reserve, { state: undefined }), seat("b", [win("5h", 20)], { state: undefined })])).average).toBe(40);
    expect(pool(resolve([seat("a", reserve), seat("b", [win("5h", 20)])])).average).toBe(30);
  });

  it("does not claim an empty pool while some readings are too old to say", () => {
    expect(pool(resolve([seat("a", [win("5h", 0)]), seat("b", [win("5h", 90)], {}, old(9))])).average).toBeUndefined();
    expect(pool(resolve([seat("a", [win("5h", 0)]), seat("b", [win("5h", 90)], { state: "paused" })])).average).toBe(0);
  });

  it("draws one available account as itself, and one that rests as an empty pool", () => {
    const one = seat("a", [win("5h", 40), win("7d", 50, { protect_percent: 70 })]);
    const target = single(resolve([one]));
    expect([target.window, target.seat?.headroom, target.seat?.remaining]).toEqual([one.windows[1], 20, 50]);
    expect(single(resolve([one], {}, "5h")).window).toBe(one.windows[0]);
    expect(pool(resolve([seat("a", [win("5h", 0)])]))).toMatchObject({ total: 1, available: 0, average: 0 });
  });
});

describe("when a seat is back", () => {
  const recovery = (windows: UsageWindow[], place: Partial<UsageSeat> = {}, more: Partial<UsageAccount> = {}, s: Partial<ComposerQuotaSession> = {}) => pool(resolve([seat("a", windows, place, more)], s)).seats[0].recovery;

  it("is the latest known end of its exhausted windows, in either order", () => {
    const soon = win("5h", 0), late = win("7d", 0), blank = win("7d", 0, { resets_at: undefined }), broken = win("7d", 0, { resets_at: "soon" });
    expect(recovery([soon, late])).toEqual({ at: late.resets_at });
    expect(recovery([late, soon])).toEqual({ at: late.resets_at });
    for (const windows of [[soon, blank], [blank, soon], [soon, broken], [broken, soon]]) expect(recovery(windows)).toEqual({ at: soon.resets_at, atLeast: true });
    expect(recovery([blank])).toEqual({ at: undefined });
    expect(pool(resolve([seat("a", [blank, soon])])).seats[0].window).toBe(soon);
  });

  it("waits for the gateway's own hold as well", () => {
    const until = later(5), short = win("5h", 0);
    expect(recovery([short], { state: "cooling", recovers_at: until })).toEqual({ at: until });
    expect(recovery([win("5h", 80)], { state: "cooling", recovers_at: until })).toEqual({ at: until });
    expect(recovery([win("5h", 80)], { state: "cooling" })).toEqual({ at: undefined });
    expect(recovery([short], { state: "cooling" })).toEqual({ at: short.resets_at, atLeast: true });
  });

  it("is only a lower bound while a hold of its own on the model gives no time", () => {
    const held = (recovers_at?: string): Partial<UsageSeat> => ({ models: [{ names: ["claude-opus-5-6"], state: "cooling", recovers_at }] });
    const short = win("5h", 0), until = later(5);
    expect(recovery([short], held())).toEqual({ at: short.resets_at, atLeast: true });
    expect(recovery([short], held(until))).toEqual({ at: until });
    expect(recovery([win("5h", 80)], { ...held(), state: "cooling", recovers_at: until })).toEqual({ at: until, atLeast: true });
    expect(recovery([win("5h", 80)], held())).toEqual({ at: undefined });
  });

  it("does not take the account's earliest recovery for this model's", () => {
    const mine = win("7d", 0, { model_scope: "claude/gpt" });
    const other = win("7d", 0, { model_scope: "gemini", resets_at: later(1) });
    const agy = { provider: "antigravity", use: { state: "cooling", cooling_until: other.resets_at } };
    const s = { engine: "agy", route: { source: POOL }, modelIds: ["claude-opus-5-6"] };
    expect(recovery([other, mine], {}, agy, s)).toEqual({ at: mine.resets_at });
    expect(recovery([mine, other], {}, agy, s)).toEqual({ at: mine.resets_at });
    // With no word of this model's window, the account's own time is only the earliest it can be.
    expect(recovery([other, win("7d", 30, { model_scope: "claude/gpt" })], {}, agy, s)).toEqual({ at: other.resets_at, atLeast: true });
  });
});

describe("an out-of-date seat next to live ones", () => {
  const agy = { engine: "agy", route: { source: POOL }, modelIds: ["gemini-3.5-pro"] };
  const old5 = (place: Partial<UsageSeat>, more: Partial<UsageAccount> = {}) =>
    seat("old", [win("7d", 0, { model_scope: "gemini" })], place, { ...old(9), provider: "antigravity", hide_stale_windows: true, use: { state: "cooling", cooling_until: later(1) }, ...more });
  const live = seat("live", [win("7d", 70, { model_scope: "gemini" })], {}, { provider: "antigravity" });

  it("keeps its name and age, but neither the retired windows nor what they say of its recovery", () => {
    const gone = old5({});
    const target = pool(resolve([gone, live], agy));
    expect(target).toMatchObject({ total: 2, available: 1, average: 70 });
    expect(target.seats[1]).toEqual({ key: "old", account: gone, state: "stale", stale: true, reported: true });
    const due = { ...old5({}, { stale: false, stale_at: later(-1), sampled_at: later(-7) }) };
    expect(pool(resolve([due, live], agy)).seats[1]).toEqual({ key: "old", account: due, state: "stale", stale: true, reported: true });
  });

  it("still has the gateway's own word on it", () => {
    const until = later(3);
    for (const recovers_at of [until, undefined]) {
      const held = old5({ state: "cooling", recovers_at });
      expect(pool(resolve([held, live], agy)).seats[1]).toEqual({ key: "old", account: held, state: "cooling", stale: true, reported: true, recovery: { at: recovers_at } });
    }
    const paused = old5({ state: "paused" });
    expect(pool(resolve([paused, live], agy)).seats[1]).toEqual({ key: "old", account: paused, state: "paused", stale: true, reported: true });
  });

  it("belongs to the model by the windows it had", () => {
    expect(states(resolve([old5({}, { windows: [win("7d", 40, { model_scope: "claude/gpt" })] }), live, { ...live, id: "live2" }], agy))).toEqual({ live: "available", live2: "available" });
  });

  it("keeps its faded windows when the manager does not retire them", () => {
    expect(pool(resolve([old5({}, { hide_stale_windows: undefined }), live], agy)).seats[1]).toMatchObject({ state: "stale", remaining: 0 });
  });
});

describe("only out-of-date readings", () => {
  it("dates them by the newest valid sample, wherever it stands", () => {
    const [a, b] = [seat("a", [win("5h", 60)], {}, old(9)), seat("b", [win("5h", 20)], {}, old(7))];
    const bad = seat("c", [win("5h", 20)], {}, { stale: true, sampled_at: "" });
    for (const accounts of [[bad, a, b], [b, a, bad]]) expect(stale(resolve(accounts)).sampledAt).toBe(b.sampled_at);
    expect(stale(resolve([bad, { ...bad, id: "d", sampled_at: "yesterday" }]))).toMatchObject({ sampledAt: undefined, refresh: "gateway" });
  });

  it("go stale by their own deadline between two answers", () => {
    expect(resolve([seat("a", [win("5h", 60)], {}, { stale_at: later(-1) })])?.kind).toBe("stale");
  });

  it("ask the native check only for the launcher the hub bound them to on this computer", () => {
    const agy = { engine: "agy", launcher: "agy", route: { local: true }, modelIds: ["gemini-3.5-pro"] };
    const mine = (machines: Record<string, string[]>) => local("mine", [win("7d", 60)], { ...old(9), provider: "antigravity", machine_launchers: machines });
    expect(stale(resolve([mine({ m1: ["agy"] })], agy)).refresh).toBe("native");
    expect(stale(resolve([{ ...mine({ m2: ["agy"] }), machines: ["Desk", "Laptop"] }], agy)).refresh).toBe("computers");
    for (const machines of [undefined, ["Laptop"]]) expect(resolve([{ ...mine({ m2: ["agy"] }), machines }], agy)).toBeUndefined();
    expect(stale(resolve([local("mine", [win("5h", 60)], old(9))], { route: { local: true } })).refresh).toBe("computers");
  });

  it("read the gateway's latest for its account, even when another computer is signed in to it too", () => {
    const shared = seat("a", [win("7d", 60)], {}, { ...old(9), provider: "antigravity", local: true, machine_launchers: { m1: ["agy"], m2: ["agy"] } });
    expect(stale(resolve([shared], { engine: "agy", launcher: "agy", modelIds: ["gemini-3.5-pro"] })).refresh).toBe("gateway");
  });
});
