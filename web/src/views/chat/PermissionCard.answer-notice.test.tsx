// @vitest-environment jsdom
// An answer to a card of Antigravity Desktop can fail to leave the computer. The card that asks again gives that as its
// reason, and says it on its face: behind Details it would look like the first card come back.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { approvalAction, confirmationImpact } from "../../lib/approval-action";
import type { Interaction } from "../../lib/types";
import { PermissionCard } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const reason = "The last answer did not reach Antigravity Desktop. Please choose again.";
const card: Interaction = {
  id: "ix_again", machine_id: "m", session_id: "s", kind: "permission", agent: "antigravity-desktop", tool_name: "Bash",
  tool_input: { action: "command", target: "curl -sI https://example.com", command: "curl -sI https://example.com", description: "Fetch headers" },
  summary: "curl -sI https://example.com",
};

let host: HTMLDivElement;
let root: Root;
const show = (ix: Interaction) => act(() => root.render(<PermissionCard ix={ix} />));
const openDetails = () => act(() => host.querySelector<HTMLButtonElement>("[data-testid=approval-details-toggle]")!.click());
const times = (text: string) => document.body.textContent!.split(text).length - 1;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

it("says on the face of a Desktop card that the last answer did not arrive, with the command still there", () => {
  show(card);
  expect(host.querySelector("[data-approval-notice]")).toBeNull();
  show({ ...card, reason });
  expect(host.querySelector("[data-approval-notice]")?.textContent).toBe(reason);
  expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe("curl -sI https://example.com");
  expect(approvalAction({ ...card, reason })).toEqual(approvalAction(card));
  openDetails();
  expect(times(reason)).toBe(1);
});

it("keeps another agent's reason in Details", () => {
  show({ ...card, agent: "codex", reason });
  expect(host.textContent).not.toContain(reason);
  openDetails();
  expect(times(reason)).toBe(1);
});

it.each([
  "Antigravity Desktop reports 2 different commands:",
  "Antigravity 桌面版报告了 2 条不同的命令：",
  "Antigravity デスクトップは 2 件の異なるコマンドを報告しています：",
])("asks for care when Desktop reports two commands: %s", (label) => {
  for (const [first, second] of [["echo safe", "rm -rf /"], ["ls", "pwd"], ["echo '", "rm -rf / '"], ["cat <<'EOF'", "rm -rf /\nEOF"], ["echo 'rm -rf /'", "rm -rf /"], ["ls # rm -rf /", "rm -rf /"]]) {
    const command = `${label}\n${first}\n\n${second}`;
    const ix = { ...card, tool_input: { command }, summary: command };
    show(ix);
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(label);
    expect(confirmationImpact(ix)).not.toBeNull();
    expect(approvalAction(ix).complex || approvalAction(ix).impact === "irreversible").toBe(true);
  }
});
