import { afterEach, expect, it, vi } from "vitest";
import { api, ApiError } from "./api";
import { parseDocument } from "./configuration/contract";
import { collaborationRolesLabsSource } from "./labs-collaboration-roles";
import { MANAGER_HEADER } from "./manager-choice";
import { onHubEvent, patchAssistant } from "./store";

const { selection } = vi.hoisted(() => ({ selection: { manager: "work" } }));
vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
vi.mock("./manager-choice", async (original) => ({ ...await original<typeof import("./manager-choice")>(), shownManager: () => selection.manager }));
vi.mock("./store", () => ({ onHubEvent: vi.fn(), patchAssistant: vi.fn() }));
afterEach(() => { vi.resetAllMocks(); selection.manager = "work"; });

it("reads, saves and resets the selected assistant's collaboration trial", async () => {
  const manager = "work";
  const source = collaborationRolesLabsSource(manager);
  const request = vi.mocked(api);
  request.mockResolvedValueOnce({ manager, collaboration_roles: false });
  const { doc } = parseDocument(await source.read());
  expect(doc.id).toBe("assistant-collaboration-roles");
  expect(doc.revision).toBe("false");
  expect(doc.values.collaboration_roles).toBe(false);
  expect(doc.groups[0].fields[0]).toMatchObject({ default: false });
  expect(request).toHaveBeenCalledWith("/assistant", expect.objectContaining({ headers: { [MANAGER_HEADER]: manager } }));

  request.mockResolvedValueOnce({ manager, collaboration_roles: true, settings_revision: "saved" });
  const { doc: saved } = parseDocument(await source.update({ ...doc, changes: { collaboration_roles: true } }));
  expect(saved.values.collaboration_roles).toBe(true);
  expect(saved.notices?.collaboration_roles?.kind).toBe("info");
  expect(patchAssistant).toHaveBeenCalledWith({ collaboration_roles: true, settings_revision: "saved" });
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({ method: "PUT",
    headers: { [MANAGER_HEADER]: manager }, json: { collaboration_roles: true, expected_collaboration_roles: false },
  }));

  selection.manager = "personal";
  request.mockResolvedValueOnce({ manager, collaboration_roles: false });
  expect(parseDocument(await source.update({ ...saved, reset: ["collaboration_roles"] })).doc.values.collaboration_roles).toBe(false);
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({ method: "PUT",
    headers: { [MANAGER_HEADER]: manager }, json: { collaboration_roles: false, expected_collaboration_roles: true },
  }));
  expect(patchAssistant).toHaveBeenCalledTimes(1);
});

it("leaves older managers read-only, rejects unmatched responses and surfaces conflicts", async () => {
  const source = collaborationRolesLabsSource("work");
  const request = vi.mocked(api);
  request.mockResolvedValueOnce({ manager: "work" });
  const { doc } = parseDocument(await source.read());
  expect(doc.groups[0].fields[0]).toMatchObject({ read_only: true });
  expect(doc.values.collaboration_roles).toBe(false);
  await expect(source.update({ ...doc, changes: { collaboration_roles: true } })).rejects.toMatchObject({ code: "configuration_invalid" });
  expect(request).toHaveBeenCalledTimes(1);

  const update = { ...doc, revision: "false", changes: { collaboration_roles: true } };
  request.mockResolvedValueOnce({ manager: "personal", collaboration_roles: true });
  await expect(source.update(update)).rejects.toMatchObject({ code: "configuration_unavailable" });
  expect(patchAssistant).not.toHaveBeenCalled();

  request.mockRejectedValueOnce(new ApiError(409, "Setting changed", { code: "configuration_conflict", error: "Setting changed" }));
  await expect(source.update(update)).rejects.toMatchObject({ code: "configuration_conflict" });
});

it("refreshes a Labs form only on settings events for its assistant", () => {
  const changed = vi.fn();
  const stop = vi.fn();
  vi.mocked(onHubEvent).mockReturnValueOnce(stop);
  expect(collaborationRolesLabsSource("work").subscribe?.(changed)).toBe(stop);
  const [name, listener] = vi.mocked(onHubEvent).mock.calls[0];
  expect(name).toBe("assistant_settings");
  listener({ type: "assistant_settings", manager: "personal" });
  expect(changed).not.toHaveBeenCalled();
  listener({ type: "assistant_settings", manager: "work" });
  expect(changed).toHaveBeenCalledTimes(1);
});
