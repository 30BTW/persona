// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { ModelProvider } from "../../lib/model-config";
import { getState, reset } from "../../lib/store";
import { purposeLauncherCatalog, useLauncherModels } from "./ModelBindingPickers";
import { Models } from "./ModelProviders";
import { PurposeEditor } from "./ModelPurposeEditor";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
vi.mock("./ProviderImport", () => ({ ProviderImport: () => null }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const dsh = { machine_id: "mac", machine_name: "MacBook", runtime: "dsh", name: "dsh", assistant: true, agent_start: true, single_call: false };
const agy = { machine_id: "desk", machine_name: "Desktop", runtime: "agy", name: "ag-start", assistant: false, agent_start: true, single_call: true };
const base = [{ name: "team", source: "persona", display_name: "Team API", kind: "api" }];
const legacyDsh = { name: "dsh", source: "dsh", display_name: "Legacy runtime list entry", machines: ["mac"] };
const agentDefault = { id: "agent.new" };
const provider: ModelProvider = { id: "launcher.dsh", kind: "launcher", name: "DSH", source: "dsh", machines: ["mac"] };
let launchers: unknown;
let host: HTMLDivElement;
let root: Root;
let reads: { url: URL; method: string }[];
let writes: unknown[];
let detailProvider: ModelProvider;
let catalogMachine: string;
let savedModel: string | undefined;

beforeEach(async () => {
  await initI18n("en");
  reset();
  Object.assign(getState(), { loaded: true });
  reads = [];
  writes = [];
  detailProvider = { ...provider, runtime_machine: "mac" };
  catalogMachine = "mac";
  savedModel = "example-model";
  launchers = { launchers: [...base, legacyDsh], runtime_sources: [dsh, agy] };
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), location.origin);
    reads.push({ url, method: init?.method ?? "GET" });
    if (init?.method === "PATCH") writes.push(JSON.parse(String(init.body)));
    const path = url.pathname.replace(/^.*\/api\/v1/, "");
    const binding = { provider: provider.id, model: savedModel };
    const payload = path === "/launchers" ? launchers : path === "/model-config/providers/launcher.dsh/models"
      ? { machine: catalogMachine, models: [{ id: "example-model" }] } : path === "/model-config/purposes/agent.new"
      ? { providers: [detailProvider], purpose: { id: "agent.new", name: "Agent default", group: "agents", kind: "launcher", launch: "engine",
        fields: ["provider", "model", "effort"], override: binding, effective: binding, revision: 4, provider_ids: [provider.id] } } : {};
    return new Response(JSON.stringify(payload), { headers: { "content-type": "application/json" } });
  }));
  history.replaceState(null, "", "/settings?tab=models&view=connections");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  history.replaceState(null, "", "/settings");
  vi.unstubAllGlobals();
});

async function render(element: React.ReactNode) {
  await act(async () => root.render(element));
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
}

it("lists runtime capabilities by machine without adding provider actions or reading launcher details", async () => {
  await render(<Models />);
  const request = reads.find((r) => r.url.pathname.endsWith("/launchers"))!;
  expect(request.url.search).toBe("?same_name=1&runtime_sources=1");
  const rows = [...host.querySelectorAll("[data-runtime-connection]")];
  expect(rows.map((row) => Array.from(row.querySelectorAll("p"), (p) => p.textContent))).toEqual([
    ["MacBook · dsh", "Supports: Assistant conversations and starting Agents", "Single-call is not available from this source, so it cannot run lightweight tasks."],
    ["Desktop · Antigravity", "ag-start", "Supports: starting Agents and Single-call"],
  ]);
  expect(rows.every((row) => !row.querySelector("button, a, input"))).toBe(true);
  expect(host.textContent).toContain("Team API");
  expect(host.textContent).not.toContain("Legacy runtime list entry");
  expect(reads.every((r) => r.method === "GET" && !r.url.pathname.includes("/launchers/dsh"))).toBe(true);

  const search = host.querySelector<HTMLInputElement>(`[aria-label="${t("settings.search_providers")}"]`)!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, "macbook");
    search.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect(host.querySelectorAll("[data-runtime-connection]")).toHaveLength(1);
  expect(host.querySelector("[data-runtime-connection] p")?.textContent).toBe("MacBook · dsh");
});

it("preserves the existing connection list when an older hub omits runtime inventory", async () => {
  launchers = { launchers: base };
  await render(<Models />);
  expect(host.querySelector("[data-runtime-connection]")).toBeNull();
  expect(host.textContent).toContain("Team API");
});

function AgentDefaultCatalog({ machines, assigned }: { machines: string[]; assigned?: string }) {
  const target = purposeLauncherCatalog(provider.id, { ...agentDefault, machine_id: assigned }, { ...provider, machines });
  const { list } = useLauncherModels(target.providerId, { machine: target.machine, purpose: target.purpose });
  return <output>{list.list?.models[0]?.id}</output>;
}

it("passes the purpose and one exact runtime machine and clears results rather than guessing", async () => {
  const catalogs = () => reads.filter((r) => r.url.pathname.endsWith("/launcher.dsh/models")).map((r) => r.url.search);
  await render(<AgentDefaultCatalog machines={["mac"]} />);
  expect(catalogs()).toEqual(["?machine=mac&purpose=agent.new"]);
  expect(host.querySelector("output")?.textContent).toBe("example-model");
  await render(<AgentDefaultCatalog machines={["mac", "desk"]} />);
  expect(catalogs()).toHaveLength(1);
  expect(host.querySelector("output")?.textContent).toBe("");
  await render(<AgentDefaultCatalog machines={["mac"]} assigned="desk" />);
  expect(catalogs()).toHaveLength(1);
});

it.each([
  { label: "attested runtime", marker: "mac", reader: "mac", model: "example-model", expected: [{ revision: 4, provider: provider.id, model: "example-model", effort: null, runtime_machine: "mac" }] },
  { label: "legacy runtime", marker: undefined, reader: "mac", model: "example-model", expected: [{ revision: 4, provider: provider.id, model: "example-model", effort: null }] },
  { label: "follow runtime default", marker: "mac", reader: "mac", model: undefined, expected: [{ revision: 4, provider: provider.id, model: null, effort: null }] },
  { label: "different catalog reader", marker: "mac", reader: "desk", model: "example-model", expected: [] },
])("saves $label only with the applicable catalog precondition", async ({ marker, reader, model, expected }) => {
  detailProvider = { ...provider, runtime_machine: marker };
  catalogMachine = reader;
  savedModel = model;
  const noop = () => {};
  await render(<PurposeEditor manager="mgr" id="agent.new" sourceName={() => undefined} onOpen={noop} onProviders={noop} onClose={noop} onSaved={noop} />);
  const save = [...document.querySelectorAll("button")].find((button) => button.textContent === t("common.save"));
  expect(save).toBeDefined();
  expect(save!.disabled).toBe(false);
  await act(async () => save!.click());
  expect(writes).toEqual(expected);
  if (!expected.length) expect(document.querySelector('[role="alert"]')?.textContent).toBe(t("settings-modelconfiguration.conflict"));
});
