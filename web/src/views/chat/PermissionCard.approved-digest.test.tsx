// @vitest-environment jsdom
// U1-V4: edited outward/preview cards bind the approved text digest even when the card carries no
// draft_sha256 or lint_report (an outward MCP tool without sensitivity outward). Unedited cards without
// draft_sha256/lint_report and edited non-outward cards stay digest-free, matching the server contract.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setConfirmationEnabled } from "../../lib/approval-confirmation";
import { loadPages } from "../../lib/lazy-page";
import { sha256HexSync } from "../../lib/sha256";
import { getState } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { InteractionCard } from "./Interactions";

await loadPages();

const apiState = vi.hoisted(() => ({
  calls: [] as { path: string; body: Record<string, unknown> }[],
}));

vi.mock("../../lib/ops", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/ops")>(),
  apiOp: vi.fn(async (path: string, init: { json: Record<string, unknown> }) => {
    apiState.calls.push({ path, body: init.json });
    return {};
  }),
}));

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const BASE = "Original outgoing body";

function mcpCard(overrides: Partial<Interaction> = {}): Interaction {
  return {
    id: "p_mcp_digest",
    machine_id: "m",
    session_id: "s",
    kind: "permission",
    tool_name: "mcptest_send",
    summary: "Send outward MCP write",
    outward_write: true,
    decision_class: "outward",
    editable_text: BASE,
    message_preview: {
      channel: "mcp_outward",
      operation: "write",
      target_name: "External",
      body: BASE,
      body_sha256: sha256HexSync(BASE),
      editable: true,
    },
    ...overrides,
  };
}

function bashCard(): Interaction {
  return {
    id: "p_bash_digest",
    machine_id: "m",
    session_id: "s",
    kind: "permission",
    tool_name: "Bash",
    summary: "Run a command",
    editable_text: "echo hello",
  };
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  apiState.calls.length = 0;
  setConfirmationEnabled(false);
  Object.assign(getState(), {
    sessions: { m: [{ machine_id: "m", session_id: "s" } as Session] },
    interactions: [],
    answered: {},
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  setConfirmationEnabled(true);
  host.remove();
});

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === text);
const setValue = (el: HTMLInputElement | HTMLTextAreaElement, value: string) => act(() => {
  Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
});

describe("PermissionCard approved_text_sha256 contract", () => {
  it("omits the digest on edited non-outward cards", async () => {
    act(() => root.render(<InteractionCard ix={bashCard()} />));
    await flush();
    act(() => button(t("chat-interactions.edit_text"))!.click());
    await flush();
    const edited = "echo edited";
    setValue(host.querySelector("textarea")!, edited);
    await flush();
    act(() => button(t("chat-interactions.allow"))!.click());
    await flush();
    expect(apiState.calls).toEqual([
      { path: "/interactions/p_bash_digest/resolve", body: { allow: true, edited_text: edited } },
    ]);
  });

  it("omits the digest on unedited outward_write cards without draft_sha256 or lint_report", async () => {
    act(() => root.render(<InteractionCard ix={mcpCard()} />));
    await flush();
    act(() => button(t("chat-interactions.allow"))!.click());
    await flush();
    expect(apiState.calls).toEqual([
      { path: "/interactions/p_mcp_digest/resolve", body: { allow: true } },
    ]);
  });

  it("binds the edited digest on edited outward preview cards without draft_sha256 or lint_report", async () => {
    act(() => root.render(<InteractionCard ix={mcpCard()} />));
    await flush();
    act(() => button(t("chat-interactions.edit_text"))!.click());
    await flush();
    const edited = "Edited outgoing body";
    setValue(host.querySelector("textarea")!, edited);
    await flush();
    act(() => button(t("chat-interactions.allow"))!.click());
    await flush();
    expect(apiState.calls).toEqual([
      {
        path: "/interactions/p_mcp_digest/resolve",
        body: { allow: true, edited_text: edited, approved_text_sha256: sha256HexSync(edited) },
      },
    ]);
  });

  it("keeps the voice-gate digest on unedited cards with draft_sha256", async () => {
    act(() => root.render(<InteractionCard ix={mcpCard({ draft_sha256: sha256HexSync(BASE) })} />));
    await flush();
    act(() => button(t("chat-interactions.allow"))!.click());
    await flush();
    expect(apiState.calls).toEqual([
      {
        path: "/interactions/p_mcp_digest/resolve",
        body: { allow: true, approved_text_sha256: sha256HexSync(BASE) },
      },
    ]);
  });
});
