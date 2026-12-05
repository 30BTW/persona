import { join } from "node:path";
import { expectInsideViewport, expectNoHorizontalOverflow, expectSingleLineButtons } from "./fixtures/assertions";
import { AT, MACHINE, MAIN_ID, expect, test, type MockInboxItem } from "./fixtures/mock-hub";

const item: MockInboxItem = {
  id: "mail-1", source: "mail", kind: "mail", account: "acc1", account_name: "Community mail",
  title: "Community newsletter draft", preview: "The June newsletter is ready for review. Please check the event dates before we send it.",
  count: 1, updated_at: AT, tier: "action", version: "v-mail-1",
};

const conversations = ["Release planning", "Design review", "Community ideas", "Newsletter planning", "Event schedule"].map((title, i) => ({
  machine_id: MACHINE.id, session_id: `conversation-${i + 1}`, title, active_at: `2026-11-${28 - i}T08:00:00Z`,
}));

for (const { size, width, mobile } of [
  { size: "desktop", width: 1280, mobile: false },
  { size: "mobile", width: 360, mobile: true },
]) {
  test.describe(size, () => {
    test.use({ hasTouch: mobile, isMobile: mobile, deviceScaleFactor: 1 });

    for (const theme of ["light", "dark"] as const) {
      for (const textSize of ["standard", "large"] as const) {
        test(`${theme}, ${textSize} text, existing Persona conversations`, async ({ openApp, page }) => {
          if (textSize === "large") await page.addInitScript(() => localStorage.setItem("persona.text-size", "large"));
          const shots = process.env.PERSONA_INBOX_HANDOFF_CONVERSATION_SHOTS;
          const shotGroup = textSize === "large" ? `${size}-${theme}-large` : `${size}-${theme}`;
          const shot = async (state: string) => {
            if (shots) await page.screenshot({ path: join(shots, `${shotGroup}-${state}.png`) });
          };
          const writes: { path: string; body: Record<string, unknown> }[] = [];
          let overflowReads = 0;
          await openApp({ theme, viewport: { width, height: 800 }, path: "/inbox", inboxItems: [item] });
          await page.route((url) => url.pathname.endsWith(`/api/v1/inbox/${item.id}`), (route) => {
            const all = new URL(route.request().url()).searchParams.get("handoff_conversations") === "all";
            if (all) overflowReads++;
            return route.fulfill({ json: { ...item, handoff: {
              presets: [{ id: "background", title: "Look into it", ask: "Check the event dates." }], targets: [], more: 0,
              conversations: all ? conversations : conversations.slice(0, 3), more_conversations: all ? 0 : 2,
            } } });
          });
          // A current hub takes the hand-off on its queue route and answers with the turn's receipt (#22192); the
          // older two-write route (the message, then the handoff record) is recorded too, so falling back to it fails.
          await page.route(/\/api\/v1\/(?:sessions\/[^/]+\/conversation-[^/]+\/messages|inbox\/mail-1\/handoff(?:\/queue)?)$/, (route) => {
            const path = new URL(route.request().url()).pathname;
            if (route.request().method() !== "POST") return route.fulfill({ json: {} });
            const body = route.request().postDataJSON();
            writes.push({ path, body });
            if (!path.endsWith("/handoff/queue")) return route.fulfill({ json: {} });
            return route.fulfill({ json: { operation_id: body.client_id, state: "done", session: body.session } });
          });
          await page.locator(`[data-item="${item.id}"] a`).click();
          if (textSize === "large") await expect(page.locator("html")).toHaveAttribute("data-text-size", "large");
          const target = page.locator("[data-handoff-target]");
          await expect(target).toHaveAccessibleName("Hand to: Main chat");
          await target.click();
          const topChoice = page.getByRole("menuitemradio", { name: "Release planning", exact: true });
          await expect(topChoice).toBeVisible();
          await expect(page.getByRole("menuitemradio", { name: "Design review", exact: true })).toBeVisible();
          await expect(page.getByRole("menuitemradio", { name: "Community ideas", exact: true })).toHaveCount(0);
          expect(overflowReads).toBe(0);
          if (mobile) expect((await topChoice.boundingBox())!.height).toBeGreaterThanOrEqual(44);
          await shot("menu");

          await page.getByRole("menuitem", { name: "More conversations…", exact: true }).click();
          const extra = page.getByRole("menuitemradio", { name: "Event schedule", exact: true });
          await expect(extra).toBeVisible();
          await expectInsideViewport(extra);
          expect(overflowReads).toBe(1);
          await shot("overflow");
          await extra.click();
          await expect(target).toHaveAccessibleName("Hand to: Event schedule");

          await page.getByRole("button", { name: "More", exact: true }).last().click();
          await page.getByRole("menuitem", { name: "Hand to AI…", exact: true }).click();
          const dialog = page.getByRole("dialog", { name: "Hand to AI" });
          await expect(dialog).toBeVisible();
          await dialog.getByRole("button", { name: "More conversations…", exact: true }).click();
          const newsletter = dialog.getByRole("radio", { name: "Newsletter planning", exact: true });
          await newsletter.click();
          await expect(newsletter).toHaveAttribute("aria-checked", "true");
          await expectInsideViewport(newsletter);
          await expectNoHorizontalOverflow(page, '[role="dialog"]');
          await shot("dialog");

          // Send closes the dialog and opens the chosen conversation once the hub has accepted the turn (#22192),
          // instead of a "Handed to" toast with View.
          await dialog.getByRole("button", { name: "Send", exact: true }).click();
          await expect(dialog).toBeHidden();
          await expect(page).toHaveURL(/\/persona\/conversation-4\?machine=demo$/);
          expect(writes.map((r) => r.path)).toEqual(["/api/v1/inbox/mail-1/handoff/queue"]);
          expect(writes[0].body.text).toContain("Check the event dates.");
          expect(writes[0].body).toMatchObject({ title: "Newsletter planning", session: { machine_id: MACHINE.id, session_id: "conversation-4" } });
          await shot("sent");
        });

        test(`${theme}, ${textSize} text`, async ({ openApp, page }) => {
          if (textSize === "large") await page.addInitScript(() => localStorage.setItem("persona.text-size", "large"));
          const shots = process.env.PERSONA_INBOX_HANDOFF_SHOTS;
          await openApp({ theme, viewport: { width, height: 800 }, path: "/inbox", inboxItems: [item], reducedMotion: mobile ? "reduce" : "no-preference" });
          await page.route(`**/api/v1/inbox/${item.id}`, (route) => route.fulfill({ json: item }));
          await page.locator(`[data-item="${item.id}"] a`).click();

          const bar = page.locator("[data-handoff-bar]");
          const composer = bar.locator("[data-handoff-composer]");
          const target = composer.locator("[data-handoff-target]");
          const field = composer.locator("[data-handoff-field]");
          const send = composer.getByRole("button", { name: "Send", exact: true });
          const quick = bar.getByRole("group", { name: "Quick AI actions" });
          const draft = bar.getByRole("button", { name: "Draft reply" });
          if (textSize === "large") await expect(page.locator("html")).toHaveAttribute("data-text-size", "large");
          await expect(target).toHaveAccessibleName("Hand to: Main chat");
          await expect(quick.getByRole("button")).toHaveCount(3);
          await expect(quick.getByRole("button", { name: "Draft reply" })).toHaveCount(0);
          await field.fill("Check the event dates.");

          for (const control of [target, field, send, draft, ...await quick.getByRole("button").all()]) {
            await expectInsideViewport(control);
            if (mobile) {
              const box = (await control.boundingBox())!;
              expect(box.width).toBeGreaterThanOrEqual(44);
              expect(box.height).toBeGreaterThanOrEqual(44);
            }
          }
          const targetBox = (await target.boundingBox())!;
          const fieldBox = (await field.boundingBox())!;
          const sendBox = (await send.boundingBox())!;
          const quickBox = (await quick.boundingBox())!;
          expect(targetBox.y + targetBox.height).toBeLessThan(fieldBox.y);
          expect(fieldBox.x + fieldBox.width).toBeLessThanOrEqual(sendBox.x);
          expect(fieldBox.y + fieldBox.height).toBeLessThan(quickBox.y);
          await expectNoHorizontalOverflow(page, '[data-handoff-bar], [data-handoff-composer], [data-handoff-bar] [role="group"]');
          await expectSingleLineButtons(bar);

          if (textSize === "standard") {
            await target.click();
            await expect(target).toHaveAttribute("aria-expanded", "true");
            await expect(page.getByRole("menuitemradio", { name: "Main chat" })).toHaveAttribute("aria-checked", "true");
            await page.getByRole("menuitemradio", { name: "New chat" }).click();
            await expect(target).toHaveAccessibleName("Hand to: New chat");
            await expect(page.getByRole("menu")).toBeHidden();
            await target.blur();
            if (shots) await page.screenshot({ path: join(shots, `${size}-${theme}-layout.png`) });
            await quick.getByRole("button", { name: "Look into it" }).click();
            const queued = page.locator('[data-handoff-toast="queued"]');
            await expect(queued).toContainText("Handing to New chat: Look into it");
            await queued.getByRole("button", { name: "Undo" }).click();
            await expect(queued).toHaveCount(0);
            return;
          }

          let finish!: () => void;
          const handoffResponse = new Promise<void>((resolve) => { finish = resolve; });
          // the hub's receipt for the queued hand-off (#22192), held back so the sending toast can be looked at
          await page.route(`**/api/v1/inbox/${item.id}/handoff/queue`, async (route) => {
            const body = route.request().postDataJSON();
            await handoffResponse;
            await route.fulfill({ json: { operation_id: body.client_id, state: "done", session: { machine_id: MACHINE.id, session_id: MAIN_ID } } });
          });
          try {
            await send.click();
            await expect(page.locator('[data-handoff-toast="queued"]')).toContainText("Handing to Main chat: Check the event dates.");
            const sending = page.locator('[data-handoff-toast="sending"]');
            const spinner = sending.locator(".busy-motion");
            await expectInsideViewport(sending);
            await expect(sending).toHaveCSS("opacity", "1");
            const toastBox = (await sending.boundingBox())!;
            expect(toastBox.y + toastBox.height).toBeLessThan((await bar.boundingBox())!.y);
            await expect(sending).toHaveText("Handing to Main chat…");
            await expect(spinner).toBeVisible();
            await expect(spinner).toHaveAttribute("aria-hidden", "true");
            await expect(spinner).toHaveCSS("border-top-color", await sending.evaluate((el) => getComputedStyle(el).color));
            await expect(spinner).toHaveCSS("animation-duration", mobile ? "240s" : "70s");
            await expect(quick.getByRole("button").first()).toBeDisabled();
            await expect(draft).toBeEnabled();
            if (shots) await page.screenshot({ path: join(shots, `${size}-${theme}-sending.png`) });
          } finally {
            finish();
          }
          await expect(page.locator('[data-handoff-toast="sent"]')).toContainText("Handed to Main chat");
        });
      }
    }
  });
}
