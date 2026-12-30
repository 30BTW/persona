// Owner-only explicit Health ownership takeover UI embedded inside Extension Detail's lifecycle area.
// Default zero change: opening, installing or enabling never triggers POST claim; takeover runs only
// after an explicit read-only preflight check and a secondary owner confirmation dialog.
import { useCallback, useEffect, useId, useState } from "react";
import { formatNumber, t } from "../../i18n";
import { errorText, isAbort } from "../../lib/api";
import type { HubExtensionDetail } from "../../lib/extensions";
import { bytes } from "../../lib/format";
import {
  abortHealthClaim,
  createConfirmationToken,
  executeHealthClaim,
  extractClaimFailureRecovery,
  getHealthClaimPreflight,
  getHealthClaimRecovery,
  getHealthClaimStatus,
  guidanceOf,
  healthClaimCheckFix,
  healthClaimCheckLabel,
  healthClaimGuidanceLabel,
  healthClaimPhaseLabel,
  isHealthClaimSilentError,
  isOfficialHealthExtension,
  normalizeClaimState,
  reconnectHealthRecords,
  resumeHealthClaim,
  type HealthClaimView,
  type HealthMigrationBackupEvidence,
  type HealthMigrationRecoveryManifest,
} from "../../lib/health-claim";
import type { ScopedAssistantClient } from "../../lib/scoped-assistant-api";
import { Button, cx, Dialog, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Disclosure, Row, SettingsHint, settingsInputClass } from "./SettingsParts";
import { DisclosureRow } from "./integrations/primitives";

type LoadPhase = "idle" | "loading" | "ready" | "hidden" | "error";

const EMPTY_BACKUP: HealthMigrationBackupEvidence = {
  id: "",
  digest: "",
  verified: false,
  protected: false,
};

function hasBackupInput(backup: HealthMigrationBackupEvidence): boolean {
  return Boolean(backup.id.trim() || backup.digest.trim());
}

function diagnosticRows(view: HealthClaimView): { key: string; label: string; value: string }[] {
  const rows: { key: string; label: string; value: string }[] = [];
  const push = (key: string, label: string, value?: string | number | null) => {
    if (value === undefined || value === null || value === "") return;
    rows.push({ key, label, value: String(value) });
  };
  const targetGen =
    view.target?.installation_generation ||
    view.installation?.target.installation_generation ||
    view.preflight?.target.installation_generation ||
    view.recovery?.installation_generation;
  const spaceId =
    view.target?.space_id ||
    view.installation?.target.space_id ||
    view.preflight?.target.space_id ||
    view.recovery?.space_id;
  const pkgVersion =
    view.claim_evidence?.package_version ||
    view.installation?.target.package_version ||
    view.preflight?.target.package_version ||
    view.recovery?.package_version;
  const pkgDigest =
    view.claim_evidence?.package_digest ||
    view.installation?.target.package_digest ||
    view.preflight?.target.package_digest ||
    view.recovery?.package_digest;
  const sourceDigest = view.run?.source_digest || view.preflight?.source_digest || view.recovery?.source_digest;
  const verificationDigest = view.run?.verification_digest || view.recovery?.verification_digest;
  const targetDigest = view.run?.target_digest || view.recovery?.target_digest;
  const migrationId = view.run?.migration_id || view.recovery?.migration_id;
  const batchIndex = view.run?.last_batch_index ?? view.recovery?.last_batch_index;
  const recordCount = view.run?.record_count ?? view.recovery?.record_count;
  const failureStage = view.run?.failure_stage || view.recovery?.failure_stage;
  const errorClass = view.run?.error_class || view.recovery?.error_class;

  push("state", t("settings-extensions.health_claim_diag_state"), view.state);
  push("epoch", t("settings-extensions.health_claim_diag_epoch"), view.epoch);
  push("manager", t("settings-extensions.health_claim_diag_manager"), view.manager_id);
  push("generation", t("settings-extensions.health_claim_diag_generation"), targetGen && targetGen > 0 ? targetGen : undefined);
  push("space", t("settings-extensions.health_claim_diag_space"), spaceId);
  push("package_version", t("settings-extensions.health_claim_diag_package_version"), pkgVersion);
  push("package_digest", t("settings-extensions.health_claim_diag_package_digest"), pkgDigest);
  push("preflight_digest", t("settings-extensions.health_claim_diag_preflight_digest"), view.preflight?.digest);
  push("migration_id", t("settings-extensions.health_claim_diag_migration_id"), migrationId);
  push("phase", t("settings-extensions.health_claim_diag_phase"), view.run?.phase || view.recovery?.phase);
  push("batch", t("settings-extensions.health_claim_diag_batch"), migrationId ? batchIndex : undefined);
  push("records", t("settings-extensions.health_claim_diag_records"), migrationId ? recordCount : undefined);
  push("source_digest", t("settings-extensions.health_claim_diag_source_digest"), sourceDigest);
  push("verification_digest", t("settings-extensions.health_claim_diag_verification_digest"), verificationDigest);
  push("target_digest", t("settings-extensions.health_claim_diag_target_digest"), targetDigest);
  push("failure_stage", t("settings-extensions.health_claim_diag_failure_stage"), failureStage);
  push("error_class", t("settings-extensions.health_claim_diag_error_class"), errorClass);
  return rows;
}

export function HealthClaimSection({
  detail,
  client,
  editable,
  offline,
  onChanged,
}: {
  detail: HubExtensionDetail;
  client?: ScopedAssistantClient;
  editable: boolean;
  offline: boolean;
  onChanged?: () => void;
}) {
  const eligible = editable && isOfficialHealthExtension(detail);
  const disabled = detail.enabled === false;
  const [loadPhase, setLoadPhase] = useState<LoadPhase>(eligible ? "loading" : "hidden");
  const [loadError, setLoadError] = useState("");
  const [view, setView] = useState<HealthClaimView | null>(null);
  const [actionBusy, setActionBusy] = useState<"" | "preflight" | "claim" | "resume" | "abort" | "recovery" | "reconnect">("");
  const [actionError, setActionError] = useState("");
  const [actionNotice, setActionNotice] = useState("");
  const [failureRecovery, setFailureRecovery] = useState<{
    recovery?: HealthMigrationRecoveryManifest;
    guidance?: string[];
  } | null>(null);
  const [backup, setBackup] = useState<HealthMigrationBackupEvidence>(EMPTY_BACKUP);
  const [backupDirty, setBackupDirty] = useState(false);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [confirmAck, setConfirmAck] = useState(false);
  const [abortOpen, setAbortOpen] = useState(false);
  const [diagnosticsOpen, setDiagnosticsOpen] = useState(false);

  const backupIdField = useId();
  const backupDigestField = useId();
  const backupVerifiedField = useId();
  const backupProtectedField = useId();
  const confirmAckField = useId();

  const refreshStatus = useCallback(
    async (signal?: AbortSignal) => {
      if (!eligible) {
        setLoadPhase("hidden");
        setView(null);
        return;
      }
      setLoadError("");
      try {
        const next = await getHealthClaimStatus(detail.id, client, signal);
        if (signal?.aborted) return;
        setView(next);
        setLoadPhase("ready");
        return next;
      } catch (error) {
        if (isAbort(error) || signal?.aborted) return;
        if (isHealthClaimSilentError(error)) {
          setView(null);
          setLoadPhase("hidden");
          return;
        }
        setLoadError(errorText(error));
        setLoadPhase("error");
      }
    },
    [eligible, detail.id, client],
  );

  // Reset all transient preflight/dialog state when switching extension, manager, or installed version.
  useEffect(() => {
    setView(null);
    setActionError("");
    setActionNotice("");
    setFailureRecovery(null);
    setBackup(EMPTY_BACKUP);
    setBackupDirty(false);
    setConfirmOpen(false);
    setConfirmAck(false);
    setAbortOpen(false);
    setDiagnosticsOpen(false);
    if (!eligible) {
      setLoadPhase("hidden");
      return;
    }
    setLoadPhase("loading");
    const controller = new AbortController();
    void refreshStatus(controller.signal);
    return () => controller.abort();
  }, [eligible, detail.id, detail.version, detail.enabled, client?.key, refreshStatus]);

  if (!eligible || loadPhase === "hidden" || loadPhase === "loading" || loadPhase === "idle") {
    return null;
  }

  if (loadPhase === "error" && !view) {
    if (disabled) return null;
    return (
      <DisclosureRow
        icon="shield"
        anchor="health-claim"
        title={t("settings-extensions.health_claim_title")}
        summary={t("settings-extensions.health_claim_load_failed_summary")}
        tone="caution"
        testId="health-claim-disclosure"
      >
        <div className="divide-y divide-line">
          <SettingsHint alert>{t("settings-extensions.health_claim_load_failed", { error: loadError })}</SettingsHint>
          <Row label={t("settings-extensions.health_claim_retry_status")}>
            <Button tone="secondary" icon="retry" size="sm" disabled={offline} onClick={() => void refreshStatus()}>
              {t("settings-extensions.health_claim_retry_status")}
            </Button>
          </Row>
        </div>
      </DisclosureRow>
    );
  }

  if (!view) return null;

  const state = normalizeClaimState(view.state);
  const reconnect = state === "CLAIMED" ? view.reconnect : undefined;
  const blocker = state === "CLAIMED" ? view.reconnect_blocker : undefined;
  const needsReconnect = Boolean(reconnect || blocker);
  if (disabled && state !== "FROZEN" && !needsReconnect) return null;
  const preflight = view.preflight;
  const activeMigrationId = view.run?.migration_id || view.recovery?.migration_id || failureRecovery?.recovery?.migration_id || "";
  const effectiveRecovery = view.recovery ?? failureRecovery?.recovery;
  const guidance = guidanceOf({
    recovery_guidance: view.recovery_guidance,
    guidance: [...(view.guidance ?? []), ...(failureRecovery?.guidance ?? [])],
    recovery: effectiveRecovery,
  });
  const blockers = [...new Set([...(view.blockers ?? []), ...(preflight?.failed_checks ?? [])])];
  const needsBackup = Boolean(preflight && !preflight.empty_source);
  const backupFailed = blockers.includes("recoverable_protected_backup");
  const canOpenConfirm =
    state === "LEGACY" &&
    Boolean(view.claim_available && preflight?.ok && preflight.digest) &&
    !backupDirty &&
    !offline &&
    !actionBusy;
  const tables = view.run?.tables?.length ? view.run.tables : (view.migration_tables ?? []);
  const diagnostics = diagnosticRows({ ...view, recovery: effectiveRecovery });

  const updateBackup = (patch: Partial<HealthMigrationBackupEvidence>) => {
    setBackup((prev) => ({ ...prev, ...patch }));
    setBackupDirty(true);
  };

  // While the extension is off the section goes away with the last step, so the toast carries the first thing left to know.
  const toastDone = (text: string, codes?: string[] | null) =>
    toast(disabled && codes?.length ? `${text} · ${healthClaimGuidanceLabel(codes[0])}` : text, "ok");

  const runPreflight = async () => {
    if (offline || actionBusy) return;
    setActionBusy("preflight");
    setActionError("");
    setActionNotice("");
    setFailureRecovery(null);
    try {
      const next = await getHealthClaimPreflight(detail.id, hasBackupInput(backup) ? backup : null, client);
      setView(next);
      setBackupDirty(false);
    } catch (error) {
      if (!isAbort(error)) {
        setActionError(errorText(error));
        const extracted = extractClaimFailureRecovery(error);
        if (extracted) setFailureRecovery(extracted);
      }
    } finally {
      setActionBusy("");
    }
  };

  const runExecute = async () => {
    if (offline || actionBusy || !preflight?.ok || !preflight.digest || !confirmAck) return;
    setActionBusy("claim");
    setActionError("");
    setActionNotice("");
    setFailureRecovery(null);
    try {
      const result = await executeHealthClaim(
        detail.id,
        {
          preflight_digest: preflight.digest,
          confirmation_token: createConfirmationToken(),
          owner_assurance: "Owner explicitly confirmed Health extension takeover from Web settings.",
          available_bytes: preflight.available_bytes,
          ...(needsBackup && hasBackupInput(backup)
            ? {
                backup: {
                  id: backup.id.trim(),
                  digest: backup.digest.trim(),
                  verified: backup.verified,
                  protected: backup.protected,
                },
              }
            : {}),
        },
        client,
      );
      setConfirmOpen(false);
      setConfirmAck(false);
      if (result.claim) {
        setView(result.claim);
      } else {
        await refreshStatus();
      }
      if (result.guidance?.length) setFailureRecovery({ guidance: result.guidance });
      toast(t("settings-extensions.health_claim_completed_toast"), "ok");
      onChanged?.();
    } catch (error) {
      if (!isAbort(error)) {
        setConfirmOpen(false);
        setConfirmAck(false);
        setActionError(errorText(error));
        const extracted = extractClaimFailureRecovery(error);
        if (extracted) setFailureRecovery(extracted);
        await refreshStatus();
      }
    } finally {
      setActionBusy("");
    }
  };

  const runResume = async () => {
    if (offline || actionBusy) return;
    setActionBusy("resume");
    setActionError("");
    setActionNotice("");
    setFailureRecovery(null);
    try {
      const result = await resumeHealthClaim(detail.id, activeMigrationId || undefined, client);
      if (result.claim) {
        setView(result.claim);
      } else {
        await refreshStatus();
      }
      if (result.guidance?.length) setFailureRecovery({ guidance: result.guidance });
      toastDone(t("settings-extensions.health_claim_resumed_toast"), result.guidance);
      onChanged?.();
    } catch (error) {
      if (!isAbort(error)) {
        setActionError(errorText(error));
        const extracted = extractClaimFailureRecovery(error);
        if (extracted) setFailureRecovery(extracted);
        await refreshStatus();
      }
    } finally {
      setActionBusy("");
    }
  };

  const runAbort = async () => {
    if (offline || actionBusy) return;
    setActionBusy("abort");
    setActionError("");
    setActionNotice("");
    setFailureRecovery(null);
    try {
      const res = await abortHealthClaim(detail.id, activeMigrationId || undefined, client);
      setAbortOpen(false);
      setFailureRecovery({ recovery: res.recovery, guidance: res.guidance });
      setActionNotice(t("settings-extensions.health_claim_aborted_notice"));
      toastDone(t("settings-extensions.health_claim_aborted_toast"), res.guidance);
      await refreshStatus();
      onChanged?.();
    } catch (error) {
      if (!isAbort(error)) {
        setAbortOpen(false);
        setActionError(errorText(error));
        const extracted = extractClaimFailureRecovery(error);
        if (extracted) setFailureRecovery(extracted);
        await refreshStatus();
      }
    } finally {
      setActionBusy("");
    }
  };

  const runRefreshRecovery = async () => {
    if (offline || actionBusy) return;
    setActionBusy("recovery");
    setActionError("");
    try {
      const res = await getHealthClaimRecovery(detail.id, activeMigrationId || undefined, client);
      setView((prev) => (prev ? { ...prev, recovery: res.recovery, guidance: res.guidance ?? prev.guidance } : prev));
      setFailureRecovery({ recovery: res.recovery, guidance: res.guidance });
    } catch (error) {
      if (!isAbort(error)) setActionError(errorText(error));
    } finally {
      setActionBusy("");
    }
  };

  const runReconnect = async () => {
    if (!reconnect || actionBusy || offline) return;
    setActionBusy("reconnect");
    setActionError("");
    setActionNotice("");
    setFailureRecovery(null);
    try {
      await reconnectHealthRecords(detail.id, reconnect, client);
      await refreshStatus();
      onChanged?.();
    } catch (error) {
      if (!isAbort(error)) {
        // The restore may have committed before its reply was lost.
        const latest = await refreshStatus();
        if (!latest || latest.reconnect) setActionError(errorText(error));
      }
    } finally {
      setActionBusy("");
    }
  };

  const summaryText = needsReconnect
    ? t("settings-extensions.health_reconnect_summary")
    : state === "CLAIMED"
      ? t("settings-extensions.health_claim_summary_claimed")
      : state === "FROZEN"
        ? t("settings-extensions.health_claim_summary_frozen")
        : t("settings-extensions.health_claim_summary_legacy");

  const badgeNode = needsReconnect ? (
    <Pill tone="orange">{t("settings-extensions.health_reconnect_badge")}</Pill>
  ) : state === "CLAIMED" ? (
    <Pill tone="green">{t("settings-extensions.health_claim_badge_claimed")}</Pill>
  ) : state === "FROZEN" ? (
    <Pill tone="orange">{t("settings-extensions.health_claim_badge_frozen")}</Pill>
  ) : (
    <Pill>{t("settings-extensions.health_claim_badge_legacy")}</Pill>
  );

  const disclosureTone = needsReconnect || state === "FROZEN" ? "caution" : state === "CLAIMED" ? "positive" : "default";
  const targetVersion =
    preflight?.target.package_version ||
    view.claim_evidence?.package_version ||
    view.installation?.target.package_version ||
    detail.version ||
    t("settings-extensions.not_provided");

  return (
    <>
      <DisclosureRow
        icon="shield"
        anchor="health-claim"
        title={t("settings-extensions.health_claim_title")}
        summary={summaryText}
        badge={badgeNode}
        tone={disclosureTone}
        autoOpen={state === "FROZEN" || needsReconnect}
        testId="health-claim-disclosure"
      >
        <div className="divide-y divide-line" data-health-claim-panel data-health-claim-state={state}>
          {/* Plain-language status explanation */}
          <div className="flex flex-col gap-2 px-4 py-3">
            <p className="text-meta leading-relaxed text-ink">
              {needsReconnect
                ? blocker || t("settings-extensions.health_reconnect_description")
                : state === "CLAIMED"
                  ? t("settings-extensions.health_claim_desc_claimed")
                  : state === "FROZEN"
                    ? t("settings-extensions.health_claim_desc_frozen")
                    : t("settings-extensions.health_claim_desc_legacy")}
            </p>
            {reconnect && (
              <Button
                tone="primary"
                size="sm"
                className="touch-hit self-start"
                busy={actionBusy === "reconnect"}
                disabled={offline || Boolean(actionBusy)}
                onClick={() => void runReconnect()}
                testId="health-reconnect"
              >
                {t("settings-extensions.health_reconnect_action")}
              </Button>
            )}
            {state === "LEGACY" && (
              <p className="text-submeta leading-relaxed text-ink-3">
                {t("settings-extensions.health_claim_default_zero_change")}
              </p>
            )}
            {actionNotice && (
              <p role="status" className="rounded-control bg-green-tint px-3 py-2 text-label leading-relaxed text-green">
                {actionNotice}
              </p>
            )}
            {actionError && (
              <p role="alert" className="rounded-control bg-red-tint px-3 py-2 text-label leading-relaxed break-words text-red">
                {actionError}
              </p>
            )}
          </div>

          {/* LEGACY state: preflight check + readiness summary + explicit takeover button */}
          {state === "LEGACY" && (
            <div className="flex flex-col gap-3 px-4 py-3" data-health-claim-legacy>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="min-w-0 flex-1">
                  <div className="text-meta font-medium text-ink">
                    {t("settings-extensions.health_claim_preflight_heading")}
                  </div>
                  <div className="mt-0.5 text-submeta leading-snug text-ink-3">
                    {t("settings-extensions.health_claim_preflight_hint")}
                  </div>
                </div>
                <Button
                  tone="secondary"
                  size="sm"
                  icon="retry"
                  className="whitespace-nowrap"
                  busy={actionBusy === "preflight"}
                  disabled={offline || Boolean(actionBusy)}
                  testId="health-claim-preflight-btn"
                  onClick={() => void runPreflight()}
                >
                  {preflight
                    ? t("settings-extensions.health_claim_recheck_action")
                    : t("settings-extensions.health_claim_preflight_action")}
                </Button>
              </div>

              {/* Pre-preflight blockers (e.g. missing grants, unofficial installation, migration service off) */}
              {!preflight && blockers.length > 0 && (
                <div className="rounded-card bg-orange-tint px-3 py-2.5" data-health-claim-blockers>
                  <div className="text-label font-medium text-orange">
                    {t("settings-extensions.health_claim_blockers_title")}
                  </div>
                  <ul className="mt-1.5 flex flex-col gap-1">
                    {blockers.map((code) => (
                      <li key={code} className="flex items-start gap-2 text-label leading-snug text-ink">
                        <Icon name="x" size={13} className="mt-0.5 shrink-0 text-red" />
                        <span className="min-w-0 flex-1 break-words">{healthClaimCheckLabel(code)}</span>
                      </li>
                    ))}
                  </ul>
                </div>
              )}

              {/* Live preflight report */}
              {preflight && (
                <div
                  className="flex flex-col gap-3 rounded-card bg-surface p-3 shadow-hairline"
                  data-health-claim-preflight-report
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="text-meta font-medium text-ink">
                      {t("settings-extensions.health_claim_report_title")}
                    </span>
                    <Pill tone={preflight.ok && view.claim_available ? "green" : "orange"}>
                      {preflight.ok && view.claim_available
                        ? t("settings-extensions.health_claim_ready_badge")
                        : t("settings-extensions.health_claim_blocked_badge")}
                    </Pill>
                  </div>

                  {/* What will be migrated / empty-space explanation */}
                  {preflight.empty_source ? (
                    <div
                      className="flex items-start gap-2 rounded-control bg-green-tint px-3 py-2 text-label leading-relaxed text-green"
                      data-health-claim-empty-source
                    >
                      <Icon name="check" size={14} className="mt-0.5 shrink-0" />
                      <span className="min-w-0 flex-1">
                        {t("settings-extensions.health_claim_empty_source_note")}
                      </span>
                    </div>
                  ) : (
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-3" data-health-claim-inventory>
                      <div className="rounded-control bg-inset px-3 py-2">
                        <div className="text-submeta text-ink-3">
                          {t("settings-extensions.health_claim_inventory_rows")}
                        </div>
                        <div className="mt-0.5 text-meta font-medium text-ink tabular-nums">
                          {preflight.source_rows > 0
                            ? t("settings-extensions.health_claim_rows_value", {
                                count: preflight.source_rows,
                                formatted: formatNumber(preflight.source_rows),
                              })
                            : t("settings-extensions.health_claim_settings_only_value")}
                        </div>
                      </div>
                      <div className="rounded-control bg-inset px-3 py-2">
                        <div className="text-submeta text-ink-3">
                          {t("settings-extensions.health_claim_inventory_data_size")}
                        </div>
                        <div className="mt-0.5 text-meta font-medium text-ink tabular-nums">
                          {bytes(preflight.source_relation_bytes)}
                        </div>
                      </div>
                      <div className="rounded-control bg-inset px-3 py-2">
                        <div className="text-submeta text-ink-3">
                          {t("settings-extensions.health_claim_inventory_disk")}
                        </div>
                        <div className="mt-0.5 text-meta font-medium text-ink tabular-nums">
                          {t("settings-extensions.health_claim_disk_summary", {
                            available: bytes(preflight.available_bytes),
                            required: bytes(preflight.required_free_bytes),
                          })}
                        </div>
                      </div>
                    </div>
                  )}

                  {tables.length > 0 && (
                    <p className="text-submeta leading-snug text-ink-3">
                      {t("settings-extensions.health_claim_tables_summary", { count: tables.length })}
                    </p>
                  )}

                  {/* Prerequisites checklist */}
                  {preflight.checks.length > 0 && (
                    <ul className="flex flex-col gap-1.5" data-health-claim-checks>
                      {preflight.checks.map((check) => (
                        <li
                          key={check.id}
                          data-health-claim-check={check.id}
                          data-passed={String(check.passed)}
                          className="flex items-start gap-2 text-label leading-snug"
                        >
                          <Icon
                            name={check.passed ? "check" : "x"}
                            size={13}
                            stroke={2.4}
                            className={cx("mt-0.5 shrink-0", check.passed ? "text-green" : "text-red")}
                          />
                          <span className={cx("min-w-0 flex-1 break-words", check.passed ? "text-ink-2" : "font-medium text-red")}>
                            {healthClaimCheckLabel(check.id)}
                            {!check.passed && healthClaimCheckFix(check.id) && (
                              <span className="block font-normal text-ink-2" data-health-claim-fix={check.id}>
                                {healthClaimCheckFix(check.id)}
                              </span>
                            )}
                          </span>
                        </li>
                      ))}
                    </ul>
                  )}

                  {/* Unlisted failed blockers when checks array omits them */}
                  {preflight.checks.length === 0 && blockers.length > 0 && (
                    <ul className="flex flex-col gap-1.5" data-health-claim-blockers>
                      {blockers.map((code) => (
                        <li key={code} className="flex items-start gap-2 text-label leading-snug font-medium text-red">
                          <Icon name="x" size={13} stroke={2.4} className="mt-0.5 shrink-0 text-red" />
                          <span className="min-w-0 flex-1 break-words">{healthClaimCheckLabel(code)}</span>
                        </li>
                      ))}
                    </ul>
                  )}

                  {/* Backup evidence inputs for non-empty legacy datasets */}
                  {needsBackup && (backupFailed || hasBackupInput(backup)) && (
                    <div
                      className="flex flex-col gap-2.5 rounded-control bg-inset p-3 shadow-hairline"
                      data-health-claim-backup-form
                    >
                      <div className="text-label font-medium text-ink">
                        {t("settings-extensions.health_claim_backup_heading")}
                      </div>
                      <p className="text-submeta leading-snug text-ink-3">
                        {t("settings-extensions.health_claim_backup_hint")}
                      </p>
                      <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                        <label htmlFor={backupIdField} className="flex flex-col gap-1">
                          <span className="text-submeta text-ink-2">
                            {t("settings-extensions.health_claim_backup_id_label")}
                          </span>
                          <input
                            id={backupIdField}
                            type="text"
                            value={backup.id}
                            disabled={offline || Boolean(actionBusy)}
                            placeholder={t("settings-extensions.health_claim_backup_id_placeholder")}
                            className={settingsInputClass}
                            onChange={(e) => updateBackup({ id: e.target.value })}
                          />
                        </label>
                        <label htmlFor={backupDigestField} className="flex flex-col gap-1">
                          <span className="text-submeta text-ink-2">
                            {t("settings-extensions.health_claim_backup_digest_label")}
                          </span>
                          <input
                            id={backupDigestField}
                            type="text"
                            value={backup.digest}
                            disabled={offline || Boolean(actionBusy)}
                            placeholder={t("settings-extensions.health_claim_backup_digest_placeholder")}
                            className={settingsInputClass}
                            onChange={(e) => updateBackup({ digest: e.target.value })}
                          />
                        </label>
                      </div>
                      <div className="flex flex-wrap gap-x-4 gap-y-2">
                        <label htmlFor={backupVerifiedField} className="flex items-center gap-2 text-label text-ink-2">
                          <input
                            id={backupVerifiedField}
                            type="checkbox"
                            checked={backup.verified}
                            disabled={offline || Boolean(actionBusy)}
                            onChange={(e) => updateBackup({ verified: e.target.checked })}
                          />
                          <span>{t("settings-extensions.health_claim_backup_verified")}</span>
                        </label>
                        <label htmlFor={backupProtectedField} className="flex items-center gap-2 text-label text-ink-2">
                          <input
                            id={backupProtectedField}
                            type="checkbox"
                            checked={backup.protected}
                            disabled={offline || Boolean(actionBusy)}
                            onChange={(e) => updateBackup({ protected: e.target.checked })}
                          />
                          <span>{t("settings-extensions.health_claim_backup_protected")}</span>
                        </label>
                      </div>
                      <div className="flex justify-end">
                        <Button
                          tone="secondary"
                          size="sm"
                          icon="retry"
                          className="whitespace-nowrap"
                          busy={actionBusy === "preflight"}
                          disabled={offline || Boolean(actionBusy) || !backup.id.trim() || !backup.digest.trim()}
                          testId="health-claim-recheck-backup-btn"
                          onClick={() => void runPreflight()}
                        >
                          {t("settings-extensions.health_claim_recheck_with_backup")}
                        </Button>
                      </div>
                    </div>
                  )}
                </div>
              )}

              {/* Primary explicit takeover action */}
              <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                <p className="min-w-0 flex-1 text-submeta leading-snug text-ink-3">
                  {t("settings-extensions.health_claim_irreversible_short")}
                </p>
                <Button
                  tone="primary"
                  size="sm"
                  icon="shield"
                  className="whitespace-nowrap"
                  disabled={!canOpenConfirm}
                  testId="health-claim-open-confirm-btn"
                  onClick={() => {
                    setConfirmAck(false);
                    setConfirmOpen(true);
                  }}
                >
                  {t("settings-extensions.health_claim_start_action")}
                </Button>
              </div>
            </div>
          )}

          {/* FROZEN state: paused migration recovery guidance + resume & abort actions */}
          {state === "FROZEN" && (
            <div className="flex flex-col gap-3 px-4 py-3" data-health-claim-frozen>
              <div className="rounded-card bg-orange-tint px-3 py-2.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-label font-medium text-orange">
                    {t("settings-extensions.health_claim_frozen_heading")}
                  </span>
                  {(view.run?.phase || effectiveRecovery?.phase) && (
                    <Pill tone="orange">{healthClaimPhaseLabel(view.run?.phase || effectiveRecovery?.phase)}</Pill>
                  )}
                </div>
                <p className="mt-1 text-label leading-relaxed text-ink-2">
                  {t("settings-extensions.health_claim_frozen_detail")}
                </p>
              </div>

              {guidance.length > 0 && (
                <div className="flex flex-col gap-1.5" data-health-claim-guidance>
                  <div className="text-label font-medium text-ink">
                    {t("settings-extensions.health_claim_recovery_heading")}
                  </div>
                  <ul className="flex flex-col gap-1">
                    {guidance.map((code) => (
                      <li key={code} className="flex items-start gap-2 text-label leading-snug text-ink-2">
                        <Icon name="info" size={13} className="mt-0.5 shrink-0 text-ink-3" />
                        <span className="min-w-0 flex-1 break-words">{healthClaimGuidanceLabel(code)}</span>
                      </li>
                    ))}
                  </ul>
                </div>
              )}

              <div className="flex flex-wrap items-center justify-end gap-2">
                {activeMigrationId && (
                  <Button
                    tone="quiet"
                    size="sm"
                    icon="retry"
                    className="whitespace-nowrap"
                    busy={actionBusy === "recovery"}
                    disabled={offline || Boolean(actionBusy)}
                    testId="health-claim-refresh-recovery-btn"
                    onClick={() => void runRefreshRecovery()}
                  >
                    {t("settings-extensions.health_claim_refresh_recovery")}
                  </Button>
                )}
                <Button
                  tone="secondary"
                  size="sm"
                  className="whitespace-nowrap text-red"
                  disabled={offline || Boolean(actionBusy)}
                  testId="health-claim-abort-open-btn"
                  onClick={() => setAbortOpen(true)}
                >
                  {t("settings-extensions.health_claim_abort_action")}
                </Button>
                <Button
                  tone="primary"
                  size="sm"
                  className="whitespace-nowrap"
                  busy={actionBusy === "resume"}
                  disabled={offline || Boolean(actionBusy)}
                  testId="health-claim-resume-btn"
                  onClick={() => void runResume()}
                >
                  {t("settings-extensions.health_claim_resume_action")}
                </Button>
              </div>
            </div>
          )}

          {/* CLAIMED state: clear active ownership summary */}
          {state === "CLAIMED" && !needsReconnect && (
            <div className="flex flex-col gap-2 px-4 py-3" data-health-claim-claimed>
              <div className="flex items-start gap-2 rounded-control bg-green-tint px-3 py-2 text-label leading-relaxed text-green">
                <Icon name="check" size={14} stroke={2.4} className="mt-0.5 shrink-0" />
                <span className="min-w-0 flex-1">
                  {t("settings-extensions.health_claim_claimed_note", { version: targetVersion })}
                </span>
              </div>
            </div>
          )}

          {/* Guidance in non-FROZEN states: after a failed execute, or beside a finished takeover whose program is not up.
              A needed reconnect comes first: until it is done, earlier advice does not help. */}
          {state !== "FROZEN" && !needsReconnect && failureRecovery && guidance.length > 0 && (
            <div className="flex flex-col gap-1.5 px-4 py-3" data-health-claim-guidance>
              {state !== "CLAIMED" && (
                <div className="text-label font-medium text-ink">
                  {t("settings-extensions.health_claim_recovery_heading")}
                </div>
              )}
              <ul className="flex flex-col gap-1">
                {guidance.map((code) => (
                  <li key={code} className="flex items-start gap-2 text-label leading-snug text-ink-2">
                    <Icon name="info" size={13} className="mt-0.5 shrink-0 text-ink-3" />
                    <span className="min-w-0 flex-1 break-words">{healthClaimGuidanceLabel(code)}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}

          {/* Collapsed-by-default advanced technical diagnostics */}
          <div className="px-4 py-3" data-health-claim-diagnostics>
            <Disclosure
              title={t("settings-extensions.health_claim_diagnostics_title")}
              badge={activeMigrationId || undefined}
              open={diagnosticsOpen}
              onToggle={() => setDiagnosticsOpen((prev) => !prev)}
            >
              <div className="divide-y divide-line overflow-hidden rounded-control bg-surface shadow-hairline">
                {diagnostics.map((item) => (
                  <Row key={item.key} label={item.label} mono wrapValue>
                    <span className="min-w-0 break-all select-text">{item.value}</span>
                  </Row>
                ))}
                {tables.length > 0 && (
                  <div className="flex flex-col gap-1.5 px-4 py-2.5">
                    <div className="text-label text-ink-2">
                      {t("settings-extensions.health_claim_diag_tables")}
                    </div>
                    <div className="flex flex-wrap gap-1">
                      {tables.map((table) => (
                        <span
                          key={table}
                          className="rounded-control bg-inset px-2 py-0.5 font-mono text-submeta text-ink-2 shadow-hairline select-text"
                        >
                          {table}
                        </span>
                      ))}
                    </div>
                  </div>
                )}
              </div>
            </Disclosure>
          </div>
        </div>
      </DisclosureRow>

      {/* Secondary explicit confirmation dialog before POST /health-claim */}
      {confirmOpen && preflight && (
        <Dialog
          open
          width={440}
          title={t("settings-extensions.health_claim_confirm_title")}
          onClose={() => !actionBusy && setConfirmOpen(false)}
          footer={
            <>
              <Button tone="quiet" disabled={Boolean(actionBusy)} onClick={() => setConfirmOpen(false)}>
                {t("common.cancel")}
              </Button>
              <Button
                tone="primary"
                busy={actionBusy === "claim"}
                disabled={!confirmAck || offline || Boolean(actionBusy)}
                testId="health-claim-confirm-submit-btn"
                onClick={() => void runExecute()}
              >
                {t("settings-extensions.health_claim_confirm_submit")}
              </Button>
            </>
          }
        >
          <div className="flex flex-col gap-3">
            <p className="text-meta leading-relaxed text-ink-2">
              {preflight.empty_source
                ? t("settings-extensions.health_claim_confirm_body_empty", { version: targetVersion })
                : preflight.source_rows > 0
                  ? t("settings-extensions.health_claim_confirm_body_rows", {
                      count: preflight.source_rows,
                      formatted: formatNumber(preflight.source_rows),
                      version: targetVersion,
                    })
                  : t("settings-extensions.health_claim_confirm_body_settings", { version: targetVersion })}
            </p>
            <p className="rounded-control bg-orange-tint px-3 py-2 text-label leading-relaxed text-orange">
              {t("settings-extensions.health_claim_confirm_irreversible")}
            </p>
            <label htmlFor={confirmAckField} className="flex items-start gap-2.5 text-label leading-snug text-ink">
              <input
                id={confirmAckField}
                type="checkbox"
                checked={confirmAck}
                disabled={Boolean(actionBusy)}
                data-testid="health-claim-confirm-checkbox"
                className="mt-0.5"
                onChange={(e) => setConfirmAck(e.target.checked)}
              />
              <span>{t("settings-extensions.health_claim_confirm_ack")}</span>
            </label>
          </div>
        </Dialog>
      )}

      {/* Confirmation dialog before POST /health-claim/abort */}
      {abortOpen && (
        <Dialog
          open
          width={420}
          title={t("settings-extensions.health_claim_abort_title")}
          onClose={() => !actionBusy && setAbortOpen(false)}
          footer={
            <>
              <Button tone="quiet" disabled={Boolean(actionBusy)} onClick={() => setAbortOpen(false)}>
                {t("common.cancel")}
              </Button>
              <Button
                tone="danger"
                busy={actionBusy === "abort"}
                disabled={offline || Boolean(actionBusy)}
                testId="health-claim-abort-confirm-btn"
                onClick={() => void runAbort()}
              >
                {t("settings-extensions.health_claim_abort_confirm")}
              </Button>
            </>
          }
        >
          <p className="text-meta leading-relaxed text-ink-2">
            {t("settings-extensions.health_claim_abort_body")}
          </p>
        </Dialog>
      )}
    </>
  );
}
