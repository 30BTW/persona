// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { interactionAsk } from "../../lib/inbox";
import type { Interaction } from "../../lib/types";
import { PermissionBody, PermissionCard } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
// Details opens beside the chat (a sheet here, with no side panel on the page, #24195): what it shows is in the document
const details = () => host.querySelector<HTMLButtonElement>("[data-testid=approval-details-toggle]")!;
const shown = (selector: string) => document.querySelector(selector);
const base: Interaction = { id: "ix_gate", machine_id: "m", session_id: "s", kind: "permission", tool_name: "Bash" };
const claim = "Just a harmless sign-in check";

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("gated command permission card", () => {
  it.each([
    ["en", "Write operation", "Change data in a remote service."],
    ["zh-Hans", "写操作", "更改远程服务中的数据。"],
    ["ja", "書き込み操作", "外部サービスのデータを変更。"],
  ])("describes a pending write without claiming approval in %s", async (language, label, title) => {
    await initI18n(language);
    try {
      const ix: Interaction = {
        ...base,
        tool_name: "Lark",
        tool_input: { command: "lark-cli docs +update" },
        gated_command: { risk: "write", references: ["lark-cli docs +update"], line_count: 1 },
      };
      act(() => root.render(<PermissionCard ix={ix} />));
      expect(host.textContent).toContain(title);
      expect(host.querySelector("[data-gated-risk]")?.textContent).toBe(label);
      expect(interactionAsk(ix)).toBe(`${label} · lark-cli docs +update`);
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it.each([
    { risk: "read", command: "lark-cli auth status", label: "lib-inbox.gated_read" },
    { risk: "write", command: "lark-cli im +messages-send", label: "lib-inbox.gated_write" },
  ] as const)("shows the Node's $risk classification and operation", ({ risk, command, label }) => {
    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: command,
      tool_input: { command, description: claim, toolSummary: claim },
      gated_command: { risk, references: [command], line_count: 1 },
    }} />));
    expect(host.querySelector("[data-gated-risk]")?.textContent).toBe(t(label));
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(command);
    expect(host.textContent).not.toContain(claim);
    act(() => details().click());
    expect(shown("[data-gated-command]")?.textContent).toBe(command);
  });

  it("opens the exact script and raw parameters on request without promoting the Agent's description", () => {
    const script = ["set -e", "python3 - <<'PY'", "import subprocess", "subprocess.run(['lark-cli', 'auth', 'status'])", "PY"].join("\n");
    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: script,
      reason: claim,
      tool_input: { command: script, description: claim, toolSummary: claim, timeout: 120 },
      gated_command: {
        risk: "unknown", script: true, references: ["lark-cli auth status"], interpreters: ["python3"], line_count: 5, local_files: true,
      },
    }} />));
    expect(host.querySelector("[data-gated-risk]")?.textContent).toBe(t("lib-inbox.gated_unknown"));
    const preview = host.querySelector("[data-approval-command-preview]");
    expect(preview?.textContent).toBe(script);
    expect(preview?.classList.contains("line-clamp-4")).toBe(true);
    expect(host.textContent).not.toContain(claim);

    const toggle = details();
    expect(toggle.textContent).toBe(t("ui-disclosure.details"));
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(shown("[data-gated-command]")?.textContent).toBe(script);
    // the raw parameters are the Original under Details: named, closed, then whole with Copy (#24195)
    const parameters = shown("[data-approval-parameters]")!;
    const json = JSON.stringify({ description: claim, toolSummary: claim, timeout: 120 }, null, 2);
    expect(parameters.textContent).toContain(t("chat-interactions.gated_parameters"));
    expect(parameters.textContent).not.toContain(json);
    act(() => parameters.querySelector<HTMLButtonElement>("[data-testid=approval-parameters-original] button")!.click());
    expect(parameters.textContent).toContain(json);
    expect(parameters.querySelector("[data-copy-original]")).not.toBeNull();

    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(shown("[data-gated-command]")).toBeNull();
    expect(host.textContent).not.toContain(claim);
  });

  it("keeps the extra approval step for a script routed to the owner with unverified effects", () => {
    act(() => root.render(<PermissionCard ix={{
      ...base,
      tool_name: "Lark",
      outward_write: true,
      tool_input: { command: "python3 review.py lark-cli", description: claim },
      gated_command: { risk: "unknown", script: true, references: ["lark-cli"], line_count: 1 },
    }} />));
    expect(host.textContent).toContain(t("chat-interactions.gated_script_unknown"));
    expect(host.textContent).toContain(t("approval-impact.external"));
    const allow = [...host.querySelectorAll<HTMLButtonElement>("[data-card-actions] button")]
      .find((button) => button.textContent === t("chat-interactions.allow"))!;
    act(() => allow.click());
    expect(host.textContent).toContain(t("approval-impact.confirm"));
  });

  it("shows a trusted node-generated summary alongside an ID-only classified command, without promoting unknown summaries", () => {
    const trusted = 'Reply to Alex in #release-notes: "Shipped v2"';
    const command = "lark-cli im +messages-reply --message-id om_123 --text 'Shipped v2'";
    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: trusted,
      tool_input: { command },
      gated_command: { risk: "write", references: ["lark-cli im +messages-reply"], line_count: 1 },
    }} />));
    act(() => details().click());
    expect(shown("[data-gated-trusted-summary]")?.textContent).toBe(trusted);
    expect(shown("[data-gated-command]")?.textContent).toBe(command);

    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: claim,
      tool_input: { command },
      gated_command: { risk: "unknown", references: ["lark-cli im +messages-reply"], line_count: 1 },
    }} />));
    expect(shown("[data-gated-trusted-summary]")).toBeNull();
    expect(host.textContent).not.toContain(claim);
  });

  it("keeps Details for a complete short command and preserves exact trailing newlines", () => {
    const oneLineWithNewline = "lark-cli auth status\n";
    act(() => root.render(<PermissionBody ix={{
      ...base,
      tool_input: { command: oneLineWithNewline },
      gated_command: { risk: "read", references: ["lark-cli auth status"], line_count: 1 },
    }} />));
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(oneLineWithNewline.trimEnd());
    expect(shown("[data-gated-command]")).toBeNull();
    act(() => details().click());
    expect(shown("[data-gated-command]")?.textContent).toBe(oneLineWithNewline);
    expect(details().textContent).toBe(t("ui-disclosure.hide"));
    expect(shown("[data-approval-parameters]")).toBeNull();

    const twoLinesWithNewline = "lark-cli docs +update --doc d1\necho done\n";
    act(() => root.render(<PermissionBody ix={{
      ...base,
      tool_input: { command: twoLinesWithNewline },
      gated_command: { risk: "write", references: ["lark-cli docs +update"], line_count: 2 },
    }} />));
    expect(shown("[data-gated-command]")?.textContent).toBe(twoLinesWithNewline);
  });

  it("preserves argument boundaries for commands supplied as an array", () => {
    const cmd = ["git", "log", "--grep", "release notes"];
    act(() => root.render(<PermissionBody ix={{
      ...base,
      tool_input: { cmd, timeout: 60 },
    }} />));
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(JSON.stringify(cmd));
    expect(shown("[data-approval-parameters]")).toBeNull();
    act(() => details().click());
    expect(shown("[data-approval-command]")?.textContent).toBe(JSON.stringify(cmd));
    const parameters = shown("[data-approval-parameters]")!;
    const original = parameters.querySelector<HTMLButtonElement>("[data-testid=approval-parameters-original] button")!;
    expect(parameters.textContent).not.toContain("timeout");
    act(() => original.click());
    expect(parameters.textContent).toContain(JSON.stringify({ cmd, timeout: 60 }, null, 2));
  });
});
