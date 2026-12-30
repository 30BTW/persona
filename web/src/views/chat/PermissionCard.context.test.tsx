// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setConfirmationEnabled } from "../../lib/approval-confirmation";
import { readPermissionTextDraft, resetCardDraftsForTests, writePermissionTextDraft } from "../../lib/card-drafts";
import { resetRoster, setRoster } from "../../lib/managers";
import { getState, reset } from "../../lib/store";
import { permissionContext, type PermissionContext } from "../../lib/permission-context";
import type { Item } from "../../lib/types";
import type { Interaction } from "../../lib/types";
import { resetChatTapGuardForTest } from "./card-tap-guard";
import { DecisionCardContext } from "./decision-card";
import { PermissionCard } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((media: string) => ({ media, matches: false, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
});
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const ix: Interaction = {
  id: "ix_ctx", machine_id: "m", session_id: "s", kind: "permission", tool_name: "Bash",
  created_at: "2026-01-01T10:00:00Z", tool_input: { command: "ol routes" },
};
const ctx: PermissionContext = {
  rationale: { id: "a1", text: "先定位重启明细表并读记录。" },
  request: { id: "u1", text: "查一下重启明细" },
  sourceItemId: "a1",
};

let host: HTMLDivElement;
let root: Root;
beforeEach(async () => {
  await initI18n("zh-Hans");
  reset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

function render(card: Interaction = ix, value: Record<string, unknown> = {}) {
  act(() => {
    root.render(
      <DecisionCardContext.Provider value={{ interaction: card, task: false, drafts: new Map(), edit: () => {}, ...value } as never}>
        <PermissionCard ix={card} />
      </DecisionCardContext.Provider>,
    );
  });
}

it("shows the node-supplied context_text even without transcript items", () => {
  render({ ...ix, context_text: "节点带来的背景说明" });
  const block = host.querySelector("[data-permission-context]");
  expect(block).not.toBeNull();
  expect(block?.textContent).toContain("节点带来的背景说明");
  expect(block?.textContent).toContain(t("chat-interactions.permission_context_label"));
  expect(host.querySelector("[data-permission-context-jump]")).toBeNull();
});

it("shows the transcript rationale and a jump that calls the pager source action", () => {
  const viewSource = vi.fn();
  render(ix, { permissionContext: ctx, viewSource });
  const block = host.querySelector("[data-permission-context]");
  expect(block?.textContent).toContain("先定位重启明细表并读记录。");
  const jump = host.querySelector<HTMLButtonElement>("[data-permission-context-jump]")!;
  expect(jump).not.toBeNull();
  expect(jump.textContent).toContain(t("chat-interactions.permission_context_jump"));
  act(() => jump.click());
  expect(viewSource).toHaveBeenCalledOnce();
});

it("cleans server context and falls back to a real request", () => {
  const request = { request: { id: "u1", text: "Find the report" }, sourceItemId: "u1" };
  render({ ...ix, context_text: '<persona-context>private</persona-context>Explain the request' });
  expect(host.querySelector("[data-permission-context]")?.textContent).toContain("Explain the request");
  expect(host.querySelector("[data-permission-context]")?.textContent).not.toContain("private");
  render({ ...ix, context_text: '<persona-approval-result>{"status":' }, { permissionContext: request });
  expect(host.querySelector("[data-permission-context]")?.textContent).toContain("Find the report");
});

it("hides context when only approval callbacks are available", () => {
  const items = [
    { id: "u1", role: "user", kind: "text", text: '<persona-approval-result>{}</persona-approval-result>' },
    { id: "u2", role: "user", kind: "text", text: '<persona-approval-result>{}</persona-approval-result>' },
    { id: "t1", role: "assistant", kind: "tool_use", tool_use_id: "call_1" },
  ] as Item[];
  const card = { ...ix, tool_use_id: "call_1", context_text: '<persona-context>private</persona-context>' };
  render(card, { permissionContext: permissionContext(card, items) });
  expect(host.querySelector("[data-permission-context]")).toBeNull();
});

it("renders no context block when neither source has text", () => {
  render(ix);
  expect(host.querySelector("[data-permission-context]")).toBeNull();
});

it("drops only the resolved manager's permission draft when another manager shares the interaction id", async () => {
  localStorage.clear();
  resetCardDraftsForTests();
  resetChatTapGuardForTest();
  setConfirmationEnabled(false);
  setRoster({
    default: "mgr-a",
    managers: [
      { id: "mgr-a", name: "A", online: true, default: true },
      { id: "mgr-b", name: "B", online: true },
    ],
  });
  const ixA: Interaction = { ...ix, id: "ix_shared_perm", manager: "mgr-a" };
  const ixB: Interaction = { ...ix, id: "ix_shared_perm", manager: "mgr-b" };
  Object.assign(getState(), {
    sessions: { m: [{ machine_id: "m", session_id: "s", capabilities: { approve: true } } as never] },
  });
  writePermissionTextDraft(ixA, { version: "v1", editing: false, denyOpen: true, text: "", note: "note for A", editReason: null }, "");
  writePermissionTextDraft(ixB, { version: "v1", editing: false, denyOpen: true, text: "", note: "note for B", editReason: null }, "");
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ ok: true })));
  try {
    render(ixA);
    const allow = host.querySelector<HTMLButtonElement>('[data-permission-action="allow"]')!;
    expect(allow).not.toBeNull();
    await act(async () => {
      allow.click();
      for (let i = 0; i < 8; i++) await Promise.resolve();
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(readPermissionTextDraft(ixA, "v1")).toBeUndefined();
    expect(readPermissionTextDraft(ixB, "v1")?.note).toBe("note for B");
  } finally {
    setConfirmationEnabled(true);
    vi.unstubAllGlobals();
    resetRoster();
    resetCardDraftsForTests();
    localStorage.clear();
  }
});
