import { expect, it } from "vitest";
import type { MenuItem } from "../ui/menu-model";
import { groupAgentMenu, groupAssistantMenu } from "./agent-menu-layout";
import { CONVERSATION_TASKS } from "./chat/conversation-header-placements";

const action = (key: string): MenuItem => ({ key, label: key, onSelect: () => {} });
const keys = (items: MenuItem[]) => items.map((item) => item.key);

it("keeps the iOS order for every subset of primary actions and either destructive action", () => {
  const primary = ["back-to-chat", "stop", "seen", "rename", "pin"];
  const secondary = ["files", "mute", "cwd"];
  for (let mask = 0; mask < 1 << primary.length; mask++) {
    const offered = primary.filter((_, index) => mask & (1 << index));
    for (const last of [[], ["delete"], ["close"], ["close", "delete"]]) {
      const items = groupAgentMenu([...last, ...offered, ...secondary].reverse().map(action), [action("git")]);
      expect(keys(items)).toEqual([...offered, "more", ...last.slice(0, 1)]);
      expect(items.length).toBeLessThanOrEqual(7);
      const children = items.find((it) => it.key === "more")!.children as MenuItem[];
      expect(keys(children)).toEqual([...secondary, "pane:git", ...last.slice(1)]);
    }
  }
});

it("preserves an action's submenu, confirmation and callback, and omits an empty More", () => {
  const git = { ...action("node-git"), children: [{ ...action("push"), confirm: "Push?" }] };
  const items = groupAgentMenu([], [git]);
  expect((items[0].children as MenuItem[])[0]).toMatchObject({ ...git, key: "pane:node-git" });
  expect(keys(groupAgentMenu([action("delete")]))).toEqual(["delete"]);
});

it("keeps a panel's own Delete separate from deleting the Agent chat", () => {
  const removeTask = action("delete");
  const items = groupAgentMenu([action("close"), action("delete")], [removeTask]);
  const children = items[0].children as MenuItem[];
  expect(keys(children)).toEqual(["pane:delete", "delete"]);
  expect(children[0].onSelect).toBe(removeTask.onSelect);
});

it("lays a Persona conversation's menu out with Share first and the developer items in one submenu, every item once", () => {
  // the order the chat builds them in (ChatView `own`, AssistantChat useAssistantMenu)
  const built = ["profile", "kb", "main", "archive", "compact", "copyinfo", "stop", "search", "export", "info", "rename", "sid", "cwd", "resume", "extension-thing", "share"];
  const items = groupAssistantMenu(built.map(action));
  expect(keys(items)).toEqual(["share", "kb", "profile", "search", "extension-thing", "main", "rename", "export", "stop", "developer", "archive"]);
  expect(items.filter((item) => item.divider).map((item) => item.key)).toEqual(["rename", "developer", "archive"]);
  const developer = items.find((item) => item.key === "developer")!.children as MenuItem[];
  expect(keys(developer)).toEqual(["info", "compact", "cwd", "copyinfo", "sid", "resume"]);
  expect(developer.some((item) => item.divider)).toBe(false);
  // the main conversation: no way back, no Archive, its context section whole
  const main = groupAssistantMenu(["profile", "kb", "compact", "clear", "newmain", "copyinfo", "background-activity", "info", "sid", "cwd", "share", CONVERSATION_TASKS].map(action));
  expect(keys(main)).toEqual(["share", "kb", "profile", "background-activity", CONVERSATION_TASKS, "clear", "newmain", "developer"]);
  expect(main.filter((item) => item.divider).map((item) => item.key)).toEqual(["clear", "developer"]);
  // Ask on the side… heads the context section
  const side = groupAssistantMenu(["profile", "kb", "side-chat", "compact", "copyinfo", "info"].map(action));
  expect(keys(side)).toEqual(["kb", "profile", "side-chat", "developer"]);
  expect(groupAssistantMenu([])).toEqual([]);
});

it("puts Share… first in an Agent's More", () => {
  const items = groupAgentMenu(["rename", "files", "share", "mute", "close"].map(action));
  const children = items.find((it) => it.key === "more")!.children as MenuItem[];
  expect(keys(children)[0]).toBe("share");
});
