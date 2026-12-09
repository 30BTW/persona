import { describe, expect, it } from "vitest";
import en from "./locales/en/settings-labs.json";
import ja from "./locales/ja/settings-labs.json";
import zhHans from "./locales/zh-Hans/settings-labs.json";
import enTodos from "./locales/en/todos.json";
import jaTodos from "./locales/ja/todos.json";
import zhTodos from "./locales/zh-Hans/todos.json";
import enLater from "./locales/en/assistant-task-actions.json";
import jaLater from "./locales/ja/assistant-task-actions.json";
import zhLater from "./locales/zh-Hans/assistant-task-actions.json";
import zhInbox from "./locales/zh-Hans/inbox-inboxdetail.json";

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
  });

  it.each([
    [enTodos, enLater, "Waiting", "Inactive", "Someday", "Later"],
    [zhTodos, zhLater, "等待中", "暂无进展", "以后再做", "稍后处理"],
    [jaTodos, jaLater, "待機中", "動きなし", "いつかやる", "あとで対応"],
  ] as const)("keeps external waits, quiet work and the two owner actions distinct", (todos, later, waiting, stale, someday, action) => {
    expect(todos.section_parked).toBe(waiting);
    expect(todos.section_shelved).toBe(stale);
    expect(todos.section_someday).toBe(someday);
    expect(todos.detail_set_someday).toContain(someday);
    expect(later.later).toBe(action);
    expect(later.later_until).toContain("{time}");
  });

  it("uses the same external-wait term in Simplified Chinese in the Inbox and To-dos", () => {
    expect(zhInbox.forward_reason_parked).toBe("任务等待中");
    expect([zhTodos.section_parked, zhTodos.section_shelved, zhTodos.detail_set_someday, zhInbox.forward_reason_parked].join(" ")).not.toContain("搁置");
  });
});
