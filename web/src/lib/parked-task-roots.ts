import type { RunningItem } from "./assistant-entries";
import type { Todo } from "./todos";

/** Assign each parked task to its highest visible parked ancestor, through unparked intermediates if needed. */
export function parkedTaskRoots(items: readonly RunningItem[], todos: readonly Todo[] = []): Map<string, string> {
  const roots = new Map<string, string>();
  for (const item of items) if (item.kind === "task") roots.set(item.todo.id, item.todo.id);
  if (roots.size < 2) return roots;
  const parents = new Map<string, string | undefined>();
  for (const item of items) if (item.kind === "task") parents.set(item.todo.id, item.todo.part_of?.trim());
  for (const todo of todos) parents.set(todo.id, todo.part_of?.trim());
  for (const id of roots.keys()) {
    const path = [id];
    let root = id;
    let parent = parents.get(id);
    while (parent) {
      const cycle = path.indexOf(parent);
      if (cycle >= 0) {
        // Cycle members remain individually visible. A tail attaches to the first parked member it reaches.
        if (cycle === 0) root = id;
        else root = path.slice(cycle).find((key) => roots.has(key)) ?? root;
        break;
      }
      path.push(parent);
      if (roots.has(parent)) root = parent;
      parent = parents.get(parent);
    }
    roots.set(id, root);
  }
  return roots;
}
