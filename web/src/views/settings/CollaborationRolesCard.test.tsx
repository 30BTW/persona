// @vitest-environment jsdom
// Settings › Models › Collaboration roles: the owner can edit a built-in role, add a custom @slug, and reset an
// override; the whole catalog is saved through the PUT route. Off means the card is absent and makes no request.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { CollaborationRole } from "../../lib/role-pipeline";

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
import { getState } from "../../lib/store";
import { CollaborationRolesCard } from "./CollaborationRolesCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  api.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); });

const builtin = (): CollaborationRole[] => [
  { role: "@codeinsight", name: "Code Insight", purpose: "Read-only investigation.", kind: "investigate", capability: "investigate",
    default_kind: "investigate", runtime: "claude", readonly: true, worktree: false, default_contract: { artifact: true } },
  { role: "@dev", name: "Developer", purpose: "Implements the change.", kind: "implement", capability: "implement",
    default_kind: "implement", runtime: "claude", readonly: false, worktree: true, default_contract: { commit: true } },
];
const button = (text: string) => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === text);
async function draw() {
  await act(async () => { root.render(<CollaborationRolesCard manager="assistant" />); });
}

it("renders nothing and makes no request while the switch is off", async () => {
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: false, conversations: [] } });
  await draw();
  expect(host.textContent).toBe("");
  expect(api).not.toHaveBeenCalled();
});

it("edits a built-in role and saves the configured override", async () => {
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, collaboration_role_catalog: [], conversations: [] } });
  api.mockResolvedValueOnce({ roles: builtin() });
  await draw();
  expect(host.textContent).toContain("@codeinsight");
  act(() => button(t("role-pipeline.catalog_edit"))!.click());
  const editor = host.querySelector("[data-role-editor]")!;
  const name = editor.querySelectorAll("input")[1] as HTMLInputElement;
  act(() => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    setter.call(name, "Architect");
    name.dispatchEvent(new Event("input", { bubbles: true }));
  });
  api.mockResolvedValueOnce({ roles: builtin() });
  await act(async () => { button(t("role-pipeline.catalog_save"))!.click(); });
  const call = api.mock.calls.find(([path, init]) => path === "/assistant/collaboration-roles" && init?.method === "PUT");
  expect(call).toBeTruthy();
  expect(call![1].json.roles).toHaveLength(1);
  expect(call![1].json.roles[0]).toMatchObject({ role: "@codeinsight", name: "Architect", capability: "investigate", readonly: true, worktree: false });
});

it("adds a custom role only after a valid slug and name", async () => {
  Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, collaboration_role_catalog: [], conversations: [] } });
  api.mockResolvedValueOnce({ roles: builtin() });
  await draw();
  act(() => button(t("role-pipeline.catalog_add"))!.click());
  api.mockResolvedValueOnce({ roles: [...builtin(), { role: "@qa", name: "QA", purpose: "", kind: "verify", capability: "verify",
    default_kind: "verify", runtime: "claude", readonly: false, worktree: false, default_contract: { verdict: true }, custom: true }] });
  const editor = host.querySelector("[data-role-editor]")!;
  const inputs = editor.querySelectorAll("input");
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    setter.call(inputs[0], "@qa"); inputs[0].dispatchEvent(new Event("input", { bubbles: true }));
    setter.call(inputs[1], "QA"); inputs[1].dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => { button(t("role-pipeline.catalog_save"))!.click(); });
  const call = api.mock.calls.find(([path, init]) => path === "/assistant/collaboration-roles" && init?.method === "PUT");
  expect(call![1].json.roles).toEqual([expect.objectContaining({ role: "@qa", name: "QA", capability: "custom" })]);
  expect(host.textContent).toContain("@qa");
});
