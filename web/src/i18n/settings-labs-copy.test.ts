import { describe, expect, it } from "vitest";
import en from "./locales/en/settings-labs.json";
import ja from "./locales/ja/settings-labs.json";
import zhHans from "./locales/zh-Hans/settings-labs.json";
import enTodos from "./locales/en/todos.json";
import jaTodos from "./locales/ja/todos.json";
import zhTodos from "./locales/zh-Hans/todos.json";

const locales = { en, ja, "zh-Hans": zhHans };

describe("Settings › Labs copy", () => {
  it.each(Object.entries(locales))("%s keeps tracking IDs and priority jargon out of user-facing copy", (_language, copy) => {
    const text = Object.values(copy).join("\n");
    expect(text).not.toMatch(/#\d{2,}|\bP0\b|tracked in|跟踪议题|追跡イシュー/);
  });

  it.each(Object.entries(locales))("%s drops the graduated Integrations card copy", (_language, copy) => {
    expect(Object.keys(copy).some(key => key.startsWith("integrations_v2_"))).toBe(false);
  });

  it.each(Object.entries(locales))("%s explains the Settings preview and how to turn it off", (_language, copy) => {
    expect(copy.settings_v2_title).toMatch(/\S/);
    expect(copy.settings_v2_hint).toMatch(/\S/);
    expect(copy.settings_v2_scope).toMatch(/\S/);
    expect(copy.settings_v2_activation).toMatch(/\S/);
    expect(copy.settings_v2_rollback).toMatch(/\S/);
  });

  it("unifies Todos v2 glossary across en, zh-Hans, and ja (#18345)", () => {
    // Needs you: Japanese unifies to 要対応 across todos + labs
    expect(jaTodos.section_waiting).toBe("要対応");
    expect(jaTodos.goal_blocked).toContain("要対応");
    expect(jaTodos.v2_header_needs_you).toContain("要対応");
    expect(jaTodos.filter_hidden_waiting).toContain("要対応");
    expect(ja.todos_v2_pending_review_sla_hint).toContain("要対応");
    expect(ja.todos_v2_pending_review_sla_off).toContain("要対応");
    expect(ja.todos_v2_can_wait_sla_hint).toContain("要対応");
    expect(ja.todos_v2_fold_children_hint).toContain("要対応");

    // Delivered awaiting review avoids Chinese calque in Japanese
    expect(jaTodos.section_awaiting_review).not.toContain("交付済み");

    // Shared blocker unified in zh-Hans
    expect(zhTodos.shared_blockers_region).toBe("公共卡点");
    expect(zhTodos.decision_queue_cause_shared_blocker).toBe("公共卡点");

    // Parent goal unified across zh-Hans, ja, en
    expect(zhTodos.reorganize_part_of_label).toBe("父目标");
    expect(zhTodos.reorganize_part_of_keep).toContain("父目标");
    expect(zhHans.todos_v2_fold_children_label).toContain("父目标");
    expect(jaTodos.reorganize_part_of_label).toBe("親目標");
    expect(jaTodos.reorganize_part_of_keep).toContain("親目標");
    expect(ja.todos_v2_fold_children_label).toContain("親目標");
    expect(enTodos.reorganize_part_of_keep).toContain("Parent goal");

    // Personal to-do / Work task consistent between list filter and detail switcher
    expect(zhTodos.kind_filter_todos).toBe(zhTodos.item_type_personal);
    expect(zhTodos.kind_filter_tasks).toBe(zhTodos.item_type_task);
    expect(jaTodos.kind_filter_todos).toBe(jaTodos.item_type_personal);
    expect(jaTodos.kind_filter_tasks).toBe(jaTodos.item_type_task);
    expect(enTodos.kind_filter_todos).toBe(enTodos.item_type_personal);
  });
});
