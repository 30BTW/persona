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
const id = "focused_directions";
const source = uiLabSource(manager, id);
const read = async () => parseDocument(await source.read()).doc;

it("advertises an unset shared lab, saves against that value, and honors explicit opt-out", async () => {
  const request = vi.mocked(api);
  request.mockResolvedValueOnce({ manager, [id]: null });
  const doc = await read();
  expect(doc.values[id]).toBe(false);
  request.mockResolvedValueOnce({ manager, [id]: true });
  const saved = parseDocument(await source.update({ ...doc, changes: { [id]: true } })).doc;
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    headers: { [MANAGER_HEADER]: manager }, json: { [id]: true, expected_ui_labs: { [id]: null } },
  }));
  expect(saved.values[id]).toBe(true);
  expect(localStorage.length).toBe(0);
  localStorage.setItem("persona.labs.focused_directions", "1");
  request.mockResolvedValueOnce({ manager, [id]: false });
  expect(parseDocument(await source.update({ ...saved, reset: [id] })).doc.values[id]).toBe(false);
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    json: { [id]: false, expected_ui_labs: { [id]: true } },
  }));
});

it("keeps old managers local and refuses a stale fallback after upgrade", async () => {
  const request = vi.mocked(api).mockResolvedValue({ manager });
  const doc = await read();
  await source.update({ ...doc, changes: { [id]: true } });
  const saved = await read();
  expect(saved.values[id]).toBe(true);
  expect(localStorage.getItem("persona.labs.focused_directions")).toBe("1");
  expect(request.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(false);
  request.mockResolvedValueOnce({ manager, [id]: null });
  await expect(source.update({ ...saved, reset: [id] })).rejects.toMatchObject({ code: "configuration_conflict" });
});
