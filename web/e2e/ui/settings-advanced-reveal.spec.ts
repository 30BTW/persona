import { expect, test } from "./fixtures/mock-hub";

// A settings search result for an internal automation row opens the "Advanced automation" fold that holds it: the row
// used to be reachable by search when it was drawn inline, and the search does not name the row in the address.
const ASSISTANT = {
  manager: "assistant",
  machine_id: "demo",
  main: "main-chat",
  notes: "",
  main_supervises_own_tasks: false,
  auto_supervision_mode: "all",
  auto_supervision_messages: true,
  supervision_triage: false,
  delivery_gate: "merged",
  orchestration_policy: "guided",
  claude_interactive: false,
  // keeping idle chats ready is opt-in since #20877: off is the default
  cache_keepalive: false,
  cache_keepalive_minutes: 55,
  cache_keepalive_max: 24,
  work_guide: true,
};

test("settings search opens the Advanced automation fold and lands on the row", async ({ openApp }) => {
  const page = await openApp({ path: "/settings?tab=appearance" });
  await page.route("**/api/v1/assistant", (route) => route.fulfill({ json: ASSISTANT }));

  const search = page.getByRole("textbox", { name: "Search settings" });
  const result = page.getByRole("button", { name: /When a code task can close/ });
  const disclosure = page.locator('[data-settings-group="advanced-automation"] button[aria-expanded]');
  const row = page.locator('[data-settings-row="delivery-gate"]');

  await search.fill("When a code task can close");
  await result.click();
  await expect(page).toHaveURL(/\/settings\?tab=persona$/);
  await expect(disclosure).toHaveAttribute("aria-expanded", "true");
  await expect(row).toBeVisible();
  await expect(row).toContainText("When a code task can close");
  // the search's anchor scrolled it into view and lit it (Settings.tsx's scroll anchor)
  const viewport = page.viewportSize()!;
  const at = await row.boundingBox();
  expect(at).not.toBeNull();
  expect(at!.y).toBeGreaterThanOrEqual(0);
  expect(at!.y + at!.height).toBeLessThanOrEqual(viewport.height);
  expect(await row.evaluate((el) => (el as HTMLElement).style.boxShadow)).toContain("var(--accent)");

  // the search's anchor clears a moment later: poll the actual style, not a fixed wall-clock wait
  await expect.poll(() => row.evaluate((el) => (el as HTMLElement).style.boxShadow)).toBe("");
  await expect(disclosure).toHaveAttribute("aria-expanded", "true");
  // a manual fold, then the same search again, opens it again
  await disclosure.click();
  await expect(disclosure).toHaveAttribute("aria-expanded", "false");
  await search.fill("When a code task can close");
  await result.click();
  await expect(disclosure).toHaveAttribute("aria-expanded", "true");
  await expect(row).toBeVisible();

  // a direct link still opens it, as before
  await page.goto("/settings?tab=persona#delivery-gate");
  await expect(disclosure).toHaveAttribute("aria-expanded", "true");
  await expect(row).toBeVisible();
});

test("legacy non-default automation values can be restored from a single grouped card", async ({ openApp, page }, testInfo) => {
  test.setTimeout(60_000);
  let state = { ...ASSISTANT };
  const writes: Record<string, unknown>[] = [];

  const variants = [
    { name: "desktop-light", theme: "light", viewport: { width: 1440, height: 900 } },
    { name: "desktop-dark", theme: "dark", viewport: { width: 1440, height: 900 } },
    { name: "mobile-light", theme: "light", viewport: { width: 390, height: 844 } },
    { name: "mobile-dark", theme: "dark", viewport: { width: 390, height: 844 } },
  ] as const;

  for (const variant of variants) {
    state = { ...ASSISTANT };
    writes.length = 0;
    await openApp({ path: "/settings?tab=appearance", theme: variant.theme, viewport: { ...variant.viewport } });
    await page.route("**/api/v1/assistant", (route) => {
      if (route.request().method() === "PUT") {
        const body = route.request().postDataJSON() as Record<string, unknown>;
        writes.push(body);
        state = { ...state, ...body } as typeof state;
      }
      return route.fulfill({ json: state });
    });
    await page.goto("/settings?tab=persona#advanced-automation");

    const disclosure = page.locator('[data-settings-group="advanced-automation"] button[aria-expanded]');
    const group = page.locator('[data-settings-group="advanced-automation"]');
    const row = page.locator('[data-settings-row="delivery-gate"]');
    const cacheButton = page.getByRole("button", { name: "Restore default: Keep idle chats ready" });
    const workButton = page.getByRole("button", { name: "Restore default: On-demand work skill and MCP tools" });

    await expect(disclosure).toHaveAttribute("aria-expanded", "true");
    await expect(cacheButton).toHaveCount(0);
    await expect(workButton).toHaveCount(0);
    await expect(disclosure).not.toContainText("Customized");
    expect(await group.evaluate((el) => el.className)).toBe("");

    state = {
      ...state,
      cache_keepalive: true,
      cache_keepalive_minutes: 30,
      cache_keepalive_max: 12,
      work_guide: false,
    };
    await page.reload();
    await expect(disclosure).toHaveAttribute("aria-expanded", "true");
    await expect(disclosure).toContainText("Customized");
    await expect(cacheButton).toBeVisible();
    await expect(workButton).toBeVisible();
    const cardClass = await row.evaluate((el) => el.parentElement?.className ?? "");
    expect(cardClass).toContain("divide-y divide-line");
    expect(cardClass).toContain("bg-surface");
    await cacheButton.scrollIntoViewIfNeeded();
    await page.screenshot({ path: testInfo.outputPath("settings-advanced", `${variant.name}.png`) });

    await cacheButton.click();
    await expect(cacheButton).toHaveCount(0);
    await expect(workButton).toBeVisible();
    await workButton.click();
    await expect(workButton).toHaveCount(0);
    await expect(disclosure).not.toContainText("Customized");
    expect(writes).toEqual([
      { cache_keepalive: false, cache_keepalive_minutes: 55, cache_keepalive_max: 24 },
      { work_guide: true, expected_work_guide: false },
    ]);
  }
});
