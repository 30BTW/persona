import type { Page } from "@playwright/test";
import type { Item } from "../../src/lib/types";
import { AT, MACHINE, MAIN_ID, expect, test, type OpenAppFn } from "./fixtures/mock-hub";

// The hub names a chat's history anew while the reader is far above its newest page: only the end changed, so the rows
// they read stay where they are, opened as they were (docs/web/web.md). Safari's engine, on a computer
// that has it: PERSONA_UI_E2E_BROWSER=webkit npx playwright test e2e/ui/chat-history-rewrite.spec.ts

type Row = Item & { ts: string };
const items = (turns: number, long?: { turn: number; steps: number }): Row[] => {
  const out: Row[] = [];
  for (let turn = 1; turn <= turns; turn++) {
    const add = (second: number, item: Omit<Item, "seq" | "ts">) => out.push({ ...item, seq: out.length + 1, ts: new Date(Date.parse(AT) + (turn * 60 + second) * 1000).toISOString() });
    add(0, { id: `u${turn}#0`, role: "user", kind: "text", text: `Question ${turn}: what does this step do?` });
    add(2, { id: `t${turn}#0`, role: "assistant", kind: "thinking", text: `Thinking about step ${turn}. `.repeat(12) });
    for (let part = 1; part <= (long?.turn === turn ? long.steps : 2); part++) {
      add(3 + part, { id: `c${turn}-${part}#0`, role: "assistant", kind: "tool_use", tool_use_id: `call-${turn}-${part}`, tool_name: "Bash", tool_input: { command: `echo step ${turn} part ${part}` } });
      add(4 + part, { id: `r${turn}-${part}#0`, role: "user", kind: "tool_result", tool_use_id: `call-${turn}-${part}`, text: `output ${turn}.${part}` });
    }
    add(long?.turn === turn ? 59 : 20, { id: `a${turn}#0`, role: "assistant", kind: "text", text: `Answer ${turn}. ${"It explains the step in a few plain sentences. ".repeat(6)}` });
  }
  return out;
};

/** A finished turn's steps as one placeholder, as the hub sends them until they are opened. */
const folded = (all: Row[]): Row[] => all.flatMap((item): Row[] => {
  if (!/(^|-)[tcr]\d/.test(item.id)) return [item];
  if (!/(^|-)t\d/.test(item.id)) return [];
  const turn = /\d+/.exec(item.id)![0], steps = all.filter((step) => new RegExp(`(^|-)[tcr]${turn}(-|#)`).test(step.id)), last = steps.at(-1)!;
  return [{ id: `fold:${item.id}`, seq: item.seq, ts: item.ts, role: "assistant", kind: "fold", fold: { items: steps.length, tools: 2, thoughts: 1, through_seq: last.seq, through_id: last.id } } as Row];
});

/** The chat over a hub that pages as the real one does: the newest two turns, then ten at a time. */
async function openChat(openApp: OpenAppFn, turns: number, folds = false, all = items(turns)) {
  const hub = { all, history: "first", reads: [] as string[], answer: undefined as undefined | (() => Promise<void>) };
  let send: ((message: Record<string, unknown>) => void) | undefined;
  const page = await openApp({
    path: `/persona/${MAIN_ID}`, viewport: { width: 1000, height: 760 },
    onSocketMessage: (_, reply) => { send = reply; },
    api: ({ path, search }) => {
      if (path !== `/sessions/${MACHINE.id}/${MAIN_ID}/items`) return undefined;
      const query = new URLSearchParams(search);
      if (query.get("user_inputs") === "1") return undefined;
      if (query.get("from_seq")) {
        const steps = hub.all.filter((item) => item.seq >= Number(query.get("from_seq")) && item.seq <= Number(query.get("through_seq")));
        hub.reads.push("steps");
        return { body: { items: steps, history: hub.history } };
      }
      const before = Number(query.get("before_seq") ?? Infinity);
      hub.reads.push(Number.isFinite(before) ? "older" : "newest");
      const range = (folds ? folded(hub.all) : hub.all).filter((item) => item.seq < before);
      const starts = range.filter((item) => item.kind === "text" && item.role === "user");
      const first = starts.at(Number.isFinite(before) ? -10 : -2)?.seq ?? range[0]?.seq ?? 0;
      const shown = range.filter((item) => item.seq >= first);
      return { body: { items: shown, history: hub.history, from_seq: first - 1, to_seq: shown.at(-1)?.seq ?? 0, has_more: shown.length < range.length } };
    },
  });
  await page.route(`**/sessions/${MACHINE.id}/${MAIN_ID}/items?**before_seq=**`, async (route) => { await hub.answer?.(); await route.fallback(); });
  await expect(page.locator("[data-chat-scroll]")).toContainText(`Answer ${turns}.`);
  await expect.poll(() => Boolean(send)).toBe(true);
  // A short chat pages up by itself first: wait until it asks for nothing more. Safari's engine sometimes rests a few
  // hundred px above the end then, a fault of its own; these tests start at the end.
  let asked = -1;
  await expect.poll(async () => {
    const before = asked;
    asked = hub.reads.length;
    await page.evaluate(() => { const view = document.querySelector("[data-chat-scroll]")!; view.scrollTop = view.scrollHeight; });
    return before === asked && await toEnd(page) <= 2;
  }, { intervals: [400] }).toBe(true);
  // WebKit tells of a scroll a frame later: one still on its way would make the first step up look like a step down.
  await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
  /** One more line at the end, told by the socket. */
  const say = (text: string, role: Item["role"] = "assistant") => {
    const last = hub.all.at(-1)!;
    const next: Row = { id: `said-${last.seq}#0`, seq: last.seq + 1, role, kind: "text", text, ts: new Date(Date.parse(last.ts) + 1000).toISOString() };
    hub.all = [...hub.all, next];
    send!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: hub.history, from_seq: last.seq, to_seq: next.seq, items: [next] });
  };
  /** The history under a new name with `next` in it, told by the socket. */
  const rewrite = async (next: Row[]) => {
    hub.all = next;
    hub.history = "second";
    hub.reads = [];
    const last = next.at(-1)!;
    send!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: "second", from_seq: last.seq - 1, to_seq: last.seq, items: [last] });
    await expect.poll(() => hub.reads.length).toBeGreaterThan(0);
    await page.waitForTimeout(500); // the page lands, its rows are measured
  };
  return { page, hub, rewrite, say };
}

/** Pages up until a question is loaded, puts it 120 px under the view's top and opens its steps and its thought. */
async function readAt(page: Page, turn: number) {
  await expect.poll(() => page.evaluate((question) => {
    const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
    const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.textContent?.includes(question));
    view.dispatchEvent(new WheelEvent("wheel", { deltaY: -200, bubbles: true }));
    if (!row) view.scrollTop = Math.max(0, view.scrollTop - 500);
    else view.scrollTop += row.getBoundingClientRect().top - view.getBoundingClientRect().top - 120;
    return row ? Math.round(row.getBoundingClientRect().top - view.getBoundingClientRect().top) : null;
  }, `Question ${turn}:`), { intervals: [80], timeout: 20_000 }).toBe(120);
  const line = page.locator("[data-line]", { hasText: `Question ${turn}:` });
  await line.locator("[data-work-group] > button").first().click();
  await line.locator("[data-thinking] [role=button]").click();
  await expect(line.locator("[data-thinking] [aria-expanded=true]")).toBeVisible();
  await page.waitForTimeout(700); // the folds have run
}

/** Where a question is under the view's top, and what is open in its exchange. */
const place = (page: Page, turn: number) => page.evaluate((question) => {
  const view = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
  const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.textContent?.includes(question));
  return {
    top: row ? row.getBoundingClientRect().top - view.getBoundingClientRect().top : null,
    open: [...(row?.closest("[data-line]")?.querySelectorAll("[aria-expanded=true]") ?? [])].map((el) => el.textContent?.slice(0, 40)),
  };
}, `Question ${turn}:`);
const toEnd = (page: Page) => page.evaluate(() => { const v = document.querySelector("[data-chat-scroll]")!; return v.scrollHeight - v.clientHeight - v.scrollTop; });

const again = (all: Row[], turn: number) => all.map((item) => (new RegExp(`^[cra]${turn}(-|#)`).test(item.id)
  ? { ...item, id: `again-${item.id}`, ...(item.id === `a${turn}#0` ? { text: `Answer ${turn}, written again. Done.` } : {}) } : item));

/** The same history under other ids and line numbers, as when a runtime's own items give way to its transcript. */
const renamed = (all: Row[]): Row[] => all.map((item) => ({ ...item, id: `new-${item.id}`, seq: item.seq + 1000, ...(item.tool_use_id ? { tool_use_id: `new-${item.tool_use_id}` } : {}) }));
/** Ids that are only line numbers, as several runtimes make them. */
const lined = (all: Row[]): Row[] => all.map((item, line) => ({ ...item, id: `${line + 1}#0`, seq: line + 1 }));
const without = (all: Row[], turn: number) => all.filter((item) => !new RegExp(`^[utcra]${turn}(-|#)`).test(item.id));

for (const turns of [14, 40]) { // drawn whole, and as a window of rows
  test(`${turns} turns: a history told under other ids and lines keeps the reader's place and what they opened`, async ({ openApp }) => {
    const { page, hub, rewrite, say } = await openChat(openApp, turns);
    await readAt(page, turns - 10);
    const before = await place(page, turns - 10);
    await rewrite(renamed(hub.all));
    await expect.poll(async () => (await place(page, turns - 10)).open).toEqual(before.open);
    expect(Math.abs((await place(page, turns - 10)).top! - before.top!)).toBeLessThanOrEqual(2);
    await page.waitForTimeout(1500); // the hold on the row has ended
    expect(Math.abs((await place(page, turns - 10)).top! - before.top!)).toBeLessThanOrEqual(2);
    // nothing new came in, and then something does
    await expect(page.locator("[data-jump-pill]")).not.toContainText("New messages");
    say("Something new.");
    await expect(page.locator("[data-jump-pill]")).toContainText("New messages");
    expect(Math.abs((await place(page, turns - 10)).top! - before.top!)).toBeLessThanOrEqual(2);
    await page.locator("[data-jump-pill]").click();
    await expect(page.locator("[data-answer]", { hasText: "Something new." })).toBeInViewport();
  });

  test(`${turns} turns: steps the hub folds stay open too, and are there when the new history shows`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns, true);
    await readAt(page, turns - 10);
    const before = await place(page, turns - 10);
    expect(before.open.length).toBeGreaterThanOrEqual(2);
    await rewrite(renamed(hub.all));
    await expect.poll(async () => (await place(page, turns - 10)).open).toEqual(before.open);
    expect(Math.abs((await place(page, turns - 10)).top! - before.top!)).toBeLessThanOrEqual(2);
    expect(hub.reads.filter((read) => read === "steps")).toHaveLength(1);
    await expect(page.locator("[data-line]", { hasText: `Question ${turns - 10}:` }).locator("[data-action-row]")).toHaveCount(2);
  });

  test(`${turns} turns: ids that are line numbers do not open another row, nor take its place`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns, false, lined(items(turns)));
    await readAt(page, turns - 8);
    const before = await place(page, turns - 8);
    await rewrite(lined(hub.all.slice(7 * 3))); // the first three turns are gone
    expect((await place(page, turns - 8)).open).toEqual(before.open);
    expect(Math.abs((await place(page, turns - 8)).top! - before.top!)).toBeLessThanOrEqual(2);
    await expect(page.locator("[data-chat-scroll] [data-work-group] > button[aria-expanded=true]")).toHaveCount(1);
  });

  test(`${turns} turns: deep in a long opened summary, the step stays where it is`, async ({ openApp }) => {
    const turn = turns - 5, { page, hub, rewrite, say } = await openChat(openApp, turns, false, items(turns, { turn, steps: 150 }));
    await readAt(page, turn);
    const step = () => page.evaluate((command) => {
      const view = document.querySelector("[data-chat-scroll]")!;
      const row = [...view.querySelectorAll("[data-action-row]")].find((el) => el.textContent!.includes(command));
      return row ? row.getBoundingClientRect().top - view.getBoundingClientRect().top : null;
    }, `echo step ${turn} part 120`);
    await expect.poll(step).not.toBeNull(); // drawn a part at a time
    await page.evaluate(async (by) => {
      const view = document.querySelector("[data-chat-scroll]")!;
      view.dispatchEvent(new WheelEvent("wheel", { deltaY: -1, bubbles: true }));
      view.scrollTop += by;
    }, (await step())! - 200);
    await page.waitForTimeout(400);
    const before = await step();
    await rewrite(renamed(hub.all));
    expect(Math.abs((await step())! - before!)).toBeLessThanOrEqual(2);
    await page.waitForTimeout(2000); // the hold on the row has ended
    say("Something new.");
    await expect(page.locator("[data-jump-pill]")).toContainText("New messages");
    await page.waitForTimeout(300);
    expect(Math.abs((await step())! - before!)).toBeLessThanOrEqual(2);
  });

  test(`${turns} turns: the old rows stay and scroll while the new history is read, and the place is where the reader is then`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns, true);
    await readAt(page, turns - 10);
    let go!: () => void;
    const held = new Promise<void>((open) => { go = open; });
    hub.answer = () => held;
    await rewrite(renamed(hub.all));
    await expect(page.locator("[data-user-bubble]", { hasText: `Question ${turns - 10}:` })).toBeInViewport();
    await page.mouse.move(500, 300);
    await page.mouse.wheel(0, 700);
    await page.waitForTimeout(300);
    const seen = await page.evaluate(() => {
      const view = document.querySelector("[data-chat-scroll]")!, top = view.getBoundingClientRect().top;
      const row = [...view.querySelectorAll("[data-user-bubble]")].find((el) => el.getBoundingClientRect().top > top)!;
      return { turn: Number(/Question (\d+):/.exec(row.textContent!)![1]), top: row.getBoundingClientRect().top - top };
    });
    expect(seen.turn).toBeGreaterThan(turns - 10);
    // steps opened meanwhile come with the new history, not from the old one's line numbers
    await page.locator("[data-line]", { hasText: `Question ${seen.turn}:` }).locator("[data-work-group] > button").first().click();
    await page.waitForTimeout(400);
    expect(hub.reads).not.toContain("steps");
    go();
    await expect.poll(() => hub.reads.filter((read) => read === "older").length).toBeGreaterThan(0);
    await expect(page.locator("[data-line]", { hasText: `Question ${seen.turn}:` }).locator("[data-action-row]")).toHaveCount(2);
    await page.waitForTimeout(500);
    expect(Math.abs((await place(page, seen.turn)).top! - seen.top)).toBeLessThanOrEqual(2);
  });

  test(`${turns} turns: when the message is gone from the new history, the nearest one before it takes its place`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns);
    await readAt(page, turns - 9);
    await rewrite(renamed(without(hub.all, turns - 9)));
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns - 10}.` })).toBeInViewport();
    expect(await toEnd(page)).toBeGreaterThan(300);
    // and nothing pages on to the chat's start by itself
    const asked = hub.reads.length;
    await page.waitForTimeout(800);
    expect(hub.reads.length).toBe(asked);
  });

  test(`${turns} turns: a history whose last turn changed keeps the reader's place and what they opened`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns);
    await readAt(page, turns - 10);
    const before = await place(page, turns - 10);
    expect(before.open.length).toBeGreaterThanOrEqual(2);
    await rewrite(again(hub.all, turns));
    const after = await place(page, turns - 10);
    expect(after.open).toEqual(before.open);
    expect(Math.abs(after.top! - before.top!)).toBeLessThanOrEqual(2);
    expect(hub.reads).not.toContain("older");
    // the changed end is there once, and the turns between were not lost
    await page.locator("[data-jump-pill]").click();
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns}, written again.` })).toHaveCount(1);
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns}. It explains` })).toHaveCount(0);
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns - 1}.` })).toHaveCount(1);
  });

  test(`${turns} turns: a rewind keeps the reader's place, and ends the chat where it went back to`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns);
    await readAt(page, turns - 10);
    const before = await place(page, turns - 10);
    await rewrite(hub.all.filter((item) => item.seq <= hub.all.find((last) => last.id === `a${turns - 4}#0`)!.seq));
    const after = await place(page, turns - 10);
    expect(after.open).toEqual(before.open);
    expect(Math.abs(after.top! - before.top!)).toBeLessThanOrEqual(2);
    await page.locator("[data-jump-pill]").click();
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns - 4}.` })).toBeVisible();
    await expect(page.locator("[data-user-bubble]", { hasText: `Question ${turns - 3}:` })).toHaveCount(0);
  });

  test(`${turns} turns: when the reader's row is taken back, the view shows the last one left and follows from there`, async ({ openApp }) => {
    const { page, hub, rewrite, say } = await openChat(openApp, turns);
    await readAt(page, turns - 3);
    await rewrite(hub.all.filter((item) => item.seq <= hub.all.find((last) => last.id === `a${turns - 5}#0`)!.seq));
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns - 5}.` })).toBeInViewport();
    await expect(page.locator("[data-jump-pill]")).toHaveCount(0);
    say(`The next words. ${"They go on for a while. ".repeat(60)}`);
    await expect(page.locator("[data-answer]", { hasText: "The next words." })).toBeInViewport();
    await expect.poll(() => toEnd(page)).toBeLessThanOrEqual(2);
  });

  test(`${turns} turns: someone who stopped just above the end is not taken along by what comes next`, async ({ openApp }) => {
    const { page, hub, rewrite, say } = await openChat(openApp, turns);
    await page.evaluate(() => {
      const view = document.querySelector("[data-chat-scroll]")!;
      view.dispatchEvent(new WheelEvent("wheel", { deltaY: -40, bubbles: true }));
      view.scrollTop -= 40;
    });
    await page.waitForTimeout(200);
    const before = await place(page, turns);
    await rewrite(again(hub.all, turns)); // the last answer comes back shorter: the end is in view now
    say(`The next words. ${"They go on for a while. ".repeat(60)}`);
    await page.waitForTimeout(500);
    // Following would take the row up by the height of the new words. WebKit leaves it some 24 px lower, as it does
    // whenever the last answer gets shorter and then longer.
    expect((await place(page, turns)).top!).toBeGreaterThanOrEqual(before.top! - 2);
    await expect(page.locator("[data-jump-pill]")).toBeVisible();
  });

  test(`${turns} turns: at the end, the chat goes on following its newest words`, async ({ openApp }) => {
    const { page, hub, rewrite } = await openChat(openApp, turns);
    await rewrite(again(hub.all, turns));
    await expect(page.locator("[data-answer]", { hasText: `Answer ${turns}, written again.` })).toBeInViewport();
    expect(await toEnd(page)).toBeLessThanOrEqual(2);
  });
}

test("a page of older messages that turns the list into a window of rows leaves the reader where they are", async ({ openApp }) => {
  // 60 turns are a window; what is read back to turn 40 is short enough to be drawn whole, and the next page is not.
  const { page, hub, rewrite } = await openChat(openApp, 60);
  await readAt(page, 40);
  // Opening the steps moved the question down in Safari's engine, and turn 38 into view, which is a page further up.
  await page.evaluate((by) => { document.querySelector("[data-chat-scroll]")!.scrollTop += by; }, (await place(page, 40)).top! - 120);
  await page.waitForTimeout(300);
  await rewrite(renamed(hub.all));
  await page.waitForTimeout(1500); // the hold on the row has ended
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(0);
  const before = await place(page, 40), asked = hub.reads.length;
  await page.mouse.move(500, 300);
  await page.mouse.wheel(0, -60);
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
  expect(hub.reads.length).toBeGreaterThan(asked);
  await page.waitForTimeout(700);
  expect(Math.abs((await place(page, 40)).top! - before.top! - 60)).toBeLessThanOrEqual(2);
});

test("the search loading an older page right after leaves the reader where they are, though nothing scrolled", async ({ openApp }) => {
  // Turns 39 to 60 are loaded before and after, so the new history comes up without a scroll event.
  const { page, hub, rewrite } = await openChat(openApp, 60);
  await readAt(page, 45);
  const loaded = () => page.evaluate(() => document.querySelectorAll("[data-chat-scroll] [data-user-bubble]").length);
  const scrolled = () => page.evaluate(() => document.querySelector("[data-chat-scroll]")!.scrollTop);
  const was = await scrolled();
  await rewrite(renamed(hub.all));
  await page.waitForTimeout(1500); // the hold on the row has ended
  expect([await loaded(), await scrolled()]).toEqual([22, was]);
  const before = await place(page, 45);
  await page.locator("header").getByRole("button", { name: /more/i }).last().click();
  await page.getByRole("menuitem", { name: "Search in chat" }).click();
  await page.locator("[data-chat-search] input").fill("Question 35:");
  await expect(page.locator("[data-chat-search]")).toContainText("0 matches");
  let go = () => {}, pages = 0;
  const later = new Promise<void>((resolve) => { go = resolve; });
  hub.answer = async () => { if (pages++) await later; }; // one page: the search goes on past its first hit
  await page.getByRole("button", { name: "Load earlier and keep searching" }).click();
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
  await page.waitForTimeout(1000);
  expect(Math.abs((await place(page, 45)).top! - before.top!)).toBeLessThanOrEqual(2);
  go();
});

test("new questions that turn the list into a window of rows leave the reader where they are", async ({ openApp }) => {
  // Safari's engine lays the page out between the old rows going and the window coming, and cut the scroll to nothing.
  const { page, hub, rewrite, say } = await openChat(openApp, 60);
  await readAt(page, 45);
  await rewrite(renamed(hub.all));
  await page.waitForTimeout(1500); // the hold on the row has ended
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(0);
  const before = await place(page, 45);
  for (const turn of [61, 62]) {
    say(`Question ${turn}: and this?`, "user");
    await page.waitForTimeout(100);
  }
  await expect(page.locator("[data-virtual-transcript]")).toHaveCount(1);
  await page.waitForTimeout(500);
  expect(Math.abs((await place(page, 45)).top! - before.top!)).toBeLessThanOrEqual(2);
});

test("a short chat that moved on since its saved copy fills the view when it is opened again", async ({ openApp }) => {
  const hub = { turns: 6, history: "first", floor: 0 };
  const page = await openApp({
    path: `/persona/${MAIN_ID}`, viewport: { width: 1000, height: 760 },
    api: ({ path, search }) => {
      if (path !== `/sessions/${MACHINE.id}/${MAIN_ID}/items`) return undefined;
      const query = new URLSearchParams(search), after = Number(query.get("after_seq") ?? 0), before = Number(query.get("before_seq") ?? Infinity);
      if (query.get("user_inputs") === "1") return undefined;
      const all = Array.from({ length: hub.turns * 2 }, (_, index): Row => {
        const turn = (index >> 1) + 1, mine = index % 2 === 0;
        return { id: `${mine ? "u" : "a"}${turn}#0`, seq: index + 1, role: mine ? "user" : "assistant", kind: "text", text: `${mine ? "Question" : "Answer"} ${turn}.`, ts: new Date(Date.parse(AT) + index * 30_000).toISOString() };
      }).filter((item) => item.seq > Math.max(after, hub.floor) && item.seq < before);
      const shown = after ? all : all.slice(-4); // two turns a page
      return { body: { items: shown, history: hub.history, from_seq: (shown[0]?.seq ?? after + 1) - 1, to_seq: shown.at(-1)?.seq ?? after, has_more: shown.length < all.length, clear_floor_seq: hub.floor || undefined } };
    },
  });
  await expect(page.locator("[data-user-bubble]")).toHaveCount(6); // paged up to the start
  await page.waitForTimeout(3000); // the chat is saved
  Object.assign(hub, { turns: 9, history: "second", floor: 2 }); // cleared and gone on, elsewhere
  await page.reload();
  await expect(page.locator("[data-chat-scroll]")).toContainText("Answer 9.");
  await expect(page.locator("[data-user-bubble]")).toHaveCount(8);
});
