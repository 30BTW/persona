// A decision for the owner, answered on its card (#3804, docs/assistant/todos.md "Waiting for the owner"): in the Needs
// you tray as a row, and over an Agent's composer as a raised card in the pending cards' chrome (`dock`, #23243). What it
// is ("Your decision") and its task, the question in two lines, its link and what makes it the owner's call as chips, and
// the options as rows, each with what it leads to (the recommended one first, ringed), then what happens when nobody
// answers. Details shows the rest of the question and the background in place. The answers that are no option — "You
// decide", "This isn't what I asked for", "Tell me the background first" — and options past the fourth are in its ⋯ menu.
// Option answers go through POST /todos/{id}/accept (lib/feed acceptBrief), as the recommendation's OK always did; a
// written answer uses the decision's ask or routed answer on an older hub (DecisionReply).
import { openTask } from "../../lib/handoff";
import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { EvidenceLink } from "./EvidenceLink";
import { DecisionReply, decisionReplyTarget } from "./DecisionReply";
import { acceptBrief, type AskAnswer } from "../../lib/feed";
import { clock } from "../../lib/format";
import { navigate } from "../../lib/router";
import { hubHas, refreshTodos, useStore } from "../../lib/store";
import { askOptions, type AskResponse, type Todo, type TodoAsk } from "../../lib/todos";
import type { TodoDecisionOption } from "../../lib/todo-board-wire";
import { Button, cx, IconButton, Menu, Spinner, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { DisclosureButton } from "../../ui/Disclosure";
import { useClamped } from "../../ui/use-clamped";
import type { MenuItem } from "../../ui/menu-model";
import { RecommendedTag } from "../../ui/RecommendedTag";
import { BriefingMark } from "./BriefingMark";

/** Where answering the round stands: not yet, being sent, or answered (with what the row then says). */
type Answering = { state: "idle" } | { state: "busy"; key: string } | { state: "done"; text: string };

/** A dialog that has the Agent's terminal and kept the answer from it (423 dialog_open, #7343): its first line ("" when the
 *  hub could not read it) and the Agent whose terminal it is, when the hub said. */
type Blocker = { dialog: string; mid?: string; sid?: string };

/** The blocker a failed answer is, or undefined for any other failure. */
export function dialogBlocker(e: unknown): Blocker | undefined {
  if (!(e instanceof ApiError) || e.code !== "dialog_open") return undefined;
  const str = (v: unknown) => (typeof v === "string" && v ? v : undefined);
  return { dialog: str(e.body.dialog) ?? "", mid: str(e.body.machine_id), sid: str(e.body.session_id) };
}

/** The fixed answers in the menu's order. */
const RESPONSES: AskResponse[] = ["decide_yourself", "not_what_i_asked", "explain_first"];

/** The fixed answers this hub takes for the ask; none from a hub that does not know them. */
function askResponses(ask: TodoAsk): AskResponse[] {
  return RESPONSES.filter((r) => ask.responses?.includes(r));
}

const RESPONSE_LABEL: Record<AskResponse, string> = {
  decide_yourself: "assistant-decisionrow.decide_yourself",
  not_what_i_asked: "assistant-decisionrow.not_what_i_asked",
  explain_first: "assistant-decisionrow.explain_first",
};
const RESPONSE_DETAIL: Record<AskResponse, string> = {
  decide_yourself: "assistant-decisionrow.decide_yourself_detail",
  not_what_i_asked: "assistant-decisionrow.not_what_i_asked_detail",
  explain_first: "assistant-decisionrow.explain_first_detail",
};

/** What happens when nobody answers: the recommendation is taken at the deadline, or never; "" when the hub said neither. */
export function defaultLine(ask: Pick<TodoAsk, "default" | "deadline">): string {
  if (ask.default === "never") return t("assistant-decisionrow.default_never");
  const at = ask.default === "taken" ? clock(ask.deadline) : "";
  return at ? t("assistant-decisionrow.default_at", { time: at }) : "";
}

/** Options shown as rows; any more go into the ⋯ menu (task_review sends at most four). */
const OPTION_ROWS = 4;

export function DecisionRow({ todo, ask, rowKey, admission, onBusyChange, onAnswered, blocked = false, footer, hideTitle = false, hideBriefingMark = false, dock = false }: { todo: Pick<Todo, "id" | "title" | "origin" | "manager" | "view">; ask: TodoAsk; rowKey?: string; admission?: { current: boolean }; onBusyChange?: (busy: boolean) => void; onAnswered?: () => void; blocked?: boolean; footer?: ReactNode; hideTitle?: boolean; hideBriefingMark?: boolean; /** Over an Agent's composer: a raised card, as the pending cards there, instead of the tray's row. */ dock?: boolean }) {
  const options = askOptions(ask);
  const responses = askResponses(ask);
  const [answering, setAnswering] = useState<Answering>({ state: "idle" });
  const [replyBusyRound, setReplyBusyRound] = useState<string | null>(null);
  const [replyUncertainRound, setReplyUncertainRound] = useState<string | null>(null);
  const [replyActive, setReplyActive] = useState(false);
  const [pointerInActions, setPointerInActions] = useState(false);
  const holdingPointer = useRef(false);
  const releaseFrame = useRef<number | null>(null);
  const clearPointerHold = useRef<() => void>(() => {});
  const [replyDoneRound, setReplyDoneRound] = useState<string | null>(null);
  const replyBusy = replyBusyRound === ask.asked_at;
  const replyUncertain = replyUncertainRound === ask.asked_at;
  const replyDone = replyDoneRound === ask.asked_at;
  const [blocker, setBlocker] = useState<Blocker>();
  const replyId = useId();
  const todoAsks = useStore((s) => hubHas(s.features, "todo_asks"));
  const replyTarget = decisionReplyTarget(todo, ask, todoAsks);
  // Admit one answer synchronously, before React disables the other buttons.
  const ownAdmission = useRef(false);
  const admitted = admission ?? ownAdmission;
  const menu = useMenu();
  const fit = Math.min(options.length, OPTION_ROWS);
  const busy = answering.state === "busy";
  const disabled = busy || blocked || replyBusy || replyUncertain;
  const open = () => openTask(todo.id);

  // Hold sticky off while a pointer press started inside the unstuck action area so textarea blur on mousedown
  // never jumps sibling buttons away before mouseup/click completes.
  const holdStickyDuringPointer = () => {
    if (!footer || (!replyActive && !holdingPointer.current)) return;
    if (releaseFrame.current !== null) {
      cancelAnimationFrame(releaseFrame.current);
      releaseFrame.current = null;
    }
    if (holdingPointer.current) return;
    holdingPointer.current = true;
    setPointerInActions(true);
    const scheduleRelease = () => {
      if (releaseFrame.current !== null) return;
      releaseFrame.current = requestAnimationFrame(() => {
        clearPointerHold.current();
        setPointerInActions(false);
      });
    };
    const detach = () => {
      window.removeEventListener("pointerup", scheduleRelease, true);
      window.removeEventListener("pointercancel", scheduleRelease, true);
      window.removeEventListener("mouseup", scheduleRelease, true);
      window.removeEventListener("blur", scheduleRelease);
      if (releaseFrame.current !== null) {
        cancelAnimationFrame(releaseFrame.current);
        releaseFrame.current = null;
      }
      holdingPointer.current = false;
    };
    clearPointerHold.current = detach;
    window.addEventListener("pointerup", scheduleRelease, true);
    window.addEventListener("pointercancel", scheduleRelease, true);
    window.addEventListener("mouseup", scheduleRelease, true);
    window.addEventListener("blur", scheduleRelease);
  };
  useEffect(() => () => clearPointerHold.current(), []);

  const answer = (key: string, body: AskAnswer, done: string) => {
    if (disabled || admitted.current || answering.state !== "idle") return;
    admitted.current = true;
    onBusyChange?.(true);
    setAnswering({ state: "busy", key });
    setBlocker(undefined);
    acceptBrief(todo.id, ask.asked_at, body).then(
      (res) => {
        setAnswering({ state: "done", text: res === "handled" ? t("assistant-brief.handled") : res === "recorded" ? t("assistant-brief.recorded_not_delivered") : done });
        onAnswered?.();
        if (res === "handled") void refreshTodos(); // acceptBrief reads them again only when the hub took it
      },
      (e) => {
        admitted.current = false;
        onBusyChange?.(false);
        setAnswering({ state: "idle" });
        // a dialog in the Agent's terminal: said on the card, where the button was pressed, with the way to it
        const b = dialogBlocker(e);
        if (b) setBlocker(b);
        else toast(t("assistant-decisionrow.failed", { error: errorText(e) }), "error");
      },
    );
  };
  // A step that cannot be undone, or that other people will see, takes two presses: the first arms the option.
  const twoStep = ask.why_owner === "irreversible" || ask.why_owner === "visible_to_others";
  const [armed, setArmed] = useState<number | null>(null);
  const terminal = ask.resume_terminal;
  const openTerminal = () => {
    if (terminal) navigate({ name: "session", mid: terminal.machine_id, sid: terminal.session_id, view: "term" });
  };
  const choose = (o: TodoDecisionOption, i: number) => {
    if (terminal && ask.terminal_option === o.label) {
      openTerminal();
      return;
    }
    if (twoStep && armed !== i) {
      setArmed(i);
      return;
    }
    answer(`option:${i}`, { option: o.label }, t("assistant-decisionrow.chosen", { option: o.label }));
  };
  const respond = (r: AskResponse) => answer(`response:${r}`, { response: r }, t("assistant-decisionrow.responded"));

  const items: MenuItem[] = [
    ...options.slice(fit).map((o, i): MenuItem => ({ key: `option:${fit + i}`, label: armed === fit + i ? t("assistant-decisionrow.confirm", { option: o.label }) : o.label, detail: o.leads_to, onSelect: () => choose(o, fit + i) })),
    ...responses.map((r, i): MenuItem => ({ key: `response:${r}`, label: t(RESPONSE_LABEL[r]), detail: t(RESPONSE_DETAIL[r]), divider: i === 0 && fit < options.length, onSelect: () => respond(r) })),
  ];
  const fallback = defaultLine(ask);
  const question = ask.question || ask.verdict;
  const [expanded, setExpanded] = useState(false);
  useLayoutEffect(() => {
    setExpanded(false);
  }, [todo.id, ask.asked_at]);
  const questionClamp = useClamped<HTMLParagraphElement>(expanded, "y", question);
  const canExpand = expanded || questionClamp.cut || Boolean(ask.background);
  // what makes it the owner's call, in the decision queue's words (todos.decision_queue_*)
  const mark = ask.why_owner === "irreversible" ? t("assistant-decisionrow.irreversible") : ask.why_owner === "visible_to_others" ? t("assistant-decisionrow.visible_to_others") : "";

  return (
    <div data-needs-row={rowKey} data-decision-row={ask.why_owner || ""} className={cx("flex min-w-0 flex-col gap-1.5 px-3 py-2.5", dock ? "rounded-card bg-surface shadow-card" : "rounded-control bg-field")}>
      {!hideTitle && (
        <div className="flex min-w-0 items-center gap-1.5 text-label text-ink-2">
          <span className="flex shrink-0 items-center gap-1 font-semibold text-status-needs-ink">
            <Icon name="hand" size={13} className="shrink-0" />
            {t("assistant-tasks.review_needs_user")}
          </span>
          <span aria-hidden className="shrink-0 text-ink-3">·</span>
          <button type="button" onClick={open} className="block min-w-0 flex-1 truncate text-left hover:underline" title={t("assistant-brief.open_row", { title: todo.title })}>
            {todo.title}
          </button>
        </div>
      )}
      <p ref={questionClamp.ref} data-decision-question className={`text-card-title leading-snug font-semibold select-text whitespace-pre-wrap [overflow-wrap:anywhere]${expanded ? "" : " line-clamp-2"}`}>
        {question}
      </p>
      {expanded && ask.background && (
        <p data-decision-background className="text-label leading-snug whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]">
          {ask.background}
        </p>
      )}
      {(ask.link || mark || canExpand) && (
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
          <EvidenceLink link={ask.link} todoId={todo.id} chip={dock ? "field" : "surface"} />
          {mark && (
            <span data-decision-mark={ask.why_owner} className="inline-flex shrink-0 items-center gap-1 rounded-full bg-orange-tint px-2 py-0.5 text-label font-medium text-orange">
              <Icon name={ask.why_owner === "irreversible" ? "warning" : "users"} size={12} className="shrink-0" />
              {mark}
            </span>
          )}
          {canExpand && (
            // the one fold (ui/Disclosure): "Details", "Hide details" once open
            <DisclosureButton kind="details" open={expanded} onToggle={() => setExpanded((v) => !v)} testId="decision-expand" className="shrink-0" />
          )}
        </div>
      )}
      {/* held for the briefing (#5803): nothing was pushed for it, which is why it did not ring */}
      {!hideBriefingMark && ask.for_briefing && answering.state !== "done" && !replyDone && <BriefingMark />}
      {ask.response && answering.state !== "done" && !replyDone && (
        <p data-decision-response={ask.response} className="truncate text-label text-ink-2">
          {t("assistant-decisionrow.responded")}
        </p>
      )}
      {terminal && !ask.terminal_option && answering.state === "idle" && !replyDone && (
        <Button tone="secondary" onClick={openTerminal}>{t("assistant-decisionrow.open_terminal")}</Button>
      )}
      {blocker && answering.state === "idle" && !replyDone && (
        <div data-decision-blocked role="alert" className="flex min-w-0 items-center gap-2 rounded-control bg-orange-tint px-2.5 py-1.5 text-label text-orange">
          <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
            {blocker.dialog ? t("assistant-decisionrow.dialog_open", { dialog: blocker.dialog }) : t("assistant-decisionrow.dialog_open_unnamed")}
          </span>
          {blocker.mid && blocker.sid && (
            <Button tone="secondary" onClick={() => navigate({ name: "session", mid: blocker.mid!, sid: blocker.sid!, view: "term" })} className="shrink-0">
              {t("assistant-decisionrow.open_terminal")}
            </Button>
          )}
        </div>
      )}
      <div
        onPointerDownCapture={holdStickyDuringPointer}
        onMouseDownCapture={holdStickyDuringPointer}
        className={cx("flex min-w-0 flex-col gap-1.5", Boolean(footer) && !replyActive && !pointerInActions && cx("sticky -bottom-2.5", dock ? "bg-surface" : "bg-field"))}
      >
      {answering.state === "done" ? (
        <p data-decision-done className="truncate text-label text-ink-2" title={answering.text}>
          {answering.text}
        </p>
      ) : (
        <>
          {!replyDone && options.length > 0 && (
            <ul className="flex min-w-0 flex-col gap-1.5 pt-0.5">
              {options.slice(0, fit).map((o, i) => {
                const isArmed = armed === i;
                return (
                  <li key={i} className="flex min-w-0">
                    <button
                      type="button"
                      disabled={disabled}
                      title={i === 0 ? t("assistant-decisionrow.choose_recommended", { option: o.label, title: todo.title }) : t("assistant-decisionrow.choose", { option: o.label, title: todo.title })}
                      onClick={() => choose(o, i)}
                      className={cx(
                        "flex min-h-11 w-full min-w-0 items-center gap-2.5 rounded-control px-3 py-1.5 text-left transition-colors disabled:opacity-45",
                        isArmed ? "bg-ink text-surface" : cx(dock ? "bg-field" : "bg-surface", "enabled:hover:bg-hover", i === 0 && "ring-2 ring-inset ring-status-needs"),
                      )}
                    >
                      {/* the effect sits beside the label when the whole sentence fits there, else it moves to the next line whole;
                          never cut: seeing what an option does before pressing it is the point of the row (#23243) */}
                      <span className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-2.5">
                        <span className="shrink-0 text-meta font-semibold whitespace-nowrap">
                          <span data-decision-option={i} data-decision-armed={isArmed ? "" : undefined}>
                            {isArmed ? t("assistant-decisionrow.confirm", { option: o.label }) : o.label}
                          </span>
                          {i === 0 && !isArmed && <RecommendedTag />}
                        </span>
                        {o.leads_to && (
                          <span data-decision-leads className={cx("min-w-0 grow text-label [overflow-wrap:anywhere]", isArmed ? "opacity-80" : "text-ink-2")}>
                            {o.leads_to}
                          </span>
                        )}
                      </span>
                      {/* a press answers: no "›" (that opens something elsewhere); the armed second press shows that it sends */}
                      {busy && answering.key === `option:${i}` ? <Spinner /> : isArmed && <Icon name="up" size={14} className="shrink-0" />}
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
          {replyTarget && (
            <DecisionReply
              key={`${todo.id}:${ask.asked_at}`}
              id={replyId}
              todo={todo}
              ask={ask}
              target={replyTarget}
              admission={admitted}
              disabled={busy || (blocked && !replyBusy)}
              onBusyChange={(next) => {
                setReplyBusyRound((prev) => (next ? ask.asked_at : prev === ask.asked_at ? null : prev));
                onBusyChange?.(next);
              }}
              onUncertainChange={(next) =>
                setReplyUncertainRound((prev) => (next ? ask.asked_at : prev === ask.asked_at ? null : prev))
              }
              onActiveChange={setReplyActive}
              onFocus={() => setBlocker(undefined)}
              onAnswered={() => {
                setReplyDoneRound(ask.asked_at);
                onAnswered?.();
              }}
            />
          )}
          {!replyDone && (fallback || ask.cost_of_waiting || items.length > 0) && (
            <div className="flex min-w-0 items-center gap-2">
              <p className="flex min-w-0 flex-1 items-center gap-1 text-label text-ink-2 [overflow-wrap:anywhere]">
                {(fallback || ask.cost_of_waiting) && <Icon name="clock" size={12} className="shrink-0 text-ink-3" />}
                <span className="min-w-0">
                  {fallback && <span data-decision-default={ask.default}>{fallback}</span>}
                  {fallback && ask.cost_of_waiting ? t("assistant-decisionrow.separator") : ""}
                  {ask.cost_of_waiting && <span data-decision-cost>{t("assistant-decisionrow.cost", { cost: ask.cost_of_waiting })}</span>}
                </span>
              </p>
              {items.length > 0 && (
                <IconButton icon="more" label={t("assistant-decisionrow.more")} onClick={menu.open} active={Boolean(menu.anchor)} disabled={disabled} size={32} />
              )}
            </div>
          )}
        </>
      )}
      {footer}
      </div>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} side="top" align="right" width={264} items={items} />}
    </div>
  );
}
