import { useEffect, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { crossAccount, deleteAgyProfile, loadAgyProfiles, patchAgyProfile, type AgyPoolMode, type AgyProfilesResponse, type AgyProfileView } from "../../lib/agy-profiles";
import { ApiError, errorText } from "../../lib/api";
import { Button, Dialog, Switch, toast } from "../../ui/atoms";
import { AgyProfileWizard } from "./AgyProfileWizard";

export function AgyProfilesSection({ mid, heading }: { mid: string; heading: ReactNode }) {
  const [data, setData] = useState<AgyProfilesResponse>();
  const [loadError, setLoadError] = useState("");
  const [busy, setBusy] = useState(false);
  const [login, setLogin] = useState<AgyProfileView | true>();
  const [remove, setRemove] = useState<AgyProfileView>();
  const [confirm, setConfirm] = useState<AgyPoolMode>();

  useEffect(() => {
    const controller = new AbortController();
    void loadAgyProfiles(mid, controller.signal).then((response) => {
      if (!controller.signal.aborted) setData(response);
    }, (error) => {
      if (controller.signal.aborted || error instanceof ApiError && (error.status === 404 || error.status === 409)) return;
      setLoadError(errorText(error));
    });
    return () => controller.abort();
  }, [mid]);

  if (!data) return loadError ? <p role="status" className="px-1 py-2 text-sm text-ink-3">{t("agy-profiles.load_failed", { error: loadError })}</p> : null;

  const mode = data.pool_mode ?? "explicit";
  const profiles = data.profiles ?? [];
  const showAccounts = profiles.some((profile) => Boolean(profile.id)) || crossAccount(mode);
  const addButton = (
    <Button tone="quiet" size="sm" icon="plus" data-add onClick={() => setLogin(true)} disabled={busy}>
      {t("agy-profiles.add")}
    </Button>
  );

  async function save(update: () => Promise<AgyProfilesResponse>) {
    setBusy(true);
    try {
      setData(await update());
      return true;
    } catch (error) {
      toast(errorText(error), "error");
      return false;
    } finally {
      setBusy(false);
    }
  }

  function setMode(next: AgyPoolMode) {
    return save(() => patchAgyProfile(mid, { pool_mode: next, ...(crossAccount(next) ? { confirm_non_isolated: true } : {}) }));
  }

  return (
    <section aria-labelledby={showAccounts ? "agy-profiles-heading" : undefined} className={showAccounts ? "space-y-3 border-t border-line pt-3" : undefined}>
      {showAccounts && <>
        {heading}
        <ul className="divide-y divide-line">
          {profiles.map((profile) => (
            <AgyAccountRow key={profile.launcher ?? profile.id} profile={profile} busy={busy}
              onToggle={(enabled) => void save(() => patchAgyProfile(mid, { id: profile.id, enabled }))}
              onLogin={() => setLogin(profile)} onRemove={() => setRemove(profile)}
            />
          ))}
        </ul>
        <AgySchedulingModes mode={mode} busy={busy} onPick={(next) => {
          if (crossAccount(next)) setConfirm(next);
          else void setMode(next);
        }} />
      </>}
      {addButton}
      {login && <AgyProfileWizard mid={mid} initialProfile={login === true ? undefined : login} onChange={setData} onClose={() => setLogin(undefined)} />}
      {confirm && (
        <Dialog open title={t("agy-profiles.cross_account_title")} onClose={() => { if (!busy) setConfirm(undefined); }}>
          <p className="text-meta text-orange">{t("agy-profiles.cross_account_warning")}</p>
          <div className="mt-3 flex justify-end gap-2">
            <Button onClick={() => setConfirm(undefined)} disabled={busy}>{t("agy-profiles.cancel")}</Button>
            <Button tone="primary" data-cross-confirm busy={busy} onClick={async () => {
              if (await setMode(confirm)) setConfirm(undefined);
            }}>{t("agy-profiles.cross_account_confirm")}</Button>
          </div>
        </Dialog>
      )}
      {remove?.id && (
        <Dialog open title={t("agy-profiles.remove_title")} onClose={() => { if (!busy) setRemove(undefined); }}>
          <p className="text-meta text-ink-2">{t("agy-profiles.remove_confirm", { id: remove.id })}</p>
          <div className="mt-3 flex justify-end gap-2">
            <Button onClick={() => setRemove(undefined)} disabled={busy}>{t("agy-profiles.cancel")}</Button>
            <Button tone="danger" data-remove-confirm busy={busy} onClick={async () => {
              if (remove.id && await save(() => deleteAgyProfile(mid, remove.id!))) setRemove(undefined);
            }}>{t("agy-profiles.remove")}</Button>
          </div>
        </Dialog>
      )}
    </section>
  );
}

function AgyAccountRow({ profile, busy, onToggle, onLogin, onRemove }: {
  profile: AgyProfileView; busy: boolean; onToggle: (enabled: boolean) => void; onLogin: () => void; onRemove: () => void;
}) {
  const name = profile.display_name || profile.id || t("agy-profiles.default_label");
  return (
    <li className="flex flex-wrap items-start justify-between gap-x-4 gap-y-2 px-1 py-2.5">
      <div className="min-w-0 flex-1 space-y-1.5">
        <div className="flex flex-wrap items-center gap-2">
          <span className="break-words text-sm font-medium text-ink">{name}</span>
          <code className="text-xs text-ink-3">{profile.launcher}</code>
          {profile.signed_in !== undefined && <span className={`rounded-full px-1.5 py-0.5 text-xs ${profile.signed_in ? "bg-green-tint text-green" : "bg-inset text-ink-2"}`}>
            {profile.signed_in ? t("agy-profiles.signed_in") : t("agy-profiles.signed_out")}
          </span>}
          {profile.isolation_mode === "file" && <span className="rounded-full bg-inset px-1.5 py-0.5 text-xs text-ink-2">{t("agy-profiles.file_isolation")}</span>}
          {profile.isolation_mode === "keychain" && <span className="rounded-full bg-inset px-1.5 py-0.5 text-xs text-ink-2">{t("agy-profiles.keychain")}</span>}
        </div>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-ink-3">
          <AgyQuota label={t("agy-profiles.gemini_quota")} used={profile.gemini_5h} />
          <AgyQuota label={t("agy-profiles.claude_quota")} used={profile.claude_gpt_5h} />
          {profile.active_sessions !== undefined && <span>{t("agy-profiles.active_sessions", { count: profile.active_sessions })}</span>}
        </div>
        {profile.duplicate_of && <p role="status" data-duplicate-binding="" className="text-xs font-medium text-orange">
          {t("agy-profiles.duplicate_of", { launcher: profile.duplicate_of })}
        </p>}
      </div>
      {profile.id && <div className="flex shrink-0 items-center gap-1">
        {!profile.signed_in && <Button tone="quiet" size="sm" onClick={onLogin} disabled={busy}>{t("agy-profiles.sign_in_action")}</Button>}
        <Switch label={t("agy-profiles.toggle_enabled", { name })} on={profile.enabled === true} onChange={onToggle} disabled={busy} />
        <Button tone="quiet" size="sm" data-remove onClick={onRemove} disabled={busy}>{t("agy-profiles.remove")}</Button>
      </div>}
    </li>
  );
}

function AgyQuota({ label, used }: { label: string; used?: number }) {
  const level = used === undefined ? undefined : Math.round(Math.min(100, Math.max(0, used)));
  return (
    <span className="inline-flex items-center gap-1.5">
      {label}
      {level !== undefined && <meter aria-label={label} min={0} max={100} value={level} className="h-2 w-10 align-middle" />}
      <span className="tabular-nums">{level === undefined ? "—" : t("agy-profiles.quota_percent", { value: level })}</span>
    </span>
  );
}

function AgySchedulingModes({ mode, busy, onPick }: { mode: AgyPoolMode; busy: boolean; onPick: (mode: AgyPoolMode) => void }) {
  const pick = (next: AgyPoolMode, label: string) => (
    <Button size="sm" tone={mode === next ? "primary" : "secondary"} aria-pressed={mode === next}
      data-pool-mode={next} onClick={() => onPick(next)} disabled={busy || mode === next}>{label}</Button>
  );
  return (
    <div className="grid gap-3 border-t border-line pt-3 sm:grid-cols-2">
      <div data-agy-explicit-risk="" className="space-y-2">
        <p className="inline-flex rounded-full bg-green-tint px-2 py-0.5 text-xs font-medium text-green">{t("agy-profiles.pool_mode_explicit")}</p>
        <p className="text-sm text-ink-2">{t("agy-profiles.pool_mode_explicit_hint")}</p>
        {pick("explicit", t("agy-profiles.use_explicit"))}
      </div>
      <div data-agy-cross-account-risk="" className="space-y-2">
        <p className="inline-flex rounded-full bg-orange-tint px-2 py-0.5 text-xs font-medium text-orange">{t("agy-profiles.cross_risk_badge")}</p>
        <p className="text-sm text-ink-2">{t("agy-profiles.cross_account_warning")}</p>
        <div className="flex flex-wrap gap-2">
          {pick("auto_fallback", t("agy-profiles.pool_mode_auto_fallback"))}
          {pick("pooled", t("agy-profiles.pool_mode_pooled"))}
        </div>
      </div>
    </div>
  );
}
