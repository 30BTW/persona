// Block 1 of Settings v2 Capabilities › Skills & Tools (#28440):
// Compact always-loaded context budget bar with 7d/30d window toggle, scene selector,
// inline-confirmed Reset defaults, and graceful 404 degradation for older hubs.
import { useState } from "react";
import { t } from "../../i18n";
import { bytes } from "../../lib/format";
import { Button, Loading } from "../../ui/atoms";
import { onSegmentKey, SegmentedTrack } from "../../ui/Segmented";
import { Group, Pill, RowConfirm, RowFailed, SettingsHint } from "../settings/SettingsParts";
import {
  CAPABILITY_SCENES,
  CAPABILITY_WINDOWS,
  type CapabilityScene,
  type CapabilityUsage,
  type CapabilityWindow,
} from "./capabilities-api";

export interface CapabilitiesBudgetBarProps {
  usage: CapabilityUsage | null;
  loading: boolean;
  error: string;
  unsupported: boolean;
  windowRange: CapabilityWindow;
  scene: CapabilityScene;
  overrideCount: number;
  resetting: boolean;
  onWindowChange: (next: CapabilityWindow) => void;
  onSceneChange: (next: CapabilityScene) => void;
  onResetAll: () => Promise<void>;
  onRetry: () => void;
}

export function sceneLabel(scene: CapabilityScene | string): string {
  switch (scene) {
    case "all":
      return t("settings-v2.cap_scene_all");
    case "main":
      return t("settings-v2.cap_scene_main");
    case "ordinary":
      return t("settings-v2.cap_scene_ordinary");
    case "space":
      return t("settings-v2.cap_scene_space");
    case "leader":
      return t("settings-v2.cap_scene_leader");
    default:
      return scene;
  }
}

export function CapabilitiesBudgetBar({
  usage,
  loading,
  error,
  unsupported,
  windowRange,
  scene,
  overrideCount,
  resetting,
  onWindowChange,
  onSceneChange,
  onResetAll,
  onRetry,
}: CapabilitiesBudgetBarProps) {
  const [confirmReset, setConfirmReset] = useState(false);

  const eagerBytes = usage?.eager_context_bytes ?? 0;
  const budgetBytes = usage?.recommended_budget_bytes ?? 0;
  const ratio = budgetBytes > 0 ? eagerBytes / budgetBytes : 0;
  const pct = budgetBytes > 0 ? Math.round(ratio * 100) : 0;
  const barWidth = Math.min(100, Math.max(0, pct));
  const overBudget = budgetBytes > 0 && eagerBytes > budgetBytes;
  const nearBudget = !overBudget && ratio >= 0.85;

  const handleConfirmReset = async () => {
    await onResetAll();
    setConfirmReset(false);
  };

  return (
    <Group
      anchor="context-budget"
      tocTitle={t("settings-v2.cap_budget_toc")}
      title={
        <span className="flex items-center gap-2">
          {t("settings-v2.cap_budget_title")}
          {usage && !unsupported && (
            <Pill tone={overBudget ? "orange" : nearBudget ? "orange" : "accent"}>
              {t("settings-v2.cap_budget_pct", { pct })}
            </Pill>
          )}
        </span>
      }
      footer={unsupported ? undefined : t("settings-v2.cap_assistant_tip")}
    >
      {unsupported ? (
        <SettingsHint>{t("settings-v2.cap_unsupported_hub")}</SettingsHint>
      ) : loading && !usage ? (
        <div className="px-4 py-3.5">
          <Loading />
        </div>
      ) : error && !usage ? (
        <RowFailed text={error} retry={t("settings-skills.retry")} onRetry={onRetry} />
      ) : (
        <div className="sv2-cap-budget" data-cap-budget-bar="">
          <div className="sv2-cap-budget-top">
            <div className="min-w-0 flex-1">
              <div className="sv2-cap-budget-figures">
                <span className="sv2-cap-budget-used tabular-nums" data-cap-budget-used="">
                  {bytes(eagerBytes)}
                </span>
                <span className="sv2-cap-budget-sep">/</span>
                <span className="sv2-cap-budget-limit tabular-nums" data-cap-budget-limit="">
                  {budgetBytes > 0 ? bytes(budgetBytes) : "—"}
                </span>
                <span className="sv2-cap-budget-caption">
                  {overBudget
                    ? t("settings-v2.cap_budget_over")
                    : t("settings-v2.cap_budget_caption")}
                </span>
              </div>
              <div
                className="sv2-cap-meter"
                role="progressbar"
                aria-label={t("settings-v2.cap_budget_title")}
                aria-valuenow={pct}
                aria-valuemin={0}
                aria-valuemax={100}
                data-over-budget={overBudget ? "true" : undefined}
              >
                <div
                  className="sv2-cap-meter-fill"
                  data-tone={overBudget ? "over" : nearBudget ? "warn" : "normal"}
                  style={{ width: `${barWidth}%` }}
                />
              </div>
              {usage && (
                <div className="sv2-cap-budget-meta">
                  <span className="tabular-nums">
                    {t("settings-v2.cap_totals_calls", {
                      total: usage.totals.calls_total,
                      direct: usage.totals.calls_direct,
                      folded: usage.totals.calls_folded,
                    })}
                  </span>
                  {scene === "all" && usage.loading_scene && (
                    <span className="sv2-cap-budget-scene-note">
                      {t("settings-v2.cap_all_loading_scene_note", {
                        scene: sceneLabel(usage.loading_scene),
                      })}
                    </span>
                  )}
                </div>
              )}
            </div>
          </div>

          <div className="sv2-cap-budget-controls">
            <div className="sv2-cap-control-group">
              <SegmentedTrack
                role="radiogroup"
                label={t("settings-v2.cap_window_label")}
                className="sv2-cap-seg"
                thumbClassName="sv2-cap-seg-thumb"
              >
                {CAPABILITY_WINDOWS.map((win, idx) => {
                  const selected = windowRange === win;
                  return (
                    <button
                      key={win}
                      type="button"
                      role="radio"
                      aria-checked={selected}
                      data-selected={selected ? "true" : undefined}
                      data-cap-window={win}
                      tabIndex={selected ? 0 : -1}
                      onClick={() => onWindowChange(win)}
                      onKeyDown={(e) =>
                        onSegmentKey(e, idx, CAPABILITY_WINDOWS.length, (j) => onWindowChange(CAPABILITY_WINDOWS[j]))
                      }
                      className="sv2-cap-seg-btn"
                    >
                      {win === "7d" ? t("settings-v2.cap_window_7d") : t("settings-v2.cap_window_30d")}
                    </button>
                  );
                })}
              </SegmentedTrack>

              <label className="sv2-cap-scene-wrap">
                <span className="sr-only">{t("settings-v2.cap_scene_label")}</span>
                <select
                  aria-label={t("settings-v2.cap_scene_label")}
                  data-cap-scene-select=""
                  value={scene}
                  onChange={(e) => onSceneChange(e.target.value as CapabilityScene)}
                  className="sv2-cap-select"
                >
                  {CAPABILITY_SCENES.map((s) => (
                    <option key={s} value={s}>
                      {sceneLabel(s)}
                    </option>
                  ))}
                </select>
              </label>
            </div>

            <div className="sv2-cap-reset-wrap">
              <RowConfirm
                open={confirmReset}
                confirm={t("settings-v2.cap_reset_confirm")}
                busy={resetting}
                onCancel={() => setConfirmReset(false)}
                onConfirm={() => void handleConfirmReset()}
                alignEnd
                trigger={
                  <Button
                    tone="quiet"
                    size="sm"
                    icon="undo"
                    disabled={resetting || overrideCount === 0}
                    testId="cap-reset-defaults"
                    onClick={() => setConfirmReset(true)}
                  >
                    {overrideCount > 0
                      ? t("settings-v2.cap_reset_defaults_count", { count: overrideCount })
                      : t("settings-v2.cap_reset_defaults")}
                  </Button>
                }
              />
            </div>
          </div>

          {error && (
            <div className="border-t border-line">
              <RowFailed text={error} retry={t("settings-skills.retry")} onRetry={onRetry} />
            </div>
          )}
        </div>
      )}
    </Group>
  );
}
