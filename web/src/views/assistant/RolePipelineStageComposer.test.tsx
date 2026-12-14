// @vitest-environment jsdom
// The shared stage composer: presets come from the owner's catalog, stages are reorderable, readonly ceilings hold, and
// a parent's fresh inline onChange must not re-fire (the plan card passes one every render).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { CollaborationRole, RolePipelineStage } from "../../lib/role-pipeline";

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
import RolePipelineStageComposer from "./RolePipelineStageComposer";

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

const role = (slug: string, name: string, capability: CollaborationRole["capability"], extra: Partial<CollaborationRole> = {}): CollaborationRole => ({
  role: slug, name, purpose: "", capability, kind: capability, default_kind: capability, runtime: "claude",
  readonly: false, worktree: false, default_contract: {}, ...extra,
});
const ROLES = [
  role("@codeinsight", "Code Insight", "investigate", { readonly: true, default_contract: { artifact: true } }),
  role("@dev", "Developer", "implement", { worktree: true, default_contract: { commit: true } }),
  role("@review", "Reviewer", "review", { readonly: true, default_contract: { commit: true, verdict: true } }),
  role("@qa", "QA", "verify", { custom: true, default_contract: { verdict: true } }),
];

async function draw(onChange?: (stages: RolePipelineStage[]) => void) {
  await act(async () => { root.render(<RolePipelineStageComposer manager="assistant" onChange={onChange} />); });
}

it("offers only the presets the configured catalog can express", async () => {
  api.mockResolvedValue({ roles: ROLES });
  await draw();
  const presets = [...host.querySelectorAll("[data-composer-preset]")].map((b) => b.getAttribute("data-composer-preset"));
  expect(presets).toEqual(["full", "custom"]);
  expect(host.querySelectorAll("[data-composer-stage]")).toHaveLength(3);
  expect(host.textContent).toContain("@codeinsight");
  expect(host.textContent).toContain("@review");
});

it("adds, reorders and removes stages within one to six", async () => {
  api.mockResolvedValue({ roles: ROLES });
  await draw();
  const add = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("role-pipeline.composer_add"))!;
  act(() => add.click());
  expect(host.querySelectorAll("[data-composer-stage]")).toHaveLength(4);
  const values = () => [...host.querySelectorAll<HTMLSelectElement>("[data-composer-stage] select")].map((s) => s.value);
  expect(values()).toEqual(["@codeinsight", "@dev", "@review", "@codeinsight"]);
  act(() => host.querySelector<HTMLButtonElement>(`[data-composer-stage="3"] button[aria-label="${t("role-pipeline.composer_up")}"]`)!.click());
  expect(values()).toEqual(["@codeinsight", "@dev", "@codeinsight", "@review"]);
  const remove = host.querySelector<HTMLButtonElement>(`[data-composer-stage="3"] button[aria-label="${t("role-pipeline.composer_remove")}"]`)!;
  act(() => remove.click());
  expect(host.querySelectorAll("[data-composer-stage]")).toHaveLength(3);
});

it("blocks a commit contract on a read-only investigation", async () => {
  api.mockResolvedValue({ roles: ROLES });
  await draw();
  const commit = host.querySelector<HTMLButtonElement>('[data-composer-stage="0"] [data-composer-contract="commit"]')!;
  expect(commit.disabled).toBe(true);
  expect(commit.getAttribute("title")).toBeTruthy();
});

it("does not re-fire onChange when the parent passes a fresh callback for the same stages", async () => {
  api.mockResolvedValue({ roles: ROLES });
  const calls: RolePipelineStage[][] = [];
  await draw((stages) => calls.push(stages));
  const afterLoad = calls.length;
  expect(afterLoad).toBeGreaterThan(0);
  await act(async () => { root.render(<RolePipelineStageComposer manager="assistant" onChange={(stages) => calls.push(stages)} />); });
  expect(calls.length).toBe(afterLoad);
});
