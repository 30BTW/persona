import { t } from "../../../i18n";
import type { TodoListFilter, TodoListSort } from "../../../lib/todo-list-filter";
import type { TriageResult, TriageSection } from "../../../lib/todo-triage";

/** A filter's and a sort's name, as the menu and the chip say them. */
export const filterLabel = (f: TodoListFilter) => t(`todos.filter_${f}`);
export const sortLabel = (s: TodoListSort, todosV2 = false) =>
  todosV2 && s === "recent" ? t("todos.v2_sort_smart") : t(`todos.sort_${s}`);

/** The to-dos a status section's rows list, a merged row's related ones too: the number its title shows (#3712). */
export function sectionSize(r: TriageResult, sec: TriageSection): number {
  return r.sections[sec].reduce((n, g) => n + g.members.length, 0);
}
