import { afterEach, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { api } from "./api";
import { parseDocument } from "./configuration/contract";
import { collaborationWorkspaceLabsSource } from "./labs-collaboration-workspace";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
afterEach(() => vi.resetAllMocks());

it("reads both independent switches from one unified document", async () => {
  const manager = "assistant";
  const source = collaborationWorkspaceLabsSource(manager);
  expect(source.key).toBe(`labs:assistant-collaboration-workspace:${manager}`);
  vi.mocked(api).mockResolvedValueOnce({ manager, collaboration_roles: false, workspace_checkpoint_rewind: true });
  const { doc } = parseDocument(await source.read());
  expect(doc.id).toBe("assistant-collaboration-workspace");
  expect(doc.groups).toHaveLength(1);
  expect(doc.groups[0].fields.map((f) => f.id)).toEqual(["collaboration_roles", "workspace_checkpoint_rewind"]);
  expect(doc.values).toEqual({ collaboration_roles: false, workspace_checkpoint_rewind: true });
});

it("writes one switch with the existing CAS keys and keeps the other at its current value", async () => {
  const manager = "assistant";
  const source = collaborationWorkspaceLabsSource(manager);
  vi.mocked(api).mockResolvedValueOnce({ manager, collaboration_roles: false, workspace_checkpoint_rewind: true });
  const { doc } = parseDocument(await source.read());
  vi.mocked(api).mockResolvedValueOnce({ manager, collaboration_roles: true, workspace_checkpoint_rewind: true });
  const { doc: saved } = parseDocument(await source.update({ ...doc, changes: { collaboration_roles: true } }));
  expect(saved.values.collaboration_roles).toBe(true);
  expect(saved.notices?.collaboration_roles?.kind).toBe("info");
  expect(api).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    json: {
      collaboration_roles: true, expected_collaboration_roles: false,
      workspace_checkpoint_rewind: true, expected_workspace_checkpoint_rewind: true,
    },
  }));
});

it("keeps only the unsupported switch read-only on an older manager", async () => {
  vi.mocked(api).mockResolvedValueOnce({ manager: "assistant", collaboration_roles: false });
  const { doc } = parseDocument(await collaborationWorkspaceLabsSource("assistant").read());
  expect(doc.groups[0].fields[0].read_only).toBeUndefined();
  expect(doc.groups[0].fields[1].read_only).toBe(true);
  expect(doc.groups[0].fields[1].disabled_reason).toBe(t("settings-labs.checkpoint_rewind_unsupported"));
});
