// @vitest-environment jsdom
// With Data Saver on, the parts of a page wait until they are drawn. What closes the chats of a blocked bot is drawn by
// nobody, so it comes all the same (review of #51021).
import { expect, it } from "vitest";
import { botNews, shut } from "../lib/bot-shut";
import { preloadAfterPaint } from "./after-paint";

it("works out what came before it once the few parts of Data Saver are in", async () => {
  botNews({ refused: "/sessions/m1/side/items" });
  expect(shut.has("m1/side")).toBe(false);
  await preloadAfterPaint("notice");
  expect(shut.has("m1/side")).toBe(true);
});
