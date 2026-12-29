// @vitest-environment jsdom
// Default and pilot Activity project detail views: a failed ProjectLessons read renders an explicit
// error state with in-place retry (re-reading only /lessons without reloading the project detail),
// genuine empty lessons stay quiet, and switching projects drops stale failures cleanly.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { EntryDetail } from "./KBDetail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const LESSON = {
  id: "lesson-1",
  kind: "missing_context",
  text: "Check the workspace manifest before editing.",
  seen: 2,
  last_seen_at: new Date(Date.UTC(2026, 11, 27, 8, 0, 0)).toISOString(),
  stale: false,
  edited: false,
  sources: [{ todo_id: "todo_1", title: "Audit workspace manifest" }],
};

const detailOf = (id: string, name: string) => ({
  detail: { kind: "projects", id, path: "", meta: { name }, summary: `# ${name}` },
});

const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

const flush = async (rounds = 12) => {
  for (let i = 0; i < rounds; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetManagerChoice();
  setToken("synthetic-owner-a");
  setRosterDefault("assistant");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetManagerChoice();
  vi.unstubAllGlobals();
  history.replaceState(null, "", "/");
});

const renderProject = (id: string) =>
  act(() => root.render(
    <EntryDetail
      kind="projects"
      id={id}
      reloadKey={0}
      onToggleSidebar={() => {}}
      onBack={() => {}}
      onOpen={() => {}}
      onSaved={() => {}}
    />,
  ));

describe("KBDetail ProjectLessons read failure and in-place retry", () => {
  it("shows lessons error and retries only /lessons in default project detail view", async () => {
    let detailReads = 0;
    let lessonsReads = 0;
    vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit = {}) => {
      const u = String(url);
      if (u.endsWith("/kb/projects/alpha") && !init.method) {
        detailReads += 1;
        return Promise.resolve(json(detailOf("alpha", "Alpha")));
      }
      if (u.endsWith("/kb/projects/alpha/lessons") && !init.method) {
        lessonsReads += 1;
        if (lessonsReads === 1) {
          return Promise.resolve(json({ user_message: "Lessons store temporarily unavailable." }, 500));
        }
        return Promise.resolve(json({ enabled: true, lessons: [LESSON] }));
      }
      if (u.endsWith("/kb/projects/alpha/memory") && !init.method) {
        return Promise.resolve(json({ error: "not found" }, 404));
      }
      return Promise.resolve(json({}));
    }));

    await renderProject("alpha");
    await flush();

    expect(detailReads).toBe(1);
    expect(lessonsReads).toBe(1);
    const errorSection = host.querySelector("[data-project-lessons-error]");
    expect(errorSection).not.toBeNull();
    expect(errorSection!.textContent).toContain("Lessons store temporarily unavailable.");

    const retryBtn = errorSection!.querySelector<HTMLButtonElement>("[data-project-lessons-retry]")!;
    expect(retryBtn).not.toBeNull();
    expect(retryBtn.textContent?.trim()).toBe(t("knowledge-kbdetail.retry"));

    await act(async () => { retryBtn.click(); });
    await flush();

    // Retry re-reads only lessons, never re-fetches project detail.
    expect(lessonsReads).toBe(2);
    expect(detailReads).toBe(1);
    expect(host.querySelector("[data-project-lessons-error]")).toBeNull();
    expect(host.textContent).toContain(LESSON.text);
  });

  it("exposes lessons error and in-place retry in pilot Activity view and keeps empty lessons quiet", async () => {
    localStorage.setItem("persona.labs.project_workspace", "1");
    let detailReads = 0;
    let lessonsReads = 0;
    vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit = {}) => {
      const u = String(url);
      if (u.endsWith("/kb/projects/alpha") && !init.method) {
        detailReads += 1;
        return Promise.resolve(json(detailOf("alpha", "Alpha")));
      }
      if (u.endsWith("/kb/projects/alpha/lessons") && !init.method) {
        lessonsReads += 1;
        if (lessonsReads === 1) {
          return Promise.resolve(json({ user_message: "Activity lessons unavailable." }, 500));
        }
        return Promise.resolve(json({ enabled: true, lessons: [LESSON] }));
      }
      if (u.endsWith("/kb/projects/beta") && !init.method) {
        return Promise.resolve(json(detailOf("beta", "Beta")));
      }
      if (u.endsWith("/kb/projects/beta/lessons") && !init.method) {
        return Promise.resolve(json({ enabled: true, lessons: [] }));
      }
      if (u.endsWith("/memory") && !init.method) {
        return Promise.resolve(json({ error: "not found" }, 404));
      }
      return Promise.resolve(json({}));
    }));

    await renderProject("alpha");
    await flush();

    // Switch to Activity tab.
    const activityTab = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')]
      .find((b) => b.textContent?.trim() === t("knowledge-kbdetail.activity"));
    expect(activityTab).toBeDefined();
    await act(async () => { activityTab!.click(); });
    await flush();

    // Disclosure is visible and open on error so the user immediately sees the error & Retry.
    const errorSection = host.querySelector("[data-project-lessons-error]");
    expect(errorSection).not.toBeNull();
    expect(errorSection!.textContent).toContain("Activity lessons unavailable.");

    const retryBtn = errorSection!.querySelector<HTMLButtonElement>("[data-project-lessons-retry]")!;
    expect(retryBtn).not.toBeNull();
    await act(async () => { retryBtn.click(); });
    await flush();

    expect(lessonsReads).toBe(2);
    expect(detailReads).toBe(1);
    expect(host.querySelector("[data-project-lessons-error]")).toBeNull();
    expect(host.textContent).toContain(LESSON.text);

    // Switching to a project with genuine empty lessons hides the lessons disclosure quietly.
    await renderProject("beta");
    await flush();
    const betaActivityTab = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')]
      .find((b) => b.textContent?.trim() === t("knowledge-kbdetail.activity"));
    await act(async () => { betaActivityTab!.click(); });
    await flush();

    expect(host.querySelector("[data-project-lessons-error]")).toBeNull();
    expect(host.textContent).not.toContain(t("knowledge-kbdetail.lessons"));
    expect(host.textContent).not.toContain(LESSON.text);
  });

  it("drops stale project A lessons failure when switching quickly to project B", async () => {
    let rejectAlphaLessons!: (err: unknown) => void;
    vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit = {}) => {
      const u = String(url);
      if (u.endsWith("/kb/projects/alpha") && !init.method) {
        return Promise.resolve(json(detailOf("alpha", "Alpha")));
      }
      if (u.endsWith("/kb/projects/alpha/lessons") && !init.method) {
        return new Promise<Response>((_resolve, reject) => { rejectAlphaLessons = reject; });
      }
      if (u.endsWith("/kb/projects/beta") && !init.method) {
        return Promise.resolve(json(detailOf("beta", "Beta")));
      }
      if (u.endsWith("/kb/projects/beta/lessons") && !init.method) {
        return Promise.resolve(json({ enabled: true, lessons: [] }));
      }
      if (u.endsWith("/memory") && !init.method) {
        return Promise.resolve(json({ error: "not found" }, 404));
      }
      return Promise.resolve(json({}));
    }));

    await renderProject("alpha");
    await flush();
    await renderProject("beta");
    await flush();

    await act(async () => { rejectAlphaLessons(new Error("late alpha failure")); });
    await flush();

    expect(host.querySelector("[data-project-lessons-error]")).toBeNull();
    expect(host.textContent).toContain("Beta");
    expect(host.textContent).not.toContain("late alpha failure");
  });

  it("handles malformed HTTP 200 payload on retry in pilot Activity view without crashing", async () => {
    localStorage.setItem("persona.labs.project_workspace", "1");
    let lessonsReads = 0;
    vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit = {}) => {
      const u = String(url);
      if (u.endsWith("/kb/projects/alpha") && !init.method) {
        return Promise.resolve(json(detailOf("alpha", "Alpha")));
      }
      if (u.endsWith("/kb/projects/alpha/lessons") && !init.method) {
        lessonsReads += 1;
        if (lessonsReads === 1) return Promise.resolve(json({ user_message: "Initial failure." }, 500));
        if (lessonsReads === 2) return Promise.resolve(json({ enabled: true }));
        return Promise.resolve(json({ enabled: true, lessons: [LESSON] }));
      }
      if (u.endsWith("/memory") && !init.method) {
        return Promise.resolve(new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain" } }));
      }
      return Promise.resolve(json({}));
    }));

    await renderProject("alpha");
    await flush();

    const activityTab = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')]
      .find((b) => b.textContent?.trim() === t("knowledge-kbdetail.activity"));
    await act(async () => { activityTab!.click(); });
    await flush();

    expect(host.querySelector("[data-project-lessons-error]")).not.toBeNull();
    await act(async () => { host.querySelector<HTMLButtonElement>("[data-project-lessons-retry]")!.click(); });
    await flush();

    // Malformed HTTP 200 (missing lessons array) must not crash Activity view or drop retry.
    expect(lessonsReads).toBe(2);
    expect(host.querySelector("[data-project-lessons-error]")).not.toBeNull();
    expect(host.querySelector("[data-project-lessons-retry]")).not.toBeNull();

    // Next retry with valid lessons recovers in place.
    await act(async () => { host.querySelector<HTMLButtonElement>("[data-project-lessons-retry]")!.click(); });
    await flush();
    expect(lessonsReads).toBe(3);
    expect(host.querySelector("[data-project-lessons-error]")).toBeNull();
    expect(host.textContent).toContain(LESSON.text);
  });

  it("distinguishes new-hub project-missing 404 from old-hub missing-route 404 on retry", async () => {
    let lessonsReads = 0;
    vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit = {}) => {
      const u = String(url);
      if (u.endsWith("/kb/projects/alpha") && !init.method) {
        return Promise.resolve(json(detailOf("alpha", "Alpha")));
      }
      if (u.endsWith("/kb/projects/alpha/lessons") && !init.method) {
        lessonsReads += 1;
        if (lessonsReads === 1) return Promise.resolve(json({ user_message: "Temporary error." }, 500));
        return Promise.resolve(json({ code: "not_found", error: "not found", retryable: false }, 404));
      }
      if (u.endsWith("/kb/projects/oldhub") && !init.method) {
        return Promise.resolve(json(detailOf("oldhub", "OldHub")));
      }
      if (u.endsWith("/kb/projects/oldhub/lessons") && !init.method) {
        return Promise.resolve(new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain" } }));
      }
      if (u.endsWith("/memory") && !init.method) {
        return Promise.resolve(new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain" } }));
      }
      return Promise.resolve(json({}));
    }));

    await renderProject("alpha");
    await flush();
    expect(host.querySelector("[data-project-lessons-error]")).not.toBeNull();

    // Retry answers with new-hub kb.ErrNotFound 404: keep visible error + Retry instead of vanishing silently.
    await act(async () => { host.querySelector<HTMLButtonElement>("[data-project-lessons-retry]")!.click(); });
    await flush();
    expect(lessonsReads).toBe(2);
    const errSection = host.querySelector("[data-project-lessons-error]");
    expect(errSection).not.toBeNull();
    expect(errSection!.textContent).toContain("not found");
    expect(errSection!.querySelector("[data-project-lessons-retry]")).not.toBeNull();

    // Old hub missing route plain-text 404 stays hidden quietly.
    await renderProject("oldhub");
    await flush();
    expect(host.querySelector("[data-project-lessons-error]")).toBeNull();
    expect(host.textContent).not.toContain(t("knowledge-projectlessons.title"));
  });
});
