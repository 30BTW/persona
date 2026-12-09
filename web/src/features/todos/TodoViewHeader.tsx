import { t } from "../../i18n";
import { groupsByDirection } from "../../lib/direction-tree";
import { navigate } from "../../lib/router";
import type { Todo } from "../../lib/todos";
import { Button, cx, IconButton, Menu, useMenu } from "../../ui/atoms";
import { Segmented } from "../../views/assistant/parts";
import { settingsHref } from "../../lib/settings-href";

import type { useTodoList } from "./list/useTodoList";
import type { useTodoProjection } from "./useTodoProjection";

export function TodoViewHeader({
  onToggleSidebar, todosV2, boardOn, calendarOn, todos, todosLoaded, todosError, repositoryManager,
  model, projection, showView, openNew, conversationScoped = false,
}: {
  onToggleSidebar?: () => void;
  todosV2: boolean;
  boardOn: boolean;
  calendarOn: boolean;
  todos: Todo[];
  todosLoaded: boolean;
  todosError: string | null;
  repositoryManager: string;
  model: ReturnType<typeof useTodoList>;
  projection: ReturnType<typeof useTodoProjection>;
  showView: (next: "list" | "board" | "calendar") => void;
  openNew: () => void;
  conversationScoped?: boolean;
}) {
  const { headerNeedsYouCount, jumpToNeedsYou } = model;
  const { serverBoard, directionTree, leaderTitles } = projection;
  const hasTreeDirections = groupsByDirection(directionTree);
  const directionMenu = useMenu();
  const labsMenu = useMenu();

  return (
    <header className="flex h-14 shrink-0 items-center justify-between gap-2 border-b border-line bg-surface px-3 sm:px-4">
      <div className="flex min-w-0 items-center gap-2">
        {onToggleSidebar && <IconButton icon="sidebar" label={t("agents-agentsview.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
        <div className={cx("flex min-w-0 gap-2", todosV2 ? "items-center" : "items-baseline")}>
          <h1 className="truncate text-[16px] font-semibold whitespace-nowrap text-ink">{t("todos.title")}</h1>
          {/* the counts once the list has its to-dos (audit item 83): not while it loads, nor after an empty failed read */}
          {todosV2 && (!boardOn || serverBoard) && (todosLoaded || todos.length > 0) && !(todos.length === 0 && todosError) && (
            headerNeedsYouCount > 0 ? (
              <button
                type="button"
                data-testid="todos-header-attention"
                data-count={headerNeedsYouCount}
                title={t("todos.v2_header_needs_you_jump")}
                aria-label={`${t("todos.v2_header_needs_you", { count: headerNeedsYouCount })} · ${t("todos.v2_header_needs_you_jump")}`}
                onClick={() => {
                  if (boardOn || calendarOn) showView("list");
                  jumpToNeedsYou();
                }}
                className="touch-hit inline-flex h-6 shrink-0 items-center gap-1.5 rounded-full bg-field px-2.5 text-submeta font-medium whitespace-nowrap text-status-needs-ink tabular-nums shadow-hairline transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent max-sm:hidden"
              >
                <span className="size-1.5 shrink-0 rounded-full bg-status-needs" aria-hidden />
                {t("todos.v2_header_needs_you", { count: headerNeedsYouCount })}
              </button>
            ) : null
          )}
        </div>
      </div>
      <div className="flex min-w-0 shrink-0 items-center gap-1.5 sm:gap-2">
        {!conversationScoped && !todosV2 && hasTreeDirections && (
          <IconButton icon="target" label={t("external-sources.direction_details")}
            onClick={directionMenu.open} active={Boolean(directionMenu.anchor)} />
        )}
        {!conversationScoped && !todosV2 && hasTreeDirections && directionMenu.anchor && <Menu anchor={directionMenu.anchor} onClose={directionMenu.close} align="right"
          items={directionTree.directions.filter((direction) => !direction.secretary).map((direction) => ({
            key: direction.id,
            label: direction.name || leaderTitles?.find((row) => row.session_id === direction.id)?.title || t("external-sources.untitled"),
            onSelect: () => navigate({ name: "todos", direction: direction.id, manager: repositoryManager }, false, { fromTodos: true }),
          }))} />}
        {todosV2 && (
          // the experimental-flag link folds into the header's ⋯ menu instead of a permanent badge (#18023)
          <span className="relative shrink-0" data-testid="todos-v2-overflow">
            <IconButton icon="more" label={t("todos.more_options")} onClick={labsMenu.open} active={Boolean(labsMenu.anchor)} />
            {labsMenu.anchor && (
              <Menu
                anchor={labsMenu.anchor}
                onClose={labsMenu.close}
                align="right"
                width={264}
                items={[
                  {
                    key: "labs",
                    label: t("todos.v2_labs_badge"),
                    detail: t("todos.v2_labs_badge_hint"),
                    icon: "sparkles",
                    onSelect: () => navigate(settingsHref("labs", null, false)),
                  },
                ]}
              />
            )}
          </span>
        )}
        {!conversationScoped && <Segmented
          label={t("todos.view_label")}
          value={boardOn ? "board" : calendarOn ? "calendar" : "list"}
          options={todosV2 ? [
            { v: "list", label: t("todos.view_list") },
            { v: "calendar", label: t("todos.view_calendar") },
          ] : [
            { v: "list", label: t("todos.view_list") },
            { v: "calendar", label: t("todos.view_calendar") },
            { v: "board", label: t("todos.view_board") },
          ]}
          onChange={showView}
          compact
        />}
        {/* on a phone the plus alone, so the label never wraps beside the switch */}
        <IconButton icon="plus" label={t("todos.new_todo")} onClick={openNew} className="sm:hidden" />
        <Button tone="secondary" icon="plus" onClick={openNew} className="h-8 text-[12.5px] max-sm:hidden">
          {t("todos.new_todo")}
        </Button>
      </div>
    </header>
  );
}
