// Subordinate module controls and Manager restart action under the Task Kernel Labs card (#19908).
import { useCallback, useEffect, useState, useSyncExternalStore } from "react";
import { moduleFeature } from "../../core/module-flags";
import { hubServes, moduleOn, subscribeModules, useModuleStates } from "../../core/module-host";
import { moduleSwitchedOff } from "../../core/module-switch";
import { setModuleSwitchedOff } from "../../core/module-switch-write";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { getTasksKernelState, onTasksKernelTurnedOn, subscribeTasksKernelState } from "../../lib/labs-tasks-kernel";
import { sameManager, shownManager } from "../../lib/manager-choice";
import { managerOf, useRoster } from "../../lib/managers";
import { navigate, parse } from "../../lib/router";
import { isModuleSavedEnabled } from "../../lib/settings/manager-modules";
import { useManagerModules, type ManagerModuleSetting } from "../../lib/settings/use-manager-modules";
import { showTurnedOnPage } from "../../lib/sidebar-pages";
import { useStore } from "../../lib/store";
import { Button, Pill, Spinner, cx } from "../../ui/atoms";
import { Switch, SettingMetaBadge } from "./SettingsParts";

/** The module the Task Kernel's switch turns on with it (#24893). */
const PERSONAL_TODOS = "personal-todos";

interface SubordinateModuleSpec {
  id: string;
  feature: string;
  openPath: string;
  hasSidebarPage: boolean;
  noteTestId: string;
  openTestId: string;
  keys: {
    title: string;
    hint: string;
    requiresKernelBadge: string;
    statusActive: string;
    statusHidden: string;
    restartBadge: string;
    requiresKernel: string;
    restartNote: string;
    pendingRestart: string;
    openLabel: string;
  };
}

const SUBORDINATE_MODULES: readonly SubordinateModuleSpec[] = [
  {
    id: "personal-todos",
    feature: moduleFeature("personal-todos"),
    openPath: "/personal-todos",
    hasSidebarPage: true,
    noteTestId: "personal-todos-module-note",
    openTestId: "personal-todos-open-module",
    keys: {
      title: "settings-labs.personal_todos_module_title",
      hint: "settings-labs.personal_todos_module_hint",
      requiresKernelBadge: "settings-labs.personal_todos_requires_kernel_badge",
      statusActive: "settings-labs.personal_todos_status_active",
      statusHidden: "settings-labs.personal_todos_status_hidden",
      restartBadge: "settings-labs.personal_todos_restart_badge",
      requiresKernel: "settings-labs.personal_todos_requires_kernel",
      restartNote: "settings-labs.personal_todos_restart_note",
      pendingRestart: "settings-labs.personal_todos_pending_restart",
      openLabel: "settings-labs.personal_todos_open",
    },
  },
  {
    id: "task-workspace",
    feature: moduleFeature("task-workspace"),
    openPath: "/tasks",
    hasSidebarPage: false,
    noteTestId: "task-workspace-module-note",
    openTestId: "task-workspace-open-module",
    keys: {
      title: "settings-labs.task_workspace_module_title",
      hint: "settings-labs.task_workspace_module_hint",
      requiresKernelBadge: "settings-labs.personal_todos_requires_kernel_badge",
      statusActive: "settings-labs.personal_todos_status_active",
      statusHidden: "settings-labs.personal_todos_status_hidden",
      restartBadge: "settings-labs.personal_todos_restart_badge",
      requiresKernel: "settings-labs.task_workspace_requires_kernel",
      restartNote: "settings-labs.task_workspace_restart_note",
      pendingRestart: "settings-labs.task_workspace_pending_restart",
      openLabel: "settings-labs.task_workspace_open",
    },
  },
];

function SubordinateModuleRow({
  spec,
  kernelSupported,
  kernelOn,
  setting,
  restarting,
  onServerToggle,
  onBrowserSaved,
  onSaveError,
}: {
  spec: SubordinateModuleSpec;
  kernelSupported: boolean;
  kernelOn: boolean;
  setting: ManagerModuleSetting | null;
  restarting: boolean;
  onServerToggle: (spec: SubordinateModuleSpec, nextOn: boolean) => void;
  onBrowserSaved: () => void;
  onSaveError: (msg: string | null) => void;
}) {
  const browserOff = useSyncExternalStore(
    subscribeModules,
    () => moduleSwitchedOff(spec.id),
    () => false,
  );
  const offeredByManager = useStore((s) => hubServes(spec.feature, s));

  // Server-backed mode when the Manager supports GET/PUT /api/v1/assistant/modules.
  if (setting) {
    const { enabled: savedOn, loaded: loadedOnServer, pendingRestart, saving } = setting;
    const canToggle = kernelOn && !saving && !restarting;
    const switchOn = kernelOn && savedOn;
    const activeInBrowser = kernelOn && savedOn && loadedOnServer && !browserOff;
    const openable = activeInBrowser && moduleOn(spec.id);

    const badge = !kernelOn ? (
      <Pill>{t(spec.keys.requiresKernelBadge)}</Pill>
    ) : pendingRestart ? (
      <Pill tone="orange">{t("settings-labs.module_pending_restart_badge")}</Pill>
    ) : savedOn && loadedOnServer ? (
      <Pill tone={browserOff ? undefined : "green"}>
        {browserOff ? t(spec.keys.statusHidden) : t(spec.keys.statusActive)}
      </Pill>
    ) : (
      <Pill>{t("settings-labs.module_status_off")}</Pill>
    );

    const note = !kernelSupported
      ? t("settings-labs.tasks_kernel_unsupported")
      : !kernelOn
        ? t(spec.keys.requiresKernel)
        : savedOn && !loadedOnServer
          ? t("settings-labs.module_saved_on_pending_restart")
          : !savedOn && loadedOnServer
            ? t("settings-labs.module_saved_off_pending_restart")
            : savedOn && loadedOnServer
              ? t("settings-labs.module_active_note")
              : t("settings-labs.module_off_note");

    return (
      <div
        data-tasks-kernel-module={spec.id}
        data-subordinate-disabled={!kernelOn ? "true" : undefined}
        data-module-pending-restart={kernelOn && pendingRestart ? "true" : undefined}
        className={cx(
          "flex flex-col gap-2 rounded-control border border-line bg-surface px-3 py-2.5 transition-opacity",
          !kernelOn && "opacity-60",
        )}
      >
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-meta font-medium text-ink">
                {t(spec.keys.title)}
              </span>
              {badge}
            </div>
            <p className="mt-0.5 text-submeta leading-snug text-ink-2">
              {t(spec.keys.hint)}
            </p>
          </div>
          <div className="flex shrink-0 items-center gap-2" aria-busy={saving || undefined}>
            {saving && <Spinner size={12} />}
            <Switch
              on={switchOn}
              onChange={(nextOn) => onServerToggle(spec, nextOn)}
              disabled={!canToggle}
              label={t(spec.keys.title)}
            />
          </div>
        </div>

        <p
          data-testid={spec.noteTestId}
          className="text-submeta leading-relaxed text-ink-3"
        >
          {note}
        </p>

        {openable && (
          <div className="flex justify-end pt-0.5">
            <Button
              size="sm"
              tone="secondary"
              icon="arrowUpRight"
              testId={spec.openTestId}
              onClick={() => navigate(parse(spec.openPath))}
            >
              {t(spec.keys.openLabel)}
            </Button>
          </div>
        )}
      </div>
    );
  }

  // Legacy fallback for older Managers without /api/v1/assistant/modules.
  const canToggle = kernelOn && offeredByManager && !restarting;
  const active = kernelOn && offeredByManager && !browserOff;
  const openable = active && moduleOn(spec.id);

  const handleBrowserToggle = (nextOn: boolean) => {
    if (!canToggle) return;
    onSaveError(null);
    const ok = setModuleSwitchedOff(spec.id, !nextOn);
    if (!ok) {
      onSaveError(t("settings-labs.save_failed"));
      return;
    }
    if (nextOn && spec.hasSidebarPage) showTurnedOnPage(spec.id);
    onBrowserSaved();
  };

  return (
    <div
      data-tasks-kernel-module={spec.id}
      data-subordinate-disabled={!kernelOn ? "true" : undefined}
      className={cx(
        "flex flex-col gap-2 rounded-control border border-line bg-surface px-3 py-2.5 transition-opacity",
        !kernelOn && "opacity-60",
      )}
    >
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-meta font-medium text-ink">
              {t(spec.keys.title)}
            </span>
            {!kernelOn ? (
              <Pill>{t(spec.keys.requiresKernelBadge)}</Pill>
            ) : offeredByManager ? (
              <Pill tone={active ? "green" : undefined}>
                {active ? t(spec.keys.statusActive) : t(spec.keys.statusHidden)}
              </Pill>
            ) : (
              <Pill>{t(spec.keys.restartBadge)}</Pill>
            )}
          </div>
          <p className="mt-0.5 text-submeta leading-snug text-ink-2">
            {t(spec.keys.hint)}
          </p>
        </div>
        <Switch
          on={active}
          onChange={handleBrowserToggle}
          disabled={!canToggle}
          label={t(spec.keys.title)}
        />
      </div>

      <p
        data-testid={spec.noteTestId}
        className="text-submeta leading-relaxed text-ink-3"
      >
        {!kernelSupported
          ? t("settings-labs.tasks_kernel_unsupported")
          : !kernelOn
            ? t(spec.keys.requiresKernel)
            : offeredByManager
              ? t(spec.keys.restartNote)
              : t(spec.keys.pendingRestart)}
      </p>

      {openable && (
        <div className="flex justify-end pt-0.5">
          <Button
            size="sm"
            tone="secondary"
            icon="arrowUpRight"
            testId={spec.openTestId}
            onClick={() => navigate(parse(spec.openPath))}
          >
            {t(spec.keys.openLabel)}
          </Button>
        </div>
      )}
    </div>
  );
}

function TasksKernelModulesBody({ manager }: { manager: string }) {
  const snapshot = useSyncExternalStore(
    subscribeTasksKernelState,
    () => getTasksKernelState(manager),
    () => null,
  );
  const storeAssistant = useStore((s) => s.assistant);
  const fallbackMatches = storeAssistant !== null && sameManager(storeAssistant.manager ?? shownManager(), manager);
  const kernelSupported = snapshot
    ? snapshot.supported
    : fallbackMatches && typeof storeAssistant.tasks_kernel === "boolean";
  const kernelOn = snapshot
    ? snapshot.enabled
    : fallbackMatches && storeAssistant.tasks_kernel === true;

  // Subscribe to hub feature updates, browser module switch changes, and the manager roster.
  useModuleStates();
  const roster = useRoster();
  const managerRecord = managerOf(roster, manager);
  const assistantName = managerRecord?.name || manager;

  const {
    getModule, savingModule, setEnabled, reload, restartRequired, restartPhase, isRestarting, restart,
    restartError, clearRestartError,
  } = useManagerModules(manager, kernelOn);
  const [savedNotice, setSavedNotice] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [confirmOpen, setConfirmOpen] = useState(false);

  const handleServerToggle = async (spec: SubordinateModuleSpec, nextOn: boolean) => {
    if (!kernelOn || savingModule !== null || isRestarting) return;
    setSaveError(null);
    setSavedNotice(false);
    try {
      if (!await setEnabled(spec.id, nextOn)) return;
      if (nextOn) {
        if (moduleSwitchedOff(spec.id)) setModuleSwitchedOff(spec.id, false);
        if (spec.hasSidebarPage) showTurnedOnPage(spec.id);
      }
      setSavedNotice(true);
    } catch (error) {
      setSaveError(errorText(error));
    }
  };

  const runRestart = useCallback(async () => {
    await restart();
    setConfirmOpen(false);
  }, [restart]);

  // One switch splits To-dos (#24893). Turning on the Task Kernel also starts Personal To-dos
  // unless the owner previously turned it off (#24980).
  useEffect(() => onTasksKernelTurnedOn((turned) => {
    if (!sameManager(turned, manager)) return;
    void (async () => {
      const view = await reload();
      if (!view || view.loaded.includes(PERSONAL_TODOS) || view.disabled.includes(PERSONAL_TODOS)) return;
      if (!isModuleSavedEnabled(view, PERSONAL_TODOS)) {
        try {
          if (!await setEnabled(PERSONAL_TODOS, true, { optimistic: false })) return;
          if (moduleSwitchedOff(PERSONAL_TODOS)) setModuleSwitchedOff(PERSONAL_TODOS, false);
        } catch (error) {
          setSaveError(errorText(error));
          return;
        }
      }
      await runRestart();
    })();
  }), [manager, reload, setEnabled, runRestart]);

  const restartBadge = isRestarting ? (
    <Pill tone="orange">{t("settings-labs.manager_restart_restarting_badge")}</Pill>
  ) : restartPhase === "restarted" && !restartRequired ? (
    <Pill tone="green">{t("settings-labs.manager_restart_done_badge")}</Pill>
  ) : restartRequired ? (
    <SettingMetaBadge kind="restart" />
  ) : managerRecord && !managerRecord.online ? (
    <Pill>{t("settings-labs.manager_restart_offline_badge")}</Pill>
  ) : (
    <Pill tone="green">{t("settings-labs.manager_restart_online_badge")}</Pill>
  );

  const restartHint = confirmOpen
    ? t("settings-labs.manager_restart_confirm_hint", { name: assistantName })
    : isRestarting
      ? t("settings-labs.manager_restart_waiting_hint", { name: assistantName })
      : restartPhase === "restarted" && !restartRequired
        ? t("settings-labs.manager_restart_done_hint", { name: assistantName })
        : restartPhase === "timeout"
          ? t("settings-labs.manager_restart_timeout", { name: assistantName })
          : restartRequired
            ? t("settings-labs.manager_restart_needed_hint")
            : t("settings-labs.manager_restart_idle_hint");

  return (
    <div
      data-tasks-kernel-modules=""
      data-kernel-enabled={kernelOn ? "true" : "false"}
      className="border-t border-line bg-inset px-4 py-3"
    >
      <div className="mb-2 flex items-center justify-between gap-2">
        <h3 className="text-label font-medium text-ink-2">
          {t("settings-labs.tasks_kernel_modules_title")}
        </h3>
        <span aria-live="polite" className={savedNotice ? "text-submeta text-green" : "sr-only"}>
          {savedNotice && t("settings-configuration.saved")}
        </span>
      </div>

      {saveError && (
        <p role="alert" className="mb-2 text-submeta leading-snug text-red">
          {saveError}
        </p>
      )}

      <div className="flex flex-col gap-2.5">
        {SUBORDINATE_MODULES.map((spec) => (
          <SubordinateModuleRow
            key={spec.id}
            spec={spec}
            kernelSupported={kernelSupported}
            kernelOn={kernelOn}
            setting={getModule(spec.id)}
            restarting={isRestarting}
            onServerToggle={(s, nextOn) => void handleServerToggle(s, nextOn)}
            onBrowserSaved={() => setSavedNotice(true)}
            onSaveError={(msg) => {
              setSaveError(msg);
              if (msg) setSavedNotice(false);
            }}
          />
        ))}
      </div>

      {manager && (
        <div
          data-manager-restart-bar=""
          data-restart-required={restartRequired ? "true" : "false"}
          data-restart-phase={restartPhase}
          className="mt-3 flex flex-col gap-2 rounded-control border border-line bg-surface px-3 py-2.5"
        >
          <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
            <div className="min-w-0 flex-1">
              <div className="flex flex-wrap items-center gap-1.5">
                <span data-testid="manager-restart-target" className="text-meta font-medium text-ink">
                  {t("settings-labs.manager_restart_title", { name: assistantName })}
                </span>
                {restartBadge}
              </div>
              <p
                data-testid="manager-restart-status"
                aria-live="polite"
                className="mt-0.5 text-submeta leading-snug text-ink-2"
              >
                {restartHint}
              </p>
            </div>

            <div
              className="flex shrink-0 items-center gap-1.5 self-end sm:self-center"
              onKeyDown={(e) => {
                if (e.key !== "Escape" || !confirmOpen || isRestarting) return;
                e.preventDefault();
                e.stopPropagation();
                setConfirmOpen(false);
              }}
            >
              {confirmOpen ? (
                <>
                  <Button
                    size="sm"
                    tone="quiet"
                    testId="manager-restart-cancel"
                    disabled={isRestarting}
                    onClick={() => setConfirmOpen(false)}
                  >
                    {t("common.cancel")}
                  </Button>
                  <Button
                    size="sm"
                    tone="danger"
                    testId="manager-restart-confirm"
                    busy={restartPhase === "requesting"}
                    onClick={() => void runRestart()}
                  >
                    {t("settings-labs.manager_restart_confirm")}
                  </Button>
                </>
              ) : (
                <Button
                  size="sm"
                  tone={restartRequired ? "accent" : "secondary"}
                  icon="retry"
                  testId="manager-restart-button"
                  busy={isRestarting}
                  disabled={isRestarting}
                  onClick={() => {
                    clearRestartError();
                    setConfirmOpen(true);
                  }}
                >
                  {t("settings-labs.manager_restart_action")}
                </Button>
              )}
            </div>
          </div>

          {restartError && (
            <p role="alert" data-testid="manager-restart-error" className="text-submeta leading-snug text-red">
              {restartError}
            </p>
          )}
        </div>
      )}
    </div>
  );
}

export function TasksKernelModules({ manager }: { manager: string }) {
  return <TasksKernelModulesBody key={manager} manager={manager} />;
}
