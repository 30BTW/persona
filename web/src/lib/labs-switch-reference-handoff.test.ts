import { afterEach, expect, it, vi } from "vitest";
import { api, ApiError } from "./api";
import { parseDocument } from "./configuration/contract";
import { switchReferenceHandoffLabsSource } from "./labs-switch-reference-handoff";
import { MANAGER_HEADER } from "./manager-choice";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
afterEach(() => vi.resetAllMocks());

const manager = "example";
const source = switchReferenceHandoffLabsSource(manager);
const request = vi.mocked(api);

it("saves and resets only the selected assistant's handoff choice using the last confirmed value", async () => {
  request.mockResolvedValueOnce({ manager, switch_reference_handoff: false });
  const { doc } = parseDocument(await source.read());
  expect(doc.groups[0].fields[0]).toMatchObject({ kind: "toggle", default: false });
  expect(request).toHaveBeenCalledWith("/assistant", expect.objectContaining({ headers: { [MANAGER_HEADER]: manager } }));
  request.mockResolvedValueOnce({ manager, switch_reference_handoff: true });
  const { doc: saved } = parseDocument(await source.update({ ...doc, changes: { switch_reference_handoff: true } }));
  expect(saved.values.switch_reference_handoff).toBe(true);
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    method: "PUT", headers: { [MANAGER_HEADER]: manager },
    json: { switch_reference_handoff: true, expected_switch_reference_handoff: false },
  }));
  request.mockResolvedValueOnce({ manager, switch_reference_handoff: false });
  const reset = await source.update({ ...saved, reset: ["switch_reference_handoff"] });
  expect(parseDocument(reset).doc.values.switch_reference_handoff).toBe(false);
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    json: { switch_reference_handoff: false, expected_switch_reference_handoff: true },
  }));
});

it("leaves older assistants read-only and rejects mismatched or stale saves", async () => {
  request.mockResolvedValueOnce({ manager });
  const { doc } = parseDocument(await source.read());
  expect(doc.groups[0].fields[0].read_only).toBe(true);
  await expect(source.update({ ...doc, changes: { switch_reference_handoff: true } })).rejects.toThrow();
  expect(request).toHaveBeenCalledTimes(1);
  const update = { ...doc, revision: "false", changes: { switch_reference_handoff: true } };
  request.mockResolvedValueOnce({ manager: "other", switch_reference_handoff: true });
  await expect(source.update(update)).rejects.toMatchObject({ code: "configuration_unavailable" });
  request.mockResolvedValueOnce({ manager, switch_reference_handoff: false });
  await expect(source.update(update)).rejects.toMatchObject({ code: "configuration_unavailable" });
  request.mockRejectedValueOnce(new ApiError(409, "Setting changed", { code: "configuration_conflict" }));
  await expect(source.update(update)).rejects.toMatchObject({ code: "configuration_conflict" });
});
