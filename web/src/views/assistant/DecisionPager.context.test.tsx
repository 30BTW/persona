// @vitest-environment jsdom
// The To decide pager derives the permission card's background from the loaded transcript and wires its jump to
// the source message (#approval-context).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

import { DecisionPager } from "./DecisionPager";
import { useDecisionPager } from "./decision-dock";
import type { DecisionCard } from "../../lib/decision-pager";
import { reset, upsertSession } from "../../lib/store";
import { initI18n, t } from "../../i18n";
import type { Interaction, Item, Session } from "../../lib/types";
import { loadPages } from "../../lib/lazy-page";

await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const approval: Interaction = {
  id: "p_ctx", machine_id: "box", session_id: "agent", kind: "permission", tool_name: "Bash",
  tool_use_id: "call_1", tool_input: { command: "ol routes" }, created_at: "2026-12-10T03:00:00Z",
} as Interaction;

const items: Item[] = [
  { id: "u1", seq: 0, role: "user", kind: "text", text: "查一下重启明细" } as Item,
  { id: "a1", seq: 1, role: "assistant", kind: "text", text: "先定位重启明细表并读记录。" } as Item,
  { id: "t1", seq: 2, role: "assistant", kind: "tool_use", tool_use_id: "call_1", tool_name: "Bash", tool_input: { command: "ol routes" } } as Item,
];

let host: HTMLDivElement;
let root: Root;
const openSource = vi.fn<(card: DecisionCard, target?: string) => void>();

function Pager() {
  const pager = useDecisionPager([{ interaction: approval }]);
  return <DecisionPager pager={pager} id="test-pager" conversation="agent" items={items} openSource={openSource} />;
}

beforeEach(async () => {
  await initI18n("zh-Hans");
  openSource.mockReset();
  upsertSession({ machine_id: "box", session_id: "agent", title: "Agent", status: "idle", state: "needs_you", capabilities: { read: true, send: true, approve: true } } as Session);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

it("shows the preceding assistant message as context and jumps to it", () => {
  act(() => root.render(<Pager />));
  const block = host.querySelector("[data-permission-context]");
  expect(block).not.toBeNull();
  expect(block?.textContent).toContain("先定位重启明细表并读记录。");
  const jump = host.querySelector<HTMLButtonElement>("[data-permission-context-jump]")!;
  expect(jump.textContent).toContain(t("chat-interactions.permission_context_jump"));
  act(() => jump.click());
  expect(openSource).toHaveBeenCalledWith(expect.objectContaining({ interaction: approval }), "a1");
});
