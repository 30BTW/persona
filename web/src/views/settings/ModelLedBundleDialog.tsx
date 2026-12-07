import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import {
  alreadyMetBundleSettingsCount,
  applyModelLedBundle,
  defaultSelectedDirectoryKeys,
  defaultSelectedSettingKeys,
  pendingBundleSettings,
  pinnedBundleSettingsCount,
  type ModelLedBundleApplyResult,
  type ModelLedBundleDirectoryItem,
  type ModelLedBundlePreview,
  type ModelLedBundleSettingItem,
  type ModelLedBundleSettingKey,
} from "../../lib/model-led-bundle";
import { Button, cx, Dialog, Pill, toast } from "../../ui/atoms";

function formatSettingValue(item: ModelLedBundleSettingItem, raw: string): string {
  if (item.value_kind === "bool") {
    return t(raw === "true" ? "settings-assistantsettings.model_led_bundle_value_on" : "settings-assistantsettings.model_led_bundle_value_off");
  }
  if (item.value_kind === "minutes") {
    const mins = Number(raw);
    if (!Number.isFinite(mins) || mins <= 0) return t("settings-assistantsettings.model_led_bundle_value_immediate");
    return t("settings-assistantsettings.model_led_bundle_value_minutes", { minutes: mins });
  }
  if (item.key === "agent_card_supervision") {
    if (raw === "off" || raw === "main_only" || raw === "supervised" || raw === "all") {
      return t(`settings-assistantsettings.agent_card_supervision_${raw}`);
    }
    return raw;
  }
  if (item.key === "auto_supervision_mode") {
    if (raw === "all" || raw === "outcomes" || raw === "off") {
      return t(`settings-assistantsettings.auto_supervision_mode_${raw}`);
    }
    return raw;
  }
  return raw;
}

function settingLabel(key: ModelLedBundleSettingKey): string {
  switch (key) {
    case "agent_card_supervision":
      return t("settings-assistantsettings.model_led_bundle_setting_agent_card_supervision");
    case "task_lessons":
      return t("settings-assistantsettings.model_led_bundle_setting_task_lessons");
    case "auto_supervision_mode":
      return t("settings-assistantsettings.model_led_bundle_setting_auto_supervision_mode");
    case "autopull_idle_directions":
      return t("settings-assistantsettings.model_led_bundle_setting_autopull_idle_directions");
    case "supervision_batch_minutes":
      return t("settings-assistantsettings.model_led_bundle_setting_supervision_batch_minutes");
  }
}

function settingHint(key: ModelLedBundleSettingKey): string {
  switch (key) {
    case "agent_card_supervision":
      return t("settings-assistantsettings.model_led_bundle_setting_agent_card_supervision_hint");
    case "task_lessons":
      return t("settings-assistantsettings.model_led_bundle_setting_task_lessons_hint");
    case "auto_supervision_mode":
      return t("settings-assistantsettings.model_led_bundle_setting_auto_supervision_mode_hint");
    case "autopull_idle_directions":
      return t("settings-assistantsettings.model_led_bundle_setting_autopull_idle_directions_hint");
    case "supervision_batch_minutes":
      return t("settings-assistantsettings.model_led_bundle_setting_supervision_batch_minutes_hint");
  }
}

export function ModelLedBundleDialog({
  open,
  manager,
  preview,
  onClose,
  onApplied,
}: {
  open: boolean;
  manager: string;
  preview: ModelLedBundlePreview | null;
  onClose: () => void;
  onApplied: (result: ModelLedBundleApplyResult) => void;
}) {
  const [selectedSettings, setSelectedSettings] = useState<Set<ModelLedBundleSettingKey>>(() => new Set());
  const [selectedDirs, setSelectedDirs] = useState<Set<string>>(() => new Set());
  const [busyMode, setBusyMode] = useState<null | "apply" | "mode_only">(null);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!open || !preview) return;
    setSelectedSettings(new Set(defaultSelectedSettingKeys(preview)));
    setSelectedDirs(new Set(defaultSelectedDirectoryKeys(preview)));
    setError("");
    setBusyMode(null);
  }, [open, preview]);

  const pendingSettings = useMemo(() => (preview ? pendingBundleSettings(preview) : []), [preview]);
  const alreadyMetCount = useMemo(() => (preview ? alreadyMetBundleSettingsCount(preview) : 0), [preview]);
  const pinnedCount = useMemo(() => (preview ? pinnedBundleSettingsCount(preview) : 0), [preview]);
  const directories: ModelLedBundleDirectoryItem[] = preview?.directories ?? [];
  const selectedCount = selectedSettings.size + selectedDirs.size;
  const isTuning = preview?.policy_already_met === true;
  const busy = busyMode !== null;

  const toggleSetting = (key: ModelLedBundleSettingKey) => {
    setSelectedSettings((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const toggleDir = (key: string) => {
    setSelectedDirs((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const submit = async (modeOnly: boolean) => {
    if (!preview || busy) return;
    setBusyMode(modeOnly ? "mode_only" : "apply");
    setError("");
    try {
      const settingKeys = modeOnly
        ? []
        : pendingSettings.filter((item) => selectedSettings.has(item.key)).map((item) => item.key);
      const directoryKeys = modeOnly
        ? []
        : directories.filter((dir) => selectedDirs.has(dir.key)).map((dir) => dir.key);
      const result = await applyModelLedBundle(manager, {
        setting_keys: settingKeys,
        directory_keys: directoryKeys,
      });
      if (result.manager !== manager || result.orchestration_policy !== "model_led") {
        throw new Error(t("settings-assistantsettings.orchestration_policy_unconfirmed"));
      }
      toast(t("settings-assistantsettings.model_led_bundle_saved_toast"), "ok");
      onApplied(result);
      onClose();
    } catch (err) {
      const msg = t("settings-assistantsettings.save_failed", { error: errorText(err) });
      setError(msg);
      toast(msg, "error");
    } finally {
      setBusyMode(null);
    }
  };

  const title = isTuning
    ? t("settings-assistantsettings.model_led_bundle_title_tune")
    : t("settings-assistantsettings.model_led_bundle_title_switch");

  const primaryLabel = isTuning
    ? t("settings-assistantsettings.model_led_bundle_apply_selected", { count: selectedCount })
    : selectedCount > 0
      ? t("settings-assistantsettings.model_led_bundle_enable_apply", { count: selectedCount })
      : t("settings-assistantsettings.model_led_bundle_mode_only");

  return (
    <Dialog
      open={open && preview !== null}
      onClose={() => { if (!busy) onClose(); }}
      title={title}
      width={540}
      footer={
        <div className="flex flex-wrap items-center justify-end gap-2">
          <Button tone="quiet" disabled={busy} onClick={onClose}>
            {t("common.cancel")}
          </Button>
          {!isTuning && selectedCount > 0 && (
            <Button
              tone="secondary"
              busy={busyMode === "mode_only"}
              disabled={busy}
              onClick={() => void submit(true)}
            >
              {t("settings-assistantsettings.model_led_bundle_mode_only")}
            </Button>
          )}
          <Button
            tone="primary"
            busy={busyMode === "apply"}
            disabled={busy || (isTuning && selectedCount === 0)}
            onClick={() => void submit(false)}
          >
            {primaryLabel}
          </Button>
        </div>
      }
    >
      {preview && (
        <div className="space-y-4" data-model-led-bundle-dialog="">
          <p className="text-meta leading-relaxed text-ink-2">
            {isTuning
              ? t("settings-assistantsettings.model_led_bundle_intro_tune")
              : t("settings-assistantsettings.model_led_bundle_intro_switch")}
          </p>

          <section className="space-y-2" aria-label={t("settings-assistantsettings.model_led_bundle_section_settings")}>
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <h3 className="text-label font-medium text-ink-3">
                {t("settings-assistantsettings.model_led_bundle_section_settings")}
              </h3>
              {alreadyMetCount > 0 && (
                <span className="text-submeta text-ink-3">
                  {t("settings-assistantsettings.model_led_bundle_already_met", { count: alreadyMetCount })}
                </span>
              )}
            </div>

            {pendingSettings.length === 0 ? (
              <p className="rounded-control bg-inset px-3 py-2 text-meta text-ink-3">
                {t("settings-assistantsettings.model_led_bundle_all_settings_met")}
              </p>
            ) : (
              <div className="divide-y divide-line overflow-hidden rounded-card border border-line bg-inset">
                {pendingSettings.map((item) => {
                  const checked = selectedSettings.has(item.key);
                  return (
                    <label
                      key={item.key}
                      className={cx(
                        "flex cursor-pointer items-start gap-3 px-3 py-2.5 transition-colors hover:bg-hover",
                        busy && "cursor-default opacity-60",
                      )}
                    >
                      <input
                        type="checkbox"
                        className="mt-1 size-3.5 shrink-0 accent-[var(--accent)]"
                        checked={checked}
                        disabled={busy}
                        onChange={() => toggleSetting(item.key)}
                        data-bundle-setting={item.key}
                      />
                      <span className="min-w-0 flex-1 space-y-1">
                        <span className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1">
                          <span className="text-meta font-medium text-ink">{settingLabel(item.key)}</span>
                          <span className="inline-flex items-center gap-1 rounded-chip bg-surface px-2 py-0.5 text-submeta text-ink-2 shadow-hairline">
                            <span>{formatSettingValue(item, item.current)}</span>
                            <span aria-hidden="true" className="text-ink-3">→</span>
                            <span className="font-medium text-accent-ink">{formatSettingValue(item, item.recommended)}</span>
                          </span>
                        </span>
                        <span className="block text-submeta leading-relaxed text-ink-3">
                          {settingHint(item.key)}
                        </span>
                      </span>
                    </label>
                  );
                })}
              </div>
            )}

            {pinnedCount > 0 && (
              <p className="text-submeta text-ink-3">
                {t("settings-assistantsettings.model_led_bundle_pinned", { count: pinnedCount })}
              </p>
            )}
          </section>

          <section className="space-y-2" aria-label={t("settings-assistantsettings.model_led_bundle_section_dirs")}>
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <h3 className="text-label font-medium text-ink-3">
                {t("settings-assistantsettings.model_led_bundle_section_dirs")}
              </h3>
              {preview.already_trusted_count > 0 && (
                <span className="text-submeta text-ink-3">
                  {t("settings-assistantsettings.model_led_bundle_dirs_already_trusted", { count: preview.already_trusted_count })}
                </span>
              )}
            </div>

            {directories.length === 0 ? (
              <p className="rounded-control bg-inset px-3 py-2 text-meta text-ink-3">
                {t("settings-assistantsettings.model_led_bundle_dirs_empty")}
              </p>
            ) : (
              <div className="divide-y divide-line overflow-hidden rounded-card border border-line bg-inset">
                {directories.map((dir) => {
                  const checked = selectedDirs.has(dir.key);
                  return (
                    <label
                      key={dir.key}
                      className={cx(
                        "flex cursor-pointer items-start gap-3 px-3 py-2.5 transition-colors hover:bg-hover",
                        busy && "cursor-default opacity-60",
                      )}
                    >
                      <input
                        type="checkbox"
                        className="mt-1 size-3.5 shrink-0 accent-[var(--accent)]"
                        checked={checked}
                        disabled={busy}
                        onChange={() => toggleDir(dir.key)}
                        data-bundle-dir={dir.key}
                      />
                      <span className="min-w-0 flex-1 space-y-0.5">
                        <span className="flex flex-wrap items-center gap-1.5">
                          <span className="text-meta font-medium text-ink">{dir.machine_name}</span>
                          {dir.project && (
                            <span className="text-submeta text-ink-2">· {dir.project}</span>
                          )}
                          {!dir.online && (
                            <Pill>{t("settings-assistantsettings.model_led_bundle_dir_offline")}</Pill>
                          )}
                        </span>
                        <span className="block break-all font-mono text-submeta text-ink-3">
                          {dir.directory}
                        </span>
                      </span>
                    </label>
                  );
                })}
              </div>
            )}

            {preview.skipped_offline_count > 0 && (
              <p className="text-submeta text-ink-3">
                {t("settings-assistantsettings.model_led_bundle_dirs_skipped_offline", { count: preview.skipped_offline_count })}
              </p>
            )}
          </section>

          {error && (
            <p role="alert" className="text-submeta text-red">
              {error}
            </p>
          )}
        </div>
      )}
    </Dialog>
  );
}
