// Formal Settings panel for a Manager's built-in module switches and restart lifecycle (#19908, #27236).
// Uses the shared Manager-backed state in lib/settings/use-manager-modules.ts (/api/v1/assistant/modules);
// browser-only visibility toggles stay strictly separate in core/module-features.ts.
import { useCallback, useMemo, useState } from "react";
import { registeredModules } from "../../core/module-host";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { managerOf, useRoster } from "../../lib/managers";
import { useManagerModules, type ManagerModuleSetting } from "../../lib/settings/use-manager-modules";
import { Button, Loading, Pill, Spinner } from "../../ui/atoms";
import { ConfigurationManager } from "./ConfigurationManager";
import { Group, RowFailed, SettingMetaBadge, SettingsHint, Switch } from "./SettingsParts";

const PRIORITY_MODULE_ORDER = ["personal-todos", "task-workspace"] as const;

interface ModuleCopy {
  title: string;
  hint: string;
}

function humanizeModuleId(id: string): string {
  return id
    .split("-")
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join(" ");
}

function describeManagerModule(id: string): ModuleCopy {
  if (id === "personal-todos") {
    return {
      title: t("settings-labs.personal_todos_module_title"),
      hint: t("settings-labs.personal_todos_module_hint"),
    };
  }
  if (id === "task-workspace") {
    return {
      title: t("settings-labs.task_workspace_module_title"),
      hint: t("settings-labs.task_workspace_module_hint"),
    };
  }
  const registered = registeredModules().find((mod) => mod.id === id);
  if (registered) {
    return { title: registered.title(), hint: registered.description() };
  }
  return {
    title: humanizeModuleId(id),
    hint: t("settings-features.manager_module_builtin_hint"),
  };
}

function orderedModuleIds(
  optIn: readonly string[],
  enabled: readonly string[],
  disabled: readonly string[],
  loaded: readonly string[],
): string[] {
  const unique = new Set<string>([...optIn, ...enabled, ...disabled, ...loaded]);
  const optInSet = new Set(optIn);
  const rank = (id: string): number => {
    const prio = (PRIORITY_MODULE_ORDER as readonly string[]).indexOf(id);
    if (prio >= 0) return prio;
    return optInSet.has(id) ? PRIORITY_MODULE_ORDER.length : PRIORITY_MODULE_ORDER.length + 1;
  };
  return [...unique].sort((a, b) => rank(a) - rank(b) || a.localeCompare(b));
}

function ManagerModuleRow({
  id,
  setting,
  busy,
  onToggle,
}: {
  id: string;
  setting: ManagerModuleSetting;
  busy: boolean;
  onToggle: (id: string, nextOn: boolean) => void;
}) {
  const meta = describeManagerModule(id);
  const { enabled, loaded, pendingRestart, saving } = setting;

  const badge = pendingRestart ? (
    <Pill tone="orange">{t("settings-labs.module_pending_restart_badge")}</Pill>
  ) : enabled && loaded ? (
    <Pill tone="green">{t("settings-labs.personal_todos_status_active")}</Pill>
  ) : (
    <Pill>{t("settings-labs.module_status_off")}</Pill>
  );

  const note = enabled && !loaded
    ? t("settings-labs.module_saved_on_pending_restart")
    : !enabled && loaded
      ? t("settings-labs.module_saved_off_pending_restart")
      : enabled && loaded
        ? t("settings-labs.module_active_note")
        : t("settings-labs.module_off_note");

  return (
    <div
      data-manager-module={id}
      data-module-pending-restart={pendingRestart ? "true" : undefined}
      className="flex items-start justify-between gap-3 px-4 py-3"
    >
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="text-meta font-medium text-ink">{meta.title}</span>
          {badge}
        </div>
        <p className="mt-0.5 text-submeta leading-snug text-ink-2">{meta.hint}</p>
        <p data-testid={`manager-module-note-${id}`} className="mt-1 text-xs leading-relaxed text-ink-3">
          {note}
        </p>
      </div>
      <div className="flex shrink-0 items-center gap-2 pt-0.5" aria-busy={saving || undefined}>
        {saving && <Spinner size={12} />}
        <Switch
          on={enabled}
          onChange={(nextOn) => onToggle(id, nextOn)}
          disabled={busy || saving}
          label={meta.title}
        />
      </div>
    </div>
  );
}

function ManagerModulesBody({ manager }: { manager: string }) {
  const roster = useRoster();
  const managerRecord = managerOf(roster, manager);
  const assistantName = managerRecord?.name || manager;

  const {
    status,
    view,
    loadError,
    getModule,
    savingModule,
    restartRequired,
    restartPhase,
    restartError,
    isRestarting,
    reload,
    setEnabled,
    restart,
    clearRestartError,
  } = useManagerModules(manager);

  const [savedNotice, setSavedNotice] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [conflictNotice, setConflictNotice] = useState<string | null>(null);
  const [reloading, setReloading] = useState(false);
  const [confirmOpen, setConfirmOpen] = useState(false);

  const moduleIds = useMemo(
    () => (view ? orderedModuleIds(view.opt_in, view.enabled, view.disabled, view.loaded) : []),
    [view],
  );

  const handleReload = useCallback(async () => {
    if (reloading || isRestarting) return;
    setReloading(true);
    setSaveError(null);
    setConflictNotice(null);
    try {
      await reload();
    } finally {
      setReloading(false);
    }
  }, [isRestarting, reload, reloading]);

  const handleToggle = useCallback(
    async (id: string, nextOn: boolean) => {
      if (savingModule !== null || isRestarting) return;
      setSaveError(null);
      setConflictNotice(null);
      setSavedNotice(false);
      try {
        if (await setEnabled(id, nextOn)) {
          setSavedNotice(true);
        }
      } catch (error) {
        if (error instanceof ApiError && error.status === 409) {
          setConflictNotice(t("settings-features.manager_modules_conflict_refreshed"));
        } else {
          setSaveError(errorText(error));
        }
      }
    },
    [isRestarting, savingModule, setEnabled],
  );

  const runRestart = useCallback(async () => {
    setConflictNotice(null);
    setSaveError(null);
    await restart();
    setConfirmOpen(false);
  }, [restart]);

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

  const anyBusy = savingModule !== null || isRestarting || reloading;

  return (
    <div data-manager-modules="" data-manager={manager}>
      <Group
        anchor="manager-modules"
        title={t("settings-features.manager_modules_title")}
        right={<SettingMetaBadge kind="assistant" />}
        footer={t("settings-features.manager_modules_footer")}
      >
        {status === "loading" && (
          <div data-manager-modules-state="loading" className="px-4 py-4">
            <Loading />
          </div>
        )}

        {status === "unsupported" && (
          <SettingsHint>{t("settings-features.manager_modules_unsupported")}</SettingsHint>
        )}

        {status === "error" && (
          <RowFailed
            text={loadError}
            retry={t("settings-features.manager_modules_reload")}
            onRetry={() => void handleReload()}
          />
        )}

        {status === "ready" && (
          <>
            {conflictNotice && (
              <div
                role="alert"
                data-testid="manager-modules-conflict"
                className="flex flex-wrap items-center justify-between gap-2 bg-inset px-4 py-2.5 text-submeta text-orange"
              >
                <span className="min-w-0 flex-1">{conflictNotice}</span>
                <Button
                  size="sm"
                  tone="secondary"
                  icon="retry"
                  testId="manager-modules-conflict-reload"
                  busy={reloading}
                  disabled={reloading || isRestarting}
                  onClick={() => void handleReload()}
                >
                  {t("settings-features.manager_modules_reload")}
                </Button>
              </div>
            )}

            {(saveError || loadError) && (
              <div
                role="alert"
                data-testid="manager-modules-error"
                className="flex flex-wrap items-center justify-between gap-2 bg-inset px-4 py-2.5 text-submeta text-red"
              >
                <span className="min-w-0 flex-1">{saveError ?? loadError}</span>
                {loadError && !saveError && (
                  <Button
                    size="sm"
                    tone="secondary"
                    icon="retry"
                    busy={reloading}
                    disabled={reloading || isRestarting}
                    onClick={() => void handleReload()}
                  >
                    {t("settings-features.manager_modules_reload")}
                  </Button>
                )}
              </div>
            )}

            {moduleIds.length === 0 ? (
              <SettingsHint>{t("settings-features.manager_modules_empty")}</SettingsHint>
            ) : (
              moduleIds.map((id) => {
                const setting = getModule(id);
                if (!setting) return null;
                return (
                  <ManagerModuleRow
                    key={id}
                    id={id}
                    setting={setting}
                    busy={anyBusy}
                    onToggle={(modId, nextOn) => void handleToggle(modId, nextOn)}
                  />
                );
              })
            )}

            <div
              data-manager-modules-restart-bar=""
              data-restart-required={restartRequired ? "true" : "false"}
              data-restart-phase={restartPhase}
              className="flex flex-col gap-2 bg-inset px-4 py-3"
            >
              <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span data-testid="manager-modules-restart-target" className="text-meta font-medium text-ink">
                      {t("settings-labs.manager_restart_title", { name: assistantName })}
                    </span>
                    {restartBadge}
                    <span
                      aria-live="polite"
                      data-testid="manager-modules-saved"
                      className={savedNotice ? "text-xs text-green" : "sr-only"}
                    >
                      {savedNotice && t("settings-configuration.saved")}
                    </span>
                  </div>
                  <p
                    data-testid="manager-modules-restart-status"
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
                        testId="manager-modules-restart-cancel"
                        disabled={isRestarting}
                        onClick={() => setConfirmOpen(false)}
                      >
                        {t("common.cancel")}
                      </Button>
                      <Button
                        size="sm"
                        tone="danger"
                        testId="manager-modules-restart-confirm"
                        busy={restartPhase === "requesting"}
                        onClick={() => void runRestart()}
                      >
                        {t("settings-labs.manager_restart_confirm")}
                      </Button>
                    </>
                  ) : (
                    <>
                      <Button
                        size="sm"
                        tone="quiet"
                        icon="retry"
                        testId="manager-modules-reload"
                        busy={reloading}
                        disabled={reloading || isRestarting}
                        onClick={() => void handleReload()}
                      >
                        {t("settings-features.manager_modules_reload")}
                      </Button>
                      <Button
                        size="sm"
                        tone={restartRequired ? "accent" : "secondary"}
                        icon="retry"
                        testId="manager-modules-restart-button"
                        busy={isRestarting}
                        disabled={isRestarting}
                        onClick={() => {
                          clearRestartError();
                          setConfirmOpen(true);
                        }}
                      >
                        {t("settings-labs.manager_restart_action")}
                      </Button>
                    </>
                  )}
                </div>
              </div>

              {restartError && (
                <p role="alert" data-testid="manager-modules-restart-error" className="text-submeta leading-snug text-red">
                  {restartError}
                </p>
              )}
            </div>
          </>
        )}
      </Group>
    </div>
  );
}

export function ManagerModulesPanel({ manager }: { manager?: string }) {
  return (
    <ConfigurationManager manager={manager}>
      {(target) => <ManagerModulesBody key={target} manager={target} />}
    </ConfigurationManager>
  );
}
