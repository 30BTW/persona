// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { CONVERSATION_PLACEMENT_DRAG_MIME, endPlacementDrag, getActivePlacementDrag } from "../lib/conversation-placement";
import { clearSmartSessionFocusForTests, getSmartSessionFocusTime } from "../lib/smart-agent-sort";
import { endSplitDrag, getActiveSplitDrag, SPLIT_SESSION_DRAG_MIME } from "../lib/split-drag";
import { parseSplitDragPayload } from "../lib/split-drop";
import { collectPanes, getSplitStageState, resetSplitStageForTests } from "../lib/split-stage";
import type { Session } from "../lib/types";
import { PersonaRow, SessionRow } from "./shell/navigation/SidebarRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("./assistant/Persona", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./assistant/Persona")>()),
  PersonaAvatar: () => null,
}));

function makeTransfer() {
  const store = new Map<string, string>();
  return {
    effectAllowed: "all",
    dropEffect: "none",
    setData: (type: string, value: string) => { store.set(type, value); },
    getData: (type: string) => store.get(type) ?? "",
    get types() { return [...store.keys()]; },
  } as unknown as DataTransfer;
}

function dragEvent(type: string, dataTransfer: DataTransfer) {
  const ev = new Event(type, { bubbles: true, cancelable: true }) as DragEvent;
  Object.defineProperty(ev, "dataTransfer", { value: dataTransfer });
  return ev;
}

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  clearSmartSessionFocusForTests();
  resetSplitStageForTests();
  window.history.replaceState({}, "", "/");
});

afterEach(() => {
  endSplitDrag();
  endPlacementDrag();
  act(() => root.unmount());
  host.remove();
  clearSmartSessionFocusForTests();
  resetSplitStageForTests();
  window.history.replaceState({}, "", "/");
});

describe("Sidebar Persona chat Split Stage drag and click", () => {
  const go = (_to: unknown, intercept?: () => boolean) => (e: React.MouseEvent) => {
    e.preventDefault();
    intercept?.();
  };

  it("emits assistant Split Stage drag payload on Persona SessionRow and preserves placement drag for Lark chats", () => {
    const plainChat: Session = { machine_id: "hub", session_id: "chat-1", title: "Roadmap", cwd: "/", status: "idle", state: "idle", assistant: true };
    const larkChat: Session = { machine_id: "hub", session_id: "lark-1", title: "Feishu thread", cwd: "/", status: "idle", state: "idle", assistant: true, origin: "lark_agent" };

    act(() => {
      root.render(
        <>
          <SessionRow s={plainChat} k="j:chat-1" reg={() => () => {}} hover={() => {}} active={false} to={{ name: "persona", sid: "chat-1" }} go={go} showState={false} />
          <SessionRow s={larkChat} k="j:lark-1" reg={() => () => {}} hover={() => {}} active={false} to={{ name: "persona", sid: "lark-1" }} go={go} showState={false} moveToAgents />
        </>,
      );
    });

    const plainLink = host.querySelector<HTMLAnchorElement>('a[href="/persona/chat-1"]')!;
    expect(plainLink.getAttribute("draggable")).toBe("true");
    expect(plainLink.dataset.placementDrag).toBeUndefined();

    const dt1 = makeTransfer();
    act(() => { plainLink.dispatchEvent(dragEvent("dragstart", dt1)); });
    expect(parseSplitDragPayload(dt1.getData(SPLIT_SESSION_DRAG_MIME))).toEqual({
      kind: "session",
      mid: "hub",
      sid: "chat-1",
      assistant: true,
      title: "Roadmap",
    });
    expect(dt1.getData(CONVERSATION_PLACEMENT_DRAG_MIME)).toBe("");
    act(() => { plainLink.dispatchEvent(dragEvent("dragend", dt1)); });
    expect(getActiveSplitDrag()).toBeNull();

    // Lark chat with moveToAgents emits both Split Stage and placement drag payloads together.
    const larkLink = host.querySelector<HTMLAnchorElement>('a[href="/persona/lark-1"]')!;
    expect(larkLink.getAttribute("draggable")).toBe("true");
    expect(larkLink.dataset.placementDrag).toBe("chats");

    const dt2 = makeTransfer();
    act(() => { larkLink.dispatchEvent(dragEvent("dragstart", dt2)); });
    expect(parseSplitDragPayload(dt2.getData(SPLIT_SESSION_DRAG_MIME))).toEqual({
      kind: "session",
      mid: "hub",
      sid: "lark-1",
      assistant: true,
      title: "Feishu thread",
    });
    expect(dt2.getData(CONVERSATION_PLACEMENT_DRAG_MIME)).toContain('"sid":"lark-1"');
    expect(getActivePlacementDrag()?.sid).toBe("lark-1");
    act(() => { larkLink.dispatchEvent(dragEvent("dragend", dt2)); });
    expect(getActiveSplitDrag()).toBeNull();
    expect(getActivePlacementDrag()).toBeNull();
  });

  it("supports dragging Main chat row and plain-clicking Persona chats while on /split", async () => {
    window.history.replaceState({}, "", "/split");
    const main: Session = { machine_id: "hub", session_id: "main", title: "Persona", cwd: "/", status: "idle", state: "idle", assistant: true };
    const chat: Session = { machine_id: "hub", session_id: "chat-2", title: "Design doc", cwd: "/", status: "idle", state: "idle", assistant: true };

    act(() => {
      root.render(
        <>
          <PersonaRow active={false} go={go} main={main} row />
          <SessionRow s={chat} k="j:chat-2" reg={() => () => {}} hover={() => {}} active={false} to={{ name: "persona", sid: "chat-2" }} go={go} showState={false} />
        </>,
      );
    });

    const mainLink = host.querySelector<HTMLAnchorElement>("[data-main-chat-row]")!;
    expect(mainLink.getAttribute("draggable")).toBe("true");
    const dt = makeTransfer();
    act(() => { mainLink.dispatchEvent(dragEvent("dragstart", dt)); });
    expect(parseSplitDragPayload(dt.getData(SPLIT_SESSION_DRAG_MIME))).toEqual({
      kind: "session",
      mid: "hub",
      sid: "main",
      assistant: true,
      title: mainLink.textContent ?? undefined,
    });
    act(() => { mainLink.dispatchEvent(dragEvent("dragend", dt)); });
    expect(getActiveSplitDrag()).toBeNull();

    // Plain-clicking a Persona chat on /split opens it in the empty/focused split pane without recording smart focus.
    const chatLink = host.querySelector<HTMLAnchorElement>('a[href="/persona/chat-2"]')!;
    act(() => { chatLink.click(); });
    await flush();
    expect(getSmartSessionFocusTime("hub", "chat-2")).toBe(0);
    expect(collectPanes(getSplitStageState().layout)[0]?.target).toEqual({
      mid: "hub",
      sid: "chat-2",
      assistant: true,
      title: "Design doc",
    });

    // Plain-clicking Main chat on /split fills the second empty pane with assistant: true.
    act(() => { mainLink.click(); });
    await flush();
    expect(collectPanes(getSplitStageState().layout)[1]?.target).toMatchObject({
      mid: "hub",
      sid: "main",
      assistant: true,
    });
  });
});
