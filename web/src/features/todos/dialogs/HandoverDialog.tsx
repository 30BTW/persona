import { useEffect, useId, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { api, credentialOwner, enc, errorText } from "../../../lib/api";
import { conversationPage } from "../../../lib/conversation-page";
import { directionLabel, useDirectionNames } from "../../../lib/direction-names";
import { currentHosts } from "../../../lib/engines";
import { mainConversationMachine } from "../../../lib/feed-cache";
import { activityOf, sessionCan, uuid } from "../../../lib/format";
import { openFromPage } from "../../../lib/handoff";
import { initialLauncher, launcherBlock, usableFirst } from "../../../lib/launcher-health";
import { defaultLabel, inlineTextStart, machineLaunchers, matches, type LauncherDefault } from "../../../lib/launcher-models";
import { launchAgent } from "../../../lib/new-agent";
import { adoptConversation, askPersonaOf, entryReason, outboxEntry, queueToSession } from "../../../lib/outbox";
import { providerLabel } from "../../../lib/provider-names";
import { navigate } from "../../../lib/router";
import { composing } from "../../../lib/send-history";
import { useFullAgentSessions } from "../../../lib/sessions";
import { refresh, refreshAssistant, refreshTodos, useStore } from "../../../lib/store";
import { byTime } from "../../../lib/times";
import { formatTodoContext, type TodoContextKind } from "../../../lib/todo-details";
import { updateTodo, type Todo, type TodoDecision } from "../../../lib/todos";
import { fetchTodoDecisions } from "../detail/todo-history";
import type { Launcher, Machine, Session } from "../../../lib/types";
import { useMedia } from "../../../lib/viewport";
import { Button, cx, Dialog, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { SHEET_QUERY } from "../../../ui/overlay";
import { SearchField } from "../../../ui/SearchField";
import { StatusMark } from "../../../ui/StatusMark";
import { settingsHref } from "../../../lib/settings-href";
import { todoWithDetail, useTodoDetail } from "../todo-reads";
import { spaceLabel } from "../../../lib/space-name";

const agentKey = (s: Pick<Session, "machine_id" | "session_id">) => `${s.machine_id}/${s.session_id}`;

/** An Existing agent row's name: its title, else its folder. */
const agentTitle = (s: Session) => s.title || s.cwd || t("todos.unnamed");

type PersonaTarget =
  | { key: "main"; kind: "main"; label: string; session?: Session; machineId?: string }
  | { key: string; kind: "direction"; label: string; session: Session; machineId: string };

function buildPersonaTodoContext(todo: Todo, decisions: readonly TodoDecision[]): string {
  const parts: string[] = [`todo_id: ${todo.id}`];
  const notes = todo.notes?.trim();
  if (notes) parts.push(notes);
  const activeDecisions = decisions.filter((d) => !d.superseded_by);
  if (activeDecisions.length > 0) {
    const lines = activeDecisions.map((d) => {
      const head = [d.question?.trim(), d.choice?.trim()].filter(Boolean).join(" → ");
      return d.reason?.trim() ? `- ${head} (${d.reason.trim()})` : `- ${head}`;
    }).filter((line) => line !== "- ");
    if (lines.length > 0) parts.push(`Active decisions:\n${lines.join("\n")}`);
  }
  const linked: string[] = [];
  if (todo.project?.trim()) linked.push(`project: ${todo.project.trim()}`);
  if (todo.effective_direction_name?.trim()) linked.push(`direction: ${todo.effective_direction_name.trim()}`);
  const activeAgents = (todo.agents ?? []).filter((a) => !a.released_at);
  if (activeAgents.length > 0) {
    const names = activeAgents.map((a) => a.title?.trim() || `${a.machine_id}/${a.session_id}`);
    linked.push(`linked agents: ${names.join(", ")}`);
  }
  if (linked.length > 0) parts.push(`Context: ${linked.join(" · ")}`);
  return parts.join("\n\n");
}

function formatPersonaTodoHandoff(todo: Todo, decisions: readonly TodoDecision[], prompt: string, kind: TodoContextKind): string {
  const context = formatTodoContext(todo.title, buildPersonaTodoContext(todo, decisions), kind);
  return [context, prompt.trim()].filter(Boolean).join("\n\n");
}

export type HandoverDialogProps = {
  open: boolean;
  todo: Todo;
  machines: Machine[];
  onClose: () => void;
  /** What the item is called where it is handed over (#24893): "task" from the Tasks page; a to-do otherwise. */
  kind?: TodoContextKind;
};

export function HandoverDialog({
  open,
  todo,
  machines,
  onClose,
  initialMachine,
  kind = "todo",
}: HandoverDialogProps & { initialMachine: string }) {
  const detail = useTodoDetail(open ? todo.id : undefined, todo.manager);
  const assistant = useStore((s) => s.assistant);
  const [tab, setTab] = useState<"persona" | "new" | "existing">(() => (assistant ? "persona" : "new"));
  const [prompt, setPrompt] = useState("");
  const [busy, setBusy] = useState(false);
  const mountedRef = useRef(true);
  const sessionGenRef = useRef(0);
  const inFlightGenRef = useRef(-1);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      sessionGenRef.current += 1;
      inFlightGenRef.current = -1;
    };
  }, []);
  useEffect(() => {
    sessionGenRef.current += 1;
    inFlightGenRef.current = -1;
    setBusy(false);
  }, [open, todo.id, todo.manager]);
  const phone = useMedia(SHEET_QUERY);
  const pickLabel = useId();
  const personaPickLabel = useId();

  // For "persona": Main chat (default) + pinned Direction leader conversations.
  const leadersKey = useMemo(() => {
    if (!open || !assistant?.leaders?.length) return "";
    const byId = new Map((assistant.conversations ?? []).map((c) => [c.session_id, c]));
    return assistant.leaders
      .filter((id) => {
        if (!id || id === assistant.main) return false;
        const conv = byId.get(id);
        return Boolean(conv && !conv.archived && !conv.space && sessionCan(conv, "send"));
      })
      .map((id) => `${id}\u0000${byId.get(id)?.title ?? ""}`)
      .join("\u0001");
  }, [open, assistant?.leaders, assistant?.conversations, assistant?.main]);
  const directionNames = useDirectionNames(leadersKey);

  const personaTargets = useMemo<PersonaTarget[]>(() => {
    const convs = assistant?.conversations ?? [];
    const mainSession = assistant?.main ? convs.find((c) => c.session_id === assistant.main) : undefined;
    const mainMid = mainConversationMachine(assistant);
    const list: PersonaTarget[] = [
      {
        key: "main",
        kind: "main",
        label: t("todos.target_main_chat"),
        session: mainSession,
        machineId: mainMid,
      },
    ];
    const byId = new Map(convs.map((c) => [c.session_id, c]));
    const seen = new Set<string>(assistant?.main ? [assistant.main] : []);
    for (const id of assistant?.leaders ?? []) {
      if (!id || seen.has(id)) continue;
      const conv = byId.get(id);
      if (!conv || conv.archived || conv.space || !sessionCan(conv, "send")) continue;
      const machineId = conv.machine_id || assistant?.machine_id || "";
      if (!machineId) continue;
      seen.add(id);
      list.push({
        key: `direction:${id}`,
        kind: "direction",
        label: directionLabel(directionNames, id, conv.title || t("todos.unnamed")),
        session: conv,
        machineId,
      });
    }
    return list;
  }, [assistant, directionNames]);
  const [selectedPersonaKey, setSelectedPersonaKey] = useState("main");

  // For "new":
  const onlineMachines = useMemo(() => machines.filter((m) => m.online), [machines]);
  const [mid, setMid] = useState(initialMachine);
  const machine = onlineMachines.find((m) => m.id === mid);
  const [cwd, setCwd] = useState("");
  const [launchers, setLaunchers] = useState<Launcher[]>([]);
  const [launchersOf, setLaunchersOf] = useState("");
  // What Model settings › Agents runs on this computer, as the hub says (null: no launcher default); undefined until the list
  // is in, and from an older hub, which has no default to follow.
  const [hubDefault, setHubDefault] = useState<LauncherDefault | null | undefined>(undefined);
  // "": the default (the hub resolves it at the start, as New Agent's "Default: …")
  const [launcher, setLauncher] = useState("");

  // For "existing":
  const { sessions: allSessions } = useFullAgentSessions(open);
  const eligibleSessions = useMemo(() => {
    const online = new Set(onlineMachines.map((m) => m.id));
    const linked = new Set((todo.agents ?? []).filter((a) => !a.released_at).map((a) => `${a.machine_id}/${a.session_id}`));
    return allSessions.filter((s) => !s.assistant && online.has(s.machine_id) && sessionCan(s, "send")).sort((a, b) =>
      Number(linked.has(`${b.machine_id}/${b.session_id}`)) - Number(linked.has(`${a.machine_id}/${a.session_id}`))
      || byTime(b.updated_at, a.updated_at)
      || a.machine_id.localeCompare(b.machine_id) || a.session_id.localeCompare(b.session_id));
  }, [allSessions, onlineMachines, todo.agents]);
  const [selectedKey, setSelectedKey] = useState("");
  // The words typed above the rows: every word (any case) in the row's name, workspace, computer or folder, as the meeting's
  // hand-off dialog finds its Agents. Local, so a few hundred live sessions narrow as they are typed.
  const [query, setQuery] = useState("");
  const visibleSessions = useMemo(() => {
    if (!query.trim()) return eligibleSessions;
    const names = new Map(machines.map((m) => [m.id, m.name]));
    return eligibleSessions.filter((s) => matches([agentTitle(s), spaceLabel(s), names.get(s.machine_id), s.machine_id, s.cwd], query));
  }, [eligibleSessions, machines, query]);
  // what Send hands it to: only a row in sight
  const chosenSession = visibleSessions.find((s) => agentKey(s) === selectedKey);

  // The form starts over when the dialog opens. While it is open the lists change with every push of a session or a
  // machine: what is typed stays, and the picked agent / computer changes only once it is gone from its list.
  const wasOpen = useRef(false);
  useEffect(() => {
    const opening = open && !wasOpen.current;
    wasOpen.current = open;
    if (!open) return;
    if (opening) {
      setPrompt("");
      setQuery("");
      setTab(assistant ? "persona" : "new");
    }
    if (!mid || !onlineMachines.some((m) => m.id === mid)) {
      setMid(onlineMachines[0]?.id ?? "");
    }
    // Opening shows every agent, whatever was typed the last time. Words that hide the pick move it to the first match; words
    // that match nothing keep it for when they are cleared, and Send waits for a row in sight.
    const shown = opening ? eligibleSessions : visibleSessions;
    setSelectedKey((key) => {
      if (!opening && shown.some((s) => agentKey(s) === key)) return key;
      if (!opening && shown.length === 0 && eligibleSessions.some((s) => agentKey(s) === key)) return key;
      return shown[0] ? agentKey(shown[0]) : "";
    });
    setSelectedPersonaKey((key) => opening || !personaTargets.some((target) => target.key === key) ? "main" : key);
  }, [open, onlineMachines, eligibleSessions, visibleSessions, personaTargets, assistant]);

  useEffect(() => {
    if (!open) return;
    // another computer's list is not this one's; an empty computer selection clears it
    setLaunchers([]);
    setLaunchersOf("");
    setHubDefault(undefined);
    setLauncher("");
    if (!mid) return;
    const controller = new AbortController();
    const owner = credentialOwner();
    machineLaunchers(mid, { signal: controller.signal })
      .then((r) => {
        if (controller.signal.aborted || owner !== credentialOwner()) return;
        setLaunchersOf(JSON.stringify([mid, owner]));
        const ls = r.launchers ?? [];
        setLaunchers(ls);
        setHubDefault(r.default);
        // the default the user configured, as New Agent starts from it (#4384); an older hub has none: the first this computer
        // can start now, not one its terminal can't run (#1643)
        setLauncher(r.default !== undefined ? "" : initialLauncher(null, ls));
      })
      .catch((e) => { if (!controller.signal.aborted) toast(errorText(e), "error"); });
    return () => controller.abort();
  }, [open, mid]);

  const previewTodo = todoWithDetail(todo, detail);
  const readyTodo = todo.notes !== undefined || (detail.data && !detail.loading && detail.error == null) ? previewTodo : undefined;
  const previewNotes = readyTodo ? readyTodo.notes : previewTodo.notes ?? todo.notes_preview;
  // the default is held to what it runs here
  const pickedBlock = launcherBlock(launchers.find((l) => l.name === (launcher || hubDefault?.provider)));
  const defaultChoice = hubDefault ? defaultLabel(hubDefault, "", launchers) : t("newagent.follow_model_settings");

  // A failed start (#3713) is closed on the hub, which refuses a hand-over to a done to-do (#1856): handing it over reopens
  // it first, only then, so a dialog closed without a choice leaves it as it was.
  const reopenFailed = async () => {
    if (todo.done_at && todo.start_error) await updateTodo(todo.id, { done: false }, todo.manager);
  };

  const submitNew = async () => {
    const gen = sessionGenRef.current;
    if (!readyTodo || !machine || inFlightGenRef.current === gen) return;
    const owner = credentialOwner();
    inFlightGenRef.current = gen;
    setBusy(true);
    let succeeded = false;
    try {
      await reopenFailed();
      if (!mountedRef.current || sessionGenRef.current !== gen || owner !== credentialOwner()) return;
      const fullText = [formatTodoContext(readyTodo.title, readyTodo.notes, kind), prompt.trim()].filter(Boolean).join("\n\n");
      // It only queues the start and opens the new agent's page, which says how it went: no success toast before the hub
      // has answered (#1856).
      const inline = launchersOf === JSON.stringify([mid, credentialOwner()])
        ? inlineTextStart(launchers.find((l) => l.name === (launcher || hubDefault?.provider)), currentHosts(machine).default, fullText, 0)
        : undefined;
      launchAgent({
        machineId: mid,
        cwd: cwd.trim(),
        launcher,
        text: fullText,
        attachments: [],
        todoId: todo.id,
        ...inline,
      });
      succeeded = true;
      onClose();
    } catch (e) {
      if (mountedRef.current && sessionGenRef.current === gen) toast(t("todos.launch_failed", { error: errorText(e) }), "error");
    } finally {
      if (!succeeded) {
        if (inFlightGenRef.current === gen) inFlightGenRef.current = -1;
        if (mountedRef.current && sessionGenRef.current === gen) setBusy(false);
      }
    }
  };

  const submitExisting = async () => {
    const gen = sessionGenRef.current;
    const s = chosenSession;
    if (!readyTodo || !s || inFlightGenRef.current === gen) return;
    const owner = credentialOwner();
    inFlightGenRef.current = gen;
    setBusy(true);
    let succeeded = false;
    try {
      await reopenFailed();
      if (!mountedRef.current || sessionGenRef.current !== gen || owner !== credentialOwner()) return;
      const fullText = [formatTodoContext(readyTodo.title, readyTodo.notes, kind), prompt.trim()].filter(Boolean).join("\n\n");
      const clientMsgId = uuid();
      await api(`/sessions/${enc(s.machine_id)}/${enc(s.session_id)}/messages`, {
        method: "POST",
        json: {
          text: fullText,
          client_msg_id: clientMsgId,
          todo_id: todo.id,
        },
      });
      await refreshTodos();
      await refresh();
      if (!mountedRef.current || sessionGenRef.current !== gen) return;
      succeeded = true;
      toast(t("todos.sent"), "ok");
      onClose();
      openFromPage({ name: "session", mid: s.machine_id, sid: s.session_id });
    } catch (e) {
      if (mountedRef.current && sessionGenRef.current === gen) toast(t("todos.send_failed", { error: errorText(e) }), "error");
    } finally {
      if (!succeeded) {
        if (inFlightGenRef.current === gen) inFlightGenRef.current = -1;
        if (mountedRef.current && sessionGenRef.current === gen) setBusy(false);
      }
    }
  };

  const submitPersona = async () => {
    const gen = sessionGenRef.current;
    const target = personaTargets.find((x) => x.key === selectedPersonaKey) ?? personaTargets[0];
    if (!readyTodo || !target || inFlightGenRef.current === gen) return;
    inFlightGenRef.current = gen;
    setBusy(true);
    let succeeded = false;
    try {
      await reopenFailed();
      if (!mountedRef.current || sessionGenRef.current !== gen) return;
      const decisions = await fetchTodoDecisions(todo.id).catch(() => [] as TodoDecision[]);
      if (!mountedRef.current || sessionGenRef.current !== gen) return;
      const fullText = formatPersonaTodoHandoff(readyTodo, decisions, prompt, kind);
      if (target.kind === "main") {
        if (assistant?.main && target.machineId) {
          adoptConversation(todo.manager, assistant.main, target.machineId);
          const entry = queueToSession(target.machineId, assistant.main, { text: fullText });
          if (!(await entry.sent)) {
            const failed = outboxEntry(target.machineId, assistant.main, entry.id);
            throw new Error((failed && entryReason(failed)) || t("todos.send_failed", { error: "" }));
          }
          if (!mountedRef.current || sessionGenRef.current !== gen) return;
          void refreshAssistant().catch(() => {});
          succeeded = true;
          toast(t("todos.sent_persona", { target: target.label }), "ok");
          onClose();
          openFromPage(conversationPage(assistant.main, target.machineId, todo.manager));
        } else {
          const { sent } = await askPersonaOf(todo.manager, fullText);
          if (!(await sent)) {
            throw new Error(t("todos.send_failed", { error: "" }));
          }
          if (!mountedRef.current || sessionGenRef.current !== gen) return;
          succeeded = true;
          toast(t("todos.sent_persona", { target: target.label }), "ok");
          onClose();
        }
      } else {
        adoptConversation(todo.manager, target.session.session_id, target.machineId);
        const entry = queueToSession(target.machineId, target.session.session_id, { text: fullText });
        if (!(await entry.sent)) {
          const failed = outboxEntry(target.machineId, target.session.session_id, entry.id);
          throw new Error((failed && entryReason(failed)) || t("todos.send_failed", { error: "" }));
        }
        if (!mountedRef.current || sessionGenRef.current !== gen) return;
        void refreshAssistant().catch(() => {});
        succeeded = true;
        toast(t("todos.sent_persona", { target: target.label }), "ok");
        onClose();
        openFromPage(
          conversationPage(
            target.session.session_id,
            target.machineId,
            todo.manager,
            undefined,
            target.machineId !== assistant?.machine_id,
          ),
        );
      }
    } catch (e) {
      if (mountedRef.current && sessionGenRef.current === gen) toast(t("todos.send_failed", { error: errorText(e) }), "error");
    } finally {
      if (!succeeded) {
        if (inFlightGenRef.current === gen) inFlightGenRef.current = -1;
        if (mountedRef.current && sessionGenRef.current === gen) setBusy(false);
      }
    }
  };

  const actions = (
    <>
      <Button tone="secondary" onClick={onClose}>
        {t("common.cancel")}
      </Button>
      {tab === "persona" ? (
        <Button tone="accent" onClick={submitPersona} disabled={!readyTodo || !selectedPersonaKey || busy} busy={busy}>
          {t("todos.send_to_persona")}
        </Button>
      ) : tab === "new" ? (
        <Button tone="accent" onClick={submitNew} disabled={!readyTodo || !machine || busy} busy={busy}>
          {t("todos.launch_and_hand")}
        </Button>
      ) : (
        <Button
          tone="accent"
          onClick={submitExisting}
          disabled={!readyTodo || !chosenSession || busy}
          busy={busy}
        >
          {t("todos.send_and_hand")}
        </Button>
      )}
    </>
  );

  // The arrows move the pick through the Persona target rows, and the focus with it, round from the last to the first.
  const pickPersonaByArrow = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const step = e.key === "ArrowDown" || e.key === "ArrowRight" ? 1 : e.key === "ArrowUp" || e.key === "ArrowLeft" ? -1 : 0;
    if (!step) return;
    e.preventDefault();
    const n = personaTargets.length;
    if (n === 0) return;
    const at = personaTargets.findIndex((target) => target.key === selectedPersonaKey);
    const i = at < 0 ? (step > 0 ? 0 : n - 1) : (at + step + n) % n;
    setSelectedPersonaKey(personaTargets[i].key);
    e.currentTarget.querySelector<HTMLElement>(`[data-persona-choice="${i}"]`)?.focus();
  };

  // The arrows move the pick through the Existing agent rows in sight, and the focus with it, round from the last to the first.
  const pickByArrow = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const step = e.key === "ArrowDown" || e.key === "ArrowRight" ? 1 : e.key === "ArrowUp" || e.key === "ArrowLeft" ? -1 : 0;
    if (!step) return;
    e.preventDefault();
    const n = visibleSessions.length;
    if (n === 0) return;
    const at = visibleSessions.findIndex((s) => agentKey(s) === selectedKey);
    const i = at < 0 ? (step > 0 ? 0 : n - 1) : (at + step + n) % n;
    setSelectedKey(agentKey(visibleSessions[i]));
    e.currentTarget.querySelector<HTMLElement>(`[data-choice="${i}"]`)?.focus();
  };

  // On a phone the buttons are the sheet's footer, above the keyboard as in the other sheets; wide, they end the form.
  return (
    <Dialog open={open} onClose={onClose} title={t("todos.hand_over")} width={520} footer={phone ? actions : undefined}>
      <div className="flex flex-col gap-4">
        {/* Tab Switcher: a finger's height on a touch screen, not touch-hit, whose reach would cover the title's ✕ */}
        <div className="flex rounded-control bg-field p-0.5">
          <button
            type="button"
            onClick={() => setTab("persona")}
            className={cx(
              "flex-1 whitespace-nowrap rounded-chip py-1 text-meta font-medium transition-colors pointer-coarse:min-h-11",
              tab === "persona" ? "bg-surface text-ink shadow-hairline" : "text-ink-3 hover:text-ink-2",
            )}
          >
            {t("todos.tab_persona")}
          </button>
          <button
            type="button"
            onClick={() => setTab("new")}
            className={cx(
              "flex-1 whitespace-nowrap rounded-chip py-1 text-meta font-medium transition-colors pointer-coarse:min-h-11",
              tab === "new" ? "bg-surface text-ink shadow-hairline" : "text-ink-3 hover:text-ink-2",
            )}
          >
            {t("todos.tab_new")}
          </button>
          <button
            type="button"
            onClick={() => setTab("existing")}
            className={cx(
              "flex-1 whitespace-nowrap rounded-chip py-1 text-meta font-medium transition-colors pointer-coarse:min-h-11",
              tab === "existing" ? "bg-surface text-ink shadow-hairline" : "text-ink-3 hover:text-ink-2",
            )}
          >
            {t("todos.tab_existing")}
          </button>
        </div>

        {/* Tab 0: Persona (Main chat & Direction leaders) */}
        {tab === "persona" && (
          <div>
            <label id={personaPickLabel} className="mb-1 block text-label font-medium text-ink-2">{t("todos.pick_persona")}</label>
            <div
              role="radiogroup"
              aria-labelledby={personaPickLabel}
              onKeyDown={pickPersonaByArrow}
              className="max-h-44 overflow-y-auto rounded-control border border-line p-1"
            >
              {personaTargets.map((target, i) => {
                const isSel = target.key === selectedPersonaKey;
                const st = target.session ? activityOf(target.session) : "idle";
                return (
                  <button
                    type="button"
                    role="radio"
                    aria-checked={isSel}
                    tabIndex={isSel || (!selectedPersonaKey && i === 0) ? 0 : -1}
                    data-persona-choice={i}
                    key={target.key}
                    onClick={() => setSelectedPersonaKey(target.key)}
                    className={cx(
                      "flex w-full cursor-pointer items-center justify-between gap-2 rounded px-2.5 py-1.5 text-left text-tree-row transition-colors pointer-coarse:min-h-11",
                      isSel ? "bg-accent-ink text-surface" : "hover:bg-hover text-ink",
                    )}
                    style={{ textRendering: "inherit" }}
                  >
                    <span className="block min-w-0">
                      <span className="flex min-w-0 items-center gap-2">
                        {target.kind === "main" ? (
                          <Icon name="spark" size={13} className={cx("shrink-0", isSel ? "text-surface" : "text-accent")} />
                        ) : (
                          <StatusMark state={st} size="sm" />
                        )}
                        <span className="truncate font-medium">{target.label}</span>
                        <span className={cx("shrink-0 text-submeta", isSel ? "text-surface" : "text-ink-3")}>
                          {target.kind === "main" ? t("todos.target_main_hint") : t("todos.target_direction")}
                        </span>
                      </span>
                    </span>
                    {isSel && <Icon name="check" size={13} stroke={2.5} />}
                  </button>
                );
              })}
            </div>
          </div>
        )}

        {/* Tab 1: New Agent */}
        {tab === "new" && (
          <div className="flex flex-col gap-3">
            <div>
              <label className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.computer")}</label>
              <select
                value={mid}
                onChange={(e) => setMid(e.target.value)}
                className="w-full rounded-control border border-line bg-canvas px-2.5 py-1.5 text-[13px] text-ink outline-none"
              >
                {onlineMachines.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.name}
                  </option>
                ))}
              </select>
            </div>

            <div>
              <label className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.cwd_optional")}</label>
              <input
                type="text"
                placeholder={t("todos.cwd_placeholder")}
                value={cwd}
                onChange={(e) => setCwd(e.target.value)}
                className="w-full rounded-control border border-line bg-canvas px-2.5 py-1.5 text-[13px] text-ink outline-none focus:border-accent"
              />
            </div>

            {(launchers.length > 0 || hubDefault !== undefined) && (
              <div>
                <label className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.launcher")}</label>
                <select
                  data-testid="todo-handoff-launcher"
                  value={launcher}
                  onChange={(e) => setLauncher(e.target.value)}
                  className="w-full rounded-control border border-line bg-canvas px-2.5 py-1.5 text-[13px] text-ink outline-none"
                >
                  {hubDefault !== undefined && <option value="">{defaultChoice}</option>}
                  {usableFirst(launchers).map((l) => {
                    const block = launcherBlock(l);
                    // still a choice (a start that works clears it), with why, after the ones that can start (#1643)
                    return (
                      <option key={l.name} value={l.name}>
                        {block ? `${providerLabel(l)} · ${block.reason}` : providerLabel(l)}
                      </option>
                    );
                  })}
                </select>
                {pickedBlock && (
                  <p data-testid="todo-handoff-blocked" className="mt-1.5 flex min-w-0 items-start gap-1.5 text-[11.5px] leading-snug text-ink-3">
                    <Icon name="warning" size={12} className="mt-px shrink-0 text-orange" />
                    <span className="min-w-0">{pickedBlock.reason}</span>
                  </p>
                )}
                {/* add, hide or restore launchers (#4384): Settings › Model providers, as New Agent's entry */}
                <button
                  type="button"
                  data-testid="todo-handoff-manage-launchers"
                  onClick={() => {
                    onClose();
                    navigate(settingsHref("models", null, false, null, "providers"));
                  }}
                  className="mt-1.5 inline-flex items-center gap-1 text-[11.5px] font-medium whitespace-nowrap text-accent-ink hover:underline"
                >
                  <Icon name="gear" size={11} />
                  {t("newagent.manage_launchers")}
                </button>
              </div>
            )}
          </div>
        )}

        {/* Tab 2: Existing Agent */}
        {tab === "existing" && (
          <div>
            <label id={pickLabel} className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.pick_agent")}</label>
            {/* The words go first, so a long list narrows before it is scrolled; focused on a wide screen, where the tab was
                chosen to find an agent, not on a phone, whose keyboard would cover the rows. */}
            {eligibleSessions.length > 0 && (
              <SearchField
                value={query}
                onChange={setQuery}
                placeholder={t("todos.search_agents")}
                tone="inset"
                className="mb-2"
                autoFocus={!phone}
              />
            )}
            {eligibleSessions.length === 0 ? (
              <div className="py-6 text-center text-[12.5px] text-ink-3">{t("todos.no_live_agents")}</div>
            ) : visibleSessions.length === 0 ? (
              <p role="status" className="rounded-control border border-line py-6 text-center text-tree-row text-ink-3">{t("todos.no_matching_agents")}</p>
            ) : (
              // one radio group: Tab reaches the picked agent, the arrows move the pick
              <div role="radiogroup" aria-labelledby={pickLabel} onKeyDown={pickByArrow} className="max-h-44 overflow-y-auto rounded-control border border-line p-1">
                {visibleSessions.map((s, i) => {
                  const key = agentKey(s);
                  const isSel = key === selectedKey;
                  const st = activityOf(s);
                  return (
                    <button
                      type="button"
                      role="radio"
                      aria-checked={isSel}
                      tabIndex={isSel || (!selectedKey && i === 0) ? 0 : -1}
                      data-choice={i}
                      key={key}
                      onClick={() => setSelectedKey(key)}
                      className={cx(
                        "flex w-full cursor-pointer items-center justify-between gap-2 rounded px-2.5 py-1.5 text-left text-[12.5px] transition-colors pointer-coarse:min-h-11",
                        isSel ? "bg-accent-ink text-surface" : "hover:bg-hover text-ink",
                      )}
                      // the page's text rendering, which a browser resets on a button: the rows look as they did as divs
                      // (inline, so the first screen's stylesheet gets no rule for one dialog)
                      style={{ textRendering: "inherit" }}
                    >
                      <span className="block min-w-0">
                        <span className="flex min-w-0 items-center gap-2">
                          <StatusMark state={st} size="sm" />
                          <span className="truncate font-medium">{agentTitle(s)}</span>
                          <span className={cx("text-[11px]", isSel ? "text-surface" : "text-ink-3")}>
                            {spaceLabel(s) || s.machine_id}
                          </span>
                        </span>
                        {st === "offline" && (
                          <span className={cx("block text-[11px]", isSel ? "text-surface" : "text-ink-3")}>
                            {t("todos.closed_resume")}
                          </span>
                        )}
                      </span>
                      {isSel && <Icon name="check" size={13} stroke={2.5} />}
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        )}

        {/* Prompt Input */}
        <div>
          <label className="mb-1 block text-[12px] font-medium text-ink-2">{t("todos.prompt_label")}</label>
          <textarea
            rows={2}
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            // ⌘↩ / Ctrl+↩ hands it over, as the dialog's button (submitOnModEnter)
            onKeyDown={(e) => {
              if (e.key !== "Enter" || !(e.metaKey || e.ctrlKey) || composing(e.nativeEvent)) return;
              e.preventDefault();
              if (busy) return;
              if (tab === "persona") void submitPersona();
              else if (tab === "new") void (machine && submitNew());
              else void submitExisting();
            }}
            placeholder={t("todos.prompt_placeholder")}
            className="w-full resize-none rounded-control border border-line bg-canvas px-3 py-1.5 text-[13px] text-ink outline-none focus:border-accent"
          />
        </div>

        {/* Context Preview Card */}
        <div>
          <label className="mb-1 block text-[11px] font-medium text-ink-3">{t("todos.preview")}</label>
          <div className="flex flex-col gap-1 rounded-control bg-field p-2.5 shadow-hairline" aria-busy={!readyTodo && detail.loading}>
            <div className="rounded border-l-2 border-accent bg-surface px-2.5 py-1.5 text-left shadow-hairline">
              <div className="text-[11.5px] font-medium text-ink-2">{kind === "task" ? t("todos.preview_task", { title: previewTodo.title }) : t("todos.preview_todo", { title: previewTodo.title })}</div>
              {previewNotes && <div className="mt-0.5 line-clamp-2 text-[12px] text-ink-3">{previewNotes}</div>}
            </div>
            {prompt.trim() && (
              <div className="mt-1 px-1 text-[13px] whitespace-pre-wrap text-ink">{prompt.trim()}</div>
            )}
          </div>
          {!readyTodo && (detail.error != null || detail.data === null) && <div role="alert" className="flex items-center gap-2 text-meta text-ink-2">
            {t("todos.detail_load_failed")}
            <Button size="sm" icon="retry" onClick={detail.retry}>{t("todos.retry")}</Button>
          </div>}
        </div>

        {!phone && <div className="mt-2 flex justify-end gap-2">{actions}</div>}
      </div>
    </Dialog>
  );
}
