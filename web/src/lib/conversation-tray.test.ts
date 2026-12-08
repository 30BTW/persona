import { describe, expect, it } from "vitest";
import type { AssistantEntries, RunningItem } from "./assistant-entries";
import { newerTray, withTrayRunning } from "./conversation-tray";
import type { ConversationTray, ConversationTrayEntry } from "./conversation-tray-wire";
import type { Todo } from "./todos";

const at = "2026-12-08T09:00:00Z";
const task = (id: string, partOf?: string): RunningItem => {
  const todo: Todo = { id, title: id, origin: "main", created_at: at, updated_at: at, part_of: partOf };
  return { kind: "task", key: `task:${id}`, card: { id: `task:${id}`, todo_id: id, state: "working", at, updated_at: at }, todo, status: "working", countsOpen: true };
};
const entries = (patch: Partial<AssistantEntries>): AssistantEntries => ({
  needsYou: [], verify: [], running: [], runningRoots: new Map(), shelved: [], parked: [], review: [], finished: [], ...patch,
});
const tray = (running: ConversationTrayEntry, rev = 1, epoch = "e1"): ConversationTray =>
  ({ epoch, rev, as_of: 0, entries: { running } }) as ConversationTray;

describe("a conversation's tray", () => {
  it("keeps the highest rev of an epoch, and a new epoch whatever its rev", () => {
    expect(newerTray(undefined, tray({ n: 0 }, 1))).toBe(true);
    expect(newerTray(tray({ n: 0 }, 3), tray({ n: 0 }, 2))).toBe(false);
    expect(newerTray(tray({ n: 0 }, 3), tray({ n: 0 }, 3))).toBe(true);
    expect(newerTray(tray({ n: 0 }, 3), tray({ n: 0 }, 1, "e2"))).toBe(true);
  });

  it("has no In progress number without a tray, and the web's rows", () => {
    const own = entries({ running: [task("a")] });
    const got = withTrayRunning(own, undefined);
    expect(got.running).toBeUndefined();
    expect(got.entries).toBe(own);
    expect(withTrayRunning(own, { epoch: "e", rev: 1, as_of: 0, entries: {} } as ConversationTray).running).toBeUndefined();
  });

  it("draws the manager's rows, order, roots and number from the web's items", () => {
    const a = task("a"), b = task("b", "a"), old = task("old");
    const own = entries({ running: [b, a], shelved: [old], runningRoots: new Map([["a", "a"], ["b", "b"], ["old", "old"]]) });
    const got = withTrayRunning(own, tray({ n: 1, rows: [{ key: "task:a" }, { key: "task:b", root: "task:a" }] as ConversationTrayEntry["rows"] }));
    expect(got.running).toBe(1);
    expect(got.entries.running.map((item) => item.key)).toEqual(["task:a", "task:b"]);
    expect(got.entries.runningRoots.get("b")).toBe("a");
    // the tray shelves nothing: the stale task is no longer folded under In progress
    expect(got.entries.shelved).toEqual([]);
  });

  it("takes a row the web parked or put under review, and leaves Needs you's rows where the web has them", () => {
    const parked = task("parked"), reviewed = task("reviewed"), asking = task("asking");
    const own = entries({ parked: [parked], review: [reviewed], needsYou: [{ ...asking, asks: [] } as unknown as AssistantEntries["needsYou"][number]] });
    const got = withTrayRunning(own, tray({ n: 2, rows: [{ key: "task:parked" }, { key: "task:reviewed" }, { key: "task:asking" }, { key: "task:unknown" }] as ConversationTrayEntry["rows"] }));
    expect(got.entries.running.map((item) => item.key)).toEqual(["task:parked", "task:reviewed"]);
    expect(got.entries.parked).toEqual([]);
    expect(got.entries.review).toEqual([]);
    expect(got.entries.needsYou).toHaveLength(1);
  });

  it("keeps a row the web just moved to In progress at the foot until the next tray says where it goes", () => {
    const a = task("a"), answered = task("answered");
    const got = withTrayRunning(entries({ running: [answered, a] }), tray({ n: 1, rows: [{ key: "task:a" }] as ConversationTrayEntry["rows"] }));
    expect(got.entries.running.map((item) => item.key)).toEqual(["task:a", "task:answered"]);
    expect(got.running).toBe(1);
  });
});
