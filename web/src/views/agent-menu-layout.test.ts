import { expect, it } from "vitest";
import type { MenuItem } from "../ui/menu-model";
import { groupAgentMenu, groupAssistantMenu } from "./agent-menu-layout";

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

// #22670: the computer's live screen sits in the session's section after Hand to Persona, as the phone's menu has it,
// and heads a Persona conversation's places
it("puts the live screen where the phone does", () => {
  const agent = groupAgentMenu(["screen", "persona", "mute", "rename", "files", "pin"].map(action));
  expect(keys(agent)).toEqual(["rename", "pin", "more"]);
  expect(keys(agent.find((it) => it.key === "more")!.children as MenuItem[])).toEqual(["files", "mute", "persona", "screen"]);
  expect(keys(groupAssistantMenu(["kb", "info", "screen", "profile"].map(action)))).toEqual(["screen", "kb", "profile", "info"]);
});

it("lays a Persona conversation's menu out in the phone's sections and order, every item once", () => {
  // the order the chat builds them in (ChatView `own`, AssistantChat useAssistantMenu)
  const built = ["profile", "kb", "main", "archive", "compact", "copyinfo", "stop", "search", "export", "info", "rename", "sid", "cwd", "resume", "extension-thing"];
  const items = groupAssistantMenu(built.map(action));
  expect(keys(items)).toEqual(["kb", "profile", "search", "extension-thing", "main", "cwd", "copyinfo", "sid", "resume", "export", "compact", "info", "rename", "stop", "archive"]);
  expect(items.filter((item) => item.divider).map((item) => item.key)).toEqual(["cwd", "compact", "info", "archive"]);
  // the main conversation: no way back, no Archive, its context section whole
  const main = groupAssistantMenu(["profile", "kb", "compact", "clear", "newmain", "copyinfo", "background-activity", "info", "sid", "cwd"].map(action));
  expect(keys(main)).toEqual(["kb", "profile", "background-activity", "cwd", "copyinfo", "sid", "compact", "clear", "newmain", "info"]);
  expect(main.filter((item) => item.divider).map((item) => item.key)).toEqual(["cwd", "compact", "info"]);
  // Ask on the side… heads the context section, just before Compact
  const side = groupAssistantMenu(["profile", "kb", "side-chat", "compact", "copyinfo", "info"].map(action));
  expect(keys(side)).toEqual(["kb", "profile", "copyinfo", "side-chat", "compact", "info"]);
  expect(side.filter((item) => item.divider).map((item) => item.key)).toEqual(["copyinfo", "side-chat", "info"]);
  expect(groupAssistantMenu([])).toEqual([]);
});
