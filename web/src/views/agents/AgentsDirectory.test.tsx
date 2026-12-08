// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { currentLanguage, initI18n, type Lang } from "../../i18n";
import { getState } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { AgentsDirectory } from "./AgentsDirectory";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let prevLang: Lang;

const session = (over: Partial<Session>): Session => ({
  machine_id: "comp-a",
  session_id: "s1",
  title: "Inspect project layout",
  cwd: "/home/example/project",
  agent: "claude",
  status: "idle",
  state: "idle",
  updated_at: new Date().toISOString(),
  last_text: "Checked directory structure.",
  ...over,
});

beforeEach(async () => {
  prevLang = currentLanguage();
  await initI18n("en");
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}"))));
  Object.assign(getState(), {
    loaded: true,
    features: [],
    machines: [
      { id: "comp-a", name: "Workstation A", online: true },
      { id: "comp-b", name: "Laptop B", online: true },
    ],
    sessions: {},
    interactions: [],
    launches: {},
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), { loaded: false, machines: [], sessions: {}, interactions: [] });
  vi.unstubAllGlobals();
  await initI18n(prevLang);
});

describe("AgentsDirectory", () => {
  it("pluralizes a single session as '1 session' and renders title, computer, state, last line, and pending approvals", () => {
    const s1 = session({
      session_id: "s1",
      title: "Inspect project layout",
      state: "needs_you",
      pending_interactions: 1,
      last_text: "Waiting to run find command.",
    });
    const ix: Interaction = {
      id: "ix-1",
      machine_id: "comp-a",
      session_id: "s1",
      kind: "permission",
      tool_name: "Bash",
      summary: "find ~/example-project -maxdepth 3",
    };
    Object.assign(getState(), { sessions: { "comp-a": [s1] }, interactions: [ix] });

    act(() => {
      root.render(
        <AgentsDirectory
          route={{ name: "agent-list" }}
          onNewAgent={() => {}}
          hiddenControl={<button type="button" data-testid="hidden-btn">Include hidden sessions</button>}
        />,
      );
    });

    expect(host.querySelector("[data-session-total]")?.textContent).toBe("1 session");
    expect(host.querySelector('[data-testid="hidden-btn"]')).not.toBeNull();
    const row = host.querySelector('[data-agent-directory-row="comp-a/s1"]')!;
    expect(row.textContent).toContain("Inspect project layout");
    expect(row.textContent).toContain("Workstation A");
    expect(row.textContent).toContain("find ~/example-project -maxdepth 3");
    expect(row.textContent).not.toContain(":  · ");
    expect(row.textContent).toContain("1 pending approval");
  });

  it("lists multiple sessions sorted by urgency and supports state filters", () => {
    const idle = session({ session_id: "idle-1", title: "Finished notes", machine_id: "comp-b", state: "idle" });
    const working = session({ session_id: "work-1", title: "Refactor API client", machine_id: "comp-b", state: "working", status: "working" });
    const needs = session({ session_id: "needs-1", title: "Approve test run", machine_id: "comp-a", state: "needs_you", pending_interactions: 2 });
    Object.assign(getState(), { sessions: { "comp-a": [needs], "comp-b": [idle, working] } });

    act(() => {
      root.render(<AgentsDirectory route={{ name: "agent-list" }} onNewAgent={() => {}} />);
    });

    expect(host.querySelector("[data-session-total]")?.textContent).toBe("3 sessions");
    const ids = [...host.querySelectorAll("[data-agent-directory-row]")].map((el) => el.getAttribute("data-agent-directory-row"));
    expect(ids).toEqual(["comp-a/needs-1", "comp-b/work-1", "comp-b/idle-1"]);
    expect(host.querySelector('[data-pending-approvals="2"]')?.textContent).toContain("2 pending approvals");

    const workingTab = host.querySelector<HTMLButtonElement>('[data-dir-filter="working"]')!;
    act(() => workingTab.click());
    const filteredIds = [...host.querySelectorAll("[data-agent-directory-row]")].map((el) => el.getAttribute("data-agent-directory-row"));
    expect(filteredIds).toEqual(["comp-b/work-1"]);
  });
});
