// @vitest-environment jsdom
// Pilot project view (#42497): retiring the last project-memory record must not unmount the section and its confirm
// dialog while the DELETE is in flight or after a failure rollback. The hub is faked over fetch; the opt-in pilot is on.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { EntryDetail } from "./KBDetail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const RECORD = {
  id: "dec-1",
  type: "decision",
  text: "Persist the weekly review decision.",
  recorded_at: new Date(Date.UTC(2026, 11, 27, 8, 0, 0)).toISOString(),
};
const detail = {
  detail: { kind: "projects", id: "site", path: "", meta: { name: "Website" }, summary: "# Website" },
};

let host: HTMLDivElement;
let root: Root;
let failDelete: ((error: unknown) => void) | null;

const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

const flush = async (rounds = 12) => {
  for (let i = 0; i < rounds; i++) await act(async () => { await Promise.resolve(); });
};

const buttons = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === label);
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');

function installFetch() {
  vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit = {}) => {
    const u = String(url);
    if (u.includes("/memory/") && init.method === "DELETE") {
      return new Promise<Response>((_resolve, reject) => {
        failDelete = reject;
      });
    }
    if (u.endsWith("/memory") && !init.method) return Promise.resolve(json({ records: [RECORD] }));
    if (u.endsWith("/lessons") && !init.method) return Promise.resolve(json({ enabled: true, lessons: [] }));
    if (u.endsWith("/kb/projects/site") && !init.method) return Promise.resolve(json(detail));
    return Promise.resolve(json({}));
  }));
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  localStorage.setItem("persona.labs.project_workspace", "1");
  resetManagerChoice();
  setToken("synthetic-owner-a");
  setRosterDefault("assistant");
  failDelete = null;
  installFetch();
  history.replaceState(null, "", "/kb/projects/site");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<EntryDetail kind="projects" id="site" reloadKey={0} onToggleSidebar={() => {}} onBack={() => {}} onOpen={() => {}} onSaved={() => {}} />));
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetManagerChoice();
  vi.unstubAllGlobals();
  history.replaceState(null, "", "/");
});

describe("pilot project memory retirement keeps its dialog mounted", () => {
  it("stays mounted and busy while retiring the only record, and shows the error after rollback", async () => {
    await flush();

    // Open the lazy Memory disclosure; its list GET has already loaded the single record.
    const memoryHeader = [...document.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")]
      .find((b) => b.textContent?.includes(t("knowledge-kbdetail.memory")));
    expect(memoryHeader).toBeDefined();
    await act(async () => memoryHeader!.click());
    await flush();
    expect(host.textContent).toContain(RECORD.text);

    // Open the confirm dialog and start a DELETE that stays in flight.
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0].click());
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());

    // Optimistic removal empties the list; the pilot guard must keep the section and dialog mounted and busy.
    expect(dialog()).toBeTruthy();
    const confirm = buttons(t("knowledge-projectmemory.retire")).at(-1)!;
    expect(confirm).toBeDefined();
    expect(confirm.getAttribute("aria-busy")).toBe("true");
    expect(confirm.disabled).toBe(true);
    expect(dialog()).toBeTruthy();

    // The DELETE fails: rollback restores the row and the still-mounted dialog reports the error.
    await act(async () => failDelete!(new Error("network down")));
    await flush();
    expect(dialog()).toBeTruthy();
    const alert = dialog()!.querySelector('[role="alert"]');
    expect(alert).toBeTruthy();
    expect(alert!.textContent).toContain(t("knowledge-projectmemory.retire_failed", { error: "" }).trimEnd());
    expect(host.textContent).toContain(RECORD.text);
  });
});
