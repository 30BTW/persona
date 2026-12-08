import { describe, expect, it } from "vitest";
import cases from "../../../spec/fixtures/entries/cases.json";
import trayCases from "../../../spec/fixtures/entries/tray/cases.json";
import { assistantEntries, isNotStartedTask, type RunningItem } from "./assistant-entries";
import { parkedTaskRoots } from "./parked-task-roots";
import type { FeedItem, TaskPlan } from "./feed";
import type { Todo } from "./todos";
import type { Interaction, Session } from "./types";

// The tray the web draws today, in the shape the hub is to send it (#25810, spec/fixtures/entries/README.md "The
// tray"): each entry's rows in order, the top-level row each folds under, which rows count, and the number on its
// capsule and tray header. The numbers are the ones `counts` in views/assistant/Tasks.tsx draws from the same entries.

type Input = { conversation: string; main: string; now: string; todos: Todo[]; sessions: Session[]; interactions: Interaction[]; plans: Record<string, TaskPlan>; feed: FeedItem[] };
type Row = { key: string; root?: string; counted?: false; fresh?: true };
type Entry = { n: number; rows?: Row[]; shelved?: Row[] };
type Tray = Record<"running" | "verify" | "parked" | "review" | "finished", Entry>;
type Case = { name: string; input: unknown; expected: { tray?: unknown } };

function trayOf(input: Input): Tray {
  const got = assistantEntries({ ...input, now: Date.parse(input.now) });
  const byTodo = new Map(input.todos.map((todo) => [todo.id, todo]));
  const rooted = (item: RunningItem, roots: ReadonlyMap<string, string>): Row => {
    if (item.kind !== "task") return { key: item.key };
    const root = roots.get(item.todo.id);
    return root && root !== item.todo.id ? { key: item.key, root: `task:${root}` } : { key: item.key };
  };
  const entry = (n: number, rows: Row[], shelved: Row[] = []): Entry => ({ n, ...(rows.length ? { rows } : {}), ...(shelved.length ? { shelved } : {}) });
  // a task row counts toward its group while the To-dos page counts it open and it has started (assistantEntries)
  const running = got.running.map((item) => {
    const counted = item.kind !== "task" || (item.countsOpen && !isNotStartedTask(item, byTodo, input.plans));
    return counted ? rooted(item, got.runningRoots) : { ...rooted(item, got.runningRoots), counted: false as const };
  });
  const parkedRoots = parkedTaskRoots(got.parked, input.todos);
  return {
    running: entry(got.runningCount, running, got.shelved.map((item) => rooted(item, got.runningRoots))),
    verify: entry(got.verify.length, got.verify.map((item) => ({ key: item.key }))),
    parked: entry(new Set(parkedRoots.values()).size, got.parked.map((item) => rooted(item, parkedRoots))),
    review: entry(got.review.filter((item) => item.kind !== "task" || item.countsOpen).length,
      got.review.map((item) => (item.kind === "task" && !item.countsOpen ? { key: item.key, counted: false as const } : { key: item.key }))),
    finished: entry(got.finished.filter((item) => item.fresh).length,
      got.finished.map((item) => (item.fresh ? { key: item.key, fresh: true as const } : { key: item.key }))),
  };
}

/** In progress's number from its rows alone: one per group with a counted row, one per Agent. */
function groupsOf(entry: Entry): number {
  const groups = new Set<string>();
  for (const row of entry.rows ?? []) if (row.counted !== false) groups.add(row.root ?? row.key);
  return groups.size;
}

for (const [file, list] of [["cases.json", cases.cases], ["tray/cases.json", trayCases.cases]] as const) {
  describe(`the tray in spec/fixtures/entries/${file}`, () => {
    for (const c of list as Case[]) {
      it(c.name, () => {
        const tray = trayOf(c.input as Input);
        expect(tray).toEqual(c.expected.tray);
        // the number and the rows the tray lists agree
        expect(groupsOf(tray.running)).toBe(tray.running.n);
        for (const row of [...(tray.running.rows ?? []), ...(tray.running.shelved ?? [])]) {
          if (row.root) expect([...(tray.running.rows ?? []), ...(tray.running.shelved ?? [])].map((r) => r.key)).toContain(row.root);
        }
      });
    }
  });
}
