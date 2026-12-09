import { useCallback, useEffect, useMemo, useState } from "react";
import { useCachedDirectionNames } from "../../lib/direction-names";
import { useDirectionTree } from "../../lib/direction-tree";
import { sameManager } from "../../lib/manager-choice";
import { useStore } from "../../lib/store";
import { orderWaitGroups } from "../../lib/task-wait";
import { createEffectiveDirectionResolver } from "../../lib/todo-effective-direction";
import { useOwnerNeeds, useTodoMinute } from "../../lib/todo-owner-needs";
import type { TodoBoardProjection } from "../../lib/todo-board-wire";
import { projectNames, useTodoProjects } from "../../lib/todo-projects";
import { reorganizeDirectionOptions } from "../../lib/todo-reorganize";
import { useRestoredTodos } from "../../lib/todo-restore";
import { countsAsOpen, supersededFailedStartTargets, triage, TRIAGE_SECTIONS, triageTodos, type Triage } from "../../lib/todo-triage";
import {
  fetchTodoMergeTrain,
  isCancelled,
  isSupersededFailedStart,
  normalizedPR,
  sortTodos,
  type MergeTrainTodoBadge,
  type PRFacts,
  type SessionLookup,
  type Todo,
} from "../../lib/todos";
import { boardAttention, boardSectionMap, isBoardOpen } from "./board-consumer";
import { viewDrawOn } from "../tasks/todo-view-gates";
import { drawnFromView, openAsDrawn } from "./model/view-triage";

import type { AssistantInfo } from "../../lib/types";

function mergeTrainPRKey(url: string, pr?: PRFacts): string | undefined {
  if (!url || (pr && (pr.state !== "open" || pr.draft))) return undefined;
  return JSON.stringify([url, pr?.head_oid, pr?.review, pr?.checks, pr?.conflicts]);
}

function mergeTrainKey(todos: readonly Todo[], manager: string): string {
  const keys: string[] = [];
  for (const todo of todos) {
    if (todo.done_at || isCancelled(todo) || !sameManager(todo.manager, manager)) continue;
    const url = normalizedPR(todo.pr_url);
    const facts = normalizedPR(todo.pr_status?.url) === url ? todo.pr_status : undefined;
    const prs = [mergeTrainPRKey(url, facts)];
    for (const pr of todo.other_prs ?? []) {
      const earlier = normalizedPR(pr.url);
      if (earlier !== url) prs.push(mergeTrainPRKey(earlier, pr));
    }
    const open = prs.filter((pr) => pr !== undefined).sort();
    if (open.length) {
      const blockers = (todo.active_blockers ?? [])
        .filter((b) => b.kind === "merge_train")
        .map((b) => JSON.stringify([b.target_ref, b.state, b.attempts])).sort();
      keys.push(JSON.stringify([todo.id, open, blockers]));
    }
  }
  return keys.length ? JSON.stringify(keys.sort()) : "";
}

export function useTodoProjection({
  todos, serverBoard, boardOn, todosV2, assistant, lookup, owner, repositoryManager,
}: {
  todos: Todo[];
  serverBoard: TodoBoardProjection | null;
  boardOn: boolean;
  todosV2: boolean;
  assistant: AssistantInfo | null;
  lookup: SessionLookup;
  owner: string;
  repositoryManager: string;
}) {
  const legacyNeeds = useOwnerNeeds(!serverBoard);
  // a minute's tick moves to-dos across the 24 h and 48 h lines (and today's end) while nothing else changes: the
  // badge's clock, so the sections and the badge's marks move together
  const tick = useTodoMinute();
  const [restored, restoreTodo] = useRestoredTodos();
  // whether a failed start was superseded by active or finished work (#3713, #21809) is decided on every to-do: a
  // search or a filter that leaves the covering one out must not put it back in Needs you
  const supersededTargets = useMemo(() => supersededFailedStartTargets(todos, Date.now()), [todos, tick]);
  // One authoritative set for the page: the to-dos a related one covers, plus every failed start the hub itself marks
  // superseded. The hub's mark must be read here too: its covering to-do can sit outside the loaded window (an older
  // closed one `loadOlderClosed` has not paged in yet), and then only the mark says a row the section and its own
  // checkbox already read as Done is not still waiting. sectionOf, the List, the Progress board and the hidden-waiting
  // line all read this one set (#21809).
  const superseded = useMemo(() => {
    if (serverBoard) return new Set<string>();
    const set = new Set(supersededTargets.keys());
    for (const td of todos) if (isSupersededFailedStart(td)) set.add(td.id);
    return set;
  }, [serverBoard, supersededTargets, todos]);
  const foldChildren = todosV2 && assistant?.todos_v2_fold_children !== false;
  const todosById = useMemo(() => new Map(todos.map((td) => [td.id, td])), [todos]);
  const olderClosed = useStore((s) => s.olderClosedTodos);
  const olderClosedIds = useMemo(() => new Set(olderClosed.map((td) => td.id)), [olderClosed]);
  const { windowTodos, historyTodos } = useMemo(() => {
    if (!serverBoard || !olderClosedIds.size) return { windowTodos: todos, historyTodos: [] };
    const windowTodos: Todo[] = [];
    const historyTodos: Todo[] = [];
    for (const td of todos) (olderClosedIds.has(td.id) ? historyTodos : windowTodos).push(td);
    return { windowTodos, historyTodos };
  }, [serverBoard, todos, olderClosedIds]);
  // Each to-do's own status section (docs/assistant/todo-status-sop.md), whatever the list is grouped by: its checkbox
  // and its page read a failed start waiting on the owner as open (audit item 13).
  const sectionOf = useMemo(() => {
    if (serverBoard) return boardSectionMap(serverBoard, todosById, historyTodos);
    return new Map(todos.map((td) => [td.id, triage(td, lookup, Date.now(), restored.get(td.id) ?? 0, superseded.has(td.id)).section]));
  }, [serverBoard, todosById, historyTodos, todos, lookup, restored, superseded, tick]);
  const projectedNeeds = useMemo(() => serverBoard ? boardAttention(serverBoard, todosById) : undefined, [serverBoard, todosById]);
  const needs = projectedNeeds ?? legacyNeeds;
  // open todos under the knowledge-base project they are in (#2581), else the one their agents work in (#2526)
  const kbProjects = useTodoProjects();
  const projectName = useMemo(() => {
    const legacyName = projectNames(kbProjects);
    const labels = new Map<string, string>();
    for (const { project, label } of serverBoard?.project_groups ?? []) {
      if (project && label) labels.set(project, label);
    }
    return (slug: string) => labels.get(slug) ?? legacyName(slug);
  }, [kbProjects, serverBoard?.project_groups]);
  // Direction metadata shared by the direction grouping, batch reorganize, and todos_v2 slim row meta (#14830).
  const directionTree = useDirectionTree();
  const leaderTitles = useStore((s) => s.assistant?.conversations);

  const cachedDirectionNames = useCachedDirectionNames();
  const reorganizeDirections = useMemo(
    () => (todosV2 ? reorganizeDirectionOptions(directionTree, leaderTitles, assistant?.leaders) : []),
    [todosV2, directionTree, leaderTitles, assistant?.leaders],
  );
  const directionLabel = useCallback(
    (id: string) =>
      reorganizeDirections.find((d) => d.id === id)?.label ||
      cachedDirectionNames.get(id) ||
      leaderTitles?.find((c) => c.session_id === id)?.title ||
      undefined,
    [reorganizeDirections, cachedDirectionNames, leaderTitles],
  );
  const knownDirectionIds = useMemo(() => {
    if (!todosV2) return new Set<string>();
    const ids = new Set<string>();
    for (const d of reorganizeDirections) {
      const id = d.id.trim();
      if (id) ids.add(id);
    }
    for (const g of serverBoard?.direction_groups ?? []) {
      const id = g.direction_id?.trim();
      if (id) ids.add(id);
    }
    return ids;
  }, [todosV2, reorganizeDirections, serverBoard]);
  const resolveDirection = useMemo(
    () =>
      todosV2
        ? createEffectiveDirectionResolver({
            todosById,
            board: serverBoard,
            knownDirectionIds,
            directionLabel,
          })
        : undefined,
    [todosV2, todosById, serverBoard, knownDirectionIds, directionLabel],
  );

  // Same-repo merge-train queue positions strictly gated behind todos_v2 (#16433); fires zero requests when off.
  const [mergeTrain, setMergeTrain] = useState<{ manager: string; owner: string; badges: Record<string, MergeTrainTodoBadge> }>();
  const mergeTrainFetchKey = useMemo(
    () => todosV2 ? mergeTrainKey(todos, repositoryManager) : "",
    [todosV2, repositoryManager, todos],
  );
  const mergeTrainByTodo = mergeTrainFetchKey && mergeTrain?.manager === repositoryManager && mergeTrain.owner === owner
    ? mergeTrain.badges : undefined;
  useEffect(() => {
    if (!mergeTrainFetchKey) {
      setMergeTrain(undefined);
      return;
    }
    const ac = new AbortController();
    void fetchTodoMergeTrain(ac.signal)
      .then((res) => {
        if (!ac.signal.aborted) setMergeTrain({ manager: repositoryManager, owner, badges: res.by_todo });
      })
      .catch(() => {}); // Keep the last queue positions if a follow-up read fails.
    return () => ac.abort();
  }, [mergeTrainFetchKey, owner, repositoryManager]);

  // Hub to-do view projection (#14583, docs/web/web.md "Developing Persona"): preferred by default when the hub lists
  // `todo_view` (with `persona.todos.viewDraw=0` as browser rollback); a row without a readable view keeps today's place.
  const features = useStore((s) => s.features);
  const fromView = useMemo(() => viewDrawOn(features), [features]);

  // The progress board always shows the open projection, independently of the List's filters.
  const boardProjection = useMemo(() => {
    if (!boardOn) return undefined;
    if (serverBoard) {
      const open = [...sectionOf].flatMap(([id, section]) => {
        const todo = todosById.get(id);
        return todo && isBoardOpen(section) ? [todo] : [];
      });
      return { todos: open };
    }
    const triaged = orderWaitGroups(triageTodos(todos, lookup, Date.now(), restored, { superseded }), Date.now());
    const result = fromView ? drawnFromView(triaged, Date.now()) : triaged;
    const triages = new Map<string, Triage>();
    const open = new Set<string>();
    for (const sec of TRIAGE_SECTIONS) {
      for (const group of result.sections[sec]) {
        for (const member of group.members) {
          const placement = group.triage.get(member.id)!;
          triages.set(member.id, placement);
          if ((fromView ? openAsDrawn : countsAsOpen)(member, placement)) open.add(member.id);
        }
      }
    }
    return { todos: sortTodos(todos.filter((todo) => open.has(todo.id)), lookup), triages };
  }, [boardOn, serverBoard, sectionOf, todosById, todos, lookup, restored, superseded, tick, fromView]);

  return {
    tick, restored, restoreTodo, superseded, supersededTargets, foldChildren, todosById, windowTodos, historyTodos, sectionOf,
    serverBoard, projectedNeeds, needs, projectName, directionTree, leaderTitles, reorganizeDirections,
    directionLabel, resolveDirection, mergeTrainByTodo, fromView, boardProjection,
  };
}
