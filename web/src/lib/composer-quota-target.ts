// What the composer quota ring stands for in one session: a single account, a gateway's account pool, or readings that
// are all out of date. Pure and loaded only with the lazy ring (zero FIRST_SCREEN_BUDGET impact).
//
// Whose quota it is comes from the hub's manager (`quota_route`, the binding dispatch uses), never from names or
// addresses: another account's quota is worse than none. Which windows count for a model, and which seats can take
// work, follow the manager's rules too (server/internal/assistant/models/headroom).
import { matchesComposerQuotaWindow, pickComposerQuotaWindow, type ComposerQuotaWindow } from "./composer-quota-window";
import { sameLauncherModel } from "./model-switch";
import { antigravityPoolFamily, canonicalLocalProvider } from "./panel-quotas";
import type { LauncherQuotaRoute } from "./types";
import { protectReserve, remainingPercent, SAMPLE_MAX_AGE_MS, type UnreadUsageSeat, type UsageAccount, type UsageSeat, type UsageWindow } from "./usage-windows";

export interface ComposerQuotaSession {
  machineId: string;
  machineName?: string;
  engine: string;
  /** The launcher's startup ID (PillSetup.provider). */
  launcher: string;
  /** `launcherQuotaRoute` of it. Undefined: not known, so only an account the hub bound to the launcher counts. */
  route?: LauncherQuotaRoute;
  /** Every ID the session's model is known by; empty while it is unknown. */
  modelIds: readonly string[];
  /** The model's name for people, while no ID is known. */
  model?: string;
}

/** When a resting seat can take work again. */
export interface QuotaRecovery {
  /** Absent when nothing says. */
  at?: string;
  /** Something else that holds the seat gave no time: `at` is the earliest it can be. */
  atLeast?: boolean;
}

/** One account's share of what the session can use now. */
export interface QuotaSeat {
  key: string;
  /** Absent for a seat the gateway lists without a reading. */
  account?: UsageAccount;
  /** The window that decides it: the exhausted one that resets last, else the chosen window. */
  window?: UsageWindow;
  /** What the provider reports as left in `window`. */
  remaining?: number;
  /** What can still be scheduled of it: `remaining` above the protection reserve. Absent while something other than its
   *  quota keeps the seat out. */
  headroom?: number;
  /** "unread": nothing says whether it can take work. "off": taken out of the pool on purpose, so not counted. */
  state: "available" | "cooling" | "paused" | "stale" | "unread" | "off";
  /** Its reading is out of date, whatever the gateway says of the seat. */
  stale?: boolean;
  recovery?: QuotaRecovery;
  /** The gateway itself says whether it can use the seat; else its windows are all that is known. */
  reported: boolean;
}

/** How a fresh reading is asked for: from this computer's own Antigravity, from the computers' collectors, or from what
 *  the hub last read of the gateway, which it reads on a schedule of its own. */
export type QuotaRefresh = "native" | "computers" | "gateway";

export type ComposerQuotaTarget =
  | { kind: "account"; account: UsageAccount; window: UsageWindow; /** Present for a gateway's account. */ seat?: QuotaSeat }
  | {
      kind: "pool";
      /** The gateway's name; "" when the answer does not tell it apart. */
      gateway: string;
      /** Available seats first, then cooling ones by recovery, paused, out of date, unread and off. */
      seats: QuotaSeat[];
      /** How many are in the pool: all but the ones that are off. */
      total: number;
      available: number;
      /** Equal-weight mean over the available seats of what they can still schedule, or of what they have left when not
       *  `reported`: 0 once every seat is known to rest, undefined while the readings do not say. */
      average?: number;
      /** The gateway says of every seat whether it can use it. */
      reported: boolean;
    }
  | { kind: "stale"; accounts: UsageAccount[]; /** Absent when no sample has a valid time. */ sampledAt?: string; refresh: QuotaRefresh };

const PROVIDER_MODELS: Record<string, RegExp | undefined> = {
  claude: /claude|opus|sonnet|haiku|fable/i,
  codex: /gpt|codex|(?:^|[\s/_-])o\d/i,
};
/** The agents' own names, which run on the computer's sign-in unless something says otherwise. */
const OWN_SIGN_IN = new Set(["claude", "claude-desktop", "codex", "codex-app", "agy", "antigravity"]);
/** Words of a window's name that tell no model apart (headroom.modelGroupFiller). */
const FILLER = new Set(["and", "models", "model", "the", "all", "other", "others"]);
const EFFORT_SUFFIX = /-(?:minimal|low|medium|high|xhigh|max|ultra)$/i;

/** The launcher's route as its manager resolved it. An older manager says nothing: then only an agent's own name without
 *  a gateway is taken for the computer's sign-in. Undefined while `launchers` is not read. */
export function launcherQuotaRoute(name: string, launchers?: readonly { name: string; base_url?: string; quota_route?: LauncherQuotaRoute }[]): LauncherQuotaRoute | undefined {
  const listed = launchers?.find((l) => l.name === name);
  return listed?.quota_route ?? (launchers && !listed?.base_url && OWN_SIGN_IN.has(name) ? { local: true } : undefined);
}

const time = (at?: string) => {
  const ms = at ? Date.parse(at) : NaN;
  return Number.isFinite(ms) ? ms : undefined;
};
const least = <T>(items: readonly T[], rank: (item: T) => number) => items.reduce((best, item) => (rank(item) < rank(best) ? item : best));
/** The latest of the valid times. */
const latest = (times: readonly (string | undefined)[]) => {
  const valid = times.filter((at): at is string => time(at) !== undefined);
  return valid.length ? least(valid, (at) => -time(at)!) : undefined;
};

/** Whether use of `model` counts against a window named `named` (headroom.WindowForModel). */
function namesModel(named: string, model: string): boolean {
  const n = named.trim().toLowerCase();
  const m = model.trim().toLowerCase();
  if (!m) return false;
  if (n.includes("-") && !/[ /]/.test(n)) return sameLauncherModel(n, m);
  return m.includes(n) || n.includes(m) || n.split(/[^\p{L}\p{N}]+/u).some((word) => word.length > 2 && !FILLER.has(word) && m.includes(word));
}

/** headroom.AccountWindowForModel: only Antigravity counts models in groups. */
function windowApplies(provider: string, w: UsageWindow, models: readonly string[]): boolean {
  if (provider === "antigravity" && w.model_scope) {
    const family = w.model_scope === "gemini" ? "gemini" : "claude_gpt";
    return models.some((m) => antigravityPoolFamily(m) === family);
  }
  const named = w.model?.trim();
  return !named || models.some((m) => (provider === "antigravity" ? sameLauncherModel(named, m) : namesModel(named, m)));
}

/** The windows a request for the model counts against. Its own exclusive window replaces the plan's of the same length. */
function applicableWindows(provider: string, windows: readonly UsageWindow[], models: readonly string[]): UsageWindow[] {
  const applies = windows.filter((w) => windowApplies(provider, w, models));
  const replaced = new Set(applies.filter((w) => w.model?.trim() && w.exclusive).map((w) => w.window_minutes));
  return applies.filter((w) => w.model?.trim() || !replaced.has(w.window_minutes));
}

/** A local account's windows: the plan's alone while it has one, as the sidebar ranks it, else the model's own pool. */
function localWindows(provider: string, account: UsageAccount, models: readonly string[]): UsageWindow[] {
  const windows = account.windows.filter((w) => !w.model_scope || windowApplies(provider, w, models));
  const plan = applicableWindows(provider, windows, models).filter((w) => !w.model?.trim() || w.exclusive);
  if (plan.length) return plan;
  const exact = windows.filter((w) => models.some((m) => m.toLowerCase() === w.model?.toLowerCase()));
  if (exact.length || provider !== "antigravity") return exact.length ? exact : applicableWindows(provider, windows, models);
  const family = models.map(antigravityPoolFamily).find(Boolean);
  return family ? windows.filter((w) => antigravityPoolFamily(w.model) === family) : [];
}

/** What the account's reading still says, once its windows are the model's: whether it is out of date, and the windows
 *  that have not started over. The manager can retire an old reading's windows, and then nothing derived from them counts. */
function reading(a: UsageAccount, windows: readonly UsageWindow[], now: number): { stale: boolean; windows: UsageWindow[] } {
  const tooOld = now - (time(a.sampled_at) ?? now) > SAMPLE_MAX_AGE_MS;
  const stale = Boolean(a.stale) || tooOld || now >= (time(a.stale_at) ?? Infinity);
  return { stale, windows: tooOld || (stale && a.hide_stale_windows) ? [] : windows.filter((w) => (time(w.resets_at) ?? Infinity) > now) };
}

const headroomOf = (w: UsageWindow) => remainingPercent(w.used_percent) - (protectReserve(w.protect_percent) ?? 0);

/** What the gateway says of using the seat for the model; `until` holds the end of each hold it named. */
function gatewayWord(seat: UsageSeat, modelIds: readonly string[]): { state?: UsageSeat["state"]; until: (string | undefined)[] } {
  if (!seat.state || seat.state === "disabled") return { state: seat.state, until: [] };
  const words: Pick<UsageSeat, "state" | "recovers_at">[] = [seat];
  // A roster has the model under its ID or a public alias. One that has it under neither does not offer it.
  if (seat.models?.length) {
    words.push(seat.models.find((m) => m.names.some((name) => modelIds.some((id) => sameLauncherModel(name, id)))) ?? { state: "paused" });
  }
  const state = ["paused", "unknown", "cooling"].find((s) => words.some((w) => w.state === s));
  return { state: state ?? (words.every((w) => w.state === "available") ? "available" : "unknown"), until: words.filter((w) => w.state === "cooling").map((w) => w.recovers_at) };
}

function quotaSeat(
  key: string, seat: UsageSeat, account: UsageAccount | undefined, { stale, windows }: { stale: boolean; windows: UsageWindow[] },
  modelIds: readonly string[], mode: ComposerQuotaWindow,
): QuotaSeat {
  const word = gatewayWord(seat, modelIds);
  const out: QuotaSeat = { key, account, state: "available", reported: Boolean(seat.state) };
  if (word.state === "disabled") return { ...out, state: "off" };
  if (stale) out.stale = true;
  // Any exhausted window keeps the seat out, whichever cycle the ring follows.
  const exhausted = windows.filter((w) => headroomOf(w) <= 0);
  const cycle = mode === "tightest" ? [] : windows.filter((w) => matchesComposerQuotaWindow(w, mode));
  if (exhausted.length) out.window = least(exhausted, (w) => -(time(w.resets_at) ?? 0));
  else if (windows.length) out.window = least(cycle.length ? cycle : windows, headroomOf);
  if (out.window) out.remaining = remainingPercent(out.window.used_percent);

  const resting = account?.use?.state === "cooling";
  if (word.state === "paused") out.state = "paused";
  else if (word.state === "cooling") out.state = "cooling";
  else if (word.state === "unknown" || stale) out.state = "stale";
  else if (exhausted.length || resting) out.state = "cooling";
  else if (!windows.length && !word.state) out.state = "unread";
  if (out.state === "cooling") {
    // The seat is back when its last hold ends: one without a time leaves the known ones a lower bound. An Antigravity
    // account's own time is the earliest over all its model groups, so it only stands in when nothing else holds the seat.
    const ends = [...word.until, ...exhausted.map((w) => w.resets_at)];
    const at = latest(ends.length ? ends : [account?.use?.cooling_until]);
    out.recovery = { at, ...(at && (!ends.length || ends.some((end) => time(end) === undefined)) ? { atLeast: true } : {}) };
  }
  if (out.window && (out.state === "available" || exhausted.length)) out.headroom = Math.max(0, headroomOf(out.window));
  return out;
}

const STATE_ORDER: QuotaSeat["state"][] = ["available", "cooling", "paused", "stale", "unread", "off"];
const seatOrder = (a: QuotaSeat, b: QuotaSeat) =>
  STATE_ORDER.indexOf(a.state) - STATE_ORDER.indexOf(b.state)
  || (b.headroom ?? -1) - (a.headroom ?? -1)
  || (time(a.recovery?.at) ?? Number.MAX_VALUE) - (time(b.recovery?.at) ?? Number.MAX_VALUE);

function staleTarget(accounts: UsageAccount[], refresh: QuotaRefresh): ComposerQuotaTarget {
  return { kind: "stale", accounts, sampledAt: latest(accounts.map((a) => a.sampled_at)), refresh };
}

function poolTarget(
  accounts: readonly UsageAccount[], unread: readonly UnreadUsageSeat[], s: ComposerQuotaSession, route: LauncherQuotaRoute, mode: ComposerQuotaWindow, now: number,
): ComposerQuotaTarget | undefined {
  // The provider and the name the model is counted under, as resolvePoolProvider decides them.
  const own = canonicalLocalProvider(s.engine);
  const counted = Object.entries(route.model_pools ?? {})
    .find(([model]) => s.modelIds.some((id) => sameLauncherModel(id, model) || sameLauncherModel(id.replace(EFFORT_SUFFIX, ""), model)))?.[1];
  const bridged = ["claude", "codex", "antigravity"].find((p) => p === canonicalLocalProvider(counted ?? ""));
  const provider = !route.provider || route.provider === "auto" ? bridged ?? own : canonicalLocalProvider(route.provider);
  // An empty name is one the manager does not send out: whose windows the model counts against is then not known.
  if (provider !== (bridged ?? own) || counted === "") return undefined;
  const known = s.modelIds.length ? s.modelIds : s.model ? [s.model] : [];
  const models = counted && !bridged ? [counted] : known;

  const seatIn = (a: UsageAccount) => a.seats?.find((seat) => seat.source === route.source);
  const rows = accounts.filter((a) => seatIn(a) && canonicalLocalProvider(a.provider) === provider);
  const listed = unread.filter((seat) => seat.source === route.source && canonicalLocalProvider(seat.provider) === provider);
  // A roster answers for a model's ID. Without one, nothing says which seats offer the model.
  if (!s.modelIds.length && [...rows.map(seatIn), ...listed].some((seat) => seat?.models?.length)) return undefined;
  const offers = (seat?: UsageSeat) => seat?.models?.some((m) => m.names.some((name) => known.some((id) => sameLauncherModel(name, id))));
  if (known.length && !counted && !known.some((m) => PROVIDER_MODELS[provider]?.test(m) ?? true) && ![...rows.map(seatIn), ...listed].some(offers)) return undefined;

  const seats = rows.flatMap((a): QuotaSeat[] => {
    // The model comes first: an account that only measures other models is no seat for this one, however old it is.
    const applicable = applicableWindows(provider, a.windows, models);
    const seat = seatIn(a)!;
    if (a.windows.length ? !applicable.length : !seat.state) return [];
    return [quotaSeat(a.id, seat, a, reading(a, applicable, now), s.modelIds, mode)];
  }).concat(listed.map((seat, i) => quotaSeat(`unread:${i}`, seat, undefined, { stale: false, windows: [] }, s.modelIds, mode))).sort(seatOrder);

  const pool = seats.filter((seat) => seat.state !== "off");
  if (pool.every((seat) => seat.state === "stale" || seat.state === "unread")) {
    const old = pool.flatMap((seat) => (seat.state === "stale" && seat.account ? [seat.account] : []));
    return old.length ? staleTarget(old, "gateway") : undefined;
  }
  const available = pool.filter((seat) => seat.state === "available");
  const reported = pool.every((seat) => seat.reported);
  const read = available.flatMap((seat) => (reported ? seat.headroom : seat.remaining) ?? []);
  const [only] = pool;
  if (pool.length === 1 && only.account && only.window && available.length) return { kind: "account", account: only.account, window: only.window, seat: only };
  return {
    kind: "pool",
    gateway: rows.find((a) => a.sources?.length === 1 && a.seats?.length === 1)?.sources?.[0] ?? "",
    seats, total: pool.length, available: available.length,
    average: read.length ? read.reduce((sum, h) => sum + h, 0) / read.length : pool.every((seat) => seat.state === "cooling" || seat.state === "paused") ? 0 : undefined,
    reported,
  };
}

/** The local accounts the launcher can run on, however old their readings are. One the hub bound to it leaves no room for
 *  another. Otherwise only the computer's own sign-in is taken, and only where it is known to be read on this computer. */
function ownAccounts(accounts: readonly UsageAccount[], s: ComposerQuotaSession, provider: string): UsageAccount[] {
  if (!["claude", "codex", "antigravity"].includes(provider)) return [];
  const local = accounts.filter((a) => a.local && canonicalLocalProvider(a.provider) === provider);
  const boundHere = (a: UsageAccount) => a.machine_launchers?.[s.machineId] ?? [];
  const bound = local.filter((a) => boundHere(a).includes(s.launcher));
  const profiles = provider === "antigravity" && (s.launcher.startsWith("agy@") || s.launcher === "agy" && local.some((a) => boundHere(a).some((name) => name.startsWith("agy@"))));
  if (bound.length || profiles || !s.route?.local) return bound;
  // An older hub names no computer: the account may then be this one's, unless its bindings are another computer's.
  const readHere = (a: UsageAccount) => (a.machines?.length ? a.machines.includes(s.machineName ?? "") : !Object.keys(a.machine_launchers ?? {}).length);
  return local.filter((a) => !boundHere(a).length && readHere(a));
}

function localTarget(accounts: readonly UsageAccount[], s: ComposerQuotaSession, mode: ComposerQuotaWindow, now: number): ComposerQuotaTarget | undefined {
  const provider = canonicalLocalProvider(s.engine);
  const models = [...s.modelIds, ...(s.model ? [s.model] : [])];
  // The model comes before the choice of account and its age, as in a pool.
  const readings = ownAccounts(accounts, s, provider).flatMap((account) => {
    const windows = localWindows(provider, account, models);
    return windows.length ? [{ account, ...reading(account, windows, now) }] : [];
  });
  const live = readings.filter((r) => !r.stale && r.windows.length);
  if (live.length === 1) return { kind: "account", account: live[0].account, window: pickComposerQuotaWindow(live[0].windows, mode)! };
  if (live.length || !readings.length || !readings.every((r) => r.stale)) return undefined;
  const old = readings.map((r) => r.account);
  const native = provider === "antigravity" && old.every((a) => a.machine_launchers?.[s.machineId]?.includes(s.launcher));
  return staleTarget(old, native ? "native" : "computers");
}

/** Resolves the ring for a session from the shared usage answer. Undefined draws nothing: no subscription quota, or no
 *  certain match. */
export function composerQuotaTarget(
  accounts: readonly UsageAccount[],
  unread: readonly UnreadUsageSeat[],
  s: ComposerQuotaSession,
  mode: ComposerQuotaWindow,
  now = Date.now(),
): ComposerQuotaTarget | undefined {
  if (s.route?.source) return poolTarget(accounts, unread, s, s.route, mode, now);
  return s.route && !s.route.local ? undefined : localTarget(accounts, s, mode, now);
}
