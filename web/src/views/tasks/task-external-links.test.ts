import { describe, expect, it } from "vitest";
import type { ExternalBinding } from "../../features/external-sources/api";
import type { TaskLinkRecord } from "../../features/tasks";
import { extractInboxItemId, partitionExternalSources } from "./task-external-links";

const link = (patch: Partial<TaskLinkRecord>): TaskLinkRecord => ({
  id: "lk_1",
  kind: "url",
  external_ref: "example.com/a",
  role: "reference",
  created_at: "2026-12-05T00:00:00Z",
  updated_at: "2026-12-05T00:00:00Z",
  ...patch,
});

describe("task-external-links inbox_item & external bindings (#22810 P4-20d)", () => {
  it("classifies inbox_item links and extracts inboxItemId from external_ref or meta", () => {
    const plainInbox = link({
      id: "lk_inbox_1",
      kind: "inbox_item",
      external_ref: "inbox:mail:acc1:42",
      role: "context",
      label: "Budget approval thread",
    });
    const feishuInbox = link({
      id: "lk_inbox_2",
      kind: "feishu",
      external_ref: "inbox:lark:oc_99:12",
      role: "context",
      label: "Release sync message",
      url: "https://example.feishu.cn/im/oc_99",
      meta: { inbox_item_id: "lark:oc_99:12", source: "lark" },
    });

    expect(extractInboxItemId(plainInbox)).toBe("mail:acc1:42");
    expect(extractInboxItemId(feishuInbox)).toBe("lark:oc_99:12");

    const partitioned = partitionExternalSources([plainInbox, feishuInbox]);
    expect(partitioned.repoGroups).toHaveLength(0);
    expect(partitioned.otherItems.map((it) => [it.sourceKind, it.inboxItemId, it.title])).toEqual([
      ["inbox_item", "mail:acc1:42", "Budget approval thread"],
      ["inbox_item", "lark:oc_99:12", "Release sync message"],
    ]);
  });

  it("attaches matching PR/Issue external bindings in place and projects unbound chat/mail bindings without duplicating external_binding links", () => {
    const prLink = link({
      id: "lk_pr",
      kind: "github_pr",
      external_ref: "nwverse/persona#22810",
      role: "delivery",
      delivery_state: "open",
      label: "Inbox task linking",
      url: "https://github.com/nwverse/persona/pull/22810",
    });
    const managedBindingLink = link({
      id: "lk_bind_pr",
      kind: "external_binding",
      external_ref: "binding:bind_pr",
      role: "context",
      label: "github",
      meta: {
        binding_id: "bind_pr",
        external_ref: {
          provider: "github",
          container: { kind: "repository", id: "nwverse/persona" },
          item: { kind: "pull_request", id: "22810" },
        },
      },
    });
    const prBinding: ExternalBinding = {
      id: "bind_pr",
      target_kind: "todo",
      target_id: "todo_1",
      external_ref: {
        provider: "github",
        container: { kind: "repository", id: "nwverse/persona" },
        item: { kind: "pull_request", id: "22810" },
      },
      policy: { mode: "realtime", action_role: "owner" },
    };
    const larkBinding: ExternalBinding = {
      id: "bind_lark",
      target_kind: "todo",
      target_id: "todo_1",
      external_ref: {
        provider: "lark",
        container: { kind: "chat", id: "oc_release" },
      },
      policy: { mode: "off", action_role: "owner" },
    };
    const mailBinding: ExternalBinding = {
      id: "bind_mail",
      target_kind: "todo",
      target_id: "todo_1",
      external_ref: {
        provider: "mail",
        channel: "work@example.com",
        item: { kind: "thread", id: "thr_9" },
      },
      policy: { mode: "realtime", action_role: "owner" },
    };

    const partitioned = partitionExternalSources([prLink, managedBindingLink], [], [prBinding, larkBinding, mailBinding]);
    expect(partitioned.repoGroups).toHaveLength(1);
    expect(partitioned.repoGroups[0]!.items).toHaveLength(1);
    expect(partitioned.repoGroups[0]!.items[0]!.binding?.id).toBe("bind_pr");
    expect(partitioned.repoGroups[0]!.items[0]!.bindingOnly).toBeUndefined();

    expect(partitioned.otherItems.map((it) => [it.sourceKind, it.binding?.id, it.binding?.policy.mode, it.bindingOnly])).toEqual([
      ["lark_chat", "bind_lark", "off", true],
      ["mail", "bind_mail", "realtime", true],
    ]);
  });
});
