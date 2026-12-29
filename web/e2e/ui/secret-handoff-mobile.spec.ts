import { expect, test, AT, MACHINE, AGENT_ID } from "./fixtures/mock-hub";

// A 1Password storage approval at phone width: field names may be 80 characters, and a batch may carry 64 fields.
// The name and the item must not share one line when that leaves the item a one-character column, and the long list
// follows the card's Details rule instead of making the card tens of thousands of pixels tall. Synthetic data only.
const fieldName = `field_${"a".repeat(74)}`;

function card() {
  return {
    id: "ix_store_mobile",
    machine_id: MACHINE.id,
    session_id: AGENT_ID,
    session_title: "Writer",
    kind: "permission",
    tool_name: "secret_handoff",
    tool_title: "Store fields in 1Password?",
    summary: "Writer on Demo Mac: create 3 items in Development, 12 fields. The values stay on this computer.",
    created_at: AT,
    expires_at: "2026-11-28T08:10:00Z",
    tool_input: {
      store_operation: "create",
      agent: "Writer",
      machine_name: MACHINE.name,
      variables: Array.from({ length: 12 }, (_, i) => ({
        name: i === 0 ? fieldName : `#${Math.floor(i / 4) + 1} field_${i}`,
        provider: "onepassword",
        provider_name: "1Password",
        title: `Create › Development › Synthetic item ${i} (item-${i})`,
      })),
    },
  };
}

for (const theme of ["light", "dark"] as const) {
  test(`1Password approval keeps long fields readable and its actions reachable at 390x844 (${theme})`, async ({ openApp }) => {
    const interaction = card();
    const page = await openApp({
      theme,
      viewport: { width: 390, height: 844 },
      path: `/s/${MACHINE.id}/${AGENT_ID}`,
      features: ["secret_handoff"],
      api: ({ path }) => {
        if (path === "/interactions") return { body: { interactions: [interaction] } };
        if (path === `/interactions/${interaction.id}/resolve`) return { body: { ok: true } };
        return undefined;
      },
    });

    const pending = page.locator("[data-pending-card]").first();
    await expect(pending).toBeVisible();
    const details = pending.getByRole("button", { name: /Details/ });
    await expect(details).toBeVisible();

    const first = pending.locator("[data-handoff-variable]").first();
    const nameBox = await first.locator("code").boundingBox();
    const itemBox = await first.locator("span").boundingBox();
    expect(nameBox).not.toBeNull();
    expect(itemBox).not.toBeNull();
    // Narrow cards put the name above the item, so the item gets the card's full text width.
    expect(itemBox!.width).toBeGreaterThan(200);
    expect(await first.evaluate((row) => getComputedStyle(row).flexDirection)).toBe("column");

    const cardBox = await pending.boundingBox();
    expect(cardBox).not.toBeNull();
    expect(cardBox!.height).toBeLessThan(900);
    const outside = await pending.evaluate((card) => {
      const r = card.getBoundingClientRect();
      return [...card.querySelectorAll<HTMLElement>("code, span, p, li, ul")].filter((el) => {
        const b = el.getBoundingClientRect();
        return b.width > 0 && (b.right > r.right + 1 || b.left < r.left - 1);
      }).map((el) => `${el.tagName}:${el.textContent?.slice(0, 30)}`);
    });
    expect(outside).toEqual([]);

    await details.click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await expect(dialog.locator("[data-handoff-variable]")).toHaveCount(12);
    await dialog.getByRole("button", { name: "Close" }).click();

    // A wide chat card keeps the familiar side-by-side row; the container, not the window, decides.
    await page.setViewportSize({ width: 1100, height: 900 });
    await expect.poll(() => first.evaluate((row) => getComputedStyle(row).flexDirection)).toBe("row");
    await page.setViewportSize({ width: 390, height: 844 });

    let approval: { url: string; headers: Record<string, string>; body: unknown } | undefined;
    page.on("request", (request) => {
      if (request.method() === "POST" && request.url().includes(`/interactions/${interaction.id}/resolve`)) {
        approval = { url: request.url(), headers: request.headers(), body: request.postDataJSON() };
      }
    });
    await pending.getByRole("button", { name: "Allow", exact: true }).click();
    await expect.poll(() => approval?.headers["x-persona-features"]).toBe("secret_handoff");
    expect(approval!.body).toEqual({ allow: true });
  });
}
