// The card of a hand-off loads with the first one in the transcript, not with the page (#50577): a message that started a
// new Agent for its task draws that Agent's card, which opens it.
import { AGENT_SESSION, AT, expect, MACHINE, MAIN_ID, MAIN_SESSION, test } from "./fixtures/mock-hub";

const next = { ...AGENT_SESSION, session_id: "next-agent", title: "Next Agent" };
const routed = {
  id: "routed-1", conversation: MAIN_ID, at: AT, kind: "routed", ref: "todo_1",
  body: { text: "Go on with it", new_agent: next.session_id, new_agent_machine: MACHINE.id },
};
const todo = { id: "todo_1", title: "Fix the login page", origin: MAIN_ID, created_at: AT, updated_at: AT, agents: [{ machine_id: MACHINE.id, session_id: next.session_id, linked_at: AT }] };

for (const [width, viewport, theme] of [["wide", { width: 1280, height: 860 }, "light"], ["phone", { width: 390, height: 844 }, "dark"]] as const) {
  test(`a hand-off's card comes with the first one, not with the page (${width})`, async ({ openApp, page }) => {
    const asked: string[] = [];
    page.on("request", (r) => { if (/\/assets\/HandoffGroup-/.test(r.url())) asked.push(r.url()); });
    const items: unknown[] = [];
    const options = {
      viewport, theme, path: `/s/${MACHINE.id}/${MAIN_ID}`, todos: [todo] as never,
      api: ({ path }: { path: string }) => path.endsWith("/feed") ? { body: { items, plans: {}, task_cards: [] } }
        : path === "/sessions" ? { body: { sessions: [MAIN_SESSION, AGENT_SESSION, next] } } : undefined,
    };
    const composer = page.locator("textarea[data-composer-input], [data-composer-collapsed-bar]").first();
    await openApp(options);
    await expect(composer).toBeVisible();
    await page.waitForTimeout(1_500); // and what loads once the page is idle
    expect(asked).toEqual([]);

    items.push(routed);
    await page.reload();
    const card = page.locator(`[data-handoff-card="${MACHINE.id}/${next.session_id}"]`);
    await expect(card).toContainText("Fix the login page");
    await expect(card).toHaveCount(1);
    expect(asked.length).toBeGreaterThan(0);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(1);
    if (process.env.PERSONA_BOT_SHOTS) await page.screenshot({ path: `${process.env.PERSONA_BOT_SHOTS}/handoff-${width}.png` });
    await expect(page.locator("[data-chat-title]").filter({ hasText: "Next Agent" })).toHaveCount(0);
    await card.focus();
    await page.keyboard.press("Enter");
    // its chat opens beside the conversation, or in its place on a phone
    await expect(page.locator("[data-chat-title]").filter({ hasText: "Next Agent" })).toBeVisible();
  });
}
