// Settings v2 System & Integrations domain pages (#23508 PR 4):
// - IntegrationsPage: preserves lazy Integrations boundary, split-pane layout, onPageWide reset, and back callbacks.
// - ModulesPage: module toggles (lazy ConfigurationForm) + in-place subpages (dedicated VoiceMeetingsSubpage,
//   weekly-review, task-workspace via ModuleSettingsPage) without mounting the monolithic AssistantSettings.
// - DevicesPage: integrates paired Devices, DesktopSettings, This Browser (About), and local device preference guidance.
// - HubPage: integrates HubSettings, HubList, RecoverySettings subpage, AgentGroup, and About Persona / DevModeRows.
// - LabsPage: official one-click Settings v2 rollback card + lazy LabsSettings boundary.
import { Suspense, useCallback, useEffect, useState, useSyncExternalStore } from "react";
import { moduleFeaturesSource } from "../../core/module-features";
import { ModuleSettingsPage } from "../../core/ModuleSettingsPage";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { applyAssistantDictationConfig, type DictationMode } from "../../lib/dictation-config";
import type { HubExtension } from "../../lib/extensions";
import { lazyPage } from "../../lib/lazy-page";
import { MANAGER_HEADER, sameManager, shownManager, useKnownDefault } from "../../lib/manager-choice";
import type { IntegrationsRoute, IntegrationView } from "../../lib/settings-href";
import { settingsPrefill } from "../../lib/settings-prefill";
import { patchAssistant, refreshAssistant, useStore } from "../../lib/store";
import type { AssistantInfo } from "../../lib/types";
import { Button, Loading, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { HubList } from "../Hubs";
import { About } from "../settings/About";
import { Devices } from "../settings/Devices";
import { AgentGroup } from "../settings/AgentGroup";
import { ReadGroup } from "../settings/ReadGroup";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { DesktopSettings } from "../settings/DesktopSettings";
import { DevModeRows } from "../settings/DevModeSettings";
import { HubSettings } from "../settings/HubSettings";
import { ManagerModulesPanel } from "../settings/ManagerModulesPanel";
import { decodeIntegrationsRoute } from "../settings/integrations/compat/legacy-routes";
import { MeetingGlossaryRow, MeetingServiceRow } from "../settings/MeetingTranscriptionRows";
import { RecoverySettings } from "../settings/RecoverySettings";
import {
  Group,
  Row,
  RowFailed,
  SettingsHint,
  settingsFieldClass,
  settingsInputClass,
  Switch,
} from "../settings/SettingsParts";
import { enabledModuleSubpages, type V2CategoryId, type V2ModuleSubpageMeta } from "./registry";

const Integrations = lazyPage(() => import("../settings/Integrations").then((m) => m.Integrations));
const LabsSettings = lazyPage(() => import("../settings/Labs").then((m) => m.LabsSettings));
const ModuleFeaturesForm = lazyPage(() =>
  import("../settings/configuration/ConfigurationForm").then((m) => m.ConfigurationForm),
);

// ── 1. Integrations ────────────────────────────────────────────────────

export interface IntegrationsPageProps {
  integration: IntegrationsRoute | undefined;
  integrationsSplit: boolean;
  phone: boolean;
  parentView: IntegrationView | undefined;
  search: string;
  onGoBack: () => void;
  onOpenIntegration: (
    next: IntegrationsRoute,
    action?: "push" | "replace" | "root",
  ) => void;
  onPageWide: (wide: boolean) => void;
  onOpenSettingsUrl: (url: string, owner?: string) => void;
}

export function IntegrationsPage({
  integration,
  integrationsSplit,
  phone,
  parentView,
  search,
  onGoBack,
  onOpenIntegration,
  onPageWide,
  onOpenSettingsUrl,
}: IntegrationsPageProps) {
  useEffect(() => () => onPageWide(false), [onPageWide]);
  const route = integration ?? decodeIntegrationsRoute("integrations", null);

  return (
    <div
      data-settings-v2-page="integrations"
      className={integrationsSplit ? "flex h-full min-h-0 min-w-0 flex-1 overflow-hidden" : undefined}
    >
      <Suspense fallback={integrationsSplit ? <div className="px-4 py-5"><Loading /></div> : <Loading />}>
        <Integrations
          route={route}
          prefill={settingsPrefill(search)}
          twoCol={integrationsSplit}
          headerBack={phone}
          parentView={parentView}
          onBack={onGoBack}
          onOpen={onOpenIntegration}
          onPageWide={onPageWide}
          onSettings={onOpenSettingsUrl}
        />
      </Suspense>
    </div>
  );
}

// ── 2. Modules (+ Voice & Meetings, Weekly Review, Task Workspace) ─────

interface VoiceMeetingsProfile {
  manager?: string;
  dictation_transcription_mode?: DictationMode;
  dictation_transcription_extension?: string;
  dictation_transcription_ready?: boolean;
  meeting_attendance_default?: string;
  meeting_transcription_extension?: string;
  meeting_glossary?: string[];
  meeting_transcription_ready?: boolean;
  meeting_quiet_minutes?: number;
  meeting_limit_minutes?: number;
  meeting_quiet_auto_end?: boolean;
  recording_days?: number;
  recording_audio_days?: number;
  recording_text_days?: number;
  minutes_days?: number;
}

type RetentionField = "recording_days" | "recording_audio_days" | "recording_text_days" | "minutes_days";

const RETENTION_BOUNDS: Record<RetentionField, { min: number; max: number }> = {
  recording_days: { min: 1, max: 365 },
  recording_audio_days: { min: 1, max: 3650 },
  recording_text_days: { min: 1, max: 3650 },
  minutes_days: { min: 1, max: 3650 },
};

const MEETING_ROLES = ["off", "listener", "participant"] as const;
const MEETING_QUIET_CHOICES = [0, 10, 20, 30, 60];
const MEETING_LIMIT_CHOICES = [0, 60, 120, 180, 240, 360];

const withChoice = (choices: number[], value: number) =>
  choices.includes(value) ? choices : [...choices, value].sort((a, b) => a - b);

const reminderLabel = (minutes: number) =>
  minutes === 0
    ? t("settings-assistantsettings.meeting_reminder_off")
    : minutes % 60 === 0
      ? t("settings-assistantsettings.meeting_reminder_hours", { hours: minutes / 60 })
      : t("settings-assistantsettings.meeting_reminder_minutes", { minutes });

export interface ModulesPageProps {
  activeModuleSub: V2ModuleSubpageMeta | null;
  linkedManager: string | undefined;
  onOpenModule: (moduleId: string) => void;
  onBackToModules?: () => void;
  /** Only set true when rendered outside SettingsV2Shell (which already owns the top ← Modules button). */
  showInlineBack?: boolean;
}

export function ModulesPage({
  activeModuleSub,
  linkedManager,
  onOpenModule,
  onBackToModules,
  showInlineBack = false,
}: ModulesPageProps) {
  if (activeModuleSub) {
    return (
      <div data-settings-v2-page="modules-subpage" data-settings-v2-module-subpage={activeModuleSub.id}>
        {showInlineBack && onBackToModules && (
          <button
            type="button"
            data-settings-subpage-back=""
            onClick={onBackToModules}
            className="sv2-subpage-back"
          >
            <Icon name="chevronLeft" size={12} stroke={2.2} />
            <span>{t("settings-v2.back_to_modules")}</span>
          </button>
        )}
        {activeModuleSub.kind === "voice-meetings" ? (
          <VoiceMeetingsSubpage manager={linkedManager} />
        ) : (
          <ModuleSettingsPage tab={activeModuleSub.id} manager={linkedManager} />
        )}
      </div>
    );
  }

  const features = moduleFeaturesSource();
  const moduleSubpages = enabledModuleSubpages();

  return (
    <div data-settings-v2-page="modules">
      <ManagerModulesPanel manager={linkedManager} />
      {moduleSubpages.length > 0 && (
        <Group anchor="enabled-modules" title={t("settings-v2.section_module_settings")}>
          {moduleSubpages.map((mod) => (
            <Row
              key={mod.id}
              icon={mod.icon}
              anchor={`module-entry-${mod.id}`}
              label={mod.label()}
              hint={mod.hint()}
              onClick={() => onOpenModule(mod.id)}
            />
          ))}
        </Group>
      )}
      {features ? (
        <div className="mb-6" data-settings-group="optional-features">
          <Suspense fallback={<Loading />}>
            <ModuleFeaturesForm source={features} />
          </Suspense>
        </div>
      ) : (
        moduleSubpages.length === 0 && (
          <Group anchor="optional-features" title={t("settings-v2.cat_modules")}>
            <SettingsHint>{t("settings-v2.modules_empty_hint")}</SettingsHint>
          </Group>
        )
      )}
    </div>
  );
}

export function VoiceMeetingsSubpage({ manager }: { manager?: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => <VoiceMeetingsInner key={`${target}:${owner}`} manager={target} owner={owner} />}
    </ConfigurationManager>
  );
}

function VoiceMeetingsInner({ manager, owner }: { manager: string; owner: string }) {
  const defaultId = useKnownDefault();
  const [info, setInfo] = useState<VoiceMeetingsProfile | null>(null);
  const [error, setError] = useState("");
  const [speechServices, setSpeechServices] = useState<HubExtension[]>([]);
  const [busyField, setBusyField] = useState<string | null>(null);
  const [retentionTries, setRetentionTries] = useState(0);

  const scopedApi: typeof api = useCallback(
    (path, init) =>
      api(path, {
        ...init,
        headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager },
      }),
    [manager],
  );

  const load = useCallback(() => {
    setError("");
    void scopedApi<VoiceMeetingsProfile>("/assistant")
      .then((profile) => setInfo(profile))
      .catch((e) => setError(errorText(e)));
  }, [scopedApi]);

  useEffect(() => {
    load();
  }, [load]);

  const wantsSpeechServices =
    typeof info?.dictation_transcription_mode === "string" ||
    typeof info?.meeting_transcription_extension === "string";

  useEffect(() => {
    if (!wantsSpeechServices) return;
    let alive = true;
    void scopedApi<{ extensions?: HubExtension[] }>("/extensions").then(
      (res) => {
        if (alive) setSpeechServices(res.extensions ?? []);
      },
      () => {
        if (alive) setSpeechServices([]);
      },
    );
    return () => {
      alive = false;
    };
  }, [scopedApi, wantsSpeechServices]);

  if (error && !info) {
    return (
      <Group anchor="voice-dictation" title={t("settings-v2.module_voice_meetings")}>
        <RowFailed text={error} retry={t("settings-hubsettings.retry")} onRetry={load} />
      </Group>
    );
  }

  if (!info) return <Loading />;

  const ownerMismatch = Boolean(info.manager && info.manager !== manager);

  const saveDictation = async (
    field: "dictation_transcription_mode" | "dictation_transcription_extension",
    value: string,
  ) => {
    setBusyField(field);
    try {
      const saved = await scopedApi<VoiceMeetingsProfile>("/assistant", { method: "PUT", json: { [field]: value } });
      if (saved.manager !== manager || saved[field] !== value) {
        throw new Error(t("settings-assistantsettings.dictation_unconfirmed"));
      }
      setInfo((cur) =>
        cur
          ? {
              ...cur,
              dictation_transcription_mode: saved.dictation_transcription_mode,
              dictation_transcription_extension: saved.dictation_transcription_extension,
              dictation_transcription_ready: saved.dictation_transcription_ready,
            }
          : saved,
      );
      if (manager === defaultId && owner === credentialOwner()) {
        applyAssistantDictationConfig(saved);
      }
      void refreshAssistant().catch(() => {});
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setBusyField(null);
    }
  };

  const saveMeetingRole = async (role: string) => {
    setBusyField("meeting_attendance_default");
    try {
      const saved = await scopedApi<VoiceMeetingsProfile>("/assistant", {
        method: "PUT",
        json: { meeting_attendance_default: role },
      });
      if (saved.manager !== manager || saved.meeting_attendance_default !== role) {
        throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      }
      setInfo((cur) => (cur ? { ...cur, meeting_attendance_default: saved.meeting_attendance_default } : saved));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setBusyField(null);
    }
  };

  const saveMeetingTranscription = async (
    patch: { meeting_transcription_extension?: string; meeting_glossary?: string[] },
  ): Promise<boolean> => {
    setBusyField("meeting_transcription");
    try {
      const saved = await scopedApi<VoiceMeetingsProfile>("/assistant", { method: "PUT", json: patch });
      if (saved.manager !== manager) throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      setInfo((cur) =>
        cur
          ? {
              ...cur,
              meeting_transcription_extension: saved.meeting_transcription_extension,
              meeting_glossary: saved.meeting_glossary,
              meeting_transcription_ready: saved.meeting_transcription_ready,
            }
          : saved,
      );
      return true;
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      setBusyField(null);
    }
  };

  const saveMeetingGuard = async (patch: {
    meeting_quiet_minutes?: number;
    meeting_limit_minutes?: number;
    meeting_quiet_auto_end?: boolean;
  }) => {
    setBusyField("meeting_guard");
    try {
      const saved = await scopedApi<VoiceMeetingsProfile>("/assistant", { method: "PUT", json: patch });
      if (
        saved.manager !== manager ||
        (patch.meeting_quiet_minutes !== undefined && saved.meeting_quiet_minutes !== patch.meeting_quiet_minutes) ||
        (patch.meeting_limit_minutes !== undefined && saved.meeting_limit_minutes !== patch.meeting_limit_minutes) ||
        (patch.meeting_quiet_auto_end !== undefined && saved.meeting_quiet_auto_end !== patch.meeting_quiet_auto_end)
      ) {
        throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      }
      setInfo((cur) =>
        cur
          ? {
              ...cur,
              meeting_quiet_minutes: saved.meeting_quiet_minutes,
              meeting_limit_minutes: saved.meeting_limit_minutes,
              meeting_quiet_auto_end: saved.meeting_quiet_auto_end,
            }
          : saved,
      );
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setBusyField(null);
    }
  };

  const saveRetention = async (field: RetentionField, days: number) => {
    setBusyField("retention");
    try {
      const saved = await scopedApi<VoiceMeetingsProfile>("/assistant", { method: "PUT", json: { [field]: days } });
      const textDays = saved.recording_text_days ?? saved.recording_days;
      const expected =
        field === "minutes_days" && days !== 0 ? (textDays === 0 ? 0 : Math.max(days, textDays ?? days)) : days;
      if (saved.manager !== manager || saved[field] !== expected) {
        throw new Error(t("settings-assistantsettings.retention_unconfirmed"));
      }
      setInfo((cur) =>
        cur
          ? {
              ...cur,
              recording_days: saved.recording_days,
              recording_audio_days: saved.recording_audio_days,
              recording_text_days: saved.recording_text_days,
              minutes_days: saved.minutes_days,
            }
          : saved,
      );
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setBusyField(null);
      setRetentionTries((n) => n + 1);
    }
  };

  const hasDictation = typeof info.dictation_transcription_mode === "string";
  const hasMeetings =
    typeof info.meeting_attendance_default === "string" ||
    typeof info.meeting_transcription_extension === "string" ||
    Array.isArray(info.meeting_glossary);
  const hasReminders =
    typeof info.meeting_quiet_minutes === "number" && typeof info.meeting_limit_minutes === "number";
  const hasSplitRetention =
    typeof info.recording_text_days === "number" && typeof info.recording_audio_days === "number";
  const hasLegacyRetention = !hasSplitRetention && typeof info.recording_days === "number";

  if (!hasDictation && !hasMeetings && !hasReminders && !hasSplitRetention && !hasLegacyRetention) {
    return (
      <Group anchor="voice-dictation" title={t("settings-v2.module_voice_meetings")}>
        <SettingsHint>{t("settings-v2.voice_meetings_unavailable")}</SettingsHint>
      </Group>
    );
  }

  const dictationStatusHint =
    !hasDictation || info.dictation_transcription_mode === "device"
      ? undefined
      : t(
          info.dictation_transcription_ready
            ? "settings-assistantsettings.dictation_ready"
            : info.dictation_transcription_mode === "hub"
              ? "settings-assistantsettings.dictation_not_ready_hub"
              : "settings-assistantsettings.dictation_not_ready",
        );

  const dictationServiceOptions = speechServices
    .filter((ext) => !ext.manager || ext.manager === manager)
    .flatMap((ext) =>
      (ext.contributes?.transcription ?? []).map((id) => ({
        value: `${ext.id}/${id}`,
        label: (ext.contributes?.transcription?.length ?? 0) > 1 ? `${ext.name} · ${id}` : ext.name,
      })),
    );
  const missingDictationService =
    Boolean(info.dictation_transcription_extension) &&
    !dictationServiceOptions.some((o) => o.value === info.dictation_transcription_extension);

  return (
    <div data-settings-v2-voice-meetings="">
      {hasDictation && (
        <Group anchor="voice-dictation" title={t("settings-assistantsettings.dictation_title")}>
          <Row
            label={t("settings-assistantsettings.dictation_engine")}
            hint={info.dictation_transcription_mode === "device" ? undefined : dictationStatusHint}
            stackOnNarrow
          >
            <select
              aria-label={t("settings-assistantsettings.dictation_engine")}
              className={`${settingsFieldClass} max-sm:w-full`}
              disabled={ownerMismatch || busyField === "dictation_transcription_mode"}
              value={info.dictation_transcription_mode}
              onChange={(e) => void saveDictation("dictation_transcription_mode", e.target.value)}
            >
              {(["auto", "hub", "device"] as const).map((mode) => (
                <option key={mode} value={mode}>
                  {t(`settings-assistantsettings.dictation_${mode}`)}
                </option>
              ))}
            </select>
          </Row>
          {info.dictation_transcription_mode !== "device" && (
            <Row label={t("settings-assistantsettings.dictation_service")} stackOnNarrow>
              <select
                aria-label={t("settings-assistantsettings.dictation_service")}
                className={`${settingsFieldClass} max-sm:w-full`}
                disabled={ownerMismatch || busyField === "dictation_transcription_extension"}
                value={info.dictation_transcription_extension ?? ""}
                onChange={(e) => void saveDictation("dictation_transcription_extension", e.target.value)}
              >
                <option value="">{t("settings-assistantsettings.dictation_default")}</option>
                {dictationServiceOptions.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
                {missingDictationService && (
                  <option value={info.dictation_transcription_extension}>
                    {t("settings-assistantsettings.dictation_service_missing")}
                  </option>
                )}
              </select>
            </Row>
          )}
        </Group>
      )}

      {hasMeetings && (
        <Group anchor="meetings" title={t("settings-assistantsettings.meetings_title")}>
          {typeof info.meeting_attendance_default === "string" && (
            <Row
              label={t("settings-assistantsettings.meeting_attendance")}
              hint={t("settings-assistantsettings.meeting_attendance_footer")}
              stackOnNarrow
            >
              <select
                aria-label={t("settings-assistantsettings.meeting_attendance")}
                value={info.meeting_attendance_default}
                disabled={ownerMismatch || busyField === "meeting_attendance_default"}
                className={`${settingsFieldClass} max-sm:w-full`}
                onChange={(e) => void saveMeetingRole(e.target.value)}
              >
                {!(MEETING_ROLES as readonly string[]).includes(info.meeting_attendance_default) && (
                  <option value={info.meeting_attendance_default} disabled>
                    {info.meeting_attendance_default}
                  </option>
                )}
                {MEETING_ROLES.map((role) => (
                  <option key={role} value={role}>
                    {t(`settings-assistantsettings.meeting_attendance_${role}`)}
                  </option>
                ))}
              </select>
            </Row>
          )}
          {typeof info.meeting_transcription_extension === "string" && (
            <MeetingServiceRow
              value={info.meeting_transcription_extension}
              services={speechServices}
              manager={manager}
              disabled={ownerMismatch || busyField === "meeting_transcription"}
              onChange={(value) => void saveMeetingTranscription({ meeting_transcription_extension: value })}
            />
          )}
          {Array.isArray(info.meeting_glossary) && (
            <MeetingGlossaryRow
              terms={info.meeting_glossary}
              disabled={ownerMismatch || busyField === "meeting_transcription"}
              onSave={(terms) => saveMeetingTranscription({ meeting_glossary: terms })}
            />
          )}
        </Group>
      )}

      {hasReminders && (
        <Group anchor="meeting-reminders" title={t("settings-assistantsettings.meeting_reminders_title")}>
          <Row label={t("settings-assistantsettings.meeting_quiet_reminder")}>
            <select
              aria-label={t("settings-assistantsettings.meeting_quiet_reminder")}
              className={settingsFieldClass}
              value={info.meeting_quiet_minutes}
              disabled={ownerMismatch || busyField === "meeting_guard"}
              onChange={(e) => void saveMeetingGuard({ meeting_quiet_minutes: Number(e.target.value) })}
            >
              {withChoice(MEETING_QUIET_CHOICES, info.meeting_quiet_minutes!).map((m) => (
                <option key={m} value={m}>
                  {reminderLabel(m)}
                </option>
              ))}
            </select>
          </Row>
          <Row label={t("settings-assistantsettings.meeting_limit_reminder")}>
            <select
              aria-label={t("settings-assistantsettings.meeting_limit_reminder")}
              className={settingsFieldClass}
              value={info.meeting_limit_minutes}
              disabled={ownerMismatch || busyField === "meeting_guard"}
              onChange={(e) => void saveMeetingGuard({ meeting_limit_minutes: Number(e.target.value) })}
            >
              {withChoice(MEETING_LIMIT_CHOICES, info.meeting_limit_minutes!).map((m) => (
                <option key={m} value={m}>
                  {reminderLabel(m)}
                </option>
              ))}
            </select>
          </Row>
          <Row
            label={t("settings-assistantsettings.meeting_quiet_auto_end")}
            hint={t("settings-assistantsettings.meeting_reminders_footer")}
          >
            <Switch
              on={info.meeting_quiet_auto_end === true}
              disabled={ownerMismatch || busyField === "meeting_guard" || info.meeting_quiet_minutes === 0}
              onChange={(on) => void saveMeetingGuard({ meeting_quiet_auto_end: on })}
              label={t("settings-assistantsettings.meeting_quiet_auto_end")}
            />
          </Row>
        </Group>
      )}

      {hasSplitRetention && (
        <Group anchor="recordings" title={t("settings-assistantsettings.recordings_title")}>
          <RetentionDaysRow
            field="recording_audio_days"
            label={t("settings-assistantsettings.recording_audio_days")}
            hint={t("settings-assistantsettings.recordings_footer_split")}
            value={info.recording_audio_days!}
            tries={retentionTries}
            disabled={ownerMismatch || busyField === "retention"}
            onSave={(days) => void saveRetention("recording_audio_days", days)}
          />
          <RetentionDaysRow
            field="recording_text_days"
            label={t("settings-assistantsettings.recording_text_days")}
            value={info.recording_text_days!}
            tries={retentionTries}
            disabled={ownerMismatch || busyField === "retention"}
            onSave={(days) => void saveRetention("recording_text_days", days)}
          />
          {typeof info.minutes_days === "number" && (
            <RetentionDaysRow
              field="minutes_days"
              label={t("settings-assistantsettings.minutes_days")}
              value={info.minutes_days}
              tries={retentionTries}
              disabled={ownerMismatch || busyField === "retention"}
              onSave={(days) => void saveRetention("minutes_days", days)}
            />
          )}
        </Group>
      )}

      {hasLegacyRetention && (
        <Group anchor="recordings" title={t("settings-assistantsettings.recordings_title")}>
          <RetentionDaysRow
            field="recording_days"
            label={t("settings-assistantsettings.recording_days")}
            hint={t(
              typeof info.minutes_days === "number"
                ? "settings-assistantsettings.recordings_footer"
                : "settings-assistantsettings.recordings_footer_with_minutes",
            )}
            value={info.recording_days!}
            tries={retentionTries}
            disabled={ownerMismatch || busyField === "retention"}
            onSave={(days) => void saveRetention("recording_days", days)}
          />
          {typeof info.minutes_days === "number" && (
            <RetentionDaysRow
              field="minutes_days"
              label={t("settings-assistantsettings.minutes_days")}
              value={info.minutes_days}
              tries={retentionTries}
              disabled={ownerMismatch || busyField === "retention"}
              onSave={(days) => void saveRetention("minutes_days", days)}
            />
          )}
        </Group>
      )}
    </div>
  );
}

function RetentionDaysRow({
  field,
  label,
  hint,
  value,
  tries,
  disabled,
  onSave,
}: {
  field: RetentionField;
  label: string;
  hint?: string;
  value: number;
  tries: number;
  disabled: boolean;
  onSave: (days: number) => void;
}) {
  const { min, max } = RETENTION_BOUNDS[field];
  const canForever = field !== "recording_days";
  const savedForever = canForever && value === 0;
  const [forever, setForever] = useState(savedForever);
  const [draft, setDraft] = useState(String(value));

  useEffect(() => {
    setDraft(String(value));
    setForever(savedForever);
  }, [value, tries, savedForever]);

  const reset = () => {
    setDraft(String(value));
    setForever(savedForever);
  };
  const days = Number(draft.trim());
  const valid = forever || (/^\d+$/.test(draft.trim()) && days >= min && days <= max);
  const commit = () => {
    if (forever || !valid || disabled) return;
    if (days !== value) onSave(days);
    else setDraft(String(value));
  };

  return (
    <Row label={label} hint={valid ? hint : t("settings-assistantsettings.days_range", { min, max })}>
      {canForever && (
        <select
          aria-label={label}
          value={forever ? "forever" : "days"}
          disabled={disabled}
          className={settingsFieldClass}
          onChange={(e) => {
            if (e.target.value === "forever") {
              if (!savedForever) onSave(0);
              else reset();
            } else {
              setDraft(String(value || 365));
              setForever(false);
            }
          }}
        >
          <option value="forever">{t("settings-assistantsettings.forever")}</option>
          <option value="days">{t("settings-assistantsettings.days_unit")}</option>
        </select>
      )}
      {!forever && (
        <input
          type="number"
          inputMode="numeric"
          min={min}
          max={max}
          step={1}
          aria-label={label}
          aria-invalid={!valid || undefined}
          value={draft}
          disabled={disabled}
          onChange={(e) => setDraft(e.target.value)}
          onBlur={commit}
          onKeyDown={(e) => {
            if (e.key === "Enter") commit();
            else if (e.key === "Escape") reset();
          }}
          className={`${settingsInputClass} max-w-20 text-right tabular-nums`}
        />
      )}
      {field === "recording_days" && (
        <span className="whitespace-nowrap text-label text-ink-3">{t("settings-assistantsettings.days_unit")}</span>
      )}
    </Row>
  );
}

// ── 3. Devices ─────────────────────────────────────────────────────────

export function DevicesPage({ onNavigate }: { onNavigate: (cat: V2CategoryId) => void }) {
  return (
    <div data-settings-v2-page="devices">
      <Devices />
      <DesktopSettings />
      <About />
      <Group anchor="device-local-prefs" title={t("settings-v2.devices_local_title")}>
        <Row
          icon="sun"
          anchor="device-local-appearance"
          label={t("settings-v2.devices_local_appearance")}
          hint={t("settings-v2.devices_local_appearance_hint")}
          onClick={() => onNavigate("appearance")}
        />
        <Row
          icon="keyboard"
          anchor="device-local-shortcuts"
          label={t("settings-v2.devices_local_shortcuts")}
          hint={t("settings-v2.devices_local_shortcuts_hint")}
          onClick={() => onNavigate("shortcuts")}
        />
        <Row
          icon="shield"
          anchor="device-local-scope"
          label={t("settings-v2.devices_local_scope")}
          hint={t("settings-v2.devices_local_scope_hint")}
        >
          <Pill>{t("settings-v2.devices_local_badge")}</Pill>
        </Row>
      </Group>
    </div>
  );
}

// ── 4. Hub (+ Recovery subpage) ────────────────────────────────────────

export function HubPage({
  isRecoverySubpage,
  onOpenRecovery,
  onBackToHub,
}: {
  isRecoverySubpage: boolean;
  onOpenRecovery: () => void;
  onBackToHub: () => void;
}) {
  if (isRecoverySubpage) {
    return (
      <div data-settings-v2-page="hub-recovery">
        <RecoverySettings onBack={onBackToHub} />
      </div>
    );
  }

  return (
    <div data-settings-v2-page="hub">
      <HubSettings onOpenRecovery={onOpenRecovery} />
      <HubList />
      <AgentGroup />
      <ReadGroup />
      <Group title={t("settings.about_persona")} anchor="about-persona">
        <Row label={t("settings.source_code")} stackOnNarrow>
          <a
            href="https://github.com/nwverse/persona"
            target="_blank"
            rel="noopener noreferrer"
            className="touch-hit break-all text-accent-ink underline underline-offset-2"
          >
            github.com/nwverse/persona
          </a>
        </Row>
        <DevModeRows />
      </Group>
    </div>
  );
}

// ── 5. Labs (Official Settings v2 Rollback + Lazy LabsSettings) ────────

type SettingsV2Profile = Pick<AssistantInfo, "manager" | "settings_v2" | "settings_revision">;

export function LabsPage() {
  const assistant = useStore((state) => state.assistant);
  const [reverting, setReverting] = useState(false);

  const rollbackToClassic = async () => {
    const target = assistant?.manager ?? shownManager();
    if (!target || reverting) return;
    setReverting(true);
    try {
      const saved = await api<SettingsV2Profile>("/assistant", {
        method: "PUT",
        headers: { [MANAGER_HEADER]: target },
        json: { settings_v2: false },
      });
      if (saved.manager !== target || saved.settings_v2 !== false) {
        throw new Error(t("settings-v2.labs_v2_rollback_unconfirmed"));
      }
      if (sameManager(target, shownManager())) {
        patchAssistant({ settings_v2: saved.settings_v2, settings_revision: saved.settings_revision });
      }
      toast(t("settings-v2.labs_v2_rollback_done"), "ok");
    } catch (e) {
      toast(t("settings-v2.labs_v2_rollback_failed", { error: errorText(e) }), "error");
    } finally {
      setReverting(false);
    }
  };

  return (
    <div data-settings-v2-page="labs">
      <Group anchor="settings-v2-rollback" title={t("settings-v2.labs_v2_title")}>
        <Row
          anchor="settings-v2-rollback-row"
          label={t("settings-v2.labs_v2_active")}
          hint={t("settings-v2.labs_v2_active_hint")}
          stackOnNarrow
        >
          <div className="flex flex-wrap items-center gap-2">
            <Pill tone="green">{t("settings-v2.labs_v2_badge")}</Pill>
            <Button
              size="sm"
              tone="secondary"
              busy={reverting}
              disabled={reverting}
              testId="settings-v2-rollback-btn"
              onClick={() => void rollbackToClassic()}
            >
              {t("settings-v2.labs_v2_rollback_btn")}
            </Button>
          </div>
        </Row>
      </Group>

      <Suspense fallback={<Loading />}>
        <LabsSettings />
      </Suspense>
    </div>
  );
}
