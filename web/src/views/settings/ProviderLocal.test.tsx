// @vitest-environment jsdom
// "This computer's CLI" (#4406, docs/integrations/launchers.md): adding it from Add provider or from a launcher found on a
// computer, the list and detail of a registration beside the computers' own launcher of the same name, and a computer
// whose Persona is too old for it.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { resetReadiness } from "../../lib/readiness";
import { getState } from "../../lib/store";
import { Models } from "./ModelProviders";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MACHINES = [{ id: "desk", name: "Desk", online: true }, { id: "box", name: "Test box", online: true }];
const FOUND = { name: "mycc", source: "path", agent: "claude", machines: ["desk", "box"] };
const REGISTERED = { name: "mycc", display_name: "My wrapper", source: "persona", kind: "launcher", local: true, program: "~/bin/mycc", args: ["--settings=/tmp/a b.json"], model: "glm-x", small_model: "glm-mini", share: "selected", scope_machines: ["desk"], has_env: true };

type Call = { method: string; path: string; body?: Record<string, unknown> };
let calls: Call[] = [];
let registration: typeof REGISTERED | null = null;
let outdated = false;
let found = FOUND;

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
// what the hub lists: the registration, and the computers' own launcher where it does not apply
const listed = () => {
  if (!registration) return [found];
  const scope: string[] = registration.share === "selected" ? registration.scope_machines : MACHINES.map((m) => m.id);
  const rest = found.machines.filter((id) => !scope.includes(id));
  return [registration, ...(rest.length ? [{ ...found, machines: rest }] : [])];
};
function hub(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const [path, query] = String(input).replace(/^.*\/api\/v1/, "").split("?");
  const method = init?.method ?? "GET";
  const body = init?.body ? JSON.parse(String(init.body)) : undefined;
  calls.push({ method, path: query ? `${path}?${query}` : path!, body });
  const params = new URLSearchParams(query);
  const machine = params.get("machine");
  // the hub leaves out the computers' own launcher of a registered name unless it is asked for (same_name)
  if (path === "/launchers" && method === "GET") return Promise.resolve(json({ launchers: params.get("same_name") === "1" || !registration ? listed() : [registration] }));
  if (path === "/launchers" && method === "POST") {
    registration = body as typeof REGISTERED;
    return Promise.resolve(json({ launcher: { ...body, source: "persona" } }));
  }
  if (path === "/launchers/presets") return Promise.resolve(json({ presets: [] }));
  if (path === "/launchers/mycc/check") {
    if (outdated) return Promise.resolve(json({ error: "update Persona there", code: "node_outdated" }, 409));
    return Promise.resolve(json({ check: { ok: true, millis: 120, model: "glm-x" } }));
  }
  if (path === "/launchers/mycc" && method === "DELETE") {
    registration = null;
    return Promise.resolve(json({ ok: true }));
  }
  if (path === "/launchers/mycc" && method === "PUT") return Promise.resolve(json({ launcher: { ...registration, ...body } }));
  if (path === "/launchers/mycc") {
    const own = !registration || (!!machine && !registration.scope_machines.includes(machine));
    return Promise.resolve(json({ launcher: own ? listed().at(-1) : registration }));
  }
  return Promise.resolve(json({}));
}

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 12; i++) await act(async () => { await Promise.resolve(); });
};
const text = () => document.body.textContent ?? "";
const dialog = () => document.body.querySelector<HTMLElement>('[role="dialog"]')!;
const button = (label: string, within: ParentNode = document.body) => {
  const buttons = [...within.querySelectorAll("button")];
  return buttons.find((b) => b.textContent?.trim() === label) ?? buttons.find((b) => b.textContent?.includes(label));
};
const click = async (label: string, within?: ParentNode) => {
  const b = button(label, within);
  expect(b, label).toBeTruthy();
  await act(async () => b!.click());
  await flush();
};
const field = (label: string) => {
  const l = [...document.body.querySelectorAll("label")].find((x) => x.textContent === label);
  expect(l, label).toBeTruthy();
  return document.getElementById(l!.htmlFor) as HTMLInputElement | HTMLTextAreaElement;
};
function type(input: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const set = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(input), "value")!.set!;
  act(() => {
    set.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
const rows = () => [...host.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.querySelector(".text-ink")?.textContent && /mycc|My wrapper/.test(b.textContent ?? ""));
const save = () => button(t("common.save"), dialog())!;
const sent = (method: string, path: string) => calls.filter((c) => c.method === method && c.path === path);

async function show() {
  await act(async () => root.render(<Models />));
  await flush();
}
async function openAdd() {
  await show();
  await click(t("settings.add_provider"));
  await click(t("settings-providerlocal.title"), dialog());
}

beforeAll(() => loadPages());
beforeEach(() => {
  calls = [];
  registration = null;
  outdated = false;
  found = FOUND;
  history.replaceState(null, "", "/settings?tab=models");
  resetReadiness();
  Object.assign(getState(), { features: ["builtin_presets", "launcher_scope"], machines: MACHINES });
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
  Object.assign(getState(), { features: [], machines: [] });
});

describe("adding this computer's CLI", () => {
  it("shows only its own fields", async () => {
    await openAdd();
    const labels = [...dialog().querySelectorAll("label")].map((l) => l.textContent);
    expect(labels).toEqual(["name", "display_name", "program", "args", "env", "model", "computers"].map((k) => t(`settings-providerlocal.${k}` as "settings-providerlocal.name")));
    expect(text()).not.toContain("API Key");
    expect(text()).not.toContain("Base URL");
    expect(text()).not.toContain(t("settings-providerwizard.proxy"));
  });

  it("does not save until computers are chosen, and says why", async () => {
    await openAdd();
    type(field(t("settings-providerlocal.name")), "mycc");
    expect([...dialog().querySelectorAll('[role="radio"]')].map((r) => r.getAttribute("aria-checked"))).toEqual(["false", "false"]);
    expect(save().disabled).toBe(true);
    expect(dialog().querySelector('[role="alert"]')!.textContent).toBe(t("lib-local-launcher.pick_scope"));
    await click(t("settings-providerscope.share_selected"), dialog());
    expect(save().disabled).toBe(true);
    expect(dialog().querySelector('[role="alert"]')!.textContent).toBe(t("lib-provider-scope.pick_machine"));
    await click("Desk", dialog());
    expect(save().disabled).toBe(false);
  });

  it("posts the local fields and nothing of a gateway's", async () => {
    await openAdd();
    type(field(t("settings-providerlocal.name")), "mycc");
    type(field(t("settings-providerlocal.program")), "~/bin/mycc");
    type(field(t("settings-providerlocal.args")), "--settings=/tmp/x.json  --verbose");
    type(field(t("settings-providerlocal.env")), "A=1\n");
    await click(t("settings-providerscope.share_all"), dialog());
    await click(t("common.save"), dialog());
    expect(sent("POST", "/launchers")[0]!.body).toEqual({ name: "mycc", kind: "launcher", local: true, display_name: "", program: "~/bin/mycc", model: "", args: ["--settings=/tmp/x.json", "--verbose"], env: "A=1", share: "all" });
  });

  it("keeps the program and --settings notes folded until opened", async () => {
    await openAdd();
    const notes = button(t("settings-providerlocal.notes"), dialog())!;
    expect(notes.getAttribute("aria-expanded")).toBe("false");
    await act(async () => notes.click());
    expect(notes.getAttribute("aria-expanded")).toBe("true");
    expect(dialog().textContent).toContain(t("settings-providerlocal.note_file"));
    expect(dialog().textContent).toContain("--settings=");
  });

  it("is not offered by a hub without device scopes", async () => {
    Object.assign(getState(), { features: ["builtin_presets"] });
    await show();
    await click(t("settings.add_provider"));
    expect(button(t("settings-providerlocal.title"), dialog())).toBeUndefined();
  });
});

describe("registering a found launcher", () => {
  it("keeps its name and computers, and saves them", async () => {
    await show();
    await act(async () => rows()[0]!.click());
    await flush();
    await click(t("settings-providerlocal.register"), dialog());
    // a PATH script is a file: what the program must be stays in the folded notes
    expect(dialog().textContent).not.toContain(t("settings-providerlocal.note_file"));
    const name = field(t("settings-providerlocal.name"));
    expect([name.value, name.disabled]).toEqual(["mycc", true]);
    expect(field(t("settings-providerlocal.program")).value).toBe("mycc");
    await click(t("common.save"), dialog());
    expect(sent("POST", "/launchers")[0]!.body).toMatchObject({ name: "mycc", local: true, program: "mycc", share: "selected", scope_machines: ["desk", "box"] });
  });

  it("says by the program field that a shell's launcher has to be a file", async () => {
    found = { ...FOUND, source: "zshrc" };
    await show();
    await act(async () => rows()[0]!.click());
    await flush();
    await click(t("settings-providerlocal.register"), dialog());
    const note = t("settings-providerlocal.note_file");
    expect(button(t("settings-providerlocal.notes"), dialog())!.getAttribute("aria-expanded")).toBe("false");
    expect(dialog().textContent).toContain(note);
    await click(t("settings-providerlocal.notes"), dialog());
    expect(dialog().textContent!.split(note)).toHaveLength(2);
  });
});

describe("a registration beside the computers' own launcher", () => {
  it("lists both and reads each one's own, without gateway actions", async () => {
    registration = REGISTERED;
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    await show();
    expect(sent("GET", "/launchers?same_name=1&runtime_sources=1")).toHaveLength(1);
    expect(rows()).toHaveLength(2);
    // on a narrow screen, where the right column is hidden, each says its computer under its name
    expect(rows().map((r) => r.querySelector('[data-testid="launcher-computers"]')?.textContent)).toEqual(["Desk", "Test box"]);
    expect(errors.mock.calls.flat().join(" ")).not.toContain("same key");
    errors.mockRestore();

    await act(async () => rows()[0]!.click());
    await flush();
    expect(sent("GET", "/launchers/mycc")).toHaveLength(1);
    expect(dialog().textContent).toContain("~/bin/mycc");
    expect(dialog().textContent).toContain(t("settings-providerlocal.args"));
    expect(dialog().textContent).not.toContain(t("settings.extra_args"));
    expect(dialog().querySelector('[data-testid="launcher-quota"]')).toBeNull();
    expect(dialog().textContent).not.toContain("Base URL");
    expect(dialog().textContent).not.toContain("API Key");
    await act(async () => dialog().querySelector<HTMLButtonElement>('[aria-label="' + t("common.close") + '"]')?.click());
    await flush();

    await act(async () => rows()[1]!.click());
    await flush();
    expect(sent("GET", "/launchers/mycc?machine=box")).toHaveLength(1);
    expect(dialog().textContent).toContain(t("settings-providerlocal.twin_note", { name: "mycc", machine: "Test box" }));
    // by name, hiding would delete the registration and a quota would read it
    expect(button(t("settings.hide_in_persona"), dialog())).toBeUndefined();
    expect(button(t("settings-providerlocal.register"), dialog())).toBeUndefined();
    expect(sent("GET", "/launchers/mycc/quota")).toHaveLength(0);
  });

  it("tests a registration on the computers it is registered for", async () => {
    registration = REGISTERED;
    await show();
    await act(async () => rows()[0]!.click());
    await flush();
    await click(t("settings.test"), dialog());
    expect(calls.filter((c) => c.path.startsWith("/launchers/mycc/check")).map((c) => c.path)).toEqual(["/launchers/mycc/check?machine=desk"]);
  });

  it("asks to update a computer whose Persona is too old, not that the launcher is missing", async () => {
    registration = REGISTERED;
    outdated = true;
    await show();
    await act(async () => rows()[0]!.click());
    await flush();
    await click(t("settings.test"), dialog());
    expect(dialog().textContent).toContain(t("settings-providerlocal.node_outdated", { machine: "Desk" }));
    expect(dialog().querySelector("a")!.textContent).toBe(t("settings-providerlocal.open_computer", { machine: "Desk" }));
  });

  it("brings the found launcher back once the registration is deleted", async () => {
    registration = REGISTERED;
    await show();
    await act(async () => rows()[0]!.click());
    await flush();
    await click(t("settings.delete_provider"), dialog());
    await click(t("settings.confirm_delete"), dialog());
    expect(sent("DELETE", "/launchers/mycc")).toHaveLength(1);
    expect(rows()).toHaveLength(1);
    expect(rows()[0]!.textContent).not.toContain(t("settings-providerlocal.title"));
  });

  it("edits a registration, keeping what the form does not show", async () => {
    registration = REGISTERED;
    await show();
    await act(async () => rows()[0]!.click());
    await flush();
    await click(t("settings.edit"), dialog());
    type(field(t("settings-providerlocal.model")), "glm-y");
    await click(t("common.save"), dialog());
    expect(sent("PUT", "/launchers/mycc")[0]!.body).toEqual({ name: "mycc", kind: "launcher", local: true, display_name: "My wrapper", program: "~/bin/mycc", model: "glm-y", args: ["--settings=/tmp/a b.json"], small_model: "glm-mini" });
  });
});
