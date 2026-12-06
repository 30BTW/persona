// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { api } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { getState, patchAssistant, reset } from "../../lib/store";
import type { Interaction } from "../../lib/types";
import { PermissionCard } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((media: string) => ({ media, matches: false, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
});
vi.mock("../../lib/api", async (original) => ({ ...await original<typeof import("../../lib/api")>(), api: vi.fn() }));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const ix: Interaction = {
  id: "wrapped", manager: "assistant", machine_id: "m", session_id: "s", kind: "permission", tool_name: "Bash",
  created_at: "2026-01-01T10:00:00Z", tool_input: { command: "example-tool --report" },
};
let host: HTMLDivElement;
let root: Root;
const button = (key: string) => [...host.querySelectorAll<HTMLButtonElement>("[data-card-actions] button")].find(b => b.textContent === t(key))!;
const allow = () => button("chat-interactions.allow");
const deny = () => button("chat-interactions.deny");
// Details opens beside the chat (a sheet here, with no side panel on the page, #24195): what it shows is in the document
const toggle = () => host.querySelector<HTMLButtonElement>("[data-testid=approval-details-toggle]")!;
const explanation = () => document.querySelector("[data-approval-explanation]");
const render = (card = ix) => act(async () => root.render(<PermissionCard ix={card} />));

beforeEach(async () => {
  await initI18n("zh-Hans");
  reset();
  Object.assign(getState(), { assistant: { manager: "assistant", conversations: [], approval_plain_explain: false } });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.mocked(api).mockReset();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

it("makes no model request by default, for known operations, or for sensitive cards", async () => {
  await render();
  await act(async () => toggle().click());
  expect(vi.mocked(api)).not.toHaveBeenCalled();
  await render({ ...ix, tool_input: { command: "git status" } });
  await act(async () => patchAssistant({ approval_plain_explain: true }));
  await render({ ...ix, private: true });
  await render({ ...ix, secret: true });
  await render({ ...ix, manager: "another-manager" });
  expect(vi.mocked(api)).not.toHaveBeenCalled();
});

it("shows a delayed explanation in the expanded slot and keeps both approval buttons and their state", async () => {
  let respond!: (value: { explanation: string }) => void;
  vi.mocked(api).mockImplementation(() => new Promise(resolve => { respond = resolve; }));
  await render({ ...ix, mirror_of: "original" });
  await act(async () => patchAssistant({ approval_plain_explain: true }));
  expect(api).toHaveBeenCalledOnce();
  expect(api).toHaveBeenCalledWith("/assistant/approvals/original/explanation", {
    method: "POST", headers: { [MANAGER_HEADER]: "assistant", "Accept-Language": "zh-Hans" },
    query: { created_at: ix.created_at }, signal: expect.any(AbortSignal),
  });
  await act(async () => toggle().click());
  const slot = document.querySelector<HTMLElement>("[data-approval-details]")!;
  const buttons = [deny(), allow()];
  expect(buttons.map(b => b.disabled)).toEqual([false, false]);
  expect(explanation()).toBeNull();
  await act(async () => respond({ explanation: "读取报告。" }));
  expect(explanation()?.textContent).toContain("AI 辅助解读（请以原始命令为准）");
  expect(explanation()?.textContent).toContain("读取报告。");
  // it lands in Details, never on the card, so the card and its buttons stay where they were
  expect(slot.contains(explanation())).toBe(true);
  expect(host.querySelector("[data-approval-explanation]")).toBeNull();
  expect(allow()).toBe(buttons[1]);
  expect(deny()).toBe(buttons[0]);
  expect(buttons.map(b => b.disabled)).toEqual([false, false]);
  expect(document.querySelector("[data-approval-command]")?.textContent).toBe(ix.tool_input?.command);
  await act(async () => patchAssistant({ approval_plain_explain: false }));
  expect(explanation()).toBeNull();
  expect(allow()).toBe(buttons[1]);
  expect(deny()).toBe(buttons[0]);
});

it("ignores stale results and silently falls back when the replacement has no explanation", async () => {
  let respond!: (value: { explanation: string }) => void;
  vi.mocked(api).mockImplementationOnce(() => new Promise(resolve => { respond = resolve; })).mockRejectedValueOnce(new Error("Unavailable"));
  await act(async () => patchAssistant({ approval_plain_explain: true }));
  await render();
  const firstSignal = vi.mocked(api).mock.calls[0][1]?.signal;
  await act(async () => toggle().click());
  await render({ ...ix, created_at: "2026-01-01T10:01:00Z" });
  expect(firstSignal?.aborted).toBe(true);
  await act(async () => respond({ explanation: "Old explanation" }));
  expect(vi.mocked(api)).toHaveBeenCalledTimes(2);
  expect(explanation()).toBeNull();
  expect(allow().disabled).toBe(false);
  expect(deny().disabled).toBe(false);
});
