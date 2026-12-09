import { afterEach, expect, it, vi } from "vitest";
import { api, ApiError } from "./api";
import { chooseManager, MANAGER_HEADER } from "./manager-choice";
import { parseDocument } from "./configuration/contract";
import { getTodosV2State, resetTodosV2StateForTest, saveTodosV2AttentionPrefs, todosV2LabsSource } from "./labs-todos-v2";
import { getTodosV2State as getTaskAttentionState } from "./settings/task-attention";
import { t } from "../i18n";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
vi.mock("./store", () => ({
  onHubEvent: vi.fn(() => () => {}),
  patchAssistant: vi.fn(),
  refreshTodos: vi.fn(),
}));
import { patchAssistant, refreshTodos } from "./store";

afterEach(() => {
  vi.resetAllMocks();
  resetTodosV2StateForTest();
  chooseManager(null);
});

it("binds the Labs read, save and reset to the manager whose form was opened", async () => {
  const manager = "example";
  const source = todosV2LabsSource(manager);
  expect(source.key).toBe(`labs:assistant-todos-v2:${manager}`);
  const request = vi.mocked(api);
  request.mockResolvedValueOnce({ manager, todos_v2: true });
  const { doc } = parseDocument(await source.read());
  expect(doc.id).toBe("assistant-todos-v2");
  expect(doc.values.todos_v2).toBe(true);
  expect(doc.groups[0].fields[0]).toMatchObject({ default: true });
  expect(doc.groups[0].fields[0].details?.map((d) => d.title)).toEqual([
    t("settings-labs.scope"),
    t("settings-labs.activation"),
    t("settings-labs.rollback"),
  ]);
  expect(request).toHaveBeenCalledWith("/assistant", expect.objectContaining({ headers: { [MANAGER_HEADER]: manager } }));
  request.mockResolvedValueOnce({ manager, todos_v2: false });
  const { doc: saved } = parseDocument(await source.update({ ...doc, changes: { todos_v2: false } }));
  expect(saved.values.todos_v2).toBe(false);
  expect(saved.notices?.todos_v2?.kind).toBe("info");
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    headers: { [MANAGER_HEADER]: manager }, json: { todos_v2: false, expected_todos_v2: true },
  }));
  request.mockResolvedValueOnce({ manager, todos_v2: true });
  expect(parseDocument(await source.update({ ...saved, reset: ["todos_v2"] })).doc.values.todos_v2).toBe(true);
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    json: { todos_v2: true, expected_todos_v2: false },
  }));
});

it("carries the server settings revision through the Labs form and the selected assistant", async () => {
  const manager = "example";
  chooseManager(manager);
  const source = todosV2LabsSource(manager);
  const request = vi.mocked(api);
  request.mockResolvedValueOnce({ manager, todos_v2: true, settings_revision: "unified" });
  const { doc } = parseDocument(await source.read());
  expect(doc.revision).toBe("unified");

  request.mockResolvedValueOnce({ manager, todos_v2: false, settings_revision: "legacy" });
  const { doc: saved } = parseDocument(await source.update({ ...doc, changes: { todos_v2: false } }));
  expect(saved.revision).toBe("legacy");
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    json: { todos_v2: false, expected_todos_v2: true },
  }));
  expect(patchAssistant).toHaveBeenCalledWith(expect.objectContaining({ todos_v2: false, settings_revision: "legacy" }));
  expect(refreshTodos).toHaveBeenCalledWith({ invalidate: true });
  await expect(source.update({ ...doc, reset: ["todos_v2"] })).rejects.toMatchObject({ code: "configuration_conflict" });
  expect(request).toHaveBeenCalledTimes(2);
});

it("leaves older managers read-only, reports unconfirmed saves, and surfaces 409 conflicts", async () => {
  const source = todosV2LabsSource("example");
  vi.mocked(api).mockResolvedValueOnce({ manager: "example" });
  const { doc } = parseDocument(await source.read());
  expect(doc.values.todos_v2).toBe(false);
  expect(doc.groups[0].fields[0].read_only).toBe(true);
  expect(doc.groups[0].fields[0].disabled_reason).toBe(t("settings-labs.todos_v2_unsupported"));

  vi.mocked(api).mockResolvedValueOnce({ manager: "other", todos_v2: true });
  await expect(source.update({ schema_version: 1, id: doc.id, revision: "false", changes: { todos_v2: true } }))
    .rejects.toMatchObject({ code: "configuration_unavailable" });

  vi.mocked(api).mockRejectedValueOnce(new ApiError(409, "todos_v2 setting changed", { code: "configuration_conflict", error: "todos_v2 setting changed" }));
  await expect(source.update({ schema_version: 1, id: doc.id, revision: "false", changes: { todos_v2: true } }))
    .rejects.toMatchObject({ code: "configuration_conflict" });
});

it("shares the attention snapshot with the formal data layer on Labs reads and legacy saves", async () => {
  const manager = "example";
  vi.mocked(api).mockResolvedValueOnce({
    manager, todos_v2: true, todos_v2_quiet_hours: "22:00-07:00", todos_v2_digest_window_minutes: 60,
  });
  await todosV2LabsSource(manager).read();
  expect(getTaskAttentionState(manager)).toBe(getTodosV2State(manager));
  expect(getTodosV2State(manager)?.prefs.todos_v2_quiet_hours).toBe("22:00-07:00");

  vi.mocked(api).mockResolvedValueOnce({ todos_v2_digest_window_minutes: 30 });
  await saveTodosV2AttentionPrefs(manager, { todos_v2_digest_window_minutes: 30 });
  expect(getTaskAttentionState(manager)).toBe(getTodosV2State(manager));
  expect(getTaskAttentionState(manager)?.prefs).toMatchObject({
    todos_v2_quiet_hours: "22:00-07:00", todos_v2_digest_window_minutes: 30,
  });
});
