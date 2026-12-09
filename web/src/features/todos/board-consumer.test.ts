import { conversationID, todoID } from "../../lib/ids-wire";
import { describe, expect, it } from "vitest";
import {
  boardSectionMap,
  boardSectionToTriageSection,
  consumeBoardDirectionGroups,
  consumeBoardStatusGroups,
} from "./board-consumer";
import { consumeBoardSidebarTree } from "../tasks/board-sidebar-tree";
import type { Todo, TodoBoardProjection } from "../../lib/todos";
import type { Machine, Session } from "../../lib/types";

const NOW = Date.parse("2026-11-25T12:00:00.000Z");
const iso = (offsetHours: number) => new Date(NOW - offsetHours * 3_600_000).toISOString();

const makeTodo = (id: string, title: string, patch: Partial<Todo> = {}): Todo => ({
  id,
  title,
  created_at: iso(10),
  updated_at: iso(2),
  ...patch,
});

const makeSession = (sid: string, state: Session["state"], patch: Partial<Session> = {}): Session => ({
  machine_id: "m1",
  session_id: sid,
  title: `Agent ${sid}`,
  cwd: "/code/persona",
  status: state === "working" ? "working" : "idle",
  state,
  updated_at: iso(1),
  ...patch,
});

const machines: Machine[] = [{ id: "m1", name: "Mac", online: true }];

describe("board-consumer", () => {
  it("maps server status group keys to web triage sections", () => {
    expect(boardSectionToTriageSection("needs_you")).toBe("waiting");
    expect(boardSectionToTriageSection("can_wait")).toBe("can_wait");
    expect(boardSectionToTriageSection("in_progress")).toBe("working");
    expect(boardSectionToTriageSection("pending_review")).toBe("just_done");
    expect(boardSectionToTriageSection("waiting")).toBe("parked");
    expect(boardSectionToTriageSection("todo")).toBe("todo");
    expect(boardSectionToTriageSection("someday")).toBe("shelved");
    expect(boardSectionToTriageSection("done")).toBe("done");
    expect(boardSectionToTriageSection("cancelled")).toBe("cancelled");
    expect(boardSectionToTriageSection("custom_future")).toBe("other");
  });

  it("keeps current and older closed outcomes separate, including a folded cancellation", () => {
    const cancelled = { done_at: iso(1), cancelled_at: iso(1) };
    const todos = [
      makeTodo("todo", "Ordinary to-do"),
      makeTodo("later", "Deferred decision"),
      makeTodo("done", "Finished"),
      makeTodo("cancelled", "Cancelled", cancelled),
      makeTodo("folded-cancelled", "Folded cancelled", { ...cancelled, part_of: "todo" }),
    ];
    const olderClosed = [
      makeTodo("old-done", "Older done", { done_at: iso(24) }),
      makeTodo("old-cancelled", "Older cancelled", { done_at: iso(24), done_by: "cancelled" }),
      todos[3],
    ];
    const board: TodoBoardProjection = {
      status_groups: [
        { key: "can_wait", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("later") }] },
        { key: "todo", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("todo"), folded_child_ids: [todoID("folded-cancelled")] }] },
        { key: "done", total_count: 2, visible_count: 2, entries: [{ todo_id: todoID("done") }, { todo_id: todoID("old-done") }] },
        { key: "cancelled", total_count: 3, visible_count: 2, entries: [{ todo_id: todoID("cancelled") }, { todo_id: todoID("old-cancelled") }] },
      ],
      direction_groups: [],
      sidebar_tree: [],
      counts: { needs_you: 0, can_wait: 1, in_progress: 0, pending_review: 0, waiting: 0, todo: 1, someday: 0, done: 2, cancelled: 2, open_total: 2 },
    };
    const result = consumeBoardStatusGroups(todos, board, undefined, olderClosed);
    const ids = (section: ReturnType<typeof boardSectionToTriageSection>) => result.goalFold.triaged.sections[section].map(({ key }) => key);
    expect(result.sectionOrder.slice(0, 4)).toEqual(["can_wait", "todo", "done", "cancelled"]);
    expect(ids("done")).toEqual(["done", "old-done"]);
    expect(ids("cancelled")).toEqual(["cancelled", "old-cancelled"]);
    expect(ids("waiting")).toEqual([]);
    expect(result.sectionCounts.cancelled).toBe(2);
    expect(result.goalFold.goals.get("todo")?.children[0].section).toBe("cancelled");
  });

  it("uses full goal progress in both consumers and recomputes only filtered progress", () => {
    const summary = { done: 60, total: 61, open: 1, needs_you: 0, working: 1 };
    const goal = makeTodo("goal", "Goal");
    const child = makeTodo("child", "Visible child", { part_of: goal.id });
    const entry = { todo_id: todoID(goal.id), folded_child_ids: [todoID(child.id)], folded_count: 61, child_summary: summary };
    const board: TodoBoardProjection = {
      status_groups: [{ key: "in_progress", total_count: 2, visible_count: 1, entries: [entry] }],
      direction_groups: [],
      counts: { can_wait: 0, todo: 0, cancelled: 0, needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, someday: 0, done: 0, open_total: 1 },
      sidebar_tree: [{
        todo_id: todoID(goal.id), item_type: "task", section: "in_progress", child_ids: [todoID(child.id)],
        folded_count: 61, active_count: 1, needs_you_count: 0, child_summary: summary,
      }],
    };
    const todos = [goal, child];
    expect(consumeBoardStatusGroups(todos, board).goalFold.goals.get(goal.id)).toMatchObject({ done: 60, total: 61 });
    expect(consumeBoardStatusGroups(todos, board, () => true).goalFold.goals.get(goal.id)).toMatchObject({ done: 0, total: 1 });
    const session = makeSession("worker", "working", { todo: { id: child.id, title: child.title } });
    expect(consumeBoardSidebarTree([session], machines, todos, board).todos[0].goalProgress).toEqual({ done: 60, total: 61 });
  });

  it("keeps projected children separate when the server leaves them unfolded", () => {
    const summary = { done: 60, total: 61, open: 1, needs_you: 0, working: 1 };
    const parent = makeTodo("parent", "Goal", { child_summary: summary });
    const child = makeTodo("child", "Subtask", { part_of: parent.id });
    const board: TodoBoardProjection = {
      status_groups: [{
        key: "in_progress", total_count: 2, visible_count: 2,
        entries: [{ todo_id: todoID(parent.id), child_summary: summary }, { todo_id: todoID(child.id) }],
      }],
      direction_groups: [],
      counts: { can_wait: 0, todo: 0, cancelled: 0, needs_you: 0, in_progress: 2, pending_review: 0, waiting: 0, someday: 0, done: 0, open_total: 2 },
      sidebar_tree: [parent, child].map((todo) => ({
        todo_id: todoID(todo.id), item_type: "task", section: "in_progress", folded_count: 0,
        active_count: 1, needs_you_count: 0, child_summary: todo.child_summary,
      })),
    };
    const todos = [parent, child];
    const { goalFold } = consumeBoardStatusGroups(todos, board);
    expect(goalFold.triaged.sections.working.map((row) => row.key)).toEqual([parent.id, child.id]);
    const sessions = todos.map((todo) => makeSession(todo.id, "working", { todo: { id: todo.id, title: todo.title } }));
    const tree = consumeBoardSidebarTree(sessions, machines, todos, board);
    expect(tree.todos.map((node) => node.todoId)).toEqual([parent.id, child.id]);
    expect(goalFold.goals.size).toBe(0);
    expect(tree.todos[0].goalProgress).toBeUndefined();
  });

  it("strictly preserves server status_groups order, entry order, folding, surfacing, and counts without re-triaging", () => {
    // Deliberately give item_b an older timestamp and no client needs_you signals;
    // the server board puts item_b BEFORE item_a in needs_you, proving the client does not re-sort or re-bucket.
    const todos: Todo[] = [
      makeTodo("item_a", "Newer item A", { created_at: iso(1), updated_at: iso(1) }),
      makeTodo("item_b", "Older item B", { created_at: iso(48), updated_at: iso(48) }),
      makeTodo("goal_1", "Ship v2"),
      makeTodo("child_ok", "Subtask normal", { part_of: "goal_1" }),
      makeTodo("child_done", "Subtask done", { part_of: "goal_1", done_at: iso(1) }),
      makeTodo("child_blocked", "Subtask needs decision", { part_of: "goal_1" }),
      makeTodo("review_1", "Delivered PR"),
    ];

    const board: TodoBoardProjection = {
      status_groups: [
        {
          key: "needs_you",
          total_count: 3,
          visible_count: 3,
          entries: [
            { todo_id: todoID("item_b") },
            { todo_id: todoID("child_blocked") },
            { todo_id: todoID("item_a") },
          ],
        },
        {
          key: "in_progress",
          total_count: 2,
          visible_count: 1,
          entries: [
            {
              todo_id: todoID("goal_1"),
              folded_child_ids: [todoID("child_ok"), todoID("child_done")],
              surfaced_child_ids: [todoID("child_blocked")],
              folded_count: 2,
            },
          ],
        },
        {
          key: "pending_review",
          total_count: 1,
          visible_count: 1,
          entries: [{ todo_id: todoID("review_1") }],
        },
      ],
      direction_groups: [],
      sidebar_tree: [],
      counts: { can_wait: 0, todo: 0, cancelled: 0,
        needs_you: 7, // Deliberately distinct from entries.length to verify header count reads board.counts directly
        in_progress: 2,
        pending_review: 1,
        waiting: 0,
        someday: 0,
        done: 1,
        open_total: 10,
      },
    };

    const res = consumeBoardStatusGroups(todos, board);
    expect(res.sectionOrder.slice(0, 3)).toEqual(["waiting", "working", "just_done"]);
    // Exact server entry order preserved (item_b before child_blocked before item_a)
    expect(res.goalFold.triaged.sections.waiting.map((g) => g.lead.id)).toEqual([
      "item_b",
      "child_blocked",
      "item_a",
    ]);
    expect(res.goalFold.triaged.sections.working.map((g) => g.lead.id)).toEqual(["goal_1"]);
    expect(res.goalFold.triaged.sections.just_done.map((g) => g.lead.id)).toEqual(["review_1"]);

    // Folded/surfaced children attached to parent goal directly from board entry
    const goal = res.goalFold.goals.get("goal_1")!;
    expect(goal).toBeDefined();
    expect(goal.total).toBe(3);
    expect(goal.done).toBe(1);
    expect(goal.blockedCount).toBe(1);
    expect(goal.children.map((c) => [c.todo.id, c.blocker, c.done])).toEqual([
      ["child_blocked", true, false],
      ["child_ok", false, false],
      ["child_done", false, true],
    ]);
    expect(res.goalFold.surfacedParent.get("child_blocked")?.id).toBe("goal_1");

    // Server counts preserved
    expect(res.sectionCounts.waiting).toBe(3);
    expect(res.sectionCounts.working).toBe(1);
    expect(res.goalFold.triaged.open).toBe(10);

    // boardSectionMap maps both top-level entries and folded children
    const secMap = boardSectionMap(board, new Map(todos.map((td) => [td.id, td])));
    expect(secMap.get("item_b")).toBe("waiting");
    expect(secMap.get("child_blocked")).toBe("waiting");
    expect(secMap.get("child_ok")).toBe("working");
    expect(secMap.get("child_done")).toBe("done");
  });

  it("keeps the complete Done count when a full board names rows outside the bounded list", () => {
    const recent = makeTodo("recent", "Recent done", { done_at: iso(1) });
    const board: TodoBoardProjection = {
      status_groups: [{
        key: "done",
        total_count: 55,
        visible_count: 55,
        entries: [{ todo_id: todoID("recent") }, ...Array.from({ length: 54 }, (_, i) => ({ todo_id: todoID(`older-${i}`) }))],
      }],
      direction_groups: [],
      sidebar_tree: [],
      counts: { can_wait: 0, todo: 0, cancelled: 0, needs_you: 0, in_progress: 0, pending_review: 0, waiting: 0, someday: 0, done: 55, open_total: 0 },
    };

    const res = consumeBoardStatusGroups([recent], board);
    expect(res.sectionCounts.done, "the server's complete count, not the bounded row count").toBe(55);
    expect(res.goalFold.triaged.sections.done).toHaveLength(1);
  });

  it("applies local UI filters on top of board.status_groups and surfaces matching folded children", () => {
    const todos: Todo[] = [
      makeTodo("goal_1", "Parent goal"),
      makeTodo("child_match", "Specific keyword child", { part_of: "goal_1" }),
      makeTodo("other_1", "Unrelated task"),
    ];
    const board: TodoBoardProjection = {
      status_groups: [
        {
          key: "in_progress",
          total_count: 3,
          visible_count: 2,
          entries: [
            { todo_id: todoID("goal_1"), folded_child_ids: [todoID("child_match")], folded_count: 1 },
            { todo_id: todoID("other_1") },
          ],
        },
      ],
      direction_groups: [],
      sidebar_tree: [],
      counts: { can_wait: 0, todo: 0, cancelled: 0, needs_you: 0, in_progress: 3, pending_review: 0, waiting: 0, someday: 0, done: 0, open_total: 3 },
    };

    const filtered = consumeBoardStatusGroups(todos, board, (td) => td.title.includes("keyword"));
    expect(filtered.goalFold.triaged.sections.working.map((g) => g.lead.id)).toEqual(["child_match"]);
    expect(filtered.sectionCounts.working).toBe(1);
  });

  it("strictly preserves server direction_groups order, labels, counts, and member order", () => {
    const todos: Todo[] = [
      makeTodo("t1", "Alpha"),
      makeTodo("t2", "Beta"),
      makeTodo("t3", "Loose"),
      makeTodo("t4", "Finished", { done_at: iso(1) }),
    ];
    const board: TodoBoardProjection = {
      status_groups: [
        { key: "needs_you", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t2") }] },
        { key: "in_progress", total_count: 2, visible_count: 2, entries: [{ todo_id: todoID("t1") }, { todo_id: todoID("t3") }] },
        { key: "done", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t4") }] },
      ],
      direction_groups: [
        {
          direction_id: conversationID("dir-b"),
          label: "Growth",
          counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 1, total: 3 },
          todo_ids: [todoID("t2"), todoID("t1"), todoID("t4")],
        },
        {
          direction_id: conversationID(""),
          counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 1 },
          todo_ids: [todoID("t3")],
        },
      ],
      sidebar_tree: [],
      counts: { can_wait: 0, todo: 0, cancelled: 0, needs_you: 1, in_progress: 2, pending_review: 0, waiting: 0, someday: 0, done: 1, open_total: 3 },
    };

    const sections = consumeBoardDirectionGroups({
      todos,
      board,
      ungroupedLabel: "Secretary",
    });

    expect(sections.map((s) => ({ id: s.d.id, title: s.title, secretary: s.d.secretary, ids: s.todos.map((td) => td.id), counts: s.d.counts }))).toEqual([
      {
        id: "dir-b",
        title: "Growth",
        secretary: undefined,
        ids: ["t2", "t1"], // done item t4 excluded by default (shown in Completed fold)
        counts: { working: 1, needs_you: 1, stuck: 0, review: 0 },
      },
      {
        id: "__ungrouped__",
        title: "Secretary",
        secretary: true,
        ids: ["t3"],
        counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
      },
    ]);
  });

  it("renders sidebar_tree in exact server order, aggregates folded children, surfaces blockers, and keeps unassigned loose", () => {
    const todos: Todo[] = [
      makeTodo("goal_alpha", "Alpha Goal", {
        agents: [{ machine_id: "m1", session_id: "s_alpha", linked_at: iso(2) }],
      }),
      makeTodo("child_quiet", "Quiet Subtask", {
        part_of: "goal_alpha",
        agents: [{ machine_id: "m1", session_id: "s_child", linked_at: iso(2) }],
      }),
      makeTodo("child_done", "Done Subtask", {
        part_of: "goal_alpha",
        done_at: iso(1),
      }),
      makeTodo("child_urgent", "Urgent Blocker", {
        part_of: "goal_alpha",
        agents: [{ machine_id: "m1", session_id: "s_urgent", linked_at: iso(1) }],
      }),
      makeTodo("solo_z", "Solo Z", {
        agents: [{ machine_id: "m1", session_id: "s_solo", linked_at: iso(3) }],
      }),
    ];

    const sessions: Session[] = [
      makeSession("s_alpha", "working"),
      makeSession("s_child", "working"),
      makeSession("s_urgent", "needs_you"),
      makeSession("s_solo", "needs_you"),
      makeSession("s_loose", "idle"),
    ];

    // Deliberately put solo_z BEFORE goal_alpha in sidebar_tree to verify server order is respected verbatim.
    const board: TodoBoardProjection = {
      status_groups: [],
      direction_groups: [],
      sidebar_tree: [
        {
          todo_id: todoID("child_urgent"),
          section: "needs_you",
          item_type: "task",
          folded_count: 0,
          needs_you_count: 1,
          active_count: 0,
        },
        {
          todo_id: todoID("solo_z"),
          section: "in_progress",
          item_type: "task",
          folded_count: 0,
          needs_you_count: 0,
          active_count: 1,
        },
        {
          todo_id: todoID("goal_alpha"),
          section: "in_progress",
          item_type: "task",
          child_ids: [todoID("child_quiet"), todoID("child_done")],
          surfaced_child_ids: [todoID("child_urgent")],
          folded_count: 2,
          needs_you_count: 0,
          active_count: 2,
        },
      ],
      counts: { can_wait: 0, todo: 0, cancelled: 0, needs_you: 1, in_progress: 3, pending_review: 0, waiting: 0, someday: 0, done: 1, open_total: 4 },
    };

    const tree = consumeBoardSidebarTree(sessions, machines, todos, board, { spaces: [], sessions: [] }, NOW, { keepEmpty: true });

    // Exact server sidebar_tree order preserved!
    expect(tree.todos.map((n) => n.todoId)).toEqual(["child_urgent", "solo_z", "goal_alpha"]);
    expect(tree.todos[0]!.state).toBe("needs_you");
    expect(tree.todos[0]!.folded).toBe(false);
    expect(tree.todos[0]!.sessions.map((s) => s.session_id)).toEqual(["s_urgent"]);
    expect(tree.todos[1]).toMatchObject({ state: "working", status: "working" });

    // goal_alpha aggregates its own agent + folded child_quiet's agent (excluding surfaced child_urgent)
    const goalNode = tree.todos[2]!;
    expect(goalNode.sessions.map((s) => s.session_id).sort()).toEqual(["s_alpha", "s_child"]);
    expect(goalNode.goalProgress).toEqual({ done: 1, total: 3 });

    // Unassigned session lands in loose group
    expect(tree.loose).toHaveLength(1);
    expect(tree.loose[0]!.sessions.map((s) => s.session_id)).toEqual(["s_loose"]);
  });

  it("excludes shelved todos from active direction groups and recomputes counts.needs_you under active filters (#18345)", () => {
    const tNeeds = makeTodo("t_needs", "Needs decision", { direction_id: "dir_a", item_type: "task" });
    const tWorking = makeTodo("t_working", "Active work", { direction_id: "dir_a", item_type: "personal" });
    const tShelved = makeTodo("t_shelved", "Someday idea", { direction_id: "dir_a", someday_until: "2099-01-01T00:00:00Z" });
    const board: TodoBoardProjection = {
      status_groups: [
        { key: "needs_you", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t_needs") }] },
        { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t_working") }] },
        { key: "someday", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("t_shelved") }] },
      ],
      direction_groups: [
        {
          direction_id: conversationID("dir_a"),
          label: "Core",
          counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 3 },
          todo_ids: [todoID("t_needs"), todoID("t_working"), todoID("t_shelved")],
        },
      ],
      sidebar_tree: [],
      counts: { can_wait: 0, todo: 0, cancelled: 0, needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, someday: 1, done: 0, open_total: 2 },
    };

    const unfiltered = consumeBoardDirectionGroups({
      todos: [tNeeds, tWorking, tShelved],
      board,
      ungroupedLabel: "Uncategorized",
    });
    expect(unfiltered).toHaveLength(1);
    expect(unfiltered[0].todos.map((td) => td.id)).toEqual(["t_needs", "t_working"]);
    expect(unfiltered[0].d.counts.needs_you).toBe(1);

    // Filtering to personal-only excludes t_needs and must recompute counts.needs_you to 0
    const filtered = consumeBoardDirectionGroups({
      todos: [tNeeds, tWorking, tShelved],
      board,
      matchesFilter: (td) => td.item_type === "personal",
      ungroupedLabel: "Uncategorized",
    });
    expect(filtered).toHaveLength(1);
    expect(filtered[0].todos.map((td) => td.id)).toEqual(["t_working"]);
    expect(filtered[0].d.counts.needs_you).toBe(0);
    expect(filtered[0].d.counts.working).toBe(1);
  });
});
