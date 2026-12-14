import { describe, expect, it } from "vitest";
import { LABS_CATALOG, TERMINAL_LOCAL_OUTPUT_LABS_ID, unseenLabs, visibleLabs } from "./labs-catalog";

const defaults = { webgl: true, localOutput: false };

describe("the Labs catalog", () => {
  it("offers supported experiments and ignores retired flags even when false", () => {
    expect(visibleLabs({})).toEqual(["terminal", TERMINAL_LOCAL_OUTPUT_LABS_ID]);
    const profile = { focused_directions: null, task_detail_tabs: null, rpg_role_icons: null, main_context_menu: null, todos_v2: false, tasks_kernel: false, integrations_v2: false, timeline_highlights: false, collaboration_roles: false, agents_highlights: false, settings_v2: false,
      todo_detail_layout: null, verify_drawer: true, review_report: false, sidebar_keep_place: null, code_projects: false };
    expect(visibleLabs(profile)).toEqual(LABS_CATALOG);
    expect(visibleLabs(profile)).not.toContain("todos_v2");
    expect(visibleLabs(profile)).not.toContain("tasks_kernel");
    expect(visibleLabs(profile)).not.toContain("integrations_v2");
    expect(visibleLabs(profile)).not.toContain("settings_v2");
    expect(unseenLabs(profile, { ...defaults, webgl: false }, [])).toEqual(LABS_CATALOG.filter((id) => id !== "verify_drawer"));
    const retiredOnly = { todos_v2: false, tasks_kernel: false, settings_v2: false, timeline_highlights: true };
    expect(unseenLabs(retiredOnly, defaults, [TERMINAL_LOCAL_OUTPUT_LABS_ID])).toEqual([]);
  });

  it("excludes enabled, seen and pending experiments", () => {
    const settings = { focused_directions: true, task_detail_tabs: true, timeline_highlights: false, agents_highlights: true };
    expect(unseenLabs(settings, defaults, ["todos_v2", "tasks_kernel", "retired_trial"])).toEqual(["timeline_highlights", TERMINAL_LOCAL_OUTPUT_LABS_ID]);
    expect(unseenLabs(settings, { webgl: false, localOutput: true }, ["terminal"], ["todos_v2", "tasks_kernel", "integrations_v2", "timeline_highlights"])).toEqual([]);
  });
});
