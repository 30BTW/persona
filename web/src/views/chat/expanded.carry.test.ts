import { afterEach, describe, expect, it } from "vitest";
import { carriedNames, matchItems } from "../../lib/history-carry";
import { chatLines, exchangeSteps, segmentIdentity } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { workBlocks } from "../../lib/work-groups";
import { expandedEntries, foldRangesFor, forgetExpanded, openExpanded, openFoldRange } from "./expanded";
import { rekeyExpanded } from "./carry-over";

const SCOPE = "m/s:";
const at = (seq: number) => new Date(Date.parse("2026-11-28T08:00:00Z") + seq * 1000).toISOString();
/** `n` turns of six lines: a question, a thought, a command with its output, another command, and a reply. */
function chat(n: number): Item[] {
  let seq = 0;
  const row = (id: string, over: Partial<Item>): Item => ({ id: `${id}#0`, seq: ++seq, role: "assistant", kind: "text", text: `words of ${id}`, ts: at(seq), ...over });
  return Array.from({ length: n }, (_, i) => i + 1).flatMap((t) => [
    row(`u${t}`, { role: "user" }),
    row(`t${t}`, { kind: "thinking" }),
    row(`c${t}`, { kind: "tool_use", tool_use_id: `call-${t}`, tool_name: "Bash", tool_input: { command: `step ${t}` }, text: undefined }),
    row(`r${t}`, { role: "user", kind: "tool_result", tool_use_id: `call-${t}`, text: `output ${t}` }),
    row(`d${t}`, { kind: "tool_use", tool_use_id: `more-${t}`, tool_name: "Bash", tool_input: { command: `more ${t}` }, text: undefined }),
    row(`a${t}`, {}),
  ]);
}
/** The same words and times under other ids and line numbers. */
const renamed = (items: Item[], by = 1000) => items.map((i) => ({ ...i, id: `new-${i.id}`, seq: i.seq + by, ...(i.tool_use_id ? { tool_use_id: `new-${i.tool_use_id}` } : {}) }));
const groupKey = (items: Item[], turn: number) => {
  const line = chatLines(items).filter((l) => l.kind === "segment")[turn - 1]!;
  if (line.kind !== "segment") throw new Error("no exchange");
  const [group] = workBlocks(exchangeSteps(line.seg), { live: false, turnStart: undefined, streaming: false, identity: `${segmentIdentity(line.seg)}:work` });
  return group!.kind === "group" ? group!.id : "";
};
const carry = (prev: Item[], next: Item[]) => { const names = carriedNames(prev, matchItems(prev, next)); rekeyExpanded(SCOPE, names.key, names.line); };

afterEach(forgetExpanded);

describe("what the reader opened", () => {
  const old = chat(3), next = renamed(old);
  const keys = () => expandedEntries(SCOPE).filter(([, open]) => open).map(([key]) => key.slice(SCOPE.length)).sort();
  const open = (...names: string[]) => openExpanded(names.map((name) => SCOPE + name));

  it("stays open under the new names", () => {
    expect(groupKey(old, 2)).toBe("work-turn-seg:u2#0:work");
    open(groupKey(old, 2), "work-9.0", "act:c2#0", "thinking:t2#0", "task:call-2", "workflow:call-2", "review:seg:u2#0", "supervision:exchange-8", "engine-switch:other");
    openFoldRange(SCOPE, 8, 11);
    carry(old, next);
    expect(keys()).toEqual([groupKey(next, 2), "work-1009.0", "act:new-c2#0", "thinking:new-t2#0", "task:new-call-2", "workflow:new-call-2", "review:seg:new-u2#0", "supervision:exchange-1008", "engine-switch:other"].sort());
    expect(foldRangesFor(SCOPE)).toEqual([[1008, 1011]]);
  });
  it("closes when it is gone, instead of opening what has its line number now", () => {
    open("work-9.0", "work-turn-exchange-8", "act:c2#0");
    const without = old.filter((i) => !/2#0$/.test(i.id)).map((i, n) => ({ ...i, id: `new-${i.id}`, seq: n + 1 }));
    carry(old, without);
    expect(keys()).toEqual(["act:c2#0"]); // an id no row has
  });
  it("leaves other chats alone", () => {
    openExpanded(["m/other:act:c2#0"]);
    carry(old, next);
    expect(expandedEntries("m/other:")).toEqual([["m/other:act:c2#0", true]]);
  });
});
