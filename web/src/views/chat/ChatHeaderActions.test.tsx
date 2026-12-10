// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { IconButton, Menu, useMenu } from "../../ui/atoms";
import { ChatHeaderActions } from "./ChatHeaderActions";
import { CONVERSATION_TASKS, resolveChatHeaderPlacement, type PlacementID } from "./conversation-header-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function Preview({ width, onEdit }: { width: number; onEdit: (id: PlacementID) => void }) {
  const menu = useMenu();
  const { toolbar, overflow } = resolveChatHeaderPlacement(width, { id: CONVERSATION_TASKS, checked: false, onSelect: onEdit });
  return (
    <>
      <ChatHeaderActions action={toolbar} />
      {overflow.length > 0 && <IconButton icon="more" label={t("chat-chatview.more_actions")} onClick={menu.open} />}
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} items={overflow} />}
    </>
  );
}

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it.each([{ width: 390, compact: true }, { width: 800, compact: false }])("only selects the placement for editing in a $width px preview", async ({ width, compact }) => {
  const onEdit = vi.fn<(id: PlacementID) => void>();
  const request = vi.fn();
  vi.stubGlobal("fetch", request);
  const send = vi.spyOn(WebSocket.prototype, "send");
  const save = vi.spyOn(Storage.prototype, "setItem");
  const label = t("sidepanel.conversation_tasks");

  await act(async () => root.render(<Preview width={width} onEdit={onEdit} />));
  const more = host.querySelector<HTMLButtonElement>(`[aria-label="${t("chat-chatview.more_actions")}"]`);
  expect(Boolean(more)).toBe(compact);
  if (more) await act(async () => more.click());
  expect(onEdit).not.toHaveBeenCalled();
  const choice = more
    ? [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((row) => row.textContent === label)
    : host.querySelector<HTMLButtonElement>(`[aria-label="${label}"]`);
  expect(choice).toBeTruthy();
  await act(async () => choice!.click());

  expect(onEdit).toHaveBeenCalledExactlyOnceWith(CONVERSATION_TASKS);
  expect(request).not.toHaveBeenCalled();
  expect(send).not.toHaveBeenCalled();
  expect(save).not.toHaveBeenCalled();
});
