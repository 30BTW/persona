// @vitest-environment jsdom
// A list can still have a copy of a bot's row from before its bot was blocked (docs/web/web.md "Bots kept to Orca"): it says that
// something waits, never what. In the browser: e2e/ui/bot-blocked.spec.ts.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it } from "vitest";
import type { AgentBot, AgentSession } from "../../lib/agents";
import { setToken } from "../../lib/api";
import { resetBotBlockedForTests } from "../../lib/bot-blocked";
import { personalLines } from "../../lib/bot-rows";
import { botNews } from "../../lib/bot-shut";
import { reset } from "../../lib/store";
import { BotRow } from "./BotRow";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const row = (over: Partial<AgentBot> = {}, id = "bot_a:endpoint", mid = "m1") => ({
  id, title: "Helper", rankTimeMs: 0, previewText: "The key is under the mat.",
  bot: { botId: "b1", machineId: mid, status: "needs_you", needsYou: 1, openItems: 1, sessionId: "home", ask: "Roll back?", waiting: [{ id: "q1", sessionId: "side", chatTitle: "Login page", ask: "Roll back?" }], ...over },
}) as AgentSession;
const WORDS = /Roll back|Login page|under the mat/;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  localStorage.clear();
  setToken("t1");
  resetBotBlockedForTests();
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});
const draw = async (...rows: AgentSession[]) => { await act(async () => root.render(rows.flatMap(personalLines).map((s) => <p key={s.id} data-line={s.id}><BotRow s={s} /></p>))); };
const tell = (news: Parameters<typeof botNews>[0]) => act(async () => botNews(news));
const line = (id: string) => host.querySelector(`[data-line="${id}"]`)!.textContent!;
const blocked = (id = "bot_a:endpoint") => ({ id, bot: { botId: "b1", machineId: "m1", status: "needs_you", blocked: true } }) as AgentSession;

it("says of a row from before the block only that something waits, on that computer alone, and all of it once that is over", async () => {
  const old = [row(), row({}, "bot_two:endpoint"), row({}, "bot_far:endpoint", "m2")];
  await draw(...old);
  expect(host.textContent!.match(/Roll back\?/g)).toHaveLength(3);
  await tell({ rows: [blocked()] }); // read by its id: the list has not changed
  for (const id of ["bot_a:endpoint", "bot_two:endpoint"]) {
    expect(line(id) + line(`${id}?q1`)).not.toMatch(WORDS);
    expect(line(id)).toContain("1"); // still counted
    expect(line(`${id}?q1`)).toContain("Orca");
  }
  expect(line("bot_far:endpoint?q1")).toMatch(/Roll back\?.*Login page/);
  await tell({ rows: [row()] });
  expect(host.textContent!.match(/Roll back\?/g)).toHaveLength(3);
});

it("has no question on the row's own line, and no last words at rest", async () => {
  const asks = row({ waiting: undefined }), rests = row({ status: "idle", needsYou: 0, ask: undefined, waiting: undefined }, "bot_two:endpoint");
  await draw(asks, rests);
  expect(line("bot_a:endpoint")).toContain("Roll back?");
  expect(line("bot_two:endpoint")).toContain("under the mat");
  await tell({ rows: [blocked("bot_three:endpoint")] });
  expect(host.textContent).not.toMatch(WORDS);
  expect(line("bot_two:endpoint")).toContain("Orca");
});

it("is not widened to the bot by a word about one row, one chat or one card", async () => {
  await draw(row({ waiting: [{ id: "q1", sessionId: "side", chatTitle: "Login page", ask: "Roll back?" }, { id: "q2", sessionId: "other", chatTitle: "Backups", ask: "Keep it?" }] }));
  await tell({ rows: [{ id: "bot_hand:endpoint", bot: { machineId: "m1", status: "idle", blocked: true } } as AgentSession] });
  expect(line("bot_a:endpoint?q1")).toContain("Roll back?");
  await tell({ refused: "/agents/sessions/bot_hand%3Aendpoint/messages" });
  await tell({ refused: "/sessions/m1/side/items" });
  expect(line("bot_a:endpoint?q1")).not.toMatch(WORDS);
  expect(line("bot_a:endpoint?q2")).toMatch(/Keep it\?.*Backups/);
});
