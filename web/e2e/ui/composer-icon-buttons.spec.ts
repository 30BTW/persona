import type { Locator } from "@playwright/test";
import { AGENT_ID, AGENT_SESSION, AT, expect, MACHINE, MAIN_ID, MAIN_SESSION, test, type OpenAppFn } from "./fixtures/mock-hub";

// A composer button with only its icon left is a circle, whatever words it carried in a wider composer, and the row of
// them stays inside the composer. Real layout only: jsdom has neither container queries nor a layout.

const OWNER = { kind: "hub_public", hub_scope: "mock", manager_id: "mock" };
const PERMISSION = "core/composer.permission-mode", METER = "core/composer.context-meter", WORKSPACE = "core/composer.status-workspace", FOLLOW_UP = "core/composer.follow-up-mode", DICTATION = "module/voice/dictation";
const PLACED = ["core/composer.open-attachments", PERMISSION, "core/composer.attach-plan", "core/composer.reference-skill", METER, WORKSPACE, FOLLOW_UP, DICTATION, "core/composer.model"];

const FEW = ["core/composer.open-attachments", PERMISSION, FOLLOW_UP, "core/composer.model"];

/** The buttons in the toolbar's own row, on a wide page and on a phone. */
function placements(placed: string[]) {
  const bucket = (scope: string, entries: string[]) => ({
    scope, region_id: "core/composer.actions", limit: 12,
    entries: entries.map((id) => ({ id, visibility: "pinned", binding: { hosts: ["web"] }, ...(id === METER || id === WORKSPACE ? { slot: "in-composer-right" } : {}) })),
  });
  const chosen = [bucket("web:regular", placed), bucket("web:compact", placed)];
  return { layout: { owner: OWNER, revision: "m1", baseline: [], overrides: chosen }, recommendation: { digest: "mock", baseline: [bucket("global", placed)] }, effective: chosen };
}

const SESSION = {
  ...AGENT_SESSION, state: "working", status: "working", model: "claude-opus-5-6", effort: "high", permission_mode: "bypassPermissions", bypass_available: true,
  capabilities: { steer: true, interject: true, send: true, interrupt: true, approve: true, read: true, permission_modes: ["default", "acceptEdits", "plan", "auto", "bypassPermissions"] },
  context_tokens: 60_000, context_window: 200_000, cwd: "/demo/project", repo_root: "/demo/project",
};

/** The session's page with the buttons `placed`, a turn running and a draft written, its composer `width` px wide or as
 *  wide as the screen lets it be. */
async function crowded(openApp: OpenAppFn, width: number | undefined, viewport = { width: 1280, height: 720 }, placed = PLACED, session = SESSION, more: { theme?: "light" | "dark"; api?: Record<string, unknown> } = {}) {
  const page = await openApp({
    path: "/settings?tab=appearance", viewport, theme: more.theme,
    features: ["voice_dictation", "ui_placements_v1", "ui_placements_entry_presentation_v1"], hello: { ui_placements_owner: OWNER },
    api: ({ path }) => path === "/navigation/placements" ? { body: placements(placed) }
      // the account's own choice of queue or steer, which the follow-up button shows
      : path === "/assistant" ? { body: { machine_id: MACHINE.id, main: MAIN_ID, conversations: [MAIN_SESSION], tasks: [], memory: [], interject_background: false } }
      : path === "/sessions" ? { body: { sessions: [MAIN_SESSION, session] } }
      : path === `/sessions/${MACHINE.id}/${AGENT_ID}` ? { body: { session } }
      : more.api?.[path] ? { body: more.api[path] } : undefined,
  });
  await page.goto(`/s/${MACHINE.id}/${AGENT_ID}`);
  if (width) await page.addStyleTag({ content: `[class*="@container/composer"] { width: ${width}px !important; max-width: none !important; }` });
  const input = page.locator("[data-composer-input]"), folded = page.locator("[data-composer-collapsed-bar]");
  // a phone starts with the composer folded: its input is in the page, not on the screen
  await input.or(folded).filter({ visible: true }).first().waitFor();
  if (!await input.isVisible()) await folded.click();
  await input.click();
  await input.fill("Next");
  const toolbar = page.locator("[data-composer-toolbar]");
  // some buttons' code loads after the row: with fewer of them it is laid out another way (a phone has no voice button)
  for (const id of placed) if (id !== DICTATION) await expect(toolbar.locator(`[data-ui-placement="${id}"]`), id).toBeVisible();
  return toolbar;
}

// 560: the permission's words are gone. 400: so are the workspace's, the meter's number and the follow-up's word.
for (const { width, bare } of [{ width: 560, bare: [PERMISSION] }, { width: 400, bare: [PERMISSION, METER, WORKSPACE, FOLLOW_UP] }]) {
  test(`the composer's icon-only buttons are round when it is ${width} px wide`, async ({ openApp }) => {
    const toolbar = await crowded(openApp, width);
    for (const id of bare) await expect(toolbar.locator(`[data-ui-placement="${id}"]`), id).toBeVisible();

    const buttons = await toolbar.locator("button").evaluateAll((all) => (all as HTMLElement[]).filter((b) => b.getClientRects().length > 0 && !b.innerText.trim()).map((b) => {
      const box = b.getBoundingClientRect(), icon = [...b.querySelectorAll("svg")].map((s) => s.getBoundingClientRect()).find((r) => r.width > 0);
      return {
        name: b.dataset.uiPlacement ?? b.getAttribute("aria-label") ?? "", wider: Math.round(box.width - box.height),
        offCentre: icon ? Math.round(Math.abs(icon.x + icon.width / 2 - box.x - box.width / 2)) : 0,
      };
    // the model's button keeps two symbols, the engine's and the arrow
    }).filter((b) => b.name !== "core/composer.model"));
    expect(buttons.map((b) => b.name)).toEqual(expect.arrayContaining(bare));
    expect(buttons.filter((b) => b.wider !== 0 || b.offCentre !== 0)).toEqual([]);
  });
}

/** How much of the engine's mark lies outside what the model button shows, on any side. */
const engineMarkCut = (toolbar: Locator) => toolbar.locator("[data-pill-engine] > *").first().evaluate((mark) => {
  const box = mark.getBoundingClientRect(), shown = mark.closest("[data-pill-engine]")!.parentElement!.getBoundingClientRect();
  return Math.max(0, shown.left - box.left, box.right - shown.right, shown.top - box.top, box.bottom - shown.bottom);
});

// The model button of the narrowest crowded card with more to show than its engine: a waiting change's clock, Fast's bolt.
for (const [what, more, beside] of [["a change that waits", { pending_effort: "low" }, "svg:has(+ [data-pill-engine])"], ["Fast", { service_tier: "priority" }, "[data-pill-speed]"]] as const) {
  test(`the engine's mark stays whole beside ${what}, and what is shown stays in line`, async ({ openApp }) => {
    for (const width of [340, 362]) {
      const toolbar = await crowded(openApp, width, undefined, PLACED, { ...SESSION, ...more } as typeof SESSION);
      // the voice button comes later than the others, and only then is the row as crowded as it gets
      await expect(toolbar.locator("[data-dictation-control]")).toBeVisible();
      expect(await engineMarkCut(toolbar), `${width} px: how much of the mark is cut`).toBeLessThan(0.5);
      const { icons, besideShown } = await toolbar.locator("[data-pill-engine]").evaluate((mark, beside) => {
        const row = mark.parentElement!, shown = row.getBoundingClientRect(), middle = shown.top + shown.height / 2;
        const inside = (e: Element) => { const r = e.getBoundingClientRect(); return r.width > 0 && r.top < shown.bottom && r.bottom > shown.top; };
        const off = (e: Element) => { const r = e.getBoundingClientRect(); return Math.abs(r.top + r.height / 2 - middle); };
        return { icons: [...row.querySelectorAll("[data-agent-mark], svg")].filter(inside).map(off), besideShown: inside(row.querySelector(beside)!) };
      }, beside);
      expect(besideShown).toBe(width === 362); // at 340 only the mark fits
      expect(Math.max(...icons), `${width} px: how far an icon is from the middle`).toBeLessThan(1);
    }
  });
}

// A 375 px phone's composer is 343 px wide. Fingers get wider gaps than a mouse, and no voice button. At 440 the meter's
// number and the follow-up's word are back.
for (const touch of [false, true]) {
  test.describe(touch ? "with a finger" : "with a mouse", () => {
    test.use({ hasTouch: touch, isMobile: touch });
    // every button placed, and a row with room, whose gaps are the widest
    for (const { width, row, placed } of [...[340, 350, 360, 440].map((width) => ({ width, row: "crowded", placed: PLACED })), { width: 360, row: "ordinary", placed: FEW }]) {
      test(`every button of ${row === "crowded" ? "a crowded" : "an ordinary"} composer stays inside it, Stop and Send whole, when it is ${width} px wide`, async ({ openApp }) => {
        const toolbar = await crowded(openApp, width, touch ? { width: 480, height: 720 } : undefined, placed);
        await expect.poll(() => toolbar.evaluate((row) => {
          const edge = row.getBoundingClientRect().right;
          return [...row.children].filter((c) => c.getBoundingClientRect().right > edge + 0.5).map((c) => c.getAttribute("data-testid") ?? c.getAttribute("data-ui-placement"));
        })).toEqual([]);
        for (const id of ["composer-stop", "composer-send"]) {
          const missed = await toolbar.getByTestId(id).evaluate((button) => {
            const box = button.getBoundingClientRect(), y = box.y + box.height / 2;
            return Array.from({ length: Math.floor(box.width) }, (_, i) => box.x + i + 0.5).filter((x) => !button.contains(document.elementFromPoint(x, y))).length;
          });
          expect(missed, `${id}: px of its width that something else takes`).toBe(0);
        }
        expect(await engineMarkCut(toolbar)).toBeLessThan(0.5);
      });
    }
  });
}

// The quota ring of an account pool says the most ("2/3 · 60%"), and is the first to give way. The real widths of the
// narrowest phones, whose composer takes the screen but its margins.
const RING = "core/composer.quota-ring";
const SOME = [...FEW, "core/composer.attach-plan", METER];
const POOL = {
  "/usage/windows": { accounts: [80, 40, 0].map((left, i) => ({
    id: `seat-${i}`, provider: "claude", name: `Seat ${i}`, sources: ["Example relay"], sampled_at: AT, seats: [{ source: "src-1", state: "available" }],
    windows: [{ label: "7d", window_minutes: 10080, used_percent: 100 - left, resets_at: "2026-12-01T08:00:00Z" }],
  })) },
  [`/machines/${MACHINE.id}/launchers`]: { launchers: [{ name: "claude", quota_route: { source: "src-1", provider: "claude" } }] },
};
for (const theme of ["light", "dark"] as const) {
  test.describe(`an account pool's quota on a phone, ${theme}`, () => {
    test.use({ hasTouch: true, isMobile: true });
    for (const width of [320, 390]) {
      for (const [row, placed] of [["an ordinary", FEW], ["a fuller", SOME], ["a crowded", PLACED]] as const) {
        test(`leaves Stop and Send whole and in reach in ${row} composer on a ${width} px screen`, async ({ openApp }) => {
          const toolbar = await crowded(openApp, undefined, { width, height: 720 }, [...placed], SESSION, { theme, api: POOL });
          const ring = toolbar.locator(`[data-ui-placement="${RING}"]`);
          await expect(ring).toHaveText("2/3 · 60%"); // loaded, shown or not
          for (const id of ["composer-stop", "composer-send"]) {
            const button = toolbar.getByTestId(id);
            await expect(button).toBeVisible();
            const { size, missed, outside } = await button.evaluate((button) => {
              const box = button.getBoundingClientRect(), y = box.y + box.height / 2;
              return {
                size: Math.min(box.width, box.height),
                missed: Array.from({ length: Math.floor(box.width) }, (_, i) => box.x + i + 0.5).filter((x) => !button.contains(document.elementFromPoint(x, y))).length,
                outside: Math.max(0, -box.left, box.right - innerWidth),
              };
            });
            // A button squeezed to nothing has no pixel to miss: its size comes first.
            expect(size, `${id}: its shorter side`).toBeGreaterThanOrEqual(28);
            expect({ missed, outside }, id).toEqual({ missed: 0, outside: 0 });
            await button.click({ trial: true });
          }
          const { needed, given } = await toolbar.evaluate((row) => ({ needed: row.scrollWidth, given: row.clientWidth }));
          expect(needed, "the row's own width").toBeLessThanOrEqual(given);
          // What is left of it is a whole ring and whole words, or nothing.
          const cut = await ring.evaluate((button) => {
            const row = button.firstElementChild!, shown = row.getBoundingClientRect();
            return [...row.children].map((e) => e.getBoundingClientRect()).filter((r) => r.width > 0 && r.top < shown.bottom - 1 && (r.left < shown.left - 0.5 || r.right > shown.right + 0.5)).length;
          });
          expect(cut).toBe(0);
          if (width === 390 && placed === FEW) {
            await ring.click();
            await expect(toolbar.page().getByRole("dialog").getByText("Seat 0")).toBeVisible();
          }
        });
      }
    }
  });
}
