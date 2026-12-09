// Settings › Labs (#9877, docs/web/web.md "Labs") admits a temporary trial or a stable/new implementation choice.
// Start with the stable default, and keep a lossless rollback for at least one stable release after the default flips.
// Link a tracking issue with a plan to graduate or remove the trial.
// Put permanent module switches in General and other lasting preferences in their owning category. Keep irreversible
// changes, internal debug controls and placeholder demos out of Labs. ConfigurationForm draws each trial's source.
import { useLayoutEffect, useState, useSyncExternalStore } from "react";
import { moduleOn, useModuleStates } from "../../core/module-host";
import { t } from "../../i18n";
import { BASE } from "../../lib/base";
import type { ConfigurationDocument, ConfigurationGroup, ConfigurationSource } from "../../lib/configuration/contract";
import type { ConfigurationGuidance } from "../../lib/configuration/guidance";
import { ASSISTANT_LABS, TERMINAL_LABS_ID, TERMINAL_LOCAL_OUTPUT_LABS_ID, unseenLabs, visibleLabs, type LabId } from "../../lib/labs-catalog";
import { labsProfileMatches, useLabsInputs } from "../../lib/labs-seen";
import { markLabsSeen } from "../../lib/labs-seen-write";
import { agentsHighlightsLabsSource } from "../../lib/labs-agents-highlights";
import { collaborationRolesLabsSource } from "../../lib/labs-collaboration-roles";
import { getTasksKernelState, subscribeTasksKernelState, tasksKernelLabsSource } from "../../lib/labs-tasks-kernel";
import { SIDEBAR_KEEP_PLACE_ID, sidebarKeepPlaceLabsSource } from "../../lib/labs-sidebar-keep-place";
import { CODE_PROJECTS_LABS_ID, codeProjectsLabsSource } from "../../lib/labs-code-projects";
import { SIDEBAR_MAIN_TASKS_ID, sidebarMainTasksLabsSource } from "../../lib/labs-sidebar-main-tasks";
import { SIDEBAR_DERIVED_NAV_ID, sidebarDerivedNavLabsSource } from "../../lib/labs-sidebar-derived-nav";
import { VERIFY_DRAWER_LABS_ID, verifyDrawerLabsSource } from "../../lib/labs-verify-drawer";
import { todoDetailLayoutLabsSource } from "../../lib/labs-todo-detail-layout";
import { reviewReportLabsSource } from "../../lib/labs-review-report";
import { settingsV2LabsSource } from "../../lib/labs-settings-v2";
import { timelineHighlightsLabsSource } from "../../lib/labs-timeline-highlights";
import { visualAnswersLabsSource } from "../../lib/labs-visual-answers";
import { worktreeBuildCacheLabsSource } from "../../lib/labs-worktree-build-cache";
import { getTodosV2State, subscribeTodosV2State, todosV2LabsSource } from "../../lib/labs-todos-v2";
import { sameManager, shownManager, useChosenManager, useKnownDefault, useShownManager } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { settingsHref } from "../../lib/settings-href";
import { useStore } from "../../lib/store";
import { TERMINAL_LABS_FIELD, TERMINAL_LOCAL_OUTPUT_FIELD, terminalLabsSource, terminalLocalOutputLabsSource } from "../../lib/labs-terminal";
import { Dialog, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ConfigurationForm } from "./configuration/ConfigurationForm";
import { Group, Pill, SettingsHint } from "./SettingsParts";
import { useSpiedSection } from "./spied-section";
import { TasksKernelModules } from "./TasksKernelModules";
import { TodosV2AttentionPrefs } from "./TodosV2AttentionPrefs";

export interface LabsModule {
  source: ConfigurationSource;
  guidance?: ConfigurationGuidance;
}

const terminal = terminalLabsSource();
const terminalLocalOutput = terminalLocalOutputLabsSource();
const keepPlace = sidebarKeepPlaceLabsSource();
const codeProjects = codeProjectsLabsSource();
const mainTasks = sidebarMainTasksLabsSource();
const derivedNav = sidebarDerivedNavLabsSource();
const verifyDrawer = verifyDrawerLabsSource();
const todoDetail = todoDetailLayoutLabsSource();
const reviewReport = reviewReportLabsSource();
const assistantSources = {
  todos_v2: todosV2LabsSource,
  tasks_kernel: tasksKernelLabsSource,
  timeline_highlights: timelineHighlightsLabsSource,
  collaboration_roles: collaborationRolesLabsSource,
  agents_highlights: agentsHighlightsLabsSource,
  settings_v2: settingsV2LabsSource,
};

function TodosV2AfterFields({ manager }: { manager: string }) {
  useModuleStates();
  const kernelSnap = useSyncExternalStore(
    subscribeTasksKernelState,
    () => getTasksKernelState(manager),
    () => null,
  );
  const todosSnap = useSyncExternalStore(
    subscribeTodosV2State,
    () => getTodosV2State(manager),
    () => null,
  );
  const storeAssistant = useStore((s) => s.assistant);
  const fallbackMatches = storeAssistant !== null && sameManager(storeAssistant.manager ?? shownManager(), manager);
  const kernelOn = kernelSnap ? kernelSnap.enabled : fallbackMatches && storeAssistant.tasks_kernel === true;
  const todosOn = todosSnap ? todosSnap.enabled : fallbackMatches && storeAssistant.todos_v2 === true;

  if (kernelOn && moduleOn("task-workspace")) {
    if (!todosOn) return null;
    const target = `${settingsHref("task-workspace", null, false)}#attention-prefs`;
    return (
      <div data-todos-v2-attention-moved="" className="border-t border-line bg-inset">
        <a
          href={BASE + target}
          onClick={(e) => {
            if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
            e.preventDefault();
            navigate(target);
          }}
          className="flex items-center justify-between gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11"
        >
          <div className="min-w-0 flex-1">
            <div className="truncate text-meta text-ink">{t("settings-labs.todos_v2_prefs_title")}</div>
            <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-labs.todos_v2_prefs_moved_hint")}</div>
          </div>
          <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
        </a>
      </div>
    );
  }

  return <TodosV2AttentionPrefs manager={manager} />;
}

function labTocTitle(doc: ConfigurationDocument, group: ConfigurationGroup): string | undefined {
  if (group.title && group.title !== t("settings-labs.trial")) return group.title;
  if (group.fields.length === 1 && group.fields[0].title) return group.fields[0].title;
  return group.title || doc.title || undefined;
}

function LabCards({ manager, newIds = [] }: { manager: string; newIds?: readonly LabId[] }) {
  const offersSettingsV2 = useStore(({ assistant }) =>
    labsProfileMatches(assistant, manager) && typeof assistant.settings_v2 === "boolean");
  const card = (id: LabId, source: ConfigurationSource, field: string = id) => (
    <div key={source.key} className="mb-6">
      <ConfigurationForm
        source={source}
        tocTitle={labTocTitle}
        fieldBadge={newIds.includes(id) ? {
          id: field,
          content: <Pill tone="accent">{t("settings-labs.new_badge")}</Pill>,
        } : undefined}
        afterFields={
          id === "todos_v2"
            ? <TodosV2AfterFields manager={manager} />
            : id === "tasks_kernel"
              ? <TasksKernelModules manager={manager} />
              : undefined
        }
      />
    </div>
  );
  return (
    <>
      {manager ? (
        <>
          {ASSISTANT_LABS.map((id) => id === "settings_v2" && !offersSettingsV2
            ? null : card(id, assistantSources[id](manager)))}
          <div key={`labs:assistant-visual-answers:${manager}`} className="mb-6">
            <ConfigurationForm source={visualAnswersLabsSource(manager)} tocTitle={labTocTitle} />
          </div>
          <div key={`labs:assistant-worktree-build-cache:${manager}`} className="mb-6">
            <ConfigurationForm source={worktreeBuildCacheLabsSource(manager)} tocTitle={labTocTitle} />
          </div>
        </>
      ) : <Loading />}
      <div data-settings-group="todo-detail-layout-lab" className="mb-6"><ConfigurationForm source={todoDetail} tocTitle={labTocTitle} /></div>
      {card(TERMINAL_LABS_ID, terminal, TERMINAL_LABS_FIELD)}
      {card(TERMINAL_LOCAL_OUTPUT_LABS_ID, terminalLocalOutput, TERMINAL_LOCAL_OUTPUT_FIELD)}
      <div key={SIDEBAR_KEEP_PLACE_ID} className="mb-6"><ConfigurationForm source={keepPlace} tocTitle={labTocTitle} /></div>
      <div key={CODE_PROJECTS_LABS_ID} className="mb-6"><ConfigurationForm source={codeProjects} tocTitle={labTocTitle} /></div>
      <div key={SIDEBAR_MAIN_TASKS_ID} className="mb-6"><ConfigurationForm source={mainTasks} tocTitle={labTocTitle} /></div>
      <div key={SIDEBAR_DERIVED_NAV_ID} className="mb-6"><ConfigurationForm source={derivedNav} tocTitle={labTocTitle} /></div>
      <div key={VERIFY_DRAWER_LABS_ID} data-settings-group="verify-drawer-lab" className="mb-6"><ConfigurationForm source={verifyDrawer} tocTitle={labTocTitle} /></div>
      <div key={reviewReport.key} data-settings-group="review-report-lab" className="mb-6"><ConfigurationForm source={reviewReport} tocTitle={labTocTitle} /></div>
    </>
  );
}

const NO_LABS: readonly LabId[] = [];

function LabsVisit({ manager }: { manager: string }) {
  const shown = useShownManager();
  const confirmed = useStore(({ assistant, labsSeen }) => labsProfileMatches(assistant, shown) ? labsSeen : undefined);
  const { fallback, waiting, terminal } = useLabsInputs(shown, confirmed === null);
  const visible = useStore(({ assistant }) => labsProfileMatches(assistant, shown) ? visibleLabs(assistant) : NO_LABS);
  const unseen = useStore(({ assistant, labsSeen }) => labsSeen !== undefined && labsProfileMatches(assistant, shown)
    ? unseenLabs(assistant, terminal, labsSeen ?? fallback, waiting) : NO_LABS);
  const seen = confirmed ?? fallback;
  // A visit is the page's time on screen; on Settings as one long page, the time its section is the one being read (it
  // is drawn before the reader gets there, and stays after they leave).
  const spied = useSpiedSection();
  const here = spied === null || spied === "labs";
  const [entry, setEntry] = useState<{ unseen: readonly LabId[]; remaining: LabId[]; synced: boolean } | null>(null);
  if (here && entry === null && manager && confirmed !== undefined) {
    setEntry({ unseen, remaining: visible.filter((id) => !seen.includes(id) && !waiting.includes(id)), synced: Array.isArray(confirmed) });
  } else if (!here && entry !== null) setEntry(null);
  useLayoutEffect(() => {
    if (entry) void markLabsSeen(manager, entry.remaining, entry.synced);
  }, [entry, manager]);
  // what was new when the visit began stays marked through it; before one and after it, what is still unseen
  return <LabCards manager={manager} newIds={entry ? entry.unseen : here ? undefined : unseen} />;
}

export function LabsSettings({ modules, trackVisit = true }: { modules?: readonly LabsModule[]; trackVisit?: boolean } = {}) {
  const chosen = useChosenManager();
  const knownDefault = useKnownDefault();
  const manager = chosen ?? knownDefault;
  return (
    <>
      <Group anchor="labs" footer={t("settings-labs.scope_note")}>
        <SettingsHint>{t("settings-labs.intro")}</SettingsHint>
      </Group>
      {modules ? modules.map(({ source, guidance }) => (
        <div key={source.key} className="mb-6">
          <ConfigurationForm source={source} guidance={guidance} tocTitle={labTocTitle} />
        </div>
      )) : trackVisit ? <LabsVisit key={manager} manager={manager} /> : <LabCards manager={manager} />}
    </>
  );
}

/** Labs over the current page (a sheet on a phone), opened from a feature's own menu (Terminal settings › Renderer): the
 *  same page as Settings › Labs, without leaving, so nothing open behind it (a chat's draft) is unmounted. */
export function LabsDialog({ open, onClose, modules }: { open: boolean; onClose: () => void; modules?: readonly LabsModule[] }) {
  return (
    <Dialog open={open} onClose={onClose} title={t("settings-nav.tab_labs")} width={600}>
      <div data-labs-dialog className="-mb-6">
        <LabsSettings modules={modules} trackVisit={false} />
      </div>
    </Dialog>
  );
}
