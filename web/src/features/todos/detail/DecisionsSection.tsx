import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { clock } from "../../../lib/format";
import { decisionSourceLabel } from "../../../lib/todo-decision-label";
import { isLegacySpacesRouteError, makeSessionLookup, type Todo, type TodoDecision } from "../../../lib/todos";
import { DECISIONS_FIRST, fetchTodoDecisions, setDecisionSupersedes, shownDecisions, supersedeCandidates, type DecisionsView } from "../../tasks/todo-history";
import { Button, cx, IconButton, Menu, Spinner, toast, useMenu } from "../../../ui/atoms";
import { FoldAllButton } from "../../../ui/FoldAllButton";
import { SESSION_LIST_STYLE } from "../../../ui/list-metrics";

import { DecisionDialog } from "../dialogs/TodoActionDialogs";
import { DetailAuditDisclosure } from "./TodoDetailAudit";

/**
 * Decisions: the calls made on this todo, in effect first-to-last; "Revise" writes a new one that replaces it, "full history" shows
 * the replaced ones struck through. Refetched whenever the todo changes (the hub bumps it when a decision is written,
 * also from an answered card). Hidden on a hub without decisions (404 on the route).
 * Only the first five show at first, with Show all under them; the header's fold-all button folds the list away and
 * opens it whole (#6447, `shownDecisions`). Nothing is stored: each to-do opens with the first five, and one just
 * recorded or revised shows the whole list so it is in view.
 * With `emptyAs` (the classic page, D-6), a to-do with none draws no section: `emptyAs` gets Add decision's action (its
 * "+" chip) once the hub has answered, and the section is drawn as above from the first one on.
 */
export function DecisionsSection({
  todo,
  lookup,
  defaultCollapsed = false,
  emptyAs,
}: {
  todo: Todo;
  lookup: ReturnType<typeof makeSessionLookup>;
  defaultCollapsed?: boolean;
  emptyAs?: (add: () => void) => ReactNode;
}) {
  const [all, setAll] = useState<TodoDecision[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState("");
  const [unsupported, setUnsupported] = useState(false);
  const [showAll, setShowAll] = useState(false);
  const [view, setView] = useState<DecisionsView>("first");
  const [expanded, setExpanded] = useState(!defaultCollapsed);
  const [form, setForm] = useState<{ supersedes?: TodoDecision } | null>(null);
  const [linking, setLinking] = useState<TodoDecision | null>(null);
  const menu = useMenu();
  // Only the newest load lands: a slow earlier one must not put back an older list.
  const loads = useRef(0);

  const load = useCallback(async () => {
    const n = ++loads.current;
    setLoading(true);
    try {
      const list = await fetchTodoDecisions(todo.id);
      if (n !== loads.current) return;
      setAll(list);
      setFailed("");
      setUnsupported(false);
    } catch (e) {
      if (n !== loads.current) return;
      if (isLegacySpacesRouteError(e)) setUnsupported(true); // a hub from before decisions: no route
      else setFailed(errorText(e));
    } finally {
      if (n === loads.current) setLoading(false);
    }
  }, [todo.id]);

  useEffect(() => {
    loads.current++;
    setAll(null);
    setLoading(false);
    setFailed("");
    setShowAll(false);
    setView("first");
    setExpanded(!defaultCollapsed);
    setForm(null);
  }, [todo.id, defaultCollapsed]);

  // Under todos_v2 (defaultCollapsed), fetch /decisions?all=1 lazily on expand like TodoCausalTraceSection (#18345).
  useEffect(() => {
    if (defaultCollapsed && !expanded) return;
    void load();
  }, [load, todo.updated_at, defaultCollapsed, expanded]);

  if (unsupported) return null;
  const effective = (all ?? []).filter((d) => !d.superseded_by);
  const replaced = (all ?? []).length - effective.length;
  const listed = showAll ? (all ?? []) : effective;
  const shown = shownDecisions(listed, view);
  const folded = view === "folded" && listed.length > 0;
  const byId = new Map((all ?? []).map((d) => [d.id, d]));

  const markSupersedes = async (d: TodoDecision, old: string) => {
    try {
      await setDecisionSupersedes(todo.id, d.id, old);
      await load();
      toast(old ? t("todos.marked_superseded") : t("todos.unmarked_superseded"), "ok");
    } catch (e) {
      toast(t("todos.action_failed", { error: errorText(e) }), "error");
    }
  };

  const listContent = (
    <>
      {loading && all === null && defaultCollapsed ? (
        <div data-testid="todo-decisions-loading" className="flex items-center gap-2 py-2 text-submeta text-ink-3">
          <Spinner size={12} />
          <span>{t("todos.decisions_loading")}</span>
        </div>
      ) : failed && all === null ? (
        <div className="flex items-center justify-between gap-3 rounded-control border border-dashed border-line p-4 text-[12.5px] text-ink-3">
          <span className="min-w-0 truncate">{t("todos.decisions_failed", { error: failed })}</span>
          <Button tone="quiet" className="shrink-0 whitespace-nowrap px-2 py-1 text-[12px]" onClick={() => void load()}>
            {t("todos.retry")}
          </Button>
        </div>
      ) : all === null || (!defaultCollapsed && folded) ? null : shown.length === 0 ? (
        <div className="rounded-control border border-dashed border-line p-4 text-[12.5px] leading-[1.6] text-ink-3">
          {t("todos.decisions_empty")}
        </div>
      ) : (
        <ol className="flex flex-col gap-2">
          {shown.map((d) => {
            const off = Boolean(d.superseded_by);
            const replaces = d.supersedes_id ? byId.get(d.supersedes_id) : undefined;
            const candidates = supersedeCandidates(d, all ?? []);
            return (
              <li
                key={d.id}
                className={cx("rounded-control border border-line p-3", off ? "bg-hover/40" : "bg-canvas")}
              >
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0 flex-1">
                    <div className={cx("text-[13.5px] font-semibold", off ? "text-ink-3 line-through" : "text-ink")}>{d.question}</div>
                    <div className={cx("mt-1 text-[13px] whitespace-pre-wrap", off ? "text-ink-3 line-through" : "text-ink")}>
                      <span className="text-ink-3">{t("todos.chose")}</span>
                      {d.choice}
                    </div>
                    {d.reason && (
                      <div className={cx("mt-0.5 text-[12.5px] whitespace-pre-wrap text-ink-2", off && "line-through")}>
                        <span className="text-ink-3">{t("todos.reason")}</span>
                        {d.reason}
                      </div>
                    )}
                    <div className="mt-1.5 flex flex-wrap items-center gap-x-1.5 text-[11.5px] text-ink-3">
                      <span>{clock(d.phase_completed_at ?? d.created_at)}</span>
                      <span>·</span>
                      <span>{decisionSourceLabel(d, todo, lookup)}</span>
                      {off && (
                        <>
                          <span>·</span>
                          <span>{t("todos.superseded")}</span>
                        </>
                      )}
                      {!off && replaces && (
                        <>
                          <span>·</span>
                          <span className="truncate">{t("todos.supersedes", { choice: replaces.choice })}</span>
                        </>
                      )}
                    </div>
                  </div>
                  {!off && (
                    <div className="flex shrink-0 items-center gap-0.5">
                      <Button tone="quiet" className="whitespace-nowrap px-2 py-1 text-[12px]" onClick={() => setForm({ supersedes: d })}>
                        {t("todos.supersede")}
                      </Button>
                      {(candidates.length > 0 || d.supersedes_id) && (
                        <IconButton
                          icon="more"
                          label={t("todos.more")}
                          size={26}
                          active={linking?.id === d.id && Boolean(menu.anchor)}
                          onClick={(e) => {
                            setLinking(d);
                            menu.open(e);
                          }}
                        />
                      )}
                    </div>
                  )}
                </div>
              </li>
            );
          })}
        </ol>
      )}
      {(!folded || defaultCollapsed) && listed.length > DECISIONS_FIRST && (
        <Button tone="quiet" testId="todo-decisions-more" expanded={view === "all"} className="mt-1.5 whitespace-nowrap px-2 py-1 text-xs" onClick={() => setView(view === "first" ? "all" : "first")}>
          {view === "first" ? t("todos.decisions_show_all", { count: listed.length }) : t("todos.decisions_show_first", { count: DECISIONS_FIRST })}
        </Button>
      )}
    </>
  );

  const overlays = (
    <>
      {menu.anchor && linking && (
        <Menu
          anchor={menu.anchor}
          onClose={menu.close}
          align="right"
          width={260}
          items={[
            ...supersedeCandidates(linking, all ?? []).map((c) => ({
              key: c.id,
              label: t("todos.supersedes_pair", { question: c.question, choice: c.choice }),
              onSelect: () => void markSupersedes(linking, c.id),
            })),
            ...(linking.supersedes_id
              ? [{ key: "undo", label: t("todos.undo_supersede"), divider: true, onSelect: () => void markSupersedes(linking, "") }]
              : []),
          ]}
        />
      )}

      <DecisionDialog
        open={form !== null}
        todoId={todo.id}
        supersedes={form?.supersedes}
        onClose={() => setForm(null)}
        onSaved={async () => {
          // the one just recorded or revised is last: show them all so it is in view
          setExpanded(true);
          setView("all");
          await load();
        }}
      />
    </>
  );

  if (emptyAs && !defaultCollapsed && !failed && (all === null || all.length === 0)) {
    return (
      <>
        {all !== null && emptyAs(() => setForm({}))}
        {overlays}
      </>
    );
  }

  if (defaultCollapsed) {
    return (
      <>
        <DetailAuditDisclosure
          testId="todo-decisions"
          toggleTestId="todo-decisions-toggle"
          title={t("todos.decisions_title")}
          count={all !== null ? effective.length : undefined}
          expanded={expanded}
          onToggle={() => setExpanded((v) => !v)}
          right={
            <>
              {replaced > 0 && expanded && (
                <Button tone="quiet" size="sm" className="h-6 px-2 text-submeta whitespace-nowrap" onClick={() => setShowAll((v) => !v)}>
                  {showAll ? t("todos.show_effective") : t("todos.show_history", { count: replaced })}
                </Button>
              )}
              <Button tone="quiet" size="sm" icon="plus" className="h-6 px-2 text-submeta whitespace-nowrap" onClick={() => setForm({})}>
                {t("todos.add_decision")}
              </Button>
            </>
          }
        >
          {listContent}
        </DetailAuditDisclosure>
        {overlays}
      </>
    );
  }

  return (
    <div className="mt-6" data-testid="todo-decisions">
      <div className="relative mb-2 flex items-center justify-between gap-3">
        <span className="text-[11.5px] font-medium tracking-[0.04em] text-ink-3 uppercase">{t("todos.decisions_section", { count: effective.length })}</span>
        <div className="flex shrink-0 items-center gap-1">
          {replaced > 0 && !folded && (
            <Button tone="quiet" className="whitespace-nowrap px-2 py-1 text-[12px]" onClick={() => setShowAll((v) => !v)}>
              {showAll ? t("todos.show_effective") : t("todos.show_history", { count: replaced })}
            </Button>
          )}
          <Button tone="quiet" icon="plus" className="whitespace-nowrap px-2 py-1 text-[12px]" onClick={() => setForm({})}>
            {t("todos.add_decision")}
          </Button>
          {/* the Agents title row's fold-all button and meaning: Collapse all while any is shown, Expand all once folded */}
          {all !== null && listed.length > 0 && (
            <FoldAllButton
              label={folded ? t("todos.decisions_expand") : t("todos.decisions_fold")}
              expand={folded}
              onClick={() => setView(folded ? "all" : "folded")}
              className={SESSION_LIST_STYLE.foldButton}
              testId="todo-decisions-fold"
            />
          )}
        </div>
      </div>

      {listContent}
      {overlays}
    </div>
  );
}
