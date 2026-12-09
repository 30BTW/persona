import { useId, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { refreshAssistant } from "../../lib/store";
import type { AssistantInfo, AutoFreshSegmentSettings } from "../../lib/types";
import { Button, cx } from "../../ui/atoms";
import { CompactRowHints, HintsInPanel, Row, settingsInputClass, Switch } from "./SettingsParts";

const thresholds = ["idle_minutes", "min_compactions"] as const;
type Threshold = (typeof thresholds)[number];
type SettingPatch = Partial<Pick<AutoFreshSegmentSettings, "enabled" | Threshold>>;

type AutoFreshSegmentControlProps = {
  value: AutoFreshSegmentSettings;
  manager: string;
  disabled: boolean;
  onSaved: (value: AutoFreshSegmentSettings) => void;
};

export function AutoFreshSegmentControl(props: AutoFreshSegmentControlProps) {
  return <AutoFreshSegmentControlForManager key={props.manager} {...props} />;
}

function AutoFreshSegmentControlForManager({ value, manager, disabled, onSaved }: AutoFreshSegmentControlProps) {
  const [draft, setDraft] = useState<Partial<Record<Threshold, string>>>({});
  const [saving, setSaving] = useState<SettingPatch>();
  const [result, setResult] = useState<"saved" | "failed">();
  const mounted = useRef(false);
  useLayoutEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  const id = useId();
  const title = t("settings-assistantsettings.fresh_section_title");
  const enabled = saving?.enabled ?? value.enabled;
  const defaults = { idle_minutes: value.idle_minutes_default, min_compactions: value.min_compactions_default };
  const minimums = { idle_minutes: value.idle_minutes_min, min_compactions: 0 };
  const patch: SettingPatch = {};
  const invalid = new Set<Threshold>();
  for (const field of thresholds) {
    const text = draft[field];
    if (text === undefined) continue;
    const number = Number(text);
    if (!text.trim() || !Number.isInteger(number) || number < minimums[field] || number > value[`${field}_max`]) {
      invalid.add(field);
    } else if (number !== value[field]) {
      patch[field] = number;
    }
  }
  const changed = thresholds.some((field) => patch[field] !== undefined);
  const block = disabled || saving !== undefined;

  const save = async (next: SettingPatch) => {
    if (block) return;
    setResult(undefined);
    setSaving(next);
    try {
      const reply = await api<AssistantInfo>("/assistant", {
        method: "PUT", headers: { [MANAGER_HEADER]: manager }, json: { auto_fresh_segment: next },
      });
      // A submitted save belongs to the assistant that was selected when it started.
      if (!mounted.current) return;
      const confirmed = reply.auto_fresh_segment;
      if (reply.manager !== manager || !confirmed || Object.entries(next).some(([key, v]) => confirmed[key as keyof SettingPatch] !== v)) {
        throw new Error("Assistant settings reply did not confirm the update");
      }
      onSaved(confirmed);
      if (next.enabled === undefined) setDraft({});
      setResult("saved");
      void refreshAssistant().catch(() => {});
    } catch {
      if (mounted.current) setResult("failed");
    } finally {
      if (mounted.current) setSaving(undefined);
    }
  };

  return (
    <HintsInPanel.Provider value={false}>
      <CompactRowHints.Provider value={false}>
        <Row anchor="auto-fresh-segment" label={title} hint={<span id={id}>{t("settings-assistantsettings.fresh_section_hint")}</span>} wrapLabel wrapHint>
          <Switch on={enabled} label={title} describedBy={id} disabled={block} onChange={(on) => void save({ enabled: on })} />
        </Row>
        {enabled && thresholds.map((field) => {
          const label = t(`settings-assistantsettings.fresh_section_${field}`);
          const max = value[`${field}_max`];
          const hintId = `${id}-${field}`;
          const hint = invalid.has(field)
            ? t("settings-assistantsettings.fresh_section_range", { min: minimums[field], max })
            : t(`settings-assistantsettings.fresh_section_${field}_hint`);
          return (
            <Row key={field} label={label} hint={<span id={hintId}>{hint}</span>} wrapLabel wrapHint>
              <input
                type="number" inputMode="numeric" min={minimums[field]} max={max} step={1}
                aria-label={label} aria-describedby={hintId} aria-invalid={invalid.has(field) || undefined}
                value={saving?.[field] ?? draft[field] ?? value[field]} disabled={block}
                onChange={(e) => {
                  setResult(undefined);
                  setDraft({ ...draft, [field]: e.target.value });
                }}
                onKeyDown={(e) => { if (e.key === "Enter" && changed && !invalid.size) void save(patch); }}
                className={cx(settingsInputClass, "min-h-11 max-w-24 text-right tabular-nums")}
              />
            </Row>
          );
        })}
        {enabled && (
          <div className="flex flex-wrap justify-end gap-2 px-4 py-2.5">
            <Button className="min-h-11 whitespace-nowrap" disabled={block || (!changed && !invalid.size && thresholds.every((field) => value[field] === defaults[field]))}
              onClick={() => void save(defaults)}>{t("settings-assistantsettings.restore_default")}</Button>
            <Button tone="primary" className="min-h-11 whitespace-nowrap" disabled={block || !changed || invalid.size > 0}
              onClick={() => void save(patch)}>{t("settings-configuration.save")}</Button>
          </div>
        )}
        {(saving || result) && (
          <div role={result === "failed" ? "alert" : "status"} className="px-4 py-2.5 text-label text-ink-2">
            {saving ? t("settings-configuration.saving") : result === "saved" ? t("settings-configuration.saved") : t("settings-assistantsettings.fresh_section_save_failed")}
          </div>
        )}
      </CompactRowHints.Provider>
    </HintsInPanel.Provider>
  );
}
