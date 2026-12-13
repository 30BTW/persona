// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { api } from "./api";
import { parseDocument } from "./configuration/contract";
import { MANAGER_HEADER } from "./manager-choice";
import { uiLabSource } from "./ui-lab-source";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
afterEach(() => {
  vi.resetAllMocks();
  localStorage.clear();
});

const manager = "example";
const labs = ["focused_directions", "task_detail_tabs", "rpg_role_icons"] as const;

it.each(labs)("saves an unset %s and honors explicit opt-out", async (id) => {
  const source = uiLabSource(manager, id);
  const request = vi.mocked(api);
  request.mockResolvedValueOnce({ manager, [id]: null });
  const doc = parseDocument(await source.read()).doc;
  expect(doc.values[id]).toBe(false);
  request.mockResolvedValueOnce({ manager, [id]: true });
  const saved = parseDocument(await source.update({ ...doc, changes: { [id]: true } })).doc;
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    headers: { [MANAGER_HEADER]: manager }, json: { [id]: true, expected_ui_labs: { [id]: null } },
  }));
  expect(saved.values[id]).toBe(true);
  expect(localStorage.length).toBe(0);
  localStorage.setItem(`persona.labs.${id}`, "1");
  request.mockResolvedValueOnce({ manager, [id]: false });
  expect(parseDocument(await source.update({ ...saved, reset: [id] })).doc.values[id]).toBe(false);
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    json: { [id]: false, expected_ui_labs: { [id]: true } },
  }));
});

it.each(labs)("keeps %s local on older managers and refuses a stale fallback after upgrade", async (id) => {
  const source = uiLabSource(manager, id);
  const request = vi.mocked(api).mockResolvedValue({ manager });
  const doc = parseDocument(await source.read()).doc;
  await source.update({ ...doc, changes: { [id]: true } });
  const saved = parseDocument(await source.read()).doc;
  expect(saved.values[id]).toBe(true);
  expect(localStorage.getItem(`persona.labs.${id}`)).toBe("1");
  expect(request.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(false);
  request.mockResolvedValueOnce({ manager, [id]: null });
  await expect(source.update({ ...saved, reset: [id] })).rejects.toMatchObject({ code: "configuration_conflict" });
});
