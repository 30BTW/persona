// @vitest-environment jsdom
// The states of a bot kept to Orca and of its chats (docs/web/web.md "Bots kept to Orca"), against a plain model of what the hub
// has told: random orders of a block and its end, rows, chats, cards, refusals, old copies and reloads, with the bot of the same
// id on another computer. A failure prints its seed and the shortest order that shows it.
import { afterAll, beforeEach, expect, it } from "vitest";
import { minimizeCounterexample, runMbt, type MbtModel } from "../test/mbt-engine";
import type { AgentSession } from "./agents";
import { setToken } from "./api";
import { resetBotBlockedForTests } from "./bot-blocked";
import { again, botNews, shut } from "./bot-shut";
import type { Interaction, Session } from "./types";

// the same bot id twice: the one on m1 was found, the one on m2 registered by hand, so its row says nothing of it when open
const MIDS = ["m1", "m2"] as const, CHATS = ["home", "side"] as const;
type Mid = (typeof MIDS)[number];
type Does = "rule" | "row" | "row without an id" | "row read late" | "chats" | "card" | "refusal" | "reload";
interface Action { does: Does; mid: Mid }
/** What a page may go by, for one computer. `of`: this page has seen whose chat it is. `by`: that was known of the shut one. */
interface Chat { shut: boolean; waits: boolean; listed: boolean; of: boolean; by: boolean }
interface Told { ruled: boolean; blocked: boolean; row: boolean; chats: Record<string, Chat> }
type State = Record<Mid, Told>;
type Seen = { shut: string[]; again: string[] };

const ROW = { m1: "bot_found:endpoint", m2: "bot_hand:endpoint" };
const row = (mid: Mid, blocked: boolean, id = true) => ({
  id: ROW[mid], title: "Helper",
  ...((blocked || mid === "m1") && { bot: { machineId: mid, status: "idle", ...(id && { botId: "b1" }), ...(blocked ? { blocked } : { sessionId: "home" }) } }),
}) as AgentSession;
const chat = (mid: Mid, sid: string) => ({ machine_id: mid, session_id: sid, bot: { id: "b1", name: "Helper" } }) as Session;
const each = (told: Told, change: (sid: string, c: Chat) => Partial<Chat>): Told => ({ ...told, chats: Object.fromEntries(Object.entries(told.chats).map(([sid, c]) => [sid, { ...c, ...change(sid, c) }])) });
const OPEN = { shut: false, waits: false, listed: false, by: false }, SHUT = { shut: true, waits: false, listed: false };
/** A hub that has the rule lists no chat of the bot and refuses it; one that does not refuses nothing. */
const can = (told: Told, does: Does) => (["card", "refusal", "row without an id"].includes(does) ? told.ruled : does !== "chats" || !told.ruled);

/** The rules, as the document has them. */
function rules(state: State, { does, mid }: Action): State {
  const was = state[mid], now = (told: Told): State => ({ ...state, [mid]: told });
  if (!can(was, does)) return state;
  switch (does) {
    case "rule": return now({ ...was, ruled: !was.ruled });
    case "row without an id": return now({ ...was, row: true }); // whose it is, nobody knows
    case "row read late": return state;
    case "row":
      if (was.ruled) return now({ ...each(was, (_, c) => ({ waits: false, ...(!was.blocked && c.of && { ...SHUT, by: true }) })), blocked: true, row: true });
      return now({ ...each(was, (sid, c) => (mid === "m1" && sid === "home" ? OPEN : !was.blocked || !c.shut || !c.by ? {} : c.listed ? OPEN : { waits: true })), blocked: false, row: false });
    case "chats": return now(each(was, () => (was.blocked ? { ...SHUT, listed: true, of: true, by: true } : { ...OPEN, of: true })));
    case "card": return now(each(was, (sid) => (sid === "side" ? { ...SHUT, by: true } : {})));
    case "refusal": return now(each(was, (sid, c) => (sid === "home" ? { ...SHUT, by: c.by || c.of } : {})));
    case "reload": return Object.fromEntries(MIDS.map((m) => [m, each(state[m], () => ({ listed: false, of: false }))])) as unknown as State;
  }
}

const rows = new Map<Mid, AgentSession>(); // the copy a list still holds
function tell({ does, mid }: Action, told: Told) {
  const { ruled } = told;
  if (!can(told, does)) return;
  if (does === "row" || does === "row without an id") {
    rows.set(mid, row(mid, ruled, does === "row"));
    botNews({ rows: [rows.get(mid)!] });
  } else if (does === "row read late") botNews({ rows: rows.has(mid) ? [rows.get(mid)!] : [] });
  else if (does === "chats") botNews({ chats: CHATS.map((sid) => chat(mid, sid)) });
  else if (does === "card") botNews({ cards: [{ id: `i-${mid}`, machine_id: mid, session_id: "side", bot: { id: "b1", name: "Helper", blocked: true } } as Interaction] });
  else if (does === "refusal") botNews({ refused: `/sessions/${mid}/home/items` });
  else if (does === "reload") { rows.clear(); resetBotBlockedForTests(); }
}
const page = (): Seen => ({ shut: [...shut.keys()].sort(), again: [...again].sort() });
const expected = (state: State): Seen => ({
  shut: MIDS.flatMap((mid) => [...(state[mid].row ? [ROW[mid]] : []), ...CHATS.filter((sid) => state[mid].chats[sid]!.shut).map((sid) => `${mid}/${sid}`)]).sort(),
  again: MIDS.flatMap((mid) => CHATS.filter((sid) => state[mid].chats[sid]!.waits).map((sid) => `${mid}/${sid}`)).sort(),
});

const hits: Record<string, number> = {};
const model: MbtModel<State, Action, Seen> = {
  name: "bot kept to Orca",
  initial: () => {
    localStorage.clear();
    rows.clear();
    resetBotBlockedForTests();
    const told = (): Told => ({ ruled: false, blocked: false, row: false, chats: Object.fromEntries(CHATS.map((sid) => [sid, { ...OPEN, of: false }])) });
    return { m1: told(), m2: told() };
  },
  actions: (state) => MIDS.flatMap((mid) => (["rule", "row", "row", "row read late", "reload", "chats", "chats", "card", "refusal", "row without an id"] as const).filter((does) => can(state[mid], does)).map((does) => ({ does, mid }))),
  step: (state, action) => {
    tell(action, state[action.mid]);
    return { state: rules(state, action), observed: page() };
  },
  reference: (state, action) => expected(rules(state, action)),
  invariants: ({ stateBefore, stateAfter, action: { does, mid }, observed, expected: want, trace }) => {
    const before = trace.at(-2)?.observed ?? { shut: [], again: [] }, wrong: string[] = [];
    const opened = before.shut.filter((k) => !observed.shut.includes(k)), closed = observed.shut.filter((k) => !before.shut.includes(k)), ours = (k: string) => k === ROW[mid] || k.startsWith(`${mid}/`);
    for (const [name, on] of [["opened", opened.length], ["closed", closed.length], ["waits", observed.again.length], ["by hand", mid === "m2" && opened.includes(ROW.m2)], ["ends unseen", does === "row" && !stateBefore[mid].ruled && before.again.length < observed.again.length]] as const) if (on) hits[name] = (hits[name] ?? 0) + 1;
    if (JSON.stringify(observed) !== JSON.stringify(want)) wrong.push(`page has ${JSON.stringify(observed)}, the rules say ${JSON.stringify(want)}`);
    if (![...opened, ...closed].every(ours)) wrong.push("the bot of the same id on the other computer changed");
    if (opened.length && (stateBefore[mid].ruled || !["row", "chats"].includes(does))) wrong.push("opened without a word that it is open");
    if (closed.length && (!stateBefore[mid].ruled && !stateBefore[mid].blocked)) wrong.push("closed without a word that it is blocked");
    if (!observed.again.every((k) => observed.shut.includes(k) && !stateAfter[k.split("/")[0] as Mid].blocked)) wrong.push("waits for a chat that is open, or of a bot that is blocked");
    return wrong;
  },
};

beforeEach(() => setToken("t1"));
afterAll(() => localStorage.clear());

it("goes by what the hub said last, in any order", () => {
  for (let seed = 1; seed <= 300; seed++) {
    const result = runMbt(model, seed, { steps: 40 });
    if (!result.ok) {
      const least = minimizeCounterexample(model, result.steps.map((s) => s.action));
      expect.fail(`seed ${seed}: ${result.violation?.message}\n${least.minimized.map((a) => `${a.does} ${a.mid}`).join(", ")}`);
    }
    // whatever came before: once the rule is gone, the row and then the chats open everything
    const last = result.steps.at(-1)!.stateAfter;
    for (const mid of MIDS) {
      tell({ does: "row", mid }, { ...last[mid], ruled: false });
      for (const sid of CHATS) if (last[mid].blocked && last[mid].chats[sid]!.by && shut.has(`${mid}/${sid}`)) expect(again.has(`${mid}/${sid}`), `seed ${seed}: ${mid}/${sid} is closed and nobody asks for it`).toBe(true);
      tell({ does: "chats", mid }, { ...last[mid], ruled: false });
    }
    expect(page(), `seed ${seed}`).toEqual({ shut: [], again: [] });
  }
  for (const [name, least] of Object.entries({ opened: 300, closed: 300, waits: 300, "by hand": 50, "ends unseen": 50 })) expect(hits[name] ?? 0, name).toBeGreaterThan(least);
});
