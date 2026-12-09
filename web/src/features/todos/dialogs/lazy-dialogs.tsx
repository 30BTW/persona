import { lazyTaskDialog } from "../../tasks/lazy-task-dialog";

export const NewTodoDialog = lazyTaskDialog(() => import("./NewTodoDialog").then((m) => m.NewTodoDialog));
export const DecisionQueuePanel = lazyTaskDialog(() => import("./DecisionQueuePanel").then((m) => m.DecisionQueuePanel));
