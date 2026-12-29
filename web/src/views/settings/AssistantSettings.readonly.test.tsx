// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../ui/Markdown", () => ({ Markdown: () => null }));
vi.mock("../../lib/managers", () => ({
  useRoster: () => ({
    default: "assistant",
    managers: [
      { id: "assistant", name: "Personal" },
      { id: "work", name: "Work" },
    ],
  }),
  managerOrder: (r: { managers: unknown[] }) => r.managers,
  managerOf: () => null,
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("./Skills", () => ({ SkillsGroup: () => null }));
vi.mock("../../lib/store", () => ({
  useStore: () => [],
  getState: () => ({ assistant: null }),
  patchAssistant: vi.fn(),
  refreshAssistant: vi.fn(() => Promise.resolve()),
  onHubEvent: () => () => {},
}));
vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: vi.fn(),
}));

import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { toast } from "../../ui/atoms";
import { AssistantSettings } from "./AssistantSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLDivElement;
let root: Root;

async function flush(times = 12) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function setTextareaValue(el: HTMLTextAreaElement, value: string) {
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

function aboutGroup() {
  const group = host.querySelector<HTMLElement>('[data-settings-group="knows"]');
  expect(group).not.toBeNull();
  return group!;
}

function aboutBox() {
  const box = host.querySelector<HTMLTextAreaElement>(`textarea[aria-label="${t("settings-assistantsettings.about_me")}"]`);
  expect(box).not.toBeNull();
  return box!;
}

function aboutButton(labelKey: string) {
  return [...aboutBox().parentElement!.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent === t(labelKey),
  );
}

function installMismatchedFetch() {
  const writes: Array<{ method: string; url: string; manager: string | null }> = [];
  vi.stubGlobal(
    "fetch",
    vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const path = url.split("?")[0];
      const method = (init?.method ?? "GET").toUpperCase();
      const manager = new Headers(init?.headers).get("X-Persona-Manager");
      if (method !== "GET") {
        writes.push({ method, url, manager });
        return json({ manager: "other-manager" });
      }
      if (path.endsWith("/assistant")) {
        return json({
          manager: "other-manager",
          notes: "Other assistant notes",
          default_permission_mode: "default",
        });
      }
      if (path.endsWith("/assistant/tasks")) return json({ tasks: [] });
      if (path.endsWith("/assistant/memory")) {
        return json({
          files: [
            {
              name: "card.md",
              content: "",
              card: {
                title: "Cross-manager card",
                category: "user",
                body: "Keep private",
                revision: "rev-1",
                edit_metadata: true,
              },
            },
          ],
        });
      }
      if (path.endsWith("/assistant/leaders")) {
        return json({
          leaders: [
            {
              id: "dir_1",
              name: "Ops",
              notes: "Existing direction note",
              auto_review_policy: "on_demand",
            },
          ],
        });
      }
      return json({});
    }),
  );
  return writes;
}

beforeEach(async () => {
  localStorage.clear();
  history.replaceState(null, "", "/settings?tab=assistant");
  resetManagerChoice();
  setRosterDefault("assistant");
  setToken("synthetic-readonly-owner");
  vi.mocked(toast).mockClear();
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.render(null));
  await flush();
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  setToken("");
  localStorage.clear();
});

describe("AssistantSettings cross-manager read-only guard", () => {
  it.each([false, true])(
    "locks AboutMe read-only and blocks manual save and unmount PUT when info.manager disagrees (bare=%s)",
    async (bare) => {
      const writes = installMismatchedFetch();
      await act(async () => root.render(<AssistantSettings bare={bare} />));
      await flush();

      const box = aboutBox();
      const saveBtn = aboutButton("common.save")!;
      expect(box.value).toBe("Other assistant notes");
      expect(box.disabled).toBe(true);
      expect(saveBtn.disabled).toBe(true);

      await act(async () => {
        setTextareaValue(box, "Blocked edit");
        saveBtn.click();
      });
      await flush();
      expect(box.value).toBe("Other assistant notes");

      await act(async () => root.render(null));
      await flush();
      expect(writes).toEqual([]);
    },
  );

  it("locks DirectionNotes read-only with disabled textarea, save, and policy controls when info.manager disagrees", async () => {
    const writes = installMismatchedFetch();
    await act(async () => root.render(<AssistantSettings />));
    await flush();

    const dirRow = host.querySelector<HTMLElement>('[data-direction="dir_1"]')!;
    expect(dirRow).not.toBeNull();
    const dirBox = dirRow.querySelector<HTMLTextAreaElement>("textarea")!;
    const dirSave = [...dirRow.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("common.save"),
    )!;
    const dirPolicy = dirRow.querySelector<HTMLSelectElement>("select")!;

    expect(dirBox.value).toBe("Existing direction note");
    expect(dirBox.disabled).toBe(true);
    expect(dirSave.disabled).toBe(true);
    expect(dirPolicy.disabled).toBe(true);

    await act(async () => {
      setTextareaValue(dirBox, "Blocked direction edit");
      dirSave.click();
      dirPolicy.value = "off";
      dirPolicy.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(dirBox.value).toBe("Existing direction note");
    expect(writes).toEqual([]);
  });

  it("opens MemoryDialog read-only without Edit or Delete actions when info.manager disagrees", async () => {
    const writes = installMismatchedFetch();
    await act(async () => root.render(<AssistantSettings bare />));
    await flush();

    const cardBtn = [...aboutGroup().querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes("Cross-manager card"),
    )!;
    expect(cardBtn).toBeDefined();
    await act(async () => cardBtn.click());
    await flush();

    const dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog).not.toBeNull();
    expect(dialog.textContent).toContain("Keep private");
    expect(dialog.textContent).toContain(t("settings-assistantsettings.memory_read_only"));
    const dialogButtons = [...dialog.querySelectorAll<HTMLButtonElement>("button")].map((b) =>
      b.textContent?.trim(),
    );
    expect(dialogButtons).not.toContain(t("settings-assistantsettings.edit"));
    expect(dialogButtons).not.toContain(t("settings-assistantsettings.delete"));
    expect(dialog.querySelector("[data-dialog-footer]")).toBeNull();

    const closeBtn = dialog.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-atoms.close")}"]`)!;
    await act(async () => closeBtn.click());
    await flush();
    expect(writes).toEqual([]);
  });

  it("blocks leave-page auto-save when a read-only remount sees an earlier pending save", async () => {
    let profileManager = "assistant";
    let profileNotes = "Initial notes";
    const puts: Array<{ manager: string | null; body: Record<string, unknown> }> = [];
    let releaseFirstPut!: (response: Response) => void;

    vi.stubGlobal(
      "fetch",
      vi.fn<typeof globalThis.fetch>(async (input, init) => {
        const path = String(input).split("?")[0];
        const method = (init?.method ?? "GET").toUpperCase();
        const manager = new Headers(init?.headers).get("X-Persona-Manager");
        if (path.endsWith("/assistant") && method === "PUT") {
          puts.push({ manager, body: JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown> });
          return new Promise<Response>((resolve) => {
            releaseFirstPut = resolve;
          });
        }
        if (path.endsWith("/assistant")) {
          return json({ manager: profileManager, notes: profileNotes, default_permission_mode: "default" });
        }
        if (path.endsWith("/assistant/tasks")) return json({ tasks: [] });
        if (path.endsWith("/assistant/memory")) return json({ files: [] });
        if (path.endsWith("/assistant/leaders")) return json({ leaders: [] });
        return json({});
      }),
    );

    await act(async () => root.render(<AssistantSettings />));
    await flush();
    await act(async () => {
      setTextareaValue(aboutBox(), "Pending draft");
    });
    await flush();
    await act(async () => aboutButton("common.save")!.click());
    await flush();
    expect(puts).toHaveLength(1);

    // Leave while the first save is still in flight.
    await act(async () => root.render(null));
    await flush();

    // Remount into a cross-manager read-only profile response.
    profileManager = "other-manager";
    profileNotes = "Other assistant notes";
    await act(async () => root.render(<AssistantSettings />));
    await flush();
    expect(aboutBox().value).toBe("Other assistant notes");
    expect(aboutBox().disabled).toBe(true);
    expect(aboutButton("common.save")!.disabled).toBe(true);

    // Unmounting must NOT flush "Other assistant notes" as a leave-page PUT.
    await act(async () => root.render(null));
    await flush();
    expect(puts).toHaveLength(1);

    await act(async () => {
      releaseFirstPut(json({ manager: "other-manager", notes: "Pending draft" }));
      await Promise.resolve();
    });
    await flush();
    expect(puts).toHaveLength(1);
  });

  it("reports about_save_failed on a cross-manager PUT reply, keeps the draft, and allows retry", async () => {
    let putManager = "other-manager";
    const puts: Array<Record<string, unknown>> = [];

    vi.stubGlobal(
      "fetch",
      vi.fn<typeof globalThis.fetch>(async (input, init) => {
        const path = String(input).split("?")[0];
        const method = (init?.method ?? "GET").toUpperCase();
        if (path.endsWith("/assistant") && method === "PUT") {
          const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
          puts.push(body);
          return json({ manager: putManager, notes: body.notes });
        }
        if (path.endsWith("/assistant")) {
          return json({ manager: "assistant", notes: "Initial notes", default_permission_mode: "default" });
        }
        if (path.endsWith("/assistant/tasks")) return json({ tasks: [] });
        if (path.endsWith("/assistant/memory")) return json({ files: [] });
        if (path.endsWith("/assistant/leaders")) return json({ leaders: [] });
        return json({});
      }),
    );

    await act(async () => root.render(<AssistantSettings />));
    await flush();
    await act(async () => setTextareaValue(aboutBox(), "Draft to preserve"));
    await flush();
    await act(async () => aboutButton("common.save")!.click());
    await flush();

    expect(puts).toEqual([{ notes: "Draft to preserve" }]);
    expect(toast).toHaveBeenCalledWith(
      t("settings-assistantsettings.about_save_failed", {
        error: t("settings-assistantsettings.memory_read_only"),
      }),
      "error",
    );
    expect(aboutBox().value).toBe("Draft to preserve");
    expect(aboutButton("settings-assistantsettings.revert")).toBeDefined();
    expect(aboutButton("common.save")!.disabled).toBe(false);

    // Retry succeeds once the hub confirms the matching manager.
    vi.mocked(toast).mockClear();
    putManager = "assistant";
    await act(async () => aboutButton("common.save")!.click());
    await flush();
    expect(puts).toEqual([{ notes: "Draft to preserve" }, { notes: "Draft to preserve" }]);
    expect(aboutBox().value).toBe("Draft to preserve");
    expect(aboutButton("settings-assistantsettings.revert")).toBeUndefined();
    expect(aboutButton("common.save")!.disabled).toBe(true);
    expect(toast).toHaveBeenCalledWith(t("settings-assistantsettings.saved_new_chats"), "ok");
  });

  it.each(["matching-manager", "legacy-no-manager"] as const)(
    "keeps AboutMe, DirectionNotes, and MemoryDialog writable for %s",
    async (mode) => {
      const writes: Array<{ method: string; url: string; body: Record<string, unknown> }> = [];
      let serverNotes = "Original notes";

      vi.stubGlobal(
        "fetch",
        vi.fn<typeof globalThis.fetch>(async (input, init) => {
          const url = String(input);
          const path = url.split("?")[0];
          const method = (init?.method ?? "GET").toUpperCase();
          const body = typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : {};
          if (method !== "GET") writes.push({ method, url, body });
          if (path.endsWith("/assistant") && method === "PUT") {
            serverNotes = String(body.notes ?? "");
            return json(mode === "legacy-no-manager" ? { notes: serverNotes } : { manager: "assistant", notes: serverNotes });
          }
          if (path.endsWith("/assistant")) {
            return json(
              mode === "legacy-no-manager"
                ? { notes: serverNotes, default_permission_mode: "default" }
                : { manager: "assistant", notes: serverNotes, default_permission_mode: "default" },
            );
          }
          if (path.endsWith("/assistant/tasks")) return json({ tasks: [] });
          if (path.endsWith("/assistant/memory")) {
            return json({
              files: [
                {
                  name: "card.md",
                  content: "",
                  card: {
                    title: "Editable card",
                    category: "user",
                    body: "Editable body",
                    revision: "rev-1",
                    edit_metadata: true,
                  },
                },
              ],
            });
          }
          if (path.endsWith("/assistant/memory/card.md") && method === "PATCH") {
            return json({
              name: "card.md",
              content: "",
              card: {
                title: "Editable card",
                category: "user",
                body: String(body.body ?? "Editable body"),
                revision: "rev-2",
                edit_metadata: true,
              },
            });
          }
          if (path.endsWith("/assistant/leaders")) {
            return json({
              leaders: [{ id: "dir_1", name: "Ops", notes: "Dir note", auto_review_policy: "on_demand" }],
            });
          }
          if (path.endsWith("/assistant/directions/dir_1/notes") && method === "PUT") {
            return json({ notes: String(body.notes ?? "") });
          }
          if (path.endsWith("/assistant/directions/dir_1/auto-review-policy") && method === "PUT") {
            return json({ auto_review_policy: String(body.auto_review_policy ?? "") });
          }
          return json({});
        }),
      );

      setToken(`synthetic-${mode}`);
      await act(async () => root.render(<AssistantSettings />));
      await flush();

      // 1. AboutMe is writable and saves.
      const box = aboutBox();
      expect(box.disabled).toBe(false);
      await act(async () => setTextareaValue(box, `Saved ${mode}`));
      await flush();
      expect(aboutButton("common.save")!.disabled).toBe(false);
      await act(async () => aboutButton("common.save")!.click());
      await flush();
      expect(writes.some((w) => w.method === "PUT" && w.url.endsWith("/assistant"))).toBe(true);
      expect(aboutButton("common.save")!.disabled).toBe(true);

      // 2. DirectionNotes is writable and saves notes & policy.
      const dirRow = host.querySelector<HTMLElement>('[data-direction="dir_1"]')!;
      const dirBox = dirRow.querySelector<HTMLTextAreaElement>("textarea")!;
      const dirPolicy = dirRow.querySelector<HTMLSelectElement>("select")!;
      expect(dirBox.disabled).toBe(false);
      expect(dirPolicy.disabled).toBe(false);
      await act(async () => setTextareaValue(dirBox, `Updated ${mode}`));
      const dirSave = [...dirRow.querySelectorAll<HTMLButtonElement>("button")].find(
        (b) => b.textContent === t("common.save"),
      )!;
      await act(async () => dirSave.click());
      await act(async () => {
        dirPolicy.value = "off";
        dirPolicy.dispatchEvent(new Event("change", { bubbles: true }));
      });
      await flush();
      expect(writes.some((w) => w.url.endsWith("/assistant/directions/dir_1/notes"))).toBe(true);
      expect(writes.some((w) => w.url.endsWith("/assistant/directions/dir_1/auto-review-policy"))).toBe(true);

      // 3. MemoryDialog exposes Edit & Delete and allows saving a PATCH.
      const cardBtn = [...aboutGroup().querySelectorAll<HTMLButtonElement>("button")].find((b) =>
        b.textContent?.includes("Editable card"),
      )!;
      await act(async () => cardBtn.click());
      await flush();
      const dialog = document.querySelector('[role="dialog"]')!;
      const dialogBtn = (label: string) =>
        [...dialog.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);
      expect(dialogBtn(t("settings-assistantsettings.edit"))).toBeDefined();
      expect(dialogBtn(t("settings-assistantsettings.delete"))).toBeDefined();
      expect(dialog.textContent).not.toContain(t("settings-assistantsettings.memory_read_only"));
      await act(async () => dialogBtn(t("settings-assistantsettings.edit"))!.click());
      await flush();
      const memBox = dialog.querySelector<HTMLTextAreaElement>("textarea")!;
      await act(async () => setTextareaValue(memBox, `Updated body ${mode}`));
      await flush();
      await act(async () => dialogBtn(t("common.save"))!.click());
      await flush();
      expect(writes.some((w) => w.method === "PATCH" && w.url.endsWith("/assistant/memory/card.md"))).toBe(true);
      const closeBtn = dialog.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-atoms.close")}"]`)!;
      await act(async () => closeBtn.click());
      await flush();
    },
  );

  it("switches from a mismatched read-only assistant to a matching writable assistant without cross-assistant writes", async () => {
    const writes: Array<{ manager: string | null; method: string; url: string; body: Record<string, unknown> }> = [];
    const notesByManager: Record<string, string> = {
      assistant: "Wrong manager leaked notes",
      work: "Work notes",
    };

    vi.stubGlobal(
      "fetch",
      vi.fn<typeof globalThis.fetch>(async (input, init) => {
        const url = String(input);
        const path = url.split("?")[0];
        const method = (init?.method ?? "GET").toUpperCase();
        const manager = new Headers(init?.headers).get("X-Persona-Manager");
        const body = typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : {};
        if (method !== "GET") {
          writes.push({ manager, method, url, body });
          if (path.endsWith("/assistant") && typeof body.notes === "string" && manager) {
            notesByManager[manager] = body.notes;
            return json({ manager, notes: body.notes });
          }
          return json({ manager });
        }
        if (path.endsWith("/assistant")) {
          // For "assistant", hub returns mismatched "other-manager"; for "work", hub returns matching "work".
          const returnedManager = manager === "assistant" ? "other-manager" : manager;
          return json({
            manager: returnedManager,
            notes: notesByManager[manager ?? "assistant"],
            default_permission_mode: "default",
          });
        }
        if (path.endsWith("/assistant/tasks")) return json({ tasks: [] });
        if (path.endsWith("/assistant/memory")) return json({ files: [] });
        if (path.endsWith("/assistant/leaders")) return json({ leaders: [] });
        return json({});
      }),
    );

    await act(async () => root.render(<AssistantSettings />));
    await flush();

    // Start on mismatched "assistant" -> read-only.
    expect(aboutBox().value).toBe("Wrong manager leaked notes");
    expect(aboutBox().disabled).toBe(true);
    await act(async () => setTextareaValue(aboutBox(), "Should not stick"));
    await flush();

    // Switch to matching "work" -> zero writes to "assistant", "work" becomes writable.
    await act(async () => chooseManager("work"));
    await flush();
    expect(writes).toEqual([]);
    expect(aboutBox().value).toBe("Work notes");
    expect(aboutBox().disabled).toBe(false);

    // Edit "work" and save -> only writes to "work".
    await act(async () => setTextareaValue(aboutBox(), "Updated work notes"));
    await flush();
    await act(async () => aboutButton("common.save")!.click());
    await flush();
    expect(writes).toEqual([
      {
        manager: "work",
        method: "PUT",
        url: "/api/v1/assistant",
        body: { notes: "Updated work notes" },
      },
    ]);

    // Switch back to mismatched "assistant" -> read-only again, zero extra writes on unmount.
    await act(async () => chooseManager("assistant"));
    await flush();
    expect(aboutBox().value).toBe("Wrong manager leaked notes");
    expect(aboutBox().disabled).toBe(true);
    await act(async () => root.render(null));
    await flush();
    expect(writes).toHaveLength(1);
  });
});
