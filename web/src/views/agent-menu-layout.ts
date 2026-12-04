import { t } from "../i18n";
import type { MenuItem } from "../ui/menu-model";

// DESIGN_SYSTEM §3.4: both Web entry points lay out the actions they actually offer.
// Keep Web-specific session actions in their original order within their section.
export function groupAgentMenu(items: MenuItem[], paneItems: MenuItem[] = []): MenuItem[] {
  const remaining = new Map(items.map((item) => [item.key, item]));
  const take = (...keys: string[]) => keys.flatMap((key) => {
    const item = remaining.get(key);
    remaining.delete(key);
    return item ? [item] : [];
  });

  const top = take("back-to-chat", "stop", "seen", "rename", "pin");
  const last = take(remaining.has("close") ? "close" : "delete");
  const navigation = take("files", "git", "review", "preview", "sides", "space-agents", "attach", "open-spatial", "takeover", "takeover-continue");
  // the computer's live screen after Hand to Persona, in the session's section as the phone's menu has it (#22670)
  const session = take("mute", "todo-detail", "link-todo", "relink-todo", "unlink-todo", "move-to-direction", "persona", "screen");
  const utilities = take("sid", "cwd", "terminal", "resume", "resume-terminal");
  const deletion = take("delete");

  // Node actions own their keys. Place their copy commands alongside the chat's equivalents.
  const pane = paneItems.map((item) => ({ ...item, key: `pane:${item.key}` }));
  const nodeCopies = pane.filter((item) => item.key.startsWith("pane:node-copy-"));
  const nodeActions = pane.filter((item) => !item.key.startsWith("pane:node-copy-"));
  const groups = [navigation, [...session, ...remaining.values()], [...nodeCopies, ...utilities], nodeActions, deletion];

  const children = groups.filter((group) => group.length).flatMap((group, section) =>
    group.map((item, index) => ({ ...item, divider: index === 0 && section > 0 || item.divider })),
  );
  if (children.length) top.push({ key: "more", label: t("sidebar.more"), icon: "more", children, onSelect: () => {} });
  return [...top, ...last.map((item) => ({ ...item, divider: true }))];
}

// A Persona conversation's ⋯ (the owner, 2026-12-02: "as the phone has it, grouped, the same items in the same order"),
// in the sections of iOS AssistantTopBar's menu: the conversation's places (Knowledge, Details, Background activity; the
// web's own panes and pages; Back to Main Chat last), copying (Copy Directory, Copy Info, Copy Session ID; the web's copy
// of the resume command and Export), its context (Compact, Clear, New Main Chat…), then the session (Session Info, the
// web's Rename…, Interrupt); Archive and any other way out last. Every item offered is drawn once: one this list does not
// know closes the places.
export function groupAssistantMenu(items: MenuItem[]): MenuItem[] {
  const remaining = new Map(items.map((item) => [item.key, item]));
  const take = (...keys: string[]) => keys.flatMap((key) => {
    const item = remaining.get(key);
    remaining.delete(key);
    return item ? [item] : [];
  });
  const last = take("archive", "restore", "close", "delete");
  const copying = take("cwd", "copyinfo", "sid", "resume", "export");
  const context = take("side-chat", "compact", "clear", "newmain");
  const session = take("info", "rename", "stop");
  const back = take("main");
  const places = [
    ...take("screen", "kb", "profile", "background-activity", "search", "important-turns", "conversation-tasks", "sides",
      "files", "git", "review", "preview", "todo-detail", "relink-todo", "unlink-todo", "link-todo", "move-to-direction", "share", "attach", "feishu"),
    ...remaining.values(),
    ...back,
  ];
  return [places, copying, context, session, last]
    .filter((group) => group.length)
    .flatMap((group, section) => group.map((item, index) => ({ ...item, divider: (index === 0 && section > 0) || item.divider })));
}
