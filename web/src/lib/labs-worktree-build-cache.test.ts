// @vitest-environment jsdom
// Tests for the worktree_build_cache Assistant Labs adapter.
import { afterEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { api, ApiError } from "./api";
import { parseDocument } from "./configuration/contract";
import { worktreeBuildCacheLabsSource } from "./labs-worktree-build-cache";
import { chooseManager, MANAGER_HEADER } from "./manager-choice";

const hubHandlers = new Map<string, Set<(event: Record<string, unknown>) => void>>();

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
vi.mock("./store", async (original) => ({
  ...await original<typeof import("./store")>(),
  patchAssistant: vi.fn(),
  onHubEvent: vi.fn((type: string, fn: (event: Record<string, unknown>) => void) => {
    let set = hubHandlers.get(type);
    if (!set) {
      set = new Set();
      hubHandlers.set(type, set);
    }
    set.add(fn);
    return () => {
      set?.delete(fn);
    };
  }),
}));

import { patchAssistant } from "./store";

function emit(type: string, event: Record<string, unknown>) {
  for (const fn of hubHandlers.get(type) ?? []) fn(event);
}

afterEach(() => {
  vi.mocked(api).mockReset();
  vi.clearAllMocks();
  hubHandlers.clear();
  chooseManager(null);
});

describe("worktreeBuildCacheLabsSource", () => {
  it("reads the switch off by default with scope, activation, and rollback details", async () => {
    const manager = "alpha";
    const source = worktreeBuildCacheLabsSource(manager);
    expect(source.key).toBe(`labs:assistant-worktree-build-cache:${manager}`);
    vi.mocked(api).mockResolvedValueOnce({ manager, worktree_build_cache: false });

    const { doc } = parseDocument(await source.read());
    expect(doc.id).toBe("assistant-worktree-build-cache");
    expect(doc.revision).toBe("false");
    expect(doc.values.worktree_build_cache).toBe(false);
    const field = doc.groups[0].fields[0];
    expect(field).toMatchObject({ id: "worktree_build_cache", kind: "toggle", default: false });
    expect(field.read_only).toBeUndefined();
    expect(field.title).toBe(t("settings-labs.worktree_build_cache_title"));
    expect(field.details?.map((d) => d.title)).toEqual([
      t("settings-labs.scope"),
      t("settings-labs.activation"),
      t("settings-labs.rollback"),
    ]);
    expect(api).toHaveBeenCalledWith("/assistant", expect.objectContaining({ headers: { [MANAGER_HEADER]: manager } }));
  });

  it("turns the switch on and off, and patches the store for the shown assistant", async () => {
    const manager = "alpha";
    chooseManager(manager);
    const request = vi.mocked(api);
    const source = worktreeBuildCacheLabsSource(manager);
    request.mockResolvedValueOnce({ manager, worktree_build_cache: false });
    const { doc } = parseDocument(await source.read());

    request.mockResolvedValueOnce({ manager, worktree_build_cache: true });
    const { doc: on } = parseDocument(await source.update({ ...doc, changes: { worktree_build_cache: true } }));
    expect(on.values.worktree_build_cache).toBe(true);
    expect(on.revision).toBe("true");
    expect(on.notices?.worktree_build_cache).toEqual({ kind: "info", message: t("settings-labs.worktree_build_cache_saved") });
    expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
      method: "PUT",
      headers: { [MANAGER_HEADER]: manager },
      json: { worktree_build_cache: true, expected_worktree_build_cache: false },
    }));
    expect(patchAssistant).toHaveBeenLastCalledWith({ worktree_build_cache: true });

    request.mockResolvedValueOnce({ manager, worktree_build_cache: false });
    const { doc: off } = parseDocument(await source.update({ ...on, changes: { worktree_build_cache: false } }));
    expect(off.values.worktree_build_cache).toBe(false);
    expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
      json: { worktree_build_cache: false, expected_worktree_build_cache: true },
    }));
    expect(patchAssistant).toHaveBeenLastCalledWith({ worktree_build_cache: false });
  });

  it("leaves the store alone when saving for an assistant that is not shown", async () => {
    chooseManager("beta");
    const request = vi.mocked(api);
    const source = worktreeBuildCacheLabsSource("alpha");
    request.mockResolvedValueOnce({ manager: "alpha", worktree_build_cache: true });
    await source.update({ schema_version: 1, id: "assistant-worktree-build-cache", revision: "false", changes: { worktree_build_cache: true } });
    expect(patchAssistant).not.toHaveBeenCalled();
  });

  it("resets the switch back to off", async () => {
    const manager = "alpha";
    chooseManager(manager);
    const request = vi.mocked(api);
    const source = worktreeBuildCacheLabsSource(manager);
    request.mockResolvedValueOnce({ manager, worktree_build_cache: false });
    const { doc } = parseDocument(await source.update({
      schema_version: 1,
      id: "assistant-worktree-build-cache",
      revision: "true",
      reset: ["worktree_build_cache"],
    }));
    expect(doc.values.worktree_build_cache).toBe(false);
    expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
      json: { worktree_build_cache: false, expected_worktree_build_cache: true },
    }));
    expect(patchAssistant).toHaveBeenLastCalledWith({ worktree_build_cache: false });
  });

  it("shows an older assistant without the field as off and read-only", async () => {
    const source = worktreeBuildCacheLabsSource("alpha");
    vi.mocked(api).mockResolvedValueOnce({ manager: "alpha", worktree_build_cache: undefined });
    const { doc } = parseDocument(await source.read());
    const field = doc.groups[0].fields[0];
    expect(field.read_only).toBe(true);
    expect(field.disabled_reason).toBe(t("settings-labs.worktree_build_cache_unsupported"));
    expect(doc.values.worktree_build_cache).toBe(false);
  });

  it("re-reads only on assistant_settings events for its own assistant", () => {
    const source = worktreeBuildCacheLabsSource("alpha");
    const changed = vi.fn();
    const stop = source.subscribe?.(changed);
    emit("assistant_settings", { manager: "beta" });
    expect(changed).not.toHaveBeenCalled();
    emit("assistant_settings", { manager: "alpha" });
    expect(changed).toHaveBeenCalledTimes(1);
    stop?.();
    emit("assistant_settings", { manager: "alpha" });
    expect(changed).toHaveBeenCalledTimes(1);
  });

  it("refuses a stale revision before calling the server and surfaces server conflicts", async () => {
    const request = vi.mocked(api);
    const source = worktreeBuildCacheLabsSource("alpha");
    await expect(source.update({ schema_version: 1, id: "other-doc", revision: "false", changes: { worktree_build_cache: true } }))
      .rejects.toMatchObject({ code: "configuration_conflict" });
    expect(request).not.toHaveBeenCalled();

    request.mockRejectedValueOnce(new ApiError(409, "worktree_build_cache setting changed", {
      code: "configuration_conflict",
      error: "worktree_build_cache setting changed",
    }));
    await expect(source.update({ schema_version: 1, id: "assistant-worktree-build-cache", revision: "false", changes: { worktree_build_cache: true } }))
      .rejects.toMatchObject({ code: "configuration_conflict" });
    expect(patchAssistant).not.toHaveBeenCalled();
  });

  it("reports a save the server did not confirm, or a reply from another assistant, as unavailable", async () => {
    const request = vi.mocked(api);
    const source = worktreeBuildCacheLabsSource("alpha");
    request.mockResolvedValueOnce({ manager: "alpha", worktree_build_cache: false });
    await expect(source.update({ schema_version: 1, id: "assistant-worktree-build-cache", revision: "false", changes: { worktree_build_cache: true } }))
      .rejects.toMatchObject({ code: "configuration_unavailable" });

    request.mockResolvedValueOnce({ manager: "other", worktree_build_cache: true });
    await expect(source.update({ schema_version: 1, id: "assistant-worktree-build-cache", revision: "false", changes: { worktree_build_cache: true } }))
      .rejects.toMatchObject({ code: "configuration_unavailable" });
  });
});
