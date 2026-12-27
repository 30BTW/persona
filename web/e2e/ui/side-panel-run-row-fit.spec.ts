// The row over an Agent's composer in the side panel (#45203): the plan's pill and the run's card with its time and
// tokens. The pill was centred by the window's width, so a narrow panel in a wide window split its row in two halves
// and the card ran past the panel's edge. From the narrowest panel to a wide one the card stays inside the row; under
// 470 px its tokens leave the card (screen readers still read them), and a wide conversation keeps the pill centred.
import type { Page } from "@playwright/test";
import { AGENT_ID, AGENT_SESSION, AT, expect, MACHINE, openSplitPanelAgent, test, type OpenAppFn, type OpenAppOptions } from "./fixtures/mock-hub";

const STEPS = ["Read the code", "Write the fix", "Run the unit tests", "Deploy to staging", "Check production", "Open the PR"];

const NOTE = "Retries back off for 0.5, 1 and 2 seconds; a request times out after 10 seconds; offline, the last forecast shows with its time.";

const ITEMS = {
  items: [
    // earlier exchanges, many screens tall: scrolled up to them, the plan is out of view and its pill shows
    ...Array.from({ length: 40 }, (_, i) => ({
      id: `earlier-${i}#0`, seq: i + 1, role: i % 2 ? "assistant" : "user", kind: "text", ts: AT,
      text: i % 2 ? Array.from({ length: 6 }, () => `- ${NOTE}`).join("\n") : "Keep going.",
    })),
    // the running turn's steps carry no time, as a runtime without one writes them: the chat's own line has no clock,
    // so the card over the composer shows the turn's time
    { id: "ask#0", seq: 41, role: "user", kind: "text", text: "Fix the retry and ship it." },
    {
      id: "plan-use#0", seq: 42, role: "assistant", kind: "tool_use", tool_use_id: "plan", tool_name: "TodoWrite",
      tool_input: { todos: STEPS.map((content, i) => ({ content, activeForm: content, status: i < 2 ? "completed" : i === 2 ? "in_progress" : "pending" })) },
    },
    { id: "plan-result#0", seq: 43, role: "user", kind: "tool_result", tool_use_id: "plan", text: "ok" },
  ],
  has_more: false,
};

/** The row's pieces in `scope`, once the card shows the time and the tokens: where the card ends against the dock,
 *  whether the dock scrolls sideways, how wide the tokens are drawn, and how far the pill sits off the row's middle. */
async function measure(page: Page, scope: string) {
  return page.evaluate((scope) => {
    const root = document.querySelector(scope);
    const card = root?.querySelector("[data-status-card]");
    const pill = root?.querySelector("[data-plan-pill]");
    const dock = card?.closest<HTMLElement>("[data-chat-dock-above]");
    const tokens = card?.querySelector("[data-running-tokens]");
    if (!card || !pill || !dock || !tokens || !/^6m \d+s$/.test(card.querySelector("[data-running-elapsed]")?.textContent ?? "")) return null;
    // what the tokens take on the card: the box around them and their dot, where they have one
    const row = pill.closest("[data-chat-dock-above] > div")!.getBoundingClientRect();
    const box = pill.getBoundingClientRect();
    return {
      tokensWidth: Math.round((tokens.parentElement === card ? tokens : tokens.parentElement!).getBoundingClientRect().width),
      offCentre: Math.round(box.left + box.width / 2 - (row.left + row.width / 2)),
      past: Math.round(card.getBoundingClientRect().right - dock.getBoundingClientRect().right),
      sideways: dock.scrollWidth - dock.clientWidth,
      overlap: Math.round(pill.getBoundingClientRect().right - card.getBoundingClientRect().left),
    };
  }, scope);
}

/** The Agent's chat open with its plan and a running turn six minutes in. */
async function openRunning(openApp: OpenAppFn, options: OpenAppOptions, open: (page: Page) => Promise<void>) {
  let push: ((message: Record<string, unknown>) => void) | undefined;
  const page = await openApp({
    ...options,
    features: ["session_live"],
    api: ({ path }) => (path === `/sessions/${MACHINE.id}/${AGENT_ID}/items` ? { body: ITEMS } : undefined),
    onSocketMessage(_, send) {
      push = send;
    },
  });
  await open(page);
  await expect.poll(() => Boolean(push)).toBe(true);
  const at = new Date(Date.parse(AT) + 402_000).toISOString();
  push!({ type: "live", machine_id: MACHINE.id, session_id: AGENT_SESSION.session_id, live: { verb: "Generating", elapsed_s: 402, tokens_down: 4200, at, paused: true } });
  return page;
}

type Row = NonNullable<Awaited<ReturnType<typeof measure>>>;

/** Scrolls the chat up to the earlier exchanges and waits until `ok` holds for the row (the chat may still follow its
 *  end as it settles, and the card's speed part loads on demand); a failure shows the last reading. */
async function expectRow(page: Page, scope: string, ok: (m: Row) => boolean) {
  const scroll = page.locator(`${scope} [data-chat-scroll]`);
  await expect.poll(() => scroll.evaluate((el) => el.scrollHeight > el.clientHeight * 2), { timeout: 10_000 }).toBe(true);
  await expect.poll(async () => {
    await scroll.evaluate((el) => el.scrollTo({ top: 0 }));
    const m = await measure(page, scope);
    return m && ok(m) ? "ok" : JSON.stringify(m);
  }, { timeout: 10_000 }).toBe("ok");
}

test.describe("the run's row over an Agent's composer", () => {
  for (const width of [360, 480, 760]) {
    test(`stays inside a ${width}px side panel`, async ({ openApp }) => {
      const scope = "aside[data-side-panel]";
      const page = await openRunning(openApp, { viewport: { width: 1600, height: 900 }, storage: { "persona.panelWidth": String(width) } }, openSplitPanelAgent);
      // inside the dock, clear of the pill, no sideways scroll; under 470 px the tokens leave the card
      await expectRow(page, scope, (m) => m.past <= 0 && m.sideways === 0 && m.overlap <= 0 && (width < 470 ? m.tokensWidth <= 1 : m.tokensWidth > 20));
    });
  }

  test("keeps the pill centred in a wide conversation", async ({ openApp }) => {
    const page = await openRunning(openApp, { viewport: { width: 1280, height: 800 }, path: `/s/${MACHINE.id}/${AGENT_ID}` }, async () => {});
    await expectRow(page, "main", (m) => Math.abs(m.offCentre) <= 1 && m.tokensWidth > 20 && m.past <= 0);
  });
});
