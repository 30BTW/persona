// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { setToken } from "../../lib/api";
import { resetManagerChoice, settleRosterDefault } from "../../lib/manager-choice";
import { overlayLocalHighlights } from "../../lib/nav-rail-highlights";
import { resetStarredForTest, startStarred } from "../../lib/starred";
import { useStarredRowsSnapshot, type StarInput } from "../../lib/starred-rows";
import { chatLines } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { MessageMarks } from "../shell/chat/ReplyBar";
import { ChatActionsContext, type ChatActions } from "./chat-actions";
import { buildTurnStarControl, type TurnStarControl } from "./timeline-star";

const io = vi.hoisted(() => ({ request: vi.fn(), toast: vi.fn() }));
vi.mock("../../lib/api", async (original) => ({ ...await original<typeof import("../../lib/api")>(), api: io.request }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: io.toast }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const chat: ChatActions = { draftKey: "m/s", canCompose: true, speaker: "Agent", title: "Trip", images: () => [] };

afterEach(() => {
  resetStarredForTest();
  resetManagerChoice();
  vi.resetAllMocks();
});

it.each(["success", "failure"])("keeps feedback on the loaded undated input until %s", async (result) => {
  setToken("mock");
  settleRosterDefault();
  const item: Item = { id: "8#0", seq: 8, role: "user", kind: "text", text: "Train", ts: result === "failure" ? "invalid" : undefined };
  const ref = { machine_id: "m", session_id: "s", conversation: "agent", item_id: item.id, seq: 8, id: "older" };
  let complete!: () => void;
  let posted: StarInput | undefined;
  let saved = false;
  io.request.mockImplementation(async (_: string, options: { method?: string; json?: StarInput }) => {
    if (!options.method) return { refs: saved ? [ref, { ...ref, id: "new", role: "user" }] : [ref], can_write: true };
    posted = options.json;
    await new Promise<void>((resolve) => { complete = resolve; });
    if (result === "failure") throw new Error("Offline");
    saved = true;
    return { star: { ...posted, id: "new" } };
  });
  startStarred();
  const host = document.createElement("div");
  const root = createRoot(host);
  let control!: TurnStarControl;
  function Probe({ row }: { row: Item }) {
    const rows = useStarredRowsSnapshot();
    const lines = chatLines([row]);
    const tick = { id: lines[0].id, lineId: lines[0].id, seq: 8, ordinal: 1, preview: "Train" };
    control = buildTurnStarControl({ tick, mid: "m", sid: "s", items: [row], lines, chat, starredRows: rows })!;
    const [view] = overlayLocalHighlights([tick], lines, [row], "m", "s", rows, []);
    return <ChatActionsContext.Provider value={chat}>
      <div data-highlight={view.marks?.includes("starred") ?? false}>
        <MessageMarks star={{ mid: "m", sid: "s", item: row.id, userInputs: [row] }} />
      </div>
    </ChatActionsContext.Provider>;
  }
  const render = (row: Item) => act(async () => { root.render(<Probe row={row} />); });
  const state = () => ({
    badge: host.querySelector<HTMLElement>("[data-star-mark]")?.dataset.starMark,
    highlight: host.firstElementChild?.getAttribute("data-highlight"), pending: control.pending, starred: control.starred,
  });
  const clear = { badge: undefined, highlight: "false", pending: false, starred: false };
  try {
    await render(item);
    expect(state()).toEqual(clear);
    await act(async () => { control.toggle(); await vi.dynamicImportSettled(); });
    expect(posted).toMatchObject({ item_id: item.id, role: "user", text: "Train" });
    expect(JSON.stringify(posted)).not.toContain("local:");
    expect(posted?.input_generation).toBeUndefined();
    expect(state()).toEqual({ badge: "add", highlight: "true", pending: true, starred: true });
    expect(control.disabled).toBe(true);
    await render({ ...item });
    expect(state()).toEqual(clear);
    await render(item);
    expect(control.pending).toBe(true);
    await act(async () => { complete(); });
    expect(state()).toEqual(clear);
    expect(io.toast.mock.lastCall?.[1]).toBe(result === "success" ? "ok" : "error");
  } finally {
    act(() => root.unmount());
  }
});
