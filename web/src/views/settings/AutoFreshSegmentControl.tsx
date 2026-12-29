import { useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { refreshAssistant } from "../../lib/store";
import type { AssistantInfo, AutoFreshSegmentSettings } from "../../lib/types";
import { Button, cx } from "../../ui/atoms";
import { CompactRowHints, Row, settingsInputClass, Switch } from "./SettingsParts";

const triggers = ["min_compactions", "max_items", "max_tokens"] as const;
const thresholds = ["idle_minutes", ...triggers] as const;
type Threshold = (typeof thresholds)[number];
type SettingPatch = Partial<Pick<AutoFreshSegmentSettings, "enabled" | Threshold>>;

type AutoFreshSegmentControlProps = {
  value: AutoFreshSegmentSettings;
  manager: string;
  disabled: boolean;
  onSaved: (value: AutoFreshSegmentSettings) => void;
};

export function AutoFreshSegmentControl({ value, manager, disabled, onSaved }: AutoFreshSegmentControlProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([manager, owner]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [draft, setDraft] = useState<Partial<Record<Threshold, string>>>({});
  const [saving, setSaving] = useState<SettingPatch>();
  const [result, setResult] = useState<"saved" | "failed">();

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setDraft({});
    setSaving(undefined);
    setResult(undefined);
  }
  const activeDraft = renderedScope === scopeKey ? draft : {};
  const activeSaving = renderedScope === scopeKey ? saving : undefined;
  const activeResult = renderedScope === scopeKey ? result : undefined;

  const mountedRef = useRef(false);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);
  const onSavedRef = useRef(onSaved);
  useLayoutEffect(() => {
    onSavedRef.current = onSaved;
  });

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current++;
      busyRef.current = false;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current++;
      busyRef.current = false;
    }
  }, [scopeKey]);

  const id = useId();
  const title = t("settings-assistantsettings.fresh_section_title");
  const enabled = activeSaving?.enabled ?? value.enabled;
  const fields = thresholds.flatMap((field) => {
    const current = value[field];
    const max = value[`${field}_max`];
    const defaultValue = value[`${field}_default`];
    if (current === undefined || max === undefined || defaultValue === undefined) return [];
    return [{ field, current, min: field === "idle_minutes" ? value.idle_minutes_min : 0, max, defaultValue }];
  });
  const defaults: SettingPatch = {};
  const patch: SettingPatch = {};
  const invalid = new Set<Threshold>();
  for (const { field, current, min, max, defaultValue } of fields) {
    defaults[field] = defaultValue;
    const text = activeDraft[field];
    if (text === undefined) continue;
    const number = Number(text);
    if (!text.trim() || !Number.isInteger(number) || number < min || number > max) {
      invalid.add(field);
    } else if (number !== current) {
      patch[field] = number;
    }
  }
  const changed = Object.keys(patch).length > 0;
  const allTriggersOff = triggers.every((field) => value[field] === 0);
  const showThresholds = enabled || allTriggersOff;
  const noTrigger = invalid.size === 0 && triggers.every((field) => (patch[field] ?? value[field]) === 0);
  const controlsDisabled = disabled || activeSaving !== undefined;
  const canSave = !controlsDisabled && changed && invalid.size === 0 && (!enabled || !noTrigger);

  const save = async (next: SettingPatch) => {
    const saveOwner = credentialOwner();
    if (!mountedRef.current || busyRef.current || controlsDisabled || saveOwner !== owner) return;
    const saveEpoch = scopeEpochRef.current;
    const saveScope = scopeKey;
    const saveManager = manager;
    busyRef.current = true;
    const isCurrent = () =>
      mountedRef.current
      && scopeEpochRef.current === saveEpoch
      && prevScopeRef.current === saveScope
      && credentialOwner() === saveOwner;
    setResult(undefined);
    setSaving(next);
    try {
      const reply = await api<AssistantInfo>("/assistant", {
        method: "PUT", headers: { [MANAGER_HEADER]: saveManager }, json: { auto_fresh_segment: next },
      });
      if (!isCurrent()) return;
      const confirmed = reply.auto_fresh_segment;
      if (reply.manager !== saveManager || !confirmed || Object.entries(next).some(([key, v]) => confirmed[key as keyof SettingPatch] !== v)) {
        throw new Error("Assistant settings reply did not confirm the update");
      }
      onSavedRef.current(confirmed);
      if (isCurrent()) {
        if (next.enabled === undefined) setDraft({});
        setResult("saved");
        void refreshAssistant().catch(() => {});
      }
    } catch {
      if (isCurrent()) setResult("failed");
    } finally {
      if (scopeEpochRef.current === saveEpoch && prevScopeRef.current === saveScope && credentialOwner() === saveOwner) {
        busyRef.current = false;
      }
      if (isCurrent()) setSaving(undefined);
    }
  };

  return (
    <CompactRowHints.Provider value={false}>
      <Row anchor="auto-fresh-segment" label={title} hint={<span id={id}>{t("settings-assistantsettings.fresh_section_hint")}</span>} wrapLabel wrapHint>
        <Switch on={enabled} label={title} describedBy={id} disabled={controlsDisabled || (!enabled && allTriggersOff)} onChange={(on) => void save({ enabled: on })} />
      </Row>
      {showThresholds && fields.map(({ field, current, min, max }) => {
        const label = t(`settings-assistantsettings.fresh_section_${field}`);
        const hintId = `${id}-${field}`;
        const hint = invalid.has(field)
          ? t("settings-assistantsettings.fresh_section_range", { min, max })
          : t(`settings-assistantsettings.fresh_section_${field}_hint`);
        return (
          <Row key={field} label={label} hint={<span id={hintId}>{hint}</span>} wrapLabel wrapHint>
            <input
              type="number" inputMode="numeric" min={min} max={max} step={1}
              aria-label={label} aria-describedby={hintId} aria-invalid={invalid.has(field) || undefined}
              value={activeSaving?.[field] ?? activeDraft[field] ?? current} disabled={controlsDisabled}
              onChange={(e) => {
                setResult(undefined);
                setDraft({ ...activeDraft, [field]: e.target.value });
              }}
              onKeyDown={(e) => { if (e.key === "Enter" && canSave) void save(patch); }}
              className={cx(settingsInputClass, "min-h-11 text-right tabular-nums", field === "max_tokens" ? "max-w-32" : "max-w-24")}
            />
          </Row>
        );
      })}
      {showThresholds && noTrigger && (
        <div role="alert" className="px-4 py-2.5 text-label text-ink-2">
          {t("settings-assistantsettings.fresh_section_threshold_required")}
        </div>
      )}
      {showThresholds && (
        <div className="flex flex-wrap justify-end gap-2 px-4 py-2.5">
          <Button className="min-h-11 whitespace-nowrap" disabled={controlsDisabled || (!changed && !invalid.size && fields.every(({ current, defaultValue }) => current === defaultValue))}
            onClick={() => void save(defaults)}>{t("settings-assistantsettings.restore_default")}</Button>
          <Button tone="primary" className="min-h-11 whitespace-nowrap" disabled={!canSave}
            onClick={() => void save(patch)}>{t("settings-configuration.save")}</Button>
        </div>
      )}
      {(activeSaving || activeResult) && (
        <div role={activeResult === "failed" ? "alert" : "status"} className="px-4 py-2.5 text-label text-ink-2">
          {activeSaving ? t("settings-configuration.saving") : activeResult === "saved" ? t("settings-configuration.saved") : t("settings-assistantsettings.fresh_section_save_failed")}
        </div>
      )}
    </CompactRowHints.Provider>
  );
}
