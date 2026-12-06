import type { Todo } from "../../../lib/todos";
import type { MenuAt } from "../../../ui/menu-model";

/** The list by status sections (default, #3156), by folder (#2526), by pinned direction (#4352), as a graph of requests,
 *  by category, or by due date (the hub's Overdue / Today / Later buckets, #19376). */
export const GROUPING_KEY = "persona.todos.grouping";

export type TodoGrouping = "status" | "folder" | "direction" | "request" | "category" | "due";

export const DONE_UNCATEGORIZED_ID = "__uncategorized__";

export type ClosedHistory = {
  hasMore: boolean;
  loading: boolean;
  error: string | null;
  onLoad: () => void;
};

/** Opens a row's menu (#4429) where `at` says, for the to-do the row's checkbox shows open (`open`) or done. */
export type TodoRowMenuOpener = (todo: Todo, at: MenuAt, open: boolean) => void;
