// Per-computer work directory setting panel rendered inside the collapsed Advanced group
// on MachineDetail's Configuration tab (Issue #51147).
import { useEffect, useId, useState, type FormEvent } from "react";
import { t } from "../../i18n";
import { Button, Loading, Pill, cx, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Disclosure, RowFailed, SettingMetaBadge, settingsInputClass } from "../settings/SettingsParts";
import {
  hasWorkDirPendingRestart,
  isWorkDirDegraded,
  useWorkDir,
  workDirConfigErrorMessage,
  type WorkDirSource,
  type WorkDirState,
} from "./useWorkDir";

function savedWorkDirBaseline(data: WorkDirState | null, resetQueued: boolean): string {
  if (!data || resetQueued) return "";
  if (data.source === "default") return data.pending || "";
  if (data.source === "setting") return data.pending || data.effective || "";
  return "";
}

export function WorkDirAdvancedSection({
  machineID,
  machineName,
  online,
  manager,
  "data-ui-placement": uiPlacement,
}: {
  machineID: string;
  machineName: string;
  online: boolean;
  manager?: string;
  "data-ui-placement"?: string;
}) {
  const [open, setOpen] = useState(false);
  return (
    <div className="mt-3" data-ui-placement={uiPlacement}>
      <Disclosure
        title={t("machines-machinedetail.advanced")}
        open={open}
        onToggle={() => setOpen((v) => !v)}
      >
        <WorkDirSetting
          key={`work-dir-${machineID}`}
          machineID={machineID}
          machineName={machineName}
          online={online}
          manager={manager}
        />
      </Disclosure>
    </div>
  );
}

function sourceBadge(source: WorkDirSource, degraded: boolean): { label: string; tone?: "accent" | "orange" | "red" } {
  if (degraded) return { label: t("machines-machinedetail.work_dir_source_degraded"), tone: "red" };
  switch (source) {
    case "environment":
      return { label: t("machines-machinedetail.work_dir_source_environment"), tone: "orange" };
    case "setting":
      return { label: t("machines-machinedetail.work_dir_source_setting"), tone: "accent" };
    case "default":
    default:
      return { label: t("machines-machinedetail.work_dir_source_default") };
  }
}

export function WorkDirSetting({
  machineID,
  machineName,
  online,
  manager,
}: {
  machineID: string;
  machineName: string;
  online: boolean;
  manager?: string;
}) {
  const inputID = useId();
  const hintID = useId();
  const reasonID = useId();
  const errorID = useId();
  const { data, loading, saving, loadError, saveError, refresh, save, reset, clearSaveError } = useWorkDir(
    machineID,
    machineName,
    online,
    manager,
  );
  const [draft, setDraft] = useState("");
  const [dirty, setDirty] = useState(false);
  const [resetQueued, setResetQueued] = useState(false);

  const savedBaseline = savedWorkDirBaseline(data, resetQueued);

  // Sync draft with server-reported custom value whenever the machine or settled value changes and the user hasn't edited it.
  // Keep draft empty in default/environment/reset states so the placeholder shows and Save stays disabled until edited.
  useEffect(() => {
    if (!dirty && data) {
      setDraft(savedBaseline);
    }
  }, [data, dirty, savedBaseline]);

  useEffect(() => {
    setDirty(false);
    setResetQueued(false);
    setDraft("");
  }, [machineID, manager]);

  const degraded = isWorkDirDegraded(data);
  const pendingRestart = hasWorkDirPendingRestart(data);
  const isEnvOverride = data?.source === "environment";
  const isUnsupported = loadError?.kind === "unsupported";
  const isOffline = !online || loadError?.kind === "offline";
  const isReadOnly = loadError?.kind === "read_only" || saveError?.kind === "read_only";
  const busy = saving !== null;

  let disabledReason = "";
  if (isOffline) {
    disabledReason = t("machines-machinedetail.work_dir_reason_offline", { name: machineName });
  } else if (isUnsupported) {
    disabledReason = t("machines-machinedetail.work_dir_reason_unsupported");
  } else if (isReadOnly) {
    disabledReason = t("machines-machinedetail.work_dir_err_read_only");
  } else if (isEnvOverride) {
    disabledReason = t("machines-machinedetail.work_dir_reason_env_override");
  }

  const controlsDisabled = isOffline || isUnsupported || isReadOnly || isEnvOverride || busy || (!data && loading);
  const trimmedDraft = draft.trim();
  const canSave = !controlsDisabled && dirty && Boolean(trimmedDraft) && trimmedDraft !== savedBaseline;
  const canReset =
    !controlsDisabled &&
    Boolean(data && (data.source === "setting" || data.pending || data.error_code));

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (!canSave) return;
    const res = await save(trimmedDraft);
    if (res.ok) {
      setDirty(false);
      setResetQueued(false);
      toast(t("machines-machinedetail.work_dir_saved"), "ok");
    }
  };

  const onReset = async () => {
    if (!canReset) return;
    const res = await reset();
    if (res.ok) {
      setDirty(false);
      setResetQueued(true);
      setDraft("");
      toast(t("machines-machinedetail.work_dir_reset_saved"), "ok");
    }
  };

  const badge = data ? sourceBadge(data.source, degraded) : null;
  const configErrorText = data?.error_code ? workDirConfigErrorMessage(data.error_code) : "";
  const showSaveError = Boolean(saveError && saveError.message !== disabledReason);
  const describedBy = [hintID, disabledReason ? reasonID : "", showSaveError ? errorID : ""]
    .filter(Boolean)
    .join(" ");

  return (
    <div
      data-testid="work-dir-setting"
      className="overflow-hidden rounded-card bg-surface shadow-card"
    >
      <div className="flex flex-col gap-3 px-4 py-3">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <label htmlFor={inputID} className="text-meta font-medium text-ink">
                {t("machines-machinedetail.work_dir_label")}
              </label>
              {badge && (
                <Pill size="sm" tone={badge.tone} wrap>
                  {badge.label}
                </Pill>
              )}
              <SettingMetaBadge kind="restart" />
            </div>
            <p id={hintID} className="mt-1 text-submeta leading-relaxed text-ink-3">
              {t("machines-machinedetail.work_dir_hint")}
            </p>
          </div>
        </div>

        {loading && !data && !isOffline && (
          <div className="py-1" data-testid="work-dir-loading">
            <Loading />
          </div>
        )}

        {!isOffline && !isUnsupported && loadError && !data && (
          <RowFailed
            text={loadError.message}
            retry={t("app.retry")}
            onRetry={refresh}
          />
        )}

        {data && (
          <div className="flex flex-col gap-2">
            <div className="flex flex-col gap-1 rounded-control bg-inset px-3 py-2 shadow-hairline sm:flex-row sm:items-baseline sm:gap-3">
              <span className="shrink-0 text-label text-ink-3">
                {t("machines-machinedetail.work_dir_effective")}
              </span>
              {data.effective ? (
                <code
                  data-testid="work-dir-effective"
                  className="min-w-0 flex-1 break-all font-mono text-meta text-ink select-text"
                >
                  {data.effective}
                </code>
              ) : (
                <span
                  data-testid="work-dir-effective"
                  className="min-w-0 flex-1 text-meta font-medium text-red"
                >
                  {t("machines-machinedetail.work_dir_effective_unavailable")}
                </span>
              )}
            </div>

            {(degraded || (data.error_code && !pendingRestart)) && (
              <div
                role="alert"
                data-testid="work-dir-degraded"
                className="flex items-start gap-2 rounded-control bg-red-tint px-3 py-2 text-submeta leading-relaxed text-red"
              >
                <Icon name="alert" size={14} className="mt-0.5 shrink-0" />
                <div className="min-w-0 flex-1">
                  <p className="font-medium">
                    {degraded
                      ? t("machines-machinedetail.work_dir_degraded_title")
                      : t("machines-machinedetail.work_dir_config_warning_title")}
                  </p>
                  {configErrorText && <p className="mt-0.5">{configErrorText}</p>}
                  {degraded && (
                    <p className="mt-0.5">{t("machines-machinedetail.work_dir_degraded_recovery")}</p>
                  )}
                </div>
              </div>
            )}

            {pendingRestart && (
              <div
                role="status"
                data-testid="work-dir-pending"
                className="flex items-start gap-2 rounded-control bg-orange-tint px-3 py-2 text-submeta leading-relaxed text-orange"
              >
                <Icon name="clock" size={14} className="mt-0.5 shrink-0" />
                <div className="min-w-0 flex-1">
                  <p className="font-medium">{t("machines-machinedetail.work_dir_pending_title")}</p>
                  <p className="mt-0.5 break-all">
                    {t("machines-machinedetail.work_dir_pending_body", { path: data.pending })}
                  </p>
                  <p className="mt-0.5">{t("machines-machinedetail.work_dir_pending_no_move")}</p>
                </div>
              </div>
            )}
          </div>
        )}

        {disabledReason && (
          <p
            id={reasonID}
            data-testid="work-dir-disabled-reason"
            className={cx(
              "rounded-control px-3 py-2 text-submeta leading-relaxed",
              isEnvOverride || isOffline || isUnsupported || isReadOnly
                ? "bg-inset text-ink-2 shadow-hairline"
                : "text-ink-3",
            )}
          >
            {disabledReason}
          </p>
        )}

        <form onSubmit={(e) => void onSubmit(e)} className="flex flex-col gap-2">
          <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
            <input
              id={inputID}
              type="text"
              value={draft}
              disabled={controlsDisabled}
              aria-invalid={saveError ? true : undefined}
              aria-describedby={describedBy || undefined}
              placeholder={t("machines-machinedetail.work_dir_placeholder")}
              spellCheck={false}
              autoComplete="off"
              onChange={(e) => {
                setDraft(e.target.value);
                setDirty(true);
                if (saveError) clearSaveError();
              }}
              className={cx(settingsInputClass, "min-w-0 flex-1 font-mono")}
            />
            <div className="flex shrink-0 flex-wrap items-center gap-2">
              <Button
                tone="primary"
                type="submit"
                disabled={!canSave}
                busy={saving === "save"}
                className="pointer-coarse:min-h-11"
              >
                {t("common.save")}
              </Button>
              <Button
                tone="secondary"
                type="button"
                disabled={!canReset}
                busy={saving === "reset"}
                onClick={() => void onReset()}
                className="pointer-coarse:min-h-11"
              >
                {t("machines-machinedetail.work_dir_reset")}
              </Button>
            </div>
          </div>

          {showSaveError && saveError && (
            <p
              id={errorID}
              role="alert"
              data-testid="work-dir-save-error"
              className="text-submeta leading-relaxed text-red"
            >
              {saveError.message}
            </p>
          )}
        </form>
      </div>
    </div>
  );
}
