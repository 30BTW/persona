// Real input can run microtasks between window capture and React's delegated handler. A DOM click() misses this (#51276).
import { AGENT_ID, AT, expect, MACHINE, MAIN_ID, openSplitPanelAgent, test, type OpenAppFn } from "./fixtures/mock-hub";

const card = {
  title: "Trip notes",
  fallback: "Trip notes",
  sections: [{ items: [{ type: "button", title: "Read notes", action: { id: "notes", open: `persona://file/${MACHINE.id}/%2Fdemo%2Fnotes.md` } }] }],
};
const text = ["```persona-view", JSON.stringify(card), "```"].join("\n");

async function openAgent(openApp: OpenAppFn, width: number, workspace = false) {
  const page = await openApp({
    path: "/persona",
    viewport: { width, height: 820 },
    storage: workspace ? { "persona.labs.side_workspace": "1" } : {},
    api: ({ path, search }) => {
      for (const sid of [MAIN_ID, AGENT_ID]) {
        if (path === `/sessions/${MACHINE.id}/${sid}/items`) {
          return { body: { items: [{ id: `${sid}#0`, seq: 1, role: "assistant", kind: "text", text, ts: AT }], has_more: false } };
        }
      }
      if (path === `/machines/${MACHINE.id}/file`) {
        return { body: { path: "/demo/notes.md", name: "notes.md", size: 8, mime: "text/markdown", text: "# Summer", next: 0, revision: "r1", truncated: false } };
      }
      if (path === `/machines/${MACHINE.id}/fs`) {
        return { body: { path: new URLSearchParams(search).get("path"), entries: [], truncated: false } };
      }
      return undefined;
    },
  });
  await openSplitPanelAgent(page);
  const panel = page.locator("aside[data-side-panel]");
  const button = panel.getByRole("button", { name: "Read notes" });
  const back = panel.getByRole("button", { name: "Back", exact: true });
  const preview = panel.getByRole("heading", { name: "Summer" });
  await expect(button).toBeVisible();
  await expect(back).toHaveCount(0);
  return { page, panel, button, back, preview };
}

for (const width of [1280, 390]) {
  test(`panel Back returns from a file to the Agent at ${width}px`, async ({ openApp }) => {
    const { button, back, preview } = await openAgent(openApp, width);
    await button.click();
    await expect(preview).toBeVisible();
    await expect(back).toBeVisible();
    await back.click();
    await expect(button).toBeVisible();
    await expect(back).toHaveCount(0);
  });

  test(`the workspace keeps the file and its Back step in the Agent tab at ${width}px`, async ({ openApp }) => {
    const { panel, button, back, preview } = await openAgent(openApp, width, true);
    await button.click();
    await expect(preview).toBeVisible();
    const chat = panel.getByTestId("workspace-tab-chat");
    await expect(chat).toHaveAttribute(width === 390 ? "aria-checked" : "aria-selected", "true");
    await panel.getByTestId("workspace-tab-files").click();
    await expect(panel).toHaveAttribute("data-panel-kind", "files");
    await expect(back).toHaveCount(0);
    await chat.click();
    await expect(preview).toBeVisible();
    await back.click();
    await expect(button).toBeVisible();
  });
}

test("Enter drills into the panel, but opening the same file from the main chat clears Back", async ({ openApp }) => {
  const { page, button, back, preview } = await openAgent(openApp, 1280);
  await button.focus();
  await page.keyboard.press("Enter");
  await expect(preview).toBeVisible();
  await expect(back).toBeVisible();
  await page.locator("main").getByRole("button", { name: "Read notes" }).click();
  await expect(back).toHaveCount(0);
  await expect(preview).toBeVisible();
});

test("narrow browser Back returns to the Agent before dismissing the panel", async ({ openApp }) => {
  const { page, panel, button, back, preview } = await openAgent(openApp, 390);
  await button.click();
  await expect(preview).toBeVisible();
  await page.goBack();
  await expect(button).toBeVisible();
  await expect(panel.locator(":focus")).toHaveCount(1);
  await expect(back).toHaveCount(0);
  await page.goBack();
  await expect(panel).toHaveCount(0);
  await expect(page).toHaveURL(/\/persona$/);
});
